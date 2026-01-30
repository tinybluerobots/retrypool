package retrypool

import (
	"context"
	"errors"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestIsTransient(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		expected bool
	}{
		{
			name:     "nil error",
			err:      nil,
			expected: false,
		},
		{
			name:     "context canceled",
			err:      context.Canceled,
			expected: false,
		},
		{
			name:     "deadline exceeded",
			err:      context.DeadlineExceeded,
			expected: false,
		},
		{
			name:     "generic error",
			err:      errors.New("some error"),
			expected: false,
		},
		{
			name:     "connection refused syscall",
			err:      syscall.ECONNREFUSED,
			expected: true,
		},
		{
			name:     "connection reset syscall",
			err:      syscall.ECONNRESET,
			expected: true,
		},
		{
			name:     "broken pipe syscall",
			err:      syscall.EPIPE,
			expected: true,
		},
		{
			name:     "connection refused in message",
			err:      errors.New("dial tcp: connection refused"),
			expected: true,
		},
		{
			name:     "connection reset in message",
			err:      errors.New("read: connection reset by peer"),
			expected: true,
		},
		{
			name:     "dial error in message",
			err:      errors.New("dial error: i/o timeout"),
			expected: true,
		},
		{
			name:     "server closed in message",
			err:      errors.New("server closed the connection unexpectedly"),
			expected: true,
		},
		{
			name:     "pg admin shutdown",
			err:      &pgconn.PgError{Code: "57P01"},
			expected: true,
		},
		{
			name:     "pg crash shutdown",
			err:      &pgconn.PgError{Code: "57P02"},
			expected: true,
		},
		{
			name:     "pg cannot connect now",
			err:      &pgconn.PgError{Code: "57P03"},
			expected: true,
		},
		{
			name:     "pg connection exception class",
			err:      &pgconn.PgError{Code: "08006"},
			expected: true,
		},
		{
			name:     "pg syntax error",
			err:      &pgconn.PgError{Code: "42601"},
			expected: false,
		},
		{
			name:     "pg unique violation",
			err:      &pgconn.PgError{Code: "23505"},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := IsTransient(tt.err)
			if result != tt.expected {
				t.Errorf("IsTransient(%v) = %v, want %v", tt.err, result, tt.expected)
			}
		})
	}
}

func TestIsTransient_WrappedErrors(t *testing.T) {
	// Test that wrapped errors are properly detected
	wrapped := errors.Join(
		errors.New("outer error"),
		syscall.ECONNREFUSED,
	)

	if !IsTransient(wrapped) {
		t.Error("IsTransient should return true for wrapped ECONNREFUSED")
	}
}

func TestIsTransient_NetError(t *testing.T) {
	// Create a timeout error
	timeoutErr := &timeoutNetError{}

	if !IsTransient(timeoutErr) {
		t.Error("IsTransient should return true for timeout net.Error")
	}
}

// timeoutNetError implements net.Error for testing
type timeoutNetError struct{}

func (e *timeoutNetError) Error() string   { return "timeout" }
func (e *timeoutNetError) Timeout() bool   { return true }
func (e *timeoutNetError) Temporary() bool { return true }

var _ net.Error = (*timeoutNetError)(nil)

func TestWait(t *testing.T) {
	// Test that wait respects context cancellation
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Cancel immediately

	err := wait(ctx, 100*time.Millisecond, 0)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("wait should return context.Canceled, got %v", err)
	}
}

func TestWait_ExponentialBackoff(t *testing.T) {
	// Test that wait actually waits (with some tolerance)
	ctx := context.Background()
	baseDelay := 10 * time.Millisecond

	start := time.Now()
	err := wait(ctx, baseDelay, 0)
	elapsed := time.Since(start)

	if err != nil {
		t.Fatalf("wait returned unexpected error: %v", err)
	}

	// Should wait at least baseDelay
	if elapsed < baseDelay {
		t.Errorf("wait elapsed %v, want at least %v", elapsed, baseDelay)
	}

	// Second attempt should wait ~2x base
	start = time.Now()
	err = wait(ctx, baseDelay, 1)
	elapsed = time.Since(start)

	if err != nil {
		t.Fatalf("wait returned unexpected error: %v", err)
	}

	// Should wait at least 2x baseDelay
	if elapsed < 2*baseDelay {
		t.Errorf("wait (attempt 1) elapsed %v, want at least %v", elapsed, 2*baseDelay)
	}
}

func TestWait_MaxDelay(t *testing.T) {
	// Test that wait is capped at 5 seconds
	ctx := context.Background()

	start := time.Now()
	// attempt 10 with 1s base would be 1024s without cap
	err := wait(ctx, time.Second, 10)
	elapsed := time.Since(start)

	if err != nil {
		t.Fatalf("wait returned unexpected error: %v", err)
	}

	// Should be capped at ~5 seconds (plus jitter, so allow up to 7s)
	if elapsed > 7*time.Second {
		t.Errorf("wait elapsed %v, want at most ~5s", elapsed)
	}
}
