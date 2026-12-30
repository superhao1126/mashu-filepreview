package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"file-preview/backend/internal/preview"
)

const (
	maxUnlockFailures = 5
	unlockCooldown    = 5 * time.Minute
)

type unlockFailureState struct {
	count      int
	blockedAt  time.Time
	lastFailed time.Time
}

func (s *handler) checkUnlockAllowed(jobID string, now time.Time) (time.Duration, bool) {
	s.unlockMu.Lock()
	defer s.unlockMu.Unlock()

	if len(s.unlockFailures) > 128 {
		staleBefore := now.Add(-2 * unlockCooldown)
		for k, st := range s.unlockFailures {
			if st.lastFailed.Before(staleBefore) {
				delete(s.unlockFailures, k)
			}
		}
	}
	st, ok := s.unlockFailures[jobID]
	if !ok || st.count < maxUnlockFailures {
		return 0, true
	}
	elapsed := now.Sub(st.blockedAt)
	if elapsed < unlockCooldown {
		return unlockCooldown - elapsed, false
	}
	delete(s.unlockFailures, jobID)
	return 0, true
}

func (s *handler) recordUnlockFailure(jobID string, now time.Time) (remaining int, retryAfter time.Duration) {
	s.unlockMu.Lock()
	defer s.unlockMu.Unlock()

	st := s.unlockFailures[jobID]
	if st.count >= maxUnlockFailures && now.Sub(st.blockedAt) >= unlockCooldown {
		st = unlockFailureState{}
	}
	st.count++
	st.lastFailed = now
	if st.count >= maxUnlockFailures {
		st.blockedAt = now
		s.unlockFailures[jobID] = st
		return 0, unlockCooldown
	}
	s.unlockFailures[jobID] = st
	return maxUnlockFailures - st.count, 0
}

func (s *handler) clearUnlockFailures(jobID string) {
	s.unlockMu.Lock()
	delete(s.unlockFailures, jobID)
	s.unlockMu.Unlock()
}

func retryAfterSeconds(d time.Duration) int {
	secs := int(math.Ceil(d.Seconds()))
	if secs < 1 {
		return 1
	}
	return secs
}

