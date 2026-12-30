package media

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

var errInvalidMedia = errors.New("invalid or unsupported media file")

// Validate performs strict pure-Go container and header validation for
// supported audio/video formats before publishing artifacts.
func Validate(ctx context.Context, f *os.File, ext string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	size := info.Size()
	if size <= 0 {
		return errInvalidMedia
	}
	switch ext {
	case "wav":
		return validateWAV(ctx, f, size)
	case "mp3":
		return validateMP3(ctx, f, size)
	case "m4a":
		return validateISOBMFF(ctx, f, size, true)
	case "mp4":
		return validateISOBMFF(ctx, f, size, false)
	case "webm":
		return validateWebM(ctx, f, size)
	default:
		return fmt.Errorf("unsupported media format: %s", ext)
	}
}

func validateWAV(ctx context.Context, f *os.File, size int64) error {
	if size < 44 {
		return errInvalidMedia
	}
	var hdr [12]byte
	if _, err := f.ReadAt(hdr[:], 0); err != nil {
		return errInvalidMedia
	}
	if string(hdr[0:4]) != "RIFF" || string(hdr[8:12]) != "WAVE" {
		return errInvalidMedia
	}
	var (
		offset  int64 = 12
		hasFmt  bool
		hasData bool
		chunks  int
	)
	const maxWAVChunks = 2048
	for offset+8 <= size {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunks++
		if chunks > maxWAVChunks {
			return errInvalidMedia
		}
		var ch [8]byte
		if _, err := f.ReadAt(ch[:], offset); err != nil {
			return errInvalidMedia
		}
		id := string(ch[0:4])
		chunkSize := int64(binary.LittleEndian.Uint32(ch[4:8]))
		dataOffset := offset + 8
		if chunkSize < 0 || dataOffset+chunkSize > size {
			return errInvalidMedia
		}
		switch id {
		case "fmt ":
			if chunkSize < 16 {
				return errInvalidMedia
			}
			var fmtBuf [16]byte
			if _, err := f.ReadAt(fmtBuf[:], dataOffset); err != nil {
				return errInvalidMedia
			}
			audioFormat := binary.LittleEndian.Uint16(fmtBuf[0:2])
			channels := binary.LittleEndian.Uint16(fmtBuf[2:4])
			sampleRate := binary.LittleEndian.Uint32(fmtBuf[4:8])
			blockAlign := binary.LittleEndian.Uint16(fmtBuf[12:14])
			if audioFormat == 0 || channels == 0 || channels > 32 ||
				sampleRate < 1000 || sampleRate > 768000 || blockAlign == 0 {
				return errInvalidMedia
			}
			hasFmt = true
		case "data":
			if chunkSize > 0 {
				hasData = true
			}
		}
		next := dataOffset + chunkSize
		if chunkSize%2 == 1 && next < size {
			next++
		}
		if next <= offset {
			return errInvalidMedia
		}
		offset = next
	}
	if !hasFmt || !hasData {
		return errInvalidMedia
	}
	return nil
}

// MPEG Layer III bitrate tables (kbps), indexed by [mpeg1][bitrateIndex].
var mp3BitratesMPEG1 = [16]int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0}
var mp3BitratesMPEG2 = [16]int{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0}

var mp3SampleRates = map[byte][4]int{
	3: {44100, 48000, 32000, 0}, // MPEG-1
	2: {22050, 24000, 16000, 0}, // MPEG-2
	0: {11025, 12000, 8000, 0},  // MPEG-2.5
}

func parseMP3FrameHeader(h [4]byte) (frameLen int64, ok bool) {
	if h[0] != 0xFF || (h[1]&0xE0) != 0xE0 {
		return 0, false
	}
	version := (h[1] >> 3) & 0x03
	if version == 1 { // reserved
		return 0, false
	}
	layer := (h[1] >> 1) & 0x03
	if layer != 1 { // Layer III (MP3)
		return 0, false
	}
	bitrateIdx := (h[2] >> 4) & 0x0F
	if bitrateIdx == 0 || bitrateIdx == 15 {
		return 0, false
	}
	sampleIdx := (h[2] >> 2) & 0x03
	if sampleIdx == 3 {
		return 0, false
	}
	padding := int((h[2] >> 1) & 0x01)
	sampleRate := mp3SampleRates[version][sampleIdx]
	if sampleRate == 0 {
		return 0, false
	}
	var bitrate, coeff int
	if version == 3 {
		bitrate = mp3BitratesMPEG1[bitrateIdx]
		coeff = 144000
	} else {
		bitrate = mp3BitratesMPEG2[bitrateIdx]
		coeff = 72000
	}
	length := (coeff*bitrate)/sampleRate + padding
	if length < 24 {
		return 0, false
	}
	return int64(length), true
}

