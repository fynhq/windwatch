package architecture

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func repositoryRoot(t *testing.T) string {
	t.Helper()
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve test filename")
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(filename)))
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	return root
}

func productionGoFiles(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			files = append(files, path)
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	return files
}

func parseFile(t *testing.T, path string) *ast.File {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return file
}

func importPath(spec *ast.ImportSpec) string {
	value, err := strconv.Unquote(spec.Path.Value)
	if err != nil {
		return ""
	}
	return value
}

func TestInternalDependencyBoundaries(t *testing.T) {
	root := repositoryRoot(t)
	for _, path := range productionGoFiles(t, root) {
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		file := parseFile(t, path)
		for _, spec := range file.Imports {
			imported := importPath(spec)
			switch {
			case strings.HasPrefix(rel, "cmd/"):
				if strings.HasPrefix(imported, "github.com/fynhq/windwatch/internal/") {
					switch strings.TrimPrefix(imported, "github.com/fynhq/windwatch/internal/") {
					case "app", "config", "logfile", "recovery", "version":
					default:
						t.Errorf("%s imports forbidden internal package %s", rel, imported)
					}
				}
			case strings.HasPrefix(rel, "internal/model/"):
				if strings.Contains(strings.Split(imported, "/")[0], ".") {
					t.Errorf("%s imports non-standard package %s", rel, imported)
				}
			case strings.HasPrefix(rel, "internal/checker/"):
				if strings.HasPrefix(imported, "github.com/fynhq/windwatch/internal/") &&
					imported != "github.com/fynhq/windwatch/internal/model" &&
					imported != "github.com/fynhq/windwatch/internal/proxy" {
					t.Errorf("%s imports forbidden internal package %s", rel, imported)
				}
			case strings.HasPrefix(rel, "internal/store/"):
				if strings.HasPrefix(imported, "github.com/fynhq/windwatch/internal/") &&
					imported != "github.com/fynhq/windwatch/internal/model" &&
					imported != "github.com/fynhq/windwatch/internal/secret" {
					t.Errorf("%s imports forbidden internal package %s", rel, imported)
				}
			}
		}
	}
}

func TestLegacyCipherUseIsConfinedToMigration(t *testing.T) {
	root := repositoryRoot(t)
	for _, path := range productionGoFiles(t, root) {
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if rel == "internal/store/secrets.go" {
			continue
		}
		file := parseFile(t, path)
		ast.Inspect(file, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch selector.Sel.Name {
			case "EncryptLegacyV1", "DecryptLegacyV1":
				t.Errorf("%s uses legacy storage cipher outside migration: %s", rel, selector.Sel.Name)
			}
			return true
		})
	}
}

func TestSQLIsConfinedToStore(t *testing.T) {
	root := repositoryRoot(t)
	sqlPattern := regexp.MustCompile(`(?i)^(select\b[\s\S]*\bfrom\b|with\b[\s\S]*\bas\b\s*\(|insert\s+(or\s+\w+\s+)?into\b|replace\s+into\b|update\s+\S+\s+set\b|delete\s+from\b|create\s+(table|(unique\s+)?index|view|trigger)\b|alter\s+table\b|drop\s+(table|index)\b|pragma\s+\w+)`)
	for _, path := range productionGoFiles(t, root) {
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, "internal/store/") {
			continue
		}
		file := parseFile(t, path)
		for _, spec := range file.Imports {
			if importPath(spec) == "database/sql" {
				t.Errorf("%s imports database/sql outside internal/store", rel)
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			value, err := strconv.Unquote(literal.Value)
			if err != nil {
				return true
			}
			trimmed := strings.TrimSpace(value)
			if sqlPattern.MatchString(trimmed) {
				t.Errorf("%s contains SQL literal outside internal/store: %q", rel, value)
			}
			return true
		})
	}
}
