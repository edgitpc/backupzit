package m365native

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/max-zit/backupzit/internal/backend"
	"github.com/max-zit/backupzit/internal/repo"
)

const ManagedTag = "m365-native-set-v1"
const managedMarker = "m365-native-managed-v1.json"

type managedIdentity struct {
	Version    int    `json:"version"`
	Repository string `json:"repository"`
	Tenant     string `json:"tenant"`
	Job        string `json:"job"`
}
type ManagedResource struct {
	Resource Resource  `json:"resource"`
	Tree     repo.ID   `json:"tree"`
	Captured time.Time `json:"captured"`
	Items    int       `json:"items"`
	Current  bool      `json:"current"`
}
type ManagedSet struct {
	Version   int               `json:"version"`
	Tenant    string            `json:"tenant"`
	Job       string            `json:"job"`
	Resources []ManagedResource `json:"resources"`
}
type ManagedResult struct {
	Snapshot *repo.Snapshot   `json:"snapshot"`
	Report   CollectionReport `json:"report"`
}

// CheckManagedRepository refuses adoption of any ordinary/legacy repository.
// A newly initialized, encrypted, empty repository may receive this job marker.
func CheckManagedRepository(ctx context.Context, r *repo.Repository, tenant, job string, initialize bool) error {
	if r.Config().Encryption != repo.EncryptionAES256GCM || !guidRE.MatchString(tenant) || job == "" {
		return errors.New("managed M365 needs an encrypted repository and bound tenant/job")
	}
	raw, e := backend.LoadMax(ctx, r.Backend(), managedMarker, 4096)
	if e == nil {
		var got managedIdentity
		if json.Unmarshal(raw, &got) != nil || got != (managedIdentity{1, r.Config().ID, tenant, job}) {
			return errors.New("managed M365 repository identity mismatch")
		}
		return nil
	}
	if !errors.Is(e, backend.ErrNotFound) || !initialize {
		return errors.New("not an initialized managed M365 repository")
	}
	sns, e := r.ListSnapshots(ctx)
	if e != nil {
		return e
	}
	if len(sns) != 0 {
		return errors.New("existing snapshots prevent adoption as managed M365 repository")
	}
	// The lab repository marker must not be silently adopted either.
	if _, e = r.Backend().Load(ctx, nativeRepositoryMarker); e == nil {
		return errors.New("a standalone lab repository cannot be adopted")
	} else if !errors.Is(e, backend.ErrNotFound) {
		return e
	}
	raw, _ = json.Marshal(managedIdentity{1, r.Config().ID, tenant, job})
	return r.Backend().Save(ctx, managedMarker, raw)
}
func ReadManagedSet(ctx context.Context, r *repo.Repository, ref string) (*ManagedSet, error) {
	if !fullCollectionID(ref) {
		return nil, errors.New("full managed snapshot ID required")
	}
	sn, e := r.LoadSnapshot(ctx, ref)
	if e != nil {
		return nil, e
	}
	if !slices.Contains(sn.Tags, ManagedTag) && !slices.ContainsFunc(sn.Tags, func(tag string) bool { return strings.HasPrefix(tag, repo.CopyOfTag) }) {
		return nil, errors.New("not a managed M365 restore point")
	}
	if e = nativeBlobBound(r, repo.TreeBlob, sn.Tree, 4<<20); e != nil {
		return nil, e
	}
	tree, e := r.LoadTree(ctx, sn.Tree)
	if e != nil {
		return nil, e
	}
	var manifest *repo.Node
	children := map[string]repo.ID{}
	for i := range tree.Nodes {
		n := tree.Nodes[i]
		if n.Name == "m365-set.json" && n.Type == repo.NodeFile {
			if manifest != nil {
				return nil, errors.New("duplicate managed manifest")
			}
			manifest = &tree.Nodes[i]
		} else if n.Type == repo.NodeDir && n.Subtree != nil {
			if _, ok := children[n.Name]; ok {
				return nil, errors.New("duplicate managed resource")
			}
			children[n.Name] = *n.Subtree
		} else {
			return nil, errors.New("invalid managed root")
		}
	}
	if manifest == nil {
		return nil, errors.New("managed manifest missing")
	}
	raw, e := readCollectionData(ctx, r, *manifest, 4<<20)
	if e != nil {
		return nil, e
	}
	var set ManagedSet
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&set) != nil || set.Version != 1 || !guidRE.MatchString(set.Tenant) || len(set.Resources) > 10000 || len(set.Resources) != len(children) {
		return nil, errors.New("invalid managed resource manifest")
	}
	seen := map[string]bool{}
	for _, x := range set.Resources {
		if seen[x.Resource.Key] || children[x.Resource.Key] != x.Tree || x.Resource.Key != resourceKey(set.Tenant, set.Job, x.Resource.Account, x.Resource.Service, x.Resource.ID) {
			return nil, errors.New("managed resource identity mismatch")
		}
		seen[x.Resource.Key] = true
	}
	return &set, nil
}
func ManagedPoint(ctx context.Context, r *repo.Repository, ref, key string) (*CollectionPoint, error) {
	set, e := ReadManagedSet(ctx, r, ref)
	if e != nil {
		return nil, e
	}
	for _, x := range set.Resources {
		if x.Resource.Key == key {
			p, e := loadCollectionTree(ctx, r, x.Tree, ref)
			if e != nil {
				return nil, e
			}
			if p.Working || p.Tenant != set.Tenant || p.Job != set.Job || p.Resource.Key != key {
				return nil, errors.New("managed resource mismatch")
			}
			return p, nil
		}
	}
	return nil, errors.New("resource absent from managed point")
}

