package server

// This file exists because the blind invariant is the one behaviour in the
// service where a plausible-looking refactor silently leaks. If a future change
// makes a blind viewer see a count, an item id, or a distinguishable error, these
// tests are the only thing that will notice.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lmorchard/outpost-storage/internal/auth"
	"github.com/lmorchard/outpost-storage/internal/config"
	"github.com/lmorchard/outpost-storage/internal/identity"
	"github.com/lmorchard/outpost-storage/internal/store"
)

// testContext exists because t.Context() is Go 1.24+ and this module targets
// the 1.23 toolchain the rest of the outpost family uses.
func testContext() context.Context { return context.Background() }

// blindFixture is a namespace where one member is blinded and another is not.
type blindFixture struct {
	srv       *Server
	store     *store.Store
	blinder   *identity.Blinder
	blindTok  string // token for the blinded viewer (Les)
	normalTok string // token for an ordinary giver (Sue)
	otherTok  string // a second ordinary giver (Dave)
}

func newBlindFixture(t *testing.T, preset string, exclusive bool) *blindFixture {
	t.Helper()

	st, err := store.Open(testContext(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.Migrate(testContext()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	blinder, err := identity.NewBlinder([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewBlinder: %v", err)
	}

	const (
		lesID  = "member-les"
		sueID  = "member-sue"
		daveID = "member-dave"
	)

	if _, err := st.CreateNamespace(testContext(), store.NewNamespace{
		Name:       "wishlist",
		Preset:     preset,
		SchemaJSON: `{"type":"object","properties":{"note":{"type":"string"}},"additionalProperties":false}`,
		BlindTo:    []string{"les"}, // a display name, as an operator would write it
		Exclusive:  exclusive,
	}); err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	mint := func(id, name string) string {
		if _, err := st.CreateMember(testContext(), store.NewMember{
			ID: id, Namespace: "wishlist", DisplayName: name,
		}); err != nil {
			t.Fatalf("CreateMember(%s): %v", id, err)
		}
		inviteID := "inv-" + id
		secret, secretHash, err := blinder.NewInviteSecret()
		if err != nil {
			t.Fatalf("NewInviteSecret: %v", err)
		}
		_ = secret
		if _, err := st.CreateInvite(testContext(), store.NewInvite{
			InviteID: inviteID, Namespace: "wishlist", MemberID: id, SecretHash: secretHash,
		}); err != nil {
			t.Fatalf("CreateInvite(%s): %v", id, err)
		}
		token, tokenHash, err := blinder.NewToken()
		if err != nil {
			t.Fatalf("NewToken: %v", err)
		}
		if err := st.CreateToken(testContext(), tokenHash, inviteID); err != nil {
			t.Fatalf("CreateToken: %v", err)
		}
		return token
	}

	authSvc, err := auth.New(auth.Options{Store: st, Blinder: blinder})
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}

	srv, err := New(Options{
		Config: &config.Config{
			Addr:    ":0",
			DBPath:  "test.db",
			Origins: []string{"https://wishlist.lmorchard.com"},
		},
		Store:         st,
		Blinder:       blinder,
		Auth:          authSvc,
		Version:       "test",
		SchemaVersion: 1,
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}

	return &blindFixture{
		srv:       srv,
		store:     st,
		blinder:   blinder,
		blindTok:  mint(lesID, "Les"),
		normalTok: mint(sueID, "Sue"),
		otherTok:  mint(daveID, "Dave"),
	}
}

// do issues a request with an optional bearer token and returns the recorder.
func (f *blindFixture) do(t *testing.T, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, req)
	return rec
}

func (f *blindFixture) put(t *testing.T, itemID, token, value string) *httptest.ResponseRecorder {
	t.Helper()
	return f.do(t, http.MethodPut, "/api/n/wishlist/records/"+itemID, token,
		fmt.Sprintf(`{"value":%s}`, value))
}

func (f *blindFixture) query(t *testing.T, token string, itemIDs ...string) *httptest.ResponseRecorder {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"item_ids": itemIDs})
	if err != nil {
		t.Fatalf("marshalling query: %v", err)
	}
	return f.do(t, http.MethodPost, "/api/n/wishlist/records/query", token, string(payload))
}

// privateSource returns a loopback RemoteAddr so /metrics is reachable in tests.
// The fixture's do() leaves RemoteAddr empty, which isPrivateSource treats as
// public, so a metrics test needs its own request construction.
func (f *blindFixture) getMetrics(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, req)
	return rec
}

