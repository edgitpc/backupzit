// Package m365native is the isolated feasibility implementation for the M365
// redesign. It is not called by the production backup or restore engines.
package m365native

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

var guidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// Config uses an existing Entra application and its uploaded certificate.
// Keys are local PEM files, never command-line secrets or bundle contents.
type Config struct{ Tenant, Application, CertificateFile, PrivateKeyFile string }

type certificateToken struct {
	mu                    sync.Mutex
	tenant, app, endpoint string
	signer                jose.Signer
	http                  *http.Client
	cached                string
	expires               time.Time
}

func newCertificateToken(cfg Config, h *http.Client) (*certificateToken, error) {
	if !guidRE.MatchString(cfg.Tenant) || !guidRE.MatchString(cfg.Application) {
		return nil, errors.New("tenant and application must be GUIDs")
	}
	certPEM, err := os.ReadFile(cfg.CertificateFile)
	if err != nil {
		return nil, errors.New("cannot read certificate PEM")
	}
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("expected a PEM certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, errors.New("invalid certificate")
	}
	if time.Now().Before(cert.NotBefore) || !time.Now().Before(cert.NotAfter) {
		return nil, errors.New("certificate is not currently valid")
	}
	st, err := os.Stat(cfg.PrivateKeyFile)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 {
		return nil, errors.New("private key must be a regular file readable only by its owner (chmod 600)")
	}
	keyPEM, err := os.ReadFile(cfg.PrivateKeyFile)
	if err != nil {
		return nil, errors.New("cannot read private key PEM")
	}
	defer clear(keyPEM)
	kb, _ := pem.Decode(keyPEM)
	if kb == nil {
		return nil, errors.New("expected a PEM private key")
	}
	defer clear(kb.Bytes)
	var key *rsa.PrivateKey
	if kb.Type == "RSA PRIVATE KEY" {
		key, err = x509.ParsePKCS1PrivateKey(kb.Bytes)
	} else {
		var k any
		k, err = x509.ParsePKCS8PrivateKey(kb.Bytes)
		key, _ = k.(*rsa.PrivateKey)
	}
	if err != nil || key == nil || key.N.BitLen() < 2048 {
		return nil, errors.New("expected an RSA private key of at least 2048 bits (PKCS1 or PKCS8 PEM)")
	}
	public, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok || public.N.Cmp(key.N) != 0 || public.E != key.E {
		return nil, errors.New("certificate and private key do not match")
	}
	thumb := sha256.Sum256(cert.Raw)
	opts := (&jose.SignerOptions{}).WithType("JWT").WithHeader("x5t#S256", base64.RawURLEncoding.EncodeToString(thumb[:]))
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.PS256, Key: key}, opts)
	if err != nil {
		return nil, errors.New("cannot initialize certificate signer")
	}
	endpoint := "https://login.microsoftonline.com/" + strings.ToLower(cfg.Tenant) + "/oauth2/v2.0/token"
	return &certificateToken{tenant: strings.ToLower(cfg.Tenant), app: strings.ToLower(cfg.Application), endpoint: endpoint, signer: signer, http: h}, nil
}

func (t *certificateToken) assertion() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", errors.New("cannot generate assertion ID")
	}
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	now := time.Now()
	return jwt.Signed(t.signer).Claims(jwt.Claims{Issuer: t.app, Subject: t.app, Audience: jwt.Audience{t.endpoint},
		ID: fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:]), NotBefore: jwt.NewNumericDate(now.Add(-30 * time.Second)), IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(5 * time.Minute))}).Serialize()
}

func (t *certificateToken) token(ctx context.Context, refused string) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cached != "" && t.cached != refused && time.Until(t.expires) > time.Minute {
		return t.cached, nil
	}
	assertion, err := t.assertion()
	if err != nil {
		return "", errors.New("cannot sign application assertion")
	}
	form := url.Values{"client_id": {t.app}, "grant_type": {"client_credentials"}, "scope": {"https://graph.microsoft.com/.default"},
		"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"}, "client_assertion": {assertion}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", errors.New("cannot build application authentication request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := t.http.Do(req)
	if err != nil {
		return "", errors.New("application authentication request failed")
	}
	defer res.Body.Close()
	var a struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		Error       string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&a); err != nil {
		return "", errors.New("invalid application authentication response")
	}
	if res.StatusCode != 200 || a.Error != "" || a.AccessToken == "" || a.ExpiresIn <= 0 {
		return "", &APIError{Status: res.StatusCode, Code: safeCode(a.Error)}
	}
	t.cached, t.expires = a.AccessToken, time.Now().Add(time.Duration(a.ExpiresIn)*time.Second)
	return t.cached, nil
}