// CollectManaged reuses the normal storage backend, locks and repository format.
// One aggregate snapshot owns ALL its resource trees, so copy/retention/prune
// do not need to understand an out-of-band resource index.
func (c *Client) CollectManaged(ctx context.Context, r *repo.Repository, j CollectionJob, tags []string, version string) (ManagedResult, error) {
	var out ManagedResult
	before := r.Stats()
	out.Report = CollectionReport{Started: time.Now().UTC(), Status: "failed"}
	if e := j.Validate(); e != nil {
		return out, e
	}
	if e := CheckManagedRepository(ctx, r, c.Tenant(), j.Name, true); e != nil {
		return out, e
	}
	resources, e := c.discoverResources(ctx, j, func(w DiscoveryIssue) { out.Report.Warnings = append(out.Report.Warnings, w) })
	if e != nil {
		return out, e
	}
	if len(resources) == 0 {
		return out, errors.New("no selected resources discovered")
	}
	sns, e := r.ListSnapshots(ctx)
	if e != nil {
		return out, e
	}
	var parent *repo.Snapshot
	for _, sn := range sns {
		if slices.Contains(sn.Tags, ManagedTag) && (parent == nil || sn.Time.After(parent.Time)) {
			parent = sn
		}
	}
	chosen := map[string]ManagedResource{}
	if parent != nil {
		set, e := ReadManagedSet(ctx, r, parent.ID.String())
		if e != nil {
			return out, e
		}
		if set.Tenant != c.Tenant() || set.Job != j.Name {
			return out, errors.New("managed parent changed identity")
		}
		for _, x := range set.Resources {
			x.Current = false
			chosen[x.Resource.Key] = x
			// Seed the resource worker's existing checkpoint machinery using only a
			// temporary snapshot reference. The aggregate remains the durable owner.
			_, e = r.SaveSnapshot(ctx, &repo.Snapshot{Tree: x.Tree, Time: x.Captured, Tags: []string{collectionTag, "resource:" + x.Resource.Key}})
			if e != nil {
				return out, e
			}
		}
	}
	out.Report.Resources = make([]CollectionOutcome, len(resources))
	queue := make(chan int)
	var wg sync.WaitGroup
	for range min(4, len(resources)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range queue {
				v, e := c.collectResourceLocked(ctx, r, j, resources[index])
				if e != nil {
					v.Error = "Resource failed; last successful capture retained"
				}
				out.Report.Resources[index] = v
			}
		}()
	}
	for i := range resources {
		queue <- i
	}
	close(queue)
	wg.Wait()
	out.Report.Status = "success"
	if len(out.Report.Warnings) > 0 {
		out.Report.Status = "warning"
	}
	for i, v := range out.Report.Resources {
		if v.Error != "" {
			out.Report.Status = "partial"
			continue
		}
		sn, e := r.LoadSnapshot(ctx, v.Snapshot)
		if e != nil {
			return out, e
		}
		p, e := loadCollection(ctx, r, v.Snapshot)
		if e != nil {
			return out, e
		}
		chosen[resources[i].Key] = ManagedResource{Resource: resources[i], Tree: sn.Tree, Captured: p.Captured, Items: p.ItemCount, Current: true}
	}
	if len(chosen) == 0 {
		return out, errors.New("no resource has a complete recoverable capture")
	}
	set := ManagedSet{Version: 1, Tenant: c.Tenant(), Job: j.Name}
	for _, x := range chosen {
		set.Resources = append(set.Resources, x)
	}
	sort.Slice(set.Resources, func(i, j int) bool { return set.Resources[i].Resource.Key < set.Resources[j].Resource.Key })
	raw, _ := json.Marshal(set)
	node, _, e := saveCollectionData(ctx, r, "m365-set.json", bytes.NewReader(raw), 4<<20)
	if e != nil {
		return out, e
	}
	tree := &repo.Tree{Nodes: []repo.Node{node}}
	var stats repo.SnapshotStats
	for _, x := range set.Resources {
		tid := x.Tree
		tree.Nodes = append(tree.Nodes, repo.Node{Name: x.Resource.Key, Type: repo.NodeDir, Mode: 0700, ModTime: x.Captured, Subtree: &tid})
		p, e := loadCollectionTree(ctx, r, tid, "")
		if e != nil {
			return out, e
		}
		for _, it := range p.Items {
			if !it.IsFolder {
				stats.Files++
				stats.Bytes += it.Data.Size
			}
		}
	}
	tree.Sort()
	tid, e := r.SaveTree(ctx, tree)
	if e != nil {
		return out, e
	}
	if e = r.Flush(ctx); e != nil {
		return out, e
	}
	stats.Duration = time.Since(out.Report.Started)
	after := r.Stats()
	stats.BytesAdded = after.RawBytes - before.RawBytes
	stats.BytesStored = after.StoredBytes - before.StoredBytes
	for _, v := range out.Report.Resources {
		stats.BytesRead += v.BytesRead
		stats.FilesChanged += uint64(v.Changed)
	}
	if parent == nil {
		stats.FilesNew = stats.Files
		stats.FilesChanged = 0
	} else {
		stats.FilesSkipped = stats.Files - min(stats.Files, stats.FilesChanged)
	}
	sn := &repo.Snapshot{Time: time.Now().UTC(), Hostname: "m365-" + c.Tenant(), Paths: []string{"/m365-managed"}, Tags: append(append([]string{}, tags...), ManagedTag), Tree: tid, Stats: stats, ProgramVersion: version}
	id, e := r.SaveSnapshot(ctx, sn)
	if e != nil {
		return out, e
	}
	sn.ID = id
	out.Snapshot = sn
	out.Report.Finished = time.Now().UTC()
	// Completed resource snapshots are temporary indexes. Their trees are now
	// reachable from the aggregate, including every retained older aggregate.
	all, e := r.ListSnapshots(ctx)
	if e != nil {
		return out, e
	}
	for _, tmp := range all {
		if slices.Contains(tmp.Tags, collectionTag) {
			if e = r.RemoveSnapshot(ctx, tmp.ID); e != nil {
				return out, e
			}
		}
	}
	return out, nil
}
func PlanManaged(ctx context.Context, r *repo.Repository, ref, resource string, ids []string) (*CollectionPoint, int, error) {
	p, e := ManagedPoint(ctx, r, ref, resource)
	if e != nil {
		return nil, 0, e
	}
	items, e := selectedCollection(p, ids)
	if e != nil {
		return nil, 0, e
	}
	for _, it := range items {
		if !it.IsFolder {
			if e = verifyCollectionItem(ctx, r, it); e != nil {
				return nil, 0, e
			}
		}
	}
	return p, len(items), nil
}
func (c *Client) RestoreManaged(ctx context.Context, r *repo.Repository, ref, resource string, ids []string, destination, journal string, progress func(RestoreProgress)) (CollectionRestoreResult, error) {
	p, _, e := PlanManaged(ctx, r, ref, resource, ids)
	if e != nil {
		return CollectionRestoreResult{}, e
	}
	return c.restoreCollectionLocked(ctx, r, p, ids, destination, journal, progress)
}
func ManagedJobName(id int64) string { return fmt.Sprintf("console-job-%d", id) }

