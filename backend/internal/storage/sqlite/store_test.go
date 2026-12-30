package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"file-preview/backend/internal/preview"
)

func TestRecoveryAndProfileIsolation(t *testing.T) {
	root := t.TempDir()
	st, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	add := func(s *Store, digest, profile string) preview.Job {
		t.Helper()
		temp := filepath.Join(s.dir("staging"), "test-"+digest)
		if err := os.WriteFile(temp, []byte(digest), 0600); err != nil {
			t.Fatal(err)
		}
		j, reused, err := s.Create(ctx, preview.CreateParams{Scope: "scope_a", Digest: digest, Format: "docx", Profile: profile, Name: "file.docx"}, temp, 4)
		if err != nil || reused {
			t.Fatalf("unexpected create: %+v %t %v", j, reused, err)
		}
		return j
	}
	first := add(st, "same-digest", "p1")
	first, err = st.Claim(ctx)
	if err != nil || first.Status != preview.Converting {
		t.Fatalf("claim: %+v %v", first, err)
	}
	second := add(st, "same-digest", "p2")
	if first.ID == second.ID {
		t.Fatal("different profiles reused the same job")
	}
	if err := os.Remove(st.input(second.ID)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.output(first.ID), []byte("uncommitted"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(st.dir("staging"), "partial"), []byte("temp"), 0600); err != nil {
		t.Fatal(err)
	}
	if other, err := Open(root); err == nil {
		other.Close()
		t.Fatal("a second process could take the storage lock")
	}
	st.Close()

	st, err = Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for id, status := range map[string]preview.Status{first.ID: preview.Waiting, second.ID: preview.Failed} {
		j, err := st.Get(ctx, id)
		if err != nil || j.Status != status {
			t.Errorf("job after restart: %+v %v", j, err)
		}
	}
	for _, path := range []string{st.output(first.ID), filepath.Join(st.dir("staging"), "partial")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("uncommitted file %q after restart: %v", path, err)
		}
	}
	j, err := st.Claim(ctx)
	if err != nil || j.ID != first.ID || !validStoredFile(st.input(j.ID), -1) {
		t.Fatalf("recovered source could not be claimed: %+v %v", j, err)
	}
}

func TestAdoptsUnversionedDatabase(t *testing.T) {
	root := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(root, "previews.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// The original service created this table with SQLite's default user_version (0).
	_, err = db.Exec(`
		CREATE TABLE previews (
			id TEXT PRIMARY KEY,
			scope TEXT NOT NULL,
			digest TEXT NOT NULL,
			format TEXT NOT NULL,
			profile TEXT NOT NULL,
			name TEXT NOT NULL,
			status TEXT NOT NULL CHECK (status IN ('waiting', 'converting', 'ready', 'failed')),
			error_code TEXT NOT NULL DEFAULT '',
			artifact_size INTEGER NOT NULL DEFAULT 0,
			queued_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			UNIQUE (scope, digest, format, profile)
		);
		CREATE INDEX preview_queue ON previews (status, queued_at, id);
	`)
	if err != nil {
		t.Fatal(err)
	}

	const (
		jobID   = "0123456789abcdef0123456789abcdef"
		payload = "already published artifact"
	)
	_, err = db.Exec(`INSERT INTO previews
		(id, scope, digest, format, profile, name, status, artifact_size, queued_at, updated_at)
		VALUES (?, 'scope_a', 'old-digest', 'pdf', 'native-v1', 'sample.pdf', 'ready', ?, 1, 2)`, jobID, len(payload))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(root, "artifacts")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, jobID), []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}

	store, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	var version int
	if err := store.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != schemaVersion {
		t.Fatalf("schema version = %d, want %d", version, schemaVersion)
	}

	ctx := context.Background()
	job, err := store.Get(ctx, jobID)
	if err != nil || job.Status != preview.Ready || job.Updated != 2 {
		t.Fatalf("legacy job changed during migration: %+v, %v", job, err)
	}
	artifact, err := store.OpenArtifact(job)
	if err != nil {
		t.Fatal(err)
	}
	defer artifact.Close()
	contents, err := io.ReadAll(artifact)
	if err != nil || string(contents) != payload {
		t.Fatalf("legacy artifact changed during migration: %q, %v", contents, err)
	}
}

