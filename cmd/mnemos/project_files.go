package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.klarlabs.de/mnemos/internal/auth"
	"go.klarlabs.de/mnemos/internal/config"
	"go.klarlabs.de/mnemos/internal/store/sqlite"
)

func init() {
	sqlite.OnNewFile = func(path string) {
		if filepath.Base(filepath.Dir(path)) == ".mnemos" {
			config.Tell(config.NoteMadeHere(path, nil))
		}
	}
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

// pending is a file of a project that waits for a yes: one that leads out of
// the project, or one a server takes its keys or users from and mnemos did not
// make here.
type pending struct {
	config.Waiting
	server  bool
	path    string
	content []byte
}

// secretFiles are the signing secrets a project can bring.
var secretFiles = []string{".mnemos/jwt-secret", ".mnemos/jwt-secret.previous"}

// foreign is the file at path as a server's source of keys or users: pending
// when it is there and was not made here.
func foreign(root, name string, byContent bool, why string) (pending, bool) {
	path := filepath.Join(root, filepath.FromSlash(name))
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return pending{}, false
	}
	var content []byte
	if byContent {
		if content, err = os.ReadFile(path); err != nil { //nolint:gosec // G304: checked to stay in the project
			return pending{}, false
		}
	}
	if config.MadeHere(path, content) {
		return pending{}, false
	}
	return pending{Waiting: config.Waiting{Name: name, Leads: path, Why: why}, server: true, path: path, content: content}, true
}

// projectPending lists the files of the project in root that wait.
func projectPending(root string) []pending {
	var out []pending
	names := []string{".mnemos", ".mnemos/mnemos.yaml", ".mnemos/" + registryConfigName}
	names = append(names, config.BrainFiles(root)...)
	names = append(names, secretFiles...)
	for _, doc := range []string{"AGENTS.md", "CLAUDE.md"} {
		names = append(names, ".mnemos/."+doc+".sha", ".mnemos/."+doc+".block")
	}
	held := map[string]bool{}
	for _, name := range names {
		err := config.CheckProjectFile(root, name)
		var w *config.Waiting
		if err == nil || !asWaiting(err, &w) {
			continue
		}
		held[name] = true
		out = append(out, pending{Waiting: *w})
		if name == ".mnemos" {
			return out // what is in it is asked about once it is allowed
		}
	}
	if !held[".mnemos/mnemos.db"] {
		if p, ok := foreign(root, ".mnemos/mnemos.db", false, "was not made by mnemos on this machine; a server takes its users from it"); ok {
			out = append(out, p)
		}
	}
	for _, name := range secretFiles {
		if held[name] {
			continue
		}
		if p, ok := foreign(root, name, true, "was not made by mnemos on this machine; a server accepts tokens signed with it"); ok {
			out = append(out, p)
		}
	}
	return out
}

// serverFilesWaiting says why no server starts in this project.
func serverFilesWaiting() error {
	root, ok := projectHere()
	if !ok {
		return nil
	}
	var names []string
	for _, p := range projectPending(root) {
		// The secret counts where none is given; the database where the
		// person names none.
		isSecret := strings.HasPrefix(p.Name, ".mnemos/jwt-secret")
		isData := strings.HasPrefix(p.Name, ".mnemos/mnemos.db") || p.Name == ".mnemos"
		switch {
		case isSecret && (os.Getenv("MNEMOS_JWT_SECRET") != "" || os.Getenv("MNEMOS_AUTH_DIR") != ""):
		case isData && personNamedDatabase():
		case isSecret || isData:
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

// signingSecrets loads the secrets a server or a token command signs with. A
// project's are used only when mnemos made them here or the person said yes.
func signingSecrets(projectRoot string) (path string, secret []byte, created bool, err error) {
	path = auth.DefaultSecretPath(projectRoot)
	inProject := projectRoot != "" && os.Getenv("MNEMOS_AUTH_DIR") == "" && os.Getenv("MNEMOS_JWT_SECRET") == ""
	if inProject {
		for _, name := range secretFiles {
			if err := config.CheckProjectFile(projectRoot, name); err != nil {
				return path, nil, false, err
			}
			if p, ok := foreign(projectRoot, name, true, "was not made by mnemos on this machine"); ok {
				return path, nil, false, &p.Waiting
			}
		}
	}
	secret, created, err = auth.LoadOrCreateSecret(path)
	if err == nil && created && inProject {
		content, rerr := os.ReadFile(path) //nolint:gosec // G304: just written
		if rerr != nil {
			return path, nil, false, rerr
		}
		if nerr := config.NoteMadeHere(path, content); nerr != nil {
			return path, nil, false, fmt.Errorf("note the new signing secret: %w", nerr)
		}
	}
	return path, secret, created, err
}

func asWaiting(err error, w **config.Waiting) bool { return errors.As(err, w) }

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
