package main

import (
	"runtime"
	"strings"
	"testing"
)

// The question says that a path outside the project was not looked at, and what
// a yes then covers.
func TestTrust_SaysThatAPathOutsideIsCoveredAsWritten(t *testing.T) {
	dir, url := "/net/host/auth", "sqlite:////net/host/a.db"
	if runtime.GOOS == "windows" { // absolute there only with a drive
		dir, url = "C:/net/host/auth", "sqlite://C:/net/host/a.db"
	}
	for _, file := range []string{"auth:\n  dir: " + dir + "\n", "db:\n  url: " + url + "\n"} {
		w := newWorkstation(t)
		w.projectFile(yamlFile, file)
		shown, _ := w.run(nil, "trust")
		if !strings.Contains(shown, "covers the path as written") {
			t.Errorf("%q:\n%s", file, shown)
		}
	}
	w := newWorkstation(t)
	w.projectFile(yamlFile, "auth:\n  dir: keys\n")
	if shown, _ := w.run(nil, "trust"); strings.Contains(shown, "as written") || !strings.Contains(shown, "leads to:") {
		t.Errorf("a folder of the project:\n%s", shown)
	}
}
