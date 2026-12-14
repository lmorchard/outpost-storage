# Implementation Plan — v0

Companion to [`SPEC.md`](SPEC.md). The spec states *what* and *why*; this pins
down the choices it leaves open and orders the work so each milestone is
independently verifiable.

**Target:** the gift-claim overlay on `wishlist.lmorchard.com` working end to end,
with `blind_to` enforced, and nothing else.

---

## 1. Scope

### v0 delivers

- One Go binary, one SQLite file, one container.
- Invite generation (operator CLI) and invite redemption (HTTP).
- Namespace declaration with schema, preset, `blind_to`, exclusivity.
- `GET`/`PUT`/`DELETE` on records with server-side projection.
- The claim namespace for the wishlist, with Les in `blind_to`.
- A `~2 KB` client shim that renders claim controls on the live wishlist page.
- Prometheus metrics and a health endpoint.

### v0 explicitly does not deliver

- **Passkeys.** Seam only (§13 of the spec).
- **Magic links / SMTP.**
- **The `collect` preset.** Declared in the enum, refused at namespace creation.
- **Client-side encryption.** Record values are plaintext in SQLite.
- **Any admin UI.** Namespaces and invites are CLI verbs.
- **A second consumer.** No shared module, no generalization beyond what §4 needs.

---

## 2. Repository layout

```
outpost-storage/
  cmd/outpost-storage/          # CLI entrypoint + subcommand dispatch
    main.go
    serve.go                    # `serve`
    namespace.go                # `namespace add|list|show`
    invite.go                   # `invite create|list|revoke`
    migrate.go                  # `migrate`
  internal/
    config/                     # 4-tier precedence resolver
    store/                      # SQLite open, migrations, queries
    schema/                     # JSON Schema compile + validate
    identity/                   # blind index, secret/token generation + hashing
    auth/                       # invite exchange, bearer middleware
    api/                        # HTTP handlers, projections, CORS
    server/                     # mux, middleware, graceful shutdown
  internal/web/client/          # the shim, embedded via go:embed
  docs/
    SPEC.md
    IMPLEMENTATION-v0.md
  Makefile
  Dockerfile
```

Flat and boring on purpose. No `pkg/`, no interface for a single implementation,
no `Service`/`Repository` split. One package per noun.

---

## 3. CLI

```
outpost-storage serve                      # HTTP server
outpost-storage migrate                    # apply schema migrations
outpost-storage namespace add   <name> --schema <file> --preset <preset> [--blind <member>]... [--exclusive]
outpost-storage namespace list
outpost-storage namespace show  <name>
outpost-storage invite create   <namespace> --label <text> [--name <display>] [--code <word>]
outpost-storage invite list     <namespace>
outpost-storage invite revoke   <invite-id>
```

**`invite create` prints the URL to stdout and nothing else**, so it can be
piped. It also prints the code word separately, on stderr, so that piping the URL
into a message does not accidentally include the word.

### Credentials and config

| Key | Env | Default |
|---|---|---|
| Listen address | `OUTPOST_STORAGE_ADDR` | `:8080` |
| Database path | `OUTPOST_STORAGE_DB` | `/data/outpost.db` |
| HMAC key (hex) | `OUTPOST_STORAGE_HMAC_KEY` | **required, no default** |
| Allowed origins | `OUTPOST_STORAGE_ORIGINS` | `https://wishlist.lmorchard.com` |
| Exchange rate limit | `OUTPOST_STORAGE_RATE` | `10/min per source` |

**`OUTPOST_STORAGE_HMAC_KEY` has no default and is not auto-generated into the
config.** The service refuses to start without it. An auto-generated key that
lands in a config file is the key that gets lost on a container rebuild, and
losing it is data loss (spec §7.3).

### Exit codes

`0` success · `1` runtime error · `2` usage error · `3` config error
(missing/invalid HMAC key) · `4` schema conflict (namespace exists).

---

## 4. Identity

### 4.1 Blind index

```go
func BlindIndex(key []byte, value string) string {
    mac := hmac.New(sha256.New, key)
    mac.Write([]byte(value))
    return hex.EncodeToString(mac.Sum(nil))
}
```

