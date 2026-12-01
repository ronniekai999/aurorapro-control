# Store drafts: ask Lumi for an app, install it from the Store

Ticket: ClickUp, AuroraPro › Lumi › Server: "Store drafts: Lumi finds apps, you install from the Store".
Repos: aurorapro-control (the Store, Phase 1) and lumi (the search and the proposals, Phase 2).

Revised Nov 30, after:
- a second review (ChatGPT's, of the plan alone), whose points were checked against the code;
- Ronnie's answers;
- a check of LinuxServer's list (202 images, with their settings);
- two independent reviews of the plan against both repos.

## What it is

Ronnie DMs Lumi: "find me an RSS reader". Lumi:

1. Says what he already runs that does it: the Store's apps, and the stack's own.
2. Searches LinuxServer's own list first (its API, no AI). Then it searches the web with a capped look-up of
   its own, as `lumi.find_title` does for films.
3. Suggests two or three apps, each with who publishes it, when it was last updated, and what it would need
   (the library, the downloads, the arrs). A project LinuxServer doesn't package can be named, labelled as
   such, but gets no card. Or Lumi says nothing fits, or that it isn't a job for a container.
4. Each suggestion that can be a draft gets an approval card in the same DM. Only Ronnie's press proposes
   it: a **draft** lands on the Store page, marked as Lumi's. The model can only raise the card, never
   propose.
5. He opens the draft on the page and reads the usual review, with Lumi's own words set apart from the
   Store's. He can turn on library writes or the stack network, then presses Install, or Discard.

Lumi never installs, and never writes compose text, a catalog entry or a setting. It sends a small
**draft** (below), and the engine's own code builds the `catalog.App` from it. The safety rests on what the
engine builds, never on the proposer's honesty.

What a compromised proposer could still do:
- queue any real LinuxServer image, with misleading text;
- fill the queue (10 drafts).

What it can't do:
- make the engine build anything a hand-made entry couldn't;
- reach past the app's own new settings folder and the library, which stays read-only unless Ronnie turns
  writes on;
- install anything.

## The draft

What a proposer sends, and all it can send (`catalog.Draft`; `DecodeDraft` refuses any other field, more
than 64 KiB, or anything after the object):

- LinuxServer's name for the image (`freshrss`, for `lscr.io/linuxserver/freshrss:latest`). This is also the
  app's ID and its name: LinuxServer has no display name, and a name must not be model text.
- A one-sentence summary, cut from LinuxServer's description by code.
- LinuxServer's categories (comma-separated), and its version and build date as seen.
- The web port inside the container.
- The container paths LinuxServer lists as required; mcp-store adds `/config` when an image lists none.
- What it left out (optional ports, volumes and settings), for the review.

**No settings in v1 (Ronnie, Nov 30).** The Store sets PUID, PGID, TZ and UMASK, as it does for every
LinuxServer app, and nothing else. That closes every route through a setting:
- `DOCKER_MODS`, `FILE__` and `S6_`;
- anything LinuxServer's start-up feeds a shell (`ATTACHED_DEVICES_PERMS`);
- the runtimes' option variables (`NODE_OPTIONS`, `PERL5OPT`, `BASH_ENV`);
- proxies;
- every secret.

**What the engine enforces** (`CheckDraft`, then `App.Check()` on the result; step 1.1, written):
- **The name** works as an app ID: letters, digits and single dashes, at most 31 characters. No registry,
  tag, digest, dot or slash.
- **The name isn't already used.** It must not be a catalog app's, in `Taken`, or `Reserved`. `Taken` covers
  the stack's, monitoring's and Lumi's containers and compose projects, and the stack command's own apps; a
  test holds it to the compose files.
- **The text is plain.** Every character is printable (`unicode.IsPrint`), on one line, with no double quotes,
  backslashes, `$`, backticks or braces. Homepage replaces `{{HOMEPAGE_VAR_*}}` in labels with its own
  settings, the stack's API keys among them, so `App.Check` also refuses `{{` in any entry's name or summary.
- **Volumes** come only from a fixed table:
  - `/config` is the app's own folder, and a draft must mount it.
  - `/tv`, `/movies`, `/music`, `/books`, `/data/tvshows`, `/data/movies` and the like are the library
    (`DATA_ROOT/media`).
  - `/downloads` and `/data` are downloads and library together (`DATA_ROOT`, as the stack's arrs see it).
  - All but `/config` are read-only unless Ronnie turns writes on.
  - `/data` is allowed only for the library categories. That is a fit rule kept where the engine can apply
    it: the category is the proposer's word, and read-only is what keeps the library safe.
- **The built App** has no stack network unless chosen, and no settings, key, first login, widget, proxy
  network, schedule or public path. Its login is "none" (assumed), its default settings add no Uptime Kuma
  check, and its health check is the front page's (D9).

**What mcp-store enforces** (from LinuxServer's settings, which the engine can't read). There is no card for
an image that:
- is deprecated;
- needs a required setting beyond PUID, PGID, TZ and UMASK (those four it strips);
- doesn't have exactly one required port;
- has a required volume the table lacks;
- needs privileged mode or host networking;
- has a required `caps`, `devices`, `custom` (`shm_size`, 90 images), `security_opt`, `hostname` or
  `mac_address` entry;
- has a name the engine's catalog answer lists as taken.

Of LinuxServer's 202 images, 33 pass both sets of rules (Nov 17 list), among them Jellyfin, Lidarr,
Tautulli, Ombi, Kavita, Calibre-Web, Jackett, NZBGet and FreshRSS. Sonarr, Radarr, Prowlarr and SABnzbd would
pass too, but are refused as the stack's own. The first category the group table knows sets the default
group.

## Phases

Phase 1's steps merge one at a time. None of them changes the server until `deploy/install.sh` runs, so they
deploy together at 1.8, from merged `main`. That is the batching CLAUDE.md allows for steps that build on
each other.

### Phase 1: the Store takes drafts (aurorapro-control)

Verified when, at step 1.8 on the server:
- a draft proposed with `aurora-store propose <file>` (root) shows on the Store page;
- it installs through the usual op and undoes cleanly;
- the proposer's socket answers only its four routes, and only its own uid;
- the existing socket, the page's existing routes and every hand-made app behave as before.

#### Step 1.1: the draft type and its rules (Size: S)
- Acceptance criteria:
  - `catalog.Draft`, `DecodeDraft`, `CheckDraft` and `Draft.App(hostPort, Choices)`, as "The draft" says.
    Also `Health.FrontPage`, and a draft's `Defaults()` adds no Kuma check.
  - Table tests for every engine refusal. The built App is pinned whole, for a settings-only draft and for
    a library draft under both choices, with field counts for `App`, `Health` and `Volume`.
    Mutation-checked: deleting each rule fails a test.
  - The 33 drafts that LinuxServer's Nov 17 list gives (`store/catalog/testdata/linuxserver-drafts.json`)
    each decode and pass. Hand-made apps' tests pass untouched.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/catalog/{draft,draft_test,catalog}.go`, `store/catalog/testdata/linuxserver-drafts.json`
- Test seams: the catalog's own tests. `Taken` is held to `server/docker-compose.yml`,
  `server/monitoring/compose.yaml` and `server/stack`, and its other names each have a refusal case.
- Blocked by: none

#### Step 1.2: drafts kept, proposed and discarded from the command line (Size: M)
- Acceptance criteria:
  - **Storage.** Drafts are kept root-only in `/var/lib/aurora-store/drafts/<draft id>.json`. Each file
    holds:
    - the draft, as `DecodeDraft` read it and re-encoded, never the raw bytes. Go's JSON reads names
      case-insensitively and takes the last of a duplicate key, and the file must mean the same to anything
      that reads it;
    - when it was proposed;
    - once settled outside an op, how it ended: discarded or expired, and by whom.

    The engine assigns draft ids and never reuses them. A draft never changes once proposed.
  - **Proposing.** Propose refuses:
    - an App ID that already has a waiting, installing or installed draft;
    - an 11th waiting draft.

    A draft waits at most 7 days. Proposing runs no docker or caddy and takes no op lock.
  - **The lookup.** One lookup by App ID replaces `catalog.Get` at engine.go 165, journal.go 378, remove.go
    39, review.go 308, tilekey.go 27, api.go 265, 338, 451, 479 and main.go 293.
    - It returns the catalog App, or else the live Draft. For an installed draft it also returns the
      record's port and choices (1.3 defines those fields), so callers build the App with `Draft.App`. The
      catalog always wins.
    - `catalog.Apps` stays where it means the hand-made catalog: api.go 286 (`/v1/catalog`, which stays
      hand-made only) and main.go 140, 190 and 317. The page process keeps its own `catalog.Get`
      (`flow.go`), since drafts have no first login.
  - **Commands.** Root-only `aurora-store propose <file>`, `drafts` and `discard <draft id>`. Discard
    refuses a draft that is installing or installed. No listing shows who discarded a draft.
    - The command line's `-no-kuma` only ever turns Kuma off. It never turns it on over an app's default.
  - **CLAUDE.md and comments.**
    - CLAUDE.md's "the engine writes only" gains `drafts/`.
    - Its "the socket also answers recover and abandon, to root only" gains propose, drafts and discard.
    - The comments that say nothing reaching the engine adds an app (`catalog.go`, `api.go`, `render.go`)
      and engine.go's package comment are reworded.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/{drafts,engine,journal,remove,review,tilekey}.go`, `store/api/api.go`, `store/catalog/catalog.go`, `store/render/render.go`, `cmd/aurora-store/main.go`, `CLAUDE.md`
- Test seams:
  - the engine's tests with a temporary state folder;
  - restart persistence (a new engine reads the drafts back);
  - a duplicate-key, mixed-case draft stored re-encoded;
  - an 11th draft and a second live draft for one ID, both refused.
- Blocked by: 1.1

#### Step 1.3: a draft's review (Size: M)
- Acceptance criteria:
  - **The record.** `Record` (journal.go) and `Op` gain a draft's id, its host port and its choices. A
    draft's install op also records "made the settings folder" (1.4 writes them). `App` gains a field for
    Lumi's own words (summary, version, build date, left-out items), kept out of `Notes`, so the review can
    set them apart.
  - **What the review refuses.** It refuses a draft that isn't waiting. It refuses a Kuma check for a
    `FrontPage` app, whatever the request says. It refuses a draft whose ID:
    - has a settings folder (`APPDATA/<id>`), unless the journal shows this draft id's own install made it;
    - is a compose project already (a container labelled `com.docker.compose.project=<id>`);
    - has a network `<id>_default`.
  - **Port and hash.** The review picks the lowest free host port in 9100–9199, avoiding every app's port,
    installed drafts' included (from their records). The review hash covers the draft id, the port and the
    choices.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/{review,journal}.go`, `store/catalog/{catalog,draft}.go`, `store/api/api.go`
- Test seams: the engine's review tests against the fake Docker:
  - a busy port and an installed draft's port;
  - a foreign settings folder, a foreign compose project and a foreign network;
  - a discarded draft;
  - a Kuma request.
- Blocked by: 1.2

#### Step 1.4: installing and undoing a draft (Size: M)
- Acceptance criteria:
  - **Install.** It re-runs `CheckDraft` and refuses a draft that isn't waiting. It writes 1.3's fields,
    plus the pulled image's digest and version label, into the op and the record. The front-page check
    (D9) passes on 2xx, 3xx, 401 and 403. Hand-made apps keep exact-200.
  - **State.** A draft's installing, installed, failed and undone states are read from the journal's ops
    that name it, never written separately, so a crash leaves nothing to reconcile.
    - A failed or abandoned install leaves the draft waiting, so it can be tried again until it expires.
    - Recover handles a draft's op as any other.
    - Undo works from the record alone (draft id, port, choices), even once the draft file is gone.
  - **Command line and tile.** `aurora-store list` adds installed drafts to its own output, so `stack list`
    and `stack undo` reach them. `/v1/catalog` and the tile's catalog count stay hand-made only, while the
    tile's installed count includes drafts. `aurora-store install` refuses a draft (D2); undo works.
- Verification command: `go vet ./... && go test -count=1 ./...` and `bash tests/stack-store.sh` (as CI runs it)
- Files likely touched: `store/engine/{engine,install,remove,journal}.go`, `store/system/system.go`, `store/page/summary.go`, `cmd/aurora-store/main.go`, `tests/stack-store.sh`
- Test seams:
  - an engine install and undo of a draft against the fake Docker;
  - the probe's status table: 200, 302, 401 and 403 pass; 400, 404 and 500 fail;
  - a crash between steps, recovered;
  - a failed install retried;
  - undo with the draft file removed.
- Blocked by: 1.3

#### Step 1.5: the proposer's socket (Size: M)
- Acceptance criteria:
  - **The socket.** `/run/aurora-store-propose/propose.sock`, root and group `aurora-store-propose`, mode
    0660.
    - It answers four routes only: catalog (here it also lists the taken names and catalog IDs),
      installed, propose and drafts.
    - It has a positive route list, read timeouts and a connection cap.
    - Tested with uid 0 and the proposer's uid: every route the main socket has (iterated from its own
      list, so later routes are covered too) is refused, except those four.
    - A caller with uid 65532 is refused. The proposer's uid belongs to its own system user, which
      install.sh makes.
  - **The folder.** `/etc/tmpfiles.d/aurora-store-propose.conf` makes it: `d /run/aurora-store-propose 0750
    root aurora-store-propose -`. tmpfiles runs before Docker at boot, so mcp-store's mount never holds a
    stale folder; the engine only remakes the socket inside it. The unit's ordering is unchanged: it needs
    Docker for recovery, so `Before=docker.service` would be a cycle.
  - **CLAUDE.md.** The invariants name the second socket, the proposer's uid and the propose folder. The
    Workflow bullet on what install.sh installs gains the user and the tmpfiles entry.
- Verification command: `go vet ./... && go test -count=1 ./...` and `bash -n deploy/install.sh`. CI also runs
  install.sh's user block, cut out between markers as `install_test.go` does for `read_settings`, and checks
  the tmpfiles line's content.
- Files likely touched: `store/api/{api,propose}.go`, `cmd/aurora-store/main.go`, `deploy/{install.sh,aurora-store-propose.conf}`, `deploy/install_test.go`, `CLAUDE.md`
- Test seams: the api tests' peer-uid fake; install.sh's blocks between markers.
- Blocked by: 1.2

#### Step 1.6: drafts listed and reviewed on the Store page (Size: M)
- Acceptance criteria:
  - **The section.** A "Suggested by Lumi" section lists waiting drafts. Each opens the usual review, with
    Lumi's words set apart and labelled as Lumi's (1.3's field), along with:
    - LinuxServer's version and date;
    - that the install pulls whatever `:latest` is then;
    - what was left out;
    - two switches, both off by default: library writes and the stack network.
  - **Text.** Long or odd text is clipped and wrapped on the page, so no line paints over another.
- Verification command: `go vet ./... && go test -count=1 ./...` (the browser test runs in CI's Chromium)
- Files likely touched: `store/page/{flow,lists,page}.go`, `store/page/templates/*`
- Test seams: the page's e2e and browser tests, with a waiting draft in the fake engine.
- Blocked by: 1.4

#### Step 1.7: installing, discarding and undoing drafts on the page (Size: M)
- Acceptance criteria:
  - **Install and Discard.** Install names the draft id with the two switches, and the engine maps it to the
    App ID. Discard is a page route (Ronnie only, `pageMayChange` as install's). The page still sends no
    image, path or compose text.
  - **Tabs.** The Installed and Activity tabs show an installed draft, found by its record's draft id, with
    its page and undo.
  - **CLAUDE.md.** "The Store page can ask the engine only to…" and the route list gain drafts, Discard and
    the two switches.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/page/{flow,lists}.go`, `store/page/templates/*`, `store/api/api.go`, `CLAUDE.md`
- Test seams: the page's e2e tests: install a draft with each switch, discard one, undo an installed one.
- Blocked by: 1.6

#### Step 1.8: Phase 1 on the server (Size: S)
- Acceptance criteria:
  - **Deploy.** From merged `main`, after backing up both programs, run `deploy/install.sh`. For a rollback,
    undo every installed draft first, as CLAUDE.md's rollback note says for apps an older engine's catalog
    lacks. The tmpfiles entry and the new user are harmless to leave behind.
  - **The socket on the server.**
    - `stat -c '%a %U:%G'` shows the folder as `750 root:aurora-store-propose` and the socket as
      `660 root:aurora-store-propose`.
    - A throwaway container run as the proposer's uid and gid, with the folder mounted read-only, gets
      `GET /v1/catalog` and is refused `POST /v1/install`.
    - A container with uid 65532 is refused.
    - All three hold again after `systemctl restart aurora-store`.
  - **Try.** Propose FreshRSS's draft as root, then review, install and undo it on the Store page. Every
    hand-made app's review is unchanged, and `/v1/catalog` lists the same three.
- Verification command: `docs/store-drafts-deploy.md`, the runbook written in this step (names, modes and
  counts only).
- Blocked by: 1.5, 1.7

### Phase 2: Lumi finds and proposes (lumi)

Verified when (2.7): in Ronnie's DMs, "find me an RSS reader" suggests FreshRSS with a card, and his press puts
a draft on the Store page.

#### Step 2.1: `internal/store`, LinuxServer's list and the fit rules (Size: M)
- Acceptance criteria:
  - **The client and fit rules.** A LinuxServer API client, cached 6 h with at most one fetch at a time,
    plus the fit rules above. Each image is marked whether it can be a draft and, if not, why.
  - **The builder.** It builds the draft JSON by code:
    - the summary is cut at the first sentence and stripped to the engine's characters;
    - PUID, PGID, TZ and UMASK are stripped;
    - `/config` is added when no volume is listed.

    What reaches the model from `store.search` and `store.inspect` is code-cut text too: name, summary,
    category, version and date, and why an image can't be a draft. Never raw descriptions.
  - **Pure code**, with a shared fixture: functions over LinuxServer's data and the engine's catalog answer.
    A vendored LinuxServer snapshot (`internal/store/testdata/linuxserver.json`, Nov 17) builds the 33
    drafts. The test compares them byte for byte with a copy of aurorapro-control's
    `linuxserver-drafts.json`, which the engine's own test decodes.
    - This step regenerates both copies from its builder, with an aurorapro-control PR for that file.
    - A later refresh of the snapshot does the same.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `internal/store/`, `internal/store/testdata/`
- Test seams: the snapshot's real shapes (`/audiobooks:ro`, two ports, `shm_size`, comma-separated
  categories), and an image whose description carries instructions.
- Blocked by: 1.1

#### Step 2.2: mcp-store and its deploy wiring (Size: M)
- Acceptance criteria:
  - **The container.** `mcp-store` runs as the proposer's uid and gid. Lumi's `install.sh` reads them with
    `getent` and writes `STORE_PROPOSE_UID`/`STORE_PROPOSE_GID` into `.env`. It turns on a `store` compose
    profile only when that user exists.
    - Like mcp-ops: read-only, every capability dropped, no new privileges.
    - Behind its own `MCP_STORE_TOKEN`, which only `lumi` holds.
  - **Tools.**
    - `store.installed`: the Store's apps and drafts, plus the taken names.
    - `store.search`, `store.inspect` and `store.status`.
    - `store.propose`: internal through config validation, as `merge.` and `accounts.` are. Validation also
      keeps `store.*`, `lumi.find_app` and `lumi.suggest_app` to the admin lane, as a backstop to 2.4's
      owner filter.
  - **`mcp-store check`** says whether the socket answers and LinuxServer's API is reachable.
- Verification command: `go vet ./... && go test -count=1 ./...` and `bash -n deploy/install.sh`
- Files likely touched: `cmd/mcp-store/`, `internal/config/config.go`, `Dockerfile`, `README.md`, `deploy/{compose.yaml,install.sh,lumi.yaml}`
- Test seams: a fake engine socket; config validation refusing `store.propose` in a lane and `store.*` in a
  member lane.
- Blocked by: 1.5, 2.1

#### Step 2.3: `lumi.find_app`, the web look-up (Size: S)
- Acceptance criteria:
  - **The look-up.** A look-up of its own, as `lumi.find_title`: web search only, on the domains lumi.yaml
    lists (github.com, docs.linuxserver.io, awesome-selfhosted.net and selfh.st by default).
  - **What the model gets.** Its JSON answer is cleaned by code, as `webTitles` cleans titles.
    - Names LinuxServer's list has come back as `linuxserver: [names]`.
    - Any other project comes back only as a plain name passed through `plainTitle`, at most five, with a
      label.
    - Links never reach the model. Code turns them into https link buttons (`Labeled.Links`) for Ronnie,
      only on the configured domains, as a bare `/owner/repo`-style path with no query or fragment.
  - **Caps.** In lumi.yaml: 3 searches a look-up and 10 look-ups a day, on Sonnet. Answers are cached by the
    lower-cased request for 24 h. It stops when the day's limit is spent.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `internal/bot/findapp.go`, `internal/config/config.go`, `deploy/lumi.yaml`
- Test seams: the find_title tests' fakes; a page whose name or link carries instructions.
- Blocked by: 2.1

#### Step 2.4: only the owner, only in DMs (Size: S)
- Acceptance criteria: `store.*`, `lumi.find_app` and `lumi.suggest_app` are filtered out of the offered set
  unless the caller is the owner (`Cfg.IsOwner`) in a DM (`ChannelKey == "dm"`). The filter sits where the
  tool set is built (agent.go's `LaneTools` call) and where the prompt is built (`promptFor`), so neither
  shows them.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `internal/agent/agent.go`, `cmd/lumi/main.go`
- Test seams: scripted runs as a promoted backup on the admin lane, as a second primary admin, and as the
  owner in a thread.
- Blocked by: 2.2

#### Step 2.5: the storedraft card (Size: M)
- Acceptance criteria:
  - **The kind.** A new approval kind, `storedraft`:
    - `Bind` is `image@LinuxServer version`, so each suggestion gets its own card;
    - a new `PressOwner` policy (the owner only), checked in `mayPress` before its admin shortcut, and named
      in the policy words;
    - 24 h, as tool approvals.
  - **Placement.** The card goes in the DM it was asked in, through a new branch in `proposeAction`
    (which tries the desk first today), pinging no one else. `lumi.approvals` and the nightly digest list
    it like any card.
  - **Raising and running.** The builtin `lumi.suggest_app {image}` only raises the card. The press runs
    `store.propose` from code. Run is safe to repeat (an "already waiting" refusal counts as done), and
    Recover settles the outcome from `store.status`.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `internal/bot/{actions,bot,findapp}.go`, `internal/prompt/prompt.go`, `internal/config/config.go`
- Test seams: the bot world's fake tools. Presses tested:
  - someone else's;
  - a promoted admin's;
  - a second primary admin's;
  - on an expired card;
  - on two suggestions at once;
  - a press repeated after a restart.
- Blocked by: 2.3, 2.4

#### Step 2.6: the claim check (Size: S)
- Acceptance criteria: Lumi never says an app is installed or set up unless `store.status` says so. The claim
  check is in both the Go code and the try suite's Python copy, both reading `claims.json`.
- Verification command: `go vet ./... && go test -count=1 ./...` and `python3 -m unittest deploy/test/try/test_try_suite.py`
- Files likely touched: `internal/agent/{agent,slips}.go`, `deploy/test/claims.json`, `deploy/try-suite.py`
- Test seams: the claim tests in both languages.
- Blocked by: 2.5

#### Step 2.7: deploy and the live try (Size: S)
- Acceptance criteria:
  - **Deploy.** Lumi's `install.sh --no-model`. Then the live `lumi.yaml` edits that install.sh never makes:
    - `servers.store`;
    - the admin lane's `store.*` tools, `lumi.find_app` and `lumi.suggest_app`;
    - the look-up's caps.

    Then `lumi check-config` and `docker compose up -d lumi mcp-store`.
  - **Try.** Ronnie's DM test as above, then a draft installed and undone from the page.
- Verification command: `docs/store-drafts-deploy.md`'s Lumi part (`mcp-store check`, `lumi check-config`, the
  containers' states, `aurora-store drafts`).
- Blocked by: 1.8, 2.6

## Decision log

| Decision | Chosen option | Why |
| --- | --- | --- |
| D1. What Lumi sends | A small draft; the engine's code builds the `catalog.App` | Safety rests on what the engine builds, not on the proposer's honesty. (ChatGPT's D.) |
| D2. Who installs | Ronnie, on the Store page only; the command line can't install a draft, but can undo one | The page's review shows where each field came from. |
| D3. How Lumi reaches the engine | A second socket, four routes on a positive list, its own group and uid | The uid is the boundary, not the mount. The page's socket stays as it is. |
| D4. Two sets of draft rules | The engine enforces what it can see, with the review's runtime checks (settings folder, compose project, network); mcp-store applies the fit rules from LinuxServer's settings | The engine is offline. Its rules keep the server safe; mcp-store's keep a draft from being a broken app. |
| D5. Where the internet is reached | Lumi and mcp-store only; the engine and the page stay offline | The engine is root, and the page is sandboxed with no network. |
| D6. Search breadth | Broad; only LinuxServer images become drafts (Ronnie, Nov 30) | Other projects can be named, with a label. |
| D7. Who chooses | Ronnie's press on a `storedraft` card (owner only, 24 h); the model can only raise it | The prompt can't be what stops a proposal. (ChatGPT's C.) |
| D8. The image | The tag (`:latest`). The review shows LinuxServer's version and date; the op records the pulled digest and version label (Ronnie, Nov 30) | The stack's LinuxServer apps already run `:latest`. Nothing updates Store apps on its own (`stack update` pulls only the main stack), so a pin would need an update path that doesn't exist. The install pulls whatever `:latest` is when Ronnie installs. |
| D9. A draft's health check | `/` answering 2xx, 3xx, 401 or 403 (Ronnie, Nov 30, as "below 500", narrowed after review) | LinuxServer names no health path, and apps send `/` to their login. A 400 from an HTTPS-only port, a stray 404, a 5xx or no answer fails, and the install is put back. |
| D10. Who and where | Ronnie only (`IsOwner`), in his DMs (`ChannelKey == "dm"`), with the tools filtered per caller | Proposing reaches the root engine's queue, and a look-up costs money. |
| D11. Look-up limits | 3 searches a look-up, 10 look-ups a day, Sonnet, in lumi.yaml (Ronnie, Nov 30) | At most 30 searches a day, about $0.30 plus tokens. |
| D12. Settings | None in v1 (Ronnie, Nov 30) | Closes every route through a setting, at the cost of about three apps. |
| D13. Names and storage | The ID is LinuxServer's name. It is refused when taken; its settings folder must be new or the draft's own; at most one live draft per ID | `sonarr` and friends are draftable on LinuxServer, and their live settings folders would be mounted and re-owned. |
| D14. Draft state | Waiting, discarded and expired live in the draft's file. Installing, installed, failed and undone come from the journal; a failed or abandoned install leaves the draft waiting | One source per state, so a crash leaves nothing to reconcile. |
| D15. What the model sees | Code-cut text only: LinuxServer names, summaries cut by code, plain project names; never raw descriptions or links | `find_title`'s rule: nothing from the web reaches the conversation as written. The admin lane has write tools that need no card. |

Assumptions (they stand unless Ronnie changes them):
- A draft's tile icon is a generic one (`mdi-package-variant`).
- A category the group table lacks goes to "Run the server".
- The Store's phase deploys before Lumi's.

## Not yet specified

- Phase 2: the exact prompt wording, settled at its pickup against the try suite.
- Checked on the server at 1.3's pickup, and again at 1.5:
  - whether Docker remaps user namespaces (that would break every uid check, so it's checked again at 1.5);
  - whether the userland proxy hides a port from the free-port check.
- Later, out of v1:
  - other publishers;
  - settings;
  - a per-app storage folder (for Nextcloud-style `/data`);
  - finer library folders (`media/tv`);
  - an update path for Store apps;
  - co-admins proposing;
  - apps needing app-specific handling (those stay hand-made).

## Always / Never

- Always:
  - the engine builds every draft and checks it with the hand-made rules plus its own, again at install;
  - Ronnie installs;
  - the review sets apart what Lumi wrote, where it came from and what was left out.
- Never:
  - compose text, a catalog entry or a setting from a model;
  - a proposal without Ronnie's press;
  - a route that lets Lumi install, remove or change an app;
  - internet access for the engine or the page;
  - a secret in a draft;
  - a Tinyauth name in any listing.

## Progress

| Step | Status |
| --- | --- |
| 1.1 The draft type and its rules | written, in review |
| 1.2 Drafts kept, proposed, discarded | planned |
| 1.3 A draft's review | planned |
| 1.4 Installing and undoing a draft | planned |
| 1.5 The proposer's socket | planned |
| 1.6 Drafts listed and reviewed on the page | planned |
| 1.7 Installing, discarding and undoing on the page | planned |
| 1.8 Phase 1 on the server | planned |
| 2.1 internal/store | planned |
| 2.2 mcp-store and its wiring | planned |
| 2.3 find_app | planned |
| 2.4 Only the owner, only in DMs | planned |
| 2.5 The storedraft card | planned |
| 2.6 The claim check | planned |
| 2.7 Deploy and the live try | planned |
