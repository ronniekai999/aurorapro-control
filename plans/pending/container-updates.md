# Container updates: check, update one, update all

Asked for by Ronnie on Dec 5, 2026: a way to update every container from the dashboard, and
each one on its own. Decided with him the same day (the decision log below). Tracker:
ClickUp (AuroraPro › Lumi › Server), one task per step, made before any step starts.

Today `stack update` (command line) pulls and restarts the whole media stack at once, with
no choice of container, no check that it came back, and no way back. Diun checks every six
hours and pings ntfy. Neither covers the Store apps, Seerr, Tinyauth or the monitoring
project as one list, and nothing puts a bad image back.

## What it does

- The engine keeps a list of what can be updated (below), checks it every night and on
  request ("Check now"), and says which containers have a newer image. A check downloads
  images and changes no container.
- "Update" on one container recreates it from the image the check downloaded, waits for it
  to answer, and puts the old image back if it doesn't.
- "Update all" does every pending one in a fixed order, and stops at the first that fails
  (after putting that one back).
- The Store page gets an Updates tab; the dashboard's Store tile shows the count; Lumi can
  list, check and update from Discord, on a card an admin presses.

## The containers (from the server, Dec 5)

| Group | Containers | Compose project |
| --- | --- | --- |
| Store apps | bazarr, dozzle, speedtest-tracker, and any app or draft installed later | `/opt/mediastack/apps/<app>/compose.yaml` (the engine's own) |
| Media apps | sabnzbd, prowlarr, sonarr, sonarr4k, radarr, radarr4k, emby, plex, homepage | `mediastack` (`/opt/mediastack/docker-compose.yml` + `docker-compose.override.yml`, `.env`) |
| | seerr | `/opt/mediastack/seerr/compose.yaml` |
| Monitoring | autokuma, beszel-agent, diun | `/opt/mediastack/monitoring/compose.yaml` |
| Plumbing | caddy, tinyauth, wg-easy | `mediastack` (caddy, wg-easy); `/opt/mediastack/tinyauth/compose.yaml` |

Never updated this way: Lumi's project (`lumi:local` is built from source; `ollama-lumi` is
pinned), and every image pinned to a digest (`socket-proxy`, `dozzle-socket-proxy`,
`mon-socket-proxy`), which change only through a reviewed repo change. Dockge isn't installed.
A container on no list is never touched.

## Phases

### Phase 1: the engine (aurorapro-control)
Verified when: on the server, `aurora-store updates check` lists every container above with
its state, and `aurora-store update <name>` updates one and puts back a broken one (shown in
CI with fakes; on the server with one real update at deploy).

