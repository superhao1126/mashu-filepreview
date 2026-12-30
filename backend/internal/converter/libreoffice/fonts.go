package libreoffice

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func buildFontConfig(sofficePath, work string) (string, error) {
	if runtime.GOOS == "windows" || os.Getenv("FONTCONFIG_FILE") != "" {
		return "", nil
	}
	bundledDirs := discoverBundledFontDirs(sofficePath)
	return writeFontConfig(runtime.GOOS, sofficePath, bundledDirs, work)
}

func discoverBundledFontDirs(sofficePath string) []string {
	var raw []string
	if exe, err := os.Executable(); err == nil {
		raw = append(raw, filepath.Join(filepath.Dir(exe), "fonts"))
	}
	if wd, err := os.Getwd(); err == nil {
		raw = append(raw,
			filepath.Join(wd, "fonts"),
			filepath.Join(wd, ".libreoffice", "fonts"),
		)
	}
	if sofficePath != "" {
		// e.g. <root>/libreoffice/program/soffice -> <root>/fonts and <root>/libreoffice/fonts
		dir := filepath.Dir(sofficePath)
		for range 4 {
			raw = append(raw, filepath.Join(dir, "fonts"))
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}

	seen := make(map[string]struct{}, len(raw))
	var found []string
	for _, candidate := range raw {
		abs, err := filepath.Abs(candidate)
		if err != nil {
			continue
		}
		if _, dup := seen[abs]; dup {
			continue
		}
		seen[abs] = struct{}{}
		if info, err := os.Stat(abs); err == nil && info.IsDir() {
			found = append(found, abs)
		}
	}
	return found
}

func writeFontConfig(goos, sofficePath string, bundledDirs []string, work string) (string, error) {
	var dirs []string
	var includeSystemConf bool

	switch goos {
	case "darwin":
		bundledConf := filepath.Join(filepath.Dir(sofficePath), "..", "Resources", "fontconfig", "fonts.conf")
		_, hasBundledConf := os.Stat(bundledConf)
		if hasBundledConf != nil && len(bundledDirs) == 0 {
			return "", nil
		}
		dirs = append(dirs, bundledDirs...)
		dirs = append(dirs, "/System/Library/Fonts", "/Library/Fonts", "~/Library/Fonts")
		if assets, err := filepath.Glob("/System/Library/AssetsV2/com_apple_MobileAsset_Font*"); err == nil {
			dirs = append(dirs, assets...)
		}
	case "linux":
		if len(bundledDirs) == 0 {
			return "", nil
		}
		dirs = append(dirs, bundledDirs...)
		dirs = append(dirs, "/usr/share/fonts", "/usr/local/share/fonts", "~/.local/share/fonts", "~/.fonts")
		includeSystemConf = true
	default:
		return "", nil
	}

	var config strings.Builder
	config.WriteString("<?xml version=\"1.0\"?>\n<!DOCTYPE fontconfig SYSTEM \"fonts.dtd\">\n<fontconfig>\n")
	for _, dir := range dirs {
		config.WriteString("  <dir>")
		_ = xml.EscapeText(&config, []byte(dir))
		config.WriteString("</dir>\n")
	}
	if includeSystemConf {
		config.WriteString("  <include ignore_missing=\"yes\">/etc/fonts/conf.d</include>\n")
	}
	config.WriteString("  <cachedir prefix=\"xdg\">fontconfig</cachedir>\n</fontconfig>\n")
	path := filepath.Join(work, "fonts.conf")
	if err := os.WriteFile(path, []byte(config.String()), 0600); err != nil {
		return "", err
	}
	return path, nil
}
