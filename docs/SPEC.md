# outpost-storage — Specification

A small, self-hosted service that gives static web outposts a place to keep
per-user state — a `localStorage` analogue that works across devices, is
authenticated by invite link, validates writes against a per-namespace JSON
Schema, and computes what each viewer is allowed to see on the server.

**Status:** design settled, nothing built. Non-obvious decisions and the
reasoning that produced them live in the vault page
`agent/pages/projects/outpost-storage`; this document is the buildable contract.

---

## 1. Why this exists

Every interesting feature on a static site eventually wants a little state. A
reading-progress marker. A `watch-later` flag. An RSVP. A guestbook signature.
A gift claim.

`localStorage` answers this for one browser and one device, and answers it badly
for anything that has to be shared between people. A whole backend answers it at
the cost of everything the static outpost was built to avoid.

The first real consumer is a **gift claim system for `wishlist.lmorchard.com`**,
and it imposes a constraint nothing else in this space carries: *the site owner
must not be able to see who claimed what.* That is not a privacy problem. It is a
secret-santa authorization problem — the person with the strongest claim to the
data is the one person who must not be shown it — and it is what makes the rest
of this document look the way it does.

The wishlist is the first consumer, not the reason the service exists.

---

## 2. Goals and non-goals

### Goals

- Store small per-user values keyed by `(namespace, item)`.
- Authenticate people without email, passwords, or a registration flow.
- Validate every write against a schema the operator declares per namespace.
- Compute visibility per request, server-side, so the answer to "what may this
  viewer see" is never derived in the browser.
- Support a namespace whose owner is explicitly blind to its contents.
- Serve from the public internet without becoming a spam vector or an open
  registration endpoint.
- Stay small enough that the whole service is one Go binary and one SQLite file.

### Non-goals

- **Not a document store.** No nesting, no blobs, no hierarchy, no query
  language. One value per `(namespace, item, member)`.
- **Not a general identity provider.** This authenticates a closed set of people
  you already know. It does not admit strangers.
- **Not an email system.** No SMTP, no magic links in v1 (see §5.1).
- **Not an authorization framework.** Four presets, not a policy language (§6.1).
- **Not a backup target.** State is a few hundred rows; Kopia covers it.
- **Not the wishlist's problem.** The static build must never learn claims exist
  (§3.2).

---

## 3. Relationship to the outpost family

### 3.1 Siblings

Named to sit beside `outpost-design` (build-time CSS and branding) and
`outpost-publish` (key-isolated static rsync to the edge). Same prefix, same
operator, same deployment host.

Unlike its siblings it is **not** a build-time or publish-time tool. It is a
long-running HTTP service — the first stateful member of the family.

### 3.2 Coupling to the wishlist: one string

The entire contract between `linkding-wishlist-ssg` and this service is the item
ID format:

```
item_id = hex(sha256(rawURL))[0:12]
```

where `rawURL` is the bookmark URL **byte-for-byte as Linkding returned it**. No
normalization, no tracking-parameter stripping, no lowercasing.

This is not negotiable because it is what the SSG already does
(`internal/identity/identity.go`), and the comment there is the reason:

> `rawURL` must be hashed byte-for-byte as Linkding returned it. No normalization
> is permitted: the ID has to stay 1:1 with Linkding's own duplicate key.

**Consequence — the service never derives an item ID.** The client sends the ID
it already has; the server hashes *that* for the blind index (§7.2). If the
service ever normalizes a URL and recomputes, every claim silently detaches from
its card and nothing errors.

### 3.3 Where the IDs come from at runtime

The wishlist already ships them twice:

| Source | Shape | Used for |
|---|---|---|
| card `<a href>` attribute | one URL per card | **the overlay shim** |
| `manifest.json` | full dataset, `schema_version: 1` | bulk and offline clients |
| `<script id="wishlist-data">` | items for one page | client-side explorer |

**The shim hashes the card's own `href`** to reproduce the ID:

```js
const id = hex(sha256(a.getAttribute("href"))).slice(0, 12);
```

