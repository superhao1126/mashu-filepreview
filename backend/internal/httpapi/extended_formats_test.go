package httpapi

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"file-preview/backend/internal/converter/libreoffice"
	"file-preview/backend/internal/preview"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"golang.org/x/text/encoding/simplifiedchinese"
)

func httpMultiPageTIFF(t *testing.T) []byte {
	t.Helper()
	var out bytes.Buffer
	out.Write([]byte{'I', 'I', 42, 0, 0, 0, 0, 0})
	colors := [][3]byte{{0xd0, 0x30, 0x30}, {0x30, 0xb0, 0x50}}
	ifdOffsets := make([]uint32, len(colors))
	nextPos := make([]int, len(colors))
	for i, rgb := range colors {
		w, h := 8+i*4, 6+i*2
		stripOff := uint32(out.Len())
		for range w * h {
			out.Write(rgb[:])
		}
		stripLen := uint32(w * h * 3)
		bpsOff := uint32(out.Len())
		_ = binary.Write(&out, binary.LittleEndian, [3]uint16{8, 8, 8})
		ifdOffsets[i] = uint32(out.Len())
		entries := []struct {
			tag, typ uint16
			cnt, val uint32
		}{
			{256, 4, 1, uint32(w)},
			{257, 4, 1, uint32(h)},
			{258, 3, 3, bpsOff},
			{259, 3, 1, 1},
			{262, 3, 1, 2},
			{273, 4, 1, stripOff},
			{277, 3, 1, 3},
			{278, 4, 1, uint32(h)},
			{279, 4, 1, stripLen},
		}
		_ = binary.Write(&out, binary.LittleEndian, uint16(len(entries)))
		for _, e := range entries {
			_ = binary.Write(&out, binary.LittleEndian, e.tag)
			_ = binary.Write(&out, binary.LittleEndian, e.typ)
			_ = binary.Write(&out, binary.LittleEndian, e.cnt)
			_ = binary.Write(&out, binary.LittleEndian, e.val)
		}
		nextPos[i] = out.Len()
		out.Write([]byte{0, 0, 0, 0})
	}
	raw := out.Bytes()
	binary.LittleEndian.PutUint32(raw[4:8], ifdOffsets[0])
	binary.LittleEndian.PutUint32(raw[nextPos[0]:nextPos[0]+4], ifdOffsets[1])
	return raw
}

func httpSampleTGA() []byte {
	hdr := make([]byte, 18)
	hdr[2] = 2
	binary.LittleEndian.PutUint16(hdr[12:14], 12)
	binary.LittleEndian.PutUint16(hdr[14:16], 8)
	hdr[16] = 24
	hdr[17] = 0x20
	var out bytes.Buffer
	out.Write(hdr)
	for range 12 * 8 {
		out.Write([]byte{0x63, 0x84, 0x33})
	}
	return out.Bytes()
}

