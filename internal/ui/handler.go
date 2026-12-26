package ui

import (
	"bytes"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

func NewHandler(files fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(files))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet &&
			r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}

		name := strings.TrimPrefix(
			path.Clean(r.URL.Path),
			"/",
		)

		// Sajikan asset yang benar-benar tersedia.
		if name != "" && name != "index.html" {
			info, err := fs.Stat(files, name)
			if err == nil && !info.IsDir() {
				fileServer.ServeHTTP(w, r)
				return
			}
		}

		// Asset yang tidak ditemukan tidak boleh
		// dikembalikan sebagai HTML.
		if strings.HasPrefix(name, "assets/") ||
			path.Ext(name) != "" {
			http.NotFound(w, r)
			return
		}

		// SPA fallback.
		index, err := fs.ReadFile(files, "index.html")
		if err != nil {
			http.Error(
				w,
				"frontend unavailable",
				http.StatusInternalServerError,
			)
			return
		}

		w.Header().Set(
			"Content-Type",
			"text/html; charset=utf-8",
		)

		http.ServeContent(
			w,
			r,
			"index.html",
			time.Time{},
			bytes.NewReader(index),
		)
	})
}

func Handler() http.Handler {
	files, err := Files()
	if err != nil {
		panic(err)
	}

	return NewHandler(files)
}
