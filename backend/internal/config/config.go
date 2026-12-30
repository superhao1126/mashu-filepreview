package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"file-preview/backend/internal/source"
)

type AppCredential struct {
	AppKey    string `json:"app_key"`
	AppSecret string `json:"app_secret"`
}

type Config struct {
	Listen               string
	DataDir              string
	PDFJSDir             string
	OfficeRevision       string
	FrameAncestors       string
	Credentials          []AppCredential
	QueueSize            int
	Workers              int
	OfficeConcurrency    int
	OfficeKeepAlive      time.Duration
	ParallelUploads      int
	MaxUpload            int64
	MaxArtifact          int64
	Timeout              time.Duration
	GrantTTL             time.Duration
	SourceHosts          []string
	SourceTimeout        time.Duration
	URLAESKey            string
	LogLevel             string
	LogFormat            string
	LogDir               string
	LogMaxSizeMB         int
	LogMaxBackups        int
	CacheTTL             time.Duration
	CacheMaxBytes        int64
	CacheCleanupInterval time.Duration
	DemoMode             bool
	DemoSamplesDir       string
	DemoMaxUpload        int64
}

var (
	hostPattern = regexp.MustCompile(`^[a-zA-Z0-9.\-:\[\]]+$`)
)

type fileConfig struct {
	Host                   string          `json:"host"`
	Port                   *int            `json:"port"`
	DataDir                string          `json:"data_dir"`
	AppKey                 string          `json:"app_key"`
	AppSecret              string          `json:"app_secret"`
	Apps                   []AppCredential `json:"apps"`
	OfficeRevision         string          `json:"office_revision"`
	Workers                *int     `json:"workers"`
	OfficeConcurrency      *int     `json:"office_concurrency"`
	OfficeKeepAliveSeconds *int     `json:"office_keep_alive_seconds"`
	FrameOrigins           []string `json:"frame_origins"`
	SourceHosts            []string `json:"source_hosts"`
	URLAESKey              string   `json:"url_aes_key"`
	LogLevel               string   `json:"log_level"`
	LogFormat              string   `json:"log_format"`
	LogDir                 string   `json:"log_dir"`
	CacheTTLDays           *int     `json:"cache_ttl_days"`
	CacheMaxMB             *int     `json:"cache_max_mb"`
	CacheCleanupMinutes    *int     `json:"cache_cleanup_minutes"`
	DemoMode               *bool    `json:"demo_mode"`
	DemoSamplesDir         string   `json:"demo_samples_dir"`
	DemoMaxUploadMiB       *int     `json:"demo_max_upload_mib"`
}

func defaultWorkers() int {
	n := runtime.NumCPU()
	if n < 2 {
		return 2
	}
	if n > 4 {
		return 4
	}
	return n
}

func defaultOfficeConcurrency(workers int) int {
	n := runtime.NumCPU() / 2
	if n < 2 {
		n = 2
	}
	if n > 4 {
		n = 4
	}
	if workers > 0 && n > workers {
		return workers
	}
	return n
}

