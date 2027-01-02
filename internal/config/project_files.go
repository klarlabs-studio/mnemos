package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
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
}

func (w *Waiting) Error() string {
	return fmt.Sprintf("%s in this project %s; not used until you confirm it with `mnemos trust`", Visible(w.Name), w.Why)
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

// CheckProjectFile reports whether the file name, given from the project's folder
// with "/", may be used: nil, or a [*Waiting]. A file that is not there may.
func CheckProjectFile(root, name string) error {
	folder, leads, within := place(root, name)
	why := "leads out of the project"
	if leads == "" {
		why = "is a link that goes in a circle"
	} else {
		// What lies outside is not looked at before the yes.
		if !within {
			list, err := ReadTrust()
			if err == nil && list.Files[folder][name] == leads {
				return nil
			}
		} else {
			info, err := os.Lstat(leads)
			if err != nil || info.IsDir() || info.Mode().IsRegular() {
				return nil
			}
			why = "is not an ordinary file"
		}
	}
	return &Waiting{Name: name, Leads: leads, Why: why}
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

var told = map[string]bool{}

// Tell says on stderr, once in a run, that a project's file is not used.
func Tell(err error) {
	if err == nil || told[err.Error()] {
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
	if info, err := os.Lstat(leads); err == nil {
		if !info.Mode().IsRegular() {
			return &Waiting{Name: name, Leads: leads, Why: "is not an ordinary file"}
		}
		perm = info.Mode().Perm()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	next, err := os.CreateTemp(filepath.Dir(leads), ".mnemos-new-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(next.Name()) }() // gone once renamed
	_, err = next.Write(data)
	if err == nil {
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

// madeKey names a file for the record of what was made here.
func madeKey(path string) string {
	return filepath.Join(RealPath(filepath.Dir(path)), filepath.Base(path))
}

// NoteMadeHere records, in the person's folder, that mnemos made the file at
// path on this machine, or that the person confirmed it. With content, that
// holds for this content only; a database changes and goes by its path.
func NoteMadeHere(path string, content []byte) error {
	key, sum := madeKey(path), hashed(strings.TrimSpace(string(content)))
	return changeTrust(func(l *TrustList) {
		if l.Made == nil {
			l.Made = map[string]string{}
		}
		l.Made[key] = sum
	})
}

// MadeHere reports whether [NoteMadeHere] was called for path with this content.
func MadeHere(path string, content []byte) bool {
	list, err := ReadTrust()
	if err != nil {
		return false
	}
	sum, ok := list.Made[madeKey(path)]
	return ok && sum == hashed(strings.TrimSpace(string(content)))
}
