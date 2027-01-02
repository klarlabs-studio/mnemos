package config

import (
	"regexp"
	"strings"
)

var (
	slashBeforeDrive = regexp.MustCompile(`^/[A-Za-z]:`)
	// Names Windows opens as a device, whatever folder or extension they carry.
	deviceName = regexp.MustCompile(`(?i)^(con|prn|aux|nul|conin\$|conout\$|(com|lpt)[0-9¹²³]) *(\.|$)`)
)

// asOpened is the path a system of kind goos opens for path: on Windows SQLite
// drops a slash that stands before a drive.
func asOpened(goos, path string) string {
	if goos == "windows" && slashBeforeDrive.MatchString(path) {
		return path[1:]
	}
	return path
}

// readPath reads path as a system of kind goos opens it: root is the drive or
// share it starts at, empty for a relative path, and parts are the names that
// follow. ok is false for everything this reading does not know, and for "..",
// whose meaning depends on the links before it.
func readPath(goos, path string) (root string, parts []string, ok bool) {
	if path == "" {
		return "", nil, false
	}
	windows := goos == "windows"
	rest := path
	switch {
	case !windows:
		if strings.HasPrefix(rest, "/") {
			root = "/"
		}
	default:
		rest = strings.ReplaceAll(asOpened(goos, path), `\`, "/")
		switch {
		case len(rest) > 1 && rest[1] == ':':
			// "C:x" is read from the drive's own current folder: unknown here.
			if len(rest) < 3 || rest[2] != '/' || !isDriveLetter(rest[0]) {
				return "", nil, false
			}
			root, rest = strings.ToUpper(rest[:2]), rest[3:]
		case strings.HasPrefix(rest, "//"):
			share := strings.SplitN(rest[2:], "/", 3)
			if len(share) < 2 || !plainName(share[0]) || !plainName(share[1]) {
				return "", nil, false
			}
			root, rest = "//"+share[0]+"/"+share[1], ""
			if len(share) == 3 {
				rest = share[2]
			}
		case strings.HasPrefix(rest, "/"):
			// The root of whichever drive is current.
			return "", nil, false
		}
	}
	for _, part := range strings.Split(rest, "/") {
		switch {
		case part == "" || part == ".":
		case part == ".." || windows && !plainName(part):
			return "", nil, false
		default:
			parts = append(parts, part)
		}
	}
	return root, parts, true
}

func isDriveLetter(c byte) bool { return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' }

// plainName reports whether Windows takes a name as it is written: it drops
// trailing dots and spaces, reads ":" as a stream and opens devices by name.
func plainName(name string) bool {
	return name != "" && name != "?" && !strings.Contains(name, ":") &&
		!strings.HasSuffix(name, ".") && !strings.HasSuffix(name, " ") && !deviceName.MatchString(name)
}

// insideOn reports whether path, as a system of kind goos would open it, lies
// within folder. here is the folder a relative path is read from, and follow
// gives where links lead. Whatever cannot be read is outside.
func insideOn(goos, path, folder string, here func() (string, error), follow func(string) (string, bool)) bool {
	root, _, ok := readPath(goos, path)
	if !ok {
		return false
	}
	path = asOpened(goos, path)
	if root == "" {
		wd, err := here()
		if err != nil {
			return false
		}
		path = wd + "/" + path
	}
	real, ok := follow(path)
	base, baseOK := follow(folder)
	if !ok || !baseOK {
		return false
	}
	root, parts, ok := readPath(goos, real)
	baseRoot, baseParts, baseOK := readPath(goos, base)
	if !ok || !baseOK || root == "" || len(parts) < len(baseParts) {
		return false
	}
	same := func(a, b string) bool { return a == b || goos == "windows" && strings.EqualFold(a, b) }
	if !same(root, baseRoot) {
		return false
	}
	for i, part := range baseParts {
		if !same(parts[i], part) {
			return false
		}
	}
	return true
}