Verified live (see `NOTES-m1.md`): the attribute is byte-identical to Linkding's
stored URL, so the hash lands on the same 12 hex characters the SSG computed, on
100% of cards across five page types.

Two properties this buys, both load-bearing:

- **It works on archive pages**, which render cards but carry no
  `#wishlist-data` block. A block-based shim would show no claim state there,
  silently.
- **No SSG change is ever required**, so "claims never enter the static HTML"
  stays structurally true rather than a discipline.

Use `getAttribute("href")`, never the `a.href` property — the latter normalizes,
and normalization is exactly what the identity contract forbids.

---

## 4. Scope: keyed state, not documents

The honest name for the data model is *small per-user keyed state*.

A **namespace** is declared by the operator and carries a JSON Schema, a
visibility preset, an optional blind list, and an exclusivity flag. A
**record** is one JSON value written by one member against one item in one
namespace.

```
(ns, item, member) → value
```

That is the whole model. Anything that wants sub-collections, binary payloads, or
cross-record queries is a different service; refusing this now is what keeps the
schema from rotting into a half-database.

---

## 5. Identity and authentication

### 5.1 Invite links, not magic links

Magic links are rejected for v1 for two concrete reasons:

1. **A magic link in a spam folder is indistinguishable from a broken site.**
   Deliverability to relatives' Gmail addresses from a self-hosted domain needs
   SPF/DKIM care, and the end users will not debug it.
2. **An unrate-limited send endpoint makes this box an open relay for spam** to
   arbitrary addresses via the operator's domain — the riskiest new attack
   surface in the homelab, and far beyond the tailnet CORS gateway's threat model.

Instead: the operator generates **a small number of long-lived invite links** by
hand and sends them through a channel they already trust.

Each link encodes three things:

```
https://outpost-storage.lmorchard.com/i/<secret>
```

- `<secret>` — 128 bits, URL-safe encoded (§7.3). The only credential.
- The namespace and a pre-filled display name are resolved **server-side** from
  the invite row. They are not in the URL, because a URL is the least private
  artifact in the system.

**There is no login event.** Possession of the link *is* the credential; the
exchange below only puts it somewhere the browser can reuse.

### 5.2 The exchange

`GET /i/{secret}`

- **Must not consume or mutate anything.** Family messaging apps fetch URLs to
  render previews; a self-consuming page burns the link before the human taps it,
  and the resulting failure is indistinguishable from a broken site.
- Returns a small HTML page that, **only if** the browser holds no valid token for
  this invite, POSTs to `/i/{secret}/exchange`. On success it stores the returned
  token and navigates to a clean URL with the secret stripped. On any other
  outcome it does nothing further.
- A browser that already holds a valid token is redirected straight through. The
  link keeps working indefinitely; that is the feature (§5.3).

`POST /i/{secret}/exchange` → `{token, member: {id, display_name}, namespace}`

- Accepts an optional `code` (§5.4).
- Rate-limited per source and per secret. Returns `429` with no detail about
  which of the two it tripped.
- **Never logs the secret**, in whole or in part, at any level.

A wrong code word simply fails the exchange. No further information is returned,
and no counter is exposed.

### 5.3 Why the links are long-lived and reusable

The re-entry case is the common one, not the exceptional one: a relative who
cleared their browser, switched phones, or found the old text a year later. A
one-shot link turns every one of those into a manual reissue coordinated over
text.

Reusable links are also **preview-proof**: a URL fetcher that follows the link
consumes nothing, so link-unfurling traffic is harmless. That property is worth
more than the entropy a one-shot link would buy back.

Cost: **multiple holders per link.** The family member, a forwarded text, a
shared iPad. The mitigation is not uniform, because the failure is not (§8.2).

### 5.4 The code word

An optional per-invite short word, stored **inside the link** and never
communicated separately. Its job is stated narrowly because the obvious
rationale is wrong:

- **It is not a password.** The scheme is public and the keyspace is small.
  Calling it a password is how it acquires a reset flow, and a reset flow is the
  single worst thing to build here (§5.5).
