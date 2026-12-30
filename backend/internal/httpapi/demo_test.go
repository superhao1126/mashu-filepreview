package httpapi

import (
	"bytes"
	"encoding/json"
	"html"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"file-preview/backend/internal/preview"
	"file-preview/backend/internal/storage/sqlite"
	"file-preview/frontend"
)

func demoTestHandler(t *testing.T, demoMode bool, samplesDir string, maxUpload int64) http.Handler {
	t.Helper()
	store, err := sqlite.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	svc := preview.NewService(store, nil, preview.Options{
		QueueSize: 16, MaxUpload: 5 << 20, MaxArtifact: 10 << 20, Timeout: 10 * time.Second,
	})
	ctx := t.Context()
	errs, wait := svc.Run(ctx, 2)
	t.Cleanup(func() {
		wait()
		select {
		case err := <-errs:
			if err != nil {
				t.Errorf("worker error: %v", err)
			}
		default:
		}
	})
	h, err := New(svc, Options{
		Credentials:     []AppCredential{NewAppCredential(appKeyA, scopeA)},
		GrantTTL:        15 * time.Minute,
		FrameAncestors:  "'self'",
		ParallelUploads: 4,
		BodyLimit:       6 << 20,
		DemoMode:        demoMode,
		DemoSamplesDir:  samplesDir,
		DemoMaxUpload:   maxUpload,
		Version:         "v1.1.0-test",
	}, frontend.Files(), fstest.MapFS{})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestDemoModeDisabledByDefault(t *testing.T) {
	h := demoTestHandler(t, false, "", 10<<20)
	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodGet, "/demo"},
		{http.MethodGet, "/demo/api/samples"},
		{http.MethodPost, "/demo/api/samples/test/preview"},
		{http.MethodPost, "/demo/api/upload"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s with demo_mode=false: want 404, got %d", tc.method, tc.path, rec.Code)
		}
	}
}

