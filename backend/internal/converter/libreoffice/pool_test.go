package libreoffice

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func writeStubSoffice(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell stub test is Unix-specific")
	}
	script := filepath.Join(t.TempDir(), "soffice")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nset -eu\n"+body+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return script
}

func writeTempInput(t *testing.T, content string) *os.File {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "input-*.rtf")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if _, err := f.Seek(0, 0); err != nil {
		f.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestSlotPoolParallelReuseAndRecycle(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "calls.log")
	script := writeStubSoffice(t, fmt.Sprintf(`
case "$*" in
  *"--version"*)
    echo "LibreOffice 25.8.0.0 stub"
    exit 0
    ;;
esac
profile=""
outdir=""
fmt=""
src=""
while [ $# -gt 0 ]; do
  case "$1" in
    -env:UserInstallation=*) profile="${1#-env:UserInstallation=}" ;;
    --convert-to) fmt="$2"; shift ;;
    --outdir) outdir="$2"; shift ;;
    -*) ;;
    *) src="$1" ;;
  esac
  shift
done
printf '%%s|%%s|%%s\n' "$profile" "${XDG_CACHE_HOME:-}" "$fmt" >> %q
sleep 0.12
base="$(basename "$src")"
stem="${base%%.*}"
cat <<'EOF' > "$outdir/$stem.$fmt"
%%PDF-1.4
%%%%stub-ok
EOF
`, logFile))

	workRoot := t.TempDir()
	client := &Client{
		path: script,
		opts: Options{
			Concurrency:     3,
			MaxTasksPerSlot: 2,
			WorkRoot:        workRoot,
		},
	}
	defer client.Close()

	// Pre-initialize pool before sampling active count concurrently under -race.
	pool, err := client.ensurePool()
	if err != nil {
		t.Fatal(err)
	}
	const totalJobs = 6
	var wg sync.WaitGroup
	var errCount atomic.Int32
	var maxObservedActive atomic.Int64
	stopSample := make(chan struct{})
	go func() {
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopSample:
				return
			case <-ticker.C:
				cur := pool.active.Load()
				for {
					prev := maxObservedActive.Load()
					if cur <= prev || maxObservedActive.CompareAndSwap(prev, cur) {
						break
					}
				}
			}
		}
	}()
	for i := range totalJobs {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			in := writeTempInput(t, fmt.Sprintf("{\\rtf1 doc %d}", idx))
			var out bytes.Buffer
			n, err := client.Convert(context.Background(), in, "rtf", &out, 1<<20)
			if err != nil {
				t.Errorf("job %d convert error: %v", idx, err)
				errCount.Add(1)
				return
			}
			if n <= 0 || !bytes.HasPrefix(out.Bytes(), []byte("%PDF-1.4")) {
				t.Errorf("job %d unexpected output: %q", idx, out.String())
				errCount.Add(1)
			}
		}(i)
	}
	wg.Wait()
	close(stopSample)
	if errCount.Load() != 0 {
		t.Fatalf("parallel conversions had %d errors", errCount.Load())
	}
	if peak := maxObservedActive.Load(); peak < 2 || peak > 3 {
		t.Fatalf("expected peak concurrent active slots in [2, 3], got %d", peak)
	}

	rawLog, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawLog)), "\n")
	if len(lines) != totalJobs {
		t.Fatalf("expected %d invocations, got %d", totalJobs, len(lines))
	}
	profiles := map[string]int{}
	for _, line := range lines {
		parts := strings.Split(line, "|")
		if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] != "pdf" {
			t.Fatalf("unexpected invocation record: %q", line)
		}
		profiles[parts[0]]++
	}
	if len(profiles) != 3 {
		t.Fatalf("expected 3 isolated slot profiles reused, got %d: %v", len(profiles), profiles)
	}

	health := client.Health(context.Background())
	if health.PoolCapacity != 3 || health.TotalConversions != totalJobs {
		t.Fatalf("unexpected pool health stats: %+v", health)
	}
	// Each slot ran 2 tasks (== MaxTasksPerSlot), so slots should have been recycled.
	if health.SlotRecycles < 1 {
		t.Fatalf("expected at least 1 slot recycle when MaxTasksPerSlot=2, got %+v", health)
	}

	poolRoot := client.pool.rootDir
	if err := client.Close(); err != nil {
		t.Fatalf("close client: %v", err)
	}
	if _, err := os.Stat(poolRoot); !os.IsNotExist(err) {
		t.Fatalf("expected pool root %s removed on Close, stat err=%v", poolRoot, err)
	}
}

