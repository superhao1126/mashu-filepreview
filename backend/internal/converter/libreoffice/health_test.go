package libreoffice

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestClientHealthUnconfiguredAndMissingBinary(t *testing.T) {
	ctx := context.Background()

	var nilClient *Client
	if h := nilClient.Health(ctx); h.Available || h.LastError == "" {
		t.Fatalf("nil client health = %+v, want unavailable with error", h)
	}

	empty := &Client{}
	if h := empty.Health(ctx); h.Available || h.LastError == "" {
		t.Fatalf("empty client health = %+v, want unavailable with error", h)
	}

	missing := &Client{path: filepath.Join(t.TempDir(), "does-not-exist")}
	if h := missing.Health(ctx); h.Available || h.LastError == "" || h.LastCheckedAt == nil {
		t.Fatalf("missing binary health = %+v, want unavailable with error and timestamp", h)
	}
}

func TestClientHealthProbesVersionAndTracksConversionStatus(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stub test is Unix-specific")
	}
	script := filepath.Join(t.TempDir(), "soffice")
	body := `#!/bin/sh
case "$1" in
  -env:UserInstallation=file://*) ;;
  *) exit 1 ;;
esac
[ "$2" = "--headless" ] && [ "$3" = "--version" ] || exit 2
echo 'LibreOffice 25.8.1.2 abcdef'
`
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}

	client := &Client{path: script}
	h := client.Health(context.Background())
	if !h.Available || !strings.HasPrefix(h.Version, "LibreOffice 25.8.1.2") || h.LastCheckedAt == nil {
		t.Fatalf("unexpected probe health: %+v", h)
	}

	client.recordConversionFailure(os.ErrPermission)
	h = client.Health(context.Background())
	if !h.Available || h.ConsecutiveFailures != 1 || h.LastError == "" {
		t.Fatalf("expected recorded failure in health: %+v", h)
	}

	client.recordConversionSuccess()
	h = client.Health(context.Background())
	if !h.Available || h.ConsecutiveFailures != 0 || h.LastError != "" || h.LastSuccessAt == nil {
		t.Fatalf("expected cleared failure after success: %+v", h)
	}
}
