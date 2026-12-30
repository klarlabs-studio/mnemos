package vault

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	_ "modernc.org/sqlite" // the index is a SQLite file
)

// Source is one indexed file.
type Source struct {
	ID       string `json:"id"`
	Path     string `json:"path"`
	Revision string `json:"revision"`
	Size     int64  `json:"size"`
	Note     bool   `json:"note"`
	Type     string `json:"type,omitempty"`
	Title    string `json:"title,omitempty"`
	Explicit string `json:"explicit_id,omitempty"`
}

// Edge is one link with where it leads.
type Edge struct {
	Source   string `json:"source"`
	SourceID string `json:"source_id"`
	Revision string `json:"revision"`
	Link
	Resolution
}

// Report says what an index run found.
type Report struct {
	Added        []string            `json:"added"`
	Changed      []string            `json:"changed"`
	Removed      []string            `json:"removed"`
	Unchanged    int                 `json:"unchanged"`
	Skipped      []Skip              `json:"skipped"`
	DuplicateIDs map[string][]string `json:"duplicate_ids,omitempty"`
	CaseClashes  [][]string          `json:"case_clashes,omitempty"`
	// Notes whose front matter could not be read.
	BadProperties []string `json:"bad_properties,omitempty"`
	// Sources are the files as this run indexed them, by path.
	Sources []Source `json:"-"`
}

// indexVersion is the format of the index file. An index of any other is
// built again from the files and the record.
const indexVersion = 1

const schema = `
DROP TABLE IF EXISTS sources;
DROP TABLE IF EXISTS links;
DROP TABLE IF EXISTS report;
CREATE TABLE IF NOT EXISTS sources (path TEXT PRIMARY KEY, id TEXT NOT NULL UNIQUE, body TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS links (source TEXT NOT NULL, ordinal INTEGER NOT NULL, target TEXT NOT NULL, link TEXT NOT NULL, resolved TEXT NOT NULL, resolution TEXT NOT NULL, PRIMARY KEY (source, ordinal));
CREATE INDEX IF NOT EXISTS links_resolved ON links (resolved, source, ordinal);
CREATE TABLE IF NOT EXISTS report (id INTEGER PRIMARY KEY CHECK (id = 1), body TEXT NOT NULL);`

func (s *Store) db(v Vault) (*sql.DB, error) {
	if err := ordinary(s.indexPath(v)); err != nil {
		return nil, err
	}
	// Made here, so that it is never readable by others, not even briefly.
	f, err := os.OpenFile(s.indexPath(v), os.O_CREATE, 0o600) //nolint:gosec // a name we made
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return s.openDB(v)
}

