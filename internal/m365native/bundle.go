package m365native

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// A lab bundle is deliberately separate from a BackupZit repository. Opaque
// export bytes are not converted to/from EML or interpreted as messages.
type Bundle struct {
	Retained      bool         `json:"retained,omitempty"`
	Service       string       `json:"service,omitempty"`
	Version       int          `json:"version"`
	Tenant        string       `json:"tenant"`
	Application   string       `json:"application"`
	SourceMailbox string       `json:"sourceMailbox"`
	SourceFolder  string       `json:"sourceFolder"`
	Captured      time.Time    `json:"capturedAt"`
	Items         []StoredItem `json:"items"`
	SourceUser    string       `json:"sourceUser,omitempty"`
	FolderName    string       `json:"folderName,omitempty"`
}
type StoredItem struct {
	ID        string       `json:"id"`
	ChangeKey string       `json:"changeKey"`
	Type      string       `json:"type"`
	File      string       `json:"file"`
	Bytes     int          `json:"bytes"`
	SHA256    string       `json:"sha256"`
	Preview   *MailPreview `json:"preview,omitempty"`
}

// CaptureSample exports at most 20 explicitly chosen folder items. A manifest
// appears only after every requested export succeeds and its bytes are saved.
func (c *Client) CaptureSample(ctx context.Context, mailbox, folder, dir string, limit int) (*Bundle, error) {
	return c.captureSample(ctx, mailbox, folder, dir, limit, "", "")
}

func (c *Client) captureSample(ctx context.Context, mailbox, folder, dir string, limit int, user, folderName string) (*Bundle, error) {
	items, e := c.Items(ctx, mailbox, folder, limit)
	if e != nil {
		return nil, e
	}
	if len(items) == 0 {
		return nil, errors.New("the selected test folder is empty")
	}
	previews := map[string]*MailPreview{}
	if user != "" {
		for _, item := range items {
			preview, e := c.mailPreview(ctx, mailbox, folder, user, item)
			if e != nil {
				return nil, e
			}
			previews[item.ID] = preview
		}
	}
	exported, e := c.Export(ctx, mailbox, items)
	if e != nil {
		return nil, e
	}
	types := map[string]string{}
	for _, it := range items {
		types[it.ID] = it.Type
	}
	if e = os.Mkdir(dir, 0700); e != nil {
		return nil, errors.New("capture directory must not already exist, and its parent must exist")
	}
	b := &Bundle{Version: 1, Tenant: c.auth.tenant, Application: c.auth.app, SourceMailbox: mailbox, SourceFolder: folder, Captured: time.Now().UTC(), SourceUser: user, FolderName: folderName}
	if user != "" {
		b.Version = 3
	}
	for i, it := range exported {
		raw, e := base64.StdEncoding.DecodeString(it.Data)
		if e != nil {
			return nil, errors.New("invalid export encoding")
		}
		sum := sha256.Sum256(raw)
		name := fmt.Sprintf("%02d.fts", i+1)
		if e = os.WriteFile(filepath.Join(dir, name), raw, 0600); e != nil {
			return nil, errors.New("cannot save exported bytes; incomplete capture has no manifest")
		}
		b.Items = append(b.Items, StoredItem{ID: it.ItemID, ChangeKey: it.ChangeKey, Type: types[it.ItemID], File: name, Bytes: len(raw), SHA256: hex.EncodeToString(sum[:]), Preview: previews[it.ItemID]})
	}
	data, _ := json.MarshalIndent(b, "", "  ")
	if len(data) > maxManifest {
		return nil, errors.New("readable capture manifest exceeds the lab limit; no complete capture was committed")
	}
	if e = os.WriteFile(filepath.Join(dir, "manifest.json"), data, 0600); e != nil {
		return nil, errors.New("cannot commit capture manifest")
	}
	return b, nil
}

