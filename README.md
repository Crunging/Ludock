# Ludock

Manage the Docker game servers you already run, from a web panel or the
command line. See who’s playing, give friends a start button and back up
worlds before a restart. Keep using Compose, Portainer or Docker to define
your servers. Ludock finds them and leaves their definitions alone.

[Quick start](#quick-start) · [Supported games](docs/REFERENCE.md#supported-games) ·
[Owner guide](docs/GUIDE.md) · [CLI](#command-line) · [More screenshots](#more-screenshots)

![A Minecraft server’s status, players and resource history in Ludock](docs/screenshots/overview.png)

## Quick start

Use a Linux host (AMD64 or ARM64) with Docker Engine 25 or later and Compose.

**Start on a trusted network.** Ludock controls the host through the Docker
socket. Anyone who can reach a fresh install can claim the first account
for 10 minutes. For remote access, follow the [security steps](#security)
before starting.

1. Save [compose.yaml](compose.yaml) in its own folder on the host running
   your games. In that folder, run

   ```sh
   docker compose up -d
   ```

2. Open `http://<your-host>:3000` and create your administrator account.
   After 10 minutes, get the setup code with `docker compose logs ludock`.
3. Look for your games on **Servers**. If one is missing, choose
   **Missing a server?** below the list.

Ludock monitors games automatically. Use **Finish setting up** to choose
alerts, nightly backups and automatic restarts.

![Game servers and the Finish setting up checklist](docs/screenshots/setup.png)

## What it does

- [Share a server](docs/GUIDE.md#share-a-server-with-a-friend) by invite
  link. Choose what each friend can see or change.
- [Manage players](docs/GUIDE.md#manage-players), read logs, send console
  commands and [edit files](docs/GUIDE.md#files) from your browser.
- [Schedule work](docs/GUIDE.md#schedule-restarts-and-other-actions) for
  quiet hours. On supported games, wait for players to leave or warn them first.
- [Back up worlds](docs/GUIDE.md#back-up-once-or-every-night) as plain
  tar archives. Keep a second copy on another disk and restore a game or one file.
- [Get alerts](docs/GUIDE.md#get-alerts) when a game hangs, a disk fills
  up or a backup fails. You can also [stop empty servers](docs/GUIDE.md#stop-an-empty-server).
- [Update server images](docs/GUIDE.md#update-a-server) with a safety
  backup. If startup fails, Ludock puts the old container back, stopped.

## Command line

Use your Ludock account in the same Compose folder. Replace `crunging` with
your username.

```sh
docker compose exec ludock ludock login crunging
docker compose exec ludock ludock servers
```

[Run the client locally or remotely](docs/GUIDE.md#use-the-command-line)
and follow the same jobs in **Activity**.

## Security

The Docker socket gives Ludock control of the host, even when mounted
read-only. For remote access, restrict port 3000, [set up an HTTPS
proxy](docs/REFERENCE.md#remote-access) and [require a setup
code](docs/REFERENCE.md#deployment). See the [security policy](SECURITY.md)
for sharing, backups and private reports.

## More screenshots

<details>
<summary>Servers, backups, files and sharing</summary>

![Minecraft, Factorio and Valheim in the server list](docs/screenshots/servers.png)

![A server’s backups, one kept for good](docs/screenshots/backups.png)

![The file browser showing a Minecraft server’s folders](docs/screenshots/files.png)

![Choosing what a friend can do on a server](docs/screenshots/sharing.png)

</details>

## Documentation

[Guide](docs/GUIDE.md) · [Reference](docs/REFERENCE.md) ·
[Tested games](docs/REFERENCE.md#checked-on-real-servers) ·
[Development](docs/DEVELOPMENT.md) ·
[MIT license](LICENSE)
