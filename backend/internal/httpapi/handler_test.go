package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"file-preview/backend/internal/preview"
	"file-preview/backend/internal/storage/sqlite"
	"file-preview/frontend"
)

const (
	appKeyA = "fp_aaaaaaaaaaaaaaaa"
	scopeA  = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	appKeyB = "fp_bbbbbbbbbbbbbbbb"
	scopeB  = "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
)

func applyTestAuth(r *http.Request, token string) {
	switch {
	case token == "":
	case isGrantToken(token):
		r.Header.Set("Authorization", "Bearer "+token)
	case token == scopeA:
		r.Header.Set("X-App-Key", appKeyA)
		r.Header.Set("X-App-Secret", scopeA)
	case token == scopeB:
		r.Header.Set("X-App-Key", appKeyB)
		r.Header.Set("X-App-Secret", scopeB)
	default:
		r.Header.Set("X-App-Key", "fp_0000000000000000")
		r.Header.Set("X-App-Secret", token)
	}
}

func docxPackage(t *testing.T, marker string) []byte {
	t.Helper()
	var buf bytes.Buffer
	archive := zip.NewWriter(&buf)
	for _, name := range []string{"[Content_Types].xml", "word/document.xml"} {
		w, err := archive.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, marker); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func minimalPDF() []byte {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Resources << >> >>",
	}
	offsets := []int{}
	for i, obj := range objects {
		offsets = append(offsets, buf.Len())
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", i+1, obj)
	}
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, offset := range offsets {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	return buf.Bytes()
}

type testConverter func(context.Context, *os.File, string, io.Writer, int64) (int64, error)

func (convert testConverter) Convert(ctx context.Context, source *os.File, ext string, output io.Writer, maxBytes int64) (int64, error) {
	if convert == nil {
		return 0, fmt.Errorf("native preview tried to convert an Office document")
	}
	return convert(ctx, source, ext, output, maxBytes)
}

func (convert testConverter) ConvertToXLSX(ctx context.Context, source *os.File, ext string, output io.Writer, maxBytes int64) (int64, error) {
	if convert == nil {
		return 0, fmt.Errorf("native preview tried to convert an Office spreadsheet")
	}
	return convert(ctx, source, ext, output, maxBytes)
}

func testService(t *testing.T, converter preview.Converter) http.Handler {
	return testServiceOptions(t, converter, nil)
}

func testServiceOptions(t *testing.T, converter preview.Converter, configure func(*Options)) http.Handler {
	t.Helper()
	if converter == nil {
		converter = testConverter(nil)
	}
	st, err := sqlite.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	service := preview.NewService(st, converter, preview.Options{
		QueueSize: 1, MaxUpload: 1 << 20, MaxArtifact: 1 << 20, Timeout: 5 * time.Second,
		OfficeRevision: "test",
	})
	ctx, cancel := context.WithCancel(context.Background())
	errs, wait := service.Run(ctx, 1)
	t.Cleanup(func() {
		cancel()
		wait()
		select {
		case err := <-errs:
			t.Error(err)
		default:
		}
	})
	options := Options{
		Credentials:    []AppCredential{NewAppCredential(appKeyA, scopeA), NewAppCredential(appKeyB, scopeB)},
		FrameAncestors: "'self' http://127.0.0.1:8081", GrantTTL: time.Minute,
		ParallelUploads: 16, BodyLimit: (1 << 20) + (64 << 10),
		LocalConsole: true, LocalConsoleKey: sha256.Sum256([]byte("loopback-console-test")),
	}
	if configure != nil {
		configure(&options)
	}
	handler, err := New(service, options, frontend.Files(), fstest.MapFS{})
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func call(handler http.Handler, method, path, token string, reader io.Reader) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, reader)
	applyTestAuth(r, token)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func uploadFile(handler http.Handler, token, filename string, data []byte) *httptest.ResponseRecorder {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	file, err := form.CreateFormFile("file", filename)
	if err != nil {
		panic(err)
	}
	file.Write(data)
	form.Close()
	r := httptest.NewRequest("POST", "/api/v1/previews", &body)
	applyTestAuth(r, token)
	r.Header.Set("Content-Type", form.FormDataContentType())
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func responseView(t *testing.T, response *httptest.ResponseRecorder, code int) previewResponse {
	t.Helper()
	var view previewResponse
	if response.Code != code {
		t.Fatalf("expected HTTP %d, got %d: %s", code, response.Code, response.Body)
	}
	if err := json.Unmarshal(response.Body.Bytes(), &view); err != nil || view.ID == "" {
		t.Fatalf("invalid preview response: %s (%v)", response.Body, err)
	}
	return view
}

func waitStatus(t *testing.T, handler http.Handler, view previewResponse, token string, status preview.Status) previewResponse {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		view = responseView(t, call(handler, "GET", view.StatusURL, token, nil), http.StatusOK)
		if view.Status == status {
			return view
		}
		if view.Status == preview.Failed {
			t.Fatalf("preview failed while waiting for %q: %+v", status, view)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("did not reach %q: %+v", status, view)
	return view
}

func TestUploadPage(t *testing.T) {
	handler := testService(t, nil)
	r := httptest.NewRequest("GET", "http://127.0.0.1:7788/", nil)
	r.RemoteAddr = "127.0.0.1:5555"
	home := httptest.NewRecorder()
	handler.ServeHTTP(home, r)
	if home.Code != http.StatusOK || !strings.Contains(home.Body.String(), "/assets/upload.mjs") {
		t.Fatalf("GET / = %d %s", home.Code, home.Body.String())
	}
	if policy := home.Header().Get("Content-Security-Policy"); !strings.Contains(policy, "frame-src 'self'") ||
		!strings.Contains(policy, "form-action 'none'") {
		t.Fatalf("unexpected upload page policy: %q", policy)
	}
	if asset := call(handler, "GET", "/assets/upload.mjs", "", nil); asset.Code != http.StatusOK {
		t.Fatalf("upload script returned %d", asset.Code)
	}
	if unknown := call(handler, "GET", "/unknown", "", nil); unknown.Code != http.StatusNotFound {
		t.Fatalf("unregistered route returned %d", unknown.Code)
	}
}

func TestRootServesWelcomePageForRemoteAndConsoleForLoopback(t *testing.T) {
	handler := testServiceOptions(t, nil, func(options *Options) {
		options.Version = "v1.0.3-test"
	})

	// Remote / proxied visitor receives the welcome page with version instead of 404.
	remoteReq := httptest.NewRequest(http.MethodGet, "https://preview.rungos.cn/", nil)
	remoteReq.RemoteAddr = "198.51.100.10:44321"
	remoteReq.Header.Set("X-Forwarded-For", "198.51.100.10")
	remoteResp := httptest.NewRecorder()
	handler.ServeHTTP(remoteResp, remoteReq)
	if remoteResp.Code != http.StatusOK {
		t.Fatalf("remote GET / returned %d, want 200", remoteResp.Code)
	}
	body := remoteResp.Body.String()
	if !strings.Contains(body, "欢迎使用 mashu 预览服务") || !strings.Contains(body, "v1.0.3-test") {
		t.Fatalf("welcome page missing greeting or version: %s", body)
	}
	if strings.Contains(body, "/assets/upload.mjs") {
		t.Fatal("remote welcome page must not expose local upload console script")
	}

	// Direct loopback visitor still receives the local upload console.
	localReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7788/", nil)
	localReq.RemoteAddr = "127.0.0.1:54321"
	localResp := httptest.NewRecorder()
	handler.ServeHTTP(localResp, localReq)
	if localResp.Code != http.StatusOK || !strings.Contains(localResp.Body.String(), "/assets/upload.mjs") {
		t.Fatalf("loopback GET / did not serve local console: status=%d", localResp.Code)
	}
}

func TestLocalConsoleDoesNotAuthorizeRemoteOrCrossOriginRequests(t *testing.T) {
	handler := testService(t, nil)
	for _, attempt := range []struct {
		peer, host, origin string
	}{
		{"192.0.2.1:5555", "127.0.0.1:7788", "http://127.0.0.1:7788"},
		{"127.0.0.1:5555", "example.com", "http://example.com"},
		{"127.0.0.1:5555", "127.0.0.1:7788", "https://example.com"},
	} {
		request := httptest.NewRequest("POST", "http://"+attempt.host+"/api/v1/previews", nil)
		request.RemoteAddr = attempt.peer
		request.Header.Set("X-Preview-Local", "1")
		request.Header.Set("Origin", attempt.origin)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusUnauthorized {
			t.Errorf("unexpected response %d for %+v", response.Code, attempt)
		}
	}
}

func TestOfficeLifecycleAndPermissions(t *testing.T) {
	chinese := docxPackage(t, "中文预览")
	badOutput := docxPackage(t, "invalid converter response")
	pdf := minimalPDF()
	started := make(chan struct{}, 8)
	release := make(chan struct{})
	var releaseOnce sync.Once
	var conversions atomic.Int32
	converter := func(ctx context.Context, source *os.File, ext string, output io.Writer, _ int64) (int64, error) {
		if ext != "docx" {
			return 0, fmt.Errorf("unexpected conversion format %s", ext)
		}
		data, err := io.ReadAll(source)
		if err != nil {
			return 0, err
		}
		conversions.Add(1)
		started <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
		if bytes.Equal(data, badOutput) {
			return io.Copy(output, strings.NewReader("%PDF-1.4\nincorrect bytes"))
		}
		if !bytes.Equal(data, chinese) {
			t.Error("conversion input was changed")
		}
		return io.Copy(output, bytes.NewReader(pdf))
	}
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	handler := testService(t, testConverter(converter))

	first := responseView(t, uploadFile(handler, scopeA, "中文.docx", chinese), http.StatusAccepted)
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		t.Fatal("conversion did not start")
	}
	waitStatus(t, handler, first, scopeA, preview.Converting)
	second := responseView(t, uploadFile(handler, scopeB, "中文.docx", chinese), http.StatusAccepted)
	if second.ID == first.ID || second.Status != preview.Waiting {
		t.Fatalf("scope isolation or queue is broken: %+v", second)
	}
	if w := uploadFile(handler, scopeA, "bad.docx", badOutput); w.Code != http.StatusServiceUnavailable ||
		!strings.Contains(w.Body.String(), "queue_full") {
		t.Fatalf("expected queue_full, got %d %s", w.Code, w.Body)
	}

	responses := make(chan *httptest.ResponseRecorder, 8)
	for range cap(responses) {
		go func() { responses <- uploadFile(handler, scopeA, "renamed.docx", chinese) }()
	}
	for range cap(responses) {
		if result := responseView(t, <-responses, http.StatusOK); result.ID != first.ID {
			t.Fatalf("duplicate returned a new job %q", result.ID)
		}
	}
	for _, target := range []string{first.PreviewURL, first.StatusURL, first.StatusURL + "/artifact"} {
		if w := call(handler, "GET", target, "", nil); w.Code != http.StatusUnauthorized {
			t.Errorf("anonymous %s returned %d", target, w.Code)
		}
		if w := call(handler, "GET", target, scopeB, nil); w.Code != http.StatusNotFound {
			t.Errorf("other scope %s returned %d", target, w.Code)
		}
	}
	if w := call(handler, "GET", first.StatusURL+"/artifact", scopeA, nil); w.Code != http.StatusConflict {
		t.Fatalf("unready artifact returned %d", w.Code)
	}

	link := call(handler, "POST", first.StatusURL+"/embed", scopeA, nil)
	var grant struct{ URL string }
	if link.Code != http.StatusOK || json.Unmarshal(link.Body.Bytes(), &grant) != nil || grant.URL == "" {
		t.Fatalf("embed link failed: %d %s", link.Code, link.Body)
	}
	token := strings.SplitN(grant.URL, "?grant=", 2)[1]
	page := call(handler, "GET", grant.URL, "", nil)
	if page.Code != http.StatusOK ||
		!strings.Contains(page.Header().Get("Content-Security-Policy"), "frame-ancestors 'self' http://127.0.0.1:8081") ||
		page.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("preview iframe page failed: %d %v", page.Code, page.Header())
	}
	if w := call(handler, "GET", second.PreviewURL+"?grant="+token, "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("grant accepted for another page: %d", w.Code)
	}
	if w := call(handler, "GET", second.StatusURL, token, nil); w.Code != http.StatusNotFound {
		t.Fatalf("grant accepted for another status: %d", w.Code)
	}
	if w := call(handler, "POST", first.StatusURL+"/embed", token, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("read grant minted another grant: %d", w.Code)
	}
	j := preview.Job{ID: first.ID, Scope: appKeyA}
	expired := "pv1.1." + grantSignature(sha256.Sum256([]byte(scopeA)), j, "1", "")
	if w := call(handler, "GET", first.StatusURL, expired, nil); w.Code != http.StatusNotFound {
		t.Fatalf("expired grant returned %d", w.Code)
	}

	releaseOnce.Do(func() { close(release) })
	first = waitStatus(t, handler, first, token, preview.Ready)
	second = waitStatus(t, handler, second, scopeB, preview.Ready)
	if reused := responseView(t, uploadFile(handler, scopeA, "中文.docx", chinese), http.StatusOK); reused.ID != first.ID ||
		reused.Status != preview.Ready || conversions.Load() != 2 {
		t.Fatalf("ready cache was not reused: %+v (%d conversions)", reused, conversions.Load())
	}

	r := httptest.NewRequest("GET", first.ArtifactURL, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Range", "bytes=0-7")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusPartialContent || w.Body.String() != "%PDF-1.4" ||
		w.Header().Get("Content-Type") != "application/pdf" {
		t.Fatalf("invalid PDF range response: %d %s", w.Code, w.Body)
	}
	if w := call(handler, "GET", second.ArtifactURL, token, nil); w.Code != http.StatusNotFound {
		t.Fatalf("grant accepted for another artifact: %d", w.Code)
	}

	rejected := responseView(t, uploadFile(handler, scopeA, "bad.docx", badOutput), http.StatusAccepted)
	rejected = waitStatus(t, handler, rejected, scopeA, preview.Failed)
	if rejected.ErrorCode != "invalid_artifact" || rejected.ArtifactURL != "" {
		t.Fatalf("converter returned invalid bytes but artifact was published: %+v", rejected)
	}
	if w := call(handler, "GET", rejected.StatusURL+"/artifact", scopeA, nil); w.Code != http.StatusConflict {
		t.Fatalf("failed artifact returned %d", w.Code)
	}
	retry := responseView(t, uploadFile(handler, scopeA, "bad.docx", badOutput), http.StatusAccepted)
	if retry.ID != rejected.ID {
		t.Fatalf("failed job was not requeued under its existing ID: %+v", retry)
	}
	waitStatus(t, handler, retry, scopeA, preview.Failed)
}

func TestNativePDFAndText(t *testing.T) {
	handler := testService(t, nil)
	pdf := minimalPDF()
	native := responseView(t, uploadFile(handler, scopeA, "native.PDF", pdf), http.StatusAccepted)
	native = waitStatus(t, handler, native, scopeA, preview.Ready)
	if w := call(handler, "GET", native.ArtifactURL, scopeA, nil); !bytes.Equal(w.Body.Bytes(), pdf) {
		t.Fatal("native PDF bytes changed")
	}
	text := []byte("中文\n<script>示例</script>")
	plain := responseView(t, uploadFile(handler, scopeA, "notes.txt", text), http.StatusAccepted)
	plain = waitStatus(t, handler, plain, scopeA, preview.Ready)
	if w := call(handler, "GET", plain.ArtifactURL, scopeA, nil); !bytes.Equal(w.Body.Bytes(), text) ||
		w.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("bad text response: %d %s", w.Code, w.Body)
	}
	bad := responseView(t, uploadFile(handler, scopeA, "bad.txt", []byte{0xff}), http.StatusAccepted)
	waitStatus(t, handler, bad, scopeA, preview.Failed)
	if w := uploadFile(handler, scopeA, "unsupported.psd", []byte("sample")); w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("unsupported format returned %d", w.Code)
	}
	if w := uploadFile(handler, scopeA, "large.txt", make([]byte, (1<<20)+1)); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize upload returned %d", w.Code)
	}
}

