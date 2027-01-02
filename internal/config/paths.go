package config

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// maxLinks is how many links one path may lead through.
const maxLinks = 40

// system is what reading a path asks of the machine. Tests put a stand-in here.
type system struct {
	goos     string
	wd       func() (string, error)
	lstat    func(string) (os.FileMode, error)
	readlink func(string) (string, error)
	// sameFile asks the volume whether two names are one file; links are not
	// followed.
	sameFile func(a, b string) bool
}

var host = system{goos: runtime.GOOS, wd: os.Getwd, readlink: os.Readlink, sameFile: sameFile, lstat: func(path string) (os.FileMode, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	return info.Mode(), nil
}}

// linkLike reports whether a name is neither an ordinary file nor a folder. Every
// such name is read as a link: Windows gives a junction no link mode. A folder
// that stands for no other place is marked a folder, also where it is irregular,
// as a cloud folder is; a link or a junction is never marked so.
func linkLike(mode os.FileMode) bool {
	if mode&os.ModeSymlink != 0 {
		return true
	}
	return mode&os.ModeDir == 0 && mode&os.ModeType != 0
}

func sameFile(a, b string) bool {
	first, err := os.Lstat(a)
	if err != nil {
		return false
	}
	second, err := os.Lstat(b)
	return err == nil && os.SameFile(first, second)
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
		mode, err := host.lstat(next)
		if err != nil || !linkLike(mode) {
			at = next
			continue
		}
		links++
		target, err := host.readlink(next)
		if err != nil && mode&os.ModeSymlink == 0 {
			at = next // not a link after all: the name is all there is
			continue
		}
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
	_, parts, ok := splitPath(host.goos, path)
	if !ok || slices.Contains(parts, "..") {
		return false
	}
	_, within := follow(path, folder)
	return within
}

// Leads says where opening path leads as far as it may be looked up before a
// yes: the links of the project in folder are followed, and nothing beyond the
// project is. within is false there, and leads is then the path as written from
// the last link of the project on. It is empty where those links go in a circle.
func Leads(path, folder string) (leads string, within bool) { return follow(path, folder) }

// LeadsTo is [Leads] without saying on which side of the folder it ends.
func LeadsTo(path, folder string) string {
	leads, _ := follow(path, folder)
	return leads
}

// ResolveInside follows what is left to follow of path and reports whether it
// lies in folder, whose own links are followed already. It is false also where
// that cannot be told: a link in a circle, more links than are walked, or a name
// that cannot be read.
func ResolveInside(path, folder string) (string, bool) {
	leads, within := follow(path, folder)
	return leads, within && leads != ""
}