// Load reads config.json in the working directory unless an explicit path is supplied.
func Load(configPath string) (Config, error) {
	settings, configDir, err := readConfigFile(configPath)
	if err != nil {
		return Config{}, err
	}
	port := 7788
	if settings.Port != nil {
		port = *settings.Port
		if port < 1 || port > 65535 {
			return Config{}, errors.New("config port must be between 1 and 65535")
		}
	}
	host := settings.Host
	if host == "" {
		host = "127.0.0.1"
	}
	c := Config{
		Listen:         env("PREVIEW_LISTEN", net.JoinHostPort(host, strconv.Itoa(port))),
		DataDir:        env("PREVIEW_DATA_DIR", configPathValue(configDir, settings.DataDir, "./data")),
		PDFJSDir:       resolvePDFJSDir(configDir),
		OfficeRevision: "libreoffice-local-v2:" + env("PREVIEW_OFFICE_REVISION", settings.OfficeRevision),
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		return c, fmt.Errorf("invalid listen address %q: %w", c.Listen, err)
	}
	ancestors := []string{"'self'"}
	origins := settings.FrameOrigins
	if raw, specified := os.LookupEnv("PREVIEW_FRAME_ORIGINS"); specified {
		origins = strings.Fields(raw)
	}
	for _, value := range origins {
		origin, err := url.Parse(value)
		if err != nil || !validHTTPOrigin(origin) {
			return c, errors.New("PREVIEW_FRAME_ORIGINS must contain space-separated HTTP(S) origins")
		}
		ancestors = append(ancestors, origin.Scheme+"://"+origin.Host)
	}
	c.FrameAncestors = strings.Join(ancestors, " ")
	c.URLAESKey = env("PREVIEW_URL_AES_KEY", settings.URLAESKey)
	if size := len([]byte(c.URLAESKey)); size != 0 && size != 16 && size != 24 && size != 32 {
		return c, errors.New("url_aes_key / PREVIEW_URL_AES_KEY must be 16, 24 or 32 UTF-8 bytes")
	}
	c.SourceHosts = settings.SourceHosts
	if raw, specified := os.LookupEnv("PREVIEW_SOURCE_HOSTS"); specified {
		c.SourceHosts = strings.Fields(raw)
	}
	for i, value := range c.SourceHosts {
		host, err := source.NormalizeHost(value)
		if err != nil {
			return c, errors.New("source_hosts / PREVIEW_SOURCE_HOSTS must contain exact hostnames or IP addresses, without ports or paths")
		}
		c.SourceHosts[i] = host
	}

	var uploadMiB, timeoutSeconds, ttlSeconds, downloadSeconds int
	for _, item := range []struct {
		name     string
		fallback int
		min, max int
		output   *int
	}{
		{"PREVIEW_QUEUE_SIZE", 32, 1, 1000, &c.QueueSize},
		{"PREVIEW_PARALLEL_UPLOADS", 8, 1, 32, &c.ParallelUploads},
		{"PREVIEW_MAX_UPLOAD_MIB", 50, 1, 100, &uploadMiB},
		{"PREVIEW_CONVERSION_SECONDS", 90, 1, 3600, &timeoutSeconds},
		{"PREVIEW_EMBED_SECONDS", 900, 1, 3600, &ttlSeconds},
		{"PREVIEW_DOWNLOAD_SECONDS", 60, 1, 90, &downloadSeconds},
		{"PREVIEW_LOG_MAX_SIZE_MB", 20, 1, 500, &c.LogMaxSizeMB},
		{"PREVIEW_LOG_MAX_BACKUPS", 14, 1, 365, &c.LogMaxBackups},
	} {
		value, err := strconv.Atoi(env(item.name, strconv.Itoa(item.fallback)))
		if err != nil || value < item.min || value > item.max {
			return c, fmt.Errorf("%s must be an integer between %d and %d", item.name, item.min, item.max)
		}
		*item.output = value
	}
	c.Workers, err = resolveIntSetting("PREVIEW_WORKERS", "workers", settings.Workers, defaultWorkers(), 1, 16)
	if err != nil {
		return c, err
	}
	c.OfficeConcurrency, err = resolveIntSetting("PREVIEW_OFFICE_CONCURRENCY", "office_concurrency", settings.OfficeConcurrency, defaultOfficeConcurrency(c.Workers), 1, 16)
	if err != nil {
		return c, err
	}
	officeKeepAliveSeconds, err := resolveIntSetting("PREVIEW_OFFICE_KEEP_ALIVE_SECONDS", "office_keep_alive_seconds", settings.OfficeKeepAliveSeconds, 0, 0, 3600)
	if err != nil {
		return c, err
	}
	c.OfficeKeepAlive = time.Duration(officeKeepAliveSeconds) * time.Second
	c.LogLevel = strings.ToLower(strings.TrimSpace(env("PREVIEW_LOG_LEVEL", fallbackString(settings.LogLevel, "info"))))
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return c, fmt.Errorf("log_level / PREVIEW_LOG_LEVEL must be one of debug, info, warn, error (got %q)", c.LogLevel)
	}
	c.LogFormat = strings.ToLower(strings.TrimSpace(env("PREVIEW_LOG_FORMAT", fallbackString(settings.LogFormat, "text"))))
	switch c.LogFormat {
	case "text", "json":
	default:
		return c, fmt.Errorf("log_format / PREVIEW_LOG_FORMAT must be text or json (got %q)", c.LogFormat)
	}
	rawLogDir := strings.TrimSpace(env("PREVIEW_LOG_DIR", settings.LogDir))
	switch strings.ToLower(rawLogDir) {
	case "off", "none":
		c.LogDir = ""
	case "":
		c.LogDir = filepath.Join(c.DataDir, "logs")
	default:
		if os.Getenv("PREVIEW_LOG_DIR") != "" {
			c.LogDir = rawLogDir
		} else {
			c.LogDir = configPathValue(configDir, rawLogDir, "")
		}
	}
	cacheTTLDays, err := resolveIntSetting("PREVIEW_CACHE_TTL_DAYS", "cache_ttl_days", settings.CacheTTLDays, 30, 0, 3650)
	if err != nil {
		return c, err
	}
	cacheMaxMB, err := resolveIntSetting("PREVIEW_CACHE_MAX_MB", "cache_max_mb", settings.CacheMaxMB, 10240, 0, 1048576)
	if err != nil {
		return c, err
	}
	cacheCleanupMinutes, err := resolveIntSetting("PREVIEW_CACHE_CLEANUP_MINUTES", "cache_cleanup_minutes", settings.CacheCleanupMinutes, 30, 1, 1440)
	if err != nil {
		return c, err
	}
	artifactMiB := min(200, max(100, uploadMiB*2))
	c.MaxUpload = int64(uploadMiB) << 20
	c.MaxArtifact = int64(artifactMiB) << 20
	c.Timeout = time.Duration(timeoutSeconds) * time.Second
	c.GrantTTL = time.Duration(ttlSeconds) * time.Second
	c.SourceTimeout = time.Duration(downloadSeconds) * time.Second
	c.CacheTTL = time.Duration(cacheTTLDays) * 24 * time.Hour
	c.CacheMaxBytes = int64(cacheMaxMB) << 20
	c.CacheCleanupInterval = time.Duration(cacheCleanupMinutes) * time.Minute
	c.Credentials, err = resolveCredentials(settings)
	if err != nil {
		return c, err
	}
	c.DemoMode, err = resolveBoolSetting("PREVIEW_DEMO_MODE", "demo_mode", settings.DemoMode, false)
	if err != nil {
		return c, err
	}
	rawDemoDir := strings.TrimSpace(env("PREVIEW_DEMO_SAMPLES_DIR", settings.DemoSamplesDir))
	if os.Getenv("PREVIEW_DEMO_SAMPLES_DIR") != "" {
		c.DemoSamplesDir = rawDemoDir
	} else {
		c.DemoSamplesDir = configPathValue(configDir, rawDemoDir, "./demo-samples")
	}
	demoUploadMiB, err := resolveIntSetting("PREVIEW_DEMO_MAX_UPLOAD_MIB", "demo_max_upload_mib", settings.DemoMaxUploadMiB, min(10, uploadMiB), 1, 50)
	if err != nil {
		return c, err
	}
	c.DemoMaxUpload = min(c.MaxUpload, int64(demoUploadMiB)<<20)
	return c, nil
}

