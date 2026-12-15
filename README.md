# outpost-storage

A small self-hosted service that gives static web outposts a place to keep
per-user state — a `localStorage` analogue that works across devices, is
authenticated by invite link, and enforces per-viewer visibility on the server.

The first consumer is gift claims on `wishlist.lmorchard.com`, where the
constraint that shapes everything is that **the site owner must not be able to
see who claimed what.**

## Status

**Deployed.** Running at `https://outpost-storage.lmorchard.com`, serving gift
claims for `wishlist.lmorchard.com`.

- [`docs/SPEC.md`](docs/SPEC.md) — what it is and why, section by section
- [`docs/IMPLEMENTATION-v0.md`](docs/IMPLEMENTATION-v0.md) — the v0 contract and
  ordered milestones
- [`docs/DEPLOY.md`](docs/DEPLOY.md) — host layout, the HMAC key, and the
  ownership trap that reports itself as "out of memory"
- [`docs/INVITES.md`](docs/INVITES.md) — **the invitation process**: declaring a
  namespace, minting links, what the giver sees, and the failure modes
- [`docs/NAMESPACE-wishlist.md`](docs/NAMESPACE-wishlist.md) — the wishlist's
  namespace in particular, and why its real one is declared so late

## Shape

One Go binary, one SQLite file, one container.

```
(ns, item, member) → value
```

Four visibility presets. JSON Schema per namespace. Item and member identifiers
stored as an HMAC blind index. No documents, no queries, no policy language.

## Non-goals

Not a document store, not an identity provider, not an email system, not an
authorization framework, and not the wishlist's problem — the static build never
learns that claims exist.

## The one contract with the wishlist

```
item_id = hex(sha256(rawURL))[0:12]
```

Byte-for-byte as Linkding returned the URL. The service never derives an item ID;
it hashes the one the browser sends. Normalize a URL and every claim silently
detaches from its card.

Part of the `lmorchard.com` outpost family, alongside `outpost-design` and
`outpost-publish`.
