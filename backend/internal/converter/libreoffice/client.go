package libreoffice

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"file-preview/backend/internal/preview"
)

const (
	healthProbeCacheTTL = time.Minute
	versionProbeTimeout = 10 * time.Second
)

type Client struct {
	path string
	opts Options

	mu                  sync.Mutex
	pool                *slotPool
	closed              bool
	version             string
	probeOK             bool
	probeInProgress     bool
	lastCheckedAt       time.Time
	lastSuccessAt       time.Time
	lastError           string
	consecutiveFailures int
}

func (c *Client) Path() string {
	if c == nil {
		return ""
	}
	return c.path
}

// Concurrency reports the configured parallel LibreOffice conversion slot cap.
func (c *Client) Concurrency() int {
	if c == nil || c.path == "" {
		return 0
	}
	return normalizeOptions(c.opts).Concurrency
}

// Close stops any warm keep-alive LibreOffice daemons and removes slot profile directories.
func (c *Client) Close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	c.closed = true
	pool := c.pool
	c.pool = nil
	c.mu.Unlock()
	if pool != nil {
		return pool.Close()
	}
	return nil
}

func (c *Client) ensurePool() (*slotPool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, preview.ErrConverterUnavailable
	}
	if c.pool != nil {
		return c.pool, nil
	}
	pool, err := newSlotPool(c.path, c.opts)
	if err != nil {
		return nil, err
	}
	c.pool = pool
	return pool, nil
}

// Health reports the availability and recent conversion health of the
// configured LibreOffice runtime, caching --version probes for one minute.
func (c *Client) Health(ctx context.Context) preview.ConverterHealth {
	if c == nil || c.path == "" {
		return preview.ConverterHealth{
			Available: false,
			LastError: "LibreOffice not configured",
		}
	}
	info, statErr := os.Stat(c.path)
	if statErr != nil || info.IsDir() {
		errMsg := "LibreOffice executable not found"
		if statErr != nil {
			errMsg = statErr.Error()
		}
		now := time.Now().UTC()
		c.mu.Lock()
		c.probeOK = false
		c.lastCheckedAt = now
		c.lastError = errMsg
		failures := c.consecutiveFailures
		lastSuccess := c.lastSuccessAt
		c.mu.Unlock()
		health := preview.ConverterHealth{
			Available:           false,
			Path:                c.path,
			LastCheckedAt:       &now,
			LastError:           errMsg,
			ConsecutiveFailures: failures,
		}
		if !lastSuccess.IsZero() {
			ts := lastSuccess
			health.LastSuccessAt = &ts
		}
		return health
	}

	c.mu.Lock()
	needProbe := !c.probeInProgress &&
		(c.lastCheckedAt.IsZero() || time.Since(c.lastCheckedAt) >= healthProbeCacheTTL)
	if needProbe {
		c.probeInProgress = true
	}
	c.mu.Unlock()

	if needProbe {
		version, err := probeVersion(ctx, c.path, c.opts.WorkRoot)
		c.mu.Lock()
		c.probeInProgress = false
		if ctx.Err() == nil {
			c.lastCheckedAt = time.Now().UTC()
			c.probeOK = err == nil
			if err != nil {
				c.lastError = err.Error()
			} else {
				c.version = version
				if c.consecutiveFailures == 0 {
					c.lastError = ""
				}
			}
		}
		c.mu.Unlock()
	}

	c.mu.Lock()
	pool := c.pool
	opts := normalizeOptions(c.opts)
	health := preview.ConverterHealth{
		Available:           c.probeOK,
		Path:                c.path,
		Version:             c.version,
		LastError:           c.lastError,
		ConsecutiveFailures: c.consecutiveFailures,
		PoolCapacity:        opts.Concurrency,
		KeepAliveSeconds:    int64(opts.KeepAlive / time.Second),
	}
	if !c.lastCheckedAt.IsZero() {
		ts := c.lastCheckedAt
		health.LastCheckedAt = &ts
	}
	if !c.lastSuccessAt.IsZero() {
		ts := c.lastSuccessAt
		health.LastSuccessAt = &ts
	}
	c.mu.Unlock()
	if pool != nil {
		ps := pool.stats()
		health.PoolCapacity = ps.Capacity
		health.PoolActive = ps.Active
		health.WarmSlots = ps.WarmSlots
		health.ActiveDaemons = ps.ActiveDaemons
		health.KeepAliveSeconds = ps.KeepAliveSeconds
		health.TotalConversions = ps.TotalConversions
		health.SlotRecycles = ps.SlotRecycles
	}
	return health
}

