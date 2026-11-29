#!/usr/bin/env bash
#
# install.sh: install or update the AuroraPro Store on the server: its engine
# and its page.
#
#   cd /opt/mediastack/store && sudo bash install.sh
#
# Run from the folder that holds src/ (the aurorapro-control tarball, unpacked
# here). It builds the engine and the page, puts them in /usr/local/sbin,
# installs aurora-store.service, aurora-store-page.service and its socket
# unit, makes the page's user and group and its settings, writes the page's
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
PAGE_SOCKET_UNIT=/etc/systemd/system/aurora-store-page.socket
PAGE_DIR=/var/lib/aurora-store-page
PAGE_SOCK_DIR=$PAGE_DIR/sock
PAGE_SOCKET=$PAGE_SOCK_DIR/page.sock
SETTINGS_DIR=/etc/aurora-store-page
SETTINGS=$SETTINGS_DIR/settings
ROUTE_NAME=store.caddy
TINYAUTH=tinyauth # the engine checks this container's settings too (aurora-store serve -tinyauth)
SCRATCH_NAME=.store-page-check # install.sh's own scratch folder in caddy-apps, as the engine's review has one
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
# and LDAP logins: Tinyauth must have local users only. The engine checks this
# too, at its start and every hour, and answers the page nothing otherwise.
# Docker prints the names of Tinyauth's settings and flags only (the same
# templates as the engine's api.Tinyauth): no value leaves Docker.
[[ -n "$(docker ps -aq --filter "name=^${TINYAUTH}\$")" ]] || die "no container named $TINYAUTH: the page needs Tinyauth, under that name"
ta_names="$(docker inspect --type container --format '{{range .Config.Env}}{{index (split . "=") 0}}{{println}}{{end}}' "$TINYAUTH")"
ta_names+=$'\n'"$(docker inspect --type container --format '{{range .Config.Entrypoint}}{{if eq (printf "%.1s" .) "-"}}{{index (split . "=") 0}}{{println}}{{end}}{{end}}{{range .Config.Cmd}}{{if eq (printf "%.1s" .) "-"}}{{index (split . "=") 0}}{{println}}{{end}}{{end}}' "$TINYAUTH")"
if grep -qiE '^(TINYAUTH_)?(OAUTH_PROVIDERS_|PROVIDERS_|LDAP_|GITHUB_CLIENT_ID$|GOOGLE_CLIENT_ID$|GENERIC_CLIENT_ID$)|^--?(oauth|ldap|providers)[.-]' <<<"$ta_names"; then
  die "Tinyauth has an OAuth or LDAP setting. The page accepts local Tinyauth users only (another login could carry the same name); take that setting out first."
fi
if grep -qiE '^(TINYAUTH_)?CONFIG_?FILE$|^--?config' <<<"$ta_names"; then
  die "Tinyauth reads a config file, whose settings neither this nor the engine can check, so the page would stay off; give Tinyauth its settings by environment instead."
fi
ok "Tinyauth has local users only"

# Caddy's container mounts the page's socket folder read-only (step 2.0):
# Docker made the folder when it recreated Caddy.
[[ -d "$PAGE_SOCK_DIR" && ! -L "$PAGE_SOCK_DIR" && ! -L "$PAGE_DIR" ]] || die "$PAGE_SOCK_DIR isn't there: Caddy's container (step 2.0) should have made it. Recreate Caddy from the stack's compose file first."
if docker inspect -f '{{range .Mounts}}{{.Source}} {{.Destination}} {{.RW}}{{println}}{{end}}' caddy 2>/dev/null | grep -qxF "$PAGE_SOCK_DIR $PAGE_SOCK_DIR false"; then
  ok "Caddy mounts $PAGE_SOCK_DIR read-only"
else
  die "Caddy's container doesn't mount $PAGE_SOCK_DIR read-only; recreate it from the stack's compose file (step 2.0) first"
fi
# The page's socket is root's, 0600 (systemd makes it), and the review's
# scratch copy of the routes is root's 0700: Caddy must run as root, with
# the usual capabilities.
IFS='|' read -r caddy_user caddy_drop < <(docker inspect -f '{{.Config.User}}|{{.HostConfig.CapDrop}}' caddy)
case "$caddy_user" in
  "" | root | 0 | root:root | 0:0 | root:0 | 0:root) ;;
  *) die "Caddy's container runs as user $caddy_user; it must run as root to open the page's socket" ;;
