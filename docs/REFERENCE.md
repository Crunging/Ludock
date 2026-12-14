# Reference

Details for looking things up, then options for unusual setups. Everyday tasks
are in the [guide](GUIDE.md).

## Supported games

Containers on these images are added by themselves. **Settings → System** shows
the same list. Images are recognized by the end of the repository name,
ignoring registry, tag, and digest, so private mirrors work; recognizing an
image doesn't verify where it came from.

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

The console port is where Ludock sends commands, inside the container; a
container that sets `RCON_PORT` uses that port instead of the default. The
status check asks the game whether it answers; when the image documents a
variable for its port, listed after the port, that variable's value wins.
The Steam server query is Valve's A2S, which Valheim answers only when the
server is public. If your server answers one that isn't listed, set
`ludock.query: a2s` and `ludock.query.port`.

A supported game without a status check of its own uses its image's Docker
health check, when the image has one: healthy is answering, and unhealthy
after it was healthy since the container started is not answering, which
alerts and can restart the server like a status check. Docker calls a
container unhealthy only after its check fails several times in a row (about
90 seconds by default). A health check sees only what it tests: Factorio's
and Bedrock's ask the game, but Palworld's and Vintage Story's only check
that the process exists, so a hung server still passes them. Health check is
listed for the images known to have one; no health check means no claim.
`ludock.query: none` turns this off too.

Games on server input (Terraria, Bedrock, Vintage Story) print their replies
in their own output rather than answering a command. Ludock types the list
command and reads the reply from the log lines that follow it; other lines
in between are skipped, a reply that never comes counts as unknown, and only
the names are kept. While a page shows the server, the command and its reply
appear in its log about every 30 seconds.

What each game gets beyond start, stop, files, and backups:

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

Names need the console's password; a count comes from the status check.
"Restart updates the game" holds unless the image's own settings pin a version
or skip updates.

