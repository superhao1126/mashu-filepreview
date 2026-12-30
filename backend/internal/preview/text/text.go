package text

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	xunicode "golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"

	"file-preview/backend/internal/preview/common"
)

const Profile = "text-utf8-v1"

var ErrInvalid = errors.New("expected UTF-8, UTF-16, or GB18030 plain text")

func IsDisallowedControl(r rune) bool {
	return unicode.IsControl(r) && r != '\t' && r != '\r' && r != '\n' && r != '\f'
}

// OpenDecoded validates and exposes input as a UTF-8 stream.
// It supports UTF-8 (with or without BOM), UTF-16 LE/BE (with BOM), and GB18030/GBK.
func OpenDecoded(ctx context.Context, input *os.File) (io.Reader, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var bom [3]byte
	n, err := input.ReadAt(bom[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if n == 0 {
		return nil, ErrInvalid
	}
	if n >= 3 && bom[0] == 0xef && bom[1] == 0xbb && bom[2] == 0xbf {
		if _, err := input.Seek(3, io.SeekStart); err != nil {
			return nil, err
		}
		return newValidatedTextReader(ctx, input, false), nil
	}
	if n >= 2 && ((bom[0] == 0xff && bom[1] == 0xfe) || (bom[0] == 0xfe && bom[1] == 0xff)) {
		endian := xunicode.LittleEndian
		if bom[0] == 0xfe {
			endian = xunicode.BigEndian
		}
		if _, err := input.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		decoder := xunicode.UTF16(endian, xunicode.ExpectBOM).NewDecoder()
		return newValidatedTextReader(ctx, transform.NewReader(input, decoder), true), nil
	}

	validUTF8, err := inspectUTF8(ctx, input)
	if err != nil {
		return nil, err
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if validUTF8 {
		return input, nil
	}
	decoder := simplifiedchinese.GB18030.NewDecoder()
	return newValidatedTextReader(ctx, transform.NewReader(input, decoder), true), nil
}

// inspectUTF8 checks whether input is valid UTF-8 with no disallowed control characters.
// ASCII control characters (e.g. NUL) fail immediately because GB18030 never encodes them
// as part of multi-byte sequences either. C1 controls (U+0080..U+009F) fall back to GB18030
// because byte pairs like 0xC2 0x80 are valid GBK characters.
func inspectUTF8(ctx context.Context, input *os.File) (bool, error) {
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return false, err
	}
	reader := bufio.NewReader(input)
	for count := 0; ; count++ {
		if count&0x3fff == 0 {
			if err := ctx.Err(); err != nil {
				return false, err
			}
		}
		r, size, err := reader.ReadRune()
		if errors.Is(err, io.EOF) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if r < 0x80 && IsDisallowedControl(r) {
			return false, ErrInvalid
		}
		if (r == utf8.RuneError && size == 1) || (r >= 0x80 && IsDisallowedControl(r)) {
			return false, nil
		}
	}
}

type validatedTextReader struct {
	ctx               context.Context
	reader            *bufio.Reader
	rejectReplacement bool
	pending           [utf8.UTFMax]byte
	pendingStart      int
	pendingEnd        int
}

func newValidatedTextReader(ctx context.Context, src io.Reader, rejectReplacement bool) *validatedTextReader {
	return &validatedTextReader{
		ctx:               ctx,
		reader:            bufio.NewReader(src),
		rejectReplacement: rejectReplacement,
	}
}

func (v *validatedTextReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := v.ctx.Err(); err != nil {
		return 0, err
	}
	written := 0
	if v.pendingStart < v.pendingEnd {
		n := copy(p, v.pending[v.pendingStart:v.pendingEnd])
		v.pendingStart += n
		written += n
		if v.pendingStart < v.pendingEnd {
			return written, nil
		}
	}
	for written < len(p) {
		r, size, err := v.reader.ReadRune()
		if errors.Is(err, io.EOF) {
			if written > 0 {
				return written, nil
			}
			return 0, io.EOF
		}
		if err != nil {
			return written, err
		}
		if (r == utf8.RuneError && (v.rejectReplacement || size == 1)) || IsDisallowedControl(r) {
			return written, ErrInvalid
		}
		if len(p)-written >= utf8.UTFMax {
			written += utf8.EncodeRune(p[written:], r)
			continue
		}
		n := utf8.EncodeRune(v.pending[:], r)
		copied := copy(p[written:], v.pending[:n])
		written += copied
		if copied < n {
			v.pendingStart = copied
			v.pendingEnd = n
			return written, nil
		}
	}
	return written, nil
}

func Render(ctx context.Context, input *os.File, output io.Writer, maxBytes int64) (int64, error) {
	decoded, err := OpenDecoded(ctx, input)
	if err != nil {
		return 0, err
	}
	writer := &common.BoundedWriter{W: output, Remaining: maxBytes}
	written, err := io.Copy(writer, decoded)
	if err != nil {
		return 0, err
	}
	if written == 0 {
		return 0, ErrInvalid
	}
	return written, nil
}