// openDB opens an index that exists and never makes one, so a reader cannot
// bring back the index of a vault that was just removed.
func (s *Store) openDB(v Vault) (*sql.DB, error) {
	if err := ordinary(s.indexPath(v)); err != nil {
		return nil, err
	}
	name := filepath.ToSlash(s.indexPath(v))
	if !strings.HasPrefix(name, "/") {
		name = "/" + name // a Windows drive
	}
	address := url.URL{Scheme: "file", Path: name, RawQuery: "mode=rw"}
	db, err := sql.Open("sqlite", address.String())
	if err != nil {
		return nil, err
	}
	// A reader and an index run wait for each other instead of failing.
	db.SetMaxOpenConns(1)
	// What a run deletes is overwritten in the same transaction.
	if _, err := db.Exec(`PRAGMA busy_timeout = 5000; PRAGMA secure_delete = ON`); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

type indexed struct {
	source Source
	links  []Link
	unread bool
}

// Index reads the vault and replaces its index in one transaction. A file that
// changed or vanished while being read keeps what was indexed before.
func (s *Store) Index(v Vault, opts Options) (Report, error) {
	var report Report
	release, err := s.lock(v.ID)
	if err != nil {
		return report, err
	}
	defer release()
	if v, err = s.registered(v); err != nil {
		return report, err
	}
	root, err := CheckRoot(v.Root)
	if err != nil {
		return report, err
	}
	if root != v.Root {
		return report, fmt.Errorf("%s now leads to another folder; remove the vault and add it again", v.Root)
	}
	// Read before anything is written: a record this version does not know
	// stays as it is.
	rec, err := s.readRecord(v)
	if err != nil {
		return report, err
	}
	opts.Parse, opts.Resolved, opts.Include = true, true, v.Include
	scanned, err := Scan(root, opts)
	if err != nil {
		return report, err
	}
	db, err := s.db(v)
	if err != nil {
		return report, err
	}
	defer func() { _ = db.Close() }()
	previous, err := load(db)
	if err != nil {
		return report, err
	}

	current := map[string]indexed{}
	claims := []claim{}
	for _, f := range scanned.Files {
		entry := indexed{source: Source{Path: f.Path, Revision: f.Revision, Size: f.Size, Note: f.Note}}
		if f.Note {
			n := f.Parsed
			entry.source.Type, entry.source.Title, entry.source.Explicit, entry.links = n.Type, n.Title, n.ID, n.Links
			if entry.unread = n.BadProperties; entry.unread {
				report.BadProperties = append(report.BadProperties, f.Path)
			}
			if entry.source.Title == "" {
				entry.source.Title = strings.TrimSuffix(path.Base(f.Path), path.Ext(f.Path))
			}
		}
		current[f.Path] = entry
	}
	for p, old := range previous {
		if _, ok := current[p]; !ok && keptFor(p, scanned.Skipped) && !leftOutByName(p, v.Include) {
			old.unread = true // so nothing about it counts as gone
			current[p] = old
		}
	}
	for p, entry := range current {
		claims = append(claims, claim{p, entry.source.Explicit, entry.unread})
	}
	report.DuplicateIDs = duplicates(claims)
	ids := rec.assign(v.ID, claims)
	for p, entry := range current {
		entry.source.ID = ids[p]
		current[p] = entry
	}
	compare(&report, previous, current)
	for _, entry := range current {
		report.Sources = append(report.Sources, entry.source)
	}
	sort.Slice(report.Sources, func(i, j int) bool { return report.Sources[i].Path < report.Sources[j].Path })
	report.Skipped = scanned.Skipped
	// The record first: it is what a rebuild needs. Should the index then not
	// be saved, the record goes back to what the index still says.
	before, err := s.readRecord(v)
	if err != nil {
		return report, err
	}
	if err := s.writeRecord(v, rec); err != nil {
		return report, err
	}
	err = s.failSave
	if err == nil {
		err = save(db, current, report)
	}
	if err != nil {
		return report, errors.Join(err, s.writeRecord(v, before))
	}
	// Rows that were deleted stay readable in the file's free pages, those of
	// earlier runs too. Rewriting it leaves only what is indexed now.
	err = s.failCompact
	if err == nil {
		_, err = db.Exec(`VACUUM`)
	}
	if err != nil {
		return report, fmt.Errorf("the index is saved, but what it no longer holds could not be cleared from its file; run index again: %w", err)
	}
	return report, nil
}

// leftOutByName reports whether the path, or a folder above it, is now left out
// for its name. That needs no reading, so nothing keeps such an entry.
func leftOutByName(p string, include []string) bool {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		why := skipByName(part)
		if why == SecretName && i == len(parts)-1 && slices.Contains(include, p) {
			continue
		}
		if why != "" {
			return true
		}
	}
	return false
}

// keptFor reports whether a path's last indexed state stays: it, or a folder
// above it, could not be read this time.
func keptFor(p string, skipped []Skip) bool {
	for _, s := range skipped {
		switch s.Reason {
		case Changed, Vanished, Unreadable, Unparsable:
			if p == s.Path || strings.HasPrefix(p, s.Path+"/") {
				return true
			}
		}
	}
	return false
}

