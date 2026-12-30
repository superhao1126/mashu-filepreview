package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"file-preview/backend/internal/preview"
)

const (
	demoUploadPerMinute = 6
	demoUploadPerDay    = 40
	demoSamplePerMinute = 30
	demoMaxGrantTTL     = 15 * time.Minute
	demoWatermarkBrand  = "mashu 在线演示"
)

var demoSampleIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

type demoRateBucket struct {
	uploadMin []time.Time
	uploadDay []time.Time
	sampleMin []time.Time
	lastSeen  time.Time
}

type demoRateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*demoRateBucket
}

func newDemoRateLimiter() *demoRateLimiter {
	return &demoRateLimiter{buckets: make(map[string]*demoRateBucket)}
}

func pruneTimestamps(list []time.Time, cutoff time.Time) []time.Time {
	keep := 0
	for _, ts := range list {
		if ts.After(cutoff) {
			list[keep] = ts
			keep++
		}
	}
	return list[:keep]
}

func (l *demoRateLimiter) sweep(now time.Time) {
	if len(l.buckets) <= 256 {
		return
	}
	staleBefore := now.Add(-24 * time.Hour)
	for ip, b := range l.buckets {
		if b.lastSeen.Before(staleBefore) {
			delete(l.buckets, ip)
		}
	}
}

func (l *demoRateLimiter) allowUpload(ip string, now time.Time) (remMin, remDay int, retryAfter time.Duration, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep(now)

	b := l.buckets[ip]
	if b == nil {
		b = &demoRateBucket{}
		l.buckets[ip] = b
	}
	b.lastSeen = now
	b.uploadMin = pruneTimestamps(b.uploadMin, now.Add(-time.Minute))
	b.uploadDay = pruneTimestamps(b.uploadDay, now.Add(-24*time.Hour))

	if len(b.uploadMin) >= demoUploadPerMinute {
		wait := time.Minute - now.Sub(b.uploadMin[0])
		return 0, max(0, demoUploadPerDay-len(b.uploadDay)), wait, false
	}
	if len(b.uploadDay) >= demoUploadPerDay {
		wait := 24*time.Hour - now.Sub(b.uploadDay[0])
		return max(0, demoUploadPerMinute-len(b.uploadMin)), 0, wait, false
	}
	b.uploadMin = append(b.uploadMin, now)
	b.uploadDay = append(b.uploadDay, now)
	return demoUploadPerMinute - len(b.uploadMin), demoUploadPerDay - len(b.uploadDay), 0, true
}

func (l *demoRateLimiter) allowSample(ip string, now time.Time) (retryAfter time.Duration, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep(now)

	b := l.buckets[ip]
	if b == nil {
		b = &demoRateBucket{}
		l.buckets[ip] = b
	}
	b.lastSeen = now
	b.sampleMin = pruneTimestamps(b.sampleMin, now.Add(-time.Minute))
	if len(b.sampleMin) >= demoSamplePerMinute {
		return time.Minute - now.Sub(b.sampleMin[0]), false
	}
	b.sampleMin = append(b.sampleMin, now)
	return 0, true
}

// demoClientIP extracts the real visitor IP. Forwarded headers are trusted only when
// the direct TCP peer is a loopback or private reverse-proxy address.
func demoClientIP(r *http.Request) string {
	direct := clientIP(r)
	parsed := net.ParseIP(direct)
	if parsed != nil && (parsed.IsLoopback() || parsed.IsPrivate()) {
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			if ip := net.ParseIP(xri); ip != nil {
				return ip.String()
			}
		}
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			first, _, _ := strings.Cut(xff, ",")
			if ip := net.ParseIP(strings.TrimSpace(first)); ip != nil {
				return ip.String()
			}
		}
	}
	return direct
}

type demoSample struct {
	ID           string `json:"id"`
	File         string `json:"-"`
	Name         string `json:"name"`
	Title        string `json:"title"`
	Category     string `json:"category"`
	Description  string `json:"description"`
	Badge        string `json:"badge,omitempty"`
	PasswordHint string `json:"password_hint,omitempty"`
	DefaultMode  string `json:"default_mode,omitempty"`
	Format       string `json:"format"`
	Size         int64  `json:"size"`
}