func TestExtendedImageTGAMultiPageTIFFAndCodePreviews(t *testing.T) {
	handler := sourceService(t, nil)

	// 1. TGA -> PNG artifact
	tgaJob := responseView(t, uploadFile(handler, scopeA, "texture.tga", httpSampleTGA()), http.StatusAccepted)
	tgaReady := waitStatus(t, handler, tgaJob, scopeA, preview.Ready)
	if tgaReady.Kind != "image" || tgaReady.Format != "tga" {
		t.Fatalf("unexpected tga job: %+v", tgaReady)
	}
	tgaRes := call(handler, http.MethodGet, tgaReady.ArtifactURL, scopeA, nil)
	if tgaRes.Code != http.StatusOK || tgaRes.Header().Get("Content-Type") != "image/png" ||
		!strings.Contains(tgaRes.Header().Get("Content-Disposition"), "texture.png") {
		t.Fatalf("unexpected tga artifact: HTTP %d %v", tgaRes.Code, tgaRes.Header())
	}
	if img, err := png.Decode(bytes.NewReader(tgaRes.Body.Bytes())); err != nil || img.Bounds().Dx() != 12 {
		t.Fatalf("decoded tga PNG mismatch: %v (%+v)", err, img)
	}

	// 2. Multi-page TIFF -> JSON pages artifact
	mtifJob := responseView(t, uploadFile(handler, scopeA, "fax.tiff", httpMultiPageTIFF(t)), http.StatusAccepted)
	mtifReady := waitStatus(t, handler, mtifJob, scopeA, preview.Ready)
	if mtifReady.Kind != "image" || mtifReady.Format != "tif" {
		t.Fatalf("unexpected multi-page tiff job: %+v", mtifReady)
	}
	mtifRes := call(handler, http.MethodGet, mtifReady.ArtifactURL, scopeA, nil)
	if mtifRes.Code != http.StatusOK || !strings.HasPrefix(mtifRes.Header().Get("Content-Type"), "application/json") ||
		!strings.Contains(mtifRes.Header().Get("Content-Disposition"), "fax.json") {
		t.Fatalf("unexpected multi-page tiff artifact: HTTP %d %v", mtifRes.Code, mtifRes.Header())
	}
	var payload struct {
		Pages []struct {
			Width  int    `json:"width"`
			Height int    `json:"height"`
			MIME   string `json:"mime"`
			Data   string `json:"data"`
		} `json:"pages"`
	}
	if err := json.Unmarshal(mtifRes.Body.Bytes(), &payload); err != nil || len(payload.Pages) != 2 {
		t.Fatalf("invalid multi-page tiff JSON: %v (%+v)", err, payload)
	}
	p2Bytes, err := base64.StdEncoding.DecodeString(payload.Pages[1].Data)
	if err != nil {
		t.Fatal(err)
	}
	if img, err := png.Decode(bytes.NewReader(p2Bytes)); err != nil || img.Bounds().Dx() != 12 {
		t.Fatalf("page 2 decode failed: %v (%+v)", err, img)
	}

	// 3. Source code files (including HTML/JS served safely as text/plain + sandbox, and GBK Chinese comments)
	gbkJava, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("// 中文注释\npublic class Demo {}\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		body []byte
		want string
	}{
		{"Demo.java", gbkJava, "// 中文注释\npublic class Demo {}\n"},
		{"app.js", []byte("export const x = '<script>alert(1)</script>';\n"), "export const x = '<script>alert(1)</script>';\n"},
		{"page.html", []byte("<!doctype html><html><body><script>alert(1)</script></body></html>"), "<!doctype html><html><body><script>alert(1)</script></body></html>"},
		{"style.css", []byte("body { color: #338463; }\n"), "body { color: #338463; }\n"},
		{"main.py", []byte("def greet():\n    return '你好'\n"), "def greet():\n    return '你好'\n"},
		{"index.php", []byte("<?php echo 'hello'; ?>\n"), "<?php echo 'hello'; ?>\n"},
		{"main.go", []byte("package main\nfunc main() {}\n"), "package main\nfunc main() {}\n"},
	} {
		job := responseView(t, uploadFile(handler, scopeA, tc.name, tc.body), http.StatusAccepted)
		ready := waitStatus(t, handler, job, scopeA, preview.Ready)
		if ready.Kind != "text" {
			t.Fatalf("%s kind=%s, want text", tc.name, ready.Kind)
		}
		res := call(handler, http.MethodGet, ready.ArtifactURL, scopeA, nil)
		if res.Code != http.StatusOK || res.Header().Get("Content-Type") != "text/plain; charset=utf-8" ||
			!strings.Contains(res.Header().Get("Content-Security-Policy"), "sandbox") ||
			res.Body.String() != tc.want {
			t.Fatalf("unexpected source artifact for %s: HTTP %d headers=%v body=%q", tc.name, res.Code, res.Header(), res.Body.String())
		}
	}

	// 4. Verify viewer assets and homepage expose image toolbar, code highlighter, and new extensions safely.
	codeAsset := call(handler, http.MethodGet, "/assets/code.mjs", "", nil)
	if codeAsset.Code != http.StatusOK || strings.Contains(codeAsset.Body.String(), "innerHTML") {
		t.Fatalf("code.mjs missing or unsafe: HTTP %d", codeAsset.Code)
	}
	viewerAsset := call(handler, http.MethodGet, "/assets/viewer.mjs", "", nil)
	if !strings.Contains(viewerAsset.Body.String(), "image-controls") || strings.Contains(viewerAsset.Body.String(), "innerHTML") {
		t.Fatal("viewer.mjs missing image-controls or uses innerHTML")
	}
	homeReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7788/", nil)
	homeReq.RemoteAddr = "127.0.0.1:5555"
	homeRes := httptest.NewRecorder()
	handler.ServeHTTP(homeRes, homeReq)
	for _, ext := range []string{".ett", ".ott", ".fodt", ".fods", ".tga", ".wmf", ".emf", ".java", ".js", ".css", ".py", ".php"} {
		if !strings.Contains(homeRes.Body.String(), ext) {
			t.Fatalf("index.html missing %s", ext)
		}
	}
}

