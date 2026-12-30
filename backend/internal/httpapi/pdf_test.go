package httpapi

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"file-preview/backend/internal/preview"
)

func pdfWithMetadataDate(dateObject, mediaBox string) []byte {
	const metadata = `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"><rdf:Description rdf:about="" xmlns:xmp="http://ns.adobe.com/xap/1.0/"><xmp:ModifyDate>2019-02-13T10:29:25+08:00</xmp:ModifyDate></rdf:Description></rdf:RDF></x:xmpmeta>`
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R /Metadata 5 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox " + mediaBox + " /Resources << >> >>",
		"<< /CreationDate " + dateObject + " /ModDate " + dateObject + " >>",
		fmt.Sprintf("<< /Type /Metadata /Subtype /XML /Length %d >>\nstream\n%s\nendstream", len(metadata), metadata),
		"((D:20190213102925+08'00'))",
	}
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objects))
	for index, object := range objects {
		offsets[index] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", index+1, object)
	}
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, offset := range offsets {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R /Info 4 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	return buf.Bytes()
}

func TestPDFMetadataDatesDoNotBlockPreview(t *testing.T) {
	for _, test := range []struct {
		name, date string
	}{
		{"valid timezone", "(D:20190213102925+08'00')"},
		{"extra parentheses", "((D:20190213102925+08'00'))"},
		{"invalid date", "(not-a-date)"},
		{"hex string", fmt.Sprintf("<%x>", "(D:20190213102925+08'00')")},
		{"indirect date", "6 0 R"},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := testService(t, nil)
			pdf := pdfWithMetadataDate(test.date, "[0 0 200 200]")
			job := responseView(t, uploadFile(handler, scopeA, "metadata.pdf", pdf), http.StatusAccepted)
			job = waitStatus(t, handler, job, scopeA, preview.Ready)
			response := call(handler, "GET", job.ArtifactURL, scopeA, nil)
			if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), pdf) {
				t.Fatalf("PDF content changed while checking metadata: %d", response.Code)
			}
		})
	}
}

func TestPDFMetadataToleranceKeepsStructuralValidation(t *testing.T) {
	handler := testService(t, nil)
	pdf := pdfWithMetadataDate("((D:20190213102925+08'00'))", "[0 0]")
	job := responseView(t, uploadFile(handler, scopeA, "broken.pdf", pdf), http.StatusAccepted)
	job = waitStatus(t, handler, job, scopeA, preview.Failed)
	if job.ErrorCode != "invalid_artifact" || job.ArtifactURL != "" {
		t.Fatalf("invalid page structure was accepted: %+v", job)
	}
	if response := call(handler, "GET", job.StatusURL+"/artifact", scopeA, nil); response.Code != http.StatusConflict {
		t.Fatalf("invalid PDF artifact was published: %d", response.Code)
	}
}

