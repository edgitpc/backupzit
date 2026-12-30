// A deliberately separate lab executable. It never connects to the BackupZit
// console/database, schedules a job, or opens an existing backup repository.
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
	f := flag.NewFlagSet(command, flag.ContinueOnError)
	f.SetOutput(out)
	user := f.String("user", "", "source user principal name (discover)")
	mailbox := f.String("mailbox", "", "native mailbox ID (folders, items, capture)")
	folder := f.String("folder", "", "native mail folder ID (items, capture)")
	dir := f.String("dir", "", "new capture directory, or existing bundle directory")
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
	if command == "plan" {
		if *destination == "" {
			return errors.New("--destination is required")
		}
		b, _, e := m365native.LoadBundle(*dir)
		if e != nil {
			return e
		}
		return encode(map[string]any{"tenant": b.Tenant, "sourceMailbox": b.SourceMailbox, "destination": *destination, "items": len(b.Items), "writeMode": "create in a new BackupZit lab mail folder; existing items unchanged", "liveCalls": 0})
	}
	switch command {
	case "discover", "folders", "items", "capture", "restore":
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
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	ctx, timeout := context.WithTimeout(ctx, 15*time.Minute)
	defer timeout()
	switch command {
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
	case "capture":
		v, e := c.CaptureSample(ctx, *mailbox, *folder, *dir, *limit)
		if e != nil {
			return e
		}
		return encode(v)
	case "restore":
		v, e := c.RestoreSample(ctx, *dir, *destination, *journal)
		if enc := encode(v); enc != nil {
			return enc
		}
		return e
	}
	return nil
}
func usage(w io.Writer) error {
	_, e := fmt.Fprintln(w, `BackupZit native Microsoft 365 mail lab (experimental)

  discover --user user@example.com
  folders  --mailbox 'MBX:...'
  items    --mailbox 'MBX:...' --folder 'native-folder-id' --limit 3
  capture  --mailbox 'MBX:...' --folder 'native-folder-id' --limit 3 --dir /new/sample
  plan     --dir /existing/sample --destination user@example.com
  restore  --dir /existing/sample --destination user@example.com \
           --journal /new/restore.jsonl --confirm-tenant TENANT-GUID --apply

Live commands use BACKUPZIT_LAB_TENANT, BACKUPZIT_LAB_APPLICATION,
BACKUPZIT_LAB_CERTIFICATE and BACKUPZIT_LAB_PRIVATE_KEY (local PEM paths).
Plan is offline. Capture is read-only in Microsoft 365. Restore creates new
mail items using Graph Mailbox Import. It never sends mail or uses IMAP.
No command activates Microsoft 365 Backup Storage or changes Entra permissions.`)
	return e
}
