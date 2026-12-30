package cad

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"file-preview/backend/internal/preview"
)

type Engine string

const (
	EngineNone    Engine = ""
	EngineLibreDW Engine = "dwg2dxf"
	EngineODA     Engine = "oda"
)

type Converter struct {
	engine  Engine
	binPath string
}

// New auto-detects an installed DWG -> DXF converter (libredwg's dwg2dxf or ODAFileConverter).
// Missing converters are non-fatal: DXF works natively in pure Go and DWG fails gracefully when invoked.
func New() *Converter {
	c := &Converter{}
	if bin := findDWG2DXF(); bin != "" {
		c.engine = EngineLibreDW
		c.binPath = bin
		return c
	}
	if bin := findODAConverter(); bin != "" {
		c.engine = EngineODA
		c.binPath = bin
		return c
	}
	return c
}

func (c *Converter) Engine() string {
	if c == nil || c.engine == EngineNone {
		return "unavailable"
	}
	return string(c.engine)
}

func (c *Converter) Available() bool {
	return c != nil && c.engine != EngineNone
}

func (c *Converter) Path() string {
	if c == nil {
		return ""
	}
	return c.binPath
}

func findDWG2DXF() string {
	if configured := strings.TrimSpace(os.Getenv("PREVIEW_DWG2DXF_PATH")); configured != "" {
		if p, err := lookExecutable(configured); err == nil {
			return p
		}
		return ""
	}
	var bundledRoot string
	if exe, err := os.Executable(); err == nil {
		bundledRoot = filepath.Join(filepath.Dir(exe), "cad")
	}
	devRoot := filepath.Join(".cad", runtime.GOOS+"-"+runtime.GOARCH)
	for _, cand := range candidateDWG2DXF(runtime.GOOS, bundledRoot, devRoot) {
		if p, err := lookExecutable(cand); err == nil {
			if abs, err := filepath.Abs(p); err == nil {
				return abs
			}
			return p
		}
	}
	return ""
}

func candidateDWG2DXF(goos, bundledRoot, devRoot string) []string {
	var list []string
	appendRoot := func(root string) {
		if root == "" {
			return
		}
		if goos == "windows" {
			list = append(list,
				filepath.Join(root, "bin", "dwg2dxf.exe"),
				filepath.Join(root, "dwg2dxf.exe"),
			)
		} else {
			list = append(list,
				filepath.Join(root, "bin", "dwg2dxf"),
				filepath.Join(root, "usr", "bin", "dwg2dxf"),
				filepath.Join(root, "dwg2dxf"),
			)
		}
	}
	appendRoot(bundledRoot)
	appendRoot(devRoot)
	if goos == "windows" {
		list = append(list, "dwg2dxf.exe", "dwg2dxf")
	} else {
		list = append(list, "dwg2dxf")
	}
	return list
}

func findODAConverter() string {
	if configured := strings.TrimSpace(os.Getenv("PREVIEW_ODA_CONVERTER_PATH")); configured != "" {
		if p, err := lookExecutable(configured); err == nil {
			return p
		}
		return ""
	}
	var candidates []string
	switch runtime.GOOS {
	case "darwin":
		candidates = append(candidates, "/Applications/ODAFileConverter.app/Contents/MacOS/ODAFileConverter")
	case "linux":
		candidates = append(candidates, "/usr/bin/ODAFileConverter", "/usr/local/bin/ODAFileConverter")
	case "windows":
		for _, envVar := range []string{"ProgramFiles", "ProgramFiles(x86)"} {
			if pf := os.Getenv(envVar); pf != "" {
				if matches, err := filepath.Glob(filepath.Join(pf, "ODA", "ODAFileConverter*", "ODAFileConverter.exe")); err == nil {
					candidates = append(candidates, matches...)
				}
			}
		}
		candidates = append(candidates, "ODAFileConverter.exe")
	}
	candidates = append(candidates, "ODAFileConverter")
	for _, cand := range candidates {
		if p, err := lookExecutable(cand); err == nil {
			if abs, err := filepath.Abs(p); err == nil {
				return abs
			}
			return p
		}
	}
	return ""
}

func lookExecutable(candidate string) (string, error) {
	if strings.ContainsRune(candidate, os.PathSeparator) || strings.ContainsRune(candidate, '/') {
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			return "", os.ErrNotExist
		}
		return candidate, nil
	}
	return exec.LookPath(candidate)
}

