package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"file-preview/backend/internal/converter/libreoffice"
	"file-preview/backend/internal/preview"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/xuri/excelize/v2"
)

func minimalXLSXBytes(t *testing.T) []byte {
	t.Helper()
	book := excelize.NewFile()
	defer book.Close()
	_ = book.SetSheetName("Sheet1", "数据")
	_ = book.SetCellValue("数据", "A1", "项目")
	_ = book.SetCellValue("数据", "B1", "金额")
	_, _ = book.NewSheet("汇总")
	_ = book.SetCellValue("汇总", "A1", "总计")
	buf, err := book.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func legacySample(t *testing.T, ext string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "preview", "testdata", "legacy", "sample."+ext))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestLegacyOfficeUploadsAndLinks(t *testing.T) {
	xlsxMock := minimalXLSXBytes(t)
	for _, ext := range []string{"doc", "xls", "ppt"} {
		t.Run(ext, func(t *testing.T) {
			data := legacySample(t, ext)
			var conversions atomic.Int32
			converter := testConverter(func(_ context.Context, source *os.File, format string, output io.Writer, _ int64) (int64, error) {
				conversions.Add(1)
				body, err := io.ReadAll(source)
				if err != nil || format != ext || !bytes.Equal(body, data) {
					t.Errorf("unexpected %s converter input: format=%s, err=%v", ext, format, err)
				}
				if ext == "xls" {
					return io.Copy(output, bytes.NewReader(xlsxMock))
				}
				return io.Copy(output, bytes.NewReader(minimalPDF()))
			})
			handler := sourceService(t, converter)
			job := responseView(t, uploadFile(handler, scopeA, "示例."+strings.ToUpper(ext), data), http.StatusAccepted)
			ready := waitStatus(t, handler, job, scopeA, preview.Ready)
			wantKind := "pdf"
			if ext == "xls" {
				wantKind = "spreadsheet"
			}
			if ready.Format != ext || ready.Kind != wantKind {
				t.Fatalf("unexpected legacy preview: %+v (want kind=%s)", ready, wantKind)
			}
			artifact := call(handler, http.MethodGet, ready.ArtifactURL, scopeA, nil)
			if ext == "xls" {
				if artifact.Code != http.StatusOK || !strings.HasPrefix(artifact.Header().Get("Content-Type"), "application/json") {
					t.Fatalf("invalid legacy spreadsheet artifact: HTTP %d %v", artifact.Code, artifact.Header())
				}
				var view struct{ Sheets []struct{ Name string } }
				if err := json.Unmarshal(artifact.Body.Bytes(), &view); err != nil || len(view.Sheets) != 2 {
					t.Fatalf("unexpected xls grid: %v (%s)", err, artifact.Body.String())
				}
			} else if artifact.Code != http.StatusOK || artifact.Header().Get("Content-Type") != "application/pdf" ||
				!bytes.Equal(artifact.Body.Bytes(), minimalPDF()) {
				t.Fatalf("invalid legacy PDF artifact: HTTP %d", artifact.Code)
			}
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Disposition", `attachment; filename="download.`+ext+`"`)
				w.Write(data)
			}))
			defer origin.Close()
			linked := responseView(t, importURL(handler, scopeA, urlInput{URL: origin.URL + "/download"}), http.StatusOK)
			if linked.ID != job.ID || conversions.Load() != 1 || linked.PreviewURL == "" {
				t.Fatalf("link import did not reuse converted upload: %+v, calls=%d", linked, conversions.Load())
			}
			invalid := responseView(t, uploadFile(handler, scopeA, "broken."+ext, []byte("not an Office file")), http.StatusAccepted)
			failed := waitStatus(t, handler, invalid, scopeA, preview.Failed)
			if failed.ErrorCode != "invalid_input" || failed.ArtifactURL != "" || conversions.Load() != 1 {
				t.Fatalf("invalid legacy file reached converter or was published: %+v", failed)
			}
		})
	}
}

