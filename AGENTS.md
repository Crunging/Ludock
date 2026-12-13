# Ludock

Ludock manages existing Docker game servers for an owner and friends.
Discover games automatically. Give common tasks one obvious path in plain
language. Prefer good defaults. Put rare options under Advanced, labels or
environment variables. Monitor by default. Require opt-in for anything that
stops or restarts a server. Never create servers or edit their definitions.
Backups must remain usable as plain tar without Ludock.

## Start here

- `scripts/dev.sh` runs `cmd/ludock` against `cmd/fakedocker`. Never develop
  or test against a daemon hosting real servers.
- Under `internal/`, start with `app/app.go` for wiring, `games/` for game
  rules, `servers/` for discovery, `jobs/` for durable operations and
  `docker/fakedocker/control.go` for fake Engine controls.
- Follow requests from `internal/web/routes.go` to handlers, `views/*.templ`
  and `assets/` in that package. After template edits run
  `go tool templ generate -path internal/web/views` and commit the output.
- Use `rg -tgo` for Go searches. By default `rg` skips generated views and
  vendored JS/CSS. Pass a file path or `--no-ignore-dot` to include them.
- Keep related code together. Let names describe behavior and tests.
  Comment only on non-obvious constraints, ordering, reasons or outside
  facts. Link to the source of truth instead of copying it into docs.
- Use Conventional Commits. Release Please owns versions, `CHANGELOG.md` and
  the release manifest. Never move published tags.

## Checks and tests

- Iterate with one package or journey. See [Development](docs/DEVELOPMENT.md)
  for commands, isolation, profiling and trace updates.
- For Go changes run `gofmt -l cmd internal`, `go vet ./...`,
  `go tool staticcheck ./...` and `go test` on touched packages. Use `-race`
  for concurrency. Run affected Playwright journeys for visible changes
  and the full suite for shared UI changes.
- Keep the smallest test that can catch a real regression. Extend a journey
  or table first. Exercise visible behavior through the binary. Use Go for
  failures, races, permissions, captured formats and injected time. Keep
  one slow journey per timed chain. Check the order of dangerous operations
  with traces like `internal/jobs/restore_order_test.go`.
- Extend `TestMatchesRealDocker` for new Engine behavior. Replace game traces
  only with complete recordings from the Game parity workflow. Use the
  disposable rig for games without traces.

## Invariants

- Append consecutive migrations in `internal/db/migrations.go`. Never edit
  released migrations or regenerate 1.0 fixtures to make a test pass.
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
  paths out of output. Redact logs and console output. Use `apperr` for
  public messages. Hide other errors and use lowercase without a final period.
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
