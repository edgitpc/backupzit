package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestNativeProfileRefusesTraversalPublicFilesAndWrongIdentity(t *testing.T) {
	previous := nativeProfilesDirectory
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	nativeProfilesDirectory = func() string { return dir }
	defer func() { nativeProfilesDirectory = previous }()
	if _, e := nativeM365Client("../outside", "tenant", "app"); e == nil {
		t.Fatal("profile traversal accepted")
	}
	raw, _ := json.Marshal(nativeProfile{Version: 1, Tenant: "tenant-one", Application: "app-one", Certificate: "/missing-cert", PrivateKey: "/missing-key"})
	file := filepath.Join(dir, "test.json")
	os.WriteFile(file, raw, 0644)
	if _, e := nativeM365Client("test", "tenant-one", "app-one"); e == nil {
		t.Fatal("public profile accepted")
	}
	os.Chmod(file, 0600)
	if _, e := nativeM365Client("test", "tenant-two", "app-one"); e == nil {
		t.Fatal("wrong tenant accepted")
	}
	if _, e := nativeM365Client("test", "tenant-one", "app-two"); e == nil {
		t.Fatal("wrong application accepted")
	}
	os.Remove(file)
	os.Symlink(filepath.Join(dir, "other.json"), file)
	if _, e := nativeM365Client("test", "tenant-one", "app-one"); e == nil {
		t.Fatal("symlink profile accepted")
	}
}