func validateMP3(ctx context.Context, f *os.File, size int64) error {
	if size < 24 {
		return errInvalidMedia
	}
	var offset int64
	// Skip zero or more leading ID3v2 tags.
	for tagCount := 0; tagCount < 8 && offset+10 <= size; tagCount++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		var hdr [10]byte
		if _, err := f.ReadAt(hdr[:], offset); err != nil {
			return errInvalidMedia
		}
		if string(hdr[0:3]) != "ID3" {
			break
		}
		if hdr[3] == 0xFF || hdr[4] == 0xFF {
			return errInvalidMedia
		}
		if (hdr[6]|hdr[7]|hdr[8]|hdr[9])&0x80 != 0 {
			return errInvalidMedia
		}
		tagSize := int64(hdr[6])<<21 | int64(hdr[7])<<14 | int64(hdr[8])<<7 | int64(hdr[9])
		total := int64(10) + tagSize
		if hdr[5]&0x10 != 0 {
			total += 10 // ID3v2.4 footer
		}
		if offset+total > size {
			return errInvalidMedia
		}
		offset += total
	}
	if offset+24 > size {
		return errInvalidMedia
	}
	// Scan up to 64 KiB after ID3v2 for valid MPEG Layer III frame sync.
	scanLimit := min(size-offset, int64(64<<10))
	buf := make([]byte, scanLimit)
	if _, err := f.ReadAt(buf, offset); err != nil && !errors.Is(err, io.EOF) {
		return errInvalidMedia
	}
	for i := 0; i+4 <= len(buf); i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if buf[i] != 0xFF || (buf[i+1]&0xE0) != 0xE0 {
			continue
		}
		var h [4]byte
		copy(h[:], buf[i:i+4])
		frameLen, ok := parseMP3FrameHeader(h)
		if !ok {
			continue
		}
		frameEnd := offset + int64(i) + frameLen
		if frameEnd > size {
			continue
		}
		// Exact single-frame MP3 or trailing metadata tag (ID3v1 / APE).
		if frameEnd == size {
			return nil
		}
		if size-frameEnd >= 3 {
			var next [8]byte
			n, _ := f.ReadAt(next[:], frameEnd)
			if n >= 3 && (string(next[:3]) == "TAG" || string(next[:3]) == "ID3") {
				return nil
			}
			if n >= 8 && string(next[:8]) == "APETAGEX" {
				return nil
			}
			if n >= 4 {
				var h2 [4]byte
				copy(h2[:], next[:4])
				if nextLen, ok2 := parseMP3FrameHeader(h2); ok2 && frameEnd+nextLen <= size {
					return nil
				}
			}
		}
	}
	return errInvalidMedia
}

var allowedISOBMFFBrands = map[string]bool{
	"isom": true, "iso2": true, "iso3": true, "iso4": true, "iso5": true, "iso6": true,
	"mp41": true, "mp42": true, "avc1": true, "hev1": true, "hvc1": true, "av01": true,
	"dash": true, "msdh": true, "msix": true, "M4A ": true, "M4B ": true, "M4V ": true,
	"qt  ": true, "3gp4": true, "3gp5": true, "3gp6": true, "f4v ": true, "f4a ": true,
}

type isobmffBox struct {
	typ        string
	offset     int64
	headerSize int64
	size       int64
}

func readISOBMFFBox(f *os.File, offset, end int64) (isobmffBox, error) {
	if offset+8 > end {
		return isobmffBox{}, errInvalidMedia
	}
	var hdr [8]byte
	if _, err := f.ReadAt(hdr[:], offset); err != nil {
		return isobmffBox{}, errInvalidMedia
	}
	for _, b := range hdr[4:8] {
		if b < 0x20 || b > 0x7E {
			return isobmffBox{}, errInvalidMedia
		}
	}
	typ := string(hdr[4:8])
	rawSize := binary.BigEndian.Uint32(hdr[0:4])
	var boxSize int64
	var headerSize int64 = 8
	switch rawSize {
	case 0:
		boxSize = end - offset
	case 1:
		if offset+16 > end {
			return isobmffBox{}, errInvalidMedia
		}
		var ext [8]byte
		if _, err := f.ReadAt(ext[:], offset+8); err != nil {
			return isobmffBox{}, errInvalidMedia
		}
		u64 := binary.BigEndian.Uint64(ext[:])
		if u64 < 16 || u64 > uint64(end-offset) {
			return isobmffBox{}, errInvalidMedia
		}
		boxSize = int64(u64)
		headerSize = 16
	default:
		if rawSize < 8 {
			return isobmffBox{}, errInvalidMedia
		}
		boxSize = int64(rawSize)
	}
	if boxSize < headerSize || offset+boxSize > end {
		return isobmffBox{}, errInvalidMedia
	}
	return isobmffBox{typ: typ, offset: offset, headerSize: headerSize, size: boxSize}, nil
}

