package preview

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// pdfLinearizeMinBytes skips external linearization for small PDFs that the
	// viewer already fetches in a single response.
	pdfLinearizeMinBytes int64 = 512 * 1024
	pdfLinearizeTimeout        = 30 * time.Second
)

var (
	qpdfDetectOnce sync.Once
	qpdfDetectPath string

	linearizedLengthRe = regexp.MustCompile(`/L\s+(\d+)`)
)

// detectQPDF resolves and health-checks an optional qpdf binary once per process.
// Missing or unhealthy qpdf is non-fatal: PDF preview falls back to the original file.
func detectQPDF() string {
	qpdfDetectOnce.Do(func() {
		qpdfDetectPath = findQPDF()
	})
	return qpdfDetectPath
}

func findQPDF() string {
	var candidates []string
	if envPath := strings.TrimSpace(os.Getenv("PREVIEW_QPDF_PATH")); envPath != "" {
		candidates = append(candidates, envPath)
	}
	exeName := "qpdf"
	if runtime.GOOS == "windows" {
		exeName = "qpdf.exe"
	}
	if exe, err := os.Executable(); err == nil {
		base := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(base, "qpdf", "bin", exeName),
			filepath.Join(base, "qpdf", exeName),
		)
	}
	if found, err := exec.LookPath(exeName); err == nil {
		candidates = append(candidates, found)
	}
	seen := make(map[string]struct{}, len(candidates))
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		if _, ok := seen[candidate]; ok {
			continue
		}
		seen[candidate] = struct{}{}
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err = exec.CommandContext(ctx, candidate, "--version").Run()
		cancel()
		if err == nil {
			slog.Info("已启用大 PDF 自动线性化加速", "qpdf", candidate)
			return candidate
		}
	}
	return ""
}

// isLinearizedPDF checks ISO 32000-1 Annex F linearization headers in the first
// 1024 bytes and verifies that /L matches the current file byte length.
func isLinearizedPDF(r io.ReaderAt, size int64) bool {
	if size <= 0 {
		return false
	}
	n := int64(1024)
	if size < n {
		n = size
	}
	buf := make([]byte, n)
	readN, err := r.ReadAt(buf, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	header := buf[:readN]
	if !bytes.HasPrefix(header, []byte("%PDF-")) || !bytes.Contains(header, []byte("/Linearized")) {
		return false
	}
	match := linearizedLengthRe.FindSubmatch(header)
	if len(match) != 2 {
		return false
	}
	declared, err := strconv.ParseInt(string(match[1]), 10, 64)
	return err == nil && declared == size
}

// maybeLinearizePDF rewrites large non-linearized PDFs into Fast Web View layout
// using qpdf when available. Failures to invoke qpdf degrade gracefully and keep
// the original validated PDF untouched.
func maybeLinearizePDF(ctx context.Context, out *os.File, size, maxArtifact int64) (int64, bool, error) {
	return maybeLinearizePDFWithBinary(ctx, detectQPDF(), out, size, maxArtifact)
}

func maybeLinearizePDFWithBinary(ctx context.Context, qpdfBin string, out *os.File, size, maxArtifact int64) (int64, bool, error) {
	if qpdfBin == "" || size < pdfLinearizeMinBytes {
		return size, false, nil
	}
	if isLinearizedPDF(out, size) {
		return size, false, nil
	}
	if err := out.Sync(); err != nil {
		return size, false, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(out.Name()), "linearize-*.pdf")
	if err != nil {
		slog.Debug("创建 PDF 线性化临时文件失败，跳过优化", "error", err)
		return size, false, nil
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tmpPath)

	runCtx, cancel := context.WithTimeout(ctx, pdfLinearizeTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, qpdfBin, "--linearize", "--", out.Name(), tmpPath)
	output, runErr := cmd.CombinedOutput()
	if runErr != nil {
		var exitErr *exec.ExitError
		// qpdf exits with code 3 when non-fatal PDF syntax warnings occurred but
		// the linearized output file was still written cleanly.
		if !errors.As(runErr, &exitErr) || exitErr.ExitCode() != 3 {
			slog.Debug("PDF 线性化未生效，保留原文件",
				"error", runErr, "output", strings.TrimSpace(string(output)))
			return size, false, nil
		}
	}

	linFile, err := os.Open(tmpPath)
	if err != nil {
		slog.Debug("读取线性化产物失败，保留原文件", "error", err)
		return size, false, nil
	}
	defer linFile.Close()

	info, err := linFile.Stat()
	if err != nil || info.Size() <= 0 || info.Size() > maxArtifact {
		slog.Debug("线性化产物大小异常，保留原文件", "orig_bytes", size, "new_bytes", func() int64 {
			if info != nil {
				return info.Size()
			}
			return 0
		}())
		return size, false, nil
	}
	if !isLinearizedPDF(linFile, info.Size()) {
		slog.Debug("线性化输出缺少有效头部，保留原文件")
		return size, false, nil
	}

	if _, err := out.Seek(0, io.SeekStart); err != nil {
		return size, false, err
	}
	if err := out.Truncate(0); err != nil {
		return size, false, err
	}
	written, err := io.Copy(out, linFile)
	if err != nil {
		return size, false, err
	}
	if written != info.Size() {
		return size, false, io.ErrShortWrite
	}
	if err := out.Sync(); err != nil {
		return size, false, err
	}
	return written, true, nil
}
