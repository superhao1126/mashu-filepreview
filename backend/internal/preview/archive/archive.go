package archive

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bodgit/sevenzip"
	"github.com/nwaples/rardecode/v2"
	"github.com/ulikunitz/xz/lzma"
	"golang.org/x/text/encoding/simplifiedchinese"

	"file-preview/backend/internal/preview/common"
)

const (
	Profile               = "archive-tree-v1"
	maxArchiveEntries     = 5_000
	MaxEntrySize          = 50 << 20
	maxArchiveTotalSize   = 256 << 20
	maxArchivePathDepth   = 32
	MaxNestingDepth       = 3
	maxArchiveTreeBytes   = 8 << 20
	maxArchiveDictSize    = 64 << 20
	maxArchiveRatio       = 200
	archiveRatioThreshold = 1 << 20
)

func init() {
	// Register bounded 7zAES decompressor: empty passwords immediately reject with ErrArchiveEncrypted,
	// while non-empty passwords perform bounded SHA-256 KDF + AES-256-CBC decryption.
	sevenzip.RegisterDecompressor([]byte{0x06, 0xf1, 0x07, 0x01}, newBoundedSevenZipAES)
	// Enforce bounded dictionary sizes for 7z LZMA and LZMA2 streams to block OOM bombs.
	sevenzip.RegisterDecompressor([]byte{0x03, 0x01, 0x01}, boundedSevenZipLZMA)
	sevenzip.RegisterDecompressor([]byte{0x21}, boundedSevenZipLZMA2)
}

type wrappedReadCloser struct {
	r io.Reader
	c io.Closer
}

func (w *wrappedReadCloser) Read(p []byte) (int, error) {
	return w.r.Read(p)
}

func (w *wrappedReadCloser) Close() error {
	return w.c.Close()
}

type prefixByteReader struct {
	prefix *bytes.Buffer
	br     io.ByteReader
	mr     io.Reader
}

func (p *prefixByteReader) Read(buf []byte) (int, error) {
	return p.mr.Read(buf)
}

func (p *prefixByteReader) ReadByte() (byte, error) {
	if p.prefix.Len() > 0 {
		return p.prefix.ReadByte()
	}
	return p.br.ReadByte()
}

func boundedSevenZipLZMA(props []byte, uncompressed uint64, readers []io.ReadCloser) (io.ReadCloser, error) {
	if len(readers) != 1 {
		return nil, errors.New("lzma: need exactly one reader")
	}
	if len(props) != 5 {
		return nil, errors.New("lzma: invalid properties")
	}
	dictSize := binary.LittleEndian.Uint32(props[1:5])
	if dictSize > maxArchiveDictSize {
		return nil, common.ErrArchiveTooLarge
	}
	hdr := bytes.NewBuffer(make([]byte, 0, 13))
	hdr.Write(props)
	_ = binary.Write(hdr, binary.LittleEndian, uncompressed)
	var src io.Reader = io.MultiReader(hdr, readers[0])
	if br, ok := readers[0].(io.ByteReader); ok {
		src = &prefixByteReader{prefix: hdr, br: br, mr: src}
	}
	dictCap := max(int(dictSize), 4096)
	lr, err := lzma.ReaderConfig{DictCap: dictCap}.NewReader(src)
	if err != nil {
		return nil, err
	}
	return &wrappedReadCloser{r: lr, c: readers[0]}, nil
}

func boundedSevenZipLZMA2(props []byte, _ uint64, readers []io.ReadCloser) (io.ReadCloser, error) {
	if len(readers) != 1 {
		return nil, errors.New("lzma2: need exactly one reader")
	}
	if len(props) != 1 || props[0] > 40 {
		return nil, errors.New("lzma2: invalid properties")
	}
	if props[0] == 40 {
		return nil, common.ErrArchiveTooLarge
	}
	dictCap := (2 | (int(props[0]) & 1)) << (props[0]/2 + 11)
	if dictCap <= 0 || dictCap > maxArchiveDictSize {
		return nil, common.ErrArchiveTooLarge
	}
	cfg := lzma.Reader2Config{DictCap: dictCap}
	if err := cfg.Verify(); err != nil {
		return nil, err
	}
	lr, err := cfg.NewReader2(readers[0])
	if err != nil {
		return nil, err
	}
	return &wrappedReadCloser{r: lr, c: readers[0]}, nil
}

func IsFormat(format string) bool {
	switch format {
	case "zip", "jar", "tar", "gz", "tgz", "7z", "rar":
		return true
	default:
		return false
	}
}

func ProfileForDepth(depth int) string {
	if depth <= 0 {
		return Profile
	}
	return fmt.Sprintf("%s:d%d", Profile, depth)
}

func DepthOf(profile string) int {
	for _, prefix := range []string{Profile + ":u:d", Profile + ":d"} {
		if rest, ok := strings.CutPrefix(profile, prefix); ok && rest != "" {
			if d, err := strconv.Atoi(rest); err == nil && d >= 0 {
				return d
			}
		}
	}
	return 0
}

// Tree is serialized as the artifact JSON for archive preview jobs.
type Tree struct {
	Format       string  `json:"format"`
	ArchiveSize  int64   `json:"archive_size"`
	TotalEntries int     `json:"total_entries"`
	TotalFiles   int     `json:"total_files"`
	TotalDirs    int     `json:"total_dirs"`
	TotalSize    int64   `json:"total_size"`
	Depth        int     `json:"depth"`
	MaxDepth     int     `json:"max_depth"`
	Entries      []*Node `json:"entries"`
}

// Node represents a directory or file inside an archive tree.
type Node struct {
	Path           string  `json:"path"`
	Name           string  `json:"name"`
	Dir            bool    `json:"dir"`
	Size           int64   `json:"size"`
	CompressedSize *int64  `json:"compressed_size,omitempty"`
	Format         string  `json:"format,omitempty"`
	Kind           string  `json:"kind,omitempty"`
	Previewable    bool    `json:"previewable"`
	Reason         string  `json:"reason,omitempty"`
	ModifiedAt     string  `json:"modified_at,omitempty"`
	Children       []*Node `json:"children,omitempty"`
}

