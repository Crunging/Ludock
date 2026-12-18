# Development

[Editing rules and checks](../AGENTS.md) · [Quick start](../README.md) ·
[Owner guide](GUIDE.md) · [Reference](REFERENCE.md)

## Local development

Use the Go version in [go.mod](../go.mod). Run
[scripts/dev.sh](../scripts/dev.sh) to generate templates and build Ludock
with the in-memory Docker daemon.
Open <http://127.0.0.1:3000> within ten minutes or use the printed setup
code. Rerun after edits. State lives in `data/dev/`. Override the address
with `LUDOCK_LISTEN`.

Use `data/dev/bin/ludock setup alex` or `data/dev/bin/ludock login alex` in a
second terminal for the same instance. Set `LUDOCK_URL` if you changed its
address. For a separate session, set `LUDOCK_SESSION_FILE` to a path under
`data/dev/`.

The panel and command line share request handlers in `internal/web/routes.go`.
`endpoint` registers the browser path and its `/api/v1` counterpart. Both use
the same services and authorization checks. Keep durable job requests in
`internal/app/operations.go`. Return only fields the caller can see in the
panel and add the command with its help text in `internal/cli/cli.go`.

## Checks

Run `node --test e2e/cli.test.mjs` with Node 24 and Go to exercise the
commands and shared API. Each test gets a temporary installation and fake
Docker. No npm install or browser is needed.

For browser tests, run `npm ci` and `npx playwright install chromium` once
in `e2e/`. Use `LUDOCK_E2E_CHROMIUM=/path/to/chrome` for an installed browser.
The phone test needs full Chromium. From `e2e/`, choose the checks you need.