func compare(r *Report, previous, current map[string]indexed) {
	had := map[string]indexed{}
	for _, e := range previous {
		had[e.source.ID] = e
	}
	seen := map[string]bool{}
	lower := map[string][]string{}
	for p, e := range current {
		lower[strings.ToLower(p)] = append(lower[strings.ToLower(p)], p)
		old, ok := had[e.source.ID]
		seen[e.source.ID] = true
		switch {
		case !ok:
			r.Added = append(r.Added, p)
		case old.source.Revision != e.source.Revision || old.source.Path != p:
			r.Changed = append(r.Changed, p)
		default:
			r.Unchanged++
		}
	}
	for id, e := range had {
		if !seen[id] {
			r.Removed = append(r.Removed, e.source.Path)
		}
	}
	for _, paths := range lower {
		if len(paths) > 1 {
			sort.Strings(paths)
			r.CaseClashes = append(r.CaseClashes, paths)
		}
	}
	sort.Strings(r.Added)
	sort.Strings(r.Changed)
	sort.Strings(r.Removed)
	sort.Slice(r.CaseClashes, func(i, j int) bool { return r.CaseClashes[i][0] < r.CaseClashes[j][0] })
}

func load(db *sql.DB) (map[string]indexed, error) {
	out := map[string]indexed{}
	if version, err := formatOf(db); err != nil || version != indexVersion {
		return out, err // nothing to carry over from another format
	}
	err := rows(db, func(scan func(...any) error) error {
		var body string
		var e indexed
		if err := scan(&body); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(body), &e.source); err != nil {
			return err
		}
		out[e.source.Path] = e
		return nil
	}, `SELECT body FROM sources`)
	if err != nil {
		return nil, err
	}
	err = rows(db, func(scan func(...any) error) error {
		var source, body string
		var l Link
		if err := scan(&source, &body); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(body), &l); err != nil {
			return err
		}
		e := out[source]
		e.links = append(e.links, l)
		out[source] = e
		return nil
	}, `SELECT source, link FROM links ORDER BY source, ordinal`)
	return out, err
}

// querier is a database or one transaction on it.
type querier interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

func rows(db querier, each func(func(...any) error) error, query string, args ...any) error {
	r, err := db.Query(query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	for r.Next() {
		if err := each(r.Scan); err != nil {
			return err
		}
	}
	return r.Err()
}

func save(db *sql.DB, current map[string]indexed, report Report) error {
	paths := make([]string, 0, len(current))
	for p := range current {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	targets := NewTargets(paths)
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var version int
	if err := tx.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	// Replacing the tables and the version is one step with filling them.
	if version != indexVersion {
		if _, err := tx.Exec(schema + fmt.Sprintf(";\nPRAGMA user_version = %d", indexVersion)); err != nil {
			return err
		}
	}
	for _, q := range []string{`DELETE FROM sources`, `DELETE FROM links`} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	for _, p := range paths {
		e := current[p]
		body, err := json.Marshal(e.source)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO sources (path, id, body) VALUES (?, ?, ?)`, p, e.source.ID, string(body)); err != nil {
			return err
		}
		for i, l := range e.links {
			res := targets.Resolve(p, l)
			link, errL := json.Marshal(l)
			resolution, errR := json.Marshal(res)
			if err := errors.Join(errL, errR); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO links (source, ordinal, target, link, resolved, resolution) VALUES (?, ?, ?, ?, ?, ?)`,
				p, i, l.Target, string(link), res.Path, string(resolution)); err != nil {
				return err
			}
		}
	}
	body, err := json.Marshal(report)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO report (id, body) VALUES (1, ?) ON CONFLICT (id) DO UPDATE SET body = excluded.body`, string(body)); err != nil {
		return err
	}
	return tx.Commit()
}

var errNotIndexed = errors.New("this vault has no index yet; run: mnemos vault index")

// read opens an index that was built. One of another format, or one no run
// finished, is built first.
func (s *Store) read(v Vault) (*sql.DB, error) {
	if _, err := os.Stat(s.indexPath(v)); errors.Is(err, os.ErrNotExist) {
		return nil, errNotIndexed
	}
	if s.opening != nil {
		s.opening()
	}
	db, err := s.openDB(v)
	if err != nil {
		return nil, err
	}
	version, err := formatOf(db)
	if err == nil && version == indexVersion {
		return db, nil
	}
	_ = db.Close()
	if err != nil {
		return nil, err
	}
	if s.DryRun {
		return nil, errors.New("this index has to be built again, which --dry-run does not do; run: mnemos vault index")
	}
	if _, err := s.Index(v, Options{}); err != nil {
		return nil, fmt.Errorf("build the index again: %w", err)
	}
	return s.openDB(v)
}

func formatOf(db *sql.DB) (version int, err error) {
	return version, db.QueryRow(`PRAGMA user_version`).Scan(&version)
}

// Sources lists the indexed files by path.
func (s *Store) Sources(v Vault) ([]Source, error) {
	db, err := s.read(v)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	var out []Source
	err = rows(db, func(scan func(...any) error) error {
		var body string
		var src Source
		if err := scan(&body); err != nil {
			return err
		}
		err := json.Unmarshal([]byte(body), &src)
		out = append(out, src)
		return err
	}, `SELECT body FROM sources ORDER BY path`)
	return out, err
}

// Links returns the links written in the file at p, or with back those that
// lead to it, in the order of source path and place.
func (s *Store) Links(v Vault, p string, back bool) ([]Edge, error) {
	p, err := vaultPath(p)
	if err != nil {
		return nil, err
	}
	db, err := s.read(v)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	// One transaction: the file that is found and its links are of one run.
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var known int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM sources WHERE path = ?`, p).Scan(&known); err != nil {
		return nil, err
	}
	if known == 0 {
		return nil, errors.New("no indexed file at that path (paths are relative to the vault)")
	}
	if s.between != nil {
		s.between()
	}
	column := "source"
	if back {
		column = "resolved"
	}
	return edges(tx, `WHERE l.`+column+` = ?`, p)
}

