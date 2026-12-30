package libreoffice

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"strings"
	"testing"
)

func TestDOCXGridSpacingPreservesExplicitParagraphFormatting(t *testing.T) {
	const run = `<d:r><d:rPr><d:sz d:val="24"/></d:rPr><d:t>中文</d:t></d:r>`
	const plain = `<d:p><d:pPr><d:keepLines/><d:jc d:val="left"/></d:pPr>` + run + `</d:p>`
	const explicit = `<d:p><d:pPr><d:spacing d:line="480" d:lineRule="auto"/></d:pPr>` + run + `</d:p>`
	const styled = `<d:p><d:pPr><d:pStyle d:val="Custom"/></d:pPr>` + run + `</d:p>`
	const noSnap = `<d:p><d:pPr><d:snapToGrid d:val="0"/></d:pPr>` + run + `</d:p>`
	const larger = `<d:p><d:pPr><d:jc d:val="left"/></d:pPr><d:r><d:rPr><d:sz d:val="40"/></d:rPr><d:t>标题</d:t></d:r></d:p>`
	const withoutProperties = `<d:p>` + run + `</d:p>`
	const withinTable = `<d:tbl><d:tr><d:tc>` + plain + `</d:tc></d:tr></d:tbl>`
	const protected = explicit + styled + noSnap + larger + withoutProperties + withinTable
	const grid = `<d:sectPr><d:docGrid d:type="lines" d:linePitch="312"/></d:sectPr>`
	document := docxBody(plain + protected + grid)

	updated := normalizeGridSpacing([]byte(document))
	if count := strings.Count(string(updated), `w:line="312" w:lineRule="exact"`); count != 1 {
		t.Fatalf("got %d inserted spacing elements: %s", count, updated)
	}
	if !strings.Contains(string(updated), protected) {
		t.Fatal("existing formatting changed")
	}
	var xmlDocument struct {
		Spacing struct {
			Line string `xml:"line,attr"`
		} `xml:"body>p>pPr>spacing"`
	}
	onlyPlain := normalizeGridSpacing([]byte(docxBody(plain + grid)))
	if err := xml.Unmarshal(onlyPlain, &xmlDocument); err != nil || xmlDocument.Spacing.Line != "312" {
		t.Fatalf("spacing is missing from the paragraph properties: %s (%v)", onlyPlain, err)
	}

	for _, body := range []string{plain, plain + strings.Replace(grid, "lines", "linesAndChars", 1),
		plain + `<d:p><d:pPr><d:sectPr/></d:pPr></d:p>` + grid} {
		if out := normalizeGridSpacing([]byte(docxBody(body))); out != nil {
			t.Fatalf("nonmatching layout was changed: %s", out)
		}
	}
}

func TestDOCXGridSpacingPreservesInheritedSpacing(t *testing.T) {
	const document = `<d:p><d:pPr><d:jc d:val="left"/></d:pPr><d:r><d:rPr><d:sz d:val="24"/></d:rPr><d:t>中文</d:t></d:r></d:p>` +
		`<d:sectPr><d:docGrid d:type="lines" d:linePitch="312"/></d:sectPr>`
	const media = "image data"
	for _, inherit := range []bool{false, true} {
		var original, converted bytes.Buffer
		archive := zip.NewWriter(&original)
		parts := map[string]string{"word/document.xml": docxBody(document), "word/media/example.png": media}
		if inherit {
			parts["word/styles.xml"] = `<d:styles xmlns:d="` + wordXML +
				`"><d:style d:type="paragraph" d:default="1"><d:pPr><d:spacing d:line="480"/></d:pPr></d:style></d:styles>`
		}
		for name, value := range parts {
			part, err := archive.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(part, value); err != nil {
				t.Fatal(err)
			}
		}
		if err := archive.Close(); err != nil {
			t.Fatal(err)
		}
		for _, ext := range []string{"docx", "docm", "dotx", "wps", "wpt"} {
			converted.Reset()
			if err := copyOfficeInput(t.Context(), &converted, bytes.NewReader(original.Bytes()), int64(original.Len()), ext); err != nil {
				t.Fatal(err)
			}
			if inherit {
				if !bytes.Equal(original.Bytes(), converted.Bytes()) {
					t.Fatalf("%s document using inherited spacing was changed", ext)
				}
				continue
			}
			if bytes.Equal(original.Bytes(), converted.Bytes()) {
				t.Fatalf("%s grid spacing was not normalized", ext)
			}
		}
		if inherit {
			continue
		}
		result, err := zip.NewReader(bytes.NewReader(converted.Bytes()), int64(converted.Len()))
		if err != nil {
			t.Fatal(err)
		}
		body, err := result.Open("word/document.xml")
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(body)
		if err != nil {
			t.Fatal(err)
		}
		if err := body.Close(); err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(content, []byte(`w:line="312" w:lineRule="exact"`)) {
			t.Fatal("grid spacing was not written to the converted copy")
		}
		image, err := result.Open("word/media/example.png")
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(image)
		if err != nil {
			t.Fatal(err)
		}
		if err := image.Close(); err != nil {
			t.Fatal(err)
		}
		if string(data) != media {
			t.Fatal("unrelated package entry changed")
		}
	}
}

func docxBody(body string) string {
	return `<d:document xmlns:d="` + wordXML + `"><d:body>` + body + `</d:body></d:document>`
}
