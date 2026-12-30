package frontend

import (
	"embed"
	"io/fs"
)

//go:embed src/*.html src/assets/*
var files embed.FS

// Files returns the assets for the same-origin upload and preview pages.
func Files() fs.FS {
	return files
}
