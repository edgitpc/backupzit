package m365native

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/max-zit/backupzit/internal/repo"
)

func TestCollectionDriveRestartUsesEncryptedCheckpoint(t *testing.T) {
	x, dir, key, j, _ := collectionFixture(t)
	j.Services = []string{"OneDrive"}
	res := Resource{Account: j.Users[0], Service: "OneDrive", ID: "drive1", Name: "Documents"}
	res.Key = resourceKey(testTenant, j.Name, res.Account, res.Service, res.ID)
	base := x.client.http.Transport
	downloads := 0
	fail := true
	x.client.http.Transport = collectionTransport(func(r *http.Request) (*http.Response, error) {
		p := r.URL.Path
		if strings.HasSuffix(p, "/root/delta") {
			var items []map[string]any
			for i := 0; i < 21; i++ {
				items = append(items, map[string]any{"id": fmt.Sprintf("file%02d", i), "eTag": "v1", "name": fmt.Sprintf("file%02d.bin", i), "file": map[string]any{}, "parentReference": map[string]string{"id": "root-id"}})
			}
			return collectionJSON(r, 200, map[string]any{"value": items, "@odata.deltaLink": x.client.graph + collectionDeltaPath(res) + "?$deltatoken=one"}), nil
		}
		if strings.HasPrefix(p, "/v1.0/drives/drive1/items/") {
			id := strings.Split(strings.TrimPrefix(p, "/v1.0/drives/drive1/items/"), "/")[0]
			if strings.HasSuffix(p, "/content") {
				if id == "file20" && fail {
					return collectionJSON(r, 403, map[string]any{}), nil
				}
				downloads++
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("file " + id)), Request: r}, nil
			}
			return collectionJSON(r, 200, map[string]string{"id": id, "eTag": "v1"}), nil
		}
		return base.RoundTrip(r)
	})
	ctx := context.Background()
	if _, e := x.client.CollectResource(ctx, dir, key, j, res); e == nil {
		t.Fatal("interrupted drive passed")
	}
	if downloads != 20 {
		t.Fatal(downloads)
	}
	points, e := CollectionCatalog(ctx, dir, key)
	if e != nil || len(points) != 0 {
		t.Fatal("working checkpoint appeared as recoverable", points, e)
	}
	r, e := openNativeRepository(ctx, dir, key)
	if e != nil {
		t.Fatal(e)
	}
	sns, e := r.ListSnapshots(ctx)
	r.Close()
	if e != nil || len(sns) != 1 {
		t.Fatal("no durable resume checkpoint", len(sns), e)
	}
	if _, e = LoadCollectionPoint(ctx, dir, key, sns[0].ID.String()); e == nil {
		t.Fatal("working checkpoint opened as restore point")
	}
	fail = false
	done, e := x.client.CollectResource(ctx, dir, key, j, res)
	if e != nil || done.Items != 21 || done.Changed != 1 || downloads != 21 {
		t.Fatal(done, downloads, e)
	}
	n, e := VerifyCollection(ctx, dir, key, done.Snapshot)
	if e != nil || n != 21 {
		t.Fatal(n, e)
	}
	r, e = openNativeRepository(ctx, dir, key)
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	sns, e = r.ListSnapshots(ctx)
	if e != nil || len(sns) != 1 {
		t.Fatal("working checkpoint not cleaned after full commit", len(sns), e)
	}
}
func TestCollectionDriveRestoreNewFolderAndIndependentDigest(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		t.Run(fmt.Sprint("corrupt=", corrupt), func(t *testing.T) {
			x, dir, key, j, _ := collectionFixture(t)
			j.Services = []string{"OneDrive"}
			res := Resource{Account: j.Users[0], Service: "OneDrive", ID: "source-drive", Name: "Documents"}
			res.Key = resourceKey(testTenant, j.Name, res.Account, res.Service, res.ID)
			base := x.client.http.Transport
			source := bytes.Repeat([]byte("original file bytes\x00\xff"), 2000)
			uploads := 0
			var stored []byte
			x.client.http.Transport = collectionTransport(func(r *http.Request) (*http.Response, error) {
				p := r.URL.Path
				if r.URL.Hostname() == "unit.sharepoint.com" {
					if r.Header.Get("Authorization") != "" {
						t.Error("Graph token leaked to preauthenticated URL")
					}
					if r.Method == "PUT" {
						uploads++
						stored, _ = io.ReadAll(r.Body)
						if r.Header.Get("Content-Range") != fmt.Sprintf("bytes 0-%d/%d", len(source)-1, len(source)) {
							t.Error("wrong upload range")
						}
						return collectionJSON(r, 201, map[string]any{"id": "restored-file", "eTag": "target-v1", "size": len(stored)}), nil
					}
					data := append([]byte{}, stored...)
					if corrupt {
						data[0] ^= 1
					}
					return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(data)), Request: r}, nil
				}
				if strings.HasSuffix(p, "/root/delta") {
					return collectionJSON(r, 200, map[string]any{"value": []map[string]any{{"id": "source-file", "eTag": "source-v1", "name": "report.bin", "file": map[string]any{}, "parentReference": map[string]string{"id": "source-root"}}}, "@odata.deltaLink": x.client.graph + collectionDeltaPath(res) + "?$deltatoken=one"}), nil
				}
				if p == "/v1.0/users/target@example.test/drive" {
					return collectionJSON(r, 200, map[string]string{"id": "target-drive"}), nil
				}
				if r.Method == "POST" && strings.HasSuffix(p, "/children") {
					var body map[string]any
					json.NewDecoder(r.Body).Decode(&body)
					if body["@microsoft.graph.conflictBehavior"] != "fail" {
						t.Error("folder may overwrite")
					}
					return collectionJSON(r, 201, map[string]any{"id": "new-restore-folder", "name": body["name"], "folder": map[string]any{}}), nil
				}
				if strings.HasSuffix(p, "/createUploadSession") {
					return collectionJSON(r, 200, map[string]any{"uploadUrl": "https://unit.sharepoint.com/upload?SECRET", "expirationDateTime": time.Now().Add(time.Hour)}), nil
				}
				if strings.HasPrefix(p, "/v1.0/drives/") {
					if strings.HasSuffix(p, "/content") {
						if strings.Contains(p, "source-drive") {
							return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(source)), Request: r}, nil
						}
						return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"https://unit.sharepoint.com/download?SECRET"}}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
					}
					if strings.Contains(p, "source-drive") {
						return collectionJSON(r, 200, map[string]string{"id": "source-file", "eTag": "source-v1"}), nil
					}
					return collectionJSON(r, 200, map[string]string{"id": "restored-file", "eTag": "target-v1"}), nil
				}
				return base.RoundTrip(r)
			})
			ctx := context.Background()
			point, e := x.client.CollectResource(ctx, dir, key, j, res)
			if e != nil {
				t.Fatal(e)
			}
			journal := filepath.Join(t.TempDir(), "restore.jsonl")
			v, e := x.client.RestoreCollection(ctx, dir, key, point.Snapshot, []string{"source-file"}, "target@example.test", journal, nil)
			if corrupt {
				if e == nil || v.VerifiedFiles != 0 || v.Acknowledged != 1 {
					t.Fatal(v, e)
				}
			} else if e != nil || v.VerifiedFiles != 1 || v.Acknowledged != 1 || !bytes.Equal(stored, source) {
				t.Fatal(v, e)
			}
			if uploads != 1 {
				t.Fatal("upload replayed", uploads)
			}
			if _, again := x.client.RestoreCollection(ctx, dir, key, point.Snapshot, []string{"source-file"}, "target@example.test", journal, nil); again == nil || uploads != 1 {
				t.Fatal("journal replay accepted", again)
			}
			b, _ := os.ReadFile(journal)
			if strings.Contains(string(b), "SECRET") || strings.Contains(string(b), "sharepoint.com/upload") {
				t.Fatal("preauthenticated upload URL leaked")
			}
		})
	}
}
func TestCollectionAgeRetentionKeepsAllPointsAndNewestResource(t *testing.T) {
	x, dir, key, j, res := collectionFixture(t)
	ctx := context.Background()
	r, e := openNativeRepository(ctx, dir, key)
	if e != nil {
		t.Fatal(e)
	}
	var ids []string
	for _, age := range []time.Duration{200 * 24 * time.Hour, 181 * 24 * time.Hour, 179 * 24 * time.Hour, 178 * 24 * time.Hour} {
		p := &CollectionPoint{Version: 1, Tenant: x.client.Tenant(), Job: j.Name, Resource: res, Captured: time.Now().Add(-age), Reconciled: time.Now().Add(-age)}
		id, e := commitCollection(ctx, r, p)
		if e != nil {
			t.Fatal(e)
		}
		ids = append(ids, id)
	}
	oldRes := res
	oldRes.ID = "deleted-resource"
	oldRes.Key = resourceKey(testTenant, j.Name, oldRes.Account, oldRes.Service, oldRes.ID)
	p := &CollectionPoint{Version: 1, Tenant: testTenant, Job: j.Name, Resource: oldRes, Captured: time.Now().Add(-400 * 24 * time.Hour)}
	keep, e := commitCollection(ctx, r, p)
	r.Close()
	if e != nil {
		t.Fatal(e)
	}
	dry, e := RetainCollections(ctx, dir, key, j.Name, 180, false)
	if e != nil || len(dry.Candidates) != 2 || len(dry.Removed) != 0 {
		t.Fatal(dry, e)
	}
	applied, e := RetainCollections(ctx, dir, key, j.Name, 180, true)
	if e != nil || len(applied.Removed) != 2 {
		t.Fatal(applied, e)
	}
	if _, e = LoadCollectionPoint(ctx, dir, key, keep); e != nil {
		t.Fatal("last point of removed resource lost", e)
	}
	for _, id := range ids[2:] {
		if _, e = LoadCollectionPoint(ctx, dir, key, id); e != nil {
			t.Fatal("point within 180 days lost", e)
		}
	}
	r, e = openNativeRepository(ctx, dir, key)
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	lock, e := r.Lock(ctx, true, 0)
	if e != nil {
		t.Fatal(e)
	}
	defer lock.Unlock()
	if _, e = r.Prune(ctx, repo.PruneOptions{DryRun: true}); e != nil {
		t.Fatal("resource catalogs do not retain reachable blobs", e)
	}
}

