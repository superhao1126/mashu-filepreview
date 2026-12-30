package preview

import (
	"archive/zip"
	"bufio"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/webp"

	"file-preview/backend/internal/preview/archive"
	"file-preview/backend/internal/preview/email"
	"file-preview/backend/internal/preview/imaging"
	"file-preview/backend/internal/preview/media"
	"file-preview/backend/internal/preview/office"
	"file-preview/backend/internal/preview/pdfimage"
)

type fileFormat struct {
	kind, mime, officeEntry, odfType string
}

var formats = map[string]fileFormat{
	"doc":        {kind: "office", mime: "application/pdf"},
	"dot":        {kind: "office", mime: "application/pdf"},
	"xls":        {kind: "office", mime: "application/pdf"},
	"xlt":        {kind: "office", mime: "application/pdf"},
	"ppt":        {kind: "office", mime: "application/pdf"},
	"pot":        {kind: "office", mime: "application/pdf"},
	"docx":       {kind: "office", mime: "application/pdf", officeEntry: "word/document.xml"},
	"pptx":       {kind: "office", mime: "application/pdf", officeEntry: "ppt/presentation.xml"},
	"xlsx":       {kind: "office", mime: "application/pdf", officeEntry: "xl/workbook.xml"},
	"docm":       {kind: "office", mime: "application/pdf", officeEntry: "word/document.xml"},
	"xlsm":       {kind: "office", mime: "application/pdf", officeEntry: "xl/workbook.xml"},
	"pptm":       {kind: "office", mime: "application/pdf", officeEntry: "ppt/presentation.xml"},
	"dotx":       {kind: "office", mime: "application/pdf", officeEntry: "word/document.xml"},
	"xltx":       {kind: "office", mime: "application/pdf", officeEntry: "xl/workbook.xml"},
	"potx":       {kind: "office", mime: "application/pdf", officeEntry: "ppt/presentation.xml"},
	"wps":        {kind: "office", mime: "application/pdf", officeEntry: "word/document.xml"},
	"wpt":        {kind: "office", mime: "application/pdf", officeEntry: "word/document.xml"},
	"et":         {kind: "office", mime: "application/pdf", officeEntry: "xl/workbook.xml"},
	"ett":        {kind: "office", mime: "application/pdf", officeEntry: "xl/workbook.xml"},
	"dps":        {kind: "office", mime: "application/pdf", officeEntry: "ppt/presentation.xml"},
	"dpt":        {kind: "office", mime: "application/pdf", officeEntry: "ppt/presentation.xml"},
	"odt":        {kind: "office", mime: "application/pdf", odfType: "text"},
	"odp":        {kind: "office", mime: "application/pdf", odfType: "presentation"},
	"ods":        {kind: "office", mime: "application/pdf", odfType: "spreadsheet"},
	"ott":        {kind: "office", mime: "application/pdf", odfType: "text-template"},
	"ots":        {kind: "office", mime: "application/pdf", odfType: "spreadsheet-template"},
	"otp":        {kind: "office", mime: "application/pdf", odfType: "presentation-template"},
	"fodt":       {kind: "office", mime: "application/pdf", odfType: "text"},
	"fods":       {kind: "office", mime: "application/pdf", odfType: "spreadsheet"},
	"fodp":       {kind: "office", mime: "application/pdf", odfType: "presentation"},
	"rtf":        {kind: "office", mime: "application/pdf"},
	"wmf":        {kind: "office", mime: "application/pdf"},
	"emf":        {kind: "office", mime: "application/pdf"},
	"csv":        {kind: "spreadsheet", mime: "application/json; charset=utf-8"},
	"tsv":        {kind: "spreadsheet", mime: "application/json; charset=utf-8"},
	"pdf":        {kind: "pdf", mime: "application/pdf"},
	"jpg":        {kind: "image", mime: "image/jpeg"},
	"png":        {kind: "image", mime: "image/png"},
	"gif":        {kind: "image", mime: "image/gif"},
	"webp":       {kind: "image", mime: "image/webp"},
	"bmp":        {kind: "image", mime: "image/bmp"},
	"ico":        {kind: "image", mime: "image/png"},
	"tif":        {kind: "image", mime: "image/png"},
	"tga":        {kind: "image", mime: "image/png"},
	"svg":        {kind: "image", mime: "image/svg+xml"},
	"txt":        {kind: "text", mime: "text/plain; charset=utf-8"},
	"log":        {kind: "text", mime: "text/plain; charset=utf-8"},
	"md":         {kind: "text", mime: "text/plain; charset=utf-8"},
	"json":       {kind: "text", mime: "text/plain; charset=utf-8"},
	"xml":        {kind: "text", mime: "text/plain; charset=utf-8"},
	"yaml":       {kind: "text", mime: "text/plain; charset=utf-8"},
	"yml":        {kind: "text", mime: "text/plain; charset=utf-8"},
	"ini":        {kind: "text", mime: "text/plain; charset=utf-8"},
	"conf":       {kind: "text", mime: "text/plain; charset=utf-8"},
	"properties": {kind: "text", mime: "text/plain; charset=utf-8"},
	"toml":       {kind: "text", mime: "text/plain; charset=utf-8"},
	"sql":        {kind: "text", mime: "text/plain; charset=utf-8"},
	"java":       {kind: "text", mime: "text/plain; charset=utf-8"},
	"js":         {kind: "text", mime: "text/plain; charset=utf-8"},
	"mjs":        {kind: "text", mime: "text/plain; charset=utf-8"},
	"cjs":        {kind: "text", mime: "text/plain; charset=utf-8"},
	"ts":         {kind: "text", mime: "text/plain; charset=utf-8"},
	"tsx":        {kind: "text", mime: "text/plain; charset=utf-8"},
	"jsx":        {kind: "text", mime: "text/plain; charset=utf-8"},
	"css":        {kind: "text", mime: "text/plain; charset=utf-8"},
	"scss":       {kind: "text", mime: "text/plain; charset=utf-8"},
	"less":       {kind: "text", mime: "text/plain; charset=utf-8"},
	"html":       {kind: "text", mime: "text/plain; charset=utf-8"},
	"htm":        {kind: "text", mime: "text/plain; charset=utf-8"},
	"vue":        {kind: "text", mime: "text/plain; charset=utf-8"},
	"py":         {kind: "text", mime: "text/plain; charset=utf-8"},
	"php":        {kind: "text", mime: "text/plain; charset=utf-8"},
	"go":         {kind: "text", mime: "text/plain; charset=utf-8"},
	"sh":         {kind: "text", mime: "text/plain; charset=utf-8"},
	"bash":       {kind: "text", mime: "text/plain; charset=utf-8"},
	"c":          {kind: "text", mime: "text/plain; charset=utf-8"},
	"h":          {kind: "text", mime: "text/plain; charset=utf-8"},
	"cpp":        {kind: "text", mime: "text/plain; charset=utf-8"},
	"hpp":        {kind: "text", mime: "text/plain; charset=utf-8"},
	"cs":         {kind: "text", mime: "text/plain; charset=utf-8"},
	"rs":         {kind: "text", mime: "text/plain; charset=utf-8"},
	"rb":         {kind: "text", mime: "text/plain; charset=utf-8"},
	"kt":         {kind: "text", mime: "text/plain; charset=utf-8"},
	"swift":      {kind: "text", mime: "text/plain; charset=utf-8"},
	"zip":        {kind: "archive", mime: "application/json; charset=utf-8"},
	"jar":        {kind: "archive", mime: "application/json; charset=utf-8"},
	"tar":        {kind: "archive", mime: "application/json; charset=utf-8"},
	"gz":         {kind: "archive", mime: "application/json; charset=utf-8"},
	"tgz":        {kind: "archive", mime: "application/json; charset=utf-8"},
	"7z":         {kind: "archive", mime: "application/json; charset=utf-8"},
	"rar":        {kind: "archive", mime: "application/json; charset=utf-8"},
	"ofd":        {kind: "ofd", mime: "application/json; charset=utf-8"},
	"eml":        {kind: "email", mime: "application/json; charset=utf-8"},
	"msg":        {kind: "email", mime: "application/json; charset=utf-8"},
	"xmind":      {kind: "mindmap", mime: "application/json; charset=utf-8"},
	"drawio":     {kind: "diagram", mime: "application/json; charset=utf-8"},
	"bpmn":       {kind: "diagram", mime: "application/json; charset=utf-8"},
	"dxf":        {kind: "cad", mime: "application/json; charset=utf-8"},
	"dwg":        {kind: "cad", mime: "application/json; charset=utf-8"},
	"epub":       {kind: "epub", mime: "application/json; charset=utf-8"},
	"mp3":        {kind: "audio", mime: "audio/mpeg"},
	"wav":        {kind: "audio", mime: "audio/wav"},
	"m4a":        {kind: "audio", mime: "audio/mp4"},
	"mp4":        {kind: "video", mime: "video/mp4"},
	"webm":       {kind: "video", mime: "video/webm"},
}

