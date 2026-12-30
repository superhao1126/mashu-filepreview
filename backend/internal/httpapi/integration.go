package httpapi

import (
	"crypto/aes"
	"encoding/base64"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"file-preview/backend/internal/preview"
	"file-preview/backend/internal/source"
)

type urlInput struct {
	URL               string          `json:"url"`
	Filename          string          `json:"filename"`
	Encryption        string          `json:"encryption"`
	FilePassword      string          `json:"filePassword"`
	OfficePreviewType string          `json:"officePreviewType"`
	Page              int             `json:"page"`
	Highlight         string          `json:"highlightall"`
	Watermark         string          `json:"watermark"`
	WatermarkStyle    *WatermarkStyle `json:"watermarkStyle,omitempty"`
	AllowDownload     bool            `json:"allowDownload"`
	AllowPrint        bool            `json:"allowPrint"`
	AllowCopy         *bool           `json:"allowCopy,omitempty"`
	ForceUpdatedCache bool            `json:"forceUpdatedCache"`
	Agent             bool            `json:"kkagent"`
	UsePasswordCache  bool            `json:"usePasswordCache"`
}

func (input urlInput) grantPolicy() (grantPolicy, bool) {
	return grantPolicy{
		Watermark:      input.Watermark,
		WatermarkStyle: input.WatermarkStyle,
		AllowDownload:  input.AllowDownload,
		AllowPrint:     input.AllowPrint,
		DisallowCopy:   input.AllowCopy != nil && !*input.AllowCopy,
	}.normalized()
}

func (input urlInput) validate() error {
	for _, field := range []struct {
		value string
		max   int
	}{{input.Highlight, 256}, {input.FilePassword, 1024}} {
		if len(field.value) > field.max || !utf8.ValidString(field.value) || strings.IndexFunc(field.value, unicode.IsControl) >= 0 {
			return errors.New("invalid preview parameter")
		}
	}
	if _, ok := input.grantPolicy(); !ok {
		return errors.New("invalid preview parameter")
	}
	if _, ok := preview.NormalizeMode(input.OfficePreviewType); !ok {
		return errors.New("invalid officePreviewType")
	}
	if input.Page < 0 || input.Page > 1000000 {
		return errors.New("invalid page")
	}
	return nil
}

func parseURLInput(params url.Values) (urlInput, error) {
	input := urlInput{
		URL:               params.Get("url"),
		Filename:          params.Get("fullfilename"),
		Encryption:        params.Get("encryption"),
		FilePassword:      params.Get("filePassword"),
		OfficePreviewType: params.Get("officePreviewType"),
		Highlight:         params.Get("highlightall"),
		Watermark:         params.Get("watermark"),
	}
	if value := params.Get("page"); value != "" {
		page, err := strconv.Atoi(value)
		if err != nil {
			return input, err
		}
		input.Page = page
	}
	for key, target := range map[string]*bool{
		"forceUpdatedCache": &input.ForceUpdatedCache,
		"kkagent":           &input.Agent,
		"usePasswordCache":  &input.UsePasswordCache,
		"allowDownload":     &input.AllowDownload,
		"allowPrint":        &input.AllowPrint,
	} {
		if value := params.Get(key); value != "" {
			parsed, err := strconv.ParseBool(value)
			if err != nil {
				return input, err
			}
			*target = parsed
		}
	}
	if value := params.Get("allowCopy"); value != "" {
		parsed, err := strconv.ParseBool(value)
		if err != nil {
			return input, err
		}
		input.AllowCopy = &parsed
	}
	ws := &WatermarkStyle{}
	hasWS := false
	if value := params.Get("watermarkOpacity"); value != "" {
		parsed, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return input, err
		}
		ws.Opacity = parsed
		hasWS = true
	}
	if value := params.Get("watermarkAngle"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil {
			return input, err
		}
		ws.Angle = &parsed
		hasWS = true
	}
	if value := params.Get("watermarkFontSize"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil {
			return input, err
		}
		ws.FontSize = parsed
		hasWS = true
	}
	if value := params.Get("watermarkColor"); value != "" {
		ws.Color = value
		hasWS = true
	}
	if hasWS {
		input.WatermarkStyle = ws
	}
	return input, input.validate()
}

func (input urlInput) viewerParams() url.Values {
	params := make(url.Values)
	if input.Page > 0 {
		params.Set("page", strconv.Itoa(input.Page))
	}
	if input.Highlight != "" {
		params.Set("highlightall", input.Highlight)
	}
	return params
}

func (s *handler) decodeSourceURL(raw, encryption string) (*url.URL, error) {
	if len(raw) > 24<<10 {
		return nil, source.ErrInvalidURL
	}
	if encryption == "aes" {
		block, err := aes.NewCipher(s.urlAESKey)
		if err != nil {
			return nil, source.ErrInvalidURL
		}
		data, err := base64.StdEncoding.DecodeString(raw)
		if err != nil || len(data) == 0 || len(data)%aes.BlockSize != 0 {
			return nil, source.ErrInvalidURL
		}
		for offset := 0; offset < len(data); offset += aes.BlockSize {
			block.Decrypt(data[offset:offset+aes.BlockSize], data[offset:offset+aes.BlockSize])
		}
		padding := int(data[len(data)-1])
		if padding < 1 || padding > aes.BlockSize {
			return nil, source.ErrInvalidURL
		}
		for _, value := range data[len(data)-padding:] {
			if int(value) != padding {
				return nil, source.ErrInvalidURL
			}
		}
		return source.ParseURL(string(data[:len(data)-padding]))
	}
	if encryption != "" {
		return nil, source.ErrInvalidURL
	}
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") || strings.HasPrefix(raw, "ftp://") {
		return source.ParseURL(raw)
	}
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if decoded, err := encoding.DecodeString(raw); err == nil {
			return source.ParseURL(string(decoded))
		}
	}
	return nil, source.ErrInvalidURL
}

type passwordEntry struct {
	password string
	expires  time.Time
}

func (s *handler) cachedPassword(key string) string {
	s.passwordMu.Lock()
	defer s.passwordMu.Unlock()
	entry := s.passwords[key]
	if time.Now().Before(entry.expires) {
		return entry.password
	}
	delete(s.passwords, key)
	return ""
}

func (s *handler) cachePassword(key, password string) {
	s.passwordMu.Lock()
	defer s.passwordMu.Unlock()
	for key, entry := range s.passwords {
		if time.Now().After(entry.expires) || len(s.passwords) >= 256 {
			delete(s.passwords, key)
		}
	}
	s.passwords[key] = passwordEntry{password: password, expires: time.Now().Add(s.grantTTL)}
}
