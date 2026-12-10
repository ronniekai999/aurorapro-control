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
- A running container keeps the mounts it started with. Any change to these mounts needs every container restarted (below), and the check run again.
- `nofail` means a bind that fails at boot lets Docker start without it, rather than hold the server at boot. That puts the server's availability first; the check after a reboot is how a failure shows. (`/data` is different: setup.sh makes Docker wait for it, `RequiresMountsFor`.)
- `/srv/appdata` is now a mount of its own, so a rename or hard link between it and the rest of `/` fails (`mv` falls back to a copy). The Store engine's renames all stay within one folder.

**What it doesn't cover:**
- Read-write binds from elsewhere on `/`. In the repo's compose files every other host bind is read-only; Lumi's, Seerr's and Tinyauth's compose files, and the stack's server-only `docker-compose.override.yml` (GPU passthrough), aren't in the repo.
- Named volumes, containers' writable layers and Docker's per-container files (each container's `/etc/hosts` and the like, which it may write), under Docker's and containerd's own folders on `/`: out of reach only while no one but root may enter those folders.
- Another filesystem mounted inside `/srv/appdata` or `/data`.
- A host process started before the bind keeps the old view of a folder it had open until it restarts.

## Restarting containers

Restarting briefly stops the apps it restarts (every app, for all of them: Plex streams and the VPN included), so pick a quiet time and use an SSH session that doesn't go through wg-easy. The Store is stopped meanwhile, so no Store op can start halfway through.

1. Nothing may be under way in the Store:
   ```
   aurora-store activity | head -5
   grep -lE '"state": "(running|rollback_failed)"' /var/lib/aurora-store/journal/*/op.json 2>/dev/null | wc -l
   u=$(aurora-store updates) && printf '%s\n' "$u" | grep -c 'Update all run is under way'
   ```
   No line of the activity may read `running`, and both counts must be `0`: no Update all run may be under way either (it holds the Store between its updates, and the activity has no line for it). An error from either `aurora-store` command (the engine not answering; the last line then prints no count) is a stop too. Otherwise, restart nothing, don't stop the Store and don't run `recover`: stop and send me the output. Stopping the engine puts back an op under way, and an op that wasn't finished or put back is read before anything is done about it: a half-done install, remove or tile key, or an update, whose put-back also stops its app, and Plex's restores its copies over what it wrote since.
2. Stop the Store, and check again (with the engine stopped the journal can't change):
   ```
   systemctl stop aurora-store-page.socket aurora-store-page aurora-store
   grep -lE '"state": "(running|rollback_failed)"' /var/lib/aurora-store/journal/*/op.json 2>/dev/null | sed 's#.*/journal/##; s#/op.json$##'
   ```
   It must print nothing. If it prints op ids, restart nothing and leave the Store stopped: stop and send me the ids.
3. Restart, then start the Store again, the engine before the page:
   ```
   docker restart $(docker ps -q)
   systemctl start aurora-store
   SECONDS=0; while [ "$SECONDS" -lt 60 ] && ! aurora-store list >/dev/null 2>&1; do sleep 1; done
   aurora-store list >/dev/null 2>&1 && echo "engine answers" || echo "engine doesn't answer"
   systemctl start aurora-store-page.socket aurora-store-page.service
   systemctl is-active aurora-store aurora-store-page.socket aurora-store-page.service
   ```
   To restart only some containers, put their names in place of `$(docker ps -q)`. It ends with `engine answers` and three `active` lines; anything else, stop and send me the output. Stopping the engine also cuts short a nightly update check or a review under way, which is harmless. Restarting the monitoring proxy takes a few seconds: AutoKuma deletes its Uptime Kuma checks only when it can't read the container list for a minute.
4. Wait two minutes, then run the check.

## The check

Run it two minutes or more after every reboot, after restarting containers, and after any change to these mounts:

```
for m in /data /srv/appdata; do findmnt -no TARGET,OPTIONS "$m" || echo "$m: not a mount"; done
systemctl is-active srv-appdata.mount
if dd=$(mountpoint -d /data) && rd=$(mountpoint -d /); then
  chk() { awk -v dd="$dd" -v rd="$rd" -v c="$1" '($3==dd || ($3==rd && $4 ~ /^\/srv\/appdata(\/|$)/)) && ($6 !~ /(^|,)nosuid(,|$)/ || $6 !~ /(^|,)nodev(,|$)/) {n++} END {if (n) print c": "n" without nosuid,nodev"}' "$2"; }
  chk host /proc/1/mountinfo
  for c in $(docker ps --format '{{.Names}}'); do
    p=$(docker inspect -f '{{.State.Pid}}' "$c")
    [ "${p:-0}" -gt 0 ] || { echo "$c: no pid (restarting?)"; continue; }
    chk "$c" "/proc/$p/mountinfo"
  done
  echo "checked $(docker ps -q | wc -l) containers"
else
  echo "STOP: /data or / isn't a mount"
fi
docker ps -a --filter status=exited --filter status=restarting --filter status=dead --format '{{.Names}}: {{.Status}}'
```

When all is well it prints exactly this, and nothing else:
- `/data` and `/srv/appdata`, each with `nosuid,nodev` among its options;
- `active`;
- `checked N containers`, where N is the number you expect running (33 on Dec 7; it changes as apps are added or removed);
- nothing from the last line (no container exited, restarting or dead; none was on Dec 7).

After a reboot, also:

```
systemctl status srv-appdata.mount --no-pager | head -3
journalctl -b --no-pager | grep -ci 'ordering cycle'
```

The unit should read `active (mounted)`, and the count should be `0`. Otherwise, stop and send me the output.

## If the check shows anything else

1. **`/srv/appdata: not a mount`, or its line without `nosuid,nodev`:** run `systemctl start srv-appdata.mount`, then the whole check again. If `/srv/appdata` still isn't right, stop and send me what it printed. If it's right now, the containers that started without it are named: go on to 3.
2. **`/data` without `nosuid,nodev`, `host` named, or `STOP`:** stop and send me the output. Don't remount anything by hand without that look.
3. **Containers named, or `no pid`, and none listed by the check's last line:** restart those containers as above (with their names), then the whole check again. If any are still named, stop and send me the output.
4. **Anything else** (a Docker or awk error, a smaller N than you expect, any container listed by the check's last line, even one also named above): stop and send me the output. A container exited, restarting or dead isn't one a restart fixes.

## Undo

Only when you decide to undo it. CLAUDE.md's bullet then changes in a reviewed PR; an urgent undo doesn't wait for that PR.

1. Build the new fstab from the current one, taking out exactly the two Dec 7 changes, so anything changed since stays. It prints counts and a word, never a line of fstab:
   ```
   sed -E -e '/^[^#]*[[:space:]]\/data[[:space:]]/ s/([[:space:]]defaults),nosuid,nodev([[:space:]])/\1\2/' -e '\#^/srv/appdata[[:space:]]+/srv/appdata[[:space:]]+none[[:space:]]#d' /etc/fstab > /etc/fstab.new
   awk '!/^[[:space:]]*#/ && (($2=="/data" && $4 ~ /nosuid|nodev/) || $2=="/srv/appdata") {n++} END {print n+0}' /etc/fstab.new
   diff /etc/fstab /etc/fstab.new | grep -c '^[<>]'
   cmp -s /etc/fstab.new /root/fstab.before-nosuid && echo "same as before Dec 7" || echo "keeps later changes"
   ```
   It should print `0` (neither change is left), then `3` (the two changed lines, and nothing else), then either word. Any other number: stop and send me the output.
2. Check it:
   ```
   findmnt --verify --tab-file /etc/fstab.new
   ```
   It should report 0 errors, and no warning but the swap file's usual one (`non-bind mount source /swap.img is a directory or regular file`). Anything else, stop and send me the output: `/etc/fstab` hasn't changed (`/etc/fstab.new` is left; step 1 writes it again).
3. Steps 1 and 2 of "Restarting containers" (nothing under way, then the Store stopped and checked again). Then put the new fstab in place and take the options off:
   ```
   chown root:root /etc/fstab.new && chmod 644 /etc/fstab.new && mv /etc/fstab.new /etc/fstab && systemctl daemon-reload
   if findmnt /srv/appdata >/dev/null; then umount /srv/appdata; fi
   mount -o remount,suid,dev /data
   for m in /data /srv/appdata; do findmnt -no TARGET,OPTIONS "$m" || echo "$m: not a mount"; done
   ```
   It should print `/data`'s options without `nosuid` or `nodev`, and `/srv/appdata: not a mount`. Anything else (`umount` saying the target is busy, `/srv/appdata` still a mount, `/data` still `nosuid`): stop and send me the output, and leave the Store stopped. `/etc/fstab` is undone by then, so the next reboot would finish the undo whatever the live mounts are.
4. Step 3 of "Restarting containers" (every container, then the Store). After two minutes, `docker ps -q | wc -l` should print the N you expect and the check's last line nothing; otherwise, stop and send me the output. The check's other lines now name containers by design, since the options are gone: don't follow "If the check shows anything else" after an undo.
