package m365native

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/max-zit/backupzit/internal/backend"
	"github.com/max-zit/backupzit/internal/repo"
	"github.com/restic/chunker"
)

const nativeRepositoryMarker = "m365-native-lab.json"
const nativeSnapshotTag = "m365-native-mail-v1"
const nativeSnapshotRoot = "m365-native-mail-v1"

type repositoryMarker struct {
	Version      int    `json:"version"`
	RepositoryID string `json:"repositoryId"`
}

// repositoryPaths requires existing parents and resolves their symlinks before
// checking containment. A key must never be stored inside the repository that
// it unlocks. The repository and key themselves may not be symlinks.
func repositoryPaths(dir, keyFile string) (string, string, error) {
	resolve := func(p string) (string, error) {
		if !filepath.IsAbs(p) {
			return "", errors.New("repository and key paths must be absolute")
		}
		clean := filepath.Clean(p)
		parent, e := filepath.EvalSymlinks(filepath.Dir(clean))
		if e != nil {
			return "", errors.New("repository and key parent directories must exist")
		}
		return filepath.Join(parent, filepath.Base(clean)), nil
	}
	dir, e := resolve(dir)
	if e != nil {
		return "", "", e
	}
	keyFile, e = resolve(keyFile)
	if e != nil {
		return "", "", e
	}
	rel, e := filepath.Rel(dir, keyFile)
	if e != nil || rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return "", "", errors.New("repository key must be outside the repository")
	}
	return dir, keyFile, nil
}

// InitRepository creates a NEW dedicated local test repository and a NEW random
// recovery-key file. It cannot adopt or reinitialize an existing repository.
// This uses the existing BackupZit encryption and key format without changes.
func InitRepository(ctx context.Context, dir, keyFile string) error {
	dir, keyFile, e := repositoryPaths(dir, keyFile)
	if e != nil {
		return e
	}
	if _, e = os.Lstat(keyFile); !os.IsNotExist(e) {
		return errors.New("key file already exists or cannot be checked")
	}
	if e = os.Mkdir(dir, 0700); e != nil {
		return errors.New("repository directory must not already exist")
	}
	var secret [32]byte
	if _, e = rand.Read(secret[:]); e != nil {
		return errors.New("cannot generate repository recovery key")
	}
	defer clear(secret[:])
	key := hex.EncodeToString(secret[:])
	f, e := os.OpenFile(keyFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return errors.New("cannot create new private recovery-key file")
	}
	_, e = f.WriteString(key + "\n")
	if e == nil {
		e = f.Sync()
	}
	closeErr := f.Close()
	if e != nil || closeErr != nil {
		return errors.New("cannot persist repository recovery key; retain files for inspection")
	}
	be, e := backend.OpenLocal(dir)
	if e != nil {
		return errors.New("cannot open new repository directory")
	}
	r, e := repo.Init(ctx, be, repo.Password(key))
	if e != nil {
		_ = be.Close()
		return e
	}
	defer r.Close()
	marker, _ := json.Marshal(repositoryMarker{Version: 1, RepositoryID: r.Config().ID})
	if e = be.Save(ctx, nativeRepositoryMarker, marker); e != nil {
		return errors.New("cannot mark dedicated test repository; retain files for inspection")
	}
	return nil
}

