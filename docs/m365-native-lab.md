# Native Microsoft 365 mail lab

This standalone test is the first milestone of the [M365 redesign](m365-native-redesign.md).
It does not replace a server/agent binary, connect to the BackupZit database,
start a backup job, or open any existing BackupZit repository. Run it on the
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
