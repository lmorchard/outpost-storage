package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Sentinel errors. Handlers map these onto HTTP status codes; the store never
// invents a status itself.
var (
	ErrNamespaceExists   = errors.New("store: namespace already exists")
	ErrNamespaceNotFound = errors.New("store: namespace not found")
	ErrInviteNotFound    = errors.New("store: invite not found")
	ErrMemberNotFound    = errors.New("store: member not found")
	ErrTokenNotFound     = errors.New("store: token not found")
)

// Presets as declared in SPEC §6.1.
const (
	PresetPrivateToUser = "private-to-user"
	PresetGroupHidden   = "group-hidden-from-owner"
	PresetPublicRead    = "public-read"
	PresetCollect       = "collect"
)

// ValidPreset reports whether name is a preset this build accepts.
//
// "collect" is declared but refused: it is the only preset with an anonymous
// write path, and that path needs its own abuse thinking (rate limits, spam)
// before a namespace may use it. Declared so the vocabulary is complete and the
// refusal is explicit rather than "unknown preset".
func ValidPreset(name string) bool {
	switch name {
	case PresetPrivateToUser, PresetGroupHidden, PresetPublicRead:
		return true
	case PresetCollect:
		return false
	}
	return false
}

// Namespace is one declared namespace.
type Namespace struct {
	Name       string
	Preset     string
	SchemaJSON string
	BlindTo    []string
	Exclusive  bool
	// SiteURL is the page this namespace's tokens are for: the post-exchange
	// destination and the only origin permitted to receive a token. Empty means
	// unknown, in which case the exchange shows a success page instead of
	// redirecting, and the browser overlay cannot work.
	SiteURL   string
	CreatedAt time.Time
}

// BlindedTo reports whether the given member blind appears in the namespace's
// blind list. The list holds member IDs; callers compare blinds, so this takes
// the blind rather than re-deriving one.
func (n Namespace) BlindedTo(memberID string) bool {
	for _, id := range n.BlindTo {
		if id == memberID {
			return true
		}
	}
	return false
}

// NewNamespace is the input to CreateNamespace.
type NewNamespace struct {
	Name       string
	Preset     string
	SchemaJSON string
	BlindTo    []string
	Exclusive  bool
	// SiteURL is the page this namespace's tokens are for. Required for the
	// browser overlay: without it the exchange cannot redirect anywhere useful
	// and the token lands in the wrong origin's storage.
	SiteURL string
}

const namespaceColumns = `name, preset, schema_json, blind_to, exclusive, site_url, created_at`

// CreateNamespace inserts a namespace, returning ErrNamespaceExists on a
// duplicate name.
func (s *Store) CreateNamespace(ctx context.Context, in NewNamespace) (*Namespace, error) {
	if !ValidPreset(in.Preset) {
		return nil, fmt.Errorf("store: preset %q is not accepted", in.Preset)
	}
	blind := in.BlindTo
	if blind == nil {
		blind = []string{}
	}
	blindJSON, err := json.Marshal(blind)
	if err != nil {
		return nil, fmt.Errorf("store: encoding blind_to: %w", err)
	}

	exclusive := 0
	if in.Exclusive {
		exclusive = 1
	}

	_, err = s.db.ExecContext(ctx,
		`INSERT INTO namespaces (`+namespaceColumns+`) VALUES (?, ?, ?, ?, ?, NULLIF(?, ''), ?)`,
		in.Name, in.Preset, in.SchemaJSON, string(blindJSON), exclusive,
		strings.TrimSpace(in.SiteURL),
		time.Now().UTC().Format(time.RFC3339),
	)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrNamespaceExists
		}
		return nil, fmt.Errorf("store: creating namespace: %w", err)
	}

	return s.Namespace(ctx, in.Name)
}