func TestPDFArtifactConditionalCacheAndRange(t *testing.T) {
	handler := testService(t, nil)
	pdf := minimalPDF()
	fileServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write(pdf)
	}))
	defer fileServer.Close()

	job := responseView(t, uploadFile(handler, scopeA, "range-cache.pdf", pdf), http.StatusAccepted)
	job = waitStatus(t, handler, job, scopeA, preview.Ready)

	embed := postEmbedWithBody(t, handler, job.ID, `{"allowDownload":true}`)
	grant := extractGrant(t, embed.URL)

	// 1. 常规预览读取返回包含时间戳/体积的强 ETag、Range 能力与条件缓存头
	res := call(handler, "GET", job.ArtifactURL, grant, nil)
	if res.Code != http.StatusOK {
		t.Fatalf("artifact status = %d, want 200", res.Code)
	}
	if got := res.Header().Get("Accept-Ranges"); got != "bytes" {
		t.Fatalf("Accept-Ranges = %q, want bytes", got)
	}
	if got := res.Header().Get("Cache-Control"); got != "private, no-cache" {
		t.Fatalf("Cache-Control = %q, want private, no-cache", got)
	}
	if got := res.Header().Get("Vary"); got != "Authorization" {
		t.Fatalf("Vary = %q, want Authorization", got)
	}
	firstETag := res.Header().Get("ETag")
	if !strings.HasPrefix(firstETag, `"`+job.ID+"-") || !strings.HasSuffix(firstETag, `"`) {
		t.Fatalf("ETag = %q, want quoted versioned etag for %s", firstETag, job.ID)
	}

	// 2. 携带匹配 ETag 触发 304 Not Modified
	req304 := httptest.NewRequest(http.MethodGet, job.ArtifactURL, nil)
	applyTestAuth(req304, grant)
	req304.Header.Set("If-None-Match", firstETag)
	rec304 := httptest.NewRecorder()
	handler.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("conditional GET = %d (len=%d), want 304 empty body", rec304.Code, rec304.Body.Len())
	}

	// 3. HTTP Range 分片读取返回 206 及精确字节区间
	reqRange := httptest.NewRequest(http.MethodGet, job.ArtifactURL, nil)
	applyTestAuth(reqRange, grant)
	reqRange.Header.Set("Range", "bytes=0-31")
	recRange := httptest.NewRecorder()
	handler.ServeHTTP(recRange, reqRange)
	if recRange.Code != http.StatusPartialContent || !bytes.Equal(recRange.Body.Bytes(), pdf[:32]) {
		t.Fatalf("range GET = %d (len=%d), want 206 with first 32 bytes", recRange.Code, recRange.Body.Len())
	}

	// 4. forceUpdatedCache 重新生成同一任务后，ETag 必须更新且旧 ETag 不再命中 304
	urlSrv := sourceService(t, nil)
	urlJob1 := responseView(t, importURL(urlSrv, scopeA, urlInput{
		URL: fileServer.URL + "/doc.pdf",
	}), http.StatusAccepted)
	urlJob1 = waitStatus(t, urlSrv, urlJob1, scopeA, preview.Ready)
	urlGrant := extractGrant(t, postEmbedWithBody(t, urlSrv, urlJob1.ID, `{}`).URL)
	etagBefore := call(urlSrv, http.MethodGet, urlJob1.ArtifactURL, urlGrant, nil).Header().Get("ETag")
	time.Sleep(5 * time.Millisecond)
	urlJob2 := responseView(t, importURL(urlSrv, scopeA, urlInput{
		URL:               fileServer.URL + "/doc.pdf",
		ForceUpdatedCache: true,
	}), http.StatusAccepted)
	if urlJob2.ID != urlJob1.ID {
		t.Fatalf("expected forceUpdatedCache to reuse job ID %s, got %s", urlJob1.ID, urlJob2.ID)
	}
	urlJob2 = waitStatus(t, urlSrv, urlJob2, scopeA, preview.Ready)
	reqStale := httptest.NewRequest(http.MethodGet, urlJob2.ArtifactURL, nil)
	applyTestAuth(reqStale, urlGrant)
	reqStale.Header.Set("If-None-Match", etagBefore)
	recStale := httptest.NewRecorder()
	urlSrv.ServeHTTP(recStale, reqStale)
	if recStale.Code != http.StatusOK {
		t.Fatalf("regenerated artifact with stale ETag = %d, want 200", recStale.Code)
	}
	if etagAfter := recStale.Header().Get("ETag"); etagAfter == "" || etagAfter == etagBefore {
		t.Fatalf("expected regenerated ETag to change: before=%q after=%q", etagBefore, etagAfter)
	}

	// 5. 受控下载仍维持 no-store 且不返回 ETag
	dlRes := call(handler, "GET", job.ArtifactURL+"?download=1", grant, nil)
	if dlRes.Code != http.StatusOK {
		t.Fatalf("download status = %d, want 200", dlRes.Code)
	}
	if got := dlRes.Header().Get("Cache-Control"); got != "private, no-store" {
		t.Fatalf("download Cache-Control = %q, want private, no-store", got)
	}
	if got := dlRes.Header().Get("ETag"); got != "" {
		t.Fatalf("download ETag = %q, want empty", got)
	}

	// 6. 主动删除任务后，携带旧 ETag 仍必须返回 404，绝不误返 304
	if delRes := call(handler, "DELETE", job.StatusURL, scopeA, nil); delRes.Code != http.StatusOK {
		t.Fatalf("delete status = %d, want 200", delRes.Code)
	}
	reqAfterDel := httptest.NewRequest(http.MethodGet, job.ArtifactURL, nil)
	applyTestAuth(reqAfterDel, grant)
	reqAfterDel.Header.Set("If-None-Match", firstETag)
	recAfterDel := httptest.NewRecorder()
	handler.ServeHTTP(recAfterDel, reqAfterDel)
	if recAfterDel.Code != http.StatusNotFound {
		t.Fatalf("conditional GET after delete = %d, want 404", recAfterDel.Code)
	}
}
