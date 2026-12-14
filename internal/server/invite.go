package server

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"

	"github.com/lmorchard/outpost-storage/internal/auth"
)

// landingPage is the smallest possible HTML the invite link can return.
//
// It is deliberately tiny and dependency-free: it renders on a phone in a
// messaging app's in-app browser, which is where these links actually get
// tapped. Every byte here is a byte that has to work on an unknown browser.
const landingPage = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Sign in</title>
<style>
  :root { color-scheme: light dark; }
  body {
    font-family: system-ui, -apple-system, "Segoe UI", sans-serif;
    max-width: 22rem; margin: 12vh auto; padding: 0 1.25rem;
    line-height: 1.55;
  }
  h1 { font-size: 1.1rem; margin: 0 0 .35rem; }
  p  { margin: 0 0 1rem; opacity: .75; font-size: .92rem; }
  label { display: block; font-size: .8rem; text-transform: uppercase;
          letter-spacing: .06em; opacity: .6; margin-bottom: .3rem; }
  input { width: 100%; padding: .6rem .7rem; font: inherit; box-sizing: border-box;
          border: 1px solid #8884; border-radius: .35rem; background: #8881; }
  button { margin-top: .9rem; width: 100%; padding: .7rem; font: inherit;
           font-weight: 600; border: 0; border-radius: .35rem;
           background: #6366f1; color: #fff; }
  button:disabled { opacity: .5; }
  .msg { margin-top: .9rem; font-size: .88rem; }
  .err { color: #dc2626; }
</style>
</head>
<body>
<h1>Hi %s</h1>
<p>Tap below to claim gifts from this page.</p>
<form id="f">
  %s
  <button type="submit" id="b">Continue</button>
</form>
<p class="msg" id="m"></p>
<script>
(function () {
  var form = document.getElementById('f');
  var btn  = document.getElementById('b');
  var msg  = document.getElementById('m');
  form.addEventListener('submit', function (e) {
    e.preventDefault();
    btn.disabled = true;
    var codeEl = document.getElementById('code');
    var body = codeEl ? { code: codeEl.value } : {};
    fetch(location.pathname.replace(/\/$/, '') + '/exchange', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
      credentials: 'omit'
    }).then(function (r) {
      if (!r.ok) { throw new Error('failed'); }
      return r.json();
    }).then(function (data) {
      // The token belongs in the *site's* localStorage, not this service's:
      // localStorage is per-origin, and this is outpost-storage.lmorchard.com
      // while the shim runs on e.g. wishlist.lmorchard.com. Storing it here
      // would leave the overlay unable to see it.
      //
      // The token travels in the URL *fragment*, which the browser never sends
      // to any server: not in the request, not in a Referer, not in an access
      // log. The shim reads it, stores it, and strips it from the address bar.
      if (data.site_redirect) {
        location.replace(data.site_redirect + '#outpost_storage_token=' + encodeURIComponent(data.token));
        return;
      }
      // No site configured: there is nowhere safe to hand the token off, so say
      // so rather than redirecting to a 404 or leaving it in this origin.
      form.style.display = 'none';
      msg.textContent = 'Signed in, but this link has no site configured. Ask for a fresh link.';
    }).catch(function () {
      btn.disabled = false;
      msg.className = 'msg err';
      msg.textContent = 'That did not work. Ask for a fresh link.';
    });
  });
})();
</script>
</body>
</html>
`

// handleInviteLanding serves GET /i/{secret}.
//
// It consumes nothing. Link unfurlers fetch URLs to build previews, and a
// self-consuming page would be burned before the human ever tapped it — which
// presents as a broken site rather than as a used link.
func (s *Server) handleInviteLanding(w http.ResponseWriter, r *http.Request) {
	secret := r.PathValue("secret")

	inv, err := s.auth.Lookup(r.Context(), secret)
	if err != nil {
		// Unknown, revoked, and malformed all render identically. Telling them
		// apart would let a guesser learn which links exist.
		s.renderInvalidLink(w)
		return
	}

	member, err := s.store.Member(r.Context(), inv.MemberID)
	if err != nil {
		s.log.ErrorContext(r.Context(), "invite landing: loading member", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	// The display name comes from the server, not the URL. A name carried in a
	// query string is the least private part of a link.
	codeField := ""
	if inv.CodeHash != "" {
		codeField = `<label for="code">Code word</label>` +
			`<input id="code" name="code" autocomplete="off" autocapitalize="none" spellcheck="false" required>`
	}

	page := strings.Replace(landingPage, "%s", escapeHTML(member.DisplayName), 1)
	page = strings.Replace(page, "%s", codeField, 1)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	// The link is a credential; keep it out of Referer headers downstream.
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(page))
}

func (s *Server) renderInvalidLink(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`<!DOCTYPE html><html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Link not valid</title></head>
<body style="font-family:system-ui,sans-serif;max-width:22rem;margin:12vh auto;padding:0 1.25rem;line-height:1.55">
<h1 style="font-size:1.1rem">This link is not valid</h1>
<p style="opacity:.75">Ask for a fresh one.</p>
</body></html>`))
}

// exchangeRequest is the POST body.
type exchangeRequest struct {
	Code string `json:"code"`
}

// exchangeResponse is what a successful redemption returns.
//
// The token is the credential. Everything else is what the client needs to
// render "signed in as X" without a second round trip.
type exchangeResponse struct {
	Token     string `json:"token"`
	Namespace string `json:"namespace"`
	Member    struct {
		DisplayName string `json:"display_name"`
	} `json:"member"`
	// SiteRedirect is the page the giver came for, where the shim will pick the
	// token out of the fragment. Empty when the namespace declares no site, in
	// which case the landing page shows a message instead of redirecting.
	SiteRedirect string `json:"site_redirect,omitempty"`
}

// handleInviteExchange serves POST /i/{secret}/exchange.
func (s *Server) handleInviteExchange(w http.ResponseWriter, r *http.Request) {
	secret := r.PathValue("secret")

	var req exchangeRequest
	// An empty body is legitimate: an invite with no code word takes no input.
	if r.ContentLength > 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			// A malformed body is not worth distinguishing from a bad code.
			writeJSON(w, http.StatusBadRequest, errorBody{Error: "bad_request"})
			return
		}
	}

	res, err := s.auth.Exchange(r.Context(), secret, req.Code, clientKey(r))
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrRateLimited):
			// The only distinguishable failure, because a client should back off
			// rather than retype a code word.
			s.metrics.observeExchangeFailure("rate_limited")
			w.Header().Set("Retry-After", "60")
			writeJSON(w, http.StatusTooManyRequests, errorBody{Error: "rate_limited"})
		case errors.Is(err, auth.ErrUnknownInvite),
			errors.Is(err, auth.ErrRevoked),
			errors.Is(err, auth.ErrWrongCode),
			errors.Is(err, auth.ErrMissingCode):
			// Identical response for all four. Any difference is an oracle.
			//
			// The metric records the *reason* but never the invite, so an operator
			// can see "someone is guessing" without accumulating the per-invite
			// success/failure trail the design refuses to keep.
			s.metrics.observeExchangeFailure(exchangeFailureReason(err))
			writeJSON(w, http.StatusNotFound, errorBody{Error: "invalid_link"})
		default:
			s.log.ErrorContext(r.Context(), "exchange failed", "err", err)
			s.metrics.observeExchangeFailure("internal")
			writeJSON(w, http.StatusInternalServerError, errorBody{Error: "internal"})
		}
		return
	}

	var out exchangeResponse
	out.Token = res.Token
	out.Namespace = res.Namespace.Name
	out.Member.DisplayName = res.Member.DisplayName
	// Where to send them. Previously this defaulted to "/", which on a service
	// host is a 404 -- the reported bug. Now it comes from the namespace, and is
	// empty when the operator never configured one.
	out.SiteRedirect = res.Namespace.SiteURL
	if next := r.URL.Query().Get("next"); next != "" {
		// An explicit ?next= overrides, but only when it is a relative path:
		// accepting an absolute URL here would make this an open redirect.
		if strings.HasPrefix(next, "/") && !strings.HasPrefix(next, "//") {
			out.SiteRedirect = next
		}
	}

	writeJSON(w, http.StatusOK, out)
}

// exchangeFailureReason maps an auth error to the closed vocabulary used as a
// metric label. A bounded set of reasons means the metric cannot grow without
// limit or carry per-invite detail.
func exchangeFailureReason(err error) string {
	switch {
	case errors.Is(err, auth.ErrUnknownInvite):
		return "unknown_invite"
	case errors.Is(err, auth.ErrRevoked):
		return "revoked"
	case errors.Is(err, auth.ErrWrongCode):
		return "wrong_code"
	case errors.Is(err, auth.ErrMissingCode):
		return "missing_code"
	case errors.Is(err, auth.ErrRateLimited):
		return "rate_limited"
	default:
		return "internal"
	}
}

// clientKey derives the rate-limit key for a request.
//
// It prefers the transport address. X-Forwarded-For is deliberately ignored: the
// service sits behind a proxy it controls, but honouring a client-supplied header
// would let an attacker cycle a rate-limit budget by inventing addresses.
func clientKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// bearerToken extracts a bearer token from the Authorization header.
func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) > len(prefix) && strings.EqualFold(h[:len(prefix)], prefix) {
		return strings.TrimSpace(h[len(prefix):])
	}
	return ""
}

// handleMe serves GET /api/me: who the bearer token belongs to.
func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	member, ns, ok := s.requireMember(w, r)
	if !ok {
		return
	}

	// The blind rule applies here too: a viewer in blind_to must not be told the
	// namespace exists in a form that implies they can read it. They get their own
	// identity and nothing about the namespace's contents.
	writeJSON(w, http.StatusOK, map[string]any{
		"member": map[string]any{
			"display_name": member.DisplayName,
		},
		"namespace": ns.Name,
		"can_read":  !ns.BlindedTo(member.ID, member.DisplayName),
		"exclusive": ns.Exclusive,
	})
}

// requireMember resolves the bearer token or writes the failure response.
//
// Every authenticated handler uses this, so "no token", "bad token", and
// "revoked token" are one response.
func (s *Server) requireMember(w http.ResponseWriter, r *http.Request) (member *memberIdentity, ns namespaceInfo, ok bool) {
	token := bearerToken(r)
	if token == "" {
		writeJSON(w, http.StatusUnauthorized, errorBody{Error: "unauthorized"})
		return nil, namespaceInfo{}, false
	}

	m, n, err := s.auth.ResolveToken(r.Context(), token)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, errorBody{Error: "unauthorized"})
		return nil, namespaceInfo{}, false
	}

	return &memberIdentity{ID: m.ID, DisplayName: m.DisplayName},
		namespaceInfo{
			Name:       n.Name,
			Preset:     n.Preset,
			SchemaJSON: n.SchemaJSON,
			BlindTo:    n.BlindTo,
			Exclusive:  n.Exclusive,
			SiteURL:    n.SiteURL,
		}, true
}

// memberIdentity is the subset of a member the API exposes.
type memberIdentity struct {
	ID          string
	DisplayName string
}

// namespaceInfo is the subset of a namespace the API exposes.
type namespaceInfo struct {
	Name       string
	Preset     string
	SchemaJSON string
	BlindTo    []string
	Exclusive  bool
	// SiteURL is the page this namespace's tokens are for, used as the
	// post-exchange destination.
	SiteURL string
}

// BlindedTo reports whether this viewer must not see the namespace's records.
//
// Matching accepts BOTH a member id and a display name, because the operator
// cannot always know a member id at the time they declare the namespace. The
// common case is `--blind les` on a namespace created *before* the operator's own
// invite exists — the operator does not log in at all, so there may never be a
// member row to reference by id.
//
// Display-name matching is safe here because the operator mints every invite: an
// invitee cannot choose their own name, so a name collision is an operator
// mistake rather than an attack. The comparison is case-insensitive and trimmed
// so `--blind Les` and a member named `les` still match.
func (n namespaceInfo) BlindedTo(memberID, displayName string) bool {
	for _, entry := range n.BlindTo {
		if entry == "" {
			continue
		}
		if entry == memberID {
			return true
		}
		if strings.EqualFold(strings.TrimSpace(entry), strings.TrimSpace(displayName)) {
			return true
		}
	}
	return false
}

// escapeHTML is a minimal escaper for the landing page. The only interpolated
// value is a display name the operator supplied, but escaping it keeps a typo
// from becoming markup.
func escapeHTML(s string) string {
	replacer := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
		"'", "&#39;",
	)
	return replacer.Replace(s)
}
