# Interrupted work from Ludock 1.0

[`TestRecoversWorkInterruptedOn10`](../../../release_test.go) resumes each
installation after a crash or an unfinished operation. **Never regenerate
these fixtures to make a test pass.** A failure can mean an upgrade would
lose recovery state.

## What’s in a folder

| File | Captured state |
| --- | --- |
| `data.tar.gz` | Committed `ludock.db` and its identity key |
| `host.tar.gz` | Server folder `data/mc` mounted at `/data` and Ludock’s `backups`. Owners and times are zeroed. |
| `docker.json` | Fake Docker’s `fakedocker.Container` records, excluding Ludock itself |

The original host prefix was `/var/tmp/ludock-1.0-interrupted/<name>`.
The test maps helper paths into a temporary folder and rewrites the backup
path in rows and saved operations. Settings point to a different temporary
folder to simulate an owner changing destinations.

## Find a case

### Restores and undo

| Folder | State at capture |
| --- | --- |
| `restore-staging` | Unpacked into the stage, journal `staging` |
| `restore-moving-old` | Old data moved out, journal still `moving_old` |
| `restore-old-moved` | Ready to move new data in, `old_moved` |
| `restore-replaced` | New data in place before commit, `replaced` |
| `restore-rolling-back` | New data removed, old data staged, `rolling_back` |
| `restore-rolled-back` | Old data back, stage remains, `rolled_back` |
| `restore-committed` | Committed, replaced data still in the stage |
| `item-old-moved`, `item-replaced` | Corresponding restore states for the `world` folder alone |
| `restore-committed-pending` | Cleanup failed twice after commit. Server stopped later. |
| `restore-failed-pending` | Outside start interrupted restore. New data in place, server stopped later. |
| `undo-finished` | Removing the helper after `undoFinished`, journal `putBack` |
| `undo-stage-missing` | Stage moved out before undo, journal `stageMissing` |
| `needs-administrator` | Container recreated after `restore-replaced`. A second installation saved `needsAdministrator`. |

### Backups and restarts

| Folder | State at capture |
| --- | --- |
| `backup-copying` | Archive written before publication |
| `backup-stop-unconfirmed` | Docker stopped the game, awaiting confirmation |
| `backup-start-sent` | Backup recorded, Docker started the game |
| `backup-warning` | Players warned, countdown active |
| `backup-warning-resend` | Console unreachable before warning |
| `backup-started-then-exited` | Backup recorded, game exited before start confirmation |
| `restart-stop-unconfirmed` | Docker stopped the game, awaiting confirmation |
| `restart-recovery-start-sent` | Recovery confirmed the stop and sent a recorded start. Docker started the game before confirmation. |
| `restart-stop-confirmed` | Start sent after saving the stopped run in `stoppedRun` |
| `restart-backup-copying` | Restart’s backup written before publication |
| `recovery-restart` | Automatic restart sent stop. Input identifies the silent run and last answer. Monitoring recorded the attempt. |

### Schedules and image updates

| Folder | State at capture |
| --- | --- |
| `schedule-waiting` | Daily restart saved as `Waiting for players to leave`, no active job |
| `command-scheduled` | RCON command sent with schedule and revision recorded. Monitoring saved the last answer. |
| `update-created` | Replacement created under temporary name before saving its ID |
| `update-started` | Replacement started before verification |
| `update-original-removed` | Original removed, replacement still under temporary name |
| `update-replaced` | Replacement renamed, original policy applied, swap saved as `replaced` |

## Provenance

A temporary test ran `mc` against fake Docker. Restore cases began with a
backup and subsequent edits. At the selected helper step, Docker request
or wait, it captured SQLite with `VACUUM INTO`, host files and containers.
For undo, an outside start interrupted the restore before the game stopped
again.

| Pre-release commit | Cases |
| --- | --- |
| `7d004c0`, 2026-11-25 | Default, including `restart-backup-copying`, `restore-failed-pending` and `update-replaced` added during review |
| `3486aee4` | `restart-recovery-start-sent`, a second crash while recovering `restart-stop-unconfirmed` |
| `5a6b4609` | `backup-warning-resend`, `backup-started-then-exited`, `restore-committed-pending`, `schedule-waiting` |
| `a00b4e37`, 2026-11-26 | `restart-stop-confirmed`, both undo cases, `needs-administrator`, `command-scheduled` and `recovery-restart` |

`needs-administrator` also records ntfy, the join address, upload limit,
verbose logging, trusted proxies and an excluded container.