func TestArchiveSourceRetentionAndRecovery(t *testing.T) {
	root := t.TempDir()
	st, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	rawZip := []byte("PK-archive-source-payload")
	stagedIn := filepath.Join(st.dir("staging"), "in-zip")
	if err := os.WriteFile(stagedIn, rawZip, 0600); err != nil {
		t.Fatal(err)
	}
	job, reused, err := st.Create(ctx, preview.CreateParams{
		Scope: "scope_a", Digest: "zip-digest", Format: "zip", Profile: "archive-tree-v1", Name: "pack.zip",
	}, stagedIn, 4)
	if err != nil || reused {
		t.Fatalf("create archive job failed: %+v %v %v", job, reused, err)
	}
	claimed, err := st.Claim(ctx)
	if err != nil || claimed.ID != job.ID {
		t.Fatalf("claim failed: %+v %v", claimed, err)
	}
	treeJSON := []byte(`{"format":"zip","entries":[]}`)
	stagedOut := filepath.Join(st.dir("staging"), "out-tree")
	if err := os.WriteFile(stagedOut, treeJSON, 0600); err != nil {
		t.Fatal(err)
	}
	if err := st.Finish(ctx, claimed, stagedOut, int64(len(treeJSON)), ""); err != nil {
		t.Fatalf("finish archive job failed: %v", err)
	}
	if _, err := os.Stat(st.input(job.ID)); !os.IsNotExist(err) {
		t.Fatalf("input file should be cleaned after finish: %v", err)
	}
	ready, err := st.Get(ctx, job.ID)
	if err != nil || ready.Status != preview.Ready {
		t.Fatalf("unexpected ready state: %+v %v", ready, err)
	}
	af, err := st.OpenArchive(ready)
	if err != nil {
		t.Fatalf("OpenArchive failed: %v", err)
	}
	gotArchive, err := io.ReadAll(af)
	af.Close()
	if err != nil || string(gotArchive) != string(rawZip) {
		t.Fatalf("retained archive bytes mismatch: %q (%v)", gotArchive, err)
	}

	// Simulate clean restart: retained archive must survive recovery.
	st.Close()
	st, err = Open(root)
	if err != nil {
		t.Fatal(err)
	}
	ready, err = st.Get(ctx, job.ID)
	if err != nil || ready.Status != preview.Ready {
		t.Fatalf("archive job did not stay ready after restart: %+v %v", ready, err)
	}
	af, err = st.OpenArchive(ready)
	if err != nil {
		t.Fatalf("OpenArchive after restart failed: %v", err)
	}
	af.Close()

	// If retained archive file is missing on restart, recovery must mark job failed.
	archiveFilePath := st.archive(job.ID)
	st.Close()
	if err := os.Remove(archiveFilePath); err != nil {
		t.Fatal(err)
	}
	st, err = Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	failed, err := st.Get(ctx, job.ID)
	if err != nil || failed.Status != preview.Failed || failed.ErrorCode != "artifact_unavailable" {
		t.Fatalf("missing archive was not marked artifact_unavailable: %+v %v", failed, err)
	}
}

