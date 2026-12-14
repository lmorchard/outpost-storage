package server

// Prometheus metrics, hand-rolled in the text exposition format.
//
// A client library would be more capable than this service needs: the whole
// surface is a few counters and a gauge, and pulling in a dependency to emit
// thirty lines of text would mean a vendored module that has to be kept current
// for no benefit. The format is stable and simple enough to write directly.

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/lmorchard/outpost-storage/internal/identity"
)

// metrics holds the counters and gauges this service exposes.
type metrics struct {
	// requests counts HTTP requests by method and status.
	mu       sync.Mutex
	requests map[requestKey]*atomic.Int64

	// exchangeFailures counts invite-exchange failures by reason code.
	// Never by invite or by source address: a per-invite counter would be a
	// success/failure trail, and telling apart "wrong code" from "unknown link"
	// over time is exactly the oracle the design refuses to build.
	exchangeFailures sync.Map // string -> *atomic.Int64
}

type requestKey struct {
	method string
	status int
}

func newMetrics() *metrics {
	return &metrics{requests: map[requestKey]*atomic.Int64{}}
}

func (m *metrics) observeRequest(method string, status int) {
	key := requestKey{method: method, status: status}
	m.mu.Lock()
	counter, ok := m.requests[key]
	if !ok {
		counter = &atomic.Int64{}
		m.requests[key] = counter
	}
	m.mu.Unlock()
	counter.Add(1)
}

// observeExchangeFailure records a refusal by reason.
func (m *metrics) observeExchangeFailure(reason string) {
	if reason == "" {
		reason = "unknown"
	}
	value, _ := m.exchangeFailures.LoadOrStore(reason, &atomic.Int64{})
	value.(*atomic.Int64).Add(1)
}

// render writes the exposition body.
func (m *metrics) render(recordsByNamespace map[string]int) string {
	var b strings.Builder

	b.WriteString("# HELP outpost_storage_requests_total HTTP requests handled.\n")
	b.WriteString("# TYPE outpost_storage_requests_total counter\n")
	m.mu.Lock()
	keys := make([]requestKey, 0, len(m.requests))
	for k := range m.requests {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].method != keys[j].method {
			return keys[i].method < keys[j].method
		}
		return keys[i].status < keys[j].status
	})
	for _, k := range keys {
		fmt.Fprintf(&b, "outpost_storage_requests_total{method=%q,status=%q} %d\n",
			k.method, fmt.Sprint(k.status), m.requests[k].Load())
	}
	m.mu.Unlock()

	b.WriteString("# HELP outpost_storage_exchange_failures_total Invite exchanges refused, by reason code.\n")
	b.WriteString("# TYPE outpost_storage_exchange_failures_total counter\n")
	var reasons []string
	m.exchangeFailures.Range(func(k, _ any) bool {
		reasons = append(reasons, k.(string))
		return true
	})
	sort.Strings(reasons)
	for _, reason := range reasons {
		v, _ := m.exchangeFailures.Load(reason)
		fmt.Fprintf(&b, "outpost_storage_exchange_failures_total{reason=%q} %d\n",
			reason, v.(*atomic.Int64).Load())
	}

	b.WriteString("# HELP outpost_storage_records Stored records per namespace.\n")
	b.WriteString("# TYPE outpost_storage_records gauge\n")
	names := make([]string, 0, len(recordsByNamespace))
	for name := range recordsByNamespace {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Fprintf(&b, "outpost_storage_records{namespace=%q} %d\n", name, recordsByNamespace[name])
	}

	return b.String()
}

// handleMetrics serves GET /metrics.
//
// Authenticated by a bearer token, not by source address.
//
// Two earlier versions of this gate were wrong, and the second was found by
// testing it against the deployed proxy:
//
//  1. "Any private or CGNAT source is trusted." The Caddy proxy on aerostat02 IS
//     on the tailnet, so every proxied request carried a Tailscale source and
//     passed. A public request to /metrics returned 200 with record counts.
//  2. "Loopback only." Prometheus runs in a container on a bridge network, so it
//     cannot reach this process's loopback at all; scraping would break.
//
// Source-address gating cannot work here: the set of addresses that may scrape
// and the set that may proxy are the same set. So the endpoint takes a secret.
//
// The token is read from OUTPOST_STORAGE_METRICS_TOKEN. When it is unset the
// endpoint is disabled entirely rather than falling open — an operator who has
// not configured a token should lose metrics, not lose the guarantee.
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if !s.metricsAuthorized(r) {
		// Same shape as any other unknown route, so probing /metrics from outside
		// learns nothing about whether it exists.
		writeJSON(w, http.StatusNotFound, errorBody{Error: "not_found"})
		return
	}

	// Record counts are operator data. Under the blind rule they must not be
	// exposed anywhere a giver could reach, which is why this endpoint requires a
	// credential and returns 404 without one.
	byNamespace := map[string]int{}
	if s.store != nil {
		namespaces, err := s.store.Namespaces(r.Context())
		if err == nil {
			for _, ns := range namespaces {
				if n, err := s.store.CountRecords(r.Context(), ns.Name); err == nil {
					byNamespace[ns.Name] = n
				}
			}
		}
	}

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(s.metrics.render(byNamespace)))
}

// metricsAuthorized reports whether this request may read /metrics.
//
// The token may arrive as `Authorization: Bearer <token>` or as `?token=<token>`,
// because Prometheus's static_configs offers no header field without a separate
// scrape config stanza — but the query form puts the secret in a URL, where it
// lands in proxy access logs. The header is preferred and documented first.
func (s *Server) metricsAuthorized(r *http.Request) bool {
	expected := s.cfg.MetricsToken
	if expected == "" {
		// No token configured: the endpoint is closed. Failing open here would
		// silently restore the public leak this replaced.
		return false
	}

	presented := bearerToken(r)
	if presented == "" {
		presented = r.URL.Query().Get("token")
	}
	if presented == "" {
		return false
	}
	return identity.Equal(presented, expected)
}