func FormatOf(name string) (string, bool) {
	lower := strings.ToLower(name)
	if strings.HasSuffix(lower, ".tar.gz") {
		return "tgz", true
	}
	ext := strings.TrimPrefix(filepath.Ext(lower), ".")
	switch ext {
	case "jpeg":
		ext = "jpg"
	case "tiff":
		ext = "tif"
	case "gzip":
		ext = "gz"
	}
	_, supported := formats[ext]
	return ext, supported
}

func IsArchiveFormat(format string) bool {
	return archive.IsFormat(format)
}

func (j Job) IsArchive() bool {
	return IsArchiveFormat(j.Format)
}

func IsEmailFormat(format string) bool {
	return email.IsFormat(format)
}

func (j Job) IsEmail() bool {
	return IsEmailFormat(j.Format)
}

func (j Job) RetainsSource() bool {
	return j.IsArchive() || j.IsEmail() || (office.IsOfficeSpreadsheetFormat(j.Format) && !j.IsImageStream())
}

// RequiresRetainedSource reports whether a missing retained source file invalidates
// the ready job (archives/emails cannot extract children without it; legacy cached
// spreadsheets without retained sources stay readable, just without mode switching).
func (j Job) RequiresRetainedSource() bool {
	return j.IsArchive() || j.IsEmail()
}