- **It is an identity disambiguator.** With no uniqueness guarantee, *"the link
  says I'm Uncle Bob"* is something any sibling can assert. *"The link says I'm
  Uncle Bob and I know this link's word"* is a claim only that link's holder can
  press.
- **Per-invite, not per-member.** A shared word means nobody can guess another
  person's.
- **Never audited.** No endpoint, log, or metric that accepts a guessed word and
  reports yes or no. That would turn the operator — who knows the answer set —
  into a guessing oracle over a handful of words.

### 5.5 Recovery

Recovery is **a deliberate manual act, never a flow.**

- Unknown or revoked link → responds that it is not valid, and offers nothing
  else. The recovery path is "ask the operator for a fresh link."
- Valid link, empty browser → silent re-adoption of the pre-filled identity. Not
  an error, not something to explain.
- Forgotten code word → the operator issues a new invite, by text, in person.

**There is no code-word reset flow.** Any interface that accepts guesses and
reports success or failure hands the one person this whole design exists to
blind exactly what it withholds: *whether a claim exists, and whose.* The same
reasoning forbids a failed-attempt audit log.

### 5.6 Session token

The exchange returns an opaque bearer token, stored in `localStorage` and sent
as `Authorization: Bearer <token>`. It is long-lived, revocable server-side, and
hashed at rest. There is one token per invite, not per browser: signing in twice
from two devices yields two independently revocable tokens, both belonging to the
same member.

---

## 6. Namespaces and visibility

### 6.1 Four presets, not a policy language

A visibility DSL is a rot machine, and JSON Schema validates *shape*, not
*audience*. So a namespace artifact is a schema plus one preset line.

| Preset | Who reads | Who writes |
|---|---|---|
| `private-to-user` | the member who wrote the record | that member |
| `group-hidden-from-owner` | any authenticated member not in `blind_to` | self |
| `public-read` | anyone, including anonymous | the namespace owner |
| `collect` | the namespace owner | anyone, including anonymous |

The wishlist uses `group-hidden-from-owner` with `blind_to: [les@…]`.
"Configurable receiver" is that list being non-empty for one namespace and empty
for another — the mechanism does not change.

### 6.2 `blind_to`

A list of member identities for whom this namespace's records are invisible,
enforced **server-side on every read**. It exists so the server, not the
operator's memory, preserves the surprise on the day he slips and authenticates.

The operator's intended posture is to stay anonymous forever and therefore never
trigger it. The list is not dead code: it is the only thing between a habit and
an accident.

### 6.3 Projections: the one server rule

A read returns **a projection computed from `(record, viewer)`**, never a stored
record filtered in the browser.

- A viewer in `blind_to` receives **nothing** for that namespace: no records, no
  nulls, **and no counts**. `3 of 12 claimed` is a leak. Absence and null are
  different facts and will be read as information.
- A denied viewer receives the same *shape* as a viewer with no records, so there
  is nothing to notice.
- Identity comparison happens server-side only. The operator's identity never
  appears in client configuration; if the browser knows whom to hide from, so
  does anyone reading the JavaScript.

### 6.4 Exclusivity

A namespace may declare that an item can hold at most one record across all
members ("only one person claims this gift"). This is a flag plus a partial
unique index on `(namespace, item)`.

A second writer **fails loudly** — `409 already claimed` — rather than silently
overwriting. Two people racing the same item is a small race, but it is the one
place where being wrong is socially expensive instead of merely annoying.

---

## 7. Data model

### 7.1 Tables

