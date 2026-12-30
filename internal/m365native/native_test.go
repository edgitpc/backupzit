package m365native

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const testTenant = "11111111-2222-4333-8444-555555555555"
const testApp = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
const sourceBox = "MBX:source@tenant"
const targetBox = "MBX:target@tenant"

type fakeExchange struct {
	client                             *Client
	server                             *httptest.Server
	cfg                                Config
	tokenCalls, folderCreates, imports int
	bodyCalls                          int
	htmlCalls                          int
	next                               string
	importAddress                      string
	expire                             bool
	exportFailure                      string
	previewFailure                     string
	failImport                         bool
	throttle                           bool
	imported                           [][]byte
	payloads                           map[string][]byte
	verificationFailure                string
	sourceVersionReads                 int
}

func makeCertificate(t *testing.T) (Config, *rsa.PrivateKey, []byte) {
	t.Helper()
	key, e := rsa.GenerateKey(rand.Reader, 2048)
	if e != nil {
		t.Fatal(e)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "BackupZit lab test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
	der, e := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	cp, kp := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if e = os.WriteFile(cp, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(kp, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0600); e != nil {
		t.Fatal(e)
	}
	return Config{Tenant: testTenant, Application: testApp, CertificateFile: cp, PrivateKeyFile: kp}, key, der
}

func newFakeExchange(t *testing.T) *fakeExchange {
	t.Helper()
	cfg, key, der := makeCertificate(t)
	x := &fakeExchange{cfg: cfg, payloads: map[string][]byte{"item1": []byte("opaque sample: subject, received date, flags, attachment bytes\x00\xff"), "item2": []byte("opaque signed MIME message with inline image\x00\x01")}}
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		j := func(status int, v any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(v)
		}
		p := r.URL.Path
		if p == "/token" {
			x.tokenCalls++
			_ = r.ParseForm()
			if r.Form.Get("grant_type") != "client_credentials" || r.Form.Get("client_id") != testApp || r.Form.Get("client_secret") != "" || r.Form.Get("scope") != "https://graph.microsoft.com/.default" || r.Form.Get("client_assertion_type") != "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" {
				t.Error("not certificate application authentication")
			}
			parsed, e := jwt.ParseSigned(r.Form.Get("client_assertion"), []jose.SignatureAlgorithm{jose.PS256})
			if e != nil {
				t.Error(e)
				j(401, map[string]string{"error": "invalid_client"})
				return
			}
			var claims jwt.Claims
			if e = parsed.Claims(&key.PublicKey, &claims); e != nil {
				t.Error(e)
			}
			if e = claims.Validate(jwt.Expected{Issuer: testApp, Subject: testApp, AnyAudience: jwt.Audience{srv.URL + "/token"}, Time: time.Now()}); e != nil {
				t.Error(e)
			}
			if claims.ID == "" || int64(*claims.Expiry)-int64(*claims.IssuedAt) > 300 {
				t.Error("invalid assertion lifetime/ID")
			}
			sum := sha256.Sum256(der)
			if parsed.Headers[0].ExtraHeaders["x5t#S256"] != base64.RawURLEncoding.EncodeToString(sum[:]) {
				t.Error("incorrect certificate thumbprint")
			}
			j(200, map[string]any{"access_token": "SECRET-graph-token", "expires_in": 3600})
			return
		}
		if strings.Contains(p, "/importItem") {
			x.imports++
			if r.Method != "POST" || r.Header.Get("Authorization") != "" {
				t.Error("Graph token leaked to preauthenticated import URL")
			}
			var b map[string]string
			_ = json.NewDecoder(r.Body).Decode(&b)
			if len(b) != 3 || b["FolderId"] != "created-folder" || b["Mode"] != "create" {
				t.Error("import was not create-only in the new folder")
			}
			data, e := base64.StdEncoding.DecodeString(b["Data"])
			if e != nil {
				t.Error(e)
			}
			x.imported = append(x.imported, data)
			if x.failImport {
				j(503, map[string]any{"error": map[string]string{"code": "temporarilyUnavailable"}})
				return
			}
			j(200, ImportResult{ItemID: fmt.Sprint("new-", x.imports), ChangeKey: "new-key"})
			return
		}
		if r.Header.Get("Authorization") != "Bearer SECRET-graph-token" {
			t.Error("missing Graph application token")
		}
		root := "/v1.0/admin/exchange/mailboxes/"
		switch {
		case strings.HasSuffix(p, "/settings/exchange"):
			box := sourceBox
			if strings.Contains(p, "target@") {
				box = targetBox
			}
			j(200, map[string]string{"primaryMailboxId": box})
		case r.Method == "GET" && strings.HasSuffix(p, "/attachments"):
			data := []byte("file attachment bytes\x00\xff")
			if x.verificationFailure == "changed-bytes" && strings.Contains(p, "target@") {
				data[0] ^= 1
			}
			var list []map[string]any
			a := map[string]any{"@odata.type": "#microsoft.graph.fileAttachment", "id": "file1", "name": "test.bin", "contentType": "application/octet-stream", "isInline": false, "contentBytes": base64.StdEncoding.EncodeToString(data)}
			if x.verificationFailure == "unsupported" {
				a["@odata.type"] = "#microsoft.graph.itemAttachment"
			}
			if x.verificationFailure == "missing-bytes" {
				delete(a, "contentBytes")
			}
			if x.verificationFailure != "no-files" {
				list = append(list, a)
			}
			next := ""
			if x.verificationFailure == "next-page" {
				next = "https://evil.example/SECRET"
			}
			j(200, map[string]any{"value": list, "@odata.nextLink": next})
		case r.Method == "GET" && strings.HasPrefix(p, "/v1.0/users/") && r.URL.Query().Get("$select") == "id,changeKey,parentFolderId":
			id := p[strings.LastIndex(p, "/")+1:]
			ck := "new-key"
			parent := "outlook-folder-namespace"
			if strings.Contains(p, "source@") {
				ck = "ck1"
				if id == "item2" {
					ck = "ck2"
				}
				x.sourceVersionReads++
				if x.verificationFailure == "source-changed" && x.sourceVersionReads > 1 {
					ck = "changed"
				}
				if x.verificationFailure == "stale-source" {
					ck = "stale"
				}
			}
			j(200, map[string]string{"id": id, "changeKey": ck, "parentFolderId": parent})
		case r.Method == "GET" && strings.HasPrefix(p, "/v1.0/users/") && strings.Contains(p, "/messages/"):
			format := "text"
			if r.Header.Get("Prefer") == `outlook.body-content-type="html"` {
				format = "html"
				x.htmlCalls++
			} else {
				x.bodyCalls++
			}
			if !strings.HasPrefix(p, "/v1.0/users/source@example.test/messages/") || r.URL.Query().Get("$select") != "id,changeKey,body" || r.Header.Get("Prefer") != `outlook.body-content-type="`+format+`"` {
				t.Error("body request lacks source scope or text preference")
			}
			id := p[strings.LastIndex(p, "/")+1:]
			ck := "ck1"
			if id == "item2" {
				ck = "ck2"
			}
			text := "Graph plain text body " + id + " <script>not executable</script>"
			if x.previewFailure == "body-long" {
				text = strings.Repeat("α", maxPreviewBody)
			}
			if x.previewFailure == "body-empty" {
				text = ""
			}
			if format == "html" {
				text = "<!doctype html><html><body><p><strong>Formatted message " + id + "</strong></p><table><tr><td>Cell</td></tr></table><img src=\"https://example.test/remote.png\"></body></html>"
			}
			if format == "html" && x.previewFailure == "html-long" {
				text = strings.Repeat("<p>α</p>", maxPreviewHTML)
			}
			if format == "html" && x.previewFailure == "html-changed" {
				ck = "new-key"
			}
			if x.previewFailure == "body-empty" {
				text = ""
			}
			body := map[string]any{"contentType": format, "content": text}
			if x.previewFailure == "body-html" && format == "text" {
				body["contentType"] = "html"
			}
			if x.previewFailure == "body-no-content" {
				delete(body, "content")
			}
			if x.previewFailure == "body-omitted" {
				body = nil
			}
			if x.previewFailure == "body-changed" {
				ck = "new-key"
			}
			if x.previewFailure == "body-other-id" {
				id = "different-item"
			}
			if x.previewFailure == "body-forbidden" {
				j(403, map[string]any{"error": map[string]string{"code": "ErrorAccessDenied", "message": "SECRET-body-token"}})
				return
			}
			if x.previewFailure == "body-redirect" {
				w.Header().Set("Location", "https://evil.example/SECRET-body-token")
				w.WriteHeader(302)
				return
			}
			j(200, map[string]any{"id": id, "changeKey": ck, "body": body})
		case r.Method == "GET" && strings.HasSuffix(p, "/folders"):
			if x.throttle {
				x.throttle = false
				w.Header().Set("Retry-After", "0")
				j(429, map[string]any{"error": map[string]string{"code": "TooManyRequests"}})
				return
			}
			next := x.next
			if r.URL.Query().Get("$skip") != "" {
				next = ""
			}
			j(200, map[string]any{"value": []Folder{{ID: "source-folder", Name: "Test messages", Type: "IPF.Note", Count: 2}}, "@odata.nextLink": next})

		case r.Method == "GET" && strings.Contains(p, "/items/"):
			id := p[strings.LastIndex(p, "/")+1:]
			ck := "ck1"
			if id == "item2" {
				ck = "ck2"
			}
			if x.previewFailure == "changed" {
				ck = "new-key"
			}
			filter := r.URL.Query().Get("$expand")
			var props []map[string]string
			for _, property := range previewProperties {
				if filter != "singleValueExtendedProperties($filter=id eq '"+property+"')" {
					continue
				}
				values := map[string]string{"String 0x0037": "Subject <script>alert('x')</script> " + id, "String 0x0C1A": "Sender", "String 0x5D01": "sender@example.test", "String 0x0E04": "Recipient", "SystemTime 0x0E06": "2026-12-30T07:00:00Z", "Integer 0x0E07": "17", "String 0x1000": "Captured plain text body <img src=https://evil.example/track>"}
				if x.previewFailure == "long-body" {
					values["String 0x1000"] = strings.Repeat("α", maxPreviewBody)
				}
				if strings.HasPrefix(x.previewFailure, "body-") {
					delete(values, "String 0x1000")
				}
				if value, ok := values[property]; ok {
					props = append(props, map[string]string{"id": property, "value": value})
				}
			}
			if x.previewFailure == "compact-tags" {
				for _, prop := range props {
					parts := strings.Split(prop["id"], " 0x")
					n, _ := strconv.ParseUint(parts[1], 16, 32)
					prop["id"] = fmt.Sprintf("%s 0x%x", parts[0], n)
				}
			}
			if x.previewFailure == "wrong-property" {
				props = []map[string]string{{"id": "String 0xBEEF", "value": "unexpected"}}
			}
			j(200, map[string]any{"id": id, "changeKey": ck, "singleValueExtendedProperties": props})
		case r.Method == "GET" && strings.HasSuffix(p, "/items"):
			if strings.Contains(p, "/"+targetBox+"/folders/created-folder/") {
				var items []Item
				for i := 0; i < x.imports; i++ {
					if x.verificationFailure != "missing-target" {
						items = append(items, Item{ID: fmt.Sprint("new-", i+1), ChangeKey: "new-key", Type: "IPM.Note"})
					}
				}
				j(200, map[string]any{"value": items})
				return
			}
			j(200, map[string]any{"value": []Item{{ID: "item1", ChangeKey: "ck1", Type: "IPM.Note", Size: 100}, {ID: "item2", ChangeKey: "ck2", Type: "IPM.Note.SMIME", Size: 150}}})
		case r.Method == "POST" && p == root+sourceBox+"/exportItems":
			var b struct {
				IDs []string `json:"itemIds"`
			}
			_ = json.NewDecoder(r.Body).Decode(&b)
			var list []ExportedItem
			for _, id := range b.IDs {
				key := "ck1"
				if id == "item2" {
					key = "ck2"
				}
				list = append(list, ExportedItem{ItemID: id, ChangeKey: key, Data: base64.StdEncoding.EncodeToString(x.payloads[id])})
			}
			switch x.exportFailure {
			case "missing":
				list = list[:1]
			case "changed":
				list[0].ChangeKey = "changed"
			case "duplicate":
				list[1] = list[0]
			case "error":
				list[0].Error = json.RawMessage(`{"code":"AccessDenied"}`)
			case "bad-data":
				list[0].Data = "%%%"
			}
			j(200, map[string]any{"value": list})
		case r.Method == "POST" && p == root+targetBox+"/folders":
			x.folderCreates++
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			if b["type"] != "IPF.Note" || !strings.HasPrefix(fmt.Sprint(b["displayName"]), "BackupZit lab ") {
				t.Error("not a new normal mail folder")
			}
			j(201, Folder{ID: "created-folder", Name: fmt.Sprint(b["displayName"]), Type: "IPF.Note"})
		case r.Method == "POST" && p == root+targetBox+"/createImportSession":
			address := srv.URL + "/api/gv1.0/Mailboxes('" + targetBox + "')/importItem?authtoken=SECRET-import-token"
			if x.importAddress != "" {
				address = x.importAddress
			}
			expires := time.Now().Add(time.Hour)
			if x.expire {
				expires = time.Now().Add(-time.Hour)
			}
			j(200, map[string]any{"importUrl": address, "expirationDateTime": expires})
		default:
			t.Errorf("unexpected call %s %s", r.Method, p)
			j(400, map[string]any{"error": map[string]string{"code": "unexpected"}})
		}
	}))
	x.server = srv
	t.Cleanup(srv.Close)
	c, e := NewClient(cfg)
	if e != nil {
		t.Fatal(e)
	}
	h := srv.Client()
	h.Timeout = time.Minute
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c.http, c.auth.http = h, h
	c.graph = srv.URL + "/v1.0"
	c.auth.endpoint = srv.URL + "/token"
	c.importHost = strings.TrimPrefix(srv.URL, "https://")
	x.client = c
	t.Cleanup(c.Close)
	return x
}

