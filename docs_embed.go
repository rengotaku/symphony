//go:build !dev

package main

import (
	"embed"
	"io/fs"
)

//go:embed all:docs
var embeddedDocs embed.FS

func docsFS() fs.FS {
	sub, err := fs.Sub(embeddedDocs, "docs")
	if err != nil {
		panic(err)
	}
	return sub
}
