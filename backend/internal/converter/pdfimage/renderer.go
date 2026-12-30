package pdfimage

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"

	"file-preview/backend/internal/preview"
	"file-preview/backend/internal/preview/imaging"
	"file-preview/backend/internal/preview/pdfimage"
)

const (
	defaultDPI         = 150
	defaultJPEGQuality = 88
)

type Engine string

const (
	EngineNone        Engine = ""
	EnginePDFToPPM    Engine = "pdftoppm"
	EngineMuTool      Engine = "mutool"
	EngineGhostscript Engine = "gs"
	EnginePDFKit      Engine = "pdfkit"
)

type Renderer struct {
	engine   Engine
	binPath  string
	dpi      int
	maxPages int
}

// New auto-detects the best available true PDF rasterizer:
// bundled/system pdftoppm (Poppler) -> mutool (MuPDF) -> gs (Ghostscript) -> macOS native PDFKit.
// LibreOffice is intentionally excluded because its PDF import filter re-parses glyphs
// into Writer frames, which is slow and corrupts CJK subset fonts.
func New() *Renderer {
	r := &Renderer{
		dpi:      defaultDPI,
		maxPages: pdfimage.MaxPages,
	}
	if bin := findPDFToPPM(); bin != "" {
		r.engine = EnginePDFToPPM
		r.binPath = bin
		return r
	}
	if bin := findTool("PREVIEW_MUTOOL_PATH", "mutool"); bin != "" {
		r.engine = EngineMuTool
		r.binPath = bin
		return r
	}
	gsNames := []string{"gs"}
	if runtime.GOOS == "windows" {
		gsNames = []string{"gswin64c", "gswin32c", "gs"}
	}
	if bin := findTool("PREVIEW_GS_PATH", gsNames...); bin != "" {
		r.engine = EngineGhostscript
		r.binPath = bin
		return r
	}
	if runtime.GOOS == "darwin" {
		if bin, err := exec.LookPath("/usr/bin/osascript"); err == nil {
			r.engine = EnginePDFKit
			r.binPath = bin
			return r
		}
	}
	return r
}

func findPDFToPPM() string {
	var bundledRoot string
	if exe, err := os.Executable(); err == nil {
		bundledRoot = filepath.Join(filepath.Dir(exe), "poppler")
	}
	devRoot := filepath.Join(".poppler", runtime.GOOS+"-"+runtime.GOARCH)
	return resolvePDFToPPM(os.Getenv("PREVIEW_PDFTOPPM_PATH"), runtime.GOOS, bundledRoot, devRoot, probePDFToPPM)
}

func resolvePDFToPPM(configured, goos, bundledRoot, devRoot string, probe func(string) bool) string {
	if configured = strings.TrimSpace(configured); configured != "" {
		path, err := lookExecutable(configured)
		if err != nil {
			return ""
		}
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
		if probe != nil && !probe(path) {
			return ""
		}
		return path
	}
	for _, candidate := range candidatePDFToPPM(goos, bundledRoot, devRoot) {
		path, err := lookExecutable(candidate)
		if err != nil {
			continue
		}
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
		if probe != nil && !probe(path) {
			continue
		}
		return path
	}
	return ""
}

func probePDFToPPM(binPath string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binPath, "-v")
	cmd.Env = buildPopplerEnv(cmd.Environ(), binPath, "")
	configureCancellation(cmd)
	return cmd.Run() == nil
}

