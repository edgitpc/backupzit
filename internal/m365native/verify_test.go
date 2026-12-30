package m365native

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func verificationFixture(t *testing.T) (*fakeExchange, string, string, string, string) {
	t.Helper()
	x := newFakeExchange(t)
	root := t.TempDir()
	sample := filepath.Join(root, "sample")
	if _, e := x.client.CaptureReadableSample(context.Background(), "source@example.test", "source-folder", sample, 2); e != nil {
		t.Fatal(e)
	}
	dir, key := filepath.Join(root, "repo"), filepath.Join(root, "key")
	if e := InitRepository(context.Background(), dir, key); e != nil {
		t.Fatal(e)
	}
	archived, e := StoreSample(context.Background(), dir, key, sample)
	if e != nil {
		t.Fatal(e)
	}
	journal := filepath.Join(root, "restore.jsonl")
	if _, e = x.client.RestoreRepositorySelection(context.Background(), dir, key, archived.Snapshot, []string{"item1"}, "target@example.test", journal, nil); e != nil {
		t.Fatal(e)
	}
	return x, dir, key, archived.Snapshot, journal
}
func TestFileAttachmentVerificationReadOnlyAndSnapshotBound(t *testing.T) {
	x, dir, key, snapshot, journal := verificationFixture(t)
	imports, folders := x.imports, x.folderCreates
	report, e := x.client.VerifyRepositoryAttachments(context.Background(), dir, key, snapshot, journal)
	if e != nil || !report.Match || report.Messages != 1 || report.Files != 1 || report.RegularFiles != 1 || report.Bytes == 0 || report.Algorithm != "SHA-256" || !report.ReadOnly {
		t.Fatal(report, e)
	}
	if x.imports != imports || x.folderCreates != folders {
		t.Fatal("verification modified Microsoft 365")
	}
	if _, e = x.client.VerifyRepositoryAttachments(context.Background(), dir, key, "latest", journal); e == nil {
		t.Fatal("unbound snapshot accepted")
	}
	raw, _ := os.ReadFile(journal)
	changed := strings.ReplaceAll(string(raw), snapshot, strings.Repeat("a", 64))
	bad := filepath.Join(t.TempDir(), "changed.jsonl")
	_ = os.WriteFile(bad, []byte(changed), 0600)
	if _, e = x.client.VerifyRepositoryAttachments(context.Background(), dir, key, snapshot, bad); e == nil {
		t.Fatal("wrong journal snapshot accepted")
	}
}
func TestFileAttachmentVerificationRejectsIncompleteEvidence(t *testing.T) {
	x, dir, key, snapshot, journal := verificationFixture(t)
	for _, failure := range []string{"changed-bytes", "no-files", "unsupported", "missing-bytes", "next-page", "source-changed", "stale-source", "missing-target"} {
		x.verificationFailure = failure
		x.sourceVersionReads = 0
		report, e := x.client.VerifyRepositoryAttachments(context.Background(), dir, key, snapshot, journal)
		if e == nil || report.Match {
			t.Fatal("false verification", failure, report, e)
		}
		if strings.Contains(e.Error(), "SECRET") || strings.Contains(e.Error(), "https:") {
			t.Fatal("verification exposed attachment/continuation data")
		}
	}
}
func TestVerificationRejectsUncertainJournal(t *testing.T) {
	x, dir, key, snapshot, journal := verificationFixture(t)
	raw, _ := os.ReadFile(journal)
	for _, suffix := range []string{"stopped-inspect-destination", "importing"} {
		bad := filepath.Join(t.TempDir(), "bad.jsonl")
		data := strings.ReplaceAll(string(raw), `"phase":"complete"`, `"phase":"`+suffix+`"`)
		_ = os.WriteFile(bad, []byte(data), 0600)
		if report, e := x.client.VerifyRepositoryAttachments(context.Background(), dir, key, snapshot, bad); e == nil || report.Match {
			t.Fatal("uncertain journal verified")
		}
	}
}
