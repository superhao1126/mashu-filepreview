package office

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/richardlehane/mscfb"

	"file-preview/backend/internal/preview/common"
)

var oleMagic = []byte{0xd0, 0xcf, 0x11, 0xe0, 0xa1, 0xb1, 0x1a, 0xe1}

func HasOLEHeader(f *os.File) bool {
	var header [8]byte
	_, err := f.ReadAt(header[:], 0)
	return err == nil && bytes.Equal(header[:], oleMagic)
}

func IsOOXMLEncryptedOLE(f *os.File) (encrypted bool) {
	defer func() {
		if recover() != nil {
			encrypted = false
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return false
	}
	container, err := mscfb.New(io.NewSectionReader(f, 0, info.Size()))
	if err != nil {
		return false
	}
	var hasInfo, hasPkg bool
	for _, entry := range container.File {
		if len(entry.Path) != 0 || entry.FileInfo().IsDir() {
			continue
		}
		switch entry.Name {
		case "EncryptionInfo":
			hasInfo = true
		case "EncryptedPackage":
			hasPkg = true
		}
	}
	return hasInfo && hasPkg
}

// Legacy Office files share an OLE container. Check the root streams and their
// headers so an XLS renamed to DOC, or an embedded document, cannot pass as DOC.
func ValidateLegacyOffice(f *os.File, ext string) (err error) {
	defer func() {
		if failure := recover(); failure != nil {
			err = fmt.Errorf("invalid legacy Office container: %v", failure)
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	container, err := mscfb.New(io.NewSectionReader(f, 0, info.Size()))
	if err != nil {
		return err
	}
	if len(container.File) > 10_000 {
		return errors.New("too many legacy Office entries")
	}
	streams := make(map[string]*mscfb.File)
	for _, entry := range container.File {
		if len(entry.Path) != 0 || entry.FileInfo().IsDir() {
			continue
		}
		if entry.Size < 0 || entry.Size > info.Size() || streams[entry.Name] != nil {
			return errors.New("invalid legacy Office stream size or duplicate name")
		}
		streams[entry.Name] = entry
	}

	var required []string
	switch ext {
	case "doc":
		var fib [32]byte
		if streams["WordDocument"] == nil {
			return errors.New("missing WordDocument stream")
		}
		if _, err := streams["WordDocument"].ReadAt(fib[:], 0); err != nil || binary.LittleEndian.Uint16(fib[:2]) != 0xa5ec {
			return errors.New("invalid Word binary header")
		}
		flags := binary.LittleEndian.Uint16(fib[10:12])
		if flags&0x0100 != 0 { // FibBase.fEncrypted; legacy password encryption is not supported.
			return common.ErrFilePassword
		}
		table := "0Table"
		if flags&0x0200 != 0 {
			table = "1Table"
		}
		required = []string{"WordDocument", table}
	case "xls":
		name := "Workbook"
		if streams[name] == nil {
			name = "Book" // Excel 5/95 uses the Book stream.
		}
		if err := validateLegacyWorkbook(streams[name]); err != nil {
			return err
		}
		required = []string{name}
	case "ppt":
		var current [20]byte
		if streams["Current User"] == nil {
			return errors.New("missing PowerPoint Current User stream")
		}
		if _, err := streams["Current User"].ReadAt(current[:], 0); err != nil ||
			binary.LittleEndian.Uint16(current[2:4]) != 0x0ff6 || binary.LittleEndian.Uint32(current[8:12]) != 20 {
			return errors.New("invalid PowerPoint CurrentUserAtom")
		}
		switch binary.LittleEndian.Uint32(current[12:16]) {
		case 0xf3d1c4df:
			return common.ErrFilePassword
		case 0xe391c05f:
		default:
			return errors.New("invalid PowerPoint encryption token")
		}
		required = []string{"PowerPoint Document", "Current User"}
	default:
		return errors.New("unknown legacy Office format")
	}
	for _, name := range required {
		stream := streams[name]
		if stream == nil || stream.Size == 0 {
			return fmt.Errorf("missing legacy Office stream: %s", name)
		}
		// Read the complete required streams to reject broken/truncated sector chains.
		if _, err := stream.Seek(0, io.SeekStart); err != nil {
			return err
		}
		if _, err := io.CopyN(io.Discard, stream, stream.Size); err != nil {
			return fmt.Errorf("invalid legacy Office stream %s: %w", name, err)
		}
	}
	return nil
}

func validateLegacyWorkbook(stream *mscfb.File) error {
	if stream == nil {
		return errors.New("missing Excel Workbook stream")
	}
	var bof [8]byte
	if _, err := stream.ReadAt(bof[:], 0); err != nil || binary.LittleEndian.Uint16(bof[:2]) != 0x0809 ||
		binary.LittleEndian.Uint16(bof[2:4]) < 4 || binary.LittleEndian.Uint16(bof[6:8]) != 0x0005 {
		return errors.New("invalid Excel workbook BOF")
	}
	version := binary.LittleEndian.Uint16(bof[4:6])
	if version != 0x0500 && version != 0x0600 {
		return errors.New("unsupported Excel binary version")
	}
	// FilePass appears in the globals substream of password-encrypted workbooks.
	// Scan sequentially: seeking from the start for every BIFF record would make
	// validation quadratic in the number of sectors of large workbooks.
	reader := bufio.NewReader(stream)
	for offset := int64(0); offset+4 <= stream.Size; {
		var record [4]byte
		if _, err := io.ReadFull(reader, record[:]); err != nil {
			return err
		}
		id := binary.LittleEndian.Uint16(record[:2])
		length := int64(binary.LittleEndian.Uint16(record[2:]))
		offset += 4 + length
		if offset > stream.Size {
			return errors.New("truncated Excel workbook record")
		}
		if id == 0x002f {
			return common.ErrFilePassword
		}
		if _, err := reader.Discard(int(length)); err != nil {
			return err
		}
		if id == 0x000a {
			return nil
		}
	}
	return errors.New("missing Excel workbook globals EOF")
}
