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

Only explicitly configured users/sites/services are collected. An initial account
OneDrive listing returning HTTP 404 with code `ResourceNotFound` is skipped for
that run with an account-specific warning. Mail, calendars, contacts, other
accounts and SharePoint continue; the next run checks that OneDrive again without
changing the job scope. This does not claim that the drive is empty or was never
provisioned. Previously captured resources remain in the managed aggregate with
their original capture times and `current: false`. Other discovery errors,
including 401/403, SharePoint 404 and continuation-page errors, still fail discovery.
A job finding no resources still fails rather than publishing an empty backup.
Four resource workers continue independently after discovery; capture errors make
the result `partial`. Unavailable-drive warnings produce a `warning` run and list
the affected accounts in the run message and structured report. Normal retention
still applies to these warning runs because each aggregate retains previous
resource trees; partial capture failures continue to skip retention. Optional
`noOneDrive` exclusions remain available for intentional scope choices.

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

## Remaining production acceptance and limits

The managed opt-in path is described below. Automatic Entra credential lifecycle,
upgrade/migration controls, indexed cross-resource search, tenant-wide discovery
and large-estate indexing remain unimplemented. Managed transport, scheduling,
RBAC and audit still require database-backed end-to-end acceptance.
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

## Opt-in console/agent integration (managed test jobs)

The branch now also includes an opt-in managed mode. It is separate from the
standalone repository commands above. Both the console **and** the assigned
agent must use matching builds from this branch. Existing jobs keep using their
existing engine. Editing an existing job to switch engines is refused; create a
new job with separate history. There is no automatic conversion of old backups.

Install a private named profile on the assigned agent, next to its normal
configuration in `m365-profiles/`, with directory mode 0700 and file mode 0600.
On a standard Linux installation, an example path is
`/etc/backupzit/m365-profiles/test-tenant.json`:

```json
{
  "version": 1,
  "tenant": "TENANT-GUID",
  "application": "APPLICATION-GUID",
  "certificate": "/private/cert.pem",
  "privateKey": "/private/key.pem"
}
```

The certificate/key remain agent-local. The console stores the **profile name**,
tenant and application IDs, not the private key. The agent checks that both IDs
match the profile before contacting Microsoft. Replacing the certificate/key in
that same profile permits certificate rotation without changing the app or
exposing a key through the console. Keep overlapping valid Entra certificates
during rotation, validate a test capture, and then retire the previous one.

Create a **new** Microsoft 365 console job on encrypted storage. Set Native
certificate profile to `test-tenant`, enter the tenant/application IDs, and select
explicit accounts and sites. Leave the client secret empty. Enabling or changing
a profile requires the same commands permission and password/MFA confirmation
used for privileged job setup. Existing schedules, per-job concurrency, run
history, notifications, anomaly retention protection, retention and storage
backends are reused. The agent must advertise `native_m365_v1` on its live poll;
an older agent is refused rather than silently using the old engine. The
repository namespace includes the native format, tenant and console job ID.

Each completed managed run publishes one aggregate snapshot owning the complete
resource trees. Temporary per-resource index snapshots are removed only after
that aggregate is durable. Ordinary repository copying and pruning can follow
all references without understanding a separate resource database. A partial
capture carries forward the last good resource trees, records their actual
capture times and skips retention. A new copy of an aggregate can be verified
independently of the source repository.

The job page's Microsoft 365 recovery portal opens inside the authenticated
console. The header links back to the console and source job. Expired console
sessions lead to console sign-in, not the standalone lab-token prompt. History
controls wrap on narrow screens. Labels follow the selected service, and a
failed progress request offers a read-only status retry without queuing a
second restore. Closing a review clears its confirmation fields and plan. Every request goes through its normal restore permission and session
checks. Plans are bound to an operator and exact stored point, selection and
destination. Confirmation uses the console password, MFA code or fresh SSO
session. The console queues a durable restore run on the source job's assigned
agent; it does not request device-code authentication. The portal links to that
run, waits for its result and reports file/attachment verification counts.
Cancel asks the existing run queue to stop the selected restore. A browser or
console-worker interruption does not automatically resubmit the restore.

The date control and Older page button page console backup history in
100-run batches. Server-provided cursors retain the exact cutoff and offset,
including when runs have no surviving snapshots. Newer page returns along the
browsing history; Latest restore points clears the date filter and returns to
the newest page. An empty older/date result keeps the current page and selection
and reports that no matching points exist. The header counts backups on the
current page; it does not claim that legacy-engine or other-job backups belong
to this native job. Selecting a managed recovery point pins account, service and
folder navigation to that same aggregate backup. A resource absent from that
backup is shown as unavailable; browsing never silently substitutes another
backup date. Changing the point explicitly replaces the pin and clears item
selections and pending restore plans. Resource capture times stay visible separately from a job's
queue time. Source accounts and the captured SharePoint drive IDs form the
initial destination allowlist. This initial managed portal operates on the
source native job; a console launcher for browsing a copy job is not yet wired,
although aggregate copy/read integrity is covered by repository tests.

