package server_test

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/max-zit/backupzit/internal/agent"
	"github.com/max-zit/backupzit/internal/server"
)

// Explicitly opt in: this starts only a disposable local PostgreSQL fixture.
// It does not initialize Microsoft credentials, S3 clients or a live agent.
func TestNativeManagedDisposableDatabaseAcceptance(t *testing.T) {
	if os.Getenv("BACKUPZIT_NATIVE_DB_ACCEPTANCE") != "1" {
		t.Skip("requires an explicitly requested disposable PostgreSQL acceptance run")
	}
	if os.Geteuid() == 0 {
		t.Fatal("run this acceptance test as an unprivileged user: PostgreSQL initdb refuses root; use an isolated source copy as described in docs/m365-collection-test.md")
	}
	e := setup(t)
	ctx := e.ctx
	admin := newClient(t, e)
	if !admin.login("admin", "admin-pass-123") {
		t.Fatal("login")
	}
	token, _, err := e.store.CreateEnrollmentToken(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = agent.Enroll(ctx, e.ts.URL, token, e.fp, "native-db-test"); err != nil {
		t.Fatal(err)
	}
	agents, err := e.store.ListAgents(ctx)
	if err != nil || len(agents) == 0 {
		t.Fatal(err)
	}
	target, err := e.store.CreateTarget(ctx, server.Target{Name: "native-test-encrypted", Kind: "local", URL: t.TempDir(), Encrypted: true})
	if err != nil {
		t.Fatal(err)
	}
	job := server.Job{Kind: server.JobM365, Name: "Native database acceptance", AgentID: agents[0].ID, TargetID: target, Paths: []string{"ana@contoso.test"}, Options: server.JobOptions{M365NativeProfile: "native-test-profile", M365Tenant: testTenant, M365Client: testClient, M365NoOneDrive: true}}
	id, err := e.store.CreateJob(ctx, job)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := e.store.GetJob(ctx, id)
	if err != nil || stored.Options.M365Secret != "" || stored.Options.M365NativeProfile != "native-test-profile" {
		t.Fatal(stored, err)
	}
	changed := stored
	changed.Options.M365NativeProfile = ""
	if err = e.store.UpdateJob(ctx, changed); err == nil {
		t.Fatal("existing native job can be switched to legacy")
	}
	rid, err := e.store.QueueBackup(ctx, id, "manual")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.srv.NativeAPIRunForTest(ctx, rid, false); err == nil {
		t.Fatal("old agent can receive native work")
	}
	wire, err := e.srv.NativeAPIRunForTest(ctx, rid, true)
	if err != nil {
		t.Fatal(err)
	}
	if wire.M365 == nil || wire.M365.NativeProfile != "native-test-profile" || wire.M365.Secret != "" || !strings.Contains(wire.Repository.URL, fmt.Sprintf("m365-native-%s-job-%d", testTenant, id)) {
		t.Fatal("wire identity, secret or namespace", wire)
	}
	page := fmt.Sprintf("/jobs/%d/m365-recovery", id)
	if code, _, body := admin.do("GET", page, nil); code != 200 || !strings.Contains(body, "m365-recovery/workspace.js") {
		t.Fatal(code, body)
	}
	anonymous := newClient(t, e)
	if code, _, _ := anonymous.do("GET", page, nil); code == 200 {
		t.Fatal("anonymous portal opened")
	}
	if code, _, body := admin.do("GET", fmt.Sprintf("/jobs/%d", id), nil); code != 200 || !strings.Contains(body, page) {
		t.Fatal("native launcher missing", code)
	}
}
