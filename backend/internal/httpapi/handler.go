package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"file-preview/backend/internal/preview"
	"file-preview/backend/internal/source"
	"file-preview/docs"
)

type Options struct {
	Credentials     []AppCredential
	CredentialStore *CredentialStore
	GrantTTL        time.Duration
	FrameAncestors  string
	ParallelUploads int
	BodyLimit       int64
	LocalConsole    bool
	LocalConsoleKey [32]byte
	SourceHosts     []string
	SourceTimeout   time.Duration
	URLAESKey       string
	Version         string
	DemoMode        bool
	DemoSamplesDir  string
	DemoMaxUpload   int64
}

type handler struct {
	previews       *preview.Service
	page           *template.Template
	uploads        chan struct{}
	creds          *CredentialStore
	grantTTL       time.Duration
	frameAncestors string
	bodyLimit      int64
	localConsole   bool
	localKey       [32]byte
	sources        *source.Client
	urlAESKey      []byte
	passwordMu     sync.Mutex
	passwords      map[string]passwordEntry
	unlockMu       sync.Mutex
	unlockFailures map[string]unlockFailureState
	demoMode       bool
	demoSamplesDir string
	demoMaxUpload  int64
	demoPage       []byte
	demoLimit      *demoRateLimiter
}

func New(previews *preview.Service, options Options, viewer, pdfFiles fs.FS) (http.Handler, error) {
	home, err := fs.ReadFile(viewer, "src/index.html")
	if err != nil {
		return nil, err
	}
	integration, err := fs.ReadFile(viewer, "src/integrated.html")
	if err != nil {
		return nil, err
	}
	welcomeTpl, err := template.ParseFS(viewer, "src/welcome.html")
	if err != nil {
		return nil, err
	}
	version := strings.TrimSpace(options.Version)
	if version == "" {
		version = "dev"
	}
	var welcomeBuf bytes.Buffer
	if err := welcomeTpl.Execute(&welcomeBuf, struct{ Version string }{Version: version}); err != nil {
		return nil, err
	}
	welcome := welcomeBuf.Bytes()
	var demoPage []byte
	if options.DemoMode {
		demoTpl, err := template.ParseFS(viewer, "src/demo.html")
		if err != nil {
			return nil, err
		}
		var demoBuf bytes.Buffer
		if err := demoTpl.Execute(&demoBuf, struct{ Version string }{Version: version}); err != nil {
			return nil, err
		}
		demoPage = demoBuf.Bytes()
	}
	page, err := template.ParseFS(viewer, "src/preview.html")
	if err != nil {
		return nil, err
	}
	assets, err := fs.Sub(viewer, "src/assets")
	if err != nil {
		return nil, err
	}
	sources, err := source.New(options.SourceHosts, options.SourceTimeout)
	if err != nil {
		return nil, err
	}
	creds := options.CredentialStore
	if creds == nil {
		creds = NewCredentialStore(options.Credentials...)
	}
	demoMaxUpload := options.DemoMaxUpload
	if demoMaxUpload <= 0 {
		demoMaxUpload = 10 << 20
	}
	h := &handler{
		previews: previews, page: page, uploads: make(chan struct{}, options.ParallelUploads),
		creds: creds, grantTTL: options.GrantTTL, frameAncestors: options.FrameAncestors,
		bodyLimit: options.BodyLimit, localConsole: options.LocalConsole, localKey: options.LocalConsoleKey,
		sources:        sources,
		urlAESKey:      []byte(options.URLAESKey),
		passwords:      make(map[string]passwordEntry),
		unlockFailures: make(map[string]unlockFailureState),
		demoMode:       options.DemoMode,
		demoSamplesDir: options.DemoSamplesDir,
		demoMaxUpload:  demoMaxUpload,
		demoPage:       demoPage,
		demoLimit:      newDemoRateLimiter(),
	}
	return h.routes(home, welcome, integration, staticFiles(assets), staticFiles(pdfFiles)), nil
}

