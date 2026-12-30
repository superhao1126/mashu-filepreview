package imaging

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/image/tiff"

	"file-preview/backend/internal/preview/common"
	"file-preview/backend/internal/preview/text"
)

const (
	maxImagePixels     = 24_000_000
	maxTIFFPages       = 100
	maxTIFFTotalPixels = 96_000_000
	maxSVGBytes        = 16 << 20
	maxSVGElements     = 200_000
	maxSVGDepth        = 256
	PNGProfile         = "image-png-v1"
	PagesProfile       = "image-pages-v1"
	SVGProfile         = "image-svg-v1"
)

type imagePagesArtifact struct {
	Pages []imagePageEntry `json:"pages"`
}

type imagePageEntry struct {
	Width  int    `json:"width"`
	Height int    `json:"height"`
	MIME   string `json:"mime"`
	Data   string `json:"data"`
}

const svgNamespace = "http://www.w3.org/2000/svg"
const xhtmlNamespace = "http://www.w3.org/1999/xhtml"

var (
	ErrInvalid   = errors.New("unexpected image format or dimensions")
	errUnsafeSVG = errors.New("invalid or unsafe SVG content")
)

func Render(ctx context.Context, input *os.File, format string, output io.Writer, maxBytes int64) (size int64, err error) {
	defer func() {
		if failure := recover(); failure != nil {
			size, err = 0, fmt.Errorf("image decoder failed: %v", failure)
		}
	}()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}

	switch format {
	case "tif":
		cfg, err := tiff.DecodeConfig(input)
		if err != nil || !ValidDimensions(cfg.Width, cfg.Height) {
			return 0, ErrInvalid
		}
		if _, err := input.Seek(0, io.SeekStart); err != nil {
			return 0, err
		}
		img, err := tiff.Decode(input)
		if err != nil {
			return 0, err
		}
		return encodePNGArtifact(ctx, img, output, maxBytes)
	case "ico":
		img, err := decodeICO(ctx, input)
		if err != nil {
			return 0, err
		}
		return encodePNGArtifact(ctx, img, output, maxBytes)
	case "tga":
		img, err := decodeTGA(ctx, input)
		if err != nil {
			return 0, err
		}
		return encodePNGArtifact(ctx, img, output, maxBytes)
	case "svg":
		return renderSVG(ctx, input, output, maxBytes)
	default:
		return 0, fmt.Errorf("unsupported raster render format: %s", format)
	}
}

func CountTIFFPages(f *os.File) int {
	offsets, _, err := tiffPageOffsets(f)
	if err != nil {
		return 0
	}
	return len(offsets)
}

func tiffPageOffsets(f *os.File) ([]int64, binary.ByteOrder, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	fileSize := info.Size()
	if fileSize < 8 {
		return nil, nil, ErrInvalid
	}
	var hdr [8]byte
	if _, err := f.ReadAt(hdr[:], 0); err != nil {
		return nil, nil, ErrInvalid
	}
	var order binary.ByteOrder
	switch {
	case hdr[0] == 'I' && hdr[1] == 'I' && hdr[2] == 42 && hdr[3] == 0:
		order = binary.LittleEndian
	case hdr[0] == 'M' && hdr[1] == 'M' && hdr[2] == 0 && hdr[3] == 42:
		order = binary.BigEndian
	default:
		return nil, nil, ErrInvalid
	}

	seen := make(map[int64]bool)
	var offsets []int64
	next := int64(order.Uint32(hdr[4:8]))
	for next != 0 {
		if len(offsets) >= maxTIFFPages || seen[next] || next < 8 || next+2 > fileSize {
			return nil, nil, ErrInvalid
		}
		seen[next] = true
		offsets = append(offsets, next)

		var countBuf [2]byte
		if _, err := f.ReadAt(countBuf[:], next); err != nil {
			return nil, nil, ErrInvalid
		}
		numEntries := int64(order.Uint16(countBuf[:]))
		nextPtrPos := next + 2 + numEntries*12
		if nextPtrPos+4 > fileSize {
			return nil, nil, ErrInvalid
		}
		var nextBuf [4]byte
		if _, err := f.ReadAt(nextBuf[:], nextPtrPos); err != nil {
			return nil, nil, ErrInvalid
		}
		next = int64(order.Uint32(nextBuf[:]))
	}
	if len(offsets) == 0 {
		return nil, nil, ErrInvalid
	}
	return offsets, order, nil
}

