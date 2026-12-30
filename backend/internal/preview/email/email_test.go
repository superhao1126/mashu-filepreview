package email

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func tempBytesFile(t *testing.T, data []byte) *os.File {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "email-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	if _, err := file.Write(data); err != nil {
		t.Fatal(err)
	}
	return file
}

func samplePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, color.NRGBA{R: 0x33, G: 0x84, B: 0x63, A: 0xff})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func testClassifier(filename string) (string, string, bool, bool) {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(filename)), ".")
	switch ext {
	case "csv":
		return "csv", "spreadsheet", false, true
	case "txt":
		return "txt", "text", false, true
	case "png":
		return "png", "image", false, true
	default:
		return ext, "", false, false
	}
}

type ole2TestNode struct {
	name     string
	isDir    bool
	children []ole2TestNode
	data     []byte
}

func buildMinimalOLE2(t *testing.T, rootChildren []ole2TestNode) []byte {
	t.Helper()
	const secSize = 512
	type flatEntry struct {
		name     string
		objType  byte
		childIdx int32
		leftIdx  int32
		rightIdx int32
		startSec uint32
		size     uint32
		data     []byte
	}

	entries := []flatEntry{{name: "Root Entry", objType: 5, childIdx: -1, leftIdx: -1, rightIdx: -1}}
	var addList func(nodes []ole2TestNode) int32
	addList = func(nodes []ole2TestNode) int32 {
		if len(nodes) == 0 {
			return -1
		}
		first := int32(-1)
		prev := int32(-1)
		for _, n := range nodes {
			idx := int32(len(entries))
			e := flatEntry{
				name:     n.name,
				objType:  2,
				childIdx: -1,
				leftIdx:  -1,
				rightIdx: -1,
				startSec: 0xFFFFFFFE,
				data:     n.data,
				size:     uint32(len(n.data)),
			}
			if n.isDir {
				e.objType = 1
			}
			entries = append(entries, e)
			if n.isDir {
				entries[idx].childIdx = addList(n.children)
			}
			if first == -1 {
				first = idx
			}
			if prev != -1 {
				entries[prev].rightIdx = idx
			}
			prev = idx
		}
		return first
	}
	entries[0].childIdx = addList(rootChildren)

	const miniSecSize = 64
	const miniCutoff = 4096
	var sectors [][]byte
	var fat []uint32
	var miniBuf bytes.Buffer
	var miniFat []uint32

	allocRegular := func(data []byte) uint32 {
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
		for off := 0; off < len(data); off += miniSecSize {
			sec := make([]byte, miniSecSize)
			copy(sec, data[off:min(off+miniSecSize, len(data))])
			miniBuf.Write(sec)
			idx := uint32(len(miniFat))
			if off+miniSecSize < len(data) {
				miniFat = append(miniFat, idx+1)
			} else {
				miniFat = append(miniFat, 0xFFFFFFFE)
			}
		}
		return start
	}

	for i := range entries {
		if entries[i].objType == 2 && len(entries[i].data) > 0 {
			if len(entries[i].data) < miniCutoff {
				entries[i].startSec = allocMini(entries[i].data)
			} else {
				entries[i].startSec = allocRegular(entries[i].data)
			}
		}
	}

	miniFatStart := uint32(0xFFFFFFFE)
	numMiniFatSectors := uint32(0)
	if miniBuf.Len() > 0 {
		entries[0].startSec = allocRegular(miniBuf.Bytes())
		entries[0].size = uint32(miniBuf.Len())
		numMiniFatSectors = uint32((len(miniFat) + 127) / 128)
		mfBytes := make([]byte, int(numMiniFatSectors)*secSize)
		for slot := range int(numMiniFatSectors) * 128 {
			val := uint32(0xFFFFFFFF)
			if slot < len(miniFat) {
				val = miniFat[slot]
			}
			binary.LittleEndian.PutUint32(mfBytes[slot*4:slot*4+4], val)
		}
		miniFatStart = allocRegular(mfBytes)
	}

	var dirBuf bytes.Buffer
	for _, e := range entries {
		rec := make([]byte, 128)
		u16 := utf16.Encode([]rune(e.name))
		for i, c := range u16 {
			if i*2+2 >= 64 {
				break
			}
			binary.LittleEndian.PutUint16(rec[i*2:i*2+2], c)
		}
		binary.LittleEndian.PutUint16(rec[64:66], uint16((len(u16)+1)*2))
		rec[66] = e.objType
		rec[67] = 1
		binary.LittleEndian.PutUint32(rec[68:72], uint32(e.leftIdx))
		binary.LittleEndian.PutUint32(rec[72:76], uint32(e.rightIdx))
		binary.LittleEndian.PutUint32(rec[76:80], uint32(e.childIdx))
		binary.LittleEndian.PutUint32(rec[116:120], e.startSec)
		binary.LittleEndian.PutUint32(rec[120:124], e.size)
		dirBuf.Write(rec)
	}
	dirStart := allocRegular(dirBuf.Bytes())

	fatSectorsNeeded := (len(fat) + 127) / 128
	if fatSectorsNeeded == 0 {
		fatSectorsNeeded = 1
	}
	for {
		totalEntries := len(fat) + fatSectorsNeeded
		need := (totalEntries + 127) / 128
		if need == fatSectorsNeeded {
			break
		}
		fatSectorsNeeded = need
	}
	var fatSecIDs []uint32
	for range fatSectorsNeeded {
		id := uint32(len(sectors))
		fatSecIDs = append(fatSecIDs, id)
		sectors = append(sectors, make([]byte, secSize))
		fat = append(fat, 0xFFFFFFFD)
	}
	for i, secID := range fatSecIDs {
		sec := sectors[secID]
		for slot := range 128 {
			fatIdx := i*128 + slot
			val := uint32(0xFFFFFFFF)
			if fatIdx < len(fat) {
				val = fat[fatIdx]
			}
			binary.LittleEndian.PutUint32(sec[slot*4:slot*4+4], val)
		}
	}

	hdr := make([]byte, 512)
	copy(hdr[0:8], []byte{0xd0, 0xcf, 0x11, 0xe0, 0xa1, 0xb1, 0x1a, 0xe1})
	binary.LittleEndian.PutUint16(hdr[24:26], 0x003E)
	binary.LittleEndian.PutUint16(hdr[26:28], 0x0003)
	binary.LittleEndian.PutUint16(hdr[28:30], 0xFFFE)
	binary.LittleEndian.PutUint16(hdr[30:32], 9)
	binary.LittleEndian.PutUint16(hdr[32:34], 6)
	binary.LittleEndian.PutUint32(hdr[44:48], uint32(len(fatSecIDs)))
	binary.LittleEndian.PutUint32(hdr[48:52], dirStart)
	binary.LittleEndian.PutUint32(hdr[56:60], miniCutoff)
	binary.LittleEndian.PutUint32(hdr[60:64], miniFatStart)
	binary.LittleEndian.PutUint32(hdr[64:68], numMiniFatSectors)
	binary.LittleEndian.PutUint32(hdr[68:72], 0xFFFFFFFE)
	for i := range 109 {
		val := uint32(0xFFFFFFFF)
		if i < len(fatSecIDs) {
			val = fatSecIDs[i]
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

func encodeUTF16LE(s string) []byte {
	u16 := utf16.Encode([]rune(s))
	out := make([]byte, len(u16)*2)
	for i, c := range u16 {
		binary.LittleEndian.PutUint16(out[i*2:i*2+2], c)
	}
	return out
}

func TestEMLParseMultilingualCIDAttachmentsAndXSS(t *testing.T) {
	ctx := context.Background()
	pngB64 := base64.StdEncoding.EncodeToString(samplePNG(t, 12, 12))
	gbkPlain, _ := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("你好，这是 GBK 纯文本正文。"))
	gbkPlainB64 := base64.StdEncoding.EncodeToString(gbkPlain)
	csvBody := "部门,金额\n研发,9900\n"
	csvB64 := base64.StdEncoding.EncodeToString([]byte(csvBody))

	eml := strings.Join([]string{
		"From: =?UTF-8?B?5byg5LiJ?= <zhangsan@example.com>",
		"To: =?UTF-8?B?5p2O5Zub?= <lisi@example.com>",
		"Subject: =?UTF-8?B?56ys5LiJ5om556ys5LiJ6YKu5Lu25rWL6K+V?=",
		"Date: Thu, 26 Nov 2026 08:30:00 +0800",
		"MIME-Version: 1.0",
		`Content-Type: multipart/mixed; boundary="outer"`,
		"",
		"--outer",
		`Content-Type: multipart/related; boundary="rel"`,
		"",
		"--rel",
		`Content-Type: multipart/alternative; boundary="alt"`,
		"",
		"--alt",
		"Content-Type: text/plain; charset=gbk",
		"Content-Transfer-Encoding: base64",
		"",
		gbkPlainB64,
		"--alt",
		"Content-Type: text/html; charset=utf-8",
		"",
		`<html><body><h1>审批通知</h1><script>alert(1)</script><p onclick="evil()">查看<a href="javascript:alert(1)">危险链接</a>与<a href="https://example.com/ok">安全链接</a></p><img src="cid:logo@demo" alt="徽标"><img src="https://tracker.evil/px.png" alt="追踪图"></body></html>`,
		"--alt--",
		"--rel",
		"Content-Type: image/png",
		"Content-Transfer-Encoding: base64",
		"Content-ID: <logo@demo>",
		"Content-Disposition: inline",
		"",
		pngB64,
		"--rel--",
		"--outer",
		`Content-Type: text/csv; name="=?UTF-8?B?5oql6KGoLmNzdg==?="`,
		"Content-Transfer-Encoding: base64",
		`Content-Disposition: attachment; filename="=?UTF-8?B?5oql6KGoLmNzdg==?="`,
		"",
		csvB64,
		"--outer",
		"Content-Type: application/octet-stream",
		"Content-Transfer-Encoding: base64",
		`Content-Disposition: attachment; filename="firmware.bin"`,
		"",
		base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4}),
		"--outer--",
		"",
	}, "\r\n")

	f := tempBytesFile(t, []byte(eml))
	var out bytes.Buffer
	if _, err := Render(ctx, f, "eml", &out, 10<<20, 8<<20, testClassifier); err != nil {
		t.Fatalf("Render EML failed: %v", err)
	}
	var doc emailDocument
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(doc.From, "张三") || doc.TextBody != "你好，这是 GBK 纯文本正文。" {
		t.Fatalf("unexpected EML header/plain: %+v", doc)
	}
	if doc.BlockedExternalImages != 1 || len(doc.Images) != 1 {
		t.Fatalf("expected 1 blocked external img & 1 cid img, got blocked=%d imgs=%d", doc.BlockedExternalImages, len(doc.Images))
	}
	if strings.Contains(out.String(), "alert(1)") || strings.Contains(out.String(), "javascript:") {
		t.Fatalf("XSS payload leaked into sanitized email AST: %s", out.String())
	}
	if len(doc.Attachments) != 2 || !doc.Attachments[0].Previewable || doc.Attachments[0].Name != "报表.csv" || doc.Attachments[1].Previewable {
		t.Fatalf("unexpected EML attachments: %+v", doc.Attachments)
	}

	var attOut bytes.Buffer
	gotName, _, err := ExtractAttachment(ctx, f, "eml", "att_0", 10<<20, &attOut)
	if err != nil || gotName != "报表.csv" || attOut.String() != csvBody {
		t.Fatalf("ExtractAttachment EML failed: name=%q err=%v body=%q", gotName, err, attOut.String())
	}

	if _, err := Render(ctx, tempBytesFile(t, []byte("just random text without headers")), "eml", &bytes.Buffer{}, 10<<20, 4<<20, testClassifier); err == nil {
		t.Fatal("non-EML text accepted")
	}
}