// DeleteNamespace removes a namespace and, by ON DELETE CASCADE, its members,
// invites, tokens, and records.
//
// Explicitly destructive. It exists so a namespace can be redefined during
// iteration and so a mistaken declaration can be undone; it is not a routine
// operation. Callers are expected to require confirmation.
func (s *Store) DeleteNamespace(ctx context.Context, name string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM namespaces WHERE name = ?`, name)
	if err != nil {
		return fmt.Errorf("store: deleting namespace: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: deleting namespace: %w", err)
	}
	if n == 0 {
		return ErrNamespaceNotFound
	}
	return nil
}

// SetNamespaceSiteURL sets the site URL on an existing namespace.
//
// Separate from creation because an operator will often declare a namespace
// before deciding where its overlay lives, and because the column arrived in
// migration 0002 after namespaces already existed.
func (s *Store) SetNamespaceSiteURL(ctx context.Context, name, siteURL string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE namespaces SET site_url = NULLIF(?, '') WHERE name = ?`,
		strings.TrimSpace(siteURL), name)
	if err != nil {
		return fmt.Errorf("store: setting site_url: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: setting site_url: %w", err)
	}
	if n == 0 {
		return ErrNamespaceNotFound
	}
	return nil
}

// Namespace fetches one namespace by name.
func (s *Store) Namespace(ctx context.Context, name string) (*Namespace, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+namespaceColumns+` FROM namespaces WHERE name = ?`, name)
	return scanNamespace(row)
}

// Namespaces lists all namespaces, ordered by name.
func (s *Store) Namespaces(ctx context.Context) ([]*Namespace, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+namespaceColumns+` FROM namespaces ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("store: listing namespaces: %w", err)
	}
	defer rows.Close()

	var out []*Namespace
	for rows.Next() {
		ns, err := scanNamespace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ns)
	}
	return out, rows.Err()
}

// rowScanner is the shared shape of *sql.Row and *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanNamespace(r rowScanner) (*Namespace, error) {
	var (
		ns        Namespace
		blindJSON string
		exclusive int
		siteURL   sql.NullString
		createdAt string
	)
	if err := r.Scan(&ns.Name, &ns.Preset, &ns.SchemaJSON, &blindJSON, &exclusive, &siteURL, &createdAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNamespaceNotFound
		}
		return nil, fmt.Errorf("store: scanning namespace: %w", err)
	}
	if blindJSON != "" {
		if err := json.Unmarshal([]byte(blindJSON), &ns.BlindTo); err != nil {
			return nil, fmt.Errorf("store: decoding blind_to for %q: %w", ns.Name, err)
		}
	}
	if ns.BlindTo == nil {
		ns.BlindTo = []string{}
	}
	ns.Exclusive = exclusive != 0
	ns.SiteURL = siteURL.String
	ns.CreatedAt = parseTime(createdAt)
	return &ns, nil
}

// Member is one invite-holder identity.
type Member struct {
	ID              string
	Namespace       string
	DisplayName     string
	CredentialState string
	CreatedAt       time.Time
}

// NewMember is the input to CreateMember.
type NewMember struct {
	ID          string
	Namespace   string
	DisplayName string
}

// CreateMember inserts a member.
func (s *Store) CreateMember(ctx context.Context, in NewMember) (*Member, error) {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO members (id, namespace, display_name, credential_state, created_at)
		 VALUES (?, ?, ?, 'bearer', ?)`,
		in.ID, in.Namespace, in.DisplayName, time.Now().UTC().Format(time.RFC3339),
	)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("store: member %s already exists", in.ID)
		}
		return nil, fmt.Errorf("store: creating member: %w", err)
	}
	return s.Member(ctx, in.ID)
}

