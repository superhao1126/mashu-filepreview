package ofd

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"

	"file-preview/backend/internal/preview/common"
	"file-preview/backend/internal/preview/safehtml"
)

const (
	Profile           = "ofd-pages-v1"
	maxOFDEntries        = 2_000
	maxOFDUncompressed   = 64 << 20
	maxOFDPages          = 100
	maxOFDObjects        = 50_000
	maxOFDCompositeDepth = 8
	maxOFDXMLBytes       = 8 << 20
	maxOFDArtifactBytes  = 16 << 20
)

type ofdDocument struct {
	Title          string                   `json:"title,omitempty"`
	Author         string                   `json:"author,omitempty"`
	Creator        string                   `json:"creator,omitempty"`
	DocID          string                   `json:"doc_id,omitempty"`
	CreationDate   string                   `json:"creation_date,omitempty"`
	HasSignatures  bool                     `json:"has_signatures,omitempty"`
	SignatureCount int                      `json:"signature_count,omitempty"`
	Pages          []ofdPage                `json:"pages"`
	Images         map[string]safehtml.ImageData `json:"images,omitempty"`
}

type ofdPage struct {
	WidthMM  float64      `json:"width_mm"`
	HeightMM float64      `json:"height_mm"`
	Items    []ofdElement `json:"items"`
}

type ofdElement struct {
	Type        string       `json:"type"` // "path", "text", "image"
	Boundary    [4]float64   `json:"b"`    // x, y, w, h in mm
	CTM         []float64    `json:"ctm,omitempty"`
	PathData    string       `json:"d,omitempty"`
	Fill        string       `json:"fill,omitempty"`
	Stroke      string       `json:"stroke,omitempty"`
	LineWidth   float64      `json:"lw,omitempty"`
	DashArray   string       `json:"dash,omitempty"`
	FontFamily  string       `json:"font,omitempty"`
	FontSize    float64      `json:"size,omitempty"`
	FontWeight  int          `json:"weight,omitempty"`
	Italic      bool         `json:"italic,omitempty"`
	HScale      float64      `json:"hscale,omitempty"`
	Runs        []ofdTextRun `json:"runs,omitempty"`
	ImageKey    string       `json:"img,omitempty"`
	Alpha       float64      `json:"alpha,omitempty"`
}

type ofdTextRun struct {
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	Text string  `json:"t"`
}

// --- OFD XML structures ---

type ofdRootXML struct {
	DocBodies []struct {
		DocInfo struct {
			DocID        string `xml:"DocID"`
			Title        string `xml:"Title"`
			Author       string `xml:"Author"`
			Creator      string `xml:"Creator"`
			CreationDate string `xml:"CreationDate"`
		} `xml:"DocInfo"`
		DocRoot    string `xml:"DocRoot"`
		Signatures string `xml:"Signatures"`
	} `xml:"DocBody"`
}

type ofdDocXML struct {
	CommonData struct {
		PageArea struct {
			PhysicalBox string `xml:"PhysicalBox"`
		} `xml:"PageArea"`
		PublicRes     []string `xml:"PublicRes"`
		DocumentRes   []string `xml:"DocumentRes"`
		TemplatePages []struct {
			ID      string `xml:"ID,attr"`
			BaseLoc string `xml:"BaseLoc,attr"`
			ZOrder  string `xml:"ZOrder,attr"`
		} `xml:"TemplatePage"`
	} `xml:"CommonData"`
	Pages struct {
		Pages []struct {
			ID      string `xml:"ID,attr"`
			BaseLoc string `xml:"BaseLoc,attr"`
		} `xml:"Page"`
	} `xml:"Pages"`
	Annotations string `xml:"Annotations"`
}

type ofdResXML struct {
	BaseLoc string `xml:"BaseLoc,attr"`
	Fonts   []struct {
		Fonts []struct {
			ID         string `xml:"ID,attr"`
			FontName   string `xml:"FontName,attr"`
			FamilyName string `xml:"FamilyName,attr"`
		} `xml:"Font"`
	} `xml:"Fonts"`
	MultiMedias []struct {
		Items []struct {
			ID        string `xml:"ID,attr"`
			Type      string `xml:"Type,attr"`
			Format    string `xml:"Format,attr"`
			MediaFile string `xml:"MediaFile"`
		} `xml:"MultiMedia"`
	} `xml:"MultiMedias"`
	CompositeGraphicUnits []struct {
		Items []ofdCompositeUnitXML `xml:"CompositeGraphicUnit"`
	} `xml:"CompositeGraphicUnits"`
}

type ofdCompositeUnitXML struct {
	ID      string  `xml:"ID,attr"`
	Width   float64 `xml:"Width,attr"`
	Height  float64 `xml:"Height,attr"`
	Content ofdContainerXML `xml:"Content"`
}

type ofdPageXML struct {
	Area struct {
		PhysicalBox string `xml:"PhysicalBox"`
	} `xml:"Area"`
	Templates []struct {
		TemplateID string `xml:"TemplateID,attr"`
		ZOrder     string `xml:"ZOrder,attr"`
	} `xml:"Template"`
	Content struct {
		Layers []ofdLayerXML `xml:"Layer"`
	} `xml:"Content"`
}

