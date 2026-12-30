package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/max-zit/backupzit/internal/m365native"
)

func collectionClient() (*m365native.Client, error) {
	return m365native.NewClient(m365native.Config{Tenant: os.Getenv("BACKUPZIT_LAB_TENANT"), Application: os.Getenv("BACKUPZIT_LAB_APPLICATION"), CertificateFile: os.Getenv("BACKUPZIT_LAB_CERTIFICATE"), PrivateKeyFile: os.Getenv("BACKUPZIT_LAB_PRIVATE_KEY")})
}
func readCollectionJob(path string) (m365native.CollectionJob, error) {
	var j m365native.CollectionJob
	st, e := os.Lstat(path)
	if e != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > 1<<20 {
		return j, errors.New("job configuration must be a private regular JSON file (chmod 600)")
	}
	f, e := os.Open(path)
	if e != nil {
		return j, e
	}
	defer f.Close()
	d := json.NewDecoder(io.LimitReader(f, 1<<20))
	d.DisallowUnknownFields()
	if d.Decode(&j) != nil || d.Decode(new(any)) != io.EOF {
		return j, errors.New("invalid collection job JSON")
	}
	return j, j.Validate()
}
func runCollections(args []string, out io.Writer) error {
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	f.SetOutput(out)
	dir := f.String("repo", "", "dedicated encrypted test repository")
	key := f.String("key-file", "", "private recovery-key file")
	jobPath := f.String("job", "", "private collection job JSON")
	every := f.Duration("every", 0, "collect repeatedly, e.g. 15m; no overlapping cycles")
	days := f.Int("days", 180, "retain every resource point for this many elapsed days")
	ref := f.String("snapshot", "", "full resource snapshot ID")
	ids := f.String("items", "", "comma-separated captured item IDs")
	destination := f.String("destination", "", "account UPN or drive:ID for SharePoint")
	journal := f.String("journal", "", "new private journal path")
	apply := f.Bool("apply", false, "authorize the reviewed tenant restore")
	tenant := f.String("confirm-tenant", "", "exact tenant GUID for restore")
	if e := f.Parse(args[1:]); e != nil {
		return e
	}
	if f.NArg() != 0 || *dir == "" || *key == "" {
		return errors.New("--repo and --key-file required; no positional arguments")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	encode := func(v any) error { e := json.NewEncoder(out); e.SetIndent("", "  "); return e.Encode(v) }
	switch args[0] {
	case "collection-retention":
		j, e := readCollectionJob(*jobPath)
		if e != nil {
			return e
		}
		v, e := m365native.RetainCollections(ctx, *dir, *key, j.Name, *days, *apply)
		if e != nil {
			return e
		}
		return encode(v)
	case "collection-list":
		p, e := m365native.CollectionCatalog(ctx, *dir, *key)
		if e != nil {
			return e
		}
		for i := range p {
			p[i].Items = nil
		}
		return encode(p)
	case "collection-verify":
		n, e := m365native.VerifyCollection(ctx, *dir, *key, *ref)
		if e != nil {
			return e
		}
		return encode(map[string]any{"snapshot": *ref, "verifiedItems": n, "liveCalls": 0})
	case "collection-plan":
		p, n, e := m365native.PlanCollectionRestore(ctx, *dir, *key, *ref, strings.Split(*ids, ","))
		if e != nil {
			return e
		}
		return encode(map[string]any{"snapshot": p.Snapshot, "tenant": p.Tenant, "resource": p.Resource, "selected": n, "destination": *destination, "liveCalls": 0, "mode": "create in a new destination folder; originals unchanged"})
	case "collection-restore":
		if !*apply {
			return errors.New("review collection-plan first; --apply required")
		}
		c, e := collectionClient()
		if e != nil {
			return e
		}
		defer c.Close()
		if *tenant != c.Tenant() {
			return errors.New("--confirm-tenant must match certificate tenant")
		}
		v, e := c.RestoreCollection(ctx, *dir, *key, *ref, strings.Split(*ids, ","), *destination, *journal, nil)
		if outErr := encode(v); outErr != nil {
			return outErr
		}
		return e
	case "collect":
		if *every != 0 && (*every < time.Minute || *every > 7*24*time.Hour) {
			return errors.New("--every must be between 1m and 168h")
		}
		j, e := readCollectionJob(*jobPath)
		if e != nil {
			return e
		}
		c, e := collectionClient()
		if e != nil {
			return e
		}
		defer c.Close()
		for {
			v, err := c.CollectJob(ctx, *dir, *key, j)
			if e = encode(v); e != nil {
				return e
			}
			if *every == 0 {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			wait := time.NewTimer(*every)
			select {
			case <-ctx.Done():
				wait.Stop()
				return ctx.Err()
			case <-wait.C:
			}
		}
	}
	return errors.New("unknown collection command")
}
