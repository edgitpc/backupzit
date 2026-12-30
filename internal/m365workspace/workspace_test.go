package m365workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/max-zit/backupzit/internal/m365native"
)

const tenant = "11111111-2222-4333-8444-555555555555"
const origin = "http://127.0.0.1:8787"
const password = "0123456789abcdef0123456789abcdef"

func workspaceFixture(t *testing.T, restore RestoreFunc) (*Workspace, string) {
	return workspaceFixtureHTML(t, restore, "")
}
func workspaceFixtureHTML(t *testing.T, restore RestoreFunc, html string) (*Workspace, string) {
	t.Helper()
	root := t.TempDir()
	dir, key, capture := filepath.Join(root, "repo"), filepath.Join(root, "key"), filepath.Join(root, "capture")
	if e := os.Mkdir(capture, 0700); e != nil {
		t.Fatal(e)
	}
	data := []byte("opaque source payload")
	sum := sha256.Sum256(data)
	read := false
	preview := &m365native.MailPreview{Subject: "<script>alert('unsafe')</script>", SenderAddress: "sender@example.test", To: "Test recipient", Body: "Saved body <img src=https://evil.example/track>", BodyAvailable: true, Read: &read}
	b := m365native.Bundle{Version: 2, Tenant: tenant, Application: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", SourceUser: "source@example.test", SourceMailbox: "MBX:source", SourceFolder: "inbox", FolderName: "Inbox", Captured: time.Now().UTC(), Items: []m365native.StoredItem{{ID: "one", ChangeKey: "one-key", Type: "IPM.Note", File: "01.fts", Bytes: len(data), SHA256: hex.EncodeToString(sum[:]), Preview: preview}}}
	if html != "" {
		b.Version = 3
		b.Items[0].Preview.HTML = html
		b.Items[0].Preview.HTMLAvailable = true
	}
	raw, _ := json.Marshal(b)
	if e := os.WriteFile(filepath.Join(capture, "manifest.json"), raw, 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(capture, "01.fts"), data, 0600); e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	if e := m365native.InitRepository(ctx, dir, key); e != nil {
		t.Fatal(e)
	}
	saved, e := m365native.StoreSample(ctx, dir, key, capture)
	if e != nil {
		t.Fatal(e)
	}
	_ = os.Rename(capture, capture+"-unavailable")
	journals := filepath.Join(root, "journals")
	if e = os.Mkdir(journals, 0700); e != nil {
		t.Fatal(e)
	}
	w, e := New(Options{Repository: dir, KeyFile: key, Origin: origin, LoginToken: password, Tenant: tenant, Destinations: []string{"target@example.test"}, JournalDirectory: journals, Restore: restore})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(w.Close)
	return w, saved.Snapshot
}
func request(t *testing.T, w *Workspace, method, path string, body any, auth bool) *httptest.ResponseRecorder {
	t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	r := httptest.NewRequest(method, origin+path, bytes.NewReader(raw))
	r.Host = "127.0.0.1:8787"
	if method == "POST" {
		r.Header.Set("Origin", origin)
		r.Header.Set("X-Workspace-CSRF", w.csrf)
	}
	if auth {
		r.AddCookie(&http.Cookie{Name: "bz_native_workspace", Value: w.session})
	}
	out := httptest.NewRecorder()
	w.ServeHTTP(out, r)
	return out
}
func object(t *testing.T, r *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if r.Code != 200 {
		t.Fatalf("HTTP %d: %s", r.Code, r.Body.String())
	}
	var v map[string]any
	if e := json.Unmarshal(r.Body.Bytes(), &v); e != nil {
		t.Fatal(e)
	}
	return v
}
func TestWorkspaceReadsActualEncryptedSnapshotOffline(t *testing.T) {
	w, snapshot := workspaceFixture(t, nil)
	if r := request(t, w, "GET", "/api/catalog", nil, false); r.Code != 401 {
		t.Fatal("anonymous read", r.Code)
	}
	login := request(t, w, "POST", "/login", map[string]any{"token": password}, false)
	if login.Code != 200 || !strings.Contains(login.Header().Get("Set-Cookie"), "HttpOnly") || !strings.Contains(login.Header().Get("Set-Cookie"), "SameSite=Strict") {
		t.Fatal("login", login)
	}
	catalog := object(t, request(t, w, "GET", "/api/catalog", nil, true))
	if catalog["restoreEnabled"] != false || len(catalog["points"].([]any)) != 1 {
		t.Fatal(catalog)
	}
	result := request(t, w, "GET", "/api/point?id="+snapshot, nil, true)
	v := object(t, result)
	if v["snapshot"] != snapshot || !strings.Contains(result.Body.String(), "Saved body") || strings.Contains(result.Body.String(), "opaque source payload") {
		t.Fatal("did not load captured preview without leaking opaque bytes")
	}
	if strings.Contains(result.Body.String(), "<script>") || result.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("unsafe JSON or caching")
	}
	if request(t, w, "GET", "/api/point?id=latest", nil, true).Code != 422 {
		t.Fatal("ambiguous restore point accepted")
	}
	if request(t, w, "GET", "/api/restore", nil, true).Code != 404 {
		t.Fatal("GET queues mutation")
	}
	if request(t, w, "POST", "/api/plan", map[string]any{"snapshot": snapshot, "items": []string{"one"}, "destination": "target@example.test"}, true).Code != 403 {
		t.Fatal("browse mode allowed restore plan")
	}
}
func TestWorkspaceOriginHostCSRFAndRequestShape(t *testing.T) {
	w, _ := workspaceFixture(t, nil)
	for _, kind := range []string{"host", "origin", "csrf", "cross-site"} {
		r := httptest.NewRequest("POST", origin+"/api/plan", strings.NewReader(`{}`))
		r.Host = "127.0.0.1:8787"
		r.Header.Set("Origin", origin)
		r.Header.Set("X-Workspace-CSRF", w.csrf)
		r.AddCookie(&http.Cookie{Name: "bz_native_workspace", Value: w.session})
		switch kind {
		case "host":
			r.Host = "attacker.example"
		case "origin":
			r.Header.Set("Origin", "https://attacker.example")
		case "csrf":
			r.Header.Del("X-Workspace-CSRF")
		case "cross-site":
			r.Header.Set("Sec-Fetch-Site", "cross-site")
		}
		out := httptest.NewRecorder()
		w.ServeHTTP(out, r)
		if out.Code != 403 {
			t.Fatal(kind, out.Code)
		}
	}
	if request(t, w, "POST", "/login", map[string]string{"token": "wrong"}, false).Code != 401 {
		t.Fatal("wrong login accepted")
	}
	if request(t, w, "POST", "/login", map[string]string{"token": password, "extra": "field"}, false).Code != 400 {
		t.Fatal("unknown login fields accepted")
	}
	r := request(t, w, "GET", "/", nil, false)
	if !strings.Contains(r.Header().Get("Content-Security-Policy"), "default-src 'none'") || r.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatal("missing content isolation")
	}
}
func TestWorkspacePlanBindsVersionDestinationAndOneShotRestore(t *testing.T) {
	var calls atomic.Int32
	w, snapshot := workspaceFixture(t, func(ctx context.Context, s string, ids []string, d, j string, progress func(m365native.RestoreProgress)) (m365native.RestoreResult, error) {
		calls.Add(1)
		if len(s) != 64 || len(ids) != 1 || ids[0] != "one" || d != "target@example.test" || !strings.HasSuffix(j, ".jsonl") {
			t.Error("plan not bound")
		}
		progress(m365native.RestoreProgress{Phase: "folder-created", FolderName: "BackupZit lab test"})
		progress(m365native.RestoreProgress{Phase: "importing", SourceID: "one"})
		progress(m365native.RestoreProgress{Phase: "imported", SourceID: "one", ImportedID: "new-one"})
		return m365native.RestoreResult{Restored: 1}, nil
	})
	for _, body := range []map[string]any{
		{"snapshot": snapshot, "items": []string{"one"}, "destination": "other@example.test"},
		{"snapshot": snapshot, "items": []string{"missing"}, "destination": "target@example.test"},
		{"snapshot": snapshot, "items": []string{"one", "one"}, "destination": "target@example.test"},
		{"snapshot": "latest", "items": []string{"one"}, "destination": "target@example.test"},
	} {
		if request(t, w, "POST", "/api/plan", body, true).Code == 200 {
			t.Fatal("invalid plan accepted", body)
		}
	}
	plan := object(t, request(t, w, "POST", "/api/plan", map[string]any{"snapshot": snapshot, "items": []string{"one"}, "destination": "target@example.test"}, true))
	if calls.Load() != 0 {
		t.Fatal("plan wrote tenant data")
	}
	if request(t, w, "POST", "/api/restore", map[string]any{"plan": plan["id"], "confirm": false}, true).Code != 409 {
		t.Fatal("unconfirmed write")
	}
	run := object(t, request(t, w, "POST", "/api/restore", map[string]any{"plan": plan["id"], "confirm": true}, true))
	if request(t, w, "POST", "/api/restore", map[string]any{"plan": plan["id"], "confirm": true}, true).Code != 409 {
		t.Fatal("plan replayed")
	}
	var status map[string]any
	for i := 0; i < 100; i++ {
		status = object(t, request(t, w, "GET", "/api/run?id="+run["id"].(string), nil, true))
		if status["status"] != "running" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if status["status"] != "acknowledged" || status["acknowledged"] != float64(1) || status["verified"] != float64(0) || calls.Load() != 1 {
		t.Fatal(status, calls.Load())
	}
	if request(t, w, "POST", "/api/restore", map[string]any{"plan": plan["id"], "confirm": true, "destination": "other@example.test"}, true).Code != 400 {
		t.Fatal("plan overridden at submit")
	}
}
func TestWorkspaceUncertainWritesRemainVisible(t *testing.T) {
	w, snapshot := workspaceFixture(t, func(ctx context.Context, s string, ids []string, d, j string, progress func(m365native.RestoreProgress)) (m365native.RestoreResult, error) {
		progress(m365native.RestoreProgress{Phase: "importing", SourceID: "one"})
		return m365native.RestoreResult{}, io.ErrUnexpectedEOF
	})
	p := object(t, request(t, w, "POST", "/api/plan", map[string]any{"snapshot": snapshot, "items": []string{"one"}, "destination": "target@example.test"}, true))
	run := object(t, request(t, w, "POST", "/api/restore", map[string]any{"plan": p["id"], "confirm": true}, true))
	var state map[string]any
	for i := 0; i < 100; i++ {
		state = object(t, request(t, w, "GET", "/api/run?id="+run["id"].(string), nil, true))
		if state["status"] != "running" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if state["status"] != "stopped" || state["acknowledged"] != float64(0) || state["items"].([]any)[0].(map[string]any)["status"] != "uncertain" {
		t.Fatal(state)
	}
}
func TestWorkspaceRefusesExposedListener(t *testing.T) {
	for _, address := range []string{"http://0.0.0.0:8787", "http://10.10.10.224:8787", "https://127.0.0.1:8787", "http://localhost:8787", "http://127.0.0.1:8787/"} {
		if w, e := New(Options{Origin: address, LoginToken: password}); e == nil {
			w.Close()
			t.Fatal("accepted", address)
		}
	}
}

func TestWorkspaceCancellationAndExpiredPlan(t *testing.T) {
	started := make(chan struct{})
	w, snapshot := workspaceFixture(t, func(ctx context.Context, s string, ids []string, d, j string, progress func(m365native.RestoreProgress)) (m365native.RestoreResult, error) {
		progress(m365native.RestoreProgress{Phase: "importing", SourceID: "one"})
		close(started)
		<-ctx.Done()
		return m365native.RestoreResult{}, ctx.Err()
	})
	makePlan := func() map[string]any {
		return object(t, request(t, w, "POST", "/api/plan", map[string]any{"snapshot": snapshot, "items": []string{"one"}, "destination": "target@example.test"}, true))
	}
	p := makePlan()
	w.mu.Lock()
	w.plans[p["id"].(string)].Expires = time.Now().Add(-time.Minute)
	w.mu.Unlock()
	if request(t, w, "POST", "/api/restore", map[string]any{"plan": p["id"], "confirm": true}, true).Code != 409 {
		t.Fatal("expired plan accepted")
	}
	p = makePlan()
	run := object(t, request(t, w, "POST", "/api/restore", map[string]any{"plan": p["id"], "confirm": true}, true))
	<-started
	if request(t, w, "POST", "/api/cancel", map[string]string{"id": run["id"].(string)}, true).Code != 200 {
		t.Fatal("cancel failed")
	}
	w.Close()
	state := object(t, request(t, w, "GET", "/api/run?id="+run["id"].(string), nil, true))
	if state["status"] != "stopped" || state["items"].([]any)[0].(map[string]any)["status"] != "uncertain" {
		t.Fatal(state)
	}
}
func TestWorkspaceRejectsCrossTenantRestore(t *testing.T) {
	var calls atomic.Int32
	w, snapshot := workspaceFixture(t, func(context.Context, string, []string, string, string, func(m365native.RestoreProgress)) (m365native.RestoreResult, error) {
		calls.Add(1)
		return m365native.RestoreResult{}, nil
	})
	w.opts.Tenant = "22222222-2222-4333-8444-555555555555"
	if request(t, w, "POST", "/api/plan", map[string]any{"snapshot": snapshot, "items": []string{"one"}, "destination": "target@example.test"}, true).Code != 403 || calls.Load() != 0 {
		t.Fatal("cross-tenant plan accepted")
	}
}

func TestFormattedPreviewIsolatedWithRemoteImagesAndNoScripts(t *testing.T) {
	html := `<!doctype html><html><body><p><strong>Original formatting</strong></p><img src="https://example.test/image.png"><script>document.body.dataset.executed=true</script></body></html>`
	w, snapshot := workspaceFixtureHTML(t, nil, html)
	point := object(t, request(t, w, "GET", "/api/point?id="+snapshot, nil, true))
	urls := point["htmlPreviews"].(map[string]any)
	previewURL := urls["one"].(string)
	if strings.Contains(previewURL, "bz_native_workspace") || strings.Contains(previewURL, w.session) {
		t.Fatal("preview URL exposed session")
	}
	p := point["manifest"].(map[string]any)["items"].([]any)[0].(map[string]any)["preview"].(map[string]any)
	if p["htmlAvailable"] != true || p["html"] != nil {
		t.Fatal("raw HTML leaked into portal JSON rendering model")
	}
	response := request(t, w, "GET", previewURL, nil, false)
	if response.Code != 200 || response.Body.String() != html {
		t.Fatal("stored HTML was not served", response.Code)
	}
	csp := response.Header().Get("Content-Security-Policy")
	for _, rule := range []string{"sandbox;", "script-src 'none'", "img-src https: http: data:", "style-src 'unsafe-inline' https: http:", "connect-src 'none'", "form-action 'none'", "base-uri 'none'"} {
		if !strings.Contains(csp, rule) {
			t.Fatal("missing preview boundary", rule, csp)
		}
	}
	if strings.Contains(csp, "allow-scripts") || strings.Contains(csp, "allow-same-origin") || response.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("preview privileges widened")
	}
	for _, tampered := range []string{strings.Replace(previewURL, "item=0", "item=1", 1), strings.Replace(previewURL, snapshot, strings.Repeat("a", 64), 1), "/api/preview?snapshot=" + snapshot + "&item=0"} {
		if request(t, w, "GET", tampered, nil, true).Code != 403 {
			t.Fatal("preview ticket not bound to item")
		}
	}
	r := httptest.NewRequest("GET", origin+"/api/catalog", nil)
	r.Host = "127.0.0.1:8787"
	r.AddCookie(&http.Cookie{Name: "bz_native_workspace", Value: w.session})
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	r.Header.Set("Origin", "null")
	out := httptest.NewRecorder()
	w.ServeHTTP(out, r)
	if out.Code != 403 {
		t.Fatal("isolated frame reached portal API")
	}
}
