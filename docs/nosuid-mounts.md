# The `nosuid,nodev` mounts: `/srv/appdata` and `/data`

**Since Dec 7, 2026** (Ronnie's call; recorded in `plans/archive/desktop-drafts.md`'s execution record), on the live server:
- `/data`'s fstab line has `defaults,nosuid,nodev` (it had `defaults`).
- `/srv/appdata` is a bind mount of itself, from this fstab line:
  ```
  /srv/appdata /srv/appdata none bind,nosuid,nodev,nofail,x-systemd.before=docker.service 0 0
  ```
- The fstab from before is `/root/fstab.before-nosuid`.

**Why:** a container's root can leave a setuid-root program or a device file in the folders it mounts. Without these options, any non-root process on the server could use it to become root, after a second break-in. A desktop draft gives root inside; Caddy (the one public listener), wg-easy and Dozzle, among others, run as root with folders in appdata. With them, such a file does nothing on the server.

**Never put these options on `/` itself**, which holds `/srv/appdata`: that would switch off sudo, su and every other setuid program on the server.

**How it behaves:**
- A running container keeps the mounts it started with. Any change to these mounts needs every container restarted, and the check below run again.
- `nofail` means a bind that fails at boot lets Docker start without it, rather than hold the server at boot. That puts the server's availability first; the check after a reboot is how a failure shows. (`/data` is different: setup.sh makes Docker wait for it, `RequiresMountsFor`.)
- `/srv/appdata` is now a mount of its own, so a rename or hard link between it and the rest of `/` fails. The Store engine's renames all stay within one folder.

**What it doesn't cover:**
- Read-write binds from elsewhere on `/`. In the repo's compose files every other host bind is read-only; Lumi's, Seerr's and Tinyauth's compose files aren't in the repo.
- Named volumes and containers' writable layers, under Docker's and containerd's own folders on `/`, which only root may enter.
- A host process started before the bind keeps the old view of a folder it had open until it restarts.

## Before restarting containers: no Store op running

```
grep -lE '"state": "(running|rollback_failed)"' /var/lib/aurora-store/journal/*/op.json 2>/dev/null | wc -l
```

It must print `0`. If it doesn't, run `aurora-store recover` and check again; if it's still above `0`, stop and send me the count. (The nightly update check and a review hold the engine's lock without a journal entry; a restart during one is harmless.)

Restarting every container (`docker restart $(docker ps -q)`) briefly stops every app, Plex streams and the VPN included: run it from an SSH session that doesn't go through wg-easy.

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

It prints, when all is well:
- `/data` and `/srv/appdata`, each with `nosuid,nodev` among its options;
- `active`;
- `checked N containers`, with no line above it naming a container.

After a reboot, also:

```
systemctl status srv-appdata.mount --no-pager | head -3
journalctl -b --no-pager | grep -ci 'ordering cycle'
```

The unit should read `active (mounted)`, and the count should be `0`.

## If the check shows anything else

1. **`/srv/appdata: not a mount`, or its line without `nosuid,nodev`:** run `systemctl start srv-appdata.mount`, then the check's first two lines again. If it still isn't right, stop and send me what they printed.
2. **`/data` without `nosuid,nodev`, or `STOP`:** stop and send me the output. Don't remount `/data` by hand without that look.
3. **Containers named, or `no pid`:** with no Store op running (above), run `docker restart` with the names it printed, then the whole check again. If any are still named, stop and send me the output.

## Undo

Only on Ronnie's call, and with CLAUDE.md's bullet changed by a reviewed PR.

1. Compare first:
   ```
   diff /root/fstab.before-nosuid /etc/fstab
   ```
   It should show only `/data`'s `defaults,nosuid,nodev` and the `/srv/appdata` line. Anything else means fstab has changed since Dec 7: stop and send me the diff (device ids aren't secret).
2. Put the old fstab back through a temporary file, and check it:
   ```
   cp -p /root/fstab.before-nosuid /etc/fstab.new && mv /etc/fstab.new /etc/fstab && findmnt --verify && systemctl daemon-reload
   ```
   `findmnt --verify` should report 0 errors (the swap file's warning is usual). On any error, stop and send me the output.
3. With no Store op running (above):
   ```
   if findmnt /srv/appdata >/dev/null; then umount /srv/appdata; fi
   mount -o remount,suid,dev /data
   for m in /data /srv/appdata; do findmnt -no TARGET,OPTIONS "$m" || echo "$m: not a mount"; done
   ```
   It should print `/data`'s options without `nosuid` or `nodev`, and `/srv/appdata: not a mount`. If `umount` says the target is busy, stop and send me its message.
4. Restart every container (as above). The check then names most of them by design, since the options are gone: don't follow "If the check shows anything else" after an undo.
