package m365native

// Resource snapshots deliberately commit independently. Their delta cursor is
// encrypted inside the SAME committed catalog as their data references; a failed
// resource cannot advance its cursor or replace its last successful point.
import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/max-zit/backupzit/internal/repo"
	"github.com/restic/chunker"
)

const collectionTag = "m365-resource-v1"
const collectionWorkingTag = "m365-resource-working-v1"
const collectionRoot = "m365-resource-v1"
const maxCollectionItems = 100000

// CollectionJob is a new, explicit test job. Existing console jobs and legacy
// snapshots are never adopted or modified by this implementation.
type CollectionJob struct {
	Version        int      `json:"version"`
	Name           string   `json:"name"`
	Users          []string `json:"users"`
	SiteIDs        []string `json:"siteIds,omitempty"`
	SiteURLs       []string `json:"siteUrls,omitempty"`
	NoOneDrive     []string `json:"noOneDrive,omitempty"`
	Services       []string `json:"services"`
	ReconcileHours int      `json:"reconcileHours"`
}
type Resource struct {
	Key        string `json:"key"`
	Account    string `json:"account"`
	Service    string `json:"service"`
	ID         string `json:"id"`
	Mailbox    string `json:"mailbox,omitempty"`
	FolderType string `json:"folderType,omitempty"`
	Name       string `json:"name"`
	Parent     string `json:"parent,omitempty"`
}
type CollectionItem struct {
	Attachments []CapturedAttachment `json:"attachments,omitempty"`
	ID          string               `json:"id"`
	Version     string               `json:"changeKey"`
	Type        string               `json:"type"`
	Name        string               `json:"name"`
	Parent      string               `json:"parent,omitempty"`
	IsFolder    bool                 `json:"isFolder,omitempty"`
	SHA256      string               `json:"sha256,omitempty"`
	Data        repo.Node            `json:"data"`
	PreviewData *repo.Node           `json:"previewData,omitempty"`
	Preview     *MailPreview         `json:"preview,omitempty"` // small searchable metadata only
}
type CollectionPoint struct {
	ItemCount  int              `json:"itemCount"`
	Working    bool             `json:"working,omitempty"`
	Version    int              `json:"version"`
	Snapshot   string           `json:"snapshot,omitempty"`
	Tenant     string           `json:"tenant"`
	Job        string           `json:"job"`
	Resource   Resource         `json:"resource"`
	Captured   time.Time        `json:"capturedAt"`
	Reconciled time.Time        `json:"reconciledAt"`
	Cursor     string           `json:"-"` // serialized separately: never exposed by the portal
	Items      []CollectionItem `json:"items"`
}
type diskCollection struct {
	*CollectionPoint
	Cursor string `json:"cursor,omitempty"`
}
type CollectionOutcome struct {
	BytesRead uint64   `json:"bytesRead"`
	Resource  Resource `json:"resource"`
	Snapshot  string   `json:"snapshot,omitempty"`
	Items     int      `json:"items"`
	Changed   int      `json:"changed"`
	Deleted   int      `json:"deleted"`
	Error     string   `json:"error,omitempty"`
}
type CollectionReport struct {
	Warnings  []DiscoveryIssue    `json:"warnings,omitempty"`
	Started   time.Time           `json:"started"`
	Finished  time.Time           `json:"finished"`
	Status    string              `json:"status"`
	Resources []CollectionOutcome `json:"resources"`
}

func resourceKey(tenant, job, account, service, id string) string {
	s := sha256.Sum256([]byte(strings.Join([]string{tenant, job, account, service, id}, "\x00")))
	return hex.EncodeToString(s[:])
}
func (j CollectionJob) Validate() error {
	if j.Version != 1 || j.Name == "" || len(j.Name) > 128 || len(j.Users)+len(j.SiteIDs)+len(j.SiteURLs) == 0 || len(j.Users) > 1000 || len(j.SiteIDs) > 1000 || j.ReconcileHours < 1 || j.ReconcileHours > 720 {
		return errors.New("invalid collection job or reconciliation interval (1..720 hours)")
	}
	seen := map[string]bool{}
	for _, s := range j.Services {
		if !slices.Contains([]string{"Mail", "Calendar", "Contacts", "OneDrive", "SharePoint"}, s) || seen[s] {
			return errors.New("invalid or duplicate collection service")
		}
		seen[s] = true
	}
	if len(seen) == 0 {
		return errors.New("choose collection services")
	}
	for _, u := range j.Users {
		if !validUPN(u) {
			return errors.New("invalid account in collection job")
		}
	}
	for _, web := range j.SiteURLs {
		if _, e := collectionSiteURL(web); e != nil {
			return e
		}
	}
	for _, user := range j.NoOneDrive {
		if !slices.ContainsFunc(j.Users, func(s string) bool { return strings.EqualFold(s, user) }) {
			return errors.New("noOneDrive must name an explicitly selected user")
		}
	}
	for _, id := range j.SiteIDs {
		if !safeResourceID(id) {
			return errors.New("invalid site ID")
		}
	}
	return nil
}
func safeResourceID(s string) bool {
	return s != "" && len(s) < 8192 && !strings.ContainsAny(s, "/\\\r\n\x00?#") && s != "." && s != ".."
}
func folderService(typ string) string {
	switch typ {
	case "IPF.Note":
		return "Mail"
	case "IPF.Appointment":
		return "Calendar"
	case "IPF.Contact":
		return "Contacts"
	}
	return ""
}

