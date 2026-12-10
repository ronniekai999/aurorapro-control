# Store drafts: LinuxServer's desktop apps

Asked for by Ronnie on Dec 5, 2026. Lumi had answered: "Firefox and Chrome are on
LinuxServer's list, but neither can be a Store draft because they need a container option
the Store doesn't offer, like more shared memory." He wants that fixed. Decided with him the
same day (the decision log below), and revised after the plan's seven reviews. Tracker:
ClickUp (AuroraPro › Lumi › Server), one task per step, all made before any step starts.
It amends `plans/archive/store-drafts.md`'s "What mcp-store enforces".

## Why they're refused today

LinuxServer's desktop apps (Selkies) each run a whole desktop in their container, shown in
a web page. Counted on the list Lumi's tests use (`internal/store/testdata/linuxserver.json`:
LinuxServer's 224 images as of Nov 17; 3.1 fetches the list again and recounts), two things keep
them from being drafts:

1. **Two ports.** Each lists two required ports for its desktop:
   - most use 3000 (plain HTTP, which LinuxServer says is meant only for a TLS-terminating
     proxy) and 3001 (HTTPS, with its own self-signed certificate);
   - BOINC uses 8080 and 8181 the same way.

   A draft has one port, so once their shared memory is taken, Lumi would refuse them:
   "it needs 2 ports, and the Store gives an app one". (Today 78 of the 83 that open are
   refused first by their shared-memory entry, below; the 5 without a required one get
   the two-port reason.)
2. **Shared memory.** Nearly all of them list a `custom` entry `shm_size: 1gb`, required
   for most and optional for a few ("needed for any modern website to function like
   youtube"). Lumi's fit refuses any required `custom` entry (`WhyCustom`), and a draft
   has no field for one.

Caddy already gives every Store app HTTPS in front of Tinyauth, so the HTTP port behind
Caddy is the setup LinuxServer asks for, and the HTTPS one isn't needed.

What opens, checked against that list with the rules below and the engine's `DecodeDraft`
and `App.Check` (two independent runs in the plan's reviews):

- **83 new drafts, 119 in all (from 36).** That's 82 apps on the 3000/3001 pair, plus
  BOINC on 8080/8181. All but ScummVM, which lists no shared memory, get 1 GB of it (four
  of them list it as optional).
- **Among them:** Firefox, Chrome, Chromium, Brave, LibreOffice, GIMP, Krita, Thunderbird
  and BOINC.
- **Still refused, by the Store's other rules:**
  - VS Code, VSCodium, GitHub Desktop and MySQL Workbench (the `IPC_LOCK` capability);
  - Mullvad Browser (`NET_ADMIN`) and Wireshark (host networking);
  - MAME (a `/mame` folder);
  - Double Commander and QDirStat (`/data` as their own storage);
  - shadps4 (its version isn't plain);
  - Calibre and Bitcoin Knots (a third required port beside the desktop pair);
  - four deprecated desktops (citron, freetube, series-troxide, steamos).
- **Refused:** Pelorus (shared memory without a desktop pair: its one port is 3001, HTTPS
  only, and LinuxServer says its ports should never be published).

## What these apps are (LinuxServer's Selkies security guide)

- **No login of their own by default.** Tinyauth is the only thing in front of them.
- **A terminal with passwordless sudo** in the web page, so anyone who reaches the page,
  or any program that breaks out of the browser inside it, is root in the container.
- **File upload and download, two-way clipboard and sharing links,** all on by default.
- **`/config` is the desktop's home folder:** a browser's profile, with its saved logins
  and cookies, lives there.
- **A websocket guard set to `*` (any origin) in LinuxServer's containers**
  (`SELKIES_ALLOWED_ORIGINS`). Tinyauth's cookies cover every address under the domain,
  so a script on any other page of the domain could open a desktop's websocket with
  Ronnie's cookie. That page could be another Store app, a flaw in one, or another draft.

Ronnie chose (Dec 5) to keep LinuxServer's defaults (no `HARDEN_DESKTOP`) and to allow the
stack-network choice with a warning. So the Store's job is to say all this plainly in the
review, and to close the websocket hole itself: Caddy refuses another origin on every
draft's route (below).

## What changes

**A draft carries two new fields** (engine and Lumi):
- `desktop` (bool, omitted when false) says it's a LinuxServer desktop app. Its port must
  be 3000 or 8080.
- `shm_mib` (int, omitted when 0) is shared memory in MiB: 0 means Docker's default,
  otherwise 64 to 2048 (2 GB, Ronnie's cap). Only a desktop draft may have a non-zero
  `shm_mib`.
- A catalog app may carry `ShmMiB` under the same 64–2048 rule (none does today).

`desktop` is the proposer's word, as every draft field is. It decides the port rule, whether
`shm_mib` may be set (2 GB at most either way) and the review's desktop wording. The safety control below doesn't rest on it: it's on every
draft's route, whatever the proposer says (the drafts plan's rule that safety rests on what
the engine builds).

**The engine, for a draft with `shm_mib`,** writes `shm_size: "<n>m"` into the app's
compose file. A compose file for anything else is byte for byte as today.

**The engine, for every draft's Caddy route** (an app with `Proposed` set, so never a
catalog app), refuses a request that carries another origin, before Tinyauth. By Ronnie's
choices (Dec 5):
- An `Origin` that isn't exactly the app's own is refused, whatever the method.
- `Origin: null` is refused too, except on a POST that the browser doesn't mark as from
  another site. A browser sends `null` with a page's own form posts when that page's
  referrer policy is `no-referrer`, and ZNC (one of today's drafts) logs in that way; its
  `Sec-Fetch-Site` then says `same-origin`. A page on another subdomain can make its own
  form posts say `null` too, but the browser marks them `same-site` or `cross-site`, and
  those are refused. A websocket handshake is a GET over HTTP/1.1, or a CONNECT over
  HTTP/3 (Caddy 2.11.9 offers websockets there; over HTTP/2, Go's server doesn't by
  default), so `null` is always refused there.

`render.Caddy` writes this first in the site block, before the catch-all `handle`:

```
	# Only this app's own pages may call it: another page of the domain
	# carries Tinyauth's cookie too (a desktop's websocket, say). A page's
	# own form posts may say "null" (a no-referrer page's), so a null POST
	# passes unless the browser marks it as from another site; a null
	# websocket handshake never does.
	@other_origin {
		header Origin *
		not header Origin https://<subdomain>.{$DOMAIN}
		not {
			header Origin null
			method POST
			not header Sec-Fetch-Site same-site
			not header Sec-Fetch-Site cross-site
		}
	}
	handle @other_origin {
		respond 403
	}
```

Caddy puts a `handle` with a matcher before one with none (handles with a single path
matcher are also ordered among themselves by path length; the rest keep file order). A
draft's route has no other matcher of its own (a draft's health check is never public, so
it has no `@health` block), so this block runs before the catch-all `handle` with
`forward_auth`. A request with no `Origin`, or its own, or a `null` POST the browser
doesn't mark as from another site, goes on to Tinyauth as today. `{$DOMAIN}` is the stack's `.env` value, which
the engine's stack check already holds to lower case, as browsers send `Origin`.

What it stops: a websocket from another page of the domain (the desktop hole), any call
from another real origin of any method, and a `null` form post another site's page makes.
What it can't stop: a request that carries no `Origin` at all (a link, an image, a
script, or another page of the domain framing the app: the frame's navigation carries no
`Origin` and Tinyauth's cookie goes with it, which the frame rule below covers), and a `null` POST from a browser that sends no `Sec-Fetch-Site` (every current
major browser sends it). For framing, every draft's route also sends
`X-Frame-Options: SAMEORIGIN` on each answer that has no rule of its own (`header
?X-Frame-Options SAMEORIGIN`, after the block; Ronnie, Dec 6, built in 3.1): the
block's 403, Tinyauth's answers and the app's, a websocket's 101 included, but not
Caddy's own error answers (a 502 while the app starts), which have no body. So a
browser shows the app in a frame only on its own pages. An app's own `X-Frame-Options`, or a
`Content-Security-Policy` `frame-ancestors` (which browsers read first), wins. What it refuses besides attacks: an outside sign-in service
posting back to a draft app, another site's cross-origin call, a browser extension's, and
the calls of a page the app serves sandboxed (a CSP `sandbox`, or a sandboxed frame): such a
page has an opaque origin, so its `fetch()` and XHR calls, form posts, CORS preflights and
websocket handshakes carry `Origin: null` (marked `cross-site`, but for the websocket,
which carries no `Sec-Fetch-Site`); its images and other plain GETs carry no `Origin` and
pass. (In Chrome 153, measured Dec 5, a `no-referrer` page's own
`fetch()` and XHR calls carry its real origin, and a GET none at all; only its form posts
say `null`. The Fetch standard also blanks the origin of a non-GET, non-HEAD request in a
mode other than `cors`, such as `fetch()` with `mode: 'same-origin'`, which a browser that
follows it would send as `null`: the check lets such a POST through (marked
`same-origin`) and refuses any other method. Firefox and Safari weren't
tried.) No Store app does that today, and a draft that needs it shows it at its
install's acceptance (3.2's upload and download check, for a desktop). Installed drafts
keep the route they were installed with: an existing draft gets this block only when
it's undone and a new draft of it is installed (a draft installs once; 3.2 lists them).

