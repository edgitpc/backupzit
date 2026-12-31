package m365workspace

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/max-zit/backupzit/internal/m365native"
)

func TestArchivedFilePreviewIsBoundedAuthenticatedAndRasterOnly(t *testing.T) {
	var calls atomic.Int32
	var raw bytes.Buffer
	im := image.NewNRGBA(image.Rect(0, 0, 20, 10))
	im.Set(1, 1, color.NRGBA{R: 255, A: 255})
	if e := png.Encode(&raw, im); e != nil {
		t.Fatal(e)
	}
	ref := strings.Repeat("a", 64)
	filename := "photo.png"
	fail := false
	available := true
	w, e := New(Options{Origin: "https://console.example.test", Collections: true, Actor: func(r *http.Request) string {
		if r.Header.Get("Test-Actor") == "yes" {
			return "actor"
		}
		return ""
	}, Confirm: func(*http.Request, string, string) error { return nil }, Data: &DataSource{
		Load: func(_ context.Context, id string) (*m365native.RepositorySample, error) {
			if !available || id != ref {
				return nil, errors.New("restore point unavailable")
			}
			return &m365native.RepositorySample{Snapshot: ref, Manifest: &m365native.Bundle{Version: 3, Items: []m365native.StoredItem{{ID: "file"}}}}, nil
		},
		Preview: func(context.Context, string, string) (*ItemPreview, error) {
			return &ItemPreview{Downloadable: true, Preview: &m365native.MailPreview{Subject: filename}}, nil
		},
		Download: func(_ context.Context, _ string, _ string, _ int, out io.Writer) (string, error) {
			calls.Add(1)
			if fail {
				return "", errors.New("archive digest mismatch")
			}
			_, e := out.Write(raw.Bytes())
			return filename, e
		},
	}})
	if e != nil {
		t.Fatal(e)
	}
	defer w.Close()
	request := func(path string, auth bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "https://console.example.test"+path, nil)
		if auth {
			r.Header.Set("Test-Actor", "yes")
		}
		out := httptest.NewRecorder()
		w.ServeHTTP(out, r)
		return out
	}
	query := "/api/file-preview?snapshot=" + ref + "&item=file"
	if got := request(query, false); got.Code != 401 {
		t.Fatal("anonymous preview", got.Code)
	}
	if got := request(query+"&attachment=-1", true); got.Code != 400 {
		t.Fatal("negative attachment accepted", got.Code)
	}
	if got := request(strings.Replace(query, "item=file", "item=other", 1), true); got.Code != 422 {
		t.Fatal("unbound item accepted", got.Code)
	}
	out := request(query, true)
	if out.Code != 200 {
		t.Fatal(out.Code, out.Body.String())
	}
	var meta struct {
		Pages   int    `json:"pages"`
		PageURL string `json:"pageURL"`
	}
	if e = json.Unmarshal(out.Body.Bytes(), &meta); e != nil || meta.Pages != 1 {
		t.Fatal("bad metadata", out.Body.String())
	}
	page := request(meta.PageURL+"&page=1", true)
	if page.Code != 200 || page.Header().Get("Content-Type") != "image/png" {
		t.Fatal(page.Code, page.Body.String())
	}
	if _, e = png.Decode(bytes.NewReader(page.Body.Bytes())); e != nil {
		t.Fatal("not a raster PNG", e)
	}
	if calls.Load() != 1 {
		t.Fatal("cache reread archived bytes", calls.Load())
	}
	if got := request(meta.PageURL+"&page=2", true); got.Code != 400 {
		t.Fatal("invalid page accepted", got.Code)
	}
	if got := request(meta.PageURL+"&page=1", false); got.Code != 401 {
		t.Fatal("cached image bypasses authorization", got.Code)
	}
	available = false
	if got := request(meta.PageURL+"&page=1", true); got.Code != 422 {
		t.Fatal("cache bypasses removed-point validation", got.Code)
	}
	available = true
	if got := request(strings.Replace(query, ref, strings.Repeat("b", 64), 1), true); got.Code != 422 {
		t.Fatal("unbound snapshot accepted", got.Code)
	}
	filename = "payload.html"
	if got := request(query, true); got.Code != 422 {
		t.Fatal("HTML served inline", got.Code)
	}
	filename = "photo.png"
	w.clearFilePreviews()
	fail = true
	if got := request(query, true); got.Code != 422 || len(w.fileCache.entries) != 0 {
		t.Fatal("failed archive read cached a preview", got.Code)
	}
}
func TestFilePreviewBoundsAndSandbox(t *testing.T) {
	var out bytes.Buffer
	w := limitWriter{out: &out, remaining: 3}
	if _, e := w.Write([]byte("four")); e == nil || out.Len() != 0 {
		t.Fatal("preview size bound bypass")
	}
	for _, name := range []string{"image.svg", "page.html", "program.exe", "sheet.xlsm"} {
		if previewKind(name) != "" {
			t.Fatal("active format accepted", name)
		}
	}
	for _, name := range []string{"Report.DOCX", "sheet.xlsx", "slides.pptx", "file.PDF", "photo.heic", "photo.webp"} {
		if previewKind(name) == "" {
			t.Fatal("supported format missing", name)
		}
	}
	if n, e := parsePDFPages([]byte("Title: example\nPages: 12\n")); e != nil || n != 12 {
		t.Fatal(n, e)
	}
	for _, text := range []string{"Pages: -1", "Pages: 0", "Pages: many", "Pages: 100001"} {
		if _, e := parsePDFPages([]byte(text)); e == nil {
			t.Fatal("invalid PDF page count", text)
		}
	}
	args := strings.Join(sandboxPreviewArgs("/private/fixture", "pdfinfo", "/work/source.pdf"), "\x00")
	for _, required := range []string{"--unshare-all", "--clearenv", "--die-with-parent", "--size\x00134217728", "ulimit -t 25", "/work/source.pdf", "/usr/lib/libreoffice/share/.registry\x00/etc/libreoffice/registry"} {
		if !strings.Contains(args, required) {
			t.Fatal("sandbox restriction missing", required)
		}
	}
	for _, forbidden := range []string{"--share-net", "/etc/backupzit", "--bind\x00/\x00/"} {
		if strings.Contains(args, forbidden) {
			t.Fatal("sandbox exposes host", forbidden)
		}
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "bad.png")
	if e := os.WriteFile(src, []byte("not an image"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := rasterImage(context.Background(), src, filepath.Join(dir, "out.png")); e == nil {
		t.Fatal("malformed image rendered")
	}
}

func TestPhotoOrientationCoordinates(t *testing.T) {
	for orientation := 1; orientation <= 8; orientation++ {
		width, height := 3, 2
		dw, dh := width, height
		if orientation >= 5 {
			dw, dh = dh, dw
		}
		seen := map[[2]int]bool{}
		for y := 0; y < dh; y++ {
			for x := 0; x < dw; x++ {
				sx, sy := orientedSource(x, y, width, height, orientation)
				if sx < 0 || sx >= width || sy < 0 || sy >= height || seen[[2]int{sx, sy}] {
					t.Fatalf("invalid orientation %d: %d,%d", orientation, sx, sy)
				}
				seen[[2]int{sx, sy}] = true
			}
		}
	}
}

func TestJPEGExifOrientationIsBounded(t *testing.T) {
	tiff := make([]byte, 26)
	copy(tiff, "II")
	binary.LittleEndian.PutUint16(tiff[2:], 42)
	binary.LittleEndian.PutUint32(tiff[4:], 8)
	binary.LittleEndian.PutUint16(tiff[8:], 1)
	binary.LittleEndian.PutUint16(tiff[10:], 0x112)
	binary.LittleEndian.PutUint16(tiff[12:], 3)
	binary.LittleEndian.PutUint32(tiff[14:], 1)
	binary.LittleEndian.PutUint16(tiff[18:], 6)
	raw := []byte{0xff, 0xd8, 0xff, 0xe1, 0, 34}
	raw = append(raw, []byte("Exif\x00\x00")...)
	raw = append(raw, tiff...)
	path := filepath.Join(t.TempDir(), "phone.jpg")
	if e := os.WriteFile(path, raw, 0600); e != nil {
		t.Fatal(e)
	}
	if jpegOrientation(path) != 6 {
		t.Fatal("phone orientation was not read")
	}
	binary.LittleEndian.PutUint32(raw[16:], 0xffffffff)
	if e := os.WriteFile(path, raw, 0600); e != nil {
		t.Fatal(e)
	}
	if jpegOrientation(path) != 1 {
		t.Fatal("invalid EXIF offset accepted")
	}
}

func TestPreviewDiagnosticDoesNotLeakIntoResponses(t *testing.T) {
	var b previewDiagnostic
	raw := bytes.Repeat([]byte("x"), 20000)
	if n, e := b.Write(raw); e != nil || n != len(raw) || len(b.data) != 8192 {
		t.Fatal("diagnostic bound failed")
	}
	err := &previewCommandError{status: "exit status 1", diagnostic: "private document contents"}
	if strings.Contains(err.Error(), "private document contents") {
		t.Fatal("diagnostic leaked into public error")
	}
}
