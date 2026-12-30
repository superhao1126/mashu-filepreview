package cad

import (
	"errors"
	"fmt"
	"io"
	"os"
)

const (
	Profile    = "cad-vector-v1"
	DWGProfile = "cad-dwg-v1"
	minDWGSize = 32
)

var (
	ErrInvalidDWG = errors.New("invalid DWG header")
	ErrInvalidDXF = errors.New("invalid or unsupported DXF content")
	ErrTooLarge   = errors.New("CAD drawing exceeds preview limits")
)

var knownDWGVersions = map[string]string{
	"AC1006": "AutoCAD R10",
	"AC1009": "AutoCAD R11/R12",
	"AC1012": "AutoCAD R13",
	"AC1014": "AutoCAD R14",
	"AC1015": "AutoCAD 2000",
	"AC1018": "AutoCAD 2004",
	"AC1021": "AutoCAD 2007",
	"AC1024": "AutoCAD 2010",
	"AC1027": "AutoCAD 2013",
	"AC1032": "AutoCAD 2018",
}

// ValidateDWG checks that f begins with a valid AutoCAD DWG version magic signature.
func ValidateDWG(f *os.File) (string, error) {
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if info.Size() < minDWGSize {
		return "", ErrInvalidDWG
	}
	var hdr [6]byte
	if _, err := f.ReadAt(hdr[:], 0); err != nil {
		if errors.Is(err, io.EOF) {
			return "", ErrInvalidDWG
		}
		return "", err
	}
	sig := string(hdr[:])
	if _, ok := knownDWGVersions[sig]; !ok {
		return "", fmt.Errorf("%w: unrecognized signature %q", ErrInvalidDWG, sig)
	}
	return sig, nil
}
