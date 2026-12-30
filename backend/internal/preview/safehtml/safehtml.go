package safehtml

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"path"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	_ "golang.org/x/image/bmp"
	"golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
	xhtml "golang.org/x/net/html"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	xunicode "golang.org/x/text/encoding/unicode"

	"file-preview/backend/internal/preview/archive"
	"file-preview/backend/internal/preview/common"
	"file-preview/backend/internal/preview/imaging"
)

const (
	maxRichHTMLNodes       = 50_000
	maxRichHTMLDepth       = 64
	maxEmbeddedImages      = 100
	maxEmbeddedImageBytes  = 16 << 20
	MaxSingleEmbeddedImage = 4 << 20
)

// Node is a strictly allowlisted, XSS-free DOM AST serialized to JSON
// and rendered purely via DOM APIs (no innerHTML) in the browser.
type Node struct {
	Tag      string  `json:"t,omitempty"` // empty => text node
	Text     string  `json:"x,omitempty"`
	Href     string  `json:"h,omitempty"`
	Src      string  `json:"s,omitempty"`
	Alt      string  `json:"a,omitempty"`
	ColSpan  int     `json:"cs,omitempty"`
	RowSpan  int     `json:"rs,omitempty"`
	Align    string  `json:"al,omitempty"`
	Children []*Node `json:"c,omitempty"`
}

