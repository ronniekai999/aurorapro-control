# Store drafts, Phase 1 on the server (step 1.8)

These steps deploy Store drafts' Phase 1 (`plans/pending/store-drafts.md`, steps 1.1 to 1.7) on
the media server, check the proposer's socket, and try a draft on the Store page from proposal
to undo.

**What changes on the server**
- The engine and the page (`/usr/local/sbin/aurora-store`, `aurora-store-page`), built from
  merged `main`. They keep drafts, review, install and undo them, and open the proposer's socket.
- `stack` (`/opt/mediastack/stack`, new sha256 `0d240f31…`), which `install.sh` backs up first.
- A system user and group, `aurora-store-propose`, in its own group alone. Nobody uses it until
  Lumi's mcp-store (Phase 2).
- `/etc/tmpfiles.d/aurora-store-propose.conf`, which makes `/run/aurora-store-propose` (750
  root:aurora-store-propose) at every boot. The engine makes its socket there.

**What doesn't change:** the unit files (unchanged since S2.3), the page's route (`store.caddy`),
the compose files, the Caddyfile, `setup.sh`, and every app's container.

**What restarts:** the engine and the page, each for a few seconds. The engine's restart waits
for a running install or undo to finish, and step 0 checks that none is running.

Run everything as root on the server. Every command prints names, modes, states and counts
only: no secret, no Tinyauth name. If any check doesn't match, stop there and send me what it
printed.

## 0. Before

1. **Is S3.4's engine live?** S3.4 is the Speedtest admin check, PR #18. It's in `main`, so
   this deploy carries it if it isn't live yet.
   ```
   grep -ac admin_confirmed /usr/local/sbin/aurora-store
   ```
   - `1` or more: S3.4's engine is live. Skip step 6.3.
   - `0`: S3.4 isn't deployed. This deploy brings it, and step 6.3 is S3.4's own check.

   Either way, note the number.
2. **No operation is running or waiting to be put back:**
   ```
   aurora-store activity | grep -cE ' (running|interrupted|rollback_failed) '
   ```
   It must print `0`. If not, finish or put that one back first (`aurora-store recover`).
3. **The proposer's user doesn't exist yet:**
   ```
   getent passwd aurora-store-propose | wc -l; getent group aurora-store-propose | wc -l
   ```
   It prints `0` and `0`. (If it prints `1`s, an earlier try made them. `install.sh` keeps them if
   they're right and stops if they aren't.)

## 1. The source

The tarball is `aurorapro-control-src-d18.tar.gz`, built from `main` once this runbook's PR is
merged. I send its fingerprint (the first 16 hex of its sha256) with it.
```
sha256sum /root/aurorapro-control-src-d18.tar.gz | cut -c1-16
```
It must print the fingerprint I sent. Then put the old source aside and unpack the new one:
```
install -d -m 0700 /root/d18-backup
cd /opt/mediastack/store
mv src /root/d18-backup/src.before
mkdir src && tar -xzf /root/aurorapro-control-src-d18.tar.gz -C src --strip-components=1
sha256sum src/server/stack | cut -c1-16
grep -c 0d240f3177d3b8ca src/deploy/stack.known.sha256
```
It prints `0d240f3177d3b8ca`, then `1`.

## 2. Backups and the "before" record

Back up both programs, so a rollback can put them back. `install.sh` backs up `stack` itself.
```
cp -p /usr/local/sbin/aurora-store /usr/local/sbin/aurora-store.bak-d18
cp -p /usr/local/sbin/aurora-store-page /usr/local/sbin/aurora-store-page.bak-d18
for f in aurora-store aurora-store-page; do
  cmp -s /usr/local/sbin/$f /usr/local/sbin/$f.bak-d18 && echo "$f backed up"
done
```
It prints `aurora-store backed up` and `aurora-store-page backed up`.

Then record what the hand-made apps' reviews and the catalog say now. Step 6 compares them. The
files stay root's (umask 077). A review changes nothing: it renders the files in a scratch
folder and runs its checks. Each review ends with a failed "Not installed yet" check (they're
installed), so `aurora-store review` exits non-zero; that's expected.
```
(umask 077
 for app in bazarr speedtest-tracker dozzle; do
   aurora-store review "$app" > /root/d18-backup/review-$app.before 2>&1
 done
 aurora-store list > /root/d18-backup/list.before
 wc -l /root/d18-backup/review-*.before /root/d18-backup/list.before)
```
It prints each file's line count. None may be 0 lines.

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
- `aurora-store is running` and `the engine's socket is 660 root:aurora-store`
- `aurora-store-page is running`, `no name: 403`, `an allowed name: 200, with the catalog from the engine`
- `/opt/mediastack/caddy-apps/store.caddy unchanged`
- `backed up the old one to /opt/mediastack/stack.bak.<date>` and `updated /opt/mediastack/stack`
- under `== the catalog`, the three apps, `on`
- under `== the proposer's socket`:
  - `the proposer's socket is 660 root:aurora-store-propose`
  - `the proposer's socket answers the proposer only`
