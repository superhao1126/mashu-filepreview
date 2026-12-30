package pdfimage

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"os"
	"testing"

	"file-preview/backend/internal/preview/common"
)

func sampleJPEG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestWriteReadManifestAndOpenPage(t *testing.T) {
	p1 := sampleJPEG(t, 120, 160, color.RGBA{R: 220, G: 40, B: 40, A: 255})
	p2 := sampleJPEG(t, 200, 100, color.RGBA{R: 40, G: 120, B: 220, A: 255})

	f, err := os.CreateTemp(t.TempDir(), "stream-*.zip")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	written, err := WritePackage(f, []PageData{
		{Width: 120, Height: 160, MIME: "image/jpeg", Data: p1},
		{Width: 200, Height: 100, MIME: "image/jpeg", Data: p2},
	}, 5, 10<<20)
	if err != nil {
		t.Fatalf("WritePackage failed: %v", err)
	}
	if written <= 0 {
		t.Fatalf("expected positive written size, got %d", written)
	}

	manifest, raw, err := ReadManifest(f)
	if err != nil {
		t.Fatalf("ReadManifest failed: %v", err)
	}
	if len(raw) == 0 || manifest.TotalPages != 5 || manifest.RenderedPages != 2 || !manifest.Truncated {
		t.Fatalf("unexpected manifest: %+v", manifest)
	}
	if len(manifest.Pages) != 2 || manifest.Pages[0].Width != 120 || manifest.Pages[1].Height != 100 {
		t.Fatalf("unexpected page info: %+v", manifest.Pages)
	}

	rc, mime, size, err := OpenPage(f, 2)
	if err != nil {
		t.Fatalf("OpenPage(2) failed: %v", err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if mime != "image/jpeg" || size != int64(len(p2)) || !bytes.Equal(got, p2) {
		t.Fatalf("page 2 mismatch: mime=%s size=%d len=%d", mime, size, len(got))
	}

	if _, _, _, err := OpenPage(f, 0); err != ErrPageNotFound {
		t.Fatalf("expected ErrPageNotFound for page 0, got %v", err)
	}
	if _, _, _, err := OpenPage(f, 3); err != ErrPageNotFound {
		t.Fatalf("expected ErrPageNotFound for page 3, got %v", err)
	}
}

func TestWritePackageRespectsMaxBytes(t *testing.T) {
	p1 := sampleJPEG(t, 120, 160, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	var buf bytes.Buffer
	_, err := WritePackage(&buf, []PageData{{Width: 120, Height: 160, MIME: "image/jpeg", Data: p1}}, 1, 64)
	if err == nil || err != common.ErrUploadTooLarge {
		t.Fatalf("expected ErrUploadTooLarge, got %v", err)
	}
}
