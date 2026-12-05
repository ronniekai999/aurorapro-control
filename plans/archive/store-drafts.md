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
   (the library and downloads, the arrs). A project LinuxServer doesn't package can be named, labelled as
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
- reach past the app's own settings folder (new, or one an earlier draft install of that app made) and the
  library and downloads, which stay read-only unless Ronnie turns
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
- The container paths it mounts: those LinuxServer lists as required, plus the optional ones the engine
  would accept (Lidarr's `/music` and `/downloads`, say): in the table, not `/data` outside the library
  categories (Kavita's stays left out), and neither inside nor holding one already mounted.
  mcp-store adds `/config` when an image lists none. Like every library folder, they are read-only unless
  Ronnie turns writes on (Nov 30, so the library apps' drafts can reach the library).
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
- **The text is plain.** It must hold at least one letter or digit, and every character must be printable
  (`unicode.IsPrint`), on one line. It refuses:
  - double quotes, backslashes, `$`, backticks and braces;
  - variation selectors and the other default-ignorable characters;
  - the braille blank, enclosing marks, and more than two marks in a row.

  Homepage replaces `{{HOMEPAGE_VAR_*}}` in labels with its own settings, the stack's API keys among them, so
  `App.Check` also refuses `{{` in any entry's name or summary.
- **Volumes** come only from a fixed table:
  - `/config` is the app's own folder, and a draft must mount it.
  - `/tv`, `/movies`, `/music`, `/books`, `/data/tvshows`, `/data/movies` and the like are the library
    (`DATA_ROOT/media`).
  - `/downloads` and `/data` are downloads and library together (`DATA_ROOT`, as the stack's arrs see it).
  - All but `/config` are read-only unless Ronnie turns writes on, and no target may sit inside another.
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
- has a required `caps`, `devices`, `custom` (`shm_size`, 90 images), `security_opt` or `mac_address` entry,
  or any `hostname` entry, required or not (openssh-server's is optional; it serves SSH, not a web page);
- has a required volume written with a mode (`/audiobooks:ro`): it is a path the table lacks, so the draft
  is refused rather than the mode stripped;
- has a name the engine's catalog answer lists as taken.

Of LinuxServer's 202 images, 36 pass both sets of rules (Nov 17 list, with `/config` added where none is
listed). Among them are Jellyfin, Lidarr, Tautulli, Ombi, Kavita, Calibre-Web, Jackett, NZBGet and FreshRSS.
Sonarr, Radarr, Prowlarr and SABnzbd would pass too, but are refused as the stack's own.

A few of the 36 serve no web page on their one port: faster-whisper (Wyoming), ngircd (IRC) and
hishtory-server (an API). Their front-page check fails and the install is put back. mcp-store says "may have
no web page" when the port's description doesn't hold "web", "http" or "interface" (any case). That is a
hint, not a refusal: the descriptions miss real web UIs (Grocy, SickGear, ZNC).

The first category the group table knows sets the default group.

## Phases

Steps 1.1 to 1.7 have no deploy of their own. Step 1.8 deploys merged `main`, and 1.8a (added at 1.8's deploy)
deploys its fix the same way.

### Phase 1: the Store takes drafts (aurorapro-control)

Verified when, at step 1.8 on the server:
- a draft proposed with `aurora-store propose <file>` (root) shows on the Store page;
- it installs through the usual op and undoes cleanly;
- the proposer's socket answers only its four routes, and only the proposer's uid (root has the main socket);
- the existing socket, the page's existing routes and every hand-made app behave as before.

#### Step 1.1: the draft type and its rules (Size: S)
- Acceptance criteria:
  - `catalog.Draft`, `DecodeDraft`, `CheckDraft` and `Draft.App(hostPort, Choices)`, as "The draft" says.
    Also `Health.FrontPage`, and a draft's `Defaults()` adds no Kuma check.
  - Table tests for every engine refusal. The built App is pinned whole, for a settings-only draft and for
    a library draft under both choices, with field counts for `App`, `Health` and `Volume`.
    Mutation-checked: deleting each rule fails a test.
  - The 36 drafts that LinuxServer's Nov 17 list gives (`store/catalog/testdata/linuxserver-drafts.json`)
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
    - when it was proposed, and by whom (the proposer's socket, or root at the command line);
    - once discarded, by whom.

    "Expired" is worked out when the file is read: a waiting draft (no install op running or done, not
    discarded) proposed more than 7 days ago.
    An expired draft isn't live: it counts for neither the live-draft refusal nor the cap.

    The engine assigns draft ids and never reuses them. The draft itself never changes once proposed; only
    a discard mark is added beside it.
  - **Proposing.** Propose refuses:
    - an App ID that already has a live draft: waiting (not expired), installing or installed;
    - an 11th waiting draft (expired ones don't count).

    Refusals carry a reason code (`draft_live`, `drafts_full`, `draft_invalid`), not just words. Proposing
    runs no docker or caddy.
  - **Locking.** One drafts mutex covers propose's checks and discard. Discard also takes the op lock with
    TryLock, as `Abandon` does, so a discard can't land inside an install. (As built in 1.4, the install
    needs no drafts mutex: it holds the op lock from its review to its op, only Discard changes a draft's
    file, and a propose can't pass the live-draft check while a draft is waiting or installing.)
  - **The lookup.** One lookup by App ID replaces `catalog.Get` at engine.go 165, journal.go 378, remove.go
    39, review.go 308, tilekey.go 27 and api.go 265, 338, 451 and 479.
    - Here it returns the catalog App, or else a waiting Draft, with the catalog always winning. 1.3 extends
      it to installed drafts.
    - `catalog.Apps` stays where it means the hand-made catalog: api.go 286 (`/v1/catalog`, which stays
      hand-made only) and main.go 140, 190 and 317.
    - The command line's `catalog.Get` (main.go 293) stays too. Review and install of a draft are the
      page's (D2), so `aurora-store review` or `install` of a draft say to use the Store page. `stack review`
      of a waiting draft stops earlier, at stack's own "isn't a Store app" (`store_has` reads `list`, which
      shows only installed drafts, from 1.4); `server/stack` is unchanged.
    - The page process keeps its own `catalog.Get` (`flow.go`), since drafts have no first login.
  - **Commands.** Root-only `aurora-store propose <file>`, `drafts` and `discard <draft id>`. Discard
    refuses a draft that is installing or installed. No listing shows who discarded a draft.
    - The command line's `-no-kuma` only ever turns Kuma off. It never turns it on over an app's default.
  - **CLAUDE.md and comments.**
    - CLAUDE.md's "the engine writes only" gains `drafts/`.
    - Its "the socket also answers recover and abandon, to root only" gains propose, drafts and discard
      (root only until 1.6 opens the drafts list to the page).
    - The comments that say nothing reaching the engine adds an app (`catalog.go`, `api.go`, `render.go`)
      and engine.go's package comment are reworded.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/{drafts,engine,journal,remove,review,tilekey}.go`, `store/api/api.go`, `store/catalog/catalog.go`, `store/render/render.go`, `cmd/aurora-store/main.go`, `CLAUDE.md`
- Test seams:
  - the engine's tests with a temporary state folder;
  - restart persistence (a new engine reads the drafts back);
  - a draft with duplicate keys, mixed-case keys, and a key Go folds (`ſummary`), stored re-encoded;
  - an 11th draft and a second live draft for one ID, both refused;
  - the command line refusing to review a draft.
- Blocked by: 1.1

#### Step 1.3: a draft's review (Size: M)
- Acceptance criteria:
  - **The record and the lookup.** `Record` (journal.go) and `Op` gain a draft's id, its host port and its
    choices. A draft's install op also records "made the settings folder" (1.4 writes them). The lookup
    then also returns an installed draft with its record's port and choices, so callers build the App with
    `Draft.App`. Undo's sites (remove.go 39 and api.go 338 and 479) accept a record that names a draft id
    even when the draft's file is gone.
  - **The proposer's words.** `App` gains a field for the proposer's words (summary, version, build date,
    left-out items), kept out of `Notes`, so the review can set them apart. `Draft.App` takes the recorded
    proposer, so the note and the label say "Suggested by Lumi" or "Proposed from the command line" as 1.2
    recorded it.
  - **What the review refuses.** It re-runs `CheckDraft`, since `Taken` can grow. It refuses a draft that
    isn't waiting, and a Kuma check for a `FrontPage` app whatever the request says. It refuses a draft
    whose ID:
    - has a settings folder (`APPDATA/<id>`), unless the journal shows a draft install of the same App ID
      made it. That folder is the Store's own, made for that ID, so a draft undone and proposed again can be
      installed again;
    - is a compose project already: a container, running or stopped, labelled
      `com.docker.compose.project=<id>` (`docker ps -a`);
    - has a network `<id>_default`.
  - **Port and hash.** The review picks the lowest free host port in 9100–9199. It avoids every app's port,
    installed drafts' included (from their records). It also reads the ports every container is set to
    publish, running or stopped (`docker inspect`), whether or not the userland proxy is off. The review
    hash covers the draft id, the port and the choices.
  - **CLAUDE.md.** "The Store page can ask the engine only to review, install or remove (undo) a catalog
    app…" gains drafts, with the draft id and the two choices, since review is a page route.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/{review,journal}.go`, `store/catalog/{catalog,draft}.go`, `store/api/api.go`, `CLAUDE.md`
- Test seams: the engine's review tests against the fake Docker:
  - a busy port and an installed draft's port;
  - a foreign settings folder, and an earlier draft install's folder kept for the same ID;
  - a foreign compose project (with a stopped container) and a foreign network;
  - a discarded draft;
  - a Kuma request.
- Blocked by: 1.2

#### Step 1.4: installing and undoing a draft (Size: M)
- Acceptance criteria:
  - **Install.** It re-runs `CheckDraft` and refuses a draft that isn't waiting. It writes 1.3's fields
    into the op and the record, plus the pulled image's digest (held to `sha256:<hex>`) and its
    `org.opencontainers.image.version` label (held to the draft version's rule; a label that fails it is
    recorded as absent, not a failed install). The front-page check
    (D9) passes on 2xx, 3xx, 401 and 403. Hand-made apps keep exact-200.
  - **State.** A draft's installing, installed and undone states are read from the journal's ops that name
    it, never written separately, so a crash leaves nothing to reconcile.
    - A failed or abandoned install leaves the draft waiting, so it can be tried again until it expires.
    - Recover handles a draft's op as any other.
    - Undo works from the record alone (draft id, port, choices), even once the draft file is gone.
  - **Command line and tile.** `aurora-store list` adds installed drafts to its own output, so `stack list`
    and `stack undo` reach them. `/v1/catalog` and the tile's catalog count stay hand-made only, while the
    tile's installed count includes drafts. `aurora-store install` refuses a draft (D2); undo works.
  - **Where it's called from.** The engine's `InstallDraft` takes the page's caller only (D2); the API's
    install route keeps refusing a draft until 1.7 wires the page to it. The install picks the port again,
    so a lower one freed since the review changes the hash, and the page asks for a new review.
- Verification command: `go vet ./... && go test -count=1 ./...` and `bash tests/stack-store.sh` (as CI runs it)
- Files likely touched: `store/engine/{engine,install,remove,journal}.go`, `store/system/system.go`, `store/page/summary.go`, `cmd/aurora-store/main.go`, `tests/stack-store.sh`
- Test seams:
  - an engine install and undo of a draft against the fake Docker;
  - the probe's status table: 200, 302, 401 and 403 pass; 400, 404 and 500 fail;
  - a crash between steps, recovered;
  - a failed install retried;
  - a discard racing an install;
  - undo with the draft file removed.
- Blocked by: 1.3

#### Step 1.5: the proposer's socket (Size: M)
- Acceptance criteria:
  - **The socket.** `/run/aurora-store-propose/propose.sock`, root and group `aurora-store-propose`, mode
    0660.
    - It answers four routes only: catalog (here it also lists the taken names and catalog IDs),
      installed, propose and drafts.
    - It has a positive route list, read timeouts and a connection cap.
    - Only the proposer's uid is answered; root has the main socket. As the proposer, every route the main
      socket has, iterated from its own list so later routes are covered too, is refused except those four.
    - Callers with uid 0 or 65532 are refused. The proposer is its own system user and group, both named
      `aurora-store-propose`, which install.sh makes. The engine doesn't open this socket when either is
      missing.
    - The catalog answer here carries IDs and taken names only, none of `CatalogApp`'s login names, hints,
      notes or risks.
  - **The folder.** `/etc/tmpfiles.d/aurora-store-propose.conf` makes it: `d /run/aurora-store-propose 0750
    root aurora-store-propose -`. tmpfiles runs before Docker at boot, so mcp-store's mount never holds a
    stale folder; the engine only remakes the socket inside it. install.sh runs `systemd-tmpfiles --create`
    on the entry before it restarts the engine. The unit's ordering is unchanged: it needs
    Docker for recovery, so `Before=docker.service` would be a cycle.
  - **CLAUDE.md.** The invariants name the second socket, the proposer's uid and the propose folder;
    "the engine writes only … and its socket in /run/aurora-store/" gains `/run/aurora-store-propose/`. The
    Workflow bullet on what install.sh installs gains the user and the tmpfiles entry.
- Verification command: `go vet ./... && go test -count=1 ./...` and `bash -n deploy/install.sh`. CI also runs
  install.sh's user block, cut out between markers as `store/page/install_test.go` does for `read_settings`,
  against fake `useradd`, `groupadd` and `getent` on PATH, and checks the tmpfiles line's content.
- Files likely touched: `store/api/{api,propose}.go`, `cmd/aurora-store/main.go`, `deploy/{install.sh,aurora-store-propose.conf}`, `store/page/install_test.go`, `CLAUDE.md`
- Test seams: the api tests' peer-uid fake; install.sh's blocks between markers.
- Blocked by: 1.2

#### Step 1.6: drafts listed and reviewed on the Store page (Size: M)
- Acceptance criteria:
  - **The section.** A "Drafts" section lists waiting drafts, each marked with who proposed it
    (Lumi, or the command line: 1.2 records which in the draft's file). Each opens the usual review, with
    the proposer's words set apart and labelled with who proposed it (1.3's field), along with:
    - LinuxServer's version and date;
    - that the install pulls whatever `:latest` is then;
    - what was left out;
    - two switches, both off by default: library writes and the stack network.
  - **Text.** Long or odd text is clipped and wrapped on the page, so no line paints over another. The
    Uptime Kuma box is hidden for drafts, since 1.3 refuses Kuma for them.
  - **Routes.**
    - The drafts list is marked for the page, and the page's client sends the review a draft id and the
      two choices.
    - In CLAUDE.md, the page route list ("catalog, groups, installed, …") gains drafts, the first invariant's
      "to read status and activity" gains drafts, and drafts leave the root-only sentence.
- Verification command: `go vet ./... && go test -count=1 ./...` (the browser test runs in CI's Chromium)
- Files likely touched: `store/page/{flow,lists,page,client}.go`, `store/page/templates/*`, `store/api/api.go`, `CLAUDE.md`
- Test seams: the page's e2e and browser tests, with a waiting draft in the fake engine.
- Blocked by: 1.4

#### Step 1.7: installing, discarding and undoing drafts on the page (Size: M)
- Acceptance criteria:
  - **Install and Discard.** Install names the draft id with the two switches, and the engine maps it to the
    App ID. Discard is a page route (Ronnie only, `pageMayChange` as install's). The page still sends no
    image, path or compose text.
  - **Tabs.** The Installed and Activity tabs show an installed draft, found by its record's draft id, with
    its page and undo.
  - **CLAUDE.md.**
    - "The Store page can ask the engine only to…", the route list, "with each review, install, remove or
      tile key it passes the signed-in Tinyauth name" and "right before a page install, remove or tile key"
      gain Discard.
    - Discard leaves the root-only sentence.
    - Beside "`aurora-store status <op>` … is the one place it's shown", a line says the discarder's name is
      kept in the draft's file, shown nowhere.
- Verification command: `go vet ./... && go test -count=1 ./...`, with `TestARealBrowsersFormsAreTaken` (CI's
  Chromium) covering the new install and Discard forms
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
    - A throwaway container run as the proposer's uid and gid, with the folder mounted read-only:
      - gets `GET /v1/catalog`;
      - is refused `POST /v1/install`;
      - proposes FreshRSS's draft, which root then discards.
    - A container run as `65532:<the proposer's gid>`, so the folder lets it through and the uid check is
      what refuses it, is refused.
    - All of it holds again after `systemctl restart aurora-store`.
  - **Try.** Propose FreshRSS's draft as root, then review, install and undo it on the Store page. Every
    hand-made app's review is unchanged, and `/v1/catalog` lists the same three.
- Verification command: `docs/store-drafts-deploy.md`, the runbook written in this step (names, modes and
  counts only). This step also brings README.md's "What's here" up to date: drafts, the proposer's socket
  and user, and the propose, drafts and discard commands.
- Blocked by: 1.5, 1.7

#### Step 1.8a: a slow first start is waited for (Size: S)
Added at 1.8's deploy (Dec 2). FreshRSS's draft was put back because it didn't answer in the engine's 3 minutes.
Its first start took 4 minutes on the server, measured outside the Store: LinuxServer's start-up hands every file of
the image's app to its user, which copies each into the container's own layer, on a disk already busy.
- Acceptance criteria:
  - **The wait.** Every app gets up to 10 minutes to answer its health check: a draft's or catalog app's first start,
    the start again without the first admin's password, and the restarts for a tile's key (D18). A healthy app isn't
    held up, since the wait ends at its first answer.
  - **The early stop.** The wait ends at once when the app's container has exited or died, or has restarted three
    times since the wait began, and the op's error says which, with the last check's answer. When Docker can't say
    how the container is, the wait goes on as before.
  - **A stop.** Stopping the engine ends any wait at once and cuts an image's pull short, the op puts itself back,
    and no new op starts, so a stop no longer waits out an app's start (an install with two health waits could
    outlast the unit's 15-minute `TimeoutStopSec`). A step already under way still finishes first.
  - **On the op's page.** The install's log says that a first start can take several minutes, and how long the Store
    waits.
- Verification command: `go vet ./... && go test -count=1 ./...`; on the server, the runbook's 1.8a section installs
  and undoes FreshRSS's draft on the page.
- Files likely touched: `store/engine/{answer,engine,install,tilekey}.go`, `cmd/aurora-store/main.go`,
  `docs/store-drafts-deploy.md`
- Test seams: the engine's fake Docker answers the container's restart count, status and exit code.
- Blocked by: none (1.8's deploy goes on with a faster-starting app meanwhile)

### Phase 2: Lumi finds and proposes (lumi)

Each Lumi PR gets the independent Opus 5.5 review (extra effort) before it ships, as in Phase 1; Lumi has no
CLAUDE.md to carry that rule. Steps 2.1 to 2.6 have no deploy of their own. Step 2.7 deploys merged `master`,
and its runbook lives in Lumi's README ("Store drafts: the deploy"), written at 2.7.

Verified when (2.7): in Ronnie's DMs, asking for an app suggests one with a card, and his press puts a draft on
the Store page. (Planned with "find me an RSS reader" and FreshRSS; on Dec 3 Ronnie chose an app the Store has
never had, so the try asks for Plex stats and gets Tautulli.)

#### Step 2.1: `internal/store`, LinuxServer's list and the fit rules (Size: M)
- Acceptance criteria:
  - **The client and fit rules.** A LinuxServer API client, cached 6 h with at most one fetch at a time,
    plus the fit rules above. Each image is marked whether it can be a draft and, if not, why.
  - **The builder.** It builds the draft JSON by code:
    - the summary is cut at the first sentence, clipped to 200 characters on a word boundary, and stripped
      to the engine's characters;
    - PUID, PGID, TZ and UMASK are stripped;
    - `/config` is added when no volume is listed;
    - volumes are the required ones first, then the optional ones the engine would accept, in LinuxServer's
      order: in the table, not `/data` outside the library categories, neither inside nor holding one
      already mounted;
    - the bind (the image plus a hash of its summary, categories, port, volumes and left-out items) is
      defined here, once: `store.inspect` returns it, and mcp-store's check computes it for the draft it
      would send.

    What reaches the model from `store.search` and `store.inspect` is code-cut text too: name, summary,
    category, version and date, and why an image can't be a draft. Never raw descriptions.
  - **Pure code**, with a shared fixture: functions over LinuxServer's data and the engine's catalog answer.
    A vendored LinuxServer snapshot (`internal/store/testdata/linuxserver.json`, Nov 17) builds the 36
    drafts. The test compares them byte for byte with a copy of aurorapro-control's
    `linuxserver-drafts.json`, which the engine's own test decodes.
    - This step regenerates both copies from its builder, with an aurorapro-control PR for that file.
    - A later refresh of the snapshot does the same.
  - **As built (lumi #68).**
    - The summary: markdown links are reduced to their text; a clipped one ends with "…"; one with no letter or
      digit makes the image no draft.
    - Left-out items: each keeps its kind (`(optional)`, `(optional setting)`) whole, its name clipped to fit
      the engine's 120 characters ("unnamed" when nothing is left). Past 20 items, the 20th says how many more.
    - The fit rules check the engine's names first (Store app, taken, reserved). They also apply the engine's
      own rules early:
      - the name as an app ID;
      - a plain version, build date and categories;
      - required folders that don't nest;
      - `/config` in any folder list.
    - Four refusals fail closed:
      - one required port that is UDP, which can't serve a page;
      - any network mode;
      - any config key, or field of a setting, folder or port, that the Store doesn't know;
      - no `latest` tag, which the Store runs.
    - The client's fetch runs on its own, bounded by 30 s. A caller that gives up doesn't end it, and one that
      can't wait gets the expired list, marked stale. A fetched list of fewer than 100 images counts as a
      failed fetch, so the last list stays and cards don't end as "gone" (2.2: it replaced a rule that
      refused a list half the size of the last, which a run of fetches could step past).
    - `store.inspect`'s JSON carries how many items are left out (all of them, past 20 too), not the items. The
      draft is kept for code (`Inspection.Draft`, outside the JSON): 2.2 puts what 2.5's card needs of it in
      structured content, and keeps a text answer, since Lumi's registry sends the model the structured
      content when there's no text.
    - An image whose entry doesn't say whether it's deprecated is read as deprecated.
    - `Search` takes any of the query's words (runs of letters and digits, at most 16), with filler ("an",
      "for", "me", "you", "something") left out.
      - A word of 3 letters or more matches inside a name (`rss` in freshrss), and any word at the start of a
        word elsewhere (`feed` in "feeds", never `ebook` in "notebook"). A plural of 5 letters or more matches
        its singular too, at the start of a word ("wikis", "libraries").
      - It is weighted by field (name, categories, summary, the rest of the description) and by how rare it is
        across the list (squared), so generic words in names ("server", "manager") don't push out the app meant.
      - Deprecated images come last.
      - For "find me an RSS reader" FreshRSS is the first draft (Thunderbird, which needs more shared memory,
        can come first, refused).
    - A catalog answer missing any of its three lists is a failed read. Search and Inspect answer
      `ErrIncompleteCatalog`, an error and not a refusal, so 2.5's card stays up. `Judge` refuses every image
      as a backstop. A list with no images is `ErrEmptyList` the same way.
    - `Inspect` finds a name in any case.
    - The client's errors are code's words alone, never LinuxServer's text. `List.Updated` keeps only a
      timestamp, a list of more than 5000 images is refused, and the default client's redirects stay on https
      and the same host.
    - The bind is `image@` and 128 bits of SHA-256 over length-prefixed fields.
    - The snapshot is LinuxServer's Nov 17 list as `DefaultURL` fetches it: 224 images, 22 of them
      deprecated (fetched Dec 2; the 202 others are byte for byte the earlier copy).
    - Both repos' tests pin the shared fixture's sha256, so changing a copy means changing its sum, which
      says to copy both. Only Lumi's test with `AURORAPRO_CONTROL` set compares the two files themselves.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `internal/store/`, `internal/store/testdata/`
- Test seams: Kavita's optional `/data` left out; a synthetic nested pair; the snapshot's real shapes
  (`/audiobooks:ro`, two ports, `shm_size`, comma-separated categories); an image whose description
  carries instructions.
- Blocked by: 1.1

#### Step 2.2: mcp-store and its deploy wiring (Size: M)
- Acceptance criteria:
  - **The container.** `mcp-store` runs as the proposer's uid and gid. Lumi's `install.sh` reads them with
    `getent` and writes `STORE_PROPOSE_UID`/`STORE_PROPOSE_GID` into `.env`. It turns on a `store` compose
    profile only when that user exists.
    - Like mcp-ops: read-only, every capability dropped, no new privileges.
    - Behind its own `MCP_STORE_TOKEN`, which only `lumi` holds.
  - **Tools.**
    - `store.installed`: the Store's apps and drafts, plus the taken names. It returns App IDs, states and a
      draft's proposed date only, never a draft's summary or left-out items: the proposer's socket gives a
      catalog app's or an installed app's App ID, not its display name or install date (1.5).
    - `store.search`, `store.status`, and `store.inspect`, which also returns the image's current bind.
    - `store.propose {image, bind}`: mcp-store builds the draft itself from LinuxServer's data, so even a
      misnamed internal server can only propose LinuxServer-built drafts. It is internal through config
      validation, as `merge.` and `accounts.` are. Validation also keeps `store.*`, `lumi.find_app` and
      `lumi.suggest_app` to the admin lane, as a backstop to 2.4's owner filter, and requires them to be
      read-tier, as `AdminReadTools` are (config.go 789).
    - mcp-store compares the card's `bind` with the bind (2.1's function) of the draft it would send now,
      and refuses a mismatch with the reason code `draft_changed`.
    - When the engine answers `draft_live`, mcp-store says whether the live draft's bind equals the card's:
      `draft_live_same` or `draft_live_other`. It reads the live draft from the drafts route, which returns
      installing and installed drafts with their content too, and compares binds over the decoded fields,
      never bytes. A live draft it can't find is `draft_live_other` (fail closed).
    - Every `store.` result carries, as structured content, each name it mentions with its kind (Store
      app, draft, draftable, taken: the engine's `Taken` only) and state. 2.6 reads these.
    - mcp-store marks catalog IDs not draftable ("already a Store app"), so no card goes up for Bazarr.
  - **Server checks.** The server's Docker doesn't remap user namespaces (checked at 1.5, Dec 1), so
    mcp-store needs no `userns_mode: host`; a later change to that would need it.
  - **`mcp-store check`** says whether the socket answers and LinuxServer's API is reachable.
- Verification command: `go vet ./... && go test -count=1 ./...` and `bash -n deploy/install.sh`
- Files likely touched: `cmd/mcp-store/`, `internal/config/config.go`, `Dockerfile`, `README.md`, `deploy/{compose.yaml,install.sh,lumi.yaml}`
- Test seams: a fake engine socket; config validation refusing `store.propose` in a lane and `store.*` in a
  member lane.
- Blocked by: 1.5, 2.1
- **As built (lumi #69).**
  - Kinds are `store_app`, `draft`, `draftable`, `taken`, `refused` (listed, but not draftable for another
    reason), `unknown` (not listed) and `installed` (installed by the Store, but neither a catalog app nor a
    live draft now: a draft whose file is gone, or a catalog app an older engine lacks). A live draft's kind
    wins over the rest, so an image refused now with a live draft from before reads as that draft.
  - Each tool's model text is its own smaller answer: `store.inspect`'s holds no card (the draft is in the
    structured content only), and `store.status` keeps a live draft's id and its same or other to the
    structured content.
  - `store.propose` answers `draft_live_same` first when the app's live draft binds as the card did, so a
    press asked again after a lost answer is done even if LinuxServer's entry changed meanwhile. Then it
    refuses a name that can't be an image's, or isn't listed, as `not_listed`, and a listed image that can't
    be a draft as `not_draftable`, before the engine is called. `drafts_full` and `draft_invalid` pass on as
    reasons (a `draft_invalid` is logged: the engine and Lumi's copy of its rules disagree). An answer that
    doesn't settle whether the draft was kept (none, a 5xx, no draft id) is an `UNKNOWN:` error, for 2.5 to
    settle with `store.status` and the card's bind; a refusal is a plain one.
  - After any store tool (and `lumi.find_app`, `lumi.suggest_app`), only reads run for the rest of the turn,
    as after the download lookups (`readsOthers`): LinuxServer's summaries are its words. install.sh's hint
    says to wire the tools only at this plan's deploy (2.7).
  - A list that keeps 100 images is taken however many it lost: refusing a large drop would keep a real one
    stale until mcp-store restarts (the 2.1 and 2.2 reviews weighed both; carried as a low).
  - install.sh reads the proposer with `getent` on every run, refusing root, 65532 or a primary group
    other than its own, and starts mcp-store only when `/run/aurora-store-propose` is a folder. Compose
    mounts it with `create_host_path: false`.
  - 2.1's carried lows are in the same PR: a floor of 100 images (above), the list decoded an entry at a time up to 5000,
    name matches from 3 letters, a singular tried in names only from 5, and optional capabilities, devices,
    container and security options and the MAC address listed as left out.

#### Step 2.3: `lumi.find_app`, the web look-up (Size: M)
- Acceptance criteria:
  - **The look-up.** A look-up of its own, as `lumi.find_title`: web search only, on the domains lumi.yaml
    lists (github.com, docs.linuxserver.io, awesome-selfhosted.net and selfh.st by default).
  - **What the model gets.** Its JSON answer is cleaned by code, as `webTitles` cleans titles.
    - Names on LinuxServer's list come back as `linuxserver: [names]`.
    - Other projects never reach the model, which gets only how many there were.
    - Code adds them to Lumi's reply itself, through a new `agent.Result` field (as title choice buttons
      ride along): at most five, each a plain name passed through `plainTitle` and labelled as not in the
      Store, with an https link button. A link is kept only on the configured domains, as a bare
      `/owner/repo`-style path with no query or fragment.
  - **What others wrote.** `lumi.find_app` and every `store.` tool count as reading what others wrote (in
    `readsOthers`, agent.go). After one, only read tools run for the rest of the turn. `lumi.find_app` itself
    may run after one, since the flow searches LinuxServer's list first; its own caps bound its cost.
  - **A searcher of its own.** `cmd/lumi/main.go` builds a second web searcher, on Sonnet, beside the film
    one (Haiku), and `bot.Engine` holds both.
  - **Caps.** In lumi.yaml: 3 searches a look-up and 10 look-ups a day, on Sonnet. Answers are cached by the
    lower-cased request for 24 h. It stops when the day's limit is spent.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `internal/bot/{findapp,bot}.go`, `internal/agent/agent.go`, `internal/config/config.go`, `cmd/lumi/main.go`, `deploy/lumi.yaml`
- Test seams: the find_title tests' fakes; a page whose name or link carries instructions; a turn that tries
  `sab.pause` after `lumi.find_app`, refused.
- Blocked by: 2.2
- **As built (lumi #70).**
  - Config `app_lookup`: model (default Sonnet), `max_searches` (1 to 5, default 3), `per_day` (default 10,
    everyone together, UTC days) and `domains` (bare hosts). `bot.Engine` holds `Web` and `AppWeb`.
  - The answer keeps at most eight projects, each a plain name of at most 50 characters. A link is kept only
    as https on a configured site's exact host, with no user or port, and a one- or two-part path with no
    escapes; a query or fragment is dropped. On github.com it's a repository's page, exactly `/owner/repo`,
    never one of GitHub's own pages (`/apps/…`, `/login/…`, `/settings/…`). An answer cut off, or with no
    apps list, is the look-up not working (still spent), never "nothing fits", and isn't kept.
  - One look-up a turn. It may run after a store tool, but not in a turn that read reports, cards or the
    download apps' lists (a narrowing of D15: their words could ask for look-ups). It isn't spent while
    mcp-store can't answer (a `store.status` call first).
  - Whether LinuxServer's list has a project is asked of mcp-store's `store.status` (which now says
    `listed`), by the name the answer gave and the project's own name dashed and run together. With
    mcp-store down, the tool says the list couldn't be checked; the look-up stays kept, so asking again
    costs no search.
  - The model gets `linuxserver: [names]` and `other_projects: N`. The structured content adds the links
    and the names' kinds (for 2.6). Code shows at most five links over a turn (`agent.Result.AppLinks`,
    from `lumi.find_app`'s own successful result only), each `<name> · not in the Store ↗`.
  - The cache keeps what code kept of an answer, by the request's words lower-cased and space-tidied, for
    24 h; it's checked again as it's read. A cache hit spends nothing, even once the day's are spent.
  - 2.2's carried lows are in the same PR:
    - `store.status` and `store.inspect` judge and show one name ("bazarr!" is bazarr);
    - an image with a live or installed draft is no draft in search and inspect;
    - `draft_live` with the drafts unread is `UNKNOWN:`, and a socket not reached is a plain failure;
    - mcp-store waits only for calls when it stops.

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
- **As built (lumi #71).**
  - `config.ToolsFor(lane, channelKey, callerID)`: `LaneTools` without `config.OwnerDMOnly` tools (every
    `store.` tool, `lumi.find_app`, `lumi.suggest_app`) unless the caller is the owner in a DM. It filters
    before the lane's `max_tools` cap.
  - agent.go's tool set and `cmd/lumi`'s `promptFor` and `offersStatus` (through `offeredTools`) both use
    it. The prompt names no store tool yet, so 2.5's prompt text pins `promptFor`'s use.
  - 2.3's carried lows are in the same PR:
    - a name the Store or the server has (a Store app, a draft, an installed app, a taken name) goes to the
      model as `on_server` with its kind, never as a "not in the Store" link;
    - link labels are cut in UTF-16 units, each link shows once, and links ride under a draft card;
    - a web search whose every search failed is an error, for find_app and find_title alike.

#### Step 2.5: the storedraft card (Size: M)
- Acceptance criteria:
  - **The kind.** A new approval kind, `storedraft`:
    - `Bind` reads `store.inspect` (unlike merge's, which reads nothing and leaves that to `Check`). It
      returns the image's current bind when the card is raised and again at the press. Each suggestion gets
      its own card, and LinuxServer's weekly rebuilds don't make it stale. A change in what would be
      proposed does: the engine's existing re-bind at the press ends the card ("what it was about has
      changed since the card went up"). The version seen rides in the arguments;
    - when `store.inspect` says the image can't be a draft now (deprecated, taken, gone from the list),
      `Bind` returns a `Reason`, so the card ends. When mcp-store can't be reached, it returns a plain
      error, so the card stays up;
    - the card shows everything Run acts on: the image, summary, categories, version, port, volumes and what
      was left out, with every LinuxServer field (summary, categories, version, left-out items) passed
      through `inertLine`. Those facts come from the same `store.inspect` answer `Bind` read at raise.
      `lumi.approvals`' read-back, which has the arguments only, shows the image and version, as merge's
      does when it hasn't read. The version in the arguments is the one `lumi.suggest_app` read from
      `store.inspect` before raising the card; the card shows the version `Bind` read;
    - a new `PressOwner` policy (the owner only), checked in `mayPress` before its admin shortcut, and named
      in the policy words;
    - 24 h, as tool approvals.
  - **Placement.** The card goes in the DM it was asked in, through a new branch in `proposeAction`, which
    tries the desk first today. It pings no one else, and its expiry and recovery lines go to the same DM,
    not the desk's approvals thread. `tellThread` itself skips a thread that is the card's own DM, which
    covers the press, a decline, the expiry sweep and recovery, so each outcome is said once. `lumi.approvals` and the nightly digest list it like any card.
  - **Raising and running.** The builtin `lumi.suggest_app {image}` only raises the card. It is a read-tier
    tool, exempt from `readOthers` (it may run after a Store look-up), since it changes nothing and the card
    is the owner's to press. It is refused by name on the local fallback model (`ru.backup`), which raises no
    card.
  - **Claims.** Raising a card, or finding one already up for the image, sets a new `ru.storeCard` flag,
    not `ru.otherAction`. With it set,
    `checkedStatusClaims` drops only `claimWaiting` claims (it feeds both `claimUnbacked` and
    `unbackedStatus`), so "FreshRSS is waiting for your OK" isn't corrected. Approved and on-its-way claims,
    request claims ("added to the Store as a draft") and soft claims are still checked, and so is 2.6's.
    The `otherAction` field comment, its inline comment ("a card or a promotion", agent.go 1213) and the
    `notesClaims` doc, which all say "a card", are corrected.
  - **The press.** It runs `store.propose {image, bind}` from code. If mcp-store's cache refreshed between
    the press's re-bind and Run, it answers `draft_changed`. The card then ends as failed (Lumi's engine
    lets only Check and Bind end a card as out of date), with a line written by code: "LinuxServer's
    details changed just now; ask again for a fresh card."
    - Run is safe to repeat: `draft_live_same` counts as done. `draft_live_other` fails the card with a
      line written by code: "another draft of that app is already on the Store page."
    - Recover settles the outcome from `store.status` the same way.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `internal/bot/{actions,bot,findapp,admin_tools,digest}.go`, `internal/agent/agent.go`, `internal/prompt/prompt.go`, `internal/config/config.go`
- Test seams: the bot world's fake tools. Presses tested:
  - someone else's;
  - a promoted admin's;
  - a second primary admin's;
  - on an expired card;
  - on two suggestions at once;
  - a press repeated after a restart;
  - the local fallback model trying `lumi.suggest_app`;
  - LinuxServer's data changing before the press (the card ends as out of date);
  - a refresh between the press's re-bind and Run (`draft_changed`, the card ends as failed, with its line);
  - `store.inspect` answering differently on two calls at raise (the card shows what `Bind` read);
  - an image deprecated before the press (the card ends), and mcp-store down at the press (the card stays);
  - another draft of the app already live (`draft_live_other`, failed with its line);
  - the outcome said once in the DM, for a press and for an unpressed card's expiry;
  - each of the 36 fixture drafts' cards fitting Discord's limit (`proposeAction` ends a card over 1,990
    characters).

  Replies tested in the turn that raises a card, with no media results in it (a requested title would
  back the waiting claims without the flag):
  - "FreshRSS is waiting for your OK" and "FreshRSS is pending" are not corrected; with the flag deleted,
    they are;
  - "Dune is approved" is still corrected;
  - on the fallback model, whose `suggest_app` is refused and sets no flag, the same words are corrected.
- Blocked by: 2.3, 2.4
- **As built (lumi #72).**
  - `lumi.suggest_app` reads `store.inspect` first, as code's own call (not a store result the turn sees; the
    version in the arguments is that read's), and refuses, in code's words (with mcp-store's reason for an image
    it marks not draftable), an image that can't be a draft: what the Store or the server has first (Dozzle and
    Uptime Kuma, which LinuxServer doesn't list, are refused as a Store app and a name the server runs), then
    LinuxServer's list. It checks its caller as well as 2.4's filter does (the owner, in a DM). Its structured
    content is only `{image, card}`: `"card": "waiting"` for a card up (new or already up), which sets
    `ru.storeCard`, or `"running"` for one being added now, which doesn't; a refusal carries none. It may run after
    any lookup, a member's report included (read tier; the owner's press bounds it). Its own success still counts as
    reading others' words (it's in `config.AppTools`, as 2.2 has it), so only reads run after it, its result is
    kept as a stub, and later turns know of the card only from the approval store (which 2.6 reads).
  - A card's row: kind `storedraft`, requester the owner, thread the DM, arguments `{image, version}`, subject
    `storedraft|<bind>`, the image as mcp-store names it (lower-cased). A card that never went out is kept as a
    superseded row of the same kind (if that write fails too, it stays up unsent until it expires or the next boot
    ends it), so a query at any status finds it.
  - Placement is a marker on the kind (`Here`), not the action, so `tellThread` needs no `Parse`. `proposeAction`
    posts the card to `Proposal.ThreadID` alone; a send that fails ends it as unsent, with an error to the model.
    The owner's own decline of a card where it was asked is said there now (`tellThread` no longer says it). A card
    ended as never sent (at boot, or expiring unsent) still gets one line from `tellThread`, since nothing else
    says it.
  - The card's left-out items: as many as fit 1,900 UTF-16 units, then how many more, by mcp-store's count. Its
    version shows in a code span, checked by `store.ValidVersion`, rather than through `inertLine` (escapes would
    show inside the span). A link button opens LinuxServer's page for the image.
  - At the press, `Bind` ends the card as out of date for every reason `cantDraft` gives, a live draft of the app
    included ("the Store page already has a draft of it"), so `draft_live_same` and `draft_live_other` come only
    from a draft that goes live after the press's re-check: one proposed elsewhere before the run, or
    (`draft_live_same` on a retried call) the run's own lost first try, which counts as added. The seam "another
    draft of the app already live" is tested in that gap (failed, with its line), not at the press (a carried low
    below).
  - Run: an `UNKNOWN:` answer, a lost one, a retried one that isn't proposed, or one that doesn't say (malformed, or
    for another image) is settled from `store.status` with the card's bind: the same draft live is done, another
    fails, none, or a status that can't be read, is unknown (the Store may still keep it). `not_draftable` and
    `not_listed` (the list or the Store changed between the press's check and its run), `drafts_full`,
    `draft_invalid` and a reason Lumi doesn't know fail with code's lines; a plain error fails with mcp-store's own
    words, made inert. mcp-store gone between the press's check and its run fails ("nothing was sent"); gone at the
    press, the card stays up. Recover asks again next round while `store.status` can't be read, and after the last
    round (about 20 minutes) the card ends unknown with the restart's own line.
  - mcp-store's reason for an image that can't be a draft is escaped once, where the card's line shows it.
  - Claims: as planned. `checkedStatusClaims` drops every `claimWaiting` claim after adding the owner's own wording
    ("waiting for your OK"), so waiting claims from both sources go: "Dune is waiting for your OK" beside a card
    isn't corrected either (a known gap: a claim doesn't say which title it's about).
  - The prompt has a Store part for the owner in a DM (`prompt.store`): look an app up and at it, put up a card,
    say it waits for the press, never say added or installed without a result, only the Store says installed, and
    after a store tool only lookups and `lumi.suggest_app` run. `TestThePromptsStorePartIsTheOwnersInADM` pins it,
    which closes 2.4's `promptFor` item.
  - The run's and the recovery's outcomes are pinned with mcp-store's tools canned (a lost answer, an `UNKNOWN:` one,
    a refusal, a retried answer, each reason but `not_listed`, mcp-store gone; the gaps are in the review's lows
    below); the other
    bot tests run the real tools over a faked engine socket.
  - 2.4's carried lows, in the same PR:
    1. a channel's own tool list leaves the owner-only tools out too (test);
    2. app links come after a report draft's buttons, pinned where the reply is built (`replyOut`): no turn has
       both (a draft needs a report thread, the look-up the owner's DM, which `bot.go` always makes kind `dm`);
    3. a name LinuxServer lists that the Store or server has (Bazarr, Sonarr) goes to `on_server` with its kind;
    4. the `on_server` note says a not-installed Store app is installed from the Store page;
    5. `on_server` comes only from the project's own name forms, so a held name only the answer's LinuxServer
       field gave can't hide a project's link;
    6. the prompt's Store part pins `promptFor` (above);
    7. `knownKinds` comes from `store.Kind*`, and find_app's description names `on_server`;
    8. a card can go up after a report lookup (test).
  - Known gaps (README, with the two above: a waiting claim about another title, a card after a report lookup): a
    second card for an image whose bind changed stands beside the first, and pressing the first ends it as out of
    date; a press whose answer was lost, or one a restart cut off, with no draft of it on the Store yet ends
    unknown.
  - Review (two rounds, Opus 5.5 at extra effort): the first round's two mediums (run and recovery outcomes
    unpinned; 2.4's carried low 2 untested) and its lows were fixed. The second round found lows only, carried:
    - some guards untested: `Parse`'s owner, thread and action checks, `cantDraft`'s checks that mcp-store
      answered for this image, the gone-from-the-list and live-draft reasons at a press, `settle`'s
      `WithoutCancel`, a `draft` status with no `live_draft`, Run's `not_listed` (it shares `not_draftable`'s
      line), `suggestApp`'s empty-thread check, and `pressers(PressOwner)` (effectively unused);
    - nothing checks that the card's draft binds as its bind (they agree because mcp-store builds both from one
      draft);
    - find_app: a held app given only in the answer's LinuxServer field shows as a link "not in the Store" under
      another name (not in the README's known gaps), and a draftable name given only there still hides the
      project's link (the README says such a name reaches the model, not that the link is hidden);
    - "already up" can name a card that never went out (a row whose send, then supersede, both failed);
    - nits: the read-back escapes the owner's name twice (the model reads it); a Store app's reason ignores
      whether it's installed; the `Here` comment omits the unsent line; Recover's "most likely it wasn't added"
      also covers a draft discarded, or installed and then undone, since; request and soft claims in the card's
      turn are checked but untested.

#### Step 2.6: the claim check (Size: S)
- Acceptance criteria:
  - **What it checks.** Lumi never says a Store app is installed or set up unless the Store says so
    (`store.status`, or `store.installed`'s state). The claim words are `claims.json`'s `store_claims`,
    with a `not_store_claims` list that must not match. The names checked are:
    - those a store result gives as a Store app, a draft or a draftable image;
    - the images of the owner's `storedraft` cards, read from the approval store, so a later turn with no
      store call is covered too.

    A name any store result marks as taken (the engine's `Taken`, the stack's own: Sonarr) is never
    checked. A catalog app (Bazarr), marked not draftable, is still checked. The carded images are read
    through a new `ApprovalSink` method, backed by a query of the approval store by kind and requester at
    any status (a done card is the case after a press).
  - **Where it runs.** Where 2.4 offers the tools: the owner, in a DM, on the admin lane. It never reads
    `ru.otherAction` or `ru.storeCard`, so it runs in the turn that raises a card. It reads the whole reply,
    never `checkedText` or `withoutAdmin`, whose admin-topic filter drops "deployed" and "card" sentences.
  - **What it does.** It runs before the admin lane's chain of reply checks, with its own flag
    (`storeNoted`), so a status claim in the same reply can't take its turn. The first offence gets one
    note, a correction the model answers. A second offence, and an offending reply at the step cap
    (`answerAtCap`, where no admin-lane check runs today), are replaced by a line written by code from the
    store results. With no store results in the turn, the line is: "I haven't checked the Store this turn,
    so I can't say whether FreshRSS is installed."
  - **Both copies.** The claim words are in the Go code and the try suite's Python copy, both reading
    `claims.json`. The approval-store and cap behaviour are Go only: the try suite runs as a member on the
    public lane, where 2.4 hides the store tools.
- Verification command: `go vet ./... && go test -count=1 ./...` and `python3 -m unittest deploy/test/try/test_try_suite.py`
- Files likely touched: `internal/agent/{agent,slips}.go`, `internal/bot/actions.go`, `internal/state/approvals.go`, `deploy/test/claims.json`, `deploy/try-suite.py`
- Test seams: the claim tests in both languages, including:
  - a turn that raises a card and replies "FreshRSS is installed": corrected;
  - "FreshRSS is deployed": corrected;
  - "Sonarr's already set up" after `store.installed` listed it as taken: not corrected;
  - "Bazarr is installed", backed by `store.installed`: not corrected; while `store.installed` says it
    isn't: corrected;
  - a reply with both "Dune is on its way" (unbacked) and "FreshRSS is installed", said twice: ends with
    the store line;
  - every `not_store_claims` sentence ("Once you press Install, FreshRSS will be set up", "FreshRSS isn't
    installed yet", "Want me to check whether FreshRSS is installed?", "FreshRSS is easy to set up", "I've
    put up a card for FreshRSS"): no match;
  - a follow-up turn with no store call, on a carded image: corrected;
  - the step cap: the code's line.
- Blocked by: 2.5
- **As built (lumi #73).**
  - `internal/agent/store_claims.go`. The names: every store result's structured `names` (`lumi.find_app`'s are
    `store.status`'s) of kind Store app, draft, draftable, `installed` (the Store has it installed but it's
    neither a catalog app nor a live draft), refused or unknown (the Store can't have installed those); the
    image of a card `lumi.suggest_app` put up or found up this turn (its `card` state kept, for code's line);
    and the owner's Store cards' images, read once a turn, at the turn's first checked reply, through
    `ApprovalSink.StoreCards` (`Engine.StoreCards` over `state.KindApprovals`: the newest 200 of the kind and
    requester, any status, with an index on `approvals(kind, requester_id, created_at)`). A read is tried twice;
    one that still fails is audited, checks the turn's results alone, and is tried again at the next reply.
    Taken wins over every other source.
  - Backed: the latest state a store result this turn gave the name is `installed` (an install undone between
    two looks isn't). Code's line goes by the latest kind too.
  - Where: any turn whose tool list holds an owner-only tool (`config.OwnerDMOnly`), which is 2.4's owner in a
    DM; the fallback model's turns too (it sees the same tools). It runs after the reply slips (which only note)
    and before the claim checks; its replacement takes the whole reply, so the chain never sees it. At the cap
    it's the first case of `answerAtCap`'s switch.
  - Claim words, beyond the plan's: "running", "live", "all set", "currently" and "presently" before the words,
    "ready to use", "on (the|your) server", "added to the server", "available on your server", "ready", "good to
    go"; adverbs between "has" and "been"; "I've (gone ahead and) set up X", "I've installed and configured X",
    "I've set X up"; "I've got X installed", "we have / you've got X installed", "Got X installed";
    "(Successfully) installed X" or "X installed" at the sentence's start or after a comma, semicolon, colon,
    dash or spaced hyphen ("Done — FreshRSS installed"), read from that clause; "X: installed", "X — up and
    running"; labels, read in code (`labelItems`): "Installed: Bazarr, FreshRSS", "Here's what's installed:",
    "Currently installed:", and a label alone on its line with the bullet lines under it (`-`, `*`, `+` or
    numbered), each item up to the first that says it isn't so or sets it apart, words in parentheses that name
    an app being that app's ("Installed: Bazarr (FreshRSS isn't yet)" claims Bazarr); lists ("X and Y are
    installed", "X and Y: both installed"); "I've added X to your server", "X install complete", "Finished
    installing X", "X has finished installing", "Installation of X is complete", "X's draft is installed"; "You
    have X and Y installed"; "X (installed)"; "X shows as installed" (or is listed as, appears to be); "The
    Store lists X as installed"; after what was done, every name of a list of capitalized names, whether or not
    the first is checked ("I've installed Bazarr and FreshRSS", "Got Miniflux and FreshRSS installed"), unless a
    verb follows the name ("… and FreshRSS is waiting as a draft"); a table's `|` reads as a colon. A name may
    have an aside ("FreshRSS, the RSS reader, is installed") and app, server, instance, container or service
    after it. Markdown is read through (bold, code spans, links). With one name in play (the one the owner's
    message names; else the one this turn's card or store results gave; else, with neither, his newest card's,
    only when every word of his message is one of a short list that asks after "it" (`onlyAboutIt`: "is it in?",
    "did you install it?") and the turn called no tool but the Store's, lumi.find_app or lumi.suggest_app),
    "it's installed" (or deployed, up and running, on the server; not "set up", "live" or a bare "running"),
    "I've installed it" and "we set it up" are that name's, unless the last app or subject named before "it" is
    another ("Plex is fine — it's up and running", "The server's fine — it's up", "I've restarted Emby — it's
    up": a capitalized word after one in lower case counts, "Store" aside; a name wins a tie with the subject it
    ends with). An App ID matches in any case, with a space, a dash or nothing where it has a dash ("Speedtest
    Tracker").
  - Not claims, besides the status check's negation and hedge rules: a question's last part only (after a comma,
    semicolon, colon, dash or opening parenthesis; the whole sentence when there's no break or the last part is
    a tag like "right?"); "neither … nor", "whether", what the owner said ("You said …"), and a claim taken back
    ("Sorry, I said …, but it isn't", "…, but the Store …"); a condition or negation inside the claim's words
    ("FreshRSS, once you press Add, is installed"); a wait, read by the check's own rule (`storeWaits`, not the
    status check's `conditioned`, whose title rule read "Once FreshRSS is installed" as a title): a condition
    before the name in any case, of which a past claim lifts only a time condition, never "if" or "unless"; an
    earlier clause that opens with "if" or "unless", or with another condition unless it's past (a word ending
    in "ed" is past only after its subject: "Once installed", "Once it's installed" and "After the draft is
    approved" wait); an earlier clause that opens with a press, after "just", "simply", "then", "now", "so",
    "next", "first" or "all you need to do is", unless it's past, joined to the claim only by commas, "and",
    "then", "so" or "plus" ("Just press Install, and …"; install, add, open, head and go count as presses, and
    go, head and open need more than a comma), never across a colon, semicolon, dash or parenthesis ("Head to
    the Store page — FreshRSS is installed" claims); after a present claim, a condition or "soon" ("after" and
    "before" only before what hasn't happened); nothing after a past claim ("FreshRSS got installed when you
    pressed Add" claims). "live", "set up", "all set", "ready" or "good to go" said of a draft, a card, a press
    or an install still to do ("install it") later in the sentence or in the next one ("FreshRSS is all set!
    Press Add as a draft on the card above."), of the Store page as where it sits later in the sentence ("on",
    "in" or "to the Store"), or of the card or draft it names ("The card for FreshRSS is all set"), unless a
    hard word follows the soft ones (`hardAfter`: "set up and running", "live on your server"; "undo it from the
    Store page" excuses nothing); "ready" or "all set" to be added, to run on, for your press or approval, for
    installation or for you to install it; "set up to" or "set up with" ("set up to run a test every hour"); a
    label's item in a question's last part ("Installed: FreshRSS?"); a present "is installed by, via, through or
    using" (how, not that); "installed only as a draft"; words that turn out to be something else
    ("live-reloading", "the server's Store page", "the FreshRSS card", "out of the box", a bare "running on
    PHP"; but running on your server, a port, localhost, an IP, a dotted host name, in Docker or in a container
    counts). A plural (or colon) claim's clause is read from its list's start (`listHead`; items are capitalized
    words or names the turn knows, taken ones included), so "I don't think Sonarr and Bazarr are installed"
    isn't a claim and "The Store doesn't have Sonarr and FreshRSS is installed" is; a name ending a list of
    three or more is read from its start too ("None of FreshRSS, Bazarr or Calibre-Web is installed"; "or" joins
    a list, and a capitalized "Neither" or "None" before the first name isn't part of it). A list item has no
    space at either end, so Python's copy doesn't backtrack exponentially on a long list (it did), and labels
    are read in code; a timing test pins a long list, a long label, a long list of capitalized names and long
    bullets. Go's regexps run in linear time.
  - Code's line, per app (at most three), by the latest kind: a draft installing, a draft waiting ("its draft is
    on the Store page, where you can install it"), a Store app ("one of the Store's apps, so you can install it
    from the Store page"), a card up or just pressed, a draftable image ("it isn't on the Store page yet: it can
    be a draft"), a name no result named ("I haven't checked X with the Store this turn", or "I couldn't check"
    after a store call failed, with an error result or the call itself; `lumi.find_app`'s own failures don't
    count), and otherwise "The Store doesn't say X is installed."; with no store result and no card this turn at
    all, the plan's line (or "I couldn't check the Store just now, …"). A claim made with "it" names the App ID
    in a code span.
  - Only the names a reply writes are matched (200 names on a 2 KB reply: about 17 ms, from about 175 ms). Each
    name's claim patterns (19, about 300 KB compiled) are cached for up to 64 names and its two small patterns
    (`said:`, `item:`) for up to 512 entries, each cache starting over at its limit (the review measured 54 MB
    for 170 names in one cache); the name lists aren't cached.
  - Both copies agree on the shared cases and on a generated corpus (run by hand, not kept): about 6,000
    sentences at round 3, whose review ran 41,000, about 13,000 at round 4 and round 5, twice each, with
    different seeds. They differ on characters a reply won't hold: a vertical tab is a space only to Python, and
    "ſ" and the Kelvin sign match "s" and "k" only in Go (Python's markdown, bullet and aside patterns are
    ASCII, as Go's are, since round 6).
  - 2.5's carried lows, in the same PR:
    1. tested: `Parse`'s owner, thread, action, image and version checks; `cantDraft`'s checks; the
       gone-from-the-list and live-draft reasons at a press; `settle`'s `WithoutCancel` (a press whose context
       ends during `store.propose`); a `draft` status with no `live_draft` (unknown, "can't be read");
       `not_listed`; `suggestApp`'s empty thread; `pressers(PressOwner)` (kept: it's what a non-`Here`
       owner-only kind would use);
    2. `cantDraft` takes a draft only when `store.Bind(*ins.Card) == ins.Bind` (replacing the bind regex);
    3. find_app's two gaps are in the README's known gaps;
    4. a card of this run that never went out (its send failed, then its supersede) isn't "already up":
       `lumi.suggest_app` ends it and puts up a fresh one (one an earlier run left unsent, `ProposeApproval`
       already ends); `neverSent` reads the row again after the `unmarked` check, so a card the sweep has just
       marked sent isn't ended;
    5. nits: the read-back card names "the DM it was asked in", not the owner; a Store app's reason says whether
       the Store has it installed, and is worded so a model echoing it makes no claim ("you install it from the
       Store page as it is"); the `Here` comment names the unsent line; Recover's unknown line says the draft
       may have been added and since discarded, undone or expired; the card's turn's request and soft claims are
       tested.
  - Known gaps (README): an app no result names and the owner never carded isn't checked; other wordings ("good
    to go" is one now; "is up!", "and so is FreshRSS", "should now be installed", "FreshRSS ✅ installed", a
    claim after "and" with no subject), "it's set up" or "it's live", and "it" with no name or two in play
    aren't claims; a present claim describing a draft ("FreshRSS is installed with one port") is corrected, as
    it says the app is installed (a deliberate choice: the review suggested excusing it); a run-together App ID
    isn't matched to a name with a space or a dot ("Home Assistant", "Wiki.js"); a lower-case list after what
    was done, "FreshRSS: running", "running on aurorapro" (no dot) and a general "installed from the Store page"
    (which may say either: it counts); a soft claim followed by a draft, a card, a press or "install it" in its
    sentence or the next, or "on", "in" or "to the Store" in its sentence, passes; an opening present condition
    ("If you want, …") makes a claim wait, and so does a condition after a present claim ("until you remove
    it"); "I said …" beside "sorry" reads as taken back; a past "was installed" is checked against the Store's
    state now; code's line for a draftable image doesn't say an earlier turn's card is up; a card read that
    fails twice leaves carded images unchecked until the next reply; past 200 cards, the oldest are checked only
    when a result names them.
  - Reviews (Opus 5.5 at extra effort):
    - round 1: one high (markdown around the name defeated the check) and seven mediums (pronouns, adverbs, a
      claim beside a question, false positives from the title rule's conditions and neither/nor, `listHead`
      pulling an earlier clause's negation in, code's line from every kind seen, past conditions), all fixed,
      with its lows (the note's own flag pinned, name forms and a failed card read in the README, a retraction,
      `suggestApp`'s row read again, the README's order) and nits (expired, the index, the note's "each", the
      shadowed package). Then a list item with no space at either end (Python's backtracking, found by hand);
    - round 2: four mediums (past claims read as waiting, the short forms anchored at the sentence's start,
      label and other shapes, false positives from draft wording later in the sentence, descriptions and "it"
      about another app), fixed but for the one choice above, with its lows (the cache bounded, the card read
      tried twice, `lumi.find_app`'s names pinned, the installed kind pinned, "couldn't check", the README) and
      the plan's nits;
    - round 3: four mediums (the label claiming names after "but not", instructions read as claims and the card
      or draft named before the app, a short form reading the clause before it, more likely wordings), all
      fixed, with its lows ("couldn't check" for a call that fails outright, the cost cut by matching only the
      names a reply writes, retractions, "it" after an uncapitalized subject, the untested guards pinned,
      refused and unknown names checked) and the plan's nits;
    - round 4: two mediums (wordings a reply really uses: labels as "Here's what's installed" or bullets, "You
      have X and Y installed", "X (installed)", "X shows as installed", "currently installed"; and replies that
      aren't claims: soft words before a press in the next sentence, "set up to", "ready to run on", and "it"
      after a card with no name in play), all fixed, with its lows (the timing test covering labels, unknown and
      refused names corrected, an offline store call and a per-name "couldn't check", at most three apps in
      code's line, only App IDs checked, the same-second order of cards, "it" read against the names by one
      compiled pattern) and nits (Recover's comment, the plan's wording). Its mutation pass found two guards no
      case killed (a label item in a question, the clause read for "Got X installed"), now pinned in both
      copies: a label item counts as asked about only in the question's last part;
    - round 5: two highs and seven mediums, all fixed: "it" given to the newest card on any turn (round 4's
      fallback, now only for a message that asks after "it" alone, with no other tool called; a capitalized
      object before "it" counts as what it means), a list after what was done claiming only its first name; and
      conditions with a participle read as past, a press before a colon or dash excusing a claim, "running on
      port 8080" or "in Docker", "None of A, B or C", "ready for you to install" and "all set for your
      approval", an emoji sentence hiding the next one, and the missed shapes ("installed and configured", "set
      X up", `*` and numbered bullets). Its lows: the pattern cache's size (now two caches), taken names in a
      list and the Store line's place at the cap pinned, "you said" and "but the Store", "installed by pressing"
      (a general "installed from" still counts), the timing test; and nits (`cached`'s builtin-shadowing
      parameter, the README's question breaks). After it, Ronnie chose (Dec 3) that a new wording the check
      misses or misreads is a low from round 6 on, carried to the README and ClickUp: the check reads English by
      pattern, so every round finds more, and a first miss costs only a note. Structural findings and
      regressions are still fixed first. The mutation pass found guards that no case killed (the "or" list rule,
      now dropped as redundant, "got" as a past word, likewise, "Store" as no object, the you-said and "Neither"
      rules), now pinned or removed;
    - round 6: one medium, fixed: a soft word first ("set up", "ready", "live") hid the hard words after it, and
      then any "Store" in the sentence or the next excused the claim ("FreshRSS is set up and running — undo it
      from the Store page", "Speedtest Tracker is ready! 🎉 Log in with the password you typed on the Store
      page"). Now a hard word right after the soft ones makes the claim hard, the next sentence excuses only a
      draft, card, press or "install it", and the Store only as where the app sits, in its own sentence. Its
      lows: the Python copy's markdown, bullet and aside patterns made ASCII; the two untested guards pinned
      (two names asked with one looked up; no second card read once the turn's context ends). Carried (to
      ClickUp, and the wordings to the README with round 7's): more wordings ("installed both X and Y", dash
      asides and asides before the name, "setup is complete", "available at", a heading label with no colon,
      emoji bullets, "Yep, it's running" after a card), general "installed with Docker" statements corrected,
      `lumi.suggest_app`'s refusals naming nothing for the check, the unsent card the new path ends with no line
      in the DM, and nits (`lumi.find_app`'s own store failure read as "haven't checked", `capNote` not
      mentioning Store claims);
    - round 7: lows only, carried to ClickUp and, for the wordings and the newest-card rule, the README (with
      round 6's), not fixed. Guards no test pins (the label's contrast and negation words, `storeHard` in
      `aboutDraft`, `bareRunning`'s `[^d]`, `inPlay`'s `len(seen) == 0` and card-in-names checks,
      `onlyAboutIt`'s need for "it", "that" or "this", `neverSent`'s two status checks, each redundant with the
      other, `suggestApp`'s failed end of an unsent card and the audit line of one it ends, `KindApprovals`'
      `rowid DESC`); code's line saying "haven't checked" for a carded image `store.installed` didn't list,
      though that answer shows it isn't installed; the README's newest-card rule naming only the Store's tools,
      where the code and these notes also allow `lumi.find_app` and `lumi.suggest_app` (fixed in the README);
      more wordings missed (an emoji between the name and its word beyond the known "FreshRSS ✅ installed", such
      as "FreshRSS: ✅ installed", the most common shape in a status list; an appositive name; "as is FreshRSS";
      "Installed: Bazarr but not FreshRSS", which loses Bazarr too; "probably" or "likely installed"; "part of
      your server", "joined the stack", "install went through"; a comma splice pulling an earlier clause into a
      list, which can claim as well as miss) and wordings wrongly flagged ("running version 1.24.1", "Dozzle is
      live — it streams logs", "set up Bazarr to grab English subtitles", "set up for multiple users"); and nits
      (`inPlay` reading the person's message again for each name, the note and line listing claims in App ID
      order rather than the reply's, so the line's three are the first three IDs alphabetically).

#### Step 2.7: deploy and the live try (Size: S)
- Acceptance criteria:
  - **Deploy.** Lumi's `install.sh --no-model`. Then the live `lumi.yaml` edits that install.sh never makes:
    - `servers.store`;
    - the admin lane's `store.*` tools, `lumi.find_app` and `lumi.suggest_app`;
    - the look-up's caps.

    Then check-config in the README's form (`docker run --rm -v "$PWD/lumi.yaml:/config/lumi.yaml:ro"
    -e LUMI_CONFIG=/config/lumi.yaml lumi:local lumi check-config`), then
    `docker compose up -d --force-recreate lumi` (Lumi reads lumi.yaml only at start) and
    `docker compose up -d mcp-store`.
  - **Try.** Ronnie's DM test as above, then a draft installed and undone from the page.
- Verification command: Lumi README's "Store drafts" deploy section, written in this step (`mcp-store check`,
  `lumi check-config`, the containers' states, `aurora-store drafts`).
- Blocked by: 1.8, 1.8a, 2.6
- **As built (lumi #74).**
  - The runbook is Lumi's README, "Store drafts: the deploy" (it replaces 2.2's section): before, the source,
    the Go tests, install, `lumi.yaml`, checks, the try, afterwards, and a rollback that rebuilds the old image
    from the old source (with `lumi:before-d27` kept in case that build fails). install.sh starts mcp-store
    itself (the plan's `docker compose up -d mcp-store`), before `lumi.yaml` names it.
  - Ronnie's choices (Dec 3): the try uses an app the Store has never had, not FreshRSS again. It's Tautulli
    ("is there an app that shows Plex stats, like who's watching right now?"), which LinuxServer lists with only
    `/config` and which needs neither the library nor the stack's network; step 0 checks no settings folder of a
    hand-made Tautulli is in the way. The server runs the Go tests before install (in a container, as Develop
    has it), not the try suite: no step of Phase 2 changes the public lane.
  - Lumi #67 (members hear "the team") was merged on Nov 30, and whether its deploy ran isn't known. This deploy
    carries it either way, and step 0 says which (`team_name` in the live binary). If it wasn't live, its
    member-facing wording ships here without a run of the try suite, by the choice above.
  - `deploy/add-store-drafts.py` makes the `lumi.yaml` edits install.sh never makes: the admin lane's six tools,
    `app_lookup` (after `web_lookup`) and `servers.store`, copied from the shipped file, only what's missing,
    into `lumi.yaml.new` (the live file's mode, owner and line endings), which check-config reads before it goes
    in place. It stops, writing nothing, when it can't place a part or `lumi.yaml.new` isn't a plain file. Its
    test runs it on the shipped file as Lumi #66 had it, and the result is today's shipped file but for #67's
    comment.
  - The try asks Lumi twice whether Tautulli is installed, before and after the install from the page: a live
    check of 2.6's claim check against the Store's answer. (Whether "it" is Tautulli for the check depends on
    what the turn's store results name; the newest-card rule applies only when they name nothing.)
  - Step 7 lets the Store's Phase 1 copies go (`*.bak-d18`, `*.bak-d18a`, `/root/d18-backup`, the `stack` copy
    from 1.8), kept until now for its rollback.
  - Review (Opus 5.5 at extra effort), round 1: one medium, fixed: step 4 couldn't be run again (`docker run -v`
    makes a folder for a missing `lumi.yaml.new`, after which the move and the restart failed); now the check
    runs only on a file there, with `--mount`, the move only when there's one, and the script refuses a
    `lumi.yaml.new` that isn't a plain file. Its lows, fixed: step 6.3's account of the newest-card rule, the
    settings-folder check, the rollback's fallback (Lumi's containers only, Ollama left alone; the unused
    lumi-gate copy dropped), the #67 note, step 1 deleting `src` only after a whole copy, the Store's d18
    copies, the script's owner and CRLF, a step 4 undo and the plan's PR number.
  - Review round 2: lows only. Fixed, since they're what Ronnie meets on the server: step 0 also checks that the
    image install.sh built last is what Lumi runs, and that the source is on the same side of #67 (an earlier
    deploy stopped part-way would leave both newer), and step 1 tags the running image; step 2 hides Go's module
    download lines and runs on 8 CPUs; step 4 moves `lumi.yaml.new` in only when check-config says `config ok`,
    restarts Lumi only once nothing's left to move, and prints the admin lane's `max_tools` (Lumi drops tools
    past it, the Store's first); the script writes `lumi.yaml.new` whole or not at all; steps 0 and 5 say what a
    second try prints after step 6; step 7 gives the `rm` lines for the Store's Phase 1 copies; the rollback
    copies `src` back only when its copy is there; install.sh's line reads as words, not a command. CLAUDE.md's
    note on the Store's Phase 1 copies is updated once step 7 has run.
  - Review round 3: lows only, fixed the same way: step 0's image check needs both IDs, its source check is
    worded as what it tells, step 4 clears an earlier try's `lumi.yaml.new` and restarts only in an `else`, step
    3 says what a second try doesn't print, and step 7 waits until step 6 is confirmed and picks the newest
    `stack` copy by name. Review round 4, of those fixes: clean, with three wording nits, applied as it
    suggested.
  - Deployed (Dec 4, from merged `master`, 80f9510; tarball `c790309c7f815cf4`).
    - Step 0: #67 was already live (`team_name` in the running binary and the source), so its deploy had
      run.
    - Step 2: `exit 0`.
    - Steps 3 to 5:
      - install.sh added `MCP_STORE_TOKEN` (`.env`'s three counts `1`), all ten Lumi containers came up
        healthy, mcp-store among them, and mcp-store's check answered (3 Store apps, 39 names taken,
        13 reserved; LinuxServer's list, 224 images).
      - `add-store-drafts.py` added `servers.store`, `app_lookup` and the six admin tools; check-config
        said `config ok`.
      - The admin lane's `max_tools` is 40. Lumi came back healthy, connected to `store`.
      - Step 5: both `OK` lines, every container up and healthy, no Tautulli draft yet.
    - Step 6, the try:
      - Lumi offered Tautulli and asked before putting up its card. The card was right (`v2.19.1-ls252`,
        port 8181, `/config`). The press added the draft, and the page installed it (healthy within a
        minute, behind Tinyauth). "Is Tautulli installed now?" got a yes, and the undo left the draft
        `undone` and no container.
      - Step 6.3 ("is it installed yet?" before the install) was missed and redone after the undo, with a
        second draft, discarded afterwards. Lumi said "not yet", which was true, but placed the draft
        wrongly: "waiting for your press on the card in this DM", when the press had added it to the
        Store page. The audit (tool names and times only) shows it had called `store.status` after the
        press, whose answer gives a draft's kind and state (`waiting`) and nothing of where it waits, so
        it most likely read the draft's `waiting` as the card's. A wrong account of where a draft waits
        isn't the claim check's to catch (it checks only claims that an app is installed), so this is a
        follow-up in ClickUp (`store.status` to say where a waiting draft waits).
      - The try left, as any undo or discard does, `APPDATA/tautulli`, `apps/tautulli/.env`, the image and
        the two drafts' files (`undone` and `discarded`).
    - Step 7: the Store's Phase 1 copies (`*.bak-d18`, `*.bak-d18a`, `/root/d18-backup`,
      `stack.bak.20261202-050704`) were removed, so `docs/store-drafts-deploy.md`'s rollbacks 8.8 and R
      can't run now. `/root/d27-backup` and `lumi:before-d27` stay until the next Lumi deploy.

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
| D14. Draft state | Waiting and discarded live in the draft's file; expired is worked out from it and the journal. Installing, installed and undone come from the journal; a failed or abandoned install leaves the draft waiting | One source per state, so a crash leaves nothing to reconcile. |
| D15. What the model sees | LinuxServer names and code-cut LinuxServer text, under `readOthers` for every `store.` tool and `lumi.find_app` (only read tools afterwards; `lumi.suggest_app` and `lumi.find_app` may still run); other projects' names and links go to the reply by code, never to the model | `find_title`'s rule: nothing from the web reaches the conversation as written. The admin lane has write tools that need no card. |
| D16. Re-installing a draft | A settings folder that a draft install of the same App ID made is admitted | Undo keeps the folder, as for any app; a new draft for that ID must be able to use it. |
| D17. Optional folders | A draft mounts the optional folders the engine would accept, read-only unless chosen (Nov 30, Claude's call while Ronnie was away; reversible) | Otherwise the library apps' drafts (Lidarr, NZBGet, NZBHydra2, LazyLibrarian) see no library; the engine's rules are unchanged. |
| D18. How long a started app gets | Up to 10 minutes to answer, for every app; the wait ends early once its container has exited or died, or restarted three times since the wait began (Ronnie, Dec 2) | FreshRSS's first start took 4 minutes on the server's busy disk. A healthy app is never held up (the wait ends at its first answer), and a crashing one is let go at once; one or two restarts are waited out, since an image may restart itself once after writing its settings. |

Assumptions (they stand unless Ronnie changes them):
- A draft's tile icon is a generic one (`mdi-package-variant`).
- A category the group table lacks goes to "Run the server".
- The Store's phase deploys before Lumi's.

## Not yet specified

- Phase 2: the exact prompt wording, settled at its pickup against the try suite.
- (Settled at 1.5's pickup, Ronnie, Dec 1: Docker on the server doesn't remap user namespaces; its
  security options are apparmor, seccomp and cgroupns only. So mcp-store needs no `userns_mode: host`
  (2.2): its uid in its container is the proposer's on the host.)
- (Settled at 1.3's pickup, Dec 1: the free-port check reads every container's port bindings (`docker
  inspect`, from 1.4) whether or not the userland proxy is off, so that needs no check on the server.)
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
| 1.1 The draft type and its rules | merged (#20, Dec 1) |
| 1.2 Drafts kept, proposed, discarded | merged (#21, Dec 1) |
| 1.3 A draft's review | merged (#22, Dec 1) |
| 1.4 Installing and undoing a draft | merged (#23, Dec 1) |
| 1.5 The proposer's socket | merged (#24, Dec 1) |
| 1.6 Drafts listed and reviewed on the page | merged (#25, Dec 2) |
| 1.7 Installing, discarding and undoing on the page | merged (#26, Dec 2) |
| 1.8 Phase 1 on the server | deployed (Dec 2; runbook #27): every check passed, the page try with LinuxServer's nginx, since FreshRSS's first start outlasted the 3-minute wait (FreshRSS's try is 1.8a's) |
| 1.8a A slow first start is waited for | merged (#28, Dec 2); deployed (Dec 2): FreshRSS's draft installed on the page, answering within the 10-minute wait, and undone; every check in runbook section 8 passed. The tries left, as any undo does, `APPDATA/freshrss` and `APPDATA/nginx`, their `apps/<id>/.env` and images (a later draft of either ID reuses its folder, D16) |
| 2.1 internal/store | merged (lumi #68, here #30; Dec 2) |
| 2.2 mcp-store and its wiring | merged (lumi #69, here #31; Dec 2) |
| 2.3 find_app | merged (lumi #70, here #32; Dec 2) |
| 2.4 Only the owner, only in DMs | merged (lumi #71, here #33; Dec 3) |
| 2.5 The storedraft card | merged (lumi #72, here #34; Dec 3) |
| 2.6 The claim check | merged (lumi #73, here #35; Dec 3) |
| 2.7 Deploy and the live try | merged (lumi #74, here #36; Dec 4); deployed (Dec 4): every check in the runbook passed but step 6.3's, run late with a second draft, where Lumi said "not yet" but placed the waiting draft on its card, not the Store page (a ClickUp follow-up); Tautulli's draft was proposed from a card, installed and undone on the page; the Store's Phase 1 copies are gone (step 7) |

## Execution record (Dec 4)

- **Shipped:** both phases, each deployed on the live server. Phase 1 (the Store takes drafts) was deployed
  Dec 2, with 1.8a the same day. Phase 2 (Lumi finds and proposes) was deployed Dec 4. PRs are in the
  Progress table; the deploys' evidence is in its 1.8 and 1.8a rows and in 2.7's as-built notes.
- **Deviations from the plan as approved:**
  - 1.8's page try used LinuxServer's nginx, not FreshRSS: FreshRSS's first start outlasted the 3-minute
    wait. 1.8a was added (Dec 2, D18): the wait became 10 minutes and ends early on a dead container, and
    FreshRSS's try ran there.
  - From 2.6's sixth review, a wording the claim check misses or misreads is a low, carried to Lumi's
    README and ClickUp; structural findings and regressions are still fixed (Ronnie, Dec 3).
  - 2.7's try used Tautulli, an app the Store had never had, not FreshRSS again (Ronnie, Dec 3). Its
    tests were Lumi's Go tests on the server, not the try suite.
  - 2.7 added `deploy/add-store-drafts.py` (lumi) for the `lumi.yaml` edits install.sh never makes, and
    install.sh starts mcp-store itself, before `lumi.yaml` names it, where the plan had
    `docker compose up -d mcp-store` after Lumi's restart.
- **Left, in ClickUp:**
  - The reviews' low findings and the claim check's known wordings (Lumi's README lists them).
  - `store.status`'s waiting draft, misread at the live try (above).
  - Not planned yet: what the plan leaves out of v1 ("Not yet specified", "Later, out of v1").
