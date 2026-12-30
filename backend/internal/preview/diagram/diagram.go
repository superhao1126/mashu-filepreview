package diagram

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"strconv"
	"strings"

	"file-preview/backend/internal/preview/common"
	"file-preview/backend/internal/preview/safehtml"
)

const (
	DiagramProfile          = "diagram-v1"
	maxDiagramInputBytes    = 16 << 20
	maxDiagramInflatedBytes = 16 << 20
	maxDiagramPages         = 50
	maxDiagramElements      = 10_000
	maxDiagramArtifactBytes = 8 << 20
)

type diagramDocument struct {
	DiagramType string        `json:"diagram_type"` // "drawio" or "bpmn"
	Pages       []diagramPage `json:"pages"`
}

type diagramPage struct {
	ID     string        `json:"id,omitempty"`
	Name   string        `json:"name"`
	MinX   float64       `json:"min_x"`
	MinY   float64       `json:"min_y"`
	Width  float64       `json:"width"`
	Height float64       `json:"height"`
	Nodes  []diagramNode `json:"nodes"`
	Edges  []diagramEdge `json:"edges"`
}

type diagramNode struct {
	ID          string  `json:"id"`
	Label       string  `json:"label,omitempty"`
	Shape       string  `json:"shape"`
	SubType     string  `json:"sub_type,omitempty"`
	X           float64 `json:"x"`
	Y           float64 `json:"y"`
	Width       float64 `json:"width"`
	Height      float64 `json:"height"`
	Fill        string  `json:"fill,omitempty"`
	Stroke      string  `json:"stroke,omitempty"`
	FontColor   string  `json:"font_color,omitempty"`
	FontSize    float64 `json:"font_size,omitempty"`
	Bold        bool    `json:"bold,omitempty"`
	Dashed      bool    `json:"dashed,omitempty"`
	IsContainer bool    `json:"is_container,omitempty"`
}

type diagramPoint struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type diagramEdge struct {
	ID         string         `json:"id"`
	Source     string         `json:"source,omitempty"`
	Target     string         `json:"target,omitempty"`
	Label      string         `json:"label,omitempty"`
	Points     []diagramPoint `json:"points,omitempty"`
	Stroke     string         `json:"stroke,omitempty"`
	Dashed     bool           `json:"dashed,omitempty"`
	Curved     bool           `json:"curved,omitempty"`
	ArrowEnd   string         `json:"arrow_end,omitempty"`
	ArrowStart string         `json:"arrow_start,omitempty"`
	EdgeKind   string         `json:"edge_kind,omitempty"`
}

func RenderDiagram(ctx context.Context, input *os.File, format string, output io.Writer, maxArtifact int64) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	raw, err := io.ReadAll(io.LimitReader(input, maxDiagramInputBytes+1))
	if err != nil {
		return 0, err
	}
	if int64(len(raw)) > maxDiagramInputBytes {
		return 0, common.ErrUploadTooLarge
	}
	raw = bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
	if err := safehtml.CheckSafeXML(raw, false, 128); err != nil {
		return 0, fmt.Errorf("invalid %s XML: %w", format, err)
	}

	var doc diagramDocument
	switch format {
	case "drawio":
		doc, err = parseDrawio(raw)
	case "bpmn":
		doc, err = parseBPMN(raw)
	default:
		return 0, fmt.Errorf("unsupported diagram format: %s", format)
	}
	if err != nil {
		return 0, err
	}
	if len(doc.Pages) == 0 {
		return 0, fmt.Errorf("%s diagram has no pages", format)
	}

	limit := min(maxArtifact, int64(maxDiagramArtifactBytes))
	writer := &common.BoundedWriter{W: output, Remaining: limit}
	if err := json.NewEncoder(writer).Encode(doc); err != nil {
		return 0, err
	}
	return limit - writer.Remaining, nil
}

// ======================== Draw.io Parser ========================

type mxFileXML struct {
	XMLName  xml.Name       `xml:"mxfile"`
	Diagrams []mxDiagramXML `xml:"diagram"`
}

type mxDiagramXML struct {
	ID       string `xml:"id,attr"`
	Name     string `xml:"name,attr"`
	InnerXML string `xml:",innerxml"`
	Text     string `xml:",chardata"`
}

type mxGraphModelXML struct {
	Root struct {
		Cells []mxCellItem
	} `xml:"root"`
}