// Opt in to test real LibreOffice conversions for extended templates, Flat ODF, and WMF/EMF.
func TestExtendedBatchLibreOffice(t *testing.T) {
	path := os.Getenv("PREVIEW_TEST_SOFFICE")
	if path == "" {
		t.Skip("set PREVIEW_TEST_SOFFICE to run real extended Office/Metafile conversions")
	}
	t.Setenv("PREVIEW_SOFFICE_PATH", path)
	converter, err := libreoffice.New(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}

	gen := func(fodSrc, outExt string) []byte {
		t.Helper()
		work := t.TempDir()
		prof := (&url.URL{Scheme: "file", Path: filepath.ToSlash(filepath.Join(work, "profile"))}).String()
		src, err := filepath.Abs(filepath.Join("..", "preview", "testdata", "legacy", fodSrc))
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), path, "-env:UserInstallation="+prof, "--headless", "--norestore", "--convert-to", outExt, "--outdir", work, src)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("soffice %s -> %s failed: %v\n%s", fodSrc, outExt, err, out)
		}
		base := strings.TrimSuffix(filepath.Base(src), filepath.Ext(src))
		b, err := os.ReadFile(filepath.Join(work, base+"."+outExt))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	readLegacy := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "preview", "testdata", "legacy", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	xltBytes := gen("sample.fods", "xlt")
	potBytes := gen("sample.fodp", "pot")

	for _, tc := range []struct {
		name     string
		ext      string
		data     []byte
		wantKind string
	}{
		{"xlt", "xlt", xltBytes, "spreadsheet"},
		{"ett-ole", "ett", xltBytes, "spreadsheet"},
		{"ett-ooxml", "ett", gen("sample.fods", "xlsx"), "spreadsheet"},
		{"pot", "pot", potBytes, "pdf"},
		{"dpt-ole", "dpt", potBytes, "pdf"},
		{"dpt-ooxml", "dpt", gen("sample.fodp", "pptx"), "pdf"},
		{"potx", "potx", gen("sample.fodp", "potx"), "pdf"},
		{"ott", "ott", gen("sample.fodt", "ott"), "pdf"},
		{"ots", "ots", gen("sample.fods", "ots"), "spreadsheet"},
		{"otp", "otp", gen("sample.fodp", "otp"), "pdf"},
		{"fodt", "fodt", readLegacy("sample.fodt"), "pdf"},
		{"fods", "fods", readLegacy("sample.fods"), "spreadsheet"},
		{"fodp", "fodp", readLegacy("sample.fodp"), "pdf"},
		{"wmf", "wmf", gen("sample.fodp", "wmf"), "pdf"},
		{"emf", "emf", gen("sample.fodp", "emf"), "pdf"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := sourceService(t, converter)
			job := responseView(t, uploadFile(handler, scopeA, "ext."+tc.ext, tc.data), http.StatusAccepted)
			ready := waitStatus(t, handler, job, scopeA, preview.Ready)
			artifact := call(handler, http.MethodGet, ready.ArtifactURL, scopeA, nil)
			if tc.wantKind == "spreadsheet" {
				if ready.Kind != "spreadsheet" || artifact.Code != http.StatusOK ||
					!strings.HasPrefix(artifact.Header().Get("Content-Type"), "application/json") {
					t.Fatalf("%s did not produce spreadsheet JSON: HTTP %d %+v", tc.name, artifact.Code, ready)
				}
				var view struct{ Sheets []struct{ Name string } }
				if err := json.Unmarshal(artifact.Body.Bytes(), &view); err != nil || len(view.Sheets) != 2 {
					t.Fatalf("%s unexpected sheets: %v (%s)", tc.name, err, artifact.Body.String())
				}
				return
			}
			if artifact.Code != http.StatusOK || !bytes.HasPrefix(artifact.Body.Bytes(), []byte("%PDF-")) {
				t.Fatalf("%s did not produce PDF: HTTP %d %+v", tc.name, artifact.Code, ready)
			}
			pages, err := api.PageCount(t.Context(), bytes.NewReader(artifact.Body.Bytes()), model.NewDefaultConfiguration())
			if err != nil || pages < 1 {
				t.Fatalf("%s invalid PDF pages: %d (%v)", tc.name, pages, err)
			}
		})
	}
}
