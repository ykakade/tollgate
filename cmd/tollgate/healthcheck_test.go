package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ykakade/tollgate/internal/config"
)

func TestHealthcheck(t *testing.T) {
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer healthy.Close()
	unhealthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer unhealthy.Close()
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL + "/healthz"
	closed.Close()

	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{name: "healthy", args: []string{"-url", healthy.URL + "/healthz"}, wantCode: exitOK, wantStdout: "Tollgate is healthy"},
		{name: "unhealthy status", args: []string{"-url", unhealthy.URL + "/healthz"}, wantCode: exitError, wantStderr: "503 Service Unavailable"},
		{name: "not running", args: []string{"-url", closedURL}, wantCode: exitError, wantStderr: "Tollgate is not healthy"},
		{name: "bad URL", args: []string{"-url", "http://[::1"}, wantCode: exitUsage, wantStderr: "is not valid"},
		{name: "argument", args: []string{"x"}, wantCode: exitUsage, wantStderr: `The argument "x" is not known.`},
		{name: "help", args: []string{"-h"}, wantCode: exitOK, wantStderr: "Usage: tollgate healthcheck"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := runCmd(append([]string{"healthcheck"}, tt.args...)...)
			if code != tt.wantCode {
				t.Errorf("run() = %d, want %d; stderr: %s", code, tt.wantCode, stderr)
			}
			checkContains(t, "stdout", stdout, tt.wantStdout)
			checkContains(t, "stderr", stderr, tt.wantStderr)
		})
	}
}

func TestDefaultHealthURLMatchesDefaultListen(t *testing.T) {
	if want := config.DefaultListen + "/healthz"; !strings.HasSuffix(defaultHealthURL, want) {
		t.Errorf("defaultHealthURL = %q, want it to end with %q", defaultHealthURL, want)
	}
}
