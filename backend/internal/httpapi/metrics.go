package httpapi

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"

	"file-preview/backend/internal/preview"
)

func (s *handler) collectStats(w http.ResponseWriter, r *http.Request) (preview.StatsSnapshot, bool) {
	if s.requestScope(r) == "" {
		w.Header().Set("WWW-Authenticate", `Basic realm="file-preview"`)
		writeError(w, http.StatusUnauthorized, "authorization_required")
		return preview.StatsSnapshot{}, false
	}
	snapshot, err := s.previews.Stats(r.Context())
	if err != nil {
		s.internalError(w, err)
		return preview.StatsSnapshot{}, false
	}
	snapshot.Queue.ActiveUploads = len(s.uploads)
	snapshot.Queue.ParallelUpload = cap(s.uploads)
	return snapshot, true
}

func (s *handler) stats(w http.ResponseWriter, r *http.Request) {
	snapshot, ok := s.collectStats(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}

func (s *handler) metrics(w http.ResponseWriter, r *http.Request) {
	snapshot, ok := s.collectStats(w, r)
	if !ok {
		return
	}
	payload := formatPrometheusMetrics(snapshot)
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(payload); err != nil {
		slog.Debug("write metrics response", "error", err)
	}
}

func escapePromLabel(value string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return r.Replace(value)
}

func formatPrometheusMetrics(s preview.StatsSnapshot) []byte {
	var b bytes.Buffer

	fmt.Fprintln(&b, "# HELP file_preview_uptime_seconds Process uptime in seconds.")
	fmt.Fprintln(&b, "# TYPE file_preview_uptime_seconds gauge")
	fmt.Fprintf(&b, "file_preview_uptime_seconds %d\n", s.UptimeSeconds)

	fmt.Fprintln(&b, "# HELP file_preview_queue_capacity Maximum number of queued waiting jobs.")
	fmt.Fprintln(&b, "# TYPE file_preview_queue_capacity gauge")
	fmt.Fprintf(&b, "file_preview_queue_capacity %d\n", s.Queue.Capacity)

	fmt.Fprintln(&b, "# HELP file_preview_workers Configured conversion worker count.")
	fmt.Fprintln(&b, "# TYPE file_preview_workers gauge")
	fmt.Fprintf(&b, "file_preview_workers %d\n", s.Queue.Workers)

	fmt.Fprintln(&b, "# HELP file_preview_uploads_active Currently active upload or extraction requests.")
	fmt.Fprintln(&b, "# TYPE file_preview_uploads_active gauge")
	fmt.Fprintf(&b, "file_preview_uploads_active %d\n", s.Queue.ActiveUploads)

	fmt.Fprintln(&b, "# HELP file_preview_uploads_limit Maximum parallel upload or extraction requests.")
	fmt.Fprintln(&b, "# TYPE file_preview_uploads_limit gauge")
	fmt.Fprintf(&b, "file_preview_uploads_limit %d\n", s.Queue.ParallelUpload)

	fmt.Fprintln(&b, "# HELP file_preview_jobs_current Current number of preview jobs in storage by status.")
	fmt.Fprintln(&b, "# TYPE file_preview_jobs_current gauge")
	fmt.Fprintf(&b, "file_preview_jobs_current{status=\"waiting\"} %d\n", s.Queue.Waiting)
	fmt.Fprintf(&b, "file_preview_jobs_current{status=\"converting\"} %d\n", s.Queue.Converting)
	fmt.Fprintf(&b, "file_preview_jobs_current{status=\"ready\"} %d\n", s.Queue.Ready)
	fmt.Fprintf(&b, "file_preview_jobs_current{status=\"failed\"} %d\n", s.Queue.Failed)

	fmt.Fprintln(&b, "# HELP file_preview_cache_bytes Disk usage in bytes of ready cache files and SQLite database.")
	fmt.Fprintln(&b, "# TYPE file_preview_cache_bytes gauge")
	fmt.Fprintf(&b, "file_preview_cache_bytes{type=\"artifact\"} %d\n", s.Cache.ArtifactBytes)
	fmt.Fprintf(&b, "file_preview_cache_bytes{type=\"source\"} %d\n", s.Cache.SourceBytes)
	fmt.Fprintf(&b, "file_preview_cache_bytes{type=\"total\"} %d\n", s.Cache.TotalBytes)
	fmt.Fprintf(&b, "file_preview_cache_bytes{type=\"sqlite\"} %d\n", s.Cache.SQLiteBytes)

	fmt.Fprintln(&b, "# HELP file_preview_cache_max_bytes Configured cache disk quota in bytes (0 means disabled).")
	fmt.Fprintln(&b, "# TYPE file_preview_cache_max_bytes gauge")
	fmt.Fprintf(&b, "file_preview_cache_max_bytes %d\n", s.Cache.MaxBytes)

	fmt.Fprintln(&b, "# HELP file_preview_cache_ttl_seconds Configured cache TTL in seconds (0 means disabled).")
	fmt.Fprintln(&b, "# TYPE file_preview_cache_ttl_seconds gauge")
	fmt.Fprintf(&b, "file_preview_cache_ttl_seconds %d\n", s.Cache.TTLSeconds)

	fmt.Fprintln(&b, "# HELP file_preview_cache_cleanup_runs_total Total background cache cleanup passes completed.")
	fmt.Fprintln(&b, "# TYPE file_preview_cache_cleanup_runs_total counter")
	fmt.Fprintf(&b, "file_preview_cache_cleanup_runs_total %d\n", s.Cache.CleanupRunsTotal)

	fmt.Fprintln(&b, "# HELP file_preview_cache_cleanup_expired_jobs_total Total jobs expired by cache TTL.")
	fmt.Fprintln(&b, "# TYPE file_preview_cache_cleanup_expired_jobs_total counter")
	fmt.Fprintf(&b, "file_preview_cache_cleanup_expired_jobs_total %d\n", s.Cache.CleanupExpiredTotal)

	fmt.Fprintln(&b, "# HELP file_preview_cache_cleanup_evicted_jobs_total Total ready jobs evicted by LRU disk quota.")
	fmt.Fprintln(&b, "# TYPE file_preview_cache_cleanup_evicted_jobs_total counter")
	fmt.Fprintf(&b, "file_preview_cache_cleanup_evicted_jobs_total %d\n", s.Cache.CleanupEvictedTotal)

	fmt.Fprintln(&b, "# HELP file_preview_cache_cleanup_reclaimed_bytes_total Total cache bytes reclaimed by cleanup.")
	fmt.Fprintln(&b, "# TYPE file_preview_cache_cleanup_reclaimed_bytes_total counter")
	fmt.Fprintf(&b, "file_preview_cache_cleanup_reclaimed_bytes_total %d\n", s.Cache.CleanupReclaimedBytes)

	loAvail := 0
	if s.LibreOffice.Available {
		loAvail = 1
	}
	fmt.Fprintln(&b, "# HELP file_preview_libreoffice_available Whether the LibreOffice converter is available (1=yes, 0=no).")
	fmt.Fprintln(&b, "# TYPE file_preview_libreoffice_available gauge")
	fmt.Fprintf(&b, "file_preview_libreoffice_available %d\n", loAvail)

	fmt.Fprintln(&b, "# HELP file_preview_libreoffice_consecutive_failures Consecutive LibreOffice conversion failures since last success.")
	fmt.Fprintln(&b, "# TYPE file_preview_libreoffice_consecutive_failures gauge")
	fmt.Fprintf(&b, "file_preview_libreoffice_consecutive_failures %d\n", s.LibreOffice.ConsecutiveFailures)

	if s.LibreOffice.PoolCapacity > 0 {
		fmt.Fprintln(&b, "# HELP file_preview_libreoffice_pool_capacity Configured LibreOffice parallel conversion slots.")
		fmt.Fprintln(&b, "# TYPE file_preview_libreoffice_pool_capacity gauge")
		fmt.Fprintf(&b, "file_preview_libreoffice_pool_capacity %d\n", s.LibreOffice.PoolCapacity)

		fmt.Fprintln(&b, "# HELP file_preview_libreoffice_pool_active Currently busy LibreOffice conversion slots.")
		fmt.Fprintln(&b, "# TYPE file_preview_libreoffice_pool_active gauge")
		fmt.Fprintf(&b, "file_preview_libreoffice_pool_active %d\n", s.LibreOffice.PoolActive)

		fmt.Fprintln(&b, "# HELP file_preview_libreoffice_warm_slots LibreOffice slots with warmed profiles ready for reuse.")
		fmt.Fprintln(&b, "# TYPE file_preview_libreoffice_warm_slots gauge")
		fmt.Fprintf(&b, "file_preview_libreoffice_warm_slots %d\n", s.LibreOffice.WarmSlots)

		fmt.Fprintln(&b, "# HELP file_preview_libreoffice_active_daemons Currently alive LibreOffice keep-alive helper processes.")
		fmt.Fprintln(&b, "# TYPE file_preview_libreoffice_active_daemons gauge")
		fmt.Fprintf(&b, "file_preview_libreoffice_active_daemons %d\n", s.LibreOffice.ActiveDaemons)

		fmt.Fprintln(&b, "# HELP file_preview_libreoffice_slot_recycles_total Total LibreOffice profile slot recycles performed.")
		fmt.Fprintln(&b, "# TYPE file_preview_libreoffice_slot_recycles_total counter")
		fmt.Fprintf(&b, "file_preview_libreoffice_slot_recycles_total %d\n", s.LibreOffice.SlotRecycles)
	}

	if len(s.Formats) > 0 {
		fmt.Fprintln(&b, "# HELP file_preview_requests_submitted_total Total preview submissions received by format.")
		fmt.Fprintln(&b, "# TYPE file_preview_requests_submitted_total counter")
		for _, f := range s.Formats {
			fmt.Fprintf(&b, "file_preview_requests_submitted_total{format=\"%s\"} %d\n", escapePromLabel(f.Format), f.Submitted)
		}

		fmt.Fprintln(&b, "# HELP file_preview_requests_cache_hits_total Total preview submissions served from existing cache by format.")
		fmt.Fprintln(&b, "# TYPE file_preview_requests_cache_hits_total counter")
		for _, f := range s.Formats {
			fmt.Fprintf(&b, "file_preview_requests_cache_hits_total{format=\"%s\"} %d\n", escapePromLabel(f.Format), f.CacheHits)
		}

		fmt.Fprintln(&b, "# HELP file_preview_conversions_total Total completed preview conversions by format and outcome.")
		fmt.Fprintln(&b, "# TYPE file_preview_conversions_total counter")
		for _, f := range s.Formats {
			label := escapePromLabel(f.Format)
			fmt.Fprintf(&b, "file_preview_conversions_total{format=\"%s\",status=\"ready\"} %d\n", label, f.Ready)
			fmt.Fprintf(&b, "file_preview_conversions_total{format=\"%s\",status=\"failed\"} %d\n", label, f.Failed)
		}

		fmt.Fprintln(&b, "# HELP file_preview_conversion_duration_seconds_sum Total preview conversion duration in seconds by format.")
		fmt.Fprintln(&b, "# TYPE file_preview_conversion_duration_seconds_sum counter")
		for _, f := range s.Formats {
			fmt.Fprintf(&b, "file_preview_conversion_duration_seconds_sum{format=\"%s\"} %.3f\n", escapePromLabel(f.Format), float64(f.DurationMsTotal)/1000.0)
		}

		fmt.Fprintln(&b, "# HELP file_preview_conversion_duration_seconds_count Total completed preview conversions timed by format.")
		fmt.Fprintln(&b, "# TYPE file_preview_conversion_duration_seconds_count counter")
		for _, f := range s.Formats {
			fmt.Fprintf(&b, "file_preview_conversion_duration_seconds_count{format=\"%s\"} %d\n", escapePromLabel(f.Format), f.Completed)
		}

		fmt.Fprintln(&b, "# HELP file_preview_conversion_duration_seconds_max Peak single conversion duration in seconds by format.")
		fmt.Fprintln(&b, "# TYPE file_preview_conversion_duration_seconds_max gauge")
		for _, f := range s.Formats {
			fmt.Fprintf(&b, "file_preview_conversion_duration_seconds_max{format=\"%s\"} %.3f\n", escapePromLabel(f.Format), float64(f.DurationMsMax)/1000.0)
		}

		var hasErrors bool
		for _, f := range s.Formats {
			if len(f.Errors) > 0 {
				hasErrors = true
				break
			}
		}
		if hasErrors {
			fmt.Fprintln(&b, "# HELP file_preview_conversion_errors_total Total failed preview conversions by format and error code.")
			fmt.Fprintln(&b, "# TYPE file_preview_conversion_errors_total counter")
			for _, f := range s.Formats {
				if len(f.Errors) == 0 {
					continue
				}
				codes := make([]string, 0, len(f.Errors))
				for code := range f.Errors {
					codes = append(codes, code)
				}
				sort.Strings(codes)
				label := escapePromLabel(f.Format)
				for _, code := range codes {
					fmt.Fprintf(&b, "file_preview_conversion_errors_total{format=\"%s\",code=\"%s\"} %d\n",
						label, escapePromLabel(code), f.Errors[code])
				}
			}
		}
	}

	return b.Bytes()
}
