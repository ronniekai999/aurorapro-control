# Store deploy (Dec 5): #38, the first-admin check's lows

**Done (Dec 5).**
- Steps 0 to 4 ran as written. Their commands printed what each step says.
- `install.sh` also printed `WARN couldn't read Tinyauth's user list (a users file?), so the names weren't checked against it`. It prints that whenever Tinyauth's users aren't in its environment (`TINYAUTH_AUTH_USERS` or `USERS`), so the page's allowed name, kept from its settings, wasn't compared with them. install.sh's own `ok Tinyauth has local users only` passed, and so did the engine's (`an allowed name: 200, with the catalog from the engine`: the engine answers the page only while its own check passes).
- Step 4's look at the Store page wasn't reported back.
- What follows is the runbook as it was run (Ronnie's copy), so its prose isn't wrapped. Three things were changed from it: the rollback's opening (to stand on its own), the Lumi deploy's name in "How to run it", and the copies' end in "Afterwards". On Dec 7, once its copies were removed, "Afterwards" gained that note and the Rollback heading a line saying it can't run.
- The copies this deploy keeps, `*.bak-s34l` and `/root/s34l-backup`, stay until the next deploy of the Store's programs. Until then, the rollback at the end is the way back to 1.8a's engine and page. (Removed Dec 7, after desktop drafts 3.2's deploy: this rollback can't run now.)

**What changes:** the engine and the page (`/usr/local/sbin/aurora-store`, `aurora-store-page`), built by `deploy/install.sh` from merged `main` (f7c025b). Nothing else changes: `stack`, the units, the page's route and tile, the proposer's user, and the installed apps stay as 1.8a left them, and `install.sh` says so.

**What it changes for you:**
- A new install records what made the database it found. A put-back records a database it kept.
- The first-admin wording changes on the review, the password form, the done and put-back screens, the Installed panel and `stack review`.
- The live Speedtest Tracker's Installed panel will say "admin@example.com if the Store made it, or one its database held before" for as long as its database is kept. You decided that's fine.

**How to run it:** as root, in bash, after the same night's Lumi deploy (lumi #75 to #77) is done (this install restarts the engine, which Lumi's mcp-store checks talk to). If a check doesn't match, stop there and send me what it printed. Every step can be run again.

## 0. Before

```
install -d -m 0700 /root/s34l-backup
grep -lE '"state": "(running|rollback_failed)"' /var/lib/aurora-store/journal/*/op.json 2>/dev/null | wc -l
sha256sum /opt/mediastack/stack | cut -c1-16
grep -ac admin_made_by /usr/local/sbin/aurora-store
grep -ac 'a first start can take several minutes' /usr/local/sbin/aurora-store
if [ ! -e /root/s34l-backup/programs.sha256 ] && [ "$(grep -ac admin_made_by /usr/local/sbin/aurora-store)" = 0 ]; then
  t="$(mktemp /root/s34l-backup/.programs.XXXXXX)" &&
    sha256sum /usr/local/sbin/aurora-store /usr/local/sbin/aurora-store-page > "$t" &&
    mv "$t" /root/s34l-backup/programs.sha256
fi
wc -l < /root/s34l-backup/programs.sha256
```

It prints:
- `0`: no op is running or waiting to be put back, so no op the old engine started is in flight across the swap.
- `0d240f3177d3b8ca`: 1.8's `stack`.
- `0`, then `1` or more: the live engine is 1.8a's (not this deploy's, and it has 1.8a's 10-minute wait). On a second try after step 3, the first is `1`.
- `2`: the record of the live programs, which step 2 checks the copies against and the rollback uses. It's written once, and only while 1.8a's engine is live.

## 1. The source

I send `aurorapro-control-src-s34l.tar.gz` (a `git archive --prefix=aurorapro-control/` of merged `main`, f7c025b) and its fingerprint:
```
sha256sum /root/aurorapro-control-src-s34l.tar.gz | cut -c1-16
tar -tzf /root/aurorapro-control-src-s34l.tar.gz | cut -d/ -f1 | sort -u
cd /opt/mediastack/store
rm -rf src.new && mkdir src.new && tar -xzf /root/aurorapro-control-src-s34l.tar.gz -C src.new --strip-components=1
grep -c admin_made_by src.new/store/engine/journal.go
old=src; [ -e /root/s34l-backup/src.before ] && old=/root/s34l-backup/src.before
diff -rq "$old/deploy" src.new/deploy >/dev/null && cmp -s "$old/server/stack" src.new/server/stack && echo "deploy files and stack same"
```
It prints these four things:
- `b17449840627e330`;
- `aurorapro-control`;
- `1`;
- `deploy files and stack same`. Only the programs change.

Only then put 1.8a's source and `install.sh` aside, and the new source in place. Do this once: a second try keeps the first try's copies.
```
cd /opt/mediastack/store
[ -e /root/s34l-backup/install.sh.before ] || cp -p install.sh /root/s34l-backup/install.sh.before
if [ -d src.new ]; then
  if [ -e /root/s34l-backup/src.before ]; then rm -rf src; else mv src /root/s34l-backup/src.before; fi && mv src.new src
else echo "no src.new: run the block above first"; fi
grep -c admin_made_by src/store/engine/journal.go
```
It prints `1`.