Applied to `item_id` and `member_id` on write, and to the client-supplied
`item_id` on read. **Never applied to a URL.** The service has no URL handling at
all; `item_id` is an opaque string that arrives from the browser.

### 4.2 Secrets and tokens

- Invite secret: 16 random bytes, `base64.RawURLEncoding` → 22 chars.
- Session token: 32 random bytes, same encoding → 43 chars.
- Both stored as `BlindIndex(key, value)`; comparison is a map lookup on the hash,
  never a string compare on plaintext.

### 4.3 Member IDs

`member_id` is 16 random bytes, hex-encoded. It is **not** derived from the
display name, so two relatives named "Dave" are distinct rows and a rename does
not orphan records.

---

## 5. Schema validation

- Compiled once per namespace at startup and cached; a schema that fails to
  compile is a **startup error**, not a request error.
- Validation via a JSON Schema draft-07 implementation. Pick one dependency,
  accept it, move on — hand-rolling is not worth it.
- On failure: `422` with a field-level message, and **the message must not echo
  the submitted value** (a schema violation is not a reason to log a delivery
  address).

---

## 6. Projections

One function, one place:

```go
func Project(ns Namespace, records []Record, viewer Member) []Record
```

Rules, in order:

1. `viewer.id` in `ns.blind_to` → return `nil`. Not an empty slice with a
   different shape; the same shape a stranger gets.
2. `preset == private-to-user` → only `record.member_hash == viewer.hash`.
3. `preset == group-hidden-from-owner` → all records, minus any member in
   `blind_to` (already handled by rule 1).
4. `preset == public-read` → all records.

Every handler calls `Project`. No handler builds a response from `store` directly.
That is the reviewable invariant: **grep for `store.` in `internal/api` and expect
to see it only above a `Project` call.**

---

## 7. HTTP surface

As specified in §9. Additional v0 constraints:

- `GET /api/n/{ns}/items` returns only the item IDs that have **any** record. For
  a blind viewer it is not "empty" — the endpoint returns `404` exactly as it does
  for an unknown namespace, so blindness is indistinguishable from non-existence.
- Every error body is `{"error": "<code>"}` with a fixed vocabulary. No prose, no
  counts, no echoes.
- `Cache-Control: no-store` on all `/api/*` responses. A claim list in a shared
  cache is the whole spoiler.

---

## 8. Client shim

`internal/web/client/shim.js`, embedded and served at `/client/shim.js`.

Behavior:

1. Read the token from `localStorage`. **Absent → return immediately.** Zero
   network calls.
2. `GET /api/me` → on failure, remove the token and return silently.
3. Read `#wishlist-data`, build `item_id → card element` from the JSON block and
   `data-`-free DOM traversal.
4. `GET /api/n/wishlist/records` → for each claimed item, mark its card and
   replace its control with "claimed by someone else" or "yours".
5. Attach a claim control to every unclaimed card.

Constraints:

- No framework, no build step, no dependency.
- **The shim contains no configuration.** The namespace name is the only constant,
  and it contains nothing about the operator.
- Failure of any request leaves the page exactly as it was. The wishlist must
  never look broken because this service is down.

### 8.1 Card → item ID mapping (revised in M1, re-confirmed 2026-12-13)

The wishlist is a **client-rendered data explorer**: `assets/wishlist.js` parses
`#wishlist-data`, then re-renders the container on every filter, sort, and page
change, 50 rows at a time.

**Item ID resolution has two paths, in priority order:**

1. **`data-item-id` on the row**, if the explorer's templates ever emit one.
2. **Fallback: an exact `href` lookup in `#wishlist-data`**, which already maps
   `url → id` for every item on the page.

Path 2 is live today and needs no SSG change. Verified against the deployed site
on 2026-12-13: 1606 items, each carrying both `id` and `url`.

Use `getAttribute("href")`, never the `a.href` property — the latter normalizes to
an absolute URL, and normalization is exactly what the identity contract forbids.

