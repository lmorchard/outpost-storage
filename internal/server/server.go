// Package server assembles the HTTP surface.
//
// Dependencies arrive through Options rather than package-level state, so tests
// build a server against a temp database without touching the process
// environment or globals.
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/lmorchard/outpost-storage/internal/auth"
	"github.com/lmorchard/outpost-storage/internal/config"
	"github.com/lmorchard/outpost-storage/internal/identity"
	"github.com/lmorchard/outpost-storage/internal/store"
	"github.com/lmorchard/outpost-storage/internal/web/client"
)

// Options are the server's dependencies.
type Options struct {
	Config        *config.Config
	Store         *store.Store
	Blinder       *identity.Blinder
	Version       string
	SchemaVersion int
	// Auth overrides the constructed auth service. Tests use this to inject a
	// clock or a limiter; production leaves it nil.
	Auth *auth.Service
	// Logger overrides the default logger. Tests pass a discard logger so
	// handler tests do not spray output.
	Logger *slog.Logger
}

// Server holds the assembled dependencies and the mux.
type Server struct {
	cfg     *config.Config
	store   *store.Store
	blinder *identity.Blinder
	auth    *auth.Service
	log     *slog.Logger
	metrics *metrics

	version       string
	schemaVersion int

	// startedAt anchors uptime reporting.
	startedAt time.Time

	// allowedOrigins is a set built from cfg.Origins for constant-ish lookup.
	allowedOrigins map[string]bool
}

// New validates options and assembles a Server.
func New(opts Options) (*Server, error) {
	if opts.Config == nil {
		return nil, fmt.Errorf("server: Config is required")
	}
	if opts.Store == nil {
		return nil, fmt.Errorf("server: Store is required")
	}
	if opts.Blinder == nil {
		return nil, fmt.Errorf("server: Blinder is required")
	}

	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
			Level: parseLevel(opts.Config.LogLevel),
		}))
	}

	origins := make(map[string]bool, len(opts.Config.Origins))
	for _, o := range opts.Config.Origins {
		origins[o] = true
	}

	// The auth service is constructed here rather than passed in, so every
	// caller gets one wired to the same store and blinder by default.
	authSvc := opts.Auth
	if authSvc == nil {
		var err error
		authSvc, err = auth.New(auth.Options{
			Store:   opts.Store,
			Blinder: opts.Blinder,
		})
		if err != nil {
			return nil, fmt.Errorf("server: building auth service: %w", err)
		}
	}

	return &Server{
		cfg:            opts.Config,
		store:          opts.Store,
		blinder:        opts.Blinder,
		auth:           authSvc,
		log:            logger,
		metrics:        newMetrics(),
		version:        opts.Version,
		schemaVersion:  opts.SchemaVersion,
		startedAt:      time.Now(),
		allowedOrigins: origins,
	}, nil
}

func parseLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// Handler returns the root handler: the mux wrapped in access logging and CORS.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /version", s.handleVersion)
	// Private-only; see handleMetrics for why the source is checked rather than
	// relying on the proxy to not expose it.
	mux.HandleFunc("GET /metrics", s.handleMetrics)

	// Invite redemption. The GET consumes nothing; only the POST mutates.
	mux.HandleFunc("GET /i/{secret}", s.handleInviteLanding)
	mux.HandleFunc("POST /i/{secret}/exchange", s.handleInviteExchange)

	// Authenticated identity.
	mux.HandleFunc("GET /api/me", s.handleMe)

	// The browser shim, served from the same origin as the API so an outpost
	// references one URL and gets a script that already knows where to call.
	mux.HandleFunc("GET /client/shim.js", client.Handle())

	// Records. A batched POST query rather than a GET list: the client sends the
	// item IDs it already has, because the server cannot enumerate them — they are
	// stored as blinds.
	mux.HandleFunc("POST /api/n/{ns}/records/query", s.handleQueryRecords)
	mux.HandleFunc("PUT /api/n/{ns}/records/{item_id}", s.handlePutRecord)
	mux.HandleFunc("DELETE /api/n/{ns}/records/{item_id}", s.handleDeleteRecord)

	// Anything not explicitly routed is a 404 with the same fixed body shape the
	// API uses, so a caller cannot distinguish "no such route" from "no such
	// namespace" by response body.
	mux.HandleFunc("/", s.handleNotFound)

	return s.withAccessLog(s.withCORS(mux))
}

// --- middleware -------------------------------------------------------------

// statusRecorder captures the status code for the access log.
type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += n
	return n, err
}

// withAccessLog logs one line per request.
//
// It deliberately never logs a request path that could contain a secret. Invite
// paths carry the credential in the URL, so those are logged by route pattern
// only; see redactPath.
func (s *Server) withAccessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}

		next.ServeHTTP(rec, r)

		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		if s.metrics != nil {
			s.metrics.observeRequest(r.Method, status)
		}
		s.log.LogAttrs(r.Context(), slog.LevelInfo, "http",
			slog.String("method", r.Method),
			slog.String("path", redactPath(r.URL.Path)),
			slog.Int("status", status),
			slog.Int("bytes", rec.bytes),
			slog.Duration("dur", time.Since(start)),
		)
	})
}

// withCORS answers preflight and adds the allowed-origin header for known
// origins only. An unknown origin gets no header, which the browser treats as a
// refusal without the server having to say why.
func (s *Server) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && s.allowedOrigins[origin] {
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Vary", "Origin")
			h.Set("Access-Control-Allow-Methods", "GET, PUT, DELETE, OPTIONS")
			h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			h.Set("Access-Control-Max-Age", "600")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// redactPath replaces an invite secret in a path with a marker.
//
// The secret is the credential. A log line containing it is a credential in a
// log file, and logs outlive the decision to keep them.
func redactPath(p string) string {
	const prefix = "/i/"
	if strings.HasPrefix(p, prefix) {
		rest := strings.TrimPrefix(p, prefix)
		if rest == "" {
			return p
		}
		segment, tail, hasTail := strings.Cut(rest, "/")
		if segment == "" {
			return p
		}
		if hasTail {
			return prefix + "<redacted>/" + tail
		}
		return prefix + "<redacted>"
	}
	return p
}

// --- handlers ---------------------------------------------------------------

// healthResponse is the /healthz body. It reports only what an unauthenticated
// caller may know: the service is up, the schema is where it should be.
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	if err := s.store.Ping(ctx); err != nil {
		// A database failure is reported as unhealthy rather than as a 500 with
		// detail: the probe only needs to know whether to page someone.
		s.log.ErrorContext(ctx, "health: database ping failed", slog.Any("err", err))
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "db_unavailable"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"version":        s.version,
		"schema_version": s.schemaVersion,
		"uptime_seconds": int(time.Since(s.startedAt).Seconds()),
	})
}

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"version":        s.version,
		"schema_version": s.schemaVersion,
	})
}

// errorBody is the fixed error envelope. Every error path returns exactly this
// shape with a code from a small vocabulary: no prose, no counts, no echo of the
// request.
type errorBody struct {
	Error string `json:"error"`
}

func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotFound, errorBody{Error: "not_found"})
}

// writeJSON writes v as JSON with the given status.
func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		// Marshalling our own response types should never fail. If it does,
		// say nothing about why.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"internal"}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	// Every API response is per-viewer and must never be stored by a shared
	// cache; a cached claim list is the entire spoiler.
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(append(body, '\n'))
}
