package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func buildTestWAV(pcmBytes int, withListChunk bool) []byte {
	var body bytes.Buffer
	body.WriteString("WAVE")
	body.WriteString("fmt ")
	_ = binary.Write(&body, binary.LittleEndian, uint32(16))
	_ = binary.Write(&body, binary.LittleEndian, uint16(1))
	_ = binary.Write(&body, binary.LittleEndian, uint16(1))
	_ = binary.Write(&body, binary.LittleEndian, uint32(44100))
	_ = binary.Write(&body, binary.LittleEndian, uint32(88200))
	_ = binary.Write(&body, binary.LittleEndian, uint16(2))
	_ = binary.Write(&body, binary.LittleEndian, uint16(16))
	if withListChunk {
		info := []byte("INFOINAM\x06\x00\x00\x00hello\x00")
		body.WriteString("LIST")
		_ = binary.Write(&body, binary.LittleEndian, uint32(len(info)))
		body.Write(info)
	}
	body.WriteString("data")
	_ = binary.Write(&body, binary.LittleEndian, uint32(pcmBytes))
	body.Write(make([]byte, pcmBytes))

	var out bytes.Buffer
	out.WriteString("RIFF")
	_ = binary.Write(&out, binary.LittleEndian, uint32(body.Len()))
	out.Write(body.Bytes())
	return out.Bytes()
}

func buildTestMP3(withID3v2, withID3v1 bool, frames int) []byte {
	var out bytes.Buffer
	if withID3v2 {
		out.Write([]byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, 16})
		out.Write(make([]byte, 16))
	}
	frame := make([]byte, 417)
	frame[0] = 0xFF
	frame[1] = 0xFB
	frame[2] = 0x90
	frame[3] = 0x00
	for range frames {
		out.Write(frame)
	}
	if withID3v1 {
		tag := make([]byte, 128)
		copy(tag[:3], "TAG")
		copy(tag[3:], "Demo Track")
		out.Write(tag)
	}
	return out.Bytes()
}

func boxBytes(typ string, payload []byte) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.BigEndian, uint32(8+len(payload)))
	buf.WriteString(typ)
	buf.Write(payload)
	return buf.Bytes()
}

func buildTestISOBMFF(majorBrand string, compat []string, handlers []string, moovFirst bool) []byte {
	var ftypPayload bytes.Buffer
	ftypPayload.WriteString(majorBrand)
	_ = binary.Write(&ftypPayload, binary.BigEndian, uint32(0))
	for _, b := range compat {
		ftypPayload.WriteString(b)
	}
	ftyp := boxBytes("ftyp", ftypPayload.Bytes())

	var moovPayload bytes.Buffer
	for _, h := range handlers {
		var hdlrPayload bytes.Buffer
		hdlrPayload.Write(make([]byte, 8))
		hdlrPayload.WriteString(h)
		hdlrPayload.Write(make([]byte, 12))
		hdlr := boxBytes("hdlr", hdlrPayload.Bytes())
		mdia := boxBytes("mdia", hdlr)
		trak := boxBytes("trak", mdia)
		moovPayload.Write(trak)
	}
	moov := boxBytes("moov", moovPayload.Bytes())
	mdat := boxBytes("mdat", []byte("media-sample-payload-bytes"))

	var out bytes.Buffer
	out.Write(ftyp)
	if moovFirst {
		out.Write(moov)
		out.Write(mdat)
	} else {
		out.Write(mdat)
		out.Write(moov)
	}
	return out.Bytes()
}

func buildTestWebM(docType string, unknownSegmentSize bool) []byte {
	var hdrPayload bytes.Buffer
	hdrPayload.Write([]byte{0x42, 0x86, 0x81, 0x01})
	hdrPayload.Write([]byte{0x42, 0x82, byte(0x80 | len(docType))})
	hdrPayload.WriteString(docType)

	var out bytes.Buffer
	out.Write([]byte{0x1A, 0x45, 0xDF, 0xA3})
	out.WriteByte(byte(0x80 | hdrPayload.Len()))
	out.Write(hdrPayload.Bytes())

	segPayload := []byte{0x15, 0x49, 0xA9, 0x66, 0x84, 0x00, 0x00, 0x00, 0x00}
	out.Write([]byte{0x18, 0x53, 0x80, 0x67})
	if unknownSegmentSize {
		out.Write([]byte{0x01, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF})
	} else {
		out.WriteByte(byte(0x80 | len(segPayload)))
	}
	out.Write(segPayload)
	return out.Bytes()
}

