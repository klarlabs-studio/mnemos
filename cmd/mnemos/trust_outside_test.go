package main

import (
	"strings"
	"testing"
)

// The question says that a path outside the project was not looked at, and what
// a yes then covers.
func TestTrust_SaysThatAPathOutsideIsCoveredAsWritten(t *testing.T) {
	for _, file := range []string{"auth:\n  dir: /net/host/auth\n", "db:\n  url: sqlite:////net/host/a.db\n"} {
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
