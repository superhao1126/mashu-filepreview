package httpapi

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"file-preview/backend/internal/preview"
)

var (
	idPattern       = regexp.MustCompile(`^[0-9a-f]{32}$`)
	hexColorPattern = regexp.MustCompile(`^#([0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`)
)

// AppCredential represents a tenant's unique AppKey and SHA-256 hashed AppSecret.
type AppCredential struct {
	AppKey     string
	SecretHash [32]byte
}

// NewAppCredential creates an AppCredential from plaintext appKey and appSecret.
func NewAppCredential(appKey, appSecret string) AppCredential {
	return AppCredential{
		AppKey:     appKey,
		SecretHash: sha256.Sum256([]byte(appSecret)),
	}
}

// CredentialStore holds active app credentials and supports thread-safe runtime reload.
type CredentialStore struct {
	mu    sync.RWMutex
	creds []AppCredential
}

// NewCredentialStore constructs a CredentialStore initialized with creds.
func NewCredentialStore(creds ...AppCredential) *CredentialStore {
	s := &CredentialStore{}
	s.Set(creds...)
	return s
}

// Set replaces the active credential set atomically.
func (cs *CredentialStore) Set(creds ...AppCredential) {
	cp := make([]AppCredential, len(creds))
	copy(cp, creds)
	cs.mu.Lock()
	cs.creds = cp
	cs.mu.Unlock()
}

func (cs *CredentialStore) match(appKey, appSecret string) string {
	if cs == nil || appKey == "" || appSecret == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(appSecret))
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	var matched string
	for _, cred := range cs.creds {
		if hmac.Equal([]byte(cred.AppKey), []byte(appKey)) && hmac.Equal(sum[:], cred.SecretHash[:]) {
			matched = cred.AppKey
		}
	}
	return matched
}

func (cs *CredentialStore) secretHashFor(scope string) ([32]byte, bool) {
	if cs == nil {
		return [32]byte{}, false
	}
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	for _, cred := range cs.creds {
		if cred.AppKey == scope {
			return cred.SecretHash, true
		}
	}
	return [32]byte{}, false
}

// PrimaryScope returns the first active AppKey in the store, used internally by opt-in demo mode.
func (cs *CredentialStore) PrimaryScope() string {
	if cs == nil {
		return ""
	}
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	if len(cs.creds) == 0 {
		return ""
	}
	return cs.creds[0].AppKey
}

func bearer(r *http.Request) string {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if strings.EqualFold(scheme, "Bearer") {
		return token
	}
	return ""
}

func appCredentialsFromRequest(r *http.Request) (appKey, appSecret string, provided bool) {
	k := r.Header.Get("X-App-Key")
	s := r.Header.Get("X-App-Secret")
	if k != "" || s != "" {
		return k, s, true
	}
	if user, pass, ok := r.BasicAuth(); ok {
		return user, pass, true
	}
	return "", "", false
}

func (s *handler) permitsLocalConsole(r *http.Request) bool {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if !s.localConsole || err != nil || !net.ParseIP(peer).IsLoopback() {
		return false
	}
	for _, proxyHeader := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Real-IP"} {
		if r.Header.Get(proxyHeader) != "" {
			return false
		}
	}
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = strings.Trim(r.Host, "[]")
	}
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}

func (s *handler) requestScope(r *http.Request) string {
	if appKey, appSecret, provided := appCredentialsFromRequest(r); provided {
		return s.creds.match(appKey, appSecret)
	}
	if r.Header.Get("Authorization") != "" {
		return ""
	}
	// The browser can use the loopback test console without exposing app credentials.
	// A cross-origin page cannot send this header without a CORS preflight.
	if r.Header.Get("X-Preview-Local") != "1" || !s.permitsLocalConsole(r) {
		return ""
	}
	switch r.Method {
	case http.MethodPost:
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		if r.Header.Get("Origin") != scheme+"://"+r.Host {
			return ""
		}
	case http.MethodGet, http.MethodHead:
		if r.Header.Get("Sec-Fetch-Site") != "same-origin" {
			return ""
		}
	default:
		return ""
	}
	return "local"
}

func (s *handler) grantKey(scope string) ([32]byte, bool) {
	if key, ok := s.creds.secretHashFor(scope); ok {
		return key, true
	}
	if scope == "local" && s.localConsole {
		return s.localKey, true
	}
	return [32]byte{}, false
}

type WatermarkStyle struct {
	Opacity  float64 `json:"opacity,omitempty"`
	Angle    *int    `json:"angle,omitempty"`
	FontSize int     `json:"fontSize,omitempty"`
	Color    string  `json:"color,omitempty"`
}

func (ws *WatermarkStyle) isEmpty() bool {
	return ws == nil || (ws.Opacity == 0 && ws.Angle == nil && ws.FontSize == 0 && ws.Color == "")
}