## 2. Back up the live programs

A copy that's there already is kept. A copy gets its `.bak-s34l` name only once it's whole.
```
for f in /usr/local/sbin/aurora-store /usr/local/sbin/aurora-store-page; do
  if [ -e "$f.bak-s34l" ]; then echo "$f.bak-s34l kept from before"
  else cp -p "$f" "$f.bak-s34l.new" && cmp -s "$f" "$f.bak-s34l.new" && mv "$f.bak-s34l.new" "$f.bak-s34l" && echo "$f backed up"; fi
done
awk '{print $1 "  " $2 ".bak-s34l"}' /root/s34l-backup/programs.sha256 | sha256sum -c
grep -ac admin_made_by /usr/local/sbin/aurora-store.bak-s34l
```
It prints:
- `… backed up` for both, or `… kept from before`;
- `OK` for both: the copies match step 0's record;
- `0`: they're 1.8a's.

## 3. Install

```
cd /opt/mediastack/store && cp src/deploy/install.sh . && bash install.sh
grep -ac admin_made_by /usr/local/sbin/aurora-store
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

The last line prints `1`: the new engine is live.

If it stops with a `FAIL` line, don't go on, and send it to me. Before `== the engine`, nothing is replaced but the source and `install.sh` (step 1): don't roll back yet. Under `== the engine` or later, roll back first (below). Under `== the proposer's socket`, at the very end, everything else is installed and working: send it to me before rolling back.

## 4. Checks

```
aurora-store list | awk '$2 == "on"' | wc -l
aurora-store review speedtest-tracker 2>&1 | grep -c '^Checks:'
```
It prints:
- `3`;
- `1`: a whole review. It ends saying a check failed because the app is installed already, which is expected.

Then, on the Store page:
- **Installed → Speedtest Tracker:** the login now reads "admin@example.com if the Store made it, or one its database held before".
- **Activity:** it lists the old ops as before.

## Afterwards

Send me what steps 0 to 4 printed. The copies (`*.bak-s34l`, `/root/s34l-backup`) stay until the next deploy of the Store's programs. (They were removed on Dec 7, after desktop drafts 3.2's deploy.)

## Rollback

**It can't run since Dec 7**, when its copies were removed: don't run it. Its program copies are gone (they'd print `NOT put back`), and its `rm -rf src` would then delete the Store's source with nothing to copy back. Desktop drafts 3.2's rollback (`docs/desktop-drafts-deploy.md`) was the way back after it. Since container updates' Phase 1 deploy (Dec 8) that one's rollback (`docs/container-updates-deploy.md`) is, and 3.2's was only a further step back until its copies were removed on Dec 10.

Use this if a step above says to, or later to go back to 1.8a's engine and page while the copies remain. First check that no op is running or waiting to be put back: `grep -lE '"state": "(running|rollback_failed)"' /var/lib/aurora-store/journal/*/op.json 2>/dev/null | wc -l` must print `0`. If it doesn't, run `aurora-store recover` with this deploy's engine first (an older engine can't finish or put back an op a newer one started), and check again; if it stays above `0`, stop and send me the count. Then:
```
systemctl stop aurora-store-page.socket aurora-store-page aurora-store
for f in aurora-store aurora-store-page; do
  cp -p /usr/local/sbin/$f.bak-s34l /usr/local/sbin/$f.new && mv -f /usr/local/sbin/$f.new /usr/local/sbin/$f
  cmp -s /usr/local/sbin/$f /usr/local/sbin/$f.bak-s34l && echo "$f put back" || echo "$f NOT put back"
done
cd /opt/mediastack/store && rm -rf src && cp -a /root/s34l-backup/src.before src && cp -p /root/s34l-backup/install.sh.before install.sh
systemctl reset-failed aurora-store aurora-store-page.service aurora-store-page.socket 2>/dev/null
systemctl start aurora-store
SECONDS=0; while [ "$SECONDS" -lt 60 ] && ! aurora-store list >/dev/null 2>&1; do sleep 1; done
systemctl start aurora-store-page.socket aurora-store-page.service
systemctl is-active aurora-store aurora-store-page.socket aurora-store-page.service
sha256sum -c /root/s34l-backup/programs.sha256
grep -ac admin_made_by /usr/local/sbin/aurora-store
curl -q -s -o /dev/null -m 10 -w '%{http_code}\n' --unix-socket /var/lib/aurora-store-page/sock/page.sock http://store.aurorapro.app/
```
It prints `aurora-store put back` and `aurora-store-page put back`, `active` three times, `OK` for both programs, `0`, then `403` (the page answers, and refuses a request with no name).

Ops the new engine wrote keep their new fields. The old engine ignores them and drops them only if it rewrites such an op, which vouches for nothing either way.
