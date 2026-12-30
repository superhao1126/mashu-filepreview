package preview

import (
	"context"
	"errors"
	"strings"
	"time"

	"file-preview/backend/internal/preview/archive"
	"file-preview/backend/internal/preview/common"
)

type Status string

const (
	Waiting    Status = "waiting"
	Converting Status = "converting"
	Ready      Status = "ready"
	Failed     Status = "failed"

	ModeDefault = ""
	ModeGrid    = "grid"
	ModePDF     = "pdf"
	ModeImage   = "image"
)

// NormalizeMode maps user/API preview mode values (including kkFileView aliases)
// to canonical preview modes. Empty string selects the format default.
func NormalizeMode(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return ModeDefault, true
	case "grid", "xlsx", "html":
		return ModeGrid, true
	case "pdf":
		return ModePDF, true
	case "image", "pic", "allimages":
		return ModeImage, true
	default:
		return "", false
	}
}

// Re-export shared sentinel errors so callers can keep using errors.Is(err, preview.Err...).
var (
	ErrNotFound                 = errors.New("preview not found")
	ErrQueueFull                = errors.New("preview queue full")
	ErrEmptyUpload              = common.ErrEmptyUpload
	ErrUploadTooLarge           = common.ErrUploadTooLarge
	ErrArtifactNotReady         = errors.New("preview artifact is not ready")
	ErrArtifactUnavailable      = errors.New("preview artifact unavailable")
	ErrFilePassword             = common.ErrFilePassword
	ErrArchiveEncrypted         = common.ErrArchiveEncrypted
	ErrArchiveUnsafePath        = common.ErrArchiveUnsafePath
	ErrArchiveTooLarge          = common.ErrArchiveTooLarge
	ErrArchiveTooDeep           = common.ErrArchiveTooDeep
	ErrArchiveEntryNotFound     = common.ErrArchiveEntryNotFound
	ErrArchiveEntryUnsupported  = common.ErrArchiveEntryUnsupported
	ErrNotArchive               = common.ErrNotArchive
	ErrImageRendererUnavailable = errors.New("PDF image renderer unavailable")
	ErrCADConverterUnavailable  = errors.New("CAD DWG converter unavailable")
	ErrModeSwitchNotAllowed     = errors.New("preview mode switch not allowed")
	ErrInvalidMode              = errors.New("invalid preview mode")
	ErrPageNotFound             = errors.New("preview page not found")
	ErrPDFEncrypted             = errors.New("PDF is password protected")
	ErrLockedSourceExpired      = errors.New("encrypted source expired or unavailable")
	ErrNotLocked                = errors.New("preview is not awaiting password unlock")
)

const DefaultLockedSourceTTL = 30 * time.Minute

// IsUnlockableErrorCode reports whether a failed preview error_code supports
// interactive password submission via POST /api/v1/previews/{id}/unlock.
func IsUnlockableErrorCode(code string) bool {
	switch code {
	case "pdf_encrypted", "office_encrypted", "archive_encrypted":
		return true
	default:
		return false
	}
}

type (
	ArchiveTree = archive.Tree
	ArchiveNode = archive.Node
)

type Job struct {
	ID, Scope, Name, Format, Profile, ErrorCode string
	Status                                      Status
	Size, Updated                               int64
}

type CreateParams struct {
	Scope, Digest, Format, Profile, Name string
	Force                                bool
}

type CachePolicy struct {
	TTL             time.Duration
	MaxBytes        int64
	LockedSourceTTL time.Duration
}

type CacheCleanupStats struct {
	ExpiredJobs    int
	EvictedJobs    int
	ReclaimedBytes int64
	RemainingJobs  int
	RemainingBytes int64
}

type DeleteResult struct {
	Deleted        bool  `json:"deleted"`
	ReclaimedBytes int64 `json:"reclaimed_bytes"`
}

type PurgeOptions struct {
	OlderThan     time.Duration
	IncludeFailed bool
}

type PurgeResult struct {
	DeletedJobs    int   `json:"deleted_jobs"`
	ReclaimedBytes int64 `json:"reclaimed_bytes"`
	RemainingJobs  int   `json:"remaining_jobs"`
	RemainingBytes int64 `json:"remaining_bytes"`
}

type CacheCleaner interface {
	Cleanup(ctx context.Context, now time.Time, policy CachePolicy) (CacheCleanupStats, error)
}

type JobDeleter interface {
	Delete(ctx context.Context, scope, id string) (DeleteResult, error)
	PurgeCache(ctx context.Context, scope string, now time.Time, opts PurgeOptions) (PurgeResult, error)
}
