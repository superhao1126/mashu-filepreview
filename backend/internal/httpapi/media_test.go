package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"file-preview/backend/internal/preview"
	"file-preview/backend/internal/storage/sqlite"
	"file-preview/frontend"
)

func httpBuildWAV(pcmBytes int) []byte {
	var body bytes.Buffer
	body.WriteString("WAVE")
	body.WriteString("fmt ")
	_ = binary.Write(&body, binary.LittleEndian, uint32(16))
	_ = binary.Write(&body, binary.LittleEndian, uint16(1))
	_ = binary.Write(&body, binary.LittleEndian, uint16(1))
	_ = binary.Write(&body, binary.LittleEndian, uint32(44100))
	_ = binary.Write(&body, binary.LittleEndian, uint32(88200))
	_ = binary.Write(&body, binary.LittleEndian, uint16(2))
	_ = binary.Write(&body, binary.LittleEndian, uint16(16))
	body.WriteString("data")
	_ = binary.Write(&body, binary.LittleEndian, uint32(pcmBytes))
	for i := range pcmBytes {
		body.WriteByte(byte(i % 251))
	}
	var out bytes.Buffer
	out.WriteString("RIFF")
	_ = binary.Write(&out, binary.LittleEndian, uint32(body.Len()))
	out.Write(body.Bytes())
	return out.Bytes()
}

func httpBuildMP3(frames int) []byte {
	var out bytes.Buffer
	out.Write([]byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, 16})
	out.Write(make([]byte, 16))
	frame := make([]byte, 417)
	frame[0] = 0xFF
	frame[1] = 0xFB
	frame[2] = 0x90
	frame[3] = 0x00
	for i := 4; i < len(frame); i++ {
		frame[i] = byte(i % 251)
	}
	for range frames {
		out.Write(frame)
	}
	return out.Bytes()
}

func httpBox(typ string, payload []byte) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.BigEndian, uint32(8+len(payload)))
	buf.WriteString(typ)
	buf.Write(payload)
	return buf.Bytes()
}

func httpBuildISOBMFF(brand string, handlers []string) []byte {
	var ftypPayload bytes.Buffer
	ftypPayload.WriteString(brand)
	_ = binary.Write(&ftypPayload, binary.BigEndian, uint32(0))
	ftypPayload.WriteString("isom")
	var moovPayload bytes.Buffer
	for _, h := range handlers {
		var hdlrPayload bytes.Buffer
		hdlrPayload.Write(make([]byte, 8))
		hdlrPayload.WriteString(h)
		hdlrPayload.Write(make([]byte, 12))
		moovPayload.Write(httpBox("trak", httpBox("mdia", httpBox("hdlr", hdlrPayload.Bytes()))))
	}
	mdatPayload := bytes.Repeat([]byte("MEDIA_FRAME_BYTES_0123456789"), 16)
	var out bytes.Buffer
	out.Write(httpBox("ftyp", ftypPayload.Bytes()))
	out.Write(httpBox("moov", moovPayload.Bytes()))
	out.Write(httpBox("mdat", mdatPayload))
	return out.Bytes()
}

func httpBuildWebM() []byte {
	hdrPayload := []byte{0x42, 0x86, 0x81, 0x01, 0x42, 0x82, 0x84, 'w', 'e', 'b', 'm'}
	segPayload := bytes.Repeat([]byte{0x15, 0x49, 0xA9, 0x66, 0x84, 0x11, 0x22, 0x33, 0x44}, 12)
	var out bytes.Buffer
	out.Write([]byte{0x1A, 0x45, 0xDF, 0xA3, byte(0x80 | len(hdrPayload))})
	out.Write(hdrPayload)
	out.Write([]byte{0x18, 0x53, 0x80, 0x67, byte(0x80 | len(segPayload))})
	out.Write(segPayload)
	return out.Bytes()
}

func issueEmbedGrant(t *testing.T, handler http.Handler, statusURL, scopeToken string) string {
	t.Helper()
	resp := call(handler, "POST", statusURL+"/embed", scopeToken, nil)
	var body struct{ URL string }
	if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &body) != nil {
		t.Fatalf("embed failed: %d %s", resp.Code, resp.Body)
	}
	_, grant, ok := strings.Cut(body.URL, "?grant=")
	if !ok || !strings.HasPrefix(grant, "pv1.") {
		t.Fatalf("unexpected embed URL: %q", body.URL)
	}
	return grant
}

