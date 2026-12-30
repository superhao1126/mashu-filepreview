package email

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/richardlehane/mscfb"

	"file-preview/backend/internal/preview/archive"
	"file-preview/backend/internal/preview/common"
	"file-preview/backend/internal/preview/office"
	"file-preview/backend/internal/preview/safehtml"
)

const rtfPrebuf = "{\\rtf1\\ansi\\mac\\deff0\\deftab720{\\fonttbl;}{\\f0\\fnil \\froman \\fswiss \\fmodern \\fscript \\fdecor MS Sans SerifSymbolArialTimes New RomanCourier{\\colortbl\\red0\\green0\\blue0\r\n\\par \\pard\\plain\\f0\\fs20\\b\\i\\u\\tab\\tx"

func parseMSG(ctx context.Context, input *os.File, maxEntry int64, extractIdx int) (res *parsedEmail, err error) {
	defer func() {
		if failure := recover(); failure != nil {
			res, err = nil, fmt.Errorf("invalid MSG container: %v", failure)
		}
	}()
	if !office.HasOLEHeader(input) {
		return nil, errors.New("invalid OLE2 MSG header")
	}
	info, err := input.Stat()
	if err != nil {
		return nil, err
	}
	container, err := mscfb.New(io.NewSectionReader(input, 0, info.Size()))
	if err != nil {
		return nil, err
	}
	if len(container.File) > 10_000 {
		return nil, errors.New("too many MSG entries")
	}

	rootStreams := make(map[string]*mscfb.File)
	recipStorages := make(map[string]map[string]*mscfb.File)
	attachStorages := make(map[string]map[string]*mscfb.File)

	for _, entry := range container.File {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if entry.FileInfo().IsDir() || entry.Size < 0 || entry.Size > info.Size() {
			continue
		}
		switch len(entry.Path) {
		case 0:
			rootStreams[entry.Name] = entry
		case 1:
			dir := entry.Path[0]
			switch {
			case strings.HasPrefix(dir, "__recip_version1.0_#"):
				if recipStorages[dir] == nil {
					recipStorages[dir] = make(map[string]*mscfb.File)
				}
				recipStorages[dir][entry.Name] = entry
			case strings.HasPrefix(dir, "__attach_version1.0_#"):
				if attachStorages[dir] == nil {
					attachStorages[dir] = make(map[string]*mscfb.File)
				}
				attachStorages[dir][entry.Name] = entry
			}
		}
	}

	hasMsgMarker := rootStreams["__properties_version1.0"] != nil
	if !hasMsgMarker {
		for name := range rootStreams {
			if strings.HasPrefix(name, "__substg1.0_") {
				hasMsgMarker = true
				break
			}
		}
	}
	if !hasMsgMarker {
		return nil, errors.New("OLE file is not an Outlook MSG message")
	}

	// Parse root fixed properties (codepage + timestamps)
	codepage := ""
	var msgTime time.Time
	if propsFile := rootStreams["__properties_version1.0"]; propsFile != nil {
		if propData, err := readMSCStream(propsFile, 1<<20); err == nil {
			cp, ts := parseMSGFixedProps(propData, 32)
			codepage = codepageToCharset(cp)
			msgTime = ts
		}
	}

	res = &parsedEmail{
		inlineCIDs: make(map[string]inlineImagePayload),
	}
	res.doc.Subject = readMSGStringProp(rootStreams, "0037", codepage)
	senderName := readMSGStringProp(rootStreams, "0C1A", codepage)
	if senderName == "" {
		senderName = readMSGStringProp(rootStreams, "0042", codepage)
	}
	senderEmail := common.FirstNonEmpty(
		readMSGStringProp(rootStreams, "5D01", codepage),
		readMSGStringProp(rootStreams, "5D02", codepage),
		readMSGStringProp(rootStreams, "0C1F", codepage),
		readMSGStringProp(rootStreams, "0065", codepage),
	)
	res.doc.From = formatMailAddress(senderName, senderEmail)
	if !msgTime.IsZero() {
		res.doc.Date = msgTime.UTC().Format(time.RFC3339)
	}

	// Parse recipients
	recipKeys := sortedMapKeys(recipStorages)
	for _, key := range recipKeys {
		st := recipStorages[key]
		name := readMSGStringProp(st, "3001", codepage)
		email := common.FirstNonEmpty(
			readMSGStringProp(st, "39FE", codepage),
			readMSGStringProp(st, "3003", codepage),
		)
		formatted := formatMailAddress(name, email)
		if formatted == "" {
			continue
		}
		recipType := int32(1)
		if pf := st["__properties_version1.0"]; pf != nil {
			if pd, err := readMSCStream(pf, 64<<10); err == nil {
				if rt, ok := readMSGInt32Prop(pd, 8, 0x0C15); ok {
					recipType = rt
				}
			}
		}
		switch recipType {
		case 2:
			res.doc.Cc = append(res.doc.Cc, formatted)
		case 3:
			res.doc.Bcc = append(res.doc.Bcc, formatted)
		default:
			res.doc.To = append(res.doc.To, formatted)
		}
	}
	if len(res.doc.To) == 0 {
		if displayTo := readMSGStringProp(rootStreams, "0E04", codepage); displayTo != "" {
			res.doc.To = splitMSGDisplayList(displayTo)
		}
	}
	if len(res.doc.Cc) == 0 {
		if displayCc := readMSGStringProp(rootStreams, "0E03", codepage); displayCc != "" {
			res.doc.Cc = splitMSGDisplayList(displayCc)
		}
	}
	if len(res.doc.Bcc) == 0 {
		if displayBcc := readMSGStringProp(rootStreams, "0E02", codepage); displayBcc != "" {
			res.doc.Bcc = splitMSGDisplayList(displayBcc)
		}
	}

	// Parse message bodies when rendering view
	if extractIdx < 0 {
		res.doc.TextBody = readMSGStringProp(rootStreams, "1000", codepage)
		if htmlBytes, ok := readMSGBinaryOrStringProp(rootStreams, "1013"); ok {
			res.rawHTML = safehtml.DecodeTextWithCharset(htmlBytes, codepage)
		} else if rtfComp, ok := readMSGBinaryProp(rootStreams, "1009", maxEmailBodyBytes); ok {
			if rtfRaw, err := decompressMSGRTF(rtfComp, maxEmailBodyBytes); err == nil {
				if htmlFromRTF := extractHTMLFromRTF(rtfRaw); htmlFromRTF != "" {
					res.rawHTML = htmlFromRTF
				} else if res.doc.TextBody == "" {
					res.doc.TextBody = extractPlainTextFromRTF(rtfRaw)
				}
			}
		}
	}

	// Parse attachments
	attachKeys := sortedMapKeys(attachStorages)
	limit := min(maxEntry, int64(archive.MaxEntrySize))
	if limit <= 0 {
		limit = archive.MaxEntrySize
	}
	for _, key := range attachKeys {
		st := attachStorages[key]
		dataStream := st["__substg1.0_37010102"]
		if dataStream == nil {
			continue
		}
		name := common.FirstNonEmpty(
			readMSGStringProp(st, "3707", codepage),
			readMSGStringProp(st, "3704", codepage),
			readMSGStringProp(st, "3001", codepage),
		)
		mimeTag := strings.ToLower(strings.TrimSpace(readMSGStringProp(st, "370E", codepage)))
		cid := normalizeCID(readMSGStringProp(st, "3712", codepage))

		if cid != "" && strings.HasPrefix(mimeTag, "image/") {
			if extractIdx < 0 && dataStream.Size <= safehtml.MaxSingleEmbeddedImage {
				if rawImg, err := readMSCStream(dataStream, safehtml.MaxSingleEmbeddedImage); err == nil {
					res.inlineCIDs[cid] = inlineImagePayload{mime: mimeTag, data: rawImg}
				}
			}
			continue
		}

		attIdx := len(res.attachments)
		att := parsedEmailAttachment{
			name:        name,
			contentType: mimeTag,
			size:        dataStream.Size,
		}
		if extractIdx == attIdx {
			if dataStream.Size > limit {
				return nil, common.ErrUploadTooLarge
			}
			rawAtt, err := readMSCStream(dataStream, limit)
			if err != nil {
				return nil, err
			}
			att.data = rawAtt
		}
		res.attachments = append(res.attachments, att)
	}

	return res, nil
}

