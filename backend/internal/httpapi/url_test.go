package httpapi

import (
	"bytes"
	"context"
	"crypto/aes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"file-preview/backend/internal/preview"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/xuri/excelize/v2"
)

func sourceService(t *testing.T, converter preview.Converter) http.Handler {
	return testServiceOptions(t, converter, func(options *Options) {
		options.SourceHosts = []string{"127.0.0.1"}
		options.URLAESKey = "1234567890123456"
	})
}

func importURL(handler http.Handler, token string, input urlInput) *httptest.ResponseRecorder {
	body, _ := json.Marshal(input)
	r := httptest.NewRequest("POST", "/api/v1/previews/url", bytes.NewReader(body))
	applyTestAuth(r, token)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func TestURLDirectPreviewAndParameters(t *testing.T) {
	var downloaded atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloaded.Add(1)
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" ||
			r.Header.Get("X-App-Key") != "" || r.Header.Get("X-App-Secret") != "" {
			t.Error("preview credentials reached the source")
		}
		io.WriteString(w, "链接中的中文合同")
	}))
	defer origin.Close()
	handler := sourceService(t, nil)
	fileURL := origin.URL + "/合同.txt?signature=a%2Bb%26c"

	// Query-parameter ?key= must no longer be accepted on /onlinePreview.
	queryKeyParams := url.Values{"url": {fileURL}, "key": {scopeA}}
	if w := call(handler, "GET", "/onlinePreview?"+queryKeyParams.Encode(), "", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("query key auth accepted on /onlinePreview: %d", w.Code)
	}

	for _, raw := range []string{fileURL, base64.StdEncoding.EncodeToString([]byte(fileURL))} {
		params := url.Values{"url": {raw}, "page": {"2"}, "highlightall": {"合同"}, "watermark": {"内部<&资料"}, "kkagent": {"true"}}
		response := call(handler, "GET", "/onlinePreview?"+params.Encode(), scopeA, nil)
		if response.Code != http.StatusSeeOther {
			t.Fatalf("preview: %d %s", response.Code, response.Body)
		}
		location, err := url.Parse(response.Header().Get("Location"))
		if err != nil || location.Query().Get("grant") == "" || location.Query().Get("page") != "2" ||
			location.Query().Get("highlightall") != "合同" || location.Query().Get("watermark") != "" ||
			strings.Contains(location.String(), scopeA) || strings.Contains(location.String(), "signature") {
			t.Fatalf("unexpected redirect: %s %v", location, err)
		}
		page := call(handler, "GET", location.String(), "", nil)
		if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "viewer.mjs") ||
			!strings.Contains(page.Body.String(), `data-watermark="内部&lt;&amp;资料"`) {
			t.Fatalf("redirect did not open a usable watermarked preview: %d %s", page.Code, page.Body)
		}
	}
	if downloaded.Load() != 2 {
		t.Fatalf("expected source downloads, got %d", downloaded.Load())
	}
}

func TestURLImportFilenameAuthAndScope(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		if !ok || user != "user" || password != "p&中文" || r.URL.Query().Has("basic.pass") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''%E5%90%88%E5%90%8C.txt")
		io.WriteString(w, "合同内容")
	}))
	defer origin.Close()
	handler := sourceService(t, nil)
	fileURL := origin.URL + "/download?basic.name=user&basic.pass=" + url.QueryEscape("p&中文")
	view := responseView(t, importURL(handler, scopeA, urlInput{URL: fileURL}), http.StatusAccepted)
	if view.Name != "合同.txt" || view.ExpiresAt == nil {
		t.Fatalf("unexpected response: %+v", view)
	}
	view = waitStatus(t, handler, view, scopeA, preview.Ready)
	if response := call(handler, "GET", view.ArtifactURL, scopeA, nil); response.Body.String() != "合同内容" {
		t.Fatalf("wrong artifact: %s", response.Body)
	}
	if response := call(handler, "GET", view.StatusURL, scopeB, nil); response.Code != http.StatusNotFound {
		t.Fatalf("source preview crossed scope: %d", response.Code)
	}
	view = responseView(t, importURL(handler, scopeA, urlInput{URL: fileURL, Filename: "指定.txt"}), http.StatusOK)
	// Within a scope the existing content identity wins, including its original name.
	if view.ID == "" {
		t.Fatal("missing reused identity")
	}
}

