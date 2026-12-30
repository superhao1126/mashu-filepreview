package cad

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"strconv"
	"strings"

	"file-preview/backend/internal/preview/common"
)

const (
	maxCADBytes       = 24 << 20
	maxOutputEntities = 120_000
	maxBlockDepth     = 16
	maxRawPairs       = 8_000_000
	maxLineLength     = 1 << 20
)

// Drawing is the compact vector artifact consumed by the frontend Canvas CAD viewer.
type Drawing struct {
	Version     string   `json:"version,omitempty"`
	Units       string   `json:"units,omitempty"`
	Bounds      Bounds   `json:"bounds"`
	Layers      []Layer  `json:"layers"`
	Entities    []Entity `json:"entities"`
	EntityCount int      `json:"entityCount"`
	Truncated   bool     `json:"truncated,omitempty"`
}

type Bounds struct {
	MinX float64 `json:"minX"`
	MinY float64 `json:"minY"`
	MaxX float64 `json:"maxX"`
	MaxY float64 `json:"maxY"`
}

type Layer struct {
	Name    string `json:"name"`
	Color   string `json:"color"`
	Visible bool   `json:"visible"`
	Count   int    `json:"count"`
}

// Entity is a compact normalized CAD entity in world coordinates (Y-up).
// Types:
//   - "L": line [x1, y1, x2, y2]
//   - "P": polyline [x1, y1, x2, y2, ...] (Closed=true for closed loop)
//   - "F": filled polygon [x1, y1, x2, y2, ...]
//   - "C": circle [cx, cy, r]
//   - "A": arc [cx, cy, r, startDeg, endDeg] (CCW in Y-up)
//   - "T": text [x, y, height, rotDeg] + Txt + Align (0=left,1=center,2=right)
//   - "PT": point [x, y]
type Entity struct {
	Type   string    `json:"t"`
	Layer  int       `json:"l"`
	Color  string    `json:"c,omitempty"`
	Data   []float64 `json:"d"`
	Closed bool      `json:"cl,omitempty"`
	Txt    string    `json:"txt,omitempty"`
	Align  int       `json:"al,omitempty"`
}

type dxfPair struct {
	code int
	val  string
}

type dxfReader struct {
	br     *bufio.Reader
	ctx    context.Context
	pairs  int
	peeked *dxfPair
}

func newDXFReader(ctx context.Context, r io.Reader) *dxfReader {
	return &dxfReader{
		br:  bufio.NewReaderSize(r, 64<<10),
		ctx: ctx,
	}
}

func (dr *dxfReader) readLine() (string, error) {
	var buf []byte
	for {
		frag, isPrefix, err := dr.br.ReadLine()
		if len(frag) > 0 {
			if len(buf)+len(frag) > maxLineLength {
				return "", ErrInvalidDXF
			}
			buf = append(buf, frag...)
		}
		if !isPrefix {
			if err != nil {
				if errors.Is(err, io.EOF) && len(buf) > 0 {
					return string(buf), nil
				}
				return "", err
			}
			return string(buf), nil
		}
	}
}

func (dr *dxfReader) next() (dxfPair, error) {
	if dr.peeked != nil {
		p := *dr.peeked
		dr.peeked = nil
		return p, nil
	}
	if dr.pairs&0x3fff == 0 {
		if err := dr.ctx.Err(); err != nil {
			return dxfPair{}, err
		}
	}
	if dr.pairs >= maxRawPairs {
		return dxfPair{}, ErrTooLarge
	}
	for {
		codeLine, err := dr.readLine()
		if err != nil {
			return dxfPair{}, err
		}
		codeLine = strings.TrimSpace(strings.TrimPrefix(codeLine, "\xef\xbb\xbf"))
		if codeLine == "" {
			continue
		}
		code, err := strconv.Atoi(codeLine)
		if err != nil {
			return dxfPair{}, ErrInvalidDXF
		}
		val, err := dr.readLine()
		if err != nil && !errors.Is(err, io.EOF) {
			return dxfPair{}, err
		}
		dr.pairs++
		return dxfPair{code: code, val: val}, nil
	}
}

func (dr *dxfReader) unread(p dxfPair) {
	dr.peeked = &p
}

// 2D affine matrix:
// x' = a*x + b*y + tx
// y' = c*x + d*y + ty
type matrix2D struct {
	a, b, tx float64
	c, d, ty float64
}

func identityMatrix() matrix2D {
	return matrix2D{a: 1, d: 1}
}

func (m matrix2D) mul(n matrix2D) matrix2D {
	return matrix2D{
		a:  m.a*n.a + m.b*n.c,
		b:  m.a*n.b + m.b*n.d,
		tx: m.a*n.tx + m.b*n.ty + m.tx,
		c:  m.c*n.a + m.d*n.c,
		d:  m.c*n.b + m.d*n.d,
		ty: m.c*n.tx + m.d*n.ty + m.ty,
	}
}

func (m matrix2D) apply(x, y float64) (float64, float64) {
	return m.a*x + m.b*y + m.tx, m.c*x + m.d*y + m.ty
}

func (m matrix2D) isUniformPositive() (float64, float64, bool) {
	// Returns (scale, rotationDeg, ok) when m is a pure positive similarity transform (no shear or mirror).
	det := m.a*m.d - m.b*m.c
	if det <= 1e-12 {
		return 0, 0, false
	}
	sx := math.Hypot(m.a, m.c)
	sy := math.Hypot(m.b, m.d)
	if sx < 1e-12 || math.Abs(sx-sy)/sx > 1e-3 {
		return 0, 0, false
	}
	dot := m.a*m.b + m.c*m.d
	if math.Abs(dot)/(sx*sy) > 1e-3 {
		return 0, 0, false
	}
	rot := math.Atan2(m.c, m.a) * 180 / math.Pi
	return sx, rot, true
}

func insertMatrix(insX, insY, sx, sy, rotDeg, baseX, baseY float64) matrix2D {
	if sx == 0 {
		sx = 1
	}
	if sy == 0 {
		sy = 1
	}
	rad := rotDeg * math.Pi / 180
	cosR, sinR := math.Cos(rad), math.Sin(rad)
	tIns := matrix2D{a: 1, d: 1, tx: insX, ty: insY}
	tRot := matrix2D{a: cosR, b: -sinR, c: sinR, d: cosR}
	tScl := matrix2D{a: sx, d: sy}
	tBase := matrix2D{a: 1, d: 1, tx: -baseX, ty: -baseY}
	return tIns.mul(tRot).mul(tScl).mul(tBase)
}

