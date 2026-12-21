package web

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
)

func Static() (string, http.Handler, error) {
	root, err := fs.Sub(assets, "static")
	if err != nil {
		return "", nil, err
	}
	hash := sha256.New()
	err = fs.WalkDir(root, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		io.WriteString(hash, path+"\x00")
		file, err := root.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()
		_, err = io.Copy(hash, file)
		return err
	})
	if err != nil {
		return "", nil, err
	}
	prefix := "/static/" + hex.EncodeToString(hash.Sum(nil))[:10]
	files := http.StripPrefix(prefix+"/", http.FileServer(http.FS(root)))
	return prefix, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, prefix+"/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		files.ServeHTTP(w, r)
	}), nil
}

func acceptsGzip(header string) bool {
	for _, entry := range strings.Split(header, ",") {
		parts := strings.Split(entry, ";")
		if strings.TrimSpace(parts[0]) != "gzip" {
			continue
		}
		quality := 1.0
		for _, param := range parts[1:] {
			key, value, ok := strings.Cut(strings.TrimSpace(param), "=")
			if ok && key == "q" {
				q, err := strconv.ParseFloat(value, 64)
				if err != nil {
					quality = 0
				} else {
					quality = q
				}
			}
		}
		return quality > 0
	}
	return false
}
func compressible(t string) bool {
	return strings.HasPrefix(t, "text/") || strings.HasPrefix(t, "application/json") || strings.HasPrefix(t, "application/javascript") || strings.HasPrefix(t, "image/svg+xml")
}

type gzipWriter struct {
	http.ResponseWriter
	gzip   *gzip.Writer
	wrote  bool
	method string
}

func (w *gzipWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *gzipWriter) WriteHeader(code int) {
	if w.wrote {
		return
	}
	if code < 200 {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.wrote = true
	if code != 204 && code != 206 && code != 304 && w.method != "HEAD" && w.Header().Get("Content-Encoding") == "" && compressible(w.Header().Get("Content-Type")) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Del("Content-Length")
		w.gzip = gzip.NewWriter(w.ResponseWriter)
	}
	w.ResponseWriter.WriteHeader(code)
}
func (w *gzipWriter) Write(data []byte) (int, error) {
	if !w.wrote {
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", http.DetectContentType(data))
		}
		w.WriteHeader(200)
	}
	if w.gzip != nil {
		return w.gzip.Write(data)
	}
	return w.ResponseWriter.Write(data)
}
func (w *gzipWriter) Flush() {
	if !w.wrote {
		w.WriteHeader(200)
	}
	if w.gzip != nil {
		w.gzip.Flush()
	}
	http.NewResponseController(w.ResponseWriter).Flush()
}
func Gzip(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Accept-Encoding")
		if !acceptsGzip(r.Header.Get("Accept-Encoding")) || r.Header.Get("Upgrade") != "" {
			next.ServeHTTP(w, r)
			return
		}
		wrapped := &gzipWriter{ResponseWriter: w, method: r.Method}
		defer func() {
			if wrapped.gzip != nil {
				wrapped.gzip.Close()
			}
		}()
		next.ServeHTTP(wrapped, r)
	})
}
