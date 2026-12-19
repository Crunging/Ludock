# Guide

[Install Ludock](../README.md#quick-start) on the Docker host that runs
your games. Once you’ve signed in, open **Servers** and choose a game.
**Overview** shows who’s online, where to connect, the last backup and
what’s scheduled next.

- **Get started** · [Finish setup](#finish-setting-up) · [Find a missing server](#add-a-server-ludock-didnt-find) · [Invite a friend](#share-a-server-with-a-friend)
- **Run a game** · [Start or stop](#servers-and-their-state) · [Players](#manage-players) · [Console and logs](#consoles) · [Files](#files)
- **Protect a world** · [Backups](#backups) · [Restore a game or file](#restore-a-backup-or-one-file) · [Schedules](#schedules)
- **Automation** · [Alerts](#get-alerts) · [Restart a hung game](#restart-a-game-that-hangs) · [Stop an empty game](#stop-an-empty-server)
- **Updates** · [Game server](#update-a-server) · [Ludock](#update-ludock)
- **More** · [Sign-in](#accounts-and-sign-in) · [Activity](#activity) · [Command line](#use-the-command-line)

## Everyday tasks

On a phone, add Ludock to your home screen from the browser menu.
Chrome offers installation over HTTPS and a shortcut over HTTP.

### Finish setting up

On **Servers**, **Finish setting up** shows only the suggestions that
apply to you. Start with these three checks.

1. **Check the address players use.** Open **Settings → Server address**
   if friends use a different host name or IP address. Leave the port out.
   You can [set a different address for one game](#share-a-server-with-a-friend).
2. [Set up alerts](#get-alerts) so you hear when a game stops answering
   or a backup fails.
3. [Choose games for nightly backups](#back-up-once-or-every-night).
   Check the times first. Each game stops while its data is copied.

Monitoring is on from the start. Automatic stops and restarts are optional.
**Dismiss** hides a suggestion for all administrators, except the reminder
to protect your own sign-in. Bring suggestions back in **Settings →
Advanced → Restore setup suggestions**.

### Add a server Ludock didn't find

[Recognized games](REFERENCE.md#supported-games) appear automatically.
For a custom image or another container you already run, use these steps.

1. Under the server list, open **Missing a server?** Choose **Refresh
   containers** if you just changed something in Docker.
2. Find the container, pick its game if needed and choose **Add**.

Only administrators see a new server until you share it. To remove it
from the panel, choose **Overview → Remove from Ludock**. The container
keeps running. When you add it back, check who will regain access.

#### Servers that can control the host

If Ludock lists a game under **Not added because they can control the
host**, check its privileges and mounts in Docker. Remove access the game
doesn’t need and recreate the container. If it needs that access, review
[the label and sharing risks](REFERENCE.md#which-containers-ludock-manages)
first. Someone who can edit its files or run game commands could control
the whole machine.

### Share a server with a friend

1. Open the server’s **Sharing** tab.
2. Under **Share with someone**, select a member or **Someone new…**.
   For a new friend, enter **Their username**.
3. Choose **Access** and select **Share**.

| Access | What your friend can do |
| --- | --- |
| Can see it | Check the status, see who’s online and copy the join address |
| Can start it | Also start the game when it’s stopped |
| Can run it | Also stop and restart it, read logs and use the game console |
| Full access | Also edit files, create backups and set up schedules |
| Custom | Use just the permissions you select |

For a new account, send the invite link privately. It works once and
expires after 24 hours. If the link points to an address only you can
reach, open Ludock at [an address your friend can use](REFERENCE.md#remote-access)
and make a new link.

**Joining the game** is separate from signing in to Ludock. Check
**Overview → Connect**. Use **Edit join address** or **Why no address?**
to enter exactly what players type, including the port if needed.
**Add a note for players** can hold a mod pack link. Everyone with access
to the server can read it.

To change access, pick a level and choose **Save**, or choose **Stop
sharing**. Changes apply to open consoles too. Only administrators can
use the Shell, update images and browse, download, delete or restore backups.

<a name="how-things-work"></a>

## Servers and their state

Choose **Start** on a stopped server. If the game won’t start, check
**Logs** and [what its status means](REFERENCE.md#server-status).
To rename it in the panel, use **Overview → Details → Edit name in Ludock**.

If a name changed in Docker, open the missing server and check the suggested
match before choosing **Move to**. This moves backups, sharing and schedules.
After a game or data folder changes, check what friends will have access to
before choosing **Confirm and restore access**.
[More about container changes](REFERENCE.md#when-a-servers-container-changes)

### Stopping and restarting

Choose **Stop** or **Restart** on the server. Ludock asks the game to save
first when it supports that command. Anyone still playing will disconnect.

- Leave **Warn players and wait 1 minute** on to give players time to leave.
  On supported games, Ludock skips the wait if it knows nobody is online.
- For a restart, choose **Back up first** to save the world while the game
  is stopped. If the backup fails, the game stays stopped. Check **Activity**
  before starting it again.
- While a job is queued or warning players, choose **Cancel** on the server
  or in **Activity**. Once the work starts, let it finish.

<a name="players"></a>

### Manage players

On **Overview**, choose a player under **Players** to **Kick** or **Ban…**
them. You need permission to send game commands. On Minecraft you can also
edit the allowlist and lift bans. The server’s own `white-list` setting
controls whether the allowlist is enforced.

Some games only report a count. An unavailable count means Ludock couldn’t
tell who was online. Check [supported features](REFERENCE.md#game-features)
if an action or a list is missing.

### Consoles

Open **Console** on the server. Games without a console show **Logs**.

- **Logs** shows the server’s output. Look here for command replies on
  Terraria, Bedrock and Vintage Story.
- **Console** sends commands to the game. Paste one line at a time.
  Use the up and down arrow keys to repeat a command.
- **Shell** runs commands inside the container. Only administrators can
  use it.

If the console can’t connect, check [the game’s settings](REFERENCE.md#consoles-and-player-counts).

### Files

Open **Files** and choose a data folder. Stop the game before replacing
a world or configuration it has open.

| Task | What to do |
| --- | --- |
| Add mods or a world | Drop files or a folder onto the page. Check every replacement before confirming. |
| Change a setting | Open a text file, choose **Edit**, then **Save**. If the file changed elsewhere, your draft stays open. |
| Extract an archive | Choose **Unpack** from its menu. Ludock creates a new folder beside it. |
| Download, move or delete several items | Choose **Select**. If you filter the list, only visible items stay selected. |

Cancelling an upload leaves completed files in place. If a setting changes
back after a restart, check whether the image sets it from an environment
variable. Change that value where you define the server.
[File limits](REFERENCE.md#limits) · [Missing folders and permissions](REFERENCE.md#shared-and-nested-mounts)

## Backups

The standard Compose file provides storage. A backup stops a running game
for the whole copy, then starts it again. A stopped game stays stopped.

<a name="back-up-a-server-or-every-night"></a>

### Back up once or every night

- **Once** — Open the server’s **Backups** tab, choose **Create backup**
  and confirm. Follow the job in **Activity**.
- **Every night** — Under **Finish setting up**, choose **Back up every
  night**. Review the proposed times between 04:00 and 06:00 in your
  browser’s time zone. Uncheck any games to leave out, then confirm.
- **At another time** — [Add a schedule](#schedule-restarts-and-other-actions)
  for **Backup**. If you also want a restart, use **Restart** with
  **Back up first** to stop the game only once.

Open **Settings → Backups → Backup coverage** to find games without an
archive or an active schedule. For a game that can’t be backed up, open
**Backups** to see which folder or storage setting needs attention.

In a backup’s menu, administrators can choose **Check backup** to verify
it without stopping the game. **Keep…** protects it from [automatic
removal](REFERENCE.md#which-backups-are-kept). **Download** saves a plain
tar archive. For protection against disk failure, keep a
[second copy on another disk](REFERENCE.md#a-second-copy-of-backups).

### Restore a backup or one file

Sign in as an administrator and open the game’s **Backups** tab.
Stop other programs that write to the game’s data before restoring.

- **Whole game** — Choose **Restore…**, type the server name as shown
  and choose **Restore game data**. Ludock takes a safety backup first.
- **One file or folder** — Choose **Browse files** from the backup’s menu.
  Find the item and choose **Restore…** from its menu. Leave **Back up
  first** checked to keep a copy of the current data.

Ludock checks the archive before stopping the game. If the original is
damaged, it tries the second copy. After a successful restore, the server
returns to its previous running or stopped state.

If a restore fails, check **Activity** before changing any folders.
**Needs attention → Undo the restore** puts the previous data back when a
[restore stopped partway](REFERENCE.md#a-restore-that-stopped-partway).

[Restore without Ludock](REFERENCE.md#restore-a-backup-without-ludock) ·
[Recover Ludock’s own accounts and settings](REFERENCE.md#restore-ludocks-data)

## Schedules

Open the game’s **Schedules** tab to see what’s already planned and who
owns each schedule.

### Schedule restarts and other actions

1. Under **Add schedule**, choose **Start**, **Stop**, **Restart**,
   **Backup**, **Update** or **Send command**.
2. Set a time and choose the days to repeat or a single date. Check the
   summary of what players will experience.
3. Open **More options** to change the time zone, how long to wait for
   an empty game and when to warn players. Choose **Add schedule**.

For actions that disconnect players, the default on supported games is to
wait up to 30 minutes for everyone to leave. Anyone still online gets
warnings 5 minutes and 1 minute before the deadline. Choose to skip the
run at the deadline if you never want to disconnect players.

**Cancel this run** skips just the current wait. **Pause** keeps the
schedule but stops future runs until you choose **Resume**. Only the
owner or an administrator can change a schedule.
[Permissions, conflicts and missed runs](REFERENCE.md#schedule-rules)

## Updates

Choose the game’s **Update** tab to update its image. To update the
panel itself, open **Settings**.

### Update a server

Check **Update → Game updates** first. Many games install updates on
restart. For those, choose **Restart** and check **Back up first**.

To update the Docker image, sign in as an administrator.

1. Open the server’s **Update** tab and choose **Check now**.
2. Check the image name, leave **Back up first** on and choose **Update
   server** or **Update image**. Confirm the change.

Ludock replaces the container. Mounted data stays, but changes made inside
the container outside its mounts are lost. If startup fails, Ludock puts
the old container back and leaves it stopped. Check **Activity** and
restore the backup if needed before starting it.

You can also schedule **Update**. If the image hasn’t changed, the game
keeps running and nobody gets a warning. [Image update details](REFERENCE.md#updates)

### Update Ludock

When **Settings** offers **Update Ludock**, confirm the update and wait
for the page to return. Your games keep running. If startup fails, Ludock
puts the old version back and explains why in **Settings**.
[Manual updates and recovery](REFERENCE.md#update-ludock)

## Monitoring

<a name="notifications"></a>

### Get alerts

1. In **Settings → Notifications**, open Discord, ntfy, Gotify, Telegram,
   Email or Webhook.
2. Fill in the destination and choose **Alert types**. Alerts for new
   images and players joining or leaving are off by default.
3. Save, then choose **Send test notification**. Look for **Delivered**
   or a message explaining what to fix.

A destination that shows **Failing** needs attention. After fixing it,
open **Settings → Advanced → Recent deliveries** and choose **Retry** on
a failed alert. Leave a hidden password or token blank to keep it.

For a planned outage, use **Overview → Monitoring → Monitoring settings →
Pause alerts for maintenance**. [Alert thresholds and retries](REFERENCE.md#notifications)

### Restart a game that hangs

In **Overview → Monitoring**, check **Restart it if the game stops
answering**. You can also select several games under **Finish setting up**.

Ludock waits two minutes by default. It only restarts a game that answered
after startup and then fell silent. If the container exits, Docker’s
restart policy takes over. [How outages are timed](REFERENCE.md#how-outages-are-timed)

### Stop an empty server

In **Overview → Monitoring**, check **Stop it when nobody is online**.
Choose how long to wait, from 5 minutes to 24 hours. The default is
30 minutes. This option needs a status check that counts players.

**Monitoring** shows the earliest possible stop time. A player joining
or a missing count starts the wait over. Give friends **Can start it**
under **Sharing** so they can play again when they’re ready.

## Accounts and sign-in

Members see only **Servers**, **Activity** and **Account**. Administrators
also have **Users** and **Settings** and can manage every server.

- **Protect your account.** In **Account**, choose **Set up two-factor
  sign-in**. Scan the QR code with your authenticator, then enter your
  password and a code. Store the ten one-use recovery codes privately.
- **Forgotten password.** An administrator can create a **Reset link**
  under **Users**. It works once for 24 hours and still requires a second
  factor if enabled. For a lost phone, use a recovery code or ask an
  administrator to **Turn off two-factor**.
  [Recover the only administrator](REFERENCE.md#recover-an-administrator-account)
- **Change a role.** On **Users**, making someone an administrator clears
  their per-server grants. Deleting a user stops their schedules until
  an administrator saves each one and takes ownership.

## Activity

Open **Activity** for recent work across your servers. Use **Filter** to
find a job by game, person, action, result or date. A server’s own
**Activity** tab shows just that game. You can leave the page while a
job runs and come back to see the result.

Administrators can choose **Show → Everything** to include sign-ins,
account changes and settings changes. Start with **Needs attention** on
**Servers** for problems that still need a decision.
[Activity results](REFERENCE.md#activity-results)

## Use the command line

The panel and CLI share your account, permissions and jobs. Open
**Command line** in a confirmation to copy a command with your choices.
Under **Overview → Details**, you can copy a command with the server ID
so it still selects the right game after a rename.

From the folder with `compose.yaml`, replace `crunging` with your username.

```sh
docker compose exec ludock ludock login crunging
docker compose exec ludock ludock servers
```

To use shorter commands on a Linux machine with the same CPU architecture,
copy the binary out of the container. For a remote panel, set `LUDOCK_URL`
to its HTTPS address before signing in.

```sh
docker compose cp ludock:/usr/local/bin/ludock ./ludock
./ludock login crunging
./ludock servers
```

For the first administrator, use `./ludock setup crunging`. If you received
an invite, run `./ludock join` and paste the link at the prompt.

To back up a game called Oakheart, first check who’s playing. The game
stops during the copy. Quote names that contain spaces.

```sh
./ludock players list Oakheart
./ludock backups create Oakheart --warn --wait
./ludock backups list Oakheart
```

`--warn` gives players a minute’s notice on supported games. `--wait`
follows the job until it ends. Closing the terminal leaves accepted work
running. Find it with `./ludock activity` or in the panel.

Use `./ludock --help` for command groups and `./ludock backups --help`
for one group. [Options, scripts and retries](REFERENCE.md#command-line)
