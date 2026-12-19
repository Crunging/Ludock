# Security policy

## Reporting a vulnerability

[Report a vulnerability privately on GitHub](https://github.com/Crunging/Ludock/security/advisories/new).
Keep the details out of public issues. Include the version or commit, steps
to reproduce, expected and actual results, and any known impact.

We support the latest stable release. Nightly builds are for development.

## Deploying safely

**The Docker socket gives Ludock control of the host**, even when mounted
read-only. Run one instance per trusted Docker host.

### Before first sign-in

- Keep port 3000 on a trusted network. The example Compose file publishes it
  on every interface. For [remote access](docs/REFERENCE.md#remote-access),
  use an HTTPS reverse proxy. Trust only the proxy’s own address in
  **Settings → Advanced → Reverse proxy**. It can claim any visitor address.
- Create the first administrator immediately. On each start before setup,
  anyone who can reach Ludock has 10 minutes to claim the account. After that
  they need the code from the log. Set [`LUDOCK_SETUP_CODE`](docs/REFERENCE.md#environment-variables)
  before starting to require a code from the outset.

### Accounts and sharing

Use passwords of at least 15 characters. Ludock limits failed attempts per
address. Ask administrators to enable two-factor sign-in in **Account**.
Send invite and reset links privately. The first person to use a link sets
the password. Unused links expire after 24 hours.

Administrators control every server. Give members only the
[access they need](docs/GUIDE.md#share-a-server-with-a-friend). Shell access,
updates and backup downloads stay with administrators. Game commands and
file edits can still let a member run code inside a container.

Ludock recognizes images by name, which doesn't verify their origin.
Set `ludock.enable: "false"` to exclude a container.
[Containers that can control the host](docs/GUIDE.md#servers-that-can-control-the-host)
require an explicit `ludock.enable: "true"`. Anyone who can run code in
such a container could take over the host.

### Files and backups

- Limit shared folders with [`ludock.files`](docs/REFERENCE.md#labels).
  Keep registry and webhook credentials outside game folders. Ludock
  excludes folders that overlap its own data or backups.
- Protect **both backup locations** like the data volume. Game archives
  may contain secrets. [Ludock’s own saves](docs/REFERENCE.md#ludocks-own-data)
  include password hashes, two-factor secrets, sessions, notification
  tokens and the key that protects them.