func resolveCredentials(settings fileConfig) ([]AppCredential, error) {
	var list []AppCredential
	seen := make(map[string]struct{})
	add := func(key, secret, sourceName string) error {
		key = strings.TrimSpace(key)
		secret = strings.TrimSpace(secret)
		if key == "" && secret == "" {
			return nil
		}
		if key == "" || secret == "" {
			return fmt.Errorf("%s must specify both app_key and app_secret", sourceName)
		}
		if _, dup := seen[key]; dup {
			return fmt.Errorf("duplicate app_key %q in configuration", key)
		}
		seen[key] = struct{}{}
		list = append(list, AppCredential{AppKey: key, AppSecret: secret})
		return nil
	}

	envKey := strings.TrimSpace(os.Getenv("PREVIEW_APP_KEY"))
	envSecret := strings.TrimSpace(os.Getenv("PREVIEW_APP_SECRET"))
	if envKey != "" || envSecret != "" {
		if envKey == "" || envSecret == "" {
			return nil, errors.New("PREVIEW_APP_KEY and PREVIEW_APP_SECRET must both be set")
		}
		if err := add(envKey, envSecret, "PREVIEW_APP_KEY/PREVIEW_APP_SECRET"); err != nil {
			return nil, err
		}
	} else {
		if err := add(settings.AppKey, settings.AppSecret, "config app_key/app_secret"); err != nil {
			return nil, err
		}
	}

	for i, item := range settings.Apps {
		if err := add(item.AppKey, item.AppSecret, fmt.Sprintf("config apps[%d]", i)); err != nil {
			return nil, err
		}
	}
	return list, nil
}

