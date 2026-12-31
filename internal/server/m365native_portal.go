package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/max-zit/backupzit/internal/api"
	"github.com/max-zit/backupzit/internal/m365native"
	"github.com/max-zit/backupzit/internal/m365workspace"
	"github.com/max-zit/backupzit/internal/repo"
)

type nativeCatalogBeforeKey struct{}
type nativeCatalogOffsetKey struct{}

func nativeCatalogRequest(r *http.Request) (context.Context, error) {
	requestCtx := r.Context()
	if text := r.URL.Query().Get("before"); text != "" {
		before, err := time.Parse(time.RFC3339, text)
		if err != nil {
			return nil, errors.New("Invalid catalog date")
		}
		requestCtx = context.WithValue(requestCtx, nativeCatalogBeforeKey{}, before)
	}
	if text := r.URL.Query().Get("offset"); text != "" {
		offset, err := strconv.Atoi(text)
		if err != nil || offset < 0 || offset > 1000000 || offset%100 != 0 || r.URL.Query().Get("before") == "" {
			return nil, errors.New("Invalid catalog page")
		}
		requestCtx = context.WithValue(requestCtx, nativeCatalogOffsetKey{}, offset)
	}
	return requestCtx, nil
}

type nativeWorkspaceEntry struct {
	empty   bool
	w       *m365workspace.Workspace
	created time.Time
}
type nativePortalRef struct {
	RunID              int64
	Snapshot, Resource string
}
type nativePortal struct {
	s             *Server
	jobID         int64
	owner, remote string
	mu            sync.Mutex
	refs          map[string]nativePortalRef
	runs          map[string]int64
}

func nativePointID(snapshot, key string) string {
	s := sha256.Sum256([]byte(snapshot + "\x00" + key))
	return hex.EncodeToString(s[:])
}
func (p *nativePortal) withPoint(ctx context.Context, id string, fn func(*repo.Repository, Run, nativePortalRef) error) error {
	p.mu.Lock()
	ref, ok := p.refs[id]
	p.mu.Unlock()
	if !ok {
		return errors.New("restore point was not selected from this job's catalog")
	}
	b, e := p.s.store.GetRun(ctx, ref.RunID)
	if e != nil || b.Expired || b.SnapshotID != ref.Snapshot || b.JobID == nil || *b.JobID != p.jobID || b.TargetID == nil {
		return errors.New("restore point expired or changed")
	}
	target, e := p.s.store.GetTarget(ctx, *b.TargetID)
	if e != nil {
		return e
	}
	var opened *repo.Repository
	if e = p.s.openRunSnapshot(ctx, target, b, func(r *repo.Repository, sn *repo.Snapshot) error { opened = r; return nil }); e != nil {
		return e
	}
	lock, e := opened.Lock(ctx, false, 0)
	if e != nil {
		return e
	}
	defer lock.Unlock()
	if _, e = opened.LoadSnapshot(ctx, ref.Snapshot); e != nil {
		return e
	}
	return fn(opened, b, ref)
}
func (p *nativePortal) catalog(ctx context.Context) ([]m365workspace.PointSummary, error) {
	page, err := p.catalogPage(ctx)
	return page.Points, err
}

