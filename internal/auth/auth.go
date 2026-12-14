// Package auth implements invite redemption and bearer-token resolution.
//
// The rules this package exists to enforce:
//
//   - A GET on an invite consumes nothing. Link unfurlers fetch URLs, and a
//     self-consuming page burns the credential before a human taps it.
//   - An unknown invite, a revoked invite, and a wrong code word fail identically.
//     Any difference is an oracle for someone guessing.
//   - Nothing here logs or returns a secret, in whole or in part.
package auth

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/lmorchard/outpost-storage/internal/identity"
	"github.com/lmorchard/outpost-storage/internal/store"
)

// Error values. Every HTTP surface maps all of these to the same response, but
// internal callers (and tests) need to tell them apart.
var (
	// ErrUnknownInvite covers a secret that matches no row.
	ErrUnknownInvite = errors.New("auth: unknown invite")
	// ErrRevoked covers an invite whose revoked_at is set.
	ErrRevoked = errors.New("auth: invite revoked")
	// ErrWrongCode covers an invite with a code word and a non-matching attempt.
	ErrWrongCode = errors.New("auth: code word does not match")
	// ErrMissingCode covers an invite that declares a code word and a request
	// that supplied none.
	ErrMissingCode = errors.New("auth: code word required")
	// ErrRateLimited covers a request refused before any lookup.
	ErrRateLimited = errors.New("auth: rate limited")
)

// ExchangeResult is what a successful redemption yields.
type ExchangeResult struct {
	Token     string
	Member    *store.Member
	Namespace *store.Namespace
	Invite    *store.Invite
}

// Service performs invite redemption and token resolution.
type Service struct {
	store   *store.Store
	blinder *identity.Blinder
	limiter *Limiter

	// now is injectable so tests do not sleep.
	now func() time.Time
}

// Options configures a Service.
type Options struct {
	Store   *store.Store
	Blinder *identity.Blinder
	Limiter *Limiter
	// Now overrides the clock. Defaults to time.Now.
	Now func() time.Time
}

// New builds a Service.
func New(opts Options) (*Service, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("auth: Store is required")
	}
	if opts.Blinder == nil {
		return nil, fmt.Errorf("auth: Blinder is required")
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	limiter := opts.Limiter
	if limiter == nil {
		limiter = NewLimiter(10, time.Minute, now)
	}
	return &Service{store: opts.Store, blinder: opts.Blinder, limiter: limiter, now: now}, nil
}

// Lookup resolves a presented secret to an invite without mutating anything.
//
// This is the GET path. It is deliberately separate from Exchange so that "does
// this link exist" can be answered without ever being able to consume it.
func (s *Service) Lookup(ctx context.Context, secret string) (*store.Invite, error) {
	if secret == "" {
		return nil, ErrUnknownInvite
	}
	blind, err := s.blinder.BlindSecret(secret)
	if err != nil {
		return nil, ErrUnknownInvite
	}
	inv, err := s.store.InviteBySecretHash(ctx, blind)
	if err != nil {
		if errors.Is(err, store.ErrInviteNotFound) {
			return nil, ErrUnknownInvite
		}
		return nil, fmt.Errorf("auth: looking up invite: %w", err)
	}
	if !inv.RevokedAt.IsZero() {
		return nil, ErrRevoked
	}
	return inv, nil
}

