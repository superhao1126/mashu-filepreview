package preview

import (
	"context"
	"math"
	"sort"
	"sync"
	"time"
)

type StoreStats struct {
	Waiting       int64
	Converting    int64
	Ready         int64
	Failed        int64
	ArtifactBytes int64
	SourceBytes   int64
	SQLiteBytes   int64
}

type StatsProvider interface {
	Stats(ctx context.Context) (StoreStats, error)
}

type ConverterHealth struct {
	Available           bool       `json:"available"`
	Path                string     `json:"path,omitempty"`
	Version             string     `json:"version,omitempty"`
	LastCheckedAt       *time.Time `json:"last_checked_at,omitempty"`
	LastSuccessAt       *time.Time `json:"last_success_at,omitempty"`
	LastError           string     `json:"last_error,omitempty"`
	ConsecutiveFailures int        `json:"consecutive_failures"`
	PoolCapacity        int        `json:"pool_capacity,omitempty"`
	PoolActive          int        `json:"pool_active,omitempty"`
	WarmSlots           int        `json:"warm_slots,omitempty"`
	ActiveDaemons       int        `json:"active_daemons,omitempty"`
	KeepAliveSeconds    int64      `json:"keep_alive_seconds,omitempty"`
	TotalConversions    int64      `json:"total_conversions,omitempty"`
	SlotRecycles        int64      `json:"slot_recycles,omitempty"`
}

type ConverterHealthChecker interface {
	Health(ctx context.Context) ConverterHealth
}

type QueueStats struct {
	Waiting        int64 `json:"waiting"`
	Converting     int64 `json:"converting"`
	Ready          int64 `json:"ready"`
	Failed         int64 `json:"failed"`
	Capacity       int   `json:"capacity"`
	Workers        int   `json:"workers"`
	ActiveUploads  int   `json:"active_uploads"`
	ParallelUpload int   `json:"parallel_uploads"`
}

type CacheStats struct {
	ReadyJobs               int64      `json:"ready_jobs"`
	ArtifactBytes           int64      `json:"artifact_bytes"`
	SourceBytes             int64      `json:"source_bytes"`
	TotalBytes              int64      `json:"total_bytes"`
	SQLiteBytes             int64      `json:"sqlite_bytes"`
	MaxBytes                int64      `json:"max_bytes"`
	UsageRatio              float64    `json:"usage_ratio"`
	TTLSeconds              int64      `json:"ttl_seconds"`
	CleanupIntervalSeconds  int64      `json:"cleanup_interval_seconds"`
	CleanupRunsTotal        int64      `json:"cleanup_runs_total"`
	CleanupExpiredTotal     int64      `json:"cleanup_expired_total"`
	CleanupEvictedTotal     int64      `json:"cleanup_evicted_total"`
	CleanupReclaimedBytes   int64      `json:"cleanup_reclaimed_bytes"`
	LastCleanupAt           *time.Time `json:"last_cleanup_at,omitempty"`
}

type FormatStats struct {
	Format          string           `json:"format"`
	Submitted       int64            `json:"submitted"`
	CacheHits       int64            `json:"cache_hits"`
	Completed       int64            `json:"completed"`
	Ready           int64            `json:"ready"`
	Failed          int64            `json:"failed"`
	FailureRate     float64          `json:"failure_rate"`
	DurationMsTotal int64            `json:"duration_ms_total"`
	DurationMsAvg   float64          `json:"duration_ms_avg"`
	DurationMsMax   int64            `json:"duration_ms_max"`
	LastDurationMs  int64            `json:"last_duration_ms"`
	Errors          map[string]int64 `json:"errors,omitempty"`
}

type TotalsStats struct {
	Submitted   int64   `json:"submitted"`
	CacheHits   int64   `json:"cache_hits"`
	Completed   int64   `json:"completed"`
	Ready       int64   `json:"ready"`
	Failed      int64   `json:"failed"`
	FailureRate float64 `json:"failure_rate"`
}

type StatsSnapshot struct {
	StartedAt     time.Time       `json:"started_at"`
	UptimeSeconds int64           `json:"uptime_seconds"`
	Queue         QueueStats      `json:"queue"`
	Cache         CacheStats      `json:"cache"`
	LibreOffice   ConverterHealth `json:"libreoffice"`
	Totals        TotalsStats     `json:"totals"`
	Formats       []FormatStats   `json:"formats"`
}

type formatCounter struct {
	submitted       int64
	cacheHits       int64
	ready           int64
	failed          int64
	durationMsTotal int64
	durationMsMax   int64
	lastDurationMs  int64
	errors          map[string]int64
}

type metricsTracker struct {
	mu             sync.RWMutex
	startedAt      time.Time
	workers        int
	formats        map[string]*formatCounter
	cleanupRuns    int64
	cleanupExpired int64
	cleanupEvicted int64
	cleanupBytes   int64
	lastCleanupAt  time.Time
}

func newMetricsTracker() *metricsTracker {
	return &metricsTracker{
		startedAt: time.Now().UTC(),
		formats:   make(map[string]*formatCounter),
	}
}

func (m *metricsTracker) setWorkers(workers int) {
	m.mu.Lock()
	m.workers = workers
	m.mu.Unlock()
}

func (m *metricsTracker) formatLocked(format string) *formatCounter {
	if format == "" {
		format = "unknown"
	}
	fc := m.formats[format]
	if fc == nil {
		fc = &formatCounter{}
		m.formats[format] = fc
	}
	return fc
}

func (m *metricsTracker) recordSubmit(format string, reused bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	fc := m.formatLocked(format)
	fc.submitted++
	if reused {
		fc.cacheHits++
	}
}

