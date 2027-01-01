package port

import (
	"context"
	"errors"
	"time"
)

// ErrUnavailable marks a UserPort failure that says nothing about the
// credentials (database down). FindByEmail and ValidatePassword may return it,
// wrapped or not: the login fails with that error and the attempt is not
// counted against the user. Never return it for a wrong password or an unknown
// email, or guessing becomes unlimited.
var ErrUnavailable = errors.New("iam: user store unavailable")

// LoginAttempt identifies a login attempt for throttling. Email is already
// normalized (trimmed, lower-case); IPAddress may be empty.
type LoginAttempt struct {
	Email     string
	IPAddress string

	// ID is unique per attempt and the same in Allow and in the Failure, Success
	// or Release that follows, so a throttler can reserve the attempt in Allow.
	// The built-in login sets it only for a throttler that implements LoginReleaser.
	ID string
}

// LoginThrottler limits password guessing. The built-in login calls Allow
// before touching the user store or hashing, then Failure or Success.
// Built-in implementations: provider/redis and provider/memory.
//
// A throttler that only counts in Failure lets every request of a concurrent
// burst through. Implement LoginReleaser too, reserve the attempt in Allow and
// settle it in Failure, Success or Release. One that wraps a built-in throttler
// must forward Release, or the built-in one stops reserving.
type LoginThrottler interface {
	// Allow returns core.ErrTooManyAttempts while the email or the IP is locked out
	// or has as many attempts in progress as it has failures left.
	Allow(ctx context.Context, attempt LoginAttempt) error
	// Failure records a failed attempt and starts the lockout when a limit is reached.
	Failure(ctx context.Context, attempt LoginAttempt) error
	// Success clears the failures counted for the email.
	Success(ctx context.Context, attempt LoginAttempt) error
}

// LoginReleaser is implemented by a LoginThrottler that reserves attempts in
// Allow, keyed by LoginAttempt.ID. Release gives back an attempt that ended
// without a verdict (see ErrUnavailable), neither a failure nor a success.
type LoginReleaser interface {
	Release(ctx context.Context, attempt LoginAttempt) error
}

// TicketStore makes tenant tickets single-use. Consume records jti for ttl
// and reports false when it was already consumed (SETNX semantics).
// Built-in implementations: provider/redis and provider/memory.
type TicketStore interface {
	Consume(ctx context.Context, jti string, ttl time.Duration) (bool, error)
}

// UserRevocationStore is optionally implemented by a SessionPort.
// RevokeAllForUser records the cut-off first; RevokedBefore returns it (zero
// when never set), and sessions whose login (AuthTime) is not after it are
// rejected on validation and refresh, closing the race with a concurrent refresh.
type UserRevocationStore interface {
	RevokedBefore(ctx context.Context, userID string) (time.Time, error)
}

// DummyPasswordVerifier is optionally implemented by a UserPort. When the
// email is unknown, the built-in login calls it instead of the default dummy
// check, so both paths cost the same as ValidatePassword.
type DummyPasswordVerifier interface {
	DummyValidatePassword(ctx context.Context, password string)
}
