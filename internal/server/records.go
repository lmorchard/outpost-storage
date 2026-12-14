package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/lmorchard/outpost-storage/internal/schema"
	"github.com/lmorchard/outpost-storage/internal/store"
)

// MaxQueryItems bounds how many item IDs one read may ask about.
//
// The shim sends one rendered page, so a few hundred covers it with room to
// spare. The bound exists so a caller cannot turn a query endpoint into a
// whole-namespace enumeration by sending every ID it can invent.
const MaxQueryItems = 500

// itemResult is one item's state as seen by this viewer.
//
// There is deliberately no member field. Cross-giver visibility is
// "claimed", never "claimed by whom": giver A knowing that giver B holds an item
// is the same spoiled surprise by a longer route.
type itemResult struct {
	ItemID    string          `json:"item_id"`
	Value     json.RawMessage `json:"value"`
	Mine      bool            `json:"mine"`
	UpdatedAt string          `json:"updated_at"`
}

// readResponse is the projection for one viewer.
type readResponse struct {
	Items []itemResult `json:"items"`
}

// queryRequest is the POST body for a batched read.
type queryRequest struct {
	ItemIDs []string `json:"item_ids"`
}

// handleQueryRecords serves POST /api/n/{ns}/records/query.
//
// A POST rather than a GET because the request carries up to MaxQueryItems
// identifiers: a query string of that size would be truncated by proxies, and
// putting item IDs in a URL also puts them in access logs and browser history.
func (s *Server) handleQueryRecords(w http.ResponseWriter, r *http.Request) {
	member, ns, ok := s.requireMember(w, r)
	if !ok {
		return
	}
	if !s.authorizeNamespace(w, ns, member, r, "read") {
		return
	}

	var req queryRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "bad_request"})
		return
	}
	if len(req.ItemIDs) > MaxQueryItems {
		writeJSON(w, http.StatusRequestEntityTooLarge, errorBody{Error: "too_many_items"})
		return
	}

	// Blind every requested ID. The client sends what the page already shows; the
	// server hashes it and never compares plaintext.
	blinded := make([]string, 0, len(req.ItemIDs))
	for _, id := range req.ItemIDs {
		if id == "" {
			continue
		}
		h, err := s.blinder.BlindItem(id)
		if err != nil {
			continue
		}
		blinded = append(blinded, h)
	}

	records, err := s.store.RecordsForItems(r.Context(), ns.Name, blinded)
	if err != nil {
		s.log.ErrorContext(r.Context(), "querying records", "err", err)
		writeJSON(w, http.StatusInternalServerError, errorBody{Error: "internal"})
		return
	}

	viewerHash, err := s.blinder.BlindMember(member.ID)
	if err != nil {
		s.log.ErrorContext(r.Context(), "blinding viewer", "err", err)
		writeJSON(w, http.StatusInternalServerError, errorBody{Error: "internal"})
		return
	}

	projected := s.project(ns, records, viewerHash)

	// Map blinds back to the plain IDs the client sent. This is the only place
	// the two representations meet, and it is per-request: nothing durable is
	// keyed on the plaintext.
	byHash := make(map[string]string, len(req.ItemIDs))
	for _, id := range req.ItemIDs {
		if h, err := s.blinder.BlindItem(id); err == nil {
			byHash[h] = id
		}
	}

	resp := readResponse{Items: make([]itemResult, 0, len(projected))}
	for _, rec := range projected {
		itemID, known := byHash[rec.ItemHash]
		if !known {
			continue
		}
		resp.Items = append(resp.Items, itemResult{
			ItemID:    itemID,
			Value:     json.RawMessage(rec.ValueJSON),
			Mine:      rec.MemberHash == viewerHash,
			UpdatedAt: rec.UpdatedAt.UTC().Format(time.RFC3339),
		})
	}
	writeJSON(w, http.StatusOK, resp)
}

// putRequest is the POST/PUT body for a write.
type putRequest struct {
	Value json.RawMessage `json:"value"`
	// IfUnmodifiedSince is an RFC3339 timestamp from a prior read. When set, a
	// record modified after it is refused, which is how a client learns another
	// device changed the value.
	IfUnmodifiedSince string `json:"if_unmodified_since"`
}

