package stepanel

import (
	"context"
	"database/sql"

	"github.com/cyberducttape/StePanel/internal/sqliteutil"
)

// immediateTx is a SQLite transaction that holds the database write lock
// from its first statement; see sqliteutil.ImmediateTx.
type immediateTx = sqliteutil.ImmediateTx

func beginImmediate(ctx context.Context, db *sql.DB) (*immediateTx, error) {
	return sqliteutil.BeginImmediate(ctx, db)
}
