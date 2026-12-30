package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"file-preview/backend/internal/config"
	cadconv "file-preview/backend/internal/converter/cad"
	"file-preview/backend/internal/converter/libreoffice"
	pdfimgconv "file-preview/backend/internal/converter/pdfimage"
	"file-preview/backend/internal/httpapi"
	"file-preview/backend/internal/preview"
	"file-preview/backend/internal/storage/sqlite"
	"file-preview/frontend"
)

func main() {
	configPath := flag.String("config", "", "path to config.json (default: config.json in the current directory)")
	healthcheck := flag.Bool("healthcheck", false, "probe /healthz on the configured listen address and exit 0 when healthy")
	showVersion := flag.Bool("version", false, "print build version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(buildVersion)
		return
	}
	if *healthcheck {
		if err := runHealthcheck(*configPath); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	envFile, err := config.LoadDotEnv(config.DotEnvPathForConfig(*configPath))
	if err != nil {
		fmt.Fprintf(os.Stderr, "加载 .env 失败: %v\n", err)
		os.Exit(1)
	}
	configureTerminalLogging()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *configPath, envFile); err != nil {
		slog.Error("预览服务异常退出", "error", err)
		os.Exit(1)
	}
}

func generateEphemeralCredential() (config.AppCredential, error) {
	var keyBytes [8]byte
	if _, err := rand.Read(keyBytes[:]); err != nil {
		return config.AppCredential{}, err
	}
	var secretBytes [32]byte
	if _, err := rand.Read(secretBytes[:]); err != nil {
		return config.AppCredential{}, err
	}
	return config.AppCredential{
		AppKey:    "fp_" + hex.EncodeToString(keyBytes[:]),
		AppSecret: hex.EncodeToString(secretBytes[:]),
	}, nil
}

func logActivePreviewEnv(envFile string) {
	envTarget := envFile
	if envTarget == "" {
		envTarget = "none"
	}
	vars := config.ActivePreviewEnv()
	attrs := make([]any, 0, 2+len(vars)*2)
	attrs = append(attrs, "env_file", envTarget)
	if len(vars) == 0 {
		attrs = append(attrs, "count", 0)
	} else {
		for _, v := range vars {
			attrs = append(attrs, v.Key, v.Value)
		}
	}
	slog.Info("当前生效环境变量", attrs...)
}

