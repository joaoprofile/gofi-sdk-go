package core

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/joaoprofile/gofi-sdk-go/iam/port"
	"github.com/joaoprofile/gofi-sdk-go/iam/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stubThrottler records calls; allowErr is returned by Allow.
type stubThrottler struct {
	allowErr error
	calls    []string
	attempts []port.LoginAttempt
}

func (s *stubThrottler) Allow(_ context.Context, a port.LoginAttempt) error {
	s.calls, s.attempts = append(s.calls, "allow"), append(s.attempts, a)
	return s.allowErr
}

func (s *stubThrottler) Failure(_ context.Context, a port.LoginAttempt) error {
	s.calls, s.attempts = append(s.calls, "failure"), append(s.attempts, a)
	return nil
}

func (s *stubThrottler) Success(_ context.Context, a port.LoginAttempt) error {
	s.calls, s.attempts = append(s.calls, "success"), append(s.attempts, a)
	return nil
}

// countingUser counts lookups so tests can prove Allow runs before them.
type countingUser struct {
	stubUserPort
	lookups int
}

func (u *countingUser) FindByEmail(ctx context.Context, email string) (*types.User, error) {
	u.lookups++
	return u.stubUserPort.FindByEmail(ctx, email)
}

func throttledAuth(user port.UserPort, th port.LoginThrottler, log *eventLog) port.AuthPort {
	return NewLocalAuth(LocalAuthConfig{
		User: user, Tenant: &stubTenantPort{}, Token: &stubTokenPort{}, Session: newMemSession(),
		Cfg: AuthConfig{ticketKey: ticketKey}, Emit: log.emit, Throttler: th,
	})
}

// Attack: unlimited password guessing against one account.
func TestAuthenticate_LockedOutBeforeLookupAndHashing(t *testing.T) {
	th := &stubThrottler{allowErr: ErrTooManyAttempts}
	user := &countingUser{user: &types.User{ID: "u1", Active: true}}
	log := &eventLog{}

	_, err := throttledAuth(user, th, log).Authenticate(context.Background(),
		port.AuthInput{Email: "  Alice@Example.COM ", Password: "guess", IPAddress: "10.0.0.1"})

	assert.ErrorIs(t, err, ErrTooManyAttempts)
	assert.Zero(t, user.lookups, "no lookup or hashing while locked out")
	assert.Equal(t, []string{"allow"}, th.calls)
	assert.Equal(t, port.LoginAttempt{Email: "alice@example.com", IPAddress: "10.0.0.1"}, th.attempts[0])
	require.NotEmpty(t, log.events)
	assert.Equal(t, types.EventLoginThrottled, log.events[0].Type)
}

func TestAuthenticate_RecordsFailuresAndSuccess(t *testing.T) {
	ctx := context.Background()
	th := &stubThrottler{}
	user := &countingUser{findErr: errors.New("not found")}
	auth := throttledAuth(user, th, &eventLog{})

	_, err := auth.Authenticate(ctx, port.AuthInput{Email: "ghost@x.io", Password: "p"})
	assert.ErrorIs(t, err, ErrInvalidCredentials)

	user.findErr, user.user, user.validateErr = nil, &types.User{ID: "u1", Active: true}, errors.New("bad")
	_, err = auth.Authenticate(ctx, port.AuthInput{Email: "a@x.io", Password: "p"})
	assert.ErrorIs(t, err, ErrInvalidCredentials)

	user.validateErr = nil
	_, err = auth.Authenticate(ctx, port.AuthInput{Email: "a@x.io", Password: "p"})
	require.NoError(t, err)

	assert.Equal(t, []string{"allow", "failure", "allow", "failure", "allow", "success"}, th.calls)
}

// A throttler outage fails closed rather than allowing unlimited guessing.
func TestAuthenticate_ThrottlerErrorFailsClosed(t *testing.T) {
	boom := errors.New("redis down")
	user := &countingUser{user: &types.User{ID: "u1", Active: true}}
	_, err := throttledAuth(user, &stubThrottler{allowErr: boom}, &eventLog{}).
		Authenticate(context.Background(), port.AuthInput{Email: "a@x.io", Password: "p"})
	assert.ErrorIs(t, err, boom)
	assert.Zero(t, user.lookups)
}

