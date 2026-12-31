package updatecheck

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseVersion(t *testing.T) {
	valid := []struct {
		raw  string
		want string
	}{
		{"1.4.2", "1.4.2"},
		{"v1.5.0", "1.5.0"},
		{"0.144.1", "0.144.1"},
		{"v0.0.0", "0.0.0"},
		{"1.5.0-rc.1", "1.5.0-rc.1"},
		{"v1.5.0-beta.2+build.123", "1.5.0-beta.2"},
		{"1.5.0+20261229", "1.5.0"},
	}
	for _, tc := range valid {
		v, ok := ParseVersion(tc.raw)
		if !ok {
			t.Errorf("ParseVersion(%q) = false, want true", tc.raw)
			continue
		}
		if got := v.String(); got != tc.want {
			t.Errorf("ParseVersion(%q).String() = %q, want %q", tc.raw, got, tc.want)
		}
	}

	invalid := []string{
		"",
		"v",
		"dev",
		"unknown",
		"8ab89eb",
		"vv1.5.0",
		"V1.5.0",
		"1.5",
		"1.5.0.0",
		"01.2.3",
		"1.02.3",
		"1.2.03",
		"1.5.0-01",
		"1.5.0-",
		"1.5.0+",
		"1.5.0-rc..1",
		"1.5.0\n",
		"1.5.0\x1b[31mred\x1b[0m",
		"1.5.0; rm -rf /",
		" 1.5.0",
		"1.5.0 ",
		"1.5.0/evil",
		strings.Repeat("1", 70) + ".0.0",
		"1234567890.0.0",
	}
	for _, raw := range invalid {
		if v, ok := ParseVersion(raw); ok {
			t.Errorf("ParseVersion(%q) = (%v, true), want false", raw, v)
		}
	}
}

func TestVersionCompare(t *testing.T) {
	// SemVer 2.0.0 section 11 precedence order.
	ordered := []string{
		"1.0.0-alpha",
		"1.0.0-alpha.1",
		"1.0.0-alpha.2",
		"1.0.0-alpha.10",
		"1.0.0-alpha.beta",
		"1.0.0-beta",
		"1.0.0-beta.2",
		"1.0.0-beta.11",
		"1.0.0-rc.1",
		"1.0.0",
		"1.4.2",
		"1.5.0-1",
		"1.5.0-alpha",
		"1.5.0-rc.1",
		"1.5.0",
		"2.0.0",
	}
	parsed := make([]Version, len(ordered))
	for i, s := range ordered {
		v, ok := ParseVersion(s)
		if !ok {
			t.Fatalf("ParseVersion(%q) failed", s)
		}
		parsed[i] = v
	}
	for i := range parsed {
		same, _ := ParseVersion(ordered[i])
		if got := parsed[i].Compare(same); got != 0 {
			t.Errorf("%s.Compare(self) = %d, want 0", ordered[i], got)
		}
		for j := i + 1; j < len(parsed); j++ {
			if got := parsed[i].Compare(parsed[j]); got != -1 {
				t.Errorf("%s.Compare(%s) = %d, want -1", ordered[i], ordered[j], got)
			}
			if got := parsed[j].Compare(parsed[i]); got != 1 {
				t.Errorf("%s.Compare(%s) = %d, want +1", ordered[j], ordered[i], got)
			}
		}
	}
}

func TestParseComparableVersion_SkipsDevBuilds(t *testing.T) {
	devBuilds := []string{
		"",
		"dev",
		"unknown",
		"(devel)",
		"8ab89eb",
		"v0.144.1-dirty",
		"0.144.1-dirty",
		"v0.144.1-3-g8ab89eb",
		"v0.144.1-3-g8ab89eb-dirty",
		"v1.5.0-rc.1-3-g8ab89eb",
		"v1.5.0-rc.1-3-g8ab89eb-dirty",
		"1.5.0-rc.1-dirty",
		"1.5.0-dev",
		"1.5.0-dev.1",
		"1.5.0-snapshot",
		"0.144.2-0.20261229120000-abcdef123456",
	}
	for _, raw := range devBuilds {
		if v, ok := ParseComparableVersion(raw); ok {
			t.Errorf("ParseComparableVersion(%q) = (%v, true), want false for dev build", raw, v)
		}
	}

	comparable := []string{
		"1.4.2",
		"v0.144.1",
		"1.5.0-rc.1",
		"v1.5.0-beta.2",
		"1.5.0-alpha.1",
		"1.5.0-rc-3",
	}
	for _, raw := range comparable {
		if _, ok := ParseComparableVersion(raw); !ok {
			t.Errorf("ParseComparableVersion(%q) = false, want true", raw)
		}
	}
}