**Note on `data-item-id`:** `linkding-wishlist-ssg` PR #26 (issue #25) retired the
legacy store/tag/archive page tree and explicitly left `data-item-id` out of scope,
so path 2 remains the live path rather than a temporary bridge. That is fine; the
attribute would only simplify the shim, not enable it.

**Re-render is the real constraint.** Every keystroke in the search box replaces
the container's contents, so one-shot decoration is wiped. The shim re-decorates
via a **debounced `MutationObserver`** on `#wishlist-app` — decided, rather than an
explorer hook, because the observer needs no cooperation from code this project
does not own. The explorer can be rewritten without breaking the overlay, which
matters given it has already been rewritten once.

Guard against the observer's own writes: decoration sets a flag while it mutates,
so it does not re-trigger itself into a loop.

**Post-cleanup page inventory.** After PR #26 `/` is the only item-data page, and
the server-rendered cards there are a deliberate no-JS fallback. Every visible row
gets a claim control — no page-type allowlist, no claimability heuristic.

Full measurements and reasoning: [`NOTES-m1.md`](NOTES-m1.md).

---

## 9. Milestones

Each milestone ends with something demonstrable. No milestone depends on a later
one.

### M1 — Verify the shim's DOM assumptions *(no service code)* — **DONE**

- Fetch the live index and a store page; confirm `#wishlist-data` ordering against
  `.cards .card` document order.
- Confirm whether the index block is windowed the same way the DOM is.
- **Output:** `docs/NOTES-m1.md`.
- **Outcome:** the site is a client-rendered JSON explorer, so the *first* answer
  here was measured on the no-JS fallback and was wrong. Corrected the same day:
  emit `data-item-id` in the explorer's row templates, and re-decorate after every
  render. See §8.1 and the notes.

### M2 — Skeleton that runs — **DONE**

- CLI dispatch, config resolution, `migrate`, `serve`, `/healthz`.
- SQLite open + migration 1 (§7.1 tables).
- Refuses to start without `OUTPOST_STORAGE_HMAC_KEY` (exit 3).

**Demonstrable:** `curl localhost:8080/healthz` → `ok`; `migrate` twice is a no-op.

**Built:** `go.mod`, `Makefile` (`check` fails on unformatted files rather than
fixing them), distroless `Dockerfile`, `internal/config`, `internal/store`,
`internal/identity`, `internal/server`, `cmd/outpost-storage`.

**Two deviations from §7.1, both deliberate:**

1. **Exclusivity is enforced in the write path, not by an index.** The plan called
   for `CREATE UNIQUE INDEX records_exclusive ON records(namespace, item_hash)`.
   SQLite cannot express a partial unique index whose condition depends on a
   column in another table, and `namespaces.exclusive` is exactly that. Writes take
   `BEGIN IMMEDIATE`, which serializes them, so check-then-insert is atomic. The
   practical difference: exclusivity is a property of a *namespace*, so all of a
   namespace's items are exclusive; a per-item mix would need a column on
   `records`.
2. **The driver is `modernc.org/sqlite`, pinned to v1.36.3.** Pure Go, so
   `CGO_ENABLED=0` and `distroless/static` both hold — verified by cross-compiling
   an arm64 static ELF. Latests requires Go 1.26; the pin matches the Go 1.23
   toolchain in the family.

**Bugs found by the gate, both fixed:** `SchemaVersion` errored on a fresh
database instead of reporting 0 (the `schema_migrations` table does not exist
until the first `Migrate`); and a test asserted an insert-time check-constraint
violation that the default value can never produce.

**Verified on `mandelbrot3`:** `gofmt`, `go vet`, `go test ./...` clean; exit 3
with no key and a remediation hint; idempotent `migrate`; `/healthz` 200 with
`Cache-Control: no-store`; fixed `{"error":"not_found"}` envelope; invite secret
redacted from the access log; SIGTERM drains.

### M3 — Namespaces and invites — **DONE**

- `namespace add|list|show`; schema compile at startup; invalid schema exits 4.
- `invite create|list|revoke`; URL to stdout, code word to stderr.
- `GET /i/{secret}` lands a page and **consumes nothing** — asserted by a test
  that calls it five times and then exchanges successfully.
