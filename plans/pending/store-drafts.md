# Store drafts: ask Lumi for an app, install it from the Store

Ticket: ClickUp, AuroraPro › Lumi › Server: "Store drafts: Lumi finds apps, you install from the Store".
Repos: aurorapro-control (the Store, Phase 1) and lumi (the search and the proposals, Phase 2).
Revised Nov 30 after a second review (ChatGPT's, against the plan alone) and a check of its points against
the code; Ronnie's answers are in the decision log.

## What it is

Ronnie DMs Lumi: "find me a container that does speed tests". Lumi:

1. Says what he already runs that does it ("you already have Speedtest Tracker").
2. Searches: LinuxServer's own list first (its API, no AI), then the web (a capped look-up of its own, as
   `lumi.find_title` does for films).
3. Suggests two or three, each with who publishes it, when it was last updated and what it would need (the
   library, the downloads, the arrs). A project LinuxServer doesn't package can be named, labelled as such,
   but has no button. Or Lumi says nothing fits, or that it isn't a job for a container.
4. Each LinuxServer suggestion has a button. Only Ronnie's press proposes it: a **draft** lands on the Store
   page, marked as Lumi's. The model never proposes on its own.
5. He opens it on the page, reads the usual review, turns on library writes or the stack network if he wants
   them, and presses Install, or Discard.

Lumi never installs and never writes compose text or a catalog entry. It sends a small **draft** (below);
the engine's own code turns it into a `catalog.App` and checks it with the same `App.Check()` as hand-made
apps plus the draft rules. So nothing the struct can't express is reachable: no host paths, no privileged
mode, no host networking, no Docker socket, ports on 127.0.0.1 only, every app behind Tinyauth.

## The draft

What mcp-store sends, and all it can send:

- The LinuxServer image name (`<name>`, for `lscr.io/linuxserver/<name>:latest`), the display name, a
  summary, and LinuxServer's version and build date as seen (shown in the review).
- The web port: the one TCP port LinuxServer's settings list as required.
- Volumes, by LinuxServer's container path: `/config` becomes app data; a fixed table maps the others
  (`/downloads` and `/data` to data, `/tv`, `/movies`, `/music`, `/books` and the like to media).
- Settings: names and values from LinuxServer's settings list for that image only.
- Two requests the review shows, never grants: library writes and the stack network, each with which of
  LinuxServer's settings asks for it.

The engine builds the `catalog.App` from that: the full image name, a free host port it picks, the group
from a fixed table of LinuxServer categories, `LinuxServer: true`, every library volume read-only, no stack
network, and the draft health check (D9). Ronnie's two switches on the page are the only way to change the
last two.

A draft is refused, and Lumi says the app needs a hand-made entry, when:

- the image isn't under `lscr.io/linuxserver/` (an exact text check), or LinuxServer marks it deprecated;
- LinuxServer lists more than one required port, or a required volume the table doesn't map;
- a setting's name is `DOCKER_MODS`, starts with `FILE__` or `S6_`, is one the Store sets (PUID, PGID, TZ,
  UMASK, the tile key), or isn't on LinuxServer's list for that image;
- a required setting looks like a secret (its name holds PASS, SECRET, TOKEN or KEY): secrets are typed by
  Ronnie, never drafted.

Optional ports, volumes and settings are left out and listed in the review.

## Phases

### Phase 1: the Store takes drafts (aurorapro-control)

Verified when: a draft proposed over the new socket shows on the page, installs through the usual op, and
undoes cleanly; the old socket, the page's routes and every hand-made app are unchanged.

#### Step 1.1: the draft type and its rules (Size: S)
- Acceptance criteria:
  - `catalog.Draft` (JSON) has only the fields above; `Draft.App()` builds the `catalog.App` as above, and
    `CheckDraft` = the draft rules plus `App.Check()` on the result (D1, D4).
  - Every refusal above has a table test, `DOCKER_MODS`, `FILE__`, `S6_` and a look-alike image name among
    them.
  - No behaviour change for hand-made apps: their tests pass untouched.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/catalog/{draft,draft_test}.go`
- Test seams: `CheckDraft` and `Draft.App` table tests.
- Blocked by: none

#### Step 1.2: drafts in the engine (Size: M)
- Acceptance criteria:
  - Drafts are kept root-only in `/var/lib/aurora-store/drafts/<id>.json`, with ids the engine assigns and
    never reuses; a draft never changes once proposed. One lookup answers for catalog apps and drafts,
    replacing every `catalog.Get` and `catalog.Apps` use (eleven and three today). An installed draft's
    entry stays until it is undone (the undo needs it).
  - A draft's state is waiting, installing, installed, discarded, expired or failed (put back); the install
    re-runs `CheckDraft` and the port check, and records the pulled image's digest in the op (D8).
  - The draft health check: `GET /` on 127.0.0.1 answers anything below 500 (D9). Hand-made apps keep the
    exact-200 check.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/{engine,install,journal,remove,review,tilekey,drafts}.go`, `store/system/system.go`, `store/api/api.go`, `cmd/aurora-store/main.go`