type archiveEntry struct {
	path           string
	dir            bool
	symlink        bool
	size           int64
	compressedSize *int64
	modTime        time.Time
}

func int64Ptr(v int64) *int64 {
	return &v
}

func Render(ctx context.Context, input *os.File, format, outerName string, depth int, output io.Writer, maxEntry, maxArtifact int64, classify common.EntryClassifier) (int64, error) {
	return renderArchive(ctx, input, format, format, outerName, depth, output, maxEntry, maxArtifact, classify)
}

// RenderUnlocked renders a tree for an archive previously decrypted into a normalized plain ZIP
// container while preserving the original format label (e.g. "7z" or "rar") in the tree metadata.
func RenderUnlocked(ctx context.Context, input *os.File, displayFormat, outerName string, depth int, output io.Writer, maxEntry, maxArtifact int64, classify common.EntryClassifier) (int64, error) {
	return renderArchive(ctx, input, displayFormat, "zip", outerName, depth, output, maxEntry, maxArtifact, classify)
}

func renderArchive(ctx context.Context, input *os.File, displayFormat, containerFormat, outerName string, depth int, output io.Writer, maxEntry, maxArtifact int64, classify common.EntryClassifier) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if depth > MaxNestingDepth {
		return 0, common.ErrArchiveTooDeep
	}
	info, err := input.Stat()
	if err != nil {
		return 0, err
	}
	fileSize := info.Size()
	if fileSize <= 0 {
		return 0, errors.New("empty archive")
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}

	entryLimit := min(maxEntry, int64(MaxEntrySize))
	if entryLimit <= 0 {
		entryLimit = MaxEntrySize
	}

	var items []archiveEntry
	switch containerFormat {
	case "zip", "jar":
		items, err = inspectZIP(ctx, input, fileSize, entryLimit)
	case "tar":
		items, err = inspectTAR(ctx, input, fileSize, false, entryLimit)
	case "tgz":
		items, err = inspectTGZ(ctx, input, fileSize, entryLimit)
	case "gz":
		items, err = inspectGZ(ctx, input, outerName, fileSize, entryLimit)
	case "7z":
		items, err = inspect7Z(ctx, input, fileSize, entryLimit)
	case "rar":
		items, err = inspectRAR(ctx, input, fileSize, entryLimit)
	default:
		return 0, fmt.Errorf("unsupported archive format: %s", containerFormat)
	}
	if err != nil {
		return 0, err
	}

	tree := buildArchiveTree(displayFormat, fileSize, depth, entryLimit, items, classify)
	limit := min(maxArtifact, int64(maxArchiveTreeBytes))
	writer := &common.BoundedWriter{W: output, Remaining: limit}
	if err := json.NewEncoder(writer).Encode(tree); err != nil {
		if errors.Is(err, common.ErrUploadTooLarge) {
			return 0, common.ErrArchiveTooLarge
		}
		return 0, err
	}
	return limit - writer.Remaining, nil
}

func buildArchiveTree(format string, archiveSize int64, depth int, entryLimit int64, items []archiveEntry, classify common.EntryClassifier) Tree {
	tree := Tree{
		Format:      format,
		ArchiveSize: archiveSize,
		Depth:       depth,
		MaxDepth:    MaxNestingDepth,
		Entries:     []*Node{},
	}

	dirs := make(map[string]*Node)
	files := make(map[string]*Node)

	ensureDir := func(dirPath string) *Node {
		if node, ok := dirs[dirPath]; ok {
			return node
		}
		parts := strings.Split(dirPath, "/")
		var parent *Node
		cur := ""
		for _, part := range parts {
			if cur == "" {
				cur = part
			} else {
				cur += "/" + part
			}
			node, ok := dirs[cur]
			if !ok {
				node = &Node{
					Path:        cur,
					Name:        part,
					Dir:         true,
					Previewable: false,
					Children:    []*Node{},
				}
				dirs[cur] = node
				tree.TotalDirs++
				if parent == nil {
					tree.Entries = append(tree.Entries, node)
				} else {
					parent.Children = append(parent.Children, node)
				}
			}
			parent = node
		}
		return parent
	}

	for _, item := range items {
		if item.dir {
			node := ensureDir(item.path)
			if node.ModifiedAt == "" && validArchiveModTime(item.modTime) {
				node.ModifiedAt = item.modTime.UTC().Format(time.RFC3339)
			}
			continue
		}
		if _, exists := files[item.path]; exists {
			continue
		}
		if _, isDir := dirs[item.path]; isDir {
			continue
		}
		dirPart, baseName := splitArchiveParent(item.path)
		var parent *Node
		if dirPart != "" {
			parent = ensureDir(dirPart)
		}

		node := &Node{
			Path:           item.path,
			Name:           baseName,
			Dir:            false,
			Size:           item.size,
			CompressedSize: item.compressedSize,
		}
		if validArchiveModTime(item.modTime) {
			node.ModifiedAt = item.modTime.UTC().Format(time.RFC3339)
		}
		classifyArchiveFileNode(node, item.symlink, depth, entryLimit, classify)

		files[item.path] = node
		tree.TotalFiles++
		tree.TotalSize += item.size
		if parent == nil {
			tree.Entries = append(tree.Entries, node)
		} else {
			parent.Children = append(parent.Children, node)
		}
	}

	sortArchiveNodes(tree.Entries)
	tree.TotalEntries = tree.TotalDirs + tree.TotalFiles
	return tree
}

