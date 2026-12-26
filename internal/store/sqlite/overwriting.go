package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"go.klarlabs.de/mnemos/internal/domain"
)

// overwritingConn is a connection on which SQLite overwrites what it deletes or
// moves with zeros (PRAGMA secure_delete). By default it only marks the space as
// free, and the bytes stay in the file.
//
// Every transaction that writes a decision's text needs it, not only the one that
// deletes it: recording a decision again and moving rows between pages leave
// copies too, and no later deletion can find those.
type overwritingConn struct {
	*sql.Conn
	before int // the setting to put back, -1 when there is none
}

// overwriting returns a connection of its own from the pool. A database that
// does not know the setting, such as a remote libSQL server, is written to
// without it.
func (r DecisionRepository) overwriting(ctx context.Context) (overwritingConn, error) {
	conn, err := r.db.Conn(ctx)
	if err != nil {
		return overwritingConn{}, fmt.Errorf("open connection: %w", err)
	}
	c := overwritingConn{Conn: conn, before: -1}
	if before, err := pragma(ctx, conn, "PRAGMA secure_delete"); err == nil {
		if _, err := pragma(ctx, conn, "PRAGMA secure_delete = ON"); err == nil {
			c.before = before
		}
	}
	return c, nil
}

// release puts the setting back and returns the connection to the pool.
func (c overwritingConn) release() {
	if c.before >= 0 {
		_, _ = pragma(context.Background(), c.Conn, fmt.Sprintf("PRAGMA secure_delete = %d", c.before))
	}
	_ = c.Close()
}

// emptyLog moves the write-ahead log into the database file and empties it: it
// holds the pages as they were before. That fails while somebody else reads.
func (c overwritingConn) emptyLog(ctx context.Context) domain.DeletedText {
	if c.before < 0 {
		return domain.DeletedTextUntilCleanup
	}
	if busy, err := pragma(ctx, c.Conn, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil || busy != 0 {
		return domain.DeletedTextInLog
	}
	return domain.DeletedTextGone
}

// pragma runs one and returns the first number it answers with.
func pragma(ctx context.Context, conn *sql.Conn, statement string) (int, error) {
	rows, err := conn.QueryContext(ctx, statement)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		return 0, errors.Join(rows.Err(), errors.New("no answer to "+statement))
	}
	columns, err := rows.Columns()
	if err != nil {
		return 0, err
	}
	first, rest := 0, make([]any, len(columns))
	for i := range rest {
		rest[i] = new(any)
	}
	rest[0] = &first
	if err := rows.Scan(rest...); err != nil {
		return 0, err
	}
	return first, rows.Err()
}