func readMSCStream(f *mscfb.File, maxBytes int64) ([]byte, error) {
	if f == nil {
		return nil, errors.New("nil stream")
	}
	if f.Size > maxBytes {
		return nil, common.ErrUploadTooLarge
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(f, maxBytes))
}

func readMSGStringProp(streams map[string]*mscfb.File, tag, codepage string) string {
	// Prefer Unicode UTF-16LE (001F), fall back to ANSI (001E).
	if f := streams["__substg1.0_"+tag+"001F"]; f != nil {
		if raw, err := readMSCStream(f, maxEmailBodyBytes); err == nil {
			return decodeUTF16LE(raw)
		}
	}
	if f := streams["__substg1.0_"+tag+"001E"]; f != nil {
		if raw, err := readMSCStream(f, maxEmailBodyBytes); err == nil {
			raw = bytes.TrimRight(raw, "\x00")
			return safehtml.DecodeTextWithCharset(raw, codepage)
		}
	}
	return ""
}

func readMSGBinaryProp(streams map[string]*mscfb.File, tag string, maxBytes int64) ([]byte, bool) {
	f := streams["__substg1.0_"+tag+"0102"]
	if f == nil {
		return nil, false
	}
	raw, err := readMSCStream(f, maxBytes)
	if err != nil {
		return nil, false
	}
	return raw, true
}

