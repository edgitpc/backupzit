package m365native

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/max-zit/backupzit/internal/backend"
	"github.com/max-zit/backupzit/internal/repo"
)

func nativeRepositoryFixture(t *testing.T) (*fakeExchange, string, string, string) {
	t.Helper()
	x := newFakeExchange(t)
	sample := capture(t, x)
	root := t.TempDir()
	dir, key := filepath.Join(root, "repository"), filepath.Join(root, "recovery.key")
	if e := InitRepository(context.Background(), dir, key); e != nil {
		t.Fatal(e)
	}
	return x, dir, key, sample
}

func TestNativeRepositoryEncryptedRoundTripAndDedup(t *testing.T) {
	x, dir, key, sample := nativeRepositoryFixture(t)
	ctx := context.Background()
	calls := x.tokenCalls
	first, e := StoreSample(ctx, dir, key, sample)
	if e != nil || first.Items != 2 || first.NewBlobs == 0 || !first.Encrypted {
		t.Fatalf("store: %+v %v", first, e)
	}
	second, e := StoreSample(ctx, dir, key, sample)
	if e != nil || second.NewBlobs != 0 || second.NewBytes != 0 || second.ReusedBlobs == 0 || second.Snapshot == first.Snapshot {
		t.Fatalf("dedup: %+v %v", second, e)
	}
	sns, e := ListRepositorySnapshots(ctx, dir, key)
	if e != nil || len(sns) != 2 {
		t.Fatal(sns, e)
	}
	// The capture no longer exists at its original path: read/restore must use
	// the encrypted snapshot, not fall back to the loose FTS files.
	if e = os.Rename(sample, sample+"-held"); e != nil {
		t.Fatal(e)
	}
	restored, e := LoadRepositorySample(ctx, dir, key, first.Snapshot)
	if e != nil || restored.Manifest.SourceMailbox != sourceBox || len(restored.payloads) != 2 {
		t.Fatal("snapshot read", e)
	}
	for i, it := range restored.Manifest.Items {
		if !bytes.Equal(restored.payloads[i], x.payloads[it.ID]) {
			t.Fatal("stored bytes changed")
		}
	}
	if x.tokenCalls != calls || x.imports != 0 || x.folderCreates != 0 {
		t.Fatal("repository operations contacted or changed Microsoft")
	}
	// The on-disk repository must not contain plaintext mail or mailbox IDs.
	if e = filepath.WalkDir(dir, func(path string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.IsDir() {
			return nil
		}
		b, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		if bytes.Contains(b, []byte(sourceBox)) {
			t.Error("plaintext mailbox metadata in repository")
		}
		for _, p := range x.payloads {
			if bytes.Contains(b, p) {
				t.Error("plaintext mail in repository")
			}
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	keyBytes, _ := os.ReadFile(key)
	st, _ := os.Stat(key)
	if len(strings.TrimSpace(string(keyBytes))) != 64 || st.Mode().Perm() != 0600 {
		t.Fatal("recovery key is not private/generated")
	}
	result, e := x.client.RestoreRepository(ctx, dir, key, first.Snapshot, "target@example.test", filepath.Join(t.TempDir(), "restore.jsonl"))
	if e != nil || result.Restored != 2 || x.imports != 2 {
		t.Fatalf("restore from encrypted repository: %+v %v", result, e)
	}
	if _, e = x.client.RestoreRepository(ctx, dir, key, "latest", "target@example.test", filepath.Join(t.TempDir(), "latest.jsonl")); e == nil {
		t.Fatal("unreviewed latest accepted for a mailbox write")
	}
}

func TestNativeRepositoryInitAndKeyGuards(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dir, key := filepath.Join(root, "repo"), filepath.Join(root, "recovery.key")
	if e := InitRepository(ctx, dir, key); e != nil {
		t.Fatal(e)
	}
	before, _ := os.ReadFile(filepath.Join(dir, "config"))
	if e := InitRepository(ctx, dir, key); e == nil {
		t.Fatal("existing repository/key reinitialized")
	}
	after, _ := os.ReadFile(filepath.Join(dir, "config"))
	if !bytes.Equal(before, after) {
		t.Fatal("existing repository configuration changed")
	}
	if _, e := openNativeRepository(ctx, dir, filepath.Join(dir, "key")); e == nil {
		t.Fatal("key inside repository accepted")
	}
	linked := filepath.Join(root, "repo-link")
	if e := os.Symlink(dir, linked); e != nil {
		t.Fatal(e)
	}
	if _, e := openNativeRepository(ctx, linked, key); e == nil {
		t.Fatal("symlink repository accepted")
	}
	parentLink := filepath.Join(root, "repo-parent-link")
	if e := os.Symlink(dir, parentLink); e != nil {
		t.Fatal(e)
	}
	if _, _, e := repositoryPaths(dir, filepath.Join(parentLink, "nested.key")); e == nil {
		t.Fatal("key containment bypass through parent symlink")
	}
	wrong := filepath.Join(root, "wrong.key")
	if e := os.WriteFile(wrong, []byte(strings.Repeat("0", 64)), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := openNativeRepository(ctx, dir, wrong); e == nil {
		t.Fatal("wrong key accepted")
	}
	_ = os.Chmod(key, 0644)
	if _, e := openNativeRepository(ctx, dir, key); e == nil {
		t.Fatal("public key file accepted")
	}
	_ = os.Chmod(key, 0600)
	markerPath := filepath.Join(dir, nativeRepositoryMarker)
	b, _ := os.ReadFile(markerPath)
	var m repositoryMarker
	_ = json.Unmarshal(b, &m)
	m.RepositoryID = "other"
	b, _ = json.Marshal(m)
	_ = os.WriteFile(markerPath, b, 0600)
	if _, e := openNativeRepository(ctx, dir, key); e == nil {
		t.Fatal("marker identity mismatch accepted")
	}
}

func TestNativeRepositoryDoesNotAdoptExistingRepository(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dir, key := filepath.Join(root, "existing"), filepath.Join(root, "recovery.key")
	be, e := backend.OpenLocal(dir)
	if e != nil {
		t.Fatal(e)
	}
	r, e := repo.Init(ctx, be, repo.Password("existing-repository-password"))
	if e != nil {
		t.Fatal(e)
	}
	_ = r.Close()
	_ = os.WriteFile(key, []byte(strings.Repeat("1", 64)), 0600)
	if _, e := openNativeRepository(ctx, dir, key); e == nil {
		t.Fatal("ordinary repository adopted")
	}
	if _, e := os.Stat(filepath.Join(dir, nativeRepositoryMarker)); !os.IsNotExist(e) {
		t.Fatal("existing repository was marked")
	}
}

type failedArchiveBackend struct {
	backend.Backend
	fail bool
}

func (b *failedArchiveBackend) Save(ctx context.Context, name string, data []byte) error {
	if b.fail && strings.HasPrefix(name, "data/") {
		return errors.New("test pack upload failure")
	}
	return b.Backend.Save(ctx, name, data)
}

func TestNativeRepositoryFailedPackPublishesNoSnapshot(t *testing.T) {
	x := newFakeExchange(t)
	sample := capture(t, x)
	b, payloads, e := LoadBundle(sample)
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	local, e := backend.OpenLocal(filepath.Join(t.TempDir(), "repository"))
	if e != nil {
		t.Fatal(e)
	}
	be := &failedArchiveBackend{Backend: local}
	r, e := repo.Init(ctx, be, repo.Password("test-only-key"))
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	lock, e := r.Lock(ctx, true, 0)
	if e != nil {
		t.Fatal(e)
	}
	defer lock.Unlock()
	be.fail = true
	if _, e := storeRepositoryBundle(ctx, r, b, payloads); e == nil {
		t.Fatal("pack failure reported success")
	}
	files, e := local.List(ctx, "snapshots")
	if e != nil && !errors.Is(e, backend.ErrNotFound) {
		t.Fatal(e)
	}
	if len(files) != 0 {
		t.Fatal("failed pack published a restore point")
	}
}

func TestNativeRepositoryCorruptionStopsBeforeTenantWrite(t *testing.T) {
	x, dir, key, sample := nativeRepositoryFixture(t)
	ctx := context.Background()
	saved, e := StoreSample(ctx, dir, key, sample)
	if e != nil {
		t.Fatal(e)
	}
	// Damage a pack after the successful archive. Repository authentication or
	// snapshot verification must fail before any Microsoft call is made.
	damaged := false
	_ = filepath.WalkDir(filepath.Join(dir, "data"), func(path string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.IsDir() || damaged {
			return nil
		}
		raw, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		raw[len(raw)/2] ^= 1
		damaged = true
		return os.WriteFile(path, raw, 0600)
	})
	if !damaged {
		t.Fatal("no pack to damage")
	}
	calls := x.tokenCalls
	if _, e := x.client.RestoreRepository(ctx, dir, key, saved.Snapshot, "target@example.test", filepath.Join(t.TempDir(), "restore.jsonl")); e == nil {
		t.Fatal("damaged repository restored")
	}
	if x.tokenCalls != calls || x.imports != 0 || x.folderCreates != 0 {
		t.Fatal("corruption reached tenant write")
	}
}
