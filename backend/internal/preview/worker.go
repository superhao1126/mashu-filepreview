package preview

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"file-preview/backend/internal/preview/archive"
	"file-preview/backend/internal/preview/cad"
	"file-preview/backend/internal/preview/diagram"
	"file-preview/backend/internal/preview/email"
	"file-preview/backend/internal/preview/epub"
	"file-preview/backend/internal/preview/imaging"
	"file-preview/backend/internal/preview/media"
	"file-preview/backend/internal/preview/ofd"
	"file-preview/backend/internal/preview/office"
	"file-preview/backend/internal/preview/pdfimage"
	"file-preview/backend/internal/preview/text"
)

func (s *Service) notify() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) Run(ctx context.Context, workers int) (<-chan error, func()) {
	s.metrics.setWorkers(workers)
	var group sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		group.Go(func() {
			if err := s.work(ctx); err != nil {
				errs <- err
			}
		})
	}
	if cleaner, ok := s.store.(CacheCleaner); ok {
		group.Go(func() {
			s.runCacheCleaner(ctx, cleaner)
		})
	}
	return errs, group.Wait
}

func (s *Service) CleanupCache(ctx context.Context) (CacheCleanupStats, error) {
	cleaner, ok := s.store.(CacheCleaner)
	if !ok {
		return CacheCleanupStats{}, nil
	}
	return cleaner.Cleanup(ctx, time.Now(), s.cachePolicy)
}

func (s *Service) runCacheCleaner(ctx context.Context, cleaner CacheCleaner) {
	runOnce := func() {
		if ctx.Err() != nil {
			return
		}
		cleanCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		stats, err := cleaner.Cleanup(cleanCtx, time.Now(), s.cachePolicy)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("缓存自动清理失败", "error", err)
			}
			return
		}
		s.metrics.recordCleanup(time.Now(), stats)
		if stats.ExpiredJobs > 0 || stats.EvictedJobs > 0 {
			slog.Info("缓存自动清理完成",
				"expired_jobs", stats.ExpiredJobs,
				"evicted_jobs", stats.EvictedJobs,
				"reclaimed_bytes", stats.ReclaimedBytes,
				"remaining_jobs", stats.RemainingJobs,
				"remaining_bytes", stats.RemainingBytes)
		}
	}
	runOnce()
	ticker := time.NewTicker(s.cacheCleanupInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			runOnce()
		}
	}
}

func (s *Service) claimNext(ctx context.Context) (Job, bool, error) {
	if s.officeConcurrency > 0 && s.officeInFlight.Load() >= int64(s.officeConcurrency) {
		if fast, ok := s.store.(nonOfficeClaimer); ok {
			j, err := fast.ClaimNonOffice(ctx)
			return j, true, err
		}
	}
	j, err := s.store.Claim(ctx)
	return j, false, err
}

func (s *Service) work(ctx context.Context) error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		j, fastOnly, err := s.claimNext(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, ErrNotFound) {
			if fastOnly {
				// Office slots are saturated and no fast jobs are queued; wait briefly
				// for a slot release notification or new submission.
				select {
				case <-ctx.Done():
				case <-s.wake:
				case <-time.After(150 * time.Millisecond):
				}
				continue
			}
			select {
			case <-ctx.Done():
			case <-s.wake:
			case <-ticker.C:
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("claim preview: %w", err)
		}
		officeJob := isOfficeConverterJob(j)
		if officeJob {
			s.officeInFlight.Add(1)
		}
		s.notify()
		procErr := s.process(ctx, j)
		if officeJob {
			s.officeInFlight.Add(-1)
			s.notify()
		}
		if procErr != nil && ctx.Err() == nil {
			return fmt.Errorf("process preview %s: %w", j.ID, procErr)
		}
	}
	return nil
}

