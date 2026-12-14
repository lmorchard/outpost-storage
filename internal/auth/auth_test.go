package auth

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/lmorchard/outpost-storage/internal/identity"
	"github.com/lmorchard/outpost-storage/internal/store"
)

type fixture struct {
	svc      *Service
	store    *store.Store
	ns       *store.Namespace
	member   *store.Member
	secret   string
	inviteID string
	clock    *fakeClock
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) Now() time.Time          { return c.t }
func (c *fakeClock) Advance(d time.Duration) { c.t = c.t.Add(d) }

func newFixture(t *testing.T, code string) *fixture {
	t.Helper()
	ctx := context.Background()

	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	ns, err := st.CreateNamespace(ctx, store.NewNamespace{
		Name:       "wishlist",
		Preset:     store.PresetGroupHidden,
		SchemaJSON: `{"type":"object"}`,
		BlindTo:    []string{"les"},
		Exclusive:  true,
	})
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	member, err := st.CreateMember(ctx, store.NewMember{
		ID: "m1", Namespace: "wishlist", DisplayName: "Sue",
	})
	if err != nil {
		t.Fatalf("CreateMember: %v", err)
	}

	blinder, err := identity.NewBlinder([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewBlinder: %v", err)
	}

	secret, secretHash, err := blinder.NewInviteSecret()
	if err != nil {
		t.Fatalf("NewInviteSecret: %v", err)
	}

	codeHash := ""
	if code != "" {
		codeHash, err = blinder.BlindSecret(code)
		if err != nil {
			t.Fatalf("BlindSecret: %v", err)
		}
	}

	inv, err := st.CreateInvite(ctx, store.NewInvite{
		InviteID:   "i1",
		Namespace:  "wishlist",
		MemberID:   "m1",
		SecretHash: secretHash,
		CodeHash:   codeHash,
		Label:      "Mom",
	})
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}

	clock := &fakeClock{t: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)}
	svc, err := New(Options{
		Store:   st,
		Blinder: blinder,
		Limiter: NewLimiter(3, time.Minute, clock.Now),
		Now:     clock.Now,
	})
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}

	return &fixture{
		svc: svc, store: st, ns: ns, member: member,
		secret: secret, inviteID: inv.InviteID, clock: clock,
	}
}

func TestExchangeMintsToken(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, "")

	res, err := f.svc.Exchange(ctx, f.secret, "", "1.2.3.4")
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if res.Token == "" {
		t.Fatal("no token minted")
	}
	if res.Member.DisplayName != "Sue" {
		t.Errorf("member = %q, want Sue", res.Member.DisplayName)
	}
	if res.Namespace.Name != "wishlist" {
		t.Errorf("namespace = %q", res.Namespace.Name)
	}

	// The token resolves back to the same identity.
	member, ns, err := f.svc.ResolveToken(ctx, res.Token)
	if err != nil {
		t.Fatalf("ResolveToken: %v", err)
	}
	if member.ID != "m1" || ns.Name != "wishlist" {
		t.Fatalf("resolved to %s/%s", member.ID, ns.Name)
	}
}

// The single most important invariant in this package: looking up a secret must
// not consume it. Five lookups, then a successful exchange.
func TestLookupDoesNotConsume(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, "")

	for i := 0; i < 5; i++ {
		inv, err := f.svc.Lookup(ctx, f.secret)
		if err != nil {
			t.Fatalf("Lookup %d: %v", i, err)
		}
		if inv.InviteID != f.inviteID {
			t.Fatalf("Lookup returned %q", inv.InviteID)
		}
	}

	if _, err := f.svc.Exchange(ctx, f.secret, "", "1.2.3.4"); err != nil {
		t.Fatalf("the link was consumed by a GET: %v", err)
	}
}

func TestExchangeIsRepeatable(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, "")

	first, err := f.svc.Exchange(ctx, f.secret, "", "1.2.3.4")
	if err != nil {
		t.Fatalf("first Exchange: %v", err)
	}
	second, err := f.svc.Exchange(ctx, f.secret, "", "1.2.3.5")
	if err != nil {
		t.Fatalf("second Exchange: %v", err)
	}
	if first.Token == second.Token {
		t.Fatal("two exchanges produced the same token")
	}

	// Both tokens work independently: two devices, two revocable credentials.
	for _, tok := range []string{first.Token, second.Token} {
		if _, _, err := f.svc.ResolveToken(ctx, tok); err != nil {
			t.Errorf("token from one exchange does not resolve: %v", err)
		}
	}
}

