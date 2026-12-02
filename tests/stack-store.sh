#!/usr/bin/env bash
# Tests server/stack's hand-off of Store apps to aurora-store, with a fake
# aurora-store on PATH and a throwaway stack folder. Built-in apps are left to
# their own code and not run here. Run as root (stack refuses otherwise):
#   bash tests/stack-store.sh
set -Eeuo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf -- "$tmp"' EXIT
mkdir -p "$tmp/stack" "$tmp/bin"
printf 'COMPOSE_PROFILES=proxy\nAPPDATA=%s/appdata\nPUID=1\nPGID=1\n' "$tmp" > "$tmp/stack/.env"

# The fake engine: lists one catalog app and one installed draft (as
# aurora-store list does, after the catalog), and records every call.
cat > "$tmp/bin/aurora-store" <<'EOF'
#!/usr/bin/env bash
echo "$*" >> "$FAKE_LOG"
case "$1" in
  list)
    echo "bazarr   off   Finds and downloads subtitles."
    echo "freshrss on    Installed from a draft on the Store page (lscr.io/linuxserver/freshrss:latest)"
    # FAKE_INF: an App ID an awk could read as a number (busybox's finds
    # "inf" unequal to itself, compared as one).
    if [[ -n "${FAKE_INF:-}" ]]; then echo "inf      off   An app named like a number."; fi
    # FAKE_LONG: a list long enough that anything leaving the pipe at its
    # first match makes the writer before it die of SIGPIPE.
    if [[ -n "${FAKE_LONG:-}" ]]; then
      for i in $(seq 1 20000); do echo "app$i off   Another app."; done
    fi ;;
esac
EOF
chmod +x "$tmp/bin/aurora-store"
export FAKE_LOG="$tmp/calls"

fails=0
# A stack call that's refused must reach its check (a FAIL line), not end the
# script under set -e: each call in its own if, or with || true.
run() { STACK_DIR="$tmp/stack" PATH="$tmp/bin:$PATH" bash "$here/server/stack" "$@"; }
check() { # check <name> <condition...>
  local name="$1"; shift
  if "$@"; then echo "ok   $name"; else echo "FAIL $name"; fails=$((fails + 1)); fi
}
last_call() { tail -n 1 "$FAKE_LOG" 2>/dev/null; }

out="$(run list 2>&1)" || true
check "list shows the Store's apps" grep -q "bazarr   off" <<<"$out"
check "list keeps the built-ins" grep -q "^plex " <<<"$out"
check "list shows an installed draft" grep -q "^freshrss on " <<<"$out"

: > "$FAKE_LOG"
run install bazarr --subdomain subs --yes >/dev/null 2>&1 || true
check "install hands a Store app to the engine, with its settings" test "$(last_call)" = "install bazarr --subdomain subs --yes"

: > "$FAKE_LOG"
run remove bazarr --yes >/dev/null 2>&1 || true
check "remove hands it over" test "$(last_call)" = "remove bazarr --yes"

: > "$FAKE_LOG"
run undo bazarr >/dev/null 2>&1 || true
check "undo is the engine's remove" test "$(last_call)" = "remove bazarr"

: > "$FAKE_LOG"
run review bazarr --group Download >/dev/null 2>&1 || true
check "review hands it over" test "$(last_call)" = "review bazarr --group Download"

: > "$FAKE_LOG"
# A Store app near the top of a long list is still a Store app (stack's
# check used to leave the pipe at its first match, under pipefail).
if FAKE_LONG=1 run review bazarr >/dev/null 2>&1; then r=passed; else r=refused; fi
check "a Store app is found at the top of a long list" test "$r $(last_call)" = "passed review bazarr"
: > "$FAKE_LOG"
if FAKE_LONG=1 run review app20000 >/dev/null 2>&1; then r=passed; else r=refused; fi
check "and at its end" test "$r $(last_call)" = "passed review app20000"

# Only an App ID the engine lists, exactly: no pattern, no escape.
: > "$FAKE_LOG"
for name in 'b.zarr' '.*' 'bazar\x72' 'bazarr\' '[b]azarr' 'bazarr ' 'BAZARR'; do
  if run review "$name" >/dev/null 2>&1; then r=passed; else r=refused; fi
  check "review refuses ${name@Q}, which isn't a Store app's App ID" test "$r" = refused
done
check "and none of them reaches the engine's review" bash -c "! grep -q '^review' '$FAKE_LOG'"
if FAKE_INF=1 run review inf >/dev/null 2>&1; then r=passed; else r=refused; fi
check "an App ID like a number (inf) is found, as a name" test "$r $(last_call)" = "passed review inf"

: > "$FAKE_LOG"
if run install portainer >/dev/null 2>&1; then r=passed; else r=refused; fi
check "an app in neither list is refused" test "$r" = refused
check "and never reaches the engine's install" bash -c "! grep -q '^install' '$FAKE_LOG'"

if run review plex >/dev/null 2>&1; then r=passed; else r=refused; fi
check "review is for Store apps only" test "$r" = refused

# An installed draft: undo reaches the engine's remove; an install or a
# review goes to the engine, which says drafts are installed on the page.
: > "$FAKE_LOG"
run undo freshrss --yes >/dev/null 2>&1 || true
check "undo reaches an installed draft" test "$(last_call)" = "remove freshrss --yes"
: > "$FAKE_LOG"
run install freshrss >/dev/null 2>&1 || true
check "an install of a draft is the engine's to refuse" test "$(last_call)" = "install freshrss"

# Without the Store: Store apps are unknown, and list still works.
rm "$tmp/bin/aurora-store"
if run install bazarr >/dev/null 2>&1; then r=passed; else r=refused; fi
check "without the Store, bazarr is unknown" test "$r" = refused
out="$(run list 2>&1)" || true
check "without the Store, list still works" bash -c "grep -q '^plex ' <<<\"\$1\" && ! grep -q 'Store apps' <<<\"\$1\"" _ "$out"

if ((fails)); then echo "$fails failed"; exit 1; fi
echo "all passed"