func readMSGBinaryOrStringProp(streams map[string]*mscfb.File, tag string) ([]byte, bool) {
	if raw, ok := readMSGBinaryProp(streams, tag, maxEmailBodyBytes); ok {
		return raw, true
	}
	if f := streams["__substg1.0_"+tag+"001F"]; f != nil {
		if raw, err := readMSCStream(f, maxEmailBodyBytes); err == nil {
			return []byte(decodeUTF16LE(raw)), true
		}
	}
	if f := streams["__substg1.0_"+tag+"001E"]; f != nil {
		if raw, err := readMSCStream(f, maxEmailBodyBytes); err == nil {
			return bytes.TrimRight(raw, "\x00"), true
		}
	}
	return nil, false
}

func decodeUTF16LE(raw []byte) string {
	if len(raw) < 2 {
		return ""
	}
	n := len(raw) / 2
	u16 := make([]uint16, n)
	for i := range n {
		u16[i] = binary.LittleEndian.Uint16(raw[i*2 : i*2+2])
	}
	for len(u16) > 0 && u16[len(u16)-1] == 0 {
		u16 = u16[:len(u16)-1]
	}
	return safehtml.SanitizeText(string(utf16.Decode(u16)))
}

func parseMSGFixedProps(data []byte, headerLen int) (codepage int32, msgTime time.Time) {
	if len(data) < headerLen {
		return 0, time.Time{}
	}
	for off := headerLen; off+16 <= len(data); off += 16 {
		propType := binary.LittleEndian.Uint16(data[off : off+2])
		propID := binary.LittleEndian.Uint16(data[off+2 : off+4])
		switch {
		case propType == 0x0003 && propID == 0x3FDE:
			codepage = int32(binary.LittleEndian.Uint32(data[off+8 : off+12]))
		case propType == 0x0040 && (propID == 0x0039 || propID == 0x0E06):
			ft := binary.LittleEndian.Uint64(data[off+8 : off+16])
			if t, ok := windowsFileTimeToTime(ft); ok && (msgTime.IsZero() || propID == 0x0039) {
				msgTime = t
			}
		}
	}
	return codepage, msgTime
}

