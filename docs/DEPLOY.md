# outpost-storage deployment

Two hosts, two jobs. Read this before the first deploy; the ordering matters in
one place that is easy to get wrong.

```
browser ──https──> aerostat02 (Caddy, type: proxy)
                        │  tails encrypted
                        ▼
                  myriad-docker:8099 ──> outpost-storage ──> ./data/outpost.db
```

The origin is **public** rather than tailnet-only on purpose: a `*.ts.net` origin
makes WebAuthn structurally impossible later (SPEC §13), and the name costs
nothing now.

---

## Step 0 — generate the HMAC key, and put it in the password manager FIRST

```sh
openssl rand -hex 32
```

**Do this before the container ever starts, and store it before the first claim is
written.**

The key is permanent and unrotatable. Records are stored under
`HMAC(key, value)` and the plaintext was never kept, so old keys cannot be
re-derived. Losing it is **data loss, not key loss**: every existing claim becomes
unreadable while the site still looks fine.

The service refuses to start without it (exit code 3) rather than inventing one.
An auto-generated key that lands in a config file is the key that gets lost on a
container rebuild.

## Step 1 — host the container on `myriad-docker`

```sh
mkdir -p ~/docker/outpost-storage/{data,}
cd ~/docker/outpost-storage

# compose.yml from this repository's deploy/ directory
cp /path/to/outpost-storage/deploy/compose.yml .

# .env, mode 0600. Never committed, never in the image.
umask 077
cat > .env <<'EOF'
OUTPOST_STORAGE_HMAC_KEY=<the hex key from step 0>
EOF
chmod 600 .env

# The image runs as distroless's nonroot user (uid 65532), but a freshly created
# directory belongs to you (uid 1000). SQLite then fails to create the database
# with a misleading error -- see below.
sudo chown -R 65532:65532 data/

docker compose up -d
docker compose logs --tail=20
```

Expect: `outpost-storage <version> listening on :8080 (schema v1, 1 migration(s) applied)`.
Migrations run on every boot and are idempotent.

### The ownership trap, because it reports the wrong thing

Skip the `chown` and the container crash-loops with:

```
opening database: connecting to database: unable to open database file: out of memory (14)
```

**"out of memory" is a lie.** `(14)` is `SQLITE_CANTOPEN`. SQLite cannot create
`outpost.db` because the bind mount is owned by uid 1000 and the process runs as
uid 65532. Nothing is out of memory, and the container's 128 MB limit is not the
problem — chasing memory will waste the afternoon.

Two ways to fix it, and the choice matters:

| Fix | Effect |
|---|---|
| `chown 65532:65532 data/` | Keeps the image nonroot. **Preferred.** |
| `user: "1000:1000"` in compose | Works, but gives the process your uid. **Avoid** — it discards the nonroot guarantee for a permissions convenience. |

The sibling stacks in `~/docker` do not override `user`, which is why this one
doesn't either.

### Ansible

The `lmorchard-homelab` side is a role that writes `compose.yml` and a 0600 `.env`
from vaulted secrets, matching how the other companion stacks are managed. Until
that role exists, the manual steps above are the record.

## Step 2 — the Caddy site on `aerostat02`

In `lmorchard-homelab/inventory/group_vars/web.yml`, add a site definition of
`type: proxy` for `outpost-storage.lmorchard.com` targeting
`myriad-docker:8099`, exactly like `feedspool.lmorchard.com`.

Then, on `myriad-docker`, confirm Caddy can reach it:

```sh
curl -sS http://127.0.0.1:8099/healthz
```

which should return `{"schema_version":1,"status":"ok",...}`.

**Do not use a `*.ts.net` hostname.** Covered above.

## Step 3 — verify from off-LAN, in this order

```sh
curl -sS https://outpost-storage.lmorchard.com/healthz
```

Then check the three things that are easy to get wrong and invisible when wrong:

| Check | Command | Expected |
|---|---|---|
| Shim is served | `curl -sS -D- -o/dev/null https://outpost-storage.lmorchard.com/client/shim.js` | `200`, `content-type: application/javascript` |
| `/metrics` is **not** public | `curl -sS -o/dev/null -w'%{http_code}\n' https://outpost-storage.lmorchard.com/metrics` | **`404`** |
| Unknown route shape | `curl -sS https://outpost-storage.lmorchard.com/api/n/nope/records` | `{"error":"not_found"}` |

`/metrics` returning `404` from the public internet is the check that matters. It
is allowed only from loopback, RFC1918, and the Tailscale CGNAT block. If it
returns `200` publicly, the source check has been defeated and record counts are
exposed — treat that as an incident, not a nit.

## Step 4 — Prometheus

Add an `outpost-storage` scrape target to `lmo-metrics` pointing at
`myriad-docker:8099`, stack `outpost-storage`. The `/metrics` endpoint is
private-only by source address, and Prometheus on `myriad-docker` qualifies.

## Step 5 — declare the namespace and mint invites

Only **after** steps 1–4 are green. See
[`NAMESPACE-wishlist.md`](NAMESPACE-wishlist.md):

```sh
outpost-storage namespace add wishlist \
  --schema schemas/wishlist-claim.json \
  --preset group-hidden-from-owner \
  --blind "Les Orchard" \
  --exclusive
```

Run this inside the container:

```sh
docker compose exec outpost-storage /outpost-storage namespace add wishlist …
```

**Verify the blind entry took the whole name.** This is not paranoia: the M5 bug
was a word-split that declared successfully with `--blind Demo` instead of
`--blind Demo Owner`, silently un-blinding the owner.

```sh
docker compose exec outpost-storage /outpost-storage namespace show wishlist
# blind_to:   Les Orchard        <-- the full name, not "Les"
```

Then mint one invite per giver and text them. The URL is the credential.

## Step 6 — take the shim live on the wishlist

The shim is referenced by the wishlist page. Two options, and the first is
cheaper:

1. **A single `<script defer src="https://outpost-storage.lmorchard.com/client/shim.js">`**
   in the wishlist's `layout.html`, guarded so it does nothing without a token.
   This is the current, shipped behaviour.
2. Bake it into `outpost-design` alongside the other shared assets. Only worth it
   if a second outpost wants the same overlay.

---

## Routine operations

```sh
# Is it up?
curl -sS https://outpost-storage.lmorchard.com/healthz

# Who has an invite?
docker compose exec outpost-storage /outpost-storage invite list wishlist

# Someone lost their link / their phone
docker compose exec outpost-storage /outpost-storage invite revoke <invite-id>
docker compose exec outpost-storage /outpost-storage invite create wishlist --name "Dave"
```

Revoking an invite also invalidates every token already issued from it — the
`TokenOwner` join checks both revocation columns. Revoking therefore genuinely
kills a lost phone, rather than only blocking new sign-ins.

## Upgrades

```sh
cd ~/docker/outpost-storage
docker compose pull
docker compose up -d
```

Migrations apply on boot. There is no separate migration step to forget.

## Backup

`./data/outpost.db` is a few hundred rows. It is already covered by the existing
Kopia snapshot of `/volume1/docker`. The file is safe to copy in isolation: item
and member identifiers are HMAC blinds, so a dump reveals no item, no person, and
no claim.

**Back up the HMAC key somewhere other than the same disk**, or the backup and the
key are lost together and the database is worthless.

## What would make this wrong

- **Two instances against one SQLite file.** The compose file assumes one. SQLite
  over a shared mount corrupts; if a second replica is ever wanted, that is a
  different database decision, not a compose tweak.
- **A reverse proxy that rewrites `RemoteAddr`.** `/metrics` trusts the transport
  address. If Caddy is ever put in front of the loopback port rather than proxying
  to it, every request arrives from the proxy and the source check becomes
  meaningless.
