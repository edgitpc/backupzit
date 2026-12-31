package m365workspace

// File previews read an authenticated, pinned archive selection. Original files
// are never served inline: raster images are generated locally, with no document
// scripts, links, macros or external viewers executing in the portal.
import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/max-zit/backupzit/internal/m365native"
)

const previewSourceLimit = 32 << 20
const previewOutputLimit = 16 << 20
const previewPixelLimit = 24_000_000
const previewPageLimit = 200

var previewConversionSlots = make(chan struct{}, 2)

var errPreviewSize = errors.New("file exceeds the 32 MiB inline-preview limit; download the original instead")

type filePreviewEntry struct {
	dir, name, kind   string
	pages, totalPages int
	created           time.Time
	rendered          map[int]string
	expiry            *time.Timer
}
type previewCache struct {
	mu      sync.Mutex
	entries map[string]*filePreviewEntry
}
type limitWriter struct {
	out       io.Writer
	remaining int64
}

func (w *limitWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, errPreviewSize
	}
	n, e := w.out.Write(p)
	w.remaining -= int64(n)
	return n, e
}

func previewKind(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif":
		return "image"
	case ".webp", ".avif", ".bmp", ".ico", ".tif", ".tiff", ".heic", ".heif":
		return "photo"
	case ".pdf":
		return "pdf"
	case ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx", ".odt", ".ods", ".odp", ".rtf":
		return "office"
	}
	return ""
}
func previewKey(ref, id string, index int) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d", ref, id, index)))
	return hex.EncodeToString(h[:])
}
func previewSelection(r *http.Request) (ref, id string, index int, err error) {
	q := r.URL.Query()
	ref, id, index = q.Get("snapshot"), q.Get("item"), -1
	if !fullID(ref) || id == "" || len(id) > 4096 {
		return "", "", 0, errors.New("select a full archived restore point and item")
	}
	if q.Has("attachment") {
		index, err = strconv.Atoi(q.Get("attachment"))
		if err != nil || index < 0 || index >= 10000 {
			return "", "", 0, errors.New("invalid attachment selection")
		}
	}
	return
}
func (w *Workspace) selectedFile(ctx context.Context, ref, id string, index int) (string, error) {
	sample, e := w.load(ctx, ref)
	if e != nil {
		return "", errors.New("restore point unavailable")
	}
	found := false
	for _, it := range sample.Manifest.Items {
		if it.ID == id {
			found = true
			break
		}
	}
	if !found {
		return "", errors.New("item does not belong to this restore point")
	}
	if w.opts.Data != nil {
		v, e := w.opts.Data.Preview(ctx, ref, id)
		if e != nil || v == nil {
			return "", errors.New("file metadata unavailable")
		}
		if index >= 0 {
			if index < len(v.Attachments) && v.Attachments[index].Data != nil {
				return v.Attachments[index].Name, nil
			}
		}
		if index < 0 && v.Downloadable && v.Preview != nil {
			return v.Preview.Subject, nil
		}
	} else {
		p, e := m365native.LoadCollectionPoint(ctx, w.opts.Repository, w.opts.KeyFile, ref)
		if e != nil {
			return "", e
		}
		for _, it := range p.Items {
			if it.ID != id {
				continue
			}
			if index >= 0 && index < len(it.Attachments) && it.Attachments[index].Data != nil {
				return it.Attachments[index].Name, nil
			}
			if index < 0 && p.Resource.Mailbox == "" && !it.IsFolder {
				return it.Name, nil
			}
		}
	}
	return "", errors.New("select a captured drive file or downloadable attachment")
}
func (w *Workspace) copyPreviewFile(ctx context.Context, ref, id string, index int, out io.Writer) error {
	var e error
	if w.opts.Data != nil {
		_, e = w.opts.Data.Download(ctx, ref, id, index, out)
	} else {
		_, e = m365native.DownloadCollection(ctx, w.opts.Repository, w.opts.KeyFile, ref, id, index, out)
	}
	return e
}
func (w *Workspace) clearFilePreviews() {
	w.fileCache.mu.Lock()
	defer w.fileCache.mu.Unlock()
	for key, p := range w.fileCache.entries {
		if p.expiry != nil {
			p.expiry.Stop()
		}
		_ = os.RemoveAll(p.dir)
		delete(w.fileCache.entries, key)
	}
}
func (w *Workspace) prepareFilePreview(ctx context.Context, ref, id string, index int) (*filePreviewEntry, error) {
	// Revalidate the stored point even on a cache hit: expiration/removal and role
	// changes must not turn a raster cache into a separate authorization path.
	name, e := w.selectedFile(ctx, ref, id, index)
	if e != nil {
		return nil, e
	}
	kind := previewKind(name)
	if kind == "" {
		return nil, errors.New("this format has no inline preview; download the original")
	}
	if strings.ContainsAny(name, "\x00\r\n") {
		return nil, errors.New("invalid captured filename")
	}
	if kind != "image" {
		if e = previewTools(kind); e != nil {
			return nil, e
		}
	}
	key := previewKey(ref, id, index)
	for k, p := range w.fileCache.entries {
		if time.Since(p.created) > 5*time.Minute {
			if p.expiry != nil {
				p.expiry.Stop()
			}
			_ = os.RemoveAll(p.dir)
			delete(w.fileCache.entries, k)
		}
	}
	if p := w.fileCache.entries[key]; p != nil {
		return p, nil
	}
	if w.fileCache.entries == nil {
		w.fileCache.entries = map[string]*filePreviewEntry{}
	}
	if len(w.fileCache.entries) >= 3 {
		var oldest string
		var when time.Time
		for k, p := range w.fileCache.entries {
			if oldest == "" || p.created.Before(when) {
				oldest, when = k, p.created
			}
		}
		if old := w.fileCache.entries[oldest]; old.expiry != nil {
			old.expiry.Stop()
		}
		_ = os.RemoveAll(w.fileCache.entries[oldest].dir)
		delete(w.fileCache.entries, oldest)
	}
	dir, e := os.MkdirTemp("", "backupzit-file-preview-")
	if e != nil {
		return nil, errors.New("cannot create private preview workspace")
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(dir)
		}
	}()
	src := filepath.Join(dir, "source"+strings.ToLower(filepath.Ext(name)))
	f, e := os.OpenFile(src, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return nil, e
	}
	e = w.copyPreviewFile(ctx, ref, id, index, &limitWriter{out: f, remaining: previewSourceLimit})
	ce := f.Close()
	if e != nil {
		return nil, e
	}
	if ce != nil {
		return nil, ce
	}
	p := &filePreviewEntry{dir: dir, name: name, kind: kind, pages: 1, totalPages: 1, created: time.Now(), rendered: map[int]string{}}
	switch kind {
	case "image":
		target := filepath.Join(dir, "page-1.png")
		if e = rasterImage(ctx, src, target); e != nil {
			return nil, e
		}
		p.rendered[1] = target
	case "photo":
		tool := photoTool()
		coder := map[string]string{".webp": "WEBP", ".avif": "AVIF", ".bmp": "BMP", ".ico": "ICO", ".tif": "TIFF", ".tiff": "TIFF", ".heic": "HEIC", ".heif": "HEIC"}[strings.ToLower(filepath.Ext(name))]
		_, e = runPreviewTool(ctx, dir, tool, "-limit", "memory", "128MiB", "-limit", "map", "128MiB", "-limit", "disk", "64MiB", coder+":/work/"+filepath.Base(src)+"[0]", "-auto-orient", "-thumbnail", "1600x1600>", "-strip", "PNG:/work/page-1.png")
		if e != nil {
			return nil, e
		}
		p.rendered[1] = filepath.Join(dir, "page-1.png")
	case "office":
		if e = convertOfficePreview(ctx, dir, "/work/"+filepath.Base(src)); e != nil {
			return nil, e
		}
		fallthrough
	case "pdf":
		pdf := src
		if kind == "office" {
			pdf = filepath.Join(dir, "source.pdf")
		}
		st, e := os.Lstat(pdf)
		if e != nil || !st.Mode().IsRegular() || st.Size() > 64<<20 {
			return nil, errors.New("document conversion did not produce a bounded PDF")
		}
		raw, e := runPreviewTool(ctx, dir, "pdfinfo", "/work/"+filepath.Base(pdf))
		if e != nil {
			return nil, e
		}
		p.totalPages, e = parsePDFPages(raw)
		if e != nil {
			return nil, e
		}
		p.pages = min(p.totalPages, previewPageLimit)
	}
	w.fileCache.entries[key] = p
	p.expiry = time.AfterFunc(5*time.Minute, func() {
		w.fileCache.mu.Lock()
		defer w.fileCache.mu.Unlock()
		if w.fileCache.entries[key] == p {
			_ = os.RemoveAll(p.dir)
			delete(w.fileCache.entries, key)
		}
	})
	keep = true
	return p, nil
}
func parsePDFPages(raw []byte) (int, error) {
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "Pages:") {
			n, e := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "Pages:")))
			if e == nil && n > 0 && n <= 100000 {
				return n, nil
			}
		}
	}
	return 0, errors.New("cannot read document page count")
}