type ofdLayerXML struct {
	Type  string `xml:"Type,attr"` // Background, Body, Foreground
	Items ofdContainerXML
}

type ofdContainerXML struct {
	Elements []ofdRawObject
}

type ofdRawObject struct {
	Kind string // TextObject, PathObject, ImageObject, CompositeObject, PageBlock
	Text *ofdTextObjXML
	Path *ofdPathObjXML
	Img  *ofdImageObjXML
	Comp *ofdCompositeObjXML
	Blk  *ofdContainerXML
}

func (l *ofdLayerXML) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	for _, a := range start.Attr {
		if a.Name.Local == "Type" {
			l.Type = a.Value
		}
	}
	return l.Items.UnmarshalXML(d, start)
}

func (c *ofdContainerXML) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	for {
		tok, err := d.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "TextObject":
				var obj ofdTextObjXML
				if err := d.DecodeElement(&obj, &t); err != nil {
					return err
				}
				c.Elements = append(c.Elements, ofdRawObject{Kind: "TextObject", Text: &obj})
			case "PathObject":
				var obj ofdPathObjXML
				if err := d.DecodeElement(&obj, &t); err != nil {
					return err
				}
				c.Elements = append(c.Elements, ofdRawObject{Kind: "PathObject", Path: &obj})
			case "ImageObject":
				var obj ofdImageObjXML
				if err := d.DecodeElement(&obj, &t); err != nil {
					return err
				}
				c.Elements = append(c.Elements, ofdRawObject{Kind: "ImageObject", Img: &obj})
			case "CompositeObject":
				var obj ofdCompositeObjXML
				if err := d.DecodeElement(&obj, &t); err != nil {
					return err
				}
				c.Elements = append(c.Elements, ofdRawObject{Kind: "CompositeObject", Comp: &obj})
			case "PageBlock":
				var blk ofdContainerXML
				if err := blk.UnmarshalXML(d, t); err != nil {
					return err
				}
				c.Elements = append(c.Elements, ofdRawObject{Kind: "PageBlock", Blk: &blk})
			default:
				if err := d.Skip(); err != nil {
					return err
				}
			}
		case xml.EndElement:
			if t.Name.Local == start.Name.Local {
				return nil
			}
		}
	}
}

type ofdColorXML struct {
	Value string `xml:"Value,attr"`
	Alpha string `xml:"Alpha,attr"`
}

type ofdTextObjXML struct {
	Boundary    string        `xml:"Boundary,attr"`
	Font        string        `xml:"Font,attr"`
	Size        float64       `xml:"Size,attr"`
	Weight      int           `xml:"Weight,attr"`
	Italic      bool          `xml:"Italic,attr"`
	HScale      string        `xml:"HScale,attr"`
	CTM         string        `xml:"CTM,attr"`
	Alpha       string        `xml:"Alpha,attr"`
	Fill        string        `xml:"Fill,attr"`
	Stroke      string        `xml:"Stroke,attr"`
	FillColor   *ofdColorXML  `xml:"FillColor"`
	StrokeColor *ofdColorXML  `xml:"StrokeColor"`
	TextCodes   []struct {
		X      float64 `xml:"X,attr"`
		Y      float64 `xml:"Y,attr"`
		DeltaX string  `xml:"DeltaX,attr"`
		DeltaY string  `xml:"DeltaY,attr"`
		Text   string  `xml:",chardata"`
	} `xml:"TextCode"`
}

type ofdPathObjXML struct {
	Boundary        string       `xml:"Boundary,attr"`
	LineWidth       string       `xml:"LineWidth,attr"`
	Stroke          string       `xml:"Stroke,attr"`
	Fill            string       `xml:"Fill,attr"`
	DashPattern     string       `xml:"DashPattern,attr"`
	CTM             string       `xml:"CTM,attr"`
	Alpha           string       `xml:"Alpha,attr"`
	StrokeColor     *ofdColorXML `xml:"StrokeColor"`
	FillColor       *ofdColorXML `xml:"FillColor"`
	AbbreviatedData string       `xml:"AbbreviatedData"`
}

type ofdImageObjXML struct {
	Boundary   string `xml:"Boundary,attr"`
	ResourceID string `xml:"ResourceID,attr"`
	CTM        string `xml:"CTM,attr"`
	Alpha      string `xml:"Alpha,attr"`
}

type ofdCompositeObjXML struct {
	Boundary   string `xml:"Boundary,attr"`
	ResourceID string `xml:"ResourceID,attr"`
	CTM        string `xml:"CTM,attr"`
}

type ofdAnnotationsXML struct {
	Pages []struct {
		PageID  string `xml:"PageID,attr"`
		FileLoc string `xml:"FileLoc"`
	} `xml:"Page"`
}

type ofdAnnotAppearance struct {
	Boundary string `xml:"Boundary,attr"`
	Items    ofdContainerXML
}

