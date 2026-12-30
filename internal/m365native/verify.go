package m365native

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/max-zit/backupzit/internal/repo"
)

// AttachmentVerification deliberately verifies file attachments only. It does
// not claim full-message fidelity or change the portal's verification counter.
type AttachmentVerification struct {
	Snapshot     string `json:"snapshot"`
	Messages     int    `json:"messagesCompared"`
	Files        int    `json:"fileAttachmentsCompared"`
	RegularFiles int    `json:"regularFilesCompared"`
	InlineFiles  int    `json:"inlineFilesCompared"`
	Bytes        uint64 `json:"attachmentBytesCompared"`
	Match        bool   `json:"attachmentHashesMatch"`
	Algorithm    string `json:"hashAlgorithm"`
	ReadOnly     bool   `json:"readOnly"`
}
type verificationJournal struct {
	Tenant      string
	Destination string
	Mailbox     string
	Folder      string
	Imported    map[string]ImportResult
}

func readVerificationJournal(path, snapshot string) (verificationJournal, error) {
	var out verificationJournal
	st, e := os.Lstat(path)
	if e != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 {
		return out, errors.New("verification requires a private regular restore journal")
	}
	raw, e := readPrivateFile(path, 1<<20)
	if e != nil {
		return out, e
	}
	out.Imported = map[string]ImportResult{}
	selected := map[string]bool{}
	importedIDs := map[string]bool{}
	phase := ""
	pending := ""
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var ev journalEvent
		d := json.NewDecoder(strings.NewReader(line))
		d.DisallowUnknownFields()
		if d.Decode(&ev) != nil || d.Decode(new(any)) != io.EOF || ev.Snapshot != snapshot || phase == "complete" {
			return out, errors.New("journal is malformed or does not bind this snapshot")
		}
		switch ev.Phase {
		case "creating-folder":
			if phase != "" || !validUPN(ev.Destination) || ev.Mailbox == "" || len(ev.SelectedSourceIDs) == 0 || len(ev.SelectedSourceIDs) > MaxSample {
				return out, errors.New("journal has no valid restore selection")
			}
			out.Destination, out.Mailbox, out.Tenant = ev.Destination, ev.Mailbox, ev.Tenant
			for _, id := range ev.SelectedSourceIDs {
				if id == "" || selected[id] {
					return out, errors.New("duplicate journal selection")
				}
				selected[id] = true
			}
		case "folder-created":
			if phase != "creating-folder" || ev.Folder == nil || ev.Folder.ID == "" {
				return out, errors.New("journal has no confirmed new folder")
			}
			out.Folder = ev.Folder.ID
		case "importing":
			if (phase != "folder-created" && phase != "imported") || !selected[ev.SourceID] || out.Imported[ev.SourceID].ItemID != "" {
				return out, errors.New("invalid journal import sequence")
			}
			pending = ev.SourceID
		case "imported":
			if phase != "importing" || ev.SourceID != pending || ev.Imported == nil || ev.Imported.ItemID == "" || ev.Imported.ChangeKey == "" || importedIDs[ev.Imported.ItemID] {
				return out, errors.New("journal contains an unbound or duplicate acknowledgement")
			}
			out.Imported[ev.SourceID] = *ev.Imported
			importedIDs[ev.Imported.ItemID] = true
		case "complete":
			if phase != "imported" || len(out.Imported) != len(selected) {
				return out, errors.New("restore journal is incomplete")
			}
		default:
			return out, errors.New("uncertain or unsupported restore journal; inspect it before verification")
		}
		phase = ev.Phase
	}
	if phase != "complete" {
		return out, errors.New("restore journal is not complete")
	}
	return out, nil
}

type verificationVersion struct {
	ID        string `json:"id"`
	ChangeKey string `json:"changeKey"`
	Parent    string `json:"parentFolderId"`
}

func (c *Client) verificationVersion(ctx context.Context, user, id string) (verificationVersion, error) {
	var v verificationVersion
	path := "/users/" + url.PathEscape(user) + "/messages/" + url.PathEscape(id) + "?$select=id,changeKey,parentFolderId"
	if e := c.graphJSON(ctx, "GET", path, nil, &v, true); e != nil {
		return v, e
	}
	if v.ID != id || v.ChangeKey == "" {
		return v, errors.New("verification message identity is missing or different")
	}
	return v, nil
}

type fileFingerprint struct {
	Name   string
	MIME   string
	Inline bool
	CID    string
	Bytes  int
	SHA256 string
}

