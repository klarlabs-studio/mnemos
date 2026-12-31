// Package updatecheck checks the public Mnemos release feed for a newer
// version, caches the outcome locally for a day, and tells the operator
// whether an intervening release contains a security fix.
//
// It only reports: it never downloads or installs anything, sends nothing
// about the user, machine or project, and treats the network response as
// untrusted so only strictly validated Semantic Versioning 2.0.0 release
// numbers are ever shown.
package updatecheck

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	// maxVersionLen bounds raw version strings before parsing so malformed
	// network inputs are rejected cheaply.
	maxVersionLen = 64
	// maxCoreDigits caps each MAJOR/MINOR/PATCH component to 9 ASCII digits
	// (fits comfortably in a signed 32-bit int without overflow).
	maxCoreDigits = 9
)

// Version is a parsed Semantic Versioning 2.0.0 release number.
type Version struct {
	Major           int
	Minor           int
	Patch           int
	Prerelease      string
	prereleaseParts []string
}

// ParseVersion parses a strict Semantic Versioning 2.0.0 string with an
// optional single leading "v". Build metadata (+...) is validated and ignored
// per SemVer 2.0.0 section 10. Any control character, whitespace, non-ASCII
// byte, leading zero on a numeric component, or oversized string is rejected.
func ParseVersion(raw string) (Version, bool) {
	if raw == "" || len(raw) > maxVersionLen {
		return Version{}, false
	}
	s := raw
	if s[0] == 'v' {
		s = s[1:]
		if s == "" {
			return Version{}, false
		}
	}
	for i := 0; i < len(s); i++ {
		if !isSemverChar(s[i]) {
			return Version{}, false
		}
	}

	// Optional +build metadata: validate syntax, discard value.
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		build := s[idx+1:]
		if !validBuildMetadata(build) {
			return Version{}, false
		}
		s = s[:idx]
	}

	// Optional -prerelease suffix.
	var pre string
	var preParts []string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		parts, ok := parsePrerelease(pre)
		if !ok {
			return Version{}, false
		}
		preParts = parts
		s = s[:idx]
	}

	// Core MAJOR.MINOR.PATCH.
	core := strings.Split(s, ".")
	if len(core) != 3 {
		return Version{}, false
	}
	major, ok1 := parseCoreNumber(core[0])
	minor, ok2 := parseCoreNumber(core[1])
	patch, ok3 := parseCoreNumber(core[2])
	if !ok1 || !ok2 || !ok3 {
		return Version{}, false
	}

	return Version{
		Major:           major,
		Minor:           minor,
		Patch:           patch,
		Prerelease:      pre,
		prereleaseParts: preParts,
	}, true
}

// ParseStableVersion parses raw as a strict SemVer 2.0.0 release with no
// prerelease suffix.
func ParseStableVersion(raw string) (Version, bool) {
	v, ok := ParseVersion(raw)
	if !ok || v.IsPrerelease() {
		return Version{}, false
	}
	return v, true
}

// ParseComparableVersion parses raw as a release or prerelease version that
// can meaningfully be compared against published releases. Development builds
// (such as "dev", raw commit hashes, git-describe snapshots, and "-dirty"
// builds) return false so they are not compared at all.
func ParseComparableVersion(raw string) (Version, bool) {
	v, ok := ParseVersion(raw)
	if !ok || v.IsDev() {
		return Version{}, false
	}
	return v, true
}

// IsPrerelease reports whether v has a prerelease suffix.
func (v Version) IsPrerelease() bool {
	return len(v.prereleaseParts) > 0
}

// IsDev reports whether v looks like a local development, dirty, git-describe,
// or Go pseudo-version build rather than a published release or prerelease.
func (v Version) IsDev() bool {
	if !v.IsPrerelease() {
		return false
	}
	if isGitDescribePrerelease(v.Prerelease) {
		return true
	}
	for _, part := range v.prereleaseParts {
		if isGoPseudoPart(part) {
			return true
		}
		for _, seg := range strings.Split(part, "-") {
			switch strings.ToLower(seg) {
			case "dev", "devel", "dirty", "snapshot", "nightly", "local", "canary", "head":
				return true
			}
		}
	}
	return false
}

// String formats v canonically from its validated integer and prerelease
// components, without a leading "v" or build metadata.
func (v Version) String() string {
	base := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	if len(v.prereleaseParts) == 0 {
		return base
	}
	return base + "-" + strings.Join(v.prereleaseParts, ".")
}