func capture(t *testing.T, x *fakeExchange) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "sample")
	if _, e := x.client.CaptureSample(context.Background(), sourceBox, "source-folder", dir, 2); e != nil {
		t.Fatal(e)
	}
	return dir
}

func TestNativeCertificateExportImportRoundTrip(t *testing.T) {
	x := newFakeExchange(t)
	ctx := context.Background()
	id, e := x.client.PrimaryMailbox(ctx, "source@example.test")
	if e != nil || id != sourceBox {
		t.Fatal(id, e)
	}
	folders, e := x.client.Folders(ctx, id)
	if e != nil || len(folders) != 1 {
		t.Fatal(folders, e)
	}
	dir := capture(t, x)
	b, payloads, e := LoadBundle(dir)
	if e != nil || len(b.Items) != 2 || len(payloads) != 2 {
		t.Fatal(e)
	}
	if x.folderCreates != 0 || x.imports != 0 {
		t.Fatal("capture modified tenant data")
	}
	for _, it := range b.Items {
		st, e := os.Stat(filepath.Join(dir, it.File))
		if e != nil || st.Mode().Perm() != 0600 {
			t.Fatal("capture not private", e)
		}
	}
	journal := filepath.Join(t.TempDir(), "restore.jsonl")
	res, e := x.client.RestoreSample(ctx, dir, "target@example.test", journal)
	if e != nil || res.Restored != 2 || res.Folder.ID != "created-folder" || x.imports != 2 || x.folderCreates != 1 {
		t.Fatalf("result %+v %v", res, e)
	}
	if x.tokenCalls != 1 {
		t.Errorf("token was not reused: %d calls", x.tokenCalls)
	}
	seen := map[string]bool{}
	for _, p := range x.imported {
		seen[string(p)] = true
	}
	for _, p := range x.payloads {
		if !seen[string(p)] {
			t.Fatal("export bytes changed before import")
		}
	}
	log, _ := os.ReadFile(journal)
	if !strings.Contains(string(log), `"phase":"complete"`) || strings.Contains(string(log), "SECRET-") || strings.Contains(string(log), "authtoken") {
		t.Fatal("incorrect or sensitive journal")
	}
}

