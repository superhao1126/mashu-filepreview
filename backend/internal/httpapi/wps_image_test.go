package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"file-preview/backend/internal/converter/libreoffice"
	"file-preview/backend/internal/preview"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/xuri/excelize/v2"
	"golang.org/x/image/bmp"
	"golang.org/x/image/tiff"
)

func testOOXMLZip(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func testNRGBA(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, color.NRGBA{R: 0x33, G: 0x84, B: 0x63, A: 0xff})
		}
	}
	return img
}

func testMultiEntryICO(t *testing.T) []byte {
	t.Helper()
	var png16, png64 bytes.Buffer
	if err := png.Encode(&png16, testNRGBA(16, 16)); err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(&png64, testNRGBA(64, 64)); err != nil {
		t.Fatal(err)
	}
	out := make([]byte, 6+2*16)
	binary.LittleEndian.PutUint16(out[2:4], 1)
	binary.LittleEndian.PutUint16(out[4:6], 2)
	entries := []struct {
		dim int
		buf []byte
	}{{16, png16.Bytes()}, {64, png64.Bytes()}}
	offset := len(out)
	for i, e := range entries {
		dir := out[6+i*16 : 6+(i+1)*16]
		dir[0], dir[1] = byte(e.dim), byte(e.dim)
		binary.LittleEndian.PutUint16(dir[4:6], 1)
		binary.LittleEndian.PutUint16(dir[6:8], 32)
		binary.LittleEndian.PutUint32(dir[8:12], uint32(len(e.buf)))
		binary.LittleEndian.PutUint32(dir[12:16], uint32(offset))
		out = append(out, e.buf...)
		offset += len(e.buf)
	}
	return out
}

