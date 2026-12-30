package cad

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func writeTempFile(t *testing.T, name string, data []byte) *os.File {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestRenderDXFComprehensiveEntitiesBlocksAndText(t *testing.T) {
	dxf := strings.Join([]string{
		"0", "SECTION",
		"2", "HEADER",
		"9", "$ACADVER", "1", "AC1032",
		"9", "$DWGCODEPAGE", "3", "ANSI_936",
		"9", "$INSUNITS", "70", "4",
		"0", "ENDSEC",
		"0", "SECTION",
		"2", "TABLES",
		"0", "TABLE", "2", "LAYER",
		"0", "LAYER", "2", "WALL", "62", "1", "70", "0",
		"0", "LAYER", "2", "HIDDEN", "62", "-3", "70", "0",
		"0", "ENDTAB",
		"0", "ENDSEC",
		"0", "SECTION",
		"2", "BLOCKS",
		"0", "BLOCK", "2", "DOOR", "10", "0", "20", "0",
		"0", "LINE", "8", "0", "10", "0", "20", "0", "11", "10", "21", "0",
		"0", "ARC", "8", "0", "10", "0", "20", "0", "40", "10", "50", "0", "51", "90",
		"0", "ENDBLK",
		"0", "ENDSEC",
		"0", "SECTION",
		"2", "ENTITIES",
		// Line
		"0", "LINE", "8", "WALL", "10", "0", "20", "0", "11", "100", "21", "0",
		// Closed LWPOLYLINE with arc bulge
		"0", "LWPOLYLINE", "8", "WALL", "70", "1",
		"10", "0", "20", "0", "42", "0",
		"10", "100", "20", "0", "42", "0.5",
		"10", "100", "20", "50", "42", "0",
		// Circle + Ellipse + Spline + Solid + Point
		"0", "CIRCLE", "8", "WALL", "10", "50", "20", "25", "40", "10",
		"0", "ELLIPSE", "8", "WALL", "10", "50", "20", "25", "11", "15", "21", "0", "40", "0.5", "41", "0", "42", "6.2831853",
		"0", "SPLINE", "8", "WALL", "70", "0", "71", "2",
		"40", "0", "40", "0", "40", "0", "40", "1", "40", "1", "40", "1",
		"10", "0", "20", "10", "10", "50", "20", "60", "10", "100", "20", "10",
		"0", "SOLID", "8", "HIDDEN", "10", "0", "20", "0", "11", "5", "21", "0", "12", "0", "22", "5", "13", "5", "23", "5",
		"0", "POINT", "8", "WALL", "10", "20", "20", "20",
		// MTEXT with AutoCAD formatting codes
		"0", "MTEXT", "8", "WALL", "10", "10", "20", "30", "40", "5", "71", "2",
		"1", `{\fSimSun|b0;会议室\P%%c1200 %%p5 45%%d}`,
		// Block INSERT with 2x1 array + rotation
		"0", "INSERT", "8", "WALL", "2", "DOOR", "10", "20", "20", "0", "41", "1", "42", "1", "50", "90", "70", "2", "44", "30",
		"0", "ENDSEC",
		"0", "EOF",
	}, "\r\n")

	f := writeTempFile(t, "plan.dxf", []byte(dxf))
	var out bytes.Buffer
	size, err := RenderDXF(context.Background(), f, &out, 16<<20)
	if err != nil {
		t.Fatalf("RenderDXF failed: %v", err)
	}
	if size <= 0 {
		t.Fatalf("expected positive artifact size, got %d", size)
	}

	var drawing Drawing
	if err := json.Unmarshal(out.Bytes(), &drawing); err != nil {
		t.Fatalf("invalid JSON artifact: %v", err)
	}
	if drawing.Version != "AutoCAD 2018" || drawing.Units != "mm" {
		t.Fatalf("unexpected header metadata: version=%q units=%q", drawing.Version, drawing.Units)
	}
	if len(drawing.Layers) < 3 {
		t.Fatalf("expected >= 3 layers (0, WALL, HIDDEN), got %+v", drawing.Layers)
	}
	var wallLayer, hiddenLayer *Layer
	for i := range drawing.Layers {
		switch drawing.Layers[i].Name {
		case "WALL":
			wallLayer = &drawing.Layers[i]
		case "HIDDEN":
			hiddenLayer = &drawing.Layers[i]
		}
	}
	if wallLayer == nil || !wallLayer.Visible || wallLayer.Color != "#ff0000" {
		t.Fatalf("unexpected WALL layer: %+v", wallLayer)
	}
	if hiddenLayer == nil || hiddenLayer.Visible {
		t.Fatalf("expected HIDDEN layer to be invisible, got %+v", hiddenLayer)
	}

	foundText := false
	foundArcFromBlock := 0
	for _, e := range drawing.Entities {
		if e.Type == "T" {
			foundText = true
			if e.Txt != "会议室\nØ1200 ±5 45°" {
				t.Fatalf("unexpected cleaned MTEXT: %q", e.Txt)
			}
			if e.Align != 1 {
				t.Fatalf("expected centered alignment (1), got %d", e.Align)
			}
		}
		if e.Type == "A" {
			foundArcFromBlock++
		}
	}
	if !foundText {
		t.Fatal("expected cleaned MTEXT entity")
	}
	if foundArcFromBlock != 2 {
		t.Fatalf("expected 2 expanded ARC entities from 2-column block INSERT, got %d", foundArcFromBlock)
	}
}

func TestRenderDXFGBKChineseDecoding(t *testing.T) {
	gbkText, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("结构施工图-梁板配筋"))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	buf.WriteString("0\nSECTION\n2\nHEADER\n9\n$DWGCODEPAGE\n3\nANSI_936\n0\nENDSEC\n")
	buf.WriteString("0\nSECTION\n2\nENTITIES\n0\nTEXT\n8\n0\n10\n0\n20\n0\n40\n3\n1\n")
	buf.Write(gbkText)
	buf.WriteString("\n0\nENDSEC\n0\nEOF\n")

	f := writeTempFile(t, "gbk.dxf", buf.Bytes())
	var out bytes.Buffer
	if _, err := RenderDXF(context.Background(), f, &out, 4<<20); err != nil {
		t.Fatalf("RenderDXF GBK failed: %v", err)
	}
	var drawing Drawing
	if err := json.Unmarshal(out.Bytes(), &drawing); err != nil {
		t.Fatal(err)
	}
	if len(drawing.Entities) != 1 || drawing.Entities[0].Txt != "结构施工图-梁板配筋" {
		t.Fatalf("expected GBK decoded Chinese text, got %+v", drawing.Entities)
	}
}

