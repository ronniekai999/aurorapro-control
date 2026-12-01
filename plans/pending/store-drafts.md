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
- **The text is plain.** Every character is printable (`unicode.IsPrint`), on one line, with no quotes,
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

### Phase 1: the Store takes drafts (aurorapro-control)

Verified when (step 1.7, on the server):
- a draft proposed with `aurora-store propose <file>` (root) shows on the Store page;
- it installs through the usual op and undoes cleanly;
- the existing socket, the page's existing routes and every hand-made app behave as before.

#### Step 1.1: the draft type and its rules (Size: S)
- Acceptance criteria:
  - `catalog.Draft`, `DecodeDraft`, `CheckDraft` and `Draft.App(hostPort, Choices)` as "The draft" says;
    `Health.FrontPage`; a draft's `Defaults()` adds no Kuma check.
  - Table tests for every engine refusal; the built App pinned whole, with `App` and `Health` field counts.
    Mutation-checked: deleting each rule fails a test.
  - Hand-made apps' tests pass untouched.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/catalog/{draft,draft_test,catalog}.go`
- Test seams: the catalog's own tests; `Taken` is held to `server/docker-compose.yml`,
  `server/monitoring/compose.yaml` and `server/stack`.
- Blocked by: none

#### Step 1.2: drafts kept, proposed and discarded from the command line (Size: M)
- Acceptance criteria:
  - **Storage.** Drafts are kept root-only in `/var/lib/aurora-store/drafts/<draft id>.json`. Each holds the
    draft as `DecodeDraft` read it and re-encoded, never the raw bytes: Go's JSON reads names
    case-insensitively and takes the last of a duplicate key, and the file must mean the same to anything
    that reads it. Each also holds when it was proposed and, once decided, how it ended (discarded or
    expired, and by whom). The engine assigns ids and never reuses them, and a draft never changes once
    proposed.
  - **Proposing.** Propose refuses an App ID that has a waiting, installing or installed draft. It also
    refuses when 10 drafts are waiting. A draft waits at most 7 days. Proposing runs no docker or caddy and
    takes no op lock.
  - **Lookup and commands.**
    - One lookup by App ID serves catalog apps and drafts, with the catalog always winning. It replaces
      `catalog.Get` at engine.go 165, journal.go 378, remove.go 39, review.go 308, tilekey.go 27, and at
      api.go 265, 338, 451, 479 and main.go 293. `catalog.Apps` stays where it means the hand-made catalog
      (main.go 140, 190, 317); api.go 286 joins the lookup. The page process keeps its own `catalog.Get`
      (`flow.go`): drafts have no first login.
    - Root-only commands: `aurora-store propose <file>`, `drafts` and `discard <draft id>`. No listing of
      drafts shows who discarded one.
    - CLAUDE.md's "the engine writes only" gains `drafts/`. The comments that say nothing reaching the
      engine adds an app (`catalog.go`, `api.go`, `render.go`) are reworded now.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/{drafts,engine,journal,remove,review,tilekey}.go`, `store/api/api.go`, `store/catalog/catalog.go`, `store/render/render.go`, `cmd/aurora-store/main.go`, `CLAUDE.md`
- Test seams: the engine's tests with a temporary state folder; restart persistence (a new engine reads the
  drafts back); a duplicate-key, mixed-case draft stored re-encoded.
- Blocked by: 1.1

#### Step 1.3: a draft's review (Size: S)
- Acceptance criteria:
  - **Host port.** The review of a draft picks the lowest free host port in 9100–9199, avoiding any app's
    port including installed drafts', since their port is kept in the Store's record (`store.json`). The
    review hash covers it, so a port taken meanwhile forces a new review.
  - **Settings folder.** The review refuses a settings folder (`APPDATA/<id>`) unless no folder exists or
    the journal shows an earlier install of this draft's image made it.
  - **Text.** The review sets Lumi's text (summary, version, build date, left-out items) apart from the
    Store's own notes and risks, labelled as Lumi's.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/{review,store}.go`, `store/api/api.go`
- Test seams: the engine's review tests against the fake Docker, with a busy port, an installed draft's
  port and a foreign settings folder.
- Blocked by: 1.2

#### Step 1.4: installing and undoing a draft (Size: M)
- Acceptance criteria:
  - **Install.** The install re-runs `CheckDraft` and records the draft id ("proposed by Lumi"), the
    choices, the host port, the pulled image's digest and its own version label in the op and the Store's
    record. The front-page check (D9) passes on 2xx, 3xx, 401 and 403; hand-made apps keep exact-200.
  - **States.** A draft's installing, installed, failed and undone states are read from the journal's ops
    that name it, never written separately, so a crash leaves nothing to reconcile. Recover handles a draft's
    op as any other.
  - **Command line and tile.** `aurora-store list` adds installed drafts to its own output (so `stack list`
    and `stack undo` reach them); `/v1/catalog` and the tile's catalog count stay hand-made only, and the
    tile's installed count includes drafts. `aurora-store install` refuses a draft (D2); undo works.