// ConvertDWGToDXF converts a validated DWG file into an ASCII DXF stream written to output.
func (c *Converter) ConvertDWGToDXF(ctx context.Context, dwgFile *os.File, output io.Writer, maxBytes int64) (int64, error) {
	if !c.Available() {
		return 0, preview.ErrCADConverterUnavailable
	}
	if _, err := dwgFile.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	work, err := os.MkdirTemp("", "file-preview-dwg-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(work)

	inDir := filepath.Join(work, "in")
	outDir := filepath.Join(work, "out")
	if err := os.MkdirAll(inDir, 0700); err != nil {
		return 0, err
	}
	if err := os.MkdirAll(outDir, 0700); err != nil {
		return 0, err
	}

	inPath := filepath.Join(inDir, "drawing.dwg")
	if err := copyFile(inPath, dwgFile); err != nil {
		return 0, err
	}
	outPath := filepath.Join(outDir, "drawing.dxf")

	var cmd *exec.Cmd
	switch c.engine {
	case EngineLibreDW:
		cmd = exec.CommandContext(ctx, c.binPath, "--as", "r2000", "-y", "-o", outPath, inPath)
		cmd.Env = prependBundledLibs(cmd.Environ(), c.binPath)
	case EngineODA:
		// ODAFileConverter <inDir> <outDir> <version> <type> <recurse> <audit>
		cmd = exec.CommandContext(ctx, c.binPath, inDir, outDir, "ACAD2018", "DXF", "0", "1")
	default:
		return 0, preview.ErrCADConverterUnavailable
	}
	cmd.Dir = work
	configureCancellation(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		// dwg2dxf occasionally returns non-zero on minor warnings while still producing a usable DXF.
		if info, statErr := os.Stat(outPath); statErr != nil || info.Size() == 0 {
			return 0, fmt.Errorf("%s conversion failed: %w (%s)", c.engine, err, strings.TrimSpace(string(out)))
		}
	}

	converted, err := os.Open(outPath)
	if err != nil {
		return 0, fmt.Errorf("%s did not produce DXF output: %w", c.engine, err)
	}
	defer converted.Close()
	info, err := converted.Stat()
	if err != nil {
		return 0, err
	}
	if info.Size() <= 0 {
		return 0, fmt.Errorf("%s produced empty DXF output", c.engine)
	}
	if info.Size() > maxBytes {
		return 0, preview.ErrUploadTooLarge
	}
	return io.Copy(output, io.LimitReader(converted, maxBytes))
}

func prependBundledLibs(env []string, binPath string) []string {
	return prependBundledLibsForOS(runtime.GOOS, env, binPath)
}

func prependBundledLibsForOS(goos string, env []string, binPath string) []string {
	if goos == "windows" {
		binDir := filepath.Dir(binPath)
		if binDir == "" || binDir == "." {
			return env
		}
		return prependEnvList(env, "PATH", []string{binDir}, true)
	}
	var key string
	switch goos {
	case "linux":
		key = "LD_LIBRARY_PATH"
	case "darwin":
		key = "DYLD_LIBRARY_PATH"
	default:
		return env
	}
	dir := filepath.Dir(binPath)
	var libDirs []string
	for range 3 {
		for _, sub := range []string{"lib", "lib64"} {
			cand := filepath.Join(dir, sub)
			if info, err := os.Stat(cand); err == nil && info.IsDir() {
				libDirs = append(libDirs, cand)
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	if len(libDirs) == 0 {
		return env
	}
	return prependEnvList(env, key, libDirs, false)
}

func prependEnvList(env []string, key string, dirs []string, caseInsensitive bool) []string {
	joined := strings.Join(dirs, string(os.PathListSeparator))
	out := append([]string(nil), env...)
	for i, kv := range out {
		k, val, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		match := k == key
		if caseInsensitive {
			match = strings.EqualFold(k, key)
		}
		if match {
			if val != "" {
				out[i] = k + "=" + joined + string(os.PathListSeparator) + val
			} else {
				out[i] = k + "=" + joined
			}
			return out
		}
	}
	return append(out, key+"="+joined)
}

func copyFile(dst string, src io.Reader) error {
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, src)
	if closeErr := out.Close(); closeErr != nil && err == nil {
		err = closeErr
	}
	return err
}
