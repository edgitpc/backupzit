# Consolidated Microsoft 365 resource test build

Status: experimental, independent executable. This document describes implemented
code and the remaining acceptance gates; it does not certify production readiness.
The existing console, agent transport, production scheduler, production jobs and
legacy repository format have not been replaced.

## Implemented paths

| Service | Capture | Restore |
| --- | --- | --- |
| Mail | Native folder delta, opaque export, version-bound HTML/text and file attachments | Native create-mode import into a new mail folder; archived attachment hash comparison |
| Calendar | Native folder delta and opaque export; version-bound Graph event preview when available | Native create-mode import into a new calendar-class folder |
| Contacts | Native folder delta and opaque export; version-bound Graph contact preview when available | Native create-mode import into a new contact-class folder |
| OneDrive | Whole-drive delta, streamed file bytes, stable ETag checks | New destination folder, upload sessions, independent re-download/SHA-256 |
| SharePoint | Explicit site discovery and library drive delta | New folder in an explicitly allowed destination library, independent re-download/SHA-256 |

Only explicitly configured users/sites/services are collected. A selected account
without OneDrive must be explicitly placed in `noOneDrive`; lack of access is not
silently treated as an empty drive. Discovery errors fail the run before resource
collection. Once discovery succeeds, four resource workers continue independently;
resource errors make the overall result `partial`.

Resource catalogs, cursors, opaque exports, previews and file attachments are
stored using the existing encrypted repository primitives. All referenced data
is flushed before a point is published. Failed resources retain their previous
successful point. Every twenty changed items an encrypted working checkpoint is
committed; it remains absent from restore browsing. A restart re-enumerates from
the last stable cursor and reuses matching versions in that checkpoint, avoiding
repeat downloads for those items. It does not resume a half-downloaded file.
Successful completion removes that resource's obsolete working checkpoints.

Deleted items disappear from the new live view but remain in older restore
points. Expired delta state triggers a full reconciliation. Periodic full
reconciliation is configured in hours. Disappeared resources retain their old
points; this build does not automatically erase them.

## Build and configuration

Use an isolated machine and a **dedicated** test repository. Do not initialize a
repository over existing data or point this build at a production repository.
Existing sample repositories made by this branch remain compatible; a fresh
resource-only test repository makes test evidence easier to interpret.

```sh
go test -race ./internal/m365native ./internal/m365workspace ./tools/m365-native-lab
go vet ./...
go build -o /root/backupzit-m365-native-lab ./tools/m365-native-lab
```

The same certificate application is used by capture and restore:

```sh
export BACKUPZIT_LAB_TENANT=TENANT-GUID
export BACKUPZIT_LAB_APPLICATION=APPLICATION-GUID
export BACKUPZIT_LAB_CERTIFICATE=/private/cert.pem
export BACKUPZIT_LAB_PRIVATE_KEY=/private/key.pem
```

Use the existing application registration; do not enable public-client flows or
IMAP for this engine. Permissions depend on selected services. Native capture and
restore need the mailbox discovery/read permissions already described in
[m365-native-lab.md](m365-native-lab.md), including
`MailboxItem.Read.All`, `MailboxItem.ImportExport.All` and
`MailboxFolder.ReadWrite.All` for restore. Mail previews/file attachment reads need
`Mail.Read`. Structured event/contact previews need `Calendars.Read` and
`Contacts.Read`; missing access produces an explicit unavailable preview while
the native payload is retained. Drive reads need the appropriate application
file/site read access; destination writes need application write access, commonly
`Files.ReadWrite.All`, with admin consent. Restricted site access also requires
explicit access to the selected source and destination sites. This build never
grants or changes Entra permissions itself. Verify the required grants using the
Microsoft permission tables for the endpoints selected for the test.

Create a private job file, for example `/private/m365-test-job.json`, and set mode
0600. Replace the example identities with deliberately selected test resources.

```json
{
  "version": 1,
  "name": "m365-integration-test",
  "users": ["test@example.com"],
  "services": ["Mail", "Calendar", "Contacts", "OneDrive", "SharePoint"],
  "siteUrls": ["https://example.sharepoint.com/sites/BackupTest"],
  "noOneDrive": [],
  "reconcileHours": 24
}
```

`siteIds` can be used instead of `siteUrls`. Both are explicit selections. No
implicit tenant-wide enumeration or permission expansion occurs.

Initialize **once**, using nonexistent repository and key paths with existing
private parent directories. The key must be outside the repository:

```sh
backupzit-m365-native-lab repo-init --repo /test/resource-repo --key-file /private/resource.key
backupzit-m365-native-lab collect --job /private/m365-test-job.json --repo /test/resource-repo --key-file /private/resource.key
backupzit-m365-native-lab collection-list --repo /test/resource-repo --key-file /private/resource.key
```

For an explicitly started collection loop, append `--every 15m` to `collect`.
Cycles do not overlap. This is a **15-minute delay after a cycle finishes**, not a
promised 15-minute recovery-point objective. Ctrl+C cancels the loop. It is not
a production service installer or integration with existing console schedules.

## Recovery interface

```sh
backupzit-m365-native-lab portal --collections \
  --repo /test/resource-repo --key-file /private/resource.key \
  --allow-restore --destinations 'test@example.com,drive:DESTINATION-LIBRARY-ID' \
  --journal-dir /private/restore-journals
```

Use the printed temporary login token through an SSH tunnel to loopback port
8787. The existing sample portal remains available without `--collections`.