func openNativeRepository(ctx context.Context, dir, keyFile string) (*repo.Repository, error) {
	dir, keyFile, e := repositoryPaths(dir, keyFile)
	if e != nil {
		return nil, e
	}
	st, e := os.Lstat(dir)
	if e != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("repository must be an existing real directory")
	}
	be, e := backend.OpenLocal(dir)
	if e != nil {
		return nil, e
	}
	fail := func(e error) (*repo.Repository, error) { _ = be.Close(); return nil, e }
	raw, e := backend.LoadMax(ctx, be, nativeRepositoryMarker, 4096)
	if e != nil {
		return fail(errors.New("not a dedicated native-mail test repository; existing repositories are not adopted"))
	}
	var marker repositoryMarker
	if json.Unmarshal(raw, &marker) != nil || marker.Version != 1 || marker.RepositoryID == "" {
		return fail(errors.New("invalid native-mail repository marker"))
	}
	st, e = os.Lstat(keyFile)
	if e != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 {
		return fail(errors.New("repository key must be a private regular file (chmod 600)"))
	}
	secret, e := readPrivateFile(keyFile, 128)
	if e != nil {
		return fail(errors.New("cannot read repository key"))
	}
	defer clear(secret)
	key := strings.TrimSpace(string(secret))
	decoded, e := hex.DecodeString(key)
	if e != nil || len(decoded) != 32 {
		return fail(errors.New("invalid native-mail repository key file"))
	}
	clear(decoded)
	r, e := repo.Open(ctx, be, repo.Password(key))
	if e != nil {
		return fail(e)
	}
	if r.Config().Encryption != repo.EncryptionAES256GCM || r.Config().ID != marker.RepositoryID {
		_ = r.Close()
		return nil, errors.New("repository encryption or identity does not match the test marker")
	}
	return r, nil
}

type ArchiveResult struct {
	Snapshot     string `json:"snapshot"`
	Items        int    `json:"items"`
	PayloadBytes uint64 `json:"payloadBytes"`
	NewBlobs     int    `json:"newBlobs"`
	ReusedBlobs  int    `json:"reusedBlobs"`
	NewBytes     uint64 `json:"newBytes"`
	StoredBytes  uint64 `json:"storedBytes"`
	Encrypted    bool   `json:"encrypted"`
}

// StoreSample validates first, then stores content-defined chunks using the
// repository's existing compression, encryption, deduplication and locking.
func StoreSample(ctx context.Context, dir, keyFile, sampleDir string) (ArchiveResult, error) {
	b, payloads, e := LoadBundle(sampleDir)
	if e != nil {
		return ArchiveResult{}, e
	}
	r, e := openNativeRepository(ctx, dir, keyFile)
	if e != nil {
		return ArchiveResult{}, e
	}
	defer r.Close()
	lock, e := r.Lock(ctx, true, 0)
	if e != nil {
		return ArchiveResult{}, e
	}
	defer lock.Unlock()
	return storeRepositoryBundle(ctx, r, b, payloads)
}
func storeRepositoryBundle(ctx context.Context, r *repo.Repository, b *Bundle, payloads [][]byte) (ArchiveResult, error) {
	var out ArchiveResult
	if r.Config().Encryption != repo.EncryptionAES256GCM {
		return out, errors.New("native-mail samples require an encrypted repository")
	}
	before := r.Stats()
	start := time.Now()
	inner := &repo.Tree{}
	store := func(name string, raw []byte) error {
		node := repo.Node{Name: name, Type: repo.NodeFile, Mode: 0600, ModTime: b.Captured, Size: uint64(len(raw))}
		ch := chunker.New(bytes.NewReader(raw), r.ChunkerPolynomial())
		buf := make([]byte, chunker.MaxSize)
		for {
			piece, e := ch.Next(buf)
			if errors.Is(e, io.EOF) {
				break
			}
			if e != nil {
				return e
			}
			id, _, e := r.SaveBlob(ctx, repo.DataBlob, piece.Data)
			if e != nil {
				return e
			}
			node.Content = append(node.Content, id)
		}
		inner.Nodes = append(inner.Nodes, node)
		return nil
	}
	manifest, e := json.MarshalIndent(b, "", "  ")
	if e != nil {
		return out, e
	}
	if e = store("manifest.json", manifest); e != nil {
		return out, e
	}
	for i, data := range payloads {
		if e = store(b.Items[i].File, data); e != nil {
			return out, e
		}
		out.PayloadBytes += uint64(len(data))
	}
	inner.Sort()
	innerID, e := r.SaveTree(ctx, inner)
	if e != nil {
		return out, e
	}
	treeID, e := r.SaveTree(ctx, &repo.Tree{Nodes: []repo.Node{{Name: nativeSnapshotRoot, Type: repo.NodeDir, Mode: 0700, ModTime: b.Captured, Subtree: &innerID}}})
	if e != nil {
		return out, e
	}
	// No snapshot becomes visible until every referenced pack and index is durable.
	if e = r.Flush(ctx); e != nil {
		return out, e
	}
	st := r.Stats()
	sn := &repo.Snapshot{Time: time.Now().UTC(), Hostname: "native-mail-lab", Paths: []string{"/" + nativeSnapshotRoot}, Tags: []string{nativeSnapshotTag}, Tree: treeID, ProgramVersion: "m365-native-repository-lab-v1",
		Stats: repo.SnapshotStats{Files: uint64(len(b.Items) + 1), Dirs: 1, Bytes: out.PayloadBytes + uint64(len(manifest)), BytesRead: out.PayloadBytes + uint64(len(manifest)), BytesAdded: st.RawBytes - before.RawBytes, BytesStored: st.StoredBytes - before.StoredBytes, Duration: time.Since(start)}}
	id, e := r.SaveSnapshot(ctx, sn)
	if e != nil {
		return out, e
	}
	out.Snapshot, out.Items, out.Encrypted = id.String(), len(b.Items), true
	out.NewBlobs, out.ReusedBlobs = st.NewBlobs-before.NewBlobs, st.DupBlobs-before.DupBlobs
	out.NewBytes, out.StoredBytes = st.RawBytes-before.RawBytes, st.StoredBytes-before.StoredBytes
	return out, nil
}

