# Reference

[Quick start](../README.md#quick-start) · [Everyday tasks](GUIDE.md) ·
[Security](../SECURITY.md) · [Development](DEVELOPMENT.md)

| Look up | Jump to |
| --- | --- |
| Games | [Images and ports](#supported-games) · [Features](#game-features) · [Console setup](#consoles-and-player-counts) · [Tested images](#checked-on-real-servers) |
| Servers | [Labels](#labels) · [Discovery](#which-containers-ludock-manages) · [Join addresses](#addresses) · [Status](#server-status) · [Schedules](#schedule-rules) · [Updates](#updates) |
| Files and backups | [Limits](#limits) · [Storage](#backup-storage) · [Retention](#which-backups-are-kept) · [Second copies](#a-second-copy-of-backups) · [Mounts](#shared-and-nested-mounts) |
| Automation | [CLI](#command-line) · [Health check](#health-check) · [Notifications](#notifications) · [Webhooks](#webhook-alerts) |
| Installation | [Deployment](#deployment) · [Remote access](#remote-access) · [Environment](#environment-variables) · [Registries](#private-registries) · [Update Ludock](#update-ludock) |
| Recovery | [Administrator](#recover-an-administrator-account) · [Ludock data](#restore-ludocks-data) · [Game data](#restore-a-backup-without-ludock) · [Interrupted work](#after-an-interruption) · [Unfinished restore](#a-restore-that-stopped-partway) |

## Supported games

Ludock recognizes the end of the image repository name, ignoring registry,
tag and digest. Private mirrors work too. A matching name doesn’t verify
the image’s origin. See [discovery rules](#which-containers-ludock-manages)
for exceptions. **Settings → System** lists the same games.

| Game | `ludock.game` | Images | Console (port) | Status check (port) |
| --- | --- | --- | --- | --- |
| Minecraft | `minecraft` | `itzg/minecraft-server` | Minecraft RCON (25575) | Server List Ping (25565, `SERVER_PORT`) |
| Factorio | `factorio` | `factoriotools/factorio` | Factorio RCON (27015) | Health check |
| Palworld | `palworld` | `thijsvanloef/palworld-server-docker`, `jammsen/palworld-dedicated-server` | Palworld RCON (25575), REST API (8212) for warnings | Health check |
| ARK: Survival Evolved | `ark-survival-evolved` | `hermsi/ark-server`, `hermsi1337/ark-server`, `indifferentbroccoli/ark-server-docker` | ARK RCON (27020) | Steam server query (27015, `SERVER_LIST_PORT`, `QUERY_PORT`) |
| ARK: Survival Ascended | `ark-survival-ascended` | `sknnr/ark-ascended-server`, `mschnitzer/asa-linux-server` | ARK RCON (27020) | — |
| Counter-Strike 2 | `cs2` | `joedwards32/cs2` | Source RCON (27015) | Steam server query (27015, `CS2_PORT`) |
| Project Zomboid | `project-zomboid` | `renegademaster/zomboid-dedicated-server`, `renegade-master/zomboid-dedicated-server`, `renegade_master/zomboid-dedicated-server` | Project Zomboid RCON (27015) | — |
| Conan Exiles | `conan-exiles` | `indifferentbroccoli/conan-exiles-enhanced-server-docker` | Conan Exiles RCON (25575) | Steam server query (27015, `QUERY_PORT`) |
| V Rising | `v-rising` | `trueosiris/vrising` | V Rising RCON (25575) | — |
| Rust | `rust` | `didstopia/rust-server` | Rust WebRCON (28016) | — |
| 7 Days to Die | `7-days-to-die` | `vinanrra/7dtd-server` | 7 Days to Die Telnet (8081) | — |
| Valheim | `valheim` | `community-valheim-tools/valheim-server`, `lloesche/valheim-server` | — | Steam server query (2457) |
| Terraria | `terraria` | `hexlo/terraria-server-docker`, `beardedio/terraria`, `ryshe/terraria` | Terraria console (server input) | — |
| Minecraft: Bedrock Edition | `minecraft-bedrock` | `itzg/minecraft-bedrock-server` | Bedrock console (server input) | Health check |
| Satisfactory | `satisfactory` | `robtme/satisfactory-server`, `wolveix/satisfactory-server` | — | — |
| Enshrouded | `enshrouded` | `sknnr/enshrouded-dedicated-server`, `mornedhels/enshrouded-server` | — | Steam server query (15637, `SERVER_QUERYPORT`, `PORT`) |
| Don't Starve Together | `dont-starve-together` | `jamesits/dst-server` | — | — |
| Core Keeper | `core-keeper` | `escaping/core-keeper-dedicated` | — | — |
| Vintage Story | `vintage-story` | `zsuatem/vintagestory`, `devidian/vintagestory` | Vintage Story console (server input) | Health check |

### Game features

A check mark in the last column assumes the image’s default update
settings. Pinning a version or disabling downloads can change that behavior.

| Game | Who's online | Kick and ban | Warnings to players | Restart updates the game |
| --- | --- | --- | --- | --- |
| Minecraft | Names | Kick, ban, allowlist | ✓ | ✓ |
| Factorio | Names | Kick, ban | ✓ | |
| Palworld | Names | Kick, ban | ✓ | ✓ |
| ARK: Survival Evolved | Names | Kick, ban | ✓ | |
| ARK: Survival Ascended | Names | Kick, ban | ✓ | |
| Counter-Strike 2 | Count | | ✓ | ✓ |
| Project Zomboid | Names | | ✓ | |
| Conan Exiles | Character names | | ✓ | ✓ |
| Rust | | | ✓ | ✓ |
| V Rising | | | ✓ | ✓ |
| 7 Days to Die | Names | Kick | ✓ | |
| Valheim, Enshrouded | Count | | | ✓ |
| Terraria | Names | Kick, ban | ✓ | |
| Vintage Story | Names | Kick | ✓ | |
| Minecraft: Bedrock Edition | Names | Kick | ✓ | ✓ |
| Satisfactory, Don't Starve Together, Core Keeper | | | | ✓ |

### Consoles and player counts

Ludock connects from inside the game’s network. Leave console and query
ports unpublished. The ports above are container ports. `RCON_PORT`
and the listed status port variables override defaults.

- **Network consoles.** Enable RCON, WebRCON or Telnet in the game. Ludock
  checks common password variables (`RCON_PASSWORD`, `ADMIN_PASSWORD`,
  `TELNET_PASSWORD`). For a different one, set [`ludock.console.password-env`](#labels).
- **Terraria, Bedrock and Vintage Story.** Set `stdin_open: true` with
  `StdinOnce` off. The image must pass input to the game. Replies appear
  in **Logs**. Ludock sends a list command and reads names from the reply.
  A missing reply means the count is unknown.
- **Status checks.** The Steam server query uses A2S. For another game
  that supports it, set `ludock.query: a2s` and `ludock.query.port`.
  Valheim answers only on public servers.
- **Docker health checks.** When a supported game has no query, Ludock
  can use the image’s health check. Factorio and Bedrock test the game.
  Palworld and Vintage Story check only the process, so a hung game can
  still pass. `ludock.query: none` disables both kinds of check.

With **Servers** open, Ludock checks all visible games about every 30
seconds. On one game’s page, it checks just that game. A starting game gets
another try after about 15 seconds. With no pages open, monitored games
get status queries about every two minutes. Counts stay in memory.

A status query can supply a count without console access. Ludock avoids
asking the console for names again when the query shows the same players
or an empty game. Check **Overview → Online now** for missing settings.

#### Player actions

Kick and ban use the latest player name or ID in the game’s own format.
Minecraft also checks the account. Use the console for plugin nicknames.

- Terraria and Bedrock require names without spaces. Bedrock has no ban
  command. Bans in 7 Days to Die and Vintage Story need a duration.
- Project Zomboid commands require quoting some names. Conan Exiles uses a
  row number that can change. Neither has kick or ban buttons.
- Palworld sends warnings over REST to preserve spaces. Leave
  `REST_API_ENABLED` on (`RESTAPI_ENABLED` on jammsen’s image).

### Checked on real servers

These are the Compose images tested and the settings that matter for each.
Only Minecraft Java and Terraria were tested with players online.

- **Minecraft** (`itzg/minecraft-server`) and **Factorio**
  (`factoriotools/factorio`) supply their own console passwords.
- **Terraria** (`hexlo/terraria-server-docker`) needs `stdin_open: true`,
  with or without `tty`. Mount the worlds folder. The ban list in
  `/root/.local/share/Terraria/banlist.txt` includes addresses and stays
  outside that backup. This image lacks a health check for automatic
  restart. `ryshe/terraria` and `beardedio/terraria` were inspected only.
- **Vintage Story** (`zsuatem/vintagestory`) and **Bedrock**
  (`itzg/minecraft-bedrock-server`) need `stdin_open: true`. Publish
  [TCP 19132](#addresses) for Bedrock. `devidian/vintagestory` wasn’t run.
- **Valheim** (`lloesche/valheim-server`) needs `SERVER_PUBLIC` for
  counts, status checks and automatic restarts. It lists the server
  publicly by default. Backups include `/config` and skip `/opt/valheim`.
- **Palworld** (`thijsvanloef/palworld-server-docker`) needs
  `RCON_ENABLED=true` and `ADMIN_PASSWORD`. Backups cover
  `/palworld/Pal/Saved`. Set `ludock.files: "/palworld"` for the whole tree.
- **Core Keeper** (`escaping/core-keeper-dedicated`) uses a Steam relay
  unless you set `SERVER_PORT`. Data lives in `/home/steam/core-keeper-data`.
- **V Rising** (`trueosiris/vrising`) needs `HOST_SETTINGS_Rcon__Enabled=true`
  and `HOST_SETTINGS_Rcon__Password`. A stop or backup keeps the last
  autosave, every two minutes by default (`AutoSaveInterval` in
  `ServerHostSettings.json`). The game has no player list or save command.
  Backups cover `/mnt/vrising/persistentdata` and skip `/mnt/vrising/server`.
- **Enshrouded** uses the `savegame` volume on `sknnr/enshrouded-dedicated-server`
  or `/opt/enshrouded/server/savegame` on `mornedhels/enshrouded-server`.
  For another `SERVER_SAVE_DIR`, set `ludock.files`.
- **7 Days to Die** (`vinanrra/7dtd-server`) reads `TelnetPassword` from
  `sdtdserver.xml`, empty by default. `START_MODE=1` skips game updates on
  restart. Backups cover `/home/sdtdserver/.local/share/7DaysToDie` and
  LinuxGSM configuration. Use `ludock.files` to include
  `/home/sdtdserver/serverfiles`, LinuxGSM backups or logs.

**Project Zomboid** (`renegademaster/zomboid-dedicated-server`) failed
to run on the current game and Build 41.78. The default data selection
skips `/home/steam/ZomboidDedicatedServer`. Support for Counter-Strike 2,
Conan Exiles, Rust, Satisfactory, both ARKs and Don’t Starve Together
follows the image documentation.

## Labels

Set labels on the game container where you define it. For example, this
Compose service enables a custom Terraria image.

```yaml
services:
  terraria:
    image: example/terraria-server
    stdin_open: true
    labels:
      ludock.enable: "true"
      ludock.game: "terraria"
      ludock.name: "Terraria with friends"
```

| Label | Value |
| --- | --- |
| `ludock.enable` | `"true"` to include, `"false"` to exclude. Overrides the panel. |
| `ludock.name` | Display name unless you saved one in Ludock. |
| `ludock.game` | [Game ID or name](#supported-games), case insensitive. Other values display as entered. |
| `ludock.address` | [Join address](#addresses), including a port if needed. |
| `ludock.console` | `minecraft-rcon`, `source-rcon`, `rust-webrcon`, `telnet-console`, `stdin-console`, `disabled` or `none`. |
| `ludock.console.port` | Console port inside the container. |
| `ludock.console.host` | Direct console host. Use only a trusted host because these protocols are unencrypted. |
| `ludock.console.password-env` | Name of the variable holding the console password. Never put the password in a label. |
| `ludock.query` | `minecraft-ping`, `a2s`, `disabled` or `none`. |
| `ludock.query.port` | Status port inside the container. |
| `ludock.files` | Comma-separated container paths, e.g. `"/data/worlds,/data/config"`. Empty disables Files and backups. |
| `ludock.secret-env` | Comma-separated variable names to redact from logs and consoles. |

**Settings → System → Container label problems** lists invalid enable or
address values and incomplete Compose labels. A game label alone doesn’t
enable an unrecognized image.

Names use the saved name, then the label, then the Compose service or
standalone container name. Ludock trims and collapses whitespace. It adds
replica numbers after the first (`minecraft 2`) and project names for
duplicates (`minecraft (survival)`). Use the displayed name to confirm
an action. Administrators can also see container names for remaining ties.

Ludock already hides values of likely credentials such as `RCON_PASSWORD`,
`DB_PASS` and `API_KEY`, plus passwords in URLs. Redaction matches exact
values. A game can still print a shortened or encoded value.

### Which containers Ludock manages

Ludock excludes itself and its helpers. For game containers, check these
rules in order.

1. A `ludock.enable` label on the container takes priority. An invalid
   value leaves the container out.
2. A privileged container or one with control of the host needs an
   explicit `ludock.enable: "true"` in its definition. An image label or
   panel choice can’t grant this. This includes Docker, Podman, containerd
   and CRI-O sockets and binds of `/`, `/run`, `/var/run`, runtime storage
   or their parents. Share only **Can see it** unless you trust the
   recipient with the host.
3. Ludock skips Compose one-offs (`docker compose run`).
4. A saved **Add** or **Remove from Ludock** choice applies next.
5. Otherwise Ludock adds containers on [supported images](#supported-games).

If a server gains host access, Ludock stops managing it until the access
is removed or explicitly allowed. [What survives recreation](#when-a-servers-container-changes)

## Addresses

**Overview → Connect** uses the first available option.

1. The join address saved for this server, such as `play.example.com:30000`,
   `mc.example.com` or `[2001:db8::1]:2456`.
2. A valid `ludock.address` label.
3. The host in **Settings → Server address** or your browser, plus the
   published game port. Enter a host without a port in Settings. IPv6
   works with or without brackets.

Use a reachable address. `0.0.0.0` and `::` mean all interfaces.
Changing the displayed address doesn’t open a port or change Docker.
Clear a saved address to use the next option.

Ludock matches the game port and protocol and skips loopback-only
mappings. Without a game preset it needs one distinct host port.
Start the game to see a dynamically assigned port. Minecraft Java,
Counter-Strike 2 and Enshrouded can set a custom port in the environment.
Core Keeper uses `SERVER_PORT` over UDP for a direct connection. Bedrock
defaults to TCP 19132. Set an explicit address for the older UDP transport.

For several possible ports, host networking, a proxy or a tunnel, use
**Why no address?** and check **Details**. **Check saved address** and
**Check address label** flag invalid values.

## Limits

| Files | Limit |
| --- | --- |
| Upload size | Unlimited by default. Set a per-file cap in **Settings → Advanced**. |
| Upload depth | 32 folders below the destination |
| Upload or download | 30 minutes. Uploads also stop after 30 seconds without data. |
| Text preview and editing | 512 KiB. Download larger, binary or mixed-line-ending files to edit them. |
| Folder listing | 500 entries initially, up to 10,000. Filtering searches the whole folder. |
| Selection | 500 entries in one folder, 16 KiB of names in total |
| Unpack | 20 GiB, 100,000 entries, 64 levels, 100 times the archive size plus 1 MiB, 30 minutes |
| Other file actions | 55 seconds |
| Backup | 8 separate data folders, 100,000 entries, 64 levels |

Uploads must leave 1 GiB free, or 5% on disks under 20 GiB. Disk rounding
can slightly reduce that margin. Ludock checks before creating folders.
Restores and unpacking use the [backup reserve](#backup-storage).

| Other work | Limit |
| --- | --- |
| Game console | 1,024 characters per command |
| Shell | 4,096 characters, 60 seconds. Requires `/bin/sh` and `timeout`. |
| Schedules | 100 per server, 1,000 total, including paused schedules |
| Scheduled command | One line, 500 characters |
| Scheduled warnings | Up to 10, each 1–60 minutes ahead |
| Scheduled wait for players | 1–360 minutes |
| Email recipients | 10 per destination |
| Activity | Latest 100,000 entries. Finished jobs older than 90 days expire once their entries do. Each server keeps its newest 100 jobs. |

## Command line

[Sign in](GUIDE.md#use-the-command-line) and run `ludock --help` for
command groups. Narrow the help with `ludock files --help` or
`ludock files upload --help`. The examples assume `ludock` is on your path.

```sh
ludock servers show Oakheart --json
ludock activity list --server Oakheart
ludock logs Oakheart --tail 50 --follow
ludock console game Oakheart --command list
ludock schedules preview Oakheart restart --time 04:00 --timezone Europe/Paris
```

| Option | Effect |
| --- | --- |
| `--url URL` | Override `LUDOCK_URL`. Default `http://127.0.0.1:3000`. |
| `--session FILE` | Override `LUDOCK_SESSION_FILE`. Default outside Compose is one file per address in your user configuration directory. |
| `--json` | Write results to standard output. Logs and consoles emit one JSON object per line. |
| `--timeout 10m` | Limit how long the client waits. Accepted jobs keep running. |

**Keep the session file private.** It works at one address. In the default
Compose service it lives in `/tmp` and disappears on restart. Use
`ludock logout` or revoke the session in **Account**. For passwords, codes,
links and notification secrets, use the standard input options in `--help`,
one value per line. Keep printed invites and recovery codes private.

### Scripts and retries

- Use IDs from `ludock servers --json`. A name must match one server.
- `--yes` accepts confirmation prompts. A whole restore or an update
  without a backup also needs `--confirm` with the exact server name.
- Use a fresh `--key` for each new job. Reuse the same key and options
  to retry that submission after a lost response.
- `--wait` follows a job. Reconnect with `ludock activity wait ID`.
  Exit codes are `0` for success, `1` for request or job failure and `2`
  for incorrect usage. JSON errors on standard error have `error.code`
  and `error.message`.
- Get folder IDs for `--root` from `ludock files list SERVER` or
  `ludock backups browse SERVER BACKUP`. Paths are relative to that root.
  Downloads refuse to overwrite files. Use `-` for standard output
  without `--json`. To protect concurrent edits, pass the `version` from
  `files preview --json` to `files save --version`.

## Health check

The image runs `ludock healthcheck`. Its `GET /api/v1/health` request
needs no sign-in. The [CLI](#command-line) uses other `/api/v1` routes
with the same account permissions as the panel.

| Database and Docker | HTTP response |
| --- | --- |
| Both reachable | `200` `{"database":"connected","docker":"connected","status":"ok"}` |
| Either unavailable | `503` `{"status":"degraded"}` |

## Notifications

Choose **Alert types** separately for each [destination](GUIDE.md#get-alerts).

| Type | What triggers it |
| --- | --- |
| Server problems | Server down, game silent, Docker unreachable, low disk space, sustained high memory use and recoveries |
| Failed backups and schedules | Failed or interrupted backups, scheduled work, second copies, Ludock data saves and a server left stopped after a failed backup |
| Restores and updates | A failed restore or update, or a restore interrupted by Ludock restarting |
| Newer images available | Once per new server or Ludock image. Off by default. |
| Players joining and leaving | Names or a change in count on monitored games. Off by default. |

Player notices can lag by a couple of minutes when nobody has Ludock
open. A missing count sends nothing. Each destination queues up to 50
player alerts and skips new ones while full.

Ludock tries each alert up to five times over about 15 minutes. It tries
a test once. Three consecutive failures for an alert or one failed test
with no later delivery mark a destination **Failing**. A successful delivery
clears it. Turning the destination off hides the warning and holds deliveries.
**Settings → Advanced → Recent deliveries** lists the last 50 and offers
**Retry** for failures.

## Webhook alerts

**Webhook** sends a JSON `POST`. An optional token becomes the
`Authorization` header exactly as entered. Any 2xx response counts as
delivery. Ludock doesn’t follow redirects.

```json
{
  "source": "ludock",
  "id": "0c9d2f4e-6f0b-4c9e-9a53-0d3f6c1d2b7a",
  "kind": "event",
  "alert": "problems",
  "message": "Survival: the server is down.",
  "createdAt": "2026-01-02T03:04:05Z"
}
```

| Field | Meaning |
| --- | --- |
| `source` | Always `ludock` |
| `id` | Unique per alert and destination. Retries reuse it. |
| `kind` | `event` or `test` |
| `alert` | `problems`, `failures`, `results`, `images` or `players` in [table order](#notifications). Absent for tests. |
| `message` | Text for people. Use `alert` for scripts because wording can change. |
| `createdAt` | Time raised in UTC |

## Schedule rules

[Create a schedule](GUIDE.md#schedule-restarts-and-other-actions) on the
game’s **Schedules** tab. A new schedule defaults to a daily restart at
08:00 local time with a backup first when possible.

- **Access.** Runs use the owner’s current permissions. Members who can
  schedule work see all schedules but manage only their own. Administrators
  manage all schedules and are the only ones who can schedule image updates.
- **Timing.** A repeating run can start up to 15 minutes late. A one-time
  run has five minutes. Within that time, a run waits for a container that
  Docker is recreating. A missing daylight-saving hour skips the run and a
  repeated hour runs once.
- **Conflicts.** When times overlap, one job waits and skips if it runs
  out of time. Console commands skip immediately if the server is busy or
  stopped. Anyone who can see the schedule and send commands can read
  its command. Keep passwords out.
- **Startup.** Stop, restart and backup wait for a starting game to answer
  or reach **Wait before alerting**. A restart with a backup needs a
  running server.
- **Players.** Stop, restart, backup and update can wait for an empty
  server. An unknown count keeps the wait going. During a wait, warnings
  require **Go ahead anyway** and count down to the deadline. Each needs
  console permission and goes out at most once.
- **Cancellation.** If a warned run changes or won’t go ahead, Ludock
  tries to tell players once. Cancelling one run leaves the schedule
  enabled and sends no failure alert.

**Back up every night** skips existing repeating backups and repeating
restarts with backups, including paused ones. It tries to avoid conflicts
with other work on that server and repeating backups across servers and
time zones. Check suspended schedules separately.

## Updates

[Update a server](GUIDE.md#update-a-server) to pull the image tag used
when the container was created. **Advanced → Update even if the image is
already up to date** forces a replacement.

Ludock checks tags via Docker about every six hours without pulling.
A registry error appears on **Update** without sending an alert. Images
built or loaded locally can’t be compared. Docker Hub counts checks against
pull limits. Change this in **Settings → Advanced → Image updates**.

Use the original deployment tool for images pinned by ID or digest,
[`--rm` containers](#servers-started-with---rm), Swarm services and
servers whose network, process or IPC namespace another container joins.

### What changes during an update

1. Ludock pulls the tag. An unchanged image ends a normal run as **Already
   up to date**. A scheduled update fetches before waiting or warning and
   delays the run if needed to give players the full warning. A different
   image substituted after the check fails the run.
2. Ludock checks the server’s current state, stops it if running and takes
   the selected backup. A stopped server stays stopped. The replacement
   keeps ports, networks, static addresses, mounts, volumes, restart policy,
   environment and command. Values that matched old image defaults pick
   up new defaults. Files outside mounts are lost.
3. For a running game the replacement must pass its health check or stay
   running for 10 seconds without one. A check still **Starting** after
   three minutes also qualifies. Neither container restarts automatically
   during this check.
4. On success Ludock removes the original and transfers its name. If the
   replacement stops, restarts or turns unhealthy, Ludock restores the
   original **stopped**. Check **Activity** and restore data if necessary
   before starting. [Interruption cases](#after-an-interruption)

### Compose and unnamed volumes

Ludock leaves your Compose definition alone. Compose normally recognizes
the replacement. A later `docker compose up` still applies your changes.

An unnamed volume survives the update because Docker reattaches it by
name. It can then survive both `docker rm -v` and `docker compose down -v`.
**Activity** flags this. Before removing a server, list its volumes.
Replace `minecraft` with the container name in **Overview → Details**.

```sh
docker inspect -f '{{range .Mounts}}{{.Name}} {{.Destination}}{{"\n"}}{{end}}' minecraft
```

Remove a leftover volume with `docker volume rm <name>` only when you no
longer need its data. To switch an existing game to a named volume, copy
its data first or it will start with an empty volume.

## Backup storage

[Back up or restore a game](GUIDE.md#backups) from its **Backups** tab.
**Settings → Backups** shows the folders, used space and free space.
Use **Settings → Advanced → Backup folder and limits** to change them.

| Setting | Default |
| --- | --- |
| Backup folder | `/backups` in the example Compose file |
| Minimum free space | 5 GiB on the backup disk and on game disks during restore or unpack |
| Total limit for all backups | Off |
| Also copy backups to | `/backups-copy` if mounted on first setup |

A saved choice overrides automatic detection. An empty
[`LUDOCK_BACKUP_ROOTS`](#environment-variables) disables backup storage.

**Backup coverage** checks the latest completed archive for each game by
name and size, including second copies. Its schedule count covers active
repeating backups and restarts with a backup. Paused or suspended schedules
don’t count. **Check backup** verifies contents and checksum without
stopping the game. The latest result stays visible while **Activity** keeps it.

### Which backups are kept

After a new backup, Ludock applies these rules per server.

| Backups | Kept |
| --- | --- |
| Marked **Keep…** | Until released |
| Ordinary | Newest 3, plus the last of each of the most recent 7 days, 4 weeks and 6 months with a backup |
| Safety backups before a restore or update | Newest 3, counted separately |

Missing or wrong-sized archives without a usable second copy stay listed
but don’t take a retention slot. Ludock tracks only archives it created.
It can’t import other tar files and leaves them alone.

### How backup space is counted

If space looks tight before or after a backup, Ludock frees space on the
chosen disk, starting with that server’s safety backups and then its oldest
others. It protects the newest backup, the three newest restorable ordinary
backups and anything marked **Keep…**. If even empty data folders won’t fit,
the backup fails before stopping the game.

Archives missing or the wrong size in both locations don’t count toward
the total. If a folder is unreachable, Ludock counts its recorded sizes
when deciding whether a new backup fits. It won’t remove those archives
or use them as a reason to remove others.

### Backups on another disk

1. Create a writable folder outside game data. If you have backups, stop
   Ludock and copy the old volume’s contents there first, including
   `ludock-data-*.tar`.
2. In [compose.yaml](../compose.yaml), replace just the `ludock-backups:/backups`
   entry with the new mount. Keep the socket and data mounts.

```yaml
services:
  ludock:
    volumes:
      - /srv/ludock-backups:/backups
```

3. Run `docker compose up -d`. If Ludock can’t identify its container to
   check the mount, set `LUDOCK_SELF_CONTAINER`.

### A second copy of backups

Create a folder on another disk or share. Add a mount alongside the
existing volumes in Ludock’s Compose service.

```yaml
services:
  ludock:
    volumes:
      - /mnt/nas/ludock:/backups-copy
```

Run `docker compose up -d --force-recreate ludock` and check **Settings →
Backups**. If you previously saved a destination or added a folder only
through `LUDOCK_BACKUP_ROOTS`, select it under **Also copy backups to**.

Ludock copies existing archives, then new ones after the game returns to
its previous state. It verifies each copy before naming it `<id>.tar`.
Deleting a backup also deletes its tracked copies. Changing destinations
copies all backups to the new folder. Old files can remain on the old disk.

#### When a copy fails

The original stays intact. Ludock retries after 1, 5 and 30 minutes,
then every 6 hours. The third failed attempt triggers one alert.
Reconnect the disk or free space, then choose **Retry now** beside
**Second copy failed**. Saving backup settings retries all failures.

#### When the original is missing or damaged

- **Browse files** and **Download** use the original if its size matches.
  Otherwise they try the copy. Neither repeats the checksum check.
- **Check backup** and **Restore** verify the contents and try the copy
  if the original fails. **Second copy passed** offers **Browse second
  copy** and **Download second copy**. Browsing stays on that copy even
  if the original returns. Check again after repairs.
- If browsing fails, choose **Try the second copy** to reopen that folder.
  Search checks the whole folder, including entries past the first 500.

#### When a disk goes away

For a lost primary disk, choose the surviving folder as the backup folder.
To refill a replacement mounted at the original path, select it under
**Also copy backups to**. Ludock fills missing archives and leaves
conflicting files alone. If you lost the host,
[restore Ludock’s data](#restore-ludocks-data) first.

Deleting an entry while its original folder is offline requires confirmation.
This removes the record and tracked copies but leaves the offline original
alone. An unresponsive folder times out after a few seconds. A read stuck
mid-archive times out after two minutes without progress. A failed read
leaves game data unchanged.

## Unusual setups

### Servers started with `--rm`

Docker deletes these containers and their anonymous volumes on stop.
Ludock allows monitoring, consoles, logs, players and files. Recreate
without `--rm` to use stops, restarts, backups, restores and updates.

### Shared and nested mounts

Use [`ludock.files`](#labels) to select up to eight non-overlapping folders
inside writable directory mounts. A folder already covered by a parent
counts once. Check **Backups** for rejected paths. Existing archives stay
available.

- **Volume subpaths** (`volume-subpath` or Compose `volume.subpath`) expose
  just that folder. Separate subpaths don’t block each other’s backups.
- **`--volumes-from`** hides the source subfolder from Ludock, so that
  mount is unavailable.
- **Nested mounts** prevent backing up the enclosing folder. This includes
  mounts made on the host inside a bind mount. Pick smaller folders, then
  choose **Check again**. Files can’t remove, rename or move a mount or its
  parent.
- **Other writers** must stop first. Another container writing the same
  data, a forced stop, an outside start or a replacement can cancel a backup.

#### Archive contents and permissions

Ludock saves ordinary files and folders, owners, modification times,
permissions, folder setgid and sticky bits, and access control lists (ACLs).
It preserves a symbolic link’s target text, owner and time without following
it. Single-file mounts, hard links and special files stop the backup.

Sparse layout, setuid, file setgid and other extended attributes such as
SELinux labels and capabilities aren’t preserved. Filesystems that can’t
set modification times use the restore time.

ACLs use numeric IDs in `SCHILY.acl.access` and `SCHILY.acl.default`.
GNU tar and bsdtar read them with `--acls`. More than 1,024 entries in one
ACL stops the backup. If storage lacks ACL support, Ludock restores equal
or narrower permissions and reports lost entries in **Activity**. A file
without an ACL returns without one. The data root retains its own ACL.

## Ludock itself

### Update Ludock

Choose **Update Ludock** in **Settings**. Games keep running.
Check **Settings → System** for the installed version and **Activity →
Everything** for the outcome.

| If the button is missing | What to do |
| --- | --- |
| Work is queued or running | Wait for it to finish. |
| Ludock’s data lives inside its container | Move the data to a volume or bind mount before recreating the container. |
| Ludock can’t identify its container | Check `LUDOCK_SELF_CONTAINER` or update manually. |
| `--rm`, a dynamic host port, a custom or disabled health check, or no suitable mounted socket | Update manually. A socket mounted with `:Z` also requires a manual update. |

For a manual update, run these commands in Ludock’s Compose folder.
Substitute your service name if it differs.

```sh
docker compose pull ludock
docker compose up -d ludock
```

**Tags.** `latest` follows stable releases, `1` follows the major version
and `1.2` follows that minor version. A fixed tag such as `1.2.0` stays
on that release. `nightly` follows the latest build from main.

Ludock refuses a newer database format, pre-1.0 data or another program’s
database. It leaves the data alone and explains why in the browser and log.
An older version may need a [save from before the update](#restore-ludocks-data).

#### If a panel update fails

Ludock pauses new work and changes to accounts, settings, sharing and
schedules. Sign-in still works. Alerts and schedules wait. Ludock pulls
the image, copies its database to `ludock.db.before-update` and starts a
helper with the Docker socket. The helper stops Ludock and starts the new
container under a temporary name.

- **Healthy within three minutes.** The helper transfers the restart
  policy, removes the original and gives the replacement its name.
- **Failed startup.** The helper puts the original back. It restores the
  database copy, so a sign-in since that copy may be lost. Ludock tries
  to point the local tag back to the running image. **Settings** reports
  the reason and any remaining steps.
- **Interrupted swap.** Only one container gets the restart policy. Before
  the health check passes, the original normally recovers the database.
  After handover, the replacement completes the change if it can.
  Manually starting the original after handover can leave the newer data
  in place. Check its log.

If the replacement still has a name ending in `-ludock-update-<id>`,
follow the exact commands in **Settings**. They depend on whether the old
container still exists. With a restart policy of `no`, a reboot starts
neither container. Start the replacement by its temporary name if needed.
An interrupted update can leave a database copy beside the live database.
The next update replaces that copy.

### Remove Ludock

Let work finish. In Ludock’s own Compose folder, run

```bash
docker compose down
```

The game servers keep running. `docker compose up -d` brings Ludock back
with its data and backups. **Adding `-v` deletes the named volumes in the
example, including every backup in `ludock-backups`.** A game container
previously replaced by Ludock keeps its harmless `ludock.update` label.

### Logs

```bash
docker compose logs --follow --tail 200 ludock
```

For a bug report, **Settings → System** shows the version, Docker connection
and label problems. **Settings → Advanced → Verbose logging** turns itself
off after 24 hours.

### Ludock's own data

A `ludock-data-<date>-<time>.tar` save contains the database and identity
key. It restores accounts, sharing, schedules, settings, notifications,
server details and backup records. [Game archives](#backup-storage)
hold the worlds separately.

**Protect both folders.** A save includes password hashes, two-factor
secrets, sessions, notification tokens and the key that protects them.

- With backup storage on, Ludock saves after first setup, when the backup
  folder changes, daily and within about 10 minutes of a new backup or
  setup or account change. Games keep running.
- Filenames use UTC and the next free second. Ludock keeps its newest
  three saves plus the last from each of the seven most recent days with
  saves. It verifies a new save before pruning and leaves other
  installations’ saves alone.
- A second folder gets the latest save and the same retention policy.
  **Settings → Backups** shows the last save, the last copy and any retry
  time. Fix the problem and choose **Retry now**. Saving backup settings
  also retries failures. The third failed attempt sends one alert.

### Restore Ludock's data

On a new host, set up Docker and [compose.yaml](../compose.yaml) first.
Mount the backup folder or its second copy at `/backups`.

**1. Stop Ludock and choose a save.** Look for `ludock-data-*.tar`.

```bash
docker compose stop ludock
docker compose run --rm --entrypoint ls ludock /backups
```

**2. Only for an existing installation**, move the old database and key
aside. Skip this on an empty data volume.

```bash
docker compose run --rm --entrypoint sh ludock -c 'mkdir -m 700 /data/replaced && mv /data/ludock.db* /data/replaced/'
```

**3. Restore the save.** Replace the example filename. Ludock checks the
archive and matching key before placing the files.

```bash
docker compose run --rm ludock restore-data /backups/ludock-data-20261120-031500.tar
```

**4. Check the result before starting.** On success, run `docker compose
start ludock` or, on a new host, `docker compose up -d ludock`.
If restoration fails, leave Ludock stopped and put back any files you
moved aside. Starting with an empty folder creates a new installation.

If you used the second copy, pick a new second folder in **Settings**.
Without Ludock, extract a save with `tar -xpf` into an empty data folder
as the user that runs Ludock.

The restored list reflects the save date. Later archives won’t appear,
and deleted archives may show as missing. Check
[server identity and sharing](#when-a-servers-container-changes) after
recreating games. If a restore was unfinished when Ludock saved, **Activity**
names the `.ludock-restore-<id>` folder to inspect. Ludock won’t attempt
an undo from that saved record.

### Restore a backup without Ludock

Game archives are `<id>.tar`. Use `ls -lt` to find recent ones and
`tar -tf` to check their contents. Each folder is stored under
`snapshot/root-<hash>/`. The hash is the first 12 hex digits of the
SHA-256 of its path inside the container.

**Stop the game and any other writers. Keep the current data until you
have checked the extracted files.** For a game that stores its world in
`/data`, run the following from the folder containing `backup.tar`.
Change `/data` for each other container path.

```bash
id=root-$(printf %s /data | sha256sum | cut -c1-12)
tar -tf backup.tar | head
```

#### On a standard Linux Docker host

Extract into a new folder on the same filesystem as the game data.
Root privileges preserve numeric owners. GNU tar’s `--acls` restores ACLs.

```bash
sudo mkdir -m 700 restored &&
  sudo tar -xpf backup.tar --acls --numeric-owner -C restored --strip-components=1 "snapshot/$id"
```

Inspect `restored/$id/`. Move the old contents aside, then move the
extracted entries, including hidden ones, into the game’s data folder.
Moving on the same filesystem preserves ACLs. Copying can apply a default
ACL from the destination. The data folder itself keeps its existing owner
and mode. Compare them with `restored/$id`.

For a named volume, use `docker volume inspect -f '{{.Mountpoint}}' VOLUME`
to locate its root. Include the subfolder if only part of it holds game data.

#### With rootless Docker

Extract inside a container so the game sees the right owners. Use an
**empty** destination. This example writes into a new local folder.

```bash
mkdir -m 700 restored &&
  docker run --rm -v "$PWD/restored:/restored" -v "$PWD/backup.tar:/backup.tar:ro" alpine \
    tar -xpf /backup.tar --numeric-owner -C /restored --strip-components=1 "snapshot/$id"
```

Check `restored/$id/` before replacing any game data. For a volume, mount
it in a container to move the data as the game sees it. Alpine’s tar and
copy tools omit ACLs. A destination’s default ACL can grant additional
access. Check permissions before restarting.

### Recover an administrator account

If no other administrator can reset the account, run these commands in
Ludock’s Compose folder. Replace `admin` with the existing username. This
signs the account out everywhere and turns off its two-factor sign-in.

```bash
read -rsp 'New password: ' LUDOCK_RECOVERY_PASSWORD && export LUDOCK_RECOVERY_PASSWORD
docker compose stop ludock
docker compose run --rm -e LUDOCK_RECOVERY_PASSWORD ludock recover admin
unset LUDOCK_RECOVERY_PASSWORD
docker compose start ludock
```

## Deployment

Run one Ludock per trusted Docker host with [compose.yaml](../compose.yaml).
It needs a local Docker Engine 25 or later (API 1.44) over a mounted Unix
socket. Keep the database in `/data` and backups in a separate `/backups`
volume.

**First account.** Before an administrator exists, each start opens setup
for 10 minutes to anyone who can reach the panel. After that, use the
one-time code from `docker compose logs ludock`. A restart generates a
new code. Failed attempts are limited per address. Set `LUDOCK_SETUP_CODE`
before startup to require a code immediately and keep it out of the log.

**[Rootless Docker](https://docs.docker.com/engine/security/rootless/tips/).**
Change the socket mount’s `source` to `/run/user/<uid>/docker.sock`
using the Docker user’s `id -u`. Keep the read-only target at
`/var/run/docker.sock`. On bind mounts, that user owns files created by
container root and needs write access to the backup folder.

### Remote access

**The Docker socket grants control of the host.** The example publishes
port 3000 on every interface. Limit direct access to the trusted network
or proxy. For external access, use HTTPS with a dedicated hostname.
Ludock needs the site root and won’t run under a path like `/ludock/`.

For nginx on the Docker host, publish `127.0.0.1:3000:3000` in Compose.
Put this location inside the HTTPS `server` block for Ludock. If the
public port differs from nginx’s listening port, set `X-Forwarded-Port`
to the public port.

```nginx
location / {
    proxy_pass http://127.0.0.1:3000;
    proxy_http_version 1.1;
    proxy_set_header Host $proxy_host;
    proxy_set_header X-Forwarded-Host $host;
    proxy_set_header X-Forwarded-Port $server_port;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "upgrade";
    proxy_buffering off;
    proxy_read_timeout 1h;
    client_max_body_size 0;
    proxy_request_buffering off;
}
```

For another proxy, preserve the public host and port or supply them in
forwarded headers. Pass the original protocol. Overwrite incoming
`X-Forwarded-Host`, `X-Forwarded-Proto` and `X-Forwarded-Port`. Append the
visitor address to `X-Forwarded-For`. Allow WebSocket upgrades and
unbuffered server-sent events.

In **Settings → Advanced → Reverse proxy**, trust only your proxy’s
address so sign-in limits and sessions use visitor addresses. **Trust**
can fill in a detected local proxy address. You can also enter addresses
or ranges separated by commas. A trusted address can claim to be any
visitor. Avoid ranges shared with untrusted containers.

### Environment variables

Most installations need none. Add overrides under `environment:` in
Compose and run `docker compose up -d`. Invalid values stop startup and
name the variable. The first three override **Settings → Advanced**.

| Variable | Default | What to set |
| --- | --- | --- |
| `LUDOCK_MAX_UPLOAD_SIZE` | Unlimited | Maximum per file, e.g. `500 MB` or `4 GiB` |
| `LUDOCK_LOG_LEVEL` | `info` | `error`, `warn`, `info` or `debug` until removed |
| `LUDOCK_TRUSTED_PROXIES` | None | Comma-separated proxy addresses or ranges |
| `LUDOCK_BACKUP_ROOTS` | `/backups` and mounted `/backups-copy` | Approved folders separated by `:`. Empty disables backups. |
| `LUDOCK_SELF_CONTAINER` | Detected | Ludock’s name or ID if detection fails. Needed for updates and file exclusions. |
| `LUDOCK_SETUP_CODE` | Printed at startup | 32–128 characters. Required immediately if set. Remove after setup. |
| `LUDOCK_DOCKER_CONFIG` | None | Folder containing [registry configuration](#private-registries) |
| `LUDOCK_SENSITIVE_PATHS` | None | Additional blocked host or container paths separated by `:`. `/` blocks all folders. |
| `LUDOCK_DOCKER_SOCKET` | `/var/run/docker.sock` | Socket path inside Ludock |
| `LUDOCK_LISTEN` | `:3000` | Internal listener. To change the public port, edit the Compose port mapping. |
| `LUDOCK_DATA_DIR` | `/data` | Database and identity key folder |
| `LUDOCK_RECOVERY_PASSWORD` | None | Only for [administrator recovery](#recover-an-administrator-account) |

### Private registries

For updates and registry checks, mount a read-only folder containing a
Docker `config.json` with inline `auths` entries. Keep it outside all
game data. Add these entries to the existing service.

```yaml
services:
  ludock:
    environment:
      LUDOCK_DOCKER_CONFIG: /registry
    volumes:
      - /srv/ludock-registry:/registry:ro
```

## Behind the scenes

[Status](#server-status) · [Container changes](#when-a-servers-container-changes) ·
[Helpers](#helpers) · [Working folders](#ludocks-folders-in-server-data) ·
[Results](#activity-results) · [Player warnings](#warnings-that-cant-go-out) ·
[Outages](#how-outages-are-timed) · [Recovery](#after-an-interruption)

### Server status

| Status | What to check |
| --- | --- |
| Starting or Slow start | The first health check hasn’t passed. Check **Logs** for startup problems. |
| Unhealthy | Docker’s health check failed repeatedly. |
| Crashed | The container exited with an error. Check the last log entries. |
| Out of memory | The kernel killed the game. Check **Resources** and its memory limit. |
| Force-stopped | The game exceeded its shutdown time. Recent progress may be lost. |
| Down | An unexpected stop lasted past the alert delay. |
| Not answering | The container is running, but the game stopped responding. |
| Keeps restarting | Docker repeatedly restarts a game that exits. Stop it, check logs and settings or restore a backup, then start it. |

**Overview → Resources** shows history. 100% CPU means one core.
**Details** shows the health check and, for administrators, container,
image and port information.

### When a server's container changes

Compose identity comes from project, service and replica. A standalone
container uses its name.

| Change | Effect |
| --- | --- |
| New password, port, label or environment variable | Panel choices, history, sharing and schedules stay. |
| Different game or data folders | Members and their schedules pause until **Confirm and restore access**. Administrators keep access. |
| Rename a container or Compose service, or change projects | The old server shows as missing. Moving a Compose folder can change its default project name. |
| Replacement during setup or confirmation | Review the new container and confirm the selection again. |

On the missing server, choose **Review containers** if its new image is
unrecognized. For a rename, use **Move to** or **Running under another
name?** to select the same game. Check the data folders before restoring access.

The move transfers backups, schedules, sharing, monitoring, history,
saved name, join address and player note. The destination keeps its own
settings and grants. Check any overlapping schedules listed in the result.

Ludock keeps a missing server’s backups until you move or delete them.
They block removal of the missing server. For an already removed server,
find its backup list under **Settings → Backups**. To exclude a container
enabled by label, change `ludock.enable` to `"false"` and recreate it.

### Helpers

Ludock uses short-lived containers from its own image.

- **Files and backups** run as root without networking and mount only
  approved data. Idle helpers exit after 35 minutes. Bind mounts need
  verified paths and recursive read-only support. Symlinked sources and
  Docker Desktop aliases can prevent access. Named volumes need the
  `local` driver without host path remapping.
- **Console, player and status checks** share the game’s network and
  connect on `127.0.0.1` by default. Console passwords reach helpers
  over standard input.

### Ludock's folders in server data

Ludock reserves names beginning with `.ludock-` in any letter case.
**Files** hides them. Backups skip them and restores leave them in place.

| Name | Purpose | Cleanup |
| --- | --- | --- |
| `.ludock-restore-<id>` | Staged restore and the data it replaces | After completion or undo |
| `.ludock-unpack-<id>` | Extracted archive beside the original | After unpacking or at next startup |
| `.ludock-upload-<id>.tmp` | Incomplete upload or edit | At completion, or on a later upload there once it’s an hour old |

**Keep restore folders until recovery finishes.** They may contain the
only copy of earlier data. A restore folder nested below a data root
blocks restoring its parent. Backups can still run but skip it and record
the omission in **Activity**. Finish or undo the associated restore first.

`ludock-set-aside-<id>` has no leading dot. An undo puts displaced files
there, including changes made by the game. Files shows them and backups
include them. Check the contents before deleting them or restoring again.

### Activity results

| Result | Meaning |
| --- | --- |
| Queued | Waiting for the server or backup folder |
| Running | In progress, including checking players, warning them or waiting a minute |
| Succeeded | Finished, including work completed during recovery |
| Already up to date | The image tag was unchanged |
| Skipped | No action taken, such as a scheduled command on a stopped game |
| Failed | Work failed. Check the reason and the server’s final state. |
| Interrupted | Ludock restarted and couldn’t finish the job safely |
| Cancelled | Called off before work began. The entry names who cancelled it. |

**Needs attention** usually clears a failure after the same task succeeds.
A successful backup, restore or update can clear an earlier restore failure.
Unfinished restores stay until resolved. Missing previous data requires a
successful restore. Force-stops and requests for administrator help stay listed.

### Warnings that can't go out

For a manual action, Ludock checks players after any image download or
archive verification. It skips the warning on an empty or repeatedly
restarting game. An unknown count still triggers a warning if selected.

If the console or Docker is unavailable, Ludock tries for a minute.
Players get a full minute from delivery. If delivery fails, work proceeds
and **Activity** records the failure. After a Ludock restart, the countdown
resumes unless more than five minutes have passed since the announced
time. In that case Ludock leaves the game alone.

When supported, Ludock sends **Save world** and waits five seconds before
stopping. It allows 120 seconds for shutdown, longer for slow games or a
longer `stop_grace_period`. Terraria also receives `exit` to save and quit.

### Files: permissions and protected folders

Ludock excludes system paths, Docker sockets and folders containing or
inside its own data or backups. If it can’t inspect its container, it
offers no folders. Mounting the host’s `/` inside Ludock can exclude
everything.

New uploads and unpacked files take their parent folder’s owner and
normal creation permissions, including default ACLs. Group-writable folders
also grant the group write access. Replacements keep the existing owner,
permissions and ACL. For non-root owners, Ludock restricts group, other
and ACL permissions that could grant the owner more than their own mode.

Files refuses to delete, rename or move a folder holding a restore stage.
Deleting a symbolic link leaves its target alone. Exclude links when
downloading or moving a selection.

### How outages are timed

Change thresholds under **Overview → Monitoring → Monitoring settings**.
Planned stops through Ludock don’t alert. Maintenance pauses monitoring.

| Alert | Default threshold |
| --- | --- |
| Server unavailable | Unexpected stop or failing health check for 120 seconds |
| Server still starting | Health check still starting after 10 minutes |
| Game not answering | A previously responsive game stops answering for 120 seconds |
| Disk nearly full | 90% full |
| Memory near its limit | 90% of a configured limit for 5 minutes |

Ludock alerts once per outage and once on recovery. **Outage since** uses
Docker’s stop time. The alert delay starts when Ludock notices. A server
already stopped on discovery stays quiet until it runs. Repeated restarts
count as one outage until the game answers or stays up for **Wait before
alerting**. Disk checks run about every 10 minutes with a page open,
otherwise every 30 minutes.

Slow startup gets five times the alert delay, capped at 30 minutes unless
the configured delay itself is longer. Automatic recovery requires a
previously successful check. It stops after three restarts in six hours
or if the game still doesn’t answer after its startup allowance.

An automatic empty-server stop needs continuous zero readings. Missing
counts, a player joining or a restart resets the timer. Ludock checks again
after saving. A player joining between that check and shutdown can still
be disconnected.

### After an interruption

On shutdown Ludock gives active work about six seconds to finish. At
startup it removes leftover helpers and checks recorded work before
starting anything new. Look in **Activity** for the final result.

| Work interrupted | On restart |
| --- | --- |
| Stop | Wait for the existing stop and leave the game stopped. |
| Restart | Start once if it’s still the run Ludock stopped. Leave an externally started or replaced server alone. |
| Backup, including one before a restart | Bring back a server stopped for copying. Don’t repeat the backup. |
| Restore or unpack | Finish or undo the restore using its journal. Remove incomplete unpacks. |
| Cancelled work | Keep it cancelled. A resumed warning can still be cancelled. |
| Other work | Mark it interrupted if it can’t be finished safely. |

A recovered job shows **Succeeded** if it achieved its goal. A rolled-back
restore or an unfinished backup shows **Interrupted**.

#### Interrupted game image updates

- **Scheduled download.** Try again unless the run is over five minutes late.
- **Before replacement starts.** Return the server to its prior state.
- **During startup checks.** Undo the update and leave the original stopped.
  The new image may already have changed game data.
- **Removing the original.** Finish the swap. For a previously running
  server, start the replacement once if needed and verify it for 10 seconds.
  Check **Needs attention** for a failed check or missing replacement.
  If Docker can’t confirm the outcome, verify the game yourself.

### A restore that stopped partway

**Stop other writers before restoring or undoing.** Ludock checks for
other containers starting about once a second. It can’t see every writer
on the host or another machine. On shared storage such as NFS, a file
created during a move can be overwritten, even if it appeared seconds
earlier elsewhere.

Open **Activity** and find the restore.

| Where it stopped | What to do |
| --- | --- |
| Before any data moved | Nothing. Ludock removes the unpacked copy. |
| After data moved, with no other writer | Ludock rolls back. Check `ludock-set-aside-<id>` for displaced data. |
| Another writer started after data moved | Stop that writer. The previous data can be in `.ludock-restore-<id>/old`. Choose **Undo the restore**. |
| New data committed, cleanup failed | Leave the stage alone. The next backup, restore or update removes it. |

Administrators can choose **Needs attention → Undo the restore**.
Ludock warns players where possible, stops the game, sets aside conflicting
data, puts the originals back and returns the game to its previous state.
If the stage is missing, Ludock leaves the data in place and reports it.

The next backup, restore, update or restart with a backup also attempts the
undo first. Ludock can finish it at startup if the game is stopped.
If the game or data folders changed, return them to their previous
definition. A nested [restore folder](#ludocks-folders-in-server-data)
can also block recovery. Until Ludock can place the old data safely,
it refuses the undo and those jobs without stopping the server.

### When Docker restarts

Ludock waits up to 90 seconds for Docker and records the wait in **Activity**.

- Starts, stops, inspections and update steps resume after checking what
  Docker already did.
- Backup copying and restore unpacking can restart up to three times.
  Ludock waits for the old helper to exit and clears partial output first.
- A restore interrupted while moving files rolls back.
- Scheduled console commands, errors returned by Docker and work with an
  unknown outcome fail. An outside start still counts as an outside change.

With `live-restore`, Docker can replace the mounted socket. If the old
socket stops answering, Ludock exits so `restart: unless-stopped` can
mount the new one. Open consoles try to reconnect for about two minutes.
