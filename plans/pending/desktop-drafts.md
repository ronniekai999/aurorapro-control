# Store drafts: LinuxServer's desktop apps

Asked for by Ronnie on Dec 5, 2026. Lumi had answered: "Firefox and Chrome are on
LinuxServer's list, but neither can be a Store draft because they need a container option
the Store doesn't offer, like more shared memory." He wants that fixed. Decided with him the
same day (the decision log below). Tracker: ClickUp (AuroraPro › Lumi › Server), one task
per step, all made before any step starts. It amends `plans/archive/store-drafts.md`'s
"What mcp-store enforces".

## Why they're refused today

LinuxServer's data (Dec 1 snapshot) lists 86 live desktop apps that share two needs. Each
one runs a whole desktop in its container, shown in a web page: Firefox, Chrome,
Chromium, Brave, LibreOffice, GIMP, VS Code, Calibre, Steam and so on.

1. **Shared memory.** Each has one required `custom` entry: `shm_size: 1gb` ("needed for
   any modern website to function like youtube"). Lumi's fit refuses any required
   `custom` entry (`WhyCustom`), and a draft has no field to carry one.
2. **Two ports.** Each lists two required ports: 3000 (HTTP, which LinuxServer says must
   be proxied) and 3001 (HTTPS, with its own self-signed certificate). A draft has one
   port, so once the first need is met, Lumi would refuse them with "it needs 2 ports, and
   the Store gives an app one".

Caddy already gives every Store app HTTPS in front of Tinyauth. So 3000 behind Caddy is
the setup LinuxServer asks for, and 3001 isn't needed.

## What changes

- A draft carries shared memory: `shm_mib`, an integer. 0 (or absent) means Docker's
  default; otherwise it must be 64 to 2048 (2 GB, Ronnie's cap). The engine checks it,
  writes `shm_size: "<n>m"` into the app's compose file, and the review names it. A
  catalog app can carry the same field under the same rule (none does today).
- Lumi's fit takes a required `custom` entry only when it is `shm_size` with a value it
  can read (a number, optionally `b`, `k`, `kb`, `m`, `mb`, `g` or `gb`, any case) that
  comes to 64 to 2048 MiB. It also takes at most one such entry. Every other required
  `custom` entry is still refused (WireGuard's `sysctls`, say), as are values over 2 GB
  (with their own reason).
- Lumi's fit takes the desktop pair: when the required ports are exactly 3000/tcp and
  3001/tcp, the draft's port is 3000, and "port 3001 (its HTTPS twin: Caddy serves the
  page over HTTPS)" goes in what it leaves out. Any other two or more required ports are
  refused as today.
- Nothing else about these apps changes. Their optional settings, devices (`/dev/dri`)
  and security options (`seccomp:unconfined`) are left out and listed, as for any draft.

## Phases

### Phase 1: the engine takes a draft's shared memory (aurorapro-control)
Verified when: `go vet ./... && go test -count=1 ./...` pass, CI's real-compose test
accepts a rendered desktop draft, and a draft with `shm_mib` outside 64–2048 is refused.

#### Step 1.1: a draft's shared memory (Size: S)
- Acceptance criteria:
  - `catalog.Draft` gains `ShmMiB int \`json:"shm_mib,omitempty"\``, and `catalog.App`
    gains `ShmMiB int`. `CheckDraft` and `App.Check` take 0 or 64 to 2048 and nothing
    else. `Draft.App` copies it across. Drafts already kept (no field) read as 0 and are
    unchanged.
  - `render.Compose` writes `shm_size: "<n>m"` under the service when it isn't 0, and
    nothing otherwise, so every compose file the Store writes today is byte for byte
    the same. A test pins this.
  - The page's draft review and install review say "Shared memory: 1 GB" (whole GB as
    GB, otherwise MB). A draft that asks for it also gets a risk line: "It runs a whole
    desktop on the server (a web browser, an office suite): whoever gets past Tinyauth
    uses it from inside your home network." CLAUDE.md's Store invariants say a draft
    may carry shared memory and nothing else beyond its fields.
- Verification command: `go vet ./... && go test -count=1 ./...`, plus CI's
  `TestComposeShowsTheSecretsFilesNeverTheirValues` job (real `docker compose config`),
  extended to a draft with `shm_mib: 1024`.
- Files likely touched: `store/catalog/draft.go`, `store/catalog/catalog.go`,
  `store/render/render.go`, `store/page/` (review templates), their tests, `CLAUDE.md`.
- Test seams: `DecodeDraft`/`CheckDraft`, `render.Compose`, the page's review render.
- Blocked by: container updates 1.1 (PR #42) merged (Ronnie: build this right after it).

### Phase 2: Lumi proposes the desktop apps (lumi)
Verified when: Lumi's tests pass and its snapshot builds drafts for Firefox and Chrome
with `shm_mib: 1024` and port 3000.

#### Step 2.1: mcp-store's fit takes shared memory and the desktop pair (Size: M)
- Acceptance criteria:
  - `internal/store`'s `Draft` gains `ShmMiB` (same JSON name). The fit and builder
    follow "What changes" above. `WhyCustom` is reworded so it no longer names shared
    memory, and an over-cap value has its own reason: "it needs more shared memory
    than the Store gives (2 GB)".
  - Lumi's Store card for a draft shows "Shared memory: 1 GB" when the draft asks for
    it.
  - The snapshot input (`testdata/linuxserver.json`) gains Firefox, Chrome and one
    desktop app outside the browsers (LibreOffice), plus a made-up over-cap case. The
    drafts fixture (`testdata/linuxserver-drafts.json`) is rebuilt with `-update`, and
    its pinned sha256 changes.
- Verification command: Lumi's `go vet ./... && go test -count=1 ./...`.
- Files likely touched: `internal/store/fit.go`, `internal/store/draft.go`, the card's
  file under `internal/bot` or `internal/agent`, `internal/store/testdata/*`, their
  tests.
- Test seams: `Judge` on the snapshot, `TestSnapshot` (`snapshot_test.go`), and the
  card's render.
- Blocked by: 1.1 merged. The engine refuses a draft field it doesn't know
  (`DisallowUnknownFields`), so the engine has to take `shm_mib` first.

### Phase 3: the fixture, the deploys and the first desktop app

#### Step 3.1: the engine checks Lumi's desktop drafts (Size: XS)
- Acceptance criteria: aurorapro-control's `store/catalog/testdata/linuxserver-drafts.json`
  is Lumi's rebuilt file, with its sum, and the engine's draft test takes every draft in
  it, Firefox's and Chrome's included.
- Verification command: `go test -count=1 ./store/catalog/`.
- Files likely touched: `store/catalog/testdata/linuxserver-drafts.json`,
  `store/catalog/draft_test.go` (the sum).
- Test seams: `draft_test.go`'s snapshot test.
- Blocked by: 2.1 merged.

#### Step 3.2: deploy, then install Firefox (Size: S)
- Acceptance criteria:
  - Container updates 1.1 ships with this deploy (Ronnie, Dec 5), so its pre-checks run
    first, printing names, owners and modes only:
    - `/`, `/opt`, `/opt/mediastack`, `seerr/`, `tinyauth/` and `monitoring/` must be
      root's and not writable by others;
    - the stack's `docker-compose.override.yml` and Seerr's and Tinyauth's compose files
      must name no env file but `.env` and `wg-easy-init.env`, and use no `include`,
      `extends` or `label_file`;
    - Docker's disk needs 10 GiB free.

    A failed pre-check doesn't stop the deploy, because the check refuses that entry on
    its own. It goes into container updates 1.2's task.
  - The engine and page are deployed from merged `main` with `deploy/install.sh`, after
    copying the programs aside (`.bak-dd1`). Lumi's mcp-store follows, by its own
    runbook.
  - After the deploy, `aurora-store updates check` runs once by hand, and its list goes
    into container updates 1.2's task. It is the first real-Docker answer for that
    plan's open questions: the settings hash against the containers' labels, profiles,
    and the registry's answers.
  - Lumi offers a Firefox draft. Ronnie installs it from the Store page.
    `https://firefox.<domain>` opens Firefox behind Tinyauth, and a YouTube video plays.
  - He then keeps it or undoes it.
- Verification command: the deploy runbook's checks, then the install's own checks.
- Files likely touched: none in the repos (a deploy runbook in `docs/` if one is needed).
- Test seams: the live server.
- Blocked by: 3.1 merged, 2.1 merged, and the deploy-order question below.

## Decision log

| Decision | Chosen option | Why |
| --- | --- | --- |
| Which apps | All 86 desktop apps (Ronnie, Dec 5) | One rule covers them; each still goes through a draft and his review |
| Shared memory cap | 2 GB (Ronnie, Dec 5) | Room for an app that asks more than today's 1 GB |
| When | Right after #42 merges, before container updates 1.2 (Ronnie, Dec 5) | It touches different files |
| Which port | 3000, behind Caddy's HTTPS (implementer's choice) | LinuxServer says 3000 must be proxied; 3001's self-signed certificate would need Caddy to skip verification |
| Lower bound | 64 MiB (implementer's choice) | Docker's default; less would shrink it |
| Optional GPU and `seccomp:unconfined` | Left out and listed (implementer's choice) | As for every draft; a modern Docker doesn't need the seccomp option, and software rendering works without the GPU |
| Container updates 1.1 on the server early | Ships with 3.2's deploy, after its pre-checks (Ronnie, Dec 5) | It changes no container, and its first live run answers 1.2's real-Docker questions |

## Not yet specified

- Whether Selkies' page, its websockets and its health answer at `/` all work behind
  Caddy and Tinyauth is checked live at 3.2. Caddy proxies websockets on its own, and a
  draft's health check takes a 2xx or 3xx at `/`.

## Always / Never

- Always: a draft carries only its fields; the engine checks every value; Lumi's builder
  keeps to the engine's rules, so a draft it builds is one the engine takes.
- Never: a draft that carries another container option (devices, capabilities, security
  options, sysctls, privileged mode, host networking); shared memory over 2 GB; a second
  published port.

## Progress

| Step | Status |
| --- | --- |
| 1.1 a draft's shared memory | planned |
| 2.1 Lumi's fit | planned |
| 3.1 the fixture | planned |
| 3.2 deploy and Firefox | planned |
