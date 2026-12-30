package preview

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"path"
	"strings"
	"sync/atomic"
	"time"

	"file-preview/backend/internal/preview/archive"
	"file-preview/backend/internal/preview/cad"
	"file-preview/backend/internal/preview/diagram"
	"file-preview/backend/internal/preview/email"
	"file-preview/backend/internal/preview/epub"
	"file-preview/backend/internal/preview/imaging"
	"file-preview/backend/internal/preview/ofd"
	"file-preview/backend/internal/preview/office"
	"file-preview/backend/internal/preview/pdfimage"
	"file-preview/backend/internal/preview/text"
)

type Repository interface {
	Ping(context.Context) error
	Stage() (*os.File, error)
	Create(context.Context, CreateParams, string, int) (Job, bool, error)
	Get(context.Context, string) (Job, error)
	Claim(context.Context) (Job, error)
	Finish(context.Context, Job, string, int64, string) error
	OpenInput(string) (*os.File, error)
	OpenArtifact(Job) (*os.File, error)
	OpenArchive(Job) (*os.File, error)
}

type Converter interface {
	Convert(context.Context, *os.File, string, io.Writer, int64) (int64, error)
}

type SpreadsheetConverter interface {
	ConvertToXLSX(context.Context, *os.File, string, io.Writer, int64) (int64, error)
}

type PDFImageRenderer interface {
	RenderPDFToImages(ctx context.Context, pdfFile *os.File, output io.Writer, maxBytes int64) (int64, error)
}

type CADConverter interface {
	ConvertDWGToDXF(ctx context.Context, dwgFile *os.File, output io.Writer, maxBytes int64) (int64, error)
}

type retainedSourceChecker interface {
	HasRetainedSource(Job) bool
}

type lockedSourceStore interface {
	HasLockedSource(Job, time.Duration) bool
	OpenLockedSource(Job, time.Duration) (*os.File, error)
	DiscardLockedSource(context.Context, string) error
}

type nonOfficeClaimer interface {
	ClaimNonOffice(context.Context) (Job, error)
}

type officeConcurrencyReporter interface {
	Concurrency() int
}

var ErrConverterUnavailable = errors.New("Office converter unavailable")

type Options struct {
	QueueSize            int
	MaxUpload            int64
	MaxArtifact          int64
	Timeout              time.Duration
	OfficeRevision       string
	ImageRenderer        PDFImageRenderer
	CADConverter         CADConverter
	CacheTTL             time.Duration
	CacheMaxBytes        int64
	CacheCleanupInterval time.Duration
	LockedSourceTTL      time.Duration
}

type SubmitOptions struct {
	Force bool
	Mode  string
}

type Service struct {
	store                 Repository
	converter             Converter
	imageRenderer         PDFImageRenderer
	cadConverter          CADConverter
	queueSize             int
	maxUpload             int64
	maxArtifact           int64
	timeout               time.Duration
	officeProfile         string
	workbookOfficeProfile string
	imageStreamProfile    string
	cachePolicy           CachePolicy
	cacheCleanupInterval  time.Duration
	metrics               *metricsTracker
	wake                  chan struct{}
	officeConcurrency     int
	officeInFlight        atomic.Int64
}

func NewService(store Repository, converter Converter, options Options) *Service {
	cleanupInterval := options.CacheCleanupInterval
	if cleanupInterval <= 0 {
		cleanupInterval = 30 * time.Minute
	}
	officeConcurrency := 0
	if reporter, ok := converter.(officeConcurrencyReporter); ok {
		officeConcurrency = reporter.Concurrency()
	}
	lockedTTL := options.LockedSourceTTL
	if lockedTTL <= 0 {
		lockedTTL = DefaultLockedSourceTTL
	}
	return &Service{
		store: store, converter: converter, imageRenderer: options.ImageRenderer, cadConverter: options.CADConverter,
		queueSize: options.QueueSize, maxUpload: options.MaxUpload, maxArtifact: options.MaxArtifact,
		timeout:               options.Timeout,
		officeProfile:         "office-print-v1:" + options.OfficeRevision,
		workbookOfficeProfile: office.WorkbookProfile + ":" + options.OfficeRevision,
		imageStreamProfile:    pdfimage.ProfileForRevision(options.OfficeRevision),
		cachePolicy:           CachePolicy{TTL: options.CacheTTL, MaxBytes: options.CacheMaxBytes, LockedSourceTTL: lockedTTL},
		cacheCleanupInterval:  cleanupInterval,
		metrics:               newMetricsTracker(),
		wake:                  make(chan struct{}, 16),
		officeConcurrency:     officeConcurrency,
	}
}

