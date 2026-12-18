import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { chmodSync, existsSync, mkdtempSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { join } from "node:path";
import { DatabaseSync } from "node:sqlite";
import { after, describe, test } from "node:test";
import { cli } from "./cli.mjs";
import { admin, build, fake, freshStack } from "./setup.mjs";

if (!process.env.LUDOCK_E2E_BIN) after(build());

const wait = { interval: 100, timeout: 20_000 };
let index = 0;

const refused = code => error => error.code === 1 && JSON.parse(error.stderr).error.code === code;

async function instance(t) {
  const { env, api, stop } = await freshStack(index++);
  t.after(stop);
  const ludock = cli(env);
  await ludock(["login", admin.username, "--password-stdin"], admin.password + "\n");
  return { ludock, api, env, dir: env.LUDOCK_E2E_DIR };
}

async function game(t, gameName, port) {
  const type = gameName.toLowerCase();
  const stack = await instance(t);
  const name = type + "-test";
  await fake("/fake/game", { game: type, name }, stack.env.LUDOCK_E2E_SOCKET);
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

describe("Ludock against fake Docker", { concurrency: 3 }, () => {
  test("setup closes after the first administrator", async t => {
    const { env, stop } = await freshStack(index++, { open: true });
    t.after(stop);
    const ludock = cli(env);
    const owner = await ludock(["setup", admin.username, "--password-stdin"], admin.password + "\n");
    assert.equal(owner.role, "admin");
    // Submit the old form directly. The CLI checks setup status before it posts.
    const password = "another long password";
    const response = await fetch(env.LUDOCK_E2E_URL + "/setup", {
      method: "POST", redirect: "manual", body: new URLSearchParams({ username: "second", password, confirmation: password }),
    });
    assert.equal(response.status, 409);
    assert.deepEqual((await ludock(["users", "list"])).items.map(user => user.username), [admin.username]);
  });

  test("a friend's session sees only the shared server and follows changes to access", async t => {
    const { env, ludock } = await instance(t);
    const friend = cli(env, "friend");
    const { link } = await ludock(["sharing", "invite", "valheim", "friend", "--level", "see", "--yes"]);
    await friend(["join", "--link-stdin", "--password-stdin"], link + "\na password for the friend\n");
    const visible = async () => (await friend(["servers", "list"])).items.map(server => server.name);
    assert.deepEqual(await visible(), ["valheim"]);
    await assert.rejects(friend(["backups", "list", "valheim"]), refused("FORBIDDEN"));
    await ludock(["sharing", "remove", "valheim", "friend", "--yes"]);
    assert.deepEqual(await visible(), []);
  });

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

  test("Terraria reads names from its log after a join, kick and ban", async t => {
    const { ludock, api, server: { id, name } } = await game(t, "Terraria", 7777);
    // Commands already request another reading. Check that one without
    // sending an extra 'playing' to the game on every poll.
    const roster = names => t.waitFor(async () => {
      const { players } = await api("/servers/" + id);
      assert.equal(players.online, names.length);
      assert.deepEqual(players.names ?? [], names);
      return players;
    }, wait);
    assert.equal((await ludock(["players", "list", name])).online, 0);
    await ludock(["console", "game", name], "fake-join Ada\nfake-join Zed\n");
    const both = await roster(["Ada", "Zed"]);
    assert.doesNotMatch(JSON.stringify(both), /172\.18\.0\.1/);
    const kick = await api(`/servers/${id}/players/kick`, { player: "Zed", key: both.keys.Zed });
    assert.equal(kick.message, "Asked the game to kick Zed.");
    const one = await roster(["Ada"]);
    const ban = await api(`/servers/${id}/players/ban`, { player: "Ada", key: one.keys.Ada });
    assert.equal(ban.message, "Asked the game to ban Ada.");
    await roster([]);
  });

  test("Factorio uses its generated console password to count players and warn them about a cancelled stop", async t => {
    const { ludock, server } = await game(t, "Factorio", 34197);
    const command = text => ludock(["console", "game", server.name, "--command", text]);
    assert.equal((await ludock(["players", "list", server.name])).online, 0);
    await command("fake-join Ada");
    assert.deepEqual((await ludock(["players", "list", server.name])).names, ["Ada"]);
    assert.equal(server.canWarn, true);
    const job = await ludock(["servers", "stop", server.name, "--warn", "--yes"]);
    const phase = value => t.waitFor(async () => {
      assert.equal((await ludock(["activity", "show", job.id])).phase, value);
    }, wait);
    await phase("warning");
    await ludock(["activity", "cancel", job.id, "--yes"]);
    await phase("cancelled");
    assert.equal((await command("fake-said")).trim(), "Said: Server shutting down in 1 minute. | Server shutdown cancelled.");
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