- `npm test` runs the CLI suite and all panel journeys in parallel with one build.
- `npm run test:smoke` runs the CLI suite and panel journeys tagged `@smoke`.
- `npx playwright test` runs just the panel journeys.
- `npm run test:games` compares fake games with the recorded
  [real games](#parity). CI runs these in a separate job.

Check shared behavior once. Use Go for permissions, failures and timing,
and the CLI for workflows through the running application. In the browser,
use `submitTo` from [fixtures](../e2e/journeys/fixtures.mjs) to check a
form's destination and fields when the result is covered elsewhere. Let
the server answer when the test needs to see what happens next, such as
keeping a draft after a refusal or updating another open tab.

From the repository root, narrow a run by test name.

```sh
go test ./internal/jobs -run TestRestore
node --test --test-name-pattern='schedule' e2e/cli.test.mjs
(cd e2e && npx playwright test journeys/files.spec.mjs -g 'Unpack')
```

Run `node scripts/test-go.mjs origin/main` for affected Go packages with
race detection. This includes uncommitted edits. Omit the base to run them all.
[CI](../.github/workflows/ci.yaml) has the complete Go commands.
[ci-jobs.mjs](../scripts/ci-jobs.mjs) selects which PR jobs run. For a
change confined to the remote client, CI runs the command suite and
browser tests tagged `@cli` that use it. Main runs every suite.

### Journey isolation

[Playwright](../e2e/playwright.config.mjs) runs the real binary against
`cmd/fakedocker`. Each journey worker starts one stack and reuses it across
files. Retries start a fresh worker and stack. Use
[fixtures](../e2e/journeys/fixtures.mjs) to leave shared servers ready for
the next file.

- Prefer `ownServer` for mutations. Use `stoppedServer` when only backup
  contents matter. Use `session()` for another user and
  `page.context().newPage()` for another tab. First-run cases can use
  `freshStack` from [setup.mjs](../e2e/setup.mjs).
- Enable parallel mode only for independent journeys. Use `--workers=1`
  to reproduce shared state. A flaky retry still fails CI.
- For periodic work, prefer a Go test with a controlled clock. A CLI test
  can use its stack's `restart()` to run work that is due at startup.
- Set `LUDOCK_E2E_LOGS=1` to see process output or `LUDOCK_E2E_KEEP=1` to
  keep test data. Allow 8 GiB free in the temporary directory or
  `~/.cache/ludock-e2e`. `LUDOCK_E2E_PORT` sets the first port if needed.

### Measuring

Build with `-tags pprof` and set `LUDOCK_PPROF=127.0.0.1:6060`. That
listener exposes profiles at `/debug/pprof/` and the SQL statement count
at `/debug/queries`. The fake daemon records requests at `/fake/requests`
and game console connection counts at `/fake/rcon`.

### Screenshots

Run `(cd e2e && node screenshots.mjs)` to rebuild the README captures
in `docs/screenshots` with the demo game data.

The small worlds on the server list are original Blender scenes. The app
ships only their transparent WebP renders. To edit or render one, run
`uv run --python 3.11 --with bpy==4.5.3 scripts/worlds.py /tmp/worlds --blend valheim`.
Omit the game ID for all worlds. Copy finished WebP files to
`internal/web/assets/worlds/`.

## Parity

- **Docker.** CI compares the trace with real Docker on main and on pull
  requests that [can affect the comparison](../scripts/test-go.mjs).
  When `TestMatchesRealDocker` detects a difference, review
  the `docker-engine-trace` artifact. Copy the complete `docker.trace` to
  `internal/docker/fakedocker/testdata/`, rerun the test and align the fake.
- **Games.** Add games in [games.mjs](../e2e/real/games.mjs). The `parity`
  flag opts a game into both the real and fake comparisons.
  Only the fake comparison build shortens the warning countdown to five
  seconds and the wait after a synchronous save to one millisecond. It
  still checks the warning the player received and the shutdown order.
  The real recordings use the full waits.
  [Game parity](../.github/workflows/game-parity.yaml) chooses real runs
  via [matrix.mjs](../e2e/real/matrix.mjs). On a mismatch check the
  `real-game-<game>` artifact. Review the diff and require a final
  `recording: complete` before copying the entire recording into
  `e2e/parity/traces/<game>.trace`. Fix the fake and rerun, for example
  `(cd e2e && npm run test:games -- -g 'terraria$' --workers=1)`.
  For a partial recording, fix the failing step and repeat the real run.
- **Alerts.** [The delivery workflow](../.github/workflows/alerts.yaml)
  uses local receivers. Discord and Telegram are checked by request shape.

## Disposable Docker only

Never point these checks at real servers. A native Ludock process needs
`LUDOCK_DOCKER_SOCKET` on a dedicated test daemon and a digest-pinned
`LUDOCK_HELPER_IMAGE` matching the running version. Container installs
use their own image. Check the Docker CLI context separately.

### Container journeys

```sh
docker build --pull --no-cache-filter runtime -t ludock:test .
(cd e2e && LUDOCK_DOCKER_E2E=disposable-daemon npx playwright test -c docker.config.mjs)
```

### Real game servers

Use the [manual rig](../e2e/real/rig.mjs) for a game without a trace.
It runs one game at a time and publishes on loopback. Build the image
as above. For Minecraft, setting `MINECRAFT_EULA=TRUE` accepts the
[Minecraft EULA](https://aka.ms/MinecraftEULA).

```sh
cd e2e
export LUDOCK_DOCKER_E2E=disposable-daemon
node real/rig.mjs up terraria
node real/rig.mjs bot Steve
node real/rig.mjs remove terraria
node real/rig.mjs down
```

Stop the bot with Ctrl-C. Terraria bans by address and all bots share one.
Use `LUDOCK_RIG_DIR` for a separate empty working directory. `remove`
and `down` delete the rig's own project data and volumes. Images remain.
See [real-server coverage](REFERENCE.md#checked-on-real-servers). Only
Minecraft Java and Terraria were checked with players online. The other
games' live checks used empty servers, so they cannot confirm in-game
delivery of warnings.

## CI and releases

[Release](../.github/workflows/release.yaml) publishes `nightly` from
`main`. Merging the Release Please PR tags the version and publishes the
image. Stable releases also move the minor, major and `latest` tags.

With the default `GITHUB_TOKEN`, checks on the release PR wait for approval.
Review the changes and choose
[**Approve workflows to run**](https://docs.github.com/en/actions/how-tos/write-workflows/choose-when-workflows-run/trigger-a-workflow#triggering-a-workflow-from-a-workflow)
when prompted. A new push can require approval again. To start checks
automatically, configure `RELEASE_PLEASE_TOKEN` with repository Contents,
Issues and Pull requests write access.

## Dependency updates

- Update the Go version and Dockerfile Go image digest together.
- Pin actions to commit SHAs and images to digests. Run `scripts/check-pins.sh`.
- Map vendored files in [third_party/browser/package.json](../third_party/browser/package.json).
  Run `npm install --package-lock-only` there. Copy published files and
  licenses into `internal/web/assets/vendor`, verify with
  `scripts/check-vendor.sh` and run the journeys.