func (s *handler) routes(home, welcome, integration []byte, viewerAssets, pdfAssets http.Handler) http.Handler {
	mux := http.NewServeMux()
	serveDemoPage := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; "+
			"img-src 'self' data:; connect-src 'self'; frame-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		_, _ = w.Write(s.demoPage)
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		if s.demoMode {
			serveDemoPage(w)
			return
		}
		if !s.permitsLocalConsole(r) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; img-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
			_, _ = w.Write(welcome)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; "+
			"img-src 'self'; connect-src 'self'; frame-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		_, _ = w.Write(home)
	})
	mux.HandleFunc("GET /demo", func(w http.ResponseWriter, r *http.Request) {
		if !s.demoMode {
			http.NotFound(w, r)
			return
		}
		serveDemoPage(w)
	})
	mux.HandleFunc("GET /demo/api/samples", s.demoSamples)
	mux.HandleFunc("POST /demo/api/samples/{id}/preview", s.demoSamplePreview)
	mux.HandleFunc("POST /demo/api/upload", s.demoUpload)
	mux.HandleFunc("GET /index", func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = "/"
		mux.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /integrated", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; frame-ancestors 'none'; base-uri 'none'")
		w.Write(integration)
	})
	mux.HandleFunc("GET /docs", func(w http.ResponseWriter, r *http.Request) {
		var rawNonce [16]byte
		_, _ = rand.Read(rawNonce[:])
		nonce := base64.RawStdEncoding.EncodeToString(rawNonce[:])
		body := bytes.Replace(docs.APIDocsHTML, []byte("<style>"), []byte(`<style nonce="`+nonce+`">`), 1)
		body = bytes.Replace(body, []byte("<script>"), []byte(`<script nonce="`+nonce+`">`), 1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+nonce+"'; style-src 'nonce-"+nonce+"'; "+
			"connect-src 'self' http: https:; img-src 'self' data:; frame-src 'self' http: https:; frame-ancestors 'none'; base-uri 'none'")
		_, _ = w.Write(body)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := s.previews.Ping(r.Context()); err != nil {
			writeError(w, http.StatusServiceUnavailable, "database_unavailable")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/v1/stats", s.stats)
	mux.HandleFunc("GET /metrics", s.metrics)
	mux.HandleFunc("POST /api/v1/cache/purge", s.purgeCache)
	mux.HandleFunc("POST /api/v1/previews", s.upload)
	mux.HandleFunc("POST /api/v1/previews/url", s.previewURL)
	mux.HandleFunc("GET /onlinePreview", s.previewURL)
	mux.HandleFunc("GET /api/v1/previews/{id}", s.status)
	mux.HandleFunc("DELETE /api/v1/previews/{id}", s.deletePreview)
	mux.HandleFunc("POST /api/v1/previews/{id}/embed", s.embed)
	mux.HandleFunc("POST /api/v1/previews/{id}/unlock", s.unlockPreview)
	mux.HandleFunc("GET /api/v1/previews/{id}/artifact", s.artifact)
	mux.HandleFunc("GET /api/v1/previews/{id}/pages/{page}", s.imagePage)
	mux.HandleFunc("POST /api/v1/previews/{id}/mode", s.switchMode)
	mux.HandleFunc("POST /api/v1/previews/{id}/entries/preview", s.archiveEntryPreview)
	mux.HandleFunc("GET /preview/{id}", s.viewer)
	mux.Handle("GET /assets/", http.StripPrefix("/assets/", viewerAssets))
	mux.Handle("GET /pdfjs/", http.StripPrefix("/pdfjs/", pdfAssets))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "private, no-store")
		mux.ServeHTTP(w, r)
	})
}

type previewResponse struct {
	ID             string         `json:"id"`
	Name           string         `json:"name"`
	Format         string         `json:"format"`
	Kind           string         `json:"kind"`
	Mode           string         `json:"mode,omitempty"`
	AvailableModes []string       `json:"available_modes,omitempty"`
	Status         preview.Status `json:"status"`
	ErrorCode      string         `json:"error_code,omitempty"`
	Unlockable     bool           `json:"unlockable,omitempty"`
	StatusURL      string         `json:"status_url"`
	PreviewURL     string         `json:"preview_url"`
	ArtifactURL    string         `json:"artifact_url,omitempty"`
	UpdatedAt      time.Time      `json:"updated_at"`
	ExpiresAt      *time.Time     `json:"expires_at,omitempty"`
}

func (s *handler) jobView(j preview.Job) previewResponse {
	view := previewResponse{
		ID: j.ID, Name: j.Name, Format: j.Format, Kind: j.Kind(), Mode: j.Mode(),
		AvailableModes: s.previews.AvailableModes(j),
		Status:         j.Status, ErrorCode: j.ErrorCode,
		Unlockable: s.previews.HasLockedSource(j),
		StatusURL:  "/api/v1/previews/" + j.ID, PreviewURL: "/preview/" + j.ID,
		UpdatedAt: time.UnixMilli(j.Updated).UTC(),
	}
	if j.Status == preview.Ready {
		view.ArtifactURL = view.StatusURL + "/artifact"
	}
	return view
}

