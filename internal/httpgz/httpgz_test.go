package httpgz

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAcceptsGzip(t *testing.T) {
	tests := []struct {
		name   string
		values []string
		want   bool
	}{
		{"no header", nil, false},
		{"empty", []string{""}, false},
		{"gzip", []string{"gzip"}, true},
		{"x-gzip", []string{"x-gzip"}, true},
		{"case", []string{"GZip"}, true},
		{"list", []string{"br, deflate, gzip"}, true},
		{"other only", []string{"br, deflate"}, false},
		{"identity", []string{"identity"}, false},
		{"q half", []string{"gzip;q=0.5"}, true},
		{"q zero", []string{"gzip;q=0"}, false},
		{"q zero decimal", []string{"gzip;q=0.000"}, false},
		{"q one", []string{"gzip;q=1.0"}, true},
		{"spaces", []string{"gzip ; q = 0.2"}, true},
		{"wildcard", []string{"*"}, true},
		{"wildcard zero", []string{"*;q=0"}, false},
		{"wildcard and gzip", []string{"*, gzip"}, true},
		{"wildcard zero and gzip", []string{"*;q=0, gzip"}, true},
		{"gzip zero and wildcard", []string{"gzip;q=0, *"}, false},
		{"wildcard half", []string{"*;q=0.5"}, true},
		{"extra parameter", []string{"gzip;level=9;q=0"}, false},
		{"bad q", []string{"gzip;q=high"}, false},
		{"q over one", []string{"gzip;q=2"}, false},
		{"multiple headers", []string{"br", "gzip;q=0.4"}, true},
		{"multiple headers zero", []string{"gzip", "gzip;q=0"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
			for _, v := range tt.values {
				r.Header.Add("Accept-Encoding", v)
			}
			if got := AcceptsGzip(r); got != tt.want {
				t.Errorf("AcceptsGzip(%q) = %v, want %v", tt.values, got, tt.want)
			}
		})
	}
}

func TestCompressible(t *testing.T) {
	tests := []struct {
		contentType string
		want        bool
	}{
		{"application/json", true},
		{"application/json; charset=utf-8", true},
		{"text/html; charset=utf-8", true},
		{"text/javascript", true},
		{"application/problem+json", true},
		{"image/svg+xml", true},
		{"application/wasm", true},
		{"image/png", false},
		{"font/woff2", false},
		{"application/gzip", false},
		{"video/mp4", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := Compressible(tt.contentType); got != tt.want {
			t.Errorf("Compressible(%q) = %v, want %v", tt.contentType, got, tt.want)
		}
	}
}