func IsOfficeSpreadsheetFormat(format string) bool {
	return office.IsOfficeSpreadsheetFormat(format)
}

func SupportsImageStream(format string) bool {
	return format == "pdf" || formats[format].kind == "office"
}

func (j Job) IsImageStream() bool {
	return pdfimage.IsProfile(j.Profile)
}

func (j Job) Mode() string {
	switch {
	case j.IsImageStream():
		return ModeImage
	case j.isWorkbook():
		return ModeGrid
	case j.Kind() == "pdf":
		return ModePDF
	default:
		return ""
	}
}

func (j Job) isWorkbook() bool {
	return office.IsSpreadsheetFormat(j.Format) && office.IsWorkbookProfile(j.Profile)
}

func (j Job) isImagePages() bool {
	return j.Format == "tif" && j.Profile == imaging.PagesProfile
}

func classifyEntry(filename string) (format, kind string, isArchive, supported bool) {
	format, supported = FormatOf(filename)
	if !supported {
		return "", "", false, false
	}
	if office.IsSpreadsheetFormat(format) {
		kind = "spreadsheet"
	} else {
		kind = formats[format].kind
		if kind == "office" {
			kind = "pdf"
		}
	}
	return format, kind, IsArchiveFormat(format), true
}

func (j Job) Kind() string {
	if j.IsImageStream() {
		return "image-stream"
	}
	if j.isWorkbook() {
		return "spreadsheet"
	}
	kind := formats[j.Format].kind
	if kind == "office" {
		return "pdf"
	}
	return kind
}