func TestBatch2WPSAndExtendedOfficeUploadsAndLinks(t *testing.T) {
	wordZip := testOOXMLZip(t, map[string]string{"[Content_Types].xml": "<Types/>", "word/document.xml": "<w:document/>"})
	xlsZip := minimalXLSXBytes(t)
	pptZip := testOOXMLZip(t, map[string]string{"[Content_Types].xml": "<Types/>", "ppt/presentation.xml": "<p:presentation/>"})

	samples := []struct {
		ext          string
		body         []byte
		wantKind     string
		expectCalls  int32
	}{
		{"dot", legacySample(t, "doc"), "pdf", 1},
		{"dot", []byte(`{\rtf1\ansi\deff0 dot rtf}`), "pdf", 1},
		{"wps", legacySample(t, "doc"), "pdf", 1},
		{"wps", wordZip, "pdf", 1},
		{"wps", []byte(`{\rtf1\ansi\deff0 wps rtf}`), "pdf", 1},
		{"wpt", legacySample(t, "doc"), "pdf", 1},
		{"wpt", wordZip, "pdf", 1},
		{"wpt", []byte(`{\rtf1\ansi\deff0 wpt rtf}`), "pdf", 1},
		{"et", legacySample(t, "xls"), "spreadsheet", 1},
		{"et", xlsZip, "spreadsheet", 0},
		{"dps", legacySample(t, "ppt"), "pdf", 1},
		{"dps", pptZip, "pdf", 1},
		{"docm", wordZip, "pdf", 1},
		{"dotx", wordZip, "pdf", 1},
		{"xlsm", xlsZip, "spreadsheet", 0},
		{"xltx", xlsZip, "spreadsheet", 0},
		{"pptm", pptZip, "pdf", 1},
	}

	for _, tc := range samples {
		t.Run(tc.ext, func(t *testing.T) {
			var conversions atomic.Int32
			converter := testConverter(func(_ context.Context, source *os.File, format string, output io.Writer, _ int64) (int64, error) {
				conversions.Add(1)
				got, err := io.ReadAll(source)
				if err != nil || format != tc.ext || !bytes.Equal(got, tc.body) {
					t.Errorf("unexpected %s converter input: format=%s err=%v", tc.ext, format, err)
				}
				if tc.wantKind == "spreadsheet" {
					return io.Copy(output, bytes.NewReader(xlsZip))
				}
				return io.Copy(output, bytes.NewReader(minimalPDF()))
			})
			handler := sourceService(t, converter)
			job := responseView(t, uploadFile(handler, scopeA, "样本."+tc.ext, tc.body), http.StatusAccepted)
			ready := waitStatus(t, handler, job, scopeA, preview.Ready)
			if ready.Format != tc.ext || ready.Kind != tc.wantKind {
				t.Fatalf("unexpected preview: %+v (want kind=%s)", ready, tc.wantKind)
			}
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(tc.body) }))
			defer origin.Close()
			linked := responseView(t, importURL(handler, scopeA, urlInput{URL: origin.URL + "/download." + tc.ext}), http.StatusOK)
			if linked.ID != job.ID || conversions.Load() != tc.expectCalls {
				t.Fatalf("URL import did not reuse upload for %s: %+v calls=%d want=%d", tc.ext, linked, conversions.Load(), tc.expectCalls)
			}

			bad := responseView(t, uploadFile(handler, scopeA, "broken."+tc.ext, []byte("not office content")), http.StatusAccepted)
			failed := waitStatus(t, handler, bad, scopeA, preview.Failed)
			if failed.ErrorCode != "invalid_input" || conversions.Load() != tc.expectCalls {
				t.Fatalf("invalid %s reached converter or unexpected code: %+v", tc.ext, failed)
			}
		})
	}

	// Password-encrypted macro-enabled OOXML through URL unlock.
	const password = "macro-password-123"
	padded := append(append([]byte{}, wordZip...), make([]byte, 8192)...)
	encDocm, err := excelize.Encrypt(padded, &excelize.Options{Password: password})
	if err != nil {
		t.Fatal(err)
	}
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(encDocm) }))
	defer origin.Close()
	handler := sourceService(t, testConverter(func(_ context.Context, _ *os.File, _ string, out io.Writer, _ int64) (int64, error) {
		return io.Copy(out, bytes.NewReader(minimalPDF()))
	}))
	if w := importURL(handler, scopeA, urlInput{URL: origin.URL + "/locked.docm", FilePassword: "wrong"}); w.Code != http.StatusBadRequest {
		t.Fatalf("wrong docm password returned %d", w.Code)
	}
	lockedJob := responseView(t, importURL(handler, scopeA, urlInput{URL: origin.URL + "/locked.docm"}), http.StatusAccepted)
	lockedRes := waitStatus(t, handler, lockedJob, scopeA, preview.Failed)
	if lockedRes.ErrorCode != "office_encrypted" || !lockedRes.Unlockable {
		t.Fatalf("missing docm password: want unlockable office_encrypted, got %+v", lockedRes)
	}
	unlocked := responseView(t, importURL(handler, scopeA, urlInput{URL: origin.URL + "/locked.docm", FilePassword: password}), http.StatusAccepted)
	waitStatus(t, handler, unlocked, scopeA, preview.Ready)
}

