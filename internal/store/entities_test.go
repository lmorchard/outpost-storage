package store

import (
	"context"
	"errors"
	"testing"
)

func migratedStore(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()
	s, err := Open(ctx, t.TempDir()+"/test.db")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := s.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return s
}

func mustNamespace(t *testing.T, s *Store, name, preset string) *Namespace {
	t.Helper()
	ns, err := s.CreateNamespace(context.Background(), NewNamespace{
		Name:       name,
		Preset:     preset,
		SchemaJSON: `{"type":"object"}`,
	})
	if err != nil {
		t.Fatalf("CreateNamespace(%s): %v", name, err)
	}
	return ns
}

func TestValidPreset(t *testing.T) {
	for _, p := range []string{PresetPrivateToUser, PresetGroupHidden, PresetPublicRead} {
		if !ValidPreset(p) {
			t.Errorf("ValidPreset(%q) = false, want true", p)
		}
	}
	// Declared but refused until the anonymous write path is designed.
	if ValidPreset(PresetCollect) {
		t.Error("ValidPreset(collect) = true; the anonymous write path is not implemented")
	}
	if ValidPreset("nonsense") {
		t.Error("ValidPreset accepted an unknown preset")
	}
}

func TestCreateNamespaceRejectsUnknownPreset(t *testing.T) {
	s := migratedStore(t)
	_, err := s.CreateNamespace(context.Background(), NewNamespace{
		Name:       "ns",
		Preset:     PresetCollect,
		SchemaJSON: `{}`,
	})
	if err == nil {
		t.Fatal("collect preset accepted; the write path is not implemented")
	}
}

func TestCreateNamespaceDuplicate(t *testing.T) {
	ctx := context.Background()
	s := migratedStore(t)
	mustNamespace(t, s, "ns", PresetPublicRead)

	_, err := s.CreateNamespace(ctx, NewNamespace{
		Name: "ns", Preset: PresetPublicRead, SchemaJSON: `{}`,
	})
	if !errors.Is(err, ErrNamespaceExists) {
		t.Fatalf("want ErrNamespaceExists, got %v", err)
	}
}

func TestNamespaceRoundTripBlindList(t *testing.T) {
	ctx := context.Background()
	s := migratedStore(t)

	created, err := s.CreateNamespace(ctx, NewNamespace{
		Name:       "wishlist",
		Preset:     PresetGroupHidden,
		SchemaJSON: `{"type":"object"}`,
		BlindTo:    []string{"member-a", "member-b"},
		Exclusive:  true,
	})
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}
	if len(created.BlindTo) != 2 {
		t.Fatalf("BlindTo = %v, want 2 entries", created.BlindTo)
	}
	if !created.Exclusive {
		t.Error("Exclusive did not round-trip")
	}

	fetched, err := s.Namespace(ctx, "wishlist")
	if err != nil {
		t.Fatalf("Namespace: %v", err)
	}
	if !fetched.BlindedTo("member-b") {
		t.Error("BlindedTo(member-b) = false")
	}
	if fetched.BlindedTo("member-c") {
		t.Error("BlindedTo(member-c) = true")
	}
}

// A namespace with no blind list must come back as an empty slice, not nil: a
// nil would render as `null` in JSON and force every consumer to special-case it.
func TestNamespaceEmptyBlindListIsNotNil(t *testing.T) {
	s := migratedStore(t)
	mustNamespace(t, s, "ns", PresetPublicRead)

	ns, err := s.Namespace(context.Background(), "ns")
	if err != nil {
		t.Fatalf("Namespace: %v", err)
	}
	if ns.BlindTo == nil {
		t.Fatal("BlindTo is nil, want an empty slice")
	}
	if len(ns.BlindTo) != 0 {
		t.Fatalf("BlindTo = %v, want empty", ns.BlindTo)
	}
}

func TestNamespaceNotFound(t *testing.T) {
	s := migratedStore(t)
	if _, err := s.Namespace(context.Background(), "nope"); !errors.Is(err, ErrNamespaceNotFound) {
		t.Fatalf("want ErrNamespaceNotFound, got %v", err)
	}
}

func TestNamespacesOrdered(t *testing.T) {
	s := migratedStore(t)
	for _, n := range []string{"zeta", "alpha", "mike"} {
		mustNamespace(t, s, n, PresetPublicRead)
	}
	list, err := s.Namespaces(context.Background())
	if err != nil {
		t.Fatalf("Namespaces: %v", err)
	}
	if len(list) != 3 || list[0].Name != "alpha" || list[2].Name != "zeta" {
		t.Fatalf("namespaces not ordered: %v", list)
	}
}

func TestCreateInviteAndLookUpBySecretHash(t *testing.T) {
	ctx := context.Background()
	s := migratedStore(t)
	mustNamespace(t, s, "ns", PresetGroupHidden)

	member, err := s.CreateMember(ctx, NewMember{ID: "m1", Namespace: "ns", DisplayName: "Sue"})
	if err != nil {
		t.Fatalf("CreateMember: %v", err)
	}
	if member.CredentialState != "bearer" {
		t.Errorf("CredentialState = %q, want bearer", member.CredentialState)
	}

	inv, err := s.CreateInvite(ctx, NewInvite{
		InviteID:   "i1",
		Namespace:  "ns",
		MemberID:   "m1",
		SecretHash: "secrethash",
		Label:      "Mom",
	})
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	if inv.Label != "Mom" {
		t.Errorf("Label = %q", inv.Label)
	}
	if !inv.RevokedAt.IsZero() {
		t.Error("a fresh invite reports as revoked")
	}

	found, err := s.InviteBySecretHash(ctx, "secrethash")
	if err != nil {
		t.Fatalf("InviteBySecretHash: %v", err)
	}
	if found.InviteID != "i1" {
		t.Errorf("found invite %q", found.InviteID)
	}

	if _, err := s.InviteBySecretHash(ctx, "wrong"); !errors.Is(err, ErrInviteNotFound) {
		t.Fatalf("want ErrInviteNotFound for an unknown hash, got %v", err)
	}
}

