package cad

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
)

// aciPalette maps standard AutoCAD Color Index (1..255) values to sRGB hex strings.
// Index 0 = BYBLOCK, 256 = BYLAYER. Index 7 is white on dark background (auto-inverted on light canvas).
var aciPalette = [256]string{
	0: "#ffffff", 1: "#ff0000", 2: "#ffff00", 3: "#00ff00", 4: "#00ffff",
	5: "#0000ff", 6: "#ff00ff", 7: "#ffffff", 8: "#808080", 9: "#c0c0c0",
	10: "#ff0000", 11: "#ff7f7f", 12: "#cc0000", 13: "#cc6666", 14: "#990000",
	15: "#994c4c", 16: "#7f0000", 17: "#7f3f3f", 18: "#4c0000", 19: "#4c2626",
	20: "#ff3f00", 21: "#ff9f7f", 22: "#cc3300", 23: "#cc7f66", 24: "#992600",
	25: "#995f4c", 26: "#7f1f00", 27: "#7f4f3f", 28: "#4c1300", 29: "#4c2f26",
	30: "#ff7f00", 31: "#ffbf7f", 32: "#cc6600", 33: "#cc9966", 34: "#994c00",
	35: "#99724c", 36: "#7f3f00", 37: "#7f5f3f", 38: "#4c2600", 39: "#4c3926",
	40: "#ffbf00", 41: "#ffdf7f", 42: "#cc9900", 43: "#ccb266", 44: "#997200",
	45: "#99854c", 46: "#7f5f00", 47: "#7f6f3f", 48: "#4c3926", 49: "#4c4226",
	50: "#ffff00", 51: "#ffff7f", 52: "#cccc00", 53: "#cccc66", 54: "#999900",
	55: "#99994c", 56: "#7f7f00", 57: "#7f7f3f", 58: "#4c4c00", 59: "#4c4c26",
	60: "#bfff00", 61: "#dfff7f", 62: "#99cc00", 63: "#b2cc66", 64: "#729900",
	65: "#85994c", 66: "#5f7f00", 67: "#6f7f3f", 68: "#394c00", 69: "#424c26",
	70: "#7fff00", 71: "#bfff7f", 72: "#66cc00", 73: "#99cc66", 74: "#4c9900",
	75: "#72994c", 76: "#3f7f00", 77: "#5f7f3f", 78: "#264c00", 79: "#394c26",
	80: "#3fff00", 81: "#9fff7f", 82: "#33cc00", 83: "#7fcc66", 84: "#269900",
	85: "#5f994c", 86: "#1f7f00", 87: "#4f7f3f", 88: "#134c00", 89: "#2f4c26",
	90: "#00ff00", 91: "#7fff7f", 92: "#00cc00", 93: "#66cc66", 94: "#009900",
	95: "#4c994c", 96: "#007f00", 97: "#3f7f3f", 98: "#004c00", 99: "#264c26",
	100: "#00ff3f", 101: "#7fff9f", 102: "#00cc33", 103: "#66cc7f", 104: "#009926",
	105: "#4c995f", 106: "#007f1f", 107: "#3f7f4f", 108: "#004c13", 109: "#264c2f",
	110: "#00ff7f", 111: "#7fffbf", 112: "#00cc66", 113: "#66cc99", 114: "#00994c",
	115: "#4c9972", 116: "#007f3f", 117: "#3f7f5f", 118: "#004c26", 119: "#264c39",
	120: "#00ffbf", 121: "#7fffdf", 122: "#00cc99", 123: "#66ccb2", 124: "#009972",
	125: "#4c9985", 126: "#007f5f", 127: "#3f7f6f", 128: "#004c39", 129: "#264c42",
	130: "#00ffff", 131: "#7fffff", 132: "#00cccc", 133: "#66cccc", 134: "#009999",
	135: "#4c9999", 136: "#007f7f", 137: "#3f7f7f", 138: "#004c4c", 139: "#264c4c",
	140: "#00bfff", 141: "#7fdfff", 142: "#0099cc", 143: "#66b2cc", 144: "#007299",
	145: "#4c8599", 146: "#005f7f", 147: "#3f6f7f", 148: "#00394c", 149: "#26424c",
	150: "#007fff", 151: "#7fbfff", 152: "#0066cc", 153: "#6699cc", 154: "#004c99",
	155: "#4c7299", 156: "#003f7f", 157: "#3f5f7f", 158: "#00264c", 159: "#26394c",
	160: "#003fff", 161: "#7f9fff", 162: "#0033cc", 163: "#667fcc", 164: "#002699",
	165: "#4c5f99", 166: "#001f7f", 167: "#3f4f7f", 168: "#00134c", 169: "#262f4c",
	170: "#0000ff", 171: "#7f7fff", 172: "#0000cc", 173: "#6666cc", 174: "#000099",
	175: "#4c4c99", 176: "#00007f", 177: "#3f3f7f", 178: "#00004c", 179: "#26264c",
	180: "#3f00ff", 181: "#9f7fff", 182: "#3300cc", 183: "#7f66cc", 184: "#260099",
	185: "#5f4c99", 186: "#1f007f", 187: "#4f3f7f", 188: "#13004c", 189: "#2f264c",
	190: "#7f00ff", 191: "#bf7fff", 192: "#6600cc", 193: "#9966cc", 194: "#4c0099",
	195: "#724c99", 196: "#3f007f", 197: "#5f3f7f", 198: "#26004c", 199: "#39264c",
	200: "#bf00ff", 201: "#df7fff", 202: "#9900cc", 203: "#b266cc", 204: "#720099",
	205: "#854c99", 206: "#5f007f", 207: "#6f3f7f", 208: "#39004c", 209: "#42264c",
	210: "#ff00ff", 211: "#ff7fff", 212: "#cc00cc", 213: "#cc66cc", 214: "#990099",
	215: "#994c99", 216: "#7f007f", 217: "#7f3f7f", 218: "#4c004c", 219: "#4c264c",
	220: "#ff00bf", 221: "#ff7fdf", 222: "#cc0099", 223: "#cc66b2", 224: "#990072",
	225: "#994c85", 226: "#7f005f", 227: "#7f3f6f", 228: "#4c0039", 229: "#4c2642",
	230: "#ff007f", 231: "#ff7fbf", 232: "#cc0066", 233: "#cc6699", 234: "#99004c",
	235: "#994c72", 236: "#7f003f", 237: "#7f3f5f", 238: "#4c0026", 239: "#4c2639",
	240: "#ff003f", 241: "#ff7f9f", 242: "#cc0033", 243: "#cc667f", 244: "#990026",
	245: "#994c5f", 246: "#7f001f", 247: "#7f3f4f", 248: "#4c0013", 249: "#4c262f",
	250: "#333333", 251: "#505050", 252: "#696969", 253: "#828282", 254: "#bebebe",
	255: "#ffffff",
}

