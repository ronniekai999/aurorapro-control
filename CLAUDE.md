# AuroraPro Control: project rules

The AuroraPro server's stack scripts (`server/`) and the Store (`store/`, `cmd/`,
`deploy/`). One Go module at the repo root. Plan: `plans/archive/store-plan.md` (S0 to
S3, done and deployed by Nov 29; its follow-ups are in ClickUp); Store drafts:
`plans/archive/store-drafts.md` (done: Phase 1 deployed Dec 2, Phase 2 Dec 4; Phase 2's
code is in the lumi repo, and here it brought
`store/catalog/testdata/linuxserver-drafts.json` (step 2.1; any later refresh of
LinuxServer's snapshot comes here too); its follow-ups are in ClickUp); container updates:
`plans/pending/container-updates.md` (planned Dec 5; Phase 1 deployed Dec 8, 22:46 Indianapolis;
the Store's programs through #70 are live since Dec 22;
Phase 3's tools are in the lumi repo);
LinuxServer's desktop apps as drafts: `plans/archive/desktop-drafts.md` (done: deployed
Dec 6, Firefox and Chrome run and undone; step 2.1 is in the lumi repo; its follow-ups
are in ClickUp);
tracker: ClickUp (AuroraPro › Lumi › Server).

## Lumi 2.2 update boundary

For single updates the current proposer routes and signed owner policy in
[docs/lumi-updates.md](docs/lumi-updates.md) supersede the original Phase 3
proposal. The proposer has no signing key. Batch updates and infrastructure
entries stay outside this interface.

## Workflow

- Branch from `main`; never commit to it directly. One PR per step or phase.
- Before a PR ships, an independent Opus 5.5 review (extra effort) reads the whole diff
  with the step's acceptance criteria, without the implementer's conclusions. Fix every
  finding above low, then re-review, until the review is clean or lows-only.
- The one exemption: a change that only brings a `server/` file up to date with the live
  server's copy (server to repo, never the other way), proven by the full sha256 of the
  server's file. Everything else is reviewed, docs included, and this file and
  `plans/` always.
- Run `go vet ./... && go test -count=1 ./...` and `bash -n` on every shell script
  (CI does both).
- Ronnie merges; nothing merges without his ask.
- Deploys go in step order, each from merged `main`. When steps that build on each
  other are merged together, `main` may have no commit for an earlier step alone (#15
  carried #14's commits): those steps then share one tarball from the later merge. The
  earlier step deploys only what `deploy/install.sh` doesn't touch, and install.sh
  (which installs the Store's engine, page, units, page route and tile, `stack`, and
  the proposer's user and group with its tmpfiles entry; never the compose files, the
  Caddyfile or `setup.sh`) runs once, in the later step,
  after that step backs up what it replaces.
- Container updates' Phase 1 (steps 1.1 to 1.4, with 1.2b and 1.2c) is deployed: 1.1
  with desktop drafts' step 3.2 deploy (Dec 6), the rest as one on Dec 8 at 22:46
  Indianapolis (Dec 9, 03:46 UTC; the engine unit's last start), from `main` at #56's
  merge (the archive's commit; 28389f0, after the final
  #51 and #54 safety follow-ups), with one backup of the programs (`.bak-u14`) and one
  runbook (`docs/container-updates-deploy.md`, whose section 9 is the plumbing entries'
  first updates). Steps 2.1 (#58, the Updates tab), 2.2 (#68, the tile's count) and 3.1
  (#67, the proposer's update routes), with #60 and the fixes between, are live:
  2.2 since #68's deploy (Dec 21; the `server/` section has the record), the rest by then
  at the latest. #70's fixes to 3.1 (from #67's late review) are live since Dec 22. Of
  Phase 4's checks by hand on the server, ClickUp's 4.2 has the Updates tab and the card
  with its count seen in a desktop browser (Dec 22), not yet on a phone; 4.3, Lumi's
  approvals, isn't recorded yet.
- Each of Caddy, Tinyauth and wg-easy requires its own successful first update
  from the server as root (`aurora-store updates apply <name>`, runbook section 9).
  The engine checks the journal under the operation lock. Only an individual
  root `update` ending `done` for that entry counts. A rollback, settings change,
  saved scan or bulk run cannot unlock it. Until then the engine refuses page
  updates and retries before starting an op and skips the entry in Update all
  even for root. The Updates tab explains the restriction and leaves the entry
  out of its bulk form. Lumi always excludes these three.
  The guard is live since #68's deploy (Dec 21). On a build without it (after a rollback
  to #67's, say), keep those first updates out of Update all and the page by hand.
  On Dec 22 all three still needed theirs (`control-68.sh verify`), and the Updates tab
  showed them up to date. `control-70.sh verify` names the ones that need it now, and so
  does the Updates tab for one with a candidate.
  Tinyauth's health path is fixed on the live engine too (#60: `/api/healthz`). An engine
  from before #60 (Phase 1's and older) asks v3's `/api/healthcheck`, which v5.2.0
  answered 404 on Dec 10 (UTC, as every Dec 10 here): after a rollback to one, hold
  Caddy's and Tinyauth's updates (it refuses both before anything changes) and their
  apply-settings (the runbook's section 11.1): Tinyauth's has no probe first and would
  keep the Store page closed through its 10-minute wait, and Caddy's guard checks stop at
  that 404, so nothing would check that its sites still ask for Tinyauth's login.
- The repo's test scripts (`tests/*.sh`) run in CI or a throwaway container, never on
  the live server: `stack-store.sh` reaches the live engine there (its fake
  `aurora-store` is removed mid-test), and `stack-cards.sh` waits on a hidden Plex
  prompt in a terminal.

## Secrets

- Never commit, print, log or put in a test fixture a real key, token, password,
  password hash or `.env` value. Fixtures use obviously fake values.
- Commands written for Ronnie print names, structure and counts only. Secrets are typed
  on the server or in a web page, never in a chat.

## Store invariants

- The Store page can ask the engine only to review, install or remove (undo) a catalog
  app with validated settings, or to review or install a waiting draft, named by its
  draft id, with validated settings and its two choices (library writes, the stack
  network; Store drafts, steps 1.3 and 1.7: the engine maps the draft id to its App ID),
  or to discard a draft by its draft id (step 1.7: the page offers it for a waiting
  one, and the engine refuses an installed one), or to undo an installed draft
  by its App ID (from its record alone; step 1.4), and, for an app that needs it, its
  first admin's password, typed at install; to read status, activity and the drafts
  (their list, with each one's proposer: Lumi or the command line, never a Tinyauth name;
  step 1.6; an update op without its copies' and folders' record, their names, owners,
  modes and hashes, which only root's answer carries); and to save a key an app's tile
  needs. It reads the update list and Update all runs, checks for updates, and starts
  updates for the entries it displayed. Each update sends the entry's name and the
  displayed running and candidate image IDs. The engine checks those IDs against the
  current state and chooses the image itself. With each review, install, remove,
  discard, tile key or update action it passes the signed-in Tinyauth name for the
  record only (a Check now's is checked and passes the gate, and isn't kept: a check
  isn't an op). It never sends an image, a path or Compose text: the image IDs an update
  sends only catch a stale request, never name an image. The password
  is one secret, sent only for an app whose catalog entry asks for it (`FirstLogin`), and
  only when the engine's review asks for it: its settings folder is new, or holds no
  database yet (step 3.1), or holds one the journal doesn't vouch for (`firstAdminMade`,
  step 3.3), or, for an app whose login file the engine writes (`FirstLogin.Users`:
  Dozzle's, step 3.2), no login file yet. For a database, the newest install that typed
  the password must have had the app say its admin was made (`AdminMade`), else it's
  asked again. A first start stopped before the migration that makes its admin
  (Speedtest Tracker's first) leaves a database without it, which a start without the
  password would make with the app's default one. `AdminMade` is the app's word, not its
  health check's (step 3.4): LinuxServer's init starts the web server even after a
  failed migration.
  So once the first start answers, the engine runs the catalog's `FirstLogin.Made` in
  its container (`docker exec`; Speedtest Tracker's asks Laravel whether a migration is
  still to run, `migrate:status --pending=1`, as its user `abc`; one still running after
  `MadeTimeout`, two minutes, is cut short and fails), and unless the database is there
  and it exits 0 the install is put back before anything starts the app without the
  password. An op records it as `admin_confirmed`; older engines' installs vouch for
  nothing, finished or not (the 3.3 engine's `admin_made` was set on its health check
  with the database there; the engines from 3.4 to before #38 (the live one until Dec 5)
  drop it from an op they write again, while engines from #38 on keep it; nothing reads
  it), so after 3.4's deploy the live Speedtest Tracker's next reinstall asks for the
  password again, and keeps the admin it has, with its password (the op's `admin_again`;
  its done screen says so). A journal deleted or not restored with a backup asks again
  too (the safe side). What the Store says of an admin in a database already there goes
  no further than the journal (3.4's review lows): an install records what its review
  said made that database (`admin_made_by`: `none`, no database yet; `last`, the newest
  install that typed the password, whose review found none; `store`, an earlier install,
  which the newest was asked again over; or `unknown`). An op from an engine before #38
  records no `admin_made_by`, so it never reads as `last`: later reviews read its database as
  `unknown`, a put-back of it claims nothing, and its own done screen reads as it did.
  One of #38's on, put back once its first start, with the password, was under way,
  records that the database stays (`database_left`; its page and log say so, with whose
  password an admin made then has, and so does its error when the app's check failed on
  a first install). Reviews, done screens, the app's Installed panel and `stack review`
  name the login as the admin's only for `last` or `store`: for `unknown` the admin may
  be one the database held before. The page never shows, logs or keeps the password or a
  tile key (a refused one is drawn again with its field empty), and a review names them,
  never their values. Where each secret is, and nowhere else (never in a log line, an
  op's record or log, an error, or a compose file, which names them only as
  `${STORE_TILE_KEY}` or a `FILE__` path):
  - An app's generated key (`KeyVar`, Speedtest Tracker's `APP_KEY`):
    `apps/<app>/secrets/app_key` (the folder root's 0700, the file 0600, one value
    with no line break), mounted read-only into its container at
    `/run/store-secrets/app_key` (the long form with `create_host_path: false`, since
    step 3.3: a missing file stops the container instead of coming back as an empty
    folder Docker makes; a compose file from before keeps the short form until the
    Store next writes it), whose `FILE__APP_KEY` names it; LinuxServer's init
    reads it, as root, into the container's environment at every start (the app needs
    it). `docker inspect` shows the path only.
  - The first admin's password: `apps/<app>/secrets/admin_password` (0600), mounted
    and named by `FILE__ADMIN_PASSWORD` for the app's first start only: once the app
    says it has made its admin, the engine starts it again without them, so no running
    container has it. The file is kept, like the folder.
  - Dozzle's login (step 3.2; Ronnie, Nov 29): no copy of the password at all, only its
    bcrypt hash (`golang.org/x/crypto/bcrypt`, cost 11; pinned in `go.mod` and `go.sum`,
    as the module's other outside dependency, `go.yaml.in/yaml/v3`, is: container updates
    read compose files with it), in `APPDATA/dozzle/users.yml`, root's
    0600, in a settings folder the engine makes root's 0700 (Dozzle runs as root). The
    engine writes it through the folder opened without following a link, before
    Dozzle's first start, only when it isn't there; a kept one is used as it is, and the
    review fails while the folder or the file isn't root's alone. bcrypt reads 72 bytes,
    so that's the password's longest there. A failed first install removes it, and only
    a file it wrote: one that turns up between the review and the write (`O_EXCL`
    refuses it) takes the undo off the journal again (step 3.3). Dozzle's login has no
    rate limit of its own: any program on the server can try passwords at
    127.0.0.1:9988, slowed only by bcrypt, so its password should be a long generated
    one (the Store enforces 12 characters).
  - A tile key (Bazarr's, read from its settings; Speedtest Tracker's, typed):
    `apps/<app>/.env` (0600), and the container's `homepage.widget.key` label, where
    Homepage reads it. Labels are in both proxies' container lists: Homepage's, and
    the monitoring one's, which answers every program on the server.
  - The journal's backup copies (`/var/lib/aurora-store/journal/<op>/backup/`, root's
    0600 in 0700 folders) of any of these files an op changed.
  - An update's database copies (`/var/lib/aurora-store/journal/<op>/copies/`, root's
    0600 in 0700 folders, from container updates 1.2): its entry's listed files, or a
    draft's whole settings folder (a desktop's without `.cache`), as they were before the update, with whatever keys
    and password hashes the app keeps there; removed by rule 7 a week after the op ended.
  Each of these stays when the app is removed (undone); a failed first install puts
  back the new key too, unless the app had made its database with it, when it's kept.
  (The socket also answers `recover` and `abandon`, and the drafts' `propose` (Store
  drafts, step 1.2), to root only, for the command line; the page never offers them. Lumi
  proposes and lists drafts over the proposer's socket, below.) Only
  Ronnie's Tinyauth name may use the page (Tinyauth must have local users only: an OAuth
  or LDAP login can carry the same name), but for the dashboard tile's public counts (below),
  and it listens only on a socket that Caddy alone can open.
- The engine's socket is root:aurora-store 0660 (root's alone if the group is missing),
  and the group has the page's user only. The engine reads each caller's uid with
  `SO_PEERCRED`: root may call every route; the page's user (`aurora-store-page`,
  resolved at start) only the routes `store/api` marks for the page (catalog, groups,
  installed, review, install, remove, tile key, ops, activity, drafts, discard, and from
  container updates 2.1 the update list, check, apply and update-all), so a new
  route is root's until it's marked; any other caller nothing. It answers the page only
  while Tinyauth has local users only, which it checks by setting names (never values) at
  its start, every hour, within a minute after any check that couldn't tell, before and
  after a Tinyauth update, after its put-back, and after apply-settings or `settings_up`
  (container updates 1.3). The page stays closed during each Tinyauth container change
  and put-back. Ordinary checks cannot reopen it during that time. A failed put-back
  keeps it closed pending recovery or abandonment, including across an engine restart.
  An unreadable journal also keeps the page closed until a later recovery can read it.
  The engine also checks
  right before a page install, remove, discard, tile key, update check, update or Update
  all (on its own lifetime and bound;
  only a check that found local users only lets it run): an OAuth or LDAP setting, a
  config file, or no answer from Docker means 503 `page_off` for the page. Each op
  records who started it (`engine.Who`): root, the page with the Tinyauth name it
  passed (1 to 64 letters, digits and `._@-`, refused otherwise), or, from container
  updates 3.1, Lumi with its owner's Discord id and the approval's id, for the record only.
  No log line carries that name, and no page shows it (the Activity tab says only "Store
  page", "Command line" or "Lumi"); `aurora-store status <op>` on the server is the one place
  it's shown. The name a Discard passes is kept in the draft's file alone
  (`discarded_by`, root's 0600), shown nowhere: no listing, page or log line has it.
- The proposer's socket (Store drafts, step 1.5; D3), for Lumi's mcp-store:
  `/run/aurora-store-propose/propose.sock`, root:aurora-store-propose 0660, in a folder
  systemd-tmpfiles makes at every boot, before Docker, so mcp-store's mount never holds a
  stale one (`/etc/tmpfiles.d/aurora-store-propose.conf`: `/run/aurora-store-propose`,
  root:aurora-store-propose 0750). The engine only makes the socket inside it, and opens
  it only when the `aurora-store-propose` user and group are there (install.sh makes
  them: a system user in its own group alone, and nobody else in that group) and the
  folder is tmpfiles' own (not a link, root's and that group's, 0750). It answers that
  user's uid alone, never root (which has the main socket) or 65532, and nine routes on
  a positive list (`ProposeRoutes`): the catalog (its App IDs and the names a draft can't
  take, none of its text), what's installed (App IDs only), propose (recorded as Lumi's)
  and the drafts list; the cached update list (app IDs and states, the last check's
  time, when another may be asked for, and whether one is running or was partial); and,
  from container updates 3.1 (`docs/lumi-updates.md`), a check, a preview, an apply of one
  entry, which needs the owner's signed approval and root's
  policy file (`/var/lib/aurora-store/lumi-updates.json`; without it every apply is
  refused; the server had none on Dec 22), and a lookup of an approval's
  op. No batch, and no preview
  or apply of Caddy, Tinyauth or wg-easy. Whatever the proposer sends, an apply without a
  genuine, fresh, unused approval, or with one that can't start (an op not finished, the
  day's two), and a check asked too soon, are refused before the engine's one-op lock is
  taken (and everything is checked again under it): held in a loop, that lock would answer
  root and the page "busy". Lumi's checks also wait 15 minutes from the end of its own
  last one, even one that failed at its first reads (a person's needn't).
  The policy file counts only as a plain file of root's, not a link, with no permission for
  group or others and at most 4 KiB. A genuine approval refused before anything changed is
  in the engine's log once (twice if it was busy first), with the reason, never with the
  owner's id or the approval's; one the engine can't tell from a forged one (the list or
  the policy changed since its card), or used already, isn't logged. Every other route of the main socket,
  and any other path or method, is refused there (`OPTIONS *` too). A HEAD of its four GET routes is answered as the GET,
  without the body. It has read and write timeouts and takes at most 4 connections at once
  (each connection's caller is still read with `SO_PEERCRED` through that cap; a failed
  accept gives its place back). install.sh checks, last, that it answers the proposer
  (`runuser -u`) and refuses root; CI calls it as another uid over a real socket
  (`TestTheProposerIsAnsweredOverARealSocket`).
- A draft (`catalog.Draft`, read by `DecodeDraft`, which refuses any other field) carries
  only LinuxServer's name for its image (never hex digits alone, which Docker can read
  as the start of a container's or image's id, and no catalog app's ID is either:
  Ronnie, Dec 8; the rule is `CheckDraft`'s, for names newly chosen: a record or the
  update list is read as it is, so `ValidID` takes such a name, and a waiting draft
  kept before is refused at review and install and can only be discarded), its summary, categories, version and build date,
  one port, the container paths it mounts from the Store's own table, what it left out,
  and, from desktop drafts 1.1, `desktop` (one of LinuxServer's desktop apps: its port
  is then 3000 or 8080, the HTTP one of LinuxServer's pairs) and `shm_mib` (shared
  memory, 64 to 2048 MiB, for a desktop only, written as compose's `shm_size`). Every
  value is checked (`CheckDraft`), and the rest is the engine's (`Draft.App`): no
  setting, secret, device, capability, security option, sysctl, network, second port, or
  choice beyond the review's two. `desktop` is the proposer's word: it decides the
  port rule, whether `shm_mib` may be set (2 GB at most either way) and the review's
  wording, never a safety control.
- The page (`aurora-store-page.service`) runs as its own system user, in its own group
  and aurora-store only, sandboxed (no network, no capabilities, writes nowhere). Its
  socket is systemd's (`aurora-store-page.socket`): `/var/lib/aurora-store-page/sock/
  page.sock`, root 0600, in a folder that stays root's (0755) and only Caddy's
  container mounts (read-only), so Caddy must run as root. Its settings (allowed
  names, the forms' key) are `/etc/aurora-store-page/settings`, root 0600, handed over
  by `LoadCredential`; never print them. Every response it writes forbids framing (the
  route adds the same to Tinyauth's and Caddy's own), every request needs one allowed
  `Remote-User` and no `Remote-Sub`/`Remote-Groups` (which the route refuses too; both
  are left out when empty, so the engine's settings check is the one that holds), and
  anything but GET and HEAD needs the page's Origin and its token. A GET never changes
  anything.
  The one exception to these header checks: `GET /api/summary`, exactly that path as sent
  (no other case, escape or slash; a query is ignored, though the route lets none
  through), and `HEAD` the same (Go's mux
  serves a GET route's HEAD, so the page answers it identically, without the body).
  The public tile gets only numeric counts, for example
  `{"installed":4,"catalog":6,"updates":0}`. The page reads the saved list with
  `GET /v1/updates` and counts entries in state `update`, including entries that
  cannot be updated from the page. A saved check with no updates gives zero.
  Before the first check or if the optional read fails or times out (one second),
  the page omits `updates` and returns the installed and catalog counts. A new
  check in progress leaves the previous saved count available. No check starts
  from the tile. Concurrent requests share one refresh every 30 seconds, including
  partial results and fixed 503 responses if either required count fails.
  Every other method and path keeps every check. Its route
  (`deploy/store.caddy`) lets exactly `GET` of that path past Tinyauth, after dropping
  the browser's `Remote-*` and `Connection` and with every cookie dropped; HEAD and
  every other method go to Tinyauth. The matcher also needs the request-target exactly
  `/api/summary` as sent (`{http.request.orig_uri}`), since Caddy's `path` alone also
  takes other cases, escapes, doubled slashes and dot segments: those, and the path with
  a query, go to Tinyauth (pinned by `TestTheRouteThroughARealCaddy`).
  Its Referrer-Policy is `same-origin`, in the header and each page's `<meta>`, never
  `no-referrer`: under that a browser sends `Origin: null` with the page's own forms,
  and it refuses them all (the 2.2 deploy found it). `store/page/browser_test.go` sends
  them from a real browser; CI runs it in Chromium. No form may carry
  `rel="noreferrer"`: Safari then sends `Origin: null` too, but Chrome still sends the
  page's Origin, so the browser test can't see it and only the regex test
  (`TestThePagesLetTheirFormsCarryTheirOrigin`) guards it.
  From container updates 1.2c, the page names the engine's `update` and
  `apply_settings` ops in their own words (Activity, an op's page, the busy and
  attention notices), and its op links take their ids. From step 2.1 its Updates tab
  offers updates; it never offers apply-settings. A refused update shows the engine's
  fixed words alone (`ReasonRefused`, `engine.RefusalWords`), never an error's own text,
  which can name a path; the engine's log keeps the whole refusal (`logRefusal`), never
  who asked. An op of an
  update list entry the catalog doesn't have (the stack's sonarr, plex) has its page
  found by the op itself (`entryOpApp`: the op's app is the entry's name), not by the
  update list. The engine saves an update's
  first error and any failed-candidate mark before its put-back's first undo. A failed
  save is logged and the put-back continues. The status API marks the put-back as
  active while it runs, so the page and its poll can name it even if the save fails. A
  failed put-back whose new version ran before its copies were complete
  (`NewRanUncopied`) gives `aurora-store abandon`, as its error does, never recover.
  From 1.4, an update that was part of an Update all run says so in Activity and on its
  page; a run has no line of its own. From step 2.1 the Updates tab shows a run at
  `/updates/runs/<run id>` (read with `GET /v1/ops/<run id>`); a run's id on an app's op
  page is still a 404.
- On the server the engine writes only: `/opt/mediastack/apps/<app>/`,
  `/opt/mediastack/caddy-apps/<app>.caddy` (and the scratch folder
  `caddy-apps/.aurora-store-check/`, 0700, during a review, removed after),
  `APPDATA/<app>` (created, never deleted), Docker's image store (from container updates
  1.1: images it pulls, its own `aurora-store/candidate:<entry>` tags, and the images
  those tags named, removed only as the next paragraph says), its own state in
  `/var/lib/aurora-store/`
  (journal, backups, review scratch, and `drafts/`: each a proposed draft, root's 0600,
  never changed once kept but for a discard mark), its socket in `/run/aurora-store/`, and
  the proposer's socket in `/run/aurora-store-propose/` (the socket only: tmpfiles makes
  the folder). From container updates 1.2, an update (below) also: tags images with its
  own `aurora-store/rollback:<entry>-<op>` (and `-ref`) tags and moves the entry's own
  tag (a put-back moves it back, and for an update to another reference that named no
  image before, untags that reference: on the containerd store that also takes the
  candidate's digest reference in the same repository, the image staying under its
  candidate tag); stops, starts and recreates that entry's containers in their project (compose for
  its services alone, behind the dry-run guard; from step 1.2b, apply-settings too), for
  Caddy's update (from step 1.3) runs its config's validate in a one-off container of
  the stack's project (`compose run --rm`, which Docker removes when it exits), and, in a put-back, removes a stopped
  container not made from the rollback image (or a stopped self-updating one, Plex's,
  that the pass restored) before compose makes it afresh, and a
  container compose's cut-short recreate left under its temporary `<12 hex>_<service>`
  name in the entry's project that never started (by full ID, without volumes or force).
  Apply-settings' `settings_up` can also remove one. When it has verified that the
  trusted Compose project supports a raw start, it can stop and start the entry's
  verified containers by full ID. A
  week after the op ended (rule 7), removes its rollback tags by name and an image they
  alone held; in the entry's settings folder (the host folder mounted at its
  row's settings path, under `APPDATA`), restores database files with their recorded
  owner, group and mode (each written first as `.aurora-store-restore-<random>` beside its
  place, then renamed over it: an engine killed in between leaves that file, a copy,
  partial if it was killed mid-write, for a person to remove), makes again a folder the new version removed (with its
  recorded owner, group and mode) and sets one still there back to them when the new
  version changed them (a folder under the settings folder that a copied file was in,
  the op's log saying what it had left; the settings folder itself isn't recorded, so
  it's left as it is), renames aside each file it replaces
  (`<name>.aurora-store-<op>`, kept; a name too long for that keeps what fits of its start,
  then `~` and 8 hex of its hash, and on a filesystem with shorter names, 8 hex of the
  name's hash, the mark and 8 hex of the op's), and makes and removes one empty
  `.aurora-store-check-<random>-a` file, renamed to `-b`, in that folder and in a listed
  file's folder on another filesystem (rule 4.1; an engine that dies between leaves it,
  and the next check in that folder removes any empty one); and keeps
  the database copies in the op's journal folder (`copies/`) and scratch overrides in
  `updates/`.
  Never the main Caddyfile, `docker-compose.yml` or `.env`.
- Container updates (`plans/pending/container-updates.md`), from step 1.1: the update
  check (nightly at 03:17 in Indianapolis, or `aurora-store updates check` or, from
  step 2.1, the Updates tab's Check now, over `POST /v1/updates/check`, at most every
  15 minutes, or, from 3.1, Lumi's over the proposer's socket) changes no container. It
  holds the
  engine's one-op lock while it runs, so an install, review, remove, discard, tile key,
  recover or abandon asked meanwhile answers busy (with nothing in Activity: a check isn't
  an op), and it doesn't
  run while an op wasn't finished or put back (`ready()`). It reads each listed container
  (`docker inspect` of its name, its image reference, its image id, whether it runs, and
  compose's config-hash label alone, never its environment or other labels; from step
  1.2, of Plex's environment its `VERSION` alone, picked out by Docker's own template, for
  the list's note when it isn't `docker`; from step 2.1, each entry's running and
  candidate image's build date, in one `docker image inspect` of `.Id` and `.Created` by
  image ID alone, for the Updates tab, a date it can't read left out; and, for an
  entry reading update or failed last time whose update copies its whole settings
  folder (a draft's, AutoKuma's), that folder's size, walked read-only as rule 4.1 walks
  it and within its 20 s, marked `too_big` over 2 GiB, which the tab shows with no
  button, the update's own rule 4.1 still deciding; an op's own reread of its entry
  measures it again), and runs compose's
  `config --format json <service>` (read in memory for that service's image only: the
  JSON holds `.env` values, never logged, kept or shown) and `config --hash` (with a
  scratch override in `/var/lib/aurora-store/updates/`, removed after) in its project.
  In a project the engine didn't write, compose runs only when its folder, compose
  files, `.env` and the env files the list knows (the stack's `wg-easy-init.env`) are
  root's alone, every folder above it is root's and not a link (one others may write in
  only with its sticky bit, so nobody can swap the project folder in between), and every
  env file its compose files name is `.env` or one the list knows. The engine reads that from the compose files itself, decoding them as compose
  does (`go.yaml.in/yaml/v3`: tags, anchors, aliases, merges and escapes resolved) and
  looking at every key of the result (a key a merge overrides is dropped first, as
  compose drops it, so this rests on the two agreeing; compose v5.7.0 did, and from step
  1.2 a real test runs every form the env-file test has through compose 5.8.1, which
  reads no env file the engine's reading misses): a project whose compose files name another env file, use
  `include`, `extends` or `label_file` anywhere, hold several documents, or are over
  1 MiB gets no compose run at all: the entry reads `not root's`. It fails closed, so a
  harmless form there (`develop.watch`'s `include`, say) needs the list or the file
  changed. A project folder, a folder above it or a required compose file that
  isn't there reads `unreadable`. The Store's own projects
  (`apps/<id>`) are the engine's. It asks the registry through the Docker daemon's own
  socket (`GET /distribution/{ref}/json`), and pulls a newer image by its digest under
  the engine's own tag, `aurora-store/candidate:<entry>`. It never moves an app's own tag.
  For an unchanged reference with no failed mark, two image IDs can be the same
  runnable build (Caddy's Windows-only index change on Dec 13). The check asks the
  daemon for the candidate's manifests by immutable ID. Its one available native
  image must match the manifest Docker actually used for every service in the entry. Missing or ambiguous
  metadata retains the ID comparison. An equivalent tag pulled outside the Store
  still gets a registry check. After candidate cleanup, equivalent_index and
  equivalent_manifest avoid a repeat download only while the reference, running
  image, local manifest and registry index still match. Apply and recovery keep
  their exact ID checks. A deployment needs a fresh check to refresh existing offers.
  It writes `/var/lib/aurora-store/updates.json` (root's 0600; one it can't read stops
  every check until a person fixes or removes it, since it holds the failed-last-time
  marks), and removes only its own candidates: their tag by name, never forced, then,
  when no tag names that image (its `RepoTags` but for the digest references the
  containerd store lists there too: counted whole, an image known only by its digest
  would never read untagged there) and no container uses it, its digest references by name
  (`repo@sha256:...`; a pull by digest keeps an image after its last tag goes), only while
  they're all in one repository (an image someone also pulled under another name stays),
  each right after reading its tags again, never the image by its id. On Docker's classic
  image store removing a reference never takes a tag; on the containerd store (Docker
  29's default for new installs) it also takes every tag of that same repository naming
  the image (moby's `getSameReferences`), so one added in the moment between that last
  read and the removal would go with it; another repository's (the Store's own candidate
  tag among them) never. The candidate tag is taken off by name before it names a new
  candidate, so an image it alone named goes with it when nothing uses it. A pinned
  entry's candidate from before it was pinned goes the same way, but for an image read
  whole as having the pin's digest, which keeps its candidate tag and record (one whose
  digests can't be read keeps its tag, and the record unless the tagged one keeps it);
  its failed-last-time mark stays, and still holds if that image comes back on the app's
  own tag. A Check now that fails at its first
  reads (`updates.json`, the list) spends no 15 minutes. An image a pull or build
  outside the Store put on an app's tag becomes its candidate (the plan's rule 2) and
  goes the same way once it's replaced or the entry is current and nothing else names
  or uses it: removing the Store's tag deletes an image that tag alone named. From step
  1.2b (Ronnie, Dec 7): when the image on an entry's tag is the one marked failed last
  time, the check still asks the registry, and offers (downloads and tags as the
  candidate) the image it names when that's neither the failed image nor the one
  running. A failure mark can be a registry digest or the image ID. Any initial doubt
  (no registry answer, no room, a read that fails) leaves it failed last time.
  While that tag still names the failed image, its mark stays beside the offered image,
  so a later check offers what the registry names then (the same fix, not downloaded
  again, or a newer one, which replaces it), never the failed image; one that finds the
  registry naming the failed image or the running one withdraws the offer (the fix goes
  as a replaced candidate does) and reads failed last time again; and a check in doubt
  (the registry silent, a read or download that fails, no room for a newer one) reads
  `unreadable` with the offer, its tag and its mark kept (PR #49's review). Once a fix
  has been offered, any move of the app's tag off the failed image (an update to the fix
  that ends done, a pull outside the Store of the fix or of anything else, or the fix's
  update put back, which tags the running image back on) leaves the failed image named
  by its digest reference alone, which nothing of the Store's removes (a known leak,
  rare; PR #49's review). And an entry that has read `missing` or
  `stopped` (either) for over a week (`since` in `updates.json`) has its candidate tag
  taken off and the image removed as above, and a recorded candidate the tag no longer
  names too, at any check (Plex's after `stack remove plex`; a pinned
  entry's too, which compose pulls again by its digest when it next makes it); its
  failed-last-time mark stays. From step 2.1 the page reads `GET /v1/updates` too (the
  Updates tab).
- Container updates, from step 1.2: an update is an op (kind `update`) of one entry, asked
  by root (`aurora-store updates apply <name>`) or, from step 2.1, the page's Updates tab,
  over `POST /v1/updates/apply` (or, from 3.1, Lumi's signed approval over the proposer's
  socket: `docs/lumi-updates.md`), with the running image and candidate ids the caller read
  from the update list. Caddy, Tinyauth, wg-easy
  and the monitoring entries update from step 1.3, with the probes below. Rule 4.1's
  checks (no container name or image reference Docker could read as the start of an id,
  lowercase hex alone, since Docker falls back to an id's start for a name it doesn't
  find; the ids still the list's, every container on that image, the candidate tag,
  rule 9's root's-alone check, settings unchanged, the app answering, the copies' paths,
  a test rename and room, all within 20 s, the folders' walk included) refuse before
  anything is journaled or changed. Room is counted by filesystem (`st_dev`) for each
  listed file's folder, a mount inside a settings folder included (Plex's `Library` on
  another disk), added up where files, the pair's folders and the journal share one;
  a restore's own check (rule 5.1) adds up what it writes across a pair's folders
  before any is written. A bind mount shares its filesystem's `st_dev` (exact on the
  server's ext4); a btrfs subvolume or ZFS dataset has its own while sharing its pool's
  space, so there room would be counted short (the plan's rule 4.1). The dry-run
  guard (`docker compose up -d --no-deps --dry-run`, before anything stops and before
  each compose a put-back runs) refuses unless every line is one `dryLineRE` pins (the
  lines of compose 5.8.1, the server's version on Dec 6; a real-Docker test sees each):
  any warning refuses, a changed network or an orphan container in the project (stopped
  or running) included. It asks `docker compose version --short` first and refuses
  anything but `5.8.1`, so a compose upgrade refuses every update, and every compose a
  put-back runs, until a reviewed PR pins the new version's lines. Every compose up of an update or a put-back, and its dry run, ends
  `--pull=never`: compose never pulls then, whatever a service's `pull_policy` says.
  After the recreate each new container must be made from the candidate (a tag moved
  meanwhile is put back, the candidate not blamed). A Store app whose catalog has
  `FirstLogin.Made` (Speedtest Tracker) answers its update's probe only with its
  database there and that check passing, as an install's first start must. A put-back
  first removes what a cut-short compose recreate left (compose 5.8.1 makes the new
  container as `<old id's first 12>_<name>`, then removes the old and renames it; its
  dry run names that container, so the guard would refuse every put-back): one in the
  entry's project that never started; one that has run stops the put-back,
  `rollback_failed`, for a person. A put-back for something other than the image (the
  guard, a crash, a stop) leaves the list's reason unless it has its own, and a
  candidate that failed before reads `failed last time` again. A put-back that recover
  runs, for an update that got past `tagged`, first stops the entry's running containers
  (and starts them again after): a stop a killed or stopped engine, or its compose, had
  under way goes on in the daemon and would otherwise kill the app once the op reads
  `rolled_back`. When a container was made from another image before the update's copies
  were complete (someone's `stack update` or `compose up` mid-update), the put-back
  starts nothing (Ronnie, Dec 7): the old version never opens files the new one may have
  migrated, so it stops the entry's containers, leaves the tags as they are (the
  reference still names the new image, the rollback tag the old) and ends
  `rollback_failed` for a person, who abandons the op and keeps the new version or puts
  back their own backup. The engine's own start puts back an update it went down
  during, but leaves one that already ended `rollback_failed` as it is, for `aurora-store
  recover`: its pass would stop the app and, for Plex, restore its copies over whatever
  it wrote since. The update list must never hold a locally built image (Ronnie, Dec 7):
  on the containerd store it reads as the registry's, so the check would offer the
  registry's image over it (no listed entry runs one; Lumi's aren't listed). `aurora-store status
  <op>` shows the version a self-updating entry ran before its update (Plex's, to pin
  `VERSION` to) and what a whole copy left out (not a plain file); the op's log says
  the version, and only how many were left out. The
  rename check runs once on each filesystem a listed file is on (a mount inside a
  settings folder included), and renames to a name not there (one there gets EEXIST
  from the kernel before the filesystem is asked, so it can't tell a FUSE or NFS folder
  that refuses `RENAME_NOREPLACE`). A restore leaves a file alone only when its bytes, owner, group
  and mode all match its copy. The put-back (one undo, `put_back`) restores, tags the old
  image back and brings the old containers back, never restoring over what the old
  version wrote since it came back unless `aurora-store recover --restore-again <op>`
  asks; it can't close three moments: between its last check of a stopped container and
  `docker rm`, and, for one with an anonymous volume, between its last check and
  compose's own stop (rule 5.3), and the instant between rule 4.6's last check that the
  old version is still stopped and the update's own recreate: what an outside start of
  the old version writes then, a put-back's first pass restores over (it's in the
  set-aside file). A failed restore leaves the app stopped and the op
  `rollback_failed`, its tag where the passes left it (on the new image until a pass has
  retagged it, on the old one after) (stopped across a daemon restart only
  under `restart: unless-stopped`, as every service in `server/` and every Store app has;
  one with `restart: always` would start again then): never start it by hand; run
  `aurora-store recover` (`POST /v1/recover` answers once it starts; `GET /v1/recover`,
  root's, gives the last recover's end and problems). The journal's database copies
  hold what the apps keep there (API keys, password hashes; wg-easy's WireGuard private
  keys, from step 1.3): root's 0600 in 0700 folders, never logged; rule 7 removes
  them and the rollback tags a week after the op ended, never for one running,
  `rollback_failed` or abandoned. Files a put-back set aside stay until someone removes
  them. `stack update`, `setup.sh`, `stack install` and `stack remove` take no Store
  lock: never run them while a Store op runs or one is `rollback_failed`, or an Update
  all run is open (`store_idle`, container updates' runbook step 0.1). CI's
  `real-docker` job runs the
  scenarios against real Docker: the server's 29.10.2 (Docker's static binaries, by
  their published sha256, in place of the runner's own under its systemd units, the
  job checking the daemon's version and its containerd's and runc's) on the
  containerd image store, compose 5.8.1, disposable registry:2 containers, the scratch
  daemon's built-in BuildKit through buildx, and bindfs. A Docker upgrade
  on the server moves that pin with it. The tests' clean-up removes only what they
  made (their own compose projects' containers, and images by this run's label).
- Container updates, from step 1.2b: apply-settings is an op (kind `apply_settings`) of
  one entry, asked only by root (`aurora-store updates apply-settings <name>`,
  `POST /v1/updates/apply-settings`; the page and Lumi never offer it), for an entry
  that reads `settings changed` (rule 3). It makes the entry's containers again in one
  `docker compose up -d --no-deps <its services> --pull=never --no-build --no-start`,
  with the scratch override naming the original reference. The effective project name
  must match the original containers and is passed as `--project-name` to the guard and
  recreate. Services with `pre_start`, `post_start` or `use_api_socket` require Compose
  startup and are refused, including in recovery. It checks each container's
  Compose service, project and working directory, original reference and immutable image ID
  before using `docker start` with the full container ID. A container made from a tag that
  moved to another image during recreate stays stopped. The op then waits for the probe.
  Its checks refuse before anything is journaled, its dry-run guard's
  included (a container missing or stopped, settings unchanged, rule 9, and a reference that no
  longer names the image the containers run, which would bring that image in with no
  copies). It copies nothing and keeps nothing to put back: its one undo, `settings_up`,
  pushed in the save that records the op (one saved earlier, by the op's start alone,
  ends `done` with "its settings weren't applied"), first removes what a cut-short
  recreate left under compose's temporary name when it never started, as a put-back does
  (one that has run is left and named: compose's dry run names it, so the guard refuses
  until a person removes it), then runs the same guarded recreate, checks, start and
  probe. Recovery checks the project and startup options before removing a temporary
  container or recreating anything. For a journal without a recorded project name it
  infers the name only when a surviving container predates the operation and matches
  the original image and expected service and working directory. If the guard or recreate fails, `settings_up`
  starts only verified stopped containers for a project whose trusted Compose config
  supports a raw start. A failed probe, live or in recover, and
  anything that keeps `settings_up` from bringing a container up produce warnings. The op ends `done`,
  never `rolled_back` or `rollback_failed`, so it never locks the Store, and the new
  settings stay. If Compose can't run, recovery and a live failure of a pair first
  settle any stops still in progress by stopping the verified running containers by
  full ID, then start the verified stopped containers. A live failure of one service
  only starts a verified stopped container. The op names any temporary container left
  behind and says how to finish by hand. A temporary container holding the old
  container's anonymous volume is preserved. The warning gives the rename and start
  steps when it has the expected image, or tells the operator to recreate from the
  original image while keeping the volume. Apply-settings refuses while a temporary
  container is present and names it so the operator can resolve it. The op refreshes
  or adds the cached entry without advancing the last full check. An engine stop can
  cut the refresh short and leave the cache for the next check.
- Container updates, from step 1.3: Caddy, Tinyauth, wg-easy and the monitoring entries
  update and apply settings too. wg-easy's probe is its web port's front page on the
  address Docker publishes (127.0.0.1:51821; a redirect to its login answers); the
  monitoring entries' is running without a restart for 60 s. A put-back of AutoKuma
  after its new version may have run warns that any monitors it deleted can be made again
  from its files, and deleted monitors lose their history. Caddy (rule 4.5): before
  anything stops, the live config is validated using the recorded candidate's immutable
  Docker image ID while the old Caddy runs. A scratch override passes that ID to
  Compose. The command is setup.sh's `caddy validate --config /etc/caddy/Caddyfile --adapter
  caddyfile` in the image's own shell (`docker compose run --rm --no-deps -T
  --pull=never --entrypoint /bin/sh caddy -c` with `validateScript`; its output never
  read or logged), which turns caddy validate's refusal, its exit 1, into 86 (Ronnie,
  Dec 8): compose's own errors exit 1 too (no daemon, no such image or service, a file
  it can't read, a container it can't start, an image with no `/bin/sh`) and the docker
  CLI's 125 to 127 (compose 5.8.1, measured Dec 8), while compose hands a container's
  status through as it is. On refusal the same command uses the recorded old image ID.
  After a pass, the engine checks that the service's tag still names the validated
  candidate. It stages the recreate under the original reference with `--no-build`
  and `--no-start`, verifies the project, service, reference and immutable image ID,
  then starts by full container ID. Projects requiring Compose startup are refused.
  The journal records Caddy's original Compose project. The put-back uses the same
  staging checks with the recorded old reference and image. If the tag moves during
  the put-back, the unexpected image stays stopped for the next recovery attempt.
  A validation refusal puts the update back
  with nothing stopped. The entry reads
  `failed last time` when the old image passes and `update` ("Caddy's config doesn't
  validate") when both refuse. Each validate gets 2 minutes (`ValidateTimeout`) and an
  engine stop cuts it short; only 86 is a refusal: a validate cut short, not run (no
  exit status), or ending with any other status (compose's 1, another of caddy's, the
  shell's 127 when the image has no caddy) can't tell, and is put back with nothing
  stopped and the entry `update` with those words, never `failed last time` (or, once
  the engine is stopping, put back for the stop). Docker removes the one-off container
  when its command exits (compose sets `AutoRemove`), also after compose itself was
  killed (an engine killed mid-validate, or a validate cut short), which leaves it
  running until then. It troubles nothing meanwhile: compose's dry run doesn't name a
  one-off, whether the service is up to date or to be recreated (compose 5.8.1 on Docker
  29.9.3, checked Dec 8; `TestARealCaddyValidateRunsInAOneOffContainer`), and an engine
  killed mid-validate leaves the op at `tagged`, whose put-back runs no compose while
  the old Caddy runs as it was. Caddy's probe is the Store tile's route through Caddy on
  the host (`https://store.<DOMAIN>/api/summary`, any HTTP answer: the page's, its fixed
  503 included, or Caddy's own 502), and once it answers the update is judged by the
  guard checks: Tinyauth answering on 127.0.0.1:3010 first, then
  `https://store.<DOMAIN>/`, `/API/SUMMARY`, `/api/summary?x` and
  `https://<DOMAIN>/sonarr/`, each asked as a browser would and answered by Tinyauth's
  login for that host and path (`system.HTTP.Guarded`, an install's address check). The
  Store page's route has its `forward_auth` inside an explicit `route`, so its order is
  fixed; the stack's domain's (`forward_auth @tinyauth_admin`, a matcher-scoped one
  ahead of its `handle` blocks), DASH_HOST's, VPN_HOST's and every Store app's route's
  run first only by Caddy's default directive order, which `/sonarr/` stands for
  (Tinyauth answers it before anything is proxied, whether or not Sonarr runs), so a new
  Caddy that changes that order or its matcher handling fails there. Tinyauth's probe is
  its health path (`/api/healthz`, Tinyauth's from v4 on; v3's `/api/healthcheck`, which
  engines before this fix asked, answers 404 on the live v5.2.0) on 127.0.0.1:3010, the
  Caddyfile's `forward_auth` (it runs on the host network and publishes no port); once
  it answers, the guard checks, then the Store page's local-users check (`store/api`'s
  gate, which `cmd/aurora-store` hands the engine before its start-up recover,
  `Engine.Gate`), against what that check said before the update: on before and off after (an OAuth or
  LDAP setting, or a config file the new version reads, which the gate's check can't
  read: `store/api`'s `ConfigFileError`) fails it. On before and can't tell after puts it
  back without marking the image. The gate comparison allows off or can't tell before.
  When a dependency stops answering during guard checks, the update puts the old image
  back and leaves the entry `update` with the reason. A put-back's probe is the summary
  route alone (Caddy) or the health
  path alone (Tinyauth), so an outage of the other never turns it `rollback_failed`, and
  a Tinyauth put-back runs the page's check once more, whatever it ends with, so the
  failed version's answer doesn't keep the page off for an hour. Rule 4.1 asks Caddy
  what its update will (Tinyauth, the summary route, the guarded addresses) and Tinyauth
  its health path; a Tinyauth update is refused when the engine has no gate.
  Apply-settings of Caddy or Tinyauth runs the guard checks, and for Tinyauth the page's
  check (handed to the gate), as warnings. Updating Caddy or Tinyauth cuts the Store
  page's connection for a moment (Tinyauth asks for a login again); the op runs on.
- Container updates, from step 1.4: Update all is a run (`update_all`), asked by root
  (`aurora-store updates apply --all`) or, from step 2.1, the page's Update all, over
  `POST /v1/update-all` (with each entry's running and candidate ids as the caller read
  them; 202 with the run's id), that starts one `update` op per entry, in the list's
  order (the Store's apps, the
  media apps, monitoring, then Caddy, Tinyauth and wg-easy), each journaled and put
  back on its own (`Op.Run` names its run). A run isn't journaled: its record (`{id,
  kind, state: running|done|stopped, started, ended, entries: [{entry, op, outcome,
  reason}]}`) is in `updates.json`'s `runs`, kept a week after it ends as its ops'
  copies are, and `GET /v1/ops/{run id}` answers it on the main socket (not the
  proposer's: Lumi starts no run). Its list is refused, nothing recorded,
  unless each name has an App ID's shape (`catalog.ValidID`, as every entry's name has:
  a test pins it) and there are at most 64, so what its record keeps of the caller's
  text is bounded (a name off the list is recorded `skipped`). It holds the engine's one-op lock from
  its start to its end, so every other op, review, Check now and recover answers busy
  meanwhile (`aurora-store updates` names a run under way), and a nightly check that
  comes then, or that was waiting for another op's lock when the run took it, is
  skipped, the list's note naming its date once the run ends (a run refused before it
  started notes it itself), joined to any note the last check left. Each entry starts only as a lone Update could
  (`ready()` before each: never with the journal unable to record an op's end, or an op
  left unfinished). An entry that reads anything but `update` (`failed last time`
  included: its own Update tries it again), whose ids changed since they were read, or
  whose update is refused before anything is journaled (rule 4.1), is `skipped`, with a
  reason in fixed words (the engine's log has the whole refusal), and the run goes on;
  the first update that ends otherwise stops the run (`stopped`), the rest `not
  reached`: `put back` (its op `rolled_back`), `not put back` (`rollback_failed`:
  recover first), `left for recover` (the engine stopped mid-update; its next start
  puts it back), or `done` with the reason that its end couldn't be recorded (recover
  records it rather than putting it back; with the run stopped, no second ending can
  replace it), and an op journaled whose start was never told (its record's first save
  failed) is named in the run, never `skipped`. An engine stop ends the run `stopped`; a
  crash leaves it `running` until recover (the engine's start-up one included) marks it
  `stopped`, each entry with an op taking its outcome from that op (each op names its run
  from its first save). Each run whose end the list couldn't record still reads as it
  ended from this engine (`GET /v1/ops/{run id}`), until recover records that end (an
  engine restart forgets it: recover then marks it `stopped`); `GET /v1/updates` reads
  it so too. An entry the engine's stop kept the run from reads `not reached` with the
  reason "the engine was stopping". The API holds each of the
  run's ops in its set of running ops from its start (`RunHooks`: before the run writes
  its record), so Activity reads it as running, as a lone update's op, but for the
  moment between the op's first journal saves and its hold (`heldAround`), and tracks
  the run's goroutine as an op's. The command line sends only the entries that
  read `update` (it names the `failed last time` ones it leaves out) and follows the
  run, each op's log and each entry's outcome, ending in an error when the run stopped;
  `aurora-store status <run id>` prints a run's outcomes afterwards.
- Since steps 2.0 and 2.0b (deployed Nov 28): Caddy's admin API is a socket inside its
  own container, never a host port; no app behind Caddy sees a `tinyauth-` cookie; and
  no Docker proxy hands a host process a container's environment, files or logs (the
  container list, labels included, stays readable). Dozzle's proxy (step 3.2a, below)
  answers environments and logs, but to Dozzle's address alone.
- Every Store app is behind Tinyauth, publishes its port on 127.0.0.1 only (Caddy runs
  on the host network and reaches it there), and never gets the raw Docker socket. The
  one exception to Tinyauth: an app's own health path, when the catalog marks it public
  (an exact path the app answers without a login, like Bazarr's `/api/system/ping`), so
  Uptime Kuma checks the app and not Tinyauth's login page. Since step 3.2 its route
  lets that path through only as sent (`{http.request.orig_uri}`, as the summary route
  does): Caddy's `path` alone also takes other cases, escapes, doubled slashes, dot
  segments and a query, and sends them on as they came, which an app like Dozzle
  answers with its page, its settings in it (pinned by
  `TestEveryPublicHealthPathIsExactThroughARealCaddy`, which runs when `STORE_CADDY`
  names a binary, as CI's real-Caddy step does from desktop drafts 1.2). Bazarr's route
  as installed before 3.2 had `path` alone: other cases (`/API/SYSTEM/PING`) got past
  Tinyauth to Bazarr's catch-all, whose page holds its API key (Nov 28 to 29). It was
  fixed by hand on the server until 3.2's deploy (Nov 29), which undid and reinstalled
  Bazarr and Speedtest Tracker (also installed before 3.2) from the page, so every live
  Store route now has the exact matcher (all three route fingerprints checked; capitals
  and a query got 401 and `//` a 400, before the app; escapes and dot segments rest on
  the CI test). Ronnie then changed Bazarr's API key (Nov 29, between the installs at
  17:50 and 17:58 UTC), so the key the catch-all exposed is no longer live, and the new
  one was never behind it; the 17:58 install and the one at 22:22 Nov 29 (the live
  container) read the new key. Checked Dec 5 on the server, comparing and counting
  without printing. The journal keeps the `apps/bazarr/.env` each install replaced, so
  an install's key is in the copy the next install kept (the live one's in
  `apps/bazarr/.env`): the key of every install through 17:50 differs from the key in
  Bazarr's settings on Dec 5, the 17:58 install's is that key, and so are
  `STORE_TILE_KEY` and the container's `homepage.widget.key` label, so its tile is
  current. It also keeps the route each undo removed: from the 17:49 undo on (the hand
  fix, then the 17:50 and 17:58 installs' routes) each has the exact matcher
  (`orig_uri`), as does the live route. An install reads the key from Bazarr's settings:
  after another key change, undo Bazarr and install it again from the page. An older
  engine (2.3's, 3.1's) still writes `path` alone: after rolling the programs back to
  one, don't undo or reinstall an app with a public health path until 3.2's engine is
  back.
- Every draft's route, from desktop drafts' step 1.2's engine on, refuses (403) a
  request from another origin before Tinyauth (`render.Caddy`'s `@other_origin`, first
  in its site): every page of the domain carries Tinyauth's cookie, so without it
  another app's page could open a draft's websocket (a desktop's: a root terminal) or
  post to it as Ronnie. An `Origin` that isn't exactly `https://<its subdomain>.{$DOMAIN}`
  is refused whatever the method, and so is `null`, except on a POST the browser doesn't
  mark `Sec-Fetch-Site` `same-site` or `cross-site` (a `no-referrer` page's own form
  posts say `null`, marked `same-origin`; ZNC logs in so). It can't stop a request with
  no `Origin` (a link, an image, a script, or another page of the domain framing the
  app), nor a `null` POST from a browser that sends no `Sec-Fetch-Site`; it refuses an
  outside sign-in service posting back, other sites' and extensions' calls, and those of
  a page the app serves sandboxed. For framing, from step 3.1's engine on, the route
  also sends `X-Frame-Options: SAMEORIGIN` on every answer without a rule of its own
  (`header ?X-Frame-Options SAMEORIGIN`, after the check; Ronnie, Dec 6): the check's
  403, Tinyauth's answers and the app's, a websocket's 101 included, but not Caddy's own
  error answers (a 502 while the app starts), which have no body. So browsers frame the
  app only on its own pages: an app's own `X-Frame-Options`, or a
  `Content-Security-Policy` `frame-ancestors`, which browsers read first, wins. A
  catalog app's route has neither. A draft installed before keeps its route until it's
  undone and a new draft of it is installed; no draft an older engine installed was
  still installed at desktop drafts 3.2's deploy (Dec 6) or since, and every draft the
  live engine (#70's, Dec 22, as those since 3.2's before it) installs gets the
  check and the frame rule. Chrome's
  logged-in desktop page answered `SAMEORIGIN` with no `Content-Security-Policy` (Dec 7;
  Firefox's wasn't looked at).
  Pinned through a real Caddy (`TestTheDraftRouteRefusesOtherOrigins`, CI's real-Caddy
  step).
- Every file is backed up before it is changed. A step that fails puts everything back.
  The Store never deletes app data (an update's put-back renames the new version's files
  aside in the app's own folder and keeps them). One operation at a time.
- A started app gets up to 10 minutes to answer its health check (Store drafts, step 1.8a;
  D18: a LinuxServer container's start hands its app's files to its user, copying each
  into the new container's layer, and FreshRSS's first start took four minutes on the
  server's busy disk), and the wait ends early when its container has
  exited or died, or restarted three times since the wait began. A stop of the engine ends
  a wait at once, or when the check under way returns (a wait begun after the stop runs
  one check first), and cuts an image's pull short; the op then puts itself back. A check
  that passes ends its wait as passed, so an op whose next checks pass at once can still
  finish, and a step under way (a container's start, S3.4's admin check) finishes first.
  No new op starts once it's stopping. An engine from before 1.8a waits 3 minutes, and a
  stop waits for its op. Either way the unit's 15 minutes bound a stop: then systemd kills
  the engine, and the next start's recover (by an engine at least as new as the one that
  started the op) puts it back.
- The stack's three Docker proxies are allowlisting proxies (wollomatic/socket-proxy,
  steps 2.0b and 3.2a): GET and HEAD only, for the paths their callers use, pinned by
  `server/proxies_test.go`, which also allows no service but Homepage and socket-proxy
  on `dockerproxy`, and none but dozzle-socket-proxy on `dozzleproxy`. Change a path
  list only with that test. None of them may answer a container's `/archive`,
  `/export`, `/attach` or `/exec`, or any other method; the first two never answer
  `/logs` or `/events` either (an app that needs those gets a proxy of its own, as
  Dozzle did).
  - The stack's (`socket-proxy:2375`) still answers container inspect, which carries each
    container's environment (Homepage's status dots need it), so it sits on a network
    only Homepage shares (`mediastack_dockerproxy`) and answers only that network's
    container addresses, never its gateway (the host). A Store app never joins that
    network. It joins the stack's network (`mediastack_default`) only when it needs the
    arrs or a dashboard widget, and its review says so: every app there can reach the
    others' web ports.
  - The monitoring project's (`mon-socket-proxy`, on 127.0.0.1:2376 for the Beszel
    agent) answers every program on the server, so its path list is the only control:
    the container list, stats, image inspect, `/info`, `/version`, `/_ping`, never
    container inspect.
  - Dozzle's (`dozzle-socket-proxy`, step 3.2a) answers the container list, container
    inspect (each container's environment), logs and stats, `/events`, `/info`,
    `/version` and `/_ping`, so whatever it answers reads every container's settings
    and logs. It sits at 10.42.44.2:2375 on `mediastack_dozzleproxy` (10.42.44.0/29,
    internal, gateway .1), a network no other service of the stack joins, and answers
    only Dozzle's fixed address there (10.42.44.3), never the gateway (the host).
    Docker hands out automatic addresses there from its `ip_range` (10.42.44.4/30)
    only, so nothing that joins without an address of its own can take .2 or .3.
    Dozzle joins it from its own Store compose (step 3.2), through its catalog entry's
    `ProxyNet` (that network at that address, and never the stack's network as well);
    no other Store app may, and nothing else may take that address
    (`TestProxyNetworksBelongToOneApp`, `TestDozzlesCatalogEntryMatchesItsProxy`). Its
    review checks that the network is there as the stack makes it (internal, its
    subnet, nothing on it but the proxy) and the proxy is running on it alone at
    10.42.44.2, and says to deploy 3.2a first when either is missing. Dozzle also asks
    it for `/system/df` (disk usage; seen once on Nov 29), which the list, taken from
    Dozzle's client calls, missed; it's refused, Dozzle works without it, and adding
    it to the list (for Dozzle's disk figures) is Ronnie's call.

## `server/`

- `server/` holds the live server's `/opt/mediastack` copies of `setup.sh`, `stack`,
  `docker-compose.yml` and `Caddyfile`, as they are once each merged step is deployed.
  Dec 2, 2026: every step through 3.4 is deployed, and Store drafts' Phase 1 (1.1 to 1.8a:
  the engine and page, `stack` `0d240f31…`, and the proposer's user, group and tmpfiles
  entry). Dec 5: #38's engine and page (S3.4's review lows; `stack` unchanged). Dec 6:
  desktop drafts 3.2's deploy, from `main` at #46's merge (235fa19), with `stack`, the
  units, the page's route and tile and the proposer's user unchanged: the engine and page
  with desktop drafts (1.1, 1.2, 3.1) and container updates 1.1, whose nightly check first
  ran on its own at 03:17 Indianapolis on Dec 7, and Lumi at #78's merge. Dec 8, 22:46
  Indianapolis (Dec 9, 03:46 UTC): container updates' Phase 1, from `main` at #56's merge
  (28389f0): the engine and page with steps 1.2 to 1.4 (1.2b, 1.2c, 1.3) and #52, #53
  (the proposer's cached update list) and #57 (no draft name of hex digits alone), with
  `stack`, the units, the page's route and tile and the proposer's user unchanged (from
  the source: `deploy/` and `server/` at 28389f0 are as at 235fa19; install.sh's own
  lines weren't sent back).
  Bazarr (the Store app, 22:49) and Prowlarr (the media app, 22:58) updated from the
  command line, both `done`, and its first nightly check ran on its own at 03:17
  Indianapolis on Dec 9; the plumbing entries' first updates (the runbook's section 9)
  hadn't run when this was written (Dec 10). The deploy's
  outputs (steps 0 to 7) weren't sent back: what's known
  was read back on the server on Dec 10 (the archive's commit, the engine's start, the
  activity, the list's header, Caddy reading `update`, the candidates and rollback tags,
  `/root/u14-backup`'s six entries and the `.bak-u14` copies, and that the page has no
  `/updates/apply-all`; neither program's hash was read, so that they were built from
  28389f0 is inferred from the archive's commit, and 22:46 is the engine unit's last
  start), so what steps 0.2 to 0.6 printed or held, its "Information only"
  items, steps 3 to 5's lines (install.sh's checks, step 4's answers and `mcp-store
  check`, step 5's list) and steps 6 and 7's checks by hand (the new versions,
  Homepage's tile, Uptime Kuma, Prowlarr's indexer test, the `docs/nosuid-mounts.md`
  check after the two recreated containers) aren't recorded, and Bazarr and Prowlarr
  were updated without those holds being reviewed. Steps 0.2 to 0.6 change nothing:
  they run again before section 8's or 9's next update, with the `docs/nosuid-mounts.md`
  check and a look at Homepage's tile and Uptime Kuma. Lumi was at its master #81
  (c90de56) when Ronnie checked it on the server; this deploy doesn't change Lumi, and
  when it reached #81 isn't recorded here. Dec 21, between 21:04 and 21:21 Indianapolis
  (Dec 22, 02:04 to 02:21 UTC; inferred from when the script was sent and when Ronnie
  answered): #68's deploy, from `main` at its merge (49d52c0), over an
  engine no older than #67's, with a script made for it (`control-68.sh`, not in
  this repo): the engine and page. install.sh also adds the Updates field to the Store's
  card, but only warns when it has to leave that file alone, and the script doesn't check
  that; the
  card showed it, with its count, in a browser on Dec 22. The programs carry
  every program change since Phase 1's deploy (#58, #60, #64, #65, #67, #68); when the
  earlier ones first reached the server isn't recorded here, nor are the dashboard's own
  deploys (#61, #63, #66 and #68's part of it, by `deploy/dashboard/install.sh`).
  Ronnie sent back the script's last line alone (`ALL GOOD. PR 68 is
  live.`), which it prints only when none of its checks fails: the programs are #68's
  (by their sha256, or by words only they have), the three units are active, and the running
  engine and page are those programs, nothing is open, the engine reported no recovery
  problem at its start
  (if its log for that start was found; the script only notes it when it wasn't), the page
  refuses a
  request with no login and Caddy asks for one, the tile's public count is the saved
  list's, the proposer reads the list, `mcp-store check` passes (if that container
  runs), and Tinyauth answers. Its `verify`, run again later on Dec 22, named all three
  plumbing entries as still needing their first update; the count and any note aren't
  recorded. The Updates tab and the card were seen in a desktop browser that day. `stack`, the units and the page's route are the same in #67's
  and #68's source. Dec 22, between 04:15 and 04:44 Indianapolis (09:15 to 09:44 UTC;
  the script's earliest time, and when Ronnie answered): #70's deploy, from `main` at its
  merge (29ee548), over #68's exact programs (by their sha256), with its own script
  (`control-70.sh`, not in this repo): the engine and page, no other program change.
  Its check, sent back whole at about 03:45 (it refuses until 04:15, for the nightly
  check, and had no other objection), found nothing open of 64 recorded operations,
  no policy file for Lumi's approvals, `stack` and the Store's route as this repo has
  them, Compose 5.8.1, and Docker at 29.10.2 (29.10.1 before). The
  `docs/nosuid-mounts.md` check, run once Docker already read 29.10.2 and before the deploy, was
  clean over 35 containers. Of the install, Ronnie sent back the last line alone (`ALL
  GOOD. PR 70 is live.`), which says what #68's did, for #70's programs. The live
  Caddyfile is also edited in place by `install-phase1.sh` and `install-aurora-hud.sh`;
  the stack's README and `docker-compose.override.yml` stay on the server only.
- `server/caddy-apps/` holds the live route files that aren't the Store's: `plex.caddy`
  (from `stack install plex`'s template) and `seerr.caddy` (from Lumi's Phase 0
  installer). Both strip Tinyauth's cookies; re-running Lumi's installer would write
  `seerr.caddy` without that, so bring it back from here. `tinyauth.caddy`
  (install-phase1.sh) stays server-only: Tinyauth's own site keeps its cookies.
  `store.caddy` is the Store page's route: its source is `deploy/store.caddy` (pinned by
  `store/page/route_test.go`; `TestTheRouteThroughARealCaddy` runs it in Caddy when
  `STORE_CADDY` names a binary, as CI does), and `deploy/install.sh` validates a scratch
  copy, then writes it and reloads, putting the old one back if Caddy refuses. Neither
  the engine nor `stack` writes it. Keep its steps in order: drop the browser's
  `Remote-*` and `Connection`, (the tile's exact `GET /api/summary`, with no cookie, to
  the page), Tinyauth, refuse `Remote-Sub`/`Remote-Groups`, drop Tinyauth's cookies,
  then the page.
- `deploy/install.sh` also puts the Store's card in Homepage's `services.yaml` (as
  `stack` finds it: `APPDATA/homepage/services.yaml`), first in the "Run the server"
  group, between `# aurora-store:tile begin`/`end` lines, backed up first to
  `/var/backups/aurora-store/` (root's, 0700; the copies root's, 0600). That folder is
  the apps' user's (Homepage's container writes it), so install.sh reads and writes the
  file as the folder's owner (`setpriv`), never as root: a link swapped in can't make
  root read or write anything else. Those children get a clean environment (`env -i`,
  a minimal PATH), a session of their own (`setsid -w`, no terminal), stdin from their
  file only, and no stderr. It reads a plain file only (at most 1 MiB, within 30 s),
  refuses before writing a file the card would take past that, and leaves a link, a
  file its folder's owner doesn't own, or a folder of root's that others may write in,
  or with a folder above it that isn't root's alone to change (another owner, a link,
  writable by group or others), alone. `install-dashboard.sh` rewrites that file from its template and
  drops the card: run the Store's install.sh again after it.
- `stack`'s dashboard cards (`card_add`, `card_remove`, since step 3.2a) and install.sh's
  tile read and write that file through one block of functions, `dash_file`, the same
  byte for byte in `server/stack` and `deploy/install.sh`
  (`TestTheDashboardBlockIsTheSameInBoth`; change both, and add stack's new sha256).
  Its child runs as the folder's owner with that user's own group from `/etc/passwd`
  (`setpriv`, no other groups, `--no-new-privs`; an owner who isn't a user here is
  left alone), looked up once per update (`dash_ids_now`, step 3.3) and checked
  against the folder's owner before the write and before each child, so a change of
  owner in between stops the update rather than switching whom it writes as, with a
  clean environment (`env -i`, PATH alone), in a session of its
  own (`setsid -w`), with no terminal, fds 3 to 9 closed and its errors to
  `/dev/null`. Root's own `timeout -k` bounds it to 30 s and root's own `head -c` takes
  at most 1 MiB + 1 byte of what it reads, so neither limit rests on the owner's
  processes. In a folder of root's, it writes only when every folder above is root's
  alone too (not a link, nobody else may write in it), and it writes nothing bigger
  than it reads back (1 MiB). The file is backed up first to a root-only folder
  (install.sh: `/var/backups/aurora-store/`; stack: `/var/backups/mediastack/`, or
  `STACK_BACKUPS`), the copy checked whole, and put back if the write doesn't read back
  as meant. Both need util-linux's `setsid` (busybox's has no `--wait`) and
  `setpriv`; without them the file is left alone, with a warning. A card stack can't
  write leaves the app installed, with a warning; one it can't even put back stops
  stack. A failed put-back's message (both scripts) gives the command that puts the
  file back as the folder's owner, isolated as the child is (`setsid -w env -i
  PATH=... setpriv ... --no-new-privs -- sh -c 'cat > "$1"'`, since step 3.3), never a
  root copy into a path the owner controls, where a link could be waiting.
  `tests/stack-cards.sh` runs stack's, in CI. On the server, install.sh's tile has run
  the block (at 3.2's deploy it only read: the card was unchanged), but `stack`'s cards
  haven't gone through it yet: the first `stack install` or `stack remove` of one of
  stack's own apps since Nov 29 is its first live write (`services.yaml` backed up
  first). 3.2a's planned check of that was left for then.
- `server/monitoring/compose.yaml` is `/opt/mediastack/monitoring/compose.yaml`
  (project `monitoring`: AutoKuma, the Beszel agent, Diun and their proxy), byte for
  byte (since step 2.0b): the Beszel agent reads the hub's key from
  `/etc/aurorapro-monitoring/beszel/key` (`KEY_FILE`, a copy of `../beszel-key`), so the
  file holds no key. `install-phase3b.sh` (lab, 1.3.4) writes it, and running that again
  (`--reconfigure` included) puts the old, wide-open proxy back live and the key back
  inline, with nothing to flag it. After any re-run: `install -m 600` `beszel-key` to
  `beszel/key` again (the installer never writes that copy, and a new hub key would
  leave it stale), then bring this file back as below. `setup.sh` never touches that
  folder.
- No host user or group may take uid or gid 1000: Seerr's container runs as 1000:1000
  and its config folder is owned so (checked Nov 29), so a login with either id would
  own or share them (`lumi-ops` had both until Nov 28). Since the 2.0b cleanup (Nov 29)
  a login-less `seerr` user and group (1000:1000, home `/nonexistent`, shell `nologin`,
  password locked) hold both ids (`getent passwd 1000`, `getent group 1000`).
- `/srv/appdata` is a `nosuid,nodev` bind mount of itself, and `/data` is mounted
  `nosuid,nodev` (fstab, since Dec 7; the old one is `/root/fstab.before-nosuid`).
  `docs/nosuid-mounts.md` is the runbook: why, what it doesn't cover, the check to run
  after every reboot and every container restart, what to do when it shows anything
  else, and the undo. Never put these options on `/` itself, which holds appdata: that
  would switch off sudo and su. A running container keeps the mounts it started with,
  so a change to these mounts needs every container restarted, as the runbook says (no
  Store op under way or unfinished, no Update all run open, and the Store stopped
  meanwhile). The bind's
  `nofail` lets Docker start without it if it fails at boot, so only the check shows
  that. `/srv/appdata` is a mount of its own: a rename or hard
  link between it and the rest of `/` fails.
- Run `setup.sh` from a root login, never through `sudo` (nor from a shell `sudo`
  started, which keeps `SUDO_USER`): its `create_user` adds `$SUDO_USER` to the `media`
  and `docker` groups. The `docker` group must stay empty, since a member can use the
  raw socket past both proxies. Check both kinds of member: `getent group docker` (the
  list after the last `:` must be empty) and
  `awk -F: -v g="$(getent group docker | cut -d: -f3)" '$4==g{print $1}' /etc/passwd`
  (must print nothing).
- A change here changes the live server's scripts. Deploy only from merged `main`, after
  a backup, never by running `setup.sh` from a checkout (it overwrites
  `/opt/mediastack/setup.sh` and `stack` without one).
  - `setup.sh` and `stack`: copy to a temporary file beside them, then `mv` it into
    place, so a run that's under way never reads a mix of old and new text. `stack` is
    deployed by `deploy/install.sh`, which does that and refuses a live copy it doesn't
    know (`deploy/stack.known.sha256`).
  - Before any step below that recreates a container (`docker compose up -d`, a
    `--force-recreate`), check the Store is idle with `store_idle` (container updates'
    runbook, step 0.1): no op open or `rollback_failed`, no Update all run open. A
    recreate mid-update can make its put-back stop the app and end `rollback_failed`.
  - The Caddyfile: `cp` over the existing file (it's bind-mounted as one file, so a new
    file isn't seen), validate, then reload as for route files. Its admin API is a
    socket inside the container (`admin unix//run/caddy-admin.sock`), so a change to
    that line needs `docker compose up -d --force-recreate caddy` instead: a reload
    would look for the new socket before it exists. Keep it as `caddy fmt` writes it
    (Caddy warns on every reload otherwise).
  - Route files in `caddy-apps/`: `cp` over the live file, validate, reload
    (`caddy reload --config /etc/caddy/Caddyfile`, as `stack` does).
  - The Store's programs, put back by hand (a rollback): install.sh keeps no copy of
    them (it backs up only `stack`), so each deploy's steps copy both first
    (`/usr/local/sbin/aurora-store.bak-s<step>` and `aurora-store-page.bak-s<step>`).
    Store drafts' deploys use the same scheme with a `d` and the step's dot dropped
    (`.bak-d18` for 1.8, named for the deploy that made the copy), and desktop drafts'
    with `dd` (`.bak-dd32` for 3.2), and container updates' with `u` (`.bak-u14` for
    Phase 1's 1.4). Store drafts' copies (`.bak-d18`, `.bak-d18a`,
    `/root/d18-backup` and install.sh's
    `/opt/mediastack/stack.bak.<date>` from 1.8) were removed on Dec 4, at step 7 of Store
    drafts 2.7's runbook (Lumi's README), once Phase 2 was live:
    `docs/store-drafts-deploy.md`'s rollbacks (8.8 and R) can't run now. #38's deploy
    (Dec 5) copied 1.8a's programs to `.bak-s34l`, with their sha256s and the source and
    `install.sh` it replaced in `/root/s34l-backup`; those were removed on Dec 7, once
    Firefox was accepted, so `docs/store-s34l-deploy.md`'s rollback can't run now, and
    Lumi's 2.7 copies (`lumi:before-d27`, `/root/d27-backup`) were already gone then (the
    removal block found neither). Desktop drafts 3.2's deploy (Dec 6) copied #38's
    programs to `.bak-dd32`, with their sha256s and the source and `install.sh` it
    replaced in `/root/dd32-backup`, and Lumi's running image to `lumi:before-dd32`, with
    its source and settings in `/root/dd32-backup/lumi-*`; those were removed on Dec 10,
    once container updates' Phase 1 had updated Bazarr and Prowlarr and run its first
    nightly check (the programs' half, then `lumi:before-dd32` and the five `lumi-*`
    copies, its `.env` among them by its runbook, then the folder), so
    `docs/desktop-drafts-deploy.md`'s
    rollback can't run now. Container updates' Phase 1 deploy (Dec 8) copied desktop
    drafts 3.2's programs to `.bak-u14`, with their sha256s, the source, `install.sh` and
    `updates.json` it replaced in `/root/u14-backup` (six entries on Dec 10; what each is,
    is the runbook's): those were the one rollback to desktop
    drafts 3.2's engine and page (`docs/container-updates-deploy.md`, "Rollback"), and
    whether they're still on the server isn't recorded, nor what the deploys between it
    and #68's kept. The current rollback is #70's (Dec 22): `bash control-70.sh rollback`,
    as root from where the script was saved, puts back #68's programs, units and Store
    source from `/root/control-70/backup`. Keep the script and all of
    `/root/control-70` until the next deploy of the Store's programs, which takes its own
    backup first, then
    remove them together: the backup has a copy of the page's settings, with the
    forms' key (never print it). `/root/control-68` and its script are the deploy
    before's, its backup with the same settings and key: they can go (whether they have
    isn't recorded), and until then use neither (its `verify` takes #70's programs for
    #68's). `control-70.sh rollback` refuses while an op is open, an Update all run is running, the journal can't be
    read, or the live programs aren't the ones it installed. It
    leaves `stack`, the route and the tile as they are. Behind it, #68's engine takes the
    one-op lock before it looks at Lumi's requests (junk sent in a loop answers root and
    the page "busy"), logs no refused approval, reads a policy file that isn't root's
    alone, and has no wait of Lumi's own between its checks. Desktop drafts
    3.2's engine can't put an update back or finish an apply-settings: run no rollback while
    an `update` op is running or `rollback_failed`, an `apply_settings` op is running,
    or an Update all run is open (check with the runbook's `store_idle`, defined in its
    step 0.1: `aurora-store activity` can't show a run, which has no line there). Behind
    it, as the runbook's "What stays behind" lists: the rollback tags
    and the journal's database copies of the updates done are no longer removed by rule
    7 (remove them by hand a week after each op); `updates.json` loses its runs, the
    missing-or-stopped dates and Plex's `VERSION` note at its next check (its
    failed-last-time marks stay: that engine keeps them), and 1.2b's re-offer (while the
    app's tag names the failed image) and its week-old candidates' removal lapse; the
    older page names the update ops "Install" in Activity; Lumi's read
    of the cached update list gets `403`, so its `store.updates` (when on) errors; and #57's
    refusal of a draft name of hex digits alone lapses.
    (Whether older copies, such as S3's `.bak-s34`, are still on the server isn't
    recorded; any holds an engine from before Store drafts, 2.3's to 3.3's.)
    A rollback to such copies: undo first any app the older engine's catalog lacks (it
    can't undo those), and check no `update` op is running or `rollback_failed`, and no
    `apply_settings` op is running (an engine from before container updates 1.2 can't
    put an update back, and one from before 1.2b can't finish an apply-settings: its
    `settings_up` undo is unknown to it, so it ends `rollback_failed` and locks the
    Store), and no Update all run is open (`store_idle`); check all three before every
    deploy of the programs too. Then
    check no operation is running or waiting to be put back (`aurora-store activity`;
    an older engine can't finish or put back an op a newer one started), stop the page's
    socket, the page and the engine, copy each program back through a `.new` file and
    `mv`, and start the engine before the socket and the page. That assumes the unit
    files didn't change in between (neither S3, Store drafts, #38, desktop drafts 3.2's
    deploy, with container updates 1.1, nor container updates' Phase 1 changed any); and
    see above: an older engine writes public health routes with `path` alone. And an
    engine older than 3.4 takes Speedtest Tracker's database as holding its first admin
    without the app's word (3.3's on its health check, older ones on the database
    alone): after rolling the programs back to one, don't install Speedtest Tracker
    until a 3.4 or later engine is back.
  - `docker-compose.yml`: first compare `docker compose config --hash '*'` for the live
    file and the new one, the new one kept elsewhere and read with `--project-directory
    /opt/mediastack -f <new> -f docker-compose.override.yml` (so `.env` and relative
    paths resolve the same). Then `cp` over it and `docker compose up -d <the services
    that differ>`, which reads it. The hashes cover services only: a change to a network
    or volume alone, or a removed service, needs its own step (a full `up -d`,
    `--remove-orphans`), which the deploy steps name (a new network that only a new
    service joins, like 3.2a's `dozzleproxy`, is made by that service's `up -d`, which
    its deploy steps check). Never change the `default` network's settings: other
    projects (Seerr, Lumi, Store apps) are attached to it, so compose can't recreate it:
    trying either stops and disconnects the stack's containers first or is skipped
    without a word, depending on the compose version. The same holds for `dozzleproxy`
    once Dozzle is installed (its Store project is attached to it): change its settings
    only with Dozzle removed (undone) first.
    Re-running `setup.sh` from an older source copy puts the old file back, so refresh
    that copy.
  - `monitoring/compose.yaml`: the same, in `/opt/mediastack/monitoring` (no `.env`, no
    override): compare `docker compose config --hash '*'` for the live file and the new
    one (`--project-directory /opt/mediastack/monitoring -f <new>`), `cp` over it, then
    `docker compose up -d <the services that differ>`. Stop AutoKuma (`docker compose
    stop autokuma`) before recreating its proxy, and start it only once its container
    list answers: AutoKuma deletes the Uptime Kuma checks it made when it can't read the
    list for a minute.
