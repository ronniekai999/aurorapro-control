# Store drafts, Phase 1 on the server (step 1.8)

These steps deploy Store drafts' Phase 1 (`plans/archive/store-drafts.md`, steps 1.1 to 1.7) on
the media server, check the proposer's socket, and try a draft on the Store page from proposal
to undo.

**Done (Dec 2; 1.8a the same day).** The backups these steps keep (`*.bak-d18`, `*.bak-d18a`,
`/root/d18-backup` and 1.8's `stack.bak.<date>`) were removed on Dec 4, at step 7 of Store
drafts 2.7's runbook (Lumi's README), once Phase 2 was live. So the rollbacks below (8.8 and R) can't run now: they read those
copies. The steps stay as the record of what was run.

**What changes on the server**
- The engine and the page (`/usr/local/sbin/aurora-store`, `aurora-store-page`), built from
  merged `main`. They keep drafts, review, install and undo them, and open the proposer's socket.
- `stack` (`/opt/mediastack/stack`, new sha256 `0d240f31…`), which `install.sh` backs up first.
- A system user and group, `aurora-store-propose`, in its own group alone. Nobody uses it until
  Lumi's mcp-store (Phase 2).
- `/etc/tmpfiles.d/aurora-store-propose.conf`, which makes `/run/aurora-store-propose` (750
  root:aurora-store-propose) at every boot. The engine makes its socket there.
- What the FreshRSS try (steps 4 and 5) leaves: its drafts' files and ops in the engine's
  state, its settings folder (`APPDATA/freshrss`) and `apps/freshrss/.env`, its image, and
  Caddy's certificate for its address. Its container, route and record go with its undo.

**What doesn't change:** the unit files (unchanged since S2.1), the page's route (`store.caddy`),
the dashboard's Store tile, the compose files, the Caddyfile, `setup.sh`, and every app's
container. Step 3 checks the unit files, the route and the tile from `install.sh`'s own lines.

**What restarts:** the engine and the page, each for a few seconds, at step 3, and the engine
again at step 4.5. The engine's restart waits for a running install or undo to finish, and
step 0 checks that none is running. Caddy reloads (gracefully) when FreshRSS's route goes in
and out at steps 5.2 and 5.4, as for any app.