func TestMediaUploadRangeAndAuth(t *testing.T) {
	handler := testService(t, nil)

	cases := []struct {
		name string
		kind string
		mime string
		data []byte
	}{
		{"demo.mp3", "audio", "audio/mpeg", httpBuildMP3(3)},
		{"voice.wav", "audio", "audio/wav", httpBuildWAV(512)},
		{"podcast.m4a", "audio", "audio/mp4", httpBuildISOBMFF("M4A ", []string{"soun"})},
		{"video.mp4", "video", "video/mp4", httpBuildISOBMFF("isom", []string{"vide", "soun"})},
		{"clip.webm", "video", "video/webm", httpBuildWebM()},
	}

	var firstID, firstGrant string
	for i, tc := range cases {
		view := responseView(t, uploadFile(handler, scopeA, tc.name, tc.data), http.StatusAccepted)
		view = waitStatus(t, handler, view, scopeA, preview.Ready)
		if view.Kind != tc.kind || view.ArtifactURL == "" {
			t.Fatalf("%s unexpected view: %+v", tc.name, view)
		}
		grant := issueEmbedGrant(t, handler, view.StatusURL, scopeA)
		if i == 0 {
			firstID, firstGrant = view.ID, grant
		}

		// Viewer page CSP must allow same-origin media playback.
		page := call(handler, "GET", view.PreviewURL+"?grant="+grant, "", nil)
		if page.Code != http.StatusOK || !strings.Contains(page.Header().Get("Content-Security-Policy"), "media-src 'self' blob:") {
			t.Fatalf("%s viewer page missing media-src CSP: %d %q", tc.name, page.Code, page.Header().Get("Content-Security-Policy"))
		}

		// HEAD with query grant reports Content-Length and Accept-Ranges.
		headResp := call(handler, "HEAD", view.ArtifactURL+"?grant="+grant, "", nil)
		if headResp.Code != http.StatusOK ||
			headResp.Header().Get("Content-Type") != tc.mime ||
			headResp.Header().Get("Accept-Ranges") != "bytes" ||
			headResp.Header().Get("Content-Length") != strconv.Itoa(len(tc.data)) {
			t.Fatalf("%s HEAD failed: %d headers=%v", tc.name, headResp.Code, headResp.Header())
		}

		// Byte-range requests via ?grant= (native <audio>/<video> path without Authorization header).
		req := httptest.NewRequest("GET", view.ArtifactURL+"?grant="+grant, nil)
		req.Header.Set("Range", "bytes=0-31")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		wantRange := fmt.Sprintf("bytes 0-31/%d", len(tc.data))
		if rec.Code != http.StatusPartialContent ||
			rec.Header().Get("Content-Range") != wantRange ||
			rec.Header().Get("Content-Type") != tc.mime ||
			!bytes.Equal(rec.Body.Bytes(), tc.data[:32]) {
			t.Fatalf("%s first range failed: code=%d cr=%q len=%d", tc.name, rec.Code, rec.Header().Get("Content-Range"), rec.Body.Len())
		}

		// Middle range request.
		reqMid := httptest.NewRequest("GET", view.ArtifactURL+"?grant="+grant, nil)
		reqMid.Header.Set("Range", "bytes=32-95")
		recMid := httptest.NewRecorder()
		handler.ServeHTTP(recMid, reqMid)
		if recMid.Code != http.StatusPartialContent || !bytes.Equal(recMid.Body.Bytes(), tc.data[32:96]) {
			t.Fatalf("%s middle range failed: code=%d len=%d", tc.name, recMid.Code, recMid.Body.Len())
		}

		// Suffix range request.
		reqTail := httptest.NewRequest("GET", view.ArtifactURL+"?grant="+grant, nil)
		reqTail.Header.Set("Range", "bytes=-16")
		recTail := httptest.NewRecorder()
		handler.ServeHTTP(recTail, reqTail)
		if recTail.Code != http.StatusPartialContent || !bytes.Equal(recTail.Body.Bytes(), tc.data[len(tc.data)-16:]) {
			t.Fatalf("%s suffix range failed: code=%d len=%d", tc.name, recTail.Code, recTail.Body.Len())
		}

		// Out-of-bounds range returns 416.
		reqOOB := httptest.NewRequest("GET", view.ArtifactURL+"?grant="+grant, nil)
		reqOOB.Header.Set("Range", "bytes=999999-")
		recOOB := httptest.NewRecorder()
		handler.ServeHTTP(recOOB, reqOOB)
		if recOOB.Code != http.StatusRequestedRangeNotSatisfiable {
			t.Fatalf("%s OOB range expected 416, got %d", tc.name, recOOB.Code)
		}

		// Cross-job grant must be rejected.
		if i > 0 {
			if w := call(handler, "GET", view.ArtifactURL+"?grant="+firstGrant, "", nil); w.Code != http.StatusNotFound {
				t.Fatalf("%s accepted another job's grant: %d", tc.name, w.Code)
			}
		}
	}

	// API key must never be accepted via ?grant=.
	if w := call(handler, "GET", "/api/v1/previews/"+firstID+"/artifact?grant="+scopeA, "", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("API key accepted in query grant: %d", w.Code)
	}
	// Expired grant must be rejected.
	expired := "pv1.1." + grantSignature(sha256.Sum256([]byte(scopeA)), preview.Job{ID: firstID, Scope: appKeyA}, "1", "")
	if w := call(handler, "GET", "/api/v1/previews/"+firstID+"/artifact?grant="+expired, "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("expired query grant accepted: %d", w.Code)
	}

	// Non-media artifacts must continue to reject ?grant= without Authorization Bearer.
	txt := responseView(t, uploadFile(handler, scopeA, "note.txt", []byte("hello world")), http.StatusAccepted)
	txt = waitStatus(t, handler, txt, scopeA, preview.Ready)
	txtGrant := issueEmbedGrant(t, handler, txt.StatusURL, scopeA)
	if w := call(handler, "GET", txt.ArtifactURL+"?grant="+txtGrant, "", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("non-media artifact accepted query grant: %d", w.Code)
	}
	if w := call(handler, "GET", txt.ArtifactURL, txtGrant, nil); w.Code != http.StatusOK {
		t.Fatalf("non-media artifact rejected Bearer grant: %d", w.Code)
	}

	// Invalid / spoofed media files must fail with invalid_input and publish no artifact.
	for _, bad := range []struct {
		name string
		data []byte
	}{
		{"spoof.mp4", []byte("<html>not a video</html>")},
		{"video_as_audio.m4a", httpBuildISOBMFF("isom", []string{"vide", "soun"})},
		{"bad.wav", []byte("RIFF\x10\x00\x00\x00WAVEfmt \x02\x00\x00\x00\x00\x00")},
	} {
		v := responseView(t, uploadFile(handler, scopeA, bad.name, bad.data), http.StatusAccepted)
		v = waitStatus(t, handler, v, scopeA, preview.Failed)
		if v.ErrorCode != "invalid_input" || v.ArtifactURL != "" {
			t.Fatalf("%s expected invalid_input failure, got %+v", bad.name, v)
		}
	}
}

