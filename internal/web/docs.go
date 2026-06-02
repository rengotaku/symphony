package web

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
)

// DocsAPI serves the docs/ tree and file content endpoints (#574).
// Root is the absolute path to the docs/ directory.
type DocsAPI struct {
	Root string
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
	nodes, err := buildDocsTree(a.Root, "")
	if err != nil {
		if os.IsNotExist(err) {
			c.JSON(http.StatusOK, DocsTreeResponse{Nodes: []DocsTreeNode{}})
			return
		}
		writeError(c, http.StatusInternalServerError, "LIST_FAILED", err.Error())
		return
	}
	c.JSON(http.StatusOK, DocsTreeResponse{Nodes: nodes})
}

// buildDocsTree recursively lists entries under absDir.
// relBase is the relative path prefix from the docs/ root (empty for the root itself).
// Directories with no .md descendants are omitted from the result.
func buildDocsTree(absDir, relBase string) ([]DocsTreeNode, error) {
	entries, err := os.ReadDir(absDir)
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
			children, err := buildDocsTree(filepath.Join(absDir, name), relPath)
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
			if strings.ToLower(filepath.Ext(name)) != ".md" {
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
		writeError(c, http.StatusBadRequest, "INVALID_PARAM", "path is required")
		return
	}

	// Reject absolute paths.
	if filepath.IsAbs(relPath) {
		writeError(c, http.StatusBadRequest, "INVALID_PARAM", "path must be relative")
		return
	}
	// Reject backslash separators (Windows-style traversal attempts).
	if strings.Contains(relPath, "\\") {
		writeError(c, http.StatusBadRequest, "INVALID_PARAM", "path must not contain backslashes")
		return
	}
	// Only .md files are served.
	if strings.ToLower(filepath.Ext(relPath)) != ".md" {
		writeError(c, http.StatusBadRequest, "INVALID_PARAM", "path must have .md extension")
		return
	}

	absRoot := filepath.Clean(a.Root)
	absPath := filepath.Clean(filepath.Join(absRoot, relPath))

	// Reject any path that escapes the docs/ root after cleaning.
	rootWithSep := absRoot + string(filepath.Separator)
	if !strings.HasPrefix(absPath+string(filepath.Separator), rootWithSep) {
		writeError(c, http.StatusBadRequest, "INVALID_PARAM", "invalid file path")
		return
	}

	// Resolve symlinks and re-verify to prevent symlink escapes.
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		if os.IsNotExist(err) {
			writeError(c, http.StatusNotFound, "NOT_FOUND", "file not found")
			return
		}
		writeError(c, http.StatusInternalServerError, "READ_FAILED", err.Error())
		return
	}
	realPath, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			writeError(c, http.StatusNotFound, "NOT_FOUND", "file not found")
			return
		}
		writeError(c, http.StatusInternalServerError, "READ_FAILED", err.Error())
		return
	}
	realRootWithSep := realRoot + string(filepath.Separator)
	if !strings.HasPrefix(realPath+string(filepath.Separator), realRootWithSep) {
		writeError(c, http.StatusBadRequest, "INVALID_PARAM", "invalid file path")
		return
	}

	fi, err := os.Stat(realPath)
	if err != nil {
		if os.IsNotExist(err) {
			writeError(c, http.StatusNotFound, "NOT_FOUND", "file not found")
			return
		}
		writeError(c, http.StatusInternalServerError, "READ_FAILED", err.Error())
		return
	}
	if fi.IsDir() {
		writeError(c, http.StatusBadRequest, "INVALID_PARAM", "path is a directory, not a file")
		return
	}

	content, err := os.ReadFile(realPath)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "READ_FAILED", err.Error())
		return
	}

	c.JSON(http.StatusOK, DocsFileResponse{
		Path:    relPath,
		Content: string(content),
	})
}