- Verification command: `go vet ./... && go test -count=1 ./...` and `bash -n tests/stack-store.sh`
- Files likely touched: `store/engine/{engine,install,remove,journal}.go`, `store/system/system.go`, `store/page/summary.go`, `cmd/aurora-store/main.go`, `tests/stack-store.sh`
- Test seams:
  - an engine install and undo of a draft against the fake Docker;
  - the probe's status table: 200, 302, 401 and 403 pass; 400, 404 and 500 fail;
  - a crash between steps, recovered.
- Blocked by: 1.3

#### Step 1.5: the proposer's socket (Size: M)
- Acceptance criteria:
  - **The socket.** `/run/aurora-store-propose/propose.sock`, root and group `aurora-store-propose` 0660,
    answers four routes only: catalog (which here also lists the taken names and catalog IDs), installed,
    propose and drafts. It has a positive route list, read timeouts and a connection cap.
    - Tested with uid 0 and the proposer's uid: review, install, remove, tile key, ops, activity, groups,
      recover, abandon, discard and the page's draft routes don't answer.
    - A uid-65532 caller is refused. The proposer's uid belongs to its own system user, made by install.sh.
  - **The folder.** `/etc/tmpfiles.d/aurora-store-propose.conf` makes the folder (`d
    /run/aurora-store-propose 0750 root aurora-store-propose -`). tmpfiles runs before Docker at boot, so
    mcp-store's mount never holds a stale folder. The engine only remakes the socket inside it. The unit's
    ordering is unchanged: it needs Docker for recovery, so `Before=docker.service` would be a cycle.
  - **CLAUDE.md.** The invariants name the second socket, the proposer uid and the propose folder.