func TestDemoModeSamplesUploadWatermarkAndRateLimit(t *testing.T) {
	samplesDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(samplesDir, "hello.txt"), []byte("官方演示文本内容"), 0600); err != nil {
		t.Fatal(err)
	}
	manifest := `[{"id":"txt-demo","file":"hello.txt","name":"官方示例.txt","title":"文本示例","category":"文本","description":"示例说明"}]`
	if err := os.WriteFile(filepath.Join(samplesDir, "manifest.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}

	// Set tight DemoMaxUpload = 256 bytes to verify size cap independent of global MaxUpload.
	h := demoTestHandler(t, true, samplesDir, 256)

	// 1. GET / serves demo page and never leaks AppKey or AppSecret.
	homeReq := httptest.NewRequest(http.MethodGet, "/", nil)
	homeRec := httptest.NewRecorder()
	h.ServeHTTP(homeRec, homeReq)
	if homeRec.Code != http.StatusOK || !strings.Contains(homeRec.Body.String(), "多格式安全文档在线预览") {
		t.Fatalf("GET / in demo mode failed: %d", homeRec.Code)
	}
	if strings.Contains(homeRec.Body.String(), appKeyA) || strings.Contains(homeRec.Body.String(), scopeA) {
		t.Fatal("demo page leaked AppKey or AppSecret")
	}

	// 2. GET /demo/api/samples returns manifest.
	listReq := httptest.NewRequest(http.MethodGet, "/demo/api/samples", nil)
	listRec := httptest.NewRecorder()
	h.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), `"txt-demo"`) {
		t.Fatalf("GET /demo/api/samples failed: %d %s", listRec.Code, listRec.Body.String())
	}

	// 3. POST /demo/api/samples/{id}/preview issues pv2 grant without AppKey.
	sampleReq := httptest.NewRequest(http.MethodPost, "/demo/api/samples/txt-demo/preview",
		strings.NewReader(`{"watermark":"自定义样本水印","allowDownload":true,"allowPrint":false,"allowCopy":false}`))
	sampleReq.RemoteAddr = "198.51.100.10:5000"
	sampleRec := httptest.NewRecorder()
	h.ServeHTTP(sampleRec, sampleReq)
	if sampleRec.Code != http.StatusAccepted && sampleRec.Code != http.StatusOK {
		t.Fatalf("sample preview failed: %d %s", sampleRec.Code, sampleRec.Body.String())
	}
	var sampleResp struct {
		ID         string `json:"id"`
		PreviewURL string `json:"preview_url"`
	}
	_ = json.Unmarshal(sampleRec.Body.Bytes(), &sampleResp)
	if !strings.Contains(sampleResp.PreviewURL, "grant=pv2.") {
		t.Fatalf("expected pv2 grant in sample preview_url, got %q", sampleResp.PreviewURL)
	}

	// Path traversal sample id rejected.
	badSampleReq := httptest.NewRequest(http.MethodPost, "/demo/api/samples/..%2Fsecret/preview", nil)
	badSampleRec := httptest.NewRecorder()
	h.ServeHTTP(badSampleRec, badSampleReq)
	if badSampleRec.Code != http.StatusNotFound {
		t.Fatalf("traversal sample id: want 404, got %d", badSampleRec.Code)
	}

	// 4. Visitor upload exceeding DemoMaxUpload (256 B) rejected with 413.
	doUpload := func(ip, name string, data []byte, wm string) *httptest.ResponseRecorder {
		var body bytes.Buffer
		w := multipart.NewWriter(&body)
		if wm != "" {
			_ = w.WriteField("watermark", wm)
		}
		part, _ := w.CreateFormFile("file", name)
		_, _ = part.Write(data)
		_ = w.Close()
		req := httptest.NewRequest(http.MethodPost, "/demo/api/upload", &body)
		req.RemoteAddr = ip + ":12345"
		req.Header.Set("Content-Type", w.FormDataContentType())
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	tooBigRec := doUpload("198.51.100.20", "big.txt", bytes.Repeat([]byte("a"), 300), "")
	if tooBigRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized demo upload: want 413, got %d %s", tooBigRec.Code, tooBigRec.Body.String())
	}

	// 5. Valid upload enforces demo watermark even if visitor leaves watermark empty.
	okRec := doUpload("198.51.100.21", "visitor.txt", []byte("访客上传文本"), "")
	if okRec.Code != http.StatusAccepted && okRec.Code != http.StatusOK {
		t.Fatalf("valid demo upload failed: %d %s", okRec.Code, okRec.Body.String())
	}
	var upResp struct {
		PreviewURL string `json:"preview_url"`
	}
	_ = json.Unmarshal(okRec.Body.Bytes(), &upResp)
	viewerRec := call(h, http.MethodGet, upResp.PreviewURL, "", nil)
	if viewerRec.Code != http.StatusOK || !strings.Contains(html.UnescapeString(viewerRec.Body.String()), demoWatermarkBrand) {
		t.Fatalf("demo upload viewer missing forced demo watermark: %d %s", viewerRec.Code, viewerRec.Body.String())
	}

	// 6. Per-IP upload rate limiting (6/min -> 7th returns 429).
	for i := 0; i < demoUploadPerMinute; i++ {
		rec := doUpload("198.51.100.30", "r.txt", []byte("rate test"), "")
		if rec.Code != http.StatusAccepted && rec.Code != http.StatusOK {
			t.Fatalf("upload %d unexpectedly blocked: %d %s", i+1, rec.Code, rec.Body.String())
		}
	}
	blocked := doUpload("198.51.100.30", "r.txt", []byte("rate test"), "")
	if blocked.Code != http.StatusTooManyRequests || blocked.Header().Get("Retry-After") == "" {
		t.Fatalf("expected 429 demo_rate_limited on 7th upload, got %d %s", blocked.Code, blocked.Body.String())
	}
}

func TestDemoClientIPTrustsProxyOnlyFromPrivatePeer(t *testing.T) {
	pub := httptest.NewRequest(http.MethodGet, "/", nil)
	pub.RemoteAddr = "203.0.113.5:4321"
	pub.Header.Set("X-Real-IP", "1.2.3.4")
	if got := demoClientIP(pub); got != "203.0.113.5" {
		t.Fatalf("public peer must not spoof IP: got %q", got)
	}

	priv := httptest.NewRequest(http.MethodGet, "/", nil)
	priv.RemoteAddr = "127.0.0.1:4321"
	priv.Header.Set("X-Forwarded-For", "198.51.100.77, 10.0.0.1")
	if got := demoClientIP(priv); got != "198.51.100.77" {
		t.Fatalf("loopback proxy should extract real client IP: got %q", got)
	}
}
