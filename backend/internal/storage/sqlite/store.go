package sqlite

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"file-preview/backend/internal/preview"

	_ "modernc.org/sqlite"
)

const (
	jobColumns           = "id, scope, name, format, profile, status, error_code, artifact_size, updated_at"
	accessTouchThreshold = time.Minute
)

type rowScanner interface{ Scan(...any) error }

func readJob(row rowScanner) (preview.Job, error) {
	var j preview.Job
	err := row.Scan(&j.ID, &j.Scope, &j.Name, &j.Format, &j.Profile, &j.Status, &j.ErrorCode, &j.Size, &j.Updated)
	if errors.Is(err, sql.ErrNoRows) {
		return j, preview.ErrNotFound
	}
	return j, err
}

type Store struct {
	db   *sql.DB
	lock *os.File
	root string
	mu   sync.Mutex // Serialize file publication/retry with the associated database writes.
}

func Open(root string) (*Store, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(root, "preview.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := lockDataFile(lock); err != nil {
		lock.Close()
		return nil, fmt.Errorf("lock data directory: %w", err)
	}
	db, err := sql.Open("sqlite", databaseURL(root))
	if err != nil {
		lock.Close()
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, root: root, lock: lock}
	if err := s.initialize(); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) initialize() error {
	for _, dir := range []string{"staging", "inputs", "artifacts", "archives", "locked"} {
		if err := os.MkdirAll(s.dir(dir), 0700); err != nil {
			return err
		}
	}
	if _, err := s.db.Exec("PRAGMA journal_mode = WAL; PRAGMA synchronous = NORMAL; PRAGMA busy_timeout = 5000;"); err != nil {
		return err
	}
	if err := s.migrate(); err != nil {
		return fmt.Errorf("migrate preview store: %w", err)
	}
	return s.recover()
}

func (s *Store) Close() {
	s.db.Close()
	s.lock.Close()
}

func (s *Store) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

func (s *Store) dir(name string) string { return filepath.Join(s.root, name) }
func (s *Store) input(id string) string { return filepath.Join(s.dir("inputs"), id) }
func (s *Store) output(id string) string {
	return filepath.Join(s.dir("artifacts"), id)
}
func (s *Store) archive(id string) string {
	return filepath.Join(s.dir("archives"), id)
}
func (s *Store) locked(id string) string {
	return filepath.Join(s.dir("locked"), id)
}

func (s *Store) Stage() (*os.File, error) {
	return os.CreateTemp(s.dir("staging"), "preview-*")
}

func (s *Store) OpenInput(id string) (*os.File, error) {
	return os.Open(s.input(id))
}

func (s *Store) OpenArtifact(j preview.Job) (*os.File, error) {
	file, err := os.Open(s.output(j.ID))
	if errors.Is(err, os.ErrNotExist) {
		return nil, preview.ErrArtifactUnavailable
	}
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != j.Size {
		file.Close()
		return nil, preview.ErrArtifactUnavailable
	}
	s.touchAccessed(j.ID)
	return file, nil
}

func (s *Store) OpenArchive(j preview.Job) (*os.File, error) {
	if !j.RetainsSource() {
		return nil, preview.ErrNotArchive
	}
	if j.Status != preview.Ready {
		return nil, preview.ErrArtifactNotReady
	}
	file, err := os.Open(s.archive(j.ID))
	if errors.Is(err, os.ErrNotExist) {
		return nil, preview.ErrArtifactUnavailable
	}
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		file.Close()
		return nil, preview.ErrArtifactUnavailable
	}
	s.touchAccessed(j.ID)
	return file, nil
}

func (s *Store) HasRetainedSource(j preview.Job) bool {
	return j.RetainsSource() && j.Status == preview.Ready && validStoredFile(s.archive(j.ID), -1)
}

func (s *Store) lockedExpired(j preview.Job, maxAge time.Duration) bool {
	if maxAge <= 0 {
		maxAge = preview.DefaultLockedSourceTTL
	}
	if j.Updated <= 0 {
		return true
	}
	return time.Since(time.UnixMilli(j.Updated)) > maxAge
}

