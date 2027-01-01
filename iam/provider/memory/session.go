// Package memory implements port.SessionPort in memory.
// Two modes are supported: with TTL for development and CI with periodic GC,
// and without TTL for unit tests with deterministic, goroutine-free behavior.
package memory

import (
	"context"
	"sync"
	"time"

	"github.com/joaoprofile/gofi-sdk-go/iam/core"
	"github.com/joaoprofile/gofi-sdk-go/iam/types"
)

// Provider implements port.SessionPort in memory.
type Provider struct {
	mu            sync.RWMutex
	sessions      map[string]*types.Session
	revokedBefore map[string]time.Time // userID -> RevokeAllForUser cut-off
	withTTL       bool
	stopGC        chan struct{}
}

// NewProvider creates an in-memory Provider with TTL and periodic GC.
// Suitable for development and ephemeral environments.
// Not suitable for multiple instances as it is not distributed.
func NewProvider() *Provider {
	p := &Provider{
		sessions:      make(map[string]*types.Session),
		revokedBefore: make(map[string]time.Time),
		withTTL:       true,
		stopGC:        make(chan struct{}),
	}
	go p.runGC(30 * time.Second)
	return p
}

// NewTestProvider creates an in-memory Provider without TTL and without goroutines.
// Intended exclusively for unit tests.
func NewTestProvider() *Provider {
	return &Provider{
		sessions:      make(map[string]*types.Session),
		revokedBefore: make(map[string]time.Time),
		withTTL:       false,
	}
}

// Save persists the session in memory. The raw RefreshToken is never stored.
func (p *Provider) Save(_ context.Context, session *types.Session) error {
	copy := *session
	copy.RefreshToken = "" // never store the raw token
	copy.AccessToken = ""  // bearer credential; the returned Session still carries it

	p.mu.Lock()
	p.sessions[session.ID] = &copy
	p.mu.Unlock()
	return nil
}

// Get retrieves a session by ID. Checks TTL if the provider was created with TTL enabled.
func (p *Provider) Get(_ context.Context, sessionID string) (*types.Session, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	s, ok := p.sessions[sessionID]
	if !ok {
		return nil, core.ErrSessionNotFound
	}
	// The GC removes the expired session.
	if p.withTTL && time.Now().After(s.ExpiresAt) && !s.Revoked {
		return nil, core.ErrSessionNotFound
	}

	// Copied under the lock: Revoke changes the stored session in place.
	copy := *s
	return &copy, nil
}

// Revoke invalidates a session by marking it as revoked. An already revoked
// session keeps its original revocation.
func (p *Provider) Revoke(_ context.Context, sessionID string) error {
	_, err := p.revoke(sessionID, "user", types.RevokeReasonEnded)
	return err
}

// RevokeIfActive revokes the session being rotated unless it is already revoked.
func (p *Provider) RevokeIfActive(_ context.Context, sessionID string) (bool, error) {
	return p.revoke(sessionID, "token_rotation", types.RevokeReasonRotation)
}

// revoke reports false when the session was already revoked.
func (p *Provider) revoke(sessionID, by, reason string) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	s, ok := p.sessions[sessionID]
	if !ok {
		return false, core.ErrSessionNotFound
	}
	if s.Revoked {
		return false, nil
	}
	now := time.Now()
	s.Revoked, s.RevokedAt, s.RevokedBy, s.RevokeReason = true, &now, by, reason
	return true, nil
}

// RevokeAllForUser invalidates all sessions for the given user and records the
// cut-off (see RevokedBefore) that also covers sessions a concurrent refresh opens.
func (p *Provider) RevokeAllForUser(_ context.Context, userID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := time.Now()
	p.revokedBefore[userID] = now
	for _, s := range p.sessions {
		if s.UserID == userID && !s.Revoked {
			s.Revoked, s.RevokedAt, s.RevokedBy, s.RevokeReason = true, &now, "system", types.RevokeReasonEnded
		}
	}
	return nil
}

// RevokedBefore implements port.UserRevocationStore; zero when never set.
func (p *Provider) RevokedBefore(_ context.Context, userID string) (time.Time, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.revokedBefore[userID], nil
}

// ListByUser returns the active sessions for the given user.
func (p *Provider) ListByUser(_ context.Context, userID string) ([]*types.Session, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()

	var result []*types.Session
	now := time.Now()
	for _, s := range p.sessions {
		if s.UserID != userID || s.Revoked {
			continue
		}
		if p.withTTL && now.After(s.ExpiresAt) {
			continue
		}
		copy := *s
		result = append(result, &copy)
	}
	return result, nil
}

// Stop terminates the GC goroutine. Call in a defer when using NewProvider in integration tests.
func (p *Provider) Stop() {
	if p.withTTL && p.stopGC != nil {
		close(p.stopGC)
	}
}

// runGC removes expired sessions periodically.
func (p *Provider) runGC(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			p.gc()
		case <-p.stopGC:
			return
		}
	}
}

// gc removes sessions that have been expired for more than 5 minutes.
// The 5-minute grace period allows detection of refresh token reuse after revocation.
func (p *Provider) gc() {
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, s := range p.sessions {
		if now.After(s.ExpiresAt.Add(5 * time.Minute)) {
			delete(p.sessions, id)
		}
	}
}