func TestNativeIncompleteExportNeverCommits(t *testing.T) {
	x := newFakeExchange(t)
	for _, failure := range []string{"missing", "changed", "duplicate", "error", "bad-data"} {
		x.exportFailure = failure
		dir := filepath.Join(t.TempDir(), "sample")
		if _, e := x.client.CaptureSample(context.Background(), sourceBox, "source-folder", dir, 2); e == nil {
			t.Errorf("accepted %s export", failure)
		}
		if _, e := os.Stat(filepath.Join(dir, "manifest.json")); !os.IsNotExist(e) {
			t.Fatal("failed export published a manifest")
		}
	}
}

func TestNativeBundleIntegrityAndTenant(t *testing.T) {
	x := newFakeExchange(t)
	ctx := context.Background()
	for _, bad := range []string{"data", "path", "tenant", "symlink"} {
		dir := capture(t, x)
		raw, _ := os.ReadFile(filepath.Join(dir, "manifest.json"))
		var b Bundle
		_ = json.Unmarshal(raw, &b)
		switch bad {
		case "data":
			_ = os.WriteFile(filepath.Join(dir, "01.fts"), []byte("changed"), 0600)
		case "path":
			b.Items[0].File = "../outside.fts"
		case "tenant":
			b.Tenant = "22222222-2222-4333-8444-555555555555"
		case "symlink":
			_ = os.Remove(filepath.Join(dir, "01.fts"))
			if e := os.Symlink(filepath.Join(dir, "02.fts"), filepath.Join(dir, "01.fts")); e != nil {
				t.Fatal(e)
			}
		}
		data, _ := json.Marshal(b)
		_ = os.WriteFile(filepath.Join(dir, "manifest.json"), data, 0600)
		if _, e := x.client.RestoreSample(ctx, dir, "target@example.test", filepath.Join(t.TempDir(), "restore.jsonl")); e == nil {
			t.Errorf("accepted %s", bad)
		}
		if x.folderCreates != 0 || x.imports != 0 {
			t.Fatal("invalid bundle caused tenant writes")
		}
	}
}