func isOfficeConverterJob(j Job) bool {
	return strings.HasPrefix(j.Profile, "office-print-v1:") ||
		strings.HasPrefix(j.Profile, office.WorkbookProfile+":") ||
		strings.HasPrefix(j.Profile, pdfimage.ProfilePrefix+":")
}

type Upload struct {
	file            *os.File
	digest          string
	unlockedArchive bool
}

// StageUpload writes a bounded source to disk and computes its content identity.
// The caller closes the upload even if the request is rejected before submission.
func (s *Service) StageUpload(source io.Reader) (*Upload, error) {
	file, err := s.store.Stage()
	if err != nil {
		return nil, err
	}
	upload := &Upload{file: file}
	digest := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, digest), io.LimitReader(source, s.maxUpload+1))
	switch {
	case n > s.maxUpload:
		err = ErrUploadTooLarge
	case n == 0 && err == nil:
		err = ErrEmptyUpload
	}
	if err != nil {
		upload.Close()
		return nil, err
	}
	upload.digest = hex.EncodeToString(digest.Sum(nil))
	return upload, nil
}

func (u *Upload) Close() {
	u.file.Close()
	discardStaging(u.file.Name())
}

func discardStaging(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("remove staged preview file", "path", path, "error", err)
	}
}

func (s *Service) Submit(ctx context.Context, scope, name, format string, upload *Upload) (Job, bool, error) {
	return s.SubmitWithOptions(ctx, scope, name, format, upload, SubmitOptions{})
}

func (s *Service) SubmitWithRefresh(ctx context.Context, scope, name, format string, upload *Upload, force bool) (Job, bool, error) {
	return s.SubmitWithOptions(ctx, scope, name, format, upload, SubmitOptions{Force: force})
}

func (s *Service) SubmitWithOptions(ctx context.Context, scope, name, format string, upload *Upload, opts SubmitOptions) (Job, bool, error) {
	mode, ok := NormalizeMode(opts.Mode)
	if !ok {
		return Job{}, false, ErrInvalidMode
	}
	opts.Mode = mode
	return s.submit(ctx, scope, name, format, upload, opts, 0)
}

func (s *Service) submit(ctx context.Context, scope, name, format string, upload *Upload, opts SubmitOptions, archiveDepth int) (Job, bool, error) {
	multiPageTIFF := format == "tif" && imaging.CountTIFFPages(upload.file) > 1
	wantImageStream := opts.Mode == ModeImage && SupportsImageStream(format)
	wantSpreadsheetPDF := opts.Mode == ModePDF && office.IsOfficeSpreadsheetFormat(format)
	directWorkbook := !wantImageStream && !wantSpreadsheetPDF && (format == "xlsx" || format == "xlsm" || format == "xltx" ||
		format == "csv" || format == "tsv" ||
		((format == "et" || format == "ett") && !office.HasOLEHeader(upload.file)))
	officeWorkbook := !wantImageStream && !wantSpreadsheetPDF && !directWorkbook && office.IsSpreadsheetFormat(format)
	if err := upload.file.Sync(); err != nil {
		return Job{}, false, err
	}
	if err := upload.file.Close(); err != nil {
		return Job{}, false, err
	}

	profile := "native-v1"
	switch {
	case wantImageStream && format == "pdf":
		profile = pdfimage.ProfilePrefix
	case wantImageStream:
		profile = s.imageStreamProfile
	case wantSpreadsheetPDF:
		profile = s.officeProfile
	case IsArchiveFormat(format):
		if upload.unlockedArchive {
			profile = archive.UnlockedProfileForDepth(archiveDepth)
		} else {
			profile = archive.ProfileForDepth(archiveDepth)
		}
	case format == "ofd":
		profile = ofd.Profile
	case IsEmailFormat(format):
		profile = email.Profile
	case format == "xmind":
		profile = diagram.MindmapProfile
	case format == "drawio" || format == "bpmn":
		profile = diagram.DiagramProfile
	case format == "dxf":
		profile = cad.Profile
	case format == "dwg":
		profile = cad.DWGProfile
	case format == "epub":
		profile = epub.Profile
	case directWorkbook:
		profile = office.WorkbookProfile
	case officeWorkbook:
		profile = s.workbookOfficeProfile
	case multiPageTIFF:
		profile = imaging.PagesProfile
	case format == "tif" || format == "ico" || format == "tga":
		profile = imaging.PNGProfile
	case format == "svg":
		profile = imaging.SVGProfile
	case formats[format].kind == "office":
		profile = s.officeProfile
	case formats[format].kind == "text":
		profile = text.Profile
	}
	params := CreateParams{Scope: scope, Digest: upload.digest, Format: format, Profile: profile, Name: name, Force: opts.Force}
	job, reused, err := s.store.Create(ctx, params, upload.file.Name(), s.queueSize)
	if err == nil {
		s.metrics.recordSubmit(format, reused)
		if !reused {
			s.notify()
		}
	}
	return job, reused, err
}

