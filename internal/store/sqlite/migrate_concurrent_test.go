package sqlite

import (
	"path/filepath"
	"strings"
	"testing"
)

// Two processes can open a brain of an older version at once: after an update,
// the hooks of several sessions do. The second may have looked at the columns
// before the first added them.
func TestMigrate_AnotherProcessAddsTheColumnsFirst(t *testing.T) {
	path := emptyBrainPath(t)
	first, second := openAt(t, path), openAt(t, path)
	defer func() { _, _ = first.Close(), second.Close() }()

	dropped := []string{"half_life_classifier", "extracted_by"}
	for _, column := range dropped {
		if _, err := first.Exec("ALTER TABLE claims DROP COLUMN " + column); err != nil {
			t.Fatalf("drop %s: %v", column, err)
		}
	}
	before, err := presentColumns(second)
	if err != nil {
		t.Fatal(err)
	}
	for _, column := range dropped {
		if before["claims"][column] {
			t.Fatalf("precondition: claims.%s should be gone", column)
		}
	}
	if err := migrate(first); err != nil {
		t.Fatalf("first process: %v", err)
	}

	if err := addMissingColumns(second, before); err != nil {
		t.Errorf("second process: %v", err)
	}
	for _, column := range dropped {
		if has, err := columnExists(second, "claims", column); err != nil || !has {
			t.Errorf("claims.%s: present=%v, %v", column, has, err)
		}
	}
}

// Only a column that is there now excuses a failed ALTER.
func TestMigrate_AColumnThatCannotBeAddedIsAnError(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1) // the pragma below belongs to one connection
	for _, stmt := range []string{
		"ALTER TABLE claims DROP COLUMN extracted_by",
		"PRAGMA query_only = ON",
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	err := migrate(db)
	if err == nil || !strings.Contains(err.Error(), "add claims.extracted_by") {
		t.Errorf("migrate on a read-only connection: %v; want the failed column named", err)
	}
}

// A table that is not mnemos' own may need a module this program lacks.
func TestOpen_IgnoresAForeignVirtualTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "foreign.db")
	db := openAt(t, path)
	db.SetMaxOpenConns(1) // the pragma below belongs to one connection
	for _, stmt := range []string{
		"PRAGMA writable_schema = ON",
		`INSERT INTO sqlite_master (type, name, tbl_name, rootpage, sql)
			VALUES ('table', 'foreign_index', 'foreign_index', 0, 'CREATE VIRTUAL TABLE foreign_index USING no_such_module(x)')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	again, err := open(path)
	if err != nil {
		t.Fatalf("open a brain with a foreign virtual table: %v", err)
	}
	defer func() { _ = again.Close() }()
	if _, err := again.Exec("SELECT * FROM foreign_index"); err == nil || !strings.Contains(err.Error(), "no such module") {
		t.Fatalf("precondition: the foreign table should need a missing module, got %v", err)
	}
}
