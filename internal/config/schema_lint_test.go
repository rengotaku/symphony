package config

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// accessorMethods is the set of typed accessor method names defined on *Config.
var accessorMethods = map[string]bool{
	"GetString":      true,
	"GetBool":        true,
	"GetInt":         true,
	"GetInt64":       true,
	"GetDuration":    true,
	"GetStringSlice": true,
	"GetIntSlice":    true,
	"GetStringMap":   true,
}

// TestSchemaLintCallSites walks cmd/ and internal/ (non-test .go files) via
// go/ast, extracts every typed accessor call whose first argument is a string
// literal, and verifies that the key is registered in Schema.
//
// Variable-argument calls (cfg.GetString(key)) are logged as warnings only.
// The test fails with file:line detail for any unregistered literal key.
func TestSchemaLintCallSites(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	moduleRoot := findModuleRoot(t, filepath.Dir(thisFile))

	fset := token.NewFileSet()

	for _, dir := range []string{"cmd", "internal"} {
		root := filepath.Join(moduleRoot, dir)
		if _, err := os.Stat(root); os.IsNotExist(err) {
			t.Logf("directory not found, skipping: %s", root)
			continue
		}
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}

			f, parseErr := parser.ParseFile(fset, path, nil, 0)
			if parseErr != nil {
				t.Logf("parse error %s: %v", path, parseErr)
				return nil
			}

			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || !accessorMethods[sel.Sel.Name] {
					return true
				}
				if len(call.Args) == 0 {
					return true
				}

				pos := fset.Position(call.Pos())

				lit, ok := call.Args[0].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					t.Logf("skipped (variable): %s %s", pos, sel.Sel.Name)
					return true
				}

				key, unquoteErr := strconv.Unquote(lit.Value)
				if unquoteErr != nil {
					t.Logf("unquote error at %s: %v", pos, unquoteErr)
					return true
				}

				if _, registered := Schema[key]; !registered {
					t.Errorf("unregistered config key at %s: %s(%q)", pos, sel.Sel.Name, key)
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
}

// TestPerModeKeysHaveDescription asserts that every per-mode config key has a
// non-empty Description, so GET /api/config/schema communicates their purpose
// and the zero-means-defer-to-mode-agnostic convention explicitly.
func TestPerModeKeysHaveDescription(t *testing.T) {
	perModeKeys := []string{
		"bot.qa_max_turns_per_window",
		"bot.qa_token_cap_input",
		"bot.qa_token_cap_output",
		"bot.issue_ops_max_turns_per_window",
		"bot.issue_ops_token_cap_input",
		"bot.issue_ops_token_cap_output",
		"bot.pr_ops_max_turns_per_window",
		"bot.pr_ops_token_cap_input",
		"bot.pr_ops_token_cap_output",
	}
	for _, key := range perModeKeys {
		meta, ok := Schema[key]
		if !ok {
			t.Errorf("per-mode key %q not found in Schema", key)
			continue
		}
		if meta.Description == "" {
			t.Errorf("per-mode key %q has empty Description; add a description explaining the zero-means-defer behavior", key)
		}
	}
}

// findModuleRoot walks up from start until it finds a directory containing go.mod.
func findModuleRoot(t *testing.T, start string) string {
	t.Helper()
	dir := start
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not find go.mod")
		}
		dir = parent
	}
}
