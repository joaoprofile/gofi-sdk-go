package iam

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/joaoprofile/gofi-sdk-go/iam/core"
	"github.com/joaoprofile/gofi-sdk-go/iam/port"
	"github.com/joaoprofile/gofi-sdk-go/iam/provider/bcrypt"
	"github.com/joaoprofile/gofi-sdk-go/iam/provider/memory"
	"github.com/joaoprofile/gofi-sdk-go/iam/provider/password"
	redisprovider "github.com/joaoprofile/gofi-sdk-go/iam/provider/redis"
	"github.com/joaoprofile/gofi-sdk-go/iam/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidate_ClockSkewCapped(t *testing.T) {
	cfg := Config{Session: memory.NewTestProvider(), Security: SecurityConfig{ClockSkew: 6 * time.Minute}}
	assert.ErrorIs(t, validate(cfg), core.ErrClockSkewExceeded)
	cfg.Security.ClockSkew = 5 * time.Minute
	assert.NoError(t, validate(cfg))
}

func TestValidate_DummyPasswordHash(t *testing.T) {
	cfg := Config{Session: memory.NewTestProvider(), Security: SecurityConfig{DummyPasswordHash: "plain"}}
	assert.Error(t, validate(cfg))
	h, err := password.Hash("x")
	require.NoError(t, err)
	cfg.Security.DummyPasswordHash = h
	assert.NoError(t, validate(cfg))
}

func loginDir(t *testing.T) *directoryStub {
	t.Helper()
	hash, err := bcrypt.Hash("secret", bcrypt.MinCost)
	require.NoError(t, err)
	return &directoryStub{user: &types.User{ID: "u1", Email: "a@b.c", PasswordHash: hash, Active: true}}
}

// assertHardenedLogin checks throttling and single-use tickets end to end.
func assertHardenedLogin(t *testing.T, cfg DefaultConfig) {
	t.Helper()
	dir := loginDir(t)
	cfg.JWTSecret, cfg.User, cfg.Tenant, cfg.RBAC = "a-32-byte-secret-key-for-testing!", dir, dir, &stubRBACPort{}
	cfg.LoginMaxAttempts = 2
	svc, err := NewDefault(cfg)
	require.NoError(t, err)
	ctx := context.Background()

	res, err := svc.Authenticate(ctx, port.AuthInput{Email: "a@b.c", Password: "secret"})
	require.NoError(t, err)
	in := port.SelectTenantInput{UserID: res.UserID, TenantID: "t1", Module: "app", Ticket: res.Ticket}
	_, err = svc.SelectTenant(ctx, in)
	require.NoError(t, err)
	_, err = svc.SelectTenant(ctx, in)
	assert.ErrorIs(t, err, core.ErrInvalidTenantTicket, "ticket is single-use")

	for range 2 {
		_, err = svc.Authenticate(ctx, port.AuthInput{Email: "A@B.C", Password: "wrong", IPAddress: "10.0.0.1"})
		assert.ErrorIs(t, err, core.ErrInvalidCredentials)
	}
	_, err = svc.Authenticate(ctx, port.AuthInput{Email: "a@b.c", Password: "secret"})
	assert.ErrorIs(t, err, core.ErrTooManyAttempts, "locked out even with the right password")
}

func TestNewDefault_MemoryThrottlesAndConsumesTickets(t *testing.T) {
	assertHardenedLogin(t, DefaultConfig{})
}

func TestNewDefault_RedisThrottlesAndConsumesTickets(t *testing.T) {
	mr := miniredis.RunT(t)
	assertHardenedLogin(t, DefaultConfig{RedisAddr: mr.Addr()})
	assert.NotEmpty(t, mr.Keys())
}

