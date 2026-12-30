package libreoffice

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"file-preview/backend/internal/preview"
)

const (
	defaultMaxTasksPerSlot = 100
	daemonReadyTimeout     = 12 * time.Second
	daemonPollInterval     = 80 * time.Millisecond
)

// Options configures LibreOffice conversion concurrency and optional warm daemon keep-alive.
type Options struct {
	// Concurrency limits how many LibreOffice conversions can execute in parallel.
	// When <= 0, DefaultConcurrency() is used.
	Concurrency int
	// KeepAlive keeps an idle headless soffice process warm per slot for this duration
	// so repeated conversions reuse loaded shared libraries and font caches via IPC.
	// When <= 0 (the default), slots still reuse warmed profiles and fontconfig caches
	// with zero idle memory overhead.
	KeepAlive time.Duration
	// MaxTasksPerSlot recycles a slot's profile (and warm daemon if enabled) after this
	// many conversions to guard against profile bloat or LibreOffice memory growth.
	// When <= 0, defaults to 100.
	MaxTasksPerSlot int
	// WorkRoot overrides the parent directory for slot profiles (defaults to os.TempDir()).
	WorkRoot string
}

// DefaultConcurrency returns a conservative CPU-aware parallel conversion cap
// suitable for small-to-medium servers without risking OOM.
func DefaultConcurrency() int {
	n := runtime.NumCPU() / 2
	if n < 2 {
		return 2
	}
	if n > 4 {
		return 4
	}
	return n
}

func normalizeOptions(opts Options) Options {
	if opts.Concurrency <= 0 {
		opts.Concurrency = DefaultConcurrency()
	}
	if opts.KeepAlive < 0 {
		opts.KeepAlive = 0
	}
	if opts.MaxTasksPerSlot <= 0 {
		opts.MaxTasksPerSlot = defaultMaxTasksPerSlot
	}
	return opts
}

type poolStats struct {
	Capacity         int
	Active           int
	WarmSlots        int
	ActiveDaemons    int
	KeepAliveSeconds int64
	TotalConversions int64
	SlotRecycles     int64
}

type slotPool struct {
	sofficePath     string
	capacity        int
	keepAlive       time.Duration
	maxTasksPerSlot int
	rootDir         string
	fontConfigPath  string
	fontCacheDir    string

	poolCtx    context.Context
	poolCancel context.CancelFunc

	available chan *officeSlot
	slots     []*officeSlot

	mu     sync.Mutex
	closed bool

	active           atomic.Int64
	totalConversions atomic.Int64
	slotRecycles     atomic.Int64
}

type officeSlot struct {
	id         int
	dir        string
	profileDir string
	profileURL string
	pipeName   string

	mu           sync.Mutex
	warmed       bool
	tasksRun     int
	daemon       *exec.Cmd
	daemonCancel context.CancelFunc
	daemonCh     chan struct{}
	idleTimer    *time.Timer
	closed       bool
}

func newSlotPool(sofficePath string, opts Options) (*slotPool, error) {
	opts = normalizeOptions(opts)
	rootDir, err := os.MkdirTemp(opts.WorkRoot, "file-preview-lo-pool-")
	if err != nil {
		return nil, fmt.Errorf("create LibreOffice pool dir: %w", err)
	}
	fontCacheDir := filepath.Join(rootDir, "xdg-cache")
	if err := os.MkdirAll(fontCacheDir, 0700); err != nil {
		_ = os.RemoveAll(rootDir)
		return nil, fmt.Errorf("create LibreOffice cache dir: %w", err)
	}
	fontConfigPath, err := buildFontConfig(sofficePath, rootDir)
	if err != nil {
		_ = os.RemoveAll(rootDir)
		return nil, fmt.Errorf("build LibreOffice fontconfig: %w", err)
	}

	poolCtx, poolCancel := context.WithCancel(context.Background())
	p := &slotPool{
		sofficePath:     sofficePath,
		capacity:        opts.Concurrency,
		keepAlive:       opts.KeepAlive,
		maxTasksPerSlot: opts.MaxTasksPerSlot,
		rootDir:         rootDir,
		fontConfigPath:  fontConfigPath,
		fontCacheDir:    fontCacheDir,
		poolCtx:         poolCtx,
		poolCancel:      poolCancel,
		available:       make(chan *officeSlot, opts.Concurrency),
		slots:           make([]*officeSlot, opts.Concurrency),
	}

	pid := os.Getpid()
	for i := range opts.Concurrency {
		slotDir := filepath.Join(rootDir, fmt.Sprintf("slot-%d", i))
		profileDir := filepath.Join(slotDir, "profile")
		slot := &officeSlot{
			id:         i,
			dir:        slotDir,
			profileDir: profileDir,
			profileURL: fileURLFromPath(profileDir),
			pipeName:   fmt.Sprintf("fp_lo_%d_%d", pid, i),
		}
		if err := slot.prepareProfile(); err != nil {
			_ = p.Close()
			return nil, fmt.Errorf("prepare LibreOffice slot %d: %w", i, err)
		}
		p.slots[i] = slot
		p.available <- slot
	}
	return p, nil
}

