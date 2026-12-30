package imaging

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
	"strings"
	"testing"

	"golang.org/x/image/tiff"
)

func tempBytesFile(t *testing.T, data []byte) *os.File {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "img-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	if _, err := file.Write(data); err != nil {
		t.Fatal(err)
	}
	return file
}

func sampleNRGBA(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8((x * 37) % 256),
				G: uint8((y * 53) % 256),
				B: 0x80,
				A: 0xff,
			})
		}
	}
	return img
}

func buildTIFFBytes(t *testing.T, w, h int, comp tiff.CompressionType) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := tiff.Encode(&buf, sampleNRGBA(w, h), &tiff.Options{Compression: comp}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func buildDIBPayload(w, h, bpp int, withANDMask bool, zeroAlpha bool) []byte {
	xorStride := ((w*bpp + 31) / 32) * 4
	andStride := ((w + 31) / 32) * 4
	paletteLen := 0
	if bpp <= 8 {
		paletteLen = (1 << bpp) * 4
	}
	total := 40 + paletteLen + xorStride*h
	if withANDMask {
		total += andStride * h
	}
	buf := make([]byte, total)
	binary.LittleEndian.PutUint32(buf[0:4], 40)
	binary.LittleEndian.PutUint32(buf[4:8], uint32(w))
	binary.LittleEndian.PutUint32(buf[8:12], uint32(h*2))
	binary.LittleEndian.PutUint16(buf[12:14], 1)
	binary.LittleEndian.PutUint16(buf[14:16], uint16(bpp))

	off := 40
	if bpp <= 8 {
		buf[off+2] = 0xff
		buf[off+4+1] = 0xff
		off += paletteLen
	}
	xor := buf[off : off+xorStride*h]
	for y := range h {
		row := xor[(h-1-y)*xorStride : (h-y)*xorStride]
		for x := range w {
			switch bpp {
			case 8:
				row[x] = byte((x + y) % 2)
			case 24:
				row[x*3+0] = 0x20
				row[x*3+1] = 0x80
				row[x*3+2] = 0xe0
			case 32:
				row[x*4+0] = 0x10
				row[x*4+1] = 0x70
				row[x*4+2] = 0xd0
				if !zeroAlpha {
					if x == 0 && y == 0 {
						row[x*4+3] = 0x00
					} else {
						row[x*4+3] = 0xff
					}
				}
			}
		}
	}
	if withANDMask {
		and := buf[off+xorStride*h:]
		and[(h-1)*andStride] = 0x80
	}
	return buf
}

func buildICO(entries ...struct {
	w, h, bpp int
	payload   []byte
}) []byte {
	headerLen := 6 + len(entries)*16
	out := make([]byte, headerLen)
	binary.LittleEndian.PutUint16(out[0:2], 0)
	binary.LittleEndian.PutUint16(out[2:4], 1)
	binary.LittleEndian.PutUint16(out[4:6], uint16(len(entries)))

	offset := headerLen
	for i, e := range entries {
		dir := out[6+i*16 : 6+(i+1)*16]
		if e.w < 256 {
			dir[0] = byte(e.w)
		}
		if e.h < 256 {
			dir[1] = byte(e.h)
		}
		binary.LittleEndian.PutUint16(dir[4:6], 1)
		binary.LittleEndian.PutUint16(dir[6:8], uint16(e.bpp))
		binary.LittleEndian.PutUint32(dir[8:12], uint32(len(e.payload)))
		binary.LittleEndian.PutUint32(dir[12:16], uint32(offset))
		out = append(out, e.payload...)
		offset += len(e.payload)
	}
	return out
}

func buildUncompressedTGA(w, h, bpp int, topOrigin bool, alphaBits byte, fill color.NRGBA) []byte {
	hdr := make([]byte, 18)
	hdr[2] = 2
	binary.LittleEndian.PutUint16(hdr[12:14], uint16(w))
	binary.LittleEndian.PutUint16(hdr[14:16], uint16(h))
	hdr[16] = byte(bpp)
	desc := alphaBits & 0x0f
	if topOrigin {
		desc |= 0x20
	}
	hdr[17] = desc
	var out bytes.Buffer
	out.Write(hdr)
	for range w * h {
		switch bpp {
		case 24:
			out.Write([]byte{fill.B, fill.G, fill.R})
		case 32:
			out.Write([]byte{fill.B, fill.G, fill.R, fill.A})
		}
	}
	return out.Bytes()
}

func buildRLETGA24(w, h int, fill color.NRGBA) []byte {
	hdr := make([]byte, 18)
	hdr[2] = 10
	binary.LittleEndian.PutUint16(hdr[12:14], uint16(w))
	binary.LittleEndian.PutUint16(hdr[14:16], uint16(h))
	hdr[16] = 24
	hdr[17] = 0x20
	var out bytes.Buffer
	out.Write(hdr)
	rem := w * h
	for rem > 0 {
		run := min(rem, 128)
		out.WriteByte(0x80 | byte(run-1))
		out.Write([]byte{fill.B, fill.G, fill.R})
		rem -= run
	}
	return out.Bytes()
}

func buildMultiPageTIFF(t *testing.T, pages []*image.NRGBA) []byte {
	t.Helper()
	var out bytes.Buffer
	out.Write([]byte{'I', 'I', 42, 0})
	out.Write([]byte{0, 0, 0, 0})

	ifdOffsets := make([]uint32, len(pages))
	nextIFDPos := make([]int, len(pages))

	for i, img := range pages {
		w := img.Bounds().Dx()
		h := img.Bounds().Dy()
		stripOff := uint32(out.Len())
		for y := range h {
			for x := range w {
				c := img.NRGBAAt(x, y)
				out.Write([]byte{c.R, c.G, c.B})
			}
		}
		stripLen := uint32(w * h * 3)
		bpsOff := uint32(out.Len())
		_ = binary.Write(&out, binary.LittleEndian, [3]uint16{8, 8, 8})

		ifdOffsets[i] = uint32(out.Len())
		entries := []struct {
			tag, typ uint16
			cnt, val uint32
		}{
			{256, 4, 1, uint32(w)},
			{257, 4, 1, uint32(h)},
			{258, 3, 3, bpsOff},
			{259, 3, 1, 1},
			{262, 3, 1, 2},
			{273, 4, 1, stripOff},
			{277, 3, 1, 3},
			{278, 4, 1, uint32(h)},
			{279, 4, 1, stripLen},
		}
		_ = binary.Write(&out, binary.LittleEndian, uint16(len(entries)))
		for _, e := range entries {
			_ = binary.Write(&out, binary.LittleEndian, e.tag)
			_ = binary.Write(&out, binary.LittleEndian, e.typ)
			_ = binary.Write(&out, binary.LittleEndian, e.cnt)
			_ = binary.Write(&out, binary.LittleEndian, e.val)
		}
		nextIFDPos[i] = out.Len()
		out.Write([]byte{0, 0, 0, 0})
	}

	raw := out.Bytes()
	binary.LittleEndian.PutUint32(raw[4:8], ifdOffsets[0])
	for i := 0; i < len(pages)-1; i++ {
		binary.LittleEndian.PutUint32(raw[nextIFDPos[i]:nextIFDPos[i]+4], ifdOffsets[i+1])
	}
	return raw
}

func TestTIFFRenderAndValidation(t *testing.T) {
	for _, comp := range []tiff.CompressionType{tiff.Uncompressed, tiff.Deflate} {
		raw := buildTIFFBytes(t, 16, 10, comp)
		var out bytes.Buffer
		n, err := Render(t.Context(), tempBytesFile(t, raw), "tif", &out, 1<<20)
		if err != nil {
			t.Fatalf("Render tif (%v) failed: %v", comp, err)
		}
		if int64(out.Len()) != n {
			t.Fatalf("size mismatch: got %d, buf %d", n, out.Len())
		}
		img, err := png.Decode(bytes.NewReader(out.Bytes()))
		if err != nil || img.Bounds().Dx() != 16 || img.Bounds().Dy() != 10 {
			t.Fatalf("unexpected decoded png from tif: %v (%+v)", err, img)
		}
	}

	bomb := make([]byte, 8+2+2*12+4)
	copy(bomb[0:4], []byte{'I', 'I', 42, 0})
	binary.LittleEndian.PutUint32(bomb[4:8], 8)
	binary.LittleEndian.PutUint16(bomb[8:10], 2)
	binary.LittleEndian.PutUint16(bomb[10:12], 256)
	binary.LittleEndian.PutUint16(bomb[12:14], 3)
	binary.LittleEndian.PutUint32(bomb[14:18], 1)
	binary.LittleEndian.PutUint32(bomb[18:22], 6000)
	binary.LittleEndian.PutUint16(bomb[22:24], 257)
	binary.LittleEndian.PutUint16(bomb[24:26], 3)
	binary.LittleEndian.PutUint32(bomb[26:30], 1)
	binary.LittleEndian.PutUint32(bomb[30:34], 5000)
	var out bytes.Buffer
	if _, err := Render(t.Context(), tempBytesFile(t, bomb), "tif", &out, 1<<20); err == nil {
		t.Fatal("oversized tiff accepted")
	}
}

func TestICODecodeRenderAndRejections(t *testing.T) {
	var png64 bytes.Buffer
	if err := png.Encode(&png64, sampleNRGBA(64, 64)); err != nil {
		t.Fatal(err)
	}
	multi := buildICO(
		struct {
			w, h, bpp int
			payload   []byte
		}{16, 16, 8, buildDIBPayload(16, 16, 8, true, false)},
		struct {
			w, h, bpp int
			payload   []byte
		}{64, 64, 32, png64.Bytes()},
	)
	var out bytes.Buffer
	if _, err := Render(t.Context(), tempBytesFile(t, multi), "ico", &out, 1<<20); err != nil {
		t.Fatalf("multi-entry ico failed: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(out.Bytes()))
	if err != nil || img.Bounds().Dx() != 64 || img.Bounds().Dy() != 64 {
		t.Fatalf("expected 64x64 best entry PNG, got %+v (%v)", img, err)
	}

	for _, tc := range []struct {
		name      string
		bpp       int
		zeroAlpha bool
	}{
		{"24bpp", 24, false},
		{"32bpp-andmask", 32, true},
		{"32bpp-alpha", 32, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ico := buildICO(struct {
				w, h, bpp int
				payload   []byte
			}{8, 8, tc.bpp, buildDIBPayload(8, 8, tc.bpp, true, tc.zeroAlpha)})
			var buf bytes.Buffer
			if _, err := Render(t.Context(), tempBytesFile(t, ico), "ico", &buf, 1<<20); err != nil {
				t.Fatalf("render %s ico failed: %v", tc.name, err)
			}
			decoded, err := png.Decode(bytes.NewReader(buf.Bytes()))
			if err != nil {
				t.Fatal(err)
			}
			_, _, _, a0 := decoded.At(0, 0).RGBA()
			_, _, _, a1 := decoded.At(1, 0).RGBA()
			if a0 != 0 || a1 == 0 {
				t.Fatalf("expected (0,0) transparent and (1,0) opaque, got a0=%d a1=%d", a0, a1)
			}
		})
	}

	cur := append([]byte{}, multi...)
	binary.LittleEndian.PutUint16(cur[2:4], 2)
	oversizedDIB := buildDIBPayload(4, 4, 24, true, false)
	binary.LittleEndian.PutUint32(oversizedDIB[4:8], 6000)
	binary.LittleEndian.PutUint32(oversizedDIB[8:12], 10000)
	oversizedICO := buildICO(struct {
		w, h, bpp int
		payload   []byte
	}{0, 0, 24, oversizedDIB})

	for i, bad := range [][]byte{cur, png64.Bytes(), oversizedICO, multi[:10]} {
		var buf bytes.Buffer
		if _, err := Render(t.Context(), tempBytesFile(t, bad), "ico", &buf, 1<<20); err == nil {
			t.Fatalf("invalid ico #%d accepted", i)
		}
	}
}

func TestSVGSecurityAndDimensionValidation(t *testing.T) {
	validSVGs := []string{
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 80 80"><rect width="80" height="80" fill="#fff"/></svg>`,
		"\xef\xbb\xbf" + `<?xml version="1.0" encoding="UTF-8"?><svg xmlns="http://www.w3.org/2000/svg" width="120px" height="80pt" viewBox="0,0,120,80"><defs><linearGradient id="g"><stop offset="0%" stop-color="#000"/></linearGradient></defs><style>.a{fill:url(#g);}</style><rect id="r" class="a" width="40" height="40"/><use href="#r" x="40"/><a href="https://example.com"><text x="10" y="20">hi</text></a></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svg" width="100%" height="100%" viewBox="0 0 200 100"><image href="data:image/png;base64,iVBORw0KGgo=" width="10" height="10"/></svg>`,
	}
	for i, raw := range validSVGs {
		var out bytes.Buffer
		n, err := Render(context.Background(), tempBytesFile(t, []byte(raw)), "svg", &out, 1<<20)
		if err != nil {
			t.Fatalf("valid svg #%d rejected: %v", i, err)
		}
		if int64(out.Len()) != n {
			t.Fatalf("size mismatch: %d vs %d", n, out.Len())
		}
		if err := ValidateSVG(context.Background(), tempBytesFile(t, out.Bytes())); err != nil {
			t.Fatalf("rendered svg #%d failed ValidateSVG: %v", i, err)
		}
	}

	unsafeSVGs := []struct {
		name string
		body string
	}{
		{"script-tag", `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`},
		{"onload-attr", `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"><rect width="10" height="10"/></svg>`},
		{"onclick-upper", `<svg xmlns="http://www.w3.org/2000/svg"><rect ONCLICK="alert(1)" width="10" height="10"/></svg>`},
		{"foreignobject-html", `<svg xmlns="http://www.w3.org/2000/svg"><foreignObject><body xmlns="http://www.w3.org/1999/xhtml"><script>alert(1)</script></body></foreignObject></svg>`},
		{"xxe-doctype", `<!DOCTYPE svg [<!ENTITY xxe SYSTEM "file:///etc/passwd">]><svg xmlns="http://www.w3.org/2000/svg"><text>&xxe;</text></svg>`},
		{"external-dtd", `<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd"><svg xmlns="http://www.w3.org/2000/svg"/>`},
		{"xml-stylesheet", `<?xml-stylesheet type="text/xsl" href="data:text/xsl,<xsl:stylesheet/>"?><svg xmlns="http://www.w3.org/2000/svg"/>`},
		{"javascript-href", `<svg xmlns="http://www.w3.org/2000/svg"><a href="&#x6a;avascript:alert(1)"><rect width="10" height="10"/></a></svg>`},
		{"xlink-javascript", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"><a xlink:href="  java&#x09;script:alert(1)"><rect width="10" height="10"/></a></svg>`},
		{"data-svg-image", `<svg xmlns="http://www.w3.org/2000/svg"><image href="data:image/svg+xml,<svg onload=alert(1)/>" width="10" height="10"/></svg>`},
		{"external-use", `<svg xmlns="http://www.w3.org/2000/svg"><use href="https://evil.example/a.svg#x"/></svg>`},
		{"smil-on-attr", `<svg xmlns="http://www.w3.org/2000/svg"><set attributeName="onmouseover" to="alert(1)"/></svg>`},
		{"smil-href", `<svg xmlns="http://www.w3.org/2000/svg"><animate attributeName="href" to="javascript:alert(1)"/></svg>`},
		{"css-import", `<svg xmlns="http://www.w3.org/2000/svg"><style>@import url(https://evil.example/a.css);</style></svg>`},
		{"css-external-url", `<svg xmlns="http://www.w3.org/2000/svg"><style>.a{fill:url(https://evil.example/x.png);}</style></svg>`},
		{"css-escape-bypass", `<svg xmlns="http://www.w3.org/2000/svg"><rect style="background:url(java\73cript:alert(1))" width="10" height="10"/></svg>`},
		{"missing-svg-xmlns", `<svg viewBox="0 0 10 10"><rect width="10" height="10"/></svg>`},
		{"html-root", `<html xmlns="http://www.w3.org/1999/xhtml"><body>not svg</body></html>`},
		{"trailing-element", `<svg xmlns="http://www.w3.org/2000/svg"/><script>alert(1)</script>`},
		{"oversized-px", `<svg xmlns="http://www.w3.org/2000/svg" width="6000" height="5000"/>`},
		{"oversized-inches", `<svg xmlns="http://www.w3.org/2000/svg" width="100in" height="100in"/>`},
		{"oversized-viewbox", `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 6000 5000"/>`},
		{"negative-width", `<svg xmlns="http://www.w3.org/2000/svg" width="-10" height="10"/>`},
		{"invalid-xml", `<svg xmlns="http://www.w3.org/2000/svg"><rect></svg>`},
	}
	for _, tc := range unsafeSVGs {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if _, err := Render(context.Background(), tempBytesFile(t, []byte(tc.body)), "svg", &out, 1<<20); err == nil {
				t.Fatalf("unsafe/invalid svg %q was accepted", tc.name)
			}
			if err := ValidateSVG(context.Background(), tempBytesFile(t, []byte(tc.body))); err == nil {
				t.Fatalf("unsafe/invalid svg %q passed ValidateSVG", tc.name)
			}
		})
	}
	if _, err := Render(context.Background(), tempBytesFile(t, []byte(strings.TrimSpace(validSVGs[0]))), "svg", &bytes.Buffer{}, 10); err == nil {
		t.Fatal("oversize svg artifact accepted beyond maxBytes")
	}
}

func TestTGADecodeAndValidation(t *testing.T) {
	green := color.NRGBA{R: 0x33, G: 0x84, B: 0x63, A: 0xff}
	zeroAlpha := color.NRGBA{R: 0x10, G: 0x20, B: 0x30, A: 0x00}
	for _, tc := range []struct {
		name string
		data []byte
		want color.NRGBA
	}{
		{"24bit-bottom", buildUncompressedTGA(10, 6, 24, false, 0, green), green},
		{"32bit-top-alpha", buildUncompressedTGA(8, 8, 32, true, 8, color.NRGBA{R: 0x11, G: 0x22, B: 0x33, A: 0x80}), color.NRGBA{R: 0x11, G: 0x22, B: 0x33, A: 0x80}},
		{"32bit-zero-alpha-opaque", buildUncompressedTGA(4, 4, 32, true, 0, zeroAlpha), color.NRGBA{R: 0x10, G: 0x20, B: 0x30, A: 0xff}},
		{"rle-24bit", buildRLETGA24(16, 8, green), green},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if _, err := Render(context.Background(), tempBytesFile(t, tc.data), "tga", &out, 1<<20); err != nil {
				t.Fatalf("render tga %s failed: %v", tc.name, err)
			}
			img, err := png.Decode(bytes.NewReader(out.Bytes()))
			if err != nil {
				t.Fatal(err)
			}
			got := color.NRGBAModel.Convert(img.At(0, 0)).(color.NRGBA)
			if got != tc.want {
				t.Fatalf("pixel mismatch: got %+v, want %+v", got, tc.want)
			}
		})
	}

	bomb := make([]byte, 18)
	bomb[2] = 2
	binary.LittleEndian.PutUint16(bomb[12:14], 6000)
	binary.LittleEndian.PutUint16(bomb[14:16], 5000)
	bomb[16] = 24
	for i, bad := range [][]byte{bomb, bomb[:10], []byte("not tga")} {
		var out bytes.Buffer
		if _, err := Render(context.Background(), tempBytesFile(t, bad), "tga", &out, 1<<20); err == nil {
			t.Fatalf("invalid tga #%d accepted", i)
		}
	}
}

