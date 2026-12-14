package server

// Prometheus metrics, hand-rolled in the text exposition format.
//
// A client library would be more capable than this service needs: the whole
// surface is a few counters and a gauge, and pulling in a dependency to emit
// thirty lines of text would mean a vendored module that has to be kept current
// for no benefit. The format is stable and simple enough to write directly.

import (
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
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
// Reachable only from a private or loopback source. Prometheus scrapes it from
// `myriad-docker` over Tailscale (100.64.0.0/10), which the check allows, but a
// request arriving from the public internet through the Caddy site does not —
// so a misconfigured proxy cannot publish the service's internals.
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if !isPrivateSource(r.RemoteAddr) {
		// Same shape as any other unknown route, so probing /metrics from outside
		// learns nothing about whether it exists.
		writeJSON(w, http.StatusNotFound, errorBody{Error: "not_found"})
		return
	}

	// Record counts are operator data. Under the blind rule they must not be
	// exposed anywhere a giver could reach, and this endpoint is private-only for
	// that reason as much as for hygiene.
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

// isPrivateSource reports whether addr comes from loopback or a private range,
// including the CGNAT block Tailscale uses.
func isPrivateSource(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() {
		return true
	}
	// Tailscale hands out addresses in 100.64.0.0/10, which Go's IsPrivate does
	// not cover because it is CGNAT rather than RFC1918.
	if ip4 := ip.To4(); ip4 != nil && ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
		return true
	}
	return false
}
