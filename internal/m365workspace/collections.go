package m365workspace

import (
	"context"
	"fmt"
	"github.com/max-zit/backupzit/internal/m365native"
	"mime"
	"net/http"
	"strconv"
	"strings"
)

func (w *Workspace) loadCollection(ctx context.Context, id string) (*m365native.RepositorySample, error) {
	p, e := m365native.LoadCollectionPoint(ctx, w.opts.Repository, w.opts.KeyFile, id)
	if e != nil {
		return nil, e
	}
	b := &m365native.Bundle{Version: 3, Service: p.Resource.Service, Tenant: p.Tenant, SourceUser: p.Resource.Account, SourceMailbox: p.Resource.Account, SourceFolder: p.Resource.ID, FolderName: p.Resource.Name, Captured: p.Captured}
	for i, it := range p.Items {
		// Folder restore is a separate operation; the current basket deliberately
		// selects leaf items so every displayed outcome has an import acknowledgement.
		if it.IsFolder {
			continue
		}
		preview := it.Preview
		if preview == nil {
			preview = &m365native.MailPreview{Subject: it.Name}
		}
		b.Items = append(b.Items, m365native.StoredItem{ID: it.ID, ChangeKey: it.Version, Type: it.Type, File: fmt.Sprint(i), Bytes: int(it.Data.Size), SHA256: it.SHA256, Preview: preview})
	}
	return &m365native.RepositorySample{Snapshot: p.Snapshot, Manifest: b}, nil
}
func (w *Workspace) collectionCatalog(out http.ResponseWriter, r *http.Request) {
	if w.opts.Data != nil {
		var page CatalogPage
		var e error
		if w.opts.Data.CatalogPage != nil {
			page, e = w.opts.Data.CatalogPage(r.Context())
		} else {
			page.Points, e = w.opts.Data.Catalog(r.Context())
		}
		if e != nil {
			http.Error(out, "Managed restore catalog unavailable", 422)
			return
		}
		send(out, map[string]any{"points": page.Points, "next": page.Next, "csrf": w.csrf, "restoreEnabled": w.opts.Restore != nil, "destinations": append([]string{}, w.opts.Destinations...), "collections": true, "console": true, "scope": "Console-authorized managed restore points; per-resource capture times remain visible."})
		return
	}
	points, e := m365native.CollectionCatalog(r.Context(), w.opts.Repository, w.opts.KeyFile)
	if e != nil {
		http.Error(out, "Resource catalog unavailable or damaged", 422)
		return
	}
	if len(points) > 5000 {
		http.Error(out, "Resource catalog exceeds current 5000-point browsing bound; use a narrower repository", 422)
		return
	}
	list := []catalogPoint{}
	for _, p := range points {
		count := p.ItemCount
		list = append(list, catalogPoint{ID: p.Snapshot, Service: p.Resource.Service, Captured: p.Captured, Tenant: p.Tenant, Mailbox: p.Resource.Account, Account: p.Resource.Account, Folder: p.Resource.Name, FolderID: p.Resource.ID, Items: count, Readable: true, Available: true})
	}
	send(out, map[string]any{"points": list, "csrf": w.csrf, "restoreEnabled": w.opts.Restore != nil, "destinations": append([]string{}, w.opts.Destinations...), "collections": true, "scope": "Committed per-resource snapshots; accounts and services progress independently. No live queries while browsing."})
}
func (w *Workspace) collectionItem(out http.ResponseWriter, r *http.Request) {
	if !w.opts.Collections || !fullID(r.URL.Query().Get("snapshot")) {
		http.NotFound(out, r)
		return
	}
	ref, id := r.URL.Query().Get("snapshot"), r.URL.Query().Get("item")
	sample, e := w.load(r.Context(), ref)
	if e != nil {
		http.Error(out, "Restore point unavailable", 422)
		return
	}
	index := -1
	for i, it := range sample.Manifest.Items {
		if it.ID == id {
			index = i
			break
		}
	}
	if index < 0 {
		http.NotFound(out, r)
		return
	}
	if w.opts.Data != nil {
		v, err := w.opts.Data.Preview(r.Context(), ref, id)
		if err != nil {
			http.Error(out, "Captured preview unavailable", 422)
			return
		}
		html := ""
		if v.Preview != nil && v.Preview.HTMLAvailable {
			html = w.previewURL(ref, index)
			v.Preview.HTML = ""
		}
		send(out, map[string]any{"preview": v.Preview, "htmlURL": html, "attachments": v.Attachments, "downloadable": v.Downloadable})
		return
	}
	preview, e := m365native.LoadCollectionPreview(r.Context(), w.opts.Repository, w.opts.KeyFile, ref, id)
	if e != nil {
		http.Error(out, "Preview integrity failure", 422)
		return
	}
	html := ""
	if preview != nil && preview.HTMLAvailable {
		html = w.previewURL(ref, index)
		preview.HTML = ""
	}
	p, e := m365native.LoadCollectionPoint(r.Context(), w.opts.Repository, w.opts.KeyFile, ref)
	if e != nil {
		http.Error(out, "Point unavailable", 422)
		return
	}
	var attachments []m365native.CapturedAttachment
	for _, it := range p.Items {
		if it.ID == id {
			attachments = it.Attachments
			break
		}
	}
	for i := range attachments {
		if attachments[i].Data != nil {
			copy := *attachments[i].Data
			copy.Content = nil
			attachments[i].Data = &copy
		}
	}
	send(out, map[string]any{"preview": preview, "htmlURL": html, "attachments": attachments, "downloadable": p.Resource.Mailbox == ""})
}

func (w *Workspace) collectionDownload(out http.ResponseWriter, r *http.Request) {
	if !w.opts.Collections {
		http.NotFound(out, r)
		return
	}
	q := r.URL.Query()
	ref, id := q.Get("snapshot"), q.Get("item")
	index := -1
	if q.Has("attachment") {
		var e error
		index, e = strconv.Atoi(q.Get("attachment"))
		if e != nil || index < 0 {
			http.Error(out, "Invalid attachment", 400)
			return
		}
	}
	if !fullID(ref) {
		http.Error(out, "Select a full restore point", 400)
		return
	}
	if w.opts.Data != nil {
		w.providerDownload(out, r, ref, id, index)
		return
	}
	p, e := m365native.LoadCollectionPoint(r.Context(), w.opts.Repository, w.opts.KeyFile, ref)
	if e != nil {
		http.Error(out, "Restore point unavailable", 422)
		return
	}
	name := ""
	found := false
	for _, it := range p.Items {
		if it.ID != id {
			continue
		}
		if index >= 0 {
			if index < len(it.Attachments) && it.Attachments[index].Data != nil {
				name = it.Attachments[index].Name
				found = true
			}
		} else if p.Resource.Mailbox == "" && !it.IsFolder {
			name = it.Name
			found = true
		}
		break
	}
	if !found {
		http.Error(out, "Captured file unavailable", 422)
		return
	}

	if strings.ContainsAny(name, "\r\n\x00") {
		http.Error(out, "Invalid filename", 422)
		return
	}
	out.Header().Set("Content-Type", "application/octet-stream")
	out.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	_, e = m365native.DownloadCollection(r.Context(), w.opts.Repository, w.opts.KeyFile, ref, id, index, out)
	if e != nil {
		panic(http.ErrAbortHandler)
	}
}
