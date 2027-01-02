package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// maxLinks is how many links one path may lead through.
const maxLinks = 40

// hasDotDot reports whether a path has a ".." part.
func hasDotDot(path string) bool {
	return slices.Contains(strings.Split(filepath.ToSlash(path), "/"), "..")
}

// resolve walks an absolute path part by part and follows each link where it
// stands, as the system does, so that ".." leaves the directory a link led to.
// The part that does not exist yet is kept. It fails on a loop.
func resolve(path string) (string, bool) {
	volume := filepath.VolumeName(path)
	at := volume + string(filepath.Separator)
	rest := strings.Split(filepath.ToSlash(path[len(volume):]), "/")
	for links := 0; len(rest) > 0; {
		part := rest[0]
		rest = rest[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			at = filepath.Dir(at)
			continue
		}
		next := filepath.Join(at, part)
		info, err := os.Lstat(next)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			at = next
			continue
		}
		links++
		target, err := os.Readlink(next)
		if err != nil || links > maxLinks {
			return "", false
		}
		if filepath.IsAbs(target) {
			volume = filepath.VolumeName(target)
			at = volume + string(filepath.Separator)
			target = target[len(volume):]
		}
		rest = append(strings.Split(filepath.ToSlash(target), "/"), rest...)
	}
	return at, true
}

// RealPath is path with its links followed, or cleaned where they cannot be.
func RealPath(path string) string {
	if real, ok := resolve(path); ok && filepath.IsAbs(path) {
		return real
	}
	return filepath.Clean(path)
}

// inside reports whether path, as the system would open it, lies within folder.
// A path with ".." in it never does: what it means depends on the links before.
func inside(path, folder string) bool {
	if path == "" || hasDotDot(path) {
		return false
	}
	if !filepath.IsAbs(path) {
		wd, err := os.Getwd()
		if err != nil {
			return false
		}
		path = wd + string(filepath.Separator) + path
	}
	real, ok := resolve(path)
	root, rootOK := resolve(folder)
	if !ok || !rootOK {
		return false
	}
	rel, err := filepath.Rel(root, real)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// LeadsTo is the file or folder that opening path from here reaches, empty
// where its links go in a circle. A relative path is read from the folder the
// run is in, as it would be opened.
func LeadsTo(path string) string {
	if !filepath.IsAbs(path) {
		wd, err := os.Getwd()
		if err != nil {
			return ""
		}
		// Not Join: ".." means what it means after the links before it.
		path = wd + string(filepath.Separator) + path
	}
	real, ok := resolve(path)
	if !ok {
		return ""
	}
	return real
}