// THE test. A blinded viewer must receive nothing: not the records, not a count,
// not a distinguishing error.
func TestBlindViewerSeesNothing(t *testing.T) {
	f := newBlindFixture(t, store.PresetGroupHidden, true)

	// Sue claims something, so there is real data for Les to be denied.
	if rec := f.put(t, "item-a", f.normalTok, `{"note":"from sue"}`); rec.Code != http.StatusOK {
		t.Fatalf("Sue's claim failed: %d %s", rec.Code, rec.Body)
	}

	// Les is denied, and denied identically to an unknown namespace.
	blindResp := f.query(t, f.blindTok, "item-a")
	unknownResp := f.do(t, http.MethodPost, "/api/n/nosuchns/records/query", f.blindTok,
		`{"item_ids":["item-a"]}`)

	if blindResp.Code != unknownResp.Code {
		t.Errorf("blind viewer got %d, unknown namespace got %d; statuses must match",
			blindResp.Code, unknownResp.Code)
	}
	if blindResp.Body.String() != unknownResp.Body.String() {
		t.Errorf("bodies differ, which is an oracle:\n blind:   %q\n unknown: %q",
			blindResp.Body.String(), unknownResp.Body.String())
	}

	// And specifically: no count, no item id, nothing.
	body := blindResp.Body.String()
	if strings.Contains(body, "item-a") {
		t.Errorf("blind response leaked an item id: %q", body)
	}
	if strings.Contains(body, "from sue") {
		t.Errorf("blind response leaked a value: %q", body)
	}
}

// A blind viewer must not be able to write either. They cannot see what they
// would collide with, and exclusivity would let them learn item state by probing
// for 409s.
func TestBlindViewerCannotWrite(t *testing.T) {
	f := newBlindFixture(t, store.PresetGroupHidden, false)

	rec := f.put(t, "item-a", f.blindTok, `{"note":"les was here"}`)
	if rec.Code == http.StatusOK {
		t.Fatal("blind viewer wrote a record")
	}
	if rec.Code != http.StatusNotFound {
		t.Errorf("blind write returned %d; must be 404 so it is indistinguishable", rec.Code)
	}

	// Nothing landed.
	n, err := f.store.CountRecords(testContext(), "wishlist")
	if err != nil {
		t.Fatalf("CountRecords: %v", err)
	}
	if n != 0 {
		t.Fatalf("a refused blind write stored %d records", n)
	}
}