func edges(db querier, where string, args ...any) ([]Edge, error) {
	var out []Edge
	err := rows(db, func(scan func(...any) error) error {
		var source, link, resolution string
		var e Edge
		var src Source
		if err := scan(&source, &link, &resolution); err != nil {
			return err
		}
		if err := errors.Join(json.Unmarshal([]byte(source), &src), json.Unmarshal([]byte(link), &e.Link), json.Unmarshal([]byte(resolution), &e.Resolution)); err != nil {
			return err
		}
		e.Source, e.SourceID, e.Revision = src.Path, src.ID, src.Revision
		out = append(out, e)
		return nil
	}, `SELECT s.body, l.link, l.resolution FROM links l JOIN sources s ON s.path = l.source `+where+` ORDER BY l.source, l.ordinal`, args...)
	return out, err
}

// Problems are what a user may want to fix.
type Problems struct {
	Unresolved []Edge `json:"unresolved"`
	Ambiguous  []Edge `json:"ambiguous"`
	Report     Report `json:"last_run"`
}

// Check lists the links that lead nowhere or could lead to several files, and
// what the last run skipped or found twice.
func (s *Store) Check(v Vault) (Problems, error) {
	var out Problems
	db, err := s.read(v)
	if err != nil {
		return out, err
	}
	defer func() { _ = db.Close() }()
	// One transaction: the findings and the report are of the same run.
	tx, err := db.Begin()
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback() }()
	all, err := edges(tx, "")
	if err != nil {
		return out, err
	}
	for _, e := range all {
		switch e.Status {
		case Unresolved:
			out.Unresolved = append(out.Unresolved, e)
		case Ambiguous:
			out.Ambiguous = append(out.Ambiguous, e)
		case Explicit:
		}
	}
	if s.between != nil {
		s.between()
	}
	var body string
	if err := tx.QueryRow(`SELECT body FROM report WHERE id = 1`).Scan(&body); err != nil {
		return out, err
	}
	return out, json.Unmarshal([]byte(body), &out.Report)
}