// DiscoverResources is strict for diagnostics. Collection uses discoverResources
// with a warning sink to tolerate an unavailable initial OneDrive listing.
func (c *Client) DiscoverResources(ctx context.Context, j CollectionJob) ([]Resource, error) {
	return c.discoverResources(ctx, j, nil)
}

func (c *Client) discoverResources(ctx context.Context, j CollectionJob, warn func(DiscoveryIssue)) ([]Resource, error) {
	if e := j.Validate(); e != nil {
		return nil, e
	}
	var out []Resource
	add := func(r Resource) {
		r.Key = resourceKey(c.Tenant(), j.Name, r.Account, r.Service, r.ID)
		out = append(out, r)
	}
	for _, user := range j.Users {
		if slices.ContainsFunc(j.Services, func(s string) bool { return s == "Mail" || s == "Calendar" || s == "Contacts" }) {
			box, e := c.PrimaryMailbox(ctx, user)
			if e != nil {
				return nil, fmt.Errorf("discover primary mailbox for %s: %w", user, e)
			}
			fs, e := c.Folders(ctx, box)
			if e != nil {
				return nil, fmt.Errorf("list mailbox folders for %s: %w", user, e)
			}
			for _, f := range fs {
				service := folderService(f.Type)
				if service != "" && slices.Contains(j.Services, service) {
					add(Resource{Account: user, Service: service, ID: f.ID, Mailbox: box, FolderType: f.Type, Name: f.Name, Parent: f.Parent})
				}
			}
		}
		if slices.Contains(j.Services, "OneDrive") && !slices.ContainsFunc(j.NoOneDrive, func(s string) bool { return strings.EqualFold(s, user) }) {
			ds, e := c.driveResources(ctx, "/users/"+url.PathEscape(user)+"/drives", user, "OneDrive")
			if e != nil {
				var unavailable *oneDriveUnavailable
				if warn != nil && errors.As(e, &unavailable) {
					warn(DiscoveryIssue{Scope: user, Service: "OneDrive", HTTPStatus: 404, Code: "ResourceNotFound", Error: "OneDrive unavailable; skipped for this run and will be checked again next run"})
					continue
				}
				return nil, fmt.Errorf("discover OneDrive for %s: %w", user, e)
			}
			for _, r := range ds {
				add(r)
			}
		}
	}
	if slices.Contains(j.Services, "SharePoint") {
		sites := append([]string{}, j.SiteIDs...)
		for _, web := range j.SiteURLs {
			id, e := c.resolveCollectionSite(ctx, web)
			if e != nil {
				return nil, fmt.Errorf("resolve SharePoint site %s: %w", web, e)
			}
			sites = append(sites, id)
		}
		for _, site := range sites {
			ds, e := c.driveResources(ctx, "/sites/"+url.PathEscape(site)+"/drives", site, "SharePoint")
			if e != nil {
				return nil, fmt.Errorf("discover SharePoint libraries for %s: %w", site, e)
			}
			for _, r := range ds {
				add(r)
			}
		}
	}
	keys := map[string]bool{}
	for _, r := range out {
		if keys[r.Key] {
			return nil, errors.New("duplicate discovered resource")
		}
		keys[r.Key] = true
	}
	return out, nil
}

// Graph continuations must retain the exact collection and API origin. Never
// resolve a stored opaque token as an arbitrary URL or copy a bearer elsewhere.
func (c *Client) scopedLink(current, next string) (string, error) {
	base, e := url.Parse(c.graph)
	if e != nil {
		return "", e
	}
	from, e := url.Parse(c.graph + current)
	if e != nil {
		return "", e
	}
	ref, e := url.Parse(next)
	if e != nil {
		return "", errors.New("invalid continuation")
	}
	u := from.ResolveReference(ref)
	if u.User != nil || u.Fragment != "" || u.Scheme != base.Scheme || u.Host != base.Host || u.EscapedPath() != from.EscapedPath() {
		return "", errors.New("continuation outside resource collection")
	}
	p := strings.TrimPrefix(u.EscapedPath(), base.EscapedPath())
	if !strings.HasPrefix(p, "/") {
		return "", errors.New("invalid collection root")
	}
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return p, nil
}

// Only a missing initial account drive collection may be skipped. A 404 on a
// continuation or on an already discovered drive must remain a capture error.
type oneDriveUnavailable struct{ error }

func (e *oneDriveUnavailable) Unwrap() error { return e.error }

