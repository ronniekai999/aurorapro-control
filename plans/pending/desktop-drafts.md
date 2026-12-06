# Store drafts: LinuxServer's desktop apps

Asked for by Ronnie on Dec 5, 2026. Lumi had answered: "Firefox and Chrome are on
LinuxServer's list, but neither can be a Store draft because they need a container option
the Store doesn't offer, like more shared memory." He wants that fixed. Decided with him the
same day (the decision log below), and revised after the plan's first review. Tracker:
ClickUp (AuroraPro › Lumi › Server), one task per step, all made before any step starts.
It amends `plans/archive/store-drafts.md`'s "What mcp-store enforces".

## Why they're refused today

LinuxServer's desktop apps (Selkies) each run a whole desktop in their container, shown in
a web page. Counted on the list Lumi's tests use (`internal/store/testdata/linuxserver.json`:
LinuxServer's 224 images as of Nov 17), two things keep them from being drafts:

1. **Two ports.** Each lists two required ports: 3000 (plain HTTP, which LinuxServer says
   is meant only for a TLS-terminating proxy) and 3001 (HTTPS, with its own self-signed
   certificate). A draft has one port, so Lumi refuses them: "it needs 2 ports, and the
   Store gives an app one".
2. **Shared memory.** Most of them also have one required `custom` entry: `shm_size: 1gb`
   ("needed for any modern website to function like youtube"). Lumi's fit refuses any
   required `custom` entry (`WhyCustom`), and a draft has no field for one.

Caddy already gives every Store app HTTPS in front of Tinyauth, so 3000 behind Caddy is the
setup LinuxServer asks for, and 3001 isn't needed.

What opens, checked against that list with the two rules below and the engine's
`DecodeDraft` and `App.Check`:

- **82 new drafts, 118 in all (from 36).** 77 apps have both needs. 5 have the port pair
  but no shared-memory entry (kdenlive, lm-studio, orcaslicer, ppsspp, scummvm); they're
  desktops too, so they open as well.
- **Among them:** Firefox, Chrome, Chromium, Brave, LibreOffice, GIMP, Krita and
  Thunderbird.
