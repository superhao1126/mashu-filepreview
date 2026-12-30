package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"file-preview/backend/internal/preview"
	"file-preview/backend/internal/source"
)

func (s *handler) urlScope(r *http.Request) string {
	if scope := s.requestScope(r); scope != "" {
		return scope
	}
	if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" ||
		r.Header.Get("X-App-Key") != "" || r.Header.Get("X-App-Secret") != "" {
		return ""
	}
	// Permit address-bar navigation in the loopback console, as well as same-origin iframes.
	site := r.Header.Get("Sec-Fetch-Site")
	if s.permitsLocalConsole(r) && r.Header.Get("Sec-Fetch-Mode") == "navigate" &&
		(site == "none" || site == "same-origin") {
		return "local"
	}
	return ""
}

func sourceFilename(explicit string, response *http.Response) string {
	name := explicit
	if name == "" {
		_, params, _ := mime.ParseMediaType(response.Header.Get("Content-Disposition"))
		name = params["filename"]
	}
	if name == "" {
		name = path.Base(response.Request.URL.Path)
	}
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	return name
}

func validSourceFilename(name string) bool {
	return name != "" && name != "." && name != "/" && len(name) <= 255 &&
		utf8.ValidString(name) && strings.IndexFunc(name, unicode.IsControl) < 0
}