func TestNativeRefusesUntrustedLinks(t *testing.T) {
	x := newFakeExchange(t)
	ctx := context.Background()
	for _, link := range []string{"https://evil.example/steal", "https://graph.microsoft.com.evil.example/v1.0/admin/exchange/mailboxes/x/folders", x.server.URL + "/v1.0/admin/exchange/mailboxes/other/folders"} {
		x.next = link
		if _, e := x.client.Folders(ctx, sourceBox); e == nil {
			t.Errorf("followed untrusted next link %s", link)
		}
	}
	x.next = ""
	for _, link := range []string{"https://evil.example/importItem?authtoken=SECRET", x.server.URL + "/api/gv1.0/Mailboxes('other')/importItem?authtoken=SECRET", strings.ReplaceAll(x.server.URL, "https://", "http://") + "/api/gv1.0/Mailboxes('" + targetBox + "')/importItem?authtoken=SECRET"} {
		x.importAddress = link
		if _, e := x.client.newImport(ctx, targetBox); e == nil {
			t.Fatal("accepted untrusted import session")
		}
	}
	x.importAddress = ""
	x.expire = true
	if _, e := x.client.newImport(ctx, targetBox); e == nil {
		t.Fatal("accepted expired import session")
	}
}

func TestNativeUncertainImportIsNeverReplayed(t *testing.T) {
	x := newFakeExchange(t)
	dir := capture(t, x)
	x.failImport = true
	journal := filepath.Join(t.TempDir(), "restore.jsonl")
	res, e := x.client.RestoreSample(context.Background(), dir, "target@example.test", journal)
	if e == nil || x.imports != 1 || x.folderCreates != 1 || res.Restored != 0 {
		t.Fatalf("write replay or false success: %+v %v calls=%d", res, e, x.imports)
	}
	b, _ := os.ReadFile(journal)
	if !strings.Contains(string(b), "stopped-inspect-destination") || strings.Contains(string(b), "SECRET") {
		t.Fatal("failed write not safely recorded")
	}
}