// SubmitArchiveEntry extracts a validated regular file from a ready archive job
// or an attachment from a ready email job and submits it as a preview job in the
// same scope, enforcing nesting depth and size limits.
func (s *Service) SubmitArchiveEntry(ctx context.Context, parent Job, entryPath string) (Job, bool, error) {
	return s.SubmitArchiveEntryWithPassword(ctx, parent, entryPath, "")
}

func (s *Service) SubmitArchiveEntryWithPassword(ctx context.Context, parent Job, entryPath, filePassword string) (Job, bool, error) {
	if !parent.IsArchive() && !parent.IsEmail() {
		return Job{}, false, ErrNotArchive
	}
	if parent.Status != Ready {
		return Job{}, false, ErrArtifactNotReady
	}
	if parent.IsEmail() {
		return s.submitEmailAttachment(ctx, parent, entryPath, filePassword)
	}
	normalized, isDirHint, err := archive.ValidatePath(entryPath)
	if err != nil {
		return Job{}, false, err
	}
	if normalized == "" || isDirHint {
		return Job{}, false, ErrArchiveUnsafePath
	}
	entryName := path.Base(normalized)
	format, supported := FormatOf(entryName)
	if !supported {
		return Job{}, false, ErrArchiveEntryUnsupported
	}
	parentDepth := archive.DepthOf(parent.Profile)
	childDepth := 0
	if IsArchiveFormat(format) {
		if parentDepth >= archive.MaxNestingDepth {
			return Job{}, false, ErrArchiveTooDeep
		}
		childDepth = parentDepth + 1
	}

	archiveFile, err := s.store.OpenArchive(parent)
	if err != nil {
		return Job{}, false, err
	}
	defer archiveFile.Close()

	staged, err := s.store.Stage()
	if err != nil {
		return Job{}, false, err
	}
	upload := &Upload{file: staged}
	defer upload.Close()

	extractCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	digest := sha256.New()
	containerFormat := parent.Format
	if archive.IsUnlockedProfile(parent.Profile) {
		containerFormat = "zip"
	}
	if _, err := archive.ExtractEntry(extractCtx, archiveFile, containerFormat, parent.Name, normalized, s.maxUpload, io.MultiWriter(staged, digest)); err != nil {
		return Job{}, false, err
	}
	upload.digest = hex.EncodeToString(digest.Sum(nil))
	if _, err := staged.Seek(0, io.SeekStart); err != nil {
		return Job{}, false, err
	}
	plain, err := s.UnlockUpload(extractCtx, upload, format, filePassword)
	if err != nil {
		return Job{}, false, err
	}
	if plain != upload {
		defer plain.Close()
	}
	return s.submit(ctx, parent.Scope, entryName, format, plain, SubmitOptions{}, childDepth)
}

