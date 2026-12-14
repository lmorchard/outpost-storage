package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// /metrics is reachable from the private network Prometheus scrapes fromm, and
// from nowhere else. A misconfigured proxy must not be able to publish it.
func TestMetricsRefusedFromPublicSource(t *testing.T) {
	srv := testServer(t)

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.RemoteAddr = "203.0.113.7:54321" // TEST-NET-3, not private
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Errorf("public source got %d, want 404", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "outpost_storage_") {
		t.Errorf("public source saw metrics: %s", rec.Body)
	}
}

func TestMetricsAllowedFromPrivateSources(t *testing.T) {
	for _, addr := range []string{
		"127.0.0.1:1234",      // loopback
		"[::1]:1234",          // loopback v6
		"192.168.123.10:9000", // RFC1918
		"10.1.2.3:9000",       // RFC1918
		"100.83.148.46:9000",  // Tailscale CGNAT
	} {
		srv := testServer(t)
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.RemoteAddr = addr
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("%s got %d, want 200", addr, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "# TYPE outpost_storage_requests_total counter") {
			t.Errorf("%s body lacks the request counter:\n%s", addr, rec.Body)
		}
	}
}

// The failure metric must carry a bounded reason vocabulary and never an invite
// id or an address.
func TestExchangeFailureMetricHasNoIdentifiers(t *testing.T) {
	f := newBlindFixture(t, "group-hidden-from-owner", false)

	// A wrong code word produces a failure.
	bad := f.do(t, http.MethodPost, "/i/not-a-real-secret/exchange", "", `{}`)
	if bad.Code != http.StatusNotFound {
		t.Fatalf("expected a refusal, got %d", bad.Code)
	}

	rec := f.getMetrics(t)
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

func TestIsPrivateSource(t *testing.T) {
	cases := map[string]bool{
		"127.0.0.1:80":       true,
		"[::1]:80":           true,
		"192.168.1.1:80":     true,
		"10.0.0.1:80":        true,
		"172.16.0.1:80":      true,
		"100.64.0.1:80":      true,
		"100.127.255.254:80": true,
		"8.8.8.8:80":         false,
		"203.0.113.7:80":     false,
		"100.128.0.1:80":     false, // just outside the CGNAT block
		"not-an-address":     false,
	}
	for addr, want := range cases {
		if got := isPrivateSource(addr); got != want {
			t.Errorf("isPrivateSource(%q) = %v, want %v", addr, got, want)
		}
	}
}
