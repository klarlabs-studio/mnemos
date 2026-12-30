package vault

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.klarlabs.de/mnemos/internal/filelock"
)

// ErrBusy says that another run holds the vault.
var ErrBusy = errors.New("another run is working on this vault; try again when it has finished")

// Vault is a registered folder.
type Vault struct {
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	Root  string    `json:"root"`
	Added time.Time `json:"added"`
	// Include names notes the user let in although their names would leave
	// them out. A mnemos that does not know the field drops it, which leaves
	// them out again.
	Include []string `json:"include,omitempty"`
}

// Store keeps the registry and, per vault, the index, the record and the lock,
// all in one folder that only the user can read.
type Store struct {
	dir          string
	DryRun       bool   // nothing is written, also not to bring an index up to date
	opening      func() // for tests: between finding an index and opening it
	between      func() // for tests: between the two reads of Check
	failRegistry error  // for tests
	failSave     error  // for tests
	failCompact  error  // for tests
}

// Open uses dir for the store. Nothing is created until something is written.
func Open(dir string) *Store { return &Store{dir: dir} }

func (s *Store) indexPath(v Vault) string  { return filepath.Join(s.dir, v.ID+".db") }
func (s *Store) recordPath(v Vault) string { return filepath.Join(s.dir, v.ID+".record.json") }

func (s *Store) prepare() error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	// A link leads to a folder that is the user's to set up.
	if info, err := os.Lstat(s.dir); err != nil || info.Mode()&os.ModeSymlink != 0 {
		return err
	}
	return os.Chmod(s.dir, 0o700) //nolint:gosec // a folder needs the execute bit
}

// lock takes the named lock and returns how to release it.
func (s *Store) lock(name string) (func(), error) {
	if err := s.prepare(); err != nil {
		return nil, err
	}
	if name != "vaults" && !vaultID.MatchString(name) {
		return nil, fmt.Errorf("%q is not a vault ID that mnemos made", name)
	}
	path := filepath.Join(s.dir, name+".lock")
	if err := ordinary(path); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // a name we made
	if err != nil {
		return nil, err
	}
	if err := filelock.TryLock(f); err != nil {
		_ = f.Close()
		if errors.Is(err, filelock.ErrHeld) {
			return nil, ErrBusy
		}
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}

// ordinary refuses a store file that is anything but a plain file: a link
// would be followed out of the folder, and opening a pipe waits for ever.
func ordinary(path string) error {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !info.Mode().IsRegular():
		return fmt.Errorf("%s is not an ordinary file, so mnemos does not open it", path)
	}
	return nil
}

func readJSON(path string, v any) error {
	if err := ordinary(path); err != nil {
		return err
	}
	data, err := os.ReadFile(path) //nolint:gosec // the store's own file
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	return nil
}

// writeJSON replaces path in one step.
func writeJSON(path string, v any) (err error) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*") // mode 0600
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err = tmp.Write(append(data, '\n')); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// recordVersion is the format of the record. It holds what cannot be built
// again, so one from a newer version is neither read nor replaced.
const recordVersion = 1

func (s *Store) readRecord(v Vault) (record, error) {
	var rec record
	if err := readJSON(s.recordPath(v), &rec); err != nil {
		return rec, err
	}
	if rec.Version > recordVersion {
		return rec, fmt.Errorf("the record of vault %q was written by a newer mnemos (format %d); upgrade mnemos", v.Name, rec.Version)
	}
	return rec, nil
}

func (s *Store) writeRecord(v Vault, rec record) error {
	rec.Version = recordVersion
	return writeJSON(s.recordPath(v), rec)
}

type registry struct {
	Vaults []Vault `json:"vaults"`
}

func (s *Store) registryPath() string { return filepath.Join(s.dir, "vaults.json") }

// List returns the registered vaults.
func (s *Store) List() ([]Vault, error) {
	var r registry
	if err := readJSON(s.registryPath(), &r); err != nil {
		return nil, err
	}
	// An ID names files that are written and deleted.
	for _, v := range r.Vaults {
		if !vaultID.MatchString(v.ID) {
			return nil, fmt.Errorf("%s holds a vault ID that mnemos did not make (%q); it is not used", s.registryPath(), v.ID)
		}
	}
	return r.Vaults, nil
}