// tiffPageReader wraps a TIFF file and rewrites bytes 4..7 so golang.org/x/image/tiff
// decodes an arbitrary IFD page without copying the underlying file.
type tiffPageReader struct {
	src      io.ReaderAt
	size     int64
	offset   int64
	firstIFD [4]byte
}

func (r *tiffPageReader) ReadAt(p []byte, off int64) (int, error) {
	n, err := r.src.ReadAt(p, off)
	if n > 0 && off < 8 && off+int64(n) > 4 {
		for pos := max(off, 4); pos < min(off+int64(n), 8); pos++ {
			p[pos-off] = r.firstIFD[pos-4]
		}
	}
	return n, err
}

func (r *tiffPageReader) Read(p []byte) (int, error) {
	if r.offset >= r.size {
		return 0, io.EOF
	}
	if int64(len(p)) > r.size-r.offset {
		p = p[:r.size-r.offset]
	}
	n, err := r.ReadAt(p, r.offset)
	r.offset += int64(n)
	return n, err
}

func RenderMultiPageTIFF(ctx context.Context, input *os.File, output io.Writer, maxBytes int64) (size int64, err error) {
	defer func() {
		if failure := recover(); failure != nil {
			size, err = 0, fmt.Errorf("multi-page TIFF decoder failed: %v", failure)
		}
	}()
	offsets, order, err := tiffPageOffsets(input)
	if err != nil {
		return 0, err
	}
	info, err := input.Stat()
	if err != nil {
		return 0, err
	}

	artifact := imagePagesArtifact{Pages: make([]imagePageEntry, 0, len(offsets))}
	var totalPixels int64
	var encodedBytes int64
	for _, ifdOff := range offsets {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		var ifdBytes [4]byte
		order.PutUint32(ifdBytes[:], uint32(ifdOff))
		pageReader := &tiffPageReader{src: input, size: info.Size(), firstIFD: ifdBytes}
		cfg, err := tiff.DecodeConfig(pageReader)
		if err != nil || !ValidDimensions(cfg.Width, cfg.Height) {
			return 0, ErrInvalid
		}
		totalPixels += int64(cfg.Width) * int64(cfg.Height)
		if totalPixels > maxTIFFTotalPixels {
			return 0, ErrInvalid
		}
		pageReader.offset = 0
		img, err := tiff.Decode(pageReader)
		if err != nil {
			return 0, err
		}
		var pngBuf bytes.Buffer
		if err := png.Encode(&pngBuf, img); err != nil {
			return 0, err
		}
		b64 := base64.StdEncoding.EncodeToString(pngBuf.Bytes())
		encodedBytes += int64(len(b64))
		if encodedBytes > maxBytes {
			return 0, common.ErrUploadTooLarge
		}
		artifact.Pages = append(artifact.Pages, imagePageEntry{
			Width:  cfg.Width,
			Height: cfg.Height,
			MIME:   "image/png",
			Data:   b64,
		})
	}
	writer := &common.BoundedWriter{W: output, Remaining: maxBytes}
	if err := json.NewEncoder(writer).Encode(artifact); err != nil {
		return 0, err
	}
	return maxBytes - writer.Remaining, nil
}

func ValidDimensions(width, height int) bool {
	return width > 0 && height > 0 && width <= maxImagePixels/height
}

func encodePNGArtifact(ctx context.Context, img image.Image, output io.Writer, maxBytes int64) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	writer := &common.BoundedWriter{W: output, Remaining: maxBytes}
	if err := png.Encode(writer, img); err != nil {
		return 0, err
	}
	return maxBytes - writer.Remaining, nil
}