Project Zomboid and Conan Exiles get no kick or ban buttons: Zomboid's names
can hold spaces its commands need quoted, and Conan's kick takes a row number
that can change. Terraria and Bedrock offer them only for names without
spaces. 7 Days to Die and Vintage Story bans need a length, and Bedrock has no
ban command, so those stay in the console. Palworld's warnings go over its
REST API, which keeps the spaces RCON's `Broadcast` drops; they're offered
while `REST_API_ENABLED` (`RESTAPI_ENABLED` on jammsen's image) is on, both
images' default.

### Checked on real servers

These games were run on their real images, under Compose, with Ludock beside
them. What each needs, and what files and backups take:

- **Minecraft** (`itzg/minecraft-server`): nothing; Ludock reads the RCON
  password the image generates.
- **Terraria** (`hexlo/terraria-server-docker`): `stdin_open: true`, with or
  without `tty`. Files and backups take the worlds folder mounted. The ban
  list, which also bans each player's address, lives in
  `/root/.local/share/Terraria/banlist.txt`, outside it, so backups don't
  include it. The image has no health check, so Terraria gets no automatic
  restart. `ryshe/terraria` and `beardedio/terraria` were only inspected.
- **Factorio** (`factoriotools/factorio`): nothing; the console uses the
  password the image generates.
- **Valheim** (`lloesche/valheim-server`): `SERVER_PUBLIC` on, its default,
  which lists the server publicly; without it there is no count, status check,
  or automatic restart. Files and backups take `/config`, not the server the
  image downloads into `/opt/valheim`.
- **Vintage Story** (`zsuatem/vintagestory`): `stdin_open: true`.
  `devidian/vintagestory` wasn't run.
- **Minecraft: Bedrock Edition** (`itzg/minecraft-bedrock-server`):
  `stdin_open: true`, and its port published as
  [TCP 19132](#addresses).
- **Palworld** (`thijsvanloef/palworld-server-docker`): `RCON_ENABLED=true` and
  `ADMIN_PASSWORD`. Files and backups take the saves in `/palworld/Pal/Saved`,
  not the server download around them; `ludock.files: "/palworld"` takes the
  whole folder.
- **Core Keeper** (`escaping/core-keeper-dedicated`): no address unless
  `SERVER_PORT` is set, since the game otherwise connects through Steam's
  relay. Files and backups take `/home/steam/core-keeper-data`, not the server
  download.
- **V Rising** (`trueosiris/vrising`): `HOST_SETTINGS_Rcon__Enabled=true` and
  `HOST_SETTINGS_Rcon__Password`, where Ludock reads the password. The game
  has no player list or save command, and Docker's stop doesn't save it, so a
  stop or backup keeps its last autosave, every 2 minutes by default
  (`AutoSaveInterval` in `ServerHostSettings.json`). Files and backups take
  `/mnt/vrising/persistentdata`, not the server in `/mnt/vrising/server`.
- **Enshrouded** (`sknnr/enshrouded-dedicated-server`,
  `mornedhels/enshrouded-server`): nothing. Files and backups take sknnr's
  `savegame` volume, or mornedhels' `/opt/enshrouded/server/savegame` inside
  its server download; with another `SERVER_SAVE_DIR`, name it in
  `ludock.files`.
- **7 Days to Die** (`vinanrra/7dtd-server`): nothing. The image leaves
  `TelnetPassword` empty in `sdtdserver.xml`, so Ludock connects without one
  from inside the container; a password set there is read from that file. With
  the image README's `START_MODE=1`, a restart doesn't update the game. Files
  and backups take `/home/sdtdserver/.local/share/7DaysToDie` and LinuxGSM's
  config, not the server in `/home/sdtdserver/serverfiles`, LinuxGSM's
  backups, or its logs; `ludock.files` takes them back.
- **Project Zomboid** (`renegademaster/zomboid-dedicated-server`) didn't run:
  the image, last updated in 2024, fails on the current game and on Build
  41.78. Files and backups leave out the server download in
  `/home/steam/ZomboidDedicatedServer`.

Not run on a real server, so they follow their images' documentation only:
Counter-Strike 2, Conan Exiles, Rust, Satisfactory, both ARKs, and Don't
Starve Together.

## Labels

Labels are the advanced way to add or adjust a server. Put them on the
container where it's defined, such as its Compose service:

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

| Label | Purpose |
| --- | --- |
| `ludock.enable` | `"true"` adds the container, even one that can control the host; `"false"` leaves it out, whatever the panel says |
| `ludock.name` | Display name when no name is saved in Ludock. Ludock trims the ends and shows repeated spaces, tabs and line breaks as one space. Type the name as shown to confirm an action. A missing or blank label falls back to the Compose service name (`minecraft`) or the container name outside Compose. For service names, Ludock adds the replica number after the first (`minecraft 2`) and the project when needed to tell servers apart (`minecraft (survival)`) |
| `ludock.game` | The game: its `ludock.game` value under [Supported games](#supported-games), or its name there, in any case. Any other value is shown as typed |
| `ludock.address` | Exactly what players type to connect, such as `mc.example.com`, `play.example.com:30000`, or `[2001:db8::1]:2456` |
| `ludock.console` | `minecraft-rcon`, `source-rcon`, `rust-webrcon`, `telnet-console`, or `stdin-console`; `disabled` or `none` turns commands off |
| `ludock.console.port` | The console port inside the container, if not the default |
| `ludock.console.host` | Connect to the console at this host directly. These protocols aren't encrypted, so use it only for a trusted host |
| `ludock.console.password-env` | The **name** of the container's environment variable that holds the console password, never the password |
| `ludock.query` | `minecraft-ping` or `a2s`; `disabled` or `none` turns the status check off |
| `ludock.query.port` | The status check port inside the container |
| `ludock.files` | Comma-separated container folders for files and backups, such as `"/data/worlds,/data/config"`; empty turns both off |
| `ludock.secret-env` | Comma-separated **names** of more environment variables to hide from logs and consoles |

A `ludock.game` label alone doesn't add an unsupported image; add the
container in the panel or with `ludock.enable`. Invalid label values are
ignored. **Settings → System → Container label problems** lists an invalid
`ludock.enable` or `ludock.address` and incomplete Compose labels.

Ludock can back up eight separate data folders per server. A folder
already covered by its parent counts only once. If there are more than
eight, or an explicit path falls outside the approved mounts, Ludock
refuses the backup before stopping the game. Check **Backups** and set
`ludock.files` to just the folders to include. Previously saved archives
remain available.

`ludock.files` never offers a folder that holds, or is inside, one of Ludock's
own folders or volumes, and offers none while Ludock can't inspect its own
container. A host's `/` mounted into Ludock holds every folder, so then none
is offered. Variables whose names look like credentials, such as
`RCON_PASSWORD`, `DB_PASS`, or `API_KEY`, and passwords inside URLs are hidden
already, without `ludock.secret-env`. A value is hidden only where it's
printed exactly as set; a game that changes it, such as by encoding or
shortening it, can still show it.

### Which containers Ludock manages

In order:

1. A `ludock.enable` label decides. Any value other than `true` or `false`
   leaves the container out.
2. Containers that can control the host are left out: privileged ones, and ones
   that mount a Docker, Podman, containerd, or CRI-O socket, or bind `/`,
   `/run`, `/var/run`, the container runtime's storage, or a folder holding
   them. The panel can't add them, and a `ludock.enable` label their image
   sets doesn't count: it must be set where the container is defined. The
   [guide](GUIDE.md#servers-that-can-control-the-host) says why and what to do.
3. Compose one-off containers (`docker compose run`) are left out.
4. A container added in the panel is managed; one removed there is left out.
5. Containers on supported images are managed; others are left out.

Panel choices, sharing, and schedules survive the container being recreated
([how a server is recognized](#when-a-servers-container-changes)).

## Addresses

**Overview → Connect** lets an administrator set the exact address for
one server, such as `play.example.com:30000`, `mc.example.com`, or
`[2001:db8::1]:2456`. A saved address takes priority over the
[`ludock.address` label](#labels). Clear it and save to use the label
again, or automatic detection if the label is absent or invalid. Neither
choice changes Docker or opens a port.

If Docker lists `0.0.0.0` or `::`, the port listens on all interfaces.
For a join address, a label or the public address in Settings, use the
host's IP address or a name players can reach.

In **Settings → Server address**, enter a host name or IP address without
a port. IPv6 addresses work with or without brackets. Leave the field
empty to use the host from your browser.

Ludock adds the host port published for the game's own port and protocol.
It ignores ports published only on loopback. Without a game preset,
Ludock shows an address only when there's one distinct host port. If
Docker assigns the port at startup, start the server to see it.

Core Keeper uses a game ID by default. For direct connections, Ludock looks
for the UDP port set by `SERVER_PORT`. Minecraft: Bedrock Edition connects
on TCP 19132. For the older UDP transport, set the address for that server.

If the address is missing, open **Overview → Connect → Why no address?**
as an administrator. Check the game port and protocol against the mapping
in **Details**. If several ports could be the right one, the server uses
host networking, or players join through a proxy, enter the address they
use. Ludock ignores invalid addresses. Choose **Check saved address** or
**Check address label** to correct the address in Ludock.

## Limits

| What | Limit |
| --- | --- |
| Upload | No size limit by default, but a file is refused if it would leave less than 1 GiB free on the server's disk (a twentieth of a disk under 20 GiB), a margin for the game that the disk's own rounding can dip into slightly, and no folder is made for it; set a limit in **Settings → Advanced** |
| Folder upload | 32 folders deep below the folder you upload into |
| Text preview and editing | 512 KiB; larger or binary files download instead |
| Unpacking an archive | 20 GiB, 100,000 entries, 64 nested folders, and 100 times the archive's size plus 1 MiB; 30 minutes |
| Selection | 500 entries in one folder, with up to 16 KiB of names in total |
| Folder listing | 10,000 entries |
| Upload or download | 30 minutes, or 30 seconds without data for an upload |
| Other file actions | 55 seconds |
| Backup archive | 100,000 entries and 64 folder levels; use `ludock.files` for smaller folders |
| Game console command | 1,024 characters |
| Shell command | 4,096 characters, 60 seconds |
| Schedules | 100 per server and 1,000 in total, including paused ones |
| Activity | The newest 100,000 entries; finished work older than 90 days leaves once its entries do, keeping each server's newest 100 |
| Scheduled command | One line, 500 characters |
| Schedule warnings | Up to 10, each 1 to 60 minutes before |
| Waiting for an empty server | 1 to 360 minutes |
| Email recipients | 10 per destination |

Text files that mix line endings can't be edited in the browser, since it
can't keep them; download those instead.

## Health check

`GET /api/v1/health` needs no sign-in. It answers 200 with
`{"database":"connected","docker":"connected","status":"ok"}` while the
database and Docker are reachable, and 503 with `{"status":"degraded"}`
otherwise. The image's `HEALTHCHECK` runs `ludock healthcheck` against it.
Ludock has no other HTTP API.

## Webhook alerts

The **Webhook** destination sends each alert as a JSON `POST`:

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
|---|---|
| `source` | Always `ludock` |
| `id` | One per alert and destination; a retry repeats it |
| `kind` | `event` for an alert, `test` for **Send test notification** |
| `alert` | The alert type: `problems`, `failures`, `results`, `images`, or `players`, in the order **Alert types** lists them. A test has none |
| `message` | The alert as people read it. Its wording can change between versions, so scripts should go by `alert` |
| `createdAt` | When the alert was raised, in UTC |

The token, when you set one, is sent as the `Authorization` header exactly as
typed. Any 2xx answer counts as delivered, and redirects aren't followed.

## Updates

Administrators can schedule **Update** on a server’s **Schedules** tab.
Ludock pulls its image before waiting for players or warning them. If a warning
is due before the scheduled time, the download starts ahead of that warning,
and one that finishes too late for it moves the run back, so players still get
their whole wait and warning. An unchanged image ends the run as **Already up
to date**. With a newer image,
the schedule follows its player and backup choices and uses the update process
below. If another tool changes the checked image before the update, the run
fails instead of installing a different image. If Ludock restarts during the
download, it downloads again once back, unless more than five minutes have
passed since the scheduled time; then the run is missed.

**Update server** (**Update image** for a game Ludock doesn't know) pulls the
tag the container was created from and, if the image changed, replaces the
container:

- It stops the server, takes a backup if chosen, and creates the new container
  beside the stopped one with the same environment, command, ports, networks,
  static addresses, restart policy, mounted folders, and volumes, including
  unnamed ones. Settings that only repeated the old image's defaults come from
  the new image.
- A running server's new container must become healthy, or keep running for 10
  seconds if the image has no health check; one whose health check is still
  starting after 3 minutes is accepted. Only then does Ludock remove the
  original and give the new one its name. Until then neither restarts on its
  own, so Docker can't run both. The server ends running or stopped as Ludock
  found it when it stopped it, after the download, even if another tool
  started or stopped it meanwhile.
- If the new container stops, restarts, or turns unhealthy before then, Ludock
  removes it and restores the original, stopped. Check **Activity**, restore
  the backup if needed, then start the server.
- Ludock never edits Compose files. Compose recognizes the new container as its
  own, so a later `docker compose up` usually leaves it alone, and changes you
  make to the definition still apply the next time you run your own tool.
- Files changed inside the container outside its volumes and mounts are lost,
  as with any recreation.
- An unnamed volume, such as one an image declares or a Compose `- /data`
  line makes, stays with the server. Docker hands an existing volume to a new
  container only by its name. `docker rm -v` removes only volumes a
  container got without one, and `docker compose down -v` those and the
  volumes the Compose file names, so both leave it behind. Compose does the
  same when it recreates a container itself. **Activity** says so after the
  update. Before `down -v`, list the server's volumes with
  `docker inspect -f '{{range .Mounts}}{{.Name}} {{.Destination}}{{"\n"}}{{end}}' <container>`,
  then, once you no longer want its data, remove the one left over with
  `docker volume rm <name>`. Naming the volume in the Compose file avoids this
  for a new server; an existing server's data stays in its unnamed volume, so
  copy it into a named one before switching, or the server starts with an
  empty one.
- **Advanced → Update even if the image is already up to date** recreates the
  container anyway, such as to pick up a game update that installs on startup.

Not supported: images pinned by digest or ID, [`--rm` containers](#servers-started-with---rm),
Swarm services, and servers whose network, process, or IPC namespace another
container joins. Update those with the tool that made them.

**Newer image checks:** about every six hours Ludock asks each image tag's
registry, through Docker and without pulling, whether the tag points to a newer
image. Administrators then see **Update available** on the server list and
**A newer image is available.** on the **Update** tab. A registry that can't
be reached isn't an alert; the tab says the last check failed. Images built or
loaded locally can't be compared. Docker Hub counts each check against its
pull rate limit. Turn the checks off in **Settings → Advanced → Image
updates**.

## Backup storage

**Settings → Backups** shows where backups go, the space they use, and the
free space left. Under **Settings → Advanced → Backup folder and limits**:

- **Backup folder:** one of the folders mounted for backups.
- **Minimum free space (GiB):** kept free on the backup disk, and on game-data
  disks during restores and unpacking. 5 GiB by default.
- **Total limit for all backups (GiB):** off by default. Backups whose
  archives are gone, from the second copy too, or aren't the size they were
  saved at, don't count toward it or the space used in **Settings → Backups**
  (unless a folder can't be read, in which case its backups count as recorded
  and the page says so).
- **Also copy backups to:** the [second copy](#a-second-copy-of-backups).

Once these settings are saved, Ludock never changes them by itself. To turn
backups off completely, set `LUDOCK_BACKUP_ROOTS` to empty.

### How backup space is counted

A backup without room for even empty data folders, under the total limit or
above the free space kept, is refused before the server stops. A backup whose
archive is gone or damaged doesn't count toward the total limit, so it never
stops new backups. One in a folder Ludock can't reach counts toward the limit
for new backups, but never makes Ludock remove others.

### Backups on another disk

Replace the `ludock-backups` volume in `compose.yaml` with a folder on that disk,
created first, writable, and separate from game data. If you already have
backups, stop Ludock and copy the old volume's files into the new folder
first, including the `ludock-data-*.tar` saves; Ludock can't use archives left
behind.

```yaml
services:
  ludock:
    volumes:
      - /srv/ludock-backups:/backups
```

Run `docker compose up -d`. Ludock finds its own container to check the mount;
if it says it can't, set `LUDOCK_SELF_CONTAINER`.

### A second copy of backups

If the backup disk or the host is lost, its backups go with it. To keep a copy
somewhere else, such as a NAS share, a USB disk, or a folder synced to the
cloud:

1. Mount that folder at `/backups-copy`:

   ```yaml
   services:
     ludock:
       volumes:
         - /mnt/nas/ludock:/backups-copy
   ```

2. Run `docker compose up -d --force-recreate ludock`.

Ludock finds the folder and starts copying to it by itself; **Settings →
Backups** says so. To stop, or to use another approved folder, choose under
**Also copy backups to** in **Settings → Advanced**; that choice sticks, even
while `/backups-copy` stays mounted. A second folder listed only in
`LUDOCK_BACKUP_ROOTS` is used only once chosen there.

Ludock copies the backups you already have, then each new one after its server
is back as it was, so the copy adds no downtime. Each copy is checked against
the original before it's named `<id>.tar`.

- A failed copy leaves the backup intact. Ludock retries after 1, 5 and
  30 minutes, then every 6 hours, and sends one alert if the third try fails.
  After reconnecting a drive or freeing space, choose **Retry now** beside
  **Second copy failed** on the server's **Backups** tab. Saving the backup
  settings retries all failed copies.
- **Removal:** when a backup is removed, its copy is removed too; the second
  folder needs no limits of its own.
- **Using the copy:** if a backup's archive is missing from the backup folder,
  or isn't the size it was saved at, Ludock reads the copy. **Check backup**
  and **Restore** also verify the archive's contents and checksum. If the
  original fails, both try the second copy. **Check backup** leaves the
  game running and records the result in **Activity**. While the backup
  shows **Second copy passed**, its menu and the check result offer
  **Browse second copy** and **Download second copy**. These links read
  only the second copy. Check again after repairing the original to
  update the menu. The ordinary **Download** and **Browse files** links
  use the original when it's the right size. Once the browser opens
  the second copy, folder links and file downloads keep using it even
  if the original comes back.
  Browsing and downloading don't repeat the checksum check.
  If the backup disk is lost, choose the second folder as the backup folder.
  Ludock keeps using the backups there even after you add a new second disk.
  If you mount a replacement at the old path, select it under **Also copy
  backups to**. Ludock fills in missing archives and leaves conflicting files
  alone.
  If the whole host is lost,
  [restore Ludock's data](#restore-ludocks-data)
  from it first.
- **A folder that's away:** retention never removes or hides a backup whose
  folder can't be reached, since a disk may only be unmounted for now. The
  **Backups** tab marks it, and deleting it asks first, then removes it from
  Ludock with its second copy and leaves the old folder as it is. A folder
  that stops responding, such as a stuck network share, is given up on after a
  few seconds: the tab says so, and a restore fails before stopping the server.
  One that freezes while an archive is being read is given up on after two
  minutes without an answer; a restore then fails and leaves the game data as
  it was.
- **Changing the folder:** a new second folder gets a copy of every backup;
  until then a backup shows **Second copy waiting**. Old copies stay where they
  were, and Ludock no longer tracks them.

## Unusual setups

### Servers started with `--rm`

Docker deletes a container started with `--rm` (Compose doesn't do this) the
moment it stops, together with any unnamed volume its world may be in. Ludock
never stops one: its page says so, and Stop, Restart, backups, restores,
updates, scheduled stops and restarts, and automatic restarts aren't offered
for it. Watching it, its console, logs, players, and files work as usual.
Recreate it without `--rm` to manage it fully.

### Shared and nested mounts

- **One folder of a volume** (`volume-subpath`, or `volume.subpath` in
  Compose): Files and backups show just that folder, and servers on separate
  folders of one volume don't hold up each other's backups.
- **`--volumes-from`:** a volume shared this way isn't offered, since Docker
  doesn't show which folder of it the server has.
- **A mount inside a data folder:** a backup needs each data folder inside a
  writable directory mount, with no other mount nested inside it and no
  overlap with another data folder. That includes a disk or network share the
  host mounted inside the folder Docker mounts, which Docker doesn't show: the
  backup finds it before stopping the server and refuses, and the **Backups**
  tab then says so until you choose **Check again**. Use `ludock.files` to
  pick folders that qualify. Files never deletes, renames, or moves a folder
  that is, or holds, a folder mounted separately, such as `./mods:/data/mods`
  inside `./data:/data`.
- **What a backup keeps:** permissions, including folders' setgid and sticky
  bits, owners, modification times, and ACLs (the extra permissions for
  specific users and groups that NAS systems often set), and a whole restore
  gives each data folder its own owner and permissions back. Symbolic links keep
  their target text, owner, and modification time. Ludock never follows them.
  Single-file mounts, hard links, and special files are refused; other extended attributes
  (such as SELinux labels and file capabilities), sparse files, setuid, and
  files' setgid aren't kept. Storage that can't set file times at all, such
  as some FUSE filesystems, restores the content with today's times.
- **ACLs in the archive:** each file's and folder's ACL, and each folder's
  default ACL, are kept with numeric user and group IDs, in the standard
  `SCHILY.acl.access` and `SCHILY.acl.default` records that GNU tar and bsdtar
  read with `--acls`. A tool or storage that ignores ACLs restores the same
  permissions or fewer, never more; only the entries for specific users and
  groups are lost, and a restore onto such storage says so in **Activity**. A
  file that had no ACL comes back without one, a data folder keeps the ACL it
  has now, and an ACL of more than 1024 entries stops the backup.

## Ludock itself

### Update Ludock

**Settings** says at the top when a newer image is published for Ludock's
tag, and an administrator can choose **Update Ludock**:

1. Ludock downloads the new image, with the credentials server updates use
   (`LUDOCK_DOCKER_CONFIG`). Meanwhile no new work starts.
2. It writes a copy of its database beside it, `ludock.db.before-update`, and
   starts a short-lived helper container from its own image, with only the
   Docker socket.
3. The helper creates the new container from Ludock's definition, under a
   temporary name, stops Ludock, and starts the new one. Meanwhile only the
   old container has a restart policy, so a reboot starts the old version.
4. Once the new version's health check passes, the helper gives it Ludock's
   restart policy, taken from the old container first, removes the old
   container, and gives the new one Ludock's name.

Game servers keep running throughout, and the page comes back by itself on
the new version. **Settings → System** shows the version, and **Activity →
Everything** records who updated Ludock and how it ended.

If the new container doesn't start, stops, reports unhealthy (as an image
older than Ludock's data does), or isn't healthy within 3 minutes, the helper
removes it and starts the old container again. That Ludock puts the copy of
its data back before it opens it, so a version put back opens its data as it
was just before the update; only a sign-in after the copy is undone. The one
exception is the old container started by hand after the new version took
over an update that stopped partway: it starts on the data as the new
version left it, and says so in its log.
**Settings** and **Needs attention** say why, until an administrator
dismisses it.

While it runs, in either version, Ludock accepts no new work, for example a
restart someone asks for or one a schedule or automatic restart would queue,
and no change a put-back would undo, whoever makes it: to settings,
accounts, sharing or schedules, a sign-out, a password change or reset, or
turning two-factor sign-in on or off. Signing in still works. Schedules try
again once it is back, and alerts wait until it ends.

It isn't offered, and **Settings** gives only the reason, when:

- Ludock keeps its data inside its own container rather than in a volume or
  mounted folder: move the data to one first, since recreating the container
  would lose it.
- Work is queued or running: wait for it.

It isn't offered, and **Settings** gives the reason with the commands below,
when Ludock:

- can't prove which container it runs in;
- was started with `--rm`;
- has its health check turned off, or replaced by one of its own (only the
  image's fails when Ludock can't open its data);
- reaches Docker other than through a mounted socket, or through one
  relabelled with `:Z`;
- has a host port Docker picks at each start.

In the folder with its `compose.yaml`:

```bash
docker compose pull ludock
docker compose up -d ludock
```

Its data and your servers stay as they are. Work Ludock is stopped in the
middle of is recovered at the next start. These and the other commands
Settings shows assume a `compose.yaml` with the service named `ludock`; use
your own service name, or your own tool, if yours differ.

If an update is cut off partway, by a reboot, a restart of Docker, or its
helper being stopped, Ludock finishes it by itself where it can. Only one of
its two containers ever has a restart policy:

- Until the new version has passed its health check, that is the old
  container, so after a reboot or a restart of Docker, Docker starts the old
  version. It stops the new one, puts its copy of the data back, removes the
  new container, and says the update was cut off. Starting the old container
  by hand does the same. While the helper still runs, the old version waits
  for it, and it never starts beside a new version Docker can't confirm
  stopped: Docker starts it again a little later. Nor does any Ludock start on a data
  folder another Ludock runs on, in whatever container: it says so and
  stops.
- Once the new version has passed, that is the new container, so Docker
  starts the new version. If the old container is gone, it gives itself
  Ludock's name, and the update has succeeded.

What can be left to you is the new version running under its temporary name,
`<Ludock's container name>-ludock-update-<id>`, after the helper was stopped
while it ran. **Settings** then says what to run: a `docker rename` that
gives it Ludock's name if the old container is gone, or else the two
commands above with a `docker rm -f` of the new container between them,
which start Ludock again under its own name on the new version. While Docker
can't say which containers are left, it gives no command. With a restart
policy of `no`, a reboot before you run them starts neither container: start
the new one with `docker start` and its temporary name, or run the commands. Until what the
update left is gone, a new update isn't offered; then **Settings** says
nothing is left to do and which version runs, until an administrator
dismisses it. If Ludock was stopped by hand before it handed over to the
helper, the two commands above start it on the new version with its data.

Whichever Ludock records how the update ended first sets the other
container's restart policy to `no`, then gets back the one Ludock had before
the update, so a reboot starts at most one of them, and with an owner's `no`,
neither. So does whichever starts after an update that stopped partway,
however it was started. Until that policy is back, a later update keeps it
as yours; once it is, it is yours to change, and Ludock leaves it. If Docker
won't, Settings says so.

An update that downloaded a new image and didn't succeed points Ludock's tag
back at the image it runs, so a later `docker compose up -d` keeps that
version; `docker compose pull ludock` or **Update Ludock** fetches the newer
one again. If Docker won't, Settings says so. The copy of the data from
before the update stays beside the database when an update didn't finish;
the next update replaces it, and its confirmation says so.

`latest` follows every release. Each release is also published under its
version, such as `1.2.3`, and moves the shorter tags `1.2` and `1`. To stay
on one major version, set `image: ghcr.io/crunging/ludock:1` in
`compose.yaml`. `nightly` is the newest unreleased build.

Ludock won't open a newer database format, data from a pre-1.0 build or
another program's database. It leaves the data untouched, shows the reason
in the browser and in its log, and waits so Docker won't keep restarting it.

To go back after a successful update, stop Ludock, set its image in
`compose.yaml` to the exact version you ran before (for example,
`ghcr.io/crunging/ludock:1.1.0`) and run `docker compose up -d ludock`.
If it reports newer data, as 1.1.0 does after an upgrade to 1.2.0, you'll
need to [restore a Ludock save from before the update](#restore-ludocks-data).
Accounts, sharing and schedules return to the time of that save. Game
worlds stay as they are. Without a compatible save, leave the data in place
and switch back to your usual tag.

**Settings** checks only the tag you run. On an exact version like `1.1.0`,
it won't offer later releases. If you went back to avoid a problem, wait
for a release that fixes it. To resume updates, put your usual image (such
as `ghcr.io/crunging/ludock:latest`) back in `compose.yaml` and run
`docker compose pull ludock` followed by `docker compose up -d ludock`.

### Remove Ludock

In the folder with its `compose.yaml`, let running work finish, then:

```bash
docker compose down
```

Your servers keep running as they were, and Ludock's data and backups stay
in their volumes for a later `docker compose up -d`. Backups restore
[without Ludock](#restore-a-backup-without-ludock). `docker compose down -v`
also deletes those volumes, with every backup in the example `ludock-backups`
volume. A server Ludock updated keeps the container Ludock made, with a
`ludock.update` label nothing reads once Ludock is gone.

### Logs

```bash
docker compose logs --follow --tail 200 ludock
```

For a bug report, turn on **Verbose logging** in **Settings → Advanced**; it
turns itself off after 24 hours. **Settings → System** shows Ludock's version,
whether it reaches Docker, and which container labels it couldn't use.

### Ludock's own data

With backup storage on, Ludock makes its first save after you create the
first administrator. Choosing a new backup folder starts a save there too.
Ludock saves accounts, sharing, schedules, settings, notifications and game
backup records, including server names, join addresses and notes for players.

Ludock saves daily and within about 10 minutes of a new game backup or a
change to your setup or accounts. For example, it saves after you rename
a server or a friend accepts an invite. Nothing stops while it saves.

- Each save is `ludock-data-<date>-<time>.tar` (UTC), a plain tar of the
  database and its identity key. It never appears in a server's **Backups**,
  and never replaces another save, even another installation's in a shared
  folder: it takes the next free second instead.
- Ludock keeps the 3 newest saves and the newest of each of the last 7 days
  with one, and removes older ones only after a newer save is checked. It
  removes only its own saves, which hold its identity key; saves from another
  installation stay as they are.
- With a second copy chosen, the newest save is copied there too, and that
  folder keeps saves by the same rule.
- **Settings → Backups** shows when Ludock last saved its data and copied it
  to the second folder. If the latest save still needs copying, Settings
  identifies the previous copy. After a failure, Settings shows the problem
  and the next retry time. Once you fix the problem, choose **Retry now**.
  Saving backup settings also retries failed saves and copies. Ludock sends
  one alert if the third attempt fails.

A save holds password hashes, two-factor secrets, sessions, notification
tokens, and the key that protects them. Keep the backup folder and the second
folder as private as Ludock's data volume. A save doesn't include game worlds;
those are the game backups.

To keep a save beyond the automatic cleanup, copy it to a private folder.
With the example Compose file, run `docker compose exec ludock ls /backups`
and use your save's filename in place of the example.

```bash
mkdir -p -m 700 "$HOME/ludock-saves"
docker compose cp ludock:/backups/ludock-data-20261120-031500.tar "$HOME/ludock-saves/"
```

### Restore Ludock's data

On a new host, set up Docker and Ludock's `compose.yaml` first. Bring over
the private copy or mount the second folder at `/backups`.

Stop Ludock and choose this installation's newest `ludock-data-*.tar`.
If you're going back to an older version, choose the last save from before
the update. If you kept a private copy, you can skip the second command.

```bash
docker compose stop ludock
docker compose run --rm --entrypoint ls ludock /backups
```

`restore-data` needs a data folder without a database or identity key.
If you're replacing an existing database, move it and its key aside first.
Use a new folder name if `replaced` already exists.

```bash
docker compose run --rm --entrypoint sh ludock -c 'mkdir -m 700 /data/replaced && mv /data/ludock.db* /data/replaced/'
```

Run **one** of the next two commands with the filename you chose.
The first restores a save from the backup folder.

```bash
docker compose run --rm ludock restore-data /backups/ludock-data-20261120-031500.tar
```

For a [private copy](#ludocks-own-data), mount its folder read-only for
the restore.

```bash
docker compose run --rm -v "$HOME/ludock-saves:/saves:ro" ludock restore-data /saves/ludock-data-20261120-031500.tar
```

`restore-data` checks the archive and its key before putting anything in
place. If it says the save is too new, choose an older one. If no save
works, [put back any files you moved aside](#if-the-restore-fails) before
restarting. Starting with an empty data folder creates a new installation.

Once `restore-data` reports the time of the restored save, run
`docker compose start ludock` on the original host or
`docker compose up -d ludock` on a new host. If you mounted the second folder
as the backup folder, choose a new second folder in **Settings**.
Without Ludock, `tar -xpf` a save into an empty data folder, as the user
Ludock runs as.

Afterwards, game backups are listed again and read from the backup folder as
before. Archives made after the save aren't listed, and records of archives
removed since show them as missing. Game servers recreated with the same
Compose project and service are recognized with their sharing and schedules.
A server whose data now lives on a different volume or host folder waits for
an administrator to [confirm the change](#when-a-servers-container-changes);
its older backups then [restore as usual](GUIDE.md#restore-a-backup-or-one-file)
when the server runs the same game with the same data folders inside the
container, such as `/data`. A backup that doesn't match says why;
[restore it by hand](#restore-a-backup-without-ludock). A restore that was
running, or not yet undone, when the save was taken is never undone from the
restored data: its **Activity** entry says so and which `.ludock-restore-<id>`
folder to look for.

### If the restore fails

Keep Ludock stopped until you restore a usable save or put the original
files back. If you moved your database and key aside, run the command
below with the folder name you chose in place of `replaced`.

```bash
docker compose run --rm --entrypoint sh ludock -c '
  for path in /data/ludock.db*; do
    if [ -e "$path" ]; then
      echo "Ludock data already exists. Nothing moved."
      exit 1
    fi
  done
  mv /data/replaced/ludock.db* /data/
'
```

Once the files are back on the original host, [switch back to your usual
tag](#update-ludock) if you tried an older image. Otherwise run
`docker compose start ludock`.

### Restore a backup without Ludock

A game backup is a plain tar. Each data folder is stored under
`snapshot/root-<id>/`, where `<id>` is the first 12 hex digits of the SHA-256
of the folder's container path. Most servers have one folder, such as `/data`:

```bash
id=root-$(printf %s /data | sha256sum | cut -c1-12)
tar -tf backup.tar | head          # shows snapshot/$id/...
sudo mkdir restored
sudo tar -xpf backup.tar --acls --numeric-owner -C restored --strip-components=1 "snapshot/$id"
```

Run these as root so owners stay as they were; `--acls` puts back ACLs. Stop the game, then
replace the contents of its data folder with those of `restored/$id/`, still
as root and keeping owners and permissions, such as with
`sudo cp -a "restored/$id/." <folder>/` after emptying the folder. If the
data folder has a default ACL, a copy, like plain `tar` or bsdtar, lets each
file that had no ACL take it, as any new file there would. For exactly what
Ludock restores, make `restored` with `sudo mkdir -m 700` on the same
filesystem as the data folder, and move the entries in instead, which keeps
each one's ACLs:
`sudo find "restored/$id" -mindepth 1 -maxdepth 1 -exec mv -t <folder>/ {} +`.
Moving leaves the data folder's own owner and permissions as they are;
`restored/$id` itself has the backup's. For a data
folder that is a whole named volume, the folder is the one
`docker volume inspect -f '{{.Mountpoint}}' <volume>` prints; for one inside a
volume, add the rest of its container path to that.

With rootless Docker the host's root is not the containers' root, so do the
same from inside a container, which keeps owners as the game sees them. It needs no path on the
host for a volume, and room on Docker's own disk to unpack the backup:

```bash
docker run --rm -v <volume or folder>:/target -v "$PWD/backup.tar:/backup.tar:ro" alpine sh -c \
  "mkdir /restored && tar -xpf /backup.tar --numeric-owner -C /restored --strip-components=1 snapshot/$id \
   && find /target -mindepth 1 -delete && cp -a /restored/$id/. /target/"
```

Alpine's `tar` and `cp` leave ACLs out, so files keep only the permissions
in their mode, which never give more than the ACLs did. Copied into a folder
with a default ACL, though, they take it, which can give the users it names
access the backup didn't.

In the backup folder itself, each archive is `<id>.tar`. `ls -lt` lists the
newest first (a second copy is dated as its backup, not when it was copied),
and `tar -tf` shows which game's files one holds, which tells servers of
different games apart. Files starting `ludock-data-` are
[Ludock's own data](#ludocks-own-data), not game backups.

### Recover an administrator account

For a forgotten password with no other administrator, in the folder with
Ludock's `compose.yaml`:

```bash
read -rsp 'New password: ' LUDOCK_RECOVERY_PASSWORD && export LUDOCK_RECOVERY_PASSWORD
docker compose stop ludock
docker compose run --rm -e LUDOCK_RECOVERY_PASSWORD ludock recover admin
unset LUDOCK_RECOVERY_PASSWORD
docker compose start ludock
```

Replace `admin` with the username. This also turns off the account's
two-factor sign-in and signs it out everywhere. It doesn't create accounts.

## Deployment

Run one Ludock per Docker host with [`compose.yaml`](../compose.yaml). It keeps
its database in `/data` and backups in `/backups`, in separate volumes.

- **Docker:** Ludock uses the mounted Unix socket and needs Docker Engine 25 or
  later (Engine API 1.44). Remote Docker connections aren't supported. For
  [rootless Docker](https://docs.docker.com/engine/security/rootless/tips/),
  change the socket mount's `source` in `compose.yaml` to
  `/run/user/<uid>/docker.sock`, using the Docker user's numeric ID
  (`id -u`). Keep the read-only mount at `/var/run/docker.sock` inside
  Ludock. On a bind mount, files owned by root inside the container belong
  to the Docker user on the host. Use a backup folder that user can write to.
- **Setup code:** until the first administrator exists, anyone who can open
  the setup page can create that account for the first 10 minutes after
  Ludock starts. After that, the page asks for the one-time code Ludock prints
  to its log at startup. Each restart opens setup for another 10 minutes and
  prints a new code, until setup is done. Failed attempts are limited per
  address. If you start Ludock where others can reach it, set
  `LUDOCK_SETUP_CODE`: setup then needs that code from the first second, and
  it isn't printed.
- **Existing data:** Ludock refuses data it [can't use](#update-ludock).

### Remote access

The Docker socket gives control of the whole host, so expose Ludock beyond a
trusted network only through an HTTPS reverse proxy, and keep port 3000 itself
reachable only from the proxy or your own network: the example `compose.yaml`
publishes it on every interface. Give Ludock a host name of its own: it can't
be served under a path such as `/ludock/`. The proxy must keep the public host
name and port in `Host` or forward them in `X-Forwarded-Host` and
`X-Forwarded-Port`. It must forward the original protocol, pass WebSocket
upgrades and server-sent events without buffering, overwrite any client-supplied
`X-Forwarded-Host`, `X-Forwarded-Proto`, and `X-Forwarded-Port` headers, and
add the visitor's address at the end of `X-Forwarded-For`, on the same line
or a line of its own.

For nginx running on the Docker host, publish Ludock's port as
`127.0.0.1:3000:3000` in Compose. Put this location in the HTTPS `server`
block for Ludock's host name. nginx sends the upstream address as `Host`
and gives Ludock the browser's address in the forwarded headers. If the
public port differs from nginx's listening port, use the public port in
`X-Forwarded-Port`.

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

Then trust the proxy in **Settings → Advanced → Reverse proxy**, so sign-in
limits and the session list see each visitor's own address. When you open
Settings through an untrusted proxy at a private or local address, that section
opens by itself and offers **Trust** with the proxy's address. You can also
enter addresses or ranges, such as `172.18.0.2, 2001:db8::/64`. A trusted
address can claim to be any visitor, so never trust a network shared with
containers you don't control.

### Environment variables

Most installations need none. Set one under `environment:` in Ludock's Compose
file and run `docker compose up -d`. Ludock refuses to start when a value is
invalid and names the variable. The first three are also in **Settings →
Advanced**; a value set here wins, and the panel shows it as fixed.

| Variable | Default | For |
| --- | --- | --- |
| `LUDOCK_MAX_UPLOAD_SIZE` | No limit | The largest uploaded file, such as `500 MB` or `4 GiB` |
| `LUDOCK_LOG_LEVEL` | `info` | `error`, `warn`, `info`, or `debug`, kept until removed |
| `LUDOCK_TRUSTED_PROXIES` | None | Reverse proxies, as addresses or ranges separated by commas |
| `LUDOCK_BACKUP_ROOTS` | `/backups`, plus `/backups-copy` when mounted | Approved backup folders, separated by `:`; empty turns backups off |
| `LUDOCK_SELF_CONTAINER` | Detected | Ludock's own container name or ID, if Ludock says it can't find it. Ludock needs it to find its image and to keep its own folders out of **Files** |
| `LUDOCK_SETUP_CODE` | Printed at start, needed after 10 minutes | Your own setup code, 32 to 128 characters, needed from the start; remove it after setup |
| `LUDOCK_DOCKER_CONFIG` | None | A folder with a Docker `config.json` for [private registries](#private-registries) |
| `LUDOCK_SENSITIVE_PATHS` | None | More container or host paths to block in file access, separated by `:`; `/` blocks every folder |
| `LUDOCK_DOCKER_SOCKET` | `/var/run/docker.sock` | The Docker socket's path inside Ludock |
| `LUDOCK_LISTEN` | `:3000` | The address inside the container; change the published port in `compose.yaml` instead |
| `LUDOCK_DATA_DIR` | `/data` | The folder for Ludock's database and identity key |
| `LUDOCK_RECOVERY_PASSWORD` | None | Only for [recovering an administrator](#recover-an-administrator-account) |

### Private registries

For images from a registry that needs a login, mount a read-only folder with a
Docker `config.json` whose `auths` entries hold the credentials inline, outside
any game's file folders, and point `LUDOCK_DOCKER_CONFIG` at it:

```yaml
services:
  ludock:
    environment:
      LUDOCK_DOCKER_CONFIG: /registry
    volumes:
      - /srv/ludock-registry:/registry:ro
```

Updates and newer image checks then use it.

## Behind the scenes

### When a server's container changes

A Compose server is identified by its project, service, and replica, and a
standalone container by its name, so renaming a standalone container or a
Compose service, or moving a Compose project to another folder (its default
project name), makes a new server, and the old one is listed as missing. When
a server found afterwards has the same game and data folders, the missing
server's page and **Needs attention** offer to move its backups, schedules,
sharing, monitoring settings, activity, saved join address, and note for
players there. The new server keeps its own settings, schedules, and grants.
If there's no match, the missing server's page lets an administrator pick
another server of the same game. Access moved to other data folders waits for
**Confirm and restore access**. A moved schedule that runs at the same time
as a different one of the new server's is kept beside it, and the move's
result lists it to check.
Until they move, its backups stay on its Backups tab for
administrators to download or delete; Ludock never removes them on its own,
and it can't be removed from Ludock while it has any. Servers removed from
Ludock that still have backups are listed in **Settings → Backups**, with a
link to each one's Backups tab.
Recreating it with a new password, port, label, or environment variable keeps
its panel choices, history, sharing, and schedules. A change to its game or to
the data folders Ludock reads and backs up pauses the access of everyone it's
shared with, and their schedules, until an administrator chooses **Confirm and
restore access**, since what they were given has changed. Meanwhile they see
only that the server, by its name, is paused until an administrator confirms
a change to it. Someone whose access was removed is told it ended.

If a selected server is recreated while you're confirming nightly backups
or automatic restarts in **Finish setting up**, Ludock asks you to review
the suggestions again, even if the server kept its name.

### Helpers

Ludock runs short-lived helper containers from its own image:

- **File and backup helpers** mount only approved data, run as root with no
  network, and are removed afterward; idle ones exit after 35 minutes. Bind
  mounts need validated host paths and recursive read-only bind support;
  symlinked sources and Docker Desktop path aliases can prevent access. Named
  volumes must use the `local` driver without options that remap the host
  path.
- **Console, player, and status-check helpers** share the game container's
  network and connect on `127.0.0.1`, so console and query ports needn't be
  published. A console password reaches its helper over standard input.

### Ludock's folders in server data

Ludock keeps a few working folders and files inside a server's data folders.
Every name that starts with `.ludock-`, in any letter case, is Ludock's:

| Name | What it is | When it goes |
| --- | --- | --- |
| `.ludock-restore-<id>` | A restore's staging folder, at the top of a data folder: the backup's data before it moves in, then the data it replaced | When the restore ends, or once [one that stopped partway](#a-restore-that-stopped-partway) is finished or undone |
| `.ludock-unpack-<id>` | An unpack in progress, beside the archive | When the unpack ends, or at Ludock's next start |
| `.ludock-upload-<id>.tmp` | An upload or edit in progress, beside the file | When the upload ends, or, if Ludock stopped meanwhile, by an upload to that folder once it is an hour old |

Files doesn't show these names, and no one can create, rename, move, upload,
unpack, download, or delete one there. A folder holding one can be deleted as
a whole, except one holding a restore's, which Files names instead; that one
can sit below what Files shows when `ludock.files` was widened or two servers
share storage. Backups leave them out and restores leave them in place, so one
left over, or made by hand, never blocks either. To remove one Ludock no
longer needs, delete it on the host.

A restore's folder below the top of a data folder is the exception: a
restore of whatever holds it, the whole server or one folder, would move it,
so the restore is refused before the server stops and names the folder. Undo
or finish that restore from **Needs attention**, or, if no restore needs it,
copy out what you need and delete it on the host. A backup still runs, but
the previous data kept in that folder isn't in it, and its **Activity** entry
says which folder it left out.

`ludock-set-aside-<id>`, without the leading dot, holds what undoing a
restore found in the place of the previous data: the backup's copy, if it was
already in place, and anything a game or another program wrote there
meanwhile. No undo removes anything from it. It is ordinary data: Files shows
it, backups include it, and you can delete it once you've kept what you need.
A later restore of the whole data replaces it with the rest, and it stays in
the safety backup taken first; the restore's confirmation names those it
finds.

### Activity results

Each piece of work in **Activity** shows one result:

| Result | Means |
| --- | --- |
| Queued | Waiting for other work on the server, or on the backup folder, to finish |
| Running | Under way; work asked to warn players first shows **Checking who is online**, then **Warning players** until the warning is sent and **Giving players 1 minute** once it is |
| Succeeded | Done, including work Ludock finished after it restarted, which says so |
| Already up to date | An update found nothing newer |
| Skipped | Decided not to act, such as a scheduled command for a stopped server |
| Failed | Stopped with the reason shown; Ludock left the server as safe as it could |
| Interrupted | Ludock restarted while it acted and couldn't finish it; the entry says what the server was left as, or to check it where Ludock can't tell |
| Cancelled | Called off while it was queued or warning players, before it changed anything, by the person named |

An automatic restart is listed as by "Ludock, because the game stopped
answering". [Cancelling](GUIDE.md#stopping-and-restarting) a scheduled run
doesn't pause its schedule, and **Show → Everything** also records cancelling
a run that waited for players to leave.

### Warnings that can't go out

If the game's console or Docker doesn't answer when it's time to warn, Ludock
keeps trying for a minute (**Warning players** in **Activity**) and gives
players a full minute from when the warning goes out; if it never goes out, the
work goes ahead and **Activity** says Ludock couldn't warn players. If Ludock
restarts during the minute, it finishes the wait afterwards; if it was down for
more than five minutes past the time players were given, it leaves the server
alone and says so in **Activity**.

### Files: permissions and protected folders

Uploads and files saved in the editor get one exception to keeping what a
file had: where a file's group, others, or ACL would give its owner more than
the owner's own permissions, they are cut to those, unless the owner is root.

A folder holding a restore's hidden `.ludock-restore-*` folder can't be
deleted, renamed, or moved in Files, since that folder can be the only copy of
the server's previous data, and a restore of that folder or the whole server
is refused until it is dealt with: undo or finish the restore it belongs to,
or, if none needs it, copy out what you need and delete it on the host.

### How outages are timed

While Docker's health check is still starting, Ludock waits five times
**Wait before alerting** before reporting a slow start. This extra time
is capped at 30 minutes, and a longer configured wait still applies.
A game that has never answered a status query doesn't trigger an automatic
restart.

**Outage since** is the stop Docker reports even if Ludock wasn't watching
then, but the wait before alerting counts from when Ludock noticed. A
stop through Ludock after a server was reported down doesn't end that outage:
you hear when it's running again. A game still starting, or whose status
check is off or wrong, never counts as not answering. Ludock
remembers that a game answered, so one that hangs while Ludock itself restarts
is still caught; the wait starts again when Ludock is back, unless the alert
was already sent. A server that keeps restarting is one outage, timed from
when Ludock first sees it restarting, even if it was stopped through Ludock
before. A run after it, even one you start, ends it only once the game answers
or the run has stayed up for **Wait before alerting**.

### After an interruption

Work is recorded before it runs. When Ludock starts after a crash or restart,
it removes helpers left behind before anything else runs, then reconciles
anything that was in progress:

- **Stops and restarts:** waits for a stop that was in progress instead of
  sending it again. A restart whose stop Ludock had sent then starts the
  server once, as the restart would have, if it is still the run Ludock
  stopped: one that something outside Ludock started, ran, or replaced
  meanwhile is left as it is. A stop stays stopped.
- **Backups and restarts with a backup first:** starts a server that was
  stopped for a backup, without taking the backup again.
- **Restores and unpacking:** finishes or rolls back an interrupted restore
  from its journal, and removes leftovers from interrupted archive unpacks.
- **Updates:** an update interrupted before its new container ran didn't
  happen, and the server is returned to how it was; one interrupted while its
  new container was being checked is undone and the server left stopped, since
  the new version may have changed the game data. One that had begun removing
  the original is finished: if the server was running, its new container is
  started once if needed and must keep running for 10 seconds, or the server
  is left stopped, an alert is sent, and it is listed in **Needs attention**.
  If Docker doesn't answer for that check, the entry says Ludock couldn't
  confirm the server is running. A new container that is restarting over and
  over, or that ran again since it was checked, is watched the same way, and
  one removed outside Ludock, whether the server was running or stopped, is
  reported with an alert and listed in **Needs attention**.
- **Everything else:** work Ludock can't safely finish is marked interrupted,
  never repeated. Cancelled work stays cancelled, and a warning Ludock resumes
  can still be cancelled. One-time scheduled runs missed by more than 5 minutes
  are recorded as missed, and repeating ones missed by more than 15 minutes
  skip that time.

**Activity** says what happened to each piece of work. Work recovery
finished, such as a restart whose server was started again, a confirmed stop,
a backup that had been recorded, a restore that had committed, a completed
undo, or a finished update, ends as **Succeeded** and isn't listed in **Needs
attention**. Work whose purpose wasn't achieved, such as a backup that made no
backup, a restore that was rolled back, or an update that was undone, ends as
**Interrupted**.

Asked to stop, Ludock gives running work about six seconds to finish, inside
the ten Docker waits before killing it. Work still running then, such as a
backup or a warned restart's minute, is left as a crash would leave it and is
resumed or checked on the next start.

### A restore that stopped partway

A restore stops partway when a step fails, or when something outside Ludock
starts the server or another container that can write to its data. While a
restore or its undo moves data, Ludock checks for such a start about once a
second and stops moving data as soon as it sees one. The restore's
**Activity** entry names the state it left:

| Where it stopped | What it leaves | How it is finished |
| --- | --- | --- |
| Before any data moved (staging, unpacking) | Nothing: the unpacked copy is removed even if the server is running | Nothing to finish |
| After data moved, with the server stopped and nothing else writing to its data | The restore undone; anything in the place of the previous data, such as the backup's copy, in `ludock-set-aside-<id>` | Nothing to finish |
| After data moved, with the server, or another container that can write to its data, started elsewhere | The previous data, or the part of it that had moved, in the root's `.ludock-restore-<id>/old`, not in place; the server left as it is | Undo the restore |
| After the backup's data was in place, cleanup failing | The data it replaced in `.ludock-restore-<id>` | Removed at the next backup, restore, or update |

**Undo the restore**, in **Needs attention** for administrators, puts the
previous data back. Stop any other container that can write to the data
first: the undo refuses while one runs. It warns players when anyone is online
and the game can be messaged, then stops the server, the one case where a data
operation stops a server another manager started. It moves whatever is in the
way into `ludock-set-aside-<id>` beside the data (a name already there gets a
number, such as `world (2)`), puts the previous data back, and starts the
server again if it was running. If no one undoes it, the next backup, restore,
update, or restart with a backup first does before its own work, and so does
Ludock's next start if the server is stopped then; an undo that stopped
partway itself is finished the same way. If `.ludock-restore-<id>` is gone,
there is nothing to put back: the data is left as it is and the entry says so.

Ludock refuses to finish an undo when it can't tell where the previous data
belongs: the server's data folders or game changed where it is defined, such
as in Compose, or another restore's `.ludock-restore-<id>` folder is inside
the data. The undo, backups, restores, updates, and restarts with a backup
first, scheduled ones included, are then refused without stopping the server,
and the server's page and list stop offering them. A server stopped for an
undo that hadn't begun moving data starts again (for a restart with a backup
first, once its backup is taken). Put the definition back as it was, then
choose **Undo the restore**.

On most local Linux filesystems, restoring and undoing never overwrite a file
a game creates at the same moment. On storage that can't rename without
replacing, such as NFS, Ludock checks that each name is free and then moves
data there with a plain rename, so a file created just then can be replaced.
On shared storage this machine can take a while to see a file made from
another one, so a file made there up to some seconds earlier can be replaced
too. Ludock stops the server for these moves and watches for it or another
container starting, but not for a program already running on the host or
elsewhere: stop anything else that writes to the server's data before a
restore or an undo. **Files** renames, moves, and unpacks folders there the
same way, which can replace only an empty folder; it never replaces a file.

### When Docker restarts

If Docker itself restarts while work runs, such as for an upgrade, Ludock's
requests to it wait up to 90 seconds for it to answer again, and the work's
entry in **Activity** says it waited. What happens to the step Docker cut
depends on the step:

- **Waits and carries on:** stops, starts, container checks, and an update's
  steps, each checked again before it is sent. A stop or start whose answer
  was lost counts as done if Docker then shows the server stopped or started.
- **Done again from the start, at most three times:** a backup's copy, whose
  partial archive is removed first, and a restore's unpacking, whose stage
  folders are emptied first. Each starts again only once the helper that was
  writing is gone. Unpacking also starts again when only the connection to
  Docker dropped, such as when a proxy in front of its socket reloads.
- **Rolled back:** a restore cut while it moved data into place. Its journal
  undoes the swap instead of repeating it.
- **Fails:** a scheduled console command, which is sent on time or not at
  all, and work Docker answered with an error of its own.

A Docker that keeps containers running while it restarts (`live-restore`)
and makes its own socket, not systemd's, replaces the socket file Ludock's
container mounted, which then never answers. Ludock notices within seconds
and exits with an error, so the `restart: unless-stopped` in its
`compose.yaml` starts it again on the new socket; open consoles reconnect by
themselves for about two minutes.

Docker coming back with the server started on its own still counts as a
change outside Ludock. After 90 seconds, or when Ludock can't tell what Docker
did, the work stops and says Ludock couldn't reach Docker.