```sql
namespaces(
  name            TEXT PRIMARY KEY,
  preset          TEXT NOT NULL,
  schema_json     TEXT NOT NULL,
  blind_to        TEXT NOT NULL DEFAULT '[]',   -- JSON array of member ids
  exclusive       INTEGER NOT NULL DEFAULT 0,
  created_at      TEXT NOT NULL
)

members(
  id              TEXT PRIMARY KEY,             -- opaque, not derived from a name
  namespace       TEXT NOT NULL,
  display_name    TEXT NOT NULL,
  credential_state TEXT NOT NULL DEFAULT 'bearer', -- 'bearer' | 'passkey'
  created_at      TEXT NOT NULL
)

invites(
  invite_id       TEXT PRIMARY KEY,             -- public handle, safe to log
  namespace       TEXT NOT NULL,
  member_id       TEXT NOT NULL,
  secret_hash     TEXT NOT NULL,                -- HMAC of the 128-bit secret
  code_hash       TEXT,                         -- optional code word
  label           TEXT,                         -- operator-facing ("Mom")
  created_at      TEXT NOT NULL,
  last_used_at    TEXT,
  revoked_at      TEXT
)

tokens(
  token_hash      TEXT PRIMARY KEY,
  invite_id       TEXT NOT NULL,
  created_at      TEXT NOT NULL,
  last_used_at    TEXT,
  revoked_at      TEXT
)

records(
  namespace       TEXT NOT NULL,
  item_hash       TEXT NOT NULL,                -- HMAC(secret, item_id)
  member_hash     TEXT NOT NULL,                -- HMAC(secret, member_id)
  value_json      TEXT NOT NULL,
  created_at      TEXT NOT NULL,
  updated_at      TEXT NOT NULL,
  UNIQUE(namespace, item_hash, member_hash)
)

-- When namespaces.exclusive = 1:
CREATE UNIQUE INDEX records_exclusive ON records(namespace, item_hash);
```

No `redeemed_at` on invites: a long-lived invite is not consumed. `last_used_at`
is operator convenience only; `revoked_at` is the kill switch.

### 7.2 The blind index

Item and member identifiers are stored as `HMAC-SHA256(key, value)`, hex-encoded.
The client sends the plain item ID it already has from the page; the server
hashes it and looks up.

Why the item IDs need this at all, given they look like noise: **they are
published.** Every item ID appears in `#wishlist-data` on the card's own page, derived
from a URL that sits in the same document's `href`. A claim row containing a raw
item ID resolves in one glance on the open site. Only the HMAC makes the mapping
*non-derivable from public data*, which converts "a glance" into "a command that
loads a key out of the password manager."

Why the member column needs it equally: `namespace | item | "Sue Orchard"` is a
name plus a claim, and with two or three active givers *"Sue has claimed
something"* is most of the spoiler by elimination.

Secondary benefit: the database stops being a sensitive artifact. It can sit in a
backup, an export, or an agent's context without a second thought.

### 7.3 Key custody

The blind-index key is **permanent and unrotatable.** A key cannot be re-derived
for rows whose plaintext was never stored.

> **Losing it is data loss, not key loss.** Every existing claim becomes
> unreadable while the site still looks fine.

It goes into the password manager *before the first record is written*, and into
the deployment documentation as a step, not a footnote.

Secrets and tokens are hashed with the same key. A leaked database yields no
usable credential.

---

## 8. Records and writes

### 8.1 Validation

Every write is validated against the namespace's JSON Schema before storage. A
schema-declared namespace rejects a non-conforming value with `422` and a
field-level message.

The schema validates **shape only**. It has no opinion about audience; that is
the preset's job (§6.1). A namespace artifact is therefore a schema plus one
preset line and nothing more.

### 8.2 Write semantics

Long-lived links mean an identity can be held in more than one place at once, so
the rule for overwrites depends on whether damage is observable:

> **Anything whose effect is detectable from public data stays non-destructive.
> Anything whose value is invisible to everyone but the owner is last-write-wins,
> plus a "that was updated from another device" notice.**

Applied:

- **Claims** are visible to every giver, so a mistake self-corrects and any giver
  can undo it. Exclusivity already turns the race into a loud failure (§6.4).
  Nothing further is needed.
- **Honestly-private fields** — a gift note, a size, a delivery address — can be
  silently clobbered. These are last-write-wins, and a write that supersedes a
  record last updated by a *different* token returns `updated_elsewhere: true`,
  which the shim surfaces as a quiet notice rather than an error.

---

## 9. HTTP API

All paths relative to `https://outpost-storage.lmorchard.com`.