func (s *Service) process(ctx context.Context, j Job) error {
	out, err := s.store.Stage()
	if err != nil {
		return err
	}
	defer discardStaging(out.Name())
	defer out.Close()

	start := time.Now()
	size, code, err := s.render(ctx, j, out)
	if ctx.Err() != nil {
		return ctx.Err() // Keep the source and converting state for restart recovery.
	}
	elapsed := time.Since(start)
	elapsedMs := elapsed.Milliseconds()
	if err != nil {
		slog.Warn("预览处理失败",
			"id", j.ID, "name", j.Name, "format", j.Format,
			"code", code, "elapsed_ms", elapsedMs, "error", err)
	} else if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := s.store.Finish(ctx, j, out.Name(), size, code); err != nil {
		return err
	}
	s.metrics.recordProcess(j.Format, elapsed, code)
	if code == "" {
		slog.Info("预览就绪",
			"id", j.ID, "name", j.Name, "format", j.Format, "kind", j.Kind(),
			"artifact_bytes", size, "elapsed_ms", elapsedMs)
	}
	return nil
}

func officeValidationErrorCode(input *os.File, format string, err error) string {
	if errors.Is(err, ErrFilePassword) {
		if isUnlockableEncryptedOffice(input, format) {
			return "office_encrypted"
		}
		return "file_password_invalid"
	}
	return "invalid_input"
}

