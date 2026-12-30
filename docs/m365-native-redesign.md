# Microsoft 365 subsystem redesign

Status: experimental resource collection and restore build; see
[m365-collection-test.md](m365-collection-test.md) for the implemented paths,
consolidated test procedure and outstanding production integration. The earlier
milestone descriptions below document the native-mail, encrypted-repository and mail-workspace
milestones on upstream v0.85.0. The branch now includes an opt-in console and
agent path; legacy job defaults remain unchanged and no database migration is
required. No running production installation has been changed.
The existing repository format is reused without modification.

## Product outcome

One administrator setup registers or configures one Entra application and a
certificate. Scheduled backup and authorized restore use application identity.
An operator opens a dedicated recovery workspace, selects an account, service,
restore point and items, previews them, chooses a destination, confirms in the
console, and follows progress. Microsoft device-code sign-in is not part of
normal restore. Backups remain in the configured independent BackupZit storage.

The existing encryption, chunking, deduplication, storage backends, scheduler,
agent transport, retention and audit infrastructure remain the product base.
The M365 collection, item catalog, credentials and recovery workflow are designed
together.

## First milestone: prove native mail transfer

The new `internal/m365native` package and `tools/m365-native-lab` executable:

1. Authenticate with an Entra application certificate using PS256 assertions.
2. Discover the native primary mailbox ID and enumerate native mailbox folders.
3. List and export a small sample of mail items through Graph `exportItems`.
4. Store the unmodified opaque export bytes locally with a versioned manifest,
   source identifiers and SHA-256 integrity checks.
5. Validate every stored item and the tenant before restoration.
6. Create a new mail folder and import the bytes through Graph Mailbox Import in
   `create` mode. Existing items are never selected for update or deletion.
7. Write a durable, append-only local journal before and after each mutation.
   Uncertain imports are never automatically repeated.

The lab has no integration with scheduled jobs, the console database, existing
repositories or paid Microsoft 365 Backup Storage. It supports the global cloud,
primary/shared mailbox discovery, and 1-20 mail items per sample. It has a
128 MiB response/decoded-sample bound. It is not a tenant backup engine.

Read-only operations retry bounded throttling responses. Mailbox mutations do
not retry network failures or server errors: an import may already have happened.
Preauthenticated import URLs are restricted to the returned destination mailbox
on `outlook.office365.com`, never receive a Graph bearer header, never follow
redirects, and never enter a bundle, journal or error message.

Microsoft describes the import/export APIs as item-transfer APIs rather than a
managed mailbox backup service. They do not implement our independent storage,
retention, indexing or recovery policy. Their suitability, limits and fidelity
must be demonstrated before production integration. This is separate from the
paid Microsoft 365 Backup Storage service; the lab never onboards to that service.

## Evidence required before moving on

Local tests verify certificate assertion interoperability against a mock token
endpoint, exact opaque-byte transfer, complete-export checks, integrity checks,
private local files, tenant binding, URL validation, no mutation replay,
throttling, offline plans and explicit CLI write authorization.

Those tests do not establish real Exchange fidelity. The live acceptance test
must compare original and restored messages for sender/recipients, subject,
Unicode body, received/sent dates, read/unread state, attachments and their hashes,
inline images, and signed/encrypted examples where available. Confirm that no
message was sent and no original item changed. Check large-message limits and
throttling separately. Record unsupported cases explicitly.

A live sample round trip was completed on 2026-12-30: three native mail exports
were imported into a new folder, and the operator confirmed matching message
properties and attachments. This is a limited acceptance result for that sample;
large messages, signed/encrypted content, failures at scale and the other M365
workloads remain unverified. No tenant, account or item identifiers are recorded
here.

This branch remains a development prototype, not a replacement production backup
engine. The executable walkthrough is in [m365-native-lab.md](m365-native-lab.md).

## Second milestone: encrypted repository integration

The native lab can now initialize a separate local test repository, store the
validated capture as a native-format snapshot, list/reopen/verify snapshots, and
restore a pinned full snapshot ID directly from memory. It reuses existing
content-defined chunking, deduplication, compression, AES-256-GCM encryption,
repository locks and snapshot commit rules. No repository format change is made.

A dedicated marker and matching repository ID prevent these lab commands from
adopting ordinary existing repositories. Initialization requires a new directory
and a new private recovery-key file outside it. All data is flushed before the
snapshot is published. Recovery reads and validates the whole sample before
contacting Microsoft and does not create decrypted temporary mail files.