| Method | Path | Auth | Purpose |
|---|---|---|---|
| `GET` | `/i/{secret}` | none | invite landing; consumes nothing |
| `POST` | `/i/{secret}/exchange` | none | `{code?}` → token |
| `GET` | `/api/me` | bearer | identity and namespace |
| `GET` | `/api/n/{ns}/records` | bearer | projection for this viewer |
| `PUT` | `/api/n/{ns}/records/{item_id}` | bearer | write one value |
| `DELETE` | `/api/n/{ns}/records/{item_id}` | bearer | withdraw |
| `GET` | `/api/n/{ns}/items` | bearer | *which items have any record* — omitted when the viewer is blind |
| `GET` | `/healthz` | none | liveness |
| `GET` | `/metrics` | internal | Prometheus textfile |

Conventions:

- JSON in, JSON out. `{"value": …}` on write, `{"records": [{item_id, value, updated_at}]}` on read.
- `404` for an unknown namespace; `403` for a namespace the viewer may not write;
  `409` for an exclusivity conflict; `422` for schema failure.
- **Counts are never returned to a blind viewer** — including in error bodies.
- No endpoint accepts a guessed code word and reports whether it was right.

CORS: the wishlist origin is allowed explicitly. The shim treats cross-origin as
an optimization, so the service remains usable when the request is blocked
(§11).

---

## 10. Deployment

- **Host:** a container on `myriad-docker`, alongside the companion stack.
- **State:** one SQLite file on local disk under `/data`, consistent with the
  rest of the fleet's local-ext4 rule.
- **Ingress:** `outpost-storage.lmorchard.com` is a Caddy site of `type: proxy`
  terminating TLS on `aerostat02` and proxying over Tailscale to `myriad-docker` —
  the same shape as `feedspool.lmorchard.com`. Public origin, basement state.
- **Config:** the family's four-tier precedence — CLI flags > `OUTPOST_STORAGE_*`
  environment > `.env` > built-in defaults.
- **Build:** multi-arch GHCR images (`linux/amd64`, `linux/arm64`), matching the
  other companion repositories.
- **Not a `*.ts.net` origin.** A tailnet RP ID would foreclose passkeys (§13) for
  the sake of a naming shortcut.

---

## 11. Client shim

A single dependency-free script, modelled on `feedspool-go`'s `quick-save.js`
(`GET` probe → controls appear only on success → silent when unconfigured →
inline failure on a failed action).

- Reads item IDs from `#wishlist-data`. Never scrapes card markup, never fetches
  the manifest on the wishlist page.
- **Requests nothing at all** when no token is present. Anonymous means anonymous:
  no probe, no config read, no network call. The operator browsing his own site is
  therefore indistinguishable from any visitor, by construction.
- Adds claim controls only to cards whose `item_id` appears in the projection.
- Ships no configuration naming the operator. If the browser knew whom to hide
  from, so would everyone reading the JavaScript.

---

## 12. Security model

### 12.1 What this defends against, stated honestly

**Not a determined operator.** The operator has root on the box. Nothing here is
a wall against that, and pretending otherwise produces complexity that defends
nothing real.

What it defends against is **convenience**: the stray admin page, the debug query,
the `cat`, the migration script that prints rows, the fixture that dumps a
namespace. Every mechanism is a reminder placed where an accident would otherwise
land, and the design is judged on whether the cheap path is closed.

### 12.2 The development leak

Not logging in does not help while writing the service that reads the records.
Every curl, schema check, and throwaway giver token clicked around during
verification *is* the login the operator said he would not perform — in December,
with real data, and a bug to fix.

**Standing rule:**

- Click-test against **fixtures in a throwaway namespace** before any real claim
  exists.
- A December bug report from a giver is fixed **against a fixture**, not against
  their real claim.
- `blind_to` stays enforced server-side regardless, so the day the operator slips
  and authenticates, the server saves the surprise instead of his memory.

### 12.3 Public exposure

The origin is public and the secret never expires, so:

- Rate-limit the exchange endpoint per source and per secret.
- Log nothing about failures beyond a counter. No secret, no partial secret, no
  per-invite success/failure trail.