func (s *handler) upload(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	scope := s.requestScope(r)
	if scope == "" {
		logPreviewRejection(r, "upload", http.StatusUnauthorized, "authorization_required", "", "", "", "", 0, start)
		w.Header().Set("WWW-Authenticate", `Basic realm="file-preview"`)
		writeError(w, http.StatusUnauthorized, "authorization_required")
		return
	}
	requestedMode, validMode := preview.NormalizeMode(r.URL.Query().Get("officePreviewType"))
	if !validMode {
		logPreviewRejection(r, "upload", http.StatusBadRequest, "invalid_preview_mode", scope, "", "", "", 0, start)
		writeError(w, http.StatusBadRequest, "invalid_preview_mode")
		return
	}
	select {
	case s.uploads <- struct{}{}:
		defer func() { <-s.uploads }()
	default:
		logPreviewRejection(r, "upload", http.StatusServiceUnavailable, "uploads_busy", scope, "", "", "", 0, start)
		w.Header().Set("Retry-After", "2")
		writeError(w, http.StatusServiceUnavailable, "uploads_busy")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, s.bodyLimit)
	reader, err := r.MultipartReader()
	if err != nil {
		logPreviewRejection(r, "upload", http.StatusBadRequest, "multipart_required", scope, "", "", "", 0, start)
		writeError(w, http.StatusBadRequest, "multipart_required")
		return
	}
	var (
		name         string
		format       string
		upload       *preview.Upload
		filePassword string
		hasPassword  bool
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
			logPreviewRejection(r, "upload", status, code, scope, name, format, "", 0, start)
			writeError(w, status, code)
			return
		}
		switch part.FormName() {
		case "filePassword":
			if hasPassword {
				logPreviewRejection(r, "upload", http.StatusBadRequest, "expected_one_file", scope, name, format, "", 0, start)
				writeError(w, http.StatusBadRequest, "expected_one_file")
				return
			}
			hasPassword = true
			rawPw, readErr := io.ReadAll(io.LimitReader(part, 1025))
			if readErr != nil || len(rawPw) > 1024 || !utf8.Valid(rawPw) || strings.IndexFunc(string(rawPw), unicode.IsControl) >= 0 {
				logPreviewRejection(r, "upload", http.StatusBadRequest, "file_password_invalid", scope, name, format, "", 0, start)
				writeError(w, http.StatusBadRequest, "file_password_invalid")
				return
			}
			filePassword = string(rawPw)
		case "file":
			if upload != nil {
				logPreviewRejection(r, "upload", http.StatusBadRequest, "expected_one_file", scope, name, format, "", 0, start)
				writeError(w, http.StatusBadRequest, "expected_one_file")
				return
			}
			name = path.Base(strings.ReplaceAll(part.FileName(), "\\", "/"))
			if name == "." || name == "/" || len(name) > 255 ||
				!utf8.ValidString(name) || strings.IndexFunc(name, unicode.IsControl) >= 0 {
				logPreviewRejection(r, "upload", http.StatusBadRequest, "invalid_file_field", scope, "", "", "", 0, start)
				writeError(w, http.StatusBadRequest, "invalid_file_field")
				return
			}
			var supported bool
			format, supported = preview.FormatOf(name)
			if !supported {
				logPreviewRejection(r, "upload", http.StatusUnsupportedMediaType, "unsupported_format", scope, name, format, "", 0, start)
				writeError(w, http.StatusUnsupportedMediaType, "unsupported_format")
				return
			}
			var stageErr error
			upload, stageErr = s.previews.StageUpload(part)
			if stageErr != nil {
				var pathErr *os.PathError
				switch {
				case errors.Is(stageErr, preview.ErrUploadTooLarge):
					logPreviewRejection(r, "upload", http.StatusRequestEntityTooLarge, "upload_too_large", scope, name, format, "", 0, start)
					writeError(w, http.StatusRequestEntityTooLarge, "upload_too_large")
				case errors.Is(stageErr, preview.ErrEmptyUpload):
					logPreviewRejection(r, "upload", http.StatusBadRequest, "empty_file", scope, name, format, "", 0, start)
					writeError(w, http.StatusBadRequest, "empty_file")
				case errors.As(stageErr, &pathErr):
					s.internalError(w, stageErr)
				default:
					status, code := multipartErrorStatus(stageErr)
					logPreviewRejection(r, "upload", status, code, scope, name, format, "", 0, start)
					writeError(w, status, code)
				}
				return
			}
		default:
			if upload != nil {
				logPreviewRejection(r, "upload", http.StatusBadRequest, "expected_one_file", scope, name, format, "", 0, start)
				writeError(w, http.StatusBadRequest, "expected_one_file")
				return
			}
			logPreviewRejection(r, "upload", http.StatusBadRequest, "invalid_file_field", scope, "", "", "", 0, start)
			writeError(w, http.StatusBadRequest, "invalid_file_field")
			return
		}
	}
	if upload == nil {
		logPreviewRejection(r, "upload", http.StatusBadRequest, "expected_one_file", scope, "", "", "", 0, start)
		writeError(w, http.StatusBadRequest, "expected_one_file")
		return
	}

	plain, err := s.previews.UnlockUpload(r.Context(), upload, format, filePassword)
	if err != nil {
		switch {
		case errors.Is(err, preview.ErrFilePassword):
			logPreviewRejection(r, "upload", http.StatusBadRequest, "file_password_invalid", scope, name, format, "", 0, start)
			writeError(w, http.StatusBadRequest, "file_password_invalid")
		case errors.Is(err, preview.ErrArchiveEncrypted):
			logPreviewRejection(r, "upload", http.StatusBadRequest, "archive_encrypted", scope, name, format, "", 0, start)
			writeError(w, http.StatusBadRequest, "archive_encrypted")
		case errors.Is(err, preview.ErrArchiveUnsafePath):
			logPreviewRejection(r, "upload", http.StatusBadRequest, "archive_unsafe_path", scope, name, format, "", 0, start)
			writeError(w, http.StatusBadRequest, "archive_unsafe_path")
		case errors.Is(err, preview.ErrArchiveTooLarge):
			logPreviewRejection(r, "upload", http.StatusRequestEntityTooLarge, "archive_too_large", scope, name, format, "", 0, start)
			writeError(w, http.StatusRequestEntityTooLarge, "archive_too_large")
		case errors.Is(err, preview.ErrUploadTooLarge):
			logPreviewRejection(r, "upload", http.StatusRequestEntityTooLarge, "upload_too_large", scope, name, format, "", 0, start)
			writeError(w, http.StatusRequestEntityTooLarge, "upload_too_large")
		default:
			s.internalError(w, err)
		}
		return
	}
	if plain != upload {
		defer plain.Close()
	}

	j, reused, err := s.previews.SubmitWithOptions(r.Context(), scope, name, format, plain, preview.SubmitOptions{Mode: requestedMode})
	if errors.Is(err, preview.ErrQueueFull) {
		logPreviewRejection(r, "upload", http.StatusServiceUnavailable, "queue_full", scope, name, format, "", 0, start)
		w.Header().Set("Retry-After", "2")
		writeError(w, http.StatusServiceUnavailable, "queue_full")
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	slog.Info("预览已提交",
		"source", "upload", "id", j.ID, "scope", scope, "name", name, "format", format,
		"reused", reused, "status", j.Status, "remote_ip", clientIP(r),
		"elapsed_ms", time.Since(start).Milliseconds())
	view := s.jobView(j)
	w.Header().Set("Location", view.StatusURL)
	if reused {
		writeJSON(w, http.StatusOK, view)
		return
	}
	writeJSON(w, http.StatusAccepted, view)
}