// Member fetches one member by ID.
func (s *Store) Member(ctx context.Context, id string) (*Member, error) {
	var (
		m         Member
		createdAt string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT id, namespace, display_name, credential_state, created_at FROM members WHERE id = ?`, id,
	).Scan(&m.ID, &m.Namespace, &m.DisplayName, &m.CredentialState, &createdAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrMemberNotFound
		}
		return nil, fmt.Errorf("store: scanning member: %w", err)
	}
	m.CreatedAt = parseTime(createdAt)
	return &m, nil
}

// Invite is one long-lived credential holder's identity.
type Invite struct {
	InviteID   string
	Namespace  string
	MemberID   string
	SecretHash string
	CodeHash   string
	Label      string
	CreatedAt  time.Time
	LastUsedAt time.Time
	RevokedAt  time.Time
}

// NewInvite is the input to CreateInvite. The caller generates and blinds the
// credential; the store never sees a plaintext secret.
type NewInvite struct {
	InviteID   string
	Namespace  string
	MemberID   string
	SecretHash string
	CodeHash   string
	Label      string
}

const inviteColumns = `invite_id, namespace, member_id, secret_hash, code_hash, label, created_at, last_used_at, revoked_at`

// CreateInvite inserts an invite.
func (s *Store) CreateInvite(ctx context.Context, in NewInvite) (*Invite, error) {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO invites (invite_id, namespace, member_id, secret_hash, code_hash, label, created_at)
		 VALUES (?, ?, ?, ?, NULLIF(?, ''), ?, ?)`,
		in.InviteID, in.Namespace, in.MemberID, in.SecretHash, in.CodeHash, in.Label,
		time.Now().UTC().Format(time.RFC3339),
	)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("store: invite secret already exists")
		}
		return nil, fmt.Errorf("store: creating invite: %w", err)
	}
	return s.InviteByID(ctx, in.InviteID)
}

// InviteByID fetches an invite by its public handle.
func (s *Store) InviteByID(ctx context.Context, inviteID string) (*Invite, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+inviteColumns+` FROM invites WHERE invite_id = ?`, inviteID)
	return scanInvite(row)
}

// InviteBySecretHash fetches an invite by the blind of its secret. This is the
// lookup path for redemption: the service blinds whatever the client presented
// and looks for a row, never comparing plaintext.
//
// A revoked invite is still returned, with RevokedAt set, so the caller can
// distinguish "no such invite" from "revoked" for its own logging — even though
// the HTTP response for both is identical.
func (s *Store) InviteBySecretHash(ctx context.Context, secretHash string) (*Invite, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+inviteColumns+` FROM invites WHERE secret_hash = ?`, secretHash)
	return scanInvite(row)
}

// InvitesForNamespace lists invites, newest first.
func (s *Store) InvitesForNamespace(ctx context.Context, namespace string) ([]*Invite, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+inviteColumns+` FROM invites WHERE namespace = ? ORDER BY created_at DESC`, namespace)
	if err != nil {
		return nil, fmt.Errorf("store: listing invites: %w", err)
	}
	defer rows.Close()

	var out []*Invite
	for rows.Next() {
		inv, err := scanInvite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

func scanInvite(r rowScanner) (*Invite, error) {
	var (
		inv        Invite
		codeHash   sql.NullString
		label      sql.NullString
		createdAt  string
		lastUsedAt sql.NullString
		revokedAt  sql.NullString
	)
	err := r.Scan(&inv.InviteID, &inv.Namespace, &inv.MemberID, &inv.SecretHash,
		&codeHash, &label, &createdAt, &lastUsedAt, &revokedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrInviteNotFound
		}
		return nil, fmt.Errorf("store: scanning invite: %w", err)
	}
	inv.CodeHash = codeHash.String
	inv.Label = label.String
	inv.CreatedAt = parseTime(createdAt)
	if lastUsedAt.Valid {
		inv.LastUsedAt = parseTime(lastUsedAt.String)
	}
	if revokedAt.Valid {
		inv.RevokedAt = parseTime(revokedAt.String)
	}
	return &inv, nil
}

