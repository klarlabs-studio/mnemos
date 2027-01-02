package dbaddress

import "testing"

func TestFile(t *testing.T) {
	for _, c := range []struct{ goos, rest, path, query string }{
		{"windows", `C:\Users\a b\mnemos.db`, `C:\Users\a b\mnemos.db`, ""},
		{"windows", `d:/x/brain.db?namespace=team`, `d:/x/brain.db`, "namespace=team"},
		{"windows", `C:\Users\50%#1\mnemos.db`, `C:\Users\50%#1\mnemos.db`, ""},
		{"windows", `\\host\share\brain.db?namespace=team`, `\\host\share\brain.db`, "namespace=team"},
		// Left to the URL reading: three slashes, a relative path, a host.
		{"windows", `/C:/x/brain.db`, "", ""},
		{"windows", `data/brain.db`, "", ""},
		{"windows", `db.example.com:443`, "", ""},
		{"windows", `C:brain.db`, "", ""},
		// A "?" in these is no start of options: they are not read.
		{"windows", `\\?\C:\x\brain.db`, "", ""},
		{"windows", `\\.\pipe\x`, "", ""},
		// Elsewhere nothing changes.
		{"linux", `C:\x\brain.db`, "", ""},
		{"darwin", `C:/x/brain.db`, "", ""},
	} {
		path, query, ok := File(c.goos, c.rest)
		if path != c.path || query != c.query || ok != (c.path != "") {
			t.Errorf("File(%s, %q) = %q, %q, %v", c.goos, c.rest, path, query, ok)
		}
	}
}

func TestOpened(t *testing.T) {
	for _, c := range []struct{ goos, path, want string }{
		{"windows", `/C:/x/brain.db`, `C:/x/brain.db`},
		{"windows", `/tmp/brain.db`, `/tmp/brain.db`},
		{"linux", `/C:/x/brain.db`, `/C:/x/brain.db`},
	} {
		if got := Opened(c.goos, c.path); got != c.want {
			t.Errorf("Opened(%s, %q) = %q, want %q", c.goos, c.path, got, c.want)
		}
	}
}