func classifyArchiveFileNode(node *Node, symlink bool, depth int, entryLimit int64, classify common.EntryClassifier) {
	if symlink {
		node.Previewable = false
		node.Reason = "symlink"
		return
	}
	if classify == nil {
		node.Previewable = false
		node.Reason = "unsupported_format"
		return
	}
	fmtName, kind, isArchive, supported := classify(node.Name)
	if !supported {
		node.Previewable = false
		node.Reason = "unsupported_format"
		return
	}
	node.Format = fmtName
	node.Kind = kind
	switch {
	case node.Size <= 0:
		node.Previewable = false
		node.Reason = "empty_file"
	case node.Size > entryLimit:
		node.Previewable = false
		node.Reason = "too_large"
	case isArchive && depth >= MaxNestingDepth:
		node.Previewable = false
		node.Reason = "nesting_limit"
	default:
		node.Previewable = true
	}
}

func sortArchiveNodes(nodes []*Node) {
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].Dir != nodes[j].Dir {
			return nodes[i].Dir
		}
		li, lj := strings.ToLower(nodes[i].Name), strings.ToLower(nodes[j].Name)
		if li != lj {
			return li < lj
		}
		return nodes[i].Name < nodes[j].Name
	})
	for _, n := range nodes {
		if len(n.Children) > 0 {
			sortArchiveNodes(n.Children)
		}
	}
}

func splitArchiveParent(p string) (dir, base string) {
	idx := strings.LastIndexByte(p, '/')
	if idx < 0 {
		return "", p
	}
	return p[:idx], p[idx+1:]
}

func validArchiveModTime(t time.Time) bool {
	return !t.IsZero() && t.Year() >= 1980 && t.Year() <= 2100
}

// decodeArchiveName decodes archive member names from UTF-8 or GB18030/GBK.
func decodeArchiveName(raw []byte, forceUTF8 bool) (string, error) {
	if len(raw) == 0 || bytes.IndexByte(raw, 0) >= 0 {
		return "", common.ErrArchiveUnsafePath
	}
	if forceUTF8 {
		s := string(raw)
		if !utf8.ValidString(s) || hasControlOrInvalidRune(s) {
			return "", common.ErrArchiveUnsafePath
		}
		return s, nil
	}
	if isPureASCII(raw) {
		s := string(raw)
		if hasControlOrInvalidRune(s) {
			return "", common.ErrArchiveUnsafePath
		}
		return s, nil
	}
	if utf8.Valid(raw) {
		s := string(raw)
		if !hasControlOrInvalidRune(s) && !looksLikeGBKMasqueradingAsUTF8(raw, s) {
			return s, nil
		}
	}
	decoded, err := simplifiedchinese.GB18030.NewDecoder().Bytes(raw)
	if err != nil || len(decoded) == 0 || !utf8.Valid(decoded) {
		return "", common.ErrArchiveUnsafePath
	}
	s := string(decoded)
	if strings.ContainsRune(s, utf8.RuneError) || hasControlOrInvalidRune(s) {
		return "", common.ErrArchiveUnsafePath
	}
	return s, nil
}

func isPureASCII(b []byte) bool {
	for _, c := range b {
		if c >= 0x80 {
			return false
		}
	}
	return true
}

func hasControlOrInvalidRune(s string) bool {
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if (r == utf8.RuneError && size == 1) || unicode.IsControl(r) {
			return true
		}
		i += size
	}
	return false
}

// looksLikeGBKMasqueradingAsUTF8 catches rare GBK filenames (e.g. "路.txt" = C2 B7)
// whose bytes accidentally form valid 2-byte UTF-8 punctuation/non-Latin characters
// when the archive creator did not set a UTF-8 flag.
func looksLikeGBKMasqueradingAsUTF8(raw []byte, asUTF8 string) bool {
	hasThreeOrFourByte := false
	hasSuspiciousTwoByte := false
	for _, r := range asUTF8 {
		if r >= 0x0800 {
			hasThreeOrFourByte = true
			break
		}
		if (r >= 0x0080 && r <= 0x00BF) || (r >= 0x0250 && r <= 0x07FF) {
			hasSuspiciousTwoByte = true
		}
	}
	if hasThreeOrFourByte || !hasSuspiciousTwoByte {
		return false
	}
	decoded, err := simplifiedchinese.GB18030.NewDecoder().Bytes(raw)
	if err != nil || !utf8.Valid(decoded) || bytes.ContainsRune(decoded, utf8.RuneError) {
		return false
	}
	for _, r := range string(decoded) {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

// ZipEntryName prefers Info-ZIP Unicode Path Extra Field (0x7075), then UTF-8 / GB18030.
func ZipEntryName(f *zip.File) (string, error) {
	if name, ok := parseZipUnicodePathExtra(f.Extra, f.Name); ok {
		return name, nil
	}
	utf8Flag := (f.Flags & 0x800) != 0
	return decodeArchiveName([]byte(f.Name), utf8Flag)
}

func parseZipUnicodePathExtra(extra []byte, rawName string) (string, bool) {
	if len(extra) < 4 {
		return "", false
	}
	wantCRC := crc32.ChecksumIEEE([]byte(rawName))
	for i := 0; i+4 <= len(extra); {
		headerID := binary.LittleEndian.Uint16(extra[i : i+2])
		dataSize := int(binary.LittleEndian.Uint16(extra[i+2 : i+4]))
		i += 4
		if dataSize < 0 || i+dataSize > len(extra) {
			break
		}
		payload := extra[i : i+dataSize]
		i += dataSize
		if headerID != 0x7075 || len(payload) < 6 || payload[0] != 1 {
			continue
		}
		gotCRC := binary.LittleEndian.Uint32(payload[1:5])
		if gotCRC != wantCRC {
			continue
		}
		u := string(payload[5:])
		if utf8.ValidString(u) && !hasControlOrInvalidRune(u) && !strings.ContainsRune(u, 0) {
			return u, true
		}
	}
	return "", false
}

func HasZipExtraField(extra []byte, targetID uint16) bool {
	for i := 0; i+4 <= len(extra); {
		headerID := binary.LittleEndian.Uint16(extra[i : i+2])
		dataSize := int(binary.LittleEndian.Uint16(extra[i+2 : i+4]))
		i += 4
		if dataSize < 0 || i+dataSize > len(extra) {
			break
		}
		if headerID == targetID {
			return true
		}
		i += dataSize
	}
	return false
}

// ValidatePath blocks Zip Slip (.., leading / or \, drive letters, NUL, controls)
// and enforces directory nesting depth. It returns ("", true, nil) only for a benign "." / "./" root marker.
func ValidatePath(raw string) (normalized string, isDirHint bool, err error) {
	if raw == "" || !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) || hasControlOrInvalidRune(raw) {
		return "", false, common.ErrArchiveUnsafePath
	}
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "\\") {
		return "", false, common.ErrArchiveUnsafePath
	}
	if len(raw) >= 2 && ((raw[0] >= 'a' && raw[0] <= 'z') || (raw[0] >= 'A' && raw[0] <= 'Z')) && raw[1] == ':' {
		return "", false, common.ErrArchiveUnsafePath
	}
	slashed := strings.ReplaceAll(raw, "\\", "/")
	isDirHint = strings.HasSuffix(slashed, "/")
	trimmed := strings.TrimSuffix(slashed, "/")
	if trimmed == "." {
		return "", true, nil
	}

	parts := strings.Split(trimmed, "/")
	clean := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == ".." {
			return "", false, common.ErrArchiveUnsafePath
		}
		if seg == "" || seg == "." {
			continue
		}
		if len(seg) > 255 {
			return "", false, common.ErrArchiveUnsafePath
		}
		clean = append(clean, seg)
	}
	if len(clean) == 0 {
		return "", false, common.ErrArchiveUnsafePath
	}
	if len(clean) > maxArchivePathDepth {
		return "", false, common.ErrArchiveTooDeep
	}
	normalized = strings.Join(clean, "/")
	if len(normalized) > 1024 {
		return "", false, common.ErrArchiveUnsafePath
	}
	return normalized, isDirHint, nil
}

