package archive

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"golang.org/x/text/encoding/simplifiedchinese"

	"file-preview/backend/internal/preview/common"
)

func tempBytesFile(t *testing.T, data []byte) *os.File {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "archive-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	if _, err := file.Write(data); err != nil {
		t.Fatal(err)
	}
	return file
}

func testClassify(filename string) (string, string, bool, bool) {
	lower := strings.ToLower(filename)
	if strings.HasSuffix(lower, ".tar.gz") {
		return "tgz", "archive", true, true
	}
	ext := strings.TrimPrefix(filepath.Ext(lower), ".")
	switch ext {
	case "zip", "jar", "tar", "gz", "gzip", "tgz", "7z", "rar":
		if ext == "gzip" {
			ext = "gz"
		}
		return ext, "archive", true, true
	case "txt", "md", "go", "json", "log":
		return ext, "text", false, true
	case "csv", "tsv", "xlsx":
		return ext, "spreadsheet", false, true
	case "pdf", "docx":
		return ext, "pdf", false, true
	case "png", "jpg":
		return ext, "image", false, true
	default:
		return ext, "", false, false
	}
}

type testArchiveItem struct {
	name    string
	rawName []byte // optional raw bytes (e.g. GBK)
	body    []byte
	dir     bool
	symlink string
	nonUTF8 bool
	extra   []byte
	flags   uint16
	method  uint16
}

