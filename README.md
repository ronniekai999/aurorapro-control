# AuroraPro Control

The AuroraPro media server's stack scripts, and the Store that installs apps on it.

[Dashboard installation and rollback](docs/dashboard-deploy.md) covers the optional
Aurora activity widgets, local icons and Store shortcut for Homepage.

## What's here

- `server/`: the stack as it lives in `/opt/mediastack` on the server: `setup.sh`,
  the `stack` command, `docker-compose.yml` and the `Caddyfile`. These came from the
  server first (Store S0, Nov 28, 2026); the server's copies were the only ones before.
  `docker-compose.override.yml` (the HUD theme) is managed by its own install script and
  stays on the server.
- `plans/`: the plans this work follows; finished ones move to `plans/archive/`
  (`store-plan.md`: the Store, S0 to S3, done by Nov 29; `store-drafts.md`: Store
  drafts, Lumi finding apps and the Store taking them as drafts, done by Dec 4;
  `desktop-drafts.md`: LinuxServer's desktop apps as Store drafts, done Dec 7).
- `docs/`: runbooks for deploying on the server (`store-drafts-deploy.md`: Store drafts'
  Phase 1; `store-s34l-deploy.md`: the first-admin check's lows, #38;
  `desktop-drafts-deploy.md`: desktop drafts' step 3.2, with container updates 1.1 and
  Lumi #78, run Dec 6 and 7; `nosuid-mounts.md`: the `nosuid,nodev` mounts of
  `/srv/appdata` and `/data`, since Dec 7, with their check and undo).
- The Store (`store/`, `cmd/`, `deploy/`): a root engine on the server
  (`cmd/aurora-store`) that reviews, installs and removes apps from a built-in catalog
  (Bazarr, Speedtest Tracker and Dozzle), and the Store page (`cmd/aurora-store-page`,
  `store/page`) at `store.<DOMAIN>`, behind Tinyauth, for the Tinyauth names in its
  settings only. The page reviews, installs and undoes a catalog app with its live
  steps, as `stack` does on the server; either way, each operation is recorded with who
  started it (`aurora-store activity`).
- Drafts (Store drafts): an app from LinuxServer's list that nobody has written a Store
  entry for, proposed by root on the command line, or by Lumi when the owner presses its
  card in his DMs (since Dec 4).
  A draft waits a week to be installed, and the engine builds everything it would
  install from the draft itself. The Store page lists the waiting drafts with the
  proposer's words set apart, and reviews, installs or discards one; once installed, a
  draft is an app like the catalog's (its page, its undo, `stack undo`). A draft is
  installed on the page only, never from the command line.
- The proposer's socket: `/run/aurora-store-propose/propose.sock`, for Lumi's mcp-store.
  It answers the `aurora-store-propose` system user alone (its own group only), and only
  the catalog's App IDs and the names a draft can't take, what's installed (App IDs only),
  the drafts list, a proposal (recorded as Lumi's) and the cached update list
  (app ID, state and check timing). Lumi 2.2 can request a throttled scan,
  preview one eligible entry, submit a signed owner approval and check the
  outcome using that approval and app ID. See
  [the deployment notes](docs/lumi-updates.md). The page and CLI use the main
  socket. `deploy/install.sh` makes
  the user and group and the tmpfiles entry for the socket's folder.

## The Store on the server

```
stack list              the built-in apps and the Store's catalog
stack review bazarr     what an install would do: files, checks (changes nothing)
stack install bazarr    the same review, then the install once you say yes
stack undo bazarr       take it out again (its settings folder and .env are kept)
```

Settings: `--subdomain <name>` (its address is `<name>.<DOMAIN>`), `--group <dashboard
group>`, `--no-kuma` (no Uptime Kuma check), `-y` or `--yes` (don't ask first).

Drafts, as root:

```
aurora-store propose <file>     keep a draft: one LinuxServer image, as JSON
aurora-store drafts             the drafts and their states (waiting, discarded,
                                expired, installing, installed, undone)
aurora-store discard <id> [-y]  set aside one that's waiting, expired or undone
                                (nothing else changes)
```

A draft is reviewed and installed on the Store page only. Once installed, `stack list`
shows it and `stack undo <app>` takes it out, as for a catalog app.

An install writes `apps/<app>/` and `caddy-apps/<app>.caddy` in `/opt/mediastack`, and
`APPDATA/<app>` for its settings. It checks each step (the app answers, Caddy serves
its address behind Tinyauth) and puts everything back if one fails. Every Store app is
behind Tinyauth and listens on 127.0.0.1 only. An app that joins the stack's network (to
reach the arrs) is refused while the stack's Docker proxy is on that network too; the
stack's `docker-compose.yml` keeps it on a network only Homepage shares. `aurora-store activity` lists what was
done; the journal is in `/var/lib/aurora-store/journal`. An operation that didn't end
cleanly (the engine stopped, or a put-back failed) stops new ones until `aurora-store
recover` puts it back (a retry runs only what's left), or, once you've looked at what it
left, `aurora-store abandon <op> <note>` sets it aside; that changes nothing on the
server.

Container updates, as root (the check changes no container; it runs nightly at 03:17,
Indianapolis time):

```
aurora-store updates            what each entry's last check found
aurora-store updates check      check now (at most once every 15 minutes)
```

Known gaps:
- If Tinyauth lets 127.0.0.1 through without a login (an IP bypass rule), the address
  check sees the app instead of Tinyauth's login and every install is put back.
- If the journal can't record how an operation ended (a full disk), the engine refuses
  new ones until `aurora-store recover` can record it; after a restart it puts that
  operation back instead, since it can't tell how it ended.
- The address check knows Tinyauth by its login redirect
  (`/login?redirect_uri=https://<address>/`) or a 401 carrying `X-Tinyauth-Location`. A
  Tinyauth version that answers some other way fails every install, which is put back.
- `stack update` doesn't update Store apps; Diun still says when one has a new image.
- An app's settings folder and `.env` are never deleted by the Store; delete them by hand
  to start an app from scratch.

Install or update the engine and the page: unpack the source into
`/opt/mediastack/store/src`, then
`cd /opt/mediastack/store && cp src/deploy/install.sh . && sudo bash install.sh`. The
first run asks for your Tinyauth user name (not shown as you type it) for the page.

## Rules

- No secret goes in this repo: no `.env`, login file, key, token or password. The stack
  reads those from `/opt/mediastack/.env` and per-app `.env` files on the server.
- Every change goes through a pull request, with an independent review before it ships
  (the rule and its one exemption are in `CLAUDE.md`).