type mxCellItem struct {
	ID       string
	Value    string
	Style    string
	Vertex   bool
	Edge     bool
	Parent   string
	Source   string
	Target   string
	Geometry *mxGeometryXML
}

type mxGeometryXML struct {
	X        float64 `xml:"x,attr"`
	Y        float64 `xml:"y,attr"`
	Width    float64 `xml:"width,attr"`
	Height   float64 `xml:"height,attr"`
	Relative string  `xml:"relative,attr"`
	Points   []struct {
		X  float64 `xml:"x,attr"`
		Y  float64 `xml:"y,attr"`
		As string  `xml:"as,attr"`
	} `xml:"mxPoint"`
	Arrays []struct {
		As     string `xml:"as,attr"`
		Points []struct {
			X float64 `xml:"x,attr"`
			Y float64 `xml:"y,attr"`
		} `xml:"mxPoint"`
	} `xml:"Array"`
}

func parseDrawio(raw []byte) (diagramDocument, error) {
	doc := diagramDocument{DiagramType: "drawio"}

	// Check root tag: <mxfile> or standalone <mxGraphModel>.
	rootLocal, err := detectXMLRootLocal(raw)
	if err != nil {
		return doc, err
	}

	switch rootLocal {
	case "mxfile":
		var mx mxFileXML
		if err := xml.Unmarshal(raw, &mx); err != nil {
			return doc, fmt.Errorf("invalid mxfile: %w", err)
		}
		if len(mx.Diagrams) == 0 || len(mx.Diagrams) > maxDiagramPages {
			return doc, errors.New("invalid drawio diagram page count")
		}
		for i, diag := range mx.Diagrams {
			modelBytes, err := decodeDrawioDiagramPayload(diag)
			if err != nil {
				return doc, fmt.Errorf("diagram %d: %w", i+1, err)
			}
			name := safehtml.TruncateSafeString(diag.Name, 200)
			if name == "" {
				name = fmt.Sprintf("页面 %d", i+1)
			}
			page, err := parseMXGraphModel(diag.ID, name, modelBytes)
			if err != nil {
				return doc, err
			}
			doc.Pages = append(doc.Pages, page)
		}
	case "mxGraphModel":
		page, err := parseMXGraphModel("page-1", "画布 1", raw)
		if err != nil {
			return doc, err
		}
		doc.Pages = append(doc.Pages, page)
	default:
		return doc, errors.New("unexpected drawio root element")
	}

	return doc, nil
}

func detectXMLRootLocal(raw []byte) (string, error) {
	dec := xml.NewDecoder(bytes.NewReader(raw))
	dec.Entity = map[string]string{}
	for {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		if se, ok := tok.(xml.StartElement); ok {
			return se.Name.Local, nil
		}
	}
}

func decodeDrawioDiagramPayload(diag mxDiagramXML) ([]byte, error) {
	trimmedInner := strings.TrimSpace(diag.InnerXML)
	if strings.Contains(trimmedInner, "<mxGraphModel") {
		return []byte(trimmedInner), nil
	}
	encoded := strings.TrimSpace(diag.Text)
	if encoded == "" {
		return nil, errors.New("empty drawio diagram")
	}
	compressed, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		compressed, err = base64.RawStdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, errors.New("invalid base64 in drawio diagram")
		}
	}
	fr := flate.NewReader(bytes.NewReader(compressed))
	defer fr.Close()
	inflated, err := io.ReadAll(io.LimitReader(fr, maxDiagramInflatedBytes+1))
	if err != nil {
		return nil, errors.New("failed to inflate drawio diagram")
	}
	if int64(len(inflated)) > maxDiagramInflatedBytes {
		return nil, common.ErrUploadTooLarge
	}
	unescaped, err := url.QueryUnescape(string(inflated))
	if err != nil {
		// Fall back to PathUnescape or raw XML if not URL-encoded.
		if p, perr := url.PathUnescape(string(inflated)); perr == nil {
			unescaped = p
		} else {
			unescaped = string(inflated)
		}
	}
	out := []byte(unescaped)
	if err := safehtml.CheckSafeXML(out, false, 128); err != nil {
		return nil, err
	}
	return out, nil
}

