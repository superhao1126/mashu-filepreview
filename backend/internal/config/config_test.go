package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func isolateEnvironment(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"PREVIEW_LISTEN", "PREVIEW_DATA_DIR",
		"PREVIEW_APP_KEY", "PREVIEW_APP_SECRET",
		"PREVIEW_SOURCE_HOSTS", "PREVIEW_URL_AES_KEY", "PREVIEW_DOWNLOAD_SECONDS",
		"PREVIEW_LOG_LEVEL", "PREVIEW_LOG_FORMAT", "PREVIEW_LOG_DIR",
		"PREVIEW_LOG_MAX_SIZE_MB", "PREVIEW_LOG_MAX_BACKUPS",
		"PREVIEW_CACHE_TTL_DAYS", "PREVIEW_CACHE_MAX_MB", "PREVIEW_CACHE_CLEANUP_MINUTES",
		"PREVIEW_WORKERS", "PREVIEW_OFFICE_CONCURRENCY", "PREVIEW_OFFICE_KEEP_ALIVE_SECONDS",
	} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
}

func TestObsoleteConfigFieldsAreRejected(t *testing.T) {
	isolateEnvironment(t)
	cases := []struct {
		field string
		body  string
	}{
		{"apikey", `{"host":"0.0.0.0","apikey":"legacy_key"}`},
		{"pdfjs_dir", `{"pdfjs_dir":"./pdfjs"}`},
		{"gotenberg_url", `{"gotenberg_url":"http://127.0.0.1:3000"}`},
		{"tokens", `{"tokens":{"business":"` + strings.Repeat("a", 32) + `"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.field, func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), "config.json")
			writeConfig(t, filename, tc.body)
			if _, err := Load(filename); err == nil || !strings.Contains(err.Error(), `unknown field "`+tc.field+`"`) {
				t.Fatalf("obsolete %s configuration was not rejected: %v", tc.field, err)
			}
		})
	}
}

func TestSourceConfiguration(t *testing.T) {
	isolateEnvironment(t)
	filename := filepath.Join(t.TempDir(), "config.json")
	writeConfig(t, filename, `{"source_hosts":["Files.Example.COM.","192.168.1.20"],"url_aes_key":"1234567890123456"}`)
	cfg, err := Load(filename)
	if err != nil || len(cfg.SourceHosts) != 2 || cfg.SourceHosts[0] != "files.example.com" || cfg.URLAESKey != "1234567890123456" {
		t.Fatalf("source config: %+v %v", cfg, err)
	}
	t.Setenv("PREVIEW_SOURCE_HOSTS", "localhost 127.0.0.1")
	cfg, err = Load(filename)
	if err != nil || cfg.SourceHosts[0] != "localhost" {
		t.Fatalf("source env override: %+v %v", cfg, err)
	}
	t.Setenv("PREVIEW_SOURCE_HOSTS", "http://example.com")
	if _, err := Load(filename); err == nil {
		t.Fatal("invalid source host accepted")
	}
	t.Setenv("PREVIEW_SOURCE_HOSTS", "")
	t.Setenv("PREVIEW_URL_AES_KEY", "invalid")
	if _, err := Load(filename); err == nil {
		t.Fatal("invalid AES key accepted")
	}
}

func writeConfig(t *testing.T, filename, content string) {
	t.Helper()
	if err := os.WriteFile(filename, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadDefaultAndConfiguredPort(t *testing.T) {
	isolateEnvironment(t)
	dir := t.TempDir()
	t.Chdir(dir)
	cfg, err := Load("")
	if err != nil || cfg.Listen != "127.0.0.1:7788" {
		t.Fatalf("load default: %s, %v", cfg.Listen, err)
	}

	writeConfig(t, "config.json", `{"port":7799,"data_dir":"cache"}`)
	if err := os.MkdirAll(filepath.Join(dir, "pdfjs", "build"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"pdf.min.mjs", "pdf.worker.min.mjs"} {
		if err := os.WriteFile(filepath.Join(dir, "pdfjs", "build", name), []byte("// pdfjs\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err = Load("")
	if err != nil || cfg.Listen != "127.0.0.1:7799" ||
		cfg.DataDir != filepath.Join(dir, "cache") || cfg.PDFJSDir != filepath.Join(dir, "pdfjs") {
		t.Fatalf("load file: %+v, %v", cfg, err)
	}

	t.Setenv("PREVIEW_LISTEN", "127.0.0.1:7800")
	cfg, err = Load(filepath.Join(dir, "config.json"))
	if err != nil || cfg.Listen != "127.0.0.1:7800" {
		t.Fatalf("load env override: %s, %v", cfg.Listen, err)
	}
}

func TestExternalBindAndInvalidPort(t *testing.T) {
	isolateEnvironment(t)
	configFile := filepath.Join(t.TempDir(), "settings.json")
	writeConfig(t, configFile, `{"host":"0.0.0.0"}`)
	if cfg, err := Load(configFile); err != nil || cfg.Listen != "0.0.0.0:7788" {
		t.Fatalf("external bind failed: %+v %v", cfg, err)
	}
	writeConfig(t, configFile, `{"port":65536}`)
	if _, err := Load(configFile); err == nil {
		t.Fatal("invalid port accepted")
	}
}

func TestLoggingConfiguration(t *testing.T) {
	isolateEnvironment(t)
	dir := t.TempDir()
	filename := filepath.Join(dir, "config.json")
	writeConfig(t, filename, `{"data_dir":"cache"}`)
	cfg, err := Load(filename)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LogLevel != "info" || cfg.LogFormat != "text" || cfg.LogDir != filepath.Join(dir, "cache", "logs") ||
		cfg.LogMaxSizeMB != 20 || cfg.LogMaxBackups != 14 {
		t.Fatalf("unexpected default log config: %+v", cfg)
	}

	writeConfig(t, filename, `{"log_level":"DEBUG","log_format":"json","log_dir":"custom-logs"}`)
	cfg, err = Load(filename)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LogLevel != "debug" || cfg.LogFormat != "json" || cfg.LogDir != filepath.Join(dir, "custom-logs") {
		t.Fatalf("unexpected file log config: %+v", cfg)
	}

	t.Setenv("PREVIEW_LOG_DIR", "off")
	t.Setenv("PREVIEW_LOG_LEVEL", "warn")
	cfg, err = Load(filename)
	if err != nil || cfg.LogDir != "" || cfg.LogLevel != "warn" {
		t.Fatalf("unexpected env log override: %+v (%v)", cfg, err)
	}

	t.Setenv("PREVIEW_LOG_LEVEL", "verbose")
	if _, err := Load(filename); err == nil {
		t.Fatal("invalid log level accepted")
	}
	t.Setenv("PREVIEW_LOG_LEVEL", "info")
	t.Setenv("PREVIEW_LOG_FORMAT", "xml")
	if _, err := Load(filename); err == nil {
		t.Fatal("invalid log format accepted")
	}
}

func TestCacheConfiguration(t *testing.T) {
	isolateEnvironment(t)
	filename := filepath.Join(t.TempDir(), "config.json")
	writeConfig(t, filename, `{}`)
	cfg, err := Load(filename)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CacheTTL != 30*24*time.Hour || cfg.CacheMaxBytes != 10240<<20 || cfg.CacheCleanupInterval != 30*time.Minute {
		t.Fatalf("unexpected default cache config: %+v", cfg)
	}

	writeConfig(t, filename, `{"cache_ttl_days":7,"cache_max_mb":512,"cache_cleanup_minutes":10}`)
	cfg, err = Load(filename)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CacheTTL != 7*24*time.Hour || cfg.CacheMaxBytes != 512<<20 || cfg.CacheCleanupInterval != 10*time.Minute {
		t.Fatalf("unexpected file cache config: %+v", cfg)
	}

	t.Setenv("PREVIEW_CACHE_TTL_DAYS", "0")
	t.Setenv("PREVIEW_CACHE_MAX_MB", "0")
	t.Setenv("PREVIEW_CACHE_CLEANUP_MINUTES", "60")
	cfg, err = Load(filename)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CacheTTL != 0 || cfg.CacheMaxBytes != 0 || cfg.CacheCleanupInterval != 60*time.Minute {
		t.Fatalf("unexpected env cache override: %+v", cfg)
	}

	t.Setenv("PREVIEW_CACHE_TTL_DAYS", "-1")
	if _, err := Load(filename); err == nil {
		t.Fatal("negative cache ttl accepted")
	}
	t.Setenv("PREVIEW_CACHE_TTL_DAYS", "30")
	t.Setenv("PREVIEW_CACHE_CLEANUP_MINUTES", "0")
	if _, err := Load(filename); err == nil {
		t.Fatal("zero cleanup interval accepted")
	}
}

func TestAutoDerivedMaxArtifact(t *testing.T) {
	isolateEnvironment(t)
	filename := filepath.Join(t.TempDir(), "config.json")
	writeConfig(t, filename, `{}`)
	t.Setenv("PREVIEW_MAX_ARTIFACT_MIB", "10")

	for _, tc := range []struct {
		uploadMiB   string
		wantArtMiB  int64
	}{
		{"20", 100},
		{"50", 100},
		{"80", 160},
		{"100", 200},
	} {
		t.Setenv("PREVIEW_MAX_UPLOAD_MIB", tc.uploadMiB)
		cfg, err := Load(filename)
		if err != nil {
			t.Fatalf("Load(upload=%s) failed: %v", tc.uploadMiB, err)
		}
		if cfg.MaxArtifact != tc.wantArtMiB<<20 {
			t.Fatalf("upload=%s MiB: got MaxArtifact=%d MiB, want %d MiB", tc.uploadMiB, cfg.MaxArtifact>>20, tc.wantArtMiB)
		}
	}
}

func TestConcurrencyAndOfficePoolConfiguration(t *testing.T) {
	isolateEnvironment(t)
	filename := filepath.Join(t.TempDir(), "config.json")
	writeConfig(t, filename, `{}`)
	cfg, err := Load(filename)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Workers < 2 || cfg.Workers > 4 || cfg.OfficeConcurrency < 2 || cfg.OfficeConcurrency > cfg.Workers || cfg.OfficeKeepAlive != 0 {
		t.Fatalf("unexpected default concurrency config: workers=%d office=%d keepAlive=%v",
			cfg.Workers, cfg.OfficeConcurrency, cfg.OfficeKeepAlive)
	}

	writeConfig(t, filename, `{"workers":6,"office_concurrency":3,"office_keep_alive_seconds":180}`)
	cfg, err = Load(filename)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Workers != 6 || cfg.OfficeConcurrency != 3 || cfg.OfficeKeepAlive != 180*time.Second {
		t.Fatalf("unexpected file concurrency config: %+v", cfg)
	}

	t.Setenv("PREVIEW_WORKERS", "8")
	t.Setenv("PREVIEW_OFFICE_CONCURRENCY", "4")
	t.Setenv("PREVIEW_OFFICE_KEEP_ALIVE_SECONDS", "60")
	cfg, err = Load(filename)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Workers != 8 || cfg.OfficeConcurrency != 4 || cfg.OfficeKeepAlive != 60*time.Second {
		t.Fatalf("unexpected env concurrency override: %+v", cfg)
	}

	t.Setenv("PREVIEW_OFFICE_CONCURRENCY", "0")
	if _, err := Load(filename); err == nil {
		t.Fatal("zero office concurrency accepted")
	}
	t.Setenv("PREVIEW_OFFICE_CONCURRENCY", "2")
	t.Setenv("PREVIEW_OFFICE_KEEP_ALIVE_SECONDS", "-5")
	if _, err := Load(filename); err == nil {
		t.Fatal("negative office keep-alive accepted")
	}
}

func TestConfigFileWithUTF8BOM(t *testing.T) {
	isolateEnvironment(t)
	filename := filepath.Join(t.TempDir(), "config.json")
	bomJSON := "\xef\xbb\xbf{\"host\":\"0.0.0.0\",\"port\":7799}"
	writeConfig(t, filename, bomJSON)
	cfg, err := Load(filename)
	if err != nil {
		t.Fatalf("expected UTF-8 BOM config.json to load cleanly, got: %v", err)
	}
	if cfg.Listen != "0.0.0.0:7799" {
		t.Fatalf("unexpected listen address from BOM config: %q", cfg.Listen)
	}

	// Unknown fields must still be rejected even when prefixed with UTF-8 BOM.
	writeConfig(t, filename, "\xef\xbb\xbf{\"apikey\":\"legacy\"}")
	if _, err := Load(filename); err == nil || !strings.Contains(err.Error(), `unknown field "apikey"`) {
		t.Fatalf("expected unknown field in BOM config to be rejected, got: %v", err)
	}
}

func TestCredentialsConfiguration(t *testing.T) {
	isolateEnvironment(t)
	filename := filepath.Join(t.TempDir(), "config.json")

	// Zero-config returns empty credentials (runtime generates ephemeral dev credentials).
	writeConfig(t, filename, `{}`)
	cfg, err := Load(filename)
	if err != nil || len(cfg.Credentials) != 0 {
		t.Fatalf("zero-config credentials: %+v %v", cfg.Credentials, err)
	}

	// File single + multi-app credentials.
	writeConfig(t, filename, `{"app_key":"fp_primary","app_secret":"secret_primary","apps":[{"app_key":"fp_second","app_secret":"secret_second"}]}`)
	cfg, err = Load(filename)
	if err != nil || len(cfg.Credentials) != 2 ||
		cfg.Credentials[0].AppKey != "fp_primary" || cfg.Credentials[1].AppKey != "fp_second" {
		t.Fatalf("file credentials: %+v %v", cfg.Credentials, err)
	}

	// Env overrides top-level app_key/app_secret while keeping apps[].
	t.Setenv("PREVIEW_APP_KEY", "fp_env")
	t.Setenv("PREVIEW_APP_SECRET", "secret_env")
	cfg, err = Load(filename)
	if err != nil || len(cfg.Credentials) != 2 ||
		cfg.Credentials[0].AppKey != "fp_env" || cfg.Credentials[0].AppSecret != "secret_env" ||
		cfg.Credentials[1].AppKey != "fp_second" {
		t.Fatalf("env override credentials: %+v %v", cfg.Credentials, err)
	}

	// Partial env credentials must fail.
	t.Setenv("PREVIEW_APP_SECRET", "")
	if _, err := Load(filename); err == nil {
		t.Fatal("partial PREVIEW_APP_KEY without PREVIEW_APP_SECRET was accepted")
	}
	t.Setenv("PREVIEW_APP_KEY", "")

	// Duplicate app_key must fail.
	writeConfig(t, filename, `{"app_key":"fp_dup","app_secret":"s1","apps":[{"app_key":"fp_dup","app_secret":"s2"}]}`)
	if _, err := Load(filename); err == nil {
		t.Fatal("duplicate app_key was accepted")
	}

	// Partial file credentials must fail.
	writeConfig(t, filename, `{"app_key":"fp_only"}`)
	if _, err := Load(filename); err == nil {
		t.Fatal("partial file app_key without app_secret was accepted")
	}
}