func (s *Service) submitEmailAttachment(ctx context.Context, parent Job, attID, filePassword string) (Job, bool, error) {
	emailFile, err := s.store.OpenArchive(parent)
	if err != nil {
		return Job{}, false, err
	}
	defer emailFile.Close()

	staged, err := s.store.Stage()
	if err != nil {
		return Job{}, false, err
	}
	upload := &Upload{file: staged}
	defer upload.Close()

	extractCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	digest := sha256.New()
	entryName, _, err := email.ExtractAttachment(extractCtx, emailFile, parent.Format, attID, s.maxUpload, io.MultiWriter(staged, digest))
	if err != nil {
		return Job{}, false, err
	}
	format, supported := FormatOf(entryName)
	if !supported {
		return Job{}, false, ErrArchiveEntryUnsupported
	}
	childDepth := 0
	if IsArchiveFormat(format) {
		childDepth = 1
	}
	upload.digest = hex.EncodeToString(digest.Sum(nil))
	if _, err := staged.Seek(0, io.SeekStart); err != nil {
		return Job{}, false, err
	}
	plain, err := s.UnlockUpload(extractCtx, upload, format, filePassword)
	if err != nil {
		return Job{}, false, err
	}
	if plain != upload {
		defer plain.Close()
	}
	return s.submit(ctx, parent.Scope, entryName, format, plain, SubmitOptions{}, childDepth)
}

func (u *Upload) Digest() string { return u.digest }

func (s *Service) Get(ctx context.Context, id string) (Job, error) {
	return s.store.Get(ctx, id)
}

func (s *Service) Ping(ctx context.Context) error {
	return s.store.Ping(ctx)
}

func (s *Service) OpenArtifact(job Job) (*os.File, error) {
	if job.Status != Ready {
		return nil, ErrArtifactNotReady
	}
	return s.store.OpenArtifact(job)
}

func (s *Service) hasRetainedSource(job Job) bool {
	if !job.RetainsSource() || job.Status != Ready {
		return false
	}
	if checker, ok := s.store.(retainedSourceChecker); ok {
		return checker.HasRetainedSource(job)
	}
	f, err := s.store.OpenArchive(job)
	if err != nil {
		return false
	}
	f.Close()
	return true
}

// AvailableModes returns the view modes the user may switch to from the given job.
// Image-stream jobs are locked read-only views and never allow switching back to PDF/grid.
func (s *Service) AvailableModes(job Job) []string {
	if job.Status != Ready || job.IsImageStream() {
		return nil
	}
	if !office.IsOfficeSpreadsheetFormat(job.Format) || !s.hasRetainedSource(job) {
		return nil
	}
	if job.Mode() == ModeGrid && s.converter == nil {
		return nil
	}
	return []string{ModeGrid, ModePDF}
}

// SwitchMode creates or reuses a sibling preview job in another allowed view mode
// for a ready job that retains its source file (e.g. spreadsheet grid <-> native PDF).
func (s *Service) SwitchMode(ctx context.Context, parent Job, rawMode string) (Job, bool, error) {
	if parent.Status != Ready {
		return Job{}, false, ErrArtifactNotReady
	}
	targetMode, ok := NormalizeMode(rawMode)
	if !ok || targetMode == ModeDefault {
		return Job{}, false, ErrInvalidMode
	}
	allowed := false
	for _, m := range s.AvailableModes(parent) {
		if m == targetMode {
			allowed = true
			break
		}
	}
	if !allowed {
		return Job{}, false, ErrModeSwitchNotAllowed
	}
	if parent.Mode() == targetMode {
		return parent, true, nil
	}

	sourceFile, err := s.store.OpenArchive(parent)
	if err != nil {
		return Job{}, false, err
	}
	defer sourceFile.Close()

	staged, err := s.store.Stage()
	if err != nil {
		return Job{}, false, err
	}
	upload := &Upload{file: staged}
	defer upload.Close()

	digest := sha256.New()
	n, err := io.Copy(io.MultiWriter(staged, digest), io.LimitReader(sourceFile, s.maxUpload+1))
	switch {
	case n > s.maxUpload:
		return Job{}, false, ErrUploadTooLarge
	case n == 0 && err == nil:
		return Job{}, false, ErrEmptyUpload
	case err != nil:
		return Job{}, false, err
	}
	upload.digest = hex.EncodeToString(digest.Sum(nil))
	if _, err := staged.Seek(0, io.SeekStart); err != nil {
		return Job{}, false, err
	}
	return s.submit(ctx, parent.Scope, parent.Name, parent.Format, upload, SubmitOptions{Mode: targetMode}, 0)
}

