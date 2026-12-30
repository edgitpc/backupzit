# M365 recovery workspace: product acceptance criteria

The redesign includes a dedicated recovery portal, launched from the backup
console and from an exact retained backup. Its minimum is the usable tree/list/
preview workflow already evaluated, extended with a coherent restore timeline,
search, selection and direct tenant recovery. A type-selection landing page or
an unconnected visual mockup is not an accepted implementation.

These are full-product acceptance requirements. The isolated native-mail lab now
implements a first mail workspace over dedicated encrypted test snapshots:
account navigation, capture-time selection, searchable stored plain-text metadata,
preview, multi-selection, reviewed one-use restore plans, cancellation and item
outcomes. It is not yet a production console portal or a complete implementation
of this contract. Attachment downloads and inline `cid:` images, other workloads, full mailbox/folder
catalogs, console launchers/RBAC and large-scale capture remain to be implemented.
See [the lab walkthrough](m365-native-lab.md#8-browse-a-captured-native-mail-sample).

## Recovery workflow

1. Select the tenant and an account or SharePoint site. Agents, certificate paths,
   application IDs and repository addresses belong in administration, not the
   normal recovery flow.
2. Select Mail, OneDrive, SharePoint library, Calendar or Contacts.
3. Choose an exact retained restore point on a date/time timeline. Display its
   timezone, capture status and available services. A source may be unavailable
   now while its retained data remains recoverable.
4. Browse a folder tree and item list, search backed-up data, and preview items
   without leaving the portal. The portal reads the backup catalog, not the live
   tenant, when determining what can be recovered.
5. Select individual items or folders into a visible selection basket. Changing
   the restore point must not silently substitute different versions of those
   items. Show what selection is cleared or remapped.
6. Choose the original account/site or another allowed destination in the same
   tenant. Review item count, source point, target and destination behavior.
7. Confirm using console authorization. The configured application identity
   performs the restore without another Microsoft device-code sign-in.
8. Show per-item progress and outcomes, the created destination folders, warnings,
   failures and verification state. Preserve the audit trail and journal.

## Browse, search and preview

- Desktop layout: persistent account/service navigation, folder tree, sortable
  item list and preview pane. Use full available space without forcing a long
  restore-configuration form into the browsing area. Provide keyboard navigation
  and a usable layout when the window is narrower.
- Mail rows show subject, sender, received/sent time, attachment indicator and
  read/unread state. Opening an item shows recipients, body and attachment list.
  Offer safe attachment download and supported previews.
- HTML mail remains untrusted and is isolated from the portal in an opaque-origin
  iframe, with scripts disabled by both its sandbox and server CSP. The operator
  requested original formatting with remote images, styles and fonts enabled.
  This preference does not grant mail content access to portal credentials, API
  data or restore controls. Signed/encrypted messages and unsupported previews
  show an accurate explanation and available export actions.
- File rows show name, path, size, version/date and restore-point context for
  OneDrive and SharePoint. Calendar/contact views use appropriate event/person
  fields, not internal payload filenames.
- Search supports appropriate fields such as subject, sender, recipient, date,
  file name/path and attachment presence. Show whether results cover the current
  folder, account, restore point or wider catalog. Body search requires an actual
  indexed body: never imply coverage that does not exist.
- Previews and search results come from metadata/readable representations stored
  with the same captured version as the native restore payload. Native extended
  properties use the same item ID/change key. A fallback Graph message-body read
  must prove exact returned item-ID and change-key equality with that native
  version before either its plain text or original HTML can be committed. Failed compatibility is an
  error, not permission to guess a mapping or search by subject/date. Other ID
  formats or MIME adapters need their own validated interoperability path. Do
  not parse or reconstruct opaque export data to fake a preview.

## Recovery and operational guarantees

- Restoration initially creates new destination containers. Overwrite, replace,
  delete or message-send behavior requires a separate deliberate product decision.
- Source and destination tenant identity, operator rights, retained-point state
  and the assigned trusted agent are validated server-side. The selection in the
  reviewed plan is bound to the exact snapshot and chosen item versions.
- Distinguish selected, submitted/acknowledged, verified, skipped and failed items.
  A successful HTTP response alone is not a full fidelity verification claim.
- An uncertain write is visible and is not automatically replayed. Cancellation
  leaves an accurate record of what may already have been created.
- Expired points, missing payloads, damaged repositories, unavailable storage and
  legacy items without native restore data have explicit states and honest actions.
- Native and legacy formats remain distinguishable. Existing backups stay readable
  and downloadable; a missing native payload is never presented as restorable
  through Graph Mailbox Import.
- Audit, role checks and step-up confirmation apply equally to portal and console
  entry points. Opening or previewing a point never queues a backup or restore.

## UI acceptance before release

Exercise the portal against actual stored captures, including multiple accounts,
services, folders and restore points. Test search scope, pagination, selection
across pages, switching versions, deleted items, empty and failed states, preview
escaping, attachment handling, role restrictions, destination selection,
cancellation and partial failure. Verify restored content independently.

The native-mail lab validates the transport foundation only. Production-scale
capture, readable catalog data, the portal and other workload adapters remain
separate delivery gates in [m365-native-redesign.md](m365-native-redesign.md).
