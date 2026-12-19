# Ludock 1.0 self-update fixtures

[`TestReadsSelfUpdatesRecordedBy10`](../../../release_test.go) reopens
installations captured during or after an update from 1.0.0 to 1.1.0.
**Never regenerate these fixtures to make a test pass.** A failure can
mean the new code misreads a saved update or can’t resume it.

## Files

- `data.tar.gz` holds the committed database, identity key and any remaining
  `ludock.db.before-update` copy. Read `ludock.update` for the update record.
  The `probe` setting is `before` in the copy and `after` following a later write.
- `docker.json` holds `fakedocker.Container` records for Ludock, the
  surviving helper or replacement, and a game.

## Completed attempts

| Folder | Recorded outcome |
| --- | --- |
| `succeeded` | `succeeded` |
| `current` | `current`. The tag still pointed to the running image. |
| `put-back-restored` | `put_back`, `restored`. The replacement migrated the data and reported unhealthy. |
| `put-back-kept` | `put_back`, `kept`. Startup failed and the copy was gone. |
| `put-back-not-restored` | `put_back`, `not_restored`. Startup failed and Docker couldn’t show the helper. The copy remained. |
| `failed` | `failed`. Docker refused to create the replacement. |
| `interrupted-leftover` | `interrupted`. Removal of the original failed. The replacement runs under its temporary name with the copy. |

## In progress

All three records say `updating` and keep the database copy.

| Folder | State at restart |
| --- | --- |
| `updating-succeeded` | Helper finished, replacement has Ludock’s name |
| `updating-put-back` | Helper finished, original restarted on migrated data |
| `updating-owner-restarted` | Helper killed mid-swap, owner starting the original |

## Provenance

A temporary test used the `TestSelfUpdateOrder` rig at `a00b4e37` on
2026-11-26 with `/var/tmp/ludock-1.0-self-update/<name>/data`. It saved
completed attempts after the named container recorded the outcome and
paused all Docker requests for in-progress snapshots.