func parseMXGraphModel(pageID, pageName string, raw []byte) (diagramPage, error) {
	cells, err := decodeMXCells(raw)
	if err != nil {
		return diagramPage{}, err
	}
	if len(cells) > maxDiagramElements {
		return diagramPage{}, common.ErrUploadTooLarge
	}

	byID := make(map[string]mxCellItem, len(cells))
	for _, c := range cells {
		if c.ID != "" {
			byID[c.ID] = c
		}
	}

	// Resolve absolute (x, y) coordinates walking up parent containers.
	absPos := make(map[string][2]float64, len(cells))
	var resolvePos func(id string, depth int) [2]float64
	resolvePos = func(id string, depth int) [2]float64 {
		if pos, ok := absPos[id]; ok {
			return pos
		}
		if depth > 32 {
			return [2]float64{}
		}
		c, ok := byID[id]
		if !ok || c.Geometry == nil {
			return [2]float64{}
		}
		var x, y float64
		if c.Geometry.Relative != "1" {
			x, y = c.Geometry.X, c.Geometry.Y
		}
		if c.Parent != "" && c.Parent != "0" && c.Parent != "1" {
			if p, exists := byID[c.Parent]; exists && p.Vertex {
				parentPos := resolvePos(c.Parent, depth+1)
				if c.Geometry.Relative == "1" && p.Geometry != nil {
					x = parentPos[0] + c.Geometry.X*p.Geometry.Width
					y = parentPos[1] + c.Geometry.Y*p.Geometry.Height
				} else {
					x += parentPos[0]
					y += parentPos[1]
				}
			}
		}
		absPos[id] = [2]float64{x, y}
		return [2]float64{x, y}
	}

	// Track which vertices act as parents of other vertices so containers draw first.
	parentSet := make(map[string]bool)
	for _, c := range cells {
		if c.Vertex && c.Parent != "" && c.Parent != "0" && c.Parent != "1" {
			parentSet[c.Parent] = true
		}
	}

	// Map edge child labels (mxCell with style edgeLabel or parent pointing to an edge).
	edgeLabels := make(map[string]string)
	for _, c := range cells {
		if !c.Edge && c.Parent != "" {
			if p, ok := byID[c.Parent]; ok && p.Edge {
				if lbl := safehtml.HTMLToPlainText(c.Value); lbl != "" {
					edgeLabels[c.Parent] = lbl
				}
			}
		}
	}

	var containers, normals []diagramNode
	var edges []diagramEdge

	for _, c := range cells {
		if c.ID == "0" || c.ID == "1" {
			continue
		}
		style := parseDrawioStyle(c.Style)

		if c.Vertex && c.Geometry != nil {
			// Skip edge label helper vertices.
			if p, ok := byID[c.Parent]; ok && p.Edge {
				continue
			}
			pos := resolvePos(c.ID, 0)
			w, h := c.Geometry.Width, c.Geometry.Height
			if w <= 0 {
				w = 80
			}
			if h <= 0 {
				h = 36
			}
			shape := detectDrawioShape(style)
			isContainer := parentSet[c.ID] || shape == "swimlane"
			node := diagramNode{
				ID:          c.ID,
				Label:       safehtml.HTMLToPlainText(c.Value),
				Shape:       shape,
				X:           pos[0],
				Y:           pos[1],
				Width:       w,
				Height:      h,
				Fill:        sanitizeCSSColor(style["fillColor"]),
				Stroke:      sanitizeCSSColor(style["strokeColor"]),
				FontColor:   sanitizeCSSColor(style["fontColor"]),
				FontSize:    parsePositiveFloat(style["fontSize"], 12),
				Bold:        (parseIntDefault(style["fontStyle"], 0) & 1) != 0,
				Dashed:      style["dashed"] == "1",
				IsContainer: isContainer,
			}
			if isContainer {
				containers = append(containers, node)
			} else {
				normals = append(normals, node)
			}
		} else if c.Edge {
			var pts []diagramPoint
			if c.Geometry != nil {
				var srcPt, tgtPt *diagramPoint
				for _, pt := range c.Geometry.Points {
					switch pt.As {
					case "sourcePoint":
						srcPt = &diagramPoint{X: pt.X, Y: pt.Y}
					case "targetPoint":
						tgtPt = &diagramPoint{X: pt.X, Y: pt.Y}
					}
				}
				if srcPt != nil && c.Source == "" {
					pts = append(pts, *srcPt)
				}
				for _, arr := range c.Geometry.Arrays {
					if arr.As == "points" {
						for _, pt := range arr.Points {
							pts = append(pts, diagramPoint{X: pt.X, Y: pt.Y})
						}
					}
				}
				if tgtPt != nil && c.Target == "" {
					pts = append(pts, *tgtPt)
				}
			}
			lbl := safehtml.HTMLToPlainText(c.Value)
			if lbl == "" {
				lbl = edgeLabels[c.ID]
			}
			arrowEnd := "classic"
			if ea := strings.ToLower(style["endArrow"]); ea == "none" {
				arrowEnd = "none"
			} else if ea == "open" {
				arrowEnd = "open"
			}
			arrowStart := "none"
			if sa := strings.ToLower(style["startArrow"]); sa != "" && sa != "none" {
				arrowStart = "classic"
			}
			edges = append(edges, diagramEdge{
				ID:         c.ID,
				Source:     c.Source,
				Target:     c.Target,
				Label:      lbl,
				Points:     pts,
				Stroke:     sanitizeCSSColor(style["strokeColor"]),
				Dashed:     style["dashed"] == "1",
				Curved:     style["curved"] == "1",
				ArrowEnd:   arrowEnd,
				ArrowStart: arrowStart,
			})
		}
	}

	nodes := append(containers, normals...)
	page := diagramPage{
		ID:    safehtml.TruncateSafeString(pageID, 64),
		Name:  pageName,
		Nodes: nodes,
		Edges: edges,
	}
	computeDiagramBounds(&page)
	return page, nil
}

