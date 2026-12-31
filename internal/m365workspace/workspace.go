// Package m365workspace is an isolated native-mail recovery workspace prototype.
// It reads dedicated encrypted lab repositories, never the console database.
// Production console RBAC, enrollment and scheduled jobs are separate gates.
package m365workspace

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/max-zit/backupzit/internal/m365native"
)

//go:embed index.html workspace.js workspace.css calendar.js
var assets embed.FS

type RestoreFunc func(context.Context, string, []string, string, string, func(m365native.RestoreProgress)) (m365native.RestoreResult, error)
type Options struct {
	Data    *DataSource
	Actor   ConsoleActor
	Prefix  string
	Confirm func(*http.Request, string, string) error
	Cancel  func(context.Context, string) error

	Repository, KeyFile string
	Collections         bool // opt-in resource engine; legacy sample mode remains unchanged
	// Origin must be the exact loopback listener origin, e.g. http://127.0.0.1:8787.
	Origin, LoginToken string
	Tenant             string
	Destinations       []string
	JournalDirectory   string
	Restore            RestoreFunc // nil makes tenant writes unavailable
}
type Workspace struct {
	fileCache     previewCache
	opts          Options
	session, csrf string
	expires       time.Time
	ctx           context.Context
	cancel        context.CancelFunc
	mu            sync.Mutex
	plans         map[string]*restorePlan
	runs          map[string]*restoreRun
	active        bool
	closed        bool
	wg            sync.WaitGroup
}
type restorePlan struct {
	ID          string    `json:"id"`
	Snapshot    string    `json:"snapshot"`
	Tenant      string    `json:"tenant"`
	Destination string    `json:"destination"`
	Items       []string  `json:"items"`
	Count       int       `json:"count"`
	Expires     time.Time `json:"expires"`
	Mode        string    `json:"mode"`
	Actor       string    `json:"-"`
	Used        bool      `json:"-"`
}
type itemOutcome struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	ImportedID string `json:"importedId,omitempty"`
}
type restoreRun struct {
	ConsoleRun          int64         `json:"consoleRun,omitempty"`
	ID                  string        `json:"id"`
	Snapshot            string        `json:"snapshot"`
	Destination         string        `json:"destination"`
	Status              string        `json:"status"`
	Selected            int           `json:"selected"`
	Acknowledged        int           `json:"acknowledged"`
	VerifiedAttachments int           `json:"verifiedAttachments"`
	Verified            int           `json:"verified"` // file hashes only; native mailbox fidelity remains separate
	FolderName          string        `json:"folderName,omitempty"`
	Journal             string        `json:"journal"`
	Error               string        `json:"error,omitempty"`
	Items               []itemOutcome `json:"items"`
	cancel              context.CancelFunc
}

func secret() (string, error) {
	var b [32]byte
	if _, e := rand.Read(b[:]); e != nil {
		return "", e
	}
	return hex.EncodeToString(b[:]), nil
}
func equal(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }
func fullID(s string) bool {
	b, e := hex.DecodeString(s)
	return e == nil && len(b) == 32 && hex.EncodeToString(b) == s
}

