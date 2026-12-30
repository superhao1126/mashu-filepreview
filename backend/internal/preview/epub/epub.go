package epub

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	xhtml "golang.org/x/net/html"

	"file-preview/backend/internal/preview/common"
	"file-preview/backend/internal/preview/safehtml"
)

const (
	Profile          = "epub-book-v1"
	maxEPUBEntries       = 5_000
	maxEPUBUncompressed  = 128 << 20
	maxEPUBXMLBytes      = 4 << 20
	maxEPUBChapterBytes  = 4 << 20
	maxEPUBChapters      = 500
	maxEPUBArtifactBytes = 16 << 20
)

type epubDocument struct {
	Title       string                   `json:"title"`
	Author      string                   `json:"author,omitempty"`
	Publisher   string                   `json:"publisher,omitempty"`
	Language    string                   `json:"language,omitempty"`
	Description string                   `json:"description,omitempty"`
	CoverImage  string                   `json:"cover_image,omitempty"`
	TOC         []epubTOCItem            `json:"toc"`
	Chapters    []epubChapter            `json:"chapters"`
	Images      map[string]safehtml.ImageData `json:"images,omitempty"`
}

type epubTOCItem struct {
	Title        string        `json:"title"`
	ChapterIndex int           `json:"chapter_index"`
	Children     []epubTOCItem `json:"children,omitempty"`
}

type epubChapter struct {
	Index   int         `json:"index"`
	Title   string      `json:"title"`
	Content []*safehtml.Node `json:"content"`
}

// --- EPUB XML structures ---

type epubContainerXML struct {
	Rootfiles []struct {
		FullPath  string `xml:"full-path,attr"`
		MediaType string `xml:"media-type,attr"`
	} `xml:"rootfiles>rootfile"`
}

type epubOPFXML struct {
	Metadata struct {
		Titles       []string `xml:"title"`
		Creators     []string `xml:"creator"`
		Publishers   []string `xml:"publisher"`
		Languages    []string `xml:"language"`
		Descriptions []string `xml:"description"`
		Metas        []struct {
			Name     string `xml:"name,attr"`
			Content  string `xml:"content,attr"`
			Property string `xml:"property,attr"`
			Text     string `xml:",chardata"`
		} `xml:"meta"`
	} `xml:"metadata"`
	Manifest struct {
		Items []struct {
			ID         string `xml:"id,attr"`
			Href       string `xml:"href,attr"`
			MediaType  string `xml:"media-type,attr"`
			Properties string `xml:"properties,attr"`
		} `xml:"item"`
	} `xml:"manifest"`
	Spine struct {
		TOC      string `xml:"toc,attr"`
		Itemrefs []struct {
			IDRef string `xml:"idref,attr"`
		} `xml:"itemref"`
	} `xml:"spine"`
}

type epubNCXXML struct {
	NavMap struct {
		Points []epubNCXPoint `xml:"navPoint"`
	} `xml:"navMap"`
}

type epubNCXPoint struct {
	Label   string         `xml:"navLabel>text"`
	Content struct {
		Src string `xml:"src,attr"`
	} `xml:"content"`
	Children []epubNCXPoint `xml:"navPoint"`
}

type epubEncryptionXML struct {
	Data []struct {
		CipherData struct {
			CipherReference struct {
				URI string `xml:"URI,attr"`
			} `xml:"CipherReference"`
		} `xml:"CipherData"`
	} `xml:"EncryptedData"`
}

