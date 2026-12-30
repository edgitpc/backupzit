package m365native

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/max-zit/backupzit/internal/repo"
)

const MaxCollectionRestore = 1000

type CollectionRestoreResult struct {
	Destination         string `json:"destination"`
	Folder              string `json:"folder"`
	Acknowledged        int    `json:"acknowledged"`
	VerifiedAttachments int    `json:"verifiedAttachments"`
	VerifiedFiles       int    `json:"verifiedFiles"`
	Journal             string `json:"journal"`
}
type collectionRestoreEvent struct {
	At          time.Time `json:"at"`
	Phase       string    `json:"phase"`
	Snapshot    string    `json:"snapshot"`
	Tenant      string    `json:"tenant"`
	Destination string    `json:"destination"`
	Selected    []string  `json:"selected,omitempty"`
	Source      string    `json:"source,omitempty"`
	Created     string    `json:"created,omitempty"`
}

func selectedCollection(p *CollectionPoint, ids []string) ([]CollectionItem, error) {
	if len(ids) == 0 || len(ids) > MaxCollectionRestore {
		return nil, errors.New("select 1..1000 items")
	}
	lookup := map[string]CollectionItem{}
	for _, it := range p.Items {
		lookup[it.ID] = it
	}
	wanted := map[string]bool{}
	for _, id := range ids {
		if wanted[id] {
			return nil, errors.New("duplicate selected item")
		}
		if _, ok := lookup[id]; !ok {
			return nil, errors.New("selected item is not in this restore point")
		}
		wanted[id] = true
	}
	// Selecting a folder includes its descendants. Detect broken/cyclic trees
	// while following parents; do not loop or silently escape the selected point.
	for _, it := range p.Items {
		parent := it.Parent
		seen := map[string]bool{it.ID: true}
		for parent != "" {
			if seen[parent] {
				return nil, errors.New("cyclic captured folder ancestry")
			}
			seen[parent] = true
			x, ok := lookup[parent]
			if !ok {
				break
			}
			if wanted[parent] {
				wanted[it.ID] = true
				break
			}
			parent = x.Parent
		}
	}
	if len(wanted) > MaxCollectionRestore {
		return nil, errors.New("expanded selection exceeds 1000 items; choose a smaller subtree")
	}
	var out []CollectionItem
	for _, it := range p.Items {
		if wanted[it.ID] {
			out = append(out, it)
		}
	}
	return out, nil
}