func readMSGInt32Prop(data []byte, headerLen int, targetID uint16) (int32, bool) {
	for off := headerLen; off+16 <= len(data); off += 16 {
		propType := binary.LittleEndian.Uint16(data[off : off+2])
		propID := binary.LittleEndian.Uint16(data[off+2 : off+4])
		if propType == 0x0003 && propID == targetID {
			return int32(binary.LittleEndian.Uint32(data[off+8 : off+12])), true
		}
	}
	return 0, false
}

func windowsFileTimeToTime(ft uint64) (time.Time, bool) {
	const epochDiff = 116444736000000000 // 100ns ticks between 1601-01-01 and 1970-01-01
	if ft < epochDiff {
		return time.Time{}, false
	}
	unixTicks := ft - epochDiff
	sec := int64(unixTicks / 10_000_000)
	nsec := int64((unixTicks % 10_000_000) * 100)
	t := time.Unix(sec, nsec).UTC()
	if t.Year() < 1970 || t.Year() > 2100 {
		return time.Time{}, false
	}
	return t, true
}

func codepageToCharset(cp int32) string {
	switch cp {
	case 65001:
		return "utf-8"
	case 936, 54936:
		return "gb18030"
	case 950:
		return "big5"
	case 932:
		return "shift_jis"
	case 949:
		return "euc-kr"
	case 1252, 28591:
		return "windows-1252"
	default:
		return ""
	}
}