func TestURLRejectionsAndDownloadLimits(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/missing.txt":
			w.WriteHeader(http.StatusNotFound)
		case "/large.txt":
			io.WriteString(w, strings.Repeat("a", (1<<20)+1))
		case "/redirect.txt":
			http.Redirect(w, r, "http://localhost/blocked.txt", http.StatusFound)
		case "/empty.txt":
		default:
			io.WriteString(w, "test")
		}
	}))
	defer origin.Close()
	handler := sourceService(t, nil)
	for _, test := range []struct {
		input urlInput
		code  int
		error string
	}{
		{urlInput{URL: "file:///etc/passwd"}, 400, "invalid_source_url"},
		{urlInput{URL: "http://user:password@example.com/a.txt"}, 400, "invalid_source_url"},
		{urlInput{URL: "http://other.example/a.txt"}, 403, "source_host_forbidden"},
		{urlInput{URL: origin.URL + "/missing.txt"}, 502, "source_download_failed"},
		{urlInput{URL: origin.URL + "/large.txt"}, 413, "upload_too_large"},
		{urlInput{URL: origin.URL + "/empty.txt"}, 400, "empty_file"},
		{urlInput{URL: origin.URL + "/download"}, 415, "unsupported_format"},
		{urlInput{URL: origin.URL + "/redirect.txt"}, 403, "source_host_forbidden"},
		{urlInput{URL: origin.URL + "/a.txt", Page: -1}, 400, "invalid_source_request"},
	} {
		response := importURL(handler, scopeA, test.input)
		if response.Code != test.code || !strings.Contains(response.Body.String(), test.error) {
			t.Errorf("%+v: got %d %s", test.input, response.Code, response.Body)
		}
	}
	if response := importURL(handler, "", urlInput{URL: origin.URL + "/a.txt"}); response.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous URL import: %d", response.Code)
	}
	if response := call(handler, "HEAD", "/onlinePreview?url="+url.QueryEscape(origin.URL+"/a.txt"), scopeA, nil); response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("HEAD created a preview: %d", response.Code)
	}
	private := testService(t, nil)
	if response := importURL(private, scopeA, urlInput{URL: origin.URL + "/a.txt"}); response.Code != http.StatusForbidden {
		t.Fatalf("default policy fetched loopback: %d %s", response.Code, response.Body)
	}
}

func TestBrowserPreviewFailureReportsSourceStatus(t *testing.T) {
	const secret = "private-download-token"
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing.doc" {
			http.Error(w, secret, http.StatusNotFound)
			return
		}
		io.WriteString(w, "doc sample")
	}))
	defer origin.Close()
	handler := sourceService(t, nil)
	missing := origin.URL + "/missing.doc?token=" + secret
	for _, test := range []struct {
		path   string
		status int
		phrase string
	}{
		{"/onlinePreview?url=" + url.QueryEscape(missing), http.StatusBadGateway, "未找到源文件（HTTP 404）"},
		{"/onlinePreview?url=" + url.QueryEscape(origin.URL+"/available.psd"), http.StatusUnsupportedMediaType, "暂不支持此文件格式"},
		{"/preview/" + strings.Repeat("0", 32) + "?grant=pv1.expired", http.StatusNotFound, "预览链接已过期或当前无权访问"},
	} {
		r := httptest.NewRequest(http.MethodGet, test.path, nil)
		applyTestAuth(r, scopeA)
		r.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		body := w.Body.String()
		if w.Code != test.status || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") ||
			!strings.Contains(body, "无法预览此文件") || !strings.Contains(body, test.phrase) || strings.Contains(body, secret) {
			t.Fatalf("unexpected browser error page: HTTP %d %s", w.Code, body)
		}
		if !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'self' http://127.0.0.1:8081") {
			t.Fatalf("failure page did not preserve iframe policy: %s", w.Header().Get("Content-Security-Policy"))
		}
	}
	response := importURL(handler, scopeA, urlInput{URL: missing})
	var problem previewProblem
	if err := json.Unmarshal(response.Body.Bytes(), &problem); err != nil ||
		response.Code != http.StatusBadGateway || problem.Error != "source_download_failed" || problem.SourceStatus != 404 ||
		!strings.Contains(problem.Message, "HTTP 404") || strings.Contains(response.Body.String(), secret) {
		t.Fatalf("unexpected JSON download error: HTTP %d %s (%v)", response.Code, response.Body, err)
	}
}