type rawLayer struct {
	name    string
	color   string
	visible bool
}

type rawBlock struct {
	name     string
	baseX    float64
	baseY    float64
	entities []rawEntity
}

type polyVertex struct {
	x, y, bulge float64
}

type hatchLoop struct {
	closed bool
	verts  []polyVertex
}

type rawEntity struct {
	kind       string
	layer      string
	colorACI   int // 0=BYBLOCK, 256=BYLAYER, 1..255=ACI
	trueColor  int // -1 unset
	paperSpace bool

	// Geometry fields
	x1, y1, x2, y2, x3, y3, x4, y4 float64
	hasP4                           bool
	radius                          float64
	startAngle, endAngle            float64
	ratio                           float64
	closed                          bool
	verts                           []polyVertex
	fitPts                          []polyVertex
	knots                           []float64
	degree                          int
	hatchLoops                      []hatchLoop

	// Text fields
	text      string
	height    float64
	rotDeg    float64
	align     int
	hasAlignP bool
	alignX    float64
	alignY    float64

	// Insert / Dimension fields
	blockName string
	scaleX    float64
	scaleY    float64
	rowCount  int
	colCount  int
	rowSpace  float64
	colSpace  float64
	dimText   string
	dimValue  float64
	hasDimVal bool
}

type parsedDXF struct {
	version    string
	codepage   string
	units      int
	hasExtMin  bool
	hasExtMax  bool
	extMinX    float64
	extMinY    float64
	extMaxX    float64
	extMaxY    float64
	layers     map[string]*rawLayer
	layerOrder []string
	blocks     map[string]*rawBlock
	entities   []rawEntity
}

func RenderDXF(ctx context.Context, input *os.File, output io.Writer, maxBytes int64) (size int64, err error) {
	defer func() {
		if failure := recover(); failure != nil {
			size, err = 0, ErrInvalidDXF
		}
	}()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	// Reject binary DXF explicitly.
	var peek [22]byte
	n, _ := io.ReadFull(input, peek[:])
	if n >= 18 && bytes.HasPrefix(peek[:n], []byte("AutoCAD Binary DXF")) {
		return 0, ErrInvalidDXF
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}

	parsed, err := parseDXF(ctx, input)
	if err != nil {
		return 0, err
	}
	drawing, err := buildDrawing(ctx, parsed)
	if err != nil {
		return 0, err
	}

	limit := min(maxBytes, maxCADBytes)
	writer := &common.BoundedWriter{W: output, Remaining: limit}
	if err := json.NewEncoder(writer).Encode(drawing); err != nil {
		if errors.Is(err, common.ErrUploadTooLarge) {
			return 0, ErrTooLarge
		}
		return 0, err
	}
	return limit - writer.Remaining, nil
}

func parseDXF(ctx context.Context, r io.Reader) (*parsedDXF, error) {
	dr := newDXFReader(ctx, r)
	doc := &parsedDXF{
		layers: make(map[string]*rawLayer),
		blocks: make(map[string]*rawBlock),
	}
	foundSection := false

	for {
		p, err := dr.next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if p.code != 0 {
			continue
		}
		tag := strings.ToUpper(strings.TrimSpace(p.val))
		if tag == "EOF" {
			break
		}
		if tag != "SECTION" {
			continue
		}
		secPair, err := dr.next()
		if err != nil {
			return nil, err
		}
		if secPair.code != 2 {
			continue
		}
		foundSection = true
		secName := strings.ToUpper(strings.TrimSpace(secPair.val))
		switch secName {
		case "HEADER":
			if err := parseHeaderSection(dr, doc); err != nil {
				return nil, err
			}
		case "TABLES":
			if err := parseTablesSection(dr, doc); err != nil {
				return nil, err
			}
		case "BLOCKS":
			if err := parseBlocksSection(dr, doc); err != nil {
				return nil, err
			}
		case "ENTITIES":
			ents, err := parseEntitiesUntil(dr, doc.codepage, "ENDSEC")
			if err != nil {
				return nil, err
			}
			doc.entities = append(doc.entities, ents...)
		default:
			if err := skipUntilEndSec(dr); err != nil {
				return nil, err
			}
		}
	}
	if !foundSection {
		return nil, ErrInvalidDXF
	}
	return doc, nil
}

func skipUntilEndSec(dr *dxfReader) error {
	for {
		p, err := dr.next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if p.code == 0 && strings.EqualFold(strings.TrimSpace(p.val), "ENDSEC") {
			return nil
		}
	}
}

func parseHeaderSection(dr *dxfReader, doc *parsedDXF) error {
	var currentVar string
	for {
		p, err := dr.next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if p.code == 0 && strings.EqualFold(strings.TrimSpace(p.val), "ENDSEC") {
			return nil
		}
		if p.code == 9 {
			currentVar = strings.ToUpper(strings.TrimSpace(p.val))
			continue
		}
		switch currentVar {
		case "$ACADVER":
			if p.code == 1 {
				doc.version = strings.TrimSpace(p.val)
			}
		case "$DWGCODEPAGE":
			if p.code == 3 {
				doc.codepage = strings.TrimSpace(p.val)
			}
		case "$INSUNITS":
			if p.code == 70 {
				if v, err := strconv.Atoi(strings.TrimSpace(p.val)); err == nil {
					doc.units = v
				}
			}
		case "$EXTMIN":
			if p.code == 10 {
				if v, ok := parseFloat(p.val); ok {
					doc.extMinX = v
					doc.hasExtMin = true
				}
			} else if p.code == 20 {
				if v, ok := parseFloat(p.val); ok {
					doc.extMinY = v
				}
			}
		case "$EXTMAX":
			if p.code == 10 {
				if v, ok := parseFloat(p.val); ok {
					doc.extMaxX = v
					doc.hasExtMax = true
				}
			} else if p.code == 20 {
				if v, ok := parseFloat(p.val); ok {
					doc.extMaxY = v
				}
			}
		}
	}
}

func parseTablesSection(dr *dxfReader, doc *parsedDXF) error {
	inLayerTable := false
	for {
		p, err := dr.next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if p.code != 0 {
			continue
		}
		tag := strings.ToUpper(strings.TrimSpace(p.val))
		switch tag {
		case "ENDSEC":
			return nil
		case "TABLE":
			tp, err := dr.next()
			if err != nil {
				return err
			}
			inLayerTable = tp.code == 2 && strings.EqualFold(strings.TrimSpace(tp.val), "LAYER")
		case "ENDTAB":
			inLayerTable = false
		case "LAYER":
			if !inLayerTable {
				continue
			}
			layer, err := parseLayerRecord(dr, doc.codepage)
			if err != nil {
				return err
			}
			if layer.name != "" {
				if _, exists := doc.layers[layer.name]; !exists {
					doc.layerOrder = append(doc.layerOrder, layer.name)
				}
				doc.layers[layer.name] = layer
			}
		}
	}
}

