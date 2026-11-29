#!/usr/bin/env bash
#
# install.sh: install or update the AuroraPro Store on the server: its engine
# and its page.
#
#   cd /opt/mediastack/store && sudo bash install.sh
#
# Run from the folder that holds src/ (the aurorapro-control tarball, unpacked
# here). It builds the engine and the page, puts them in /usr/local/sbin,
# installs aurora-store.service and aurora-store-page.service, makes the
# page's user and group, its settings and its socket folder, writes the page's
# Caddy route (caddy-apps/store.caddy) and updates /opt/mediastack/stack (the
# Store's hand-off) with a backup. It installs no app: that's
# "stack install <app>", after "stack review <app>".
#
# The page's settings hold the Tinyauth names allowed to use it. The first run
# asks for the name (typed twice, never shown), or takes the names from a
# root-only file, one per line:
#   PAGE_NAMES_FILE=/root/store-page-names bash install.sh
# Later runs keep the settings as they are; PAGE_NAMES_FILE, or
# PAGE_ASK_NAMES=1, replaces the names (the forms' key is kept).
#
# Safe to re-run. It prints names of files, services and steps, never a
# secret or a Tinyauth user name.

set -Eeuo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SRC="${SRC:-$HERE/src}"
STACK_DIR="${STACK_DIR:-/opt/mediastack}"
BIN=/usr/local/sbin/aurora-store
UNIT=/etc/systemd/system/aurora-store.service
SOCKET=/run/aurora-store/store.sock
GROUP=aurora-store
PAGE_USER=aurora-store-page
PAGE_BIN=/usr/local/sbin/aurora-store-page
PAGE_UNIT=/etc/systemd/system/aurora-store-page.service
PAGE_DIR=/var/lib/aurora-store-page
PAGE_SOCK_DIR=$PAGE_DIR/sock
PAGE_SOCKET=$PAGE_SOCK_DIR/page.sock
SETTINGS_DIR=/etc/aurora-store-page
SETTINGS=$SETTINGS_DIR/settings
ROUTE_NAME=store.caddy
TINYAUTH="${TINYAUTH_CONTAINER:-tinyauth}"
NAME_RE='^[A-Za-z0-9._@-]{1,64}$'
HOST_RE='^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$'

say()  { printf '\n\033[1;36m== %s\033[0m\n' "$*"; }
ok()   { printf 'ok    %s\n' "$*"; }
warn() { printf '\033[1;33mWARN\033[0m  %s\n' "$*" >&2; }
die()  { printf '\033[1;31mFAIL\033[0m  %s\n' "$*" >&2; rm -f "$BIN.new" "$PAGE_BIN.new" 2>/dev/null; exit 1; }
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

# One key from the stack's .env (the file holds secrets: only this key is read).
env_value() { grep -E "^$1=" "$STACK_DIR/.env" | tail -n 1 | cut -d= -f2- | tr -d '"'"'"'\r' || true; }
DOMAIN="$(env_value DOMAIN)"
[[ "$DOMAIN" =~ $HOST_RE ]] || die "DOMAIN in $STACK_DIR/.env isn't a plain domain name"
DASH_HOST="$(env_value DASH_HOST)"
if [[ -n "$DASH_HOST" && ! "$DASH_HOST" =~ $HOST_RE ]]; then
  warn "DASH_HOST in $STACK_DIR/.env isn't a plain host name; the page won't link to the dashboard"
  DASH_HOST=""
fi
ok "the page will be store.$DOMAIN"

# LoadCredential and the page's sandbox need a recent systemd.
sd="$(systemctl --version | awk 'NR == 1 {print $2}')"
[[ "$sd" =~ ^[0-9]+$ ]] && (( sd >= 250 )) || die "systemd 250 or later is needed for the page's sandbox (this is ${sd:-unknown})"
ok "systemd $sd"

# The page trusts Tinyauth's Remote-User, which is the same for local, OAuth
# and LDAP logins: Tinyauth must have local users only. This reads the names
# of its settings (never their values).
[[ -n "$(docker ps -aq --filter "name=^${TINYAUTH}\$")" ]] || die "no container named $TINYAUTH; set TINYAUTH_CONTAINER to Tinyauth's container name"
# Its arguments can hold values, so they're matched in bash, never passed on.
ta_names="$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$TINYAUTH" | cut -d= -f1)"
ta_args=" $(docker inspect -f '{{join .Config.Entrypoint " "}} {{join .Config.Cmd " "}}' "$TINYAUTH")"
shopt -s nocasematch
if grep -qiE '^(TINYAUTH_)?(OAUTH_PROVIDERS_|PROVIDERS_|LDAP_ADDRESS$|GITHUB_CLIENT_ID$|GOOGLE_CLIENT_ID$|GENERIC_CLIENT_ID$)' <<<"$ta_names" \
   || [[ "$ta_args" =~ [[:space:]]--?(oauth|ldap|providers)[.-] ]]; then
  die "Tinyauth has an OAuth or LDAP setting. The page accepts local Tinyauth users only (another login could carry the same name); take that setting out first."
