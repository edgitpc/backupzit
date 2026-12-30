package m365native

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const graphEndpoint = "https://graph.microsoft.com/v1.0"
const maxResponse = 128 << 20 // lab bound, not a production large-message implementation
const MaxSample = 20

// APIError omits response messages and URLs: import URLs are bearer credentials.
type APIError struct {
	Status int
	Code   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("Microsoft request failed: HTTP %d (%s)", e.Status, e.Code)
}

var codeRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)

func safeCode(s string) string {
	if codeRE.MatchString(s) {
		return s
	}
	return "upstream_error"
}

type Client struct {
	auth       *certificateToken
	http       *http.Client
	graph      string
	importHost string
}

func NewClient(cfg Config) (*Client, error) {
	h := &http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	auth, err := newCertificateToken(cfg, h)
	if err != nil {
		return nil, err
	}
	return &Client{auth: auth, http: h, graph: graphEndpoint, importHost: "outlook.office365.com"}, nil
}
func (c *Client) Tenant() string { return c.auth.tenant }
func (c *Client) Close() {
	c.http.CloseIdleConnections()
	c.auth.mu.Lock()
	c.auth.cached = ""
	c.auth.mu.Unlock()
}

func (c *Client) graphJSON(ctx context.Context, method, path string, body, out any, readOnly bool) error {
	return c.graphJSONHeaders(ctx, method, path, body, out, readOnly, nil)
}

func (c *Client) graphJSONHeaders(ctx context.Context, method, path string, body, out any, readOnly bool, headers http.Header) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return errors.New("cannot encode Microsoft request")
	}
	if body == nil {
		raw = nil
	}
	refused := ""
	for attempt := 0; attempt < 4; attempt++ {
		tok, err := c.auth.token(ctx, refused)
		if err != nil {
			return err
		}
		status, header, data, err := c.exchangeHeaders(ctx, method, c.graph+path, raw, tok, headers)
		if err != nil {
			return err
		} // never replay an uncertain write
		if status == 401 && refused == "" {
			refused = tok
			continue
		} // a rejected token made no write
		if readOnly && (status == 429 || status == 503) && attempt < 3 {
			wait := time.Duration(1<<attempt) * time.Second
			if n, e := strconv.Atoi(header.Get("Retry-After")); e == nil && n >= 0 {
				wait = time.Duration(n) * time.Second
			} else if when, e := http.ParseTime(header.Get("Retry-After")); e == nil {
				wait = max(time.Until(when), time.Duration(0))
			}
			if wait > time.Minute {
				return &APIError{Status: status, Code: "retry_later"}
			}
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
			continue
		}
		return decodeResponse(status, data, out)
	}
	return errors.New("Microsoft retry limit reached")
}

func (c *Client) exchange(ctx context.Context, method, address string, body []byte, token string) (int, http.Header, []byte, error) {
	return c.exchangeHeaders(ctx, method, address, body, token, nil)
}

func (c *Client) exchangeHeaders(ctx context.Context, method, address string, body []byte, token string, headers http.Header) (int, http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, errors.New("invalid Microsoft request")
	}
	for k, vs := range headers {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return 0, nil, nil, errors.New("Microsoft request interrupted; a write may have completed: inspect the destination before retrying")
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil || len(b) > maxResponse {
		return 0, nil, nil, errors.New("Microsoft response unreadable or larger than the lab limit; inspect the destination if this was a write")
	}
	return res.StatusCode, res.Header, b, nil
}
func decodeResponse(status int, b []byte, out any) error {
	if status < 200 || status >= 300 {
		var x struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(b, &x)
		return &APIError{Status: status, Code: safeCode(x.Error.Code)}
	}
	if out != nil && json.Unmarshal(b, out) != nil {
		return errors.New("invalid Microsoft response; inspect the destination if this was a write")
	}
	return nil
}
func mailboxPath(id string) (string, error) {
	if id == "" || strings.ContainsAny(id, "\r\n\x00") {
		return "", errors.New("missing or invalid mailbox ID")
	}
	return "/admin/exchange/mailboxes/" + url.PathEscape(id), nil
}