func (s *handler) status(w http.ResponseWriter, r *http.Request) {
	if j, ok := s.authorized(w, r, bearer(r), false); ok {
		slog.Debug("查询预览状态", "id", j.ID, "status", j.Status, "remote_ip", clientIP(r))
		writeJSON(w, http.StatusOK, s.jobView(j))
	}
}

func (s *handler) embed(w http.ResponseWriter, r *http.Request) {
	j, ok := s.authorized(w, r, "", true)
	if !ok {
		return
	}
	var policy grantPolicy
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
		var req struct {
			Watermark      string          `json:"watermark"`
			WatermarkStyle *WatermarkStyle `json:"watermarkStyle,omitempty"`
			AllowDownload  bool            `json:"allowDownload"`
			AllowPrint     bool            `json:"allowPrint"`
			AllowCopy      *bool           `json:"allowCopy,omitempty"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			if !errors.Is(err, io.EOF) {
				writeError(w, http.StatusBadRequest, "invalid_embed_request")
				return
			}
		} else {
			norm, valid := grantPolicy{
				Watermark:      req.Watermark,
				WatermarkStyle: req.WatermarkStyle,
				AllowDownload:  req.AllowDownload,
				AllowPrint:     req.AllowPrint,
				DisallowCopy:   req.AllowCopy != nil && !*req.AllowCopy,
			}.normalized()
			if dec.Decode(new(any)) != io.EOF || !valid {
				writeError(w, http.StatusBadRequest, "invalid_embed_request")
				return
			}
			policy = norm
		}
	}
	grant, expires := s.newGrantWithPolicy(j, time.Time{}, policy)
	effective := policy.forJob(j)
	slog.Debug("签发嵌入链接", "id", j.ID, "scope", j.Scope,
		"watermarked", effective.Watermark != "",
		"allow_download", effective.AllowDownload,
		"allow_print", effective.AllowPrint,
		"allow_copy", !effective.DisallowCopy,
		"remote_ip", clientIP(r))
	writeJSON(w, http.StatusOK, struct {
		URL       string    `json:"url"`
		ExpiresAt time.Time `json:"expires_at"`
	}{"/preview/" + j.ID + "?grant=" + grant, expires})
}

func (s *handler) artifact(w http.ResponseWriter, r *http.Request) {
	token := bearer(r)
	queryGrant := false
	if token == "" {
		if q := r.URL.Query().Get("grant"); isGrantToken(q) {
			token = q
			queryGrant = true
		}
	}
	j, ok := s.authorized(w, r, token, false)
	if !ok {
		return
	}
	isScopeCaller := s.requestScope(r) == j.Scope
	if queryGrant && !j.IsMedia() && !isScopeCaller {
		w.Header().Set("WWW-Authenticate", "Bearer")
		s.writePreviewFailure(w, r, http.StatusUnauthorized, "authorization_required")
		return
	}
	dlParam := strings.TrimSpace(r.URL.Query().Get("download"))
	wantDownload := dlParam == "1" || strings.EqualFold(dlParam, "true")
	if wantDownload {
		if j.IsImageStream() {
			writeError(w, http.StatusForbidden, "download_not_allowed")
			return
		}
		if !isScopeCaller {
			claims, valid := s.parseGrant(token, j)
			if !valid || !claims.Policy.AllowDownload {
				writeError(w, http.StatusForbidden, "download_not_allowed")
				return
			}
		}
	}
	if j.IsImageStream() {
		manifest, err := s.previews.ReadImageStreamManifest(j)
		if err != nil {
			switch {
			case errors.Is(err, preview.ErrArtifactNotReady):
				writeError(w, http.StatusConflict, "artifact_not_ready")
			case errors.Is(err, preview.ErrArtifactUnavailable):
				writeError(w, http.StatusConflict, "artifact_unavailable")
			default:
				s.internalError(w, err)
			}
			return
		}
		name := j.ArtifactName()
		slog.Debug("读取图片流清单", "id", j.ID, "format", j.Format, "name", name, "remote_ip", clientIP(r))
		w.Header().Set("Content-Type", j.ContentType())
		w.Header().Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": name}))
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		w.Header().Set("Cache-Control", "private, no-cache")
		w.Header().Set("Vary", "Authorization")
		w.Header().Set("ETag", `"`+j.ID+"-"+strconv.FormatInt(j.Updated, 10)+"-"+strconv.Itoa(len(manifest))+`-manifest"`)
		var modTime time.Time
		if j.Updated > 0 {
			modTime = time.UnixMilli(j.Updated).UTC()
		}
		http.ServeContent(w, r, name, modTime, bytes.NewReader(manifest))
		return
	}
	file, err := s.previews.OpenArtifact(j)
	if err != nil {
		switch {
		case errors.Is(err, preview.ErrArtifactNotReady):
			writeError(w, http.StatusConflict, "artifact_not_ready")
		case errors.Is(err, preview.ErrArtifactUnavailable):
			writeError(w, http.StatusConflict, "artifact_unavailable")
		default:
			s.internalError(w, err)
		}
		return
	}
	defer file.Close()

	name := j.ArtifactName()
	disposition := "inline"
	var modTime time.Time
	if wantDownload {
		disposition = "attachment"
	} else {
		// Include job Updated timestamp and Size in ETag so regenerated artifacts
		// (e.g. force=true or recovery) never match stale 304 responses.
		w.Header().Set("Cache-Control", "private, no-cache")
		w.Header().Set("Vary", "Authorization")
		w.Header().Set("ETag", `"`+j.ID+"-"+strconv.FormatInt(j.Updated, 10)+"-"+strconv.FormatInt(j.Size, 10)+`"`)
		if j.Updated > 0 {
			modTime = time.UnixMilli(j.Updated).UTC()
		}
	}
	slog.Debug("读取预览产物", "id", j.ID, "format", j.Format, "name", name, "download", wantDownload, "remote_ip", clientIP(r))
	w.Header().Set("Content-Type", j.ContentType())
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": name}))
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	http.ServeContent(w, r, name, modTime, file)
}

func (s *handler) imagePage(w http.ResponseWriter, r *http.Request) {
	j, ok := s.authorized(w, r, bearer(r), false)
	if !ok {
		return
	}
	if !j.IsImageStream() {
		writeError(w, http.StatusNotFound, "page_not_found")
		return
	}
	pageNum, err := strconv.Atoi(r.PathValue("page"))
	if err != nil || pageNum < 1 {
		writeError(w, http.StatusBadRequest, "invalid_page")
		return
	}
	rc, contentType, size, err := s.previews.OpenImageStreamPage(j, pageNum)
	if err != nil {
		switch {
		case errors.Is(err, preview.ErrArtifactNotReady):
			writeError(w, http.StatusConflict, "artifact_not_ready")
		case errors.Is(err, preview.ErrArtifactUnavailable):
			writeError(w, http.StatusConflict, "artifact_unavailable")
		case errors.Is(err, preview.ErrPageNotFound), errors.Is(err, preview.ErrNotFound):
			writeError(w, http.StatusNotFound, "page_not_found")
		default:
			s.internalError(w, err)
		}
		return
	}
	defer rc.Close()

	w.Header().Set("Content-Type", contentType)
	if size > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "private, max-age=60")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = io.Copy(w, rc)
}

func (s *handler) switchMode(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	token := bearer(r)
	j, ok := s.authorized(w, r, token, false)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var req struct {
		Mode           string          `json:"mode"`
		Watermark      string          `json:"watermark"`
		WatermarkStyle *WatermarkStyle `json:"watermarkStyle,omitempty"`
		AllowDownload  bool            `json:"allowDownload"`
		AllowPrint     bool            `json:"allowPrint"`
		AllowCopy      *bool           `json:"allowCopy,omitempty"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.Decode(new(any)) != io.EOF || req.Mode == "" {
		logPreviewRejection(r, "mode_switch", http.StatusBadRequest, "invalid_preview_mode", j.Scope, j.Name, j.Format, "", 0, start)
		writeError(w, http.StatusBadRequest, "invalid_preview_mode")
		return
	}
	reqPolicy, validPolicy := grantPolicy{
		Watermark:      req.Watermark,
		WatermarkStyle: req.WatermarkStyle,
		AllowDownload:  req.AllowDownload,
		AllowPrint:     req.AllowPrint,
		DisallowCopy:   req.AllowCopy != nil && !*req.AllowCopy,
	}.normalized()
	if !validPolicy {
		logPreviewRejection(r, "mode_switch", http.StatusBadRequest, "invalid_preview_mode", j.Scope, j.Name, j.Format, "", 0, start)
		writeError(w, http.StatusBadRequest, "invalid_preview_mode")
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

	target, reused, err := s.previews.SwitchMode(r.Context(), j, req.Mode)
	if err != nil {
		switch {
		case errors.Is(err, preview.ErrInvalidMode):
			writeError(w, http.StatusBadRequest, "invalid_preview_mode")
		case errors.Is(err, preview.ErrModeSwitchNotAllowed):
			writeError(w, http.StatusForbidden, "mode_switch_not_allowed")
		case errors.Is(err, preview.ErrArtifactNotReady):
			writeError(w, http.StatusConflict, "artifact_not_ready")
		case errors.Is(err, preview.ErrArtifactUnavailable):
			writeError(w, http.StatusConflict, "artifact_unavailable")
		case errors.Is(err, preview.ErrQueueFull):
			w.Header().Set("Retry-After", "2")
			writeError(w, http.StatusServiceUnavailable, "queue_full")
		default:
			s.internalError(w, err)
		}
		return
	}

	var (
		grant   string
		expires time.Time
	)
	if s.requestScope(r) == j.Scope {
		grant, expires = s.newGrantWithPolicy(target, time.Time{}, reqPolicy)
	} else if parentClaims, ok := s.parseGrant(token, j); ok {
		grant, expires = s.newGrantWithPolicy(target, parentClaims.Expires, parentClaims.Policy)
	} else {
		grant, expires = s.newGrant(target)
	}

	slog.Info("预览视图切换已提交",
		"parent_id", j.ID, "target_id", target.ID, "scope", j.Scope,
		"from_mode", j.Mode(), "to_mode", target.Mode(),
		"reused", reused, "status", target.Status,
		"remote_ip", clientIP(r), "elapsed_ms", time.Since(start).Milliseconds())

	view := s.jobView(target)
	view.PreviewURL += "?grant=" + grant
	view.ExpiresAt = &expires
	w.Header().Set("Location", view.StatusURL)
	if reused {
		writeJSON(w, http.StatusOK, view)
		return
	}
	writeJSON(w, http.StatusAccepted, view)
}

func (s *handler) viewer(w http.ResponseWriter, r *http.Request) {
	grant := r.URL.Query().Get("grant")
	j, ok := s.authorized(w, r, grant, false)
	if !ok {
		return
	}
	var policy grantPolicy
	if claims, valid := s.parseGrant(grant, j); valid {
		policy = claims.Policy
	} else {
		grant, _ = s.newGrant(j)
		policy = grantPolicy{}.forJob(j)
	}
	slog.Debug("打开预览页", "id", j.ID, "name", j.Name, "format", j.Format, "remote_ip", clientIP(r))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; form-action 'none'; "+
		"script-src 'self' 'wasm-unsafe-eval'; style-src 'self'; connect-src 'self'; "+
		"img-src 'self' blob:; media-src 'self' blob:; font-src 'self' blob: data:; worker-src 'self'; frame-src 'self'; frame-ancestors "+s.frameAncestors)
	err := s.page.Execute(w, previewPage{
		ID:         j.ID,
		Grant:      grant,
		Watermark:  policy.Watermark,
		PolicyJSON: policy.clientPolicyJSON(),
	})
	if err != nil {
		slog.Error("渲染预览页失败", "id", j.ID, "error", err)
	}
}

func (s *handler) archiveEntryPreview(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	token := bearer(r)
	j, ok := s.authorized(w, r, token, false)
	if !ok {
		return
	}
	if !j.IsArchive() && !j.IsEmail() {
		logPreviewRejection(r, "archive_entry", http.StatusBadRequest, "invalid_archive_request", j.Scope, j.Name, j.Format, "", 0, start)
		writeError(w, http.StatusBadRequest, "invalid_archive_request")
		return
	}
	select {
	case s.uploads <- struct{}{}:
		defer func() { <-s.uploads }()
	default:
		logPreviewRejection(r, "archive_entry", http.StatusServiceUnavailable, "uploads_busy", j.Scope, j.Name, j.Format, "", 0, start)
		w.Header().Set("Retry-After", "2")
		writeError(w, http.StatusServiceUnavailable, "uploads_busy")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var req struct {
		Path           string          `json:"path"`
		Watermark      string          `json:"watermark"`
		WatermarkStyle *WatermarkStyle `json:"watermarkStyle,omitempty"`
		AllowDownload  bool            `json:"allowDownload"`
		AllowPrint     bool            `json:"allowPrint"`
		AllowCopy      *bool           `json:"allowCopy,omitempty"`
		FilePassword   string          `json:"filePassword"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.Decode(new(any)) != io.EOF || req.Path == "" ||
		len(req.FilePassword) > 1024 || !utf8.ValidString(req.FilePassword) || strings.IndexFunc(req.FilePassword, unicode.IsControl) >= 0 {
		logPreviewRejection(r, "archive_entry", http.StatusBadRequest, "invalid_archive_request", j.Scope, j.Name, j.Format, "", 0, start)
		writeError(w, http.StatusBadRequest, "invalid_archive_request")
		return
	}
	reqPolicy, validPolicy := grantPolicy{
		Watermark:      req.Watermark,
		WatermarkStyle: req.WatermarkStyle,
		AllowDownload:  req.AllowDownload,
		AllowPrint:     req.AllowPrint,
		DisallowCopy:   req.AllowCopy != nil && !*req.AllowCopy,
	}.normalized()
	if !validPolicy {
		logPreviewRejection(r, "archive_entry", http.StatusBadRequest, "invalid_archive_request", j.Scope, j.Name, j.Format, "", 0, start)
		writeError(w, http.StatusBadRequest, "invalid_archive_request")
		return
	}

	child, reused, err := s.previews.SubmitArchiveEntryWithPassword(r.Context(), j, req.Path, req.FilePassword)
	if err != nil {
		var pathErr *os.PathError
		switch {
		case errors.Is(err, preview.ErrNotArchive):
			writeError(w, http.StatusBadRequest, "invalid_archive_request")
		case errors.Is(err, preview.ErrArtifactNotReady):
			writeError(w, http.StatusConflict, "artifact_not_ready")
		case errors.Is(err, preview.ErrArtifactUnavailable):
			writeError(w, http.StatusConflict, "artifact_unavailable")
		case errors.Is(err, preview.ErrFilePassword):
			writeError(w, http.StatusBadRequest, "file_password_invalid")
		case errors.Is(err, preview.ErrArchiveUnsafePath):
			logPreviewRejection(r, "archive_entry", http.StatusBadRequest, "archive_unsafe_path", j.Scope, req.Path, j.Format, "", 0, start)
			writeError(w, http.StatusBadRequest, "archive_unsafe_path")
		case errors.Is(err, preview.ErrArchiveEntryNotFound):
			writeError(w, http.StatusNotFound, "archive_entry_not_found")
		case errors.Is(err, preview.ErrArchiveEntryUnsupported):
			writeError(w, http.StatusUnsupportedMediaType, "archive_entry_unsupported")
		case errors.Is(err, preview.ErrArchiveEncrypted):
			writeError(w, http.StatusBadRequest, "archive_encrypted")
		case errors.Is(err, preview.ErrArchiveTooDeep):
			writeError(w, http.StatusBadRequest, "archive_too_deep")
		case errors.Is(err, preview.ErrArchiveTooLarge):
			writeError(w, http.StatusRequestEntityTooLarge, "archive_too_large")
		case errors.Is(err, preview.ErrUploadTooLarge):
			writeError(w, http.StatusRequestEntityTooLarge, "upload_too_large")
		case errors.Is(err, preview.ErrEmptyUpload):
			writeError(w, http.StatusBadRequest, "empty_file")
		case errors.Is(err, preview.ErrQueueFull):
			w.Header().Set("Retry-After", "2")
			writeError(w, http.StatusServiceUnavailable, "queue_full")
		case errors.Is(err, context.DeadlineExceeded):
			writeError(w, http.StatusGatewayTimeout, "conversion_timeout")
		case errors.As(err, &pathErr):
			s.internalError(w, err)
		default:
			logPreviewRejection(r, "archive_entry", http.StatusBadRequest, "invalid_input", j.Scope, req.Path, j.Format, "", 0, start)
			writeError(w, http.StatusBadRequest, "invalid_input")
		}
		return
	}

	var (
		grant   string
		expires time.Time
	)
	if s.requestScope(r) == j.Scope {
		grant, expires = s.newGrantWithPolicy(child, time.Time{}, reqPolicy)
	} else if parentClaims, ok := s.parseGrant(token, j); ok {
		grant, expires = s.newGrantWithPolicy(child, parentClaims.Expires, parentClaims.Policy)
	} else {
		grant, expires = s.newGrant(child)
	}

	slog.Info("压缩包子文件预览已提交",
		"parent_id", j.ID, "child_id", child.ID, "scope", j.Scope,
		"entry_path", req.Path, "name", child.Name, "format", child.Format,
		"reused", reused, "status", child.Status,
		"remote_ip", clientIP(r), "elapsed_ms", time.Since(start).Milliseconds())

	view := s.jobView(child)
	view.PreviewURL += "?grant=" + grant
	view.ExpiresAt = &expires
	w.Header().Set("Location", view.StatusURL)
	if reused {
		writeJSON(w, http.StatusOK, view)
		return
	}
	writeJSON(w, http.StatusAccepted, view)
}

func multipartErrorStatus(err error) (int, string) {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) || errors.Is(err, multipart.ErrMessageTooLarge) {
		return http.StatusRequestEntityTooLarge, "upload_too_large"
	}
	return http.StatusBadRequest, "expected_one_file"
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}

func redactedSourceHost(u *url.URL) string {
	if u == nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func logPreviewRejection(r *http.Request, source string, status int, code, scope, name, format, sourceHost string, sourceStatus int, start time.Time) {
	attrs := []any{
		"source", source,
		"http_status", status,
		"code", code,
	}
	if scope != "" {
		attrs = append(attrs, "scope", scope)
	}
	if name != "" {
		attrs = append(attrs, "name", name)
	}
	if format != "" {
		attrs = append(attrs, "format", format)
	}
	if sourceHost != "" {
		attrs = append(attrs, "source_host", sourceHost)
	}
	if sourceStatus != 0 {
		attrs = append(attrs, "source_status", sourceStatus)
	}
	attrs = append(attrs, "remote_ip", clientIP(r), "elapsed_ms", time.Since(start).Milliseconds())
	slog.Warn("预览请求被拒绝", attrs...)
}

func (s *handler) internalError(w http.ResponseWriter, err error) {
	slog.Error("preview request failed", "error", err)
	writeError(w, http.StatusInternalServerError, "internal_error")
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Debug("write HTTP response", "status", status, "error", err)
	}
}
