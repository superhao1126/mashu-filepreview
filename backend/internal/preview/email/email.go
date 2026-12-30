package email

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/transform"

	"file-preview/backend/internal/preview/archive"
	"file-preview/backend/internal/preview/common"
	"file-preview/backend/internal/preview/safehtml"
)

const (
	Profile          = "email-view-v1"
	maxEmailMIMEParts     = 500
	maxEmailMIMEDepth     = 16
	maxEmailBodyBytes     = 8 << 20
	maxEmailArtifactBytes = 16 << 20
)

func IsFormat(format string) bool {
	return format == "eml" || format == "msg"
}

type emailDocument struct {
	Format                string                   `json:"format"`
	Subject               string                   `json:"subject"`
	From                  string                   `json:"from,omitempty"`
	To                    []string                 `json:"to,omitempty"`
	Cc                    []string                 `json:"cc,omitempty"`
	Bcc                   []string                 `json:"bcc,omitempty"`
	ReplyTo               string                   `json:"reply_to,omitempty"`
	Date                  string                   `json:"date,omitempty"`
	DateRaw               string                   `json:"date_raw,omitempty"`
	TextBody              string                   `json:"text_body,omitempty"`
	HTMLBody              []*safehtml.Node              `json:"html_body,omitempty"`
	BlockedExternalImages int                      `json:"blocked_external_images,omitempty"`
	Images                map[string]safehtml.ImageData `json:"images,omitempty"`
	Attachments           []emailAttachment        `json:"attachments,omitempty"`
}

type emailAttachment struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ContentType string `json:"content_type,omitempty"`
	Size        int64  `json:"size"`
	Format      string `json:"format,omitempty"`
	Kind        string `json:"kind,omitempty"`
	Previewable bool   `json:"previewable"`
	Reason      string `json:"reason,omitempty"`
}

type parsedEmail struct {
	doc         emailDocument
	rawHTML     string
	inlineCIDs  map[string]inlineImagePayload
	attachments []parsedEmailAttachment
}

type inlineImagePayload struct {
	mime string
	data []byte
}

type parsedEmailAttachment struct {
	name        string
	contentType string
	size        int64
	data        []byte // populated during single-attachment extraction or in-memory small pass
}

func Render(ctx context.Context, input *os.File, format string, output io.Writer, maxEntry, maxArtifact int64, classify common.EntryClassifier) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}

	var (
		parsed *parsedEmail
		err    error
	)
	switch format {
	case "eml":
		parsed, err = parseEML(ctx, input, maxEntry, -1)
	case "msg":
		parsed, err = parseMSG(ctx, input, maxEntry, -1)
	default:
		return 0, fmt.Errorf("unsupported email format: %s", format)
	}
	if err != nil {
		return 0, err
	}

	doc := parsed.doc
	doc.Format = format

	imgStore := safehtml.NewImageStore()
	if parsed.rawHTML != "" {
		res := safehtml.SanitizeHTML(parsed.rawHTML, func(rawSrc string) (string, bool) {
			trimmed := strings.TrimSpace(rawSrc)
			lower := strings.ToLower(trimmed)
			if strings.HasPrefix(lower, "cid:") {
				cid := normalizeCID(trimmed[4:])
				if payload, ok := parsed.inlineCIDs[cid]; ok {
					key, ok := imgStore.Add(ctx, "cid:"+cid, payload.mime, payload.data)
					return key, !ok && false
				}
				return "", false
			}
			if strings.HasPrefix(lower, "data:image/") {
				key, _ := imgStore.TryDataURI(ctx, trimmed)
				return key, false
			}
			if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "//") {
				return "", true
			}
			return "", false
		}, nil)
		doc.HTMLBody = res.Nodes
		doc.BlockedExternalImages = res.BlockedExternalImages
	}
	if len(imgStore.Images) > 0 {
		doc.Images = imgStore.Images
	}

	entryLimit := min(maxEntry, int64(archive.MaxEntrySize))
	if entryLimit <= 0 {
		entryLimit = archive.MaxEntrySize
	}
	for i, att := range parsed.attachments {
		name := sanitizeAttachmentName(att.name, i)
		item := emailAttachment{
			ID:          fmt.Sprintf("att_%d", i),
			Name:        name,
			ContentType: att.contentType,
			Size:        att.size,
		}
		var fmtName, kind string
		var supported bool
		if classify != nil {
			fmtName, kind, _, supported = classify(name)
		}
		if !supported {
			item.Previewable = false
			item.Reason = "unsupported_format"
		} else {
			item.Format = fmtName
			item.Kind = kind
			switch {
			case att.size <= 0:
				item.Previewable = false
				item.Reason = "empty_file"
			case att.size > entryLimit:
				item.Previewable = false
				item.Reason = "too_large"
			default:
				item.Previewable = true
			}
		}
		doc.Attachments = append(doc.Attachments, item)
	}

	limit := min(maxArtifact, int64(maxEmailArtifactBytes))
	writer := &common.BoundedWriter{W: output, Remaining: limit}
	if err := json.NewEncoder(writer).Encode(doc); err != nil {
		return 0, err
	}
	return limit - writer.Remaining, nil
}