func parseLayerRecord(dr *dxfReader, codepage string) (*rawLayer, error) {
	layer := &rawLayer{color: "#ffffff", visible: true}
	aci := 7
	trueColor := -1
	flags := 0
	for {
		p, err := dr.next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if p.code == 0 {
			dr.unread(p)
			break
		}
		switch p.code {
		case 2:
			layer.name = decodeDXFText(strings.TrimSpace(p.val), codepage)
		case 62:
			if v, err := strconv.Atoi(strings.TrimSpace(p.val)); err == nil {
				aci = v
				if v < 0 {
					layer.visible = false
				}
			}
		case 420:
			if v, err := strconv.Atoi(strings.TrimSpace(p.val)); err == nil && v >= 0 {
				trueColor = v
			}
		case 70:
			if v, err := strconv.Atoi(strings.TrimSpace(p.val)); err == nil {
				flags = v
			}
		}
	}
	if flags&1 != 0 { // frozen
		layer.visible = false
	}
	if trueColor >= 0 {
		layer.color = trueColorToHex(trueColor)
	} else {
		layer.color = aciToHex(aci)
	}
	return layer, nil
}

func parseBlocksSection(dr *dxfReader, doc *parsedDXF) error {
	for {
		p, err := dr.next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if p.code != 0 {
			continue
		}
		tag := strings.ToUpper(strings.TrimSpace(p.val))
		if tag == "ENDSEC" {
			return nil
		}
		if tag != "BLOCK" {
			continue
		}
		blk := &rawBlock{}
		for {
			bp, err := dr.next()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			if bp.code == 0 {
				dr.unread(bp)
				break
			}
			switch bp.code {
			case 2:
				blk.name = decodeDXFText(strings.TrimSpace(bp.val), doc.codepage)
			case 10:
				if v, ok := parseFloat(bp.val); ok {
					blk.baseX = v
				}
			case 20:
				if v, ok := parseFloat(bp.val); ok {
					blk.baseY = v
				}
			}
		}
		ents, err := parseEntitiesUntil(dr, doc.codepage, "ENDBLK")
		if err != nil {
			return err
		}
		blk.entities = ents
		// Consume remaining ENDBLK attributes until next code 0.
		for {
			ep, err := dr.next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			if ep.code == 0 {
				dr.unread(ep)
				break
			}
		}
		if blk.name != "" && !strings.EqualFold(blk.name, "*Model_Space") && !strings.EqualFold(blk.name, "*Paper_Space") {
			doc.blocks[blk.name] = blk
		}
	}
}

func parseEntitiesUntil(dr *dxfReader, codepage, stopTag string) ([]rawEntity, error) {
	var entities []rawEntity
	for {
		p, err := dr.next()
		if errors.Is(err, io.EOF) {
			return entities, nil
		}
		if err != nil {
			return nil, err
		}
		if p.code != 0 {
			continue
		}
		kind := strings.ToUpper(strings.TrimSpace(p.val))
		if kind == stopTag || kind == "EOF" || kind == "ENDSEC" {
			return entities, nil
		}
		ent, ok, err := parseSingleEntity(dr, codepage, kind)
		if err != nil {
			return nil, err
		}
		if ok {
			entities = append(entities, ent)
		}
	}
}

