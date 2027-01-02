package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// A project folder brings files that mnemos opens by itself. Such a file is used
// only as an ordinary file or folder that stays in the project after its links.
// Anything else waits for the person (`mnemos trust`), and nothing is created or
// written at its far end.

// Waiting says that a file of a project is not used until the person says yes.
type Waiting struct {
	// Name is the file, from the project's folder.
	Name string
	// Leads is where it leads, empty where its links go in a circle.
	Leads string
	// Why it waits.
	Why string
	// server marks a file that waits because a server would use it.
	server bool
}

func (w *Waiting) Error() string {
	// `trust` is named only where it offers the file: what is in `.mnemos`, and
	// what a server would use.
	if w.server || w.Name == ".mnemos" || strings.HasPrefix(w.Name, ".mnemos/") {
		return fmt.Sprintf("%s in this project %s; not used until you confirm it with `mnemos trust`", Visible(w.Name), w.Why)
	}
	return fmt.Sprintf("%s in this project %s; not used: put an ordinary file there that stays in the project", Visible(w.Name), w.Why)
}

// place is where name, a file of the project in folder root, leads.
func place(root, name string) (folder, leads string, within bool) {
	folder = RealPath(root)
	// A `.mnemos` the person allowed to lead elsewhere holds its files there.
	if rest, ok := strings.CutPrefix(name, ".mnemos/"); ok {
		_, dot, inside := place(folder, ".mnemos")
		if list, err := ReadTrust(); err == nil && !inside && dot != "" && list.Files[folder][".mnemos"] == dot {
			leads, within = follow(dot+string(filepath.Separator)+filepath.FromSlash(rest), dot)
			return folder, leads, within
		}
	}
	leads, within = follow(folder+string(filepath.Separator)+filepath.FromSlash(name), folder)
	return folder, leads, within
}

// Use says what a file of a project is opened for.
type Use int

const (
	// Open is reading or writing it.
	Open Use = iota
	// Serve is a server taking its keys or its users from it: that wants a file
	// mnemos made on this machine, or a yes.
	Serve
)

// NeverUsed says that a file of a project is refused as it is.
type NeverUsed struct{ Waiting }

func (r *NeverUsed) Error() string {
	return fmt.Sprintf("%s in this project %s; not used: put an ordinary file there that stays in the project", Visible(r.Name), r.Why)
}

// Gate is the one place that answers whether a file of the project in folder
// root may be opened, and the only way to its path. name is given from the
// project's folder with "/". The answer is the path to open, a [*Waiting] for a
// file that waits for `mnemos trust`, or a [*NeverUsed]. A file that is not there
// may be opened. Nothing that is not usable comes with a path.
func Gate(root, name string, use Use) (string, error) {
	folder, leads, within := place(root, name)
	path := filepath.Join(root, filepath.FromSlash(name))
	if leads == "" {
		return "", &NeverUsed{Waiting{Name: name, Why: "is a link that goes in a circle"}}
	}
	// What lies outside is not looked at before the yes, and a yes for it is
	// enough for a server too.
	if !within {
		list, err := ReadTrust()
		if err == nil && list.Files[folder][name] == leads {
			return path, nil
		}
		return "", &Waiting{Name: name, Leads: leads, Why: "leads out of the project"}
	}
	info, err := os.Lstat(leads)
	if err != nil {
		return path, nil //nolint:nilerr // what is not there may be made
	}
	if !info.Mode().IsRegular() && !info.IsDir() {
		return "", &NeverUsed{Waiting{Name: name, Leads: leads, Why: "is not an ordinary file"}}
	}
	if use == Serve && info.Mode().IsRegular() {
		content, err := madeContent(leads, name)
		if err != nil {
			return "", err
		}
		if !MadeHere(root, name, content) {
			return "", &Waiting{Name: name, Leads: leads, Why: "was not made by mnemos on this machine, and a server takes its keys or users from it", server: true}
		}
	}
	return path, nil
}

// madeContent is what of the file at path the record of what was made here goes
// by: a secret by its content, a database, which changes, by its name alone.
func madeContent(path, name string) ([]byte, error) {
	if !strings.HasPrefix(filepath.Base(name), "jwt-secret") {
		return nil, nil
	}
	return os.ReadFile(path) //nolint:gosec // G304: a file of the project that stays in it
}

// NoteConfirmedServerFile records the yes for a file a server takes keys or
// users from, as it is now.
func NoteConfirmedServerFile(root, name string) error {
	_, leads, _ := place(root, name)
	content, err := madeContent(leads, name)
	if err != nil {
		return err
	}
	return NoteMadeHere(root, name, content)
}

// CheckProjectFile is [Gate] for opening, without the path.
func CheckProjectFile(root, name string) error {
	_, err := Gate(root, name, Open)
	return err
}

// HasProject reports whether dir holds a project: a `.mnemos` that is a folder,
// or a link to one. A link that leads out of dir counts without being looked
// into: it waits for the person.
func HasProject(dir string) bool {
	path := filepath.Join(dir, ".mnemos")
	info, err := os.Lstat(path)
	switch {
	case err != nil:
		return false
	case info.Mode()&os.ModeType == os.ModeDir:
		return true
	case info.Mode().IsRegular():
		return false
	}
	var waiting *Waiting
	var never *NeverUsed
	if err := CheckProjectFile(dir, ".mnemos"); errors.As(err, &waiting) {
		return true
	} else if errors.As(err, &never) {
		return false
	}
	target, err := os.Stat(path)
	return err == nil && target.IsDir()
}

