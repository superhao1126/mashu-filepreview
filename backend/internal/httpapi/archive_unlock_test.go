package httpapi

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"crypto/aes"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/binary"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/pbkdf2"

	"file-preview/backend/internal/preview"
)

func httpWinZipAESArchive(t *testing.T, entryName string, plain []byte, password string) []byte {
	t.Helper()
	var cbuf bytes.Buffer
	fw, err := flate.NewWriter(&cbuf, flate.DefaultCompression)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(plain)
	_ = fw.Close()
	comp := cbuf.Bytes()

	salt := []byte{11, 22, 33, 44, 55, 66, 77, 88, 99, 100, 101, 102, 103, 104, 105, 106}
	derived := pbkdf2.Key([]byte(password), salt, 1000, 66, sha1.New)
	block, err := aes.NewCipher(derived[:32])
	if err != nil {
		t.Fatal(err)
	}
	cipherData := make([]byte, len(comp))
	var counter, keystream [aes.BlockSize]byte
	for offset, ctr := 0, uint64(1); offset < len(comp); offset, ctr = offset+aes.BlockSize, ctr+1 {
		binary.LittleEndian.PutUint64(counter[:8], ctr)
		block.Encrypt(keystream[:], counter[:])
		chunk := min(aes.BlockSize, len(comp)-offset)
		for j := range chunk {
			cipherData[offset+j] = comp[offset+j] ^ keystream[j]
		}
	}
	mac := hmac.New(sha1.New, derived[32:64])
	_, _ = mac.Write(cipherData)
	authCode := mac.Sum(nil)[:10]

	var raw bytes.Buffer
	raw.Write(salt)
	raw.Write(derived[64:66])
	raw.Write(cipherData)
	raw.Write(authCode)

	extra := []byte{0x01, 0x99, 0x07, 0x00, 0x02, 0x00, 'A', 'E', 0x03, 0x08, 0x00}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateRaw(&zip.FileHeader{
		Name:               entryName,
		Method:             99,
		Flags:              0x0001 | 0x0800,
		Extra:              extra,
		CompressedSize64:   uint64(raw.Len()),
		UncompressedSize64: uint64(len(plain)),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write(raw.Bytes())
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func uploadFileWithPassword(h http.Handler, token, name string, content []byte, password string) *httptest.ResponseRecorder {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	if password != "" {
		_ = w.WriteField("filePassword", password)
	}
	part, _ := w.CreateFormFile("file", name)
	_, _ = part.Write(content)
	_ = w.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/previews", &body)
	applyTestAuth(req, token)
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestEncryptedArchiveUploadAndChildExtraction(t *testing.T) {
	testPass := t.Name() + "-pw"
	const secretText = "加密压缩包内的真实文本内容"
	encZIP := httpWinZipAESArchive(t, "机密资料/正文.txt", []byte(secretText), testPass)
	h := testService(t, nil)

	// 1. Wrong password rejected immediately with 400 file_password_invalid.
	badRec := uploadFileWithPassword(h, scopeA, "secret.zip", encZIP, "wrong-password")
	if badRec.Code != http.StatusBadRequest || !strings.Contains(badRec.Body.String(), "file_password_invalid") {
		t.Fatalf("expected 400 file_password_invalid, got %d %s", badRec.Code, badRec.Body.String())
	}

	// 2. Without password, keeps existing contract: accepted -> failed with archive_encrypted.
	noPwJob := responseView(t, uploadFile(h, scopeA, "secret.zip", encZIP), http.StatusAccepted)
	noPwRes := waitStatus(t, h, noPwJob, scopeA, preview.Failed)
	if noPwRes.ErrorCode != "archive_encrypted" {
		t.Fatalf("expected archive_encrypted without password, got %+v", noPwRes)
	}

	// 3. Correct password unlocks, builds tree, and allows extracting child without re-entering password.
	okJob := responseView(t, uploadFileWithPassword(h, scopeA, "secret.zip", encZIP, testPass), http.StatusAccepted)
	ready := waitStatus(t, h, okJob, scopeA, preview.Ready)
	if ready.Kind != "archive" {
		t.Fatalf("expected ready archive job, got %+v", ready)
	}
	treeRec := call(h, http.MethodGet, ready.ArtifactURL, scopeA, nil)
	if treeRec.Code != http.StatusOK || !strings.Contains(treeRec.Body.String(), "正文.txt") {
		t.Fatalf("unexpected archive tree: %d %s", treeRec.Code, treeRec.Body.String())
	}

	// 4. Same encrypted upload + correct password reuses cached unlocked job (200 OK).
	reused := responseView(t, uploadFileWithPassword(h, scopeA, "renamed.zip", encZIP, testPass), http.StatusOK)
	if reused.ID != okJob.ID {
		t.Fatalf("expected cache reuse %s, got %s", okJob.ID, reused.ID)
	}

	// 5. Extract child entry using parent watermarked grant -> child inherits watermark & content matches.
	embedRec := callJSON(h, http.MethodPost, "/api/v1/previews/"+ready.ID+"/embed", scopeA, `{"watermark":"李四 内部资料"}`)
	var embedResp struct {
		URL string `json:"url"`
	}
	_ = json.Unmarshal(embedRec.Body.Bytes(), &embedResp)
	parsed, _ := url.Parse(embedResp.URL)
	parentGrant := parsed.Query().Get("grant")

	childRec := callJSON(h, http.MethodPost, "/api/v1/previews/"+ready.ID+"/entries/preview", parentGrant, `{"path":"机密资料/正文.txt"}`)
	if childRec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for child entry preview, got %d %s", childRec.Code, childRec.Body.String())
	}
	var childJob previewResponse
	_ = json.Unmarshal(childRec.Body.Bytes(), &childJob)
	childReady := waitStatus(t, h, childJob, scopeA, preview.Ready)
	childArtifact := call(h, http.MethodGet, childReady.ArtifactURL, scopeA, nil)
	if childArtifact.Code != http.StatusOK || childArtifact.Body.String() != secretText {
		t.Fatalf("unexpected child artifact: %d %q", childArtifact.Code, childArtifact.Body.String())
	}
	childViewer := call(h, http.MethodGet, childJob.PreviewURL, "", nil)
	if !strings.Contains(childViewer.Body.String(), `data-watermark="李四 内部资料"`) {
		t.Fatalf("child preview did not inherit parent watermark: %s", childViewer.Body.String())
	}
}

func TestEncryptedArchiveURLWithPasswordCache(t *testing.T) {
	testPass := t.Name() + "-pw"
	encZIP := httpWinZipAESArchive(t, "readme.txt", []byte("from url cache"), testPass)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(encZIP)
	}))
	defer origin.Close()

	h := sourceService(t, nil)
	firstRec := importURL(h, scopeA, urlInput{
		URL:              origin.URL + "/bundle.zip",
		FilePassword:     testPass,
		UsePasswordCache: true,
	})
	firstJob := responseView(t, firstRec, http.StatusAccepted)
	waitStatus(t, h, firstJob, scopeA, preview.Ready)

	// Second call without password but usePasswordCache=true hits cached password and reuses job.
	secondRec := importURL(h, scopeA, urlInput{
		URL:              origin.URL + "/bundle.zip",
		UsePasswordCache: true,
	})
	secondJob := responseView(t, secondRec, http.StatusOK)
	if secondJob.ID != firstJob.ID {
		t.Fatalf("expected cached password to reuse job %s, got %s", firstJob.ID, secondJob.ID)
	}
}