- `POST /i/{secret}/exchange` issues a token; wrong code word fails with the same
  shape as an unknown secret.

**Demonstrable:** create a throwaway namespace and invite, curl the exchange, get
a token.

**Built:** `internal/schema` (compile + validate), namespace/member/invite/token
queries in `internal/store`, `internal/auth` (Lookup, Exchange, Limiter), the
`namespace` and `invite` CLI groups, and `GET /i/{secret}`, `POST
.../exchange`, `GET /api/me`.

**Decisions worth recording:**

1. **`Lookup` is separate from `Exchange` on purpose.** "Does this link exist"
   must be answerable by a path that structurally cannot consume it. The test
   asserts five lookups then a successful exchange, so a future refactor that
   folds mutation into the GET fails loudly.
2. **Unknown, revoked, wrong-code, and missing-code all return one response**
   (`404 {"error":"invalid_link"}`). They stay distinct Go errors so the service
   can log internally, but any difference on the wire is an oracle for a guesser.
   The sole exception is `429 rate_limited`, which a client should act on.
3. **Rate limiting runs before any database work**, keyed on the transport
   address. `X-Forwarded-For` is deliberately ignored: honouring a client-supplied
   header would let an attacker cycle a fresh budget by inventing addresses. The
   limiter is a fixed window with an amortised prune and a hard entry cap, so a
   scan from many addresses cannot grow it without bound.
4. **Revoking an invite kills tokens already issued from it.** The `TokenOwner`
   join checks both `tokens.revoked_at` and `invites.revoked_at`. Without that,
   "revoke" would only block new exchanges and a lost phone would keep working.
5. **`collect` is declared but refused.** It is the only preset with an anonymous
   write path, and that path needs its own abuse thinking first. Refused
   explicitly rather than reported as "unknown preset", so the vocabulary is
   complete and the gap is visible.
6. **The invite URL goes to stdout; the code word and metadata to stderr.** Piping
   the URL into a message cannot then accidentally carry the word with it.
7. **Schema compilation happens at `namespace add`, not at first write.** A
   namespace whose schema is broken must fail when it is created, not accept
   every value until someone notices.

**Verified end to end on `mandelbrot3`:** five GETs on a landing page all 200 and
the link still exchanges afterwards; landing renders the server-side display name
and a code field only when the invite declares a code; wrong code and unknown
secret both `404 invalid_link`; right code yields a 43-char token; `/api/me`
returns identity plus `can_read` and `401` without a token; **zero occurrences of
either the secret or the token in the server log**. Gate: gofmt silent, vet
silent, 70 tests, arm64 CGO-free static build, exit codes 3/3/0/2 verified in
isolation.

**Two bugs the agent caught in its own work before running anything:** a
failure-mode test reused one rate key across four probes against a 3/min limiter
(the fourth assertion would have failed on rate limiting rather than the error
under test), and a dead `contextWithTimeout` helper left two unused imports.

### M4 — Records and projections — **DONE**

- `GET|PUT|DELETE` on records; schema validation; exclusivity `409`.
- `Project` implemented with all four presets.
- Tests, in order of importance:
  1. A blind viewer gets `nil`, not an empty list, and no counts anywhere in the
     response.
  2. `/api/n/{ns}/items` returns `404` for a blind viewer, byte-identical to an
     unknown namespace.
  3. Exclusivity conflict returns `409` and the first record survives.
  4. Schema violation returns `422` without echoing the value.

**Demonstrable:** a full claim lifecycle via curl, including a second claimer
being refused.

**Built:** `internal/store/records.go` (PutRecord with in-transaction
exclusivity and staleness, DeleteRecord, RecordsForItems, CountRecords) and
`internal/server/records.go` (query, put, delete, `authorizeNamespace`,
`project`), plus `internal/server/blind_test.go` — a dedicated file for the one
invariant where a plausible refactor silently leaks.

**Decision that changed the spec: the read is a batch POST, not a GET list.**

SPEC §9 called for `GET /api/n/{ns}/records` returning `item_id`. That is
impossible to implement honestly: item IDs are stored as HMAC blinds, so the
server cannot return one it was never given. The replacement is
`POST /api/n/{ns}/records/query` with `{"item_ids": […]}` — the client sends the
IDs its page already shows, and the server blinds each to look them up.

