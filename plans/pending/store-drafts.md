# Store drafts: ask Lumi for an app, install it from the Store

Ticket: ClickUp, AuroraPro › Lumi › Server: "Store drafts: Lumi finds apps, you install from the Store".
Repos: aurorapro-control (the Store, Phase 1) and lumi (the search and the proposals, Phase 2).

## What it is

Ronnie DMs Lumi: "find me a container that does speed tests". Lumi:

1. Says what he already runs that does it ("you already have Speedtest Tracker").
2. Searches: LinuxServer's own list first (its API, no AI), then the web (a capped look-up of its own, as
   `lumi.find_title` does for films).
3. Suggests two or three, each with who publishes it, when it was last updated and what it would need (the
   library, the downloads, the arrs, a login of its own). Or it says nothing fits, or that it isn't a job for
   a container.
4. On his pick, proposes it: a **draft** catalog entry lands on the Store page, marked as Lumi's.
5. He opens it on the page, reads the usual review, and presses Install, or Discard.

Lumi never installs. A draft is the same structured entry a hand-made catalog app is (`catalog.App`), checked
by the same `App.Check()` plus draft rules, so nothing it can't already express is reachable: no host paths,
no privileged mode, no host networking, no Docker socket, ports on 127.0.0.1 only, every app behind Tinyauth.
Claude never writes compose text.

## Phases

### Phase 1: the Store takes drafts (aurorapro-control)

Verified when: a draft proposed over the new socket shows on the page, installs through the usual op, and
undoes cleanly; the old socket, the page's routes and every hand-made app are unchanged.

