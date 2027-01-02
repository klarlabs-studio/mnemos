package main

import (
	"bytes"
	"context"
	"encoding/json"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/config"
	"go.klarlabs.de/mnemos/internal/updatecheck"
)

func TestRunVersion_HumanWritesUpdateToStderrAndPreservesStdout(t *testing.T) {
	origVersion, origCommit, origDate := version, commit, buildDate
	t.Cleanup(func() {
		version, commit, buildDate = origVersion, origCommit, origDate
	})
	version, commit, buildDate = "1.4.2", "abc1234", "2026-12-01T00:00:00Z"

	ts := time.Date(2026, time.December, 29, 12, 0, 0, 0, time.UTC)
	wantStdout := "mnemos 1.4.2 (commit abc1234, built 2026-12-01T00:00:00Z)\n"

	tests := []struct {
		name       string
		result     updatecheck.Result
		wantStderr string
	}{
		{
			name: "newer release without security fix",
			result: updatecheck.Result{
				Status:    updatecheck.StatusUpdateAvailable,
				Current:   "1.4.2",
				Latest:    "1.5.0",
				CheckedAt: &ts,
			},
			wantStderr: "1.5.0 is out, you have 1.4.2\n",
		},
		{
			name: "newer release with security fix",
			result: updatecheck.Result{
				Status:      updatecheck.StatusUpdateAvailable,
				Current:     "1.4.2",
				Latest:      "1.5.0",
				SecurityFix: true,
				CheckedAt:   &ts,
			},
			wantStderr: "1.5.0 is out, you have 1.4.2 (includes a security fix)\n",
		},
		{
			name: "up to date stays quiet on stderr",
			result: updatecheck.Result{
				Status:    updatecheck.StatusUpToDate,
				Current:   "1.4.2",
				Latest:    "1.4.2",
				CheckedAt: &ts,
			},
			wantStderr: "",
		},
		{
			name:       "not checked stays quiet on stderr",
			result:     updatecheck.Result{Status: updatecheck.StatusNotChecked},
			wantStderr: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			runVersion(context.Background(), &stdout, &stderr, false, func(context.Context) updatecheck.Result {
				return tc.result
			})
			if stdout.String() != wantStdout {
				t.Errorf("stdout = %q, want %q", stdout.String(), wantStdout)
			}
			if stderr.String() != tc.wantStderr {
				t.Errorf("stderr = %q, want %q", stderr.String(), tc.wantStderr)
			}
		})
	}
}

func TestRunVersion_JSONIncludesUpdateField(t *testing.T) {
	origVersion, origCommit, origDate := version, commit, buildDate
	t.Cleanup(func() {
		version, commit, buildDate = origVersion, origCommit, origDate
	})
	version, commit, buildDate = "1.4.2", "abc1234", "2026-12-01T00:00:00Z"

	ts := time.Date(2026, time.December, 29, 12, 0, 0, 0, time.UTC)
	var stdout, stderr bytes.Buffer
	runVersion(context.Background(), &stdout, &stderr, true, func(context.Context) updatecheck.Result {
		return updatecheck.Result{
			Status:      updatecheck.StatusUpdateAvailable,
			Current:     "1.4.2",
			Latest:      "1.5.0",
			SecurityFix: true,
			CheckedAt:   &ts,
		}
	})
	if stderr.Len() != 0 {
		t.Errorf("stderr in JSON mode = %q, want empty", stderr.String())
	}

	var got versionReport
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, stdout.String())
	}
	if got.Version != "1.4.2" || got.Commit != "abc1234" || got.BuildDate != "2026-12-01T00:00:00Z" {
		t.Errorf("unexpected metadata: %+v", got)
	}
	if got.Update.Status != updatecheck.StatusUpdateAvailable || got.Update.Latest != "1.5.0" || !got.Update.SecurityFix {
		t.Errorf("unexpected update field: %+v", got.Update)
	}
}