func TestBatch2ExtendedImagesUploadAndPreview(t *testing.T) {
	handler := sourceService(t, nil)

	var bmpBuf, tifBuf bytes.Buffer
	if err := bmp.Encode(&bmpBuf, testNRGBA(24, 16)); err != nil {
		t.Fatal(err)
	}
	if err := tiff.Encode(&tifBuf, testNRGBA(20, 14), &tiff.Options{Compression: tiff.Deflate}); err != nil {
		t.Fatal(err)
	}
	icoBytes := testMultiEntryICO(t)
	safeSVG := []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><circle cx="32" cy="32" r="24" fill="#338463"/></svg>`)

	// BMP passthrough.
	bmpJob := responseView(t, uploadFile(handler, scopeA, "photo.bmp", bmpBuf.Bytes()), http.StatusAccepted)
	bmpReady := waitStatus(t, handler, bmpJob, scopeA, preview.Ready)
	if bmpReady.Kind != "image" || bmpReady.Format != "bmp" {
		t.Fatalf("unexpected bmp job: %+v", bmpReady)
	}
	bmpRes := call(handler, http.MethodGet, bmpReady.ArtifactURL, scopeA, nil)
	if bmpRes.Code != http.StatusOK || bmpRes.Header().Get("Content-Type") != "image/bmp" ||
		!bytes.Equal(bmpRes.Body.Bytes(), bmpBuf.Bytes()) {
		t.Fatalf("unexpected bmp artifact: HTTP %d ct=%q", bmpRes.Code, bmpRes.Header().Get("Content-Type"))
	}

	// TIFF -> PNG transcoding & .tiff/.tif dedup.
	tifJob := responseView(t, uploadFile(handler, scopeA, "scan.tiff", tifBuf.Bytes()), http.StatusAccepted)
	tifReady := waitStatus(t, handler, tifJob, scopeA, preview.Ready)
	if tifReady.Kind != "image" || tifReady.Format != "tif" {
		t.Fatalf("unexpected tif job: %+v", tifReady)
	}
	tifRes := call(handler, http.MethodGet, tifReady.ArtifactURL, scopeA, nil)
	if tifRes.Code != http.StatusOK || tifRes.Header().Get("Content-Type") != "image/png" ||
		!strings.Contains(tifRes.Header().Get("Content-Disposition"), "scan.png") {
		t.Fatalf("unexpected tif artifact headers: HTTP %d %v", tifRes.Code, tifRes.Header())
	}
	if decoded, err := png.Decode(bytes.NewReader(tifRes.Body.Bytes())); err != nil || decoded.Bounds().Dx() != 20 {
		t.Fatalf("tif artifact is not valid 20px PNG: %v", err)
	}
	reusedTif := responseView(t, uploadFile(handler, scopeA, "copy.tif", tifBuf.Bytes()), http.StatusOK)
	if reusedTif.ID != tifJob.ID {
		t.Fatalf("tiff/tif with same bytes were not deduplicated: %s vs %s", reusedTif.ID, tifJob.ID)
	}

	// ICO -> best-resolution PNG transcoding.
	icoJob := responseView(t, uploadFile(handler, scopeA, "app.ico", icoBytes), http.StatusAccepted)
	icoReady := waitStatus(t, handler, icoJob, scopeA, preview.Ready)
	icoRes := call(handler, http.MethodGet, icoReady.ArtifactURL, scopeA, nil)
	if icoRes.Code != http.StatusOK || icoRes.Header().Get("Content-Type") != "image/png" ||
		!strings.Contains(icoRes.Header().Get("Content-Disposition"), "app.png") {
		t.Fatalf("unexpected ico artifact: HTTP %d %v", icoRes.Code, icoRes.Header())
	}
	if decoded, err := png.Decode(bytes.NewReader(icoRes.Body.Bytes())); err != nil || decoded.Bounds().Dx() != 64 {
		t.Fatalf("ico artifact did not choose 64x64 entry: %v", err)
	}

	// SVG safe preview & XSS rejection.
	svgJob := responseView(t, uploadFile(handler, scopeA, "logo.svg", safeSVG), http.StatusAccepted)
	svgReady := waitStatus(t, handler, svgJob, scopeA, preview.Ready)
	svgRes := call(handler, http.MethodGet, svgReady.ArtifactURL, scopeA, nil)
	if svgRes.Code != http.StatusOK || svgRes.Header().Get("Content-Type") != "image/svg+xml" ||
		!strings.Contains(svgRes.Header().Get("Content-Security-Policy"), "sandbox") ||
		!bytes.Equal(svgRes.Body.Bytes(), safeSVG) {
		t.Fatalf("unexpected svg artifact: HTTP %d headers=%v", svgRes.Code, svgRes.Header())
	}

	for _, bad := range []struct {
		name string
		body []byte
		code string
	}{
		{"xss.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"><script>alert(1)</script></svg>`), "invalid_input"},
		{"xxe.svg", []byte(`<!DOCTYPE svg [<!ENTITY xxe SYSTEM "file:///etc/passwd">]><svg xmlns="http://www.w3.org/2000/svg">&xxe;</svg>`), "invalid_input"},
		{"bad.tif", []byte("not a tiff"), "invalid_input"},
		{"bad.ico", []byte("not an ico"), "invalid_input"},
		{"bad.bmp", []byte("not a bmp"), "invalid_artifact"},
	} {
		job := responseView(t, uploadFile(handler, scopeA, bad.name, bad.body), http.StatusAccepted)
		failed := waitStatus(t, handler, job, scopeA, preview.Failed)
		if failed.ErrorCode != bad.code || failed.ArtifactURL != "" {
			t.Fatalf("%s: got %+v, want error_code=%s", bad.name, failed, bad.code)
		}
		if w := call(handler, http.MethodGet, job.StatusURL+"/artifact", scopeA, nil); w.Code != http.StatusConflict {
			t.Fatalf("failed %s published artifact: %d", bad.name, w.Code)
		}
	}

	// Verify home page & viewer script include new formats and safe SVG <img> rendering.
	homeReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7788/", nil)
	homeReq.RemoteAddr = "127.0.0.1:5555"
	homeRes := httptest.NewRecorder()
	handler.ServeHTTP(homeRes, homeReq)
	body := homeRes.Body.String()
	for _, ext := range []string{".dot", ".wps", ".wpt", ".et", ".dps", ".docm", ".xlsm", ".pptm", ".dotx", ".xltx", ".bmp", ".ico", ".tif", ".tiff", ".svg"} {
		if !strings.Contains(body, ext) {
			t.Fatalf("index.html missing %s in accept/UI", ext)
		}
	}
	viewerJS := call(handler, http.MethodGet, "/assets/viewer.mjs", "", nil).Body.String()
	if !strings.Contains(viewerJS, `document.createElement("img")`) || strings.Contains(viewerJS, "innerHTML") {
		t.Fatal("viewer.mjs must render images strictly via <img> without innerHTML")
	}
}