**The page and the engine's review, for a desktop draft:**
- **Rows** (`store/page/drafts.go`'s `draftRows`, after the image row):
  - "Shared memory": "1 GB" (whole GB as GB, otherwise MB), when `shm_mib` isn't 0.
  - "Its port": "3000, behind Caddy's HTTPS. LinuxServer also lists 3001 (HTTPS with its
    own certificate), which the Store doesn't publish." (8080 and 8181 for BOINC.)

  Neither row goes in the proposer's-words box ("Nothing else here goes into the
  install") or in "What it left out" (which lists optional items).
- **Login chip** (`templates/draft.html` and `templates/icons.html`'s `login-chips`, which
  installed drafts use too): "Its own login: none" instead of "Its own login: not known".
  An installed draft's panel (`appView`, in `store/page/page.go`) gains a desktop flag for
  it, read from the engine's draft list; when the engine doesn't list that draft any more,
  the chip stays "not known".
- **Risks** (`catalog.Draft.App`'s `Risks`), instead of the draft's generic login risk:
  - It runs a whole desktop on the server with no login of its own. Whoever gets past
    Tinyauth gets a root terminal in its container (passwordless sudo), file upload and
    download, the clipboard and sharing links. So does anything on the server itself, at
    127.0.0.1 on its port, with no login at all.
  - A page or file opened in it is one passwordless `sudo` away from root in its
    container.
  - Its `/config` is the desktop's home: a browser keeps its saved logins and cookies
    there, and whoever gets past Tinyauth uses them.
  - From it, the server's home network is reachable: other devices, the router's page,
    and the stack's ports on the server's own address.
  - As root in it, whatever runs there can leave files owned by root in its settings
    folder on the server's own disk, and in any library folder it may write (writes
    turned on), programs that run as root among them. Anyone with a
    login on the server who can reach that folder could use them to become root on the
    server, and they stay after an undo (the Store never deletes app data). (The line
    ends there. 3.2's pre-checks say whether the appdata disk is mounted
    `nosuid,nodev`, which stops them working: Ronnie, Dec 5.)
- **Done screen** (`store/page/flow.go`, an install's op page once it's done): "It has no
  login of its own: Tinyauth is the only thing in front of it, and past it is a root
  terminal." instead of a draft's unknown login (added at 1.2's review).
- **Stack network**, when that choice is on: the engine's review (`store/engine/review.go`'s
  `stackNetworkRisk`) gets a desktop branch, and the installed draft's panel, whose own
  stack-network sentence is in `store/page/drafts.go`, says the same: "It joins the stack's network (mediastack_default). Every app
  there (the arrs, Seerr, Lumi and its tools, other Store apps) can open its desktop
  directly, without Tinyauth: it has no login of its own, so they get a root terminal in
  it. As root there, with Docker's default network rights, it could also watch or
  imitate traffic between the stack's apps. It can reach their ports too, Homepage's (no
  login) among them."

**Lumi's fit:**
- **The desktop pairs:** when the required ports are exactly 3000 and 3001, or exactly
  8080 and 8181, each with or without `/tcp`, the draft is `desktop: true` with port
  3000 or 8080. The HTTPS port isn't listed as left out. Any other set of two or more
  required ports is refused as today.
