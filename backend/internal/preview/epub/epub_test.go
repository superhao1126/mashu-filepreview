package epub

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"strings"
	"testing"

	"file-preview/backend/internal/preview/common"
)

func tempBytesFile(t *testing.T, data []byte) *os.File {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "epub-*")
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

func makeZip(t *testing.T, files map[string][]byte) []byte {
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

func TestEPUB2AndEPUB3AndDRMSecurity(t *testing.T) {
	ctx := context.Background()
	coverPNG := samplePNG(t, 40, 60)

	epub3 := makeZip(t, map[string][]byte{
		"mimetype":               []byte("application/epub+zip"),
		"META-INF/container.xml": []byte(`<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`),
		"OEBPS/content.opf": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>麻薯电子书测试</dc:title>
    <dc:creator>麻薯作者</dc:creator>
    <dc:language>zh-CN</dc:language>
  </metadata>
  <manifest>
    <item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>
    <item id="cover" href="images/cover.png" media-type="image/png" properties="cover-image"/>
    <item id="ch1" href="ch1.xhtml" media-type="application/xhtml+xml"/>
    <item id="ch2" href="ch2.xhtml" media-type="application/xhtml+xml"/>
  </manifest>
  <spine><itemref idref="ch1"/><itemref idref="ch2"/></spine>
</package>`),
		"OEBPS/nav.xhtml":        []byte(`<!DOCTYPE html><html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops"><body><nav epub:type="toc"><ol><li><a href="ch1.xhtml">第一章 起步</a></li><li><a href="ch2.xhtml">第二章 深入</a></li></ol></nav></body></html>`),
		"OEBPS/images/cover.png": coverPNG,
		"OEBPS/ch1.xhtml":        []byte(`<!DOCTYPE html><html xmlns="http://www.w3.org/1999/xhtml"><head><title>第一章 起步</title></head><body><h1>第一章 起步</h1><script>alert(1)</script><p>阅读<a href="ch2.xhtml">下一章</a></p><img src="images/cover.png" alt="封面"/></body></html>`),
		"OEBPS/ch2.xhtml":        []byte(`<!DOCTYPE html><html xmlns="http://www.w3.org/1999/xhtml"><body><h1>第二章 深入</h1><p>正文内容。</p></body></html>`),
	})

	var out bytes.Buffer
	if _, err := Render(ctx, tempBytesFile(t, epub3), &out, 8<<20); err != nil {
		t.Fatalf("Render EPUB 3 failed: %v", err)
	}
	var book epubDocument
	if err := json.Unmarshal(out.Bytes(), &book); err != nil {
		t.Fatal(err)
	}
	if book.Title != "麻薯电子书测试" || book.Author != "麻薯作者" || book.CoverImage == "" ||
		len(book.TOC) != 2 || len(book.Chapters) != 2 || book.TOC[1].ChapterIndex != 1 {
		t.Fatalf("unexpected EPUB 3 book: %+v", book)
	}
	if strings.Contains(out.String(), "alert(1)") || !strings.Contains(out.String(), `"#chapter:1"`) {
		t.Fatalf("EPUB 3 sanitization or internal link rewrite failed: %s", out.String())
	}

	epub2 := makeZip(t, map[string][]byte{
		"mimetype":               []byte("application/epub+zip"),
		"META-INF/container.xml": []byte(`<container version="1.0"><rootfiles><rootfile full-path="content.opf"/></rootfiles></container>`),
		"content.opf":            []byte(`<package version="2.0"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>EPUB2 书籍</dc:title></metadata><manifest><item id="ncx" href="toc.ncx" media-type="application/x-dtbncx+xml"/><item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/></manifest><spine toc="ncx"><itemref idref="c1"/></spine></package>`),
		"toc.ncx":                []byte(`<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE ncx PUBLIC "-//NISO//DTD ncx 2005-1//EN" "http://www.daisy.org/z3986/2005/ncx-2005-1.dtd"><ncx><navMap><navPoint id="p1"><navLabel><text>序言</text></navLabel><content src="c1.xhtml"/></navPoint></navMap></ncx>`),
		"c1.xhtml":               []byte(`<html><body><h1>序言</h1><p>EPUB 2 内容</p></body></html>`),
	})
	out.Reset()
	if _, err := Render(ctx, tempBytesFile(t, epub2), &out, 8<<20); err != nil {
		t.Fatalf("Render EPUB 2 failed: %v", err)
	}

	drmEPUB := makeZip(t, map[string][]byte{
		"mimetype":                []byte("application/epub+zip"),
		"META-INF/container.xml":  []byte(`<container version="1.0"><rootfiles><rootfile full-path="content.opf"/></rootfiles></container>`),
		"META-INF/encryption.xml": []byte(`<encryption><EncryptedData><CipherData><CipherReference URI="c1.xhtml"/></CipherData></EncryptedData></encryption>`),
		"content.opf":             []byte(`<package version="3.0"><manifest><item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/></manifest><spine><itemref idref="c1"/></spine></package>`),
		"c1.xhtml":                []byte("encrypted-garbage"),
	})
	if _, err := Render(ctx, tempBytesFile(t, drmEPUB), &bytes.Buffer{}, 4<<20); !errors.Is(err, common.ErrFilePassword) {
		t.Fatalf("DRM EPUB got %v, want ErrFilePassword", err)
	}
}