- "Obscure URL" is not part of the threat model and is not relied on anywhere.

---

## 13. Deferred: passkeys

Shelved, and recorded because one of its requirements is infrastructural rather
than code.

When it arrives it is **an alternative a member opts into, replacing their invite
link only on acceptance** — per member, not a deployment mode.

- The link is **revoked in the same step** the credential is registered. Until
  then the link is the credential and the passkey is a spare key.
- **Register first, revoke second**, rolling back the revocation if registration
  fails. A half-upgrade that kills a working credential is the only genuinely bad
  outcome here.
- The confirmation must say what it costs: *"Your link will stop working. If you
  lose this passkey, you'll need to ask for a new link."*
- Do **not** pitch it as a security upgrade. For this population it is
  convenience, and calling it security invites "so was the link unsafe?"
- Implement WebAuthn **without attestation verification** — the authenticator
  vendor is not being trusted, which deletes the entire attestation-chain problem.

Schema seam: `members.credential_state` and the `credentials` table exist in §7.1
so this lands as an insert plus a revoke rather than a migration at a bad time.
Neither is built in v1.

---

## 14. Deferred: self-serve membership

The v1 posture is that **membership is a decision, not a request.** The operator types
a name, mints a link, and sends it. That single fact is what makes everything else
safe: identity is vouched for, the display name is trustworthy, and `blind_to` can
match on that name.

Self-serve is still wanted — but the goal is not *registration*. It is **admission
without the operator as the bottleneck.** The distinction is load-bearing:

| | Admission | Registration |
|---|---|---|
| Gate | a link the operator issued | nothing |
| Account | a member row | an account system |
| Recovery | the operator, or a spare credential | implies email |
| Spam surface | the link's scope and a cap | the whole internet |

This section describes admission only. Open registration stays a non-goal (§2), and
everything below exists specifically to keep the two apart.

### 14.1 A join link is an invite with no member

The mechanism already exists. An invite binds `(namespace, member_id, secret)`; a
**join link** is the same object with `member_id` NULL, minted for a namespace rather
than a person. First use creates the member, with a self-declared name.

| | member fixed | member self-declared |
|---|---|---|
| per-person invite | ✓ (v1) | — |
| join link | — | ✓ |

Everything that matters is retained:

- **Gated.** The link is required, and it is scoped to one namespace. A join link for
  one outpost admits nobody to another.
- **Revocable.** Revoking it stops new joins. Existing tokens are *not* evicted —
  correct, because "stop new people joining" is a different act from "remove the
  people already here."
- **Bounded.** `max_members` on the namespace and the exchange rate limit (§12) are
  the anti-abuse mechanism. The link is the policy; the caps are the engineering. If
  a join link leaks, the cap contains it — secrecy is not what protects it.

### 14.2 What it costs

`invites.member_id` is `TEXT NOT NULL`, so permitting NULL is a **table rebuild** in
SQLite (create, copy, drop, rename), not an `ALTER`. One migration, performed once.

Alongside it:

- `namespaces.max_members INTEGER` — NULL means unbounded, the correct default for
  the operator-managed case.
- `members.credential_state` gains `'self-declared'`, so the provenance of a name is
  recorded and can be rendered as unverified.

No new endpoint is strictly required. `POST /i/{secret}/exchange` already mints
tokens; member creation is a branch on a path that exists.

### 14.3 The invariant: self-serve and `blind_to` are mutually exclusive

**A namespace with a non-empty `blind_to` may not carry a join link, enforced at
declaration time.**

`BlindedTo` matches on **display name** (§6.2) — the operator never logs in, so at
declaration time there is no member row to reference. A self-declared name is an
unverified assertion. On a namespace with a blind list, anyone could assert any
identity, which in a group-visible namespace means spoofing other givers and, against
the blind list, means getting the wrong person blinded.

This is the same shape as the enumeration trade: **declaring a blind list costs you a
feature.** Blind → no browsing. Blind → no self-serve. One consistent rule rather
than two ad-hoc ones. The wishlist opts out of both, which is correct for it.

