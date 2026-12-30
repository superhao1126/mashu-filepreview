package pdfimage

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"file-preview/backend/internal/preview/common"
)

const (
	ProfilePrefix = "image-stream-v2"
	ManifestEntry = "manifest.json"
	MaxPages      = 100
)

var (
	ErrInvalidPackage = errors.New("invalid image stream package")
	ErrPageNotFound   = errors.New("image stream page not found")
)

type Manifest struct {
	Pages         []PageInfo `json:"pages"`
	TotalPages    int        `json:"total_pages"`
	RenderedPages int        `json:"rendered_pages"`
	Truncated     bool       `json:"truncated,omitempty"`
}

type PageInfo struct {
	Page   int    `json:"page"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	MIME   string `json:"mime"`
	Size   int64  `json:"size"`
	entry  string
}

type PageData struct {
	Width  int
	Height int
	MIME   string
	Data   []byte
}

func IsProfile(profile string) bool {
	return profile == ProfilePrefix || strings.HasPrefix(profile, ProfilePrefix+":")
}

func ProfileForRevision(revision string) string {
	if revision == "" {
		return ProfilePrefix
	}
	return ProfilePrefix + ":" + revision
}

func pageEntryName(page int, mime string) string {
	ext := "jpg"
	if mime == "image/png" {
		ext = "png"
	} else if mime == "image/webp" {
		ext = "webp"
	}
	return fmt.Sprintf("pages/%04d.%s", page, ext)
}

// WritePackage writes a Store-only ZIP containing manifest.json and numbered page images.
// Store mode lets the HTTP server seek directly to any page without decompressing the archive.
func WritePackage(output io.Writer, pages []PageData, totalPages int, maxBytes int64) (int64, error) {
	if len(pages) == 0 {
		return 0, ErrInvalidPackage
	}
	if totalPages < len(pages) {
		totalPages = len(pages)
	}
	manifest := Manifest{
		Pages:         make([]PageInfo, len(pages)),
		TotalPages:    totalPages,
		RenderedPages: len(pages),
		Truncated:     totalPages > len(pages),
	}
	for i, p := range pages {
		mime := p.MIME
		if mime == "" {
			mime = "image/jpeg"
		}
		manifest.Pages[i] = PageInfo{
			Page:   i + 1,
			Width:  p.Width,
			Height: p.Height,
			MIME:   mime,
			Size:   int64(len(p.Data)),
			entry:  pageEntryName(i+1, mime),
		}
	}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		return 0, err
	}

	bw := &common.BoundedWriter{W: output, Remaining: maxBytes}
	zw := zip.NewWriter(bw)

	header := &zip.FileHeader{Name: ManifestEntry, Method: zip.Store}
	w, err := zw.CreateHeader(header)
	if err != nil {
		_ = zw.Close()
		return 0, err
	}
	if _, err := w.Write(manifestBytes); err != nil {
		_ = zw.Close()
		return 0, err
	}

	for i, p := range pages {
		ph := &zip.FileHeader{Name: manifest.Pages[i].entry, Method: zip.Store}
		pw, err := zw.CreateHeader(ph)
		if err != nil {
			_ = zw.Close()
			return 0, err
		}
		if _, err := pw.Write(p.Data); err != nil {
			_ = zw.Close()
			return 0, err
		}
	}
	if err := zw.Close(); err != nil {
		return 0, err
	}
	return maxBytes - bw.Remaining, nil
}

// ReadManifest reads and validates manifest.json from an image stream package file.
func ReadManifest(f *os.File) (Manifest, []byte, error) {
	info, err := f.Stat()
	if err != nil {
		return Manifest{}, nil, err
	}
	zr, err := zip.NewReader(f, info.Size())
	if err != nil {
		return Manifest{}, nil, ErrInvalidPackage
	}
	for _, entry := range zr.File {
		if entry.Name != ManifestEntry {
			continue
		}
		rc, err := entry.Open()
		if err != nil {
			return Manifest{}, nil, err
		}
		defer rc.Close()
		raw, err := io.ReadAll(io.LimitReader(rc, 2<<20))
		if err != nil {
			return Manifest{}, nil, err
		}
		var m Manifest
		if err := json.Unmarshal(raw, &m); err != nil || len(m.Pages) == 0 {
			return Manifest{}, nil, ErrInvalidPackage
		}
		return m, raw, nil
	}
	return Manifest{}, nil, ErrInvalidPackage
}

// OpenPage locates a 1-based page image inside an image stream package file.
// The caller owns closing the returned ReadCloser.
func OpenPage(f *os.File, page int) (io.ReadCloser, string, int64, error) {
	if page < 1 || page > MaxPages {
		return nil, "", 0, ErrPageNotFound
	}
	info, err := f.Stat()
	if err != nil {
		return nil, "", 0, err
	}
	zr, err := zip.NewReader(f, info.Size())
	if err != nil {
		return nil, "", 0, ErrInvalidPackage
	}
	candidates := []struct {
		name string
		mime string
	}{
		{fmt.Sprintf("pages/%04d.jpg", page), "image/jpeg"},
		{fmt.Sprintf("pages/%04d.png", page), "image/png"},
		{fmt.Sprintf("pages/%04d.webp", page), "image/webp"},
	}
	for _, entry := range zr.File {
		for _, c := range candidates {
			if entry.Name == c.name {
				rc, err := entry.Open()
				if err != nil {
					return nil, "", 0, err
				}
				return rc, c.mime, int64(entry.UncompressedSize64), nil
			}
		}
	}
	return nil, "", 0, ErrPageNotFound
}
