package vault

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// record holds what the files do not say: which ID each path has, the ID of
// each explicit id: seen, and IDs that may not be given out again. It is kept
// beside the index, so that the index can be rebuilt from the files and it.
type record struct {
	Version  int               `json:"version"`
	Paths    map[string]string `json:"paths"`
	Explicit map[string]string `json:"explicit"`
	Retired  []string          `json:"retired,omitempty"`
	// Followed holds paths an index run saw a file leave by its id:, with
	// that file's ID, so that recording the move later is not taken for a typo.
	Followed map[string]string `json:"followed,omitempty"`
}

type claim struct {
	path, explicit string
	unread         bool // its properties could not be read: its id: is not known to be gone
}

// vaultPath reads a typed path the way a scan writes paths: relative to the
// vault, with "/", cleaned and in NFC.
func vaultPath(typed string) (string, error) {
	p := path.Clean(norm.NFC.String(filepath.ToSlash(typed)))
	// A drive or a share (Windows) is a place of its own.
	if typed == "" || filepath.VolumeName(typed) != "" || p == "." || p == ".." || path.IsAbs(p) || strings.HasPrefix(p, "../") {
		return "", fmt.Errorf("%q is not a path inside the vault", typed)
	}
	return p, nil
}

func (r *record) init() {
	if r.Paths == nil {
		r.Paths = map[string]string{}
	}
	if r.Explicit == nil {
		r.Explicit = map[string]string{}
	}
	if r.Followed == nil {
		r.Followed = map[string]string{}
	}
}

func (r *record) all() map[string]bool {
	out := map[string]bool{}
	for _, id := range r.Paths {
		out[id] = true
	}
	for _, id := range r.Explicit {
		out[id] = true
	}
	for _, id := range r.Retired {
		out[id] = true
	}
	return out
}

// retire keeps every ID that was in use and no longer is.
func (r *record) retire(before map[string]bool) {
	r.Retired = nil
	now := r.all()
	for id := range before {
		if !now[id] {
			r.Retired = append(r.Retired, id)
		}
	}
	sort.Strings(r.Retired)
}

// duplicates are the explicit IDs that more than one file claims. They count
// for none of them.
func duplicates(files []claim) map[string][]string {
	by := map[string][]string{}
	for _, f := range files {
		if f.explicit != "" {
			by[f.explicit] = append(by[f.explicit], f.path)
		}
	}
	for id, paths := range by {
		if len(paths) < 2 {
			delete(by, id)
			continue
		}
		sort.Strings(paths)
	}
	return by
}

// assign gives each file its ID and records it. A known explicit id: wins,
// then what the path had, then a new ID made from the id: or the path that
// nothing has used.
func (r *record) assign(vaultID string, files []claim) map[string]string {
	r.init()
	before := r.all()
	dup := duplicates(files)
	sort.Slice(files, func(i, j int) bool { return files[i].path < files[j].path })
	out, claimed := map[string]string{}, map[string]bool{}
	give := func(path, id string) { out[path], claimed[id] = id, true }
	fresh := func(kind, value string) string {
		for n := 0; ; n++ {
			key := vaultID + "\x00" + kind + "\x00" + value
			if n > 0 {
				key += "\x00" + strconv.Itoa(n)
			}
			sum := sha256.Sum256([]byte(key))
			if id := "src_" + hex.EncodeToString(sum[:12]); !before[id] && !claimed[id] {
				return id
			}
		}
	}
	explicit := func(f claim) string {
		if _, twice := dup[f.explicit]; twice {
			return ""
		}
		return f.explicit
	}
	// A note whose header could not be read may still carry the id: it had, so
	// no other note takes its ID.
	held := map[string]string{}
	for _, f := range files {
		if id, known := r.Paths[f.path]; known && f.unread && f.explicit == "" {
			held[id] = f.path
		}
	}
	for _, f := range files {
		if id, known := r.Explicit[explicit(f)]; known && !claimed[id] && (held[id] == "" || held[id] == f.path) {
			give(f.path, id)
		}
	}
	for _, f := range files {
		if _, done := out[f.path]; done {
			continue
		}
		had, ok := r.Paths[f.path]
		switch value := explicit(f); {
		case ok && !claimed[had]:
			give(f.path, had)
		case value != "":
			give(f.path, fresh("id", value))
		default:
			give(f.path, fresh("path", f.path))
		}
	}
	// An ID lives at one path: drop the path it came from.
	for path, id := range r.Paths {
		if claimed[id] && out[path] != id {
			delete(r.Paths, path)
			r.Followed[path] = id
		}
	}
	for _, f := range files {
		r.Paths[f.path] = out[f.path]
		delete(r.Followed, f.path)
		if value := explicit(f); value != "" && (held[r.Explicit[value]] == "" || held[r.Explicit[value]] == f.path) {
			r.Explicit[value] = out[f.path]
		}
	}
	// An id: its file no longer carries names that file no more. A file that is
	// away keeps its id:.
	carried, carries := map[string]bool{}, map[string]string{}
	for _, f := range files {
		carried[f.explicit] = true // also while a copy makes it count for none
		if !f.unread {
			carries[out[f.path]] = explicit(f)
		}
	}
	for value, id := range r.Explicit {
		if now, here := carries[id]; here && now != value && !carried[value] {
			delete(r.Explicit, value)
		}
	}
	r.retire(before)
	return out
}

// move records that the files at the first path of each pair are now at the
// second. The pairs apply at once, so two files can swap. It returns the pairs
// there was nothing to record for: an index run already followed that file.
func (r *record) move(pairs [][2]string) (already [][2]string, err error) {
	r.init()
	if len(pairs) == 0 {
		return nil, errors.New("nothing to move")
	}
	for i, p := range pairs {
		for j, typed := range p {
			clean, err := vaultPath(typed)
			if err != nil {
				return nil, err
			}
			pairs[i][j] = clean
		}
	}
	// Over all pairs, the followed ones too.
	from, to := map[string]bool{}, map[string]bool{}
	for _, p := range pairs {
		if from[p[0]] || to[p[1]] {
			return nil, fmt.Errorf("%q or %q is named twice", p[0], p[1])
		}
		from[p[0]], to[p[1]] = true, true
	}
	var open [][2]string
	for _, p := range pairs {
		if id, followed := r.Followed[p[0]]; followed && r.Paths[p[1]] == id {
			already = append(already, p)
			continue
		}
		open = append(open, p)
	}
	pairs = open
	before := r.all()
	ids := make([]string, len(pairs))
	sources := map[string]bool{}
	for i, p := range pairs {
		id, ok := r.Paths[p[0]]
		if !ok {
			return nil, fmt.Errorf("%q was never indexed", p[0])
		}
		ids[i], sources[p[0]] = id, true
	}
	// An ID the new path got meanwhile, also by an id: added there, gives way.
	replaced := map[string]string{}
	for i, p := range pairs {
		if had, ok := r.Paths[p[1]]; ok && !sources[p[1]] {
			replaced[had] = ids[i]
		}
	}
	for from := range sources {
		delete(r.Paths, from)
	}
	for i, p := range pairs {
		r.Paths[p[1]] = ids[i]
	}
	for value, id := range r.Explicit {
		if now, ok := replaced[id]; ok {
			r.Explicit[value] = now
		}
	}
	r.retire(before)
	return already, nil
}