func TestCollectionParallelResourcesReportPartialWithoutLosingOthers(t *testing.T) {
	x, dir, key, j, _ := collectionFixture(t)
	j.Services = []string{"OneDrive"}
	j.Users = []string{"a@example.test", "b@example.test", "c@example.test", "d@example.test"}
	base := x.client.http.Transport
	x.client.http.Transport = collectionTransport(func(r *http.Request) (*http.Response, error) {
		p := r.URL.Path
		if strings.HasPrefix(p, "/v1.0/users/") && strings.HasSuffix(p, "/drives") {
			name := strings.Split(strings.TrimPrefix(p, "/v1.0/users/"), "/")[0]
			return collectionJSON(r, 200, map[string]any{"value": []map[string]string{{"id": name[:1] + "-drive", "name": "Documents"}}}), nil
		}
		if strings.HasSuffix(p, "/root/delta") {
			if strings.Contains(p, "/b-drive/") {
				return collectionJSON(r, 403, map[string]any{"error": map[string]string{"code": "ErrorAccessDenied"}}), nil
			}
			return collectionJSON(r, 200, map[string]any{"value": []map[string]any{{"id": "one", "eTag": "v1", "name": "file.bin", "file": map[string]any{}}}, "@odata.deltaLink": x.client.graph + strings.TrimPrefix(p, "/v1.0") + "?$deltatoken=one"}), nil
		}
		if strings.HasPrefix(p, "/v1.0/drives/") {
			if strings.HasSuffix(p, "/content") {
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("parallel payload " + p)), Request: r}, nil
			}
			return collectionJSON(r, 200, map[string]string{"id": "one", "eTag": "v1"}), nil
		}
		return base.RoundTrip(r)
	})
	report, e := x.client.CollectJob(context.Background(), dir, key, j)
	if e == nil || report.Status != "partial" || len(report.Resources) != 4 {
		t.Fatal(report, e)
	}
	ok := 0
	for _, v := range report.Resources {
		if v.Error == "" {
			ok++
			if _, e := VerifyCollection(context.Background(), dir, key, v.Snapshot); e != nil {
				t.Fatal(e)
			}
		}
	}
	if ok != 3 {
		t.Fatal("healthy resources were not independently committed", report)
	}
}