// Debian's active registry links into /etc, but the vendor defaults are shipped
// under /usr. Use only those defaults, not host LDAP or other site overrides.
func convertOfficePreview(ctx context.Context, dir, source string) error {
	if e := os.MkdirAll(filepath.Join(dir, "profile", "user"), 0700); e != nil {
		return e
	}
	profile := `<?xml version="1.0"?><oor:items xmlns:oor="http://openoffice.org/2001/registry"><item oor:path="/org.openoffice.Office.Common/Security/Scripting"><prop oor:name="MacroSecurityLevel" oor:op="fuse"><value>3</value></prop></item></oor:items>`
	if e := os.WriteFile(filepath.Join(dir, "profile", "user", "registrymodifications.xcu"), []byte(profile), 0600); e != nil {
		return e
	}
	out, e := runPreviewTool(ctx, dir, officeTool(), "-env:UserInstallation=file:///work/profile", "--headless", "--nologo", "--nodefault", "--norestore", "--nolockcheck", "--convert-to", "pdf", "--outdir", "/work", source)
	if e != nil {
		return e
	}
	if st, err := os.Lstat(filepath.Join(dir, "source.pdf")); err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
		return &previewCommandError{status: "Office produced no PDF", diagnostic: string(out[:min(len(out), 8192)])}
	}
	return nil
}

