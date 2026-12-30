package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/xuri/excelize/v2"

	"file-preview/backend/internal/converter/libreoffice"
	pdfimgconv "file-preview/backend/internal/converter/pdfimage"
	"file-preview/backend/internal/preview"
	"file-preview/backend/internal/preview/pdfimage"
	"file-preview/backend/internal/storage/sqlite"
	"file-preview/frontend"
)

type stubImageRenderer struct {
	pages []pdfimage.PageData
	total int
}

func (s stubImageRenderer) RenderPDFToImages(_ context.Context, _ *os.File, output io.Writer, maxBytes int64) (int64, error) {
	return pdfimage.WritePackage(output, s.pages, s.total, maxBytes)
}

func makeTestJPEG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func testServiceWithImageRenderer(t *testing.T, conv preview.Converter, imgRenderer preview.PDFImageRenderer) http.Handler {
	t.Helper()
	store, err := sqlite.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	svc := preview.NewService(store, conv, preview.Options{
		QueueSize:      8,
		MaxUpload:      16 << 20,
		MaxArtifact:    32 << 20,
		Timeout:        60 * time.Second,
		OfficeRevision: "test-v1",
		ImageRenderer:  imgRenderer,
	})
	ctx, cancel := context.WithCancel(context.Background())
	errs, wait := svc.Run(ctx, 1)
	t.Cleanup(func() {
		cancel()
		wait()
		select {
		case err := <-errs:
			t.Errorf("worker error: %v", err)
		default:
		}
	})
	pdfFiles := fstest.MapFS{
		"build/pdf.min.mjs":        {Data: []byte("export {};")},
		"build/pdf.worker.min.mjs": {Data: []byte("export {};")},
	}
	h, err := New(svc, Options{
		Credentials:     []AppCredential{NewAppCredential(appKeyA, scopeA), NewAppCredential(appKeyB, scopeB)},
		GrantTTL:        15 * time.Minute,
		FrameAncestors:  "'self'",
		ParallelUploads: 4,
		BodyLimit:       17 << 20,
	}, frontend.Files(), pdfFiles)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func uploadFileWithQuery(h http.Handler, token, query, name string, content []byte) *httptest.ResponseRecorder {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	part, _ := w.CreateFormFile("file", name)
	_, _ = part.Write(content)
	_ = w.Close()
	target := "/api/v1/previews"
	if query != "" {
		target += "?" + query
	}
	req := httptest.NewRequest(http.MethodPost, target, &body)
	applyTestAuth(req, token)
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func callJSON(h http.Handler, method, target, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	applyTestAuth(req, token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func makeSampleXLSX(t *testing.T) []byte {
	t.Helper()
	book := excelize.NewFile()
	defer book.Close()
	if err := book.SetCellValue("Sheet1", "A1", "季度报表"); err != nil {
		t.Fatal(err)
	}
	if err := book.SetCellValue("Sheet1", "B2", "12345"); err != nil {
		t.Fatal(err)
	}
	buf, err := book.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSpreadsheetGridAndPDFModeSwitchWithWatermark(t *testing.T) {
	pdfBytes := minimalPDF()
	conv := testConverter(func(_ context.Context, _ *os.File, ext string, out io.Writer, _ int64) (int64, error) {
		if ext != "xlsx" {
			t.Errorf("unexpected ext %q", ext)
		}
		n, err := out.Write(pdfBytes)
		return int64(n), err
	})
	h := testServiceWithImageRenderer(t, conv, nil)
	xlsxBytes := makeSampleXLSX(t)

	// 1. Default upload enters grid mode and advertises grid/pdf switchable modes.
	gridJob := responseView(t, uploadFileWithQuery(h, scopeA, "", "report.xlsx", xlsxBytes), http.StatusAccepted)
	gridReady := waitStatus(t, h, gridJob, scopeA, preview.Ready)
	if gridReady.Kind != "spreadsheet" || gridReady.Mode != "grid" {
		t.Fatalf("expected spreadsheet grid job, got %+v", gridReady)
	}
	if len(gridReady.AvailableModes) != 2 || gridReady.AvailableModes[0] != "grid" || gridReady.AvailableModes[1] != "pdf" {
		t.Fatalf("expected available_modes [grid pdf], got %+v", gridReady.AvailableModes)
	}

	// 2. Issue an embed grant with tamper-resistant watermark.
	embedRec := callJSON(h, http.MethodPost, "/api/v1/previews/"+gridReady.ID+"/embed", scopeA, `{"watermark":"张三 机密"}`)
	if embedRec.Code != http.StatusOK {
		t.Fatalf("embed failed: %d %s", embedRec.Code, embedRec.Body.String())
	}
	var embedResp struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(embedRec.Body.Bytes(), &embedResp); err != nil {
		t.Fatal(err)
	}
	parsedEmbed, err := url.Parse(embedResp.URL)
	if err != nil {
		t.Fatal(err)
	}
	parentGrant := parsedEmbed.Query().Get("grant")
	if !strings.HasPrefix(parentGrant, "pv1.") {
		t.Fatalf("expected pv1 grant, got %q", parentGrant)
	}

	// 3. Switch from grid -> pdf using the parent Bearer grant (attempting to override watermark must be ignored).
	switchRec := callJSON(h, http.MethodPost, "/api/v1/previews/"+gridReady.ID+"/mode", parentGrant, `{"mode":"pdf","watermark":"伪造水印"}`)
	if switchRec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 switching to pdf, got %d %s", switchRec.Code, switchRec.Body.String())
	}
	var pdfJob previewResponse
	if err := json.Unmarshal(switchRec.Body.Bytes(), &pdfJob); err != nil {
		t.Fatal(err)
	}
	if pdfJob.ID == gridReady.ID {
		t.Fatal("expected distinct job ID for pdf mode")
	}
	pdfReady := waitStatus(t, h, pdfJob, scopeA, preview.Ready)
	if pdfReady.Kind != "pdf" || pdfReady.Mode != "pdf" {
		t.Fatalf("expected ready pdf mode, got %+v", pdfReady)
	}
	if len(pdfReady.AvailableModes) != 2 {
		t.Fatalf("expected switchable modes on pdf spreadsheet, got %+v", pdfReady.AvailableModes)
	}

	// 4. Verify the viewer page for the switched PDF job preserves the parent's signed watermark.
	viewerRec := call(h, http.MethodGet, pdfJob.PreviewURL, "", nil)
	if viewerRec.Code != http.StatusOK {
		t.Fatalf("viewer failed: %d", viewerRec.Code)
	}
	if !strings.Contains(viewerRec.Body.String(), `data-watermark="张三 机密"`) {
		t.Fatalf("switched viewer did not inherit signed watermark: %s", viewerRec.Body.String())
	}

	// 5. Switch back from pdf -> grid reuses the original cached grid job (200 OK).
	parsedPDFURL, err := url.Parse(pdfJob.PreviewURL)
	if err != nil {
		t.Fatal(err)
	}
	pdfGrant := parsedPDFURL.Query().Get("grant")
	backRec := callJSON(h, http.MethodPost, "/api/v1/previews/"+pdfReady.ID+"/mode", pdfGrant, `{"mode":"grid"}`)
	if backRec.Code != http.StatusOK {
		t.Fatalf("expected 200 reusing grid cache, got %d %s", backRec.Code, backRec.Body.String())
	}
	var reusedGrid previewResponse
	if err := json.Unmarshal(backRec.Body.Bytes(), &reusedGrid); err != nil {
		t.Fatal(err)
	}
	if reusedGrid.ID != gridReady.ID {
		t.Fatalf("expected to reuse grid job %s, got %s", gridReady.ID, reusedGrid.ID)
	}
}

func TestPDFAndOfficeImageStreamModeAndSecurityLock(t *testing.T) {
	p1 := makeTestJPEG(t, 400, 600, color.RGBA{R: 180, G: 30, B: 30, A: 255})
	p2 := makeTestJPEG(t, 400, 600, color.RGBA{R: 30, G: 180, B: 30, A: 255})
	renderer := stubImageRenderer{
		pages: []pdfimage.PageData{
			{Width: 400, Height: 600, MIME: "image/jpeg", Data: p1},
			{Width: 400, Height: 600, MIME: "image/jpeg", Data: p2},
		},
		total: 2,
	}
	pdfBytes := minimalPDF()
	conv := testConverter(func(_ context.Context, _ *os.File, _ string, out io.Writer, _ int64) (int64, error) {
		n, err := out.Write(pdfBytes)
		return int64(n), err
	})
	h := testServiceWithImageRenderer(t, conv, renderer)

	// Upload PDF in locked image-stream mode.
	job := responseView(t, uploadFileWithQuery(h, scopeA, "officePreviewType=image", "contract.pdf", pdfBytes), http.StatusAccepted)
	ready := waitStatus(t, h, job, scopeA, preview.Ready)
	if ready.Kind != "image-stream" || ready.Mode != "image" {
		t.Fatalf("expected image-stream job, got %+v", ready)
	}
	if len(ready.AvailableModes) != 0 {
		t.Fatalf("image-stream mode must not advertise mode switches, got %+v", ready.AvailableModes)
	}

	// Issue grant and fetch manifest via /artifact.
	embedRec := callJSON(h, http.MethodPost, "/api/v1/previews/"+ready.ID+"/embed", scopeA, `{}`)
	var embedResp struct {
		URL string `json:"url"`
	}
	_ = json.Unmarshal(embedRec.Body.Bytes(), &embedResp)
	u, _ := url.Parse(embedResp.URL)
	grant := u.Query().Get("grant")

	manifestRec := call(h, http.MethodGet, ready.ArtifactURL, grant, nil)
	if manifestRec.Code != http.StatusOK || !strings.HasPrefix(manifestRec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("unexpected manifest response: %d %v", manifestRec.Code, manifestRec.Header())
	}
	var manifest pdfimage.Manifest
	if err := json.Unmarshal(manifestRec.Body.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.TotalPages != 2 || len(manifest.Pages) != 2 {
		t.Fatalf("unexpected manifest: %+v", manifest)
	}

	// Fetch page 1 and page 2 via /pages/{page}.
	page1Rec := call(h, http.MethodGet, "/api/v1/previews/"+ready.ID+"/pages/1", grant, nil)
	if page1Rec.Code != http.StatusOK || page1Rec.Header().Get("Content-Type") != "image/jpeg" || !bytes.Equal(page1Rec.Body.Bytes(), p1) {
		t.Fatalf("unexpected page 1 response: code=%d ct=%s len=%d", page1Rec.Code, page1Rec.Header().Get("Content-Type"), page1Rec.Body.Len())
	}
	page2Rec := call(h, http.MethodGet, "/api/v1/previews/"+ready.ID+"/pages/2", grant, nil)
	if page2Rec.Code != http.StatusOK || !bytes.Equal(page2Rec.Body.Bytes(), p2) {
		t.Fatalf("unexpected page 2 response: code=%d len=%d", page2Rec.Code, page2Rec.Body.Len())
	}

	// Out-of-range page and unauthorized access must be rejected.
	if rec := call(h, http.MethodGet, "/api/v1/previews/"+ready.ID+"/pages/3", grant, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for page 3, got %d", rec.Code)
	}
	if rec := call(h, http.MethodGet, "/api/v1/previews/"+ready.ID+"/pages/1", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth, got %d", rec.Code)
	}
	if rec := call(h, http.MethodGet, "/api/v1/previews/"+ready.ID+"/pages/1", scopeB, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for cross-scope page access, got %d", rec.Code)
	}

	// Security lock: switching out of image-stream mode back to pdf must be denied (403).
	escapeRec := callJSON(h, http.MethodPost, "/api/v1/previews/"+ready.ID+"/mode", grant, `{"mode":"pdf"}`)
	if escapeRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 rejecting escape from image mode, got %d %s", escapeRec.Code, escapeRec.Body.String())
	}

	// Invalid officePreviewType returns 400.
	badRec := uploadFileWithQuery(h, scopeA, "officePreviewType=evil", "contract.pdf", pdfBytes)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid officePreviewType, got %d", badRec.Code)
	}

	// Non-document formats (like txt) ignore officePreviewType=image gracefully.
	txtJob := responseView(t, uploadFileWithQuery(h, scopeA, "officePreviewType=image", "notes.txt", []byte("hello world")), http.StatusAccepted)
	txtReady := waitStatus(t, h, txtJob, scopeA, preview.Ready)
	if txtReady.Kind != "text" {
		t.Fatalf("expected text fallback for txt with image mode, got %+v", txtReady)
	}

	// Office DOCX in image-stream mode goes through Office -> PDF -> image stream.
	docxJob := responseView(t, uploadFileWithQuery(h, scopeA, "officePreviewType=image", "doc.docx", docxPackage(t, "hello")), http.StatusAccepted)
	docxReady := waitStatus(t, h, docxJob, scopeA, preview.Ready)
	if docxReady.Kind != "image-stream" || docxReady.Mode != "image" {
		t.Fatalf("expected docx image-stream job, got %+v", docxReady)
	}
}

func waitStatusWithTimeout(t *testing.T, h http.Handler, job previewResponse, token string, want preview.Status, timeout time.Duration) previewResponse {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		rec := call(h, http.MethodGet, job.StatusURL, token, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status HTTP %d: %s", rec.Code, rec.Body.String())
		}
		var view previewResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
		if view.Status == want {
			return view
		}
		if view.Status == preview.Failed {
			t.Fatalf("job failed unexpectedly: %+v", view)
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("job %s did not reach %q within %v", job.ID, want, timeout)
	return previewResponse{}
}

func TestRealLibreOfficeSpreadsheetModeAndImageStream(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping real LibreOffice integration test in -short mode")
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	// Resolve bundled dev LibreOffice if present.
	origDir, _ := os.Getwd()
	if err := os.Chdir(repoRoot); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origDir) }()

	loClient, err := libreoffice.New(context.Background(), false)
	if err != nil || loClient.Path() == "" {
		t.Skipf("LibreOffice unavailable locally: %v", err)
	}
	pdfImgRenderer := pdfimgconv.New()
	if !pdfImgRenderer.Available() {
		t.Skip("PDF image renderer unavailable")
	}
	h := testServiceWithImageRenderer(t, loClient, pdfImgRenderer)

	// 1. Real multi-page PPT -> PDF -> image stream (verifies LibreOffice fallback or pdftoppm end-to-end).
	pptBytes, err := os.ReadFile(filepath.Join(repoRoot, "backend/internal/preview/testdata/legacy/sample.ppt"))
	if err != nil {
		t.Fatal(err)
	}
	pptJob := responseView(t, uploadFileWithQuery(h, scopeA, "officePreviewType=image", "sample.ppt", pptBytes), http.StatusAccepted)
	pptReady := waitStatusWithTimeout(t, h, pptJob, scopeA, preview.Ready, 30*time.Second)
	if pptReady.Kind != "image-stream" || pptReady.Mode != "image" {
		t.Fatalf("unexpected real PPT image-stream job: %+v", pptReady)
	}
	manifestRec := call(h, http.MethodGet, pptReady.ArtifactURL, scopeA, nil)
	if manifestRec.Code != http.StatusOK {
		t.Fatalf("manifest HTTP %d: %s", manifestRec.Code, manifestRec.Body.String())
	}
	var manifest pdfimage.Manifest
	if err := json.Unmarshal(manifestRec.Body.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.TotalPages != 2 || len(manifest.Pages) != 2 {
		t.Fatalf("expected 2 rendered PPT pages, got %+v", manifest)
	}
	for p := 1; p <= 2; p++ {
		pageRec := call(h, http.MethodGet, "/api/v1/previews/"+pptReady.ID+"/pages/"+string(rune('0'+p)), scopeA, nil)
		if pageRec.Code != http.StatusOK {
			t.Fatalf("page %d HTTP %d", p, pageRec.Code)
		}
		cfg, format, err := image.DecodeConfig(bytes.NewReader(pageRec.Body.Bytes()))
		if err != nil || format != "jpeg" || cfg.Width <= 0 || cfg.Height <= 0 {
			t.Fatalf("page %d invalid JPEG: format=%s cfg=%+v err=%v", p, format, cfg, err)
		}
	}

	// 2. Real XLS -> grid mode -> switch to native PDF mode.
	xlsBytes, err := os.ReadFile(filepath.Join(repoRoot, "backend/internal/preview/testdata/legacy/sample.xls"))
	if err != nil {
		t.Fatal(err)
	}
	xlsJob := responseView(t, uploadFileWithQuery(h, scopeA, "", "sample.xls", xlsBytes), http.StatusAccepted)
	xlsReady := waitStatusWithTimeout(t, h, xlsJob, scopeA, preview.Ready, 30*time.Second)
	if xlsReady.Kind != "spreadsheet" || xlsReady.Mode != "grid" {
		t.Fatalf("unexpected XLS grid job: %+v", xlsReady)
	}
	swRec := callJSON(h, http.MethodPost, "/api/v1/previews/"+xlsReady.ID+"/mode", scopeA, `{"mode":"pdf"}`)
	if swRec.Code != http.StatusAccepted {
		t.Fatalf("XLS switch to PDF HTTP %d: %s", swRec.Code, swRec.Body.String())
	}
	var xlsPDF previewResponse
	_ = json.Unmarshal(swRec.Body.Bytes(), &xlsPDF)
	xlsPDFReady := waitStatusWithTimeout(t, h, xlsPDF, scopeA, preview.Ready, 30*time.Second)
	if xlsPDFReady.Kind != "pdf" || xlsPDFReady.Mode != "pdf" {
		t.Fatalf("unexpected XLS PDF job: %+v", xlsPDFReady)
	}
	pdfArtifact := call(h, http.MethodGet, xlsPDFReady.ArtifactURL, scopeA, nil)
	if pdfArtifact.Code != http.StatusOK || !bytes.HasPrefix(pdfArtifact.Body.Bytes(), []byte("%PDF-")) {
		t.Fatalf("expected valid PDF bytes, got HTTP %d len=%d", pdfArtifact.Code, pdfArtifact.Body.Len())
	}
}