func (m *metricsTracker) recordProcess(format string, duration time.Duration, errCode string) {
	ms := duration.Milliseconds()
	if ms < 0 {
		ms = 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	fc := m.formatLocked(format)
	if errCode == "" {
		fc.ready++
	} else {
		fc.failed++
		if fc.errors == nil {
			fc.errors = make(map[string]int64)
		}
		fc.errors[errCode]++
	}
	fc.durationMsTotal += ms
	fc.lastDurationMs = ms
	if ms > fc.durationMsMax {
		fc.durationMsMax = ms
	}
}

func (m *metricsTracker) recordCleanup(at time.Time, stats CacheCleanupStats) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cleanupRuns++
	m.cleanupExpired += int64(stats.ExpiredJobs)
	m.cleanupEvicted += int64(stats.EvictedJobs)
	m.cleanupBytes += stats.ReclaimedBytes
	m.lastCleanupAt = at.UTC()
}

func roundRate(n, total int64) float64 {
	if total <= 0 {
		return 0
	}
	return math.Round((float64(n)/float64(total))*10000) / 10000
}

func (s *Service) Stats(ctx context.Context) (StatsSnapshot, error) {
	var storeStats StoreStats
	if provider, ok := s.store.(StatsProvider); ok {
		var err error
		storeStats, err = provider.Stats(ctx)
		if err != nil {
			return StatsSnapshot{}, err
		}
	}

	var loHealth ConverterHealth
	if checker, ok := s.converter.(ConverterHealthChecker); ok {
		loHealth = checker.Health(ctx)
	} else if s.converter != nil {
		loHealth = ConverterHealth{Available: true}
	}

	s.metrics.mu.RLock()
	startedAt := s.metrics.startedAt
	workers := s.metrics.workers
	cleanupRuns := s.metrics.cleanupRuns
	cleanupExpired := s.metrics.cleanupExpired
	cleanupEvicted := s.metrics.cleanupEvicted
	cleanupBytes := s.metrics.cleanupBytes
	lastCleanupAt := s.metrics.lastCleanupAt

	names := make([]string, 0, len(s.metrics.formats))
	for name := range s.metrics.formats {
		names = append(names, name)
	}
	sort.Strings(names)

	formats := make([]FormatStats, 0, len(names))
	var totals TotalsStats
	for _, name := range names {
		fc := s.metrics.formats[name]
		completed := fc.ready + fc.failed
		var avg float64
		if completed > 0 {
			avg = math.Round((float64(fc.durationMsTotal)/float64(completed))*100) / 100
		}
		var errsCopy map[string]int64
		if len(fc.errors) > 0 {
			errsCopy = make(map[string]int64, len(fc.errors))
			for code, count := range fc.errors {
				errsCopy[code] = count
			}
		}
		formats = append(formats, FormatStats{
			Format:          name,
			Submitted:       fc.submitted,
			CacheHits:       fc.cacheHits,
			Completed:       completed,
			Ready:           fc.ready,
			Failed:          fc.failed,
			FailureRate:     roundRate(fc.failed, completed),
			DurationMsTotal: fc.durationMsTotal,
			DurationMsAvg:   avg,
			DurationMsMax:   fc.durationMsMax,
			LastDurationMs:  fc.lastDurationMs,
			Errors:          errsCopy,
		})
		totals.Submitted += fc.submitted
		totals.CacheHits += fc.cacheHits
		totals.Ready += fc.ready
		totals.Failed += fc.failed
	}
	s.metrics.mu.RUnlock()

	totals.Completed = totals.Ready + totals.Failed
	totals.FailureRate = roundRate(totals.Failed, totals.Completed)

	totalCacheBytes := storeStats.ArtifactBytes + storeStats.SourceBytes
	var usageRatio float64
	if s.cachePolicy.MaxBytes > 0 {
		usageRatio = roundRate(totalCacheBytes, s.cachePolicy.MaxBytes)
	}
	var lastCleanupPtr *time.Time
	if !lastCleanupAt.IsZero() {
		ts := lastCleanupAt
		lastCleanupPtr = &ts
	}
	uptime := int64(time.Since(startedAt).Seconds())
	if uptime < 0 {
		uptime = 0
	}

	return StatsSnapshot{
		StartedAt:     startedAt,
		UptimeSeconds: uptime,
		Queue: QueueStats{
			Waiting:    storeStats.Waiting,
			Converting: storeStats.Converting,
			Ready:      storeStats.Ready,
			Failed:     storeStats.Failed,
			Capacity:   s.queueSize,
			Workers:    workers,
		},
		Cache: CacheStats{
			ReadyJobs:              storeStats.Ready,
			ArtifactBytes:          storeStats.ArtifactBytes,
			SourceBytes:            storeStats.SourceBytes,
			TotalBytes:             totalCacheBytes,
			SQLiteBytes:            storeStats.SQLiteBytes,
			MaxBytes:               s.cachePolicy.MaxBytes,
			UsageRatio:             usageRatio,
			TTLSeconds:             int64(s.cachePolicy.TTL.Seconds()),
			CleanupIntervalSeconds: int64(s.cacheCleanupInterval.Seconds()),
			CleanupRunsTotal:       cleanupRuns,
			CleanupExpiredTotal:    cleanupExpired,
			CleanupEvictedTotal:    cleanupEvicted,
			CleanupReclaimedBytes:  cleanupBytes,
			LastCleanupAt:          lastCleanupPtr,
		},
		LibreOffice: loHealth,
		Totals:      totals,
		Formats:     formats,
	}, nil
}
