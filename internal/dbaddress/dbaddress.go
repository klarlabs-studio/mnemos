// Package dbaddress reads the part of a database address that names a file of
// Windows. The stores and the gate for a project's address both read it here, so
// that they cannot differ.
package dbaddress

import (
	"regexp"
	"strings"
)

var (
	// A drive and a separator, right behind the two slashes.
	drive            = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
	slashBeforeDrive = regexp.MustCompile(`^/[A-Za-z]:`)
)

// File reads rest, what follows "sqlite://" or "libsql://", as the path of a
// drive or a share on a system of kind goos, with the options behind it. Such a
// path is no URL: nothing in it is decoded, and only "?" ends it. ok is false
// for everything else, which is read as before.
func File(goos, rest string) (path, query string, ok bool) {
	share := strings.HasPrefix(rest, `\\`) &&
		!strings.HasPrefix(rest, `\\?\`) && !strings.HasPrefix(rest, `\\.\`)
	if goos != "windows" || !share && !drive.MatchString(rest) {
		return "", "", false
	}
	path, query, _ = strings.Cut(rest, "?")
	return path, query, true
}

// Opened is the path a system of kind goos opens for the path of an address: on
// Windows a slash before a drive is dropped.
func Opened(goos, path string) string {
	if goos == "windows" && slashBeforeDrive.MatchString(path) {
		return path[1:]
	}
	return path
}