// validateLinkTarget rejects absolute or escaping symlink/hardlink targets.
func validateLinkTarget(linkPath, target string) error {
	if target == "" || !utf8.ValidString(target) || strings.ContainsRune(target, 0) || hasControlOrInvalidRune(target) {
		return common.ErrArchiveUnsafePath
	}
	if strings.HasPrefix(target, "/") || strings.HasPrefix(target, "\\") {
		return common.ErrArchiveUnsafePath
	}
	if len(target) >= 2 && ((target[0] >= 'a' && target[0] <= 'z') || (target[0] >= 'A' && target[0] <= 'Z')) && target[1] == ':' {
		return common.ErrArchiveUnsafePath
	}
	parentDir, _ := splitArchiveParent(linkPath)
	var stack []string
	if parentDir != "" {
		stack = strings.Split(parentDir, "/")
	}
	for _, seg := range strings.Split(strings.ReplaceAll(target, "\\", "/"), "/") {
		switch seg {
		case "", ".":
			continue
		case "..":
			if len(stack) == 0 {
				return common.ErrArchiveUnsafePath
			}
			stack = stack[:len(stack)-1]
		default:
			stack = append(stack, seg)
		}
	}
	return nil
}

func checkExpansionRatio(uncompressed, compressed int64) error {
	if uncompressed <= archiveRatioThreshold {
		return nil
	}
	if compressed <= 0 || uncompressed/compressed > maxArchiveRatio {
		return common.ErrArchiveTooLarge
	}
	return nil
}

type boundedStreamReader struct {
	ctx            context.Context
	r              io.Reader
	remaining      int64
	readTotal      int64
	compressedSize int64
	checkRatio     bool
	reads          int
}

func (b *boundedStreamReader) Read(p []byte) (int, error) {
	b.reads++
	if b.reads&0x3f == 0 {
		if err := b.ctx.Err(); err != nil {
			return 0, err
		}
	}
	if b.remaining <= 0 {
		var probe [1]byte
		n, err := b.r.Read(probe[:])
		if n > 0 {
			return 0, common.ErrArchiveTooLarge
		}
		if err == nil {
			return 0, common.ErrArchiveTooLarge
		}
		return 0, err
	}
	if int64(len(p)) > b.remaining {
		p = p[:b.remaining]
	}
	n, err := b.r.Read(p)
	b.remaining -= int64(n)
	b.readTotal += int64(n)
	if b.checkRatio && n > 0 {
		if ratioErr := checkExpansionRatio(b.readTotal, b.compressedSize); ratioErr != nil {
			return n, ratioErr
		}
	}
	return n, err
}

func inspectZIP(ctx context.Context, input *os.File, fileSize, maxEntry int64) ([]archiveEntry, error) {
	zr, err := zip.NewReader(input, fileSize)
	if err != nil {
		return nil, err
	}
	if len(zr.File) > maxArchiveEntries {
		return nil, common.ErrArchiveTooLarge
	}

	var total uint64
	items := make([]archiveEntry, 0, len(zr.File))
	for i, f := range zr.File {
		if i&0xff == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if (f.Flags&0x1) != 0 || f.Method == 99 || HasZipExtraField(f.Extra, 0x9901) {
			return nil, common.ErrArchiveEncrypted
		}
		name, err := ZipEntryName(f)
		if err != nil {
			return nil, err
		}
		normalized, isDirHint, err := ValidatePath(name)
		if err != nil {
			return nil, err
		}
		if normalized == "" {
			continue
		}
		isDir := f.FileInfo().IsDir() || isDirHint
		isSymlink := f.Mode()&os.ModeSymlink != 0
		if isSymlink {
			if f.UncompressedSize64 > 4096 {
				return nil, common.ErrArchiveUnsafePath
			}
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			rawTarget, readErr := io.ReadAll(io.LimitReader(rc, 4097))
			rc.Close()
			if readErr != nil || len(rawTarget) > 4096 {
				return nil, common.ErrArchiveUnsafePath
			}
			targetStr, err := decodeArchiveName(rawTarget, (f.Flags&0x800) != 0)
			if err != nil {
				return nil, common.ErrArchiveUnsafePath
			}
			if err := validateLinkTarget(normalized, targetStr); err != nil {
				return nil, err
			}
			items = append(items, archiveEntry{
				path:    normalized,
				symlink: true,
				modTime: f.Modified,
			})
			continue
		}
		if isDir {
			items = append(items, archiveEntry{
				path:    normalized,
				dir:     true,
				modTime: f.Modified,
			})
			continue
		}
		if f.UncompressedSize64 > uint64(maxEntry) {
			return nil, common.ErrArchiveTooLarge
		}
		if f.UncompressedSize64 > uint64(maxArchiveTotalSize)-total {
			return nil, common.ErrArchiveTooLarge
		}
		if err := checkExpansionRatio(int64(f.UncompressedSize64), int64(f.CompressedSize64)); err != nil {
			return nil, err
		}
		total += f.UncompressedSize64
		items = append(items, archiveEntry{
			path:           normalized,
			size:           int64(f.UncompressedSize64),
			compressedSize: int64Ptr(int64(f.CompressedSize64)),
			modTime:        f.Modified,
		})
	}
	return items, nil
}