func TestNativeReadThrottleAndCertificateValidation(t *testing.T) {
	x := newFakeExchange(t)
	x.throttle = true
	if _, e := x.client.Folders(context.Background(), sourceBox); e != nil {
		t.Fatal(e)
	}
	if e := os.Chmod(x.cfg.PrivateKeyFile, 0644); e != nil {
		t.Fatal(e)
	}
	if _, e := NewClient(x.cfg); e == nil {
		t.Fatal("accepted publicly-readable private key")
	}
	_ = os.Chmod(x.cfg.PrivateKeyFile, 0600)
	cfg := x.cfg
	cfg.Tenant = "common"
	if _, e := NewClient(cfg); e == nil {
		t.Fatal("accepted ambiguous tenant")
	}
	cfg = x.cfg
	other, key, _ := makeCertificate(t)
	_ = key
	cfg.PrivateKeyFile = other.PrivateKeyFile
	if _, e := NewClient(cfg); e == nil {
		t.Fatal("accepted mismatching certificate and key")
	}
}

func TestNativeAPIErrorNeverEchoesPayload(t *testing.T) {
	e := decodeResponse(401, []byte(`{"error":{"code":"invalid_request SECRET-token", "message":"SECRET-token https://host/?authtoken=SECRET"}}`), nil)
	if e == nil || strings.Contains(e.Error(), "SECRET") || strings.Contains(e.Error(), "https:") {
		t.Fatal("error exposed sensitive payload", e)
	}
}

func TestNativeSameMailboxPagination(t *testing.T) {
	x := newFakeExchange(t)
	x.next = x.server.URL + "/v1.0/admin/exchange/mailboxes/" + sourceBox + "/folders?$skip=1"
	folders, e := x.client.Folders(context.Background(), sourceBox)
	if e != nil || len(folders) != 2 {
		t.Fatalf("valid same-mailbox pagination: %v %v", folders, e)
	}
}
