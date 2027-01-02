package main

import (
	"errors"
	"fmt"
	"io/fs"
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
			// Made here, so that there is a file to remember; SQLite takes an
			// empty one as new.
			file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644) //nolint:gosec // G304: the database being made
			if err == nil {
				err = file.Close()
			}
			if err != nil && !errors.Is(err, fs.ErrExist) {
				config.Tell(err)
				return
			}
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

// projectsOnTheWay are the folders with a project from where the run is up to
// the home folder, the nearest first, and the folder of the mnemos.yaml in use.
func projectsOnTheWay() []string {
	var out []string
	if dir, err := os.Getwd(); err == nil {
		home, _ := os.UserHomeDir()
		for dir != home {
			if config.HasProject(dir) {
				out = append(out, dir)
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	if folder := config.Loaded().Folder; folder != "" && !slices.ContainsFunc(out, func(p string) bool { return config.RealPath(p) == folder }) {
		out = append(out, folder)
	}
	return out
}

// projectHere is the nearest folder with a project.
func projectHere() (string, bool) {
	if all := projectsOnTheWay(); len(all) > 0 {
		return all[0], true
	}
	return "", false
}

// pending is a file of a project that waits for a yes, or is refused.
type pending struct {
	config.Waiting
	// root is the project folder it belongs to.
	root string
	// server marks a file a server takes keys or users from, that stays in the
	// project; content is what the yes then covers.
	server  bool
	refused bool
	content []byte
}

// secretFiles are the signing secrets a project can bring.
var secretFiles = []string{".mnemos/jwt-secret", ".mnemos/jwt-secret.previous"}

// waitingList collects what the gate does not let through.
type waitingList struct {
	files []pending
	seen  map[string]bool
}

func fileKey(root, name string) string {
	return filepath.Join(config.RealPath(root), filepath.FromSlash(name))
}

func (l *waitingList) ask(root, name string, use config.Use) {
	key := fileKey(root, name)
	if l.seen[key] {
		return
	}
	_, err := config.Gate(root, name, use)
	var never *config.NeverUsed
	var waiting *config.Waiting
	p := pending{root: root}
	switch {
	case errors.As(err, &never):
		p.Waiting, p.refused = never.Waiting, true
	case errors.As(err, &waiting):
		p.Waiting = *waiting
		// A file that stays in the project waits only for a server.
		if use == config.Serve && config.CheckProjectFile(root, name) == nil {
			p.server = true
			if strings.HasPrefix(filepath.Base(name), "jwt-secret") {
				p.content, _ = os.ReadFile(filepath.Join(root, filepath.FromSlash(name))) //nolint:gosec // G304: it stays in the project
			}
		}
	default:
		return
	}
	if l.seen == nil {
		l.seen = map[string]bool{}
	}
	l.seen[key], l.files = true, append(l.files, p)
}

// databases are the database file and those a server would open beside it, one
// for each namespace.
func databases(file string) []string {
	out := []string{file}
	ext := filepath.Ext(file)
	stem := strings.TrimSuffix(filepath.Base(file), ext) + "_"
	entries, _ := os.ReadDir(filepath.Dir(file)) // unreadable: opening says so
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), stem) && strings.HasSuffix(e.Name(), ext) {
			out = append(out, filepath.Join(filepath.Dir(file), e.Name()))
		}
	}
	return out
}