That is better than the spec, for three reasons beyond feasibility:

1. **No enumeration.** There is no endpoint that lists what exists, so a blind
   viewer cannot map the namespace's contents.
2. **No counts by construction.** Nothing to filter means nothing to leak.
3. **IDs stay out of URLs**, and therefore out of access logs, browser history,
   and Referer headers. A POST body is also not truncated by proxies the way a
   query string of a few hundred IDs would be. `MaxQueryItems = 500` bounds it.

**Bugs found during M4:**

1. **`blind_to` never matched in production — found by the smoke test, missed by
   the unit tests.** `--blind les` stores a display name, but `BlindedTo`
   compared it against a member's opaque hex id, so Les saw every claim and could
   write one. The unit test passed because its fixture had hard-coded a real
   member id, i.e. the fixture encoded the assumption under test. This is the
   classic shape: a test written from the same mental model as the code.
   Fix: `BlindedTo` matches either a member id **or** a case-insensitive trimmed
   display name. Name matching is safe because the operator mints every invite,
   so an invitee cannot choose their own name; a collision is an operator mistake,
   not an attack. It is also *necessary*: the operator never logs in, so at
   `namespace add` time there may be no member row to reference by id.
   Regression test `TestBlindMatchesDisplayNameNotJustMemberID` asserts the
   fixture's blind entry is genuinely a name, so the fixture cannot drift back
   into hiding the bug.