func TestMSGParseOLE2MAPIAndSecurity(t *testing.T) {
	ctx := context.Background()
	pngBytes := samplePNG(t, 10, 10)
	attBody := []byte("Outlook 附件中文内容\n")

	rootProps := make([]byte, 32+32)
	binary.LittleEndian.PutUint16(rootProps[32:34], 0x0003)
	binary.LittleEndian.PutUint16(rootProps[34:36], 0x3FDE)
	binary.LittleEndian.PutUint32(rootProps[40:44], 65001)
	binary.LittleEndian.PutUint16(rootProps[48:50], 0x0040)
	binary.LittleEndian.PutUint16(rootProps[50:52], 0x0039)
	ft := uint64(1795680000)*10_000_000 + 116444736000000000
	binary.LittleEndian.PutUint64(rootProps[56:64], ft)

	ccProps := make([]byte, 8+16)
	binary.LittleEndian.PutUint16(ccProps[8:10], 0x0003)
	binary.LittleEndian.PutUint16(ccProps[10:12], 0x0C15)
	binary.LittleEndian.PutUint32(ccProps[16:20], 2)

	msgBytes := buildMinimalOLE2(t, []ole2TestNode{
		{name: "__properties_version1.0", data: rootProps},
		{name: "__substg1.0_0037001F", data: encodeUTF16LE("Outlook 中文邮件主题")},
		{name: "__substg1.0_0C1A001F", data: encodeUTF16LE("王五")},
		{name: "__substg1.0_5D01001F", data: encodeUTF16LE("wangwu@example.com")},
		{name: "__substg1.0_1000001F", data: encodeUTF16LE("纯文本正文内容")},
		{name: "__substg1.0_10130102", data: []byte(`<p>HTML 正文</p><script>bad()</script><img src="cid:badge"><img src="https://evil.test/x.png">`)},
		{name: "__recip_version1.0_#00000000", isDir: true, children: []ole2TestNode{
			{name: "__substg1.0_3001001F", data: encodeUTF16LE("赵六")},
			{name: "__substg1.0_39FE001F", data: encodeUTF16LE("zhaoliu@example.com")},
		}},
		{name: "__recip_version1.0_#00000001", isDir: true, children: []ole2TestNode{
			{name: "__properties_version1.0", data: ccProps},
			{name: "__substg1.0_3001001F", data: encodeUTF16LE("抄送人")},
			{name: "__substg1.0_39FE001F", data: encodeUTF16LE("cc@example.com")},
		}},
		{name: "__attach_version1.0_#00000000", isDir: true, children: []ole2TestNode{
			{name: "__substg1.0_3707001F", data: encodeUTF16LE("badge.png")},
			{name: "__substg1.0_370E001F", data: encodeUTF16LE("image/png")},
			{name: "__substg1.0_3712001F", data: encodeUTF16LE("badge")},
			{name: "__substg1.0_37010102", data: pngBytes},
		}},
		{name: "__attach_version1.0_#00000001", isDir: true, children: []ole2TestNode{
			{name: "__substg1.0_3707001F", data: encodeUTF16LE("会议纪要.txt")},
			{name: "__substg1.0_370E001F", data: encodeUTF16LE("text/plain")},
			{name: "__substg1.0_37010102", data: attBody},
		}},
	})

	f := tempBytesFile(t, msgBytes)
	var out bytes.Buffer
	if _, err := Render(ctx, f, "msg", &out, 10<<20, 8<<20, testClassifier); err != nil {
		t.Fatalf("Render MSG failed: %v", err)
	}
	var doc emailDocument
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Subject != "Outlook 中文邮件主题" || !strings.Contains(doc.From, "王五") ||
		len(doc.To) != 1 || len(doc.Cc) != 1 || doc.BlockedExternalImages != 1 ||
		len(doc.Images) != 1 || len(doc.Attachments) != 1 || doc.Attachments[0].Name != "会议纪要.txt" {
		t.Fatalf("unexpected MSG parsed doc: %+v", doc)
	}
	if strings.Contains(out.String(), "bad()") {
		t.Fatal("XSS leaked in MSG HTML")
	}

	var attOut bytes.Buffer
	gotName, _, err := ExtractAttachment(ctx, f, "msg", "att_0", 10<<20, &attOut)
	if err != nil || gotName != "会议纪要.txt" || !bytes.Equal(attOut.Bytes(), attBody) {
		t.Fatalf("ExtractAttachment MSG failed: name=%q err=%v body=%q", gotName, err, attOut.String())
	}

	docOLE, err := os.ReadFile(filepath.Join("..", "testdata", "legacy", "sample.doc"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Render(ctx, tempBytesFile(t, docOLE), "msg", &bytes.Buffer{}, 10<<20, 4<<20, testClassifier); err == nil {
		t.Fatal("DOC OLE accepted as MSG")
	}
}
