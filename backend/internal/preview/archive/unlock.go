package archive

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"strings"
	"unicode/utf16"

	"github.com/bodgit/sevenzip"
	"github.com/nwaples/rardecode/v2"
	"golang.org/x/crypto/pbkdf2"

	"file-preview/backend/internal/preview/common"
)

const (
	// Max 7zAES power-of-two KDF cycles (2^22 ~= 4.19M SHA-256 iterations) to block CPU DoS bombs.
	// Standard 7-Zip uses 19 (2^19 = 524,288 iterations).
	maxSevenZipAESCycles = 22
)

// IsUnlockedProfile reports whether profile represents an archive already decrypted
// into a normalized plain ZIP container by UnlockUpload.
func IsUnlockedProfile(profile string) bool {
	return profile == Profile+":u" || strings.HasPrefix(profile, Profile+":u:d")
}

// UnlockedProfileForDepth builds the profile string for a decrypted archive at nesting depth.
func UnlockedProfileForDepth(depth int) string {
	if depth <= 0 {
		return Profile + ":u"
	}
	return fmt.Sprintf("%s:u:d%d", Profile, depth)
}

// boundedSevenZipAES replaces bodgit/sevenzip's default 7zAES decompressor so that:
//   - empty passwords immediately return common.ErrArchiveEncrypted (zero KDF cost);
//   - excessive KDF cycle counts are rejected to prevent CPU exhaustion DoS;
//   - valid non-empty passwords perform standard 7zAES (SHA-256 KDF + AES-256-CBC).
type boundedSevenZipAES struct {
	rc      io.ReadCloser
	salt    []byte
	iv      []byte
	cycles  int
	propErr error
	cbc     cipher.BlockMode
	buf     bytes.Buffer
	closed  bool
}

func newBoundedSevenZipAES(p []byte, _ uint64, readers []io.ReadCloser) (io.ReadCloser, error) {
	if len(readers) != 1 {
		return nil, errors.New("aes7z: need exactly one reader")
	}
	iv := make([]byte, aes.BlockSize)
	a := &boundedSevenZipAES{
		rc: readers[0],
		iv: iv,
	}
	if len(p) == 0 {
		a.propErr = common.ErrFilePassword
		return a, nil
	}
	a.cycles = int(p[0] & 0x3f)
	if p[0]&0xc0 == 0 {
		// 7zAES with neither salt nor IV uses a 1-byte property header and zero IV.
		if len(p) != 1 {
			a.propErr = common.ErrFilePassword
		}
		return a, nil
	}
	if len(p) < 2 {
		a.propErr = common.ErrFilePassword
		return a, nil
	}
	saltLen := int(p[0]>>7&1) + int(p[1]>>4)
	ivLen := int(p[0]>>6&1) + int(p[1]&0x0f)
	if len(p) != 2+saltLen+ivLen || ivLen > aes.BlockSize {
		a.propErr = common.ErrFilePassword
		return a, nil
	}
	copy(a.iv, p[2+saltLen:])
	a.salt = append([]byte(nil), p[2:2+saltLen]...)
	return a, nil
}

func (a *boundedSevenZipAES) Password(pw string) error {
	if pw == "" {
		return common.ErrArchiveEncrypted
	}
	if a.propErr != nil {
		return a.propErr
	}
	if a.cycles != 0x3f && a.cycles > maxSevenZipAESCycles {
		return common.ErrArchiveTooLarge
	}
	key := deriveSevenZipAESKey(pw, a.cycles, a.salt)
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	a.cbc = cipher.NewCBCDecrypter(block, a.iv)
	return nil
}

func (a *boundedSevenZipAES) Read(p []byte) (int, error) {
	if a.closed {
		return 0, errors.New("aes7z: already closed")
	}
	if a.cbc == nil {
		return 0, common.ErrArchiveEncrypted
	}
	var block [aes.BlockSize]byte
	for a.buf.Len() < len(p) {
		n, err := io.ReadFull(a.rc, block[:])
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			if errors.Is(err, io.ErrUnexpectedEOF) && n > 0 {
				return 0, common.ErrFilePassword
			}
			return 0, err
		}
		a.cbc.CryptBlocks(block[:], block[:])
		_, _ = a.buf.Write(block[:])
	}
	n, err := a.buf.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		return n, err
	}
	return n, err
}

func (a *boundedSevenZipAES) Close() error {
	if a.closed {
		return nil
	}
	a.closed = true
	return a.rc.Close()
}