Repository init/store/list/verify and repository-based restore plans make no
Microsoft calls. Actual restore still requires the lab's explicit apply,
tenant confirmation and a new durable journal. `latest` is permitted for review;
a mailbox write requires the full snapshot ID returned by the reviewed plan.

Tests cover encrypted reopen/round-trip, content reuse across snapshots, private
key handling, refusal to adopt existing repositories, failed pack writes not
publishing snapshots, corrupted storage stopping before tenant writes, and
restoring with the original capture unavailable. A subsequent single-message
portal restore from an encrypted snapshot passed the operator's content check;
the narrower live attachment test is still tracked separately.

The [recovery workspace contract](m365-recovery-workspace.md) defines the UI
requirements: real stored-data navigation, timeline, search, preview, selection
and direct tenant restore.

## Third milestone: stored-data mail workspace

The separate `portal` lab command now serves a real three-pane mail browser from
the dedicated encrypted snapshots. A `capture-readable` command records native
extended properties and a bounded plain-text body, requiring the listed item ID
and change key on every property read and on the subsequent export. Both readable
metadata and the opaque restore bytes commit together. No parsing of export bytes
or guessed Outlook/native ID conversion is used. If the native plain-text body
property is absent, a read-only Graph message request asks for a text body. That
response must prove exact item-ID and change-key equality with the native item;
otherwise the capture aborts. Omitted bodies or a wrong content type also fail the
new capture. Version-3 captures also collect the original HTML through a second
Graph message-body read, bound to the same exact native ID/change key. Text and
HTML are stored separately and encrypted; neither is used in place of the native
restore payload. Version-1 and version-2 captures keep working with explicit
unavailable-preview states where appropriate.

The workspace supports account navigation, exact capture-point selection, scoped
search, sorting, attachment-presence filtering, multi-selection, plain-text
previews and a visible basket. Version-3 points offer original formatted HTML
with remote images/styles/fonts, plus a plain-text toggle. HTML runs in an
opaque-origin, script-disabled sandboxed iframe with per-item preview authority;
it is never inserted into the portal DOM. Remote content is enabled at the
operator's explicit request and remains a live reference. Browse mode makes no
Microsoft calls and tenant writes are disabled by default. Explicit restore mode uses the configured
certificate application and a destination allowlist. A reviewed one-use plan
pins the full snapshot, tenant, source items and destination; the worker reloads
and verifies the snapshot before writing. Progress is driven by durable journal
phases, distinguishing acknowledged imports from independent verification.
Cancellation stops remaining work without deleting already-created items or
replaying uncertain imports.

This is an isolated owner-operated prototype reached through an SSH tunnel, with
loopback-only binding, an expiring temporary login, same-origin/CSRF checks and
no console or production service integration. It is still bounded to mail samples
and 200 catalog points. There is no attachment download, MIME export/preview,
`cid:` image resolution, full mailbox tree or other service adapter yet. Automated tests cover encrypted
catalog data, source-version binding, selection, authorization boundaries,
expiry/replay, cancellation and uncertainty. Browser testing uses synthetic
snapshots and a mock restore callback, not a live Microsoft mutation. A subsequent
live browse test confirmed three real message rows, subjects, sender/recipient
metadata, dates, search and selection, but found all three plain-text bodies
absent from the native properties. The next live test confirmed that the
version-checked Graph fallback displays captured message text. Formatted HTML
has passed browser checks on synthetic encrypted snapshots, including remote
image/style loading and blocked inline/remote JavaScript; real-tenant HTML
capture subsequently passed a live browse check for three messages, including
formatted content, remote images and the text toggle. A single-message portal
restore from the encrypted snapshot was acknowledged by Microsoft; the operator
then confirmed the restored message's dates, addressing, body and formatting.
These are limited sample results, not a production or full-fidelity certification.
A real file-attachment hash comparison remains a separate acceptance gate.

The read-only `verify-attachments` lab command now checks a completed journal
against its exact encrypted snapshot and compares live source/restored file
attachments using SHA-256. The source must still match its captured change key,
and both messages must remain stable during verification. Unsupported attachment
types, incomplete evidence, empty attachment sets and changed content cannot pass.
The report is explicitly file-scoped and does not change portal counters.

## Subsequent implementation boundaries

### Credentials and authority

Introduce a tenant credential object used by both collection and restore,
identified by tenant, application and certificate version. Encrypt private key
material with the existing secrets infrastructure. Only the assigned trusted
agent receives it. Rotation must support overlapping certificates and retain an
audited trail. Existing client-secret jobs keep working until explicitly migrated.

