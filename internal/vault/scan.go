// Package vault indexes a folder of Markdown notes and attachments that the
// user owns: which files there are, and which link to which. The files are the
// source of truth and are never written. Nothing here extracts claims, calls a
// model or uses the network, and a link is navigation, not a statement.
package vault

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Reason says why a path was left out.
type Reason string

// The reasons a path is left out.
const (
	Hidden     Reason = "hidden"
	SecretName Reason = "secret_name"
	Symlink    Reason = "symlink"
	NotRegular Reason = "not_regular"
	TooLarge   Reason = "too_large"
	Unreadable Reason = "unreadable"
	Changed    Reason = "changed"
	Vanished   Reason = "vanished"
	Unparsable Reason = "unparsable" // the parser failed on it
	NameClash  Reason = "name_clash" // two names that differ only in Unicode form
	BadName    Reason = "bad_name"   // not UTF-8, so it could not be recorded as it is
)

// DefaultMaxSize is the largest file read.
const DefaultMaxSize = 10 << 20

// MaxNoteSize bounds what is parsed: far above a written note, and small
// enough that no shape of Markdown stalls a run or exhausts memory.
const MaxNoteSize = 2 << 20

// Skip is a path left out. For a link it is the link's own path, never the
// target's.
type Skip struct {
	Path   string `json:"path"`
	Reason Reason `json:"reason"`
}

// File is one file of the vault, read once: its revision and, for a note, its
// links come from the same bytes.
type File struct {
	Path     string // vault-relative, "/" separated, NFC
	Note     bool
	Size     int64
	Revision string // SHA-256 of the bytes
	Parsed   Note   // set for notes when Options.Parse is
}

// Scanned is what a vault holds.
type Scanned struct {
	Files   []File // by path
	Skipped []Skip // by path
}

// Options bound a scan.
type Options struct {
	MaxSize int64 // 0 means DefaultMaxSize
	// Parse reads each note's properties and links while its bytes are at
	// hand. The result never holds the bytes themselves.
	Parse bool
	// Include names notes that are read although their own name would leave
	// them out: exact vault-relative paths, never patterns.
	Include []string
	// Resolved says that the folder is named as CheckRoot returns it, so no
	// part of its path may have become a link.
	Resolved   bool
	beforeRoot func()            // for tests
	beforePart func(string)      // for tests
	afterRoot  func()            // for tests
	parse      func([]byte) Note // for tests

	// For tests: run between the check and the open, and between opening and reading.
	beforeOpen, beforeRead func(rel string)
}

// CheckRoot returns the real path of a folder that may be a vault. The home
// folder, anything above it and the file system's root are refused: indexing
// them would read far more than anybody means.
func CheckRoot(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	root, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(root)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a folder", dir)
	}
	if filepath.Dir(root) == root {
		return "", errors.New("the root of the file system cannot be a vault")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	for p := filepath.Clean(home); ; p = filepath.Dir(p) {
		if above, err := os.Stat(p); err == nil && os.SameFile(above, info) {
			return "", fmt.Errorf("%s is your home folder or holds it; name a folder of notes", dir)
		}
		if filepath.Dir(p) == p {
			return root, nil
		}
	}
}

// Scan reads the vault at dir without following any symbolic link.
func Scan(dir string, opts Options) (Scanned, error) {
	if opts.MaxSize == 0 {
		opts.MaxSize = DefaultMaxSize
	}
	if !opts.Resolved {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return Scanned{}, err
		}
		if dir, err = filepath.EvalSymlinks(abs); err != nil {
			return Scanned{}, err
		}
	}
	if opts.beforeRoot != nil {
		opts.beforeRoot()
	}
	root, err := openFolder(dir, opts.beforePart)
	if err != nil {
		return Scanned{}, err
	}
	defer func() { _ = root.Close() }()
	if opts.afterRoot != nil {
		opts.afterRoot()
	}
	s := &scanner{opts: opts}
	if err := s.folder(root, ""); err != nil {
		return Scanned{}, err
	}
	sort.Slice(s.out.Files, func(i, j int) bool { return s.out.Files[i].Path < s.out.Files[j].Path })
	var clashes []Skip
	s.out.Files, clashes = dropClashes(s.out.Files)
	s.out.Skipped = append(s.out.Skipped, clashes...)
	sort.Slice(s.out.Skipped, func(i, j int) bool { return s.out.Skipped[i].Path < s.out.Skipped[j].Path })
	return s.out, nil
}

type scanner struct {
	opts Options
	out  Scanned
}

func (s *scanner) skip(rel string, why Reason) {
	s.out.Skipped = append(s.out.Skipped, Skip{Path: norm.NFC.String(rel), Reason: why})
}

