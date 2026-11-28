#!/usr/bin/env bash
#
# install.sh: install or update the AuroraPro Store's engine on the server.
#
#   cd /opt/mediastack/store && sudo bash install.sh
#
# Run from the folder that holds src/ (the aurorapro-control tarball, unpacked
# here). It builds the engine, puts it in /usr/local/sbin/aurora-store,
# installs aurora-store.service, and updates /opt/mediastack/stack (the
# Store's hand-off) with a backup. It installs no app: that's
# "stack install <app>", after "stack review <app>".
#
# Safe to re-run. It prints names and steps, never a secret.

set -Eeuo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SRC="${SRC:-$HERE/src}"
STACK_DIR="${STACK_DIR:-/opt/mediastack}"
BIN=/usr/local/sbin/aurora-store
UNIT=/etc/systemd/system/aurora-store.service
SOCKET=/run/aurora-store/store.sock

say()  { printf '\n\033[1;36m== %s\033[0m\n' "$*"; }
ok()   { printf 'ok    %s\n' "$*"; }
warn() { printf '\033[1;33mWARN\033[0m  %s\n' "$*" >&2; }
die()  { printf '\033[1;31mFAIL\033[0m  %s\n' "$*" >&2; exit 1; }
trap 'die "stopped at line $LINENO: $BASH_COMMAND"' ERR

say "checks"
[[ $EUID -eq 0 ]] || die "run it as root: sudo bash install.sh"
[[ -f "$SRC/go.mod" && -f "$SRC/Dockerfile" ]] || die "no source in $SRC: unpack the tarball here first (tar -xzf /root/aurorapro-control-src.tar.gz)"
command -v docker >/dev/null 2>&1 && docker compose version >/dev/null 2>&1 || die "Docker with the compose plugin is needed"
[[ -f "$STACK_DIR/.env" && -f "$STACK_DIR/Caddyfile" ]] || die "no stack in $STACK_DIR"
grep -q '^import /etc/caddy/apps/\*\.caddy$' "$STACK_DIR/Caddyfile" || die "the Caddyfile doesn't import caddy-apps/*.caddy on a line of its own, so the Store can't add routes"
if [[ "$(docker ps --filter name=^caddy$ --filter status=running --format '{{.Names}}')" == caddy ]]; then
  ok "Caddy is running"
else
  warn "Caddy isn't running; installs will refuse until it is"
fi
ok "stack at $STACK_DIR"

# The live stack command must be a version this repo knows (or the new one),
# so a change made to it on the server isn't overwritten.
live_sha="$(sha256sum "$STACK_DIR/stack" 2>/dev/null | cut -d' ' -f1 || true)"
new_sha="$(sha256sum "$SRC/server/stack" | cut -d' ' -f1)"
if [[ -n "$live_sha" && "$live_sha" != "$new_sha" ]] && ! grep -q "^$live_sha " "$SRC/deploy/stack.known.sha256"; then
  if [[ "${STACK_FORCE:-0}" != 1 ]]; then
    die "$STACK_DIR/stack was changed on the server since this repo copied it. Bring that change into the repo first, or run again with STACK_FORCE=1 to replace it (a backup is kept)."
  fi
  warn "replacing a stack command this repo doesn't know (STACK_FORCE=1); the backup keeps it"
fi
ok "the stack command is one this repo knows"

say "build the engine"
docker build -q -t aurora-store:local "$SRC" >/dev/null
cid="$(docker create aurora-store:local)"
trap 'docker rm -f "$cid" >/dev/null 2>&1 || true; die "stopped at line $LINENO: $BASH_COMMAND"' ERR
docker cp -q "$cid:/aurora-store" "$BIN.new" 2>/dev/null || docker cp "$cid:/aurora-store" "$BIN.new" >/dev/null
docker rm "$cid" >/dev/null
trap 'die "stopped at line $LINENO: $BASH_COMMAND"' ERR
chmod 0755 "$BIN.new"
chown root:root "$BIN.new"
mv -f "$BIN.new" "$BIN"
ok "$BIN"

say "systemd unit"
if ! cmp -s "$SRC/deploy/aurora-store.service" "$UNIT" 2>/dev/null; then
  install -m 0644 "$SRC/deploy/aurora-store.service" "$UNIT"
  systemctl daemon-reload
  ok "installed $UNIT"
else
  ok "$UNIT unchanged"
fi
systemctl reset-failed aurora-store >/dev/null 2>&1 || true
systemctl enable aurora-store >/dev/null 2>&1
# A restart waits for an install that's running to finish, and the engine
# puts back anything an earlier stop cut off before it listens.
systemctl restart aurora-store
for _ in $(seq 1 120); do
  [[ -S "$SOCKET" ]] && break
  sleep 1
done
if [[ -S "$SOCKET" ]] && aurora-store list >/dev/null 2>&1; then
  ok "aurora-store is running"
else
  journalctl -u aurora-store -n 20 --no-pager >&2 || true
  die "aurora-store didn't start (systemctl status aurora-store)"
fi

say "the stack command"
new="$SRC/server/stack"
cur="$STACK_DIR/stack"
if cmp -s "$new" "$cur"; then
  ok "$cur unchanged"
else
  if [[ -f "$cur" ]]; then
    bak="$cur.bak.$(date +%Y%m%d-%H%M%S)"
    cp -p "$cur" "$bak"
    ok "backed up the old one to $bak"
  fi
  # Through a temporary file and mv, so a stack command already running
  # never reads a mix of old and new text.
  tmp="$(mktemp "$STACK_DIR/.stack.new.XXXXXX")"
  cat "$new" > "$tmp"
  chmod 0755 "$tmp"
  mv -f "$tmp" "$cur"
  ok "updated $cur"
fi
ln -sf "$cur" /usr/local/bin/stack
ok "/usr/local/bin/stack -> $cur"

say "the catalog"
aurora-store list

cat <<EOF

Done. Next:
  stack review bazarr     what installing Bazarr would do (changes nothing)
  stack install bazarr    the same review, then the install once you say yes
EOF
