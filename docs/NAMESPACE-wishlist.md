# The `wishlist` namespace

Two artifacts live here and nowhere else, because they are operator operations
rather than code:

| Artifact | Path | Created when |
|---|---|---|
| Claim schema | [`schemas/wishlist-claim.json`](../schemas/wishlist-claim.json) | checked in |
| Demo seed script | [`scripts/seed-demo.sh`](../scripts/seed-demo.sh) | checked in |

The real namespace is **not** created by this repository. It is declared once,
by hand, at deploy time (M7). See `docs/IMPLEMENTATION-v0.md`.

---

## Why the real namespace is created so late

`docs/SPEC.md` §12.2 calls this the development leak, and it is the single most
likely way the surprise gets spoiled:

> Not logging in does not help while writing the service that reads the records.
> Every curl, schema check, and throwaway giver token clicked around during
> verification *is* the login the operator said he would not perform — in
> December, with real data, and a bug to fix.

So the rule is structural rather than a matter of remembering:

- **Click-testing happens in `wishlist-demo`**, seeded by `seed-demo.sh` with
  three fixture givers and no real data.
- **`wishlist` stays empty** until the overlay is proven on the demo namespace.
- **A December bug report from a giver is reproduced against a fixture**, not
  against their real claim.

`seed-demo.sh` refuses to create `wishlist` at all. It only knows how to make
`wishlist-demo`, so a hurried run cannot accidentally write real claims into the
real namespace.

## Declaring the real namespace

Declared once, by hand, with the operator's own display name in the blind list:

```sh
outpost-storage namespace add wishlist \
  --schema schemas/wishlist-claim.json \
  --preset group-hidden-from-owner \
  --blind "Les Orchard" \
  --exclusive \
  --site-url https://wishlist.lmorchard.com/
```

Three things to notice:

- **`--blind` takes the display name, not a member id.** The operator never logs
  in, so at declaration time no member row for them exists; the id does not exist
  to reference. `BlindedTo` matches a name case-insensitively and trimmed for
  exactly this reason (M4).
- **`--exclusive`** means one item, one giver. A second claim fails loudly with
  `409 already_claimed` rather than producing two gifts in two boxes.
- **`--site-url`** is where the exchange redirects, and the only origin that
  receives the token. Without it, sign-in lands on a 404 and the overlay cannot
  work at all.
- **`group-hidden-from-owner`** is the preset where every authenticated giver can
  read every claim, *except* anyone in the blind list. That is the wishlist's
  entire visibility model.

The schema is validated at `namespace add`, so a broken schema fails there
rather than accepting every value afterwards.

## Minting and sending invites

The full process — the link-is-the-credential model, the code word's real
purpose, revoking, and the failure modes with what each one actually means — is
documented once, in
[`INVITES.md`](INVITES.md). It is not repeated here, because the mechanism is
generic and only the namespace name is wishlist-specific.

The short version:

```sh
outpost-storage invite create wishlist --name "Mom"
```

Text the URL it prints. The giver taps it, lands on the wishlist signed in as
Mom, and sees *"Claiming as Mom"* in the header.

## The claim schema, and what it deliberately omits

```json
{"note": "optional note visible to the other givers"}
```

`additionalProperties: false`, no `required` — a claim with an empty value is
valid, because *the existence of the record is the claim*. The value carries only
what a giver optionally wants the others to know.

What is **not** in the schema, and should not be added without reading §12.2
first: anything the list owner must not see. Everything in a claim is readable by
every giver. A field like `delivery_address` would be shared with every
participant, which is almost certainly not what the person filling it in expects.

## Testing the demo namespace

```sh
make build
export OUTPOST_STORAGE_HMAC_KEY=$(openssl rand -hex 32)
export OUTPOST_STORAGE_DB=/tmp/wishlist-demo.db
./scripts/seed-demo.sh --blind "Demo Owner"
```

That prints three invite URLs. Redeem one to get a giver token, then claim items
via the API — see `docs/IMPLEMENTATION-v0.md` M4 for the exact calls.

To point the client shim at this instance, append the origin to a wishlist
preview page as `?storage=<origin>`. The shim keeps no configuration of its own
(see M6), so the origin is supplied per page rather than baked in.