func probeVersion(ctx context.Context, path, workRoot string) (string, error) {
	profile, err := os.MkdirTemp(workRoot, "file-preview-lo-probe-")
	if err != nil {
		return "", fmt.Errorf("create LibreOffice probe profile: %w", err)
	}
	defer os.RemoveAll(profile)
	probeCtx, cancel := context.WithTimeout(ctx, versionProbeTimeout)
	defer cancel()

	cmd := exec.CommandContext(probeCtx, path,
		"-env:UserInstallation="+fileURLFromPath(profile), "--headless", "--version")
	configureCancellation(cmd)
	out, err := cmd.CombinedOutput()
	detail := strings.TrimSpace(string(out))
	if probeCtx.Err() != nil {
		return "", fmt.Errorf("LibreOffice version probe at %s: %w", path, probeCtx.Err())
	}
	if err != nil {
		if detail != "" {
			return "", fmt.Errorf("cannot start LibreOffice at %s: %w (%s)", path, err, detail)
		}
		return "", fmt.Errorf("cannot start LibreOffice at %s: %w", path, err)
	}
	if firstLine, _, ok := strings.Cut(detail, "\n"); ok {
		detail = strings.TrimSpace(firstLine)
	}
	if detail == "" {
		return "", fmt.Errorf("LibreOffice version probe at %s returned no version", path)
	}
	return detail, nil
}

var errNotFound = errors.New("LibreOffice not found; place bundled libreoffice/ next to the binary, install LibreOffice, or set PREVIEW_SOFFICE_PATH")

func New(ctx context.Context, packaged bool) (*Client, error) {
	return NewWithOptions(ctx, packaged, Options{})
}

func NewWithOptions(ctx context.Context, packaged bool, opts Options) (*Client, error) {
	opts = normalizeOptions(opts)
	path, err := findExecutable(packaged)
	if packaged && runtime.GOOS == "linux" && errors.Is(err, errNotFound) {
		if err := installOnLinux(ctx); err != nil {
			return &Client{opts: opts}, err
		}
		path, err = findExecutable(packaged)
	}
	if err == nil {
		path, err = filepath.Abs(path)
	}
	if err != nil {
		return &Client{opts: opts}, err
	}
	client := &Client{path: path, opts: opts}
	if packaged {
		version, err := probeVersion(ctx, path, opts.WorkRoot)
		if err != nil {
			return &Client{opts: opts}, err
		}
		client.version = version
		client.probeOK = true
		client.lastCheckedAt = time.Now().UTC()
	}
	if _, err := client.ensurePool(); err != nil {
		return &Client{opts: opts}, err
	}
	return client, nil
}

func findExecutable(packaged bool) (string, error) {
	if configured := strings.TrimSpace(os.Getenv("PREVIEW_SOFFICE_PATH")); configured != "" {
		path, err := exec.LookPath(configured)
		if err != nil {
			return "", fmt.Errorf("invalid PREVIEW_SOFFICE_PATH: %w", err)
		}
		return path, nil
	}

	var bundledRoot string
	if executable, err := os.Executable(); err == nil {
		bundledRoot = filepath.Join(filepath.Dir(executable), "libreoffice")
	}
	devRoot := filepath.Join(".libreoffice", runtime.GOOS+"-"+runtime.GOARCH)
	candidates := candidateExecutables(runtime.GOOS, packaged, bundledRoot, devRoot)
	for _, candidate := range candidates {
		if path, err := exec.LookPath(candidate); err == nil {
			return path, nil
		}
	}
	return "", errNotFound
}