func decodeICO(ctx context.Context, f *os.File) (image.Image, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	fileSize := info.Size()
	if fileSize < 6+16 {
		return nil, ErrInvalid
	}
	var hdr [6]byte
	if _, err := f.ReadAt(hdr[:], 0); err != nil {
		return nil, err
	}
	reserved := binary.LittleEndian.Uint16(hdr[0:2])
	kind := binary.LittleEndian.Uint16(hdr[2:4])
	count := int(binary.LittleEndian.Uint16(hdr[4:6]))
	if reserved != 0 || kind != 1 || count < 1 || count > 256 {
		return nil, ErrInvalid
	}
	headerEnd := int64(6 + count*16)
	if headerEnd > fileSize {
		return nil, ErrInvalid
	}
	dir := make([]byte, count*16)
	if _, err := f.ReadAt(dir, 6); err != nil {
		return nil, err
	}

	var best image.Image
	bestArea, bestBPP := 0, 0
	for i := range count {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entry := dir[i*16 : (i+1)*16]
		bpp := int(binary.LittleEndian.Uint16(entry[6:8]))
		resSize := int64(binary.LittleEndian.Uint32(entry[8:12]))
		resOffset := int64(binary.LittleEndian.Uint32(entry[12:16]))
		if resSize <= 0 || resOffset < headerEnd || resOffset > fileSize || resSize > fileSize-resOffset {
			return nil, ErrInvalid
		}
		payload := make([]byte, resSize)
		if _, err := io.ReadFull(io.NewSectionReader(f, resOffset, resSize), payload); err != nil {
			return nil, ErrInvalid
		}
		img, area, effBPP, err := decodeICOEntry(payload, bpp)
		if err != nil {
			return nil, err
		}
		if best == nil || area > bestArea || (area == bestArea && effBPP > bestBPP) {
			best, bestArea, bestBPP = img, area, effBPP
		}
	}
	if best == nil {
		return nil, ErrInvalid
	}
	return best, nil
}

func decodeICOEntry(payload []byte, dirBPP int) (image.Image, int, int, error) {
	if len(payload) >= 8 && string(payload[:8]) == "\x89PNG\r\n\x1a\n" {
		cfg, err := png.DecodeConfig(bytes.NewReader(payload))
		if err != nil || !ValidDimensions(cfg.Width, cfg.Height) {
			return nil, 0, 0, ErrInvalid
		}
		img, err := png.Decode(bytes.NewReader(payload))
		if err != nil {
			return nil, 0, 0, ErrInvalid
		}
		effBPP := dirBPP
		if effBPP == 0 {
			effBPP = 32
		}
		return img, cfg.Width * cfg.Height, effBPP, nil
	}
	return decodeICODIB(payload)
}