// handlePutRecord serves PUT /api/n/{ns}/records/{item_id}.
func (s *Server) handlePutRecord(w http.ResponseWriter, r *http.Request) {
	member, ns, ok := s.requireMember(w, r)
	if !ok {
		return
	}
	if !s.authorizeNamespace(w, ns, member, r, "write") {
		return
	}

	itemID := r.PathValue("item_id")
	if itemID == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "bad_request"})
		return
	}

	var req putRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "bad_request"})
		return
	}
	if len(req.Value) == 0 {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "bad_request"})
		return
	}

	// Validate before touching the store. A schema violation names a field and a
	// rule, never the value.
	validator, err := schema.Compile([]byte(ns.SchemaJSON))
	if err != nil {
		// A namespace that cannot compile its own schema is an operator error, not
		// a client one. Refuse the write rather than silently accepting anything.
		s.log.ErrorContext(r.Context(), "namespace schema does not compile", "ns", ns.Name, "err", err)
		writeJSON(w, http.StatusInternalServerError, errorBody{Error: "internal"})
		return
	}
	if err := validator.ValidateJSON(req.Value); err != nil {
		var ve *schema.ValidationError
		if errors.As(err, &ve) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
				"error":  "invalid_value",
				"fields": ve.Fields,
			})
			return
		}
		writeJSON(w, http.StatusUnprocessableEntity, errorBody{Error: "invalid_value"})
		return
	}

	var ifUnmodified time.Time
	if req.IfUnmodifiedSince != "" {
		if parsed, err := time.Parse(time.RFC3339, req.IfUnmodifiedSince); err == nil {
			ifUnmodified = parsed
		}
	}

	itemHash, err := s.blinder.BlindItem(itemID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "bad_request"})
		return
	}
	memberHash, err := s.blinder.BlindMember(member.ID)
	if err != nil {
		s.log.ErrorContext(r.Context(), "blinding member", "err", err)
		writeJSON(w, http.StatusInternalServerError, errorBody{Error: "internal"})
		return
	}

	rec, updatedElsewhere, err := s.store.PutRecord(
		r.Context(), ns.Name, itemHash, memberHash, string(req.Value), ns.Exclusive, ifUnmodified)
	switch {
	case errors.Is(err, store.ErrConflict):
		// Loud on purpose: two relatives racing the same item must not silently
		// produce one gift in two boxes.
		writeJSON(w, http.StatusConflict, errorBody{Error: "already_claimed"})
		return
	case errors.Is(err, store.ErrStaleWrite):
		writeJSON(w, http.StatusConflict, errorBody{Error: "stale_write"})
		return
	case err != nil:
		s.log.ErrorContext(r.Context(), "writing record", "err", err)
		writeJSON(w, http.StatusInternalServerError, errorBody{Error: "internal"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"item_id":           itemID,
		"updated_at":        rec.UpdatedAt.UTC().Format(time.RFC3339),
		"updated_elsewhere": updatedElsewhere,
	})
}

// handleDeleteRecord serves DELETE /api/n/{ns}/records/{item_id}.
func (s *Server) handleDeleteRecord(w http.ResponseWriter, r *http.Request) {
	member, ns, ok := s.requireMember(w, r)
	if !ok {
		return
	}
	if !s.authorizeNamespace(w, ns, member, r, "write") {
		return
	}

	itemID := r.PathValue("item_id")
	if itemID == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "bad_request"})
		return
	}

	itemHash, err := s.blinder.BlindItem(itemID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "bad_request"})
		return
	}
	memberHash, err := s.blinder.BlindMember(member.ID)
	if err != nil {
		s.log.ErrorContext(r.Context(), "blinding member", "err", err)
		writeJSON(w, http.StatusInternalServerError, errorBody{Error: "internal"})
		return
	}

	removed, err := s.store.DeleteRecord(r.Context(), ns.Name, itemHash, memberHash)
	if err != nil {
		s.log.ErrorContext(r.Context(), "deleting record", "err", err)
		writeJSON(w, http.StatusInternalServerError, errorBody{Error: "internal"})
		return
	}
	if removed == 0 {
		// Nothing of theirs to withdraw. 404 is correct and leaks nothing: it says
		// "you have no record here", which the caller already knew.
		writeJSON(w, http.StatusNotFound, errorBody{Error: "not_found"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// authorizeNamespace enforces the namespace a token actually belongs to, and
// then the preset's write rules.
//
// Returns false after writing the failure response.
func (s *Server) authorizeNamespace(
	w http.ResponseWriter, ns namespaceInfo, member *memberIdentity, r *http.Request, action string,
) bool {
	// A token is scoped to its own namespace. Asking about another one is an
	// error, not a permission check: the token carries no identity outside its
	// namespace.
	requested := r.PathValue("ns")
	if requested != "" && requested != ns.Name {
		// Same response as an unknown namespace, so token scoping cannot be
		// probed for which namespaces exist.
		writeJSON(w, http.StatusNotFound, errorBody{Error: "not_found"})
		return false
	}

	if ns.BlindedTo(member.ID, member.DisplayName) {
		// A blind viewer receives the same response as a viewer with no data.
		// Returning an empty list would tell them the namespace has contents.
		//
		// For writes this also means a blind viewer cannot write: they cannot see
		// what they would collide with, and exclusivity would let them discover
		// item state by probing for 409s. Refusing outright is the only safe rule.
		writeJSON(w, http.StatusNotFound, errorBody{Error: "not_found"})
		return false
	}

	return true
}

// project applies the namespace preset to a record set for one viewer.
//
// This is the single place visibility is decided. Every read path calls it, and
// no handler builds a response from store.Record directly.
func (s *Server) project(ns namespaceInfo, records []store.Record, viewerHash string) []store.Record {
	// A blind viewer gets nothing at all. Checked again here even though
	// authorizeNamespace rejects them earlier: this function is the invariant, and
	// it must hold if a future caller forgets the earlier gate.
	//
	// The blind list may name a member id or a display name (see BlindedTo), and
	// only the id is available here, so this check is the id half. Name matching
	// happens in authorizeNamespace where the name is in hand.
	for _, blind := range ns.BlindTo {
		if h, err := s.blinder.BlindMember(blind); err == nil && h == viewerHash {
			return nil
		}
	}

	switch ns.Preset {
	case store.PresetPrivateToUser:
		out := make([]store.Record, 0, len(records))
		for _, rec := range records {
			if rec.MemberHash == viewerHash {
				out = append(out, rec)
			}
		}
		return out
	case store.PresetGroupHidden, store.PresetPublicRead:
		return records
	default:
		// An unknown preset fails closed. Reaching this means a namespace row holds
		// a value this build does not understand, and guessing would be worse.
		return nil
	}
}