type RepositorySample struct {
	Snapshot string  `json:"snapshot"`
	Manifest *Bundle `json:"manifest"`
	payloads [][]byte
}

// Bound indexed raw/stored lengths before loading a blob. The repository still
// performs its own authentication, decompression bounds and content verification.
func nativeBlobBound(r *repo.Repository, kind repo.BlobType, id repo.ID, limit uint64) error {
	loc, ok := r.Index().Lookup(repo.BlobHandle{Type: kind, ID: id})
	if !ok || uint64(loc.Raw) > limit || uint64(loc.Length) > limit+4096 {
		return errors.New("repository blob is missing or exceeds native-mail bounds")
	}
	return nil
}

func readRepositorySample(ctx context.Context, r *repo.Repository, ref string) (*RepositorySample, error) {
	sn, e := r.LoadSnapshot(ctx, ref)
	if e != nil {
		return nil, e
	}
	if !slices.Contains(sn.Tags, nativeSnapshotTag) {
		return nil, errors.New("snapshot is not a versioned native-mail capture")
	}
	if e = nativeBlobBound(r, repo.TreeBlob, sn.Tree, 4<<20); e != nil {
		return nil, e
	}
	root, e := r.LoadTree(ctx, sn.Tree)
	if e != nil {
		return nil, e
	}
	if len(root.Nodes) != 1 || root.Nodes[0].Name != nativeSnapshotRoot || root.Nodes[0].Type != repo.NodeDir || root.Nodes[0].Subtree == nil {
		return nil, errors.New("invalid native-mail snapshot root")
	}
	if e = nativeBlobBound(r, repo.TreeBlob, *root.Nodes[0].Subtree, 4<<20); e != nil {
		return nil, e
	}
	tree, e := r.LoadTree(ctx, *root.Nodes[0].Subtree)
	if e != nil {
		return nil, e
	}
	if len(tree.Nodes) < 2 || len(tree.Nodes) > MaxSample+1 {
		return nil, errors.New("invalid native-mail snapshot file count")
	}
	files := map[string]repo.Node{}
	for _, n := range tree.Nodes {
		if n.Type != repo.NodeFile || n.Size > maxResponse || n.Size == 0 || len(n.Content) == 0 || len(n.Content) > 1024 {
			return nil, errors.New("invalid native-mail snapshot file")
		}
		if _, ok := files[n.Name]; ok {
			return nil, errors.New("duplicate native-mail snapshot file")
		}
		files[n.Name] = n
	}
	b, payloads, e := loadBundle(func(name string, limit int64) ([]byte, error) {
		n, ok := files[name]
		if !ok || n.Size > uint64(limit) {
			return nil, errors.New("snapshot file missing or exceeds capture bounds")
		}
		var raw []byte
		for _, id := range n.Content {
			if e = nativeBlobBound(r, repo.DataBlob, id, n.Size-uint64(len(raw))); e != nil {
				return nil, e
			}
			data, e := r.LoadBlob(ctx, repo.DataBlob, id)
			if e != nil {
				return nil, e
			}
			if len(data) > int(n.Size)-len(raw) {
				return nil, errors.New("snapshot file exceeds its declared size")
			}
			raw = append(raw, data...)
		}
		if uint64(len(raw)) != n.Size {
			return nil, errors.New("snapshot file is truncated")
		}
		return raw, nil
	})
	if e != nil {
		return nil, e
	}
	if len(files) != len(b.Items)+1 {
		return nil, errors.New("native-mail snapshot contains unexpected files")
	}
	return &RepositorySample{Snapshot: sn.ID.String(), Manifest: b, payloads: payloads}, nil
}