func decodeICODIB(buf []byte) (image.Image, int, int, error) {
	if len(buf) < 40 {
		return nil, 0, 0, ErrInvalid
	}
	hdrSize := binary.LittleEndian.Uint32(buf[0:4])
	if (hdrSize != 40 && hdrSize != 108 && hdrSize != 124) || int(hdrSize) > len(buf) {
		return nil, 0, 0, ErrInvalid
	}
	width := int(int32(binary.LittleEndian.Uint32(buf[4:8])))
	rawHeight := int(int32(binary.LittleEndian.Uint32(buf[8:12])))
	if width <= 0 || rawHeight <= 0 || rawHeight%2 != 0 {
		return nil, 0, 0, ErrInvalid
	}
	height := rawHeight / 2
	if !ValidDimensions(width, height) {
		return nil, 0, 0, ErrInvalid
	}
	planes := binary.LittleEndian.Uint16(buf[12:14])
	bpp := int(binary.LittleEndian.Uint16(buf[14:16]))
	compression := binary.LittleEndian.Uint32(buf[16:20])
	if compression == 3 && hdrSize > 40 &&
		binary.LittleEndian.Uint32(buf[40:44]) == 0xff0000 &&
		binary.LittleEndian.Uint32(buf[44:48]) == 0xff00 &&
		binary.LittleEndian.Uint32(buf[48:52]) == 0xff &&
		binary.LittleEndian.Uint32(buf[52:56]) == 0xff000000 {
		compression = 0
	}
	if planes != 1 || compression != 0 {
		return nil, 0, 0, ErrInvalid
	}

	var palette []color.NRGBA
	offset := int(hdrSize)
	switch bpp {
	case 1, 4, 8:
		clrUsed := int(binary.LittleEndian.Uint32(buf[32:36]))
		maxColors := 1 << bpp
		if clrUsed == 0 {
			clrUsed = maxColors
		} else if clrUsed > maxColors {
			return nil, 0, 0, ErrInvalid
		}
		paletteBytes := clrUsed * 4
		if offset+paletteBytes > len(buf) {
			return nil, 0, 0, ErrInvalid
		}
		palette = make([]color.NRGBA, clrUsed)
		for i := range clrUsed {
			p := buf[offset+i*4 : offset+(i+1)*4]
			palette[i] = color.NRGBA{R: p[2], G: p[1], B: p[0], A: 0xff}
		}
		offset += paletteBytes
	case 24, 32:
	default:
		return nil, 0, 0, ErrInvalid
	}

	xorStride := ((width*bpp + 31) / 32) * 4
	xorSize := int64(xorStride) * int64(height)
	andStride := ((width + 31) / 32) * 4
	andSize := int64(andStride) * int64(height)
	remLen := int64(len(buf) - offset)
	if xorSize > remLen {
		return nil, 0, 0, ErrInvalid
	}
	xorData := buf[offset : offset+int(xorSize)]
	rem := buf[offset+int(xorSize):]
	var andData []byte
	if int64(len(rem)) >= andSize {
		andData = rem[:int(andSize)]
	} else if len(rem) != 0 || bpp < 32 {
		return nil, 0, 0, ErrInvalid
	}

	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	hasNonZeroAlpha := false
	for y := range height {
		srcRow := xorData[(height-1-y)*xorStride : (height-y)*xorStride]
		dstRow := img.Pix[y*img.Stride : y*img.Stride+width*4]
		for x := range width {
			var c color.NRGBA
			switch bpp {
			case 1:
				idx := int((srcRow[x/8] >> uint(7-(x%8))) & 1)
				if idx >= len(palette) {
					return nil, 0, 0, ErrInvalid
				}
				c = palette[idx]
			case 4:
				idx := int((srcRow[x/2] >> uint(4*(1-(x%2)))) & 0x0f)
				if idx >= len(palette) {
					return nil, 0, 0, ErrInvalid
				}
				c = palette[idx]
			case 8:
				idx := int(srcRow[x])
				if idx >= len(palette) {
					return nil, 0, 0, ErrInvalid
				}
				c = palette[idx]
			case 24:
				p := srcRow[x*3:]
				c = color.NRGBA{R: p[2], G: p[1], B: p[0], A: 0xff}
			case 32:
				p := srcRow[x*4:]
				c = color.NRGBA{R: p[2], G: p[1], B: p[0], A: p[3]}
				if p[3] != 0 {
					hasNonZeroAlpha = true
				}
			}
			dstRow[x*4+0] = c.R
			dstRow[x*4+1] = c.G
			dstRow[x*4+2] = c.B
			dstRow[x*4+3] = c.A
		}
	}

	if andData != nil && (bpp < 32 || !hasNonZeroAlpha) {
		for y := range height {
			maskRow := andData[(height-1-y)*andStride : (height-y)*andStride]
			dstRow := img.Pix[y*img.Stride : y*img.Stride+width*4]
			for x := range width {
				transparent := (maskRow[x/8]>>(7-(x%8)))&1 != 0
				if transparent {
					dstRow[x*4+3] = 0x00
				} else if bpp == 32 && !hasNonZeroAlpha {
					dstRow[x*4+3] = 0xff
				}
			}
		}
	}
	return img, width * height, bpp, nil
}

