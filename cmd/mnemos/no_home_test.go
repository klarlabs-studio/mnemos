package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// nowhere is an environment with no home folder, no data folder and no database
// named.
var nowhere = []string{"HOME=", "USERPROFILE=", "XDG_DATA_HOME=", "XDG_CONFIG_HOME=", "MNEMOS_DB_URL="}

// brainsOfTheFolder puts databases where a run would find them in its working
// folder, and says what lies there.
func brainsOfTheFolder(t *testing.T) (workstation, func() string) {
	t.Helper()
	w := newWorkstation(t)
	w.write(filepath.Join(w.project, "data", "mnemos.db"), "")
	w.projectFile("mnemos.db", "")
	return w, func() string {
		var out []string
		_ = filepath.WalkDir(w.project, func(path string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				info, _ := d.Info()
				rel, _ := filepath.Rel(w.project, path)
				out = append(out, rel+":"+strings.Repeat("+", min(1, int(info.Size()))))
			}
			return nil
		})
		return strings.Join(out, " ")
	}
}

// Without a home or data folder nothing is taken from the working folder.
func TestNoHome_NoDatabaseOfTheWorkingFolder(t *testing.T) {
	secret := "MNEMOS_JWT_SECRET=" + strings.Repeat("ab", 32)
	for _, args := range [][]string{
		{"mcp", "--http", "127.0.0.1:0"},
		{"serve", "--port", "0"},
		{"metrics"},
		{"hook", "brief"},
		{"hook", "capture"},
		{"hook", "recall"},
	} {
		w, files := brainsOfTheFolder(t)
		before := files()
		out, status := w.run(append([]string{secret}, nowhere...), args...)
		if !strings.Contains(out, "no home folder") {
			t.Errorf("%v: says nothing (exit %d):\n%s", args, status, out)
		}
		if args[0] != "hook" && status == 0 {
			t.Errorf("%v: exit 0:\n%s", args, out)
		}
		if after := files(); after != before {
			t.Errorf("%v: the folder held %q and holds %q", args, before, after)
		}
	}
}

// A named database is used as ever.
func TestNoHome_ANamedDatabaseWorks(t *testing.T) {
	w, _ := brainsOfTheFolder(t)
	named := "MNEMOS_DB_URL=sqlite://" + filepath.Join(w.home, "named.db")
	env := append(append([]string{}, nowhere[:len(nowhere)-1]...), named)
	if out, status := w.run(env, "metrics"); status != 0 {
		t.Errorf("exit %d:\n%s", status, out)
	}
}