func TestDefaultStores(t *testing.T) {
	s := defaultStores(DefaultConfig{LoginMaxAttempts: -1})
	assert.Nil(t, s.throttler, "negative disables throttling")
	assert.IsType(t, &memory.TicketStore{}, s.tickets)

	mr := miniredis.RunT(t)
	s = defaultStores(DefaultConfig{RedisAddr: mr.Addr()})
	assert.IsType(t, &redisprovider.LoginThrottler{}, s.throttler)
	assert.IsType(t, &redisprovider.TicketStore{}, s.tickets)
	s = defaultStores(DefaultConfig{RedisAddr: mr.Addr(), LoginMaxAttempts: -1})
	assert.Nil(t, s.throttler)
}

// eachStore runs fn against a service with in-memory stores and one with Redis.
func eachStore(t *testing.T, user port.UserPort, tenant port.TenantPort, fn func(*testing.T, *core.IAMService)) {
	t.Helper()
	for _, store := range []string{"memory", "redis"} {
		t.Run(store, func(t *testing.T) {
			cfg := DefaultConfig{JWTSecret: "a-32-byte-secret-key-for-testing!", User: user, Tenant: tenant, RBAC: &stubRBACPort{}}
			if store == "redis" {
				cfg.RedisAddr = miniredis.RunT(t).Addr()
			}
			svc, err := NewDefault(cfg)
			require.NoError(t, err)
			fn(t, svc)
		})
	}
}

// openSession logs the user of loginDir in.
func openSession(t *testing.T, svc *core.IAMService) *types.Session {
	t.Helper()
	ctx := context.Background()
	res, err := svc.Authenticate(ctx, port.AuthInput{Email: "a@b.c", Password: "secret"})
	require.NoError(t, err)
	s, err := svc.SelectTenant(ctx, port.SelectTenantInput{UserID: res.UserID, TenantID: "t1", Module: "app", Ticket: res.Ticket})
	require.NoError(t, err)
	return s
}

// slowDir keeps every password check open until release, so the attempts overlap.
type slowDir struct {
	*directoryStub
	checks  atomic.Int32
	release chan struct{}
}

func (d *slowDir) ValidatePassword(context.Context, string, string) error {
	d.checks.Add(1)
	<-d.release
	return core.ErrInvalidCredentials
}

// Attack: guesses sent in parallel all passed the check before any failure was recorded.
func TestLogin_ParallelGuessesGetNoMoreTriesThanTheLimit(t *testing.T) {
	dir := &slowDir{directoryStub: loginDir(t)}
	eachStore(t, dir, dir, func(t *testing.T, svc *core.IAMService) {
		dir.checks.Store(0)
		dir.release = make(chan struct{})
		const guesses = 40
		var throttled atomic.Int32
		var wg, refused sync.WaitGroup
		refused.Add(guesses - 5)
		for range guesses {
			wg.Go(func() {
				_, err := svc.Authenticate(context.Background(), port.AuthInput{Email: "a@b.c", Password: "guess", IPAddress: "10.0.0.1"})
				if errors.Is(err, core.ErrTooManyAttempts) {
					throttled.Add(1)
					refused.Done()
				}
			})
		}
		waitOrTimeout(&refused)
		close(dir.release)
		wg.Wait()
		assert.EqualValues(t, 5, dir.checks.Load(), "passwords checked: the documented limit")
		assert.EqualValues(t, guesses-5, throttled.Load())
		_, err := svc.Authenticate(context.Background(), port.AuthInput{Email: "a@b.c", Password: "secret"})
		assert.ErrorIs(t, err, core.ErrTooManyAttempts, "the 5 failures lock the account")
	})
}

func waitOrTimeout(wg *sync.WaitGroup) {
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
}

// hangUpDir answers a password check only once the client has gone away.
type hangUpDir struct {
	*directoryStub
	checking chan struct{}
}

func (d hangUpDir) ValidatePassword(ctx context.Context, _, _ string) error {
	d.checking <- struct{}{}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
	}
	return core.ErrInvalidCredentials
}

