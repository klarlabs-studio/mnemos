package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// confirm says yes to what `trust` shows.
func (w workstation) confirm(env []string) {
	w.t.Helper()
	shown, _ := w.run(env, "trust")
	code := trustCode.FindStringSubmatch(shown)
	if code == nil {
		w.t.Fatalf("no code:\n%s", shown)
	}
	if out, status := w.run(env, "trust", code[1]); status != 0 {
		w.t.Fatal(out)
	}
}

// --revoke takes back what was confirmed, also while a file of the project
// waits.
func TestGate_RevokeNeedsNoUsableDatabase(t *testing.T) {
	w, _ := trap(t)
	first, second := filepath.Join(w.home, "first.db"), filepath.Join(w.home, "second.db")
	w.link(first, ".mnemos/mnemos.db")
	w.confirm(walkUp)
	db := filepath.Join(w.project, ".mnemos", "mnemos.db")
	relink := func(target string) {
		if err := os.Remove(db); err != nil {
			t.Fatal(err)
		}
		w.link(target, ".mnemos/mnemos.db")
	}
	relink(second)
	if out, status := w.run(walkUp, "trust", "--revoke"); status != 0 {
		t.Fatalf("exit %d:\n%s", status, out)
	}
	relink(first)
	if shown, _ := w.run(walkUp, "trust"); !strings.Contains(shown, "mnemos.db") {
		t.Errorf("the revoked yes still holds:\n%s", shown)
	}
}

// A current secret given by variable says nothing about the previous one.
func TestGate_ThePreviousKeyIsCheckedOnItsOwn(t *testing.T) {
	w, _ := trap(t)
	w.projectFile("jwt-secret.previous", strings.Repeat("ab", 32))
	env := append([]string{"MNEMOS_JWT_SECRET=" + strings.Repeat("cd", 32)}, walkUp...)
	out, status := w.run(env, "mcp", "--http", "127.0.0.1:0")
	if status == 0 || !strings.Contains(out, "jwt-secret.previous") {
		t.Errorf("exit %d:\n%s", status, out)
	}
}

// The code is printed whenever anything waits.
func TestGate_TrustAlwaysPrintsTheCode(t *testing.T) {
	for name, yaml := range map[string]string{
		"a refused value": "server:\n  url: https://u:p" + atSign + "h.invalid\n",
		"confirmed":       "serve:\n  public_reads: true\n",
	} {
		w, _ := trap(t)
		w.projectFile(yamlFile, yaml)
		if name == "confirmed" {
			w.confirm(walkUp)
		}
		w.projectFile("jwt-secret", strings.Repeat("ab", 32))
		if shown, _ := w.run(walkUp, "trust"); trustCode.FindString(shown) == "" {
			t.Errorf("%s: no code:\n%s", name, shown)
		}
	}
}

// A server takes no users from a database the project brought, whatever its
// name.
func TestGate_AnyDatabaseInTheProjectCounts(t *testing.T) {
	w, _ := trap(t)
	w.write(filepath.Join(w.project, "other.db"), "")
	w.projectFile(yamlFile, "db:\n  url: sqlite://"+filepath.Join(w.project, "other.db")+"\n")
	env := append([]string{"MNEMOS_JWT_SECRET=" + strings.Repeat("cd", 32)}, walkUp...)
	out, status := w.run(env, "mcp", "--http", "127.0.0.1:0")
	if status == 0 || !strings.Contains(out, "other.db") {
		t.Errorf("exit %d:\n%s", status, out)
	}
	w.confirm(walkUp)
	if shown, _ := w.run(walkUp, "trust"); !strings.Contains(shown, "Nothing to confirm") && strings.Contains(shown, "not used") {
		t.Errorf("asks again:\n%s", shown)
	}
}

// doctor reads no secret beside the gate either.
func TestGate_DoctorReadsNoLinkedSecret(t *testing.T) {
	w, notes := trap(t)
	w.link(notes, ".mnemos/jwt-secret")
	out, _ := w.run(walkUp, "doctor")
	if !strings.Contains(out, "mnemos trust") || strings.Contains(out, "hex-encoded") {
		t.Errorf("reads the linked file:\n%s", out)
	}
}