// cutoffSession adds the optional UserRevocationStore to memSession.
type cutoffSession struct {
	*memSession
	cutoff    time.Time
	cutoffErr error
	revokeErr error
}

func (c *cutoffSession) RevokedBefore(context.Context, string) (time.Time, error) {
	return c.cutoff, c.cutoffErr
}

func (c *cutoffSession) RevokeAllForUser(ctx context.Context, userID string) error {
	if c.revokeErr != nil {
		return c.revokeErr
	}
	c.cutoff = time.Now()
	return c.memSession.RevokeAllForUser(ctx, userID)
}

func cutoffAuth(sess port.SessionPort, tok port.TokenPort, log *eventLog) port.AuthPort {
	return NewLocalAuth(LocalAuthConfig{
		User:   &stubUserPort{user: &types.User{ID: "u1", Active: true}},
		Tenant: &stubTenantPort{tenants: []types.TenantAccess{{Tenant: types.Tenant{ID: "t1"}}}},
		Token:  tok, Session: sess, Emit: log.emit,
		Cfg: AuthConfig{ticketKey: ticketKey, accessTokenTTL: time.Minute, refreshTokenTTL: time.Hour},
	})
}

// Attack (race): a refresh running concurrently with LogoutAll saves a new
// session after RevokeAllForUser listed the user's sessions. The cut-off must
// reject it on validation and refresh.
func TestLogoutAll_CutoffRejectsSessionFromConcurrentRefresh(t *testing.T) {
	ctx := context.Background()
	sess := &cutoffSession{memSession: newMemSession()}
	tok := &captureSessionIDTokenPort{accessToken: "at"}
	auth := cutoffAuth(sess, tok, &eventLog{})

	s, err := auth.SelectTenant(ctx, port.SelectTenantInput{UserID: "u1", TenantID: "t1", Ticket: testTicket("u1")})
	require.NoError(t, err)
	// The racing refresh's session: same login (AuthTime), saved after the revocation.
	require.NoError(t, sess.RevokeAllForUser(ctx, "u1"))
	late := *s
	late.ID, late.Revoked, late.RevokedAt = "late", false, nil
	late.RefreshToken = "late.secret"
	late.RefreshTokenHash = hashToken(late.RefreshToken)
	require.NoError(t, sess.Save(ctx, &late))

	tok.parseClaims = &types.Claims{UserID: "u1", TenantID: "t1", SessionID: "late", ExpiresAt: time.Now().Add(time.Minute)}
	_, err = auth.ValidateToken(ctx, "at")
	assert.ErrorIs(t, err, ErrSessionRevoked)
	_, err = auth.RefreshToken(ctx, late.RefreshToken)
	assert.ErrorIs(t, err, ErrSessionRevoked)

	// A login after the cut-off works.
	fresh, err := auth.SelectTenant(ctx, port.SelectTenantInput{UserID: "u1", TenantID: "t1", Ticket: testTicket("u1")})
	require.NoError(t, err)
	tok.parseClaims.SessionID = fresh.ID
	_, err = auth.ValidateToken(ctx, "at")
	assert.NoError(t, err)

	sess.cutoffErr = errors.New("redis down")
	_, err = auth.ValidateToken(ctx, "at")
	assert.ErrorIs(t, err, sess.cutoffErr, "a cut-off lookup failure fails closed")
}

// RevokeAllForUser failures after a refresh token reuse used to be swallowed.
func TestRefresh_ReuseSurfacesRevokeAllError(t *testing.T) {
	ctx := context.Background()
	sess := &cutoffSession{memSession: newMemSession()}
	log := &eventLog{}
	auth := cutoffAuth(sess, &stubTokenPort{accessToken: "at"}, log)
	old, err := auth.SelectTenant(ctx, port.SelectTenantInput{UserID: "u1", TenantID: "t1", Ticket: testTicket("u1")})
	require.NoError(t, err)
	_, err = auth.RefreshToken(ctx, old.RefreshToken)
	require.NoError(t, err)

	sess.revokeErr = errors.New("redis down")
	_, err = auth.RefreshToken(ctx, old.RefreshToken)
	assert.ErrorIs(t, err, ErrSessionRevoked)
	assert.ErrorIs(t, err, sess.revokeErr)
	assert.Equal(t, []any{"refresh_token_reuse"}, log.reasons())
}

