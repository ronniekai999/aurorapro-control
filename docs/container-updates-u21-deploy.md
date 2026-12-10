# Container updates on the server: Tinyauth's health path and the Updates tab (u21)

**Not run yet.** Written Dec 10, 2026 (Ronnie's call that day: a small deploy of `main`, not waiting for step 2.2's tile). It deploys the Store's engine and page from `main` at this runbook's PR merge, which carries:
- **Tinyauth's health path** (`/api/healthz`, Tinyauth's from v4 on). Phase 1's engine asks v3's `/api/healthcheck`, which the live v5.2.0 answers `404`, so Caddy's and Tinyauth's first updates (Phase 1's runbook, section 9) are refused until this is live.
- **Step 2.1, the Updates tab** (#58): the list on the Store page, Check now, Update, Update all and a run's page.

Nothing else changes: `install.sh`, the units, the page's route and tile, `stack` and the proposer's user are as at desktop drafts 3.2's deploy (235fa19), as they were for Phase 1's. Lumi is unchanged. Step 2.2's tile count ships later, with its own deploy.

After it, Phase 1's runbook (`docs/container-updates-deploy.md`) section 9 runs as written: Caddy, Tinyauth, wg-easy and the monitoring entries' first updates, each by hand from the command line.

**Until each of Caddy, Tinyauth and wg-easy has had its first update by hand, don't press their Update buttons on the new tab, and don't use Update all** (the tab's or `aurora-store updates apply --all`) while any of them reads `update`: Update all would run their first updates unattended.

Run every step as root, in one Bash session, unless a step says otherwise.

## 0. Before

### 0.0 Mine, before I send the source

In a clean checkout of aurorapro-control:
```
(
set -eu
git fetch origin
release=$(git rev-parse --verify origin/main)
for pr in 56 58; do
  merge=$(git log --first-parent --format=%H --grep "^Merge pull request #$pr " -1 "$release")
  if [ -z "$merge" ]; then echo "FAIL: missing PR #$pr on main" >&2; exit 1; fi
  git show -s --format='%h %s' "$merge"
done
git grep -q '"/api/healthz"' "$release" -- store/engine/plumbing.go ||
  { echo 'FAIL: the Tinyauth health fix is not on main' >&2; exit 1; }
git diff --quiet 235fa19 "$release" -- deploy server ||
  { echo 'FAIL: deploy or server changes since 235fa19' >&2; exit 1; }
echo 'deploy and server as at 235fa19'
git log --format='%H %s' -1 "$release"
)
```
Then, on that commit, both CI jobs are green, `real-docker` included. I send the archive and its SHA-256 with the commit.

### 0.1 The state

Define `store_idle` exactly as Phase 1's runbook step 0.1 does (`docs/container-updates-deploy.md`), in this session. Then:
```
store_idle
install -d -m 0700 /root/u21-backup
[ -e /root/u21-backup/started ] || date '+%F %T' > /root/u21-backup/started
grep -ac 'left for recover' /usr/local/sbin/aurora-store; grep -ac '/api/healthz' /usr/local/sbin/aurora-store
grep -ac '/updates/apply-all' /usr/local/sbin/aurora-store-page
if [ ! -e /root/u21-backup/programs.sha256 ] && [ "$(grep -ac 'left for recover' /usr/local/sbin/aurora-store)" -ge 1 ] &&
   [ "$(grep -ac '/api/healthz' /usr/local/sbin/aurora-store)" = 0 ] && [ "$(grep -ac '/updates/apply-all' /usr/local/sbin/aurora-store-page)" = 0 ]; then
  t="$(mktemp /root/u21-backup/.programs.XXXXXX)" &&
    sha256sum /usr/local/sbin/aurora-store /usr/local/sbin/aurora-store-page > "$t" &&
    mv "$t" /root/u21-backup/programs.sha256
fi
wc -l < /root/u21-backup/programs.sha256
[ -e /root/u21-backup/newest-op.before ] || ls -1 /var/lib/aurora-store/journal | LC_ALL=C sort | tail -1 > /root/u21-backup/newest-op.before
cat /root/u21-backup/newest-op.before
ls /usr/local/sbin/aurora-store.bak-u14 /usr/local/sbin/aurora-store-page.bak-u14 2>/dev/null | wc -l
aurora-store updates | head -1
```

It prints:
- **`Open operations: 0` and `Running Update all runs: 0`.** The recorded count is Phase 1's updates so far (Bazarr's and Prowlarr's at least): any number is fine. Exit status 1 (open work, or an error): stop, and send it.
- **`1` or more, then `0`, then `0`:** the live engine and page are Phase 1's. On a second try after step 3: `1` or more three times, this deploy's are live.
- **`2`:** the record of the live programs, written once, only while Phase 1's are live. Step 2 and the rollback check against it.
- **The newest op's id:** step 4 checks no op starts between here and the engine's restart.
- **`2`:** Phase 1's copies of desktop drafts 3.2's programs (`*.bak-u14`). They stay until this deploy is accepted ("Afterwards").
- **`checked <date> <time> (asked by the schedule)`.**

### 0.2 Versions

```
docker version -f '{{.Server.Version}}'
docker compose version --short
```
`29.10.1` and `5.8.1`, as for Phase 1. Anything else: stop and send it.

## 1. The source

I send `aurorapro-control-src-u21.tar.gz`, a `git archive --prefix=aurorapro-control/` of step 0.0's commit, with the commit and its full SHA-256.
```
(
set -eu -o pipefail
archive=/root/aurorapro-control-src-u21.tar.gz
read -r -p 'Enter the published 64-character SHA-256: ' expected
[[ "$expected" =~ ^[0-9a-f]{64}$ ]]
printf '%s  %s\n' "$expected" "$archive" | sha256sum --strict -c -
prefix=$(tar -tzf "$archive" | cut -d/ -f1 | sort -u)
[ "$prefix" = aurorapro-control ]
echo "$prefix"
gzip -dc "$archive" | git get-tar-commit-id
cd /opt/mediastack/store
rm -rf src.new
mkdir src.new
tar -xzf "$archive" -C src.new --strip-components=1
grep -c '"/api/healthz"' src.new/store/engine/plumbing.go
grep -c 'apply-all' src.new/store/page/page.go
old=src
if [ -e /root/u21-backup/src.before ]; then old=/root/u21-backup/src.before; fi
diff -rq "$old/deploy" src.new/deploy >/dev/null
cmp -s "$old/server/stack" src.new/server/stack
echo "deploy files and stack same"
)
```

It prints `OK`, `aurorapro-control`, the commit's full id (the one I named), `1` and `1` or more (the fix and the Updates tab are in the source), and `deploy files and stack same`.

## 2. Back up

Run it on every try; a second try keeps the first try's copies.
```
(
set -eu -o pipefail
cd /opt/mediastack/store
store_idle
test -d src.new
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
for f in /usr/local/sbin/aurora-store /usr/local/sbin/aurora-store-page; do
  if [ -e "$f.bak-u21" ]; then
    echo "$f.bak-u21 kept from before"
  else
    cp -p "$f" "$f.bak-u21.new"
    cmp -s "$f" "$f.bak-u21.new"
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

It prints `… backed up` (or `… kept from before`) twice, `OK` twice, `1` or more then `0` (the copies are Phase 1's programs), `install.sh.before is the old source's`, `700 root` and `the new source is in place`.

## 3. Install

As at Phase 1's step 3: with nothing open, the engine's restart puts nothing back and starts in seconds.
```
(
set -eu
cd /opt/mediastack/store
store_idle
cp src/deploy/install.sh .
env -u PAGE_NAMES_FILE -u PAGE_ASK_NAMES SRC="$PWD/src" STACK_DIR=/opt/mediastack bash install.sh
grep -ac '/api/healthz' /usr/local/sbin/aurora-store
grep -ac '/updates/apply-all' /usr/local/sbin/aurora-store-page
)
```

Among its lines, as at Phase 1's step 3: the units, `store.caddy`, `stack` and the tile `unchanged`; `aurora-store is running`; `aurora-store-page is running` with `no name: 403` and `an allowed name: 200, with the catalog from the engine`; `the proposer's socket answers the proposer only`; `Done.`. Then `1` or more, twice: the new engine and page are live.

A `FAIL` line: stop and send it. Before `== the engine`, only the source and `install.sh` were replaced: put them back as Phase 1's step 3 says, with `u21` for `u14` and `/api/healthz` for `left for recover` in its test (`= 0` means the old engine is still live). Under `== the engine` or later: roll back (R2, then R3).

## 4. After the install

```
for unit in aurora-store.service aurora-store-page.socket aurora-store-page.service; do
  systemctl is-active "$unit" || break
done
[ "$(ls -1 /var/lib/aurora-store/journal | LC_ALL=C sort | tail -1)" = "$(cat /root/u21-backup/newest-op.before)" ] && echo "no op since step 0" || echo "AN OP since step 0"
store_idle
aurora-store activity >/dev/null && echo "activity reads"
runuser -u aurora-store-propose -- curl -q -s -o /dev/null -w '%{http_code}\n' -m 10 --unix-socket /run/aurora-store-propose/propose.sock http://store/v1/updates
D=$(grep -m1 '^DOMAIN=' /opt/mediastack/.env | cut -d= -f2- | tr -d "\"'")
curl -q -s -o /dev/null -w '%{http_code}\n' -m 10 --unix-socket /var/lib/aurora-store-page/sock/page.sock "http://store.$D/api/summary"
docker exec mcp-store mcp-store check
echo "tinyauth: $(curl -q -s -o /dev/null -m 10 -w '%{http_code}' http://127.0.0.1:3010/api/healthz)"
aurora-store updates | head -1
```

It prints `active` three times; `no op since step 0` (`AN OP since step 0`: stop and send `aurora-store activity | head -3`); `0` open operations and running runs; `activity reads`; `200` (Lumi's read of the list); `200` (the tile; a `503` means the page's Tinyauth check is off: send it); `mcp-store check`'s two `OK` lines; `tinyauth: 200`; and the list's header.

Then, in a browser, on the Store page (after Tinyauth's login):
- **The Updates tab** is in the top bar. It lists the four groups with each entry's state, its reason and both images' dates (days in Indianapolis time; "Date unavailable" when Docker couldn't say), and the last check's time with "Nightly" or "Manual".
- **Caddy** reads `update` with an Update button. **Don't press it**: its first update is Phase 1's section 9.1, by hand. The same holds for Tinyauth and wg-easy if they read `update`, and for Update all while any of them does.
- **Activity** lists the old ops, Bazarr's and Prowlarr's updates named as updates.
- Don't press Check now: the nightly check is enough until the first updates are done.

## 5. Phase 1's section 9

Now run `docs/container-updates-deploy.md` section 9 as written, each entry on its own, by hand: 9.1 Caddy, 9.2 Tinyauth, 9.3 wg-easy (from a session that doesn't run through the VPN), 9.4 the monitoring entries. Its step 0.6 block now asks `/api/healthz` and must print `tinyauth: 200`.

## Afterwards

Send me what steps 0 to 4 printed, and the morning after the first nightly check on this engine, `aurora-store updates | head -2`. I record the deploy in CLAUDE.md's `server/` bullet (the date, the commit, its copies), the plan's Progress, and ClickUp.

Once this deploy is accepted (the Updates tab read as above, and a nightly check run on its engine), Phase 1's copies of desktop drafts 3.2's programs can go. They're the way back only to the engine before Phase 1's, which this deploy's own copies replace:
```
rm /usr/local/sbin/aurora-store.bak-u14 /usr/local/sbin/aurora-store-page.bak-u14 && rm -r /root/u14-backup && echo "u14's copies removed"
```

This deploy's copies stay until the next deploy of the Store's programs: `*.bak-u21`, and in `/root/u21-backup` the sha256s, `src.before`, `install.sh.before` and `updates.json.before`. Until then, the rollback below is the way back.

## Rollback

It puts back Phase 1's engine and page (`.bak-u21`): every update works again, but Tinyauth's health path is v3's again (so Caddy's and Tinyauth's updates refuse), and the page has no Updates tab. Run its steps in order, only while no later deploy of the Store's programs has run.

**R1. Lumi.** Nothing: Lumi has no update card yet, and its read of the cached list is answered by Phase 1's engine as by this one.

**R2. Nothing open.**
```
store_idle
```
Open operations and running Update all runs each `0`: go on. Any open work or an error: stop, let it finish or recover it with this engine (Phase 1's section 10), then run R2 again.

**R3. The programs.** Phase 1's R3 (`docs/container-updates-deploy.md`, "Rollback"), with:
- `u21` for `u14` throughout (`.bak-u21`, `/root/u21-backup`, the staging folders' `.u21-rollback.` names);
- its check of the restored engine, `grep -ac 'left for recover' /usr/local/sbin/aurora-store || [ "$?" = 1 ]` printing `0`, replaced by `grep -ac '/api/healthz' /usr/local/sbin/aurora-store || [ "$?" = 1 ]` printing `0`, and `grep -ac 'left for recover' /usr/local/sbin/aurora-store` printing `1` or more.

It prints the same lines as Phase 1's R3, with those two counts.

**What stays behind Phase 1's engine:** every update done stays; Phase 1's engine reads every op and run this engine wrote, and `updates.json` as it is (the image dates and `too_big` marks are dropped at its next check, which is harmless); a page-started update op reads in Activity as any other.