func TestInteractiveDocsEndpoint(t *testing.T) {
	handler := testService(t, nil)
	w := call(handler, http.MethodGet, "/docs", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /docs returned HTTP %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("unexpected Content-Type: %q", ct)
	}
	csp := w.Header().Get("Content-Security-Policy")
	body := w.Body.String()
	if !strings.Contains(csp, "script-src 'nonce-") || !strings.Contains(csp, "style-src 'nonce-") {
		t.Fatalf("missing CSP nonces on /docs: %s", csp)
	}
	if !strings.Contains(body, "<style nonce=") || !strings.Contains(body, "<script nonce=") || !strings.Contains(body, "/api/v1/previews/url") {
		t.Fatal("/docs response missing nonce-tagged tags or API documentation content")
	}
}

func TestAppKeyAndAppSecretAuthBasicAndReload(t *testing.T) {
	store := NewCredentialStore(NewAppCredential(appKeyA, scopeA))
	handler := testServiceOptions(t, nil, func(opts *Options) {
		opts.Credentials = nil
		opts.CredentialStore = store
	})

	// 1. Legacy Bearer secret (non-grant) must be rejected.
	r := httptest.NewRequest(http.MethodGet, "/api/v1/stats", nil)
	r.Header.Set("Authorization", "Bearer "+scopeA)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("legacy Bearer secret accepted: %d", w.Code)
	}

	// 2. Wrong AppKey or missing AppSecret must be rejected.
	for _, pair := range [][2]string{{appKeyA, ""}, {"", scopeA}, {appKeyB, scopeA}, {appKeyA, scopeB}} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/stats", nil)
		if pair[0] != "" {
			req.Header.Set("X-App-Key", pair[0])
		}
		if pair[1] != "" {
			req.Header.Set("X-App-Secret", pair[1])
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("invalid app pair %v accepted: %d", pair, rec.Code)
		}
	}

	// 3. Valid X-App-Key + X-App-Secret succeeds.
	okReq := httptest.NewRequest(http.MethodGet, "/api/v1/stats", nil)
	okReq.Header.Set("X-App-Key", appKeyA)
	okReq.Header.Set("X-App-Secret", scopeA)
	okRec := httptest.NewRecorder()
	handler.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("valid X-App-Key/X-App-Secret failed: %d", okRec.Code)
	}

	// 4. Standard HTTP Basic auth (appKey:appSecret) also succeeds.
	basicReq := httptest.NewRequest(http.MethodGet, "/api/v1/stats", nil)
	basicReq.SetBasicAuth(appKeyA, scopeA)
	basicRec := httptest.NewRecorder()
	handler.ServeHTTP(basicRec, basicReq)
	if basicRec.Code != http.StatusOK {
		t.Fatalf("valid Basic appKey:appSecret failed: %d", basicRec.Code)
	}

	// 5. Runtime hot-reload via CredentialStore switches credentials atomically.
	newSecret := strings.Repeat("99", 32)
	store.Set(NewAppCredential(appKeyA, newSecret))
	oldRec := httptest.NewRecorder()
	handler.ServeHTTP(oldRec, okReq)
	if oldRec.Code != http.StatusUnauthorized {
		t.Fatalf("old AppSecret still accepted after reload: %d", oldRec.Code)
	}
	newReq := httptest.NewRequest(http.MethodGet, "/api/v1/stats", nil)
	newReq.Header.Set("X-App-Key", appKeyA)
	newReq.Header.Set("X-App-Secret", newSecret)
	newRec := httptest.NewRecorder()
	handler.ServeHTTP(newRec, newReq)
	if newRec.Code != http.StatusOK {
		t.Fatalf("reloaded AppSecret rejected: %d", newRec.Code)
	}
}

