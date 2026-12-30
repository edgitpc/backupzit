package m365native

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/max-zit/backupzit/internal/backend"
	"github.com/max-zit/backupzit/internal/repo"
)

func managedTestRepo(t *testing.T) *repo.Repository {
	t.Helper()
	be, e := backend.OpenLocal(filepath.Join(t.TempDir(), "repo"))
	if e != nil {
		t.Fatal(e)
	}
	r, e := repo.Init(context.Background(), be, repo.Password("managed-test-recovery-key"))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { r.Close() })
	return r
}
func TestManagedAggregateOwnsDataAcrossCopyRetentionAndPrune(t *testing.T) {
	x := newFakeExchange(t)
	r := managedTestRepo(t)
	ctx := context.Background()
	j := CollectionJob{Version: 1, Name: ManagedJobName(42), Users: []string{"source@example.test"}, Services: []string{"Mail"}, ReconcileHours: 24}
	base := x.client.http.Transport
	round := 0
	x.client.http.Transport = collectionTransport(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/items/delta") {
			var items []Item
			if round == 0 {
				items = []Item{{ID: "item1", ChangeKey: "ck1", Type: "IPM.Note"}, {ID: "item2", ChangeKey: "ck2", Type: "IPM.Note"}}
			}
			return collectionJSON(req, 200, map[string]any{"value": items, "@odata.deltaLink": x.client.graph + strings.TrimPrefix(req.URL.Path, "/v1.0") + "?$deltatoken=next"}), nil
		}
		return base.RoundTrip(req)
	})
	first, e := x.client.CollectManaged(ctx, r, j, []string{"job:42", "run:1"}, "test-native")
	if e != nil || first.Snapshot == nil || first.Report.Status != "success" {
		t.Fatal(first, e)
	}
	set, e := ReadManagedSet(ctx, r, first.Snapshot.ID.String())
	if e != nil || len(set.Resources) != 1 {
		t.Fatal(set, e)
	}
	resource := set.Resources[0].Resource.Key
	round = 1
	second, e := x.client.CollectManaged(ctx, r, j, []string{"job:42", "run:2"}, "test-native")
	if e != nil || second.Report.Resources[0].Changed != 0 {
		t.Fatal(second, e)
	}
	sns, e := r.ListSnapshots(ctx)
	if e != nil || len(sns) != 2 {
		t.Fatal("temporary resource snapshots escaped aggregation", len(sns), e)
	}
	dst := managedTestRepo(t)
	_, copies, e := repo.Copy(ctx, r, dst, []*repo.Snapshot{second.Snapshot}, nil, nil)
	if e != nil || len(copies) != 1 {
		t.Fatal(e)
	}
	if e = r.RemoveSnapshot(ctx, first.Snapshot.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = r.Prune(ctx, repo.PruneOptions{}); e != nil {
		t.Fatal(e)
	}
	for _, test := range []struct {
		r   *repo.Repository
		ref string
	}{{r, second.Snapshot.ID.String()}, {dst, copies[0].ID.String()}} {
		p, n, e := PlanManaged(ctx, test.r, test.ref, resource, []string{"item1", "item2"})
		if e != nil || n != 2 || p.Tenant != testTenant {
			t.Fatal("aggregate lost independent resource data", n, e)
		}
		v, a, _, e := ManagedPreview(ctx, test.r, test.ref, resource, "item1")
		if e != nil || v == nil || len(a) != 1 {
			t.Fatal(v, a, e)
		}
	}
	if CheckManagedRepository(ctx, r, testTenant, ManagedJobName(99), false) == nil {
		t.Fatal("job identity can be changed")
	}
}
func TestManagedMarkerRefusesLegacyAndLabRepositories(t *testing.T) {
	ctx := context.Background()
	_, dir, key, _ := nativeRepositoryFixture(t)
	r, e := openNativeRepository(ctx, dir, key)
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	if CheckManagedRepository(ctx, r, testTenant, ManagedJobName(42), true) == nil {
		t.Fatal("lab repository adopted")
	}
	plain := managedTestRepo(t)
	_, e = plain.SaveSnapshot(ctx, &repo.Snapshot{Hostname: "legacy"})
	if e != nil {
		t.Fatal(e)
	}
	if CheckManagedRepository(ctx, plain, testTenant, ManagedJobName(42), true) == nil {
		t.Fatal("existing repository adopted")
	}
}
