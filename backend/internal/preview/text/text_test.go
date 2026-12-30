package text

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
	xunicode "golang.org/x/text/encoding/unicode"

	"file-preview/backend/internal/preview/common"
)

func tempBytesFile(t *testing.T, data []byte) *os.File {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "text-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	if _, err := file.Write(data); err != nil {
		t.Fatal(err)
	}
	return file
}

func encodeGB18030(t *testing.T, s string) []byte {
	t.Helper()
	out, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func encodeUTF16(t *testing.T, s string, endian xunicode.Endianness) []byte {
	t.Helper()
	out, err := xunicode.UTF16(endian, xunicode.UseBOM).NewEncoder().Bytes([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRenderTextEncodings(t *testing.T) {
	sample := "中文协议标题\r\n第二行\t内容：甲方与乙方（测试）\n"
	gb18030Extra := "扩展汉字𠀀与中文"

	cases := []struct {
		name string
		in   []byte
		want string
	}{
		{"utf8", []byte(sample), sample},
		{"utf8-bom", append([]byte{0xef, 0xbb, 0xbf}, []byte(sample)...), sample},
		{"gb18030", encodeGB18030(t, sample), sample},
		{"gb18030-4byte", encodeGB18030(t, gb18030Extra), gb18030Extra},
		{"gbk-c1-byte-pair", []byte{0xc2, 0x80, 0xb0, 0xa1}, func() string {
			decoded, err := simplifiedchinese.GB18030.NewDecoder().Bytes([]byte{0xc2, 0x80, 0xb0, 0xa1})
			if err != nil {
				t.Fatal(err)
			}
			return string(decoded)
		}()},
		{"utf16le-bom", encodeUTF16(t, sample, xunicode.LittleEndian), sample},
		{"utf16be-bom", encodeUTF16(t, sample, xunicode.BigEndian), sample},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			n, err := Render(context.Background(), tempBytesFile(t, tc.in), &out, 1<<20)
			if err != nil {
				t.Fatalf("Render failed: %v", err)
			}
			if int64(out.Len()) != n || out.String() != tc.want {
				t.Fatalf("decoded mismatch: got %q (%d), want %q", out.String(), n, tc.want)
			}
		})
	}
}

func TestRenderTextRejectsInvalidAndBinary(t *testing.T) {
	cases := []struct {
		name string
		in   []byte
	}{
		{"0xff", []byte{0xff}},
		{"invalid-gbk-trail", []byte{0x81, 0x7f}},
		{"truncated-gbk", []byte{0xb0}},
		{"nul-byte", []byte("hello\x00world")},
		{"png-header", []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")},
		{"utf8-bom-only", []byte{0xef, 0xbb, 0xbf}},
		{"utf8-bom-with-invalid-tail", []byte{0xef, 0xbb, 0xbf, 0xff}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if _, err := Render(context.Background(), tempBytesFile(t, tc.in), &out, 1<<20); err == nil {
				t.Fatalf("expected error for %s, got output %q", tc.name, out.String())
			}
		})
	}

	t.Run("artifact-limit", func(t *testing.T) {
		var out bytes.Buffer
		_, err := Render(context.Background(), tempBytesFile(t, encodeGB18030(t, "中文字节膨胀测试")), &out, 10)
		if !errors.Is(err, common.ErrUploadTooLarge) {
			t.Fatalf("expected ErrUploadTooLarge, got %v", err)
		}
	})
}