Run everything as root on the server, in bash (the steps use `SECONDS`, `read -s` and
`<(…)`). Steps 4 and 5 use the shell variables and functions step 4.3 sets, so run them in one
shell (in a new one, run 4.3's block down to `waiting_off` again). Every
command prints names, modes, states and counts only: no secret, no Tinyauth name. If any check
doesn't match, stop there and send me what it printed. Every step can be run again: a second
try keeps the first try's backups and records. On a second try:
- `install.sh` (step 3) prints `group aurora-store-propose`, `user aurora-store-propose` and
  `/opt/mediastack/stack unchanged` in place of the "made" and "updated" lines;
- the drafts counted in steps 4 and 5 include the first try's;
- undo FreshRSS first if the first try left it installed (steps 4 and 5 can't propose it
  while it's installed or being installed).

## 0. Before

1. **A folder for this deploy's backups, and when it started** (step 5.5 reads its logs from
   then):
   ```
   install -d -m 0700 /root/d18-backup
   [ -e /root/d18-backup/started ] || date '+%F %T' > /root/d18-backup/started
   [ -e /root/d18-backup/programs.sha256 ] || sha256sum /usr/local/sbin/aurora-store /usr/local/sbin/aurora-store-page > /root/d18-backup/programs.sha256
   ```
   The last line records the live programs' sha256 (kept from the first try), which step 2
   and the rollback check their backups against.
2. **Is S3.4's engine live?** S3.4 is the Speedtest admin check, PR #18. It's in `main`, so
   this deploy carries it if it isn't live yet. The answer is kept from the first try (on a
   second try, the engine may be this deploy's already):
   ```
   [ -e /root/d18-backup/s34 ] || grep -ac admin_confirmed /usr/local/sbin/aurora-store > /root/d18-backup/s34
   cat /root/d18-backup/s34
   ```
   - `1` or more: S3.4's engine is live. Skip step 6.3.
   - `0`: S3.4 isn't deployed. This deploy brings it, and step 6.3 is S3.4's own check.
3. **No operation is running or waiting to be put back.** This reads the journal itself, so it
   answers whether the engine is up or not (an op cut off by a stop is still `running` there):
   ```
   grep -lE '"state": "(running|rollback_failed)"' /var/lib/aurora-store/journal/*/op.json 2>/dev/null | wc -l
   ```
   It must print `0`. If not, finish or put that one back first (`aurora-store recover`).
4. **The live `stack` is S3.3's:**
   ```
   sha256sum /opt/mediastack/stack | cut -c1-16
   ```
   It prints `b44351e56d85e8e9`, or on a second try after `install.sh` updated it,
   `0d240f3177d3b8ca` (this deploy's). Anything else: stop and tell me (`install.sh` would
   refuse a `stack` it doesn't know anyway).
5. **The proposer's user doesn't exist yet:**
   ```
   getent passwd aurora-store-propose | wc -l; getent group aurora-store-propose | wc -l
   ```
   It prints `0` and `0`. (If it prints `1`s, an earlier try made them. `install.sh` keeps them if
   they're right and stops if they aren't.)

## 1. The source

The tarball is `aurorapro-control-src-d18.tar.gz`, built from `main` once this runbook's PR is
merged, with `git archive --prefix=aurorapro-control/`: everything is in one top folder,
`aurorapro-control/`. I send its fingerprint (the first 16 hex of its sha256) with it.
```
sha256sum /root/aurorapro-control-src-d18.tar.gz | cut -c1-16
tar -tzf /root/aurorapro-control-src-d18.tar.gz | cut -d/ -f1 | sort -u
```
It prints the fingerprint I sent, then `aurorapro-control`. Unpack it beside the old source and
check it there, before anything moves:
```
cd /opt/mediastack/store
rm -rf src.new && mkdir src.new && tar -xzf /root/aurorapro-control-src-d18.tar.gz -C src.new --strip-components=1
sha256sum src.new/server/stack | cut -c1-16
grep -c 0d240f3177d3b8ca src.new/deploy/stack.known.sha256
```
It prints `0d240f3177d3b8ca`, then `1`. Then put the old source and `install.sh` aside (once:
a second try keeps the first try's copies, which are the ones from before this deploy), and the
new source in place:
```
cd /opt/mediastack/store
[ -e /root/d18-backup/install.sh.before ] || cp -p install.sh /root/d18-backup/install.sh.before
if [ -e /root/d18-backup/src.before ]; then rm -rf src; else mv src /root/d18-backup/src.before; fi
mv src.new src
grep -c aurora-store-propose /root/d18-backup/install.sh.before
```
It prints `0`: the copy kept is the old `install.sh`, from before the proposer.

## 2. Backups and the "before" record

Back up both programs and `stack`, so a rollback can put them back. A backup that's there
already (from an earlier try of these steps) is kept as it is: it holds the programs from
before that try.
```
for f in /usr/local/sbin/aurora-store /usr/local/sbin/aurora-store-page; do
  if [ -e "$f.bak-d18" ]; then echo "$f.bak-d18 kept from before"
  else cp -p "$f" "$f.bak-d18" && cmp -s "$f" "$f.bak-d18" && echo "$f backed up"; fi
done
[ -e /root/d18-backup/stack.before ] || cp -p /opt/mediastack/stack /root/d18-backup/stack.before
awk '{print $1 "  " $2 ".bak-d18"}' /root/d18-backup/programs.sha256 | sha256sum -c
sha256sum /root/d18-backup/stack.before | cut -c1-16
```
It prints `… backed up` for both (or `kept from before`), then
`/usr/local/sbin/aurora-store.bak-d18: OK` and `/usr/local/sbin/aurora-store-page.bak-d18: OK`
(the backups are the programs that were live at step 0), then `b44351e56d85e8e9`.

Then record what the hand-made apps' reviews and the catalog say now, once (a second try keeps
the first try's). Step 6 compares them. The files stay root's (umask 077). A review changes
nothing: it renders the files in a scratch folder and runs its checks. Its "Not installed yet"
check fails (they're installed), so each review ends `a check failed, so it can't be installed
as it is` and exits non-zero; that's expected.
```
(umask 077
 [ -e /root/d18-backup/list.before ] || {
   for app in bazarr speedtest-tracker dozzle; do
     aurora-store review "$app" > /root/d18-backup/review-$app.before 2>&1
   done
   aurora-store list > /root/d18-backup/list.before
 }
 grep -c '^Checks:' /root/d18-backup/review-*.before
 awk '$2 == "on"' /root/d18-backup/list.before | wc -l)
```
It prints `…/review-bazarr.before:1` and the same for the other two (each is a whole review,
not an error), then `3`. If a review prints `:0` or the count isn't `3` (the engine was busy or
didn't answer when they were recorded), delete `/root/d18-backup/review-*.before` and
`list.before` and run this again. Do that before step 3 only: after it, they'd record this
deploy's engine.

## 3. Install

```
cd /opt/mediastack/store && cp src/deploy/install.sh . && bash install.sh
```
It asks nothing: the page's settings are kept. Among its lines, check for:
- `== the proposer's user and group`, then:
  - `made group aurora-store-propose`
  - `made user aurora-store-propose`
  - `aurora-store-propose is in its own group only, and alone in it`
  - `/run/aurora-store-propose (750 root:aurora-store-propose, from /etc/tmpfiles.d/aurora-store-propose.conf)`
- `/etc/systemd/system/aurora-store.service unchanged`
- `aurora-store is running` and `the engine's socket is 660 root:aurora-store`
- `/etc/systemd/system/aurora-store-page.service unchanged` and
  `/etc/systemd/system/aurora-store-page.socket unchanged`
- `aurora-store-page is running`, `no name: 403`, `an allowed name: 200, with the catalog from the engine`
- `/opt/mediastack/caddy-apps/store.caddy unchanged`
- `backed up the old one to /opt/mediastack/stack.bak.<date>` and `updated /opt/mediastack/stack`
- a line ending `the Store tile unchanged`
- under `== the catalog`, the three apps, `on`
- under `== the proposer's socket`:
  - `the proposer's socket is 660 root:aurora-store-propose`
  - `the proposer's socket answers the proposer only`
- `Done.`

**If it stops** (a `FAIL` line), don't go on. What to do depends on where it stopped:
- **Before `== the engine`:** nothing is replaced but the source and `install.sh` (step 1).
  The proposer's user, group and tmpfiles entry may be made already; they're harmless. Send me
  the `FAIL` line. Whether we try again or stop, section R's step 4 puts the old source and
  `install.sh` back.
- **Under `== the proposer's socket`, at the very end:** everything else is installed and
  working. Nothing uses that socket until Phase 2. Run
  `journalctl -u aurora-store -n 50 -o cat --no-pager | grep -i propose` (those lines hold
  names, a uid, a path and a system error only) and send me what it prints with the `FAIL`
  line.
- **Anywhere else:** roll back (section R), then send me the `FAIL` line.

## 4. The proposer's socket

1. **Modes:**
   ```
   stat -c '%a %U:%G %F' /run/aurora-store-propose /run/aurora-store-propose/propose.sock
   ```
   It prints `750 root:aurora-store-propose directory` and `660 root:aurora-store-propose socket`.
2. **The user:**
   ```
   id -nG aurora-store-propose; id -u aurora-store-propose
   getent group aurora-store-propose | cut -d: -f4 | wc -c
   ```
   It prints `aurora-store-propose`, a number under 1000, and `1` (no members: the line is
   empty).
3. **From a throwaway container**, as Lumi's mcp-store will run: the proposer's uid and gid,
   only the socket's folder mounted (read-only), and no network. The image is the one Bazarr
   runs already, for its `curl`, so nothing is pulled.
   ```
   P="$(id -u aurora-store-propose):$(id -g aurora-store-propose)"
   G="$(id -g aurora-store-propose)"
   IMG="$(docker inspect --type container -f '{{.Image}}' bazarr)"
   # --mount (not -v): it fails rather than make the folder if it's missing.
   # Named psock: in a shell without it, "command not found" says so, where
   # "probe" ran another program the server has (the deploy, Dec 2).
   psock() { local user="$1"; shift
     docker run --rm --network none --user "$user" --entrypoint curl \
       --mount type=bind,src=/run/aurora-store-propose,dst=/run/aurora-store-propose,readonly "$IMG" \
       -q -s --max-time 10 --unix-socket /run/aurora-store-propose/propose.sock "$@"; }
   DRAFT='{"image":"freshrss","summary":"freshrss is a free, self-hostable aggregator for rss feeds.","category":"RSS","version":"1.30.4-ls331","built":"2026-11-15","port":80,"volumes":["/config"],"left_out":[]}'
   # Lists FreshRSS's waiting drafts, and discards them (root's): an app has
   # one waiting draft at most, so a try that left one would stop the next.
   waiting() { aurora-store drafts | awk '$2 == "freshrss" && $3 == "waiting" {print $1}'; }
   waiting_off() { for id in $(waiting); do aurora-store discard "$id" -y; done; }
   type psock waiting_off | grep -c 'is a function'
   psock "$P" -o /dev/null -w '%{http_code}\n' http://store/v1/catalog
   psock "$P" -o /dev/null -w '%{http_code}\n' -X POST -H 'Content-Type: application/json' -d '{}' http://store/v1/install
   psock "65532:$G" -o /dev/null -w '%{http_code}\n' http://store/v1/catalog
   psock "$P" -o /dev/null -w '%{http_code}\n' http://store/v1/installed
   psock "$P" -o /dev/null -w '%{http_code}\n' http://store/v1/drafts
   ```
   It prints `2` (both functions are this shell's), then:
   - `200`: the proposer reads the catalog.
   - `403`: an install isn't a route the proposer's socket answers.
   - `403`: uid 65532 gets past the folder and the socket's mode with the proposer's group, and
     the engine's uid check refuses it.
   - `200` and `200`: the proposer's other two reads, what's installed and the drafts.
4. **The proposer proposes FreshRSS's draft, and root discards it:**
   ```
   waiting_off
   psock "$P" -w '%{http_code}\n' -H 'Content-Type: application/json' -d "$DRAFT" http://store/v1/propose
   aurora-store drafts | grep -c 'freshrss .*waiting .*(lumi)'
   waiting_off
   aurora-store drafts | grep -c discarded
   ```
   It prints:
   - `{"id":"<draft id>"}` and `200` (on two lines);
   - `1`: the draft waits, recorded as Lumi's (the proposer's socket records every draft so);
   - `Discarded.`;
   - `1`.
5. **After a restart.** None of this may depend on the engine having just been installed. The
   engine opens the proposer's socket once it has put back anything left over and checked
   Tinyauth, so wait until the proposer gets its answer (at most a minute):
   ```
   systemctl restart aurora-store
   SECONDS=0; ok=no
   while [ "$SECONDS" -lt 60 ]; do
     [ "$(psock "$P" -o /dev/null -w '%{http_code}' http://store/v1/catalog 2>/dev/null)" = 200 ] && { ok=yes; break; }
     sleep 1
   done; echo "answered: $ok, after $SECONDS s"
   stat -c '%a %U:%G %F' /run/aurora-store-propose /run/aurora-store-propose/propose.sock
   psock "$P" -o /dev/null -w '%{http_code}\n' http://store/v1/catalog
   psock "$P" -o /dev/null -w '%{http_code}\n' -X POST -H 'Content-Type: application/json' -d '{}' http://store/v1/install
   psock "65532:$G" -o /dev/null -w '%{http_code}\n' http://store/v1/catalog
   ```
   It prints `answered: yes, after <n> s`, then the same as 4.1 and 4.3: the two modes, then
   `200`, `403`, `403`. Then the proposal and its discard again, as in 4.4:
   ```
   waiting_off
   psock "$P" -w '%{http_code}\n' -H 'Content-Type: application/json' -d "$DRAFT" http://store/v1/propose
   aurora-store drafts | grep -c 'freshrss .*waiting .*(lumi)'
   waiting_off
   aurora-store drafts | grep -c discarded
   ```
   It prints `{"id":"<a new draft id>"}` and `200`, `1`, `Discarded.`, then `2`.

## 5. A draft on the Store page, from proposal to undo

1. **Propose it as root:**
   ```
   (umask 077; printf '%s\n' "$DRAFT" > /root/d18-backup/freshrss-draft.json)
   waiting_off
   aurora-store propose /root/d18-backup/freshrss-draft.json
   ```
   It prints `Kept as draft <id>. Review and install it on the Store page.`
2. **On the Store page** (`https://store.aurorapro.app`):
   - The catalog has a Drafts section with one card: `freshrss`, "Proposed from the command
     line".
   - Open it. Its page shows the proposer's words in their own box, and "Its own login: not
     known". The library switch is greyed out ("It mounts no library or downloads folder").
   - Leave the stack network off, and press Review. The review shows:
     - "Every check passed";
     - the image `lscr.io/linuxserver/freshrss:latest`;
     - "Not joined" for the stack's network;
     - the compose file, with `127.0.0.1:9100:80` (or the next free port in 9100 to 9199).
   - Press Install freshrss. The op's page shows its steps live, then "freshrss is running"
     and "Nobody has written a Store entry for it…".
3. **On the server, while it's installed:**
   ```
   aurora-store list | grep -c '^freshrss .*Installed from a draft'
   stack list | grep -c '^freshrss '
   docker ps --filter name='^freshrss$' --format '{{.Names}} {{.Ports}}'
   docker inspect -f '{{range $k, $v := .NetworkSettings.Networks}}{{$k}} {{end}}' freshrss
   grep -c '"draft"' /opt/mediastack/apps/freshrss/store.json
   curl -q -s -o /dev/null -D /root/d18-backup/freshrss.headers -w '%{http_code}\n' \
     --resolve freshrss.aurorapro.app:443:127.0.0.1 https://freshrss.aurorapro.app/
   grep -ciE '^x-tinyauth-location:|^location: [^ ]*/login' /root/d18-backup/freshrss.headers
   curl -q -s --resolve store.aurorapro.app:443:127.0.0.1 https://store.aurorapro.app/api/summary; echo
   ```
   (Both curls go to Caddy on this server, as the engine's own address check does, not out
   through the router.)
   It prints:
   - `1`, then `1`;
   - `freshrss 127.0.0.1:9100->80/tcp` (its port as the review said);
   - `freshrss_default`: its own network only, not `mediastack_default`;
   - `1`;
   - `401` (or a 3xx), then `1`: Tinyauth's answer, with its own header (or its login
     redirect);
   - `{"installed":4,"catalog":3}`. The page keeps these counts (or a failure to read them,
     `{"error":…}`) for 30 s, so if it still shows 3 or an error, run it again after 30 s.

   On the page, the Installed tab lists freshrss "· from a draft", with its page and Undo. The
   Activity tab has "Install freshrss, from a draft", from the Store page.
4. **Undo it on the page.** On freshrss's page, Undo install asks first (What goes, What stays),
   then the op's page ends with "freshrss is removed" and "This draft can't be installed again".
   On the server:
   ```
   docker ps -a --filter name='^freshrss$' -q | wc -l
   ls /opt/mediastack/caddy-apps/freshrss.caddy 2>/dev/null | wc -l
   aurora-store drafts | grep freshrss | grep -c undone
   aurora-store activity | head -2
   curl -q -s --resolve store.aurorapro.app:443:127.0.0.1 https://store.aurorapro.app/api/summary; echo
   ```
   It prints:
   - `0`: no container;
   - `0`: no route;
   - `1`;
   - the undo (`remove`) and the install (`install`), newest first, both `done` and `Store page`;
   - `{"installed":3,"catalog":3}` (again after 30 s if it still shows 4 or an error).

   Its settings folder (`APPDATA/freshrss`), `apps/freshrss/.env` and the pulled FreshRSS image
   stay, as for every app. Removing them is your call: they're only this test's.
5. **Discard on the page, and the name stays out of the logs:**
   ```
   waiting_off
   aurora-store propose /root/d18-backup/freshrss-draft.json
   ```
   - On the page, open the new draft and press Discard the draft. It lands on its page, saying
     "This draft was discarded".
   - Then on the server, type your Tinyauth name at the prompt. It isn't shown, and it reaches
     `grep` through a pipe, never on a command line. The drafts are searched for it as a
     recorded name (`"name": "…"`), and the logs as their messages alone (`-o cat`: no host
     or unit name that could hold it).
   ```
   aurora-store drafts | grep -c discarded
   read -rsp 'Tinyauth name (not shown): ' NAME; echo
   grep -cHF -f <(printf '"name": "%s"\n' "$NAME") /var/lib/aurora-store/drafts/*.json | awk -F: '{n+=$NF} END {print n}'
   journalctl -u aurora-store -u aurora-store-page --since "$(cat /root/d18-backup/started)" -o cat --no-pager > /root/d18-backup/journal.d18
   grep -c 'draft discarded' /root/d18-backup/journal.d18
   grep -cF -f <(printf '%s\n' "$NAME") /root/d18-backup/journal.d18
   unset NAME
   ```
   It prints:
   - `3`: the drafts from 4.4 and 4.5, and this one;
   - `1`: the name is in this draft's file alone (`discarded_by`, root's 0600);
   - `1` or more: the page's own line for this discard, so the logs since the deploy began are
     the ones read;
   - `0`: none of those log lines has the name.

## 6. The hand-made apps are as they were

1. **The catalog:**
   ```
   aurora-store list 2>&1 | cmp -s - /root/d18-backup/list.before && echo "list same" || echo "list DIFFERS"
   ```
   It prints `list same`: the same three, `on`, and no installed draft.
2. **Their reviews:**
   ```
   for app in bazarr speedtest-tracker dozzle; do
     aurora-store review "$app" 2>&1 | cmp -s - /root/d18-backup/review-$app.before && echo "$app same" || echo "$app DIFFERS"
   done
   ```
   It prints `bazarr same` and `dozzle same`.
   - Speedtest Tracker prints `same` if step 0.2 printed `1` or more (`cat /root/d18-backup/s34`).
   - If 0.2 printed `0`, it prints `DIFFERS`. That's S3.4's change: its review now asks for its
     first admin's password again. These show that, and that nothing else differs (the first
     admin's line, the note on why it's asked again, and the password's own file are the
     lines S3.4 changes):
     ```
     grep -c 'its password typed at install' /root/d18-backup/review-speedtest-tracker.before
     aurora-store review speedtest-tracker 2>&1 | grep -c 'its password typed at install'
     skip='First admin|admin_password|already holds a database the Store'
     diff <(grep -vE "$skip" /root/d18-backup/review-speedtest-tracker.before) \
          <(aurora-store review speedtest-tracker 2>&1 | grep -vE "$skip") >/dev/null && echo "the rest same"
     ```
     They print `0`, `1`, then `the rest same`. Its next reinstall asks for the password, and
     keeps the admin it has.
   - Any other difference: stop, and look at it with
     `diff /root/d18-backup/review-<app>.before <(aurora-store review <app> 2>&1)` on the
     server. It can quote the stack's settings, so don't paste it in a chat: tell me which lines
     differ, by their first words.
3. **S3.4's own check** (only if step 0.2 printed `0`). The command the new engine runs in
   Speedtest Tracker's container after a first start: whether a migration is still to run. It
   changes nothing.
   ```
   docker exec speedtest-tracker /usr/bin/with-contenv s6-setuidgid abc php /app/www/artisan \
     migrate:status --pending=1 --no-ansi >/dev/null 2>&1; echo $?
   ```
   It prints `0`: no migration is pending.

## 7. Afterwards

- Send me what each step printed. I'll record the deploy in the plan and on the ClickUp
  ticket.
- Keep the backups (`/usr/local/sbin/*.bak-d18` and, after section 8, `*.bak-d18a`;
  `/root/d18-backup`; and `stack.bak.<date>`) until Phase 2 is deployed (step 2.7). Then they
  can go. (`.bak-d18`: "drafts 1.8", where earlier deploys used `.bak-s<step>`.) They went on
  Dec 4.

## 8. Step 1.8a: a slow first start is waited for

At 1.8's deploy (Dec 2), FreshRSS's install was put back: its first start took about four minutes
on this server, and the engine waited three. (LinuxServer's start-up hands every file of the
image's app to its user, which copies each into the container's own layer, and the disk was
already busy.) Steps 5.2 to 5.5 were done with LinuxServer's nginx instead, and FreshRSS's
draft was kept waiting for this section. Step 1.8a's engine gives every app up to 10 minutes to
answer, and lets it go at once when its container has stopped or has restarted three times
(plan D18). The op's log says so while it waits. A stop of the engine (`systemctl stop` or
`restart`, a reboot) now ends any wait at once and cuts an image's pull short, and the op puts
itself back rather than holding the stop; a step already under way (a container's start, or
S3.4's admin check, up to 2 minutes) still finishes first. No new op starts once it's stopping.

This deploys 1.8a's programs over 1.8's, then installs and undoes FreshRSS's waiting draft on
the page. It changes only the two programs: `stack`, the units, the route, the tile and the
proposer's user are 1.8's, and `install.sh` says so. Run it as root, in bash, like the steps
above. Every part can be run again.

1. **Before:**
   ```
   grep -lE '"state": "(running|rollback_failed)"' /var/lib/aurora-store/journal/*/op.json 2>/dev/null | wc -l
   sha256sum /opt/mediastack/stack | cut -c1-16
   grep -ac 'a first start can take several minutes' /usr/local/sbin/aurora-store
   aurora-store drafts | awk '$2 == "freshrss" && $3 == "waiting"' | wc -l
   if [ ! -e /root/d18-backup/programs-d18a.sha256 ] && [ "$(grep -ac 'a first start can take several minutes' /usr/local/sbin/aurora-store)" = 0 ]; then
     t="$(mktemp /root/d18-backup/.programs-d18a.XXXXXX)" &&
       sha256sum /usr/local/sbin/aurora-store /usr/local/sbin/aurora-store-page > "$t" &&
       mv "$t" /root/d18-backup/programs-d18a.sha256
   fi
   wc -l < /root/d18-backup/programs-d18a.sha256
   ```
   It prints:
   - `0`: no op is running or waiting to be put back;
   - `0d240f3177d3b8ca`: 1.8's `stack`;
   - `0`: 1.8's engine (on a second try, after 8.4, `1` or more);
   - `1`: FreshRSS's draft still waits. `0` means it expired (Dec 9) or was discarded, and 8.6
     proposes it again; or, on a second try, that FreshRSS is still installed from the first,
     and then undo it first (8.7);
   - `2`: the record of 1.8's two programs, as they are now, which 8.3 checks the backups
     against and 8.8 a rollback. It's written once, and only while 1.8's engine is the live
     one (a second try keeps the first's).
2. **The source.** The tarball is `aurorapro-control-src-d18a.tar.gz`, built from `main` once
   1.8a is merged, as in step 1. I send its fingerprint with it.
   ```
   sha256sum /root/aurorapro-control-src-d18a.tar.gz | cut -c1-16
   tar -tzf /root/aurorapro-control-src-d18a.tar.gz | cut -d/ -f1 | sort -u
   cd /opt/mediastack/store
   rm -rf src.new && mkdir src.new && tar -xzf /root/aurorapro-control-src-d18a.tar.gz -C src.new --strip-components=1
   grep -c 'a first start can take several minutes' src.new/store/engine/install.go
   old=src; [ -e /root/d18-backup/src.before-d18a ] && old=/root/d18-backup/src.before-d18a
   diff -rq "$old/deploy" src.new/deploy >/dev/null && cmp -s "$old/server/stack" src.new/server/stack && echo "deploy files and stack same"
   ```
   It prints the fingerprint I sent, `aurorapro-control`, `1`, then `deploy files and stack same`:
   `install.sh`, the units, the route, the tmpfiles entry and `stack` are 1.8's, so only the
   programs change. (On a second try it compares with 1.8's source, kept aside.) Only
   then put 1.8's source aside (once: a second try keeps the first's, which is 1.8's) and the
   new one in place:
   ```
   cd /opt/mediastack/store
   [ -d src.new ] || { echo "no src.new: run the block above first"; false; } &&
   if [ -e /root/d18-backup/src.before-d18a ]; then rm -rf src; else mv src /root/d18-backup/src.before-d18a; fi &&
   mv src.new src
   grep -c 'a first start can take several minutes' src/store/engine/install.go
   ```
   It prints `1`.
3. **Back up 1.8's programs**, as step 2 did (a backup that's there already is kept):
   ```
   for f in /usr/local/sbin/aurora-store /usr/local/sbin/aurora-store-page; do
     if [ -e "$f.bak-d18a" ]; then echo "$f.bak-d18a kept from before"
     else cp -p "$f" "$f.bak-d18a.new" && cmp -s "$f" "$f.bak-d18a.new" && mv "$f.bak-d18a.new" "$f.bak-d18a" && echo "$f backed up"; fi
   done
   awk '{print $1 "  " $2 ".bak-d18a"}' /root/d18-backup/programs-d18a.sha256 | sha256sum -c
   grep -ac 'a first start can take several minutes' /usr/local/sbin/aurora-store.bak-d18a
   ```
   It prints `… backed up` for both (or `kept from before`), `OK` for both (the copies match
   8.1's record of the live programs), then `0`: they are 1.8's engine and page. A copy is
   named `.bak-d18a` only once it's whole.
4. **Install:**
   ```
   cd /opt/mediastack/store && cp src/deploy/install.sh . && bash install.sh
   grep -ac 'a first start can take several minutes' /usr/local/sbin/aurora-store
   ```
   `install.sh` prints what step 3 listed, but `group aurora-store-propose` and
   `user aurora-store-propose` in place of the "made" lines and `/opt/mediastack/stack unchanged`
   in place of the backup and "updated" lines, and ends `Done.` The last line prints `1` or more:
   1.8a's engine is live. On a `FAIL` line, stop and send it to me; under `== the engine` or
   later, roll back first (8.8).
5. **The proposer's socket, still.** In this shell, run step 4.3's block down to the
   `type psock waiting_off` line first if it isn't defined here (that line prints `2` when it is):
   ```
   psock "$P" -o /dev/null -w '%{http_code}\n' http://store/v1/catalog
   psock "$P" -o /dev/null -w '%{http_code}\n' -X POST -H 'Content-Type: application/json' -d '{}' http://store/v1/install
   psock "65532:$G" -o /dev/null -w '%{http_code}\n' http://store/v1/catalog
   ```
   It prints `200`, `403`, `403`.
6. **FreshRSS on the page.** If 8.1 printed `0` for its draft (and FreshRSS isn't installed),
   propose it again first, from the file step 5.1 wrote, once it shows it's FreshRSS's:
   ```
   if grep -q '"image":"freshrss"' /root/d18-backup/freshrss-draft.json; then
     aurora-store propose /root/d18-backup/freshrss-draft.json
   else
     echo "not FreshRSS's draft: stop and tell me"
   fi
   ```
   It prints `Kept as draft <id>. …`. Then on the Store page, as in step 5.2: open
   freshrss's draft, leave the stack network off, press Review, then Install freshrss. While it
   waits, the op's log says
   `→ waiting for freshrss to answer on 127.0.0.1:9100/ (a first start can take several minutes; the Store waits up to 10 minutes)`
   (with the port the review showed). It answers about four minutes later (longer when the disk
   is busier), and the op's page ends with "freshrss is running". Then run step 5.3's block: it
   prints what 5.3 says.
7. **Undo it on the page,** as in step 5.4, and run 5.4's block: it prints what 5.4 says (the
   activity's two newest lines are FreshRSS's undo and install; on a second try of this section,
   its `undone` count is `2`). Then step 6's two checks: they
   print what step 6 says (`list same`, and Speedtest Tracker as step 0.2's answer says).
8. **Rollback to 1.8's programs** (only if a step above says to; it can't run since Dec 4, when
   its copies were removed). Section R goes back further,
   to before 1.8, and worked after this while its copies were kept. Undo freshrss first if it's installed (on the page,
   or `stack undo freshrss`), and check that 8.1's first line prints `0`. Then:
   ```
   systemctl stop aurora-store-page.socket aurora-store-page aurora-store
   for f in aurora-store aurora-store-page; do
     cp -p /usr/local/sbin/$f.bak-d18a /usr/local/sbin/$f.new && mv -f /usr/local/sbin/$f.new /usr/local/sbin/$f
     cmp -s /usr/local/sbin/$f /usr/local/sbin/$f.bak-d18a && echo "$f put back" || echo "$f NOT put back"
   done
   cd /opt/mediastack/store && rm -rf src && cp -a /root/d18-backup/src.before-d18a src
   systemctl reset-failed aurora-store aurora-store-page.service aurora-store-page.socket 2>/dev/null
   systemctl start aurora-store
   SECONDS=0; while [ "$SECONDS" -lt 60 ] && ! aurora-store list >/dev/null 2>&1; do sleep 1; done
   systemctl start aurora-store-page.socket aurora-store-page.service
   systemctl is-active aurora-store aurora-store-page.socket aurora-store-page.service
   sha256sum -c /root/d18-backup/programs-d18a.sha256
   grep -ac 'a first start can take several minutes' /usr/local/sbin/aurora-store
   curl -q -s -o /dev/null -m 10 -w '%{http_code}\n' --unix-socket /var/lib/aurora-store-page/sock/page.sock http://store.aurorapro.app/
   ```
   It prints `aurora-store put back` and `aurora-store-page put back`, `active` three times,
   `OK` for both programs, `0`, then `403` (the page answers, and refuses a request with no
   name).

Keep `/usr/local/sbin/*.bak-d18a` with the other backups, until step 2.7. They went on Dec 4.

## R. Rollback

Use this only if a step above says to. (It can't run since Dec 4, when its copies were removed.)
It puts back the programs, `stack`, the source and
`install.sh` from before this deploy (S3.3's or S3.4's). It reads the records and the journal
from their files, so it works whether the engine answers or not.
Step 1, and step 2's `recover` if it's needed, use this deploy's engine, while it still runs.
1. **Undo every installed draft first,** on the page (Undo install) or with `stack undo <app>`.
   The older engine's catalog lacks them, so it couldn't undo them. Then discard any draft
   still waiting, so a later try of this deploy can propose FreshRSS again:
   ```
   grep -l '"draft"' /opt/mediastack/apps/*/store.json 2>/dev/null | wc -l
   for id in $(aurora-store drafts 2>/dev/null | awk '$3 == "waiting" {print $1}'); do aurora-store discard "$id" -y; done
   ```
   It must print `0`, and `Discarded.` for each draft still waiting. (If install.sh stopped
   before the engine answered, no draft was installed or proposed, and it prints only `0`.)
2. **Nothing running or waiting** (an older engine can't finish or put back an op a newer one
   started):
   ```
   grep -lE '"state": "(running|rollback_failed)"' /var/lib/aurora-store/journal/*/op.json 2>/dev/null | wc -l
   ```
   It must print `0`. If not, put it back with this deploy's engine first (`aurora-store
   recover`, again until this prints `0`), or send me the count.
3. **Put the programs back.** Stop the page's socket, the page and the engine, and copy each
   program back through a `.new` file and `mv`, so nothing running reads a half-written file:
   ```
   systemctl stop aurora-store-page.socket aurora-store-page aurora-store
   for f in aurora-store aurora-store-page; do
     cp -p /usr/local/sbin/$f.bak-d18 /usr/local/sbin/$f.new && mv -f /usr/local/sbin/$f.new /usr/local/sbin/$f
     cmp -s /usr/local/sbin/$f /usr/local/sbin/$f.bak-d18 && echo "$f put back" || echo "$f NOT put back"
   done
   ```
   It prints `aurora-store put back` and `aurora-store-page put back`.
4. **Put `stack` back**, from step 2's copy, and only if `install.sh` got as far as changing it.
   Then the source and `install.sh` from before, so a later `bash install.sh` doesn't put this
   deploy back in:
   ```
   if [ "$(sha256sum /opt/mediastack/stack | cut -c1-16)" != b44351e56d85e8e9 ]; then
     t="$(mktemp /opt/mediastack/.stack.new.XXXXXX)" && cat /root/d18-backup/stack.before > "$t" && chmod 0755 "$t" && mv -f "$t" /opt/mediastack/stack
   fi
   cd /opt/mediastack/store
   rm -rf /root/d18-backup/src.d18 && mv src /root/d18-backup/src.d18 && cp -a /root/d18-backup/src.before src
   cp -p /root/d18-backup/install.sh.before install.sh
   ```
   (The copies in `/root/d18-backup` stay, so this works a second time too.)
5. **Start the engine before the page.** A unit that failed again and again during the deploy
   may be held back by systemd's start limit, so clear that first:
   ```
   systemctl reset-failed aurora-store aurora-store-page.service aurora-store-page.socket 2>/dev/null
   systemctl start aurora-store
   SECONDS=0; while [ "$SECONDS" -lt 60 ] && ! aurora-store list >/dev/null 2>&1; do sleep 1; done
   systemctl start aurora-store-page.socket aurora-store-page.service
   ```
6. **Check.** The page is asked once with no name and once with yours, typed at the prompt and
   piped to curl as a header, as `install.sh` does (never on a command line):
   ```
   sha256sum -c /root/d18-backup/programs.sha256
   systemctl is-active aurora-store aurora-store-page.socket aurora-store-page.service
   stat -c '%a %U:%G' /run/aurora-store/store.sock
   curl -q -s -o /dev/null -m 10 -w '%{http_code}\n' --unix-socket /var/lib/aurora-store-page/sock/page.sock http://store.aurorapro.app/
   read -rsp 'Tinyauth name (not shown): ' NAME; echo
   printf 'Remote-User: %s\n' "$NAME" | curl -q -s -o /dev/null -m 20 -w '%{http_code}\n' -H @- \
     --unix-socket /var/lib/aurora-store-page/sock/page.sock http://store.aurorapro.app/
   unset NAME
   aurora-store list | cmp -s - /root/d18-backup/list.before && echo "list same" || echo "list DIFFERS"
   sha256sum /opt/mediastack/stack | cut -c1-16
   sha256sum /opt/mediastack/store/src/server/stack | cut -c1-16
   grep -c aurora-store-propose /opt/mediastack/store/install.sh
   ```
   It prints:
   - `/usr/local/sbin/aurora-store: OK` and `/usr/local/sbin/aurora-store-page: OK`: the
     programs that were live at step 0;
   - `active` three times;
   - `660 root:aurora-store`;
   - `403`: the page answers, refusing a request with no name;
   - `200`: with your name, the page shows the catalog it read from the old engine;
   - `list same`;
   - `b44351e56d85e8e9` twice (S3.3's `stack`, live and in the source);
   - `0`: the old `install.sh`.

What stays after a rollback, all harmless:
- The proposer's user and group, and the tmpfiles entry (with its empty folder in `/run`). The
  older engine doesn't open the proposer's socket.
- The drafts' files in `/var/lib/aurora-store/drafts`, which the older engine doesn't read.
