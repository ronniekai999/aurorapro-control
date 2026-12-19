# AuroraPro dashboard rollout

Deploy the reviewed AuroraPro.App version with `GET /api/service/dashboard`
first. Leave the new credential unset. The dashboard installer enables it
when installing the Homepage changes. No Lumi, Store engine, Tinyauth,
Caddy or database update is required.

The live Homepage v2.10.0 layout has two Aurora cards. **Right now → Watching**
shows counts and current titles, refreshed every 15 seconds. **Apps → Watch**
keeps the existing shortcut. Both use the local logo. Seerr, Newest requests,
Lumi, Tinyauth login and the Store use local icons too. The Store link sits
beside the two tabs on wide screens and below them on mobile. If a future
Homepage version changes the tabs markup, the original Store card still works.

## AuroraPro dashboard patch 2.10.1

This is a local dashboard revision for Homepage v2.10.0. Only the managed
JavaScript changes. With zero streams the Watching card reads “No active
streams”. Additional widgets on either Aurora card disable this wording
to avoid relabeling unrelated lists. The API still returns an empty array. After applying, reload the
browser and check the idle message, a live title and the return to idle.
For the standalone 2.10.1 patch the preview should list only `custom.js`.
If more files appear, inspect the differences before applying.

## Store update count (Control step 2.2)

The Store installer and dashboard renderer now generate **Installed**, **Catalog**
and **Updates** on the Store card. The dashboard preview can also list
`services.yaml` when upgrading a standard two-count Store card. Custom mappings
and unmarked shortcuts stay outside the dashboard renderer's count migration.
The Store installer owns the whole block between its tile markers.

Use a Store page version with the matching summary before enabling the new
mapping. Compare the card after the 30-second cache refresh with the number of
entries marked **update** in the same saved scan. Count a paired app once and
include entries that require a manual update. Exclude **failed last time**.
The public response omits `updates` if no scan is saved or the read fails.
A saved scan with no updates returns zero. Verify this on desktop and mobile.
Viewing the tile never starts a scan.

## Before applying

Schedule a quiet period. The first application restarts Aurora, which can
interrupt playback, and recreates Homepage. Finish any Store update first.
Work as root on the server from the trusted, merged Control release. Keep
the whole tree, including `server/docker-compose.yml`. Keep backups local.
Do not paste environment files, service YAML, Docker inspection details,
response bodies or expanded Compose configuration into chat.

Use the existing rootful Docker installation with Compose v2 or later,
Ubuntu's `python3`, `python3-yaml`, `util-linux` and systemd. Check the
existing Homepage version supports Custom API dynamic lists and headers.
The live project should use its default Compose files, including
`docker-compose.override.yml` if present. Do not set an alternate COMPOSE_FILE.
The base file must match Control main at #60 or this release. If it differs,
reconcile local changes first. Never copy the repository over the live stack.

The installer expects the existing root-controlled `/opt/mediastack` and
`/etc/aurora` directories. Their environment files must be private (normally
0640, root:docker and root:aurora). Homepage's configuration directory and
files should belong to the stack's PUID. Backups are root-only. The original
Caddy matcher must already allow the Docker network for the service API and
return 404 for outside traffic. Confirm with an unauthenticated request from
**outside** the server before and after applying:

```sh
curl -sS -o /dev/null -w '%{http_code}\n' https://aurorapro.app/api/service/dashboard
```

Expect 404. If a CDN or tunnel forwards external requests as a local peer,
check the Caddy access rules before enabling the dashboard.

## Install

From the Control release root, run the preview first.

```sh
bash deploy/dashboard/install.sh
```

The preview reads the three dashboard files as their directory owner,
renders private temporary copies, checks the environment files and
compares Compose service hashes with the live override. Only Homepage may
differ. No configuration or services are changed. If the layout cannot be
matched, reconcile the named cards on the server. Keep existing Store
markers intact. Make no concurrent dashboard edits during installation.

```sh
bash deploy/dashboard/install.sh --apply
```

Save the printed backup path. The first run generates a dedicated random
credential in the stack's `.env`. Only its SHA-256 goes into Aurora's
`aurora.env`. Homepage receives the bearer through its environment. It is
visible to Docker administrators. Treat access to the Homepage configuration
and container as privileged. Do not reuse Lumi's token. Everyone who can
open the authenticated dashboard can see the playing titles.

Homepage uses HTTPS to the normal Aurora hostname through Docker's
host gateway. The existing service path stays internal. The installer
waits up to four minutes for Homepage health while the container adjusts
file ownership. It then checks five local icons and authenticated and unauthenticated
access to the dashboard API from inside Homepage. It does not pull images.
On failure it tries to restore the prior files and services. Read any
recovery message before retrying.

Sign in at the dashboard. Check the Overview and System tabs, the Store
link and the Store statistics card on desktop and mobile. Compare movie
and show totals with Aurora. Play and seek a title, wait for a refresh, and
check the title and time left if progress is available. Try direct playback,
a transcode and casting. Check for duplicate streams and return to idle.
Confirm unrelated cards and custom styling survived. Check that requests
to the API from outside still get 404.

Run the preview again. Expect no changes. Reapply after an older external
dashboard generator rewrites the configuration. It cannot restore unrelated
customizations deleted by that generator. Keep all setup source copies
current so rerunning setup does not restore the old Compose file.

## Roll back

Use the exact path the installer printed for this change. The rollback
checks the saved contents and refuses to overwrite subsequent edits. It
restores the three dashboard files (removing previously absent files),
icons, Compose and both environment files. It restarts affected services.
The updated Aurora binary can stay installed with the dashboard disabled.

```sh
bash deploy/dashboard/install.sh --rollback /root/dashboard-backup-REPLACE_ME
docker compose --project-directory /opt/mediastack ps homepage
systemctl is-active aurora.service
```

Check the original cards and playback. After an interrupted installation,
use the same rollback command first. If a file has changed since the
backup, inspect the difference privately and reconcile before retrying.