func deriveSevenZipAESKey(password string, cycles int, salt []byte) []byte {
	encoded := utf16.Encode([]rune(password))
	pwBytes := make([]byte, len(encoded)*2)
	for i, u := range encoded {
		binary.LittleEndian.PutUint16(pwBytes[i*2:], u)
	}
	if cycles == 0x3f {
		var key [32]byte
		n := copy(key[:], salt)
		copy(key[n:], pwBytes)
		return key[:]
	}
	h := sha256.New()
	rounds := uint64(1) << uint(cycles)
	var counter [8]byte
	for i := uint64(0); i < rounds; i++ {
		if len(salt) > 0 {
			_, _ = h.Write(salt)
		}
		_, _ = h.Write(pwBytes)
		binary.LittleEndian.PutUint64(counter[:], i)
		_, _ = h.Write(counter[:])
	}
	return h.Sum(nil)
}

// UnlockToZIP checks whether input is an encrypted ZIP/7z/RAR archive and, when encrypted,
// decrypts all safe entries with password into a normalized unencrypted ZIP written to out.
// Returns (false, nil) if the archive is not encrypted so callers can keep the original upload untouched.
func UnlockToZIP(ctx context.Context, input *os.File, format, password string, out io.Writer, maxEntry, maxOutputBytes int64) (unlocked bool, err error) {
	defer func() {
		if recover() != nil {
			unlocked, err = false, common.ErrFilePassword
		}
	}()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if password == "" {
		return false, nil
	}
	info, err := input.Stat()
	if err != nil {
		return false, err
	}
	fileSize := info.Size()
	if fileSize <= 0 {
		return false, nil
	}
	entryLimit := min(maxEntry, int64(MaxEntrySize))
	if entryLimit <= 0 {
		entryLimit = MaxEntrySize
	}

	switch format {
	case "zip", "jar":
		return unlockZIP(ctx, input, fileSize, password, out, entryLimit, maxOutputBytes)
	case "7z":
		return unlock7Z(ctx, input, fileSize, password, out, entryLimit, maxOutputBytes)
	case "rar":
		return unlockRAR(ctx, input, fileSize, password, out, entryLimit, maxOutputBytes)
	default:
		return false, nil
	}
}

func isZIPEntryEncrypted(f *zip.File) bool {
	return (f.Flags&0x1) != 0 || f.Method == 99 || HasZipExtraField(f.Extra, 0x9901)
}

func unlockZIP(ctx context.Context, input *os.File, fileSize int64, password string, out io.Writer, maxEntry, maxOutputBytes int64) (bool, error) {
	zr, err := zip.NewReader(input, fileSize)
	if err != nil {
		return false, nil // Let normal pipeline classify malformed ZIP as invalid_input.
	}
	hasEncrypted := false
	for _, f := range zr.File {
		if isZIPEntryEncrypted(f) {
			hasEncrypted = true
			break
		}
	}
	if !hasEncrypted {
		return false, nil
	}
	if len(zr.File) > maxArchiveEntries {
		return false, common.ErrArchiveTooLarge
	}

	bw := &common.BoundedWriter{W: out, Remaining: maxOutputBytes}
	zw := zip.NewWriter(bw)
	var totalWritten int64
	seen := make(map[string]bool, len(zr.File))

	for i, f := range zr.File {
		if i&0x3f == 0 {
			if err := ctx.Err(); err != nil {
				_ = zw.Close()
				return false, err
			}
		}
		name, err := ZipEntryName(f)
		if err != nil {
			_ = zw.Close()
			return false, err
		}
		normalized, isDirHint, err := ValidatePath(name)
		if err != nil {
			_ = zw.Close()
			return false, err
		}
		if normalized == "" {
			continue
		}
		isDir := f.FileInfo().IsDir() || isDirHint
		if isDir {
			dirPath := normalized + "/"
			if !seen[dirPath] {
				seen[dirPath] = true
				hdr := &zip.FileHeader{Name: dirPath, Method: zip.Store, Modified: f.Modified}
				hdr.SetMode(os.ModeDir | 0755)
				if _, err := zw.CreateHeader(hdr); err != nil {
					_ = zw.Close()
					return false, err
				}
			}
			continue
		}
		if f.Mode()&os.ModeSymlink != 0 {
			// Skip symlinks inside decrypted output after validating no escape, or reject unsafe symlinks.
			_ = zw.Close()
			return false, common.ErrArchiveUnsafePath
		}
		if f.UncompressedSize64 > uint64(maxEntry) {
			_ = zw.Close()
			return false, common.ErrArchiveTooLarge
		}
		if int64(f.UncompressedSize64) > maxArchiveTotalSize-totalWritten {
			_ = zw.Close()
			return false, common.ErrArchiveTooLarge
		}
		if err := checkExpansionRatio(int64(f.UncompressedSize64), int64(f.CompressedSize64)); err != nil {
			_ = zw.Close()
			return false, err
		}

		data, err := readDecryptedZIPEntry(ctx, f, password, maxEntry)
		if err != nil {
			_ = zw.Close()
			return false, err
		}
		if int64(len(data)) > maxArchiveTotalSize-totalWritten {
			_ = zw.Close()
			return false, common.ErrArchiveTooLarge
		}
		if err := checkExpansionRatio(int64(len(data)), int64(f.CompressedSize64)); err != nil {
			_ = zw.Close()
			return false, err
		}
		totalWritten += int64(len(data))
		if seen[normalized] {
			continue
		}
		seen[normalized] = true
		hdr := &zip.FileHeader{Name: normalized, Method: zip.Deflate, Modified: f.Modified}
		hdr.SetMode(0644)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			_ = zw.Close()
			return false, err
		}
		if _, err := w.Write(data); err != nil {
			_ = zw.Close()
			return false, err
		}
	}
	if err := zw.Close(); err != nil {
		if errors.Is(err, common.ErrUploadTooLarge) {
			return false, common.ErrArchiveTooLarge
		}
		return false, err
	}
	return true, nil
}

