# Native Microsoft 365 mail lab

This standalone test is the first milestone of the [M365 redesign](m365-native-redesign.md).
It does not replace a server/agent binary, connect to the BackupZit database,
start a backup job, or adopt an ordinary existing BackupZit repository. Repository
commands accept only a dedicated new encrypted native-mail test repository. Run it on the
isolated test machine. No service needs to be stopped or unmasked.

## 1. Build and verify

From the `codex/m365-native-redesign` checkout, using the Go version in `go.mod`:

```sh
go test -race ./internal/m365native ./tools/m365-native-lab -count=1
go vet ./internal/m365native ./tools/m365-native-lab
go build -o /root/backupzit-m365-native-lab ./tools/m365-native-lab
/root/backupzit-m365-native-lab help
```

The tests use only local mock Microsoft endpoints and synthetic item bytes.
Passing them is not a real-tenant restore result.

## 2. Configure one application and certificate

Use the existing backup application. Add the certificate to that same app and
leave its existing client secret and read permissions in place, so scheduled
production backups can continue.

Generate a certificate and private key on the test machine:

```sh
install -d -m 0700 /root/m365-native-auth
openssl req -x509 -newkey rsa:3072 -sha256 -nodes -days 365 \
  -keyout /root/m365-native-auth/key.pem \
  -out /root/m365-native-auth/cert.pem \
  -subj '/CN=BackupZit M365 native lab'
chmod 0600 /root/m365-native-auth/key.pem
```

In Entra, open the selected application:

- **Certificates & secrets -> Certificates -> Upload certificate**: upload
  `cert.pem` (the public certificate). Keep `key.pem` on the test machine.
- **API permissions -> Microsoft Graph -> Application permissions**: add the
  permissions below and grant administrator consent.

| Permission | Lab use |
| --- | --- |
| `User.Read.All` | Resolve a user's native primary mailbox ID |
| `MailboxFolder.ReadWrite.All` | List native folders and create the new restore folder |
| `MailboxItem.Read.All` | List source native mail items |
| `MailboxItem.ImportExport.All` | Export opaque item data and create import sessions |

These grants apply to the application, including its other credentials. Adding a
new certificate does not confine the new permissions to that certificate. The
lab restricts its own writes to a new mail folder; the application permissions
are broader. No IMAP permission, public-client flow, delegated user login,
Exchange PowerShell service-principal registration or Microsoft 365 Backup
Storage billing policy is used by this test.

Set only identifiers and local file paths in the shell:

```sh
export BACKUPZIT_LAB_TENANT='YOUR-TENANT-GUID'
export BACKUPZIT_LAB_APPLICATION='YOUR-APPLICATION-GUID'
export BACKUPZIT_LAB_CERTIFICATE='/root/m365-native-auth/cert.pem'
export BACKUPZIT_LAB_PRIVATE_KEY='/root/m365-native-auth/key.pem'
```

No secret, access token or certificate private key is passed on the command line.
Use an existing test mailbox or a deliberately prepared test folder at the
mailbox root containing 2-3 small emails, including one with an attachment. The lab accepts only mail
item classes beginning with `IPM.Note`; meeting requests and other item classes
are not part of this first test.

## 3. Discover the source and capture a sample

```sh
/root/backupzit-m365-native-lab discover --user 'source@example.com'
```

Copy the returned `primaryMailboxId` exactly. Do not construct it from the UPN
or reuse an Outlook `/messages` or `/mailFolders` ID.

```sh
/root/backupzit-m365-native-lab folders --mailbox 'MBX:RETURNED-ID'
/root/backupzit-m365-native-lab items \
  --mailbox 'MBX:RETURNED-ID' --folder 'NATIVE-TEST-FOLDER-ID' --limit 3
/root/backupzit-m365-native-lab capture \
  --mailbox 'MBX:RETURNED-ID' --folder 'NATIVE-TEST-FOLDER-ID' --limit 3 \
  --dir /root/m365-native-sample
```