func New(opts Options) (*Workspace, error) {
	u, e := url.Parse(opts.Origin)
	if e != nil || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || (opts.Actor == nil && (u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "")) || (opts.Actor != nil && (opts.Data == nil || opts.Confirm == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "")) {
		return nil, errors.New("workspace requires an exact http://127.0.0.1:PORT origin; use an SSH tunnel")
	}
	if opts.Actor == nil && len(opts.LoginToken) < 32 {
		return nil, errors.New("workspace needs a random login token of at least 32 characters")
	}
	if opts.Restore != nil {
		if len(opts.Destinations) == 0 || opts.Tenant == "" {
			return nil, errors.New("restore requires a tenant and explicit destination allowlist")
		}
		st, e := os.Lstat(opts.JournalDirectory)
		if opts.Data == nil && (e != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 || st.Mode().Perm()&0077 != 0) {
			return nil, errors.New("restore journal directory must be a private real directory")
		}
	}
	session, e := secret()
	if e != nil {
		return nil, e
	}
	csrf, e := secret()
	if e != nil {
		return nil, e
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Workspace{opts: opts, session: session, csrf: csrf, expires: time.Now().Add(time.Hour), ctx: ctx, cancel: cancel, plans: map[string]*restorePlan{}, runs: map[string]*restoreRun{}}, nil
}
func (w *Workspace) Close() {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	w.cancel()
	w.wg.Wait()
	w.clearFilePreviews()
}

func (w *Workspace) ServeHTTP(out http.ResponseWriter, r *http.Request) {
	out.Header().Set("Cache-Control", "no-store")
	out.Header().Set("Referrer-Policy", "no-referrer")
	out.Header().Set("X-Content-Type-Options", "nosniff")
	out.Header().Set("X-Frame-Options", "DENY")
	out.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; frame-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	expected, _ := url.Parse(w.opts.Origin)
	if time.Now().After(w.expires) {
		http.Error(out, "Workspace session expired; restart the lab command", http.StatusUnauthorized)
		return
	}
	if r.Host != expected.Host {
		http.Error(out, "Unexpected host", http.StatusForbidden)
		return
	}
	if r.Method == "POST" && (r.Header.Get("Origin") != w.opts.Origin || (r.Header.Get("Sec-Fetch-Site") != "" && r.Header.Get("Sec-Fetch-Site") != "same-origin")) {
		http.Error(out, "Unexpected origin", http.StatusForbidden)
		return
	}
	switch {
	case r.Method == "GET" && r.URL.Path == "/":
		raw, _ := assets.ReadFile("index.html")
		if w.opts.Prefix != "" {
			raw = []byte(strings.ReplaceAll(strings.ReplaceAll(string(raw), `href="/workspace.css"`, `href="`+w.opts.Prefix+`/workspace.css"`), `src="/workspace.js"`, `src="`+w.opts.Prefix+`/workspace.js"`))
		}
		if w.opts.Prefix != "" {
			raw = []byte(strings.ReplaceAll(string(raw), `src="/calendar.js"`, `src="`+w.opts.Prefix+`/calendar.js"`))
		}
		if w.opts.Actor != nil {
			raw = []byte(strings.ReplaceAll(string(raw), `id="back-to-console" href="/" hidden`, `id="back-to-console" href="/"`))
			raw = []byte(strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(string(raw), "BackupZit lab</title>", "BackupZit</title>"), "RECOVERY LAB</small>", "RECOVERY PORTAL</small>"), ">Isolated prototype</span>", ">Experimental</span>"))
		}
		out.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = out.Write(raw)
		return
	case r.Method == "GET" && (r.URL.Path == "/workspace.js" || r.URL.Path == "/workspace.css" || r.URL.Path == "/calendar.js"):
		name := strings.TrimPrefix(r.URL.Path, "/")
		raw, _ := assets.ReadFile(name)
		kind := "text/javascript; charset=utf-8"
		if strings.HasSuffix(name, ".css") {
			kind = "text/css; charset=utf-8"
		}
		out.Header().Set("Content-Type", kind)
		_, _ = out.Write(raw)
		return
	case r.Method == "GET" && r.URL.Path == "/api/preview":
		w.htmlPreview(out, r)
		return
	case r.Method == "POST" && r.URL.Path == "/login":
		if w.opts.Actor != nil {
			http.NotFound(out, r)
			return
		}
		var body struct {
			Token string `json:"token"`
		}
		if !decode(out, r, &body) {
			return
		}
		if !equal(body.Token, w.opts.LoginToken) {
			http.Error(out, "Invalid workspace token", http.StatusUnauthorized)
			return
		}
		http.SetCookie(out, &http.Cookie{Name: "bz_native_workspace", Value: w.session, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 3600})
		send(out, map[string]bool{"ok": true})
		return
	}
	// Reject requests from opaque preview frames or other sites before reading
	// session state. Preview tickets do not authorize any of these endpoints.
	if strings.HasPrefix(r.URL.Path, "/api/") && r.Header.Get("Sec-Fetch-Site") != "" && r.Header.Get("Sec-Fetch-Site") != "same-origin" {
		http.Error(out, "Cross-origin portal API access denied", http.StatusForbidden)
		return
	}
	cookie, e := r.Cookie("bz_native_workspace")
	actor := ""
	if w.opts.Actor != nil {
		actor = w.opts.Actor(r)
	}
	if (w.opts.Actor != nil && actor == "") || (w.opts.Actor == nil && (e != nil || !equal(cookie.Value, w.session))) {
		http.Error(out, "Sign in with the workspace token", http.StatusUnauthorized)
		return
	}
	if r.Method == "POST" && !equal(r.Header.Get("X-Workspace-CSRF"), w.csrf) {
		http.Error(out, "Invalid request token", http.StatusForbidden)
		return
	}
	switch {
	case r.Method == "GET" && r.URL.Path == "/api/catalog":
		w.catalog(out, r)
	case r.Method == "GET" && r.URL.Path == "/api/file-preview":
		w.filePreview(out, r, false)
	case r.Method == "GET" && r.URL.Path == "/api/file-preview/page":
		w.filePreview(out, r, true)
	case r.Method == "GET" && r.URL.Path == "/api/download":
		w.collectionDownload(out, r)
	case r.Method == "GET" && r.URL.Path == "/api/item":
		w.collectionItem(out, r)
	case r.Method == "GET" && r.URL.Path == "/api/point":
		sample, e := w.load(r.Context(), r.URL.Query().Get("id"))
		if e != nil {
			http.Error(out, "Restore point unavailable or integrity verification failed", http.StatusUnprocessableEntity)
			return
		}
		previews := map[string]string{}
		for i, it := range sample.Manifest.Items {
			if it.Preview != nil && it.Preview.HTMLAvailable {
				previews[it.ID] = w.previewURL(sample.Snapshot, i)
				it.Preview.HTML = ""
			}
		}
		send(out, struct {
			*m365native.RepositorySample
			HTMLPreviews map[string]string `json:"htmlPreviews"`
		}{sample, previews})
	case r.Method == "POST" && r.URL.Path == "/api/plan":
		w.plan(out, r)
	case r.Method == "POST" && r.URL.Path == "/api/restore":
		w.restore(out, r)
	case r.Method == "POST" && r.URL.Path == "/api/cancel":
		var body struct {
			ID string `json:"id"`
		}
		if !decode(out, r, &body) {
			return
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		run := w.runs[body.ID]
		if run == nil || run.cancel == nil || run.Status != "running" {
			http.Error(out, "No active restore", http.StatusConflict)
			return
		}
		if w.opts.Cancel != nil {
			if err := w.opts.Cancel(r.Context(), run.Journal); err != nil {
				http.Error(out, "Cancellation could not be recorded", 409)
				return
			}
		}
		run.cancel()
		send(out, map[string]bool{"cancellationRequested": true})
	case r.Method == "GET" && r.URL.Path == "/api/run":
		w.mu.Lock()
		defer w.mu.Unlock()
		run := w.runs[r.URL.Query().Get("id")]
		if run == nil {
			http.NotFound(out, r)
			return
		}
		send(out, run)
	default:
		http.NotFound(out, r)
	}
}
func decode(out http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(out, r.Body, 64<<10)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		http.Error(out, "Invalid request", http.StatusBadRequest)
		return false
	}
	return true
}
func send(out http.ResponseWriter, v any) {
	out.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(out).Encode(v)
}
func (w *Workspace) load(ctx context.Context, id string) (*m365native.RepositorySample, error) {
	if !fullID(id) {
		return nil, errors.New("select a full snapshot ID")
	}
	if w.opts.Data != nil {
		return w.opts.Data.Load(ctx, id)
	}
	if w.opts.Collections {
		return w.loadCollection(ctx, id)
	}
	return m365native.LoadRepositorySample(ctx, w.opts.Repository, w.opts.KeyFile, id)
}