func TestRenderDXFRecursiveBlockProtection(t *testing.T) {
	dxf := strings.Join([]string{
		"0", "SECTION", "2", "BLOCKS",
		"0", "BLOCK", "2", "LOOP", "10", "0", "20", "0",
		"0", "LINE", "8", "0", "10", "0", "20", "0", "11", "1", "21", "1",
		"0", "INSERT", "8", "0", "2", "LOOP", "10", "1", "20", "0",
		"0", "INSERT", "8", "0", "2", "LOOP", "10", "0", "20", "1",
		"0", "ENDBLK",
		"0", "ENDSEC",
		"0", "SECTION", "2", "ENTITIES",
		"0", "INSERT", "8", "0", "2", "LOOP", "10", "0", "20", "0",
		"0", "ENDSEC", "0", "EOF",
	}, "\n")
	f := writeTempFile(t, "bomb.dxf", []byte(dxf))
	var out bytes.Buffer
	if _, err := RenderDXF(context.Background(), f, &out, 16<<20); err != nil {
		t.Fatalf("recursive block should terminate safely, got %v", err)
	}
	var drawing Drawing
	if err := json.Unmarshal(out.Bytes(), &drawing); err != nil {
		t.Fatal(err)
	}
	if drawing.EntityCount <= 0 || drawing.EntityCount > maxOutputEntities {
		t.Fatalf("unexpected entity count %d", drawing.EntityCount)
	}
}

func TestRenderDXFRejectsBinaryAndInvalidInput(t *testing.T) {
	binDXF := writeTempFile(t, "bin.dxf", []byte("AutoCAD Binary DXF\r\n\x1a\x00rest"))
	var out bytes.Buffer
	if _, err := RenderDXF(context.Background(), binDXF, &out, 4<<20); err == nil {
		t.Fatal("expected binary DXF to be rejected")
	}

	fake := writeTempFile(t, "fake.dxf", []byte("<html><body>not a dxf</body></html>"))
	out.Reset()
	if _, err := RenderDXF(context.Background(), fake, &out, 4<<20); err == nil {
		t.Fatal("expected HTML disguised as DXF to be rejected")
	}
}

func TestValidateDWG(t *testing.T) {
	valid := make([]byte, 64)
	copy(valid, "AC1032")
	fValid := writeTempFile(t, "ok.dwg", valid)
	sig, err := ValidateDWG(fValid)
	if err != nil || sig != "AC1032" {
		t.Fatalf("expected valid AC1032 DWG, got sig=%q err=%v", sig, err)
	}

	fBad := writeTempFile(t, "bad.dwg", []byte("NOT_A_DWG_FILE_AT_ALL_00000000000000000000"))
	if _, err := ValidateDWG(fBad); err == nil {
		t.Fatal("expected invalid DWG header to fail")
	}

	fShort := writeTempFile(t, "short.dwg", []byte("AC1032"))
	if _, err := ValidateDWG(fShort); err == nil {
		t.Fatal("expected truncated DWG to fail")
	}
}