type ofdAnnotEntry struct {
	Type       string             `xml:"Type,attr"`
	Appearance ofdAnnotAppearance `xml:"Appearance"`
}

type ofdPageAnnotXML struct {
	Annots []ofdAnnotEntry `xml:"Annot"`
}

func (a *ofdPageAnnotXML) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	for {
		tok, err := d.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "Annot" {
				var annot ofdAnnotEntry
				for _, attr := range t.Attr {
					if attr.Name.Local == "Type" {
						annot.Type = attr.Value
					}
				}
				for {
					inner, err := d.Token()
					if err != nil {
						return err
					}
					switch it := inner.(type) {
					case xml.StartElement:
						if it.Name.Local == "Appearance" {
							for _, attr := range it.Attr {
								if attr.Name.Local == "Boundary" {
									annot.Appearance.Boundary = attr.Value
								}
							}
							if err := annot.Appearance.Items.UnmarshalXML(d, it); err != nil {
								return err
							}
						} else if err := d.Skip(); err != nil {
							return err
						}
					case xml.EndElement:
						if it.Name.Local == "Annot" {
							goto doneAnnot
						}
					}
				}
			doneAnnot:
				a.Annots = append(a.Annots, annot)
			} else if err := d.Skip(); err != nil {
				return err
			}
		case xml.EndElement:
			if t.Name.Local == start.Name.Local {
				return nil
			}
		}
	}
}

type ofdSignaturesXML struct {
	Signatures []struct {
		ID      string `xml:"ID,attr"`
		BaseLoc string `xml:"BaseLoc,attr"`
	} `xml:"Signature"`
}

type ofdSignatureXML struct {
	SignedInfo struct {
		StampAnnots []struct {
			PageRef  string `xml:"PageRef,attr"`
			Boundary string `xml:"Boundary,attr"`
		} `xml:"StampAnnot"`
	} `xml:"SignedInfo"`
	SignedValue string `xml:"SignedValue"`
}

type ofdMediaInfo struct {
	Format   string
	FilePath string
}

type ofdParser struct {
	ctx        context.Context
	pkg        *safehtml.ZIPPackage
	fonts      map[string]string
	medias     map[string]ofdMediaInfo
	composites map[string]ofdCompositeUnitXML
	templates  map[string]struct {
		path   string
		zOrder string
	}
	images     *safehtml.ImageStore
	objectCnt  int
}

