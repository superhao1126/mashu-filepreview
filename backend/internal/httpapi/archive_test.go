package httpapi

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"file-preview/backend/internal/converter/libreoffice"
	"file-preview/backend/internal/preview"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func httpZIP(t *testing.T, entries []struct {
	name    string
	rawName []byte
	body    []byte
	flags   uint16
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{
			Name:     e.name,
			Method:   zip.Deflate,
			Modified: time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC),
		}
		if len(e.rawName) > 0 {
			hdr.Name = string(e.rawName)
			hdr.NonUTF8 = true
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	for _, e := range entries {
		if e.flags != 0 {
			nameBytes := []byte(e.name)
			for i := 0; i+30 <= len(raw); i++ {
				if binary.LittleEndian.Uint32(raw[i:i+4]) == 0x04034b50 {
					n := int(binary.LittleEndian.Uint16(raw[i+26 : i+28]))
					if i+30+n <= len(raw) && bytes.Equal(raw[i+30:i+30+n], nameBytes) {
						f := binary.LittleEndian.Uint16(raw[i+6 : i+8])
						binary.LittleEndian.PutUint16(raw[i+6:i+8], f|e.flags)
					}
				}
				if i+46 <= len(raw) && binary.LittleEndian.Uint32(raw[i:i+4]) == 0x02014b50 {
					n := int(binary.LittleEndian.Uint16(raw[i+28 : i+30]))
					if i+46+n <= len(raw) && bytes.Equal(raw[i+46:i+46+n], nameBytes) {
						f := binary.LittleEndian.Uint16(raw[i+8 : i+10])
						binary.LittleEndian.PutUint16(raw[i+8:i+10], f|e.flags)
					}
				}
			}
		}
	}
	return raw
}

func httpTAR(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range entries {
		hdr := &tar.Header{
			Name:     name,
			Size:     int64(len(body)),
			Mode:     0644,
			Typeflag: tar.TypeReg,
			ModTime:  time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func httpGzip(t *testing.T, name string, payload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	gw.Name = name
	if _, err := gw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func httpPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 8, 6))
	for y := range 6 {
		for x := range 8 {
			img.SetNRGBA(x, y, color.NRGBA{R: 0x33, G: 0x84, B: 0x63, A: 0xff})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func httpMinimal7Z(t *testing.T, name string, body []byte, encrypted bool) []byte {
	t.Helper()
	putV := func(b *bytes.Buffer, v uint64) {
		if v < 0x80 {
			b.WriteByte(byte(v))
		} else {
			b.WriteByte(byte(0x80 | (v >> 8)))
			b.WriteByte(byte(v & 0xff))
		}
	}
	var hdr bytes.Buffer
	hdr.WriteByte(0x01) // kHeader
	hdr.WriteByte(0x04) // kMainStreamsInfo
	hdr.WriteByte(0x06) // kPackInfo
	putV(&hdr, 0)
	putV(&hdr, 1)
	hdr.WriteByte(0x09)
	putV(&hdr, uint64(len(body)))
	hdr.WriteByte(0x00)
	hdr.WriteByte(0x07) // kUnpackInfo
	hdr.WriteByte(0x0b)
	putV(&hdr, 1)
	hdr.WriteByte(0x00)
	putV(&hdr, 1)
	if encrypted {
		hdr.WriteByte(0x24)
		hdr.Write([]byte{0x06, 0xf1, 0x07, 0x01})
		putV(&hdr, 2)
		hdr.Write([]byte{0x13, 0x00})
	} else {
		hdr.WriteByte(0x01)
		hdr.WriteByte(0x00)
	}
	hdr.WriteByte(0x0c)
	putV(&hdr, uint64(len(body)))
	hdr.WriteByte(0x00)
	hdr.WriteByte(0x08) // kSubStreamsInfo
	hdr.WriteByte(0x00)
	hdr.WriteByte(0x00) // end MainStreamsInfo

	hdr.WriteByte(0x05) // kFilesInfo
	putV(&hdr, 1)
	var names bytes.Buffer
	names.WriteByte(0x00)
	for _, r := range utf16.Encode([]rune(name)) {
		_ = binary.Write(&names, binary.LittleEndian, r)
	}
	_ = binary.Write(&names, binary.LittleEndian, uint16(0))
	hdr.WriteByte(0x11)
	putV(&hdr, uint64(names.Len()))
	hdr.Write(names.Bytes())
	hdr.WriteByte(0x00)
	hdr.WriteByte(0x00)

	hdrBytes := hdr.Bytes()
	var sh [20]byte
	binary.LittleEndian.PutUint64(sh[0:8], uint64(len(body)))
	binary.LittleEndian.PutUint64(sh[8:16], uint64(len(hdrBytes)))
	binary.LittleEndian.PutUint32(sh[16:20], crc32.ChecksumIEEE(hdrBytes))
	var out bytes.Buffer
	out.Write([]byte{0x37, 0x7a, 0xbc, 0xaf, 0x27, 0x1c, 0x00, 0x04})
	_ = binary.Write(&out, binary.LittleEndian, crc32.ChecksumIEEE(sh[:]))
	out.Write(sh[:])
	out.Write(body)
	out.Write(hdrBytes)
	return out.Bytes()
}

func httpMinimalRAR4(t *testing.T, name string, body []byte, encrypted bool) []byte {
	t.Helper()
	var out bytes.Buffer
	out.Write([]byte{'R', 'a', 'r', '!', 0x1a, 0x07, 0x00})
	arc := make([]byte, 13)
	arc[2] = 0x73
	binary.LittleEndian.PutUint16(arc[5:7], 13)
	binary.LittleEndian.PutUint16(arc[0:2], uint16(crc32.ChecksumIEEE(arc[2:])))
	out.Write(arc)

	rawName := []byte(name)
	headSize := 32 + len(rawName)
	fh := make([]byte, headSize)
	fh[2] = 0x74
	flags := uint16(0x8000)
	if encrypted {
		flags |= 0x0004
	}
	binary.LittleEndian.PutUint16(fh[3:5], flags)
	binary.LittleEndian.PutUint16(fh[5:7], uint16(headSize))
	binary.LittleEndian.PutUint32(fh[7:11], uint32(len(body)))
	binary.LittleEndian.PutUint32(fh[11:15], uint32(len(body)))
	fh[15] = 3
	binary.LittleEndian.PutUint32(fh[16:20], crc32.ChecksumIEEE(body))
	fh[24] = 29
	fh[25] = 0x30
	binary.LittleEndian.PutUint16(fh[26:28], uint16(len(rawName)))
	binary.LittleEndian.PutUint32(fh[28:32], 0x81a4)
	copy(fh[32:], rawName)
	binary.LittleEndian.PutUint16(fh[0:2], uint16(crc32.ChecksumIEEE(fh[2:])))
	out.Write(fh)
	out.Write(body)

	end := make([]byte, 7)
	end[2] = 0x7b
	binary.LittleEndian.PutUint16(end[3:5], 0x4000)
	binary.LittleEndian.PutUint16(end[5:7], 7)
	binary.LittleEndian.PutUint16(end[0:2], uint16(crc32.ChecksumIEEE(end[2:])))
	out.Write(end)
	return out.Bytes()
}

func requestArchiveEntry(handler http.Handler, archiveID, token, entryPath string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"path": entryPath})
	r := httptest.NewRequest(http.MethodPost, "/api/v1/previews/"+archiveID+"/entries/preview", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	applyTestAuth(r, token)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func extractGrant(t *testing.T, previewURL string) string {
	t.Helper()
	parts := strings.SplitN(previewURL, "?grant=", 2)
	if len(parts) != 2 || parts[1] == "" {
		t.Fatalf("missing grant in preview_url %q", previewURL)
	}
	return parts[1]
}

func TestArchiveUploadTreeChildPreviewAndScopeIsolation(t *testing.T) {
	handler := sourceService(t, nil)

	gbkName, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("中文目录/备注.txt"))
	if err != nil {
		t.Fatal(err)
	}
	gbkBody, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("来自 GBK 压缩包条目的中文文本\n"))
	if err != nil {
		t.Fatal(err)
	}
	nestedTGZ := httpGzip(t, "nested.tar", httpTAR(t, map[string][]byte{
		"内层/说明.md": []byte("# 嵌套压缩包内容\n"),
	}))

	zipBytes := httpZIP(t, []struct {
		name    string
		rawName []byte
		body    []byte
		flags   uint16
	}{
		{rawName: gbkName, body: gbkBody},
		{name: "表格/季度数据.csv", body: []byte("部门,金额\n研发,1200\n")},
		{name: "图片/徽标.png", body: httpPNG(t)},
		{name: "嵌套/子包.tar.gz", body: nestedTGZ},
		{name: "其他/二进制.bin", body: []byte{0x01, 0x02, 0x03}},
	})

	archiveJob := responseView(t, uploadFile(handler, scopeA, "项目资料.zip", zipBytes), http.StatusAccepted)
	archiveReady := waitStatus(t, handler, archiveJob, scopeA, preview.Ready)
	if archiveReady.Kind != "archive" || archiveReady.Format != "zip" {
		t.Fatalf("unexpected archive job: %+v", archiveReady)
	}

	// Mint embed grant for the parent archive.
	embedRes := call(handler, http.MethodPost, archiveReady.StatusURL+"/embed", scopeA, nil)
	var embed struct {
		URL       string    `json:"url"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if embedRes.Code != http.StatusOK || json.Unmarshal(embedRes.Body.Bytes(), &embed) != nil {
		t.Fatalf("embed failed: %d %s", embedRes.Code, embedRes.Body.String())
	}
	parentGrant := extractGrant(t, embed.URL)

	// Viewer HTML must allow same-origin child iframe embedding.
	pageRes := call(handler, http.MethodGet, embed.URL, "", nil)
	if pageRes.Code != http.StatusOK || !strings.Contains(pageRes.Header().Get("Content-Security-Policy"), "frame-src 'self'") {
		t.Fatalf("viewer page CSP missing frame-src 'self': %d %v", pageRes.Code, pageRes.Header())
	}

	// Fetch archive tree JSON using the parent grant.
	treeRes := call(handler, http.MethodGet, archiveReady.ArtifactURL, parentGrant, nil)
	if treeRes.Code != http.StatusOK || !strings.HasPrefix(treeRes.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("tree artifact failed: %d %v", treeRes.Code, treeRes.Header())
	}
	var tree preview.ArchiveTree
	if err := json.Unmarshal(treeRes.Body.Bytes(), &tree); err != nil {
		t.Fatal(err)
	}
	if tree.TotalFiles != 5 || tree.Depth != 0 {
		t.Fatalf("unexpected tree summary: %+v", tree)
	}

	// 1. Open GBK Chinese text child using parent grant.
	childRes := requestArchiveEntry(handler, archiveReady.ID, parentGrant, "中文目录/备注.txt")
	childView := responseView(t, childRes, http.StatusAccepted)
	childGrant := extractGrant(t, childView.PreviewURL)
	if childView.ExpiresAt == nil || childView.ExpiresAt.After(embed.ExpiresAt) {
		t.Fatalf("child grant outlived parent grant: child=%v parent=%v", childView.ExpiresAt, embed.ExpiresAt)
	}
	childReady := waitStatus(t, handler, childView, childGrant, preview.Ready)
	if childReady.Kind != "text" {
		t.Fatalf("unexpected child kind: %+v", childReady)
	}
	childArt := call(handler, http.MethodGet, childReady.ArtifactURL, childGrant, nil)
	if childArt.Code != http.StatusOK || childArt.Body.String() != "来自 GBK 压缩包条目的中文文本\n" {
		t.Fatalf("child text mismatch: %d %q", childArt.Code, childArt.Body.String())
	}

	// Clicking the same entry again reuses the cached child job (200 OK).
	reusedRes := requestArchiveEntry(handler, archiveReady.ID, parentGrant, "中文目录/备注.txt")
	reusedView := responseView(t, reusedRes, http.StatusOK)
	if reusedView.ID != childView.ID {
		t.Fatalf("expected child cache reuse, got %s vs %s", reusedView.ID, childView.ID)
	}

	// 2. Scope isolation checks:
	// - scopeB cannot extract from scopeA archive
	// - anonymous cannot extract
	// - scopeB cannot read scopeA's child job/artifact
	// - parent archive grant cannot read child job directly (child needs its own grant)
	if w := requestArchiveEntry(handler, archiveReady.ID, scopeB, "中文目录/备注.txt"); w.Code != http.StatusNotFound {
		t.Fatalf("scopeB extracted from scopeA archive: %d", w.Code)
	}
	if w := requestArchiveEntry(handler, archiveReady.ID, "", "中文目录/备注.txt"); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous extracted from archive: %d", w.Code)
	}
	if w := call(handler, http.MethodGet, childReady.ArtifactURL, scopeB, nil); w.Code != http.StatusNotFound {
		t.Fatalf("scopeB read scopeA child artifact: %d", w.Code)
	}
	if w := call(handler, http.MethodGet, childReady.StatusURL, parentGrant, nil); w.Code != http.StatusNotFound {
		t.Fatalf("parent grant accessed child status directly: %d", w.Code)
	}

	// 3. Open CSV spreadsheet and PNG image child files.
	csvView := responseView(t, requestArchiveEntry(handler, archiveReady.ID, parentGrant, "表格/季度数据.csv"), http.StatusAccepted)
	csvGrant := extractGrant(t, csvView.PreviewURL)
	csvReady := waitStatus(t, handler, csvView, csvGrant, preview.Ready)
	if csvReady.Kind != "spreadsheet" {
		t.Fatalf("expected spreadsheet kind for csv child, got %+v", csvReady)
	}

	pngView := responseView(t, requestArchiveEntry(handler, archiveReady.ID, parentGrant, "图片/徽标.png"), http.StatusAccepted)
	pngGrant := extractGrant(t, pngView.PreviewURL)
	pngReady := waitStatus(t, handler, pngView, pngGrant, preview.Ready)
	if pngReady.Kind != "image" {
		t.Fatalf("expected image kind for png child, got %+v", pngReady)
	}

	// 4. Open nested .tar.gz -> then open inner markdown file!
	nestedView := responseView(t, requestArchiveEntry(handler, archiveReady.ID, parentGrant, "嵌套/子包.tar.gz"), http.StatusAccepted)
	nestedGrant := extractGrant(t, nestedView.PreviewURL)
	nestedReady := waitStatus(t, handler, nestedView, nestedGrant, preview.Ready)
	if nestedReady.Kind != "archive" || nestedReady.Format != "tgz" {
		t.Fatalf("unexpected nested archive job: %+v", nestedReady)
	}
	innerMDView := responseView(t, requestArchiveEntry(handler, nestedReady.ID, nestedGrant, "内层/说明.md"), http.StatusAccepted)
	innerMDGrant := extractGrant(t, innerMDView.PreviewURL)
	innerMDReady := waitStatus(t, handler, innerMDView, innerMDGrant, preview.Ready)
	innerMDArt := call(handler, http.MethodGet, innerMDReady.ArtifactURL, innerMDGrant, nil)
	if innerMDArt.Code != http.StatusOK || innerMDArt.Body.String() != "# 嵌套压缩包内容\n" {
		t.Fatalf("nested child content mismatch: %d %q", innerMDArt.Code, innerMDArt.Body.String())
	}

	// 5. Unsupported entry, missing entry, and path traversal rejected cleanly.
	if w := requestArchiveEntry(handler, archiveReady.ID, parentGrant, "其他/二进制.bin"); w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("unsupported entry got %d %s", w.Code, w.Body.String())
	}
	if w := requestArchiveEntry(handler, archiveReady.ID, parentGrant, "不存在.txt"); w.Code != http.StatusNotFound {
		t.Fatalf("missing entry got %d %s", w.Code, w.Body.String())
	}
	if w := requestArchiveEntry(handler, archiveReady.ID, parentGrant, "../etc/passwd"); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), "archive_unsafe_path") {
		t.Fatalf("traversal entry request got %d %s", w.Code, w.Body.String())
	}
}

func TestArchiveNestingDepthLimitHTTP(t *testing.T) {
	handler := sourceService(t, nil)

	// Build 4-level nested zip: l0 -> l1 -> l2 -> l3 -> l4.zip
	makeSingleZip := func(name string, body []byte) []byte {
		return httpZIP(t, []struct {
			name    string
			rawName []byte
			body    []byte
			flags   uint16
		}{{name: name, body: body}})
	}
	l4 := makeSingleZip("leaf.txt", []byte("deep"))
	l3 := makeSingleZip("l4.zip", l4)
	l2 := makeSingleZip("l3.zip", l3)
	l1 := makeSingleZip("l2.zip", l2)
	l0 := makeSingleZip("l1.zip", l1)

	cur := responseView(t, uploadFile(handler, scopeA, "l0.zip", l0), http.StatusAccepted)
	cur = waitStatus(t, handler, cur, scopeA, preview.Ready)
	token := scopeA

	for _, nextName := range []string{"l1.zip", "l2.zip", "l3.zip"} {
		res := requestArchiveEntry(handler, cur.ID, token, nextName)
		cur = responseView(t, res, http.StatusAccepted)
		token = extractGrant(t, cur.PreviewURL)
		cur = waitStatus(t, handler, cur, token, preview.Ready)
	}

	// Now cur is at depth 3 (maxArchiveNestingDepth); opening l4.zip must be rejected with archive_too_deep.
	if w := requestArchiveEntry(handler, cur.ID, token, "l4.zip"); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), "archive_too_deep") {
		t.Fatalf("depth 4 nested archive was not blocked: %d %s", w.Code, w.Body.String())
	}
	// Even switching to API key cannot bypass persisted depth in job profile.
	if w := requestArchiveEntry(handler, cur.ID, scopeA, "l4.zip"); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), "archive_too_deep") {
		t.Fatalf("API key bypassed depth limit: %d %s", w.Code, w.Body.String())
	}
}

func TestArchiveAllFormatsSecurityRejectionsAndAssetsHTTP(t *testing.T) {
	handler := sourceService(t, nil)

	// Valid samples across .jar, .tar, .gz, .gzip, .tgz, .tar.gz, .7z, .rar
	jarBytes := httpZIP(t, []struct {
		name    string
		rawName []byte
		body    []byte
		flags   uint16
	}{{name: "config/app.properties", body: []byte("server.port=7788\n")}})
	tarBytes := httpTAR(t, map[string][]byte{"readme.txt": []byte("tar text\n")})
	tgzBytes := httpGzip(t, "archive.tar", tarBytes)
	gzBytes := httpGzip(t, "notes.txt", []byte("gzip single file\n"))
	sevenZBytes := httpMinimal7Z(t, "文档/说明.txt", []byte("7z hello\n"), false)
	rarBytes := httpMinimalRAR4(t, "说明.txt", []byte("rar hello\n"), false)

	for _, tc := range []struct {
		filename  string
		data      []byte
		entryPath string
		wantBody  string
	}{
		{"demo.jar", jarBytes, "config/app.properties", "server.port=7788\n"},
		{"demo.tar", tarBytes, "readme.txt", "tar text\n"},
		{"demo.tgz", tgzBytes, "readme.txt", "tar text\n"},
		{"demo.tar.gz", tgzBytes, "readme.txt", "tar text\n"},
		{"notes.txt.gz", gzBytes, "notes.txt", "gzip single file\n"},
		{"notes.txt.gzip", gzBytes, "notes.txt", "gzip single file\n"},
		{"demo.7z", sevenZBytes, "文档/说明.txt", "7z hello\n"},
		{"demo.rar", rarBytes, "说明.txt", "rar hello\n"},
	} {
		t.Run("valid-"+tc.filename, func(t *testing.T) {
			up := uploadFile(handler, scopeA, tc.filename, tc.data)
			if up.Code != http.StatusAccepted && up.Code != http.StatusOK {
				t.Fatalf("upload %s failed: %d %s", tc.filename, up.Code, up.Body.String())
			}
			var view previewResponse
			if err := json.Unmarshal(up.Body.Bytes(), &view); err != nil {
				t.Fatal(err)
			}
			ready := waitStatus(t, handler, view, scopeA, preview.Ready)
			childRes := requestArchiveEntry(handler, ready.ID, scopeA, tc.entryPath)
			if childRes.Code != http.StatusAccepted && childRes.Code != http.StatusOK {
				t.Fatalf("extract %s -> %s failed: %d %s", tc.filename, tc.entryPath, childRes.Code, childRes.Body.String())
			}
			var childView previewResponse
			if err := json.Unmarshal(childRes.Body.Bytes(), &childView); err != nil {
				t.Fatal(err)
			}
			childReady := waitStatus(t, handler, childView, scopeA, preview.Ready)
			art := call(handler, http.MethodGet, childReady.ArtifactURL, scopeA, nil)
			if art.Code != http.StatusOK || art.Body.String() != tc.wantBody {
				t.Fatalf("child artifact %s mismatch: %d %q", tc.filename, art.Code, art.Body.String())
			}
		})
	}

	// Malicious / encrypted archives fail with explicit error codes.
	for _, tc := range []struct {
		name     string
		filename string
		data     []byte
		wantCode string
	}{
		{"zip-slip", "slip.zip", httpZIP(t, []struct {
			name    string
			rawName []byte
			body    []byte
			flags   uint16
		}{{name: "../evil.txt", body: []byte("bad")}}), "archive_unsafe_path"},
		{"zip-encrypted", "enc.zip", httpZIP(t, []struct {
			name    string
			rawName []byte
			body    []byte
			flags   uint16
		}{{name: "secret.txt", body: []byte("secret"), flags: 0x1}}), "archive_encrypted"},
		{"7z-encrypted", "enc.7z", httpMinimal7Z(t, "secret.txt", []byte("0123456789abcdef"), true), "archive_encrypted"},
		{"rar-encrypted", "enc.rar", httpMinimalRAR4(t, "secret.txt", []byte("secret"), true), "archive_encrypted"},
		{"gzip-bomb", "bomb.txt.gz", httpGzip(t, "bomb.txt", make([]byte, 4<<20)), "archive_too_large"},
	} {
		t.Run("reject-"+tc.name, func(t *testing.T) {
			view := responseView(t, uploadFile(handler, scopeA, tc.filename, tc.data), http.StatusAccepted)
			failed := waitStatus(t, handler, view, scopeA, preview.Failed)
			if failed.ErrorCode != tc.wantCode {
				t.Fatalf("%s error_code = %q, want %q", tc.name, failed.ErrorCode, tc.wantCode)
			}
		})
	}

	// Frontend assets and homepage expose archive support safely (no innerHTML).
	archiveAsset := call(handler, http.MethodGet, "/assets/archive.mjs", "", nil)
	if archiveAsset.Code != http.StatusOK || strings.Contains(archiveAsset.Body.String(), "innerHTML") {
		t.Fatalf("archive.mjs missing or unsafe: HTTP %d", archiveAsset.Code)
	}
	homeReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7788/", nil)
	homeReq.RemoteAddr = "127.0.0.1:5555"
	homeRes := httptest.NewRecorder()
	handler.ServeHTTP(homeRes, homeReq)
	for _, ext := range []string{".zip", ".jar", ".tar", ".gz", ".gzip", ".tgz", ".7z", ".rar"} {
		if !strings.Contains(homeRes.Body.String(), ext) {
			t.Fatalf("index.html missing %s", ext)
		}
	}
}

// Opt in to verify generated real-world samples (including LibreOffice child DOCX conversion).
func TestArchiveSamplesEndToEnd(t *testing.T) {
	sampleDir := os.Getenv("PREVIEW_TEST_ARCHIVE_SAMPLES")
	if sampleDir == "" {
		t.Skip("set PREVIEW_TEST_ARCHIVE_SAMPLES to verify external archive sample directory")
	}
	var conv preview.Converter
	if soffice := os.Getenv("PREVIEW_TEST_SOFFICE"); soffice != "" {
		t.Setenv("PREVIEW_SOFFICE_PATH", soffice)
		var err error
		conv, err = libreoffice.New(t.Context(), false)
		if err != nil {
			t.Fatal(err)
		}
	}
	handler := sourceService(t, conv)

	positives := []struct {
		file    string
		entries []string
	}{
		{"01-综合项目资料-UTF8.zip", []string{"文档/项目说明.md", "文档/接口规范.pdf", "文档/GBK编码笔记.txt", "表格/季度营收.csv", "表格/财务汇总.xlsx", "图片/架构图.svg", "图片/徽标.png", "源码/service.go", "嵌套压缩包/子目录备份.tar.gz"}},
		{"02-中文GBK文件名-Windows兼容.zip", []string{"项目文档/中文报告.txt", "财务数据/明细表.csv", "路.txt"}},
		{"03-Java应用包.jar", []string{"application.properties", "com/example/Demo.java"}},
		{"04-多级源码归档.tar", []string{"文档/发布说明.md", "图片/徽标.png"}},
		{"05-多级源码归档.tar.gz", []string{"源码/service.go", "表格/季度营收.csv"}},
		{"06-快捷包.tgz", []string{"源码/config.json"}},
		{"07-单文件日志.log.gz", []string{"application.log"}},
		{"08-单文件配置.json.gzip", []string{"08-单文件配置.json"}},
		{"09-中文多级文档.7z", []string{"文档/7z说明.md", "数据/季度营收.csv", "图片/徽标.png"}},
		{"10-中文多级归档.rar", []string{"文档/说明.md", "财务/明细表.csv"}},
	}
	if conv != nil {
		positives[0].entries = append(positives[0].entries, "文档/合同样例.docx")
	}

	for _, p := range positives {
		t.Run("positive-"+p.file, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(sampleDir, p.file))
			if err != nil {
				t.Fatal(err)
			}
			up := uploadFile(handler, scopeA, p.file, raw)
			var view previewResponse
			if (up.Code != http.StatusAccepted && up.Code != http.StatusOK) || json.Unmarshal(up.Body.Bytes(), &view) != nil {
				t.Fatalf("upload %s failed: HTTP %d %s", p.file, up.Code, up.Body.String())
			}
			ready := waitStatus(t, handler, view, scopeA, preview.Ready)
			for _, entry := range p.entries {
				res := requestArchiveEntry(handler, ready.ID, scopeA, entry)
				var child previewResponse
				if (res.Code != http.StatusAccepted && res.Code != http.StatusOK) || json.Unmarshal(res.Body.Bytes(), &child) != nil {
					t.Fatalf("extract %s :: %s failed: HTTP %d %s", p.file, entry, res.Code, res.Body.String())
				}
				grant := extractGrant(t, child.PreviewURL)
				// Allow extra time when LibreOffice converts a child Office file.
				deadline := time.Now().Add(30 * time.Second)
				for time.Now().Before(deadline) {
					cur := responseView(t, call(handler, http.MethodGet, child.StatusURL, grant, nil), http.StatusOK)
					if cur.Status == preview.Ready {
						goto childReady
					}
					if cur.Status == preview.Failed {
						t.Fatalf("child %s :: %s failed: %+v", p.file, entry, cur)
					}
					time.Sleep(25 * time.Millisecond)
				}
				t.Fatalf("child %s :: %s timed out", p.file, entry)
			childReady:
			}
		})
	}

	t.Run("positive-11-nesting-limit", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join(sampleDir, "11-四层嵌套深度限制.zip"))
		if err != nil {
			t.Fatal(err)
		}
		cur := waitStatus(t, handler, responseView(t, uploadFile(handler, scopeA, "11-四层嵌套深度限制.zip", raw), http.StatusAccepted), scopeA, preview.Ready)
		auth := scopeA
		for _, lvl := range []string{"第1层.zip", "第2层.zip", "第3层.zip"} {
			next := responseView(t, requestArchiveEntry(handler, cur.ID, auth, lvl), http.StatusAccepted)
			auth = extractGrant(t, next.PreviewURL)
			cur = waitStatus(t, handler, next, auth, preview.Ready)
		}
		if w := requestArchiveEntry(handler, cur.ID, auth, "第4层-超限拦截.zip"); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "archive_too_deep") {
			t.Fatalf("expected archive_too_deep at level 4, got %d %s", w.Code, w.Body.String())
		}
	})

	abnormals := []struct {
		file string
		want string
	}{
		{"abnormal/abnormal-01-zip-slip-dotdot.zip", "archive_unsafe_path"},
		{"abnormal/abnormal-02-zip-slip-abs.tar", "archive_unsafe_path"},
		{"abnormal/abnormal-03-symlink-escape.tar.gz", "archive_unsafe_path"},
		{"abnormal/abnormal-04-encrypted-zip.zip", "archive_encrypted"},
		{"abnormal/abnormal-05-encrypted-7z.7z", "archive_encrypted"},
		{"abnormal/abnormal-06-encrypted-rar.rar", "archive_encrypted"},
		{"abnormal/abnormal-07-gzip-bomb.txt.gz", "archive_too_large"},
		{"abnormal/abnormal-08-corrupted-fake.zip", "invalid_input"},
		{"abnormal/abnormal-09-too-deep-dirs.zip", "archive_too_deep"},
	}
	for _, ab := range abnormals {
		t.Run("reject-"+filepath.Base(ab.file), func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(sampleDir, ab.file))
			if err != nil {
				t.Fatal(err)
			}
			view := responseView(t, uploadFile(handler, scopeA, filepath.Base(ab.file), raw), http.StatusAccepted)
			failed := waitStatus(t, handler, view, scopeA, preview.Failed)
			if failed.ErrorCode != ab.want {
				t.Fatalf("%s error_code = %q, want %q", ab.file, failed.ErrorCode, ab.want)
			}
		})
	}
}