func decodeMXCells(raw []byte) ([]mxCellItem, error) {
	dec := xml.NewDecoder(bytes.NewReader(raw))
	dec.Entity = map[string]string{}
	var cells []mxCellItem
	var pendingObjID, pendingObjLabel string
	inObj := false

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "object", "UserObject":
				inObj = true
				pendingObjID, pendingObjLabel = "", ""
				for _, a := range t.Attr {
					switch a.Name.Local {
					case "id":
						pendingObjID = a.Value
					case "label":
						pendingObjLabel = a.Value
					}
				}
			case "mxCell":
				var item mxCellItem
				for _, a := range t.Attr {
					switch a.Name.Local {
					case "id":
						item.ID = a.Value
					case "value":
						item.Value = a.Value
					case "style":
						item.Style = a.Value
					case "vertex":
						item.Vertex = a.Value == "1"
					case "edge":
						item.Edge = a.Value == "1"
					case "parent":
						item.Parent = a.Value
					case "source":
						item.Source = a.Value
					case "target":
						item.Target = a.Value
					}
				}
				if inObj {
					if item.ID == "" {
						item.ID = pendingObjID
					}
					if item.Value == "" {
						item.Value = pendingObjLabel
					}
				}
				// Read nested <mxGeometry> inside <mxCell>.
				for {
					inner, err := dec.Token()
					if err != nil {
						return nil, err
					}
					switch it := inner.(type) {
					case xml.StartElement:
						if it.Name.Local == "mxGeometry" {
							var geom mxGeometryXML
							if err := dec.DecodeElement(&geom, &it); err != nil {
								return nil, err
							}
							item.Geometry = &geom
						} else if err := dec.Skip(); err != nil {
							return nil, err
						}
					case xml.EndElement:
						if it.Name.Local == "mxCell" {
							goto doneCell
						}
					}
				}
			doneCell:
				cells = append(cells, item)
				if len(cells) > maxDiagramElements {
					return nil, common.ErrUploadTooLarge
				}
			}
		case xml.EndElement:
			if t.Name.Local == "object" || t.Name.Local == "UserObject" {
				inObj = false
				pendingObjID, pendingObjLabel = "", ""
			}
		}
	}
	return cells, nil
}

func parseDrawioStyle(raw string) map[string]string {
	out := make(map[string]string)
	for part := range strings.SplitSeq(raw, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if k, v, ok := strings.Cut(part, "="); ok {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		} else {
			out[part] = "1"
		}
	}
	return out
}

func detectDrawioShape(style map[string]string) string {
	sh := strings.ToLower(style["shape"])
	switch {
	case style["text"] == "1" || sh == "text":
		return "text"
	case style["swimlane"] == "1" || sh == "swimlane":
		return "swimlane"
	case style["ellipse"] == "1" || sh == "ellipse" || strings.Contains(sh, "circle"):
		return "ellipse"
	case style["rhombus"] == "1" || sh == "rhombus":
		return "diamond"
	case strings.Contains(sh, "cylinder") || strings.Contains(sh, "datastore"):
		return "cylinder"
	case sh == "parallelogram" || style["parallelogram"] == "1":
		return "parallelogram"
	case sh == "cloud" || style["cloud"] == "1":
		return "cloud"
	case style["rounded"] == "1":
		return "rounded"
	default:
		return "rect"
	}
}