func Render(ctx context.Context, input *os.File, output io.Writer, maxArtifact int64) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	info, err := input.Stat()
	if err != nil {
		return 0, err
	}
	pkg, err := safehtml.OpenSafeZIPPackage(input, info.Size(), maxOFDEntries, maxOFDUncompressed)
	if err != nil {
		return 0, err
	}
	rootRaw, err := pkg.ReadFile("OFD.xml", maxOFDXMLBytes)
	if err != nil {
		return 0, errors.New("missing OFD.xml")
	}
	if err := safehtml.CheckSafeXML(rootRaw, false, 64); err != nil {
		return 0, fmt.Errorf("invalid OFD.xml: %w", err)
	}
	var root ofdRootXML
	if err := xml.Unmarshal(rootRaw, &root); err != nil || len(root.DocBodies) == 0 {
		return 0, errors.New("invalid OFD root document")
	}
	body := root.DocBodies[0]
	docRootPath := safehtml.CleanZipRelativePath(body.DocRoot)
	if docRootPath == "" {
		return 0, errors.New("missing OFD DocRoot")
	}
	docRaw, err := pkg.ReadFile(docRootPath, maxOFDXMLBytes)
	if err != nil {
		return 0, errors.New("missing OFD Document.xml")
	}
	if err := safehtml.CheckSafeXML(docRaw, false, 64); err != nil {
		return 0, fmt.Errorf("invalid OFD Document.xml: %w", err)
	}
	var docXML ofdDocXML
	if err := xml.Unmarshal(docRaw, &docXML); err != nil {
		return 0, errors.New("invalid OFD Document.xml structure")
	}
	if len(docXML.Pages.Pages) == 0 {
		return 0, errors.New("OFD document has no pages")
	}
	if len(docXML.Pages.Pages) > maxOFDPages {
		return 0, common.ErrUploadTooLarge
	}

	p := &ofdParser{
		ctx:        ctx,
		pkg:        pkg,
		fonts:      make(map[string]string),
		medias:     make(map[string]ofdMediaInfo),
		composites: make(map[string]ofdCompositeUnitXML),
		templates: make(map[string]struct {
			path   string
			zOrder string
		}),
		images: safehtml.NewImageStore(),
	}

	// Load PublicRes and DocumentRes
	for _, resLoc := range append(docXML.CommonData.PublicRes, docXML.CommonData.DocumentRes...) {
		resPath := safehtml.ResolveZipPath(docRootPath, resLoc)
		if resPath != "" {
			_ = p.loadResource(resPath)
		}
	}
	for _, tpl := range docXML.CommonData.TemplatePages {
		if tpl.ID != "" && tpl.BaseLoc != "" {
			p.templates[tpl.ID] = struct {
				path   string
				zOrder string
			}{
				path:   safehtml.ResolveZipPath(docRootPath, tpl.BaseLoc),
				zOrder: tpl.ZOrder,
			}
		}
	}

	// Load optional page annotations map: pageID -> annotation XML path
	pageAnnots := make(map[string]string)
	if docXML.Annotations != "" {
		annotsIndexPath := safehtml.ResolveZipPath(docRootPath, docXML.Annotations)
		if raw, err := pkg.ReadFile(annotsIndexPath, maxOFDXMLBytes); err == nil && safehtml.CheckSafeXML(raw, false, 64) == nil {
			var idx ofdAnnotationsXML
			if xml.Unmarshal(raw, &idx) == nil {
				for _, entry := range idx.Pages {
					if entry.PageID != "" && entry.FileLoc != "" {
						pageAnnots[entry.PageID] = safehtml.ResolveZipPath(annotsIndexPath, entry.FileLoc)
					}
				}
			}
		}
	}

	// Load optional electronic signatures & stamp seals
	sigCount := 0
	pageStamps := make(map[string][]ofdElement)
	if body.Signatures != "" {
		sigsPath := safehtml.CleanZipRelativePath(body.Signatures)
		if raw, err := pkg.ReadFile(sigsPath, maxOFDXMLBytes); err == nil && safehtml.CheckSafeXML(raw, false, 64) == nil {
			var sigs ofdSignaturesXML
			if xml.Unmarshal(raw, &sigs) == nil {
				sigCount = len(sigs.Signatures)
				for _, sig := range sigs.Signatures {
					sigXMLPath := safehtml.ResolveZipPath(sigsPath, sig.BaseLoc)
					p.collectSignatureStamps(sigXMLPath, pageStamps)
				}
			}
		}
	}

	defaultW, defaultH := 210.0, 297.0
	if box, ok := parseOFDBox(docXML.CommonData.PageArea.PhysicalBox); ok {
		defaultW, defaultH = box[2], box[3]
	}

	result := ofdDocument{
		Title:          strings.TrimSpace(body.DocInfo.Title),
		Author:         strings.TrimSpace(body.DocInfo.Author),
		Creator:        strings.TrimSpace(body.DocInfo.Creator),
		DocID:          strings.TrimSpace(body.DocInfo.DocID),
		CreationDate:   strings.TrimSpace(body.DocInfo.CreationDate),
		HasSignatures:  sigCount > 0,
		SignatureCount: sigCount,
		Pages:          make([]ofdPage, 0, len(docXML.Pages.Pages)),
	}

	for _, pageRef := range docXML.Pages.Pages {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		pagePath := safehtml.ResolveZipPath(docRootPath, pageRef.BaseLoc)
		pageRaw, err := pkg.ReadFile(pagePath, maxOFDXMLBytes)
		if err != nil {
			return 0, fmt.Errorf("missing OFD page %s", pageRef.BaseLoc)
		}
		if err := safehtml.CheckSafeXML(pageRaw, false, 64); err != nil {
			return 0, fmt.Errorf("invalid OFD page XML: %w", err)
		}
		var pageXML ofdPageXML
		if err := xml.Unmarshal(pageRaw, &pageXML); err != nil {
			return 0, fmt.Errorf("parse OFD page: %w", err)
		}

		pw, ph := defaultW, defaultH
		if box, ok := parseOFDBox(pageXML.Area.PhysicalBox); ok {
			pw, ph = box[2], box[3]
		}
		if pw <= 0 || ph <= 0 || pw > 5000 || ph > 5000 {
			pw, ph = 210, 297
		}

		var items []ofdElement
		appendTemplate := func(tplID string) error {
			tpl, ok := p.templates[tplID]
			if !ok || tpl.path == "" {
				return nil
			}
			tRaw, err := pkg.ReadFile(tpl.path, maxOFDXMLBytes)
			if err != nil || safehtml.CheckSafeXML(tRaw, false, 64) != nil {
				return nil
			}
			var tPage ofdPageXML
			if xml.Unmarshal(tRaw, &tPage) != nil {
				return nil
			}
			for _, layer := range tPage.Content.Layers {
				if err := p.emitContainer(layer.Items, [2]float64{0, 0}, 0, &items); err != nil {
					return err
				}
			}
			return nil
		}

		// 1. Background templates
		for _, tRef := range pageXML.Templates {
			z := strings.ToLower(tRef.ZOrder)
			if z == "" {
				z = strings.ToLower(p.templates[tRef.TemplateID].zOrder)
			}
			if z == "" || z == "background" {
				if err := appendTemplate(tRef.TemplateID); err != nil {
					return 0, err
				}
			}
		}
		// 2. Body templates
		for _, tRef := range pageXML.Templates {
			z := strings.ToLower(tRef.ZOrder)
			if z == "" {
				z = strings.ToLower(p.templates[tRef.TemplateID].zOrder)
			}
			if z == "body" {
				if err := appendTemplate(tRef.TemplateID); err != nil {
					return 0, err
				}
			}
		}
		// 3. Page layers sorted by Background -> Body -> Foreground
		for _, wantLayer := range []string{"background", "body", "foreground"} {
			for _, layer := range pageXML.Content.Layers {
				lt := strings.ToLower(layer.Type)
				if lt == "" {
					lt = "body"
				}
				if lt != wantLayer {
					continue
				}
				if err := p.emitContainer(layer.Items, [2]float64{0, 0}, 0, &items); err != nil {
					return 0, err
				}
			}
		}
		// 4. Foreground templates
		for _, tRef := range pageXML.Templates {
			z := strings.ToLower(tRef.ZOrder)
			if z == "" {
				z = strings.ToLower(p.templates[tRef.TemplateID].zOrder)
			}
			if z == "foreground" {
				if err := appendTemplate(tRef.TemplateID); err != nil {
					return 0, err
				}
			}
		}
		// 5. Page annotations
		if annotPath, ok := pageAnnots[pageRef.ID]; ok {
			if raw, err := pkg.ReadFile(annotPath, maxOFDXMLBytes); err == nil && safehtml.CheckSafeXML(raw, false, 64) == nil {
				var pa ofdPageAnnotXML
				if xml.Unmarshal(raw, &pa) == nil {
					for _, an := range pa.Annots {
						var off [2]float64
						if b, ok := parseOFDBox(an.Appearance.Boundary); ok {
							off = [2]float64{b[0], b[1]}
						}
						if err := p.emitContainer(an.Appearance.Items, off, 0, &items); err != nil {
							return 0, err
						}
					}
				}
			}
		}
		// 6. Electronic signature stamps
		if stamps := pageStamps[pageRef.ID]; len(stamps) > 0 {
			items = append(items, stamps...)
		}

		result.Pages = append(result.Pages, ofdPage{
			WidthMM:  pw,
			HeightMM: ph,
			Items:    items,
		})
	}

	if len(p.images.Images) > 0 {
		result.Images = p.images.Images
	}

	limit := min(maxArtifact, int64(maxOFDArtifactBytes))
	writer := &common.BoundedWriter{W: output, Remaining: limit}
	if err := json.NewEncoder(writer).Encode(result); err != nil {
		return 0, err
	}
	return limit - writer.Remaining, nil
}