Managed integration still needs a disposable database/agent/tenant end-to-end
acceptance run, including role downgrade, MFA, agent downgrade, restart,
copy-target recovery and a real scheduled cycle. Do not replace production
services or claim production acceptance from the isolated package tests.


### Build and database acceptance commands

Prepare both matching binaries without replacing installed services:

```sh
go build -o /root/backupzit-agent-native-test ./cmd/backupzit-agent
go build -o /root/backupzit-server-native-test ./cmd/backupzit-server
```

Run the disposable database acceptance on the isolated test host, after reviewing
its setup. The fixture starts its own temporary PostgreSQL, may download the
embedded PostgreSQL runtime if absent, and uses temporary local storage. It does
not connect to the production database, start a live agent or contact Microsoft:

PostgreSQL refuses to initialize under root. Run the test as an unprivileged
user from a source directory that user owns. Do not loosen permissions on a
root-owned checkout or use the system PostgreSQL data directory. For an existing
`nikiforos` test account on a Debian test host, root can prepare an isolated copy:

```sh
acceptance_dir=$(mktemp -d /var/tmp/backupzit-native-acceptance.XXXXXX)
git -C /root/backupzit-m365-native archive HEAD | tar -x -C "$acceptance_dir"
chown -R "nikiforos:$(id -gn nikiforos)" "$acceptance_dir"
runuser -u nikiforos -- bash -c '
  cd "$1" && BACKUPZIT_NATIVE_DB_ACCEPTANCE=1 "$2" test ./internal/server \
    -run "^TestNativeManagedDisposableDatabaseAcceptance$" -count=1 -v
' _ "$acceptance_dir" "$(command -v go)"
```

Alternatively, from an existing user-owned checkout as that unprivileged user:

```sh
BACKUPZIT_NATIVE_DB_ACCEPTANCE=1 go test ./internal/server \
  -run '^TestNativeManagedDisposableDatabaseAcceptance$' -count=1 -v
```

The test checks encrypted target selection, stored profile references, refusal
to switch an existing job's engine, native/legacy repository separation, live
agent capability gating, the console launcher and unauthenticated access. A
real scheduled backup/restore with the matching test binaries is a separate live
acceptance step. The broader server suite was not completed here: automatic
approval review blocked an existing test's cloud metadata endpoint access. The
isolated new tests, template/catalog checks, builds and static analysis are the
available local evidence.


### Recovery layout verification

The desktop workspace fits the browser viewport from 900 CSS pixels wide, with
independent folder, message-list and preview scrolling. Toolbars and restore
actions remain outside those scrolling panes. Message details are collapsed by
default, attachment downloads wrap in a bounded strip, and the HTML/text body
uses the remaining preview space. Narrow mobile layouts retain document
scrolling rather than compressing three panes into an unusable width.

Visual checks used synthetic data (35 folders, 150 messages, six attachments and
a long HTML body), not tenant data. At 2560×1440, 1920×1080, 1280×800 and
1024×768 the document fit the viewport in both dimensions, with the restore
controls visible. At 390×844 no horizontal document overflow was present. The
review dialog and expand/collapse metadata controls were also checked. These
checks do not replace the live managed restore acceptance matrix above.


Document, photo and calendar preview setup and limits are documented in
[m365-preview-setup.md](m365-preview-setup.md). These additions use archived data
only and do not change the backup payload, repository format or restore engine.


### Read-only discovery diagnosis

`collection-discover --job /private/job.json --profile /private/profile.json`
uses the assigned agent's existing private certificate profile and the ordinary
collection job JSON format. It inspects each selected mailbox, OneDrive and
SharePoint site independently and reports every failed or empty scope, including
HTTP status and sanitized Microsoft error code. It makes no repository writes,
captures no content and changes neither licensing nor access. Explicit
`noOneDrive` exclusions are reported and honored. An empty list or a 404 is not
a declaration that the resource never existed; verify access/provisioning before
changing the backup scope. Diagnostics remain strict so they continue to show
unavailable drives as issues. Backup collection tolerates only the initial
OneDrive `404 ResourceNotFound` described above, with an explicit warning; all
other discovery failures retain their scope and typed API error.
