# AuroraPro Control Phase 4: the Store
Ticket: https://app.clickup.com/t/1k5h4ze4j9p (S0 1k5h4ze5f6v, S1 1k5h4ze5f6x and S2 1k5h4ze5f6y done; S3 1k5h4ze5f6z deployed Nov 29, its first scheduled Speedtest Tracker test due Nov 30)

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
- **Page** (`aurora-store-page`, its own binary and sandboxed systemd service; see
  Phase S2): serves store.aurorapro.app through Caddy and Tinyauth, talks only to the
  engine's socket. It can send "review / install / remove (undo) this catalog app with
  these settings" (and, for an app that needs it, its first admin's password, typed at
  install: 3.1), read status and activity, and save a key an app's tile needs; never
  an image, a path or a compose file.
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
Files: 2.0: `server/Caddyfile`, `server/stack` (its plex and dockge routes),
`store/render` (Store routes), the server's other route files brought into
`server/caddy-apps/`; 2.0b: `server/docker-compose.yml`, the monitoring project's compose
brought into `server/monitoring/`, `server/proxies_test.go`; 2.1 to 2.3:
`cmd/aurora-store-page`, `store/page`, the engine's socket and peer check (`store/api`,
`cmd/aurora-store`), `Dockerfile`, `deploy/` (the page's unit and route, install.sh).

How the page is built (decided Nov 28, see the decision log):
- What it shows: the Store's own catalog apps only, with the mockup's Catalog, Review,
  Installed and Activity screens. Left out until they exist: anything the engine can't
  do (the Updates tab, "Paste your own compose", the "own login only" choice, "Choose
  another folder", Manage, category filters and Recommended). Every app is behind
  Tinyauth and uses the stack's `DATA_ROOT`, so those two aren't settings.
- What it is: a Go program (`aurora-store-page`), standard library only: `html/template`,
  CSS and a little JavaScript embedded, no build step. It runs as a systemd service under
  its own system user, sandboxed (`ProtectSystem=strict`, `NoNewPrivileges`, no Docker
  socket, `RestrictAddressFamilies=AF_UNIX`), in the `aurora-store` group so it can open
  the engine's socket (0660 root:aurora-store). It asks the engine only what the Store
  invariant lists.
- Who reaches it: the page's only socket is one systemd makes for it
  (`aurora-store-page.socket`: root's, 0600) in `/var/lib/aurora-store-page/sock/`, a
  folder that stays root's (0755, as Docker made it) and is mounted read-only into
  Caddy's container and nowhere else, so only Caddy (as root) and root can connect: no
  port, no shared key. The page gets the socket already listening and writes nowhere
  (2.1 review). Caddy serves `store.{$DOMAIN}` (route `caddy-apps/store.caddy`,
  written by install.sh, not the engine) inside one `route` block: remove every
  `Remote-*` header the browser sent and its `Connection` header (the headers it names
  would be dropped on the way to the page, Tinyauth's among them), Tinyauth's
  forward_auth with `copy_headers Remote-User Remote-Email Remote-Sub Remote-Groups`,
  a 403 for any request then carrying `Remote-Sub` or `Remote-Groups`, remove
  Tinyauth's cookie, then `reverse_proxy unix//…`; responses default to
  `X-Frame-Options: DENY` and `frame-ancestors 'none'`, Caddy's own errors included.
  (In a plain Caddyfile `forward_auth` sorts before
  `request_header`, so the order needs the `route`; and Caddy 2.10.0 to 2.11.1 pass a
  browser's `Remote-User` through when Tinyauth answers without one, GHSA-7r4p-vjf4-gxv4.
  The server runs 2.11.9.) This rests on 2.0 and 2.0b, both deployed Nov 28: Caddy's
  admin API is off localhost and the Docker proxies no longer hand out container files.
  Without them, any host process could rewrite this route or copy Ronnie's Tinyauth
  session. Trusted still: root; the two containers that hold the raw Docker socket
  (`socket-proxy`, `mon-socket-proxy`; checked Nov 28); Homepage, whose proxy shows it
  every container's environment; and uid 999 (`media`), which owns Tinyauth's files. The
  `docker` group's members could use the raw socket: on Nov 28, once `lumi-ops` was
  removed, `getent group docker` listed none (users with it as their primary group
  weren't checked then; CLAUDE.md has the full check).
- Who may use it: only the Tinyauth names in the page's settings (Ronnie's, typed on the
  server at install); any other name, or none, gets a 403. Tinyauth's `Remote-User` is
  the same for local, LDAP and OAuth logins, so this needs local users only. The server's
  Tinyauth (v5) has no OAuth or LDAP setting (checked Nov 28). install.sh checks that
  again by setting names, and the engine does too, at its start and every hour,
  answering the page nothing while one is there or it can't tell (2.1 review). The
  route (and the page) refuse a request carrying `Remote-Sub` (sent only for OAuth) or
  `Remote-Groups` (LDAP and OAuth; Tinyauth `proxy_controller.go`), but Tinyauth leaves
  both out when they're empty (an LDAP user in no group, an OAuth login with neither),
  so that check can't see every such login: the settings check is the one that holds.
- Settings: a root-only file the unit reads with `LoadCredential=` (allowed names, the
  token key); the page never sees the file itself. The page runs as a static system user
  (not `DynamicUser=`), which install.sh creates. Its socket folder
  `/var/lib/aurora-store-page/sock` was made by Docker (root, 0755) when 2.0 recreated
  Caddy; it stays as it is, and is never removed and remade, since Caddy's bind mount
  would keep the old one.
- Forms: every POST needs the page's own Origin and a token: HMAC of the signed-in name
  and the day (today's or yesterday's, so a form left open past midnight still works),
  with the key from the settings; a GET never changes anything. Every
  response the page writes says `Content-Security-Policy: frame-ancestors 'none'` and
  `X-Frame-Options: DENY`, and the route adds both to any response without them
  (Tinyauth's, Caddy's own). A Tinyauth session stolen from the browser is still Ronnie,
  as it is for every admin app; 2.0 keeps the apps behind Caddy from seeing it.
- The engine: its socket becomes 0660 root:aurora-store. It reads the caller's uid
  (`SO_PEERCRED`): root may call every route, the page's user (`aurora-store-page`,
  resolved at start) only the page's list (catalog, groups, installed, review, install,
  remove, ops, activity, and the tile key in S3), and any other caller nothing (2.1
  review), so a future root-only route isn't the page's by default. Each op records who
  started it (root or the page, and the Tinyauth name the page passes: at most 64
  letters, digits and `._@-`, kept for the record only). The review's scratch copy of
  the Caddy routes moves to a 0700 folder.
- Live steps: the page polls the op's status and log once a second while it runs.
- The Store tile: a card in "Run the server" that install.sh adds to Homepage's
  `services.yaml` between markers, the way `stack` adds its cards. Its `customapi` widget
  reads `https://store.{$DOMAIN}/api/summary`, an exact path Caddy serves without
  Tinyauth (still stripping `Remote-*` and `Connection`, and dropping every cookie) for
  GET only, that answers two counts and nothing else; the page exempts only
  `GET /api/summary` (and HEAD, the same) from the name check, and keeps the counts
  30 s. The counts are public by choice (Ronnie, Nov 28).

#### Step 2.0: Caddy's admin API and Tinyauth's cookie (stack, Size: M)
- Acceptance: the Caddyfile's global options move the admin API to
  `unix//run/caddy-admin.sock` inside Caddy's own container (not a mounted folder), so
  no host process can read or change Caddy's config; `caddy reload --config …` (the
  engine's and `stack`'s) still works, reading the address from the config. Every site
  but Tinyauth's own (`tinyauth.caddy`) strips every cookie whose name starts with
  `tinyauth-` (Tinyauth v5 names them `tinyauth-session-<id>` and `tinyauth-oauth-<id>`,
  from the app URL's host; a regex on the prefix survives an upgrade) before passing a
  request on, and keeps each app's own cookies: the main Caddyfile, `stack`'s plex and
  dockge routes, Store routes (`store/render`), and the server's other route files
  (`plex.caddy`, `seerr.caddy`; `_about.caddy` is comments only and serves no site),
  which come into `server/caddy-apps/` first (proven by
  their sha256; CLAUDE.md's `server/` section gains their deploy rule, and says that
  re-running the installers that wrote them would undo the strip). Bazarr's installed
  route is renewed by an undo and reinstall. Caddy's
  container gets `/var/lib/aurora-store-page/sock` mounted read-only (empty until 2.1).
  Known gap: kuma.aurorapro.app and beszel.aurorapro.app point at the AlertNotify server,
  whose proxy still receives the domain-wide cookie.
- Deploy: stop aurora-store; copy the Caddyfile, compose file and route files; recreate
  Caddy once (`up -d --force-recreate caddy`): a reload in between would dial the new
  admin socket before it exists. Nothing on the server uses :2019 (searched Nov 28).
- Verification: `caddy validate` on every profile set; the engine's, render's and
  `stack`'s tests; on the server: nothing listens on 2019, `stack` and the Store still
  reload Caddy, every site still opens, an app sees no `tinyauth-` cookie.
- Test seams: config validation; render goldens; the deploy steps' checks.
- Blocked by: 1.4.

#### Step 2.0b: the Docker proxies (stack, Size: M)
- Acceptance: no host process can read a container's environment, files or logs through
  a Docker proxy. Both proxies become wollomatic/socket-proxy, which refuses any method
  or path not allowed (patterns are anchored; each takes an optional `/v1.NN` prefix):
  - `mon-socket-proxy` (published on 127.0.0.1:2376 for the Beszel agent; every caller
    there comes from the bridge gateway, so the path list is the only control) allows
    GET for what AutoKuma, Diun and the Beszel agent call: `/containers/json`,
    `/containers/<id>/stats`, `/images/<reference>/json` (Diun inspects by full
    reference, slashes included; only inspect ends in `/json`), `/info`, `/version`,
    `/_ping`. Not container inspect, `/archive`, `/export`, `/logs`, `/attach` or
    `/images/…/get`. No segment of `<id>` or `<reference>` may start with a dot, so no
    `..` can turn an allowed path into another (the proxy matches the decoded path).
  - `socket-proxy` allows GET from Homepage only (`-allowfrom`) for what Homepage calls:
    `/containers/json`, `/containers/<id>/json` (its status dots), `/containers/<id>/stats`,
    `/version`, `/_ping`.
  Both run with `-listenip=0.0.0.0` (inside their containers; the default is 127.0.0.1),
  read-only, with no capabilities and `no-new-privileges`, as root (built: see the
  decision log), from the image pinned by digest; both also allow `HEAD /_ping`, which
  Docker clients try first. Pinned by `server/proxies_test.go`, which also refuses any
  other setting on the two services (environment, entrypoint, labels, mounts, ports,
  and the YAML merge keys, anchors and quoted keys that could carry one) and any service
  but Homepage on `dockerproxy`. The Beszel agent reads the hub's key from a file
  (`KEY_FILE`), so the repo's copy of the monitoring compose is the live file byte for
  byte once deployed.
  The monitoring compose comes into `server/monitoring/` first (proven by its sha256),
  and CLAUDE.md's `server/` section gains its deploy rule (its own project and
  config-hash check). Labels, commands and mounts in the container list stay readable to
  host processes (Bazarr's tile key among them), as do the apps' own 127.0.0.1 ports.
- Verification: on the server, Beszel's container stats, AutoKuma's checks, Diun's watch
  and Homepage's container list and status dots still work; from the host, inspect,
  archive and logs through either proxy are refused; no host process outside a container
  runs as `media`, and no container but Tinyauth mounts `/srv/appdata/tinyauth` or a
  folder above it. Expected and not a failure: Beszel's container info and logs views
  stop working, and Diun skips a container whose newer image is pulled but not yet
  applied ("Cannot inspect container image reference").
- Test seams: the deploy steps' checks; the proxies' refusal logs.
- Blocked by: 2.0.

#### Step 2.1: page skeleton (Size: M)
- Acceptance: the page runs as above (unit, user, sandbox, socket, route, allowed names,
  Origin, token and framing headers) and shows the Catalog and an app's screen in the
  HUD look; the engine's socket group, the peer allowlist and who started each op.
- Verification: `go test ./...` (page handlers with a fake engine; the engine's peer
  check); screenshots against the mockups; on the server, the page at
  store.aurorapro.app, and a 403 for a missing or other name.
- Test seams: page handlers with a fake engine client; the engine's socket API.
- Blocked by: 2.0b.
- As built (PR #9; the decisions it needed are in the log, marked 2.1):
  - Engine: socket root:aurora-store 0660 (root's alone, 0600, if the group is missing);
    each connection's uid read with `SO_PEERCRED` (`api.ConnContext`); the routes are
    one table with a `page` mark. Root gets every route; the uid of `-page-user`
    (`aurora-store-page`, resolved at start) gets the marked ones, while the Tinyauth
    gate is open; any other uid gets 403. The gate: `api.Tinyauth` reads Tinyauth's
    settings by name (Docker templates that print names only) before the engine
    serves and every hour (2.2: within a minute again after any check that couldn't
    tell, and right before a page install or remove, failing closed); an OAuth or
    LDAP setting, a config file, or no answer closes it, and the page's routes answer 503 with reason `page_off` (one log line
    per change, naming the setting, never a value). `engine.Who` on every op (`by`:
    root, or the page with its uid and the Tinyauth name from the request's `user`
    field); a page install or remove without a valid name is a 400. The op's log says
    "from the Store page" or "from the command line", never the name; `aurora-store
    status` shows it. The review's `caddy-apps/.aurora-store-check/` is 0700, its files
    0600. `-y` and `-yes` (one dash or two) under install, remove and abandon.
  - Page: `cmd/aurora-store-page`, `store/page` (templates, CSS, `app.js` for the
    catalog's search, Orbitron/Outfit/JetBrains Mono woff2 under the SIL OFL, all
    embedded). Screens: Catalog (one section, "All apps"; each card's button reads
    "Details" until 2.2), an app's page (what it can reach, good to know, and an
    Install panel with the install's settings and, until 2.2, the `stack` commands to
    run), the empty catalog, two 404s, the engine-down 503, the switched-off 503 (the
    gate closed), and the 403 refusals; a phone width. The nav has Catalog only until
    2.3. Its request log quotes paths.
  - Settings `/etc/aurora-store-page/settings` (root 0600; `domain`, `dashboard`,
    `allow`, `token_key`), handed over by `LoadCredential`; the page's Origin is
    `https://store.<domain>`. Socket `/var/lib/aurora-store-page/sock/page.sock`, made
    by `aurora-store-page.socket` (root 0600) and handed to the page.
  - Route `deploy/store.caddy`, pinned by `store/page/route_test.go` and run in a real
    Caddy by `TestTheRouteThroughARealCaddy` (when `STORE_CADDY` names one); written by
    install.sh into `caddy-apps/store.caddy` after a scratch copy validates, put back
    if Caddy refuses the reload.

#### Step 2.2: review, install, installed, undo (Size: M)
- Acceptance: settings form (address, dashboard group, Uptime Kuma check) → review
  (files, content, checks, risks) → Install with the live steps and log → Installed
  (open, see it on the dashboard, undo).
- Verification: tests; install and undo Bazarr from the page on the server.
- Test seams: page handlers with a fake engine; engine socket API.
- Blocked by: 2.1.
- As built (the decisions it needed are in the log, marked 2.2):
  - Page routes: `POST /apps/<id>/review`, `POST /apps/<id>/install` (303 to the op's
    page), `GET /apps/<id>/undo` (the confirm), `POST /apps/<id>/remove` (303 to the
    op's page), `GET /apps/<id>/ops/<op>` and `GET /apps/<id>/ops/<op>/status` (JSON).
    Each POST passes the 2.1 checks first (an allowed name, the page's Origin and
    token); no GET asks the engine for a review, install or remove. The page's
    `Engine` is the invariant's list: catalog, installed, groups, review, install,
    remove, an op, the activity.
  - Screens, in the HUD look (screenshots in the PR): the settings form with the
    review's placeholder, a form whose fields are wrong, a passing review, a review
    whose checks fail, the live steps, the installed screen, the installed app's page,
    the undo's confirm, the undone screen, a failed install and a failed undo with
    their put-backs, a put-back that failed (the server's commands), another op
    running, the app's page while its own op runs, the engine refusing, no answer to
    an install, an undo whose install changed since its confirm, and the page
    switched off (a setting found, and can't tell). At a phone's width: the catalog,
    the settings form, both reviews, the live steps, the installed and undone
    screens, the undo's confirm, the failed install and undo, another op running,
    the engine refusing and the page switched off.
  - Engine (the 2.1 review's follow-ups): the Tinyauth gate checks again within a
    minute after any check that couldn't tell (Watch's own, or the one before a page
    op, which wakes it), and every hour otherwise. The check right before a page
    install or remove runs on the engine's lifetime with its own minute, so a page
    that leaves can't cut it short, and only a check that found local users only lets
    the op run (503 `page_off` otherwise). Checks run one at a time. Any
    `(TINYAUTH_)?LDAP_` setting counts, and a test runs install.sh's name patterns
    over the same names as the engine's; Docker's stderr is no longer read as setting
    names; `/v1/installed` gives each app's address, settings folder and install op.
    install.sh's Tinyauth users template takes the whole value after the first `=`
    (a value with another `=` in it lost the names after it), with a test.
  - Tests: the page against a fake engine (each screen, each refusal, the forms'
    checks, GETs that change nothing, log lines with no name or engine words), and
    against the real engine over its socket (review, install with the live steps,
    undo, an undo of another install refused, reinstall with the settings kept, a
    failed install put back, Tinyauth's re-check stopping an install), with the
    caller's uid stubbed there (`SO_PEERCRED` is tested in `store/api`); in Chrome,
    the script following an op to its result.

#### Step 2.3: installed list, activity, dashboard tile (Size: S)
- Acceptance: Installed and Activity tabs read the engine's records; `/api/summary`
  feeds the Store tile on the dashboard (installed and catalog counts).
- Verification: tests; the tile on dash.aurorapro.app.
- Test seams: page handlers; summary JSON.
- Blocked by: 2.2.
- As built (branch `s2-3`; the decisions it needed are in the log, marked 2.3):
  - Nav: Catalog, Installed and Activity, each with its count (the catalog's apps, the
    engine's installed records, the ops the Activity tab lists) on every screen that
    read the catalog; the 504 ("didn't say whether it started") shows the first two,
    read before it sent the op, and asks nothing more. An op's page sits under Activity,
    as the mockup's installed screen does. The page reads the activity once a request.
  - `GET /installed`: a card per installed record (the catalog's name, summary and
    badge when it has the app), with its address, group, Uptime Kuma check, settings
    folder and install date (a link to the install's op page), Open, and Undo (to the
    undo's confirm). A record whose app the catalog no longer has is listed with
    no Undo button, saying the Store can't undo it (neither can `stack undo`). An
    empty state.
  - `GET /activity`: the engine's 50 newest ops, newest first: kind and app, its op ID,
    its state in words, where it was started from ("Store page", "Command line", or
    "Not recorded" for ops before 2.1), when and how long it took, and a link to its op
    page (catalog apps and the engine's op IDs only). Never the Tinyauth name. A table
    on a desktop, a block per op at a phone's width; an empty state.
  - `GET /api/summary` (`store/page/summary.go`): `{"installed":N,"catalog":N}`, served
    before the name check and by no route of the mux, for GET and HEAD of exactly that
    path as sent (a query is ignored); every other method or path keeps every check.
    Kept 30 s (a failure too: 503 with a fixed body), one engine read at a time on its
    own 15 s bound. Logged by its path like any request.
  - Route `deploy/store.caddy`: after dropping `Remote-*` and `Connection`, an
    `@summary` matcher (`method GET`, `path /api/summary`, and the request-target
    exactly `/api/summary` as sent) drops every cookie and goes to the page; everything
    else goes on as before. `path` alone would also take other cases, escapes, doubled
    slashes and dot segments; those, and the path with a query, go to Tinyauth (pinned
    by `TestTheRouteThroughARealCaddy`).
  - install.sh: the card (`# aurora-store:tile begin`/`end`), first in "Run the
    server" at its cards' indent (install-dashboard.sh nests the group under "Apps"),
    else a new top-level group as `stack` makes one; backed up to
    `/var/backups/aurora-store/` first (root's copy, 0600, whole before it can be put
    back), read and written through the file as its folder's owner (`setpriv`; its
    owner and mode stay; a plain file of at most 1 MiB, read within 30 s; a link, a
    file its folder's owner doesn't own, or a folder of root's others may write in
    is left alone), brought up to date on a re-run (or left as it is), put back if the write
    doesn't come out as meant; tested by cutting its functions out, as
    `read_settings` is.
  - The 2.2 follow-ups: the engine reads its held ops before and after the journal (an
    install just starting no longer reads as interrupted to another reader); the 504's
    count; no form may carry `rel="noreferrer"` (CLAUDE.md, `browser_test.go`); CI's
    browser step needs the test's PASS line, without a pipe; Chrome's `WaitDelay`; the
    referrer `<meta>` matched whatever its attributes' order and quoting; the browser
    test also needs a 200 from the live steps' status poll.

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
- As built (branch `s3-1`; the decisions it needed are in the log, marked Nov 29 and 3.1):
  - Catalog (`store/catalog/speedtest.go`): LinuxServer's
    `lscr.io/linuxserver/speedtest-tracker:latest`, container port 80 on 127.0.0.1:8765,
    in "Run the server", behind Tinyauth with its own login on top; on
    `mediastack_default` only so Homepage reaches its widget by name, and its review
    says so (`StackNetworkFor`). Its settings folder (`/config`) holds its SQLite
    database. Environment: `DB_CONNECTION=sqlite`, `PRUNE_RESULTS_OLDER_THAN=0` (kept
    forever), no `SPEEDTEST_SERVERS` (the nearest), `ADMIN_NAME=Admin`,
    `ADMIN_EMAIL=admin@example.com`, `APP_URL` its own address, `SPEEDTEST_SCHEDULE=30
    4 * * *` and `DISPLAY_TIMEZONE`, and `FILE__APP_KEY` (and, for its first start
    only, `FILE__ADMIN_PASSWORD`) naming its secret files, mounted read-only from
    `apps/speedtest-tracker/secrets/`. Health `/api/healthcheck` (no login; public for
    Uptime Kuma).
    Its widget: `type: speedtest`, `version: 2`, `key: ${STORE_TILE_KEY}`, by container
    name, in once a key is saved. New catalog fields, each checked by `App.Check`:
    `AddressVar`, `Schedule`, `KeyVar`, `FirstLogin`, `StackNetworkFor`,
    `Widget.Version` and `Widget.Typed` (a key typed on the page; a widget has exactly
    one source for its key).
  - The schedule (render `ScheduleZone`): Speedtest Tracker reads its cron in
    `DISPLAY_TIMEZONE` (its `CheckForScheduledSpeedtests`, falling back to `TZ`). When
    `STACK_TZ` is Indianapolis, or a zone whose clock reads the same at every hour from
    2026 to 2036 (New York, Detroit, Toronto, US/Eastern), the container's `TZ` and
    `DISPLAY_TIMEZONE` are `STACK_TZ` and the cron is `30 4 * * *`, as decided.
    Otherwise both are `America/Indiana/Indianapolis`: setting `TZ` alone, as the
    decision put it, wouldn't move the job, since `DISPLAY_TIMEZONE` (decided as
    `STACK_TZ`) is what the app reads it in, so in that case it shows its times in
    Indianapolis's too. The server's `STACK_TZ` is setup.sh's default, Indianapolis
    (the runbook prints it), so the first branch is the one that runs there.
  - The app key (the "engine secret generation" seam, `Engine.Rand`): `base64:` and
    32 random bytes, written into `apps/speedtest-tracker/secrets/app_key` (the folder
    root's 0700, the file 0600, no line break) at the first install, or whenever it's
    missing; never changed after, never in a review (which says "generated at its first
    install and never changed after; not shown"), a log line, an op's record or log,
    the compose file or the container's settings. It's mounted read-only at
    `/run/store-secrets/app_key`, and LinuxServer's init (`init-envfile`, a dependency
    of `init-os-end`, before the image's own init and services) copies it, as root,
    into the container's `APP_KEY` at every start; it keeps a trailing newline, so the
    file has none. An undo keeps the secrets folder, so a reinstall keeps the key. A
    failed first install puts the new key back (removes it) unless the app had made
    its database by then: then it's kept (`remove_key`), since what the app stored
    needs it, and the next install uses it.
  - The first admin's password: the review asks for it (`Review.FirstAdmin.Ask`) when
    the settings folder holds no database yet (`database.sqlite`, a non-empty regular
    file): a new folder, or one a first install left before the app made its database
    (the Store never deletes it). The page's review then has a password field, typed
    twice, on its Install form (never the settings form): 12 to 128 characters, no
    control characters, not wrapped in a pair of the same quote mark (Laravel's
    `env()` drops them), checked by `catalog.CheckAdminPassword` on the page and in
    the engine. A refusal draws the review again (asked afresh), the field empty, with
    a notice up top and the focus on the field. It goes with the install request
    (`api.Request.Password`), and the engine writes it, as typed, into
    `apps/speedtest-tracker/secrets/admin_password` (0600). The compose file the
    install starts the app with mounts it and names it in `FILE__ADMIN_PASSWORD`; once
    the app answers and its database is there, the engine starts it again without
    them (in the tile's restart when a kept key turns the tile on), so no running
    container holds the password, and an install whose first start made no database
    is put back. `docker compose config` of that first compose file shows paths only
    (`TestComposeShowsTheSecretsFilesNeverTheirValues`, with `STORE_COMPOSE` naming
    Docker). On a folder with its database: no field, no mount, and the engine refuses
    a password. The op records `admin: typed` or `kept` (never the password) for the
    done screen, which says to sign in at the app as admin@example.com with the
    password just typed, to change both in the app if he likes, and where each secret
    is: the password's copy in `secrets/admin_password`, used only for its first start,
    and its key beside it. The command line (`stack install speedtest-tracker`)
    reviews, then refuses an install that needs the password, pointing to the page; on
    a kept folder it installs.
  - The tile key: on the installed app's page, a "Tile key" form (a password field and
    Save) with the page's Origin and token checks, naming the install it was drawn
    for. It starts the engine's `tilekey` op (`POST /v1/tilekey`, marked for the page;
    the Tinyauth check runs before it, as before an install): the op checks the key
    opens `/api/v1/results` (the Read Results ability) on 127.0.0.1:8765 with
    `Authorization: Bearer` before anything changes (a refused key changes nothing);
    backs up the `.env` and writes `STORE_TILE_KEY` into it; puts the widget's labels
    in the compose file (and `tile: true` in the record) when they weren't; brings the
    container up again; checks its health and the key again. Journaled, one at a time,
    put back on a failure, or at the next start after a crash (the container brought
    up again last, with the files as they were). The key is never echoed, re-rendered,
    logged or journaled in an op's record or log; it lives in the `.env` and in the
    container's `homepage.widget.key` label (which both proxies' container lists
    show); one typed on the page is 16 to 256 of `A-Za-z0-9|._~+/=-` (trimmed), in a
    field with `autocomplete="one-time-code"`, so the browser doesn't offer the app's
    saved password. An install whose kept `.env` holds a key turns the tile on at once when
    the key still opens the API (a warning otherwise). The Installed card says "Tile
    numbers: On" or "Waiting for its Tile key". Bazarr's key is still read from its
    settings.
  - Times: the engine's `/v1/groups` answer gains `time_zone` (`STACK_TZ`, a zone
    name); the page keeps it 10 minutes (a failure a minute) and shows every time it
    prints in it, named: "29 Nov 2026, 11:27 PM EST" on the Installed and Activity
    tabs, the app's page, an op's page and the running op's notice, and an op's log
    stamps (the engine's UTC `HH:MM:SS`, read on the op's date) as "11:27:05 PM", with
    the zone named under the log. UTC, labelled "UTC", when it can't tell. The page
    embeds the tz database (`time/tzdata`).
  - The 2.3 review's follow-ups: install.sh's store_tile refuses before writing when
    the card would take `services.yaml` past 1 MiB (L7); in a folder of root's, writes
    only when every folder above it, up to `/`, is root's, not a link, and not writable
    by group or others (N3); runs its children with `env -i` and a minimal PATH, under
    `setsid -w`, stdin from their file only, no stderr (N5; CI installs util-linux's
    setsid). `GET /api/summary` writes no line a request: one that read the engine or
    failed is logged at once, with how many were answered from the kept counts since
    the last line; those are logged at most once a minute (L1).
  - Tests: the catalog's entry and validators; render goldens for its files and the
    schedule's zones; the engine's key, password, review and tile key op (a crash at
    each step, failures after the restart), and that no secret reaches a log line, the
    review or the journal's records; the API's routes and refusals; the page's forms,
    refusals, done screens and times; the flow through the real engine; Chrome sending
    the password and tile key forms; store_tile's new guards; the summary's log.

#### Step 3.2: Dozzle (Size: S)
- Acceptance: reads Docker through the monitoring project's read-only proxy (no raw
  socket), actions off, Tinyauth only; the review says it can read every container's
  logs and settings, environments (API keys) included, or it gets a narrower proxy of
  its own.
- Verification: tests; install from the page; stop/start not offered.
- Test seams: catalog render.
- Blocked by: 2.3, and 3.2a (its proxy; decided Nov 29).
- As built (branch `s3-2`, on `s3-2a`; the decisions it needed are in the log, marked
  3.2):
  - Catalog (`store/catalog/dozzle.go`): `amir20/dozzle:latest`, 127.0.0.1:9988 to its
    8080, "Run the server", its settings folder at `/data`, its own login on top of
    Tinyauth (`DOZZLE_AUTH_PROVIDER=simple`, `DOZZLE_AUTH_TTL=12h`; below), `DOZZLE_REMOTE_HOST=tcp://10.42.44.2:2375`
    (its proxy; no socket is mounted, so it has no local Docker), and set in its
    environment, which Dozzle reads over its own settings file: actions, shell and its
    MCP endpoint off, analytics off, registry checks for newer images off (they'd need
    image inspect, which its proxy refuses), no setup wizard, scheduled updates and
    cleanups off (3.2's review). No widget: its tile is a link. Its health path,
    `/healthcheck` (200 and no body whenever it has a Docker host set, reached or not),
    is public, for Uptime Kuma. Its risks say first, plainly, that it reads every
    container's logs and settings, environment variables (API keys) included, and can
    change nothing; then that it has its own login, which programs on the server need
    too (127.0.0.1:9988 skips Tinyauth, not it), and that it reaches the internet (its
    release check) and that anyone signed in to it can make it send logs out: Dozzle Cloud (every container's logs), a webhook destination (matching lines,
    to any address) or an agent (it connects out to that address).
  - A new catalog field, `ProxyNet` (`store/catalog/proxynet.go`): a network the stack
    makes for one app's own Docker proxy, the app's address on it, the proxy's name
    and address, and what to deploy when they're missing. Checked: one of the stack's
    networks (`mediastack_<name>`), never its default or Homepage's proxy network; a
    private IPv4 subnet of /24 to /29, written as itself; both addresses in it, apart,
    neither its first, its gateway (the host) nor its last; and never with the stack's
    network as well (every app there could reach the app past Tinyauth). One app per
    proxy network: no two share a network, proxy or address, nor overlapping subnets
    (`ProxyNetClashes`, `TestProxyNetworksBelongToOneApp`); every entry matches the
    stack's compose file, its `ip_range` leaving out both addresses and the gateway
    (`server/proxynets_test.go`).
  - Render: an app with a `ProxyNet` joins its own project's network (which publishes
    its port; an internal network can't) and the proxy's, external, at its address.
    Every public health path is now matched as sent, as the summary route does
    (`path` plus `{http.request.orig_uri}`): Caddy's `path` alone took any case,
    escapes, doubled slashes, dot segments and a query, and sent them on as they came,
    and Dozzle answers any other path with its page, which holds its settings and its
    Docker host's details. Pinned in a real Caddy for every catalog app
    (`TestEveryPublicHealthPathIsExactThroughARealCaddy`, with `STORE_CADDY`).
    Bazarr's route golden changes with it; its live route (fixed by hand meanwhile) is
    written anew when 3.2's deploy undoes and reinstalls Bazarr from the page.
  - Engine: the review checks the proxy network (there, internal, its subnet alone, an
    `ip_range` that leaves out both fixed addresses, nothing on it but the proxy) and
    the proxy (there, the stack's by its compose labels, running, on that network alone
    at its address); either missing fails with "deploy the stack's step 3.2a (Dozzle's
    Docker proxy) first". Docker's "not there" answers are matched by the name asked
    about, whole. The install's health wait sees Dozzle up, not that it reaches its
    proxy (`/healthcheck` doesn't ask it, and its pages need a login); the deploy steps
    check that.
  - Its login (Ronnie, Nov 29, after 3.2's review): `FirstLogin{Users: true, User:
    "admin", Database: "users.yml"}`, a users-file login. The review asks for its
    password (`FirstAdmin.File` names the file, `Max` is 72) only while
    `APPDATA/dozzle/users.yml` isn't there; the page's form is s3-1's, with Dozzle's
    words and limit; the engine writes the file (`render.UsersFile`, `engine/login.go`)
    before Dozzle's first start, journaled (`remove_login`), and nothing else of the
    password anywhere. Pinned: the file parses as Dozzle reads it and bcrypt takes the
    password (`store/render/users_test.go`), the password and hash in no log, record,
    review or compose file, a reinstall over the kept folder asks none, a refusal is
    drawn again empty (`store/engine/dozzle_test.go`, `store/page/dozzle_login_test.go`).
  - Not answered by its proxy, and refused (403) if asked: a container's network and
    volume details in its inspect panel (asked only when opened), disk usage and image
    inspect. None is needed to read logs (3.2's review read Dozzle's source).
  - Page: nothing new; Dozzle's card, page and review are the generic ones
    (screenshots in the PR, from the real engine: `TestScreenshotsDozzle`).

#### Step 3.2a: Dozzle's Docker proxy and `stack`'s card writes (stack, Size: S)
Deployed before Dozzle (3.2), as 2.0b was before S2: a stack change, not the Store's,
so "no Store app gets the raw Docker socket" holds (Ronnie, Nov 29).
- Acceptance:
  - A third proxy in `server/docker-compose.yml`, `dozzle-socket-proxy`: the same
    wollomatic/socket-proxy image and digest as the other two and the same hardening
    (root with no capabilities, read-only, `no-new-privileges`, the socket read-only),
    on a network of its own, `dozzleproxy` (Docker's `mediastack_dozzleproxy`,
    internal, 10.42.44.0/29, gateway .1, automatic addresses from 10.42.44.4/30 only),
    at 10.42.44.2. Only the proxy joins it from the stack;
    Dozzle joins it from its own Store compose (3.2) at 10.42.44.3, the one address the
    proxy answers (`-allowfrom=10.42.44.3/32`: never the gateway, which is the host).
    It answers GET of `/_ping`, `/version`, `/info`, `/events`, `/containers/json` and a
    container's `json`, `logs` and `stats`, and HEAD `/_ping`, each with an optional
    `/v1.NN` prefix, no segment of `<id>` starting with a dot: what Dozzle's client
    calls with actions, shell and image checks off (its `internal/container/docker/client.go`:
    `Ping`, `Info`, `ServerVersion`, `ContainerList`, `ContainerInspect`, `Events`,
    `ContainerLogs`, `ContainerStats`). Never `/archive`, `/export`, `/attach`, `/exec`,
    images, or any other method. So the containers that hold the raw socket are three.
  - Pinned by `server/proxies_test.go` as the other two are (image, settings, command,
    the only network and address, `-allowfrom`), plus: nothing but the proxy on
    `dozzleproxy`, the network's own settings exactly, the stack's fixed subnets
    overlapping neither each other nor Docker's own pools, and the monitoring project on
    neither proxy network. The other two proxies still refuse `/logs` and `/events`.
  - `stack`'s `card_add` and `card_remove` (the only code in `stack` that edits
    Homepage's `services.yaml`) read and write it as install.sh's tile does (the 2.3
    review's follow-up): one block of functions (`dash_file`), byte for byte the same in
    both scripts. The child runs as the file's folder's owner with that user's own
    group (`setpriv`, no other groups, `--no-new-privs`), with `env -i` and a fixed
    PATH, under `setsid -w`, with no terminal (it refuses one) and fds 3 to 9 closed,
    inside root's own `timeout -k`, and root's own `head -c` takes what it reads; a
    plain file only, at most 1 MiB, within 30 s, and nothing written bigger than that (it couldn't
    be read back); a link, a file its folder's owner doesn't own, a folder of root's
    others may write in, or one with a folder above it that isn't root's alone, left
    alone (the 2.3 review's N3, L7 and N5, which 3.1 also takes up). Backed up first to
    `/var/backups/mediastack/` (0700; copies 0600, checked whole; a second backup in the
    same second gets `.2`), put back if the write doesn't read back as meant; if even
    that fails, the message gives the owner-run command that puts it back. The cards
    come out byte for byte as before. `deploy/stack.known.sha256` lists the new `stack`.
- Verification: `go test ./server/ ./store/page/`, `bash tests/stack-cards.sh` (new, in
  CI, with util-linux's `setsid`), shellcheck; on the server, the deploy steps' checks:
  the proxy answers Dozzle's address only (the host and every other address 403, POST
  405), nothing else is on its network, the other proxies, Homepage and AutoKuma are
  as before, and `stack` adds and removes a card as its folder's owner.
- Test seams: the compose file; `tests/stack-cards.sh` (stack with Docker faked);
  install.sh's `dash_file` block run by the tile tests.
- Blocked by: 2.3.

## Decision log
| Decision | Chosen option | Why |
| --- | --- | --- |
| Code home | New private repo aurorapro-control (Nov 28) | The server's scripts aren't versioned anywhere and the Store changes `stack` |
| Undo | The Store's own change journal, not git (Nov 28) | /opt/mediastack holds .env, login files and Lumi's keys; git there needs a perfect ignore list forever |
| Tile numbers | Yes: Bazarr's key read from its settings, Speedtest Tracker's token typed into the page; keys in the app's own 0600 .env (Nov 28). Speedtest Tracker's: typed on its page, an engine op of its own (journaled, backed up, one at a time, its op page like the others) that writes `STORE_TILE_KEY` and brings the container up again, then checks the widget's read answers; never echoed or logged; its route marked for the page; `type: speedtest`, `version: 2`, by container name; no numbers until a key is saved (Ronnie, Nov 28 and 29) | Mockup; keeps keys out of the main .env and the chat |
| Speedtest schedule | Once a day (Nov 28), at 4:30 AM Indianapolis time: `30 4 * * *` in the stack's zone when it's Indianapolis or keeps its clock all year, else with the container's zone set to Indianapolis (Ronnie, Nov 29) | Up to ~20 GB per test on 10 Gbps; traffic cap unknown; a quiet hour where Ronnie is |
| Store v1 scope | Catalog installs with review and undo; paste-your-own, updates, moving existing apps later (Nov 27) | Decided with Lumi Phase 4 ordering |
| Who installs | The page picks catalog apps; a root engine on the server does the work (Nov 27) | A bug in the page can't run arbitrary containers |
| First apps | Bazarr (S1), Speedtest Tracker and Dozzle (S3) (Nov 27; Bazarr moved to S1 so S1 is proven end to end) | |
| Access | Every Store app behind Tinyauth in v1 (assumed Nov 28, not corrected) | One door for all admin apps (Dozzle has its own login on top since Nov 29) |
| Addresses | Subdomains (assumed Nov 28) | Wildcard DNS already exists; not every app supports a sub-path |
| App data | Never deleted by the Store (assumed Nov 28) | Matches `stack remove` |
| Socket proxy | Its own network shared with Homepage only, in its own PR, deployed before Bazarr is installed (Nov 28); a stack change, not the Store's (the Never line holds for the Store) | It answers every read under /containers (Homepage's API keys, tile keys in labels) to every app on the stack's network; an allowlist would still show labels |
| Bazarr's health and key | `/api/system/ping` (public), key at `config/config.yaml` `auth.apikey` (checked at 1.1, Nov 28) | The catalog entry holds both |
| Dozzle's entry | Behind Tinyauth (its own login since, below); actions and shell off, set explicitly; analytics off; `DOZZLE_REMOTE_HOST` to its proxy, no socket; its tile a link (Ronnie, Nov 29) | Homepage has no Dozzle widget |
| Dozzle's own login | Dozzle gets its own login on top of Tinyauth, its password typed in the Store at install, and `golang.org/x/crypto` accepted as the module's first outside dependency for the bcrypt hash (Ronnie, Nov 29, from 3.2's review). How it's built: typed twice on the review's Install form, only while the login file isn't in the settings folder; 12 characters, at most 72 bytes (bcrypt's limit), no control characters; never echoed, drawn again, logged, or in an op's record or the journal; the review shows the file as typed at install, not shown (3.2; Nov 29, implementer's choice, for Ronnie's sign-off) | Anyone past Tinyauth, and any program on the server (127.0.0.1:9988), could read every container's settings and logs |
| Dozzle's login: as built | `DOZZLE_AUTH_PROVIDER=simple`; one user, `admin` (display name "Admin", no email: nothing for Gravatar), roles left empty (all: notifications and Dozzle Cloud included, so the review's line on sending logs out stays); its hash at bcrypt cost 11 (as `dozzle generate`); `APPDATA/dozzle/users.yml` root's 0600 in a folder the engine makes root's 0700 (Dozzle runs as root), written through the folder opened without a link before its first start, removed by a failed first install, kept otherwise; the review fails while either isn't root's alone; the password at most 72 bytes (bcrypt reads no more), so 12 characters, at most 72 bytes there, not 128 characters; `DOZZLE_AUTH_TTL=12h` (Dozzle renews a sign-in past half its life, so 6 to 12 idle hours end it); `golang.org/x/crypto` v0.57.0 from the local module cache, which needs `go 1.26.0` in `go.mod` (CI and the server's build are on 1.26 already; local tests ran on the cached go1.26.6); `s3-1` merged into `s3-2` so both logins share one password path (3.2; Nov 29, implementer's choice, for Ronnie's sign-off) | Dozzle's own format and checks (read in its source); a session long enough for a working day; one copy of the code where both apps take a password |
| Dozzle's other settings | The image `amir20/dozzle:latest`; its tile in "Run the server"; MCP endpoint, registry image checks and the setup wizard off by environment, and scheduled updates and cleanups (`DOZZLE_AUTO_UPDATE`, `DOZZLE_AUTO_CLEANUP`) set `off` rather than left to its defaults (3.2's review); its settings folder at `/data`; host port 9988; `/healthcheck` public (3.2; Nov 29, implementer's choice, for Ronnie's sign-off) | The official image, as Bazarr's is LinuxServer's; environment wins over the file its settings page writes; image checks need image inspect, which its proxy refuses; `/healthcheck` answers without a login and says only that Dozzle is up (200 whenever it has a Docker host set, reached or not), so the review checks the proxy and the deploy checks Dozzle reaches it |
| Dozzle's review | Checks its proxy network (internal, its subnet, an `ip_range` that leaves out both fixed addresses, nothing else on it) and its proxy (the stack's: compose project `mediastack`, its own service; running, on it alone, at its address); either missing: "deploy the stack's step 3.2a first" (Ronnie, Nov 29: the proxy and network checked, that message; the rest 3.2, implementer's choice, for Ronnie's sign-off) | Dozzle answers by address: anything else there, or the proxy elsewhere, isn't 3.2a's stack |
| Catalog: `ProxyNet` | One optional field for an app on a stack-made proxy network (name, subnet, its address, the proxy and its address, what to deploy), checked narrowly, and never with the stack's network; no two apps share a network, proxy or address, or overlapping subnets (`ProxyNetClashes`), and every entry is checked against the stack's compose file (`TestEveryProxyNetMatchesTheStack`) (3.2; Nov 29, implementer's choice, for Ronnie's sign-off) | Generic for a future proxy of the same kind, narrow enough that it can't join Homepage's proxy network or the stack's |
| Public health paths: exact | Every Store route lets its public health path through only as sent (`orig_uri`), like the summary route; Bazarr's live route, fixed by hand on the server meanwhile, is written anew by undoing and reinstalling Bazarr from the page in 3.2's deploy, right after Dozzle (3.2; Nov 29, implementer's choice, for Ronnie's sign-off; the reinstall from 3.2's review) | Caddy's `path` lets `/HEALTHCHECK`, `//healthcheck`, `/%68ealthcheck`, `/x/../healthcheck` and a query past (checked in Caddy), and Dozzle answers those with its page, its settings and Docker host's details in it |
| Store page: catalog | The Store's own apps only; mockup features v1 lacks are left out (Nov 28, Ronnie) | No buttons that don't work; the stack's apps are on the dashboard |
| Store page: who | Only Ronnie's Tinyauth name, checked by the page (Nov 28, Ronnie) | The page installs containers |
| Store page: how it runs | A sandboxed systemd service, not a container (Nov 28) | Same socket access either way; systemd's sandbox is tighter, matches the engine and needs no image build |
| Store page: trust | A Unix socket only Caddy can open, plus Tinyauth's name with browser-sent `Remote-*` stripped (Nov 28) | A 127.0.0.1 port and a shared key are open to any host process that reads Caddy's config |
| Caddy's admin API | Moved off localhost:2019 to a socket inside Caddy's container, before S2 (Nov 28, Ronnie) | Any host process could rewrite every route, taking Tinyauth off any app |
| Tinyauth's cookie | Stripped before every app, not only Store routes (Nov 28, Ronnie) | An app that saw it could replay it as Ronnie on every other app |
| Docker proxies | Narrowed before S2: both become allowlisting proxies; the monitoring one without container inspect, files or logs, Homepage's for Homepage only (Nov 28, Ronnie) | Any host process could copy Tinyauth's session file through them and act as Ronnie |
| Proxies' user | Root with no capabilities, read-only, `no-new-privileges`, not `65534:<docker gid>` (built at 2.0b; Nov 28, Ronnie) | Opening the Docker socket is root's power whichever uid holds it; the image is from scratch (nothing else to run); a gid pinned in the repo breaks both proxies if Docker is reinstalled with another |
| Proxies' callers | Homepage's: by address (10.42.43.2 to .7, never the gateway .1), not by name; the monitoring one's: anyone, by path only (2.0b; Nov 28, Ronnie) | A hostname is looked up on every request; the host reaches a bridge from its gateway, and every caller of a published port arrives from one |
| Proxies' paths | No path segment may start with a dot, on both proxies, instead of the plan's `.+` for image references (2.0b; Nov 28, Ronnie) | The proxy matches the decoded path and forwards it uncleaned, so `..` could turn an allowed path into container inspect; no real container or image name starts with a dot |
| Dozzle's Docker access | A third proxy in the stack (`dozzle-socket-proxy`, on a network of its own), deployed before Dozzle as its own step, 3.2a; Dozzle never gets the raw socket (Ronnie, Nov 29) | Neither proxy may answer logs; a proxy in the Store's install would make the Store run a container with the raw socket |
| Dozzle's reach | Every container's logs and settings, their environments (API keys) included, read-only: accepted (Ronnie, Nov 29). Its review says so first, in plain words (the wording: 3.2a; Nov 29, implementer's choice, for Ronnie's sign-off) | Docker can't scope a proxy to some containers |
| Dozzle's proxy: addresses | Subnet 10.42.44.0/29, gateway .1, the proxy fixed at .2, Dozzle at .3 (`-allowfrom=10.42.44.3/32`), Docker's automatic addresses from `ip_range` 10.42.44.4/30 only; Dozzle reaches the proxy by address (3.2a; Nov 29, implementer's choice, for Ronnie's sign-off; `ip_range` from 3.2a's review) | Without `ip_range`, anything joining without an address could be given .2 or .3; no name is looked up; next to dockerproxy's 10.42.43.0/29, outside Docker's pools |
| Dozzle's proxy: paths | GET `_ping`, `version`, `info`, `events`, `containers/json`, `containers/<id>/{json,logs,stats}`; HEAD `_ping` (3.2a; Nov 29, implementer's choice, for Ronnie's sign-off) | What Dozzle's client calls (read in its source) with actions, shell and image checks off; its image inspect and disk usage belong to update checks and cleanup, which Dozzle runs with off. Not allowed, and refused (403) if asked: the network and volume details in a container's inspect panel (`/networks/<name>`, `/volumes/<name>`, asked only when they're opened; a network's would list its other containers), disk usage (`/system/df`) and image inspect; none is needed to read logs (3.2's review) |
| The `lumi-ops` login | Removed (Nov 28, Ronnie): the user, its home and its sudoers file; `getent group docker` then listed no members. Its key pair on Ronnie's Mac (`~/lumi/keys/lumi-ops_ed25519` and `.pub`) is still to be deleted, on his side. uid and gid 1000 are free on the host but own Seerr's files, so no new user or group may take them (CLAUDE.md) | It was the SSH login made Nov 15 for Claude sessions, with passwordless sudo and the `docker` group: root for anyone holding its key, and unused since Claude stopped running commands on the server directly. Lumi never used it (its restarts go through `lumi-gate`, a root service) |
| Page: who's on record | The page sends the Tinyauth name in the request body (`user`) of a review, install or remove; reads carry none (nothing is recorded for them). A bad name is refused (400), never cut down; root's ops record root only, whatever name they carry; the caller's uid is recorded too (2.1; Ronnie, Nov 28) | The engine is the record's last check; a cut-down name would be a name nobody typed |
| Page: refusals | A 403 page carries its own styles (two fonts inlined), allowed by their hash, so even static files need an allowed name: no exception to the name check (2.1; Ronnie, Nov 28) | The plan says every request without an allowed name is refused |
| Page: the token | HMAC-SHA256 of the name and the UTC day with the settings' key, in the form's `token` field or an `X-Store-Token` header; `Sec-Fetch-Site`, when sent, must be `same-origin` (2.1; Ronnie, Nov 28) | The header is for 2.2's polling and buttons; a UTC day is the same for every clock on the way |
| Page: before 2.2 | An app's page shows what an install would use and the `stack review`/`stack install` (or `stack undo`) commands; a card's button reads "Details" (2.2 makes it "Install" again); the nav shows Catalog only; the search box is kept, filtering the cards in the browser (2.1; Ronnie, Nov 28; "Details" from the 2.1 review, "Install" again since 2.2) | No button that doesn't work; search isn't on the left-out list |
| Page: settings file | `/etc/aurora-store-page/settings`: `domain`, `dashboard` (for its link), `allow` and `token_key` (32 random bytes); install.sh asks for the name before anything changes (typed twice, never shown), or reads a root-only file (`PAGE_NAMES_FILE`), and refuses a name that isn't one of Tinyauth's users when its user list is in its settings (2.1; Ronnie, Nov 28) | A hidden name is easy to mistype, and a wrong one locks the page |
| Page: sandbox extras | Beyond the plan's list: `PrivateNetwork`, no capabilities, `InaccessiblePaths` for the stack, app data, the engine's state and Docker's socket, a system-call filter; install.sh needs systemd 250 or later (2.1; Ronnie, Nov 28) | The page needs nothing else; `systemd-analyze security` rates it 0.4 |
| Engine: missing group | With no aurora-store group the engine still starts, its socket root's alone (2.1; Ronnie, Nov 28) | `stack` keeps working; the page just can't reach it |
| Page: its socket | systemd makes it (`aurora-store-page.socket`, root 0600) and hands it to the page; the folder stays root's 0755; the page writes nowhere, and Caddy must run as root, which install.sh checks (2.1 review; Ronnie, Nov 28) | A page that owned its socket folder could swap in a link that Caddy, as root, would follow |
| Engine: the page's uid | Only `aurora-store-page`'s uid gets the page's routes; any other uid that can open the socket gets nothing, and install.sh stops unless that user is the aurora-store group's only member (2.1 review; Nov 28) | Being in the group shouldn't make anyone the page |
| Engine: Tinyauth's settings | The engine checks Tinyauth's settings by name at its start and every hour, and while one is an OAuth or LDAP setting, or it can't tell, answers the page 503 (`page_off`), which the page shows as its own screen. A Tinyauth config file counts as "can't tell", and install.sh stops on one too (its earlier `TINYAUTH_LOCAL_ONLY=1` way past is gone) (2.1 review; Ronnie, Nov 28, the config-file rule included). Since 2.2 it checks again within a minute after any check that couldn't tell, and right before a page install or remove, on its own lifetime and bound, letting the op run only when that check found local users only (`page_off` otherwise, a check cut short included); checks run one at a time; any `(TINYAUTH_)?LDAP_` name counts, and Docker's stderr isn't read as names (2.1 review follow-ups, built in 2.2) | Caddy's Remote-Sub/Remote-Groups check can't see an LDAP user in no group, or an OAuth login with neither; the server's Tinyauth has no config file |
| Page: the running op | The page finds what the engine is doing in its activity (newest first): an op it shows as running, and one that needs the server (interrupted or a failed put-back). An app's page with its own op running shows that op's live steps; another app's op gives a notice linking to its steps, and Review, Install and Undo wait; an op that needs the server gives a notice with `aurora-store status <op>` and `aurora-store recover`, and Install and Undo wait (a review, which changes nothing, doesn't). No new engine route (2.2; Ronnie, Nov 28) | Ronnie asked that coming back shows the op's live steps; the activity already marks held ops as running, and the engine refuses new ops in either case anyway |
| Page: an op's page | `/apps/<app>/ops/<op>`, its status as JSON at `…/status`, polled once a second by the page's script, which writes text only and, once the op has ended, loads the op's page, drawn by the server. Only IDs in the engine's own format, and only the app's own ops; lost touch says so and tries again, slowing to every 5 s (2.2; Ronnie, Nov 28) | The result screens (done, put back, needs the server) come from one place; a page left open past a Tinyauth session's end says to reload |
| Page: what Install sends | The review's settings and hash, in the review's own hidden fields, never the form beside it. Settings changed after a review: the script marks the review out of date and turns Install off until a new review; without the script, Install still sends what was reviewed (2.2; Ronnie, Nov 28) | The engine refuses a hash that no longer matches, and the hash covers the settings, so what runs is always what was shown |
| Page: the settings form | Address, dashboard group (the engine's groups) and the Uptime Kuma check, checked as the engine will (`catalog.Settings.Validate`) before it's asked; the address is lower-cased and trimmed. "Who can open it" is a line, not a choice (2.2; Ronnie, Nov 28) | An error next to its field, without a round trip through the engine's checks; every Store app is behind Tinyauth |
| Page: the undo | A confirm screen lists what goes (the container, its address and route, its dashboard tile, its Uptime Kuma check when it has one, its compose file and record, copied into the journal) and what stays (its settings folder and `.env`), then one Undo button and Cancel (Ronnie, Nov 28). The confirm's form names the install it describes (its journal op), and the page undoes nothing, saying so, when the app's record names another (installed again since). The done screens offer Open, the dashboard and Undo only while the app's record is that install's, and "Install it again" after an undo (2.2; Ronnie, Nov 28) | Ronnie's decision; an old op's page shouldn't offer an undo of an app that's gone |
| Page: the app's page | A card's button reads "Install" again (Ronnie, Nov 28); the `stack` commands stay as one small "Or on the server" line under the review's placeholder and the Installed panel (2.2; Ronnie, Nov 28) | Ronnie allowed it where it fits; the command line still works the same |
| Page: the review panel | Rows for each file (with its line count), the tile, the Kuma check and the settings folder; the checks (open when one failed, its detail shown); the risks the app's page doesn't already list; then each file's content, then Install and Cancel, as in the mockup; a failed review has no Install and points to the form's "Review again" (one button, which sends what the form holds); at a phone's width, the review comes first after Review (2.2; Ronnie, Nov 28) | The mockup's order; the catalog's risks are listed beside it already |
| Page: forms | Every POST's body is capped at 64 KB before it's read, whether its token comes in the form or the header (2.2) | The 2.1 cap held only when the token was in the form |
| Page: the referrer policy | `same-origin` in the header and each page's `<meta>`, not 2.1's `no-referrer`; a test sends the forms from headless Chrome, and CI runs it in Chromium (2.2 deploy, Nov 28) | Under `no-referrer` a browser sends `Origin: null` with a form POST, even to the page itself, so the page refused every form on the 2.2 deploy; the other tests set Origin themselves, and 2.1 had no forms |
| Page: the engine's words | The page logs an engine error's status and reason only, never its words; in the browser, a failed Caddy or compose check says the program refused and to run `stack review <app>` on the server, instead of its last line, and an install refused for failing checks says to review again instead of naming them (2.2; Ronnie, Nov 28) | Those programs' lines can quote the stack's settings; install.sh holds Caddy's back the same way |
| Page: no answer | An install or remove whose answer doesn't come (a timeout, a broken connection, a 5xx) gets a "didn't say whether it started" screen pointing to the app's page, which shows the op if it did; a refusal (4xx) still says nothing changed (2.2; Ronnie, Nov 28) | The engine may start an op after the page has stopped waiting |
| Page: switched off | The screen says when the page comes back: at the next hourly check (or a restart) for a setting found, within a minute for "can't tell"; its button tries again (a form isn't sent again), with no "Back to the catalog", which would say the same (2.2; Ronnie, Nov 28) | The old hint and button were stale |
| Page: a failed op's steps | After a put-back, the steps that were done are greyed ("then put back"), and the put-back's own actions are listed under them, last change first, each done or not (2.2; Ronnie, Nov 28) | The steps alone read as if they still stood |
| Store tile: who may read it | Public counts: `GET /api/summary` answers the installed and catalog counts without Tinyauth or a name, and nothing else (Ronnie, Nov 28) | The dashboard's Homepage reads it server-side with no login; two counts tell nobody anything that matters |
| Store tile: the page's side | Exactly GET of exactly `/api/summary` as sent (no other case, escape or slash; a query ignored), HEAD the same without the body; served before the name check by no route of the mux; counts kept 30 s, a failure too (a fixed 503 body), one engine read at a time on its own 15 s bound (2.3; Nov 29, implementer's choice, for Ronnie's sign-off) | Go's mux serves a GET route's HEAD, so the page does too; a spelling Caddy also lets past is refused, the safe side; the engine works at most about twice a minute however often anyone asks |
| Store tile: the route | An `@summary` matcher (`method GET`, `path /api/summary`, and `{http.request.orig_uri}` exactly `/api/summary`, so no other spelling or query) right after the `Remote-*` and `Connection` drop, which drops every cookie and goes straight to the page; HEAD and every other method go to Tinyauth (2.3; Nov 29, implementer's choice, for Ronnie's sign-off) | The counts need no cookie; GET-only at Caddy is the narrowest that feeds Homepage |
| Store tile: the card | install.sh writes it first in "Run the server" (found at any indent: install-dashboard.sh nests it under "Apps"), else a new top-level group as `stack` does; `# aurora-store:tile begin`/`end`; icon `mdi-storefront`, labels "Installed" and "Catalog", refreshed every 30 s; the file found as `stack` finds it (the first `APPDATA=` line) and the domain install.sh already checked; backups in `/var/backups/aurora-store/` (0700, files root's 0600), not beside the file; the file read and written as its folder's owner (the 2.3 review); a card out of date is replaced, one for the address that install.sh didn't add is left alone (WARN), broken markers stop it (FAIL, nothing changed); it runs after the `stack` command's step (2.3; Nov 29, implementer's choice, for Ronnie's sign-off) | `stack`'s card_add only finds top-level groups; services.yaml holds the dashboard's keys, so its copies stay root's; a tile failure then leaves everything else installed |
| `stack`'s card writes | As install.sh's tile writes its card: its folder's owner, a plain file of at most 1 MiB within 30 s, backed up and put back (Ronnie, Nov 29: the 2.3 review's follow-up, in 3.2a); the child with `env -i`, `setsid` and no terminal (Ronnie, Nov 29) | The same reasons as the tile's: the folder is the apps' user's |
| Dashboard writes: one block | `dash_file`, the same byte for byte in `stack` and install.sh (a test compares them), with each caller's own change; the child also refuses a terminal, closes fds 3 to 9, and sets `--no-new-privs`; both need util-linux's `setsid --wait` (CI adds util-linux-misc). After 3.2a's review: root's own `timeout -k 5 30` and `head -c` bound the child (not the owner's), it runs with its owner's own group from `/etc/passwd` (an owner who isn't a user here is left alone), and a failed put-back prints the owner-run command that puts the file back, never "copy the backup over it" (3.2a; Nov 29, implementer's choice, for Ronnie's sign-off) | `stack` is copied to the server on its own, so it can't load a file of install.sh's; a test keeps the copies from drifting. Root copying into a path the owner controls would follow a link the owner put there |
| `stack`'s card backups and failures | `/var/backups/mediastack/` (`STACK_BACKUPS` overrides it), 0700, copies 0600, a second in the same second numbered `.2`; a card that can't be written warns (the app is installed and running by then); only one that can't be put back stops `stack`, giving the owner-run command that puts it back (3.2a; Nov 29, implementer's choice, for Ronnie's sign-off) | Stopping wouldn't undo the install, and would skip its setup notes |
| Page: the nav | Catalog, Installed and Activity with counts (the Activity count is the ops the tab lists, up to the engine's 50) on every screen that read the catalog; a path that isn't there shows none (it asks the engine nothing); the 504 shows the catalog's and the installed counts it read before sending and asks nothing more; an op's page sits under Activity (2.3; Nov 29, implementer's choice, for Ronnie's sign-off) | The mockup's nav, and its installed screen under Activity; asking an engine that just didn't answer could keep the 504 waiting as long |
| Page: the Installed tab | A card per installed record: address, group, Kuma check, settings folder, install date linking to its op, Open and Undo (to the confirm); an app the catalog no longer has is listed, saying the Store can't undo it (the engine and `stack` undo catalog apps only); no Manage (2.3; Nov 29, implementer's choice, for Ronnie's sign-off) | The mockup's installed cards, with what the engine can do |
| Page: the Activity tab | A table of the engine's 50 newest ops (a block per op on a phone): kind and app, op ID, state in words, "Started from" Store page / Command line / Not recorded (ops before 2.1), when and how long, and a link to its op page for catalog apps and the engine's op IDs; never the Tinyauth name (2.3; Nov 29, implementer's choice, for Ronnie's sign-off) | Unmocked; the op ID is what `aurora-store status` takes; an op the page can't open isn't linked |
| Engine: an op starting | The activity and an op's status read the held ops before and after the journal, and an op held in either reads as running (2.3, the 2.2 review's follow-up, decided earlier). Left: a reader whose second look falls between the op's journal save and its `started` call, with no file read in between, still sees "interrupted" until its next read (2.3; Nov 29, implementer's choice, for Ronnie's sign-off) | Closing that instant too would mean holding the op before it's journaled, a change to the engine's start; the page reads again within a second |
| Speedtest Tracker: the entry | LinuxServer's image, behind Tinyauth with its own login on top, a 127.0.0.1 port no other app uses; on `mediastack_default` only so Homepage reaches its widget by name, which its review says; the nearest Ookla server (no `SPEEDTEST_SERVERS`); results kept forever; `DISPLAY_TIMEZONE` the stack's `STACK_TZ` (Ronnie, Nov 29) | The plan's S3 app; once a day keeps its traffic down |
| Speedtest Tracker: its app key | The engine generates `APP_KEY` into the app's own `.env` (0600, root's) at its first install, never changes it after (a new key makes stored data unreadable), never shows it in the review (which says it's generated and not shown) and never logs it (Ronnie, Nov 29). Built in the app's secrets folder instead of its `.env` (the 3.1 review; row "where its key and password live") | The step's "engine secret generation" seam |
| Speedtest Tracker: its first admin | Its password is typed into the Store page, on the review's Install form (not the settings form, so it never sits in a page as a hidden field), only when its settings folder is new; written by the engine as `ADMIN_PASSWORD` into the app's 0600 `.env`; never echoed back, re-rendered, logged, or put in an op's log or journal text; the review lists its line as "typed at install, not shown"; 12 to 128 characters, no control characters, a refusal drawn again with the field empty; the done screen says how to sign in. The CLAUDE.md invariant gains "and, for an app that needs it, its first admin's password, typed at install", kept that narrow (Ronnie, Nov 29, chosen over a generated password). Built in the app's secrets folder instead of its `.env` (the 3.1 review; row "where its key and password live") | No default password left in place; Ronnie chooses it, in the page, never in a chat |
| Store page: times | Every time the page prints is in Ronnie's local time with the zone named ("29 Nov 2026, 11:27 PM EST"): the stack's `STACK_TZ`, which the engine already reads, given through a read the page already makes; UTC, labelled "UTC", when it can't be told (Ronnie, Nov 29) | Bare UTC times read wrong in Indianapolis |
| 2.3's review follow-ups | Folded into 3.1: store_tile refuses a file the card would take past 1 MiB, before writing (L7); in a folder of root's, needs every folder above it root's and not writable by group or others (N3); its `setpriv` children run with a clean environment, in a new session, stdin from their file only, no terminal (N5); `GET /api/summary` logs at most once a minute with a count, always when it reads the engine or fails (L1) (Ronnie, Nov 29) | The 2.3 review's lows and notes |
| Speedtest schedule: the other branch | When `STACK_TZ` isn't Indianapolis's clock, `DISPLAY_TIMEZONE` is set to Indianapolis too, beside the container's `TZ`; "the same offset all year" means the same clock at every hour from 2026 to 2036 (3.1; Nov 29, implementer's choice, for Ronnie's sign-off) | Speedtest Tracker reads its cron in `DISPLAY_TIMEZONE` (falling back to `TZ`), so `TZ` alone wouldn't move the job; on the server the first branch runs |
| Speedtest Tracker: when the password is asked | When its settings folder holds no database yet (`database.sqlite`, a non-empty regular file), not only when the folder is new; a folder with it gets no field, and the engine refuses a password then (3.1; Nov 29, implementer's choice, for Ronnie's sign-off) | A first install that fails before the app makes its database leaves the folder (never deleted) with no admin; asking only on a new folder would then make its admin with a blank password |
| Speedtest Tracker: the password's form | Typed twice (a second field), and also refused when wrapped in a pair of the same quote mark; a refusal asks the engine for the review again and draws it with a notice up top and the focus on the field; written into its file as typed, with no line break (3.1; Nov 29, implementer's choice, for Ronnie's sign-off) | A mistyped password locks the app's admin out; Laravel's `env()` drops wrapping quotes; LinuxServer's `FILE__` reading keeps a trailing newline |
| Speedtest Tracker: other choices | Host port 8765; default address `speedtest-tracker.<domain>` (its ID); group "Run the server"; icon `speedtest-tracker.png`; health `/api/healthcheck`; the command line refuses an install that needs the password (pointing to the page) and installs on a kept folder; a kept folder without `secrets/app_key` gets one; its risks name the ~20 GB a test and the unauthenticated `/api/speedtest/latest` on the stack's network; the review's hash covers `FirstAdmin` (3.1; Nov 29, implementer's choice, for Ronnie's sign-off) | Not decided; the narrowest that fits the decisions |
| Speedtest Tracker: the tile key op | Kind `tilekey`; it checks the key opens `/api/v1/results` (Read Results) before it writes anything and again after the restart, and puts the widget's labels in when the tile was off; the form is on the app's page only (the Installed card links to it), names its install as the undo's does, and trims what's pasted; a key is 16 to 256 of `A-Za-z0-9\|._~+/=-`; a reinstall whose kept `.env` holds a key turns the tile on when the key still opens the API, else warns (3.1; Nov 29, implementer's choice, for Ronnie's sign-off) | A wrong key changes nothing; the undo and reinstall keep the key, as the runbook checks |
| Store page: how times are read | The zone comes with `/v1/groups` (`time_zone`), kept 10 minutes (a failure a minute); the log's stamps are shown as "11:27:05 PM" with the zone named under the log; the page embeds the tz database (3.1; Nov 29, implementer's choice, for Ronnie's sign-off) | The groups answer is already the page's; the page's sandbox may lack the system's tz files |
| The follow-ups' details | L1: an engine read or failure logged at once with how many came from the kept counts since; else one line a minute, `"/api/summary": N requests answered from the kept counts since HH:MM:SS` (UTC), written at the next request. N3: up to `/`, a link counts as unsafe. N5: `setsid -w` (util-linux) is needed, else the card is skipped with a WARN; CI installs `util-linux-misc` (3.1; Nov 29, implementer's choice, for Ronnie's sign-off) | The simplest that meets each; nothing on the server needs more than util-linux |
| Journal copies of `.env` | The journal's backup copies of an app's `.env` and secret files (root's, 0600, in the 0700 journal) hold their secrets, as Bazarr's `.env` copies already did; op records and logs never do. Each copy in an op has its own numbered name, so a file backed up twice keeps both (the 3.1 review) (3.1; Nov 29, implementer's choice, for Ronnie's sign-off) | "Every file is backed up before it is changed", and a put-back must restore it exactly |
| Speedtest Tracker: where its key and password live | Not in its `.env` as decided, but in `apps/<app>/secrets/app_key` and `admin_password` (the folder 0700, the files 0600), mounted read-only and named by LinuxServer's `FILE__APP_KEY` and `FILE__ADMIN_PASSWORD`; the password's mount only for the first start, after which the engine starts the app again without it; the files are kept; a failed first install keeps the new key once the app made its database with it (the 3.1 review; Nov 29, implementer's choice, for Ronnie's sign-off) | From the `.env`, compose would put both values in the container's settings for good, and the stack's proxy answers container inspect (every value) to Homepage; this way the settings hold paths, and no running container holds the password |
| Speedtest Tracker: the rest of its settings | `APP_URL` its own address; `ADMIN_NAME` Admin and `ADMIN_EMAIL` admin@example.com (the login; both changeable in the app); the done screen's line that the Store's copy of the password is used only for the first start (now naming `secrets/admin_password`); the Tile key form: a password field and "Save the tile key" on the app's page, with `autocomplete="one-time-code"` (3.1; Nov 29, implementer's choice, for Ronnie's sign-off) | Not among the decisions as given; the narrowest that fits them |

## Not yet specified
- S3: Speedtest Tracker's settings for the first admin and the schedule: settled at 3.1
  (decision log, Nov 29).
- S3: Dozzle reads containers' logs, which neither proxy may answer (CLAUDE.md), so it
  needs a proxy of its own that only Dozzle can reach (logs, info, events, the list):
  settled Nov 29 (Ronnie): a third proxy in the stack, step 3.2a, deployed before 3.2.
- S2: anything visual the mockups don't show (empty states, errors, a narrow screen):
  settled at 2.1 and 2.2. 2.1 drew the empty catalog, the 403, 404 and 503 pages and a
  phone width in the HUD look; 2.2 drew the undo's confirm, an op already running,
  failed installs and undos with their put-backs, the engine refusing, a review whose
  checks fail and phone widths, for Ronnie to judge from the PR's screenshots; 2.3
  drew the Installed and Activity tabs (with their empty states and phone widths),
  which no mockup shows as lists.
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
| S2.0 Caddy admin socket, Tinyauth cookie | Done (PR #6), deployed Nov 28: nothing on :2019, the cookie test app got `Cookie: keep=1`, Bazarr renewed |
| S2.0b Docker proxies | Done (PR #7), deployed Nov 28: Homepage's proxy refuses the host (403) and logs even to Homepage; the monitoring one refuses container inspect, logs, archive, export, events and the dot-dot path (403) and POST (405); Homepage's dots, Beszel (key read from the file), AutoKuma (no check lost) and Diun run as before; Caddy reloads with no format warning; the leftovers check found no `media` process outside a container, no Docker TCP port, the socket at 660 root:docker, and no container but Tinyauth and the two proxies mounting Tinyauth's files or the socket; the live files are the repo's |
| S2.1 to 2.3 page | 2.1 done (PR #9), deployed Nov 28: install.sh's checks passed, the engine logged "Store page: on", the page user got catalog 200 and recover 403 while other callers got nothing, every outside request without Tinyauth got 401 and none reached the page, `systemd-analyze security` 0.4; 2.2 done (PR #10, forms fix PR #11), deployed Nov 28: Bazarr undone and installed again from the page, both ops recorded as from the Store page, its settings folder (created Nov 28 21:32 UTC) and tile key kept, nothing left running; the page sends Referrer-Policy: same-origin; 2.3 done (PR #12), deployed Nov 29: on the server, the route `9ec660f8…`, the Store card in `services.yaml` written as its folder's owner, `/api/summary` answering the counts from outside without a login while POST, HEAD, a query, capitals and forged names stopped at Tinyauth, and Homepage's tile showing Installed 1 / Catalog 1; in the browser, the Installed and Activity tabs looked right |
| S3 Speedtest Tracker, Dozzle | 3.1 done (PR #13: Speedtest Tracker in the catalog with its key generated, its first admin's password typed at install, a test at 4:30 AM Indianapolis time and its Tile key form and op; the page's times in the stack's zone; the 2.3 review's follow-ups L1, L7, N3, N5), deployed Nov 29: installed from the page; its key and password in root-only files whose paths alone the container names, the password no longer mounted once its database was made, neither secret nor the tile key in the op's record or log or in the two services' systemd journal (`journalctl`); the tile key saved by its own op and the tile showing numbers. Its first scheduled test (4:30 AM, Nov 30) is still to be confirmed: the only result on Nov 29 was a manual one |
| S3.2a Dozzle's Docker proxy, `stack`'s card writes | Done (PR #14, merged with #15), deployed Nov 29: `dozzle-socket-proxy` and its network (pinned by `server/proxies_test.go`); from Dozzle's address it answered the eight reads on its list and refused archive, export, top and the image list (403) and POST (405); it refused other addresses on its network and the host (403), and Homepage's networks can't reach it; nothing else restarted or was recreated, and AutoKuma lost no check. `stack`'s cards written as install.sh's tile is (`dash_file`, tested by `tests/stack-cards.sh` in CI) went live with 3.2's install.sh (`stack` `0db51cf4…`): main had no commit with 3.2a alone, so the two shared one tarball and 3.2a ran no install.sh |
| S3.2 Dozzle | Done (PR #15), deployed Nov 29: Dozzle on its own project network (for its port, on 127.0.0.1) and at 10.42.44.3 on its proxy's, never the stack's, its eleven settings as the catalog sets them, no socket; its login file root's 0600 in a 0700 folder, one bcrypt hash; its API 401 without a session, from the host too; its route `959d57b4…`, `/healthcheck` 200, and capitals, a query, the page and its API 401 from outside, `//` a 400, all before the app (escapes and dot segments rest on the CI test); its menu without actions or a shell; undone and installed again with its login kept and no password asked. Then Bazarr and Speedtest Tracker were undone and installed again from the page: both routes exact (`95dcc79c…`, `c6123739…`), the hand fix replaced, both tiles back. Ronnie then changed Bazarr's API key, so Bazarr's tile holds the old one until Bazarr is undone and installed again from the page. Dozzle also asked the proxy for `/system/df` (once), which its list, taken from Dozzle's client calls, missed; refused |
| S2.0b cleanup | Done Nov 29: 2.0b's five backups, 2.0's backups (but for the setup folder's Caddyfile copy, whose content isn't a version the repo has, kept) and the old proxy image removed, so 2.0b's rollback step can't run any more; the `seerr` placeholder (1000:1000, locked, nologin) made; no trace of `lumi-ops` left. An orphaned `/home/user` (shell skeleton files only) belongs to id 1000, so now shows as seerr's |
| Main Caddyfile's Tinyauth exceptions | Checked Nov 29. In a local Caddy, every `..` spelling out of an exception (escaped, doubled slashes, `;`) went to Tinyauth: Caddy cleans the path before matching; capitals and double escaping (`%252e`) do get past Tinyauth to the apps. On the server, 61 requests from outside with no login (those spellings and unknown paths under the exceptions) to Sonarr, Sonarr 4K, Radarr, Radarr 4K, Prowlarr and SABnzbd got no answer holding that app's API key: the arrs' API 401, Prowlarr's own login (302), SABnzbd's API 403 but for `mode=version`, and its own 404 for `/API` and `/api/x`. Matching the exceptions as sent, as the Store's routes do, is an optional hardening (ClickUp) |
| S3.3 the S3 reviews' follow-ups | Built (branch `s3-followups`): a database the journal doesn't vouch for (the newest install that typed the password neither finished nor answered with it made) asks for the password again (3.1's N1); secret files mounted in the long form with `create_host_path: false` (3.1's N4, pinned through the real compose in CI); a put-back logs a folder it keeps as kept (3.1's N5); the dashboard block looks its owner up once and stops if it changes (3.2a's N1), and its put-back command runs isolated (3.1's and 3.2a's N2); Dozzle's login undo only for a file the op wrote (3.2's N1); the password limit's words name accented letters, emoji and other non-English characters, not symbols. Dozzle's missing rate limit (3.2's N5) stays a known limit (CLAUDE.md) |

Known issue, older than 2.0b: Diun reports `failed=9` on every run, before and after the
deploy (the 18:00 and 18:57 runs on Nov 28). Diagnosis, confirmed on the server: they're
Lumi's nine containers on its locally built `lumi:local`, which has a repo digest
(Docker's containerd image store), so Diun takes it for a Docker Hub image and is
refused. Fix: Lumi PR #66 labels the image `diun.enable=false`, effective at Lumi's next
deploy (still `failed=9` with the `lumi:local` warning on Nov 29, so not live yet).

## Execution record (Nov 29)

- **Shipped:** every phase above, each deployed on the live server by Nov 29 (PRs and
  evidence in the Progress table).
- **Deviations from the plan as approved:**
  - Three steps were added (Nov 28): before S1, the socket proxy moved onto
    Homepage's own network; before S2, Caddy's admin API went into its container with
    Tinyauth's cookie stripped (2.0), and the Docker proxies became allowlisting ones
    (2.0b).
  - 2.2's forms needed `Referrer-Policy: same-origin` (PR #11), found on deploy.
  - 3.2a split Dozzle's proxy out as a stack step of its own (Nov 29).
  - Dozzle got its own login after 3.2's review (H1).
  - That review also found Bazarr's live route letting other spellings of its health
    path past Tinyauth to a page holding its API key (Nov 28 to 29). It was fixed by
    hand, every app's public health path became an exact match, 3.2's deploy reinstalled
    Bazarr and Speedtest Tracker, and the key was changed.
  - #15 was merged carrying #14's commits, so 3.2a and 3.2 deployed from one tarball.
  - Two deploy-step reviews caught the steps running the repo's test scripts on the
    live server; they run in CI or a throwaway container now (CLAUDE.md).
- **Left, in ClickUp:** the S3 reviews' low findings (taken up in 3.3), matching the
  main Caddyfile's exceptions as sent, and Speedtest Tracker's first scheduled test
  (Nov 30). Also left:
  Bazarr's reinstall after its key change (its tile still holds the old key); 3.2a's
  check that `stack` adds and removes a card as the folder's owner (its first live
  card write will be the check); and the orphaned `/home/user`. Not planned
  yet: the Store features v1 left for later (paste-your-own compose, updates, moving
  existing apps; decision log, Nov 27).
