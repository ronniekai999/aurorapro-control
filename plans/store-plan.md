# AuroraPro Control Phase 4: the Store
Ticket: https://app.clickup.com/t/1k5h4ze4j9p (S0 1k5h4ze5f6v done; S1 1k5h4ze5f6x, S2 1k5h4ze5f6y, S3 1k5h4ze5f6z)

Install containers from a catalog, from a page behind Tinyauth or from `stack` on the
server. Homepage stays the dashboard; Store apps show up on it through their labels.
Mockups: lab/mockups/project (Main, Review, Installed, Custom). Server layout: Store S0
(store-s0.tar.gz, Nov 28).

## What S0 showed (the layout the Store must fit)

- Compose projects: `mediastack` (docker-compose.yml + override; optional apps through
  COMPOSE_PROFILES in .env), plus `seerr`, `tinyauth`, `monitoring`, `lumi`, each its own
  project in its own folder.
- Caddy runs with `network_mode: host`: it reaches apps on host ports (127.0.0.1, or
  ADMIN_BIND for the arrs and SABnzbd), never by container name. The Caddyfile imports `/etc/caddy/apps/*.caddy` (= `caddy-apps/`), one
  file per app. Tinyauth is an inline `forward_auth 127.0.0.1:3010 { uri /api/auth/caddy }`;
  there is no `tinyauth` snippet. `caddy reload` keeps the old config when the new one is
  invalid.
- DNS: a wildcard record sends every `*.aurorapro.app` name to the server (checked: a random
  name resolves to the server; kuma/beszel have their own records), so new subdomains need
  no DNS change; Caddy gets the certificate itself.
- Real names: `DATA_ROOT` (/data), `APPDATA` (/srv/appdata), `STACK_TZ`, `PUID`/`PGID`.
  The mockup's `MEDIA_ROOT`, `TZ`, `./bazarr/config` and `reverse_proxy bazarr:6767` don't
  exist or wouldn't work.
- Dashboard: setup.sh's `services.yaml`, `stack`'s marked cards, and container labels
  (Seerr, Tinyauth, monitoring) all feed Homepage, which reads Docker through the stack's
  socket proxy. That proxy (`CONTAINERS=1`, `POST=0`) answers every GET under
  `/containers`, inspect (environments, the HOMEPAGE_VAR keys included), logs and file
  archives too, to any container on `mediastack_default`: the stack's exposure at S0.
  Once the socket-proxy PR is deployed, it's on a network only Homepage shares (decision
  log). AutoKuma (monitoring project) makes Uptime Kuma checks from `kuma.*` labels; Diun
  watches every image by default.
- `stack` knows four fixed apps (aurora, plex, dockge, vpn). setup.sh, run from outside
  /opt/mediastack, copies itself and `stack` there. Neither was in a repo.

## Shape

- **Engine** (`aurora-store`, Go, one module at the repo root, packages under `store/`,
  root on the server, systemd `aurora-store.service`): holds the catalog (Go data in
  `store/catalog`, checked by a test; nothing can be added at run time), reviews, installs, removes and undoes,
  one operation at a time. Listens on a Unix socket (`/run/aurora-store/store.sock`,
  root:<page group> 0660). Also the CLI `stack` hands catalog apps to.
- **Page** (same binary, `aurora-store page`, unprivileged container in its own `store`
  project): serves store.aurorapro.app behind Tinyauth, talks only to the socket. It can
  send "review / install / remove (undo) this catalog app with these settings", read
  status and activity, and save a key an app's tile needs; never an image, a path or a
  compose file.
- **What an install writes:** `/opt/mediastack/apps/<app>/compose.yaml` (its own compose
  project, joined to `mediastack_default` when it needs the arrs or a dashboard widget,
  like Seerr),
  `apps/<app>/.env` (0600, generated secrets and tile keys), `caddy-apps/<app>.caddy`
  (subdomain, Tinyauth, `reverse_proxy 127.0.0.1:<port>`), `/srv/appdata/<app>`.
  Homepage tile, widget and Uptime Kuma check come from the container's labels.
- **Install:** check → back up → write → validate (compose config; Caddy config with the
  new route) → pull → start → health check → reload Caddy → check the address answers
  (Tinyauth's redirect) → read the app's key for the tile → record. Any failure puts
  everything back. Remove and Undo stop and delete the container, take out its files and
  route, and keep `/srv/appdata/<app>`. The Store never deletes app data.

## Phases

### Phase R: the repo (Size: S)
Verified when: `ronniekai999/aurorapro-control` (private) holds the server's scripts
byte-for-byte as they are on the live server, plus this plan; CI runs.
Files: `server/{setup.sh,stack,docker-compose.yml,Caddyfile}`, `plans/store-plan.md`,
`README.md`, `.github/workflows/ci.yml`, `CLAUDE.md` (the review rule).

#### Step R.1: create the repo and import (Size: S)
- Acceptance: files match the live server's (S0's copies had 14 lines redacted, restored
  here); no secret, .env, login file or backup goes in; README says the server copy came
  first.