// serverNeeds is everything a server started here would take from a project and
// may not yet. It is what a server refuses to start over and what `trust` asks
// about.
func serverNeeds() []pending {
	var list waitingList
	projects := projectsOnTheWay()
	// A file that is not read may ask for protection.
	for _, p := range projects {
		list.ask(p, ".mnemos", config.Open)
		list.ask(p, ".mnemos/mnemos.yaml", config.Open)
	}
	if len(projects) == 0 {
		return list.files
	}
	nearest := projects[0]
	if !personNamedDatabase() {
		for _, name := range config.BrainFiles(nearest) {
			list.ask(nearest, name, config.Open)
			if strings.HasSuffix(name, ".db") {
				list.ask(nearest, name, config.Serve)
			}
		}
		// The database in use counts in whatever project on the way it lies,
		// the innermost that holds it.
		if file, ok := config.DatabaseFile(resolveDSN()); ok {
			for _, p := range projects {
				if _, ok := nameIn(p, file); !ok {
					continue
				}
				for _, db := range databases(file) {
					if name, ok := nameIn(p, db); ok {
						list.ask(p, name, config.Serve)
					}
				}
				break
			}
		}
	}
	for _, name := range secretFiles {
		list.ask(nearest, name, config.Open)
		list.ask(nearest, name, config.Serve)
	}
	return list.files
}

// projectPending lists what waits: the files of the project in root, and what a
// server started here would need.
func projectPending(root string) []pending {
	var list waitingList
	list.ask(root, ".mnemos", config.Open)
	if len(list.files) > 0 {
		return list.files // what is in it is asked about once it is allowed
	}
	names := []string{".mnemos/mnemos.yaml", ".mnemos/" + registryConfigName}
	names = append(names, config.BrainFiles(root)...)
	names = append(names, secretFiles...)
	for _, doc := range []string{"AGENTS.md", "CLAUDE.md"} {
		names = append(names, ".mnemos/."+doc+".sha", ".mnemos/."+doc+".block")
	}
	for _, name := range names {
		list.ask(root, name, config.Open)
	}
	for _, p := range serverNeeds() {
		if !list.seen[fileKey(p.root, p.Name)] {
			list.files = append(list.files, p)
		}
	}
	return list.files
}

// serverFilesWaiting says why no server starts here.
func serverFilesWaiting() error {
	set := func(env string) bool { return os.Getenv(env) != "" }
	var names []string
	for _, p := range serverNeeds() {
		// A variable gives the one secret it names and says nothing of the
		// other.
		switch {
		case p.Name == secretFiles[0] && (set("MNEMOS_JWT_SECRET") || set("MNEMOS_AUTH_DIR")):
		case p.Name == secretFiles[1] && (set("MNEMOS_JWT_PREV_SECRET") || set("MNEMOS_AUTH_DIR")):
		default:
			names = append(names, config.Visible(p.Name))
		}
	}
	if len(names) == 0 {
		return nil
	}
	return NewUserError("the server does not start: %s in this project is not confirmed. Run `mnemos trust` there", strings.Join(names, ", "))
}

var errNoDatabase = NewUserError("no database: there is no home folder and no data folder, and none is taken from the folder this runs in. Name one with MNEMOS_DB_URL or --db, or set HOME or XDG_DATA_HOME")

// noDatabase says why this run takes none: without a home or data folder one
// would come from the folder it runs in.
func noDatabase() error {
	if config.DataHome() != "" || personNamedDatabase() {
		return nil
	}
	return errNoDatabase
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
		rel, ok := belowFolder(root, path)
		if !ok {
			continue // not a file of the project
		}
		if err := config.CheckProjectFile(root, filepath.ToSlash(rel)); err != nil {
			return err
		}
	}
	return config.CheckProjectBrain(root)
}

// belowFolder is path from the folder root on, by whatever name path reaches the
// folder; what follows the folder stays as written, links and all.
func belowFolder(root, path string) (string, bool) {
	folder, err := os.Stat(root)
	if err != nil {
		return "", false
	}
	var above []string
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		above = append(above, dir)
		if filepath.Dir(dir) == dir {
			break
		}
	}
	// From the top, so that no link inside the folder is taken for it.
	for i := len(above) - 1; i >= 0; i-- {
		if info, err := os.Stat(above[i]); err == nil && os.SameFile(folder, info) {
			rel, err := filepath.Rel(above[i], path)
			return rel, err == nil
		}
	}
	return "", false
}
