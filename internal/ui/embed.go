package ui

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var embeddedFiles embed.FS

func Files() (fs.FS, error) {
	return fs.Sub(embeddedFiles, "dist")
}
