package httpapi

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"file-preview/backend/internal/preview"
)

func httpBatch3Zip(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func httpSimpleMSG(t *testing.T, subject, bodyText, attName string, attBody []byte) []byte {
	t.Helper()
	const secSize = 512
	enc16 := func(s string) []byte {
		u := utf16.Encode([]rune(s))
		b := make([]byte, len(u)*2)
		for i, c := range u {
			binary.LittleEndian.PutUint16(b[i*2:i*2+2], c)
		}
		return b
	}
	type entry struct {
		name     string
		objType  byte
		child    int32
		left     int32
		right    int32
		startSec uint32
		data     []byte
	}
	props := make([]byte, 32)
	entries := []entry{
		{name: "Root Entry", objType: 5, child: 1, left: -1, right: -1, startSec: 0xFFFFFFFE},
		{name: "__properties_version1.0", objType: 2, child: -1, left: -1, right: 2, data: props},
		{name: "__substg1.0_0037001F", objType: 2, child: -1, left: -1, right: 3, data: enc16(subject)},
		{name: "__substg1.0_1000001F", objType: 2, child: -1, left: -1, right: 4, data: enc16(bodyText)},
		{name: "__attach_version1.0_#00000000", objType: 1, child: 5, left: -1, right: -1, startSec: 0xFFFFFFFE},
		{name: "__substg1.0_3707001F", objType: 2, child: -1, left: -1, right: 6, data: enc16(attName)},
		{name: "__substg1.0_37010102", objType: 2, child: -1, left: -1, right: -1, data: attBody},
	}

	var sectors [][]byte
	var fat []uint32
	var miniBuf bytes.Buffer
	var miniFat []uint32
	alloc := func(data []byte) uint32 {
		if len(data) == 0 {
			return 0xFFFFFFFE
		}
		start := uint32(len(sectors))
		for off := 0; off < len(data); off += secSize {
			sec := make([]byte, secSize)
			copy(sec, data[off:min(off+secSize, len(data))])
			idx := uint32(len(sectors))
			sectors = append(sectors, sec)
			if off+secSize < len(data) {
				fat = append(fat, idx+1)
			} else {
				fat = append(fat, 0xFFFFFFFE)
			}
		}
		return start
	}
	allocMini := func(data []byte) uint32 {
		if len(data) == 0 {
			return 0xFFFFFFFE
		}
		start := uint32(len(miniFat))
		for off := 0; off < len(data); off += 64 {
			sec := make([]byte, 64)
			copy(sec, data[off:min(off+64, len(data))])
			miniBuf.Write(sec)
			idx := uint32(len(miniFat))
			if off+64 < len(data) {
				miniFat = append(miniFat, idx+1)
			} else {
				miniFat = append(miniFat, 0xFFFFFFFE)
			}
		}
		return start
	}
	for i := range entries {
		if entries[i].objType == 2 {
			if len(entries[i].data) < 4096 {
				entries[i].startSec = allocMini(entries[i].data)
			} else {
				entries[i].startSec = alloc(entries[i].data)
			}
		}
	}
	miniFatStart := uint32(0xFFFFFFFE)
	numMiniFat := uint32(0)
	if miniBuf.Len() > 0 {
		entries[0].startSec = alloc(miniBuf.Bytes())
		entries[0].data = miniBuf.Bytes()
		numMiniFat = 1
		mf := make([]byte, secSize)
		for slot := range 128 {
			val := uint32(0xFFFFFFFF)
			if slot < len(miniFat) {
				val = miniFat[slot]
			}
			binary.LittleEndian.PutUint32(mf[slot*4:slot*4+4], val)
		}
		miniFatStart = alloc(mf)
	}
	var dirBuf bytes.Buffer
	for _, e := range entries {
		rec := make([]byte, 128)
		u := utf16.Encode([]rune(e.name))
		for i, c := range u {
			if i*2+2 >= 64 {
				break
			}
			binary.LittleEndian.PutUint16(rec[i*2:i*2+2], c)
		}
		binary.LittleEndian.PutUint16(rec[64:66], uint16((len(u)+1)*2))
		rec[66] = e.objType
		rec[67] = 1
		binary.LittleEndian.PutUint32(rec[68:72], uint32(e.left))
		binary.LittleEndian.PutUint32(rec[72:76], uint32(e.right))
		binary.LittleEndian.PutUint32(rec[76:80], uint32(e.child))
		binary.LittleEndian.PutUint32(rec[116:120], e.startSec)
		binary.LittleEndian.PutUint32(rec[120:124], uint32(len(e.data)))
		dirBuf.Write(rec)
	}
	dirStart := alloc(dirBuf.Bytes())

	fatSecID := uint32(len(sectors))
	fatSec := make([]byte, secSize)
	fat = append(fat, 0xFFFFFFFD)
	for slot := range 128 {
		val := uint32(0xFFFFFFFF)
		if slot < len(fat) {
			val = fat[slot]
		}
		binary.LittleEndian.PutUint32(fatSec[slot*4:slot*4+4], val)
	}
	sectors = append(sectors, fatSec)

	hdr := make([]byte, 512)
	copy(hdr[0:8], []byte{0xd0, 0xcf, 0x11, 0xe0, 0xa1, 0xb1, 0x1a, 0xe1})
	binary.LittleEndian.PutUint16(hdr[24:26], 0x003E)
	binary.LittleEndian.PutUint16(hdr[26:28], 0x0003)
	binary.LittleEndian.PutUint16(hdr[28:30], 0xFFFE)
	binary.LittleEndian.PutUint16(hdr[30:32], 9)
	binary.LittleEndian.PutUint16(hdr[32:34], 6)
	binary.LittleEndian.PutUint32(hdr[44:48], 1)
	binary.LittleEndian.PutUint32(hdr[48:52], dirStart)
	binary.LittleEndian.PutUint32(hdr[56:60], 4096)
	binary.LittleEndian.PutUint32(hdr[60:64], miniFatStart)
	binary.LittleEndian.PutUint32(hdr[64:68], numMiniFat)
	binary.LittleEndian.PutUint32(hdr[68:72], 0xFFFFFFFE)
	for i := range 109 {
		val := uint32(0xFFFFFFFF)
		if i == 0 {
			val = fatSecID
		}
		binary.LittleEndian.PutUint32(hdr[76+i*4:80+i*4], val)
	}
	var out bytes.Buffer
	out.Write(hdr)
	for _, s := range sectors {
		out.Write(s)
	}
	return out.Bytes()
}

func TestBatch3AllFormatsEmailAttachmentsAndAssetsHTTP(t *testing.T) {
	handler := sourceService(t, nil)

	// 1. OFD
	ofdBytes := httpBatch3Zip(t, map[string][]byte{
		"OFD.xml":                 []byte(`<ofd:OFD xmlns:ofd="http://www.ofdspec.org/2016"><ofd:DocBody><ofd:DocInfo><ofd:Title>测试公文</ofd:Title></ofd:DocInfo><ofd:DocRoot>Doc_0/Document.xml</ofd:DocRoot></ofd:DocBody></ofd:OFD>`),
		"Doc_0/Document.xml":      []byte(`<ofd:Document xmlns:ofd="http://www.ofdspec.org/2016"><ofd:CommonData><ofd:PageArea><ofd:PhysicalBox>0 0 210 297</ofd:PhysicalBox></ofd:PageArea></ofd:CommonData><ofd:Pages><ofd:Page ID="1" BaseLoc="Pages/Page_0/Content.xml"/></ofd:Pages></ofd:Document>`),
		"Doc_0/Pages/Page_0/Content.xml": []byte(`<ofd:Page xmlns:ofd="http://www.ofdspec.org/2016"><ofd:Content><ofd:Layer ID="1"><ofd:TextObject ID="2" Boundary="10 10 100 10" Size="4"><ofd:TextCode X="0" Y="4">OFD 正文</ofd:TextCode></ofd:TextObject></ofd:Layer></ofd:Content></ofd:Page>`),
	})
	ofdReady := waitStatus(t, handler, responseView(t, uploadFile(handler, scopeA, "公文.ofd", ofdBytes), http.StatusAccepted), scopeA, preview.Ready)
	if ofdReady.Kind != "ofd" {
		t.Fatalf("unexpected ofd kind: %+v", ofdReady)
	}
	ofdArt := call(handler, http.MethodGet, ofdReady.ArtifactURL, scopeA, nil)
	if ofdArt.Code != http.StatusOK || !strings.Contains(ofdArt.Body.String(), "OFD 正文") {
		t.Fatalf("unexpected ofd artifact: %d %s", ofdArt.Code, ofdArt.Body.String())
	}

	// 2. EML + scoped attachment preview via parent grant
	attCSV := "项目,值\nA,42\n"
	emlBytes := []byte(strings.Join([]string{
		"From: sender@example.com",
		"To: user@example.com",
		"Subject: =?UTF-8?B?6YKu5Lu26ZmE5Lu25rWL6K+V?=",
		"MIME-Version: 1.0",
		`Content-Type: multipart/mixed; boundary="b1"`,
		"",
		"--b1",
		"Content-Type: text/html; charset=utf-8",
		"",
		"<p>请查收附件</p><script>alert(1)</script>",
		"--b1",
		`Content-Type: text/csv; name="data.csv"`,
		"Content-Transfer-Encoding: base64",
		`Content-Disposition: attachment; filename="data.csv"`,
		"",
		base64.StdEncoding.EncodeToString([]byte(attCSV)),
		"--b1--",
	}, "\r\n"))
	emlReady := waitStatus(t, handler, responseView(t, uploadFile(handler, scopeA, "通知.eml", emlBytes), http.StatusAccepted), scopeA, preview.Ready)
	if emlReady.Kind != "email" {
		t.Fatalf("unexpected eml kind: %+v", emlReady)
	}
	embedRes := call(handler, http.MethodPost, emlReady.StatusURL+"/embed", scopeA, nil)
	var embed struct {
		URL       string    `json:"url"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if embedRes.Code != http.StatusOK || json.Unmarshal(embedRes.Body.Bytes(), &embed) != nil {
		t.Fatalf("eml embed failed: %d", embedRes.Code)
	}
	emlGrant := extractGrant(t, embed.URL)
	attView := responseView(t, requestArchiveEntry(handler, emlReady.ID, emlGrant, "att_0"), http.StatusAccepted)
	attGrant := extractGrant(t, attView.PreviewURL)
	if attView.ExpiresAt == nil || attView.ExpiresAt.After(embed.ExpiresAt) {
		t.Fatalf("attachment grant exceeded parent expiry: %v > %v", attView.ExpiresAt, embed.ExpiresAt)
	}
	attReady := waitStatus(t, handler, attView, attGrant, preview.Ready)
	if attReady.Kind != "spreadsheet" {
		t.Fatalf("expected csv attachment kind=spreadsheet, got %+v", attReady)
	}
	// Cross-scope isolation on email attachment
	if w := requestArchiveEntry(handler, emlReady.ID, scopeB, "att_0"); w.Code != http.StatusNotFound {
		t.Fatalf("scopeB extracted scopeA email attachment: %d", w.Code)
	}

	// 3. MSG + attachment preview
	msgBytes := httpSimpleMSG(t, "Outlook 主题", "邮件正文", "备注.txt", []byte("MSG 附件文本\n"))
	msgReady := waitStatus(t, handler, responseView(t, uploadFile(handler, scopeA, "审批.msg", msgBytes), http.StatusAccepted), scopeA, preview.Ready)
	if msgReady.Kind != "email" {
		t.Fatalf("unexpected msg kind: %+v", msgReady)
	}
	msgAtt := responseView(t, requestArchiveEntry(handler, msgReady.ID, scopeA, "att_0"), http.StatusAccepted)
	msgAttReady := waitStatus(t, handler, msgAtt, scopeA, preview.Ready)
	msgAttArt := call(handler, http.MethodGet, msgAttReady.ArtifactURL, scopeA, nil)
	if msgAttArt.Code != http.StatusOK || msgAttArt.Body.String() != "MSG 附件文本\n" {
		t.Fatalf("msg attachment artifact mismatch: %d %q", msgAttArt.Code, msgAttArt.Body.String())
	}

	// 4. XMind, Draw.io, BPMN, EPUB
	xmindBytes := httpBatch3Zip(t, map[string][]byte{
		"content.json": []byte(`[{"id":"s1","title":"导图","rootTopic":{"id":"r1","title":"根节点"}}]`),
	})
	drawioBytes := []byte(`<mxfile><diagram id="d1" name="P1"><mxGraphModel><root><mxCell id="0"/><mxCell id="1" parent="0"/><mxCell id="2" value="节点A" vertex="1" parent="1"><mxGeometry x="10" y="10" width="80" height="40" as="geometry"/></mxCell></root></mxGraphModel></diagram></mxfile>`)
	bpmnBytes := []byte(`<definitions><process id="p1"><startEvent id="s1" name="开始"/><userTask id="t1" name="审批"/><endEvent id="e1" name="结束"/><sequenceFlow id="f1" sourceRef="s1" targetRef="t1"/><sequenceFlow id="f2" sourceRef="t1" targetRef="e1"/></process></definitions>`)
	epubBytes := httpBatch3Zip(t, map[string][]byte{
		"mimetype":               []byte("application/epub+zip"),
		"META-INF/container.xml": []byte(`<container version="1.0"><rootfiles><rootfile full-path="content.opf"/></rootfiles></container>`),
		"content.opf":            []byte(`<package version="3.0"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>电子书</dc:title></metadata><manifest><item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/></manifest><spine><itemref idref="c1"/></spine></package>`),
		"c1.xhtml":               []byte(`<html><body><h1>第一章</h1><p>内容</p></body></html>`),
	})

	for _, tc := range []struct {
		name     string
		data     []byte
		wantKind string
	}{
		{"思维.xmind", xmindBytes, "mindmap"},
		{"架构.drawio", drawioBytes, "diagram"},
		{"流程.bpmn", bpmnBytes, "diagram"},
		{"手册.epub", epubBytes, "epub"},
	} {
		ready := waitStatus(t, handler, responseView(t, uploadFile(handler, scopeA, tc.name, tc.data), http.StatusAccepted), scopeA, preview.Ready)
		if ready.Kind != tc.wantKind {
			t.Fatalf("%s kind=%s, want %s", tc.name, ready.Kind, tc.wantKind)
		}
		art := call(handler, http.MethodGet, ready.ArtifactURL, scopeA, nil)
		if art.Code != http.StatusOK || !strings.HasPrefix(art.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("%s artifact failed: %d", tc.name, art.Code)
		}
	}

	// 5. Verify all new frontend modules exist and never use innerHTML, and homepage exposes all extensions.
	for _, asset := range []string{"rich-dom.mjs", "ofd.mjs", "email.mjs", "mindmap.mjs", "diagram.mjs", "epub.mjs"} {
		res := call(handler, http.MethodGet, "/assets/"+asset, "", nil)
		if res.Code != http.StatusOK || strings.Contains(res.Body.String(), "innerHTML") {
			t.Fatalf("asset %s missing or uses innerHTML: HTTP %d", asset, res.Code)
		}
	}
	homeReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7788/", nil)
	homeReq.RemoteAddr = "127.0.0.1:5555"
	homeRes := httptest.NewRecorder()
	handler.ServeHTTP(homeRes, homeReq)
	for _, ext := range []string{".ofd", ".eml", ".msg", ".xmind", ".drawio", ".bpmn", ".epub"} {
		if !strings.Contains(homeRes.Body.String(), ext) {
			t.Fatalf("index.html missing %s", ext)
		}
	}
}

func TestBatch3SamplesEndToEnd(t *testing.T) {
	sampleDir := os.Getenv("PREVIEW_TEST_BATCH3_SAMPLES")
	if sampleDir == "" {
		t.Skip("set PREVIEW_TEST_BATCH3_SAMPLES to verify generated Batch 3 sample directory")
	}
	handler := sourceService(t, nil)

	positives := []struct {
		file       string
		wantKind   string
		attachment string
	}{
		{"01-增值税电子发票.ofd", "ofd", ""},
		{"02-多页通知公告.ofd", "ofd", ""},
		{"03-带内联图与附件通知.eml", "email", "att_0"},
		{"04-Outlook审批邮件.msg", "email", "att_0"},
		{"05-产品路线图-ZEN.xmind", "mindmap", ""},
		{"06-旧版结构图-XMind8.xmind", "mindmap", ""},
		{"07-系统架构图-含压缩页.drawio", "diagram", ""},
		{"08-报销审批流程.bpmn", "diagram", ""},
		{"09-无坐标自动排布流程.bpmn", "diagram", ""},
		{"10-文件预览指南.epub", "epub", ""},
	}
	for _, tc := range positives {
		t.Run("positive-"+tc.file, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(sampleDir, tc.file))
			if err != nil {
				t.Fatal(err)
			}
			ready := waitStatus(t, handler, responseView(t, uploadFile(handler, scopeA, tc.file, raw), http.StatusAccepted), scopeA, preview.Ready)
			if ready.Kind != tc.wantKind {
				t.Fatalf("%s kind=%s, want %s", tc.file, ready.Kind, tc.wantKind)
			}
			if tc.attachment != "" {
				res := requestArchiveEntry(handler, ready.ID, scopeA, tc.attachment)
				var child previewResponse
				if (res.Code != http.StatusAccepted && res.Code != http.StatusOK) || json.Unmarshal(res.Body.Bytes(), &child) != nil {
					t.Fatalf("%s attachment %s failed: HTTP %d %s", tc.file, tc.attachment, res.Code, res.Body.String())
				}
				waitStatus(t, handler, child, scopeA, preview.Ready)
			}
		})
	}

	abnormals := []struct {
		file string
		want string
	}{
		{"abnormal/abnormal-01-ofd-xxe.ofd", "invalid_input"},
		{"abnormal/abnormal-02-drawio-xxe.drawio", "invalid_input"},
		{"abnormal/abnormal-03-bpmn-xxe.bpmn", "invalid_input"},
		{"abnormal/abnormal-04-epub-drm.epub", "file_password_invalid"},
		{"abnormal/abnormal-05-fake-msg.msg", "invalid_input"},
		{"abnormal/abnormal-06-fake-eml.eml", "invalid_input"},
	}
	for _, ab := range abnormals {
		t.Run("reject-"+filepath.Base(ab.file), func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(sampleDir, ab.file))
			if err != nil {
				t.Fatal(err)
			}
			failed := waitStatus(t, handler, responseView(t, uploadFile(handler, scopeA, filepath.Base(ab.file), raw), http.StatusAccepted), scopeA, preview.Failed)
			if failed.ErrorCode != ab.want {
				t.Fatalf("%s error_code=%q, want %q", ab.file, failed.ErrorCode, ab.want)
			}
		})
	}
}
