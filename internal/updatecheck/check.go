package updatecheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"go.klarlabs.de/mnemos/internal/clock"
)

const (
	// EnvVar is the single environment variable that disables the release check.
	// Setting it (or `update_check` in mnemos.yaml) to off, false, 0, or no
	// switches the check off.
	EnvVar = "MNEMOS_UPDATE_CHECK"

	// DefaultReleasesURL is the public GitHub releases endpoint for Mnemos.
	// Fetching recent releases in one unauthenticated GET lets Mnemos see both
	// the newest release and whether any release in between fixed a security issue.
	// 100 is the most that GitHub returns at once.
	DefaultReleasesURL = "https://api.github.com/repos/klarlabs-studio/mnemos/releases?per_page=100"

	// DefaultCheckInterval bounds network queries to at most once a day.
	DefaultCheckInterval = 24 * time.Hour

	// DefaultTimeout bounds how long a release check may wait on the network.
	DefaultTimeout = 2 * time.Second

	// userAgent is constant and contains no version, OS, architecture, user,
	// machine or project data. GitHub's REST API requires a User-Agent header.
	userAgent = "mnemos"

	// maxResponseBytes caps the release feed response read into memory.
	maxResponseBytes = 4 << 20

	// maxCacheBytes caps the local cache file read into memory.
	maxCacheBytes = 64 << 10

	// maxFutureClockSkew guards against a cached timestamp in the future
	// freezing checks indefinitely.
	maxFutureClockSkew = time.Minute
)

// Status describes the outcome of a release check.
type Status string

const (
	// StatusUpdateAvailable means a check succeeded and a newer stable release exists.
	StatusUpdateAvailable Status = "update_available"
	// StatusUpToDate means a check succeeded and the running version is current.
	StatusUpToDate Status = "up_to_date"
	// StatusNotChecked means no check succeeded (disabled, CI, no terminal,
	// development build, offline, timeout, or unreadable response).
	StatusNotChecked Status = "not_checked"
)

// Result is the structured outcome of checking for a newer release.
type Result struct {
	Status      Status     `json:"status"`
	Current     string     `json:"current,omitempty"`
	Latest      string     `json:"latest,omitempty"`
	SecurityFix bool       `json:"security_fix,omitempty"`
	CheckedAt   *time.Time `json:"checked_at,omitempty"`
}

// Notice returns the single stderr line to show when a newer release exists,
// or "" otherwise.
func (r Result) Notice() string {
	if r.Status != StatusUpdateAvailable || r.Latest == "" || r.Current == "" {
		return ""
	}
	if r.SecurityFix {
		return fmt.Sprintf("%s is out, you have %s (includes a security fix)", r.Latest, r.Current)
	}
	return fmt.Sprintf("%s is out, you have %s", r.Latest, r.Current)
}

// Options configures a release check.
type Options struct {
	// CurrentVersion is the running binary's version string.
	CurrentVersion string
	// CachePath is the local JSON file where the daily check answer is kept.
	// If empty, results are not read from or written to disk.
	CachePath string
	// ReleasesURL overrides DefaultReleasesURL (intended for tests).
	ReleasesURL string
	// HTTPClient overrides the default HTTP client (intended for tests).
	HTTPClient *http.Client
	// CheckInterval overrides DefaultCheckInterval (24h).
	CheckInterval time.Duration
	// Timeout overrides DefaultTimeout (2s).
	Timeout time.Duration
	// Now overrides the clock (defaults to clock.Now).
	Now func() time.Time
	// Getenv overrides os.Getenv (defaults to os.Getenv).
	Getenv func(string) string
	// IsTerminal reports whether the command is attached to an interactive
	// terminal. When nil, Check treats the environment as non-interactive
	// (fail-closed) and does not query the network.
	IsTerminal func() bool
}

type cacheEntry struct {
	CheckedAt         time.Time `json:"checked_at"`
	OK                bool      `json:"ok"`
	Latest            string    `json:"latest,omitempty"`
	LatestSecurityFix string    `json:"latest_security_fix,omitempty"`
}

