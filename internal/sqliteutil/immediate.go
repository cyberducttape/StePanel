package sqliteutil

import (
	"context"
	"database/sql"
	"fmt"
)

// ImmediateTx is a SQLite transaction that holds the database write lock
// from its first statement. A deferred transaction that reads and then
// writes cannot upgrade a read snapshot that another process's commit made
// stale: SQLite fails the write at once instead of waiting out the busy
// timeout. Taking the lock first (BEGIN IMMEDIATE) makes the transaction
// wait for the other writer instead.
type ImmediateTx struct {
	ctx  context.Context
	conn *sql.Conn
	done bool
}

// QueryRower is the read surface shared by *sql.DB and ImmediateTx. Passing
// this interface into transaction-aware callbacks keeps their reads on the
// transaction's already-reserved connection.
type QueryRower interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// BeginImmediate starts a transaction that takes the write lock first.
func BeginImmediate(ctx context.Context, db *sql.DB) (*ImmediateTx, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("open transaction connection: %w", err)
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		conn.Close()
		return nil, fmt.Errorf("begin immediate transaction: %w", err)
	}
	return &ImmediateTx{ctx: ctx, conn: conn}, nil
}

// Exec runs a statement inside the transaction.
func (t *ImmediateTx) Exec(query string, args ...any) (sql.Result, error) {
	return t.conn.ExecContext(t.ctx, query, args...)
}

// Query runs a query inside the transaction.
func (t *ImmediateTx) Query(query string, args ...any) (*sql.Rows, error) {
	return t.conn.QueryContext(t.ctx, query, args...)
}

// QueryRow runs a single-row query inside the transaction.
func (t *ImmediateTx) QueryRow(query string, args ...any) *sql.Row {
	return t.conn.QueryRowContext(t.ctx, query, args...)
}

// QueryRowContext reads on the transaction connection. The supplied context
// can cancel the query without acquiring another connection from the pool.
func (t *ImmediateTx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return t.conn.QueryRowContext(ctx, query, args...)
}

// Commit commits the transaction and returns its connection to the pool.
func (t *ImmediateTx) Commit() error {
	if t.done {
		return sql.ErrTxDone
	}
	t.done = true
	defer t.conn.Close()
	if _, err := t.conn.ExecContext(t.ctx, "COMMIT"); err != nil {
		// Never return a connection to the pool with the transaction open.
		_, _ = t.conn.ExecContext(context.Background(), "ROLLBACK") // best-effort: COMMIT already failed and its error is returned
		return err
	}
	return nil
}

// Rollback is a no-op after Commit, so it can always be deferred.
func (t *ImmediateTx) Rollback() error {
	if t.done {
		return nil
	}
	t.done = true
	defer t.conn.Close()
	_, err := t.conn.ExecContext(context.Background(), "ROLLBACK")
	return err
}
