package m365workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/max-zit/backupzit/internal/m365native"
)

type consoleTestIdentity struct{}

func TestConsoleProviderRequiresActorCSRFAndStepUp(t *testing.T) {
	original, ref := workspaceFixtureHTML(t, nil, "<p>Archived HTML</p><script>window.parent.bad=true</script>")
	var calls atomic.Int32
	data := &DataSource{Catalog: func(context.Context) ([]PointSummary, error) {
		return []PointSummary{{RecoverySet: "aggregate-backup-1", ID: ref, Available: true, Account: "source@example.test", Tenant: tenant, Service: "Mail", Items: 1}}, nil
	}, Load: func(ctx context.Context, id string) (*m365native.RepositorySample, error) {
		return m365native.LoadRepositorySample(ctx, original.opts.Repository, original.opts.KeyFile, id)
	}, Preview: func(ctx context.Context, ref, id string) (*ItemPreview, error) {
		return &ItemPreview{Preview: &m365native.MailPreview{Subject: "Archived", HTML: "<p>Archived HTML</p><script>window.parent.bad=true</script>", HTMLAvailable: true}}, nil
	}, Plan: func(_ context.Context, _ string, ids []string, _ string) (int, error) { return len(ids), nil }}
	opts := Options{Collections: true, Data: data, Prefix: "/jobs/42/m365-recovery", Origin: "https://console.example.test", Tenant: tenant, Destinations: []string{"target@example.test"}, Actor: func(r *http.Request) string { v, _ := r.Context().Value(consoleTestIdentity{}).(string); return v }, Confirm: func(r *http.Request, pw, code string) error {
		if pw != "correct-password" {
			return errors.New("step-up required")
		}
		return nil
	}, Restore: func(_ context.Context, _ string, ids []string, _ string, _ string, progress func(m365native.RestoreProgress)) (m365native.RestoreResult, error) {
		calls.Add(1)
		return m365native.RestoreResult{}, nil
	}}
	w, e := New(opts)
	if e != nil {
		t.Fatal(e)
	}
	defer w.Close()
	request := func(method, path, actor string, body any, csrf bool) *httptest.ResponseRecorder {
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		r := httptest.NewRequest(method, "https://console.example.test"+path, bytes.NewReader(raw))
		r.Host = "console.example.test"
		r = r.WithContext(context.WithValue(r.Context(), consoleTestIdentity{}, actor))
		if method == "POST" {
			r.Header.Set("Origin", opts.Origin)
			if csrf {
				r.Header.Set("X-Workspace-CSRF", w.csrf)
			}
		}
		out := httptest.NewRecorder()
		w.ServeHTTP(out, r)
		return out
	}
	if got := request("GET", "/api/catalog", "", nil, false); got.Code != 401 {
		t.Fatal("anonymous console actor accepted", got.Code)
	}
	if got := request("GET", "/api/catalog", "alice", nil, false); got.Code != 200 || (!strings.Contains(got.Body.String(), `"console":true`) || !strings.Contains(got.Body.String(), `"recoverySet":"aggregate-backup-1"`)) {
		t.Fatal(got.Code, got.Body.String())
	}
	data.CatalogPage = func(context.Context) (CatalogPage, error) {
		return CatalogPage{Points: []PointSummary{}, Next: "before=2026-12-31T02%3A03%3A10.123456Z&offset=100"}, nil
	}
	paged := object(t, request("GET", "/api/catalog", "alice", nil, false))
	if paged["next"] != "before=2026-12-31T02%3A03%3A10.123456Z&offset=100" {
		t.Fatal("precise continuation for a page with no surviving snapshots was lost", paged)
	}
	data.CatalogPage = nil
	if got := request("POST", "/api/plan", "alice", map[string]any{"snapshot": ref, "items": []string{"one"}, "destination": "target@example.test"}, false); got.Code != 403 {
		t.Fatal("missing CSRF accepted")
	}
	plan := object(t, request("POST", "/api/plan", "alice", map[string]any{"snapshot": ref, "items": []string{"one"}, "destination": "target@example.test"}, true))
	id := plan["id"]
	if got := request("POST", "/api/restore", "alice", map[string]any{"plan": id, "confirm": true}, true); got.Code != 403 || calls.Load() != 0 {
		t.Fatal("step-up bypass", got.Code)
	}
	if got := request("POST", "/api/restore", "bob", map[string]any{"plan": id, "confirm": true, "password": "correct-password"}, true); got.Code != 403 || calls.Load() != 0 {
		t.Fatal("other actor submitted plan", got.Code)
	}
	root := request("GET", "/", "alice", nil, false)
	if !strings.Contains(root.Body.String(), `id="back-to-console" href="/">`) || !strings.Contains(root.Body.String(), "RECOVERY PORTAL") || strings.Contains(root.Body.String(), "RECOVERY LAB</small>") {
		t.Fatal("managed portal lacks a visible console exit or shows standalone branding")
	}
	if !strings.Contains(root.Body.String(), `src="/jobs/42/m365-recovery/workspace.js"`) {
		t.Fatal("console asset prefix missing")
	}
	opts.Confirm = nil
	if bad, e := New(opts); e == nil {
		bad.Close()
		t.Fatal("console provider without step-up accepted")
	}
}
