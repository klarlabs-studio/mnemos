package vault

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNamesThatSpeakOfPasswordsAreLeftOut(t *testing.T) {
	out := []string{
		"passwords.md", "Password.md", "PASSWORDS.md", "pass-word list.md", "pass_word.md", "Pass Word.md", "PassWords.md",
		"myPassword.md", "router password 2.md", "password2.md", "passwd.md", "pass-wd.md", "passphrase.md", "Pass Phrases.md",
		"passwort.md", "WLAN-Passwort.md", "Passworte.md", "alte Passwörter.md", "alte Passwo\u0308rter.md", "passwoerter.md",
		"Kennwort.md", "Kennworte.md", "Kennworten.md", "kenn_wort.md", "Kennwörter.md", "Zugangsdaten.md", "zugangs-daten.md", "Zugangs Daten.md",
		"passwords.pdf", "passwords", "myPass word.md", "WLANPass word.md", "myAPass word.md", "ABPass wd.md", "pass-woert.md", "kenn wört.md", "Kenn_Woerter.md", "pass wörtern.md",
		// Written in one piece the word counts anywhere in a name.
		"Passwortliste.md", "Wlanpasswort.md", "mypasswords.md", "Passwörterliste.md", "Passwoerterliste.md", "Passwo\u0308rterliste.md",
		"Kennwortliste.md", "Hauptkennwoerter.md", "Hauptkennwörter.md", "meinezugangsdaten2.md", "serverpassphrases.md", "rootpasswd.md",
	}
	in := []string{
		"compass.md", "passage.md", "compass word.md", "word pass.md", "pass the salt.md", "passport.md", "daten.md",
		"zugang.md", "Kennzahlen.md", "pass.word.md", "pass, word by word.md",
		// With something between, only whole word parts count.
		"compass wort.md", "pass wordsmith.md", "pass wörtlich.md", "Zugangs Datenblatt.md",
	}
	for _, name := range out {
		if got := skipByName(name); got != SecretName {
			t.Errorf("%q = %q, want it left out", name, got)
		}
	}
	for _, name := range in {
		if got := skipByName(name); got != "" {
			t.Errorf("%q = %q, want it indexed", name, got)
		}
	}
}

func TestANameThatIsNowLeftOutGoesFromTheIndex(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "[[passwords]]\n")
	write(t, dir, "passwords.md", "---\ntitle: The Vintage Router\n---\nSee [[zebracrossing]].\n")
	s, v := newVault(t, dir)
	// As an index built before the name was on the list.
	v, err := s.Include(v, "passwords.md")
	if err != nil {
		t.Fatal(err)
	}
	index(t, s, v)
	// What an earlier run left behind in free pages, as 0.145.0 did.
	old, err := s.openDB(v)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`PRAGMA secure_delete = OFF`, `CREATE TABLE old (body TEXT)`, `INSERT INTO old VALUES (replace(hex(zeroblob(3000)), '00', 'axolotl '))`, `DROP TABLE old`,
	} {
		if _, err := old.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	if stored, err := os.ReadFile(s.indexPath(v)); err != nil || !bytes.Contains(stored, []byte("axolotl")) {
		t.Fatalf("nothing left behind to clear: %v", err)
	}
	if got := links(t, s, v, "passwords.md", false); len(got) != 1 {
		t.Fatalf("let in, its links are read: %v", got)
	}

	v, err = s.Exclude(v, "passwords.md")
	if err != nil {
		t.Fatal(err)
	}
	r := index(t, s, v)
	if strings.Join(r.Removed, " ") != "passwords.md" || reasons(r.Skipped) != "passwords.md=secret_name" {
		t.Errorf("removed %v, skipped %s", r.Removed, reasons(r.Skipped))
	}
	if _, ok := ids(t, s, v)["passwords.md"]; ok {
		t.Error("still indexed")
	}
	if got := links(t, s, v, "a.md", false); len(got) != 1 || !strings.Contains(got[0], "unresolved") {
		t.Errorf("a link to it leads nowhere: %v", got)
	}
	// Not in the file's free pages either.
	stored, err := os.ReadFile(s.indexPath(v))
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"zebracrossing", "The Vintage Router", "axolotl"} {
		if bytes.Contains(stored, []byte(text)) {
			t.Errorf("the index file still holds %q", text)
		}
	}
}

