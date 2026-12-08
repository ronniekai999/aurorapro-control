# The `nosuid,nodev` mounts: `/srv/appdata` and `/data`

**Since Dec 7, 2026** (your call; recorded in `plans/archive/desktop-drafts.md`'s execution record), on the live server. Run everything here as root, in bash.
- `/data`'s fstab line has `defaults,nosuid,nodev` (it had `defaults`).
- `/srv/appdata` is a bind mount of itself, from this fstab line:
  ```
  /srv/appdata /srv/appdata none bind,nosuid,nodev,nofail,x-systemd.before=docker.service 0 0
  ```
- The fstab from before is `/root/fstab.before-nosuid`.

**Why:** a container's root can leave a setuid-root program or a device file in the folders it mounts. Without these options, any non-root process on the server could use it to become root, after a second break-in. A desktop draft gives root inside; Caddy (the one public web listener), wg-easy and Dozzle, among others, run as root with folders in appdata. With them, such a file does nothing on the server.

**Never put these options on `/` itself**, which holds `/srv/appdata`: that would switch off sudo, su and every other setuid program on the server.

**How it behaves:**
- A running container keeps the mounts it started with. Any change to these mounts needs every container restarted, and the check below run again.
- `nofail` means a bind that fails at boot lets Docker start without it, rather than hold the server at boot. That puts the server's availability first; the check after a reboot is how a failure shows. (`/data` is different: setup.sh makes Docker wait for it, `RequiresMountsFor`.)
- `/srv/appdata` is now a mount of its own, so a rename or hard link between it and the rest of `/` fails. The Store engine's renames all stay within one folder.

**What it doesn't cover:**
- Read-write binds from elsewhere on `/`. In the repo's compose files every other host bind is read-only; Lumi's, Seerr's and Tinyauth's compose files, and the stack's server-only `docker-compose.override.yml` (GPU passthrough), aren't in the repo.
- Named volumes and containers' writable layers, under Docker's and containerd's own folders on `/`, which only root may enter.
- A host process started before the bind keeps the old view of a folder it had open until it restarts.

## Before restarting containers: no Store op running

```
grep -lE '"state": "(running|rollback_failed)"' /var/lib/aurora-store/journal/*/op.json 2>/dev/null | wc -l
```

It must print `0`. If it doesn't, don't restart anything and don't run `recover`: stop and send me the count and `aurora-store activity`. An op that wasn't finished or put back is read before anything is done about it (an update's put-back stops its app, and Plex's restores its copies over what it wrote since). (The nightly update check and a review hold the engine's lock without a journal entry; a restart during one is harmless.)

Restarting every container (`docker restart $(docker ps -q)`) briefly stops every app, Plex streams and the VPN included: run it from an SSH session that doesn't go through wg-easy. It restarts the monitoring proxy too, for a few seconds: AutoKuma deletes its Uptime Kuma checks only when it can't read the container list for a minute.

## The check

Run it after every reboot, after restarting containers, and after any change to these mounts:

```
for m in /data /srv/appdata; do findmnt -no TARGET,OPTIONS "$m" || echo "$m: not a mount"; done
systemctl is-active srv-appdata.mount
if dd=$(mountpoint -d /data) && rd=$(mountpoint -d /); then
  for c in $(docker ps --format '{{.Names}}'); do
    p=$(docker inspect -f '{{.State.Pid}}' "$c")
    [ "${p:-0}" -gt 0 ] || { echo "$c: no pid (restarting?)"; continue; }
    awk -v dd="$dd" -v rd="$rd" -v c="$c" '($3==dd || ($3==rd && $4 ~ /^\/srv\/appdata(\/|$)/)) && ($6 !~ /(^|,)nosuid(,|$)/ || $6 !~ /(^|,)nodev(,|$)/) {n++} END {if (n) print c": "n" without nosuid,nodev"}' /proc/$p/mountinfo
  done
  echo "checked $(docker ps -q | wc -l) containers"
else
  echo "STOP: /data or / isn't a mount"
fi
```

It prints, when all is well, and nothing else:
- `/data` and `/srv/appdata`, each with `nosuid,nodev` among its options;
- `active`;
- `checked N containers`, where N is the number you expect running (33 on Dec 7; it changes as apps are added or removed).

Anything else (an error from Docker or awk, a container named, `no pid`, a smaller N) goes to "If the check shows anything else".

After a reboot, also:

```
systemctl status srv-appdata.mount --no-pager | head -3
journalctl -b --no-pager | grep -ci 'ordering cycle'
```

The unit should read `active (mounted)`, and the count should be `0`. Otherwise, stop and send me the output.

## If the check shows anything else

1. **`/srv/appdata: not a mount`, or its line without `nosuid,nodev`:** run `systemctl start srv-appdata.mount`, then the whole check again. If `/srv/appdata` still isn't right, stop and send me what it printed. If it's right now, the containers that started without it are named: go on to 3.
2. **`/data` without `nosuid,nodev`, or `STOP`:** stop and send me the output. Don't remount `/data` by hand without that look.
3. **Containers named, or `no pid`:** with no Store op running (above), run `docker restart` with the names it printed, then the whole check again. If any are still named, stop and send me the output.
4. **Anything else** (a Docker or awk error, a smaller N than you expect): stop and send me the output.

## Undo

Only when you decide to undo it. CLAUDE.md's bullet then changes in a reviewed PR; an urgent undo doesn't wait for that PR.

1. Compare first, by mount point and options only (an fstab line for network storage can carry a password in its options, so the options are masked):
   ```
   m() { awk '!/^[[:space:]]*(#|$)/ {print $2, $4}' "$1" | sed -E 's/((pass(word)?|user(name)?|credentials|domain)=)[^, 	]*/<withheld>/g'; }
   diff <(m /root/fstab.before-nosuid) <(m /etc/fstab)
   ```
   It should show only `/data defaults` becoming `/data defaults,nosuid,nodev`, and the added `/srv/appdata bind,nosuid,nodev,nofail,x-systemd.before=docker.service`. Anything else means fstab has changed since Dec 7: stop and send me that output.
2. Check the old fstab before it goes back, then put it back through a temporary file, as root's `644`:
   ```
   findmnt --verify --tab-file /root/fstab.before-nosuid && install -m 644 -o root -g root /root/fstab.before-nosuid /etc/fstab.new && mv /etc/fstab.new /etc/fstab && systemctl daemon-reload
   ```
   `findmnt --verify` should report 0 errors (the swap file's warning is usual). On any error nothing has been replaced: stop and send me the output.
3. With no Store op running (above):
   ```
   if findmnt /srv/appdata >/dev/null; then umount /srv/appdata; fi
   mount -o remount,suid,dev /data
   for m in /data /srv/appdata; do findmnt -no TARGET,OPTIONS "$m" || echo "$m: not a mount"; done
   ```
   It should print `/data`'s options without `nosuid` or `nodev`, and `/srv/appdata: not a mount`. Anything else (`umount` saying the target is busy, `/srv/appdata` still a mount, `/data` still `nosuid`): stop and send me the output.
4. Restart every container (as above). The check then names most of them by design, since the options are gone: don't follow "If the check shows anything else" after an undo.
