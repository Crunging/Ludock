# Development

[Project rules](../AGENTS.md) · [Local setup](#local-development) ·
[Checks](#checks) · [Screenshots](#screenshots) · [Parity](#parity) ·
[Disposable Docker](#disposable-docker-only) · [Releases](#ci-and-releases)

## Local development

Use the Go version in [go.mod](../go.mod) and Node 24. From the repository
root, run

```sh
scripts/dev.sh
```

This generates templates and runs Ludock against `cmd/fakedocker`.
Open <http://127.0.0.1:3000> within ten minutes or use the printed setup
code. Rerun after edits. State lives in `data/dev/`.

In a second terminal, run `data/dev/bin/ludock setup crunging` for first setup
or `data/dev/bin/ludock login crunging` for an existing account. Match
`LUDOCK_URL` to any custom `LUDOCK_LISTEN` address. For a separate session,
point `LUDOCK_SESSION_FILE` inside `data/dev/`.

**Adding a command?** Use `endpoint` in [routes.go](../internal/web/routes.go)
for the panel and `/api/v1`. Share authorization and services. Return only
fields visible in the panel. Put durable requests in
[operations.go](../internal/app/operations.go) and help in
[cli.go](../internal/cli/cli.go).

## Checks

Test each shared workflow once. [Project checks](../AGENTS.md#checks-and-tests)
cover formatting, vet, staticcheck and generated files.

| From the repository root | Runs |
| --- | --- |
| `go test ./internal/jobs -run TestRestore` | One Go test group |
| `node scripts/test-go.mjs origin/main` | Affected packages under the race detector, including local edits. Omit the base for all packages. |
| `node --test e2e/cli.test.mjs` | Commands and shared API with a fresh fake stack per test. No npm install or browser needed. |
| `node --test --test-name-pattern='schedule' e2e/cli.test.mjs` | Matching CLI tests |

For browser tests, run `npm ci` and `npx playwright install chromium` once
in `e2e/`. Set `LUDOCK_E2E_CHROMIUM` to use an installed executable. The
phone check needs full Chromium.

| From `e2e/` | Runs |
| --- | --- |
| `npm test` | CLI and panel in parallel with one build |
| `npm run test:smoke` | CLI and `@smoke` journeys |
| `npx playwright test` | Panel only |
| `npx playwright test journeys/files.spec.mjs -g 'Unpack'` | One matching journey |
| `npm run test:games` | Fake games against [recorded results](#parity) |

Use [`submitTo`](../e2e/journeys/fixtures.mjs) to check a form’s route and
fields. Let the server respond when the browser outcome matters, such as
retaining a draft after a refusal. Tag journeys invoking the CLI with `@cli`.
Use Go for permissions, failures and controlled clocks. A CLI stack’s
`restart()` can trigger work due on startup.

### Journey isolation

[Playwright](../e2e/playwright.config.mjs) reuses one stack per worker
across files. Retries start fresh. A flaky retry still fails CI.

- Use `ownServer` for mutations or `stoppedServer` for backup contents.
  Leave shared servers ready for the next test.
- Use `session()` for a different user, `page.context().newPage()` for
  another tab and [`freshStack`](../e2e/setup.mjs) for first setup.
- Parallelize only independent journeys. Reproduce shared state with `--workers=1`.
- Allow 8 GiB free in the temporary directory or `~/.cache/ludock-e2e`.
  `LUDOCK_E2E_PORT` sets the first port. `LUDOCK_E2E_LOGS=1` shows process
  output and `LUDOCK_E2E_KEEP=1` keeps test data.

### Measuring

Build with `-tags pprof` and set `LUDOCK_PPROF=127.0.0.1:6060`. Inspect
profiles at `/debug/pprof/` and SQL counts at `/debug/queries`. Fake
Docker records requests at `/fake/requests` and connections at `/fake/rcon`.

### Screenshots

Run `(cd e2e && node screenshots.mjs)` to refresh `docs/screenshots` with
demo data. To edit a world, render its scene with Blender 4.5 from the
repository root.

```sh
blender --background --python-exit-code 1 --python scripts/worlds.py -- /tmp/worlds --blend valheim
```

Omit the game ID for all scenes. Ship only the transparent WebP files in
`internal/web/assets/worlds/`.

## Parity

### Docker

CI runs `TestMatchesRealDocker` on main and [affected PRs](../scripts/test-go.mjs).
On a mismatch, review the `docker-engine-trace` artifact. Copy the complete
`docker.trace` into `internal/docker/fakedocker/testdata/`, rerun the test
and align the fake.

### Games

Set `parity` in [games.mjs](../e2e/real/games.mjs) for both comparisons.
[Game parity](../.github/workflows/game-parity.yaml) selects real runs with
[matrix.mjs](../e2e/real/matrix.mjs). Only the fake comparison shortens
warnings to five seconds and synchronous save waits to one millisecond.
It still checks the message and shutdown order.

1. Review the `real-game-<game>` artifact and diff. If it doesn’t end in
   `recording: complete`, fix the failed step and rerun the real game.
2. Copy the whole verified recording to `e2e/parity/traces/<game>.trace`.
3. Fix the fake and rerun, e.g. `(cd e2e && npm run test:games -- -g 'terraria$' --workers=1)`.

[Alert checks](../.github/workflows/alerts.yaml) use local receivers.
Discord and Telegram checks compare request shapes.

## Disposable Docker only

**Never develop or test on a daemon hosting real servers.** Verify the
Docker CLI context separately. Native Ludock needs `LUDOCK_DOCKER_SOCKET`
on a dedicated test daemon and a matching digest-pinned `LUDOCK_HELPER_IMAGE`.
Container installs use their own image.

### Container journeys

```sh
docker build --pull --no-cache-filter runtime -t ludock:test .
(cd e2e && LUDOCK_DOCKER_E2E=disposable-daemon npx playwright test -c docker.config.mjs)
```

### Real game servers

For games without traces, build the image above and use the [manual
rig](../e2e/real/rig.mjs). It publishes one game at a time on loopback.
For Minecraft, `MINECRAFT_EULA=TRUE` accepts the [Minecraft EULA](https://aka.ms/MinecraftEULA).

```sh
cd e2e
export LUDOCK_DOCKER_E2E=disposable-daemon
node real/rig.mjs up terraria
node real/rig.mjs bot Steve
```

Stop the bot with Ctrl-C. Terraria bans by address and all bots share one.
Use `LUDOCK_RIG_DIR` for a separate empty directory. These commands remove
the rig’s project data and volumes but keep images.

```sh
node real/rig.mjs remove terraria
node real/rig.mjs down
```

See [real-server coverage](REFERENCE.md#checked-on-real-servers).

## CI and releases

[CI](../.github/workflows/ci.yaml) runs every suite on main.
[ci-jobs.mjs](../scripts/ci-jobs.mjs) selects PR jobs. Client-only changes
run the command suite and `@cli` journeys.

[Release](../.github/workflows/release.yaml) publishes `nightly` from main.
Merging the Release Please PR tags and publishes the version. Stable
releases also move the minor, major and `latest` tags.

With `GITHUB_TOKEN`, review the release PR and choose
[Approve workflows to run](https://docs.github.com/en/actions/how-tos/write-workflows/choose-when-workflows-run/trigger-a-workflow#triggering-a-workflow-from-a-workflow)
when prompted. A new push may need another approval. For automatic checks,
configure `RELEASE_PLEASE_TOKEN` with Contents, Issues and Pull requests
write access.

## Dependency updates

- Update Go and the Dockerfile Go image digest together. Pin actions by
  commit and images by digest. Run `scripts/check-pins.sh`.
- Map browser files in [package.json](../third_party/browser/package.json).
  Run `npm install --package-lock-only` there. Copy published files and
  licenses into `internal/web/assets/vendor`. Run `scripts/check-vendor.sh`
  and the journeys.