func Render(ctx context.Context, input *os.File, output io.Writer, maxArtifact int64) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	info, err := input.Stat()
	if err != nil {
		return 0, err
	}
	pkg, err := safehtml.OpenSafeZIPPackage(input, info.Size(), maxEPUBEntries, maxEPUBUncompressed)
	if err != nil {
		return 0, err
	}

	// Verify mimetype (standard EPUB package marker).
	if mtRaw, err := pkg.ReadFile("mimetype", 128); err == nil {
		if strings.TrimSpace(string(mtRaw)) != "application/epub+zip" {
			return 0, errors.New("unexpected EPUB mimetype")
		}
	}

	containerRaw, err := pkg.ReadFile("META-INF/container.xml", maxEPUBXMLBytes)
	if err != nil {
		return 0, errors.New("missing EPUB META-INF/container.xml")
	}
	if err := safehtml.CheckSafeXML(containerRaw, true, 64); err != nil {
		return 0, fmt.Errorf("invalid EPUB container.xml: %w", err)
	}
	var container epubContainerXML
	if err := xml.Unmarshal(containerRaw, &container); err != nil || len(container.Rootfiles) == 0 {
		return 0, errors.New("invalid EPUB container rootfile")
	}
	opfPath := safehtml.CleanZipRelativePath(container.Rootfiles[0].FullPath)
	if opfPath == "" {
		return 0, errors.New("empty EPUB OPF path")
	}

	opfRaw, err := pkg.ReadFile(opfPath, maxEPUBXMLBytes)
	if err != nil {
		return 0, errors.New("missing EPUB OPF package document")
	}
	if err := safehtml.CheckSafeXML(opfRaw, true, 64); err != nil {
		return 0, fmt.Errorf("invalid EPUB OPF XML: %w", err)
	}
	var opf epubOPFXML
	if err := xml.Unmarshal(opfRaw, &opf); err != nil {
		return 0, fmt.Errorf("parse EPUB OPF: %w", err)
	}
	if len(opf.Spine.Itemrefs) == 0 {
		return 0, errors.New("EPUB spine is empty")
	}
	if len(opf.Spine.Itemrefs) > maxEPUBChapters {
		return 0, common.ErrUploadTooLarge
	}

	// Detect DRM-encrypted spine chapters via META-INF/encryption.xml (ignore font obfuscation).
	encryptedURIs := make(map[string]bool)
	if encRaw, err := pkg.ReadFile("META-INF/encryption.xml", maxEPUBXMLBytes); err == nil && safehtml.CheckSafeXML(encRaw, true, 64) == nil {
		var enc epubEncryptionXML
		if xml.Unmarshal(encRaw, &enc) == nil {
			for _, item := range enc.Data {
				if u := safehtml.CleanZipRelativePath(item.CipherData.CipherReference.URI); u != "" {
					encryptedURIs[strings.ToLower(u)] = true
				}
			}
		}
	}

	type manifestEntry struct {
		id, path, mediaType, props string
	}
	manifest := make(map[string]manifestEntry, len(opf.Manifest.Items))
	var navPath, ncxPath, coverID string
	for _, meta := range opf.Metadata.Metas {
		if strings.EqualFold(meta.Name, "cover") && meta.Content != "" {
			coverID = meta.Content
		}
	}
	for _, item := range opf.Manifest.Items {
		href := unescapeEPUBHref(item.Href)
		resolved := safehtml.ResolveZipPath(opfPath, href)
		if resolved == "" {
			continue
		}
		me := manifestEntry{
			id:        item.ID,
			path:      resolved,
			mediaType: strings.ToLower(strings.TrimSpace(item.MediaType)),
			props:     item.Properties,
		}
		manifest[item.ID] = me
		if hasSpaceToken(item.Properties, "nav") {
			navPath = resolved
		}
		if me.mediaType == "application/x-dtbncx+xml" || (opf.Spine.TOC != "" && item.ID == opf.Spine.TOC) {
			ncxPath = resolved
		}
		if hasSpaceToken(item.Properties, "cover-image") {
			coverID = item.ID
		}
	}

	// Build spine path -> chapter index map first so internal links and TOC resolve accurately.
	type spineTarget struct {
		path string
	}
	var spineTargets []spineTarget
	pathToChapter := make(map[string]int)
	for _, ref := range opf.Spine.Itemrefs {
		me, ok := manifest[ref.IDRef]
		if !ok || me.path == "" {
			continue
		}
		if encryptedURIs[strings.ToLower(me.path)] {
			return 0, common.ErrFilePassword
		}
		idx := len(spineTargets)
		spineTargets = append(spineTargets, spineTarget{path: me.path})
		pathToChapter[strings.ToLower(me.path)] = idx
	}
	if len(spineTargets) == 0 {
		return 0, errors.New("EPUB has no readable spine chapters")
	}

	imgStore := safehtml.NewImageStore()
	book := epubDocument{
		Title:       common.FirstNonEmpty(opf.Metadata.Titles...),
		Author:      strings.Join(cleanNonEmptyList(opf.Metadata.Creators), ", "),
		Publisher:   common.FirstNonEmpty(opf.Metadata.Publishers...),
		Language:    common.FirstNonEmpty(opf.Metadata.Languages...),
		Description: safehtml.TruncateSafeString(common.FirstNonEmpty(opf.Metadata.Descriptions...), 1000),
		Chapters:    make([]epubChapter, 0, len(spineTargets)),
	}
	if book.Title == "" {
		book.Title = "未命名电子书"
	}

	if coverID != "" {
		if me, ok := manifest[coverID]; ok && strings.HasPrefix(me.mediaType, "image/") {
			if raw, err := pkg.ReadFile(me.path, safehtml.MaxSingleEmbeddedImage); err == nil {
				if key, ok := imgStore.Add(ctx, me.path, me.mediaType, raw); ok {
					book.CoverImage = key
				}
			}
		}
	}

	// Parse chapters
	for idx, target := range spineTargets {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		rawCh, err := pkg.ReadFile(target.path, maxEPUBChapterBytes)
		if err != nil {
			continue
		}
		htmlStr := safehtml.DecodeTextWithCharset(rawCh, "utf-8")
		chTitle := extractHTMLTitle(htmlStr)
		if chTitle == "" {
			chTitle = fmt.Sprintf("第 %d 章", idx+1)
		}
		chapterPath := target.path
		san := safehtml.SanitizeHTML(
			htmlStr,
			func(rawSrc string) (string, bool) {
				trimmed := strings.TrimSpace(rawSrc)
				lower := strings.ToLower(trimmed)
				if strings.HasPrefix(lower, "data:image/") {
					key, _ := imgStore.TryDataURI(ctx, trimmed)
					return key, false
				}
				if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "//") {
					return "", true
				}
				imgPath := safehtml.ResolveZipPath(chapterPath, unescapeEPUBHref(stripURLFragment(trimmed)))
				if imgPath == "" {
					return "", false
				}
				rawImg, err := pkg.ReadFile(imgPath, safehtml.MaxSingleEmbeddedImage)
				if err != nil {
					return "", false
				}
				key, _ := imgStore.Add(ctx, imgPath, "", rawImg)
				return key, false
			},
			func(rawHref string) string {
				if ext := safehtml.SanitizeExternalHref(rawHref); ext != "" {
					return ext
				}
				rel := unescapeEPUBHref(stripURLFragment(strings.TrimSpace(rawHref)))
				if rel == "" {
					return ""
				}
				resolved := safehtml.ResolveZipPath(chapterPath, rel)
				if targetIdx, ok := pathToChapter[strings.ToLower(resolved)]; ok {
					return fmt.Sprintf("#chapter:%d", targetIdx)
				}
				return ""
			},
		)
		book.Chapters = append(book.Chapters, epubChapter{
			Index:   idx,
			Title:   safehtml.TruncateSafeString(chTitle, 200),
			Content: san.Nodes,
		})
	}
	if len(book.Chapters) == 0 {
		return 0, errors.New("EPUB contains no readable chapter content")
	}

	// Parse TOC: prefer EPUB 3 Nav, fall back to EPUB 2 NCX, then chapter list.
	if navPath != "" {
		if rawNav, err := pkg.ReadFile(navPath, maxEPUBXMLBytes); err == nil {
			book.TOC = parseEPUB3Nav(safehtml.DecodeTextWithCharset(rawNav, "utf-8"), navPath, pathToChapter)
		}
	}
	if len(book.TOC) == 0 && ncxPath != "" {
		if rawNCX, err := pkg.ReadFile(ncxPath, maxEPUBXMLBytes); err == nil && safehtml.CheckSafeXML(rawNCX, true, 64) == nil {
			book.TOC = parseEPUB2NCX(rawNCX, ncxPath, pathToChapter)
		}
	}
	if len(book.TOC) == 0 {
		for _, ch := range book.Chapters {
			book.TOC = append(book.TOC, epubTOCItem{Title: ch.Title, ChapterIndex: ch.Index})
		}
	}
	if len(imgStore.Images) > 0 {
		book.Images = imgStore.Images
	}

	limit := min(maxArtifact, int64(maxEPUBArtifactBytes))
	writer := &common.BoundedWriter{W: output, Remaining: limit}
	if err := json.NewEncoder(writer).Encode(book); err != nil {
		return 0, err
	}
	return limit - writer.Remaining, nil
}