// vaultID is the only form Add makes.
var vaultID = regexp.MustCompile(`^vlt_[0-9a-f]{16}$`)

// Find returns the vault with the name or ID, or the only one when ref is "".
func (s *Store) Find(ref string) (Vault, error) {
	list, err := s.List()
	if err != nil {
		return Vault{}, err
	}
	if ref == "" && len(list) == 1 {
		return list[0], nil
	}
	// IDs first: a name must not stand for another vault's ID.
	for _, v := range list {
		if v.ID == ref {
			return v, nil
		}
	}
	for _, v := range list {
		if ref != "" && v.Name == ref {
			return v, nil
		}
	}
	if len(list) == 0 {
		return Vault{}, errors.New("no vault is registered; add one with: mnemos vault add <dir>")
	}
	if ref == "" {
		return Vault{}, fmt.Errorf("%d vaults are registered; name one with --vault", len(list))
	}
	return Vault{}, fmt.Errorf("no vault named %q", ref)
}

// Add registers a folder. The name defaults to the folder's.
func (s *Store) Add(dir, name string) (Vault, error) {
	root, err := CheckRoot(dir)
	if err != nil {
		return Vault{}, err
	}
	if name = strings.TrimSpace(name); name == "" {
		name = filepath.Base(root)
	}
	// The index must never lie inside what it indexes. Looked at before
	// anything is written, the lock included.
	if within(resolvedSoFar(s.dir), root) {
		return Vault{}, fmt.Errorf("%s holds the folder where mnemos keeps its indexes", dir)
	}
	if vaultID.MatchString(name) {
		return Vault{}, fmt.Errorf("%q has the form of a vault ID; choose another name with --name", name)
	}
	unlock, err := s.lock("vaults")
	if err != nil {
		return Vault{}, err
	}
	defer unlock()
	// What could not be indexed is not registered.
	folder, err := openFolder(root, nil)
	if err != nil {
		return Vault{}, err
	}
	_ = folder.Close()
	list, err := s.List()
	if err != nil {
		return Vault{}, err
	}
	added, err := os.Stat(root)
	if err != nil {
		return Vault{}, err
	}
	for _, v := range list {
		// The same folder under another spelling is the same vault.
		if other, err := os.Stat(v.Root); v.Root == root || (err == nil && os.SameFile(added, other)) {
			return Vault{}, fmt.Errorf("%s is already the vault %q", dir, v.Name)
		}
		if v.Name == name {
			return Vault{}, fmt.Errorf("a vault named %q exists; choose another with --name", name)
		}
	}
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return Vault{}, err
	}
	v := Vault{ID: "vlt_" + hex.EncodeToString(raw), Name: name, Root: root, Added: time.Now().UTC()}
	return v, writeJSON(s.registryPath(), registry{Vaults: append(list, v)})
}

// resolvedSoFar is path with the links of the part that exists followed.
func resolvedSoFar(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	rest := ""
	for {
		if real, err := filepath.EvalSymlinks(path); err == nil {
			return filepath.Join(real, rest)
		}
		parent := filepath.Dir(path)
		if parent == path {
			return filepath.Join(path, rest)
		}
		rest, path = filepath.Join(filepath.Base(path), rest), parent
	}
}

func within(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Remove forgets a vault: its index and record. The files are not touched.
func (s *Store) Remove(v Vault) error {
	release, err := s.lock(v.ID)
	if err != nil {
		return err
	}
	// The lock file stays: once unlinked, one process could hold the old file
	// and another a new one at the same path.
	defer release()
	unlock, err := s.lock("vaults")
	if err != nil {
		return err
	}
	defer unlock()
	list, err := s.List()
	if err != nil {
		return err
	}
	var kept []Vault
	for _, other := range list {
		if other.ID != v.ID {
			kept = append(kept, other)
		}
	}
	// The registry first: should it fail, nothing of the vault is lost. Files
	// left behind by a later failure belong to no vault.
	if s.failRegistry != nil {
		return s.failRegistry
	}
	if err := writeJSON(s.registryPath(), registry{Vaults: kept}); err != nil {
		return err
	}
	for _, p := range []string{s.indexPath(v), s.recordPath(v)} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			// Registered again, so that removing it can be tried again.
			return errors.Join(err, writeJSON(s.registryPath(), registry{Vaults: list}))
		}
	}
	return nil
}

