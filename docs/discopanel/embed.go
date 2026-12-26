package docs

import (
	"embed"
	"io/fs"
)

//go:embed all:src/content/docs
var files embed.FS

// DocsFS returns the embedded DiscoPanel documentation filesystem.
func DocsFS() (fs.FS, error) {
	return fs.Sub(files, "src/content/docs")
}
