package server

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/max-zit/backupzit/internal/api"
	"github.com/max-zit/backupzit/internal/m365native"
)

var nativeM365ProfileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

func nativeM365RepoDir(tenant string, jobID int64) string {
	return fmt.Sprintf("m365-native-%s-job-%d", strings.ToLower(tenant), jobID)
}
func nativeM365Job(j Job) m365native.CollectionJob {
	o := j.Options
	v := m365native.CollectionJob{Version: 1, Name: m365native.ManagedJobName(j.ID), Users: append([]string{}, j.Paths...), SiteURLs: append([]string{}, o.M365Sites...), NoOneDrive: append([]string{}, o.M365ExcludeOneDrive...), ReconcileHours: 24}
	if !o.M365NoMail {
		v.Services = append(v.Services, "Mail")
	}
	if !o.M365NoOneDrive {
		v.Services = append(v.Services, "OneDrive")
	}
	if o.M365Calendar {
		v.Services = append(v.Services, "Calendar", "Contacts")
	}
	if o.M365SharePoint {
		v.Services = append(v.Services, "SharePoint")
	}
	return v
}
func (s *Store) checkNativeM365Job(j *Job) error {
	o := &j.Options
	o.M365Tenant = strings.ToLower(strings.TrimSpace(o.M365Tenant))
	o.M365Client = strings.ToLower(strings.TrimSpace(o.M365Client))
	if !nativeM365ProfileName.MatchString(o.M365NativeProfile) || !guidRE.MatchString(o.M365Tenant) || !guidRE.MatchString(o.M365Client) {
		return errors.New("native Microsoft 365 requires a named agent certificate profile and tenant/application GUIDs")
	}
	if len(o.M365ExcludeUsers) > 0 || len(o.M365ExcludeSites) > 0 {
		return errors.New("native jobs require explicit account/site lists; all-tenant exclusions are not supported")
	}
	if o.M365SharePoint && len(o.M365Sites) == 0 {
		return errors.New("select the SharePoint sites explicitly for a native job")
	}
	if !o.M365SharePoint {
		o.M365Sites = nil
	}
	users, e := m365UserList(j.Paths)
	if e != nil {
		return e
	}
	j.Paths = users
	if !(o.M365NoMail && o.M365NoOneDrive && !o.M365Calendar) && len(users) == 0 {
		return errors.New("select the accounts explicitly for a native job")
	}
	if e := nativeM365Job(*j).Validate(); e != nil {
		return e
	}
	t, e := s.GetTarget(context.Background(), j.TargetID)
	if e != nil {
		return e
	}
	if !t.Encrypted {
		return errors.New("native Microsoft 365 requires encrypted storage")
	}
	o.M365Secret = ""
	j.Excludes = nil
	j.ImageDisk = nil
	j.ImagePartitions = nil
	return nil
}
func (s *Server) addNativeM365(ctx context.Context, run *Run, ar *api.Run, j Job) error {
	if capable, _ := ctx.Value(nativeM365CapabilityKey).(bool); !capable {
		return errors.New("the assigned agent has not advertised native M365 v1; install the matching test agent before running this job")
	}
	o := j.Options
	if repoFolder(run.RepoURL) != nativeM365RepoDir(o.M365Tenant, j.ID) {
		return errors.New("native job tenant or repository identity changed after queueing")
	}
	if err := s.store.setSourceRef(ctx, run, o.M365Tenant); err != nil {
		return err
	}
	ar.M365 = &api.M365Source{NativeProfile: o.M365NativeProfile, Tenant: o.M365Tenant, Client: o.M365Client, Mail: !o.M365NoMail, OneDrive: !o.M365NoOneDrive, Calendar: o.M365Calendar, SharePoint: o.M365SharePoint, Sites: o.M365Sites, ExcludeOneDrive: o.M365ExcludeOneDrive}
	return nil
}
func (s *Store) checkNativeM365Restore(ctx context.Context, b Run, agentID int64, o *api.M365Restore) error {
	if b.Expired || b.SnapshotID == "" || b.JobID == nil || (b.Kind != api.KindBackup && b.Kind != api.KindCopy) {
		return errors.New("native restore point unavailable")
	}
	j, e := s.GetJob(ctx, *b.JobID)
	if e != nil || j.Kind != JobM365 || j.Options.M365NativeProfile == "" {
		return errors.New("native source job unavailable")
	}
	if agentID != j.AgentID {
		return errors.New("native restore must use the credential profile on the source job's assigned agent")
	}
	if s.m365Tenant(ctx, b) != j.Options.M365Tenant {
		return errM365TenantUnknown
	}
	if !nativeM365ProfileName.MatchString(j.Options.M365NativeProfile) || !guidRE.MatchString(j.Options.M365Tenant) || !guidRE.MatchString(j.Options.M365Client) {
		return errors.New("native credential profile configuration is invalid")
	}
	if !fullNativeID(o.NativeResource) || len(o.Paths) == 0 || len(o.Paths) > m365native.MaxCollectionRestore {
		return errors.New("select a resource and its captured items")
	}
	seen := map[string]bool{}
	for _, id := range o.Paths {
		if id == "" || len(id) > 8192 || seen[id] {
			return errors.New("invalid native item selection")
		}
		seen[id] = true
	}
	if !upnRE.MatchString(o.Destination) && !strings.HasPrefix(o.Destination, "drive:") {
		return errors.New("choose an account or destination library")
	}
	o.Tenant = j.Options.M365Tenant
	o.Client = j.Options.M365Client
	o.NativeProfile = j.Options.M365NativeProfile
	return nil
}
func fullNativeID(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
func (s *Server) addNativeM365Restore(ctx context.Context, run *Run, ar *api.Run, o *api.M365Restore) error {
	if capable, _ := ctx.Value(nativeM365CapabilityKey).(bool); !capable {
		return errors.New("restore needs the matching native M365 v1 agent")
	}
	if run.JobID == nil {
		return errors.New("source native job missing")
	}
	j, e := s.store.GetJob(ctx, *run.JobID)
	if e != nil {
		return e
	}
	if run.AgentID != j.AgentID || o.NativeProfile != j.Options.M365NativeProfile || o.Tenant != j.Options.M365Tenant || o.Client != j.Options.M365Client {
		return errors.New("native credentials changed after this restore was queued; review again")
	}
	ar.SnapshotID = run.SnapshotID
	ar.M365Restore = o
	return nil
}
