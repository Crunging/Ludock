# Ludock

Ludock gives you a web panel and a command line for the Docker game servers
you already run with Compose, Portainer or Docker. It finds your games,
shows who’s online, saves before a stop and warns players before a restart.
Your servers stay yours. Ludock never creates servers or edits their
definitions, and removing it leaves them as they were.

![A Minecraft server’s status, players and resource history in Ludock](./docs/screenshots/overview.png)

## Quick start

You need Docker Engine 25 or later with Compose, on Linux (AMD64 or ARM64).

1. On the host that runs your game servers, save
   [`compose.yaml`](./compose.yaml) and start Ludock:

   ```bash
   docker compose up -d
   ```

2. Within 10 minutes, open `http://<your-host>:3000` and create your account.
   Took longer? The page then asks for the setup code from
   `docker compose logs ludock`, or restart Ludock for another 10 minutes.

3. Follow the short **Finish setting up** list on the first page. It helps you
   set up alerts, and turns on nightly backups and automatic restarts in a click
   each.

![Game servers and the Finish setting up checklist](./docs/screenshots/setup.png)

Servers on [supported game images](./docs/REFERENCE.md#supported-games) appear
by themselves; several were [checked on real servers](./docs/REFERENCE.md#checked-on-real-servers). For any other container, choose **Missing a server?** under the
server list.

The [command line](./docs/GUIDE.md#use-the-command-line) is included in the
same image. Sign in with your Ludock account and list your servers.

```sh
docker compose exec ludock ludock login alex
docker compose exec ludock ludock servers
```

## What it does

- **Start, stop, and restart**, saving the world and warning players first on
  games that can. Servers can also stop automatically when they stay empty.
- **Consoles and logs** in the browser, and a list of who is online, with kick,
  ban, and the Minecraft allowlist.
- **Files:** upload, edit, unpack, and download a server's data.
- **Backups** as plain tar archives, on a schedule, with weeks to months kept
  and an optional second copy on another disk. Restore a whole backup or one
  file.
- **Schedules** for starts, stops, restarts, image updates, backups, and console
  commands. Where the game allows, stops, restarts, and backups wait for
  players to leave and warn anyone still online. Updates do the same when
  there’s a newer image.
- **Alerts** to Discord, ntfy, Gotify, Telegram, email, or a webhook when a
  server goes down, its game stops answering, a backup fails, or a disk fills
  up, and, if you like, when players join or leave. Plus automatic restarts
  when a game hangs. If alerts stop getting through, Ludock says so.
- **Image updates**, with a backup first and the previous version put back if
  the new one fails to start. Ludock updates itself the same way, from
  **Settings**.
- **Sharing** by invite link. Let friends see a server, start it when it's
  stopped, or run it. You can also let them change files and make backups.
  Restoring and updates stay with administrators.

<details>
<summary>More screenshots</summary>

**Servers**

![Minecraft, Factorio and Valheim in the server list](./docs/screenshots/servers.png)

**Backups**

![A server's backups, one kept for good](./docs/screenshots/backups.png)

**Files**

![The file browser showing a Minecraft server's folders](./docs/screenshots/files.png)

**Sharing**

![Choosing what a friend can do on a server](./docs/screenshots/sharing.png)

</details>

## Security

Access to the Docker socket is control of the whole host, even mounted
read-only. Run Ludock on a trusted network, and use an HTTPS reverse proxy to
reach it from elsewhere. See [SECURITY.md](./SECURITY.md).

## Documentation

- [Guide](./docs/GUIDE.md): everyday tasks, and how backups, schedules,
  consoles, and monitoring behave.
- [Reference](./docs/REFERENCE.md): supported games, labels, limits, remote
  access, environment variables, and restoring Ludock itself.
- [Development](./docs/DEVELOPMENT.md): building, testing, and releasing.

Licensed under the [MIT License](./LICENSE).
