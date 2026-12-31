package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/max-zit/backupzit/internal/api"
	"github.com/max-zit/backupzit/internal/m365native"
	"github.com/max-zit/backupzit/internal/restorer"
)

var nativeProfileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
var nativeProfilesDirectory = func() string { return filepath.Join(filepath.Dir(DefaultConfigPath()), "m365-profiles") }

type nativeProfile struct {
	Version     int    `json:"version"`
	Tenant      string `json:"tenant"`
	Application string `json:"application"`
	Certificate string `json:"certificate"`
	PrivateKey  string `json:"privateKey"`
}

func nativeM365Client(profile, tenant, app string) (*m365native.Client, error) {
	if !nativeProfileName.MatchString(profile) {
		return nil, errors.New("invalid native credential profile name")
	}
	base := nativeProfilesDirectory()
	st, e := os.Lstat(base)
	if e != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return nil, errors.New("native profile directory must be private and not a symlink")
	}
	path := filepath.Join(base, profile+".json")
	st, e = os.Lstat(path)
	if e != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > 16384 {
		return nil, errors.New("native credential profile must be a private regular JSON file")
	}
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	var p nativeProfile
	d := json.NewDecoder(io.LimitReader(f, 16384))
	d.DisallowUnknownFields()
	if d.Decode(&p) != nil || d.Decode(new(any)) != io.EOF || p.Version != 1 {
		return nil, errors.New("invalid native credential profile")
	}
	if !strings.EqualFold(p.Tenant, tenant) || !strings.EqualFold(p.Application, app) {
		return nil, errors.New("credential profile tenant/application differs from the job")
	}
	if !filepath.IsAbs(p.Certificate) || !filepath.IsAbs(p.PrivateKey) {
		return nil, errors.New("credential paths must be absolute")
	}
	return m365native.NewClient(m365native.Config{Tenant: strings.ToLower(tenant), Application: strings.ToLower(app), CertificateFile: p.Certificate, PrivateKeyFile: p.PrivateKey})
}
func nativeCollectionJob(run api.Run) m365native.CollectionJob {
	src := run.M365
	j := m365native.CollectionJob{Version: 1, Name: m365native.ManagedJobName(run.JobID), Users: append([]string{}, run.Paths...), SiteURLs: append([]string{}, src.Sites...), NoOneDrive: append([]string{}, src.ExcludeOneDrive...), ReconcileHours: 24}
	if src.Mail {
		j.Services = append(j.Services, "Mail")
	}
	if src.Calendar {
		j.Services = append(j.Services, "Calendar", "Contacts")
	}
	if src.OneDrive {
		j.Services = append(j.Services, "OneDrive")
	}
	if src.SharePoint {
		j.Services = append(j.Services, "SharePoint")
	}
	return j
}
func (a *Agent) nativeM365Backup(ctx context.Context, run api.Run) api.RunResult {
	if run.JobID <= 0 {
		return failed(errors.New("native M365 backup needs a console job identity"))
	}
	src := run.M365
	c, e := nativeM365Client(src.NativeProfile, src.Tenant, src.Client)
	if e != nil {
		return failed(e)
	}
	defer c.Close()
	j := nativeCollectionJob(run)
	if e = j.Validate(); e != nil {
		return failed(e)
	}
	r, closeRepo, e := a.openRepo(ctx, run.Repository, true)
	if e != nil {
		return failed(e)
	}
	defer closeRepo()
	lock, e := r.Lock(ctx, true, lockWait)
	if e != nil {
		return failed(e)
	}
	defer lock.Unlock()
	v, e := c.CollectManaged(ctx, r, j, []string{jobTag(run.JobID), fmt.Sprintf("run:%d", run.ID)}, a.version)
	if e != nil {
		return failed(e)
	}
	if v.Snapshot == nil {
		return failed(errors.New("native collection published no aggregate snapshot"))
	}
	stats, _ := json.Marshal(v.Snapshot.Stats)
	details, _ := json.Marshal(map[string]any{"m365_native": true, "m365_native_report": v.Report})
	out := api.RunResult{Status: api.StatusSuccess, SnapshotID: v.Snapshot.ID.String(), Stats: stats, Details: details, Message: fmt.Sprintf("Native Microsoft 365: %d resources; %s", len(v.Report.Resources), v.Report.Status)}
	if v.Report.Status != "success" {
		out.Status = api.StatusWarning
		for _, w := range v.Report.Warnings {
			out.Message += fmt.Sprintf(". %s for %s: %s", w.Service, w.Scope, w.Error)
		}
		if v.Report.Status == "partial" {
			out.Message += ". Failed resources retain their previous point; retention skipped"
			return out
		}
		// Unavailable drive warnings do not disable retention indefinitely: the
		// aggregate still owns every previously captured resource tree.
	}
	_ = lock.Unlock()
	return a.withRetention(ctx, r, run, out)
}
func (a *Agent) nativeM365Restore(ctx context.Context, run api.Run) api.RunResult {
	src := run.M365Restore
	c, e := nativeM365Client(src.NativeProfile, src.Tenant, src.Client)
	if e != nil {
		return failed(e)
	}
	defer c.Close()
	r, closeRepo, e := a.openRepo(ctx, run.Repository, false)
	if e != nil {
		return failed(e)
	}
	defer closeRepo()
	lock, e := r.Lock(ctx, false, lockWait)
	if e != nil {
		return failed(e)
	}
	defer lock.Unlock()
	journals := filepath.Join(stateDir(), "m365-restores")
	if e = os.MkdirAll(journals, 0700); e != nil {
		return failed(e)
	}
	st, e := os.Lstat(journals)
	if e != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return failed(errors.New("restore journals directory is not private"))
	}
	journal := filepath.Join(journals, fmt.Sprintf("run-%d.jsonl", run.ID))
	var acknowledged uint64
	v, e := c.RestoreManaged(ctx, r, run.SnapshotID, src.NativeResource, src.Paths, src.Destination, journal, func(p m365native.RestoreProgress) {
		if p.Phase == "imported" {
			acknowledged++
		}
		a.progress(ctx, 0, 0, acknowledged)
	})
	detail, _ := json.Marshal(map[string]any{"m365_native": true, "m365_native_result": v})
	stats, _ := json.Marshal(restorer.Stats{Files: uint64(v.Acknowledged), FilesVerified: uint64(v.VerifiedFiles)})
	out := api.RunResult{Status: api.StatusSuccess, Stats: stats, Details: detail, Message: fmt.Sprintf("Native restore: %d acknowledged; %d file hashes and %d attachment hashes verified. Journal: %s", v.Acknowledged, v.VerifiedFiles, v.VerifiedAttachments, journal)}
	if e != nil {
		out.Status = api.StatusFailed
		out.Message += ". " + e.Error()
	}
	return out
}