func (s *Service) ReadImageStreamManifest(job Job) ([]byte, error) {
	if !job.IsImageStream() {
		return nil, ErrNotFound
	}
	f, err := s.OpenArtifact(job)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	_, raw, err := pdfimage.ReadManifest(f)
	if err != nil {
		return nil, ErrArtifactUnavailable
	}
	return raw, nil
}

type pageReadCloser struct {
	io.ReadCloser
	file *os.File
}

func (p *pageReadCloser) Close() error {
	err1 := p.ReadCloser.Close()
	err2 := p.file.Close()
	return errors.Join(err1, err2)
}

func (s *Service) OpenImageStreamPage(job Job, page int) (io.ReadCloser, string, int64, error) {
	if !job.IsImageStream() {
		return nil, "", 0, ErrNotFound
	}
	f, err := s.OpenArtifact(job)
	if err != nil {
		return nil, "", 0, err
	}
	rc, mime, size, err := pdfimage.OpenPage(f, page)
	if err != nil {
		f.Close()
		if errors.Is(err, pdfimage.ErrPageNotFound) {
			return nil, "", 0, ErrPageNotFound
		}
		return nil, "", 0, ErrArtifactUnavailable
	}
	return &pageReadCloser{ReadCloser: rc, file: f}, mime, size, nil
}

// Delete atomically removes a preview job and its associated disk files within scope.
func (s *Service) Delete(ctx context.Context, scope, id string) (DeleteResult, error) {
	deleter, ok := s.store.(JobDeleter)
	if !ok {
		return DeleteResult{}, ErrNotFound
	}
	return deleter.Delete(ctx, scope, id)
}

// PurgeCache removes cached preview jobs within scope according to opts.
func (s *Service) PurgeCache(ctx context.Context, scope string, opts PurgeOptions) (PurgeResult, error) {
	deleter, ok := s.store.(JobDeleter)
	if !ok {
		return PurgeResult{}, nil
	}
	return deleter.PurgeCache(ctx, scope, time.Now(), opts)
}

// HasLockedSource reports whether a failed encrypted job still has its short-lived
// encrypted source retained for interactive password unlocking.
func (s *Service) HasLockedSource(job Job) bool {
	if job.Status != Failed || !IsUnlockableErrorCode(job.ErrorCode) {
		return false
	}
	ls, ok := s.store.(lockedSourceStore)
	if !ok {
		return false
	}
	return ls.HasLockedSource(job, s.cachePolicy.LockedSourceTTL)
}

// UnlockJob decrypts a failed encrypted job's retained temporary source using the
// provided password (in-memory only, never persisted) and submits a new plaintext job.
func (s *Service) UnlockJob(ctx context.Context, job Job, password string) (Job, bool, error) {
	if job.Status != Failed || !IsUnlockableErrorCode(job.ErrorCode) {
		return Job{}, false, ErrNotLocked
	}
	if password == "" {
		return Job{}, false, ErrFilePassword
	}
	ls, ok := s.store.(lockedSourceStore)
	if !ok {
		return Job{}, false, ErrLockedSourceExpired
	}
	lockedFile, err := ls.OpenLockedSource(job, s.cachePolicy.LockedSourceTTL)
	if err != nil {
		return Job{}, false, err
	}
	defer lockedFile.Close()

	upload, err := s.StageUpload(lockedFile)
	if err != nil {
		return Job{}, false, err
	}
	defer upload.Close()

	plain, err := s.UnlockUpload(ctx, upload, job.Format, password)
	if err != nil {
		return Job{}, false, err
	}
	if plain == upload {
		// Expected decryption to produce a plaintext file; reject no-op to prevent loops.
		return Job{}, false, ErrFilePassword
	}
	defer plain.Close()

	archiveDepth := 0
	if job.IsArchive() {
		archiveDepth = archive.DepthOf(job.Profile)
	}
	target, reused, err := s.submit(ctx, job.Scope, job.Name, job.Format, plain, SubmitOptions{Mode: job.Mode()}, archiveDepth)
	if err != nil {
		return Job{}, false, err
	}
	// Immediately discard the temporary encrypted source once unlocked.
	if discardErr := ls.DiscardLockedSource(ctx, job.ID); discardErr != nil {
		slog.Warn("discard unlocked source file", "id", job.ID, "error", discardErr)
	}
	return target, reused, nil
}