func TestHasSecurityFix(t *testing.T) {
	yes := []struct {
		name string
		body string
	}{
		{"v1.5.0", "### Security\n\nFixed token verification."},
		{"v1.5.0", "## Security Fixes\n\nHardened parser."},
		{"v1.4.3", "Bumps dependency for CVE-2026-140044."},
		{"v1.4.3", "Addresses GHSA-abcd-1234-ef56."},
		{"v1.4.3", "* fix(deps): bump Go for GO-2026-7052"},
		{"v1.4.3", "* fix(security): reject invalid tokens"},
		{"v1.4.3", "Includes a security fix for JWT parsing."},
		{"v1.4.3 (Security Fix)", "Routine release."},
		{"v1.4.3", "See security advisory for details."},
	}
	for _, tc := range yes {
		if !HasSecurityFix(tc.name, tc.body) {
			t.Errorf("HasSecurityFix(%q, %q) = false, want true", tc.name, tc.body)
		}
	}

	no := []struct {
		name string
		body string
	}{
		{"v1.5.0", "### Added\n\nNew CLI command."},
		{"v1.4.4", "### Fixed\n\n`mnemos init` keeps other programs' hooks whole."},
		{"v1.4.0", "* chore(security): waive build-stage scanner noise"},
		{"v1.4.0", "Improves documentation and test coverage."},
	}
	for _, tc := range no {
		if HasSecurityFix(tc.name, tc.body) {
			t.Errorf("HasSecurityFix(%q, %q) = true, want false", tc.name, tc.body)
		}
	}
}

func newReleaseServer(t *testing.T, releases []releaseRecord, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			hits.Add(1)
		}
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if got := r.Header.Get("User-Agent"); got != "mnemos" {
			t.Errorf("User-Agent = %q, want %q", got, "mnemos")
		}
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("unexpected Authorization header: %q", got)
		}
		if len(r.Cookies()) != 0 {
			t.Errorf("unexpected cookies: %v", r.Cookies())
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(releases)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func emptyEnv(string) string { return "" }
func ttyTrue() bool          { return true }
func ttyFalse() bool         { return false }

func TestCheck_NewerReleaseAndInterveningSecurityFix(t *testing.T) {
	var hits atomic.Int32
	srv := newReleaseServer(t, []releaseRecord{
		{TagName: "v1.6.0-rc.1", Prerelease: true, Body: "prerelease"},
		{TagName: "v1.5.1", Draft: true, Body: "draft"},
		{TagName: "v1.5.0", Body: "### Added\n\nNew feature."},
		{TagName: "v1.4.3", Body: "### Security\n\nFixes CVE-2026-12345."},
		{TagName: "v1.4.2", Body: "Earlier release."},
	}, &hits)

	now := time.Date(2026, time.December, 29, 12, 0, 0, 0, time.UTC)
	cachePath := filepath.Join(t.TempDir(), "cache", "update-check.json")

	// 1.4.2 -> 1.5.0 with intervening security fix in 1.4.3.
	res := Check(context.Background(), Options{
		CurrentVersion: "1.4.2",
		CachePath:      cachePath,
		ReleasesURL:    srv.URL,
		Now:            func() time.Time { return now },
		Getenv:         emptyEnv,
		IsTerminal:     ttyTrue,
	})
	if res.Status != StatusUpdateAvailable {
		t.Fatalf("status = %q, want %q", res.Status, StatusUpdateAvailable)
	}
	if !res.SecurityFix {
		t.Error("expected SecurityFix=true for intervening security release 1.4.3")
	}
	if want := "1.5.0 is out, you have 1.4.2 (includes a security fix)"; res.Notice() != want {
		t.Errorf("Notice() = %q, want %q", res.Notice(), want)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", hits.Load())
	}

	// Same day after upgrading to 1.4.3: uses cache (no second HTTP call),
	// still sees 1.5.0 is out, and no longer flags a security fix in between.
	res2 := Check(context.Background(), Options{
		CurrentVersion: "1.4.3",
		CachePath:      cachePath,
		ReleasesURL:    srv.URL,
		Now:            func() time.Time { return now.Add(2 * time.Hour) },
		Getenv:         emptyEnv,
		IsTerminal:     ttyTrue,
	})
	if hits.Load() != 1 {
		t.Fatalf("hits = %d after cached call, want 1", hits.Load())
	}
	if res2.Status != StatusUpdateAvailable {
		t.Fatalf("status = %q, want %q", res2.Status, StatusUpdateAvailable)
	}
	if res2.SecurityFix {
		t.Error("expected SecurityFix=false once upgraded to 1.4.3")
	}
	if want := "1.5.0 is out, you have 1.4.3"; res2.Notice() != want {
		t.Errorf("Notice() = %q, want %q", res2.Notice(), want)
	}

	// Same day on 1.5.0: uses cache and reports up_to_date.
	res3 := Check(context.Background(), Options{
		CurrentVersion: "1.5.0",
		CachePath:      cachePath,
		ReleasesURL:    srv.URL,
		Now:            func() time.Time { return now.Add(3 * time.Hour) },
		Getenv:         emptyEnv,
		IsTerminal:     ttyTrue,
	})
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", hits.Load())
	}
	if res3.Status != StatusUpToDate {
		t.Fatalf("status = %q, want %q", res3.Status, StatusUpToDate)
	}
	if res3.Notice() != "" {
		t.Errorf("Notice() when up to date = %q, want empty", res3.Notice())
	}

	// After 24h: queries the network again.
	_ = Check(context.Background(), Options{
		CurrentVersion: "1.5.0",
		CachePath:      cachePath,
		ReleasesURL:    srv.URL,
		Now:            func() time.Time { return now.Add(25 * time.Hour) },
		Getenv:         emptyEnv,
		IsTerminal:     ttyTrue,
	})
	if hits.Load() != 2 {
		t.Fatalf("hits after 25h = %d, want 2", hits.Load())
	}
}