// folder reads one folder through its own handle, so that a folder swapped for
// a link afterwards cannot move what is read.
func (s *scanner) folder(dir *os.Root, prefix string) error {
	list, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		return err
	}
	for _, entry := range list {
		name := entry.Name()
		rel := path.Join(prefix, name)
		why := skipByName(name)
		letIn := why == SecretName && isNote(name) && slices.Contains(s.opts.Include, norm.NFC.String(rel))
		if why != "" && !letIn {
			s.skip(rel, why)
			continue
		}
		listed, err := dir.Lstat(name)
		if s.opts.beforeOpen != nil {
			s.opts.beforeOpen(rel) // after the check, before the open
		}
		switch {
		case errors.Is(err, os.ErrNotExist):
			s.skip(rel, Vanished)
		case err != nil:
			s.skip(rel, Unreadable)
		case listed.Mode()&os.ModeSymlink != 0:
			s.skip(rel, Symlink)
		case listed.IsDir() && letIn: // only a note is let in, never a folder
			s.skip(rel, SecretName)
		case listed.IsDir():
			s.enter(dir, name, rel, listed)
		case !listed.Mode().IsRegular():
			s.skip(rel, NotRegular)
		case listed.Size() > s.limit(name):
			s.skip(rel, TooLarge)
		default:
			s.file(dir, name, rel, listed)
		}
	}
	return nil
}

func (s *scanner) enter(dir *os.Root, name, rel string, listed fs.FileInfo) {
	// "name/." can only be a folder: a pipe swapped in fails instead of waiting.
	sub, err := dir.OpenRoot(name + "/.")
	if err != nil {
		s.skip(rel, Unreadable)
		return
	}
	defer func() { _ = sub.Close() }()
	// OpenRoot follows a link, so what was opened must be what was listed.
	if opened, err := sub.Stat("."); err != nil || !os.SameFile(listed, opened) {
		s.skip(rel, Changed)
		return
	}
	if err := s.folder(sub, rel); err != nil {
		s.skip(rel, Unreadable)
	}
}

func (s *scanner) file(dir *os.Root, name, rel string, listed fs.FileInfo) {
	f, err := dir.OpenFile(name, openFlags, 0)
	switch {
	case errors.Is(err, os.ErrNotExist):
		s.skip(rel, Vanished)
		return
	case err != nil:
		s.skip(rel, Unreadable)
		return
	}
	defer func() { _ = f.Close() }()
	before, err := f.Stat()
	if err != nil || !os.SameFile(listed, before) {
		s.skip(rel, Changed)
		return
	}
	// It may have grown between the check and the open.
	if before.Size() > s.limit(name) {
		s.skip(rel, TooLarge)
		return
	}
	if s.opts.beforeRead != nil {
		s.opts.beforeRead(rel)
	}
	body, err := io.ReadAll(io.LimitReader(f, s.limit(name)+1))
	if err != nil {
		s.skip(rel, Unreadable)
		return
	}
	after, err := f.Stat()
	if err != nil || int64(len(body)) != before.Size() || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		s.skip(rel, Changed)
		return
	}
	sum := sha256.Sum256(body)
	file := File{Path: norm.NFC.String(rel), Size: before.Size(), Revision: hex.EncodeToString(sum[:])}
	if file.Note = isNote(name); file.Note && s.opts.Parse {
		var ok bool
		if file.Parsed, ok = s.parse(body); !ok {
			s.skip(rel, Unparsable)
			return
		}
	}
	s.out.Files = append(s.out.Files, file)
}

// dropClashes leaves out every file whose normalised path another one has: the
// index could hold only one of them, and which would be chance. files is sorted.
func dropClashes(files []File) ([]File, []Skip) {
	kept, skips := files[:0:0], []Skip(nil)
	for i := 0; i < len(files); {
		j := i + 1
		for j < len(files) && files[j].Path == files[i].Path {
			j++
		}
		if j == i+1 {
			kept = append(kept, files[i])
		} else {
			skips = append(skips, Skip{Path: files[i].Path, Reason: NameClash})
		}
		i = j
	}
	return kept, skips
}

var privateKeyName = regexp.MustCompile(`^id_(rsa|dsa|ecdsa|ed25519)`)

// skipByName leaves out hidden entries and names that usually hold secrets.
func skipByName(name string) Reason {
	if !utf8.ValidString(name) {
		return BadName
	}
	if strings.HasPrefix(name, ".") {
		return Hidden
	}
	low := strings.ToLower(name)
	switch path.Ext(low) {
	case ".env", ".pem", ".key", ".p12", ".kdbx":
		return SecretName
	}
	if privateKeyName.MatchString(low) || strings.Contains(low, "credential") || strings.Contains(low, "secret") || namesAPassword(name) {
		return SecretName
	}
	return ""
}