func readDecryptedZIPEntry(ctx context.Context, f *zip.File, password string, maxEntry int64) ([]byte, error) {
	if !isZIPEntryEncrypted(f) {
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		return readBoundedEntry(ctx, rc, maxEntry)
	}
	if f.Method == 99 || HasZipExtraField(f.Extra, 0x9901) {
		return decryptWinZipAESEntry(ctx, f, password, maxEntry)
	}
	return decryptZipCryptoEntry(ctx, f, password, maxEntry)
}

// parseWinZipAESExtra parses the 0x9901 WinZip AES extra field.
// Format: version (uint16 LE: 1=AE-1, 2=AE-2), vendor ("AE"), strength (1=128,2=192,3=256), actualMethod (uint16 LE).
func parseWinZipAESExtra(extra []byte) (aeVersion uint16, strength byte, actualMethod uint16, ok bool) {
	for i := 0; i+4 <= len(extra); {
		id := binary.LittleEndian.Uint16(extra[i : i+2])
		size := int(binary.LittleEndian.Uint16(extra[i+2 : i+4]))
		i += 4
		if i+size > len(extra) {
			break
		}
		if id == 0x9901 && size >= 7 {
			body := extra[i : i+size]
			if body[2] == 'A' && body[3] == 'E' {
				return binary.LittleEndian.Uint16(body[0:2]), body[4], binary.LittleEndian.Uint16(body[5:7]), true
			}
		}
		i += size
	}
	return 0, 0, 0, false
}

