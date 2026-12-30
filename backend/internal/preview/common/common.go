package common

import (
	"errors"
	"io"
	"strings"
)

// Shared sentinel errors re-exported by package preview so callers can keep using errors.Is.
var (
	ErrEmptyUpload             = errors.New("empty upload")
	ErrUploadTooLarge          = errors.New("upload exceeds size limit")
	ErrFilePassword            = errors.New("file password is missing, incorrect or unsupported")
	ErrArchiveEncrypted        = errors.New("archive is encrypted")
	ErrArchiveUnsafePath       = errors.New("archive contains unsafe path")
	ErrArchiveTooLarge         = errors.New("archive exceeds safety limits")
	ErrArchiveTooDeep          = errors.New("archive exceeds nesting depth limit")
	ErrArchiveEntryNotFound    = errors.New("archive entry not found")
	ErrArchiveEntryUnsupported = errors.New("archive entry format not supported")
	ErrNotArchive              = errors.New("preview is not an archive")
)

// EntryClassifier classifies a child entry filename (inside an archive or email)
// without introducing a cyclic dependency back onto package preview.
type EntryClassifier func(filename string) (format, kind string, isArchive, supported bool)

// BoundedWriter wraps an io.Writer and fails with ErrUploadTooLarge once remaining bytes are exceeded.
type BoundedWriter struct {
	W         io.Writer
	Remaining int64
}

func (w *BoundedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.Remaining {
		return 0, ErrUploadTooLarge
	}
	n, err := w.W.Write(p)
	w.Remaining -= int64(n)
	return n, err
}

// FirstNonEmpty returns the first trimmed non-empty string in values.
func FirstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