func (s *Store) HasLockedSource(j preview.Job, maxAge time.Duration) bool {
	if j.Status != preview.Failed || !preview.IsUnlockableErrorCode(j.ErrorCode) || s.lockedExpired(j, maxAge) {
		return false
	}
	return validStoredFile(s.locked(j.ID), -1)
}

func (s *Store) OpenLockedSource(j preview.Job, maxAge time.Duration) (*os.File, error) {
	if j.Status != preview.Failed || !preview.IsUnlockableErrorCode(j.ErrorCode) {
		return nil, preview.ErrNotLocked
	}
	if s.lockedExpired(j, maxAge) {
		_ = s.DiscardLockedSource(context.Background(), j.ID)
		return nil, preview.ErrLockedSourceExpired
	}
	file, err := os.Open(s.locked(j.ID))
	if errors.Is(err, os.ErrNotExist) {
		return nil, preview.ErrLockedSourceExpired
	}
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		file.Close()
		return nil, preview.ErrLockedSourceExpired
	}
	return file, nil
}

func (s *Store) DiscardLockedSource(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.remove(s.locked(id))
	_, err := s.db.ExecContext(ctx, `UPDATE previews SET source_size = 0 WHERE id = ? AND status = 'failed'`, id)
	return err
}

func (s *Store) touchAccessed(id string) {
	now := time.Now().UnixMilli()
	threshold := now - accessTouchThreshold.Milliseconds()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := s.db.ExecContext(ctx,
		`UPDATE previews SET last_accessed_at = ? WHERE id = ? AND status = 'ready' AND last_accessed_at < ?`,
		now, id, threshold); err != nil {
		slog.Debug("update preview access time", "id", id, "error", err)
	}
}

func newID() (string, error) {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(bytes[:]), nil
}

func (s *Store) Get(ctx context.Context, id string) (preview.Job, error) {
	return readJob(s.db.QueryRowContext(ctx, "SELECT "+jobColumns+" FROM previews WHERE id = ?", id))
}

func (s *Store) Create(ctx context.Context, params preview.CreateParams, staged string, capacity int) (preview.Job, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return preview.Job{}, false, err
	}
	defer tx.Rollback()
	current, err := readJob(tx.QueryRowContext(ctx, "SELECT "+jobColumns+`
		FROM previews WHERE scope = ? AND digest = ? AND format = ? AND profile = ?`, params.Scope, params.Digest, params.Format, params.Profile))
	existing := err == nil
	if err != nil && !errors.Is(err, preview.ErrNotFound) {
		return preview.Job{}, false, err
	}
	if existing && (current.Status == preview.Waiting || current.Status == preview.Converting ||
		(current.Status == preview.Ready && !params.Force && validStoredFile(s.output(current.ID), current.Size) &&
			(!current.RequiresRetainedSource() || validStoredFile(s.archive(current.ID), -1)))) {
		if current.Status == preview.Ready {
			now := time.Now().UnixMilli()
			if _, err := tx.ExecContext(ctx, `UPDATE previews SET last_accessed_at = ? WHERE id = ? AND status = 'ready'`, now, current.ID); err != nil {
				return preview.Job{}, false, err
			}
			if err := tx.Commit(); err != nil {
				return preview.Job{}, false, err
			}
		}
		return current, true, nil
	}

	var queued int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM previews WHERE status = 'waiting'").Scan(&queued); err != nil {
		return preview.Job{}, false, err
	}
	if queued >= capacity {
		return preview.Job{}, false, preview.ErrQueueFull
	}

	if !existing {
		current.ID, err = newID()
		if err != nil {
			return preview.Job{}, false, err
		}
	}
	input := s.input(current.ID)
	if err := moveStoredFile(staged, input); err != nil {
		return preview.Job{}, false, err
	}
	commitAttempted := false
	defer func() {
		if !commitAttempted {
			s.remove(input)
		}
	}()
	if err := syncDir(s.dir("inputs")); err != nil {
		return preview.Job{}, false, err
	}
	now := time.Now().UnixMilli()
	if existing {
		_, err = tx.ExecContext(ctx, `UPDATE previews
			SET name = ?, status = 'waiting', error_code = '', artifact_size = 0, source_size = 0, queued_at = ?, updated_at = ?, last_accessed_at = ?
			WHERE id = ?`, params.Name, now, now, now, current.ID)
	} else {
		_, err = tx.ExecContext(ctx, `INSERT INTO previews
			(id, scope, digest, format, profile, name, status, queued_at, updated_at, last_accessed_at)
			VALUES (?, ?, ?, ?, ?, ?, 'waiting', ?, ?, ?)`, current.ID, params.Scope, params.Digest, params.Format, params.Profile, params.Name, now, now, now)
	}
	if err != nil {
		return preview.Job{}, false, err
	}
	commitAttempted = true // Recovery reconciles the file if the commit outcome is uncertain.
	if err := tx.Commit(); err != nil {
		return preview.Job{}, false, err
	}
	if existing {
		s.remove(s.locked(current.ID))
	}
	return preview.Job{ID: current.ID, Scope: params.Scope, Name: params.Name, Format: params.Format, Profile: params.Profile, Status: preview.Waiting, Updated: now}, false, nil
}

