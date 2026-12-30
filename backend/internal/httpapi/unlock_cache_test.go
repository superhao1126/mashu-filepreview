package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/xuri/excelize/v2"

	"file-preview/backend/internal/preview"
)

func encryptTestPDF(t *testing.T, password string) []byte {
	t.Helper()
	var buf bytes.Buffer
	conf := model.NewDefaultConfiguration()
	conf.UserPW, conf.OwnerPW = password, "owner-secret"
	if err := api.Encrypt(context.Background(), bytes.NewReader(minimalPDF()), &buf, conf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func encryptTestDOCX(t *testing.T, password string) []byte {
	t.Helper()
	plain := append(docxPackage(t, "机密合同正文"), make([]byte, 8192)...)
	enc, err := excelize.Encrypt(plain, &excelize.Options{Password: password})
	if err != nil {
		t.Fatal(err)
	}
	return enc
}

func TestInteractiveUnlockEncryptedPDFAndPolicyInheritance(t *testing.T) {
	const password = "pdf-secret-2026"
	encPDF := encryptTestPDF(t, password)
	h := testService(t, nil)

	// 1. Upload encrypted PDF without password -> accepted -> failed(pdf_encrypted, unlockable: true).
	job := responseView(t, uploadFile(h, scopeA, "contract.pdf", encPDF), http.StatusAccepted)
	failed := waitStatus(t, h, job, scopeA, preview.Failed)
	if failed.ErrorCode != "pdf_encrypted" || !failed.Unlockable {
		t.Fatalf("expected unlockable pdf_encrypted, got %+v", failed)
	}

	// 2. Mint pv2 grant with custom watermark + restricted permissions.
	embedBody := `{"watermark":"机密审阅\n{{time}}","watermarkStyle":{"opacity":0.22,"angle":-20,"fontSize":15,"color":"#1d4ed8"},"allowDownload":true,"allowPrint":false,"allowCopy":false}`
	embedRec := call(h, http.MethodPost, "/api/v1/previews/"+failed.ID+"/embed", scopeA, strings.NewReader(embedBody))
	if embedRec.Code != http.StatusOK {
		t.Fatalf("embed failed: %d %s", embedRec.Code, embedRec.Body.String())
	}
	var embedResp struct {
		URL string `json:"url"`
	}
	_ = json.Unmarshal(embedRec.Body.Bytes(), &embedResp)
	u, err := url.Parse(embedResp.URL)
	if err != nil {
		t.Fatal(err)
	}
	grant := u.Query().Get("grant")
	if !strings.HasPrefix(grant, "pv2.") {
		t.Fatalf("expected pv2 grant, got %q", grant)
	}

	// 3. Wrong password returns 400 with remaining_attempts = 4.
	wrongRec := call(h, http.MethodPost, "/api/v1/previews/"+failed.ID+"/unlock", grant, strings.NewReader(`{"password":"wrong"}`))
	if wrongRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for wrong password, got %d %s", wrongRec.Code, wrongRec.Body.String())
	}
	var wrongBody struct {
		Error             string `json:"error"`
		RemainingAttempts int    `json:"remaining_attempts"`
	}
	_ = json.Unmarshal(wrongRec.Body.Bytes(), &wrongBody)
	if wrongBody.Error != "file_password_invalid" || wrongBody.RemainingAttempts != 4 {
		t.Fatalf("unexpected wrong password payload: %+v", wrongBody)
	}

	// 4. Correct password unlocks and returns a new job carrying inherited pv2 grant.
	okRec := call(h, http.MethodPost, "/api/v1/previews/"+failed.ID+"/unlock", grant, strings.NewReader(`{"password":"`+password+`"}`))
	unlocked := responseView(t, okRec, http.StatusAccepted)
	ready := waitStatus(t, h, unlocked, scopeA, preview.Ready)
	if ready.Kind != "pdf" {
		t.Fatalf("expected ready pdf job, got %+v", ready)
	}

	unlockedURL, err := url.Parse(unlocked.PreviewURL)
	if err != nil {
		t.Fatal(err)
	}
	unlockedGrant := unlockedURL.Query().Get("grant")
	if !strings.HasPrefix(unlockedGrant, "pv2.") {
		t.Fatalf("expected inherited pv2 grant, got %q", unlockedGrant)
	}

	// Verify viewer HTML carries the inherited policy and controlled download works.
	viewerRec := call(h, http.MethodGet, unlocked.PreviewURL, "", nil)
	if viewerRec.Code != http.StatusOK {
		t.Fatalf("viewer failed: %d", viewerRec.Code)
	}
	bodyStr := html.UnescapeString(viewerRec.Body.String())
	if !strings.Contains(bodyStr, `"allowDownload":true`) ||
		!strings.Contains(bodyStr, `"allowPrint":false`) ||
		!strings.Contains(bodyStr, `"allowCopy":false`) ||
		!strings.Contains(bodyStr, `#1d4ed8`) {
		t.Fatalf("unlocked viewer did not inherit signed policy: %s", bodyStr)
	}
	dlRec := call(h, http.MethodGet, ready.ArtifactURL+"?download=1", unlockedGrant, nil)
	if dlRec.Code != http.StatusOK || !strings.Contains(dlRec.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("expected controlled download 200 attachment, got %d %s", dlRec.Code, dlRec.Header().Get("Content-Disposition"))
	}

	// 5. Original locked source was immediately discarded after successful unlock.
	afterStatus := waitStatus(t, h, job, scopeA, preview.Failed)
	if afterStatus.Unlockable {
		t.Fatalf("expected original job unlockable=false after unlock, got %+v", afterStatus)
	}
	againRec := call(h, http.MethodPost, "/api/v1/previews/"+failed.ID+"/unlock", grant, strings.NewReader(`{"password":"`+password+`"}`))
	if againRec.Code != http.StatusGone {
		t.Fatalf("expected 410 locked_source_expired after discard, got %d %s", againRec.Code, againRec.Body.String())
	}
}

func TestInteractiveUnlockEncryptedDOCXAndZIP(t *testing.T) {
	const pw = "multi-format-pw"
	encDOCX := encryptTestDOCX(t, pw)
	encZIP := httpWinZipAESArchive(t, "内部/说明.txt", []byte("压缩包内密文内容"), pw)

	h := testService(t, testConverter(func(_ context.Context, _ *os.File, _ string, out io.Writer, _ int64) (int64, error) {
		return io.Copy(out, bytes.NewReader(minimalPDF()))
	}))

	// 1. Encrypted DOCX without password -> office_encrypted -> unlock -> ready.
	docJob := responseView(t, uploadFile(h, scopeA, "report.docx", encDOCX), http.StatusAccepted)
	docFailed := waitStatus(t, h, docJob, scopeA, preview.Failed)
	if docFailed.ErrorCode != "office_encrypted" || !docFailed.Unlockable {
		t.Fatalf("expected unlockable office_encrypted, got %+v", docFailed)
	}
	docUnlockRec := call(h, http.MethodPost, "/api/v1/previews/"+docFailed.ID+"/unlock", scopeA, strings.NewReader(`{"password":"`+pw+`"}`))
	docUnlocked := responseView(t, docUnlockRec, http.StatusAccepted)
	docReady := waitStatus(t, h, docUnlocked, scopeA, preview.Ready)
	if docReady.Kind != "pdf" {
		t.Fatalf("expected ready docx pdf, got %+v", docReady)
	}

	// 2. Encrypted ZIP without password -> archive_encrypted -> unlock -> ready archive.
	zipJob := responseView(t, uploadFile(h, scopeA, "bundle.zip", encZIP), http.StatusAccepted)
	zipFailed := waitStatus(t, h, zipJob, scopeA, preview.Failed)
	if zipFailed.ErrorCode != "archive_encrypted" || !zipFailed.Unlockable {
		t.Fatalf("expected unlockable archive_encrypted, got %+v", zipFailed)
	}
	zipUnlockRec := call(h, http.MethodPost, "/api/v1/previews/"+zipFailed.ID+"/unlock", scopeA, strings.NewReader(`{"password":"`+pw+`"}`))
	zipUnlocked := responseView(t, zipUnlockRec, http.StatusAccepted)
	zipReady := waitStatus(t, h, zipUnlocked, scopeA, preview.Ready)
	if zipReady.Kind != "archive" {
		t.Fatalf("expected ready unlocked archive, got %+v", zipReady)
	}
}

func TestUnlockRateLimiting(t *testing.T) {
	const pw = "real-secret"
	encPDF := encryptTestPDF(t, pw)
	h := testService(t, nil)

	job := responseView(t, uploadFile(h, scopeA, "locked.pdf", encPDF), http.StatusAccepted)
	failed := waitStatus(t, h, job, scopeA, preview.Failed)

	for i := 1; i <= 4; i++ {
		rec := call(h, http.MethodPost, "/api/v1/previews/"+failed.ID+"/unlock", scopeA, strings.NewReader(`{"password":"bad"}`))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("attempt %d: want 400, got %d %s", i, rec.Code, rec.Body.String())
		}
	}
	// 5th wrong attempt triggers 429 rate limit.
	fifth := call(h, http.MethodPost, "/api/v1/previews/"+failed.ID+"/unlock", scopeA, strings.NewReader(`{"password":"bad"}`))
	if fifth.Code != http.StatusTooManyRequests || fifth.Header().Get("Retry-After") == "" {
		t.Fatalf("5th wrong attempt: want 429 with Retry-After, got %d %s", fifth.Code, fifth.Body.String())
	}
	// Subsequent attempt even with the right password is blocked during cooldown.
	sixth := call(h, http.MethodPost, "/api/v1/previews/"+failed.ID+"/unlock", scopeA, strings.NewReader(`{"password":"`+pw+`"}`))
	if sixth.Code != http.StatusTooManyRequests {
		t.Fatalf("cooldown attempt: want 429, got %d %s", sixth.Code, sixth.Body.String())
	}
}

