# Microsoft 365 subsystem redesign

Status: isolated feasibility implementation on upstream v0.85.0. No production
server, agent, job, database migration, repository format or UI is changed.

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
together. This is a new subsystem, not another layer on the discarded portal.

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

Until that test passes, this branch is a feasibility prototype. Do not deploy it
as a replacement backup engine or describe it as a complete restore solution.
The executable walkthrough is in [m365-native-lab.md](m365-native-lab.md).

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