func TestURLDownloadTimeout(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer origin.Close()
	handler := testServiceOptions(t, nil, func(options *Options) {
		options.SourceHosts = []string{"127.0.0.1"}
		options.SourceTimeout = 30 * time.Millisecond
	})
	response := importURL(handler, scopeA, urlInput{URL: origin.URL + "/a.txt"})
	if response.Code != http.StatusGatewayTimeout {
		t.Fatalf("download timeout: %d %s", response.Code, response.Body)
	}
}

func TestURLFullFilenameAndForceRefresh(t *testing.T) {
	var conversions atomic.Int32
	converter := func(_ context.Context, _ *os.File, _ string, out io.Writer, _ int64) (int64, error) {
		conversions.Add(1)
		return io.Copy(out, bytes.NewReader(minimalPDF()))
	}
	file := docxPackage(t, "test")
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(file) }))
	defer origin.Close()
	handler := sourceService(t, testConverter(converter))
	input := urlInput{URL: origin.URL + "/download?fullfilename=" + url.QueryEscape("合同.docx")}
	first := responseView(t, importURL(handler, scopeA, input), http.StatusAccepted)
	waitStatus(t, handler, first, scopeA, preview.Ready)
	responseView(t, importURL(handler, scopeA, input), http.StatusOK)
	input.ForceUpdatedCache = true
	second := responseView(t, importURL(handler, scopeA, input), http.StatusAccepted)
	waitStatus(t, handler, second, scopeA, preview.Ready)
	if first.ID != second.ID || conversions.Load() != 2 {
		t.Fatalf("force refresh did not update the cached task: %s %s, %d conversions", first.ID, second.ID, conversions.Load())
	}
}

func TestURLFilePasswordsAndCache(t *testing.T) {
	const password = "文件密码123"
	var encryptedPDF bytes.Buffer
	conf := model.NewDefaultConfiguration()
	conf.UserPW, conf.OwnerPW = password, "owner-password"
	if err := api.Encrypt(context.Background(), bytes.NewReader(minimalPDF()), &encryptedPDF, conf); err != nil {
		t.Fatal(err)
	}
	// ZIP allows trailing bytes; pad this tiny fixture so Encrypt uses regular CFB sectors.
	officePlain := append(docxPackage(t, "test"), make([]byte, 8192)...)
	encryptedOffice, err := excelize.Encrypt(officePlain, &excelize.Options{Password: password})
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := excelize.Decrypt(encryptedOffice, &excelize.Options{Password: password}); err != nil || len(plain) == 0 {
		t.Fatalf("Office password fixture does not decrypt: %v, %d bytes", err, len(plain))
	}
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".pdf") {
			w.Write(encryptedPDF.Bytes())
		} else {
			w.Write(encryptedOffice)
		}
	}))
	defer origin.Close()
	converter := func(_ context.Context, _ *os.File, _ string, out io.Writer, _ int64) (int64, error) {
		return io.Copy(out, bytes.NewReader(minimalPDF()))
	}
	handler := sourceService(t, testConverter(converter))
	for _, ext := range []string{"pdf", "docx"} {
		t.Logf("testing encrypted %s", ext)
		input := urlInput{URL: origin.URL + "/合同." + ext, FilePassword: "wrong"}
		if response := importURL(handler, scopeA, input); response.Code != http.StatusBadRequest {
			t.Fatalf("wrong %s password accepted: %d %s", ext, response.Code, response.Body)
		}
		input.FilePassword, input.UsePasswordCache = password, true
		view := responseView(t, importURL(handler, scopeA, input), http.StatusAccepted)
		waitStatus(t, handler, view, scopeA, preview.Ready)
		input.FilePassword = ""
		cached := responseView(t, importURL(handler, scopeA, input), http.StatusOK)
		if cached.ID != view.ID {
			t.Fatal("password cache did not reuse plaintext identity")
		}
		input.UsePasswordCache = false
		noCache := responseView(t, importURL(handler, scopeA, input), http.StatusAccepted)
		if noCache.ID == view.ID {
			t.Fatalf("password cache used without opt-in for %s", ext)
		}
		failed := waitStatus(t, handler, noCache, scopeA, preview.Failed)
		wantErr := "pdf_encrypted"
		if ext == "docx" {
			wantErr = "office_encrypted"
		}
		if failed.ErrorCode != wantErr || !failed.Unlockable {
			t.Fatalf("expected unlockable %s without password cache, got %+v", wantErr, failed)
		}
	}
}

