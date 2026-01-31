// Package retrypool wraps pgxpool.Pool with automatic retry for transient errors.
package retrypool

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Default retry configuration.
const (
	DefaultMaxRetries = 3
	DefaultBaseDelay  = 100 * time.Millisecond
)

// Pool wraps *pgxpool.Pool with retry for transient errors.
// Implements the DBTX interface (Exec, Query, QueryRow) expected by sqlc-generated code.
type Pool struct {
	pool       *pgxpool.Pool
	maxRetries int
	baseDelay  time.Duration
}

// Option configures a Pool.
type Option func(*Pool)

// WithMaxRetries sets the maximum number of retry attempts.
func WithMaxRetries(n int) Option {
	return func(p *Pool) {
		if n > 0 {
			p.maxRetries = n
		}
	}
}

// WithBaseDelay sets the base delay for exponential backoff.
func WithBaseDelay(d time.Duration) Option {
	return func(p *Pool) {
		if d > 0 {
			p.baseDelay = d
		}
	}
}

// New wraps a pgxpool.Pool with default retry settings (3 attempts, 100ms base delay).
func New(pool *pgxpool.Pool, opts ...Option) *Pool {
	p := &Pool{
		pool:       pool,
		maxRetries: DefaultMaxRetries,
		baseDelay:  DefaultBaseDelay,
	}

	for _, opt := range opts {
		opt(p)
	}

	return p
}

// Exec executes a query with retry.
func (p *Pool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	var (
		tag pgconn.CommandTag
		err error
	)

	for attempt := range p.maxRetries {
		tag, err = p.pool.Exec(ctx, sql, args...)
		if err == nil || !IsTransient(err) {
			return tag, err
		}

		if attempt < p.maxRetries-1 {
			if waitErr := wait(ctx, p.baseDelay, attempt); waitErr != nil {
				return tag, err // Return original error if wait was cancelled
			}
		}
	}

	return tag, err
}

// Query executes a query returning rows, with retry.
func (p *Pool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	var (
		rows pgx.Rows
		err  error
	)

	for attempt := range p.maxRetries {
		rows, err = p.pool.Query(ctx, sql, args...)
		if err == nil || !IsTransient(err) {
			return rows, err
		}

		// Close rows from failed attempt to release the connection back to the pool
		if rows != nil {
			rows.Close()
		}

		if attempt < p.maxRetries-1 {
			if waitErr := wait(ctx, p.baseDelay, attempt); waitErr != nil {
				return rows, err
			}
		}
	}

	return rows, err
}

// QueryRow executes a query returning a single row.
// Returns a retryRow that retries on transient Scan errors.
func (p *Pool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return &retryRow{
		pool:       p.pool,
		ctx:        ctx,
		sql:        sql,
		args:       args,
		maxRetries: p.maxRetries,
		baseDelay:  p.baseDelay,
	}
}

// Pool returns the underlying *pgxpool.Pool for operations that don't need retry.
func (p *Pool) Pool() *pgxpool.Pool {
	return p.pool
}

// Close closes the underlying pool.
func (p *Pool) Close() {
	p.pool.Close()
}

// Ping verifies a connection to the database is still alive.
func (p *Pool) Ping(ctx context.Context) error {
	return p.pool.Ping(ctx)
}

// CopyFrom delegates to the underlying pool. No retry since CopyFrom is typically
// used within transactions where the whole transaction would be retried.
func (p *Pool) CopyFrom(ctx context.Context, tableName pgx.Identifier, columnNames []string, rowSrc pgx.CopyFromSource) (int64, error) {
	return p.pool.CopyFrom(ctx, tableName, columnNames, rowSrc)
}