func candidatePDFToPPM(goos, bundledRoot, devRoot string) []string {
	var candidates []string
	appendRoot := func(root string) {
		if root == "" {
			return
		}
		if goos == "windows" {
			candidates = append(candidates,
				filepath.Join(root, "Library", "bin", "pdftoppm.exe"),
				filepath.Join(root, "bin", "pdftoppm.exe"),
				filepath.Join(root, "pdftoppm.exe"),
			)
		} else {
			candidates = append(candidates,
				filepath.Join(root, "bin", "pdftoppm"),
				filepath.Join(root, "usr", "bin", "pdftoppm"),
				filepath.Join(root, "pdftoppm"),
			)
		}
	}
	// 1. Bundled portable poppler/ alongside the executable.
	appendRoot(bundledRoot)
	// 2. Development staging tree under .poppler/<os>-<arch>/.
	appendRoot(devRoot)
	// 3. System PATH fallback.
	if goos == "windows" {
		candidates = append(candidates, "pdftoppm.exe", "pdftoppm")
	} else {
		candidates = append(candidates, "pdftoppm")
	}
	return candidates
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

func (r *Renderer) Path() string {
	if r == nil {
		return ""
	}
	return r.binPath
}

func findTool(envKey string, names ...string) string {
	if configured := strings.TrimSpace(os.Getenv(envKey)); configured != "" {
		if path, err := exec.LookPath(configured); err == nil {
			return path
		}
		return ""
	}
	for _, name := range names {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	return ""
}

func (r *Renderer) Engine() string {
	if r == nil || r.engine == EngineNone {
		return "unavailable"
	}
	return string(r.engine)
}

func (r *Renderer) Available() bool {
	return r != nil && r.engine != EngineNone
}

// RenderPDFToImages rasterizes up to maxPages of pdfFile and writes a Store-only
// image stream package (manifest.json + pages/0001.jpg ...) to output.
func (r *Renderer) RenderPDFToImages(ctx context.Context, pdfFile *os.File, output io.Writer, maxBytes int64) (int64, error) {
	if !r.Available() {
		return 0, preview.ErrImageRendererUnavailable
	}
	if _, err := pdfFile.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	conf := model.NewDefaultConfiguration()
	conf.ValidationMode = model.ValidationRelaxed
	totalPages, err := api.PageCount(ctx, pdfFile, conf)
	if err != nil || totalPages <= 0 {
		return 0, fmt.Errorf("count PDF pages: %w", err)
	}
	renderPages := min(totalPages, r.maxPages)

	work, err := os.MkdirTemp("", "file-preview-pdf2img-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(work)

	srcPDF := filepath.Join(work, "source.pdf")
	if _, err := pdfFile.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	if err := copyFile(srcPDF, pdfFile); err != nil {
		return 0, err
	}

	outDir := filepath.Join(work, "pages")
	if err := os.MkdirAll(outDir, 0700); err != nil {
		return 0, err
	}

	var imagePaths []string
	switch r.engine {
	case EnginePDFToPPM:
		imagePaths, err = r.renderWithPDFToPPM(ctx, srcPDF, outDir, renderPages)
	case EngineMuTool:
		imagePaths, err = r.renderWithMuTool(ctx, srcPDF, outDir, renderPages)
	case EngineGhostscript:
		imagePaths, err = r.renderWithGhostscript(ctx, srcPDF, outDir, renderPages)
	case EnginePDFKit:
		imagePaths, err = r.renderWithPDFKit(ctx, srcPDF, outDir, renderPages)
	default:
		return 0, preview.ErrImageRendererUnavailable
	}
	if err != nil {
		return 0, err
	}
	if len(imagePaths) == 0 {
		return 0, errors.New("PDF image renderer produced no pages")
	}

	pages := make([]pdfimage.PageData, 0, len(imagePaths))
	var accumBytes int64
	for _, imgPath := range imagePaths {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		page, err := loadAndNormalizePage(imgPath)
		if err != nil {
			return 0, err
		}
		accumBytes += int64(len(page.Data))
		if accumBytes > maxBytes {
			return 0, preview.ErrUploadTooLarge
		}
		pages = append(pages, page)
	}
	return pdfimage.WritePackage(output, pages, totalPages, maxBytes)
}

func (r *Renderer) renderWithPDFToPPM(ctx context.Context, srcPDF, outDir string, renderPages int) ([]string, error) {
	prefix := filepath.Join(outDir, "page")
	args := []string{
		"-jpeg",
		"-jpegopt", fmt.Sprintf("quality=%d", defaultJPEGQuality),
		"-r", strconv.Itoa(r.dpi),
		"-f", "1",
		"-l", strconv.Itoa(renderPages),
		srcPDF,
		prefix,
	}
	cmd := exec.CommandContext(ctx, r.binPath, args...)
	cmd.Dir = outDir
	cmd.Env = buildPopplerEnv(cmd.Environ(), r.binPath, outDir)
	configureCancellation(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("pdftoppm: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return collectNumberedFiles(outDir, ".jpg")
}

func buildPopplerEnv(baseEnv []string, binPath, workDir string) []string {
	env := append([]string(nil), baseEnv...)
	root := popplerBundleRoot(binPath)
	if root != "" {
		// Prepend bundled shared libraries on Linux/macOS so portable poppler works without system libpoppler.
		var libDirs []string
		for _, sub := range []string{"lib", "lib64", filepath.Join("usr", "lib"), filepath.Join("usr", "lib64")} {
			candidate := filepath.Join(root, sub)
			if info, err := os.Stat(candidate); err == nil && info.IsDir() {
				libDirs = append(libDirs, candidate)
			}
		}
		if len(libDirs) > 0 {
			var key string
			switch runtime.GOOS {
			case "linux":
				key = "LD_LIBRARY_PATH"
			case "darwin":
				key = "DYLD_LIBRARY_PATH"
			}
			if key != "" {
				env = prependEnvPath(env, key, libDirs)
			}
		}
		if runtime.GOOS == "windows" {
			if binDir := filepath.Dir(binPath); binDir != "" {
				env = prependEnvPathCaseInsensitive(env, "PATH", []string{binDir})
			}
		}
		// Point POPPLER_DATADIR at bundled encoding/cMap data when present.
		for _, sub := range []string{
			filepath.Join("share", "poppler"),
			filepath.Join("Library", "share", "poppler"),
			filepath.Join("usr", "share", "poppler"),
		} {
			candidate := filepath.Join(root, sub)
			if info, err := os.Stat(candidate); err == nil && info.IsDir() {
				if os.Getenv("POPPLER_DATADIR") == "" {
					env = append(env, "POPPLER_DATADIR="+candidate)
				}
				break
			}
		}
	}
	// Inject bundled open-source CJK fonts on Linux if available.
	if runtime.GOOS == "linux" && workDir != "" && os.Getenv("FONTCONFIG_FILE") == "" {
		if fc := writePopplerFontConfig(binPath, workDir); fc != "" {
			env = append(env, "FONTCONFIG_FILE="+fc)
		}
	}
	return env
}

func prependEnvPathCaseInsensitive(env []string, key string, dirs []string) []string {
	joined := strings.Join(dirs, string(os.PathListSeparator))
	for i, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || !strings.EqualFold(k, key) {
			continue
		}
		if v != "" {
			env[i] = k + "=" + joined + string(os.PathListSeparator) + v
		} else {
			env[i] = k + "=" + joined
		}
		return env
	}
	return append(env, key+"="+joined)
}

func popplerBundleRoot(binPath string) string {
	dir := filepath.Dir(binPath)
	for range 4 {
		base := strings.ToLower(filepath.Base(dir))
		if base == "poppler" || strings.HasPrefix(base, "linux-") || strings.HasPrefix(base, "windows-") || strings.HasPrefix(base, "darwin-") {
			return dir
		}
		if info, err := os.Stat(filepath.Join(dir, "share", "poppler")); err == nil && info.IsDir() {
			return dir
		}
		if info, err := os.Stat(filepath.Join(dir, "lib")); err == nil && info.IsDir() {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

func prependEnvPath(env []string, key string, dirs []string) []string {
	prefix := key + "="
	joined := strings.Join(dirs, string(os.PathListSeparator))
	for i, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			existing := strings.TrimPrefix(kv, prefix)
			if existing != "" {
				env[i] = prefix + joined + string(os.PathListSeparator) + existing
			} else {
				env[i] = prefix + joined
			}
			return env
		}
	}
	return append(env, prefix+joined)
}

func writePopplerFontConfig(binPath, workDir string) string {
	var candidates []string
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "fonts"))
	}
	if wd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(wd, "fonts"), filepath.Join(wd, ".libreoffice", "fonts"))
	}
	if binPath != "" {
		dir := filepath.Dir(binPath)
		for range 4 {
			candidates = append(candidates, filepath.Join(dir, "fonts"))
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	seen := make(map[string]struct{})
	var dirs []string
	for _, c := range candidates {
		abs, err := filepath.Abs(c)
		if err != nil {
			continue
		}
		if _, dup := seen[abs]; dup {
			continue
		}
		seen[abs] = struct{}{}
		if info, err := os.Stat(abs); err == nil && info.IsDir() {
			dirs = append(dirs, abs)
		}
	}
	if len(dirs) == 0 {
		return ""
	}
	dirs = append(dirs, "/usr/share/fonts", "/usr/local/share/fonts", "~/.local/share/fonts", "~/.fonts")
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\"?>\n<!DOCTYPE fontconfig SYSTEM \"fonts.dtd\">\n<fontconfig>\n")
	for _, d := range dirs {
		b.WriteString("  <dir>")
		_ = xml.EscapeText(&b, []byte(d))
		b.WriteString("</dir>\n")
	}
	b.WriteString("  <include ignore_missing=\"yes\">/etc/fonts/conf.d</include>\n")
	b.WriteString("  <cachedir prefix=\"xdg\">fontconfig</cachedir>\n</fontconfig>\n")
	fcPath := filepath.Join(workDir, "poppler-fonts.conf")
	if err := os.WriteFile(fcPath, []byte(b.String()), 0600); err != nil {
		return ""
	}
	return fcPath
}

func (r *Renderer) renderWithMuTool(ctx context.Context, srcPDF, outDir string, renderPages int) ([]string, error) {
	pattern := filepath.Join(outDir, "page-%04d.png")
	args := []string{
		"draw",
		"-F", "png",
		"-r", strconv.Itoa(r.dpi),
		"-o", pattern,
		srcPDF,
		fmt.Sprintf("1-%d", renderPages),
	}
	cmd := exec.CommandContext(ctx, r.binPath, args...)
	cmd.Dir = outDir
	configureCancellation(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("mutool: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return collectNumberedFiles(outDir, ".png")
}

func (r *Renderer) renderWithGhostscript(ctx context.Context, srcPDF, outDir string, renderPages int) ([]string, error) {
	pattern := filepath.Join(outDir, "page-%04d.jpg")
	args := []string{
		"-dSAFER", "-dBATCH", "-dNOPAUSE", "-dQUIET",
		"-sDEVICE=jpeg",
		fmt.Sprintf("-dJPEGQ=%d", defaultJPEGQuality),
		fmt.Sprintf("-r%d", r.dpi),
		"-dFirstPage=1",
		fmt.Sprintf("-dLastPage=%d", renderPages),
		"-sOutputFile=" + pattern,
		srcPDF,
	}
	cmd := exec.CommandContext(ctx, r.binPath, args...)
	cmd.Dir = outDir
	configureCancellation(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("gs: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return collectNumberedFiles(outDir, ".jpg")
}

const macOSPDFKitScript = `
ObjC.import("Foundation");
ObjC.import("PDFKit");
ObjC.import("AppKit");
function run(argv) {
  const src = argv[0];
  const outDir = argv[1];
  const dpi = Number(argv[2]) || 150;
  const maxPages = Number(argv[3]) || 100;
  const quality = Number(argv[4]) || 0.88;
  const url = $.NSURL.fileURLWithPath(src);
  const doc = $.PDFDocument.alloc.initWithURL(url);
  if (!doc || doc.isNil()) {
    throw new Error("PDFKit failed to open PDF");
  }
  const count = Math.min(Number(doc.pageCount), maxPages);
  const baseScale = dpi / 72.0;
  const box = $.kPDFDisplayBoxCropBox;
  for (let i = 0; i < count; i++) {
    const page = doc.pageAtIndex(i);
    const bounds = page.boundsForBox(box);
    const rot = ((Number(page.rotation) % 360) + 360) % 360;
    const swapped = (rot === 90 || rot === 270);
    const rawW = Math.max(1, swapped ? Number(bounds.size.height) : Number(bounds.size.width));
    const rawH = Math.max(1, swapped ? Number(bounds.size.width) : Number(bounds.size.height));
    const scale = Math.min(baseScale, 4096.0 / Math.max(rawW, rawH));
    const w = Math.max(1, Math.round(rawW * scale));
    const h = Math.max(1, Math.round(rawH * scale));
    const rep = $.NSBitmapImageRep.alloc.initWithBitmapDataPlanesPixelsWidePixelsHighBitsPerSampleSamplesPerPixelHasAlphaIsPlanarColorSpaceNameBytesPerRowBitsPerPixel(
      null, w, h, 8, 4, true, false, $.NSCalibratedRGBColorSpace, 0, 0
    );
    const ctx = $.NSGraphicsContext.graphicsContextWithBitmapImageRep(rep);
    $.NSGraphicsContext.saveGraphicsState;
    $.NSGraphicsContext.setCurrentContext(ctx);
    const cg = ctx.CGContext;
    $.NSColor.whiteColor.setFill;
    $.NSBezierPath.fillRect($.NSMakeRect(0, 0, w, h));
    ctx.imageInterpolation = $.NSImageInterpolationHigh;
    const t = $.NSAffineTransform.transform;
    t.scaleBy(scale);
    t.concat;
    page.drawWithBoxToContext(box, cg);
    $.NSGraphicsContext.restoreGraphicsState;
    const props = $.NSDictionary.dictionaryWithObjectForKey($(quality), $.NSImageCompressionFactor);
    const data = rep.representationUsingTypeProperties($.NSBitmapImageFileTypeJPEG, props);
    const outPath = outDir + "/page-" + String(i + 1).padStart(4, "0") + ".jpg";
    if (!data || !data.writeToFileAtomically(outPath, true)) {
      throw new Error("PDFKit failed to write page " + (i + 1));
    }
  }
}
`

func (r *Renderer) renderWithPDFKit(ctx context.Context, srcPDF, outDir string, renderPages int) ([]string, error) {
	args := []string{
		"-l", "JavaScript",
		"-e", macOSPDFKitScript,
		srcPDF,
		outDir,
		strconv.Itoa(r.dpi),
		strconv.Itoa(renderPages),
		fmt.Sprintf("%.2f", float64(defaultJPEGQuality)/100.0),
	}
	cmd := exec.CommandContext(ctx, r.binPath, args...)
	cmd.Dir = outDir
	configureCancellation(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("pdfkit: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return collectNumberedFiles(outDir, ".jpg")
}

func loadAndNormalizePage(path string) (pdfimage.PageData, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return pdfimage.PageData{}, err
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || !imaging.ValidDimensions(cfg.Width, cfg.Height) {
		return pdfimage.PageData{}, imaging.ErrInvalid
	}
	if format == "jpeg" {
		return pdfimage.PageData{
			Width:  cfg.Width,
			Height: cfg.Height,
			MIME:   "image/jpeg",
			Data:   raw,
		}, nil
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return pdfimage.PageData{}, err
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: defaultJPEGQuality}); err != nil {
		return pdfimage.PageData{}, err
	}
	return pdfimage.PageData{
		Width:  cfg.Width,
		Height: cfg.Height,
		MIME:   "image/jpeg",
		Data:   buf.Bytes(),
	}, nil
}

func collectNumberedFiles(dir, ext string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	type numbered struct {
		num  int
		name string
	}
	var list []numbered
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.EqualFold(filepath.Ext(name), ext) {
			continue
		}
		list = append(list, numbered{num: trailingNumber(strings.TrimSuffix(name, filepath.Ext(name))), name: name})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].num != list[j].num {
			return list[i].num < list[j].num
		}
		return list[i].name < list[j].name
	})
	paths := make([]string, len(list))
	for i, item := range list {
		paths[i] = filepath.Join(dir, item.name)
	}
	return paths, nil
}

func trailingNumber(stem string) int {
	end := len(stem)
	start := end
	for start > 0 && stem[start-1] >= '0' && stem[start-1] <= '9' {
		start--
	}
	if start == end {
		return 0
	}
	n, err := strconv.Atoi(stem[start:end])
	if err != nil {
		return 0
	}
	return n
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