func (s *Store) Claim(ctx context.Context) (preview.Job, error) {
	return readJob(s.db.QueryRowContext(ctx, `UPDATE previews SET status = 'converting', updated_at = ?
		WHERE id = (SELECT id FROM previews WHERE status = 'waiting' ORDER BY queued_at, id LIMIT 1)
		RETURNING `+jobColumns, time.Now().UnixMilli()))
}

// ClaimNonOffice claims the oldest waiting job that does not require LibreOffice,
// allowing fast native previews to bypass busy Office conversion slots.
func (s *Store) ClaimNonOffice(ctx context.Context) (preview.Job, error) {
	return readJob(s.db.QueryRowContext(ctx, `UPDATE previews SET status = 'converting', updated_at = ?
		WHERE id = (
			SELECT id FROM previews
			WHERE status = 'waiting'
				AND profile NOT LIKE 'office-print-v1:%'
				AND profile NOT LIKE 'workbook-v1:%'
				AND profile NOT LIKE 'image-stream-v2:%'
			ORDER BY queued_at, id LIMIT 1
		)
		RETURNING `+jobColumns, time.Now().UnixMilli()))
}

func (s *Store) Finish(ctx context.Context, j preview.Job, staged string, size int64, code string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	var currentStatus string
	err := s.db.QueryRowContext(ctx, `SELECT status FROM previews WHERE id = ?`, j.ID).Scan(&currentStatus)
	if errors.Is(err, sql.ErrNoRows) {
		// Job was deleted while converting; discard staged outputs cleanly.
		s.remove(s.output(j.ID))
		s.remove(s.archive(j.ID))
		s.remove(s.locked(j.ID))
		s.remove(s.input(j.ID))
		return nil
	}
	if err != nil {
		return err
	}
	if currentStatus != string(preview.Converting) {
		s.remove(s.input(j.ID))
		return nil
	}

	status := preview.Failed
	var sourceSize int64
	if code == "" {
		if err := moveStoredFile(staged, s.output(j.ID)); err != nil {
			return err
		}
		if err := syncDir(s.dir("artifacts")); err != nil {
			return err
		}
		if j.RetainsSource() {
			var err error
			sourceSize, err = s.publishRetainedSource(s.input(j.ID), s.archive(j.ID), "archives")
			if err != nil {
				return err
			}
		}
		s.remove(s.locked(j.ID))
		status = preview.Ready
	} else {
		size = 0
		s.remove(s.output(j.ID))
		if j.RetainsSource() {
			s.remove(s.archive(j.ID))
		}
		if preview.IsUnlockableErrorCode(code) {
			if lockedSize, lockErr := s.publishRetainedSource(s.input(j.ID), s.locked(j.ID), "locked"); lockErr == nil {
				sourceSize = lockedSize
			} else {
				slog.Warn("retain encrypted source for interactive unlock", "id", j.ID, "error", lockErr)
				s.remove(s.locked(j.ID))
			}
		} else {
			s.remove(s.locked(j.ID))
		}
	}
	now := time.Now().UnixMilli()
	result, err := s.db.ExecContext(ctx, `UPDATE previews
		SET status = ?, artifact_size = ?, source_size = ?, error_code = ?, updated_at = ?, last_accessed_at = ?
		WHERE id = ? AND status = 'converting'`, status, size, sourceSize, code, now, now, j.ID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("finish affected %d rows: %v", n, err)
	}
	if n == 0 {
		s.remove(s.output(j.ID))
		s.remove(s.archive(j.ID))
		s.remove(s.locked(j.ID))
		s.remove(s.input(j.ID))
		return nil
	}
	s.remove(s.input(j.ID))
	return nil
}