#### Step 1.1: the list and the check (Size: M)
- Acceptance criteria:
  - The engine's list is in code: each entry names its container, group, compose project
    (folder and files, read the way `stack`'s `compose` reads them for `mediastack`), service,
    health probe and order. Store apps come from the engine's own records. A name from the
    page or Lumi is looked up there; nothing else names a project, path or image.
  - A check (op kind `check`, one at a time with every other op, in Activity) pulls each
    entry's image (`docker compose pull <service>` in its project), then compares the image
    its tag names now with the one its running container was made from. Each entry is
    `current`, `update` (with both image ids and creation dates), `pinned` (a digest in its
    compose file: never pulled), `drift` (its compose settings differ from the running
    container's: `docker compose config --hash` against its `com.docker.compose.config-hash`
    label; an update would apply more than an image, so it's refused, with the reason),
    `missing` (no container), or `failed` (the pull or a read failed, with fixed words).
    Kept in `/var/lib/aurora-store/updates.json` (root's 0600), with the check's time.
  - Nightly at 03:17 America/Indiana/Indianapolis, the engine runs a check by itself, then
    removes dangling images older than 7 days (`docker image prune -f --filter until=168h`),
    so an old image stays a week for a manual rollback. `aurora-store updates` lists, and
    `aurora-store updates check` checks, as root.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/updates.go` (new), `store/engine/journal.go`,
  `cmd/aurora-store/main.go`, `store/api/api.go` (root's routes), `CLAUDE.md`
- Test seams: the engine with a fake `Runner` (as the install tests use); the CLI's output.
- Blocked by: none

#### Step 1.2: update one, put back on failure (Size: M)
- Acceptance criteria:
  - An update (op kind `update`, journaled) reads its entry again (on the list, state
    `update`, no drift, the image still there), records the running container's image id
    and its tag, then `docker compose up -d --no-deps <service>` in its project.
  - It waits for the container to answer (a started app's usual 10 minutes, ending early
    when it exits, dies or restarts three times): a Store app by its catalog check; the
    others by a probe in the list (the arrs' `/ping`, SABnzbd's version API, Emby's
    `/System/Info/Public`, Plex's `/identity`, Homepage's and Seerr's status paths, on the
    ports their compose files publish), or, with no port, running and not restarted for 60 s.
  - If it doesn't, the journal's undo puts the old image back under its tag (`docker tag`)
    and recreates the container from it, and waits again; the entry is marked "failed on
    <date>, put back" until a later check finds another new image. A crash or stop mid-op
    is put back by the next start's recover, as other ops are.
  - `aurora-store update <name>` as root.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/updates.go`, `store/engine/journal.go` (a
  `retag_image` undo), `store/engine/engine.go`, `cmd/aurora-store/main.go`, `CLAUDE.md`
- Test seams: the engine with a fake `Runner` and probe: success, a failed probe putting the
  old image back, a stop mid-wait, recover after a crash.
- Blocked by: 1.1

#### Step 1.3: plumbing and monitoring (Size: M)
- Acceptance criteria:
  - Caddy: before recreating it, the new image validates the live Caddyfile and route files
    (`docker run --rm` of the new image with the same mounts, read-only, `caddy validate`);
    a refusal stops the update with nothing changed. Its probe: the Store page's
    `/api/summary` through Caddy on the host (the tile's own path), and its admin socket.
  - Tinyauth: its own health probe; once it answers, the engine's local-users check runs
    again before the op ends, and a page-off result counts as a failure (put back).
  - wg-easy: its web port on 127.0.0.1:51821 answers. Its container was made without the
    override file (Dec 5), so its first check may read `drift`: that's resolved by hand on
    the server, not by the update.
  - AutoKuma, the Beszel agent and Diun: running and not restarted for 60 s.
    `mon-socket-proxy` is pinned, so AutoKuma's list never goes away during these.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/updates.go`, `CLAUDE.md`
- Test seams: the engine with fakes: Caddy's validate refusing, Tinyauth's check after.
- Blocked by: 1.2

#### Step 1.4: update all (Size: S)
- Acceptance criteria:
  - One op (`update_all`) updates every entry in state `update`, one at a time, in this
    order: Store apps, media apps, monitoring, then Caddy, Tinyauth, wg-easy last. Each is
    its own update with its own put-back.
  - The first one that fails is put back and the op stops there; the rest stay pending.
    The op's page and record list each entry's outcome (Ronnie, Dec 5).
  - `aurora-store update --all` as root.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/updates.go`, `cmd/aurora-store/main.go`, `CLAUDE.md`
- Test seams: the engine with fakes: an all-good run, a failure in the middle.
- Blocked by: 1.3

### Phase 2: the Store page (aurorapro-control)
Verified when: from store.aurorapro.app, Check now, Update on one container and Update all
work on the server, and the dashboard's Store tile shows the count.

#### Step 2.1: the Updates tab (Size: M)
- Acceptance criteria:
  - A tab listing the four groups: each container's state, the image dates, the reason for
    `pinned`, `drift`, `failed` or "failed last time", an Update button per container with an
    update, Update all, Check now, and the last check's time.
  - The page sends only a container's name from the engine's list. The routes (`GET
    /v1/updates`, `POST /v1/updates/check`, `POST /v1/update`, `POST /v1/update-all`) are
    marked for the page, with the same guards as install: the Tinyauth local-users check
    before each write, the page's Origin and token, the signed-in name for the record only.
  - Updating Caddy cuts the page's own connection for a moment: its op page says so and
    reloads once Caddy answers.
- Verification command: `go vet ./... && go test -count=1 ./...` (the browser test in CI)
- Files likely touched: `store/page/*`, `store/page/templates/*`, `store/api/api.go`, `CLAUDE.md`
- Test seams: the page's handler tests and the browser test against a fake engine.
- Blocked by: 1.4

#### Step 2.2: the tile's count (Size: S)
- Acceptance criteria:
  - `/api/summary` answers `{"installed":N,"catalog":N,"updates":N}`: the count only, never
    names or versions (public, by Ronnie's choice, Dec 5).
  - The Store card in `services.yaml` shows it as a third field, written by install.sh's
    shared `dash_file` block (the same in `stack`; its new sha256 recorded).
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/page/summary.go`, `deploy/install.sh`, `server/stack` (only if
  the shared block changes), `CLAUDE.md`
- Test seams: `summary_test.go`, `dash_test.go`, `TestTheDashboardBlockIsTheSameInBoth`.
- Blocked by: 2.1

### Phase 3: Lumi (proposer socket here, tools in the lumi repo)
Verified when: in the Team lane, "any updates?", "check for updates", "update sonarr" and
"update everything" each end in what the engine did, after an admin's press for an update.

#### Step 3.1: the proposer socket's routes (Size: S)
- Acceptance criteria:
  - The proposer's socket answers `GET /v1/updates`, `POST /v1/updates/check`,
    `POST /v1/update` and `POST /v1/update-all`, on its positive list, to the proposer's uid
    alone. Every container the page may update, plumbing included (Ronnie, Dec 5).
  - Ops started there are recorded as Lumi's (`Who` gains `lumi`), with the pressing admin's
    Discord user id for the record only (never in a log line or on a page).
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/api/propose.go`, `store/engine/journal.go`, `CLAUDE.md`
- Test seams: the proposer tests over a real socket (`TestTheProposerIsAnsweredOverARealSocket`).
- Blocked by: 1.4

#### Step 3.2: Lumi's tools and card (lumi repo, Size: M)
- Acceptance criteria:
  - mcp-store gains `store.updates`, `store.check_updates` and `store.update` (a container's
    name, or all), in the Team lane only.
  - An update is a card an admin presses (as `ops.restart` is), naming what will be updated;
    Lumi's lines after say what the engine did, from its op, never from the model's guess.
  - Nothing of this in the Public lane.
- Verification command: `go vet ./... && go test -count=1 ./...` (lumi)
- Files likely touched: `internal/store/*`, `cmd/mcp-store`, `internal/bot/*`, `README.md`
- Test seams: mcp-store against a fake socket; the card's press path.
- Blocked by: 3.1

### Phase 4: deploys
Each step deploys from merged `main` in order, with its own runbook, after copying the
Store's programs (`.bak-u<step>`), as earlier deploys did. Steps 1.1 to 1.4 can ship as one
deploy; the first real update at deploy is a Store app (Bazarr), then one media app.

## Decision log

| Decision | Chosen option | Why |
| --- | --- | --- |
| Where the buttons live | The Store page and Lumi (Ronnie, Dec 5) | Homepage can't run actions; both ask the one engine |
| What can be updated | Store apps, media apps (Seerr included), monitoring, plumbing (Ronnie, Dec 5) | Everything that pulls from a registry, but Lumi and pinned images |
| How updates are found | A nightly check and Check now; the engine downloads, then compares (Ronnie, Dec 5) | Downloading touches no container; Diun's database is its own format |
| A failed update | The old image back, as every Store op puts itself back (Ronnie, Dec 5) | A bad image never leaves an app down |
| Lumi's reach | Everything the page can, plumbing included, on an admin's press (Ronnie, Dec 5, told a bad plumbing image from a press can lock everyone out) | His call; lumi-gate's restart list still never names Tinyauth or the VPN |
| Update all on a failure | Stop at the first failure, after putting it back (Ronnie, Dec 5) | One bad night can't spread |
| The tile | Shows the count, publicly (Ronnie, Dec 5) | The count only, never names |
| Seerr | With the media apps (Ronnie, Dec 5) | It pulls like they do |
| A drifted container | Refused, with the reason | An update replaces an image, never settings someone changed by hand |
| Old images | Kept 7 days after they're replaced, then pruned by the nightly check | A week for a manual rollback, like the Recycling Bin |
| `stack update` | Left as it is | It's the command line's whole-stack update; changing it isn't asked for |

## Not yet specified

- Step 1.3: Tinyauth v5's health path, read from its image or docs at pickup.
- Step 1.3: the mounts Caddy's validate needs (the Caddyfile, `caddy-apps/`, the Store
  page's socket folder), read from the stack's compose file at pickup.
- Step 1.3: whether wg-easy reads as `drift` (made without the override file).
- Step 2.2: the card's field label and how Homepage's `customapi` shows a third number.

## Always / Never

- Always: one op at a time; journaled; put back on failure; names from the engine's list only.
- Never: Lumi's project or a pinned image; a compose file, `.env` or Caddyfile written; a path,
  project or image from the page or Lumi; an update applied by the nightly check (it only
  checks); a container on no list.

## Progress

| Step | Status |
| --- | --- |
| 1.1 the list and the check | planned |
| 1.2 update one | planned |
| 1.3 plumbing and monitoring | planned |
| 1.4 update all | planned |
| 2.1 Updates tab | planned |
| 2.2 tile count | planned |
| 3.1 proposer routes | planned |
| 3.2 Lumi's tools and card | planned |
| Deploys | planned |
