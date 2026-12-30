package main

import (
	"context"
	"errors"

	"github.com/max-zit/backupzit/internal/m365native"
)

func runRepositoryCommand(ctx context.Context, command, dir, keyFile, ref, sample string, encode func(any) error) error {
	if dir == "" || keyFile == "" {
		return errors.New("--repo and --key-file are required")
	}
	switch command {
	case "repo-init":
		if e := m365native.InitRepository(ctx, dir, keyFile); e != nil {
			return e
		}
		return encode(map[string]any{"repository": dir, "keyFile": keyFile, "encrypted": true, "liveCalls": 0})
	case "repo-store":
		if sample == "" {
			return errors.New("--dir is required")
		}
		v, e := m365native.StoreSample(ctx, dir, keyFile, sample)
		if e != nil {
			return e
		}
		return encode(v)
	case "repo-list":
		v, e := m365native.ListRepositorySnapshots(ctx, dir, keyFile)
		if e != nil {
			return e
		}
		return encode(v)
	case "repo-verify":
		if ref == "" {
			ref = "latest"
		}
		v, e := m365native.LoadRepositorySample(ctx, dir, keyFile, ref)
		if e != nil {
			return e
		}
		var size int
		for _, it := range v.Manifest.Items {
			size += it.Bytes
		}
		return encode(map[string]any{"snapshot": v.Snapshot, "tenant": v.Manifest.Tenant, "items": len(v.Manifest.Items), "verifiedBytes": size, "encrypted": true, "liveCalls": 0})
	}
	return errors.New("unknown repository command")
}

func reviewSource(ctx context.Context, sample, dir, keyFile, ref string) (*m365native.Bundle, string, error) {
	if dir != "" {
		if ref == "" {
			ref = "latest"
		}
		v, e := m365native.LoadRepositorySample(ctx, dir, keyFile, ref)
		if e != nil {
			return nil, "", e
		}
		return v.Manifest, v.Snapshot, nil
	}
	b, _, e := m365native.LoadBundle(sample)
	return b, "", e
}
