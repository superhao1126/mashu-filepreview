package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTextLogHandlerFormattingAndColor(t *testing.T) {
	var plain, colored bytes.Buffer
	plainLogger := slog.New(newTextLogHandler(&plain, false, slog.LevelInfo))
	colorLogger := slog.New(newTextLogHandler(&colored, true, slog.LevelInfo))

	plainLogger.Debug("hidden debug", "k", "v")
	plainLogger.Info("预览就绪", "id", "abc", "name", "合同 2026.pdf", "elapsed_ms", 42)
	colorLogger.Info("预览就绪", "id", "abc")
	colorLogger.Warn("预览处理失败", "code", "invalid_input")

	gotPlain := plain.String()
	if strings.Contains(gotPlain, "hidden debug") {
		t.Fatalf("debug message leaked at info level: %q", gotPlain)
	}
	if !strings.Contains(gotPlain, `INFO 预览就绪 id=abc name="合同 2026.pdf" elapsed_ms=42`) {
		t.Fatalf("unexpected plain log line: %q", gotPlain)
	}
	if strings.Contains(gotPlain, "\x1b[") {
		t.Fatalf("plain log contained ANSI escape codes: %q", gotPlain)
	}
	gotColor := colored.String()
	if !strings.Contains(gotColor, "\x1b[32mINFO 预览就绪 id=abc\x1b[0m") ||
		!strings.Contains(gotColor, "\x1b[33mWARN 预览处理失败 code=invalid_input\x1b[0m") {
		t.Fatalf("unexpected colored output: %q", gotColor)
	}

	var multi bytes.Buffer
	multiLogger := slog.New(newTextLogHandlerWithLayout(&multi, false, true, slog.LevelInfo))
	multiLogger.Info("预览服务已启动", "address", "127.0.0.1:7788", "cad_dwg_engine", "dwg2dxf")
	gotMulti := multi.String()
	if !strings.Contains(gotMulti, "INFO 预览服务已启动\n") ||
		!strings.Contains(gotMulti, "  address        = 127.0.0.1:7788\n") ||
		!strings.Contains(gotMulti, "  cad_dwg_engine = dwg2dxf\n") {
		t.Fatalf("unexpected multiline terminal log output:\n%s", gotMulti)
	}
}

func TestRotatingFileWriterRolloverAndPrune(t *testing.T) {
	dir := t.TempDir()
	w, err := newRotatingFileWriter(dir, "preview.log", 64, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	clock := time.Date(2026, 11, 26, 10, 0, 0, 0, time.Local)
	w.now = func() time.Time { return clock }
	w.currentDay = clock.Format("2006-01-02")

	// Trigger multiple size rotations and verify only 2 backups are retained.
	payload := []byte(strings.Repeat("a", 40) + "\n")
	for i := range 5 {
		clock = clock.Add(time.Second)
		if _, err := w.Write(payload); err != nil {
			t.Fatalf("write %d failed: %v", i, err)
		}
	}
	// Trigger a daily rollover even when under size limit.
	clock = clock.Add(24 * time.Hour)
	if _, err := w.Write([]byte("next day\n")); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var backups int
	for _, e := range entries {
		if e.Name() != "preview.log" && strings.HasPrefix(e.Name(), "preview-") && strings.HasSuffix(e.Name(), ".log") {
			backups++
		}
	}
	if backups != 2 {
		t.Fatalf("expected 2 retained backups, got %d (%v)", backups, entries)
	}
	active, err := os.ReadFile(filepath.Join(dir, "preview.log"))
	if err != nil || string(active) != "next day\n" {
		t.Fatalf("unexpected active log contents: %q (%v)", active, err)
	}

	// Verify concurrent writes are race-free.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 10 {
				_, _ = w.Write([]byte("concurrent line\n"))
			}
		})
	}
	wg.Wait()
}

func TestConfigureServiceLoggingFileAndJSON(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })

	textDir := t.TempDir()
	path, closeFn, err := configureServiceLogging("info", "text", textDir, 10, 5)
	if err != nil {
		t.Fatal(err)
	}
	slog.Info("预览就绪", "id", "job1", "elapsed_ms", 15)
	closeFn()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "INFO 预览就绪 id=job1 elapsed_ms=15") || strings.Contains(string(raw), "\x1b[") {
		t.Fatalf("unexpected text log file content: %q", raw)
	}

	jsonDir := t.TempDir()
	jsonPath, closeJSON, err := configureServiceLogging("debug", "json", jsonDir, 10, 5)
	if err != nil {
		t.Fatal(err)
	}
	slog.Debug("查询预览状态", "id", "job2")
	closeJSON()
	jsonRaw, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatal(err)
	}
	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(jsonRaw), &entry); err != nil {
		t.Fatalf("invalid json log line %q: %v", jsonRaw, err)
	}
	if entry["msg"] != "查询预览状态" || entry["id"] != "job2" {
		t.Fatalf("unexpected json log entry: %+v", entry)
	}
}