func TestAESDecodeAndImport(t *testing.T) {
	key := []byte("1234567890123456")
	h := &handler{urlAESKey: key}
	// Ciphertext generated independently with Node's aes-128-ecb, PKCS#7 padding.
	const raw = "https://example.com/合同.docx"
	block, _ := aes.NewCipher(key)
	plain := []byte(raw)
	padding := aes.BlockSize - len(plain)%aes.BlockSize
	plain = append(plain, bytes.Repeat([]byte{byte(padding)}, padding)...)
	for i := 0; i < len(plain); i += aes.BlockSize {
		block.Encrypt(plain[i:i+aes.BlockSize], plain[i:i+aes.BlockSize])
	}
	ciphertext := base64.StdEncoding.EncodeToString(plain)
	if ciphertext != "aRKLDE6rEgSK7sfJ63tsS8RvDsZEZYfEgYa/Pm3wWoQ=" {
		t.Fatal("ciphertext differs from the independent Node/CryptoJS-compatible vector")
	}
	decoded, err := h.decodeSourceURL(ciphertext, "aes")
	if err != nil || decoded.Host != "example.com" || decoded.Path != "/合同.docx" {
		t.Fatalf("AES decode: %v %v", decoded, err)
	}
	for _, raw := range []string{"", "not base64", base64.StdEncoding.EncodeToString(make([]byte, 16))} {
		if _, err := h.decodeSourceURL(raw, "aes"); err == nil {
			t.Fatal("invalid AES ciphertext accepted")
		}
	}
	if _, err := h.decodeSourceURL(ciphertext, "unknown"); err == nil {
		t.Fatal("unknown encryption accepted")
	}
	response := call(sourceService(t, nil), "GET", "/integrated", "", nil)
	if response.Code != 200 {
		t.Fatalf("integration documentation status: %d", response.Code)
	}
	body := response.Body.String()
	for _, token := range []string{
		"usePasswordCache",
		".ofd",
		".eml",
		".xmind",
		".epub",
		".mp4",
		"/entries/preview",
		"/api/v1/stats",
		"/metrics",
		"cache_ttl_days",
		"cache_max_mb",
		"cache_cleanup_minutes",
	} {
		if !strings.Contains(body, token) {
			t.Fatalf("integration documentation missing %q", token)
		}
	}
}

func TestURLDirectLocalNavigation(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "test") }))
	defer origin.Close()
	handler := sourceService(t, nil)
	for _, site := range []string{"none", "same-origin", "cross-site"} {
		r := httptest.NewRequest("GET", "http://127.0.0.1:7788/onlinePreview?url="+url.QueryEscape(origin.URL+"/a.txt"), nil)
		r.RemoteAddr = "127.0.0.1:5555"
		r.Header.Set("Sec-Fetch-Mode", "navigate")
		r.Header.Set("Sec-Fetch-Site", site)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		want := http.StatusSeeOther
		if site == "cross-site" {
			want = http.StatusUnauthorized
		}
		if w.Code != want {
			t.Errorf("local navigation from %s: %d %s", site, w.Code, w.Body)
		}
	}
}