func TestRealSystemEncryptedZIPInterop(t *testing.T) {
	zipBin, err := exec.LookPath("zip")
	if err != nil {
		t.Skip("system zip command unavailable")
	}
	dir := t.TempDir()
	srcFile := filepath.Join(dir, "hello.txt")
	if err := os.WriteFile(srcFile, []byte("real system zip crypto interop"), 0600); err != nil {
		t.Fatal(err)
	}
	testPass := t.Name() + "-pw"
	zipPath := filepath.Join(dir, "real.zip")
	cmd := exec.Command(zipBin, "-j", "-P", testPass, zipPath, srcFile)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("system zip -P failed: %v (%s)", err, string(out))
	}
	zipBytes, err := os.ReadFile(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	h := testService(t, nil)
	job := responseView(t, uploadFileWithPassword(h, scopeA, "real.zip", zipBytes, testPass), http.StatusAccepted)
	ready := waitStatus(t, h, job, scopeA, preview.Ready)
	childRec := callJSON(h, http.MethodPost, "/api/v1/previews/"+ready.ID+"/entries/preview", scopeA, `{"path":"hello.txt"}`)
	if childRec.Code != http.StatusAccepted {
		t.Fatalf("child extract failed: %d %s", childRec.Code, childRec.Body.String())
	}
	var child previewResponse
	_ = json.Unmarshal(childRec.Body.Bytes(), &child)
	childReady := waitStatus(t, h, child, scopeA, preview.Ready)
	art := call(h, http.MethodGet, childReady.ArtifactURL, scopeA, nil)
	if art.Code != http.StatusOK || art.Body.String() != "real system zip crypto interop" {
		t.Fatalf("unexpected real zip extracted content: %d %q", art.Code, art.Body.String())
	}
}