// LoadRepositorySample reads and verifies the entire selected snapshot under a
// shared repository lock. Decrypted payloads stay in memory, never temp files.
func LoadRepositorySample(ctx context.Context, dir, keyFile, ref string) (*RepositorySample, error) {
	if ref == "" {
		return nil, errors.New("select a snapshot ID or latest")
	}
	r, e := openNativeRepository(ctx, dir, keyFile)
	if e != nil {
		return nil, e
	}
	defer r.Close()
	lock, e := r.Lock(ctx, false, 0)
	if e != nil {
		return nil, e
	}
	defer lock.Unlock()
	return readRepositorySample(ctx, r, ref)
}

type NativeSnapshot struct {
	ID    string    `json:"snapshot"`
	Time  time.Time `json:"time"`
	Files uint64    `json:"files"`
	Bytes uint64    `json:"bytes"`
}

func ListRepositorySnapshots(ctx context.Context, dir, keyFile string) ([]NativeSnapshot, error) {
	r, e := openNativeRepository(ctx, dir, keyFile)
	if e != nil {
		return nil, e
	}
	defer r.Close()
	lock, e := r.Lock(ctx, false, 0)
	if e != nil {
		return nil, e
	}
	defer lock.Unlock()
	sns, e := r.ListSnapshots(ctx)
	if e != nil {
		return nil, e
	}
	out := make([]NativeSnapshot, 0, len(sns))
	for _, sn := range sns {
		if slices.Contains(sn.Tags, collectionTag) || slices.Contains(sn.Tags, collectionWorkingTag) {
			continue
		}
		if !slices.Contains(sn.Tags, nativeSnapshotTag) {
			return nil, errors.New("dedicated test repository contains a foreign snapshot")
		}
		out = append(out, NativeSnapshot{ID: sn.ID.String(), Time: sn.Time, Files: sn.Stats.Files, Bytes: sn.Stats.Bytes})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	return out, nil
}

// RestoreRepository pins a FULL snapshot ID; latest is only for offline review.
// All repository reads finish before the first Microsoft request or mailbox write.
func (c *Client) RestoreRepository(ctx context.Context, dir, keyFile, ref, destination, journalPath string) (RestoreResult, error) {
	id, e := repo.ParseID(ref)
	if e != nil || id.String() != ref {
		return RestoreResult{}, errors.New("repository restore requires the full snapshot ID from the reviewed plan")
	}
	sample, e := LoadRepositorySample(ctx, dir, keyFile, ref)
	if e != nil {
		return RestoreResult{}, e
	}
	return c.restoreBundleProgress(ctx, sample.Manifest, sample.payloads, destination, journalPath, ref, nil)
}