func (ws *WatermarkStyle) normalized() (*WatermarkStyle, bool) {
	if ws == nil {
		return nil, true
	}
	out := *ws
	out.Color = strings.TrimSpace(out.Color)
	if out.Opacity != 0 {
		if math.IsNaN(out.Opacity) || math.IsInf(out.Opacity, 0) || out.Opacity < 0.05 || out.Opacity > 0.60 {
			return nil, false
		}
		out.Opacity = math.Round(out.Opacity*100) / 100
	}
	if out.Angle != nil {
		v := *out.Angle
		if v < -90 || v > 90 {
			return nil, false
		}
		cp := v
		out.Angle = &cp
	}
	if out.FontSize != 0 && (out.FontSize < 10 || out.FontSize > 48) {
		return nil, false
	}
	if out.Color != "" && !hexColorPattern.MatchString(out.Color) {
		return nil, false
	}
	if out.isEmpty() {
		return nil, true
	}
	return &out, true
}

type grantPolicy struct {
	Watermark      string          `json:"wm,omitempty"`
	WatermarkStyle *WatermarkStyle `json:"ws,omitempty"`
	AllowDownload  bool            `json:"dl,omitempty"`
	AllowPrint     bool            `json:"pr,omitempty"`
	DisallowCopy   bool            `json:"nc,omitempty"`
}

func (p grantPolicy) normalized() (grantPolicy, bool) {
	wm, ok := normalizeWatermark(p.Watermark)
	if !ok {
		return grantPolicy{}, false
	}
	ws, ok := p.WatermarkStyle.normalized()
	if !ok {
		return grantPolicy{}, false
	}
	return grantPolicy{
		Watermark:      wm,
		WatermarkStyle: ws,
		AllowDownload:  p.AllowDownload,
		AllowPrint:     p.AllowPrint,
		DisallowCopy:   p.DisallowCopy,
	}, true
}

func (p grantPolicy) needsV2() bool {
	return p.AllowDownload || p.AllowPrint || p.DisallowCopy ||
		!p.WatermarkStyle.isEmpty() || strings.ContainsRune(p.Watermark, '\n')
}

func (p grantPolicy) forJob(j preview.Job) grantPolicy {
	if j.IsImageStream() {
		p.AllowDownload = false
	}
	return p
}

// clientPolicyJSON encodes the verified viewer policy delivered to preview.html.
func (p grantPolicy) clientPolicyJSON() string {
	type clientPolicy struct {
		Watermark      string          `json:"watermark,omitempty"`
		WatermarkStyle *WatermarkStyle `json:"watermarkStyle,omitempty"`
		AllowDownload  bool            `json:"allowDownload"`
		AllowPrint     bool            `json:"allowPrint"`
		AllowCopy      bool            `json:"allowCopy"`
	}
	raw, err := json.Marshal(clientPolicy{
		Watermark:      p.Watermark,
		WatermarkStyle: p.WatermarkStyle,
		AllowDownload:  p.AllowDownload,
		AllowPrint:     p.AllowPrint,
		AllowCopy:      !p.DisallowCopy,
	})
	if err != nil {
		return ""
	}
	return string(raw)
}

type grantClaims struct {
	Expires   time.Time
	Watermark string
	Policy    grantPolicy
}

func isGrantToken(token string) bool {
	return strings.HasPrefix(token, "pv1.") || strings.HasPrefix(token, "pv2.")
}

func normalizeWatermark(value string) (string, bool) {
	if len(value) > 512 || !utf8.ValidString(value) {
		return "", false
	}
	normalized := strings.ReplaceAll(value, "\r\n", "\n")
	if strings.ContainsRune(normalized, '\r') {
		return "", false
	}
	lines := 1
	for _, r := range normalized {
		if r == '\n' {
			lines++
			if lines > 4 {
				return "", false
			}
			continue
		}
		if unicode.IsControl(r) {
			return "", false
		}
	}
	return normalized, true
}

func validateWatermark(value string) bool {
	_, ok := normalizeWatermark(value)
	return ok
}

