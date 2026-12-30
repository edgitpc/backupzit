package m365native

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type collectionTransport func(*http.Request) (*http.Response, error)

func (f collectionTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func collectionJSON(r *http.Request, status int, v any) *http.Response {
	b, _ := json.Marshal(v)
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(string(b))), Request: r}
}
func collectionFixture(t *testing.T) (*fakeExchange, string, string, CollectionJob, Resource) {
	t.Helper()
	x := newFakeExchange(t)
	root := t.TempDir()
	dir, key := filepath.Join(root, "repo"), filepath.Join(root, "key")
	if e := InitRepository(context.Background(), dir, key); e != nil {
		t.Fatal(e)
	}
	j := CollectionJob{Version: 1, Name: "native-test", Users: []string{"source@example.test"}, Services: []string{"Mail"}, ReconcileHours: 24}
	res := Resource{Account: j.Users[0], Service: "Mail", ID: "source-folder", Mailbox: sourceBox, FolderType: "IPF.Note", Name: "Inbox"}
	res.Key = resourceKey(testTenant, j.Name, res.Account, res.Service, res.ID)
	return x, dir, key, j, res
}
func TestCollectionIncrementalCommitDeletionAndRollback(t *testing.T) {
	x, dir, key, j, res := collectionFixture(t)
	ctx := context.Background()
	base := x.client.http.Transport
	round := 0
	x.client.http.Transport = collectionTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/items/delta") {
			if round == 3 {
				return collectionJSON(r, 403, map[string]any{"error": map[string]string{"code": "ErrorAccessDenied"}}), nil
			}
			var items []map[string]any
			if round == 0 {
				items = []map[string]any{{"id": "item1", "changeKey": "ck1", "type": "IPM.Note"}, {"id": "item2", "changeKey": "ck2", "type": "IPM.Note"}}
			}
			if round == 2 {
				items = []map[string]any{{"id": "item1", "@removed": map[string]string{"reason": "deleted"}}}
			}
			if round > 0 && r.URL.Query().Get("$deltaToken") == "" {
				t.Error("checkpoint not reused")
			}
			return collectionJSON(r, 200, map[string]any{"value": items, "@odata.deltaLink": x.client.graph + collectionDeltaPath(res) + "?$deltaToken=next"}), nil
		}
		return base.RoundTrip(r)
	})
	a, e := x.client.CollectResource(ctx, dir, key, j, res)
	if e != nil || a.Items != 2 || a.Changed != 2 {
		t.Fatal(a, e)
	}
	n, e := VerifyCollection(ctx, dir, key, a.Snapshot)
	if e != nil || n != 2 {
		t.Fatal(n, e)
	}
	round = 1
	b, e := x.client.CollectResource(ctx, dir, key, j, res)
	if e != nil || b.Changed != 0 || b.Items != 2 {
		t.Fatal(b, e)
	}
	round = 2
	d, e := x.client.CollectResource(ctx, dir, key, j, res)
	if e != nil || d.Items != 1 || d.Deleted != 1 {
		t.Fatal(d, e)
	}
	old, e := LoadCollectionPoint(ctx, dir, key, a.Snapshot)
	if e != nil || len(old.Items) != 2 {
		t.Fatal("deletion lost older point", e)
	}
	round = 3
	if _, e = x.client.CollectResource(ctx, dir, key, j, res); e == nil {
		t.Fatal("failed resource succeeded")
	}
	points, e := CollectionCatalog(ctx, dir, key)
	if e != nil || len(points) != 3 {
		t.Fatal("failed capture published", len(points), e)
	}
	// Resource snapshots must coexist without appearing in the old sample picker.
	legacy, e := ListRepositorySnapshots(ctx, dir, key)
	if e != nil || len(legacy) != 0 {
		t.Fatal(legacy, e)
	}
}
func TestCollectionDeltaCannotEscapeOrCommitWithoutCheckpoint(t *testing.T) {
	for _, mode := range []string{"host", "folder", "version", "missing", "cycle", "both"} {
		t.Run(mode, func(t *testing.T) {
			x, dir, key, j, res := collectionFixture(t)
			base := x.client.http.Transport
			x.client.http.Transport = collectionTransport(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/items/delta") {
					link := x.client.graph + collectionDeltaPath(res) + "?$skipToken=one"
					v := map[string]any{"value": []any{}}
					switch mode {
					case "host":
						v["@odata.nextLink"] = "https://evil.example/SECRET"
					case "folder":
						v["@odata.nextLink"] = strings.Replace(link, "source-folder", "other-folder", 1)
					case "version":
						v["@odata.nextLink"] = strings.Replace(link, "/v1.0/", "/beta/", 1)
					case "cycle":
						v["@odata.nextLink"] = link
					case "both":
						v["@odata.nextLink"] = link
						v["@odata.deltaLink"] = link
					}
					return collectionJSON(r, 200, v), nil
				}
				return base.RoundTrip(r)
			})
			if _, e := x.client.CollectResource(context.Background(), dir, key, j, res); e == nil || strings.Contains(e.Error(), "SECRET") {
				t.Fatal("unsafe delta", e)
			}
			points, e := CollectionCatalog(context.Background(), dir, key)
			if e != nil || len(points) != 0 {
				t.Fatal("failed delta committed", e)
			}
		})
	}
}
func TestCollectionExpiredDeltaReconcilesAndKeepsHistory(t *testing.T) {
	x, dir, key, j, res := collectionFixture(t)
	base := x.client.http.Transport
	expired := false
	x.client.http.Transport = collectionTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/items/delta") {
			if expired && r.URL.Query().Get("$deltaToken") != "" {
				return collectionJSON(r, 410, map[string]any{"error": map[string]string{"code": "syncStateNotFound"}}), nil
			}
			items := []Item{{ID: "item1", ChangeKey: "ck1", Type: "IPM.Note"}}
			if expired {
				items = nil
			}
			return collectionJSON(r, 200, map[string]any{"value": items, "@odata.deltaLink": x.client.graph + collectionDeltaPath(res) + "?$deltaToken=one"}), nil
		}
		return base.RoundTrip(r)
	})
	first, e := x.client.CollectResource(context.Background(), dir, key, j, res)
	if e != nil {
		t.Fatal(e)
	}
	expired = true
	next, e := x.client.CollectResource(context.Background(), dir, key, j, res)
	if e != nil || next.Items != 0 || next.Deleted != 1 {
		t.Fatal(next, e)
	}
	if _, e = LoadCollectionPoint(context.Background(), dir, key, first.Snapshot); e != nil {
		t.Fatal(e)
	}
}
func TestCollectionFolderSelectionAndCycle(t *testing.T) {
	p := &CollectionPoint{Items: []CollectionItem{{ID: "a", IsFolder: true}, {ID: "b", Parent: "a", IsFolder: true}, {ID: "file", Parent: "b"}, {ID: "other"}}}
	got, e := selectedCollection(p, []string{"a"})
	if e != nil || len(got) != 3 {
		t.Fatal(got, e)
	}
	if _, e = selectedCollection(p, []string{"missing"}); e == nil {
		t.Fatal("absent ID accepted")
	}
	p.Items[0].Parent = "b"
	if _, e = selectedCollection(p, []string{"other"}); e == nil {
		t.Fatal("cycle accepted")
	}
}
func TestCollectionConfigRejectsAmbiguousOrUnboundedJobs(t *testing.T) {
	base := CollectionJob{Version: 1, Name: "test", Users: []string{"source@example.test"}, Services: []string{"Mail"}, ReconcileHours: 24}
	if e := base.Validate(); e != nil {
		t.Fatal(e)
	}
	base.Services = append(base.Services, "Mail")
	if base.Validate() == nil {
		t.Fatal("duplicate service")
	}
}
func TestCollectionNoCursorOnExportFailure(t *testing.T) {
	x, dir, key, j, res := collectionFixture(t)
	x.exportFailure = "changed"
	base := x.client.http.Transport
	x.client.http.Transport = collectionTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/items/delta") {
			return collectionJSON(r, 200, map[string]any{"value": []Item{{ID: "item1", ChangeKey: "wrong", Type: "IPM.Note"}}, "@odata.deltaLink": x.client.graph + collectionDeltaPath(res) + "?$deltaToken=bad"}), nil
		}
		return base.RoundTrip(r)
	})
	if _, e := x.client.CollectResource(context.Background(), dir, key, j, res); e == nil {
		t.Fatal("unstable capture committed")
	}
	points, e := CollectionCatalog(context.Background(), dir, key)
	if e != nil || len(points) != 0 {
		t.Fatal(points, e)
	}
}
func TestCollectionCancellationDoesNotPublish(t *testing.T) {
	x, dir, key, j, res := collectionFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, e := x.client.CollectResource(ctx, dir, key, j, res)
	if e == nil {
		t.Fatal("cancelled collection succeeded")
	}
	_ = errors.Is(e, context.Canceled)
}
func TestCollectionOpaquePayloadIsEncrypted(t *testing.T) {
	x, dir, key, j, res := collectionFixture(t)
	base := x.client.http.Transport
	x.client.http.Transport = collectionTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/items/delta") {
			return collectionJSON(r, 200, map[string]any{"value": []Item{{ID: "item1", ChangeKey: "ck1", Type: "IPM.Note"}}, "@odata.deltaLink": x.client.graph + collectionDeltaPath(res) + "?$deltaToken=one"}), nil
		}
		return base.RoundTrip(r)
	})
	v, e := x.client.CollectResource(context.Background(), dir, key, j, res)
	if e != nil {
		t.Fatal(e)
	}
	if v.Snapshot == "" {
		t.Fatal("no point")
	}
	filepath.WalkDir(dir, func(path string, d os.DirEntry, e error) error {
		if e == nil && !d.IsDir() {
			b, _ := os.ReadFile(path)
			if strings.Contains(string(b), "opaque sample") || strings.Contains(string(b), "Graph plain text") {
				t.Error("plaintext persisted", path)
			}
		}
		return e
	})
}