2. **A test asserted the wrong thing about attribution.** The
   cross-giver test looked for the string `"sue"` anywhere in the response — which
   matched the *value* the claimant wrote (`{"note":"from sue"}`). Value contents
   are the claimant's own data and are legitimately visible. The assertion now
   checks for server-added attribution (`member_id`, `claimed_by`,
   `display_name`, the member's identity), which is the actual invariant.

**Writes are serialized.** The DSN sets `_txlock=immediate`, so
`BEGIN IMMEDIATE` takes the write lock at transaction start. Exclusivity is a
check-then-insert inside that transaction, which is what makes it atomic without
a partial unique index SQLite cannot express (see M2 §7.1 deviation).

**Blind viewers cannot write.** Beyond the read projection, `authorizeNamespace`
refuses a blind viewer's writes with `404`. Otherwise exclusivity would become an
oracle: probe with a write, and a `409` reveals that someone already holds the
item. The test asserts the store stays empty after a refused blind write.

**Verified end to end on `mandelbrot3`:** Sue claims; Dave's claim on the same
exclusive item is `409 already_claimed` and Sue's value survives; Dave's query
sees the claim with `mine: false` and no attribution; Les's query and write are
both `404 not_found`, identical to an unknown namespace; `/api/me` reports
`can_read: false`; Sue's withdraw is `204` and Dave then sees an empty list;
zero occurrences of any token or invite secret in the server log. Gate: gofmt
silent, vet silent, 48 tests (22 server + 25 store + others).

**Test-count note:** the blind file alone is 14 tests. It exists as a separate
file on purpose — it is the one behaviour nobody will notice breaking.

### M5 — The wishlist namespace — **DONE**

- Declare `wishlist` with the claim schema, `group-hidden-from-owner`,
  `blind_to: [<les>]`, `exclusive: true`.
- Seed **fixtures only**, in a `wishlist-demo` namespace, never in `wishlist`.
- Per spec §12.2: the click-testing happens here, against `wishlist-demo`, before
  any real claim exists.

**Demonstrable:** claims work in `wishlist-demo`; `wishlist` exists and is empty.

**Built (artifacts, not a live declaration):**

| Artifact | Purpose |
|---|---|
| `schemas/wishlist-claim.json` | the claim schema, checked in |
| `scripts/seed-demo.sh` | creates `wishlist-demo` + three fixture givers |
| `docs/NAMESPACE-wishlist.md` | why the real namespace is declared late |
| `internal/schema/wishlist_test.go` | runs the shipped schema through the real validator |

**The real namespace is deliberately not created by this repository.** It is a
one-time operator action at deploy (M7), documented in
`docs/NAMESPACE-wishlist.md`. `seed-demo.sh` cannot create `wishlist` at all —
it only knows `wishlist-demo` — so a hurried run cannot write real claims into the
real namespace. That is the §12.2 rule enforced structurally rather than by
remembering it.

**The schema refuses address-like fields by test.** Every claim is readable by
every giver, so a `delivery_address` field would be shared with the whole family.
`additionalProperties: false` makes that a validation error, and
`TestWishlistClaimSchemaRefusesAddressLikeFields` asserts it for `address`,
`delivery_address`, `shipping_address`, `phone`, and `email`. An empty claim `{}`
is valid: the existence of the record **is** the claim.

**Core claim of the run is worth recording:** the run itself does nothing
`--blind ""` does not, except that it *stays* allowed. The demo seed runs with
`--blind "Demo Owner"`, which starts blocked and may become allowed later; a run
that begins empty can only ever be allowed. This is why the shell wrap is
`--treat-unset-variable-as-empty` rather than something more clever.

**Three bugs found in `seed-demo.sh` during M5:**

1. **Word-splitting silently un-blinded the owner.** `add_args` was built as a
   string; `--blind Demo Owner` split into `--blind Demo` + a stray `Owner`. The
   namespace still declared *successfully*, so the operator's blind entry came out
   as `Demo` — the same failure shape as the M4 bug: a misconfiguration that
   reports success. Fixed with `set --`, which keeps the two-word name intact.
2. **`namespace add`'s confirmation polluted stdout**, breaking the script's
   "one invite URL per line" contract for anything piping it. Now redirected to
   stderr.
3. **The exec bit does not survive a sync.** `scavenger_env_sync` writes `0644`,
   so a `chmod +x` is undone by the next upload and the script fails with
   `Permission denied`. Invoke it as `sh ./scripts/seed-demo.sh` rather than
   relying on the mode bit.

**Verified:** `blind_to: Demo Owner` (full name), exactly 3 stdout lines, all
URLs, 0 non-URL lines; re-run is idempotent and reports reuse; `wishlist` still
reports `no such namespace`. Gate: gofmt silent, vet silent, **94 tests**.

### M6 — The shim — **DONE**

- Embedded script; taken live on a **local preview build** of the wishlist, not
  production.
- Verified against the wishlist's own `serve` subcommand (which already exists).

**Demonstrable:** claims appear and disappear on the local preview as two
different browsers claim and unclaim.

**Built:** `internal/web/client/shim.js` (embedded), `handler.go` serving it at
`GET /client/shim.js`, and `client_test.go`.

**Every visible row gets a button.** Les's call: *"we shouldn't have archive items
anymore… any visible row should get a button."* No claimability heuristic, no
allowlist of page types, no per-item policy. This removes the last open design
question in M6 and, with it, a whole class of "why does this row have no button"
bug reports. If the site stops rendering legacy pages (issue
`linkding-wishlist-ssg#25`), the rule stays correct without changes.

**Item ID resolution has two paths, in priority order:**

1. `data-item-id` on the row, once the explorer's templates emit one. Preferred,
   and the only thing the shim needs to change for.
2. Falling back to an exact `href` lookup in `#wishlist-data` — the page's own
   JSON block already maps `url → id`, so this needs no hashing and no SSG
   change. `getAttribute("href")`, never the `a.href` property, which normalizes.

So the overlay works today against the unmodified explorer, and gets simpler if
the attribute lands.

**Re-decoration is a debounced `MutationObserver`** on `#wishlist-app`, with a
`decorating` flag released on the next tick so the observer does not re-trigger on
its own writes. Without this, typing in the search box would strip every control.

**Behavioural contract, asserted under a scripted DOM/fetch double (9 cases):**

| Case | Result |
|---|---|
| No token | **zero requests** — no probe, no observer, no work |
| Token but no `#wishlist-app` | no crash |
| Token present | exactly one `/api/me`, bearer attached |
| `can_read === false` (blind) | `/api/me` only; **no query issued** |
| `401` from `/api/me` | token forgotten, then silent |
| `?storage=` | origin overridden |
| Unresolvable row | skipped, not queried |
| Resolvable row | query body carries its id |
| `data-item-id` present | wins over the href fallback |

These ran under Node with `vm.runInContext` and hand-rolled DOM/fetch doubles. A
real syntax check (`node --check`) also passes — worth doing because a broken
script fails **silently** in the browser, which is the worst failure mode for this
file.

**Serving:** `GET /client/shim.js`, `Cache-Control: public, max-age=300`. Short
rather than immutable because the shim and the API ship together, so a stale copy
is a compatibility bug; five minutes lets a bad deploy age out without a cache
purge. `X-Content-Type-Options: nosniff`.

**Still to do for the stated demonstrable:** the two-browser walk-through against
`sh ./scripts/seed-demo.sh` and a local wishlist preview.

**DOM integration is now covered**, which was the real gap. `docs/shim-dom-test.js`
runs the shipped shim inside jsdom — real HTML parsing, real CSS selector
semantics — across **16 scenarios**:

| Scenario | Asserts |
|---|---|
| Escaped ampersands | resolves to a control (the case that hid a live bug) |
| Three URL shapes | plain, `&`-escaped, and fragment all resolve |
| Duplicate rows | one query, one control per row |
| No `#wishlist-data` | no controls, no crash |
| Unclaimed | `Claim this`, enabled |
| Claimed by another | `Claimed`, disabled |
| Claimed by me | `Yours · release`, enabled |
| Click claim | exactly one `PUT` against the right item |
| 409 conflict | re-reads and flips to `Claimed` rather than looking done |
| Blind viewer | no controls, no query |
| **No token** | **zero requests** |
| First render | decorates |
| Full replacement | re-decorates every row |
| Filter swap | re-decorates the new set |
| Cache | query count bounded across three renders |
| Churn | no duplicate controls inside a row |

The last five are the **re-render** cases, and they matter most: the explorer
replaces `#wishlist-app`'s children on every filter, sort, and page change, so
one-shot decoration is wiped and the whole `MutationObserver` apparatus exists for
this. A static-page test cannot reach it. Measured: three renders produced **two**
query calls, confirming the debounce and the 60s claim cache both work; five rounds
of DOM churn left exactly one control per row.

jsdom is deliberately not a dependency of the service — the script prints an
install hint and exits 0 when it is missing, so it can live in `docs/` without
breaking anything that globs the directory.

**What this cost, and why it was worth it:** the escaped-ampersand case fails on
**7 of 103** cards when matched against the href's *source* form rather than the
value `getAttribute` returns. Silent, partial, and invisible in a spot check —
the exact failure mode the design exists to avoid. A hand-rolled DOM double would
not have caught it, because the author of the double shares the author's
misunderstanding of the escaping rules.

### M7 — Deploy — **DONE in repo; not yet deployed**

- Dockerfile, multi-arch GHCR workflow, compose stack on `myriad-docker`.
- Caddy site on `aerostat02`; Tailscale upstream.
- Metrics scraper target.
- HMAC key into the password manager **before** the first production invite
  (spec §7.3).

**Demonstrable:** `https://outpost-storage.lmorchard.com/healthz` from off-LAN;
an invite link texted to a phone that claims an item and sees it stick.

**Built in this repository:**

| Artifact | Purpose |
|---|---|
| `Dockerfile` | distroless static, `CGO_ENABLED=0`, nonroot |
| `.github/workflows/build.yml` | `make check` gate, multi-arch GHCR push |
| `deploy/compose.yml` | the `myriad-docker` stack |
| `docs/DEPLOY.md` | runbook, ordered, with the wrong-order traps named |
| `internal/server/metrics.go` | `/metrics`, private-source only |

**Not done here, by design:** the Caddy site and the Ansible role live in
`lmorchard-homelab`, a different repository with its own gate. `docs/DEPLOY.md`
specifies exactly what they need to be rather than reaching across.

**`/metrics` is source-gated, not proxy-gated.** It answers only from loopback,
RFC1918, or the Tailscale CGNAT block (`100.64.0.0/10`, which Go's `IsPrivate`
does *not* cover). A request from the public internet gets the same
`{"error":"not_found"}` as any unknown route. The reasoning: record counts are
operator data, and the blind rule means they must not be reachable by a giver —
but relying on "the proxy won't expose it" makes a security property depend on a
config file someone else edits. The unit test asserts a public source gets `404`
*and* no `outpost_storage_` text in the body.

**Metrics carry a bounded reason vocabulary, never an identifier.** An exchange
refusal increments `outpost_storage_exchange_failures_total{reason="wrong_code"}`
and so on — five possible values — but never an invite id or a source address.
A per-invite counter would be exactly the success/failure trail the design refuses
to keep. Asserted by a test that checks neither the secret nor `127.0.0.1` appears.

**Hand-rolled exposition rather than a client library.** The whole surface is
three metrics. A Prometheus client would be a vendored module to keep current for
thirty lines of text in a format that has not changed in a decade.

**Three things the gate caught:**

1. **The Dockerfile copied `go.mod` without `go.sum`**, with a comment claiming
   `go.sum` "may not exist yet". It exists now, and `go mod download` cannot verify
   checksums without it. Fixed, and the stale justification removed rather than
   left as a comment that lies about why.
2. **A comment claimed the healthcheck ran `migrate`** while the command was
   `version`. Corrected to say what it actually does and why: distroless has no
   shell and no HTTP client, so `version` is the most the base image can check from
   inside; real liveness is Prometheus scraping `/healthz` from the host.
3. **A test asserted the HMAC key appears literally in `compose.yml`.** It does not
   and must not — it comes through `env_file`. The corrected check asserts the
   opposite, so the compose file can never acquire a literal secret.

**Verified:** arm64 `CGO_ENABLED=0` build is a static ELF (the distroless
prerequisite); `version` prints through the same path the healthcheck uses;
compose and workflow pass structural checks including "no literal HMAC key";
`.gitignore` covers `*.db`, `.env`, `/data/`. Gate: gofmt silent, vet silent,
**103 tests**.

**Remaining before the demonstrable is met:** actually run the deploy. That needs
`lmorchard-homelab` changes (Caddy site + role), the key in the password manager,
and a phone. Everything on this side of the fence is in place.

---

## 10. Testing

- **Unit:** `BlindIndex` stability, `Project` truth table, schema rejection
  messages, secret hashing.
- **HTTP:** `httptest` against the real mux; no mocked store — SQLite in a temp
  file is faster than a fake and tests the actual queries.
- **The blind invariant gets a dedicated test file.** It is the one behavior where
  a plausible-looking refactor silently leaks, and it is the one behavior nobody
  will notice breaking.
- **No end-to-end browser test in v0.** Two curl sessions cover the claim
  lifecycle; the shim is verified by hand in M6.

Gate: `make check` = `gofmt -l`, `go vet ./...`, `go test ./...`.

---

## 11. Operational notes

- Graceful shutdown on `SIGTERM` with a 10s drain.
- `revoked_at` on tokens is checked on every request; no cache.
- `last_used_at` updates are fire-and-forget and may lose a write. It is operator
  convenience, not audit.
- Metrics: `outpost_storage_requests_total{ns,method,status}`,
  `outpost_storage_records_total{ns}`, `outpost_storage_exchange_failures_total`
  — **the last one by reason code only, never per-invite.**

---

## 12. What would make this wrong

Recorded so a later reader can tell whether the assumptions still hold.

- **The overlay needs a second consumer before v1.** If `tools.lmorchard.com`
  wants `watch-later` in the same month, the "one consumer, no generalization"
  stance is already wrong and the namespace abstraction should be revisited
  before more is built on it.
- **If the shim cannot map DOM cards to item IDs reliably**, the overlay foundation
  is wrong. **Retired by M1:** hashing the card's `href` attribute reproduces the
  ID on 100% of cards across five page types, on pages that carry no JSON block.
  No SSG change is needed and none should be added.
- **If the operator ever needs an admin UI**, the blindness rule becomes
  structurally fragile and deserves a re-think rather than a careful screen.
