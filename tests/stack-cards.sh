#!/usr/bin/env bash
# Tests server/stack's dashboard cards (card_add and card_remove, through
# "stack install plex" and "stack remove plex"): Homepage's services.yaml is
# read and written as its folder's owner, backed up first to a root-only
# folder, put back when the write doesn't come out right, and left alone
# when it isn't a plain file of that owner's. Docker and the rest are faked;
# a throwaway stack folder. Run as root (stack refuses otherwise, and the
# owner's cases give a folder to uid 65534):
#   bash tests/stack-cards.sh
set -Eeuo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf -- "$tmp"' EXIT
chmod 0755 "$tmp" # the owner's cases need to reach their folder
mkdir -p "$tmp/bin"
# Root's cases need a folder whose every folder above is root's alone: stack
# writes in a folder of root's only then (/tmp, which everyone may write in,
# isn't one).
roots_alone() {
  local d="$1"
  while :; do
    [[ -d "$d" && ! -L "$d" && "$(stat -c %u "$d")" == 0 ]] && (( (8#$(stat -c %a "$d") & 8#022) == 0 )) || return 1
    [[ "$d" != / ]] || return 0
    d="$(dirname "$d")"
  done
}
roots=""
for b in /root /var/lib /opt /usr/local /; do
  if roots_alone "$b" && roots="$(mktemp -d "${b%/}/stack-cards-test.XXXXXX" 2>/dev/null)"; then break; fi
  roots=""
done
[[ -n "$roots" ]] || { echo "no folder here whose every folder above is root's alone"; exit 1; }
trap 'rm -rf -- "$tmp" "$roots"' EXIT

# Fakes: docker answers nothing (Caddy isn't running, so no reload), and
# hostname gives a documentation address. setsid is the real one, unless a
# test asks it to make the next N dashboard writes come out wrong
# ($tmp/break holds N), which is how a write that fails is tested.
real_setsid="$(command -v setsid)"
printf '#!/usr/bin/env bash\nexit 0\n' > "$tmp/bin/docker"
printf '#!/usr/bin/env bash\necho 192.0.2.10\n' > "$tmp/bin/hostname"
cat > "$tmp/bin/setsid" <<EOF
#!/usr/bin/env bash
"$real_setsid" "\$@"; rc=\$?
n="\$(cat "$tmp/break" 2>/dev/null || echo 0)"
if (( n > 0 )) && [[ "\$*" == *'cat > "\$1"'* ]]; then
  echo "a line too many" >> "\${@: -1}"
  echo \$((n - 1)) > "$tmp/break"
fi
exit \$rc
EOF
chmod +x "$tmp/bin/"*

# The dashboard as install-dashboard.sh and stack lay it out: top-level
# groups, cards at 4 spaces. The key is obviously fake.
dashboard='# AuroraPro dashboard
- Streaming:
    - Emby:
        icon: emby.png
        widget:
          key: fake-emby-key

- Server:
    - Caddy:
        icon: caddy.png'
plex_card='    # stack:plex begin
    - Plex:
        icon: plex.png
        href: https://plex.example.org/web
        server: local
        container: plex
        showStats: true
        widgets:
          - type: customapi
            url: http://plex:32400/identity
            headers:
              Accept: application/json
            mappings:
              - field: MediaContainer.version
                label: Version
    # stack:plex end'
with_plex="$(printf '%s\n' "$dashboard" | awk -v c="$plex_card" '{ print } $0 == "- Streaming:" { print c }')"

fails=0
check() { # check <name> <condition...>
  local name="$1"; shift
  if "$@"; then echo "ok   $name"; else echo "FAIL $name"; fails=$((fails + 1)); fi
}

# setup <case> <folder owner uid:gid> <folder mode> [<top>]: a fresh stack
# and an empty homepage folder, under <top> (by default: root's folder for a
# homepage folder of root's, the test's /tmp folder for another user's); sets
# st (the stack), file (services.yaml) and bk (the backups folder).
setup() {
  local top="${4:-}"
  if [[ -z "$top" && "$2" == 0:* ]]; then top="$roots"; elif [[ -z "$top" ]]; then top="$tmp"; fi
  st="$top/$1/stack" file="$top/$1/appdata/homepage/services.yaml" bk="$top/$1/backups"
  mkdir -p "$st" "$top/$1/appdata/homepage"
  chmod 0755 "$top/$1" "$top/$1/appdata"
  chown "$2" "$top/$1/appdata/homepage"
  chmod "$3" "$top/$1/appdata/homepage"
  printf 'COMPOSE_PROFILES=proxy\nAPPDATA=%s/appdata\nPUID=1\nPGID=1\nDOMAIN=example.org\n' "$top/$1" > "$st/.env"
}
# put <owner uid:gid> <mode> <content>: services.yaml as given.
put() { printf '%s\n' "$3" > "$file"; chown "$1" "$file"; chmod "$2" "$file"; }
run() { STACK_DIR="$st" STACK_BACKUPS="$bk" PATH="$tmp/bin:$PATH" bash "$here/server/stack" "$@" 2>&1; }
is() { [[ "$(cat "$file")" == "$1" ]]; }
backups() { find "$bk" -maxdepth 1 -name 'services.yaml.*' 2>/dev/null | wc -l; }
left() { find "$bk" -maxdepth 1 \( -name '.dash.*' -o -name '*.check' \) 2>/dev/null | wc -l; }

# ---- A folder of root's -------------------------------------------------------
setup plain 0:0 0755
put 0:0 0640 "$dashboard"
ino="$(stat -c %i "$file")"
out="$(run install plex)"
check "install plex adds its card, first in its group" is "$with_plex"
check "and says where the old file is" grep -q "Added plex to the dashboard (the old file is in $bk/services.yaml\." <<<"$out"
check "through the file itself: the same file, owner and mode" test "$(stat -c '%i %u:%g %a' "$file")" = "$ino 0:0 640"
check "backed up first, to a folder of root's alone" test "$(stat -c '%a %u' "$bk")" = "700 0"
b1="$(find "$bk" -maxdepth 1 -name 'services.yaml.*')"
check "the backup is the file as it was, root's 0600" bash -c '[[ "$(cat "$1")" == "$2" && "$(stat -c "%a %u" "$1")" == "600 0" ]]' _ "$b1" "$dashboard"
check "nothing of its work is left" test "$(left)" = 0
run install plex >/dev/null
check "run again: unchanged, no new backup" bash -c '[[ "$(cat "$1")" == "$2" && "$3" == 1 ]]' _ "$file" "$with_plex" "$(backups)"
out="$(run remove plex)"
check "remove plex takes its card out" is "$dashboard"
check "and says where the old file is" grep -q "Removed plex from the dashboard (the old file is in $bk/services.yaml\." <<<"$out"
# The second backup is the one that isn't the first: both can carry the same
# second in their names (the second gets ".2") and the same mtime, so neither
# name order nor ls -t tells them apart.
b2="$(find "$bk" -maxdepth 1 -name 'services.yaml.*' ! -path "$b1")"
check "a second backup, the file with the card" bash -c '[[ "$2" == 2 && -n "$1" ]] && grep -q "# stack:plex begin" "$1"' _ "$b2" "$(backups)"
out="$(run remove plex)"
check "remove again: nothing to do, nothing said" bash -c '! grep -q dashboard <<<"$1" && [[ "$2" == 2 ]]' _ "$out" "$(backups)"

# A card for Plex's container that stack didn't add: left as it is.
setup handmade 0:0 0755
put 0:0 0644 "$dashboard
    - My Plex:
        container: plex"
before="$(cat "$file")"
run install plex >/dev/null
check "a card for its container already there: nothing added" bash -c '[[ "$(cat "$1")" == "$2" && "$3" == 0 ]]' _ "$file" "$before" "$(backups)"

# No card to take out, and no newline at the end: the file isn't touched.
setup nonewline 0:0 0755
printf '%s' "$dashboard" > "$file"
run remove plex >/dev/null
check "remove with no card: the file byte for byte, no backup" bash -c '[[ "$(od -c "$1")" == "$(printf "%s" "$2" | od -c)" && "$3" == 0 ]]' _ "$file" "$dashboard" "$(backups)"

# No such group: a new one at the end, as before.
setup nogroup 0:0 0755
put 0:0 0644 "- Server:
    - Caddy: {}"
run install plex >/dev/null
check "no Streaming group: a new one at the end" is "- Server:
    - Caddy: {}

- Streaming:
$plex_card"

# ---- A folder of the apps' user (uid 65534 here) --------------------------------
setup owner 65534:65534 0755
put 65534:65534 0640 "$dashboard"
ino="$(stat -c %i "$file")"
run install plex >/dev/null
check "in the apps' user's folder: the card is added as that user" is "$with_plex"
check "the file keeps its owner and mode" test "$(stat -c '%i %u:%g %a' "$file")" = "$ino 65534:65534 640"
check "the backup is root's 0600" test "$(stat -c '%a %u' "$(find "$bk" -maxdepth 1 -name 'services.yaml.*')")" = "600 0"
run remove plex >/dev/null
check "and taken out as that user" is "$dashboard"

# A link swapped in for the file, to a file of root's: left alone.
setup link 65534:65534 0755
printf '%s\n' "$dashboard" > "$tmp/link/roots-own"
chmod 0600 "$tmp/link/roots-own"
ln -s "$tmp/link/roots-own" "$file"
out="$(run install plex)"
check "a link: left alone, with a word why" grep -q "is a link, and only a plain file is written, so no card was added\." <<<"$out"
check "nothing is written through it" bash -c '[[ "$(cat "$1")" == "$2" ]]' _ "$tmp/link/roots-own" "$dashboard"
check "no backup" test "$(backups)" = 0
out="$(run remove plex)"
check "a link: remove leaves it alone too" grep -q "is a link, and only a plain file is written, so its card wasn't taken out\." <<<"$out"

# A file of root's in the apps' user's folder: can't be written as that user.
setup stranger 65534:65534 0755
put 0:0 0644 "$dashboard"
out="$(run install plex)"
check "a file its folder's owner doesn't own: left alone" bash -c 'grep -q "isn.t owned by its folder.s owner" <<<"$1"' _ "$out"
check "unchanged" is "$dashboard"

# A folder of root's that others may write in: left alone.
setup open 0:0 0777
put 0:0 0644 "$dashboard"
out="$(run install plex)"
check "a folder others may write in: left alone" grep -q "others may write in it, so no card was added\." <<<"$out"
check "unchanged" is "$dashboard"

# A pipe where the file should be: not a plain file, so not read.
setup fifo 65534:65534 0755
mkfifo "$file"
out="$(timeout 60 bash -c 'STACK_DIR="$1" STACK_BACKUPS="$2" PATH="$3" bash "$4" install plex 2>&1' _ "$st" "$bk" "$tmp/bin:$PATH" "$here/server/stack")"
check "a pipe: left alone, without waiting on it" grep -q "No dashboard config at $file, so no card was added\." <<<"$out"

# Bigger than any dashboard: left as it is.
setup big 0:0 0755
big="$dashboard$(printf '\n# padding%.0s' $(seq 110000))"
put 0:0 0644 "$big"
out="$(run install plex)"
check "over 1 MiB: not changed, with a word why" grep -q "is bigger than 1 MiB, which no dashboard file is; nothing was changed\." <<<"$out"
check "unchanged" is "$big"
check "nothing of its work is left" test "$(left)" = 0

# A folder of root's under one others may write in (/tmp): left alone, since
# that one could be swapped for a link under it.
setup undertmp 0:0 0755 "$tmp"
put 0:0 0644 "$dashboard"
out="$(run install plex)"
check "a folder of root's under /tmp: left alone, naming the folder above" bash -c 'grep -q "is root.s, but $1 above it isn.t root.s alone to change (another owner, a link, or group or others may write in it), so no card was added\." <<<"$2"' _ "$(dirname "$tmp")" "$out"
check "unchanged" is "$dashboard"

# A card that would take the file past what's read back (1 MiB): refused
# before anything is written.
setup nearly 0:0 0755
nearly="$dashboard$(printf '\n%099d' $(seq $(( (1048576 - 300 - ${#dashboard}) / 100 ))) | tr 0 '#')"
put 0:0 0644 "$nearly"
check "(the file is under 1 MiB by less than Plex's card)" test "$(stat -c %s "$file")" -gt $((1048576 - 400))
out="$(run install plex)"
check "a card that would pass 1 MiB: not written, with a word why" grep -q "would be bigger than 1 MiB with this change, more than is read back to check a write; nothing was changed\." <<<"$out"
check "unchanged" is "$nearly"
check "no backup" test "$(backups)" = 0

# No dashboard at all: install says so, remove says nothing.
setup none 0:0 0755
out="$(run install plex)"
check "no file: install says no card was added" grep -q "No dashboard config at $file, so no card was added\." <<<"$out"
out="$(run remove plex)"
check "no file: remove says nothing about it" bash -c '! grep -qi dashboard <<<"$1"' _ "$out"
check "and makes no file" test ! -e "$file"

# ---- A write that doesn't come out right -------------------------------------
setup broken 65534:65534 0755
put 65534:65534 0640 "$dashboard"
echo 1 > "$tmp/break"
out="$(run install plex)" || true
check "a write that comes out wrong is put back, and said" grep -q "Couldn't write $file; it was put back as it was\." <<<"$out"
check "the file is as it was, its owner's still" bash -c '[[ "$(cat "$1")" == "$2" && "$(stat -c %u:%g "$1")" == 65534:65534 ]]' _ "$file" "$dashboard"
check "nothing of its work is left" test "$(left)" = 0
echo 2 > "$tmp/break"
if out="$(run install plex)"; then r=went-on; else r=stopped; fi
check "a put-back that fails too stops stack, with the owner's put-back to run" bash -c '[[ "$1" == stopped ]] && grep -qF "nor put it back; put it back as its folder'"'"'s owner with: setsid -w env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin setpriv --reuid=65534 --regid=65534 --clear-groups --no-new-privs -- sh -c '"'"'cat > \"\$1\"'"'"' sh $2 < $3/services.yaml." <<<"$4"' _ "$r" "$file" "$bk" "$out"
# The command it prints puts the file back, as the folder's owner.
cmd="$(sed -n 's/.*put it back as its folder.s owner with: //p' <<<"$out" | sed 's/\x1b\[[0-9;]*m//g')"
bash -c "$cmd"
check "and that command puts the file back, as its owner's" bash -c '[[ "$(cat "$1")" == "$2" && "$(stat -c %u:%g "$1")" == 65534:65534 ]]' _ "$file" "$dashboard"
check "nothing of its work is left" test "$(left)" = 0
rm -f "$tmp/break"

if ((fails)); then echo "$fails failed"; exit 1; fi
echo "all passed"