func (s *handler) previewURL(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if r.Method == http.MethodHead {
		w.Header().Set("Allow", "GET")
		logPreviewRejection(r, "url", http.StatusMethodNotAllowed, "method_not_allowed", "", "", "", "", 0, start)
		s.writePreviewFailure(w, r, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	scope := s.urlScope(r)
	if scope == "" {
		logPreviewRejection(r, "url", http.StatusUnauthorized, "authorization_required", "", "", "", "", 0, start)
		w.Header().Set("WWW-Authenticate", `Basic realm="file-preview"`)
		s.writePreviewFailure(w, r, http.StatusUnauthorized, "authorization_required")
		return
	}
	var input urlInput
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil {
			logPreviewRejection(r, "url", http.StatusBadRequest, "invalid_source_request", scope, "", "", "", 0, start)
			s.writePreviewFailure(w, r, http.StatusBadRequest, "invalid_source_request")
			return
		}
		if decoder.Decode(new(any)) != io.EOF {
			logPreviewRejection(r, "url", http.StatusBadRequest, "invalid_source_request", scope, "", "", "", 0, start)
			s.writePreviewFailure(w, r, http.StatusBadRequest, "invalid_source_request")
			return
		}
	} else {
		var err error
		input, err = parseURLInput(r.URL.Query())
		if err != nil {
			logPreviewRejection(r, "url", http.StatusBadRequest, "invalid_source_request", scope, "", "", "", 0, start)
			s.writePreviewFailure(w, r, http.StatusBadRequest, "invalid_source_request")
			return
		}
	}
	if err := input.validate(); err != nil {
		logPreviewRejection(r, "url", http.StatusBadRequest, "invalid_source_request", scope, "", "", "", 0, start)
		s.writePreviewFailure(w, r, http.StatusBadRequest, "invalid_source_request")
		return
	}
	u, err := s.decodeSourceURL(input.URL, input.Encryption)
	if err != nil {
		logPreviewRejection(r, "url", http.StatusBadRequest, "invalid_source_url", scope, "", "", "", 0, start)
		s.writePreviewFailure(w, r, http.StatusBadRequest, "invalid_source_url")
		return
	}
	sourceHost := redactedSourceHost(u)
	if input.Filename == "" {
		input.Filename = u.Query().Get("fullfilename")
	}
	if input.Filename != "" && !validSourceFilename(input.Filename) {
		logPreviewRejection(r, "url", http.StatusBadRequest, "invalid_source_filename", scope, "", "", sourceHost, 0, start)
		s.writePreviewFailure(w, r, http.StatusBadRequest, "invalid_source_filename")
		return
	}
	select {
	case s.uploads <- struct{}{}:
		defer func() { <-s.uploads }()
	default:
		logPreviewRejection(r, "url", http.StatusServiceUnavailable, "uploads_busy", scope, input.Filename, "", sourceHost, 0, start)
		w.Header().Set("Retry-After", "2")
		s.writePreviewFailure(w, r, http.StatusServiceUnavailable, "uploads_busy")
		return
	}
	response, err := s.sources.Get(r.Context(), u)
	if err != nil {
		status, code := sourceErrorStatus(err)
		logPreviewRejection(r, "url", status, code, scope, input.Filename, "", sourceHost, 0, start)
		s.writePreviewFailure(w, r, status, code)
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		logPreviewRejection(r, "url", http.StatusBadGateway, "source_download_failed", scope, input.Filename, "", sourceHost, response.StatusCode, start)
		s.writePreviewProblem(w, r, http.StatusBadGateway, previewProblem{
			Error: "source_download_failed", SourceStatus: response.StatusCode,
		})
		return
	}
	name := sourceFilename(input.Filename, response)
	if !validSourceFilename(name) {
		logPreviewRejection(r, "url", http.StatusBadRequest, "invalid_source_filename", scope, "", "", sourceHost, 0, start)
		s.writePreviewFailure(w, r, http.StatusBadRequest, "invalid_source_filename")
		return
	}
	format, supported := preview.FormatOf(name)
	if !supported {
		logPreviewRejection(r, "url", http.StatusUnsupportedMediaType, "unsupported_format", scope, name, format, sourceHost, 0, start)
		s.writePreviewFailure(w, r, http.StatusUnsupportedMediaType, "unsupported_format")
		return
	}
	upload, err := s.previews.StageUpload(response.Body)
	if err != nil {
		var pathErr *os.PathError
		switch {
		case errors.Is(err, preview.ErrUploadTooLarge):
			logPreviewRejection(r, "url", http.StatusRequestEntityTooLarge, "upload_too_large", scope, name, format, sourceHost, 0, start)
			s.writePreviewFailure(w, r, http.StatusRequestEntityTooLarge, "upload_too_large")
		case errors.Is(err, preview.ErrEmptyUpload):
			logPreviewRejection(r, "url", http.StatusBadRequest, "empty_file", scope, name, format, sourceHost, 0, start)
			s.writePreviewFailure(w, r, http.StatusBadRequest, "empty_file")
		case errors.As(err, &pathErr):
			s.previewInternalError(w, r, err)
		default:
			status, code := sourceErrorStatus(err)
			logPreviewRejection(r, "url", status, code, scope, name, format, sourceHost, 0, start)
			s.writePreviewFailure(w, r, status, code)
		}
		return
	}
	defer upload.Close()
	if err := response.Body.Close(); err != nil {
		status, code := sourceErrorStatus(err)
		logPreviewRejection(r, "url", status, code, scope, name, format, sourceHost, 0, start)
		s.writePreviewFailure(w, r, status, code)
		return
	}
	cacheKey := scope + "\n" + upload.Digest()
	password := input.FilePassword
	if password == "" && input.UsePasswordCache {
		password = s.cachedPassword(cacheKey)
	}
	plain, err := s.previews.UnlockUpload(r.Context(), upload, format, password)
	if err != nil {
		switch {
		case errors.Is(err, preview.ErrFilePassword):
			logPreviewRejection(r, "url", http.StatusBadRequest, "file_password_invalid", scope, name, format, sourceHost, 0, start)
			s.writePreviewFailure(w, r, http.StatusBadRequest, "file_password_invalid")
		case errors.Is(err, preview.ErrArchiveEncrypted):
			logPreviewRejection(r, "url", http.StatusBadRequest, "archive_encrypted", scope, name, format, sourceHost, 0, start)
			s.writePreviewFailure(w, r, http.StatusBadRequest, "archive_encrypted")
		case errors.Is(err, preview.ErrArchiveUnsafePath):
			logPreviewRejection(r, "url", http.StatusBadRequest, "archive_unsafe_path", scope, name, format, sourceHost, 0, start)
			s.writePreviewFailure(w, r, http.StatusBadRequest, "archive_unsafe_path")
		case errors.Is(err, preview.ErrArchiveTooLarge):
			logPreviewRejection(r, "url", http.StatusRequestEntityTooLarge, "archive_too_large", scope, name, format, sourceHost, 0, start)
			s.writePreviewFailure(w, r, http.StatusRequestEntityTooLarge, "archive_too_large")
		case errors.Is(err, preview.ErrUploadTooLarge):
			logPreviewRejection(r, "url", http.StatusRequestEntityTooLarge, "upload_too_large", scope, name, format, sourceHost, 0, start)
			s.writePreviewFailure(w, r, http.StatusRequestEntityTooLarge, "upload_too_large")
		default:
			s.previewInternalError(w, r, err)
		}
		return
	}
	if plain != upload {
		defer plain.Close()
	}
	j, reused, err := s.previews.SubmitWithOptions(r.Context(), scope, name, format, plain, preview.SubmitOptions{
		Force: input.ForceUpdatedCache,
		Mode:  input.OfficePreviewType,
	})
	if errors.Is(err, preview.ErrQueueFull) {
		logPreviewRejection(r, "url", http.StatusServiceUnavailable, "queue_full", scope, name, format, sourceHost, 0, start)
		w.Header().Set("Retry-After", "2")
		s.writePreviewFailure(w, r, http.StatusServiceUnavailable, "queue_full")
		return
	}
	if err != nil {
		s.previewInternalError(w, r, err)
		return
	}
	slog.Info("预览已提交",
		"source", "url", "id", j.ID, "scope", scope, "name", name, "format", format,
		"source_host", sourceHost, "reused", reused, "status", j.Status,
		"remote_ip", clientIP(r), "elapsed_ms", time.Since(start).Milliseconds())
	policy, _ := input.grantPolicy()
	grant, expires := s.newGrantWithPolicy(j, time.Time{}, policy)
	view := s.jobView(j)
	params := input.viewerParams()
	params.Set("grant", grant)
	view.PreviewURL += "?" + params.Encode()
	view.ExpiresAt = &expires
	if password != "" && input.UsePasswordCache {
		s.cachePassword(cacheKey, password)
	}
	if r.Method == http.MethodGet {
		http.Redirect(w, r, view.PreviewURL, http.StatusSeeOther)
		return
	}
	w.Header().Set("Location", view.StatusURL)
	if reused {
		writeJSON(w, http.StatusOK, view)
		return
	}
	writeJSON(w, http.StatusAccepted, view)
}

func sourceErrorStatus(err error) (int, string) {
	var netErr net.Error
	switch {
	case errors.Is(err, source.ErrForbidden):
		return http.StatusForbidden, "source_host_forbidden"
	case errors.Is(err, source.ErrInvalidURL):
		return http.StatusBadRequest, "invalid_source_url"
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout():
		return http.StatusGatewayTimeout, "source_download_timeout"
	default:
		// Do not log URLs here: source query parameters can contain download credentials.
		return http.StatusBadGateway, "source_download_failed"
	}
}