func TestMediaArchiveChildPreview(t *testing.T) {
	handler := testService(t, nil)
	mp3Bytes := httpBuildMP3(2)

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	w, err := zw.Create("audio/铃声.mp3")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(mp3Bytes); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	parent := responseView(t, uploadFile(handler, scopeA, "media-pack.zip", zipBuf.Bytes()), http.StatusAccepted)
	parent = waitStatus(t, handler, parent, scopeA, preview.Ready)
	parentGrant := issueEmbedGrant(t, handler, parent.StatusURL, scopeA)

	childResp := call(handler, "POST", parent.StatusURL+"/entries/preview", parentGrant, strings.NewReader(`{"path":"audio/铃声.mp3"}`))
	child := responseView(t, childResp, http.StatusAccepted)
	_, childGrant, ok := strings.Cut(child.PreviewURL, "?grant=")
	if !ok {
		t.Fatalf("child preview URL missing grant: %q", child.PreviewURL)
	}
	child = waitStatus(t, handler, child, childGrant, preview.Ready)
	if child.Kind != "audio" || child.ArtifactURL == "" {
		t.Fatalf("unexpected media child view: %+v", child)
	}

	// Child media artifact streams via Range using child's grant and remains isolated from scopeB.
	req := httptest.NewRequest("GET", child.ArtifactURL+"?grant="+childGrant, nil)
	req.Header.Set("Range", "bytes=0-63")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || !bytes.Equal(rec.Body.Bytes(), mp3Bytes[:64]) {
		t.Fatalf("child media range failed: code=%d len=%d", rec.Code, rec.Body.Len())
	}
	if w := call(handler, "GET", child.ArtifactURL, scopeB, nil); w.Code != http.StatusNotFound {
		t.Fatalf("cross-scope access to child media returned %d", w.Code)
	}
}