// DataHome is the folder mnemos keeps the person's data in, empty where there is
// neither a home folder nor a data folder. Nothing is then taken from the folder
// a run is in.
func DataHome() string {
	if dir := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(dir) {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return ""
	}
	return filepath.Join(home, ".local", "share")
}

// BrainFiles are the names, from the project's folder, of the databases in
// `.mnemos` and the files SQLite opens and creates beside them by itself. The
// folder is read only where it may be.
func BrainFiles(root string) []string {
	names := []string{".mnemos/mnemos.db", ".mnemos/mnemos.db-wal", ".mnemos/mnemos.db-shm", ".mnemos/mnemos.db-journal"}
	if CheckProjectFile(root, ".mnemos") != nil {
		return names
	}
	_, dot, _ := place(root, ".mnemos")
	entries, _ := os.ReadDir(dot) // unreadable: opening the database says so
	for _, e := range entries {
		// A namespace has a database of its own beside the first.
		if strings.HasPrefix(e.Name(), "mnemos_") && strings.Contains(e.Name(), ".db") {
			names = append(names, ".mnemos/"+e.Name())
		}
	}
	return names
}

// CheckProjectBrain is [CheckProjectFile] for `.mnemos` and its [BrainFiles].
func CheckProjectBrain(root string) error {
	for _, name := range append([]string{".mnemos"}, BrainFiles(root)...) {
		if err := CheckProjectFile(root, name); err != nil {
			return err
		}
	}
	return nil
}

var (
	toldMu sync.Mutex
	told   = map[string]bool{}
)

// Tell says on stderr, once in a run, that a project's file is not used.
func Tell(err error) {
	if err == nil {
		return
	}
	toldMu.Lock()
	defer toldMu.Unlock()
	if told[err.Error()] {
		return
	}
	told[err.Error()] = true
	_, _ = fmt.Fprintf(os.Stderr, "mnemos: %v\n", err)
}

// WriteProjectFile writes a file of a project: never through a link that leaves
// the project, and as a new file beside the old one, put in its place.
func WriteProjectFile(root, name string, data []byte, perm fs.FileMode) error {
	if err := CheckProjectFile(root, name); err != nil {
		return err
	}
	_, leads, _ := place(root, name)
	// A replaced file keeps its mode; a new one gets what the umask allows.
	kept := false
	if info, err := os.Lstat(leads); err == nil {
		if !info.Mode().IsRegular() {
			return &NeverUsed{Waiting{Name: name, Leads: leads, Why: "is not an ordinary file"}}
		}
		perm, kept = info.Mode().Perm(), true
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	next, err := createBeside(leads, perm)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(next.Name()) }() // gone once renamed
	_, err = next.Write(data)
	if err == nil && kept {
		err = next.Chmod(perm)
	}
	if closeErr := next.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(next.Name(), leads)
}

// createBeside makes a new file in the folder of path.
func createBeside(path string, perm fs.FileMode) (*os.File, error) {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return nil, err
	}
	name := filepath.Join(filepath.Dir(path), ".mnemos-new-"+hex.EncodeToString(suffix[:]))
	return os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm) //nolint:gosec // G304: a new name beside a file that passed the gate
}

// ConfirmFiles notes where the person allowed a project's files to lead.
func ConfirmFiles(root string, files []Waiting) error {
	folder := RealPath(root)
	return changeTrust(func(l *TrustList) {
		if l.Files == nil {
			l.Files = map[string]map[string]string{}
		}
		if l.Files[folder] == nil {
			l.Files[folder] = map[string]string{}
		}
		for _, f := range files {
			if f.Leads != "" {
				l.Files[folder][f.Name] = f.Leads
			}
		}
	})
}

// madeKey names a file of a project for the record of what was made here: by
// the project's folder, whatever `.mnemos` leads to.
func madeKey(root, name string) string {
	return filepath.Join(RealPath(root), filepath.FromSlash(name))
}

// madeRecord is what is remembered of the file: which file it is, not only what
// it is called, so that a checkout that puts another there has another record.
func madeRecord(root, name string, content []byte) (string, error) {
	_, leads, _ := place(root, name)
	identity, err := fileIdentity(leads)
	if err != nil {
		return "", err
	}
	return identity + " " + hashed(strings.TrimSpace(string(content))), nil
}

// NoteMadeHere records, in the person's folder, that mnemos made the file name
// of the project in root on this machine, or that the person confirmed it. That
// holds for this file, and with content for this content only.
func NoteMadeHere(root, name string, content []byte) error {
	record, err := madeRecord(root, name, content)
	if err != nil {
		return err
	}
	return changeTrust(func(l *TrustList) {
		if l.Made == nil {
			l.Made = map[string]string{}
		}
		l.Made[madeKey(root, name)] = record
	})
}

// MadeHere reports whether [NoteMadeHere] was called for this file with this
// content.
func MadeHere(root, name string, content []byte) bool {
	list, err := ReadTrust()
	if err != nil {
		return false
	}
	record, err := madeRecord(root, name, content)
	return err == nil && list.Made[madeKey(root, name)] == record
}