- `Done.`

**If it stops** (a `FAIL` line), don't go on. What to do depends on where it stopped:
- **Before `== the engine`:** nothing is replaced. The proposer's user, group and tmpfiles
  entry may be made already; they're harmless. Send me the `FAIL` line.
- **Under `== the proposer's socket`, at the very end:** everything else is installed and
  working. Nothing uses that socket until Phase 2. Run
  `journalctl -u aurora-store -n 20 --no-pager | grep -ci propose` and send me the count and
  the `FAIL` line.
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
   IMG="$(docker inspect -f '{{.Image}}' bazarr)"
   probe() { local user="$1"; shift
     docker run --rm --network none --user "$user" --entrypoint curl \
       -v /run/aurora-store-propose:/run/aurora-store-propose:ro "$IMG" \
       -q -s --max-time 10 --unix-socket /run/aurora-store-propose/propose.sock "$@"; }
   probe "$P" -o /dev/null -w '%{http_code}\n' http://store/v1/catalog
   probe "$P" -o /dev/null -w '%{http_code}\n' -X POST -H 'Content-Type: application/json' -d '{}' http://store/v1/install
   probe "65532:$G" -o /dev/null -w '%{http_code}\n' http://store/v1/catalog
   ```
   It prints:
   - `200`: the proposer reads the catalog.
   - `403`: an install isn't a route the proposer's socket answers.
   - `403`: uid 65532 gets past the folder and the socket's mode with the proposer's group, and
     the engine's uid check refuses it.
4. **The proposer proposes FreshRSS's draft, and root discards it:**
   ```
   probe "$P" -w '\n%{http_code}\n' -H 'Content-Type: application/json' \
     -d '{"image":"freshrss","summary":"freshrss is a free, self-hostable aggregator for rss feeds.","category":"RSS","version":"1.30.4-ls331","built":"2026-11-15","port":80,"volumes":["/config"],"left_out":[]}' \
     http://store/v1/propose
   aurora-store drafts
   ```
   - The propose prints `{"id":"<draft id>"}` and `200`.
   - `drafts` lists that id: `freshrss`, `waiting`, `(lumi)`. The proposer's socket records every
     draft as Lumi's.

   ```
   aurora-store discard <that draft id> -y
   aurora-store drafts | grep -c discarded
   ```
   It prints `Discarded.` and `1`.
5. **After a restart.** None of this may depend on the engine having just been installed:
   ```
   systemctl restart aurora-store
   sleep 3
   stat -c '%a %U:%G %F' /run/aurora-store-propose /run/aurora-store-propose/propose.sock
   probe "$P" -o /dev/null -w '%{http_code}\n' http://store/v1/catalog
   probe "$P" -o /dev/null -w '%{http_code}\n' -X POST -H 'Content-Type: application/json' -d '{}' http://store/v1/install
   probe "65532:$G" -o /dev/null -w '%{http_code}\n' http://store/v1/catalog
   ```
   It prints the same as 4.1 and 4.3: the two modes, then `200`, `403`, `403`.

## 5. A draft on the Store page, from proposal to undo

1. **Propose it as root:**
   ```
   (umask 077; printf '%s\n' '{"image":"freshrss","summary":"freshrss is a free, self-hostable aggregator for rss feeds.","category":"RSS","version":"1.30.4-ls331","built":"2026-11-15","port":80,"volumes":["/config"],"left_out":[]}' > /root/d18-backup/freshrss-draft.json)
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
   curl -s -o /dev/null -w '%{http_code}\n' https://freshrss.aurorapro.app/
   curl -s https://store.aurorapro.app/api/summary; echo
   ```
   It prints:
   - `1`, then `1`;
   - `freshrss 127.0.0.1:9100->80/tcp` (its port as the review said);
   - `freshrss_default`: its own network only, not `mediastack_default`;
   - `1`;
   - `401`: Tinyauth in front of it;
   - `{"installed":4,"catalog":3}`. The page keeps these counts for 30 s, so if it still shows
     3, run it again after 30 s.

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
   curl -s https://store.aurorapro.app/api/summary; echo
   ```
   It prints:
   - `0`: no container;
   - `0`: no route;
   - `1`;
   - the undo and the install, newest first, both `Store page`;
   - `{"installed":3,"catalog":3}` (again after 30 s if it still shows 4).

   Its settings folder (`APPDATA/freshrss`) and `apps/freshrss/.env` stay, as for every app.
   Removing them is your call: they're only this test's.