func TestMediaFrontendAssetsNoInnerHTML(t *testing.T) {
	handler := testService(t, nil)
	asset := call(handler, "GET", "/assets/media.mjs", "", nil)
	if asset.Code != http.StatusOK {
		t.Fatalf("/assets/media.mjs returned %d", asset.Code)
	}
	src := asset.Body.String()
	for _, forbidden := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write"} {
		if strings.Contains(src, forbidden) {
			t.Fatalf("/assets/media.mjs contains forbidden DOM sink %q", forbidden)
		}
	}

	req := httptest.NewRequest("GET", "http://127.0.0.1:7788/", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	home := httptest.NewRecorder()
	handler.ServeHTTP(home, req)
	if home.Code != http.StatusOK {
		t.Fatalf("GET / returned %d", home.Code)
	}
	html := home.Body.String()
	for _, ext := range []string{".mp3", ".wav", ".m4a", ".mp4", ".webm"} {
		if !strings.Contains(html, ext) {
			t.Fatalf("homepage accept missing %s", ext)
		}
	}
}

func TestBatch4SamplesEndToEnd(t *testing.T) {
	dir := os.Getenv("PREVIEW_TEST_BATCH4_SAMPLES")
	if dir == "" {
		t.Skip("set PREVIEW_TEST_BATCH4_SAMPLES to run real sample end-to-end verification")
	}
	st, err := sqlite.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	service := preview.NewService(st, testConverter(nil), preview.Options{
		QueueSize: 16, MaxUpload: 20 << 20, MaxArtifact: 20 << 20, Timeout: 10 * time.Second,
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
	handler, err := New(service, Options{
		Credentials:     []AppCredential{NewAppCredential(appKeyA, scopeA), NewAppCredential(appKeyB, scopeB)},
		FrameAncestors:  "'self'",
		GrantTTL:        time.Minute,
		ParallelUploads: 8,
		BodyLimit:       (20 << 20) + (64 << 10),
		LocalConsole:    true,
		LocalConsoleKey: sha256.Sum256([]byte("loopback-console-test")),
	}, frontend.Files(), fstest.MapFS{})
	if err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read sample dir %s: %v", dir, err)
	}
	if len(entries) == 0 {
		t.Fatalf("sample dir %s is empty", dir)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		isAbnormal := strings.HasPrefix(name, "异常-")
		t.Run(name, func(t *testing.T) {
			resp := uploadFile(handler, scopeA, name, data)
			if isAbnormal {
				if resp.Code == http.StatusUnsupportedMediaType || resp.Code == http.StatusBadRequest {
					return
				}
				view := responseView(t, resp, http.StatusAccepted)
				view = waitStatus(t, handler, view, scopeA, preview.Failed)
				if view.ErrorCode != "invalid_input" {
					t.Fatalf("abnormal sample %s failed with %q, want invalid_input", name, view.ErrorCode)
				}
				return
			}
			view := responseView(t, resp, http.StatusAccepted)
			view = waitStatus(t, handler, view, scopeA, preview.Ready)
			if view.Kind == "audio" || view.Kind == "video" {
				grant := issueEmbedGrant(t, handler, view.StatusURL, scopeA)
				// Verify HEAD
				head := call(handler, "HEAD", view.ArtifactURL+"?grant="+grant, "", nil)
				if head.Code != http.StatusOK || head.Header().Get("Accept-Ranges") != "bytes" ||
					head.Header().Get("Content-Length") != strconv.Itoa(len(data)) {
					t.Fatalf("%s HEAD failed: code=%d headers=%v", name, head.Code, head.Header())
				}
				// Verify first chunk Range
				req := httptest.NewRequest("GET", view.ArtifactURL+"?grant="+grant, nil)
				req.Header.Set("Range", "bytes=0-127")
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				wantLen := min(128, len(data))
				if rec.Code != http.StatusPartialContent || !bytes.Equal(rec.Body.Bytes(), data[:wantLen]) {
					t.Fatalf("%s Range 0-127 failed: code=%d got=%d", name, rec.Code, rec.Body.Len())
				}
				// Verify tail chunk Range
				if len(data) > 256 {
					tailReq := httptest.NewRequest("GET", view.ArtifactURL+"?grant="+grant, nil)
					tailReq.Header.Set("Range", "bytes=-64")
					tailRec := httptest.NewRecorder()
					handler.ServeHTTP(tailRec, tailReq)
					if tailRec.Code != http.StatusPartialContent || !bytes.Equal(tailRec.Body.Bytes(), data[len(data)-64:]) {
						t.Fatalf("%s tail Range failed: code=%d got=%d", name, tailRec.Code, tailRec.Body.Len())
					}
				}
			}
		})
	}
}
