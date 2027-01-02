package config

import "testing"

// Windows is read here by tables, on any system: nothing is opened, and no link
// is followed.
func TestWhatIsInsideAProjectFolderOnWindows(t *testing.T) {
	const folder = `C:\proj`
	here := func() (string, error) { return folder, nil }
	asWritten := func(p string) (string, bool) { return p, true }
	inside := func(path string) bool { return insideOn("windows", path, folder, here, asWritten) }

	for path, want := range map[string]bool{
		`C:\proj\a.db`: true, `C:/proj/a.db`: true, `c:\PROJ\sub/a.db`: true,
		`/C:\proj\a.db`: true, `/C:/proj/a.db`: true, `a.db`: true, `sub\a.db`: true,

		`C:\Users\me\other.db`: false, `/C:\Users\me\other.db`: false, `/C:/Users/me/other.db`: false,
		`D:\proj\a.db`: false, `/D:/proj/a.db`: false, `C:\project\a.db`: false, `C:\a.db`: false,
		// UNC, both ways of writing it, and the forms that name a device.
		`\\server\share\a.db`: false, `//server/share/a.db`: false, `/\\server\share\a.db`: false,
		`\\server`: false, `\\?\C:\proj\a.db`: false, `/\\?\C:\proj\a.db`: false, `\\.\pipe\x`: false,
		// Rooted without a drive: the current drive's root, not the folder.
		`\tmp\a.db`: false, `/tmp/a.db`: false,
		// Relative to a drive's own current directory.
		`C:a.db`: false, `/C:a.db`: false, `D:a.db`: false,
		// What this reading does not know.
		``: false, `C:\proj\..\a.db`: false, `..\a.db`: false, `C:\proj\.. \a.db`: false,
		`C:\proj\sub...\a.db`: false, `C:\proj\C:x`: false, `C:\proj\a.db:stream`: false,
		`C:\proj\NUL`: false, `com1.log`: false,
	} {
		if got := inside(path); got != want {
			t.Errorf("inside(%q) = %v, want %v", path, got, want)
		}
	}

	for dsn, want := range map[string]bool{
		`sqlite:///C:\proj\.mnemos\a.db`: true, `libsql:///C:/proj/a.db?namespace=team`: true,
		`sqlite:///C:\Users\me\other.db`: false, `libsql:///C:\Users\me\other.db`: false,
		`sqlite3:///D:/a.db`: false, `sqlite:////server/share/a.db`: false, `sqlite:///tmp/a.db`: false,
	} {
		file, ok := localFileOn("windows", dsn)
		if got := ok && inside(file); got != want {
			t.Errorf("database %q inside = %v, want %v (opens %q)", dsn, got, want, file)
		}
	}
}

// A share holds a project only for paths on that share.
func TestAShareHoldsOnlyItsOwnPaths(t *testing.T) {
	asWritten := func(p string) (string, bool) { return p, true }
	const folder = `\\server\share\proj`
	here := func() (string, error) { return folder, nil }
	for path, want := range map[string]bool{
		`//server/share/proj/a.db`: true, `\\SERVER\share\proj\a.db`: true, `a.db`: true,
		`\\server\public\proj\a.db`: false, `\\another\share\proj\a.db`: false, `C:\proj\a.db`: false,
	} {
		if got := insideOn("windows", path, folder, here, asWritten); got != want {
			t.Errorf("inside(%q) = %v, want %v", path, got, want)
		}
	}
}

// Elsewhere a backslash and a colon are characters of a name like any other.
func TestOtherSystemsReadPathsAsBefore(t *testing.T) {
	asWritten := func(p string) (string, bool) { return p, true }
	here := func() (string, error) { return "/proj", nil }
	for path, want := range map[string]bool{
		"/proj/a.db": true, `/proj/C:\x`: true, "a.db": true, `\tmp\a.db`: true,
		"/Proj/a.db": false, "/tmp/a.db": false, "/proj/../a.db": false,
	} {
		if got := insideOn("darwin", path, "/proj", here, asWritten); got != want {
			t.Errorf("inside(%q) = %v, want %v", path, got, want)
		}
	}
}