func grantSignature(key [32]byte, j preview.Job, expires, encodedWatermark string) string {
	mac := hmac.New(sha256.New, key[:])
	if encodedWatermark == "" {
		mac.Write([]byte("preview-read-v1\n" + j.Scope + "\n" + j.ID + "\n" + expires))
	} else {
		mac.Write([]byte("preview-read-v1\n" + j.Scope + "\n" + j.ID + "\n" + expires + "\nwm:" + encodedWatermark))
	}
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func grantSignatureV2(key [32]byte, j preview.Job, expires, encodedPolicy string) string {
	mac := hmac.New(sha256.New, key[:])
	mac.Write([]byte("preview-read-v2\n" + j.Scope + "\n" + j.ID + "\n" + expires + "\n" + encodedPolicy))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *handler) newGrant(j preview.Job) (string, time.Time) {
	return s.newGrantWithPolicy(j, time.Time{}, grantPolicy{})
}

func (s *handler) newGrantWithWatermark(j preview.Job, watermark string) (string, time.Time) {
	return s.newGrantWithPolicy(j, time.Time{}, grantPolicy{Watermark: watermark})
}

func (s *handler) newGrantWithOptions(j preview.Job, maxExpires time.Time, watermark string) (string, time.Time) {
	return s.newGrantWithPolicy(j, maxExpires, grantPolicy{Watermark: watermark})
}

func (s *handler) newGrantWithPolicy(j preview.Job, maxExpires time.Time, policy grantPolicy) (string, time.Time) {
	expires := time.Now().Add(s.grantTTL).UTC().Truncate(time.Second)
	if !maxExpires.IsZero() && maxExpires.Before(expires) {
		expires = maxExpires.UTC().Truncate(time.Second)
	}
	stamp := strconv.FormatInt(expires.Unix(), 10)
	key, _ := s.grantKey(j.Scope)
	norm, ok := policy.normalized()
	if !ok {
		norm = grantPolicy{}
	}
	norm = norm.forJob(j)
	if !norm.needsV2() {
		if norm.Watermark == "" {
			return "pv1." + stamp + "." + grantSignature(key, j, stamp, ""), expires
		}
		encoded := base64.RawURLEncoding.EncodeToString([]byte(norm.Watermark))
		return "pv1." + stamp + "." + encoded + "." + grantSignature(key, j, stamp, encoded), expires
	}
	rawPolicy, _ := json.Marshal(norm)
	encoded := base64.RawURLEncoding.EncodeToString(rawPolicy)
	return "pv2." + stamp + "." + encoded + "." + grantSignatureV2(key, j, stamp, encoded), expires
}

func (s *handler) parseGrant(token string, j preview.Job) (grantClaims, bool) {
	parts := strings.Split(token, ".")
	if len(parts) < 3 || len(parts) > 4 {
		return grantClaims{}, false
	}
	version := parts[0]
	var (
		expiresStr string
		payloadB64 string
		sig        string
	)
	switch {
	case version == "pv1" && len(parts) == 3:
		expiresStr, sig = parts[1], parts[2]
	case version == "pv1" && len(parts) == 4:
		if parts[2] == "" || len(parts[2]) > 684 {
			return grantClaims{}, false
		}
		expiresStr, payloadB64, sig = parts[1], parts[2], parts[3]
	case version == "pv2" && len(parts) == 4:
		if parts[2] == "" || len(parts[2]) > 1536 {
			return grantClaims{}, false
		}
		expiresStr, payloadB64, sig = parts[1], parts[2], parts[3]
	default:
		return grantClaims{}, false
	}
	if len(sig) != 43 {
		return grantClaims{}, false
	}
	expires, err := strconv.ParseInt(expiresStr, 10, 64)
	key, exists := s.grantKey(j.Scope)
	if !exists || err != nil || time.Now().Unix() >= expires {
		return grantClaims{}, false
	}
	if version == "pv1" {
		if !hmac.Equal([]byte(sig), []byte(grantSignature(key, j, expiresStr, payloadB64))) {
			return grantClaims{}, false
		}
		var watermark string
		if payloadB64 != "" {
			raw, err := base64.RawURLEncoding.DecodeString(payloadB64)
			if err != nil {
				return grantClaims{}, false
			}
			var ok bool
			watermark, ok = normalizeWatermark(string(raw))
			if !ok {
				return grantClaims{}, false
			}
		}
		policy := grantPolicy{Watermark: watermark}.forJob(j)
		return grantClaims{Expires: time.Unix(expires, 0).UTC(), Watermark: policy.Watermark, Policy: policy}, true
	}

	if !hmac.Equal([]byte(sig), []byte(grantSignatureV2(key, j, expiresStr, payloadB64))) {
		return grantClaims{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payloadB64)
	if err != nil {
		return grantClaims{}, false
	}
	var policy grantPolicy
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&policy); err != nil {
		return grantClaims{}, false
	}
	norm, ok := policy.normalized()
	if !ok {
		return grantClaims{}, false
	}
	norm = norm.forJob(j)
	return grantClaims{Expires: time.Unix(expires, 0).UTC(), Watermark: norm.Watermark, Policy: norm}, true
}

func (s *handler) allowsGrant(token string, j preview.Job) bool {
	_, ok := s.parseGrant(token, j)
	return ok
}

func (s *handler) authorized(w http.ResponseWriter, r *http.Request, grant string, scopeOnly bool) (preview.Job, bool) {
	id := r.PathValue("id")
	if !idPattern.MatchString(id) {
		s.writePreviewFailure(w, r, http.StatusNotFound, "preview_not_found")
		return preview.Job{}, false
	}
	caller := s.requestScope(r)
	if caller == "" && (scopeOnly || !isGrantToken(grant)) {
		w.Header().Set("WWW-Authenticate", `Basic realm="file-preview"`)
		s.writePreviewFailure(w, r, http.StatusUnauthorized, "authorization_required")
		return preview.Job{}, false
	}
	j, err := s.previews.Get(r.Context(), id)
	if errors.Is(err, preview.ErrNotFound) {
		s.writePreviewFailure(w, r, http.StatusNotFound, "preview_not_found")
		return preview.Job{}, false
	}
	if err != nil {
		s.previewInternalError(w, r, err)
		return preview.Job{}, false
	}
	if caller != j.Scope && (scopeOnly || !s.allowsGrant(grant, j)) {
		s.writePreviewFailure(w, r, http.StatusNotFound, "preview_not_found")
		return preview.Job{}, false
	}
	return j, true
}