func ManagedSample(ctx context.Context, r *repo.Repository, ref, key string) (*RepositorySample, error) {
	p, e := ManagedPoint(ctx, r, ref, key)
	if e != nil {
		return nil, e
	}
	retained := false
	set, err := ReadManagedSet(ctx, r, ref)
	if err != nil {
		return nil, err
	}
	for _, x := range set.Resources {
		if x.Resource.Key == key {
			retained = !x.Current
		}
	}
	b := &Bundle{Retained: retained, Version: 3, Service: p.Resource.Service, Tenant: p.Tenant, SourceUser: p.Resource.Account, SourceMailbox: p.Resource.Account, SourceFolder: p.Resource.ID, FolderName: p.Resource.Name, Captured: p.Captured}
	for i, it := range p.Items {
		if it.IsFolder {
			continue
		}
		preview := it.Preview
		if preview == nil {
			preview = &MailPreview{Subject: it.Name}
		}
		b.Items = append(b.Items, StoredItem{ID: it.ID, ChangeKey: it.Version, Type: it.Type, File: fmt.Sprint(i), Bytes: int(it.Data.Size), SHA256: it.SHA256, Preview: preview})
	}
	return &RepositorySample{Snapshot: ref, Manifest: b}, nil
}
func ManagedPreview(ctx context.Context, r *repo.Repository, ref, key, id string) (*MailPreview, []CapturedAttachment, bool, error) {
	p, e := ManagedPoint(ctx, r, ref, key)
	if e != nil {
		return nil, nil, false, e
	}
	for _, it := range p.Items {
		if it.ID != id {
			continue
		}
		preview := it.Preview
		if it.PreviewData != nil {
			raw, e := readCollectionData(ctx, r, *it.PreviewData, 1<<20)
			if e != nil {
				return nil, nil, false, e
			}
			var v MailPreview
			if json.Unmarshal(raw, &v) != nil || !validPreview(&v) {
				return nil, nil, false, errors.New("invalid managed preview")
			}
			preview = &v
		}
		return preview, it.Attachments, p.Resource.Mailbox == "", nil
	}
	return nil, nil, false, errors.New("managed item absent")
}
func ManagedDownload(ctx context.Context, r *repo.Repository, ref, key, id string, attachment int, out io.Writer) (string, error) {
	p, e := ManagedPoint(ctx, r, ref, key)
	if e != nil {
		return "", e
	}
	for _, it := range p.Items {
		if it.ID != id {
			continue
		}
		name := it.Name
		if attachment >= 0 {
			if attachment >= len(it.Attachments) || it.Attachments[attachment].Data == nil {
				return "", errors.New("managed attachment unavailable")
			}
			a := it.Attachments[attachment]
			it.Data = *a.Data
			it.SHA256 = a.SHA256
			name = a.Name
		} else if p.Resource.Mailbox != "" || it.IsFolder {
			return "", errors.New("select a captured file")
		}
		if e = verifyCollectionData(ctx, r, it); e != nil {
			return "", e
		}
		_, e = io.Copy(out, &collectionReader{ctx: ctx, r: r, node: it.Data})
		return name, e
	}
	return "", errors.New("managed item absent")
}
