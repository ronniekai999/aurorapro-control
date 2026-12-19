# Container updates, Phase 1 on the server: the Store's engine and page (steps 1.2 to 1.4)

**Run Dec 8, 2026** (installed 22:46 Indianapolis, Dec 9 03:46 UTC, from 28389f0; both from the engine unit's last start and the archive's commit, neither program's hash read): Bazarr and Prowlarr updated `done`, and the first nightly check ran at 03:17 Indianapolis on Dec 9. Desktop drafts 3.2's copies were removed Dec 10. Section 9, the plumbing entries' first updates, hasn't run yet; nor has rule 7's first removal (step 13, at Dec 16's nightly check). Steps 0.2 to 0.6 run again before section 8's or 9's next update, with the `docs/nosuid-mounts.md` check and a look at Homepage's tile and Uptime Kuma: their outputs from Dec 8 weren't sent back. This is container updates' step 4.1 (`plans/pending/container-updates.md`, Phase 4), written Dec 8, 2026. It deploys steps 1.2, 1.2b, 1.2c, 1.3 and 1.4 in one go (1.1 went earlier with desktop drafts 3.2), then runs the first updates: Bazarr, one media app, and later each plumbing entry's updates from the command line (section 9) until one of each has ended `done`.

Use green `main` after the final merges of #51 and #54. #55 brought in earlier versions of both steps. The final #51 protects the operator's recovery commands, and the final #54 protects Caddy during put-back. Step 0.0 checks that the source contains both follow-ups.