// ======================== BPMN 2.0 Parser ========================

type bpmnElem struct {
	ID        string
	LocalType string
	Name      string
	SourceRef string
	TargetRef string
	SubType   string
}

type bpmnShapeDI struct {
	BpmnElement string
	X, Y, W, H  float64
}

type bpmnEdgeDI struct {
	BpmnElement string
	Waypoints   []diagramPoint
}

func parseBPMN(raw []byte) (diagramDocument, error) {
	doc := diagramDocument{DiagramType: "bpmn"}
	rootLocal, err := detectXMLRootLocal(raw)
	if err != nil {
		return doc, err
	}
	if rootLocal != "definitions" {
		return doc, errors.New("unexpected BPMN root element (expected definitions)")
	}

	dec := xml.NewDecoder(bytes.NewReader(raw))
	dec.Entity = map[string]string{}

	elements := make(map[string]*bpmnElem)
	var orderedNodes []string
	var orderedEdges []string

	type rawDiag struct {
		id     string
		name   string
		shapes []bpmnShapeDI
		edges  []bpmnEdgeDI
	}
	var diagrams []rawDiag
	var curDiag *rawDiag
	var curEdge *bpmnEdgeDI
	var curTextAnnotID string
	totalSeen := 0

	attrVal := func(attrs []xml.Attr, name string) string {
		for _, a := range attrs {
			if a.Name.Local == name {
				return a.Value
			}
		}
		return ""
	}

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return doc, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			totalSeen++
			if totalSeen > maxDiagramElements*4 {
				return doc, common.ErrUploadTooLarge
			}
			local := t.Name.Local
			switch local {
			case "startEvent", "endEvent", "intermediateCatchEvent", "intermediateThrowEvent", "boundaryEvent",
				"task", "userTask", "serviceTask", "scriptTask", "manualTask", "sendTask", "receiveTask",
				"businessRuleTask", "callActivity", "subProcess",
				"exclusiveGateway", "parallelGateway", "inclusiveGateway", "eventBasedGateway", "complexGateway",
				"participant", "lane", "dataObjectReference", "dataStoreReference", "textAnnotation":
				id := attrVal(t.Attr, "id")
				if id != "" {
					el := &bpmnElem{
						ID:        id,
						LocalType: local,
						Name:      strings.TrimSpace(safehtml.SanitizeText(attrVal(t.Attr, "name"))),
					}
					elements[id] = el
					orderedNodes = append(orderedNodes, id)
					if local == "textAnnotation" {
						curTextAnnotID = id
					}
				}
			case "text":
				if curTextAnnotID != "" {
					var txt string
					if err := dec.DecodeElement(&txt, &t); err == nil && elements[curTextAnnotID] != nil {
						elements[curTextAnnotID].Name = strings.TrimSpace(safehtml.SanitizeText(txt))
					}
				}
			case "sequenceFlow", "messageFlow", "association":
				id := attrVal(t.Attr, "id")
				if id != "" {
					el := &bpmnElem{
						ID:        id,
						LocalType: local,
						Name:      strings.TrimSpace(safehtml.SanitizeText(attrVal(t.Attr, "name"))),
						SourceRef: attrVal(t.Attr, "sourceRef"),
						TargetRef: attrVal(t.Attr, "targetRef"),
					}
					elements[id] = el
					orderedEdges = append(orderedEdges, id)
				}
			case "BPMNDiagram":
				if len(diagrams) >= maxDiagramPages {
					return doc, common.ErrUploadTooLarge
				}
				diagrams = append(diagrams, rawDiag{
					id:   attrVal(t.Attr, "id"),
					name: safehtml.TruncateSafeString(attrVal(t.Attr, "name"), 200),
				})
				curDiag = &diagrams[len(diagrams)-1]
			case "BPMNShape":
				if curDiag != nil {
					ref := attrVal(t.Attr, "bpmnElement")
					shape := bpmnShapeDI{BpmnElement: ref}
					// Read nested <dc:Bounds>
					for {
						inner, err := dec.Token()
						if err != nil {
							return doc, err
						}
						switch it := inner.(type) {
						case xml.StartElement:
							if it.Name.Local == "Bounds" {
								shape.X = parseFloatDefault(attrVal(it.Attr, "x"), 0)
								shape.Y = parseFloatDefault(attrVal(it.Attr, "y"), 0)
								shape.W = parseFloatDefault(attrVal(it.Attr, "width"), 100)
								shape.H = parseFloatDefault(attrVal(it.Attr, "height"), 60)
							}
						case xml.EndElement:
							if it.Name.Local == "BPMNShape" {
								goto doneShape
							}
						}
					}
				doneShape:
					if shape.BpmnElement != "" {
						curDiag.shapes = append(curDiag.shapes, shape)
					}
				}
			case "BPMNEdge":
				if curDiag != nil {
					curDiag.edges = append(curDiag.edges, bpmnEdgeDI{
						BpmnElement: attrVal(t.Attr, "bpmnElement"),
					})
					curEdge = &curDiag.edges[len(curDiag.edges)-1]
				}
			case "waypoint":
				if curEdge != nil {
					curEdge.Waypoints = append(curEdge.Waypoints, diagramPoint{
						X: parseFloatDefault(attrVal(t.Attr, "x"), 0),
						Y: parseFloatDefault(attrVal(t.Attr, "y"), 0),
					})
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "textAnnotation":
				curTextAnnotID = ""
			case "BPMNDiagram":
				curDiag = nil
			case "BPMNEdge":
				curEdge = nil
			}
		}
	}

	if len(elements) == 0 {
		return doc, errors.New("BPMN file contains no process elements")
	}

	if len(diagrams) > 0 {
		for i, d := range diagrams {
			name := d.name
			if name == "" {
				name = fmt.Sprintf("流程图 %d", i+1)
			}
			var containers, normals []diagramNode
			for _, s := range d.shapes {
				el := elements[s.BpmnElement]
				if el == nil {
					continue
				}
				node := makeBPMNNode(el, s.X, s.Y, s.W, s.H)
				if node.IsContainer {
					containers = append(containers, node)
				} else {
					normals = append(normals, node)
				}
			}
			var edges []diagramEdge
			for _, e := range d.edges {
				el := elements[e.BpmnElement]
				if el == nil {
					continue
				}
				edges = append(edges, makeBPMNEdge(el, e.Waypoints))
			}
			if len(containers)+len(normals) == 0 {
				continue
			}
			page := diagramPage{
				ID:    safehtml.TruncateSafeString(d.id, 64),
				Name:  name,
				Nodes: append(containers, normals...),
				Edges: edges,
			}
			computeDiagramBounds(&page)
			doc.Pages = append(doc.Pages, page)
		}
	}

	// Fallback auto-layout when a BPMN file omits BPMNDiagram coordinates.
	if len(doc.Pages) == 0 {
		page := autoLayoutBPMN(elements, orderedNodes, orderedEdges)
		doc.Pages = append(doc.Pages, page)
	}
	return doc, nil
}

