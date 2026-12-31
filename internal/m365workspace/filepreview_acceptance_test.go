package m365workspace

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/max-zit/backupzit/internal/m365native"
)

func previewOfficeFixture(t *testing.T, kind string) []byte {
	t.Helper()
	rels := `<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="%s"/></Relationships>`
	types := `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/>%s</Types>`
	parts := map[string]string{}
	switch kind {
	case "docx":
		parts["_rels/.rels"] = fmt.Sprintf(rels, "word/document.xml")
		parts["[Content_Types].xml"] = fmt.Sprintf(types, `<Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>`)
		parts["word/document.xml"] = `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>Native preview acceptance document</w:t></w:r></w:p></w:body></w:document>`
	case "xlsx":
		parts["_rels/.rels"] = fmt.Sprintf(rels, "xl/workbook.xml")
		parts["[Content_Types].xml"] = fmt.Sprintf(types, `<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/><Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`)
		parts["xl/workbook.xml"] = `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Preview" sheetId="1" r:id="rId1"/></sheets></workbook>`
		parts["xl/_rels/workbook.xml.rels"] = `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/></Relationships>`
		parts["xl/worksheets/sheet1.xml"] = `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData><row r="1"><c r="A1" t="inlineStr"><is><t>Native preview acceptance sheet</t></is></c><c r="B1"><v>42</v></c></row></sheetData></worksheet>`
	case "pptx":
		parts["_rels/.rels"] = fmt.Sprintf(rels, "ppt/presentation.xml")
		parts["[Content_Types].xml"] = fmt.Sprintf(types, `<Override PartName="/ppt/presentation.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"/><Override PartName="/ppt/slides/slide1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slide+xml"/>`)
		parts["ppt/presentation.xml"] = `<p:presentation xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><p:sldIdLst><p:sldId id="256" r:id="rId1"/></p:sldIdLst><p:sldSz cx="9144000" cy="6858000"/><p:notesSz cx="6858000" cy="9144000"/></p:presentation>`
		parts["ppt/_rels/presentation.xml.rels"] = `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide1.xml"/></Relationships>`
		parts["ppt/slides/slide1.xml"] = `<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><p:cSld><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/><a:chOff x="0" y="0"/><a:chExt cx="0" cy="0"/></a:xfrm></p:grpSpPr><p:sp><p:nvSpPr><p:cNvPr id="2" name="Preview text"/><p:cNvSpPr txBox="1"/><p:nvPr/></p:nvSpPr><p:spPr><a:xfrm><a:off x="914400" y="914400"/><a:ext cx="7315200" cy="1828800"/></a:xfrm></p:spPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:r><a:rPr lang="en-US" sz="2400"/><a:t>Native preview acceptance slide</a:t></a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld></p:sld>`
	}
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	for name, data := range parts {
		f, e := z.Create(name)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = io.WriteString(f, data); e != nil {
			t.Fatal(e)
		}
	}
	if e := z.Close(); e != nil {
		t.Fatal(e)
	}
	return out.Bytes()
}
func previewPDFFixture() []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offsets := []int{0}
	content := "BT /F1 18 Tf 30 120 Td (Native preview acceptance PDF) Tj ET\n"
	objects := []string{`<< /Type /Catalog /Pages 2 0 R >>`, `<< /Type /Pages /Kids [3 0 R] /Count 1 >>`, `<< /Type /Page /Parent 2 0 R /MediaBox [0 0 360 200] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>`, `<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>`, fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(content), content)}
	for i, obj := range objects {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, obj)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offsets))
	for _, offset := range offsets[1:] {
		fmt.Fprintf(&b, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets), xref)
	return b.Bytes()
}
func TestLocalPreviewConvertersAcceptance(t *testing.T) {
	if os.Getenv("BACKUPZIT_PREVIEW_ACCEPTANCE") != "1" {
		t.Skip("opt-in local Linux converter acceptance")
	}
	if runtime.GOOS != "linux" || os.Geteuid() == 0 {
		t.Fatal("run converter acceptance as an unprivileged user on the Linux test console")
	}
	if e := previewTools("office"); e != nil {
		t.Fatal(e)
	}
	if e := previewTools("photo"); e != nil {
		t.Fatal(e)
	}
	// Run startup/conversion directly on a synthetic fixture so an operator gets
	// bounded diagnostics if Office fails. Production responses never expose it.
	t.Run("libreoffice-startup", func(t *testing.T) {
		dir := t.TempDir()
		if e := os.WriteFile(filepath.Join(dir, "source.docx"), previewOfficeFixture(t, "docx"), 0600); e != nil {
			t.Fatal(e)
		}
		if e := convertOfficePreview(context.Background(), dir, "/work/source.docx"); e != nil {
			var detail *previewCommandError
			if errors.As(e, &detail) {
				t.Fatalf("Office startup: %v\nSynthetic-fixture diagnostics:\n%s", e, detail.diagnostic)
			}
			t.Fatal(e)
		}
		if st, e := os.Stat(filepath.Join(dir, "source.pdf")); e != nil || st.Size() == 0 {
			t.Fatal("Office did not produce the synthetic PDF", e)
		}
	})
	if t.Failed() {
		return
	}
	fixtures := map[string][]byte{"sample.pdf": previewPDFFixture()}
	for _, kind := range []string{"docx", "xlsx", "pptx"} {
		fixtures["sample."+kind] = previewOfficeFixture(t, kind)
	}
	var pngData bytes.Buffer
	if e := png.Encode(&pngData, image.NewNRGBA(image.Rect(0, 0, 40, 30))); e != nil {
		t.Fatal(e)
	}
	fixtures["sample.png"] = pngData.Bytes()
	for _, format := range []string{"WEBP", "TIFF"} {
		dir := t.TempDir()
		if e := os.WriteFile(filepath.Join(dir, "source.png"), pngData.Bytes(), 0600); e != nil {
			t.Fatal(e)
		}
		name := "sample." + strings.ToLower(format)
		if _, e := runPreviewTool(context.Background(), dir, photoTool(), "PNG:/work/source.png", format+":/work/"+name); e != nil {
			t.Fatal(e)
		}
		raw, e := os.ReadFile(filepath.Join(dir, name))
		if e != nil {
			t.Fatal(e)
		}
		fixtures[name] = raw
	}
	ref := strings.Repeat("d", 64)
	items := []m365native.StoredItem{}
	for name := range fixtures {
		items = append(items, m365native.StoredItem{ID: name})
	}
	w, e := New(Options{Origin: "https://console.example.test", Collections: true, Actor: func(*http.Request) string { return "fixture" }, Confirm: func(*http.Request, string, string) error { return nil }, Data: &DataSource{
		Load: func(context.Context, string) (*m365native.RepositorySample, error) {
			return &m365native.RepositorySample{Snapshot: ref, Manifest: &m365native.Bundle{Version: 3, Items: items}}, nil
		},
		Preview: func(_ context.Context, _ string, id string) (*ItemPreview, error) {
			return &ItemPreview{Downloadable: true, Preview: &m365native.MailPreview{Subject: id}}, nil
		},
		Download: func(_ context.Context, _ string, id string, _ int, out io.Writer) (string, error) {
			_, e := out.Write(fixtures[id])
			return id, e
		},
	}})
	if e != nil {
		t.Fatal(e)
	}
	defer w.Close()
	for name := range fixtures {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "https://console.example.test/api/file-preview?snapshot="+ref+"&item="+name, nil)
			out := httptest.NewRecorder()
			w.ServeHTTP(out, r)
			if out.Code != 200 {
				t.Fatal(out.Code, out.Body.String())
			}
			var meta struct {
				PageURL string `json:"pageURL"`
				Pages   int    `json:"pages"`
			}
			if e = json.Unmarshal(out.Body.Bytes(), &meta); e != nil || meta.Pages < 1 {
				t.Fatal("invalid preview metadata", out.Body.String())
			}
			page := httptest.NewRecorder()
			w.ServeHTTP(page, httptest.NewRequest("GET", "https://console.example.test"+meta.PageURL+"&page=1", nil))
			if page.Code != 200 {
				t.Fatal(page.Code, page.Body.String())
			}
			rendered, err := png.Decode(bytes.NewReader(page.Body.Bytes()))
			if err != nil {
				t.Fatal("converter did not produce an inline raster PNG", err)
			}
			if strings.HasSuffix(name, ".pdf") || strings.HasSuffix(name, ".docx") || strings.HasSuffix(name, ".xlsx") || strings.HasSuffix(name, ".pptx") {
				ink := 0
				b := rendered.Bounds()
				for y := b.Min.Y; y < b.Max.Y; y += 2 {
					for x := b.Min.X; x < b.Max.X; x += 2 {
						r, g, blue, a := rendered.At(x, y).RGBA()
						if a > 0 && (r < 60000 || g < 60000 || blue < 60000) {
							ink++
						}
					}
				}
				if ink < 10 {
					t.Fatal("document conversion produced a blank page")
				}
			}
		})
	}
}
