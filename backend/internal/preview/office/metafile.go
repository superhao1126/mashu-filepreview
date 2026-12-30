package office

import (
	"encoding/binary"
	"encoding/xml"
	"errors"
	"io"
	"os"
)

const odfOfficeNamespace = "urn:oasis:names:tc:opendocument:xmlns:office:1.0"

// validateFlatODF validates OpenDocument Flat XML files (.fodt/.fods/.fodp),
// rejecting DTD/entity declarations (XXE) and mismatched ODF MIME types.
func ValidateFlatODF(f *os.File, odfType string) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	dec := xml.NewDecoder(f)
	dec.Entity = map[string]string{}

	wantMIME := "application/vnd.oasis.opendocument." + odfType
	hasRoot := false
	depth := 0
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return errors.New("invalid Flat ODF XML")
		}
		switch item := tok.(type) {
		case xml.Directive:
			return errors.New("disallowed XML directive in Flat ODF")
		case xml.StartElement:
			depth++
			if depth > 256 {
				return errors.New("Flat ODF nesting too deep")
			}
			if !hasRoot {
				hasRoot = true
				if item.Name.Local != "document" || item.Name.Space != odfOfficeNamespace {
					return errors.New("unexpected Flat ODF root element")
				}
				var gotMIME string
				for _, attr := range item.Attr {
					if attr.Name.Local == "mimetype" && (attr.Name.Space == odfOfficeNamespace || attr.Name.Space == "") {
						gotMIME = attr.Value
						break
					}
				}
				if gotMIME != wantMIME {
					return errors.New("unexpected Flat ODF media type")
				}
			}
		case xml.EndElement:
			depth--
		}
	}
	if !hasRoot || depth != 0 {
		return errors.New("incomplete Flat ODF XML")
	}
	return nil
}

// validateWMF checks either an Aldus Placeable WMF header (with XOR checksum)
// followed by a standard META_HEADER, or a standalone standard META_HEADER.
func ValidateWMF(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	fileSize := info.Size()
	if fileSize < 18 {
		return errors.New("invalid WMF header")
	}
	var hdr [40]byte
	readLen := min(int64(len(hdr)), fileSize)
	if _, err := f.ReadAt(hdr[:readLen], 0); err != nil {
		return err
	}

	offset := int64(0)
	if readLen >= 22 && binary.LittleEndian.Uint32(hdr[0:4]) == 0x9ac6cdd7 {
		if fileSize < 40 {
			return errors.New("truncated placeable WMF header")
		}
		var checksum uint16
		for i := range 10 {
			checksum ^= binary.LittleEndian.Uint16(hdr[i*2 : i*2+2])
		}
		stored := binary.LittleEndian.Uint16(hdr[20:22])
		if checksum != stored {
			return errors.New("invalid placeable WMF checksum")
		}
		offset = 22
	}
	if fileSize < offset+18 {
		return errors.New("truncated WMF META_HEADER")
	}
	meta := hdr[offset : offset+18]
	mtType := binary.LittleEndian.Uint16(meta[0:2])
	mtHeaderSize := binary.LittleEndian.Uint16(meta[2:4])
	mtVersion := binary.LittleEndian.Uint16(meta[4:6])
	mtSizeWords := binary.LittleEndian.Uint32(meta[6:10])
	if (mtType != 1 && mtType != 2) || mtHeaderSize != 9 || (mtVersion != 0x0100 && mtVersion != 0x0300) {
		return errors.New("invalid WMF META_HEADER")
	}
	if mtSizeWords < 9 || int64(mtSizeWords)*2 > fileSize-offset+64 {
		return errors.New("invalid WMF file size")
	}
	return nil
}

// validateEMF checks the EMR_HEADER record of an Enhanced Metafile.
func ValidateEMF(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	fileSize := info.Size()
	if fileSize < 88 {
		return errors.New("invalid EMF header")
	}
	var hdr [88]byte
	if _, err := f.ReadAt(hdr[:], 0); err != nil {
		return err
	}
	recordType := binary.LittleEndian.Uint32(hdr[0:4])
	headerSize := binary.LittleEndian.Uint32(hdr[4:8])
	signature := binary.LittleEndian.Uint32(hdr[40:44])
	nBytes := binary.LittleEndian.Uint32(hdr[48:52])
	nRecords := binary.LittleEndian.Uint32(hdr[52:56])
	if recordType != 1 || headerSize < 88 || signature != 0x464d4520 || nRecords == 0 {
		return errors.New("invalid EMF header fields")
	}
	if uint64(headerSize) > uint64(fileSize) || uint64(nBytes) < uint64(headerSize) || uint64(nBytes) > uint64(fileSize) {
		return errors.New("invalid EMF size")
	}
	return nil
}