func validateISOBMFF(ctx context.Context, f *os.File, size int64, audioOnly bool) error {
	if size < 24 {
		return errInvalidMedia
	}
	var (
		offset   int64
		hasFtyp  bool
		hasMoov  bool
		hasData  bool
		hasAudio bool
		hasVideo bool
		boxes    int
	)
	const maxTopBoxes = 4096
	for offset < size {
		if err := ctx.Err(); err != nil {
			return err
		}
		boxes++
		if boxes > maxTopBoxes {
			return errInvalidMedia
		}
		box, err := readISOBMFFBox(f, offset, size)
		if err != nil {
			return err
		}
		if boxes == 1 && box.typ != "ftyp" {
			return errInvalidMedia
		}
		switch box.typ {
		case "ftyp":
			if err := validateFtypBox(f, box); err != nil {
				return err
			}
			hasFtyp = true
		case "moov":
			a, v, err := inspectMoovTracks(ctx, f, box.offset+box.headerSize, box.offset+box.size)
			if err != nil {
				return err
			}
			hasMoov = true
			hasAudio = hasAudio || a
			hasVideo = hasVideo || v
		case "mdat", "moof":
			if box.size > box.headerSize {
				hasData = true
			}
		}
		offset += box.size
	}
	if !hasFtyp || !hasMoov || !hasData {
		return errInvalidMedia
	}
	if audioOnly {
		if !hasAudio || hasVideo {
			return errInvalidMedia
		}
	} else {
		if !hasVideo && !hasAudio {
			return errInvalidMedia
		}
	}
	return nil
}

func validateFtypBox(f *os.File, box isobmffBox) error {
	payloadSize := box.size - box.headerSize
	if payloadSize < 8 || payloadSize > 4096 || (payloadSize-8)%4 != 0 {
		return errInvalidMedia
	}
	buf := make([]byte, payloadSize)
	if _, err := f.ReadAt(buf, box.offset+box.headerSize); err != nil {
		return errInvalidMedia
	}
	if allowedISOBMFFBrands[string(buf[0:4])] {
		return nil
	}
	for i := 8; i+4 <= len(buf); i += 4 {
		if allowedISOBMFFBrands[string(buf[i:i+4])] {
			return nil
		}
	}
	return errInvalidMedia
}

func inspectMoovTracks(ctx context.Context, f *os.File, start, end int64) (hasAudio, hasVideo bool, err error) {
	offset := start
	for count := 0; offset < end; count++ {
		if err := ctx.Err(); err != nil {
			return false, false, err
		}
		if count > 1024 {
			return false, false, errInvalidMedia
		}
		box, err := readISOBMFFBox(f, offset, end)
		if err != nil {
			return false, false, err
		}
		if box.typ == "trak" {
			handler, err := findTrackHandler(ctx, f, box.offset+box.headerSize, box.offset+box.size)
			if err != nil {
				return false, false, err
			}
			switch handler {
			case "soun":
				hasAudio = true
			case "vide":
				hasVideo = true
			}
		}
		offset += box.size
	}
	return hasAudio, hasVideo, nil
}

func findTrackHandler(ctx context.Context, f *os.File, start, end int64) (string, error) {
	offset := start
	for count := 0; offset < end; count++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if count > 256 {
			return "", errInvalidMedia
		}
		box, err := readISOBMFFBox(f, offset, end)
		if err != nil {
			return "", err
		}
		if box.typ == "mdia" {
			return findHandlerInMdia(ctx, f, box.offset+box.headerSize, box.offset+box.size)
		}
		offset += box.size
	}
	return "", nil
}

