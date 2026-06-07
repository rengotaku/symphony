package web

import (
	"net/http"
	"runtime/debug"

	"github.com/gin-gonic/gin"
)

// BuildInfoAPI exposes GET /api/buildinfo — the build-time VCS revision,
// build timestamp, and module version. Always registered; no external deps.
//
// VCS fields are populated by `go build` from embedded VCS metadata
// (go 1.18+). When building outside a git working tree (shallow CI clone with
// no .git) the fields are empty and the response falls back to "dev".
type BuildInfoAPI struct{}

// BuildInfoResponse is the JSON shape returned by GET /api/buildinfo.
type BuildInfoResponse struct {
	Commit  string `json:"commit"`
	BuiltAt string `json:"built_at"`
	Version string `json:"version"`
}

func (a *BuildInfoAPI) register(r *gin.Engine) {
	r.GET("/api/buildinfo", a.get)
}

func (a *BuildInfoAPI) get(c *gin.Context) {
	c.JSON(http.StatusOK, readBuildInfo())
}

// readBuildInfo extracts VCS revision and timestamp from the embedded build
// metadata. Falls back to "dev" when the binary was not built from a git tree
// (e.g. `go run .` or a shallow CI clone with -buildvcs=false).
func readBuildInfo() BuildInfoResponse {
	resp := BuildInfoResponse{
		Commit:  "dev",
		BuiltAt: "",
		Version: "dev",
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return resp
	}
	if v := info.Main.Version; v != "" && v != "(devel)" {
		resp.Version = v
	}
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			if s.Value != "" {
				resp.Commit = s.Value
			}
		case "vcs.time":
			resp.BuiltAt = s.Value
		}
	}
	return resp
}