`capture` takes at most the first `--limit` items returned for that folder. It
reads from Microsoft 365 and creates a new local directory. That directory must
not already exist. Nothing is written into the tenant during capture.

The directory contains `manifest.json` and one `.fts` file per exported item.
The files contain sensitive, unencrypted mail data and are for the isolated lab,
not a production backup format. The final product will use the encrypted
BackupZit repository. A manifest is written only after all exports succeed.
An incomplete capture has no valid manifest and must not be used for restore.

## 4. Review the offline plan

```sh
/root/backupzit-m365-native-lab plan \
  --dir /root/m365-native-sample --destination 'target@example.com'
```

This validates every file, digest and manifest without any Microsoft call or
certificate credential. It displays the tenant, source, destination and count.

## 5. Restore only after reviewing the plan

```sh
/root/backupzit-m365-native-lab restore \
  --dir /root/m365-native-sample --destination 'target@example.com' \
  --journal /root/m365-native-restore-1.jsonl \
  --confirm-tenant "$BACKUPZIT_LAB_TENANT" --apply
```

This resolves the destination in the authenticated tenant, creates a new folder
named `BackupZit lab <UTC time> <random suffix>`, and imports each item in
`create` mode. It never uses import-update, sends messages, or deletes/moves
existing items. The journal path must be new; results include the new folder ID,
name, restored count and journal location. Import URLs and credentials are
memory-only and absent from the journal.

If a request fails, inspect the new folder and journal before doing anything
else. An `importing` entry without an `imported` entry can mean the item was
created but the response was lost. There is deliberately no automatic replay or
automatic tenant cleanup. Running restore again creates another new folder.

## 6. Record acceptance results

Compare original and restored examples in Outlook:

- Subject, sender, recipients, Unicode body, sent and received dates.
- Read/unread state, attachments, filenames, sizes and attachment hashes.
- Inline images and signed/encrypted examples where applicable.
- No messages sent, no originals changed, and all imported items located in the
  new folder. Record any differences and warnings.

The lab does not yet automatically compare Outlook MIME content or message
properties. Its local tests prove byte preservation by our code, not Exchange's
interpretation of those bytes. Real-tenant fidelity remains unverified until
this procedure is completed.

## Limits and cleanup

The sample is bounded to 20 items, 128 MiB response/total decoded payload, and
10,000 folders with a 1,000-page traversal bound. Pagination outside the selected
mailbox, untrusted import hosts, redirects, expired import sessions, changed
source items, missing exports and corrupt local bytes are rejected. Continuation
links accept equivalent URL escaping, API-label casing and slash/OData quoted keys, while matching
the exact case-sensitive mailbox and folder IDs and preserving the opaque query. A rejected
URL reports only its redacted structure, without resource IDs or query values. Larger
items and production-scale checkpointing are later milestones.

Cleanup is manual: remove only the explicitly named lab restore folder after
review, then the local sample/journal files when no longer needed. Removing an
uploaded lab certificate revokes that credential for future tokens; existing
access tokens may remain valid until expiry. Do not remove a production client
secret or application permission without checking which jobs use it.


## 7. Store and verify the sample in an encrypted test repository

This second milestone reuses BackupZit's existing repository format. The commands
below operate on local files only and make no Microsoft calls. Keep the existing
capture until the encrypted-snapshot restore has passed its own acceptance test.

Initialize a NEW test directory and a NEW private recovery-key file:

```sh
/root/backupzit-m365-native-lab repo-init \
  --repo /root/m365-native-test-repository \
  --key-file /root/m365-native-auth/repository.key
```

The generated key is not printed. Its file is created with mode 0600, outside
the repository. Retain that key securely: it is required to reopen the test
repository. Existing directories or keys are refused; they are never overwritten.
Do not add the marker manually to a production or other existing repository.

Store the already validated sample:

```sh
/root/backupzit-m365-native-lab repo-store \
  --dir /root/m365-native-sample \
  --repo /root/m365-native-test-repository \
  --key-file /root/m365-native-auth/repository.key

/root/backupzit-m365-native-lab repo-verify \
  --repo /root/m365-native-test-repository \
  --key-file /root/m365-native-auth/repository.key \
  --snapshot latest
```

Store returns the full snapshot ID and new/reused blob counts. Verification
reopens the repository, decrypts and reads the complete selected capture, checks
its schema, sizes and digests, and returns the verified item count and bytes.
This verifies the selected native capture, not unrelated data in a repository.

Running `repo-store` again on the identical sample creates another snapshot while
reusing its content. `newBlobs` and `newBytes` should be zero on that second store;
new encrypted snapshot metadata still occupies some storage. `repo-list` lists
these snapshots. Its `files` count includes the capture manifest as well as the
mail payload files.

Review and restore an exact stored snapshot:

```sh
/root/backupzit-m365-native-lab plan \
  --repo /root/m365-native-test-repository \
  --key-file /root/m365-native-auth/repository.key \
  --snapshot FULL-SNAPSHOT-ID --destination 'target@example.com'

/root/backupzit-m365-native-lab restore \
  --repo /root/m365-native-test-repository \
  --key-file /root/m365-native-auth/repository.key \
  --snapshot FULL-SNAPSHOT-ID --destination 'target@example.com' \
  --journal /root/m365-native-restore-from-repository-1.jsonl \
  --confirm-tenant "$BACKUPZIT_LAB_TENANT" --apply
```

The repository is read under a lock, and the entire sample is validated before
any mailbox write. Decrypted payloads stay in memory instead of temporary files.
`restore --repo` requires the full snapshot ID; `latest` and prefixes cannot
silently change a reviewed source. The same new-folder behavior and per-item
journal apply. Repeat the message-property/attachment comparison after this test.

This adapter currently accepts a local repository directory only. Direct SMB and
other backend configuration, scalable native capture, tenant credential
management and the recovery portal are later integration milestones. The
128 MiB / 20-item sample bounds still apply.

## 8. Browse a captured native mail sample

The isolated lab now includes a recovery workspace. It reads real, verified
snapshots from the dedicated encrypted test repository, without querying the
live tenant while browsing. It is not installed into the production console.

A version-1 capture has no readable message catalog. It remains restorable but
shows an honest preview-unavailable state. To see subjects, senders, dates, flags,
display recipients and a plain-text body, capture a **new** version-3 sample:

```sh
/root/backupzit-m365-native-lab capture-readable \
  --user user@example.com --folder "$LAB_FOLDER_ID" --limit 3 \
  --dir /root/m365-native-readable-sample

/root/backupzit-m365-native-lab repo-store \
  --dir /root/m365-native-readable-sample \
  --repo /root/m365-native-test-repository \
  --key-file /root/m365-native-auth/repository.key
```

The repository and external key must first have been created with `repo-init`
as described above. Existing captures are not enriched in place or overwritten.
The command prints a summary, not private message subjects or bodies.

Readable fields first come from native
`mailboxItem.singleValueExtendedProperties`, not from parsing the opaque payload.
Every property response must return the original native item ID and change key.
The export must then return the same key before the manifest commits. If the
source changes, capture fails instead of attaching a current preview to older
content. Numeric property IDs are compared by type and hexadecimal value, so
padding such as `String 0x37` / `String 0x0037` does not change identity. A
mismatched property still fails; diagnostics show only its type/hex identifier
or a redacted format marker, never the property value. For this small proof,
properties are read individually using documented `eq` filters; this is not the
final high-throughput collector.

The first live workspace test showed that native `String 0x1000` was absent for
three ordinary messages even though their metadata was readable. When that
property is absent, capture now reads
`GET /users/{source}/messages/{item}?$select=id,changeKey,body` with
`Prefer: outlook.body-content-type="text"`. This uses the same application's
existing `Mail.Read` permission. A fallback body is accepted **only** if the
returned ID exactly equals the native item ID, its nonempty change key exactly
equals the native version, and its body explicitly has type `text` and a content
value. A genuinely empty text body is valid. An invalid ID, identity/version
mismatch, omitted body, an unexpected content type for that request, denied
request or network failure aborts the new capture. There is no guessed ID conversion or subject/date lookup.
This runtime compatibility check must pass for each item; compatibility is not
assumed for every native/Outlook identifier format.