// RevokeInvite marks an invite revoked. Revoking an already-revoked invite is a
// no-op, and revoking an unknown one returns ErrInviteNotFound.
func (s *Store) RevokeInvite(ctx context.Context, inviteID string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE invites SET revoked_at = ? WHERE invite_id = ? AND revoked_at IS NULL`,
		time.Now().UTC().Format(time.RFC3339), inviteID)
	if err != nil {
		return fmt.Errorf("store: revoking invite: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: revoking invite: %w", err)
	}
	if n == 0 {
		// Either it does not exist or it was already revoked. Distinguish so the
		// CLI can say "already revoked" rather than "no such invite".
		inv, getErr := s.InviteByID(ctx, inviteID)
		if getErr != nil {
			return getErr
		}
		if !inv.RevokedAt.IsZero() {
			return nil
		}
		return ErrInviteNotFound
	}
	return nil
}

// TouchInvite records that an invite was used. Best effort by design: this is
// operator convenience, not audit, and a lost write must never fail a login.
func (s *Store) TouchInvite(ctx context.Context, inviteID string) {
	_, _ = s.db.ExecContext(ctx,
		`UPDATE invites SET last_used_at = ? WHERE invite_id = ?`,
		time.Now().UTC().Format(time.RFC3339), inviteID)
}

// Token is one session credential.
type Token struct {
	TokenHash  string
	InviteID   string
	CreatedAt  time.Time
	LastUsedAt time.Time
	RevokedAt  time.Time
}

// CreateToken stores a token blind for an invite.
func (s *Store) CreateToken(ctx context.Context, tokenHash, inviteID string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO tokens (token_hash, invite_id, created_at) VALUES (?, ?, ?)`,
		tokenHash, inviteID, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("store: creating token: %w", err)
	}
	return nil
}

// TokenOwner resolves a token blind to the member and namespace it belongs to.
//
// An invite revoked after the token was issued invalidates the token too: the
// join checks both revoked_at columns, so revoking an invite is a complete kill
// switch rather than only blocking new exchanges.
func (s *Store) TokenOwner(ctx context.Context, tokenHash string) (*Member, *Namespace, error) {
	var (
		memberID     string
		namespace    string
		tokenRevoked sql.NullString
		invRevoked   sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT m.id, m.namespace, t.revoked_at, i.revoked_at
		FROM tokens t
		JOIN invites i ON i.invite_id = t.invite_id
		JOIN members m ON m.id = i.member_id
		WHERE t.token_hash = ?`, tokenHash,
	).Scan(&memberID, &namespace, &tokenRevoked, &invRevoked)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, ErrTokenNotFound
		}
		return nil, nil, fmt.Errorf("store: resolving token: %w", err)
	}
	if tokenRevoked.Valid || invRevoked.Valid {
		return nil, nil, ErrTokenNotFound
	}

	member, err := s.Member(ctx, memberID)
	if err != nil {
		return nil, nil, err
	}
	ns, err := s.Namespace(ctx, namespace)
	if err != nil {
		return nil, nil, err
	}
	return member, ns, nil
}

// TouchToken updates last_used_at. Best effort, same reasoning as TouchInvite.
func (s *Store) TouchToken(ctx context.Context, tokenHash string) {
	_, _ = s.db.ExecContext(ctx,
		`UPDATE tokens SET last_used_at = ? WHERE token_hash = ?`,
		time.Now().UTC().Format(time.RFC3339), tokenHash)
}

// isUniqueViolation reports whether err is a SQLite uniqueness failure.
//
// The driver surfaces constraint failures as plain errors with a message, so
// matching the text is the portable option. It is scoped to "UNIQUE" so a
// foreign-key or check failure is not mistaken for a duplicate.
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return contains(msg, "UNIQUE constraint failed") || contains(msg, "constraint failed: UNIQUE")
}

func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && (haystack == needle ||
		len(needle) == 0 ||
		indexOf(haystack, needle) >= 0)
}

func indexOf(haystack, needle string) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return i
		}
	}
	return -1
}

func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}
