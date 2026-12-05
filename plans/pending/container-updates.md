# Container updates: check, update one, update all

Asked for by Ronnie on Dec 5, 2026: a way to update every container from the dashboard, and
each one on its own. Decided with him the same day (the decision log below), and revised
after the plan's first two reviews. Tracker: ClickUp (AuroraPro › Lumi › Server), one task
per step, all made before any step starts.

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
- "Update all" runs one update after another in a fixed order, and stops at the first that
  fails (after putting that one back).
- The Store page gets an Updates tab; the dashboard's Store tile shows the count; Lumi can
  list and check for the owner in a DM, and offer an update on a card only the owner's press
  applies.

## The containers (from the server, Dec 5)

| Group | Containers | Compose project |
| --- | --- | --- |
| Store apps | bazarr, dozzle, speedtest-tracker, and any app or draft installed later | `/opt/mediastack/apps/<app>/compose.yaml` (the engine's own) |
| Media apps | sabnzbd, prowlarr, sonarr + sonarr4k, radarr + radarr4k, emby, plex, homepage | `mediastack` (`/opt/mediastack/docker-compose.yml` + `docker-compose.override.yml`, `.env`) |
| | seerr | `/opt/mediastack/seerr/compose.yaml` |
| Monitoring | autokuma, beszel-agent, diun | `/opt/mediastack/monitoring/compose.yaml` |
| Plumbing | caddy, tinyauth, wg-easy | `mediastack` (caddy, wg-easy); `/opt/mediastack/tinyauth/compose.yaml` |

sonarr and sonarr4k share one image (`lscr.io/linuxserver/sonarr:latest`), as radarr and
radarr4k do, so each pair is one entry: checked, updated and put back together. An entry's
image reference is whatever its compose files name, so an override that moves Emby to
LinuxServer's `:beta` tag (Ronnie, Dec 5) is followed as it is.

Plex: with `VERSION` set to `latest` or `public` (rather than the stack's `docker`), Plex
updates itself inside the container at every start. The Store then updates and puts back
Plex's image and databases, but not the Plex version it downloads on its own: a put-back's
start may update it again. The entry says so whenever its `VERSION` isn't `docker`.

Never updated this way: Lumi's project (`lumi:local` is built from source; `ollama-lumi` is
pinned), and every image pinned to a digest (`socket-proxy`, `dozzle-socket-proxy`,
`mon-socket-proxy`), which change only through a reviewed repo change. Dockge isn't installed.
A container on no list is never touched.

## How an update works

These rules hold in every step below.

1. **A check** (Check now, or the nightly one at 03:17 America/Indiana/Indianapolis) holds
   the engine's one-op lock while it runs, but isn't a journaled op: it changes no container,
   and its outcome is `/var/lib/aurora-store/updates.json` (root's 0600), with its time and
   who asked (the nightly one is `schedule`). For each entry it:
   - asks the Docker daemon for the reference's current registry digest without pulling
     (the API's `GET /distribution/{ref}/json`, over the engine's root socket; never
     `buildx` or `docker manifest`, which the server's CLI may lack);
   - compares that digest (a manifest list's index digest for multi-platform images) with
     the running image's `RepoDigests` entry for the same repository, never with an image id;
     no such entry reads `unreadable`;
   - when they differ, pulls `repo@<digest>` and tags it `aurora-store/candidate:<entry>`;
     a candidate whose image id equals the running one's reads `current`.
   The app's own tag (`:latest`, `:beta`, `:2`, `:v5`) never moves in a check. Before
   pulling, it needs 10 GiB free on Docker's disk, and skips the rest when short, saying so.
   Check now runs at most once every 15 minutes (Docker Hub's anonymous limits).
2. **An entry's state**: `current`; `update` (both images' ids and dates); `pinned` (a digest
   in its compose file: never asked); `tag moved` (its tag names another image than the one
   running, through a pull outside the Store: that image becomes the candidate, so the next
   update applies it with copies and a probe); `settings changed` (below); `stopped` (its
   container isn't running: never started by an update); `failed last time` (this candidate
   was tried and put back); `missing` (no container); `unreadable` (the registry or a read
   failed, in fixed words).
3. **Settings changed**: the running container's `com.docker.compose.config-hash` label
   differs from `docker compose config --hash <service>`, or its
   `com.docker.compose.project.config_files` label from the files the entry names. An update
   would apply more than an image, so it's refused, with the reason. Fixed by hand, only when
   the entry isn't also `tag moved`: `docker compose up -d --no-deps <service>` in its project
   applies the settings with the image it already runs. Right before recreating, the update
   also runs `docker compose up -d --no-deps --dry-run <service>`, and refuses unless every
   line of its output is one the step's test pins (from the server's compose version) as
   recreating only that service's containers; any other line refuses.
4. **An update** (op kind `update`, journaled; one entry). The caller passes the entry, the
   running image id it showed and the candidate id it showed; the engine refuses when any of
   the three has changed since (a `stack update` or a reinstall in between never gets an
   older image applied over it). Then, in order, each undo pushed as the step happens:
   1. tag the running image `aurora-store/rollback:<entry>-<op>`;
   2. tag the candidate onto the app's own reference (push `update_up`, then `retag_image`);
   3. Caddy only: validate the live config with it while the old Caddy keeps running
      (step 1.3); a refusal puts the tag back and ends the op with nothing stopped;
   4. stop the container(s) and copy their databases (rule 6; push `restore_db`);
   5. the dry-run guard (rule 3), then `docker compose up -d --no-deps <service>`;
   6. wait for the probe (rule 8), up to a started app's 10 minutes, ending early when it
      exits, dies or restarts three times.
5. **Put back** (the journal runs undos last-pushed-first, so in this order; the next start's
   recover runs the same after a crash): `restore_db` stops the container(s) and restores the
   copies; `retag_image` tags the rollback image onto the app's reference; `update_up`
   recreates from it and waits for the probe again. The entry reads `failed last time`. If the
   old image doesn't answer either, the op ends `rollback_failed`: the app stays down, and, as
   with any such op today, the Store refuses new ops until `aurora-store recover` (or
   `abandon`) on the server; the page, Lumi and the op's log say so plainly. An engine stop
   during a put-back's wait leaves the op to the next start's recover; it isn't marked
   `rollback_failed`.
6. **Databases**: with the container stopped, every SQLite file in its settings folder (the
   host folder mounted at its settings path, read from `docker inspect`: `/config` for
   LinuxServer images, the others read at step 1.2's pickup), with its `-wal`, `-shm` and
   `-journal` files, the arrs' `logs.db` included, and its main settings file, skipping only
   caches, thumbnails and media metadata (Plex's `Cache`, `Media`, `Metadata`). Each is
   streamed (never read whole: Plex's are GBs) into the op's journal folder and synced, with
   its owner, group and mode recorded; free space for twice their size is checked first, and
   the update is refused when short. A restore puts each back with its recorded owner, group
   and mode (Seerr runs as 1000:1000, the LinuxServer apps as `PUID`), and moves the files the
   new version made beside them (new `-wal`, `-shm`, `-journal`) into the op folder rather
   than deleting them: the Store never deletes app data. The copies hold API keys and
   password hashes: root's 0600 in 0700 folders, never logged.
7. **Clean-up** (after the nightly check): for update ops older than 7 days (by the op's
   time, never the image's), and never one `running` or `rollback_failed`, it untags the
   engine's own tags by name (never by id, never forced), removes the database copies, and
   removes the image each tag held, by its recorded id, only when it has no tags left and no
   container uses it. Candidates of entries gone from the list (an app removed) go the same
   way. Never a host-wide prune.
8. **Probes**: a Store app by its catalog check; the others by a probe in the list, on the
   host address and port `docker inspect` shows it published (`0.0.0.0` read as
   `127.0.0.1`), and its URL base (Sonarr `/sonarr`, Radarr `/radarr`, the rest read at step
   1.2's pickup): the arrs' and Prowlarr's `/ping`, SABnzbd's version API, Emby's
   `/System/Info/Public`, Plex's `/identity`, Homepage's and Seerr's status paths; with no
   published port, running and not restarted for 60 s.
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
    reference as compose resolves it, settings path, probe, order). Store apps come from the
    engine's records. A name from the page or Lumi is looked up there; nothing else names a
    project, path or image.
  - The check and the states as in rules 1 to 3 (the dry-run guard is step 1.2's); clean-up
    (rule 7) after the nightly check. A check never moves an app's tag and never recreates or
    stops a container.
  - `aurora-store updates list` and `aurora-store updates check`, as root.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/updates.go` (new), `store/engine/journal.go` (`Who`
  gains `schedule`), `cmd/aurora-store/main.go`, `store/api/api.go` (root's routes), `CLAUDE.md`
- Test seams: the engine with a fake `Runner` and a fake daemon answer; step 1.2's real-Docker
  job also runs a check against a multi-platform index.
- Blocked by: none

#### Step 1.2: update one, put back on failure (Size: L, kept whole: the update and its put-back can't ship apart)
- Acceptance criteria:
  - An update, its put-back and recover as in rules 3 to 6, 8 and 9, for the Store apps and
    the media apps (shared-image pairs together), with the undo kinds `update_up`,
    `retag_image` and `restore_db` pushed in rule 4's order.
  - CI gets a real-Docker job (the runner's daemon, a `registry:2` container, and a
    multi-platform index pushed with buildx): a check; an update that passes; one whose probe
    fails and is put back; a crash mid-update put back by recover; each asserting the running
    image id, the tags, and a restored database file's content, owner, group and mode.
  - `aurora-store updates apply <name>` as root.
- Verification command: `go vet ./... && go test -count=1 ./...`, and the CI job
- Files likely touched: `store/engine/updates.go`, `store/engine/journal.go`,
  `store/engine/engine.go`, `cmd/aurora-store/main.go`, `.github/workflows/*`, `CLAUDE.md`
- Test seams: fakes for each branch; the real-Docker job for the mechanism; the dry-run
  guard's test against the server's compose version's output.
- Blocked by: 1.1

#### Step 1.3: plumbing and monitoring (Size: M)
- Acceptance criteria:
  - Caddy (rule 4.3): `docker compose run --rm --no-deps -T caddy caddy validate --config
    /etc/caddy/Caddyfile --adapter caddyfile` (setup.sh's way, so its environment and mounts
    are the service's own) with the candidate on the tag and the old Caddy still running.
    Its probe: the Store tile's `/api/summary` through Caddy on the host (an answer from the
    page, its fixed 503 included, means Caddy reached it); a guarded host still answering with
    Tinyauth's login (as `Prober.Address` checks); and `/API/SUMMARY` and `/api/summary?x`
    still going to Tinyauth, so a new Caddy can't open a way past it.
  - Tinyauth: its own health path (read at pickup), the same guard checks, and the engine's
    local-users check (`store/api/gate.go`) run again before the op ends, its result handed
    to the gate; a page-off result counts as a failure and is put back.
  - wg-easy: its web port on 127.0.0.1:51821 answers. Its container was made without the
    override file (Dec 5), likely with a since-deleted `wg-easy-init.env`, so it may read
    `settings changed`; fixed by hand as in rule 3 before its first update.
  - AutoKuma, the Beszel agent and Diun: running and not restarted for 60 s.
    `mon-socket-proxy` is pinned, so AutoKuma's container list never goes away meanwhile.
  - Updating Caddy or Tinyauth cuts the Store page's connection for a moment (Tinyauth asks
    for a login again); the op runs on, and its page reloads once Caddy answers.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/updates.go`, `store/api/gate.go`, `cmd/aurora-store/main.go`, `CLAUDE.md`
- Test seams: fakes: Caddy's validate refusing (nothing stopped), a guard check failing,
  Tinyauth's page-off.
- Blocked by: 1.2

#### Step 1.4: update all (Size: S)
- Acceptance criteria:
  - Update all is a run record (`update_all`, in `updates.json` and Activity) that starts one
    `update` op per entry, one after another, each journaled and put back on its own, so a
    later failure or a crash never undoes an entry that finished. Order: Store apps, media
    apps, monitoring, then Caddy, Tinyauth, wg-easy last.
  - It takes the (entry, running image, candidate) list the caller showed; an entry whose
    images changed since, or that reads anything but `update`, is skipped and listed as
    skipped (`failed last time` too: retried only by its own Update).
  - The first update that fails is put back and the run stops there; the rest stay pending
    (Ronnie, Dec 5). The run lists each entry's outcome. After a crash, the next start
    recovers the open op and marks the run stopped.
  - `aurora-store updates apply --all` as root.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/updates.go`, `cmd/aurora-store/main.go`, `CLAUDE.md`
- Test seams: fakes: an all-good run, a failure in the middle (earlier entries stay
  updated), skipped entries, a crash mid-run.
- Blocked by: 1.3

### Phase 2: the Store page (aurorapro-control)
Verified when: from store.aurorapro.app, Check now, Update on one container and Update all
work on the server, and the dashboard's Store tile shows the count.

#### Step 2.1: the Updates tab (Size: M)
- Acceptance criteria:
  - A tab listing the four groups: each entry's state, both images' dates, the reason for
    anything but `update` and `current`, an Update button per entry in `update` or `failed
    last time` (labelled "Try again"), Update all, Check now (greyed for 15 minutes after
    one), and the last check's time.
  - The page sends only entry names with the image ids it showed. The routes (`GET
    /v1/updates`, `POST /v1/updates/check`, `POST /v1/update`, `POST /v1/update-all`) are
    marked for the page, with install's guards: the Tinyauth local-users check before each
    write, the page's Origin and token, the signed-in name for the record only. Activity says
    "Nightly check" for the scheduled one.
- Verification command: `go vet ./... && go test -count=1 ./...` (the browser test in CI)
- Files likely touched: `store/page/*`, `store/page/templates/*`, `store/api/api.go`, `CLAUDE.md`
- Test seams: the page's handler tests and the browser test against a fake engine.
- Blocked by: 1.4

#### Step 2.2: the tile's count (Size: S)
- Acceptance criteria:
  - `/api/summary` answers `{"installed":N,"catalog":N,"updates":N}`, `updates` counting
    entries in `update` or `tag moved`: the count, never names or versions (public, by
    Ronnie's choice, Dec 5). It reads `updates.json` without waiting on the op lock; when
    that can't be read, `updates` is left out and the other two still answer. Kept 30 s, as
    today.
  - install.sh's tile lines for the Store card show it as a third field (`dash_file` and
    `stack` don't change).
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/page/summary.go`, `deploy/install.sh`, `CLAUDE.md`
- Test seams: `summary_test.go`, `dash_test.go`.
- Blocked by: 2.1

### Phase 3: Lumi (proposer socket here, tools in the lumi repo)
Verified when: in a DM from the owner, "any updates?" and "check for updates" answer, and
"update sonarr" and "update everything" each put up a card whose press by the owner ends in
what the engine did; nobody else gets the tools or can press the card.

#### Step 3.1: the proposer socket's routes (Size: S)
- Acceptance criteria:
  - The proposer's socket answers `GET /v1/updates`, `POST /v1/updates/check`,
    `POST /v1/update`, `POST /v1/update-all`, and `GET /v1/ops/{id}` for ops and runs it
    started (state and each entry's outcome in fixed fields: no names, Discord ids or engine
    words), on its positive list, to the proposer's uid alone. Every entry the page may
    update, plumbing included (Ronnie, Dec 5).
  - Ops started there are recorded as Lumi's (`Who` gains `lumi`), with the owner's Discord
    user id for the record only (never in a log line, a page or an answer).
  - CLAUDE.md says plainly that this socket can now stop and recreate containers, plumbing
    included, and that the engine can't see the owner's press: only Lumi's code (rule: no
    lane lists `store.update`) and the image ids the card bound stand between the socket and
    an update.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/api/propose.go`, `store/engine/journal.go`, `CLAUDE.md`
- Test seams: the proposer tests over a real socket (`TestTheProposerIsAnsweredOverARealSocket`).
- Blocked by: 1.4

#### Step 3.2: Lumi's tools and card (lumi repo, Size: M)
- Acceptance criteria:
  - As the Store drafts' card is built (`lumi.suggest_app` and `storedraft`): mcp-store gains
    `store.updates` and `store.check_updates`, both read tier, the owner's alone, in a DM, in
    the admin lane (`ToolsFor`; a check changes no container, and the engine throttles it).
    The model gets `lumi.suggest_update` (an app tool like `lumi.suggest_app`), which only
    puts up a card in that DM: an entry or all, with each entry's name and both images' dates.
  - The card is its own kind (`PressOwner`, `CardsHere`): only the owner's press applies it,
    and the press calls `store.update` (or the update-all route) from code with the image ids
    the card showed. `store.update` is internal, like `store.propose`: no lane may list it,
    which `internal/config`'s lane rules enforce, with tests.
  - The press saves the engine's op or run id with the approval row; Lumi follows it
    (`GET /v1/ops/{id}`) to its end, however long (Update all can take hours), the kind's
    Recover picking it up again after a restart, and says what the engine did, from the op,
    never the model's guess.
- Verification command: `go vet ./... && go test -count=1 ./...` (lumi)
- Files likely touched: `internal/store/*`, `cmd/mcp-store`, `internal/config/config.go`,
  `internal/agent/agent.go`, `internal/bot/storeupdate.go` (new), `internal/bot/*`,
  `deploy/lumi.yaml`, `README.md`
- Test seams: mcp-store against a fake socket; config's lane tests; the card's press, its
  refusal of anyone but the owner, and Recover.
- Blocked by: 3.1

### Phase 4: deploys
Each step deploys from merged `main` in order, with its own runbook, after copying the
Store's programs (`.bak-u<step>`, as earlier deploys did). Steps 1.1 to 1.4 can ship as one
deploy; its first real update is a Store app (Bazarr), then one media app. A rollback of the
programs to an engine without updates: first turn off Lumi's update card (3.2's lines in
`lumi.yaml`), check no `update` op or update-all run is open (an older engine can't put one
back), then roll back as CLAUDE.md says.

## CLAUDE.md, as the steps change it

Each step's PR updates the invariants it changes: what the page may ask and its routes (2.1);
the proposer's positive list, now nine routes, and what it can change (3.1); `Who`
(`schedule`, `lumi`); the tile's counts (2.2); Activity's labels; "On the server the engine
writes only" (it now also pulls and tags images, stops and recreates the listed containers
in their projects, and restores database files, with their owners and modes, in the listed
apps' settings folders); "The Store never deletes app data" (the new version's side files
are moved into the op folder, not deleted); the secrets list (the journal's database
copies); the programs' backup names (`.bak-u<step>`) and the rollback order above.

## Decision log

| Decision | Chosen option | Why |
| --- | --- | --- |
| Where the buttons live | The Store page and Lumi (Ronnie, Dec 5) | Homepage can't run actions; both ask the one engine |
| What can be updated | Store apps, media apps (Homepage and Seerr included), monitoring, plumbing (Ronnie, Dec 5) | Everything that pulls from a registry, but Lumi and pinned images |
| How updates are found | A nightly check and Check now (Ronnie, Dec 5), by registry digest, downloading under the engine's own name | A check must never move a tag something else may start |
| A failed update | The old image and its databases back (Ronnie, Dec 5) | Most apps upgrade their database at start; the old image may refuse it |
| Lumi's reach | Everything the page can, plumbing included (Ronnie, Dec 5, told a bad plumbing image can lock everyone out) | His call |
| Who uses it in Lumi | The owner alone, in a DM, pressing the card (Ronnie, Dec 5) | As Lumi's Store tools are today |
| Update all on a failure | Stop at the first failure, after putting it back (Ronnie, Dec 5) | One bad night can't spread |
| The tile | Shows the count, publicly (Ronnie, Dec 5) | The count only, never names |
| Changed settings | Refused, with the reason | An update replaces an image, never settings changed by hand |
| Shared images | sonarr + sonarr4k and radarr + radarr4k as one entry each | One tag: moving it for one moves it for both |
| Old images and copies | Kept 7 days by the engine's own tags, then removed; no host-wide prune | A week for a manual rollback, like the Recycling Bin |
| Lumi's list and Check now | Read tier, no card (implementer's choice, for Ronnie's sign-off) | A check changes no container; the engine throttles it |
| A failed-last-time entry | Update all skips it; its own Update ("Try again") retries it (implementer's choice, for Ronnie's sign-off) | A known-bad image shouldn't stop every night's run |
| Nightly checks | Not journaled ops; recorded in `updates.json` (implementer's choice) | A daily Activity line and journal folder for a read-only check is noise |
| `stack update` | Left as it is (it still pulls and prunes on its own) | Not asked for; the check reads its effect as `tag moved` |

## Not yet specified

- Step 1.2: each entry's settings path and URL base beyond the LinuxServer ones, and the
  databases' sizes, read on the server at pickup:
  `find /srv/appdata -maxdepth 8 \( -name '*.db' -o -name '*.sqlite*' \) -printf '%s\t%p\n'`
  (names and sizes only).
- Step 1.2: the server's compose version and its `--dry-run` output, captured for the guard's
  test.
- Step 1.3: Tinyauth v5's health path.
- Step 2.2: the card's field label and how Homepage's `customapi` shows a third number.

## Always / Never

- Always: one op at a time; journaled updates; put back on failure; names and image ids from
  the engine's own list only.
- Never: Lumi's project or a pinned image; an app's tag moved outside an update; a compose
  file, `.env` or Caddyfile written; a path, project or image from the page or Lumi; an
  update applied by the nightly check (it only checks); a host-wide prune; app data deleted;
  a container on no list.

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
