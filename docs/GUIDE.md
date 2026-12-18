# Guide

Installing is in the [README](../README.md#quick-start); labels, limits, and
rare setups are in the [reference](REFERENCE.md).

Ludock has five pages: **Servers**, **Activity**, **Users**, **Settings**, and
**Account**, where you change your password and two-factor sign-in. Members see
only Servers, Activity, and Account.

On a phone, add Ludock to your home screen from the browser's menu to open it
like an app. Chrome installs it as an app only over HTTPS and adds a plain
shortcut otherwise.

## Everyday tasks

### Use the command line

The panel and terminal use the same accounts, permissions and jobs. You can
start a backup in one and follow it in the other under **Activity**.

In the folder with `compose.yaml`, run `docker compose exec ludock ludock --help`.
The first `ludock` names the service and the second runs the command inside it.
To run the client on your own Linux machine instead, copy the binary from a
container of the same architecture.

```sh
docker compose cp ludock:/usr/local/bin/ludock ./ludock
./ludock login alex
./ludock servers
```

Replace `alex` with your username. For a remote panel, set `LUDOCK_URL` to its
HTTPS address before signing in. If you’re setting up the first account, use
`./ludock setup alex`. A friend with an invite can use `./ludock join` and paste
the link at the prompt.

Use a name from the list or a server ID. Put names with spaces in quotes.
On a server’s **Overview**, open **Details** to copy a command with its ID.
You can also open **Command line** in a confirmation to copy the action
with your choices before you run it.

For example, to see who is playing and take a backup of a game called Oakheart,
run the following commands. A backup briefly stops a running game.

```sh
./ludock players list Oakheart
./ludock backups create Oakheart --warn --wait
./ludock backups list Oakheart
```

`--warn` gives players a minute’s notice on supported games. `--wait` follows
the job to completion. Closing the terminal leaves accepted work running.
Use `./ludock activity` to find the job again. For more commands, try
`./ludock backups --help` or see the [command reference](REFERENCE.md#command-line).

### Finish setting up

After the first administrator is created, the server list shows a **Finish
setting up** list with only what's still undone. Each item does its job in one
click, and goes away once done.

- **Get alerts** opens the notification settings. It goes away once a
  destination is on for server problems or failed work. Settings shows who
  receives each kind of alert. If every alert sent to that destination has
  failed, it stays, says why, and links straight to its settings.
- **Back up your servers** offers **Back up every night** once storage is on.
  Review the proposed times and player warnings, then uncheck any games
  you want to leave out. Backups run between 04:00 and 06:00 in your
  browser's time zone. When there's room, Ludock avoids times used by
  other actions on the same server and repeating backups on any server,
  even across time zones. It skips servers with a repeating
  backup or a repeating restart that backs up first, even if paused.
  If one server's backups are suspended and no others need a schedule,
  choose **Review schedule**. Otherwise, select each server named under
  suspended backups to open its schedules. If a server can't be backed up,
  choose its name to see why. Once everything else is scheduled, **Review
  backup issues** lists only servers with folder problems you can fix.
- **Restart servers that stop answering** offers **Restart automatically** for
  servers whose game Ludock can check. Uncheck any to leave them alone (see
  [Restart a game that hangs](#restart-a-game-that-hangs)).
- **Check the address players use** appears when the address players are shown
  only works on your own network. It opens **Server address**.
- **Add the servers Ludock didn't find** appears when a container it doesn't
  manage looks like a game.
- **Protect your sign-in** sets up two-factor sign-in. It's optional.

An item comes back if it becomes true again, such as a new server without
backups. **Dismiss** hides it for every administrator, except **Protect your
sign-in**, which you dismiss just for yourself. To bring suggestions back,
choose **Settings → Advanced → Restore setup suggestions**.

### Add a server Ludock didn't find

Servers on [supported game images](REFERENCE.md#supported-games) appear by
themselves. For any other container, such as an ich777, LinuxGSM, or custom
image:

1. On **Servers**, open **Missing a server?** below the list.
   If you changed anything in Docker while the list was open, choose
   **Refresh containers**.
2. Pick the game if Ludock didn't guess it, and choose **Add**. If the
   container's `ludock.game` label already sets the game, just choose **Add**.

Nothing changes in Docker or in the container's Compose file. A new server is
visible only to administrators until you share it.

To take a server out, open it and choose **Remove from Ludock** at the bottom of
its **Overview**. The container keeps running. Before you add it back,
**Missing a server?** shows its saved name, how many backups and schedules
Ludock kept, and how many people can regain access. If the game or data
folders changed, sharing waits for your confirmation.

If a server goes missing after you change its image, open its page. When
Docker still lists a matching container with an image Ludock doesn't recognize,
choose **Review containers**. Possible matches appear first with the names
you know from Ludock. Check the container and game, then choose **Add**.

A server missing in Docker can be removed only once its backups are deleted
or moved to the server it became. To remove a server labeled
`ludock.enable: "true"`, set the label to `"false"` where the container is
defined and recreate it.

To change the name everyone sees, open the server's **Overview** and choose
**Details → Edit name in Ludock**. Leave the name blank to go back to the one
Ludock found. The container keeps its name and the game keeps running.

Renaming a container or its Compose service in Docker makes it a new server,
and the old one shows as missing. Open the missing server and choose **Move to**
if Ludock suggests the right server. If you see **Running under another name?**,
pick the new server from the list. If either server changes in Docker before
you confirm, Ludock asks you to reload and check your choice.

The move brings the old server's backups, schedules, and sharing along. Its
saved name, join address and note for players also move unless the new server
already has its own.

Ludock never offers itself, its helpers, or Compose one-off containers.

#### Servers that can control the host

A container that could control the host is never added by itself or from the
panel, even on a supported game image: a privileged one, or one given a Docker
or other container engine socket, the host's root, or its system folders
([the exact rule](REFERENCE.md#which-containers-ludock-manages)). Whoever uses
its console or files could take over the machine. If it looks like a game,
**Missing a server?** lists it under **Not added because they can control the
host**. If it really is a game server, remove the access it doesn't need, or
add the label `ludock.enable: "true"` where it is defined and recreate it. Its
**Sharing** tab then warns that sharing it can hand over the host, so share it
only as **Can see it**, or with people you would trust with the host. If a
server later gains that access (for example, if it is recreated as privileged),
Ludock stops managing it; its sharing, schedules, and backups come back if you
remove that access and recreate it.

### Share a server with a friend

1. Open the server and choose **Sharing**.
2. Under **Share with someone**, enter a username for a new friend under **Their
   username**. If you already have members, pick **Someone new…** under
   **Person** first, or pick an existing member.
3. Choose their **Access** and choose **Share**.

For someone new, Ludock makes the account and shows a one-time invite link.
Send it to them privately: they open it, choose a password, and land on the
servers shared with them. The link works once and expires after 24 hours. It
uses the address you opened Ludock at; when that only works on your computer
or your home network, such as `127.0.0.1`, Ludock says so beside the link, so
open Ludock at an address your friend can reach and make a new one.

Check **Overview → Connect** to see the address your friend can copy.
If they use a different address, choose **Edit join address** and enter
exactly what they type, including the port if they use one. If there's
no address, choose **Why no address?** to enter one. Leave the field
blank to go back to the container label or automatic detection.

Choose **Add a note for players** to leave a join password or mod pack
link beside the address. Everyone you share the server with can read it.

| Access | What they can do |
| --- | --- |
| Can see it | See whether it's running, who is online, and the address to join |
| Can start it | See the server and start it when it's stopped |
| Can run it | Start, stop, and restart the server, use its game console, and read its logs |
| Full access | Also read and change its files, create backups, and make their own schedules |

**Custom** picks exactly which of those actions someone has. Restoring,
downloading, and deleting backups, updates, the Shell, monitoring settings, and
adding or removing servers stay with administrators.

Changes apply to pages and consoles your friend already has open. Ludock
saves their access even if they can't use the server yet. It needs to find
exactly one matching container, and if sharing is paused, an administrator
must confirm the change to the game or data folders.

On **Users**, a note beside the access level tells you when sharing is
paused or the server is unavailable. Choose the server's name to review
sharing.

On **Sharing**, pick a new level and choose **Save**, or choose **Stop sharing**.
If Docker replaces the container or someone changes the person's access
while you're editing, Ludock asks you to review the server and its current
access list before sharing or saving again. **Stop sharing** works even
when Ludock can't reach Docker. If Ludock can't check whether a server can
control the host, the form suggests **Can see it** for new shares.

### Get alerts

1. Open **Settings** and scroll to **Notifications**.
2. Open a destination (Discord, ntfy, Gotify, Telegram, Email, or Webhook)
   and fill in its fields. A new destination is on once saved; untick
   **Send alerts to …** to keep it off.
3. Choose its **Save** button, then **Send test notification**. The result
   shows beside the button: **Delivered**, or why it didn't arrive and what
   to check.

Every server is monitored from the moment Ludock finds it, so alerts start as
soon as a destination is on. Each destination's **Alert types** choose what it
gets. **Newer images available** and **Players joining and leaving** are off
by default. Saved tokens, topics, passwords, and webhook URLs are never shown
again; leave a field blank to keep it. What triggers each alert is in
[Monitoring](#monitoring).

If alerts stop arriving, the destination reads **Failing** and says why, and
**Needs attention** on the server list links to it
([details](#notifications)).

### Back up a server, or every night

To back up now, open the server's **Backups** tab and choose **Create backup**.
The server stops while it copies, then goes back to how it was.

To back up on a schedule, use **Back up every night** in
[Finish setting up](#finish-setting-up), or add one on the server's
**Schedules** tab: choose **Backup** as the action, or keep **Restart** with
**Back up first** ticked.

Open **Settings → Backups → Backup coverage** to check all your servers.
Choose a server to see its backups, or its next run to change the schedule.
The first count checks for each server’s latest completed archive by file
name and size. If Ludock finds only the second copy, it counts the backup
and says so beside the server. Restore checks the contents. The second
count includes active repeating backups and restarts that back up first.
A paused or suspended schedule doesn’t count.

Administrators can choose **Check backup** from a backup's menu to verify
the contents and checksum without stopping the game or restoring files.
If the original is missing or damaged and a second copy is available,
Ludock checks that copy. When it passes, the backup's menu offers
**Browse second copy** to find a file or **Download second copy** for the
whole archive. After repairing the original, choose **Check backup**
to switch back to it.
Each backup shows the time and result of its last finished check for as
long as **Activity** keeps that check. **Backup coverage** also shows the
result for each server's latest backup and counts failed checks.
Select the result to open the details.

Backups need nothing set up: the example `compose.yaml` mounts a
`ludock-backups` volume at `/backups`, and Ludock turns storage on there by
itself. **Settings → Backups** shows where backups go and how much space they
use. Ludock keeps each server's recent backups and removes older ones by
itself; [Backups](#backups) says which it keeps. To keep one for good, choose
**Keep…** from its menu. When the latest backup failed or was interrupted, the **Backups**
tab says so, with a link to what happened, until the next one succeeds.

A server whose data isn't in a writable volume or bind mount can't be backed
up; its **Backups** tab says so. Give its data a volume where you define the
server and recreate it, and Ludock finds the folder by itself.

Each backup is a plain tar archive of the server's data folders, so it can be
restored without Ludock. To keep backups on another disk, or a second copy
elsewhere, see [Backup storage](REFERENCE.md#backup-storage).

### Restore a backup, or one file

Restoring needs an administrator.

- **A whole backup:** on **Backups**, choose **Restore…** on a backup, type the
  server's name, and choose **Restore game data**. Ludock checks the archive,
  stops the server, takes a safety backup of the current data, swaps the
  backup in, and returns the server to how it was.
- **One file or folder:** choose **Browse files** from a backup's menu, find
  the item, and choose **Restore…** from its menu. Leave **Back up first**
  ticked to keep a backup of the current data, then confirm. Ludock replaces
  only that item, and puts the current copy back if anything fails.

Before stopping the server, Ludock checks the whole archive, even for a single
file. If the original is missing or damaged, Ludock checks the second copy
and uses it if it passes. **Activity** tells you when that happens. The
original stays as it was.

**Browse files** also downloads single files from a backup without changing
anything. To find a file or folder, enter part of its name and choose **Search**.
Ludock checks the whole folder, including entries beyond the first 500.
If Ludock finds damage while opening a folder and has a second
copy on record, choose **Try the second copy** to open the same folder there.

A backup restores onto the same game with the same data folders inside the
server, such as `/data`. If you moved that data to another volume or host
folder, or rebuilt the host, older backups say **Taken when the server's data
lived somewhere else**. They restore the same way, and the confirmation says
the data goes where the server keeps it now. A backup of another game, or of
folders the server no longer has, says why it can't be restored; it can still
be browsed and downloaded, or
[restored by hand](REFERENCE.md#restore-a-backup-without-ludock).

### Update a server

Many game images download the latest game when they start, so **Restart**
updates the game; the server's **Update** tab says so under **Game updates**.
To back up first, tick **Back up first** in the Restart dialog.

An administrator can also choose **Update** on the **Schedules** tab to check
for a newer image on chosen days.

To move to a newer image now:

1. Open the server's **Update** tab. It says when a newer image is available;
   **Check now** asks the registry right away.
2. Leave **Back up first** ticked and choose **Update server** (**Update
   image** for a game Ludock doesn't know). To skip the backup, untick it and
   type the server's name.

If Docker replaces the container while the form is open, Ludock asks you to
choose **Review update** and check the new container's image before continuing.

Ludock pulls the image and replaces the container with one that keeps the same
settings, ports, networks, and volumes. If the new one fails to start cleanly,
Ludock puts the old one back and leaves it stopped, since the new version may
already have changed the data. Updates need an administrator; details and
limits are in [Updates](REFERENCE.md#updates).

### Update Ludock

When **Settings** offers an update, choose **Update Ludock** and confirm.
Your games keep running and the page comes back by itself, usually within
a few minutes.

If the new version fails its startup check, Ludock puts the old one back
and says why in **Settings**. If Ludock can't update itself, **Settings**
says what to run instead.
[Update Ludock](REFERENCE.md#update-ludock) has the details.

### Restart a game that hangs

A game can freeze while its container keeps running. For servers with a
[status check](REFERENCE.md#supported-games), or an image health check that
stands in for one, Ludock can restart it:

- Use **Restart automatically** in [Finish setting up](#finish-setting-up), or
- tick **Restart it if the game stops answering** under **Monitoring** on the
  server's **Overview**.

When the game stops answering for the **Wait before alerting** time (two
minutes by default), Ludock restarts it the way **Restart** does and sends an
alert. It leaves alone a server that is stopped, still starting, hasn't
answered since it last started, or is paused for maintenance. If the game
still doesn't answer after the restart (within five times **Wait before
alerting**, at most 30 minutes), or after 3 restarts in 6 hours, Ludock alerts
you and stops trying to restart it for that outage. **Activity** lists each of
these restarts as by "Ludock, because the game stopped answering". A server
whose container exits is left to the restart policy set in the tool that runs
it, such as Compose.

### Stop an empty server

To free memory, tick **Stop it when nobody is online** under **Monitoring** on
the server's **Overview**, and choose how long it must stay empty: 5 to 1440
minutes, 30 by default. Ludock saves first where the game can, just like
**Stop**. The option shows for servers whose
[status check](REFERENCE.md#supported-games) counts players.

Once Ludock sees the server is empty, **Monitoring** shows the earliest
time it could stop. A player joining resets the wait. Ludock checks again
for players before stopping.

Give friends **Can start it** under **Sharing** so they can bring the
server back when they want to play.

### Manage players

Who is online shows on the server list and in the **Players** section of the
server's **Overview** for [games Ludock can read](REFERENCE.md#supported-games).

- **Kick or ban:** with permission to use the console, click a player's name
  under **Players** and choose **Kick** or **Ban…**.
- **Allowlist and bans (Minecraft):** under **Players**, add or remove
  allowed players by name and lift bans. Whether the allowlist is on is the
  server's own `white-list` setting, which Ludock shows but never changes.

Each action is one console command, recorded in **Activity**.

### Schedule restarts and other actions

On the server's **Schedules** tab, a new schedule starts as a daily restart at
08:00 in your time zone, backing up first when it can. Pick the action (Start,
Stop, Restart, Update, Backup, or Send command), the days or a single date, and
choose **Add schedule**.

A restart, stop, backup, or update is considerate by default where the game
allows: it waits up to 30 minutes for everyone to leave, then goes ahead,
warning anyone still on in the game 5 and 1 minutes before. The form says in one line what
players will experience. To change it, open **More options**:

- **Wait until no one is online** sets how long to wait, and whether to skip
  the run or go ahead if players are still on.
- **Warn players in the game** sets when the warnings go out.

Only administrators can schedule an **Update**. If the image is already up to
date, nobody is warned and the server keeps running as it was. With a newer
image, the schedule follows your player options, backs up first if selected,
and updates the server. A stopped server stays stopped.

Everyone who can set up schedules on a server sees all of its schedules and
who set each up, so nobody adds a second nightly backup by accident. Only the
owner or an administrator can change one.

**Pause** a schedule in the list to stop it without deleting it. While a run
waits for players to leave, the schedule, the server's overview, and its
**Activity** tab show **Cancel this run**: that run ends without acting, the
schedule's last result says who cancelled it, and the next run happens as
planned. A run that is queued or warning players
[can be cancelled](#stopping-and-restarting) like any other work. A cancelled
run doesn't count as a failure or send an alert.

Once players have been warned, a run that won't happen as announced is called
off in the game, once: they hear "Server restart cancelled." (or the like)
when you cancel the run, pause or delete its schedule, or change its time or
action, and when it is skipped or its owner loses access. An edit that leaves
the warned run as it was says nothing.

## How things work

### Servers and their state

A name saved in Ludock takes precedence over the `ludock.name` label.
Without either, Ludock uses the Compose service name, such as `minecraft`,
or the container name outside Compose. When two servers would be called
the same, Ludock adds the project to the service name, `minecraft (survival)`,
for as long as the other one is there. Alerts and **Activity** can show it
both ways.

If two servers still share a name, administrators also see their container
names when Docker is available. Look for them on the server list and in
**Finish setting up**, **Backup coverage**, **Users**, and the **Activity**
filter. They also appear when you choose where to move a missing server.

States follow Docker. A server waiting for its first health check to pass
shows **Starting**. If it's still starting when its alert is due, the server
list and **Overview** show **Slow start**. The **Monitoring** section links
to the server logs if you have access. A failing health check shows
**Unhealthy**. A stopped server shows **Crashed**
after an error exit, **Out of memory** when the kernel killed it, and
**Force-stopped** when Docker killed it for not shutting down in time, so
recent progress may be lost. A server that stopped without anyone stopping it
shows **Down** once its alert is due. If a running game stops responding
long enough for an alert, the server list and **Overview** show **Not
answering**. The server is still running, so you can check its logs or
restart it.

A server shows **Keeps restarting** when its game exits soon after starting,
such as after a bad mod or setting, and Docker's restart policy starts it
again and again. It reads that way through the moments the game runs between
restarts, until the game answers or it stays up for **Wait before alerting**.
**Stop** ends that; then read its **Logs**, fix the file in
**Files**, or restore a backup, and start it. A backup or restore works on it
too: it stops the server, does the work, and starts it again, which brings it
up if the work fixed the cause and leaves it restarting if not. An update must
start cleanly, so one that doesn't fix the cause is undone and the server left
stopped.

A server's **Overview** starts with whether it's up, whether the game answers,
the address to give friends, its last backup, and what's scheduled next. Then
come **Players**, **Resources** with their history, and **Monitoring**.
**Details** holds what few people need: the health check, that 100% CPU is one
core, and (for administrators) the ports, container, and image.

By default, Ludock uses the host from **Settings → Server address** (or the
one in your browser until you set it) and the port the container publishes
for the game. Saving or clearing that host updates open server lists and
**Overview** pages. Servers with their own address keep it.
For Minecraft Java, Counter-Strike 2, and Enshrouded, Ludock
also checks for a custom game port in the container's environment.
For port forwarding, a tunnel, or a Minecraft SRV record, set the address
under **Overview → Connect**. This only changes what Ludock shows.

You can keep changing servers with your own tools. A new password, port,
label, or environment variable is picked up, and history, sharing, and
schedules stay. Only a change to the server's game or data folders asks
anything: the server shows **This server changed in Docker**, and the people
it's shared with can't use it, and their schedules wait, until an
administrator chooses **Confirm and restore access**. Administrators keep using
it meanwhile. A server started with `--rm` can be watched but
[never stopped](REFERENCE.md#servers-started-with---rm).

### Stopping and restarting

When the game's console has a **Save world** shortcut, Ludock sends it and
waits five seconds before stopping, including for a backup, restore, or
update. Docker then gives the game 120 seconds to shut down (more for slow
savers such as ARK, Palworld, Valheim, 7 Days to Die, and Don't Starve
Together), or the container's own `stop_grace_period` if it is longer. Terraria's images never pass Docker's stop signal on to the game,
so Ludock also types its `exit` command, which saves and quits.

The Stop and Restart dialogs say how many players are online when Ludock
knows, such as "2 players are online and will be disconnected.", including
for games it can count but not message. **Create backup**, a restore, and the
**Update** tab say that connected players will be disconnected. When the
server is running and the game can message its players, all five offer
**Warn players and wait 1 minute**, ticked by default. If the game stops
while you have the restore or update form open, the option disappears.
When the game starts again, your choice comes back.

If Docker replaces the container while a Stop or Restart dialog is open,
Ludock leaves the new container alone. Check the server and confirm again.
If the server starts after you open a backup, restore or update confirmation
that didn't mention disconnecting players, Ludock asks you to confirm again
before it goes ahead.

Ludock checks who is online when the work starts. For an update, it checks
after downloading the new image. For a restore, it checks after verifying
the backup. If anyone is online or Ludock can't tell, it warns players in
the game and waits a minute. You can follow the wait in **Activity**.
If nobody is on, it goes ahead at once, and **Activity** says
nobody was online. A server that keeps restarting has no game to warn or ask
to save, so its work goes ahead at once and **Activity** says so.

If the game's console or Docker doesn't answer when it's time to warn, the
work still goes ahead, and **Activity** says what players were told; see
[warnings that can't go out](REFERENCE.md#warnings-that-cant-go-out).

Until the minute is up, the server's page, its row on the server list, and its
rows in **Activity** show **Cancel restart** (or stop, backup, restore, or
update) to anyone who may start it. Cancelling leaves the server as it was.
If Ludock already warned players, it tries to tell them it's off in the game.
Otherwise it stays quiet. You can also cancel work queued on the same server.
Once Ludock starts saving, stopping or replacing the server, it finishes
the work. An update downloads the new image before it warns players, so you
can still cancel it during that minute. If you cancel just as the wait
ends, the page says which happened first.

**Back up first** in the Restart dialog checks the backup folder, stops
the server, backs it up, and starts it once, unless something outside Ludock
stopped it first, which leaves it stopped after the backup. If the backup
fails, the server stays stopped and Ludock sends an alert, since starting may
update the game with no backup to go back to. If Ludock itself restarts during
the backup, the server is started again when Ludock is back, without the
backup, and **Activity** says so. A restart without a backup that Ludock's own
restart cut short after the server stopped is finished the same way.

Every start, stop, restart, backup, restore, and update is listed in
**Activity**, with who started it. If Docker itself restarts for a few seconds
while work runs, such as for an upgrade, the work waits for it and carries on.
What happens to work when Ludock or Docker restarts is in the
[reference](REFERENCE.md#after-an-interruption).

### Consoles

**Console** on a server opens up to three views. For a game without a console
the button says **Logs**.

- **Logs**: what the server prints.
- **Console**: the game's own console, with shortcut buttons for common
  commands. Up and Down repeat commands from this visit.
- **Shell**: commands run inside the container, for administrators. Each gets
  60 seconds, and the image needs `/bin/sh` and `timeout`.

Paste one command at a time in Console, Shell and Schedules. If you paste
several lines, Ludock keeps your draft. Edit it or paste one line to continue.

While you're connected, the badge beside the server name updates when the
game starts or stops, even if you pause the logs.

Network consoles (RCON, WebRCON, Telnet) need the console turned on in the
game. Ludock finds its password in the variables images usually use, such as
`RCON_PASSWORD`, `ADMIN_PASSWORD`, or `TELNET_PASSWORD`, and for Minecraft and
Factorio also the one the image generates. If yours uses another name, set
[`ludock.console.password-env`](REFERENCE.md#labels). Terraria, Bedrock, and
Vintage Story read commands from the server's input, which needs
`stdin_open: true` on the container (and `StdinOnce` off, outside Compose) and
an image that passes input to the game; their replies appear only in
**Logs**, which is also where Ludock reads who's online, so the list command
it sends shows there each time. Ludock reaches consoles from inside the container's
network, so the console port needn't be published.

### Files

**Files** opens the server's data folders: the writable volumes and bind mounts
Ludock considers safe, except where an image keeps the server it downloads,
such as Valheim's `/opt/valheim`. It shows container paths, never host paths.
Choose **Refresh** to pick up changes to the folder or to your editing access.
Large folders open with up to 500 entries. Once you show more, refreshing
or sorting keeps the list expanded. **Filter filenames** searches the whole folder.
If Docker replaces a server while you have Files open, reload the page and
check the folder before making changes. Copy any unsaved text first.

- Upload by dropping files or folders on the page, or with **Choose files**
  or **Choose folder**, as many at once as you like, such as a whole mods
  folder; its files keep the folders they are in. Ludock never replaces a file
  without asking, since a replaced file can't be brought back: it asks once
  when names you chose are already in the folder, and once more for any it
  finds only while uploading, such as files inside a folder. Each file replaces
  the destination only once it is complete, and one that can't be uploaded
  is listed while the rest still go. Cancelling stops what hasn't been sent
  but doesn't undo what has.
- Choose a text file to preview it, and **Edit** to change it. If the file
  changed since you opened it, the save is refused and your text stays.
- **Unpack** extracts a zip, tar, or tar.gz (including `.mcworld`, `.mcpack`,
  and `.mrpack`) into a new folder beside it. It never replaces anything.
- **Select** picks several entries to download as one tar, move, or delete.
  When you sort or filter the list, only the entries still shown stay selected.
  Uncheck symbolic links to download or move the other entries. Deleting a
  symbolic link leaves its target alone.
  If a file becomes a folder while **Delete** is open, Ludock asks you to
  refresh the list and choose again.
- New files and folders, uploaded or unpacked, belong to the folder's owner
  and get the permissions a new file there would get, including what the
  folder's default ACL gives. In a folder its group can write to, the group
  can write to them too. A replaced file keeps its owner, permissions,
  and ACL, with [one exception](REFERENCE.md#files-permissions-and-protected-folders)
  for uploads and edits.
- A folder mounted separately inside another, such as a mods folder, can't
  be deleted, renamed, or moved with what holds it; change what's inside it.
  The same goes for a folder that holds a restore's hidden folder
  ([why](REFERENCE.md#files-permissions-and-protected-folders)).

Stop a game before replacing a world or configuration it has open. Many
images write some settings from their environment variables each time they
start, such as `MOTD` into Minecraft's `server.properties` on
`itzg/minecraft-server`, so an edit to one of those is undone at the next
start; change it where you define the server instead. Ludock never follows
symbolic links, and blocks system and sensitive paths and Docker sockets.
Volume subpaths and `--volumes-from` are in
[Unusual setups](REFERENCE.md#shared-and-nested-mounts). To limit access to
some folders, set [`ludock.files`](REFERENCE.md#labels). Ludock's own working
folders, named `.ludock-…`,
[stay out of Files](REFERENCE.md#ludocks-folders-in-server-data). Size and
time limits are in the [reference](REFERENCE.md#limits).

### Backups

- **Downtime:** a backup stops the server for the whole copy, then returns it
  to its previous state. Live backups aren't supported.
- **Readiness:** the **Backups** tab checks the destination, free space, the
  data folders, and whether another container writes the same data, without
  stopping anything, and says what's wrong only when something is. Every
  backup, restart or update with a backup first, and restore checks again
  before it warns players or stops the server, so one that can't work leaves
  the server running.
- **Space:** Ludock keeps 5 GiB free on the backup disk by default. Before a
  backup stops the server, if it might not fit, and after it, if the next one
  might not, Ludock removes the server's safety backups first, then its
  oldest other backups, never its newest backup, the 3 newest of your own
  that can be restored, or kept ones. A backup that still runs out of room
  fails and says why. [How space is counted](REFERENCE.md#how-backup-space-is-counted)
  has the details.
- **Cancelled backups:** a forced stop, a start from another tool, a replaced
  container, or another running container writing the same data cancels the
  copy.
- **Contents:** the data folders' ordinary files and folders, with their
  permissions (folders keep setgid and sticky; setuid and files' setgid are
  never restored), ACLs, owners, and modification times. Symbolic links are saved
  and restored as links, without following their targets. Hard links and
  special files are refused, and so is a data folder with another mount inside it; the
  **Backups** tab says which.
  [Shared and nested mounts](REFERENCE.md#shared-and-nested-mounts) has the
  exact rule.
- **Which are kept:** each server keeps the 3 newest backups plus the last of
  each of the 7 most recent days, 4 weeks, and 6 months that have one, and any
  you chose to keep; Ludock removes the rest after each new backup. Only
  backups that can be restored count: one whose archive is gone from the
  backup folder or isn't the size it was saved at, with no second copy, stays
  listed as missing or damaged and takes no place. While Ludock can't reach a
  backup's folder, it removes none of the backups there.
- **Safety backups** taken before a restore or update are labeled in the
  list and counted apart: Ludock keeps the 3 newest of them, they never take
  the place of your own backups, and they are the first to go when space runs
  short.
- **Records:** Ludock lists only archives it made, from records in
  [its own data](REFERENCE.md#ludocks-own-data); other archives can't be
  imported, and Ludock never changes or removes them.
- **Who:** members with **Full access** can create backups. Browsing,
  downloading, restoring, keeping, and deleting are for administrators, since
  archives can hold configuration secrets.

If a restore fails, check **Activity**: its entry says what the data was left
as. Usually the restore was undone and the data is as it was. Anything Ludock
found in its place, such as the backup's copy, is kept in the folder the entry
names; delete it once you don't need it. If something
outside Ludock started the server partway, the restore stops and leaves it
running; when the previous data was already moved out, **Needs attention**
offers administrators **Undo the restore**, which keeps anything the game wrote
meanwhile. Undo it before you change the server's data folders or game where it's
defined: until they are back as they were, Ludock can't undo it and refuses
backups, restores, and updates. [A restore that stopped partway](REFERENCE.md#a-restore-that-stopped-partway)
has every case.

### Schedules

- A schedule runs with its owner's current access. Members with **Full
  access** see every schedule on the server and manage their own;
  administrators manage all of them. Someone else's schedule says who can
  change it in place of its buttons.
- If Ludock can't run a schedule on time, such as while it's restarting, a
  repeating schedule still runs within 15 minutes and otherwise skips that
  time; a one-time schedule runs within five minutes and otherwise is recorded
  as missed. A daylight-saving hour that doesn't exist is skipped, and a
  repeated one runs once.
- On a **Restart** schedule, **Back up first** needs the server running when
  the schedule runs, and then works as in the
  [Restart dialog](#stopping-and-restarting).
- The form and the list point out two schedules that run at the same time.
  One waits for the other to finish, and is skipped if it can't start in
  time; a command is skipped while other work runs. To back up and restart
  with one stop, use **Back up first** on the restart instead of a second
  schedule. A restart, stop, or backup due while the game is still starting,
  such as just after the other schedule's restart, waits until the game
  answers or has been up for its **Wait before alerting**, so a backup can
  save the world first.
- **Wait until no one is online** works on restarts, stops, backups, and
  updates on servers whose players Ludock can read, and waits 1 to 360 minutes. A player
  count Ludock can't read counts as players online. Warnings need **Go ahead
  anyway** and count down to the end of the wait.
- **Warnings** need a game that can message its players (see
  [Supported games](REFERENCE.md#supported-games)) and the owner's permission
  to send console commands. They are best effort: each is sent at most once,
  and skipped when the console doesn't answer.
- **Send command** sends one line, up to 500 characters, through the game
  console. It doesn't start a stopped server. Anyone who can see the schedule
  and send console commands can read the command, so leave passwords out.

### Players

With the server list open, Ludock checks who's online on all servers about
every 30 seconds. On a server's own page, it checks just that server. If a
server starts while you're watching, Ludock tries to get a count right away
or as soon as its health check passes. If the game is still starting up,
Ludock tries again after about 15 seconds.

While nobody has Ludock open, only monitored games with a status check are
asked, about every 2 minutes, and only through the status check. Readings
stay in memory, and a count Ludock can't read shows as unavailable, never as
empty. For an automatic stop, every reading must report zero throughout the
wait. Seeing a player online, missing a count, or restarting the server or
Ludock starts the wait over. Ludock checks again after saving, just before
stopping; a player who joins between that last check and the shutdown is
disconnected.

Ludock asks the game's console only when the status check can't say the list is
unchanged, since games such as Minecraft log every console connection: once the
console has listed the players, a status check that names the same players, or
says nobody is online, stands in for it. Games with a working status check but
no player list, or no console password, still show how many are online.
When the count is unavailable, **Overview → Online now** shows administrators
any console settings Ludock has identified as missing or incorrect.

A kick or ban targets the player by the name or ID the game's latest list
gave, and only when it is wholly in the game's own form, so it can't carry
quotes, line breaks, or a selector such as `@a`. On Minecraft Ludock also
checks the name against the player's account first, so a nickname or a
plugin's list never targets someone else; on such servers, use the console.

### Monitoring

Monitoring watches each server's container, its game, its disks, and its
memory. The server's **Overview** shows how monitoring sees it under
**Monitoring**; there an administrator opens **Monitoring settings** to turn
it off, change its levels, or **Pause alerts for maintenance**. On a server
whose status check counts players, an administrator can also choose to
[stop it when empty](#stop-an-empty-server). An empty-server stop sends no
alert. Monitoring leaves the server alone during maintenance or other work.

| Alert | When |
| --- | --- |
| Server unavailable | The container stops, or fails its health check, without Ludock stopping it, for longer than **Wait before alerting** (120 seconds by default) |
| Server still starting | Docker's health check stays in **Starting** for 10 minutes by default. Check the server logs for startup problems. |
| Game not answering | A game with a status check answered since its container started, then stops answering for that long; for a game whose image's health check stands in, the check passed, then Docker calls it unhealthy for that long |
| Disk nearly full | A data folder's disk reaches 90% full |
| Memory near its limit | A container with a memory limit stays at 90% of it for 5 minutes |

Each alert is sent once, with another when it recovers. **Outage since** is
when Docker says the server stopped, or the first exit Ludock saw of a server
that keeps restarting, which counts as one outage. A server that stopped by
itself shows in **Needs attention** with **Start**, which is also the
highlighted button on a stopped server's row and page. Stops and work started
through Ludock don't alert, and a server that was already stopped when Ludock
found it stays quiet until it runs. Disks are measured about every 10 minutes
while someone has Ludock open and every 30 otherwise.
[How outages are timed](REFERENCE.md#how-outages-are-timed) has the details.

### Notifications

Each destination's **Alert types**:

- **Server problems:** a server is unavailable, its game stops answering, Ludock
  can't reach Docker, a disk is nearly full, or memory is near its limit, and
  each recovery.
- **Failed backups and schedules:** a backup, scheduled action, second copy,
  or save of Ludock's own data fails, or a server is left stopped after a
  failed backup. A backup cut short by Ludock restarting or crashing alerts
  once it is back.
- **Restores and updates:** a restore or update fails, or a restore is cut
  short by Ludock restarting. One that succeeds shows its result in the panel,
  where it was started.
- **Newer images available:** a newer image is published for a server or for
  Ludock, once per version. Off by default.
- **Players joining and leaving:** who joined or left a monitored server, or
  how the count changed when names are unavailable. Off by default. These
  alerts can lag by a couple of minutes when nobody has Ludock open, and
  games whose players Ludock can’t read send none. Each destination holds up to
  50 undelivered player alerts. When those are waiting for delivery, new
  player alerts are skipped until there’s room.

Alerts read "<server>: <what happened>." and name servers and container paths,
never images or host paths. Each alert is tried up to five times, over about
15 minutes; a test is tried once.

A destination that is on reads **Failing** when its alerts aren't getting
through: an alert has failed three times in a row (about three minutes after
it was raised), or a test failed, with nothing delivered since. It says when
it was last tried and why, and **Needs attention** shows it to administrators
with a link to fix it. It reads **On** again once any delivery to it
succeeds, and the warning goes once it's turned off.

**Settings → Advanced → Recent deliveries** lists the latest 50, each with the
alert as it was sent, its type, and when it was queued, and offers **Retry** on
failed ones. Turning a destination off holds its deliveries until it's on
again.

### Accounts and sign-in

**Administrators** use every server and manage users and settings. **Members**
use only the servers shared with them. **Users** lists everyone and what each
can use; there you add an account without sharing a server yet, make someone
an administrator or member, disable or delete an account, or make a **Reset
link** for a forgotten password. Making someone an administrator drops their
per-server sharing. Ludock always keeps at least one administrator who can
sign in. Deleting an account stops the schedules it set up until an
administrator saves each one again, which makes it theirs.

**Two-factor sign-in:** in **Account**, choose **Set up two-factor sign-in**,
scan the QR code with an authenticator app, and enter your password and a code.
Keep the ten recovery codes Ludock shows once; each works once instead of a
code. A reset link still asks for a code, so for a lost phone an administrator
chooses **Turn off two-factor** on **Users**.

Invite and reset links work once, expire after 24 hours, and point at the
address you're using Ludock at, so make them from the address the user will
open. **Users** shows a link that hasn't been used yet, with **Revoke link**.
Too many wrong passwords or codes from one address are refused for a while.

### Activity

**Activity** lists work on the servers you can use, newest first, one row for
each piece of work with its latest result. **Filter** opens filters for
server, person, action, result, and dates; it says how many are on, and a link
to a filtered page opens with them showing. Each server's **Activity** tab
lists its own, with filters for the results and kinds of work it has had.
Rows update while work runs, and work that
[can still be cancelled](#stopping-and-restarting) offers **Cancel** on its
row.
Administrators can choose **Show → Everything** to add sign-ins, account
changes, and settings changes.

**Needs attention** on the server list shows recent failures until the same
kind of work succeeds on that server, such as a good backup after a failed one.
A failed or interrupted restore goes once a backup, restore, or update
succeeds, but one that stopped partway stays until it is undone or finished,
and one whose undo couldn't find the server's previous data stays until a
restore succeeds. A force-stop and a failure that asks for an administrator
stay listed. Work Ludock finished when it started again after a restart of
its own, such as a restart it started the server for, counts as succeeded
and isn't listed.
**Activity** keeps everything.
