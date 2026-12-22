# Container updates on the server: Tinyauth's health path and the Updates tab (u21)

> **Historical procedure.** Use [current release checks](rollout-checks.md) for new builds. Do not replay these installation, cleanup or rollback commands against a later release.

**Superseded.** What it carries is live since #68's deploy (Dec 21, 2026) at the latest; whether these steps themselves ran isn't recorded. Written Dec 10, 2026 (Ronnie's call that day: a small deploy of `main`, not waiting for step 2.2's tile). It deploys the Store's engine and page from `main` once this runbook's PR (#60) has merged (at #60's merge, or at #59's, the docs-only record, if that lands after it), which carries:
- **Tinyauth's health path** (`/api/healthz`, Tinyauth's from v4 on). Phase 1's engine asks v3's `/api/healthcheck`, which the live v5.2.0 answers `404`, so Caddy's and Tinyauth's first updates (Phase 1's runbook, section 9) are refused until this is live.
- **Step 2.1, the Updates tab** (#58): the list on the Store page, Check now, Update, Update all and a run's page.

Nothing else changes: step 0.0 checks that #58 and #60 are the only merges since the live engine's (`28389f0`, #56's merge) that change a program, and that `install.sh`, the units, the page's route and tile, `stack` and the proposer's user are as at desktop drafts 3.2's deploy (`235fa19`), as they were for Phase 1's. Lumi is unchanged. Step 2.2's tile count ships later, with its own deploy.

Before scheduling any infrastructure work, check current candidates and each service's history separately.

**First updates of Caddy, Tinyauth and wg-easy.** Run section 9 separately for each service from the command line as root until an individual update ends `done`. A rollback leaves that service protected. Earlier builds require you to keep protected entries out of page updates and Update all by hand. Once the first-update guard is deployed, the engine enforces this rule, including for retries and root's Update all. Lumi always excludes these services.

**How to run it:**
- **As root, in bash, inside `tmux` or `screen`, with Python 3 available** (`store_idle` and step 1 use it). A dropped SSH session in the middle of a step would leave it half done.
- **At a quiet time, away from 03:17 Indianapolis time.** Step 3 restarts the engine and the page. A restart waits for a running check, and cuts its downloads short.
- **Don't use the Store page until step 4.**
- **If a check doesn't match, stop there and send me what it printed.** Every step can be run again.
- **Nothing here prints a secret.** Commands print names, states, codes, counts, paths, op ids and the commit. This runbook's own blocks read only the `DOMAIN` line from `.env`; install.sh (step 3) also reads `DASH_HOST` and `APPDATA` and prints the Store page's host, as at every deploy; Phase 1's steps 0.3 and 0.4, run again in section 5, also read `APPDATA` and `COMPOSE_PROFILES`: 0.4 prints the `APPDATA` path, which is no secret, and neither prints `COMPOSE_PROFILES`. `aurora-store status` isn't used.

## 0. Before

### 0.0 Mine, before I send the source

In a clean checkout of aurorapro-control:
```
(
set -eu
git fetch origin
release=$(git rev-parse --verify origin/main)
for pr in 56 58 60; do
  merge=$(git log --first-parent --format=%H --grep "^Merge pull request #$pr " -1 "$release")
  if [ -z "$merge" ]; then echo "FAIL: missing PR #$pr on main" >&2; exit 1; fi
  echo "$(git show -s --format='%h %s' "$merge") (head $(git rev-parse --short=7 "$merge^2"))"
done
git grep -q '"/api/healthz"' "$release" -- store/engine/plumbing.go ||
  { echo 'FAIL: the Tinyauth health fix is not on main' >&2; exit 1; }
while read -r commit subject; do
  git diff --quiet "$commit^1" "$commit" -- store cmd deploy server go.mod go.sum Dockerfile .dockerignore && continue
  case "$subject" in
    "Merge pull request #58 "*|"Merge pull request #60 "*) ;;
    *) echo "FAIL: $subject changes the programs" >&2; exit 1 ;;
  esac
done < <(git log --first-parent --format='%H %s' "28389f0741289ba96b953a6d80a6fe2d1dc5cef6..$release")
echo 'programs: only #58 and #60 since the live engine'
git diff --quiet 235fa19 "$release" -- deploy server ||
  { echo 'FAIL: deploy or server changes since 235fa19' >&2; exit 1; }
echo 'deploy and server as at 235fa19'
git log --format='%H %s' -1 "$release"
)
```
It prints the merge lines of #56, #58 and #60, each with its PR's head: #58's must be `4292ef2` and #60's the head its last review read (a later push to the branch would ship unreviewed code). Then `programs: only #58 and #60 since the live engine`, `deploy and server as at 235fa19`, and the commit I name with the archive.

Then, on that commit, both CI jobs are green, `real-docker` included. I send `aurorapro-control-src-u21.tar.gz` (a `git archive --format=tar.gz --prefix=aurorapro-control/` of that commit), its full SHA-256 and the commit's full id.

### 0.1 The state

Define this check in the root Bash session (the same as Phase 1's runbook step 0.1). Steps 2, 3, 4 and the rollback use it. It reads the journal and the runs, stops on a malformed or unreadable record, and prints only counts.
```
store_idle() {
  python3 - /var/lib/aurora-store "${1:-}" <<'PYTHON'
import json
import re
import stat
import sys
from pathlib import Path

root = Path(sys.argv[1])
before_deploy = sys.argv[2] == "before-deploy"
try:
    ops = []
    for folder in (root / "journal").iterdir():
        if folder.is_symlink():
            raise ValueError()
        if not stat.S_ISDIR(folder.lstat().st_mode):
            continue
        record = folder / "op.json"
        if record.is_symlink():
            raise ValueError()
        if not record.exists() and not any(folder.iterdir()):
            continue
        op = json.loads(record.read_text())
        if op["id"] != folder.name or not op["app"] or not op["kind"]:
            raise ValueError()
        ops.append(op)
    try:
        updates = json.loads((root / "updates.json").read_text())
    except FileNotFoundError:
        updates = {}  # An engine that has never checked has no cache.
    if any(op["state"] not in {"running", "rollback_failed", "done", "rolled_back", "abandoned"}
           for op in ops):
        raise ValueError()
    runs = updates.get("runs", [])
    if not isinstance(runs, list) or len({r["id"] for r in runs}) != len(runs) or any(
            not re.fullmatch(r"[0-9]{8}T[0-9]{15}-update_all(-[0-9]{1,4})?", run["id"])
            or run["kind"] != "update_all"
            or run["state"] not in {"running", "done", "stopped"} for run in runs):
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

Then, on its own:
```
store_idle; echo "exit $?"
```
It prints `Open operations: 0`, the recorded updates (Phase 1's so far, Bazarr's and Prowlarr's at least: any number is fine), `Running Update all runs: 0` and `exit 0`. Anything else (open work, `FAIL`, or `exit 1`): stop, and send it.

Only then:
```
install -d -m 0700 /root/u21-backup
[ -e /root/u21-backup/started ] || date '+%F %T' > /root/u21-backup/started
grep -ac 'left for recover' /usr/local/sbin/aurora-store; grep -ac '/api/healthz' /usr/local/sbin/aurora-store
grep -ac '/updates/apply-all' /usr/local/sbin/aurora-store-page; grep -ac 'part of Update all' /usr/local/sbin/aurora-store-page
if [ ! -e /root/u21-backup/programs.sha256 ] && [ "$(grep -ac 'left for recover' /usr/local/sbin/aurora-store)" -ge 1 ] &&
   [ "$(grep -ac '/api/healthz' /usr/local/sbin/aurora-store)" = 0 ] && [ "$(grep -ac '/updates/apply-all' /usr/local/sbin/aurora-store-page)" = 0 ] &&
   [ "$(grep -ac 'part of Update all' /usr/local/sbin/aurora-store-page)" -ge 1 ]; then
  t="$(mktemp /root/u21-backup/.programs.XXXXXX)" &&
    sha256sum /usr/local/sbin/aurora-store /usr/local/sbin/aurora-store-page > "$t" &&
    mv "$t" /root/u21-backup/programs.sha256
fi
wc -l < /root/u21-backup/programs.sha256
ls /usr/local/sbin/aurora-store.bak-u14 /usr/local/sbin/aurora-store-page.bak-u14 2>/dev/null | wc -l
aurora-store updates | head -1
```

It prints:
- **`1` or more, `0`, `0`, then `1` or more:** the live engine and page are Phase 1's (the last count is a word only Phase 1's page and later have). On a second try after step 3: `1` or more four times, this deploy's are live.
- **`2`:** the record of the live programs, written once, only while Phase 1's are live. Step 2 and the rollback check against it.
- **`2`:** Phase 1's copies of desktop drafts 3.2's programs (`*.bak-u14`). They stay until this deploy is accepted ("Afterwards"). `0` (gone already) is fine too: they're the way back only to the engine before Phase 1's.
- **`checked <date> <time> (asked by the schedule)`**, or `(asked by a person)` after an `aurora-store updates check`: either is fine. `a check is running (since …)` instead: a check is under way; wait a few minutes and run the block again.

### 0.2 Versions

```
docker version -f '{{.Server.Version}}'
docker compose version --short
```
`29.10.1` and `5.8.1`, as for Phase 1. Anything else: stop and send it.

## 1. The source

Put the archive at `/root/aurorapro-control-src-u21.tar.gz`. The block asks for the SHA-256 and the commit I sent, and checks the archive against both.
```
(
set -eu -o pipefail
archive=/root/aurorapro-control-src-u21.tar.gz
cd /opt/mediastack/store
[ ! -e src.new ] && [ ! -L src.new ] || { echo "STOP: inspect existing staging first"; exit 1; }
read -r -p 'Enter the published 64-character SHA-256: ' expected
[[ "$expected" =~ ^[0-9a-f]{64}$ ]] || { echo 'FAIL: not a SHA-256' >&2; exit 1; }
read -r -p 'Enter the published 40-character commit: ' commit
[[ "$commit" =~ ^[0-9a-f]{40}$ ]] || { echo 'FAIL: not a commit id' >&2; exit 1; }
printf '%s  %s\n' "$expected" "$archive" | sha256sum --strict -c -
prefix=$(tar -tzf "$archive" | cut -d/ -f1 | sort -u)
[ "$prefix" = aurorapro-control ] || { echo 'FAIL: the archive has another folder' >&2; exit 1; }
echo "$prefix"
archived=$(python3 -I -c 'import sys, tarfile
t = tarfile.open(sys.argv[1], "r:gz")
t.next()
print(t.pax_headers.get("comment", ""))' "$archive")
[ "$archived" = "$commit" ] || { echo "FAIL: the archive is of another commit" >&2; exit 1; }
echo "the archive is of $commit"
mkdir src.new
tar -xzf "$archive" -C src.new --strip-components=1
grep -c '"/api/healthz"' src.new/store/engine/plumbing.go
grep -c 'apply-all' src.new/store/page/page.go
old=src
if [ -e /root/u21-backup/src.before ]; then old=/root/u21-backup/src.before; fi
diff -rq "$old/deploy" src.new/deploy >/dev/null || { echo 'FAIL: deploy/ differs from the live source' >&2; exit 1; }
cmp -s "$old/server/stack" src.new/server/stack || { echo 'FAIL: stack differs from the live source' >&2; exit 1; }
echo "deploy files and stack same"
install_script=install.sh
if [ -e /root/u21-backup/install.sh.before ]; then install_script=/root/u21-backup/install.sh.before; fi
cmp -s "$install_script" "$old/deploy/install.sh" || { echo 'FAIL: install.sh differs from its source' >&2; exit 1; }
echo "install.sh baseline matches its source"
printf '%s\n' "$commit" > src.new/.u21-verified
)
```

It prints `OK`, `aurorapro-control`, `the archive is of <the commit>`, `1` and `1` or more (the fix and the Updates tab are in the source), `deploy files and stack same` and `install.sh baseline matches its source`. A line that starts `FAIL`, or a block that ends before the last line: stop and send it. Only a run that gets to the end marks the source as checked (`src.new/.u21-verified`, written last); steps 2 and 3 refuse a source without that mark, and an existing `src.new` stops the procedure for inspection.

## 2. Back up

Run it on every try; a second try keeps the first try's copies, which are from before this deploy, and puts the new source in place again.
```
(
set -eu -o pipefail
cd /opt/mediastack/store
store_idle
[ -s src.new/.u21-verified ] || { echo 'FAIL: the source is not checked: run step 1 again' >&2; exit 1; }
backup=/root/u21-backup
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
test -s "$backup/programs.sha256" || { echo 'FAIL: no record of the live programs: run step 0.1 again' >&2; exit 1; }
for f in /usr/local/sbin/aurora-store /usr/local/sbin/aurora-store-page; do
  if [ -e "$f.bak-u21" ]; then
    echo "$f.bak-u21 kept from before"
  else
    cp -p "$f" "$f.bak-u21.new"
    expected=$(awk -v f="$f" '$2 == f {print $1}' "$backup/programs.sha256")
    [ -n "$expected" ] && [ "$(sha256sum < "$f.bak-u21.new" | cut -d' ' -f1)" = "$expected" ] ||
      { rm -f "$f.bak-u21.new"; echo "FAIL: $f isn't the program step 0.1 recorded" >&2; exit 1; }
    mv -T "$f.bak-u21.new" "$f.bak-u21"
    echo "$f backed up"
  fi
done
awk '{print $1 "  " $2 ".bak-u21"}' "$backup/programs.sha256" | sha256sum --strict -c -
grep -ac 'left for recover' /usr/local/sbin/aurora-store.bak-u21
grep -ac '/api/healthz' /usr/local/sbin/aurora-store.bak-u21 || [ "$?" = 1 ]
cmp -s "$backup/install.sh.before" "$backup/src.before/deploy/install.sh"
echo "install.sh.before is the old source's"
stat -c '%a %U' "$backup"
previous=$(mktemp -d "$PWD/.u21-source.XXXXXX")
if [ -e src ]; then mv -T src "$previous/src"; fi
if ! mv -T src.new src; then
  if [ -d "$previous/src" ]; then mv -T "$previous/src" src; fi
  echo 'FAIL: could not put the verified source in place' >&2; exit 1
fi
rm -r -- "$stage" "$previous"
echo "the new source is in place"
)
```

It prints `store_idle`'s three counts (`0` open, `0` running), `… backed up` (or `… kept from before`) twice, `OK` twice (the copies match step 0.1's record), `1` or more then `0` (the copies are Phase 1's programs), `install.sh.before is the old source's`, `700 root` and `the new source is in place`.

If step 3 won't follow in the same sitting, put the source back with step 3's put-back block (under its "Before `== the engine`"), so that a later `install.sh` can't deploy this release without these checks; to go on later, start again at step 0.1.

## 3. Install

As at Phase 1's step 3: `install.sh` puts the new engine in place and restarts it, then the page. With nothing open, the engine's restart puts nothing back and starts in seconds.
```
(
set -eu
cd /opt/mediastack/store
store_idle
[ -s src/.u21-verified ] && grep -q '"/api/healthz"' src/store/engine/plumbing.go || { echo 'FAIL: the source is not this release: run steps 1 and 2 again' >&2; exit 1; }
ls -1 /var/lib/aurora-store/journal | LC_ALL=C sort | tail -1 > /root/u21-backup/newest-op.before
cat /root/u21-backup/newest-op.before
cp src/deploy/install.sh .
env -u PAGE_NAMES_FILE -u PAGE_ASK_NAMES SRC="$PWD/src" STACK_DIR=/opt/mediastack bash install.sh
grep -ac '/api/healthz' /usr/local/sbin/aurora-store
grep -ac '/updates/apply-all' /usr/local/sbin/aurora-store-page
)
```

It prints `store_idle`'s counts and the newest op's id (step 4 checks that no op starts between here and the engine's restart), then install.sh's lines. It asks nothing. Among its lines, check for:
- the units `unchanged`;
- `aurora-store is running`;
- `aurora-store-page is running`, `no name: 403` and `an allowed name: 200, with the catalog from the engine`;
- `/opt/mediastack/caddy-apps/store.caddy unchanged`;
- `/opt/mediastack/stack unchanged`;
- the Store tile `unchanged`;
- under `== the catalog`, the installed apps, `on`;
- `the proposer's socket answers the proposer only`;
- `Done.`

Its `WARN couldn't read Tinyauth's user list` line, if it prints one, is the same as at the earlier deploys. Then `1` or more, twice: the new engine and page are live.

If it stops with a `FAIL` line, don't go on, and send it to me:
- **Before `== the engine`:** nothing is replaced but the Store's source and its `install.sh` (steps 2 and 3). Don't roll back. If you stop the deploy there, put the source back, so that a later `install.sh` can't deploy this release without these checks:
  ```
  if [ "$(grep -ac '/api/healthz' /usr/local/sbin/aurora-store)" = 0 ]; then
    cd /opt/mediastack/store && [ -d /root/u21-backup/src.before ] && rm -rf src && cp -a /root/u21-backup/src.before src && cp -p /root/u21-backup/install.sh.before install.sh && echo "the Store's source put back" || echo "the Store's source NOT put back"
  else echo "this deploy's engine is live: the Store's source stays"; fi
  ```
- **Under `== the engine` or later:** roll back (R2, then R3).
- **Under `== the proposer's socket`, at the very end:** everything else is installed and working. Send it to me before rolling back. Lumi's mcp-store is the only caller there.

To go on later, start again at step 0.1.

## 4. After the install

```
for unit in aurora-store.service aurora-store-page.socket aurora-store-page.service; do
  systemctl is-active "$unit" || break
done
[ "$(ls -1 /var/lib/aurora-store/journal | LC_ALL=C sort | tail -1)" = "$(cat /root/u21-backup/newest-op.before)" ] && echo "no op since step 3" || echo "AN OP since step 3"
store_idle
aurora-store activity >/dev/null && echo "activity reads"
runuser -u aurora-store-propose -- curl -q -s -o /dev/null -w '%{http_code}\n' -m 10 --unix-socket /run/aurora-store-propose/propose.sock http://store/v1/updates
D=$(grep -m1 '^DOMAIN=' /opt/mediastack/.env | cut -d= -f2- | tr -d "\"'")
curl -q -s -o /dev/null -w '%{http_code}\n' -m 10 --unix-socket /var/lib/aurora-store-page/sock/page.sock "http://store.$D/api/summary"
docker exec mcp-store mcp-store check
echo "tinyauth: $(curl -q -s -o /dev/null -m 10 -w '%{http_code}' http://127.0.0.1:3010/api/healthz)"
aurora-store updates | head -1
sha256sum /usr/local/sbin/aurora-store /usr/local/sbin/aurora-store-page | cut -c1-16
```

It prints:
- **`active`** three times.
- **`no op since step 3`.** `AN OP since step 3`: stop and send `aurora-store activity | head -3`.
- **`0` open operations and running Update all runs.**
- **`activity reads`.** An error instead (the engine not answering) is a stop.
- **`200`:** Lumi's read of the cached list.
- **`200`:** the tile. A `503` means the page's Tinyauth check is off: send it.
- **`mcp-store check`'s two `OK` lines.**
- **`tinyauth: 200`.**
- **`checked <date> <time> (asked by the schedule)`** (or `asked by a person`): Phase 1's engine's last check, read by the new one.
- **Two 16-character hashes:** the new engine's and page's, for the deploy's record.

Then, in a browser, on the Store page (after Tinyauth's login):
- **The Updates tab** is in the top bar. It lists the four groups with each entry's state and its reason, and the time and origin of the last saved check. Only scheduled checks show Nightly.
- **If the previous scan lacked image dates:** each image an entry runs or has waiting reads "Date unavailable" ("—" where there's no image, such as an entry with no candidate), and no "too big" mark shows, until this engine writes them: at its first check (the nightly one, or a Check now), or for one entry at its apply-settings. Phase 1's engine wrote none. Section 6 checks them the morning after.
- **Caddy, Tinyauth and wg-easy.** Check each entry against its own update history. On a guarded build, an entry awaiting its first manual success that reads `update` or `failed last time` shows a command-line explanation in place of Update or Try again. Check that the page leaves it out of Update all. On older builds, leave those buttons alone and hold bulk updates while a protected entry reads `update`.
- **Activity** lists the old ops, Bazarr's and Prowlarr's updates named as updates.
- **Don't press Check now** until Caddy's first update is done (section 6 says when).

## 5. Phase 1's section 9

Run `docs/container-updates-deploy.md` section 9 as written, each entry on its own, from the command line, with its second root SSH session and step 0.6's block before and after. First run Phase 1's steps 0.2 to 0.6 once more (their Dec 8 outputs weren't sent back): they change nothing, and their holds apply. Also run the `docs/nosuid-mounts.md` check and look at Homepage's tile and Uptime Kuma, which Phase 1's steps 6 and 7 asked for and weren't sent back either. After each update below, two minutes on, run the `docs/nosuid-mounts.md` check again: the update made new containers. Step 0.6's block now asks `/api/healthz` and must print `tinyauth: 200`.
- **9.1 Caddy, 9.2 Tinyauth and 9.3 wg-easy.** Verify the current list and each service's journal before scheduling anything. A historical candidate or a `current` image does not establish a successful update. Wait for a genuine candidate and follow that service's section with recovery access in place.
- **9.4 the monitoring entries:** as Phase 1's step 8 says, when each reads `update`.

## 6. The page's own buttons, live

Phase 2's "Verified when" asks for Check now, one Update and Update all from the page on the server (and step 2.2's tile count, which ships later). This deploy's page sends its first writes here, after Caddy's update:
- **Update:** the next media app or Store app that reads `update`, from its Update button, with Phase 1's step 8 notes for that entry. The op's page follows it to `done`, and Activity names it from the Store page. Two minutes on, run the `docs/nosuid-mounts.md` check: the update made a new container.
- **Check now:** once, after that update. The tab shows "Manual" with the new time, and a second press within 15 minutes is greyed with its wait.
- **Update all:** the first morning two or more entries read `update` and none of Caddy, Tinyauth and wg-easy does. Its run's page lists each entry's outcome.
- **The morning after the first nightly check on this engine:** the dates show (days in Indianapolis time) on the entries Docker could date, and the header reads "Nightly".

Send me what each showed (a screenshot without the browser's tab titles is fine). I record it as Phase 2's verification, but for the tile.

## Afterwards

Send me what steps 0 to 4 printed. I record the deploy in CLAUDE.md's `server/` bullet (the date, the commit, its copies), the plan's Progress, and ClickUp, and section 6 as it comes.

Keep all backups until a separate retention decision. Use the [current checks](rollout-checks.md) for staging, Activity and scheduled verification.

This deploy's copies stay until the next deploy of the Store's programs: `*.bak-u21`, and in `/root/u21-backup` the sha256s, `src.before`, `install.sh.before` and `updates.json.before`. Until then, the rollback below is the way back.

## Rollback

It puts back Phase 1's engine and page (`.bak-u21`). Updates still work, except Caddy's and Tinyauth's: the restored engine asks Tinyauth's old health path again, so it refuses both (rule 4.1, before anything changes). Hold Caddy's and Tinyauth's apply-settings again too (Phase 1's section 11.1): Tinyauth's has no probe first, so it would keep the Store page closed through its 10-minute wait, and Caddy's guard checks stop at the old path's 404, so nothing would check that Caddy's sites still ask for Tinyauth's login. The page has no Updates tab. **After a rollback, don't run section 9.1 or 9.2**: Phase 1's step 0.6 block asks `/api/healthz` and would print `tinyauth: 200`, but the restored engine asks the old path. Run its steps in order, only while no later deploy of the Store's programs has run.

**R1. Lumi.** Nothing: Lumi has no update card yet, and its read of the cached list is answered by Phase 1's engine as by this one.

**R2. Nothing open.** Keep this engine in place until its operations are finished. In a new shell, define `store_idle` from step 0.1 first.
```
store_idle; echo "exit $?"
```
- **Open operations and running Update all runs each `0`, and `exit 0`:** go on.
- **`store_idle: command not found`:** define it (step 0.1) and run R2 again.
- **Any open work, `FAIL` or `exit 1`:** stop. Let a run finish, or recover an op with this engine (Phase 1's section 10), then run R2 again. If this engine can't start, so the work can't be finished with it, stop there and send me R2's output: don't run R3.

**R3. The programs.** The block stops at the first failed check. It verifies both copies and stages the old source before stopping the services, and checks the journal again after they've stopped, before replacing anything.
```
(
set -eu -o pipefail
type store_idle >/dev/null 2>&1 || { echo 'FAIL: define store_idle (step 0.1) first' >&2; exit 1; }
store_idle
programs=$(mktemp -d /usr/local/sbin/.u21-rollback.XXXXXX)
cd /opt/mediastack/store
source=$(mktemp -d "$PWD/.u21-rollback.XXXXXX")
for f in aurora-store aurora-store-page; do
  cp -p "/usr/local/sbin/$f.bak-u21" "$programs/$f"
done
awk '{sub("^/usr/local/sbin/", "", $2); print $1 "  " $2}' /root/u21-backup/programs.sha256 > "$programs/expected"
(cd "$programs" && sha256sum aurora-store aurora-store-page | cmp -s expected -) ||
  { echo 'FAIL: the two rollback programs do not match the baseline' >&2; exit 1; }
cp -a /root/u21-backup/src.before "$source/src"
cp -p /root/u21-backup/install.sh.before "$source/install.sh"
cmp -s "$source/src/deploy/install.sh" "$source/install.sh" ||
  { echo 'FAIL: install.sh.before is not the old source'"'"'s' >&2; exit 1; }
systemctl stop aurora-store-page.socket aurora-store-page.service aurora-store.service
systemctl reset-failed aurora-store-page.socket aurora-store-page.service aurora-store.service 2>/dev/null || true
for unit in aurora-store-page.socket aurora-store-page.service aurora-store.service; do
  [ "$(systemctl show -p ActiveState --value "$unit")" = inactive ] ||
    { echo "FAIL: $unit did not stop" >&2; exit 1; }
done
store_idle
for f in aurora-store aurora-store-page; do
  mv -fT "$programs/$f" "/usr/local/sbin/$f"
  echo "$f put back"
done
sha256sum --strict -c /root/u21-backup/programs.sha256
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
grep -ac '/api/healthz' /usr/local/sbin/aurora-store || [ "$?" = 1 ]
recover=$(grep -ac 'left for recover' /usr/local/sbin/aurora-store || true)
echo "$recover"
[ "$recover" -ge 1 ] || { echo 'FAIL: the restored engine is not Phase 1'"'"'s' >&2; exit 1; }
grep -ac '/updates/apply-all' /usr/local/sbin/aurora-store-page || [ "$?" = 1 ]
D=$(grep -m1 '^DOMAIN=' /opt/mediastack/.env | cut -d= -f2- | tr -d "\"'")
code=$(curl -q -s -o /dev/null -m 10 -w '%{http_code}' --unix-socket /var/lib/aurora-store-page/sock/page.sock "http://store.$D/" || true)
echo "$code"
[ "$code" = 403 ] || { echo 'FAIL: the restored Store page did not reject a request without an identity' >&2; exit 1; }
rm -r -- "$programs" "$source"
)
```

It prints:
- `store_idle`'s counts twice (`0` open, `0` running);
- `aurora-store put back` and `aurora-store-page put back`;
- `OK` for both programs;
- `the Store's source put back`;
- `active` three times;
- `0`, then `1` or more, then `0`: Phase 1's engine and page are live;
- `403`: the page answers, and refuses a request with no name.

If the check after the stop finds open work or an unreadable state, it has replaced neither program: keep the page closed, start this deploy's engine (`systemctl start aurora-store`), resolve the work with Phase 1's section 10, and run R2 and R3 again. For another failure between the stop and the start, check the journal and both programs before starting any service. If it fails after the start, check the units and the page's answer before using the Store. The staging folders are left in place on a failure.

**What stays behind Phase 1's engine:** every update done stays; Phase 1's engine reads every op and run this engine wrote, and `updates.json` as it is (its next check drops the image dates and `too_big` marks, which is harmless); a page-started update op reads in Activity like any other update op, as started from the Store page.