type PointSummary struct {
	RecoverySet string    `json:"recoverySet,omitempty"`
	PageTime    time.Time `json:"pageTime,omitempty"`
	ID          string    `json:"snapshot"`
	Service     string    `json:"service"`
	Captured    time.Time `json:"captured"`
	Tenant      string    `json:"tenant"`
	Mailbox     string    `json:"mailbox"`
	Account     string    `json:"account"`
	Folder      string    `json:"folder"`
	FolderID    string    `json:"folderId"`
	Items       int       `json:"items"`
	Readable    bool      `json:"readable"`
	Available   bool      `json:"available"`
}

type catalogPoint = PointSummary

func (w *Workspace) catalog(out http.ResponseWriter, r *http.Request) {
	if w.opts.Collections {
		w.collectionCatalog(out, r)
		return
	}
	points, e := m365native.ListRepositorySnapshots(r.Context(), w.opts.Repository, w.opts.KeyFile)
	if e != nil {
		http.Error(out, "Cannot read the dedicated test repository", http.StatusUnprocessableEntity)
		return
	}
	if len(points) > 200 {
		http.Error(out, "Repository exceeds the 200-point workspace lab limit", http.StatusUnprocessableEntity)
		return
	}
	list := make([]catalogPoint, 0, len(points))
	for _, point := range points {
		v, e := w.load(r.Context(), point.ID)
		if e != nil {
			list = append(list, catalogPoint{ID: point.ID, Captured: point.Time})
			continue
		}
		b := v.Manifest
		name := b.SourceUser
		if name == "" {
			name = b.SourceMailbox
		}
		folder := b.FolderName
		if folder == "" {
			folder = "Captured mail folder"
		}
		list = append(list, catalogPoint{ID: point.ID, Captured: b.Captured, Tenant: b.Tenant, Mailbox: b.SourceMailbox, Account: name, Folder: folder, FolderID: b.SourceFolder, Items: len(b.Items), Readable: b.Version >= 2, Available: true})
	}
	destinations := append([]string{}, w.opts.Destinations...)
	send(out, map[string]any{"points": list, "csrf": w.csrf, "restoreEnabled": w.opts.Restore != nil, "destinations": destinations, "scope": "Captured mail samples only; no live mailbox queries"})
}
func (w *Workspace) plan(out http.ResponseWriter, r *http.Request) {
	var body struct {
		Snapshot    string   `json:"snapshot"`
		Items       []string `json:"items"`
		Destination string   `json:"destination"`
	}
	if !decode(out, r, &body) {
		return
	}
	if w.opts.Restore == nil {
		http.Error(out, "Tenant restoration is disabled for this workspace", http.StatusForbidden)
		return
	}
	if !slices.Contains(w.opts.Destinations, body.Destination) {
		http.Error(out, "Destination is not allowed", http.StatusForbidden)
		return
	}
	sample, e := w.load(r.Context(), body.Snapshot)
	if e != nil {
		http.Error(out, "Restore point unavailable or damaged", http.StatusUnprocessableEntity)
		return
	}
	if !strings.EqualFold(sample.Manifest.Tenant, w.opts.Tenant) {
		http.Error(out, "Restore point belongs to another tenant", http.StatusForbidden)
		return
	}
	selectionLimit := m365native.MaxSample
	if w.opts.Collections {
		selectionLimit = m365native.MaxCollectionRestore
	}
	if len(body.Items) == 0 || len(body.Items) > selectionLimit {
		http.Error(out, "Select captured messages", http.StatusBadRequest)
		return
	}
	seen := map[string]bool{}
	for _, id := range body.Items {
		if seen[id] || !slices.ContainsFunc(sample.Manifest.Items, func(it m365native.StoredItem) bool { return it.ID == id }) {
			http.Error(out, "Invalid selection for this restore point", http.StatusBadRequest)
			return
		}
		seen[id] = true
	}
	if w.opts.Collections {
		count := 0
		var err error
		if w.opts.Data != nil {
			count, err = w.opts.Data.Plan(r.Context(), body.Snapshot, body.Items, body.Destination)
		} else {
			_, count, err = m365native.PlanCollectionRestore(r.Context(), w.opts.Repository, w.opts.KeyFile, body.Snapshot, body.Items)
		}
		if err != nil {
			http.Error(out, "Selected resource data failed validation", 422)
			return
		}
		if count != len(body.Items) {
			http.Error(out, "Select individual items; folder selection must explicitly include descendants", 400)
			return
		}
	}
	id, e := secret()
	if e != nil {
		http.Error(out, "Cannot create plan", 500)
		return
	}
	owner := ""
	if w.opts.Actor != nil {
		owner = w.opts.Actor(r)
	}
	plan := &restorePlan{Actor: owner, ID: id, Snapshot: body.Snapshot, Tenant: sample.Manifest.Tenant, Destination: body.Destination, Items: append([]string{}, body.Items...), Count: len(body.Items), Expires: time.Now().Add(10 * time.Minute), Mode: "Create messages in a new BackupZit lab folder; originals unchanged"}
	if w.opts.Collections {
		plan.Mode = "Create selected items in a new restore folder or resource; existing items stay unchanged"
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for id, p := range w.plans {
		if time.Now().After(p.Expires) {
			delete(w.plans, id)
		}
	}
	if len(w.plans) >= 50 {
		http.Error(out, "Too many open plans; wait for expiry", http.StatusTooManyRequests)
		return
	}
	w.plans[id] = plan
	send(out, plan)
}
func (w *Workspace) restore(out http.ResponseWriter, r *http.Request) {
	var body struct {
		Plan     string `json:"plan"`
		Confirm  bool   `json:"confirm"`
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if !decode(out, r, &body) {
		return
	}
	if w.opts.Confirm != nil {
		if err := w.opts.Confirm(r, body.Password, body.Code); err != nil {
			http.Error(out, err.Error(), 403)
			return
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	p := w.plans[body.Plan]
	if p != nil && w.opts.Actor != nil && p.Actor != w.opts.Actor(r) {
		http.Error(out, "Plan belongs to another operator", 403)
		return
	}
	if !body.Confirm || p == nil || p.Used || time.Now().After(p.Expires) {
		http.Error(out, "Plan missing, expired or already used; review again", http.StatusConflict)
		return
	}
	if w.opts.Restore == nil || w.closed || w.active || len(w.runs) >= 50 {
		http.Error(out, "Restore unavailable or already active", http.StatusConflict)
		return
	}
	id, e := secret()
	if e != nil {
		http.Error(out, "Cannot start restore", 500)
		return
	}
	run := &restoreRun{ID: id, Snapshot: p.Snapshot, Destination: p.Destination, Status: "running", Selected: p.Count, Journal: filepath.Join(w.opts.JournalDirectory, "restore-"+id+".jsonl")}
	for _, id := range p.Items {
		run.Items = append(run.Items, itemOutcome{ID: id, Status: "pending"})
	}
	p.Used = true
	w.active = true
	w.runs[id] = run
	ctx, cancel := context.WithTimeout(w.ctx, 24*time.Hour)
	run.cancel = cancel
	w.wg.Add(1)
	go w.execute(ctx, p, run)
	send(out, map[string]string{"id": id})
}
func (w *Workspace) execute(ctx context.Context, p *restorePlan, run *restoreRun) {
	defer w.wg.Done()
	defer run.cancel()
	update := func(ev m365native.RestoreProgress) {
		w.mu.Lock()
		defer w.mu.Unlock()
		if ev.Phase == "console-queued" {
			run.ConsoleRun = ev.ConsoleRun
		}
		if ev.Phase == "verified-attachments-total" {
			run.VerifiedAttachments = ev.VerifiedAttachments
		}
		if ev.FolderName != "" && ev.Phase == "folder-created" {
			run.FolderName = ev.FolderName
		}
		for i := range run.Items {
			it := &run.Items[i]
			if it.ID != ev.SourceID {
				continue
			}
			switch ev.Phase {
			case "importing":
				it.Status = "submitted"
			case "attachments-verified":
				if ev.VerifiedAttachments > 0 {
					run.VerifiedAttachments += ev.VerifiedAttachments
				}
			case "verified-file":
				if it.Status != "verified" {
					run.Verified++
				}
				it.Status = "verified"
			case "imported":
				if it.Status != "acknowledged" {
					run.Acknowledged++
				}
				it.Status = "acknowledged"
				it.ImportedID = ev.ImportedID
			}
		}
	}
	_, e := w.opts.Restore(ctx, p.Snapshot, append([]string{}, p.Items...), p.Destination, run.Journal, update)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.active = false
	if e != nil {
		run.Status = "stopped"
		run.Error = "Restore stopped. A write may have completed; inspect the destination and durable journal before retrying."
		for i := range run.Items {
			switch run.Items[i].Status {
			case "submitted":
				run.Items[i].Status = "uncertain"
			case "pending":
				run.Items[i].Status = "not attempted"
			}
		}
	} else if run.Acknowledged != run.Selected {
		run.Status = "stopped"
		run.Error = "Not all selected items have durable acknowledgements; inspect the journal."
	} else {
		run.Status = "acknowledged"
	}
}