func parseEPUB3Nav(navHTML, navPath string, pathToChapter map[string]int) []epubTOCItem {
	doc, err := xhtml.Parse(strings.NewReader(navHTML))
	if err != nil || doc == nil {
		return nil
	}
	var tocNav *xhtml.Node
	var findNav func(*xhtml.Node)
	findNav = func(n *xhtml.Node) {
		if tocNav != nil {
			return
		}
		if n.Type == xhtml.ElementNode && strings.EqualFold(n.Data, "nav") {
			for _, a := range n.Attr {
				if strings.HasSuffix(strings.ToLower(a.Key), "type") && hasSpaceToken(a.Val, "toc") {
					tocNav = n
					return
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			findNav(c)
		}
	}
	findNav(doc)
	if tocNav == nil {
		// Fall back to first <nav> element.
		var findFirst func(*xhtml.Node)
		findFirst = func(n *xhtml.Node) {
			if tocNav != nil {
				return
			}
			if n.Type == xhtml.ElementNode && strings.EqualFold(n.Data, "nav") {
				tocNav = n
				return
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				findFirst(c)
			}
		}
		findFirst(doc)
	}
	if tocNav == nil {
		return nil
	}

	var parseList func(list *xhtml.Node, depth int) []epubTOCItem
	parseList = func(list *xhtml.Node, depth int) []epubTOCItem {
		if depth > 16 {
			return nil
		}
		var items []epubTOCItem
		for li := list.FirstChild; li != nil; li = li.NextSibling {
			if li.Type != xhtml.ElementNode || !strings.EqualFold(li.Data, "li") {
				continue
			}
			var title, href string
			var childList *xhtml.Node
			for c := li.FirstChild; c != nil; c = c.NextSibling {
				if c.Type != xhtml.ElementNode {
					continue
				}
				switch strings.ToLower(c.Data) {
				case "a":
					title = strings.TrimSpace(extractNodeText(c))
					for _, a := range c.Attr {
						if strings.EqualFold(a.Key, "href") {
							href = strings.TrimSpace(a.Val)
						}
					}
				case "span":
					if title == "" {
						title = strings.TrimSpace(extractNodeText(c))
					}
				case "ol", "ul":
					childList = c
				}
			}
			chIdx := 0
			if href != "" {
				resolved := safehtml.ResolveZipPath(navPath, unescapeEPUBHref(stripURLFragment(href)))
				if idx, ok := pathToChapter[strings.ToLower(resolved)]; ok {
					chIdx = idx
				}
			}
			var children []epubTOCItem
			if childList != nil {
				children = parseList(childList, depth+1)
			}
			if title != "" {
				items = append(items, epubTOCItem{
					Title:        safehtml.TruncateSafeString(title, 200),
					ChapterIndex: chIdx,
					Children:     children,
				})
			}
		}
		return items
	}

	for c := tocNav.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == xhtml.ElementNode && (strings.EqualFold(c.Data, "ol") || strings.EqualFold(c.Data, "ul")) {
			return parseList(c, 0)
		}
	}
	return nil
}

func parseEPUB2NCX(raw []byte, ncxPath string, pathToChapter map[string]int) []epubTOCItem {
	var ncx epubNCXXML
	if err := xml.Unmarshal(raw, &ncx); err != nil {
		return nil
	}
	var walk func([]epubNCXPoint, int) []epubTOCItem
	walk = func(pts []epubNCXPoint, depth int) []epubTOCItem {
		if depth > 16 {
			return nil
		}
		var out []epubTOCItem
		for _, pt := range pts {
			title := safehtml.TruncateSafeString(pt.Label, 200)
			if title == "" {
				continue
			}
			chIdx := 0
			if pt.Content.Src != "" {
				resolved := safehtml.ResolveZipPath(ncxPath, unescapeEPUBHref(stripURLFragment(pt.Content.Src)))
				if idx, ok := pathToChapter[strings.ToLower(resolved)]; ok {
					chIdx = idx
				}
			}
			out = append(out, epubTOCItem{
				Title:        title,
				ChapterIndex: chIdx,
				Children:     walk(pt.Children, depth+1),
			})
		}
		return out
	}
	return walk(ncx.NavMap.Points, 0)
}

func extractHTMLTitle(rawHTML string) string {
	doc, err := xhtml.Parse(strings.NewReader(rawHTML))
	if err != nil || doc == nil {
		return ""
	}
	var heading, docTitle string
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode {
			switch strings.ToLower(n.Data) {
			case "h1", "h2":
				if heading == "" {
					heading = strings.TrimSpace(extractNodeText(n))
				}
			case "title":
				if docTitle == "" {
					docTitle = strings.TrimSpace(extractNodeText(n))
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	if heading != "" {
		return heading
	}
	return docTitle
}

func extractNodeText(n *xhtml.Node) string {
	var b strings.Builder
	var walk func(*xhtml.Node)
	walk = func(cur *xhtml.Node) {
		if cur.Type == xhtml.TextNode {
			b.WriteString(safehtml.SanitizeText(cur.Data))
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

func hasSpaceToken(raw, want string) bool {
	for tok := range strings.FieldsSeq(raw) {
		if strings.EqualFold(tok, want) {
			return true
		}
	}
	return false
}

func stripURLFragment(raw string) string {
	if idx := strings.IndexAny(raw, "#?"); idx >= 0 {
		return raw[:idx]
	}
	return raw
}

func unescapeEPUBHref(raw string) string {
	if u, err := url.PathUnescape(raw); err == nil {
		return u
	}
	return raw
}

func cleanNonEmptyList(items []string) []string {
	var out []string
	for _, s := range items {
		if c := safehtml.TruncateSafeString(s, 200); c != "" {
			out = append(out, c)
		}
	}
	return out
}