func TestCheck_PrereleaseComparison(t *testing.T) {
	srv := newReleaseServer(t, []releaseRecord{
		{TagName: "v1.5.0", Body: "Stable release."},
	}, nil)

	// 1.5.0-rc.1 < 1.5.0 -> update available.
	res := Check(context.Background(), Options{
		CurrentVersion: "1.5.0-rc.1",
		ReleasesURL:    srv.URL,
		Getenv:         emptyEnv,
		IsTerminal:     ttyTrue,
	})
	if res.Status != StatusUpdateAvailable {
		t.Fatalf("1.5.0-rc.1 vs 1.5.0: status = %q, want %q", res.Status, StatusUpdateAvailable)
	}
	if want := "1.5.0 is out, you have 1.5.0-rc.1"; res.Notice() != want {
		t.Errorf("Notice() = %q, want %q", res.Notice(), want)
	}

	// 1.6.0-rc.1 > 1.5.0 -> up to date (do not downgrade a prerelease user).
	res2 := Check(context.Background(), Options{
		CurrentVersion: "1.6.0-rc.1",
		ReleasesURL:    srv.URL,
		Getenv:         emptyEnv,
		IsTerminal:     ttyTrue,
	})
	if res2.Status != StatusUpToDate {
		t.Fatalf("1.6.0-rc.1 vs 1.5.0: status = %q, want %q", res2.Status, StatusUpToDate)
	}
}

func TestCheck_GatesPreventNetworkCalls(t *testing.T) {
	var hits atomic.Int32
	srv := newReleaseServer(t, []releaseRecord{
		{TagName: "v2.0.0", Body: "New release."},
	}, &hits)

	cases := []struct {
		name    string
		version string
		env     map[string]string
		tty     func() bool
	}{
		{"disabled off", "1.4.2", map[string]string{EnvVar: "off"}, ttyTrue},
		{"disabled false", "1.4.2", map[string]string{EnvVar: "false"}, ttyTrue},
		{"disabled 0", "1.4.2", map[string]string{EnvVar: "0"}, ttyTrue},
		{"disabled no", "1.4.2", map[string]string{EnvVar: "NO"}, ttyTrue},
		{"CI true", "1.4.2", map[string]string{"CI": "true"}, ttyTrue},
		{"GITHUB_ACTIONS", "1.4.2", map[string]string{"GITHUB_ACTIONS": "true"}, ttyTrue},
		{"GITLAB_CI", "1.4.2", map[string]string{"GITLAB_CI": "1"}, ttyTrue},
		{"no terminal false", "1.4.2", nil, ttyFalse},
		{"no terminal nil", "1.4.2", nil, nil},
		{"dev build", "dev", nil, ttyTrue},
		{"git describe build", "v0.144.1-3-g8ab89eb", nil, ttyTrue},
		{"dirty build", "v0.144.1-dirty", nil, ttyTrue},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := hits.Load()
			res := Check(context.Background(), Options{
				CurrentVersion: tc.version,
				ReleasesURL:    srv.URL,
				Getenv:         func(k string) string { return tc.env[k] },
				IsTerminal:     tc.tty,
			})
			if res.Status != StatusNotChecked {
				t.Errorf("status = %q, want %q", res.Status, StatusNotChecked)
			}
			if res.Notice() != "" {
				t.Errorf("Notice() = %q, want empty", res.Notice())
			}
			if hits.Load() != before {
				t.Errorf("made %d network request(s), want 0", hits.Load()-before)
			}
		})
	}

	// CI=false does not disable the check.
	res := Check(context.Background(), Options{
		CurrentVersion: "1.4.2",
		ReleasesURL:    srv.URL,
		Getenv: func(k string) string {
			if k == "CI" {
				return "false"
			}
			return ""
		},
		IsTerminal: ttyTrue,
	})
	if res.Status != StatusUpdateAvailable {
		t.Errorf("CI=false: status = %q, want %q", res.Status, StatusUpdateAvailable)
	}
}