type previewCommandError struct {
	status     string
	diagnostic string
}

func (e *previewCommandError) Error() string {
	return "local preview conversion failed (" + e.status + "); the original can still be downloaded"
}

type previewDiagnostic struct{ data []byte }

func (b *previewDiagnostic) Write(p []byte) (int, error) {
	n := len(p)
	keep := min(n, 8192-len(b.data))
	b.data = append(b.data, p[:keep]...)
	return n, nil
}

func officeTool() string {
	if _, e := exec.LookPath("libreoffice"); e == nil {
		return "libreoffice"
	}
	return "soffice"
}
func photoTool() string {
	if _, e := exec.LookPath("magick"); e == nil {
		return "magick"
	}
	return "convert"
}
func previewTools(kind string) error {
	if runtime.GOOS != "linux" {
		return errors.New("document and extended-photo previews require the Linux preview packages")
	}
	names := []string{"bwrap"}
	if kind == "photo" {
		names = append(names, photoTool())
	} else {
		names = append(names, "pdfinfo", "pdftoppm")
		if kind == "office" {
			names = append(names, officeTool())
		}
	}
	for _, name := range names {
		if _, e := exec.LookPath(name); e != nil {
			return errors.New("preview tools unavailable: install bubblewrap, poppler-utils, LibreOffice Writer/Calc/Impress and ImageMagick on the console server")
		}
	}
	return nil
}
func sandboxPreviewArgs(dir, tool string, args ...string) []string {
	a := []string{"--unshare-all", "--die-with-parent", "--new-session", "--clearenv", "--ro-bind", "/usr", "/usr"}
	for _, p := range []string{"/bin", "/lib", "/lib64"} {
		a = append(a, "--ro-bind-try", p, p)
	}
	a = append(a, "--dir", "/etc")
	for _, p := range []string{"/etc/fonts", "/etc/ld.so.cache", "/etc/localtime", "/etc/passwd", "/etc/group", "/etc/ImageMagick-6", "/etc/ImageMagick-7"} {
		a = append(a, "--ro-bind-try", p, p)
	}
	a = append(a, "--dir", "/etc/libreoffice", "--ro-bind-try", "/usr/lib/libreoffice/share/.registry", "/etc/libreoffice/registry", "--ro-bind-try", "/etc/libreoffice/sofficerc", "/etc/libreoffice/sofficerc")
	a = append(a, "--proc", "/proc", "--dev", "/dev", "--size", "134217728", "--tmpfs", "/tmp", "--dir", "/home", "--dir", "/home/preview", "--bind", dir, "/work", "--chdir", "/work", "--setenv", "HOME", "/home/preview", "--setenv", "TMPDIR", "/tmp", "--setenv", "PATH", "/usr/bin:/bin", "--setenv", "LANG", "C.UTF-8", "--setenv", "SAL_USE_VCLPLUGIN", "svp", "--", "/bin/sh", "-c", `ulimit -c 0; ulimit -t 25; ulimit -f 65536; ulimit -v 2097152; exec "$@"`, "preview", tool)
	return append(a, args...)
}
func runPreviewTool(ctx context.Context, dir, tool string, args ...string) ([]byte, error) {
	select {
	case previewConversionSlots <- struct{}{}:
		defer func() { <-previewConversionSlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	path, err := exec.LookPath(tool)
	if err != nil {
		return nil, errors.New("local preview tool unavailable")
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil || (!strings.HasPrefix(path, "/usr/") && !strings.HasPrefix(path, "/bin/")) {
		return nil, errors.New("preview tool must be installed under /usr or /bin")
	}
	cmd := exec.CommandContext(ctx, "bwrap", sandboxPreviewArgs(dir, path, args...)...)
	var out bytes.Buffer
	cmd.Stdout = &limitWriter{out: &out, remaining: 32 << 10}
	var diagnostic previewDiagnostic
	cmd.Stderr = &diagnostic
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C.UTF-8"}
	if e := cmd.Run(); e != nil {
		return nil, &previewCommandError{status: e.Error(), diagnostic: string(diagnostic.data)}
	}
	return out.Bytes(), nil
}
func rasterImage(ctx context.Context, src, dst string) error {
	select {
	case previewConversionSlots <- struct{}{}:
		defer func() { <-previewConversionSlots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	f, e := os.Open(src)
	if e != nil {
		return e
	}
	defer f.Close()
	cfg, _, e := image.DecodeConfig(f)
	if e != nil || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > previewPixelLimit {
		return errors.New("image dimensions exceed preview limits or format is damaged")
	}
	if _, e = f.Seek(0, 0); e != nil {
		return e
	}
	im, _, e := image.Decode(f)
	if e != nil {
		return errors.New("captured image cannot be decoded")
	}
	orientation := jpegOrientation(src)
	displayWidth, displayHeight := cfg.Width, cfg.Height
	if orientation >= 5 {
		displayWidth, displayHeight = displayHeight, displayWidth
	}
	width, height := displayWidth, displayHeight
	if max(width, height) > 1600 {
		if width >= height {
			height = max(1, height*1600/width)
			width = 1600
		} else {
			width = max(1, width*1600/height)
			height = 1600
		}
	}
	scaled := image.NewNRGBA(image.Rect(0, 0, width, height))
	b := im.Bounds()
	for y := 0; y < height; y++ {
		if e = ctx.Err(); e != nil {
			return e
		}
		for x := 0; x < width; x++ {
			sx, sy := orientedSource(x*displayWidth/width, y*displayHeight/height, cfg.Width, cfg.Height, orientation)
			scaled.Set(x, y, im.At(b.Min.X+sx, b.Min.Y+sy))
		}
	}
	out, e := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	e = png.Encode(&limitWriter{out: out, remaining: previewOutputLimit}, scaled)
	ce := out.Close()
	if e != nil {
		return e
	}
	return ce
}
func (w *Workspace) filePreview(out http.ResponseWriter, r *http.Request, page bool) {
	if !w.opts.Collections {
		http.NotFound(out, r)
		return
	}
	ref, id, index, e := previewSelection(r)
	if e != nil {
		http.Error(out, e.Error(), 400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 80*time.Second)
	defer cancel()
	stop := context.AfterFunc(w.ctx, cancel)
	defer stop()
	w.fileCache.mu.Lock()
	defer w.fileCache.mu.Unlock()
	p, e := w.prepareFilePreview(ctx, ref, id, index)
	if e != nil {
		http.Error(out, e.Error(), 422)
		return
	}
	if !page {
		q := url.Values{"snapshot": {ref}, "item": {id}}
		if index >= 0 {
			q.Set("attachment", strconv.Itoa(index))
		}
		send(out, map[string]any{"name": p.name, "kind": p.kind, "pages": p.pages, "totalPages": p.totalPages, "pageURL": w.opts.Prefix + "/api/file-preview/page?" + q.Encode(), "note": "Local raster preview. The archived original is used for download and restore."})
		return
	}
	n, e := strconv.Atoi(r.URL.Query().Get("page"))
	if e != nil || n < 1 || n > p.pages {
		http.Error(out, "invalid preview page", 400)
		return
	}
	target := p.rendered[n]
	if target == "" {
		target = filepath.Join(p.dir, fmt.Sprintf("page-%d.png", n))
		_, e = runPreviewTool(ctx, p.dir, "pdftoppm", "-f", strconv.Itoa(n), "-l", strconv.Itoa(n), "-singlefile", "-scale-to", "1600", "-png", "/work/source.pdf", fmt.Sprintf("/work/page-%d", n))
		if e != nil {
			http.Error(out, e.Error(), 422)
			return
		}
		if len(p.rendered) >= 3 {
			for k, path := range p.rendered {
				_ = os.Remove(path)
				delete(p.rendered, k)
				break
			}
		}
		p.rendered[n] = target
	}
	st, e := os.Lstat(target)
	if e != nil || !st.Mode().IsRegular() || st.Size() > previewOutputLimit {
		http.Error(out, "preview image exceeds its size bound", 422)
		return
	}
	out.Header().Set("Content-Type", "image/png")
	out.Header().Set("Content-Disposition", "inline; filename=preview.png")
	out.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	http.ServeFile(out, r, target)
}
