package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestDiscoveryProfilePrivacyAndReadOnlyFlags(t *testing.T) {
	dir := t.TempDir()
	if e := os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(dir, "profile.json")
	raw := []byte(`{"version":1,"tenant":"tenant","application":"application","certificate":"/private/cert.pem","privateKey":"/private/key.pem"}`)
	if e := os.WriteFile(path, raw, 0600); e != nil {
		t.Fatal(e)
	}
	cfg, e := readDiscoveryProfile(path)
	if e != nil || cfg.CertificateFile != "/private/cert.pem" {
		t.Fatal(cfg, e)
	}
	if e = os.Chmod(path, 0644); e != nil {
		t.Fatal(e)
	}
	if _, e = readDiscoveryProfile(path); e == nil {
		t.Fatal("public profile accepted")
	}
	_ = os.Chmod(path, 0600)
	link := filepath.Join(dir, "link.json")
	if e = os.Symlink(path, link); e != nil {
		t.Fatal(e)
	}
	if _, e = readDiscoveryProfile(link); e == nil {
		t.Fatal("symlink profile accepted")
	}
	for _, args := range [][]string{{"--apply"}, {"--repo", "/private/repository"}, {"--job", "missing.json"}, {"--profile", path}} {
		if e = runDiscovery(args, &bytes.Buffer{}); e == nil {
			t.Fatal("write flag or missing scope accepted", args)
		}
	}
}
