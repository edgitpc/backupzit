package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/max-zit/backupzit/internal/m365native"
	"github.com/max-zit/backupzit/internal/m365workspace"
)

func runPortal(ctx context.Context, out io.Writer, dir, keyFile, address string, allow bool, destinations, journals string, collections ...bool) error {
	if dir == "" || keyFile == "" {
		return errors.New("portal requires --repo and --key-file")
	}
	host, port, e := net.SplitHostPort(address)
	if e != nil || host != "127.0.0.1" || port == "" || port == "0" {
		return errors.New("portal --listen must be 127.0.0.1:PORT; access it through an SSH tunnel")
	}
	if _, e = m365native.ListRepositorySnapshots(ctx, dir, keyFile); e != nil {
		return e
	}
	var token [32]byte
	if _, e = rand.Read(token[:]); e != nil {
		return e
	}
	collectionMode := len(collections) > 0 && collections[0]
	opts := m365workspace.Options{Collections: collectionMode, Repository: dir, KeyFile: keyFile, Origin: "http://" + address, LoginToken: hex.EncodeToString(token[:])}
	if allow {
		if destinations == "" || journals == "" {
			return errors.New("--allow-restore requires --destinations and --journal-dir")
		}
		for _, s := range strings.Split(destinations, ",") {
			s = strings.TrimSpace(s)
			if (!strings.Contains(s, "@") && !(collectionMode && strings.HasPrefix(s, "drive:"))) || strings.ContainsAny(s, "/\\\n\r\x00 ") {
				return errors.New("invalid destination allowlist")
			}
			opts.Destinations = append(opts.Destinations, s)
		}
		if e = os.Mkdir(journals, 0700); e != nil && !os.IsExist(e) {
			return errors.New("cannot create journal directory")
		}
		cfg := m365native.Config{Tenant: os.Getenv("BACKUPZIT_LAB_TENANT"), Application: os.Getenv("BACKUPZIT_LAB_APPLICATION"), CertificateFile: os.Getenv("BACKUPZIT_LAB_CERTIFICATE"), PrivateKeyFile: os.Getenv("BACKUPZIT_LAB_PRIVATE_KEY")}
		client, e := m365native.NewClient(cfg)
		if e != nil {
			return e
		}
		defer client.Close()
		opts.Tenant = client.Tenant()
		opts.JournalDirectory = journals
		opts.Restore = func(ctx context.Context, snapshot string, ids []string, destination, journal string, progress func(m365native.RestoreProgress)) (m365native.RestoreResult, error) {
			if collectionMode {
				v, e := client.RestoreCollection(ctx, dir, keyFile, snapshot, ids, destination, journal, progress)
				return m365native.RestoreResult{Destination: v.Destination, Restored: v.Acknowledged, Journal: v.Journal, Folder: m365native.Folder{Name: v.Folder}}, e
			}
			return client.RestoreRepositorySelection(ctx, dir, keyFile, snapshot, ids, destination, journal, progress)
		}
	}
	workspace, e := m365workspace.New(opts)
	if e != nil {
		return e
	}
	defer workspace.Close()
	listener, e := net.Listen("tcp4", address)
	if e != nil {
		return errors.New("cannot bind workspace loopback port")
	}
	defer listener.Close()
	server := &http.Server{Handler: workspace, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 2 * time.Minute, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			workspace.Close()
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = server.Shutdown(shutdown)
		case <-done:
		}
	}()
	fmt.Fprintf(out, "Native Microsoft 365 recovery workspace (isolated lab)\nURL: %s\nTemporary workspace token: %s\nTenant restore enabled: %t\nNo console services or scheduled jobs are changed. Ctrl+C stops the workspace.\n", opts.Origin, opts.LoginToken, allow)
	if e = server.Serve(listener); e != nil && !errors.Is(e, http.ErrServerClosed) {
		return errors.New("workspace listener stopped unexpectedly")
	}
	return nil
}