- Test seams: an engine install and undo of a draft against the fake Docker the engine tests use; restart
  persistence (drafts and states read back after a new engine starts); the health probe's status table.
- Blocked by: 1.1

#### Step 1.3: the proposer's socket (Size: M)
- Acceptance criteria:
  - A second socket, `/run/aurora-store-propose/propose.sock`, root and group `aurora-store-propose` 0660,
    served by the engine with four routes only: catalog, installed, propose a draft, list drafts (with
    their states). The existing socket and its group (the page's user only) are unchanged.
  - The boundary is the caller's uid (`SO_PEERCRED`), not the mount: root, or the `aurora-store-propose`
    user, whose uid is its own (never 65532, which every Lumi container shares); anyone else 403, pinned by
    a test with a 65532 caller and a test that no install, remove, tile-key or recover route answers here.
  - A proposal is at most 64 KiB, at most 10 drafts wait at once, a draft not acted on in 7 days expires,
    and the op record of an install names the draft and "proposed by Lumi".
- Verification command: `go vet ./... && go test -count=1 ./...` and `bash -n deploy/install.sh`
- Files likely touched: `store/api/{api,propose}.go`, `cmd/aurora-store/main.go`, `deploy/{install.sh,aurora-store.service}`, `CLAUDE.md` (the Store invariants)
- Test seams: the api tests' peer-uid fake; install.sh's user and group in a throwaway container.
- Blocked by: 1.2

#### Step 1.4: drafts on the Store page (Size: M)
- Acceptance criteria:
  - A "Suggested by Lumi" section; each draft opens the usual review, plus LinuxServer's version and date,
    where each field came from, what was left out, and two switches (library writes, stack network), off.
  - Install runs the usual op, naming the draft by id with the two switches; Discard (page route, Ronnie
    only) drops it. The page still sends no image, path or compose text.
- Verification command: `go test -count=1 ./store/page/...` (the browser test runs in CI's Chromium)
- Files likely touched: `store/page/{flow,lists,page}.go`, `store/page/templates/*`, `store/api/api.go`
- Test seams: the page's e2e and browser tests with a draft in the fake engine.
- Blocked by: 1.3

### Phase 2: Lumi finds and proposes (lumi)

Verified when: in Ronnie's DMs, "find me a container that does speed tests" says Speedtest Tracker is
already installed and suggests others; pressing one's button puts a draft on the Store page.

#### Step 2.1: mcp-store (Size: M)
- Acceptance criteria:
  - A new tool server, `mcp-store`, runs as the `aurora-store-propose` uid, mounts the proposer's socket
    folder, and holds no secrets.
  - Tools: `store.installed` (the Store's apps and the stack's own services), `store.search` (LinuxServer's
    API, cached 6 h, by words, deprecated images left out), `store.inspect` (one image's settings, with
    `include_config`), `store.propose` (builds the draft from LinuxServer's settings, never from the model's
    text, and sends it), `store.status` (a draft's state, from the engine).
  - `mcp-store check` says whether the socket answers and LinuxServer's API is reachable.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `cmd/mcp-store/`, `internal/store/`, `deploy/{compose.yaml,install.sh,lumi.yaml}`
- Test seams: a fake engine socket and a fake LinuxServer API (testutil, like FakeSeerr), including an
  image whose description carries instructions.
- Blocked by: 1.3

#### Step 2.2: the search, the buttons and the flow (Size: M)
- Acceptance criteria:
  - `lumi.find_app`: a web look-up of its own (as `lumi.find_title`); a result LinuxServer packages comes
    back as an image name, any other as a labelled mention with no image; capped (D11).
  - Owner-only DM flow: what's installed first, then LinuxServer, then the web; two or three suggestions;
    "nothing fits" and "not a container job" are answers. Each LinuxServer suggestion is a button (as the
    title picks' `pick:` buttons are); the press, bound to the owner and expiring, calls `store.propose`.
    The model has no propose tool.
  - Lumi never says an app is installed or set up unless `store.status` says so: a claim check, as the
    status claims have.
- Verification command: `go vet ./... && go test -count=1 ./...`, the try suite's unit tests
- Files likely touched: `internal/bot/{findapp,bot}.go`, `internal/prompt/prompt.go`, `internal/agent/agent.go`, `deploy/lumi.yaml`, `deploy/test/claims.json`
- Test seams: the agent's scripted runs (testutil.Script), the bot world's fake tools, a press from someone
  else and an expired press.
- Blocked by: 2.1

#### Step 2.3: deploy and the live try (Size: S)
- Acceptance criteria: Store first (install.sh), then Lumi (install.sh --no-model); Ronnie's DM test above;
  a draft installed and undone from the page.
- Verification command: the runbook's checks.
- Blocked by: 1.4, 2.2

## Decision log

| Decision | Chosen option | Why |
| --- | --- | --- |
| D1. What Lumi sends | A small draft; the engine's code builds the `catalog.App` | A draft can't name the fields that carry app-specific logic or reach (first login, keys, proxy network, schedule, public health path). The safety is the types', not the model's. (ChatGPT's D.) |
| D2. Who installs | Ronnie, on the Store page | The engine is root; a Discord bot read by members shouldn't reach install. Lumi only proposes. |
| D3. How Lumi reaches the engine | A second socket with four routes, its own group and uid | Keeps the page's socket as it is, and bounds Lumi to proposing even if mcp-store is compromised. The uid check is the boundary; a read-only mount isn't one. |
| D4. Draft rules | As "The draft" lists | `App.Check()` reserves only PUID, PGID, TZ, UMASK and the tile key (`catalog.go`); `DOCKER_MODS` makes LinuxServer's start download and run code from another image, around any image check. |
| D5. Where the internet is reached | Lumi and mcp-store only; the engine and the page stay offline | The engine is root and the page is sandboxed with no network. The publisher check is the image's prefix, which needs no network. |
| D6. Search breadth | Broad; only LinuxServer images become drafts (Ronnie, Nov 30) | Others can be named with a label. Web pages are data: only LinuxServer's list turns a result into an image name. |
| D7. Who chooses | Ronnie's button press, bound to him, expiring; the model has no propose tool | The prompt can't be what stops a proposal. (ChatGPT's C.) |
| D8. The image | The tag (`:latest`); the review shows LinuxServer's version and date, and the op records the pulled digest (Ronnie, Nov 30) | SABnzbd, Prowlarr, Sonarr, Radarr, Emby and Plex already run LinuxServer's `:latest`; pinning only drafts wouldn't change that trust and would stop them updating, since the Store has no update path. |
| D9. A draft's health check | Anything below 500 on `/` (Ronnie, Nov 30) | LinuxServer names no health path, and the exact-200 check (`system.go`) fails on apps that redirect to their login. A crash or no answer still fails, and the install is put back. |
| D10. Who and where | Ronnie only, in his DMs (both reviews agreed) | Proposing reaches the root engine's queue. |
| D11. Look-up limits | 3 searches a look-up, 10 look-ups a day, Sonnet, set in lumi.yaml, cached, stopping when spent (Ronnie, Nov 30) | At most 30 searches a day, about $0.30 plus tokens. |

Assumptions (correct now or they stand): a draft gets no Uptime Kuma check (with no public health path it
would check Tinyauth's login page); the Store deploys before Lumi; a category the group table lacks goes to
"Run the server".

## Not yet specified

- Phase 1: the group table and the volume table's full list, settled at 1.1 against LinuxServer's current
  list.
- Phase 2: the exact prompt wording, settled at its pickup against the try suite.
- Later, out of v1: other publishers (Docker Hub official or verified), an update path for Store apps (which
  pinning would need), co-admins proposing, and apps needing app-specific handling (hand-made entries).

## Always / Never

- Always: the engine builds and checks every draft with the same rules as hand-made apps plus the draft
  rules, again at install; Ronnie installs; the review says what Lumi filled in, where it came from and what
  was left out.
- Never: compose text or a catalog entry from a model; a proposal without Ronnie's press; a route that lets
  Lumi install, remove or change an app; internet access for the engine or the page; a secret in a draft.

## Progress

| Phase | Status |
| --- | --- |
| 1. The Store takes drafts | planned |
| 2. Lumi finds and proposes | planned |
