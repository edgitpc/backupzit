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
	if b.Version != 3 || b.SourceUser != "source@example.test" || b.FolderName != "Test messages" {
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

func TestReadableCaptureAcceptsEquivalentNumericPropertyIDs(t *testing.T) {
	x := newFakeExchange(t)
	x.previewFailure = "compact-tags"
	b, e := x.client.CaptureReadableSample(context.Background(), "source@example.test", "source-folder", filepath.Join(t.TempDir(), "sample"), 2)
	if e != nil {
		t.Fatal(e)
	}
	p := b.Items[0].Preview
	if p.Subject == "" || p.SenderName != "Sender" || p.Read == nil || !*p.Read || p.Received == nil || !p.BodyAvailable {
		t.Fatalf("properties not mapped: %+v", p)
	}
}
func TestPreviewPropertyIdentityAndRedactedDiagnostics(t *testing.T) {
	for _, pair := range [][2]string{{"String 0x37", "String 0x0037"}, {"string 0X00000c1a", "String 0x0C1A"}, {"Integer 0xe07", "Integer 0x0E07"}, {"SystemTime 0x39", "SystemTime 0x0039"}} {
		if !samePreviewProperty(pair[0], pair[1]) {
			t.Fatal("equivalent numeric property rejected", pair)
		}
	}
	for _, bad := range []string{"String 0x38", "Integer 0x37", "String 0x0037001F", "String 0x8000", "String 0x0", "String 0x+37", "String 0x 37", "String 0x0037 extra", "String {11111111-2222-4333-8444-555555555555} Id 0x37", "String 0x0037\nSECRET-email-body", "SECRET-token"} {
		if samePreviewProperty(bad, "String 0x0037") {
			t.Fatal("different/malformed property accepted", bad)
		}
		if strings.Contains(previewPropertyShape(bad), "SECRET") || strings.Contains(previewPropertyShape(bad), "11111111") {
			t.Fatal("diagnostic exposed arbitrary property ID")
		}
	}
	x := newFakeExchange(t)
	x.previewFailure = "wrong-property"
	_, e := x.client.CaptureReadableSample(context.Background(), "source@example.test", "source-folder", filepath.Join(t.TempDir(), "sample"), 2)
	if e == nil || e.Error() != "unexpected mailbox preview property (requested=String 0x0037, returned=String 0xBEEF)" {
		t.Fatal("missing safe property diagnostic", e)
	}
}

func TestReadableBodyFallbackChecksIdentityAndVersion(t *testing.T) {
	x := newFakeExchange(t)
	x.previewFailure = "body-missing-native"
	dir := filepath.Join(t.TempDir(), "sample")
	b, e := x.client.CaptureReadableSample(context.Background(), "source@example.test", "source-folder", dir, 2)
	if e != nil {
		t.Fatal(e)
	}
	if x.bodyCalls != 2 || x.folderCreates != 0 || x.imports != 0 {
		t.Fatal("wrong body request count or mailbox mutation")
	}
	for _, it := range b.Items {
		if !it.Preview.BodyAvailable || !strings.Contains(it.Preview.Body, "Graph plain text body "+it.ID) {
			t.Fatal("missing captured fallback body")
		}
	}
	loaded, _, e := LoadBundle(dir)
	if e != nil || loaded.Items[0].Preview.Body != b.Items[0].Preview.Body {
		t.Fatal("body did not survive committed capture", e)
	}
	root := t.TempDir()
	repoDir, key := filepath.Join(root, "repo"), filepath.Join(root, "key")
	if e = InitRepository(context.Background(), repoDir, key); e != nil {
		t.Fatal(e)
	}
	saved, e := StoreSample(context.Background(), repoDir, key, dir)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Rename(dir, dir+"-offline"); e != nil {
		t.Fatal(e)
	}
	reopened, e := LoadRepositorySample(context.Background(), repoDir, key, saved.Snapshot)
	if e != nil || reopened.Manifest.Items[0].Preview.Body != b.Items[0].Preview.Body {
		t.Fatal("encrypted body round trip", e)
	}
	if x.bodyCalls != 2 {
		t.Fatal("offline repository read fetched a live body")
	}
	result, e := x.client.RestoreRepositorySelection(context.Background(), repoDir, key, saved.Snapshot, []string{"item1"}, "target@example.test", filepath.Join(root, "restore.jsonl"), nil)
	if e != nil || result.Restored != 1 || string(x.imported[0]) != string(x.payloads["item1"]) {
		t.Fatal("restore did not use original native bytes", e)
	}
}
func TestReadableBodyFallbackNeverUsesDifferentVersionOrHTML(t *testing.T) {
	x := newFakeExchange(t)
	for _, failure := range []string{"body-changed", "body-other-id", "body-html", "body-omitted", "body-no-content", "body-forbidden", "body-redirect"} {
		x.previewFailure = failure
		dir := filepath.Join(t.TempDir(), "sample")
		_, e := x.client.CaptureReadableSample(context.Background(), "source@example.test", "source-folder", dir, 2)
		if e == nil {
			t.Fatal("accepted", failure)
		}
		if strings.Contains(e.Error(), "SECRET") || strings.Contains(e.Error(), "https:") {
			t.Fatal("body error leaked data", e)
		}
		if _, e = os.Stat(filepath.Join(dir, "manifest.json")); !os.IsNotExist(e) {
			t.Fatal("bad body published a complete capture", failure)
		}
	}
	if x.folderCreates != 0 || x.imports != 0 {
		t.Fatal("body collection modified the mailbox")
	}
}
func TestReadableBodyEmptyAndTruncationRemainExplicit(t *testing.T) {
	x := newFakeExchange(t)
	for _, mode := range []string{"body-empty", "body-long"} {
		x.previewFailure = mode
		b, e := x.client.CaptureReadableSample(context.Background(), "source@example.test", "source-folder", filepath.Join(t.TempDir(), "sample"), 2)
		if e != nil {
			t.Fatal(e)
		}
		p := b.Items[0].Preview
		if !p.BodyAvailable {
			t.Fatal("available body marked missing")
		}
		if mode == "body-empty" && (p.Body != "" || p.BodyTruncated) {
			t.Fatal("empty body confused with absent/truncated body")
		}
		if mode == "body-long" && (!p.BodyTruncated || len(p.Body) != maxPreviewBody) {
			t.Fatal("long body not bounded")
		}
	}
}
func TestNativeBodyAvoidsUnnecessaryOutlookRead(t *testing.T) {
	x := newFakeExchange(t)
	if _, e := x.client.CaptureReadableSample(context.Background(), "source@example.test", "source-folder", filepath.Join(t.TempDir(), "sample"), 2); e != nil {
		t.Fatal(e)
	}
	if x.bodyCalls != 0 {
		t.Fatal("queried Outlook despite native body being available")
	}
}

func TestReadableCaptureHTMLUsesTheNativeVersion(t *testing.T) {
	x := newFakeExchange(t)
	dir := filepath.Join(t.TempDir(), "sample")
	b, e := x.client.CaptureReadableSample(context.Background(), "source@example.test", "source-folder", dir, 2)
	if e != nil {
		t.Fatal(e)
	}
	if b.Version != 3 || x.htmlCalls != 2 {
		t.Fatal("HTML capture not performed")
	}
	for _, it := range b.Items {
		if !it.Preview.HTMLAvailable || !strings.Contains(it.Preview.HTML, "<strong>Formatted message "+it.ID+"</strong>") {
			t.Fatal("original HTML missing")
		}
	}
	loaded, _, e := LoadBundle(dir)
	if e != nil || loaded.Items[0].Preview.HTML != b.Items[0].Preview.HTML {
		t.Fatal("HTML round trip", e)
	}
	b.Version = 2
	raw, _ := json.Marshal(b)
	_ = os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0600)
	if _, _, e = LoadBundle(dir); e == nil {
		t.Fatal("version-2 manifest accepted version-3 HTML")
	}
}

func TestHTMLCaptureVersionAndSizeBound(t *testing.T) {
	x := newFakeExchange(t)
	x.previewFailure = "html-changed"
	dir := filepath.Join(t.TempDir(), "sample")
	if _, e := x.client.CaptureReadableSample(context.Background(), "source@example.test", "source-folder", dir, 2); e == nil {
		t.Fatal("accepted HTML from a different native version")
	}
	if _, e := os.Stat(filepath.Join(dir, "manifest.json")); !os.IsNotExist(e) {
		t.Fatal("different-version HTML committed")
	}
	x.previewFailure = "html-long"
	b, e := x.client.CaptureReadableSample(context.Background(), "source@example.test", "source-folder", filepath.Join(t.TempDir(), "sample"), 2)
	if e != nil {
		t.Fatal(e)
	}
	if !b.Items[0].Preview.HTMLTruncated || len(b.Items[0].Preview.HTML) > maxPreviewHTML {
		t.Fatal("unbounded HTML capture")
	}
}