func (s *Service) render(ctx context.Context, j Job, out *os.File) (size int64, code string, err error) {
	input, err := s.store.OpenInput(j.ID)
	if err != nil {
		return 0, "source_unavailable", err
	}
	defer input.Close()

	if j.IsArchive() {
		renderCtx, cancel := context.WithTimeout(ctx, s.timeout)
		defer cancel()
		if archive.IsUnlockedProfile(j.Profile) {
			size, err = archive.RenderUnlocked(renderCtx, input, j.Format, j.Name, archive.DepthOf(j.Profile), out, s.maxUpload, s.maxArtifact, classifyEntry)
		} else {
			size, err = archive.Render(renderCtx, input, j.Format, j.Name, archive.DepthOf(j.Profile), out, s.maxUpload, s.maxArtifact, classifyEntry)
		}
		switch {
		case errors.Is(renderCtx.Err(), context.DeadlineExceeded):
			return 0, "conversion_timeout", renderCtx.Err()
		case errors.Is(err, ErrArchiveEncrypted):
			return 0, "archive_encrypted", err
		case errors.Is(err, ErrArchiveUnsafePath):
			return 0, "archive_unsafe_path", err
		case errors.Is(err, ErrArchiveTooDeep):
			return 0, "archive_too_deep", err
		case errors.Is(err, ErrArchiveTooLarge) || errors.Is(err, ErrUploadTooLarge):
			return 0, "archive_too_large", err
		case err != nil:
			return 0, "invalid_input", err
		default:
			return size, "", nil
		}
	}
	if j.Format == "dxf" || j.Format == "dwg" {
		renderCtx, cancel := context.WithTimeout(ctx, s.timeout)
		defer cancel()
		if j.Format == "dxf" {
			size, err = cad.RenderDXF(renderCtx, input, out, s.maxArtifact)
		} else {
			if _, valErr := cad.ValidateDWG(input); valErr != nil {
				return 0, "invalid_input", valErr
			}
			if s.cadConverter == nil {
				return 0, "cad_converter_unavailable", ErrCADConverterUnavailable
			}
			dxfStage, stageErr := s.store.Stage()
			if stageErr != nil {
				return 0, "storage_error", stageErr
			}
			defer discardStaging(dxfStage.Name())
			defer dxfStage.Close()
			if _, convErr := s.cadConverter.ConvertDWGToDXF(renderCtx, input, dxfStage, s.maxArtifact); convErr != nil {
				switch {
				case errors.Is(renderCtx.Err(), context.DeadlineExceeded):
					return 0, "conversion_timeout", renderCtx.Err()
				case errors.Is(convErr, ErrCADConverterUnavailable):
					return 0, "cad_converter_unavailable", convErr
				case errors.Is(convErr, ErrUploadTooLarge):
					return 0, "invalid_artifact", convErr
				default:
					return 0, "conversion_failed", convErr
				}
			}
			if _, seekErr := dxfStage.Seek(0, io.SeekStart); seekErr != nil {
				return 0, "storage_error", seekErr
			}
			size, err = cad.RenderDXF(renderCtx, dxfStage, out, s.maxArtifact)
		}
		switch {
		case errors.Is(renderCtx.Err(), context.DeadlineExceeded):
			return 0, "conversion_timeout", renderCtx.Err()
		case errors.Is(err, cad.ErrTooLarge) || errors.Is(err, ErrUploadTooLarge):
			return 0, "invalid_artifact", err
		case err != nil:
			return 0, "invalid_input", err
		default:
			return size, "", nil
		}
	}
	if j.Format == "ofd" || j.IsEmail() || j.Format == "xmind" || j.Format == "drawio" || j.Format == "bpmn" || j.Format == "epub" {
		renderCtx, cancel := context.WithTimeout(ctx, s.timeout)
		defer cancel()
		switch {
		case j.Format == "ofd":
			size, err = ofd.Render(renderCtx, input, out, s.maxArtifact)
		case j.IsEmail():
			size, err = email.Render(renderCtx, input, j.Format, out, s.maxUpload, s.maxArtifact, classifyEntry)
		case j.Format == "xmind":
			size, err = diagram.RenderXMind(renderCtx, input, out, s.maxArtifact)
		case j.Format == "drawio" || j.Format == "bpmn":
			size, err = diagram.RenderDiagram(renderCtx, input, j.Format, out, s.maxArtifact)
		case j.Format == "epub":
			size, err = epub.Render(renderCtx, input, out, s.maxArtifact)
		}
		switch {
		case errors.Is(renderCtx.Err(), context.DeadlineExceeded):
			return 0, "conversion_timeout", renderCtx.Err()
		case errors.Is(err, ErrFilePassword):
			return 0, "file_password_invalid", err
		case errors.Is(err, ErrArchiveUnsafePath):
			return 0, "archive_unsafe_path", err
		case errors.Is(err, ErrUploadTooLarge):
			return 0, "invalid_artifact", err
		case err != nil:
			return 0, "invalid_input", err
		default:
			return size, "", nil
		}
	}
	if j.IsImageStream() {
		renderCtx, cancel := context.WithTimeout(ctx, s.timeout)
		defer cancel()
		if s.imageRenderer == nil {
			return 0, "converter_unavailable", ErrImageRendererUnavailable
		}
		var pdfFile *os.File
		if j.Format == "pdf" {
			if err := validatePDF(renderCtx, input); err != nil {
				if errors.Is(err, ErrPDFEncrypted) {
					return 0, "pdf_encrypted", err
				}
				return 0, "invalid_input", err
			}
			pdfFile = input
		} else {
			if j.Profile != s.imageStreamProfile {
				return 0, "conversion_profile_changed", errors.New("image stream conversion profile changed")
			}
			if err := validateOffice(input, j.Format); err != nil {
				return 0, officeValidationErrorCode(input, j.Format, err), err
			}
			if s.converter == nil {
				return 0, "converter_unavailable", ErrConverterUnavailable
			}
			pdfStage, stageErr := s.store.Stage()
			if stageErr != nil {
				return 0, "storage_error", stageErr
			}
			defer discardStaging(pdfStage.Name())
			defer pdfStage.Close()
			if _, convErr := s.converter.Convert(renderCtx, input, j.Format, pdfStage, s.maxArtifact); convErr != nil {
				if errors.Is(renderCtx.Err(), context.DeadlineExceeded) {
					return 0, "conversion_timeout", renderCtx.Err()
				}
				if errors.Is(convErr, ErrConverterUnavailable) {
					return 0, "converter_unavailable", convErr
				}
				return 0, "conversion_failed", convErr
			}
			if _, seekErr := pdfStage.Seek(0, io.SeekStart); seekErr != nil {
				return 0, "storage_error", seekErr
			}
			if err := validatePDF(renderCtx, pdfStage); err != nil {
				return 0, "invalid_artifact", err
			}
			pdfFile = pdfStage
		}
		size, err = s.imageRenderer.RenderPDFToImages(renderCtx, pdfFile, out, s.maxArtifact)
		switch {
		case errors.Is(renderCtx.Err(), context.DeadlineExceeded):
			return 0, "conversion_timeout", renderCtx.Err()
		case errors.Is(err, ErrImageRendererUnavailable):
			return 0, "converter_unavailable", err
		case errors.Is(err, ErrUploadTooLarge):
			return 0, "invalid_artifact", err
		case err != nil:
			return 0, "conversion_failed", err
		}
		if size <= 0 || size > s.maxArtifact {
			return 0, "invalid_artifact", errors.New("unexpected image stream artifact size")
		}
		if _, _, err := pdfimage.ReadManifest(out); err != nil {
			return 0, "invalid_artifact", err
		}
		return size, "", nil
	}
	if j.isWorkbook() {
		renderCtx, cancel := context.WithTimeout(ctx, s.timeout)
		defer cancel()
		switch {
		case j.Format == "csv" || j.Format == "tsv":
			size, err = office.RenderDelimitedWorkbook(renderCtx, input, j.Format, out, s.maxArtifact)
		case j.Format == "xlsx" || j.Format == "xlsm" || j.Format == "xltx" ||
			((j.Format == "et" || j.Format == "ett") && !office.HasOLEHeader(input)):
			if err := validateOffice(input, j.Format); err != nil {
				return 0, officeValidationErrorCode(input, j.Format, err), err
			}
			size, err = office.RenderWorkbook(renderCtx, input, out, s.maxArtifact)
		default:
			if j.Profile != s.workbookOfficeProfile {
				return 0, "conversion_profile_changed", errors.New("spreadsheet conversion profile changed")
			}
			if err := validateOffice(input, j.Format); err != nil {
				return 0, officeValidationErrorCode(input, j.Format, err), err
			}
			sc, ok := s.converter.(SpreadsheetConverter)
			if !ok || s.converter == nil {
				return 0, "converter_unavailable", ErrConverterUnavailable
			}
			xlsxStage, stageErr := s.store.Stage()
			if stageErr != nil {
				return 0, "storage_error", stageErr
			}
			defer discardStaging(xlsxStage.Name())
			defer xlsxStage.Close()
			if _, convErr := sc.ConvertToXLSX(renderCtx, input, j.Format, xlsxStage, s.maxArtifact); convErr != nil {
				if errors.Is(renderCtx.Err(), context.DeadlineExceeded) {
					return 0, "conversion_timeout", renderCtx.Err()
				}
				if errors.Is(convErr, ErrConverterUnavailable) {
					return 0, "converter_unavailable", convErr
				}
				return 0, "conversion_failed", convErr
			}
			if _, seekErr := xlsxStage.Seek(0, io.SeekStart); seekErr != nil {
				return 0, "storage_error", seekErr
			}
			size, err = office.RenderWorkbook(renderCtx, xlsxStage, out, s.maxArtifact)
		}
		switch {
		case errors.Is(renderCtx.Err(), context.DeadlineExceeded):
			return 0, "conversion_timeout", renderCtx.Err()
		case errors.Is(err, office.ErrWorkbookTooLarge):
			return 0, "spreadsheet_too_large", err
		case err != nil:
			return 0, "invalid_input", err
		default:
			return size, "", nil
		}
	}
	if j.isImagePages() {
		renderCtx, cancel := context.WithTimeout(ctx, s.timeout)
		defer cancel()
		size, err = imaging.RenderMultiPageTIFF(renderCtx, input, out, s.maxArtifact)
		switch {
		case errors.Is(renderCtx.Err(), context.DeadlineExceeded):
			return 0, "conversion_timeout", renderCtx.Err()
		case errors.Is(err, ErrUploadTooLarge):
			return 0, "invalid_artifact", err
		case err != nil:
			return 0, "invalid_input", err
		default:
			return size, "", nil
		}
	}
	if formats[j.Format].kind == "text" {
		renderCtx, cancel := context.WithTimeout(ctx, s.timeout)
		defer cancel()
		size, err = text.Render(renderCtx, input, out, s.maxArtifact)
		switch {
		case errors.Is(renderCtx.Err(), context.DeadlineExceeded):
			return 0, "conversion_timeout", renderCtx.Err()
		case errors.Is(err, ErrUploadTooLarge):
			return 0, "invalid_artifact", err
		case err != nil:
			return 0, "invalid_input", err
		}
	} else if formats[j.Format].kind == "office" {
		if j.Profile != s.officeProfile {
			return 0, "conversion_profile_changed", errors.New("office conversion profile changed")
		}
		if err := validateOffice(input, j.Format); err != nil {
			return 0, officeValidationErrorCode(input, j.Format, err), err
		}
		conversionCtx, cancel := context.WithTimeout(ctx, s.timeout)
		defer cancel()
		size, err = s.converter.Convert(conversionCtx, input, j.Format, out, s.maxArtifact)
		if errors.Is(conversionCtx.Err(), context.DeadlineExceeded) {
			return 0, "conversion_timeout", conversionCtx.Err()
		}
		if errors.Is(err, ErrConverterUnavailable) {
			return 0, "converter_unavailable", err
		}
		if err != nil {
			return 0, "conversion_failed", err
		}
	} else if j.Format == "tif" || j.Format == "ico" || j.Format == "tga" || j.Format == "svg" {
		renderCtx, cancel := context.WithTimeout(ctx, s.timeout)
		defer cancel()
		size, err = imaging.Render(renderCtx, input, j.Format, out, s.maxArtifact)
		switch {
		case errors.Is(renderCtx.Err(), context.DeadlineExceeded):
			return 0, "conversion_timeout", renderCtx.Err()
		case errors.Is(err, ErrUploadTooLarge):
			return 0, "invalid_artifact", err
		case err != nil:
			return 0, "invalid_input", err
		}
	} else if j.IsMedia() {
		validateCtx, cancel := context.WithTimeout(ctx, s.timeout)
		defer cancel()
		if err := media.Validate(validateCtx, input, j.Format); err != nil {
			if errors.Is(validateCtx.Err(), context.DeadlineExceeded) {
				return 0, "conversion_timeout", validateCtx.Err()
			}
			return 0, "invalid_input", err
		}
		if _, err := input.Seek(0, io.SeekStart); err != nil {
			return 0, "storage_error", err
		}
		size, err = io.Copy(out, io.LimitReader(input, s.maxArtifact+1))
		if err != nil {
			return 0, "storage_error", err
		}
		if size <= 0 || size > s.maxArtifact {
			return 0, "invalid_artifact", errors.New("unexpected artifact size")
		}
		return size, "", nil
	} else {
		size, err = io.Copy(out, input)
		if err != nil {
			return 0, "storage_error", err
		}
	}
	if size <= 0 || size > s.maxArtifact {
		return 0, "invalid_artifact", errors.New("unexpected artifact size")
	}
	validateCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	if err := validateArtifact(validateCtx, out, j.Format); err != nil {
		if j.Format == "pdf" && errors.Is(err, ErrPDFEncrypted) {
			return 0, "pdf_encrypted", err
		}
		return 0, "invalid_artifact", err
	}
	if j.Kind() == "pdf" {
		linStart := time.Now()
		newSize, linearized, linErr := maybeLinearizePDF(validateCtx, out, size, s.maxArtifact)
		if linErr != nil {
			return 0, "storage_error", linErr
		}
		if linearized {
			slog.Info("大 PDF 自动线性化完成",
				"id", j.ID, "name", j.Name,
				"orig_bytes", size, "new_bytes", newSize,
				"elapsed_ms", time.Since(linStart).Milliseconds())
			size = newSize
		}
	}
	return size, "", nil
}