The resource portal has account/service/folder selection, exact restore points,
paged rows, searchable stored metadata, lazy HTML/text or structured preview,
archived file/attachment downloads, selection, a reviewed one-use restore plan,
and per-item outcomes. Drive previews show captured metadata; arbitrary office
file rendering is not implemented. Search is scoped to the current folder and
point. Mail body text is loaded on opening a message, so it is not a complete
cross-mailbox full-text index.

Mail/calendar/contact destinations are account UPNs. OneDrive resolves the
allowlisted account's default drive. SharePoint destinations use an explicit
`drive:ID` entry in the startup allowlist. Library IDs are visible in
`collection-list` resource entries. Review creates no Microsoft objects. Confirm
creates a new, distinctly named folder; imports/uploads never target original
items. No mail send endpoint is called. Calendar notification behavior and
recurrence fidelity still require the live acceptance tests below.

CLI equivalents for an exact, pinned point are:

```sh
backupzit-m365-native-lab collection-verify --repo /test/resource-repo --key-file /private/resource.key --snapshot FULL-SNAPSHOT-ID
backupzit-m365-native-lab collection-plan --repo /test/resource-repo --key-file /private/resource.key --snapshot FULL-SNAPSHOT-ID --items ITEM-ID --destination test@example.com
backupzit-m365-native-lab collection-restore --repo /test/resource-repo --key-file /private/resource.key --snapshot FULL-SNAPSHOT-ID --items ITEM-ID --destination test@example.com --journal /private/new-restore.jsonl --confirm-tenant TENANT-GUID --apply
```

A durable journal records intent before each mutation and acknowledgements after
it. A network failure can leave an uncertain item. The engine does not replay
uncertain imports or uploads. Reusing the same journal is refused. Inspect the
created destination before deciding whether any new restore is necessary.

## Retention and rollback

The new age policy keeps **every** resource point within the last `days * 24`
hours, plus the newest point of every resource even if older. It does not reduce
those days to one daily point. Retention is an explicit separate operation and
defaults to a dry run:

```sh
backupzit-m365-native-lab collection-retention --job /private/m365-test-job.json --repo /test/resource-repo --key-file /private/resource.key --days 180
```

Only add `--apply` after reviewing the candidate snapshot IDs. No retention is
performed automatically by `collect`. Legacy sample/production snapshots and
other named jobs are excluded. Data-pack compaction is not invoked by this
command. Snapshot count and storage-growth behavior need scale testing before a
long retention window is enabled.

Rollback of this independent test build is stopping its collection loop and
portal. No production service binary, schedule, database or credentials have been
changed. Already restored items remain in their new tenant folders; the tool has
no automatic tenant-cleanup or delete endpoint.

## Consolidated live acceptance

1. Capture small, deliberately selected resources for all five services. Record
   per-resource outcomes and verify their full snapshot IDs offline.
2. Repeat unchanged. Confirm zero changed payloads and successful delta reuse.
3. Add, edit, move and delete test items. Confirm a fresh view and recovery from
   an older point. Rename a drive folder and check child selection and paths.
4. Stop a larger test after at least twenty changed items. Restart and confirm
   completed item downloads are reused. Check that no working checkpoint appears
   as a recoverable full resource point.
5. Restore selected mail with regular/inline file attachments. Inspect addressing,
   dates, flags, body and formatting; require archived attachment hash success.
   Test signed/encrypted messages and large messages separately.
6. Restore single and recurring calendar events, exceptions, time zones,
   reminders, all-day events and meetings. Independently confirm that no
   invitations/cancellations were sent and originals were not changed.
7. Restore contacts, Unicode names, multiple addresses/phones and contact groups.
   Confirm properties against the original. Unsupported preview fields must not
   be mistaken for missing opaque restore data.
8. Restore OneDrive and SharePoint files, empty files, nested paths and a file
   larger than one upload chunk. Require independently verified file counts and
   manually open restored files. Test a read-only destination and denied scope.
9. Interrupt an import/upload; inspect its journal and destination. Confirm there
   is no automatic replay and remaining items stop on cancellation.
10. Exercise retention in a disposable repository with synthetic old timestamps;
    preserve every point inside the window and the last point of a gone resource.
11. Measure storage, memory, Graph requests, throttling and repository lock waits
    on a representative dataset before moving beyond the test environment.

Automated tests cover the analogous synthetic cases, encrypted checkpoint reuse,
parallel resource failures, cross-resource/cross-origin continuation refusal,
selection/tenant binding, typed native folder restores, byte-preserving opaque
transfer, file/attachment digest mismatch, upload credential isolation, retention,
authenticated archived downloads and isolated HTML previews. They are not a
substitute for the live acceptance matrix.

## Remaining production integration

The following are **not implemented** by this test build: console-managed
credential lifecycle, production agent job transport for the new engine,
production scheduler/RBAC/audit integration, upgrade/migration controls, indexed
cross-resource search, tenant-wide discovery and large-estate catalog pagination.
The standalone workspace has one expiring owner session and a destination
allowlist; it is not a multi-user restore service. The UI currently bounds the
resource catalog at 5,000 points and a resource at 100,000 item descriptors / a
32 MiB catalog. Native exports and per-message attachment capture are bounded to
128 MiB responses/decoded data. Drive downloads use streaming but request/session
time limits still apply. Reference/item attachments retain their native payload;
separate extraction/hash verification is explicitly unsupported. Embedded `cid:`
image rendering and previewing Office documents are not implemented. Drive ACLs,
sharing links, historical Microsoft-side versions and original file timestamps
are not restored.

These limitations must remain visible. This branch is not ready to replace
production Microsoft 365 backups or to be submitted as a completed redesign.
