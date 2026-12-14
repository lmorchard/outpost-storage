#!/bin/sh
# Seed a throwaway namespace for click-testing the claim overlay.
#
# This script deliberately creates ONLY `wishlist-demo`. It will not create or
# touch `wishlist`, because the whole point of the demo namespace is that the
# real one stays empty until real gifts are real (see docs/SPEC.md §12.2 — the
# development leak).
#
# Usage:
#   OUTPOST_STORAGE_HMAC_KEY=... OUTPOST_STORAGE_DB=/tmp/demo.db \
#     ./scripts/seed-demo.sh [--blind <display-name>]
#
# Prints one invite URL per line on stdout. Everything else goes to stderr, so
# the URLs can be piped into a file or a message without the noise.

set -eu

BIN="${BIN:-./outpost-storage}"
SCHEMA="${SCHEMA:-./schemas/wishlist-claim.json}"
DEMO_NS="wishlist-demo"
BLIND=""

while [ $# -gt 0 ]; do
    case "$1" in
        --blind)
            BLIND="${2:-}"
            [ -n "$BLIND" ] || { echo "--blind needs a display name" >&2; exit 2; }
            shift 2
            ;;
        *)
            echo "unknown argument: $1" >&2
            exit 2
            ;;
    esac
done

if [ ! -x "$BIN" ]; then
    echo "no executable at $BIN; build it first (make build) or set BIN=" >&2
    exit 1
fi

if [ -z "${OUTPOST_STORAGE_HMAC_KEY:-}" ]; then
    echo "OUTPOST_STORAGE_HMAC_KEY must be set" >&2
    exit 1
fi

# Declaring a namespace that already exists exits 4; treat that as fine so the
# script is safe to re-run.
#
# Arguments are built with `set --` rather than a string, because a blind name
# contains spaces ("Demo Owner"). An unquoted string splits it into
# `--blind Demo Owner`, and the namespace still declares successfully with the
# wrong blind entry — which silently un-blinds the owner. Same failure shape as
# the display-name bug in M4: a misconfiguration that reports success.
set -- --schema "$SCHEMA" --preset group-hidden-from-owner --exclusive
if [ -n "$BLIND" ]; then
    set -- "$@" --blind "$BLIND"
fi

# namespace add's confirmation goes to stderr, not stdout: this script's stdout
# contract is "one invite URL per line", so anything piping it gets only URLs.
if ! "$BIN" namespace add "$DEMO_NS" "$@" >&2; then
    echo "namespace $DEMO_NS already exists; reusing it" >&2
fi

# Three fixture givers, enough to exercise cross-giver visibility and the
# exclusivity race.
for name in "Demo Alice" "Demo Bob" "Demo Carol"; do
    slug=$(printf '%s' "$name" | tr '[:upper:] ' '[:lower:]-')
    if ! url=$("$BIN" invite create "$DEMO_NS" --name "$name" --label "fixture-$slug" 2>/dev/null); then
        echo "creating invite for $name failed" >&2
        continue
    fi
    printf '%s\n' "$url"
done

echo "" >&2
echo "Seeded $DEMO_NS. Open a wishlist preview page and append" >&2
echo "  ?storage=<the outpost-storage origin>" >&2
echo "to point the shim at this instance." >&2
echo "Nothing was written to the real 'wishlist' namespace." >&2