- Verification command: `go vet ./... && go test -count=1 ./...`, `bash -n deploy/install.sh`, and `bash tests/store-propose-user.sh` (CI, in a throwaway container: install.sh's user, group and tmpfiles entry)
- Files likely touched: `store/api/{api,propose}.go`, `cmd/aurora-store/main.go`, `deploy/{install.sh,aurora-store-propose.conf}`, `tests/store-propose-user.sh`, `.github/workflows/ci.yml`, `CLAUDE.md`
- Test seams: the api tests' peer-uid fake; the throwaway container.
- Blocked by: 1.2

#### Step 1.6: drafts on the Store page (Size: M)
- Acceptance criteria:
  - **The section.** A "Suggested by Lumi" section; each draft opens the usual review. Lumi's words are set
    apart, along with LinuxServer's version and date and the fact that the install pulls whatever `:latest`
    is then. The review also shows what was left out and two switches, both off by default: library writes
    and the stack network.
  - **Install and Discard.** Install names the draft id with the two switches; the engine maps it to the
    App ID. Discard is a page route (Ronnie only, `pageMayChange` as install's). The page still sends no
    image, path or compose text.
  - **CLAUDE.md.** "The Store page can ask the engine only to…" and the route list gain drafts, Discard and
    the two switches.
- Verification command: `go vet ./... && go test -count=1 ./...` (the browser test runs in CI's Chromium)
- Files likely touched: `store/page/{flow,lists,page}.go`, `store/page/templates/*`, `store/api/api.go`, `CLAUDE.md`
- Test seams: the page's e2e and browser tests with a draft in the fake engine.
- Blocked by: 1.4

#### Step 1.7: Phase 1 on the server (Size: S)
- Acceptance criteria:
  - **Deploy.** From merged `main`, deploy with `deploy/install.sh`, after backing up both programs.
    - For a rollback, undo every installed draft first, as CLAUDE.md's rollback note says for apps an older
      engine's catalog lacks.
    - tmpfiles' entry and the new user are harmless to leave behind after a rollback.
  - **Try.** Propose FreshRSS's draft as root (`aurora-store propose`), then on the Store page review,
    install and undo it.
  - **Nothing else changed.** Every hand-made app's review is unchanged, and `/v1/catalog` lists the same
    three.
- Verification command: the runbook's checks (`aurora-store drafts`, `aurora-store list`, the page).
- Blocked by: 1.5, 1.6

### Phase 2: Lumi finds and proposes (lumi)

Verified when (step 2.6): in Ronnie's DMs, "find me an RSS reader" suggests FreshRSS with a card, and the
press puts a draft on the Store page.

#### Step 2.1: `internal/store`, LinuxServer's list and the fit rules (Size: M)
- Acceptance criteria:
  - **The client.** A LinuxServer API client (cached 6 h, at most one fetch at a time) and the fit rules
    above. Each image is marked whether it can be a draft and, if not, why.
  - **The builder.** It makes the draft JSON from LinuxServer's data by code: the summary cut at the first
    sentence and stripped to the engine's characters, PUID, PGID, TZ and UMASK stripped, and `/config` added
    when no volume is listed.
  - **Pure code.** No socket and no MCP: functions over LinuxServer's data and the engine's catalog answer.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `internal/store/`
- Test seams: a fake LinuxServer API with its real shapes (`/audiobooks:ro`, two ports, `shm_size`,
  comma-separated categories), an image whose description carries instructions, and every one of the 33
  draftable images built and passing the engine's `CheckDraft` (vendored as a test fixture of their drafts).
- Blocked by: 1.1

#### Step 2.2: mcp-store and its deploy wiring (Size: M)
- Acceptance criteria:
  - **The container.** `mcp-store` runs as the proposer's uid and gid. Lumi's `install.sh` reads them with
    `getent` and writes `STORE_PROPOSE_UID` and `STORE_PROPOSE_GID` to `.env`, and turns on a `store` compose
    profile only when that user exists.
    - Like mcp-ops: read-only, every capability dropped, no new privileges.
    - Behind its own `MCP_STORE_TOKEN`, which only `lumi` holds.
  - **Tools:**
    - `store.installed`: the Store's apps and drafts, plus the taken names;
    - `store.search`;
    - `store.inspect`;
    - `store.status`;
    - `store.propose`, which config validation makes internal, as `merge.` and `accounts.` are: the model
      is never offered it.
  - **`mcp-store check`** says whether the socket answers and LinuxServer's API is reachable.
- Verification command: `go vet ./... && go test -count=1 ./...` and `bash -n deploy/install.sh`
- Files likely touched: `cmd/mcp-store/`, `internal/config/config.go`, `Dockerfile`, `README.md`, `deploy/{compose.yaml,install.sh,lumi.yaml}`
- Test seams: a fake engine socket; config validation refusing `store.propose` in a lane's tool list.
- Blocked by: 1.5, 2.1

#### Step 2.3: `lumi.find_app`, the web look-up (Size: S)
- Acceptance criteria:
  - **The look-up.** Its own look-up, as `lumi.find_title`: web search only, limited to the domains
    lumi.yaml lists (github.com, docs.linuxserver.io, awesome-selfhosted.net, selfh.st by default).
  - **What comes back** is a JSON answer, cleaned by code as `webTitles` cleans titles:
    `{"linuxserver": [names], "others": [{"name", "url"}]}`. Names are kept only when LinuxServer's list has
    them; `others` are plain project names and links, shown with a label and never a card.
  - **Limits.** Capped in lumi.yaml at 3 searches a look-up and 10 look-ups a day, on Sonnet. Answers are
    cached by the lower-cased request for 24 h. It stops when the day's limit is spent.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `internal/bot/findapp.go`, `internal/config/config.go`, `deploy/lumi.yaml`
- Test seams: the find_title tests' fakes.
- Blocked by: 2.1

#### Step 2.4: the owner's flow and the cards (Size: M)
- Acceptance criteria:
  - **Owner only.** The `store.*` tools and `lumi.find_app` are offered only when the caller is the owner
    (`Cfg.IsOwner`). Lumi filters them out of the offered set, so promoted backups on the admin lane never
    see them.
  - **The card.** A new approval kind, `storedraft`:
    - `Bind` is `image@LinuxServer version`, so each suggestion gets its own card;
    - a new `PressOwner` policy (the owner only, named in the policy words);
    - 24 h, as tool approvals;
    - placed in the DM it was asked in, pinging no one else.
  - **Raising a card.** A builtin, `lumi.suggest_app {image}`, only raises the card. The press calls
    `store.propose` from code, so the model never proposes.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `internal/bot/{actions,bot,findapp}.go`, `internal/prompt/prompt.go`, `internal/config/config.go`, `cmd/lumi/main.go`
- Test seams: the agent's scripted runs (testutil.Script) and the bot world's fake tools. Tested presses:
  someone else's, a promoted admin's on the admin lane, an expired card, and two suggestions at once.
- Blocked by: 2.2, 2.3

#### Step 2.5: the claim check (Size: S)
- Acceptance criteria: Lumi never says an app is installed or set up unless `store.status` says so. The
  check is in both the Go code and the try suite's Python copy, both reading `claims.json`.
- Verification command: `go vet ./... && go test -count=1 ./...` and `python3 -m unittest deploy/test/try/test_try_suite.py`
- Files likely touched: `internal/agent/{agent,slips}.go`, `deploy/test/claims.json`, `deploy/try-suite.py`
- Test seams: the claim tests in both languages.
- Blocked by: 2.4

#### Step 2.6: deploy and the live try (Size: S)
- Acceptance criteria:
  - **Deploy.** Lumi `install.sh --no-model`, then the live `lumi.yaml` edits that install.sh never makes:
    `servers.store`, the admin lane's `store.*` tools, `lumi.find_app` and its caps. Then
    `lumi check-config`.
  - **Try.** Ronnie's DM test as above, then a draft installed and undone from the page.
- Verification command: the runbook's checks (`mcp-store check`, `lumi check-config`, the containers'
  states, `aurora-store drafts`).
- Blocked by: 1.7, 2.5

## Decision log

| Decision | Chosen option | Why |
| --- | --- | --- |
| D1. What Lumi sends | A small draft; the engine's code builds the `catalog.App` | Safety rests on what the engine builds, not on the proposer's honesty. (ChatGPT's D.) |
| D2. Who installs | Ronnie, on the Store page only; the command line can't install a draft, but can undo one | The page's review shows where each field came from. |
| D3. How Lumi reaches the engine | A second socket, four routes on a positive list, its own group and uid | The uid is the boundary, not the mount. The page's socket stays as it is. |
| D4. Two sets of draft rules | The engine enforces what it can see; mcp-store applies the fit rules from LinuxServer's settings | The engine is offline. Its rules keep the server safe; mcp-store's keep a draft from being a broken app. |
| D5. Where the internet is reached | Lumi and mcp-store only; the engine and the page stay offline | The engine is root, and the page is sandboxed with no network. |
| D6. Search breadth | Broad; only LinuxServer images become drafts (Ronnie, Nov 30) | Other projects can be named, with a label. |
| D7. Who chooses | Ronnie's press on a `storedraft` card (owner only, 24 h); the model can only raise it | The prompt can't be what stops a proposal. (ChatGPT's C.) |
| D8. The image | The tag (`:latest`). The review shows LinuxServer's version and date; the op records the pulled digest and version label (Ronnie, Nov 30) | The stack's LinuxServer apps already run `:latest`. Nothing updates Store apps on its own (`stack update` pulls only the main stack), so a pin would need an update path that doesn't exist. The install pulls whatever `:latest` is when Ronnie installs. |
| D9. A draft's health check | `/` answering 2xx, 3xx, 401 or 403 (Ronnie, Nov 30, as "below 500", narrowed after review) | LinuxServer names no health path, and apps send `/` to their login. A 400 from an HTTPS-only port, a stray 404, a 5xx or no answer fails, and the install is put back. |
| D10. Who and where | Ronnie only (`IsOwner`, tools filtered per caller), in his DMs | Proposing reaches the root engine's queue, and a look-up costs money. |
| D11. Look-up limits | 3 searches a look-up, 10 look-ups a day, Sonnet, in lumi.yaml (Ronnie, Nov 30) | At most 30 searches a day, about $0.30 plus tokens. |
| D12. Settings | None in v1 (Ronnie, Nov 30) | Closes every route through a setting, at the cost of about three apps. |
| D13. Names and storage | The ID is LinuxServer's name. It is refused when taken; its settings folder must be new or the draft's own; at most one live draft per ID | `sonarr` and friends are draftable on LinuxServer, and their live settings folders would be mounted and re-owned. |
| D14. Draft state | Waiting, discarded and expired live in the draft's file. Installing, installed, failed and undone come from the journal | One source per state, so a crash leaves nothing to reconcile. |

Assumptions (they stand unless Ronnie changes them):
- A draft's tile icon is a generic one (`mdi-package-variant`).
- A category the group table lacks goes to "Run the server".
- The Store's phase deploys before Lumi's.

## Not yet specified

- Phase 2: the exact prompt wording, settled at its pickup against the try suite.
- Checked on the server at 1.3's pickup:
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
| 1.6 Drafts on the Store page | planned |
| 1.7 Phase 1 on the server | planned |
| 2.1 internal/store | planned |
| 2.2 mcp-store and its wiring | planned |
| 2.3 find_app | planned |
| 2.4 The owner's flow and the cards | planned |
| 2.5 The claim check | planned |
| 2.6 Deploy and the live try | planned |
