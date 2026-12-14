// Package client embeds the browser shim served to outpost pages.
//
// The shim is a single dependency-free script. It is embedded rather than copied
// into each generator so one deploy updates every outpost that references it, and
// so the served script always matches the API it speaks to.
package client

import (
	"bytes"
	_ "embed"
	"net/http"
	"time"
)

//go:embed shim.js
var shimJS []byte

// Shim returns the script body. Tests use it; the handler serves it.
func Shim() []byte { return shimJS }

// Handle serves the shim at a stable path.
func Handle() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		// Cacheable for a short window rather than forever: the shim and the API
		// it speaks to ship together, so a stale copy is a compatibility bug
		// waiting to happen. Five minutes spares repeat fetches within a browsing
		// session and lets a bad deploy age out without a cache purge.
		w.Header().Set("Cache-Control", "public, max-age=300")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		http.ServeContent(w, r, "shim.js", time.Time{}, bytes.NewReader(shimJS))
	}
}