// Compare returns -1 if v < other, 0 if v == other, and +1 if v > other,
// following Semantic Versioning 2.0.0 section 11.
func (v Version) Compare(other Version) int {
	if c := cmpInt(v.Major, other.Major); c != 0 {
		return c
	}
	if c := cmpInt(v.Minor, other.Minor); c != 0 {
		return c
	}
	if c := cmpInt(v.Patch, other.Patch); c != 0 {
		return c
	}
	vPre := len(v.prereleaseParts) > 0
	oPre := len(other.prereleaseParts) > 0
	switch {
	case !vPre && !oPre:
		return 0
	case !vPre && oPre:
		return 1
	case vPre && !oPre:
		return -1
	}

	n := len(v.prereleaseParts)
	if len(other.prereleaseParts) < n {
		n = len(other.prereleaseParts)
	}
	for i := 0; i < n; i++ {
		if c := comparePrereleaseIdent(v.prereleaseParts[i], other.prereleaseParts[i]); c != 0 {
			return c
		}
	}
	return cmpInt(len(v.prereleaseParts), len(other.prereleaseParts))
}

func comparePrereleaseIdent(a, b string) int {
	aNum := isAllDigits(a)
	bNum := isAllDigits(b)
	switch {
	case aNum && bNum:
		if len(a) != len(b) {
			return cmpInt(len(a), len(b))
		}
		return strings.Compare(a, b)
	case aNum && !bNum:
		return -1
	case !aNum && bNum:
		return 1
	default:
		return strings.Compare(a, b)
	}
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

func isSemverChar(c byte) bool {
	return (c >= '0' && c <= '9') ||
		(c >= 'A' && c <= 'Z') ||
		(c >= 'a' && c <= 'z') ||
		c == '.' || c == '-' || c == '+'
}

func isIdentChar(c byte) bool {
	return (c >= '0' && c <= '9') ||
		(c >= 'A' && c <= 'Z') ||
		(c >= 'a' && c <= 'z') ||
		c == '-'
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isAllHex(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isDigit := c >= '0' && c <= '9'
		isLowerHex := c >= 'a' && c <= 'f'
		isUpperHex := c >= 'A' && c <= 'F'
		if !isDigit && !isLowerHex && !isUpperHex {
			return false
		}
	}
	return true
}

func parseCoreNumber(s string) (int, bool) {
	if len(s) == 0 || len(s) > maxCoreDigits || !isAllDigits(s) {
		return 0, false
	}
	if len(s) > 1 && s[0] == '0' {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func parsePrerelease(s string) ([]string, bool) {
	if s == "" {
		return nil, false
	}
	parts := strings.Split(s, ".")
	for _, p := range parts {
		if p == "" {
			return nil, false
		}
		for i := 0; i < len(p); i++ {
			if !isIdentChar(p[i]) {
				return nil, false
			}
		}
		if isAllDigits(p) && len(p) > 1 && p[0] == '0' {
			return nil, false
		}
	}
	return parts, true
}

func validBuildMetadata(s string) bool {
	if s == "" {
		return false
	}
	for _, p := range strings.Split(s, ".") {
		if p == "" {
			return false
		}
		for i := 0; i < len(p); i++ {
			if !isIdentChar(p[i]) {
				return false
			}
		}
	}
	return true
}

// isGitDescribePrerelease matches a prerelease that ends in "<commits>-g<hex>"
// (with optional "-dirty"), which `git describe --tags --dirty` appends when
// HEAD is ahead of a tag: "3-g8ab89eb" after v1.4.2, "rc.1-3-g8ab89eb" after
// v1.5.0-rc.1.
func isGitDescribePrerelease(pre string) bool {
	parts := strings.Split(strings.TrimSuffix(pre, "-dirty"), "-")
	if len(parts) < 2 {
		return false
	}
	count, hash := parts[len(parts)-2], parts[len(parts)-1]
	return isAllDigits(count) && len(hash) >= 5 && hash[0] == 'g' && isAllHex(hash[1:])
}

// isGoPseudoPart matches the "<14-digit-timestamp>-<12-hex-hash>" identifier
// in a Go module pseudo-version (e.g. 0.144.2-0.20261229120000-abcdef123456).
func isGoPseudoPart(part string) bool {
	dash := strings.IndexByte(part, '-')
	if dash != 14 {
		return false
	}
	ts := part[:dash]
	hash := part[dash+1:]
	return isAllDigits(ts) && len(hash) >= 12 && isAllHex(hash)
}