type demoManifestItem struct {
	ID           string `json:"id"`
	File         string `json:"file"`
	Name         string `json:"name,omitempty"`
	Title        string `json:"title"`
	Category     string `json:"category"`
	Description  string `json:"description"`
	Badge        string `json:"badge,omitempty"`
	PasswordHint string `json:"password_hint,omitempty"`
	DefaultMode  string `json:"default_mode,omitempty"`
}

func (s *handler) loadDemoSamples() []demoSample {
	if s.demoSamplesDir == "" {
		return nil
	}
	manifestPath := filepath.Join(s.demoSamplesDir, "manifest.json")
	if raw, err := os.ReadFile(manifestPath); err == nil {
		var items []demoManifestItem
		if json.Unmarshal(raw, &items) == nil && len(items) > 0 {
			seen := make(map[string]bool, len(items))
			out := make([]demoSample, 0, len(items))
			for _, item := range items {
				if !demoSampleIDPattern.MatchString(item.ID) || seen[item.ID] {
					continue
				}
				if item.File == "" || filepath.Base(item.File) != item.File || strings.Contains(item.File, "..") {
					continue
				}
				fullPath := filepath.Join(s.demoSamplesDir, item.File)
				info, statErr := os.Stat(fullPath)
				if statErr != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
					continue
				}
				displayName := strings.TrimSpace(item.Name)
				if displayName == "" {
					displayName = item.File
				}
				format, supported := preview.FormatOf(displayName)
				if !supported {
					continue
				}
				seen[item.ID] = true
				title := strings.TrimSpace(item.Title)
				if title == "" {
					title = displayName
				}
				cat := strings.TrimSpace(item.Category)
				if cat == "" {
					cat = "文档"
				}
				out = append(out, demoSample{
					ID:           item.ID,
					File:         fullPath,
					Name:         displayName,
					Title:        title,
					Category:     cat,
					Description:  strings.TrimSpace(item.Description),
					Badge:        strings.TrimSpace(item.Badge),
					PasswordHint: strings.TrimSpace(item.PasswordHint),
					DefaultMode:  strings.TrimSpace(item.DefaultMode),
					Format:       format,
					Size:         info.Size(),
				})
			}
			return out
		}
	}

	entries, err := os.ReadDir(s.demoSamplesDir)
	if err != nil {
		return nil
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	out := make([]demoSample, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") || entry.Name() == "manifest.json" {
			continue
		}
		format, supported := preview.FormatOf(entry.Name())
		if !supported {
			continue
		}
		fullPath := filepath.Join(s.demoSamplesDir, entry.Name())
		info, statErr := entry.Info()
		if statErr != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
			continue
		}
		id := strings.ReplaceAll(entry.Name(), " ", "_")
		if !demoSampleIDPattern.MatchString(id) {
			id = "sample-" + strconv.Itoa(len(out)+1)
		}
		out = append(out, demoSample{
			ID:       id,
			File:     fullPath,
			Name:     entry.Name(),
			Title:    entry.Name(),
			Category: "官方样本",
			Format:   format,
			Size:     info.Size(),
		})
		if len(out) >= 32 {
			break
		}
	}
	return out
}

func (s *handler) demoGrantTTL() time.Duration {
	if s.grantTTL > 0 && s.grantTTL < demoMaxGrantTTL {
		return s.grantTTL
	}
	return demoMaxGrantTTL
}

// enforceDemoUploadWatermark ensures visitor-uploaded demo previews always carry a
// visible demo watermark so public demo instances cannot be abused as free clean converters.
func enforceDemoUploadWatermark(raw string) string {
	norm, ok := normalizeWatermark(raw)
	if !ok || norm == "" {
		return demoWatermarkBrand + "\n{{time}}"
	}
	lower := strings.ToLower(norm)
	if strings.Contains(norm, "演示") || strings.Contains(lower, "demo") {
		return norm
	}
	lines := strings.Split(norm, "\n")
	if len(lines) >= 4 {
		lines[3] = demoWatermarkBrand
	} else {
		lines = append(lines, demoWatermarkBrand)
	}
	joined := strings.Join(lines, "\n")
	if len(joined) > 512 {
		return demoWatermarkBrand + "\n{{time}}"
	}
	return joined
}