func inspectTAR(ctx context.Context, r io.Reader, compressedSize int64, checkRatio bool, maxEntry int64) ([]archiveEntry, error) {
	streamLimit := int64(maxArchiveTotalSize) + int64(maxArchiveEntries)*4096
	br := &boundedStreamReader{
		ctx:            ctx,
		r:              r,
		remaining:      streamLimit,
		compressedSize: compressedSize,
		checkRatio:     checkRatio,
	}
	tr := tar.NewReader(br)
	var (
		items        []archiveEntry
		entryCount   int
		totalUncomp  int64
	)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		entryCount++
		if entryCount > maxArchiveEntries {
			return nil, common.ErrArchiveTooLarge
		}
		name, err := decodeArchiveName([]byte(hdr.Name), false)
		if err != nil {
			return nil, err
		}
		normalized, isDirHint, err := ValidatePath(name)
		if err != nil {
			return nil, err
		}
		if normalized == "" {
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			items = append(items, archiveEntry{
				path:    normalized,
				dir:     true,
				modTime: hdr.ModTime,
			})
		case tar.TypeSymlink, tar.TypeLink:
			linkName, err := decodeArchiveName([]byte(hdr.Linkname), false)
			if err != nil {
				return nil, common.ErrArchiveUnsafePath
			}
			if err := validateLinkTarget(normalized, linkName); err != nil {
				return nil, err
			}
			items = append(items, archiveEntry{
				path:    normalized,
				symlink: true,
				modTime: hdr.ModTime,
			})
		case tar.TypeReg, tar.TypeRegA:
			if isDirHint {
				items = append(items, archiveEntry{
					path:    normalized,
					dir:     true,
					modTime: hdr.ModTime,
				})
				continue
			}
			if hdr.Size < 0 {
				return nil, errors.New("negative tar entry size")
			}
			if hdr.Size > maxEntry || hdr.Size > maxArchiveTotalSize-totalUncomp {
				return nil, common.ErrArchiveTooLarge
			}
			totalUncomp += hdr.Size
			items = append(items, archiveEntry{
				path:    normalized,
				size:    hdr.Size,
				modTime: hdr.ModTime,
			})
		case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
			// Ignore device/FIFO nodes safely.
			continue
		default:
			continue
		}
	}
	return items, nil
}

func hasGzipMagic(f *os.File) bool {
	var magic [2]byte
	_, err := f.ReadAt(magic[:], 0)
	return err == nil && magic[0] == 0x1f && magic[1] == 0x8b
}

func inspectTGZ(ctx context.Context, input *os.File, fileSize, maxEntry int64) ([]archiveEntry, error) {
	if !hasGzipMagic(input) {
		return nil, errors.New("invalid gzip header")
	}
	gr, err := gzip.NewReader(input)
	if err != nil {
		return nil, err
	}
	defer gr.Close()
	items, err := inspectTAR(ctx, gr, fileSize, true, maxEntry)
	if err != nil {
		return nil, err
	}
	// Drain any remaining tar trailing zero blocks so gzip CRC/trailer is verified.
	drainer := &boundedStreamReader{
		ctx:            ctx,
		r:              gr,
		remaining:      1 << 20,
		compressedSize: fileSize,
		checkRatio:     false,
	}
	if _, err := io.Copy(io.Discard, drainer); err != nil {
		return nil, err
	}
	if err := gr.Close(); err != nil {
		return nil, err
	}
	return items, nil
}

func gzipHeaderRawName(headerName string) []byte {
	// Go's compress/gzip interprets RFC 1952 FNAME bytes as ISO-8859-1 (rune(b)).
	// Recover the raw wire bytes before running UTF-8 / GB18030 detection.
	raw := make([]byte, 0, len(headerName))
	for _, r := range headerName {
		if r > 0xff {
			return []byte(headerName)
		}
		raw = append(raw, byte(r))
	}
	return raw
}

func gzipInnerPath(headerName, outerName string) (string, error) {
	if headerName != "" {
		decoded, err := decodeArchiveName(gzipHeaderRawName(headerName), false)
		if err != nil {
			return "", err
		}
		normalized, isDirHint, err := ValidatePath(decoded)
		if err != nil || normalized == "" || isDirHint {
			return "", common.ErrArchiveUnsafePath
		}
		return normalized, nil
	}
	base := path.Base(strings.ReplaceAll(outerName, "\\", "/"))
	lower := strings.ToLower(base)
	switch {
	case strings.HasSuffix(lower, ".gzip"):
		base = base[:len(base)-len(".gzip")]
	case strings.HasSuffix(lower, ".gz"):
		base = base[:len(base)-len(".gz")]
	}
	if base == "" || base == "." || base == ".." {
		base = "content"
	}
	normalized, isDirHint, err := ValidatePath(base)
	if err != nil || normalized == "" || isDirHint {
		return "", common.ErrArchiveUnsafePath
	}
	return normalized, nil
}