fi
if grep -qiE '^(TINYAUTH_)?CONFIG_?FILE$' <<<"$ta_names" || [[ "$ta_args" =~ [[:space:]]--?config ]]; then
  [[ "${TINYAUTH_LOCAL_ONLY:-0}" == 1 ]] || die "Tinyauth reads a config file, which this can't check. If it has no oauth or ldap section, run again with TINYAUTH_LOCAL_ONLY=1."
  warn "Tinyauth reads a config file; taking your word that it has no oauth or ldap section"
fi
shopt -u nocasematch
unset ta_args
ok "Tinyauth has local users only"

# Caddy's container mounts the page's socket folder read-only (step 2.0):
# Docker made the folder when it recreated Caddy.
[[ -d "$PAGE_SOCK_DIR" && ! -L "$PAGE_SOCK_DIR" && ! -L "$PAGE_DIR" ]] || die "$PAGE_SOCK_DIR isn't there: Caddy's container (step 2.0) should have made it. Recreate Caddy from the stack's compose file first."
if docker inspect -f '{{range .Mounts}}{{.Source}} {{.Destination}} {{.RW}}{{println}}{{end}}' caddy 2>/dev/null | grep -qxF "$PAGE_SOCK_DIR $PAGE_SOCK_DIR false"; then
  ok "Caddy mounts $PAGE_SOCK_DIR read-only"
else
  die "Caddy's container doesn't mount $PAGE_SOCK_DIR read-only; recreate it from the stack's compose file (step 2.0) first"
fi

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

say "the page's settings"
# Root's alone; systemd hands the page a copy (LoadCredential). The names and
# the key are read into this script only and never printed.
install -d -o root -g root -m 0700 "$SETTINGS_DIR"
chown root:root "$SETTINGS_DIR"
chmod 0700 "$SETTINGS_DIR"
key=""
names=()
if [[ -f "$SETTINGS" ]]; then
  key="$(grep -E '^token_key=' "$SETTINGS" | head -n 1 | cut -d= -f2- || true)"
  mapfile -t names < <(grep -E '^allow=' "$SETTINGS" | cut -d= -f2- || true)
