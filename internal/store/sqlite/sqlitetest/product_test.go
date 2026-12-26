package sqlitetest_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The hook that seeds new brains is for tests. No product file may call it, or
// import this package, which calls it.
func TestProductFilesDoNotSeedBrains(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	allowed := map[string]bool{
		"internal/store/sqlite/db.go":                  true, // declares the hook
		"internal/store/sqlite/sqlitetest/template.go": true, // its one caller
	}
	found := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); path != root && (strings.HasPrefix(name, ".") || name == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		content, err := os.ReadFile(path) //nolint:gosec // a source file of this repository
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !strings.Contains(string(content), "SeedNewBrainsForTest") &&
			!strings.Contains(string(content), `internal/store/sqlite/sqlitetest"`) {
			return nil
		}
		found[rel] = true
		if !allowed[rel] {
			t.Errorf("%s uses the test hook for new brains", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for file := range allowed {
		if !found[file] {
			t.Errorf("%s no longer mentions the hook; is this test still looking in the right place?", file)
		}
	}
}