#### Step 1.1: drafts as data, one lookup for catalog and drafts (Size: M)
- Acceptance criteria:
  - `catalog.Draft` (JSON) converts to a `catalog.App`; `CheckDraft` = `App.Check()` plus the draft rules
    (Decision log: D4).
  - The engine keeps drafts root-only in `/var/lib/aurora-store/drafts/<id>.json`; one lookup answers for
    catalog apps and drafts, replacing every `catalog.Get` and `catalog.Apps` use in the engine, the api,
    the journal and the command line (eleven and three today); the page, which can't read the engine's
    files, learns drafts from the catalog route. An installed draft's entry stays until it is undone.
  - No behaviour change for hand-made apps: their tests pass untouched.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/catalog/{catalog,draft}.go`, `store/engine/{engine,journal,remove,review,tilekey}.go`, `store/api/api.go`, `cmd/aurora-store/main.go`
- Test seams: `CheckDraft` table tests; an engine install and undo of a draft against the fake Docker the engine tests use.
- Blocked by: none

#### Step 1.2: the proposer's socket (Size: M)
- Acceptance criteria:
  - A second socket, `/run/aurora-store-propose/propose.sock`, root and group `aurora-store-propose` 0660,
    served by the engine with four routes only: catalog, installed, propose a draft, list drafts. The
    existing socket and its group (the page's user only) are unchanged.
  - Callers are checked by uid (`SO_PEERCRED`): root, or the `aurora-store-propose` user; anyone else 403.
  - A proposal is at most 64 KiB, at most 10 drafts wait at once, a draft not acted on in 7 days is dropped,
    and the engine picks the draft's host port (a free one in 9100–9199), never the proposer.
- Verification command: `go vet ./... && go test -count=1 ./...` and `bash -n deploy/install.sh`
- Files likely touched: `store/api/{api,propose}.go`, `cmd/aurora-store/main.go`, `deploy/{install.sh,aurora-store.service}`, `CLAUDE.md` (the Store invariants)
- Test seams: the api tests' peer-uid fake; install.sh's user and group in a throwaway container.
- Blocked by: 1.1

#### Step 1.3: drafts on the Store page (Size: M)
- Acceptance criteria:
  - A "Suggested by Lumi" section; each draft opens the usual review, plus where each field came from
    (LinuxServer's data, or Lumi's reading of the web) and the image's publisher and last update.
  - Install runs the usual op; Discard (page route, Ronnie only) drops the draft.
  - The page still sends no image, path or compose text: Install names the draft by id.
- Verification command: `go test -count=1 ./store/page/...` (the browser test runs in CI's Chromium)
- Files likely touched: `store/page/{flow,lists,page}.go`, `store/page/templates/*`, `store/api/api.go`
- Test seams: the page's e2e and browser tests with a draft in the fake engine.
- Blocked by: 1.2

### Phase 2: Lumi finds and proposes (lumi)

Verified when: in Ronnie's DMs, "find me a container that does speed tests" says Speedtest Tracker is
already installed and suggests others; picking one puts a draft on the Store page.

#### Step 2.1: mcp-store, the proposer (Size: M)
- Acceptance criteria:
  - A new tool server, `mcp-store`, runs as the `aurora-store-propose` uid, mounts the proposer's socket
    folder read-only (as mcp-ops mounts lumi-gate's), and holds no secrets.
  - Tools: `store.installed` (the Store's apps), `store.linuxserver` (LinuxServer's API, cached 6 h, searched
    by words: name, description, category, last update, monthly pulls, and with `include_config` the ports,
    volumes and settings), `store.propose` (builds a draft from LinuxServer's config and the choices Lumi
    passes, and sends it to the engine).
  - `mcp-store check` says whether the socket answers and LinuxServer's API is reachable.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `cmd/mcp-store/`, `internal/store/`, `deploy/{compose.yaml,install.sh,lumi.yaml}`
- Test seams: a fake engine socket and a fake LinuxServer API (testutil, like FakeSeerr).
- Blocked by: 1.2

#### Step 2.2: the search and the flow (Size: M)
- Acceptance criteria:
  - `lumi.find_app`: a web look-up of its own (as `lumi.find_title`), returning only images that LinuxServer
    lists (D6), capped (question 4).
  - Admin-lane prompt flow: what's installed first, then LinuxServer, then the web; two or three suggestions
    with publisher, last update and needs; "nothing fits" and "not a container job" are answers; proposing
    only on his pick.
  - Lumi never says an app is installed or set up: a claim check, as the status claims have.
  - Proposing is the owner's only (question 2).
- Verification command: `go vet ./... && go test -count=1 ./...`, the try suite's unit tests
- Files likely touched: `internal/bot/findapp.go`, `internal/prompt/prompt.go`, `internal/agent/agent.go`, `deploy/lumi.yaml`, `deploy/test/claims.json`
- Test seams: the agent's scripted runs (testutil.Script), the bot world's fake tools.
- Blocked by: 2.1

#### Step 2.3: deploy and the live try (Size: S)
- Acceptance criteria: Store first (install.sh), then Lumi (install.sh --no-model); Ronnie's DM test above;
  a draft installed and undone from the page.
- Verification command: the runbook's checks.
- Blocked by: 1.3, 2.2

## Decision log

| Decision | Chosen option | Why |
| --- | --- | --- |
| D1. What Claude writes | A draft `catalog.App`, never compose text | Compose can express privileged, host networking and socket mounts; the struct can't. The safety is the struct's, not the model's. |
| D2. Who installs | Ronnie, on the Store page | The engine is root; a Discord bot read by members shouldn't reach install. Lumi only proposes. |
| D3. How Lumi reaches the engine | A second socket with four routes, its own group and uid | Keeps the page's socket and group as they are (the page's user only), and bounds Lumi to proposing even if mcp-store is compromised. |
| D4. Draft rules | LinuxServer image; no first-login, generated key, proxy network, tile key, schedule or public health path; stack network and library writes only with a stated reason, shown in the review | Those fields carry app-specific logic that needs a hand-made entry (option 1); the rest maps from LinuxServer's config. |
| D5. Where the internet is reached | Lumi and mcp-store only; the engine and the page stay offline | The engine is root and the page is sandboxed with no network by design. |
| D6. Web look-up results | Checked against LinuxServer's list before Lumi sees them | Pages are data: as `lumi.find_title` returns only titles Seerr has, a hostile page can't name an image the list doesn't. |

## Questions for Ronnie (first gate)

1. Drafts only from LinuxServer images in v1 (recommended), or also Docker Hub's official and verified publishers?
2. Proposing: only Ronnie (recommended), or co-admins too? (Searching is open to the admin lane either way.)
3. Where: Ronnie's admin DMs only (recommended), or #team as well?
4. The web look-up's caps: 3 searches a look-up, 10 look-ups a day, on Sonnet (recommended: at most 30
   searches, about $0.30 a day plus tokens), or LinuxServer's list only, with no web search?

Assumptions (correct now or they stand): drafts use `:latest` as the hand-made apps do (Diun watches them);
a draft gets no Uptime Kuma check by default (with no public health path, it would check Tinyauth's login
page); library access is read-only unless the draft says why it writes; the Store deploys before Lumi.

## Not yet specified

- Phase 2: the exact prompt wording, settled at its pickup against the try suite.
- Later, out of v1: images from other publishers (Docker Hub official or verified), and drafts that need
  app-specific handling (those stay hand-made: option 1).

## Always / Never

- Always: the engine checks every draft with the same rules as hand-made apps, plus the draft rules; Ronnie
  installs; the review says what Lumi filled in and where it came from.
- Never: compose text from a model; a route that lets Lumi install, remove or change an app; internet access
  for the engine or the page; secrets in a draft.

## Progress

| Phase | Status |
| --- | --- |
| 1. The Store takes drafts | planned |
| 2. Lumi finds and proposes | planned |
