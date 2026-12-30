package preview

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func makeFakeLinearizedPDF(totalSize int) []byte {
	prefix := fmt.Sprintf("%%PDF-1.7\n1 0 obj<</Linearized 1/L %d/O 2/E 1024/N 1/T 512>>endobj\n", totalSize)
	if len(prefix) > totalSize {
		totalSize = len(prefix)
		prefix = fmt.Sprintf("%%PDF-1.7\n1 0 obj<</Linearized 1/L %d/O 2/E 1024/N 1/T 512>>endobj\n", totalSize)
	}
	buf := make([]byte, totalSize)
	copy(buf, prefix)
	return buf
}

func TestIsLinearizedPDF(t *testing.T) {
	valid := makeFakeLinearizedPDF(4096)
	if !isLinearizedPDF(bytes.NewReader(valid), int64(len(valid))) {
		t.Fatal("expected valid linearized header to be detected")
	}

	// Stale /Linearized dictionary with mismatched /L (e.g. rewritten PDF) must not pass.
	stale := makeFakeLinearizedPDF(4096)
	stale = append(stale, []byte("extra")...)
	if isLinearizedPDF(bytes.NewReader(stale), int64(len(stale))) {
		t.Fatal("expected mismatched /L length to be rejected")
	}

	// /Linearized appearing beyond the first 1024 bytes is invalid per Annex F.
	late := make([]byte, 4096)
	copy(late, "%PDF-1.5\n")
	copy(late[2048:], fmt.Sprintf("<</Linearized 1/L %d>>", len(late)))
	if isLinearizedPDF(bytes.NewReader(late), int64(len(late))) {
		t.Fatal("expected /Linearized after 1024 bytes to be rejected")
	}
}

func TestMaybeLinearizePDFWithMockQPDF(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script mock qpdf test runs on Unix")
	}
	dir := t.TempDir()

	writeMockQPDF := func(name string, exitCode int, writeLinearized bool) string {
		scriptPath := filepath.Join(dir, name)
		var body string
		if writeLinearized {
			body = fmt.Sprintf(`#!/bin/sh
out="$4"
python3 - "$out" <<'PY'
import sys
p = sys.argv[1]
sz = 600000
hdr = f"%%PDF-1.7\n1 0 obj<</Linearized 1/L {sz}/O 2/E 1024/N 1/T 512>>endobj\n".encode()
with open(p, "wb") as f:
    f.write(hdr + b" " * (sz - len(hdr)))
PY
exit %d
`, exitCode)
		} else {
			body = fmt.Sprintf("#!/bin/sh\necho 'corrupt pdf' >&2\nexit %d\n", exitCode)
		}
		if err := os.WriteFile(scriptPath, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		return scriptPath
	}

	makeLargeNonLinearized := func(name string, sz int) *os.File {
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		data := make([]byte, sz)
		copy(data, "%PDF-1.5\n1 0 obj<<>>endobj\n")
		if _, err := f.Write(data); err != nil {
			t.Fatal(err)
		}
		return f
	}

	// 1. Small PDF (< 512 KiB) is skipped without invoking qpdf.
	small := makeLargeNonLinearized("small.pdf", 64*1024)
	defer small.Close()
	if newSize, ok, err := maybeLinearizePDFWithBinary(context.Background(), "/nonexistent/qpdf", small, 64*1024, 10<<20); err != nil || ok || newSize != 64*1024 {
		t.Fatalf("small PDF should skip: size=%d ok=%v err=%v", newSize, ok, err)
	}

	// 2. Exit 0 rewrites large non-linearized PDF in place.
	mockOK := writeMockQPDF("qpdf-ok", 0, true)
	large0 := makeLargeNonLinearized("large0.pdf", 550*1024)
	defer large0.Close()
	newSize, ok, err := maybeLinearizePDFWithBinary(context.Background(), mockOK, large0, 550*1024, 10<<20)
	if err != nil || !ok || newSize != 600000 {
		t.Fatalf("exit 0 linearization failed: size=%d ok=%v err=%v", newSize, ok, err)
	}
	if !isLinearizedPDF(large0, newSize) {
		t.Fatal("expected rewritten file to have valid linearized header")
	}

	// 3. Exit 3 (qpdf non-fatal warning) is also accepted when output is valid.
	mockWarn := writeMockQPDF("qpdf-warn", 3, true)
	large3 := makeLargeNonLinearized("large3.pdf", 550*1024)
	defer large3.Close()
	newSize, ok, err = maybeLinearizePDFWithBinary(context.Background(), mockWarn, large3, 550*1024, 10<<20)
	if err != nil || !ok || newSize != 600000 {
		t.Fatalf("exit 3 linearization failed: size=%d ok=%v err=%v", newSize, ok, err)
	}

	// 4. Exit 2 (hard error) degrades gracefully and preserves original PDF.
	mockFail := writeMockQPDF("qpdf-fail", 2, false)
	large2 := makeLargeNonLinearized("large2.pdf", 550*1024)
	defer large2.Close()
	newSize, ok, err = maybeLinearizePDFWithBinary(context.Background(), mockFail, large2, 550*1024, 10<<20)
	if err != nil || ok || newSize != 550*1024 {
		t.Fatalf("exit 2 should degrade gracefully: size=%d ok=%v err=%v", newSize, ok, err)
	}
}