func IsMediaFormat(format string) bool {
	kind := formats[format].kind
	return kind == "audio" || kind == "video"
}

func (j Job) IsMedia() bool {
	return IsMediaFormat(j.Format)
}

func (j Job) ContentType() string {
	if j.IsImageStream() || j.isWorkbook() || j.isImagePages() {
		return "application/json; charset=utf-8"
	}
	return formats[j.Format].mime
}

func (j Job) ArtifactName() string {
	if j.IsArchive() {
		base := j.Name
		if strings.HasSuffix(strings.ToLower(base), ".tar.gz") {
			base = base[:len(base)-len(".tar.gz")]
		} else {
			base = strings.TrimSuffix(base, filepath.Ext(base))
		}
		return base + ".json"
	}
	if j.IsImageStream() || j.isWorkbook() || j.isImagePages() || j.ContentType() == "application/json; charset=utf-8" {
		return strings.TrimSuffix(j.Name, filepath.Ext(j.Name)) + ".json"
	}
	switch {
	case formats[j.Format].kind == "office":
		return strings.TrimSuffix(j.Name, filepath.Ext(j.Name)) + ".pdf"
	case j.Format == "tif" || j.Format == "ico" || j.Format == "tga":
		return strings.TrimSuffix(j.Name, filepath.Ext(j.Name)) + ".png"
	default:
		return j.Name
	}
}

func isRTF(f *os.File) bool {
	var header [5]byte
	_, err := f.ReadAt(header[:], 0)
	return err == nil && string(header[:]) == "{\\rtf"
}

func validateOffice(f *os.File, ext string) error {
	if ext == "rtf" {
		if !isRTF(f) {
			return errors.New("invalid RTF header")
		}
		return nil
	}
	switch ext {
	case "wmf":
		return office.ValidateWMF(f)
	case "emf":
		return office.ValidateEMF(f)
	case "fodt", "fods", "fodp":
		return office.ValidateFlatODF(f, formats[ext].odfType)
	case "doc", "dot":
		// Many business/OA systems export RTF content with a .doc/.dot extension.
		if isRTF(f) {
			return nil
		}
		return office.ValidateLegacyOffice(f, "doc")
	case "xls", "xlt":
		return office.ValidateLegacyOffice(f, "xls")
	case "ppt", "pot":
		return office.ValidateLegacyOffice(f, "ppt")
	case "wps", "wpt":
		if isRTF(f) {
			return nil
		}
		if office.HasOLEHeader(f) {
			if office.IsOOXMLEncryptedOLE(f) {
				return ErrFilePassword
			}
			return office.ValidateLegacyOffice(f, "doc")
		}
	case "et", "ett":
		if office.HasOLEHeader(f) {
			if office.IsOOXMLEncryptedOLE(f) {
				return ErrFilePassword
			}
			return office.ValidateLegacyOffice(f, "xls")
		}
	case "dps", "dpt":
		if office.HasOLEHeader(f) {
			if office.IsOOXMLEncryptedOLE(f) {
				return ErrFilePassword
			}
			return office.ValidateLegacyOffice(f, "ppt")
		}
	default:
		if formats[ext].officeEntry != "" && office.HasOLEHeader(f) && office.IsOOXMLEncryptedOLE(f) {
			return ErrFilePassword
		}
	}

	info, err := f.Stat()
	if err != nil {
		return err
	}
	archive, err := zip.NewReader(f, info.Size())
	if err != nil {
		return err
	}
	const maxExpanded = 256 << 20
	if len(archive.File) > 10_000 {
		return errors.New("too many office package entries")
	}
	var total uint64
	entries := make(map[string]*zip.File, len(archive.File))
	for _, f := range archive.File {
		if f.UncompressedSize64 > maxExpanded-total {
			return errors.New("office package exceeds expanded size limit")
		}
		total += f.UncompressedSize64
		if _, exists := entries[f.Name]; exists {
			return errors.New("duplicate office package entry")
		}
		entries[f.Name] = f
	}
	format := formats[ext]
	if format.officeEntry != "" {
		if entries[format.officeEntry] == nil || entries["[Content_Types].xml"] == nil {
			return errors.New("missing OOXML package entries")
		}
		return nil
	}
	if entries["mimetype"] == nil || entries["content.xml"] == nil {
		return errors.New("missing ODF package entries")
	}
	reader, err := entries["mimetype"].Open()
	if err != nil {
		return err
	}
	defer reader.Close()
	body, err := io.ReadAll(io.LimitReader(reader, 128))
	if err != nil || string(body) != "application/vnd.oasis.opendocument."+format.odfType {
		return errors.New("unexpected ODF media type")
	}
	return nil
}

