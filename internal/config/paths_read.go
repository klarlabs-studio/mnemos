package config

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"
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

// splitPath reads path as a system of kind goos opens it: root is the drive or
// share it starts at, empty for a relative path, and parts are the names that
// follow, ".." among them. ok is false for everything this reading does not
// know, a device among it.
func splitPath(goos, path string) (root string, parts []string, ok bool) {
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
		case windows && part != ".." && !plainName(part):
			return "", nil, false
		default:
			parts = append(parts, part)
		}
	}
	return root, parts, true
}

// fromSystemAlias writes out the three links macOS itself keeps at its root, so
// that a path means the same with or without them. Nothing is looked at.
func fromSystemAlias(root string, parts []string) []string {
	if root == "/" && len(parts) > 0 && (parts[0] == "var" || parts[0] == "tmp" || parts[0] == "etc") {
		return append([]string{"private"}, parts...)
	}
	return parts
}

func isDriveLetter(c byte) bool { return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' }

// plainName reports whether Windows takes a name as it is written: it drops
// trailing dots and spaces, reads ":" as a stream and opens devices by name.
func plainName(name string) bool {
	return name != "" && name != "?" && !strings.Contains(name, ":") &&
		!strings.HasSuffix(name, ".") && !strings.HasSuffix(name, " ") && !deviceName.MatchString(name)
}

// follow says where path leads and whether that lies within folder, a project's
// folder with its own links already followed. A link that leaves the folder makes
// the path outside, also when it comes back: it is then followed to its end all
// the same, so that a later link of the project is covered. It looks at nothing but what lies
// in that folder: whatever a project names outside it, a share, a device or a
// mount among it, is read as text until the person has said yes, and stays as
// written. A share or a device is not looked at even in a project on one. leads
// is empty where the project's links go in a circle.
func follow(path, folder string) (leads string, within bool) {
	goos := host.goos
	path = asOpened(goos, path)
	base, baseParts, ok := splitPath(goos, folder)
	if !ok || base == "" {
		return path, false
	}
	root, parts, ok := splitPath(goos, path)
	if !ok {
		return path, false
	}
	if root == "" {
		wd, err := host.wd()
		if err != nil {
			return path, false
		}
		var from []string
		if root, from, ok = splitPath(goos, wd); !ok || root == "" {
			return path, false
		}
		parts = append(from, parts...)
		// Not Join: ".." means what it means after the links before it.
		path = wd + string(filepath.Separator) + path
	}
	if goos == "darwin" {
		parts, baseParts = fromSystemAlias(root, parts), fromSystemAlias(base, baseParts)
	}
	same := func(a, b string) bool { return a == b || goos == "windows" && strings.EqualFold(a, b) }
	// prefix reports whether a is b or the start of it.
	prefix := func(a, b []string) bool { return len(a) <= len(b) && slices.EqualFunc(a, b[:len(a)], same) }
	join := func(root string, names []string) string {
		return filepath.FromSlash(strings.TrimSuffix(root, "/") + "/" + strings.Join(names, "/"))
	}
	if goos == "windows" && strings.HasPrefix(root, "//") {
		return path, same(root, base) && prefix(baseParts, parts) && !slices.Contains(parts, "..")
	}
	if !same(root, base) {
		return path, false
	}
	// spelled reports whether at is the folder or a part of the way to it under
	// another spelling. Only then is a name beside that way asked about.
	spelled := func(at []string) bool {
		n := len(at)
		if n == 0 || n > len(baseParts) || !prefix(at[:n-1], baseParts) ||
			!strings.EqualFold(norm.NFC.String(at[n-1]), norm.NFC.String(baseParts[n-1])) {
			return false
		}
		return host.sameFile(join(root, at), join(root, baseParts[:n]))
	}
	var at []string
	left := false
	for links := 0; len(parts) > 0; {
		part := parts[0]
		parts = parts[1:]
		if part == ".." {
			// What lies before has its links followed already.
			was := prefix(baseParts, at)
			at = at[:max(len(at)-1, 0)]
			left = left || was && !prefix(baseParts, at)
			continue
		}
		at = append(at, part)
		// The folder and what leads to it are known and not looked at again.
		if prefix(at, baseParts) {
			continue
		}
		if spelled(at) {
			// As the folder spells it, from here on.
			at[len(at)-1] = baseParts[len(at)-1]
			continue
		}
		if !prefix(baseParts, at) {
			return join(root, append(at, parts...)), false
		}
		next := join(root, at)
		mode, err := host.lstat(next)
		if err != nil || !linkLike(mode) {
			continue
		}
		links++
		target, err := host.readlink(next)
		if err != nil && mode&os.ModeSymlink == 0 {
			// What cannot be read is outside, as written.
			return join(root, append(at, parts...)), false
		}
		if err != nil || links > maxLinks {
			return "", false
		}
		at = at[:len(at)-1]
		targetRoot, targetParts, ok := splitPath(goos, target)
		if !ok {
			return strings.Join(append([]string{target}, parts...), string(filepath.Separator)), false
		}
		if targetRoot != "" {
			root, at = targetRoot, nil
			if goos == "darwin" {
				targetParts = fromSystemAlias(root, targetParts)
			}
			if !same(root, base) || goos == "windows" && strings.HasPrefix(root, "//") {
				return join(root, append(targetParts, parts...)), false
			}
		}
		parts = append(targetParts, parts...)
	}
	return join(root, at), prefix(baseParts, at) && !left
}