// Attack: closing only the write side of the connection cancels the request
// context while the response is still delivered, and the failure was not recorded.
func TestLogin_HalfClosedRequestStillCountsTheFailure(t *testing.T) {
	dir := hangUpDir{loginDir(t), make(chan struct{}, 1)}
	eachStore(t, dir, dir, func(t *testing.T, svc *core.IAMService) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			_, err := svc.Authenticate(r.Context(), port.AuthInput{Email: "a@b.c", Password: "guess"})
			if errors.Is(err, core.ErrTooManyAttempts) {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()

		attempt := func(hangUp bool) int {
			conn, err := net.Dial("tcp", srv.Listener.Addr().String())
			require.NoError(t, err)
			_, err = io.WriteString(conn, "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 0\r\n\r\n")
			require.NoError(t, err)
			if hangUp {
				<-dir.checking
				require.NoError(t, conn.(*net.TCPConn).CloseWrite())
			}
			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			require.NoError(t, err)
			_ = resp.Body.Close()
			_ = conn.Close()
			return resp.StatusCode
		}
		for range 5 {
			assert.Equal(t, http.StatusUnauthorized, attempt(true))
		}
		assert.Equal(t, http.StatusTooManyRequests, attempt(false), "the 5 failures lock the account")
	})
}

// A device that missed a logout comes back with its old refresh token. That
// used to count as theft and ended the sessions opened since, on every replay.
func TestRefresh_TokenOfAnEndedSessionKeepsNewerSessions(t *testing.T) {
	dir := loginDir(t)
	ctx := context.Background()
	ends := map[string]func(*core.IAMService, *types.Session) error{
		"logout":     func(svc *core.IAMService, s *types.Session) error { return svc.Logout(ctx, s.ID) },
		"logout all": func(svc *core.IAMService, _ *types.Session) error { return svc.LogoutAll(ctx, "u1") },
	}
	for name, end := range ends {
		t.Run(name, func(t *testing.T) {
			eachStore(t, dir, dir, func(t *testing.T, svc *core.IAMService) {
				old := openSession(t, svc)
				require.NoError(t, end(svc, old))
				current := openSession(t, svc)

				_, err := svc.RefreshToken(ctx, old.RefreshToken)
				assert.ErrorIs(t, err, core.ErrSessionRevoked)
				_, err = svc.ValidateToken(ctx, current.AccessToken)
				assert.NoError(t, err, "the newer session must survive")
			})
		})
	}
}

// Theft detection stays: the token of a rotated session revokes everything, once.
func TestRefresh_RotatedTokenRevokesAllButNotLaterLogins(t *testing.T) {
	dir := loginDir(t)
	ctx := context.Background()
	eachStore(t, dir, dir, func(t *testing.T, svc *core.IAMService) {
		stolen, other := openSession(t, svc), openSession(t, svc)
		rotated, err := svc.RefreshToken(ctx, stolen.RefreshToken)
		require.NoError(t, err)

		_, err = svc.RefreshToken(ctx, stolen.RefreshToken)
		assert.ErrorIs(t, err, core.ErrSessionRevoked)
		for _, s := range []*types.Session{rotated, other} {
			_, err = svc.ValidateToken(ctx, s.AccessToken)
			assert.ErrorIs(t, err, core.ErrSessionRevoked)
		}

		current := openSession(t, svc)
		_, err = svc.RefreshToken(ctx, stolen.RefreshToken)
		assert.ErrorIs(t, err, core.ErrSessionRevoked)
		_, err = svc.ValidateToken(ctx, current.AccessToken)
		assert.NoError(t, err, "replaying the token again must not reach a later login")
	})
}