func ExtractAttachment(ctx context.Context, input *os.File, format, attID string, maxEntry int64, dst io.Writer) (string, int64, error) {
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	idxStr, ok := strings.CutPrefix(attID, "att_")
	if !ok || idxStr == "" {
		return "", 0, common.ErrArchiveUnsafePath
	}
	targetIdx, err := strconv.Atoi(idxStr)
	if err != nil || targetIdx < 0 || targetIdx >= maxEmailMIMEParts {
		return "", 0, common.ErrArchiveUnsafePath
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return "", 0, err
	}

	var parsed *parsedEmail
	switch format {
	case "eml":
		parsed, err = parseEML(ctx, input, maxEntry, targetIdx)
	case "msg":
		parsed, err = parseMSG(ctx, input, maxEntry, targetIdx)
	default:
		return "", 0, common.ErrNotArchive
	}
	if err != nil {
		return "", 0, err
	}
	if targetIdx >= len(parsed.attachments) {
		return "", 0, common.ErrArchiveEntryNotFound
	}
	att := parsed.attachments[targetIdx]
	name := sanitizeAttachmentName(att.name, targetIdx)
	if len(att.data) == 0 {
		return "", 0, common.ErrEmptyUpload
	}
	if int64(len(att.data)) > maxEntry {
		return "", 0, common.ErrUploadTooLarge
	}
	n, err := dst.Write(att.data)
	return name, int64(n), err
}

func sanitizeAttachmentName(raw string, index int) string {
	s := strings.TrimSpace(safehtml.SanitizeText(raw))
	s = strings.ReplaceAll(s, "\\", "/")
	s = path.Base(s)
	if s == "" || s == "." || s == "/" || s == ".." {
		return fmt.Sprintf("attachment-%d.bin", index+1)
	}
	if len(s) > 255 {
		ext := path.Ext(s)
		if len(ext) > 20 {
			ext = ""
		}
		base := s[:255-len(ext)]
		for !utf8.ValidString(base) && len(base) > 0 {
			base = base[:len(base)-1]
		}
		s = base + ext
	}
	return s
}

func normalizeCID(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "<")
	s = strings.TrimSuffix(s, ">")
	return strings.ToLower(strings.TrimSpace(s))
}

func newMIMEWordDecoder() *mime.WordDecoder {
	return &mime.WordDecoder{
		CharsetReader: func(charset string, input io.Reader) (io.Reader, error) {
			enc := safehtml.LookupCharsetEncoding(charset)
			if enc == nil {
				return input, nil
			}
			return transform.NewReader(input, enc.NewDecoder()), nil
		},
	}
}

func decodeMIMEHeader(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	dec := newMIMEWordDecoder()
	if out, err := dec.DecodeHeader(trimmed); err == nil {
		if utf8.ValidString(out) {
			return safehtml.SanitizeText(out)
		}
		return safehtml.DecodeTextWithCharset([]byte(out), "")
	}
	return safehtml.DecodeTextWithCharset([]byte(trimmed), "")
}

func parseAddressListHeader(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	// Try standard net/mail parsing first; fall back to decoded raw list on non-RFC address headers.
	dec := newMIMEWordDecoder()
	parser := mail.AddressParser{WordDecoder: dec}
	addrs, err := parser.ParseList(raw)
	if err == nil && len(addrs) > 0 {
		out := make([]string, 0, len(addrs))
		for _, a := range addrs {
			out = append(out, formatMailAddress(a.Name, a.Address))
		}
		return out
	}
	decoded := decodeMIMEHeader(raw)
	if decoded == "" {
		return nil
	}
	return []string{decoded}
}