func resolveBoolSetting(envName, jsonName string, fileValue *bool, fallback bool) (bool, error) {
	if raw, ok := os.LookupEnv(envName); ok && strings.TrimSpace(raw) != "" {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "1", "true", "yes", "on":
			return true, nil
		case "0", "false", "no", "off":
			return false, nil
		default:
			return false, fmt.Errorf("%s / %s must be a boolean (true/false)", jsonName, envName)
		}
	}
	if fileValue != nil {
		return *fileValue, nil
	}
	return fallback, nil
}

func resolveIntSetting(envName, jsonName string, fileValue *int, fallback, min, max int) (int, error) {
	value := fallback
	if raw, ok := os.LookupEnv(envName); ok && strings.TrimSpace(raw) != "" {
		parsed, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil {
			return 0, fmt.Errorf("%s / %s must be an integer between %d and %d", jsonName, envName, min, max)
		}
		value = parsed
	} else if fileValue != nil {
		value = *fileValue
	}
	if value < min || value > max {
		return 0, fmt.Errorf("%s / %s must be an integer between %d and %d", jsonName, envName, min, max)
	}
	return value, nil
}

func fallbackString(value, fallback string) string {
	if strings.TrimSpace(value) != "" {
		return value
	}
	return fallback
}

func readConfigFile(explicitPath string) (fileConfig, string, error) {
	var settings fileConfig
	path := explicitPath
	if path == "" {
		path = "config.json"
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) && explicitPath == "" {
		return settings, "", nil
	}
	if err != nil {
		return settings, "", err
	}
	defer file.Close()
	const maxConfigBytes = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(file, maxConfigBytes+1))
	if err != nil {
		return settings, "", fmt.Errorf("read %s: %w", path, err)
	}
	if len(raw) > maxConfigBytes {
		return settings, "", fmt.Errorf("read %s: file exceeds 1 MiB limit", path)
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var parsed *fileConfig
	if err := decoder.Decode(&parsed); err != nil {
		return settings, "", fmt.Errorf("read %s: %w", path, err)
	}
	if parsed == nil {
		return settings, "", fmt.Errorf("%s must contain a JSON object", path)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return settings, "", fmt.Errorf("%s must contain one JSON object", path)
	}
	dir, err := filepath.Abs(filepath.Dir(path))
	return *parsed, dir, err
}

func configPathValue(dir, value, fallback string) string {
	if value == "" {
		value = fallback
	}
	if dir != "" && !filepath.IsAbs(value) {
		return filepath.Join(dir, value)
	}
	return value
}

func validHTTPOrigin(u *url.URL) bool {
	return (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" &&
		hostPattern.MatchString(u.Host) && u.User == nil && u.Path == "" && u.RawQuery == "" &&
		!u.ForceQuery && u.Fragment == ""
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func resolvePDFJSDir(configDir string) string {
	var candidates []string
	if configDir != "" {
		candidates = append(candidates, filepath.Join(configDir, "pdfjs"))
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "pdfjs"))
	}
	candidates = append(candidates, "./pdfjs")
	if configDir != "" {
		candidates = append(candidates, filepath.Join(configDir, "frontend", "node_modules", "pdfjs-dist"))
	}
	candidates = append(candidates, "./frontend/node_modules/pdfjs-dist")

	for _, dir := range candidates {
		if hasPDFJSAssets(dir) {
			return dir
		}
	}
	if info, err := os.Stat("frontend"); err == nil && info.IsDir() {
		return "./frontend/node_modules/pdfjs-dist"
	}
	return "./pdfjs"
}

func hasPDFJSAssets(dir string) bool {
	for _, rel := range []string{
		filepath.Join("build", "pdf.min.mjs"),
		filepath.Join("build", "pdf.worker.min.mjs"),
	} {
		info, err := os.Stat(filepath.Join(dir, rel))
		if err != nil || info.IsDir() {
			return false
		}
	}
	return true
}