- **Still refused, by the Store's other rules:**
  - VS Code, VSCodium, GitHub Desktop and MySQL Workbench (the `IPC_LOCK` capability);
  - Mullvad Browser (`NET_ADMIN`);
  - MAME (a `/mame` folder);
  - Double Commander and QDirStat (`/data` as their own storage);
  - shadps4 (its version isn't plain).
- **Not a desktop app:** Calibre (ports 8080, 8081 and 8181).
- **Refused:** Pelorus (shared memory with a lone 3001, HTTPS only, and LinuxServer says
  its ports should never be published).

## What these apps are (LinuxServer's Selkies security guide)

- **No login of their own by default.** Tinyauth is the only thing in front of them.
- **A terminal with passwordless sudo** in the web page, so anyone who reaches the page
  is root in the container.
- **File upload and download and two-way clipboard,** on by default.
- **`/config` is the desktop's home folder:** a browser's profile, with its saved logins
  and cookies, lives there.
- **A websocket guard set to `*` (any origin) in LinuxServer's containers**
  (`SELKIES_ALLOWED_ORIGINS`). Tinyauth's cookies cover every address under the domain,
  so a script on any other page of the domain could open a desktop's websocket with
  Ronnie's cookie. That page could be another Store app, a flaw in one, or another draft.

Ronnie chose (Dec 5) to keep LinuxServer's defaults, so no `HARDEN_DESKTOP`, and to allow
the stack-network choice with a warning. So the Store's job is to say all this plainly in
the review, and to close the websocket hole itself (Caddy's origin check, below), which
costs nothing in use.

## What changes

**A draft carries two new fields** (engine and Lumi):
- `desktop` (bool, omitted when false) says it's a LinuxServer desktop app. Its port must
  be 3000.
- `shm_mib` (int, omitted when 0) is shared memory in MiB: 0 means Docker's default,
  otherwise 64 to 2048 (2 GB, Ronnie's cap). Only a desktop draft may have a non-zero
  `shm_mib`.
- A catalog app may carry `ShmMiB` under the same 64–2048 rule (none does today).

**The engine, for a draft with `shm_mib`,** writes `shm_size: "<n>m"` into the app's
compose file. A compose file for anything else is byte for byte as today.

**The engine, for a desktop draft:**
- **Caddy route:** refuses (403) any request whose `Origin` header is present and isn't
  exactly `https://<the app's address>`, before Tinyauth. That closes the websocket hole
  from other pages of the domain without changing the app's own settings.
- **Review facts:** say "Shared memory: 1 GB" and "Port: 3000 (LinuxServer also lists
  3001, HTTPS with its own certificate; Caddy serves 3000 over HTTPS instead)". These
  are not in the proposer's-words box ("Nothing else here goes into the install") and
  not in "What it left out" (which lists optional items).
- **Login:** the review's login line says "none: Tinyauth is the only login" instead of
  "not known".
- **Risks:** the review lists these instead of the draft's generic login risk:
  - It runs a whole desktop on the server with no login of its own: whoever gets past
    Tinyauth gets a root terminal in its container (passwordless sudo), file upload
    and download, and the clipboard.
  - Its `/config` is the desktop's home: a browser keeps its saved logins and cookies
    there, and whoever gets past Tinyauth uses them.
  - From it, the server's home network is reachable: other devices, the router's page,
    and the stack's ports on the server's own address.
- **Stack network:** when its choice is on, the review adds: "On the stack's network,
  every container there (the arrs, Seerr, Lumi and its tools, other Store apps) can
  open it directly, with no login at all, root terminal included."

**Lumi's fit:**
- **The desktop pair:** when the required ports are exactly 3000/tcp and 3001/tcp, the
  draft is `desktop: true` with port 3000. 3001 isn't listed as left out. Any other two
  or more required ports are refused as today, and a lone 3001 stays refused (it isn't
  plain HTTP).
- **Shared memory:** for a desktop only, it takes one required `custom` entry whose
  `name_compose` is `shm_size` with a value it can read: digits, then optionally `b`,
  `k`, `kb`, `m`, `mb`, `g` or `gb` in any case, read as Docker does (binary: k = 1024).
  The value must come to a whole number of MiB from 64 to 2048; that becomes `shm_mib`.
  It refuses, each with its own reason:
  - shared memory on an app that isn't a desktop;
  - a value it can't read, or one under 64 MiB;
  - a value over 2 GB;
  - two such entries;
  - any other required `custom` entry (WireGuard's `sysctls`, say).
- **The "may have no web page" hint** doesn't fire for a desktop.

**Nothing else about these apps changes.** Their optional settings and the two apps'
optional security options (Steam's and ScummVM's `seccomp:unconfined`) are left out and
listed, as for any draft.

## Phases

### Phase 1: the engine (aurorapro-control)
Verified when: `go vet ./... && go test -count=1 ./...` pass, and CI's real-compose and
real-Caddy tests take a desktop draft.

#### Step 1.1: a draft's desktop and shared-memory fields (Size: S)
- Acceptance criteria:
  - **Fields:**
    - `catalog.Draft` gains `Desktop bool \`json:"desktop,omitempty"\`` and
      `ShmMiB int \`json:"shm_mib,omitempty"\``. `catalog.App` gains `Desktop bool` and
      `ShmMiB int`.
    - `CheckDraft` refuses: a desktop whose port isn't 3000; a non-zero `shm_mib` on a
      draft that isn't a desktop; and a non-zero `shm_mib` outside 64–2048. `App.Check`
      refuses a non-zero `ShmMiB` outside 64–2048.
    - `Draft.App` copies both across. Drafts already kept read as false and 0, unchanged.
  - **Compose:** `render.Compose` writes `shm_size: "<n>m"` under the service when
    `ShmMiB` isn't 0, and nothing otherwise. A test pins every catalog app's compose
    file, and a draft without the fields, byte for byte against today's.
  - **Review and docs:**
    - The page's draft facts show "Shared memory" (whole GB as GB, otherwise MB) and the
      desktop port line, both as "What changes" says.
    - CLAUDE.md's Store invariants say a draft may carry `desktop` and `shm_mib` and
      nothing else beyond its fields.
- Verification command:
  - `go vet ./... && go test -count=1 ./...`.
  - CI's real-compose job runs a new test (added to the job's `-run` pattern and its
    PASS-line check): `docker compose config` takes a rendered desktop draft with
    `shm_mib: 1024` and normalises `shm_size` to `1073741824`.
- Files likely touched: `store/catalog/draft.go`, `store/catalog/catalog.go`,
  `store/render/render.go`, `store/page/` (the draft review template), their tests,
  `.github/workflows/ci.yml`, `CLAUDE.md`.
- Test seams: `DecodeDraft` and `CheckDraft`, `render.Compose`, the page's review
  render.
- Blocked by: container updates 1.1 (PR #42) merged, and this plan merged.

#### Step 1.2: a desktop draft's route and review (Size: S)
- Acceptance criteria:
  - **Route:** a desktop app's Caddy route refuses (403) a request whose `Origin` header
    is present and isn't exactly `https://<its address>`, before Tinyauth. Requests with
    no `Origin` and its own origin pass to Tinyauth as today. Other apps' routes are
    byte for byte as today.
  - **Review:** a desktop draft's review has the login line ("none: Tinyauth is the only
    login"), the three risk lines from "What changes", and the stack-network line when
    that choice is on.
  - **Tests:** pinned by `TestTheDesktopRouteRefusesOtherOrigins`, through a real Caddy
    when `STORE_CADDY` names a binary, as `TestTheRouteThroughARealCaddy` is. It covers
    another subdomain's origin, `null`, the app's own origin, no origin, and a websocket
    upgrade from another origin.
- Verification command: `go vet ./... && go test -count=1 ./...` (CI runs the real-Caddy
  tests).
- Files likely touched: `store/render/` (the route), `store/page/` (the review),
  `store/catalog/draft.go` (the risks), their tests.
- Test seams: the rendered route through a real Caddy; the page's review render.
- Blocked by: 1.1 merged.

### Phase 2: Lumi proposes the desktop apps (lumi)
Verified when: Lumi's tests pass, and its snapshot builds 118 drafts (the plan review's
count; the snapshot test pins whatever the builder really gives, and a different number
is explained in the PR), Firefox's and Chrome's with `desktop: true`, `shm_mib: 1024` and
port 3000.

#### Step 2.1: mcp-store's fit takes the desktop pair and shared memory (Size: M)
- Acceptance criteria:
  - **Fields and Bind:** `internal/store`'s `Draft` gains `Desktop` and `ShmMiB` with the
    engine's JSON names, both `omitempty`, so a draft without them sends nothing new
    and today's 36 drafts keep their bytes. `Bind` covers each only when it's set, so
    today's cards keep their bind.
  - **Fit, builder and reasons:** they follow "What changes".
    - `WhyCustom` becomes "it needs a container option the Store doesn't give (such as
      kernel settings)".
    - The new reasons are: "it asks for shared memory, which the Store gives only
      LinuxServer's desktop apps"; "its shared memory setting isn't a size the Store
      can give"; "it needs more shared memory than the Store gives (2 GB)"; and "it
      lists shared memory twice".
    - The edge cases are table tests in `fit_test.go`, never edits to the vendored
      `linuxserver.json`: binary units, a decimal, under 64 MiB, over 2 GB, two
      entries, shared memory without the pair, and a lone 3001.
    - Its existing cases change where they named `WhyCustom` for desktops (`firefox`,
      `webtop`, the `shm_size` case).
  - **The card and the snapshot:**
    - The Store card (`internal/bot/storedraft.go`) shows "Shared memory: 1 GB" and the
      desktop port line.
    - The snapshot test's count goes from 36 to 118, and `testdata/linuxserver-drafts.json`
      is rebuilt with `-update`, with its new sha256.
    - Lumi's README and `fit.go`'s "What mcp-store enforces" comments say the new
      rules.
- Verification command: Lumi's `go vet ./... && go test -count=1 ./...`.
- Files likely touched: `internal/store/fit.go`, `internal/store/draft.go`,
  `internal/bot/storedraft.go`, `internal/store/testdata/linuxserver-drafts.json`,
  `snapshot_test.go`, `fit_test.go`, `README.md`.
- Test seams: `Judge` on the snapshot, `TestTheSnapshotGivesTheSharedDrafts`, and the
  card's render.
- Blocked by: 1.1 merged. The engine refuses a draft field it doesn't know
  (`DisallowUnknownFields`), so it has to know them first. Lumi isn't deployed until 3.2,
  after the engine.

### Phase 3: the fixture, the runbook, the deploys and the first desktop app

#### Step 3.1: the engine checks Lumi's desktop drafts, and the runbook (Size: S)
- Acceptance criteria:
  - **The fixture:** `store/catalog/testdata/linuxserver-drafts.json` is Lumi's rebuilt
    file, with its sum. `TestLinuxServersDraftsPass` expects 118 drafts and takes every
    one, Firefox's and Chrome's included.
  - **The runbook:** `docs/desktop-drafts-deploy.md` is written: 3.2's steps, its checks
    and its rollback.
    - The rollback discards any waiting desktop draft first, because an older engine
      reads a kept draft without its new fields and would install it without its shared
      memory or its route's origin check.
    - It says the update check's `aurora-store/candidate:*` tags and `updates.json` stay
      behind an older engine, and how to remove them by name.
- Verification command: `go test -count=1 ./store/catalog/`.
- Files likely touched: `store/catalog/testdata/linuxserver-drafts.json`,
  `store/catalog/draft_test.go`, `docs/desktop-drafts-deploy.md`.
- Test seams: `draft_test.go`'s snapshot test.
- Blocked by: 2.1 merged, 1.2 merged.

#### Step 3.2: deploy, then install Firefox (Size: S)
- Acceptance criteria:
  - **What it deploys:** `main` at 3.1's merge. It ships container updates 1.1 as well
    (Ronnie, Dec 5): the check, and no update op. Container updates 1.2 merges only
    after this deploy, so the deploy never carries an update without 1.3's probes.
  - **Pre-checks, from container updates' rule 9** (names, owners and modes only):
    - `/`, `/opt`, `/opt/mediastack`, `seerr/`, `tinyauth/` and `monitoring/` are
      root's and writable by nobody else, sticky folders aside;
    - the stack's compose files, override, `.env` and `wg-easy-init.env`, and Seerr's
      and Tinyauth's compose files and `.env`s, are root's and writable by nobody else;
    - those compose files name no env file but `.env` and `wg-easy-init.env`, and use
      no `include`, `extends` or `label_file`;
    - Docker's disk has 10 GiB free.

    A failed pre-check doesn't stop the deploy, because the check refuses that entry on
    its own. It goes into container updates 1.2's task.
  - **The deploy, by the runbook:**
    - Back up first: the programs to `.bak-dd32`, and their sha256s, the source and
      `install.sh` to `/root/dd32-backup`.
    - Then `deploy/install.sh`, then Lumi's mcp-store by its own runbook.
    - Then `aurora-store updates check` once by hand. Its list goes into container
      updates 1.2's task: the first real-Docker answers (the settings hash against the
      containers' labels, profiles, the registry).
    - Note whether Tinyauth's cookie is `SameSite=Lax` or `Strict`.
  - **Acceptance:**
    - Lumi offers a Firefox draft. Ronnie installs it from the Store page.
    - `docker inspect firefox` shows a 1073741824-byte `ShmSize`.
    - `https://firefox.<domain>` opens behind Tinyauth, and a YouTube video plays.
    - A request to it with another subdomain's `Origin` gets 403.
    - He then keeps it or undoes it.
  - **After it:** CLAUDE.md's `server/` paragraph records the deploy and the new backup.
    `.bak-s34l` and `/root/s34l-backup` are removed once Firefox is accepted, and
    CLAUDE.md says so.
- Verification command: the runbook's checks, then the install's own checks.
- Files likely touched: `CLAUDE.md` (after the deploy).
- Test seams: the live server.
- Blocked by: 3.1 merged (and so 2.1 and 1.2).

## Decision log

| Decision | Chosen option | Why |
| --- | --- | --- |
| Which apps | Every desktop app the Store's other rules allow: 82 new on the Nov 17 list (Ronnie, Dec 5) | Each still goes through a draft and his review |
| What makes a desktop | The 3000/3001 required port pair (implementer's choice) | It's what LinuxServer's Selkies apps share; shared memory alone also matches Pelorus, which is HTTPS-only |
| Shared memory cap | 2 GB (Ronnie, Dec 5) | Room for an app that asks more than today's 1 GB |
| Hardening | LinuxServer's defaults: no `HARDEN_DESKTOP` (Ronnie, Dec 5) | His call, with the root terminal, file transfers and the profile spelled out in every desktop review |
| Stack network for desktops | Allowed, with its own risk line (Ronnie, Dec 5) | His call; the choice is off unless he turns it on |
| Websocket hole from other pages of the domain | Caddy refuses another `Origin` on desktop routes (implementer's choice) | Closes it without changing the app's settings, and a real-Caddy test can pin it; LinuxServer's own guard is `*` and its value format isn't documented |
| When | Right after #42 merges, before container updates 1.2 (Ronnie, Dec 5) | — |
| Which port | 3000, behind Caddy's HTTPS (implementer's choice) | LinuxServer says 3000 is for a TLS-terminating proxy; 3001's self-signed certificate would need Caddy to skip verification |
| Lower bound | 64 MiB (implementer's choice) | Docker's default; less would shrink it |
| Container updates 1.1 on the server early | Ships with 3.2's deploy, after its pre-checks (Ronnie, Dec 5) | It changes no container, and its first live run answers 1.2's real-Docker questions |

## Not yet specified

- Whether Selkies' page, its websockets and its health answer at `/` all work behind Caddy
  and Tinyauth is checked live at 3.2. What's known:
  - Caddy proxies websockets on its own.
  - The arrs' pages already use websockets (SignalR, under `/sonarr/signalr/` and the
    like) through the same `forward_auth` in the Caddyfile.
  - A draft's front-page check takes 2xx, 3xx, 401 and 403.

  If Selkies fails there, the install's check fails and it's put back, so nothing stays
  half-installed. The fix would then be a plan change.
- Each desktop's `/config` grows without bound on APPDATA's disk, and with no GPU Selkies
  encodes its video on the CPU. Both are left to Ronnie's eye on the dashboard. The
  effect on container updates (copies over 2 GiB are refused, and desktop images are
  large) is recorded in that plan.

## Always / Never

- **Always:**
  - a draft carries only its fields, and the engine checks every value;
  - Lumi's builder keeps to the engine's rules, so a draft it builds is one the engine
    takes;
  - a desktop's review says it has no login of its own, gives a root terminal, keeps a
    profile, and reaches the home network.
- **Never:**
  - a draft that carries another container option (devices, capabilities, security
    options, sysctls, privileged mode, host networking);
  - shared memory over 2 GB, or on an app that isn't a desktop;
  - a second published port;
  - a desktop route that takes a request from another origin.

## Progress

| Step | Status |
| --- | --- |
| 1.1 desktop and shared-memory fields | planned |
| 1.2 a desktop draft's route and review | planned |
| 2.1 Lumi's fit | planned |
| 3.1 the fixture and the runbook | planned |
| 3.2 deploy and Firefox | planned |
