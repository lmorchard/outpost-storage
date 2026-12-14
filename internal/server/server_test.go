package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lmorchard/outpost-storage/internal/config"
	"github.com/lmorchard/outpost-storage/internal/identity"
	"github.com/lmorchard/outpost-storage/internal/store"
)

func testServer(t *testing.T) *Server {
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

	blinder, err := identity.NewBlinder([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewBlinder: %v", err)
	}

	srv, err := New(Options{
		Config: &config.Config{
			Addr:    ":0",
			DBPath:  "test.db",
			Origins: []string{"https://wishlist.lmorchard.com"},
		},
		Store:         st,
		Blinder:       blinder,
		Version:       "test",
		SchemaVersion: 1,
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	return srv
}

func get(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestHealthz(t *testing.T) {
	srv := testServer(t)
	rec := get(t, srv.Handler(), "/healthz")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decoding body: %v", err)
	}
	if body["status"] != "ok" {
		t.Errorf("status field = %v, want ok", body["status"])
	}
	if body["version"] != "test" {
		t.Errorf("version = %v, want test", body["version"])
	}
	if _, ok := body["uptime_seconds"]; !ok {
		t.Error("missing uptime_seconds")
	}
}

// The not-found body must match the API's error envelope, because the design
// requires that an unknown namespace and a forbidden namespace be
// indistinguishable. If routing used a different shape, that would leak.
func TestNotFoundShape(t *testing.T) {
	srv := testServer(t)
	rec := get(t, srv.Handler(), "/api/n/nope/records")

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decoding body: %v", err)
	}
	if body["error"] != "not_found" {
		t.Errorf("error = %v, want not_found", body["error"])
	}
	if len(body) != 1 {
		t.Errorf("body has %d keys, want exactly 1 (no detail allowed)", len(body))
	}
}

// Responses are per-viewer; a shared cache must never hold one.
func TestNoStoreHeader(t *testing.T) {
	srv := testServer(t)
	rec := get(t, srv.Handler(), "/healthz")
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

func TestCORSAllowsKnownOrigin(t *testing.T) {
	srv := testServer(t)
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("Origin", "https://wishlist.lmorchard.com")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://wishlist.lmorchard.com" {
		t.Errorf("allow-origin = %q", got)
	}
	if got := rec.Header().Get("Vary"); !strings.Contains(got, "Origin") {
		t.Errorf("Vary = %q, want it to include Origin", got)
	}
}

func TestCORSRejectsUnknownOrigin(t *testing.T) {
	srv := testServer(t)
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("allow-origin = %q, want empty for an unknown origin", got)
	}
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d; an unknown origin should get no header, not an error", rec.Code)
	}
}

func TestPreflight(t *testing.T) {
	srv := testServer(t)
	req := httptest.NewRequest(http.MethodOptions, "/api/me", nil)
	req.Header.Set("Origin", "https://wishlist.lmorchard.com")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Errorf("preflight status = %d, want 204", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Methods"); !strings.Contains(got, "PUT") {
		t.Errorf("allow-methods = %q, want it to include PUT", got)
	}
}

// The invite secret is the credential. A log line containing it is a credential
// in a log file.
func TestRedactPath(t *testing.T) {
	cases := map[string]string{
		"/i/abc123":               "/i/<redacted>",
		"/i/abc123/exchange":      "/i/<redacted>/exchange",
		"/i/":                     "/i/",
		"/healthz":                "/healthz",
		"/api/n/wishlist/records": "/api/n/wishlist/records",
		"/i/abc123/":              "/i/<redacted>/",
	}
	for in, want := range cases {
		if got := redactPath(in); got != want {
			t.Errorf("redactPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNewRequiresDependencies(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Error("New accepted empty Options")
	}
	blinder, _ := identity.NewBlinder([]byte("0123456789abcdef0123456789abcdef"))
	if _, err := New(Options{Config: &config.Config{}, Blinder: blinder}); err == nil {
		t.Error("New accepted nil Store")
	}
}

func TestParseLevel(t *testing.T) {
	cases := map[string]slog.Level{
		"debug": slog.LevelDebug,
		"info":  slog.LevelInfo,
		"warn":  slog.LevelWarn,
		"error": slog.LevelError,
		"":      slog.LevelInfo,
		"junk":  slog.LevelInfo,
		"DEBUG": slog.LevelDebug,
	}
	for in, want := range cases {
		if got := parseLevel(in); got != want {
			t.Errorf("parseLevel(%q) = %v, want %v", in, got, want)
		}
	}
}