// Defense in depth: a token whose sid points at another user's or tenant's session.
func TestValidateToken_RejectsClaimsNotMatchingSession(t *testing.T) {
	ctx := context.Background()
	tok := &captureSessionIDTokenPort{accessToken: "at"}
	log := &eventLog{}
	auth := cutoffAuth(newMemSession(), tok, log)
	s, err := auth.SelectTenant(ctx, port.SelectTenantInput{UserID: "u1", TenantID: "t1", Ticket: testTicket("u1")})
	require.NoError(t, err)

	for _, c := range []types.Claims{
		{UserID: "u2", TenantID: "t1", SessionID: s.ID},
		{UserID: "u1", TenantID: "t2", SessionID: s.ID},
	} {
		tok.parseClaims = &c
		_, err = auth.ValidateToken(ctx, "at")
		assert.ErrorIs(t, err, ErrTokenInvalid)
	}
	assert.Equal(t, []any{"session_claims_mismatch", "session_claims_mismatch"}, log.reasons())
}

// The refresh keeps both extras; only ClaimsExtra is re-issued in the token.
func TestRefresh_KeepsExtrasSplit(t *testing.T) {
	ctx := context.Background()
	tok := &stubTokenPort{accessToken: "at"}
	auth := cutoffAuth(newMemSession(), tok, &eventLog{})
	s, err := auth.SelectTenant(ctx, port.SelectTenantInput{
		UserID: "u1", TenantID: "t1", Ticket: testTicket("u1"),
		ClaimsExtra: map[string]string{"role": "ADMIN"}, SessionExtra: map[string]string{"ext": "secret"},
	})
	require.NoError(t, err)
	next, err := auth.RefreshToken(ctx, s.RefreshToken)
	require.NoError(t, err)
	assert.Equal(t, "secret", next.SessionExtra["ext"])
	assert.Equal(t, map[string]any{"role": "ADMIN"}, tok.issued[len(tok.issued)-1].Extra)
}

// reservingThrottler is a stubThrottler that also reserves attempts.
type reservingThrottler struct{ stubThrottler }

func (s *reservingThrottler) Release(_ context.Context, a port.LoginAttempt) error {
	s.calls, s.attempts = append(s.calls, "release"), append(s.attempts, a)
	return nil
}

// A database outage must not lock users out; any other error still counts,
// since UserPorts return arbitrary errors for a wrong password.
func TestAuthenticate_StoreOutageIsNotAFailedLogin(t *testing.T) {
	outage := fmt.Errorf("query: %w", port.ErrUnavailable)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	found := &types.User{ID: "u1", Active: true}
	cases := map[string]struct {
		ctx  context.Context
		user *stubUserPort
		want string
	}{
		"lookup outage":    {context.Background(), &stubUserPort{findErr: outage}, "release"},
		"password outage":  {context.Background(), &stubUserPort{user: found, validateErr: outage}, "release"},
		"generic error":    {context.Background(), &stubUserPort{findErr: errors.New("db down")}, "failure"},
		"client hung up":   {cancelled, &stubUserPort{findErr: outage}, "failure"},
		"wrong password":   {context.Background(), &stubUserPort{user: found, validateErr: errors.New("bad")}, "failure"},
		"correct password": {context.Background(), &stubUserPort{user: found}, "success"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			th := &reservingThrottler{}
			_, err := throttledAuth(tc.user, th, &eventLog{}).Authenticate(tc.ctx, port.AuthInput{Email: "a@x.io", Password: "p"})
			assert.Equal(t, []string{"allow", tc.want}, th.calls)
			assert.NotEmpty(t, th.attempts[0].ID)
			assert.Equal(t, th.attempts[0], th.attempts[1], "the reservation is settled under the same ID")
			if tc.want == "release" {
				assert.ErrorIs(t, err, port.ErrUnavailable)
			}
		})
	}
}