func parseSingleEntity(dr *dxfReader, codepage, kind string) (rawEntity, bool, error) {
	switch kind {
	case "POLYLINE":
		return parseClassicPolyline(dr, codepage)
	case "HATCH":
		return parseHatchEntity(dr, codepage)
	}

	ent := rawEntity{
		kind:      kind,
		layer:     "0",
		colorACI:  256, // BYLAYER
		trueColor: -1,
		scaleX:    1,
		scaleY:    1,
		rowCount:  1,
		colCount:  1,
		endAngle:  2 * math.Pi,
		ratio:     1,
	}
	var mtextParts []string
	var curVert *polyVertex
	var curCtrlX, curFitX float64
	hasCtrlX, hasFitX := false, false
	hAlign := 0
	inEllipse := kind == "ELLIPSE"
	if !inEllipse {
		ent.endAngle = 360
	}

	for {
		p, err := dr.next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return rawEntity{}, false, err
		}
		if p.code == 0 {
			dr.unread(p)
			break
		}
		valStr := strings.TrimSpace(p.val)
		switch p.code {
		case 8:
			if name := decodeDXFText(valStr, codepage); name != "" {
				ent.layer = name
			}
		case 62:
			if v, err := strconv.Atoi(valStr); err == nil {
				ent.colorACI = v
			}
		case 420:
			if v, err := strconv.Atoi(valStr); err == nil && v >= 0 {
				ent.trueColor = v
			}
		case 67:
			if v, err := strconv.Atoi(valStr); err == nil && v == 1 {
				ent.paperSpace = true
			}
		case 1:
			txt := decodeDXFText(p.val, codepage)
			if kind == "MTEXT" {
				mtextParts = append(mtextParts, txt)
			} else if kind == "DIMENSION" {
				ent.dimText = txt
			} else {
				ent.text = txt
			}
		case 2:
			ent.blockName = decodeDXFText(valStr, codepage)
		case 3:
			if kind == "MTEXT" {
				mtextParts = append(mtextParts, decodeDXFText(p.val, codepage))
			}
		case 10:
			v, ok := parseFloat(valStr)
			if !ok {
				continue
			}
			switch kind {
			case "LWPOLYLINE", "LEADER":
				ent.verts = append(ent.verts, polyVertex{x: v})
				curVert = &ent.verts[len(ent.verts)-1]
			case "SPLINE":
				curCtrlX = v
				hasCtrlX = true
			default:
				ent.x1 = v
			}
		case 20:
			v, ok := parseFloat(valStr)
			if !ok {
				continue
			}
			switch kind {
			case "LWPOLYLINE", "LEADER":
				if curVert != nil {
					curVert.y = v
				}
			case "SPLINE":
				if hasCtrlX {
					ent.verts = append(ent.verts, polyVertex{x: curCtrlX, y: v})
					hasCtrlX = false
				}
			default:
				ent.y1 = v
			}
		case 11:
			v, ok := parseFloat(valStr)
			if !ok {
				continue
			}
			switch kind {
			case "SPLINE":
				curFitX = v
				hasFitX = true
			case "TEXT":
				ent.alignX = v
				ent.hasAlignP = true
			default:
				ent.x2 = v
			}
		case 21:
			v, ok := parseFloat(valStr)
			if !ok {
				continue
			}
			switch kind {
			case "SPLINE":
				if hasFitX {
					ent.fitPts = append(ent.fitPts, polyVertex{x: curFitX, y: v})
					hasFitX = false
				}
			case "TEXT":
				ent.alignY = v
			default:
				ent.y2 = v
			}
		case 12:
			if v, ok := parseFloat(valStr); ok {
				ent.x3 = v
			}
		case 22:
			if v, ok := parseFloat(valStr); ok {
				ent.y3 = v
			}
		case 13:
			if v, ok := parseFloat(valStr); ok {
				ent.x4 = v
				ent.hasP4 = true
			}
		case 23:
			if v, ok := parseFloat(valStr); ok {
				ent.y4 = v
			}
		case 40:
			if v, ok := parseFloat(valStr); ok {
				switch kind {
				case "CIRCLE", "ARC":
					ent.radius = v
				case "ELLIPSE":
					ent.ratio = v
				case "SPLINE":
					ent.knots = append(ent.knots, v)
				case "TEXT", "MTEXT":
					ent.height = v
				}
			}
		case 41:
			if v, ok := parseFloat(valStr); ok {
				switch kind {
				case "ELLIPSE":
					ent.startAngle = v
				case "INSERT":
					ent.scaleX = v
				}
			}
		case 42:
			if v, ok := parseFloat(valStr); ok {
				switch kind {
				case "LWPOLYLINE":
					if curVert != nil {
						curVert.bulge = v
					}
				case "ELLIPSE":
					ent.endAngle = v
				case "INSERT":
					ent.scaleY = v
				case "DIMENSION":
					ent.dimValue = v
					ent.hasDimVal = true
				}
			}
		case 44:
			if v, ok := parseFloat(valStr); ok {
				ent.colSpace = v
			}
		case 45:
			if v, ok := parseFloat(valStr); ok {
				ent.rowSpace = v
			}
		case 50:
			if v, ok := parseFloat(valStr); ok {
				if kind == "ARC" {
					ent.startAngle = v
				} else {
					ent.rotDeg = v
				}
			}
		case 51:
			if v, ok := parseFloat(valStr); ok && kind == "ARC" {
				ent.endAngle = v
			}
		case 70:
			if v, err := strconv.Atoi(valStr); err == nil {
				switch kind {
				case "LWPOLYLINE":
					ent.closed = v&1 != 0
				case "SPLINE":
					ent.closed = v&1 != 0
				case "INSERT":
					if v > 1 && v <= 500 {
						ent.colCount = v
					}
				}
			}
		case 71:
			if v, err := strconv.Atoi(valStr); err == nil {
				switch kind {
				case "SPLINE":
					ent.degree = v
				case "INSERT":
					if v > 1 && v <= 500 {
						ent.rowCount = v
					}
				case "MTEXT":
					// Attachment point: 1..3 top (L/C/R), 4..6 middle, 7..9 bottom
					if v >= 1 && v <= 9 {
						ent.align = (v - 1) % 3
					}
				}
			}
		case 72:
			if v, err := strconv.Atoi(valStr); err == nil && kind == "TEXT" {
				hAlign = v
			}
		}
	}

	if kind == "MTEXT" {
		ent.text = strings.Join(mtextParts, "")
		if ent.x2 != 0 || ent.y2 != 0 {
			ent.rotDeg = math.Atan2(ent.y2, ent.x2) * 180 / math.Pi
		}
	}
	if kind == "TEXT" {
		if hAlign == 1 || hAlign == 4 {
			ent.align = 1
		} else if hAlign == 2 {
			ent.align = 2
		}
		if hAlign != 0 && ent.hasAlignP {
			ent.x1, ent.y1 = ent.alignX, ent.alignY
		}
	}

	switch kind {
	case "LINE", "LWPOLYLINE", "CIRCLE", "ARC", "ELLIPSE", "SPLINE",
		"SOLID", "TRACE", "3DFACE", "POINT", "TEXT", "MTEXT",
		"INSERT", "DIMENSION", "LEADER":
		return ent, true, nil
	default:
		return rawEntity{}, false, nil
	}
}

func parseClassicPolyline(dr *dxfReader, codepage string) (rawEntity, bool, error) {
	ent := rawEntity{
		kind:      "LWPOLYLINE",
		layer:     "0",
		colorACI:  256,
		trueColor: -1,
	}
	isMesh := false
	for {
		p, err := dr.next()
		if errors.Is(err, io.EOF) {
			return ent, len(ent.verts) >= 2, nil
		}
		if err != nil {
			return rawEntity{}, false, err
		}
		if p.code == 0 {
			dr.unread(p)
			break
		}
		valStr := strings.TrimSpace(p.val)
		switch p.code {
		case 8:
			if name := decodeDXFText(valStr, codepage); name != "" {
				ent.layer = name
			}
		case 62:
			if v, err := strconv.Atoi(valStr); err == nil {
				ent.colorACI = v
			}
		case 420:
			if v, err := strconv.Atoi(valStr); err == nil && v >= 0 {
				ent.trueColor = v
			}
		case 67:
			if v, err := strconv.Atoi(valStr); err == nil && v == 1 {
				ent.paperSpace = true
			}
		case 70:
			if v, err := strconv.Atoi(valStr); err == nil {
				ent.closed = v&1 != 0
				isMesh = v&(16|64) != 0
			}
		}
	}

	// Read VERTEX records until SEQEND.
	for {
		p, err := dr.next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return rawEntity{}, false, err
		}
		if p.code != 0 {
			continue
		}
		tag := strings.ToUpper(strings.TrimSpace(p.val))
		if tag == "SEQEND" {
			// Skip SEQEND trailing properties.
			for {
				sp, err := dr.next()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					return rawEntity{}, false, err
				}
				if sp.code == 0 {
					dr.unread(sp)
					break
				}
			}
			break
		}
		if tag != "VERTEX" {
			dr.unread(p)
			break
		}
		var v polyVertex
		vFlags := 0
		for {
			vp, err := dr.next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return rawEntity{}, false, err
			}
			if vp.code == 0 {
				dr.unread(vp)
				break
			}
			valStr := strings.TrimSpace(vp.val)
			switch vp.code {
			case 10:
				if f, ok := parseFloat(valStr); ok {
					v.x = f
				}
			case 20:
				if f, ok := parseFloat(valStr); ok {
					v.y = f
				}
			case 42:
				if f, ok := parseFloat(valStr); ok {
					v.bulge = f
				}
			case 70:
				if iv, err := strconv.Atoi(valStr); err == nil {
					vFlags = iv
				}
			}
		}
		if !isMesh && vFlags&128 == 0 {
			ent.verts = append(ent.verts, v)
		}
	}
	return ent, len(ent.verts) >= 2, nil
}