func (c *Client) driveResources(ctx context.Context, path, account, service string) ([]Resource, error) {
	var out []Resource
	seen := map[string]bool{}
	initial := path
	for path != "" {
		if seen[path] || len(seen) >= 1000 {
			return nil, errors.New("drive collection cycle or page limit")
		}
		seen[path] = true
		var p struct {
			Value []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"value"`
			Next string `json:"@odata.nextLink"`
		}
		if e := c.graphJSON(ctx, "GET", path, nil, &p, true); e != nil {
			var api *APIError
			if service == "OneDrive" && len(seen) == 1 && errors.As(e, &api) && api.Status == 404 && api.Code == "ResourceNotFound" {
				return nil, &oneDriveUnavailable{e}
			}
			return nil, e
		}
		for _, d := range p.Value {
			if !safeResourceID(d.ID) {
				return nil, errors.New("invalid drive identity")
			}
			out = append(out, Resource{ID: d.ID, Name: d.Name, Account: account, Service: service})
		}
		path = ""
		if p.Next != "" {
			var e error
			path, e = c.scopedLink(initial, p.Next)
			if e != nil {
				return nil, e
			}
		}
	}
	return out, nil
}
func collectionDeltaPath(r Resource) string {
	if r.Mailbox != "" {
		p, _ := mailboxPath(r.Mailbox)
		return p + "/folders/" + url.PathEscape(r.ID) + "/items/delta"
	}
	return "/drives/" + url.PathEscape(r.ID) + "/root/delta"
}

type deltaItem struct {
	Item
	ETag   string `json:"eTag"`
	Name   string `json:"name"`
	Parent struct {
		ID string `json:"id"`
	} `json:"parentReference"`
	Folder  json.RawMessage `json:"folder"`
	File    json.RawMessage `json:"file"`
	Root    json.RawMessage `json:"root"`
	Removed json.RawMessage `json:"@removed"`
	Deleted json.RawMessage `json:"deleted"`
}

func present(raw json.RawMessage) bool { return len(raw) > 0 && string(raw) != "null" }
func (c *Client) resourceDelta(ctx context.Context, r Resource, cursor string) ([]deltaItem, string, error) {
	initial := collectionDeltaPath(r)
	path := initial
	if cursor != "" {
		var e error
		if strings.HasPrefix(cursor, "/") {
			cursor = c.graph + cursor
		}
		path, e = c.deltaLink(initial, cursor, r)
		if e != nil {
			return nil, "", e
		}
	}
	seen := map[string]bool{}
	latest := map[string]deltaItem{}
	for path != "" {
		if seen[path] || len(seen) >= 10000 {
			return nil, "", errors.New("resource delta cycle or page limit")
		}
		seen[path] = true
		var p struct {
			Value []deltaItem `json:"value"`
			Next  string      `json:"@odata.nextLink"`
			Delta string      `json:"@odata.deltaLink"`
		}
		if e := c.graphJSON(ctx, "GET", path, nil, &p, true); e != nil {
			return nil, "", e
		}
		for _, it := range p.Value {
			if it.ID == "" {
				return nil, "", errors.New("delta item has no identity")
			}
			latest[it.ID] = it
			if len(latest) > maxCollectionItems {
				return nil, "", errors.New("resource exceeds tested item bound")
			}
		}
		if p.Next != "" && p.Delta != "" {
			return nil, "", errors.New("ambiguous delta continuation")
		}
		if p.Next == "" {
			if p.Delta == "" {
				return nil, "", errors.New("delta ended without a checkpoint")
			}
			next, e := c.deltaLink(initial, p.Delta, r)
			if e != nil {
				return nil, "", e
			}
			items := make([]deltaItem, 0, len(latest))
			for _, it := range latest {
				items = append(items, it)
			}
			sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
			return items, next, nil
		}
		var e error
		path, e = c.deltaLink(initial, p.Next, r)
		if e != nil {
			return nil, "", e
		}
	}
	return nil, "", errors.New("delta incomplete")
}
func (c *Client) deltaLink(initial, next string, r Resource) (string, error) {
	if r.Mailbox == "" {
		return c.scopedLink(initial, next)
	}
	// The native API may return OData keys and case variations for static labels.
	// Remove only the terminal delta label before identity comparison.
	base, e := url.Parse(c.graph)
	if e != nil {
		return "", e
	}
	from, _ := url.Parse(c.graph + initial)
	ref, e := url.Parse(next)
	if e != nil {
		return "", errors.New("invalid mailbox delta link")
	}
	u := from.ResolveReference(ref)
	if u.User != nil || u.Fragment != "" || u.Scheme != base.Scheme || u.Host != base.Host || !strings.HasPrefix(u.EscapedPath(), base.EscapedPath()+"/") {
		return "", errors.New("mailbox delta changed origin")
	}
	path := strings.TrimPrefix(u.EscapedPath(), base.EscapedPath())
	parts := strings.Split(path, "/")
	if !strings.EqualFold(parts[len(parts)-1], "delta") {
		return "", errors.New("not a mailbox delta collection")
	}
	shape, e := nativeCollection(strings.Join(parts[:len(parts)-1], "/"))
	if e != nil || shape != (collectionID{mailbox: r.Mailbox, folder: r.ID, kind: "items"}) {
		return "", errors.New("mailbox delta changed resource")
	}
	if u.RawQuery != "" {
		path += "?" + u.RawQuery
	}
	return path, nil
}
func saveCollectionData(ctx context.Context, r *repo.Repository, name string, reader io.Reader, limit int64) (repo.Node, string, error) {
	n := repo.Node{Name: name, Type: repo.NodeFile, Mode: 0600, ModTime: time.Now().UTC()}
	h := sha256.New()
	bounded := io.LimitReader(reader, limit+1)
	ch := chunker.New(io.TeeReader(bounded, h), r.ChunkerPolynomial())
	buf := make([]byte, chunker.MaxSize)
	for {
		piece, e := ch.Next(buf)
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return n, "", e
		}
		n.Size += uint64(len(piece.Data))
		if n.Size > uint64(limit) {
			return n, "", errors.New("item exceeds configured transfer bound")
		}
		id, _, e := r.SaveBlob(ctx, repo.DataBlob, piece.Data)
		if e != nil {
			return n, "", e
		}
		n.Content = append(n.Content, id)
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}
func readCollectionData(ctx context.Context, r *repo.Repository, n repo.Node, limit uint64) ([]byte, error) {
	if n.Type != repo.NodeFile || n.Size > limit || len(n.Content) > 16384 {
		return nil, errors.New("invalid collection file")
	}
	var raw []byte
	for _, id := range n.Content {
		if e := nativeBlobBound(r, repo.DataBlob, id, max(uint64(chunker.MaxSize), n.Size)); e != nil {
			return nil, e
		}
		b, e := r.LoadBlob(ctx, repo.DataBlob, id)
		if e != nil {
			return nil, e
		}
		if uint64(len(raw))+uint64(len(b)) > n.Size {
			return nil, errors.New("collection file size mismatch")
		}
		raw = append(raw, b...)
	}
	if uint64(len(raw)) != n.Size {
		return nil, errors.New("truncated collection file")
	}
	return raw, nil
}
func loadCollection(ctx context.Context, r *repo.Repository, ref string) (*CollectionPoint, error) {
	sn, e := r.LoadSnapshot(ctx, ref)
	if e != nil {
		return nil, e
	}
	if !slices.Contains(sn.Tags, collectionTag) && !slices.Contains(sn.Tags, collectionWorkingTag) {
		return nil, errors.New("not a resource snapshot")
	}
	return loadCollectionTree(ctx, r, sn.Tree, sn.ID.String())
}
func loadCollectionTree(ctx context.Context, r *repo.Repository, treeID repo.ID, ref string) (*CollectionPoint, error) {
	var e error
	if e = nativeBlobBound(r, repo.TreeBlob, treeID, 32<<20); e != nil {
		return nil, e
	}
	tree, e := r.LoadTree(ctx, treeID)
	if e != nil {
		return nil, e
	}
	var catalog *repo.Node
	for i := range tree.Nodes {
		if tree.Nodes[i].Name == "catalog.json" {
			if catalog != nil {
				return nil, errors.New("duplicate resource catalog")
			}
			catalog = &tree.Nodes[i]
		}
	}
	if catalog == nil {
		return nil, errors.New("missing resource catalog")
	}
	raw, e := readCollectionData(ctx, r, *catalog, 32<<20)
	if e != nil {
		return nil, e
	}
	var disk diskCollection
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&disk) != nil || disk.CollectionPoint == nil || dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("invalid resource catalog")
	}
	p := disk.CollectionPoint
	p.Cursor = disk.Cursor
	p.Snapshot = ref
	if p.Version != 1 || len(p.Items) > maxCollectionItems || !guidRE.MatchString(p.Tenant) || p.Resource.Key != resourceKey(p.Tenant, p.Job, p.Resource.Account, p.Resource.Service, p.Resource.ID) {
		return nil, errors.New("invalid resource identity")
	}
	nodes := map[string]repo.Node{}
	for _, n := range tree.Nodes {
		if _, ok := nodes[n.Name]; ok {
			return nil, errors.New("duplicate resource file")
		}
		nodes[n.Name] = n
	}
	ids := map[string]bool{}
	for _, it := range p.Items {
		if it.ID == "" || ids[it.ID] {
			return nil, errors.New("invalid resource item")
		}
		ids[it.ID] = true
		if !it.IsFolder {
			n, ok := nodes[it.Data.Name]
			if !ok || !sameNode(n, it.Data) || len(it.SHA256) != 64 {
				return nil, errors.New("resource payload is not reachable")
			}
		}
		for _, a := range it.Attachments {
			if a.Data != nil {
				n, ok := nodes[a.Data.Name]
				if !ok || !sameNode(n, *a.Data) || len(a.SHA256) != 64 {
					return nil, errors.New("attachment is not reachable")
				}
			}
		}
		if it.PreviewData != nil {
			n, ok := nodes[it.PreviewData.Name]
			if !ok || !sameNode(n, *it.PreviewData) {
				return nil, errors.New("resource preview is not reachable")
			}
		}
	}
	p.ItemCount = 0
	for _, it := range p.Items {
		if !it.IsFolder {
			p.ItemCount++
		}
	}
	return p, nil
}
func sameNode(a, b repo.Node) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}
func commitCollection(ctx context.Context, r *repo.Repository, p *CollectionPoint) (string, error) {
	raw, e := json.Marshal(diskCollection{CollectionPoint: p, Cursor: p.Cursor})
	if e != nil || len(raw) > 32<<20 {
		return "", errors.New("resource catalog exceeds bound")
	}
	node, _, e := saveCollectionData(ctx, r, "catalog.json", bytes.NewReader(raw), 32<<20)
	if e != nil {
		return "", e
	}
	tree := &repo.Tree{Nodes: []repo.Node{node}}
	names := map[string]bool{"catalog.json": true}
	add := func(n repo.Node) error {
		if names[n.Name] {
			return errors.New("duplicate collection payload name")
		}
		names[n.Name] = true
		tree.Nodes = append(tree.Nodes, n)
		return nil
	}
	var total uint64
	for _, it := range p.Items {
		if !it.IsFolder {
			if e = add(it.Data); e != nil {
				return "", e
			}
			total += it.Data.Size
		}
		for _, a := range it.Attachments {
			if a.Data != nil {
				if e = add(*a.Data); e != nil {
					return "", e
				}
			}
		}
		if it.PreviewData != nil {
			if e = add(*it.PreviewData); e != nil {
				return "", e
			}
		}
	}
	tree.Sort()
	tid, e := r.SaveTree(ctx, tree)
	if e != nil {
		return "", e
	}
	if e = r.Flush(ctx); e != nil {
		return "", e
	}
	tag := collectionTag
	resourceTag := "resource:"
	if p.Working {
		tag = collectionWorkingTag
		resourceTag = "working:"
	}
	sn := &repo.Snapshot{Time: p.Captured, Hostname: "m365-resource", Paths: []string{"/" + collectionRoot}, Tags: []string{tag, resourceTag + p.Resource.Key}, Tree: tid, ProgramVersion: "m365-collection-test1", Stats: repo.SnapshotStats{Files: uint64(len(p.Items)), Bytes: total}}
	id, e := r.SaveSnapshot(ctx, sn)
	return id.String(), e
}

// CollectResource holds a single writer lock, reads the latest successful point,
// and publishes only after all referenced payloads and the final cursor are durable.
func (c *Client) CollectResource(ctx context.Context, dir, key string, j CollectionJob, res Resource) (out CollectionOutcome, err error) {
	out.Resource = res
	if e := j.Validate(); e != nil {
		return out, e
	}
	if res.Key != resourceKey(c.Tenant(), j.Name, res.Account, res.Service, res.ID) {
		return out, errors.New("resource does not belong to this job")
	}
	r, e := openNativeRepository(ctx, dir, key)
	if e != nil {
		return out, e
	}
	defer r.Close()
	lock, e := r.Lock(ctx, true, 0)
	if e != nil {
		return out, e
	}
	defer lock.Unlock()
	return c.collectResourceLocked(ctx, r, j, res)
}
func (c *Client) collectResourceLocked(ctx context.Context, r *repo.Repository, j CollectionJob, res Resource) (out CollectionOutcome, err error) {
	out.Resource = res
	sns, e := r.ListSnapshots(ctx)
	if e != nil {
		return out, e
	}
	var latest *repo.Snapshot
	for _, sn := range sns {
		if (slices.Contains(sn.Tags, "resource:"+res.Key) || slices.Contains(sn.Tags, "working:"+res.Key)) && (latest == nil || sn.Time.After(latest.Time)) {
			latest = sn
		}
	}
	var previous *CollectionPoint
	if latest != nil {
		previous, e = loadCollection(ctx, r, latest.ID.String())
		if e != nil {
			return out, e
		}
	}
	p := &CollectionPoint{Version: 1, Tenant: c.Tenant(), Job: j.Name, Resource: res, Captured: time.Now().UTC()}
	current := map[string]CollectionItem{}
	full := previous == nil || time.Since(previous.Reconciled) > time.Duration(j.ReconcileHours)*time.Hour
	cursor := ""
	if previous != nil {
		p.Reconciled = previous.Reconciled
		if !full {
			cursor = previous.Cursor
			for _, it := range previous.Items {
				current[it.ID] = it
			}
		}
	}
	changes, next, e := c.resourceDelta(ctx, res, cursor)
	var apiErr *APIError
	if e != nil && cursor != "" && errors.As(e, &apiErr) && apiErr.Status == 410 {
		full = true
		clear(current)
		changes, next, e = c.resourceDelta(ctx, res, "")
	}
	if e != nil {
		return out, e
	}
	if full {
		p.Reconciled = p.Captured
	}
	p.Cursor = next
	prior := map[string]CollectionItem{}
	if previous != nil {
		for _, it := range previous.Items {
			prior[it.ID] = it
		}
	}
	processed := 0
	var checkpointIDs []repo.ID
	tombstones := map[string]bool{}
	checkpoint := func() error {
		work := *p
		work.Working = true
		work.Captured = time.Now().UTC()
		work.Cursor = cursor
		work.Reconciled = time.Time{}
		if previous != nil {
			work.Reconciled = previous.Reconciled
		}
		work.Items = nil
		merged := map[string]CollectionItem{}
		for id, it := range prior {
			merged[id] = it
		}
		for id, it := range current {
			merged[id] = it
		}
		for _, it := range merged {
			work.Items = append(work.Items, it)
		}
		slices.SortFunc(work.Items, func(a, b CollectionItem) int { return strings.Compare(a.ID, b.ID) })
		ref, e := commitCollection(ctx, r, &work)
		if e == nil {
			id, _ := repo.ParseID(ref)
			checkpointIDs = append(checkpointIDs, id)
		}
		return e
	}
	for _, change := range changes {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		if present(change.Removed) || present(change.Deleted) {
			delete(current, change.ID)
			tombstones[change.ID] = true
			continue
		}
		if present(change.Root) {
			continue
		}
		version := change.ChangeKey
		if res.Mailbox == "" {
			version = change.ETag
		}
		isFolder := present(change.Folder)
		if version == "" && !isFolder {
			return out, errors.New("changed item has no stable version")
		}
		if old, ok := prior[change.ID]; ok && old.Version == version && old.IsFolder == isFolder {
			old.Name = change.Name
			if old.Name == "" {
				old.Name = old.PreviewSubject()
			}
			old.Parent = change.Parent.ID
			current[change.ID] = old
			continue
		}
		it := CollectionItem{ID: change.ID, Version: version, Type: change.Type, Name: change.Name, Parent: change.Parent.ID, IsFolder: isFolder}
		hash := sha256.Sum256([]byte(change.ID))
		name := hex.EncodeToString(hash[:])
		if isFolder {
			current[it.ID] = it
			continue
		}
		if res.Mailbox != "" {
			// Each export is bounded to one native item, keeping peak transfer memory
			// independent of mailbox size. Native export still validates the change key.
			exp, e := c.exportResource(ctx, res.Mailbox, change.Item)
			if e != nil {
				return out, e
			}
			data, e := base64.StdEncoding.DecodeString(exp.Data)
			if e != nil {
				return out, e
			}
			it.Data, it.SHA256, e = saveCollectionData(ctx, r, name+".fts", bytes.NewReader(data), maxResponse)
			clear(data)
			if e != nil {
				return out, e
			}
			preview, e := c.collectionPreview(ctx, res, change.Item)
			if e != nil {
				return out, e
			}
			raw, _ := json.Marshal(preview)
			pn, _, e := saveCollectionData(ctx, r, name+".preview", bytes.NewReader(raw), 1<<20)
			if e != nil {
				return out, e
			}
			it.PreviewData = &pn
			small := *preview
			small.Body = ""
			small.HTML = ""
			small.BodyAvailable = false
			small.HTMLAvailable = false
			small.BodyTruncated = false
			small.HTMLTruncated = false
			it.Preview = &small
			if res.Service == "Mail" {
				it.Attachments, e = c.captureCollectionAttachments(ctx, r, res, change.Item, name)
				if e != nil {
					return out, e
				}
			}
			it.Name = preview.Subject
		} else {
			if !present(change.File) {
				return out, errors.New("unsupported drive item; capture not committed")
			}
			body, e := c.downloadDrive(ctx, res.ID, change.ID, version)
			if e != nil {
				return out, e
			}
			it.Data, it.SHA256, e = saveCollectionData(ctx, r, name+".bin", body, 1<<40)
			body.Close()
			if e != nil {
				return out, e
			}
			if e = c.driveVersion(ctx, res.ID, change.ID, version); e != nil {
				return out, e
			}
			it.Preview = &MailPreview{Subject: it.Name}
		}
		out.BytesRead += it.Data.Size
		for _, a := range it.Attachments {
			if a.Data != nil {
				out.BytesRead += a.Data.Size
			}
		}
		current[it.ID] = it
		processed++
		if processed%20 == 0 {
			if e = checkpoint(); e != nil {
				return out, e
			}
		}
		out.Changed++
	}
	// Tombstoned folders remove descendants from the new live view only.
	if res.Mailbox == "" {
		for id, it := range current {
			parent := it.Parent
			seen := map[string]bool{id: true}
			for parent != "" {
				if tombstones[parent] {
					delete(current, id)
					break
				}
				if seen[parent] {
					return out, errors.New("cyclic drive parent chain")
				}
				seen[parent] = true
				p, ok := current[parent]
				if !ok {
					p, ok = prior[parent]
				}
				if !ok {
					break
				}
				parent = p.Parent
			}
		}
	}
	if len(current) > maxCollectionItems {
		return out, errors.New("resource exceeds tested item bound")
	}
	for id := range prior {
		if _, ok := current[id]; !ok {
			out.Deleted++
		}
	}
	for _, it := range current {
		p.Items = append(p.Items, it)
	}
	sort.Slice(p.Items, func(i, j int) bool { return p.Items[i].ID < p.Items[j].ID })
	p.Captured = time.Now().UTC()
	out.Snapshot, e = commitCollection(ctx, r, p)
	out.Items = len(p.Items)
	if e == nil {
		for _, id := range checkpointIDs {
			if err := r.RemoveSnapshot(ctx, id); err != nil {
				return out, errors.New("capture committed but checkpoint cleanup failed")
			}
		}
		for _, sn := range sns {
			if slices.Contains(sn.Tags, "working:"+res.Key) {
				if err := r.RemoveSnapshot(ctx, sn.ID); err != nil {
					return out, errors.New("capture committed but old checkpoint cleanup failed")
				}
			}
		}
	}
	return out, e
}
func (it CollectionItem) PreviewSubject() string {
	if it.Preview != nil {
		return it.Preview.Subject
	}
	return it.Name
}
func (c *Client) exportResource(ctx context.Context, mailbox string, it Item) (ExportedItem, error) {
	// Keep the original sample guard intact. The resource engine supports the
	// three explicitly chosen Exchange item classes; opaque bytes are not parsed.
	if it.ID == "" || it.ChangeKey == "" || it.Type == "" || len(it.Type) > 512 {
		return ExportedItem{}, errors.New("invalid mailbox item identity or class")
	}
	return c.exportItem(ctx, mailbox, it)
}
func (c *Client) exportItem(ctx context.Context, mailbox string, it Item) (ExportedItem, error) {
	p, e := mailboxPath(mailbox)
	if e != nil {
		return ExportedItem{}, e
	}
	var reply struct {
		Value []ExportedItem `json:"value"`
	}
	if e = c.graphJSON(ctx, "POST", p+"/exportItems", map[string]any{"itemIds": []string{it.ID}}, &reply, true); e != nil {
		return ExportedItem{}, e
	}
	if len(reply.Value) != 1 {
		return ExportedItem{}, errors.New("incomplete resource export")
	}
	x := reply.Value[0]
	if x.ItemID != it.ID || x.ChangeKey == "" || x.ChangeKey != it.ChangeKey || present(x.Error) {
		return ExportedItem{}, errors.New("resource changed or failed during export")
	}
	b, e := base64.StdEncoding.DecodeString(x.Data)
	if e != nil || len(b) == 0 {
		return ExportedItem{}, errors.New("invalid opaque export")
	}
	clear(b)
	return x, nil
}
func (c *Client) collectionPreview(ctx context.Context, res Resource, it Item) (*MailPreview, error) {
	if res.Service == "Mail" {
		return c.mailPreview(ctx, res.Mailbox, res.ID, res.Account, it)
	}
	p, _ := mailboxPath(res.Mailbox)
	var x struct {
		ID         string `json:"id"`
		ChangeKey  string `json:"changeKey"`
		Properties []struct {
			ID    string `json:"id"`
			Value string `json:"value"`
		} `json:"singleValueExtendedProperties"`
	}
	q := url.Values{"$expand": {"singleValueExtendedProperties($filter=id eq 'String 0x0037')"}}
	if e := c.graphJSON(ctx, "GET", p+"/folders/"+url.PathEscape(res.ID)+"/items/"+url.PathEscape(it.ID)+"?"+q.Encode(), nil, &x, true); e != nil {
		return nil, e
	}
	if x.ID != it.ID || x.ChangeKey != it.ChangeKey {
		return nil, errors.New("item preview version mismatch")
	}
	out := &MailPreview{}
	for _, v := range x.Properties {
		if !samePreviewProperty(v.ID, "String 0x0037") {
			return nil, errors.New("unexpected item preview property")
		}
		out.Subject = v.Value
	}
	return c.structuredPreview(ctx, res, it, out)
}
func (c *Client) driveVersion(ctx context.Context, drive, id, version string) error {
	var x struct {
		ID   string `json:"id"`
		ETag string `json:"eTag"`
	}
	e := c.graphJSON(ctx, "GET", "/drives/"+url.PathEscape(drive)+"/items/"+url.PathEscape(id)+"?$select=id,eTag", nil, &x, true)
	if e != nil {
		return e
	}
	if x.ID != id || x.ETag != version {
		return errors.New("drive item changed during transfer")
	}
	return nil
}
func (c *Client) downloadDrive(ctx context.Context, drive, id, version string) (io.ReadCloser, error) {
	if e := c.driveVersion(ctx, drive, id, version); e != nil {
		return nil, e
	}
	token, e := c.auth.token(ctx, "")
	if e != nil {
		return nil, e
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", c.graph+"/drives/"+url.PathEscape(drive)+"/items/"+url.PathEscape(id)+"/content", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, e := c.http.Do(req)
	if e != nil {
		return nil, errors.New("drive download interrupted")
	}
	if res.StatusCode == 302 || res.StatusCode == 303 || res.StatusCode == 307 {
		location := res.Header.Get("Location")
		res.Body.Close()
		u, e := url.Parse(location)
		if e != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Port() != "" || !(strings.HasSuffix(strings.ToLower(u.Hostname()), ".sharepoint.com") || strings.HasSuffix(strings.ToLower(u.Hostname()), ".1drv.com")) {
			return nil, errors.New("refused drive download authority")
		}
		req, _ = http.NewRequestWithContext(ctx, "GET", u.String(), nil)
		res, e = c.http.Do(req)
		if e != nil {
			return nil, errors.New("drive download interrupted")
		}
	}
	if res.StatusCode != 200 {
		res.Body.Close()
		return nil, &APIError{Status: res.StatusCode, Code: "download_failed"}
	}
	return res.Body, nil
}

// CollectJob continues other resources after an individual failure and reports
// partial explicitly. It never labels a failed resource as freshly protected.
func (c *Client) CollectJob(ctx context.Context, dir, key string, j CollectionJob) (CollectionReport, error) {
	out := CollectionReport{Started: time.Now().UTC(), Status: "failed"}
	resources, e := c.discoverResources(ctx, j, func(w DiscoveryIssue) { out.Warnings = append(out.Warnings, w) })
	if e != nil || len(resources) == 0 {
		out.Status = "failed"
		out.Finished = time.Now().UTC()
		if e == nil {
			e = errors.New("job discovered no selected resources")
		}
		return out, e
	}
	r, e := openNativeRepository(ctx, dir, key)
	if e != nil {
		return out, e
	}
	defer r.Close()
	lock, e := r.Lock(ctx, true, 0)
	if e != nil {
		return out, e
	}
	defer lock.Unlock()
	out.Resources = make([]CollectionOutcome, len(resources))
	queue := make(chan int)
	var workers sync.WaitGroup
	for range min(4, len(resources)) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for index := range queue {
				v, err := c.collectResourceLocked(ctx, r, j, resources[index])
				if err != nil {
					v.Error = "Resource capture failed; prior restore point retained"
					var api *APIError
					if errors.As(err, &api) {
						v.Error = api.Error()
					}
				}
				out.Resources[index] = v
			}
		}()
	}
	for i := range resources {
		queue <- i
	}
	close(queue)
	workers.Wait()
	out.Finished = time.Now().UTC()
	out.Status = "success"
	if len(out.Warnings) > 0 {
		out.Status = "warning"
	}
	for _, v := range out.Resources {
		if v.Error != "" {
			out.Status = "partial"
		}
	}
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	if out.Status == "partial" {
		return out, errors.New("one or more resources failed; inspect resource outcomes")
	}
	return out, nil
}

func CollectionCatalog(ctx context.Context, dir, key string) ([]CollectionPoint, error) {
	r, e := openNativeRepository(ctx, dir, key)
	if e != nil {
		return nil, e
	}
	defer r.Close()
	lock, e := r.Lock(ctx, false, 0)
	if e != nil {
		return nil, e
	}
	defer lock.Unlock()
	sns, e := r.ListSnapshots(ctx)
	if e != nil {
		return nil, e
	}
	out := []CollectionPoint{}
	for _, sn := range sns {
		if !slices.Contains(sn.Tags, collectionTag) {
			continue
		}
		p, e := loadCollection(ctx, r, sn.ID.String())
		if e != nil {
			return nil, e
		}
		p.ItemCount = 0
		for _, it := range p.Items {
			if !it.IsFolder {
				p.ItemCount++
			}
		}
		p.Items = nil
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Captured.After(out[j].Captured) })
	return out, nil
}
func LoadCollectionPoint(ctx context.Context, dir, key, ref string) (*CollectionPoint, error) {
	if !fullCollectionID(ref) {
		return nil, errors.New("full resource snapshot ID required")
	}
	r, e := openNativeRepository(ctx, dir, key)
	if e != nil {
		return nil, e
	}
	defer r.Close()
	lock, e := r.Lock(ctx, false, 0)
	if e != nil {
		return nil, e
	}
	defer lock.Unlock()
	p, e := loadCollection(ctx, r, ref)
	if e == nil && p.Working {
		return nil, errors.New("in-progress checkpoint is not a restore point")
	}
	return p, e
}
func fullCollectionID(s string) bool { id, e := repo.ParseID(s); return e == nil && id.String() == s }
func LoadCollectionPreview(ctx context.Context, dir, key, ref, id string) (*MailPreview, error) {
	r, e := openNativeRepository(ctx, dir, key)
	if e != nil {
		return nil, e
	}
	defer r.Close()
	lock, e := r.Lock(ctx, false, 0)
	if e != nil {
		return nil, e
	}
	defer lock.Unlock()
	p, e := loadCollection(ctx, r, ref)
	if e != nil {
		return nil, e
	}
	for _, it := range p.Items {
		if it.ID != id {
			continue
		}
		if it.PreviewData == nil {
			return it.Preview, nil
		}
		b, e := readCollectionData(ctx, r, *it.PreviewData, 1<<20)
		if e != nil {
			return nil, e
		}
		var v MailPreview
		if json.Unmarshal(b, &v) != nil || !validPreview(&v) {
			return nil, errors.New("invalid captured preview")
		}
		return &v, nil
	}
	return nil, errors.New("item not present at this point")
}

// VerifyCollection reads every payload and its digest, never contacting Graph.
func VerifyCollection(ctx context.Context, dir, key, ref string) (int, error) {
	r, e := openNativeRepository(ctx, dir, key)
	if e != nil {
		return 0, e
	}
	defer r.Close()
	lock, e := r.Lock(ctx, false, 0)
	if e != nil {
		return 0, e
	}
	defer lock.Unlock()
	p, e := loadCollection(ctx, r, ref)
	if e != nil {
		return 0, e
	}
	n := 0
	for _, it := range p.Items {
		if it.IsFolder {
			continue
		}
		if e = verifyCollectionData(ctx, r, it); e != nil {
			return n, e
		}
		for _, a := range it.Attachments {
			if a.Data != nil {
				part := CollectionItem{Data: *a.Data, SHA256: a.SHA256}
				if e = verifyCollectionData(ctx, r, part); e != nil {
					return n, e
				}
			}
		}
		n++
	}
	return n, nil
}
func verifyCollectionData(ctx context.Context, r *repo.Repository, it CollectionItem) error {
	h := sha256.New()
	var size uint64
	for _, id := range it.Data.Content {
		if e := nativeBlobBound(r, repo.DataBlob, id, chunker.MaxSize); e != nil {
			return e
		}
		b, e := r.LoadBlob(ctx, repo.DataBlob, id)
		if e != nil {
			return e
		}
		size += uint64(len(b))
		h.Write(b)
		clear(b)
	}
	if size != it.Data.Size || hex.EncodeToString(h.Sum(nil)) != it.SHA256 {
		return errors.New("resource payload integrity verification failed")
	}
	return nil
}

func verifyCollectionItem(ctx context.Context, r *repo.Repository, it CollectionItem) error {
	if e := verifyCollectionData(ctx, r, it); e != nil {
		return e
	}
	for _, a := range it.Attachments {
		if a.Data != nil {
			if e := verifyCollectionData(ctx, r, CollectionItem{Data: *a.Data, SHA256: a.SHA256}); e != nil {
				return e
			}
		}
	}
	if it.PreviewData != nil {
		raw, e := readCollectionData(ctx, r, *it.PreviewData, 1<<20)
		if e != nil {
			return e
		}
		var preview MailPreview
		if json.Unmarshal(raw, &preview) != nil || !validPreview(&preview) {
			return errors.New("invalid captured preview")
		}
	}
	return nil
}