func aciToHex(index int) string {
	if index < 0 {
		index = -index
	}
	if index < 1 || index > 255 {
		return "#ffffff"
	}
	return aciPalette[index]
}

func trueColorToHex(rgb int) string {
	if rgb < 0 {
		return ""
	}
	return fmt.Sprintf("#%06x", rgb&0xffffff)
}

func decoderForCodepage(codepage string) encoding.Encoding {
	cp := strings.ToUpper(strings.TrimSpace(codepage))
	switch {
	case strings.Contains(cp, "936"), strings.Contains(cp, "GB"):
		return simplifiedchinese.GB18030
	case strings.Contains(cp, "950"), strings.Contains(cp, "BIG5"):
		return traditionalchinese.Big5
	case strings.Contains(cp, "932"), strings.Contains(cp, "SJIS"):
		return japanese.ShiftJIS
	case strings.Contains(cp, "949"), strings.Contains(cp, "KSC"):
		return korean.EUCKR
	default:
		return nil
	}
}

func decodeDXFText(raw string, codepage string) string {
	if raw == "" {
		return ""
	}
	if utf8.ValidString(raw) {
		return raw
	}
	if enc := decoderForCodepage(codepage); enc != nil {
		if decoded, err := enc.NewDecoder().String(raw); err == nil && utf8.ValidString(decoded) {
			return decoded
		}
	}
	if decoded, err := simplifiedchinese.GB18030.NewDecoder().String(raw); err == nil && utf8.ValidString(decoded) {
		return decoded
	}
	return strings.ToValidUTF8(raw, "?")
}

// cleanCADText strips AutoCAD MTEXT/TEXT inline formatting codes (e.g. \P, {\fSimSun|...;text}, %%d)
// and returns clean readable UTF-8 text.
func cleanCADText(raw string) string {
	if raw == "" {
		return ""
	}
	replacer := strings.NewReplacer(
		"%%d", "°", "%%D", "°",
		"%%p", "±", "%%P", "±",
		"%%c", "Ø", "%%C", "Ø",
		"%%%", "%",
		"%%u", "", "%%U", "",
		"%%o", "", "%%O", "",
	)
	s := replacer.Replace(raw)

	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); {
		ch := s[i]
		if ch == '{' || ch == '}' {
			i++
			continue
		}
		if ch == '\\' && i+1 < len(s) {
			next := s[i+1]
			switch next {
			case 'P':
				out.WriteByte('\n')
				i += 2
				continue
			case 'p':
				if semi := strings.IndexByte(s[i+2:], ';'); semi >= 0 {
					i = i + 2 + semi + 1
					continue
				}
			case '~':
				out.WriteByte(' ')
				i += 2
				continue
			case '\\', '{', '}':
				out.WriteByte(next)
				i += 2
				continue
			case 'L', 'l', 'O', 'o', 'K', 'k':
				i += 2
				continue
			case 'f', 'F', 'C', 'c', 'H', 'h', 'W', 'w', 'Q', 'q', 'T', 't', 'A', 'a':
				if semi := strings.IndexByte(s[i+2:], ';'); semi >= 0 {
					i = i + 2 + semi + 1
					continue
				}
			case 'S', 's':
				if semi := strings.IndexByte(s[i+2:], ';'); semi >= 0 {
					frac := s[i+2 : i+2+semi]
					frac = strings.ReplaceAll(frac, "^", "/")
					frac = strings.ReplaceAll(frac, "#", "/")
					out.WriteString(strings.TrimSpace(frac))
					i = i + 2 + semi + 1
					continue
				}
			case 'U', 'u':
				if i+6 < len(s) && s[i+2] == '+' {
					var r rune
					if _, err := fmt.Sscanf(s[i+3:i+7], "%04x", &r); err == nil {
						out.WriteRune(r)
						i += 7
						continue
					}
				}
			}
		}
		out.WriteByte(ch)
		i++
	}
	return strings.TrimSpace(out.String())
}
