package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"file-preview/backend/internal/preview"
)

func TestGrantV2PermissionsWatermarkStyleAndControlledDownload(t *testing.T) {
	srv := testService(t, nil)
	uploaded := responseView(t, uploadFile(srv, scopeA, "contract.txt", []byte("机密合同正文")), http.StatusAccepted)
	waitStatus(t, srv, uploaded, scopeA, preview.Ready)

	// 1. Plain single-line watermark stays pv1 and blocks ?download=1.
	defaultEmbed := postEmbedWithBody(t, srv, uploaded.ID, `{"watermark":"仅限内部查看"}`)
	if !strings.Contains(defaultEmbed.URL, "grant=pv1.") {
		t.Fatalf("expected plain single-line watermark to stay pv1, got %s", defaultEmbed.URL)
	}
	defaultGrant := extractGrant(t, defaultEmbed.URL)
	rec := call(srv, http.MethodGet, "/api/v1/previews/"+uploaded.ID+"/artifact?download=1", defaultGrant, nil)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"download_not_allowed"`) {
		t.Fatalf("expected 403 download_not_allowed for default grant, got %d %s", rec.Code, rec.Body.String())
	}

	// 2. Extended permissions + multi-line watermark + custom style issues pv2.
	embedBody := `{
		"watermark": "张三 13800000000\n{{time}}\n禁止外传",
		"watermarkStyle": {"opacity": 0.25, "angle": -30, "fontSize": 18, "color": "#1e293b"},
		"allowDownload": true,
		"allowPrint": true,
		"allowCopy": false
	}`
	richEmbed := postEmbedWithBody(t, srv, uploaded.ID, embedBody)
	if !strings.Contains(richEmbed.URL, "grant=pv2.") {
		t.Fatalf("expected extended policy to issue pv2 grant, got %s", richEmbed.URL)
	}
	richGrant := extractGrant(t, richEmbed.URL)

	// Controlled download succeeds and returns Content-Disposition: attachment.
	dlRec := call(srv, http.MethodGet, "/api/v1/previews/"+uploaded.ID+"/artifact?download=1", richGrant, nil)
	if dlRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for authorized download, got %d %s", dlRec.Code, dlRec.Body.String())
	}
	if disp := dlRec.Header().Get("Content-Disposition"); !strings.HasPrefix(disp, "attachment;") {
		t.Fatalf("expected attachment disposition, got %q", disp)
	}

	// Tampered pv2 payload must be rejected.
	parts := strings.Split(richGrant, ".")
	if len(parts) != 4 {
		t.Fatalf("expected 4 parts in pv2 grant, got %q", richGrant)
	}
	mutated := parts[2][:len(parts[2])-1] + "A"
	if mutated == parts[2] {
		mutated = parts[2][:len(parts[2])-1] + "B"
	}
	tampered := parts[0] + "." + parts[1] + "." + mutated + "." + parts[3]
	tamperRec := call(srv, http.MethodGet, "/api/v1/previews/"+uploaded.ID+"/artifact?download=1", tampered, nil)
	if tamperRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for tampered pv2 grant, got %d", tamperRec.Code)
	}

	// Viewer HTML embeds verified data-policy JSON with all signed fields and action buttons.
	pageReq := httptest.NewRequest(http.MethodGet, richEmbed.URL, nil)
	pageReq.Header.Set("Accept", "text/html")
	pageRec := httptest.NewRecorder()
	srv.ServeHTTP(pageRec, pageReq)
	if pageRec.Code != http.StatusOK {
		t.Fatalf("expected 200 viewer page, got %d", pageRec.Code)
	}
	html := pageRec.Body.String()
	for _, want := range []string{`data-policy="`, `allowDownload`, `allowPrint`, `allowCopy`, `#1e293b`, `id="download-btn"`, `id="print-btn"`} {
		if !strings.Contains(html, want) {
			t.Fatalf("viewer page missing %q", want)
		}
	}
}

func TestGrantV2ValidationRejectsUnsafeWatermarkAndStyle(t *testing.T) {
	srv := testService(t, nil)
	uploaded := responseView(t, uploadFile(srv, scopeA, "note.txt", []byte("hello")), http.StatusAccepted)
	waitStatus(t, srv, uploaded, scopeA, preview.Ready)

	badPayloads := []string{
		`{"watermark":"a\nb\nc\nd\ne"}`,                             // > 4 lines
		`{"watermark":"ok","watermarkStyle":{"color":"red"}}`,       // non-hex CSS color
		`{"watermark":"ok","watermarkStyle":{"color":"url(x)"}}`,    // CSS injection attempt
		`{"watermark":"ok","watermarkStyle":{"opacity":0.9}}`,       // opacity > 0.60
		`{"watermark":"ok","watermarkStyle":{"opacity":0.01}}`,      // opacity < 0.05
		`{"watermark":"ok","watermarkStyle":{"angle":120}}`,         // angle out of range
		`{"watermark":"ok","watermarkStyle":{"fontSize":99}}`,       // fontSize > 48
		`{"watermark":"bad\u0007control"}`,                          // control char other than \n
	}
	for _, body := range badPayloads {
		rec := call(srv, http.MethodPost, "/api/v1/previews/"+uploaded.ID+"/embed", scopeA, strings.NewReader(body))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid embed payload %s, got %d %s", body, rec.Code, rec.Body.String())
		}
	}
}

func TestGrantV2InheritedByArchiveChild(t *testing.T) {
	srv := testService(t, nil)
	zipBytes := httpZIP(t, []struct {
		name    string
		rawName []byte
		body    []byte
		flags   uint16
	}{{name: "docs/readme.txt", body: []byte("hello child")}})
	parent := responseView(t, uploadFile(srv, scopeA, "bundle.zip", zipBytes), http.StatusAccepted)
	waitStatus(t, srv, parent, scopeA, preview.Ready)

	parentEmbed := postEmbedWithBody(t, srv, parent.ID, `{"watermark":"机密\n第2行","allowDownload":true,"allowPrint":true,"allowCopy":false}`)
	parentGrant := extractGrant(t, parentEmbed.URL)

	// Child entry preview requested via parent Bearer grant must inherit policy.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/previews/"+parent.ID+"/entries/preview",
		bytes.NewBufferString(`{"path":"docs/readme.txt"}`))
	req.Header.Set("Authorization", "Bearer "+parentGrant)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted && rec.Code != http.StatusOK {
		t.Fatalf("child preview failed: %d %s", rec.Code, rec.Body.String())
	}
	var child previewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &child); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, srv, child, scopeA, preview.Ready)
	if !strings.Contains(child.PreviewURL, "grant=pv2.") {
		t.Fatalf("expected child preview to inherit pv2 grant, got %s", child.PreviewURL)
	}
	childGrant := extractGrant(t, child.PreviewURL)
	dlRec := call(srv, http.MethodGet, "/api/v1/previews/"+child.ID+"/artifact?download=1", childGrant, nil)
	if dlRec.Code != http.StatusOK {
		t.Fatalf("expected child grant to inherit allowDownload, got %d %s", dlRec.Code, dlRec.Body.String())
	}
}

func postEmbedWithBody(t *testing.T, srv http.Handler, id, body string) struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
} {
	t.Helper()
	rec := call(srv, http.MethodPost, "/api/v1/previews/"+id+"/embed", scopeA, strings.NewReader(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("embed %s failed: %d %s", body, rec.Code, rec.Body.String())
	}
	var out struct {
		URL       string    `json:"url"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}
