# M1 — DOM and ID verification

Verification against the live site, 2026-12-13.

> **Correction (same day).** The first version of this note concluded that the
> shim should hash each card's `href`. That conclusion was measured on
> **server-rendered cards**, which are the no-JS fallback and legacy surfaces —
> not the interface the site actually uses. Les: *"We switched the Wishlist site
> over to just a JSON explorer."* The measurements below are still correct; the
> recommendation built on them was aimed at the wrong surface. Rewritten.

---

## 1. The site is a client-rendered data explorer

`assets/wishlist.js` (586 lines) takes over `#wishlist-app` on load:

```js
const dataScript = document.getElementById('wishlist-data');
if (!dataScript) return;
items = JSON.parse(dataScript.textContent);
```

It then renders from that array into a `content` `<div>` appended to
`#wishlist-app`, with:

- two views — **table (default)** and grid, persisted in `localStorage`
- search, sort, stock/price/priority/year filters, tag facets
- **pagination, `pageSize = 50`**
- URL-param sync and `popstate` handling

**`.card` does not appear anywhere in that file.** In the default table view the
rows are `<tr>` with `<a class="item-title-link" href="…">`. Grid view reuses
`article.card` but is not the default.

Consequence: the server-rendered `<article class="card">` markup still in the HTML
is the no-JS fallback, replaced on first render. It is not the surface to design
for.

## 2. Which pages are live, which are leftovers

| Page | Explorer | Server cards | Status |
|---|---|---|---|
| `/` | **yes** | 103 (fallback) | the site |
| `/store/<host>/` | yes | yes | legacy, still generated |
| `/archive/<year>[/<month>]/` | **no** | yes | legacy, still generated |
| `/tags/` | no | none | legacy index |
| `/about/`, `/colophon/` | no | none | fine |

Les: *"Those archive pages are legacy. We shouldn't even be publishing them
anymore… this might be a bug for cleanup we haven't done in the wishlist site
generator."*

`internal/render/render.go` still emits stores, facets, tags, and archive
year/month pages on every build. The generator and the site agree; the dead
weight is real and un-retired, not deployment drift.

## 3. The identity contract holds exactly (this part survives)

Every item in the live dataset (1606 items):

```
id == hex(sha256(url))[0:12]   →  1606 / 1606, 0 mismatches
```

Zero duplicate IDs, zero duplicate URLs. Schemes: 1224 `https`, 382 `http`.
22 URLs carry a `#` fragment and hash correctly with it included.

This confirms `internal/identity/identity.go` behaves exactly as specified on
real data, with no normalization anywhere in the chain.

## 4. The ID is reachable three ways

| Route | Availability | Notes |
|---|---|---|
| `#wishlist-data` → `item.id` | every explorer page | **explicit, no computation** |
| rendered anchor `href` → hash | every rendered row/card | works in both views |
| `manifest.json` | whole dataset | bulk only; a second full fetch |

Hashing the `href` attribute was verified at 100% across five page types, so it
works — but it is now clearly the *third-best* option on the surface that matters,
because the explorer already has `item.id` in the same closure that renders the
row.

## 5. What actually changed in the reasoning

The original plan assumed a mostly-static DOM: decorate once on `DOMContentLoaded`
and be done. The explorer invalidates that.

- **Every filter, sort, or page change calls `renderInner()` and replaces the
  container's contents.** Decoration done once is wiped on the next keystroke in
  the search box.
- **Only 50 items exist in the DOM at a time**, so a whole-page pass is small but
  must run repeatedly.

So the shim needs either a `MutationObserver` on the container, or a hook the
explorer itself calls. Both are more machinery than "query the cards once", and
that cost should be weighed against simply making the row markup carry the ID.

---

## Recommendation (revised)

**Emit `data-item-id` in the explorer's row templates.**

In `assets/wishlist.js`, the table row and grid card templates already receive
`item`. Adding `data-item-id="${escapeHTML(item.id)}"` to the `<tr>` and the
`<article>` is a two-token change per template.

Why the earlier "no SSG change, ever" stance should be traded away here:

- **It leaks nothing.** The ID is already on the page in `#wishlist-data`. An
  attribute restates public data; it does not reveal that claims exist. The
  invariant that matters — *claims never enter the static HTML* — is untouched.
- **It removes all matching fragility.** No hashing, no `getAttribute` vs
  `.href` distinction, no scheme or fragment edge cases, no `URL` normalization
  temptation, no dependence on document order (which would have mislabelled
  claims on the front page — 6 gaps between DOM order and block order).
- **It makes re-render handling trivial.** After any render, decorate by
  attribute. No correlation step.

Fallback if the SSG should stay untouched: `MutationObserver` on `#wishlist-app`,
debounced, re-deriving IDs from `#wishlist-data` keyed by `href`. Correct, but
strictly more code and more ways to be subtly wrong.

**Either way, `crypto.subtle` is no longer required**, which removes the
secure-context caveat entirely.

## Consequences for the plan

1. `IMPLEMENTATION-v0.md` §8.1 must be rewritten: the mapping is attribute-based,
   and the SSG change is one attribute per view template rather than "never".
2. The re-render problem is new and real. M6 must test: type in the search box,
   change the page, toggle table↔grid, and confirm claim state survives.
3. Archive and store pages should not be designed for. If they are deleted, the
   shim is unaffected because the explorer's templates are the only target.
4. Whether a row is *claimable* is policy, not mapping. `unavailable` items and
   the `wishlist:p*` priority tags are already available per item in the
   explorer's data.
