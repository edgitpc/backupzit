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
