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
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
	"unicode/utf16"

	"golang.org/x/crypto/pbkdf2"

	"file-preview/backend/internal/preview/common"
)

func buildZipCryptoArchive(t *testing.T, entryName string, plain []byte, password string, deflate bool) []byte {
	t.Helper()
	crc := crc32.ChecksumIEEE(plain)
	var payload []byte
	method := uint16(zip.Store)
	if deflate {
		method = zip.Deflate
		var cbuf bytes.Buffer
		fw, err := flate.NewWriter(&cbuf, flate.DefaultCompression)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write(plain)
		_ = fw.Close()
		payload = cbuf.Bytes()
	} else {
		payload = plain
	}

	// Build 12-byte PKWARE encryption header + encrypted payload.
	state := newZipCrypto(password)
	encByte := func(p byte) byte {
		t16 := uint16(state.k2) | 2
		k := byte((uint32(t16) * uint32(t16^1)) >> 8)
		state.update(p)
		return p ^ k
	}
	raw := make([]byte, 12+len(payload))
	for i := range 11 {
		raw[i] = encByte(byte(0x11 + i))
	}
	raw[11] = encByte(byte(crc >> 24))
	for i, b := range payload {
		raw[12+i] = encByte(b)
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	hdr := &zip.FileHeader{
		Name:               entryName,
		Method:             method,
		Flags:              0x0001 | 0x0800, // encrypted + UTF-8
		CRC32:              crc,
		CompressedSize64:   uint64(len(raw)),
		UncompressedSize64: uint64(len(plain)),
	}
	w, err := zw.CreateRaw(hdr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func buildWinZipAESArchive(t *testing.T, entryName string, plain []byte, password string) []byte {
	t.Helper()
	var cbuf bytes.Buffer
	fw, err := flate.NewWriter(&cbuf, flate.DefaultCompression)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(plain)
	_ = fw.Close()
	comp := cbuf.Bytes()

	salt := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16} // AES-256 -> 16-byte salt
	derived := pbkdf2.Key([]byte(password), salt, 1000, 66, sha1.New)
	encKey := derived[:32]
	macKey := derived[32:64]
	pwVerify := derived[64:66]

	block, err := aes.NewCipher(encKey)
	if err != nil {
		t.Fatal(err)
	}
	cipherData := make([]byte, len(comp))
	var counter [aes.BlockSize]byte
	var keystream [aes.BlockSize]byte
	for offset, ctr := 0, uint64(1); offset < len(comp); offset, ctr = offset+aes.BlockSize, ctr+1 {
		binary.LittleEndian.PutUint64(counter[:8], ctr)
		block.Encrypt(keystream[:], counter[:])
		chunk := min(aes.BlockSize, len(comp)-offset)
		for j := range chunk {
			cipherData[offset+j] = comp[offset+j] ^ keystream[j]
		}
	}
	mac := hmac.New(sha1.New, macKey)
	_, _ = mac.Write(cipherData)
	authCode := mac.Sum(nil)[:10]

	var raw bytes.Buffer
	raw.Write(salt)
	raw.Write(pwVerify)
	raw.Write(cipherData)
	raw.Write(authCode)

	// Extra field 0x9901: AE-2 (0x0002), "AE", strength 3 (AES-256), actual method Deflate (8).
	extra := []byte{0x01, 0x99, 0x07, 0x00, 0x02, 0x00, 'A', 'E', 0x03, 0x08, 0x00}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	hdr := &zip.FileHeader{
		Name:               entryName,
		Method:             99,
		Flags:              0x0001 | 0x0800,
		Extra:              extra,
		CRC32:              0, // AE-2 omits CRC32
		CompressedSize64:   uint64(raw.Len()),
		UncompressedSize64: uint64(len(plain)),
	}
	w, err := zw.CreateRaw(hdr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(raw.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func buildEncrypted7ZArchive(t *testing.T, entryName string, plain []byte, password string) []byte {
	t.Helper()
	// Use 7zAES with cycles=10 (fast in tests) and 4-byte IV, zero salt.
	cycles := 10
	iv := []byte{0x10, 0x20, 0x30, 0x40}
	fullIV := make([]byte, aes.BlockSize)
	copy(fullIV, iv)
	key := deriveSevenZipAESKey(password, cycles, nil)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	paddedLen := ((len(plain) + aes.BlockSize - 1) / aes.BlockSize) * aes.BlockSize
	if paddedLen == 0 {
		paddedLen = aes.BlockSize
	}
	padded := make([]byte, paddedLen)
	copy(padded, plain)
	cipherStream := make([]byte, paddedLen)
	cipher.NewCBCEncrypter(block, fullIV).CryptBlocks(cipherStream, padded)

	// Properties: byte0 = 0x40 (has IV) | cycles, byte1 = (ivLen-1) & 0x0f, followed by iv.
	aesProps := append([]byte{byte(0x40 | cycles), byte(len(iv) - 1)}, iv...)
	nameUTF16 := encodeUTF16LE(entryName + "\x00")
	crc := crc32.ChecksumIEEE(plain)

	var hdr bytes.Buffer
	hdr.WriteByte(0x01) // kHeader
	hdr.WriteByte(0x04) // kMainStreamsInfo
	hdr.WriteByte(0x06) // kPackInfo
	hdr.WriteByte(0x00) // packPos
	hdr.WriteByte(0x01) // numPackStreams
	hdr.WriteByte(0x09) // kSize
	write7zUint64(&hdr, uint64(len(cipherStream)))
	hdr.WriteByte(0x00) // kEnd PackInfo
	hdr.WriteByte(0x07) // kUnPackInfo
	hdr.WriteByte(0x0b) // kFolder
	hdr.WriteByte(0x01) // numFolders
	hdr.WriteByte(0x00) // external
	hdr.WriteByte(0x01) // numCoders
	// Coder: 4-byte method ID (0x06,0xf1,0x07,0x01) + properties flag (0x20)
	hdr.WriteByte(0x24)
	hdr.Write([]byte{0x06, 0xf1, 0x07, 0x01})
	write7zUint64(&hdr, uint64(len(aesProps)))
	hdr.Write(aesProps)
	hdr.WriteByte(0x0c) // kCodersUnPackSize
	write7zUint64(&hdr, uint64(len(plain)))
	hdr.WriteByte(0x0a) // kCRC (folder)
	hdr.WriteByte(0x01) // allAreDefined
	_ = binary.Write(&hdr, binary.LittleEndian, crc)
	hdr.WriteByte(0x00) // kEnd UnPackInfo
	hdr.WriteByte(0x08) // kSubStreamsInfo
	hdr.WriteByte(0x0a) // kCRC (file)
	hdr.WriteByte(0x01) // allAreDefined
	_ = binary.Write(&hdr, binary.LittleEndian, crc)
	hdr.WriteByte(0x00) // kEnd SubStreamsInfo
	hdr.WriteByte(0x00) // kEnd MainStreamsInfo

	hdr.WriteByte(0x05) // kFilesInfo
	hdr.WriteByte(0x01) // numFiles
	hdr.WriteByte(0x11) // kName
	write7zUint64(&hdr, uint64(1+len(nameUTF16)))
	hdr.WriteByte(0x00) // external
	hdr.Write(nameUTF16)
	hdr.WriteByte(0x00) // kEnd FilesInfo
	hdr.WriteByte(0x00) // kEnd Header

	headerBytes := hdr.Bytes()
	headerCRC := crc32.ChecksumIEEE(headerBytes)
	var startHdr bytes.Buffer
	_ = binary.Write(&startHdr, binary.LittleEndian, uint64(len(cipherStream)))
	_ = binary.Write(&startHdr, binary.LittleEndian, uint64(len(headerBytes)))
	_ = binary.Write(&startHdr, binary.LittleEndian, headerCRC)
	startCRC := crc32.ChecksumIEEE(startHdr.Bytes())

	var out bytes.Buffer
	out.Write([]byte{0x37, 0x7a, 0xbc, 0xaf, 0x27, 0x1c, 0x00, 0x04})
	_ = binary.Write(&out, binary.LittleEndian, startCRC)
	out.Write(startHdr.Bytes())
	out.Write(cipherStream)
	out.Write(headerBytes)
	return out.Bytes()
}

func encodeUTF16LE(s string) []byte {
	u := utf16.Encode([]rune(s))
	out := make([]byte, len(u)*2)
	for i, c := range u {
		binary.LittleEndian.PutUint16(out[i*2:], c)
	}
	return out
}

func write7zUint64(w *bytes.Buffer, v uint64) {
	if v < 0x80 {
		w.WriteByte(byte(v))
		return
	}
	if v < 0x4000 {
		w.WriteByte(byte(0x80 | (v >> 8)))
		w.WriteByte(byte(v & 0xff))
		return
	}
	w.WriteByte(0xff)
	_ = binary.Write(w, binary.LittleEndian, v)
}

func writeTempArchiveFile(t *testing.T, name string, data []byte) *os.File {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestUnlockZIPCryptoAndWinZipAES(t *testing.T) {
	testPass := t.Name() + "-pw"
	content := []byte("机密合同正文：甲方与乙方达成协议 1234567890")

	cases := []struct {
		name string
		data []byte
	}{
		{"ZipCrypto-Deflate", buildZipCryptoArchive(t, "合同目录/协议.txt", content, testPass, true)},
		{"ZipCrypto-Store", buildZipCryptoArchive(t, "合同目录/协议.txt", content, testPass, false)},
		{"WinZip-AES256", buildWinZipAESArchive(t, "合同目录/协议.txt", content, testPass)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := writeTempArchiveFile(t, "enc.zip", tc.data)

			// Wrong password must fail with ErrFilePassword.
			var badOut bytes.Buffer
			if _, err := UnlockToZIP(context.Background(), f, "zip", "wrong-pass", &badOut, MaxEntrySize, 16<<20); !errors.Is(err, common.ErrFilePassword) {
				t.Fatalf("wrong password: got err=%v, want ErrFilePassword", err)
			}

			// Correct password unlocks to a valid plain ZIP.
			unlockedPath := filepath.Join(t.TempDir(), "unlocked.zip")
			unlockedFile, err := os.Create(unlockedPath)
			if err != nil {
				t.Fatal(err)
			}
			defer unlockedFile.Close()
			unlocked, err := UnlockToZIP(context.Background(), f, "zip", testPass, unlockedFile, MaxEntrySize, 16<<20)
			if err != nil || !unlocked {
				t.Fatalf("expected successful unlock, got unlocked=%v err=%v", unlocked, err)
			}
			var extracted bytes.Buffer
			if _, err := ExtractEntry(context.Background(), unlockedFile, "zip", "enc.zip", "合同目录/协议.txt", MaxEntrySize, &extracted); err != nil {
				t.Fatalf("ExtractEntry failed: %v", err)
			}
			if !bytes.Equal(extracted.Bytes(), content) {
				t.Fatalf("extracted mismatch: got %q, want %q", extracted.String(), string(content))
			}
		})
	}
}

func TestUnlockEncrypted7Z(t *testing.T) {
	testPass := t.Name() + "-pw"
	content := []byte("7z AES-256 加密档案内容验证 2026")
	raw := buildEncrypted7ZArchive(t, "密件/说明.txt", content, testPass)
	f := writeTempArchiveFile(t, "secret.7z", raw)

	// Without password, inspect7Z must reject immediately with ErrArchiveEncrypted.
	info, _ := f.Stat()
	if _, err := inspect7Z(context.Background(), f, info.Size(), MaxEntrySize); !errors.Is(err, common.ErrArchiveEncrypted) {
		t.Fatalf("expected ErrArchiveEncrypted without password, got %v", err)
	}

	// Wrong password fails with ErrFilePassword.
	var badOut bytes.Buffer
	if _, err := UnlockToZIP(context.Background(), f, "7z", "wrong-7z-pw", &badOut, MaxEntrySize, 16<<20); !errors.Is(err, common.ErrFilePassword) {
		t.Fatalf("expected ErrFilePassword for wrong 7z password, got %v", err)
	}

	// Correct password unlocks and allows extracting the child entry.
	outFile, err := os.Create(filepath.Join(t.TempDir(), "unlocked.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer outFile.Close()
	unlocked, err := UnlockToZIP(context.Background(), f, "7z", testPass, outFile, MaxEntrySize, 16<<20)
	if err != nil || !unlocked {
		t.Fatalf("expected 7z unlock success, got unlocked=%v err=%v", unlocked, err)
	}
	var extracted bytes.Buffer
	if _, err := ExtractEntry(context.Background(), outFile, "zip", "secret.7z", "密件/说明.txt", MaxEntrySize, &extracted); err != nil {
		t.Fatalf("ExtractEntry from unlocked 7z failed: %v", err)
	}
	if !bytes.Equal(extracted.Bytes(), content) {
		t.Fatalf("extracted 7z mismatch: got %q, want %q", extracted.String(), string(content))
	}
}

func TestUnlockRejectsZipSlipInsideEncryptedArchive(t *testing.T) {
	testPass := t.Name() + "-pw"
	raw := buildWinZipAESArchive(t, "../evil.txt", []byte("escape"), testPass)
	f := writeTempArchiveFile(t, "evil.zip", raw)
	var out bytes.Buffer
	if _, err := UnlockToZIP(context.Background(), f, "zip", testPass, &out, MaxEntrySize, 16<<20); !errors.Is(err, common.ErrArchiveUnsafePath) {
		t.Fatalf("expected ErrArchiveUnsafePath for encrypted Zip Slip, got %v", err)
	}
}