func decryptWinZipAESEntry(ctx context.Context, f *zip.File, password string, maxEntry int64) ([]byte, error) {
	aeVer, strength, method, ok := parseWinZipAESExtra(f.Extra)
	if !ok {
		return nil, common.ErrFilePassword
	}
	var keyLen, saltLen int
	switch strength {
	case 1:
		keyLen, saltLen = 16, 8
	case 2:
		keyLen, saltLen = 24, 12
	case 3:
		keyLen, saltLen = 32, 16
	default:
		return nil, common.ErrFilePassword
	}
	if method != zip.Store && method != zip.Deflate {
		return nil, common.ErrFilePassword
	}
	rawReader, err := f.OpenRaw()
	if err != nil {
		return nil, err
	}
	// Bound raw encrypted read to avoid OOM on forged headers.
	rawLimit := maxEntry + int64(saltLen) + 12 + (1 << 20)
	rawBytes, err := io.ReadAll(io.LimitReader(rawReader, rawLimit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(rawBytes)) > rawLimit {
		return nil, common.ErrArchiveTooLarge
	}
	minLen := saltLen + 2 + 10
	if len(rawBytes) < minLen {
		return nil, common.ErrFilePassword
	}
	salt := rawBytes[:saltLen]
	pwVerify := rawBytes[saltLen : saltLen+2]
	cipherData := rawBytes[saltLen+2 : len(rawBytes)-10]
	authCode := rawBytes[len(rawBytes)-10:]

	derived := pbkdf2.Key([]byte(password), salt, 1000, 2*keyLen+2, sha1.New)
	encKey := derived[:keyLen]
	macKey := derived[keyLen : 2*keyLen]
	expectedVerify := derived[2*keyLen : 2*keyLen+2]
	if subtle.ConstantTimeCompare(pwVerify, expectedVerify) != 1 {
		return nil, common.ErrFilePassword
	}

	mac := hmac.New(sha1.New, macKey)
	_, _ = mac.Write(cipherData)
	expectedAuth := mac.Sum(nil)[:10]
	if subtle.ConstantTimeCompare(authCode, expectedAuth) != 1 {
		return nil, common.ErrFilePassword
	}

	// WinZip AES uses AES-CTR with a 1-based little-endian 128-bit counter.
	block, err := aes.NewCipher(encKey)
	if err != nil {
		return nil, err
	}
	plainCompressed := make([]byte, len(cipherData))
	var counter [aes.BlockSize]byte
	var keystream [aes.BlockSize]byte
	for offset, ctr := 0, uint64(1); offset < len(cipherData); offset, ctr = offset+aes.BlockSize, ctr+1 {
		binary.LittleEndian.PutUint64(counter[:8], ctr)
		block.Encrypt(keystream[:], counter[:])
		chunk := min(aes.BlockSize, len(cipherData)-offset)
		for j := range chunk {
			plainCompressed[offset+j] = cipherData[offset+j] ^ keystream[j]
		}
	}

	var plain []byte
	switch method {
	case zip.Store:
		plain = plainCompressed
	case zip.Deflate:
		fr := flate.NewReader(bytes.NewReader(plainCompressed))
		plain, err = readBoundedEntry(ctx, fr, maxEntry)
		_ = fr.Close()
		if err != nil {
			if errors.Is(err, common.ErrArchiveTooLarge) || errors.Is(err, context.DeadlineExceeded) {
				return nil, err
			}
			return nil, common.ErrFilePassword
		}
	}
	if aeVer == 1 && f.CRC32 != 0 && crc32.ChecksumIEEE(plain) != f.CRC32 {
		return nil, common.ErrFilePassword
	}
	return plain, nil
}

// zipCryptoState implements traditional PKWARE ZipCrypto stream decryption.
type zipCryptoState struct {
	k0, k1, k2 uint32
}

func newZipCrypto(password string) *zipCryptoState {
	s := &zipCryptoState{k0: 0x12345678, k1: 0x23456789, k2: 0x34567890}
	for i := 0; i < len(password); i++ {
		s.update(password[i])
	}
	return s
}

func (s *zipCryptoState) update(b byte) {
	s.k0 = zipCRC32Byte(s.k0, b)
	s.k1 = (s.k1 + (s.k0 & 0xff)) * 134775813 + 1
	s.k2 = zipCRC32Byte(s.k2, byte(s.k1>>24))
}

func (s *zipCryptoState) decryptByte(c byte) byte {
	t := uint16(s.k2) | 2
	k := byte((uint32(t) * uint32(t^1)) >> 8)
	p := c ^ k
	s.update(p)
	return p
}

func zipCRC32Byte(crc uint32, b byte) uint32 {
	return (crc >> 8) ^ crc32.IEEETable[byte(crc)^b]
}

func decryptZipCryptoEntry(ctx context.Context, f *zip.File, password string, maxEntry int64) ([]byte, error) {
	if f.Method != zip.Store && f.Method != zip.Deflate {
		return nil, common.ErrFilePassword
	}
	rawReader, err := f.OpenRaw()
	if err != nil {
		return nil, err
	}
	rawLimit := maxEntry + 12 + (1 << 20)
	rawBytes, err := io.ReadAll(io.LimitReader(rawReader, rawLimit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(rawBytes)) > rawLimit {
		return nil, common.ErrArchiveTooLarge
	}
	if len(rawBytes) < 12 {
		return nil, common.ErrFilePassword
	}

	state := newZipCrypto(password)
	var header [12]byte
	for i := range 12 {
		header[i] = state.decryptByte(rawBytes[i])
	}
	// PKWARE check byte: bit 3 (data descriptor) checks high byte of ModifiedTime; otherwise high byte of CRC32.
	var expectedCheck byte
	if (f.Flags & 0x8) != 0 {
		expectedCheck = byte(f.ModifiedTime >> 8)
	} else {
		expectedCheck = byte(f.CRC32 >> 24)
	}
	if header[11] != expectedCheck {
		return nil, common.ErrFilePassword
	}

	decrypted := make([]byte, len(rawBytes)-12)
	for i := 12; i < len(rawBytes); i++ {
		decrypted[i-12] = state.decryptByte(rawBytes[i])
	}

	var plain []byte
	switch f.Method {
	case zip.Store:
		plain = decrypted
	case zip.Deflate:
		fr := flate.NewReader(bytes.NewReader(decrypted))
		plain, err = readBoundedEntry(ctx, fr, maxEntry)
		_ = fr.Close()
		if err != nil {
			if errors.Is(err, common.ErrArchiveTooLarge) || errors.Is(err, context.DeadlineExceeded) {
				return nil, err
			}
			return nil, common.ErrFilePassword
		}
	}
	if crc32.ChecksumIEEE(plain) != f.CRC32 {
		return nil, common.ErrFilePassword
	}
	return plain, nil
}

func readBoundedEntry(ctx context.Context, r io.Reader, limit int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, common.ErrArchiveTooLarge
	}
	return data, nil
}

func unlock7Z(ctx context.Context, input *os.File, fileSize int64, password string, out io.Writer, maxEntry, maxOutputBytes int64) (bool, error) {
	var sig [6]byte
	if _, err := input.ReadAt(sig[:], 0); err != nil ||
		!bytes.Equal(sig[:], []byte{0x37, 0x7a, 0xbc, 0xaf, 0x27, 0x1c}) {
		return false, nil
	}
	// First check without password whether the 7z archive is encrypted.
	if _, err := inspect7Z(ctx, input, fileSize, maxEntry); !errors.Is(err, common.ErrArchiveEncrypted) {
		return false, nil
	}

	zr, err := sevenzip.NewReaderWithPassword(input, fileSize, password)
	if err != nil {
		if errors.Is(err, common.ErrArchiveTooLarge) {
			return false, common.ErrArchiveTooLarge
		}
		return false, common.ErrFilePassword
	}
	if len(zr.File) > maxArchiveEntries {
		return false, common.ErrArchiveTooLarge
	}

	bw := &common.BoundedWriter{W: out, Remaining: maxOutputBytes}
	zw := zip.NewWriter(bw)
	var totalWritten int64
	seen := make(map[string]bool, len(zr.File))

	for i, f := range zr.File {
		if i&0x3f == 0 {
			if err := ctx.Err(); err != nil {
				_ = zw.Close()
				return false, err
			}
		}
		normalized, isDirHint, err := ValidatePath(f.Name)
		if err != nil {
			_ = zw.Close()
			return false, err
		}
		if normalized == "" {
			continue
		}
		if f.FileInfo().IsDir() || isDirHint {
			dirPath := normalized + "/"
			if !seen[dirPath] {
				seen[dirPath] = true
				hdr := &zip.FileHeader{Name: dirPath, Method: zip.Store, Modified: f.Modified}
				hdr.SetMode(os.ModeDir | 0755)
				if _, err := zw.CreateHeader(hdr); err != nil {
					_ = zw.Close()
					return false, err
				}
			}
			continue
		}
		if f.Mode()&os.ModeSymlink != 0 {
			_ = zw.Close()
			return false, common.ErrArchiveUnsafePath
		}
		if f.UncompressedSize > uint64(maxEntry) || int64(f.UncompressedSize) > maxArchiveTotalSize-totalWritten {
			_ = zw.Close()
			return false, common.ErrArchiveTooLarge
		}
		rc, err := f.Open()
		if err != nil {
			_ = zw.Close()
			if errors.Is(err, common.ErrArchiveTooLarge) {
				return false, common.ErrArchiveTooLarge
			}
			return false, common.ErrFilePassword
		}
		data, readErr := readBoundedEntry(ctx, rc, maxEntry)
		closeErr := rc.Close()
		if readErr != nil || closeErr != nil {
			_ = zw.Close()
			if errors.Is(readErr, common.ErrArchiveTooLarge) {
				return false, common.ErrArchiveTooLarge
			}
			return false, common.ErrFilePassword
		}
		if f.CRC32 != 0 && crc32.ChecksumIEEE(data) != f.CRC32 {
			_ = zw.Close()
			return false, common.ErrFilePassword
		}
		if int64(len(data)) > maxArchiveTotalSize-totalWritten {
			_ = zw.Close()
			return false, common.ErrArchiveTooLarge
		}
		totalWritten += int64(len(data))
		if seen[normalized] {
			continue
		}
		seen[normalized] = true
		hdr := &zip.FileHeader{Name: normalized, Method: zip.Deflate, Modified: f.Modified}
		hdr.SetMode(0644)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			_ = zw.Close()
			return false, err
		}
		if _, err := w.Write(data); err != nil {
			_ = zw.Close()
			return false, err
		}
	}
	if err := zw.Close(); err != nil {
		if errors.Is(err, common.ErrUploadTooLarge) {
			return false, common.ErrArchiveTooLarge
		}
		return false, err
	}
	return true, nil
}