func makeBPMNNode(el *bpmnElem, x, y, w, h float64) diagramNode {
	node := diagramNode{
		ID:      el.ID,
		Label:   el.Name,
		SubType: el.LocalType,
		X:       x,
		Y:       y,
		Width:   w,
		Height:  h,
	}
	switch el.LocalType {
	case "startEvent":
		node.Shape = "bpmn-start"
	case "endEvent":
		node.Shape = "bpmn-end"
	case "intermediateCatchEvent", "intermediateThrowEvent", "boundaryEvent":
		node.Shape = "bpmn-intermediate"
	case "exclusiveGateway":
		node.Shape = "bpmn-gateway-xor"
	case "parallelGateway":
		node.Shape = "bpmn-gateway-and"
	case "inclusiveGateway":
		node.Shape = "bpmn-gateway-or"
	case "eventBasedGateway", "complexGateway":
		node.Shape = "bpmn-gateway"
	case "participant":
		node.Shape = "bpmn-pool"
		node.IsContainer = true
	case "lane":
		node.Shape = "bpmn-lane"
		node.IsContainer = true
	case "subProcess":
		node.Shape = "bpmn-subprocess"
		node.IsContainer = true
	case "dataObjectReference", "dataStoreReference":
		node.Shape = "bpmn-data"
	case "textAnnotation":
		node.Shape = "bpmn-annotation"
		node.Dashed = true
	default:
		node.Shape = "bpmn-task"
	}
	return node
}

