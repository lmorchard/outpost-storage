package schema

// The wishlist claim schema is a shipped artifact, not just a test fixture, so it
// gets a test that runs it through the real validator. If this file and
// schemas/wishlist-claim.json ever drift apart, the overlay starts rejecting or
// accepting the wrong claims in production.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadWishlistSchema(t *testing.T) *Validator {
	t.Helper()
	// The test binary runs in the package directory; walk up to the repo root.
	path := filepath.Join("..", "..", "schemas", "wishlist-claim.json")
	doc, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	v, err := Compile(doc)
	if err != nil {
		t.Fatalf("the shipped wishlist schema does not compile: %v", err)
	}
	return v
}

func TestWishlistClaimSchemaAccepts(t *testing.T) {
	v := loadWishlistSchema(t)

	// An empty claim is valid: the existence of the record IS the claim.
	if err := v.ValidateJSON([]byte(`{}`)); err != nil {
		t.Errorf("empty claim rejected: %v", err)
	}
	if err := v.ValidateJSON([]byte(`{"note":"size M, green if they have it"}`)); err != nil {
		t.Errorf("claim with a note rejected: %v", err)
	}
}

func TestWishlistClaimSchemaRejects(t *testing.T) {
	v := loadWishlistSchema(t)

	cases := map[string]string{
		"unknown field": `{"delivery_address":"1234 Secret Lane"}`,
		"wrong type":    `{"note":12345}`,
		"note too long": `{"note":"` + strings.Repeat("x", 501) + `"}`,
	}
	for name, doc := range cases {
		if err := v.ValidateJSON([]byte(doc)); err == nil {
			t.Errorf("%s accepted: %s", name, doc)
		}
	}
}

// An address belongs nowhere near this schema: every claim is readable by every
// giver, so a field like this would be shared with the whole family. The
// additionalProperties:false rule is what makes that a compile-time-ish error
// rather than a quiet leak.
func TestWishlistClaimSchemaRefusesAddressLikeFields(t *testing.T) {
	v := loadWishlistSchema(t)
	for _, field := range []string{
		"address", "delivery_address", "shipping_address", "phone", "email",
	} {
		doc := `{"` + field + `":"whatever"}`
		if err := v.ValidateJSON([]byte(doc)); err == nil {
			t.Errorf("schema accepted a %q field; it would be visible to every giver", field)
		}
	}
}
