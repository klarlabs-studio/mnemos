package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.klarlabs.de/mnemos/internal/testhome"
)

// standIn takes the place of the machine: it holds no links, and any look at a
// path outside the folder fails the test. With no folder, any look does.
func standIn(t *testing.T, goos, folder string) {
	t.Helper()
	was := host
	t.Cleanup(func() { host = was })
	slashed := func(p string) string { return strings.ReplaceAll(p, `\`, "/") }
	look := func(path string) {
		p, in := slashed(path), slashed(folder)+"/"
		if goos == "windows" {
			p, in = strings.ToLower(p), strings.ToLower(in)
		}
		if folder == "" || !strings.HasPrefix(p, in) {
			t.Errorf("%s: looked at %q", goos, path)
		}
	}
	host = system{
		goos:     goos,
		wd:       func() (string, error) { return folder, nil },
		lstat:    func(p string) (os.FileMode, error) { look(p); return 0, nil },
		readlink: func(p string) (string, error) { look(p); return "", os.ErrInvalid },
		// Only a name spelling the folder's own is asked about, and it is another here.
		sameFile: func(_, _ string) bool { return false },
	}
}

// everyPath runs what happens to a path of a project before a yes: whether it
// waits, what the confirmation covers, and what is shown.
func everyPath(t *testing.T, folder, value string, addresses []string) {
	t.Helper()
	paths := 0
	for _, g := range gates {
		if !g.path {
			continue
		}
		paths++
		if value == "" {
			continue
		}
		if !waits(g.env, value, folder) {
			t.Errorf("%s=%q does not wait", g.env, value)
		}
		Digest(folder, map[string]string{g.env: value})
		LeadsTo(value, folder)
	}
	if paths != 5 {
		t.Errorf("%d settings name a path: add the new one to this test's reading", paths)
	}
	for _, address := range addresses {
		if !waits("MNEMOS_DB_URL", address, folder) {
			t.Errorf("database %q does not wait", address)
		}
		Digest(folder, map[string]string{"MNEMOS_DB_URL": address})
		_, _ = ReadAddress(address)
	}
}

// A share or a device is not touched before a yes: it is decided on the text.
func TestNoShareOrDeviceIsTouched(t *testing.T) {
	standIn(t, "windows", "")
	for _, value := range []string{
		`\\server\share\a`, `//server/share/a`, `\\?\UNC\server\share\a`, `//?/UNC/server/share/a`,
		`\\.\pipe\a`, `\\?\C:\proj\a`, `\\server`, `file:////server/share/a`, `sqlite:////server/share/a`,
	} {
		everyPath(t, `C:\proj`, value, nil)
	}
	everyPath(t, `C:\proj`, "", []string{
		"sqlite:////server/share/a.db", "sqlite3:////server/share/a.db?namespace=team", "libsql:////server/share/a.db",
		`sqlite:///\\server\share\a.db`, `libsql:///\\?\UNC\server\share\a.db`, `sqlite:////./pipe/a`,
		"file:////server/share/a.db",
	})
}

// A project that lies on a share counts its own paths as inside, by the text.
func TestAProjectOnAShareIsReadByText(t *testing.T) {
	standIn(t, "windows", "")
	const folder = `\\server\share\proj`
	for _, env := range []string{"MNEMOS_AXI_EVIDENCE_LOG", "MNEMOS_DB_URL"} {
		value := folder + `\a.db`
		if env == "MNEMOS_DB_URL" {
			value = "sqlite:////server/share/proj/a.db"
		}
		if waits(env, value, folder) {
			t.Errorf("%s=%q waits", env, value)
		}
	}
	everyPath(t, folder, `\\server\public\a`, []string{"sqlite:////other/share/proj/a.db"})
}

// Elsewhere too, nothing outside the project is looked at: an automount path
// would be reached by looking.
func TestNothingOutsideTheProjectIsTouched(t *testing.T) {
	const folder = "/work/proj"
	standIn(t, "darwin", folder)
	for _, value := range []string{"/net/host/share/a", "/Volumes/other/a", "/tmp/a", folder + "/../a", "/work/projects/a"} {
		everyPath(t, folder, value, nil)
	}
	everyPath(t, folder, "", []string{"sqlite:////net/host/a.db", "libsql:////Volumes/other/a.db"})
}

// macOS's own three links at the root are read from the text.
func TestMacSystemAliasesAreReadFromTheText(t *testing.T) {
	standIn(t, "darwin", "/private/var/work/proj")
	for path, want := range map[string]bool{
		"/var/work/proj/a": true, "/private/var/work/proj/a": true,
		"/var/work/other/a": false, "/tmp/work/proj/a": false,
	} {
		if got := inside(path, "/private/var/work/proj"); got != want {
			t.Errorf("inside(%q) = %v, want %v", path, got, want)
		}
	}
}

// A whole run, with real links: a link of the project is read, and what it
// leads to outside is not, while a moved link still asks again.
func TestARunLooksNoFurtherThanTheProjectsOwnLinks(t *testing.T) {
	home, project := t.TempDir(), RealPath(t.TempDir())
	testhome.Set(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	for _, g := range append([]gate{{env: EnvConfigPath}}, gates...) {
		t.Setenv(g.env, "")
		_ = os.Unsetenv(g.env)
	}
	link := filepath.Join(project, "link")
	if err := os.Symlink("/net/host/share", link); err != nil {
		t.Skip("no symlinks here")
	}
	yaml := filepath.Join(project, ".mnemos", "mnemos.yaml")
	if err := os.MkdirAll(filepath.Dir(yaml), 0o700); err != nil {
		t.Fatal(err)
	}
	text := "auth:\n  dir: link/auth\nserve:\n  tls_cert_file: /net/host/cert\n  tls_key_file: ./link\n" +
		"  mtls_client_ca_file: /Volumes/other/ca\nkernel:\n  evidence_log: link/log\ndb:\n  url: sqlite:////net/host/a.db\n"
	if err := os.WriteFile(yaml, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)

	was := host
	t.Cleanup(func() { host = was })
	look := func(p string) {
		// The project's folder and what leads to it are where the run is.
		if !strings.HasPrefix(p, project+"/") && !strings.HasPrefix(project+"/", p+"/") {
			t.Errorf("looked at %q", p)
		}
	}
	host.lstat = func(p string) (os.FileMode, error) { look(p); return was.lstat(p) }
	host.readlink = func(p string) (string, error) { look(p); return was.readlink(p) }

	first, err := Apply("")
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Held) != 6 {
		t.Errorf("held %v", first.Held)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/net/other/share", link); err != nil {
		t.Fatal(err)
	}
	for _, g := range gates {
		_ = os.Unsetenv(g.env)
	}
	second, err := Apply("")
	if err != nil {
		t.Fatal(err)
	}
	if second.Digest == first.Digest {
		t.Error("the link moved and the confirmation would still hold")
	}
}