func TestLettingANoteInByName(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "topics/password managers.md", "x\n")
	write(t, dir, "topics/passwords.md", "y\n")
	write(t, dir, "secrets/password rotation.md", "z\n")
	write(t, dir, "plain.md", "p\n")
	write(t, dir, "passwords.csv", "c\n")
	write(t, dir, ".passwords.md", "h\n")
	s, v := newVault(t, dir)

	v, err := s.Include(v, "topics/password managers.md")
	if err != nil {
		t.Fatal(err)
	}
	r := index(t, s, v)
	if got := strings.Join(r.Added, " "); got != "plain.md topics/password managers.md" {
		t.Errorf("only the named note comes in: %q", got)
	}
	// The setting is kept, and asking again changes nothing.
	again, err := s.Find(v.Name)
	if err != nil || strings.Join(again.Include, "|") != "topics/password managers.md" {
		t.Fatalf("kept: %v %v", again.Include, err)
	}
	if v, err = s.Include(v, "topics/password managers.md"); err != nil || len(v.Include) != 1 {
		t.Errorf("twice: %v %v", v.Include, err)
	}

	// Nothing to change needs no lock on the registry of all vaults.
	held, err := s.lock("vaults")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Include(v, "topics/password managers.md"); err != nil {
		t.Errorf("asked again while the registry is in use: %v", err)
	}
	held()

	for p, why := range map[string]string{
		"topics/*.md":                  "no indexed file",
		"topics/old password.md":       "no such file",
		"plain.md":                     "not left out",
		"passwords.csv":                "only a note",
		".passwords.md":                "not left out",
		"secrets/password rotation.md": "folder",
		"../passwords.md":              "",
	} {
		_, err := s.Include(v, p)
		if err == nil {
			t.Errorf("%q was let in", p)
		} else if why != "no indexed file" && why != "" && !strings.Contains(err.Error(), why) {
			t.Errorf("%q: %v, want %q", p, err, why)
		}
	}
	if _, err := s.Exclude(v, "plain.md"); err == nil {
		t.Error("taking out what was never let in is an error")
	}
	if _, err := os.Stat(filepath.Join(dir, "topics", "password managers.md")); err != nil {
		t.Error("the note is not touched")
	}
}

// A folder that cannot be read keeps what was indexed, but never a note that
// its name leaves out now.
func TestALeftOutNameGoesAlsoWhenItsFolderCannotBeRead(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder that cannot be read")
	}
	dir := t.TempDir()
	write(t, dir, "work/passwords.md", "x\n")
	write(t, dir, "work/plan.md", "y\n")
	s, v := newVault(t, dir)
	v, err := s.Include(v, "work/passwords.md")
	if err != nil {
		t.Fatal(err)
	}
	index(t, s, v)
	if v, err = s.Exclude(v, "work/passwords.md"); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(dir, "work")
	if err := os.Chmod(folder, 0o000); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(folder, 0o700) }() //nolint:gosec // a folder needs the execute bit
	r := index(t, s, v)
	got := ids(t, s, v)
	if _, ok := got["work/passwords.md"]; ok || strings.Join(r.Removed, " ") != "work/passwords.md" {
		t.Errorf("still indexed: %v, removed %v", got, r.Removed)
	}
	if _, ok := got["work/plan.md"]; !ok {
		t.Error("its neighbour is kept as before")
	}
}

// A run cut off after it saved, before it rewrote the file.
func TestWhatIsRemovedIsOverwrittenWithTheSave(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "passwords.md", "See [[zebracrossing]].\n")
	s, v := newVault(t, dir)
	v, err := s.Include(v, "passwords.md")
	if err != nil {
		t.Fatal(err)
	}
	index(t, s, v)
	if v, err = s.Exclude(v, "passwords.md"); err != nil {
		t.Fatal(err)
	}
	s.failCompact = errors.New("cut off")
	if _, err := s.Index(v, Options{}); !errors.Is(err, s.failCompact) {
		t.Fatalf("err = %v", err)
	}
	stored, err := os.ReadFile(s.indexPath(v))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stored, []byte("zebracrossing")) {
		t.Error("the removed link is still in the file")
	}
}