func (p *nativePortal) catalogPage(ctx context.Context) (m365workspace.CatalogPage, error) {
	until, _ := ctx.Value(nativeCatalogBeforeKey{}).(time.Time)
	if until.IsZero() {
		until = time.Now().UTC()
	}
	offset, _ := ctx.Value(nativeCatalogOffsetKey{}).(int)
	runs, e := p.s.store.ListRuns(ctx, RunFilter{JobID: p.jobID, Kinds: []string{api.KindBackup}, Limit: 101, Until: until, Offset: offset})
	if e != nil {
		return m365workspace.CatalogPage{}, e
	}
	next := ""
	if len(runs) > 100 {
		runs = runs[:100]
		next = url.Values{"before": {until.Format(time.RFC3339Nano)}, "offset": {strconv.Itoa(offset + 100)}}.Encode()
	}
	out := []m365workspace.PointSummary{}
	for _, b := range runs {
		if b.Expired || b.SnapshotID == "" || b.TargetID == nil {
			continue
		}
		target, e := p.s.store.GetTarget(ctx, *b.TargetID)
		if e != nil {
			return m365workspace.CatalogPage{}, e
		}
		e = p.s.openRunSnapshot(ctx, target, b, func(r *repo.Repository, sn *repo.Snapshot) error {
			set, e := m365native.ReadManagedSet(ctx, r, b.SnapshotID)
			if e != nil {
				return e
			}
			for _, x := range set.Resources {
				id := nativePointID(b.SnapshotID, x.Resource.Key)
				p.mu.Lock()
				if len(p.refs) >= 20000 {
					p.mu.Unlock()
					return errors.New("catalog limit reached; choose a narrower restore date")
				}
				p.refs[id] = nativePortalRef{RunID: b.ID, Snapshot: b.SnapshotID, Resource: x.Resource.Key}
				p.mu.Unlock()
				out = append(out, m365workspace.PointSummary{RecoverySet: b.SnapshotID, PageTime: b.QueuedAt, ID: id, Service: x.Resource.Service, Captured: x.Captured, Tenant: set.Tenant, Mailbox: x.Resource.Account, Account: x.Resource.Account, Folder: x.Resource.Name, FolderID: x.Resource.ID, Items: x.Items, Readable: true, Available: true})
			}
			return nil
		})
		if e != nil {
			return m365workspace.CatalogPage{}, e
		}
	}
	return m365workspace.CatalogPage{Points: out, Next: next}, nil
}
func (p *nativePortal) data() *m365workspace.DataSource {
	return &m365workspace.DataSource{
		Catalog:     p.catalog,
		CatalogPage: p.catalogPage,
		Load: func(ctx context.Context, id string) (out *m365native.RepositorySample, e error) {
			e = p.withPoint(ctx, id, func(r *repo.Repository, b Run, ref nativePortalRef) error {
				var err error
				out, err = m365native.ManagedSample(ctx, r, ref.Snapshot, ref.Resource)
				if out != nil {
					out.Snapshot = id
				}
				return err
			})
			return
		},
		Preview: func(ctx context.Context, id, item string) (out *m365workspace.ItemPreview, e error) {
			e = p.withPoint(ctx, id, func(r *repo.Repository, b Run, ref nativePortalRef) error {
				v, a, d, err := m365native.ManagedPreview(ctx, r, ref.Snapshot, ref.Resource, item)
				for i := range a {
					if a[i].Data != nil {
						n := *a[i].Data
						n.Content = nil
						a[i].Data = &n
					}
				}
				out = &m365workspace.ItemPreview{Preview: v, Attachments: a, Downloadable: d}
				return err
			})
			return
		},
		Download: func(ctx context.Context, id, item string, index int, w io.Writer) (name string, e error) {
			e = p.withPoint(ctx, id, func(r *repo.Repository, b Run, ref nativePortalRef) error {
				var err error
				name, err = m365native.ManagedDownload(ctx, r, ref.Snapshot, ref.Resource, item, index, w)
				return err
			})
			return
		},
		Plan: func(ctx context.Context, id string, ids []string, destination string) (count int, e error) {
			e = p.withPoint(ctx, id, func(r *repo.Repository, b Run, ref nativePortalRef) error {
				point, n, err := m365native.PlanManaged(ctx, r, ref.Snapshot, ref.Resource, ids)
				if err != nil {
					return err
				}
				j, err := p.s.store.GetJob(ctx, p.jobID)
				if err != nil {
					return err
				}
				if point.Tenant != j.Options.M365Tenant {
					return errM365TenantUnknown
				}
				count = n
				return nil
			})
			return
		},
	}
}
func (p *nativePortal) restore(ctx context.Context, id string, ids []string, destination, journal string, progress func(m365native.RestoreProgress)) (m365native.RestoreResult, error) {
	var rid int64
	var backup Run
	var options api.M365Restore
	var agentID int64
	e := p.withPoint(ctx, id, func(r *repo.Repository, b Run, ref nativePortalRef) error {
		_, _, err := m365native.PlanManaged(ctx, r, ref.Snapshot, ref.Resource, ids)
		if err != nil {
			return err
		}
		j, err := p.s.store.GetJob(ctx, p.jobID)
		if err != nil {
			return err
		}
		backup = b
		agentID = j.AgentID
		options = api.M365Restore{NativeProfile: j.Options.M365NativeProfile, NativeResource: ref.Resource, Paths: ids, Destination: destination}
		return nil
	})
	if e != nil {
		return m365native.RestoreResult{}, e
	}
	// Queue exactly once, outside repository retry logic.
	rid, e = p.s.store.QueueM365Restore(ctx, backup.ID, agentID, options)
	if e != nil {
		return m365native.RestoreResult{}, e
	}
	progress(m365native.RestoreProgress{Phase: "console-queued", ConsoleRun: rid})
	p.mu.Lock()
	p.runs[journal] = rid
	p.mu.Unlock()
	p.s.appendAudit(context.WithoutCancel(ctx), p.owner, "m365.native.restore", fmt.Sprintf("job %d restore run %d; %d selected items to %s", p.jobID, rid, len(ids), destination), p.remote)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		run, e := p.s.store.GetRun(ctx, rid)
		if e != nil {
			return m365native.RestoreResult{}, e
		}
		if run.Status == api.StatusSuccess {
			var details struct {
				Result m365native.CollectionRestoreResult `json:"m365_native_result"`
			}
			if json.Unmarshal(run.Details, &details) != nil || details.Result.Acknowledged != len(ids) {
				return m365native.RestoreResult{}, errors.New("restore result lacks complete per-selection acknowledgement")
			}
			for _, item := range ids {
				progress(m365native.RestoreProgress{Phase: "imported", SourceID: item})
				if details.Result.VerifiedFiles == len(ids) {
					progress(m365native.RestoreProgress{Phase: "verified-file", SourceID: item})
				}
			}
			progress(m365native.RestoreProgress{Phase: "verified-attachments-total", VerifiedAttachments: details.Result.VerifiedAttachments})
			progress(m365native.RestoreProgress{Phase: "folder-created", FolderName: details.Result.Folder})
			return m365native.RestoreResult{Destination: destination, Restored: details.Result.Acknowledged, Journal: details.Result.Journal}, nil
		}
		if run.Status == api.StatusFailed || run.Status == api.StatusCancelled {
			return m365native.RestoreResult{}, errors.New("restore stopped; inspect its console run and agent journal")
		}
		select {
		case <-ctx.Done():
			return m365native.RestoreResult{}, ctx.Err()
		case <-ticker.C:
		}
	}
}
func (s *Server) handleNativeWorkspace(w http.ResponseWriter, r *http.Request, user string) {
	jobID, e := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if e != nil {
		http.NotFound(w, r)
		return
	}
	j, e := s.store.GetJob(r.Context(), jobID)
	if e != nil || j.Kind != JobM365 || j.Options.M365NativeProfile == "" {
		http.NotFound(w, r)
		return
	}
	scheme := "http"
	if s.guard.Secure(r) {
		scheme = "https"
	}
	origin := scheme + "://" + r.Host
	prefix := fmt.Sprintf("/jobs/%d/m365-recovery", jobID)
	actorID := currentUser(r).ID
	key := fmt.Sprintf("%d\x00%d\x00%s", actorID, jobID, origin)
	s.nativeWorkspaceMu.Lock()
	if s.nativeWorkspaces == nil {
		s.nativeWorkspaces = map[string]*nativeWorkspaceEntry{}
	}
	for k, v := range s.nativeWorkspaces {
		if time.Since(v.created) > time.Hour {
			v.w.Close()
			delete(s.nativeWorkspaces, k)
		}
	}
	entry := s.nativeWorkspaces[key]
	if entry != nil && entry.empty && (r.URL.Path == prefix || r.URL.Path == prefix+"/") {
		entry.w.Close()
		delete(s.nativeWorkspaces, key)
		entry = nil
	}
	if entry == nil {
		if len(s.nativeWorkspaces) >= 100 {
			s.nativeWorkspaceMu.Unlock()
			http.Error(w, "Too many active recovery workspaces", 429)
			return
		}
		p := &nativePortal{s: s, jobID: jobID, owner: user, remote: remoteIP(r), refs: map[string]nativePortalRef{}, runs: map[string]int64{}}
		points, err := p.catalog(r.Context())
		if err != nil {
			s.nativeWorkspaceMu.Unlock()
			http.Error(w, "Cannot open native recovery catalog", 422)
			return
		}
		dest := []string{}
		seen := map[string]bool{}
		for _, point := range points {
			d := point.Account
			if point.Service == "SharePoint" {
				p.mu.Lock()
				ref := p.refs[point.ID]
				p.mu.Unlock()
				_ = p.withPoint(r.Context(), point.ID, func(rp *repo.Repository, b Run, ref2 nativePortalRef) error {
					set, err := m365native.ReadManagedSet(r.Context(), rp, ref.Snapshot)
					if err != nil {
						return err
					}
					for _, x := range set.Resources {
						if x.Resource.Key == ref.Resource {
							d = "drive:" + x.Resource.ID
						}
					}
					return nil
				})
			}
			if !seen[d] {
				seen[d] = true
				dest = append(dest, d)
			}
		}
		// With no backup yet this is a read-only empty workspace, not a way to queue
		// an unbound restore. The next launch after a completed backup builds it anew.
		opts := m365workspace.Options{Collections: true, Data: p.data(), Prefix: prefix, Origin: origin, Tenant: j.Options.M365Tenant, Destinations: dest, Actor: func(req *http.Request) string {
			me := currentUser(req)
			if me == nil || me.ID != actorID || !me.Can(string(PermRestore)) {
				return ""
			}
			return strconv.FormatInt(me.ID, 10)
		}, Confirm: func(req *http.Request, password, code string) error {
			copy := req.Clone(req.Context())
			copy.Form = url.Values{"reauth_password": []string{password}, "reauth_code": []string{code}}
			return s.confirmAdmin(copy)
		}}
		if len(dest) > 0 {
			opts.Restore = p.restore
		}
		opts.Cancel = func(ctx context.Context, journal string) error {
			p.mu.Lock()
			rid := p.runs[journal]
			p.mu.Unlock()
			if rid == 0 {
				return errors.New("restore has not entered the queue yet")
			}
			_, err := s.store.CancelRun(ctx, rid, user, "Stopped from Microsoft 365 recovery portal")
			return err
		}
		ws, err := m365workspace.New(opts)
		if err != nil {
			s.nativeWorkspaceMu.Unlock()
			http.Error(w, "Cannot initialize native recovery workspace", 500)
			return
		}
		entry = &nativeWorkspaceEntry{w: ws, created: time.Now(), empty: len(points) == 0}
		s.nativeWorkspaces[key] = entry
	}
	s.nativeWorkspaceMu.Unlock()
	requestCtx, err := nativeCatalogRequest(r)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	copy := r.Clone(requestCtx)
	u := *r.URL
	u.Path = strings.TrimPrefix(r.URL.Path, prefix)
	if u.Path == "" {
		u.Path = "/"
	}
	copy.URL = &u
	entry.w.ServeHTTP(w, copy)
}
