# The invitation process

How a person goes from "never heard of this" to "signed in and claiming gifts,"
and the parts of that path that are easy to get wrong.

This is the canonical write-up. The wishlist repo links here rather than
restating it, because the mechanism is generic even when the first use is not.

---

## The model in one paragraph

A **namespace** is a declared store with a schema, a visibility preset, and a
site. A **member** is one person in it. An **invite** is a member's credential:
a long-lived URL that, when opened, exchanges itself for a token the browser
keeps. There is no password, no email, and no login form — **possessing the link
is being signed in.**

---

## Step 1 — declare the namespace (once per site)

Namespaces are created by hand, once, at deploy time.

```sh
outpost-storage namespace add wishlist \
  --schema schemas/wishlist-claim.json \
  --preset group-hidden-from-owner \
  --blind "Les Orchard" \
  --exclusive \
  --site-url https://wishlist.lmorchard.com/
```

Each flag is load-bearing:

| Flag | Why |
|---|---|
| `--schema` | Validated at declaration. A broken schema fails **now**, not on the first write. |
| `--preset` | The visibility rule. `group-hidden-from-owner` = every giver reads every claim, except anyone in the blind list. |
| `--blind` | **Takes the display name, not an id.** The operator never logs in, so at declaration time no member row for them exists. |
| `--exclusive` | One item, one giver. A second claim fails loudly with `409` rather than producing two gifts in two boxes. |
| `--site-url` | Where the exchange redirects, and the only origin that receives the token. **Without it the overlay cannot work.** |

Verify the blind entry took the whole name — this is not paranoia, a word-split
once silently un-blinded the operator:

```sh
outpost-storage namespace show wishlist | grep site_url
outpost-storage namespace show wishlist | grep blind_to
```

## Step 2 — mint one invite per person

```sh
outpost-storage invite create wishlist --name "Mom"
```

Output is a URL, one per line on stdout:

```
https://outpost-storage.lmorchard.com/i/<secret>
```

**The URL is the credential.** Text it. The secret is 128 bits and never
expires.

Useful flags:

- `--label "..."` — an operator-facing note ("Mom", "fixture-a"). Appears in
  `invite list`, never in the URL.
- `--code <word>` — an optional code word, disclosed separately. See
  [The code word](#the-code-word) below.

Everything except the URL goes to **stderr**, so `invite create ... > links.txt`
collects URLs and nothing else.

## Step 3 — what the giver experiences

1. **Taps the link.** A small page appears with their name already filled in —
   the name comes from the server, not the URL.
2. **Taps Continue.** The page exchanges the secret for a token.
3. **Lands on the site**, signed in. The header reads *"Claiming as Mom"*.
4. **Sees a control on every row**: *Claim this*, *Claimed*, or *Yours · release*.

No password, no form, no account. If they are on a new device later, the same
link works again — that is deliberate, because re-entry is the common case and
a self-consuming link would break every returning relative.

### What happens under the hood, and why it is shaped this way

The exchange happens on `outpost-storage.lmorchard.com`, but the token must end
up in **the site's** `localStorage` — and `localStorage` is per-origin. So the
exchange redirects to the site with the token in the URL **fragment**:

```
https://wishlist.lmorchard.com/#outpost_storage_token=<token>
```

A fragment is the right carrier because **browsers never send it to a server**:
not in the request, not in a `Referer`, not in an access log. The shim reads it,
stores it, and strips it with `replaceState` so it does not linger in the address
bar or history.

---

## The code word

Optional, and its purpose is commonly misunderstood.

**It is not a password.** The scheme is public, the keyspace is tiny, and a word
chosen by a relative does not resist guessing. Calling it a password is how it
acquires a reset flow, and a reset flow is the single worst thing to build here.

**Its job is identity disambiguation.** With no uniqueness guarantee, *"the link
says I'm Uncle Bob"* is something any sibling can assert. *"The link says I'm
Uncle Bob and I know this link's word"* is a claim only that link's holder can
press.

Rules, all of which exist to keep it from becoming a liability:

- **Per-invite, not per-member**, and communicated inside the URL only. A shared
  word means anyone can guess anyone's.
- **Never audited.** No endpoint, log, or metric that accepts a guess and reports
  yes or no. The operator knows the answer set; an audit endpoint turns them into
  a guessing oracle over a handful of words.
- **Never reset through a UI.** A code-word reset flow asks *does a claim exist,
  and whose* — precisely what the design withholds from the one person it blinds.
  Forgotten word → reissue the link, by text, as a single deliberate act.

---

## Managing invites

```sh
outpost-storage invite list wishlist          # who has one
outpost-storage invite revoke <invite-id>     # kill it
```

**Revoking an invite also invalidates every token already issued from it.** That
makes revoke a genuine kill switch for a lost phone, not merely a block on new
sign-ins.

Other things worth knowing:

- **Reissuing is normal.** A lost link is not an incident; mint a new one and
  revoke the old.
- **One link, many devices.** Each exchange mints an independent token, so a
  giver can be signed in on several devices and each is separately revocable.
- **A shared link is not a breach**, just an ambiguity. Two people holding one
  link are indistinguishable to the server, which is why a code word helps and
  why claiming state still self-corrects (everyone sees what is taken).

---

## Verifying a namespace before handing out links

Don't send real links until these hold. Two invites, one blinded and one not:

```sh
# The blinded viewer must get nothing, and must be indistinguishable from
# an unknown namespace.
curl -X POST -H "Authorization: Bearer $BLIND_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"item_ids":["<a real id from the page>"]}' \
  https://outpost-storage.lmorchard.com/api/n/wishlist/records/query
# expect: 404 {"error":"not_found"}

# A non-blind viewer must succeed, even when the namespace is empty.
curl -X POST -H "Authorization: Bearer $GIVER_TOKEN" ...
# expect: 200 {"items":[]}
```

That second check matters as much as the first. A blind denial alone is
indistinguishable from blanket denial of everything — the two failures look
identical and have opposite fixes.

Then revoke both test invites.

---

## Failure modes, and what each actually means

| You see | It means |
|---|---|
| Link says *"not valid"* | Unknown, revoked, or mistyped. Ask for a fresh one. |
| Continuously redirects in a loop | The namespace's `site_url` points at the service host rather than the site. Check `namespace show`. |
| Lands on the site but **no header badge** and no requests in the console | The site is not loading the shim, or `localStorage` has no token. Check the page carries `<script defer src=".../client/shim.js">`. |
| Header badge appears, **no claim controls** | The viewer is blind to the namespace (badge says `· no claim view`), or the rows resolved to no item ids. |
| *"Someone else claimed this first"* | Exactly what it says — another giver got there first. Nothing was overwritten. |
| *"This changed while you were looking at it"* | Your tab's view was stale. The write was refused rather than clobbering. It refreshes when you return to the tab. |
| Sign-in works, then silently stops | The invite was revoked, or the token was cleared. Re-tap the link. |

---

## Why this shape

The short version, for anyone who wonders why it is not just passwords:

- **No email** → no deliverability problem, no spam-folder mystery, no open relay
  on the operator's domain.
- **No registration** → the giver set is closed and known. Self-service signup
  for a family wishlist is a liability.
- **No password resets** → nothing to reset. Reissuing a link is one command.
- **Identity in the header** → so "am I signed in?" is never a question. Its
  absence was once indistinguishable from "signed in but seeing nothing," and
  those are opposite problems.

Full rationale, including the receiver-blinding design that this whole service
exists to serve, is in [`SPEC.md`](SPEC.md).