func (s *handler) demoSamples(w http.ResponseWriter, r *http.Request) {
	if !s.demoMode {
		http.NotFound(w, r)
		return
	}
	samples := s.loadDemoSamples()
	if samples == nil {
		samples = []demoSample{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"samples":        samples,
		"max_upload_mib": int(s.demoMaxUpload >> 20),
		"limits": map[string]int{
			"upload_per_minute": demoUploadPerMinute,
			"upload_per_day":    demoUploadPerDay,
		},
	})
}

func (s *handler) demoSamplePreview(w http.ResponseWriter, r *http.Request) {
	if !s.demoMode {
		http.NotFound(w, r)
		return
	}
	start := time.Now()
	scope := s.creds.PrimaryScope()
	if scope == "" {
		writeError(w, http.StatusServiceUnavailable, "demo_unavailable")
		return
	}
	ip := demoClientIP(r)
	if wait, allowed := s.demoLimit.allowSample(ip, start); !allowed {
		secs := retryAfterSeconds(wait)
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error":       "demo_rate_limited",
			"retry_after": secs,
		})
		return
	}

	sampleID := r.PathValue("id")
	var sample *demoSample
	for _, item := range s.loadDemoSamples() {
		if item.ID == sampleID {
			cp := item
			sample = &cp
			break
		}
	}
	if sample == nil {
		writeError(w, http.StatusNotFound, "sample_not_found")
		return
	}

	var req struct {
		OfficePreviewType string          `json:"officePreviewType"`
		Watermark         string          `json:"watermark"`
		WatermarkStyle    *WatermarkStyle `json:"watermarkStyle,omitempty"`
		AllowDownload     bool            `json:"allowDownload"`
		AllowPrint        bool            `json:"allowPrint"`
		AllowCopy         *bool           `json:"allowCopy,omitempty"`
	}
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid_embed_request")
			return
		}
	}
	modeRaw := req.OfficePreviewType
	if modeRaw == "" {
		modeRaw = sample.DefaultMode
	}
	mode, validMode := preview.NormalizeMode(modeRaw)
	if !validMode {
		writeError(w, http.StatusBadRequest, "invalid_preview_mode")
		return
	}
	policy, validPolicy := grantPolicy{
		Watermark:      req.Watermark,
		WatermarkStyle: req.WatermarkStyle,
		AllowDownload:  req.AllowDownload,
		AllowPrint:     req.AllowPrint,
		DisallowCopy:   req.AllowCopy != nil && !*req.AllowCopy,
	}.normalized()
	if !validPolicy {
		writeError(w, http.StatusBadRequest, "invalid_embed_request")
		return
	}

	select {
	case s.uploads <- struct{}{}:
		defer func() { <-s.uploads }()
	default:
		w.Header().Set("Retry-After", "2")
		writeError(w, http.StatusServiceUnavailable, "uploads_busy")
		return
	}

	f, err := os.Open(sample.File)
	if err != nil {
		writeError(w, http.StatusNotFound, "sample_not_found")
		return
	}
	defer f.Close()

	upload, err := s.previews.StageUpload(f)
	if err != nil {
		s.internalError(w, err)
		return
	}
	defer upload.Close()

	j, reused, err := s.previews.SubmitWithOptions(r.Context(), scope, sample.Name, sample.Format, upload, preview.SubmitOptions{Mode: mode})
	if errors.Is(err, preview.ErrQueueFull) {
		w.Header().Set("Retry-After", "2")
		writeError(w, http.StatusServiceUnavailable, "queue_full")
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}

	expiresAt := time.Now().Add(s.demoGrantTTL()).UTC()
	grant, expires := s.newGrantWithPolicy(j, expiresAt, policy)
	view := s.jobView(j)
	view.PreviewURL += "?grant=" + grant
	view.ExpiresAt = &expires

	slog.Info("演示样本预览已签发",
		"sample_id", sample.ID, "id", j.ID, "format", j.Format, "mode", mode,
		"reused", reused, "remote_ip", ip, "elapsed_ms", time.Since(start).Milliseconds())

	if reused {
		writeJSON(w, http.StatusOK, view)
		return
	}
	writeJSON(w, http.StatusAccepted, view)
}

