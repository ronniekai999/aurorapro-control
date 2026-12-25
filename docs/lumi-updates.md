# Lumi 2.2 single-app updates

Deploy the Store programs first using the existing Store upgrade procedure
with an idle engine, backups and the existing CLI and authenticated page
checks. An older Lumi continues to read the cached list. Run the owner DM
pilot after deploying the matching Lumi changes.

The proposer UID can ask for a fresh scan through POST /v1/updates/check
with {}. The scan downloads candidates under the Store's own tags. The same
engine lock and 15-minute manual cooldown cover the page, CLI and Lumi. Lumi
also waits 15 minutes from the end of its own last check, even one that failed
before it asked a registry anything. That costs the page and the CLI no wait,
and check_again below gives the shared cooldown only.
GET /v1/updates includes checking, partial and check_again when applicable.
POST /v1/updates/preview takes an app ID and returns a fixed card and whether
approval is configured. The Store generates the text from its saved scan
and inventory, including grouped services and both exact image IDs.
A running operation or unresolved rollback failure hides new approval
cards until the journal is clear. Existing operation lookups still work.

Each scan also reads the optional OCI label `org.opencontainers.image.version`
from the local images in the same inspection that reads their build dates.
Only short numeric versions with recognized suffixes appear on the card.
The publisher supplies this label. The running application may report a
different version. The Store still uses the full immutable image IDs to
identify the update. Older scans and missing or unsuitable labels leave
the build dates and IDs visible. A missing date is shown as unknown.

Cancel pending cards before upgrading the Store. Request a fresh card
afterward because the Store compares the signed message with the exact
text it would display now. Preview and approval perform no extra Docker inspection for labels.

## Enable execution

The default is off. Install the verifier from Lumi's deployment guide first.
Use its public verification key and the owner's Discord ID to create
`/var/lib/aurora-store/lumi-updates.json` as root, mode 0600, in the engine's
private state directory. Install via a temporary file and atomic rename.
The engine accepts it only as a plain file of root's (not a link), with no
permission for group or others, and at most 4 KiB. Otherwise approvals stay
off, as if it weren't there. Check it with
`stat -c '%U %a %F' /var/lib/aurora-store/lumi-updates.json`, which should say
`root 600 regular file`.

```json
{"owner":"OWNER_DISCORD_ID","public_key":"VERIFIER_PUBLIC_KEY_64_HEX"}
```

Only the verifier holds the private seed. This verification key is separate
from the Discord application's public key. Removing the policy prevents new
authorizations. Allow accepted operations to finish before rollback.

POST /v1/updates/apply takes an app, approval ID, signed press time and
Ed25519 signature. The verifier signs the UTF-8 lines below joined by LF
without a trailing newline, after validating Discord's signature, user,
DM, original card and affirmative button.

```
lumi-update-v1
owner Discord ID
approval ID
Discord signature timestamp in Unix seconds
lowercase hex SHA-256 of the exact message content
```

The engine regenerates the card, verifies the signature and time (60 seconds
with 5 seconds of forward skew), refuses a used ID and any update while an
operation isn't finished, and limits Lumi to two journaled starts per entry
per rolling day. It does this before it takes the update lock, so requests
that won't start an update can't keep the page or the CLI out, and again under
it. Then it consumes the ID durably before preflight. The small lumi-press-ID
records survive restarts and failed preflights. The engine rechecks live
images and applies its existing backup, recreate, health and recovery rules.

## Track a single approval

An HTTP 202 response gives the accepted operation ID. Check Store Activity
or `aurora-store status OP` for the outcome. Lumi can also read
`POST /v1/updates/lookup` using the original app and approval ID, even
if approvals have since been disabled. It never needs to resubmit a press.

A match returns `op` and the recorded `state` of `running`, `done`,
`rolled_back`, `rollback_failed` or `abandoned`. The last three may also
include the last recorded `phase` of `tagged`, `stopping`, `copying`,
`recreating` or `probing`. The engine records a stage before attempting
it, so this field alone cannot identify the cause of a failure. Owner
details, approval IDs, raw logs and error text stay private.

An empty `op` can mean that preflight is still pending. Older Stores
may return only `op`. Neither response confirms completion. Check Store
Activity before deciding whether to request another card.

A genuine approval refused before anything changes is in the engine's log once,
or twice if the engine was busy first, as "approved through Lumi" with the
reason, never with who approved it or the approval's ID (`journalctl -u
aurora-store`). A "running" line beside an update that ran means the same
approval was delivered twice at once. Genuine means signed for the
update the Store's list offers now: when the list or the policy has changed
since the card was made, the engine can't tell the press from a forged one and
logs nothing. A used approval sent again isn't logged either.

Caddy, Tinyauth and wg-easy are excluded even after a successful CLI update.
There is no proposer batch, repair or arbitrary Docker route. Keep the
existing CLI-first recovery procedure for infrastructure. The trusted
verifier and its keys must stay isolated from the bot and mcp-store.

## Pilot

Check the saved list against `aurora-store updates`. Ask once for a fresh
scan and verify the check completes and the cooldown holds. Preview an
eligible low-impact app and cancel. Verify no journal entry appeared.
Approve a fresh card only during a maintenance window. Compare the operation
ID, images, Activity origin and final health. Repeated clicks must leave
one journal record. If a check is incomplete, use the CLI to inspect it.