func inspectGZ(ctx context.Context, input *os.File, outerName string, fileSize, maxEntry int64) ([]archiveEntry, error) {
	if !hasGzipMagic(input) {
		return nil, errors.New("invalid gzip header")
	}
	gr, err := gzip.NewReader(input)
	if err != nil {
		return nil, err
	}
	defer gr.Close()
	innerPath, err := gzipInnerPath(gr.Header.Name, outerName)
	if err != nil {
		return nil, err
	}
	limit := min(maxEntry, int64(maxArchiveTotalSize))
	br := &boundedStreamReader{
		ctx:            ctx,
		r:              gr,
		remaining:      limit,
		compressedSize: fileSize,
		checkRatio:     true,
	}
	uncompressed, err := io.Copy(io.Discard, br)
	if err != nil {
		return nil, err
	}
	if err := gr.Close(); err != nil {
		return nil, err
	}
	return []archiveEntry{{
		path:           innerPath,
		size:           uncompressed,
		compressedSize: int64Ptr(fileSize),
		modTime:        gr.Header.ModTime,
	}}, nil
}

func mapSevenZipError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, common.ErrArchiveEncrypted) {
		return common.ErrArchiveEncrypted
	}
	if errors.Is(err, common.ErrArchiveTooLarge) {
		return common.ErrArchiveTooLarge
	}
	var readErr *sevenzip.ReadError
	if errors.As(err, &readErr) && readErr.Encrypted {
		return common.ErrArchiveEncrypted
	}
	return err
}

func inspect7Z(ctx context.Context, input *os.File, fileSize, maxEntry int64) (items []archiveEntry, err error) {
	defer func() {
		if failure := recover(); failure != nil {
			items, err = nil, fmt.Errorf("7z parser failed: %v", failure)
		}
	}()
	var sig [6]byte
	if _, err := input.ReadAt(sig[:], 0); err != nil ||
		!bytes.Equal(sig[:], []byte{0x37, 0x7a, 0xbc, 0xaf, 0x27, 0x1c}) {
		return nil, errors.New("invalid 7z signature")
	}
	zr, err := sevenzip.NewReader(input, fileSize)
	if err != nil {
		return nil, mapSevenZipError(err)
	}
	if len(zr.File) > maxArchiveEntries {
		return nil, common.ErrArchiveTooLarge
	}

	var total uint64
	probedStreams := make(map[int]bool)
	items = make([]archiveEntry, 0, len(zr.File))
	for i, f := range zr.File {
		if i&0xff == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		normalized, isDirHint, err := ValidatePath(f.Name)
		if err != nil {
			return nil, err
		}
		if normalized == "" {
			continue
		}
		isDir := f.FileInfo().IsDir() || isDirHint
		isSymlink := f.Mode()&os.ModeSymlink != 0
		if isDir {
			items = append(items, archiveEntry{
				path:    normalized,
				dir:     true,
				modTime: f.Modified,
			})
			continue
		}
		if isSymlink {
			if f.UncompressedSize > 4096 {
				return nil, common.ErrArchiveUnsafePath
			}
			rc, err := f.Open()
			if err != nil {
				return nil, mapSevenZipError(err)
			}
			rawTarget, readErr := io.ReadAll(io.LimitReader(rc, 4097))
			rc.Close()
			if readErr != nil {
				return nil, mapSevenZipError(readErr)
			}
			if len(rawTarget) > 4096 {
				return nil, common.ErrArchiveUnsafePath
			}
			targetStr, err := decodeArchiveName(rawTarget, false)
			if err != nil {
				return nil, common.ErrArchiveUnsafePath
			}
			if err := validateLinkTarget(normalized, targetStr); err != nil {
				return nil, err
			}
			items = append(items, archiveEntry{
				path:    normalized,
				symlink: true,
				modTime: f.Modified,
			})
			continue
		}
		if f.UncompressedSize > uint64(maxEntry) {
			return nil, common.ErrArchiveTooLarge
		}
		if f.UncompressedSize > uint64(maxArchiveTotalSize)-total {
			return nil, common.ErrArchiveTooLarge
		}
		total += f.UncompressedSize
		// Probe each distinct non-empty stream once so encrypted streams or giant LZMA dicts
		// are rejected immediately during indexing rather than deferring to click-time.
		if f.UncompressedSize > 0 && !probedStreams[f.Stream] {
			probedStreams[f.Stream] = true
			rc, err := f.Open()
			if err != nil {
				return nil, mapSevenZipError(err)
			}
			rc.Close()
		}
		items = append(items, archiveEntry{
			path:    normalized,
			size:    int64(f.UncompressedSize),
			modTime: f.Modified,
		})
	}
	return items, nil
}

func hasRARSignature(f *os.File) bool {
	var sig [8]byte
	n, err := f.ReadAt(sig[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	if n >= 7 && bytes.Equal(sig[:7], []byte{'R', 'a', 'r', '!', 0x1a, 0x07, 0x00}) {
		return true // RAR 1.5 - 4.x
	}
	if n >= 8 && bytes.Equal(sig[:8], []byte{'R', 'a', 'r', '!', 0x1a, 0x07, 0x01, 0x00}) {
		return true // RAR 5.0+
	}
	return false
}

func mapRARError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, rardecode.ErrArchiveEncrypted) ||
		errors.Is(err, rardecode.ErrArchivedFileEncrypted) ||
		errors.Is(err, rardecode.ErrBadPassword) {
		return common.ErrArchiveEncrypted
	}
	if errors.Is(err, rardecode.ErrDictionaryTooLarge) {
		return common.ErrArchiveTooLarge
	}
	return err
}

