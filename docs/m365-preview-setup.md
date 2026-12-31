# Native Microsoft 365 archived previews

The recovery portal previews captured files and calendar metadata. It never
sends documents to Office Online, Google, or another external viewer and makes
no Graph API request for these previews. Restore and download always use the
archived original, not the derived preview.

## Console-server packages

On the isolated Debian test console, install the distro packages:

```sh
apt-get update
apt-get install --no-install-recommends \
  bubblewrap poppler-utils \
  libreoffice-writer libreoffice-calc libreoffice-impress \
  imagemagick fonts-dejavu-core fonts-liberation
```

No additional Entra permissions, agent changes or repository migration are
required. These packages belong on the **console server**, which renders the
preview, not on every backup agent.

Conversions require Linux user namespaces for bubblewrap. If the service's
sandbox or host policy forbids them, the portal fails closed and leaves the
original downloadable. Do not remove service hardening or run the converter
without its sandbox to make a preview work. Debian's registry links into `/etc/libreoffice`; the sandbox supplies the installed
vendor registry defaults from `/usr`, rather than exposing site LDAP/registry
overrides. The opt-in acceptance test has a synthetic Office-startup preflight
with bounded diagnostics; production preview errors do not reveal stderr.

## Formats and behavior

| Format | Preview |
| --- | --- |
| PDF | Raster pages, previous/next and zoom; Poppler required |
| DOC/DOCX, XLS/XLSX, PPT/PPTX | Local LibreOffice PDF conversion, then raster pages |
| ODT/ODS/ODP, RTF | Same local document conversion |
| JPEG, PNG, GIF | In-process raster preview; JPEG EXIF orientation applied |
| WebP, AVIF, BMP, ICO, TIFF, HEIC/HEIF | Sandboxed ImageMagick conversion; installed codecs required |

Animated/multi-image files show the first image. PDFs/documents expose at most
200 preview pages; the full original remains downloadable. Input files are
limited to 32 MiB for inline previews. Native JPEG/PNG/GIF decoding is limited
to 24 million pixels and downscaled to a maximum 1600-pixel edge. Page images
are bounded to 16 MiB. Password-protected or damaged documents and unsupported
formats show a download fallback. Spreadsheets use LibreOffice's print layout;
they are not an interactive spreadsheet editor. Fonts and page layout can
differ from Microsoft Office. PDF/Office previews are raster images, not a
selectable-text editor.

In OneDrive and SharePoint, opening a supported file starts its preview. For
mail attachments, use **Preview** beside the download link and **Back to
message** to return. Leaving a file cancels its pending preview request.

Temporary files use private directories and are not written into the backup
repository. Each workspace caches at most three files for five minutes and at
most three rendered pages per file; old entries are evicted and remaining files
are removed when the workspace closes. Conversion concurrency is bounded across
workspaces. Subprocesses use a cleared environment, private writable work area,
read-only system binaries, no network namespace access to the host, CPU/memory/
file-size limits and timeouts. Office macro security is set to the highest
level in a new private profile. Only raster PNG data is served inline.

## Calendar

Calendar resources offer **Month**, **Week**, and **List**, a date picker,
previous/next period, and Today. Month views use their actual 4–6-week span.
Calendar browsing starts full-width; selecting an event opens its captured
details alongside it. **Hide event details** restores the full-width calendar.
Multi-day/all-day events and cancellations remain visible. Dates are displayed
in the browser's timezone where the captured zone is recognized; unknown zones
are flagged as captured wall time rather than silently assumed to be UTC.

Recurring schedules are derived from captured recurrence rules. They may not
reflect exceptions when the capture does not expose their relationship to the
series. The portal displays this limitation. Selecting a projected occurrence
selects the captured series for restore, not a newly invented occurrence.
**List** always gives access to captured items, including those without readable
date metadata. Calendar projection has bounded work/output; a limit produces a
visible warning instead of unbounded expansion.

## Validation

Run normal Go workspace tests and these dependency-free JavaScript tests:

```sh
go test -race ./internal/m365workspace -count=1
node internal/m365workspace/calendar_test.js
node internal/m365workspace/workspace_navigation_test.js
```

After installing the Linux packages, run the opt-in converter acceptance test
as an unprivileged user from that user's source checkout:

```sh
BACKUPZIT_PREVIEW_ACCEPTANCE=1 go test ./internal/m365workspace \
  -run '^TestLocalPreviewConvertersAcceptance$' -count=1 -v
```

That test uses synthetic PDF/DOCX/XLSX/PPTX files and local PNG/WebP/TIFF data;
it does not contact Microsoft or read a production repository. The test should
also be complemented with a real captured file in the test console because the
systemd service can impose additional namespace restrictions.

References:

- LibreOffice command-line conversion and private profiles:
  https://help.libreoffice.org/latest/en-US/text/shared/guide/start_parameters.html
- Bubblewrap isolation options:
  https://github.com/containers/bubblewrap/blob/main/bwrap.xml
- Microsoft Graph recurrence patterns:
  https://learn.microsoft.com/en-us/graph/api/resources/recurrencepattern
