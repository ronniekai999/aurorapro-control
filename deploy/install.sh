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
# unit, makes the page's user and group and its settings, makes the
# proposer's user and group (aurora-store-propose, for Lumi's mcp-store) and
# installs the tmpfiles entry for its socket's folder, writes the page's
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
PROPOSER=aurora-store-propose # the proposer's user and group (Store drafts 1.5)
PROPOSE_DIR=/run/aurora-store-propose
PROPOSE_SOCKET=$PROPOSE_DIR/propose.sock
TMPFILES_CONF=/etc/tmpfiles.d/aurora-store-propose.conf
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
for c in curl runuser systemd-tmpfiles; do
  command -v "$c" >/dev/null 2>&1 || die "$c is needed (it checks the proposer's socket and makes its folder)"
done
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

# >>> proposer
# The proposer (Lumi's mcp-store, Store drafts 2.2) is its own system user
# and group, both $PROPOSER, in no other group, and nobody else is in that
# group: the engine answers its socket for that uid alone, and the socket's
# folder and the socket itself are root's and that group's.
make_proposer() {
  if getent group "$PROPOSER" >/dev/null; then
    ok "group $PROPOSER"
  else
    groupadd --system "$PROPOSER"
    ok "made group $PROPOSER"
  fi
  if id -u "$PROPOSER" >/dev/null 2>&1; then
    ok "user $PROPOSER"
  else
    useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin \
      --comment "AuroraPro Store proposer (Lumi's mcp-store)" --gid "$PROPOSER" "$PROPOSER"
    ok "made user $PROPOSER"
  fi
  local uid gid groups members primary
  uid="$(id -u "$PROPOSER")"
  [[ "$uid" =~ ^[0-9]+$ ]] && (( uid > 0 && uid < 1000 )) || die "$PROPOSER (uid $uid) isn't a system user the engine can answer"
  gid="$(getent group "$PROPOSER" | cut -d: -f3)"
  [[ "$gid" =~ ^[0-9]+$ ]] && (( gid > 0 && gid < 1000 )) || die "group $PROPOSER (gid $gid) isn't a system group"
  [[ "$(id -g "$PROPOSER")" == "$gid" ]] || die "$PROPOSER's own group isn't $PROPOSER"
  groups="$(id -nG "$PROPOSER")"
  [[ "$groups" == "$PROPOSER" ]] || die "$PROPOSER is in other groups too ($groups); it may be in its own only"
  members="$(getent group "$PROPOSER" | cut -d: -f4)"
  [[ -z "$members" ]] || die "group $PROPOSER has members ($members); take them out (gpasswd -d <user> $PROPOSER)"
  primary="$(getent passwd | awk -F: -v g="$gid" -v me="$PROPOSER" '$4 == g && $1 != me {print $1}' | tr '\n' ' ')"
  [[ -z "$primary" ]] || die "users have $PROPOSER as their own group ($primary); only $PROPOSER may"
  ok "$PROPOSER is in its own group only, and alone in it"
}
# <<< proposer

