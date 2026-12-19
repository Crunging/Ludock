# Ludock

Manage existing Docker game servers for an owner and friends. Never create
servers or edit their definitions. Detect settings, use good defaults and
give each common task one obvious path in plain language. Put rare options
under Advanced, labels or environment variables.

Monitor by default. Require opt-in to stop or restart. Keep backups readable
as plain tar without Ludock.

## Start here

[scripts/dev.sh](scripts/dev.sh) runs `cmd/ludock` against `cmd/fakedocker`.
**Never develop or test against a daemon hosting real servers.**

| Area | Start in |
| --- | --- |
| Wiring and game rules | `internal/app/app.go`, `internal/games/` |
| Discovery and durable work | `internal/servers/`, `internal/jobs/` |
| Fake Engine controls | `internal/docker/fakedocker/control.go` |
| Shared handlers | `endpoint` in `internal/web/routes.go` registers the panel and CLI `/api/v1` routes |
| Clients | `internal/cli/cli.go`, `internal/web/views/`, `internal/web/assets/` |

Use `rg` for Go and template callers together. Pass a file path or
`--no-ignore-dot` to include generated views and vendored JS/CSS.

Keep related code together. Comment only on non-obvious constraints,
ordering, reasons or outside facts. Link to sources. Put setup in
[README](README.md), owner tasks in the [guide](docs/GUIDE.md) and
advanced options in the [reference](docs/REFERENCE.md).

Use Conventional Commits. Release Please owns versions, `CHANGELOG.md` and
the release manifest. Never move published tags.

## Checks and tests

Start with one package or journey. Extend an existing journey or table
first. Keep the smallest test that catches the regression. Name it for
behavior, e.g. `TestRestoreSpacePerDisk`. Exercise visible behavior
through the binary. See [Development](docs/DEVELOPMENT.md) for commands,
isolation, profiling and trace updates.

| Behavior | Test |
| --- | --- |
| Shared workflow | Once through the CLI with `node --test e2e/cli.test.mjs` |
| Panel wiring alone | `submitTo` for destination and fields |
| Browser behavior | Live journey for drafts, focus or updates across tabs. Tag CLI callers `@cli` for CI. |
| Failures, permissions, races, captured formats | Go. Prefer a controlled clock for deadlines and traces for dangerous ordering, as in `internal/jobs/restore_order_test.go`. |
| New Engine behavior | Extend `TestMatchesRealDocker`. |
| Game integration | Use only complete Game parity recordings to replace traces. Use a disposable rig for games without traces. |

For Go changes, run from the repository root

```sh
gofmt -l cmd internal
go vet ./...
go tool staticcheck ./...
node scripts/test-go.mjs origin/main
```

The selector runs affected packages and callers under `-race`. Include
any test inputs outside their package in the selector.

- After template edits run `go tool templ generate -path internal/web/views`
  and commit the output. After vendor changes run `scripts/check-vendor.sh`.
- From `e2e/`, run affected journeys for visible changes, `npm test` for
  shared UI changes and `npm run test:smoke` for CLI and key panel checks.
  Add `npm run test:games` for game integration changes. Fake games use
  shorter waits than real servers.

## Invariants

### Data and access

- Append consecutive migrations in `internal/db/migrations.go`. Keep
  released data readable and refuse beta data. Never edit released
  migrations or regenerate fixtures to pass `TestReadsDataWrittenBy10`.
- Limit grants to the member’s role. Pause grants on game or data-folder
  changes until admin review. Recheck capabilities during long work
  (`startAction`, `Access.Allowed`, `Jobs.Actor`).
- Resolve logical IDs before Docker calls. Recheck bindings at mutation
  with `Servers.ResolveAuthorized` or `Identity.AssertObservedBinding`.
- Require same origin and a session CSRF token on unsafe requests. Recheck
  sessions after reading the body. Use `db.AdminMutation` for admin
  writes. Inside transactions read only through `tx` to avoid pool deadlock.
- Keep all file I/O inside approved roots. Use descriptors that refuse
  symlink traversal.
- Redact logs and console output. Never expose environment values, labels,
  tokens, webhook URLs or host paths.
- Show only `apperr` public messages. Go errors start lowercase and have
  no final period.

### Jobs and updates

Persist work before execution. Reconcile interruptions before accepting
locks (`locks.Table.Fence`). Hold locks until failed or uncertain helpers
are confirmed removed. Successful idle helpers exit on their own.

Keep servers stopped during backup and restore, then restore prior running
state. Require admin access and use only the Engine API for updates. Hide
replacements under temporary names. Keep the original until a clean start
and restore it on failure.

### Panel

Use htmx 4 explicit `:inherited`, events like `htmx:after:swap` and
`views.Partial`. Load scripts in order at the end of the body so extensions
register before htmx starts. Use `data-*` hooks. CSP forbids inline and
evaluated scripts, including `js:`, trigger filters, `hx-on` and `hx-live`.
