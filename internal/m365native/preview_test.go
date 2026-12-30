package m365native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadableCaptureMatchesNativeVersionAndEncryptedArchive(t *testing.T) {
	x := newFakeExchange(t)
	ctx := context.Background()
	sample := filepath.Join(t.TempDir(), "sample")
	b, e := x.client.CaptureReadableSample(ctx, "source@example.test", "source-folder", sample, 2)
	if e != nil {
		t.Fatal(e)
	}
	if b.Version != 2 || b.SourceUser != "source@example.test" || b.FolderName != "Test messages" {
		t.Fatal(b)
	}
	p := b.Items[0].Preview
	if p == nil || p.Subject == "" || !p.BodyAvailable || p.BodyTruncated || p.Read == nil || !*p.Read || p.HasAttachments == nil || !*p.HasAttachments || p.Received == nil {
		t.Fatalf("preview: %+v", p)
	}
	if x.folderCreates != 0 || x.imports != 0 {
		t.Fatal("readable capture mutated tenant")
	}
	root := t.TempDir()
	dir, key := filepath.Join(root, "repo"), filepath.Join(root, "repo.key")
	if e = InitRepository(ctx, dir, key); e != nil {
		t.Fatal(e)
	}
	archived, e := StoreSample(ctx, dir, key, sample)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Rename(sample, sample+"-offline"); e != nil {
		t.Fatal(e)
	}
	reloaded, e := LoadRepositorySample(ctx, dir, key, archived.Snapshot)
	if e != nil {
		t.Fatal(e)
	}
	if reloaded.Manifest.Items[0].Preview.Body != p.Body {
		t.Fatal("encrypted preview did not round-trip")
	}
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, e error) error {
		if e == nil && !d.IsDir() {
			raw, _ := os.ReadFile(path)
			if strings.Contains(string(raw), p.Body) || strings.Contains(string(raw), p.Subject) {
				t.Error("readable mail stored in plaintext")
			}
		}
		return e
	})
}
func TestReadableCaptureRejectsUnboundVersionsAndProperties(t *testing.T) {
	x := newFakeExchange(t)
	for _, failure := range []string{"changed", "wrong-property"} {
		x.previewFailure = failure
		dir := filepath.Join(t.TempDir(), "sample")
		if _, e := x.client.CaptureReadableSample(context.Background(), "source@example.test", "source-folder", dir, 2); e == nil {
			t.Fatal("accepted", failure)
		}
		if _, e := os.Stat(filepath.Join(dir, "manifest.json")); !os.IsNotExist(e) {
			t.Fatal("failed catalog committed")
		}
	}
	x.previewFailure = ""
	x.exportFailure = "changed"
	if _, e := x.client.CaptureReadableSample(context.Background(), "source@example.test", "source-folder", filepath.Join(t.TempDir(), "sample"), 2); e == nil {
		t.Fatal("accepted native payload with a different changeKey")
	}
}
func TestReadablePreviewBoundsAndManifestValidation(t *testing.T) {
	x := newFakeExchange(t)
	x.previewFailure = "long-body"
	dir := filepath.Join(t.TempDir(), "sample")
	b, e := x.client.CaptureReadableSample(context.Background(), "source@example.test", "source-folder", dir, 2)
	if e != nil {
		t.Fatal(e)
	}
	if !b.Items[0].Preview.BodyTruncated || len(b.Items[0].Preview.Body) != maxPreviewBody {
		t.Fatal("preview not explicitly bounded")
	}
	b.Items[0].Preview.BodyAvailable = false
	raw, _ := json.Marshal(b)
	_ = os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0600)
	if _, _, e = LoadBundle(dir); e == nil {
		t.Fatal("inconsistent preview state accepted")
	}
}
func TestNativeSelectedRestoreIsPinnedAndJournaled(t *testing.T) {
	x, dir, key, sample := nativeRepositoryFixture(t)
	ctx := context.Background()
	saved, e := StoreSample(ctx, dir, key, sample)
	if e != nil {
		t.Fatal(e)
	}
	for _, ids := range [][]string{nil, {"missing"}, {"item1", "item1"}} {
		if _, e = x.client.RestoreRepositorySelection(ctx, dir, key, saved.Snapshot, ids, "target@example.test", filepath.Join(t.TempDir(), "unused.jsonl"), nil); e == nil {
			t.Fatal("invalid selection accepted")
		}
	}
	if _, e = x.client.RestoreRepositorySelection(ctx, dir, key, "latest", []string{"item1"}, "target@example.test", filepath.Join(t.TempDir(), "unused.jsonl"), nil); e == nil {
		t.Fatal("latest accepted for write")
	}
	if x.folderCreates != 0 || x.imports != 0 {
		t.Fatal("invalid selection reached tenant")
	}
	journal := filepath.Join(t.TempDir(), "selected.jsonl")
	var phases []string
	result, e := x.client.RestoreRepositorySelection(ctx, dir, key, saved.Snapshot, []string{"item2"}, "target@example.test", journal, func(ev RestoreProgress) { phases = append(phases, ev.Phase) })
	if e != nil || result.Restored != 1 || x.imports != 1 || string(x.imported[0]) != string(x.payloads["item2"]) {
		t.Fatal(result, e)
	}
	raw, _ := os.ReadFile(journal)
	if !strings.Contains(string(raw), saved.Snapshot) || !strings.Contains(string(raw), `"sourceId":"item2"`) || strings.Contains(string(raw), `"sourceId":"item1"`) {
		t.Fatal("journal did not bind selected item and snapshot")
	}
	if strings.Join(phases, ",") != "creating-folder,folder-created,importing,imported,complete" {
		t.Fatal(phases)
	}
}