func splitMSGDisplayList(raw string) []string {
	parts := strings.Split(raw, ";")
	var out []string
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// decompressMSGRTF implements MS-OXRTFCP (MELA uncompressed & LZFu compressed RTF).
func decompressMSGRTF(in []byte, maxBytes int64) ([]byte, error) {
	if len(in) < 16 {
		return nil, errors.New("short compressed RTF")
	}
	compSize := int(binary.LittleEndian.Uint32(in[0:4]))
	rawSize := int64(binary.LittleEndian.Uint32(in[4:8]))
	magic := binary.LittleEndian.Uint32(in[8:12])
	if rawSize <= 0 || rawSize > maxBytes {
		return nil, common.ErrUploadTooLarge
	}
	payload := in[16:]
	if compSize > 12 && compSize-12 < len(payload) {
		payload = payload[:compSize-12]
	}
	switch magic {
	case 0x414C454D: // MELA (uncompressed)
		if int64(len(payload)) > rawSize {
			payload = payload[:rawSize]
		}
		return payload, nil
	case 0x75465A4C: // LZFu
		var dict [4096]byte
		writePos := copy(dict[:], rtfPrebuf)
		out := make([]byte, 0, min(rawSize, 256<<10))
		pos := 0
		for pos < len(payload) && int64(len(out)) < rawSize {
			flags := payload[pos]
			pos++
			for bit := range 8 {
				if pos >= len(payload) || int64(len(out)) >= rawSize {
					break
				}
				if (flags & (1 << bit)) != 0 {
					if pos+2 > len(payload) {
						return out, nil
					}
					ref := (int(payload[pos]) << 8) | int(payload[pos+1])
					pos += 2
					offset := (ref >> 4) & 0x0FFF
					length := (ref & 0x0F) + 2
					if offset == writePos {
						return out, nil
					}
					for k := range length {
						if int64(len(out)) >= rawSize {
							break
						}
						b := dict[(offset+k)&0x0FFF]
						out = append(out, b)
						dict[writePos] = b
						writePos = (writePos + 1) & 0x0FFF
					}
				} else {
					b := payload[pos]
					pos++
					out = append(out, b)
					dict[writePos] = b
					writePos = (writePos + 1) & 0x0FFF
				}
			}
		}
		return out, nil
	default:
		return nil, errors.New("unsupported compressed RTF magic")
	}
}

func extractHTMLFromRTF(rtf []byte) string {
	if !bytes.Contains(rtf[:min(len(rtf), 512)], []byte(`\fromhtml`)) {
		return ""
	}
	// Minimal safe extractor for {\*\htmltag...} blocks in Outlook encapsulated HTML RTF.
	s := string(rtf)
	var b strings.Builder
	for i := 0; i < len(s); {
		if strings.HasPrefix(s[i:], `{\*\htmltag`) {
			i += len(`{\*\htmltag`)
			for i < len(s) && ((s[i] >= '0' && s[i] <= '9') || s[i] == ' ') {
				if s[i] == ' ' {
					i++
					break
				}
				i++
			}
			depth := 1
			for i < len(s) && depth > 0 {
				switch s[i] {
				case '{':
					depth++
					b.WriteByte('{')
					i++
				case '}':
					depth--
					if depth > 0 {
						b.WriteByte('}')
					}
					i++
				case '\\':
					if i+1 < len(s) {
						if s[i+1] == '\'' && i+3 < len(s) {
							if v, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil {
								b.WriteByte(byte(v))
								i += 4
								continue
							}
						}
						if s[i+1] == '{' || s[i+1] == '}' || s[i+1] == '\\' {
							b.WriteByte(s[i+1])
							i += 2
							continue
						}
					}
					i++
				default:
					b.WriteByte(s[i])
					i++
				}
			}
			continue
		}
		i++
	}
	return strings.TrimSpace(b.String())
}

func extractPlainTextFromRTF(rtf []byte) string {
	var b strings.Builder
	s := string(rtf)
	depth := 0
	skipGroup := 0
	for i := 0; i < len(s); {
		ch := s[i]
		switch ch {
		case '{':
			depth++
			if skipGroup == 0 && (strings.HasPrefix(s[i:], `{\*`) ||
				strings.HasPrefix(s[i:], `{\fonttbl`) ||
				strings.HasPrefix(s[i:], `{\colortbl`) ||
				strings.HasPrefix(s[i:], `{\stylesheet`)) {
				skipGroup = depth
			}
			i++
		case '}':
			if skipGroup == depth {
				skipGroup = 0
			}
			if depth > 0 {
				depth--
			}
			i++
		case '\\':
			i++
			if i >= len(s) {
				break
			}
			if s[i] == '\\' || s[i] == '{' || s[i] == '}' {
				if skipGroup == 0 {
					b.WriteByte(s[i])
				}
				i++
				continue
			}
			if s[i] == '\'' && i+2 < len(s) {
				if skipGroup == 0 {
					if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
						b.WriteByte(byte(v))
					}
				}
				i += 3
				continue
			}
			start := i
			for i < len(s) && ((s[i] >= 'a' && s[i] <= 'z') || (s[i] >= 'A' && s[i] <= 'Z')) {
				i++
			}
			word := s[start:i]
			numStart := i
			if i < len(s) && s[i] == '-' {
				i++
			}
			for i < len(s) && s[i] >= '0' && s[i] <= '9' {
				i++
			}
			numStr := s[numStart:i]
			if i < len(s) && s[i] == ' ' {
				i++
			}
			if skipGroup == 0 {
				switch word {
				case "par", "line":
					b.WriteByte('\n')
				case "tab":
					b.WriteByte('\t')
				case "u":
					if code, err := strconv.Atoi(numStr); err == nil {
						if code < 0 {
							code += 65536
						}
						b.WriteRune(rune(code))
						if i < len(s) && s[i] == '?' {
							i++
						}
					}
				}
			}
		case '\r', '\n':
			i++
		default:
			if skipGroup == 0 {
				b.WriteByte(ch)
			}
			i++
		}
	}
	return strings.TrimSpace(safehtml.DecodeTextWithCharset([]byte(b.String()), ""))
}