// Cross-giver visibility: Dave sees that item-a is claimed, but not by whom.
func TestCrossGiverSeesClaimWithoutAttribution(t *testing.T) {
	f := newBlindFixture(t, store.PresetGroupHidden, true)

	// The value deliberately carries no identity. A note reading "from sue" would
	// be the claimant's own data, which Dave is entitled to see; the question here
	// is whether the *server* adds attribution nobody supplied.
	if rec := f.put(t, "item-a", f.normalTok, `{"note":"wrapped already"}`); rec.Code != http.StatusOK {
		t.Fatalf("Sue's claim failed: %d", rec.Code)
	}

	rec := f.query(t, f.otherTok, "item-a")
	if rec.Code != http.StatusOK {
		t.Fatalf("Dave's query failed: %d %s", rec.Code, rec.Body)
	}

	var resp struct {
		Items []struct {
			ItemID string          `json:"item_id"`
			Value  json.RawMessage `json:"value"`
			Mine   bool            `json:"mine"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decoding: %v", err)
	}
	if len(resp.Items) != 1 {
		t.Fatalf("Dave saw %d items, want 1", len(resp.Items))
	}
	if resp.Items[0].Mine {
		t.Error("Dave's query reports Sue's claim as his")
	}

	// The server must not add attribution of its own. Checked against the field
	// names and any member identity, not against the value's contents (which are
	// the claimant's data).
	body := rec.Body.String()
	for _, leak := range []string{"Sue", "member-sue", `"member_id"`, `"claimed_by"`, `"display_name"`} {
		if strings.Contains(body, leak) {
			t.Errorf("response carries server-side attribution %q: %s", leak, body)
		}
	}
}

func TestMineFlagIsPrivateToTheWriter(t *testing.T) {
	f := newBlindFixture(t, store.PresetGroupHidden, true)
	if rec := f.put(t, "item-a", f.normalTok, `{"note":"mine"}`); rec.Code != http.StatusOK {
		t.Fatalf("claim failed: %d", rec.Code)
	}

	var sueResp struct {
		Items []struct {
			Mine bool `json:"mine"`
		} `json:"items"`
	}
	raw := f.query(t, f.normalTok, "item-a")
	if err := json.Unmarshal(raw.Body.Bytes(), &sueResp); err != nil {
		t.Fatalf("decoding: %v", err)
	}
	if len(sueResp.Items) != 1 || !sueResp.Items[0].Mine {
		t.Fatal("Sue does not see her own claim as hers")
	}
}

// Two givers racing the same exclusive item: the second must fail loudly, and the
// first must survive.
func TestExclusivityConflict(t *testing.T) {
	f := newBlindFixture(t, store.PresetGroupHidden, true)

	first := f.put(t, "item-a", f.normalTok, `{"note":"sue"}`)
	if first.Code != http.StatusOK {
		t.Fatalf("first claim failed: %d", first.Code)
	}

	second := f.put(t, "item-a", f.otherTok, `{"note":"dave"}`)
	if second.Code != http.StatusConflict {
		t.Fatalf("second claim returned %d, want 409", second.Code)
	}
	if !strings.Contains(second.Body.String(), "already_claimed") {
		t.Errorf("409 body = %s, want already_claimed", second.Body)
	}

	// The original value survives.
	rec := f.query(t, f.normalTok, "item-a")
	if !strings.Contains(rec.Body.String(), `"sue"`) {
		t.Errorf("the first claim was overwritten: %s", rec.Body)
	}
}

// The same member may update their own exclusive claim repeatedly.
func TestOwnerMayUpdateOwnExclusiveClaim(t *testing.T) {
	f := newBlindFixture(t, store.PresetGroupHidden, true)

	if rec := f.put(t, "item-a", f.normalTok, `{"note":"first"}`); rec.Code != http.StatusOK {
		t.Fatalf("first write: %d", rec.Code)
	}
	if rec := f.put(t, "item-a", f.normalTok, `{"note":"second"}`); rec.Code != http.StatusOK {
		t.Fatalf("update by the same member: %d", rec.Code)
	}

	rec := f.query(t, f.normalTok, "item-a")
	if !strings.Contains(rec.Body.String(), "second") {
		t.Errorf("update did not land: %s", rec.Body)
	}
}

// Schema violations name a field and a rule, never the value.
func TestSchemaViolationDoesNotEchoValue(t *testing.T) {
	f := newBlindFixture(t, store.PresetGroupHidden, true)

	const secret = "1234 Secret Lane"
	rec := f.put(t, "item-a", f.normalTok, fmt.Sprintf(`{"note":%q,"bogus":true}`, secret))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", rec.Code)
	}
	if strings.Contains(rec.Body.String(), secret) {
		t.Fatalf("422 leaked the submitted value: %s", rec.Body)
	}
}

// private-to-user: a member sees only their own records, even without blindness.
func TestPrivateToUserIsolatesByMember(t *testing.T) {
	f := newBlindFixture(t, store.PresetPrivateToUser, false)

	if rec := f.put(t, "item-a", f.normalTok, `{"note":"sue"}`); rec.Code != http.StatusOK {
		t.Fatalf("Sue's write: %d", rec.Code)
	}
	if rec := f.put(t, "item-a", f.otherTok, `{"note":"dave"}`); rec.Code != http.StatusOK {
		t.Fatalf("Dave's write: %d", rec.Code)
	}

	// As the blinded fixture's Les token is blind_to regardless of preset, use Sue
	// and Dave against each other instead.
	sueSees := f.query(t, f.normalTok, "item-a")
	if !strings.Contains(sueSees.Body.String(), "sue") {
		t.Errorf("Sue cannot see her own record: %s", sueSees.Body)
	}
	if strings.Contains(sueSees.Body.String(), "dave") {
		t.Errorf("Sue can see Dave's private record: %s", sueSees.Body)
	}

	daveSees := f.query(t, f.otherTok, "item-a")
	if strings.Contains(daveSees.Body.String(), "sue") {
		t.Errorf("Dave can see Sue's private record: %s", daveSees.Body)
	}
}

// A token is scoped to its own namespace.
func TestTokenNamespaceScoping(t *testing.T) {
	f := newBlindFixture(t, store.PresetPublicRead, false)

	rec := f.query(t, f.normalTok, "item-a")
	if rec.Code != http.StatusOK {
		t.Fatalf("own namespace: %d", rec.Code)
	}

	// Path names a different namespace than the token's.
	other := f.do(t, http.MethodPost, "/api/n/someotherns/records/query", f.normalTok,
		`{"item_ids":["item-a"]}`)
	if other.Code != http.StatusNotFound {
		t.Errorf("cross-namespace query returned %d, want 404", other.Code)
	}
}

// A stale write with an if-unmodified-since precondition is refused, so a client
// learns another device changed the value.
func TestStaleWriteRefused(t *testing.T) {
	f := newBlindFixture(t, store.PresetGroupHidden, false)

	first := f.put(t, "item-a", f.normalTok, `{"note":"first"}`)
	if first.Code != http.StatusOK {
		t.Fatalf("first write: %d", first.Code)
	}
	// An if-unmodified-since in the past cannot be satisfied by a record that was
	// just written.
	stale := f.do(t, http.MethodPut, "/api/n/wishlist/records/item-a", f.normalTok,
		`{"value":{"note":"second"},"if_unmodified_since":"2020-01-01T00:00:00Z"}`)
	if stale.Code != http.StatusConflict {
		t.Errorf("stale write returned %d, want 409", stale.Code)
	}
	if !strings.Contains(stale.Body.String(), "stale_write") {
		t.Errorf("body = %s, want stale_write", stale.Body)
	}
}

func TestDeleteWithdrawsOnlyOwnRecord(t *testing.T) {
	f := newBlindFixture(t, store.PresetPublicRead, false)

	if rec := f.put(t, "item-a", f.normalTok, `{"note":"sue"}`); rec.Code != http.StatusOK {
		t.Fatalf("Sue's write: %d", rec.Code)
	}

	// Dave has nothing to withdraw.
	if rec := f.do(t, http.MethodDelete, "/api/n/wishlist/records/item-a", f.otherTok, ""); rec.Code != http.StatusNotFound {
		t.Errorf("Dave's delete returned %d, want 404", rec.Code)
	}

	// Sue withdraws hers.
	if rec := f.do(t, http.MethodDelete, "/api/n/wishlist/records/item-a", f.normalTok, ""); rec.Code != http.StatusNoContent {
		t.Errorf("Sue's delete returned %d, want 204", rec.Code)
	}

	// In public-read Dave saw it while it existed; now it is gone.
	rec := f.query(t, f.otherTok, "item-a")
	var resp struct {
		Items []any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decoding: %v", err)
	}
	if len(resp.Items) != 0 {
		t.Errorf("record survived deletion: %s", rec.Body)
	}
}

func TestQueryRejectsOversizedBatch(t *testing.T) {
	f := newBlindFixture(t, store.PresetPublicRead, false)

	ids := make([]string, MaxQueryItems+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("item-%d", i)
	}
	rec := f.query(t, f.normalTok, ids...)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized batch returned %d, want 413", rec.Code)
	}
}

func TestQueryRequiresAuth(t *testing.T) {
	f := newBlindFixture(t, store.PresetPublicRead, false)
	rec := f.query(t, "", "item-a")
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated query returned %d, want 401", rec.Code)
	}
}

// Regression: the operator declares `--blind les` before any member row exists,
// because they never log in. Matching must therefore work on display name, not
// only on an opaque member id the operator cannot know.
//
// This was a live bug caught by the end-to-end smoke test, not by the unit tests,
// whose fixture had quietly hard-coded a real member id and so never exercised
// the path an operator actually uses.
func TestBlindMatchesDisplayNameNotJustMemberID(t *testing.T) {
	f := newBlindFixture(t, store.PresetGroupHidden, false)

	// Prove the fixture's blind entry is genuinely a name, not an id.
	ns, err := f.store.Namespace(testContext(), "wishlist")
	if err != nil {
		t.Fatalf("Namespace: %v", err)
	}
	if len(ns.BlindTo) != 1 || ns.BlindTo[0] != "les" {
		t.Fatalf("fixture blind entry = %v, want [les]", ns.BlindTo)
	}

	// Sue can write, so there is data to deny.
	if rec := f.put(t, "item-a", f.normalTok, `{"note":"gift"}`); rec.Code != http.StatusOK {
		t.Fatalf("Sue's claim failed: %d", rec.Code)
	}

	// Les, whose display name is "Les", must be denied by the "les" entry.
	rec := f.query(t, f.blindTok, "item-a")
	if rec.Code == http.StatusOK {
		t.Fatalf("display name in blind_to did not deny: %s", rec.Body)
	}
	if strings.Contains(rec.Body.String(), "gift") {
		t.Fatalf("blind viewer saw the value: %s", rec.Body)
	}

	// Case-insensitively: the operator may type `Les` against a member named `les`.
	if rec := f.put(t, "item-z", f.blindTok, `{"note":"nope"}`); rec.Code == http.StatusOK {
		t.Fatal("blind viewer wrote a record")
	}
}
