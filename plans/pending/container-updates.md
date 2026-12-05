# Container updates: check, update one, update all

Asked for by Ronnie on Dec 5, 2026: a way to update every container from the dashboard, and
each one on its own. Decided with him the same day (the decision log below), and revised
after the plan's first review. Tracker: ClickUp (AuroraPro › Lumi › Server), one task per
step, all made before any step starts.

Today `stack update` (command line) pulls and restarts the whole media stack at once, with
no choice of container, no check that it came back, and no way back. Diun checks every six
hours and pings ntfy. Neither covers the Store apps, Seerr, Tinyauth or the monitoring
project as one list, and nothing puts a bad image back.

## What it does

- The engine keeps a list of what can be updated (below), checks it every night and on
  request ("Check now"), and says which containers have a newer image. A check downloads the
  new image under a name of the engine's own and never moves an app's own tag, so nothing
  else that starts a container (`stack`, a deploy, a restart) picks it up unchecked.
- "Update" on one container stops it, copies its databases, recreates it from the image the
  check downloaded, and waits for it to answer. If it doesn't, the old image and the copied
  databases are put back.
- "Update all" does every pending one in a fixed order, and stops at the first that fails
  (after putting that one back).
- The Store page gets an Updates tab; the dashboard's Store tile shows the count; Lumi can
  list, check and update for the owner, in a DM, with the owner's press on a card.

## The containers (from the server, Dec 5)

| Group | Containers | Compose project |
| --- | --- | --- |
| Store apps | bazarr, dozzle, speedtest-tracker, and any app or draft installed later | `/opt/mediastack/apps/<app>/compose.yaml` (the engine's own) |
| Media apps | sabnzbd, prowlarr, sonarr + sonarr4k, radarr + radarr4k, emby, plex, homepage | `mediastack` (`/opt/mediastack/docker-compose.yml` + `docker-compose.override.yml`, `.env`) |
| | seerr | `/opt/mediastack/seerr/compose.yaml` |
| Monitoring | autokuma, beszel-agent, diun | `/opt/mediastack/monitoring/compose.yaml` |
| Plumbing | caddy, tinyauth, wg-easy | `mediastack` (caddy, wg-easy); `/opt/mediastack/tinyauth/compose.yaml` |

sonarr and sonarr4k share one image (`lscr.io/linuxserver/sonarr:latest`), as radarr and
radarr4k do, so each pair is one entry: checked, updated and put back together.

Never updated this way: Lumi's project (`lumi:local` is built from source; `ollama-lumi` is
pinned), and every image pinned to a digest (`socket-proxy`, `dozzle-socket-proxy`,
`mon-socket-proxy`), which change only through a reviewed repo change. Dockge isn't installed.
A container on no list is never touched.

## How an update works

These rules hold in every step below.

1. **A check** (op kind `check`, one at a time with every other op, in Activity), for each
   entry: reads the running container's image and the image reference its compose file
   names; asks the registry for that reference's current digest without pulling; if it
   differs from the running image's, pulls it by digest (`repo@sha256:…`) and tags it
   `aurora-store/candidate:<entry>`. The app's own tag (`:latest`, `:2`, `:v5`) never moves
   in a check. Before pulling, it checks Docker's free disk (at least 10 GiB) and skips the
   rest when short, saying so. Check now runs at most once every 15 minutes (Docker Hub's
   anonymous limits); the nightly one runs at 03:17 America/Indiana/Indianapolis.