func findHandlerInMdia(ctx context.Context, f *os.File, start, end int64) (string, error) {
	offset := start
	for count := 0; offset < end; count++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if count > 256 {
			return "", errInvalidMedia
		}
		box, err := readISOBMFFBox(f, offset, end)
		if err != nil {
			return "", err
		}
		if box.typ == "hdlr" {
			// FullBox: version(1) + flags(3) + pre_defined(4) + handler_type(4)
			if box.size-box.headerSize < 12 {
				return "", errInvalidMedia
			}
			var hdlr [4]byte
			if _, err := f.ReadAt(hdlr[:], box.offset+box.headerSize+8); err != nil {
				return "", errInvalidMedia
			}
			return string(hdlr[:]), nil
		}
		offset += box.size
	}
	return "", nil
}

func readEBMLVINT(data []byte, keepMarker bool) (val uint64, width int, unknown bool, ok bool) {
	if len(data) == 0 || data[0] == 0 {
		return 0, 0, false, false
	}
	b := data[0]
	width = 1
	mask := byte(0x80)
	for (b & mask) == 0 {
		mask >>= 1
		width++
		if width > 8 || width > len(data) {
			return 0, 0, false, false
		}
	}
	first := b
	if !keepMarker {
		first &= ^mask
	}
	val = uint64(first)
	allOnes := !keepMarker && (first == (mask - 1))
	for i := 1; i < width; i++ {
		val = (val << 8) | uint64(data[i])
		if data[i] != 0xFF {
			allOnes = false
		}
	}
	return val, width, allOnes, true
}

func validateWebM(ctx context.Context, f *os.File, size int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if size < 24 {
		return errInvalidMedia
	}
	readLen := min(size, int64(8192))
	buf := make([]byte, readLen)
	if _, err := f.ReadAt(buf, 0); err != nil && !errors.Is(err, io.EOF) {
		return errInvalidMedia
	}
	// EBML Header ID: 0x1A45DFA3
	if buf[0] != 0x1A || buf[1] != 0x45 || buf[2] != 0xDF || buf[3] != 0xA3 {
		return errInvalidMedia
	}
	hdrSize, sizeWidth, unknown, ok := readEBMLVINT(buf[4:], false)
	if !ok || unknown || hdrSize == 0 || hdrSize > 4096 {
		return errInvalidMedia
	}
	hdrStart := 4 + sizeWidth
	hdrEnd := hdrStart + int(hdrSize)
	if hdrEnd > len(buf) || int64(hdrEnd) >= size {
		return errInvalidMedia
	}
	// Walk EBML header elements to verify DocType (0x4282) == "webm".
	var docType string
	pos := hdrStart
	for elements := 0; pos < hdrEnd; elements++ {
		if elements > 64 {
			return errInvalidMedia
		}
		elemID, idW, _, ok := readEBMLVINT(buf[pos:hdrEnd], true)
		if !ok {
			return errInvalidMedia
		}
		pos += idW
		elemSize, szW, unk, ok := readEBMLVINT(buf[pos:hdrEnd], false)
		if !ok || unk || pos+szW+int(elemSize) > hdrEnd {
			return errInvalidMedia
		}
		pos += szW
		if elemID == 0x4282 { // DocType
			raw := buf[pos : pos+int(elemSize)]
			// Trim trailing NUL padding if present per EBML string rules.
			for len(raw) > 0 && raw[len(raw)-1] == 0 {
				raw = raw[:len(raw)-1]
			}
			docType = string(raw)
		}
		pos += int(elemSize)
	}
	if docType != "webm" {
		return errInvalidMedia
	}
	// Segment element (0x18538067) must follow EBML header.
	segPos := int64(hdrEnd)
	if segPos+5 > size {
		return errInvalidMedia
	}
	var segHdr [12]byte
	n, err := f.ReadAt(segHdr[:], segPos)
	if err != nil && !errors.Is(err, io.EOF) {
		return errInvalidMedia
	}
	if n < 5 || segHdr[0] != 0x18 || segHdr[1] != 0x53 || segHdr[2] != 0x80 || segHdr[3] != 0x67 {
		return errInvalidMedia
	}
	segSize, segSzW, segUnknown, ok := readEBMLVINT(segHdr[4:n], false)
	if !ok {
		return errInvalidMedia
	}
	segDataStart := segPos + 4 + int64(segSzW)
	if segDataStart >= size {
		return errInvalidMedia
	}
	if !segUnknown && (segSize == 0 || segDataStart+int64(segSize) > size) {
		return errInvalidMedia
	}
	return nil
}