type releaseRecord struct {
	TagName    string `json:"tag_name"`
	Name       string `json:"name"`
	Body       string `json:"body"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
}

var (
	reSecurityHeading = regexp.MustCompile(`(?im)^#{1,6}\s+security(?:\b|\s|$)`)
	reSecurityID      = regexp.MustCompile(`(?i)\b(?:CVE-\d{4}-\d{4,}|GHSA-[0-9a-z]{4}-[0-9a-z]{4}-[0-9a-z]{4}|GO-\d{4}-\d{4,})\b`)
	reSecurityPhrase  = regexp.MustCompile(`(?i)\bfix\(security\)|\bsecurity\s+fix(?:es)?\b|\bsecurity\s+advisory\b`)
)

// Enabled reports whether release checking is turned on. It defaults to on;
// setting MNEMOS_UPDATE_CHECK (or `update_check` in mnemos.yaml) to off,
// false, 0, or no turns it off.
func Enabled(getenv func(string) string) bool {
	if getenv == nil {
		getenv = os.Getenv
	}
	switch strings.ToLower(strings.TrimSpace(getenv(EnvVar))) {
	case "off", "false", "0", "no":
		return false
	default:
		return true
	}
}

// InCI reports whether standard CI environment variables indicate a
// continuous-integration environment.
func InCI(getenv func(string) string) bool {
	if getenv == nil {
		getenv = os.Getenv
	}
	for _, key := range []string{"CI", "CONTINUOUS_INTEGRATION"} {
		v := strings.ToLower(strings.TrimSpace(getenv(key)))
		if v != "" && v != "0" && v != "false" {
			return true
		}
	}
	for _, key := range []string{
		"GITHUB_ACTIONS",
		"GITLAB_CI",
		"CIRCLECI",
		"TRAVIS",
		"BUILDKITE",
		"JENKINS_URL",
		"TF_BUILD",
		"TEAMCITY_VERSION",
		"BITBUCKET_BUILD_NUMBER",
	} {
		if strings.TrimSpace(getenv(key)) != "" {
			return true
		}
	}
	return false
}

// HasSecurityFix reports whether a release title or notes indicate a security
// fix (a Security heading, a CVE/GHSA/GO vulnerability identifier, or an
// explicit security-fix marker).
func HasSecurityFix(name, body string) bool {
	text := name + "\n" + body
	return reSecurityHeading.MatchString(text) ||
		reSecurityID.MatchString(text) ||
		reSecurityPhrase.MatchString(text)
}