func TestSignedWatermarkTamperResistanceAndChildInheritance(t *testing.T) {
	handler := testService(t, nil)

	// Upload a ZIP containing a text file so we can test both embed and archive child inheritance.
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	f, err := zw.Create("docs/secret.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(f, "机密正文"); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	view := responseView(t, uploadFile(handler, scopeA, "bundle.zip", zipBuf.Bytes()), http.StatusAccepted)
	view = waitStatus(t, handler, view, scopeA, preview.Ready)

	// 1. Unknown/legacy watermark field in embed request must be rejected.
	badEmbed := call(handler, http.MethodPost, "/api/v1/previews/"+view.ID+"/embed", scopeA,
		strings.NewReader(`{"watermarkTxt":"B"}`))
	if badEmbed.Code != http.StatusBadRequest {
		t.Fatalf("obsolete watermarkTxt field accepted: %d %s", badEmbed.Code, badEmbed.Body)
	}

	// 2. Empty embed body yields watermark-free grant; query ?watermark= must NOT inject watermark.
	plainEmbed := call(handler, http.MethodPost, "/api/v1/previews/"+view.ID+"/embed", scopeA, nil)
	if plainEmbed.Code != http.StatusOK {
		t.Fatalf("plain embed failed: %d %s", plainEmbed.Code, plainEmbed.Body)
	}
	var plainResp struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(plainEmbed.Body.Bytes(), &plainResp); err != nil {
		t.Fatal(err)
	}
	plainPage := call(handler, http.MethodGet, plainResp.URL+"&watermark=forged", "", nil)
	if plainPage.Code != http.StatusOK || strings.Contains(plainPage.Body.String(), "data-watermark=") {
		t.Fatalf("unwatermarked grant accepted forged query watermark: %d %s", plainPage.Code, plainPage.Body)
	}

	// 3. Signed watermark in embed request is bound inside the 4-part grant and rendered in data-watermark.
	const signedWM = "张三 内部<&资料"
	wmEmbed := call(handler, http.MethodPost, "/api/v1/previews/"+view.ID+"/embed", scopeA,
		strings.NewReader(`{"watermark":"`+signedWM+`"}`))
	if wmEmbed.Code != http.StatusOK {
		t.Fatalf("watermarked embed failed: %d %s", wmEmbed.Code, wmEmbed.Body)
	}
	var wmResp struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(wmEmbed.Body.Bytes(), &wmResp); err != nil {
		t.Fatal(err)
	}
	parsedURL, err := url.Parse(wmResp.URL)
	if err != nil {
		t.Fatal(err)
	}
	grant := parsedURL.Query().Get("grant")
	parts := strings.Split(grant, ".")
	if len(parts) != 4 || parts[0] != "pv1" {
		t.Fatalf("expected 4-part signed watermark grant, got %q", grant)
	}
	wmPage := call(handler, http.MethodGet, wmResp.URL+"&watermark=tampered", "", nil)
	if wmPage.Code != http.StatusOK || !strings.Contains(wmPage.Body.String(), `data-watermark="张三 内部&lt;&amp;资料"`) {
		t.Fatalf("signed watermark not rendered verbatim: %d %s", wmPage.Code, wmPage.Body)
	}

	// 4. Stripping watermark segment or replacing watermark text invalidates the HMAC signature.
	strippedGrant := parts[0] + "." + parts[1] + "." + parts[3]
	if rec := call(handler, http.MethodGet, "/preview/"+view.ID+"?grant="+strippedGrant, "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("stripped watermark grant accepted: %d", rec.Code)
	}
	alteredWM := base64.RawURLEncoding.EncodeToString([]byte("伪造水印"))
	alteredGrant := parts[0] + "." + parts[1] + "." + alteredWM + "." + parts[3]
	if rec := call(handler, http.MethodGet, "/preview/"+view.ID+"?grant="+alteredGrant, "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("altered watermark grant accepted: %d", rec.Code)
	}

	// 5. Opening a child entry inside the archive with the parent watermarked grant enforces the parent watermark.
	childRec := call(handler, http.MethodPost, "/api/v1/previews/"+view.ID+"/entries/preview", grant,
		strings.NewReader(`{"path":"docs/secret.txt","watermark":"企图篡改"}`))
	if childRec.Code != http.StatusAccepted && childRec.Code != http.StatusOK {
		t.Fatalf("child archive entry failed: %d %s", childRec.Code, childRec.Body)
	}
	var childView previewResponse
	if err := json.Unmarshal(childRec.Body.Bytes(), &childView); err != nil {
		t.Fatal(err)
	}
	childPage := call(handler, http.MethodGet, childView.PreviewURL, "", nil)
	if childPage.Code != http.StatusOK || !strings.Contains(childPage.Body.String(), `data-watermark="张三 内部&lt;&amp;资料"`) {
		t.Fatalf("child archive preview did not inherit parent signed watermark: %d %s", childPage.Code, childPage.Body)
	}
}
