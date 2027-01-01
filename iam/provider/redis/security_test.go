package redis

import (
	"context"
	"errors"
	"github.com/joaoprofile/gofi-sdk-go/iam/types"
	"testing"
	"time"

	"github.com/joaoprofile/gofi-sdk-go/iam/core"
	"github.com/joaoprofile/gofi-sdk-go/iam/port"
)

var (
	_ port.UserRevocationStore = (*Provider)(nil)
	_ port.LoginThrottler      = (*LoginThrottler)(nil)
	_ port.TicketStore         = (*TicketStore)(nil)
)

func TestRevokeAllForUser_RecordsCutoffAndPrunesIndex(t *testing.T) {
	p, mr := newTestProvider(t)
	ctx := context.Background()
	for _, id := range []string{"s1", "s2"} {
		if err := p.Save(ctx, newTestSession(id, "u1", time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	mr.Del("test:s2") // expired: must leave the index

	before := time.Now()
	if err := p.RevokeAllForUser(ctx, "u1"); err != nil {
		t.Fatal(err)
	}
	cutoff, err := p.RevokedBefore(ctx, "u1")
	if err != nil || cutoff.Before(before) {
		t.Fatalf("cutoff=%v err=%v, want >= %v", cutoff, err, before)
	}
	if members, _ := mr.SMembers("test:user:u1"); len(members) != 0 {
		t.Fatalf("index not pruned: %v", members)
	}
	if s, err := p.Get(ctx, "s1"); err != nil || !s.Revoked {
		t.Fatalf("s1 must stay readable and revoked (reuse detection): %v %+v", err, s)
	}
}

func TestRevokedBefore_ZeroWhenNeverSet(t *testing.T) {
	p, _ := newTestProvider(t)
	got, err := p.RevokedBefore(context.Background(), "nobody")
	if err != nil || !got.IsZero() {
		t.Fatalf("got=%v err=%v", got, err)
	}
}

// Individual failures used to be swallowed; they must be returned while the
// other sessions are still revoked.
func TestRevokeAllForUser_ReturnsErrors(t *testing.T) {
	p, mr := newTestProvider(t)
	ctx := context.Background()
	if err := p.Save(ctx, newTestSession("good", "u1", time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := p.Save(ctx, newTestSession("bad", "u1", time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := mr.Set("test:bad", "{not json"); err != nil {
		t.Fatal(err)
	}

	if err := p.RevokeAllForUser(ctx, "u1"); err == nil {
		t.Fatal("expected the corrupt session's error")
	}
	if s, _ := p.Get(ctx, "good"); s == nil || !s.Revoked {
		t.Fatal("the other sessions must still be revoked")
	}
}

func TestListByUser_PrunesRevokedAndExpired(t *testing.T) {
	p, mr := newTestProvider(t)
	ctx := context.Background()
	for _, id := range []string{"live", "revoked", "gone"} {
		if err := p.Save(ctx, newTestSession(id, "u1", time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Revoke(ctx, "revoked"); err != nil {
		t.Fatal(err)
	}
	mr.Del("test:gone")

	list, err := p.ListByUser(ctx, "u1")
	if err != nil || len(list) != 1 || list[0].ID != "live" {
		t.Fatalf("list=%v err=%v", list, err)
	}
	if members, _ := mr.SMembers("test:user:u1"); len(members) != 1 || members[0] != "live" {
		t.Fatalf("index=%v, want [live]", members)
	}
}

func TestRevokeAllForUser_CutoffWriteFails(t *testing.T) {
	p, mr := newTestProvider(t)
	mr.Close()
	if err := p.RevokeAllForUser(context.Background(), "u1"); err == nil {
		t.Fatal("expected error when Redis is down")
	}
	if _, err := p.RevokedBefore(context.Background(), "u1"); err == nil {
		t.Fatal("expected error when Redis is down")
	}
}

func TestLoginThrottler_LocksEmailAfterMaxAttempts(t *testing.T) {
	p, mr := newTestProvider(t)
	th := NewLoginThrottler(p.Client(), ThrottleConfig{MaxAttempts: 3, Lockout: time.Minute})
	ctx := context.Background()
	at := port.LoginAttempt{Email: "a@b.c", IPAddress: "10.0.0.1"}

	for range 2 {
		if err := th.Failure(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := th.Allow(ctx, at); err != nil {
		t.Fatalf("below the limit: %v", err)
	}
	if err := th.Failure(ctx, at); err != nil {
		t.Fatal(err)
	}
	if err := th.Allow(ctx, at); !errors.Is(err, core.ErrTooManyAttempts) {
		t.Fatalf("err=%v, want ErrTooManyAttempts", err)
	}
	// Another IP does not unlock the email.
	if err := th.Allow(ctx, port.LoginAttempt{Email: "a@b.c", IPAddress: "10.0.0.2"}); !errors.Is(err, core.ErrTooManyAttempts) {
		t.Fatalf("err=%v", err)
	}
	for _, k := range mr.Keys() {
		if k == "a@b.c" || k == "10.0.0.1" {
			t.Fatalf("raw email/IP stored as key: %v", mr.Keys())
		}
	}
	mr.FastForward(time.Minute + time.Second)
	if err := th.Allow(ctx, at); err != nil {
		t.Fatalf("lockout must expire: %v", err)
	}
}

func TestLoginThrottler_LocksIPAcrossEmails(t *testing.T) {
	p, _ := newTestProvider(t)
	th := NewLoginThrottler(p.Client(), ThrottleConfig{MaxAttempts: 100, IPMaxAttempts: 3})
	ctx := context.Background()
	for _, email := range []string{"a", "b", "c"} {
		if err := th.Failure(ctx, port.LoginAttempt{Email: email, IPAddress: "10.0.0.9"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := th.Allow(ctx, port.LoginAttempt{Email: "d", IPAddress: "10.0.0.9"}); !errors.Is(err, core.ErrTooManyAttempts) {
		t.Fatalf("err=%v, want IP lockout", err)
	}
}

func TestLoginThrottler_SuccessResetsEmailWindow(t *testing.T) {
	p, _ := newTestProvider(t)
	th := NewLoginThrottler(p.Client(), ThrottleConfig{MaxAttempts: 2})
	ctx := context.Background()
	at := port.LoginAttempt{Email: "a@b.c"}
	_ = th.Failure(ctx, at)
	if err := th.Success(ctx, at); err != nil {
		t.Fatal(err)
	}
	_ = th.Failure(ctx, at)
	if err := th.Allow(ctx, at); err != nil {
		t.Fatalf("success must reset the window: %v", err)
	}
}

func TestLoginThrottler_StoreErrors(t *testing.T) {
	p, mr := newTestProvider(t)
	th := NewLoginThrottler(p.Client(), ThrottleConfig{})
	mr.Close()
	ctx := context.Background()
	at := port.LoginAttempt{Email: "a"}
	if th.Allow(ctx, at) == nil || th.Failure(ctx, at) == nil || th.Success(ctx, at) == nil {
		t.Fatal("expected errors when Redis is down")
	}
}

func TestTicketStore_SingleUse(t *testing.T) {
	p, mr := newTestProvider(t)
	s := NewTicketStore(p.Client(), "")
	ctx := context.Background()
	first, err := s.Consume(ctx, "jti-1", time.Minute)
	if err != nil || !first {
		t.Fatalf("first=%v err=%v", first, err)
	}
	again, err := s.Consume(ctx, "jti-1", time.Minute)
	if err != nil || again {
		t.Fatalf("reuse accepted: %v %v", again, err)
	}
	if !mr.Exists("iam:ticket:jti-1") {
		t.Fatal("default prefix not applied")
	}
	mr.Close()
	if _, err := s.Consume(ctx, "jti-2", time.Minute); err == nil {
		t.Fatal("expected error when Redis is down")
	}
}

var _ port.LoginReleaser = (*LoginThrottler)(nil)

func TestLoginThrottler_ReservesAttemptsInProgress(t *testing.T) {
	p, mr := newTestProvider(t)
	th := NewLoginThrottler(p.Client(), ThrottleConfig{MaxAttempts: 3, Window: time.Minute, Lockout: 5 * time.Minute})
	ctx := context.Background()
	at := func(id string) port.LoginAttempt { return port.LoginAttempt{Email: "a", IPAddress: "ip", ID: id} }

	for _, id := range []string{"1", "2", "3"} {
		if err := th.Allow(ctx, at(id)); err != nil {
			t.Fatalf("attempt %s: %v", id, err)
		}
	}
	if err := th.Allow(ctx, at("4")); !errors.Is(err, core.ErrTooManyAttempts) {
		t.Fatalf("err=%v, want the limit to cover attempts in progress", err)
	}
	// A reservation and its failure count once: two failures do not lock.
	for _, id := range []string{"1", "2"} {
		if err := th.Failure(ctx, at(id)); err != nil {
			t.Fatal(err)
		}
	}
	if err := th.Release(ctx, at("3")); err != nil {
		t.Fatal(err)
	}
	if err := th.Allow(ctx, at("5")); err != nil {
		t.Fatalf("the released slot must be free: %v", err)
	}
	if err := th.Success(ctx, at("5")); err != nil {
		t.Fatal(err)
	}
	if err := th.Allow(ctx, at("6")); err != nil {
		t.Fatalf("success must clear the email: %v", err)
	}
	if ids, _ := mr.ZMembers(th.keys(at(""))[1].pending); len(ids) != 1 || ids[0] != "6" {
		t.Fatalf("pending for the IP=%v, want only attempt 6", ids)
	}
	// Attempt 6 is abandoned: it holds its slot for the window, then expires.
	_, _ = th.Failure(ctx, at("7")), th.Failure(ctx, at("8"))
	if err := th.Allow(ctx, at("9")); !errors.Is(err, core.ErrTooManyAttempts) {
		t.Fatalf("err=%v, want the abandoned attempt to count", err)
	}
	mr.FastForward(time.Minute + time.Second)
	if err := th.Allow(ctx, at("10")); err != nil {
		t.Fatalf("abandoned reservation must expire: %v", err)
	}
}

func TestRevoke_RecordsTheReasonOnce(t *testing.T) {
	p, _ := newTestProvider(t)
	ctx := context.Background()
	for _, id := range []string{"rotated", "ended", "all"} {
		if err := p.Save(ctx, newTestSession(id, "u1", time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = p.RevokeIfActive(ctx, "rotated")
	_ = p.Revoke(ctx, "rotated") // must not hide the rotation
	_ = p.Revoke(ctx, "ended")
	_ = p.RevokeAllForUser(ctx, "u1")
	for id, want := range map[string]string{
		"rotated": types.RevokeReasonRotation, "ended": types.RevokeReasonEnded, "all": types.RevokeReasonEnded,
	} {
		if s, err := p.Get(ctx, id); err != nil || s.RevokeReason != want {
			t.Errorf("%s: err=%v session=%+v, want reason %q", id, err, s, want)
		}
	}
}

// A logout that loses the transaction to another writer must still revoke.
func TestRevoke_RetriesAfterAConcurrentSave(t *testing.T) {
	p, _ := newTestProvider(t)
	ctx := context.Background()
	s := newTestSession("s1", "u1", time.Hour)
	if err := p.Save(ctx, s); err != nil {
		t.Fatal(err)
	}
	p.beforeRevokeCommit = func() {
		p.beforeRevokeCommit = nil
		if err := p.Save(ctx, s); err != nil {
			t.Error(err)
		}
	}
	if err := p.Revoke(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if got, err := p.Get(ctx, "s1"); err != nil || !got.Revoked {
		t.Fatalf("session still live after Revoke: %v %+v", err, got)
	}
}

// A session near its end shortened the user index, hiding the longer ones from ListByUser.
func TestSave_ShortSessionKeepsLongerOnesListed(t *testing.T) {
	p, mr := newTestProvider(t)
	ctx := context.Background()
	for id, ttl := range map[string]time.Duration{"long": 24 * time.Hour, "short": time.Hour} {
		if err := p.Save(ctx, newTestSession(id, "u1", ttl)); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Save(ctx, newTestSession("short2", "u1", time.Hour)); err != nil {
		t.Fatal(err)
	}
	mr.FastForward(2 * time.Hour)
	list, err := p.ListByUser(ctx, "u1")
	if err != nil || len(list) != 1 || list[0].ID != "long" {
		t.Fatalf("list=%v err=%v, want the long session", list, err)
	}
}
