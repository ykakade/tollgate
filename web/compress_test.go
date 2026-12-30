package web_test

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/ykakade/tollgate/internal/admin"
	"github.com/ykakade/tollgate/internal/httpgz"
	"github.com/ykakade/tollgate/web"
)

func dashboardHandler(t *testing.T) http.Handler {
	t.Helper()
	dashboard, err := web.Handler()
	if err != nil {
		t.Fatal(err)
	}
	return admin.Handler(admin.Options{
		Metrics:   http.NotFoundHandler(),
		Dashboard: dashboard,
	})
}

func dashboardGet(t *testing.T, h http.Handler, method, path, encoding, rangeHeader string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
	if encoding != "" {
		req.Header.Set("Accept-Encoding", encoding)
	}
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func gunzip(t *testing.T, body []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if err := zr.Close(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCompressedDashboardFiles(t *testing.T) {
	h := dashboardHandler(t)
	index := dashboardGet(t, h, http.MethodGet, "/", "", "")
	if index.Code != http.StatusOK {
		t.Fatalf("index: %d", index.Code)
	}
	assets := regexp.MustCompile(`(?:src|href)="(/assets/[^" ]+)"`).FindAllStringSubmatch(index.Body.String(), -1)
	if len(assets) < 2 {
		t.Fatal("the production bundle must reference JavaScript and CSS")
	}
	files := []struct {
		path, cache string
	}{{"/", "no-cache"}, {"/favicon.svg", "no-cache"}}
	for _, a := range assets {
		files = append(files, struct{ path, cache string }{a[1], "public, max-age=31536000, immutable"})
	}
	for _, f := range files {
		t.Run(f.path, func(t *testing.T) {
			plain := dashboardGet(t, h, http.MethodGet, f.path, "", "")
			if plain.Code != http.StatusOK {
				t.Fatalf("plain: %d", plain.Code)
			}
			if plain.Header().Get("Content-Encoding") != "" {
				t.Errorf("plain Content-Encoding %q", plain.Header().Get("Content-Encoding"))
			}
			if plain.Header().Get("Vary") != "Accept-Encoding" {
				t.Errorf("plain Vary %q", plain.Header().Get("Vary"))
			}
			if plain.Header().Get("Cache-Control") != f.cache {
				t.Errorf("Cache-Control %q, want %q", plain.Header().Get("Cache-Control"), f.cache)
			}
			if plain.Header().Get("Content-Type") == "" {
				t.Errorf("plain has no Content-Type")
			}
			packed := dashboardGet(t, h, http.MethodGet, f.path, "gzip", "")
			if packed.Code != http.StatusOK {
				t.Fatalf("gzip: %d", packed.Code)
			}
			if packed.Header().Get("Vary") != "Accept-Encoding" {
				t.Errorf("gzip Vary %q", packed.Header().Get("Vary"))
			}
			if packed.Header().Get("Cache-Control") != f.cache {
				t.Errorf("gzip Cache-Control %q, want %q", packed.Header().Get("Cache-Control"), f.cache)
			}
			if packed.Header().Get("Content-Type") != plain.Header().Get("Content-Type") {
				t.Errorf("gzip Content-Type %q, plain %q", packed.Header().Get("Content-Type"), plain.Header().Get("Content-Type"))
			}
			wantGzip := plain.Body.Len() >= httpgz.MinSize
			encoding := packed.Header().Get("Content-Encoding")
			if wantGzip && encoding != "gzip" {
				t.Fatalf("Content-Encoding %q, want gzip for %d bytes", encoding, plain.Body.Len())
			}
			if !wantGzip && encoding != "" {
				t.Fatalf("Content-Encoding %q for small body of %d bytes", encoding, plain.Body.Len())
			}
			if got := packed.Header().Get("Content-Length"); got != fmt.Sprint(packed.Body.Len()) {
				t.Errorf("Content-Length %q, body %d", got, packed.Body.Len())
			}
			body := packed.Body.Bytes()
			if encoding == "gzip" {
				body = gunzip(t, body)
			}
			if !bytes.Equal(body, plain.Body.Bytes()) {
				t.Errorf("decoded body differs from plain body")
			}

			head := dashboardGet(t, h, http.MethodHead, f.path, "gzip", "")
			if head.Code != http.StatusOK || head.Body.Len() != 0 {
				t.Fatalf("HEAD: status %d, body %d", head.Code, head.Body.Len())
			}
			if head.Header().Get("Content-Encoding") != encoding {
				t.Errorf("HEAD Content-Encoding %q, want %q", head.Header().Get("Content-Encoding"), encoding)
			}
			if head.Header().Get("Content-Length") != fmt.Sprint(packed.Body.Len()) {
				t.Errorf("HEAD Content-Length %q, want %d", head.Header().Get("Content-Length"), packed.Body.Len())
			}
			if head.Header().Get("Content-Type") != plain.Header().Get("Content-Type") {
				t.Errorf("HEAD Content-Type %q", head.Header().Get("Content-Type"))
			}
		})
	}
}

func TestDashboardRangeAndConditional(t *testing.T) {
	h := dashboardHandler(t)
	index := dashboardGet(t, h, http.MethodGet, "/", "", "")
	js := regexp.MustCompile(`src="(/assets/[^"]+\.js)"`).FindStringSubmatch(index.Body.String())
	if len(js) < 2 {
		t.Fatal("no JavaScript asset")
	}
	path := js[1]
	plain := dashboardGet(t, h, http.MethodGet, path, "", "")
	if plain.Body.Len() < 1024 {
		t.Fatalf("asset is too small: %d", plain.Body.Len())
	}

	rangeReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	rangeReq.Header.Set("Accept-Encoding", "gzip")
	rangeReq.Header.Set("Range", "bytes=100-199")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, rangeReq)
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("range status %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Errorf("range Content-Encoding %q", got)
	}
	if got := rec.Header().Get("Content-Range"); got != fmt.Sprintf("bytes 100-199/%d", plain.Body.Len()) {
		t.Errorf("Content-Range %q", got)
	}
	if !bytes.Equal(rec.Body.Bytes(), plain.Body.Bytes()[100:200]) {
		t.Errorf("range body differs from the uncompressed file")
	}
	if rec.Header().Get("Vary") != "Accept-Encoding" {
		t.Errorf("range Vary %q", rec.Header().Get("Vary"))
	}

	for _, encoding := range []string{"", "gzip"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		if encoding != "" {
			req.Header.Set("Accept-Encoding", encoding)
		}
		req.Header.Set("If-None-Match", `*`)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			t.Errorf("conditional %q: status %d, body %d", encoding, rec.Code, rec.Body.Len())
		}
		if got := rec.Header().Get("Content-Encoding"); got != "" {
			t.Errorf("conditional %q Content-Encoding %q", encoding, got)
		}
		if rec.Header().Get("Vary") != "Accept-Encoding" || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
			t.Errorf("conditional %q headers: %v", encoding, rec.Header())
		}
	}

	redirect := dashboardGet(t, h, http.MethodGet, "/index.html", "gzip", "")
	if redirect.Code != http.StatusMovedPermanently {
		t.Errorf("/index.html status %d, want 301", redirect.Code)
	}
	missing := dashboardGet(t, h, http.MethodGet, "/assets/absent.js", "gzip", "")
	if missing.Code != http.StatusNotFound || missing.Header().Get("Content-Encoding") != "" || missing.Header().Get("Vary") != "Accept-Encoding" {
		t.Errorf("missing: %d %v", missing.Code, missing.Header())
	}
}

func TestCompressedDashboardConcurrent(t *testing.T) {
	h := dashboardHandler(t)
	index := dashboardGet(t, h, http.MethodGet, "/", "", "")
	js := regexp.MustCompile(`src="(/assets/[^"]+\.js)"`).FindStringSubmatch(index.Body.String())
	if len(js) < 2 {
		t.Fatal("no JavaScript asset")
	}
	path := js[1]
	plain := dashboardGet(t, h, http.MethodGet, path, "", "").Body.Bytes()
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			for range 5 {
				rec := dashboardGet(t, h, http.MethodGet, path, "gzip", "")
				if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
					t.Errorf("status %d, headers %v", rec.Code, rec.Header())
					return
				}
				zr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
				if err != nil {
					t.Errorf("gzip reader: %v", err)
					return
				}
				body, err := io.ReadAll(zr)
				if err != nil {
					t.Errorf("read gzip: %v", err)
					return
				}
				if !bytes.Equal(body, plain) {
					t.Errorf("decoded body differs")
					return
				}
			}
		})
	}
	wg.Wait()
}