func makeBPMNEdge(el *bpmnElem, pts []diagramPoint) diagramEdge {
	edge := diagramEdge{
		ID:       el.ID,
		Source:   el.SourceRef,
		Target:   el.TargetRef,
		Label:    el.Name,
		Points:   pts,
		ArrowEnd: "classic",
		EdgeKind: "sequence",
	}
	switch el.LocalType {
	case "messageFlow":
		edge.EdgeKind = "message"
		edge.Dashed = true
		edge.ArrowStart = "circle"
		edge.ArrowEnd = "open"
	case "association":
		edge.EdgeKind = "association"
		edge.Dashed = true
		edge.ArrowEnd = "none"
	}
	return edge
}

func autoLayoutBPMN(elements map[string]*bpmnElem, orderedNodes, orderedEdges []string) diagramPage {
	// Assign horizontal rank via BFS from start events or nodes with in-degree 0.
	adj := make(map[string][]string)
	inDeg := make(map[string]int)
	for _, id := range orderedNodes {
		inDeg[id] = 0
	}
	for _, eid := range orderedEdges {
		e := elements[eid]
		if e != nil && e.SourceRef != "" && e.TargetRef != "" {
			adj[e.SourceRef] = append(adj[e.SourceRef], e.TargetRef)
			inDeg[e.TargetRef]++
		}
	}
	rank := make(map[string]int)
	var queue []string
	for _, id := range orderedNodes {
		if inDeg[id] == 0 {
			queue = append(queue, id)
			rank[id] = 0
		}
	}
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		for _, v := range adj[u] {
			if next := rank[u] + 1; next > rank[v] && next < 200 {
				rank[v] = next
				queue = append(queue, v)
			}
		}
	}

	colRows := make(map[int]int)
	var nodes []diagramNode
	for _, id := range orderedNodes {
		el := elements[id]
		if el == nil || el.LocalType == "participant" || el.LocalType == "lane" {
			continue
		}
		col := rank[id]
		row := colRows[col]
		colRows[col]++
		w, h := 120.0, 64.0
		switch el.LocalType {
		case "startEvent", "endEvent", "intermediateCatchEvent", "intermediateThrowEvent":
			w, h = 40, 40
		case "exclusiveGateway", "parallelGateway", "inclusiveGateway", "eventBasedGateway", "complexGateway":
			w, h = 50, 50
		}
		x := 60 + float64(col)*190 + (120-w)/2
		y := 60 + float64(row)*120 + (64-h)/2
		nodes = append(nodes, makeBPMNNode(el, x, y, w, h))
	}
	var edges []diagramEdge
	for _, eid := range orderedEdges {
		if el := elements[eid]; el != nil {
			edges = append(edges, makeBPMNEdge(el, nil))
		}
	}
	page := diagramPage{Name: "流程图 1", Nodes: nodes, Edges: edges}
	computeDiagramBounds(&page)
	return page
}

func computeDiagramBounds(page *diagramPage) {
	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)
	expand := func(x, y float64) {
		if x < minX {
			minX = x
		}
		if y < minY {
			minY = y
		}
		if x > maxX {
			maxX = x
		}
		if y > maxY {
			maxY = y
		}
	}
	for _, n := range page.Nodes {
		expand(n.X, n.Y)
		expand(n.X+n.Width, n.Y+n.Height)
	}
	for _, e := range page.Edges {
		for _, pt := range e.Points {
			expand(pt.X, pt.Y)
		}
	}
	if math.IsInf(minX, 1) {
		page.MinX, page.MinY, page.Width, page.Height = 0, 0, 600, 400
		return
	}
	const pad = 40.0
	page.MinX = minX - pad
	page.MinY = minY - pad
	page.Width = max(200, (maxX-minX)+pad*2)
	page.Height = max(140, (maxY-minY)+pad*2)
}

func sanitizeCSSColor(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || strings.EqualFold(s, "none") || strings.EqualFold(s, "default") {
		return ""
	}
	if strings.HasPrefix(s, "#") && (len(s) == 4 || len(s) == 7) {
		for _, c := range s[1:] {
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return ""
			}
		}
		return s
	}
	return ""
}

func parsePositiveFloat(raw string, fallback float64) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v > 200 {
		return fallback
	}
	return v
}

func parseFloatDefault(raw string, fallback float64) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return fallback
	}
	return v
}

func parseIntDefault(raw string, fallback int) int {
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return fallback
	}
	return v
}