func readPrivateFile(path string, limit int64) ([]byte, error) {
	st, e := os.Lstat(path)
	if e != nil || !st.Mode().IsRegular() {
		return nil, errors.New("bundle file missing or not a regular file")
	}
	if st.Size() > limit {
		return nil, errors.New("bundle exceeds lab size limit")
	}
	f, e := os.Open(path)
	if e != nil {
		return nil, errors.New("cannot open bundle file")
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil || int64(len(b)) > limit {
		return nil, errors.New("cannot read bundle within lab size limit")
	}
	return b, nil
}

// LoadBundle validates the entire sample before any restore write is possible.
func LoadBundle(dir string) (*Bundle, [][]byte, error) {
	return loadBundle(func(name string, limit int64) ([]byte, error) {
		return readPrivateFile(filepath.Join(dir, name), limit)
	})
}

// loadBundle applies the same validation to a local capture and repository data.
func loadBundle(load func(string, int64) ([]byte, error)) (*Bundle, [][]byte, error) {
	raw, e := load("manifest.json", maxManifest)
	if e != nil {
		return nil, nil, e
	}
	var b Bundle
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.DisallowUnknownFields()
	if d.Decode(&b) != nil || (b.Version != 1 && b.Version != 2 && b.Version != 3) || !guidRE.MatchString(b.Tenant) || !guidRE.MatchString(b.Application) || b.SourceMailbox == "" || b.SourceFolder == "" || b.Captured.IsZero() || len(b.Items) < 1 || len(b.Items) > MaxSample {
		return nil, nil, errors.New("invalid or unsupported native-mail sample manifest")
	}
	if d.Decode(new(any)) != io.EOF {
		return nil, nil, errors.New("trailing data in sample manifest")
	}
	if b.Version >= 2 && (!validUPN(b.SourceUser) || len(b.FolderName) > 8192) {
		return nil, nil, errors.New("invalid readable capture source")
	}
	var payloads [][]byte
	total := 0
	seen := map[string]bool{}
	for i, it := range b.Items {
		if it.File != fmt.Sprintf("%02d.fts", i+1) || it.ID == "" || it.ChangeKey == "" || seen[it.ID] || !strings.HasPrefix(it.Type, "IPM.Note") || it.Bytes <= 0 || it.Bytes > maxResponse {
			return nil, nil, errors.New("invalid sample item metadata or path")
		}
		if (b.Version == 1 && it.Preview != nil) || (b.Version >= 2 && !validPreview(it.Preview)) {
			return nil, nil, errors.New("invalid readable capture metadata")
		}
		if b.Version == 2 && it.Preview != nil && (it.Preview.HTMLAvailable || it.Preview.HTML != "" || it.Preview.HTMLTruncated) {
			return nil, nil, errors.New("HTML previews require a version-3 capture")
		}
		seen[it.ID] = true
		total += it.Bytes
		if total > maxResponse {
			return nil, nil, errors.New("sample exceeds total lab size limit")
		}
		data, e := load(it.File, int64(it.Bytes))
		if e != nil {
			return nil, nil, e
		}
		sum := sha256.Sum256(data)
		if len(data) != it.Bytes || hex.EncodeToString(sum[:]) != it.SHA256 {
			return nil, nil, errors.New("sample integrity check failed; nothing was restored")
		}
		payloads = append(payloads, data)
	}
	return &b, payloads, nil
}

type RestoreResult struct {
	Destination string `json:"destination"`
	Folder      Folder `json:"folder"`
	Restored    int    `json:"restored"`
	Journal     string `json:"journal"`
}
type journalEvent struct {
	At                time.Time     `json:"at"`
	Phase             string        `json:"phase"`
	Tenant            string        `json:"tenant,omitempty"`
	Destination       string        `json:"destination,omitempty"`
	Mailbox           string        `json:"mailbox,omitempty"`
	Folder            *Folder       `json:"folder,omitempty"`
	SourceID          string        `json:"sourceId,omitempty"`
	Imported          *ImportResult `json:"imported,omitempty"`
	Snapshot          string        `json:"snapshot,omitempty"`
	SelectedSourceIDs []string      `json:"selectedSourceIds,omitempty"`
}

// RestoreSample writes only to a newly-created mail folder. Every non-idempotent
// operation is journaled before it starts and is never automatically replayed.
// A failed/uncertain run keeps the folder for inspection; there is no cleanup
// API that could delete tenant data.
func (c *Client) RestoreSample(ctx context.Context, dir, destination, journalPath string) (result RestoreResult, err error) {
	b, payloads, e := LoadBundle(dir)
	if e != nil {
		return RestoreResult{Destination: destination, Journal: journalPath}, e
	}
	return c.restoreBundle(ctx, b, payloads, destination, journalPath)
}

// restoreBundle receives an already validated capture, in memory. Repository
// restores use it without writing decrypted mail to a temporary directory.
func (c *Client) restoreBundle(ctx context.Context, b *Bundle, payloads [][]byte, destination, journalPath string) (result RestoreResult, err error) {
	return c.restoreBundleProgress(ctx, b, payloads, destination, journalPath, "", nil)
}

func (c *Client) restoreBundleProgress(ctx context.Context, b *Bundle, payloads [][]byte, destination, journalPath, snapshot string, progress func(RestoreProgress)) (result RestoreResult, err error) {
	result.Destination, result.Journal = destination, journalPath
	var e error
	if !strings.EqualFold(b.Tenant, c.auth.tenant) {
		return result, errors.New("bundle tenant differs from the authenticated tenant")
	}
	mailbox, e := c.PrimaryMailbox(ctx, destination)
	if e != nil {
		return result, e
	}
	var random [8]byte
	if _, e = rand.Read(random[:]); e != nil {
		return result, errors.New("cannot name the restore folder")
	}
	name := "BackupZit lab " + time.Now().UTC().Format("20060102-150405") + " " + hex.EncodeToString(random[:])
	journal, e := os.OpenFile(journalPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return result, errors.New("journal must be a new writable file")
	}
	defer journal.Close()
	record := func(ev journalEvent) error {
		ev.At = time.Now().UTC()
		ev.Snapshot = snapshot
		if e := json.NewEncoder(journal).Encode(ev); e != nil {
			return errors.New("cannot write restore journal")
		}
		if e := journal.Sync(); e != nil {
			return errors.New("cannot sync restore journal")
		}
		if progress != nil {
			p := RestoreProgress{Phase: ev.Phase, SourceID: ev.SourceID}
			if ev.Imported != nil {
				p.ImportedID = ev.Imported.ItemID
			}
			if ev.Folder != nil {
				p.FolderName = ev.Folder.Name
			}
			progress(p)
		}
		return nil
	}
	defer func() {
		if err != nil {
			_ = record(journalEvent{Phase: "stopped-inspect-destination"})
		}
	}()
	selectedSourceIDs := make([]string, len(b.Items))
	for i, it := range b.Items {
		selectedSourceIDs[i] = it.ID
	}
	if e = record(journalEvent{Phase: "creating-folder", Tenant: b.Tenant, Destination: destination, Mailbox: mailbox, Folder: &Folder{Name: name}, SelectedSourceIDs: selectedSourceIDs}); e != nil {
		return result, e
	}
	result.Folder, e = c.CreateMailFolder(ctx, mailbox, name)
	if e != nil {
		return result, e
	}
	if e = record(journalEvent{Phase: "folder-created", Folder: &result.Folder}); e != nil {
		return result, e
	}
	session, e := c.newImport(ctx, mailbox)
	if e != nil {
		return result, e
	}
	for i, data := range payloads {
		if time.Until(session.Expires) < time.Minute {
			session, e = c.newImport(ctx, mailbox)
			if e != nil {
				return result, e
			}
		}
		if e = record(journalEvent{Phase: "importing", SourceID: b.Items[i].ID}); e != nil {
			return result, e
		}
		imported, e := c.importCreate(ctx, session, result.Folder.ID, data)
		if e != nil {
			return result, e
		}
		result.Restored++
		if e = record(journalEvent{Phase: "imported", SourceID: b.Items[i].ID, Imported: &imported}); e != nil {
			return result, e
		}
	}
	if e = record(journalEvent{Phase: "complete"}); e != nil {
		return result, e
	}
	return result, nil
}