func TestDeletePreviewAndPurgeCache(t *testing.T) {
	h := testService(t, nil)

	jobA := responseView(t, uploadFile(h, scopeA, "a.txt", []byte("tenant A content")), http.StatusAccepted)
	readyA := waitStatus(t, h, jobA, scopeA, preview.Ready)
	jobB := responseView(t, uploadFile(h, scopeB, "b.txt", []byte("tenant B content")), http.StatusAccepted)
	readyB := waitStatus(t, h, jobB, scopeB, preview.Ready)

	// Mint embed grant for jobA.
	embedRec := call(h, http.MethodPost, "/api/v1/previews/"+readyA.ID+"/embed", scopeA, strings.NewReader(`{}`))
	var embedResp struct {
		URL string `json:"url"`
	}
	_ = json.Unmarshal(embedRec.Body.Bytes(), &embedResp)
	u, _ := url.Parse(embedResp.URL)
	grantA := u.Query().Get("grant")

	// Bearer grant cannot delete a preview.
	if rec := call(h, http.MethodDelete, "/api/v1/previews/"+readyA.ID, grantA, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for Bearer grant delete, got %d", rec.Code)
	}
	// Cross-tenant delete returns 404 and leaves scopeA intact.
	if rec := call(h, http.MethodDelete, "/api/v1/previews/"+readyA.ID, scopeB, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for cross-scope delete, got %d", rec.Code)
	}

	// Same-scope delete succeeds and immediately invalidates preview_url & artifact.
	delRec := call(h, http.MethodDelete, "/api/v1/previews/"+readyA.ID, scopeA, nil)
	if delRec.Code != http.StatusOK {
		t.Fatalf("expected 200 delete, got %d %s", delRec.Code, delRec.Body.String())
	}
	var delResp struct {
		Deleted        bool   `json:"deleted"`
		ID             string `json:"id"`
		ReclaimedBytes int64  `json:"reclaimed_bytes"`
	}
	_ = json.Unmarshal(delRec.Body.Bytes(), &delResp)
	if !delResp.Deleted || delResp.ID != readyA.ID || delResp.ReclaimedBytes <= 0 {
		t.Fatalf("unexpected delete response: %+v", delResp)
	}
	if rec := call(h, http.MethodGet, readyA.StatusURL, scopeA, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 status after delete, got %d", rec.Code)
	}
	if rec := call(h, http.MethodGet, embedResp.URL, "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 viewer after delete, got %d", rec.Code)
	}

	// Create another job in scopeA and test POST /api/v1/cache/purge.
	jobA2 := responseView(t, uploadFile(h, scopeA, "a2.txt", []byte("second tenant A file")), http.StatusAccepted)
	readyA2 := waitStatus(t, h, jobA2, scopeA, preview.Ready)

	// OlderThanSeconds=3600 should skip brand-new jobs.
	skipRec := call(h, http.MethodPost, "/api/v1/cache/purge", scopeA, strings.NewReader(`{"olderThanSeconds":3600}`))
	if skipRec.Code != http.StatusOK {
		t.Fatalf("purge skip failed: %d %s", skipRec.Code, skipRec.Body.String())
	}
	var skipRes preview.PurgeResult
	_ = json.Unmarshal(skipRec.Body.Bytes(), &skipRes)
	if skipRes.DeletedJobs != 0 || skipRes.RemainingJobs != 1 {
		t.Fatalf("expected 0 deleted / 1 remaining for fresh job, got %+v", skipRes)
	}

	// Full purge for scopeA removes readyA2 but leaves scopeB's readyB untouched.
	purgeRec := call(h, http.MethodPost, "/api/v1/cache/purge", scopeA, strings.NewReader(`{}`))
	if purgeRec.Code != http.StatusOK {
		t.Fatalf("purge all failed: %d %s", purgeRec.Code, purgeRec.Body.String())
	}
	var purgeRes preview.PurgeResult
	_ = json.Unmarshal(purgeRec.Body.Bytes(), &purgeRes)
	if purgeRes.DeletedJobs != 1 || purgeRes.RemainingJobs != 0 || purgeRes.ReclaimedBytes <= 0 {
		t.Fatalf("unexpected purge result: %+v", purgeRes)
	}
	if rec := call(h, http.MethodGet, readyA2.StatusURL, scopeA, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("expected scopeA job gone after purge, got %d", rec.Code)
	}
	if rec := call(h, http.MethodGet, readyB.StatusURL, scopeB, nil); rec.Code != http.StatusOK {
		t.Fatalf("scopeB job must not be purged by scopeA, got %d", rec.Code)
	}
	// Reject invalid negative olderThanSeconds.
	badPurge := httptest.NewRequest(http.MethodPost, "/api/v1/cache/purge", strings.NewReader(`{"olderThanSeconds":-1}`))
	applyTestAuth(badPurge, scopeA)
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badPurge)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for negative olderThanSeconds, got %d", badRec.Code)
	}
}