func parseHatchEntity(dr *dxfReader, codepage string) (rawEntity, bool, error) {
	ent := rawEntity{
		kind:      "HATCH",
		layer:     "0",
		colorACI:  256,
		trueColor: -1,
	}
	var currentLoop *hatchLoop
	inPolyBoundary := false
	inEdgeBoundary := false
	edgeType := 0
	var curX float64
	hasX := false

	flushLoop := func() {
		if currentLoop != nil && len(currentLoop.verts) >= 2 {
			ent.hatchLoops = append(ent.hatchLoops, *currentLoop)
		}
		currentLoop = nil
	}

	for {
		p, err := dr.next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return rawEntity{}, false, err
		}
		if p.code == 0 {
			dr.unread(p)
			break
		}
		valStr := strings.TrimSpace(p.val)
		switch p.code {
		case 8:
			if name := decodeDXFText(valStr, codepage); name != "" {
				ent.layer = name
			}
		case 62:
			if v, err := strconv.Atoi(valStr); err == nil {
				ent.colorACI = v
			}
		case 420:
			if v, err := strconv.Atoi(valStr); err == nil && v >= 0 {
				ent.trueColor = v
			}
		case 67:
			if v, err := strconv.Atoi(valStr); err == nil && v == 1 {
				ent.paperSpace = true
			}
		case 92:
			// Start of a new boundary path.
			flushLoop()
			flags, _ := strconv.Atoi(valStr)
			inPolyBoundary = flags&2 != 0
			inEdgeBoundary = !inPolyBoundary
			edgeType = 0
			currentLoop = &hatchLoop{closed: true}
			hasX = false
		case 72:
			if inEdgeBoundary {
				edgeType, _ = strconv.Atoi(valStr)
			}
		case 73:
			if inPolyBoundary && currentLoop != nil {
				v, _ := strconv.Atoi(valStr)
				currentLoop.closed = v != 0
			}
		case 10:
			if currentLoop != nil && (inPolyBoundary || (inEdgeBoundary && edgeType == 1)) {
				if f, ok := parseFloat(valStr); ok {
					curX = f
					hasX = true
				}
			}
		case 20:
			if currentLoop != nil && hasX && (inPolyBoundary || (inEdgeBoundary && edgeType == 1)) {
				if f, ok := parseFloat(valStr); ok {
					currentLoop.verts = append(currentLoop.verts, polyVertex{x: curX, y: f})
					hasX = false
				}
			}
		case 42:
			if inPolyBoundary && currentLoop != nil && len(currentLoop.verts) > 0 {
				if f, ok := parseFloat(valStr); ok {
					currentLoop.verts[len(currentLoop.verts)-1].bulge = f
				}
			}
		case 97, 75, 76, 98:
			// Past boundary loops (source boundary objects / hatch pattern / seed points).
			flushLoop()
			inPolyBoundary = false
			inEdgeBoundary = false
		}
	}
	flushLoop()
	return ent, len(ent.hatchLoops) > 0, nil
}

func buildDrawing(ctx context.Context, doc *parsedDXF) (*Drawing, error) {
	// Ensure layer "0" always exists.
	if _, ok := doc.layers["0"]; !ok {
		doc.layers["0"] = &rawLayer{name: "0", color: "#ffffff", visible: true}
		doc.layerOrder = append([]string{"0"}, doc.layerOrder...)
	}

	b := &drawingBuilder{
		ctx:        ctx,
		doc:        doc,
		layerIndex: make(map[string]int, len(doc.layerOrder)),
		layers:     make([]Layer, 0, len(doc.layerOrder)),
		minX:       math.Inf(1),
		minY:       math.Inf(1),
		maxX:       math.Inf(-1),
		maxY:       math.Inf(-1),
	}
	for _, name := range doc.layerOrder {
		rl := doc.layers[name]
		b.layerIndex[name] = len(b.layers)
		b.layers = append(b.layers, Layer{
			Name:    rl.name,
			Color:   rl.color,
			Visible: rl.visible,
		})
	}

	// Prefer model-space entities when both model space and paper space exist.
	hasModelSpace := false
	for _, e := range doc.entities {
		if !e.paperSpace {
			hasModelSpace = true
			break
		}
	}
	for _, e := range doc.entities {
		if hasModelSpace && e.paperSpace {
			continue
		}
		if err := b.emitEntity(e, identityMatrix(), "", "", 0); err != nil {
			return nil, err
		}
		if b.truncated {
			break
		}
	}

	if len(b.entities) == 0 {
		return nil, ErrInvalidDXF
	}

	bounds := Bounds{MinX: b.minX, MinY: b.minY, MaxX: b.maxX, MaxY: b.maxY}
	if !finiteBounds(bounds) {
		if doc.hasExtMin && doc.hasExtMax && doc.extMaxX > doc.extMinX && doc.extMaxY > doc.extMinY {
			bounds = Bounds{MinX: doc.extMinX, MinY: doc.extMinY, MaxX: doc.extMaxX, MaxY: doc.extMaxY}
		} else {
			bounds = Bounds{MinX: 0, MinY: 0, MaxX: 100, MaxY: 100}
		}
	}
	// Avoid degenerate zero-width/zero-height bounds.
	if bounds.MaxX-bounds.MinX < 1e-6 {
		bounds.MinX -= 5
		bounds.MaxX += 5
	}
	if bounds.MaxY-bounds.MinY < 1e-6 {
		bounds.MinY -= 5
		bounds.MaxY += 5
	}

	return &Drawing{
		Version:     versionLabel(doc.version),
		Units:       unitsLabel(doc.units),
		Bounds:      Bounds{MinX: round3(bounds.MinX), MinY: round3(bounds.MinY), MaxX: round3(bounds.MaxX), MaxY: round3(bounds.MaxY)},
		Layers:      b.layers,
		Entities:    b.entities,
		EntityCount: len(b.entities),
		Truncated:   b.truncated,
	}, nil
}

