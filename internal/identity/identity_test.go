package identity

import (
	"encoding/base64"
	"strings"
	"testing"
)

var testKey = []byte("0123456789abcdef0123456789abcdef")

func newBlinder(t *testing.T) *Blinder {
	t.Helper()
	b, err := NewBlinder(testKey)
	if err != nil {
		t.Fatalf("NewBlinder: %v", err)
	}
	return b
}

func TestNewBlinderRejectsShortKey(t *testing.T) {
	if _, err := NewBlinder([]byte("short")); err == nil {
		t.Fatal("want error for a short key")
	}
}

// Determinism is the whole point: the same value must blind to the same string
// forever, or stored rows stop resolving after a restart.
func TestBlindIsDeterministic(t *testing.T) {
	b := newBlinder(t)
	first, err := b.Blind("a3f9c2d1e8b4")
	if err != nil {
		t.Fatalf("Blind: %v", err)
	}
	second, err := newBlinder(t).Blind("a3f9c2d1e8b4")
	if err != nil {
		t.Fatalf("Blind: %v", err)
	}
	if first != second {
		t.Fatalf("blind not stable across instances: %q vs %q", first, second)
	}
	if len(first) != 64 {
		t.Fatalf("blind length = %d, want 64 hex chars", len(first))
	}
}

// Different keys must produce different blinds. If they did not, the key would
// not be protecting anything.
func TestBlindDependsOnKey(t *testing.T) {
	a := newBlinder(t)
	other, err := NewBlinder([]byte("ffffffffffffffffffffffffffffffff"))
	if err != nil {
		t.Fatalf("NewBlinder: %v", err)
	}
	av, _ := a.Blind("value")
	bv, _ := other.Blind("value")
	if av == bv {
		t.Fatal("blinds match under different keys")
	}
}

func TestBlindRefusesEmpty(t *testing.T) {
	b := newBlinder(t)
	if _, err := b.Blind(""); err != ErrEmptyInput {
		t.Fatalf("want ErrEmptyInput, got %v", err)
	}
	if _, err := b.BlindItem(""); err != ErrEmptyInput {
		t.Fatalf("BlindItem: want ErrEmptyInput, got %v", err)
	}
	if _, err := b.BlindMember(""); err != ErrEmptyInput {
		t.Fatalf("BlindMember: want ErrEmptyInput, got %v", err)
	}
}

// A blind must not be reversible by inspection: it is 32 bytes of HMAC output.
func TestBlindIsNotThePlaintext(t *testing.T) {
	b := newBlinder(t)
	v := "124d9e4dd7d1"
	blind, _ := b.Blind(v)
	if strings.Contains(blind, v) {
		t.Fatal("blind contains its plaintext")
	}
}

func TestNewInviteSecretIsUrlSafeAndUnique(t *testing.T) {
	b := newBlinder(t)
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		secret, blind, err := b.NewInviteSecret()
		if err != nil {
			t.Fatalf("NewInviteSecret: %v", err)
		}
		if seen[secret] {
			t.Fatal("duplicate invite secret generated")
		}
		seen[secret] = true

		// base64.RawURLEncoding produces no padding and no +/ characters, so the
		// secret can sit in a path segment unescaped.
		if strings.ContainsAny(secret, "+/=") {
			t.Fatalf("secret %q is not URL-safe", secret)
		}
		if raw, err := base64.RawURLEncoding.DecodeString(secret); err != nil || len(raw) != InviteSecretBytes {
			t.Fatalf("secret does not decode to %d bytes: %v", InviteSecretBytes, err)
		}
		// The stored blind must match what a later lookup would compute.
		if want, _ := b.BlindSecret(secret); want != blind {
			t.Fatal("returned blind does not match BlindSecret(secret)")
		}
	}
}

func TestNewTokenSizes(t *testing.T) {
	b := newBlinder(t)
	token, blind, err := b.NewToken()
	if err != nil {
		t.Fatalf("NewToken: %v", err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) != TokenBytes {
		t.Fatalf("token does not decode to %d bytes: %v", TokenBytes, err)
	}
	if want, _ := b.BlindSecret(token); want != blind {
		t.Fatal("returned token blind does not match BlindSecret(token)")
	}
}

func TestNewMemberIDIsHexAndUnique(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		id, err := NewMemberID()
		if err != nil {
			t.Fatalf("NewMemberID: %v", err)
		}
		if len(id) != MemberIDBytes*2 {
			t.Fatalf("member id length = %d, want %d", len(id), MemberIDBytes*2)
		}
		if seen[id] {
			t.Fatal("duplicate member id generated")
		}
		seen[id] = true
	}
}

func TestEqual(t *testing.T) {
	if !Equal("abc", "abc") {
		t.Error("Equal rejected identical strings")
	}
	if Equal("abc", "abd") {
		t.Error("Equal accepted different strings")
	}
	if Equal("abc", "abcd") {
		t.Error("Equal accepted a prefix")
	}
}

// The key is copied at construction, so a caller reusing and mutating its slice
// cannot silently change every blind the service will produce.
func TestKeyIsCopied(t *testing.T) {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	b, err := NewBlinder(key)
	if err != nil {
		t.Fatalf("NewBlinder: %v", err)
	}
	before, _ := b.Blind("value")

	for i := range key {
		key[i] = 0xFF
	}
	after, _ := b.Blind("value")
	if before != after {
		t.Fatal("mutating the caller's key slice changed the blind")
	}
}