// PlanCollectionRestore verifies the selected payloads before any Microsoft
// mutation. Only full snapshot IDs are accepted; review and execution both pin it.
func PlanCollectionRestore(ctx context.Context, dir, key, ref string, ids []string) (*CollectionPoint, int, error) {
	if !fullCollectionID(ref) {
		return nil, 0, errors.New("full snapshot ID required")
	}
	r, e := openNativeRepository(ctx, dir, key)
	if e != nil {
		return nil, 0, e
	}
	defer r.Close()
	lock, e := r.Lock(ctx, false, 0)
	if e != nil {
		return nil, 0, e
	}
	defer lock.Unlock()
	p, e := loadCollection(ctx, r, ref)
	if e != nil {
		return nil, 0, e
	}
	if p.Working {
		return nil, 0, errors.New("in-progress checkpoint is not restorable")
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
func (c *Client) RestoreCollection(ctx context.Context, dir, key, ref string, ids []string, destination, journalPath string, progress func(RestoreProgress)) (result CollectionRestoreResult, err error) {
	result.Destination = destination
	result.Journal = journalPath
	if !fullCollectionID(ref) {
		return result, errors.New("full snapshot ID required")
	}
	r, e := openNativeRepository(ctx, dir, key)
	if e != nil {
		return result, e
	}
	defer r.Close()
	lock, e := r.Lock(ctx, false, 0)
	if e != nil {
		return result, e
	}
	defer lock.Unlock()
	p, e := loadCollection(ctx, r, ref)
	if e != nil {
		return result, e
	}
	return c.restoreCollectionLocked(ctx, r, p, ids, destination, journalPath, progress)
}
func (c *Client) restoreCollectionLocked(ctx context.Context, r *repo.Repository, p *CollectionPoint, ids []string, destination, journalPath string, progress func(RestoreProgress)) (result CollectionRestoreResult, err error) {
	result.Destination = destination
	result.Journal = journalPath
	ref := p.Snapshot
	var e error
	if p.Working {
		return result, errors.New("in-progress checkpoint is not restorable")
	}
	if !strings.EqualFold(p.Tenant, c.Tenant()) {
		return result, errors.New("restore tenant mismatch")
	}
	items, e := selectedCollection(p, ids)
	if e != nil {
		return result, e
	}
	for _, it := range items {
		if !it.IsFolder {
			if e = verifyCollectionItem(ctx, r, it); e != nil {
				return result, e
			}
		}
	}
	native := p.Resource.Mailbox != ""
	if (native || p.Resource.Service == "OneDrive") && !validUPN(destination) {
		return result, errors.New("destination must be an allowed account")
	}
	if p.Resource.Service == "SharePoint" && (!strings.HasPrefix(destination, "drive:") || !safeResourceID(strings.TrimPrefix(destination, "drive:"))) {
		return result, errors.New("SharePoint destination must be drive:ID")
	}
	journal, e := os.OpenFile(journalPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return result, errors.New("restore requires a new private journal")
	}
	defer journal.Close()
	record := func(phase, source, created string) error {
		v := collectionRestoreEvent{At: time.Now().UTC(), Phase: phase, Snapshot: ref, Tenant: p.Tenant, Destination: destination, Source: source, Created: created}
		if phase == "reviewed" {
			v.Selected = ids
		}
		if e := json.NewEncoder(journal).Encode(v); e != nil {
			return errors.New("cannot write restore journal")
		}
		if e := journal.Sync(); e != nil {
			return errors.New("cannot sync restore journal")
		}
		if progress != nil {
			progress(RestoreProgress{Phase: phase, SourceID: source, ImportedID: created})
		}
		return nil
	}
	if e = record("reviewed", "", ""); e != nil {
		return result, e
	}
	defer func() {
		if err != nil {
			_ = record("stopped-inspect-destination", "", "")
		}
	}()
	name := "BackupZit lab " + time.Now().UTC().Format("20060102-150405") + " " + rand.Text()[:12]
	result.Folder = name
	if native {
		mailbox, e := c.PrimaryMailbox(ctx, destination)
		if e != nil {
			return result, e
		}
		path, _ := mailboxPath(mailbox)
		if !slices.Contains([]string{"IPF.Note", "IPF.Appointment", "IPF.Contact"}, p.Resource.FolderType) {
			return result, errors.New("unsupported native restore folder class")
		}
		if e = record("creating-folder", "", ""); e != nil {
			return result, e
		}
		var f Folder
		e = c.graphJSON(ctx, "POST", path+"/folders", map[string]any{"displayName": name, "type": p.Resource.FolderType, "isHidden": false}, &f, false)
		if e != nil {
			return result, e
		}
		if f.ID == "" || f.Name != name || f.Type != p.Resource.FolderType {
			return result, errors.New("new native folder was not confirmed")
		}
		if e = record("folder-created", "", f.ID); e != nil {
			return result, e
		}
		if progress != nil {
			progress(RestoreProgress{Phase: "folder-created", FolderName: name})
		}
		session, e := c.newImport(ctx, mailbox)
		if e != nil {
			return result, e
		}
		for _, it := range items {
			if e = ctx.Err(); e != nil {
				return result, e
			}
			if time.Until(session.Expires) < time.Minute {
				session, e = c.newImport(ctx, mailbox)
				if e != nil {
					return result, e
				}
			}
			data, e := readCollectionData(ctx, r, it.Data, maxResponse)
			if e != nil {
				return result, e
			}
			if e = record("importing", it.ID, ""); e != nil {
				return result, e
			}
			reply, e := c.importCreate(ctx, session, f.ID, data)
			clear(data)
			if e != nil {
				return result, e
			}
			result.Acknowledged++
			if e = record("imported", it.ID, reply.ItemID); e != nil {
				return result, e
			}
			// Confirm destination native identity and version. This is evidence of
			// reachability, NOT byte-for-byte verification of mailbox fidelity.
			var check Item
			e = c.graphJSON(ctx, "GET", path+"/folders/"+url.PathEscape(f.ID)+"/items/"+url.PathEscape(reply.ItemID), nil, &check, true)
			if e != nil {
				return result, e
			}
			if check.ID != reply.ItemID || check.ChangeKey != reply.ChangeKey {
				return result, errors.New("imported native item was not independently reachable")
			}
			if e = record("reachable", it.ID, reply.ItemID); e != nil {
				return result, e
			}
			if p.Resource.Service == "Mail" && len(it.Attachments) > 0 {
				n, e := c.verifyArchivedAttachments(ctx, destination, reply.ItemID, it.Attachments)
				if e != nil {
					return result, e
				}
				result.VerifiedAttachments += n
				if e = record("attachments-verified", it.ID, reply.ItemID); e != nil {
					return result, e
				}
				if progress != nil {
					progress(RestoreProgress{Phase: "attachments-verified", SourceID: it.ID, VerifiedAttachments: n})
				}
			}
		}
	} else {
		drive := strings.TrimPrefix(destination, "drive:")
		if p.Resource.Service == "OneDrive" {
			var d struct {
				ID string `json:"id"`
			}
			if e = c.graphJSON(ctx, "GET", "/users/"+url.PathEscape(destination)+"/drive?$select=id", nil, &d, true); e != nil {
				return result, e
			}
			drive = d.ID
		}
		if !safeResourceID(drive) {
			return result, errors.New("invalid destination drive")
		}
		if e = record("creating-folder", "", ""); e != nil {
			return result, e
		}
		root, e := c.newDriveFolder(ctx, drive, "root", name)
		if e != nil {
			return result, e
		}
		if e = record("folder-created", "", root); e != nil {
			return result, e
		}
		if progress != nil {
			progress(RestoreProgress{Phase: "folder-created", FolderName: name})
		}
		byID := map[string]CollectionItem{}
		for _, it := range p.Items {
			byID[it.ID] = it
		}
		created := map[string]string{}
		visiting := map[string]bool{}
		var parentFolder func(string) (string, error)
		parentFolder = func(id string) (string, error) {
			if target, ok := created[id]; ok {
				return target, nil
			}
			it, ok := byID[id]
			if !ok {
				return root, nil
			}
			if !it.IsFolder {
				return "", errors.New("captured parent is not a folder")
			}
			if visiting[id] {
				return "", errors.New("cyclic drive ancestry")
			}
			visiting[id] = true
			defer delete(visiting, id)
			parent, e := parentFolder(it.Parent)
			if e != nil {
				return "", e
			}
			if e = record("creating-child-folder", id, ""); e != nil {
				return "", e
			}
			target, e := c.newDriveFolder(ctx, drive, parent, it.Name)
			if e != nil {
				return "", e
			}
			if e = record("child-folder-created", id, target); e != nil {
				return "", e
			}
			created[id] = target
			return target, nil
		}
		for _, it := range items {
			if e = ctx.Err(); e != nil {
				return result, e
			}
			if it.IsFolder {
				if _, e = parentFolder(it.ID); e != nil {
					return result, e
				}
				continue
			}
			parent, e := parentFolder(it.Parent)
			if e != nil {
				return result, e
			}
			if e = record("importing", it.ID, ""); e != nil {
				return result, e
			}
			id, etag, e := c.uploadCollectionFile(ctx, r, drive, parent, it)
			if e != nil {
				return result, e
			}
			result.Acknowledged++
			if e = record("imported", it.ID, id); e != nil {
				return result, e
			}
			// Independent re-download from the created item's ID and stable ETag.
			body, e := c.downloadDrive(ctx, drive, id, etag)
			if e != nil {
				return result, e
			}
			h := sha256.New()
			n, e := io.Copy(h, io.LimitReader(body, int64(it.Data.Size)+1))
			body.Close()
			if e != nil {
				return result, errors.New("restored file verification interrupted")
			}
			if uint64(n) != it.Data.Size || hex.EncodeToString(h.Sum(nil)) != it.SHA256 {
				return result, errors.New("restored file digest mismatch")
			}
			if e = c.driveVersion(ctx, drive, id, etag); e != nil {
				return result, e
			}
			result.VerifiedFiles++
			if e = record("verified-file", it.ID, id); e != nil {
				return result, e
			}
		}
	}
	if e = record("complete", "", ""); e != nil {
		return result, e
	}
	return result, nil
}
func driveName(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= 1024 && !strings.ContainsAny(name, "/\\\r\n\x00")
}
func (c *Client) newDriveFolder(ctx context.Context, drive, parent, name string) (string, error) {
	if !driveName(name) {
		return "", errors.New("invalid captured folder name")
	}
	path := "/drives/" + url.PathEscape(drive) + "/items/" + url.PathEscape(parent) + "/children"
	if parent == "root" {
		path = "/drives/" + url.PathEscape(drive) + "/root/children"
	}
	var x struct {
		ID     string          `json:"id"`
		Name   string          `json:"name"`
		Folder json.RawMessage `json:"folder"`
	}
	if e := c.graphJSON(ctx, "POST", path, map[string]any{"name": name, "folder": map[string]any{}, "@microsoft.graph.conflictBehavior": "fail"}, &x, false); e != nil {
		return "", e
	}
	if x.ID == "" || x.Name != name || !present(x.Folder) {
		return "", errors.New("new drive folder not confirmed")
	}
	return x.ID, nil
}

// collectionReader verifies blob authentication through LoadBlob and streams
// one chunk at a time; large drive files are never assembled in memory.
type collectionReader struct {
	ctx     context.Context
	r       *repo.Repository
	node    repo.Node
	index   int
	current *bytes.Reader
}

func (b *collectionReader) Read(out []byte) (int, error) {
	for {
		if b.current != nil && b.current.Len() > 0 {
			return b.current.Read(out)
		}
		if b.index >= len(b.node.Content) {
			return 0, io.EOF
		}
		id := b.node.Content[b.index]
		b.index++
		raw, e := b.r.LoadBlob(b.ctx, repo.DataBlob, id)
		if e != nil {
			return 0, e
		}
		b.current = bytes.NewReader(raw)
	}
}
func (c *Client) uploadCollectionFile(ctx context.Context, r *repo.Repository, drive, parent string, it CollectionItem) (string, string, error) {
	if !driveName(it.Name) {
		return "", "", errors.New("invalid captured filename")
	}
	if it.Data.Size == 0 {
		return c.uploadEmptyCollectionFile(ctx, drive, parent, it.Name)
	}
	path := "/drives/" + url.PathEscape(drive) + "/items/" + url.PathEscape(parent) + ":/" + url.PathEscape(it.Name) + ":/createUploadSession"
	var session struct {
		URL     string    `json:"uploadUrl"`
		Expires time.Time `json:"expirationDateTime"`
	}
	if e := c.graphJSON(ctx, "POST", path, map[string]any{"item": map[string]any{"@microsoft.graph.conflictBehavior": "fail", "name": it.Name}}, &session, false); e != nil {
		return "", "", e
	}
	u, e := url.Parse(session.URL)
	if e != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Port() != "" || !(strings.HasSuffix(strings.ToLower(u.Hostname()), ".sharepoint.com") || strings.HasSuffix(strings.ToLower(u.Hostname()), ".1drv.com")) {
		return "", "", errors.New("refused upload session authority")
	}
	if time.Until(session.Expires) < time.Minute {
		return "", "", errors.New("upload session expires too soon")
	}

	reader := &collectionReader{ctx: ctx, r: r, node: it.Data}
	buffer := make([]byte, 10<<20)
	var offset uint64
	for offset < it.Data.Size {
		if time.Until(session.Expires) < 10*time.Second {
			return "", "", errors.New("upload expired; inspect destination before retrying")
		}
		length := min(uint64(len(buffer)), it.Data.Size-offset)
		if _, e = io.ReadFull(reader, buffer[:length]); e != nil {
			return "", "", e
		}
		request, e := http.NewRequestWithContext(ctx, "PUT", session.URL, bytes.NewReader(buffer[:length]))
		if e != nil {
			return "", "", errors.New("invalid upload request")
		}
		request.Header.Set("Content-Type", "application/octet-stream")
		request.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, offset+length-1, it.Data.Size))
		response, e := c.http.Do(request)
		if e != nil {
			return "", "", errors.New("upload interrupted; inspect destination before retrying")
		}
		raw, e := io.ReadAll(io.LimitReader(response.Body, 1<<20))
		response.Body.Close()
		if e != nil {
			return "", "", errors.New("upload response interrupted")
		}
		offset += length
		if offset < it.Data.Size {
			if response.StatusCode != 202 {
				return "", "", errors.New("upload chunk was not acknowledged")
			}
			continue
		}
		if response.StatusCode != 200 && response.StatusCode != 201 {
			return "", "", errors.New("final upload was not acknowledged")
		}
		var done struct {
			ID   string `json:"id"`
			ETag string `json:"eTag"`
			Size uint64 `json:"size"`
		}
		if json.Unmarshal(raw, &done) != nil || done.ID == "" || done.ETag == "" || done.Size != it.Data.Size {
			return "", "", errors.New("uploaded file identity missing")
		}
		return done.ID, done.ETag, nil
	}
	return "", "", errors.New("incomplete upload")
}

func (c *Client) uploadEmptyCollectionFile(ctx context.Context, drive, parent, name string) (string, string, error) {
	token, e := c.auth.token(ctx, "")
	if e != nil {
		return "", "", e
	}
	endpoint := c.graph + "/drives/" + url.PathEscape(drive) + "/items/" + url.PathEscape(parent) + ":/" + url.PathEscape(name) + ":/content?%40microsoft.graph.conflictBehavior=fail"
	request, e := http.NewRequestWithContext(ctx, "PUT", endpoint, bytes.NewReader(nil))
	if e != nil {
		return "", "", errors.New("invalid empty file request")
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/octet-stream")
	response, e := c.http.Do(request)
	if e != nil {
		return "", "", errors.New("empty file upload interrupted; inspect destination")
	}
	defer response.Body.Close()
	var v struct {
		ID   string `json:"id"`
		ETag string `json:"eTag"`
		Size uint64 `json:"size"`
	}
	if response.StatusCode != 201 {
		return "", "", errors.New("empty file creation not confirmed")
	}
	if json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&v) != nil || v.ID == "" || v.ETag == "" || v.Size != 0 {
		return "", "", errors.New("invalid empty file receipt")
	}
	return v.ID, v.ETag, nil
}
