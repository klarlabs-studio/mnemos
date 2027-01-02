package vault

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"go.klarlabs.de/mnemos/internal/testhome"
)

// write makes a made-up file below dir, with its folders.
func write(t *testing.T, dir, rel, body string) string {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func hashOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func paths(files []File) []string {
	var out []string
	for _, f := range files {
		out = append(out, f.Path)
	}
	return out
}

func reasons(skips []Skip) string {
	var out []string
	for _, s := range skips {
		out = append(out, s.Path+"="+string(s.Reason))
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func TestScanSkipsHiddenSecretsAndLinks(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	write(t, dir, "a.md", "a")
	write(t, dir, "sub/b.markdown", "b")
	write(t, dir, "sub/photo.png", "png")
	for _, p := range []string{".hidden.md", ".obsidian/app.json", "prod.env", "tls.PEM", "tls.key", "c.p12", "p.kdbx", "id_ed25519", "id_rsa.pub", "my-credentials.md", "Secrets.md"} {
		write(t, dir, p, "x")
	}
	write(t, dir, "big.md", strings.Repeat("x", 100))
	write(t, outside, "private.md", "PRIVATE")
	links := true
	for link, target := range map[string]string{
		"out.md":   filepath.Join(outside, "private.md"),
		"outdir":   outside,
		"in.md":    "a.md",
		"loop":     ".",
		"dangling": "nowhere",
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Logf("no symbolic links here, the rest is checked without them: %v", err)
			links = false
			break
		}
	}

	got, err := Scan(dir, Options{MaxSize: 50})
	if err != nil {
		t.Fatal(err)
	}
	if want := "a.md sub/b.markdown sub/photo.png"; strings.Join(paths(got.Files), " ") != want {
		t.Errorf("files = %v", paths(got.Files))
	}
	want := ".hidden.md=hidden .obsidian=hidden Secrets.md=secret_name big.md=too_large c.p12=secret_name dangling=symlink " +
		"id_ed25519=secret_name id_rsa.pub=secret_name in.md=symlink loop=symlink my-credentials.md=secret_name " +
		"out.md=symlink outdir=symlink p.kdbx=secret_name prod.env=secret_name tls.PEM=secret_name tls.key=secret_name"
	if !links {
		want = strings.Join(slices.DeleteFunc(strings.Fields(want), func(s string) bool { return strings.HasSuffix(s, "=symlink") }), " ")
	}
	if reasons(got.Skipped) != want {
		t.Errorf("skipped:\n got %s\nwant %s", reasons(got.Skipped), want)
	}
	for _, f := range got.Files {
		if f.Revision == hashOf("PRIVATE") {
			t.Fatalf("read outside the vault through %s", f.Path)
		}
	}
	if got.Files[2].Note || len(got.Files[2].Parsed.Links) != 0 || got.Files[2].Revision == "" {
		t.Errorf("attachment keeps name, size and hash only: %+v", got.Files[2])
	}
}

// The check and the read are one step: what is swapped in between is refused.
func TestScanDoesNotFollowALinkSwappedIn(t *testing.T) {
	for name, swap := range map[string]func(t *testing.T, dir, outside string){
		"file": func(t *testing.T, dir, outside string) {
			replaceWithLink(t, filepath.Join(dir, "sub", "a.md"), filepath.Join(outside, "a.md"))
		},
		"folder": func(t *testing.T, dir, outside string) {
			replaceWithLink(t, filepath.Join(dir, "sub"), outside)
		},
		"link inside the vault": func(t *testing.T, dir, _ string) {
			replaceWithLink(t, filepath.Join(dir, "sub", "a.md"), filepath.Join("..", "other.md"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir, outside := t.TempDir(), t.TempDir()
			write(t, dir, "sub/a.md", "inside")
			write(t, dir, "other.md", "inside")
			write(t, outside, "a.md", "PRIVATE")
			done := false
			// Swap after the path was listed, just before it is opened.
			at := "sub/a.md"
			if name == "folder" {
				at = "sub"
			}
			got, err := Scan(dir, Options{beforeOpen: func(rel string) {
				if !done && rel == at {
					done = true
					swap(t, dir, outside)
				}
			}})
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range got.Files {
				if f.Revision == hashOf("PRIVATE") || strings.HasPrefix(f.Path, "sub") {
					t.Errorf("followed the swapped link: %s", f.Path)
				}
			}
			if len(got.Skipped) == 0 {
				t.Error("the swapped path is not reported")
			}
		})
	}
}

func replaceWithLink(t *testing.T, path, target string) {
	t.Helper()
	if err := os.Rename(path, path+".moved"); err != nil {
		t.Fatal(err)
	}
	symlink(t, target, path)
}

// symlink makes a link, or skips the test where the run may not: on Windows that
// takes a right. The junction tests cover those paths there.
func symlink(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
}

func TestScanReportsAFileThatChangesOrVanishes(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "changes.md", "one")
	write(t, dir, "goes.md", "one")
	got, err := Scan(dir, Options{
		beforeOpen: func(rel string) {
			if rel == "goes.md" {
				_ = os.Remove(filepath.Join(dir, rel))
			}
		},
		beforeRead: func(rel string) {
			if rel == "changes.md" {
				write(t, dir, rel, "a longer second version")
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Files) != 0 {
		t.Errorf("half indexed: %v", paths(got.Files))
	}
	if want := "changes.md=changed goes.md=vanished"; reasons(got.Skipped) != want {
		t.Errorf("skipped = %s", reasons(got.Skipped))
	}
}

func TestCheckRootRefusesHomeAndAbove(t *testing.T) {
	home := t.TempDir()
	testhome.Set(t, home)
	sub := filepath.Join(home, "notes")
	if err := os.Mkdir(sub, 0o750); err != nil {
		t.Fatal(err)
	}
	bads := []string{"/", home, filepath.Dir(home)}
	link := filepath.Join(t.TempDir(), "l")
	if err := os.Symlink(home, link); err != nil {
		t.Logf("no symbolic links here, that case is not run: %v", err)
	} else {
		bads = append(bads, link)
	}
	for _, bad := range bads {
		if _, err := CheckRoot(bad); err == nil {
			t.Errorf("CheckRoot(%q) accepted", bad)
		}
	}
	if _, err := CheckRoot(sub); err != nil {
		t.Errorf("CheckRoot(%q): %v", sub, err)
	}
}