func renderSVG(ctx context.Context, input *os.File, output io.Writer, maxBytes int64) (int64, error) {
	limit := min(maxBytes, maxSVGBytes)
	data, err := readBoundedSVG(input, limit)
	if err != nil {
		return 0, err
	}
	if err := ValidateSVGBytes(ctx, data); err != nil {
		return 0, err
	}
	writer := &common.BoundedWriter{W: output, Remaining: maxBytes}
	n, err := writer.Write(data)
	if err != nil {
		return 0, err
	}
	return int64(n), nil
}

func ValidateSVG(ctx context.Context, f *os.File) error {
	data, err := readBoundedSVG(f, maxSVGBytes)
	if err != nil {
		return err
	}
	return ValidateSVGBytes(ctx, data)
}

func readBoundedSVG(f *os.File, limit int64) ([]byte, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, common.ErrUploadTooLarge
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	if len(data) == 0 {
		return nil, errUnsafeSVG
	}
	return data, nil
}

func ValidateSVGBytes(ctx context.Context, data []byte) error {
	if len(data) == 0 || !utf8.Valid(data) {
		return errUnsafeSVG
	}
	for i := 0; i < len(data); {
		r, size := utf8.DecodeRune(data[i:])
		if (r == utf8.RuneError && size == 1) || text.IsDisallowedControl(r) {
			return errUnsafeSVG
		}
		i += size
	}

	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Entity = map[string]string{}

	var (
		hasRoot    bool
		rootClosed bool
		elements   int
		stack      []xml.Name
	)
	for count := 0; ; count++ {
		if count&0x3ff == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return errUnsafeSVG
		}
		switch item := tok.(type) {
		case xml.Directive:
			// Reject all DTD / DOCTYPE / ENTITY declarations to block XXE and entity expansion.
			return errUnsafeSVG
		case xml.ProcInst:
			if hasRoot || !strings.EqualFold(item.Target, "xml") {
				return errUnsafeSVG
			}
		case xml.CharData:
			if !hasRoot || rootClosed {
				if len(bytes.TrimSpace(item)) > 0 {
					return errUnsafeSVG
				}
				continue
			}
			if len(stack) > 0 && strings.EqualFold(stack[len(stack)-1].Local, "style") {
				if err := ValidateSVGCSS(string(item)); err != nil {
					return err
				}
			}
		case xml.StartElement:
			if rootClosed {
				return errUnsafeSVG
			}
			elements++
			if elements > maxSVGElements || len(stack)+1 > maxSVGDepth {
				return errUnsafeSVG
			}
			if !hasRoot {
				hasRoot = true
				if item.Name.Local != "svg" || item.Name.Space != svgNamespace {
					return errUnsafeSVG
				}
				if err := ValidateSVGDimensions(item.Attr); err != nil {
					return err
				}
			}
			if err := ValidateSVGElement(item); err != nil {
				return err
			}
			stack = append(stack, item.Name)
		case xml.EndElement:
			if len(stack) == 0 {
				return errUnsafeSVG
			}
			stack = stack[:len(stack)-1]
			if len(stack) == 0 {
				rootClosed = true
			}
		}
	}
	if !hasRoot || !rootClosed || len(stack) != 0 {
		return errUnsafeSVG
	}
	return nil
}

