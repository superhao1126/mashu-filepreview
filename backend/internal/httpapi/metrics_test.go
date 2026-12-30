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
	"file-preview/backend/internal/storage/sqlite"
	"file-preview/frontend"
)

type healthReportingConverter struct {
	fn          testConverter
	health      preview.ConverterHealth
	concurrency int
}

func (c *healthReportingConverter) Convert(ctx context.Context, src *os.File, ext string, out io.Writer, maxBytes int64) (int64, error) {
	return c.fn.Convert(ctx, src, ext, out, maxBytes)
}

func (c *healthReportingConverter) ConvertToXLSX(ctx context.Context, src *os.File, ext string, out io.Writer, maxBytes int64) (int64, error) {
	return c.fn.ConvertToXLSX(ctx, src, ext, out, maxBytes)
}

func (c *healthReportingConverter) Health(context.Context) preview.ConverterHealth {
	return c.health
}

func (c *healthReportingConverter) Concurrency() int {
	return c.concurrency
}

func TestStatsAndPrometheusMetricsEndpoints(t *testing.T) {
	pdfBytes := minimalPDF()
	checkedAt := time.Now().UTC().Truncate(time.Second)
	conv := &healthReportingConverter{
		fn: func(_ context.Context, _ *os.File, _ string, out io.Writer, _ int64) (int64, error) {
			n, err := out.Write(pdfBytes)
			return int64(n), err
		},
		health: preview.ConverterHealth{
			Available:           true,
			Path:                "/opt/libreoffice/program/soffice",
			Version:             "LibreOffice 25.8.0.1",
			LastCheckedAt:       &checkedAt,
			ConsecutiveFailures: 0,
			PoolCapacity:        2,
			WarmSlots:           1,
		},
	}

	st, err := sqlite.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	service := preview.NewService(st, conv, preview.Options{
		QueueSize:            4,
		MaxUpload:            1 << 20,
		MaxArtifact:          1 << 20,
		Timeout:              5 * time.Second,
		OfficeRevision:       "metrics-test",
		CacheTTL:             7 * 24 * time.Hour,
		CacheMaxBytes:        50 << 20,
		CacheCleanupInterval: 10 * time.Minute,
	})
	ctx, cancel := context.WithCancel(context.Background())
	errs, wait := service.Run(ctx, 1)
	t.Cleanup(func() {
		cancel()
		wait()
		select {
		case err := <-errs:
			t.Error(err)
		default:
		}
	})

	handler, err := New(service, Options{
		Credentials:     []AppCredential{NewAppCredential(appKeyA, scopeA)},
		FrameAncestors:  "'self'",
		GrantTTL:        time.Minute,
		ParallelUploads: 8,
		BodyLimit:       (1 << 20) + (64 << 10),
	}, frontend.Files(), fstest.MapFS{})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Unauthenticated access must fail with 401.
	for _, endpoint := range []string{"/api/v1/stats", "/metrics"} {
		resp := call(handler, "GET", endpoint, "", nil)
		if resp.Code != http.StatusUnauthorized {
			t.Fatalf("%s without auth returned %d, want 401", endpoint, resp.Code)
		}
	}

	// 2. Submit a valid txt (then re-upload for cache hit), a docx, and a broken pdf.
	txtView := responseView(t, uploadFile(handler, scopeA, "notes.txt", []byte("hello metrics")), http.StatusAccepted)
	waitStatus(t, handler, txtView, scopeA, preview.Ready)

	// Preview grants (pv1.*) must NOT be able to access /api/v1/stats or /metrics.
	embedResp := call(handler, "POST", txtView.StatusURL+"/embed", scopeA, nil)
	if embedResp.Code != http.StatusOK {
		t.Fatalf("embed status = %d", embedResp.Code)
	}
	var embedBody struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(embedResp.Body.Bytes(), &embedBody); err != nil {
		t.Fatal(err)
	}
	_, grantToken, _ := strings.Cut(embedBody.URL, "grant=")
	for _, endpoint := range []string{"/api/v1/stats", "/metrics"} {
		if resp := call(handler, "GET", endpoint, grantToken, nil); resp.Code != http.StatusUnauthorized {
			t.Fatalf("%s with preview grant returned %d, want 401", endpoint, resp.Code)
		}
	}

	// Re-upload same txt -> reused cache hit (200).
	responseView(t, uploadFile(handler, scopeA, "notes-copy.txt", []byte("hello metrics")), http.StatusOK)

	// Upload docx -> converted via LibreOffice mock -> ready.
	docxView := responseView(t, uploadFile(handler, scopeA, "doc.docx", docxPackage(t, "metrics")), http.StatusAccepted)
	waitStatus(t, handler, docxView, scopeA, preview.Ready)

	// Upload invalid pdf -> failed (invalid_input).
	badPDFView := responseView(t, uploadFile(handler, scopeA, "broken.pdf", []byte("not-a-pdf")), http.StatusAccepted)
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		cur := responseView(t, call(handler, "GET", badPDFView.StatusURL, scopeA, nil), http.StatusOK)
		if cur.Status == preview.Failed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 3. Verify GET /api/v1/stats JSON payload.
	statsResp := call(handler, "GET", "/api/v1/stats", scopeA, nil)
	if statsResp.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/stats = %d: %s", statsResp.Code, statsResp.Body.String())
	}
	var snap preview.StatsSnapshot
	if err := json.Unmarshal(statsResp.Body.Bytes(), &snap); err != nil {
		t.Fatalf("unmarshal stats: %v (%s)", err, statsResp.Body.String())
	}
	if snap.Queue.Ready != 2 || snap.Queue.Failed != 1 || snap.Queue.Waiting != 0 || snap.Queue.Converting != 0 ||
		snap.Queue.Capacity != 4 || snap.Queue.Workers != 1 || snap.Queue.ParallelUpload != 8 {
		t.Fatalf("unexpected queue stats: %+v", snap.Queue)
	}
	if snap.Cache.ReadyJobs != 2 || snap.Cache.ArtifactBytes <= 0 || snap.Cache.TotalBytes != snap.Cache.ArtifactBytes ||
		snap.Cache.SQLiteBytes <= 0 || snap.Cache.MaxBytes != 50<<20 || snap.Cache.TTLSeconds != int64((7*24*time.Hour).Seconds()) {
		t.Fatalf("unexpected cache stats: %+v", snap.Cache)
	}
	if !snap.LibreOffice.Available || snap.LibreOffice.Version != "LibreOffice 25.8.0.1" || snap.LibreOffice.ConsecutiveFailures != 0 {
		t.Fatalf("unexpected libreoffice health: %+v", snap.LibreOffice)
	}
	if snap.Totals.Submitted != 4 || snap.Totals.CacheHits != 1 || snap.Totals.Ready != 2 || snap.Totals.Failed != 1 || snap.Totals.Completed != 3 {
		t.Fatalf("unexpected totals: %+v", snap.Totals)
	}
	if snap.Totals.FailureRate < 0.33 || snap.Totals.FailureRate > 0.34 {
		t.Fatalf("unexpected failure rate: %v", snap.Totals.FailureRate)
	}
	byFmt := map[string]preview.FormatStats{}
	for _, f := range snap.Formats {
		byFmt[f.Format] = f
	}
	if byFmt["txt"].Submitted != 2 || byFmt["txt"].CacheHits != 1 || byFmt["txt"].Ready != 1 {
		t.Fatalf("unexpected txt stats: %+v", byFmt["txt"])
	}
	if byFmt["docx"].Ready != 1 || byFmt["docx"].Failed != 0 {
		t.Fatalf("unexpected docx stats: %+v", byFmt["docx"])
	}
	if byFmt["pdf"].Failed != 1 || byFmt["pdf"].Errors["invalid_artifact"] != 1 {
		t.Fatalf("unexpected pdf stats: %+v", byFmt["pdf"])
	}

	// 4. Verify GET /metrics Prometheus exposition payload.
	metricsResp := call(handler, "GET", "/metrics", scopeA, nil)
	if metricsResp.Code != http.StatusOK {
		t.Fatalf("GET /metrics = %d: %s", metricsResp.Code, metricsResp.Body.String())
	}
	if ct := metricsResp.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain; version=0.0.4") {
		t.Fatalf("unexpected /metrics Content-Type: %q", ct)
	}
	prom := metricsResp.Body.String()
	for _, expected := range []string{
		`file_preview_queue_capacity 4`,
		`file_preview_workers 1`,
		`file_preview_jobs_current{status="ready"} 2`,
		`file_preview_jobs_current{status="failed"} 1`,
		`file_preview_libreoffice_available 1`,
		`file_preview_libreoffice_pool_capacity 2`,
		`file_preview_libreoffice_warm_slots 1`,
		`file_preview_requests_submitted_total{format="txt"} 2`,
		`file_preview_requests_cache_hits_total{format="txt"} 1`,
		`file_preview_conversions_total{format="docx",status="ready"} 1`,
		`file_preview_conversions_total{format="pdf",status="failed"} 1`,
		`file_preview_conversion_errors_total{format="pdf",code="invalid_artifact"} 1`,
	} {
		if !strings.Contains(prom, expected) {
			t.Fatalf("/metrics missing %q\nfull output:\n%s", expected, prom)
		}
	}
}