// A throttler written before LoginAttempt.ID may count by the attempt itself.
func TestAuthenticate_NonReservingThrottlerGetsNoID(t *testing.T) {
	th := &stubThrottler{}
	_, err := throttledAuth(&stubUserPort{findErr: port.ErrUnavailable}, th, &eventLog{}).
		Authenticate(context.Background(), port.AuthInput{Email: "a@x.io", Password: "p"})
	assert.ErrorIs(t, err, port.ErrUnavailable)
	assert.Equal(t, []string{"allow"}, th.calls)
	assert.Empty(t, th.attempts[0].ID)
}

// Sessions revoked by the previous version carry no reason: they must still be
// treated as rotated, or the upgrade would hide the theft of their tokens.
func TestRefresh_RevokedSessionWithoutReasonIsTreatedAsReuse(t *testing.T) {
	ctx := context.Background()
	sess := &cutoffSession{memSession: newMemSession()}
	auth := cutoffAuth(sess, &stubTokenPort{accessToken: "at"}, &eventLog{})
	login := func() *types.Session {
		s, err := auth.SelectTenant(ctx, port.SelectTenantInput{UserID: "u1", TenantID: "t1", Ticket: testTicket("u1")})
		require.NoError(t, err)
		return s
	}
	old, current := login(), login()
	require.NoError(t, sess.Revoke(ctx, old.ID)) // memSession records no reason
	_, err := auth.RefreshToken(ctx, old.RefreshToken)
	assert.ErrorIs(t, err, ErrSessionRevoked)
	assert.True(t, sess.sessions[current.ID].Revoked)

	current = login()
	_, err = auth.RefreshToken(ctx, old.RefreshToken)
	assert.ErrorIs(t, err, ErrSessionRevoked)
	assert.False(t, sess.sessions[current.ID].Revoked, "older than the cut-off: cannot reach a later login")
}

// flakySession fails Save, or hangs up the client during it.
type flakySession struct {
	*memSession
	onSave func() error
}

func (f *flakySession) Save(ctx context.Context, s *types.Session) error {
	if f.onSave != nil {
		if err := f.onSave(); err != nil {
			return err
		}
	}
	return f.memSession.Save(ctx, s)
}

func (f *flakySession) Revoke(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return f.memSession.Revoke(ctx, id)
}

// The old session used to be revoked first: when the save failed, the client's
// retry with the only token it had counted as theft and ended every session.
func TestRefresh_FailedSaveKeepsTheCurrentToken(t *testing.T) {
	ctx := context.Background()
	sess := &flakySession{memSession: newMemSession()}
	auth := cutoffAuth(sess, &stubTokenPort{accessToken: "at"}, &eventLog{})
	s, err := auth.SelectTenant(ctx, port.SelectTenantInput{UserID: "u1", TenantID: "t1", Ticket: testTicket("u1")})
	require.NoError(t, err)

	sess.onSave = func() error { return errors.New("redis down") }
	_, err = auth.RefreshToken(ctx, s.RefreshToken)
	require.Error(t, err)
	sess.onSave = nil
	_, err = auth.RefreshToken(ctx, s.RefreshToken)
	assert.NoError(t, err, "the retry must work")
}

func TestRefresh_ClientHangingUpDoesNotStopTheRotation(t *testing.T) {
	sess := &flakySession{memSession: newMemSession()}
	auth := cutoffAuth(sess, &stubTokenPort{accessToken: "at"}, &eventLog{})
	s, err := auth.SelectTenant(context.Background(), port.SelectTenantInput{UserID: "u1", TenantID: "t1", Ticket: testTicket("u1")})
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	sess.onSave = func() error { cancel(); return nil }
	_, err = auth.RefreshToken(ctx, s.RefreshToken)
	require.NoError(t, err)
	assert.True(t, sess.sessions[s.ID].Revoked)
}
