package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/max-zit/backupzit/internal/m365native"
)

func TestLabRestoreRequiresExplicitApply(t *testing.T) {
	var out bytes.Buffer
	if e := run([]string{"restore", "--dir", "/does-not-exist", "--destination", "target@example.test"}, &out); e == nil || !strings.Contains(e.Error(), "--apply") {
		t.Fatal("restore did not require explicit apply", e)
	}
}
func TestLabPlanIsOffline(t *testing.T) {
	dir := t.TempDir()
	data := []byte("opaque sample data")
	sum := sha256.Sum256(data)
	b := m365native.Bundle{Version: 1, Tenant: "11111111-2222-4333-8444-555555555555", Application: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", SourceMailbox: "MBX:test", SourceFolder: "inbox", Captured: time.Now(), Items: []m365native.StoredItem{{ID: "one", ChangeKey: "one-key", Type: "IPM.Note", File: "01.fts", Bytes: len(data), SHA256: hex.EncodeToString(sum[:])}}}
	raw, _ := json.Marshal(b)
	if e := os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(dir, "01.fts"), data, 0600); e != nil {
		t.Fatal(e)
	}
	t.Setenv("BACKUPZIT_LAB_TENANT", "")
	t.Setenv("BACKUPZIT_LAB_APPLICATION", "")
	var out bytes.Buffer
	if e := run([]string{"plan", "--dir", dir, "--destination", "target@example.test"}, &out); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(out.String(), `"liveCalls": 0`) || !strings.Contains(out.String(), `"items": 1`) {
		t.Fatal(out.String())
	}
}

func TestLabEncryptedRepositoryCommandsAreOffline(t *testing.T) {
	root := t.TempDir()
	dir, key, sample := filepath.Join(root, "repository"), filepath.Join(root, "repository.key"), filepath.Join(root, "sample")
	if e := os.Mkdir(sample, 0700); e != nil {
		t.Fatal(e)
	}
	data := []byte("opaque repository fixture")
	sum := sha256.Sum256(data)
	b := m365native.Bundle{Version: 1, Tenant: "11111111-2222-4333-8444-555555555555", Application: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", SourceMailbox: "MBX:test", SourceFolder: "inbox", Captured: time.Now(), Items: []m365native.StoredItem{{ID: "one", ChangeKey: "one-key", Type: "IPM.Note", File: "01.fts", Bytes: len(data), SHA256: hex.EncodeToString(sum[:])}}}
	raw, _ := json.Marshal(b)
	if e := os.WriteFile(filepath.Join(sample, "manifest.json"), raw, 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(sample, "01.fts"), data, 0600); e != nil {
		t.Fatal(e)
	}
	t.Setenv("BACKUPZIT_LAB_TENANT", "")
	t.Setenv("BACKUPZIT_LAB_APPLICATION", "")
	invoke := func(args ...string) map[string]any {
		t.Helper()
		var out bytes.Buffer
		if e := run(args, &out); e != nil {
			t.Fatalf("%s: %v", args[0], e)
		}
		var v map[string]any
		if e := json.Unmarshal(out.Bytes(), &v); e != nil {
			t.Fatal(out.String(), e)
		}
		return v
	}
	init := invoke("repo-init", "--repo", dir, "--key-file", key)
	if init["encrypted"] != true || init["liveCalls"] != float64(0) {
		t.Fatal(init)
	}
	stored := invoke("repo-store", "--repo", dir, "--key-file", key, "--dir", sample)
	snapshot, ok := stored["snapshot"].(string)
	if !ok || len(snapshot) != 64 || stored["items"] != float64(1) {
		t.Fatal(stored)
	}
	if e := os.Rename(sample, sample+"-held"); e != nil {
		t.Fatal(e)
	}
	verified := invoke("repo-verify", "--repo", dir, "--key-file", key, "--snapshot", snapshot)
	if verified["items"] != float64(1) || verified["verifiedBytes"] != float64(len(data)) || verified["liveCalls"] != float64(0) {
		t.Fatal(verified)
	}
	plan := invoke("plan", "--repo", dir, "--key-file", key, "--snapshot", snapshot, "--destination", "target@example.test")
	if plan["snapshot"] != snapshot || plan["encryptedRepository"] != true || plan["liveCalls"] != float64(0) {
		t.Fatal(plan)
	}
	var out bytes.Buffer
	if e := run([]string{"plan", "--repo", dir, "--key-file", key, "--dir", sample, "--destination", "target@example.test"}, &out); e == nil {
		t.Fatal("ambiguous restore source accepted")
	}
}