// Opt in to exercise real LibreOffice conversions for WPS, macro, and template formats.
func TestBatch2OfficeLibreOffice(t *testing.T) {
	path := os.Getenv("PREVIEW_TEST_SOFFICE")
	if path == "" {
		t.Skip("set PREVIEW_TEST_SOFFICE to run real batch2 Office conversions")
	}
	t.Setenv("PREVIEW_SOFFICE_PATH", path)
	converter, err := libreoffice.New(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}

	tmp := t.TempDir()
	convertSample := func(fodSrc, outExt, vbaEntry string) []byte {
		t.Helper()
		work := t.TempDir()
		profileURL := (&url.URL{Scheme: "file", Path: filepath.ToSlash(filepath.Join(work, "profile"))}).String()
		srcPath, err := filepath.Abs(filepath.Join("..", "preview", "testdata", "legacy", fodSrc))
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), path, "-env:UserInstallation="+profileURL, "--headless", "--norestore", "--convert-to", outExt, "--outdir", work, srcPath)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("soffice convert %s -> %s failed: %v\n%s", fodSrc, outExt, err, out)
		}
		base := strings.TrimSuffix(filepath.Base(srcPath), filepath.Ext(srcPath))
		raw, err := os.ReadFile(filepath.Join(work, base+"."+outExt))
		if err != nil {
			t.Fatal(err)
		}
		if vbaEntry == "" {
			return raw
		}
		zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
		if err != nil {
			t.Fatal(err)
		}
		var outBuf bytes.Buffer
		zw := zip.NewWriter(&outBuf)
		for _, f := range zr.File {
			if err := zw.Copy(f); err != nil {
				t.Fatal(err)
			}
		}
		vba, err := zw.Create(vbaEntry)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = vba.Write(append([]byte{0xd0, 0xcf, 0x11, 0xe0, 0xa1, 0xb1, 0x1a, 0xe1}, make([]byte, 504)...))
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return outBuf.Bytes()
	}
	_ = tmp

	docxBytes := convertSample("sample.fodt", "docx", "")
	xlsxBytes := convertSample("sample.fods", "xlsx", "")
	pptxBytes := convertSample("sample.fodp", "pptx", "")

	for _, tc := range []struct {
		name     string
		ext      string
		data     []byte
		wantKind string
	}{
		{"dot-ole", "dot", convertSample("sample.fodt", "dot", ""), "pdf"},
		{"wps-ole", "wps", legacySample(t, "doc"), "pdf"},
		{"wps-ooxml", "wps", docxBytes, "pdf"},
		{"wps-rtf", "wps", []byte(`{\rtf1\ansi\deff0 WPS RTF preview check}`), "pdf"},
		{"wpt-ole", "wpt", convertSample("sample.fodt", "dot", ""), "pdf"},
		{"wpt-ooxml", "wpt", docxBytes, "pdf"},
		{"et-ole", "et", legacySample(t, "xls"), "spreadsheet"},
		{"et-ooxml", "et", xlsxBytes, "spreadsheet"},
		{"dps-ole", "dps", legacySample(t, "ppt"), "pdf"},
		{"dps-ooxml", "dps", pptxBytes, "pdf"},
		{"docm", "docm", convertSample("sample.fodt", "docm", "word/vbaProject.bin"), "pdf"},
		{"dotx", "dotx", convertSample("sample.fodt", "dotx", ""), "pdf"},
		{"xlsm", "xlsm", convertSample("sample.fods", "xlsm", "xl/vbaProject.bin"), "spreadsheet"},
		{"xltx", "xltx", convertSample("sample.fods", "xltx", ""), "spreadsheet"},
		{"pptm", "pptm", convertSample("sample.fodp", "pptm", "ppt/vbaProject.bin"), "pdf"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := sourceService(t, converter)
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(tc.data) }))
			defer origin.Close()
			for _, entry := range []string{"upload", "url"} {
				var job previewResponse
				if entry == "upload" {
					job = responseView(t, uploadFile(handler, scopeA, "real."+tc.ext, tc.data), http.StatusAccepted)
				} else {
					job = responseView(t, importURL(handler, scopeA, urlInput{
						URL: origin.URL + "/real." + tc.ext, ForceUpdatedCache: true,
					}), http.StatusAccepted)
				}
				ready := waitStatus(t, handler, job, scopeA, preview.Ready)
				artifact := call(handler, http.MethodGet, ready.ArtifactURL, scopeA, nil)
				if tc.wantKind == "spreadsheet" {
					if ready.Kind != "spreadsheet" || artifact.Code != http.StatusOK ||
						!strings.HasPrefix(artifact.Header().Get("Content-Type"), "application/json") {
						t.Fatalf("%s %s did not produce spreadsheet JSON: HTTP %d %+v", entry, tc.name, artifact.Code, ready)
					}
					var view struct{ Sheets []struct{ Name string } }
					if err := json.Unmarshal(artifact.Body.Bytes(), &view); err != nil || len(view.Sheets) != 2 {
						t.Fatalf("%s %s unexpected sheets: %v (%s)", entry, tc.name, err, artifact.Body.String())
					}
					continue
				}
				if artifact.Code != http.StatusOK || !bytes.HasPrefix(artifact.Body.Bytes(), []byte("%PDF-")) {
					t.Fatalf("%s %s did not produce PDF: HTTP %d %+v", entry, tc.name, artifact.Code, ready)
				}
				pages, err := api.PageCount(t.Context(), bytes.NewReader(artifact.Body.Bytes()), model.NewDefaultConfiguration())
				if err != nil || pages < 1 {
					t.Fatalf("%s %s invalid PDF pages: %d (%v)", entry, tc.name, pages, err)
				}
			}
		})
	}
}