func TestRTFSavedAsDocUpload(t *testing.T) {
	rtf := []byte(`{\rtf1\ansi\deff0 contract}`)
	var conversions atomic.Int32
	converter := testConverter(func(_ context.Context, source *os.File, format string, output io.Writer, _ int64) (int64, error) {
		conversions.Add(1)
		body, err := io.ReadAll(source)
		if err != nil || format != "doc" || !bytes.Equal(body, rtf) {
			t.Errorf("unexpected rtf-as-doc converter input: format=%s, err=%v", format, err)
		}
		return io.Copy(output, bytes.NewReader(minimalPDF()))
	})
	handler := sourceService(t, converter)
	job := responseView(t, uploadFile(handler, scopeA, "协议.doc", rtf), http.StatusAccepted)
	ready := waitStatus(t, handler, job, scopeA, preview.Ready)
	if ready.Format != "doc" || ready.Kind != "pdf" || conversions.Load() != 1 {
		t.Fatalf("unexpected rtf-as-doc preview: %+v, calls=%d", ready, conversions.Load())
	}
}

// Opt in to exercise real LibreOffice through both public creation entry points.
func TestLegacyOfficeLibreOffice(t *testing.T) {
	path := os.Getenv("PREVIEW_TEST_SOFFICE")
	if path == "" {
		t.Skip("set PREVIEW_TEST_SOFFICE to run real legacy Office conversions")
	}
	t.Setenv("PREVIEW_SOFFICE_PATH", path)
	converter, err := libreoffice.New(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	for _, ext := range []string{"doc", "xls", "ppt"} {
		t.Run(ext, func(t *testing.T) {
			data := legacySample(t, ext)
			handler := sourceService(t, converter)
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(data) }))
			defer origin.Close()
			for _, entry := range []string{"upload", "url"} {
				var job previewResponse
				if entry == "upload" {
					job = responseView(t, uploadFile(handler, scopeA, "sample."+ext, data), http.StatusAccepted)
				} else {
					job = responseView(t, importURL(handler, scopeA, urlInput{
						URL: origin.URL + "/sample." + ext, ForceUpdatedCache: true,
					}), http.StatusAccepted)
				}
				ready := waitStatus(t, handler, job, scopeA, preview.Ready)
				artifact := call(handler, http.MethodGet, ready.ArtifactURL, scopeA, nil)
				if ext == "xls" {
					if ready.Kind != "spreadsheet" || artifact.Code != http.StatusOK ||
						!strings.HasPrefix(artifact.Header().Get("Content-Type"), "application/json") {
						t.Fatalf("%s %s did not produce spreadsheet JSON: %+v", entry, ext, ready)
					}
					var view struct{ Sheets []struct{ Name string } }
					if err := json.Unmarshal(artifact.Body.Bytes(), &view); err != nil || len(view.Sheets) != 2 {
						t.Fatalf("%s %s sheets: got %d (%v), want 2", entry, ext, len(view.Sheets), err)
					}
					continue
				}
				if ready.Kind != "pdf" || artifact.Code != http.StatusOK ||
					artifact.Header().Get("Content-Type") != "application/pdf" || !bytes.HasPrefix(artifact.Body.Bytes(), []byte("%PDF-")) {
					t.Fatalf("%s %s did not produce a PDF: %+v", entry, ext, ready)
				}
				pages, err := api.PageCount(t.Context(), bytes.NewReader(artifact.Body.Bytes()), model.NewDefaultConfiguration())
				wantPages := 2 // Two slides in PPT.
				if ext == "doc" {
					wantPages = 1
				}
				if err != nil || pages != wantPages {
					t.Fatalf("%s %s page count: got %d (%v), want %d", entry, ext, pages, err, wantPages)
				}
				// Optional output directory allows rendering the actual API artifacts for visual QA.
				if output := os.Getenv("PREVIEW_TEST_OUTPUT_DIR"); output != "" {
					if err := os.MkdirAll(output, 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(output, ext+"-"+entry+".pdf"), artifact.Body.Bytes(), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}