func unlockRAR(ctx context.Context, input *os.File, fileSize int64, password string, out io.Writer, maxEntry, maxOutputBytes int64) (bool, error) {
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return false, err
	}
	// First check without password whether RAR is encrypted.
	if _, err := inspectRAR(ctx, input, fileSize, maxEntry); !errors.Is(err, common.ErrArchiveEncrypted) {
		return false, nil
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return false, err
	}

	rr, err := rardecode.NewReader(input, rardecode.Password(password), rardecode.MaxDictionarySize(maxArchiveDictSize))
	if err != nil {
		if errors.Is(err, rardecode.ErrDictionaryTooLarge) {
			return false, common.ErrArchiveTooLarge
		}
		return false, common.ErrFilePassword
	}

	bw := &common.BoundedWriter{W: out, Remaining: maxOutputBytes}
	zw := zip.NewWriter(bw)
	var totalWritten int64
	var entryCount int
	seen := make(map[string]bool)

	for {
		if err := ctx.Err(); err != nil {
			_ = zw.Close()
			return false, err
		}
		hdr, err := rr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			_ = zw.Close()
			if errors.Is(err, rardecode.ErrDictionaryTooLarge) {
				return false, common.ErrArchiveTooLarge
			}
			return false, common.ErrFilePassword
		}
		entryCount++
		if entryCount > maxArchiveEntries {
			_ = zw.Close()
			return false, common.ErrArchiveTooLarge
		}
		normalized, isDirHint, err := ValidatePath(hdr.Name)
		if err != nil {
			_ = zw.Close()
			return false, err
		}
		if normalized == "" {
			continue
		}
		if hdr.IsDir || isDirHint {
			dirPath := normalized + "/"
			if !seen[dirPath] {
				seen[dirPath] = true
				zh := &zip.FileHeader{Name: dirPath, Method: zip.Store, Modified: hdr.ModificationTime}
				zh.SetMode(os.ModeDir | 0755)
				if _, err := zw.CreateHeader(zh); err != nil {
					_ = zw.Close()
					return false, err
				}
			}
			continue
		}
		if hdr.LinkType != rardecode.LinkTypeNone || hdr.Mode()&os.ModeSymlink != 0 {
			_ = zw.Close()
			return false, common.ErrArchiveUnsafePath
		}
		if hdr.UnPackedSize > maxEntry || hdr.UnPackedSize > maxArchiveTotalSize-totalWritten {
			_ = zw.Close()
			return false, common.ErrArchiveTooLarge
		}
		data, err := readBoundedEntry(ctx, rr, maxEntry)
		if err != nil {
			_ = zw.Close()
			if errors.Is(err, common.ErrArchiveTooLarge) {
				return false, common.ErrArchiveTooLarge
			}
			return false, common.ErrFilePassword
		}
		if int64(len(data)) > maxArchiveTotalSize-totalWritten {
			_ = zw.Close()
			return false, common.ErrArchiveTooLarge
		}
		if err := checkExpansionRatio(int64(len(data)), fileSize); err != nil {
			_ = zw.Close()
			return false, err
		}
		totalWritten += int64(len(data))
		if seen[normalized] {
			continue
		}
		seen[normalized] = true
		zh := &zip.FileHeader{Name: normalized, Method: zip.Deflate, Modified: hdr.ModificationTime}
		zh.SetMode(0644)
		w, err := zw.CreateHeader(zh)
		if err != nil {
			_ = zw.Close()
			return false, err
		}
		if _, err := w.Write(data); err != nil {
			_ = zw.Close()
			return false, err
		}
	}
	if err := zw.Close(); err != nil {
		if errors.Is(err, common.ErrUploadTooLarge) {
			return false, common.ErrArchiveTooLarge
		}
		return false, err
	}
	return true, nil
}