### 14.4 Durability, not admission, is the real constraint

Self-serve implies self-service *recovery*, and this service has no email by design.

**Without a recovery path, losing the link is losing the identity, permanently.** For
gift claims that is a fair trade. It stops being fair the moment a namespace holds
*personal data on someone's behalf* — which is exactly the `localStorage` half of this
service's purpose. Someone accumulating years of state that evaporates when a phone
dies is a durable commitment, and one that cannot be quietly unshipped later.

§13 already has the right instinct: *"the link is the credential and the passkey is a
spare key."* A **second invite link** is the cheap version of the same idea. Recovery
does not require email — it requires a redundant credential the person already holds.

### 14.5 Order, and what not to build

1. **Join link** — nullable `member_id`, `max_members`, rate limit, blind-list
   exclusion. The smallest change that makes membership self-serve while staying
   gated, scoped, and revocable.
2. **A second credential** (second link, or a passkey per §13) — *before* any
   namespace holds data people would miss, not after.
3. **IndieAuth**, once there is a public audience. A verified domain as the credential
   suits this corner of the web and asks nothing of the operator's email. Attractive
   precisely because the gate becomes *"you own a domain"* rather than *"I know
   you."*
4. **Never open registration.** §2's non-goal holds, and nothing above erodes it:
   every path still begins with something the operator handed out.

Durability before growth. Self-serve on a service with no recovery path converts a
closed system into a polite way to lose people's data.

---

## 15. Open questions

- **RP ID scope**, if passkeys land: `lmorchard.com` (one credential across all
  outposts, ceremony can run inline on the wishlist) versus
  `outpost-storage.lmorchard.com` (tighter; navigation to the service origin,
  which an opt-in upgrade already implies). Free to decide while nothing is
  enrolled.
- **Rebinding a member identity.** With bearer links, identity moves by moving the
  bearer. Whether a member may rename themselves, or a rename requires a reissue,
  is undecided.
- **Revoking one of several holders of a shared link.** `revoked_at` kills the
  invite for everyone holding it — right for a lost phone, wrong for "my
  brother-in-law should stop."
- **What "active" means for a blind viewer.** A `public-read` namespace with no
  records denies its owner nothing, so the blind rule should be scoped to
  namespaces the viewer would not otherwise see at all — otherwise "what should I
  buy Les" gets a misleading empty answer.
- **`collect` write path** needs its own abuse thinking (rate limits, spam) before
  a namespace may use it.
- **Export and retention.** Does a namespace ever need a deletion guarantee?

---

## Appendix: decisions and their reasons

Compressed, so the reasons travel with the code.

| Decision | Because |
|---|---|
| Overlay on the existing page, not a second route | Claims never enter the static HTML, so the operator browsing anonymously is an ordinary visitor by construction. |
| No `data-item-id` attribute added | IDs are already published in `#wishlist-data`; an attribute would be redundant and tempt scraping. |
| Invite links, not magic links | Spam-folder failure and open-relay risk outweigh the convenience. |
| Reusable links | Re-entry is the common case, and reuse makes links preview-proof. |
| GET on a link consumes nothing | Link unfurlers otherwise burn the credential before a human taps it. |
| Code word is identity, not security | Small keyspace; its real job is disambiguation, not resistance. |
| No code-word reset flow | Recovery-through-UI is a claims oracle for the one person meant to be blind. |
| Presets, not a policy language | Schema validates shape, not audience; policies rot. |
| Server-computed projections | If the browser filters, the browser knows. |
| No counts to blind viewers | Absence and null are different facts. |
| Blind index, not at-rest encryption | In-band accidents already hold the key; the index closes the cheap path and makes the file safe to publish. |
| Hash the member column too | A name plus a claim is most of the spoiler by elimination. |
| Exclusivity fails loudly | The one write where being wrong is socially expensive. |
| Last-write-wins only for invisible fields | Visible damage self-corrects; invisible damage needs a notice. |
| Item ID is never recomputed | `sha256(rawURL)[:12]` byte-for-byte, or claims detach silently. |