2. **An entry's state**: `current`, `update` (with both images' ids and creation dates),
   `pinned` (a digest in its compose file: never asked), `drift` (below), `failed last time`
   (this candidate was tried and put back; it clears when a later check finds another one),
   `missing` (no container), or `unreadable` (the registry or a read failed, in fixed words).
   Kept in `/var/lib/aurora-store/updates.json` (root's 0600) with the check's time.
3. **Drift**: before an update, `docker compose up -d --no-deps --dry-run <service>` must
   plan nothing for that service (its tag still names the running image, so any planned
   change is a compose setting changed since it was started). Anything planned, for it or
   any other container or network, refuses the update with the reason. The check shows the
   same test as `drift`. Fixed by hand: `docker compose up -d --no-deps <service>` in its
   project applies the settings with the image it already runs (the tag hasn't moved).
4. **An update** (op kind `update`, journaled): the caller passes the entry and the candidate
   id it showed; the engine refuses when either has changed since. Then:
   - tag the running image `aurora-store/rollback:<entry>-<op>` (so no prune can take it);
   - stop the container(s);
   - copy its databases into the op's journal folder (below);
   - tag the candidate onto the app's own reference;
   - for Caddy only, validate the live config with it (step 1.3);
   - `docker compose up -d --no-deps <service>` in its project;
   - wait for its probe (below), up to a started app's 10 minutes, ending early when it
     exits, dies or restarts three times.
5. **Put back** (the journal's undo, also run by the next start's recover after a crash):
   stop the container(s), restore the copied databases (removing `-wal`, `-shm` and
   `-journal` files the new version made), tag the rollback image onto the app's reference,
   `up -d --no-deps` again, and wait for the probe again. The entry reads `failed last time`.
   If the old image doesn't answer either, the op ends `rollback_failed`: the app stays down,
   and, as with any such op today, the Store refuses new ops until `aurora-store recover` (or
   `abandon`) on the server. The page, Lumi and the op's log say so plainly.
6. **Databases**: with the container stopped, every SQLite file in its settings folder (the
   host folder mounted at its settings path: `/config` for LinuxServer images, others read at
   step 1.2's pickup), with its `-wal`, `-shm` and `-journal` files, and its main settings
   file, are copied, skipping caches, logs, thumbnails and media metadata (Plex's `Cache`,
   `Media`, `Metadata`; the arrs' `logs.db`). It checks free space for twice their size
   first, and refuses the update when short. The copies hold API keys and password hashes:
   root's 0600 in 0700 folders, never logged.
7. **Clean-up**: the nightly check removes rollback tags and database copies older than 7
   days (by the op's time, not the image's), then removes each such image if no container
   uses it, and candidate tags a later candidate replaced. Only images and copies the engine
   made; never a host-wide prune.
8. **Probes**: a Store app by its catalog check; the others by a probe in the list, on the
   address and port their compose file publishes (the media apps publish on `ADMIN_BIND`)
   and their URL base (Sonarr `/sonarr`, Radarr `/radarr`, the rest read at step 1.2's
   pickup): the arrs' and Prowlarr's `/ping`, SABnzbd's version API, Emby's
   `/System/Info/Public`, Plex's `/identity`, Homepage's and Seerr's status paths; with no
   port, running and not restarted for 60 s.
9. **Projects the engine didn't write**: it runs compose there only when the compose files,
   `.env` and folders are root's alone (not links, nobody else may write), and never logs
   compose's output for them (it can quote `.env` values): fixed words only.

## Phases

### Phase 1: the engine (aurorapro-control)
Verified when: on the server, `aurora-store updates check` lists every container above with
its state, and `aurora-store updates apply <name>` updates one (a Store app first, then one
media app); CI's real-Docker test shows an update, a put-back and a recover.

#### Step 1.1: the list and the check (Size: M)
- Acceptance criteria:
  - The list is in code (entry, containers, group, project folder and files, service, image
    reference, settings path, probe, order). Store apps come from the engine's records. A
    name from the page or Lumi is looked up there; nothing else names a project, path or image.
  - The check, states, drift test, disk floor, throttle and nightly schedule as in "How an
    update works" 1 to 3; the clean-up (7) runs after the nightly check. A check never moves
    an app's tag and never recreates a container.
  - `aurora-store updates list` and `aurora-store updates check`, as root. The nightly check
    is recorded as the engine's own (`Who` gains `schedule`).
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/updates.go` (new), `store/engine/journal.go`,
  `cmd/aurora-store/main.go`, `store/api/api.go` (root's routes), `CLAUDE.md`
- Test seams: the engine with a fake `Runner`; the real-Docker test of step 1.2 also checks.
- Blocked by: none

#### Step 1.2: update one, put back on failure (Size: L, kept whole: the update and its put-back can't ship apart)
- Acceptance criteria:
  - An update, its put-back and recover as in "How an update works" 4 to 6, 8 and 9, for the
    Store apps and the media apps (shared-image pairs together).
  - CI gets a real-Docker job (the runner's daemon and a `registry:2` container): two small
    images pushed under one tag, a check, an update that passes, one whose probe fails and is
    put back, and a crash mid-update put back by recover, each asserting the running image
    id, the tags and a restored database file.
  - `aurora-store updates apply <name>` as root.
- Verification command: `go vet ./... && go test -count=1 ./...`, and the CI job
- Files likely touched: `store/engine/updates.go`, `store/engine/journal.go` (`retag_image`
  and `restore_db` undos), `store/engine/engine.go`, `cmd/aurora-store/main.go`,
  `.github/workflows/*`, `CLAUDE.md`
- Test seams: fakes for each step's branches; the real-Docker job for the mechanism.
- Blocked by: 1.1

#### Step 1.3: plumbing and monitoring (Size: M)
- Acceptance criteria:
  - Caddy: with the candidate tagged onto `caddy:2` inside the op, `docker compose run --rm
    --no-deps -T caddy caddy validate --config /etc/caddy/Caddyfile` (setup.sh's way, so its
    environment and mounts are the service's own); a refusal puts the tag back with nothing
    recreated. Its probe: the Store tile's `/api/summary` through Caddy on the host, a guarded
    host still answering with Tinyauth's login (as `Prober.Address` checks), and
    `/API/SUMMARY` and `/api/summary?x` still going to Tinyauth, so a new Caddy can't open a
    way past it.
  - Tinyauth: its own health path (read at pickup), the same guard checks, and the engine's
    local-users check (`store/api/gate.go`) run again before the op ends, its result handed
    to the gate; a page-off result counts as a failure and is put back.
  - wg-easy: its web port on 127.0.0.1:51821 answers. Its container was made without the
    override file (Dec 5), likely with a since-deleted `wg-easy-init.env`, so it may read
    `drift`; that's fixed by hand as in rule 3, before its first update.
  - AutoKuma, the Beszel agent and Diun: running and not restarted for 60 s.
    `mon-socket-proxy` is pinned, so AutoKuma's container list never goes away meanwhile.
  - Updating Caddy or Tinyauth cuts the Store page's connection for a moment (Tinyauth asks
    for a login again); the op runs on and its page reloads once Caddy answers.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/updates.go`, `store/api/gate.go`, `cmd/aurora-store/main.go`, `CLAUDE.md`
- Test seams: fakes: Caddy's validate refusing, a guard check failing, Tinyauth's page-off.
- Blocked by: 1.2

#### Step 1.4: update all (Size: S)
- Acceptance criteria:
  - One op (`update_all`) updates every entry in state `update`, one at a time: Store apps,
    media apps, monitoring, then Caddy, Tinyauth, wg-easy last. Entries in `failed last time`,
    `drift`, `pinned`, `missing` or `unreadable` are skipped and listed as skipped. Each update
    has its own put-back.
  - The first that fails is put back and the op stops there; the rest stay pending (Ronnie,
    Dec 5). The op's page and record list each entry's outcome.
  - `aurora-store updates apply --all` as root.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/updates.go`, `cmd/aurora-store/main.go`, `CLAUDE.md`
- Test seams: fakes: an all-good run, a failure in the middle, skipped entries.
- Blocked by: 1.3

### Phase 2: the Store page (aurorapro-control)
Verified when: from store.aurorapro.app, Check now, Update on one container and Update all
work on the server, and the dashboard's Store tile shows the count.

#### Step 2.1: the Updates tab (Size: M)
- Acceptance criteria:
  - A tab listing the four groups: each entry's state, both images' dates, the reason for
    anything but `update` and `current`, an Update button per entry with an update, Update
    all, Check now (greyed for 15 minutes after one), and the last check's time.
  - The page sends only an entry's name and the candidate id it showed. The routes (`GET
    /v1/updates`, `POST /v1/updates/check`, `POST /v1/update`, `POST /v1/update-all`) are
    marked for the page, with install's guards: the Tinyauth local-users check before each
    write, the page's Origin and token, the signed-in name for the record only. Activity
    labels the nightly check "Nightly check".
- Verification command: `go vet ./... && go test -count=1 ./...` (the browser test in CI)
- Files likely touched: `store/page/*`, `store/page/templates/*`, `store/api/api.go`, `CLAUDE.md`
- Test seams: the page's handler tests and the browser test against a fake engine.
- Blocked by: 1.4

#### Step 2.2: the tile's count (Size: S)
- Acceptance criteria:
  - `/api/summary` answers `{"installed":N,"catalog":N,"updates":N}`, `updates` counting
    entries in state `update` only: the count, never names or versions (public, by Ronnie's
    choice, Dec 5). When the updates can't be read, `updates` is left out and the other two
    still answer. Kept 30 s, as today.
  - install.sh's tile lines for the Store card show it as a third field (`dash_file` and
    `stack` don't change).
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/page/summary.go`, `deploy/install.sh`, `CLAUDE.md`
- Test seams: `summary_test.go`, `dash_test.go`.
- Blocked by: 2.1

### Phase 3: Lumi (proposer socket here, tools in the lumi repo)
Verified when: in a DM from the owner, "any updates?", "check for updates", "update sonarr"
and "update everything" each end in what the engine did, an update only after the owner's
press; nobody else gets the tools.

#### Step 3.1: the proposer socket's routes (Size: S)
- Acceptance criteria:
  - The proposer's socket answers `GET /v1/updates`, `POST /v1/updates/check`,
    `POST /v1/update`, `POST /v1/update-all`, and `GET /v1/ops/{id}` for ops it started
    (state and each entry's outcome in fixed fields: no names, Discord ids or engine words),
    on its positive list, to the proposer's uid alone. Every entry the page may update,
    plumbing included (Ronnie, Dec 5).
  - Ops started there are recorded as Lumi's (`Who` gains `lumi`), with the owner's Discord
    user id for the record only (never in a log line, a page or an answer).
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/api/propose.go`, `store/engine/journal.go`, `CLAUDE.md`
- Test seams: the proposer tests over a real socket (`TestTheProposerIsAnsweredOverARealSocket`).
- Blocked by: 1.4

#### Step 3.2: Lumi's tools and card (lumi repo, Size: M)
- Acceptance criteria:
  - mcp-store gains `store.updates` (read), `store.check_updates` (it downloads, so a tier of
    its own above read) and `store.update` (an entry or all; guarded, on a card). Like the
    Store's other tools, they're the owner's alone, in a DM (`ToolsFor`), in the admin lane;
    `internal/config`'s lane rules and `deploy/lumi.yaml` change to allow exactly these
    tiers, with tests that refuse them anywhere else.
  - The card names each entry and both images' dates; only the owner's press applies it, and
    it passes the candidate ids the card showed, so a later check can't change what's applied.
  - After the press, Lumi follows the op (`GET /v1/ops/{id}`) to its end, however long
    (Update all can take hours), and says what the engine did, from the op, never the
    model's guess; a restart of Lumi picks the following up again.
- Verification command: `go vet ./... && go test -count=1 ./...` (lumi)
- Files likely touched: `internal/store/*`, `cmd/mcp-store`, `internal/config/config.go`,
  `internal/agent/agent.go`, `internal/bot/*`, `deploy/lumi.yaml`, `README.md`
- Test seams: mcp-store against a fake socket; config's lane tests; the card's press path.
- Blocked by: 3.1

### Phase 4: deploys
Each step deploys from merged `main` in order, with its own runbook, after copying the
Store's programs (`.bak-u<step>`, as earlier deploys did). Steps 1.1 to 1.4 can ship as one
deploy; its first real update is a Store app (Bazarr), then one media app. A rollback of the
programs to an engine without updates: first turn off Lumi's update tools (3.2's lines in
`lumi.yaml`), check no `update` or `update_all` op is open (an older engine can't put one
back), then roll back as CLAUDE.md says.

## CLAUDE.md, as the steps change it

Each step's PR updates the invariants it changes: what the page may ask and its routes (2.1);
the proposer's positive list, now nine routes (3.1); `Who` (`schedule`, `lumi`); the tile's
counts (2.2); Activity's labels; "On the server the engine writes only" (it now also tags and
pulls images, stops and recreates the listed containers in their projects, and keeps
database copies in the journal); the secrets list (the journal's database copies); the
programs' backup names (`.bak-u<step>`) and the rollback order above.

## Decision log

| Decision | Chosen option | Why |
| --- | --- | --- |
| Where the buttons live | The Store page and Lumi (Ronnie, Dec 5) | Homepage can't run actions; both ask the one engine |
| What can be updated | Store apps, media apps (Homepage and Seerr included), monitoring, plumbing (Ronnie, Dec 5) | Everything that pulls from a registry, but Lumi and pinned images |
| How updates are found | A nightly check and Check now (Ronnie, Dec 5), downloading by digest under the engine's own name | A check must never move a tag something else may start |
| A failed update | The old image and its databases back (Ronnie, Dec 5) | Most apps upgrade their database at start; the old image may refuse it |
| Lumi's reach | Everything the page can, plumbing included (Ronnie, Dec 5, told a bad plumbing image can lock everyone out) | His call |
| Who uses it in Lumi | The owner alone, in a DM, pressing the card (Ronnie, Dec 5) | As Lumi's Store tools are today |
| Update all on a failure | Stop at the first failure, after putting it back (Ronnie, Dec 5) | One bad night can't spread |
| The tile | Shows the count, publicly (Ronnie, Dec 5) | The count only, never names |
| A drifted container | Refused, with the reason | An update replaces an image, never settings changed by hand |
| Shared images | sonarr + sonarr4k and radarr + radarr4k as one entry each | One tag: moving it for one moves it for both |
| Old images and copies | Kept 7 days by the engine's own tags, then removed; no host-wide prune | A week for a manual rollback, like the Recycling Bin |
| `stack update` | Left as it is (it still pulls and prunes on its own) | Not asked for; noted in its runbook line |

## Not yet specified

- Step 1.1: how the registry's digest is read without pulling (`docker buildx imagetools
  inspect` or `docker manifest inspect`), chosen by what the server's Docker has.
- Step 1.2: each entry's settings path and URL base beyond the LinuxServer ones, and the
  databases' sizes, read on the server at pickup:
  `find /srv/appdata -maxdepth 8 \( -name '*.db' -o -name '*.sqlite*' \) -printf '%s\t%p\n'`
  (names and sizes only).
- Step 1.3: Tinyauth v5's health path.
- Step 2.2: the card's field label and how Homepage's `customapi` shows a third number.

## Always / Never

- Always: one op at a time; journaled; put back on failure; names from the engine's list only.
- Never: Lumi's project or a pinned image; an app's tag moved outside an update; a compose
  file, `.env` or Caddyfile written; a path, project or image from the page or Lumi; an
  update applied by the nightly check (it only checks); a host-wide prune; a container on no
  list.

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
