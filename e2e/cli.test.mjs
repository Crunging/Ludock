import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { chmodSync, cpSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, renameSync, statSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { join } from "node:path";
import { DatabaseSync } from "node:sqlite";
import { after, describe, test } from "node:test";
import { cli } from "./cli.mjs";
import { observe } from "./parity/observe.mjs";
import { admin, build, fake, freshStack } from "./setup.mjs";

if (!process.env.LUDOCK_E2E_BIN) after(build());

const wait = { interval: 100, timeout: 20_000 };
let index = 0;

const refused = code => error => error.code === 1 && JSON.parse(error.stderr).error.code === code;

async function instance(t) {
  const { env, restart, stop } = await freshStack(index++);
  t.after(stop);
  const ludock = cli(env);
  await ludock(["login", admin.username, "--password-stdin"], admin.password + "\n");
  const docker = (path, query) => fake(path, query, env.LUDOCK_E2E_SOCKET);
  return { ludock, docker, env, restart, dir: env.LUDOCK_E2E_DIR };
}

async function webhook(t, receive) {
  const hook = createServer(receive).listen(0, "127.0.0.1");
  t.after(() => hook.close());
  await once(hook, "listening");
  return "http://127.0.0.1:" + hook.address().port + "/alerts";
}

async function game(t, gameName, port) {
  const type = gameName.toLowerCase();
  const stack = await instance(t);
  const name = type + "-test";
  await stack.docker("/fake/game", { game: type, name });
  // Discovery follows Docker's event, which can arrive after the reply.
  const server = await t.waitFor(async () => {
    const { items } = await stack.ludock(["servers", "list"]);
    const row = items.find(server => server.name === name);
    assert.ok(row, `waiting for ${name}`);
    return row;
  }, wait);
  assert.equal(server.game, type);
  assert.equal(server.gameName, gameName);
  assert.ok(server.address.endsWith(":" + port), server.address);
  return { ...stack, server };
}

async function invite(env, ludock, server, ...access) {
  const friend = cli(env, "friend");
  const { link } = await ludock(["sharing", "invite", server, "friend", ...access, "--yes"]);
  await friend(["join", "--link-stdin", "--password-stdin"], link + "\na password for the friend\n");
  return friend;
}

async function cancelStop(t, ludock, name) {
  const job = await ludock(["servers", "stop", name, "--warn", "--yes"]);
  const phase = value => t.waitFor(async () => {
    assert.equal((await ludock(["activity", "show", job.id])).phase, value);
  }, wait);
  await phase("warning");
  await ludock(["activity", "cancel", job.id, "--yes"]);
  await phase("cancelled");
  const said = await ludock(["console", "game", name, "--command", "fake-said"]);
  assert.equal(said.trim(), "Said: Server shutting down in 1 minute. | Server shutdown cancelled.");
}

describe("Ludock against fake Docker", { concurrency: 4 }, () => {
  test("Terraria saves and exits cleanly for a backup", async t => {
    // Docker's stop signal alone never reaches this game.
    const { ludock, server } = await game(t, "Terraria", 7777);
    assert.equal(server.canBackup, true);
    const job = await ludock(["backups", "create", server.name, "--yes", "--wait"]);
    assert.equal(job.status, "succeeded");
    assert.equal(job.result.saveStatus, "sent");
    assert.ok(!job.result.forceStopped);
    assert.match(await ludock(["logs", server.name]), /Saving before exit\.\.\./);
    assert.equal((await ludock(["servers", "show", server.name])).state, "running");
  });

  test("pausing a scheduled restart tells players who already heard its warning", async t => {
    const { ludock, restart } = await instance(t);
    // Starting Ludock runs the scheduler immediately, using the saved schedule.
    const when = new Date(Date.now() + 180_000).toISOString();
    const schedule = await ludock(["schedules", "create", "Survival", "restart", "--timezone", "UTC",
      "--date", when.slice(0, 10), "--time", when.slice(11, 16), "--announce", "3,2", "--yes"]);
    await restart();
    const heard = message => t.waitFor(async () => {
      assert.match(await ludock(["logs", "Survival"]), message);
    }, wait);
    await heard(/Server restart in [23] minutes\./);
    await ludock(["schedules", "pause", "Survival", schedule.id]);
    assert.equal((await ludock(["schedules", "show", "Survival", schedule.id])).enabled, false);
    await heard(/Server restart cancelled\./);
  });

  test("a player count falls back to the status query and never reports an unreadable game as empty", async t => {
    const { ludock } = await instance(t);
    const send = commands => ludock(["console", "game", "Survival"], commands);
    await send("fake-join Mara\nfake-outage 30\n");
    const players = () => ludock(["players", "list", "Survival"]);
    assert.partialDeepStrictEqual(await players(), { via: "query", online: 1, max: 10, names: null });
    await send("fake-leave Mara\nfake-hang 30\n");
    // Each command triggers a reading. Wait for it without starting another.
    await t.waitFor(async () => {
      const { players } = await ludock(["servers", "show", "Survival"]);
      assert.equal(players.failed, true);
      assert.equal(players.online, undefined);
    }, wait);
  });

  test("Palworld kicks by Steam ID and sends the whole warning over its REST API", async t => {
    const { ludock, docker } = await instance(t);
    await docker("/v1.41/containers/palworld/start");
    const players = () => ludock(["players", "list", "palworld"]);
    await ludock(["console", "game", "palworld"], "fake-join Ada <b>\nfake-join Zed\n");
    assert.partialDeepStrictEqual(await players(), { names: ["Ada <b>", "Zed"], max: 0, online: 2 });
    const kick = await ludock(["players", "kick", "palworld", "Ada <b>", "--yes"]);
    assert.equal(kick.reply, "Kicked: Ada <b>");
    assert.deepEqual((await players()).names, ["Zed"]);
    await cancelStop(t, ludock, "palworld");
    await ludock(["console", "game", "palworld"], "fake-outage 20\n");
    assert.equal((await players()).failed, true);
  });

  test("an opted-in webhook gets the change in players since the last count", async t => {
    const { ludock } = await instance(t);
    const messages = [];
    const url = await webhook(t, async (request, response) => {
      let body = "";
      for await (const chunk of request) body += chunk;
      messages.push(JSON.parse(body));
      response.writeHead(204).end();
    });
    await ludock(["notifications", "configure", "webhook", "--enabled", "true", "--alert", "players", "--url-stdin", "--yes"], url + "\n");
    const settings = await ludock(["notifications", "show", "webhook"]);
    assert.deepEqual(settings.alerts, ["players"]);
    assert.ok(!JSON.stringify(settings).includes(url));
    await ludock(["console", "game", "Survival"], "fake-join Sam\n");
    assert.equal((await ludock(["players", "list", "Survival"])).online, 1);
    await ludock(["console", "game", "Survival"], "fake-join Alex\n");
    await t.waitFor(() => assert.ok(messages.some(m => m.alert === "players" && m.message === "Survival: Alex joined. 2 online.")), wait);
  });

  test("retrying a failed webhook delivers it once and clears the warning", async t => {
    const { ludock } = await instance(t);
    let attempts = 0;
    const url = await webhook(t, (request, response) => {
      request.resume();
      response.writeHead(++attempts === 1 ? 503 : 204).end();
    });
    await ludock(["notifications", "configure", "webhook", "--enabled", "true", "--url-stdin", "--yes"], url + "\n");
    const { id } = await ludock(["notifications", "test", "webhook"]);
    const result = () => ludock(["notifications", "result", "webhook", id]);
    const warned = async () => (await ludock(["attention"])).items.some(item => item.destination === "webhook");
    await t.waitFor(async () => assert.equal((await result()).retryable, true), wait);
    assert.equal(await warned(), true);
    await ludock(["notifications", "retry", id]);
    await t.waitFor(async () => assert.equal((await result()).state, "delivered"), wait);
    assert.equal(await warned(), false);
    assert.equal(attempts, 2);
  });

  test("setup picks up the mounted copy folder and closes after the first administrator", async t => {
    const { env, stop } = await freshStack(index++, { open: true, found: true });
    t.after(stop);
    const ludock = cli(env);
    const owner = await ludock(["setup", admin.username, "--password-stdin"], admin.password + "\n");
    assert.equal(owner.role, "admin");
    const storage = await ludock(["settings", "storage"]);
    assert.equal(storage.copyFound, true);
    assert.equal(storage.copyTo, join(env.LUDOCK_E2E_DIR, "found"));
    // Submit the old form directly. The CLI checks setup status before it posts.
    const password = "another long password";
    const response = await fetch(env.LUDOCK_E2E_URL + "/setup", {
      method: "POST", redirect: "manual", body: new URLSearchParams({ username: "second", password, confirmation: password }),
    });
    assert.equal(response.status, 409);
    assert.deepEqual((await ludock(["users", "list"])).items.map(user => user.username), [admin.username]);
  });

  test("a password change keeps the current session and signs out the other one", async t => {
    const { ludock, env } = await instance(t);
    const other = cli(env, "other");
    const login = ["login", admin.username, "--password-stdin"];
    await other(login, admin.password + "\n");
    const password = "a new password on this device\n";
    await ludock(["account", "password", "--current-stdin", "--password-stdin"], admin.password + "\n" + password);
    assert.equal((await ludock(["account", "show"])).sessions.length, 1);
    await assert.rejects(other(["account", "show"]), refused("AUTH_REQUIRED"));
    await other(login, password);
  });

  test("a friend's permissions change independently for each server", async t => {
    const { env, ludock } = await instance(t);
    const friend = await invite(env, ludock, "Survival", "--capability", "logs.read");
    const visible = async () => (await friend(["servers", "list"])).items.map(server => server.name);
    assert.deepEqual(await visible(), ["Survival"]);
    assert.match(await friend(["logs", "Survival"]), /Starting minecraft server/);
    await assert.rejects(friend(["servers", "stop", "Survival", "--yes"]), refused("FORBIDDEN"));
    await assert.rejects(friend(["console", "shell", "Survival", "--command", "id"]), /Administrator access required/);
    await ludock(["sharing", "set", "valheim", "friend", "--level", "start", "--yes"]);
    assert.equal((await friend(["servers", "start", "valheim", "--wait"])).status, "succeeded");
    await assert.rejects(friend(["servers", "stop", "valheim", "--yes"]), refused("FORBIDDEN"));
    await assert.rejects(friend(["backups", "list", "valheim"]), refused("FORBIDDEN"));
    await ludock(["sharing", "remove", "Survival", "friend", "--yes"]);
    assert.deepEqual(await visible(), ["valheim"]);
  });

  test("Factorio uses its generated console password to count players and warn them about a cancelled stop", async t => {
    const { ludock, server } = await game(t, "Factorio", 34197);
    const command = text => ludock(["console", "game", server.name, "--command", text]);
    assert.equal((await ludock(["players", "list", server.name])).online, 0);
    await command("fake-join Ada");
    assert.deepEqual((await ludock(["players", "list", server.name])).names, ["Ada"]);
    assert.equal(server.canWarn, true);
    await cancelStop(t, ludock, server.name);
  });

  test("detected games use their own join ports and data folders", async t => {
    const { ludock, docker } = await instance(t);
    // Enshrouded also publishes its old port. Valheim also mounts the game download.
    const server = await ludock(["servers", "show", "enshrouded"]);
    assert.equal(server.gameName, "Enshrouded");
    assert.match(server.address, /:15637$/);
    const files = await ludock(["files", "list", "valheim"]);
    assert.deepEqual(files.roots.map(folder => folder.name), ["valheim"]);
    await docker("/v1.41/containers/valheim/start");
    assert.partialDeepStrictEqual(await ludock(["players", "list", "valheim"]), { via: "query", online: 2, max: 10 });
    assert.equal((await ludock(["servers", "show", "valheim"])).gameAnswer, "answering");
  });

  test("removing a game from Ludock hides its share until the same container is added back", async t => {
    const { env, ludock } = await instance(t);
    const add = () => ludock(["servers", "add", "satisfactory", "--yes"]);
    await add();
    const friend = await invite(env, ludock, "satisfactory", "--level", "see");
    const visible = async () => (await friend(["servers", "list"])).items.map(server => server.id);
    const before = await visible();
    assert.equal(before.length, 1);
    await ludock(["servers", "remove", "satisfactory", "--yes"]);
    assert.deepEqual(await visible(), []);
    await add();
    assert.deepEqual(await visible(), before);
  });

  test("a duplicate Compose container hides a share until it leaves, and changing passwords keeps it", async t => {
    const { ludock, docker, env } = await instance(t);
    const friend = await invite(env, ludock, "Survival", "--level", "custom", "--capability", "console.execute");
    const servers = () => friend(["servers", "list"]);
    const [original] = (await servers()).items;
    await docker("/fake/game", { game: "minecraft-compose", name: "games-minecraft-1" });
    await t.waitFor(async () => {
      const list = await servers();
      assert.equal(list.shareUnavailable, true);
      assert.deepEqual(list.items, []);
    }, wait);
    await docker("/fake/remove", { container: "games-minecraft-1" });
    await t.waitFor(async () => assert.equal((await servers()).items[0]?.id, original.id), wait);

    await docker("/fake/recreate", new URLSearchParams([
      ["container", "minecraft"], ["env", "DB_PASS=rotated-db-secret"], ["env", "RCON_PASSWORD=dev-rcon-secret"],
      ["label", "ludock.console.password-env=RCON_PASSWORD"],
    ]));
    assert.match(await friend(["console", "game", "Survival", "--command", "list"]), /0 of a max of 10 players online/);
    assert.equal((await ludock(["servers", "show", original.id])).binding, "active");
    assert.deepEqual((await ludock(["attention"])).items, []);
  });

  test("a game change pauses a friend's share and schedule until confirmed", async t => {
    const { ludock, docker, env } = await instance(t);
    const friend = await invite(env, ludock, "enshrouded", "--capability", "server.restart", "--capability", "schedules.manage");
    const schedule = await friend(["schedules", "create", "enshrouded", "restart", "--time", "07:15", "--yes"]);
    const show = ["schedules", "show", "enshrouded", schedule.id];
    await docker("/fake/recreate", { container: "enshrouded", label: "ludock.game=valheim" });
    await t.waitFor(async () => assert.equal((await ludock(["sharing", "list", "enshrouded"])).paused, true), wait);
    const shared = await friend(["servers", "list"]);
    assert.deepEqual(shared.items, []);
    assert.deepEqual(shared.paused, ["enshrouded is paused until an administrator confirms a change to it."]);
    assert.equal((await ludock(show)).nextRunAt, 0);
    await ludock(["servers", "confirm-change", "enshrouded", "--yes"]);
    assert.ok((await friend(show)).nextRunAt > 0);
  });

  test("returning an administrator to member does not bring back old grants", async t => {
    const { ludock, env } = await instance(t);
    const friend = await invite(env, ludock, "valheim", "--level", "full");
    await ludock(["users", "access", "friend", "--role", "admin", "--yes"]);
    assert.equal((await friend(["account", "show"])).role, "admin");
    assert.ok((await friend(["servers", "list"])).items.some(item => item.name === "Survival"));
    await ludock(["users", "access", "friend", "--role", "member", "--yes"]);
    assert.equal((await friend(["account", "show"])).role, "member");
    assert.deepEqual((await friend(["servers", "list"])).items, []);
  });

  test("verbose logging starts and stops without restarting Ludock", async t => {
    const { ludock, dir } = await instance(t);
    const log = () => readFileSync(join(dir, "ludock.log"), "utf8");
    assert.doesNotMatch(log(), /HTTP request completed/);
    await ludock(["settings", "logging", "true"]);
    assert.equal((await ludock(["settings", "show"])).logging.verbose, true);
    const reads = () => log().match(/HTTP request completed.*"\/api\/v1\/settings"/g)?.length ?? 0;
    await t.waitFor(() => assert.equal(reads(), 1), wait);
    await ludock(["settings", "logging", "false"]);
    assert.equal((await ludock(["settings", "show"])).logging.verbose, false);
    assert.equal(reads(), 1);
  });

  test("a stopped server's full disk still needs attention", async t => {
    const { dir, docker, ludock, restart } = await instance(t);
    const path = join(dir, "docker", "data", "valheim");
    const GiB = 1024 ** 3;
    await docker("/fake/disk", { path, used: 95 * GiB, available: 5 * GiB });
    await ludock(["servers", "monitor", "valheim", "--disk-percent", "91"]);
    // Startup takes the next measurement without waiting for the periodic check.
    await restart();
    await t.waitFor(async () => {
      const { items } = await ludock(["attention"]);
      assert.ok(items.some(item => item.server === "valheim" && item.path === path && item.percent === 95));
    }, wait);
  });

  test("a failed start in Needs attention points to the same failure in Activity", async t => {
    const { ludock, env, docker } = await instance(t);
    // Only fail the game, never a helper started for a player count.
    const id = await observe(env.LUDOCK_E2E_SOCKET, "valheim").id();
    await docker("/fake/fault", { match: "^POST .*/containers/" + id + "/start$", status: "500", count: "1" });
    await assert.rejects(ludock(["servers", "start", "valheim", "--wait"]), refused("OPERATION_FAILED"));
    const [failure] = (await ludock(["activity", "list", "--server", "valheim", "--status", "failed"])).items;
    assert.equal(failure.kind, "start");
    assert.match(failure.problem, /Docker reported an error/);
    assert.ok((await ludock(["attention"])).items.some(item => item.operationId === failure.id));
  });

  test("an outside pull preserves the configured tag and updating leaves a stopped server stopped", async t => {
    const { ludock, docker } = await instance(t);
    const { id, image } = await ludock(["servers", "show", "valheim"]);
    await docker("/fake/registry", { image, id: "sha256:" + "6".repeat(64) });
    // Docker now lists the container by image ID instead of the tag.
    await docker("/v1.41/images/create", { fromImage: image });
    assert.equal((await ludock(["servers", "image", id])).image, image);
    const job = await ludock(["servers", "update", "valheim", "--yes", "--wait"]);
    assert.equal(job.result.imageChanged, true);
    assert.equal(job.result.recreated, true);
    assert.equal((await ludock(["servers", "show", id])).state, "created");
  });

  test("a refused registry check is not an available update", async t => {
    const { ludock, docker } = await instance(t);
    const { image } = await ludock(["servers", "image", "Survival"]);
    await docker("/fake/registry", { image, status: "401" });
    const { check } = await ludock(["servers", "check-update", "Survival"]);
    assert.equal(check.failed, true);
    assert.notEqual(check.state, "available");
    assert.deepEqual((await ludock(["servers", "image", "Survival"])).check, check);
  });

  test("an archive of several uploads unpacks without replacing an earlier extraction", async t => {
    const { dir, ludock } = await instance(t);
    const world = join(dir, "village");
    const notes = join(dir, "notes.txt");
    const tar = join(dir, "bundle.tar");
    mkdirSync(world);
    writeFileSync(join(world, "level.dat"), "level");
    writeFileSync(notes, "notes");
    await ludock(["files", "upload", "valheim", world, notes]);
    await ludock(["files", "archive", "valheim", tar, "village", "notes.txt"]);
    await ludock(["files", "upload", "valheim", tar]);
    const unpack = () => ludock(["files", "unpack", "valheim", "bundle.tar"]);
    await unpack();
    const data = join(dir, "docker", "data", "valheim");
    const first = join(data, "bundle", "notes.txt");
    writeFileSync(first, "changed");
    await unpack();
    assert.equal(readFileSync(first, "utf8"), "changed");
    assert.equal(readFileSync(join(data, "bundle (2)", "notes.txt"), "utf8"), "notes");
    assert.equal(readFileSync(join(data, "bundle (2)", "village", "level.dat"), "utf8"), "level");
  });

  test("an edit keeps the byte order mark, Windows line endings and file mode", async t => {
    const { dir, ludock } = await instance(t);
    const file = join(dir, "docker", "data", "valheim", "ops.cfg");
    writeFileSync(file, "\ufeffop=alex\r\nlevel=4\r\n");
    chmodSync(file, 0o640);
    const preview = await ludock(["files", "preview", "valheim", "ops.cfg"]);
    assert.equal(preview.text, "op=alex\r\nlevel=4\r\n");
    const save = ["files", "save", "valheim", "ops.cfg", "-", "--version", preview.version, "--yes"];
    await ludock(save, "op=alex\nlevel=2\n");
    await assert.rejects(ludock(save, "stale\n"), /the file changed/);
    assert.equal(readFileSync(file, "utf8"), "\ufeffop=alex\r\nlevel=2\r\n");
    assert.equal(statSync(file).mode & 0o777, 0o640);
  });

  test("changing a schedule's time keeps the other choices and refuses a stale edit", async t => {
    const { ludock } = await instance(t);
    const original = await ludock(["schedules", "create", "valheim", "restart", "--time", "07:15",
      "--days", "mon,fri", "--backup", "--enabled", "false", "--yes"]);
    const edit = ["schedules", "edit", "valheim", original.id, "--revision", String(original.revision), "--yes"];
    await ludock([...edit, "--time", "09:30"]);
    await assert.rejects(ludock([...edit, "--time", "10:00"]), refused("SCHEDULE_CHANGED"));
    const current = await ludock(["schedules", "show", "valheim", original.id]);
    assert.equal(current.enabled, false);
    assert.equal(current.input.createBackup, true);
    assert.deepEqual(current.input.days, [1, 5]);
    assert.equal(current.input.time, "09:30");
  });

  test("a backup refuses a restore into different data folders", async t => {
    const { dir, docker, ludock } = await instance(t);
    const data = join(dir, "docker", "data", "valheim");
    const { result } = await ludock(["backups", "create", "valheim", "--yes", "--wait"]);
    const kept = join(data, "kept");
    cpSync(join(data, "world"), kept, { recursive: true });
    await docker("/fake/recreate", { container: "valheim", label: "ludock.files=" + kept });
    await t.waitFor(async () => {
      const [backup] = (await ludock(["backups", "list", "valheim"])).items;
      assert.equal(backup.restoreRefusal, `This backup has the folder ${data}, which the server no longer has. ` +
        `The server now has the folder ${kept}, which this backup doesn’t.`);
    }, wait);
    await assert.rejects(ludock(["backups", "restore", "valheim", result.backupId, "--confirm", "valheim", "--yes", "--wait"]),
      refused("BACKUP_FOLDERS_DIFFER"));
  });

  test("a damaged original can be checked, downloaded and restored from its second copy", async t => {
    const { dir, ludock } = await instance(t);
    const copies = join(dir, "copies");
    const level = join(dir, "docker", "data", "valheim", "level.dat");
    writeFileSync(level, "saved");
    await ludock(["settings", "backups", "--copy-to", copies, "--yes"]);
    const { result: { backupId: id } } = await ludock(["backups", "create", "valheim", "--yes", "--wait"]);
    const original = join(dir, "backups", id + ".tar");
    const copy = join(copies, id + ".tar");
    const bytes = readFileSync(original);
    await t.waitFor(() => assert.deepEqual(readFileSync(copy), bytes), wait);
    bytes[0] ^= 1;
    writeFileSync(original, bytes);
    writeFileSync(level, "changed");
    const check = await ludock(["backups", "check", "valheim", id, "--wait"]);
    assert.equal(check.result.checkedCopyId, id);
    const { coverage } = await ludock(["settings", "storage"]);
    assert.equal(coverage.items.find(row => row.backupId === id).check.id, check.id);
    const output = join(dir, "download");
    const [backup] = (await ludock(["backups", "list", "valheim"])).items;
    assert.equal(backup.check.id, check.id);
    await ludock(["backups", "download", "valheim", id, output, "--copy", "--root", backup.roots[0].id, "--path", "level.dat"]);
    assert.equal(readFileSync(output, "utf8"), "saved");
    const restore = await ludock(["backups", "restore", "valheim", id, "--confirm", "valheim", "--yes", "--wait"]);
    assert.equal(restore.result.restoredFromCopy, true);
    assert.equal(readFileSync(level, "utf8"), "saved");

    // A later failed check must supersede the one that found the usable copy.
    writeFileSync(copy, bytes);
    await assert.rejects(ludock(["backups", "check", "valheim", id, "--wait"]), refused("OPERATION_FAILED"));
    const { items } = await ludock(["backups", "list", "valheim"]);
    assert.equal(items.find(row => row.id === id).check.status, "failed");
    await ludock(["backups", "delete", "valheim", id, "--yes"]);
    await t.waitFor(() => assert.ok(!existsSync(original) && !existsSync(copy)), wait);
  });

  test("forgetting a backup on a disconnected disk requires a separate choice", async t => {
    const { dir, ludock } = await instance(t);
    const folder = join(dir, "copies");
    const choose = path => ludock(["settings", "backups", "--destination", path, "--yes"]);
    await choose(folder);
    await t.waitFor(async () => assert.ok((await ludock(["settings", "storage"])).data.savedAt), wait);
    const { result: { backupId } } = await ludock(["backups", "create", "valheim", "--yes", "--wait"]);
    await choose(join(dir, "backups"));
    renameSync(folder, folder + ".away");
    const remove = ["backups", "delete", "valheim", backupId, "--yes"];
    await assert.rejects(ludock(remove), refused("BACKUP_FOLDER_AWAY"));
    await ludock([...remove, "--forget"]);
    assert.deepEqual((await ludock(["backups", "list", "valheim"])).items, []);
    assert.ok(existsSync(join(folder + ".away", backupId + ".tar")));
  });

  test("retrying a stop after the game stopped keeps its original warning choice", async t => {
    const { ludock } = await instance(t);
    const stop = ["servers", "stop", "Survival", "--yes", "--key", "shutdown"];
    const job = await ludock([...stop, "--warn", "--wait"]);
    assert.equal(job.status, "succeeded");
    assert.equal(job.result.warnSkipped, true);
    assert.equal((await ludock([...stop, "--warn"])).id, job.id);
    await assert.rejects(ludock(stop), refused("IDEMPOTENCY_CONFLICT"));
  });

  test("retrying a backup by name still restores the original files", async t => {
    const { dir, ludock } = await instance(t);
    const { id } = await ludock(["servers", "show", "valheim"]);
    const marker = join(dir, "docker", "data", "valheim", "world.txt");
    writeFileSync(marker, "before");
    const backup = server => ["backups", "create", server, "--yes", "--key", "baseline"];
    const job = await ludock([...backup(id), "--wait"]);
    writeFileSync(marker, "after");
    const again = await ludock(backup("valheim"));
    assert.equal(again.id, job.id);
    for (const folder of [["files", "list", id], ["backups", "browse", id, job.result.backupId]]) {
      const first = await ludock([...folder, "--limit", "1"]);
      assert.ok(first.total > 1);
      assert.equal(first.items.length, 1);
    }
    const restore = ["backups", "restore", id, job.result.backupId, "--yes", "--wait"];
    await assert.rejects(ludock(restore), error => error.code === 2 && error.stderr.includes("--confirm"));
    assert.equal(readFileSync(marker, "utf8"), "after");
    const { result } = await ludock([...restore, "--confirm", "valheim"]);
    assert.equal(result.restoredBackupId, job.result.backupId);
    assert.ok(result.safetyBackupId);
    assert.equal(readFileSync(marker, "utf8"), "before");

    // Lists tell servers with the same name apart by their containers.
    await ludock(["servers", "name", id, "Survival"]);
    const shown = "Survival (valheim)";
    await ludock(["backups", "restore", shown, job.result.backupId, "--confirm", shown, "--yes", "--wait"]);
    await ludock(["servers", "update", shown, "--skip-backup", "--recreate", "--confirm", "Survival", "--yes", "--wait"]);
    assert.ok(existsSync(join(dir, "admin.session")));
    await ludock(["logout"]);
    assert.ok(!existsSync(join(dir, "admin.session")));
  });
});

test("serve refuses beta data and keeps explaining why without changing it", async t => {
  const bin = process.env.LUDOCK_E2E_BIN;
  const dir = mkdtempSync(join(bin, "..", "beta-"));
  const database = join(dir, "ludock.db");
  // A 0.6 beta's marker with a version that 1.0 also used.
  const beta = new DatabaseSync(database);
  beta.exec("CREATE TABLE users (id TEXT PRIMARY KEY); PRAGMA application_id = 1279542091; PRAGMA user_version = 1;");
  beta.close();
  const before = readFileSync(database);
  const probe = createServer().listen(0, "127.0.0.1");
  await once(probe, "listening");
  const address = "127.0.0.1:" + probe.address().port;
  probe.close();
  const ludock = spawn(join(bin, "ludock"), ["serve"], {
    env: { ...process.env, LUDOCK_LISTEN: address, LUDOCK_DATA_DIR: dir, LUDOCK_DOCKER_SOCKET: join(dir, "no-docker.sock") },
    stdio: ["ignore", "pipe", "pipe"],
  });
  let log = "";
  for (const stream of [ludock.stdout, ludock.stderr]) stream.on("data", chunk => { log += chunk; });
  try {
    const read = () => fetch("http://" + address + "/");
    const response = await t.waitFor(read, wait);
    assert.equal(response.status, 503);
    const message = await response.text();
    assert.match(message, /This data is from a Ludock beta, and Ludock 1\.0 starts fresh, so it can’t use it\. Start Ludock with a new, empty data volume/);
    assert.match(message, /your game servers and your backup archives are not affected/);
    const again = await read();
    assert.equal(again.status, 503);
    assert.equal(await again.text(), message);
    assert.equal(ludock.exitCode, null);
  } finally {
    if (ludock.kill("SIGTERM")) await once(ludock, "close");
  }
  assert.equal(ludock.exitCode, 0);
  assert.equal(log.split("This data is from a Ludock beta").length, 2);
  assert.deepEqual(readFileSync(database), before);
  assert.deepEqual(readdirSync(dir), ["ludock.db"]);
});
