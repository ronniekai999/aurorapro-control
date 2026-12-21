# Store and desktop release checks

Use this checklist with the package for the **merged commit**. The desktop 3.2, Phase 1 and u21 instructions describe older source layouts and backups. Their install, deletion and rollback blocks do not apply to this release. Keep deployments of the Store programs, Homepage and Lumi separate. Keep Store approvals off throughout.

## Read before making changes

1. Reserve a quiet window outside the 03:17 Indianapolis check. Have a second working root console independent of Caddy, Tinyauth and wg-easy. Record the versions, approved commit, artifact checksum and current backup locations privately.
2. Read `aurora-store activity` and `aurora-store updates`. Run the [journal and run check](container-updates-u21-deploy.md#01-the-state) using `store_idle` without the historical argument. Check for an active scan too. A failed command, unreadable state, open operation, unfinished rollback or running batch stops this procedure. The Activity list alone cannot establish that the Store is idle.
3. Check the existing site and login, Homepage, Uptime Kuma and the CLI. Use [Phase 1 steps 0.2 through 0.6](container-updates-deploy.md#02-versions-and-the-engines-unit) for a fresh baseline before any container update. Tinyauth must return HTTP 200 at `http://127.0.0.1:3010/api/healthz`. A 404 on the old path is not evidence that this path works. Verify the **running engine** uses the new path before updating either Caddy or Tinyauth.
4. Verify the current backup includes both programs, source, installer, configuration, units and the matching Homepage files. Keep the journal, cache and app data intact. Repeat the idle check with the writers stopped before replacing binaries. Do not reuse a staging directory. A failed or interrupted install leaves its staging tree for inspection. Compare each contents list and digest against the release and backup before disposing of anything. Remove only verified empty temporary directories with `rmdir`.
5. On restart verify the engine first, then the page and socket. Compare Activity, operation IDs and states, cached results, page authentication and health with the baseline. A successful HTTP response or accepted operation ID does not establish that an update finished.

## Verify the saved list and activity

- Match the header time and requester to the saved scan. A Nightly label corresponds to the scheduler. A later manual scan replaces that evidence. The engine schedules a check at 03:17 Indianapolis, without a systemd timer. An Update all run can cause a skipped check. Inspect the note and next scheduled result before claiming it ran. Never trigger a scan just to validate the count.
- Compare the Homepage card to the same saved list after its refresh. Count available updates, including protected candidates. The Update all button counts eligible entries. Preserve a real zero and distinguish missing data. Check the original counters, icon and layout on mobile and desktop.
- Inspect historical Bazarr and Prowlarr records if retained. Match operation ID, kind, origin, entry and final state. A batch can have individual operation rows, and a scheduled check is not an installation. Keep unresolved IDs for recovery.
- Caddy, Tinyauth and wg-easy each require their own successful standalone root CLI update recorded as `done`. Settings changes, page actions, batches and rollbacks do not qualify. Follow [section 9](container-updates-deploy.md#9-plumbings-first-updates-caddy-tinyauth-and-wg-easy) only for an actual candidate, with the service-specific preflight, recovery access and post-checks. Verify each service independently. Never force a candidate to test the guard. Keep Update all on hold during rollout. Lumi cannot approve infrastructure updates.

## Recovery

Keep the current journal format. Preserve complete operation folders, run records, staged files, previous images and restore leftovers. Treat an inconsistent record or unknown restore state as a hold. Compare the journal and the actual app, images and settings with the failed operation before any retry. Use the matching engine's recovery procedure and [the recovery decision guide](container-updates-deploy.md#10-when-an-update-doesnt-end-done). A settings operation can require different recovery from a failed image replacement. Do not repeat restore over newer writes without a separate backup and explicit operator decision. Never treat abandon as rollback.

For a program rollback, resolve active work with the engine that owns it first. Keep other operators out, repeat the idle check after shutdown and use the release-specific backup. Verify the previous engine understands the current journal before starting it. Restoring an old scan or journal can hide newer operations.

## Desktop follow-up

After the next reboot, allow at least two minutes. On Linux as root run the following from the extracted, trusted source.

```bash
python3 -I deploy/desktop_audit.py
```

The snapshot checks the expected self-bind, data mount, nosuid and nodev in the host and running container views, container state, known profile directory modes and disk headroom. A changing container set or incomplete read requires investigation and another snapshot. Compare the count with the expected inventory. Also check [the current boot for ordering cycles](nosuid-mounts.md#the-check). Neither this snapshot nor a successful boot establishes browser isolation. Keep both profiles and their data even after undo. Reuse may restore prior sessions. Compare free space and candidate image sizes after the first scheduled check with a desktop actually retained.

For each active Firefox or Chrome desktop, use a separate test account and a disposable profile. Do not install a desktop solely for these checks.

| Check | Evidence required |
|---|---|
| Saved HTML | With an inert test file, inspect both the side-panel download and a direct link in a new tab. Record the media type and disposition. Stop if the desktop origin renders the file as an active page. |
| Login and socket | Repeat [the documented origin checks](desktop-drafts-deploy.md#7-firefox). Other origins must be refused. Missing or same-origin requests without login must require authentication. Verify the negotiated protocol in the browser. An HTTP/1.1 result leaves HTTP/3 unverified. |
| Isolation | Check framing headers, independent sessions, clipboard and share-role boundaries. Review the installed Selkies version's message-origin checks and query or fragment handling before claiming isolation. Leave unsupported paths open. |
| Retention | Record only counts, modes, available space and image sizes. Never share profile contents, URLs containing credentials, session cookies or full browser traces. |

Record date, build, check and outcome separately. A desktop absent from the server leaves browser checks pending.
