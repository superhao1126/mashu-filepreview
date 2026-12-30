package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const logTimestampLayout = "2006/01/02 15:04:05"

func configureTerminalLogging() {
	isTTY := terminalSupportsColor(os.Stderr.Fd())
	slog.SetDefault(slog.New(newTextLogHandlerWithLayout(
		os.Stderr,
		shouldColorizeStderr(),
		isTTY,
		slog.LevelInfo,
	)))
}

func configureServiceLogging(levelName, format, logDir string, maxSizeMB, maxBackups int) (filePath string, closeFn func(), err error) {
	level := parseSlogLevel(levelName)
	var fileWriter *rotatingFileWriter
	if logDir != "" {
		fileWriter, err = newRotatingFileWriter(logDir, "preview.log", int64(maxSizeMB)<<20, maxBackups)
		if err != nil {
			return "", func() {}, err
		}
		filePath = fileWriter.path
	}

	isTTY := terminalSupportsColor(os.Stderr.Fd())
	var handlers []slog.Handler
	switch format {
	case "json":
		opts := &slog.HandlerOptions{Level: level}
		if isTTY {
			// Interactive terminals render aligned multi-line key/value pairs for readability,
			// while log files and piped/container stderr keep strict single-line NDJSON.
			handlers = append(handlers, newTextLogHandlerWithLayout(os.Stderr, shouldColorizeStderr(), true, level))
		} else {
			handlers = append(handlers, slog.NewJSONHandler(os.Stderr, opts))
		}
		if fileWriter != nil {
			handlers = append(handlers, slog.NewJSONHandler(fileWriter, opts))
		}
	default:
		handlers = append(handlers, newTextLogHandlerWithLayout(os.Stderr, shouldColorizeStderr(), isTTY, level))
		if fileWriter != nil {
			handlers = append(handlers, newTextLogHandler(fileWriter, false, level))
		}
	}

	if len(handlers) == 1 {
		slog.SetDefault(slog.New(handlers[0]))
	} else {
		slog.SetDefault(slog.New(multiLogHandler(handlers)))
	}
	// Route legacy standard log calls (e.g. http.Server.ErrorLog) through slog too.
	log.SetFlags(0)
	log.SetOutput(slogStdLogWriter{})

	closeFn = func() {
		if fileWriter != nil {
			_ = fileWriter.Close()
		}
	}
	return filePath, closeFn, nil
}

