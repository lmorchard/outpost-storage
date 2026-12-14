package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// /metrics requires a credential. Source-address gating was tried and does not
// work: the Caddy proxy that must be blocked is on the same tailnet as the
// Prometheus that must be allowed.

func metricsServer(t *testing.T, token string) *Server {
	t.Helper()
	srv := testServer(t)
	srv.cfg.MetricsToken = token
	return srv
}

func getMetricsFrom(t *testing.T, srv *Server, remoteAddr, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.RemoteAddr = remoteAddr
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

// The regression that matters: a tailnet source with no token must be refused.
// Before this gate, a request from the proxy's tailnet address returned 200 with
// record counts.
func TestMetricsRefusedFromTailnetWithoutToken(t *testing.T) {
	srv := metricsServer(t, "s3cret")

	rec := getMetricsFrom(t, srv, "100.83.148.46:54321", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("tailnet source without a token got %d, want 404", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "outpost_storage_") {
		t.Errorf("leaked metrics without a token: %s", rec.Body)
	}
}

func TestMetricsRefusedWithWrongToken(t *testing.T) {
	srv := metricsServer(t, "s3cret")
	rec := getMetricsFrom(t, srv, "10.0.0.1:1234", "wrong")
	if rec.Code != http.StatusNotFound {
		t.Errorf("wrong token got %d, want 404", rec.Code)
	}
}

// Unset token closes the endpoint entirely. Failing open here would silently
// restore the public leak this replaced.
func TestMetricsClosedWhenNoTokenConfigured(t *testing.T) {
	srv := metricsServer(t, "")
	for _, addr := range []string{"127.0.0.1:1234", "100.83.148.46:1234", "10.0.0.1:1234"} {
		rec := getMetricsFrom(t, srv, addr, "")
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s with no configured token got %d, want 404", addr, rec.Code)
		}
	}
}

func TestMetricsAllowedWithCorrectToken(t *testing.T) {
	srv := metricsServer(t, "s3cret")
	// Any source, including the proxy's: the credential is what decides.
	for _, addr := range []string{"127.0.0.1:1234", "100.83.148.46:1234", "10.0.0.1:1234"} {
		rec := getMetricsFrom(t, srv, addr, "s3cret")
		if rec.Code != http.StatusOK {
			t.Errorf("%s with the token got %d, want 200", addr, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "# TYPE outpost_storage_requests_total counter") {
			t.Errorf("%s body lacks the request counter", addr)
		}
	}
}

// Query-string token is supported for Prometheus static_configs, which has no
// header field. Documented as the less preferred form because a URL lands in
// access logs.
func TestMetricsAcceptsQueryToken(t *testing.T) {
	srv := metricsServer(t, "s3cret")
	req := httptest.NewRequest(http.MethodGet, "/metrics?token=s3cret", nil)
	req.RemoteAddr = "10.0.0.1:1234"
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("query token got %d, want 200", rec.Code)
	}
}

func TestMetricsNoStoreAndContentType(t *testing.T) {
	srv := metricsServer(t, "s3cret")
	rec := getMetricsFrom(t, srv, "127.0.0.1:1234", "s3cret")
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}
	if got := rec.Header().Get("Content-Type"); !strings.Contains(got, "text/plain") {
		t.Errorf("Content-Type = %q", got)
	}
}

// The failure metric must carry a bounded reason vocabulary and never an invite
// id or an address.
func TestExchangeFailureMetricHasNoIdentifiers(t *testing.T) {
	f := newBlindFixture(t, "group-hidden-from-owner", false)
	f.srv.cfg.MetricsToken = "s3cret"

	bad := f.do(t, http.MethodPost, "/i/not-a-real-secret/exchange", "", `{}`)
	if bad.Code != http.StatusNotFound {
		t.Fatalf("expected a refusal, got %d", bad.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Authorization", "Bearer s3cret")
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, req)
	body := rec.Body.String()

	if !strings.Contains(body, `outpost_storage_exchange_failures_total{reason="unknown_invite"}`) {
		t.Errorf("failure counter missing or mislabelled:\n%s", body)
	}
	for _, leak := range []string{"not-a-real-secret", "127.0.0.1"} {
		if strings.Contains(body, leak) {
			t.Errorf("metrics leaked %q:\n%s", leak, body)
		}
	}
}
