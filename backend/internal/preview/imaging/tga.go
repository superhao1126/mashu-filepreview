package imaging

import (
	"bufio"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"io"
	"os"
)

// decodeTGA validates and decodes uncompressed and RLE Truevision TGA images
// (color-mapped, true-color, and grayscale) within maxImagePixels.
func decodeTGA(ctx context.Context, f *os.File) (image.Image, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	var hdr [18]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return nil, ErrInvalid
	}

	idLen := int(hdr[0])
	colorMapType := hdr[1]
	imageType := hdr[2]
	cmFirst := int(binary.LittleEndian.Uint16(hdr[3:5]))
	cmLen := int(binary.LittleEndian.Uint16(hdr[5:7]))
	cmDepth := int(hdr[7])
	width := int(binary.LittleEndian.Uint16(hdr[12:14]))
	height := int(binary.LittleEndian.Uint16(hdr[14:16]))
	pixelDepth := int(hdr[16])
	descriptor := hdr[17]

	if !ValidDimensions(width, height) {
		return nil, ErrInvalid
	}
	if colorMapType > 1 {
		return nil, ErrInvalid
	}

	var isRLE bool
	baseType := imageType
	switch imageType {
	case 1, 2, 3:
	case 9, 10, 11:
		isRLE = true
		baseType = imageType - 8
	default:
		return nil, ErrInvalid
	}

	switch baseType {
	case 1:
		if colorMapType != 1 || cmLen == 0 || pixelDepth != 8 {
			return nil, ErrInvalid
		}
	case 2:
		if pixelDepth != 16 && pixelDepth != 24 && pixelDepth != 32 {
			return nil, ErrInvalid
		}
	case 3:
		if pixelDepth != 8 && pixelDepth != 16 {
			return nil, ErrInvalid
		}
	}

	reader := bufio.NewReader(f)
	if idLen > 0 {
		if _, err := io.CopyN(io.Discard, reader, int64(idLen)); err != nil {
			return nil, ErrInvalid
		}
	}

	var palette []color.NRGBA
	if colorMapType == 1 {
		cmEntryBytes, ok := tgaDepthBytes(cmDepth)
		if !ok || cmLen <= 0 {
			return nil, ErrInvalid
		}
		palette = make([]color.NRGBA, cmLen)
		var entry [4]byte
		for i := range cmLen {
			if _, err := io.ReadFull(reader, entry[:cmEntryBytes]); err != nil {
				return nil, ErrInvalid
			}
			palette[i] = decodeTGAColor(entry[:cmEntryBytes], cmDepth)
		}
	}

	pixelBytes := pixelDepth / 8
	totalPixels := width * height
	raw := make([]color.NRGBA, totalPixels)
	hasNonZeroAlpha := false

	readPixel := func() (color.NRGBA, error) {
		var buf [4]byte
		if _, err := io.ReadFull(reader, buf[:pixelBytes]); err != nil {
			return color.NRGBA{}, ErrInvalid
		}
		switch baseType {
		case 1:
			idx := int(buf[0]) - cmFirst
			if idx < 0 || idx >= len(palette) {
				return color.NRGBA{}, ErrInvalid
			}
			return palette[idx], nil
		case 2:
			c := decodeTGAColor(buf[:pixelBytes], pixelDepth)
			if pixelDepth == 32 && c.A != 0 {
				hasNonZeroAlpha = true
			}
			return c, nil
		case 3:
			if pixelDepth == 8 {
				return color.NRGBA{R: buf[0], G: buf[0], B: buf[0], A: 0xff}, nil
			}
			if buf[1] != 0 {
				hasNonZeroAlpha = true
			}
			return color.NRGBA{R: buf[0], G: buf[0], B: buf[0], A: buf[1]}, nil
		default:
			return color.NRGBA{}, ErrInvalid
		}
	}

	if !isRLE {
		for i := range totalPixels {
			if i&0x3fff == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			c, err := readPixel()
			if err != nil {
				return nil, err
			}
			raw[i] = c
		}
	} else {
		for written := 0; written < totalPixels; {
			if written&0x3fff == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			packet, err := reader.ReadByte()
			if err != nil {
				return nil, ErrInvalid
			}
			count := int(packet&0x7f) + 1
			if written+count > totalPixels {
				return nil, ErrInvalid
			}
			if packet&0x80 != 0 {
				c, err := readPixel()
				if err != nil {
					return nil, err
				}
				for range count {
					raw[written] = c
					written++
				}
			} else {
				for range count {
					c, err := readPixel()
					if err != nil {
						return nil, err
					}
					raw[written] = c
					written++
				}
			}
		}
	}

	// Many 32-bit TGA encoders leave the alpha byte as 0 when alphaBits == 0.
	alphaBits := descriptor & 0x0f
	forceOpaque := (baseType == 2 && pixelDepth == 32 && alphaBits == 0 && !hasNonZeroAlpha) ||
		(baseType == 3 && pixelDepth == 16 && alphaBits == 0 && !hasNonZeroAlpha)

	topOrigin := descriptor&0x20 != 0
	rightOrigin := descriptor&0x10 != 0
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for row := range height {
		dstY := height - 1 - row
		if topOrigin {
			dstY = row
		}
		dstRow := img.Pix[dstY*img.Stride : dstY*img.Stride+width*4]
		srcBase := row * width
		for col := range width {
			dstX := col
			if rightOrigin {
				dstX = width - 1 - col
			}
			c := raw[srcBase+col]
			if forceOpaque {
				c.A = 0xff
			}
			dstRow[dstX*4+0] = c.R
			dstRow[dstX*4+1] = c.G
			dstRow[dstX*4+2] = c.B
			dstRow[dstX*4+3] = c.A
		}
	}
	return img, nil
}

func tgaDepthBytes(depth int) (int, bool) {
	switch depth {
	case 15, 16:
		return 2, true
	case 24:
		return 3, true
	case 32:
		return 4, true
	default:
		return 0, false
	}
}

func decodeTGAColor(b []byte, depth int) color.NRGBA {
	switch depth {
	case 15, 16:
		v := binary.LittleEndian.Uint16(b[:2])
		r := uint8(((v >> 10) & 0x1f) * 255 / 31)
		g := uint8(((v >> 5) & 0x1f) * 255 / 31)
		b8 := uint8((v & 0x1f) * 255 / 31)
		return color.NRGBA{R: r, G: g, B: b8, A: 0xff}
	case 24:
		return color.NRGBA{R: b[2], G: b[1], B: b[0], A: 0xff}
	case 32:
		return color.NRGBA{R: b[2], G: b[1], B: b[0], A: b[3]}
	default:
		return color.NRGBA{}
	}
}