// Graph's fileAttachment contentBytes are decoded and hashed in memory. IDs and
// provider-reported object sizes can change on import; file bytes must not.
// Non-file attachments and pagination fail closed instead of being omitted.
func (c *Client) attachmentFingerprints(ctx context.Context, user, id string, budget *uint64) ([]fileFingerprint, error) {
	var page struct {
		Next  string `json:"@odata.nextLink"`
		Value []struct {
			Type   string  `json:"@odata.type"`
			ID     string  `json:"id"`
			Name   string  `json:"name"`
			MIME   string  `json:"contentType"`
			Inline *bool   `json:"isInline"`
			CID    string  `json:"contentId"`
			Data   *string `json:"contentBytes"`
		} `json:"value"`
	}
	path := "/users/" + url.PathEscape(user) + "/messages/" + url.PathEscape(id) + "/attachments"
	if e := c.graphJSON(ctx, "GET", path, nil, &page, true); e != nil {
		return nil, e
	}
	if page.Next != "" || len(page.Value) > 100 {
		return nil, errors.New("attachment verification exceeds the lab's single-page/100-file limit")
	}
	files := make([]fileFingerprint, 0, len(page.Value))
	seen := map[string]bool{}
	for _, a := range page.Value {
		if strings.TrimPrefix(a.Type, "#") != "microsoft.graph.fileAttachment" {
			return nil, errors.New("item/reference attachments require a different verification adapter")
		}
		if a.ID == "" || seen[a.ID] || a.Inline == nil || a.Data == nil || len(a.Name) > 8192 || len(a.MIME) > 1024 || len(a.CID) > 8192 {
			return nil, errors.New("incomplete attachment metadata or payload; verification stopped")
		}
		seen[a.ID] = true
		data, e := base64.StdEncoding.DecodeString(*a.Data)
		if e != nil {
			return nil, errors.New("invalid attachment data encoding")
		}
		*budget += uint64(len(data))
		if *budget > maxResponse {
			clear(data)
			return nil, errors.New("attachment verification exceeds the 128 MiB combined read limit")
		}
		sum := sha256.Sum256(data)
		files = append(files, fileFingerprint{Name: a.Name, MIME: strings.ToLower(a.MIME), Inline: *a.Inline, CID: a.CID, Bytes: len(data), SHA256: hex.EncodeToString(sum[:])})
		clear(data)
	}
	// Sort a canonical metadata+hash representation: duplicate filenames are
	// allowed and matched as a multiset; mailbox-assigned attachment IDs are not.
	slices.SortFunc(files, func(a, b fileFingerprint) int {
		aa, _ := json.Marshal(a)
		bb, _ := json.Marshal(b)
		return strings.Compare(string(aa), string(bb))
	})
	return files, nil
}

// VerifyRepositoryAttachments is read-only in Microsoft 365. The completed
// journal pins target item IDs and the exact snapshot; live source messages must
// still have their captured changeKeys. Both messages must remain stable during
// attachment reads, so a changed source can never stand in for the backup.
func (c *Client) VerifyRepositoryAttachments(ctx context.Context, dir, keyFile, ref, journalPath string) (AttachmentVerification, error) {
	out := AttachmentVerification{Snapshot: ref, Algorithm: "SHA-256", ReadOnly: true}
	id, e := repo.ParseID(ref)
	if e != nil || id.String() != ref {
		return out, errors.New("attachment verification requires a full snapshot ID")
	}
	sample, e := LoadRepositorySample(ctx, dir, keyFile, ref)
	if e != nil {
		return out, e
	}
	b := sample.Manifest
	if !strings.EqualFold(b.Tenant, c.Tenant()) || !validUPN(b.SourceUser) {
		return out, errors.New("verification needs a readable capture from the authenticated tenant")
	}
	journal, e := readVerificationJournal(journalPath, ref)
	if e != nil {
		return out, e
	}
	if !strings.EqualFold(journal.Tenant, b.Tenant) {
		return out, errors.New("journal tenant differs from the capture")
	}
	sourceMailbox, e := c.PrimaryMailbox(ctx, b.SourceUser)
	if e != nil {
		return out, e
	}
	targetMailbox, e := c.PrimaryMailbox(ctx, journal.Destination)
	if e != nil {
		return out, e
	}
	if sourceMailbox != b.SourceMailbox || targetMailbox != journal.Mailbox {
		return out, errors.New("verification mailbox identities differ from the capture/journal")
	}
	// Confirm membership through the native folder API, not by assuming its
	// folder ID is interchangeable with Outlook's parentFolderId.
	targetItems, e := c.Items(ctx, targetMailbox, journal.Folder, MaxSample)
	if e != nil {
		return out, e
	}
	for _, imported := range journal.Imported {
		if !slices.ContainsFunc(targetItems, func(it Item) bool { return it.ID == imported.ItemID }) {
			return out, errors.New("acknowledged message is absent from the confirmed native restore folder")
		}
	}
	var budget uint64
	for _, it := range b.Items {
		imported, ok := journal.Imported[it.ID]
		if !ok {
			continue
		}
		source, e := c.verificationVersion(ctx, b.SourceUser, it.ID)
		if e != nil {
			return out, e
		}
		if source.ChangeKey != it.ChangeKey {
			return out, errors.New("source changed since capture; attachment comparison cannot verify this backup version")
		}
		target, e := c.verificationVersion(ctx, journal.Destination, imported.ItemID)
		if e != nil {
			return out, e
		}
		original, e := c.attachmentFingerprints(ctx, b.SourceUser, it.ID, &budget)
		if e != nil {
			return out, e
		}
		restored, e := c.attachmentFingerprints(ctx, journal.Destination, imported.ItemID, &budget)
		if e != nil {
			return out, e
		}
		sourceAfter, e := c.verificationVersion(ctx, b.SourceUser, it.ID)
		if e != nil {
			return out, e
		}
		targetAfter, e := c.verificationVersion(ctx, journal.Destination, imported.ItemID)
		if e != nil {
			return out, e
		}
		if sourceAfter != source || targetAfter != target {
			return out, errors.New("a message changed during attachment verification")
		}
		if !slices.Equal(original, restored) {
			return out, errors.New("restored file attachment names, metadata or SHA-256 hashes differ")
		}
		out.Messages++
		for _, f := range original {
			out.Files++
			out.Bytes += uint64(f.Bytes)
			if f.Inline {
				out.InlineFiles++
			} else {
				out.RegularFiles++
			}
		}
	}
	if out.Messages != len(journal.Imported) {
		return out, errors.New("journal selects items outside this snapshot")
	}
	if out.Files == 0 {
		return out, errors.New("no file attachments were present; attachment recovery was not tested")
	}
	out.Match = true
	return out, nil
}