// unlockPreview handles POST /api/v1/previews/{id}/unlock.
// Accepts the viewer's Bearer grant (inheriting all signed policies and remaining TTL)
// or scope-level AppKey+AppSecret credentials. Passwords are used only in memory and
// never persisted to SQLite or logged.
func (s *handler) unlockPreview(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	token := bearer(r)
	j, ok := s.authorized(w, r, token, false)
	if !ok {
		return
	}
	if j.Status != preview.Failed || !preview.IsUnlockableErrorCode(j.ErrorCode) {
		writeError(w, http.StatusConflict, "preview_not_locked")
		return
	}
	if wait, allowed := s.checkUnlockAllowed(j.ID, start); !allowed {
		secs := retryAfterSeconds(wait)
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error":       "unlock_rate_limited",
			"retry_after": secs,
		})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var req struct {
		Password string `json:"password"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.Decode(new(any)) != io.EOF {
		writeError(w, http.StatusBadRequest, "file_password_invalid")
		return
	}
	if req.Password == "" || len(req.Password) > 1024 ||
		!utf8.ValidString(req.Password) || strings.IndexFunc(req.Password, unicode.IsControl) >= 0 {
		writeError(w, http.StatusBadRequest, "file_password_invalid")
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

	target, reused, err := s.previews.UnlockJob(r.Context(), j, req.Password)
	if err != nil {
		switch {
		case errors.Is(err, preview.ErrFilePassword):
			remaining, retryAfter := s.recordUnlockFailure(j.ID, time.Now())
			logPreviewRejection(r, "unlock", http.StatusBadRequest, "file_password_invalid", j.Scope, j.Name, j.Format, "", 0, start)
			if remaining == 0 {
				secs := retryAfterSeconds(retryAfter)
				w.Header().Set("Retry-After", strconv.Itoa(secs))
				writeJSON(w, http.StatusTooManyRequests, map[string]any{
					"error":       "unlock_rate_limited",
					"retry_after": secs,
				})
				return
			}
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error":              "file_password_invalid",
				"remaining_attempts": remaining,
			})
		case errors.Is(err, preview.ErrLockedSourceExpired):
			writeError(w, http.StatusGone, "locked_source_expired")
		case errors.Is(err, preview.ErrNotLocked):
			writeError(w, http.StatusConflict, "preview_not_locked")
		case errors.Is(err, preview.ErrQueueFull):
			w.Header().Set("Retry-After", "2")
			writeError(w, http.StatusServiceUnavailable, "queue_full")
		case errors.Is(err, preview.ErrArchiveUnsafePath):
			writeError(w, http.StatusBadRequest, "archive_unsafe_path")
		case errors.Is(err, preview.ErrArchiveTooLarge):
			writeError(w, http.StatusRequestEntityTooLarge, "archive_too_large")
		case errors.Is(err, preview.ErrUploadTooLarge):
			writeError(w, http.StatusRequestEntityTooLarge, "upload_too_large")
		default:
			s.internalError(w, err)
		}
		return
	}

	s.clearUnlockFailures(j.ID)

	var (
		grant   string
		expires time.Time
	)
	if s.requestScope(r) != j.Scope {
		if parentClaims, valid := s.parseGrant(token, j); valid {
			grant, expires = s.newGrantWithPolicy(target, parentClaims.Expires, parentClaims.Policy)
		} else {
			grant, expires = s.newGrant(target)
		}
	} else {
		grant, expires = s.newGrant(target)
	}

	slog.Info("预览加密文件已解锁",
		"parent_id", j.ID, "target_id", target.ID, "scope", j.Scope,
		"name", target.Name, "format", target.Format,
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

// deletePreview handles DELETE /api/v1/previews/{id}.
// Strictly requires AppKey+AppSecret (or local console) authentication and enforces scope isolation.
func (s *handler) deletePreview(w http.ResponseWriter, r *http.Request) {
	scope := s.requestScope(r)
	if scope == "" {
		w.Header().Set("WWW-Authenticate", `Basic realm="file-preview"`)
		writeError(w, http.StatusUnauthorized, "authorization_required")
		return
	}
	id := r.PathValue("id")
	if !idPattern.MatchString(id) {
		writeError(w, http.StatusNotFound, "preview_not_found")
		return
	}
	res, err := s.previews.Delete(r.Context(), scope, id)
	if errors.Is(err, preview.ErrNotFound) {
		writeError(w, http.StatusNotFound, "preview_not_found")
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	s.clearUnlockFailures(id)
	slog.Info("预览缓存已删除",
		"id", id, "scope", scope, "reclaimed_bytes", res.ReclaimedBytes, "remote_ip", clientIP(r))
	writeJSON(w, http.StatusOK, struct {
		Deleted        bool   `json:"deleted"`
		ID             string `json:"id"`
		ReclaimedBytes int64  `json:"reclaimed_bytes"`
	}{
		Deleted:        res.Deleted,
		ID:             id,
		ReclaimedBytes: res.ReclaimedBytes,
	})
}

// purgeCache handles POST /api/v1/cache/purge.
// Strictly requires AppKey+AppSecret (or local console) authentication and only purges
// completed/failed cache records belonging to the caller's scope.
func (s *handler) purgeCache(w http.ResponseWriter, r *http.Request) {
	scope := s.requestScope(r)
	if scope == "" {
		w.Header().Set("WWW-Authenticate", `Basic realm="file-preview"`)
		writeError(w, http.StatusUnauthorized, "authorization_required")
		return
	}
	opts := preview.PurgeOptions{IncludeFailed: true}
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		var req struct {
			OlderThanSeconds *int  `json:"olderThanSeconds,omitempty"`
			IncludeFailed    *bool `json:"includeFailed,omitempty"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			if !errors.Is(err, io.EOF) {
				writeError(w, http.StatusBadRequest, "invalid_purge_request")
				return
			}
		} else {
			if dec.Decode(new(any)) != io.EOF {
				writeError(w, http.StatusBadRequest, "invalid_purge_request")
				return
			}
			if req.OlderThanSeconds != nil {
				if *req.OlderThanSeconds < 0 {
					writeError(w, http.StatusBadRequest, "invalid_purge_request")
					return
				}
				opts.OlderThan = time.Duration(*req.OlderThanSeconds) * time.Second
			}
			if req.IncludeFailed != nil {
				opts.IncludeFailed = *req.IncludeFailed
			}
		}
	}
	res, err := s.previews.PurgeCache(r.Context(), scope, opts)
	if err != nil {
		s.internalError(w, err)
		return
	}
	slog.Info("预览缓存已批量清理",
		"scope", scope, "deleted_jobs", res.DeletedJobs, "reclaimed_bytes", res.ReclaimedBytes,
		"remaining_jobs", res.RemainingJobs, "remaining_bytes", res.RemainingBytes,
		"remote_ip", clientIP(r))
	writeJSON(w, http.StatusOK, res)
}