func parseSlogLevel(name string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func shouldColorizeStderr() bool {
	return os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb" && terminalSupportsColor(os.Stderr.Fd())
}

type slogStdLogWriter struct{}

func (slogStdLogWriter) Write(p []byte) (int, error) {
	msg := strings.TrimSpace(string(p))
	if msg != "" {
		slog.Warn(msg)
	}
	return len(p), nil
}

type multiLogHandler []slog.Handler

func (m multiLogHandler) Enabled(ctx context.Context, level slog.Level) bool {
	for _, h := range m {
		if h.Enabled(ctx, level) {
			return true
		}
	}
	return false
}

func (m multiLogHandler) Handle(ctx context.Context, r slog.Record) error {
	var firstErr error
	for _, h := range m {
		if h.Enabled(ctx, r.Level) {
			if err := h.Handle(ctx, r.Clone()); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func (m multiLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	out := make(multiLogHandler, len(m))
	for i, h := range m {
		out[i] = h.WithAttrs(attrs)
	}
	return out
}

func (m multiLogHandler) WithGroup(name string) slog.Handler {
	out := make(multiLogHandler, len(m))
	for i, h := range m {
		out[i] = h.WithGroup(name)
	}
	return out
}

// textLogHandler renders either compact single-line logs (for files/non-TTY)
// or readable aligned multi-line logs (one key = value per line for interactive terminals).
type textLogHandler struct {
	mu        *sync.Mutex
	out       io.Writer
	color     bool
	multiline bool
	level     slog.Level
	attrs     []slog.Attr
	groups    []string
}

func newTextLogHandler(out io.Writer, color bool, level slog.Level) *textLogHandler {
	return newTextLogHandlerWithLayout(out, color, false, level)
}

func newTextLogHandlerWithLayout(out io.Writer, color, multiline bool, level slog.Level) *textLogHandler {
	return &textLogHandler{mu: &sync.Mutex{}, out: out, color: color, multiline: multiline, level: level}
}

func (h *textLogHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.level
}

type logKV struct {
	key string
	val string
}

func collectLogAttrs(out *[]logKV, prefix string, a slog.Attr) {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return
	}
	if a.Value.Kind() == slog.KindGroup {
		subPrefix := a.Key
		if prefix != "" && subPrefix != "" {
			subPrefix = prefix + "." + subPrefix
		} else if prefix != "" {
			subPrefix = prefix
		}
		for _, sub := range a.Value.Group() {
			collectLogAttrs(out, subPrefix, sub)
		}
		return
	}
	key := a.Key
	if prefix != "" {
		key = prefix + "." + key
	}
	*out = append(*out, logKV{key: key, val: a.Value.String()})
}

func (h *textLogHandler) Handle(_ context.Context, r slog.Record) error {
	ts := r.Time
	if ts.IsZero() {
		ts = time.Now()
	}

	prefix := strings.Join(h.groups, ".")
	var kvs []logKV
	for _, a := range h.attrs {
		collectLogAttrs(&kvs, prefix, a)
	}
	r.Attrs(func(a slog.Attr) bool {
		collectLogAttrs(&kvs, prefix, a)
		return true
	})

	var line bytes.Buffer
	line.WriteString(ts.Format(logTimestampLayout))
	line.WriteByte(' ')

	if h.multiline {
		header := r.Level.String() + " " + r.Message
		if h.color {
			if c := ansiColorFor(r.Level, r.Message); c != "" {
				line.WriteString(c)
				line.WriteString(header)
				line.WriteString("\x1b[0m\n")
			} else {
				line.WriteString(header)
				line.WriteByte('\n')
			}
		} else {
			line.WriteString(header)
			line.WriteByte('\n')
		}
		maxKeyLen := 0
		for _, kv := range kvs {
			if len(kv.key) > maxKeyLen {
				maxKeyLen = len(kv.key)
			}
		}
		for _, kv := range kvs {
			val := kv.val
			if needsQuoting(val) {
				val = strconv.Quote(val)
			}
			line.WriteString("  ")
			if h.color {
				line.WriteString("\x1b[2m")
				line.WriteString(kv.key)
				for i := len(kv.key); i < maxKeyLen; i++ {
					line.WriteByte(' ')
				}
				line.WriteString(" =\x1b[0m ")
			} else {
				line.WriteString(kv.key)
				for i := len(kv.key); i < maxKeyLen; i++ {
					line.WriteByte(' ')
				}
				line.WriteString(" = ")
			}
			line.WriteString(val)
			line.WriteByte('\n')
		}
	} else {
		var body bytes.Buffer
		body.WriteString(r.Level.String())
		body.WriteByte(' ')
		body.WriteString(r.Message)
		for _, kv := range kvs {
			body.WriteByte(' ')
			body.WriteString(kv.key)
			body.WriteByte('=')
			if needsQuoting(kv.val) {
				body.WriteString(strconv.Quote(kv.val))
			} else {
				body.WriteString(kv.val)
			}
		}
		if h.color {
			if c := ansiColorFor(r.Level, r.Message); c != "" {
				line.WriteString(c)
				line.Write(body.Bytes())
				line.WriteString("\x1b[0m\n")
			} else {
				line.Write(body.Bytes())
				line.WriteByte('\n')
			}
		} else {
			line.Write(body.Bytes())
			line.WriteByte('\n')
		}
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := h.out.Write(line.Bytes())
	return err
}

func (h *textLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	merged := make([]slog.Attr, len(h.attrs), len(h.attrs)+len(attrs))
	copy(merged, h.attrs)
	merged = append(merged, attrs...)
	return &textLogHandler{mu: h.mu, out: h.out, color: h.color, multiline: h.multiline, level: h.level, attrs: merged, groups: h.groups}
}

func (h *textLogHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	groups := make([]string, len(h.groups), len(h.groups)+1)
	copy(groups, h.groups)
	groups = append(groups, name)
	return &textLogHandler{mu: h.mu, out: h.out, color: h.color, multiline: h.multiline, level: h.level, attrs: h.attrs, groups: groups}
}

func needsQuoting(s string) bool {
	if s == "" {
		return true
	}
	for _, r := range s {
		if r <= ' ' || r == '"' || r == '=' || r == 0x7f {
			return true
		}
	}
	return false
}

func ansiColorFor(level slog.Level, message string) string {
	switch {
	case level >= slog.LevelError:
		return "\x1b[1;31m"
	case level >= slog.LevelWarn:
		return "\x1b[33m"
	case level < slog.LevelInfo:
		return "\x1b[2m"
	case message == "接口凭证已加载" || message == "预览就绪":
		return "\x1b[32m"
	case message == "预览服务已启动" || message == "preview service listening":
		return "\x1b[36m"
	default:
		return ""
	}
}

// rotatingFileWriter writes logs to <dir>/<filename> and rotates on daily
// rollover or when the active file reaches maxBytes, retaining up to maxBackups.
type rotatingFileWriter struct {
	mu         sync.Mutex
	dir        string
	filename   string
	path       string
	stem       string
	ext        string
	maxBytes   int64
	maxBackups int
	now        func() time.Time

	file       *os.File
	size       int64
	currentDay string
}

func newRotatingFileWriter(dir, filename string, maxBytes int64, maxBackups int) (*rotatingFileWriter, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("create log directory %s: %w", dir, err)
	}
	ext := filepath.Ext(filename)
	stem := strings.TrimSuffix(filename, ext)
	w := &rotatingFileWriter{
		dir:        dir,
		filename:   filename,
		path:       filepath.Join(dir, filename),
		stem:       stem,
		ext:        ext,
		maxBytes:   maxBytes,
		maxBackups: maxBackups,
		now:        time.Now,
	}
	if err := w.openActive(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *rotatingFileWriter) openActive() error {
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	w.file = f
	w.size = info.Size()
	if info.Size() > 0 {
		w.currentDay = info.ModTime().In(w.now().Location()).Format("2006-01-02")
	} else {
		w.currentDay = w.now().Format("2006-01-02")
	}
	return nil
}

func (w *rotatingFileWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.file == nil {
		if err := w.openActive(); err != nil {
			return 0, err
		}
	}
	now := w.now()
	day := now.Format("2006-01-02")
	needRotate := (w.size > 0 && day != w.currentDay) ||
		(w.maxBytes > 0 && w.size > 0 && w.size+int64(len(p)) > w.maxBytes)
	if needRotate {
		if err := w.rotateLocked(now); err != nil {
			return 0, err
		}
	}
	n, err := w.file.Write(p)
	w.size += int64(n)
	return n, err
}

func (w *rotatingFileWriter) rotateLocked(now time.Time) error {
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
	backupBase := fmt.Sprintf("%s-%s", w.stem, now.Format("2006-01-02-150405"))
	backupPath := filepath.Join(w.dir, backupBase+w.ext)
	for seq := 1; ; seq++ {
		if _, err := os.Stat(backupPath); os.IsNotExist(err) {
			break
		}
		backupPath = filepath.Join(w.dir, fmt.Sprintf("%s-%d%s", backupBase, seq, w.ext))
	}
	if err := os.Rename(w.path, backupPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := w.openActive(); err != nil {
		return err
	}
	w.currentDay = now.Format("2006-01-02")
	w.pruneBackupsLocked()
	return nil
}

func (w *rotatingFileWriter) pruneBackupsLocked() {
	if w.maxBackups <= 0 {
		return
	}
	entries, err := os.ReadDir(w.dir)
	if err != nil {
		return
	}
	prefix := w.stem + "-"
	var backups []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, prefix) && strings.HasSuffix(name, w.ext) {
			backups = append(backups, name)
		}
	}
	if len(backups) <= w.maxBackups {
		return
	}
	sort.Strings(backups)
	for _, old := range backups[:len(backups)-w.maxBackups] {
		_ = os.Remove(filepath.Join(w.dir, old))
	}
}

func (w *rotatingFileWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}
