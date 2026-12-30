// Package httpgz gives the gzip negotiation and media type checks of the
// admin listener.
package httpgz

import (
	"math"
	"net/http"
	"strconv"
	"strings"
)

// MinSize is the smallest body that the admin listener compresses.
const MinSize = 1024

// AcceptsGzip reports whether the request accepts the gzip content
// coding. It reads all Accept-Encoding header values and applies explicit
// q values before a wildcard.
func AcceptsGzip(r *http.Request) bool {
	explicit, wildcard := -1.0, -1.0
	for _, line := range r.Header.Values("Accept-Encoding") {
		for _, item := range strings.Split(line, ",") {
			parts := strings.Split(item, ";")
			coding := strings.ToLower(strings.TrimSpace(parts[0]))
			if coding == "" {
				continue
			}
			q := 1.0
			for _, param := range parts[1:] {
				name, value, ok := strings.Cut(param, "=")
				if !ok || !strings.EqualFold(strings.TrimSpace(name), "q") {
					continue
				}
				f, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
				if err != nil || math.IsNaN(f) || f < 0 || f > 1 {
					q = 0
					break
				}
				q = f
			}
			switch coding {
			case "gzip", "x-gzip":
				if explicit < 0 {
					explicit = q
				} else {
					explicit = min(explicit, q)
				}
			case "*":
				if wildcard < 0 {
					wildcard = q
				} else {
					wildcard = min(wildcard, q)
				}
			}
		}
	}
	if explicit >= 0 {
		return explicit > 0
	}
	return wildcard > 0
}

// Compressible reports whether a content type can become smaller with
// gzip. Types that are already compressed, such as images with pixels, are
// not compressible.
func Compressible(contentType string) bool {
	mediaType, _, _ := strings.Cut(contentType, ";")
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	if strings.HasPrefix(mediaType, "text/") {
		return true
	}
	if strings.HasSuffix(mediaType, "+json") || strings.HasSuffix(mediaType, "+xml") {
		return true
	}
	switch mediaType {
	case "application/json", "application/javascript", "application/xml", "application/wasm":
		return true
	}
	return false
}
