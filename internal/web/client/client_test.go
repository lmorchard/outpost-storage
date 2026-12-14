package client

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestShimIsEmbedded(t *testing.T) {
	body := string(Shim())
	if body == "" {
		t.Fatal("embedded shim is empty")
	}
	// A syntactically broken script fails silently in the browser, which is the
	// worst possible failure mode for this file. Cheap structural checks.
	for _, want := range []string{
		"(function () {",
		"MutationObserver",
		"outpost_storage_token",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("shim is missing %q", want)
		}
	}
	// Balanced braces is a crude but effective guard against a truncated embed.
	if strings.Count(body, "{") != strings.Count(body, "}") {
		t.Errorf("unbalanced braces: %d open, %d close",
			strings.Count(body, "{"), strings.Count(body, "}"))
	}
}

// The shim must never carry configuration. If the origin were baked in per
// deployment, or the operator's identity appeared anywhere, that would be visible
// to anyone reading the file.
func TestShimCarriesNoOperatorIdentity(t *testing.T) {
	body := strings.ToLower(string(Shim()))
	for _, leak := range []string{"les orchard", "lmorchard@", "lmo@"} {
		if strings.Contains(body, leak) {
			t.Errorf("shim mentions the operator: %q", leak)
		}
	}
}

// The anonymous path is the one that matters most: with no token, the script must
// return before issuing any request. Checked structurally, since the actual
// behaviour needs a browser.
func TestShimReturnsEarlyWithoutToken(t *testing.T) {
	body := string(Shim())

	tokenRead := strings.Index(body, "state.token = adoptFragmentToken() || readToken();")
	if tokenRead < 0 {
		t.Fatal("shim does not read the token at boot")
	}
	earlyReturn := strings.Index(body[tokenRead:], "if (!state.token) return;")
	if earlyReturn < 0 {
		t.Fatal("shim has no early return for the no-token case")
	}
	// The early return must come before the /api/me probe, or an anonymous
	// visitor would announce themselves.
	probe := strings.Index(body, `api("/api/me")`)
	if probe < 0 {
		t.Fatal("shim does not probe /api/me")
	}
	if probe < tokenRead+earlyReturn {
		t.Error("shim calls /api/me before checking for a token")
	}
}

func TestHandleServesJavaScript(t *testing.T) {
	rec := httptest.NewRecorder()
	Handle()(rec, httptest.NewRequest(http.MethodGet, "/client/shim.js", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); !strings.Contains(got, "javascript") {
		t.Errorf("Content-Type = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); !strings.Contains(got, "max-age=") {
		t.Errorf("Cache-Control = %q, want a bounded max-age", got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q", got)
	}
	if rec.Body.Len() == 0 {
		t.Error("empty body")
	}
}

// Range requests go through http.ServeContent, so a conditional or partial fetch
// must not corrupt the script.
func TestHandleSupportsConditionalRequests(t *testing.T) {
	handler := Handle()

	first := httptest.NewRecorder()
	handler(first, httptest.NewRequest(http.MethodGet, "/client/shim.js", nil))

	req := httptest.NewRequest(http.MethodGet, "/client/shim.js", nil)
	req.Header.Set("If-None-Match", first.Header().Get("Etag"))
	second := httptest.NewRecorder()
	handler(second, req)

	// Either 200 (no ETag) or 304 (matched). Both are correct; a 500 is not.
	if second.Code != http.StatusOK && second.Code != http.StatusNotModified {
		t.Errorf("conditional request returned %d", second.Code)
	}
}