// Exchange redeems a secret for a session token.
//
// rateKey identifies the requester for limiting (a client address). It is
// checked before any database work so a guessing loop costs nothing downstream.
func (s *Service) Exchange(ctx context.Context, secret, code, rateKey string) (*ExchangeResult, error) {
	if !s.limiter.Allow(rateKey) {
		return nil, ErrRateLimited
	}

	inv, err := s.Lookup(ctx, secret)
	if err != nil {
		return nil, err
	}

	// Code word check. An invite that declares one requires it; an invite that
	// does not must ignore a supplied code rather than fail, so a stale link in
	// someone's history keeps working.
	if inv.CodeHash != "" {
		if code == "" {
			return nil, ErrMissingCode
		}
		attempt, blindErr := s.blinder.BlindSecret(code)
		if blindErr != nil || !identity.Equal(attempt, inv.CodeHash) {
			return nil, ErrWrongCode
		}
	}

	member, err := s.store.Member(ctx, inv.MemberID)
	if err != nil {
		return nil, fmt.Errorf("auth: loading member: %w", err)
	}
	ns, err := s.store.Namespace(ctx, inv.Namespace)
	if err != nil {
		return nil, fmt.Errorf("auth: loading namespace: %w", err)
	}

	token, tokenHash, err := s.blinder.NewToken()
	if err != nil {
		return nil, fmt.Errorf("auth: minting token: %w", err)
	}
	if err := s.store.CreateToken(ctx, tokenHash, inv.InviteID); err != nil {
		return nil, fmt.Errorf("auth: storing token: %w", err)
	}
	s.store.TouchInvite(ctx, inv.InviteID)

	return &ExchangeResult{Token: token, Member: member, Namespace: ns, Invite: inv}, nil
}

// ResolveToken maps a bearer token to its member and namespace.
func (s *Service) ResolveToken(ctx context.Context, token string) (*store.Member, *store.Namespace, error) {
	if token == "" {
		return nil, nil, store.ErrTokenNotFound
	}
	blind, err := s.blinder.BlindSecret(token)
	if err != nil {
		return nil, nil, store.ErrTokenNotFound
	}
	member, ns, err := s.store.TokenOwner(ctx, blind)
	if err != nil {
		return nil, nil, err
	}
	s.store.TouchToken(ctx, blind)
	return member, ns, nil
}

// Limiter is a fixed-window rate limiter keyed by an arbitrary string.
//
// A fixed window is coarse and slightly generous at a boundary, but this guards
// an endpoint whose entire keyspace is a handful of invites: precision buys
// nothing, and a sliding window would mean keeping per-attempt timestamps for
// every source that has ever touched the service.
//
// The window is per key, and the map is pruned on each Allow call so a scan from
// many addresses cannot grow it without bound.
type Limiter struct {
	mu      sync.Mutex
	count   int
	window  time.Duration
	now     func() time.Time
	entries map[string]*windowEntry
	maxEntr int
}

type windowEntry struct {
	count   int
	resetAt time.Time
}

// NewLimiter builds a limiter permitting count requests per window.
func NewLimiter(count int, window time.Duration, now func() time.Time) *Limiter {
	if now == nil {
		now = time.Now
	}
	if count < 0 {
		count = 0
	}
	return &Limiter{
		count:   count,
		window:  window,
		now:     now,
		entries: make(map[string]*windowEntry),
		maxEntr: 10000,
	}
}

// Allow reports whether a request keyed by key may proceed, and consumes the
// slot if so. A count of zero disables limiting entirely, which is what a test
// or a deliberate open deployment wants.
func (l *Limiter) Allow(key string) bool {
	if l.count == 0 {
		return true
	}
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	l.prune(now)

	entry, ok := l.entries[key]
	if !ok || now.After(entry.resetAt) {
		l.entries[key] = &windowEntry{count: 1, resetAt: now.Add(l.window)}
		return true
	}
	if entry.count >= l.count {
		return false
	}
	entry.count++
	return true
}

// prune drops expired entries, and hard-caps the map if that is not enough.
//
// Without the cap, an attacker cycling source addresses could grow this map for
// the lifetime of the process. Dropping the whole table at the cap is crude and
// resets everyone's budget, which is a better failure than unbounded memory.
func (l *Limiter) prune(now time.Time) {
	if len(l.entries) >= l.maxEntr {
		l.entries = make(map[string]*windowEntry)
		return
	}
	// Cheap amortised sweep: every Allow call visits the whole map, which is fine
	// for a table this size and avoids a background goroutine.
	for k, e := range l.entries {
		if now.After(e.resetAt) {
			delete(l.entries, k)
		}
	}
}
