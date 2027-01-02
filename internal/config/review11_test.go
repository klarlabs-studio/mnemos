package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A relative path in a project's file means one file, from wherever in the
// project a run starts: what is confirmed, and what is used.
func TestARelativePathOfAProjectMeansOneFile(t *testing.T) {
	home, project := t.TempDir(), RealPath(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	names := []string{"MNEMOS_TLS_CERT_FILE", "MNEMOS_AXI_EVIDENCE_LOG", EnvConfigPath}
	for _, n := range names {
		t.Setenv(n, "")
		_ = os.Unsetenv(n)
	}
	sub := filepath.Join(project, "a", "b")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	yaml := filepath.Join(project, ".mnemos", "mnemos.yaml")
	if err := os.MkdirAll(filepath.Dir(yaml), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(yaml, []byte("serve:\n  tls_cert_file: ca.pem\nkernel:\n  evidence_log: log\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	root, err := Apply("")
	if err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("MNEMOS_AXI_EVIDENCE_LOG"); got != filepath.Join(project, "log") {
		t.Errorf("writes to %q", got)
	}
	if err := ConfirmSettings(root.Folder, root.Digest); err != nil {
		t.Fatal(err)
	}
	_ = os.Unsetenv("MNEMOS_AXI_EVIDENCE_LOG")
	t.Chdir(sub)
	below, err := Apply("")
	if err != nil {
		t.Fatal(err)
	}
	if below.Digest != root.Digest || len(below.Held) != 0 {
		t.Errorf("asks again from a subfolder: %v", below.Held)
	}
	if got := os.Getenv("MNEMOS_TLS_CERT_FILE"); got != filepath.Join(project, "ca.pem") {
		t.Errorf("uses %q", got)
	}
}

// A database on another machine is spoken to with TLS or not at all.
func TestARemoteDatabaseNeedsTLS(t *testing.T) {
	for _, plain := range []string{
		"postgres://h.invalid/db", "postgres://h.invalid/db?namespace=x", "postgresql://u:p@h.invalid", "mysql://h.invalid/db", "mariadb://h.invalid",
	} {
		if _, err := ReadAddress(plain); err == nil {
			t.Errorf("accepted %q", plain)
		}
	}
	for address, tls := range map[string]string{
		"postgres://localhost/db":                     "only if the server offers it",
		"mysql://127.0.0.1/db":                        "off",
		"postgres://h.invalid/db?sslmode=require":     "required",
		"postgres://h.invalid/db?sslmode=verify-full": "certificate and name checked",
		"mysql://h.invalid/db?tls=true":               "certificate and name checked",
		"libsql://h.invalid":                          "on",
		"https://h.invalid":                           "on",
		"http://h.invalid":                            "off",
	} {
		parts, err := ReadAddress(address)
		if err != nil {
			t.Errorf("%s: %v", address, err)
			continue
		}
		found := ""
		for _, p := range parts {
			if p.Name == "TLS" {
				found = p.Value
			}
		}
		if !strings.Contains(found, tls) {
			t.Errorf("%s: TLS %q, want %q", address, found, tls)
		}
	}
}

// Nothing is called confirmed that will never be used.
func TestConfirmWrittenRefusedAddress(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	project := t.TempDir()
	yaml := filepath.Join(project, ".mnemos", "mnemos.yaml")
	if err := os.MkdirAll(filepath.Dir(yaml), 0o700); err != nil {
		t.Fatal(err)
	}
	url := "postgres://u:p@h.invalid/db"
	if err := os.WriteFile(yaml, []byte("db:\n  url: "+url+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	confirmed, needed, err := ConfirmWritten(yaml, map[string]string{"db.url": url}, true)
	if err != nil || confirmed || !needed {
		t.Errorf("confirmed %v, needed %v: %v", confirmed, needed, err)
	}
}
