# Desktop drafts deploy (3.2): the Store's engine and page, then Lumi

**Run Dec 6 and 7, 2026** (Firefox run twice and undone; Chrome run and undone on Dec 7; recorded in CLAUDE.md and `plans/archive/desktop-drafts.md`'s execution record). This is desktop drafts' step 3.2, written at step 3.1. Changed in the record PR before Chrome's run on Dec 7, which used them: step 7.5's profile path (current Firefox keeps its profile in `.config/mozilla`, not `.mozilla`; step 8's lines follow it), what its count leads to (the folder-mode check, marked there), and "Afterwards", which now says when each half of this deploy's copies goes. Changed after Chrome's run: the Rollback's opening (when R2 and R3 may run alone, and the note on its `install.sh` copies). On Dec 10, once its copies were removed (after container updates' Phase 1 deploy), "Afterwards" gained that note and the Rollback heading a line saying it can't run.

**What changes:**
- **The Store's engine and page** (`/usr/local/sbin/aurora-store`, `aurora-store-page`), built by `deploy/install.sh` from merged `main` at 3.1's merge. They bring:
  - **Container updates 1.1** (#42): the update check, run nightly at 03:17 or by hand. It changes no container, and there is no update op yet.
  - **Desktop drafts 1.1, 1.2 and 3.1** (#44, #45, 3.1's PR): a draft's `desktop` and `shm_mib`, a desktop's review, and every draft's route refusing other origins and other pages' frames.
  - Nothing else changes: `stack`, the units, the page's route and tile, and the proposer's user stay as #38's deploy left them, and step 1 checks that.
- **Lumi** (`/opt/mediastack/lumi`), from `master` by Lumi's own `deploy/install.sh`: the bot and mcp-store together, from one image.
  - Lumi PRs merged since its last deploy (Dec 5, #75 to #77): **#78** (desktop drafts 2.1, Lumi's fit), and no other, so the source is `master` at #78's merge, `3c0e4bc`. If another Lumi PR merges first, I list it here before sending a later `master`. Step 0 checks that #76 is live and #78 isn't.
  - #78 changes no `lumi.yaml`, compose file or `.env`. Lumi's README names no deploy step for it.

**What it changes for you:**
- **Firefox, Chrome and 81 more of LinuxServer's desktop apps** can be Lumi's Store drafts. Each has a desktop's review, and 82 of the 83 get 1 GB of shared memory (ScummVM lists none). Every draft installed from now on refuses other origins and other pages' frames.
- **The update check runs every night at 03:17.**
  - It downloads each newer image under the Store's own name (`aurora-store/candidate:<entry>`). Until container updates' own deploy, it updates nothing.
  - Each outdated entry keeps one candidate image on Docker's disk. A desktop's is 1 to 5 GB, refreshed as LinuxServer rebuilds it.
  - It downloads nothing while Docker's disk has less than 10 GiB free.
- **Drafts installed before this deploy keep the route they were installed with,** which has no origin check. Step 0 lists them, and reinstalling each is your call.

**How to run it:**
- As root, in bash, at a quiet time: step 4 restarts the engine, and step 5 recreates Lumi's containers.
- If a check doesn't match, stop there and send me what it printed. Every step can be run again.
- Nothing here prints a secret: `.env` files are copied, never printed, and only single named lines are read from them.

Which failures stop what:
- **The deploy stops** on a failed `git log` check (mine, before I send the source), a failed step 0 state check, or a failed `DOMAIN` check.
- **The desktop installs (steps 7 and 8) are held** by a failed Docker check or less than 10 GiB free, until you decide. Everything else goes ahead.
- **Nothing is held** by a failed ownership or compose-file check (rule 9). The update check refuses that entry on its own, and the failure goes into container updates 1.2's task.
- **Mount options are information only:** whether the appdata and library disks hold `nosuid` and `nodev` is for you to know, not a gate.

## 0. Before

I check the commit before I send its source, in a checkout of aurorapro-control at 3.1's merge:
```
git log --format=%s HEAD | grep -ciE '^(container )?updates 1\.2|updates-1\.2'
git log --format='%h %s' -1
```
It prints `0`, then the merge commit I name with the tarball: `main` holds no commit of container updates 1.2 (its commits and branch are named so, as 1.1's were). That plan's 1.2 is blocked by this deploy, so nothing here can update a container.

### 0.1 The state

```
install -d -m 0700 /root/dd32-backup
grep -lE '"state": "(running|rollback_failed)"' /var/lib/aurora-store/journal/*/op.json 2>/dev/null | wc -l
sha256sum /opt/mediastack/stack | cut -c1-16
grep -ac admin_made_by /usr/local/sbin/aurora-store; grep -ac 'X-Frame-Options' /usr/local/sbin/aurora-store
if [ ! -e /root/dd32-backup/programs.sha256 ] && [ "$(grep -ac 'X-Frame-Options' /usr/local/sbin/aurora-store)" = 0 ] && [ "$(grep -ac admin_made_by /usr/local/sbin/aurora-store)" -ge 1 ]; then
  t="$(mktemp /root/dd32-backup/.programs.XXXXXX)" &&
    sha256sum /usr/local/sbin/aurora-store /usr/local/sbin/aurora-store-page > "$t" &&
    mv "$t" /root/dd32-backup/programs.sha256
fi
wc -l < /root/dd32-backup/programs.sha256
docker cp mcp-arr:/usr/local/bin/mcp-arr - | grep -ac regrab-list
docker cp mcp-store:/usr/local/bin/mcp-store - | grep -ac "the Store gives only LinuxServer's desktop apps"
a=$(docker inspect --type container -f '{{.Image}}' lumi); b=$(docker image inspect -f '{{.Id}}' lumi:local); [ -n "$a" ] && [ "$a" = "$b" ] && echo "lumi:local is live" || echo "lumi:local is NOT live"
aurora-store list | awk '$2 == "on" && /Installed from a draft/ {print $1}'
```

It prints:
- `0`: no op is running or waiting to be put back.
- `0d240f3177d3b8ca`: 1.8's `stack`, which this deploy keeps.
- `1` or more, then `0`: the live engine is #38's. If an earlier try's step 4 got past `== the engine` and R3 hasn't run since, the second count is `1` or more: this deploy's engine is live.
- `2`: the record of the live programs, written once, and only while #38's engine is live. Step 2 and the rollback check against it.
- `1` or more: Lumi #76 is live, so its Dec 5 deploy is.
- `0`: Lumi #78 isn't live. On a second try after step 5, it's `1` or more.
- `lumi:local is live`: the image Lumi's install.sh built last is what Lumi runs.
- Then the App IDs of the drafts installed before this deploy, one a line, or nothing. They keep their route without the origin check, and I note them in CLAUDE.md.

If the Lumi counts disagree with this, an earlier deploy stopped part-way: stop and tell me.

### 0.2 Rule 9's pre-checks

These read names, owners and modes only:
```
cd /opt/mediastack
for d in / /opt /opt/mediastack /opt/mediastack/seerr /opt/mediastack/tinyauth /opt/mediastack/monitoring; do stat -c '%n %U %A' "$d"; done
for f in docker-compose.yml docker-compose.override.yml .env wg-easy-init.env seerr/compose.yaml seerr/.env tinyauth/compose.yaml tinyauth/.env monitoring/compose.yaml monitoring/.env; do
  [ -e "$f" ] && stat -c '%n %U %A' "$f" || echo "$f none"
done
c="docker-compose.yml docker-compose.override.yml seerr/compose.yaml tinyauth/compose.yaml monitoring/compose.yaml"
for f in $c; do [ -e "$f" ] && printf '%s %s\n' "$f" "$(grep -cE '^[[:space:]]*-?[[:space:]]*(include|extends|label_file)[[:space:]]*:' "$f")"; done
for f in $c; do [ -e "$f" ] && grep -A6 -E '^[[:space:]]*env_file[[:space:]]*:' "$f" | grep -oE '[[:alnum:]_./-]*\.env\b'; done | sort | uniq -c
```

It prints:
- **The folders:** each owned by `root`, with no `w` in the group's or others' places of its mode (the 6th and 9th characters). Only `/` and `/opt`, the folders above the projects, may instead end in `t` (sticky), as the engine allows; a project folder (`/opt/mediastack`, `seerr`, `tinyauth`, `monitoring`) gets no such exception.
- **The files:** each `root`, with no `w` but the owner's. A file that isn't there prints `none`. That's fine for an override or a project's `.env` it doesn't have (`monitoring/.env`), and for `wg-easy-init.env` once `setup.sh` has removed it: say which.
- **`include`, `extends` and `label_file`:** each compose file with `0`.
- **The env files the compose files name:** only `.env` and `wg-easy-init.env` (written `./wg-easy-init.env` in the stack's file), with counts. This shows names ending in `.env` only, so nothing else of the files is printed; the engine reads every `env_file` itself and refuses a project naming any other, so another name shows at step 6, as that project's entries reading `not root's`.

A failure here doesn't stop the deploy: the check reads that project's entries as `not root's`, and I put it into container updates 1.2's task.

### 0.3 Docker, `DOMAIN` and the disks

```
for p in "$(docker info -f '{{.DockerRootDir}}')" /var/lib/containerd; do [ -d "$p" ] && stat -f -c '%a %S' "$p"; done | awk '{b=$1*$2; if (m == "" || b < m) m = b} END {printf "%.1f GiB free%s\n", m/1073741824, (m < 10737418240 ? ": HOLD" : "")}'
docker exec caddy caddy version | cut -d' ' -f1
v=$(docker version -f '{{.Server.Version}}'); fw=$(systemctl is-active firewalld 2>/dev/null)
if printf '28.3.3\n%s\n' "$v" | sort -VC; then echo "docker $v: ok"
elif printf '28.0.0\n%s\n' "$v" | sort -VC && [ "$fw" != active ]; then echo "docker $v, firewalld $fw: ok"
else echo "docker $v, firewalld $fw: HOLD"; fi
docker info 2>/dev/null | grep -i 'firewall backend' || echo "no Firewall Backend line"
cat /etc/docker/daemon.json 2>/dev/null | grep -cE 'allow-direct-routing|"iptables"[[:space:]]*:[[:space:]]*false'
ps -o args= -C dockerd | grep -cE -- '--allow-direct-routing|--iptables=false'
systemctl cat docker 2>/dev/null | grep -cE -- '--allow-direct-routing|--iptables=false'
tr '\0' '\n' < "/proc/$(pgrep -o -x dockerd)/environ" | grep -c '^DOCKER_INSECURE_NO_IPTABLES_RAW=1$'
docker network ls -q | xargs docker network inspect -f '{{.Name}}{{with index .Options "com.docker.network.bridge.trusted_host_interfaces"}} {{.}}{{end}}' | awk 'NF > 1' | wc -l
e() { grep -m1 "^$1=" /opt/mediastack/.env | cut -d= -f2- | tr -d "\"'"; }
[ "$(docker exec caddy printenv DOMAIN)" = "$(e DOMAIN)" ] && echo "DOMAIN same" || echo "DOMAIN differs"
for p in "$(e APPDATA)" "$(e DATA_ROOT)"; do
  findmnt -no TARGET,OPTIONS -T "$p" | awk '{n=split($2,o,","); s=""; for(i=1;i<=n;i++) if(o[i]=="nosuid"||o[i]=="nodev") s=s" "o[i]; print $1":"(s==""?" neither":s)}'
done
docker info --format '{{json .DriverStatus}}' | grep -c io.containerd.snapshotter.v1
```

It prints:
- **Docker's free space,** like `250.3 GiB free`: the smaller of its own folder's and containerd's (where images live on the containerd store), in bytes as the update check reads them (blocks available times their size, not rounded). Below 10 GiB it says `: HOLD`, and the desktop installs are held: a desktop's image is 1 to 5 GB, and an install checks no free space. The update check itself downloads nothing then.
- **Caddy's version,** `v2.11.9`: the one CI's route tests run in. Another version doesn't stop the deploy; send it to me, and step 7's checks through Caddy show whether its routes behave.
- **The Docker verdict:** `docker <version>: ok`, or `…, firewalld inactive: ok`. A `HOLD` holds the desktop installs. Docker 28.0.0 stopped neighbour hosts reaching ports published on a loopback address, and 28.3.3 fixed a firewalld reload reopening them (CVE-2025-54388). A desktop has no login of its own, so this matters.
- **The firewall backend:** `Firewall Backend: iptables` (or `iptables+firewalld`). `nftables` holds the desktop installs: whether that backend keeps loopback-published ports closed to the network isn't known. `no Firewall Backend line` counts as iptables when the Docker version is below 29, which has no other backend; on 29 or later it holds them.
- **The settings,** `0` five times:
  - `allow-direct-routing` or `"iptables": false` in `daemon.json`;
  - either one on dockerd's command line;
  - either one in its unit;
  - `DOCKER_INSECURE_NO_IPTABLES_RAW=1` in its environment;
  - a bridge with `trusted_host_interfaces`.

  Anything else holds the desktop installs. With Docker's firewall rules off, the backend line still says iptables, so only these counts show it.
- **`DOMAIN same`:** the routes read `{$DOMAIN}` from Caddy's environment, so `differs` stops the deploy.
- **The two disks' mount points,** each with `nosuid`, `nodev`, both, or `neither`. This is for you to know, not a gate. A desktop's root can leave files owned by root on these disks, and `nosuid,nodev` stops them working.
- **The image store:** `1` for the containerd store (Docker 29's default for new installs), `0` for the classic one. The update check's removals differ between the two (container updates' rule 1), and I note which in container updates 1.2's task.

## 1. The sources

I send two files and their fingerprints, the first 16 hex of each sha256:
- `aurorapro-control-src-dd32.tar.gz`, a `git archive --prefix=aurorapro-control/` of merged `main` at 3.1's merge;
- `lumi-src-dd32.tar.gz`, a `git archive --prefix=src/` of merged `master`.

```
sha256sum /root/aurorapro-control-src-dd32.tar.gz /root/lumi-src-dd32.tar.gz | cut -c1-16
tar -tzf /root/aurorapro-control-src-dd32.tar.gz | cut -d/ -f1 | sort -u
tar -tzf /root/lumi-src-dd32.tar.gz | cut -d/ -f1 | sort -u
cd /opt/mediastack/store
rm -rf src.new && mkdir src.new && tar -xzf /root/aurorapro-control-src-dd32.tar.gz -C src.new --strip-components=1
grep -c 'header ?X-Frame-Options SAMEORIGIN' src.new/store/render/render.go
old=src; [ -e /root/dd32-backup/src.before ] && old=/root/dd32-backup/src.before
diff -rq "$old/deploy" src.new/deploy >/dev/null && cmp -s "$old/server/stack" src.new/server/stack && echo "deploy files and stack same"
```

It prints:
- the two fingerprints I sent;
- `aurorapro-control`;
- `src`;
- `1`;
- `deploy files and stack same`: only the programs change.

## 2. Back up

### 2.1 The Store's source and programs

Run it on every try: a second try keeps the first try's copies, which are from before this deploy, and puts the new source in place again. A program's copy gets its `.bak-dd32` name only once it's whole.
```
cd /opt/mediastack/store
[ -e /root/dd32-backup/install.sh.before ] || cp -p install.sh /root/dd32-backup/install.sh.before
if [ -d src.new ]; then
  if [ -e /root/dd32-backup/src.before ]; then rm -rf src; else mv src /root/dd32-backup/src.before; fi && mv src.new src
else echo "no src.new: run step 1 first"; fi
for f in /usr/local/sbin/aurora-store /usr/local/sbin/aurora-store-page; do
  if [ -e "$f.bak-dd32" ]; then echo "$f.bak-dd32 kept from before"
  else cp -p "$f" "$f.bak-dd32.new" && cmp -s "$f" "$f.bak-dd32.new" && mv "$f.bak-dd32.new" "$f.bak-dd32" && echo "$f backed up"; fi
done
awk '{print $1 "  " $2 ".bak-dd32"}' /root/dd32-backup/programs.sha256 | sha256sum -c
grep -ac admin_made_by /usr/local/sbin/aurora-store.bak-dd32; grep -ac 'X-Frame-Options' /usr/local/sbin/aurora-store.bak-dd32
grep -c 'header ?X-Frame-Options SAMEORIGIN' src/store/render/render.go
```

It prints:
- `… backed up` for both programs, or `… kept from before`;
- `OK` for both: the copies match step 0's record;
- `1` or more, then `0`: they're #38's;
- `1`: the new source is in place.

### 2.2 Lumi

```
cd /opt/mediastack/lumi
[ -e /root/dd32-backup/lumi-src.before ] || { rm -rf /root/dd32-backup/lumi-src.tmp && cp -a src /root/dd32-backup/lumi-src.tmp && mv /root/dd32-backup/lumi-src.tmp /root/dd32-backup/lumi-src.before; }
for f in lumi.yaml compose.yaml .env install.sh; do [ -e /root/dd32-backup/lumi-$f.before ] || cp -p $f /root/dd32-backup/lumi-$f.before; done
grep -c '^[A-Za-z_][A-Za-z0-9_]*=' /root/dd32-backup/lumi-.env.before
docker image inspect lumi:before-dd32 >/dev/null 2>&1 || docker tag "$(docker inspect --type container -f '{{.Image}}' lumi)" lumi:before-dd32
docker image inspect -f '{{.Id}}' lumi:before-dd32 | cut -c1-19
cd /opt/mediastack/lumi && [ -d /root/dd32-backup/lumi-src.before ] && rm -rf src && tar -xzf /root/lumi-src-dd32.tar.gz && grep -c WhyShmNotDesktop src/internal/store/fit.go
```

It prints:
- the number of lines with a setting in Lumi's `.env` copy (counted, never printed);
- the start of the image ID now tagged `lumi:before-dd32`;
- a count of `1` or more: #78's source is in place.

A copy cut short, by a full disk say, leaves no `lumi-src.before`, and the live `src` stays in place.

## 3. Lumi's tests

As Develop runs them on the server, on at most 8 CPUs (about ten minutes):
```
docker run --rm --cpus 8 -v lumi-gomod:/go/pkg/mod -v lumi-gocache:/root/.cache/go-build -v /opt/mediastack/lumi/src:/src -w /src \
  golang:1.26.11-alpine go test -count=1 -timeout 30m ./... 2>&1 | grep -vE '^ok|no test files|^go: downloading'; echo "exit ${PIPESTATUS[0]}"
```

It prints only `exit 0`.

If it prints anything else, stop and send it to me. If you stop the deploy here, put the sources back, so that a later run of either install.sh can't deploy this release without these checks. To go on later, start again at step 0.
```
if [ "$(docker cp mcp-store:/usr/local/bin/mcp-store - | grep -ac "the Store gives only LinuxServer's desktop apps")" = 0 ]; then
  cd /opt/mediastack/lumi && [ -d /root/dd32-backup/lumi-src.before ] && rm -rf src && cp -a /root/dd32-backup/lumi-src.before src && echo "Lumi's source put back" || echo "Lumi's source NOT put back"
else echo "#78 is live: Lumi's source stays"; fi
if [ "$(grep -ac 'X-Frame-Options' /usr/local/sbin/aurora-store)" = 0 ]; then
  cd /opt/mediastack/store && [ -d /root/dd32-backup/src.before ] && rm -rf src && cp -a /root/dd32-backup/src.before src && cp -p /root/dd32-backup/install.sh.before install.sh && echo "the Store's source put back" || echo "the Store's source NOT put back"
else echo "this deploy's engine is live: the Store's source stays"; fi
```
It puts each source back only while the release from before this deploy is the live one, and otherwise leaves it and says so. It prints two lines: send them to me.

## 4. Install the Store

```
cd /opt/mediastack/store && cp src/deploy/install.sh . && bash install.sh
grep -ac 'X-Frame-Options' /usr/local/sbin/aurora-store; grep -ac "Its own login: none" /usr/local/sbin/aurora-store-page
aurora-store updates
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

Its `WARN couldn't read Tinyauth's user list` line, if it prints one, is the same as at #38's deploy.

Then:
- `1` or more, twice: the new engine and page are live.
- `no check has run yet: aurora-store updates check`, unless 03:17 has passed since.

If it stops with a `FAIL` line, don't go on, and send it to me:
- **before `== the engine`:** nothing is replaced but the Store's source (step 2.1), its `install.sh` (step 4's copy) and Lumi's source (step 2.2), and Lumi runs on, so don't roll back yet. If you stop the deploy there, run step 3's put-back block;
- **under `== the engine` or later:** roll back in the rollback's order. Run R1 first only if #78 is live (step 0.1's mcp-store line, run now, prints `1` or more); on a first try it isn't. Then R2 (its op check first; its list prints nothing yet) and R3, which puts the Store's source back too. Then step 3's put-back block, for Lumi's source;
- **under `== the proposer's socket`, at the very end:** everything else is installed and working, so send it to me before rolling back.

To go on later, start again at step 0.

## 5. Install Lumi

```
cd /opt/mediastack/lumi && cp src/deploy/install.sh . && bash install.sh --no-model
docker exec mcp-store mcp-store check
docker ps --filter label=com.docker.compose.project=lumi --format '{{.Names}} {{.Status}}' | sort
docker cp mcp-store:/usr/local/bin/mcp-store - | grep -ac "the Store gives only LinuxServer's desktop apps"
```

Among install.sh's lines:
- `config ok`;
- `lumi-gate is running.`;
- the containers, with `lumi` and `mcp-store` among them;
- under `== Store drafts check (mcp-store)`, `OK    the Store's proposer socket answers: ...` and `OK    LinuxServer's list: N images ...`.

Then:
- `mcp-store check`'s two `OK` lines;
- each Lumi container `Up` (`(healthy)` where it has a check);
- `1` or more: #78 is live.

If install.sh stops part-way, send me what it printed. To go back, the rollback's step R1 puts Lumi back on its own; the Store can stay.

## 6. The update check, once by hand

```
aurora-store updates check
for p in "$(docker info -f '{{.DockerRootDir}}')" /var/lib/containerd; do [ -d "$p" ] && stat -f -c '%a %S' "$p"; done | awk '{b=$1*$2; if (m == "" || b < m) m = b} END {printf "%.1f GiB free%s\n", m/1073741824, (m < 10737418240 ? ": HOLD" : "")}'
docker image ls aurora-store/candidate --format '{{.Tag}} {{.Size}}'
```

It prints:
- `checking ...`, then the list: each entry's name, group, state and why, and `N to update`;
- Docker's free space again, in the same words;
- each candidate the check downloaded, with its size.

Send me the list. It's the first real-Docker answer: the settings hash against the containers' labels, profiles, and the registry. It goes into container updates 1.2's task.

- **`not root's`:** an entry here is step 0.2's failure, if any.
- **`settings changed`:** an entry here means its running container doesn't match its compose files.
- **`unreadable`:** an entry here means a read failed, and `journalctl -u aurora-store --since -10min` says why.

A check asked within 15 minutes of another answers `xx a check was asked for less than 15 minutes ago (Docker Hub's limits); try again in …`: wait that long and run it again.

## 7. Firefox

Run this only with step 0.3's Docker checks passed, and Docker's free space with no `HOLD` now, after step 6's downloads:
```
for p in "$(docker info -f '{{.DockerRootDir}}')" /var/lib/containerd; do [ -d "$p" ] && stat -f -c '%a %S' "$p"; done | awk '{b=$1*$2; if (m == "" || b < m) m = b} END {printf "%.1f GiB free%s\n", m/1073741824, (m < 10737418240 ? ": HOLD" : "")}'
```
Otherwise wait for your call.

1. **In your DMs with Lumi,** ask "can you add Firefox to the Store?".
   - Lumi offers Firefox's card. Its port line includes "behind Caddy's HTTPS (LinuxServer's HTTPS port 3001 isn't published)" (the folders follow on the same line), and a line reads "Shared memory: 1 GB (Docker's default is 64 MB)".
   - Press **Add as a draft**. The card ends "Added to the Store page as a draft ✅ ...".
2. **On the Store page,** open Firefox under Drafts.
   - It says "Its own login: none", with rows for its port (3000, behind Caddy's HTTPS) and its shared memory (1 GB).
   - Its "Before you install", under "What it can reach", has the five desktop lines, the first starting "It runs a whole desktop on the server with no login of its own".
   - Review it with both choices off, and install. Its first start can take several minutes.
3. **The checks:**
   ```
   docker inspect -f '{{.HostConfig.ShmSize}}' firefox
   e() { grep -m1 "^$1=" /opt/mediastack/.env | cut -d= -f2- | tr -d "\"'"; }; D=$(e DOMAIN); A=$(e APPDATA)
   ws=(-H 'Connection: Upgrade' -H 'Upgrade: websocket' -H 'Sec-WebSocket-Version: 13' -H 'Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==')
   for l in other none own; do
     case $l in other) o="https://other.$D";; none) o="";; own) o="https://firefox.$D";; esac
     for w in plain ws; do
       if [ $w = ws ]; then x=("${ws[@]}"); else x=(); fi
       curl -q -s --http1.1 -o /dev/null -D - -m 10 --resolve "firefox.$D:443:127.0.0.1" ${o:+-H "Origin: $o"} "${x[@]}" "https://firefox.$D/websockify" |
         tr -d '\r' | awk -v l=$l -v w=$w 'NR==1{c=$2} tolower($1)=="x-frame-options:"{f=$2} END{print l" "w": "c" "f}'
     done
   done
   ```
   It prints:
   - `1073741824`: 1 GiB of shared memory.
   - Six lines, each ending `SAMEORIGIN` (they name no address). A `401` line may end in Tinyauth's own value instead, if Tinyauth sends one: tell me which.
     - `other plain: 403` and `other ws: 403`: another subdomain's origin, refused before Tinyauth;
     - `none plain: 401`, `none ws: 401`, `own plain: 401` and `own ws: 401`: Tinyauth's answer, for no origin and the app's own.
4. **In a fresh private window,** open `https://firefox.<your domain>`.
   - It asks for Tinyauth's login, then shows Firefox's desktop.
   - In your browser's developer tools (Network), the desktop page's own answer: tell me its `X-Frame-Options` and, if it has one, whether its `Content-Security-Policy` has `frame-ancestors`. The app's own rule wins over the route's, so this is the one place it shows.
   - A YouTube video plays.
   - In the desktop's side panel, a file uploads and one downloads, and the clipboard works both ways.
   - **A saved HTML file:** in the desktop's own browser, save any page as HTML into `~/Desktop`, then open it from the side panel's file browser. If your browser shows it as a page (rather than downloading a file), undo Firefox and tell me: a link to that file would run its script as the desktop's own address. This is one of the plan's two unknowns about Selkies.
   - **A sharing link:** the side panel's sharing section lists links that end in a `#` part. Open one in a second private window, after Tinyauth's login, and note what it gives you: watching only, or control of the desktop. Tell me either way. It's behind Tinyauth like the rest, so this records what a link from another page could open, not a hole by itself.
5. **The profile, after that use** (the browser may make some of its files only once it's used):
   ```
   A=$(grep -m1 '^APPDATA=' /opt/mediastack/.env | cut -d= -f2- | tr -d "\"'")
   find "$A/firefox/.config/mozilla" -type f -perm /044 2>/dev/null | wc -l
   ls -d "$A/firefox/.config/mozilla" 2>/dev/null | wc -l
   ```
   It prints:
   - A count of the files in the browser's profile that the group or others may read, by the files' own modes: a count, never names. As run, a count above `0` meant the `/config` risk line gains "and other logins on the server may read them", by a follow-up change. (Changed after the run, Ronnie's call on Dec 7:) send `stat -c '%a %U' "$A/firefox/.config/mozilla"` with it. A file is out of other logins' reach when any folder on its path lets in no one but its owner (`700`, group included), so the line is added only when some counted file has every folder on its path open to the group or others. A profile folder that is `700` settles that for every file under it; one that isn't needs a look file by file. Firefox's 435 such files and Chrome's 124 sit under `700` profile folders of `media`'s, so the line stays as it is.
   - `1`: the profile folder is where the count looked. A `0` means it isn't there, even after that use: send me `ls -A "$A/firefox"`, which prints the names in the app's folder (no contents).
6. **Keep it or undo it** on the Store page.

## 8. Chrome

Chromium's sandbox behaves differently, so Chrome gets its own run of step 7:
- ask Lumi for Chrome;
- read `firefox` as `chrome` in every command, step 7.5's profile lines included (the `stat` one too);
- in those lines, read `.config/google-chrome` in place of `.config/mozilla`;
- if the second prints `0`, send me `ls -A "$A/chrome" "$A/chrome/.config"` (in the same shell, after those lines) in place of step 7.5's, which prints the names in the app's folder and its `.config` (no contents).

## 9. The morning after

After the first nightly check with Firefox and Chrome kept (03:17, Indianapolis time):
```
aurora-store updates | head -1
for p in "$(docker info -f '{{.DockerRootDir}}')" /var/lib/containerd; do [ -d "$p" ] && stat -f -c '%a %S' "$p"; done | awk '{b=$1*$2; if (m == "" || b < m) m = b} END {printf "%.1f GiB free%s\n", m/1073741824, (m < 10737418240 ? ": HOLD" : "")}'
docker image ls aurora-store/candidate --format '{{.Tag}} {{.Size}}'
```

It prints:
- `checked <date> <time> (asked by the schedule)`: 03:17 in Indianapolis, shown in the server's own time zone;
- Docker's free space, in the same words;
- each candidate, with its size.

If space runs short, remove a candidate by name with the commands below. The check downloads one again only while its entry is still outdated and 10 GiB are free. Removing the tag alone leaves an image pulled by its digest in place, so the block also removes its digest names, as the engine does: only once no tag names it (the containerd store lists digest names among the tags, so those aren't counted), no container uses it, and its digest names are all in one repository (an image someone also pulled under another name stays):
```
t=aurora-store/candidate:<entry>
id=$(docker image inspect -f '{{.Id}}' "$t") && docker rmi "$t"
tags=$(docker image inspect -f '{{range .RepoTags}}{{println .}}{{end}}' "$id" 2>/dev/null | grep -v '@' | grep -c .)
used=$(docker ps -a -q --filter "ancestor=$id" | wc -l)
repos=$(docker image inspect -f '{{range .RepoDigests}}{{println .}}{{end}}' "$id" 2>/dev/null | grep . | sed 's/@.*//' | sort -u | wc -l)
echo "tags $tags, containers $used, repositories $repos"
[ "$tags" = 0 ] && [ "$used" = 0 ] && [ "$repos" = 1 ] && docker image inspect -f '{{range .RepoDigests}}{{println .}}{{end}}' "$id" | grep . | xargs -r docker rmi
```
It prints `tags 0, containers 0, repositories 1` and the names it removed, or, with any other counts, removes nothing more than the tag.

## Afterwards

Send me what steps 0 to 9 printed. Then I record the deploy in CLAUDE.md:
- the deploy itself, the new backup, and that container updates 1.1 is live with its nightly check;
- the drafts from step 0 that keep their old route;
- dropping its "no deploy of the Store's programs until desktop drafts 3.2" line;
- the removals below, once you've run them.

Once Firefox is accepted, two sets of copies can go, and this deploy's stay:
- **#38's copies:** this deploy's copies replace them as the way back:
  ```
  rm /usr/local/sbin/aurora-store.bak-s34l /usr/local/sbin/aurora-store-page.bak-s34l && rm -r /root/s34l-backup
  ```
- **Lumi's 2.7 deploy copies,** if they're still there: Lumi's README says they go at the next Lumi deploy, and whether Dec 5's removed them isn't recorded. This prints what it found:
  ```
  if docker image inspect lumi:before-d27 >/dev/null 2>&1; then docker rmi lumi:before-d27; else echo "no lumi:before-d27"; fi
  [ -d /root/d27-backup ] && rm -rf /root/d27-backup && echo "d27-backup removed" || echo "no /root/d27-backup"
  ```
- **This deploy's copies** stay, each half until its own next deploy: the programs' (`*.bak-dd32`, and in `/root/dd32-backup` the sha256s, `src.before` and `install.sh.before`) until the next deploy of the Store's programs, and Lumi's (`lumi:before-dd32` and `/root/dd32-backup/lumi-*`) until the next deploy of Lumi. Until then, the rollback below is the way back. (Removed Dec 10, both halves and the folder, after container updates' Phase 1 deploy had updated Bazarr and Prowlarr and run its first nightly check; Lumi's half was still there then; Lumi was at #81 when checked, and whether a Lumi deploy ran before the removal isn't recorded. This rollback can't run now.)

## Rollback

**It can't run since Dec 10**, when its copies were removed: don't run it. Its program copies and Lumi's image are gone: R3 would first stop the live engine and page (putting back any op under way and cutting a running check short), then print `NOT put back` and start them again, and R2 would discard waiting desktop drafts for nothing. Container updates' Phase 1 rollback (`docs/container-updates-deploy.md`, "Rollback") is the way back now.

Use it if a step above says to, or later to go back while the copies remain. Before leaning on it, check `/root/dd32-backup/install.sh.before` and `lumi-install.sh.before`: they were taken with a plain `cp -p` and never compared with what they copied. Compare each by sha256 with what it should be a copy of (first `src.before/deploy/install.sh`, and Lumi's `install.sh` at #76's merge), printing match or differ only. It puts back what was live before this deploy: Lumi at #76's merge and #38's programs. So run R1 only while no later Lumi deploy has run (#78 is live, or step 5 stopped part-way), and R2 and R3 only while no later deploy of the Store's programs has run; after one, roll that one back instead. Once a later Lumi deploy has run, R1 doesn't (and can't once Lumi's half, `lumi:before-dd32` and `/root/dd32-backup/lumi-*`, is gone), and R2 and R3 may run alone: #38's engine then refuses the desktop drafts that Lumi proposes (their new fields) and takes the rest. Run its steps in order:
1. **Lumi first.** An older engine refuses a desktop draft's new fields, so Lumi goes back before the engine.
2. **Then any op left unfinished, and the waiting desktop drafts.** An op the engine puts back can leave a draft waiting again, so the ops come first. An older engine would read a kept desktop draft without its new fields, and install it without its shared memory, without the origin check and frame rule on its route, and with the generic draft review.
3. **Then the programs.**

**R1. Lumi:**
```
if cd /opt/mediastack/lumi && [ -d /root/dd32-backup/lumi-src.before ] && rm -rf src && cp -a /root/dd32-backup/lumi-src.before src; then
  echo "Lumi's source put back"
  cp -p /root/dd32-backup/lumi-install.sh.before install.sh
  for f in lumi.yaml compose.yaml .env; do cmp -s "$f" "/root/dd32-backup/lumi-$f.before" && echo "$f unchanged" || echo "$f differs"; done
  bash install.sh --no-model
  docker cp mcp-store:/usr/local/bin/mcp-store - | grep -ac "the Store gives only LinuxServer's desktop apps"
else echo "Lumi's source NOT put back: nothing else ran"; fi
```
- It prints `Lumi's source put back` first. `NOT put back` means nothing else ran: send me what it printed.
- The loop prints `lumi.yaml unchanged` and `compose.yaml unchanged`: install.sh leaves `lumi.yaml` alone and writes `compose.yaml` from the source, the same file in both releases. `.env` may print either: install.sh deletes and re-adds three of its lines (`STORE_PROPOSE_UID`, `STORE_PROPOSE_GID` and `COMPOSE_PROFILES`) at every run, so a difference there can be its own. R1 copies none of them back (install.sh writes `compose.yaml` again from the old source): tell me the name of any that differs, never its contents.
- install.sh rebuilds the old image from the old source and starts it, with mcp-store, the bot and the rest.
- The last line prints `0`.

If that build fails, put back the image that was live, and recreate Lumi's containers as install.sh would (Ollama left alone, so it keeps its model). This leaves the `lumi-gate` step 5 installed in `/usr/local/sbin`, which #78 didn't change:
```
cd /opt/mediastack/lumi && docker tag lumi:before-dd32 lumi:local && docker compose up -d --force-recreate lumi mcp-seerr mcp-ops $(docker compose config --services | grep -E '^mcp-(accounts|github|merge|review|arr|sab|store)$')
```

A Store card for a desktop that's up then can't be pressed into a draft: the old mcp-store binds it differently and leaves it as it is.

**R2. Any op left unfinished, then the waiting desktop drafts,** with this deploy's engine still live. First check that no op is running or waiting to be put back:
```
grep -lE '"state": "(running|rollback_failed)"' /var/lib/aurora-store/journal/*/op.json 2>/dev/null | wc -l
```
- `0`: go on.
- Anything else: run `aurora-store recover` first, because an older engine can't finish or put back an op a newer one started, then check again.
- Still above `0`: stop, and send me the count.

Then list the waiting desktop drafts:
```
aurora-store drafts | awk '$3 == "waiting" {print $1}' | while read -r id; do
  grep -q '"desktop": true' "/var/lib/aurora-store/drafts/$id.json" && echo "$id"
done
```
It prints the waiting desktop drafts' ids, or nothing. Discard each with `aurora-store discard <id> -y`.

An installed desktop draft stays. An older engine can undo it from its record, and its route file stays as written, with its origin check and frame rule. Its panel then shows the generic draft review, without the desktop lines. A waiting draft that isn't a desktop stays waiting: an older engine installs it without the origin check and frame rule, as before this deploy.

**R3. The programs.** Run R2's op check once more: it prints `0` (else stop, and send me the count). Then:
```
systemctl stop aurora-store-page.socket aurora-store-page aurora-store
for f in aurora-store aurora-store-page; do
  cp -p /usr/local/sbin/$f.bak-dd32 /usr/local/sbin/$f.new && mv -f /usr/local/sbin/$f.new /usr/local/sbin/$f
  cmp -s /usr/local/sbin/$f /usr/local/sbin/$f.bak-dd32 && echo "$f put back" || echo "$f NOT put back"
done
cd /opt/mediastack/store && [ -d /root/dd32-backup/src.before ] && rm -rf src && cp -a /root/dd32-backup/src.before src && cp -p /root/dd32-backup/install.sh.before install.sh && echo "the Store's source put back" || echo "the Store's source NOT put back"
systemctl reset-failed aurora-store aurora-store-page.service aurora-store-page.socket 2>/dev/null
systemctl start aurora-store
SECONDS=0; while [ "$SECONDS" -lt 60 ] && ! aurora-store list >/dev/null 2>&1; do sleep 1; done
systemctl start aurora-store-page.socket aurora-store-page.service
systemctl is-active aurora-store aurora-store-page.socket aurora-store-page.service
sha256sum -c /root/dd32-backup/programs.sha256
grep -ac 'X-Frame-Options' /usr/local/sbin/aurora-store
curl -q -s -o /dev/null -m 10 -w '%{http_code}\n' --unix-socket /var/lib/aurora-store-page/sock/page.sock http://store.aurorapro.app/
```

It prints:
- `aurora-store put back` and `aurora-store-page put back`;
- `the Store's source put back`;
- `active` three times;
- `OK` for both programs;
- `0`;
- `403`: the page answers, and refuses a request with no name.

**What stays behind the older engine:**
- **Installed drafts' routes** keep the origin check and frame rule (their files stay as written).
- **Ops this deploy's engine wrote** are in the format the old engine writes (the journal didn't change), and drafts' new fields are ignored by it (R2 has discarded the waiting desktop ones).
- **The update check's state:** its `aurora-store/candidate:*` images and `/var/lib/aurora-store/updates.json`. The older engine neither reads nor removes them, and has no check. To remove them:
  - each candidate as step 9 does;
  - then `rm -f /var/lib/aurora-store/updates.json`;
  - then `rmdir /var/lib/aurora-store/updates 2>/dev/null`, the check's scratch folder, which is empty between checks.