**What changes:**
- **The Store's engine and page** (`/usr/local/sbin/aurora-store`, `aurora-store-page`), built by `deploy/install.sh`. Since the live engine (desktop drafts 3.2's deploy, `main` at #46's merge, `235fa19`, with container updates 1.1's check) they bring:
  - **1.2** (#47): an update of one entry, its databases copied first, put back on failure; `aurora-store recover` for an update, and `--restore-again`.
  - **The 1.2 lows, part B** (#52): room counted per filesystem, names Docker could read as an id refused, folders' owners and modes set back, the page not handed an update's copies list.
  - **1.2b** (#49): `apply-settings`; a moved tag onto a failed image offered again; the candidates of entries missing or stopped for a week removed.
  - **1.2c** (#51): the page names update and apply-settings ops (Activity, an op's page).
  - **1.3** (#54): Caddy, Tinyauth, wg-easy and the monitoring entries, with their own probes.
  - **1.4** (#55): Update all.
  - **#53:** the proposer's socket also answers Lumi the cached update list (each entry's name and state, and the check's time). It can't start a check or an update.
- **Nothing else.** `stack`, the units, the page's route and tile, the proposer's user, Lumi, and every compose file stay as they are. Step 1 checks `deploy/` and `stack` against the live source.

**What it changes for you:**
- **Updates, from the command line, as root:** `aurora-store updates apply <name>`, `aurora-store updates apply --all` and `aurora-store updates apply-settings <name>`. The page lists update ops in Activity, but it has no Update button until step 2.1. Lumi gets no update tools until Phase 3.
- **An update stops its app** (both containers of a pair) while it copies its databases. That takes seconds (Plex's, about 320 MB on Dec 6, take longest). It then remakes the app from the new image and waits up to 10 minutes for it to answer. If it doesn't answer, the old image and the copies are put back.
- **While an update, a put-back or an Update all run is under way, the Store is busy:** the page's installs, removes and tile keys answer busy, and so does `aurora-store updates check`.
- **An update whose put-back fails ends `rollback_failed`.** Its app may be left stopped on purpose, and the Store refuses every op until `aurora-store recover` (section 10).
- **The nightly check (03:17, Indianapolis time) is unchanged:** it still changes no container. After it, the rollback tags and database copies of updates that ended more than a week ago are removed (rule 7).
- **Some things must never run while an op is under way or `rollback_failed`:** `stack update`, `setup.sh`, `stack install` and the others in section 12.

**How to run it:**
- **As root, in bash, inside `tmux` or `screen`, with Python 3 available.** A dropped SSH session in the middle of a step would leave it half done (implementer's choice).
- **At a quiet time, away from 03:17.** Step 3 restarts the engine and the page. A restart waits for a running check, and cuts its downloads short.
- **Don't use the Store page until step 4 is done.**
- **If a check doesn't match, stop there and send me what it printed.** Every step can be run again.
- **Nothing here prints a secret.** Commands print names, states, codes and counts. Only the `DOMAIN`, `APPDATA` and `COMPOSE_PROFILES` lines are read from `.env`, and none is printed (the last is only counted). Compose's own output is shown with every quoted string and `=value` masked. `aurora-store status` names who started a page op, so every `status` line below drops that line.

Which failures stop what:
- **The deploy stops** on any of these:
  - a failed check of mine (step 0.0);
  - an op or Update all run open (step 0.1);
  - Docker or compose not as step 0.2 says;
  - Caddy not answering, or a route that doesn't ask for Tinyauth's login (step 0.6);
  - a failed source check (step 1);
  - a `FAIL` from `install.sh` (step 3).
- **One entry's updates are held** while the deploy goes on, until I've looked. This happens when that entry fails:
  - its project's rule 9 checks (step 0.3);
  - its settings folder's checks (step 0.4);
  - its dry run (step 0.5);
  - its probe (step 0.6). Tinyauth's health path not answering `200` holds both Caddy and Tinyauth.

  The engine refuses such an update anyway, before anything changes (rule 4.1). Holding it just means we find out why before you try.
- **Every update is held** until I've looked if any of these is true: containerd or runc on another major version than the real suite ran on (step 0.2), less than 10 GiB free on the journal's or APPDATA's disk, or SELinux on (step 0.4).
- **Information only:** the images' declared volumes, extended attributes, the engine's `KillMode`, and restart policies. Send them; they go into container updates' record.

## 0. Before

### 0.0 Mine, before I send the source

In a clean checkout of aurorapro-control:
```
(
set -eu
git fetch origin
release=$(git rev-parse --verify origin/main)
for pr in 49 50 51 52 53 54 55 57; do
  merge=$(git log --first-parent --format=%H --grep "^Merge pull request #$pr " -1 "$release")
  if [ -z "$merge" ]; then echo "FAIL: missing PR #$pr on main" >&2; exit 1; fi
  git show -s --format='%h %s' "$merge"
done
status_merge=$(git log --first-parent --format=%H --grep '^Merge pull request #51 ' -1 "$release")
plumbing_merge=$(git log --first-parent --format=%H --grep '^Merge pull request #54 ' -1 "$release")
if ! git merge-base --is-ancestor "$status_merge" "$plumbing_merge" ||
   ! git diff --quiet "$plumbing_merge" "$release" -- store cmd deploy server go.mod go.sum Dockerfile; then
  echo 'FAIL: missing a safety follow-up or program changes after PR #54' >&2; exit 1
fi
echo 'both safety follow-ups present; no program change after PR #54'
git diff --quiet 235fa19 "$release" -- deploy server ||
  { echo 'FAIL: deploy or server changes since 235fa19' >&2; exit 1; }
echo 'deploy and server as at 235fa19'
git log --format='%H %s' -1 "$release"
)
```
It prints:
- the merge lines of #49, #50, #51, #52, #53, #54, #55 and #57;
- `both safety follow-ups present; no program change after PR #54`: the source includes the final #51 and #54 code and may include the runbook merge. `FAIL` stops the deploy;
- `deploy and server as at 235fa19`: `install.sh`, the units, the route, the tile and `stack` are what's live;
- the commit I name with the tarball.

Then, on that commit:
1. **CI.** Both jobs are green, `real-docker` included.
2. **The real suite on the server's Docker.** CI's `real-docker` job runs the suite on Docker 29.10.1 and checks the daemon's version. Note its containerd and runc versions for step 0.2.

### 0.1 The state

Define this check in the root Bash session. Reuse it in step R2 and R3. It reads the actual journal and run states and stops on malformed or unreadable records. It prints only counts.
```
store_idle() {
  python3 - /var/lib/aurora-store "${1:-}" <<'PYTHON'
import json
import stat
import sys
from pathlib import Path

root = Path(sys.argv[1])
before_deploy = sys.argv[2] == "before-deploy"
try:
    ops = []
    for folder in (root / "journal").iterdir():
        if not stat.S_ISDIR(folder.lstat().st_mode):
            continue
        try:
            ops.append(json.loads((folder / "op.json").read_text()))
        except FileNotFoundError:
            continue  # An op with no saved record has nothing to undo.
    try:
        updates = json.loads((root / "updates.json").read_text())
    except FileNotFoundError:
        updates = {}  # An engine that has never checked has no cache.
    if any(op["state"] not in {"running", "rollback_failed", "done", "rolled_back", "abandoned"}
           for op in ops):
        raise ValueError()
    runs = updates.get("runs", [])
    if not isinstance(runs, list) or any(
            run["state"] not in {"running", "done", "stopped"} for run in runs):
        raise ValueError()
    opened = sum(op["state"] in {"running", "rollback_failed"} for op in ops)
    updated = sum(op["kind"] in {"update", "apply_settings"} for op in ops)
    running = sum(run["state"] == "running" for run in runs)
except (OSError, AttributeError, KeyError, ValueError, TypeError):
    sys.exit("FAIL: the Store journal or update cache could not be read")
print(f"Open operations: {opened}")
print(f"Recorded updates or apply-settings operations: {updated}")
print(f"Running Update all runs: {running}")
sys.exit(int(bool(opened or running or (before_deploy and updated))))
PYTHON
}
```

Run this check before taking the deployment baseline:
```
store_idle before-deploy
```

All three counts must be `0`. The existing engine has never started an update or apply-settings operation. If a count is higher, or the check exits with an error, stop and inspect the state with the current engine before proceeding.

```
install -d -m 0700 /root/u14-backup
[ -e /root/u14-backup/started ] || date '+%F %T' > /root/u14-backup/started
sha256sum /opt/mediastack/stack | cut -c1-16
grep -ac 'X-Frame-Options' /usr/local/sbin/aurora-store; grep -ac 'left for recover' /usr/local/sbin/aurora-store
if [ ! -e /root/u14-backup/programs.sha256 ] && [ "$(grep -ac 'left for recover' /usr/local/sbin/aurora-store)" = 0 ] && [ "$(grep -ac 'X-Frame-Options' /usr/local/sbin/aurora-store)" -ge 1 ]; then
  t="$(mktemp /root/u14-backup/.programs.XXXXXX)" &&
    sha256sum /usr/local/sbin/aurora-store /usr/local/sbin/aurora-store-page > "$t" &&
    mv "$t" /root/u14-backup/programs.sha256
fi
wc -l < /root/u14-backup/programs.sha256
[ -e /root/u14-backup/newest-op.before ] || ls -1 /var/lib/aurora-store/journal | LC_ALL=C sort | tail -1 > /root/u14-backup/newest-op.before
cat /root/u14-backup/newest-op.before
ls /usr/local/sbin/aurora-store.bak-dd32 /usr/local/sbin/aurora-store-page.bak-dd32 2>/dev/null | wc -l
aurora-store list | awk '$2 == "on" {print $1}'
aurora-store updates
```

It prints:
- **`0d240f3177d3b8ca`:** 1.8's `stack`, which this deploy keeps.
- **`1` or more, then `0`:** the live engine is desktop drafts 3.2's. On a second try after step 3, the second count is `1` or more: this deploy's engine is live.
- **`2`:** the record of the live programs. It's written once, and only while desktop drafts 3.2's engine is live. Step 2 and the rollback check against it.
- **The newest op's id:** step 4 checks that no op starts between here and the engine's restart.
- **`2`:** desktop drafts 3.2's copies (`*.bak-dd32`) are still there. `0` is fine too: those copies are the way back only to the engine before the live one, and "Afterwards" removes them anyway.
- **The installed apps,** one a line: `bazarr`, `dozzle`, `speedtest-tracker`, and any draft. Each is a Store entry.
- **The list as the live engine's last check left it:** send it. Each entry reads one state. `not root's`, `settings changed`, `unreadable` and `split` are looked at in step 5.


### 0.2 Versions, and the engine's unit

```
docker version -f '{{.Server.Version}}'
docker compose version --short
command -v containerd >/dev/null && containerd --version | awk '{print "containerd " $3}' || echo "no containerd command"
command -v runc >/dev/null && runc --version | head -1 || echo "no runc command"
docker info -f 'the daemon: containerd {{.ContainerdCommit.ID}}, runc {{.RuncCommit.ID}}'
docker info --format '{{json .DriverStatus}}' | grep -c io.containerd.snapshotter.v1
systemctl show aurora-store -p KillMode -p Restart -p TimeoutStopUSec
```

It prints:
- **`29.10.1`:** the Docker the real suite ran on (step 0.0).
  - Another 29.x: stop, and send it. I run the suite on that version before you go on (implementer's choice). CLAUDE.md asks only for the same major version, but CI can pin the exact one.
  - Another major version: stop.
- **`5.8.1`:** the compose version the dry-run guard's lines were pinned for. Anything else: stop. Every update, and every compose a put-back runs, would refuse until a PR pins that version's lines (section 11.6), so deploying gains nothing until then.
- **containerd's and runc's versions, then the daemon's two commits:** send them. I compare them with the suite's run. A different major version of either holds the first update until I've run the suite with it (implementer's choice).
- **`1`:** the containerd image store (Docker 29's default). The engine's removal of images is written for both stores.
- **`KillMode=mixed`, `Restart=on-failure`, `TimeoutStopUSec=15min`** (the 1.2 lows, item 33).
  - On a crash, systemd kills whatever is left of the engine (its `docker` and `compose` clients) before it starts the engine again. With `mixed`, the final SIGKILL takes the whole unit.
  - A stop the Docker daemon still had under way for them goes on. The next start's recover settles it first (rule 5).
  - This is read here, not tested on the live server: killing the live engine to see isn't worth it (implementer's choice).
  - Anything else: send it.

### 0.3 Rule 9's checks, and restart policies

The engine runs compose in a project it didn't write only when the project is root's alone and its compose files name nothing it doesn't check (rule 9). These read names, owners, modes and counts only:
```
cd /opt/mediastack
for d in / /opt /opt/mediastack /opt/mediastack/seerr /opt/mediastack/tinyauth /opt/mediastack/monitoring; do stat -c '%n %U %A %F' "$d"; done
for f in docker-compose.yml docker-compose.override.yml .env wg-easy-init.env seerr/compose.yaml seerr/.env tinyauth/compose.yaml tinyauth/.env monitoring/compose.yaml monitoring/.env; do
  if [ -e "$f" ] || [ -L "$f" ]; then stat -c '%n %U %A %F %s' "$f"; else echo "$f none"; fi
done
c="docker-compose.yml docker-compose.override.yml seerr/compose.yaml tinyauth/compose.yaml monitoring/compose.yaml"
for f in $c; do [ -e "$f" ] && printf '%s %s %s\n' "$f" "$(grep -cE '^[[:space:]]*-?[[:space:]]*(include|extends|label_file)[[:space:]]*:' "$f")" "$(awk 'NR > 1 && /^---[[:space:]]*$/' "$f" | wc -l)"; done
for f in $c; do [ -e "$f" ] && grep -A6 -E '^[[:space:]]*env_file[[:space:]]*:' "$f" | grep -oE '[[:alnum:]_./-]*\.env\b'; done | sort | uniq -c
grep -m1 '^COMPOSE_PROFILES=' .env | cut -d= -f2- | tr -d "\"' " | tr ',' '\n' | grep -cxE 'plex|vpn'
for n in sabnzbd prowlarr sonarr sonarr4k radarr radarr4k emby plex homepage seerr autokuma beszel-agent diun caddy tinyauth wg-easy $(aurora-store list | awk '$2 == "on" {print $1}'); do
  docker inspect --type container -f '{{.Name}} {{.HostConfig.RestartPolicy.Name}} {{.State.Status}}' "$n" 2>/dev/null || echo "/$n none"
done | sed 's#^/##'
```

It prints:
- **The folders.** Each is `root`'s, a `directory`, with no `w` in the group's or others' places of its mode (the 6th and 9th characters). Only `/` and `/opt`, the folders above the projects, may end in `t` (sticky) instead. A project folder gets no such exception.
- **The files.** Each is `root`'s, a `regular file`, with no `w` but the owner's. Each compose file is at most 1048576 bytes. A file that isn't there prints `none`. That's fine for an override or a project's `.env` it doesn't have (`monitoring/.env`), and for `wg-easy-init.env` once `setup.sh` has removed it: say which.
- **Each compose file, then two counts.** The first counts `include`, `extends` or `label_file` keys anywhere in the file, `develop.watch` items included. The second counts extra YAML documents. Both must be `0`.
- **The env files the compose files name,** with counts: only `.env` and `wg-easy-init.env` (written `./wg-easy-init.env`). It shows only names ending in `.env`. The engine reads every `env_file` itself, so another name would show at step 5 as that project's entries reading `not root's`.
- **`2`:** both the `plex` and `vpn` profiles are on in `COMPOSE_PROFILES`. This prints a count, never the value. An entry whose profile is off (Plex, or wg-easy) reads `unreadable` at every check, because compose's `config --hash` doesn't know its service. That's fine if you don't use it: say which.
- **Each listed container, its restart policy and its state:** `unless-stopped running`. `<name> none` means there's no such container: Plex, when it isn't installed.
  - `always`: send me the name. A container a failed put-back leaves stopped on purpose would start again at Docker's next restart, on half-restored files.
  - `no`: the container won't come back after a reboot. That's its own matter.

A failure here doesn't stop the deploy. That project's entries read `not root's` at every check, and their updates are refused. I look at it before you update any of them.

### 0.4 The settings folders, their filesystems, and room

An update copies an entry's listed files from the folder mounted at its settings path. That folder must be a real folder under `APPDATA`, with no link in its path (rule 6). The rename check (rule 4.1) and room are judged per filesystem, by `st_dev` (the 1.2 lows, item 4). This block prints paths, device numbers, types and counts:
```
A=$(grep -m1 '^APPDATA=' /opt/mediastack/.env | cut -d= -f2- | tr -d "\"'")
mnt() { docker inspect --type container -f "{{range .Mounts}}{{if eq .Destination \"$2\"}}{{.Source}}{{end}}{{end}}" "$1" 2>/dev/null; }
xa() { command -v getfattr >/dev/null || { echo "no getfattr"; return; }
  find "$1" -maxdepth 6 \( -name Metadata -o -name metadata -o -name Media -o -name Cache -o -name cache -o -name MediaCover -o -name logs -o -name Backups -o -name transcoding-temp \) -prune -o -type f \( -name '*.db*' -o -name '*.sqlite*' -o -name '*.xml' -o -name '*.ini' -o -name '*.yaml' -o -name '*.json' \) -print0 2>/dev/null |
    xargs -0 -r getfattr -m - --absolute-names 2>/dev/null | grep -c '^# file:'; }
for ct in sabnzbd:/config prowlarr:/config sonarr:/config sonarr4k:/config radarr:/config radarr4k:/config emby:/config plex:/config seerr:/app/config autokuma:/data diun:/data tinyauth:/data wg-easy:/etc/wireguard bazarr:/config speedtest-tracker:/config $(aurora-store list | awk '$2 == "on" && /Installed from a draft/ {print $1":/config"}'); do
  n=${ct%%:*}; s=$(mnt "$n" "${ct#*:}")
  if [ -z "$s" ]; then echo "$n: no ${ct#*:} mount"; continue; fi
  case "$s/" in "$A"/?*) u="under APPDATA";; *) u="NOT under APPDATA";; esac
  [ "$(realpath -e -- "$s" 2>/dev/null)" = "$s" ] && l="no link" || l="a LINK in its path, or not there"
  echo "$n: $u, $l, dev $(stat -c %d -- "$s") $(stat -f -c %T -- "$s"), xattrs $(xa "$s")"
done
for p in / /var/lib/aurora-store "$A"; do echo "$(stat -c %d -- "$p") $(stat -f -c %T -- "$p") $p"; done
findmnt -rn -o TARGET,FSTYPE | awk -v a="$A/" 'index($1, a) == 1'
for p in /var/lib/aurora-store "$A" "$(docker info -f '{{.DockerRootDir}}')" /var/lib/containerd; do
  [ -d "$p" ] && stat -f -c '%a %S' -- "$p" | awk -v p="$p" '{b = $1 * $2; printf "%s: %.1f GiB free%s\n", p, b / 1073741824, (b < 10737418240 ? ": HOLD" : "")}'
done
if command -v getenforce >/dev/null; then getenforce; elif [ -e /sys/fs/selinux/enforce ]; then echo "SELinux enforce=$(cat /sys/fs/selinux/enforce)"; else echo "no SELinux"; fi
for n in sabnzbd prowlarr sonarr sonarr4k radarr radarr4k emby plex homepage seerr autokuma beszel-agent diun caddy tinyauth wg-easy $(aurora-store list | awk '$2 == "on" {print $1}'); do
  docker inspect --type container -f '{{.Name}}:{{range $k, $v := .Config.Volumes}} {{$k}}{{end}} |{{range .Mounts}}{{if eq .Type "volume"}} {{.Destination}}{{end}}{{end}}' "$n" 2>/dev/null
done | sed 's#^/##'
```

It prints:
- **One line per entry with a settings folder:** `<name>: under APPDATA, no link, dev <N> ext2/ext3, xattrs 0`. `ext2/ext3` is how `stat` names ext4.
  - The `dev` number should be the same for all of them: one filesystem. Sending them is enough.
  - `no … mount`: Plex isn't installed, or a draft mounts its settings elsewhere. Send it.
  - **`NOT under APPDATA`, or a link:** that entry's updates are refused (rule 6). Seerr is the one to watch (the 1.2 lows, item 29). Send it.
  - **A type other than `ext2/ext3` or `xfs`** (`fuse`, `fuseblk`, `nfs`): rule 4.1's rename check may refuse it, and a restore's `chown` isn't tested there. That entry is held.
  - **`xattrs`:** how many of its database and settings files carry extended attributes. Copies and restores keep none (the 1.2 lows, item 30). `0` is expected. `no getfattr` is fine with no SELinux. A count above `0`: send me the attribute names with `getfattr -m - --absolute-names <file>`, which prints names, never values.
- **`/`, the journal and `APPDATA`:** device, type and path. All three should show the same device: the journal and every settings folder are on one filesystem, and room there is added up exactly (#52).
- **Mounts inside `APPDATA`:** nothing is expected. A line means a filesystem inside a settings folder (Plex's `Library` on another disk, say). Since #52, its room is counted on its own disk. Send it.
- **Free space:** the journal's, `APPDATA`'s, Docker's and containerd's folders, each `… GiB free`. Below 10 GiB it says `: HOLD`, and every update is held (implementer's choice).
  - Rule 4.1 needs twice an entry's copies plus 5 GiB on a shared disk. That's under 6 GiB for Plex's databases on Dec 6, and more with a desktop draft's whole-folder copy (up to 2 GiB).
  - A check downloads nothing with under 10 GiB free on Docker's disk.
- **`no SELinux`, or `Disabled`:** fine. `Permissive` or `Enforcing`: every update with copies is held until I've looked. A restored file gets its folder's default label, which a container mounted with `:Z` may not read.
- **Each listed container, the volumes its image declares, then after `|` the volumes Docker mounted for it** (the 1.2 lows, item 32). LinuxServer's images declare `/config`, which is a bind mount on the server, so nothing should follow the `|`.
  - A path after the `|` is an anonymous volume. Its put-back leaves that container to compose's own recreate, which keeps a moment CLAUDE.md names ("a container with an anonymous volume").
  - Send me what you get either way.

### 0.5 Compose's dry runs

Before anything stops, an update runs compose's dry run of `up -d --no-deps <its services>` and refuses unless every line is one the guard pins (rule 3; the 1.2 lows, item 28). With nothing changed, each running container should give one line, ` Container <name> Running `. Any other line (a warning about an unset variable or an obsolete `version`, an orphan container in the project) refuses every update of that project.

This runs the dry run as the engine runs it, under the engine's unit sandbox (`systemd-run` with its `ProtectHome`, `PrivateTmp` and `NoNewPrivileges`), so root's shell environment plays no part (implementer's choice). A dry run changes nothing:
```
re='^ Container ([A-Za-z0-9][A-Za-z0-9_.-]*) Running $'
dry() { # dry <project folder> <compose files> -- <services>
  local d=$1 f=() out rc ok=0 other=0 got="" l n; shift
  while [ "$1" != -- ]; do [ -e "$d/$1" ] && f+=(-f "$d/$1"); shift; done; shift
  out=$(systemd-run --quiet --wait --pipe --collect -p ProtectHome=read-only -p PrivateTmp=yes -p NoNewPrivileges=yes -- \
    docker compose --project-directory "$d" "${f[@]}" up -d --no-deps --dry-run "$@" --pull=never 2>&1 </dev/null); rc=$?
  while IFS= read -r l; do
    [ -z "${l//[[:space:]]/}" ] && continue
    if [[ $l =~ $re ]]; then ok=$((ok + 1)); got+=" ${BASH_REMATCH[1]}"; else other=$((other + 1)); fi
  done <<<"$out"
  [ "$(printf '%s\n' $got | sort)" = "$(printf '%s\n' "$@" | sort)" ] && n="its own" || n="NOT its own"
  echo "$*: exit $rc, $ok Running ($n), $other other"
  [ "$other" = 0 ] || printf '%s\n' "$out" | grep -vE "$re" | grep -v '^[[:space:]]*$' | sed -E 's/"[^"]*"/"…"/g; s/=[^[:space:]]*/=…/g; s/^/    /'
}
M="docker-compose.yml docker-compose.override.yml"
for s in sabnzbd prowlarr "sonarr sonarr4k" "radarr radarr4k" emby plex homepage caddy wg-easy; do dry /opt/mediastack $M -- $s; done
dry /opt/mediastack/seerr compose.yaml -- seerr
dry /opt/mediastack/tinyauth compose.yaml -- tinyauth
for s in autokuma beszel-agent diun; do dry /opt/mediastack/monitoring compose.yaml -- $s; done
for a in $(aurora-store list | awk '$2 == "on" {print $1}'); do dry "/opt/mediastack/apps/$a" compose.yaml -- "$a"; done
```

It prints one line per entry, like `sabnzbd: exit 0, 1 Running (its own), 0 other`, or `sonarr sonarr4k: exit 0, 2 Running (its own), 0 other` for a pair.
- **Anything else holds that entry.** Its other lines follow it, indented, with quoted strings and `=values` masked: send them. Most likely they're a compose warning, which is fixed in the project's own files: by a reviewed PR for `server/`'s, by hand for the server-only ones (the override, Seerr's, Tinyauth's).
- **Plex, when it isn't installed or its profile is off:** not `1 Running`, with a line about the missing service or container. That's expected.

### 0.6 The probes, and Caddy's guard

Rule 4.1 asks each app once before an update, on the address Docker publishes its port at, and refuses one that doesn't answer. These ask what the engine will ask: Homepage's allowed hosts (the 1.2 lows, item 27), SABnzbd's host check on its `ADMIN_BIND` address (PR #47's review, round 7), and Tinyauth's health path (the plan's "Not yet specified"). They print codes, never addresses:
```
probe() { # probe <container> <port> <path>
  local a
  a=$(docker port "$1" "$2/tcp" 2>/dev/null | head -1 | sed -E 's/^0\.0\.0\.0:/127.0.0.1:/; s/^\[::\]:/[::1]:/')
  if [ -z "$a" ]; then echo "$1: no published port"; return; fi
  echo "$1: $(curl -q -s -o /dev/null -m 10 -w '%{http_code}' "http://$a$3")"
}
probe bazarr 6767 /api/system/ping
probe speedtest-tracker 80 /api/healthcheck
probe dozzle 8080 /healthcheck
probe sabnzbd 8080 '/sabnzbd/api?mode=version'
probe prowlarr 9696 /prowlarr/ping
probe sonarr 8989 /sonarr/ping
probe sonarr4k 8989 /sonarr4k/ping
probe radarr 7878 /radarr/ping
probe radarr4k 7878 /radarr4k/ping
probe emby 8096 /System/Info/Public
probe plex 32400 /identity
probe homepage 3000 /api/healthcheck
probe seerr 5055 /api/v1/status
probe wg-easy 51821 /
echo "tinyauth: $(curl -q -s -o /dev/null -m 10 -w '%{http_code}' http://127.0.0.1:3010/api/healthz)"
D=$(grep -m1 '^DOMAIN=' /opt/mediastack/.env | cut -d= -f2- | tr -d "\"'")
ua='Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0 Safari/537.36 aurora-store'
echo "summary: $(curl -q --noproxy '*' -s -o /dev/null -m 10 -w '%{http_code}' --resolve "store.$D:443:127.0.0.1" "https://store.$D/api/summary")"
guard_probe() { # guard_probe <host> <path> <label>
  curl -q --noproxy '*' -s -o /dev/null -D - -m 10 -H 'Accept: text/html' -A "$ua" --resolve "$1:443:127.0.0.1" "https://$1$2" |
    python3 -c '
import sys
from urllib.parse import parse_qs, unquote, urlsplit

host, label = sys.argv[1:]
code, headers = "000", {}
for line in sys.stdin:
    if line.startswith("HTTP/"):
        fields = line.split()
        code = fields[1] if len(fields) >= 2 and fields[1].isdigit() else "000"
        headers = {}
    elif ":" in line:
        name, value = line.split(":", 1)
        headers.setdefault(name.lower(), value.strip())
ok = code == "401" and bool(headers.get("x-tinyauth-location"))
if 300 <= int(code) < 400:
    try:
        loc = urlsplit(headers.get("location", ""))
        redirect = parse_qs(loc.query, keep_blank_values=True).get("redirect_uri", [""])[0]
        ok = unquote(loc.path) == "/login" and redirect.startswith("https://" + host + "/")
    except ValueError:
        ok = False
print(f"{label}: {code} " + ("Tinyauth login" if ok else "NOT Tinyauth login"))
sys.exit(0 if ok else 1)
' "$1" "$3"
}
(
failed=0
for p in / /API/SUMMARY '/api/summary?x'; do guard_probe "store.$D" "$p" "$p" || failed=1; done
guard_probe "$D" '/sonarr/' 'stack /sonarr/' || failed=1
if [ "$failed" != 0 ]; then echo 'FAIL: Caddy guard check' >&2; exit 1; fi
)
docker exec caddy caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile >/dev/null 2>&1; echo "caddy validate: exit $?"
```

It prints:
- **Each app, `200`.** wg-easy's front page may also answer a 3xx, `401` or `403` (a redirect to its login counts). A Store app or Plex that isn't installed prints `no published port`.
  - **Another code, or `000`** (no answer), holds that entry: its update would be refused ("isn't answering now"). Homepage answering `400` means its allowed hosts don't take the probe's address. SABnzbd answering `403` means its host check doesn't take its own published address. Send it.
- **`tinyauth: 200`:** Tinyauth's health path is `/api/healthz` (from v4 on), which the engine asks once the Tinyauth health fix is deployed. Anything else holds Caddy's and Tinyauth's updates, both of which judge by it. Their refusals change nothing. Caddy's and Tinyauth's updates (sections 9.1 and 9.2) also need the engine with that fix (`docs/container-updates-u21-deploy.md`): `grep -ac '/api/healthz' /usr/local/sbin/aurora-store` prints `1` or more. Phase 1's engine asks v3's `/api/healthcheck`, which the live v5.2.0 answers 404, so it refuses both (nothing changes).
- **`summary:` any code:** Caddy answers the Store tile's route (`200`, or `503` when the page's check is off). `000` means Caddy didn't answer: stop.
- **`/`, `/API/SUMMARY`, `/api/summary?x` and `stack /sonarr/`, each `Tinyauth login`:** the three Store routes and the stack route all ask for Tinyauth's login. `NOT Tinyauth login` means a required check failed. Stop and send the code.
- **`caddy validate: exit 0`:** the live Caddyfile validates. Anything else holds Caddy's update. Its validate would refuse with both images and leave it as it is.

## 1. The source

I send `aurorapro-control-src-u14.tar.gz`, a `git archive --prefix=aurorapro-control/` of step 0.0's commit, with the exact commit and full SHA-256 checksum.
```
(
set -eu -o pipefail
archive=/root/aurorapro-control-src-u14.tar.gz
read -r -p 'Enter the published 64-character SHA-256: ' expected
[[ "$expected" =~ ^[0-9a-f]{64}$ ]]
printf '%s  %s\n' "$expected" "$archive" | sha256sum --strict -c -
prefix=$(tar -tzf "$archive" | cut -d/ -f1 | sort -u)
[ "$prefix" = aurorapro-control ]
echo "$prefix"
cd /opt/mediastack/store
rm -rf src.new
mkdir src.new
tar -xzf "$archive" -C src.new --strip-components=1
grep -c 'left for recover' src.new/store/engine/updateall.go
grep -c '"GET /v1/updates"' src.new/store/api/propose.go
grep -c errIDLike src.new/store/engine/update.go
grep -c ConfirmedUncopiedStop src.new/store/page/flow.go
grep -c caddyPutBackPlan src.new/store/engine/putback.go
old=src
if [ -e /root/u14-backup/src.before ]; then old=/root/u14-backup/src.before; fi
diff -rq "$old/deploy" src.new/deploy >/dev/null
cmp -s "$old/server/stack" src.new/server/stack
echo "deploy files and stack same"
install_script=install.sh
if [ -e /root/u14-backup/install.sh.before ]; then install_script=/root/u14-backup/install.sh.before; fi
cmp -s "$install_script" "$old/deploy/install.sh"
echo "install.sh baseline matches its source"
)
```

It prints:
- `OK` for the archive's full SHA-256;
- `aurorapro-control`;
- five counts, each `1` or more: Update all (#55), the proposer's update list (#53), the id-like names check (#52), and the final #51 and #54 safety changes are in the source;
- `deploy files and stack same`: only the programs change;
- `install.sh baseline matches its source`: the original installed script matches the original source.

## 2. Back up

Run it on every try. A second try keeps the first try's copies, which are from before this deploy, and puts the new source in place again. A program's copy gets its `.bak-u14` name only once it's whole.
```
(
set -eu -o pipefail
cd /opt/mediastack/store
store_idle before-deploy
test -d src.new
backup=/root/u14-backup
stage=$(mktemp -d "$backup/.stage.XXXXXX")
if [ ! -e "$backup/install.sh.before" ]; then
  cp -p install.sh "$stage/install.sh"
  mv -T "$stage/install.sh" "$backup/install.sh.before"
fi
if [ ! -e "$backup/src.before" ]; then
  cp -a src "$stage/src"
  mv -T "$stage/src" "$backup/src.before"
fi
if [ ! -e "$backup/updates.json.before" ] && [ -e /var/lib/aurora-store/updates.json ]; then
  cp -p /var/lib/aurora-store/updates.json "$stage/updates.json"
  mv -T "$stage/updates.json" "$backup/updates.json.before"
fi
for f in /usr/local/sbin/aurora-store /usr/local/sbin/aurora-store-page; do
  if [ -e "$f.bak-u14" ]; then
    echo "$f.bak-u14 kept from before"
  else
    cp -p "$f" "$f.bak-u14.new"
    cmp -s "$f" "$f.bak-u14.new"
    mv -T "$f.bak-u14.new" "$f.bak-u14"
    echo "$f backed up"
  fi
done
awk '{print $1 "  " $2 ".bak-u14"}' "$backup/programs.sha256" | sha256sum --strict -c -
grep -ac 'X-Frame-Options' /usr/local/sbin/aurora-store.bak-u14
grep -ac 'left for recover' /usr/local/sbin/aurora-store.bak-u14 || [ "$?" = 1 ]
cmp -s "$backup/install.sh.before" "$backup/src.before/deploy/install.sh"
echo "install.sh.before is the old source's"
grep -c 'left for recover' src.new/store/engine/updateall.go
stat -c '%a %U' "$backup"
previous=$(mktemp -d "$PWD/.u14-source.XXXXXX")
if [ -e src ]; then mv -T src "$previous/src"; fi
if ! mv -T src.new src; then
  if [ -d "$previous/src" ]; then mv -T "$previous/src" src; fi
  echo 'FAIL: could not put the verified source in place' >&2; exit 1
fi
rm -r -- "$stage" "$previous"
)
```

It prints:
- **`… backed up`** for both programs, or `… kept from before`.
- **`OK`** for both: the copies match step 0.1's record.
- **`1` or more, then `0`:** the copies are desktop drafts 3.2's programs.
- **`install.sh.before is the old source's`:** the rollback's `install.sh` matches the archived source.
- **`1`:** the new source is in place.
- **`700 root`.**

`updates.json.before` is the update list as the live engine left it (image ids and states, no secret). The new engine adds fields to that file. An older engine reads it as it is, so the rollback doesn't need it; it's kept as the file was before this deploy.

## 3. Install

`install.sh` puts the new engine in place and restarts it, then the page: it stops the page's socket and service, and starts them again on the new page. A restart of the engine waits for an op or a check under way. With nothing open (step 0.1), it puts nothing back and starts in seconds.
```
(
set -eu
cd /opt/mediastack/store
store_idle before-deploy
cp src/deploy/install.sh .
env -u PAGE_NAMES_FILE -u PAGE_ASK_NAMES SRC="$PWD/src" STACK_DIR=/opt/mediastack bash install.sh
grep -ac 'left for recover' /usr/local/sbin/aurora-store
grep -ac 'part of Update all' /usr/local/sbin/aurora-store-page
)
```

It asks nothing. Among its lines, check for:
- the units `unchanged`;
- `aurora-store is running`;
- `aurora-store-page is running`, `no name: 403` and `an allowed name: 200, with the catalog from the engine`;
- `/opt/mediastack/caddy-apps/store.caddy unchanged`;
- `/opt/mediastack/stack unchanged`;
- the Store tile `unchanged`;
- under `== the catalog`, the three apps, `on`;
- `the proposer's socket answers the proposer only`;
- `Done.`

Its `WARN couldn't read Tinyauth's user list` line, if it prints one, is the same as at the earlier deploys.

Then `1` or more, twice: the new engine and page are live.

If it stops with a `FAIL` line, don't go on, and send it to me:
- **Before `== the engine`:** nothing is replaced but the Store's source and its `install.sh` (steps 2 and 3). Don't roll back. If you stop the deploy there, put the source back, so that a later `install.sh` can't deploy this release without these checks:
  ```
  if [ "$(grep -ac 'left for recover' /usr/local/sbin/aurora-store)" = 0 ]; then
    cd /opt/mediastack/store && [ -d /root/u14-backup/src.before ] && rm -rf src && cp -a /root/u14-backup/src.before src && cp -p /root/u14-backup/install.sh.before install.sh && echo "the Store's source put back" || echo "the Store's source NOT put back"
  else echo "this deploy's engine is live: the Store's source stays"; fi
  ```
- **Under `== the engine` or later:** roll back (R2, then R3).
- **Under `== the proposer's socket`, at the very end:** everything else is installed and working. Send it to me before rolling back. Lumi's mcp-store is the only caller there.

To go on later, start again at step 0.

## 4. After the install

```
for unit in aurora-store.service aurora-store-page.socket aurora-store-page.service; do
  systemctl is-active "$unit" || break
done
[ "$(ls -1 /var/lib/aurora-store/journal | LC_ALL=C sort | tail -1)" = "$(cat /root/u14-backup/newest-op.before)" ] && echo "no op since step 0" || echo "AN OP since step 0"
store_idle
aurora-store activity >/dev/null && echo "activity reads"
runuser -u aurora-store-propose -- curl -q -s -o /dev/null -w '%{http_code}\n' -m 10 --unix-socket /run/aurora-store-propose/propose.sock http://store/v1/updates
curl -q -s -o /dev/null -w '%{http_code}\n' -m 10 --unix-socket /run/aurora-store-propose/propose.sock http://store/v1/updates
D=$(grep -m1 '^DOMAIN=' /opt/mediastack/.env | cut -d= -f2- | tr -d "\"'")
curl -q -s -o /dev/null -w '%{http_code}\n' -m 10 --unix-socket /var/lib/aurora-store-page/sock/page.sock "http://store.$D/api/summary"
docker exec mcp-store mcp-store check
aurora-store updates | head -1
```

It prints:
- **`active`** three times.
- **`no op since step 0`:** the restart cut nothing off. `AN OP since step 0`: stop and send me `aurora-store activity | head -3`.
- **`0` open operations and running Update all runs.**
- **`activity reads`.** An error instead (the engine not answering) is a stop.
- **`200`:** the proposer (Lumi's mcp-store) is answered the cached update list (#53). It still starts nothing: a check or an update needs the main socket.
- **`403`:** root is refused there, as for every route of that socket.
- **`200`:** the page answers the tile, which it does only while its check of Tinyauth (local users only) is on. A `503` means that check is off: send it.
- **`mcp-store check`'s two `OK` lines:** Lumi still talks to the restarted engine.
- **`checked <date> <time> (asked by the schedule)`:** the list the old engine's last check wrote, read by the new one.

Then, in a browser, on the Store page:
- It opens after Tinyauth's login.
- **Activity** lists the old ops as before.

## 5. The first check

```
aurora-store updates check
docker image ls aurora-store/candidate --format '{{.Tag}} {{.Size}}'
```

It prints:
- `checking ...`, then the list: each entry's name (a pair with its two services), group, state and why, then `N to update`.
- Each candidate the check downloaded, with its size.

Send me both. For each state:
- **`update`, `current`, `pinned`:** as expected.
- **`not root's`:** that project failed step 0.3. Its entries are refused until it's fixed.
- **`settings changed`:** its container doesn't match its compose files: section 11.1. wg-easy may read so (its container was made without the override, and `setup.sh` removes its env file), though Dec 7's check found none.
- **`unreadable`:** a read failed.
  - An entry whose profile is off reads so (step 0.3's count).
  - Otherwise, `journalctl -u aurora-store --since -15min -o cat | grep -c .` says whether the engine logged why. Its lines name files and reasons, never a value, so send them with the entry.
- **`split`:** section 11.3.
- **`missing` or `stopped`:** its container isn't there, or isn't running. An update never starts one.
- **`failed last time`:** can't be yet. No update has run, so send it.

A check asked within 15 minutes of another answers `xx a check was asked for less than 15 minutes ago (Docker Hub's limits); try again in …`: wait that long and run it again.

## 6. The first update: Bazarr

A Store app first (the plan's Phase 4): Bazarr copies two files (`db/bazarr.db` and `config/config.yaml`) and answers a health path of its own.
```
aurora-store updates | awk '$1 == "bazarr"'
```
It prints `bazarr  store  update  <why>`.
- **`current`:** there's nothing to update yet. Wait for a morning whose list shows it `update` (LinuxServer rebuilds its images about weekly), and go on with this step then (implementer's choice: the plan names Bazarr. Starting with another Store app is the alternative: Dozzle copies nothing, and Speedtest Tracker's probe also asks Laravel about its migrations).
- **Anything else:** send it.

Then:
```
aurora-store updates apply bazarr
```
It prints:
- `update bazarr: <why>, from <id> to <id>.`, what an update does, and `Go ahead? [y/N]`: answer `y`.
- `journal: <op id>`.
- The op's log as it runs: the checks (the probe, the settings, the folders, the rename check, room), the tags, the stop, the copies, the new container, its answer.
- It ends with no `xx` line (exit `0`). A line starting `!` is a warning: send it.

**Refused before anything changed** (rule 4.1): it prints `xx <why>` with no `journal:` line. Nothing has changed and nothing is journaled. Send me the line.

**Ending otherwise:** section 10.

Then:
```
op=$(ls -1 /var/lib/aurora-store/journal | LC_ALL=C sort | tail -1); echo "$op"
aurora-store status "$op" | sed '/^started from the Store page/d' | head -2
aurora-store updates | awk '$1 == "bazarr"'
docker inspect -f '{{.State.Status}} {{.RestartCount}} {{.Config.Image}}' bazarr
docker image ls aurora-store/rollback --format '{{.Tag}}'
find "/var/lib/aurora-store/journal/$op/copies" -type f | wc -l
stat -c '%a %U' "/var/lib/aurora-store/journal/$op" "/var/lib/aurora-store/journal/$op/copies"
```
It prints:
- the op's id, ending `-update-bazarr`;
- `update bazarr: done`, then `started from the command line`;
- `bazarr  store  current`;
- `running 0 lscr.io/linuxserver/bazarr:latest` (its reference, as its compose file names it);
- `bazarr-<op id>`: the old image, kept a week (rule 7) for a way back by hand;
- `2` or more: its two files, with any `-wal` and `-shm`;
- `700 root` twice: the copies hold Bazarr's keys, root's alone.

Then by hand:
- **Bazarr** opens after Tinyauth's login. Its System, then Status, shows the new version.
- **Homepage's Bazarr tile** shows its numbers. An update doesn't touch `apps/bazarr/.env`, so its key is the same.
- **Uptime Kuma's Bazarr monitor** is up.
- **On the Store page, Activity** shows an Update line for Bazarr, from the command line, `done`. Its page opens from there.
- **Two minutes on, the check in `docs/nosuid-mounts.md`:** the update made a new container. It prints the usual lines and the same N.

## 7. One media app

The first of Prowlarr, Radarr and Sonarr that reads `update`, in that order (implementer's choice). Prowlarr is one container with a small database, and nothing breaks for viewers while it's down. Radarr and Sonarr are pairs: both containers of a pair stop and update together. The alternatives are your pick of any media app, or Homepage, which copies nothing.
```
aurora-store updates | awk '$1 == "prowlarr" || $1 == "radarr" || $1 == "sonarr"'
aurora-store updates apply <that entry>
```
It reads as Bazarr's did in step 6. The copies are `config.xml` and every `*.db` (`logs.db` included) with their side files.

Then step 6's block with the entry's name in place of `bazarr`. For a pair, also:
```
for c in sonarr sonarr4k; do echo "$c $(docker inspect -f '{{.State.Status}} {{.RestartCount}}' "$c") $(docker inspect -f '{{.Image}}' "$c" | cut -c8-19)"; done
```
Read `radarr` for `sonarr` if it's that pair. Both should be `running 0` on the same image id.

By hand: the app's page opens (both, for a pair), and its System, then Status, shows the new version. For Prowlarr, test an indexer.

With step 6 and this one done, and the nightly check run once (step 13), the deploy is done: send me what steps 0 to 7 printed (Afterwards).

## 8. The other entries

Update each as it reads `update`, one at a time, with `aurora-store updates apply <name>`, as in step 7. Notes by entry:
- **SABnzbd:** a download under way stops while it copies, and goes on after.
- **Emby, Plex:** streams drop while it's down.
- **Plex:** on `VERSION: latest` it downloads its own newest version at every start, which the Store neither updates nor puts back. The list says so in its WHY column. The update records the version Plex ran before (`aurora-store status <op>`), for section 11.4.
- **Emby:** its override names `:beta`, so its update may be a change of reference: section 11.5.
- **Homepage, Dozzle, Caddy, the Beszel agent:** copy nothing.
- **Speedtest Tracker:** its probe also asks Laravel whether a migration is still to run, as its install does.
- **Seerr:** updates only with its settings folder under `APPDATA` (step 0.4).
- **An installed draft:** copies its whole settings folder, refused above 2 GiB. A desktop's is copied without its `.cache`.
- **Caddy, Tinyauth and wg-easy:** their updates are step 9's until one update of each has ended `done`.

**Update all** (`aurora-store updates apply --all`) processes eligible entries in order, with Caddy, Tinyauth and wg-easy last. It stops if an update fails after it starts. On the original Phase 1 engine, keep Update all on hold whenever one of those three reads `update` and still needs its first manual success. With the first-update guard deployed, the engine skips each protected entry even on the command line and records the reason in the run. Section 9 still applies to every first attempt and retry. Lumi always excludes all three.

- It lists the entries it will send and names the `failed last time` ones it leaves out. With the guard, the confirmation distinguishes eligible entries from expected skips. The engine checks again when it reaches each entry.
- Then `run: <run id>`, each entry's journal and log as it runs, and its outcome:
  - `done`;
  - `skipped (<why>)`: refused before anything changed, and the run goes on;
  - `put back`: the run stops there (section 10.1);
  - `not put back`: the run stops there, and section 10.2 says what's next;
  - `left for recover`: the engine stopped mid-update, and its next start puts it back (section 10.3);
  - `not reached`.
- It exits non-zero when the run stopped.
- The run holds the Store from start to end: no install, Check now or recover meanwhile, and that night's check is skipped if it's running at 03:17 (the list's note says so after).

**Whether an Update all run is under way** (for a reboot, or anything that restarts Docker; `docs/nosuid-mounts.md`'s step 1 has a line of its own):
```
store_idle
```
The running Update all count is `0` when no run is open. If a run remains open with the engine up, wait for it. If the engine is down, its next start marks a run interrupted by the shutdown as `stopped`. An unreadable state is a stop, as in step 0.1.

## 9. Plumbing's first updates: Caddy, Tinyauth and wg-easy

Each of these three is updated from the command line, each on its own, not by Update all, the page or Lumi (the plan's Phase 4), until one update of that entry has ended `done`: one that was put back doesn't count, and the next is run by hand again. For each:
- **A second root SSH session, logged in before you start and kept open until it's done,** is the way back in. For wg-easy, it must be one that doesn't run through the VPN (from the LAN, or the host's console).
- **Run step 0.6's block first,** and run it again after. Its codes, `Tinyauth login` four times, and `caddy validate: exit 0` must still hold.
- **Don't use the Store page meanwhile.** Updating Caddy or Tinyauth drops its connection for a moment, and Tinyauth asks for a login again; the op runs on.

### 9.1 Caddy

```
aurora-store updates apply caddy
```
Its log, in order:
- rule 4.1's checks: Tinyauth answering, the tile's route, the guarded paths;
- `Caddy's config validates with the new image` (in a one-off container using the recorded candidate image ID, with the old Caddy still running);
- no copies;
- the new container is created stopped. The engine verifies its image and Compose project, then starts it by full container ID. Every site behind Caddy drops for a few seconds;
- its probe, the tile's route;
- `the Store page's host still asks for Tinyauth's login`.

After it: step 0.6's block, and `aurora-store updates | awk '$1 == "caddy"'` reads `current`. In a browser, the Store page, Homepage and one app each open after Tinyauth's login.

- **Put back with nothing stopped, reading `failed last time`:** the new image refuses the live config, and the old one takes it.
- **Reading `update` with "Caddy's config doesn't validate":** both images refuse it: the config is what's wrong. Send me `docker exec caddy caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile >/dev/null 2>&1; echo "exit $?"`.
- **Put back with "couldn't tell whether Caddy's sites still ask for Tinyauth's login":** Tinyauth didn't answer. The image isn't marked bad. Look at Tinyauth first.
- **`rollback_failed`:** the sites may be down. Put-back verifies the recorded old image before starting Caddy. An unexpected image staged after a tag move is left stopped. From the second session, follow section 10.2.

### 9.2 Tinyauth

Before it, also run step 4's `/api/summary` line: `200`, the page's check is on.
```
aurora-store updates apply tinyauth
```
Its log, in order:
- `tinyauth.db` copied;
- the new container: Tinyauth may ask you to log in again;
- its probe, the health path;
- `→ the Store page's check of the new Tinyauth: on (Tinyauth has local users only) (before the update: on (…))`;
- `the Store page's host still asks for Tinyauth's login`.

After it: step 0.6's block, step 4's `/api/summary` line (`200`), and sign in to the Store page again.

- **Put back with "the Store page's check finds an OAuth or LDAP setting or a config file in the new Tinyauth":** it reads `failed last time`, and the page's check was run again after the put-back.
- **Put back with "couldn't tell":** it reads `update`, and nothing is marked bad. Caddy didn't answer, or the page's check couldn't read Tinyauth's settings.
- **While it runs,** the Store page is closed until the active Tinyauth passes its settings check. The page stays closed while Tinyauth put-back is unresolved or the operation journal cannot be read. Use the root CLI from the second SSH session for recovery.

### 9.3 wg-easy

If it reads `settings changed`, apply its settings first (section 11.1). Two things can make it read so: its container was made without the override (Dec 5), and `setup.sh` removes its `./wg-easy-init.env` after setup. Run `apply-settings` from the session that doesn't go through the VPN: the VPN drops for a moment while it's made again.
```
aurora-store updates apply wg-easy
```
It copies `wg-easy.db`, which holds the WireGuard private keys. The copy is root's 0600 in the journal, never logged, and removed a week on (rule 7). The VPN drops while the container is made again, and clients reconnect on their own. Its probe is its front page on 127.0.0.1:51821.

After it:
```
docker inspect -f '{{.State.Status}} {{.RestartCount}}' wg-easy
docker exec wg-easy wg show all latest-handshakes | awk -v now="$(date +%s)" '$3 > now - 300' | wc -l
```
It prints `running 0`, then how many clients have connected in the last five minutes (a count, no key). Connect one (your phone) and run the second line again: it goes up.

### 9.4 Monitoring

AutoKuma, the Beszel agent and Diun aren't plumbing, so their first updates can be step 8's, or Update all's. Their probe is running for 60 s with no restart.
- **AutoKuma:** before its update, note how many monitors Uptime Kuma shows, and check the number again after. If its update is put back after its new version ran, its log says so: if the new version deleted the Uptime Kuma monitors it made (`ON_DELETE: delete`), the old one made them again from its monitor files, with their history lost.
- **The Beszel agent:** the hub shows it connected again.

## 10. When an update doesn't end done

An update that's put back (`rolled_back`) ends the command with `xx <why> (journal: <op id>)`. One that couldn't be put back ends the same way, and its op reads `rollback_failed`. Read the op, and send it to me:
```
aurora-store status <op id> | sed '/^started from the Store page/d'
aurora-store updates | awk -v e=<entry> '$1 == e'
```
`status` prints the op's state, its log, its error and warnings, and `not put back yet:` lines. For an entry that updates itself (Plex), it also prints the version it ran before the update.

### 10.1 Put back (`rolled_back`)

- The app runs its old image on its databases as they were before the update.
- The new version's files are renamed aside in the app's own folder (`<name>.aurora-store-<op id>`), and the log names them. They're never deleted: remove them by hand once you're sure you won't want them.
- The entry reads one of two states:
  - **`failed last time`:** the image was at fault. Update all skips it, and its own `aurora-store updates apply <name>` tries it again. Once the registry names a newer image, a check offers that one instead (1.2b).
  - **`update`:** it was put back for something other than the image (the dry-run guard, a refusal after the stop, an engine stop). Its reason says which.
- A put-back after a refusal that changed nothing ends `rolled_back` even when the app's probe fails then, with a warning, so the Store isn't locked over an app that was down already.

### 10.2 Not put back (`rollback_failed`)

- **The Store refuses every op** until it's dealt with: the page's installs too. The nightly check doesn't run either.
- **The app may be stopped on purpose,** after a failed restore, or after the new version ran before its copies were complete: down and intact beats up on half-restored files.
- **Never start it by hand:** no `docker start`, `docker compose up` or `stack`, and nothing from section 12.
- **What's next,** once I've read the op:
  - **Usually `aurora-store recover`.** It runs the put-back again from the top and follows it to its end. It ends `Nothing left to put back.`, or names what's left on `!` lines.
  - **Short of room:** free room on the disk it names first, then recover.
  - **Plex, whose own downloaded version is what failed:** section 11.4 first.
  - **"a container … that has run" under compose's temporary name, `<12 hex>_<name>`:** what it ran on isn't known, so a person decides. Send it; don't remove it yourself.
  - **"the new version ran before its copies were complete"** (a `stack update` or `compose up` mid-update): the Store leaves the tags as they were. If the status reports an inspection or stop failure, check and stop the affected containers, then run `aurora-store recover` to verify the stop. Use `aurora-store abandon <op id> "<note>"` only after the recovery record confirms the stop and you verify every affected container is still stopped. Then decide whether to start the new version or restore your own backup, and follow section 10.5.
  - **Docker itself restarted or crashed mid-update:** the op ends `rollback_failed`, and the engine's start leaves it for you. Run recover.
- **After a recover or an abandon, run `aurora-store updates check`** (or wait for the night) before trusting the list. An abandon or a `rollback_failed` end doesn't rewrite the entry, and its next update is refused by its ids until a check does (the 1.2 lows, item 7). After a put-back of an op cut off late, the entry's reason reads empty until the next check.
- **An apply-settings op always ends `done`,** never `rollback_failed`: its warnings say what didn't happen. Recover never runs it again, so a warning of one that names `aurora-store recover` doesn't apply to it (1.2b's review, L3), and recover's own problems don't repeat its warnings (L4). A temporary container it names: send it.

### 10.3 An engine start with a put-back to run

After a crash, a reboot or a stop in the middle of an update, the engine's start puts that update back before it answers anything:
- The put-back's probe takes up to 10 minutes. For a pair, the probes run one after the other: up to 20.
- Then the engine reads the entry again, asking the registry (1.2b's review, L5).
- Meanwhile `aurora-store` commands, the page and Lumi read the engine as not answering. `systemctl is-active aurora-store` says `active`, and `journalctl -u aurora-store -f -o cat` shows what it's doing.

Don't stop or restart it meanwhile. For Plex on `VERSION: latest`, a stop during the put-back's probe makes the next start restore its copies again, over whatever Plex wrote since (the 1.2 lows, item 16). An update that had already ended `rollback_failed` is left as it is (section 10.2).

### 10.4 `--restore-again`

`aurora-store recover --restore-again <op id>` restores the update's copies whatever has run since. A plain recover keeps what the old version wrote after it came back (the arrs' history, Plex's watch state) and only probes it again. Use `--restore-again` only when the new image ran on the restored files where the engine couldn't see it: say a container started by hand, or by `stack`, from the new image after the put-back's restore and before the recover. Never otherwise, and send me the op first.

### 10.5 After an abandon: the tag

An abandon leaves the app's tag wherever the op left it, possibly on the failed image. Before anything runs `compose up` there (`stack`, a restart through compose, a later update), see where it is:
```
e=<entry>; op=<op id>; c=<one of its containers>
ref=$(docker inspect -f '{{.Config.Image}}' "$c" 2>/dev/null); echo "ref: ${ref:-none}"
for i in "$ref" "aurora-store/rollback:$e-$op" "aurora-store/candidate:$e"; do [ -n "$i" ] && echo "$i: $(docker image inspect -f '{{.Id}}' "$i" 2>/dev/null | cut -c8-19)"; done
echo "$c runs: $(docker inspect -f '{{.Image}}' "$c" 2>/dev/null | cut -c8-19)"
```
It prints the reference the container was made from, which image each of the three names (12 hex each, or nothing), and the image the container runs. A `ref: none` (the container is gone): send it.

Before bringing an older image back, verify the operation's recorded original image and reference, the current Compose reference, and the databases that version can read. A surviving container can point at a different reference. Restore the matching backup before starting the old image if the newer version migrated its files. Review the exact operation and Compose settings before moving any tag or starting a container. After recovery, run `aurora-store updates check`.

An abandoned op's copies and rollback tag are never removed by rule 7. Once the app has run well for a week, removing them is your call:
- `docker rmi "aurora-store/rollback:$e-$op"` (and `…-ref` if there is one): by name, never forced.
- `rm -r "/var/lib/aurora-store/journal/$op/copies"`: they hold the app's keys and password hashes.

### 10.6 After the engine was killed

A restore cut short by a kill leaves `.aurora-store-restore-<random>` beside a database: a partial copy, which the engine never removes (the 1.2 lows, item 11). Once the op has ended `rolled_back`, `done` or abandoned:
```
A=$(grep -m1 '^APPDATA=' /opt/mediastack/.env | cut -d= -f2- | tr -d "\"'")
find "$A" -maxdepth 7 -name '.aurora-store-restore-*' 2>/dev/null | wc -l
```
It prints `0`. A count above that: list them with the same `find` without `| wc -l` (database names only) and remove them. An empty `.aurora-store-check-*` file left the same way is removed by the next update's check in that folder.

## 11. Entries that need a hand

### 11.1 `settings changed`: apply-settings

Its container doesn't match its compose files: someone changed them since it was made, or a compose upgrade changed the hash (section 11.6). Updates refuse it, and Update all skips it. Tell me which entry and, if you know, what changed. Then:
```
aurora-store updates apply-settings <name>
aurora-store updates | awk -v e=<name> '$1 == e'
```
- It makes the entry's containers again, from the image they run, with the settings their compose files name, and waits for the probe. Nothing is copied or put back.
- It prints `journal: <op id>` and the op's log. Then the entry, read again at its end, usually `current` or `update`.
- **It exits `0` even when its `!` lines say the settings weren't applied, or the app didn't answer** (1.2b's lows, item 3): read them, and send them.

By entry:
- **Caddy:** hold apply-settings until the intended Caddyfile has been validated with the Compose mounts and environment that will actually be applied. The running container checks only its current mounts and environment. Apply-settings records a warning after recreating Caddy, so its final state cannot serve as the preflight.
- **Plex on `VERSION: latest`:** its start downloads Plex's newest version, with nothing copied (1.2b's lows, item 4).
- **wg-easy:** the VPN drops for a moment: use the session that doesn't go through it.
- **Caddy and Tinyauth:** the guard checks, and Tinyauth's page check, run as warnings. Until #60's deploy (Tinyauth's health path), Phase 1's engine asks a path the live Tinyauth answers `404`: hold both apply-settings. Tinyauth's would keep the Store page closed through its 10-minute wait. Caddy's guard checks stop at that 404, before they ask any guarded path, so nothing would check that Caddy's sites still ask for Tinyauth's login.

### 11.2 `settings changed` while its tag also moved

A pull outside the Store moved the entry's tag to another image, and its settings changed too. Neither an update nor apply-settings takes it. Apply-settings refuses while the reference names another image than the containers run: it would bring that image in with nothing copied. Tag the running image back onto its reference, apply the settings, then update:
```
c=<one of its containers>
ref=$(docker inspect -f '{{.Config.Image}}' "$c"); img=$(docker inspect -f '{{.Image}}' "$c")
echo "$ref names $(docker image inspect -f '{{.Id}}' "$ref" | cut -c8-19); $c runs $(echo "$img" | cut -c8-19)"
docker tag "$img" "$ref"
aurora-store updates apply-settings <entry>
aurora-store updates apply <entry>
```
The first line prints two different ids. After the `docker tag` they're the same, and apply-settings takes it. Its end reads the entry again: the image the pull brought in is offered as `update` again, and the update copies the databases first. (A pair's two containers run one image; otherwise it reads `split` first.)

### 11.3 `split`

A pair's two containers (`sonarr` and `sonarr4k`, or `radarr` and `radarr4k`) run different images. One tag can't put back two images, so the pair is refused until the two are brought level on the server. First, look:
```
a=sonarr; b=sonarr4k
ref=$(docker inspect -f '{{.Config.Image}}' "$a"); echo "$ref names $(docker image inspect -f '{{.Id}}' "$ref" | cut -c8-19)"
for c in "$a" "$b"; do i=$(docker inspect -f '{{.Image}}' "$c"); echo "$c runs $(echo "$i" | cut -c8-19), made $(docker image inspect -f '{{.Created}}' "$i" | cut -c1-10)"; done
```
Read `radarr` and `radarr4k` for the other pair. Send me what it prints: this is a stop point.

Keep the pair out of the canary and Update all until the two images have been reconciled on the server. If a separate recovery brings the older member of the pair forward, verify the target image and current Compose settings, stop and verify that container by full ID, and back up its databases and configuration before staging a replacement. Confirm the staged image and mounts before starting it. Keep the backup until the pair has run well for a week, then run `aurora-store updates check` before using the normal update flow.

### 11.4 Plex's `VERSION`

While Plex's `VERSION` is `latest` or `public`, it downloads its own version at every start. If that downloaded version is what failed, the put-back fails the same way, and the op ends `rollback_failed` (the plan's Plex paragraph). Then:
1. The version Plex ran before the update:
   ```
   aurora-store status <op id> | grep 'the version it ran before the update'
   cd /opt/mediastack && grep -nE '^[[:space:]]*-?[[:space:]]*VERSION[[:space:]]*[:=]' docker-compose.override.yml
   ```
   It prints that version, then the override's `VERSION` line (its line number and setting only).
2. Set `VERSION` in the override to that version, as the line writes it (`VERSION: <version>`, or `- VERSION=<version>`). Not `docker`: that's the image's own bundled Plex, which can be older than the version that wrote the copies.
3. `aurora-store recover`. It restores the copies and makes Plex again with that version. Its log says the settings changed since the update.
4. Plex stays on that version. Setting `VERSION` back to `latest` brings the newest version back, so do it only once Plex has fixed the one that failed (its release notes). Once you set it back, the container keeps its pinned value until it's made again, and reads `settings changed` until then, so its updates are refused and Update all skips it.
5. Then `aurora-store updates apply-settings plex`. It copies nothing: that start downloads the newest Plex. The way back from that start is Plex's own dated database backups (`*.db-YYYY-MM-DD`, beside its databases), not the Store (implementer's choice). A copy by hand of Plex's two databases and `Preferences.xml`, with Plex stopped, is the alternative: ask me for its lines first.

### 11.5 Emby's `:beta`, and other changes of reference

When an entry's compose files name another reference than its container was made from (Emby's override moved it to `:beta`), it reads `update`, and its candidate is that reference's image. A put-back tags the old image back onto the reference the container was made from. It also puts the new reference back where it was before the update, or untags it if it named nothing then. A later `compose up` or `stack update` then pulls that reference afresh, with no copies and no probe. So after such a put-back, update Emby only through the Store.

### 11.6 A compose upgrade

The dry-run guard asks `docker compose version --short` before every dry run and refuses anything but `5.8.1` (rule 3). After an upgrade of the compose plugin:
- **Every update is refused** until a reviewed PR pins the new version's lines. So is every compose a put-back runs: a put-back already under way then ends `rollback_failed`. Never upgrade compose, or Docker, while an op runs or is `rollback_failed` (section 12).
- **Every entry may read `settings changed`,** if the new compose hashes the same settings differently.

When it happens, send me `docker compose version --short` and the list. The PR runs the real suite on the new version and says whether its hash changed. Only then, if it did, apply settings once to each entry that reads `settings changed` (section 11.1), with that section's notes. Don't before then: until we know, a `settings changed` may be a real change someone made.

Holding the package (`apt-mark hold`, or your package manager's) would keep an unattended upgrade from doing this. It also keeps compose's own fixes out, and the guard already fails safe, refusing rather than running. So the package isn't held (implementer's choice; holding it is the alternative).

## 12. Never, while an op is under way or `rollback_failed`

"Open" means `store_idle` reports an open op, an Update all run under way, or unreadable state. `aurora-store activity` prints only an error while the engine is down: that's a stop too. While anything is open, never:
- **Run `stack update`, `setup.sh`, `stack install` or `stack remove`.** None takes the Store's lock. At any time, they also bring images in with no copies and no probe; the next check reads such an entry as `update`, its tag moved.
- **Start, stop, restart or remake a listed container by hand** (`docker start`, `stop`, `restart`, `docker compose up`), or with Lumi's restart tools. A restart mid-copy is caught and put back (rule 4.6). After a failed restore, an app is never started by hand (section 10.2).
- **Upgrade or restart Docker, containerd or the compose plugin.** The engine's unit requires Docker, so it stops with it. A daemon crash mid-update ends the op `rollback_failed`.
- **Change a project's owners, modes or compose files.** Rule 9's check gates a put-back's start too (the 1.2 lows, item 6). A compose file that can't be read leaves the old app stopped (item 14).
- **Stop or restart the engine** (section 10.3).

And at any time, never:
- **`docker image prune -a` or `docker system prune -a`.** They remove every image no container uses: the rollback images (a week's way back) and the candidates.
- **Move an app's tag by hand,** except as sections 10.5, 11.2 and 11.3 say.

## 13. The morning after

After the first nightly check on the new engine (03:17, Indianapolis time):
```
aurora-store updates | head -2
docker image ls aurora-store/candidate --format '{{.Tag}} {{.Size}}'
```
It prints `checked <date> <time> (asked by the schedule)`: 03:17 in Indianapolis, in the server's own time zone. The engine schedules it itself; there is no systemd timer. Then the list's first entry, or a `note:` line saying a check was skipped (send it), then the candidates.

A week after each update, rule 7 (after the nightly check) removes its rollback tag and copies: `docker image ls aurora-store/rollback --format '{{.Tag}}'` no longer lists it.

## Afterwards

Send me what steps 0 to 7 and 13 printed. Then I record the deploy:
- In CLAUDE.md's `server/` bullet: the date, the exact commit shipped, the engine and page with container updates 1.2 to 1.4, and this deploy's copies.
- Clearing the Workflow line that holds Phase 1 for the #51 and #54 safety follow-ups.
- The plan's Progress, and ClickUp's 4.1.
- The first updates, and anything steps 0.3 to 0.6 held.
- The removals below, once you've run them.

Once this deploy is done (Bazarr and one media app updated, and the nightly check run), the copies desktop drafts 3.2's deploy kept can go. Its programs' half stays only until the next deploy of the Store's programs, which this is. Lumi's half was due at the next Lumi deploy (PR #79, Dec 7), so it may already be gone. (Dec 10: the block below removed the programs' copies, `lumi:before-dd32` and five `lumi-*` entries, then the folder; what each `lumi-*` entry was is from desktop drafts 3.2's runbook, not read.) Each half separately, never the whole folder at once:
```
rm /usr/local/sbin/aurora-store.bak-dd32 /usr/local/sbin/aurora-store-page.bak-dd32 && rm -r /root/dd32-backup/src.before && rm /root/dd32-backup/programs.sha256 /root/dd32-backup/install.sh.before && echo "dd32's programs' copies removed"
if docker image inspect lumi:before-dd32 >/dev/null 2>&1; then docker rmi lumi:before-dd32; else echo "no lumi:before-dd32"; fi
ls -d /root/dd32-backup/lumi-* 2>/dev/null | wc -l
```
- The first line prints `dd32's programs' copies removed`. An error naming a file means it was gone already: send it.
- The second removes `lumi:before-dd32`, or says it's gone.
- The third counts Lumi's dd32 copies still in the folder. Above `0`: remove them with `rm -r /root/dd32-backup/lumi-*`.
- Then `rmdir /root/dd32-backup`. If it says the folder isn't empty, send me `ls -A /root/dd32-backup` (names only).

This deploy's copies stay until the next deploy of the Store's programs: `*.bak-u14`, and in `/root/u14-backup` the sha256s, `src.before`, `install.sh.before` and `updates.json.before`. Until then, the rollback below is the way back.

## Rollback

It puts back desktop drafts 3.2's engine and page (`.bak-u14`): container updates 1.1's check, and no update. Use it if a step above says to, or later to go back while the copies remain, and only while no later deploy of the Store's programs has run. Run its steps in order.

**R1. Lumi's update card, once it exists.** Phase 3 gives Lumi an update card. If it has one by then, turn it off first (step 3.2's lines in `lumi.yaml`). An older engine can't take its presses. Until then there's nothing to do. Lumi's read of the cached update list (#53) is answered `403` by the older engine: Lumi's read-only `store.updates` (since Lumi #80, offered only with `experience.admin_assist` on) then errors, and nothing else is affected.

**R2. Nothing open.** Keep the current engine in place until its operations are finished. It understands update rollbacks, apply-settings and Update all journal entries that the old engine cannot safely finish. Keep other operators out of the Store during rollback. In a new shell, define `store_idle` from step 0.1 first.
```
store_idle
```
- **Open operations and running Update all runs each `0`:** go on. Finished operations can still appear in the recorded count.
- **Any open work or an error:** stop. Let an active run finish, or use the current engine's recovery from section 10 if an op is waiting to be put back. Repeat R2 before continuing.

**R3. The programs.** The following block stops at the first failed check. It verifies both backups and stages the old source before stopping services. It checks the journal again after shutdown before replacing anything.
```
(
set -eu -o pipefail
store_idle
programs=$(mktemp -d /usr/local/sbin/.u14-rollback.XXXXXX)
cd /opt/mediastack/store
source=$(mktemp -d "$PWD/.u14-rollback.XXXXXX")
for f in aurora-store aurora-store-page; do
  cp -p "/usr/local/sbin/$f.bak-u14" "$programs/$f"
done
awk '{sub("^/usr/local/sbin/", "", $2); print $1 "  " $2}' /root/u14-backup/programs.sha256 > "$programs/expected"
(cd "$programs" && sha256sum aurora-store aurora-store-page | cmp -s expected -) ||
  { echo 'FAIL: the two rollback programs do not match the baseline' >&2; exit 1; }
cp -a /root/u14-backup/src.before "$source/src"
cp -p /root/u14-backup/install.sh.before "$source/install.sh"
cmp -s "$source/src/deploy/install.sh" "$source/install.sh"
systemctl stop aurora-store-page.socket aurora-store-page.service aurora-store.service
systemctl reset-failed aurora-store-page.socket aurora-store-page.service aurora-store.service 2>/dev/null || true
for unit in aurora-store-page.socket aurora-store-page.service aurora-store.service; do
  [ "$(systemctl show -p ActiveState --value "$unit")" = inactive ]
done
store_idle
for f in aurora-store aurora-store-page; do
  mv -fT "$programs/$f" "/usr/local/sbin/$f"
  echo "$f put back"
done
sha256sum --strict -c /root/u14-backup/programs.sha256
if [ -e src ]; then mv -T src "$source/src.replaced"; fi
mv -T "$source/src" src
mv -fT "$source/install.sh" install.sh
echo "the Store's source put back"
systemctl start aurora-store
SECONDS=0
while ! aurora-store list >/dev/null 2>&1; do
  [ "$SECONDS" -lt 60 ] || { echo 'FAIL: the restored engine did not answer' >&2; exit 1; }
  sleep 1
done
systemctl start aurora-store-page.socket aurora-store-page.service
for unit in aurora-store.service aurora-store-page.socket aurora-store-page.service; do
  systemctl is-active "$unit"
done
grep -ac 'left for recover' /usr/local/sbin/aurora-store || [ "$?" = 1 ]
D=$(grep -m1 '^DOMAIN=' /opt/mediastack/.env | cut -d= -f2- | tr -d "\"'")
code=$(curl -q -s -o /dev/null -m 10 -w '%{http_code}' --unix-socket /var/lib/aurora-store-page/sock/page.sock "http://store.$D/")
echo "$code"
[ "$code" = 403 ] || { echo 'FAIL: the restored Store page did not reject a request without an identity' >&2; exit 1; }
rm -r -- "$programs" "$source"
)
```
If the check after shutdown finds open work or unreadable state, it has replaced neither binary. Keep the page closed, start the engine that recorded the work, and resolve its state using section 10 before retrying. For another failure between shutdown and restart, check the journal and both binaries before starting any service. If it fails after restart, check the status and page response before returning the Store to service. The staging directories are left in place on failure.

It stops the page's socket, the page and the engine, puts the programs back, and starts the engine before the socket and the page. It prints:
- `aurora-store put back` and `aurora-store-page put back`;
- `the Store's source put back`;
- `active` three times;
- `OK` for both programs;
- `0`: desktop drafts 3.2's engine is live;
- `403`: the page answers, and refuses a request with no name.

**What stays behind the older engine:**
- **Every update already done stays.** The apps run their new images: a rollback of the programs puts back no update.
- **The update ops in the journal.** The older page names them "Install" in Activity (1.2c is what names them), and its engine reads them as ended ops. Harmless.
- **The rollback tags and the journal's copies.** The older engine's clean-up doesn't know them. A week after each op ended, remove them by hand, as section 10.5 says for an abandoned op. `docker image ls aurora-store/rollback --format '{{.Tag}}'` lists the tags.
- **`updates.json`.** The older engine reads it, and its next check rewrites it without the runs, the missing-or-stopped dates and Plex's `VERSION` note. It keeps the `failed last time` marks (desktop drafts 3.2's engine has them). 1.2b's re-offer lapses while the app's own tag names the failed image (that engine then takes the tag's image without asking the registry), and so does 1.2b's removal of the candidates of entries missing or stopped for a week.
- **The proposer's cached update list:** answered `403`, so Lumi's read-only `store.updates` (since Lumi #80, offered only with `experience.admin_assist` on) errors until this deploy's engine is back.
- **#57's refusal of a draft name of hex digits alone** lapses: the older engine takes such a name.