fi
ask_names() {
  local a b
  if [[ -n "${PAGE_NAMES_FILE:-}" ]]; then
    [[ -f "$PAGE_NAMES_FILE" && ! -L "$PAGE_NAMES_FILE" ]] || die "PAGE_NAMES_FILE isn't a regular file"
    [[ "$(stat -c %u "$PAGE_NAMES_FILE")" == 0 && -z "$(find "$PAGE_NAMES_FILE" -maxdepth 0 -perm /077)" ]] \
      || die "PAGE_NAMES_FILE must be root's alone (chown root and chmod 600 it)"
    mapfile -t names < <(sed -e 's/\r$//' -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//' "$PAGE_NAMES_FILE" | grep -vE '^(#|$)' || true)
  else
    [[ -t 0 ]] || die "no terminal to ask for the Tinyauth name: run it in a terminal, or set PAGE_NAMES_FILE"
    read -r -s -p "Your Tinyauth user name, for the Store page (not shown): " a; echo >&2
    read -r -s -p "The same name again: " b; echo >&2
    [[ "$a" == "$b" ]] || die "the two didn't match; nothing was changed"
    names=("$a")
  fi
}
if [[ -n "${PAGE_NAMES_FILE:-}" || "${PAGE_ASK_NAMES:-0}" == 1 || ${#names[@]} -eq 0 ]]; then
  ask_names
  names_new=1
fi
(( ${#names[@]} > 0 )) || die "no Tinyauth name given: nobody could use the page"
for n in "${names[@]}"; do
  [[ "$n" =~ $NAME_RE ]] || die "a Tinyauth name must be 1 to 64 letters, digits and ._@- (one didn't fit; it isn't shown)"
done
# Each name should be one of Tinyauth's users. Its users come from its
# settings (TINYAUTH_AUTH_USERS or USERS: user:hash, comma-separated); only
# the user part is compared, nothing is printed.
mapfile -t ta_users < <(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$TINYAUTH" | grep -E '^(TINYAUTH_AUTH_USERS|USERS)=' | tail -n 1 | cut -d= -f2- | tr ',' '\n' | cut -d: -f1 || true)
if (( ${#ta_users[@]} > 0 )) && [[ -n "${ta_users[0]}" ]]; then
  for n in "${names[@]}"; do
    found=0
    for u in "${ta_users[@]}"; do [[ "$u" == "$n" ]] && found=1; done
    (( found )) || die "a name you gave isn't one of Tinyauth's users (it isn't shown); check it and run again"
  done
  ok "every name is one of Tinyauth's users"
else
  warn "couldn't read Tinyauth's user list (a users file?), so the names weren't checked against it"
fi
unset ta_users
key_state="kept"
if [[ ! "$key" =~ ^[0-9a-f]{64,}$ ]]; then
  key="$(head -c 32 /dev/urandom | od -An -v -tx1 | tr -d ' \n')"
  [[ "$key" =~ ^[0-9a-f]{64}$ ]] || die "couldn't make a random key"
  key_state="new"
fi
tmp="$(mktemp "$SETTINGS_DIR/.settings.XXXXXX")"
{
  echo "# The Store page's settings (aurora-store-page). Root only: systemd hands"
  echo "# the page a copy (LoadCredential). Written by install.sh; re-run it to"
  echo "# change the names (PAGE_NAMES_FILE or PAGE_ASK_NAMES=1)."
  echo "domain=$DOMAIN"
  [[ -n "$DASH_HOST" ]] && echo "dashboard=$DASH_HOST"
  for n in "${names[@]}"; do echo "allow=$n"; done
  echo "token_key=$key"
} > "$tmp"
chmod 0600 "$tmp"
if cmp -s "$tmp" "$SETTINGS"; then
  rm -f "$tmp"
else
  mv -f "$tmp" "$SETTINGS"
fi
unset key
if [[ "${names_new:-0}" == 1 ]]; then names_word="new"; else names_word="kept"; fi
ok "$SETTINGS: ${#names[@]} allowed name(s) ($names_word), the forms' key ($key_state)"

say "build the engine and the page"
docker build -q -t aurora-store:local "$SRC" >/dev/null
cid="$(docker create aurora-store:local)"
trap 'docker rm -f "$cid" >/dev/null 2>&1 || true; die "stopped at line $LINENO: $BASH_COMMAND"' ERR
for b in "$BIN" "$PAGE_BIN"; do
  docker cp -q "$cid:/$(basename "$b")" "$b.new" 2>/dev/null || docker cp "$cid:/$(basename "$b")" "$b.new" >/dev/null
done
docker rm "$cid" >/dev/null
trap 'die "stopped at line $LINENO: $BASH_COMMAND"' ERR
for b in "$BIN" "$PAGE_BIN"; do
  chmod 0755 "$b.new"
  chown root:root "$b.new"
done
ok "built $(basename "$BIN") and $(basename "$PAGE_BIN")"

say "the page's user and group"
# The engine's socket is root:$GROUP 0660; the page's user is in that group.
if getent group "$GROUP" >/dev/null; then
  ok "group $GROUP"
else
  groupadd --system "$GROUP"
  ok "made group $GROUP"
fi
if id -u "$PAGE_USER" >/dev/null 2>&1; then
  usermod -a -G "$GROUP" "$PAGE_USER"
  ok "user $PAGE_USER"
else
  useradd --system --user-group --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin \
    --comment "AuroraPro Store page" --groups "$GROUP" "$PAGE_USER"
  ok "made user $PAGE_USER"
fi
page_uid="$(id -u "$PAGE_USER")"
(( page_uid > 0 && page_uid < 1000 )) || die "$PAGE_USER (uid $page_uid) isn't a system user"
page_groups="$(id -nG "$PAGE_USER" | tr ' ' '\n' | sort | tr '\n' ' ')"
[[ "$page_groups" == "$GROUP $PAGE_USER " ]] || die "$PAGE_USER is in other groups too ($page_groups); it may be in $GROUP and its own only"
ok "$PAGE_USER is in $GROUP and its own group only"

say "the engine"
mv -f "$BIN.new" "$BIN"
ok "$BIN"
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
sock_mode="$(stat -c '%a %U:%G' "$SOCKET")"
[[ "$sock_mode" == "660 root:$GROUP" ]] || die "the engine's socket is $sock_mode, not 660 root:$GROUP"
ok "the engine's socket is 660 root:$GROUP"

say "the page"
# The socket folder Docker made for Caddy's mount (root 0755) becomes the
# page's own, 0700. It's changed in place, never removed: Caddy's bind mount
# would keep the old one.
chown root:root "$PAGE_DIR"
chmod 0755 "$PAGE_DIR"
chown "$PAGE_USER:$PAGE_USER" "$PAGE_SOCK_DIR"
chmod 0700 "$PAGE_SOCK_DIR"
ok "$PAGE_SOCK_DIR is $(stat -c '%a %U' "$PAGE_SOCK_DIR")"
mv -f "$PAGE_BIN.new" "$PAGE_BIN"
ok "$PAGE_BIN"
if ! cmp -s "$SRC/deploy/aurora-store-page.service" "$PAGE_UNIT" 2>/dev/null; then
  install -m 0644 "$SRC/deploy/aurora-store-page.service" "$PAGE_UNIT"
  systemctl daemon-reload
  ok "installed $PAGE_UNIT"
else
  ok "$PAGE_UNIT unchanged"
fi
systemctl reset-failed aurora-store-page >/dev/null 2>&1 || true
systemctl enable aurora-store-page >/dev/null 2>&1
systemctl restart aurora-store-page
for _ in $(seq 1 30); do
  [[ -S "$PAGE_SOCKET" ]] && break
  sleep 1
done
if [[ -S "$PAGE_SOCKET" ]] && systemctl is-active --quiet aurora-store-page; then
  ok "aurora-store-page is running"
else
  journalctl -u aurora-store-page -n 20 --no-pager >&2 || true
  die "aurora-store-page didn't start (systemctl status aurora-store-page)"
fi
# Asked straight on its socket (root can open it, as Caddy does): no name is
# refused; an allowed one gets the catalog, which the page asks the engine
# for. The name goes to curl through a pipe, never on its command line.
code="$(curl -s -o /dev/null -m 10 -w '%{http_code}' --unix-socket "$PAGE_SOCKET" "http://store.$DOMAIN/" || true)"
[[ "$code" == 403 ]] || die "the page answered $code to a request with no name (403 expected)"
ok "no name: 403"
code="$(printf 'Remote-User: %s\n' "${names[0]}" | curl -s -o /dev/null -m 20 -w '%{http_code}' -H @- --unix-socket "$PAGE_SOCKET" "http://store.$DOMAIN/" || true)"
[[ "$code" == 200 ]] || die "the page answered $code to an allowed name (200 expected; journalctl -u aurora-store-page)"
ok "an allowed name: 200, with the catalog from the engine"
unset names

say "the page's route"
route="$STACK_DIR/caddy-apps/$ROUTE_NAME"
if cmp -s "$SRC/deploy/$ROUTE_NAME" "$route"; then
  ok "$route unchanged"
elif [[ "$(docker ps --filter name=^caddy$ --filter status=running --format '{{.Names}}')" != caddy ]]; then
  warn "Caddy isn't running, so $route wasn't written; run this again once it is"
else
  bak=""
  if [[ -f "$route" ]]; then
    bak="$route.bak.$(date +%Y%m%d-%H%M%S)"
    cp -p "$route" "$bak"
    ok "backed up the old one to $bak"
  fi
  put_back() { if [[ -n "$bak" ]]; then cp -p "$bak" "$route"; else rm -f "$route"; fi; }
  tmp="$(mktemp "$STACK_DIR/caddy-apps/.store-route.XXXXXX")"
  cat "$SRC/deploy/$ROUTE_NAME" > "$tmp"
  chmod 0644 "$tmp"
  mv -f "$tmp" "$route"
  if ! docker exec caddy caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile >/dev/null 2>&1; then
    put_back
    die "Caddy refused the config with the page's route, so it was taken back out (see why: docker exec caddy caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile)"
  fi
  if ! docker exec caddy caddy reload --config /etc/caddy/Caddyfile --adapter caddyfile >/dev/null 2>&1; then
    put_back
    die "Caddy didn't reload with the page's route (it keeps the config it had); the route was taken back out"
  fi
  ok "wrote $route; Caddy reloaded"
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

Done. The Store page is at https://store.$DOMAIN (behind Tinyauth). On the server:
  stack review bazarr     what installing Bazarr would do (changes nothing)
  stack install bazarr    the same review, then the install once you say yes
EOF