// registered returns the vault as it is registered now: it may have been
// removed or changed while the caller waited. Nothing may be written for a
// removed one.
func (s *Store) registered(v Vault) (Vault, error) {
	list, err := s.List()
	if err != nil {
		return v, err
	}
	for _, other := range list {
		if other.ID == v.ID {
			return other, nil
		}
	}
	return v, fmt.Errorf("the vault %q has been removed", v.Name)
}

// Include lets in the one note at p, which its name leaves out. The next index
// run reads it.
func (s *Store) Include(v Vault, p string) (Vault, error) {
	return s.setInclude(v, p, func(v Vault, p string) ([]string, error) {
		if slices.Contains(v.Include, p) {
			return v.Include, nil
		}
		if skipByName(path.Base(p)) != SecretName {
			return nil, fmt.Errorf("%s is not left out for its name", p)
		}
		if !isNote(p) {
			return nil, fmt.Errorf("%s: only a note can be let in", p)
		}
		// Asked of the scan itself, so that a path let in is one it reads.
		got, err := Scan(v.Root, Options{Resolved: true, Include: []string{p}})
		if err != nil {
			return nil, err
		}
		for _, f := range got.Files {
			if f.Path == p {
				return append(slices.Clone(v.Include), p), nil
			}
		}
		for _, skip := range got.Skipped {
			switch {
			case skip.Path == p:
				return nil, fmt.Errorf("%s is left out: %s", p, skip.Reason)
			case strings.HasPrefix(p, skip.Path+"/"):
				return nil, fmt.Errorf("%s is in a folder that is left out (%s: %s)", p, skip.Path, skip.Reason)
			}
		}
		return nil, fmt.Errorf("%s: no such file in the vault (paths are relative to it, in its own capitals)", p)
	})
}

// Exclude takes back an Include. The next index run takes the note out.
func (s *Store) Exclude(v Vault, p string) (Vault, error) {
	return s.setInclude(v, p, func(v Vault, p string) ([]string, error) {
		kept := slices.DeleteFunc(slices.Clone(v.Include), func(in string) bool { return in == p })
		if len(kept) == len(v.Include) {
			return nil, fmt.Errorf("%s was not let in", p)
		}
		return kept, nil
	})
}

func (s *Store) setInclude(v Vault, p string, change func(Vault, string) ([]string, error)) (Vault, error) {
	p, err := vaultPath(p)
	if err != nil {
		return v, err
	}
	// The vault's own lock is what guards its list, so that reading the vault
	// does not hold up the registry of all the others.
	release, err := s.lock(v.ID)
	if err != nil {
		return v, err
	}
	defer release()
	if v, err = s.registered(v); err != nil {
		return v, err
	}
	include, err := change(v, p)
	if err != nil || slices.Equal(include, v.Include) {
		return v, err
	}
	unlock, err := s.lock("vaults")
	if err != nil {
		return v, err
	}
	defer unlock()
	list, err := s.List()
	if err != nil {
		return v, err
	}
	for i := range list {
		if list[i].ID == v.ID {
			list[i].Include = include
			return list[i], writeJSON(s.registryPath(), registry{Vaults: list})
		}
	}
	return v, fmt.Errorf("the vault %q has been removed", v.Name)
}

// Move records that files were renamed. It moves no file.
func (s *Store) Move(v Vault, pairs [][2]string) (already [][2]string, err error) {
	release, err := s.lock(v.ID)
	if err != nil {
		return nil, err
	}
	defer release()
	if v, err = s.registered(v); err != nil {
		return nil, err
	}
	rec, err := s.readRecord(v)
	if err != nil {
		return nil, err
	}
	if already, err = rec.move(pairs); err != nil {
		return nil, err
	}
	return already, s.writeRecord(v, rec)
}