func inspectRAR(ctx context.Context, input *os.File, fileSize, maxEntry int64) (items []archiveEntry, err error) {
	defer func() {
		if failure := recover(); failure != nil {
			items, err = nil, fmt.Errorf("rar parser failed: %v", failure)
		}
	}()
	if !hasRARSignature(input) {
		return nil, errors.New("invalid RAR signature")
	}
	rr, err := rardecode.NewReader(input, rardecode.MaxDictionarySize(maxArchiveDictSize))
	if err != nil {
		return nil, mapRARError(err)
	}

	var (
		entryCount  int
		totalUncomp int64
	)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		hdr, err := rr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, mapRARError(err)
		}
		if hdr.HeaderEncrypted || hdr.Encrypted {
			return nil, common.ErrArchiveEncrypted
		}
		entryCount++
		if entryCount > maxArchiveEntries {
			return nil, common.ErrArchiveTooLarge
		}
		name, err := decodeArchiveName([]byte(hdr.Name), false)
		if err != nil {
			return nil, err
		}
		normalized, isDirHint, err := ValidatePath(name)
		if err != nil {
			return nil, err
		}
		if normalized == "" {
			continue
		}
		if hdr.LinkType != rardecode.LinkTypeNone || hdr.Mode()&os.ModeSymlink != 0 {
			if hdr.LinkTarget != "" {
				linkTarget, err := decodeArchiveName([]byte(hdr.LinkTarget), false)
				if err != nil {
					return nil, common.ErrArchiveUnsafePath
				}
				if err := validateLinkTarget(normalized, linkTarget); err != nil {
					return nil, err
				}
			}
			items = append(items, archiveEntry{
				path:    normalized,
				symlink: true,
				modTime: hdr.ModificationTime,
			})
			continue
		}
		if hdr.IsDir || isDirHint {
			items = append(items, archiveEntry{
				path:    normalized,
				dir:     true,
				modTime: hdr.ModificationTime,
			})
			continue
		}
		size := hdr.UnPackedSize
		if hdr.UnKnownSize {
			limit := min(maxEntry, maxArchiveTotalSize-totalUncomp)
			br := &boundedStreamReader{
				ctx:            ctx,
				r:              rr,
				remaining:      limit,
				compressedSize: max(hdr.PackedSize, fileSize),
				checkRatio:     true,
			}
			measured, err := io.Copy(io.Discard, br)
			if err != nil {
				return nil, mapRARError(err)
			}
			size = measured
		} else {
			if size < 0 {
				return nil, errors.New("negative RAR entry size")
			}
			if size > maxEntry || size > maxArchiveTotalSize-totalUncomp {
				return nil, common.ErrArchiveTooLarge
			}
			if hdr.PackedSize > 0 {
				if err := checkExpansionRatio(size, hdr.PackedSize); err != nil {
					return nil, err
				}
			} else if size > archiveRatioThreshold {
				if err := checkExpansionRatio(size, fileSize); err != nil {
					return nil, err
				}
			}
		}
		totalUncomp += size
		var compPtr *int64
		if hdr.PackedSize >= 0 && !hdr.Solid {
			compPtr = int64Ptr(hdr.PackedSize)
		}
		items = append(items, archiveEntry{
			path:           normalized,
			size:           size,
			compressedSize: compPtr,
			modTime:        hdr.ModificationTime,
		})
	}
	return items, nil
}

// ExtractEntry streams a single regular file entry from an archive into dst.
func ExtractEntry(ctx context.Context, input *os.File, format, outerName, targetPath string, maxEntry int64, dst io.Writer) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	normalizedTarget, isDirHint, err := ValidatePath(targetPath)
	if err != nil || normalizedTarget == "" || isDirHint {
		return 0, common.ErrArchiveUnsafePath
	}
	info, err := input.Stat()
	if err != nil {
		return 0, err
	}
	fileSize := info.Size()
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	limit := min(maxEntry, int64(MaxEntrySize))

	switch format {
	case "zip", "jar":
		return extractZIPEntry(ctx, input, fileSize, normalizedTarget, limit, dst)
	case "tar":
		return extractTAREntry(ctx, input, fileSize, false, normalizedTarget, limit, dst)
	case "tgz":
		return extractTGZEntry(ctx, input, fileSize, normalizedTarget, limit, dst)
	case "gz":
		return extractGZEntry(ctx, input, outerName, fileSize, normalizedTarget, limit, dst)
	case "7z":
		return extract7ZEntry(ctx, input, fileSize, normalizedTarget, limit, dst)
	case "rar":
		return extractRAREntry(ctx, input, fileSize, normalizedTarget, limit, dst)
	default:
		return 0, common.ErrNotArchive
	}
}

func copyBoundedArchiveEntry(ctx context.Context, src io.Reader, dst io.Writer, maxEntry, compressedSize int64, checkRatio bool) (int64, error) {
	br := &boundedStreamReader{
		ctx:            ctx,
		r:              src,
		remaining:      maxEntry,
		compressedSize: compressedSize,
		checkRatio:     checkRatio,
	}
	n, err := io.Copy(dst, br)
	if err != nil {
		if errors.Is(err, common.ErrArchiveTooLarge) {
			return 0, common.ErrUploadTooLarge
		}
		return 0, err
	}
	if n == 0 {
		return 0, common.ErrEmptyUpload
	}
	return n, nil
}

func extractZIPEntry(ctx context.Context, input *os.File, fileSize int64, target string, maxEntry int64, dst io.Writer) (int64, error) {
	zr, err := zip.NewReader(input, fileSize)
	if err != nil {
		return 0, err
	}
	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		name, err := ZipEntryName(f)
		if err != nil {
			continue
		}
		normalized, isDirHint, err := ValidatePath(name)
		if err != nil || normalized != target {
			continue
		}
		if (f.Flags&0x1) != 0 || f.Method == 99 || HasZipExtraField(f.Extra, 0x9901) {
			return 0, common.ErrArchiveEncrypted
		}
		if f.FileInfo().IsDir() || isDirHint || f.Mode()&os.ModeSymlink != 0 {
			return 0, common.ErrArchiveEntryUnsupported
		}
		if f.UncompressedSize64 > uint64(maxEntry) {
			return 0, common.ErrUploadTooLarge
		}
		rc, err := f.Open()
		if err != nil {
			return 0, err
		}
		defer rc.Close()
		return copyBoundedArchiveEntry(ctx, rc, dst, maxEntry, int64(f.CompressedSize64), true)
	}
	return 0, common.ErrArchiveEntryNotFound
}

