package cad

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCandidateDWG2DXFOrder(t *testing.T) {
	lin := candidateDWG2DXF("linux", "/app/cad", ".cad/linux-amd64")
	if len(lin) < 7 {
		t.Fatalf("unexpected linux candidates: %v", lin)
	}
	if filepath.ToSlash(lin[0]) != "/app/cad/bin/dwg2dxf" {
		t.Fatalf("expected bundled cad/bin first, got %q", lin[0])
	}
	if lin[len(lin)-1] != "dwg2dxf" {
		t.Fatalf("expected PATH fallback last, got %q", lin[len(lin)-1])
	}

	win := candidateDWG2DXF("windows", `C:\app\cad`, `.cad\windows-amd64`)
	if !strings.HasSuffix(filepath.ToSlash(win[0]), "cad/bin/dwg2dxf.exe") {
		t.Fatalf("expected bundled windows dwg2dxf.exe first, got %q", win[0])
	}
}

func TestPrependBundledLibsForOS(t *testing.T) {
	root := t.TempDir()
	binDir := filepath.Join(root, "cad", "bin")
	libDir := filepath.Join(root, "cad", "lib")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(libDir, 0o755); err != nil {
		t.Fatal(err)
	}

	linEnv := prependBundledLibsForOS("linux", []string{"LD_LIBRARY_PATH=/usr/local/lib"}, filepath.Join(binDir, "dwg2dxf"))
	wantLin := "LD_LIBRARY_PATH=" + libDir + string(os.PathListSeparator) + "/usr/local/lib"
	if len(linEnv) != 1 || linEnv[0] != wantLin {
		t.Fatalf("unexpected linux env: got %v, want [%q]", linEnv, wantLin)
	}

	winEnv := prependBundledLibsForOS("windows", []string{"Path=C:\\Windows\\System32"}, filepath.Join(binDir, "dwg2dxf.exe"))
	wantWin := "Path=" + binDir + string(os.PathListSeparator) + "C:\\Windows\\System32"
	if len(winEnv) != 1 || winEnv[0] != wantWin {
		t.Fatalf("unexpected windows env: got %v, want [%q]", winEnv, wantWin)
	}
}
