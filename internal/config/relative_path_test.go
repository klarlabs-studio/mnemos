package config

import (
	"os"
	"path/filepath"
	"testing"

	"go.klarlabs.de/mnemos/internal/testhome"
)

// A relative path in a project's file means one file, from wherever in the
// project a run starts: what is confirmed, and what is used.
func TestARelativePathOfAProjectMeansOneFile(t *testing.T) {
	home, project := t.TempDir(), RealPath(t.TempDir())
	testhome.Set(t, home)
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