type ImageData struct {
	MIME   string `json:"mime"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	Data   string `json:"data"`
}

type ImageResolver func(rawSrc string) (imgKey string, blockedExternal bool)
type LinkResolver func(rawHref string) string

type SanitizeResult struct {
	Nodes                 []*Node
	BlockedExternalImages int
}

var allowedRichTags = map[string]bool{
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"p": true, "div": true, "section": true, "article": true, "header": true,
	"footer": true, "main": true, "aside": true, "blockquote": true, "pre": true,
	"ul": true, "ol": true, "li": true, "dl": true, "dt": true, "dd": true,
	"table": true, "thead": true, "tbody": true, "tfoot": true, "tr": true,
	"th": true, "td": true, "figure": true, "figcaption": true, "hr": true,
	"details": true, "summary": true,
	"span": true, "strong": true, "b": true, "em": true, "i": true,
	"u": true, "s": true, "del": true, "ins": true, "code": true,
	"kbd": true, "samp": true, "sub": true, "sup": true, "small": true,
	"mark": true, "abbr": true, "q": true, "cite": true, "br": true,
	"a": true, "img": true,
}

var droppedSubtreeTags = map[string]bool{
	"script": true, "style": true, "iframe": true, "frame": true, "frameset": true,
	"object": true, "embed": true, "applet": true, "form": true, "input": true,
	"button": true, "textarea": true, "select": true, "option": true,
	"noscript": true, "template": true, "head": true, "meta": true, "link": true,
	"base": true, "title": true, "svg": true, "math": true, "audio": true,
	"video": true, "source": true, "track": true, "canvas": true,
}

func SanitizeHTML(raw string, imgResolver ImageResolver, linkResolver LinkResolver) SanitizeResult {
	doc, err := xhtml.Parse(strings.NewReader(raw))
	if err != nil || doc == nil {
		return SanitizeResult{}
	}
	body := findHTMLBody(doc)
	if body == nil {
		body = doc
	}
	state := &richSanitizeState{
		imgResolver:  imgResolver,
		linkResolver: linkResolver,
	}
	nodes := state.walkChildren(body, 0)
	return SanitizeResult{
		Nodes:                 nodes,
		BlockedExternalImages: state.blockedExternal,
	}
}

func findHTMLBody(n *xhtml.Node) *xhtml.Node {
	if n.Type == xhtml.ElementNode && strings.EqualFold(n.Data, "body") {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := findHTMLBody(c); found != nil {
			return found
		}
	}
	return nil
}

type richSanitizeState struct {
	count           int
	blockedExternal int
	imgResolver     ImageResolver
	linkResolver    LinkResolver
}

func (s *richSanitizeState) walkChildren(parent *xhtml.Node, depth int) []*Node {
	if depth > maxRichHTMLDepth || s.count >= maxRichHTMLNodes {
		return nil
	}
	var out []*Node
	for c := parent.FirstChild; c != nil; c = c.NextSibling {
		if s.count >= maxRichHTMLNodes {
			break
		}
		switch c.Type {
		case xhtml.TextNode:
			txt := SanitizeText(c.Data)
			if txt == "" {
				continue
			}
			s.count++
			out = append(out, &Node{Text: txt})
		case xhtml.ElementNode:
			tag := strings.ToLower(c.Data)
			if droppedSubtreeTags[tag] {
				continue
			}
			if !allowedRichTags[tag] {
				// Flatten unknown harmless containers (e.g. font, center, o:p) while keeping safe children.
				out = append(out, s.walkChildren(c, depth+1)...)
				continue
			}
			node := s.convertElement(c, tag, depth)
			if node != nil {
				out = append(out, node)
			}
		}
	}
	return out
}

func (s *richSanitizeState) convertElement(el *xhtml.Node, tag string, depth int) *Node {
	s.count++
	node := &Node{Tag: tag}
	switch tag {
	case "br", "hr":
		return node
	case "img":
		var rawSrc, alt string
		for _, attr := range el.Attr {
			switch strings.ToLower(attr.Key) {
			case "src":
				rawSrc = strings.TrimSpace(attr.Val)
			case "alt":
				alt = TruncateSafeString(attr.Val, 256)
			}
		}
		if rawSrc == "" || s.imgResolver == nil {
			return nil
		}
		key, blocked := s.imgResolver(rawSrc)
		if blocked {
			s.blockedExternal++
			return nil
		}
		if key == "" {
			return nil
		}
		node.Src = key
		node.Alt = alt
		return node
	case "a":
		var rawHref string
		for _, attr := range el.Attr {
			if strings.EqualFold(attr.Key, "href") {
				rawHref = strings.TrimSpace(attr.Val)
				break
			}
		}
		if rawHref != "" {
			if s.linkResolver != nil {
				node.Href = s.linkResolver(rawHref)
			} else {
				node.Href = SanitizeExternalHref(rawHref)
			}
		}
	case "td", "th":
		for _, attr := range el.Attr {
			switch strings.ToLower(attr.Key) {
			case "colspan":
				if v, err := strconv.Atoi(strings.TrimSpace(attr.Val)); err == nil && v > 1 && v <= 50 {
					node.ColSpan = v
				}
			case "rowspan":
				if v, err := strconv.Atoi(strings.TrimSpace(attr.Val)); err == nil && v > 1 && v <= 50 {
					node.RowSpan = v
				}
			case "align":
				if al := sanitizeAlign(attr.Val); al != "" {
					node.Align = al
				}
			}
		}
	default:
		for _, attr := range el.Attr {
			if strings.EqualFold(attr.Key, "align") {
				if al := sanitizeAlign(attr.Val); al != "" {
					node.Align = al
				}
			}
		}
	}
	node.Children = s.walkChildren(el, depth+1)
	if tag == "a" && node.Href == "" && len(node.Children) == 0 {
		return nil
	}
	return node
}

func sanitizeAlign(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "left", "center", "right", "justify":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return ""
	}
}

func SanitizeExternalHref(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 2048 || strings.IndexFunc(trimmed, unicode.IsControl) >= 0 {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "mailto:") {
		return trimmed
	}
	return ""
}

func SanitizeText(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == utf8.RuneError || (unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r') {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func TruncateSafeString(s string, maxLen int) string {
	clean := strings.TrimSpace(SanitizeText(s))
	if len(clean) <= maxLen {
		return clean
	}
	runes := []rune(clean)
	if len(runes) > maxLen {
		return string(runes[:maxLen])
	}
	return clean
}

// HTMLToPlainText extracts readable plain text from HTML snippets (e.g. Draw.io cell labels).
func HTMLToPlainText(raw string) string {
	if !strings.ContainsAny(raw, "<&") {
		return SanitizeText(raw)
	}
	doc, err := xhtml.Parse(strings.NewReader("<body>" + raw + "</body>"))
	if err != nil || doc == nil {
		return SanitizeText(raw)
	}
	body := findHTMLBody(doc)
	if body == nil {
		body = doc
	}
	var b strings.Builder
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		switch n.Type {
		case xhtml.TextNode:
			b.WriteString(SanitizeText(n.Data))
		case xhtml.ElementNode:
			tag := strings.ToLower(n.Data)
			if droppedSubtreeTags[tag] {
				return
			}
			if tag == "br" {
				b.WriteByte('\n')
				return
			}
			isBlock := tag == "p" || tag == "div" || tag == "li" || tag == "tr" ||
				tag == "h1" || tag == "h2" || tag == "h3" || tag == "h4" || tag == "h5" || tag == "h6"
			if isBlock && b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
				b.WriteByte('\n')
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
			if isBlock && b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
				b.WriteByte('\n')
			}
		default:
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
	}
	walk(body)
	return strings.TrimSpace(b.String())
}

// ImageStore validates, deduplicates, and bounds base64-encoded embedded images.
type ImageStore struct {
	Images     map[string]ImageData
	bySource   map[string]string
	totalBytes int64
}

func NewImageStore() *ImageStore {
	return &ImageStore{
		Images:   make(map[string]ImageData),
		bySource: make(map[string]string),
	}
}

func (st *ImageStore) Add(ctx context.Context, sourceKey, mimeHint string, raw []byte) (string, bool) {
	if existing, ok := st.bySource[sourceKey]; ok && sourceKey != "" {
		return existing, true
	}
	if len(st.Images) >= maxEmbeddedImages || len(raw) == 0 || int64(len(raw)) > MaxSingleEmbeddedImage {
		return "", false
	}
	mimeType := strings.ToLower(strings.TrimSpace(strings.Split(mimeHint, ";")[0]))
	var outBytes []byte
	var outMIME string
	var width, height int

	if mimeType == "image/svg+xml" || bytes.Contains(raw[:min(len(raw), 512)], []byte("<svg")) {
		trimmed := bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
		if err := imaging.ValidateSVGBytes(ctx, trimmed); err != nil {
			return "", false
		}
		outBytes = trimmed
		outMIME = "image/svg+xml"
	} else {
		cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
		if err != nil {
			// Fallback to TIFF decode if standard DecodeConfig didn't register TIFF.
			if tcfg, terr := tiff.DecodeConfig(bytes.NewReader(raw)); terr == nil && imaging.ValidDimensions(tcfg.Width, tcfg.Height) {
				img, derr := tiff.Decode(bytes.NewReader(raw))
				if derr != nil {
					return "", false
				}
				var pngBuf bytes.Buffer
				if perr := png.Encode(&pngBuf, img); perr != nil {
					return "", false
				}
				outBytes = pngBuf.Bytes()
				outMIME = "image/png"
				width, height = tcfg.Width, tcfg.Height
			} else {
				return "", false
			}
		} else {
			if !imaging.ValidDimensions(cfg.Width, cfg.Height) {
				return "", false
			}
			width, height = cfg.Width, cfg.Height
			switch format {
			case "png":
				outBytes, outMIME = raw, "image/png"
			case "jpeg":
				outBytes, outMIME = raw, "image/jpeg"
			case "gif":
				outBytes, outMIME = raw, "image/gif"
			case "webp":
				outBytes, outMIME = raw, "image/webp"
			case "bmp":
				img, _, derr := image.Decode(bytes.NewReader(raw))
				if derr != nil {
					return "", false
				}
				var pngBuf bytes.Buffer
				if perr := png.Encode(&pngBuf, img); perr != nil {
					return "", false
				}
				outBytes, outMIME = pngBuf.Bytes(), "image/png"
			default:
				return "", false
			}
		}
	}

	if int64(len(outBytes)) > MaxSingleEmbeddedImage || st.totalBytes+int64(len(outBytes)) > maxEmbeddedImageBytes {
		return "", false
	}
	st.totalBytes += int64(len(outBytes))
	key := fmt.Sprintf("img_%d", len(st.Images))
	st.Images[key] = ImageData{
		MIME:   outMIME,
		Width:  width,
		Height: height,
		Data:   base64.StdEncoding.EncodeToString(outBytes),
	}
	if sourceKey != "" {
		st.bySource[sourceKey] = key
	}
	return key, true
}

func (st *ImageStore) TryDataURI(ctx context.Context, rawSrc string) (string, bool) {
	lower := strings.ToLower(rawSrc)
	if !strings.HasPrefix(lower, "data:image/") {
		return "", false
	}
	meta, payload, ok := strings.Cut(rawSrc[len("data:"):], ",")
	if !ok || !strings.Contains(strings.ToLower(meta), ";base64") {
		return "", false
	}
	if len(payload) > (MaxSingleEmbeddedImage*4)/3+16 {
		return "", false
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(payload))
	if err != nil {
		return "", false
	}
	mimePart, _, _ := strings.Cut(meta, ";")
	return st.Add(ctx, "", mimePart, decoded)
}

// checkSafeXML inspects XML tokens to block DTD/XXE/entity expansion and excessive depth.
// When allowSimpleDoctype is true (used only for EPUB OPF/NCX), bare DOCTYPE without
// internal subsets '[' or ENTITY declarations is permitted.
func CheckSafeXML(data []byte, allowSimpleDoctype bool, maxDepth int) error {
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Entity = map[string]string{}
	depth := 0
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		switch item := tok.(type) {
		case xml.Directive:
			if !allowSimpleDoctype {
				return errors.New("disallowed XML directive")
			}
			s := strings.ToUpper(string(item))
			if strings.Contains(s, "ENTITY") || strings.Contains(s, "[") {
				return errors.New("disallowed XML entity or DTD subset")
			}
		case xml.StartElement:
			depth++
			if depth > maxDepth {
				return errors.New("XML nesting depth exceeded")
			}
		case xml.EndElement:
			depth--
		}
	}
}

// ZIPPackage opens a ZIP file with Zip Slip, encryption, entry count, and uncompressed size guards.
type ZIPPackage struct {
	entries      map[string]*zip.File
	lowerEntries map[string]*zip.File
}

func OpenSafeZIPPackage(r io.ReaderAt, size int64, maxEntries int, maxTotal uint64) (*ZIPPackage, error) {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, err
	}
	if len(zr.File) > maxEntries {
		return nil, errors.New("zip package exceeds entry limit")
	}
	pkg := &ZIPPackage{
		entries:      make(map[string]*zip.File, len(zr.File)),
		lowerEntries: make(map[string]*zip.File, len(zr.File)),
	}
	var total uint64
	for _, f := range zr.File {
		if (f.Flags&0x1) != 0 || f.Method == 99 || archive.HasZipExtraField(f.Extra, 0x9901) {
			return nil, common.ErrFilePassword
		}
		name, err := archive.ZipEntryName(f)
		if err != nil {
			return nil, err
		}
		normalized, isDirHint, err := archive.ValidatePath(name)
		if err != nil {
			return nil, err
		}
		if normalized == "" || isDirHint || f.FileInfo().IsDir() {
			continue
		}
		if f.UncompressedSize64 > maxTotal-total {
			return nil, errors.New("zip package exceeds expanded size limit")
		}
		total += f.UncompressedSize64
		if _, dup := pkg.entries[normalized]; !dup {
			pkg.entries[normalized] = f
		}
		low := strings.ToLower(normalized)
		if _, dup := pkg.lowerEntries[low]; !dup {
			pkg.lowerEntries[low] = f
		}
	}
	return pkg, nil
}

func (p *ZIPPackage) Find(target string) *zip.File {
	cleaned := CleanZipRelativePath(target)
	if cleaned == "" {
		return nil
	}
	if f := p.entries[cleaned]; f != nil {
		return f
	}
	return p.lowerEntries[strings.ToLower(cleaned)]
}

func (p *ZIPPackage) ReadFile(target string, maxBytes int64) ([]byte, error) {
	f := p.Find(target)
	if f == nil {
		return nil, errors.New("zip entry not found: " + target)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, common.ErrUploadTooLarge
	}
	return data, nil
}

func CleanZipRelativePath(raw string) string {
	s := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"), "/")
	if s == "" {
		return ""
	}
	cleaned := path.Clean(s)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return ""
	}
	return cleaned
}

func ResolveZipPath(baseFile, ref string) string {
	ref = strings.TrimSpace(strings.ReplaceAll(ref, "\\", "/"))
	if ref == "" {
		return ""
	}
	if strings.HasPrefix(ref, "/") {
		return CleanZipRelativePath(ref)
	}
	baseDir := path.Dir(CleanZipRelativePath(baseFile))
	if baseDir == "." {
		return CleanZipRelativePath(ref)
	}
	return CleanZipRelativePath(path.Join(baseDir, ref))
}

// DecodeTextWithCharset converts bytes from common email/document charsets to UTF-8.
func DecodeTextWithCharset(raw []byte, charset string) string {
	if len(raw) == 0 {
		return ""
	}
	if bytes.HasPrefix(raw, []byte{0xef, 0xbb, 0xbf}) {
		return SanitizeText(string(raw[3:]))
	}
	if len(raw) >= 2 && ((raw[0] == 0xff && raw[1] == 0xfe) || (raw[0] == 0xfe && raw[1] == 0xff)) {
		endian := xunicode.LittleEndian
		if raw[0] == 0xfe {
			endian = xunicode.BigEndian
		}
		if out, err := xunicode.UTF16(endian, xunicode.ExpectBOM).NewDecoder().Bytes(raw); err == nil {
			return SanitizeText(string(out))
		}
	}

	enc := LookupCharsetEncoding(charset)
	if enc != nil {
		if out, err := enc.NewDecoder().Bytes(raw); err == nil && utf8.Valid(out) {
			return SanitizeText(string(out))
		}
	}
	if utf8.Valid(raw) {
		return SanitizeText(string(raw))
	}
	if out, err := simplifiedchinese.GB18030.NewDecoder().Bytes(raw); err == nil && utf8.Valid(out) {
		return SanitizeText(string(out))
	}
	if out, err := charmap.Windows1252.NewDecoder().Bytes(raw); err == nil {
		return SanitizeText(string(out))
	}
	return SanitizeText(string(raw))
}

func LookupCharsetEncoding(name string) encoding.Encoding {
	cs := strings.ToLower(strings.TrimSpace(strings.Trim(name, `"'`)))
	switch cs {
	case "", "utf-8", "utf8", "us-ascii", "ascii":
		return nil
	case "gbk", "gb2312", "gb-2312", "gb_2312", "gb_2312-80", "gb18030", "cp936", "ms936", "x-gbk", "csgb2312":
		return simplifiedchinese.GB18030
	case "big5", "big5-hkscs", "cp950":
		return traditionalchinese.Big5
	case "iso-8859-1", "latin1", "latin-1", "l1":
		return charmap.ISO8859_1
	case "windows-1252", "cp1252", "x-cp1252":
		return charmap.Windows1252
	case "windows-1251", "cp1251":
		return charmap.Windows1251
	case "shift_jis", "shift-jis", "sjis", "cp932", "ms932":
		return japanese.ShiftJIS
	case "euc-jp", "eucjp":
		return japanese.EUCJP
	case "iso-2022-jp":
		return japanese.ISO2022JP
	case "euc-kr", "ks_c_5601-1987", "cp949":
		return korean.EUCKR
	case "utf-16", "utf-16le":
		return xunicode.UTF16(xunicode.LittleEndian, xunicode.UseBOM)
	case "utf-16be":
		return xunicode.UTF16(xunicode.BigEndian, xunicode.UseBOM)
	default:
		return nil
	}
}