func TestMultiPageTIFFRenderingAndCycleRejection(t *testing.T) {
	solid := func(w, h int, c color.NRGBA) *image.NRGBA {
		img := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := range h {
			for x := range w {
				img.SetNRGBA(x, y, c)
			}
		}
		return img
	}
	c1 := color.NRGBA{R: 0xe0, G: 0x20, B: 0x20, A: 0xff}
	c2 := color.NRGBA{R: 0x20, G: 0xc0, B: 0x40, A: 0xff}
	c3 := color.NRGBA{R: 0x20, G: 0x50, B: 0xe0, A: 0xff}
	multi := buildMultiPageTIFF(t, []*image.NRGBA{solid(12, 8, c1), solid(16, 10, c2), solid(10, 10, c3)})
	file := tempBytesFile(t, multi)

	if pages := CountTIFFPages(file); pages != 3 {
		t.Fatalf("CountTIFFPages = %d, want 3", pages)
	}
	var out bytes.Buffer
	if _, err := RenderMultiPageTIFF(context.Background(), file, &out, 4<<20); err != nil {
		t.Fatalf("RenderMultiPageTIFF failed: %v", err)
	}
	var artifact imagePagesArtifact
	if err := json.Unmarshal(out.Bytes(), &artifact); err != nil {
		t.Fatal(err)
	}
	if len(artifact.Pages) != 3 {
		t.Fatalf("got %d pages, want 3", len(artifact.Pages))
	}
	wants := []struct {
		w, h int
		c    color.NRGBA
	}{{12, 8, c1}, {16, 10, c2}, {10, 10, c3}}
	for i, w := range wants {
		p := artifact.Pages[i]
		if p.Width != w.w || p.Height != w.h || p.MIME != "image/png" {
			t.Fatalf("page %d metadata mismatch: %+v", i, p)
		}
		pngBytes, err := base64.StdEncoding.DecodeString(p.Data)
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(pngBytes))
		if err != nil {
			t.Fatal(err)
		}
		got := color.NRGBAModel.Convert(img.At(0, 0)).(color.NRGBA)
		if got != w.c {
			t.Fatalf("page %d pixel mismatch: got %+v, want %+v", i, got, w.c)
		}
	}

	var singleBuf bytes.Buffer
	if err := tiff.Encode(&singleBuf, solid(8, 8, c1), nil); err != nil {
		t.Fatal(err)
	}
	if pages := CountTIFFPages(tempBytesFile(t, singleBuf.Bytes())); pages != 1 {
		t.Fatalf("single TIFF count = %d, want 1", pages)
	}

	cyclic := make([]byte, 8+2+4)
	copy(cyclic[0:4], []byte{'I', 'I', 42, 0})
	binary.LittleEndian.PutUint32(cyclic[4:8], 8)
	binary.LittleEndian.PutUint16(cyclic[8:10], 0)
	binary.LittleEndian.PutUint32(cyclic[10:14], 8)
	if _, _, err := tiffPageOffsets(tempBytesFile(t, cyclic)); err == nil {
		t.Fatal("cyclic TIFF IFD chain accepted")
	}
}