func TestInviteWithCodeHash(t *testing.T) {
	ctx := context.Background()
	s := migratedStore(t)
	mustNamespace(t, s, "ns", PresetGroupHidden)
	if _, err := s.CreateMember(ctx, NewMember{ID: "m1", Namespace: "ns", DisplayName: "Sue"}); err != nil {
		t.Fatal(err)
	}

	// An invite with no code must store NULL, not the empty string, so a lookup
	// can tell "no code declared" from "a code whose hash is empty".
	if _, err := s.CreateInvite(ctx, NewInvite{
		InviteID: "i-nocode", Namespace: "ns", MemberID: "m1", SecretHash: "h1",
	}); err != nil {
		t.Fatal(err)
	}
	inv, err := s.InviteByID(ctx, "i-nocode")
	if err != nil {
		t.Fatal(err)
	}
	if inv.CodeHash != "" {
		t.Errorf("CodeHash = %q, want empty for an invite with no code", inv.CodeHash)
	}

	if _, err := s.CreateInvite(ctx, NewInvite{
		InviteID: "i-code", Namespace: "ns", MemberID: "m1", SecretHash: "h2", CodeHash: "codehash",
	}); err != nil {
		t.Fatal(err)
	}
	inv, err = s.InviteByID(ctx, "i-code")
	if err != nil {
		t.Fatal(err)
	}
	if inv.CodeHash != "codehash" {
		t.Errorf("CodeHash = %q, want codehash", inv.CodeHash)
	}
}

func TestRevokeInviteIsIdempotent(t *testing.T) {
	ctx := context.Background()
	s := migratedStore(t)
	mustNamespace(t, s, "ns", PresetGroupHidden)
	if _, err := s.CreateMember(ctx, NewMember{ID: "m1", Namespace: "ns", DisplayName: "Sue"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateInvite(ctx, NewInvite{
		InviteID: "i1", Namespace: "ns", MemberID: "m1", SecretHash: "sh",
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.RevokeInvite(ctx, "i1"); err != nil {
		t.Fatalf("first revoke: %v", err)
	}
	if err := s.RevokeInvite(ctx, "i1"); err != nil {
		t.Fatalf("second revoke: %v", err)
	}
	if err := s.RevokeInvite(ctx, "nope"); !errors.Is(err, ErrInviteNotFound) {
		t.Fatalf("want ErrInviteNotFound, got %v", err)
	}
}

// The most important behaviour in this file: revoking an invite must invalidate
// the tokens already issued from it. Otherwise "kill switch" is a lie and a lost
// phone keeps working until TTL.
func TestRevokingInviteInvalidatesIssuedTokens(t *testing.T) {
	ctx := context.Background()
	s := migratedStore(t)
	mustNamespace(t, s, "ns", PresetGroupHidden)
	if _, err := s.CreateMember(ctx, NewMember{ID: "m1", Namespace: "ns", DisplayName: "Sue"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateInvite(ctx, NewInvite{
		InviteID: "i1", Namespace: "ns", MemberID: "m1", SecretHash: "sh",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateToken(ctx, "th", "i1"); err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	member, ns, err := s.TokenOwner(ctx, "th")
	if err != nil {
		t.Fatalf("TokenOwner before revoke: %v", err)
	}
	if member.ID != "m1" || ns.Name != "ns" {
		t.Fatalf("TokenOwner returned %s/%s", member.ID, ns.Name)
	}

	if err := s.RevokeInvite(ctx, "i1"); err != nil {
		t.Fatalf("RevokeInvite: %v", err)
	}

	if _, _, err := s.TokenOwner(ctx, "th"); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("token still resolves after its invite was revoked: %v", err)
	}
}

func TestTokenOwnerUnknown(t *testing.T) {
	s := migratedStore(t)
	if _, _, err := s.TokenOwner(context.Background(), "nope"); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("want ErrTokenNotFound, got %v", err)
	}
}

func TestInvitesForNamespace(t *testing.T) {
	ctx := context.Background()
	s := migratedStore(t)
	mustNamespace(t, s, "ns", PresetGroupHidden)
	if _, err := s.CreateMember(ctx, NewMember{ID: "m1", Namespace: "ns", DisplayName: "Sue"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"i1", "i2"} {
		if _, err := s.CreateInvite(ctx, NewInvite{
			InviteID: id, Namespace: "ns", MemberID: "m1", SecretHash: "sh-" + id,
		}); err != nil {
			t.Fatal(err)
		}
	}

	list, err := s.InvitesForNamespace(ctx, "ns")
	if err != nil {
		t.Fatalf("InvitesForNamespace: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("got %d invites, want 2", len(list))
	}
}