func validateArtifact(ctx context.Context, f *os.File, ext string) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	switch formats[ext].kind {
	case "pdf", "office":
		return validatePDF(ctx, f)
	case "image":
		if ext == "svg" {
			return imaging.ValidateSVG(ctx, f)
		}
		config, kind, err := image.DecodeConfig(f)
		expected := ext
		switch ext {
		case "jpg":
			expected = "jpeg"
		case "tif", "ico", "tga":
			expected = "png"
		}
		if err != nil || kind != expected || !imaging.ValidDimensions(config.Width, config.Height) {
			return imaging.ErrInvalid
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		_, _, err = image.Decode(f)
		return err
	case "text":
		reader := bufio.NewReader(f)
		for {
			r, size, err := reader.ReadRune()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			if (r == utf8.RuneError && size == 1) ||
				(unicode.IsControl(r) && r != '\t' && r != '\r' && r != '\n' && r != '\f') {
				return errors.New("expected UTF-8 plain text")
			}
		}
	case "audio", "video":
		return media.Validate(ctx, f, ext)
	default:
		return fmt.Errorf("unsupported format: %s", ext)
	}
}

func init() {
	api.DisableConfigDir()
}

func isPDFEncryptedError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "please provide the correct password") ||
		strings.Contains(lower, "wrong password") ||
		strings.Contains(lower, "encrypted")
}

func validatePDF(c context.Context, f *os.File) (err error) {
	defer func() {
		if failure := recover(); failure != nil {
			err = fmt.Errorf("PDF parser failed: %v", failure)
		}
	}()

	conf := model.NewDefaultConfiguration()
	conf.ValidationMode = model.ValidationRelaxed
	ctx, err := api.ReadContext(c, f, conf)
	if err != nil {
		if isPDFEncryptedError(err) {
			return ErrPDFEncrypted
		}
		return err
	}
	if ctx.Encrypt != nil {
		return ErrPDFEncrypted
	}
	ignoreInvalidPDFInfoDates(ctx)
	if err := api.ValidateContext(c, ctx); err != nil {
		if isPDFEncryptedError(err) {
			return ErrPDFEncrypted
		}
		return err
	}
	if ctx.PageCount == 0 {
		return errors.New("expected a PDF with at least one page")
	}
	return nil
}

func ignoreInvalidPDFInfoDates(ctx *model.Context) {
	if ctx.Info == nil {
		return
	}
	info, err := ctx.DereferenceDict(*ctx.Info)
	if err != nil {
		return // Leave malformed objects to the full structural validator.
	}
	for _, key := range []string{"CreationDate", "ModDate"} {
		value, err := ctx.DereferenceStringOrHexLiteral(info[key], model.V10, nil)
		if err != nil || value == "" {
			continue
		}
		if _, valid := types.DateTime(value, true); !valid {
			// pdfcpu's XMP/Info ordering check rejects malformed dates even in relaxed mode.
			// Omit only these optional fields in memory; the published PDF stays unchanged.
			delete(info, key)
		}
	}
}
