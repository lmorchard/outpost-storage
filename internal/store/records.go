package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ErrConflict is returned when an exclusive namespace already has a record for
// the item, held by someone else.
var ErrConflict = errors.New("store: item already claimed")

// ErrStaleWrite is returned when a caller's if-unmodified-since precondition
// does not hold: the record changed since the caller last read it.
var ErrStaleWrite = errors.New("store: record changed since it was read")

// Record is one stored value.
//
// ItemHash and MemberHash are blinds, never plain identifiers. The store has no
// way to recover what they refer to, which is the point: a dump of this table
// reveals no item, no person, and no claim.
type Record struct {
	Namespace  string
	ItemHash   string
	MemberHash string
	ValueJSON  string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// PutRecord writes one value, returning the stored record.
//
// Preconditions are checked inside a serialized transaction:
//
//   - exclusive namespaces refuse a second member's record for the same item
//     (ErrConflict);
//   - a non-zero ifUnmodifiedSince refuses the write when the current record was
//     modified after it (ErrStaleWrite), which is how a client learns that
//     another device changed the value underneath it.
//
// Both checks read then write, so they must not interleave. The connection is
// opened with _txlock=immediate, which takes the write lock at BEGIN rather than
// at first write; the alternative is a check-then-insert that can lose a race and
// land two claims on one item.
func (s *Store) PutRecord(
	ctx context.Context,
	namespace, itemHash, memberHash, valueJSON string,
	exclusive bool,
	ifUnmodifiedSince time.Time,
) (*Record, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, fmt.Errorf("store: beginning record write: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after a successful commit

	now := time.Now().UTC()

	// Exclusivity: does anyone else hold this item?
	if exclusive {
		var holder string
		err := tx.QueryRowContext(ctx,
			`SELECT member_hash FROM records WHERE namespace = ? AND item_hash = ?`,
			namespace, itemHash).Scan(&holder)
		switch {
		case err == nil:
			if holder != memberHash {
				return nil, false, ErrConflict
			}
		case errors.Is(err, sql.ErrNoRows):
			// Nobody holds it; proceed.
		default:
			return nil, false, fmt.Errorf("store: checking exclusivity: %w", err)
		}
	}

	// Staleness: has the caller's view gone out from under them?
	updatedElsewhere := false
	if !ifUnmodifiedSince.IsZero() {
		var existingUpdated string
		err := tx.QueryRowContext(ctx,
			`SELECT updated_at FROM records
			 WHERE namespace = ? AND item_hash = ? AND member_hash = ?`,
			namespace, itemHash, memberHash).Scan(&existingUpdated)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, false, fmt.Errorf("store: checking staleness: %w", err)
		}
		if err == nil {
			if parseTime(existingUpdated).After(ifUnmodifiedSince) {
				return nil, false, ErrStaleWrite
			}
		}
	}

	// Upsert. A repeat write by the same member updates in place; created_at is
	// preserved so the record keeps its original timestamp.
	_, err = tx.ExecContext(ctx, `
		INSERT INTO records (namespace, item_hash, member_hash, value_json, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (namespace, item_hash, member_hash)
		DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
		namespace, itemHash, memberHash, valueJSON,
		now.Format(time.RFC3339), now.Format(time.RFC3339),
	)
	if err != nil {
		if isUniqueViolation(err) {
			// The only unique constraint reachable here is the record identity, so
			// a violation means someone inserted between the check and the upsert.
			return nil, false, ErrConflict
		}
		return nil, false, fmt.Errorf("store: writing record: %w", err)
	}

	var rec Record
	var createdAt, updatedAt string
	if err := tx.QueryRowContext(ctx,
		`SELECT namespace, item_hash, member_hash, value_json, created_at, updated_at
		 FROM records WHERE namespace = ? AND item_hash = ? AND member_hash = ?`,
		namespace, itemHash, memberHash,
	).Scan(&rec.Namespace, &rec.ItemHash, &rec.MemberHash, &rec.ValueJSON, &createdAt, &updatedAt); err != nil {
		return nil, false, fmt.Errorf("store: re-reading written record: %w", err)
	}
	rec.CreatedAt = parseTime(createdAt)
	rec.UpdatedAt = parseTime(updatedAt)

	if err := tx.Commit(); err != nil {
		return nil, false, fmt.Errorf("store: committing record write: %w", err)
	}
	return &rec, updatedElsewhere, nil
}

// DeleteRecord removes one member's record for an item.
//
// Returns the number of rows removed (0 when there was nothing to withdraw),
// so a caller can distinguish "withdrew my claim" from "I had no claim".
func (s *Store) DeleteRecord(ctx context.Context, namespace, itemHash, memberHash string) (int, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM records WHERE namespace = ? AND item_hash = ? AND member_hash = ?`,
		namespace, itemHash, memberHash)
	if err != nil {
		return 0, fmt.Errorf("store: deleting record: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: deleting record: %w", err)
	}
	return int(n), nil
}

// RecordsForItems returns every record in a namespace whose item blind is in the
// supplied set.
//
// The caller supplies already-blinded item hashes. This is the only read path:
// there is deliberately no "list everything in the namespace", because a blind
// viewer must not be able to discover what exists and an enumeration endpoint
// makes the projection rule impossible to enforce in one place.
func (s *Store) RecordsForItems(ctx context.Context, namespace string, itemHashes []string) ([]Record, error) {
	if len(itemHashes) == 0 {
		return nil, nil
	}

	// SQLite has no array binding, so build a placeholder list. The count is
	// bounded by the caller (the shim sends one page of items, not the archive).
	placeholders := make([]byte, 0, len(itemHashes)*2)
	args := make([]any, 0, len(itemHashes)+1)
	args = append(args, namespace)
	for i, h := range itemHashes {
		if i > 0 {
			placeholders = append(placeholders, ',')
		}
		placeholders = append(placeholders, '?')
		args = append(args, h)
	}

	query := `SELECT namespace, item_hash, member_hash, value_json, created_at, updated_at
	          FROM records
	          WHERE namespace = ? AND item_hash IN (` + string(placeholders) + `)`

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: querying records: %w", err)
	}
	defer rows.Close()

	var out []Record
	for rows.Next() {
		var (
			rec                  Record
			createdAt, updatedAt string
		)
		if err := rows.Scan(&rec.Namespace, &rec.ItemHash, &rec.MemberHash,
			&rec.ValueJSON, &createdAt, &updatedAt); err != nil {
			return nil, fmt.Errorf("store: scanning record: %w", err)
		}
		rec.CreatedAt = parseTime(createdAt)
		rec.UpdatedAt = parseTime(updatedAt)
		out = append(out, rec)
	}
	return out, rows.Err()
}

// CountRecords reports how many records a namespace holds.
//
// Operator-facing only. It must never be reachable from a request path that a
// blind viewer can call: "3 of 12 claimed" is the leak this whole design exists
// to prevent.
func (s *Store) CountRecords(ctx context.Context, namespace string) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM records WHERE namespace = ?`, namespace).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: counting records: %w", err)
	}
	return n, nil
}
