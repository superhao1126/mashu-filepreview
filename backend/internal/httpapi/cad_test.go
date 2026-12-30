package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"file-preview/backend/internal/preview"
	"file-preview/backend/internal/preview/cad"
	"file-preview/backend/internal/storage/sqlite"
	"file-preview/frontend"
)

type stubCADConverter struct {
	dxf string
}

func (s stubCADConverter) ConvertDWGToDXF(_ context.Context, _ *os.File, out io.Writer, _ int64) (int64, error) {
	n, err := io.WriteString(out, s.dxf)
	return int64(n), err
}

func minimalSampleDXF() string {
	return strings.Join([]string{
		"0", "SECTION", "2", "HEADER",
		"9", "$ACADVER", "1", "AC1027",
		"0", "ENDSEC",
		"0", "SECTION", "2", "ENTITIES",
		"0", "LINE", "8", "0", "10", "0", "20", "0", "11", "50", "21", "40",
		"0", "CIRCLE", "8", "0", "10", "25", "20", "20", "40", "10",
		"0", "TEXT", "8", "0", "10", "5", "20", "5", "40", "3", "1", "主厂房平面图",
		"0", "ENDSEC", "0", "EOF",
	}, "\n")
}

func testServiceWithCAD(t *testing.T, cadConv preview.CADConverter) http.Handler {
	t.Helper()
	store, err := sqlite.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	svc := preview.NewService(store, nil, preview.Options{
		QueueSize:      8,
		MaxUpload:      16 << 20,
		MaxArtifact:    32 << 20,
		Timeout:        30 * time.Second,
		OfficeRevision: "test-v1",
		CADConverter:   cadConv,
	})
	ctx, cancel := context.WithCancel(context.Background())
	errs, wait := svc.Run(ctx, 1)
	t.Cleanup(func() {
		cancel()
		wait()
		select {
		case err := <-errs:
			t.Errorf("worker error: %v", err)
		default:
		}
	})
	pdfFiles := fstest.MapFS{
		"build/pdf.min.mjs":        {Data: []byte("export {};")},
		"build/pdf.worker.min.mjs": {Data: []byte("export {};")},
	}
	h, err := New(svc, Options{
		Credentials:     []AppCredential{NewAppCredential(appKeyA, scopeA)},
		GrantTTL:        15 * time.Minute,
		FrameAncestors:  "'self'",
		ParallelUploads: 4,
		BodyLimit:       17 << 20,
	}, frontend.Files(), pdfFiles)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestDXFPreviewEndToEnd(t *testing.T) {
	h := testServiceWithCAD(t, nil)
	dxfBytes := []byte(minimalSampleDXF())

	job := responseView(t, uploadFile(h, scopeA, "factory.dxf", dxfBytes), http.StatusAccepted)
	ready := waitStatus(t, h, job, scopeA, preview.Ready)
	if ready.Kind != "cad" || ready.Format != "dxf" {
		t.Fatalf("unexpected DXF job: %+v", ready)
	}

	artifactRec := call(h, http.MethodGet, ready.ArtifactURL, scopeA, nil)
	if artifactRec.Code != http.StatusOK || !strings.HasPrefix(artifactRec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("unexpected DXF artifact response: %d %v", artifactRec.Code, artifactRec.Header())
	}
	var drawing cad.Drawing
	if err := json.Unmarshal(artifactRec.Body.Bytes(), &drawing); err != nil {
		t.Fatal(err)
	}
	if drawing.Version != "AutoCAD 2013" || drawing.EntityCount != 3 {
		t.Fatalf("unexpected DXF drawing: %+v", drawing)
	}

	// Cache reuse on rename
	reused := responseView(t, uploadFile(h, scopeA, "renamed.dxf", dxfBytes), http.StatusOK)
	if reused.ID != job.ID {
		t.Fatalf("expected cache reuse for renamed DXF, got %s vs %s", reused.ID, job.ID)
	}

	// Disguised invalid DXF fails cleanly
	badJob := responseView(t, uploadFile(h, scopeA, "fake.dxf", []byte("not a dxf")), http.StatusAccepted)
	badRes := waitStatus(t, h, badJob, scopeA, preview.Failed)
	if badRes.ErrorCode != "invalid_input" {
		t.Fatalf("expected invalid_input for fake DXF, got %+v", badRes)
	}
}

func TestDWGPreviewWithAndWithoutConverter(t *testing.T) {
	validDWG := make([]byte, 64)
	copy(validDWG, "AC1032")

	// 1. With converter installed: DWG -> DXF -> CAD JSON
	hWith := testServiceWithCAD(t, stubCADConverter{dxf: minimalSampleDXF()})
	job := responseView(t, uploadFile(hWith, scopeA, "plan.dwg", validDWG), http.StatusAccepted)
	ready := waitStatus(t, hWith, job, scopeA, preview.Ready)
	if ready.Kind != "cad" || ready.Format != "dwg" {
		t.Fatalf("unexpected DWG ready job: %+v", ready)
	}
	artifactRec := call(hWith, http.MethodGet, ready.ArtifactURL, scopeA, nil)
	if artifactRec.Code != http.StatusOK {
		t.Fatalf("unexpected DWG artifact HTTP %d", artifactRec.Code)
	}
	var drawing cad.Drawing
	if err := json.Unmarshal(artifactRec.Body.Bytes(), &drawing); err != nil {
		t.Fatal(err)
	}
	if drawing.EntityCount != 3 {
		t.Fatalf("expected 3 entities from converted DWG, got %d", drawing.EntityCount)
	}

	// 2. Without converter: valid DWG reports cad_converter_unavailable; fake DWG still rejected as invalid_input
	hWithout := testServiceWithCAD(t, nil)
	unavailJob := responseView(t, uploadFile(hWithout, scopeA, "plan.dwg", validDWG), http.StatusAccepted)
	unavailRes := waitStatus(t, hWithout, unavailJob, scopeA, preview.Failed)
	if unavailRes.ErrorCode != "cad_converter_unavailable" {
		t.Fatalf("expected cad_converter_unavailable, got %+v", unavailRes)
	}

	fakeDWG := responseView(t, uploadFile(hWithout, scopeA, "fake.dwg", []byte("<html>not dwg</html>0000000000000000")), http.StatusAccepted)
	fakeRes := waitStatus(t, hWithout, fakeDWG, scopeA, preview.Failed)
	if fakeRes.ErrorCode != "invalid_input" {
		t.Fatalf("expected invalid_input for disguised DWG, got %+v", fakeRes)
	}
}