func parseDemoBoolField(raw string, fallback bool) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

func (s *handler) demoUpload(w http.ResponseWriter, r *http.Request) {
	if !s.demoMode {
		http.NotFound(w, r)
		return
	}
	start := time.Now()
	scope := s.creds.PrimaryScope()
	if scope == "" {
		writeError(w, http.StatusServiceUnavailable, "demo_unavailable")
		return
	}
	ip := demoClientIP(r)
	remMin, remDay, wait, allowed := s.demoLimit.allowUpload(ip, start)
	if !allowed {
		secs := retryAfterSeconds(wait)
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error":            "demo_rate_limited",
			"retry_after":      secs,
			"remaining_minute": remMin,
			"remaining_day":    remDay,
		})
		return
	}

	select {
	case s.uploads <- struct{}{}:
		defer func() { <-s.uploads }()
	default:
		w.Header().Set("Retry-After", "2")
		writeError(w, http.StatusServiceUnavailable, "uploads_busy")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, s.demoMaxUpload+(64<<10))
	reader, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "multipart_required")
		return
	}
	var (
		name         string
		format       string
		upload       *preview.Upload
		modeRaw      string
		watermarkRaw string
		wmColor      string
		wmOpacityRaw string
		wmAngleRaw   string
		wmSizeRaw    string
		allowDL      = false
		allowPrint   = false
		allowCopy    = true
	)
	defer func() {
		if upload != nil {
			upload.Close()
		}
	}()

	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			status, code := multipartErrorStatus(err)
			writeError(w, status, code)
			return
		}
		switch part.FormName() {
		case "file":
			if upload != nil {
				writeError(w, http.StatusBadRequest, "expected_one_file")
				return
			}
			name = path.Base(strings.ReplaceAll(part.FileName(), "\\", "/"))
			if name == "." || name == "/" || len(name) > 255 ||
				!utf8.ValidString(name) || strings.IndexFunc(name, unicode.IsControl) >= 0 {
				writeError(w, http.StatusBadRequest, "invalid_file_field")
				return
			}
			var supported bool
			format, supported = preview.FormatOf(name)
			if !supported {
				writeError(w, http.StatusUnsupportedMediaType, "unsupported_format")
				return
			}
			// Enforce demoMaxUpload independently of the server's global MaxUpload.
			bounded := &demoSizeLimitedReader{r: part, limit: s.demoMaxUpload}
			var stageErr error
			upload, stageErr = s.previews.StageUpload(bounded)
			if bounded.exceeded {
				if upload != nil {
					upload.Close()
					upload = nil
				}
				writeError(w, http.StatusRequestEntityTooLarge, "upload_too_large")
				return
			}
			if stageErr != nil {
				switch {
				case errors.Is(stageErr, preview.ErrUploadTooLarge):
					writeError(w, http.StatusRequestEntityTooLarge, "upload_too_large")
				case errors.Is(stageErr, preview.ErrEmptyUpload):
					writeError(w, http.StatusBadRequest, "empty_file")
				default:
					status, code := multipartErrorStatus(stageErr)
					writeError(w, status, code)
				}
				return
			}
		case "officePreviewType":
			raw, _ := io.ReadAll(io.LimitReader(part, 64))
			modeRaw = string(raw)
		case "watermark":
			raw, _ := io.ReadAll(io.LimitReader(part, 1024))
			watermarkRaw = string(raw)
		case "watermarkColor":
			raw, _ := io.ReadAll(io.LimitReader(part, 32))
			wmColor = strings.TrimSpace(string(raw))
		case "watermarkOpacity":
			raw, _ := io.ReadAll(io.LimitReader(part, 32))
			wmOpacityRaw = strings.TrimSpace(string(raw))
		case "watermarkAngle":
			raw, _ := io.ReadAll(io.LimitReader(part, 32))
			wmAngleRaw = strings.TrimSpace(string(raw))
		case "watermarkFontSize":
			raw, _ := io.ReadAll(io.LimitReader(part, 32))
			wmSizeRaw = strings.TrimSpace(string(raw))
		case "allowDownload":
			raw, _ := io.ReadAll(io.LimitReader(part, 16))
			allowDL = parseDemoBoolField(string(raw), false)
		case "allowPrint":
			raw, _ := io.ReadAll(io.LimitReader(part, 16))
			allowPrint = parseDemoBoolField(string(raw), false)
		case "allowCopy":
			raw, _ := io.ReadAll(io.LimitReader(part, 16))
			allowCopy = parseDemoBoolField(string(raw), true)
		}
	}
	if upload == nil {
		writeError(w, http.StatusBadRequest, "expected_one_file")
		return
	}
	mode, validMode := preview.NormalizeMode(modeRaw)
	if !validMode {
		writeError(w, http.StatusBadRequest, "invalid_preview_mode")
		return
	}

	var style *WatermarkStyle
	if wmColor != "" || wmOpacityRaw != "" || wmAngleRaw != "" || wmSizeRaw != "" {
		st := &WatermarkStyle{Color: wmColor}
		if wmOpacityRaw != "" {
			if v, err := strconv.ParseFloat(wmOpacityRaw, 64); err == nil {
				st.Opacity = v
			}
		}
		if wmAngleRaw != "" {
			if v, err := strconv.Atoi(wmAngleRaw); err == nil {
				st.Angle = &v
			}
		}
		if wmSizeRaw != "" {
			if v, err := strconv.Atoi(wmSizeRaw); err == nil {
				st.FontSize = v
			}
		}
		style = st
	}
	policy, validPolicy := grantPolicy{
		Watermark:      enforceDemoUploadWatermark(watermarkRaw),
		WatermarkStyle: style,
		AllowDownload:  allowDL,
		AllowPrint:     allowPrint,
		DisallowCopy:   !allowCopy,
	}.normalized()
	if !validPolicy {
		policy = grantPolicy{
			Watermark:     demoWatermarkBrand + "\n{{time}}",
			AllowDownload: allowDL,
			AllowPrint:    allowPrint,
			DisallowCopy:  !allowCopy,
		}
	}

	j, reused, err := s.previews.SubmitWithOptions(r.Context(), scope, name, format, upload, preview.SubmitOptions{Mode: mode})
	if errors.Is(err, preview.ErrQueueFull) {
		w.Header().Set("Retry-After", "2")
		writeError(w, http.StatusServiceUnavailable, "queue_full")
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}

	expiresAt := time.Now().Add(s.demoGrantTTL()).UTC()
	grant, expires := s.newGrantWithPolicy(j, expiresAt, policy)
	view := s.jobView(j)
	view.PreviewURL += "?grant=" + grant
	view.ExpiresAt = &expires

	slog.Info("演示上传预览已提交",
		"id", j.ID, "name", name, "format", format, "mode", mode,
		"reused", reused, "remote_ip", ip, "elapsed_ms", time.Since(start).Milliseconds())

	resp := struct {
		previewResponse
		RemainingMinute int `json:"remaining_minute"`
		RemainingDay    int `json:"remaining_day"`
	}{
		previewResponse: view,
		RemainingMinute: remMin,
		RemainingDay:    remDay,
	}
	if reused {
		writeJSON(w, http.StatusOK, resp)
		return
	}
	writeJSON(w, http.StatusAccepted, resp)
}

type demoSizeLimitedReader struct {
	r        io.Reader
	limit    int64
	read     int64
	exceeded bool
}

func (d *demoSizeLimitedReader) Read(p []byte) (int, error) {
	if d.exceeded {
		return 0, preview.ErrUploadTooLarge
	}
	rem := d.limit - d.read + 1
	if int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := d.r.Read(p)
	d.read += int64(n)
	if d.read > d.limit {
		d.exceeded = true
		return 0, preview.ErrUploadTooLarge
	}
	return n, err
}