func extractTAREntry(ctx context.Context, r io.Reader, compressedSize int64, checkRatio bool, target string, maxEntry int64, dst io.Writer) (int64, error) {
	streamLimit := int64(maxArchiveTotalSize) + int64(maxArchiveEntries)*4096
	br := &boundedStreamReader{
		ctx:            ctx,
		r:              r,
		remaining:      streamLimit,
		compressedSize: compressedSize,
		checkRatio:     checkRatio,
	}
	tr := tar.NewReader(br)
	for count := 0; ; count++ {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return 0, common.ErrArchiveEntryNotFound
		}
		if err != nil {
			return 0, err
		}
		if count >= maxArchiveEntries {
			return 0, common.ErrArchiveTooLarge
		}
		name, err := decodeArchiveName([]byte(hdr.Name), false)
		if err != nil {
			return 0, err
		}
		normalized, isDirHint, err := ValidatePath(name)
		if err != nil || normalized != target {
			continue
		}
		if (hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA) || isDirHint {
			return 0, common.ErrArchiveEntryUnsupported
		}
		if hdr.Size > maxEntry {
			return 0, common.ErrUploadTooLarge
		}
		return copyBoundedArchiveEntry(ctx, tr, dst, maxEntry, compressedSize, false)
	}
}

func extractTGZEntry(ctx context.Context, input *os.File, fileSize int64, target string, maxEntry int64, dst io.Writer) (int64, error) {
	gr, err := gzip.NewReader(input)
	if err != nil {
		return 0, err
	}
	defer gr.Close()
	return extractTAREntry(ctx, gr, fileSize, true, target, maxEntry, dst)
}

func extractGZEntry(ctx context.Context, input *os.File, outerName string, fileSize int64, target string, maxEntry int64, dst io.Writer) (int64, error) {
	gr, err := gzip.NewReader(input)
	if err != nil {
		return 0, err
	}
	defer gr.Close()
	innerPath, err := gzipInnerPath(gr.Header.Name, outerName)
	if err != nil {
		return 0, err
	}
	if innerPath != target {
		return 0, common.ErrArchiveEntryNotFound
	}
	n, err := copyBoundedArchiveEntry(ctx, gr, dst, maxEntry, fileSize, true)
	if err != nil {
		return 0, err
	}
	if err := gr.Close(); err != nil {
		return 0, err
	}
	return n, nil
}

func extract7ZEntry(ctx context.Context, input *os.File, fileSize int64, target string, maxEntry int64, dst io.Writer) (n int64, err error) {
	defer func() {
		if failure := recover(); failure != nil {
			n, err = 0, fmt.Errorf("7z extract failed: %v", failure)
		}
	}()
	zr, err := sevenzip.NewReader(input, fileSize)
	if err != nil {
		return 0, mapSevenZipError(err)
	}
	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		normalized, isDirHint, err := ValidatePath(f.Name)
		if err != nil || normalized != target {
			continue
		}
		if f.FileInfo().IsDir() || isDirHint || f.Mode()&os.ModeSymlink != 0 {
			return 0, common.ErrArchiveEntryUnsupported
		}
		if f.UncompressedSize > uint64(maxEntry) {
			return 0, common.ErrUploadTooLarge
		}
		rc, err := f.Open()
		if err != nil {
			return 0, mapSevenZipError(err)
		}
		defer rc.Close()
		n, err = copyBoundedArchiveEntry(ctx, rc, dst, maxEntry, fileSize, true)
		return n, mapSevenZipError(err)
	}
	return 0, common.ErrArchiveEntryNotFound
}

func extractRAREntry(ctx context.Context, input *os.File, fileSize int64, target string, maxEntry int64, dst io.Writer) (n int64, err error) {
	defer func() {
		if failure := recover(); failure != nil {
			n, err = 0, fmt.Errorf("rar extract failed: %v", failure)
		}
	}()
	rr, err := rardecode.NewReader(input, rardecode.MaxDictionarySize(maxArchiveDictSize))
	if err != nil {
		return 0, mapRARError(err)
	}
	for count := 0; ; count++ {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		hdr, err := rr.Next()
		if errors.Is(err, io.EOF) {
			return 0, common.ErrArchiveEntryNotFound
		}
		if err != nil {
			return 0, mapRARError(err)
		}
		if hdr.HeaderEncrypted || hdr.Encrypted {
			return 0, common.ErrArchiveEncrypted
		}
		if count >= maxArchiveEntries {
			return 0, common.ErrArchiveTooLarge
		}
		name, err := decodeArchiveName([]byte(hdr.Name), false)
		if err != nil {
			return 0, err
		}
		normalized, isDirHint, err := ValidatePath(name)
		if err != nil || normalized != target {
			continue
		}
		if hdr.IsDir || isDirHint || hdr.LinkType != rardecode.LinkTypeNone || hdr.Mode()&os.ModeSymlink != 0 {
			return 0, common.ErrArchiveEntryUnsupported
		}
		if !hdr.UnKnownSize && hdr.UnPackedSize > maxEntry {
			return 0, common.ErrUploadTooLarge
		}
		compSize := fileSize
		if hdr.PackedSize > 0 && !hdr.Solid {
			compSize = hdr.PackedSize
		}
		n, err = copyBoundedArchiveEntry(ctx, rr, dst, maxEntry, compSize, true)
		return n, mapRARError(err)
	}
}
