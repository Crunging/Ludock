# Ludock

Ludock is a self-hosted web panel for Docker game servers that already exist.
Compose, Portainer, Dockge, or the Docker CLI owns each server's
configuration; Ludock never creates servers or edits their definitions.

## Product

Ludock is the simple, plug-and-play panel for game servers people already
run. Panels such as Pterodactyl own their servers; with Ludock the user stays
in control and keeps using their own tools beside it. Portainer knows
containers; Ludock knows games: who is online, saving before a stop, warning
players before a restart. It is for one person and a few friends first;
larger communities should still work, without their needs shaping the
everyday pages. Hold every change to that:

- **It works with no setup.** A new install finds its servers and is useful
  before anyone opens Settings. Detect what can be detected instead of asking
  for it.
- **Defaults do the right thing.** Every option ships with a value most people
  never change. Don't add a setting where one good behavior will do.
- **Advanced is optional and out of the way.** Options for unusual setups go
  behind an "Advanced" disclosure, a container label, or an environment
  variable. Nothing requires them, and everyday pages don't show them.
- **One obvious way.** Give a task one clear path, in plain words rather than
  Docker terms, with the common choice already made.
- **Nothing depends on Ludock.** It operates servers and never defines them.
  Removing it leaves every server as it was, and a backup is a plain tar
  archive that restores without it.
- **It acts on its own only where that is safe to assume.** Watching a
  server harms nothing, so it can be on by default. Anything that stops or
  restarts one, such as backups or automatic recovery, is offered in one
  click, not turned on silently.

The README is the pitch and quick start. `docs/GUIDE.md` is for owners:
everyday tasks first, then how things behave. `docs/REFERENCE.md` holds what
people look up and the advanced options.

## Code

It is one Go binary (`cmd/ludock`) serving server-rendered templ pages with
htmx; the code is in `internal/`. `cmd/fakedocker` is an in-memory Docker
Engine API for development and tests. Never point development or tests at a
Docker daemon running real game servers.

Version 1 in `internal/db/migrations.go` is the schema 1.0 shipped with.
Schema changes are new consecutive entries, a released entry is never edited,
and data written by a released version must keep working. Beta data is
refused, never migrated.
`TestReadsDataWrittenBy10` in `internal/jobs` holds data a 1.0 install wrote;
never regenerate its fixtures to make it pass.
After editing `.templ` files, run `go tool templ generate -path
internal/web/views` and commit the output.

## Frontend

The browser runs htmx 4, not 2, vendored with its SSE and preload extensions.
Attributes inherit only with `:inherited`, events are named like
`htmx:after:swap`, and a response updates other regions with `<hx-partial>`
(`views.Partial`). Scripts load in order at the end of `<body>`, never with
`defer`: a deferred htmx can start before its extensions register, which
leaves live updates unconnected. The Content Security Policy allows no inline
or evaluated script, which rules out `js:` values, `hx-trigger` filters,
`hx-on`, and `hx-live`; behaviors are `data-*` attributes handled in
`ludock.js`. After changing `internal/web/assets/vendor`, run
`scripts/check-vendor.sh`.

## Checks and tests

Before finishing, run `gofmt -l cmd internal`, `go vet ./...`,
`go tool staticcheck ./...`, the Go tests for the packages you touched, and the
journeys if you changed anything a user can see
(`cd e2e && npx playwright test`).

Keep tests to the minimum that checks behavior from the outside. A test that
restates the code beside it is a second copy of the logic: don't write it.

- One quick journey per thing a person does, through the real binary: the
  Playwright journeys in `e2e/journeys` run it against `cmd/fakedocker`.
  Extend an existing journey before adding one.
- Dangerous sequences (restore, update, backup, recovery) are pinned by
  recorded-trace tests of what ran in what order, a few tests covering many
  cases (`internal/jobs/restore_order_test.go` is the model).