func TestSlotPoolRecoversAfterFailure(t *testing.T) {
	failFlag := filepath.Join(t.TempDir(), "fail-once")
	if err := os.WriteFile(failFlag, []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	script := writeStubSoffice(t, fmt.Sprintf(`
case "$*" in
  *"--version"*)
    echo "LibreOffice 25.8.0.0 stub"
    exit 0
    ;;
esac
if [ -f %q ]; then
  rm -f %q
  exit 1
fi
outdir=""
fmt=""
src=""
while [ $# -gt 0 ]; do
  case "$1" in
    --convert-to) fmt="$2"; shift ;;
    --outdir) outdir="$2"; shift ;;
    -*) ;;
    *) src="$1" ;;
  esac
  shift
done
base="$(basename "$src")"
stem="${base%%.*}"
cat <<'EOF' > "$outdir/$stem.$fmt"
%%PDF-1.4
recovered
EOF
`, failFlag, failFlag))

	client := &Client{
		path: script,
		opts: Options{Concurrency: 1, WorkRoot: t.TempDir()},
	}
	defer client.Close()

	in1 := writeTempInput(t, "{\\rtf1 fail}")
	var out1 bytes.Buffer
	if _, err := client.Convert(context.Background(), in1, "rtf", &out1, 1<<20); err == nil {
		t.Fatal("expected first conversion to fail")
	}
	h1 := client.Health(context.Background())
	if h1.ConsecutiveFailures != 1 || h1.SlotRecycles != 1 {
		t.Fatalf("expected 1 failure and 1 slot recycle, got %+v", h1)
	}

	in2 := writeTempInput(t, "{\\rtf1 recover}")
	var out2 bytes.Buffer
	if _, err := client.Convert(context.Background(), in2, "rtf", &out2, 1<<20); err != nil {
		t.Fatalf("expected second conversion to succeed after slot recycle: %v", err)
	}
	h2 := client.Health(context.Background())
	if h2.ConsecutiveFailures != 0 || h2.WarmSlots != 1 || h2.TotalConversions != 1 {
		t.Fatalf("unexpected health after recovery: %+v", h2)
	}
}

func TestSlotPoolKeepAliveDaemonLifecycle(t *testing.T) {
	script := writeStubSoffice(t, `
case "$*" in
  *"--version"*)
    echo "LibreOffice 25.8.0.0 stub"
    exit 0
    ;;
  *"--accept="*)
    profile=""
    for arg in "$@"; do
      case "$arg" in
        -env:UserInstallation=file://*) profile="${arg#-env:UserInstallation=file://}" ;;
      esac
    done
    if [ -n "$profile" ]; then
      touch "$profile/.lock"
    fi
    sleep 30
    exit 0
    ;;
esac
outdir=""
fmt=""
src=""
while [ $# -gt 0 ]; do
  case "$1" in
    --convert-to) fmt="$2"; shift ;;
    --outdir) outdir="$2"; shift ;;
    -*) ;;
    *) src="$1" ;;
  esac
  shift
done
base="$(basename "$src")"
stem="${base%%.*}"
cat <<'EOF' > "$outdir/$stem.$fmt"
%PDF-1.4
daemon-ok
EOF
`)

	client := &Client{
		path: script,
		opts: Options{
			Concurrency: 1,
			KeepAlive:   400 * time.Millisecond,
			WorkRoot:    t.TempDir(),
		},
	}
	defer client.Close()

	in := writeTempInput(t, "{\\rtf1 daemon}")
	var out bytes.Buffer
	if _, err := client.Convert(context.Background(), in, "rtf", &out, 1<<20); err != nil {
		t.Fatalf("convert with keep-alive daemon failed: %v", err)
	}

	hActive := client.Health(context.Background())
	if hActive.ActiveDaemons != 1 {
		t.Fatalf("expected 1 active keep-alive daemon right after conversion, got %+v", hActive)
	}

	// Wait for idle timeout to recycle the keep-alive daemon automatically.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if client.Health(context.Background()).ActiveDaemons == 0 {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("expected keep-alive daemon to stop after idle timeout, health=%+v", client.Health(context.Background()))
}

func TestRealLibreOfficeParallelConversion(t *testing.T) {
	if os.Getenv("PREVIEW_SOFFICE_PATH") == "" {
		repoDevRoot := filepath.Join("..", "..", "..", "..", ".libreoffice", runtime.GOOS+"-"+runtime.GOARCH)
		for _, candidate := range candidateExecutables(runtime.GOOS, false, "", repoDevRoot) {
			if _, err := os.Stat(candidate); err == nil {
				t.Setenv("PREVIEW_SOFFICE_PATH", candidate)
				break
			}
		}
	}
	client, err := NewWithOptions(context.Background(), false, Options{Concurrency: 2, WorkRoot: t.TempDir()})
	if err != nil || client.Path() == "" {
		t.Skip("LibreOffice not available in this test environment")
	}
	defer client.Close()

	sampleDoc := filepath.Join("..", "..", "preview", "testdata", "legacy", "sample.doc")
	if _, err := os.Stat(sampleDoc); err != nil {
		t.Skipf("sample.doc not found: %v", err)
	}

	const jobs = 4
	var wg sync.WaitGroup
	var errCount atomic.Int32
	start := time.Now()
	for i := range jobs {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			f, err := os.Open(sampleDoc)
			if err != nil {
				t.Errorf("open sample.doc: %v", err)
				errCount.Add(1)
				return
			}
			defer f.Close()
			var out bytes.Buffer
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			n, err := client.Convert(ctx, f, "doc", &out, 20<<20)
			if err != nil {
				t.Errorf("real conversion %d failed: %v", idx, err)
				errCount.Add(1)
				return
			}
			if n < 100 || !bytes.HasPrefix(out.Bytes(), []byte("%PDF-")) {
				t.Errorf("real conversion %d invalid PDF output (len=%d)", idx, n)
				errCount.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if errCount.Load() != 0 {
		t.Fatalf("real LibreOffice parallel conversions had %d errors", errCount.Load())
	}
	h := client.Health(context.Background())
	t.Logf("real LibreOffice 4 parallel docs (2 slots) finished in %v (warm=%d, total=%d)",
		time.Since(start), h.WarmSlots, h.TotalConversions)
	if h.TotalConversions != jobs || h.WarmSlots < 1 {
		t.Fatalf("unexpected real pool health: %+v", h)
	}
}
