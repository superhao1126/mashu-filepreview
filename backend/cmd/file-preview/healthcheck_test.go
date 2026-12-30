package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHealthcheckURL(t *testing.T) {
	cases := []struct {
		listen string
		want   string
	}{
		{"0.0.0.0:7788", "http://127.0.0.1:7788/healthz"},
		{"[::]:7788", "http://127.0.0.1:7788/healthz"},
		{":7788", "http://127.0.0.1:7788/healthz"},
		{"127.0.0.1:8080", "http://127.0.0.1:8080/healthz"},
		{"[::1]:9000", "http://[::1]:9000/healthz"},
	}
	for _, tc := range cases {
		got, err := healthcheckURL(tc.listen)
		if err != nil || got != tc.want {
			t.Fatalf("healthcheckURL(%q) = (%q, %v), want (%q, nil)", tc.listen, got, err, tc.want)
		}
	}
}

func TestRunHealthcheck(t *testing.T) {
	status := http.StatusNoContent
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()

	listen := strings.TrimPrefix(srv.URL, "http://")
	t.Setenv("PREVIEW_LISTEN", listen)
	if err := runHealthcheck(""); err != nil {
		t.Fatalf("expected healthy 204 response, got error: %v", err)
	}

	status = http.StatusServiceUnavailable
	if err := runHealthcheck(""); err == nil {
		t.Fatal("expected error for non-204 healthcheck response")
	}
}
