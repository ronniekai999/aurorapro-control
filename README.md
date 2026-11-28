# AuroraPro Control

The AuroraPro media server's stack scripts, and the Store that installs apps on it.

## What's here

- `server/`: the stack as it lives in `/opt/mediastack` on the server: `setup.sh`,
  the `stack` command, `docker-compose.yml` and the `Caddyfile`. These came from the
  server first (Store S0, Nov 28, 2026); the server's copies were the only ones before.
  `docker-compose.override.yml` (the HUD theme) is managed by its own install script and
  stays on the server.
- `plans/`: the plans this work follows (`store-plan.md` for the Store).
- The Store, once built: a root engine on the server (`aurora-store`), the Store page
  behind Tinyauth, and the catalog of apps it can install.

## Rules

- No secret goes in this repo: no `.env`, login file, key, token or password. The stack
  reads those from `/opt/mediastack/.env` and per-app `.env` files on the server.
- Every change goes through a pull request, with an independent review before it ships
  (the rule and its one exemption are in `CLAUDE.md`).
