package ofd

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
	"testing"

	"file-preview/backend/internal/preview/common"
)

func tempBytesFile(t *testing.T, data []byte) *os.File {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "ofd-*")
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

func TestOFDParseTemplatesStampsAndSecurity(t *testing.T) {
	ctx := context.Background()
	pngImg := samplePNG(t, 24, 24)
	stampPNG := samplePNG(t, 32, 32)
	fakeSES := append([]byte{0x30, 0x82, 0x01, 0x00}, stampPNG...)

	ofdBytes := makeZip(t, map[string][]byte{
		"OFD.xml": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<ofd:OFD xmlns:ofd="http://www.ofdspec.org/2016" Version="1.1">
  <ofd:DocBody>
    <ofd:DocInfo>
      <ofd:DocID>doc-001</ofd:DocID>
      <ofd:Title>电子发票测试</ofd:Title>
      <ofd:Author>测试单位</ofd:Author>
    </ofd:DocInfo>
    <ofd:DocRoot>Doc_0/Document.xml</ofd:DocRoot>
    <ofd:Signatures>Doc_0/Signs/Signatures.xml</ofd:Signatures>
  </ofd:DocBody>
</ofd:OFD>`),
		"Doc_0/Document.xml": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<ofd:Document xmlns:ofd="http://www.ofdspec.org/2016">
  <ofd:CommonData>
    <ofd:PageArea><ofd:PhysicalBox>0 0 210 140</ofd:PhysicalBox></ofd:PageArea>
    <ofd:PublicRes>PublicRes.xml</ofd:PublicRes>
    <ofd:TemplatePage ID="10" BaseLoc="Templates/Tpl_0/Content.xml" ZOrder="Background"/>
  </ofd:CommonData>
  <ofd:Pages>
    <ofd:Page ID="1" BaseLoc="Pages/Page_0/Content.xml"/>
    <ofd:Page ID="2" BaseLoc="Pages/Page_1/Content.xml"/>
  </ofd:Pages>
</ofd:Document>`),
		"Doc_0/PublicRes.xml": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<ofd:Res xmlns:ofd="http://www.ofdspec.org/2016" BaseLoc="Res">
  <ofd:Fonts><ofd:Font ID="1" FontName="SimSun" FamilyName="宋体"/></ofd:Fonts>
  <ofd:MultiMedias><ofd:MultiMedia ID="2" Type="Image" Format="PNG"><ofd:MediaFile>logo.png</ofd:MediaFile></ofd:MultiMedia></ofd:MultiMedias>
</ofd:Res>`),
		"Doc_0/Res/logo.png": pngImg,
		"Doc_0/Templates/Tpl_0/Content.xml": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<ofd:Page xmlns:ofd="http://www.ofdspec.org/2016">
  <ofd:Content><ofd:Layer ID="1">
    <ofd:PathObject ID="2" Boundary="10 10 190 120" Stroke="true" LineWidth="0.5">
      <ofd:StrokeColor Value="180 60 40"/>
      <ofd:AbbreviatedData>M 0 0 L 190 0 L 190 120 L 0 120 C</ofd:AbbreviatedData>
    </ofd:PathObject>
  </ofd:Layer></ofd:Content>
</ofd:Page>`),
		"Doc_0/Pages/Page_0/Content.xml": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<ofd:Page xmlns:ofd="http://www.ofdspec.org/2016">
  <ofd:Template TemplateID="10" ZOrder="Background"/>
  <ofd:Content><ofd:Layer ID="3">
    <ofd:TextObject ID="4" Boundary="20 20 120 12" Font="1" Size="5" Weight="700">
      <ofd:FillColor Value="180 40 30"/>
      <ofd:TextCode X="0" Y="5" DeltaX="g 4 5.5">增值税电子发票</ofd:TextCode>
    </ofd:TextObject>
    <ofd:ImageObject ID="5" Boundary="165 15 20 20" ResourceID="2"/>
  </ofd:Layer></ofd:Content>
</ofd:Page>`),
		"Doc_0/Pages/Page_1/Content.xml": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<ofd:Page xmlns:ofd="http://www.ofdspec.org/2016">
  <ofd:Area><ofd:PhysicalBox>0 0 210 297</ofd:PhysicalBox></ofd:Area>
  <ofd:Content><ofd:Layer ID="6">
    <ofd:TextObject ID="7" Boundary="20 25 100 10" Font="1" Size="4">
      <ofd:TextCode X="0" Y="4">第二页明细</ofd:TextCode>
    </ofd:TextObject>
  </ofd:Layer></ofd:Content>
</ofd:Page>`),
		"Doc_0/Signs/Signatures.xml": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<ofd:Signatures xmlns:ofd="http://www.ofdspec.org/2016">
  <ofd:Signature ID="s1" BaseLoc="Sign_0/Signature.xml"/>
</ofd:Signatures>`),
		"Doc_0/Signs/Sign_0/Signature.xml": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<ofd:Signature xmlns:ofd="http://www.ofdspec.org/2016">
  <ofd:SignedInfo><ofd:StampAnnot ID="sa1" PageRef="1" Boundary="140 90 36 36"/></ofd:SignedInfo>
  <ofd:SignedValue>SignedValue.dat</ofd:SignedValue>
</ofd:Signature>`),
		"Doc_0/Signs/Sign_0/SignedValue.dat": fakeSES,
	})

	var out bytes.Buffer
	if _, err := Render(ctx, tempBytesFile(t, ofdBytes), &out, 8<<20); err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	var doc ofdDocument
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Title != "电子发票测试" || !doc.HasSignatures || doc.SignatureCount != 1 || len(doc.Pages) != 2 {
		t.Fatalf("unexpected OFD metadata/pages: %+v", doc)
	}
	if len(doc.Pages[0].Items) != 4 || len(doc.Images) != 2 {
		t.Fatalf("unexpected OFD page 1 items=%d images=%d", len(doc.Pages[0].Items), len(doc.Images))
	}
	if doc.Pages[0].WidthMM != 210 || doc.Pages[0].HeightMM != 140 || doc.Pages[1].HeightMM != 297 {
		t.Fatalf("OFD page dimensions mismatch: p1=%vx%v p2=%vx%v", doc.Pages[0].WidthMM, doc.Pages[0].HeightMM, doc.Pages[1].WidthMM, doc.Pages[1].HeightMM)
	}

	xxeOFD := makeZip(t, map[string][]byte{
		"OFD.xml": []byte(`<!DOCTYPE ofd [<!ENTITY xxe SYSTEM "file:///etc/passwd">]><ofd:OFD/>`),
	})
	if _, err := Render(ctx, tempBytesFile(t, xxeOFD), &bytes.Buffer{}, 4<<20); err == nil {
		t.Fatal("XXE OFD accepted")
	}

	slipOFD := makeZip(t, map[string][]byte{"../evil.xml": []byte("<x/>")})
	if _, err := Render(ctx, tempBytesFile(t, slipOFD), &bytes.Buffer{}, 4<<20); !errors.Is(err, common.ErrArchiveUnsafePath) {
		t.Fatalf("Zip Slip OFD got %v, want ErrArchiveUnsafePath", err)
	}
}