- A Go test is for what a journey can't reach: time passing, with an injected
  clock; injected failures and races; forged or cross-site requests and
  missing grants; parsers checked against captured real output. Behavior that
  waits (grace periods, schedules, warnings, retries) gets one slow journey
  per chain a person watches, to prove the wiring reaches the page; its
  variations go in one Go table, never a journey each. A new slow journey
  needs a reason a Go test can't give.
- No per-function unit tests and no test per branch. A fix extends an existing
  test or table where one fits.
- `TestMatchesRealDocker` keeps the fake engine honest: CI records a real
  engine's answers on every pull request, and the fake must give the same
  ones. When Ludock starts to rely on Docker behavior its trace doesn't
  record, add that to a scenario there.
- The traces in `e2e/parity/traces` keep the fake games honest: each is what
  Ludock showed and did with the real game, CI holds the fake to it on every
  pull request, and the Game parity workflow records the real games again
  weekly and when a pull request changes a trace or the code that talks to
  games. A trace changes only to a complete recording from that workflow.
- The real-server rig (`e2e/real`) by hand is for adding or changing a game
  that has no trace. It is not a release step.

Name Go tests after the code and behavior in a few words, such as
`TestRestoreSpacePerDisk`, and describe the scenario in a comment above the
test.

## Comments

Agents write and read this code, and every comment costs context. Comment only
what the code can't say: an invariant, a safety or ordering constraint, a
non-obvious reason, or an outside fact such as a Docker quirk. Don't restate
the code, walk through alternatives, or list what something doesn't do. Keep
doc comments to a sentence or two, and skip them on names that explain
themselves. Tests keep their scenario comment.

## Errors

Error strings follow Go style: lowercase, without a trailing period. Text
meant for people is an `apperr` error; pages, consoles, and startup logs show
its message and replace any other error with a generic one.

## Commits

Commit with Conventional Commits. Release Please owns versions,
`CHANGELOG.md`, and `.release-please-manifest.json`; don't edit them or move
published tags.

## Safety rules

- **Discovery is not permission.** Only grants make a server visible to
  non-admins, within their role's ceiling, and a change to its game or data
  folders pauses them until an administrator confirms it. Check capabilities
  again while long work runs (`startAction`, console `Access.Allowed`,
  `Jobs.Actor`).
- **Logical IDs are not Docker IDs.** URL IDs never reach Docker. Right before a
  mutation, confirm the binding with `Servers.ResolveAuthorized` or
  `Identity.AssertObservedBinding`.
- **Admin writes recheck the admin.** Admin-only changes run inside
  `db.AdminMutation`, which checks the exact session and role in the same
  transaction.
- **Paths stay inside approved roots.** File reads go through file
  descriptors that don't follow symlinks.
- **Secrets stay out of output.** Environment values, labels, tokens, webhook
  URLs, and host paths never appear in logs, pages, audit details, or public
  errors (`apperr`). Console and log output goes through redaction.
- **Operations survive restarts.** Persist them before they run, and reconcile
  interrupted ones instead of replaying them. Hold locks until helpers that
  may still be writing (any failed or uncertain command) are confirmed removed;
  idle helpers left by a successful command exit on their own. Backups and
  restores keep the server stopped, then return it to its initial running
  state. Requests can't take locks until startup recovery finishes
  (`locks.Table.Fence`).
- **Transactions read only through themselves.** Write transactions take the
  SQLite write lock immediately and the pool has four connections, so a read
  through another connection inside one can wait on a writer queued behind it.
  Run checks before the transaction and verify inside it through `tx`.
- **Updates need an admin** and go through the Engine API alone. The
  replacement is created under a temporary name discovery ignores and must
  start cleanly before the original is removed; until then the original stays
  the server and a failure restores it.
- **Forms are same-origin.** Every unsafe request carries the session's CSRF
  token and is re-authenticated after its body is read; pages never run inline or
  string-evaluated scripts.