say "the proposer's user and group"
make_proposer
# Its socket's folder: systemd-tmpfiles makes it at every boot, before
# Docker (so mcp-store's mount never holds a stale one), and now, before the
# new engine goes in; the engine only makes the socket inside it.
install -m 0644 "$SRC/deploy/aurora-store-propose.conf" "$TMPFILES_CONF"
systemd-tmpfiles --create "$TMPFILES_CONF"
dir_mode="$(stat -c '%a %U:%G %F' "$PROPOSE_DIR")"
[[ "$dir_mode" == "750 root:$PROPOSER directory" ]] || die "$PROPOSE_DIR is $dir_mode, not 750 root:$PROPOSER"
ok "$PROPOSE_DIR (750 root:$PROPOSER, from $TMPFILES_CONF)"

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
# the page's counts at https://store.<domain>/api/summary, which Caddy and
# the page answer without a login. store_tile changes nothing unless the card
# is missing or out of date. The file is read, backed up, written and put back
# the way the stack command's cards are (dash_file, below: the file's folder
# is the apps' user's, so root never opens the file itself). A test runs
# these functions.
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
  printf '%s\n' "$i$TILE_BEGIN" "$i- Store:" "$i    icon: ${tile_icon:-mdi-storefront}" "$i    href: https://store.$d" \
    "$i    description: Install apps from the catalog" "$i    widget:" "$i      type: customapi" \
    "$i      url: https://store.$d/api/summary" "$i      refreshInterval: 30000" "$i      mappings:" \
    "$i        - field: installed" "$i          label: Installed" \
    "$i        - field: catalog" "$i          label: Catalog" \
    "$i        - field: updates" "$i          label: Updates" "$i$TILE_END"
}
# >>> dash_file: Homepage's services.yaml, read and written as its folder's
# owner. The same block, byte for byte, is in deploy/install.sh (the Store's
# tile) and server/stack (its cards); a test holds the two to it.
#
# The file's folder is the apps' user's (Homepage's container writes there),
# and that user can swap a link, a pipe or a device in for the file at any
# moment. So root never opens the file itself: a child does, as the folder's
# owner with that user's own group (setpriv), with a clean environment (env
# -i, PATH alone), in a session of its own (setsid) with no terminal (its
# input a file or /dev/null, its output a file or a pipe, its errors nowhere,
# fds 3 to 9 closed), so it can reach neither root's terminal nor root's
# settings. Root's own timeout stops it after 30 s and root's own head takes
# at most DASH_MAX+1 bytes of what it reads, so nothing the owner does to its
# processes can hold the command up or fill root's disk. The owner is looked
# up once per update (dash_ids_now), and each child checks the folder still
# has that owner before it runs, so a change of owner in between stops the
# update rather than switching whom it reads or writes as. It reads a plain
# file only, and writes nothing it couldn't read back. In a folder of root's,
# it writes only when every folder above is root's alone too. Root's own
# copies (the file as read, the backup) stay in a folder of root's, 0700.
DASH_MAX=1048576
DASH_SECONDS=30 # root's timeout for each child (it kills it 5 s after)
DASH_PATH=/usr/sbin:/usr/bin:/sbin:/bin
dash_file="" dash_bak="" dash_work="" dash_state="" dash_said="" dash_ids_now=""
# dash_owner <file>: the uid:gid that owns the file's folder.
dash_owner() { stat -c '%u:%g' "${1%/*}"; }
# dash_ids <file>: the uid:gid the child runs as: the folder's owner with that
# user's own group, from /etc/passwd (0:0 in a folder of root's). Fails for
# an owner who isn't a user here.
dash_ids() {
  local uid gid
  uid="$(stat -c '%u' "${1%/*}")" || return 1
  if [[ "$uid" == 0 ]]; then
    printf '0:0\n'
    return 0
  fi
  gid="$(awk -F: -v u="$uid" '$3 == u { print $4; exit }' /etc/passwd)"
  [[ "$gid" =~ ^[0-9]+$ ]] || return 1
  printf '%s:%s\n' "$uid" "$gid"
}
# dash_put_back_command: the command that puts the file back from its
# backup as its folder's owner, as dash_put_back does, for a person to run:
# in a session of its own, with a clean environment, as the owner with no
# other groups and no new privileges.
dash_put_back_command() {
  local ids
  ids="${dash_ids_now:-$(dash_ids "$dash_file" 2>/dev/null || echo '?:?')}"
  if [[ "$ids" == 0:0 ]]; then
    printf "setsid -w env -i PATH=%s sh -c 'cat > \"\$1\"' sh %q < %q" "$DASH_PATH" "$dash_file" "$dash_bak"
  else
    printf "setsid -w env -i PATH=%s setpriv --reuid=%s --regid=%s --clear-groups --no-new-privs -- sh -c 'cat > \"\$1\"' sh %q < %q" "$DASH_PATH" "${ids%%:*}" "${ids#*:}" "$dash_file" "$dash_bak"
  fi
}
# dash_unsafe_above <folder>: the first folder above <folder>, up to /, that
# isn't root's, is a link, or that group or others may write in (printed);
# nothing when every one is root's alone to change. Root writes in a folder
# of root's only then, or one of those could be swapped for another under it.
dash_unsafe_above() {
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
# dash_as_owner <file> <command...>: the command as the owner of the file's
# folder (in a folder of root's, as root), as above: the owner dash_update
# looked up (dash_ids_now), which the folder must still have, else (outside
# an update) the folder's owner now. The caller gives it its input and
# output, which may not be a terminal.
dash_as_owner() {
  local ids priv=()
  [[ ! -t 0 && ! -t 1 ]] || return 1
  if [[ -n "$dash_ids_now" ]]; then
    ids="$dash_ids_now"
    [[ "$(stat -c '%u' "${1%/*}" 2>/dev/null)" == "${ids%%:*}" ]] || return 1
  else
    ids="$(dash_ids "$1")" || return 1
  fi
  [[ "$ids" == 0:0 ]] || priv=(setpriv --reuid="${ids%%:*}" --regid="${ids#*:}" --clear-groups --no-new-privs --)
  timeout -k 5 "$DASH_SECONDS" setsid -w env -i PATH="$DASH_PATH" "${priv[@]}" "${@:2}" 2>/dev/null 3>&- 4>&- 5>&- 6>&- 7>&- 8>&- 9>&-
}
# dash_read <file>: the file, read as its folder's owner, to stdout: a plain
# file only, within root's 30 s, and at most DASH_MAX+1 bytes of it, which
# root's head takes. Returns 3 when head stopped the reader there (the file
# is bigger than that, as far as root can tell).
dash_read() {
  local s
  dash_as_owner "$1" sh -c '[ -f "$1" ] && [ ! -L "$1" ] && exec cat -- "$1"' sh "$1" </dev/null | head -c "$((DASH_MAX + 1))"
  s=("${PIPESTATUS[@]}")
  [[ "${s[1]}" == 0 ]] || return 1
  case "${s[0]}" in
    0) return 0 ;;
    141) return 3 ;; # SIGPIPE: head had its fill
    *) return 1 ;;
  esac
}
# dash_copy_in <from> <file>: <from> (root's, read by this shell) written
# through <file> as its folder's owner, within 30 s. dash_write is the
# change's write (a test swaps it for one that fails), dash_put_back's is
# dash_copy_in itself.
dash_copy_in() { dash_as_owner "$2" sh -c 'exec cat > "$1"' sh "$2" <"$1" >/dev/null; }
dash_write() { dash_copy_in "$1" "$2"; }
# dash_put_back: the file as it was before dash_update wrote it, read back
# to check. dash_bak is set only once the backup is whole, so a backup that
# failed is never put back; with none, there's nothing to put back.
dash_put_back() {
  local ok=0
  [[ -n "$dash_bak" && -f "$dash_bak" ]] || return 0
  dash_copy_in "$dash_bak" "$dash_file" && dash_read "$dash_file" >"$dash_bak.check" && cmp -s "$dash_bak" "$dash_bak.check" || ok=1
  rm -f "$dash_bak.check"
  return "$ok"
}
# dash_end <state> <said>: how dash_update ended; its work folder goes.
dash_end() {
  dash_state="$1" dash_said="$2"
  [[ -z "$dash_work" ]] || rm -rf "$dash_work"
  dash_work=""
}
# dash_update <file> <backups folder> <change...>: rewrites <file> through
# itself, as its folder's owner, so its owner and mode stay. The change runs
# in this shell as `<change...> <orig> <new>`, on root's copies: it writes
# <new> from <orig>, or sets dash_state (skip or fail) and dash_said to stop
# there. The file is backed up first (root's own copy, 0600, checked whole
# before it can ever be put back) and put back if the write doesn't come out
# as meant. Sets dash_state: done (written; dash_bak is the old file), same
# (nothing to change), skip (left alone) or fail; and, for skip and fail,
# dash_said, a phrase the caller ends: skip's say why the file was left alone
# ("…, so no card was added"), fail's what came of it.
dash_update() {
  local file="$1" backups="$2" own above="" orig new base bk n r=0
  dash_file="$file" dash_bak="" dash_work="" dash_state="" dash_said="" dash_ids_now=""
  if [[ -L "$file" ]]; then
    dash_end skip "$file is a link, and only a plain file is written"
    return 0
  fi
  if [[ ! -f "$file" ]]; then
    dash_end skip "no dashboard config at $file"
    return 0
  fi
  own="$(dash_owner "$file")"
  if [[ "$own" == 0:* ]] && (( 8#$(stat -c '%a' "${file%/*}") & 8#022 )); then
    dash_end skip "${file%/*} is root's but others may write in it"
    return 0
  fi
  if [[ "$own" == 0:* ]]; then above="$(dash_unsafe_above "${file%/*}")"; fi
  if [[ -n "$above" ]]; then
    dash_end skip "${file%/*} is root's, but $above above it isn't root's alone to change (another owner, a link, or group or others may write in it)"
    return 0
  fi
  if [[ "$own" != 0:* && "$(stat -c '%u' "$file")" != "${own%%:*}" ]]; then
    dash_end skip "$file isn't owned by its folder's owner, as whom it's written"
    return 0
  fi
  if ! dash_ids_now="$(dash_ids "$file")"; then
    dash_ids_now=""
    dash_end skip "${file%/*}'s owner (uid ${own%%:*}) isn't a user on this server, as whom it would be written"
    return 0
  fi
  if [[ "${dash_ids_now%%:*}" != "${own%%:*}" ]]; then
    dash_ids_now=""
    dash_end skip "${file%/*} changed owner while it was being checked"
    return 0
  fi
  if [[ "$own" != 0:* && "$(setpriv --help 2>&1)" != *--reuid* ]]; then
    dash_end skip "writing $file as its folder's owner needs setpriv (util-linux)"
    return 0
  fi
  if [[ "$(setsid --help 2>&1)" != *--wait* ]]; then
    dash_end skip "reading and writing $file in a session of its own needs setsid with --wait (util-linux)"
    return 0
  fi
  install -d -m 0700 "$backups"
  dash_work="$(mktemp -d "$backups/.dash.XXXXXX")"
  orig="$dash_work/orig" new="$dash_work/new"
  dash_read "$file" >"$orig" || r=$?
  if [[ "$r" != 0 && "$r" != 3 ]]; then
    dash_end fail "couldn't read $file as its folder's owner (a plain file, read within 30 s); nothing was changed"
    return 0
  fi
  if [[ "$r" == 3 ]] || (( $(stat -c '%s' "$orig") > DASH_MAX )); then
    dash_end fail "$file is bigger than $((DASH_MAX / 1048576)) MiB, which no dashboard file is; nothing was changed"
    return 0
  fi
  "${@:3}" "$orig" "$new"
  if [[ -n "$dash_state" ]]; then
    dash_end "$dash_state" "$dash_said"
    return 0
  fi
  if cmp -s "$new" "$orig"; then
    dash_end same ""
    return 0
  fi
  # The write is read back to check it, at most DASH_MAX bytes: a file that
  # would come out bigger couldn't be, so it isn't written.
  if (( $(stat -c '%s' "$new") > DASH_MAX )); then
    dash_end fail "$file would be bigger than $((DASH_MAX / 1048576)) MiB with this change, more than is read back to check a write; nothing was changed"
    return 0
  fi
  # Its owner is still the one looked up: else nothing is written (each
  # child checks it too, so a change after this is refused as well).
  if [[ "$(stat -c '%u' "${file%/*}" 2>/dev/null)" != "${dash_ids_now%%:*}" ]]; then
    dash_end fail "${file%/*} changed owner during the update; nothing was changed"
    return 0
  fi
  # The backup: root's own copy, 0600, whole before it can ever be put back.
  base="$backups/${file##*/}.$(date +%Y%m%d-%H%M%S)"
  bk="$base" n=1
  while [[ -e "$bk" || -L "$bk" ]]; do
    n=$((n + 1)) bk="$base.$n"
  done
  if ! { cp "$orig" "$dash_work/backup" && chmod 0600 "$dash_work/backup" && cmp -s "$orig" "$dash_work/backup" &&
    mv -f "$dash_work/backup" "$bk"; }; then
    dash_end fail "couldn't back up $file in $backups; nothing was changed"
    return 0
  fi
  dash_bak="$bk"
  if ! dash_write "$new" "$file" || ! dash_read "$file" >"$dash_work/check" || ! cmp -s "$new" "$dash_work/check"; then
    if dash_put_back; then
      dash_end fail "couldn't write $file; it was put back as it was"
    else
      dash_end fail "couldn't write $file, nor put it back; put it back as its folder's owner with: $(dash_put_back_command)"
    fi
    return 0
  fi
  dash_end "done" ""
}
# <<< dash_file
# tile_change <orig> <new>: dash_update's change for the Store's card: put
# in, or brought up to date, first in its group at its cards' indent; or, as
# stack does, in a new group at the end.
tile_change() {
  local orig="$1" new="$2" rest="$2.rest" n nb ne ind
  local tile_icon=mdi-storefront
  # Its markers: none, or one of each, in order.
  local rb="[[:space:]]*${TILE_BEGIN}[[:space:]]*" re="[[:space:]]*${TILE_END}[[:space:]]*"
  nb="$(grep -c -x "$rb" "$orig" || true)"
  ne="$(grep -c -x "$re" "$orig" || true)"
  if [[ "$nb" != "$ne" || "$nb" -gt 1 ]] || { [[ "$nb" == 1 ]] &&
    (( $(grep -n -m1 -x "$rb" "$orig" | cut -d: -f1) > $(grep -n -m1 -x "$re" "$orig" | cut -d: -f1) )); }; then
    dash_state=fail dash_said="$dash_file has its Store tile markers more than once, unpaired or out of order; nothing was changed (fix them by hand)"
    return 0
  fi
  [[ "$nb" == 0 ]] || tile_was="brought up to date in"
  # Preserve the local icon installed by the dashboard release. Plain
  # installs without the icons mount still use the built-in storefront.
  if [[ "$nb" == 1 ]] && awk -v b="$TILE_BEGIN" -v e="$TILE_END" '
    { sub(/^[ \t]+/, ""); sub(/[ \t]+$/, "") }
    $0 == b { inside = 1 }
    $0 == e { inside = 0 }
    inside && $0 == "icon: /icons/aurorapro/store.svg" { found = 1 }
    END { exit !found }' "$orig"; then
    tile_icon=/icons/aurorapro/store.svg
  fi
  # The file without the card (between its markers).
  awk -v b="$TILE_BEGIN" -v e="$TILE_END" '
    { t = $0; sub(/^[ \t]+/, "", t); sub(/[ \t]+$/, "", t) }
    t == b { skip = 1; next }
    t == e { skip = 0; next }
    !skip { print }' "$orig" > "$rest"
  if grep -qF "https://store.$tile_domain" "$rest"; then
    dash_state=skip dash_said="$dash_file already has a card for https://store.$tile_domain that install.sh didn't add"
    return 0
  fi
  n="$(grep -n -m1 -x "[[:space:]]*- $TILE_GROUP:[[:space:]]*" "$rest" | cut -d: -f1 || true)"
  if [[ -n "$n" ]]; then
    ind="$(sed -n "${n}s/^\([[:space:]]*\).*/\1/p" "$rest")    "
    { head -n "$n" "$rest"; tile_card "$ind" "$tile_domain"; tail -n +"$((n + 1))" "$rest"; } > "$new"
  else
    {
      cat "$rest"
      if [[ -s "$rest" && -n "$(tail -c 1 "$rest")" ]]; then echo; fi
      printf '\n- %s:\n' "$TILE_GROUP"
      tile_card "    " "$tile_domain"
    } > "$new"
  fi
}
# store_tile <services.yaml> <domain> <backup folder>: puts the card in, or
# brings it up to date. Sets tile_ok (1: done, or nothing to do) and
# tile_said; tile_ok=0 leaves the file as it was (or says how to put it
# back, when even that failed).
store_tile() {
  tile_domain="$2" tile_was="added to"
  dash_update "$1" "$3" tile_change
  case "$dash_state" in
    "done") tile_ok=1 tile_said="the Store tile $tile_was $1 (\"$TILE_GROUP\"); the old file is in $dash_bak" ;;
    same) tile_ok=1 tile_said="$1: the Store tile unchanged" ;;
    skip) tile_ok=1 tile_said="skipped: $dash_said, so no card was added" ;;
    *) tile_ok=0 tile_said="$dash_said" ;;
  esac
}
# <<< store_tile
services="$(tile_services_yaml "$STACK_DIR")"
if [[ -z "$services" ]]; then
  warn "no APPDATA in $STACK_DIR/.env, so no dashboard card was added"
