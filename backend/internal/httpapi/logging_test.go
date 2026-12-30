package httpapi

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"file-preview/backend/internal/preview"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestPreviewLifecycleLoggingAndRedaction(t *testing.T) {
	var logs lockedBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	const secretToken = "top-secret-download-token-999"
	const secretPass = "my-secret-file-password"
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing.txt" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte("日志测试内容"))
	}))
	defer origin.Close()

	handler := sourceService(t, nil)

	// 1. Successful upload -> 预览已提交 + 预览就绪
	job := responseView(t, uploadFile(handler, scopeA, "note.txt", []byte("日志测试内容")), http.StatusAccepted)
	waitStatus(t, handler, job, scopeA, preview.Ready)

	// 2. Cache hit via URL with sensitive query params and password -> 预览已提交 reused=true, secrets redacted
	urlWithSecret := origin.URL + "/note.txt?token=" + secretToken
	reused := responseView(t, importURL(handler, scopeA, urlInput{
		URL: urlWithSecret, FilePassword: secretPass,
	}), http.StatusOK)
	if reused.ID != job.ID {
		t.Fatalf("expected reused job %s, got %s", job.ID, reused.ID)
	}

	// 3. Rejected upload (unsupported format) & rejected URL (404) -> 预览请求被拒绝
	if w := uploadFile(handler, scopeA, "deny.psd", []byte("x")); w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415, got %d", w.Code)
	}
	if w := importURL(handler, scopeA, urlInput{URL: origin.URL + "/missing.txt?token=" + secretToken}); w.Code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d", w.Code)
	}

	// 4. Worker failure -> 预览处理失败
	bad := responseView(t, uploadFile(handler, scopeA, "bad.txt", []byte{0x00, 0xff}), http.StatusAccepted)
	waitStatus(t, handler, bad, scopeA, preview.Failed)

	output := logs.String()
	for _, want := range []string{
		"msg=预览已提交",
		"msg=预览就绪",
		"msg=预览请求被拒绝",
		"msg=预览处理失败",
		"reused=true",
		"code=unsupported_format",
		"source_status=404",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("expected log substring %q not found in:\n%s", want, output)
		}
	}
	for _, secret := range []string{secretToken, secretPass, scopeA} {
		if strings.Contains(output, secret) {
			t.Fatalf("sensitive value %q leaked into logs:\n%s", secret, output)
		}
	}
}