func formatMailAddress(name, addr string) string {
	name = strings.TrimSpace(safehtml.SanitizeText(name))
	addr = strings.TrimSpace(safehtml.SanitizeText(addr))
	if name == "" {
		return addr
	}
	if addr == "" || strings.EqualFold(name, addr) {
		return name
	}
	return fmt.Sprintf("%s <%s>", name, addr)
}

func parseEML(ctx context.Context, input *os.File, maxEntry int64, extractIdx int) (*parsedEmail, error) {
	info, err := input.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() == 0 {
		return nil, errors.New("empty email")
	}
	raw, err := io.ReadAll(io.LimitReader(input, max(maxEntry, int64(archive.MaxEntrySize))+1))
	if err != nil {
		return nil, err
	}
	raw = bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
	if bytes.IndexByte(raw[:min(len(raw), 512)], 0) >= 0 {
		return nil, errors.New("binary data is not a valid EML file")
	}

	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid EML message: %w", err)
	}
	hasKnownHeader := false
	for _, k := range []string{"From", "To", "Subject", "Date", "Message-Id", "Mime-Version", "Content-Type", "Received"} {
		if msg.Header.Get(k) != "" {
			hasKnownHeader = true
			break
		}
	}
	if !hasKnownHeader {
		return nil, errors.New("missing standard email headers")
	}

	res := &parsedEmail{
		inlineCIDs: make(map[string]inlineImagePayload),
	}
	res.doc.Subject = decodeMIMEHeader(msg.Header.Get("Subject"))
	if froms := parseAddressListHeader(msg.Header.Get("From")); len(froms) > 0 {
		res.doc.From = strings.Join(froms, ", ")
	}
	res.doc.To = parseAddressListHeader(msg.Header.Get("To"))
	res.doc.Cc = parseAddressListHeader(msg.Header.Get("Cc"))
	res.doc.Bcc = parseAddressListHeader(msg.Header.Get("Bcc"))
	if replies := parseAddressListHeader(msg.Header.Get("Reply-To")); len(replies) > 0 {
		res.doc.ReplyTo = strings.Join(replies, ", ")
	}
	if rawDate := strings.TrimSpace(msg.Header.Get("Date")); rawDate != "" {
		res.doc.DateRaw = safehtml.SanitizeText(rawDate)
		if t, err := msg.Header.Date(); err == nil {
			res.doc.Date = t.UTC().Format(time.RFC3339)
		}
	}

	ct := msg.Header.Get("Content-Type")
	if ct == "" {
		ct = "text/plain; charset=utf-8"
	}
	walker := &emlWalker{
		ctx:        ctx,
		res:        res,
		maxEntry:   maxEntry,
		extractIdx: extractIdx,
	}
	if err := walker.walkPart(ct, msg.Header.Get("Content-Transfer-Encoding"), msg.Header.Get("Content-Disposition"), msg.Header.Get("Content-Id"), msg.Body, 0); err != nil {
		return nil, err
	}
	return res, nil
}

type emlWalker struct {
	ctx        context.Context
	res        *parsedEmail
	parts      int
	maxEntry   int64
	extractIdx int
}