func buildTestZIP(t *testing.T, items []testArchiveItem) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, it := range items {
		hdr := &zip.FileHeader{
			Name:     it.name,
			Method:   zip.Deflate,
			Modified: time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC),
			NonUTF8:  it.nonUTF8,
			Extra:    it.extra,
		}
		if len(it.rawName) > 0 {
			hdr.Name = string(it.rawName)
			hdr.NonUTF8 = true
		}
		if it.dir {
			if !strings.HasSuffix(hdr.Name, "/") {
				hdr.Name += "/"
			}
			hdr.SetMode(os.ModeDir | 0755)
		} else if it.symlink != "" {
			hdr.SetMode(os.ModeSymlink | 0777)
		} else {
			hdr.SetMode(0644)
		}
		if it.method != 0 {
			hdr.Method = it.method
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if it.symlink != "" {
			_, _ = w.Write([]byte(it.symlink))
		} else if !it.dir {
			_, _ = w.Write(it.body)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	// Patch GP bit flags when a test needs encrypted ZIP headers (bit 0).
	for _, it := range items {
		if it.flags != 0 {
			raw = patchZipEntryFlags(raw, it.name, it.flags)
		}
	}
	return raw
}

func patchZipEntryFlags(raw []byte, entryName string, addFlags uint16) []byte {
	out := append([]byte(nil), raw...)
	nameBytes := []byte(entryName)
	for i := 0; i+30 <= len(out); i++ {
		if binary.LittleEndian.Uint32(out[i:i+4]) == 0x04034b50 {
			nameLen := int(binary.LittleEndian.Uint16(out[i+26 : i+28]))
			if i+30+nameLen <= len(out) && bytes.Equal(out[i+30:i+30+nameLen], nameBytes) {
				flags := binary.LittleEndian.Uint16(out[i+6 : i+8])
				binary.LittleEndian.PutUint16(out[i+6:i+8], flags|addFlags)
			}
		}
		if i+46 <= len(out) && binary.LittleEndian.Uint32(out[i:i+4]) == 0x02014b50 {
			nameLen := int(binary.LittleEndian.Uint16(out[i+28 : i+30]))
			if i+46+nameLen <= len(out) && bytes.Equal(out[i+46:i+46+nameLen], nameBytes) {
				flags := binary.LittleEndian.Uint16(out[i+8 : i+10])
				binary.LittleEndian.PutUint16(out[i+8:i+10], flags|addFlags)
			}
		}
	}
	return out
}

func buildZipUnicodeExtra(rawName, utf8Name string) []byte {
	payloadLen := 1 + 4 + len(utf8Name)
	extra := make([]byte, 4+payloadLen)
	binary.LittleEndian.PutUint16(extra[0:2], 0x7075)
	binary.LittleEndian.PutUint16(extra[2:4], uint16(payloadLen))
	extra[4] = 1
	binary.LittleEndian.PutUint32(extra[5:9], crc32.ChecksumIEEE([]byte(rawName)))
	copy(extra[9:], utf8Name)
	return extra
}

func buildTestTAR(t *testing.T, items []testArchiveItem) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, it := range items {
		name := it.name
		if len(it.rawName) > 0 {
			name = string(it.rawName)
		}
		hdr := &tar.Header{
			Name:    name,
			ModTime: time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC),
			Format:  tar.FormatPAX,
		}
		if len(it.rawName) > 0 {
			hdr.Format = tar.FormatGNU
		}
		switch {
		case it.dir:
			hdr.Typeflag = tar.TypeDir
			hdr.Mode = 0755
		case it.symlink != "":
			hdr.Typeflag = tar.TypeSymlink
			hdr.Linkname = it.symlink
			hdr.Mode = 0777
		default:
			hdr.Typeflag = tar.TypeReg
			hdr.Size = int64(len(it.body))
			hdr.Mode = 0644
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag == tar.TypeReg {
			if _, err := tw.Write(it.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func rawBytesAsLatin1(b []byte) string {
	runes := make([]rune, len(b))
	for i, c := range b {
		runes[i] = rune(c)
	}
	return string(runes)
}

func buildTestGzip(t *testing.T, headerName []byte, payload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	gw.Name = rawBytesAsLatin1(headerName)
	gw.ModTime = time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)
	if _, err := gw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// buildMinimal7Z constructs a valid 7z archive using the Copy coder (or 7zAES coder when encrypted=true).
func buildMinimal7Z(t *testing.T, files []struct {
	name string
	body []byte
}, encrypted bool) []byte {
	t.Helper()
	putUint64Encoded := func(b *bytes.Buffer, v uint64) {
		switch {
		case v < 0x80:
			b.WriteByte(byte(v))
		case v < 0x4000:
			b.WriteByte(byte(0x80 | (v >> 8)))
			b.WriteByte(byte(v & 0xff))
		case v < 0x200000:
			b.WriteByte(byte(0xc0 | (v >> 16)))
			b.WriteByte(byte(v & 0xff))
			b.WriteByte(byte((v >> 8) & 0xff))
		default:
			b.WriteByte(0xff)
			_ = binary.Write(b, binary.LittleEndian, v)
		}
	}

	var packed bytes.Buffer
	for _, f := range files {
		packed.Write(f.body)
	}
	totalPack := uint64(packed.Len())

	var hdr bytes.Buffer
	hdr.WriteByte(0x01) // kHeader
	if totalPack > 0 {
		hdr.WriteByte(0x04) // kMainStreamsInfo
		// kPackInfo
		hdr.WriteByte(0x06)
		putUint64Encoded(&hdr, 0) // packPos
		putUint64Encoded(&hdr, 1) // numPackStreams
		hdr.WriteByte(0x09)       // kSize
		putUint64Encoded(&hdr, totalPack)
		hdr.WriteByte(0x00) // kEnd

		// kUnpackInfo
		hdr.WriteByte(0x07)
		hdr.WriteByte(0x0b)       // kFolder
		putUint64Encoded(&hdr, 1) // numFolders
		hdr.WriteByte(0x00)       // external = 0
		putUint64Encoded(&hdr, 1) // numCoders
		if encrypted {
			// 7zAES coder ID: 06 F1 07 01 with 2-byte dummy properties
			hdr.WriteByte(0x24) // idSize=4 + hasAttributes(0x20)
			hdr.Write([]byte{0x06, 0xf1, 0x07, 0x01})
			putUint64Encoded(&hdr, 2)
			hdr.Write([]byte{0x13, 0x00})
		} else {
			hdr.WriteByte(0x01) // idSize=1 (simple Copy coder)
			hdr.WriteByte(0x00) // Copy
		}
		hdr.WriteByte(0x0c) // kCodersUnpackSize
		putUint64Encoded(&hdr, totalPack)
		hdr.WriteByte(0x00) // kEnd UnpackInfo

		// kSubStreamsInfo
		hdr.WriteByte(0x08)
		nonEmpty := 0
		for _, f := range files {
			if len(f.body) > 0 {
				nonEmpty++
			}
		}
		if nonEmpty > 1 {
			hdr.WriteByte(0x0d) // kNumUnpackStream
			putUint64Encoded(&hdr, uint64(nonEmpty))
			hdr.WriteByte(0x09) // kSize (all but last)
			written := 0
			for _, f := range files {
				if len(f.body) == 0 {
					continue
				}
				written++
				if written < nonEmpty {
					putUint64Encoded(&hdr, uint64(len(f.body)))
				}
			}
		}
		hdr.WriteByte(0x00) // kEnd SubStreamsInfo
		hdr.WriteByte(0x00) // kEnd MainStreamsInfo
	}

	// kFilesInfo
	hdr.WriteByte(0x05)
	putUint64Encoded(&hdr, uint64(len(files)))

	// kName (UTF-16LE null-terminated)
	var names bytes.Buffer
	names.WriteByte(0x00) // external = 0
	for _, f := range files {
		for _, r := range utf16.Encode([]rune(f.name)) {
			_ = binary.Write(&names, binary.LittleEndian, r)
		}
		_ = binary.Write(&names, binary.LittleEndian, uint16(0))
	}
	hdr.WriteByte(0x11)
	putUint64Encoded(&hdr, uint64(names.Len()))
	hdr.Write(names.Bytes())

	// kEmptyStream if any file has 0 bytes
	hasEmpty := false
	for _, f := range files {
		if len(f.body) == 0 {
			hasEmpty = true
			break
		}
	}
	if hasEmpty {
		bitBytes := make([]byte, (len(files)+7)/8)
		for i, f := range files {
			if len(f.body) == 0 {
				bitBytes[i/8] |= 1 << uint(7-(i%8))
			}
		}
		hdr.WriteByte(0x0e) // kEmptyStream
		putUint64Encoded(&hdr, uint64(len(bitBytes)))
		hdr.Write(bitBytes)
	}

	hdr.WriteByte(0x00) // kEnd FilesInfo
	hdr.WriteByte(0x00) // kEnd Header

	hdrBytes := hdr.Bytes()
	var startHdr [20]byte
	binary.LittleEndian.PutUint64(startHdr[0:8], totalPack)
	binary.LittleEndian.PutUint64(startHdr[8:16], uint64(len(hdrBytes)))
	binary.LittleEndian.PutUint32(startHdr[16:20], crc32.ChecksumIEEE(hdrBytes))

	var out bytes.Buffer
	out.Write([]byte{0x37, 0x7a, 0xbc, 0xaf, 0x27, 0x1c})
	out.Write([]byte{0x00, 0x04})
	_ = binary.Write(&out, binary.LittleEndian, crc32.ChecksumIEEE(startHdr[:]))
	out.Write(startHdr[:])
	out.Write(packed.Bytes())
	out.Write(hdrBytes)
	return out.Bytes()
}

// buildMinimalRAR4 constructs a valid RAR4 (Store method 0x30) archive in pure Go.
func buildMinimalRAR4(t *testing.T, items []struct {
	rawName   []byte
	body      []byte
	dir       bool
	encrypted bool
}, encryptArchiveHeader bool) []byte {
	t.Helper()
	var out bytes.Buffer
	// Marker block
	out.Write([]byte{'R', 'a', 'r', '!', 0x1a, 0x07, 0x00})

	// Archive header (0x73)
	arc := make([]byte, 13)
	arc[2] = 0x73
	var arcFlags uint16
	if encryptArchiveHeader {
		arcFlags |= 0x0080
	}
	binary.LittleEndian.PutUint16(arc[3:5], arcFlags)
	binary.LittleEndian.PutUint16(arc[5:7], 13)
	binary.LittleEndian.PutUint16(arc[0:2], uint16(crc32.ChecksumIEEE(arc[2:])))
	out.Write(arc)

	for _, it := range items {
		headSize := 32 + len(it.rawName)
		fh := make([]byte, headSize)
		fh[2] = 0x74
		var flags uint16 = 0x8000 // LONG_BLOCK
		if it.dir {
			flags |= 0x00e0 // directory flag
		}
		if it.encrypted {
			flags |= 0x0004
		}
		binary.LittleEndian.PutUint16(fh[3:5], flags)
		binary.LittleEndian.PutUint16(fh[5:7], uint16(headSize))
		if !it.dir {
			binary.LittleEndian.PutUint32(fh[7:11], uint32(len(it.body)))
			binary.LittleEndian.PutUint32(fh[11:15], uint32(len(it.body)))
			binary.LittleEndian.PutUint32(fh[16:20], crc32.ChecksumIEEE(it.body))
		}
		fh[15] = 3 // Unix
		// DOS timestamp: 2026-11-26 08:00:00
		dosDate := uint16(((2026 - 1980) << 9) | (11 << 5) | 26)
		dosTime := uint16((8 << 11) | (0 << 5) | 0)
		binary.LittleEndian.PutUint32(fh[20:24], (uint32(dosDate)<<16)|uint32(dosTime))
		fh[24] = 29   // unpack version
		fh[25] = 0x30 // Store
		binary.LittleEndian.PutUint16(fh[26:28], uint16(len(it.rawName)))
		if it.dir {
			binary.LittleEndian.PutUint32(fh[28:32], 0x41ed)
		} else {
			binary.LittleEndian.PutUint32(fh[28:32], 0x81a4)
		}
		copy(fh[32:], it.rawName)
		binary.LittleEndian.PutUint16(fh[0:2], uint16(crc32.ChecksumIEEE(fh[2:])))
		out.Write(fh)
		if !it.dir {
			out.Write(it.body)
		}
	}

	// End of archive block (0x7B)
	end := make([]byte, 7)
	end[2] = 0x7b
	binary.LittleEndian.PutUint16(end[3:5], 0x4000)
	binary.LittleEndian.PutUint16(end[5:7], 7)
	binary.LittleEndian.PutUint16(end[0:2], uint16(crc32.ChecksumIEEE(end[2:])))
	out.Write(end)
	return out.Bytes()
}

func findNode(nodes []*Node, targetPath string) *Node {
	for _, n := range nodes {
		if n.Path == targetPath {
			return n
		}
		if found := findNode(n.Children, targetPath); found != nil {
			return found
		}
	}
	return nil
}

func TestArchivePathValidationAndZipSlip(t *testing.T) {
	valid := map[string]string{
		"readme.txt":            "readme.txt",
		"docs/中文/合同.docx":       "docs/中文/合同.docx",
		"./docs/a.txt":          "docs/a.txt",
		`sub\nested\report.csv`: "sub/nested/report.csv",
	}
	for raw, want := range valid {
		got, _, err := ValidatePath(raw)
		if err != nil || got != want {
			t.Fatalf("ValidatePath(%q) = (%q, %v), want %q", raw, got, err, want)
		}
	}
	if got, isDir, err := ValidatePath("./"); err != nil || got != "" || !isDir {
		t.Fatalf("root dot failed: (%q, %v, %v)", got, isDir, err)
	}

	unsafe := []string{
		"",
		"../evil.txt",
		"a/../../evil.txt",
		"a/b/..",
		"/etc/passwd",
		`\Windows\System32\cmd.exe`,
		`C:\evil.txt`,
		"c:/evil.txt",
		"bad\x00name.txt",
		"bad\nname.txt",
		"/",
	}
	for _, raw := range unsafe {
		if _, _, err := ValidatePath(raw); !errors.Is(err, common.ErrArchiveUnsafePath) {
			t.Fatalf("ValidatePath(%q) = %v, want common.ErrArchiveUnsafePath", raw, err)
		}
	}

	deep := strings.Repeat("d/", maxArchivePathDepth) + "leaf.txt"
	if _, _, err := ValidatePath(deep); !errors.Is(err, common.ErrArchiveTooDeep) {
		t.Fatalf("deep path returned %v, want common.ErrArchiveTooDeep", err)
	}

	if err := validateLinkTarget("docs/link", "../README.md"); err != nil {
		t.Fatalf("safe relative symlink rejected: %v", err)
	}
	for _, badTarget := range []string{"/etc/passwd", `C:\a`, "../../etc/passwd", "../outside"} {
		targetLink := "link"
		if badTarget == "../../etc/passwd" {
			targetLink = "docs/link"
		}
		if err := validateLinkTarget(targetLink, badTarget); !errors.Is(err, common.ErrArchiveUnsafePath) {
			t.Fatalf("unsafe symlink (%q -> %q) = %v, want common.ErrArchiveUnsafePath", targetLink, badTarget, err)
		}
	}
}

func TestArchiveChineseFilenameDecoding(t *testing.T) {
	gbkEnc := simplifiedchinese.GB18030.NewEncoder()
	gbkPath, err := gbkEnc.Bytes([]byte("项目资料/财务报表.csv"))
	if err != nil {
		t.Fatal(err)
	}
	// "路.txt" in GBK is 0xC2 0xB7 0x2E 0x74 0x78 0x74, which is coincidentally valid UTF-8 ("·.txt").
	gbkLu, err := gbkEnc.Bytes([]byte("路.txt"))
	if err != nil {
		t.Fatal(err)
	}
	extraName := "附件/Unicode扩展名.md"
	rawFallback := "fallback.md"

	zipData := buildTestZIP(t, []testArchiveItem{
		{name: "说明/中文文档.txt", body: []byte("UTF-8 内容")},
		{rawName: gbkPath, body: []byte("a,b\n1,2\n")},
		{rawName: gbkLu, body: []byte("GBK 路.txt")},
		{name: rawFallback, extra: buildZipUnicodeExtra(rawFallback, extraName), body: []byte("# 标题")},
	})
	file := tempBytesFile(t, zipData)

	var out bytes.Buffer
	if _, err := Render(context.Background(), file, "zip", "中文包.zip", 0, &out, 10<<20, 4<<20, testClassify); err != nil {
		t.Fatalf("renderArchive zip failed: %v", err)
	}
	var tree Tree
	if err := json.Unmarshal(out.Bytes(), &tree); err != nil {
		t.Fatal(err)
	}
	for _, wantPath := range []string{"说明/中文文档.txt", "项目资料/财务报表.csv", "路.txt", extraName} {
		node := findNode(tree.Entries, wantPath)
		if node == nil || !node.Previewable {
			t.Fatalf("missing or non-previewable Chinese node %q in tree: %s", wantPath, out.String())
		}
	}
	// Extract the GBK-encoded entry by its decoded UTF-8 path.
	var extracted bytes.Buffer
	if _, err := ExtractEntry(context.Background(), file, "zip", "中文包.zip", "项目资料/财务报表.csv", 10<<20, &extracted); err != nil {
		t.Fatalf("extract GBK zip entry failed: %v", err)
	}
	if extracted.String() != "a,b\n1,2\n" {
		t.Fatalf("extracted GBK entry mismatch: %q", extracted.String())
	}
	extracted.Reset()
	if _, err := ExtractEntry(context.Background(), file, "zip", "中文包.zip", "路.txt", 10<<20, &extracted); err != nil {
		t.Fatalf("extract GBK 路.txt failed: %v", err)
	}
	if extracted.String() != "GBK 路.txt" {
		t.Fatalf("extracted 路.txt mismatch: %q", extracted.String())
	}
}

func TestArchiveInspectAndExtractAllFormats(t *testing.T) {
	ctx := context.Background()
	gbkName, _ := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("目录/说明.txt"))

	// 1. ZIP & JAR
	zipBytes := buildTestZIP(t, []testArchiveItem{
		{name: "docs", dir: true},
		{name: "docs/说明.md", body: []byte("# 中文说明\n")},
		{name: "docs/empty.txt", body: nil},
		{name: "bin/app.bin", body: []byte{1, 2, 3, 4}},
		{name: "docs/safe-link", symlink: "说明.md"},
	})
	for _, fmtName := range []string{"zip", "jar"} {
		f := tempBytesFile(t, zipBytes)
		var out bytes.Buffer
		if _, err := Render(ctx, f, fmtName, "demo."+fmtName, 0, &out, 10<<20, 4<<20, testClassify); err != nil {
			t.Fatalf("render %s failed: %v", fmtName, err)
		}
		var tree Tree
		if err := json.Unmarshal(out.Bytes(), &tree); err != nil {
			t.Fatal(err)
		}
		md := findNode(tree.Entries, "docs/说明.md")
		if md == nil || !md.Previewable || md.Format != "md" || md.Kind != "text" || md.CompressedSize == nil {
			t.Fatalf("%s md node mismatch: %+v", fmtName, md)
		}
		empty := findNode(tree.Entries, "docs/empty.txt")
		if empty == nil || empty.Previewable || empty.Reason != "empty_file" {
			t.Fatalf("%s empty node mismatch: %+v", fmtName, empty)
		}
		bin := findNode(tree.Entries, "bin/app.bin")
		if bin == nil || bin.Previewable || bin.Reason != "unsupported_format" {
			t.Fatalf("%s bin node mismatch: %+v", fmtName, bin)
		}
		link := findNode(tree.Entries, "docs/safe-link")
		if link == nil || link.Previewable || link.Reason != "symlink" {
			t.Fatalf("%s symlink node mismatch: %+v", fmtName, link)
		}
		var body bytes.Buffer
		if _, err := ExtractEntry(ctx, f, fmtName, "demo."+fmtName, "docs/说明.md", 10<<20, &body); err != nil || body.String() != "# 中文说明\n" {
			t.Fatalf("%s extract failed: %v %q", fmtName, err, body.String())
		}
		if _, err := ExtractEntry(ctx, f, fmtName, "demo."+fmtName, "docs/safe-link", 10<<20, &body); !errors.Is(err, common.ErrArchiveEntryUnsupported) {
			t.Fatalf("%s symlink extract = %v, want common.ErrArchiveEntryUnsupported", fmtName, err)
		}
	}

	// 2. TAR & TGZ
	tarBytes := buildTestTAR(t, []testArchiveItem{
		{name: "./", dir: true},
		{name: "./src/main.go", body: []byte("package main\n")},
		{rawName: gbkName, body: []byte("TAR GBK 内容")},
	})
	tgzBytes := buildTestGzip(t, []byte("bundle.tar"), tarBytes)
	for _, tc := range []struct {
		fmtName string
		data    []byte
	}{{"tar", tarBytes}, {"tgz", tgzBytes}} {
		f := tempBytesFile(t, tc.data)
		var out bytes.Buffer
		if _, err := Render(ctx, f, tc.fmtName, "demo."+tc.fmtName, 0, &out, 10<<20, 4<<20, testClassify); err != nil {
			t.Fatalf("render %s failed: %v", tc.fmtName, err)
		}
		var tree Tree
		if err := json.Unmarshal(out.Bytes(), &tree); err != nil {
			t.Fatal(err)
		}
		if findNode(tree.Entries, "src/main.go") == nil || findNode(tree.Entries, "目录/说明.txt") == nil {
			t.Fatalf("%s missing expected nodes: %s", tc.fmtName, out.String())
		}
		var body bytes.Buffer
		if _, err := ExtractEntry(ctx, f, tc.fmtName, "demo."+tc.fmtName, "目录/说明.txt", 10<<20, &body); err != nil || body.String() != "TAR GBK 内容" {
			t.Fatalf("%s extract failed: %v %q", tc.fmtName, err, body.String())
		}
	}

	// 3. GZ (UTF-8 FNAME, GBK FNAME, and fallback from outer name)
	gzNamed := buildTestGzip(t, []byte("日志/应用.log"), []byte("INFO started\n"))
	gzGBK := buildTestGzip(t, gbkName, []byte("GBK gzip 内容\n"))
	gzUnnamed := buildTestGzip(t, nil, []byte(`{"ok":true}`))
	for _, tc := range []struct {
		outer    string
		data     []byte
		wantPath string
		wantBody string
	}{
		{"archive.gz", gzNamed, "日志/应用.log", "INFO started\n"},
		{"gbk.gz", gzGBK, "目录/说明.txt", "GBK gzip 内容\n"},
		{"config.json.gzip", gzUnnamed, "config.json", `{"ok":true}`},
	} {
		f := tempBytesFile(t, tc.data)
		var out bytes.Buffer
		if _, err := Render(ctx, f, "gz", tc.outer, 0, &out, 10<<20, 4<<20, testClassify); err != nil {
			t.Fatalf("render gz %s failed: %v", tc.outer, err)
		}
		var tree Tree
		if err := json.Unmarshal(out.Bytes(), &tree); err != nil {
			t.Fatal(err)
		}
		node := findNode(tree.Entries, tc.wantPath)
		if node == nil || !node.Previewable || node.CompressedSize == nil {
			t.Fatalf("gz node mismatch for %s: %+v", tc.outer, node)
		}
		var body bytes.Buffer
		if _, err := ExtractEntry(ctx, f, "gz", tc.outer, tc.wantPath, 10<<20, &body); err != nil || body.String() != tc.wantBody {
			t.Fatalf("gz extract %s failed: %v %q", tc.outer, err, body.String())
		}
	}

	// 4. 7Z (pure-Go minimal Copy coder + real LZMA via bsdtar if available)
	sevenZBytes := buildMinimal7Z(t, []struct {
		name string
		body []byte
	}{
		{"文档/介绍.md", []byte("# 7z 中文文档\n")},
		{"数据/指标.csv", []byte("项目,数值\n营收,100\n")},
	}, false)
	f7z := tempBytesFile(t, sevenZBytes)
	var out7z bytes.Buffer
	if _, err := Render(ctx, f7z, "7z", "demo.7z", 0, &out7z, 10<<20, 4<<20, testClassify); err != nil {
		t.Fatalf("render 7z failed: %v", err)
	}
	var tree7z Tree
	if err := json.Unmarshal(out7z.Bytes(), &tree7z); err != nil {
		t.Fatal(err)
	}
	if n := findNode(tree7z.Entries, "数据/指标.csv"); n == nil || !n.Previewable || n.Kind != "spreadsheet" {
		t.Fatalf("7z csv node mismatch: %+v", n)
	}
	var body7z bytes.Buffer
	if _, err := ExtractEntry(ctx, f7z, "7z", "demo.7z", "文档/介绍.md", 10<<20, &body7z); err != nil || body7z.String() != "# 7z 中文文档\n" {
		t.Fatalf("7z extract failed: %v %q", err, body7z.String())
	}

	// Also verify LZMA-compressed 7z created by bsdtar when available.
	if tarBin, err := exec.LookPath("tar"); err == nil {
		tmp := t.TempDir()
		if err := os.MkdirAll(filepath.Join(tmp, "子目录"), 0755); err == nil {
			_ = os.WriteFile(filepath.Join(tmp, "子目录", "说明.txt"), []byte("LZMA 7z 中文内容\n"), 0644)
			outFile := filepath.Join(tmp, "lzma.7z")
			if exec.Command(tarBin, "--format", "7zip", "-cf", outFile, "-C", tmp, "子目录").Run() == nil {
				rawLZMA, err := os.ReadFile(outFile)
				if err == nil && len(rawLZMA) > 0 {
					fl := tempBytesFile(t, rawLZMA)
					var outLZMA bytes.Buffer
					if _, err := Render(ctx, fl, "7z", "lzma.7z", 0, &outLZMA, 10<<20, 4<<20, testClassify); err != nil {
						t.Fatalf("render bsdtar LZMA 7z failed: %v", err)
					}
					var ext bytes.Buffer
					if _, err := ExtractEntry(ctx, fl, "7z", "lzma.7z", "子目录/说明.txt", 10<<20, &ext); err != nil || ext.String() != "LZMA 7z 中文内容\n" {
						t.Fatalf("extract bsdtar LZMA 7z failed: %v %q", err, ext.String())
					}
				}
			}
		}
	}

	// 5. RAR (pure-Go RAR4 Store archive with Chinese GBK + UTF-8 filenames)
	rarBytes := buildMinimalRAR4(t, []struct {
		rawName   []byte
		body      []byte
		dir       bool
		encrypted bool
	}{
		{rawName: []byte("文档"), dir: true},
		{rawName: []byte("文档/摘要.txt"), body: []byte("RAR 中文内容\n")},
		{rawName: gbkName, body: []byte("RAR GBK 文件")},
	}, false)
	fRAR := tempBytesFile(t, rarBytes)
	var outRAR bytes.Buffer
	if _, err := Render(ctx, fRAR, "rar", "demo.rar", 0, &outRAR, 10<<20, 4<<20, testClassify); err != nil {
		t.Fatalf("render rar failed: %v", err)
	}
	var treeRAR Tree
	if err := json.Unmarshal(outRAR.Bytes(), &treeRAR); err != nil {
		t.Fatal(err)
	}
	if n := findNode(treeRAR.Entries, "文档/摘要.txt"); n == nil || !n.Previewable || n.CompressedSize == nil {
		t.Fatalf("rar utf8 node mismatch: %+v", n)
	}
	if n := findNode(treeRAR.Entries, "目录/说明.txt"); n == nil || !n.Previewable {
		t.Fatalf("rar gbk node mismatch: %+v", n)
	}
	var bodyRAR bytes.Buffer
	if _, err := ExtractEntry(ctx, fRAR, "rar", "demo.rar", "目录/说明.txt", 10<<20, &bodyRAR); err != nil || bodyRAR.String() != "RAR GBK 文件" {
		t.Fatalf("rar extract failed: %v %q", err, bodyRAR.String())
	}
}

func TestArchiveSecurityDefenses(t *testing.T) {
	ctx := context.Background()

	// 1. Zip Slip across formats
	slipCases := []struct {
		name   string
		format string
		data   []byte
	}{
		{"zip-dotdot", "zip", buildTestZIP(t, []testArchiveItem{{name: "../evil.txt", body: []byte("x")}})},
		{"zip-abs", "zip", buildTestZIP(t, []testArchiveItem{{name: "/etc/passwd", body: []byte("x")}})},
		{"zip-symlink-escape", "zip", buildTestZIP(t, []testArchiveItem{{name: "a/link", symlink: "../../etc/passwd"}})},
		{"tar-dotdot", "tar", buildTestTAR(t, []testArchiveItem{{name: "sub/../../evil.txt", body: []byte("x")}})},
		{"tar-symlink-abs", "tar", buildTestTAR(t, []testArchiveItem{{name: "link", symlink: "/etc/passwd"}})},
		{"tgz-dotdot", "tgz", buildTestGzip(t, []byte("x.tar"), buildTestTAR(t, []testArchiveItem{{name: "../evil.txt", body: []byte("x")}}))},
		{"gz-header-slip", "gz", buildTestGzip(t, []byte("../../etc/passwd"), []byte("x"))},
		{"7z-dotdot", "7z", buildMinimal7Z(t, []struct {
			name string
			body []byte
		}{{"../evil.txt", []byte("x")}}, false)},
		{"rar-dotdot", "rar", buildMinimalRAR4(t, []struct {
			rawName   []byte
			body      []byte
			dir       bool
			encrypted bool
		}{{rawName: []byte("../evil.txt"), body: []byte("x")}}, false)},
	}
	for _, tc := range slipCases {
		t.Run("slip-"+tc.name, func(t *testing.T) {
			var out bytes.Buffer
			_, err := Render(ctx, tempBytesFile(t, tc.data), tc.format, "evil."+tc.format, 0, &out, 10<<20, 4<<20, testClassify)
			if !errors.Is(err, common.ErrArchiveUnsafePath) {
				t.Fatalf("%s: got %v, want common.ErrArchiveUnsafePath", tc.name, err)
			}
		})
	}

	// 2. Encrypted archives across ZIP (legacy + WinZip AES), 7z, RAR (header + file)
	encCases := []struct {
		name   string
		format string
		data   []byte
	}{
		{"zip-flag", "zip", buildTestZIP(t, []testArchiveItem{{name: "secret.txt", body: []byte("secret"), flags: 0x1}})},
		{"zip-aes", "zip", buildTestZIP(t, []testArchiveItem{{name: "secret.txt", body: []byte("secret"), extra: []byte{0x01, 0x99, 0x07, 0x00, 0x02, 0x00, 'A', 'E', 0x03, 0x08, 0x00}}})},
		{"7z-aes", "7z", buildMinimal7Z(t, []struct {
			name string
			body []byte
		}{{"secret.txt", []byte("0123456789abcdef")}}, true)},
		{"rar-header-enc", "rar", buildMinimalRAR4(t, nil, true)},
		{"rar-file-enc", "rar", buildMinimalRAR4(t, []struct {
			rawName   []byte
			body      []byte
			dir       bool
			encrypted bool
		}{{rawName: []byte("secret.txt"), body: []byte("encrypted"), encrypted: true}}, false)},
	}
	for _, tc := range encCases {
		t.Run("encrypted-"+tc.name, func(t *testing.T) {
			var out bytes.Buffer
			_, err := Render(ctx, tempBytesFile(t, tc.data), tc.format, "enc."+tc.format, 0, &out, 10<<20, 4<<20, testClassify)
			if !errors.Is(err, common.ErrArchiveEncrypted) {
				t.Fatalf("%s: got %v, want common.ErrArchiveEncrypted", tc.name, err)
			}
		})
	}

	// 3. Gzip decompression bomb (4 MiB zeros compresses to ~4 KB -> ratio > 200x)
	t.Run("gzip-bomb", func(t *testing.T) {
		bomb := buildTestGzip(t, []byte("bomb.txt"), make([]byte, 4<<20))
		var out bytes.Buffer
		_, err := Render(ctx, tempBytesFile(t, bomb), "gz", "bomb.txt.gz", 0, &out, 50<<20, 4<<20, testClassify)
		if !errors.Is(err, common.ErrArchiveTooLarge) {
			t.Fatalf("gzip bomb got %v, want common.ErrArchiveTooLarge", err)
		}
	})

	// 4. ZIP entry count limit (> 5000 entries)
	t.Run("zip-too-many-entries", func(t *testing.T) {
		items := make([]testArchiveItem, maxArchiveEntries+1)
		for i := range items {
			items[i] = testArchiveItem{name: fmt.Sprintf("f/%d.txt", i), body: []byte("a")}
		}
		var out bytes.Buffer
		_, err := Render(ctx, tempBytesFile(t, buildTestZIP(t, items)), "zip", "many.zip", 0, &out, 50<<20, 4<<20, testClassify)
		if !errors.Is(err, common.ErrArchiveTooLarge) {
			t.Fatalf("zip entry count bomb got %v, want common.ErrArchiveTooLarge", err)
		}
	})

	// 5. ZIP single-entry limit
	t.Run("zip-entry-too-large", func(t *testing.T) {
		big := buildTestZIP(t, []testArchiveItem{{name: "big.txt", body: bytes.Repeat([]byte("a"), 2048)}})
		var out bytes.Buffer
		_, err := Render(ctx, tempBytesFile(t, big), "zip", "big.zip", 0, &out, 1024, 4<<20, testClassify)
		if !errors.Is(err, common.ErrArchiveTooLarge) {
			t.Fatalf("oversized entry got %v, want common.ErrArchiveTooLarge", err)
		}
	})

	// 6. Nesting depth limit marker in tree & render rejection
	t.Run("nesting-depth", func(t *testing.T) {
		nested := buildTestZIP(t, []testArchiveItem{{name: "inner.zip", body: []byte("PK\x05\x06" + strings.Repeat("\x00", 18))}})
		var out bytes.Buffer
		if _, err := Render(ctx, tempBytesFile(t, nested), "zip", "lvl3.zip", MaxNestingDepth, &out, 10<<20, 4<<20, testClassify); err != nil {
			t.Fatalf("depth %d render failed: %v", MaxNestingDepth, err)
		}
		var tree Tree
		if err := json.Unmarshal(out.Bytes(), &tree); err != nil {
			t.Fatal(err)
		}
		inner := findNode(tree.Entries, "inner.zip")
		if inner == nil || inner.Previewable || inner.Reason != "nesting_limit" {
			t.Fatalf("expected nesting_limit on depth %d inner.zip, got %+v", MaxNestingDepth, inner)
		}
		out.Reset()
		if _, err := Render(ctx, tempBytesFile(t, nested), "zip", "lvl4.zip", MaxNestingDepth+1, &out, 10<<20, 4<<20, testClassify); !errors.Is(err, common.ErrArchiveTooDeep) {
			t.Fatalf("depth %d got %v, want common.ErrArchiveTooDeep", MaxNestingDepth+1, err)
		}
	})

	// 7. 7z LZMA2 oversized dictionary guard
	t.Run("7z-lzma2-huge-dict", func(t *testing.T) {
		if _, err := boundedSevenZipLZMA2([]byte{40}, 1024, []io.ReadCloser{io.NopCloser(bytes.NewReader(nil))}); !errors.Is(err, common.ErrArchiveTooLarge) {
			t.Fatalf("huge lzma2 dict got %v, want common.ErrArchiveTooLarge", err)
		}
		hugeLZMAProps := []byte{0x5d, 0x00, 0x00, 0x00, 0x10} // 256 MiB dict
		if _, err := boundedSevenZipLZMA(hugeLZMAProps, 1024, []io.ReadCloser{io.NopCloser(bytes.NewReader(nil))}); !errors.Is(err, common.ErrArchiveTooLarge) {
			t.Fatalf("huge lzma dict got %v, want common.ErrArchiveTooLarge", err)
		}
	})

	// 8. Disguised non-archive garbage rejected
	for _, fmtName := range []string{"zip", "jar", "tar", "tgz", "gz", "7z", "rar"} {
		var out bytes.Buffer
		if _, err := Render(ctx, tempBytesFile(t, []byte("not a real archive file")), fmtName, "fake."+fmtName, 0, &out, 10<<20, 4<<20, testClassify); err == nil {
			t.Fatalf("fake %s accepted", fmtName)
		}
	}
}