type drawingBuilder struct {
	ctx        context.Context
	doc        *parsedDXF
	layerIndex map[string]int
	layers     []Layer
	entities   []Entity
	truncated  bool
	minX, minY float64
	maxX, maxY float64
}

func (b *drawingBuilder) ensureLayer(name string) int {
	if name == "" {
		name = "0"
	}
	if idx, ok := b.layerIndex[name]; ok {
		return idx
	}
	idx := len(b.layers)
	b.layerIndex[name] = idx
	b.layers = append(b.layers, Layer{Name: name, Color: "#ffffff", Visible: true})
	return idx
}

func (b *drawingBuilder) resolveColor(e rawEntity, layerIdx int, parentColor string) string {
	if e.trueColor >= 0 {
		hex := trueColorToHex(e.trueColor)
		if hex != b.layers[layerIdx].Color {
			return hex
		}
		return ""
	}
	if e.colorACI == 0 { // BYBLOCK
		if parentColor != "" && parentColor != b.layers[layerIdx].Color {
			return parentColor
		}
		return ""
	}
	if e.colorACI == 256 || e.colorACI < 0 { // BYLAYER
		return ""
	}
	hex := aciToHex(e.colorACI)
	if hex == b.layers[layerIdx].Color {
		return ""
	}
	return hex
}

func (b *drawingBuilder) addPointBounds(x, y float64) {
	if !isValidCoord(x) || !isValidCoord(y) {
		return
	}
	if x < b.minX {
		b.minX = x
	}
	if y < b.minY {
		b.minY = y
	}
	if x > b.maxX {
		b.maxX = x
	}
	if y > b.maxY {
		b.maxY = y
	}
}

func (b *drawingBuilder) push(ent Entity, visible bool) {
	if len(b.entities) >= maxOutputEntities {
		b.truncated = true
		return
	}
	b.entities = append(b.entities, ent)
	b.layers[ent.Layer].Count++
	if !visible {
		return
	}
	switch ent.Type {
	case "L", "P", "F", "PT":
		for i := 0; i+1 < len(ent.Data); i += 2 {
			b.addPointBounds(ent.Data[i], ent.Data[i+1])
		}
	case "C":
		if len(ent.Data) >= 3 {
			cx, cy, r := ent.Data[0], ent.Data[1], ent.Data[2]
			b.addPointBounds(cx-r, cy-r)
			b.addPointBounds(cx+r, cy+r)
		}
	case "A":
		if len(ent.Data) >= 5 {
			cx, cy, r, s, e := ent.Data[0], ent.Data[1], ent.Data[2], ent.Data[3], ent.Data[4]
			pts := sampleArc(cx, cy, r, s, e, 16)
			for i := 0; i+1 < len(pts); i += 2 {
				b.addPointBounds(pts[i], pts[i+1])
			}
		}
	case "T":
		if len(ent.Data) >= 3 {
			b.addPointBounds(ent.Data[0], ent.Data[1])
			b.addPointBounds(ent.Data[0], ent.Data[1]+ent.Data[2])
		}
	}
}