func (s *Store) publishRetainedSource(src, dst, targetDir string) (int64, error) {
	tmp, err := os.CreateTemp(s.dir("staging"), "retained-*")
	if err != nil {
		return 0, err
	}
	tmpPath := tmp.Name()
	tmp.Close()
	_ = os.Remove(tmpPath)
	defer s.remove(tmpPath)

	if err := os.Link(src, tmpPath); err != nil {
		if err := copyStoredFile(src, tmpPath); err != nil {
			return 0, err
		}
	}
	if err := moveStoredFile(tmpPath, dst); err != nil {
		return 0, err
	}
	if err := syncDir(s.dir(targetDir)); err != nil {
		return 0, err
	}
	info, err := os.Lstat(dst)
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func copyStoredFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func (s *Store) remove(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("remove preview file", "path", path, "error", err)
	}
}

func databaseURL(root string) string {
	path := filepath.ToSlash(filepath.Join(root, "previews.sqlite"))
	if !strings.HasPrefix(path, "/") {
		path = "/" + path // SQLite expects an absolute file URI for Windows drive paths.
	}
	dsn := url.URL{Scheme: "file", Path: path}
	return dsn.String()
}

func validStoredFile(path string, size int64) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0 && (size < 0 || size == info.Size())
}

func (s *Store) recover() error {
	inputs, artifacts, archives, locked := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query("SELECT " + jobColumns + ", source_size FROM previews WHERE status <> 'failed'")
	if err != nil {
		return err
	}
	var unavailable []preview.Job
	sourceSizeUpdates := map[string]int64{}
	for rows.Next() {
		var j preview.Job
		var storedSourceSize int64
		if err := rows.Scan(&j.ID, &j.Scope, &j.Name, &j.Format, &j.Profile, &j.Status, &j.ErrorCode, &j.Size, &j.Updated, &storedSourceSize); err != nil {
			rows.Close()
			return err
		}
		switch {
		case j.Status == preview.Ready && validStoredFile(s.output(j.ID), j.Size) &&
			(!j.RequiresRetainedSource() || validStoredFile(s.archive(j.ID), -1)):
			artifacts[j.ID] = true
			if j.RetainsSource() && validStoredFile(s.archive(j.ID), -1) {
				archives[j.ID] = true
				if info, err := os.Lstat(s.archive(j.ID)); err == nil && info.Size() != storedSourceSize {
					sourceSizeUpdates[j.ID] = info.Size()
				}
			} else if storedSourceSize != 0 {
				sourceSizeUpdates[j.ID] = 0
			}
		case j.Status != preview.Ready && validStoredFile(s.input(j.ID), -1):
			inputs[j.ID] = true
		default:
			unavailable = append(unavailable, j)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	// Reconcile short-lived encrypted source files retained for interactive unlock.
	lockedRows, err := tx.Query(`SELECT id, error_code, updated_at, source_size FROM previews WHERE status = 'failed' AND source_size > 0`)
	if err != nil {
		return err
	}
	for lockedRows.Next() {
		var id, errCode string
		var updatedAt, storedSourceSize int64
		if err := lockedRows.Scan(&id, &errCode, &updatedAt, &storedSourceSize); err != nil {
			lockedRows.Close()
			return err
		}
		candidate := preview.Job{ID: id, Status: preview.Failed, ErrorCode: errCode, Updated: updatedAt}
		if preview.IsUnlockableErrorCode(errCode) && !s.lockedExpired(candidate, preview.DefaultLockedSourceTTL) && validStoredFile(s.locked(id), -1) {
			locked[id] = true
		} else if storedSourceSize != 0 {
			sourceSizeUpdates[id] = 0
		}
	}
	lockedRows.Close()
	if err := lockedRows.Err(); err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	for id, sourceSize := range sourceSizeUpdates {
		if _, err := tx.Exec(`UPDATE previews SET source_size = ? WHERE id = ?`, sourceSize, id); err != nil {
			return err
		}
	}
	for _, j := range unavailable {
		code := "source_unavailable"
		if j.Status == preview.Ready {
			code = "artifact_unavailable"
		}
		_, err := tx.Exec(`UPDATE previews SET status = 'failed', error_code = ?, artifact_size = 0, source_size = 0, updated_at = ? WHERE id = ?`, code, now, j.ID)
		if err != nil {
			return err
		}
	}
	if _, err := tx.Exec("UPDATE previews SET status = 'waiting', updated_at = ? WHERE status = 'converting'", now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for dir, keep := range map[string]map[string]bool{"inputs": inputs, "artifacts": artifacts, "archives": archives, "locked": locked, "staging": nil} {
		entries, err := os.ReadDir(s.dir(dir))
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if !keep[entry.Name()] {
				s.remove(filepath.Join(s.dir(dir), entry.Name()))
			}
		}
	}
	return nil
}

// Cleanup removes expired ready/failed preview records (TTL), expires short-lived
// encrypted sources retained for interactive unlock, and evicts the
// least-recently-accessed ready previews when cached disk usage exceeds MaxBytes.
// In-flight waiting and converting jobs are never touched.
func (s *Store) Cleanup(ctx context.Context, now time.Time, policy preview.CachePolicy) (preview.CacheCleanupStats, error) {
	var stats preview.CacheCleanupStats
	lockedTTL := policy.LockedSourceTTL
	if lockedTTL <= 0 {
		lockedTTL = preview.DefaultLockedSourceTTL
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return stats, err
	}
	defer tx.Rollback()

	var removedIDs []string
	var expiredLockedIDs []string

	// Always expire short-lived encrypted source files past LockedSourceTTL.
	lockedCutoff := now.Add(-lockedTTL).UnixMilli()
	lockedRows, err := tx.QueryContext(ctx, `
		SELECT id, source_size FROM previews
		WHERE status = 'failed' AND source_size > 0 AND updated_at < ?`, lockedCutoff)
	if err != nil {
		return stats, err
	}
	for lockedRows.Next() {
		var id string
		var srcSize int64
		if err := lockedRows.Scan(&id, &srcSize); err != nil {
			lockedRows.Close()
			return stats, err
		}
		expiredLockedIDs = append(expiredLockedIDs, id)
		stats.ReclaimedBytes += srcSize
	}
	if err := lockedRows.Err(); err != nil {
		lockedRows.Close()
		return stats, err
	}
	lockedRows.Close()
	if len(expiredLockedIDs) > 0 {
		if _, err := tx.ExecContext(ctx, `
			UPDATE previews SET source_size = 0
			WHERE status = 'failed' AND source_size > 0 AND updated_at < ?`, lockedCutoff); err != nil {
			return stats, err
		}
	}

	if policy.TTL > 0 {
		cutoff := now.Add(-policy.TTL).UnixMilli()
		rows, err := tx.QueryContext(ctx, `
			SELECT id, status, artifact_size, source_size
			FROM previews
			WHERE (status = 'ready' AND last_accessed_at < ?)
			   OR (status = 'failed' AND updated_at < ?)`, cutoff, cutoff)
		if err != nil {
			return stats, err
		}
		for rows.Next() {
			var id, status string
			var artifactSize, sourceSize int64
			if err := rows.Scan(&id, &status, &artifactSize, &sourceSize); err != nil {
				rows.Close()
				return stats, err
			}
			removedIDs = append(removedIDs, id)
			stats.ExpiredJobs++
			if status == string(preview.Ready) {
				stats.ReclaimedBytes += artifactSize + sourceSize
			} else if sourceSize > 0 {
				stats.ReclaimedBytes += sourceSize
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return stats, err
		}
		rows.Close()
		if stats.ExpiredJobs > 0 {
			if _, err := tx.ExecContext(ctx, `
				DELETE FROM previews
				WHERE (status = 'ready' AND last_accessed_at < ?)
				   OR (status = 'failed' AND updated_at < ?)`, cutoff, cutoff); err != nil {
				return stats, err
			}
		}
	}

	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(artifact_size + source_size), 0)
		FROM previews WHERE status = 'ready'`).Scan(&stats.RemainingJobs, &stats.RemainingBytes); err != nil {
		return stats, err
	}

	if policy.MaxBytes > 0 && stats.RemainingBytes > policy.MaxBytes {
		rows, err := tx.QueryContext(ctx, `
			SELECT id, artifact_size + source_size
			FROM previews
			WHERE status = 'ready'
			ORDER BY last_accessed_at ASC, updated_at ASC, id ASC`)
		if err != nil {
			return stats, err
		}
		var lruIDs []string
		for rows.Next() && stats.RemainingBytes > policy.MaxBytes {
			var id string
			var totalSize int64
			if err := rows.Scan(&id, &totalSize); err != nil {
				rows.Close()
				return stats, err
			}
			lruIDs = append(lruIDs, id)
			stats.EvictedJobs++
			stats.ReclaimedBytes += totalSize
			stats.RemainingJobs--
			stats.RemainingBytes -= totalSize
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return stats, err
		}
		rows.Close()
		for _, id := range lruIDs {
			if _, err := tx.ExecContext(ctx, `DELETE FROM previews WHERE id = ? AND status = 'ready'`, id); err != nil {
				return stats, err
			}
			removedIDs = append(removedIDs, id)
		}
	}

	if err := tx.Commit(); err != nil {
		return stats, err
	}
	for _, id := range expiredLockedIDs {
		s.remove(s.locked(id))
	}
	for _, id := range removedIDs {
		s.remove(s.output(id))
		s.remove(s.archive(id))
		s.remove(s.locked(id))
	}
	return stats, nil
}

// Delete atomically removes a single preview job owned by scope and cleans up
// its stored artifact, retained archive source, encrypted temporary source, and queued input.
func (s *Store) Delete(ctx context.Context, scope, id string) (preview.DeleteResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return preview.DeleteResult{}, err
	}
	defer tx.Rollback()

	var status string
	var artifactSize, sourceSize int64
	err = tx.QueryRowContext(ctx, `
		SELECT status, artifact_size, source_size FROM previews WHERE id = ? AND scope = ?`, id, scope).
		Scan(&status, &artifactSize, &sourceSize)
	if errors.Is(err, sql.ErrNoRows) {
		return preview.DeleteResult{}, preview.ErrNotFound
	}
	if err != nil {
		return preview.DeleteResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM previews WHERE id = ? AND scope = ?`, id, scope); err != nil {
		return preview.DeleteResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return preview.DeleteResult{}, err
	}

	reclaimed := artifactSize + sourceSize
	if info, statErr := os.Lstat(s.input(id)); statErr == nil && info.Mode().IsRegular() {
		reclaimed += info.Size()
	}
	s.remove(s.output(id))
	s.remove(s.archive(id))
	s.remove(s.locked(id))
	s.remove(s.input(id))
	return preview.DeleteResult{Deleted: true, ReclaimedBytes: reclaimed}, nil
}

// PurgeCache removes cached ready (and optionally failed) preview jobs for a single scope.
// In-flight waiting and converting jobs are never touched.
func (s *Store) PurgeCache(ctx context.Context, scope string, now time.Time, opts preview.PurgeOptions) (preview.PurgeResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return preview.PurgeResult{}, err
	}
	defer tx.Rollback()

	var (
		query string
		args  []any
	)
	if opts.OlderThan > 0 {
		cutoff := now.Add(-opts.OlderThan).UnixMilli()
		if opts.IncludeFailed {
			query = `SELECT id, artifact_size, source_size FROM previews
				WHERE scope = ? AND ((status = 'ready' AND last_accessed_at < ?) OR (status = 'failed' AND updated_at < ?))`
			args = []any{scope, cutoff, cutoff}
		} else {
			query = `SELECT id, artifact_size, source_size FROM previews
				WHERE scope = ? AND status = 'ready' AND last_accessed_at < ?`
			args = []any{scope, cutoff}
		}
	} else {
		if opts.IncludeFailed {
			query = `SELECT id, artifact_size, source_size FROM previews
				WHERE scope = ? AND status IN ('ready', 'failed')`
			args = []any{scope}
		} else {
			query = `SELECT id, artifact_size, source_size FROM previews
				WHERE scope = ? AND status = 'ready'`
			args = []any{scope}
		}
	}

	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return preview.PurgeResult{}, err
	}
	var ids []string
	var res preview.PurgeResult
	for rows.Next() {
		var id string
		var artifactSize, sourceSize int64
		if err := rows.Scan(&id, &artifactSize, &sourceSize); err != nil {
			rows.Close()
			return preview.PurgeResult{}, err
		}
		ids = append(ids, id)
		res.DeletedJobs++
		res.ReclaimedBytes += artifactSize + sourceSize
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return preview.PurgeResult{}, err
	}
	rows.Close()

	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `DELETE FROM previews WHERE id = ? AND scope = ?`, id, scope); err != nil {
			return preview.PurgeResult{}, err
		}
	}
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(artifact_size + source_size), 0)
		FROM previews WHERE scope = ? AND status = 'ready'`, scope).
		Scan(&res.RemainingJobs, &res.RemainingBytes); err != nil {
		return preview.PurgeResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return preview.PurgeResult{}, err
	}
	for _, id := range ids {
		s.remove(s.output(id))
		s.remove(s.archive(id))
		s.remove(s.locked(id))
	}
	return res, nil
}

// Stats returns current job status counts and cached disk usage.
func (s *Store) Stats(ctx context.Context) (preview.StoreStats, error) {
	var stats preview.StoreStats
	rows, err := s.db.QueryContext(ctx, `
		SELECT status, COUNT(*), COALESCE(SUM(artifact_size), 0), COALESCE(SUM(source_size), 0)
		FROM previews
		GROUP BY status`)
	if err != nil {
		return stats, err
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		var count, artifactBytes, sourceBytes int64
		if err := rows.Scan(&status, &count, &artifactBytes, &sourceBytes); err != nil {
			return stats, err
		}
		switch preview.Status(status) {
		case preview.Waiting:
			stats.Waiting = count
		case preview.Converting:
			stats.Converting = count
		case preview.Ready:
			stats.Ready = count
			stats.ArtifactBytes = artifactBytes
			stats.SourceBytes = sourceBytes
		case preview.Failed:
			stats.Failed = count
		}
	}
	if err := rows.Err(); err != nil {
		return stats, err
	}
	if info, err := os.Stat(filepath.Join(s.root, "previews.sqlite")); err == nil {
		stats.SQLiteBytes = info.Size()
	}
	return stats, nil
}