- Verification: `sha256sum` of each on the server against the repo's; a secret scan of
  the tree.
- Test seams: none (import).
- Blocked by: none.

### Phase S1: the engine and `stack`, Bazarr end to end
Verified when: on the server, `stack install bazarr` prints the review, installs on
"yes", https://bazarr.aurorapro.app asks for the Tinyauth login and then shows Bazarr,
its tile shows numbers, Uptime Kuma gets its check, and `stack undo` takes it all back
out, leaving /srv/appdata/bazarr and apps/bazarr/.env (its key).
Files: `go.mod`, `store/{catalog,stack,render,engine,api}`, `cmd/aurora-store`,
`server/stack`, `deploy/`.

#### Step 1.1: catalog format and rendering (Size: S)
- Acceptance: a catalog entry (Go data: name, image, container port, host port, networks,
  volumes, env, health check, login kind, tile widget, key source, risk notes; every entry
  passes `App.Check`) renders a compose file, a Caddy route and labels; settings (subdomain, dashboard group, Kuma check) are
  validated (subdomain pattern; reserved and taken names refused).
- Verification: `go test ./store/...` (golden files for Bazarr's compose and route).
- Test seams: `catalog.App.Check`; `render.Compose` and `render.Caddy` with a fixed
  stack environment.
- Blocked by: R.1.

#### Step 1.2: review (Size: M)
- Acceptance: a review lists every file it would write with its diff, every check
  (port free, name free, subdomain free, not installed, compose config valid, Caddy
  config with the route valid), and a hash; nothing the server serves changes (its
  scratch copies, in the engine's state folder and `caddy-apps/.aurora-store-check/`,
  are removed after, and Caddy's `*.caddy` import doesn't reach that subfolder).
- Verification: `go test ./store/...`; on the server `stack review bazarr`.
- Test seams: `engine.Review` over a temp stack folder and a fake command runner.
- Blocked by: 1.1.

#### Step 1.3: install, remove, undo, journal (Size: M)
- Acceptance: install refuses when the server changed since the review (hash); each step
  is journaled with the files it backed up; a failure at any step restores the state
  before it (proven by a fault at every step); remove/undo leave app data; one operation
  at a time; an interrupted run is finished or put back at the engine's next start.
- Verification: `go test -count=1 ./store/...` including the fault matrix; mutation check.
- Test seams: `engine.Install` / `engine.Remove` with the fake runner and temp folders.
- Blocked by: 1.2.

#### Step 1.4: on the server (Size: M)
- Acceptance: `deploy/install.sh` installs the engine (binary out of the image,
  `aurora-store.service`, socket); `stack list` shows catalog apps and `stack install`,
  `remove`, `undo` hand them to the engine; Bazarr's key is read from its settings
  into `apps/bazarr/.env` and its tile shows numbers.
- Verification: install on the server, the S1 check above.
- Test seams: engine socket API (httptest over a Unix socket); `stack` with a fake engine.
- Blocked by: 1.3.

### Phase S2: the Store page
Verified when: Bazarr is installed and undone from store.aurorapro.app, with the review,
the live steps and the Installed screen as mocked, and the dashboard's Store tile shows
the counts.
Files: `store/internal/page`, `deploy/` (store project, `caddy-apps/store.caddy`).

#### Step 2.1: page skeleton (Size: M)
- Acceptance: unprivileged container with only the socket mounted; Tinyauth in front
  (Caddy forward_auth) and the page refuses requests without Tinyauth's user header;
  CSRF token and Origin check on every POST; Catalog and app screens in the HUD look.
  The engine answers `recover` and `abandon` only to root (`SO_PEERCRED` uid 0, or a
  root-only socket of their own), once the page's group can open the socket.
- Verification: `go test ./store/internal/page/...`; screenshots against the mockups.
- Test seams: page handlers with a fake engine client.
- Blocked by: 1.4.

#### Step 2.2: review, install, installed, undo (Size: M)
- Acceptance: settings form → review (files, diffs, checks) → Install with the live steps
  and log → Installed (open, see on dashboard, undo, key entry where the app needs one).
- Verification: tests; install and undo Bazarr from the page on the server.
- Test seams: page handlers with a fake engine; engine socket API.
- Blocked by: 2.1.

#### Step 2.3: installed list, activity, dashboard tile (Size: S)
- Acceptance: Installed and Activity tabs read the engine's records; a summary endpoint
  feeds the Store tile on the dashboard (installed and catalog counts).
- Verification: tests; the tile on dash.aurorapro.app.
- Test seams: page handlers; summary JSON.
- Blocked by: 2.2.

### Phase S3: Speedtest Tracker and Dozzle
Verified when: both install from the page with tiles; Speedtest Tracker tests once a day;
Dozzle shows logs and can't stop or start anything.

#### Step 3.1: Speedtest Tracker (Size: M)
- Acceptance: generated app key in its `.env`; a test once a day at a quiet hour; its
  first login set safely (no default password left in place); its API token typed into
  the Store page feeds the tile.
- Verification: tests; install from the page; first scheduled result.
- Test seams: catalog render; engine secret generation.
- Blocked by: 2.3.

#### Step 3.2: Dozzle (Size: S)
- Acceptance: reads Docker through the monitoring project's read-only proxy (no raw
  socket), actions off, Tinyauth only; the review says it can read every container's
  logs and settings, environments (API keys) included, or it gets a narrower proxy of
  its own.
