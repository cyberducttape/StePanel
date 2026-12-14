// Package diagnostics contains shared observation consistency contracts.
package diagnostics

import (
	"context"
	"database/sql"
)

const GenerationSchema = `CREATE TABLE IF NOT EXISTS diagnostic_generation (
 id INTEGER PRIMARY KEY CHECK(id=1), generation INTEGER NOT NULL);
 INSERT OR IGNORE INTO diagnostic_generation(id,generation) VALUES(1,0);`

func Generation(ctx context.Context, db *sql.DB) (int64, error) {
	var value int64
	err := db.QueryRowContext(ctx, "SELECT generation FROM diagnostic_generation WHERE id=1").Scan(&value)
	return value, err
}

// Invalidate advances the epoch atomically across HTTP and worker processes.
func Invalidate(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, "UPDATE diagnostic_generation SET generation=generation+1 WHERE id=1")
	return err
}