func (c *Client) PrimaryMailbox(ctx context.Context, user string) (string, error) {
	if !strings.Contains(user, "@") || strings.ContainsAny(user, "/\\\r\n\x00") {
		return "", errors.New("enter a user principal name")
	}
	var x struct {
		ID string `json:"primaryMailboxId"`
	}
	err := c.graphJSON(ctx, "GET", "/users/"+url.PathEscape(user)+"/settings/exchange", nil, &x, true)
	if err == nil && x.ID == "" {
		err = errors.New("Microsoft returned no primary mailbox ID")
	}
	return x.ID, err
}

type Folder struct {
	ID     string `json:"id"`
	Name   string `json:"displayName"`
	Type   string `json:"type"`
	Count  int    `json:"totalItemCount"`
	Parent string `json:"parentFolderId,omitempty"`
}
type Item struct {
	ID        string `json:"id"`
	ChangeKey string `json:"changeKey"`
	Type      string `json:"type"`
	Size      uint64 `json:"size"`
}

// readCollection follows only same-mailbox next links. It never trusts a host,
// an arbitrary Graph path or an endless next-link cycle from a response.
func readCollection[T any](ctx context.Context, c *Client, path string, limit int) ([]T, error) {
	initial, err := url.Parse(path)
	if err != nil {
		return nil, errors.New("invalid initial mailbox collection")
	}
	want, err := nativeCollection(initial.EscapedPath())
	if err != nil {
		return nil, err
	}
	var all []T
	seen := map[string]bool{}
	for path != "" {
		if seen[path] || len(seen) >= 1000 {
			return nil, errors.New("invalid or excessive Microsoft pagination")
		}
		seen[path] = true
		var page struct {
			Value []T    `json:"value"`
			Next  string `json:"@odata.nextLink"`
		}
		if err := c.graphJSON(ctx, "GET", path, nil, &page, true); err != nil {
			return nil, err
		}
		all = append(all, page.Value...)
		if len(all) >= limit {
			return all[:limit], nil
		}
		if page.Next == "" {
			break
		}
		path, err = nextCollectionPath(c.graph, path, page.Next, want)
		if err != nil {
			return nil, err
		}
	}
	return all, nil
}
func (c *Client) Folders(ctx context.Context, mailbox string) ([]Folder, error) {
	p, e := mailboxPath(mailbox)
	if e != nil {
		return nil, e
	}
	folders, err := readCollection[Folder](ctx, c, p+"/folders", 10001)
	if err == nil && len(folders) > 10000 {
		return nil, errors.New("mailbox exceeds lab folder limit")
	}
	return folders, err
}
func (c *Client) Items(ctx context.Context, mailbox, folder string, limit int) ([]Item, error) {
	if limit < 1 || limit > MaxSample || folder == "" {
		return nil, errors.New("choose a folder and a sample size from 1 to 20")
	}
	p, e := mailboxPath(mailbox)
	if e != nil {
		return nil, e
	}
	return readCollection[Item](ctx, c, p+"/folders/"+url.PathEscape(folder)+"/items?$top="+strconv.Itoa(limit), limit)
}

type ExportedItem struct {
	ItemID    string          `json:"itemId"`
	ChangeKey string          `json:"changeKey"`
	Data      string          `json:"data"`
	Error     json.RawMessage `json:"error,omitempty"`
}

