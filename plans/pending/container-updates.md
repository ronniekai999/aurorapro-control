# Container updates: check, update one, update all

Asked for by Ronnie on Dec 5, 2026: a way to update every container from the dashboard, and
each one on its own. Decided with him the same day (the decision log below), and revised
after each of the plan's reviews. Tracker: ClickUp (AuroraPro › Lumi › Server), one task
per step, all made before any step starts.

Today `stack update` (command line) pulls and restarts the whole media stack at once, with
no choice of container, no check that it came back, and no way back. Diun checks every six
hours and pings ntfy. Neither covers the Store apps, Seerr, Tinyauth or the monitoring
project as one list, and nothing puts a bad image back.

## What it does

- The engine keeps a list of what can be updated (below), checks it every night and on
  request ("Check now"), and says which containers have a newer image. A check downloads the
  new image under a name of the engine's own and never moves an app's own tag, so nothing
  else that starts a container (`stack`, a deploy, a restart) picks it up unchecked.
- "Update" on one container stops it, copies its databases, recreates it from the image the
  check downloaded, and waits for it to answer. If it doesn't, the old image and the copied
  databases are put back.
- "Update all" runs one update after another in a fixed order, and stops at the first that
  fails (after putting that one back).
- The Store page gets an Updates tab; the dashboard's Store tile shows the count; Lumi can
  list and check for the owner in a DM, and offer an update on a card only the owner's press
  applies.

## The containers (from the server, Dec 5)

