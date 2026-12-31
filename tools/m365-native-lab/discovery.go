package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/max-zit/backupzit/internal/m365native"
)

func readDiscoveryProfile(path string) (m365native.Config, error) {
	var cfg m365native.Config
	st, e := os.Lstat(path)
	if !filepath.IsAbs(path) || e != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > 65536 {
		return cfg, errors.New("profile must be an absolute private regular JSON file")
	}
	parent, e := os.Lstat(filepath.Dir(path))
	if e != nil || !parent.IsDir() || parent.Mode()&os.ModeSymlink != 0 || parent.Mode().Perm()&0077 != 0 {
		return cfg, errors.New("profile directory must be private and not a symlink")
	}
	f, e := os.Open(path)
	if e != nil {
		return cfg, e
	}
	defer f.Close()
	var p struct {
		Version     int    `json:"version"`
		Tenant      string `json:"tenant"`
		Application string `json:"application"`
		Certificate string `json:"certificate"`
		PrivateKey  string `json:"privateKey"`
	}
	d := json.NewDecoder(io.LimitReader(f, 65536))
	d.DisallowUnknownFields()
	if d.Decode(&p) != nil || d.Decode(new(any)) != io.EOF || p.Version != 1 || !filepath.IsAbs(p.Certificate) || !filepath.IsAbs(p.PrivateKey) {
		return cfg, errors.New("invalid native credential profile")
	}
	return m365native.Config{Tenant: p.Tenant, Application: p.Application, CertificateFile: p.Certificate, PrivateKeyFile: p.PrivateKey}, nil
}
func runDiscovery(args []string, out io.Writer) error {
	f := flag.NewFlagSet("collection-discover", flag.ContinueOnError)
	f.SetOutput(out)
	job := f.String("job", "", "private collection job JSON")
	profile := f.String("profile", "", "agent-local private certificate profile")
	if e := f.Parse(args); e != nil {
		return e
	}
	if f.NArg() != 0 || *job == "" || *profile == "" {
		return errors.New("collection-discover requires --job and --profile; it never opens a repository")
	}
	j, e := readCollectionJob(*job)
	if e != nil {
		return e
	}
	cfg, e := readDiscoveryProfile(*profile)
	if e != nil {
		return e
	}
	c, e := m365native.NewClient(cfg)
	if e != nil {
		return e
	}
	defer c.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	report, err := c.InspectResources(ctx, j)
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	if e = encoder.Encode(report); e != nil {
		return e
	}
	return err
}