esac
if [[ "${caddy_drop^^}" =~ (^|[^A-Z_])(ALL|DAC_OVERRIDE|CAP_DAC_OVERRIDE)([^A-Z_]|$) ]]; then
  die "Caddy's container drops $caddy_drop; it needs root's DAC_OVERRIDE to open the page's socket"
fi
ok "Caddy runs as root"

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
# >>> read_settings: reads the file as the page does (store/page ParseSettings):
# one key=value a line, spaces around both trimmed, # comments, "allow" one
# name a line or a comma list. A test holds the two to the same answers.
read_settings() { # read_settings <file>: sets set_names (array) and set_key
  local line key val n
  set_names=()
  set_key=""
  while IFS= read -r line || [[ -n "$line" ]]; do
    line="${line#"${line%%[![:space:]]*}"}"
    line="${line%"${line##*[![:space:]]}"}"
    [[ -z "$line" || "$line" == \#* || "$line" != *=* ]] && continue
    key="${line%%=*}"
    val="${line#*=}"
    key="${key%"${key##*[![:space:]]}"}"
    val="${val#"${val%%[![:space:]]*}"}"
    case "$key" in
      token_key) [[ -z "$set_key" ]] && set_key="$val" ;;
      allow)
        while :; do
          n="${val%%,*}"
          n="${n#"${n%%[![:space:]]*}"}"
          n="${n%"${n##*[![:space:]]}"}"
          set_names+=("$n")
          [[ "$val" == *,* ]] || break
          val="${val#*,}"
        done
        ;;
    esac
  done < "$1"
}
# <<< read_settings
key=""
names=()
if [[ -f "$SETTINGS" ]]; then
  read_settings "$SETTINGS"
  key="$set_key"
  names=("${set_names[@]}")
  unset set_key set_names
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
unique=()
for n in "${names[@]}"; do
  [[ "$n" =~ $NAME_RE ]] || die "a Tinyauth name must be 1 to 64 letters, digits and ._@- (one didn't fit; it isn't shown)"
  dup=0
  for u in "${unique[@]}"; do [[ "$u" == "$n" ]] && dup=1; done
  (( dup )) || unique+=("$n")
done
names=("${unique[@]}")
unset unique
# Each name should be one of Tinyauth's users. Its users come from its
# settings (TINYAUTH_AUTH_USERS or USERS: user:hash, comma-separated); Docker
# prints the user part of each and nothing else, and nothing is printed here.
# The value is put back together on "=" (an "="-padded secret mustn't cut the
# list short). A test runs this template.
mapfile -t ta_users < <(docker inspect --type container --format '{{range .Config.Env}}{{$kv := split . "="}}{{if or (eq (index $kv 0) "TINYAUTH_AUTH_USERS") (eq (index $kv 0) "USERS")}}{{range split (join (slice $kv 1) "=") ","}}{{index (split . ":") 0}}{{println}}{{end}}{{end}}{{end}}' "$TINYAUTH" || true)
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
# Anyone in $GROUP can open the engine's socket (the engine still answers
# only root and $PAGE_USER): nobody else may be in it, as a member or by
# their own primary group.
group_members="$(getent group "$GROUP" | cut -d: -f4)"
[[ "$group_members" == "$PAGE_USER" ]] || die "group $GROUP has members besides $PAGE_USER ($group_members); take them out (gpasswd -d <user> $GROUP)"
group_gid="$(getent group "$GROUP" | cut -d: -f3)"
primary="$(awk -F: -v g="$group_gid" '$4 == g {print $1}' /etc/passwd | tr '\n' ' ')"
[[ -z "$primary" ]] || die "users have $GROUP as their own group ($primary); only $PAGE_USER may be in it"
ok "$GROUP has $PAGE_USER only"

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
# The socket folder Docker made for Caddy's mount stays root's, 0755: systemd
# makes the page's socket in it (aurora-store-page.socket, root 0600) and
# hands it to the page, which writes nowhere. The folder is never removed:
# Caddy's bind mount would keep the old one.
chown root:root "$PAGE_DIR" "$PAGE_SOCK_DIR"
chmod 0755 "$PAGE_DIR" "$PAGE_SOCK_DIR"
ok "$PAGE_SOCK_DIR is $(stat -c '%a %U:%G' "$PAGE_SOCK_DIR")"
mv -f "$PAGE_BIN.new" "$PAGE_BIN"
ok "$PAGE_BIN"
units_changed=0
for pair in "aurora-store-page.service:$PAGE_UNIT" "aurora-store-page.socket:$PAGE_SOCKET_UNIT"; do
  src="$SRC/deploy/${pair%%:*}"
  dst="${pair#*:}"
  if cmp -s "$src" "$dst" 2>/dev/null; then
    ok "$dst unchanged"
  else
    install -m 0644 "$src" "$dst"
    units_changed=1
    ok "installed $dst"
  fi
done
(( units_changed )) && systemctl daemon-reload
systemctl stop aurora-store-page.service aurora-store-page.socket >/dev/null 2>&1 || true
# A socket systemd didn't make (none should be there) goes before it makes its own.
[[ -S "$PAGE_SOCKET" || -L "$PAGE_SOCKET" ]] && rm -f "$PAGE_SOCKET"
systemctl reset-failed aurora-store-page.service aurora-store-page.socket >/dev/null 2>&1 || true
systemctl enable aurora-store-page.socket aurora-store-page.service >/dev/null 2>&1
systemctl start aurora-store-page.socket aurora-store-page.service
for _ in $(seq 1 30); do
  systemctl is-active --quiet aurora-store-page.service && break
  sleep 1
done
if systemctl is-active --quiet aurora-store-page.socket && systemctl is-active --quiet aurora-store-page.service; then
  ok "aurora-store-page is running"
else
  journalctl -u aurora-store-page -n 20 --no-pager >&2 || true
  die "aurora-store-page didn't start (systemctl status aurora-store-page.socket aurora-store-page)"
fi
sock_mode="$(stat -c '%a %U:%G' "$PAGE_SOCKET")"
[[ "$sock_mode" == "600 root:root" ]] || die "the page's socket is $sock_mode, not 600 root:root"
ok "the page's socket is 600 root:root (systemd's)"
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
  # First a scratch copy, as the engine's review does: the Caddyfile importing
  # a copy of caddy-apps with the new route, in a root-only folder Caddy's
  # "import *.caddy" doesn't reach. Nothing Caddy serves changes until it
  # passes.
  scratch="$STACK_DIR/caddy-apps/$SCRATCH_NAME"
  rm -rf "$scratch"
  mkdir -m 0700 "$scratch"
  trap 'rm -rf "$scratch"; die "stopped at line $LINENO: $BASH_COMMAND"' ERR
  [[ "$(grep -c '^import /etc/caddy/apps/\*\.caddy$' "$STACK_DIR/Caddyfile")" == 1 ]] || die "the Caddyfile must import caddy-apps/*.caddy exactly once"
  sed "s#^import /etc/caddy/apps/\*\.caddy\$#import /etc/caddy/apps/$SCRATCH_NAME/*.caddy#" "$STACK_DIR/Caddyfile" > "$scratch/Caddyfile"
  for f in "$STACK_DIR"/caddy-apps/*.caddy; do
    [[ -f "$f" && "$f" != "$route" ]] && cp "$f" "$scratch/"
  done
  cp "$SRC/deploy/$ROUTE_NAME" "$scratch/$ROUTE_NAME"
  chmod 0600 "$scratch"/*
  valid=1
  docker exec caddy caddy validate --config "/etc/caddy/apps/$SCRATCH_NAME/Caddyfile" --adapter caddyfile >/dev/null 2>&1 || valid=0
  rm -rf "$scratch"
  trap 'die "stopped at line $LINENO: $BASH_COMMAND"' ERR
  (( valid )) || die "Caddy refused the config with the page's route, so nothing was changed. (Its reason isn't shown: it can quote the stack's settings.)"
  ok "Caddy takes the config with the page's route (checked on a scratch copy)"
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

say "the dashboard's Store tile"
# >>> store_tile: the Store's card on the dashboard (Homepage's services.yaml),
# in the "Run the server" group, between marker lines, the way the stack
# command adds its cards, and found as stack finds the file. Its widget reads
# the page's two counts at https://store.<domain>/api/summary, which Caddy and
# the page answer without a login. store_tile changes nothing unless the card
# is missing or out of date; it backs the file up first, writes it through
# itself (its owner and mode stay, as stack's cards do), and puts it back if
# the write doesn't come out as meant. The file's folder is the apps' user's
# (Homepage's container writes there), so the file is read and written as
# that user (tile_as_owner): a link swapped in mid-run can't make root read
# or write anything that user couldn't. Root's own copies (the file as read,
# the backup) stay in the 0700 backups folder. A test runs these functions.
TILE_GROUP="Run the server"
TILE_BEGIN="# aurora-store:tile begin"
TILE_END="# aurora-store:tile end"
# tile_services_yaml <stack dir>: services.yaml's path, as stack works it out
# (its env_get: the first APPDATA= line of the stack's .env, as written).
tile_services_yaml() {
  local appdata
  appdata="$({ sed -n 's/^APPDATA=//p' "$1/.env" 2>/dev/null || true; } | head -n1)"
  [[ -n "$appdata" ]] && printf '%s/homepage/services.yaml\n' "$appdata"
  return 0
}
# tile_card <indent> <domain>: the card, between its markers.
tile_card() {
  local i="$1" d="$2"
  printf '%s\n' "$i$TILE_BEGIN" "$i- Store:" "$i    icon: mdi-storefront" "$i    href: https://store.$d" \
    "$i    description: Install apps from the catalog" "$i    widget:" "$i      type: customapi" \
    "$i      url: https://store.$d/api/summary" "$i      refreshInterval: 30000" "$i      mappings:" \
    "$i        - field: installed" "$i          label: Installed" "$i        - field: catalog" \
    "$i          label: Catalog" "$i$TILE_END"
}
# tile_owner <file>: the uid:gid that owns the file's folder.
tile_owner() { stat -c '%u:%g' "${1%/*}"; }
# tile_unsafe_above <folder>: the first folder above <folder> that isn't
# root's, is a link, or that group or others may write in (printed), up to
# /; nothing when every one is root's alone to change.
tile_unsafe_above() {
  local d="${1%/*}" o m t
  [[ "$1" == /* ]] || { printf '%s\n' "$1"; return 0; } # a relative path: nothing above it is known
  while :; do
    [[ -n "$d" ]] || d=/
    IFS='|' read -r o m t < <(stat -c '%u|%a|%F' "$d" 2>/dev/null || echo '-|777|unknown')
    if [[ "$o" != 0 || "$t" != directory ]] || (( 8#$m & 8#022 )); then
      printf '%s\n' "$d"
      return 0
    fi
    [[ "$d" != / ]] || return 0
    d="${d%/*}"
  done
}
# The children that read and write the file get nothing of this shell's: a
# clean environment (a minimal PATH, no TERM and the like), a new session
# with no terminal (setsid, which waits for them), stdin from the file they
# are given only, and no stderr.
TILE_PATH=/usr/sbin:/usr/bin:/sbin:/bin
# tile_as_owner <file> <command...>: the command as the owner of the file's
# folder; in a folder of root's, as root.
tile_as_owner() {
  local own
  own="$(tile_owner "$1")"
  if [[ "$own" == 0:* ]]; then
    env -i PATH="$TILE_PATH" setsid -w "${@:2}" 2>/dev/null
  else
    setpriv --reuid="${own%%:*}" --regid="${own#*:}" --clear-groups -- env -i PATH="$TILE_PATH" setsid -w "${@:2}" 2>/dev/null
  fi
}
# tile_read <file>: the file, read as its folder's owner (to stdout): a
# plain file only, at most TILE_MAX+1 bytes, within 30 s, so a device or a
# pipe swapped in can neither fill root's disk nor hold install.sh up.
TILE_MAX=1048576
tile_read() {
  tile_as_owner "$1" timeout 30 sh -c '[ -f "$1" ] && [ ! -L "$1" ] && exec head -c "$2" "$1"' sh "$1" "$((TILE_MAX + 1))" < /dev/null
}
# tile_copy_in <from> <file>: <from> (root's, read by this shell) written
# through <file> as its folder's owner, within 30 s. tile_write is the
# card's write (a test swaps it for a failing one), tile_put_back the
# put-back's.
tile_copy_in() { tile_as_owner "$2" timeout 30 sh -c 'cat > "$1"' sh "$2" < "$1" > /dev/null; }
tile_write() { tile_copy_in "$1" "$2"; }
tile_file="" tile_bak="" tile_work=""
# tile_put_back: the file as it was before store_tile wrote it. tile_bak is
# set only once the backup is whole, so a backup that failed never comes back.
tile_put_back() {
  if [[ -n "$tile_bak" && -f "$tile_bak" ]]; then
    tile_copy_in "$tile_bak" "$tile_file" && cmp -s "$tile_bak" <(tile_read "$tile_file")
  fi
}
# tile_put_back_command: the command that puts the file back by hand, run as
# its folder's owner (in a folder of root's, as root), as tile_put_back does.
tile_put_back_command() {
  local own
  own="$(tile_owner "$tile_file")"
  if [[ "$own" == 0:* ]]; then
    printf "sh -c 'cat > \"\$1\"' sh %q < %q" "$tile_file" "$tile_bak"
  else
    printf "setpriv --reuid=%s --regid=%s --clear-groups -- sh -c 'cat > \"\$1\"' sh %q < %q" "${own%%:*}" "${own#*:}" "$tile_file" "$tile_bak"
  fi
}
tile_done() { # tile_done <ok 0|1> <what>
  tile_ok="$1" tile_said="$2"
  [[ -z "$tile_work" ]] || rm -rf "$tile_work"
  tile_work=""
}
# store_tile <services.yaml> <domain> <backup folder>: puts the card in, or
# brings it up to date. Sets tile_ok (1: done, or nothing to do) and
# tile_said; tile_ok=0 leaves the file as it was.
store_tile() {
  local file="$1" domain="$2" backups="$3" orig rest new bk n nb ne ind own was="added to"
  tile_file="$file" tile_bak="" tile_work=""
  if [[ -L "$file" ]]; then
    tile_done 1 "skipped: $file is a link, and install.sh writes only a plain file, so no card was added"
    return 0
  fi
  if [[ ! -f "$file" ]]; then
    tile_done 1 "skipped: no dashboard config at $file, so no card was added"
    return 0
  fi
  own="$(tile_owner "$file")"
  if [[ "$own" == 0:* ]] && (( 8#$(stat -c '%a' "${file%/*}") & 8#022 )); then
    tile_done 1 "skipped: ${file%/*} is root's but others may write in it, so no card was added"
    return 0
  fi
  # Root writes in a folder of root's: so must every folder above it be,
  # or one of them could be swapped for another under it.
  local above=""
  if [[ "$own" == 0:* ]]; then above="$(tile_unsafe_above "${file%/*}")"; fi
  if [[ -n "$above" ]]; then
    tile_done 1 "skipped: ${file%/*} is root's, but $above above it isn't root's alone to change (another owner, a link, or group or others may write in it), so no card was added"
    return 0
  fi
  if [[ "$own" != 0:* && "$(stat -c '%u' "$file")" != "${own%%:*}" ]]; then
    tile_done 1 "skipped: $file isn't owned by its folder's owner, as whom install.sh writes it, so no card was added"
    return 0
  fi
  if [[ "$own" != 0:* ]] && ! setpriv --help 2>/dev/null | grep -q -- '--reuid'; then
    tile_done 1 "skipped: writing $file as its folder's owner needs setpriv (util-linux), so no card was added"
    return 0
  fi
  if ! setsid --help 2>&1 | grep -q -- '--wait'; then
    tile_done 1 "skipped: reading and writing $file in a session of its own needs setsid with --wait (util-linux), so no card was added"
    return 0
  fi
  install -d -m 0700 "$backups"
  tile_work="$(mktemp -d "$backups/.tile.XXXXXX")"
  orig="$tile_work/orig" rest="$tile_work/rest" new="$tile_work/new"
  if ! tile_read "$file" > "$orig"; then
    tile_done 0 "couldn't read $file as its folder's owner (a plain file, read within 30 s); nothing was changed"
    return 0
  fi
  if (( $(stat -c '%s' "$orig") > TILE_MAX )); then
    tile_done 0 "$file is bigger than $((TILE_MAX / 1048576)) MiB, which no dashboard file is; nothing was changed"
    return 0
  fi
  # Its markers: none, or one of each, in order.
  local rb="[[:space:]]*${TILE_BEGIN}[[:space:]]*" re="[[:space:]]*${TILE_END}[[:space:]]*"
  nb="$(grep -c -x "$rb" "$orig" || true)"
  ne="$(grep -c -x "$re" "$orig" || true)"
  if [[ "$nb" != "$ne" || "$nb" -gt 1 ]] || { [[ "$nb" == 1 ]] &&
    (( $(grep -n -m1 -x "$rb" "$orig" | cut -d: -f1) > $(grep -n -m1 -x "$re" "$orig" | cut -d: -f1) )); }; then
    tile_done 0 "$file has its Store tile markers more than once, unpaired or out of order; nothing was changed (fix them by hand)"
    return 0
  fi
  [[ "$nb" == 0 ]] || was="brought up to date in"
  # The file without the card (between its markers).
  awk -v b="$TILE_BEGIN" -v e="$TILE_END" '
    { t = $0; sub(/^[ \t]+/, "", t); sub(/[ \t]+$/, "", t) }
    t == b { skip = 1; next }
    t == e { skip = 0; next }
    !skip { print }' "$orig" > "$rest"
  if grep -qF "https://store.$domain" "$rest"; then
    tile_done 1 "skipped: $file already has a card for https://store.$domain that install.sh didn't add (left as it is)"
    return 0
  fi
  # Into the group, first in it, at its cards' indent; or, as stack does, a
  # new group at the end.
  n="$(grep -n -m1 -x "[[:space:]]*- $TILE_GROUP:[[:space:]]*" "$rest" | cut -d: -f1 || true)"
  if [[ -n "$n" ]]; then
    ind="$(sed -n "${n}s/^\([[:space:]]*\).*/\1/p" "$rest")    "
    { head -n "$n" "$rest"; tile_card "$ind" "$domain"; tail -n +"$((n + 1))" "$rest"; } > "$new"
  else
    {
      cat "$rest"
      if [[ -s "$rest" && -n "$(tail -c 1 "$rest")" ]]; then echo; fi
      printf '\n- %s:\n' "$TILE_GROUP"
      tile_card "    " "$domain"
    } > "$new"
  fi
  if cmp -s "$new" "$orig"; then
    tile_done 1 "$file: the Store tile unchanged"
    return 0
  fi
  # The read takes at most 1 MiB, so a file written bigger couldn't be
  # checked: refused before anything is written.
  if (( $(stat -c '%s' "$new") > TILE_MAX )); then
    tile_done 0 "$file with the Store's card would be bigger than $((TILE_MAX / 1048576)) MiB, more than install.sh reads back to check a write; nothing was changed"
    return 0
  fi
  # The backup: root's own copy, 0600, whole before it can ever be put back.
  bk="$backups/services.yaml.$(date +%Y%m%d-%H%M%S)"
  if ! { cp "$orig" "$tile_work/backup" && chmod 0600 "$tile_work/backup" && cmp -s "$orig" "$tile_work/backup" &&
    mv -f "$tile_work/backup" "$bk"; }; then
    tile_done 0 "couldn't back up $file in $backups; nothing was changed"
    return 0
  fi
  tile_bak="$bk"
  if ! tile_write "$new" "$file" || ! cmp -s "$new" <(tile_read "$file"); then
    if tile_put_back; then
      tile_done 0 "couldn't write $file; it was put back as it was"
    else
      tile_done 0 "couldn't write $file, nor put it back. Put it back as its folder's owner, as install.sh writes it (not with cp as root, which a link swapped in could turn elsewhere): $(tile_put_back_command)"
    fi
    return 0
  fi
  tile_done 1 "the Store tile $was $file (\"$TILE_GROUP\"); the old file is in $tile_bak"
}
# <<< store_tile
services="$(tile_services_yaml "$STACK_DIR")"
if [[ -z "$services" ]]; then
  warn "no APPDATA in $STACK_DIR/.env, so no dashboard card was added"
else
  trap 'tile_put_back || true; [[ -z "$tile_work" ]] || rm -rf "$tile_work"; die "stopped at line $LINENO: $BASH_COMMAND (services.yaml left as it was)"' ERR
  store_tile "$services" "$DOMAIN" /var/backups/aurora-store
  trap 'die "stopped at line $LINENO: $BASH_COMMAND"' ERR
  case "$tile_ok:$tile_said" in
    1:skipped:*) warn "${tile_said#skipped: }" ;;
    1:*) ok "$tile_said" ;;
    *) die "$tile_said" ;;
  esac
fi

say "the catalog"
aurora-store list

cat <<EOF

Done. The Store page is at https://store.$DOMAIN (behind Tinyauth). On the server:
  stack review bazarr     what installing Bazarr would do (changes nothing)
  stack install bazarr    the same review, then the install once you say yes
EOF