New readable captures also request the original HTML body through the same
Graph message endpoint with `Prefer: outlook.body-content-type="html"`. This
separate response must again match the exact native item ID and change key, and
must explicitly have type `html`. An empty HTML body is distinguishable from a
missing response. A mismatch prevents the complete capture from committing.
Version 3 stores text and original HTML as separate fields in the encrypted
manifest. Existing version-1 and version-2 snapshots remain supported; older lab
binaries intentionally cannot read version 3 and must be stopped before updating.

Plain text is bounded to 128 KiB and HTML to 256 KiB per message, with explicit
truncation states. The manifest bound is now 32 MiB for the lab's maximum 20-item
sample; captures exceeding it fail instead of silently omitting data. Summaries
report `bodiesAvailable`, `bodiesWithText`, `bodiesTruncated`,
`htmlBodiesAvailable` and `htmlBodiesTruncated`, never private content. Old points
are not overwritten: a new capture/snapshot is required for original HTML.
To/Cc are display-recipient properties, not a complete SMTP recipient catalog.
Attachment presence comes from message flags. Individual attachment download and
`cid:` inline-image resolution remain unavailable; the native restore payload
still contains original attachments unchanged.

The preview defaults to **Formatted HTML**, with a **Plain text** toggle. HTML
is served in its own opaque-origin iframe with both an empty iframe sandbox and
an HTTP CSP sandbox. JavaScript, forms, nested frames, plugins and portal access
are disabled. Remote HTTP/HTTPS images, styles and fonts are explicitly enabled
according to the operator's requested policy. These remote assets are live
references, not frozen or cached backup content, and may change or disappear.

The parent portal never inserts email HTML into its DOM. A preview-only ticket
is bound to the exact snapshot and item, expires with the workspace process
session, and grants no portal API or restore authority. It is not the session
cookie or CSRF token. The preview sends no referrer and cannot read the parent
portal. Opaque-origin/cross-site requests to the portal API are rejected. Opening
HTML still performs no Microsoft calls and never modifies a mailbox.

### Start in browse mode

On the isolated Linux test machine, run in the foreground:

```sh
/root/backupzit-m365-native-lab portal \
  --repo /root/m365-native-test-repository \
  --key-file /root/m365-native-auth/repository.key
```

From the operator's computer, open a separate terminal and create a tunnel:

```sh
ssh -N -L 8787:127.0.0.1:8787 operator@TEST-MACHINE
```

Open `http://127.0.0.1:8787`, enter the temporary workspace token printed by the
lab process, choose the source account and an exact restore point, then browse,
search, preview and select captured messages. Keep the token private. The
listener accepts only `127.0.0.1`, requires its exact Host/Origin, and expires
after one hour. Ctrl+C stops it; no service, production job or database changes.
Use the same local/remote port so the origin check remains exact.

The page has account/service navigation, capture-time selection with a full
snapshot identity, a mail list, plain-text preview, sorting, attachment-presence
filter and a visible selection basket. Search covers only messages captured in
the selected point/folder, including stored plain text; missing/truncated bodies
are not advertised as fully searchable. Changing restore points clears selection.
Other services are visibly unavailable until their own capture/restore adapters
are implemented. This is a maximum-20-item mail sample, not the existing full
production mailbox backup. The lab catalog currently permits at most 200 points.

### Enable reviewed tenant restores in the lab

After browse-mode acceptance, stop the lab process and start it with the same
certificate environment, explicit allowed destinations and a private journal
directory:

```sh
/root/backupzit-m365-native-lab portal \
  --repo /root/m365-native-test-repository \
  --key-file /root/m365-native-auth/repository.key \
  --allow-restore --destinations user@example.com \
  --journal-dir /root/m365-native-portal-journals
```