func TestFastLaneBypassesSaturatedOfficeSlots(t *testing.T) {
	pdfBytes := minimalPDF()
	officeStarted := make(chan struct{}, 2)
	releaseOffice := make(chan struct{})

	conv := &healthReportingConverter{
		concurrency: 1,
		fn: func(ctx context.Context, _ *os.File, _ string, out io.Writer, _ int64) (int64, error) {
			select {
			case officeStarted <- struct{}{}:
			default:
			}
			select {
			case <-releaseOffice:
			case <-ctx.Done():
				return 0, ctx.Err()
			}
			n, err := out.Write(pdfBytes)
			return int64(n), err
		},
	}

	st, err := sqlite.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	service := preview.NewService(st, conv, preview.Options{
		QueueSize:      8,
		MaxUpload:      1 << 20,
		MaxArtifact:    1 << 20,
		Timeout:        5 * time.Second,
		OfficeRevision: "fast-lane-test",
	})
	ctx, cancel := context.WithCancel(context.Background())
	errs, wait := service.Run(ctx, 2)
	t.Cleanup(func() {
		select {
		case <-releaseOffice:
		default:
			close(releaseOffice)
		}
		cancel()
		wait()
		select {
		case err := <-errs:
			t.Error(err)
		default:
		}
	})

	handler, err := New(service, Options{
		Credentials:     []AppCredential{NewAppCredential(appKeyA, scopeA)},
		FrameAncestors:  "'self'",
		GrantTTL:        time.Minute,
		ParallelUploads: 8,
		BodyLimit:       (1 << 20) + (64 << 10),
	}, frontend.Files(), fstest.MapFS{})
	if err != nil {
		t.Fatal(err)
	}

	// Submit two slow Office jobs when office concurrency is 1.
	doc1 := responseView(t, uploadFile(handler, scopeA, "slow1.docx", docxPackage(t, "slow-1")), http.StatusAccepted)
	doc2 := responseView(t, uploadFile(handler, scopeA, "slow2.docx", docxPackage(t, "slow-2")), http.StatusAccepted)
	select {
	case <-officeStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("first slow office job did not start")
	}

	// Submit a lightweight txt file behind the queued second Office job:
	// the second worker must bypass the waiting Office job and finish txt immediately.
	txt := responseView(t, uploadFile(handler, scopeA, "fast.txt", []byte("fast lane content")), http.StatusAccepted)
	waitStatus(t, handler, txt, scopeA, preview.Ready)

	// Now unblock Office conversions and ensure both Office jobs finish cleanly.
	close(releaseOffice)
	waitStatus(t, handler, doc1, scopeA, preview.Ready)
	waitStatus(t, handler, doc2, scopeA, preview.Ready)
}