func (p *ofdParser) loadResource(resPath string) error {
	raw, err := p.pkg.ReadFile(resPath, maxOFDXMLBytes)
	if err != nil {
		return err
	}
	if err := safehtml.CheckSafeXML(raw, false, 64); err != nil {
		return err
	}
	var res ofdResXML
	if err := xml.Unmarshal(raw, &res); err != nil {
		return err
	}
	resBase := resPath
	if res.BaseLoc != "" {
		resBase = safehtml.ResolveZipPath(resPath, strings.TrimSuffix(res.BaseLoc, "/")+"/_")
	}
	for _, grp := range res.Fonts {
		for _, f := range grp.Fonts {
			if f.ID != "" {
				name := strings.TrimSpace(f.FamilyName)
				if name == "" {
					name = strings.TrimSpace(f.FontName)
				}
				p.fonts[f.ID] = mapOFDFontFamily(name)
			}
		}
	}
	for _, grp := range res.MultiMedias {
		for _, m := range grp.Items {
			if m.ID != "" && m.MediaFile != "" {
				p.medias[m.ID] = ofdMediaInfo{
					Format:   strings.ToLower(strings.TrimSpace(m.Format)),
					FilePath: safehtml.ResolveZipPath(resBase, m.MediaFile),
				}
			}
		}
	}
	for _, grp := range res.CompositeGraphicUnits {
		for _, c := range grp.Items {
			if c.ID != "" {
				p.composites[c.ID] = c
			}
		}
	}
	return nil
}

func (p *ofdParser) collectSignatureStamps(sigXMLPath string, out map[string][]ofdElement) {
	raw, err := p.pkg.ReadFile(sigXMLPath, maxOFDXMLBytes)
	if err != nil || safehtml.CheckSafeXML(raw, false, 64) != nil {
		return
	}
	var sig ofdSignatureXML
	if xml.Unmarshal(raw, &sig) != nil || len(sig.SignedInfo.StampAnnots) == 0 || sig.SignedValue == "" {
		return
	}
	valPath := safehtml.ResolveZipPath(sigXMLPath, sig.SignedValue)
	valBytes, err := p.pkg.ReadFile(valPath, safehtml.MaxSingleEmbeddedImage)
	if err != nil {
		return
	}
	// Many Chinese SES electronic seals embed a raw PNG image payload inside the ASN.1 SignedValue.
	imgKey := ""
	if pngIdx := bytes.Index(valBytes, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}); pngIdx >= 0 {
		if endIdx := bytes.Index(valBytes[pngIdx:], []byte("IEND")); endIdx >= 0 && pngIdx+endIdx+8 <= len(valBytes) {
			pngSlice := valBytes[pngIdx : pngIdx+endIdx+8]
			if k, ok := p.images.Add(p.ctx, "stamp:"+valPath, "image/png", pngSlice); ok {
				imgKey = k
			}
		}
	}
	if imgKey == "" {
		return
	}
	for _, stamp := range sig.SignedInfo.StampAnnots {
		box, ok := parseOFDBox(stamp.Boundary)
		if !ok || stamp.PageRef == "" {
			continue
		}
		out[stamp.PageRef] = append(out[stamp.PageRef], ofdElement{
			Type:     "image",
			Boundary: box,
			ImageKey: imgKey,
		})
	}
}

