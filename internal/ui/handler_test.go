package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestFrontendHandler(t *testing.T) {
	files := fstest.MapFS{
		"index.html": {
			Data: []byte("<html>DockShift</html>"),
		},
		"assets/app.js": {
			Data: []byte("console.log('dockshift')"),
		},
	}

	handler := NewHandler(files)

	tests := []struct {
		path   string
		status int
		body   string
	}{
		{"/", 200, "DockShift"},
		{"/projects", 200, "DockShift"},
		{"/projects/123", 200, "DockShift"},
		{"/nodes", 200, "DockShift"},
		{"/assets/app.js", 200, "console.log"},
		{"/assets/missing.js", 404, ""},
		{"/favicon.ico", 404, ""},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			req := httptest.NewRequest(
				http.MethodGet,
				tt.path,
				nil,
			)

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tt.status {
				t.Fatalf(
					"expected %d, got %d",
					tt.status,
					rec.Code,
				)
			}

			if tt.body != "" &&
				!strings.Contains(rec.Body.String(), tt.body) {
				t.Errorf(
					"unexpected body: %s",
					rec.Body.String(),
				)
			}
		})
	}
}
