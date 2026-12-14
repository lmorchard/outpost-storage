package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestPutRecordInsertsAndUpdates(t *testing.T) {
	ctx := context.Background()
	s := migratedStore(t)
	mustNamespace(t, s, "ns", PresetPublicRead)

	rec, updatedElsewhere, err := s.PutRecord(ctx, "ns", "ih", "mh", `{"a":1}`, false, time.Time{})
	if err != nil {
		t.Fatalf("first PutRecord: %v", err)
	}
	if updatedElsewhere {
		t.Error("first write reported updated_elsewhere")
	}
	if rec.ValueJSON != `{"a":1}` {
		t.Errorf("value = %s", rec.ValueJSON)
	}
	if rec.CreatedAt.IsZero() || rec.UpdatedAt.IsZero() {
		t.Error("timestamps not set")
	}

	// A second write by the same member updates in place and preserves created_at.
	firstCreated := rec.CreatedAt
	rec2, _, err := s.PutRecord(ctx, "ns", "ih", "mh", `{"a":2}`, false, time.Time{})
	if err != nil {
		t.Fatalf("second PutRecord: %v", err)
	}
	if rec2.ValueJSON != `{"a":2}` {
		t.Errorf("value after update = %s", rec2.ValueJSON)
	}
	if !rec2.CreatedAt.Equal(firstCreated) {
		t.Errorf("created_at changed on update: %v -> %v", firstCreated, rec2.CreatedAt)
	}

	n, err := s.CountRecords(ctx, "ns")
	if err != nil {
		t.Fatalf("CountRecords: %v", err)
	}
	if n != 1 {
		t.Fatalf("stored %d records, want 1 (upsert should not duplicate)", n)
	}
}

func TestPutRecordExclusivity(t *testing.T) {
	ctx := context.Background()
	s := migratedStore(t)
	mustNamespace(t, s, "ns", PresetGroupHidden)

	if _, _, err := s.PutRecord(ctx, "ns", "ih", "member-a", `{}`, true, time.Time{}); err != nil {
		t.Fatalf("first claim: %v", err)
	}

	// A different member is refused.
	_, _, err := s.PutRecord(ctx, "ns", "ih", "member-b", `{}`, true, time.Time{})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("want ErrConflict, got %v", err)
	}

	// The original holder may keep updating.
	if _, _, err := s.PutRecord(ctx, "ns", "ih", "member-a", `{"v":2}`, true, time.Time{}); err != nil {
		t.Fatalf("holder update: %v", err)
	}
}

func TestNonExclusiveAllowsTwoMembers(t *testing.T) {
	ctx := context.Background()
	s := migratedStore(t)
	mustNamespace(t, s, "ns", PresetPublicRead)

	if _, _, err := s.PutRecord(ctx, "ns", "ih", "member-a", `{"a":1}`, false, time.Time{}); err != nil {
		t.Fatalf("member-a: %v", err)
	}
	if _, _, err := s.PutRecord(ctx, "ns", "ih", "member-b", `{"b":1}`, false, time.Time{}); err != nil {
		t.Fatalf("member-b: %v", err)
	}

	recs, err := s.RecordsForItems(ctx, "ns", []string{"ih"})
	if err != nil {
		t.Fatalf("RecordsForItems: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("got %d records, want 2", len(recs))
	}
}

func TestPutRecordStaleWrite(t *testing.T) {
	ctx := context.Background()
	s := migratedStore(t)
	mustNamespace(t, s, "ns", PresetPublicRead)

	if _, _, err := s.PutRecord(ctx, "ns", "ih", "mh", `{"v":1}`, false, time.Time{}); err != nil {
		t.Fatalf("initial write: %v", err)
	}

	// A precondition older than the record must be refused.
	past := time.Now().UTC().Add(-time.Hour)
	_, _, err := s.PutRecord(ctx, "ns", "ih", "mh", `{"v":2}`, false, past)
	if !errors.Is(err, ErrStaleWrite) {
		t.Fatalf("want ErrStaleWrite, got %v", err)
	}

	// A precondition in the future is satisfied.
	future := time.Now().UTC().Add(time.Hour)
	if _, _, err := s.PutRecord(ctx, "ns", "ih", "mh", `{"v":3}`, false, future); err != nil {
		t.Fatalf("future precondition: %v", err)
	}
}

func TestDeleteRecord(t *testing.T) {
	ctx := context.Background()
	s := migratedStore(t)
	mustNamespace(t, s, "ns", PresetPublicRead)

	if _, _, err := s.PutRecord(ctx, "ns", "ih", "member-a", `{}`, false, time.Time{}); err != nil {
		t.Fatalf("write: %v", err)
	}

	// Another member has nothing to delete.
	n, err := s.DeleteRecord(ctx, "ns", "ih", "member-b")
	if err != nil {
		t.Fatalf("delete other: %v", err)
	}
	if n != 0 {
		t.Errorf("deleted %d rows belonging to another member", n)
	}

	// The holder deletes theirs.
	n, err = s.DeleteRecord(ctx, "ns", "ih", "member-a")
	if err != nil {
		t.Fatalf("delete own: %v", err)
	}
	if n != 1 {
		t.Errorf("deleted %d rows, want 1", n)
	}
}

func TestRecordsForItemsEmptyList(t *testing.T) {
	ctx := context.Background()
	s := migratedStore(t)

	recs, err := s.RecordsForItems(ctx, "ns", nil)
	if err != nil {
		t.Fatalf("RecordsForItems(nil): %v", err)
	}
	if len(recs) != 0 {
		t.Fatalf("got %d records for an empty list", len(recs))
	}
}

func TestRecordsForItemsFilters(t *testing.T) {
	ctx := context.Background()
	s := migratedStore(t)
	mustNamespace(t, s, "ns", PresetPublicRead)

	if _, _, err := s.PutRecord(ctx, "ns", "ih-1", "mh", `{"n":1}`, false, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutRecord(ctx, "ns", "ih-2", "mh", `{"n":2}`, false, time.Time{}); err != nil {
		t.Fatal(err)
	}

	recs, err := s.RecordsForItems(ctx, "ns", []string{"ih-1"})
	if err != nil {
		t.Fatalf("RecordsForItems: %v", err)
	}
	if len(recs) != 1 || recs[0].ItemHash != "ih-1" {
		t.Fatalf("filter did not apply: %+v", recs)
	}
}