// Check determines whether a newer stable Mnemos release exists.
//
// It returns StatusNotChecked without touching the network when disabled, in
// CI, without a terminal, or on a development build. Otherwise it consults the
// local daily cache first and queries the public release feed at most once per
// CheckInterval. Any network, timeout, HTTP, or parsing failure yields
// StatusNotChecked — never StatusUpToDate.
func Check(ctx context.Context, opts Options) Result {
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if !Enabled(getenv) || InCI(getenv) {
		return Result{Status: StatusNotChecked}
	}
	if opts.IsTerminal == nil || !opts.IsTerminal() {
		return Result{Status: StatusNotChecked}
	}
	current, ok := ParseComparableVersion(opts.CurrentVersion)
	if !ok {
		return Result{Status: StatusNotChecked}
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = clock.Now
	}
	now := nowFn().UTC()

	interval := opts.CheckInterval
	if interval <= 0 {
		interval = DefaultCheckInterval
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	releasesURL := opts.ReleasesURL
	if releasesURL == "" {
		releasesURL = DefaultReleasesURL
	}

	if opts.CachePath != "" {
		if entry, valid := loadCache(opts.CachePath); valid && isFresh(entry.CheckedAt, now, interval) {
			if !entry.OK {
				return Result{Status: StatusNotChecked}
			}
			latest, ok := ParseStableVersion(entry.Latest)
			if ok {
				var latestSec *Version
				if entry.LatestSecurityFix != "" {
					if sv, svOK := ParseStableVersion(entry.LatestSecurityFix); svOK {
						latestSec = &sv
					}
				}
				return evaluate(current, latest, latestSec, entry.CheckedAt)
			}
		}
	}

	latest, latestSec, ok := fetchLatest(ctx, opts.HTTPClient, releasesURL, timeout)
	if !ok {
		if opts.CachePath != "" {
			saveCache(opts.CachePath, cacheEntry{
				CheckedAt: now,
				OK:        false,
			})
		}
		return Result{Status: StatusNotChecked}
	}

	secStr := ""
	if latestSec != nil {
		secStr = latestSec.String()
	}
	if opts.CachePath != "" {
		saveCache(opts.CachePath, cacheEntry{
			CheckedAt:         now,
			OK:                true,
			Latest:            latest.String(),
			LatestSecurityFix: secStr,
		})
	}
	return evaluate(current, latest, latestSec, now)
}

func isFresh(checkedAt, now time.Time, interval time.Duration) bool {
	if checkedAt.IsZero() {
		return false
	}
	if checkedAt.After(now.Add(maxFutureClockSkew)) {
		return false
	}
	return now.Sub(checkedAt) < interval
}

func evaluate(current, latest Version, latestSec *Version, checkedAt time.Time) Result {
	ts := checkedAt.UTC()
	if latest.Compare(current) > 0 {
		secFix := latestSec != nil && latestSec.Compare(current) > 0
		return Result{
			Status:      StatusUpdateAvailable,
			Current:     current.String(),
			Latest:      latest.String(),
			SecurityFix: secFix,
			CheckedAt:   &ts,
		}
	}
	return Result{
		Status:    StatusUpToDate,
		Current:   current.String(),
		Latest:    latest.String(),
		CheckedAt: &ts,
	}
}

func fetchLatest(ctx context.Context, client *http.Client, releasesURL string, timeout time.Duration) (Version, *Version, bool) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, releasesURL, nil)
	if err != nil {
		return Version{}, nil, false
	}
	setMinimalHeaders(req)

	if client == nil {
		client = &http.Client{
			Timeout: timeout,
			CheckRedirect: func(r *http.Request, via []*http.Request) error {
				if len(via) >= 3 {
					return errors.New("too many redirects")
				}
				if len(via) > 0 && via[0].URL.Scheme == "https" && r.URL.Scheme != "https" {
					return errors.New("refused redirect from https to non-https")
				}
				r.Header = make(http.Header)
				setMinimalHeaders(r)
				return nil
			},
		}
	}

	resp, err := client.Do(req)
	if err != nil {
		return Version{}, nil, false
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return Version{}, nil, false
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(body) > maxResponseBytes {
		return Version{}, nil, false
	}

	var releases []releaseRecord
	if err := json.Unmarshal(body, &releases); err != nil {
		return Version{}, nil, false
	}

	var (
		hasLatest bool
		latest    Version
		latestSec *Version
	)
	for _, r := range releases {
		if r.Draft || r.Prerelease {
			continue
		}
		v, ok := ParseStableVersion(r.TagName)
		if !ok {
			continue
		}
		if !hasLatest || v.Compare(latest) > 0 {
			latest = v
			hasLatest = true
		}
		if HasSecurityFix(r.Name, r.Body) {
			if latestSec == nil || v.Compare(*latestSec) > 0 {
				vc := v
				latestSec = &vc
			}
		}
	}
	if !hasLatest {
		return Version{}, nil, false
	}
	return latest, latestSec, true
}

func setMinimalHeaders(req *http.Request) {
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/vnd.github+json")
}

func loadCache(path string) (cacheEntry, bool) {
	info, err := os.Lstat(path)
	if err != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Size() > maxCacheBytes {
		return cacheEntry{}, false
	}
	data, err := os.ReadFile(path) //nolint:gosec // local update-check cache under user data dir
	if err != nil {
		return cacheEntry{}, false
	}
	var entry cacheEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return cacheEntry{}, false
	}
	if entry.CheckedAt.IsZero() {
		return cacheEntry{}, false
	}
	if entry.OK {
		latest, ok := ParseStableVersion(entry.Latest)
		if !ok {
			return cacheEntry{}, false
		}
		entry.Latest = latest.String()
		if entry.LatestSecurityFix != "" {
			sec, ok := ParseStableVersion(entry.LatestSecurityFix)
			if !ok {
				return cacheEntry{}, false
			}
			entry.LatestSecurityFix = sec.String()
		}
	}
	return entry, true
}

func saveCache(path string, entry cacheEntry) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".update-check-*.tmp")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
	}
}
