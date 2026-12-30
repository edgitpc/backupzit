package m365workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/max-zit/backupzit/internal/backend"
	"github.com/max-zit/backupzit/internal/m365native"
	"github.com/max-zit/backupzit/internal/repo"
)

func collectionWorkspaceFixture(t *testing.T, restore RestoreFunc) (*Workspace, map[string]string) {
	t.Helper()
	root := t.TempDir()
	dir, key := filepath.Join(root, "repo"), filepath.Join(root, "key")
	ctx := context.Background()
	if e := m365native.InitRepository(ctx, dir, key); e != nil {
		t.Fatal(e)
	}
	raw, _ := os.ReadFile(key)
	be, e := backend.OpenLocal(dir)
	if e != nil {
		t.Fatal(e)
	}
	r, e := repo.Open(ctx, be, repo.Password(strings.TrimSpace(string(raw))))
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	refs := map[string]string{}
	for _, service := range []string{"Mail", "Calendar", "Contacts", "OneDrive", "SharePoint"} {
		resource := m365native.Resource{Account: "source@example.test", Service: service, ID: "resource-" + service, Name: "Folder " + service}
		hash := sha256.Sum256([]byte(strings.Join([]string{tenant, "test-job", resource.Account, service, resource.ID}, "\x00")))
		resource.Key = hex.EncodeToString(hash[:])
		if service == "Mail" {
			resource.Mailbox = "MBX:source"
			resource.FolderType = "IPF.Note"
		}
		tree := &repo.Tree{}
		save := func(name string, b []byte) repo.Node {
			id, _, e := r.SaveBlob(ctx, repo.DataBlob, b)
			if e != nil {
				t.Fatal(e)
			}
			n := repo.Node{Name: name, Type: repo.NodeFile, Mode: 0600, ModTime: time.Now().UTC(), Size: uint64(len(b)), Content: []repo.ID{id}}
			tree.Nodes = append(tree.Nodes, n)
			return n
		}
		payload := []byte("captured file or native bytes")
		sum := sha256.Sum256(payload)
		data := save("payload.bin", payload)
		preview := m365native.MailPreview{Subject: "Archived " + service, Body: "Captured plain body", BodyAvailable: true, HTML: "<p><b>Original formatting</b></p><script>window.parent.bad=true</script>", HTMLAvailable: true}
		praw, _ := json.Marshal(preview)
		pn := save("preview.json", praw)
		small := preview
		small.Body = ""
		small.HTML = ""
		small.BodyAvailable = false
		small.HTMLAvailable = false
		point := m365native.CollectionPoint{Version: 1, Tenant: tenant, Job: "test-job", Resource: resource, Captured: time.Now().UTC(), Items: []m365native.CollectionItem{{ID: "one", Version: "v1", Name: "report.bin", Data: data, PreviewData: &pn, SHA256: hex.EncodeToString(sum[:]), Preview: &small}}}
		if service == "Mail" {
			attachment := save("attachment.bin", []byte("real attachment bytes"))
			asum := sha256.Sum256([]byte("real attachment bytes"))
			point.Items[0].Attachments = []m365native.CapturedAttachment{{Name: "test.bin", MIME: "application/octet-stream", Kind: "microsoft.graph.fileAttachment", Data: &attachment, SHA256: hex.EncodeToString(asum[:])}}
		}
		catalog, _ := json.Marshal(point)
		save("catalog.json", catalog)
		tree.Sort()
		tid, e := r.SaveTree(ctx, tree)
		if e != nil {
			t.Fatal(e)
		}
		if e = r.Flush(ctx); e != nil {
			t.Fatal(e)
		}
		id, e := r.SaveSnapshot(ctx, &repo.Snapshot{Tree: tid, Time: point.Captured, Tags: []string{"m365-resource-v1", "resource:" + resource.Key}})
		if e != nil {
			t.Fatal(e)
		}
		refs[service] = id.String()
	}
	journals := filepath.Join(root, "journals")
	os.Mkdir(journals, 0700)
	w, e := New(Options{Collections: true, Repository: dir, KeyFile: key, Origin: origin, LoginToken: password, Tenant: tenant, Destinations: []string{"target@example.test", "drive:site-library"}, JournalDirectory: journals, Restore: restore})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(w.Close)
	return w, refs
}
func TestCollectionWorkspaceFiveServicesAndLazyHTML(t *testing.T) {
	w, refs := collectionWorkspaceFixture(t, nil)
	v := object(t, request(t, w, "GET", "/api/catalog", nil, true))
	if v["collections"] != true || len(v["points"].([]any)) != 5 {
		t.Fatal(v)
	}
	for service, ref := range refs {
		point := object(t, request(t, w, "GET", "/api/point?id="+ref, nil, true))
		manifest := point["manifest"].(map[string]any)
		if manifest["service"] != service {
			t.Fatal(manifest)
		}
		if strings.Contains(string(mustJSON(point)), "window.parent") {
			t.Fatal("HTML leaked into parent JSON")
		}
	}
	item := object(t, request(t, w, "GET", "/api/item?snapshot="+refs["Mail"]+"&item=one", nil, true))
	if len(item["attachments"].([]any)) != 1 || strings.Contains(string(mustJSON(item)), "<script>") {
		t.Fatal(item)
	}
	url := item["htmlURL"].(string)
	frame := request(t, w, "GET", url, nil, false)
	if frame.Code != 200 || !strings.Contains(frame.Header().Get("Content-Security-Policy"), "script-src 'none'") {
		t.Fatal("HTML isolation missing")
	}
	if request(t, w, "GET", "/api/item?snapshot="+refs["Mail"]+"&item=other", nil, true).Code != 404 {
		t.Fatal("other item preview allowed")
	}
}
func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }
func TestCollectionWorkspaceArchivedDownloadsRequireSession(t *testing.T) {
	w, refs := collectionWorkspaceFixture(t, nil)
	for _, q := range []struct{ path, want string }{{"/api/download?snapshot=" + refs["Mail"] + "&item=one&attachment=0", "real attachment bytes"}, {"/api/download?snapshot=" + refs["OneDrive"] + "&item=one", "captured file or native bytes"}} {
		if request(t, w, "GET", q.path, nil, false).Code != 401 {
			t.Fatal("unauthenticated download allowed")
		}
		got := request(t, w, "GET", q.path, nil, true)
		if got.Code != 200 || !bytes.Equal(got.Body.Bytes(), []byte(q.want)) || !strings.HasPrefix(got.Header().Get("Content-Disposition"), "attachment;") {
			t.Fatal(got.Code, got.Body.String())
		}
	}
	if request(t, w, "GET", "/api/download?snapshot="+refs["Mail"]+"&item=one", nil, true).Code != 422 {
		t.Fatal("opaque mail exposed as a file download")
	}
}
func TestCollectionWorkspacePlanPinsTenantAndSelection(t *testing.T) {
	w, refs := collectionWorkspaceFixture(t, func(context.Context, string, []string, string, string, func(m365native.RestoreProgress)) (m365native.RestoreResult, error) {
		return m365native.RestoreResult{}, nil
	})
	good := object(t, request(t, w, "POST", "/api/plan", map[string]any{"snapshot": refs["OneDrive"], "items": []string{"one"}, "destination": "target@example.test"}, true))
	if good["count"] != float64(1) {
		t.Fatal(good)
	}
	for _, ids := range [][]string{{"one", "one"}, {"absent"}} {
		if request(t, w, "POST", "/api/plan", map[string]any{"snapshot": refs["OneDrive"], "items": ids, "destination": "target@example.test"}, true).Code != 400 {
			t.Fatal("invalid selection accepted")
		}
	}
	if request(t, w, "POST", "/api/plan", map[string]any{"snapshot": refs["OneDrive"], "items": []string{"one"}, "destination": "other@example.test"}, true).Code != 403 {
		t.Fatal("destination allowlist bypassed")
	}
}

// Optional synthetic local browser fixture. No Microsoft calls or private data.
func TestCollectionWorkspaceBrowserFixture(t *testing.T) {
	address := os.Getenv("BACKUPZIT_SYNTHETIC_WORKSPACE")
	if address == "" {
		t.Skip("manual synthetic browser fixture")
	}
	if address != "127.0.0.1:8788" {
		t.Fatal("fixture is loopback-only")
	}
	w, _ := collectionWorkspaceFixture(t, nil)
	w.opts.Origin = "http://" + address
	// The test runner's temporary fixture lives until this opt-in server stops.
	server := &http.Server{Addr: address, Handler: w, ReadHeaderTimeout: 5 * time.Second}
	t.Logf("Synthetic workspace http://%s token %s", address, password)
	t.Fatal(server.ListenAndServe())
}
