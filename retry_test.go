package retrypool

import (
	"context"
	"errors"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
			assert.Equal(t, tt.expected, result, "IsTransient(%v)", tt.err)
		})
	}
}

func TestIsTransient_WrappedErrors(t *testing.T) {
	wrapped := errors.Join(
		errors.New("outer error"),
		syscall.ECONNREFUSED,
	)

	assert.True(t, IsTransient(wrapped), "wrapped ECONNREFUSED should be transient")
}

func TestIsTransient_NetError(t *testing.T) {
	timeoutErr := &timeoutNetError{}

	assert.True(t, IsTransient(timeoutErr), "timeout net.Error should be transient")
}

// timeoutNetError implements net.Error for testing.
type timeoutNetError struct{}

func (e *timeoutNetError) Error() string   { return "timeout" }
func (e *timeoutNetError) Timeout() bool   { return true }
func (e *timeoutNetError) Temporary() bool { return true }

var _ net.Error = (*timeoutNetError)(nil)

func TestWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := wait(ctx, 100*time.Millisecond, 0)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestWait_ExponentialBackoff(t *testing.T) {
	ctx := context.Background()
	baseDelay := 10 * time.Millisecond

	start := time.Now()
	err := wait(ctx, baseDelay, 0)
	elapsed := time.Since(start)

	require.NoError(t, err)
	assert.GreaterOrEqual(t, elapsed, baseDelay, "attempt 0 should wait at least baseDelay")

	start = time.Now()
	err = wait(ctx, baseDelay, 1)
	elapsed = time.Since(start)

	require.NoError(t, err)
	assert.GreaterOrEqual(t, elapsed, 2*baseDelay, "attempt 1 should wait at least 2x baseDelay")
}

func TestWait_MaxDelay(t *testing.T) {
	ctx := context.Background()

	start := time.Now()
	// attempt 10 with 1s base would be 1024s without cap
	err := wait(ctx, time.Second, 10)
	elapsed := time.Since(start)

	require.NoError(t, err)
	// Should be capped at ~5 seconds (plus jitter, so allow up to 7s)
	assert.LessOrEqual(t, elapsed, 7*time.Second, "wait should be capped at ~5s")
}
