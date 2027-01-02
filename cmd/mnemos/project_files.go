package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.klarlabs.de/mnemos/internal/auth"
	"go.klarlabs.de/mnemos/internal/config"
	"go.klarlabs.de/mnemos/internal/store/sqlite"
)

func init() {
	sqlite.OnNewFile = noteNewDatabase
}

// noteNewDatabase remembers a database mnemos is about to make in a project.
func noteNewDatabase(path string) {
	for _, root := range []string{config.Loaded().Folder, first(projectHere())} {
		if name, ok := nameIn(root, path); ok {
			config.Tell(config.NoteMadeHere(root, name, nil))
		}
	}
}

func first(root string, _ bool) string { return root }

// nameIn is path as a file of the project in root, with "/".
func nameIn(root, path string) (string, bool) {
	if root == "" {
		return "", false
	}
	// The file may not be there yet, so its folder is what is followed.
	at := filepath.Join(config.RealPath(filepath.Dir(path)), filepath.Base(path))
	rel, err := filepath.Rel(config.RealPath(root), at)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// projectHere is the folder of the nearest `.mnemos` of the run, whatever its
// files lead to.
func projectHere() (string, bool) {
	dir, err := os.Getwd()
	if err != nil {
		return "", false
	}
	home, _ := os.UserHomeDir()
	for dir != home {
		if _, err := os.Lstat(filepath.Join(dir, ".mnemos")); err == nil {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", false
}

// pending is a file of a project that waits for a yes, or is refused.
type pending struct {
	config.Waiting
	// server marks a file a server takes keys or users from, that stays in the
	// project; content is what the yes then covers.
	server  bool
	refused bool
	content []byte
}

// secretFiles are the signing secrets a project can bring.
var secretFiles = []string{".mnemos/jwt-secret", ".mnemos/jwt-secret.previous"}

// serverDatabases are the files of the project in root a server could take its
// users from: every database in `.mnemos`, and one its mnemos.yaml names inside
// the project.
func serverDatabases(root string) []string {
	var out []string
	for _, name := range config.BrainFiles(root) {
		if strings.HasSuffix(name, ".db") {
			out = append(out, name)
		}
	}
	if config.FromProject("MNEMOS_DB_URL") {
		if file, ok := config.DatabaseFile(os.Getenv("MNEMOS_DB_URL")); ok {
			if name, ok := nameIn(root, file); ok && !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return out
}

// projectPending lists the files of the project in root that wait.
func projectPending(root string) []pending {
	var out []pending
	seen := map[string]bool{}
	ask := func(name string, use config.Use) {
		if seen[name] {
			return
		}
		_, err := config.Gate(root, name, use)
		var refused *config.NeverUsed
		var waiting *config.Waiting
		switch {
		case errors.As(err, &refused):
			out, seen[name] = append(out, pending{Waiting: refused.Waiting, refused: true}), true
		case errors.As(err, &waiting):
			p := pending{Waiting: *waiting}
			// A file that stays in the project waits only for a server.
			if use == config.Serve && config.CheckProjectFile(root, name) == nil {
				p.server = true
				p.content, _ = os.ReadFile(filepath.Join(root, filepath.FromSlash(name))) //nolint:gosec // G304: it stays in the project
				if !strings.HasPrefix(filepath.Base(name), "jwt-secret") {
					p.content = nil
				}
			}
			out, seen[name] = append(out, p), true
		}
	}
	ask(".mnemos", config.Open)
	if len(out) > 0 {
		return out // what is in it is asked about once it is allowed
	}
	names := []string{".mnemos/mnemos.yaml", ".mnemos/" + registryConfigName}
	names = append(names, config.BrainFiles(root)...)
	names = append(names, secretFiles...)
	for _, doc := range []string{"AGENTS.md", "CLAUDE.md"} {
		names = append(names, ".mnemos/."+doc+".sha", ".mnemos/."+doc+".block")
	}
	for _, name := range names {
		ask(name, config.Open)
	}
	for _, name := range append(serverDatabases(root), secretFiles...) {
		ask(name, config.Serve)
	}
	return out
}

// serverFilesWaiting says why no server starts in this project.
func serverFilesWaiting() error {
	root, ok := projectHere()
	if !ok {
		return nil
	}
	set := func(env string) bool { return os.Getenv(env) != "" }
	databases := serverDatabases(root)
	var names []string
	for _, p := range projectPending(root) {
		var counts bool
		switch {
		// A variable gives the one secret it names and says nothing of the
		// other.
		case p.Name == ".mnemos/jwt-secret":
			counts = !set("MNEMOS_JWT_SECRET") && !set("MNEMOS_AUTH_DIR")
		case p.Name == ".mnemos/jwt-secret.previous":
			counts = !set("MNEMOS_JWT_PREV_SECRET") && !set("MNEMOS_AUTH_DIR")
		case p.Name == ".mnemos" || slices.Contains(databases, p.Name) || strings.HasPrefix(p.Name, ".mnemos/mnemos"):
			counts = p.Name != ".mnemos/mnemos.yaml" && !personNamedDatabase()
		}
		if counts {
			names = append(names, config.Visible(p.Name))
		}
	}
	if len(names) == 0 {
		return nil
	}
	return NewUserError("the server does not start: %s in this project is not confirmed. Run `mnemos trust` there", strings.Join(names, ", "))
}

// personNamedDatabase reports whether the database in use is one the person
// named, not one found in a project.
func personNamedDatabase() bool {
	return os.Getenv("MNEMOS_DB_URL") != "" && !config.FromProject("MNEMOS_DB_URL")
}

// signingKeys loads the secrets a server or a token command signs with: the
// current one and, during a rotation, the previous one. A project's are each
// used only when mnemos made them here or the person said yes, whatever is said
// about the other by variable.
func signingKeys(projectRoot string) (path string, secret, previous []byte, created bool, err error) {
	path = auth.DefaultSecretPath(projectRoot)
	inProject := projectRoot != "" && os.Getenv("MNEMOS_AUTH_DIR") == ""
	if inProject {
		for _, key := range []struct{ env, name string }{
			{"MNEMOS_JWT_SECRET", secretFiles[0]},
			{"MNEMOS_JWT_PREV_SECRET", secretFiles[1]},
		} {
			if os.Getenv(key.env) != "" {
				continue
			}
			file, gerr := config.Gate(projectRoot, key.name, config.Serve)
			if gerr != nil {
				return path, nil, nil, false, gerr
			}
			if key.name == secretFiles[0] {
				path = file
			}
		}
	}
	secret, created, err = auth.LoadOrCreateSecret(path)
	if err != nil {
		return path, nil, nil, false, err
	}
	if created && inProject {
		if err := config.NoteConfirmedServerFile(projectRoot, secretFiles[0]); err != nil {
			return path, nil, nil, false, fmt.Errorf("note the new signing secret: %w", err)
		}
	}
	previous, err = auth.LoadPreviousSecret(path)
	return path, secret, previous, created, err
}

// projectWritable refuses `init --project` where something it writes in the
// project leads out of it, before anything is written.
func projectWritable(p initPlan) error {
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	root = config.RealPath(root)
	paths := []string{p.configPath, p.settingsPath, p.brainDir}
	if p.settingsPath != "" {
		paths = append(paths, p.settingsPath+".bak-mnemos")
	}
	for _, name := range skillNames {
		if p.skillsPath != "" {
			skill := filepath.Join(p.skillsPath, name, "SKILL.md")
			paths = append(paths, skill, skill+".bak-mnemos")
		}
	}
	for _, path := range paths {
		if path == "" {
			continue
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue // not a file of the project
		}
		if err := config.CheckProjectFile(root, filepath.ToSlash(rel)); err != nil {
			return err
		}
	}
	return config.CheckProjectBrain(root)
}