func run(ctx context.Context, configPath, envFile string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	logFile, closeLog, err := configureServiceLogging(cfg.LogLevel, cfg.LogFormat, cfg.LogDir, cfg.LogMaxSizeMB, cfg.LogMaxBackups)
	if err != nil {
		return err
	}
	defer closeLog()
	logActivePreviewEnv(envFile)

	rawCreds := cfg.Credentials
	ephemeralCreds := false
	if len(rawCreds) == 0 {
		gen, err := generateEphemeralCredential()
		if err != nil {
			return fmt.Errorf("generate ephemeral credentials: %w", err)
		}
		rawCreds = []config.AppCredential{gen}
		ephemeralCreds = true
	}
	apiCreds := make([]httpapi.AppCredential, 0, len(rawCreds))
	for _, item := range rawCreds {
		apiCreds = append(apiCreds, httpapi.NewAppCredential(item.AppKey, item.AppSecret))
	}
	credStore := httpapi.NewCredentialStore(apiCreds...)
	localKey := sha256.Sum256([]byte(rawCreds[0].AppSecret))
	if ephemeralCreds {
		slog.Warn("未配置接口凭证，已自动生成临时 AppKey/AppSecret（重启后失效，生产环境请通过 PREVIEW_APP_KEY/PREVIEW_APP_SECRET 或 config.json 固定配置）",
			"app_key", rawCreds[0].AppKey,
			"app_secret", rawCreds[0].AppSecret)
	} else {
		slog.Info("接口凭证已加载",
			"count", len(rawCreds),
			"primary_app_key", rawCreds[0].AppKey)
	}

	packaged := packagedBuild != ""
	converter, err := libreoffice.NewWithOptions(ctx, packaged, libreoffice.Options{
		Concurrency: cfg.OfficeConcurrency,
		KeepAlive:   cfg.OfficeKeepAlive,
	})
	if err != nil {
		if packaged {
			return err
		}
		slog.Warn("Office 转换组件不可用", "error", err)
	}
	defer converter.Close()
	pdfFiles := os.DirFS(cfg.PDFJSDir)
	for _, name := range []string{"build/pdf.min.mjs", "build/pdf.worker.min.mjs"} {
		if _, err := fs.Stat(pdfFiles, name); err != nil {
			return fmt.Errorf("PDF.js missing in %s: %w", cfg.PDFJSDir, err)
		}
	}
	if err := mime.AddExtensionType(".mjs", "text/javascript; charset=utf-8"); err != nil {
		return err
	}
	storage, err := sqlite.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	defer storage.Close()

	listener, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	defer listener.Close()

	pdfImgRenderer := pdfimgconv.New()
	cadConverter := cadconv.New()
	previews := preview.NewService(storage, converter, preview.Options{
		QueueSize: cfg.QueueSize, MaxUpload: cfg.MaxUpload, MaxArtifact: cfg.MaxArtifact,
		Timeout: cfg.Timeout, OfficeRevision: cfg.OfficeRevision,
		ImageRenderer: pdfImgRenderer,
		CADConverter:  cadConverter,
		CacheTTL:      cfg.CacheTTL, CacheMaxBytes: cfg.CacheMaxBytes, CacheCleanupInterval: cfg.CacheCleanupInterval,
	})
	handler, err := httpapi.New(previews, httpapi.Options{
		CredentialStore: credStore, GrantTTL: cfg.GrantTTL, FrameAncestors: cfg.FrameAncestors,
		ParallelUploads: cfg.ParallelUploads, BodyLimit: cfg.MaxUpload + (64 << 10),
		LocalConsole: listener.Addr().(*net.TCPAddr).IP.IsLoopback(), LocalConsoleKey: localKey,
		SourceHosts: cfg.SourceHosts, SourceTimeout: cfg.SourceTimeout,
		URLAESKey: cfg.URLAESKey, Version: buildVersion,
		DemoMode: cfg.DemoMode, DemoSamplesDir: cfg.DemoSamplesDir, DemoMaxUpload: cfg.DemoMaxUpload,
	}, frontend.Files(), pdfFiles)
	if err != nil {
		return err
	}

	workersCtx, cancelWorkers := context.WithCancel(ctx)
	workerErrors, waitWorkers := previews.Run(workersCtx, cfg.Workers)
	defer func() {
		cancelWorkers()
		waitWorkers()
	}()
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	serveErrors := make(chan error, 1)
	go func() { serveErrors <- server.Serve(listener) }()
	loPath := converter.Path()
	if loPath == "" {
		loPath = "unavailable"
	}
	logTarget := logFile
	if logTarget == "" {
		logTarget = "disabled"
	}
	slog.Info("预览服务已启动",
		"version", buildVersion,
		"address", listener.Addr().String(),
		"data_dir", cfg.DataDir,
		"log_file", logTarget,
		"log_level", cfg.LogLevel,
		"log_format", cfg.LogFormat,
		"libreoffice", loPath,
		"pdf_image_engine", pdfImgRenderer.Engine(),
		"cad_dwg_engine", cadConverter.Engine(),
		"workers", cfg.Workers,
		"office_concurrency", cfg.OfficeConcurrency,
		"office_keep_alive_seconds", int(cfg.OfficeKeepAlive/time.Second),
		"queue_size", cfg.QueueSize,
		"max_upload_mib", cfg.MaxUpload>>20,
		"cache_ttl_days", int(cfg.CacheTTL/(24*time.Hour)),
		"cache_max_mb", cfg.CacheMaxBytes>>20,
		"cache_cleanup_minutes", int(cfg.CacheCleanupInterval/time.Minute),
		"demo_mode", cfg.DemoMode)

	select {
	case <-ctx.Done():
	case err = <-workerErrors:
	case err = <-serveErrors:
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
	}
	cancelWorkers()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if shutdownErr := server.Shutdown(shutdownCtx); shutdownErr != nil {
		server.Close()
		err = errors.Join(err, shutdownErr)
	}
	if err == nil {
		slog.Info("预览服务已停止")
	}
	return err
}

func healthcheckURL(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", fmt.Errorf("invalid listen address %q: %w", listen, err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz", nil
}

func runHealthcheck(configPath string) error {
	if _, err := config.LoadDotEnv(config.DotEnvPathForConfig(configPath)); err != nil {
		return err
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	target, err := healthcheckURL(cfg.Listen)
	if err != nil {
		return err
	}
	client := &http.Client{
		Timeout:   3 * time.Second,
		Transport: &http.Transport{Proxy: nil},
	}
	resp, err := client.Get(target)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("healthcheck %s returned HTTP %d", target, resp.StatusCode)
	}
	return nil
}