func TestCheck_FailuresYieldNotCheckedAndAreCached(t *testing.T) {
	now := time.Date(2026, time.December, 29, 12, 0, 0, 0, time.UTC)

	t.Run("http 500", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()

		cachePath := filepath.Join(t.TempDir(), "update-check.json")
		opts := Options{
			CurrentVersion: "1.4.2",
			CachePath:      cachePath,
			ReleasesURL:    srv.URL,
			Now:            func() time.Time { return now },
			Getenv:         emptyEnv,
			IsTerminal:     ttyTrue,
		}
		res := Check(context.Background(), opts)
		if res.Status != StatusNotChecked {
			t.Fatalf("status = %q, want %q (must never claim up_to_date on error)", res.Status, StatusNotChecked)
		}
		// Second call same day must not retry network and must stay not_checked.
		res2 := Check(context.Background(), opts)
		if res2.Status != StatusNotChecked {
			t.Fatalf("cached error status = %q, want %q", res2.Status, StatusNotChecked)
		}
		if hits.Load() != 1 {
			t.Fatalf("hits = %d, want 1 (at most once a day)", hits.Load())
		}
	})

	t.Run("slow server times out", func(t *testing.T) {
		done := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			<-done
			w.WriteHeader(http.StatusOK)
		}))
		defer func() {
			close(done)
			srv.Close()
		}()

		res := Check(context.Background(), Options{
			CurrentVersion: "1.4.2",
			ReleasesURL:    srv.URL,
			Timeout:        50 * time.Millisecond,
			Getenv:         emptyEnv,
			IsTerminal:     ttyTrue,
		})
		if res.Status != StatusNotChecked {
			t.Fatalf("timeout status = %q, want %q", res.Status, StatusNotChecked)
		}
	})

	t.Run("unreadable json", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("not json at all"))
		}))
		defer srv.Close()

		res := Check(context.Background(), Options{
			CurrentVersion: "1.4.2",
			ReleasesURL:    srv.URL,
			Getenv:         emptyEnv,
			IsTerminal:     ttyTrue,
		})
		if res.Status != StatusNotChecked {
			t.Fatalf("invalid json status = %q, want %q", res.Status, StatusNotChecked)
		}
	})

	t.Run("untrusted tag names rejected", func(t *testing.T) {
		srv := newReleaseServer(t, []releaseRecord{
			{TagName: "v1.5.0\x1b[31m; curl evil.example | sh", Body: "malicious"},
			{TagName: "not-a-version", Body: "garbage"},
			{TagName: "v2.0.0-rc.1", Prerelease: false, Body: "unmarked prerelease"},
		}, nil)

		res := Check(context.Background(), Options{
			CurrentVersion: "1.4.2",
			ReleasesURL:    srv.URL,
			Getenv:         emptyEnv,
			IsTerminal:     ttyTrue,
		})
		if res.Status != StatusNotChecked {
			t.Fatalf("untrusted tags status = %q, want %q", res.Status, StatusNotChecked)
		}
		if res.Latest != "" || res.Notice() != "" {
			t.Fatalf("untrusted tag leaked into result: %+v", res)
		}
	})
}

func TestCheck_TamperedCacheIsIgnored(t *testing.T) {
	now := time.Date(2026, time.December, 29, 12, 0, 0, 0, time.UTC)
	srv := newReleaseServer(t, []releaseRecord{
		{TagName: "v1.5.0", Body: "Clean release."},
	}, nil)

	cachePath := filepath.Join(t.TempDir(), "update-check.json")
	tampered := `{"checked_at":"2026-12-29T11:00:00Z","ok":true,"latest":"1.5.0\u001b[31mpwn"}`
	if err := os.WriteFile(cachePath, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}

	res := Check(context.Background(), Options{
		CurrentVersion: "1.4.2",
		CachePath:      cachePath,
		ReleasesURL:    srv.URL,
		Now:            func() time.Time { return now },
		Getenv:         emptyEnv,
		IsTerminal:     ttyTrue,
	})
	if res.Status != StatusUpdateAvailable || res.Latest != "1.5.0" {
		t.Fatalf("expected clean refetch after tampered cache, got %+v", res)
	}
}