// Attack: a ticket obtained before the password change opened a session after the logout-all.
func TestSelectTenant_RefusesTicketIssuedBeforeLogoutAll(t *testing.T) {
	dir := loginDir(t)
	ctx := context.Background()
	eachStore(t, dir, dir, func(t *testing.T, svc *core.IAMService) {
		res, err := svc.Authenticate(ctx, port.AuthInput{Email: "a@b.c", Password: "secret"})
		require.NoError(t, err)
		require.NoError(t, svc.LogoutAll(ctx, "u1"))

		_, err = svc.SelectTenant(ctx, port.SelectTenantInput{UserID: "u1", TenantID: "t1", Module: "app", Ticket: res.Ticket})
		assert.ErrorIs(t, err, core.ErrInvalidTenantTicket)
		openSession(t, svc) // a login right after the logout-all works
	})
}

// Attack: "user:<id>.x" read the session index of that user, and the store error
// told whether the user has sessions.
func TestRefresh_ForgedSessionIDReadsNoOtherKey(t *testing.T) {
	dir := loginDir(t)
	eachStore(t, dir, dir, func(t *testing.T, svc *core.IAMService) {
		openSession(t, svc)
		for _, tok := range []string{"user:u1.x", "user:nobody.x", "revoked_before:u1.x", strings.Repeat("a", 500) + ".x"} {
			_, err := svc.RefreshToken(context.Background(), tok)
			assert.ErrorIs(t, err, core.ErrTokenInvalid, tok)
		}
	})
}

// fakeIDP answers any discovery request and records its URL.
type fakeIDP struct{ url string }

func (f *fakeIDP) RoundTrip(r *http.Request) (*http.Response, error) {
	f.url = r.URL.String()
	issuer, _, _ := strings.Cut(f.url, "/.well-known")
	rec := httptest.NewRecorder()
	_, _ = fmt.Fprintf(rec, `{"issuer":%q,"authorization_endpoint":"https://idp.example/auth"}`, issuer)
	return rec.Result(), nil
}

// A restriction the provider ignored left the login open to any account.
func TestBuildIDPProvider_RestrictionsAreHonouredOrRefused(t *testing.T) {
	idp := &fakeIDP{}
	def := http.DefaultTransport
	http.DefaultTransport = idp
	t.Cleanup(func() { http.DefaultTransport = def })
	authURL := func(cfg IDPConfig) string {
		p, err := buildIDPProvider(cfg)
		require.NoError(t, err)
		res, err := p.AuthorizationURL(context.Background(), port.IDPAuthInput{State: "s"})
		require.NoError(t, err)
		return res.URL
	}

	assert.Contains(t, authURL(IDPConfig{Provider: "google", HostedDomain: "corp.example", Scopes: []string{"calendar"}}), "hd=corp.example")
	u := authURL(IDPConfig{Provider: "microsoft", TenantID: "organizations", Scopes: []string{"User.Read"}})
	assert.Contains(t, u, "User.Read")
	assert.Contains(t, idp.url, "/organizations/")

	for _, cfg := range []IDPConfig{
		{Provider: "microsoft", IssuerURL: "https://login.microsoftonline.com/tenant/v2.0"},
		{Provider: "microsoft", HostedDomain: "corp.example"},
		{Provider: "google", IssuerURL: "https://accounts.google.com"},
		{Provider: "google", TenantID: "organizations"},
		{Provider: "oidc", IssuerURL: "https://idp.example", AllowedTenants: []string{"t"}},
		{Provider: "oidc", IssuerURL: "http://idp.example"},
	} {
		_, err := buildIDPProvider(cfg)
		assert.Error(t, err, "%+v", cfg)
	}
}

func TestNewDefault_RefusesRedisAddrWithCredentials(t *testing.T) {
	for _, addr := range []string{"redis://cache:6379", "redis://app:s3cret@cache:6379/0", "app:s3cret@cache:6379"} {
		_, err := NewDefault(DefaultConfig{JWTSecret: strings.Repeat("k", 32), RedisAddr: addr})
		if !errors.Is(err, ErrInvalidRedisAddr) {
			t.Errorf("%s: err = %v, want ErrInvalidRedisAddr", addr, err)
		}
		if err != nil && strings.Contains(err.Error(), "s3cret") {
			t.Errorf("the error repeats the password: %v", err)
		}
	}
}