func (c *Client) Export(ctx context.Context, mailbox string, items []Item) ([]ExportedItem, error) {
	if len(items) < 1 || len(items) > MaxSample {
		return nil, errors.New("export sample must contain 1 to 20 items")
	}
	ids := make([]string, len(items))
	want := map[string]string{}
	for i, x := range items {
		if x.ID == "" || !strings.HasPrefix(x.Type, "IPM.Note") {
			return nil, errors.New("the lab exports mail messages only")
		}
		if _, ok := want[x.ID]; ok {
			return nil, errors.New("duplicate source item")
		}
		ids[i] = x.ID
		want[x.ID] = x.ChangeKey
	}
	p, e := mailboxPath(mailbox)
	if e != nil {
		return nil, e
	}
	var x struct {
		Value []ExportedItem `json:"value"`
	}
	if e := c.graphJSON(ctx, "POST", p+"/exportItems", map[string]any{"itemIds": ids}, &x, true); e != nil {
		return nil, e
	}
	if len(x.Value) != len(items) {
		return nil, errors.New("incomplete export; no complete sample was captured")
	}
	seen := map[string]bool{}
	for _, v := range x.Value {
		key, ok := want[v.ItemID]
		if !ok || seen[v.ItemID] || v.Data == "" || (len(v.Error) > 0 && string(v.Error) != "null") || v.ChangeKey == "" || (key != "" && key != v.ChangeKey) {
			return nil, errors.New("export missing, changed, duplicated or failed an item; repeat capture from a stable test folder")
		}
		seen[v.ItemID] = true
		if b, e := base64.StdEncoding.DecodeString(v.Data); e != nil || len(b) == 0 {
			return nil, errors.New("invalid exported item data")
		}
	}
	return x.Value, nil
}

// CreateMailFolder only adds a new normal mail folder. There is deliberately no
// update, delete, send, move or import-update method in this experimental client.
func (c *Client) CreateMailFolder(ctx context.Context, mailbox, name string) (Folder, error) {
	var f Folder
	p, e := mailboxPath(mailbox)
	if e != nil {
		return f, e
	}
	if !strings.HasPrefix(name, "BackupZit lab ") || strings.ContainsAny(name, "\r\n\x00") {
		return f, errors.New("restore folder must have the lab prefix")
	}
	e = c.graphJSON(ctx, "POST", p+"/folders", map[string]any{"displayName": name, "type": "IPF.Note", "isHidden": false}, &f, false)
	if e == nil && (f.ID == "" || f.Type != "IPF.Note" || f.Name != name) {
		e = errors.New("Microsoft did not confirm the new mail folder")
	}
	return f, e
}

type importSession struct {
	URL     string    `json:"importUrl"`
	Expires time.Time `json:"expirationDateTime"`
}

func (c *Client) newImport(ctx context.Context, mailbox string) (importSession, error) {
	var s importSession
	p, e := mailboxPath(mailbox)
	if e != nil {
		return s, e
	}
	e = c.graphJSON(ctx, "POST", p+"/createImportSession", nil, &s, false)
	if e != nil {
		return s, e
	}
	u, e := url.Parse(s.URL)
	if e != nil || u.User != nil || u.Scheme != "https" || u.Host != c.importHost || u.Fragment != "" || u.Path != "/api/gv1.0/Mailboxes('"+mailbox+"')/importItem" || u.Query().Get("authtoken") == "" || time.Until(s.Expires) < 10*time.Second {
		return importSession{}, errors.New("refused invalid, expired or unexpected mailbox import session")
	}
	return s, nil
}

type ImportResult struct {
	ItemID    string `json:"itemId"`
	ChangeKey string `json:"changeKey"`
}

func (c *Client) importCreate(ctx context.Context, s importSession, folder string, data []byte) (ImportResult, error) {
	var x ImportResult
	if folder == "" || len(data) == 0 || time.Until(s.Expires) < 10*time.Second {
		return x, errors.New("invalid item or expired import session")
	}
	body, _ := json.Marshal(map[string]string{"FolderId": folder, "Mode": "create", "Data": base64.StdEncoding.EncodeToString(data)})
	status, _, b, e := c.exchange(ctx, "POST", s.URL, body, "") // preauthenticated URL; no Graph bearer token
	if e != nil {
		return x, e
	}
	if e = decodeResponse(status, b, &x); e != nil {
		return x, e
	}
	if x.ItemID == "" || x.ChangeKey == "" {
		return x, errors.New("Microsoft did not confirm the imported item; inspect destination before retrying")
	}
	return x, nil
}