func ValidateSVGElement(elem xml.StartElement) error {
	if strings.EqualFold(elem.Name.Space, xhtmlNamespace) {
		return errUnsafeSVG
	}
	local := strings.ToLower(elem.Name.Local)
	switch local {
	case "script", "foreignobject", "iframe", "frame", "frameset", "object", "embed",
		"applet", "handler", "listener", "base", "link", "meta", "form", "input",
		"textarea", "button", "select", "option", "audio", "video", "canvas",
		"source", "track", "html", "head", "body":
		return errUnsafeSVG
	}

	isSMIL := local == "animate" || local == "animatemotion" || local == "animatetransform" ||
		local == "animatecolor" || local == "set"
	for _, attr := range elem.Attr {
		attrLocal := strings.ToLower(strings.TrimSpace(attr.Name.Local))
		if strings.HasPrefix(attrLocal, "on") {
			return errUnsafeSVG
		}
		switch attrLocal {
		case "style":
			if err := ValidateSVGCSS(attr.Value); err != nil {
				return err
			}
		case "href", "src", "data", "action", "formaction", "poster":
			if err := ValidateSVGReference(attr.Value, local); err != nil {
				return err
			}
		case "attributename":
			if isSMIL {
				target := strings.ToLower(strings.TrimSpace(attr.Value))
				if strings.HasPrefix(target, "on") || target == "href" || target == "xlink:href" ||
					target == "src" || target == "style" || target == "xmlns" {
					return errUnsafeSVG
				}
			}
		case "to", "from", "by", "values":
			if err := ValidateSVGPresentationOrAnimValue(attr.Value); err != nil {
				return err
			}
		case "fill", "stroke", "filter", "clip-path", "mask", "marker-start", "marker-mid", "marker-end", "cursor":
			if err := ValidateSVGCSS(attr.Value); err != nil {
				return err
			}
		default:
			if hasDangerousScheme(attr.Value) {
				return errUnsafeSVG
			}
		}
	}
	return nil
}

func ValidateSVGDimensions(attrs []xml.Attr) error {
	var widthRaw, heightRaw, viewBoxRaw string
	var hasWidth, hasHeight, hasViewBox bool
	for _, attr := range attrs {
		if attr.Name.Space != "" {
			continue
		}
		switch attr.Name.Local {
		case "width":
			widthRaw, hasWidth = attr.Value, true
		case "height":
			heightRaw, hasHeight = attr.Value, true
		case "viewBox":
			viewBoxRaw, hasViewBox = attr.Value, true
		}
	}

	var vbW, vbH float64
	if hasViewBox {
		parts := strings.FieldsFunc(viewBoxRaw, func(r rune) bool {
			return r == ',' || unicode.IsSpace(r)
		})
		if len(parts) != 4 {
			return errUnsafeSVG
		}
		vals := make([]float64, 4)
		for i, p := range parts {
			v, err := strconv.ParseFloat(p, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return errUnsafeSVG
			}
			vals[i] = v
		}
		vbW, vbH = vals[2], vals[3]
		if vbW <= 0 || vbH <= 0 {
			return errUnsafeSVG
		}
	}

	wPx, wFixed, err := parseSVGLength(widthRaw, hasWidth)
	if err != nil {
		return err
	}
	hPx, hFixed, err := parseSVGLength(heightRaw, hasHeight)
	if err != nil {
		return err
	}

	switch {
	case wFixed && hFixed:
		return checkSVGPixels(wPx, hPx)
	case wFixed && hasViewBox:
		return checkSVGPixels(wPx, wPx*(vbH/vbW))
	case hFixed && hasViewBox:
		return checkSVGPixels(hPx*(vbW/vbH), hPx)
	case hasViewBox:
		return checkSVGPixels(vbW, vbH)
	default:
		return nil
	}
}

func parseSVGLength(raw string, present bool) (px float64, fixed bool, err error) {
	if !present {
		return 0, false, nil
	}
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" || s == "auto" || strings.HasSuffix(s, "%") {
		if strings.HasSuffix(s, "%") {
			v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(s, "%")), 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
				return 0, false, errUnsafeSVG
			}
		}
		return 0, false, nil
	}
	factor := 1.0
	for _, unit := range []struct {
		suffix string
		scale  float64
	}{
		{"px", 1},
		{"in", 96},
		{"cm", 96.0 / 2.54},
		{"mm", 96.0 / 25.4},
		{"pt", 96.0 / 72.0},
		{"pc", 16},
		{"q", 96.0 / 101.6},
	} {
		if strings.HasSuffix(s, unit.suffix) {
			factor = unit.scale
			s = strings.TrimSpace(strings.TrimSuffix(s, unit.suffix))
			break
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0, false, errUnsafeSVG
	}
	return v * factor, true, nil
}