5. **Discard on the page, and the name stays out of the logs:**
   ```
   aurora-store propose /root/d18-backup/freshrss-draft.json
   ```
   - On the page, open the new draft and press Discard the draft. It lands on its page, saying
     "This draft was discarded".
   - Then on the server, type your Tinyauth name at the prompt. It isn't shown.
   ```
   aurora-store drafts | grep -c discarded
   read -rsp 'Tinyauth name (not shown): ' NAME; echo
   grep -cHF -- "$NAME" /var/lib/aurora-store/drafts/*.json | awk -F: '{n+=$NF} END {print n}'
   journalctl -u aurora-store -u aurora-store-page --since '-2h' --no-pager | grep -cF -- "$NAME"
   unset NAME
   ```
   It prints:
   - `2`: the draft from 4.4 and this one;
   - `1`: the name is in this draft's file alone (`discarded_by`, root's 0600);
   - `0`: no log line has it.

## 6. The hand-made apps are as they were

1. **The catalog:**
   ```
   aurora-store list | cmp -s - /root/d18-backup/list.before && echo "list same"
   ```
   It prints `list same`: the same three, `on`, and no installed draft.
2. **Their reviews:**
   ```
   for app in bazarr speedtest-tracker dozzle; do
     aurora-store review "$app" 2>&1 | cmp -s - /root/d18-backup/review-$app.before && echo "$app same" || echo "$app DIFFERS"
   done
   ```
   It prints `bazarr same` and `dozzle same`.
   - Speedtest Tracker prints `same` if step 0.1 printed `1` or more.
   - If 0.1 printed `0`, it prints `DIFFERS`. That's S3.4's change: its review now asks for its
     first admin's password again, which these two counts show:
     ```
     grep -c 'its password typed at install' /root/d18-backup/review-speedtest-tracker.before
     aurora-store review speedtest-tracker 2>&1 | grep -c 'its password typed at install'
     ```
     They print `0`, then `1`. Its next reinstall asks for the password, and keeps the admin it
     has.
   - Any other difference: stop, and look at it with
     `diff /root/d18-backup/review-<app>.before <(aurora-store review <app> 2>&1)` on the
     server. It can quote the stack's settings, so don't paste it in a chat: tell me which lines
     differ, by their first words.
3. **S3.4's own check** (only if step 0.1 printed `0`). The command the new engine runs in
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
- Keep the backups (`/usr/local/sbin/*.bak-d18`, `/root/d18-backup`, and `stack.bak.<date>`)
  until Phase 2 is deployed (step 2.7). Then they can go.

## R. Rollback

Use this only if a step above says to. It puts the S3.3 or S3.4 programs and `stack` back.
1. **Undo every installed draft first,** on the page (Undo install) or with `stack undo <app>`.
   The older engine's catalog lacks them, so it couldn't undo them.
   ```
   aurora-store list | grep -c 'Installed from a draft'
   ```
   It must print `0`.
2. **Nothing running or waiting** (an older engine can't finish or put back an op a newer one
   started):
   ```
   aurora-store activity | grep -cE ' (running|interrupted|rollback_failed) '
   ```
   It must print `0`.
3. **Put the programs and `stack` back.** Stop the page's socket, the page and the engine. Copy
   each file back through a `.new` file and `mv`, so nothing running reads a half-written
   file. Then start the engine before the socket.
   ```
   systemctl stop aurora-store-page.socket aurora-store-page aurora-store
   for f in aurora-store aurora-store-page; do
     cp -p /usr/local/sbin/$f.bak-d18 /usr/local/sbin/$f.new && mv -f /usr/local/sbin/$f.new /usr/local/sbin/$f
   done
   ls -1t /opt/mediastack/stack.bak.* | head -1
   ```
   That last line prints the backup `install.sh` made in step 3. Put it back:
   ```
   b="$(ls -1t /opt/mediastack/stack.bak.* | head -1)"
   t="$(mktemp /opt/mediastack/.stack.new.XXXXXX)" && cat "$b" > "$t" && chmod 0755 "$t" && mv -f "$t" /opt/mediastack/stack
   systemctl start aurora-store && sleep 3 && systemctl start aurora-store-page.socket
   ```
4. **Check:**
   ```
   stat -c '%a %U:%G' /run/aurora-store/store.sock
   aurora-store list | cmp -s - /root/d18-backup/list.before && echo "list same"
   sha256sum /opt/mediastack/stack | cut -c1-16
   ```
   It prints `660 root:aurora-store`, `list same`, and `b44351e56d85e8e9` (S3.3's `stack`).

What stays after a rollback, all harmless:
- The proposer's user and group, and the tmpfiles entry (with its empty folder in `/run`). The
  older engine doesn't open the proposer's socket.
- The drafts' files in `/var/lib/aurora-store/drafts`, which the older engine doesn't read.
