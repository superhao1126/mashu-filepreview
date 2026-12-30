package preview

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/richardlehane/mscfb"
	"github.com/xuri/excelize/v2"
)

func legacyFixture(t *testing.T, ext string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "legacy", "sample."+ext))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func legacyInput(t *testing.T, data []byte) *os.File {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "legacy-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	if _, err := file.Write(data); err != nil {
		t.Fatal(err)
	}
	return file
}

func buildOOXMLTestZip(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func buildODFTemplateZip(t *testing.T, odfType string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w1, err := zw.Create("mimetype")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(w1, "application/vnd.oasis.opendocument."+odfType)
	w2, err := zw.Create("content.xml")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(w2, "<office:document-content/>")
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func buildMinimalPlaceableWMF() []byte {
	buf := make([]byte, 46)
	binary.LittleEndian.PutUint32(buf[0:4], 0x9ac6cdd7)
	binary.LittleEndian.PutUint16(buf[10:12], 100)
	binary.LittleEndian.PutUint16(buf[12:14], 100)
	binary.LittleEndian.PutUint16(buf[14:16], 1440)
	var checksum uint16
	for i := range 10 {
		checksum ^= binary.LittleEndian.Uint16(buf[i*2 : i*2+2])
	}
	binary.LittleEndian.PutUint16(buf[20:22], checksum)

	binary.LittleEndian.PutUint16(buf[22:24], 1)
	binary.LittleEndian.PutUint16(buf[24:26], 9)
	binary.LittleEndian.PutUint16(buf[26:28], 0x300)
	binary.LittleEndian.PutUint32(buf[28:32], 12)
	binary.LittleEndian.PutUint32(buf[40:44], 3)
	return buf
}

func buildMinimalEMF() []byte {
	buf := make([]byte, 108)
	binary.LittleEndian.PutUint32(buf[0:4], 1)
	binary.LittleEndian.PutUint32(buf[4:8], 88)
	binary.LittleEndian.PutUint32(buf[40:44], 0x464d4520)
	binary.LittleEndian.PutUint32(buf[44:48], 0x10000)
	binary.LittleEndian.PutUint32(buf[48:52], 108)
	binary.LittleEndian.PutUint32(buf[52:56], 2)
	binary.LittleEndian.PutUint32(buf[88:92], 14)
	binary.LittleEndian.PutUint32(buf[92:96], 20)
	binary.LittleEndian.PutUint32(buf[104:108], 20)
	return buf
}

func TestLegacyOfficeValidation(t *testing.T) {
	for _, ext := range []string{"doc", "xls", "ppt"} {
		t.Run(ext, func(t *testing.T) {
			data := legacyFixture(t, ext)
			if err := validateOffice(legacyInput(t, data), ext); err != nil {
				t.Fatalf("valid %s rejected: %v", ext, err)
			}
			for _, other := range []string{"doc", "xls", "ppt"} {
				if other != ext {
					if err := validateOffice(legacyInput(t, data), other); err == nil {
						t.Fatalf("%s renamed to %s was accepted", ext, other)
					}
				}
			}
			for _, invalid := range [][]byte{[]byte("renamed text"), []byte("<html><body>doc</body></html>"), data[:8], data[:512], data[:len(data)/2]} {
				if err := validateOffice(legacyInput(t, invalid), ext); err == nil {
					t.Fatalf("invalid/truncated %s accepted (%d bytes)", ext, len(invalid))
				}
			}
		})
	}
}

func TestRTFSavedAsDocValidation(t *testing.T) {
	rtf := []byte(`{\rtf1\ansi\deff0 hello}`)
	if err := validateOffice(legacyInput(t, rtf), "doc"); err != nil {
		t.Fatalf("RTF saved as .doc rejected: %v", err)
	}
	if err := validateOffice(legacyInput(t, rtf), "rtf"); err != nil {
		t.Fatalf("valid .rtf rejected: %v", err)
	}
	for _, ext := range []string{"xls", "ppt"} {
		if err := validateOffice(legacyInput(t, rtf), ext); err == nil {
			t.Fatalf("RTF renamed to .%s was accepted", ext)
		}
	}
}

func TestLegacyOfficePasswordEncryptionIsRejected(t *testing.T) {
	for _, ext := range []string{"doc", "xls", "ppt"} {
		t.Run(ext, func(t *testing.T) {
			file := legacyInput(t, legacyFixture(t, ext))
			container, err := mscfb.New(file)
			if err != nil {
				t.Fatal(err)
			}
			for _, stream := range container.File {
				if len(stream.Path) != 0 {
					continue
				}
				switch {
				case ext == "doc" && stream.Name == "WordDocument":
					var flags [2]byte
					if _, err := stream.ReadAt(flags[:], 10); err != nil {
						t.Fatal(err)
					}
					binary.LittleEndian.PutUint16(flags[:], binary.LittleEndian.Uint16(flags[:])|0x0100)
					if _, err := stream.WriteAt(flags[:], 10); err != nil {
						t.Fatal(err)
					}
				case ext == "xls" && stream.Name == "Workbook":
					var bof [4]byte
					if _, err := stream.ReadAt(bof[:], 0); err != nil {
						t.Fatal(err)
					}
					offset := int64(4 + binary.LittleEndian.Uint16(bof[2:]))
					if _, err := stream.WriteAt([]byte{0x2f, 0}, offset); err != nil {
						t.Fatal(err)
					}
				case ext == "ppt" && stream.Name == "Current User":
					var token [4]byte
					binary.LittleEndian.PutUint32(token[:], 0xf3d1c4df)
					if _, err := stream.WriteAt(token[:], 12); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := validateOffice(file, ext); !errors.Is(err, ErrFilePassword) {
				t.Fatalf("encrypted %s: got %v, want password error", ext, err)
			}
		})
	}
}

func TestWPSAndExtendedOfficeFormatsMetadata(t *testing.T) {
	for _, ext := range []string{"dot", "wps", "wpt", "et", "dps", "docm", "xlsm", "pptm", "dotx", "xltx"} {
		got, ok := FormatOf("report." + strings.ToUpper(ext))
		if !ok || got != ext {
			t.Fatalf("FormatOf(%q) = (%q, %v)", ext, got, ok)
		}
		job := Job{Name: "测试." + ext, Format: ext}
		if job.Kind() != "pdf" {
			t.Fatalf("%s Kind() = %q, want pdf", ext, job.Kind())
		}
		if job.ContentType() != "application/pdf" {
			t.Fatalf("%s ContentType() = %q", ext, job.ContentType())
		}
		if job.ArtifactName() != "测试.pdf" {
			t.Fatalf("%s ArtifactName() = %q", ext, job.ArtifactName())
		}
	}
}

func TestWPSValidationVariants(t *testing.T) {
	wordOLE := legacyFixture(t, "doc")
	xlsOLE := legacyFixture(t, "xls")
	pptOLE := legacyFixture(t, "ppt")
	wordZip := buildOOXMLTestZip(t, map[string]string{"[Content_Types].xml": "<Types/>", "word/document.xml": "<w:document/>"})
	xlsZip := buildOOXMLTestZip(t, map[string]string{"[Content_Types].xml": "<Types/>", "xl/workbook.xml": "<workbook/>"})
	pptZip := buildOOXMLTestZip(t, map[string]string{"[Content_Types].xml": "<Types/>", "ppt/presentation.xml": "<p:presentation/>"})
	rtf := []byte(`{\rtf1\ansi\deff0 hello wps}`)

	t.Run("dot", func(t *testing.T) {
		for _, valid := range [][]byte{wordOLE, rtf} {
			if err := validateOffice(legacyInput(t, valid), "dot"); err != nil {
				t.Fatalf("valid dot rejected: %v", err)
			}
		}
		for _, bad := range [][]byte{xlsOLE, pptOLE, wordZip, xlsZip, pptZip, []byte("plain text"), []byte("<html>dot</html>"), wordOLE[:64]} {
			if err := validateOffice(legacyInput(t, bad), "dot"); err == nil {
				t.Fatalf("invalid dot accepted (%d bytes)", len(bad))
			}
		}
	})

	t.Run("wps-and-wpt", func(t *testing.T) {
		for _, ext := range []string{"wps", "wpt"} {
			for _, valid := range [][]byte{wordOLE, wordZip, rtf} {
				if err := validateOffice(legacyInput(t, valid), ext); err != nil {
					t.Fatalf("valid %s rejected: %v", ext, err)
				}
			}
			for _, bad := range [][]byte{xlsOLE, pptOLE, xlsZip, pptZip, []byte("plain text"), []byte("<html>wps</html>"), wordOLE[:64]} {
				if err := validateOffice(legacyInput(t, bad), ext); err == nil {
					t.Fatalf("invalid %s accepted (%d bytes)", ext, len(bad))
				}
			}
		}
	})

	t.Run("et", func(t *testing.T) {
		for _, valid := range [][]byte{xlsOLE, xlsZip} {
			if err := validateOffice(legacyInput(t, valid), "et"); err != nil {
				t.Fatalf("valid et rejected: %v", err)
			}
		}
		for _, bad := range [][]byte{wordOLE, pptOLE, wordZip, pptZip, rtf, []byte("a,b\n1,2\n"), xlsOLE[:64]} {
			if err := validateOffice(legacyInput(t, bad), "et"); err == nil {
				t.Fatalf("invalid et accepted (%d bytes)", len(bad))
			}
		}
	})

	t.Run("dps", func(t *testing.T) {
		for _, valid := range [][]byte{pptOLE, pptZip} {
			if err := validateOffice(legacyInput(t, valid), "dps"); err != nil {
				t.Fatalf("valid dps rejected: %v", err)
			}
		}
		for _, bad := range [][]byte{wordOLE, xlsOLE, wordZip, xlsZip, rtf, []byte("<html>slides</html>"), pptOLE[:64]} {
			if err := validateOffice(legacyInput(t, bad), "dps"); err == nil {
				t.Fatalf("invalid dps accepted (%d bytes)", len(bad))
			}
		}
	})
}

func TestExtendedOOXMLValidationAndAntiBomb(t *testing.T) {
	wordZip := buildOOXMLTestZip(t, map[string]string{"[Content_Types].xml": "<Types/>", "word/document.xml": "<w:document/>"})
	xlsZip := buildOOXMLTestZip(t, map[string]string{"[Content_Types].xml": "<Types/>", "xl/workbook.xml": "<workbook/>"})
	pptZip := buildOOXMLTestZip(t, map[string]string{"[Content_Types].xml": "<Types/>", "ppt/presentation.xml": "<p:presentation/>"})

	cases := []struct {
		ext   string
		valid []byte
		wrong [][]byte
	}{
		{"docm", wordZip, [][]byte{xlsZip, pptZip, legacyFixture(t, "doc"), []byte(`{\rtf1 hello}`)}},
		{"dotx", wordZip, [][]byte{xlsZip, pptZip, legacyFixture(t, "doc"), []byte("text")}},
		{"xlsm", xlsZip, [][]byte{wordZip, pptZip, legacyFixture(t, "xls"), []byte("a,b\n")}},
		{"xltx", xlsZip, [][]byte{wordZip, pptZip, legacyFixture(t, "xls"), []byte("a,b\n")}},
		{"pptm", pptZip, [][]byte{wordZip, xlsZip, legacyFixture(t, "ppt"), []byte("text")}},
	}
	for _, tc := range cases {
		t.Run(tc.ext, func(t *testing.T) {
			if err := validateOffice(legacyInput(t, tc.valid), tc.ext); err != nil {
				t.Fatalf("valid %s rejected: %v", tc.ext, err)
			}
			for i, bad := range tc.wrong {
				if err := validateOffice(legacyInput(t, bad), tc.ext); err == nil {
					t.Fatalf("wrong payload #%d accepted for %s", i, tc.ext)
				}
			}
		})
	}

	var dupBuf bytes.Buffer
	zw := zip.NewWriter(&dupBuf)
	for _, name := range []string{"[Content_Types].xml", "word/document.xml", "word/document.xml"} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte("<x/>"))
	}
	_ = zw.Close()
	if err := validateOffice(legacyInput(t, dupBuf.Bytes()), "docm"); err == nil {
		t.Fatal("duplicate ZIP entry accepted for docm")
	}

	padded := append(append([]byte{}, wordZip...), make([]byte, 8192)...)
	enc, err := excelize.Encrypt(padded, &excelize.Options{Password: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	for _, ext := range []string{"docm", "dotx", "wps", "wpt"} {
		if err := validateOffice(legacyInput(t, enc), ext); !errors.Is(err, ErrFilePassword) {
			t.Fatalf("encrypted %s: got %v, want ErrFilePassword", ext, err)
		}
	}
}

func TestWPSLegacyEncryptionIsRejected(t *testing.T) {
	file := legacyInput(t, legacyFixture(t, "doc"))
	container, err := mscfb.New(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, stream := range container.File {
		if len(stream.Path) == 0 && stream.Name == "WordDocument" {
			var flags [2]byte
			if _, err := stream.ReadAt(flags[:], 10); err != nil {
				t.Fatal(err)
			}
			binary.LittleEndian.PutUint16(flags[:], binary.LittleEndian.Uint16(flags[:])|0x0100)
			if _, err := stream.WriteAt(flags[:], 10); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := validateOffice(file, "wps"); !errors.Is(err, ErrFilePassword) {
		t.Fatalf("encrypted legacy wps: got %v, want ErrFilePassword", err)
	}
}

func TestExtendedTemplatesFlatODFAndMetafiles(t *testing.T) {
	xlsOLE := legacyFixture(t, "xls")
	pptOLE := legacyFixture(t, "ppt")
	docOLE := legacyFixture(t, "doc")
	xlsZip := buildOOXMLTestZip(t, map[string]string{"[Content_Types].xml": "<Types/>", "xl/workbook.xml": "<workbook/>"})
	pptZip := buildOOXMLTestZip(t, map[string]string{"[Content_Types].xml": "<Types/>", "ppt/presentation.xml": "<p:presentation/>"})

	for _, tc := range []struct {
		ext   string
		valid [][]byte
		bad   [][]byte
	}{
		{"xlt", [][]byte{xlsOLE}, [][]byte{docOLE, pptOLE, xlsZip}},
		{"pot", [][]byte{pptOLE}, [][]byte{docOLE, xlsOLE, pptZip}},
		{"potx", [][]byte{pptZip}, [][]byte{pptOLE, xlsZip}},
		{"ett", [][]byte{xlsOLE, xlsZip}, [][]byte{docOLE, pptOLE, pptZip}},
		{"dpt", [][]byte{pptOLE, pptZip}, [][]byte{docOLE, xlsOLE, xlsZip}},
		{"ott", [][]byte{buildODFTemplateZip(t, "text-template")}, [][]byte{buildODFTemplateZip(t, "text"), xlsZip}},
		{"ots", [][]byte{buildODFTemplateZip(t, "spreadsheet-template")}, [][]byte{buildODFTemplateZip(t, "spreadsheet"), xlsZip}},
		{"otp", [][]byte{buildODFTemplateZip(t, "presentation-template")}, [][]byte{buildODFTemplateZip(t, "presentation"), pptZip}},
	} {
		t.Run(tc.ext, func(t *testing.T) {
			for _, data := range tc.valid {
				if err := validateOffice(legacyInput(t, data), tc.ext); err != nil {
					t.Fatalf("valid %s rejected: %v", tc.ext, err)
				}
			}
			for i, data := range tc.bad {
				if err := validateOffice(legacyInput(t, data), tc.ext); err == nil {
					t.Fatalf("invalid %s #%d accepted", tc.ext, i)
				}
			}
		})
	}

	for _, ext := range []string{"fodt", "fods", "fodp"} {
		raw, err := os.ReadFile(filepath.Join("testdata", "legacy", "sample."+ext))
		if err != nil {
			t.Fatal(err)
		}
		if err := validateOffice(legacyInput(t, raw), ext); err != nil {
			t.Fatalf("valid %s rejected: %v", ext, err)
		}
		for _, other := range []string{"fodt", "fods", "fodp"} {
			if other != ext {
				if err := validateOffice(legacyInput(t, raw), other); err == nil {
					t.Fatalf("%s accepted as %s", ext, other)
				}
			}
		}
		xxe := []byte(`<!DOCTYPE document [<!ENTITY xxe SYSTEM "file:///etc/passwd">]>` + string(raw))
		if err := validateOffice(legacyInput(t, xxe), ext); err == nil {
			t.Fatalf("XXE payload accepted for %s", ext)
		}
	}

	wmf := buildMinimalPlaceableWMF()
	emf := buildMinimalEMF()
	if err := validateOffice(legacyInput(t, wmf), "wmf"); err != nil {
		t.Fatalf("valid wmf rejected: %v", err)
	}
	if err := validateOffice(legacyInput(t, wmf[22:]), "wmf"); err != nil {
		t.Fatalf("valid standard wmf rejected: %v", err)
	}
	badChecksumWMF := append([]byte{}, wmf...)
	badChecksumWMF[20] ^= 0xff
	for i, bad := range [][]byte{badChecksumWMF, emf, wmf[:16], []byte("not wmf")} {
		if err := validateOffice(legacyInput(t, bad), "wmf"); err == nil {
			t.Fatalf("invalid wmf #%d accepted", i)
		}
	}
	if err := validateOffice(legacyInput(t, emf), "emf"); err != nil {
		t.Fatalf("valid emf rejected: %v", err)
	}
	badSigEMF := append([]byte{}, emf...)
	badSigEMF[40] = 'X'
	for i, bad := range [][]byte{badSigEMF, wmf, emf[:64], []byte("not emf")} {
		if err := validateOffice(legacyInput(t, bad), "emf"); err == nil {
			t.Fatalf("invalid emf #%d accepted", i)
		}
	}
}
