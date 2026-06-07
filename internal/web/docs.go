package web

import (
	"errors"
	"io/fs"
	"net/http"
	"path"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
)

// DocsAPI serves the docs/ tree and file content endpoints (#574).
// FS is the fs.FS rooted at the docs/ directory.
type DocsAPI struct {
	FS fs.FS
}

// DocsTreeNode is one entry in the tree response.
type DocsTreeNode struct {
	Type     string         `json:"type"` // "folder" or "file"
	Name     string         `json:"name"`
	Path     string         `json:"path"`
	Children []DocsTreeNode `json:"children,omitempty"`
}

// DocsTreeResponse is the payload for GET /api/docs.
type DocsTreeResponse struct {
	Nodes []DocsTreeNode `json:"nodes"`
}

// DocsFileResponse is the payload for GET /api/docs/file.
type DocsFileResponse struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

func (a *DocsAPI) register(r *gin.Engine) {
	g := r.Group("/api/docs")
	g.GET("", a.getTree)
	g.GET("/file", a.getFile)
}

func (a *DocsAPI) getTree(c *gin.Context) {
	nodes, err := buildDocsTree(a.FS, "")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			c.JSON(http.StatusOK, DocsTreeResponse{Nodes: []DocsTreeNode{}})
			return
		}
		WriteError(c, http.StatusInternalServerError, ErrCodeListFailed, err.Error())
		return
	}
	c.JSON(http.StatusOK, DocsTreeResponse{Nodes: nodes})
}

// buildDocsTree recursively lists entries under relBase within fsys.
// relBase is the relative path prefix from the docs/ root (empty string for the root itself).
// Directories with no .md descendants are omitted from the result.
func buildDocsTree(fsys fs.FS, relBase string) ([]DocsTreeNode, error) {
	dir := relBase
	if dir == "" {
		dir = "."
	}
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}

	nodes := make([]DocsTreeNode, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		relPath := name
		if relBase != "" {
			relPath = relBase + "/" + name
		}

		if e.IsDir() {
			children, err := buildDocsTree(fsys, relPath)
			if err != nil {
				return nil, err
			}
			if len(children) == 0 {
				continue
			}
			nodes = append(nodes, DocsTreeNode{
				Type:     "folder",
				Name:     name,
				Path:     relPath,
				Children: children,
			})
		} else {
			if strings.ToLower(path.Ext(name)) != ".md" {
				continue
			}
			nodes = append(nodes, DocsTreeNode{
				Type: "file",
				Name: name,
				Path: relPath,
			})
		}
	}

	// Sort: directories first, then files; each group alphabetically by name.
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].Type != nodes[j].Type {
			return nodes[i].Type == "folder"
		}
		return nodes[i].Name < nodes[j].Name
	})

	return nodes, nil
}

func (a *DocsAPI) getFile(c *gin.Context) {
	relPath := c.Query("path")
	if relPath == "" {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "path is required")
		return
	}

	// Reject absolute paths.
	if strings.HasPrefix(relPath, "/") {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "path must be relative")
		return
	}
	// Reject backslash separators (Windows-style traversal attempts).
	if strings.Contains(relPath, "\\") {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "path must not contain backslashes")
		return
	}
	// Only .md files are served.
	if strings.ToLower(path.Ext(relPath)) != ".md" {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "path must have .md extension")
		return
	}

	// Clean the path and reject any traversal that escapes the docs root.
	clean := path.Clean(relPath)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "invalid file path")
		return
	}

	fi, err := fs.Stat(a.FS, clean)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			WriteError(c, http.StatusNotFound, ErrCodeNotFound, "file not found")
			return
		}
		WriteError(c, http.StatusInternalServerError, ErrCodeReadFailed, err.Error())
		return
	}
	if fi.IsDir() {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "path is a directory, not a file")
		return
	}

	content, err := fs.ReadFile(a.FS, clean)
	if err != nil {
		WriteError(c, http.StatusInternalServerError, ErrCodeReadFailed, err.Error())
		return
	}

	c.JSON(http.StatusOK, DocsFileResponse{
		Path:    relPath,
		Content: string(content),
	})
}