func (b *drawingBuilder) emitEntity(e rawEntity, mat matrix2D, parentLayer, parentColor string, depth int) error {
	if b.truncated {
		return nil
	}
	if len(b.entities)&0xfff == 0 {
		if err := b.ctx.Err(); err != nil {
			return err
		}
	}

	effLayer := e.layer
	if effLayer == "" || (effLayer == "0" && parentLayer != "") {
		effLayer = parentLayer
	}
	if effLayer == "" {
		effLayer = "0"
	}
	layerIdx := b.ensureLayer(effLayer)
	visible := b.layers[layerIdx].Visible
	color := b.resolveColor(e, layerIdx, parentColor)
	effectiveHex := color
	if effectiveHex == "" {
		effectiveHex = b.layers[layerIdx].Color
	}

	switch e.kind {
	case "LINE":
		x1, y1 := mat.apply(e.x1, e.y1)
		x2, y2 := mat.apply(e.x2, e.y2)
		if isValidCoord(x1) && isValidCoord(y1) && isValidCoord(x2) && isValidCoord(y2) {
			b.push(Entity{Type: "L", Layer: layerIdx, Color: color, Data: []float64{round3(x1), round3(y1), round3(x2), round3(y2)}}, visible)
		}

	case "LWPOLYLINE", "LEADER":
		pts := expandPolyline(e.verts, e.closed)
		if len(pts) >= 4 {
			out := transformPoints(pts, mat)
			b.push(Entity{Type: "P", Layer: layerIdx, Color: color, Data: out, Closed: e.closed}, visible)
		}

	case "CIRCLE":
		if e.radius <= 0 || !isValidCoord(e.radius) {
			return nil
		}
		if scale, _, ok := mat.isUniformPositive(); ok {
			cx, cy := mat.apply(e.x1, e.y1)
			r := e.radius * scale
			if isValidCoord(cx) && isValidCoord(cy) && isValidCoord(r) {
				b.push(Entity{Type: "C", Layer: layerIdx, Color: color, Data: []float64{round3(cx), round3(cy), round3(r)}}, visible)
			}
		} else {
			pts := sampleArc(e.x1, e.y1, e.radius, 0, 360, 48)
			out := transformPoints(pts, mat)
			b.push(Entity{Type: "P", Layer: layerIdx, Color: color, Data: out, Closed: true}, visible)
		}

	case "ARC":
		if e.radius <= 0 || !isValidCoord(e.radius) {
			return nil
		}
		if scale, rot, ok := mat.isUniformPositive(); ok {
			cx, cy := mat.apply(e.x1, e.y1)
			r := e.radius * scale
			if isValidCoord(cx) && isValidCoord(cy) && isValidCoord(r) {
				b.push(Entity{
					Type:  "A",
					Layer: layerIdx,
					Color: color,
					Data:  []float64{round3(cx), round3(cy), round3(r), round3(e.startAngle + rot), round3(e.endAngle + rot)},
				}, visible)
			}
		} else {
			pts := sampleArc(e.x1, e.y1, e.radius, e.startAngle, e.endAngle, 32)
			out := transformPoints(pts, mat)
			if len(out) >= 4 {
				b.push(Entity{Type: "P", Layer: layerIdx, Color: color, Data: out}, visible)
			}
		}

	case "ELLIPSE":
		pts := sampleEllipse(e.x1, e.y1, e.x2, e.y2, e.ratio, e.startAngle, e.endAngle, 48)
		if len(pts) >= 4 {
			closed := math.Abs(e.endAngle-e.startAngle) >= 2*math.Pi-1e-3
			b.push(Entity{Type: "P", Layer: layerIdx, Color: color, Data: transformPoints(pts, mat), Closed: closed}, visible)
		}

	case "SPLINE":
		pts := sampleSpline(e.verts, e.fitPts, e.knots, e.degree, e.closed)
		if len(pts) >= 4 {
			b.push(Entity{Type: "P", Layer: layerIdx, Color: color, Data: transformPoints(pts, mat), Closed: e.closed}, visible)
		}

	case "SOLID", "TRACE", "3DFACE":
		// DXF SOLID/TRACE orders 4 vertices as 0, 1, 3, 2 (bowtie), whereas 3DFACE is sequential.
		var raw []float64
		if e.kind == "3DFACE" {
			raw = []float64{e.x1, e.y1, e.x2, e.y2, e.x3, e.y3}
			if e.hasP4 && (e.x4 != e.x3 || e.y4 != e.y3) {
				raw = append(raw, e.x4, e.y4)
			}
			b.push(Entity{Type: "P", Layer: layerIdx, Color: color, Data: transformPoints(raw, mat), Closed: true}, visible)
		} else {
			raw = []float64{e.x1, e.y1, e.x2, e.y2}
			if e.hasP4 && (e.x4 != e.x3 || e.y4 != e.y3) {
				raw = append(raw, e.x4, e.y4, e.x3, e.y3)
			} else {
				raw = append(raw, e.x3, e.y3)
			}
			b.push(Entity{Type: "F", Layer: layerIdx, Color: color, Data: transformPoints(raw, mat)}, visible)
		}

	case "HATCH":
		for _, loop := range e.hatchLoops {
			pts := expandPolyline(loop.verts, loop.closed)
			if len(pts) >= 4 {
				b.push(Entity{Type: "P", Layer: layerIdx, Color: color, Data: transformPoints(pts, mat), Closed: loop.closed}, visible)
			}
		}

	case "POINT":
		x, y := mat.apply(e.x1, e.y1)
		if isValidCoord(x) && isValidCoord(y) {
			b.push(Entity{Type: "PT", Layer: layerIdx, Color: color, Data: []float64{round3(x), round3(y)}}, visible)
		}

	case "TEXT", "MTEXT":
		txt := cleanCADText(e.text)
		if txt == "" {
			return nil
		}
		x, y := mat.apply(e.x1, e.y1)
		h := e.height
		if h <= 0 {
			h = 2.5
		}
		sx := math.Hypot(mat.a, mat.c)
		if sx > 0 {
			h *= sx
		}
		rot := e.rotDeg + math.Atan2(mat.c, mat.a)*180/math.Pi
		if isValidCoord(x) && isValidCoord(y) && isValidCoord(h) {
			b.push(Entity{
				Type:  "T",
				Layer: layerIdx,
				Color: color,
				Data:  []float64{round3(x), round3(y), round3(h), round3(rot)},
				Txt:   txt,
				Align: e.align,
			}, visible)
		}

	case "INSERT":
		if depth >= maxBlockDepth {
			return nil
		}
		blk := b.doc.blocks[e.blockName]
		if blk == nil || len(blk.entities) == 0 {
			return nil
		}
		rad := e.rotDeg * math.Pi / 180
		cosR, sinR := math.Cos(rad), math.Sin(rad)
		rows := max(1, e.rowCount)
		cols := max(1, e.colCount)
		for r := range rows {
			for c := range cols {
				dx := float64(c) * e.colSpace
				dy := float64(r) * e.rowSpace
				insX := e.x1 + dx*cosR - dy*sinR
				insY := e.y1 + dx*sinR + dy*cosR
				childMat := mat.mul(insertMatrix(insX, insY, e.scaleX, e.scaleY, e.rotDeg, blk.baseX, blk.baseY))
				for _, child := range blk.entities {
					if err := b.emitEntity(child, childMat, effLayer, effectiveHex, depth+1); err != nil {
						return err
					}
					if b.truncated {
						return nil
					}
				}
			}
		}

	case "DIMENSION":
		if depth < maxBlockDepth && e.blockName != "" {
			if blk := b.doc.blocks[e.blockName]; blk != nil && len(blk.entities) > 0 {
				childMat := mat.mul(insertMatrix(0, 0, 1, 1, 0, blk.baseX, blk.baseY))
				for _, child := range blk.entities {
					if err := b.emitEntity(child, childMat, effLayer, effectiveHex, depth+1); err != nil {
						return err
					}
					if b.truncated {
						return nil
					}
				}
				return nil
			}
		}
		// Fallback when dimension anonymous block is absent: draw definition line + measurement text.
		x1, y1 := mat.apply(e.x1, e.y1)
		x2, y2 := mat.apply(e.x2, e.y2)
		if isValidCoord(x1) && isValidCoord(y1) && isValidCoord(x2) && isValidCoord(y2) {
			b.push(Entity{Type: "L", Layer: layerIdx, Color: color, Data: []float64{round3(x1), round3(y1), round3(x2), round3(y2)}}, visible)
			label := cleanCADText(e.dimText)
			if (label == "" || label == "<>") && e.hasDimVal {
				label = strconv.FormatFloat(round3(e.dimValue), 'f', -1, 64)
			}
			if label != "" {
				b.push(Entity{
					Type:  "T",
					Layer: layerIdx,
					Color: color,
					Data:  []float64{round3(x2), round3(y2), 2.5, 0},
					Txt:   label,
					Align: 1,
				}, visible)
			}
		}
	}
	return nil
}

func expandPolyline(verts []polyVertex, closed bool) []float64 {
	n := len(verts)
	if n < 2 {
		return nil
	}
	out := make([]float64, 0, n*2)
	segCount := n - 1
	if closed {
		segCount = n
	}
	for i := 0; i < segCount; i++ {
		v1 := verts[i]
		v2 := verts[(i+1)%n]
		if i == 0 {
			out = append(out, v1.x, v1.y)
		}
		if math.Abs(v1.bulge) > 1e-6 {
			arcPts := bulgeSegment(v1.x, v1.y, v2.x, v2.y, v1.bulge)
			out = append(out, arcPts...)
		} else if !closed || i < segCount-1 {
			out = append(out, v2.x, v2.y)
		}
	}
	return out
}

