package pdfimage

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCandidatePDFToPPMOrder(t *testing.T) {
	win := candidatePDFToPPM("windows", `C:\app\poppler`, `.poppler\windows-amd64`)
	if len(win) < 7 {
		t.Fatalf("expected windows candidates, got %v", win)
	}
	if !strings.HasSuffix(filepath.ToSlash(win[0]), "poppler/Library/bin/pdftoppm.exe") {
		t.Fatalf("expected bundled Library/bin first, got %q", win[0])
	}
	if !strings.HasSuffix(filepath.ToSlash(win[1]), "poppler/bin/pdftoppm.exe") {
		t.Fatalf("expected bundled bin second, got %q", win[1])
	}

	lin := candidatePDFToPPM("linux", "/app/poppler", ".poppler/linux-amd64")
	if len(lin) < 7 {
		t.Fatalf("expected linux candidates, got %v", lin)
	}
	if filepath.ToSlash(lin[0]) != "/app/poppler/bin/pdftoppm" {
		t.Fatalf("expected bundled linux bin first, got %q", lin[0])
	}
	if lin[len(lin)-1] != "pdftoppm" {
		t.Fatalf("expected system PATH fallback last, got %q", lin[len(lin)-1])
	}
}

func TestBuildPopplerEnvInjectsBundledPaths(t *testing.T) {
	t.Setenv("POPPLER_DATADIR", "")
	t.Setenv("FONTCONFIG_FILE", "/custom/fonts.conf") // avoid touching system fontconfig in unit test

	root := filepath.Join(t.TempDir(), "poppler")
	binDir := filepath.Join(root, "bin")
	libDir := filepath.Join(root, "lib")
	shareDir := filepath.Join(root, "share", "poppler")
	for _, dir := range []string{binDir, libDir, shareDir} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	binPath := filepath.Join(binDir, "pdftoppm")
	if err := os.WriteFile(binPath, []byte("stub"), 0755); err != nil {
		t.Fatal(err)
	}

	env := buildPopplerEnv([]string{"PATH=/usr/bin", "LD_LIBRARY_PATH=/existing/lib", "DYLD_LIBRARY_PATH=/existing/lib"}, binPath, t.TempDir())
	envMap := make(map[string]string, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			envMap[k] = v
		}
	}
	if envMap["POPPLER_DATADIR"] != shareDir {
		t.Fatalf("expected POPPLER_DATADIR=%q, got %q", shareDir, envMap["POPPLER_DATADIR"])
	}
	switch runtime.GOOS {
	case "linux":
		want := libDir + string(os.PathListSeparator) + "/existing/lib"
		if envMap["LD_LIBRARY_PATH"] != want {
			t.Fatalf("expected LD_LIBRARY_PATH=%q, got %q", want, envMap["LD_LIBRARY_PATH"])
		}
	case "darwin":
		want := libDir + string(os.PathListSeparator) + "/existing/lib"
		if envMap["DYLD_LIBRARY_PATH"] != want {
			t.Fatalf("expected DYLD_LIBRARY_PATH=%q, got %q", want, envMap["DYLD_LIBRARY_PATH"])
		}
	}
}

func TestResolvePDFToPPMSkipsBrokenBundledBinaryAndFallsBack(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script stubs are unix-only")
	}
	tmp := t.TempDir()
	bundledRoot := filepath.Join(tmp, "bundled-poppler")
	devRoot := filepath.Join(tmp, "dev-poppler")
	for _, dir := range []string{filepath.Join(bundledRoot, "bin"), filepath.Join(devRoot, "bin")} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	brokenBin := filepath.Join(bundledRoot, "bin", "pdftoppm")
	if err := os.WriteFile(brokenBin, []byte("#!/bin/sh\necho 'GLIBC_2.38 not found' >&2\nexit 127\n"), 0755); err != nil {
		t.Fatal(err)
	}
	healthyBin := filepath.Join(devRoot, "bin", "pdftoppm")
	if err := os.WriteFile(healthyBin, []byte("#!/bin/sh\necho 'pdftoppm version 20.09.0' >&2\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}

	got := resolvePDFToPPM("", runtime.GOOS, bundledRoot, devRoot, probePDFToPPM)
	if got != healthyBin {
		t.Fatalf("expected broken bundled binary to be skipped and fall back to %q, got %q", healthyBin, got)
	}

	// Explicit PREVIEW_PDFTOPPM_PATH pointing at a broken binary must fail closed rather than silently picking another binary.
	if explicit := resolvePDFToPPM(brokenBin, runtime.GOOS, bundledRoot, devRoot, probePDFToPPM); explicit != "" {
		t.Fatalf("expected broken explicit PREVIEW_PDFTOPPM_PATH to return empty, got %q", explicit)
	}
}
