package config

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// A file a project supplies is opened through [Gate] and in no other way. This
// fails on every other place that puts a path to such a file together, or loads
// a signing secret, unless it is listed here with the reason it is no such way.
func TestNoBypassOfTheProjectFileGate(t *testing.T) {
	names := []string{".mnemos", ".claude", "jwt-secret", "mnemos.db", "mnemos.yaml", "AGENTS.md", "CLAUDE.md", ".gitignore", "registryConfigName"}
	loaders := []string{"LoadOrCreateSecret", "LoadPreviousSecret", "DefaultSecretPath"}
	allowed := map[string]string{
		// The gate, and names handed to it or to its writer.
		"internal/config/project_files.go:BrainFiles": "names handed to the gate",
		"internal/config/merge.go:SetValues":          "writes a project's file through the gate",
		"cmd/mnemos/docsync.go:docHashPath":           "names handed to the gate",
		"cmd/mnemos/docsync.go:docBaselinePath":       "names handed to the gate",
		"cmd/mnemos/docsync.go:writeStoredDocHash":    "names handed to the gate's writer",
		"cmd/mnemos/docsync.go:writeDocBaseline":      "names handed to the gate's writer",
		"cmd/mnemos/registry.go:projectConfigPath":    "names handed to the gate",
		"cmd/mnemos/registry.go:saveProjectConfig":    "names handed to the gate's writer",
		"cmd/mnemos/project_files.go:projectPending":  "asks the gate",
		// Found without following a link, then handed to the gate.
		"internal/config/config.go:walkUpForConfig": "Lstat only; the person's own file in their home",
		"cmd/mnemos/main.go:findProjectDBFrom":      "Lstat only",
		"new.go:findProjectDB":                      "Lstat only, and names handed to the gate",
		"cmd/mnemos/project_files.go:projectHere":   "Lstat only",
		// The person's own files.
		"internal/config/config.go:UserFiles":       "the person's home",
		"internal/config/config.go:IsProjectFile":   "compared, not opened",
		"cmd/mnemos/doctor.go:probeHomeBrainShadow": "the person's home",
		"cmd/mnemos/main.go:globalDBPath":           "the person's data folder; without a home folder, see the notes",
		"new.go:resolveDBPath":                      "the person's data folder; without a home folder, see the notes",
		"cmd/mnemos/init.go:claudeSettingsPath":     "projectWritable asks the gate before anything is read or written",
		"cmd/mnemos/init.go:initConfigPath":         "projectWritable asks the gate before anything is read or written",
		"cmd/mnemos/setup.go:projectDBPath":         "a name for an address; opening asks the gate",
		// Signing secrets.
		"internal/auth/secret.go:DefaultSecretPath": "names a path; each caller asks the gate before it loads",
		"cmd/mnemos/project_files.go:signingKeys":   "asks the gate for each key, then loads",
		"cmd/mnemos/doctor.go:probeJWTSecret":       "asks the gate, then loads",
	}
	used := map[string]bool{}
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			// Tools of the repository, and the vault, which opens the folder
			// the person registers.
			if rel != "." && (strings.HasPrefix(d.Name(), ".") || slices.Contains([]string{"tools", "proto", "benchmarks", "internal/zzred", "internal/vault", "test"}, rel)) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			where := rel + ":" + fn.Name.Name
			ast.Inspect(fn, func(n ast.Node) bool {
				var parts []ast.Expr
				switch x := n.(type) {
				case *ast.CallExpr:
					sel, ok := x.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					pkg, _ := sel.X.(*ast.Ident)
					if pkg != nil && pkg.Name == "auth" && slices.Contains(loaders, sel.Sel.Name) {
						report(t, allowed, used, where, sel.Sel.Name)
					}
					if pkg == nil || pkg.Name != "filepath" || sel.Sel.Name != "Join" {
						return true
					}
					parts = x.Args
				case *ast.BinaryExpr:
					if x.Op != token.ADD {
						return true
					}
					parts = []ast.Expr{x.X, x.Y}
				default:
					return true
				}
				for _, part := range parts {
					if name := projectName(part, names); name != "" {
						report(t, allowed, used, where, name)
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for where := range allowed {
		if !used[where] {
			t.Errorf("%s no longer needs its place in the list", where)
		}
	}
}

// projectName is the project file a part of a path names.
func projectName(part ast.Expr, names []string) string {
	text := ""
	switch x := part.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			text, _ = strconv.Unquote(x.Value)
		}
	case *ast.Ident:
		text = x.Name
	}
	// A path, not a sentence that mentions one.
	if strings.ContainsAny(text, " \n") {
		return ""
	}
	for _, piece := range strings.Split(text, "/") {
		if slices.Contains(names, piece) {
			return piece
		}
	}
	return ""
}

func report(t *testing.T, allowed map[string]string, used map[string]bool, where, name string) {
	t.Helper()
	if allowed[where] != "" {
		used[where] = true
		return
	}
	t.Errorf("%s puts a path to %s together beside the gate", where, name)
}