func bulgeSegment(x1, y1, x2, y2, bulge float64) []float64 {
	dx, dy := x2-x1, y2-y1
	chord := math.Hypot(dx, dy)
	if chord < 1e-9 {
		return []float64{x2, y2}
	}
	theta := 4 * math.Atan(bulge)
	sinHalf := math.Sin(theta / 2)
	if math.Abs(sinHalf) < 1e-9 {
		return []float64{x2, y2}
	}
	radius := math.Abs(chord / (2 * sinHalf))
	// Center lies along perpendicular bisector at distance d = radius * cos(theta/2) * sign(bulge).
	d := (chord / 2) * (1 - bulge*bulge) / (2 * bulge)
	mx, my := (x1+x2)/2, (y1+y2)/2
	nx, ny := -dy/chord, dx/chord
	cx, cy := mx+nx*d, my+ny*d

	startAng := math.Atan2(y1-cy, x1-cx)
	steps := max(4, min(32, int(math.Ceil(math.Abs(theta)/(math.Pi/12)))))
	out := make([]float64, 0, steps*2)
	for s := 1; s <= steps; s++ {
		ang := startAng + theta*float64(s)/float64(steps)
		out = append(out, cx+radius*math.Cos(ang), cy+radius*math.Sin(ang))
	}
	return out
}

func sampleArc(cx, cy, r, startDeg, endDeg float64, maxSteps int) []float64 {
	sweep := endDeg - startDeg
	for sweep <= 0 {
		sweep += 360
	}
	if sweep > 360 {
		sweep = 360
	}
	steps := max(6, min(maxSteps, int(math.Ceil(sweep/10))))
	out := make([]float64, 0, (steps+1)*2)
	for i := 0; i <= steps; i++ {
		ang := (startDeg + sweep*float64(i)/float64(steps)) * math.Pi / 180
		out = append(out, cx+r*math.Cos(ang), cy+r*math.Sin(ang))
	}
	return out
}

func sampleEllipse(cx, cy, mx, my, ratio, startParam, endParam float64, maxSteps int) []float64 {
	major := math.Hypot(mx, my)
	if major < 1e-9 || ratio <= 0 {
		return nil
	}
	minor := major * ratio
	rot := math.Atan2(my, mx)
	cosR, sinR := math.Cos(rot), math.Sin(rot)
	sweep := endParam - startParam
	if sweep <= 0 {
		sweep += 2 * math.Pi
	}
	if sweep > 2*math.Pi {
		sweep = 2 * math.Pi
	}
	steps := max(12, min(maxSteps, int(math.Ceil(sweep/(math.Pi/18)))))
	out := make([]float64, 0, (steps+1)*2)
	for i := 0; i <= steps; i++ {
		t := startParam + sweep*float64(i)/float64(steps)
		lx := major * math.Cos(t)
		ly := minor * math.Sin(t)
		out = append(out, cx+lx*cosR-ly*sinR, cy+lx*sinR+ly*cosR)
	}
	return out
}

func sampleSpline(ctrl, fit []polyVertex, knots []float64, degree int, closed bool) []float64 {
	// If valid B-spline knots exist for control points, evaluate via Cox-de Boor.
	if len(ctrl) >= 2 && degree >= 1 && degree <= 5 && len(knots) == len(ctrl)+degree+1 {
		uMin := knots[degree]
		uMax := knots[len(knots)-degree-1]
		if uMax > uMin {
			steps := max(12, min(96, len(ctrl)*8))
			out := make([]float64, 0, (steps+1)*2)
			for i := 0; i <= steps; i++ {
				u := uMin + (uMax-uMin)*float64(i)/float64(steps)
				if i == steps {
					u = math.Nextafter(uMax, uMin)
				}
				x, y := evalBSpline(ctrl, knots, degree, u)
				out = append(out, x, y)
			}
			return out
		}
	}
	src := fit
	if len(src) < 2 {
		src = ctrl
	}
	if len(src) < 2 {
		return nil
	}
	out := make([]float64, 0, len(src)*2)
	for _, p := range src {
		out = append(out, p.x, p.y)
	}
	if closed && len(src) >= 3 {
		out = append(out, src[0].x, src[0].y)
	}
	return out
}

func evalBSpline(ctrl []polyVertex, knots []float64, degree int, u float64) (float64, float64) {
	n := len(ctrl) - 1
	k := degree
	for i := degree; i <= n; i++ {
		if u >= knots[i] && u < knots[i+1] {
			k = i
			break
		}
	}
	dx := make([]float64, degree+1)
	dy := make([]float64, degree+1)
	for j := 0; j <= degree; j++ {
		idx := k - degree + j
		if idx < 0 {
			idx = 0
		} else if idx > n {
			idx = n
		}
		dx[j] = ctrl[idx].x
		dy[j] = ctrl[idx].y
	}
	for r := 1; r <= degree; r++ {
		for j := degree; j >= r; j-- {
			left := knots[j+k-degree]
			right := knots[j+1+k-r]
			denom := right - left
			alpha := 0.0
			if math.Abs(denom) > 1e-12 {
				alpha = (u - left) / denom
			}
			dx[j] = (1-alpha)*dx[j-1] + alpha*dx[j]
			dy[j] = (1-alpha)*dy[j-1] + alpha*dy[j]
		}
	}
	return dx[degree], dy[degree]
}

func transformPoints(pts []float64, mat matrix2D) []float64 {
	out := make([]float64, 0, len(pts))
	for i := 0; i+1 < len(pts); i += 2 {
		x, y := mat.apply(pts[i], pts[i+1])
		if isValidCoord(x) && isValidCoord(y) {
			out = append(out, round3(x), round3(y))
		}
	}
	return out
}

func parseFloat(s string) (float64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || !isValidCoord(v) {
		return 0, false
	}
	return v, true
}

func isValidCoord(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && math.Abs(v) < 1e12
}

func finiteBounds(b Bounds) bool {
	return isValidCoord(b.MinX) && isValidCoord(b.MinY) && isValidCoord(b.MaxX) && isValidCoord(b.MaxY) &&
		b.MaxX >= b.MinX && b.MaxY >= b.MinY
}

func round3(v float64) float64 {
	return math.Round(v*1000) / 1000
}

func versionLabel(code string) string {
	if label, ok := knownDWGVersions[strings.ToUpper(strings.TrimSpace(code))]; ok {
		return label
	}
	return strings.TrimSpace(code)
}

func unitsLabel(code int) string {
	switch code {
	case 1:
		return "in"
	case 2:
		return "ft"
	case 4:
		return "mm"
	case 5:
		return "cm"
	case 6:
		return "m"
	default:
		return ""
	}
}