func fileURLFromPath(path string) string {
	slash := filepath.ToSlash(path)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	u := url.URL{Path: slash}
	return "file://" + u.EscapedPath()
}

func (s *officeSlot) prepareProfile() error {
	userDir := filepath.Join(s.profileDir, "user")
	if err := os.MkdirAll(userDir, 0700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(userDir, "registrymodifications.xcu"), []byte(profileSettings), 0600)
}

func (s *officeSlot) stopDaemonLocked() {
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	if s.daemon == nil {
		if s.daemonCancel != nil {
			s.daemonCancel()
			s.daemonCancel = nil
		}
		return
	}
	cancel := s.daemonCancel
	cmd := s.daemon
	done := s.daemonCh
	s.daemon = nil
	s.daemonCancel = nil
	s.daemonCh = nil

	if cancel != nil {
		cancel()
	} else if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
}

func (s *officeSlot) daemonAliveLocked() bool {
	if s.daemon == nil || s.daemonCh == nil {
		return false
	}
	select {
	case <-s.daemonCh:
		s.daemon = nil
		s.daemonCh = nil
		return false
	default:
		return true
	}
}

func (s *officeSlot) resetLocked() error {
	s.stopDaemonLocked()
	s.warmed = false
	s.tasksRun = 0
	if err := os.RemoveAll(s.profileDir); err != nil {
		return err
	}
	return s.prepareProfile()
}

func (p *slotPool) baseEnv(cmd *exec.Cmd) []string {
	env := cmd.Environ()
	if p.fontConfigPath != "" {
		env = append(env, "FONTCONFIG_FILE="+p.fontConfigPath)
	}
	if p.fontCacheDir != "" {
		env = append(env, "XDG_CACHE_HOME="+p.fontCacheDir)
	}
	return env
}

func (p *slotPool) ensureDaemon(ctx context.Context, slot *officeSlot) {
	if p.keepAlive <= 0 {
		return
	}
	slot.mu.Lock()
	if slot.idleTimer != nil {
		slot.idleTimer.Stop()
		slot.idleTimer = nil
	}
	if slot.closed || slot.daemonAliveLocked() {
		slot.mu.Unlock()
		return
	}

	args := []string{
		"-env:UserInstallation=" + slot.profileURL,
		"--headless",
		"--invisible",
		"--norestore",
		"--nologo",
		"--nodefault",
		"--nofirststartwizard",
		"--nolockcheck",
		fmt.Sprintf("--accept=pipe,name=%s;urp;StarOffice.ComponentContext", slot.pipeName),
	}
	daemonCtx, daemonCancel := context.WithCancel(p.poolCtx)
	cmd := exec.CommandContext(daemonCtx, p.sofficePath, args...)
	cmd.Dir = slot.dir
	cmd.Env = p.baseEnv(cmd)
	configureCancellation(cmd)

	if err := cmd.Start(); err != nil {
		daemonCancel()
		slot.mu.Unlock()
		slog.Debug("启动 LibreOffice 保活进程失败，回退至预热 Profile 模式", "slot", slot.id, "error", err)
		return
	}
	done := make(chan struct{})
	slot.daemon = cmd
	slot.daemonCancel = daemonCancel
	slot.daemonCh = done
	slot.mu.Unlock()

	go func() {
		_ = cmd.Wait()
		close(done)
	}()

	// Wait briefly for the daemon to finish initializing its profile lock so the
	// upcoming conversion command can connect cleanly instead of racing first-start.
	lockPath := filepath.Join(slot.profileDir, ".lock")
	deadline := time.NewTimer(min(daemonReadyTimeout, 2*time.Second))
	defer deadline.Stop()
	ticker := time.NewTicker(daemonPollInterval)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(lockPath); err == nil {
			return
		}
		select {
		case <-done:
			return
		case <-ctx.Done():
			return
		case <-deadline.C:
			return
		case <-ticker.C:
		}
	}
}