func candidateExecutables(goos string, packaged bool, bundledRoot, devRoot string) []string {
	var candidates []string
	appendForRoot := func(root string) {
		if root == "" {
			return
		}
		switch goos {
		case "windows":
			candidates = append(candidates, windowsEntries(root)...)
		case "darwin":
			candidates = append(candidates, macEntries(root)...)
		case "linux":
			candidates = append(candidates, linuxEntries(root)...)
		}
	}

	// 1. Always prefer the offline runtime bundled alongside the executable.
	appendForRoot(bundledRoot)
	// 2. In source/dev runs, also look under .libreoffice/<os>-<arch>/.
	if !packaged {
		appendForRoot(devRoot)
	}
	// 3. Fall back to system-installed LibreOffice locations and PATH.
	switch goos {
	case "darwin":
		candidates = append(candidates, macEntry("/Applications"))
		if home, err := os.UserHomeDir(); err == nil {
			candidates = append(candidates, macEntry(filepath.Join(home, "Applications")))
		}
	case "linux":
		candidates = append(candidates, "/usr/bin/soffice", "/usr/bin/libreoffice",
			"/usr/lib/libreoffice/program/soffice", "/usr/lib64/libreoffice/program/soffice")
		standalone, _ := filepath.Glob("/opt/libreoffice*/program/soffice")
		candidates = append(candidates, standalone...)
	case "windows":
		for _, envVar := range []string{"ProgramFiles", "ProgramFiles(x86)"} {
			if programFiles := os.Getenv(envVar); programFiles != "" {
				candidates = append(candidates, windowsEntries(filepath.Join(programFiles, "LibreOffice"))...)
			}
		}
		candidates = append(candidates, "soffice.com")
	}
	candidates = append(candidates, "soffice", "libreoffice")
	return candidates
}

func macEntry(root string) string {
	return filepath.Join(root, "LibreOffice.app", "Contents", "MacOS", "soffice")
}

func macEntries(root string) []string {
	return []string{
		macEntry(root),
		filepath.Join(root, "Contents", "MacOS", "soffice"),
	}
}

func linuxEntries(root string) []string {
	entries := []string{
		filepath.Join(root, "program", "soffice"),
		filepath.Join(root, "usr", "lib", "libreoffice", "program", "soffice"),
		filepath.Join(root, "usr", "lib64", "libreoffice", "program", "soffice"),
	}
	if globbed, err := filepath.Glob(filepath.Join(root, "opt", "libreoffice*", "program", "soffice")); err == nil {
		entries = append(entries, globbed...)
	}
	entries = append(entries, filepath.Join(root, "AppRun"))
	return entries
}

func windowsEntries(root string) []string {
	return []string{
		filepath.Join(root, "App", "libreoffice", "program", "soffice.com"),
		filepath.Join(root, "program", "soffice.com"),
	}
}

func (c *Client) Convert(ctx context.Context, input *os.File, ext string, output io.Writer, maxBytes int64) (int64, error) {
	return c.convertTo(ctx, input, ext, "pdf", output, maxBytes)
}

func (c *Client) ConvertToXLSX(ctx context.Context, input *os.File, ext string, output io.Writer, maxBytes int64) (int64, error) {
	return c.convertTo(ctx, input, ext, "xlsx", output, maxBytes)
}

func (c *Client) convertTo(ctx context.Context, input *os.File, ext, targetFormat string, output io.Writer, maxBytes int64) (int64, error) {
	if c == nil || c.path == "" {
		return 0, preview.ErrConverterUnavailable
	}
	pool, err := c.ensurePool()
	if err != nil {
		return 0, err
	}
	written, err := pool.convert(ctx, input, ext, targetFormat, output, maxBytes)
	if err != nil {
		if ctx.Err() == nil {
			c.recordConversionFailure(err)
		}
		return written, err
	}
	c.recordConversionSuccess()
	return written, nil
}

func (c *Client) recordConversionSuccess() {
	c.mu.Lock()
	c.lastSuccessAt = time.Now().UTC()
	c.lastError = ""
	c.consecutiveFailures = 0
	c.probeOK = true
	c.mu.Unlock()
}

func (c *Client) recordConversionFailure(err error) {
	c.mu.Lock()
	c.lastError = err.Error()
	c.consecutiveFailures++
	c.mu.Unlock()
}

const profileSettings = `<?xml version="1.0" encoding="UTF-8"?>
<oor:items xmlns:oor="http://openoffice.org/2001/registry">
  <item oor:path="/org.openoffice.Office.Common/Security/Scripting">
    <prop oor:name="DisableMacrosExecution" oor:op="fuse"><value>true</value></prop>
    <prop oor:name="DisableActiveContent" oor:op="fuse"><value>true</value></prop>
  </item>
</oor:items>`