- Verification: tests; install from the page; stop/start not offered.
- Test seams: catalog render.
- Blocked by: 2.3.

## Decision log
| Decision | Chosen option | Why |
| --- | --- | --- |
| Code home | New private repo aurorapro-control (Nov 28) | The server's scripts aren't versioned anywhere and the Store changes `stack` |
| Undo | The Store's own change journal, not git (Nov 28) | /opt/mediastack holds .env, login files and Lumi's keys; git there needs a perfect ignore list forever |
| Tile numbers | Yes: Bazarr's key read from its settings, Speedtest Tracker's token typed into the page; keys in the app's own 0600 .env (Nov 28) | Mockup; keeps keys out of the main .env and the chat |
| Speedtest schedule | Once a day (Nov 28) | Up to ~20 GB per test on 10 Gbps; traffic cap unknown |
| Store v1 scope | Catalog installs with review and undo; paste-your-own, updates, moving existing apps later (Nov 27) | Decided with Lumi Phase 4 ordering |
| Who installs | The page picks catalog apps; a root engine on the server does the work (Nov 27) | A bug in the page can't run arbitrary containers |
| First apps | Bazarr (S1), Speedtest Tracker and Dozzle (S3) (Nov 27; Bazarr moved to S1 so S1 is proven end to end) | |
| Access | Every Store app behind Tinyauth in v1 (assumed Nov 28, not corrected) | Dozzle has no login; one door for all admin apps |
| Addresses | Subdomains (assumed Nov 28) | Wildcard DNS already exists; not every app supports a sub-path |
| App data | Never deleted by the Store (assumed Nov 28) | Matches `stack remove` |
| Socket proxy | Its own network shared with Homepage only, in its own PR, deployed before Bazarr is installed (Nov 28); a stack change, not the Store's (the Never line holds for the Store) | It answers every read under /containers (Homepage's API keys, tile keys in labels) to every app on the stack's network; an allowlist would still show labels |

## Not yet specified
- S1: Bazarr's health endpoint and where the linuxserver image keeps its key
  (`/config/config/config.yaml` per its docs): check against the image in 1.1.
- S3: Speedtest Tracker's settings for the first admin and the schedule, and Dozzle's
  needs from the Docker proxy (info and events): check at 3.1/3.2.
- S2: anything visual the mockups don't show: fog, settled at 2.1.
- S3: Homepage reaches a tile's widget by container name on `mediastack_default`, so
  Speedtest Tracker joins it for its tile though it needs no arrs; through its address
  the API sits behind Tinyauth.

## Always / Never
- Always: catalog apps only; Tinyauth in front; 127.0.0.1 ports; back up before writing;
  prove each step or put everything back; print and log names, never secret values;
  an independent Opus review before each PR ships (the one exemption is in CLAUDE.md).
- Never: let the Store change the main Caddyfile, docker-compose.yml or .env; give a
  Store app the raw Docker socket; take an image, path or compose text from the page;
  run two operations at once; delete app data.

## Progress
| Phase | Status |
| --- | --- |
| S0 layout | Done (Nov 28) |
| R repo | Done (PR #1) |
| Socket proxy on Homepage's own network | Done (PR #3), deployed Nov 28 |
| S1 engine + stack + Bazarr | Done (PR #2), deployed Nov 28: Bazarr installed, undone and reinstalled on the server |
| S2 page | Not started |
| S3 Speedtest Tracker, Dozzle | Not started |