Select messages, choose an allowed destination and review the plan. Confirmation
uses a one-use, ten-minute plan held on the server that pins the full snapshot,
source item IDs, tenant and destination. Client-supplied replacements are rejected.
All payloads are revalidated before the first Microsoft request. The application
creates a new folder and imports only the selected native payloads; there is no
Microsoft device-code sign-in, send, overwrite or deletion operation.

Progress distinguishes pending, submitted, acknowledged, uncertain and
not-attempted messages. **Acknowledged is not independently verified.** Journal
entries are synced before and after mutations, bind the snapshot and source
items, and omit import URLs/tokens. Only one restore can run at once. Stop
remaining items requests cancellation; it does not roll back already-created
objects and never automatically replays an uncertain import. Closing the process
cancels the worker and waits for it to record its final state. In-memory plan/run
history resets on restart; durable JSONL journals remain for inspection.

This owner-operated, SSH-tunneled prototype does not replace console RBAC, an
administrative credential store or a production recovery audit UI. Those remain
integration gates, as do all other M365 services and larger captures. Live readable
property capture and the repository-to-tenant selection flow must be accepted
against the test tenant before any production integration.

Primary references:

- [Native mailbox item properties](https://learn.microsoft.com/en-us/graph/api/resources/mailboxitem?view=graph-rest-1.0)
- [Read native item extended properties](https://learn.microsoft.com/en-us/graph/api/singlevaluelegacyextendedproperty-get?view=graph-rest-1.0)
- [Plain-text body property](https://learn.microsoft.com/en-us/office/client-developer/outlook/mapi/pidtagbody-canonical-property)
- [Message flags](https://learn.microsoft.com/en-us/office/client-developer/outlook/mapi/pidtagmessageflags-canonical-property)
- [Read a message and request a plain-text body](https://learn.microsoft.com/en-us/graph/api/message-get?view=graph-rest-1.0)

## 9. Verify a real file attachment after a portal restore

Use a message with an actual file attachment, not only externally hosted images.
Capture it into a new snapshot, restore that exact point, and retain the portal's
completed JSONL journal. Keep the source message unchanged during this test.

```sh
/root/backupzit-m365-native-lab verify-attachments \
  --repo /root/m365-native-test-repository \
  --key-file /root/m365-native-auth/repository.key \
  --snapshot FULL-SNAPSHOT-ID \
  --journal /root/m365-native-portal-journals/restore-EXACT-RUN-ID.jsonl
```

This command uses the same certificate environment and makes only read requests
to Microsoft 365. It loads the exact encrypted snapshot and validates a private,
completed journal containing the selected source IDs, acknowledged target IDs,
confirmed native folder, snapshot and tenant. It confirms target membership using
the native folder API, without assuming native and Outlook folder IDs match.

The live source message must still have its captured change key. Source and
restored message versions must remain stable throughout the reads. The command
compares file attachment bytes with SHA-256, together with filename, MIME type,
inline state, content ID and actual decoded length. IDs assigned to attachments
by the mailbox and provider-reported object sizes are not compared. Duplicate
filenames are matched as a multiset rather than collapsed into one file.

The report contains counts, byte totals and a pass/fail result, not private file
contents or names. A passing test with `regularFilesCompared` greater than zero
establishes file-attachment recovery for that sample. Zero attachments cannot
pass. Item/reference attachments, incomplete payloads, continuation pages,
changed messages or mismatched hashes fail rather than being silently omitted.
This lab checker is limited to 100 file attachments per message on one response
page and 128 MiB of decoded data across both sides of the comparison.

This is not full MAPI/message fidelity verification, a replacement for content
review, or a change to the portal's verification counter. The separate CLI report
records the scope of the file comparison. It cannot verify an old snapshot by
substituting a source message that has changed since that snapshot.

Reference: [List message attachments](https://learn.microsoft.com/en-us/graph/api/message-list-attachments?view=graph-rest-1.0).