func checkSVGPixels(w, h float64) error {
	if math.IsNaN(w) || math.IsNaN(h) || math.IsInf(w, 0) || math.IsInf(h, 0) || w <= 0 || h <= 0 {
		return errUnsafeSVG
	}
	cw, ch := math.Ceil(w), math.Ceil(h)
	if cw > maxImagePixels || ch > maxImagePixels || cw*ch > maxImagePixels {
		return errUnsafeSVG
	}
	return nil
}

func ValidateSVGReference(value, elemLocal string) error {
	compact := stripSpaceAndControl(value)
	lower := strings.ToLower(compact)
	if compact == "" {
		return errUnsafeSVG
	}
	if strings.HasPrefix(compact, "#") {
		return nil
	}
	if hasDangerousScheme(value) {
		return errUnsafeSVG
	}
	if elemLocal == "image" || elemLocal == "feimage" {
		for _, prefix := range []string{
			"data:image/png;", "data:image/jpeg;", "data:image/jpg;",
			"data:image/gif;", "data:image/webp;", "data:image/bmp;",
		} {
			if strings.HasPrefix(lower, prefix) {
				return nil
			}
		}
		return errUnsafeSVG
	}
	if elemLocal == "a" && (strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")) {
		return nil
	}
	return errUnsafeSVG
}

func ValidateSVGPresentationOrAnimValue(value string) error {
	if hasDangerousScheme(value) {
		return errUnsafeSVG
	}
	return ValidateSVGCSS(value)
}

func ValidateSVGCSS(raw string) error {
	if strings.Contains(raw, "<") {
		return errUnsafeSVG
	}
	normalized := normalizeCSS(raw)
	compact := stripSpaceAndControl(normalized)
	for _, banned := range []string{
		"@import", "@namespace", "javascript:", "vbscript:", "expression(",
		"-moz-binding", "behavior:", "data:text/", "data:application/", "data:image/svg",
	} {
		if strings.Contains(compact, banned) {
			return errUnsafeSVG
		}
	}
	for rest := normalized; ; {
		idx := strings.Index(rest, "url(")
		if idx < 0 {
			break
		}
		rest = rest[idx+4:]
		end := strings.IndexByte(rest, ')')
		if end < 0 {
			return errUnsafeSVG
		}
		arg := strings.TrimSpace(rest[:end])
		arg = strings.Trim(arg, `"'`)
		arg = strings.TrimSpace(arg)
		if !strings.HasPrefix(arg, "#") {
			return errUnsafeSVG
		}
		rest = rest[end+1:]
	}
	return nil
}

func hasDangerousScheme(raw string) bool {
	compact := strings.ToLower(stripSpaceAndControl(raw))
	for _, scheme := range []string{"javascript:", "vbscript:", "data:text/", "data:application/", "data:image/svg"} {
		if strings.Contains(compact, scheme) {
			return true
		}
	}
	return false
}

func stripSpaceAndControl(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func normalizeCSS(s string) string {
	// Strip /* ... */ comments and decode CSS hex/backslash escapes before scanning.
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); {
		if i+1 < len(s) && s[i] == '/' && s[i+1] == '*' {
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				break
			}
			i += 2 + end + 2
			continue
		}
		if s[i] == '\\' && i+1 < len(s) {
			j := i + 1
			hexDigits := 0
			for j < len(s) && hexDigits < 6 && isHexDigit(s[j]) {
				j++
				hexDigits++
			}
			if hexDigits > 0 {
				code, err := strconv.ParseUint(s[i+1:j], 16, 32)
				if err == nil && code > 0 && code <= unicode.MaxRune && utf8.ValidRune(rune(code)) {
					out.WriteRune(unicode.ToLower(rune(code)))
				}
				if j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\r' || s[j] == '\n' || s[j] == '\f') {
					j++
				}
				i = j
				continue
			}
			out.WriteByte(byte(unicode.ToLower(rune(s[i+1]))))
			i += 2
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		out.WriteRune(unicode.ToLower(r))
		i += size
	}
	return out.String()
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}