func TestRunDoctor_HumanAndJSONUpdateBehavior(t *testing.T) {
	t.Setenv("MNEMOS_LLM_PROVIDER", "none")
	t.Setenv("MNEMOS_EMBED_PROVIDER", "none")
	t.Setenv("MNEMOS_DB_URL", "sqlite://"+filepath.Join(t.TempDir(), "doctor.db"))

	ts := time.Date(2026, time.December, 29, 12, 0, 0, 0, time.UTC)
	upd := updatecheck.Result{
		Status:      updatecheck.StatusUpdateAvailable,
		Current:     "1.4.2",
		Latest:      "1.5.0",
		SecurityFix: true,
		CheckedAt:   &ts,
	}

	// Human output: stdout is unchanged doctor output; stderr gets the one line.
	var stdout, stderr bytes.Buffer
	healthy := runDoctor(context.Background(), &stdout, &stderr, false, func(context.Context) updatecheck.Result {
		return upd
	})
	if !healthy {
		t.Errorf("update notice must not mark doctor unhealthy:\n%s", stdout.String())
	}
	if strings.Contains(stdout.String(), "1.5.0 is out") {
		t.Errorf("update notice leaked onto doctor stdout:\n%s", stdout.String())
	}
	if want := "1.5.0 is out, you have 1.4.2 (includes a security fix)\n"; stderr.String() != want {
		t.Errorf("doctor stderr = %q, want %q", stderr.String(), want)
	}

	// JSON output: carries its own "update" field; stderr stays empty.
	stdout.Reset()
	stderr.Reset()
	healthy = runDoctor(context.Background(), &stdout, &stderr, true, func(context.Context) updatecheck.Result {
		return upd
	})
	if !healthy {
		t.Errorf("expected doctor healthy in JSON mode")
	}
	if stderr.Len() != 0 {
		t.Errorf("doctor JSON stderr = %q, want empty", stderr.String())
	}
	var report doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("invalid doctor JSON: %v\n%s", err, stdout.String())
	}
	if report.Update.Status != updatecheck.StatusUpdateAvailable || report.Update.Latest != "1.5.0" || !report.Update.SecurityFix {
		t.Errorf("doctor JSON update = %+v, want update_available 1.5.0 with security_fix", report.Update)
	}

	// Not checked: reports not_checked in JSON and nothing on stderr.
	stdout.Reset()
	stderr.Reset()
	runDoctor(context.Background(), &stdout, &stderr, true, func(context.Context) updatecheck.Result {
		return updatecheck.Result{Status: updatecheck.StatusNotChecked}
	})
	var reportNC doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &reportNC); err != nil {
		t.Fatalf("invalid doctor JSON: %v", err)
	}
	if reportNC.Update.Status != updatecheck.StatusNotChecked {
		t.Errorf("status = %q, want %q", reportNC.Update.Status, updatecheck.StatusNotChecked)
	}
}

func TestUpdateCheckCachePath_IsAbsoluteAndUnderDataDir(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "/tmp/xdg-update-test")

	got := updateCheckCachePath()
	if !filepath.IsAbs(got) {
		t.Fatalf("updateCheckCachePath() = %q, must be absolute", got)
	}
	want := filepath.Join(dataDir(), "cache", "update-check.json")
	if got != want {
		t.Errorf("updateCheckCachePath() = %q, want %q", got, want)
	}
}

