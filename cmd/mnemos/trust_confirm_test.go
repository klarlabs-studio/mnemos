package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// connect confirms nothing that every later command would refuse.
func TestTrust_ConnectRefusesWhatWouldBeRefusedLater(t *testing.T) {
	for _, address := range []string{"https://u:p" + atSign + "r.invalid", "https://r.invalid/?x=1", "https://\u0430pi.invalid", "sqlite:///tmp/x.db"} {
		w := newWorkstation(t)
		w.projectFile("mnemos.db", "")
		out, code := w.run(nil, "registry", "connect", address)
		if code == 0 || strings.Contains(out, "confirmed") {
			t.Errorf("%s: exit %d:\n%s", address, code, out)
		}
		if _, err := os.Stat(filepath.Join(w.project, ".mnemos", "config.json")); err == nil {
			t.Errorf("%s: saved", address)
		}
	}
}

// A confirmation covers the file a path leads to; a moved link asks again.
func TestTrust_AMovedLinkAsksAgain(t *testing.T) {
	for _, key := range []string{"kernel:\n  evidence_log:", "auth:\n  dir:", "serve:\n  tls_cert_file:", "serve:\n  tls_key_file:", "serve:\n  mtls_client_ca_file:"} {
		w := newWorkstation(t)
		link := filepath.Join(w.project, "link")
		if err := os.Symlink(filepath.Join(w.home, "harmless"), link); err != nil {
			t.Skip("no symlinks here")
		}
		w.projectFile(yamlFile, key+" ./link\n")
		shown, _ := w.run(nil, "trust")
		if !strings.Contains(shown, "harmless") {
			t.Errorf("%q: does not show where it leads:\n%s", key, shown)
		}
		code := trustCode.FindStringSubmatch(shown)
		if code == nil {
			t.Fatalf("%q: no code:\n%s", key, shown)
		}
		if out, status := w.run(nil, "trust", code[1]); status != 0 {
			t.Fatal(out)
		}
		if out, _ := w.run(nil, "trust"); !strings.Contains(out, "in use") {
			t.Errorf("%q: not in use after confirming:\n%s", key, out)
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(w.home, "precious"), link); err != nil {
			t.Fatal(err)
		}
		if out, _ := w.run(nil, "trust"); strings.Contains(out, "in use") || !strings.Contains(out, "precious") {
			t.Errorf("%q: still confirmed after the link moved:\n%s", key, out)
		}
	}
}

// Nothing is said to be withheld where nothing is held back.
func TestTrust_NoWithheldNoteWithoutAnythingHeld(t *testing.T) {
	w := newWorkstation(t)
	w.ownConfig("server:\n  url: https://mine.invalid\n  token: tok-own\n")
	w.projectFile(yamlFile, "log:\n  level: info\n")
	out, _ := w.run([]string{"MNEMOS_DB_URL="}, "metrics")
	if strings.Contains(out, "MNEMOS_TOKEN") || strings.Contains(out, "server.token") || strings.Contains(out, "not sent") {
		t.Errorf("says something is kept back:\n%s", out)
	}
}