else
  trap 'dash_put_back || true; [[ -z "$dash_work" ]] || rm -rf "$dash_work"; die "stopped at line $LINENO: $BASH_COMMAND (services.yaml left as it was)"' ERR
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

say "the proposer's socket"
# Checked last, once everything else is in place: Lumi's mcp-store is the
# only caller, so a socket that doesn't answer stops nothing above.
for _ in $(seq 1 10); do
  [[ -S "$PROPOSE_SOCKET" ]] && break
  sleep 1
done
[[ -S "$PROPOSE_SOCKET" ]] || die "the engine didn't open the proposer's socket (journalctl -u aurora-store -n 20); the rest is installed"
sock_mode="$(stat -c '%a %U:%G' "$PROPOSE_SOCKET")"
[[ "$sock_mode" == "660 root:$PROPOSER" ]] || die "the proposer's socket is $sock_mode, not 660 root:$PROPOSER; the rest is installed"
ok "the proposer's socket is 660 root:$PROPOSER"
# It answers the proposer, and nobody else (root has the main socket).
# (runuser -u runs curl as the proposer directly, with its own group alone;
# its nologin shell isn't used. curl -q reads no ~/.curlrc.)
code="$(runuser -u "$PROPOSER" -- \
  curl -q -s -o /dev/null -w '%{http_code}' --max-time 10 --unix-socket "$PROPOSE_SOCKET" http://store/v1/catalog || true)"
[[ "$code" == 200 ]] || die "the proposer's socket answered the proposer $code (200 expected; journalctl -u aurora-store -n 20); the rest is installed"
code="$(curl -q -s -o /dev/null -w '%{http_code}' --max-time 10 --unix-socket "$PROPOSE_SOCKET" http://store/v1/catalog || true)"
[[ "$code" == 403 ]] || die "the proposer's socket answered root $code (403 expected); the rest is installed"
ok "the proposer's socket answers the proposer only"

cat <<EOF

Done. The Store page is at https://store.$DOMAIN (behind Tinyauth). On the server:
  stack review bazarr     what installing Bazarr would do (changes nothing)
  stack install bazarr    the same review, then the install once you say yes
EOF