func (p *slotPool) scheduleIdleStop(slot *officeSlot) {
	if p.keepAlive <= 0 {
		return
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.closed || !slot.daemonAliveLocked() {
		return
	}
	if slot.idleTimer != nil {
		slot.idleTimer.Stop()
	}
	slot.idleTimer = time.AfterFunc(p.keepAlive, func() {
		slot.mu.Lock()
		defer slot.mu.Unlock()
		if slot.closed {
			return
		}
		slot.stopDaemonLocked()
	})
}

func (p *slotPool) acquire(ctx context.Context) (*officeSlot, error) {
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return nil, preview.ErrConverterUnavailable
	}

	select {
	case slot, ok := <-p.available:
		if !ok || slot == nil {
			return nil, preview.ErrConverterUnavailable
		}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, preview.ErrConverterUnavailable
		}
		p.mu.Unlock()
		p.active.Add(1)
		return slot, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *slotPool) release(slot *officeSlot, recycle bool) {
	defer p.active.Add(-1)

	slot.mu.Lock()
	if !slot.closed {
		if recycle || slot.tasksRun >= p.maxTasksPerSlot {
			if err := slot.resetLocked(); err != nil {
				slog.Warn("重建 LibreOffice 槽位 Profile 失败", "slot", slot.id, "error", err)
			} else {
				p.slotRecycles.Add(1)
			}
		}
	}
	slot.mu.Unlock()

	if !recycle && p.keepAlive > 0 {
		p.scheduleIdleStop(slot)
	}

	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		slot.mu.Lock()
		slot.closed = true
		slot.stopDaemonLocked()
		slot.mu.Unlock()
		_ = os.RemoveAll(p.rootDir)
		return
	}
	p.available <- slot
}

func (p *slotPool) convert(ctx context.Context, input *os.File, ext, targetFormat string, output io.Writer, maxBytes int64) (int64, error) {
	slot, err := p.acquire(ctx)
	if err != nil {
		return 0, err
	}
	recycle := false
	defer func() {
		p.release(slot, recycle)
	}()

	jobDir, err := os.MkdirTemp(slot.dir, "job-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(jobDir)

	source := filepath.Join(jobDir, "source."+ext)
	info, err := input.Stat()
	if err != nil {
		return 0, err
	}
	f, err := os.OpenFile(source, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return 0, err
	}
	copyErr := copyOfficeInput(ctx, f, input, info.Size(), ext)
	if err := errors.Join(copyErr, f.Close()); err != nil {
		return 0, err
	}

	// Ensure the profile directory exists (defensive against external tmp cleaners).
	slot.mu.Lock()
	_, statErr := os.Stat(filepath.Join(slot.profileDir, "user", "registrymodifications.xcu"))
	if statErr != nil {
		_ = slot.prepareProfile()
	}
	slot.mu.Unlock()

	p.ensureDaemon(ctx, slot)

	args := []string{
		"-env:UserInstallation=" + slot.profileURL,
		"--headless",
		"--norestore",
		"--nologo",
		"--nodefault",
		"--nofirststartwizard",
		"--nolockcheck",
		"--convert-to", targetFormat,
		"--outdir", jobDir,
		source,
	}
	cmd := exec.CommandContext(ctx, p.sofficePath, args...)
	cmd.Dir = jobDir
	cmd.Env = p.baseEnv(cmd)
	configureCancellation(cmd)

	if err := cmd.Run(); err != nil {
		// Recycle the slot on any execution failure or timeout so a wedged profile
		// or daemon cannot poison subsequent jobs.
		recycle = true
		return 0, fmt.Errorf("LibreOffice conversion: %w", err)
	}

	converted, err := os.Open(filepath.Join(jobDir, "source."+targetFormat))
	if err != nil {
		recycle = true
		return 0, fmt.Errorf("LibreOffice did not produce %s: %w", targetFormat, err)
	}
	defer converted.Close()

	outInfo, err := converted.Stat()
	if err != nil {
		return 0, err
	}
	if outInfo.Size() > maxBytes {
		return 0, fmt.Errorf("LibreOffice %s exceeds artifact size limit", targetFormat)
	}
	written, err := io.Copy(output, converted)
	if err != nil {
		return written, err
	}

	slot.mu.Lock()
	slot.warmed = true
	slot.tasksRun++
	slot.mu.Unlock()
	p.totalConversions.Add(1)
	return written, nil
}

func (p *slotPool) stats() poolStats {
	warm := 0
	daemons := 0
	for _, slot := range p.slots {
		if slot == nil {
			continue
		}
		slot.mu.Lock()
		if slot.warmed {
			warm++
		}
		if slot.daemonAliveLocked() {
			daemons++
		}
		slot.mu.Unlock()
	}
	return poolStats{
		Capacity:         p.capacity,
		Active:           int(p.active.Load()),
		WarmSlots:        warm,
		ActiveDaemons:    daemons,
		KeepAliveSeconds: int64(p.keepAlive / time.Second),
		TotalConversions: p.totalConversions.Load(),
		SlotRecycles:     p.slotRecycles.Load(),
	}
}

func (p *slotPool) Close() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	p.mu.Unlock()
	if p.poolCancel != nil {
		p.poolCancel()
	}

	for _, slot := range p.slots {
		if slot == nil {
			continue
		}
		slot.mu.Lock()
		slot.closed = true
		slot.stopDaemonLocked()
		slot.mu.Unlock()
	}
	return os.RemoveAll(p.rootDir)
}
