package retrypool

import (
	"context"
	"errors"
	"math/rand/v2"
	"net"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// IsTransient returns true if the error is safe to retry.
// Uses pgconn.SafeToRetry() plus additional network error checks.
func IsTransient(err error) bool {
	if err == nil {
		return false
	}

	// Never retry context cancellation or deadline exceeded
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}

	// pgconn.SafeToRetry checks if the query was never sent to the server
	// This is the safest indicator that retry won't cause duplicate operations
	if pgconn.SafeToRetry(err) {
		return true
	}

	// Check for specific network errors that indicate connection issues
	// These are safe to retry for read operations
	var netErr net.Error
	if errors.As(err, &netErr) {
		// Timeouts and temporary errors are retryable
		if netErr.Timeout() {
			return true
		}
	}

	// Check for specific syscall errors
	if errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ETIMEDOUT) {
		return true
	}

	// Check for PostgreSQL-specific transient errors
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		// Connection exception class (08xxx)
		// https://www.postgresql.org/docs/current/errcodes-appendix.html
		if strings.HasPrefix(pgErr.Code, "08") {
			return true
		}

		// Admin shutdown (57P01), crash shutdown (57P02), cannot connect now (57P03)
		switch pgErr.Code {
		case "57P01", "57P02", "57P03":
			return true
		}
	}

	// Check error message for common transient patterns
	errMsg := err.Error()
	transientPatterns := []string{
		"connection refused",
		"connection reset",
		"broken pipe",
		"no connection",
		"server closed",
		"connection timed out",
		"dial error",
		"i/o timeout",
	}

	for _, pattern := range transientPatterns {
		if strings.Contains(strings.ToLower(errMsg), pattern) {
			return true
		}
	}

	return false
}

// retryRow wraps pgx.Row to retry on transient Scan errors.
// The context is stored because pgx.Row.Scan() has no context parameter,
// but we need it to respect cancellation during retry waits.
//
//nolint:containedctx // Required: pgx.Row interface doesn't accept context in Scan()
type retryRow struct {
	pool       *pgxpool.Pool
	ctx        context.Context
	sql        string
	args       []any
	maxRetries int
	baseDelay  time.Duration
}

// Scan implements pgx.Row by retrying the query on transient errors.
func (r *retryRow) Scan(dest ...any) error {
	var err error

	for attempt := range r.maxRetries {
		row := r.pool.QueryRow(r.ctx, r.sql, r.args...)
		err = row.Scan(dest...)

		if err == nil || !IsTransient(err) {
			return err
		}

		// Don't retry pgx.ErrNoRows - it's not transient
		if errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		if attempt < r.maxRetries-1 {
			if waitErr := wait(r.ctx, r.baseDelay, attempt); waitErr != nil {
				return err
			}
		}
	}

	return err
}

// wait pauses for an exponentially increasing duration with jitter.
// Returns an error if the context is cancelled during the wait.
func wait(ctx context.Context, baseDelay time.Duration, attempt int) error {
	// Exponential backoff: base * 2^attempt
	delay := baseDelay * time.Duration(1<<attempt)

	// Add 25% jitter to prevent thundering herd
	jitter := time.Duration(rand.Float64() * 0.25 * float64(delay))
	delay += jitter

	// Cap at 5 seconds
	if delay > 5*time.Second {
		delay = 5 * time.Second
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(delay):
		return nil
	}
}
