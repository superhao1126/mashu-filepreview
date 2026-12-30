package preview

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"
)

type stubCleanerRepo struct {
	mu       sync.Mutex
	calls    int
	lastPol  CachePolicy
	calledCh chan struct{}
}

func (r *stubCleanerRepo) Ping(context.Context) error { return nil }
func (r *stubCleanerRepo) Stage() (*os.File, error)   { return nil, ErrNotFound }
func (r *stubCleanerRepo) Create(context.Context, CreateParams, string, int) (Job, bool, error) {
	return Job{}, false, ErrNotFound
}
func (r *stubCleanerRepo) Get(context.Context, string) (Job, error) { return Job{}, ErrNotFound }
func (r *stubCleanerRepo) Claim(context.Context) (Job, error)       { return Job{}, ErrNotFound }
func (r *stubCleanerRepo) Finish(context.Context, Job, string, int64, string) error {
	return nil
}
func (r *stubCleanerRepo) OpenInput(string) (*os.File, error)  { return nil, ErrNotFound }
func (r *stubCleanerRepo) OpenArtifact(Job) (*os.File, error)  { return nil, ErrNotFound }
func (r *stubCleanerRepo) OpenArchive(Job) (*os.File, error)   { return nil, ErrNotFound }
func (r *stubCleanerRepo) Cleanup(_ context.Context, _ time.Time, policy CachePolicy) (CacheCleanupStats, error) {
	r.mu.Lock()
	r.calls++
	r.lastPol = policy
	r.mu.Unlock()
	select {
	case r.calledCh <- struct{}{}:
	default:
	}
	return CacheCleanupStats{ExpiredJobs: 1, ReclaimedBytes: 128}, nil
}

func TestServiceRunsBackgroundCacheCleaner(t *testing.T) {
	repo := &stubCleanerRepo{calledCh: make(chan struct{}, 8)}
	svc := NewService(repo, nil, Options{
		QueueSize:            4,
		MaxUpload:            1 << 20,
		MaxArtifact:          1 << 20,
		Timeout:              time.Second,
		CacheTTL:             24 * time.Hour,
		CacheMaxBytes:        10 << 20,
		CacheCleanupInterval: 20 * time.Millisecond,
	})

	ctx, cancel := context.WithCancel(context.Background())
	errs, wait := svc.Run(ctx, 1)

	// Wait for at least two cleanup executions (startup + first periodic tick).
	for i := range 2 {
		select {
		case <-repo.calledCh:
		case err := <-errs:
			t.Fatalf("unexpected worker error: %v", err)
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for cache cleanup pass %d", i+1)
		}
	}
	cancel()
	wait()

	repo.mu.Lock()
	calls := repo.calls
	pol := repo.lastPol
	repo.mu.Unlock()
	if calls < 2 {
		t.Fatalf("expected >= 2 cleanup calls, got %d", calls)
	}
	if pol.TTL != 24*time.Hour || pol.MaxBytes != 10<<20 {
		t.Fatalf("unexpected cleanup policy: %+v", pol)
	}
}
