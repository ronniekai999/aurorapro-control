# Store drafts: ask Lumi for an app, install it from the Store

Ticket: ClickUp, AuroraPro › Lumi › Server: "Store drafts: Lumi finds apps, you install from the Store".
Repos: aurorapro-control (the Store, Phase 1) and lumi (the search and the proposals, Phase 2).
Revised Nov 30:
- after a second review (ChatGPT's, of the plan alone), whose points were checked against the code;
- after Ronnie's answers;
- after a check of LinuxServer's list (202 images, with their settings);
- after an independent review of the plan against both repos.

## What it is

Ronnie DMs Lumi: "find me an RSS reader". Lumi:

1. Says what he already runs that does it.
2. Searches LinuxServer's own list first (its API, no AI), then the web, with a capped look-up of its own, as
   `lumi.find_title` does for films.
3. Suggests two or three, each with:
   - who publishes it,
   - when it was last updated,
   - what it would need (the library, the downloads, the arrs).

   A project LinuxServer doesn't package can be named, labelled as such, but has no button. Or Lumi says
   nothing fits, or that it isn't a job for a container.
4. Each LinuxServer suggestion that can be a draft has a button. Only Ronnie's press proposes it: a **draft**
   lands on the Store page, marked as Lumi's. The model has no way to propose.
5. He opens the draft on the page and reads the usual review. He can turn on library writes or the stack
   network, then presses Install, or Discard.

Lumi never installs and never writes compose text or a catalog entry. It sends a small **draft** (below), and
the engine's own code builds the `catalog.App` from it. The safety rests on what the engine builds, never on
the proposer's honesty. A compromised proposer can at worst queue a draft that would install a broken app,
which Ronnie still has to install himself. The fit rules (whether an image suits a draft at all) depend on
LinuxServer's settings, which only the online side can read.

## The draft

What a proposer sends, and all it can send (`catalog.Draft`; `DecodeDraft` refuses any other field):

- LinuxServer's name for the image (`freshrss`, for `lscr.io/linuxserver/freshrss:latest`). This is also the
  app's ID and its name: LinuxServer has no display name, and a name must not be model text.
- A one-sentence summary cut from LinuxServer's description, by code.
- LinuxServer's category, and its version and build date as seen.
- The web port inside the container.
- The container paths LinuxServer lists as required.
- What it left out (optional ports, volumes and settings), for the review.

**No settings, in v1 (Ronnie, Nov 30).** The Store sets PUID, PGID, TZ and UMASK as it does for every
LinuxServer app, and nothing else. That closes every route through a setting: `DOCKER_MODS`, `FILE__`, `S6_`,
anything LinuxServer's start-up feeds a shell (`ATTACHED_DEVICES_PERMS`), the runtimes' option variables
(`NODE_OPTIONS`, `PERL5OPT`, `BASH_ENV`), proxies, and every secret.

**What the engine enforces** (`CheckDraft`, then `App.Check()` on the result):
- The name works as an app ID (letters, digits, single dashes, at most 31); no registry, tag, digest, dot or
  slash.
- The name is not a catalog app's, not in `Taken` (the stack's, monitoring's and Lumi's containers, and the
  stack command's own apps), and not `Reserved`.
- Volumes come only from a fixed table:
  - `/config` is the app's own folder;
  - `/tv`, `/movies`, `/music`, `/books` and the like are the library (`DATA_ROOT/media`);
  - `/downloads` and `/data` are downloads and library together (`DATA_ROOT`, as the stack's arrs see it).
    `/data` is allowed only for the library categories (Media Management, Downloaders, Indexers, Media
    Requesters). Elsewhere it is an app's own storage (Nextcloud's, Wiki.js's), which a draft can't give it
    yet.
  - Library folders are read-only unless Ronnie turns writes on.
- Every built App has:
  - no stack network unless chosen;
  - no settings, key, first login, widget, proxy network, schedule or public path;
  - login "none" (assumed);
  - no Uptime Kuma check;
  - the front-page health check (D9).

**What mcp-store enforces** (from LinuxServer's settings, which the engine can't read). There is no draft
button for an image that:
- is deprecated;
- needs a required setting beyond PUID, PGID, TZ and UMASK (those four it strips);
- doesn't have exactly one required port;
- has a required volume the table lacks;
- needs any of: privileged mode, host networking, or any required `caps`, `devices`, `custom` (`shm_size`,
  90 images), `security_opt`, `hostname` or `mac_address` entry.

Of LinuxServer's 202 images, 33 pass both sets of rules (Nov 17 list). Among them are Jellyfin, Lidarr,
Tautulli, Ombi, Kavita, Calibre-Web, Jackett, NZBGet and FreshRSS. Sonarr, Radarr, Prowlarr and SABnzbd would
pass too, but are refused as the stack's own. LinuxServer's categories are comma-separated; the first one the
group table knows sets the default group.

## Phases

### Phase 1: the Store takes drafts (aurorapro-control)

Verified when, on a box like the server:
- a draft proposed with `aurora-store propose <file>` (root), and later over the proposer's socket, shows on
  the page;
- it installs through the usual op and undoes cleanly;
- the old socket, the page's routes and every hand-made app are unchanged.

#### Step 1.1: the draft type and its rules (Size: S)
- Acceptance criteria:
  - `catalog.Draft`, `DecodeDraft`, `CheckDraft` and `Draft.App(hostPort, Choices)`, as "The draft" says.
    `Health.FrontPage` in the catalog, for 1.3.
  - Table tests for every engine refusal, and the built App pinned whole. Mutation-checked: deleting each
    rule fails a test.
  - Hand-made apps' tests pass untouched.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/catalog/{draft,draft_test,catalog}.go`
- Test seams: the catalog's own tests; `Taken` is held to `server/docker-compose.yml` and
  `server/monitoring/compose.yaml`.
- Blocked by: none

#### Step 1.2: drafts kept, proposed and discarded from the command line (Size: M)
- Acceptance criteria:
  - Drafts are kept root-only in `/var/lib/aurora-store/drafts/<draft id>.json`, as the proposal, its state
    and times. The engine assigns ids and never reuses them; a draft never changes once proposed.
  - States are waiting, installing, installed, discarded, expired, failed (put back) and undone. A draft
    waits at most 7 days, and at most 10 wait at once. One lookup by App ID serves catalog apps and drafts,
    with the catalog always winning. It replaces the engine's, the api's and the command line's
    `catalog.Get` and `catalog.Apps` uses (eleven and four). The page process keeps its own `catalog.Get`
    (`flow.go`): drafts have no first login.
  - Root-only commands: `aurora-store propose <file>`, `drafts` and `discard <draft id>`. Proposing runs no
    docker or caddy, and takes no op lock.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/{drafts,engine}.go`, `store/api/api.go`, `cmd/aurora-store/main.go`
- Test seams: the engine's tests with a temp state folder; restart persistence (drafts and states read back
  by a new engine).
- Blocked by: 1.1

#### Step 1.3: installing and undoing a draft (Size: M)
- Acceptance criteria:
  - The review of a draft:
    - picks its host port, a free one in 9100–9199 that no other waiting or installed draft holds, and the
      review hash covers it;
    - refuses a settings folder (`APPDATA/<id>`) the journal doesn't show an earlier install of this draft's
      image made;
    - sets no Uptime Kuma check.
  - The install re-runs `CheckDraft`, and records the pulled image's digest and the draft id ("proposed by
    Lumi") in the op. Its health check is the front page's (D9); hand-made apps keep exact-200. Undo puts
    the draft in "undone".
  - Installed drafts show in `aurora-store list` (so `stack list` and `stack undo` reach them), and in the
    tile's installed count but not its catalog count.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/{install,review,remove,journal}.go`, `store/system/system.go`, `store/api/api.go`, `cmd/aurora-store/main.go`
- Test seams: an engine install and undo of a draft against the fake Docker; the health probe's status table
  (200, 302, 401, 403 pass; 400, 404, 500 fail).
- Blocked by: 1.2

#### Step 1.4: the proposer's socket (Size: M)
- Acceptance criteria:
  - A second socket, `/run/aurora-store-propose/propose.sock`, root and group `aurora-store-propose` 0660,
    answers four routes only: catalog, installed, propose and drafts. The guard is a positive list of routes,
    tested with uid 0 and the proposer's uid: review, install, remove, tile key, ops, activity, groups,
    recover and abandon don't answer. A uid-65532 caller is refused; the proposer uid is its own system
    user's.
  - The unit keeps the socket folder across restarts and starts before Docker (`RuntimeDirectoryPreserve=yes`,
    `Before=docker.service`, as lumi-gate's), so mcp-store's mount never holds a stale folder.
    `install.sh` writes the proposer's uid and gid where Lumi's install reads them.
  - CLAUDE.md's invariants name the second socket, the proposer uid, `drafts/` and the propose folder. Its
    rollback note gains a step: the unit file changed, so a rollback copies it back too.
- Verification command: `go vet ./... && go test -count=1 ./...` and `bash -n deploy/install.sh`
- Files likely touched: `store/api/{api,propose}.go`, `cmd/aurora-store/main.go`, `deploy/{install.sh,aurora-store.service}`, `CLAUDE.md`
- Test seams: the api tests' peer-uid fake; install.sh's user, group and unit in a throwaway container.
- Blocked by: 1.2

#### Step 1.5: drafts on the Store page (Size: M)
- Acceptance criteria:
  - A "Suggested by Lumi" section. Each draft opens the usual review, plus:
    - LinuxServer's version and date, and that the install pulls whatever `:latest` is then;
    - where each field came from, and what was left out;
    - two switches, off by default: library writes and the stack network.
  - Install names the draft id with the two switches; the engine maps the id to the App ID. Discard is a
    page route (Ronnie only, `pageMayChange` as install's), recorded with who did it. The page still sends
    no image, path or compose text.
  - CLAUDE.md's "The Store page can ask the engine only to…" and route list gain drafts, Discard and the two
    switches. The comments that say nothing reaching the engine adds an app (`catalog.go`, `api.go`,
    `render.go`) are reworded.
- Verification command: `go vet ./... && go test -count=1 ./...` (the browser test runs in CI's Chromium)
- Files likely touched: `store/page/{flow,lists,page}.go`, `store/page/templates/*`, `store/api/api.go`, `store/catalog/catalog.go`, `store/render/render.go`, `CLAUDE.md`
- Test seams: the page's e2e and browser tests with a draft in the fake engine.
- Blocked by: 1.3

### Phase 2: Lumi finds and proposes (lumi)

Verified when: in Ronnie's DMs, "find me an RSS reader" suggests FreshRSS with a button, and the button puts
a draft on the Store page.

#### Step 2.1: mcp-store (Size: M)
- Acceptance criteria:
  - A new tool server, `mcp-store`, runs as the proposer's uid and gid (from Lumi's `.env`, written at
    install) and mounts the proposer's socket folder.
    - Like mcp-ops: read-only, with every capability dropped and no new privileges.
    - Behind its own `MCP_STORE_TOKEN`, which only `lumi` holds.
  - Tools:
    - `store.installed`: the Store's apps and drafts;
    - `store.search`: LinuxServer's API, cached 6 h, with deprecated images left out, and each result
      marked whether it can be a draft and, if not, why;
    - `store.inspect`: one image's settings;
    - `store.propose`: builds the draft from LinuxServer's data by code, applies the fit rules, sends it;
    - `store.status`: a draft's state.
  - `mcp-store check` says whether the socket answers and LinuxServer's API is reachable.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `cmd/mcp-store/`, `internal/store/`, `Dockerfile`, `README.md`, `deploy/{compose.yaml,install.sh,lumi.yaml}`
- Test seams: a fake engine socket and a fake LinuxServer API (testutil, like FakeSeerr), including an
  image whose description carries instructions and LinuxServer's real shapes (`/audiobooks:ro`, two ports,
  `shm_size`).
- Blocked by: 1.4

#### Step 2.2: `lumi.find_app`, the web look-up (Size: S)
- Acceptance criteria:
  - A look-up of its own, as `lumi.find_title`: web search only, returning JSON.
    - A result that LinuxServer packages comes back as its name; any other as a labelled mention with no
      name.
  - Capped in lumi.yaml at 3 searches a look-up and 10 look-ups a day, on Sonnet, cached, stopping when spent.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `internal/bot/findapp.go`, `internal/llm/anthropic.go`, `internal/config/config.go`, `deploy/lumi.yaml`
- Test seams: the find_title tests' fakes.
- Blocked by: 2.1

#### Step 2.3: the owner's flow and the buttons (Size: M)
- Acceptance criteria:
  - The flow: in Ronnie's DMs only, gated by `Cfg.IsOwner`, not the lane (promoted admins don't get it).
    - It shows what's installed first, then LinuxServer, then the web: two or three suggestions.
    - "Nothing fits" and "not a container job" are answers too.
  - Each draftable suggestion is an approval card (Approvals v2's `Kind`, `Bind` and `TTL`, not a `pick:`
    button). The card is bound to the owner, expires in 24 hours as tool approvals do, and calls
    `store.propose`. The model has no propose tool.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `internal/bot/{bot,actions,findapp}.go`, `internal/prompt/prompt.go`
- Test seams: the agent's scripted runs (testutil.Script) and the bot world's fake tools; a press from someone
  else, a promoted admin's press, and an expired card.
- Blocked by: 2.2

#### Step 2.4: the claim check (Size: S)
- Acceptance criteria: Lumi never says an app is installed or set up unless `store.status` says so. The
  claim check is in both the Go check and the try suite's Python copy, from `claims.json`.
- Verification command: `go vet ./... && go test -count=1 ./...` and
  `python3 -m unittest deploy/test/try/test_try_suite.py`
- Files likely touched: `internal/agent/{agent,slips}.go`, `deploy/test/claims.json`, `deploy/try-suite.py`
- Test seams: the claim tests in both languages.
- Blocked by: 2.3

#### Step 2.5: deploy and the live try (Size: S)
- Acceptance criteria:
  - Deploy the Store first (install.sh, after backing up both programs and the unit file), then Lumi
    (`install.sh --no-model`).
  - Ronnie's DM test as above, and a draft installed and undone from the page.
- Verification command: the runbook's checks (`aurora-store drafts`, `mcp-store check`, Lumi's check-config
  and container states).
- Blocked by: 1.5, 2.4

## Decision log

| Decision | Chosen option | Why |
| --- | --- | --- |
| D1. What Lumi sends | A small draft; the engine's code builds the `catalog.App` | Safety rests on what the engine builds, not on the proposer's honesty. (ChatGPT's D.) |
| D2. Who installs | Ronnie, on the Store page | The engine is root; a Discord bot read by members shouldn't reach install. |
| D3. How Lumi reaches the engine | A second socket, four routes on a positive list, its own group and uid | The uid is the boundary, not the mount; the page's socket stays as it is. |
| D4. Two sets of draft rules | The engine enforces what it can see; mcp-store applies the fit rules from LinuxServer's settings | The engine is offline. Its rules keep the server safe; mcp-store's keep a draft from being a broken app. |
| D5. Where the internet is reached | Lumi and mcp-store only; the engine and the page stay offline | The engine is root, and the page is sandboxed with no network. |
| D6. Search breadth | Broad; only LinuxServer images become drafts (Ronnie, Nov 30) | Other projects can be named with a label. |
| D7. Who chooses | Ronnie's press on an approval card, bound to him, 24 h; the model has no propose tool | The prompt can't be what stops a proposal. (ChatGPT's C.) Approval cards have binding and expiry; `pick:` buttons have neither. |
| D8. The image | The tag (`:latest`); the review shows LinuxServer's version and date; the op records the pulled digest (Ronnie, Nov 30) | The stack's LinuxServer apps already run `:latest`. Nothing updates Store apps on its own (`stack update` pulls only the main stack), so a pin would need an update path that doesn't exist. The install pulls whatever `:latest` is when Ronnie installs, up to 7 days after the proposal. |
| D9. A draft's health check | `/` answering 2xx, 3xx, 401 or 403 (Ronnie, Nov 30, as "below 500", narrowed after review) | LinuxServer names no health path, and apps send `/` to their login. A 400 from an HTTPS-only port, a stray 404, a 5xx or no answer fails, and the install is put back. |
| D10. Who and where | Ronnie only (`IsOwner`), in his DMs (both reviews agreed) | Proposing reaches the root engine's queue. |
| D11. Look-up limits | 3 searches a look-up, 10 look-ups a day, Sonnet, in lumi.yaml (Ronnie, Nov 30) | At most 30 searches a day, about $0.30 plus tokens. |
| D12. Settings | None in v1 (Ronnie, Nov 30) | Closes every setting route (D4's list), at the cost of about three apps. |
| D13. Names and storage | A draft's ID is LinuxServer's name. It is refused when taken, and its settings folder must be new or the draft's own | `sonarr` and friends are draftable on LinuxServer, and their live settings folders would be mounted and re-owned. |

Assumptions (they stand unless Ronnie changes them):
- A draft gets no Uptime Kuma check: with no public path, it would check Tinyauth's login page.
- The Store deploys before Lumi.
- A category the group table lacks goes to "Run the server".
- A draft's tile icon is a generic one (`mdi-package-variant`).

## Not yet specified

- Phase 2: the exact prompt wording, settled at its pickup against the try suite.
- Residual, checked at 1.4's pickup on the server: whether Docker remaps user namespaces (that would break
  every uid check) and whether the userland proxy hides ports from the free-port check.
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
  - the review says what Lumi filled in, where it came from and what was left out.
- Never:
  - compose text, a catalog entry or a setting from a model;
  - a proposal without Ronnie's press;
  - a route that lets Lumi install, remove or change an app;
  - internet access for the engine or the page;
  - a secret in a draft.

## Progress

| Step | Status |
| --- | --- |
| 1.1 The draft type and its rules | written, in review |
| 1.2 Drafts kept, proposed, discarded | planned |
| 1.3 Installing and undoing a draft | planned |
| 1.4 The proposer's socket | planned |
| 1.5 Drafts on the Store page | planned |
| 2.1 mcp-store | planned |
| 2.2 find_app | planned |
| 2.3 The owner's flow and the buttons | planned |
| 2.4 The claim check | planned |
| 2.5 Deploy and the live try | planned |
