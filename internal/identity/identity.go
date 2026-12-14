// Package identity derives the blind indices and credentials the service stores.
//
// Two rules hold everywhere in this package:
//
//   - An item or member identifier is only ever stored as an HMAC blind. A dump
//     of the database must reveal no item, no person, and no claim.
//   - A secret or token is only ever stored as a blind as well, so a leaked
//     database yields no usable credential.
//
// Nothing here derives an item ID from a URL. Item IDs arrive already computed
// from the client, which is what keeps this service decoupled from the wishlist
// generator: see docs/SPEC.md §3.2.
package identity

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
)

// Sizes, in bytes, of the random material this package generates.
const (
	// InviteSecretBytes is 128 bits. A long-lived bearer with no compensating
	// control needs real entropy; this is the only credential for most people.
	InviteSecretBytes = 16
	// TokenBytes is 256 bits, for a bearer that survives on a device.
	TokenBytes = 32
	// MemberIDBytes is 128 bits of opaque identity, deliberately not derived
	// from a display name so two relatives named "Dave" stay distinct and a
	// rename never orphans records.
	MemberIDBytes = 16
)

// ErrEmptyInput is returned when a blind index is requested for an empty value.
// An empty item or member id is always a bug upstream, and hashing it would
// produce a real-looking row that matches nothing.
var ErrEmptyInput = errors.New("identity: refusing to blind-index an empty value")

// Blinder computes blind indices under one key.
//
// The key is permanent. Rows are stored under HMAC(key, value) and the plaintext
// is never kept, so a key cannot be re-derived or rotated: losing it is data
// loss, not key loss.
type Blinder struct {
	key []byte
}

// NewBlinder wraps an HMAC key. The key must already be validated by the caller
// (config.Load enforces a 32-byte floor).
func NewBlinder(key []byte) (*Blinder, error) {
	if len(key) < 32 {
		return nil, fmt.Errorf("identity: HMAC key must be at least 32 bytes, got %d", len(key))
	}
	// Copy so a later mutation of the caller's slice cannot change the key.
	k := make([]byte, len(key))
	copy(k, key)
	return &Blinder{key: k}, nil
}

// Blind returns the hex-encoded HMAC-SHA256 of value.
func (b *Blinder) Blind(value string) (string, error) {
	if value == "" {
		return "", ErrEmptyInput
	}
	mac := hmac.New(sha256.New, b.key)
	mac.Write([]byte(value))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// BlindItem blinds an item identifier supplied by the client.
//
// The service never computes an item ID itself. Whatever the browser sent is
// treated as opaque and blinded here, so a client that normalizes a URL before
// hashing produces a claim that matches nothing rather than corrupting others.
func (b *Blinder) BlindItem(itemID string) (string, error) { return b.Blind(itemID) }

// BlindMember blinds a member identifier.
func (b *Blinder) BlindMember(memberID string) (string, error) { return b.Blind(memberID) }

// BlindSecret blinds a credential for storage.
func (b *Blinder) BlindSecret(secret string) (string, error) { return b.Blind(secret) }

// Equal compares two blobs in constant time. Both are already hashes, so a
// timing leak would reveal nothing useful, but comparing credentials in constant
// time is cheap enough that there is no reason not to.
func Equal(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// NewInviteSecret returns a fresh URL-safe invite secret and its stored blind.
func (b *Blinder) NewInviteSecret() (secret, blind string, err error) {
	raw, err := randomBytes(InviteSecretBytes)
	if err != nil {
		return "", "", err
	}
	secret = base64.RawURLEncoding.EncodeToString(raw)
	blind, err = b.BlindSecret(secret)
	if err != nil {
		return "", "", err
	}
	return secret, blind, nil
}

// NewToken returns a fresh URL-safe session token and its stored blind.
func (b *Blinder) NewToken() (token, blind string, err error) {
	raw, err := randomBytes(TokenBytes)
	if err != nil {
		return "", "", err
	}
	token = base64.RawURLEncoding.EncodeToString(raw)
	blind, err = b.BlindSecret(token)
	if err != nil {
		return "", "", err
	}
	return token, blind, nil
}

// NewMemberID returns a fresh opaque member identifier.
func NewMemberID() (string, error) {
	raw, err := randomBytes(MemberIDBytes)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

// NewInviteID returns a fresh public invite handle. It appears in logs and in the
// operator's CLI output, which is why it is separate from the secret: the handle
// can be discussed, the secret cannot.
func NewInviteID() (string, error) {
	raw, err := randomBytes(8)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

func randomBytes(n int) ([]byte, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return nil, fmt.Errorf("identity: reading randomness: %w", err)
	}
	return buf, nil
}