// The words for a password, in English and German. Written in one piece they
// are long enough to count anywhere in a name: Wlanpasswort.
var passwordWords = []string{
	"password", "passwd", "passphrase", "passwort", "passwoert", "passwört",
	"kennwort", "kennwoert", "kennwört", "zugangsdaten",
}

// splitPasswordName finds them written with "-", "_" or blanks inside, there
// as whole word parts only: "pass" in "compass word" is no part of one.
var splitPasswordName = regexp.MustCompile(`(?:^|\P{L})(?:pass[-_\t\p{Z}]+(?:words?|wds?|phrases?|wort(?:e|es|en|s)?|w(?:ö|oe)rt(?:e|er|ern)?)|` +
	`kenn[-_\t\p{Z}]+(?:wort(?:e|es|en|s)?|w(?:ö|oe)rt(?:e|er|ern)?)|zugangs[-_\t\p{Z}]+daten)(?:\P{L}|$)`)

// humps puts a blank where a capital starts a word: myPass, WLANPass.
func humps(name string) string {
	runes := []rune(name)
	var out strings.Builder
	for i, r := range runes {
		if i > 0 && unicode.IsUpper(r) && (unicode.IsLower(runes[i-1]) ||
			unicode.IsUpper(runes[i-1]) && i+1 < len(runes) && unicode.IsLower(runes[i+1])) {
			out.WriteByte(' ')
		}
		out.WriteRune(r)
	}
	return out.String()
}

func namesAPassword(name string) bool {
	name = norm.NFC.String(name) // macOS stores "ö" as two characters
	low := strings.ToLower(name)
	if slices.ContainsFunc(passwordWords, func(word string) bool { return strings.Contains(low, word) }) {
		return true
	}
	// A capital inside a name starts a word part too.
	return splitPasswordName.MatchString(low) ||
		splitPasswordName.MatchString(strings.ToLower(humps(name)))
}

func isNote(name string) bool {
	ext := strings.ToLower(path.Ext(name))
	return ext == ".md" || ext == ".markdown"
}

func (s *scanner) limit(name string) int64 {
	if isNote(name) && s.opts.MaxSize > MaxNoteSize {
		return MaxNoteSize
	}
	return s.opts.MaxSize
}

// parse keeps one note from ending the run: a defect in a parser skips it.
func (s *scanner) parse(body []byte) (n Note, ok bool) {
	defer func() {
		if recover() != nil {
			n, ok = Note{}, false
		}
	}()
	if s.opts.parse != nil {
		return s.opts.parse(body), true
	}
	return ParseNote(body), true
}

// openFolder opens dir, an absolute path without links, one folder at a time
// from the top, each the way the folders inside a vault are opened: what is a
// link, or was swapped between its check and its open, is refused, however
// the swaps are timed.
//
// A folder above that may be passed through and not listed cannot be opened,
// and below it a swap could not be seen: such a path is refused.
func openFolder(dir string, beforePart func(string)) (found *os.Root, err error) {
	sep := string(filepath.Separator)
	at := filepath.VolumeName(dir) + sep
	current, err := os.OpenRoot(at)
	if err != nil {
		return nil, err
	}
	defer func() {
		if found == nil && current != nil {
			_ = current.Close()
		}
	}()
	parts := strings.FieldsFunc(strings.TrimPrefix(filepath.Clean(dir), at), func(r rune) bool { return r == filepath.Separator })
	for _, part := range parts {
		at = filepath.Join(at, part)
		listed, err := current.Lstat(part)
		if err != nil {
			return nil, err
		}
		if beforePart != nil {
			beforePart(at)
		}
		if !listed.IsDir() {
			return nil, fmt.Errorf("%s: %w", dir, errReplaced)
		}
		next, err := current.OpenRoot(part + "/.")
		if errors.Is(err, os.ErrPermission) {
			return nil, fmt.Errorf("%s cannot be listed, so the path to the vault cannot be checked: %w", at, err)
		}
		if err != nil {
			return nil, err
		}
		if opened, err := next.Stat("."); err != nil || !os.SameFile(listed, opened) {
			_ = next.Close()
			return nil, fmt.Errorf("%s: %w", dir, errReplaced)
		}
		_ = current.Close()
		current = next
	}
	return current, nil
}

var errReplaced = errors.New("replaced while it was opened; nothing was read")