func TestMigratesV1ToV2AndBackfillsSourceSize(t *testing.T) {
	root := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(root, "previews.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	_, err = db.Exec(`
		CREATE TABLE previews (
			id TEXT PRIMARY KEY,
			scope TEXT NOT NULL,
			digest TEXT NOT NULL,
			format TEXT NOT NULL,
			profile TEXT NOT NULL,
			name TEXT NOT NULL,
			status TEXT NOT NULL CHECK (status IN ('waiting', 'converting', 'ready', 'failed')),
			error_code TEXT NOT NULL DEFAULT '',
			artifact_size INTEGER NOT NULL DEFAULT 0,
			queued_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			UNIQUE (scope, digest, format, profile)
		);
		CREATE INDEX preview_queue ON previews (status, queued_at, id);
		PRAGMA user_version = 1;
	`)
	if err != nil {
		t.Fatal(err)
	}

	const (
		jobID        = "fedcba9876543210fedcba9876543210"
		treePayload  = `{"format":"zip","entries":[]}`
		archiveBytes = "PK-original-archive-bytes-for-backfill"
		updatedAtMs  = int64(1700000000000)
	)
	_, err = db.Exec(`INSERT INTO previews
		(id, scope, digest, format, profile, name, status, artifact_size, queued_at, updated_at)
		VALUES (?, 'scope_a', 'v1-zip', 'zip', 'archive-tree-v1', 'bundle.zip', 'ready', ?, ?, ?)`,
		jobID, len(treePayload), updatedAtMs, updatedAtMs)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	for _, pair := range [][2]string{
		{filepath.Join(root, "artifacts", jobID), treePayload},
		{filepath.Join(root, "archives", jobID), archiveBytes},
	} {
		if err := os.MkdirAll(filepath.Dir(pair[0]), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pair[0], []byte(pair[1]), 0600); err != nil {
			t.Fatal(err)
		}
	}

	st, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var version int
	if err := st.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != schemaVersion {
		t.Fatalf("schema version = %d, want %d", version, schemaVersion)
	}

	var lastAccessed, sourceSize int64
	if err := st.db.QueryRow(`SELECT last_accessed_at, source_size FROM previews WHERE id = ?`, jobID).Scan(&lastAccessed, &sourceSize); err != nil {
		t.Fatal(err)
	}
	if lastAccessed != updatedAtMs {
		t.Fatalf("last_accessed_at = %d, want %d", lastAccessed, updatedAtMs)
	}
	if sourceSize != int64(len(archiveBytes)) {
		t.Fatalf("backfilled source_size = %d, want %d", sourceSize, len(archiveBytes))
	}
}

func TestCacheCleanupTTLAndLRUDiskQuota(t *testing.T) {
	root := t.TempDir()
	st, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	createReady := func(digest, format, profile, name string, inputData, artifactData []byte) preview.Job {
		t.Helper()
		stagedIn := filepath.Join(st.dir("staging"), "in-"+digest)
		if err := os.WriteFile(stagedIn, inputData, 0600); err != nil {
			t.Fatal(err)
		}
		j, reused, err := st.Create(ctx, preview.CreateParams{
			Scope: "scope_a", Digest: digest, Format: format, Profile: profile, Name: name,
		}, stagedIn, 16)
		if err != nil || reused {
			t.Fatalf("create %s: %+v %v %v", digest, j, reused, err)
		}
		claimed, err := st.Claim(ctx)
		if err != nil || claimed.ID != j.ID {
			t.Fatalf("claim %s: %+v %v", digest, claimed, err)
		}
		stagedOut := filepath.Join(st.dir("staging"), "out-"+digest)
		if err := os.WriteFile(stagedOut, artifactData, 0600); err != nil {
			t.Fatal(err)
		}
		if err := st.Finish(ctx, claimed, stagedOut, int64(len(artifactData)), ""); err != nil {
			t.Fatalf("finish %s: %v", digest, err)
		}
		ready, err := st.Get(ctx, j.ID)
		if err != nil {
			t.Fatal(err)
		}
		return ready
	}

	// Create 3 ready jobs (one archive retaining source) + 1 old failed job + 1 waiting job.
	jobExpired := createReady("d-expired", "zip", "archive-tree-v1", "old.zip", make([]byte, 300), make([]byte, 200))
	jobTouched := createReady("d-touched", "pdf", "native-v1", "hot.pdf", make([]byte, 100), make([]byte, 400))
	jobCold := createReady("d-cold", "pdf", "native-v1", "cold.pdf", make([]byte, 100), make([]byte, 400))

	stagedFail := filepath.Join(st.dir("staging"), "in-failed")
	if err := os.WriteFile(stagedFail, []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	jobFailed, _, err := st.Create(ctx, preview.CreateParams{
		Scope: "scope_a", Digest: "d-failed", Format: "pdf", Profile: "native-v1", Name: "bad.pdf",
	}, stagedFail, 16)
	if err != nil {
		t.Fatal(err)
	}
	claimedFail, err := st.Claim(ctx)
	if err != nil || claimedFail.ID != jobFailed.ID {
		t.Fatalf("claim failed job: %+v %v", claimedFail, err)
	}
	if err := st.Finish(ctx, claimedFail, "", 0, "invalid_input"); err != nil {
		t.Fatal(err)
	}

	stagedWait := filepath.Join(st.dir("staging"), "in-waiting")
	if err := os.WriteFile(stagedWait, []byte("pending-bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	jobWaiting, _, err := st.Create(ctx, preview.CreateParams{
		Scope: "scope_a", Digest: "d-waiting", Format: "pdf", Profile: "native-v1", Name: "wait.pdf",
	}, stagedWait, 16)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	setTimes := func(id string, updatedAt, lastAccessedAt time.Time) {
		t.Helper()
		if _, err := st.db.Exec(`UPDATE previews SET updated_at = ?, last_accessed_at = ? WHERE id = ?`,
			updatedAt.UnixMilli(), lastAccessedAt.UnixMilli(), id); err != nil {
			t.Fatal(err)
		}
	}

	// Make expired & failed older than 48h; jobTouched older than jobCold before OpenArtifact touches it.
	setTimes(jobExpired.ID, now.Add(-72*time.Hour), now.Add(-72*time.Hour))
	setTimes(jobFailed.ID, now.Add(-72*time.Hour), now.Add(-72*time.Hour))
	setTimes(jobWaiting.ID, now.Add(-72*time.Hour), now.Add(-72*time.Hour))
	setTimes(jobTouched.ID, now.Add(-10*time.Hour), now.Add(-10*time.Hour))
	setTimes(jobCold.ID, now.Add(-2*time.Hour), now.Add(-2*time.Hour))

	// OpenArtifact on jobTouched must refresh its last_accessed_at (> 1 minute old), making jobCold the LRU victim.
	f, err := st.OpenArtifact(jobTouched)
	if err != nil {
		t.Fatalf("OpenArtifact(jobTouched): %v", err)
	}
	f.Close()

	// Run cleanup: TTL=24h removes jobExpired (500 bytes: 200 artifact + 300 archive) and jobFailed;
	// MaxBytes=500 forces LRU eviction of jobCold (400 bytes), keeping jobTouched (400 bytes) and jobWaiting.
	stats, err := st.Cleanup(ctx, now, preview.CachePolicy{
		TTL:      24 * time.Hour,
		MaxBytes: 500,
	})
	if err != nil {
		t.Fatalf("Cleanup failed: %v", err)
	}
	if stats.ExpiredJobs != 2 || stats.EvictedJobs != 1 || stats.ReclaimedBytes != 900 ||
		stats.RemainingJobs != 1 || stats.RemainingBytes != 400 {
		t.Fatalf("unexpected cleanup stats: %+v", stats)
	}

	// Verify expired & evicted DB rows and files are gone.
	for _, goneID := range []string{jobExpired.ID, jobFailed.ID, jobCold.ID} {
		if _, err := st.Get(ctx, goneID); !errors.Is(err, preview.ErrNotFound) {
			t.Fatalf("expected job %s to be deleted, got err=%v", goneID, err)
		}
		for _, p := range []string{st.output(goneID), st.archive(goneID)} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatalf("expected file %s to be removed, got err=%v", p, err)
			}
		}
	}

	// Verify jobTouched survived and is still readable.
	if _, err := st.Get(ctx, jobTouched.ID); err != nil {
		t.Fatalf("touched job should survive LRU: %v", err)
	}
	f2, err := st.OpenArtifact(jobTouched)
	if err != nil {
		t.Fatalf("touched artifact should still be openable: %v", err)
	}
	f2.Close()

	// Verify in-flight waiting job and its input file were never touched.
	gotWait, err := st.Get(ctx, jobWaiting.ID)
	if err != nil || gotWait.Status != preview.Waiting {
		t.Fatalf("waiting job should not be cleaned: %+v %v", gotWait, err)
	}
	if !validStoredFile(st.input(jobWaiting.ID), -1) {
		t.Fatal("waiting job input file was removed")
	}

	// Verify Store.Stats reflects remaining waiting + ready jobs and disk usage.
	storeStats, err := st.Stats(ctx)
	if err != nil {
		t.Fatalf("Store.Stats failed: %v", err)
	}
	if storeStats.Waiting != 1 || storeStats.Ready != 1 || storeStats.Failed != 0 ||
		storeStats.ArtifactBytes != 400 || storeStats.SourceBytes != 0 || storeStats.SQLiteBytes <= 0 {
		t.Fatalf("unexpected Store.Stats: %+v", storeStats)
	}
}
