package m365native

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"slices"
	"strings"

	"github.com/max-zit/backupzit/internal/repo"
)

type CapturedAttachment struct {
	Name      string     `json:"name"`
	MIME      string     `json:"mime"`
	Inline    bool       `json:"inline"`
	ContentID string     `json:"contentId,omitempty"`
	Kind      string     `json:"kind"`
	Data      *repo.Node `json:"data,omitempty"`
	SHA256    string     `json:"sha256,omitempty"`
}

func (c *Client) captureCollectionAttachments(ctx context.Context, r *repo.Repository, res Resource, it Item, prefix string) ([]CapturedAttachment, error) {
	// Bind the ordinary Graph view to the same exact native ID/change key. Never
	// guess an ID mapping, search by subject, or use live data when browsing.
	before, e := c.verificationVersion(ctx, res.Account, it.ID)
	if e != nil {
		return nil, e
	}
	if before.ChangeKey != it.ChangeKey {
		return nil, errors.New("attachment source differs from captured item version")
	}
	path := "/users/" + url.PathEscape(res.Account) + "/messages/" + url.PathEscape(it.ID) + "/attachments"
	initial := path
	seen := map[string]bool{}
	out := []CapturedAttachment{}
	total := 0
	for path != "" {
		if seen[path] || len(seen) >= 100 {
			return nil, errors.New("attachment pagination cycle or bound")
		}
		seen[path] = true
		var page struct {
			Value []struct {
				ID     string  `json:"id"`
				Kind   string  `json:"@odata.type"`
				Name   string  `json:"name"`
				MIME   string  `json:"contentType"`
				Inline bool    `json:"isInline"`
				CID    string  `json:"contentId"`
				Bytes  *string `json:"contentBytes"`
			} `json:"value"`
			Next string `json:"@odata.nextLink"`
		}
		if e = c.graphJSON(ctx, "GET", path, nil, &page, true); e != nil {
			return nil, e
		}
		for _, a := range page.Value {
			if len(out) >= 100 || len(a.Name) > 8192 || len(a.CID) > 8192 {
				return nil, errors.New("attachment metadata exceeds capture bound")
			}
			v := CapturedAttachment{Name: a.Name, MIME: a.MIME, Inline: a.Inline, ContentID: a.CID, Kind: strings.TrimPrefix(a.Kind, "#")}
			if v.Kind == "microsoft.graph.fileAttachment" {
				if a.Bytes == nil {
					return nil, errors.New("file attachment content omitted")
				}
				raw, e := base64.StdEncoding.DecodeString(*a.Bytes)
				if e != nil {
					return nil, errors.New("invalid attachment data")
				}
				total += len(raw)
				if total > maxResponse {
					return nil, errors.New("attachment content exceeds per-message bound")
				}
				name := prefix + ".attachment-" + stringIndex(len(out))
				node, sum, e := saveCollectionData(ctx, r, name, bytes.NewReader(raw), maxResponse)
				clear(raw)
				if e != nil {
					return nil, e
				}
				v.Data = &node
				v.SHA256 = sum
			}
			out = append(out, v)
		}
		path = ""
		if page.Next != "" {
			path, e = c.scopedLink(initial, page.Next)
			if e != nil {
				return nil, e
			}
		}
	}
	after, e := c.verificationVersion(ctx, res.Account, it.ID)
	if e != nil {
		return nil, e
	}
	if before != after {
		return nil, errors.New("message changed while capturing attachments")
	}
	return out, nil
}
func stringIndex(i int) string { // decimal indices are names, never source paths
	if i == 0 {
		return "0"
	}
	var b [20]byte
	n := len(b)
	for i > 0 {
		n--
		b[n] = byte('0' + i%10)
		i /= 10
	}
	return string(b[n:])
}

// DownloadCollection streams only an explicitly selected archived drive file or
// archived file attachment. It makes no Microsoft calls and verifies its digest
// before writing any bytes to the caller.
func DownloadCollection(ctx context.Context, dir, key, ref, id string, attachment int, out io.Writer) (string, error) {
	if !fullCollectionID(ref) {
		return "", errors.New("full snapshot ID required")
	}
	r, e := openNativeRepository(ctx, dir, key)
	if e != nil {
		return "", e
	}
	defer r.Close()
	lock, e := r.Lock(ctx, false, 0)
	if e != nil {
		return "", e
	}
	defer lock.Unlock()
	p, e := loadCollection(ctx, r, ref)
	if e != nil {
		return "", e
	}
	if p.Working {
		return "", errors.New("in-progress checkpoint")
	}
	for _, it := range p.Items {
		if it.ID != id {
			continue
		}
		name := it.Name
		if attachment >= 0 {
			if attachment >= len(it.Attachments) || it.Attachments[attachment].Data == nil {
				return "", errors.New("attachment is not downloadable from this capture")
			}
			a := it.Attachments[attachment]
			it.Data = *a.Data
			it.SHA256 = a.SHA256
			name = a.Name
		} else if p.Resource.Mailbox != "" || it.IsFolder {
			return "", errors.New("select a captured file attachment or drive file")
		}
		if e = verifyCollectionData(ctx, r, it); e != nil {
			return "", e
		}
		_, e = io.Copy(out, &collectionReader{ctx: ctx, r: r, node: it.Data})
		return name, e
	}
	return "", errors.New("item not found at this point")
}

// Verify the archived attachment versions against the created message. This
// does not depend on the source message continuing to exist after the backup.
func (c *Client) verifyArchivedAttachments(ctx context.Context, destination, id string, expected []CapturedAttachment) (int, error) {
	before, e := c.verificationVersion(ctx, destination, id)
	if e != nil {
		return 0, e
	}
	var budget uint64
	got, e := c.attachmentFingerprints(ctx, destination, id, &budget)
	if e != nil {
		return 0, e
	}
	want := []fileFingerprint{}
	for _, a := range expected {
		if a.Data == nil {
			return 0, errors.New("non-file attachment cannot be independently hash verified")
		}
		want = append(want, fileFingerprint{Name: a.Name, MIME: strings.ToLower(a.MIME), Inline: a.Inline, CID: a.ContentID, Bytes: int(a.Data.Size), SHA256: a.SHA256})
	}
	after, e := c.verificationVersion(ctx, destination, id)
	if e != nil {
		return 0, e
	}
	if before != after {
		return 0, errors.New("restored message changed during attachment verification")
	}
	slices.SortFunc(want, func(a, b fileFingerprint) int {
		x, _ := json.Marshal(a)
		y, _ := json.Marshal(b)
		return strings.Compare(string(x), string(y))
	})
	a, _ := json.Marshal(want)
	b, _ := json.Marshal(got)
	if !bytes.Equal(a, b) {
		return 0, errors.New("restored attachments differ from the captured versions")
	}
	return len(want), nil
}