- **Shared memory:** for a desktop only, it takes one `custom` entry whose `name_compose`
  is `shm_size`, required or optional, with a value it can read: digits, then optionally
  `b`, `k`, `kb`, `m`, `mb`, `g` or `gb` in any case, read as Docker does (binary:
  k = 1024). The value must come to a whole number of MiB from 64 to 2048; that becomes
  `shm_mib`. It refuses, each with its own reason:
  - a required shared-memory entry on an app that isn't a desktop (Pelorus);
  - a value it can't read, one that isn't a whole number of MiB, or one under 64 MiB;
  - a value over 2 GB;
  - two such entries;
  - any other required `custom` entry (WireGuard's `sysctls`, say).

  The entry it takes is never listed in `left_out`, optional or not. An optional
  shared-memory entry on an app that isn't a desktop stays left out and listed, as today.
- **Lumi's own words:** the "may have no web page" hint doesn't fire for a desktop. Lumi's
  model view (`internal/store/view.go`'s `View`) gains `Desktop bool`
  (`json:"desktop,omitempty"`), set by the same test the fit uses (the required ports are
  exactly a desktop pair), draftable or not (VS Code too; not Calibre or Bitcoin Knots,
  whose third port means the fit doesn't call them desktops), so the model can say "a
  whole desktop, shown in a web page" and what Lumi says matches the card.
- **Lumi's search:** in `Search`, a desktop's score (by the same test) is multiplied by
  0.85, so a single-purpose app that matches nearly as well comes first. Checked on the Nov 17 list
  with the new fit (a scratch copy, Dec 5): "rss reader" and "RSS feed reader" offer
  FreshRSS first (Thunderbird second), "email client" still offers Thunderbird first, and
  "firefox", "chrome" and "office suite" are unchanged. "web browser" offers DB Browser
  for SQLite first, with or without the factor (it matches "browser" in its name); that
  quirk is accepted, as "firefox" and "chrome" by name work.

**Nothing else about these apps changes.** Their other optional settings, BOINC's optional
`/dev/dri`, and the optional security options (Steam's and ScummVM's
`seccomp:unconfined`, Steam's `apparmor:unconfined`) are left out and listed, as for any
draft.

## Phases

Steps 1.1, 1.2, 2.1 and 3.1 have no deploys of their own; 3.2 deploys them together.

### Phase 1: the engine (aurorapro-control)
Verified when: `go vet ./... && go test -count=1 ./...` pass, and CI runs the real-compose
and real-Caddy tests named below and sees each one PASS.

#### Step 1.1: a draft's desktop and shared-memory fields (Size: S)
- Acceptance criteria:
  - **Fields:**
    - `catalog.Draft` gains `Desktop bool \`json:"desktop,omitempty"\`` and
      `ShmMiB int \`json:"shm_mib,omitempty"\``. `catalog.App` gains `Desktop bool` and
      `ShmMiB int`.
    - `CheckDraft` refuses: a desktop whose port isn't 3000 or 8080; a non-zero `shm_mib`
      on a draft that isn't a desktop; and a non-zero `shm_mib` outside 64–2048.
      `App.Check` refuses a non-zero `ShmMiB` outside 64–2048.
    - `Draft.App` copies both across. Drafts already kept read as false and 0, unchanged.
    - The tests that pin `App`'s fields and the built App whole (`draft_test.go`) take
      the two new fields.
  - **Compose:** `render.Compose` writes `shm_size: "<n>m"` under the service when
    `ShmMiB` isn't 0, and nothing otherwise. A test pins every catalog app's compose
    file, and a draft without the fields, byte for byte against today's.
  - **The page's rows and docs:**
    - `draftRows` shows the "Shared memory" and "Its port" rows as "What changes" says.
    - `store/page/browser_test.go`'s drafts (its odd and installed ones) include a
      desktop with `shm_mib`, so the new rows, and from 1.2 the chip, risk lines and
      stack-network sentence, are drawn at phone widths in CI's Chromium.
    - CLAUDE.md's Store invariants say a draft may carry `desktop` and `shm_mib`, and
      nothing else beyond its fields. (The no-deploy-until-3.2 line is already in
      CLAUDE.md's workflow section, from this plan's own PR.)
- Verification command:
  - `go vet ./... && go test -count=1 ./...`.
  - CI's real-compose step (in its one `test` job) runs a new test,
    `TestComposeTakesADesktopDraftsSharedMemory`, in `store/engine` beside today's
    real-compose test, added to the step's `-run` pattern and its PASS-line check. `docker compose config` takes a rendered desktop draft with
    `shm_mib: 1024` and normalises `shm_size` to `1073741824`.
- Files likely touched: `store/catalog/draft.go`, `store/catalog/catalog.go`,
  `store/render/render.go`, `store/page/drafts.go`, `store/page/browser_test.go`, their
  tests, `store/engine/` (the new real-compose test), `.github/workflows/ci.yml`,
  `CLAUDE.md`.
- Test seams: `DecodeDraft` and `CheckDraft`, `render.Compose`, the page's review
  render.
- Blocked by: container updates 1.1 (PR #42) merged, and this plan merged.

#### Step 1.2: the origin check on drafts' routes, and a desktop's review (Size: M)
- Acceptance criteria:
  - **Route:** every draft's Caddy route starts with the `@other_origin` block in "What
    changes". A catalog app's route is byte for byte as today.
    - `TestTheDraftRouteRefusesOtherOrigins`, in `store/render` beside
      `TestEveryPublicHealthPathIsExactThroughARealCaddy`, runs the rendered route
      through a real Caddy. Like that test, it swaps the site address, Tinyauth's address
      and the upstream for local ones, leaving the `@other_origin` block as written, and
      sets `DOMAIN=example.org` in Caddy's environment (unset, `{$DOMAIN}` is empty and the
      app's own origin would be refused). Its fake Tinyauth counts what it's asked and
      answers 200; its fake app answers 101 to a websocket upgrade.
    - Each 403 with Tinyauth never asked: another subdomain's origin (a GET, a POST, a
      websocket upgrade); `http://` of the app's own host; an upper-case copy of its
      host; `null` on a GET and on a websocket upgrade.
    - Each passed to Tinyauth: no origin; the app's own origin; a `null` form POST.
    - The app's own origin's websocket upgrade comes back 101 through `forward_auth`.
    - Also each 403: `null` on a POST marked `Sec-Fetch-Site: same-site`, and on one
      marked `cross-site`; a `CONNECT` (HTTP/1.1 form), a PUT and a DELETE with `null`
      (refused: a matcher that let every method but GET and CONNECT through would pass the
      CONNECT case alone; the cases pin those three methods, not every other). Each
      passed: a `null` POST marked `same-origin`, and one with no `Sec-Fetch-Site`.
    - CLAUDE.md's Store invariants say every draft's route, from this engine on, refuses
      another origin first, with the `null` POST exception and what the check can't stop
      (requests with no `Origin`).
  - **CI:** a CI step gets the Caddy the server runs (`docker exec caddy caddy version`
    at pickup; the stack's image is the floating `caddy:2`), pinned by version and hash
    and noted in the PR. As built (pending Ronnie's choice, see the decision log): `go
    install` of Caddy's module at that version, every module checked against the Go
    checksum database, and Caddy's own module hash checked by the step. It runs the
    real-Caddy tests with `STORE_CADDY` set and `-v`, and checks each one's `--- PASS:`
    line:
    - `TestTheRouteThroughARealCaddy`;
    - `TestEveryPublicHealthPathIsExactThroughARealCaddy`;
    - `TestTheDraftRouteRefusesOtherOrigins`.

    Until now nothing in CI set `STORE_CADDY`, so the first two always skipped.
  - **Review:** a desktop draft gets the login chip, the five risk lines, and the
    stack-network wording, as "What changes" says, in both the draft's review and an
    installed draft's panel, and the done screen's line.
- Verification command: `go vet ./... && go test -count=1 ./...`, and CI's real-Caddy step
  with its PASS lines.
- Files likely touched: `store/render/render.go`, `store/catalog/draft.go` (the risks),
  `store/engine/review.go`, `store/page/templates/draft.html`,
  `store/page/templates/icons.html`, `store/page/drafts.go`, `store/page/page.go`
  (`appView`), their tests, `.github/workflows/ci.yml` (its real-Caddy step runs
  `./store/page/` for `TestTheRouteThroughARealCaddy` and `./store/render/` for the
  other two), `CLAUDE.md`.
- Test seams: the rendered route through a real Caddy; the page's review render; the
  engine's review.
- Blocked by: 1.1 merged.

### Phase 2: Lumi proposes the desktop apps (lumi)
Verified when: Lumi's tests pass, and its snapshot builds 119 drafts (the plan reviews'
count; the snapshot test pins whatever the builder really gives, and a different number is
explained in the PR), Firefox's and Chrome's with `desktop: true`, `shm_mib: 1024` and
port 3000.

#### Step 2.1: mcp-store's fit takes the desktop pairs and shared memory (Size: M)
- Acceptance criteria:
  - **Fields and Bind:** `internal/store`'s `Draft` gains `Desktop` and `ShmMiB` with the
    engine's JSON names, both `omitempty`, so a draft without them sends nothing new
    and today's 36 drafts keep their bytes. `Bind` covers each only when it's set, so
    today's cards keep their bind. `TestBind` (`internal/store/draft_test.go`) pins
    both: each field changes the bind when set, and a draft without them binds as
    today.
  - **Fit, builder and reasons:** they follow "What changes".
    - `WhyCustom` becomes "it needs a container option the Store doesn't give (such as
      kernel settings)".
    - The new reasons are:
      - "it asks for shared memory, which the Store gives only LinuxServer's desktop
        apps";
      - "its shared memory setting isn't a size the Store can give";
      - "it needs more shared memory than the Store gives (2 GB)";
      - "it lists shared memory twice".
    - The edge cases are table tests in `fit_test.go`, never edits to the vendored
      `linuxserver.json`: binary units, a decimal, a value that isn't whole MiB, under
      64 MiB, over 2 GB, exactly 2048 MiB (taken), upper-case units (`1GB`), two
      entries, an optional entry (taken, and not in `left_out`), required shared memory
      without a pair (Pelorus), the 8080/8181 pair, a pair written with `/tcp`, a pair
      plus a third port, and a desktop with another required `custom` entry (the only
      one of these new cases that reaches the reworded `WhyCustom`, as no image on the
      list does; a single-port app with a required `custom` entry other than shared
      memory reaches it too).
    - The required-`custom` check moves from its place today (after devices, before
      security options) to right after the port check; every other check keeps its
      place. So a pair plus a third port (Calibre) is refused as "it needs 3 ports, and
      the Store gives an app one", not by a shared-memory reason. The snapshot's
      reasons change for calibre, doublecommander, mame, pelorus, qdirstat and shadps4,
      and the PR lists each change.
    - Its existing cases change where they named `WhyCustom`: `firefox` and `webtop`
      (desktops, now drafts), and the `shm_size` case, a single-port app that now gets
      "it asks for shared memory, which the Store gives only LinuxServer's desktop apps".
  - **The card, the model view and the snapshot:**
    - The Store card (`internal/bot/storedraft.go`) shows a "Shared memory" line, and for
      a desktop its existing "Its page: port N inside the app" line goes on to say it's
      behind Caddy's HTTPS and that LinuxServer's HTTPS port (3001, or BOINC's 8181)
      isn't published: one line for the port, not a second.
    - `View` gains `Desktop`, as "What changes" says, and the `store.search` and
      `store.inspect` tool descriptions (`internal/store/server.go`) say what it means:
      a whole desktop, shown in a web page.
    - `TestTheSnapshotsRealShapes` pins that the "may have no web page" hint doesn't
      fire for desktops whose descriptions would trip it (Blender, ONLYOFFICE, Opera).
    - `Search` multiplies a desktop's score by 0.85. `TestViewsAndSearch`'s RSS cases
      (`linuxserver_test.go`) hold unchanged, and they bound the factor from above (they
      fail at 0.91). Their comment, which says Thunderbird comes first "as no draft", is
      rewritten to cite the factor. A new case bounds it from below: "email client" has
      Thunderbird as its first result overall (at 0.41 or below, ddclient moves ahead).
      So the tests allow about 0.42 to 0.905. Its check of `View`'s JSON keys gains
      `desktop`.
    - The snapshot tests' count goes from 36 to 119: `TestTheSnapshotGivesTheSharedDrafts`
      and `internal/bot/storedraft_test.go`'s `TestEverySnapshotDraftsCardFits`, whose
      every card must still fit its 1900 units with the new lines.
    - `testdata/linuxserver-drafts.json` is rebuilt with `-update`, with its new sha256.
    - Lumi's README and `fit.go`'s "What mcp-store enforces" comments say the new rules.
- Verification command: Lumi's `go vet ./... && go test -count=1 ./...`.
- Files likely touched: `internal/store/fit.go`, `internal/store/draft.go`,
  `internal/store/view.go`, `internal/store/server.go`, `internal/store/draft_test.go`,
  `internal/store/linuxserver_test.go`, `internal/bot/storedraft.go`,
  `internal/bot/storedraft_test.go`,
  `internal/store/testdata/linuxserver-drafts.json`, `internal/store/snapshot_test.go`,
  `internal/store/fit_test.go`, `README.md`.
- Test seams: `Judge` on the snapshot, `TestTheSnapshotGivesTheSharedDrafts`, and the
  card's render.
- Blocked by: 1.1 merged. The engine refuses a draft field it doesn't know
  (`DisallowUnknownFields`), so it has to know them first. Lumi is deployed at 3.2, after
  the engine, from master at or after 2.1's merge, by Lumi's `deploy/install.sh`: one
  image, so the `lumi` bot and mcp-store are recreated together. Both must be: the bot
  recomputes a card's bind (`internal/bot/storedraft.go`) and compares it with
  mcp-store's, so a new mcp-store beside an old bot fails every desktop card. If another
  Lumi change deploys from master before 3.2, the live engine refuses its desktop drafts
  as an unknown field, which is harmless: Lumi says the Store refused the draft, and
  nothing is kept.

### Phase 3: the fixture, the runbook, the deploys and the first desktop apps

#### Step 3.1: the engine checks Lumi's desktop drafts, and the runbook (Size: S)
- Acceptance criteria:
  - **The fixture:** `store/catalog/testdata/linuxserver-drafts.json` is Lumi's rebuilt
    file, with its sum. `TestLinuxServersDraftsPass` expects 119 drafts and takes every
    one, Firefox's and Chrome's included. LinuxServer's list is fetched again then and
    run through Lumi's fit by hand; a count other than 119 is explained in the PR (the
    tests keep the vendored Nov 17 list).
  - **The frame rule** (Ronnie, Dec 6): every draft's route sends `X-Frame-Options:
    SAMEORIGIN` unless the app sends its own rule (`header ?X-Frame-Options SAMEORIGIN`,
    after the origin check). Catalog apps' routes stay byte for byte. Pinned through
    the real Caddy in `TestTheDraftRouteRefusesOtherOrigins`: every answer, refused or
    passed (Tinyauth's 401 and a websocket's 101 among them), carries it once, and an
    app's own `DENY` stays alone.
  - **The runbook:** `docs/desktop-drafts-deploy.md` holds 3.2's steps, with a named
    command for every check, and its rollback.
    - The rollback puts Lumi back first, by its `deploy/install.sh` from
      `/root/dd32-backup/lumi-src.before`, or by retagging `lumi:before-dd32` (the bot and
      mcp-store together; an older engine refuses its desktop drafts' new fields).
    - Then it discards any waiting desktop draft, because an older engine reads a kept
      draft without its new fields and would install it without its shared memory, without
      the origin check on its route, and with the generic draft review (no desktop rows,
      chip or risk lines).
    - Then the programs. It says that an installed draft's route keeps its origin check
      (the route file stays as written), that the update check's `aurora-store/candidate:*`
      tags and `updates.json` stay behind an older engine, and how to remove them by
      name.
- Verification command: `go test -count=1 ./store/catalog/`.
- Files likely touched: `store/catalog/testdata/linuxserver-drafts.json`,
  `store/catalog/draft_test.go`, `docs/desktop-drafts-deploy.md`, `README.md` (its list
  of runbooks).
- Test seams: `draft_test.go`'s snapshot test.
- Blocked by: 2.1 merged, 1.2 merged.

#### Step 3.2: deploy, then install Firefox and Chrome (Size: S)
- Acceptance criteria:
  - **What it deploys:** `main` at 3.1's merge. It ships container updates 1.1 as well
    (Ronnie, Dec 5): the check, and no update op. First pre-check: `git log` of that
    commit holds no commit of container updates 1.2. That plan's 1.2 is blocked by this
    deploy, so the deploy never carries an update without 1.3's probes.
  - **Pre-checks, from container updates' rule 9** (names, owners and modes only):
    - `/`, `/opt`, `/opt/mediastack`, `seerr/`, `tinyauth/` and `monitoring/` are
      root's and writable by nobody else (`/` and `/opt`, above the projects, may be
      sticky instead; a project folder may not);
    - the stack's compose file, override, `.env` and `wg-easy-init.env`, Seerr's and
      Tinyauth's compose files and `.env`s, and `monitoring/compose.yaml` are root's
      and writable by nobody else;
    - those compose files name no env file but `.env` and `wg-easy-init.env`, and use
      no `include`, `extends` or `label_file`;
    - Docker's disk has 10 GiB free (Ronnie, Dec 5: below that, the desktop installs are
      held; a desktop's image is 1 to 5 GB, and an install checks no free space);
    - Docker's server version is 28.3.3 or later, or 28.0.0 or later with no firewalld
      running, and none of `allow-direct-routing` (daemon), a bridge's
      `trusted_host_interfaces`, or `DOCKER_INSECURE_NO_IPTABLES_RAW=1` is in use. Docker's
      28 release notes: 28.0.0 stopped neighbour hosts reaching ports published on a
      loopback address; 28.3.3 fixed CVE-2025-54388 (after a firewalld reload, such
      ports were reachable from the network); the three settings reopen it. `docker info`'s
      "Firewall Backend" is iptables (with or without firewalld): whether the nftables
      backend (experimental from Docker 29) keeps loopback-published ports closed to the
      network isn't known, so it counts as a failure. A `docker info` with no such line
      (the field came in 2025, after the first 28 releases) counts as iptables when the
      daemon is older than 29, which has no other backend. And Docker's own firewall rules
      are on: `"iptables": false` in `/etc/docker/daemon.json`, or `--iptables=false` on
      dockerd's command line (`ps -o args= -C dockerd`, and the unit's `ExecStart`), is a
      failure. With it off Docker writes none of the filtering 28.0.0 and 28.3.3 rely on,
      and "Firewall Backend" still says iptables (measured on 29.9.3), so that line
      can't show it. A desktop has no login of its own, so a failure here holds the
      desktop installs (not the deploy) until Ronnie decides;
    - Caddy's container has the same `DOMAIN` as the stack's `.env` (`docker exec caddy
      printenv DOMAIN` compared, printing only "same" or "differs"), since routes read
      it from Caddy's environment;
    - the appdata and library disks' mount options (`findmnt -T <APPDATA>` and
      `findmnt -T <DATA_ROOT>`), and whether they hold `nosuid` and `nodev`, told to
      Ronnie (the desktops' server-disk risk);
    - which image store Docker runs (`docker info --format '{{json .DriverStatus}}'`: a
      `driver-type` of `io.containerd.snapshotter.v1` is the containerd store), told to
      Ronnie: the update check's removals differ there (container updates' rule 1).

    A failed rule-9 pre-check doesn't stop the deploy, because the check refuses that
    entry on its own. It goes into container updates 1.2's task. A failed `git log` or
    `DOMAIN` check stops it. A failed Docker or free-space check holds the desktop
    installs. The mount
    options are for Ronnie to know, not a gate. (Rule 9's other conditions, links, one
    document and 1 MiB, the engine checks itself.)
  - **The deploy, by the runbook:**
    - Back up first: the programs to `.bak-dd32`, and their sha256s, the source and
      `install.sh` to `/root/dd32-backup`; Lumi's live source to
      `/root/dd32-backup/lumi-src.before`, `.before` copies of its `lumi.yaml`,
      `compose.yaml`, `.env` and `install.sh` (as Lumi's README does for its own deploys;
      `.env` counted, never printed), and its running image tagged `lumi:before-dd32`. The
      rollback runs from these. The runbook follows that README's note on removing the
      previous Lumi deploy's backups (`lumi:before-d27`, `/root/d27-backup`) at this one.
    - Then `deploy/install.sh`, then Lumi from master by Lumi's `deploy/install.sh` (the
      bot and mcp-store together, as 2.1 says). The runbook lists every Lumi PR merged
      since Lumi's last deploy, since they ship too, and carries any deploy step their
      README changes name.
    - Then `aurora-store updates check` once by hand. Its list goes into container
      updates 1.2's task: the first real-Docker answers (the settings hash against the
      containers' labels, profiles, the registry).
    - From now on the nightly check downloads each newer image under the Store's own tag,
      and with no update step until container updates' own deploy, each outdated entry
      keeps one candidate image on Docker's disk, a desktop's 1 to 5 GB, refreshed as
      LinuxServer rebuilds it. The runbook checks Docker's free space the morning after
      the first nightly check with Firefox and Chrome kept, and names how to remove a
      candidate by name if space runs short.
  - **Acceptance, for Firefox and then Chrome** (Chromium's sandbox behaves differently),
    each installed from a Lumi draft on the Store page:
    - `docker inspect <app>` shows a 1073741824-byte `ShmSize`.
    - `https://<app>.<domain>` opens behind Tinyauth from a fresh private window (the
      login round trip), and a YouTube video plays.
    - File upload and download work, and the clipboard both ways.
    - A count (never a list of names) of the files under the browser's profile in
      `APPDATA/<app>` that the group or others may read. If there are any, the risk line
      on `/config` gains "and other logins on the server may read them", by a follow-up
      change.
    - `curl` from the server, through Caddy: a GET and a websocket upgrade with another
      subdomain's `Origin` get 403. The app's own origin and no origin get Tinyauth's
      answer. Each answer carries `X-Frame-Options: SAMEORIGIN` (or the app's own).
    - Ronnie then keeps each or undoes it.
  - **After it:**
    - CLAUDE.md's `server/` paragraph records the deploy, the new backup, and that
      container updates 1.1 is live with its nightly check, and the workflow section's
      "no deploy of the Store's programs until desktop drafts 3.2" line goes.
    - The runbook lists the drafts installed before this deploy (`aurora-store drafts`,
      the installed ones), which keep their old route without the origin check. Reinstalling
      each is Ronnie's call; CLAUDE.md names the ones he keeps as they are.
    - `.bak-s34l` and `/root/s34l-backup` are removed once Firefox is accepted, and
      CLAUDE.md says so.
- Verification command: the runbook's named checks, then each install's own checks.
- Files likely touched: `CLAUDE.md` (after the deploy).
- Test seams: the live server.
- Blocked by: 3.1 merged (and so 2.1 and 1.2).

## Decision log

| Decision | Chosen option | Why |
| --- | --- | --- |
| Which apps | Every desktop app the Store's other rules allow: 83 new on the Nov 17 list (Ronnie, Dec 5) | Each still goes through a draft and his review |
| What makes a desktop | A required HTTP/HTTPS port pair of LinuxServer's desktops: 3000/3001, or 8080/8181 (implementer's choice) | It's what the Selkies apps share; shared memory alone also matches Pelorus, which is HTTPS-only |
| Optional shared memory on a desktop | Taken (implementer's choice) | LinuxServer recommends it for every desktop image, and says it may prevent crashes |
| Shared memory cap | 2 GB (Ronnie, Dec 5) | Room for an app that asks more than today's 1 GB |
| Hardening | LinuxServer's defaults: no `HARDEN_DESKTOP` (Ronnie, Dec 5) | His call, with the root terminal, file transfers and the profile spelled out in every desktop review |
| Stack network for desktops | Allowed, with its own risk line (Ronnie, Dec 5) | His call; the choice is off unless he turns it on |
| The websocket hole from other pages of the domain | Caddy refuses another `Origin` on every draft's route (implementer's choice) | Closes it whatever the proposer says, needs no change to an app's settings, and a real-Caddy test pins it. LinuxServer's own guard (`SELKIES_ALLOWED_ORIGINS`, a comma-separated list) would be a second setting the engine gives drafts beyond PUID, PGID, TZ and UMASK, so it isn't set |
| When | Right after #42 merges, before container updates 1.2 (Ronnie, Dec 5) | — |
| Which port | The HTTP one (3000 or 8080) behind Caddy's HTTPS (implementer's choice) | LinuxServer says it's for a TLS-terminating proxy; the HTTPS one's self-signed certificate would need Caddy to skip verification |
| Lower bound | 64 MiB (implementer's choice) | Docker's default; less would shrink it |
| Container updates 1.1 on the server early | Ships with 3.2's deploy, after its pre-checks (Ronnie, Dec 5) | It changes no container, and its first live run answers 1.2's real-Docker questions; its cost is disk for candidate images until container updates' deploy (3.2 says so) |
| Origin check strictness | Refuse another real origin always, and `null` except on a POST the browser doesn't mark `same-site` or `cross-site` (Ronnie, Dec 5, twice) | Closes the websocket hole (`null` included), refuses forged form posts from other pages of the domain, and keeps the form logins of `no-referrer` pages, ZNC's among them, working |
| Root's files on the server's disk | A risk line, and 3.2 reports the appdata disk's `nosuid,nodev` (Ronnie, Dec 5) | No container option is added; he sees whether the disk already blocks them |
| How CI gets Caddy (1.2) | Built from its module at the server's version (`go install …@v2.11.9`; Ronnie confirmed the server runs 2.11.9, Dec 6), every module checked against the Go checksum database and Caddy's module hash pinned in the step (Ronnie, Dec 6) | The release tarball pinned by sha256 couldn't be fetched to hash in the implementer's workspace; the module route needs no download there and its hash is checked by Go's own database. It's built with CI's Go, so the tests hold for Caddy's own code, not the release's Go beneath it |
| A frame rule on drafts' routes (3.1) | `header ?X-Frame-Options SAMEORIGIN` in every draft's route (Ronnie, Dec 6) | The origin check can't see a frame (no `Origin`), and another page of the domain could frame a desktop and trick a click; `?` keeps an app's own rule |

## Not yet specified

- Whether Selkies' page and its websocket work behind Caddy and Tinyauth is checked live at
  3.2.
  - The install's own checks don't touch the websocket. They ask `/` on 127.0.0.1 and the
    Tinyauth redirect, and a draft's front-page check takes 2xx, 3xx, 401 and 403.
  - So a websocket failure shows only at 3.2's acceptance, as a page that loads and never
    connects. The app is then undone, and the fix is a plan change.
  - 1.2's real-Caddy test shows an HTTP/1.1 websocket upgrade passing `forward_auth` to
    a fake app. What only the acceptance shows is the real Tinyauth, Selkies itself, and
    a browser that opens the websocket over HTTP/3. Caddy 2.11.9 offers websockets there
    (quic-go v0.63.0's server advertises extended CONNECT, and Caddy's `reverse_proxy`
    turns one into an HTTP/1.1 upgrade; over HTTP/2, Go's server offers it only with
    `GODEBUG=http2xconnect=1`), read from the sources at review (Dec 6). The check sees
    such a handshake as a CONNECT and refuses it with another origin or `null`; whether
    the conversion also turns `forward_auth`'s request to Tinyauth into an upgrade is
    untested.
- Whether Selkies' download path serves a saved HTML file inline (a link to it would run
  script as the desktop's own origin), and whether its page checks where a `postMessage`
  comes from, are unknown. Both need Ronnie's Tinyauth session and are left as known
  gaps.
- LinuxServer's configuration guide says uploads land in the desktop's `~/Desktop`, which
  its file browser also serves, and that the page reads a URL fragment for sharing roles
  when no master token is set. Both bear on the two items above and are checked by hand
  at 3.2 (a saved HTML file opened from the file browser; a link with a fragment).
- Beyond that, whether Selkies' page acts on query or fragment parameters is unknown. A link into a
  desktop carries no `Origin`, so the origin check doesn't cover a link from another page;
  it still needs Ronnie's Tinyauth session.
- A desktop's `/config` grows without bound on APPDATA's disk, images are 1 to 5 GB, an
  install checks no free space, and with no GPU Selkies encodes its video on the CPU. All
  are left to Ronnie's eye on the dashboard. The effect on container updates' own update
  step (copies over 2 GiB are refused) is recorded in that plan; the check's download cost
  starts with 3.2's deploy (above).

## Always / Never

- **Always:**
  - a draft carries only its fields, and the engine checks every value;
  - Lumi's builder keeps to the engine's rules, so a draft it builds is one the engine
    takes;
  - every draft's route refuses a request that carries another origin (a `null` POST the
    browser doesn't mark as from another site aside), before Tinyauth;
  - a desktop's review says it has no login of its own, gives a root terminal, keeps a
    profile, reaches the home network, and can leave root's files on the server's disk;
  - no deploy of the Store's programs from #42's merge until 3.2 (CLAUDE.md says so from
    this plan's PR on): before 3.2, a deploy would ship the update check without 3.2's
    rule-9 pre-checks, and from 1.1 on it would take desktop drafts without their route's
    origin check. If this plan stalls, lifting that line is Ronnie's call, by a reviewed
    change to CLAUDE.md.
- **Never:**
  - a draft that carries another container option (devices, capabilities, security
    options, sysctls, privileged mode, host networking);
  - shared memory over 2 GB, or on a draft that isn't a desktop (a hand-written catalog
    entry may carry it, under the same bounds);
  - a second published port.

## Progress

| Step | Status |
| --- | --- |
| 1.1 desktop and shared-memory fields | merged (#44) |
| 1.2 the origin check and a desktop's review | merged (#45) |
| 2.1 Lumi's fit | merged (lumi #78) |
| 3.1 the fixture, the frame rule and the runbook | merged (#46) |
| 3.2 deploy, Firefox and Chrome | deployed Dec 6; Firefox run twice and undone; Chrome run and undone Dec 7 |

## Execution record

Done Dec 7, 2026. The plan's PR (#43) merged as its approval after seven reviews.

**What shipped**
- 1.1 (#44): a draft's `desktop` and `shm_mib` fields, written as compose's `shm_size`.
- 1.2 (#45): every draft's route refuses other origins before Tinyauth, and a desktop's
  review.
- 2.1 (lumi #78): Lumi's fit takes a desktop's shared memory and its HTTP/HTTPS port pair.
- 3.1 (#46): the fixture of Lumi's desktop drafts, the frame rule (`X-Frame-Options:
  SAMEORIGIN` on every answer without one of its own) and the deploy runbook.
- 3.2: deployed Dec 6 by `docs/desktop-drafts-deploy.md`, from `main` at #46's merge
  (235fa19, source tarball fingerprint `a0c7154a65111466`) and Lumi at #78's merge
  (3c0e4bc, `0e676153d95d85a7`). It took container updates 1.1 live too; its nightly check
  first ran on its own on Dec 7 at 03:17 Indianapolis (08:17 UTC).

**Verification (the runbook's checks, on the server)**
- Pre-checks (Dec 6). Step 0's `git log` gate, in a checkout at 235fa19, printed 0: no
  container updates 1.2 commit on `main`. Rule 9 (step 0.2) passed: every folder it names, the project folders
  (`/opt/mediastack`, `seerr/`, `tinyauth/`, `monitoring/`) and those above them, is
  root's `drwxr-xr-x`; every compose file root's `-rw-r--r--`; the `.env` files there
  `-rw-r-----` (Seerr, Tinyauth and monitoring have none); no `include`, `extends` or
  `label_file`; and no env file named but `.env` and `wg-easy-init.env`, which is gone and
  marked `required: false`. Step 0.3: 1630 GiB free on Docker's disk; Docker 29.10.1 (its
  verdict ok); firewall backend iptables, with Docker's firewall rules on; the containerd
  image store; Caddy v2.11.9; the deploy went on past the `DOMAIN` check. These, and step
  6's hand-run check (17 entries read, nine to update, none `not root's`, `settings
  changed` or `unreadable`), are on container updates 1.2's ClickUp task. Step 0.3's five
  setting counts (`allow-direct-routing` or `"iptables": false` in three places,
  `DOCKER_INSECURE_NO_IPTABLES_RAW`, a bridge's `trusted_host_interfaces`) weren't kept
  line by line, nor were the disks' mount options: both were read again on Dec 7 (next).
- Read again on Dec 7, before and after Chrome's run. At 21:04 UTC: step 0.3's
  five counts each 0, so none of the four settings they look for is set
  (`allow-direct-routing` or `"iptables": false` in `daemon.json`, dockerd's arguments or
  its unit; `DOCKER_INSECURE_NO_IPTABLES_RAW`; a bridge's `trusted_host_interfaces`), and
  neither the appdata disk (`/`, which holds `/srv/appdata`) nor the library disk
  (`/data`) was mounted `nosuid` or `nodev`. At 21:15: `/srv` and `/srv/appdata` are
  root's `755`, Firefox's folder `media`'s `755` (Chrome's, made at its run, is too), and
  appdata held no setuid, setgid or device file. At 23:22, after Chrome's run: still no
  such file; `media` has no member but itself (by supplementary or primary group); the
  accounts with a shell are root and `postgres` (uid 102).
- So a setuid-root program or device file a container's root left in its folder would
  have worked on the server for any non-root process there (PostgreSQL's among them),
  after a second break-in: a desktop's (it gives root inside), and already, with no desktop
  installed, containers that run as root with folders in appdata, such as Caddy, wg-easy
  and Dozzle (the monitoring apps and Tinyauth keep folders there too). Ronnie had `/data`
  and `/srv/appdata` mounted `nosuid,nodev` (Dec 7, about 23:38 UTC): `/data`'s fstab
  line went from `defaults` to `defaults,nosuid,nodev` and was remounted in place, and
  `/srv/appdata` became a bind mount of itself, never `/` itself (which would switch off
  sudo and su), by this fstab line:
  ```
  /srv/appdata /srv/appdata none bind,nosuid,nodev,nofail,x-systemd.before=docker.service 0 0
  ```
  `findmnt --verify` was clean (but for the swap file's usual warning) and the old fstab
  is kept as `/root/fstab.before-nosuid`. All 33 running containers were restarted (about
  23:42), since a running one keeps the mounts it started with. Then `findmnt` showed
  `nosuid,nodev` on both, `srv-appdata.mount` was active, none of the 33 had an appdata or
  `/data` mount without both (a check over each container's `/proc/<pid>/mountinfo`,
  which had listed 21 of them before the restart), and none was left stopped. A reboot
  hasn't tested the bind yet: with `nofail`, one that fails at boot lets Docker start
  without it rather than hold the server. `docs/nosuid-mounts.md` is the runbook for
  these mounts from now on: the check (to run after the next reboot), what to do when it
  shows anything else, and the undo.
- Firefox from Lumi's draft, run twice: Lumi proposed it twice, and the Store installed it
  at 02:57 and 03:09 UTC on Dec 7 (Dec 6 in Indianapolis) and undid each from the Store
  page (03:02, 03:27), on purpose (Ronnie, Dec 7). Which run the checks below came from
  isn't recorded. `ShmSize` 1073741824. Through the real Caddy and Tinyauth,
  another subdomain's origin got 403 (plain and websocket) before Tinyauth, and no origin
  and the app's own got Tinyauth's 401. Every answer carried `SAMEORIGIN`, Tinyauth's 401
  included.
- Firefox's desktop opened behind Tinyauth. Video played, uploads, downloads and the
  clipboard worked, so Selkies' page and websocket work behind Caddy and Tinyauth (the
  first "Not yet specified" item).
- The saved-HTML question: a page saved into `~/Desktop` and opened from the side panel's
  file browser downloads rather than showing as a page. A direct link to such a file
  wasn't tried, and the file browser may ask for a download in a way a link doesn't (a
  `download` attribute, a script), so the download path's own answer is still open
  (below). Inside the desktop's own Firefox it's a `file://` address, which is harmless.
- The sharing question: the side panel's "View only" link only lets you watch.
  LinuxServer's docs add that the "Player 2–4" links take gamepad input only, and that
  the links are the page's address plus a fragment, which Tinyauth guards like the page.
- The profile is at `.config/mozilla` (current Firefox follows XDG), not the runbook's
  `.mozilla`; the runbook is fixed. 435 of its files are group- or other-readable by their
  own modes, in `700` folders owned by `media`
  (see the deviations for the risk line).
- Chrome from Lumi's draft, on Dec 7 (installed from the Store page at 21:22 UTC, undone
  there at 21:36): `ShmSize` 1073741824, and the same six curl answers as Firefox's, each with
  `SAMEORIGIN`. Logged in, the desktop page answered `X-Frame-Options: SAMEORIGIN` and no
  `Content-Security-Policy` (DevTools, the page's own response headers: the app's rule, or
  the route's when the app sends none), so another subdomain can't frame it. Video
  played, uploads, downloads and the clipboard worked both ways, a saved HTML file opened
  from the side panel's file browser downloaded, and the sharing link only lets you
  watch. 124 of its profile's files (`.config/google-chrome`) are group- or other-readable
  by their own modes, in a `700` folder owned by `media` (the app's folder and its
  `.config` are `755`).
- No draft was installed before the deploy, so none keeps its old route (the Store's
  activity, read Dec 7: FreshRSS, nginx and Tautulli, the drafts installed before it, were
  each removed by Dec 5).
- #38's copies (`.bak-s34l`, `/root/s34l-backup`) were removed on Dec 7, once Firefox was
  accepted, as planned; Lumi's 2.7 copies (`lumi:before-d27`, `/root/d27-backup`) were
  already gone then (the removal block found neither). Lumi's Dec 5 deploy (lumi #75 to
  #77) kept its running image as `lumi:before-dec5`, with no `/root/*-backup` folder; Ronnie
  removed it on Dec 7, two deploys back. This deploy's copies stay, each
  half until its own next deploy: the programs' (`*.bak-dd32`, and in `/root/dd32-backup`
  the sha256s, `src.before` and `install.sh.before`) until the next deploy of the Store's
  programs, and Lumi's (`lumi:before-dd32`, and `/root/dd32-backup/lumi-*`: its source,
  `install.sh`, `lumi.yaml`, `compose.yaml` and `.env`) until the next deploy of Lumi.
  (Dec 10: both halves and the folder were removed, after container updates' Phase 1
  deploy had updated Bazarr and Prowlarr and run its first nightly check. Lumi's deploy or
  deploys after #78 (it was at #81) hadn't taken Lumi's half: it was still there then. This
  deploy's rollback can't run now.)
- The deploy needed no second try, so four of the five lows from #46's last runbook
  review (each about a second try) close, on the 3.2 ClickUp task. The fifth stayed open
  until Dec 10 (below): this deploy's copies of `install.sh` (`install.sh.before`,
  `lumi-install.sh.before`), which a rollback puts back, were taken with a plain `cp -p`
  and never compared.
- The morning after (Dec 7, with no desktop installed): the check read `asked by the
  schedule` at 08:17 UTC, with
  1623.4 GiB free and nine candidates (radarr, speedtest-tracker, dozzle, sonarr, sabnzbd,
  prowlarr, bazarr, homepage, plex), 102 to 652 MB each by Docker's listed sizes (3.4 GB
  added up; layers they share take disk once).

**Deviations from the plan and its runbook**
- The profile count was above 0 (435 files), which the plan's acceptance said adds "and
  other logins on the server may read them" to the `/config` risk line. Those files sit
  in `700` folders owned by `media`, so no other login can reach them, and the line stays
  as it is (Ronnie, Dec 7), for Chrome's 124 too: the runbook now adds the line only when
  some counted file has every folder on its path open to the group or others.
- Chrome wasn't run during the deploy, though the 3.2 ClickUp task's Dec 6 notes and this
  PR's first draft of the record said it had been (installed from Lumi's draft, used and
  undone): the Store's journal and activity show no
  Chrome op before Dec 7 21:22 UTC, and no draft named Chrome before then; that evening's
  second install was Firefox again. Its run (step 8) was on Dec 7, above.
- Step 9 ran with no desktop installed (Firefox undone, Chrome not yet run), not with
  Firefox and Chrome kept.
- The Dec 7 restart of all 33 containers ran without a check that no Store op was
  unfinished, and with the Store running (the runbook for these mounts,
  `docs/nosuid-mounts.md`, now does both). The last Activity read before it (22:06 UTC)
  ended with Chrome's undo at 21:36; whether an op ran between then and the restart
  isn't recorded.
- The runbook's step 7.5 had the wrong profile path (`.mozilla`): its check found
  nothing, and the count the plan asks for was taken by hand at `.config/mozilla`.
- The disks' mount options (step 0.3's last lines; the decision log's row says 3.2
  reports the appdata disk's `nosuid,nodev`) weren't kept, nor were step 0.3's five
  setting counts line by line, so nothing shows the three settings which would open
  loopback-published ports to the network (`allow-direct-routing`,
  `DOCKER_INSECURE_NO_IPTABLES_RAW`, a bridge's `trusted_host_interfaces`) read 0 when the
  Firefox installs went ahead, which the runbook allowed only with all five at 0. Read
  again on Dec 7, before Chrome's run, all five were 0 (above).
- The runbook's DevTools look (step 7.4) at the desktop page's own frame header wasn't
  done for Firefox; Chrome's run did it (above). Both serve LinuxServer's Selkies page,
  so Firefox's is taken to answer the same; that wasn't checked.

**Left open** (in ClickUp, "Desktop drafts: follow-ups after the 3.2 deploy")
- A direct link to a saved HTML file: the download path's own `Content-Type` and
  `Content-Disposition` (a link from another page carries no `Origin`).
- Whether a websocket over HTTP/3 (Caddy turns its extended CONNECT into an HTTP/1.1
  upgrade) passes through `forward_auth` and the origin check as one over HTTP/1.1 does
  (the "Not yet specified" question). The desktops worked in the browser, but the runs
  didn't record which protocol their websocket used.
- Whether Selkies' page checks where a `postMessage` comes from, and whether it acts on
  query or fragment parameters beyond the sharing roles. Both stay known gaps, behind
  Tinyauth.
- After the next reboot: the check in `docs/nosuid-mounts.md`.
- This deploy's copies of `install.sh` (`install.sh.before` in `/root/dd32-backup`,
  and `lumi-install.sh.before`) were taken with a plain `cp -p` and never compared with
  what they copied: compare them before a rollback leans on them. (Closed Dec 10: the
  copies were removed with the rest.)
- The two desktops' folders (`/srv/appdata/firefox` and `/srv/appdata/chrome`, with
  their browser profiles and the test sessions' cookies) stay after the undos, as the
  Store never deletes app data, and a later install of either draft reuses them; whether
  their images also stay in Docker's store wasn't checked. Removing them is Ronnie's
  call.
- Step 9's free space with a desktop kept: it ran with none installed, so the first
  desktop kept gets the morning-after look again (a desktop's candidate is 1 to 5 GB).
- Lumi's README still carries the d27 rollback, which can't run now. Its next deploy
  removes exactly `lumi:before-dd32` and `/root/dd32-backup/lumi-*`, never the whole
  folder, whose other half (`programs.sha256`, `src.before`, `install.sh.before`) is the
  Store programs' rollback. (Not so: Lumi's deploy or deploys after #78 left them. They were
  removed Dec 10 with the programs' half, by container updates' Phase 1 runbook's
  "Afterwards" block.)
- A desktop's `/config` growth, image sizes and CPU video encoding: left to Ronnie's eye
  on the dashboard.