func (p *ofdParser) emitContainer(c ofdContainerXML, offset [2]float64, depth int, out *[]ofdElement) error {
	if depth > maxOFDCompositeDepth {
		return nil
	}
	for _, el := range c.Elements {
		if p.objectCnt >= maxOFDObjects {
			return common.ErrUploadTooLarge
		}
		switch el.Kind {
		case "PageBlock":
			if el.Blk != nil {
				if err := p.emitContainer(*el.Blk, offset, depth+1, out); err != nil {
					return err
				}
			}
		case "TextObject":
			p.objectCnt++
			if item, ok := p.convertText(el.Text, offset); ok {
				*out = append(*out, item)
			}
		case "PathObject":
			p.objectCnt++
			if item, ok := p.convertPath(el.Path, offset); ok {
				*out = append(*out, item)
			}
		case "ImageObject":
			p.objectCnt++
			if item, ok := p.convertImage(el.Img, offset); ok {
				*out = append(*out, item)
			}
		case "CompositeObject":
			if el.Comp == nil {
				continue
			}
			unit, ok := p.composites[el.Comp.ResourceID]
			if !ok {
				continue
			}
			nextOff := offset
			if box, ok := parseOFDBox(el.Comp.Boundary); ok {
				nextOff[0] += box[0]
				nextOff[1] += box[1]
			}
			if err := p.emitContainer(unit.Content, nextOff, depth+1, out); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *ofdParser) convertText(obj *ofdTextObjXML, offset [2]float64) (ofdElement, bool) {
	if obj == nil || len(obj.TextCodes) == 0 {
		return ofdElement{}, false
	}
	box, ok := parseOFDBox(obj.Boundary)
	if !ok {
		return ofdElement{}, false
	}
	box[0] += offset[0]
	box[1] += offset[1]

	var runs []ofdTextRun
	for _, tc := range obj.TextCodes {
		glyphs := []rune(tc.Text)
		if len(glyphs) == 0 {
			continue
		}
		dx := expandOFDDelta(tc.DeltaX, len(glyphs))
		dy := expandOFDDelta(tc.DeltaY, len(glyphs))
		if len(dx) == 0 && len(dy) == 0 {
			runs = append(runs, ofdTextRun{X: tc.X, Y: tc.Y, Text: tc.Text})
			continue
		}
		cx, cy := tc.X, tc.Y
		for i, r := range glyphs {
			runs = append(runs, ofdTextRun{X: cx, Y: cy, Text: string(r)})
			if i < len(dx) {
				cx += dx[i]
			}
			if i < len(dy) {
				cy += dy[i]
			}
		}
	}
	if len(runs) == 0 {
		return ofdElement{}, false
	}

	fill := "#000000"
	if strings.EqualFold(obj.Fill, "false") {
		fill = "none"
	} else if obj.FillColor != nil {
		if c := parseOFDColor(obj.FillColor.Value); c != "" {
			fill = c
		}
	}
	stroke := ""
	if strings.EqualFold(obj.Stroke, "true") {
		stroke = "#000000"
		if obj.StrokeColor != nil {
			if c := parseOFDColor(obj.StrokeColor.Value); c != "" {
				stroke = c
			}
		}
	}
	font := p.fonts[obj.Font]
	if font == "" {
		font = "sans-serif"
	}
	size := obj.Size
	if size <= 0 || size > 500 {
		size = 3.5
	}
	hScale := 1.0
	if obj.HScale != "" {
		if v, err := strconv.ParseFloat(strings.TrimSpace(obj.HScale), 64); err == nil && v > 0.05 && v < 20 {
			hScale = v
		}
	}

	return ofdElement{
		Type:       "text",
		Boundary:   box,
		CTM:        parseOFDCTM(obj.CTM),
		Fill:       fill,
		Stroke:     stroke,
		FontFamily: font,
		FontSize:   size,
		FontWeight: obj.Weight,
		Italic:     obj.Italic,
		HScale:     hScale,
		Runs:       runs,
		Alpha:      parseOFDAlpha(obj.Alpha, obj.FillColor),
	}, true
}

func (p *ofdParser) convertPath(obj *ofdPathObjXML, offset [2]float64) (ofdElement, bool) {
	if obj == nil || strings.TrimSpace(obj.AbbreviatedData) == "" {
		return ofdElement{}, false
	}
	box, ok := parseOFDBox(obj.Boundary)
	if !ok {
		return ofdElement{}, false
	}
	box[0] += offset[0]
	box[1] += offset[1]

	svgD := convertOFDPathData(obj.AbbreviatedData)
	if svgD == "" {
		return ofdElement{}, false
	}
	doFill := strings.EqualFold(obj.Fill, "true")
	doStroke := !strings.EqualFold(obj.Stroke, "false")
	if !doFill && !doStroke {
		return ofdElement{}, false
	}
	fill := "none"
	if doFill {
		fill = "#000000"
		if obj.FillColor != nil {
			if c := parseOFDColor(obj.FillColor.Value); c != "" {
				fill = c
			}
		}
	}
	stroke := "none"
	if doStroke {
		stroke = "#000000"
		if obj.StrokeColor != nil {
			if c := parseOFDColor(obj.StrokeColor.Value); c != "" {
				stroke = c
			}
		}
	}
	lw := 0.353 // GB/T 33190 default line width in mm (~1 pt)
	if obj.LineWidth != "" {
		if v, err := strconv.ParseFloat(strings.TrimSpace(obj.LineWidth), 64); err == nil && v >= 0 && v < 200 {
			lw = v
		}
	}
	var dash string
	if fields := strings.Fields(obj.DashPattern); len(fields) > 0 {
		var nums []string
		for _, f := range fields {
			if v, err := strconv.ParseFloat(f, 64); err == nil && v >= 0 && !math.IsNaN(v) && !math.IsInf(v, 0) {
				nums = append(nums, strconv.FormatFloat(v, 'f', -1, 64))
			}
		}
		dash = strings.Join(nums, " ")
	}

	return ofdElement{
		Type:      "path",
		Boundary:  box,
		CTM:       parseOFDCTM(obj.CTM),
		PathData:  svgD,
		Fill:      fill,
		Stroke:    stroke,
		LineWidth: lw,
		DashArray: dash,
		Alpha:     parseOFDAlpha(obj.Alpha, obj.FillColor),
	}, true
}

func (p *ofdParser) convertImage(obj *ofdImageObjXML, offset [2]float64) (ofdElement, bool) {
	if obj == nil || obj.ResourceID == "" {
		return ofdElement{}, false
	}
	box, ok := parseOFDBox(obj.Boundary)
	if !ok {
		return ofdElement{}, false
	}
	box[0] += offset[0]
	box[1] += offset[1]
	media, ok := p.medias[obj.ResourceID]
	if !ok || media.FilePath == "" {
		return ofdElement{}, false
	}
	raw, err := p.pkg.ReadFile(media.FilePath, safehtml.MaxSingleEmbeddedImage)
	if err != nil {
		return ofdElement{}, false
	}
	mimeHint := ""
	switch media.Format {
	case "png":
		mimeHint = "image/png"
	case "jpg", "jpeg":
		mimeHint = "image/jpeg"
	case "gif":
		mimeHint = "image/gif"
	case "webp":
		mimeHint = "image/webp"
	case "svg":
		mimeHint = "image/svg+xml"
	}
	key, ok := p.images.Add(p.ctx, media.FilePath, mimeHint, raw)
	if !ok {
		return ofdElement{}, false
	}
	return ofdElement{
		Type:     "image",
		Boundary: box,
		CTM:      parseOFDCTM(obj.CTM),
		ImageKey: key,
		Alpha:    parseOFDAlpha(obj.Alpha, nil),
	}, true
}

func parseOFDBox(raw string) ([4]float64, bool) {
	fields := strings.Fields(raw)
	if len(fields) != 4 {
		return [4]float64{}, false
	}
	var out [4]float64
	for i, f := range fields {
		v, err := strconv.ParseFloat(f, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return [4]float64{}, false
		}
		out[i] = v
	}
	return out, true
}

func parseOFDCTM(raw string) []float64 {
	fields := strings.Fields(raw)
	if len(fields) != 6 {
		return nil
	}
	out := make([]float64, 6)
	for i, f := range fields {
		v, err := strconv.ParseFloat(f, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return nil
		}
		out[i] = v
	}
	return out
}

func parseOFDColor(raw string) string {
	fields := strings.Fields(raw)
	switch len(fields) {
	case 1:
		v, err := strconv.Atoi(fields[0])
		if err == nil && v >= 0 && v <= 255 {
			return fmt.Sprintf("#%02x%02x%02x", v, v, v)
		}
	case 3:
		r, err1 := strconv.Atoi(fields[0])
		g, err2 := strconv.Atoi(fields[1])
		b, err3 := strconv.Atoi(fields[2])
		if err1 == nil && err2 == nil && err3 == nil {
			return fmt.Sprintf("#%02x%02x%02x", clampByte(r), clampByte(g), clampByte(b))
		}
	case 4:
		// CMYK (0..255 or 0..1)
		c, e1 := strconv.ParseFloat(fields[0], 64)
		m, e2 := strconv.ParseFloat(fields[1], 64)
		y, e3 := strconv.ParseFloat(fields[2], 64)
		k, e4 := strconv.ParseFloat(fields[3], 64)
		if e1 == nil && e2 == nil && e3 == nil && e4 == nil {
			if c > 1 || m > 1 || y > 1 || k > 1 {
				c, m, y, k = c/255, m/255, y/255, k/255
			}
			r := int(math.Round(255 * (1 - c) * (1 - k)))
			g := int(math.Round(255 * (1 - m) * (1 - k)))
			b := int(math.Round(255 * (1 - y) * (1 - k)))
			return fmt.Sprintf("#%02x%02x%02x", clampByte(r), clampByte(g), clampByte(b))
		}
	}
	return ""
}

func parseOFDAlpha(objAlpha string, colorNode *ofdColorXML) float64 {
	raw := strings.TrimSpace(objAlpha)
	if raw == "" && colorNode != nil {
		raw = strings.TrimSpace(colorNode.Alpha)
	}
	if raw == "" {
		return 0 // omitted => opaque (1.0 in viewer)
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v >= 255 {
		return 0
	}
	if v < 0 {
		v = 0
	}
	return math.Round(float64(v)/255.0*1000) / 1000
}

func clampByte(v int) int {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return v
}

func expandOFDDelta(raw string, maxItems int) []float64 {
	tokens := strings.Fields(raw)
	if len(tokens) == 0 {
		return nil
	}
	var out []float64
	for i := 0; i < len(tokens) && len(out) < maxItems; i++ {
		if tokens[i] == "g" && i+2 < len(tokens) {
			cnt, err1 := strconv.Atoi(tokens[i+1])
			val, err2 := strconv.ParseFloat(tokens[i+2], 64)
			i += 2
			if err1 != nil || err2 != nil || cnt <= 0 || math.IsNaN(val) || math.IsInf(val, 0) {
				continue
			}
			for range min(cnt, maxItems-len(out)) {
				out = append(out, val)
			}
			continue
		}
		val, err := strconv.ParseFloat(tokens[i], 64)
		if err == nil && !math.IsNaN(val) && !math.IsInf(val, 0) {
			out = append(out, val)
		}
	}
	return out
}

func convertOFDPathData(abbrev string) string {
	tokens := strings.Fields(abbrev)
	if len(tokens) == 0 {
		return ""
	}
	var parts []string
	takeNums := func(idx, count int) ([]string, int, bool) {
		if idx+count > len(tokens) {
			return nil, idx, false
		}
		nums := make([]string, count)
		for k := range count {
			v, err := strconv.ParseFloat(tokens[idx+k], 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return nil, idx, false
			}
			nums[k] = strconv.FormatFloat(v, 'f', -1, 64)
		}
		return nums, idx + count, true
	}
	for i := 0; i < len(tokens); {
		cmd := tokens[i]
		i++
		switch cmd {
		case "S", "M":
			nums, next, ok := takeNums(i, 2)
			if !ok {
				return strings.Join(parts, " ")
			}
			parts = append(parts, "M", nums[0], nums[1])
			i = next
		case "L":
			nums, next, ok := takeNums(i, 2)
			if !ok {
				return strings.Join(parts, " ")
			}
			parts = append(parts, "L", nums[0], nums[1])
			i = next
		case "Q":
			nums, next, ok := takeNums(i, 4)
			if !ok {
				return strings.Join(parts, " ")
			}
			parts = append(parts, "Q", nums[0], nums[1], nums[2], nums[3])
			i = next
		case "B":
			nums, next, ok := takeNums(i, 6)
			if !ok {
				return strings.Join(parts, " ")
			}
			parts = append(parts, "C", nums[0], nums[1], nums[2], nums[3], nums[4], nums[5])
			i = next
		case "A":
			nums, next, ok := takeNums(i, 7)
			if !ok {
				return strings.Join(parts, " ")
			}
			parts = append(parts, "A", nums[0], nums[1], nums[2], nums[3], nums[4], nums[5], nums[6])
			i = next
		case "C":
			parts = append(parts, "Z")
		default:
			// Ignore unexpected token safely.
		}
	}
	return strings.Join(parts, " ")
}

func mapOFDFontFamily(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "song") || strings.Contains(name, "宋体"):
		return `"Songti SC", "SimSun", "Noto Serif CJK SC", serif`
	case strings.Contains(lower, "kai") || strings.Contains(name, "楷体"):
		return `"Kaiti SC", "KaiTi", "STKaiti", serif`
	case strings.Contains(lower, "fang") || strings.Contains(name, "仿宋"):
		return `"STFangsong", "FangSong", serif`
	case strings.Contains(lower, "hei") || strings.Contains(name, "黑体") || strings.Contains(lower, "yahei") || strings.Contains(name, "雅黑"):
		return `"PingFang SC", "Microsoft YaHei", "SimHei", "Noto Sans CJK SC", sans-serif`
	case strings.Contains(lower, "courier") || strings.Contains(lower, "mono") || strings.Contains(lower, "consolas"):
		return `ui-monospace, SFMono-Regular, Menlo, Consolas, monospace`
	default:
		return `"PingFang SC", "Microsoft YaHei", "Noto Sans CJK SC", system-ui, sans-serif`
	}
}
