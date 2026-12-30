package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadDotEnvAndPrecedence(t *testing.T) {
	isolateEnvironment(t)
	dir := t.TempDir()
	envFile := filepath.Join(dir, ".env")
	cfgFile := filepath.Join(dir, "config.json")

	// Missing .env is silently ignored.
	if loaded, err := LoadDotEnv(envFile); err != nil || loaded != "" {
		t.Fatalf("missing .env returned loaded=%q err=%v", loaded, err)
	}

	content := "\ufeff# 本地开发配置\n" +
		"PREVIEW_CACHE_MAX_MB=5 # MiB 注释\n" +
		"export PREVIEW_CACHE_CLEANUP_MINUTES=1\n" +
		"PREVIEW_LOG_LEVEL='debug'\n" +
		"PREVIEW_SOURCE_HOSTS=\"localhost 127.0.0.1\" # 内网调试\n"
	if err := os.WriteFile(envFile, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, cfgFile, `{"cache_max_mb":1024,"cache_cleanup_minutes":30,"log_level":"info"}`)

	// Existing environment variable must take precedence over .env.
	t.Setenv("PREVIEW_CACHE_MAX_MB", "12")
	for _, k := range []string{"PREVIEW_CACHE_CLEANUP_MINUTES", "PREVIEW_LOG_LEVEL", "PREVIEW_SOURCE_HOSTS"} {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}

	loaded, err := LoadDotEnv(DotEnvPathForConfig(cfgFile))
	if err != nil || loaded != envFile {
		t.Fatalf("LoadDotEnv failed: loaded=%q err=%v", loaded, err)
	}

	cfg, err := Load(cfgFile)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.CacheMaxBytes != 12<<20 {
		t.Fatalf("existing env did not override .env: got %d", cfg.CacheMaxBytes)
	}
	if cfg.CacheCleanupInterval != time.Minute {
		t.Fatalf(".env did not override config.json cleanup interval: got %v", cfg.CacheCleanupInterval)
	}
	if cfg.LogLevel != "debug" {
		t.Fatalf(".env did not set log level: got %q", cfg.LogLevel)
	}
	if len(cfg.SourceHosts) != 2 || cfg.SourceHosts[0] != "localhost" || cfg.SourceHosts[1] != "127.0.0.1" {
		t.Fatalf(".env did not set source hosts: %v", cfg.SourceHosts)
	}
}

func TestLoadDotEnvRejectsMalformedSyntax(t *testing.T) {
	for name, body := range map[string]string{
		"missing_equals":      "JUST_A_KEY\n",
		"invalid_key":         "123BAD=1\n",
		"unterminated_single": "PREVIEW_LOG_LEVEL='debug\n",
		"unterminated_double": "PREVIEW_LOG_LEVEL=\"debug\n",
		"trailing_garbage":    "PREVIEW_LOG_LEVEL=\"debug\" extra\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), ".env")
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadDotEnv(path); err == nil {
				t.Fatalf("expected parse error for %s", name)
			}
		})
	}
}

func TestActivePreviewEnvMasksSecretsAndSorts(t *testing.T) {
	isolateEnvironment(t)
	t.Setenv("PREVIEW_CACHE_MAX_MB", "5")
	t.Setenv("PREVIEW_APP_SECRET", "super_secret_value_1234567890123456")
	t.Setenv("PREVIEW_URL_AES_KEY", "1234567890123456")
	t.Setenv("PREVIEW_LOG_LEVEL", "debug")

	got := ActivePreviewEnv()
	want := map[string]string{
		"PREVIEW_APP_SECRET":   "***",
		"PREVIEW_CACHE_MAX_MB": "5",
		"PREVIEW_LOG_LEVEL":    "debug",
		"PREVIEW_URL_AES_KEY":  "***",
	}
	for i := 1; i < len(got); i++ {
		if got[i-1].Key >= got[i].Key {
			t.Fatalf("ActivePreviewEnv not sorted: %+v", got)
		}
	}
	seen := make(map[string]string, len(got))
	for _, item := range got {
		seen[item.Key] = item.Value
	}
	for k, v := range want {
		if seen[k] != v {
			t.Fatalf("ActivePreviewEnv[%s] = %q, want %q", k, seen[k], v)
		}
	}
}
