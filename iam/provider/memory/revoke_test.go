package memory

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/joaoprofile/gofi-sdk-go/iam/port"
	"github.com/joaoprofile/gofi-sdk-go/iam/types"
)

var _ port.SessionRevoker = (*Provider)(nil)

func TestRevokeIfActive(t *testing.T) {
	p := NewProvider()
	defer p.Stop()
	ctx := context.Background()
	_ = p.Save(ctx, &types.Session{ID: "s1", UserID: "u1", ExpiresAt: time.Now().Add(time.Hour)})

	if ok, err := p.RevokeIfActive(ctx, "s1"); !ok || err != nil {
		t.Fatalf("first revoke: ok=%v err=%v", ok, err)
	}
	if ok, err := p.RevokeIfActive(ctx, "s1"); ok || err != nil {
		t.Fatalf("second revoke: ok=%v err=%v, want false,nil", ok, err)
	}
}

func TestRevoke_KeepsHashAndAuthTimeForReuseDetection(t *testing.T) {
	p := NewTestProvider()
	ctx := context.Background()
	auth := time.Now().Add(-time.Hour)
	_ = p.Save(ctx, &types.Session{ID: "s1", UserID: "u1", RefreshTokenHash: "h", AuthTime: auth, ExpiresAt: time.Now().Add(time.Hour)})
	_ = p.Revoke(ctx, "s1")
	s, err := p.Get(ctx, "s1")
	if err != nil || !s.Revoked || s.RefreshTokenHash != "h" || !s.AuthTime.Equal(auth) {
		t.Fatalf("revoked record lost fields: %v %+v", err, s)
	}
}

// Revoke changes the stored session in place while Get copied it unlocked (run with -race).
func TestGet_ConcurrentWithRevoke(t *testing.T) {
	ctx := context.Background()
	p := NewTestProvider()
	var wg sync.WaitGroup
	for i := range 200 {
		id := fmt.Sprint(i)
		_ = p.Save(ctx, &types.Session{ID: id, UserID: "u1", ExpiresAt: time.Now().Add(time.Hour)})
		for range 4 {
			wg.Go(func() { _, _ = p.Get(ctx, id) })
		}
		wg.Go(func() { _ = p.Revoke(ctx, id) })
	}
	wg.Wait()
}

func TestRevoke_RecordsTheReasonOnce(t *testing.T) {
	ctx := context.Background()
	p := NewTestProvider()
	for _, id := range []string{"rotated", "ended", "all"} {
		_ = p.Save(ctx, &types.Session{ID: id, UserID: "u1", ExpiresAt: time.Now().Add(time.Hour)})
	}
	_, _ = p.RevokeIfActive(ctx, "rotated")
	_ = p.Revoke(ctx, "rotated") // must not hide the rotation
	_ = p.Revoke(ctx, "ended")
	_ = p.RevokeAllForUser(ctx, "u1")
	for id, want := range map[string]string{
		"rotated": types.RevokeReasonRotation, "ended": types.RevokeReasonEnded, "all": types.RevokeReasonEnded,
	} {
		if s, err := p.Get(ctx, id); err != nil || s.RevokeReason != want {
			t.Errorf("%s: err=%v reason=%q, want %q", id, err, s.RevokeReason, want)
		}
	}
}
