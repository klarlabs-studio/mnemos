package config

import (
	"os"
	"path/filepath"
	"testing"
)

// madeWith notes a file as made here under what the system says first, and
// reports whether it is still that file under what it says next.
func madeWith(t *testing.T, first, next fileFacts) bool {
	t.Helper()
	project, _ := linkFarm(t)
	const db = ".mnemos/mnemos.db"
	if err := os.WriteFile(filepath.Join(project, db), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	was := statFile
	t.Cleanup(func() { statFile = was })
	says := first
	statFile = func(string) (fileFacts, error) { return says, nil }
	if err := NoteMadeHere(project, db, nil); err != nil {
		t.Fatal(err)
	}
	says = next
	return MadeHere(project, db, nil)
}

// A device number is another after a restart on some file systems.
func TestADeviceNumberSaysNothing(t *testing.T) {
	if !madeWith(t, fileFacts{device: 1, number: 7, born: "100.5"}, fileFacts{device: 2, number: 7, born: "100.5"}) {
		t.Error("another device number, and it is taken for another file")
	}
}

// A freed file number is given out again: the time of birth tells the two apart.
func TestTheSameNumberBornLaterIsAnotherFile(t *testing.T) {
	if madeWith(t, fileFacts{device: 1, number: 7, born: "100.5"}, fileFacts{device: 1, number: 7, born: "200.0"}) {
		t.Error("a file born later is taken for the one made here")
	}
}

// Where the system keeps no birth time, the number is what there is.
func TestWithoutABirthTimeTheNumberCounts(t *testing.T) {
	if !madeWith(t, fileFacts{device: 1, number: 7}, fileFacts{device: 3, number: 7}) {
		t.Error("the same number is taken for another file")
	}
	if madeWith(t, fileFacts{device: 1, number: 7}, fileFacts{device: 1, number: 8}) {
		t.Error("another number is taken for the same file")
	}
}
