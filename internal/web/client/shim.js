/* outpost-storage claim overlay for wishlist.lmorchard.com
 *
 * Behaviour contract, in order of importance:
 *
 *   1. No token in localStorage  ->  return immediately. Zero network requests.
 *      Anonymous means anonymous; the operator browsing his own site is
 *      indistinguishable from any visitor, by construction.
 *
 *   2. Any failure leaves the page exactly as it was. The wishlist must never
 *      look broken because this service is down.
 *
 *   3. Claim state is read from the server's projection, never derived locally.
 *      This script knows nothing about who may see what.
 *
 * The wishlist is a client-rendered data explorer: every filter, sort and page
 * change replaces the container's contents. So decoration runs on a debounced
 * MutationObserver rather than once at load.
 */
(function () {
  "use strict";

  var TOKEN_KEY = "outpost_storage_token";
  // The fragment key the invite exchange uses to hand a token across origins.
  var FRAGMENT_KEY = "outpost_storage_token";
  var DEFAULT_ORIGIN = "https://outpost-storage.lmorchard.com";
  var CACHE_TTL_MS = 60000;
  var DEBOUNCE_MS = 150;
  var CONTROL_CLASS = "os-claim";

  // --- origin ---------------------------------------------------------------
  // The shim carries no configuration. The only way to point it elsewhere is an
  // explicit ?storage= on the page, which is how the demo namespace is tested
  // without touching production.
  function resolveOrigin() {
    try {
      var value = new URLSearchParams(window.location.search).get("storage");
      if (value) return value.replace(/\/+$/, "");
    } catch (e) {
      /* URLSearchParams is universally available; ignore and use the default */
    }
    return DEFAULT_ORIGIN;
  }

  // --- token ----------------------------------------------------------------
  // localStorage throws in some privacy modes; a thrown read must be treated as
  // "no token", not as an error worth surfacing.
  function readToken() {
    try {
      return window.localStorage.getItem(TOKEN_KEY);
    } catch (e) {
      return null;
    }
  }

  function writeToken(value) {
    try {
      window.localStorage.setItem(TOKEN_KEY, value);
      return true;
    } catch (e) {
      return false;
    }
  }

  // adoptFragmentToken picks up a token handed over by the invite exchange.
  //
  // The exchange runs on outpost-storage.lmorchard.com, but localStorage is
  // per-origin, so it cannot write this site's storage. It redirects here with
  // the token in the URL *fragment*, which browsers never send to any server —
  // not in the request, not in a Referer, not in an access log.
  //
  // The fragment is consumed once and stripped immediately, so the token does
  // not linger in the address bar, in history, or in anything the user might
  // copy or screenshot.
  function adoptFragmentToken() {
    var hash = window.location.hash || "";
    if (hash.indexOf("#" + FRAGMENT_KEY + "=") !== 0) return null;

    var raw = hash.slice(("#" + FRAGMENT_KEY + "=").length);
    var token;
    try {
      token = decodeURIComponent(raw);
    } catch (e) {
      return null;
    }
    if (!token) return null;

    writeToken(token);

    // Strip it from the URL. replaceState keeps the page from re-running with
    // the token still present on a reload or a back-navigation.
    try {
      window.history.replaceState(null, "", window.location.pathname + window.location.search);
    } catch (e) {
      /* older browsers; the token is already stored */
    }
    return token;
  }

  function forgetToken() {
    try {
      window.localStorage.removeItem(TOKEN_KEY);
    } catch (e) {
      /* nothing to do */
    }
  }

  // --- api ------------------------------------------------------------------
  function api(path, init) {
    var opts = init || {};
    opts.headers = opts.headers || {};
    opts.headers.Authorization = "Bearer " + state.token;
    if (opts.body) opts.headers["Content-Type"] = "application/json";
    return fetch(state.origin + path, opts).then(function (res) {
      if (res.status === 401) {
        // The credential is dead: revoked invite, revoked token, or a wiped
        // backend. Forget it and go quiet rather than nagging on every page.
        forgetToken();
        return null;
      }
      if (!res.ok) {
        // Surface the status rather than collapsing every failure to null. The
        // write path has to tell "someone else claimed this" (409) apart from
        // "the network died", because the two need different words on screen.
        var err = new Error("http " + res.status);
        err.status = res.status;
        // The body carries a machine-readable code ("already_claimed" vs
        // "stale_write"), which is a more specific answer than the status alone.
        return res.json().then(
          function (b) { err.code = b && b.error; throw err; },
          function () { throw err; }
        );
      }
      return res.json();
    });
  }

  // --- state ----------------------------------------------------------------
  var state = {
    origin: resolveOrigin(),
    token: null,
    namespace: null,
    /** item_id -> {claimed: bool, mine: bool, at: ms} */
    claims: Object.create(null),
    /** item_id -> plaintext, for the ids currently requested */
    inflight: null,
    decorating: false,
    timer: null,
  };

  // --- item id resolution ---------------------------------------------------
  // Primary path is a `data-item-id` attribute, once the explorer's templates
  // emit one. Until then, the page's own `#wishlist-data` block already carries
  // {id, url} for every item, so an exact href lookup recovers the id with no
  // hashing and no SSG change.
  function buildIdMap() {
    var map = Object.create(null);
    var el = document.getElementById("wishlist-data");
    if (!el) return map;
    var items;
    try {
      items = JSON.parse(el.textContent);
    } catch (e) {
      return map;
    }
    if (!Array.isArray(items)) return map;
    for (var i = 0; i < items.length; i++) {
      var it = items[i];
      if (it && it.url && it.id) map[it.url] = it.id;
    }
    return map;
  }

  function itemIdFor(row, idMap) {
    if (row.dataset && row.dataset.itemId) return row.dataset.itemId;
    var anchor = row.querySelector("a.item-title-link, .card-title > a");
    if (!anchor) return null;
    // getAttribute, never .href: the property normalizes to an absolute URL,
    // and normalization is exactly what the identity contract forbids.
    //
    // This is also why the lookup works at all. The href is HTML-escaped in the
    // page source (`&amp;` for `&`), but getAttribute returns the *unescaped*
    // value, which is what the JSON block's `url` field holds. Verified against
    // the live site: 103/103 rows match this way, and only 96/103 would match if
    // the escaped source form were used — seven rows would silently get no
    // claim control, and silence is indistinguishable from "nothing claimed".
    var href = anchor.getAttribute("href");
    if (!href) return null;
    if (idMap[href]) return idMap[href];
    // Defensive: a generator that double-escapes would leave `&amp;` in the
    // attribute. Unescaping once more costs nothing and rescues the row rather
    // than dropping it.
    var decoded = decodeEntities(href);
    return decoded !== href && idMap[decoded] ? idMap[decoded] : null;
  }

  // decodeEntities resolves the five XML entities plus numeric references. Only
  // used as the defensive second attempt above.
  function decodeEntities(s) {
    return s.replace(/&(?:amp|lt|gt|quot|#39|#(\d+));/g, function (m, code) {
      if (code) {
        var n = parseInt(code, 10);
        return isNaN(n) ? m : String.fromCharCode(n);
      }
      switch (m) {
        case "&amp;":
          return "&";
        case "&lt;":
          return "<";
        case "&gt;":
          return ">";
        case "&quot;":
          return '"';
        case "&#39;":
          return "'";
        default:
          return m;
      }
    });
  }

  // --- decoration -----------------------------------------------------------
  function visibleRows() {
    var root = document.getElementById("wishlist-app");
    if (!root) return [];
    // Table view renders <tr>; grid view renders <article class="card">.
    return root.querySelectorAll("tr, article.card");
  }

  function mountPointFor(row) {
    if (row.tagName === "TR") {
      return row.querySelector("td.col-title") || row.lastElementChild;
    }
    return row.querySelector(".grid-card-body") || row;
  }

  function controlFor(row) {
    var point = mountPointFor(row);
    if (!point) return null;
    if (row.__osControl && point.contains(row.__osControl)) return row.__osControl;

    var el = document.createElement("span");
    el.className = CONTROL_CLASS;
    point.appendChild(el);
    row.__osControl = el;
    return el;
  }

  function paint(rows) {
    state.decorating = true;
    try {
      for (var i = 0; i < rows.length; i++) {
        var pair = rows[i];
        var control = controlFor(pair.row);
        if (!control) continue;
        renderControl(control, pair);
      }
    } finally {
      // Release on the next tick so the mutations this pass caused are
      // delivered while the flag is still set, and do not re-trigger us.
      setTimeout(function () {
        state.decorating = false;
      }, 0);
    }
  }

  function renderControl(control, pair) {
    var claim = state.claims[pair.id] || { claimed: false, mine: false };

    control.textContent = "";
    if (claim.mine) {
      control.appendChild(button("Yours \u00b7 release", "release", pair.id));
      control.className = CONTROL_CLASS + " os-mine";
    } else if (claim.claimed) {
      // Deliberately no attribution. Who holds it is not the reader's business;
      // only that it is taken.
      control.appendChild(button("Claimed", null, null));
      control.className = CONTROL_CLASS + " os-taken";
    } else {
      control.appendChild(button("Claim this", "claim", pair.id));
      control.className = CONTROL_CLASS;
    }
  }

  function button(label, action, itemId) {
    var el = document.createElement("button");
    el.type = "button";
    el.className = "os-btn";
    el.textContent = label;
    if (!action) {
      el.disabled = true;
      return el;
    }
    el.addEventListener("click", function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      submit(el, action, itemId);
    });
    return el;
  }

  function submit(el, action, itemId) {
    var previous = el.textContent;
    el.disabled = true;
    el.textContent = "\u2026";
    setNote(el, "");

    var path = "/api/n/" + encodeURIComponent(state.namespace) + "/records/" + encodeURIComponent(itemId);

    // Fail the write when the state moved under us.
    //
    // Without this, a tab holding a 60-second-old "unclaimed" view sends a
    // blind PUT. The server refuses it (exclusivity holds), but the client had
    // already told the user the button was available -- so the click looks like
    // it worked and then silently becomes "Claimed". Sending the timestamp of
    // the read we based the decision on lets the server answer "you were
    // looking at stale state" instead, and lets us say so.
    var known = state.claims[itemId];
    var body = { value: {} };
    if (action === "claim" && known && known.at) {
      body.if_unmodified_since = new Date(known.at).toISOString();
    }

    var init =
      action === "claim"
        ? { method: "PUT", body: JSON.stringify(body) }
        : { method: "DELETE" };

    api(path, init)
      .then(function () {
        state.claims[itemId] = {
          claimed: action === "claim",
          mine: action === "claim",
          at: Date.now(),
        };
        decorate();
      })
      .catch(function (err) {
        var status = err && err.status;
        // Whatever happened, our cached view is no longer trustworthy.
        delete state.claims[itemId];

        if (status === 409) {
          // Two different 409s, and they mean different things to the person
          // reading them.
          var code = err && err.code;
          return refresh([itemId]).then(function () {
            decorate();
            var now = state.claims[itemId] || {};
            if (code === "stale_write") {
              setNote(el, "This changed while you were looking at it.");
            } else if (now.mine) {
              setNote(el, "You already had this on another device.");
            } else {
              setNote(el, "Someone else claimed this first.");
            }
          });
        }

        // A failed write must not look like a successful one.
        el.disabled = false;
        el.textContent = previous;
        el.className = "os-btn os-error";
        setNote(el, status ? "That did not go through." : "Could not reach the server.");
      });
  }

  // setNote writes a short explanation next to a control. Used for conflicts,
  // which are otherwise invisible: the row simply changes under the user's
  // cursor and looks like a glitch rather than an answer.
  function setNote(el, text) {
    var control = el && el.parentNode;
    if (!control) return;
    var note = control.querySelector ? control.querySelector(".os-note") : null;
    if (!text) {
      if (note) note.parentNode.removeChild(note);
      return;
    }
    if (!note) {
      note = document.createElement("span");
      note.className = "os-note";
      control.appendChild(note);
    }
    note.textContent = text;
  }

  // --- claim cache ----------------------------------------------------------
  function stale(entry) {
    return !entry || Date.now() - entry.at > CACHE_TTL_MS;
  }

  // refresh asks the server about specific item ids, skipping any whose cached
  // state is still fresh, and resolves when the cache is up to date.
  function refresh(itemIds) {
    var wanted = [];
    var seen = Object.create(null);
    for (var i = 0; i < itemIds.length; i++) {
      var id = itemIds[i];
      if (!id || seen[id]) continue;
      seen[id] = true;
      if (stale(state.claims[id])) wanted.push(id);
    }
    if (!wanted.length) return Promise.resolve();

    return api("/api/n/" + encodeURIComponent(state.namespace) + "/records/query", {
      method: "POST",
      body: JSON.stringify({ item_ids: wanted }),
    })
      .then(function (res) {
        var found = Object.create(null);
        if (res && Array.isArray(res.items)) {
          for (var j = 0; j < res.items.length; j++) {
            var item = res.items[j];
            if (!item || !item.item_id) continue;
            found[item.item_id] = { claimed: true, mine: !!item.mine, at: Date.now() };
          }
        }
        // Anything asked about but not returned is unclaimed.
        for (var k = 0; k < wanted.length; k++) {
          if (!found[wanted[k]]) {
            state.claims[wanted[k]] = { claimed: false, mine: false, at: Date.now() };
          } else {
            state.claims[wanted[k]] = found[wanted[k]];
          }
        }
      })
      .catch(function () {
        // Leave the cache alone; the next pass retries.
      });
  }

  // --- decorate pass --------------------------------------------------------
  function decorate() {
    if (state.decorating) return;

    var idMap = buildIdMap();
    var nodes = visibleRows();
    if (!nodes.length) return;

    var pairs = [];
    var ids = [];
    for (var i = 0; i < nodes.length; i++) {
      var id = itemIdFor(nodes[i], idMap);
      if (!id) continue;
      pairs.push({ row: nodes[i], id: id });
      ids.push(id);
    }
    if (!pairs.length) return;

    refresh(ids).then(function () {
      paint(pairs);
    });
  }

  function schedule() {
    if (state.decorating) return;
    if (state.timer) clearTimeout(state.timer);
    state.timer = setTimeout(function () {
      state.timer = null;
      decorate();
    }, DEBOUNCE_MS);
  }

  // --- signed-in indicator --------------------------------------------------
  // Shows who is signed in, in the site header.
  //
  // Rendered for EVERY authenticated viewer, including one who is blind to the
  // namespace. Knowing you are signed in is not a disclosure -- it says nothing
  // about records -- and its absence is genuinely confusing: the operator spent
  // a debugging session unable to tell "not signed in" from "signed in but
  // seeing nothing", which are opposite problems with opposite fixes.
  function renderWho(me) {
    if (document.getElementById("os-who")) return;

    var nav = document.querySelector("nav.site-nav") || document.querySelector("header.site-header");
    if (!nav) return;

    var wrap = document.createElement("span");
    wrap.id = "os-who";
    wrap.className = "os-who";

    var dot = document.createElement("span");
    dot.className = "os-dot";
    dot.setAttribute("aria-hidden", "true");

    var label = document.createElement("span");
    label.appendChild(document.createTextNode("Claiming as "));
    var name = document.createElement("strong");
    name.textContent = (me.member && me.member.display_name) || "you";
    label.appendChild(name);

    // A blind viewer is signed in but sees no records. Saying so prevents the
    // "nothing happened" reading, without hinting at what exists.
    if (me.can_read === false) {
      var note = document.createElement("span");
      note.textContent = " \u00b7 no claim view";
      note.title = "This account is not shown claim status on this list.";
      label.appendChild(note);
    }

    var out = document.createElement("button");
    out.type = "button";
    out.className = "os-out";
    out.textContent = "Sign out";
    out.title = "Forget this device's sign-in";
    out.addEventListener("click", function () {
      forgetToken();
      // Reload rather than unwinding the page by hand: the cleanest way to put
      // the site back into its anonymous state is to let it render fresh.
      window.location.reload();
    });

    wrap.appendChild(dot);
    wrap.appendChild(label);
    wrap.appendChild(out);
    nav.appendChild(wrap);
  }

  // --- styles ---------------------------------------------------------------
  function installStyles() {
    if (document.getElementById("os-claim-style")) return;
    var style = document.createElement("style");
    style.id = "os-claim-style";
    style.textContent = [
      ".os-claim{display:inline-flex;align-items:center;gap:.4em;margin-left:.5em;vertical-align:middle}",
      ".os-btn{font:inherit;font-size:.78em;line-height:1.4;padding:.22em .6em;border-radius:.3em;",
      "border:1px solid currentColor;background:transparent;color:inherit;cursor:pointer;opacity:.85}",
      ".os-btn:hover:not(:disabled){opacity:1;background:rgba(127,127,127,.15)}",
      ".os-btn:disabled{cursor:default;opacity:.5;border-style:dashed}",
      ".os-claim.os-mine .os-btn{opacity:.95}",
      ".os-claim.os-taken .os-btn{font-style:italic}",
      ".os-btn.os-error{border-color:#dc2626;color:#dc2626}",
      // Conflict explanation. Small, muted, and adjacent to the control it
      // describes -- a toast would be missed and a dialog would be rude.
      ".os-note{font-family:var(--font-mono,monospace);font-size:11px;",
      "color:var(--hue-amber,#ffb86c);margin-left:.35em;white-space:nowrap}",
      // Signed-in indicator. Deliberately quiet: it is orientation, not
      // chrome. Matches the site's mono nav type rather than shouting.
      ".os-who{display:inline-flex;align-items:center;gap:.4em;",
      "font-family:var(--font-mono,monospace);font-size:12.5px;",
      "color:var(--theme-text-muted);opacity:.9}",
      ".os-who strong{font-weight:600;color:var(--theme-text)}",
      ".os-who .os-dot{width:6px;height:6px;border-radius:50%;",
      "background:var(--hue-lime,#50fa7b);flex-shrink:0}",
      ".os-who .os-out{font:inherit;font-size:11px;padding:0 .4em;",
      "border:1px solid var(--theme-border);border-radius:.25em;",
      "background:transparent;color:var(--theme-text-muted);cursor:pointer}",
      ".os-who .os-out:hover{color:var(--theme-text);border-color:var(--theme-text-muted)}",
    ].join("");
    document.head.appendChild(style);
  }

  // --- boot -----------------------------------------------------------------
  function boot() {
    // Adopt a token handed over by the invite exchange first, so the very first
    // page load after signing in is already authenticated.
    state.token = adoptFragmentToken() || readToken();
    // The whole point of the no-token path: no request, no observer, no work.
    if (!state.token) return;

    api("/api/me")
      .then(function (me) {
        if (!me || !me.namespace) return;
        state.namespace = me.namespace;
        installStyles();
        // Before the blindness check: identity is shown to every signed-in
        // viewer, because "I am signed in" is not a disclosure and its absence
        // is the most confusing possible state.
        renderWho(me);
        if (me.can_read === false) {
          // This viewer is blind to the namespace. Show no claim controls and
          // issue no query, rather than an empty list which would imply the
          // namespace has no contents.
          return;
        }
        decorate();
        var root = document.getElementById("wishlist-app");
        if (root && window.MutationObserver) {
          // Re-render is the normal case here, not the exception: every
          // keystroke in the search box replaces the container's children.
          new MutationObserver(schedule).observe(root, {
            childList: true,
            subtree: true,
          });
        }


      })
      .catch(function () {
        /* stay silent; the page is fine without us */
      });

    // Revalidate when the tab becomes visible again, and register this
    // unconditionally rather than inside the auth callback: the cached view can
    // go stale for any viewer, and a listener that only exists on the success
    // path is a bug waiting to happen.
    //
    // This is the reported bug's actual shape -- claim something in one tab,
    // switch to a tab that has been sitting open, and its 60-second cache still
    // says "unclaimed". Coming back to a tab is precisely the moment a view has
    // most likely gone stale.
    document.addEventListener("visibilitychange", function () {
      if (document.visibilityState !== "visible") return;
      if (!state.namespace) return; // never authenticated; nothing cached
      state.claims = Object.create(null);
      decorate();
    });
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", boot);
  } else {
    boot();
  }
})();
