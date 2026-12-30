// Package web holds the Tollgate dashboard: a Vite, React and TypeScript
// app in this directory. "make web" builds it into dist/, and the tollgate
// binary embeds dist/ (ADR 0033). The dashboard reads only the admin API.
package web

import (
	"bytes"
	"compress/gzip"
	"embed"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ykakade/tollgate/internal/httpgz"
)

//go:embed all:dist
var dist embed.FS

// compressedFiles maps each embedded file to a function that returns its
// gzip body and content type. The function compresses the file at the
// first call and returns the same bytes after that.
func compressedFiles(fsys fs.FS) (map[string]func() ([]byte, string), error) {
	files := make(map[string]func() ([]byte, string))
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		files[name] = sync.OnceValues(func() ([]byte, string) {
			data, err := fs.ReadFile(fsys, name)
			if err != nil || len(data) < httpgz.MinSize {
				return nil, ""
			}
			contentType := mime.TypeByExtension(path.Ext(name))
			if contentType == "" {
				contentType = http.DetectContentType(data)
			}
			if !httpgz.Compressible(contentType) {
				return nil, ""
			}
			var out bytes.Buffer
			zw, err := gzip.NewWriterLevel(&out, gzip.BestCompression)
			if err != nil {
				return nil, ""
			}
			_, _ = zw.Write(data)
			_ = zw.Close()
			if out.Len() >= len(data) {
				return nil, ""
			}
			return out.Bytes(), contentType
		})
		return nil
	})
	return files, err
}

// urlFilePath maps a URL path to a name in the embedded file system.
func urlFilePath(p string) (string, bool) {
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	name := strings.TrimPrefix(path.Clean(p), "/")
	if strings.HasSuffix(p, "/") || name == "" {
		name = path.Join(name, "index.html")
	}
	if !fs.ValidPath(name) {
		return "", false
	}
	return name, true
}

// Handler serves the built dashboard. The files in assets/ have a hash in
// their names, so clients can keep them. Other files, such as index.html,
// must be checked again on each load.
func Handler() (http.Handler, error) {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		return nil, fmt.Errorf("open dashboard files: %w", err)
	}
	files := http.FileServerFS(sub)
	gzipped, err := compressedFiles(sub)
	if err != nil {
		return nil, fmt.Errorf("read dashboard files: %w", err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		w.Header().Set("Vary", "Accept-Encoding")
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
			r.Header.Get("Range") == "" &&
			!strings.HasSuffix(r.URL.Path, "/index.html") &&
			httpgz.AcceptsGzip(r) {
			if name, ok := urlFilePath(r.URL.Path); ok {
				if gzipFile, ok := gzipped[name]; ok {
					if body, contentType := gzipFile(); body != nil {
						h := w.Header()
						h.Set("Content-Encoding", "gzip")
						h.Set("Content-Type", contentType)
						h.Set("Content-Length", strconv.Itoa(len(body)))
						http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(body))
						return
					}
				}
			}
		}
		files.ServeHTTP(w, r)
	}), nil
}
