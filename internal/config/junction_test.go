package config

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

// reparse stands for the machine where some names are neither an ordinary file
// nor a folder: target is where such a name leads, empty where it cannot be read.
func reparse(t *testing.T, mode os.FileMode, names map[string]string) {
	t.Helper()
	was := host
	t.Cleanup(func() { host = was })
	host = system{
		goos: "windows",
		wd:   func() (string, error) { return `C:\proj`, nil },
		lstat: func(p string) (os.FileMode, error) {
			if _, ok := names[strings.ReplaceAll(p, `\`, "/")]; ok {
				return mode, nil
			}
			return 0, nil
		},
		readlink: func(p string) (string, error) {
			if target := names[strings.ReplaceAll(p, `\`, "/")]; target != "" {
				return target, nil
			}
			return "", errors.New("cannot be read")
		},
		sameFile: func(_, _ string) bool { return false },
	}
}

// A name that is not an ordinary file or folder is read as a link, and counts as
// outside where it cannot be read.
func TestEveryKindOfLinkIsReadAsALink(t *testing.T) {
	names := map[string]string{
		"C:/proj/out": `D:\mine`, "C:/proj/in": `C:\proj\sub`, "C:/proj/volume": `\\?\Volume{1}\x`,
		"C:/proj/closed": "", "C:/proj/sub/deeper": `D:\mine`,
	}
	for _, mode := range []os.FileMode{os.ModeSymlink, os.ModeIrregular} {
		reparse(t, mode, names)
		for path, want := range map[string]bool{
			`C:\proj\a.db`: true, `C:\proj\sub\a.db`: true, `C:\proj\in\a.db`: true,
			`C:\proj\out\a.db`: false, `C:\proj\out`: false, `C:\proj\volume\a.db`: false,
			`C:\proj\closed\a.db`: false, `C:\proj\sub\deeper\a.db`: false, `C:\proj\in\deeper\a.db`: false,
		} {
			if got := inside(path, `C:\proj`); got != want {
				t.Errorf("%v: inside(%q) = %v, want %v", mode, path, got, want)
			}
			if got := waits("MNEMOS_AXI_EVIDENCE_LOG", path, `C:\proj`); got == want {
				t.Errorf("%v: the evidence log at %q waits %v", mode, path, got)
			}
		}
		for dsn, want := range map[string]bool{`sqlite:///C:\proj\a.db`: false, `sqlite:///C:\proj\out\a.db`: true, `libsql:///C:\proj\closed\a.db`: true} {
			file, ok := localFileOn("windows", dsn)
			if got := !ok || !inside(file, `C:\proj`); got != want {
				t.Errorf("%v: database %q waits %v, want %v", mode, dsn, got, want)
			}
		}
	}
}

// A pipe or a device is no link and cannot be read as one: it is not inside.
func TestWhatCannotBeReadIsOutside(t *testing.T) {
	for _, mode := range []os.FileMode{os.ModeNamedPipe, os.ModeSocket, os.ModeDevice, os.ModeIrregular} {
		reparse(t, mode, map[string]string{"C:/proj/odd": ""})
		if inside(`C:\proj\odd`, `C:\proj`) {
			t.Errorf("%v counts as inside", mode)
		}
	}
}

// A path that cannot be followed to its end lies in no folder: more links in a
// row than are walked, or a name that cannot be read.
func TestWhatCannotBeFollowedIsNotInside(t *testing.T) {
	names := map[string]string{"C:/proj/closed": "", "C:/proj/out": `D:\mine`}
	for i := range maxLinks + 1 {
		names[fmt.Sprintf("C:/proj/j%d", i)] = fmt.Sprintf(`C:\proj\j%d`, i+1)
	}
	reparse(t, os.ModeIrregular, names)
	for path, want := range map[string]bool{
		`C:\proj\a`: true, `C:\proj\j2\a`: true,
		`C:\proj\j0\a`: false, `C:\proj\closed\a`: false, `C:\proj\out\a`: false,
	} {
		if got, ok := ResolveInside(path, `C:\proj`); ok != want {
			t.Errorf("ResolveInside(%q) = %q, %v, want %v", path, got, ok, want)
		}
	}
}

// Windows marks a folder that is no stand-in for another place as a folder, also
// where it is irregular: a cloud folder. What lies in it is inside.
func TestACloudFolderIsAFolder(t *testing.T) {
	reparse(t, os.ModeIrregular|os.ModeDir, map[string]string{"C:/proj/cloud": ""})
	if !inside(`C:\proj\cloud\a.db`, `C:\proj`) {
		t.Error("what lies in a cloud folder counts as outside")
	}
}
