package preview

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/xuri/excelize/v2"

	"file-preview/backend/internal/preview/archive"
	"file-preview/backend/internal/preview/common"
	"file-preview/backend/internal/preview/office"
)

func isOOXMLFormat(format string) bool {
	switch format {
	case "docx", "xlsx", "pptx", "docm", "xlsm", "pptm", "dotx", "xltx", "potx":
		return true
	default:
		return false
	}
}

func isEncryptableArchiveFormat(format string) bool {
	switch format {
	case "zip", "jar", "7z", "rar":
		return true
	default:
		return false
	}
}

func isUnlockableEncryptedOffice(f *os.File, format string) bool {
	if !office.HasOLEHeader(f) {
		return false
	}
	if isOOXMLFormat(format) {
		return office.IsOOXMLEncryptedOLE(f)
	}
	switch format {
	case "wps", "wpt", "et", "ett", "dps", "dpt":
		return office.IsOOXMLEncryptedOLE(f)
	default:
		return false
	}
}

// UnlockUpload keeps passwords out of persisted jobs; workers only receive decrypted input.
func (s *Service) UnlockUpload(ctx context.Context, upload *Upload, format, password string) (result *Upload, err error) {
	if _, err := upload.file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if isEncryptableArchiveFormat(format) {
		if password == "" {
			return upload, nil
		}
		file, err := s.store.Stage()
		if err != nil {
			return nil, err
		}
		success := false
		defer func() {
			if !success {
				file.Close()
				os.Remove(file.Name())
			}
		}()
		maxOut := max(s.maxUpload*2, s.maxArtifact)
		unlocked, err := archive.UnlockToZIP(ctx, upload.file, format, password, file, s.maxUpload, maxOut)
		if err != nil {
			return nil, err
		}
		if !unlocked {
			return upload, nil
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		identity := sha256.Sum256([]byte("unlocked-archive-v1\n" + upload.digest))
		success = true
		return &Upload{
			file:            file,
			digest:          hex.EncodeToString(identity[:]),
			unlockedArchive: true,
		}, nil
	}
	officeFile := isUnlockableEncryptedOffice(upload.file, format)
	if !officeFile && (format != "pdf" || password == "") {
		return upload, nil
	}
	if password == "" {
		// Allow encrypted OOXML files without a password to enter the queue and fail
		// with office_encrypted so the viewer can prompt for the password interactively.
		return upload, nil
	}
	defer func() {
		if recover() != nil {
			result, err = nil, ErrFilePassword
		}
	}()
	// PDF decryption can rewrite metadata/IDs. Keep repeated decryptions of the same
	// encrypted bytes cacheable, without sharing an identity with encrypted input.
	identity := sha256.Sum256([]byte("unlocked-source-v1\n" + upload.digest))
	if officeFile {
		raw, err := io.ReadAll(upload.file)
		if err != nil {
			return nil, err
		}
		plain, err := excelize.Decrypt(raw, &excelize.Options{Password: password})
		if err != nil || len(plain) == 0 {
			return nil, ErrFilePassword
		}
		result, err := s.StageUpload(bytes.NewReader(plain))
		if err != nil {
			return nil, err
		}
		// Some Office encryption variants return bytes even for a wrong password.
		// Verify the decrypted package before publishing a job or caching its password.
		if err := validateOffice(result.file, format); err != nil {
			result.Close()
			return nil, ErrFilePassword
		}
		result.digest = hex.EncodeToString(identity[:])
		return result, nil
	}
	file, err := s.store.Stage()
	if err != nil {
		return nil, err
	}
	success := false
	defer func() {
		if !success {
			file.Close()
			os.Remove(file.Name())
		}
	}()
	w := &common.BoundedWriter{W: file, Remaining: s.maxUpload}
	conf := model.NewDefaultConfiguration()
	conf.UserPW, conf.OwnerPW = password, password
	if err := api.Decrypt(ctx, upload.file, w, conf); err != nil {
		if errors.Is(err, ErrUploadTooLarge) || ctx.Err() != nil {
			return nil, err
		}
		return nil, ErrFilePassword
	}
	success = true
	return &Upload{file: file, digest: hex.EncodeToString(identity[:])}, nil
}
