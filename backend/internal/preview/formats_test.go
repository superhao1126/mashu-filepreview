package preview

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"strings"
	"testing"

	"golang.org/x/image/bmp"

	"file-preview/backend/internal/preview/archive"
)

func tempBytesFile(t *testing.T, data []byte) *os.File {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "preview-test-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	if _, err := file.Write(data); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestExtendedImageMetadataAndNames(t *testing.T) {
	cases := []struct {
		name     string
		format   string
		mime     string
		artifact string
	}{
		{"scan.TIFF", "tif", "image/png", "scan.png"},
		{"scan.tif", "tif", "image/png", "scan.png"},
		{"favicon.ICO", "ico", "image/png", "favicon.png"},
		{"bitmap.BMP", "bmp", "image/bmp", "bitmap.BMP"},
		{"vector.SVG", "svg", "image/svg+xml", "vector.SVG"},
	}
	for _, tc := range cases {
		format, ok := FormatOf(tc.name)
		if !ok || format != tc.format {
			t.Fatalf("FormatOf(%q) = (%q, %v)", tc.name, format, ok)
		}
		job := Job{Name: tc.name, Format: format}
		if job.Kind() != "image" || job.ContentType() != tc.mime || job.ArtifactName() != tc.artifact {
			t.Fatalf("job metadata mismatch for %s: kind=%s ct=%s artifact=%s", tc.name, job.Kind(), job.ContentType(), job.ArtifactName())
		}
	}
}

func TestBMPValidation(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 12, 8))
	for y := range 8 {
		for x := range 12 {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8((x * 37) % 256), G: uint8((y * 53) % 256), B: 0x80, A: 0xff})
		}
	}
	var bmpBuf bytes.Buffer
	if err := bmp.Encode(&bmpBuf, img); err != nil {
		t.Fatal(err)
	}
	valid := bmpBuf.Bytes()
	if err := validateArtifact(t.Context(), tempBytesFile(t, valid), "bmp"); err != nil {
		t.Fatalf("valid bmp rejected: %v", err)
	}

	oversized := append([]byte{}, valid...)
	binary.LittleEndian.PutUint32(oversized[18:22], 6000)
	binary.LittleEndian.PutUint32(oversized[22:26], 5000)
	if err := validateArtifact(t.Context(), tempBytesFile(t, oversized), "bmp"); err == nil {
		t.Fatal("oversized bmp accepted")
	}

	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, img)
	if err := validateArtifact(t.Context(), tempBytesFile(t, pngBuf.Bytes()), "bmp"); err == nil {
		t.Fatal("png accepted as bmp")
	}
}

func TestSourceCodeExtensionsSupportedAsText(t *testing.T) {
	for _, ext := range []string{
		"java", "js", "mjs", "cjs", "ts", "tsx", "jsx", "css", "scss", "less",
		"html", "htm", "vue", "py", "php", "go", "sh", "bash", "c", "h",
		"cpp", "hpp", "cs", "rs", "rb", "kt", "swift", "toml",
	} {
		got, ok := FormatOf("sample." + strings.ToUpper(ext))
		if !ok || got != ext {
			t.Fatalf("FormatOf(%q) = (%q, %v)", ext, got, ok)
		}
		j := Job{Name: "a." + ext, Format: ext}
		if j.Kind() != "text" || j.ContentType() != "text/plain; charset=utf-8" {
			t.Fatalf("%s unexpected kind=%s ct=%s", ext, j.Kind(), j.ContentType())
		}
	}
}

func TestArchiveFormatsAndCompoundExtensions(t *testing.T) {
	cases := []struct {
		name    string
		wantFmt string
		wantArt string
	}{
		{"bundle.zip", "zip", "bundle.json"},
		{"app.JAR", "jar", "app.json"},
		{"backup.tar", "tar", "backup.json"},
		{"notes.txt.gz", "gz", "notes.txt.json"},
		{"data.GZIP", "gz", "data.json"},
		{"release.tgz", "tgz", "release.json"},
		{"release.tar.gz", "tgz", "release.json"},
		{"ARCHIVE.TAR.GZ", "tgz", "ARCHIVE.json"},
		{"package.7z", "7z", "package.json"},
		{"files.rar", "rar", "files.json"},
	}
	for _, tc := range cases {
		got, ok := FormatOf(tc.name)
		if !ok || got != tc.wantFmt {
			t.Fatalf("FormatOf(%q) = (%q, %v), want (%q, true)", tc.name, got, ok, tc.wantFmt)
		}
		j := Job{Name: tc.name, Format: got, Profile: archive.Profile}
		if j.Kind() != "archive" || j.ContentType() != "application/json; charset=utf-8" || !j.RetainsSource() {
			t.Fatalf("unexpected archive job metadata for %q: kind=%s ct=%s retains=%v", tc.name, j.Kind(), j.ContentType(), j.RetainsSource())
		}
		if j.ArtifactName() != tc.wantArt {
			t.Fatalf("ArtifactName(%q) = %q, want %q", tc.name, j.ArtifactName(), tc.wantArt)
		}
	}
}