func writeTempMediaFile(t *testing.T, name string, data []byte) *os.File {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestValidateMediaPositive(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		ext  string
		data []byte
	}{
		{"pcm.wav", "wav", buildTestWAV(256, false)},
		{"info.wav", "wav", buildTestWAV(128, true)},
		{"raw.mp3", "mp3", buildTestMP3(false, false, 2)},
		{"id3.mp3", "mp3", buildTestMP3(true, true, 3)},
		{"single.mp3", "mp3", buildTestMP3(true, false, 1)},
		{"single_tag.mp3", "mp3", buildTestMP3(false, true, 1)},
		{"audio.m4a", "m4a", buildTestISOBMFF("M4A ", []string{"isom", "iso2"}, []string{"soun"}, true)},
		{"faststart.mp4", "mp4", buildTestISOBMFF("isom", []string{"iso2", "avc1", "mp41"}, []string{"vide", "soun"}, true)},
		{"mdatfirst.mp4", "mp4", buildTestISOBMFF("mp42", []string{"isom"}, []string{"vide"}, false)},
		{"fixed.webm", "webm", buildTestWebM("webm", false)},
		{"stream.webm", "webm", buildTestWebM("webm", true)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := writeTempMediaFile(t, tc.name, tc.data)
			if err := Validate(ctx, f, tc.ext); err != nil {
				t.Fatalf("expected valid %s, got error: %v", tc.name, err)
			}
		})
	}
}

func TestValidateMediaNegative(t *testing.T) {
	ctx := context.Background()
	wav := buildTestWAV(256, false)
	truncWAV := append([]byte(nil), wav[:len(wav)-10]...)
	emptyDataWAV := buildTestWAV(0, false)
	id3OnlyMP3 := append([]byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, 16}, make([]byte, 16)...)
	videoMP4 := buildTestISOBMFF("isom", []string{"iso2", "avc1"}, []string{"vide", "soun"}, true)
	noMoovMP4 := append(boxBytes("ftyp", []byte("isom\x00\x00\x00\x00isom")), boxBytes("mdat", []byte("12345678"))...)
	noFtypMP4 := append(boxBytes("mdat", []byte("12345678")), boxBytes("moov", nil)...)
	badBrandMP4 := buildTestISOBMFF("xxxx", []string{"yyyy"}, []string{"vide"}, true)
	mkv := buildTestWebM("matroska", false)
	webmNoSeg := []byte{0x1A, 0x45, 0xDF, 0xA3, 0x8B, 0x42, 0x86, 0x81, 0x01, 0x42, 0x82, 0x84, 'w', 'e', 'b', 'm', 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00}
	htmlBytes := []byte("<html><body><script>alert(1)</script></body></html>")

	cases := []struct {
		name string
		ext  string
		data []byte
	}{
		{"html_as_mp3", "mp3", htmlBytes},
		{"html_as_wav", "wav", htmlBytes},
		{"html_as_m4a", "m4a", htmlBytes},
		{"html_as_mp4", "mp4", htmlBytes},
		{"html_as_webm", "webm", htmlBytes},
		{"wav_as_mp3", "mp3", wav},
		{"wav_as_mp4", "mp4", wav},
		{"mp4_video_as_m4a", "m4a", videoMP4},
		{"mkv_as_webm", "webm", mkv},
		{"truncated_wav", "wav", truncWAV},
		{"empty_data_wav", "wav", emptyDataWAV},
		{"id3_only_mp3", "mp3", id3OnlyMP3},
		{"no_moov_mp4", "mp4", noMoovMP4},
		{"no_ftyp_mp4", "mp4", noFtypMP4},
		{"bad_brand_mp4", "mp4", badBrandMP4},
		{"webm_no_segment", "webm", webmNoSeg},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := writeTempMediaFile(t, tc.name+"."+tc.ext, tc.data)
			if err := Validate(ctx, f, tc.ext); err == nil {
				t.Fatalf("expected invalid %s (%s) to be rejected", tc.name, tc.ext)
			}
		})
	}
}