The console restores with its existing permission checks and step-up confirmation.
Record the console actor, application, tenant, agent, source point, item selection,
destination, created objects and per-item outcome. Setup grants only permissions
required for the selected services; combining backup and restore on one app gives
that app write authority and must be stated during setup.

### Capture and independent progress

Use bounded per-resource workers and durable checkpoints for mailboxes, drives,
calendars, contacts and libraries. Persist delta state where an API supports it;
use explicit reconciliation where it does not. Native mailbox IDs and ordinary
Outlook API IDs must never be treated as interchangeable. Prove any ID mapping
before combining native exports with Outlook delta queries or MIME previews.

Capture item content and metadata as one committed logical version. A missing,
changed or failed export is an error, not an apparently complete backup. A new
restore point must not discard a previously recoverable item because capture of
its replacement failed. Measure throughput, throttling and the cost of retaining
both readable MIME and native opaque data before choosing the final schema.

### Versioned item catalog and repository

Keep the existing repository primitives. Introduce explicit M365 item-format
markers and versioned manifests linking service, stable item identity, source
container, metadata version, opaque restore payload, optional readable preview,
and capture state. Commit checkpoints and restore points only after referenced
payloads are durable. Retention and deletion operate on committed restore points.

Existing EML/ICS/vCard and drive snapshots remain readable and downloadable.
There is no invented EML-to-opaque conversion. A legacy item lacking a native
restore payload must show its available actions honestly; it must not appear
natively restorable. Existing official legacy restore capabilities remain
separate until a deliberate migration decision is made.

### Recovery workspace

Meet the acceptance criteria in [m365-recovery-workspace.md](m365-recovery-workspace.md).
Build the account/service tree, timeline, searchable item catalog, preview pane,
selection basket, destination picker and restore progress on the same item model
that capture writes. Keep API credentials, agents and transport details in setup
and administration. Show recoverability and meaningful errors per item.

OneDrive/SharePoint, calendar and contact restore adapters must prove their own
application-auth paths, destination permissions and non-destructive behavior.
Calendar import must explicitly test invitations, reminders, recurring events and
exceptions before enabling it. Mail success does not imply those services work.

### Delivery gates

1. Isolated native mail proof and real-tenant acceptance.
2. Credential model and manual capture into a separate test repository.
3. Catalog and recovery workspace backed by actual captured items.
4. Checkpointing, incremental scheduling and fault-injection tests.
5. Explicit migration controls, recovery tests, retention tests and operational
   acceptance before any production job is changed.

## Primary references

- [Certificate credentials](https://learn.microsoft.com/en-us/entra/identity-platform/certificate-credentials)
- [Mailbox discovery](https://learn.microsoft.com/en-us/graph/api/usersettings-list-exchange?view=graph-rest-1.0)
- [Native folders](https://learn.microsoft.com/en-us/graph/api/mailbox-list-folders?view=graph-rest-1.0)
- [Native items](https://learn.microsoft.com/en-us/graph/api/mailboxfolder-list-items?view=graph-rest-1.0)
- [Export items](https://learn.microsoft.com/en-us/graph/api/mailbox-exportitems?view=graph-rest-1.0)
- [Create native folder](https://learn.microsoft.com/en-us/graph/api/mailbox-post-folders?view=graph-rest-1.0)
- [Import items](https://learn.microsoft.com/en-us/graph/import-exchange-mailbox-item)
- [API scope and limitations](https://learn.microsoft.com/en-us/graph/api/resources/mailbox-import-export-api-overview?view=graph-rest-1.0)


## Fourth milestone: opt-in managed console path

Native test jobs can now use an agent-local named certificate profile and an
independent per-job repository namespace. Engine changes on an existing job are
refused. The live agent poll advertises support explicitly; older agents do not
receive a native job as though it were a legacy backup. Each managed run commits
one aggregate tree containing its resource catalogs and payload references, so
copy, retention and prune preserve the complete point. Partial captures carry
forward their last successful resource versions and skip retention.

The console opens the recovery workspace through its normal session and restore
permission middleware. A separate local portal token is not used in that mode.
Plans are operator-bound, confirmation uses the existing password/MFA/fresh-SSO
check, and the restore enters the durable run queue on the assigned source agent.
Repository read retries cannot retry queue insertion. The interface links to the
restore run and reports its acknowledgements and file/attachment checks. No
certificate private key or Microsoft access token is sent to the console.

Isolated tests cover credential profile boundaries, CSRF and step-up, actor
binding, snapshot ownership across copying/pruning and static template checks.
Database-backed acceptance is explicitly opt-in and remains unexecuted in this
environment. See the consolidated guide for the complete verification gates and
limits; this does not establish production readiness.
