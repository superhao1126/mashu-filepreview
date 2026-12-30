package libreoffice

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
)

const wordXML = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"

func copyOfficeInput(ctx context.Context, dest io.Writer, source io.ReaderAt, size int64, ext string) error {
	if ext == "docx" || ext == "docm" || ext == "dotx" || ext == "wps" || ext == "wpt" {
		if changed, err := copyDOCXWithGridSpacing(ctx, dest, source, size); changed || err != nil {
			return err
		}
	}
	_, err := io.Copy(dest, io.NewSectionReader(source, 0, size))
	return err
}

func copyDOCXWithGridSpacing(ctx context.Context, dest io.Writer, source io.ReaderAt, size int64) (bool, error) {
	archive, err := zip.NewReader(source, size)
	if err != nil {
		return false, nil
	}
	var document, styles *zip.File
	for _, entry := range archive.File {
		switch entry.Name {
		case "word/document.xml":
			document = entry
		case "word/styles.xml":
			styles = entry
		}
	}
	body := readDOCXXML(document)
	if body == nil {
		return false, nil
	}
	updated := normalizeGridSpacing(body)
	if updated == nil || hasDefaultSpacing(styles) {
		return false, nil
	}

	writer := zip.NewWriter(dest)
	for _, entry := range archive.File {
		if err := ctx.Err(); err != nil {
			return true, err
		}
		if entry != document {
			if err := writer.Copy(entry); err != nil {
				return true, err
			}
			continue
		}
		header := entry.FileHeader
		part, err := writer.CreateHeader(&header)
		if err != nil {
			return true, err
		}
		if _, err := part.Write(updated); err != nil {
			return true, err
		}
	}
	return true, writer.Close()
}

func readDOCXXML(entry *zip.File) []byte {
	const maxXML = 4 << 20
	if entry == nil || entry.UncompressedSize64 > maxXML {
		return nil
	}
	reader, err := entry.Open()
	if err != nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(reader, maxXML+1))
	if errors.Join(err, reader.Close()) != nil || len(data) > maxXML {
		return nil
	}
	return data
}

func hasDefaultSpacing(entry *zip.File) bool {
	if entry == nil {
		return false
	}
	type properties struct {
		Spacing    *struct{} `xml:"spacing"`
		SnapToGrid *struct{} `xml:"snapToGrid"`
	}
	var styles struct {
		Defaults properties `xml:"docDefaults>pPrDefault>pPr"`
		Styles   []struct {
			Type    string     `xml:"type,attr"`
			Default string     `xml:"default,attr"`
			BasedOn *struct{}  `xml:"basedOn"`
			Props   properties `xml:"pPr"`
		} `xml:"style"`
	}
	if err := xml.Unmarshal(readDOCXXML(entry), &styles); err != nil {
		return true
	}
	if styles.Defaults.Spacing != nil || styles.Defaults.SnapToGrid != nil {
		return true
	}
	for _, style := range styles.Styles {
		if style.Type == "paragraph" && (style.Default == "1" || style.Default == "true" || style.Default == "on") &&
			(style.Props.Spacing != nil || style.Props.SnapToGrid != nil || style.BasedOn != nil) {
			return true
		}
	}
	return false
}

type gridParagraph struct {
	offset  int
	maxSize int
	keep    bool
}

func normalizeGridSpacing(body []byte) []byte {
	reader := xml.NewDecoder(bytes.NewReader(body))
	var path []xml.Name
	var paragraphs []gridParagraph
	var paragraph gridParagraph
	var pitch, sections, runSize int
	var inParagraph bool
	for {
		offset := int(reader.InputOffset())
		token, err := reader.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil
		}
		switch elem := token.(type) {
		case xml.StartElement:
			path = append(path, elem.Name)
			if len(path) > 128 || (len(path) == 1 && elem.Name != wordName("document")) {
				return nil
			}
			if elem.Name == wordName("sectPr") {
				sections++
			}
			if len(path) == 4 && path[1] == wordName("body") && path[2] == wordName("sectPr") &&
				elem.Name == wordName("docGrid") && wordAttr(elem, "type") == "lines" {
				pitch, _ = strconv.Atoi(wordAttr(elem, "linePitch"))
			}
			if len(path) == 3 && path[1] == wordName("body") && elem.Name == wordName("p") {
				paragraph, inParagraph = gridParagraph{}, true
			}
			if inParagraph {
				paragraph.readElement(path, elem, offset, &runSize)
			}
		case xml.EndElement:
			if inParagraph {
				switch {
				case len(path) == 4 && elem.Name == wordName("r"):
					paragraph.keep = paragraph.keep || runSize == 0
				case len(path) == 4 && elem.Name == wordName("pPr") && paragraph.offset == 0 &&
					offset < int(reader.InputOffset()):
					paragraph.offset = offset
				case len(path) == 3 && elem.Name == wordName("p"):
					if !paragraph.keep && paragraph.offset != 0 && paragraph.maxSize > 0 {
						paragraphs = append(paragraphs, paragraph)
					}
					inParagraph = false
				}
			}
			path = path[:len(path)-1]
		}
	}
	if sections != 1 || pitch < 1 || pitch > 31680 {
		return nil
	}
	// Writer can round the substituted font's line height up to two grid rows.
	// Preserve the grid pitch for plain paragraphs that fit one row and have no explicit spacing.
	spacing := fmt.Sprintf(`<w:spacing xmlns:w="%s" w:line="%d" w:lineRule="exact"/>`, wordXML, pitch)
	var out []byte
	last := 0
	for _, p := range paragraphs {
		if p.maxSize > pitch/10 {
			continue
		}
		out = append(out, body[last:p.offset]...)
		out = append(out, spacing...)
		last = p.offset
	}
	if last == 0 {
		return nil
	}
	return append(out, body[last:]...)
}

func (p *gridParagraph) readElement(path []xml.Name, elem xml.StartElement, offset int, runSize *int) {
	switch len(path) {
	case 4:
		switch elem.Name {
		case wordName("r"):
			*runSize = 0
		case wordName("pPr"), wordName("bookmarkStart"), wordName("bookmarkEnd"):
		default:
			p.keep = true
		}
	case 5:
		switch path[3] {
		case wordName("pPr"):
			switch elem.Name {
			case wordName("jc"):
				p.offset = offset
			case wordName("keepNext"), wordName("keepLines"), wordName("pageBreakBefore"),
				wordName("widowControl"), wordName("suppressLineNumbers"):
			default:
				p.keep = true
			}
		case wordName("r"):
			p.keep = p.keep || (elem.Name != wordName("rPr") && elem.Name != wordName("t"))
		}
	case 6:
		if path[3] == wordName("r") && path[4] == wordName("rPr") {
			switch elem.Name {
			case wordName("sz"), wordName("szCs"):
				size, err := strconv.Atoi(wordAttr(elem, "val"))
				if err != nil || size <= 0 {
					p.keep = true
					return
				}
				if elem.Name == wordName("sz") {
					*runSize = size
				}
				p.maxSize = max(p.maxSize, size)
			case wordName("rStyle"):
				p.keep = true
			}
		}
	}
}

func wordName(local string) xml.Name {
	return xml.Name{Space: wordXML, Local: local}
}

func wordAttr(element xml.StartElement, local string) string {
	for _, attr := range element.Attr {
		if attr.Name == wordName(local) {
			return attr.Value
		}
	}
	return ""
}