func TestUpdateCheckConfig_YAMLSettingAndEnvOverride(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"tag_name":"v1.5.0","body":"release"}]`))
	}))
	defer srv.Close()

	cfgFile := filepath.Join(t.TempDir(), "mnemos.yaml")
	if err := os.WriteFile(cfgFile, []byte("update_check: off\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Config file sets update_check: off -> hydrates MNEMOS_UPDATE_CHECK=off -> no network call.
	// Register cleanup via t.Setenv, then unset so config.Hydrate's LookupEnv sees it absent.
	t.Setenv(updatecheck.EnvVar, "")
	_ = os.Unsetenv(updatecheck.EnvVar)
	if _, _, err := config.LoadAndHydrate(cfgFile); err != nil {
		t.Fatalf("LoadAndHydrate: %v", err)
	}
	res := updatecheck.Check(context.Background(), updatecheck.Options{
		CurrentVersion: "1.4.2",
		ReleasesURL:    srv.URL,
		IsTerminal:     func() bool { return true },
		Getenv: func(k string) string {
			if k == updatecheck.EnvVar {
				return os.Getenv(k)
			}
			return ""
		},
	})
	if res.Status != updatecheck.StatusNotChecked || hits.Load() != 0 {
		t.Fatalf("update_check: off in mnemos.yaml should disable check; got %+v, hits=%d", res, hits.Load())
	}

	// Exported env var overrides the config file (12-factor precedence).
	t.Setenv(updatecheck.EnvVar, "on")
	if _, _, err := config.LoadAndHydrate(cfgFile); err != nil {
		t.Fatalf("LoadAndHydrate: %v", err)
	}
	res2 := updatecheck.Check(context.Background(), updatecheck.Options{
		CurrentVersion: "1.4.2",
		ReleasesURL:    srv.URL,
		IsTerminal:     func() bool { return true },
		Getenv: func(k string) string {
			// Clear CI env vars in case the test suite runs under CI.
			if k == updatecheck.EnvVar {
				return os.Getenv(k)
			}
			return ""
		},
	})
	if res2.Status != updatecheck.StatusUpdateAvailable || hits.Load() != 1 {
		t.Fatalf("MNEMOS_UPDATE_CHECK=on should override file; got %+v, hits=%d", res2, hits.Load())
	}
}

// Guard: release checking must NEVER be wired into query, serve, mcp, hooks, or
// any library package — only `mnemos version` and `mnemos doctor` may import it.
func TestUpdateCheck_OnlyUsedByVersionAndDoctor(t *testing.T) {
	allowed := map[string]bool{
		"cmd/mnemos/version.go": true,
		"cmd/mnemos/doctor.go":  true,
	}
	const targetImport = `"go.klarlabs.de/mnemos/internal/updatecheck"`
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "vendor", "testdata", "docs-site", "benchmarks":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			if imp.Path.Value == targetImport {
				rel, _ := filepath.Rel(root, path)
				rel = filepath.ToSlash(rel)
				if !allowed[rel] {
					t.Errorf("%s imports %s: release checking is allowed only in version and doctor", rel, targetImport)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestVersionAndDoctorSubcommands_EndToEndNonInteractive(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home, coverDir := t.TempDir(), t.TempDir()
	run := func(args ...string) (string, string, error) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = home
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + home,
			"USERPROFILE=" + home,
			"USERPROFILE=" + home,
			"XDG_DATA_HOME=" + filepath.Join(home, "xdg"),
			"MNEMOS_DB_URL=memory://doctor-e2e",
			"MNEMOS_LLM_PROVIDER=none",
			"MNEMOS_EMBED_PROVIDER=none",
			"MNEMOS_JWT_SECRET=" + strings.Repeat("ab", 32),
			runCommandEnv + "=1",
			// Built with -cover, the command warns on stderr without a place for its data.
			"GOCOVERDIR=" + coverDir,
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}

	// `mnemos version` and `mnemos --version` produce identical plain output and no stderr.
	for _, args := range [][]string{{"version"}, {"--version"}} {
		out, errOut, err := run(args...)
		if err != nil {
			t.Fatalf("mnemos %v failed: %v\nstderr=%s", args, err, errOut)
		}
		if !strings.HasPrefix(out, "mnemos ") {
			t.Errorf("mnemos %v stdout = %q, want prefix \"mnemos \"", args, out)
		}
		if errOut != "" {
			t.Errorf("mnemos %v stderr = %q, want empty without terminal", args, errOut)
		}
	}

	// `mnemos version --json` and `mnemos --version --json` report status=not_checked.
	for _, args := range [][]string{{"version", "--json"}, {"--version", "--json"}} {
		out, errOut, err := run(args...)
		if err != nil {
			t.Fatalf("mnemos %v failed: %v\nstderr=%s", args, err, errOut)
		}
		if errOut != "" {
			t.Errorf("mnemos %v stderr = %q, want empty", args, errOut)
		}
		var rep versionReport
		if err := json.Unmarshal([]byte(out), &rep); err != nil {
			t.Fatalf("mnemos %v invalid JSON: %v\n%s", args, err, out)
		}
		if rep.Update.Status != updatecheck.StatusNotChecked {
			t.Errorf("mnemos %v update.status = %q, want %q", args, rep.Update.Status, updatecheck.StatusNotChecked)
		}
	}

	// `mnemos doctor --json` includes update.status=not_checked without terminal.
	out, errOut, err := run("doctor", "--json")
	if err != nil {
		t.Fatalf("mnemos doctor --json failed: %v\nstderr=%s", err, errOut)
	}
	if errOut != "" {
		t.Errorf("mnemos doctor --json stderr = %q, want empty", errOut)
	}
	var docRep doctorReport
	if err := json.Unmarshal([]byte(out), &docRep); err != nil {
		t.Fatalf("mnemos doctor --json invalid JSON: %v\n%s", err, out)
	}
	if docRep.Update.Status != updatecheck.StatusNotChecked {
		t.Errorf("mnemos doctor --json update.status = %q, want %q", docRep.Update.Status, updatecheck.StatusNotChecked)
	}

	// Unknown arg to `mnemos version` exits non-zero.
	if _, _, err := run("version", "--bogus"); err == nil {
		t.Error("mnemos version --bogus succeeded, want non-zero exit")
	}
}
