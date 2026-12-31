// A deliberately separate lab executable. It never connects to the BackupZit
// console/database. Its explicit collect --every loop is isolated. Repository commands accept only the new
// dedicated encrypted lab repositories created by repo-init.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/max-zit/backupzit/internal/m365native"
)

func main() {
	if e := run(os.Args[1:], os.Stdout); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
func run(args []string, out io.Writer) error {
	if len(args) == 0 {
		return usage(out)
	}
	command := args[0]
	if command == "collection-discover" {
		return runDiscovery(args[1:], out)
	}
	if command == "collect" || strings.HasPrefix(command, "collection-") {
		return runCollections(args, out)
	}
	f := flag.NewFlagSet(command, flag.ContinueOnError)
	f.SetOutput(out)
	user := f.String("user", "", "source user principal name (discover)")
	mailbox := f.String("mailbox", "", "native mailbox ID (folders, items, capture)")
	folder := f.String("folder", "", "native mail folder ID (items, capture)")
	dir := f.String("dir", "", "new capture directory, or existing bundle directory")
	repository := f.String("repo", "", "dedicated native-mail test repository directory")
	keyFile := f.String("key-file", "", "private repository key file, outside repository")
	snapshot := f.String("snapshot", "", "full snapshot ID (latest for review only)")
	listen := f.String("listen", "127.0.0.1:8787", "workspace loopback listener")
	collections := f.Bool("collections", false, "browse committed multi-service resource snapshots")
	allowRestore := f.Bool("allow-restore", false, "enable reviewed tenant restores in the isolated workspace")
	destinations := f.String("destinations", "", "comma-separated destination UPN allowlist (portal)")
	journalDir := f.String("journal-dir", "", "private journal directory (portal)")
	limit := f.Int("limit", 3, "sample size, 1 to 20")
	destination := f.String("destination", "", "destination user principal name (plan, restore)")
	journal := f.String("journal", "", "new restore journal path")
	apply := f.Bool("apply", false, "permit creating a new mail folder and importing the sample")
	confirmTenant := f.String("confirm-tenant", "", "tenant GUID required for restore")
	if e := f.Parse(args[1:]); e != nil {
		return e
	}
	if f.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	encode := func(v any) error { e := json.NewEncoder(out); e.SetIndent("", "  "); return e.Encode(v) }
	if command == "help" {
		return usage(out)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if command == "portal" {
		return runPortal(ctx, out, *repository, *keyFile, *listen, *allowRestore, *destinations, *journalDir, *collections)
	}
	ctx, timeout := context.WithTimeout(ctx, 15*time.Minute)
	defer timeout()
	if strings.HasPrefix(command, "repo-") {
		return runRepositoryCommand(ctx, command, *repository, *keyFile, *snapshot, *dir, encode)
	}
	if *repository != "" && *dir != "" {
		return errors.New("choose --repo or --dir, not both")
	}
	if command == "plan" {
		if *destination == "" {
			return errors.New("--destination is required")
		}
		b, selected, e := reviewSource(ctx, *dir, *repository, *keyFile, *snapshot)
		if e != nil {
			return e
		}
		return encode(map[string]any{"tenant": b.Tenant, "sourceMailbox": b.SourceMailbox, "destination": *destination, "items": len(b.Items), "snapshot": selected, "encryptedRepository": *repository != "", "writeMode": "create in a new BackupZit lab mail folder; existing items unchanged", "liveCalls": 0})
	}
	switch command {
	case "discover", "folders", "items", "capture", "capture-readable", "restore", "verify-attachments":
	default:
		return usage(out)
	}
	if command == "restore" && (!*apply || *destination == "" || *journal == "") {
		return errors.New("restore requires --apply, --destination, --journal and --confirm-tenant; use plan first")
	}
	cfg := m365native.Config{Tenant: os.Getenv("BACKUPZIT_LAB_TENANT"), Application: os.Getenv("BACKUPZIT_LAB_APPLICATION"), CertificateFile: os.Getenv("BACKUPZIT_LAB_CERTIFICATE"), PrivateKeyFile: os.Getenv("BACKUPZIT_LAB_PRIVATE_KEY")}
	if command == "restore" && !strings.EqualFold(*confirmTenant, cfg.Tenant) {
		return errors.New("--confirm-tenant must match BACKUPZIT_LAB_TENANT")
	}
	c, e := m365native.NewClient(cfg)
	if e != nil {
		return e
	}
	defer c.Close()
	switch command {
	case "verify-attachments":
		v, e := c.VerifyRepositoryAttachments(ctx, *repository, *keyFile, *snapshot, *journal)
		if enc := encode(v); enc != nil {
			return enc
		}
		return e
	case "discover":
		id, e := c.PrimaryMailbox(ctx, *user)
		if e != nil {
			return e
		}
		return encode(map[string]string{"primaryMailboxId": id})
	case "folders":
		v, e := c.Folders(ctx, *mailbox)
		if e != nil {
			return e
		}
		return encode(v)
	case "items":
		v, e := c.Items(ctx, *mailbox, *folder, *limit)
		if e != nil {
			return e
		}
		return encode(v)
	case "capture-readable":
		v, e := c.CaptureReadableSample(ctx, *user, *folder, *dir, *limit)
		if e != nil {
			return e
		}
		bodies := 0
		bodiesWithText := 0
		truncated := 0
		htmlBodies := 0
		htmlTruncated := 0
		for _, it := range v.Items {
			if it.Preview != nil && it.Preview.HTMLAvailable {
				htmlBodies++
			}
			if it.Preview != nil && it.Preview.HTMLTruncated {
				htmlTruncated++
			}
			if it.Preview != nil && it.Preview.BodyAvailable {
				bodies++
				if strings.TrimSpace(it.Preview.Body) != "" {
					bodiesWithText++
				}
			}
			if it.Preview != nil && it.Preview.BodyTruncated {
				truncated++
			}
		}
		return encode(map[string]any{"directory": *dir, "items": len(v.Items), "readableCatalog": true, "version": v.Version, "bodiesAvailable": bodies, "bodiesWithText": bodiesWithText, "bodiesTruncated": truncated, "htmlBodiesAvailable": htmlBodies, "htmlBodiesTruncated": htmlTruncated})
	case "capture":
		v, e := c.CaptureSample(ctx, *mailbox, *folder, *dir, *limit)
		if e != nil {
			return e
		}
		return encode(v)
	case "restore":
		var v m365native.RestoreResult
		var e error
		if *repository != "" {
			v, e = c.RestoreRepository(ctx, *repository, *keyFile, *snapshot, *destination, *journal)
		} else {
			v, e = c.RestoreSample(ctx, *dir, *destination, *journal)
		}
		if enc := encode(v); enc != nil {
			return enc
		}
		return e
	}
	return nil
}
func usage(w io.Writer) error {
	_, e := fmt.Fprintln(w, `BackupZit native Microsoft 365 lab (experimental)

  collect --job /private/job.json --repo /test-repo --key-file /private/key [--every 15m]
  collection-list --repo /test-repo --key-file /private/key
  collection-verify --repo /test-repo --key-file /private/key --snapshot FULL-ID
  collection-plan --repo /test-repo --key-file /private/key --snapshot FULL-ID --items ID,ID --destination user@example.com
  collection-restore (same selection) --journal NEW --confirm-tenant GUID --apply
  portal --collections --repo /test-repo --key-file /private/key [restore flags]

  discover --user user@example.com
  folders  --mailbox 'MBX:...'
  items    --mailbox 'MBX:...' --folder 'native-folder-id' --limit 3
  capture  --mailbox 'MBX:...' --folder 'native-folder-id' --limit 3 --dir /new/sample
  capture-readable --user user@example.com --folder 'native-folder-id' --limit 3 --dir /new/readable-sample
  portal --repo /test-repository --key-file /private/repository.key
  verify-attachments --repo /test-repository --key-file /private/repository.key \
           --snapshot FULL-SNAPSHOT-ID --journal /completed/restore.jsonl
  plan     --dir /existing/sample --destination user@example.com
  repo-init   --repo /new/test-repository --key-file /private/new-repository.key
  repo-store  --dir /existing/sample --repo /test-repository --key-file /private/repository.key
  repo-list   --repo /test-repository --key-file /private/repository.key
  repo-verify --repo /test-repository --key-file /private/repository.key --snapshot latest
  plan     --repo /test-repository --key-file /private/repository.key --snapshot latest --destination user@example.com
  restore  --repo /test-repository --key-file /private/repository.key --snapshot FULL-SNAPSHOT-ID \
           --destination user@example.com --journal /new/restore.jsonl --confirm-tenant TENANT-GUID --apply
  restore  --dir /existing/sample --destination user@example.com \
           --journal /new/restore.jsonl --confirm-tenant TENANT-GUID --apply

Read-only discovery diagnostics:
  collection-discover --job /private/job.json --profile /private/profile.json
  Reports all failed or empty selected accounts/sites; no repository is opened.

Other live commands use BACKUPZIT_LAB_TENANT, BACKUPZIT_LAB_APPLICATION,
BACKUPZIT_LAB_CERTIFICATE and BACKUPZIT_LAB_PRIVATE_KEY (local PEM paths).
Repository commands and plans make no Microsoft calls. Capture is read-only in
Microsoft 365. Restore creates new
mail items using Graph Mailbox Import. It never sends mail or uses IMAP.
No command activates Microsoft 365 Backup Storage or changes Entra permissions.`)
	return e
}