| Group | Containers | Compose project |
| --- | --- | --- |
| Store apps | bazarr, dozzle, speedtest-tracker, and any app or draft installed later | `/opt/mediastack/apps/<app>/compose.yaml` (the engine's own) |
| Media apps | sabnzbd, prowlarr, sonarr + sonarr4k, radarr + radarr4k, emby, plex, homepage | `mediastack` (`/opt/mediastack/docker-compose.yml` + `docker-compose.override.yml`, `.env`) |
| | seerr | `/opt/mediastack/seerr/compose.yaml` |
| Monitoring | autokuma, beszel-agent, diun | `/opt/mediastack/monitoring/compose.yaml` |
| Plumbing | caddy, tinyauth, wg-easy | `mediastack` (caddy, wg-easy); `/opt/mediastack/tinyauth/compose.yaml` |

sonarr and sonarr4k share one image (`lscr.io/linuxserver/sonarr:latest`), as radarr and
radarr4k do, so each pair is one entry: checked, updated and put back together. A pair whose
two containers run different images reads `split` and is refused (one tag can't put back two
images). An entry's image reference is whatever its compose files name: Emby's override moved
it to LinuxServer's `:beta` tag (Ronnie, Dec 5), and the entry follows that tag.

### What each entry copies before an update

Matched by these names (never by reading file headers), in the host folder mounted at the
settings path, each SQLite file with its `-wal`, `-shm` and `-journal` files:

| Entry | Settings path | Copied | Never copied |
| --- | --- | --- | --- |
| sonarr + sonarr4k, radarr + radarr4k, prowlarr | `/config` | `*.db` (`logs.db` included), `config.xml` | `Backups`, `logs`, `MediaCover` |
| sabnzbd | `/config` | `sabnzbd.ini`, `admin/*.db` | everything else |
| bazarr | `/config` | `db/bazarr.db`, `config/config.yaml` | everything else |
| speedtest-tracker | `/config` | `database.sqlite` (its catalog's `Database`) | everything else |
| emby | `/config` | `data/*.db`, `config/system.xml` | `metadata`, `cache`, `logs`, `transcoding-temp` |
| plex | `/config` | under `Library/Application Support/Plex Media Server/`: `Plug-in Support/Databases/com.plexapp.plugins.library.db` and `….blobs.db`, `Preferences.xml` | the dated `*.db-YYYY-MM-DD` backups, `Cache`, `Media`, `Metadata` |
| seerr | `/app/config` | `db/db.sqlite3`, `settings.json` | everything else |
| diun | `/data` | `diun.db` (bbolt) | everything else |
| autokuma | `/data` (`/srv/appdata/autokuma`) | every file under it | files an earlier put-back set aside (`*.aurora-store-*`); its login is under `/config/autokuma`, outside it |
| tinyauth | `/data` (`APPDATA/tinyauth`; read at pickup, Dec 6) | `tinyauth.db` | everything else |
| wg-easy | `/etc/wireguard` (`APPDATA/wg-easy`; read at pickup, Dec 6) | `wg-easy.db` (it holds the WireGuard private keys) | everything else, and its read-only `/lib/modules` |
| homepage, dozzle, caddy, beszel-agent | — | nothing (no database an update migrates) | — |
| any other Store app or draft (no row of its own) | its catalog settings path | every regular file under it (a desktop's but its top-level `.cache`); links, sockets and FIFOs are skipped (never followed or opened) and listed on the op's page; refused above 2 GiB | files an earlier put-back set aside (`*.aurora-store-*`: listed, never copied or counted) |

A test fails for any entry on the list, and any catalog app, without a row here (a draft
falls under the last row).

Plex: its override sets `VERSION: latest` (Ronnie, Dec 5), so Plex updates itself inside the
container at every start, to the newest version his Plex Pass allows. The Store updates and
puts back Plex's image and databases, but not the Plex version it downloads on its own. So
while its container's `VERSION` is `latest` or `public` (an entry that updates itself inside its
container; `docker` or one pinned version doesn't change from start to start):
the op records the Plex version `/identity` reports before the update (rule 4.1's probe);
a container made from the rollback image never counts as the old version for rule 5.1's
skip (it runs whatever Plex downloaded, maybe the version that failed); and when that
downloaded version is what failed, the put-back fails the same way and the op ends
`rollback_failed`. Then: set `VERSION` in the override to the version the op recorded (the
op's page and `aurora-store status <op>` show it; `docker` means the image's own bundled
Plex, which can be older than the one that wrote the copies) and run `aurora-store
recover`, which restores the copies and recreates Plex with that setting (rule 5.3); the
runbook says so, and that setting `VERSION` back to `latest` afterwards (Ronnie's choice of
Dec 5) brings the newest version back, so only once Plex has fixed it; the container keeps
its pinned value until it's recreated (and reads `settings changed` until then, so its
updates are refused and Update all skips it), so the runbook's next line is `aurora-store
updates apply-settings plex`. The entry says so whenever its `VERSION` isn't `docker`.

Never updated this way: Lumi's project (`lumi:local` is built from source; `ollama-lumi` is
pinned to a version tag), and every image pinned to a digest (`socket-proxy`,
`dozzle-socket-proxy`, `mon-socket-proxy`), which change only through a reviewed repo change.
Dockge isn't installed. A container on no list is never touched.

## How an update works

These rules hold in every step below.

1. **A check** (Check now, or the nightly one at 03:17 America/Indiana/Indianapolis) holds
   the engine's one-op lock while it runs, but isn't a journaled op: it changes no
   container. Check now answers 202 at once and runs in the background (its goroutine
   tracked in `s.wg`, so a stop waits for it as for an op); `GET /v1/updates`
   shows `checking` with its start time until it ends. While another op or an update-all run
   holds the lock, Check now answers "busy" (409); the nightly check waits for an op, and is
   skipped (saying so) during an update-all run. Its outcome is
   `/var/lib/aurora-store/updates.json` (root's 0600), with its time and whether a person or
   the schedule asked (never who). For each entry it:
   - asks the Docker daemon for the reference's current registry digest without pulling
     (the API's `GET /distribution/{ref}/json`, over Docker's own socket, `/var/run/docker.sock`, as root; never
     `buildx` or `docker manifest`, which the server's CLI may lack);
   - compares that digest (a manifest list's index digest for multi-platform images) with
     the running image's `RepoDigests` entries for the same repository (any of them; names
     normalised first, so Docker Hub's short `caddy@sha256:…` matches `docker.io/library/caddy`),
     never with an image id; no such entry reads `unreadable`. When the compose files name
     another reference than the container was made from (rule 2's reference change), it's
     judged by that reference's digest alone: its candidate is pulled whatever the running
     image's repository, and compared with the running image by id;
   - when none matches, pulls `repo@<digest>` and tags it `aurora-store/candidate:<entry>`;
     a candidate whose image id equals the running one's reads `current`. A candidate it
     replaces is removed if, at that check, no tag (its `RepoTags` but for the digest
     references the containerd store lists there too) or container holds it, by its digest
     references
     (`repo@sha256:…`, by name, each right after reading its tags again, and only while
     all of them are in one repository: one also known under another repository's name
     was pulled there by someone else, and stays), never by its id,
     which would also take a tag added in between. On Docker's containerd image store
     (Docker 29's default for new installs), removing `repo@sha256:D` also takes every tag
     of that same repository naming the image (moby's `getSameReferences`), so a tag of
     that repository added in the moment between that last read and the removal would go
     with it; another repository's never, and on the classic store no tag at all. A pinned
     entry's candidate from before it was pinned goes the same way, but for an image the
     pin itself names, read whole as having the pin's digest (pinned to the candidate's
     digest): it keeps its candidate tag and its record, so the check that replaces it, or
     rule 7, removes it. A pin to a platform manifest's digest rather than the index
     digest it was pulled by doesn't count on the containerd store (another digest is
     another image there), nor on the classic store until that pin has been pulled; once
     it has, the image carries that digest too and is kept, under the digest it was
     recorded by. One whose digests can't
     be read keeps its tag, and the record unless the tagged one keeps it (an older
     recorded one that can't be read is then left in the image store, named by nothing of
     the Store's: a known leak, as is a replaced candidate of an unpinned entry that
     something holds, or that can't be read, when the check moves its record on); one
     that's gone leaves the record. Its failed-last-time mark
     stays, and still holds if that image comes back on the app's own tag. The candidate
     tag is taken off by name before it names a new candidate, so an image it alone named
     (no digest reference: a pull by tag outside the Store, on the containerd store, or a
     local build) goes with it when nothing uses it.
   The list never holds a locally built image (Ronnie, Dec 7): on the containerd store a
   local build lists `<repo>@<its own digest>` in `RepoDigests` like a pulled image, so the
   check would offer the registry's image over it. No listed entry runs one (Lumi's
   images aren't listed); a new entry that would is left off the list.
   The app's own tag (`:latest`, `:beta`, `:2`, `:v5`) never moves in a check. Before
   pulling, it needs 10 GiB free on Docker's disk, and skips the rest when short, saying so.
   Check now runs at most once every 15 minutes (Docker Hub's anonymous limits), counted
   from a check that got past its first reads (`updates.json` and the list).
2. **An entry's state**, one at a time, the first that applies in this order: `missing` (no
   container); `stopped` (its container isn't running: an update never starts one);
   `not root's` (rule 9: judged before every state below it, so none of them runs compose
   in such a project);
   `pinned` (a digest in its compose file: never asked); `unreadable` (the registry or a
   read failed, in fixed words); `split` (a pair's two containers run different images: refused,
   and brought level on the server as its runbook says); `settings changed` (rule 3);
   `failed last time` (this candidate
   was tried and put back); `update`; `current`. The registry is asked only once `split`
   and `settings changed` are ruled out (neither pulls an image), so an entry that is
   either reads that state even when its registry wouldn't have answered; `unreadable`
   before them covers the reads that come first (a container that can't be read reads
   `unreadable` before `missing` could be known, compose files that can't before
   `pinned`). An
   `update` says why: a newer image for its
   tag; its tag already moved to another image through a pull outside the Store (that image
   becomes the candidate); or its compose files now name another image reference (Emby's
   `:beta` before its container was recreated; that reference's image becomes the
   candidate). Every `update` is applied the same way, with copies and a probe. The tile,
   Update all and Lumi's list count `update` alone; the page's and Lumi's single update also
   offer `failed last time` ("Try again"). Every op that touches an entry rewrites that
   entry in `updates.json` when it ends, however it ends (an update done: `current`, with
   its new image; put back: as rule 5 says; an apply-settings, a recover or an abandon: read
   again from the containers as they are; in 1.2 a put-back that ends `rollback_failed`, and
   an abandon, leave the entry as it was until the next check, and the next update of it is
   refused by its ids, rule 4), so the tab, the tile and Lumi never offer an
   update that's already applied. `failed last time` is a mark on the candidate's digest
   (its image id when it has none): every rewrite (a check's, a recover's, an abandon's)
   keeps it while that digest is still the candidate and the entry doesn't run it, and
   while the entry is pinned, whatever it runs then (rule 1: so the same image is still
   marked if it's unpinned). A check that ends at a state before the registry is asked
   (`missing`, `stopped`, `not root's`, `unreadable`, `split`, `settings changed`), or in
   doubt (`unreadable`), keeps it as it was, and so does one that offers a fix while the
   app's own tag names the image that failed (step 1.2b: the mark stays beside the fix
   offered). Otherwise a check of the unpinned entry that finds another candidate, or
   none (`current`), drops it, and so does an update of that digest that ends `done` (an
   entry running its candidate reads `current`).
3. **Settings changed**: the hash compose would give the service with its image set to the
   reference the running container was made from (`docker compose config --hash <service>`
   with a scratch override in the engine's own folder naming the container's own
   `.Config.Image` string, e.g. `lscr.io/linuxserver/sonarr:latest`, never an image id:
   compose hashes that string) differs from the running container's
   `com.docker.compose.config-hash` label. An image reference change alone is therefore an
   `update`, never `settings changed`. An update refuses it, with the reason. It's applied on
   the server only, with `aurora-store updates apply-settings <name>`: an op (kind
   `apply_settings`, journaled) that pushes its own undo, `settings_up`, before recreating.
   The resolved Compose project name must match the original containers, and services
   that use `pre_start`, `post_start` or `use_api_socket` require Compose startup and
   are refused. The engine pins `--project-name` on both the guard and the recreate.
   Compose uses the scratch override with the original reference and runs `up -d --no-deps
   --pull=never --no-build --no-start` for the entry's services. Before starting a container
   by its full Docker ID, the engine verifies its Compose service, project and working
   directory, original image reference and immutable image ID. If a pull outside the Store
   moves the tag during recreate, a container made from the unexpected image stays stopped.
   Recover verifies the project and startup options before removing an eligible temporary
   container by full ID, then runs the same guarded recreate, checks, start and probe.
   If the journal predates recording the project name, recovery needs a surviving
   container from before the operation with the expected service, working directory and
   image to infer it. Apply-settings refuses if a temporary container is already
   there and names it. Recovery names temporary containers it leaves in place or that
   its own failed recreate produced, with instructions to finish by hand. Its
   `settings_up` only brings the service up and probes; a failed probe there, live or in
   recover, is a warning, never a
   put-back failure. A failed probe keeps the new settings (there's nothing to put back: the
   engine never wrote them), marks that `settings_up` done, and ends the op `done` with the
   warning saying the app didn't answer and why, so it never ends `rollback_failed` or locks
   the Store; after a crash, recover's `settings_up` ends it `done` too, with or without the
   warning, never `rolled_back`. It refuses while the container's own reference no longer names the
   image it runs (that would bring a new image in with no copies). The page and Lumi don't
   offer it.
   **The dry-run guard**: `docker compose up -d --no-deps --dry-run <service> --pull=never` (with the
   scratch override for apply-settings), run once the tag has moved (rule 4.3) and before
   anything is stopped, refusing unless every line of its output is one the step's test pins,
   for the compose version CI and the server both run (5.8.1: the guard asks `docker compose
   version --short` first and refuses any other answer, or none), as recreating only that service's
   containers; any other line refuses, and a refusal runs the put-back. It also runs before
   every compose command a put-back (rule 5.3) or `settings_up` runs, since a project-level
   change deployed meanwhile (a network's settings) is in no service's hash; its pinned lines
   include compose's lines for making a missing container, and for starting or leaving
   running an up-to-date container of the named service, as well as recreating one. A
   put-back's refusal is rule 5.3's. `settings_up` may start a stopped container by
   full ID after verifying the trusted project supports a raw start and checking the
   container's project, service, reference, and image. Recovery and live failure of a
   pair first stop the verified running containers by full ID, then restart any verified
   stopped containers, so an in-flight stop cannot land after the operation ends.
   `settings_up` ends `done` with warnings about anything it couldn't bring up.
   After a compose upgrade on the server the guard refuses
   every update until a PR adds that version's lines, and the hash may change for every
   entry (both in the runbook).
4. **An update** (op kind `update`, journaled; one entry). The caller passes the entry, the
   running image id(s) it showed and the candidate id it showed; the engine refuses when any
   has changed since (a `stack update` or a reinstall in between never gets an older image
   applied over it). Then, in this order:
   1. probe the app as it runs now (rule 8's probe, one try of at most 10 s, no wait, and
      without `FirstLogin.Made`): one that doesn't answer is refused ("isn't answering
      now"), so a put-back never fails on an app that was down already, or on a probe
      that's wrong for it (for Plex, this also records the version `/identity` reports,
      and refuses when it reports none while Plex updates itself); check the settings hash
      again (rule 3), run rule 6's path and link checks, and check room. Room: the copies
      (the listed files' total) on the journal's filesystem, and each listed file again on
      the filesystem of the folder it's in (all a restore could write beside the files it
      sets aside): the settings folder's own, or a mount inside it, such as Plex's
      `Library` on another disk (the 1.2 lows, item 15: counted by the settings folder
      alone, a full nested disk was found only mid-restore); where they're one filesystem
      (the same `st_dev`), added up there (the journal's and the settings folder's: twice
      the total); in every case with 5 GiB left over after (those disks also hold Docker's
      images and the other apps' data). "One filesystem" is `st_dev` (the 1.2 lows, item 4,
      Dec 8): a bind mount shares its filesystem's, so on the server (ext4; `/` holds
      `/srv/appdata`, a bind mount of itself; the journal's `/var/lib` isn't recorded
      here as a mount of its own, which `stat -c '%d %n' /var/lib/aurora-store
      /srv/appdata` shows before Phase 1's deploy) the journal and every settings folder
      read as one, and room there is added up
      exactly; were they two filesystems, each would be counted on its own, as it should
      be. A btrfs subvolume or a ZFS dataset has its own `st_dev` while sharing its
      pool's free space, so there each would be counted on its own, short by what the
      others need (the restore's own check, rule 5.1, and a restore's write failing
      `rollback_failed` remain then); the server has neither, and nothing changes for it.
      The rename check below runs once per `st_dev` too: a bind mount gets its
      filesystem's answer (the same filesystem), and each subvolume or dataset is checked
      on its own. An entry whose container name or image reference Docker could read as
      the start of an id (lowercase hex alone, or after `sha256:`: an app called `cafe`)
      is refused before any docker command names it (the 1.2 lows, item 8): Docker falls
      back to an id's start for a name it doesn't find, so a container missing at that
      moment would have another one stopped, started or removed in its place. Then that each filesystem a listed file is on
      honours `renameat2` with `RENAME_NOREPLACE` (an empty scratch file of the engine's
      own, `.aurora-store-check-<random>-a` (no op exists yet), renamed with the flag to
      `-b`, a name not there, as a restore's set-asides are, which must succeed, then
      removed; FUSE or some NFS would refuse here (`EINVAL`), before anything stops. A
      rename onto a name that is there can't tell: the kernel answers `EEXIST` for it
      before the filesystem is asked; the real-Docker job found this, Dec 7); for Caddy, also
      that Tinyauth answers on 127.0.0.1:3010 (Tinyauth's own one-try probe is its health
      path alone: a Store page that's off already isn't a refusal, as step 1.3 says);
      for a shared pair, both settings folders' files are added up wherever they share a
      filesystem (with each other or the journal). These run before the op is created, within
      20 s together (so a write on the proposer's socket answers inside its 30 s; the
      settings folders' walk, the pass over the folders their files are in (each once,
      for its filesystem and the rename check) and room included, the 1.2 lows, item 5:
      each stops at its first look after the bound and is refused; one `statfs` or
      folder read under way can't be cut short), so a
      refusal here journals nothing and adds no Activity line (a skip in Update all, the
      entry left `update`);
   2. tag the running image `aurora-store/rollback:<entry>-<op>`, and, for an `update` to
      another reference, what that reference names now (`…-<op>-ref`; none recorded when it
      names nothing);
   3. push the op's one undo, `put_back` (rule 5), then tag the candidate onto the app's own
      reference. From here the op's record says how far it got, saved before each step's
      command runs (`phase`: `tagged`, `stopping`, `copying`, `recreating`, `probing`), and
      the put-back reads it with the containers' live state;
   4. the dry-run guard (rule 3); a refusal runs the put-back and leaves the entry `update`
      with the guard's reason, and stops an Update all run (compose would do something the
      plan doesn't expect);
   5. Caddy only: validate the live config with the recorded candidate image ID while
      the old Caddy keeps running (step 1.3). On refusal, validate again with the recorded
      old image ID. Both commands use a scratch override. After a pass, verify that the
      service's reference still names the validated candidate. Caddy's recreate keeps
      the service reference and creates without starting or building. The Store starts
      the new container by full ID only after verifying its project, service, reference
      and immutable image. It refuses projects requiring Compose startup hooks or an
      API socket. A refusal runs the put-back and stops an Update
      all run; the entry reads `failed last time` when the old image passes (this image
      refuses the config), and `update` with "Caddy's config doesn't validate" when both
      refuse (the config is what's wrong, not the image). The validate runs setup.sh's
      command in the image's own shell, which turns caddy validate's refusal (its exit 1)
      into a status of its own, 86, that compose and Docker never give for their errors
      (theirs are 1 and 125 to 127; Ronnie, Dec 8); a validate that can't tell (cut short
      by its 2 minutes or a stop, not run, or ending with any other status, compose's 1
      and an image with no `/bin/sh` included) is put back the same way, the entry
      `update` with those words;
   6. for an entry whose row copies nothing (Caddy, Homepage, Dozzle, the Beszel agent),
      skip this step. Otherwise: stop the container(s), check rule 6's paths and room
      again, stream and sync every database copy (rule 6), check each container is still
      stopped with the same `State.FinishedAt` as when it was stopped (nothing, such as
      Lumi's `ops.restart` or a `docker restart`, started it mid-copy), check once more that
      a restore would fit (each listed file on the filesystem of the folder it's in, a
      mount inside a settings folder included, a shared pair's two folders added up where
      they share a filesystem, with 5 GiB left over, now that the copies are
      written), and only then record
      `copies_complete` in the op (saved). A refusal or a restarted container here runs the
      put-back (which restores nothing: `copies_complete` isn't recorded) and stops an Update all run, and the entry reads `update` (nothing
      was wrong with the image);
   7. `docker compose up -d --no-deps <service> --pull=never` (every compose up of an
      update or a put-back, and the guard's dry run, ends so: compose then never pulls,
      whatever a service's `pull_policy` says; with `always` it would pull over the
      candidate, or over the old image a put-back tags back, and the dry run's `Pulling`
      line refused every update: measured on compose 5.8.1, Dec 7); then each new
      container must be made from the candidate: one made from another image (a pull or
      tag outside the Store moved the reference between rule 4.3 and here) is put back,
      and the entry reads `update` (the candidate wasn't what ran);
   8. wait for the probe (rule 8), up to a started app's 10 minutes, ending early when it
      exits, dies or restarts three times.
5. **Put back**: the op's one undo, `put_back`, run live on any failure or refusal after rule
   4.3, by the next start's recover after a crash, and by `aurora-store recover`, as many
   times as it takes. The engine's own start puts back an update it went down during, but
   leaves one that already ended `rollback_failed` as it is, naming it (PR #47's review): its
   pass is for a person who has read the op, since it stops the app if it's running and,
   for a container that updates itself, restores the copies again over whatever it wrote
   since (Plex brought up by hand and used for days would lose that at a reboot). It decides
   everything from the op's record and the containers' live state, never from which steps
   the journal marked done, so running it again (after a crash, an engine stop, or a failed
   pass and `aurora-store recover`) always starts from the top, redoes only what isn't
   already so, and never throws away what the old version has written since it was back.
   First, what a compose recreate cut short left: compose 5.8.1 recreates a container by
   making the new one as `<old id's first 12>_<name>`, then stopping and removing the old
   and renaming the new (measured Dec 7), so an engine killed in between (the update's
   recreate or a put-back's) leaves a container of that name, and compose's dry run names
   it, which the guard refuses at every pass. One with the service's compose labels in
   the entry's project that never started holds nothing the app wrote, and is removed
   (`docker rm`, never forced, never its volumes; the op's log says so); one that has run
   stops the put-back, `rollback_failed`, naming it, for a person (what it ran on isn't
   known); one that alone holds an anonymous volume (its old container gone: compose's
   recreate mounts the old one's anonymous volumes in the new one) is left for a person
   too, since compose would make the service afresh with an empty one. Then, in a put-back
   that recover runs for an update whose `phase` got past `tagged`, every container of the
   entry still running is stopped (`docker stop`, waiting out its grace period) before
   anything is restored, retagged or made (after only the reads of what a cut-short
   recreate left and of `new_ran`), and started again below: a
   stop the engine before had under way when it was killed or stopped (its own, or
   compose's in a recreate) goes on in the daemon after the client is gone and kills the
   container at its grace period's end, so a recover that found the old version running
   and left it would end `rolled_back` with the app going down moments later (found by
   the review, Dec 7). Before `stopping`, nothing of the engine's or its compose had
   stopped or recreated a container, so there's no stop to settle, and 5.4's untouched case
   (which needs `phase` at most `tagged`) never meets this stop and start. A live put-back
   skips it: its own commands finish before the next. Real tests kill the engine mid-stop and mid-recreate, each with an old
   version slow to stop, and check it still runs past its grace period.
   1. When the op's record says `copies_complete`: stop each container whose restore isn't
      skipped (below; a skipped old version keeps running), then restore the copies (rule
      6: compare, set aside what differs or is new, side files
      before their main file; every folder to restore is read and compared first, then
      room checked on each filesystem the copies it will actually write go to (each on the
      filesystem of the folder it's in, a mount inside the settings folder included),
      added up across the folders where they share one (a pair's two folders on one disk
      count its free space once: the 1.2 lows, item 3), each with a 1 GiB floor, so a
      short disk ends `rollback_failed` before any folder is written rather than with a
      full disk, or with one of a pair restored: rules 4.1 and 4.6 kept the 5 GiB for
      this),
      then check each container is still stopped with the same `State.FinishedAt` as after
      this pass's stop. One found started is stopped and restored once more; started again,
      or a restore that fails (no room, a read or write error), and the put-back stops
      here: the container(s) left stopped, the op `rollback_failed`, naming why. That's the
      one case an update leaves an app down on purpose (down and intact beats up on a
      half-restored database; Docker keeps it stopped across its own restart under
      `restart: unless-stopped`, which every service in `server/` and every Store app has,
      but starts one with `restart: always` again), and `aurora-store recover` runs the put-back again from the
      top. A restore once begun finishes: an engine stop during one waits for it, finishes
      5.2 and 5.3 (seconds: nothing is pulled), and leaves only 5.4's probe to the next
      start's recover, so the old version is up while the engine is down.
      Once a pass's restore has finished and its check passed, the op's record says
      `restored`, saved before 5.2 with each container's id and `State.FinishedAt`. A later
      pass judges each container on its own (a shared pair's two have their own settings
      folders) and skips its restore when it's either that container, still stopped with
      the same `State.FinishedAt` (nothing has run since), or one made from the rollback
      image, running or not (the old version, already back on the restored files: what it
      has written since stays; never for a container that updates itself, such as Plex made
      with `VERSION` `latest` or `public`, which may run the failed version). Only an
      entry the list marks as updating itself (Plex alone today) is read for this, never
      another image's own `ENV VERSION`, and it's read from that container's own `VERSION`,
      alone, in its `docker inspect` (what it was made with), never from the compose files: after
      `VERSION` is pinned for a recover, the container that ran under `latest` is still
      restored again, and 5.3 then recreates it with the pinned value. A container that's missing (removed by 5.3 below, or by a recreate
      cut short, with nothing made in its place) counts as unchanged: nothing has run
      through it, and 5.3's compose makes it from the rollback image; a container made
      since is judged on its own. Any other container may have run the new image on the
      restored files, so its restore runs again and `restored` is saved anew. `aurora-store recover
      --restore-again <op>` restores regardless (the runbook says when: only if the new
      image ran on those files where the engine couldn't see it).
      Without `copies_complete` (an entry with nothing to copy, or a crash before every
      copy was synced) nothing is restored: the new version only starts at rule 4.7, after
      the copies are complete. If a container is found made from the new image anyway (a
      `stack update` or `compose up` from the moved tag) while the op's `phase` was before
      `recreating` (during the guard, the stop or the copies), the op's record says `new_ran`
      (kept for every later pass). For an entry with nothing to copy it's put back the same
      way. When `copies_complete` was saved before the phase moved on (the end of 4.6), the
      op's log says in fixed words that it ran before the update's own recreate, and its
      copies are restored as for any other run of the new image. Without complete copies,
      the put-back starts nothing (Ronnie, Dec 7): the old version would open files the new
      one may have migrated (Sonarr and Radarr refuse a newer database; an app that doesn't
      check could damage it). It stops each of the entry's containers that runs, leaves the
      tags as they are (the reference still names the new image, the rollback tag the old)
      and ends the op `rollback_failed`. Once it confirms the containers are stopped, it
      records that and offers `aurora-store abandon <op>`. Verify they are still stopped
      before setting it aside, then start the new version or put back your own backup. If
      it could not confirm the stop, check the reported failure and run recover again.
   2. Tag the rollback image back onto the app's reference; for an `update` whose compose
      files name another reference (Emby's `:beta`), tag it onto the reference the
      container was made from, and put the new reference back where it was before the
      update (rule 4.2's `…-<op>-ref`), or untag it when it named nothing then (a later
      `compose up` or `stack update` then pulls that reference afresh; the runbook says so).
   3. With `restored` recorded, first check each container again as 5.1's skip does: still
      the one `restored` names, stopped with the recorded `State.FinishedAt`, missing, or
      one 5.1 would skip as the old version. One that isn't (Lumi's `ops.restart` or a `docker
      restart` between 5.1 and here) may have run the new image on the restored files: the
      put-back goes back to 5.1 and restores it again, which counts as 5.1's one more
      restore, so a second time ends `rollback_failed` as 5.1 says. Then, for each service
      of the entry (a pair has two), judged on its own (a container that updates itself and
      that this pass restored never takes the first branch: its start could download the
      failed version onto the restored files, so compose makes it afresh, with the
      settings compose names, a `VERSION` pinned for recover included; otherwise it's
      judged like any other):
      - A service whose container exists, is made from the rollback image, and whose
        `com.docker.compose.config-hash` label still equals rule 3's hash (taken with the
        reference it was made from) is started if stopped, and no compose command names it
        (after a dry-run guard or Caddy validate refusal the container never left the old
        image, so a refused compose action never runs on the way back).
      - Compose runs for the other services alone, in this order. When rule 3's hash
        differs from a container's label (someone changed the service's compose settings
        since it was made: Plex's `VERSION` set before a `recover`, say), the op's log says
        so in fixed words. The dry-run guard runs for those services (rule 3, with the same
        scratch override as the compose command after it): a refusal starts any of their
        containers made from the rollback image as they are (the log says the changed
        settings weren't applied), but never one that updates itself and that this pass
        restored (it could start the failed version on the restored files: it's left
        stopped), and ends the op `rollback_failed` when any container wasn't started,
        changing nothing more. When compose can't be asked at all (rule 9's check refuses
        the project, or the settings' hash can't be read), every service is judged as on a
        refusal, its started containers named in the op's warnings: a recover's stop of
        running containers first never leaves a working old version down for it (PR
        #47's review). Each stopped container not made from the rollback image,
        and each stopped self-updating one this pass restored, that has no anonymous
        volume is removed (`docker rm`, never forced: Docker refuses one that's running,
        which sends the put-back back to 5.1 the same way), its `State.FinishedAt` checked
        again just before against the value read at the start of 5.3 (one that changed is
        sent back to 5.1 too, when `restored` is recorded; without it, nothing was
        restored and it's simply recreated), so compose
        makes it afresh from the rolled-back tag and no outside start can run the new
        image on the restored files after the check; one with an anonymous volume is left
        for compose's own recreate, which carries the volume over, and keeps the moment
        between the check and compose's stop of it (CLAUDE.md names that, and the instant
        between the last check and `docker rm`). Then `docker compose up -d --no-deps
        <those services>`, always with the scratch override naming the reference the
        containers were made from (the guard's dry run with it too: the compose files may
        name another since the update began, an image no copy was taken for), which
        recreates or makes each of their containers from the
        rollback image; after it, each container's image id must be the rollback
        image's (a tag moved meanwhile by a pull outside the Store would put the new image
        on the restored files: that container is treated as one that ran, back to 5.1 as
        above).
      A command that fails in 5.2 or 5.3 (a retag, a start, compose) ends the op
      `rollback_failed`, naming it; recover runs the put-back again from the top.
   4. Wait for the probe (rule 8): Caddy's is the summary route alone, Tinyauth's its health
      path alone, so neither depends on the other here. When the op's `phase` never got
      past `tagged`, its record has no `new_ran`, and this pass started and recreated
      nothing (the app ran its old image
      throughout: a dry-run guard or Caddy validate refusal), a failed probe is a warning in
      the op's log and the op ends `rolled_back`: rule 4.1 saw it answer, and nothing the
      Store did changed it.
      Otherwise a failure ends the op `rollback_failed`, and `aurora-store recover` runs the
      put-back again from the top (for Plex on `VERSION: latest`, after setting `VERSION` to
      the version the op recorded, which 5.3 then recreates it with; when the old version is
      up and only answered late, recover probes it again and restores nothing over what it
      wrote, or `aurora-store abandon` leaves it as it is). An engine stop during this wait
      leaves the op to the next start's recover; it isn't marked `rollback_failed`. One
      during `aurora-store recover` of an op already `rollback_failed` leaves it so, which
      the engine's start leaves as it is, so the person runs recover again (its log and
      error say so).
   Afterwards the entry reads `failed last time` when the put-back followed a failed probe or
   start (except step 1.3's "can't tell" cases), and `update` when it followed an engine
   stop, a crash, a refusal before any container changed, or rule 4.6's refusal after the
   stop (but for a Caddy validate refusal that the old image passes, rule 4.5). Put back for
   something other than the image, the entry keeps the check's reason unless the put-back has
   its own (the guard's), and a candidate that failed before (a Try again the guard
   refused) reads `failed last time` again, as the next check would read it. While an op is `rollback_failed`, the Store refuses new ops, as today,
   and the page, Lumi and the op's log say so plainly.
6. **Databases**: what each entry copies is its row of "What each entry copies" above; an
   entry whose row says nothing skips this rule. The path and link checks below run once
   before anything is stopped (rule 4.1), so a refusal never takes an app down, and again
   once it's stopped. Its settings folder is the host folder mounted
   at the row's settings path (read from `docker inspect`), and it must be a real folder under
   `APPDATA`, with no link anywhere in its path; otherwise the update is refused. With the
   container stopped, the engine opens each listed file and folder through folder
   descriptors (`openat` with `O_NOFOLLOW` and `O_NONBLOCK`, then `fstat` to see it's a
   regular file before reading, so a FIFO planted there can't make it wait): a link, or
   anything but a regular file, where a
   listed file or folder should be refuses the update; nothing outside the list is read.
   Each file is streamed (never read whole: Plex's are GBs) into the op's journal folder and
   synced, with its owner, group and mode recorded; room on both filesystems, with rule
   4.1's 5 GiB left over, is checked before the stop (rule 4.1) and again after it (4.6),
   and the update is refused when short. A restore first compares each copy
   with the file now in its place (owner, group, mode and size, then a streamed hash) and
   leaves an identical one
   alone; for each one that differs, it streams the copy into a
   new file in the same folder (through the folder's descriptor), sets its recorded owner,
   group and mode on that file, and syncs it; the file it's about to replace (the version the
   new image migrated) is first renamed aside in that same folder
   (`<name>.aurora-store-<op>`; a name too long for that within `NAME_MAX` keeps what fits
   of its start, cut on a whole character, then `~` and 8 hex of its hash, and on a
   filesystem whose names are shorter, the name is 8 hex of its hash, the mark and 8 hex of
   the op's: PR #47's review found ENAMETOOLONG leaving a whole folder's put-back unable to
   finish), then the new file is renamed into place; a main file's side
   files are dealt with before it is swapped. Side files are
   judged on their own, whatever their main file's comparison said: every `-wal`, `-shm` or
   `-journal` there now that the copy lacks or that differs from the copy is renamed aside
   (a `-wal` the new version left holds its migration, which the old image would replay),
   and the copy's own put back. Every file there now that matches the row's names or
   patterns (`*.db`, `data/*.db`, `admin/*.db`, …) but that the copy lacks, with its side
   files, is renamed aside too (a new database the failed version made would otherwise sit
   beside the restored ones, and a later try of that version could take its migration as
   done). For a row that copies every file (AutoKuma's, and the whole-folder fallback),
   every regular file there now that the copy lacks, but for files already set aside
   (`*.aurora-store-*`), is renamed aside the same way, so the
   old image never reads the new version's files beside its own. A rename replaces a link and never writes through one, and
   it stays within the folder, so it never crosses filesystems. The folders under the
   settings folder that the copied files are in are recorded with their owner, group and
   mode at the copy (the settings folder itself isn't, so it's left as it is: Sonarr's and
   Radarr's databases sit at its top): one the new version removed is made again with them,
   and one still there whose owner, group or mode it changed is set back to them (through
   its descriptor, opened without following a link; the 1.2 lows, item 2), whether or not
   a file in it differs, as a file with the same bytes and another mode is written back;
   the op's log says what the new version had left (owner, group and mode), which is
   otherwise lost. Nothing is deleted: the Store never
   deletes app data. The op's page lists the files set aside, and they stay until someone
   removes them; the page is never handed the copies' or the folders' record (their names,
   owners, modes and hashes: the 1.2 lows, item 26), which only root's answer
   (`aurora-store status`) carries. A set-aside name never replaces another (`renameat2` with
   `RENAME_NOREPLACE`, numbered on a clash), so a put-back run again after a crash keeps the
   first one. The copies hold API keys, password hashes and WireGuard private keys: root's
   0600 in 0700 folders, never logged. A copy and a check's pulls look for the engine
   stopping between files and pulls, and a pull is cut short by it, so a stop stays inside
   the unit's 15 minutes; the op is then put back as rule 5 says. A restore, once begun,
   finishes (rule 5).
7. **Clean-up** (after the nightly check): for update ops older than 7 days (by the op's
   time, never the image's), and never one `running`, `rollback_failed` or abandoned (its
   copies may be the only database from before the update), it untags the
   engine's own tags by name (never by id, never forced), removes the database copies in the
   journal, and removes each image a removed tag held (its digest references, by name; never
   by its id), only when it has no tags left, no container uses it and its digest
   references are all in one repository (rule 1), with rule 1's caveat for the containerd
   image store. Candidates of entries gone from the list (an app
   removed) go the same way, and so, from step 1.2b, does the candidate of an entry that
   has read `missing` or `stopped` for over 7 days (`since` in `updates.json`; any check
   does it, not only the nightly one): its tag, by name, and the image as rule 1 removes
   one, with a recorded candidate the tag no longer names (its failed-last-time mark
   stays). Files set aside in an app's folder (rule 6) are never removed by
   the Store. Never a host-wide prune.
8. **Probes**: a Store app by its catalog check, and, for one whose catalog has
   `FirstLogin.Made` (Speedtest Tracker's `migrate:status --pending=1`), that command too,
   run in its container once the health check passes and bounded by `MadeTimeout`, as an
   install runs it: LinuxServer's start serves its health path even after a failed
   migration, so a non-zero exit, or no database, is a failed probe and puts the update
   back (a fake test covers it); the others by a probe in the list, on the
   host address and port `docker inspect` shows published (`0.0.0.0` read as `127.0.0.1`;
   the arrs and SABnzbd publish on `ADMIN_BIND`, Emby, Plex and Homepage on 127.0.0.1, so
   the prober, `store/system/system.go`'s HTTP `Health`, dials the published address, not
   only 127.0.0.1), with each app's URL base from the stack's compose header: Prowlarr
   `/prowlarr`, Sonarr `/sonarr`, Sonarr 4K `/sonarr4k`, Radarr `/radarr`, Radarr 4K
   `/radarr4k` (each `/ping`); SABnzbd `/sabnzbd` (its version API: setup.sh sets its
   `url_base`, as Caddy and Homepage use it); Emby's
   `/System/Info/Public`; Plex's `/identity`; Homepage's `/api/healthcheck`; Seerr's `/api/v1/status`; with no
   published port, running and not restarted for 60 s (a run is told by its restart count and
   its `State.StartedAt`: a `docker restart` or `docker start` by hand resets the count rather
   than adding to it, so the count alone read a restart between two looks as one run; the
   1.2 lows, item 1). Tinyauth runs on the host network and
   publishes none: its probe dials 127.0.0.1:3010 (the Caddyfile's `forward_auth`) and its
   health path (step 1.3). AutoKuma's 60 s can pass while a broken new AutoKuma has deleted
   its Uptime Kuma monitors (`ON_DELETE: delete`); a put-back's old AutoKuma makes them again
   from its monitor files, with their history lost, and the op says so.
9. **Projects the engine didn't write**: an entry whose project fails this reads `not root's`
   (judged before any state but `missing` and `stopped`, as rule 2 says; a project folder,
   a folder above it or a required compose file that isn't there reads `unreadable`), and
   the runbook checks, before the first check, `/`, `/opt`, `/opt/mediastack`, and Seerr's,
   Tinyauth's and the monitoring project's folders (`monitoring/` is `install-phase3b.sh`'s,
   not `setup.sh`'s). It runs compose there only when the project folder, its compose
   files, its `.env` and the env files the list knows (wg-easy's `./wg-easy-init.env`, when
   it's there) are root's alone (not links, nobody else may write); every folder above the
   project folder is root's and not a link (one others may write in only with its sticky
   bit, so nobody can swap the project folder between the check and compose); and the
   compose files, read by the engine itself as YAML (`go.yaml.in/yaml/v3`, every key of
   the result looked at, after merges, as compose resolves them), name no env file but `.env` and the list's, use no `include`, `extends` or
   `label_file`, hold one document and are at most 1 MiB. Anything else reads `not root's`,
   with a reason that says whether the files or what the compose files name failed; it
   fails closed (a harmless form, `develop.watch`'s `include`, needs the list or the file
   changed). The apps' own settings
   folders, which their own users own (Seerr's is 1000's, the arrs' `media`'s), aren't part
   of this rule. It never logs compose's output for them (it can quote `.env` values): every
   reason it gives, the dry-run guard's and the update list's included, on either socket, is
   in fixed words. Of Plex's environment it reads `VERSION` alone (it also holds
   `PLEX_CLAIM`).
10. **Who asked** (a Tinyauth name, the owner's Discord id) is in the op's record alone, as
    for every op today: never in `updates.json`, `GET /v1/updates`, a log line or a page.

## Phases

### Phase 1: the engine (aurorapro-control)
Verified when: on the server, `aurora-store updates check` lists every container above with
its state, and `aurora-store updates apply <name>` updates one (a Store app first, then one
media app); CI's real-Docker test shows an update, a put-back and a recover.

#### Step 1.1: the list and the check (Size: M)
- Acceptance criteria:
  - The list is in code (entry, containers, group, project folder and files, service, image
    reference as compose resolves it, settings path, probe, order). Store apps come from the
    engine's records. A name from the page or Lumi is looked up there; nothing else names a
    project, path or image.
  - The check, the states and their order, and the settings hash as in rules 1 to 3 (the
    dry-run guard is step 1.2's); clean-up (rule 7) after the nightly check, scheduled in
    America/Indiana/Indianapolis with Go's embedded `time/tzdata`, so the host's zoneinfo
    isn't needed. A check never moves an app's tag and never recreates or stops a container.
  - `aurora-store updates list` and `aurora-store updates check`, as root.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/updates.go` (new), `cmd/aurora-store/main.go`,
  `store/api/api.go` (root's routes), `CLAUDE.md`
- Test seams: the engine with a fake `Runner` and a fake daemon answer; step 1.2's real-Docker
  job also runs a check against a multi-platform index.
- Blocked by: none

#### Step 1.2: update one, put back on failure (Size: L, kept whole: the update and its put-back can't ship apart)
- Acceptance criteria:
  - An update, its put-back and recover as in rules 3 to 6 and 8 to 10, for the Store apps
    and the media apps (shared-image pairs together), with the one undo, `put_back`, pushed
    when rule 4.3 says, the op's `phase`, `copies_complete` and `restored` saved before each
    command (`aurora-store recover --restore-again <op>` as rule 5.1 says), and the undo's
    title in `putBackTitles`. No check or op runs while an op is `rollback_failed` (`ready()`), as
    today. Caddy, Tinyauth, wg-easy and the monitoring entries are refused (in fixed words)
    until step 1.3 adds their probes, so a 1.2 deployed alone can't update them with only
    a 60-second probe.
  - CI gets a real-Docker job (the runner's daemon, the same compose version as the server,
    a `registry:2` container, and a multi-platform index pushed with buildx): a check; an
    update that passes; one whose probe fails and is put back; a crash at each phase (mid-stop,
    mid-copy, mid-recreate, of an entry with copies and of one without) put back by recover;
    an engine stop during a put-back's probe wait, then recover; an old image that fails its
    probe, then recover once it's fixed; each ending `rolled_back` with the copies restored
    where there were any; a put-back after an image reference change (back to the old
    reference); a `-wal` file the new version made, set aside; the whole-folder fallback; a
    link planted where a listed database file should be (the update
    refused, nothing read or written through it); a shared pair split across two images
    (refused); a container restarted mid-copy (put back); a put-back whose restore failed
    once, run again by recover (the app ends running); a put-back whose probe failed while
    the old version ran and wrote to its database, then recover (the restore not run again,
    the old version's write kept); a setting changed in the compose file before recover
    (the container recreated with it); a filesystem refusing `RENAME_NOREPLACE` (the update
    refused before anything stops); a container started between `restored` and the
    recreate (restored again); an app not answering before the update (refused, nothing
    changed); a dry-run guard refusal whose put-back probe fails (`rolled_back` with a
    warning, the Store not locked); a self-updating entry (a fake image that changes its
    own files at start, standing in for Plex) whose rollback-image container is restored
    again, also after its `VERSION` is pinned in the compose file before recover (restored
    again, then recreated with the pinned value); a project-level change before recover
    that the dry-run guard refuses (nothing recreated, `rollback_failed`); a shared pair
    with one container back on the rollback image and running and the other missing (compose
    runs for the missing one's service alone, the guard passes, the entry ends running); for
    the Plex stand-in, a dry-run guard refusal at rule 4.4 (`rolled_back`, the Store not
    locked, no compose run) and an engine stop mid-copy (the old container running again,
    no compose run); a journal and settings folder on one filesystem with room for the copies but not
    for a restore too (refused before anything stops); a mount inside Plex's settings
    folder (its `Library`) too small for its files with 5 GiB to spare, the rest of the
    disk ample (refused before anything stops; the 1.2 lows, Dec 8); a container started after the
    put-back's last check (refused removal, restored again); compose failing after the
    put-back removed a container, then recover (the container made, nothing restored
    again); a crash between that removal and compose, then recover (the same); a tag
    moved by a pull between the retag and compose (treated as ran, restored again); a
    "Try again" that succeeds (the `failed last time` mark dropped); an engine killed
    mid-command, recovered by a new engine on the same folders (mid-stop with one of a
    pair stopped, between two files of the copy, mid-recreate with one of a pair made,
    and inside compose's own recreate, its temporary `<12 hex>_<name>` container left);
    a setting changed while the old container is still there (made again with it, the
    other of the pair started as it was); an orphan container in the project (the
    update refused); a service with `pull_policy: always` (updated, and put back,
    without a pull); recover's restore-once rule shown by a file the old version wrote
    after the first restore, kept; each asserting the running
    image id, the tags, and a restored database file's content, owner, group and mode.
  - `aurora-store updates apply <name>` as root, passing the running image and candidate ids
    it reads from `updates.json` at that moment. It, and `aurora-store recover` for an update
    op, follow the op to its end (reading its state again every few seconds) rather than
    holding one request open: the client's 10-minute timeout (`api.Client`) is shorter than
    a restore plus a 10-minute probe, and would otherwise say the engine isn't answering
    while the op runs on. For that, `POST /v1/recover` (synchronous today) answers once it
    has started, registers each op it puts back in the API's set of running ops
    (`s.running`, as step 1.4's run does), so `follow` and the page read it as running, not
    `interrupted`, and keeps its list of problems in memory until the next recover, which
    `GET /v1/recover` (root's) answers with the last recover's start, end and problems, for
    the CLI to read when it ends.
- Verification command: `go vet ./... && go test -count=1 ./...`, and the CI job
- Files likely touched: `store/engine/updates.go`, `store/engine/journal.go`,
  `store/api/api.go`, `store/page/flow.go` (`putBackTitles`), `store/system/system.go`
  (the prober's address),
  `cmd/aurora-store/main.go`, `.github/workflows/*`, `CLAUDE.md`
- Test seams: fakes for each branch; the real-Docker job for the mechanism; the dry-run
  guard's test against the pinned compose version's output.
- Blocked by: 1.1. Its work can start any time, but it merges only once
  `plans/archive/desktop-drafts.md`'s step 3.2 is deployed (1.1 reaches the server with that
  deploy, which must carry no update op; Ronnie, Dec 5).

- Measured for the checks earlier reviews carried to this step (Dec 7; compose 5.8.1 on
  the containerd image store: the scratch daemon's Docker 29.9.3, and CI's runner, whose
  image brings Docker 28.0.4; the server runs 29.10.1, which neither is):
  - The Check now that desktop drafts 3.2's deploy ran on the server (step 1.1's engine,
    Dec 7 02:46 UTC, Dec 6 in Indianapolis; its output, names and states only) read no entry `settings changed`: compose's
    hash run by the engine under systemd matched every label of containers made from a
    root shell, with
    Plex's, Caddy's and wg-easy's profiles active (`COMPOSE_PROFILES`).
  - In a project's `.env`, compose ignores `COMPOSE_ENV_FILES`; `-f`, which the engine
    always passes, overrides `COMPOSE_FILE`; `COMPOSE_PROJECT_NAME` is honoured (`.env` is
    root's alone, rule 9). `configs` and `secrets` with `file:` are read neither by
    `config` nor by `config --hash` (the hash ignores their content and their absence).
  - Every env-file form the engine's test has, run through compose: compose reads none
    the engine's reading misses (`TestARealComposeReadsNoEnvFileTheEngineMisses`).
  - On the containerd store a candidate known only by its tag goes with that tag (no
    dangling image; measured by hand on the scratch daemon, Dec 7, not by a test), and
    removal by digest reference frees an image (`TestOldCandidatesGoOnARealDaemon`, which
    pulls by digest).
  - The daemon's `/distribution` call sends the registry a HEAD for the tag and a GET of
    the index (for its platforms); Docker Hub counts the GET as a pull (100 per 6 hours
    per IPv4 address, anonymous; docs.docker.com/docker-hub/usage/pulls). Three entries
    are on Docker Hub (Caddy, the Beszel agent, Diun): a nightly check costs 3, and Check
    now at its 15-minute floor at most 12 an hour.
  - An entry that reads current only after a download (another reference to its image)
    isn't downloaded again: the pulled reference stays
    (`TestARealCurrentEntryIsDownloadedOnce`).
  - Not measured: whether the daemon cancels a pull when its client is killed; a
    re-pushed index with the same platform images reads `update` on the containerd store
    (its id is the index's digest), so it would be offered and change nothing.

#### Step 1.2b: apply-settings (Size: S)
- Acceptance criteria:
  - `aurora-store updates apply-settings <name>` as rule 3 says: its `settings_up`, its end
    state on a failed probe (`done` with a warning) live and in recover, its end state when
    recover's probe passes (`done` too, never `rolled_back`: the settings were applied, not
    put back), and its refusal while the reference names another image. Caddy, Tinyauth,
    wg-easy and the monitoring entries are refused until step 1.3, as updates are.
  - Apply and recovery verify the Compose project and refuse services that require
    Compose startup. Finishing a settings operation adds an entry to the cached list if
    it wasn't there yet, without recording a full check.
  - The real-Docker job adds: settings changed by hand, applied; a crash mid-recreate (the
    old container gone, the new one not yet made), brought up by recover; a failed probe,
    ending `done` with the warning and the Store not locked; `settings_up` in recover with
    the container made but not started, and already running (the guard passes, the probe
    runs) (moved from step 1.2's list, Dec 7: 1.2 has no op that runs them). PR #49's
    review, round 3, adds: recover's `settings_up` that can't run compose (the reference
    moved after a kill mid-recreate) and a pair's live one (compose ended at its first
    failure) keep the app running past its grace period; and the words for a temporary
    container holding the old one's anonymous volume, followed, leave it running with
    that volume, taken by compose as its own.
  - Rule 2, a moved tag onto the failed image (Ronnie, Dec 7): when the image on an
    entry's tag is the one marked failed last time, the check asks the registry anyway
    and offers its image when it differs. The mark can be a registry digest or an image ID.
    It stays while the tag names the failed image, so later checks keep offering the fix.
  - Rule 7, more candidates (Ronnie, Dec 7): an entry that has read `missing` or `stopped`
    for over 7 days has its candidate untagged and removed as rule 1 removes one (Plex's
    after `stack remove plex`); pinned entries are already handled (#44).
- Verification command: `go vet ./... && go test -count=1 ./...`, and the CI job
- Files likely touched: `store/engine/updates.go`, `store/engine/updatecheck.go`,
  `cmd/aurora-store/main.go`, `CLAUDE.md`
- Test seams: fakes; the real-Docker job.
- Blocked by: 1.2

#### Step 1.2c: the deployed page names the new ops (Size: S)
- Acceptance criteria:
  - Phase 1 may deploy before the Updates tab, so the page as deployed names the new op
    kinds: Activity labels `update` and `apply_settings` ("Update", "Apply settings",
    never "Install"), the busy notice and op wording say
    "updating sonarr", and an op's page works for an entry outside the catalog (found from
    the op itself, its kind and entry, not `lookupApp`: the engine's list, `GET
    /v1/updates`, is root's until step 2.1); `opIDRE` (`store/page/flow.go`) takes `update`
    and `apply_settings` (runs come with step 1.4). A kind the page doesn't know reads as
    an "operation", never an install; a done apply-settings with warnings reads "ended with
    warnings" (it may not have applied anything), and a put-back's page claims no restore
    or recreate it may not have done (PR #51's review). An update being put back reads so
    from its first undo, live or in recover, and an open page updates on its next poll.
    The engine saves the first error and any failed-candidate mark before the undo. A
    failed put-back whose new version ran before its copies were complete gives
    `aurora-store abandon` (PR #51's review, round 3).
- Verification command: `go vet ./... && go test -count=1 ./...` (the browser test in CI)
- Files likely touched: `store/page/*`, `store/page/templates/*`, `CLAUDE.md`
- Test seams: the page's handler tests against a fake engine.
- Blocked by: 1.2

#### Step 1.3: plumbing and monitoring (Size: M)
- Acceptance criteria:
  - Caddy (rule 4.5): setup.sh's `caddy validate --config /etc/caddy/Caddyfile --adapter
    caddyfile` in the image's own shell, `docker compose run --rm --no-deps -T --pull=never
    --entrypoint /bin/sh caddy -c '<it>; s=$?; if [ "$s" -eq 1 ]; then exit 86; fi; exit
    "$s"'` (so its environment and mounts are the service's own) with a scratch override
    naming the candidate's immutable image ID while the old Caddy is running. On a
    refusal, the override names the recorded old image ID as rule 4.5 says. Each
    validate is bounded (2 minutes) and cut short by an engine stop. Only
    86, the script's status for caddy validate's own refusal (its exit 1), is a refusal:
    compose's own errors exit 1 too, an image with no `/bin/sh` included, and the docker
    CLI's 125 to 127 (measured on compose 5.8.1, Dec 8), so the shell gives the refusal
    a status of its own (Ronnie, Dec 8). Anything else (cut short, no exit status,
    another status) can't tell: put back, the entry `update` with those words, never
    `failed last time`. The one-off container a killed compose client
    leaves runs until its command exits, when Docker removes it, and compose's dry run
    never names it (checked on compose 5.8.1, Dec 8). Its probe: the Store tile's
    `/api/summary` through Caddy on the host (any HTTP answer on
    that route means Caddy is up: the page's own answers, its fixed 503 included, or Caddy's
    own 502 when the page's socket is down, so a page that's down never fails Caddy's
    update); a guarded host still answering with
    Tinyauth's login (as `Prober.Address` checks); `/API/SUMMARY` and `/api/summary?x`
    still going to Tinyauth, so a new Caddy can't open a way past it; and the stack's
    domain's `/sonarr/` answered by Tinyauth's login too (the Store page's `forward_auth`
    is inside an explicit `route`, so its order is fixed, while the domain's matcher-scoped
    `forward_auth @tinyauth_admin`, DASH_HOST's, VPN_HOST's and every Store app's route run
    first only by Caddy's default directive order, which `/sonarr/` stands for; Tinyauth
    answers it whether or not Sonarr runs). The guard checks first
    ask Tinyauth itself (127.0.0.1:3010), and ask it again if a guarded route fails.
    When it doesn't answer, they read "can't tell",
    and the update ends put back with that reason, leaving the entry `update` rather than
    `failed last time`, so a Tinyauth outage never marks a good Caddy image bad. A
    put-back's probe of the old Caddy is the summary route alone, so a Tinyauth outage
    mid-update never turns a put-back into `rollback_failed`. Caddy's put-back stages
    the recorded old image in the original Compose project. It verifies the container
    before starting it by full ID. If the tag changes during the put-back, the
    unexpected container stays stopped and recovery can retry. For an earlier journal
    that lacks the project name, recovery requires the original container's full ID
    from the journal. If that container is gone, recovery leaves the service alone.
  - Tinyauth (a put-back's probe of the old Tinyauth is its health path alone, never the
    guard checks, so a Caddy or gate "can't tell" never turns a put-back into
    `rollback_failed`): its own health path (read at pickup), the same guard checks, and the engine's
    local-users check (`store/api/gate.go`) run again before the op ends, its result handed
    to the gate (through a callback the API gives the engine at start: `api` imports
    `engine`, not the other way; `cmd/aurora-store/main.go` makes the gate and hands the
    engine that callback before the engine's start-up `Recover`, which today runs first,
    so a Tinyauth put-back run at start can check the restored container). When the page
    was on before the update, off after counts as a failure and "can't tell" after puts
    it back with that reason, leaving the entry `update`. A config file counts as off,
    as an OAuth or LDAP setting does. A result of off or "can't tell" before the update
    allows it to proceed. Caddy not answering a guarded request while judging Tinyauth
    also counts as "can't tell". Keep the Store page closed throughout a Tinyauth
    replacement, apply-settings or put-back, even if a periodic check runs meanwhile.
    After the change, check the active Tinyauth again before resuming page access.
    A failed put-back keeps the page closed until recovery or abandonment.
    An unreadable journal also keeps it closed until recovery can check for outstanding
    operations. Root recovery remains available.
  - wg-easy: its web port on 127.0.0.1:51821 answers. Its container was made without the
    override file (Dec 5), and its `env_file: ./wg-easy-init.env` (`required: false`) is
    deleted by setup.sh after setup; either can read `settings changed`, which
    `apply-settings` fixes before its first update (the runbook names both, and says the
    VPN drops for a moment while it's recreated).
  - AutoKuma, the Beszel agent and Diun: running and not restarted for 60 s.
    `mon-socket-proxy` is pinned, so AutoKuma's container list never goes away meanwhile.
  - Updating Caddy or Tinyauth cuts the Store page's connection for a moment (Tinyauth asks
    for a login again); the op runs on, and its page reloads once Caddy answers.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/updates.go`, `store/api/gate.go`, `cmd/aurora-store/main.go`, `CLAUDE.md`
- Test seams: fakes: Caddy's validate refusing (nothing stopped), and refusing with both
  images (the entry left `update`), a guard check failing, Tinyauth's page-off, a Tinyauth
  put-back run by the start-up recover (its result reaches the gate).
- Blocked by: 1.2

#### Step 1.4: update all (Size: S)
- Acceptance criteria:
  - Update all is a run (`update_all`, recorded in `updates.json`) that starts one `update`
    op per entry, one after another, each journaled and put back on its own, so a later
    failure or a crash never undoes an entry that finished. Order: Store apps, media apps,
    monitoring, then Caddy, Tinyauth, wg-easy last. Activity shows each update op, marked as
    part of the run. The run registers each op with the API's set of running ops
    (`store/api/api.go`: `s.running`, as `Server.start` does) as it starts and releases it
    as it ends, so Activity and each op's page read that op as running while it runs and
    never as "interrupted". The run holds the engine's one-op lock from its first update to its end,
    so no check, install or other op slips in between; meanwhile Check now and every other
    write answer "busy" (409), and the nightly check is skipped and says so.
  - It takes the (entry, running images, candidate) list the caller showed; an entry whose
    images changed since, or that reads anything but `update`, is skipped and listed as
    skipped (`failed last time` too: retried only by its own Update; implementer's choice).
    An update that refuses before changing anything (rule 4.1's probe, hash and room, rule
    6's checks) is skipped too, and the run goes on; only a failure after something changed stops it.
    A run's id is `<time>-update_all`; `GET /v1/ops/{id}` answers it on the main socket (for
    the page) and on the proposer's (for Lumi's own runs) as `{id, kind: "update_all", state:
    running|done|stopped, started, ended, entries: [{entry, op, outcome}]}`, outcome being
    `done`, `put back`, `skipped` (with a fixed-words reason) or `not reached`. A run's
    record is kept 7 days, as long as its ops' copies, so the follower, `/v1/ops/{id}` and
    `/v1/requests/{id}` can still answer it after an outage. The page as deployed marks a
    run's ops in Activity as part of it (a run isn't journaled, so it has no Activity line
    of its own), and `opIDRE` takes a run's `<time>-update_all` (files: `store/page/*`).
  - The first update that fails is put back and the run stops there; the rest stay pending
    (Ronnie, Dec 5). The run lists each entry's outcome. An engine stop ends the run
    `stopped`, the entries after it `not reached` (never `skipped`: `ready()`'s refusal
    while stopping isn't a skip); the run's goroutine is tracked in `s.wg` like an op's.
    After a crash, the next start recovers the open op and marks the run stopped.
  - `aurora-store updates apply --all` as root, passing the list it reads at that moment.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/engine/updates.go`, `store/api/api.go`, `cmd/aurora-store/main.go`, `CLAUDE.md`
- Test seams: an API test that reads Activity in the middle of a run; fakes: an all-good run, a failure in the middle (earlier entries stay
  updated), skipped entries, a crash mid-run.
- Blocked by: 1.3

### Phase 2: the Store page (aurorapro-control)
Verified when: from store.aurorapro.app, Check now, Update on one container and Update all
work on the server, and the dashboard's Store tile shows the count.

#### Step 2.1: the Updates tab (Size: M)
- Acceptance criteria:
  - A tab listing the four groups: each entry's state and its reason, both images' dates, an
    Update button for eligible entries in `update` or `failed last time` (labelled "Try again"), Update
    all, Check now (greyed while a check runs and for the wait a 429 gives, which counts from
    the last check that got past its first reads), and the last
    check's time and whether it was the nightly one. Checks aren't in Activity; update ops
    are, as any op.
  - The page sends only entry names with the image ids it showed. The routes (`GET
    /v1/updates`, `POST /v1/updates/check` (202), `POST /v1/updates/apply`, `POST /v1/update-all`)
    are marked for the page, with install's guards: the Tinyauth local-users check before
    each write, the page's Origin and token, the signed-in name for the record only.
    CLAUDE.md's "it never sends an image" gains that the page now sends image ids, used
    only to catch a stale request, never to name an image.
- Verification command: `go vet ./... && go test -count=1 ./...` (the browser test in CI)
- Files likely touched: `store/page/*`, `store/page/templates/*`, `store/api/api.go`, `CLAUDE.md`
- Test seams: the page's handler tests and the browser test against a fake engine.
- Blocked by: 1.4

#### Step 2.2: the tile's count (Size: S)
- Acceptance criteria:
  - `/api/summary` answers `{"installed":N,"catalog":N,"updates":N}`, `updates` counting
    entries in `update`: the count, never names or versions (public, by Ronnie's choice,
    Dec 5). The page (sandboxed, it can't read root's files) asks the engine's `GET
    /v1/updates`, which reads `updates.json` without waiting on the op lock; when that
    answer doesn't come, `updates` is left out and the other two still answer. Kept 30 s, as
    today.
  - The installer and dashboard renderer show Updates as the third field on the
    Store card. A saved zero is distinct from a missing or unavailable scan.
    Neither `dash_file` nor `stack` changes.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/page/summary.go`, `deploy/install.sh`, `CLAUDE.md`
- Test seams: `summary_test.go`, `dash_test.go`, and `bash -n deploy/install.sh` (CLAUDE.md).
- Blocked by: 2.1

### Phase 3: Lumi (proposer socket here, tools in the lumi repo)

Lumi 2.2 implements the single-entry subset with independent verification of
owner approval. [The current contract](../../docs/lumi-updates.md) supersedes
the original scope, trust model and retry behavior in steps 3.1–3.2 below.
Lumi always excludes infrastructure, even after a successful manual update.
Batch updates and completion notifications remain deferred.

**Historical proposal only.** The following verification scenario and steps
record the original design. Use the linked contract for current acceptance.

Verified when: in a DM from the owner, "any updates?" and "check for updates" answer, and
"update sonarr" and "update everything" each put up a card whose press by the owner ends in
a DM saying what the engine did; nobody else gets the tools or can press the card.

#### Step 3.1: the proposer socket's routes (Size: S)
- Acceptance criteria:
  - The proposer's socket answers `GET /v1/updates`, `POST /v1/updates/check` (202),
    `POST /v1/updates/apply`, `POST /v1/update-all`, `GET /v1/requests/{id}` (read-only: the op or
    run started for that request id, if any), and `GET /v1/ops/{id}` for ops and runs it
    started (state and each entry's outcome in fixed fields: no person's name, Discord id or engine
    words), on its positive list, to the proposer's uid alone. Every entry the page may
    update, plumbing included (Ronnie, Dec 5). Its 30 s write timeout holds: every write
    answers once the engine has accepted it. `POST /v1/updates/apply` and `POST /v1/update-all`
    take a request id (Lumi's approval id, `^[A-Za-z0-9_-]{1,64}$`, else refused) that the
    engine records in memory before it takes the lock (the newest 256 kept), and keeps with
    the op or run once journaled: a
    repeat with the same request id answers the op or run it already started for it, never
    "busy", so a retried or recovered press never starts a second one; a repeat that comes
    while the first is still in rule 4.1's checks waits for that outcome (at most their
    20 s) and answers it.
  - The engine starts at most two updates of one entry from Lumi in 24 hours, counted from
    journaled ops whose `Who` is `lumi` (so a restart doesn't reset it); a repeat of a
    request id doesn't count again, and an Update all run counts once for each entry it
    updates. A third is refused, saying so in fixed words, so a misbehaving mcp-store
    can't keep updating a failing plumbing image (a proposer test covers it). In an Update
    all run, an entry past its limit is skipped (listed with that reason) and the run goes
    on.
  - Ops started there are recorded as Lumi's (`Who` gains `lumi`), with the owner's Discord
    user id for the record only (rule 10): `Who.Check` accepts it, the log's `from()` says
    "from Lumi" (never "from the command line"), and the page's From column says "Lumi".
  - CLAUDE.md says plainly that this socket can now stop and recreate containers, plumbing
    included, and that the engine can't see the owner's press: only Lumi's code (no lane
    lists `store.update` or `store.update_all`) stands between the socket and an update.
    The image ids a card binds only stop a stale press; anything holding the socket can
    read the current ones.
- Verification command: `go vet ./... && go test -count=1 ./...`
- Files likely touched: `store/api/propose.go`, `store/engine/journal.go` (`Who`, `from()`), `store/page/*` (the From column), `cmd/aurora-store/main.go`, `CLAUDE.md`
- Test seams: the proposer tests over a real socket (`TestTheProposerIsAnsweredOverARealSocket`).
- Blocked by: 1.4

#### Step 3.2: Lumi's tools and card (lumi repo, Size: M)
- Acceptance criteria:
  - As the Store drafts' card is built (`lumi.suggest_app` and `storedraft`): mcp-store gains
    `store.updates` and `store.check_updates`, both read tier, the owner's alone, in a DM, in
    the admin lane (`ToolsFor`; a check changes no container, and the engine throttles it).
    The model gets `lumi.suggest_update` (an app tool like `lumi.suggest_app`), which only
    puts up a card in that DM: an entry or all, with each entry's name and both images' dates.
  - mcp-store's `store.update`, `store.update_all`, `store.op` (reads `GET /v1/ops/{id}`)
    and `store.request` (reads `GET /v1/requests/{id}`) are internal, like `store.propose`: only Lumi's code calls them. One list holds the
    Store tools no lane may list, which `internal/config`'s lane rules enforce, with a test
    that fails for a new changing tool not on it.
  - The card is its own kind (`PressOwner`, `CardsHere`): only the owner's press applies it,
    and the press calls `store.update` or `store.update_all` from code, with its approval id as
    the request id, and with the image ids the
    card showed. The press's run ends once the engine has accepted the op (its id answered),
    well inside Discord's 15 minutes. mcp-store's `engineTimeout` (15 s, in
    `internal/store/engine.go`) is raised for the two update writes to 35 s, past rule
    4.1's 20 s and the proposer's 30 s write timeout, so an ordinary press never reads as a
    lost answer.
  - A follower, separate from the card's press, keeps each accepted op or run id in
    `internal/state` (a table of its own), follows it through `store.op` to its end however
    long it takes (Update all can take hours), picks up where it was after a restart, and
    then says in the owner's DM what the engine did, from the op, never the model's guess.
  - A press whose answer was lost (mcp-store's retry, or a restart: the kind's Recover) sends
    the same request again, with the same request id and image ids, but only within 15
    minutes of the press: the engine answers the op or run it already started for that
    press, starts it if it never got it, or refuses it as stale; the answer's id goes to the
    follower. Past 15 minutes it sends nothing (implementer's choice, so no update starts
    long after the press): it looks the request id up (`GET /v1/requests/{id}`, read-only,
    like storedraft's `settle`), hands an op or run it finds to the follower, and otherwise
    says plainly it can't tell whether the update started, and to look at the Store page.
    One card's press never picks up another card's op.
  - As Store drafts 2.6's claim checks do for drafts: a reply that says an entry was
    updated, or is up to date, is checked in code against the op's outcome and the engine's
    list, and corrected when they don't back it (a card being up isn't an update).
  - The card also covers an entry in `failed last time` ("Try again"), as the page does,
    and says so plainly when the engine refuses a press for its daily limit (step 3.1).
- Verification command: `go vet ./... && go test -count=1 ./...` (lumi)
- Files likely touched: `internal/store/*`, `cmd/mcp-store`, `internal/config/config.go`,
  `internal/agent/agent.go`, `internal/bot/storeupdate.go` (new), `internal/state/*`,
  `internal/bot/*`, `deploy/lumi.yaml`, `README.md` (which says lumi-gate never restarts
  Tinyauth or the VPN and that Lumi can't touch Docker: it now says that mcp-store, through
  the Store and the owner's press, can recreate every listed container, Tinyauth and
  wg-easy included, by Ronnie's choice)
- Test seams: mcp-store against a fake socket; config's lane tests; the card's press and its
  refusal of anyone but the owner; the follower across a restart.
- Blocked by: 3.1

### Phase 4: deploys
Each step deploys from merged `main` in order, with its own runbook, after copying the
Store's programs (`.bak-u<step>`, as earlier deploys did). Steps 1.1 to 1.4 (with 1.2b and
1.2c) ship as one deploy, with one backup of the programs and one runbook
(`docs/container-updates-deploy.md`). #55 merged with earlier versions of 1.2c and
1.3, so the release uses green `main` after the final #51 and #54 safety follow-ups.
This keeps 1.3's probes and recovery safeguards in the first update-capable release. The one
exception (Ronnie, Dec 5): step 1.1 alone reaches the server earlier, with
`plans/archive/desktop-drafts.md`'s step 3.2 deploy, after its rule-9 pre-checks. 1.1 has
the check and no update op, so that deploy needs no probes, and 1.2 merges only after it. Its
first real update is a Store app (Bazarr), then one media app. Each plumbing entry's
updates are run from the server's command line (`aurora-store updates apply`), with a root
SSH session kept open as the way back in (for wg-easy, one that doesn't run through the
VPN), until one update of that entry has ended `done` (one that was put back doesn't
count). The main socket identifies root from peer credentials. Under the operation lock,
the engine requires an individual root `update` recorded as `done` for that entry in the
journal before the page can update it or try again. The same check applies to every
Update all run, even one from root with a single entry. A guarded entry is skipped with
a fixed reason and no update op. Other entries can proceed. A successful settings
change, scan, bulk operation or update of another entry never grants permission.
A missing record leaves the entry protected. Existing journal safety checks still apply.

`GET /v1/updates` derives `first_update_required` from the journal. For guarded candidates
the page explains the manual step in place of Update or Try again and excludes the
entry from its bulk selection and count. A stale form still faces the engine check.
The CLI can always attempt the individual update subject to normal preflight.
Lumi cannot update infrastructure even after success (see the current Phase 3 contract).

The runbook also says what a
compose upgrade does (rule 3: the dry-run guard refuses until its lines are added, and every
entry may read `settings changed`), how to bring a `split` pair level, how to free an entry
that reads `settings changed` while its tag has also moved (neither an update nor
apply-settings takes it: tag the running image back onto its reference by hand, run
apply-settings, then update), and that an engine
start with an update to put back runs that put-back's probes (up to 10 minutes) before it
serves, so meanwhile the page and Lumi read the engine as not answering. It also says:
never run `stack update`, `setup.sh`, `stack install` or `stack remove` while a Store op
runs or one is `rollback_failed`, or an Update all run is open; while an update is `rollback_failed` after a failed restore, its files
are half restored and its tag is where the passes left it (the new image until a pass has
retagged it, the old one after), so never start it by hand (run
`aurora-store recover`); when a put-back's probe failed but the old version is up, `recover`
probes it again and keeps what it wrote (use `--restore-again` only if the new image ran on
the restored files where the engine couldn't see it); and an `abandon` leaves the app's tag
wherever the op left it, possibly on the failed image, so after one, check the tag and put
the rollback image back on it by hand before anything runs `compose up` there. A rollback of the programs to an engine without updates: first turn off Lumi's update
card (3.2's lines in `lumi.yaml`), check no `update` or `apply_settings` op or update-all run is open (also
before every deploy of the programs, not only a rollback) (an older
engine can't put one back), then roll back as CLAUDE.md says.

## CLAUDE.md, as the steps change it

Each step's PR updates the invariants it changes: what the page may ask and its routes (2.1);
the proposer's positive list (nine routes as built: `docs/lumi-updates.md`), and what it can change (3.1); `Who` (`lumi`);
the tile's counts (2.2); Activity; "On the server the engine writes only" (it now also pulls
and tags images, stops and recreates the listed containers in their projects, restores
database files with their owners and modes in the listed apps' settings folders, makes and
removes its one empty `.aurora-store-check-<random>-a` file, renamed to `-b`, there (rule 4.1; an engine
that dies between leaves them, and the next 4.1 in that folder removes any empty ones), and keeps
scratch overrides in its own state folder, and a put-back removes a stopped container not
made from the rollback image before compose makes it afresh, never its volumes, never
forced); the moments a put-back can't close (rule 5.3: the instant between its last
`State.FinishedAt` check and `docker rm`; and for a container with an anonymous volume, between
its last check that it's still stopped and compose's own stop of it, a restart from outside
could still run the new image on restored files; and the instant between rule 4.6's last
still-stopped check and 4.7's recreate, where what an outside start of the old version
writes is restored over by a put-back's first pass and kept only in the set-aside file); "The Store never deletes app data" (the new
version's files a put-back replaces are renamed aside in the app's own folder and kept, not
deleted); the secrets list (the
journal's database copies); `stack update` and the other pulls (the decision log's row),
and that a restart during an update (Lumi's `ops.restart`, a `docker restart`) is caught
and put back (rule 4.6); the programs' backup names
(`.bak-u<step>`) and the rollback order above; and, in the Workflow section, that Phase 1
of this plan deploys as one (the decision log's row), except 1.1, which goes with desktop
drafts 3.2 (`plans/archive/desktop-drafts.md`).

## Decision log

| Decision | Chosen option | Why |
| --- | --- | --- |
| Where the buttons live | The Store page and Lumi (Ronnie, Dec 5) | Homepage can't run actions; both ask the one engine |
| What can be updated | Store apps, media apps (Homepage and Seerr included), monitoring, plumbing (Ronnie, Dec 5) | Everything that pulls from a registry, but Lumi and pinned images |
| How updates are found | A nightly check and Check now (Ronnie, Dec 5), by registry digest, downloading under the engine's own name | A check must never move a tag something else may start |
| A failed update | The old image and its databases back (Ronnie, Dec 5) | Most apps upgrade their database at start; the old image may refuse it |
| Lumi's reach | The original Phase 3 proposal is superseded by the [signed single-app contract](../../docs/lumi-updates.md). Infrastructure stays excluded. | A successful manual update can enable the page and Update all only. |
| First infrastructure updates | Require a journaled individual root success per service before page updates, retries or bulk updates (Ronnie, Dec 10). | An operator verifies each route back into the server before unattended updates are possible. |
| Who uses it in Lumi | The owner alone, in a DM, pressing the card (Ronnie, Dec 5) | As Lumi's Store tools are today |
| Update all on a failure | Stop at the first failure, after putting it back (Ronnie, Dec 5) | One bad night can't spread |
| Update all's order | Store apps, media, monitoring, then Caddy, Tinyauth, wg-easy last (implementer's choice) | The ways in go last, after everything else has gone well |
| The tile | Shows the count, publicly (Ronnie, Dec 5) | The count only, never names |
| Changed settings | Refused by an update; applied by `apply-settings` on the server, or by a put-back when someone changed them after the update began (Plex's `VERSION`, to recover it), behind the dry-run guard (implementer's choice, for Ronnie's sign-off) | An update replaces an image, never settings changed by hand; a put-back that kept the old settings couldn't recover Plex |
| An app not answering before an update | Refused before anything changes; a put-back that changed nothing ends `rolled_back` with a warning if the probe fails (implementer's choice, for Ronnie's sign-off) | A put-back shouldn't lock the Store over an app that was down already |
| apply-settings when compose's dry run refuses its recovery | `settings_up` ends the op `done` with a warning, even when that leaves the app without a container (implementer's choice, for Ronnie's sign-off) | apply-settings never locks the Store: the settings were changed by hand, and the warning says what to fix |
| Shared images | sonarr + sonarr4k and radarr + radarr4k as one entry each, so Sonarr 4K can't be updated without Sonarr (a narrowing of "each one on its own"); a pair on two images is refused as `split` (implementer's choice, for Ronnie's sign-off) | One tag: moving it for one moves it for both, and it can't put back two images |
| What an update copies | A fixed list per entry; nothing for Homepage, Dozzle, Caddy and the Beszel agent (implementer's choice, for Ronnie's sign-off) | Named files can be checked and restored exactly; those four have no database an update migrates |
| Apps with no copy row | A draft or a later catalog app copies its whole settings folder, link-safe, refused above 2 GiB; every catalog app must have a row (implementer's choice, for Ronnie's sign-off) | A draft still gets copies, as Ronnie asked for every update |
| A desktop draft's copies | Its home folder but `.cache`, still refused above 2 GiB of what's left, and the Updates tab says up front when a desktop is too big (Ronnie, Dec 6): from step 2.1 each check measures every whole-folder entry (a draft's, AutoKuma's) that reads update or failed last time, within rule 4.1's bound and marks one over 2 GiB `too_big`, which the tab shows with no button (Ronnie, Dec 9); its update's rule 4.1 still decides | A browser's or Steam's cache is most of a desktop's folder and nothing a version migrates |
| A file with its copy's bytes but another owner, group or mode | Written back like any file that differs (implementer's choice, Dec 7) | The old version may not open a database the new one handed to another user |
| What a cut-short compose recreate leaves | A put-back removes the `<12 hex>_<name>` container compose left in the entry's project when it never started; one that has run stops the put-back for a person (implementer's choice, Dec 7, for Ronnie's sign-off) | Left, its name is in every dry run and the guard refuses every put-back; a container that never started holds nothing the app wrote |
| Compose's pulls during an update | Never: every compose up of an update or a put-back, and its dry run, runs with `--pull=never` (implementer's choice, Dec 7) | A service's `pull_policy: always` would replace the candidate or the old image just tagged back with whatever the registry has |
| settings_up's two real-Docker scenarios in step 1.2's list | Moved to step 1.2b, which has `apply-settings` and `settings_up` (implementer's choice, Dec 7) | 1.2 has no op that runs them |
| Refusals in Update all | Refused before anything changed (images changed since the list, rule 4.1's checks or rule 6's first checks): skipped, and the run goes on. Refused after the tag moved (the dry-run guard, Caddy's validate, rule 6's checks after the stop, a container restarted mid-copy): put back, and the run stops; Caddy's validate refusal reads `failed last time` only when the old image passes the same config (implementer's choice, for Ronnie's sign-off) | Nothing changed in the first cases; in the others something did, and the safe answer is to stop |
| A put-back run again | It never restores the copies over what the old version has written since it came back (but for Plex while it updates itself), unless `recover --restore-again` asks (implementer's choice, for Ronnie's sign-off) | A second pass after a slow probe would otherwise roll Plex's watch state or the arrs' history back to before the update |
| A database restore that fails | The put-back stops there and leaves the app stopped, `rollback_failed`, until `aurora-store recover` (implementer's choice, for Ronnie's sign-off) | Starting the old version on a half-restored database could corrupt it; down and intact beats up and damaged |
| Lumi's updates of one entry | At most two in 24 hours; Recover re-sends a lost press only within 15 minutes (implementer's choice, for Ronnie's sign-off) | A misbehaving mcp-store can't loop a failing plumbing update; no update starts long after a press |
| After a compose upgrade | Every update is refused until a reviewed PR adds that compose version's dry-run lines (implementer's choice, for Ronnie's sign-off) | The guard fails closed rather than trust output it hasn't seen |
| Projects not root's alone | Read `not root's` and refused (implementer's choice) | Compose there would act on files someone else may change |
| What a put-back replaces | Renamed aside in the app's own folder and kept, listed on the op's page (implementer's choice) | The Store never deletes app data |
| Old images and copies | Kept 7 days by the engine's own tags, then removed; no host-wide prune (implementer's choice, for Ronnie's sign-off) | A week for a manual rollback, like the Recycling Bin |
| Tinyauth's page check when it couldn't tell before the update | Doesn't count, as a page already off doesn't: only on before and off or can't tell after puts it back (implementer's choice, Dec 8) | The update can't have changed what an earlier check couldn't read; refusing instead would block every Tinyauth update while Docker can't be read |
| Caddy's rule 4.1 one try | The whole of its update's judgement (Tinyauth, the summary route, the guarded paths), not the summary route alone (implementer's choice, Dec 8) | A guard already failing with the old Caddy would otherwise mark the new image failed |
| How Caddy's validate tells a refused config from compose's own errors | setup.sh's validate run in the image's own shell (`--entrypoint /bin/sh`), which turns caddy validate's exit 1 into 86; only 86 is a refusal, and every other outcome (compose's 1, no `/bin/sh` in the image, a timeout, a stop) can't tell, the entry left `update` (Ronnie, Dec 8) | Compose's own errors exit 1 as caddy validate's refusal does (measured on compose 5.8.1), so a compose or Docker error followed by the old image's pass marked a good Caddy failed (PR #54's review round 1); the other options (a control run, reading the output, a kept container) were inexact or left the engine a container to remove |
| An entry's op page before the Updates tab | Found from the op itself (its kind and entry), not the engine's update list (implementer's choice, Dec 8) | `GET /v1/updates` is root's until step 2.1, so the page can't read the list |
| Update all's outcomes beyond the four | `not put back` for an update that ended `rollback_failed`, `left for recover` for one the engine stopped during (its next start puts it back), beside `done`, `put back`, `skipped` and `not reached` (implementer's choice, Dec 8; for Ronnie's sign-off: it changes 1.4's criteria) | Neither is put back yet, and each needs its own next step |
| An update whose end the journal couldn't record, in a run | The run stops there, the entry `done` with that reason, and recover records the end rather than putting it back; each entry also starts only when `ready()` lets a lone Update start (implementer's choice, Dec 8, from PR #55's review; for Ronnie's sign-off: it changes 1.4's criteria) | Going on would start updates with the journal broken, and a second unrecorded end would replace the first, so recover would put a finished update back |
| A run on the proposer's socket | `GET /v1/ops/{run id}` answers on the main socket from 1.4, on the proposer's only once Lumi can start a run, which 3.1 as built can't (implementer's choice, Dec 8; for Ronnie's sign-off: it changes 1.4's criteria) | Lumi has no run to read before then, and the proposer's socket gains no route without a use |
| The page's `opIDRE` and a run's id | `opIDRE` never takes a run's id: an app's op page answers one 404. Step 2.1's run view has its own route, `/updates/runs/<run id>` (implementer's choice, Dec 8 and 9; for Ronnie's sign-off: it changes 1.4's criteria) | A run has no app, and no page shows one before the Updates tab |
| The nightly check during a run | Skipped, and once the run ends the list's note says the night's check was skipped (implementer's choice, Dec 8) | The run holds the lock; the next night's check reads what the run left |
| Update all from the command line | Sends only the entries reading `update`, and names the `failed last time` ones it leaves out (implementer's choice, Dec 8; for Ronnie's sign-off: 1.4's criteria say the command line passes the list it reads, `failed last time` listed as skipped) | The engine would skip the rest anyway; the run's record lists what it was asked |
| Phase 1's deploy | Steps 1.1 to 1.4 (with 1.2b and 1.2c) in one deploy. #55 merged before the final #51 and #54 safety follow-ups, so use green `main` after both follow-ups. 1.1 alone went earlier, with desktop drafts' 3.2 deploy (Ronnie, Dec 5). | One backup and one runbook, with 1.3's probes and recovery safeguards in the first update-capable release. |
| Check timing and limits | 03:17 nightly, Check now at most every 15 minutes, 10 GiB free before pulling, 5 GiB left after an update's copies (implementer's choice, for Ronnie's sign-off) | Clear of Speedtest Tracker's 4:30 test; Docker Hub's anonymous limits; room for a candidate |
| Lumi's list and Check now | Read tier, no card (implementer's choice, for Ronnie's sign-off) | A check changes no container; the engine throttles it |
| A failed-last-time entry | Update all skips it; its own Update ("Try again") retries it (implementer's choice, for Ronnie's sign-off) | A known-bad image shouldn't stop every night's run |
| Nightly checks | Not journaled ops, not in Activity; the Updates tab shows the last one (implementer's choice) | A daily line and journal folder for a read-only check is noise |
| A new version that ran before the copies were complete | The put-back starts nothing: it stops the entry's containers, leaves the tags, and ends `rollback_failed` for a person (Ronnie, Dec 7) | The old version would open files the new one may have migrated; down and intact beats up and damaged |
| The engine's start and a `rollback_failed` update | Left as it is, for `aurora-store recover`; an update it went down during is put back as before (implementer's choice, Dec 7, from PR #47's review) | A pass stops a running app and restores a self-updating one's copies over what it wrote since; at a reboot nobody asked for that |
| Locally built images | Never on the update list (Ronnie, Dec 7) | On the containerd store they read as the registry's, and the check would offer the registry's image over them |
| A moved tag onto the failed image | The check asks the registry anyway, in step 1.2b (Ronnie, Dec 7) | Otherwise the entry reads `failed last time` until someone pulls again |
| Candidates of entries missing or stopped | Removed after 7 days, in step 1.2b (Ronnie, Dec 7) | They'd stay on disk for good |
| `stack update` and other pulls | Left as they are. CLAUDE.md and the runbooks say not to run `stack update`, `setup.sh` or `stack install` while a Store op runs or one is `rollback_failed` (none takes the engine's lock), and that they, and a Store reinstall's pull, bring in new images without copies or a probe (implementer's choice, for Ronnie's sign-off) | Not asked for; a check reads their effect as an `update` whose tag moved |

## Not yet specified

- Step 1.2's items, answered at pickup (Dec 6, from the server, names and sizes only): the
  rows above for Tinyauth and wg-easy; the databases' sizes (Plex's library 112 MB and
  blobs 205 MB, Sonarr 162 MB, Radarr 62 MB, Emby 47 MB, Prowlarr 40 MB, Bazarr 20 MB,
  everything else under 6 MB); compose 5.8.1 and Docker 29.10.1 on the containerd image
  store, with dry-run lines ` Container <name> <Verb> ` (a space first and last, no
  `DRY-RUN MODE` prefix; up to date `Running`, on the candidate `Recreate`, `Recreated`,
  `Starting`, `Started`), and the lines for making a missing container (`Creating`,
  `Created`) captured by the real-Docker job on 5.8.1, Dec 7.
- Step 1.3: Tinyauth v5's health path (on 127.0.0.1:3010): answered Dec 10. It's
  `/api/healthz` (Tinyauth's from v4 on, per its v3 to v4 guide); `/api/healthcheck`,
  which Tinyauth's API reference still listed on Dec 10, answered 404 on the live v5.2.0
  in Phase 1's step 0.6 probe before section 9.1, holding Caddy's and Tinyauth's first
  updates until the fix's deploy (#60; live since #68's deploy, Dec 21, at the latest).
- Step 2.2: the card's field label is `Updates` (#68). Homepage's `customapi` showed the
  three numbers in a desktop browser on Dec 22 (ClickUp's 4.2, which still wants the
  Updates tab on a phone).
- Step 1.2, desktop drafts: answered by Ronnie, Dec 6 (the decision log's row).
- Step 1.3, how Caddy's validate tells a refused config from compose's own errors:
  answered by Ronnie, Dec 8 (the decision log's row).

## Always / Never

- Always: one op at a time; journaled updates; put back on failure; names and image ids from
  the engine's own list only.
- Never: Lumi's project or a pinned image; an app's tag moved outside an update; a
  project's compose file, `.env` or Caddyfile written (the engine's scratch overrides live in
  its own state folder); a path, project or image from the page or Lumi; an
  update applied by the nightly check (it only checks); a host-wide prune; app data deleted;
  a file read or written through a link; a container on no list.

## Progress

| Step | Status |
| --- | --- |
| 1.1 the list and the check | merged (#42, Dec 5); deployed with desktop drafts 3.2 |
| 1.2 update one | merged (#47, Dec 7); deployed Dec 8 |
| 1.2b apply-settings | merged (#49, Dec 8); deployed Dec 8 |
| 1.2c the deployed page names the new ops | merged (#51, Dec 8); deployed Dec 8 |
| 1.3 plumbing and monitoring | merged (#54, Dec 8); deployed Dec 8 |
| 1.4 update all | merged (#55, Dec 8); deployed Dec 8 |
| 2.1 Updates tab | merged (#58, Dec 9, after Phase 1's deploy); live (#68's deploy, Dec 21, at the latest) |
| 2.2 tile count | merged (#68, Dec 21); deployed Dec 21, the public count matching the saved list. The card showed its count in a desktop browser on Dec 22 (ClickUp's 4.2). |
| 3.1 proposer routes | merged (#67, Dec 17) as `docs/lumi-updates.md` has them; live (#68's deploy, Dec 21, at the latest). Its independent review ran on Dec 22, after the merge, and found no way past the owner's approval; its follow-up (approvals and checks refused before the engine's lock, refused approvals logged, the policy file's owner and mode checked, and tests for what had none; #70) deployed Dec 22 |
| 3.2 Lumi's tools and card | merged (Lumi #97, Dec 17); its approvals on the server remain in ClickUp's 4.3 (before it, Lumi had a read-only `store.updates`, reading the cached list, since Lumi #80, offered only with `experience.admin_assist` on; whether the server's `lumi.yaml` turns it on isn't recorded) |
| Deploys | Phase 1 deployed Dec 8 at 22:46 Indianapolis from 28389f0 (the engine unit's start and the archive's commit): Bazarr and Prowlarr updated, the nightly check ran; the plumbing entries' first updates (its section 9) still to come for all three on Dec 22. #68's merge (49d52c0) deployed Dec 21, between 21:04 and 21:21 Indianapolis (inferred), with every change to the Store's programs since Phase 1 (CLAUDE.md's `server/` section). #70's merge (29ee548) deployed Dec 22, between 04:15 and 04:44 Indianapolis (inferred). ClickUp's 4.2 (the Updates tab and card, live: seen on a desktop Dec 22, a phone to come) and 4.3 (Lumi's approvals, live) to come |
