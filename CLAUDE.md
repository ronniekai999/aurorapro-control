# AuroraPro Control: project rules

The AuroraPro server's stack scripts (`server/`) and the Store (`store/`, `catalog/`,
`deploy/`). Plan: `plans/store-plan.md`; tracker: ClickUp (AuroraPro › Lumi › Server).

## Workflow

- Branch from `main`; never commit to it directly. One PR per step or phase.
- Before a PR ships, an independent Opus 5.5 review (extra effort) reads the whole diff
  with the step's acceptance criteria, without the implementer's conclusions. Fix every
  high or critical finding and re-review until clean or lows-only. Exempt: a verbatim
  copy of a server file (its checksum against the server is the check) and docs-only
  changes, except to this file.
- Run `go vet ./... && go test -count=1 ./...` and `bash -n` on every shell script.
- Ronnie merges; nothing merges without his ask.

## Secrets

- Never commit, print, log or put in a test fixture a real key, token, password, hash or
  `.env` value. Fixtures use obviously fake values.
- Commands written for Ronnie print names, structure and counts only. Secrets are typed
  on the server or in a web page, never in a chat.

## Store invariants

- The page can only ask the engine to review, install or remove a catalog app with
  validated settings. It never sends an image, a path or compose text.
- The engine writes only `apps/<app>/`, `caddy-apps/<app>.caddy` and
  `/srv/appdata/<app>`; never the main Caddyfile, `docker-compose.yml` or `.env`.
- Every Store app is behind Tinyauth, listens on 127.0.0.1 only (Caddy runs on the host
  network and reaches apps by port), and never gets the raw Docker socket.
- Every file is backed up before it is changed. A step that fails puts everything back.
  The Store never deletes app data. One operation at a time.
- `server/` mirrors `/opt/mediastack`. A change there is a change to the live server's
  scripts and is deployed by copying, like Lumi's tarball.