func TestRichDocumentFormatRegistration(t *testing.T) {
	wants := map[string]struct {
		kind    string
		retains bool
	}{
		"ofd":    {"ofd", false},
		"eml":    {"email", true},
		"msg":    {"email", true},
		"xmind":  {"mindmap", false},
		"drawio": {"diagram", false},
		"bpmn":   {"diagram", false},
		"epub":   {"epub", false},
	}
	for ext, want := range wants {
		got, ok := FormatOf("sample." + strings.ToUpper(ext))
		if !ok || got != ext {
			t.Fatalf("FormatOf(%q) = (%q, %v)", ext, got, ok)
		}
		j := Job{Name: "demo." + ext, Format: ext}
		if j.Kind() != want.kind || j.RetainsSource() != want.retains || j.ContentType() != "application/json; charset=utf-8" || j.ArtifactName() != "demo.json" {
			t.Fatalf("%s mismatch: kind=%s retains=%v ct=%s art=%s", ext, j.Kind(), j.RetainsSource(), j.ContentType(), j.ArtifactName())
		}
	}
}

func TestMediaFormatMetadataAndArchiveClassification(t *testing.T) {
	cases := []struct {
		name     string
		ext      string
		kind     string
		mime     string
		artifact string
	}{
		{"song.MP3", "mp3", "audio", "audio/mpeg", "song.MP3"},
		{"voice.wav", "wav", "audio", "audio/wav", "voice.wav"},
		{"podcast.m4a", "m4a", "audio", "audio/mp4", "podcast.m4a"},
		{"demo.mp4", "mp4", "video", "video/mp4", "demo.mp4"},
		{"clip.webm", "webm", "video", "video/webm", "clip.webm"},
	}
	for _, tc := range cases {
		ext, ok := FormatOf(tc.name)
		if !ok || ext != tc.ext {
			t.Fatalf("FormatOf(%q) = (%q, %v), want (%q, true)", tc.name, ext, ok, tc.ext)
		}
		j := Job{Name: tc.name, Format: ext}
		if !j.IsMedia() || j.Kind() != tc.kind || j.ContentType() != tc.mime || j.ArtifactName() != tc.artifact {
			t.Fatalf("%s metadata mismatch: isMedia=%v kind=%s mime=%s artifact=%s",
				tc.name, j.IsMedia(), j.Kind(), j.ContentType(), j.ArtifactName())
		}
	}
	if (Job{Format: "pdf"}).IsMedia() || (Job{Format: "zip"}).IsMedia() {
		t.Fatal("non-media formats reported IsMedia() == true")
	}

	// Verify archive entry classification recognizes audio & video files.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range map[string][]byte{
		"media/demo.mp3": []byte("dummy-mp3-bytes"),
		"media/clip.mp4": []byte("dummy-mp4-bytes"),
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(body)
	}
	_ = zw.Close()

	var out bytes.Buffer
	if _, err := archive.Render(context.Background(), tempBytesFile(t, buf.Bytes()), "zip", "media.zip", 0, &out, 10<<20, 10<<20, classifyEntry); err != nil {
		t.Fatalf("archive.Render failed: %v", err)
	}
	var tree ArchiveTree
	if err := json.Unmarshal(out.Bytes(), &tree); err != nil {
		t.Fatal(err)
	}
	if len(tree.Entries) != 1 || len(tree.Entries[0].Children) != 2 {
		t.Fatalf("unexpected tree entries: %+v", tree.Entries)
	}
	seen := map[string]string{}
	for _, child := range tree.Entries[0].Children {
		if !child.Previewable {
			t.Fatalf("expected media child %s to be previewable (reason=%s)", child.Path, child.Reason)
		}
		seen[child.Name] = child.Kind
	}
	if seen["demo.mp3"] != "audio" || seen["clip.mp4"] != "video" {
		t.Fatalf("unexpected child kinds: %+v", seen)
	}
}
