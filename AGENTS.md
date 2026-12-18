# Ludock

Ludock manages existing Docker game servers for an owner and friends.
Make it work without setup. Detect what you can. Give common tasks one
obvious path in plain language. Skip settings where one good default works.
Put rare options under Advanced, labels or environment variables.
Monitor by default. Require opt-in to stop or restart a server.
Never create servers or edit their definitions. Keep backups usable
as plain tar without Ludock.

## Start here

- `scripts/dev.sh` runs `cmd/ludock` against `cmd/fakedocker`. Never develop
  or test against a daemon hosting real servers.
- Under `internal/`, start with `app/app.go` for wiring, `games/` for game
  rules, `servers/` for discovery, `jobs/` for durable operations and
  `docker/fakedocker/control.go` for fake Engine controls.
- Follow requests from `internal/web/routes.go` to handlers, `views/*.templ`
  and `assets/` in that package. After template edits run
  `go tool templ generate -path internal/web/views` and commit the output.
- Use plain `rg` to find Go and template callers together. It skips generated
  views and vendored JS/CSS. Pass a file path or `--no-ignore-dot` to include them.
- Keep related code together. Comment only on non-obvious constraints,
  ordering, reasons or outside facts. Link to sources instead of copying
  them. Keep setup in `README.md`, owner tasks in `docs/GUIDE.md` and
  lookups and advanced options in `docs/REFERENCE.md`.
- Use Conventional Commits. Release Please owns versions, `CHANGELOG.md` and
  the release manifest. Never move published tags.

## Checks and tests

- Iterate with one package or journey. See [Development](docs/DEVELOPMENT.md)
  for commands, isolation, profiling and trace updates.
- For Go changes run `gofmt -l cmd internal`, `go vet ./...`,
  `go tool staticcheck ./...` and `node scripts/test-go.mjs origin/main`
  for affected packages and their callers under `-race`. If a test reads
  files outside its package, include those inputs in the selector.
- Test shared workflows with `node --test e2e/cli.test.mjs`. For panel
  wiring, check the submitted request with `submitTo` when the outcome is
  already covered. Keep browser journeys for behavior users see. Tag those
  that invoke the CLI with `@cli`. In `e2e/`, `npm run test:smoke` runs
  the CLI and key browser checks. Run affected journeys for visible
  changes and `npm test` for shared UI changes. Run `npm run test:games`
  separately to compare fake games with recorded real games.
- Keep the smallest test that catches a real regression. Name tests after
  behavior, e.g. `TestRestoreSpacePerDisk`. Extend an existing journey or
  table first. Exercise visible behavior through the binary. Use Go for
  failures, races, permissions, captured formats and injected time. Keep
  one slow journey per timed chain. Check the order of dangerous operations
  with traces like `internal/jobs/restore_order_test.go`.
- Extend `TestMatchesRealDocker` for new Engine behavior. Replace game traces
  only with complete recordings from the Game parity workflow. Use the
  disposable rig for games without traces.

## Invariants

- Append consecutive migrations in `internal/db/migrations.go`. Never edit
  released migrations or regenerate fixtures to pass `TestReadsDataWrittenBy10`.
  Keep released data readable. Refuse beta data.
- Only grants within the member's role expose servers. Pause grants on
  game or data-folder changes pending admin review. Recheck capabilities
  during long work (`startAction`, `Access.Allowed`, `Jobs.Actor`).
- Resolve logical IDs before calling Docker. Recheck bindings at mutation
  with `Servers.ResolveAuthorized` or `Identity.AssertObservedBinding`.
- Require same origin and a session CSRF token on unsafe requests. Recheck
  the session after reading the body. Use `db.AdminMutation` for admin
  writes. Inside a transaction read only through `tx` or risk deadlocking
  the SQLite pool.
- Keep file I/O inside approved roots using descriptors that refuse symlink
  traversal. Keep environment values, labels, tokens, webhook URLs and host
  paths out of output. Redact logs and console output.
- Use `apperr` for public messages. Hide other errors. Go error strings
  start lowercase and have no final period.
- Persist work before execution. Reconcile interruptions before accepting
  locks (`locks.Table.Fence`). Hold locks until failed or uncertain helpers
  are confirmed removed. Successful idle helpers exit on their own.
- Keep servers stopped during backup and restore, then restore their prior
  running state. Updates require an admin and use only the Engine API.
  Hide replacements under temporary names. Keep the original until a clean
  start and restore it on failure.
- htmx 4 uses explicit `:inherited`, events like `htmx:after:swap` and
  `views.Partial`. Load scripts in order at the end of the body so extensions
  register before htmx starts. CSP forbids inline and evaluated scripts,
  including `js:`, trigger filters, `hx-on` and `hx-live`. Use `data-*` hooks.
  Run `scripts/check-vendor.sh` after changing vendored assets.