func (w *emlWalker) walkPart(contentType, transferEncoding, disposition, contentID string, body io.Reader, depth int) error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	if depth > maxEmailMIMEDepth {
		return errors.New("MIME nesting depth exceeded")
	}
	w.parts++
	if w.parts > maxEmailMIMEParts {
		return errors.New("MIME part count exceeded")
	}

	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		mediaType = "text/plain"
		params = map[string]string{}
	}
	mediaType = strings.ToLower(mediaType)

	if strings.HasPrefix(mediaType, "multipart/") {
		boundary := params["boundary"]
		if boundary == "" {
			return nil
		}
		mr := multipart.NewReader(body, boundary)
		for {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				// Gracefully tolerate slightly malformed trailing MIME boundaries if we already have content.
				if w.res.rawHTML != "" || w.res.doc.TextBody != "" || len(w.res.attachments) > 0 {
					return nil
				}
				return err
			}
			partCT := part.Header.Get("Content-Type")
			if partCT == "" {
				partCT = "text/plain; charset=utf-8"
			}
			err = w.walkPart(
				partCT,
				part.Header.Get("Content-Transfer-Encoding"),
				part.Header.Get("Content-Disposition"),
				part.Header.Get("Content-Id"),
				part,
				depth+1,
			)
			part.Close()
			if err != nil {
				return err
			}
		}
	}

	decodedReader := decodeTransferEncoding(body, transferEncoding)

	dispType, dispParams, _ := mime.ParseMediaType(disposition)
	dispType = strings.ToLower(dispType)
	filename := decodeMIMEHeader(dispParams["filename"])
	if filename == "" {
		filename = decodeMIMEHeader(params["name"])
	}
	cid := normalizeCID(contentID)

	isAttachment := dispType == "attachment" || (filename != "" && mediaType != "text/plain" && mediaType != "text/html" && !(strings.HasPrefix(mediaType, "image/") && cid != "" && dispType != "attachment"))

	// Inline CID image
	if strings.HasPrefix(mediaType, "image/") && cid != "" && dispType != "attachment" {
		if w.extractIdx < 0 {
			data, err := io.ReadAll(io.LimitReader(decodedReader, safehtml.MaxSingleEmbeddedImage+1))
			if err == nil && int64(len(data)) <= safehtml.MaxSingleEmbeddedImage {
				w.res.inlineCIDs[cid] = inlineImagePayload{mime: mediaType, data: data}
			}
		} else {
			_, _ = io.Copy(io.Discard, io.LimitReader(decodedReader, safehtml.MaxSingleEmbeddedImage+1))
		}
		return nil
	}

	if isAttachment || (mediaType != "text/plain" && mediaType != "text/html") {
		attIdx := len(w.res.attachments)
		limit := min(w.maxEntry, int64(archive.MaxEntrySize))
		if limit <= 0 {
			limit = archive.MaxEntrySize
		}
		if w.extractIdx == attIdx {
			data, err := io.ReadAll(io.LimitReader(decodedReader, limit+1))
			if err != nil {
				return err
			}
			if int64(len(data)) > limit {
				return common.ErrUploadTooLarge
			}
			w.res.attachments = append(w.res.attachments, parsedEmailAttachment{
				name:        filename,
				contentType: mediaType,
				size:        int64(len(data)),
				data:        data,
			})
			return nil
		}
		n, _ := io.Copy(io.Discard, io.LimitReader(decodedReader, limit+1))
		if filename == "" {
			filename = defaultAttachmentNameForMIME(mediaType, attIdx)
		}
		w.res.attachments = append(w.res.attachments, parsedEmailAttachment{
			name:        filename,
			contentType: mediaType,
			size:        n,
		})
		return nil
	}

	// Text or HTML body
	if w.extractIdx >= 0 {
		_, _ = io.Copy(io.Discard, io.LimitReader(decodedReader, maxEmailBodyBytes))
		return nil
	}
	payload, err := io.ReadAll(io.LimitReader(decodedReader, maxEmailBodyBytes))
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil
	}
	text := safehtml.DecodeTextWithCharset(payload, params["charset"])
	if mediaType == "text/html" {
		if w.res.rawHTML == "" {
			w.res.rawHTML = text
		} else {
			w.res.rawHTML += "\n<hr>\n" + text
		}
	} else {
		if w.res.doc.TextBody == "" {
			w.res.doc.TextBody = text
		} else {
			w.res.doc.TextBody += "\n\n" + text
		}
	}
	return nil
}

func decodeTransferEncoding(r io.Reader, enc string) io.Reader {
	switch strings.ToLower(strings.TrimSpace(enc)) {
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, &stripWhitespaceReader{r: r})
	case "quoted-printable":
		return quotedprintable.NewReader(r)
	default:
		return r
	}
}

type stripWhitespaceReader struct {
	r io.Reader
}

func (s *stripWhitespaceReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	j := 0
	for i := range n {
		c := p[i]
		if c != '\r' && c != '\n' && c != ' ' && c != '\t' {
			p[j] = c
			j++
		}
	}
	if j == 0 && err == nil && n > 0 {
		return s.Read(p)
	}
	return j, err
}

func defaultAttachmentNameForMIME(mediaType string, idx int) string {
	switch mediaType {
	case "application/pdf":
		return fmt.Sprintf("attachment-%d.pdf", idx+1)
	case "image/png":
		return fmt.Sprintf("image-%d.png", idx+1)
	case "image/jpeg":
		return fmt.Sprintf("image-%d.jpg", idx+1)
	case "image/gif":
		return fmt.Sprintf("image-%d.gif", idx+1)
	case "message/rfc822":
		return fmt.Sprintf("forwarded-%d.eml", idx+1)
	default:
		return fmt.Sprintf("attachment-%d.bin", idx+1)
	}
}
