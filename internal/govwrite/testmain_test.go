package govwrite_test

import (
	"os"
	"testing"

	"go.klarlabs.de/mnemos/internal/store/sqlite/sqlitetest"
)

// New SQLite brains start as copies of one prepared brain.
func TestMain(m *testing.M) { os.Exit(sqlitetest.Main(m)) }