// Unknown, revoked, and wrong-code must be indistinguishable to the caller. They
// are distinct Go errors so internals can log, but a handler must collapse them.
//
// Each probe uses its own rate key: the fixture limiter permits three attempts
// per key per minute, and reusing one key would make the fourth assertion fail
// with ErrRateLimited instead of the error under test.
func TestFailureModesAreDistinctInternally(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, "orchid")

	if _, err := f.svc.Exchange(ctx, "nonsense", "", "key-unknown"); !errors.Is(err, ErrUnknownInvite) {
		t.Errorf("unknown secret: want ErrUnknownInvite, got %v", err)
	}
	if _, err := f.svc.Exchange(ctx, f.secret, "wrong", "key-wrong"); !errors.Is(err, ErrWrongCode) {
		t.Errorf("wrong code: want ErrWrongCode, got %v", err)
	}
	if _, err := f.svc.Exchange(ctx, f.secret, "", "key-missing"); !errors.Is(err, ErrMissingCode) {
		t.Errorf("missing code: want ErrMissingCode, got %v", err)
	}

	if err := f.store.RevokeInvite(ctx, f.inviteID); err != nil {
		t.Fatalf("RevokeInvite: %v", err)
	}
	if _, err := f.svc.Exchange(ctx, f.secret, "orchid", "key-revoked"); !errors.Is(err, ErrRevoked) {
		t.Errorf("revoked: want ErrRevoked, got %v", err)
	}
}

func TestCorrectCodeSucceeds(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, "orchid")

	if _, err := f.svc.Exchange(ctx, f.secret, "orchid", "1.2.3.4"); err != nil {
		t.Fatalf("Exchange with the right code: %v", err)
	}
}

// An invite with no code word must ignore a stray code rather than reject it,
// so an old link in someone's history keeps working after the operator removes
// a code word.
func TestCodeIgnoredWhenInviteHasNone(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, "")

	if _, err := f.svc.Exchange(ctx, f.secret, "anything", "1.2.3.4"); err != nil {
		t.Fatalf("Exchange with a stray code: %v", err)
	}
}

func TestRevokedInviteCannotExchange(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, "")

	if err := f.store.RevokeInvite(ctx, f.inviteID); err != nil {
		t.Fatalf("RevokeInvite: %v", err)
	}
	if _, err := f.svc.Exchange(ctx, f.secret, "", "1.2.3.4"); !errors.Is(err, ErrRevoked) {
		t.Fatalf("want ErrRevoked, got %v", err)
	}
}

func TestRateLimitTrips(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, "")
	const key = "5.5.5.5"

	// The fixture limiter permits 3 per minute.
	for i := 0; i < 3; i++ {
		if _, err := f.svc.Exchange(ctx, f.secret, "", key); err != nil {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
	}
	if _, err := f.svc.Exchange(ctx, f.secret, "", key); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("want ErrRateLimited, got %v", err)
	}

	// A different key is unaffected: the limit is per source, not global.
	if _, err := f.svc.Exchange(ctx, f.secret, "", "6.6.6.6"); err != nil {
		t.Fatalf("a different source was limited: %v", err)
	}

	// And the window expires.
	f.clock.Advance(61 * time.Second)
	if _, err := f.svc.Exchange(ctx, f.secret, "", key); err != nil {
		t.Fatalf("limit did not reset after the window: %v", err)
	}
}

// Rate limiting happens before any database lookup, so a guessing loop cannot be
// distinguished by cost from a legitimate burst.
func TestRateLimitPrecedesLookup(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, "")
	const key = "7.7.7.7"

	for i := 0; i < 3; i++ {
		_, _ = f.svc.Exchange(ctx, "garbage-"+string(rune('a'+i)), "", key)
	}
	// Budget is spent on unknown secrets; a valid secret is now refused too.
	if _, err := f.svc.Exchange(ctx, f.secret, "", key); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("want ErrRateLimited, got %v", err)
	}
}

func TestLimiterDisabledWhenCountIsZero(t *testing.T) {
	l := NewLimiter(0, time.Minute, nil)
	for i := 0; i < 100; i++ {
		if !l.Allow("k") {
			t.Fatal("a zero-count limiter refused a request")
		}
	}
}

func TestLimiterPruneDoesNotGrowUnbounded(t *testing.T) {
	clock := &fakeClock{t: time.Unix(0, 0)}
	l := NewLimiter(1, time.Second, clock.Now)
	l.maxEntr = 10

	for i := 0; i < 50; i++ {
		l.Allow("key-" + string(rune('a'+i%26)) + string(rune('a'+i/26)))
	}
	if len(l.entries) > l.maxEntr {
		t.Fatalf("limiter table grew to %d entries, cap is %d", len(l.entries), l.maxEntr)
	}
}

func TestResolveTokenRejectsUnknown(t *testing.T) {
	f := newFixture(t, "")
	if _, _, err := f.svc.ResolveToken(context.Background(), "not-a-token"); !errors.Is(err, store.ErrTokenNotFound) {
		t.Fatalf("want ErrTokenNotFound, got %v", err)
	}
	if _, _, err := f.svc.ResolveToken(context.Background(), ""); !errors.Is(err, store.ErrTokenNotFound) {
		t.Fatalf("empty token: want ErrTokenNotFound, got %v", err)
	}
}

func TestLookupEmptySecret(t *testing.T) {
	f := newFixture(t, "")
	if _, err := f.svc.Lookup(context.Background(), ""); !errors.Is(err, ErrUnknownInvite) {
		t.Fatalf("want ErrUnknownInvite, got %v", err)
	}
}
