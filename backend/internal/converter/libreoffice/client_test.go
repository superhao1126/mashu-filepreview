package libreoffice

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCandidateExecutablesPrioritizesBundledRuntime(t *testing.T) {
	t.Run("windows-packaged", func(t *testing.T) {
		got := candidateExecutables("windows", true, `/app/libreoffice`, `.libreoffice/windows-amd64`)
		if len(got) < 3 {
			t.Fatalf("too few candidates: %v", got)
		}
		if !strings.HasSuffix(filepath.ToSlash(got[0]), "/app/libreoffice/App/libreoffice/program/soffice.com") {
			t.Fatalf("first candidate should be bundled portable soffice.com, got %q", got[0])
		}
		if !strings.HasSuffix(filepath.ToSlash(got[1]), "/app/libreoffice/program/soffice.com") {
			t.Fatalf("second candidate should be bundled program/soffice.com, got %q", got[1])
		}
		// Ensure system PATH fallback is still present after bundled paths.
		foundFallback := false
		for _, c := range got[2:] {
			if c == "soffice.com" || c == "soffice" {
				foundFallback = true
				break
			}
		}
		if !foundFallback {
			t.Fatalf("expected system fallback in candidates: %v", got)
		}
	})

	t.Run("darwin-packaged", func(t *testing.T) {
		got := candidateExecutables("darwin", true, `/opt/fp/libreoffice`, `.libreoffice/darwin-arm64`)
		if !strings.HasSuffix(filepath.ToSlash(got[0]), "/opt/fp/libreoffice/LibreOffice.app/Contents/MacOS/soffice") {
			t.Fatalf("first darwin candidate should be bundled LibreOffice.app, got %q", got[0])
		}
		for _, c := range got {
			if strings.Contains(c, ".libreoffice/") {
				t.Fatalf("packaged mode should not include dev root: %v", got)
			}
		}
	})

	t.Run("linux-packaged", func(t *testing.T) {
		got := candidateExecutables("linux", true, `/srv/fp/libreoffice`, `.libreoffice/linux-amd64`)
		if !strings.HasSuffix(filepath.ToSlash(got[0]), "/srv/fp/libreoffice/program/soffice") {
			t.Fatalf("first linux candidate should be bundled program/soffice, got %q", got[0])
		}
	})
}

func TestWriteFontConfigInjectsBundledFonts(t *testing.T) {
	work := t.TempDir()
	bundledFonts := filepath.Join(work, "fonts")
	if err := os.MkdirAll(bundledFonts, 0o755); err != nil {
		t.Fatal(err)
	}

	linuxConf, err := writeFontConfig("linux", "/srv/fp/libreoffice/program/soffice", []string{bundledFonts}, work)
	if err != nil || linuxConf == "" {
		t.Fatalf("expected linux font config, got path=%q err=%v", linuxConf, err)
	}
	raw, err := os.ReadFile(linuxConf)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, "<dir>"+bundledFonts+"</dir>") || !strings.Contains(text, "/etc/fonts/conf.d") {
		t.Fatalf("unexpected linux fontconfig XML:\n%s", text)
	}

	// Without bundled fonts on Linux, no custom config file is needed.
	noConf, err := writeFontConfig("linux", "/usr/bin/soffice", nil, work)
	if err != nil || noConf != "" {
		t.Fatalf("expected empty linux font config without bundled dir, got path=%q err=%v", noConf, err)
	}

	// On darwin with bundled fonts, both bundled and macOS system font dirs are included.
	macConf, err := writeFontConfig("darwin", "/opt/fp/libreoffice/LibreOffice.app/Contents/MacOS/soffice", []string{bundledFonts}, work)
	if err != nil || macConf == "" {
		t.Fatalf("expected darwin font config, got path=%q err=%v", macConf, err)
	}
	macRaw, err := os.ReadFile(macConf)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(macRaw), "<dir>"+bundledFonts+"</dir>") || !strings.Contains(string(macRaw), "/System/Library/Fonts") {
		t.Fatalf("unexpected darwin fontconfig XML:\n%s", string(macRaw))
	}
}
