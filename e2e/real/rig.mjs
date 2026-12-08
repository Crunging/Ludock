// The real-game rig: Ludock from the local image beside one real game server, as
// an owner would run them, with a headless Minecraft player. It runs only
// against a disposable Docker daemon (including a hosted CI runner). See docs/DEVELOPMENT.md.
//
//   node real/rig.mjs up [GAME]    start Ludock and a game from real/games.mjs (minecraft)
//   node real/rig.mjs remove GAME  remove that game's containers, volumes, network, and data
//   node real/rig.mjs bot NAME     join the Minecraft or Terraria server as NAME and log what the player sees
//   node real/rig.mjs down         remove every container, volume, and network the rig made
import { execFileSync, spawn } from "node:child_process";
import { pathToFileURL } from "node:url";
import { existsSync, mkdirSync, readdirSync, rmdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { admin } from "../journeys/fixtures.mjs";
import { games } from "./games.mjs";

const root = resolve(import.meta.dirname, "../..");
const dir = resolve(process.env.LUDOCK_RIG_DIR || join(tmpdir(), "ludock-real-rig"));
const image = process.env.LUDOCK_TEST_IMAGE || "ludock:test";
const setupCode = "real-rig-setup-code-0123456789abcdef0123";
const marker = ".ludock-real-rig";
const ludock = ["compose", "--project-name", "ludocktest-ludock", "-f", join(root, "compose.yaml"), "-f", join(dir, "ludock.override.yaml")];
const project = (game) => ["compose", "--project-name", `ludocktest-${game}`, "--project-directory", join(dir, game),
  "-f", join(dir, game, "compose.yaml")];
// The games up started, which down and remove take apart.
const started = () => Object.keys(games).filter((game) => existsSync(join(dir, game, "compose.yaml")));

// Games print a lot while they start, such as world generation progress.
const runDocker = (args, timeout) => execFileSync("docker", args,
  { encoding: "utf8", stdio: ["ignore", "pipe", "inherit"], maxBuffer: 1 << 28, timeout });
const dockerOutput = (...args) => runDocker(args);
const docker = (...args) => dockerOutput(...args).trim();

async function waitFor(check, what, timeout) {
  const deadline = Date.now() + timeout;
  let cause;
  while (Date.now() < deadline) {
    try {
      if (await check()) return;
    } catch (error) { cause = error; }
    await new Promise((done) => setTimeout(done, 2000));
  }
  throw new Error(`timed out waiting for ${what}`, { cause });
}

function confirmDaemon() {
  if (process.env.LUDOCK_DOCKER_E2E !== "disposable-daemon") {
    throw new Error("Set LUDOCK_DOCKER_E2E=disposable-daemon to confirm this Docker daemon runs no real game servers.");
  }
}

function gameNamed(name) {
  if (!Object.hasOwn(games, name)) throw new Error(`unknown game ${name}; real/games.mjs has ${Object.keys(games).join(", ")}`);
  return games[name];
}

// A recording starts from an unused directory and unused Compose projects.
// This also keeps a failed deployment's cleanup away from a manual rig.
export function reserveRecording(name) {
  confirmDaemon();
  gameNamed(name);
  if (!process.env.LUDOCK_RIG_DIR) throw new Error("a new LUDOCK_RIG_DIR is required for recording");
  for (const project of ["ludocktest-ludock", "ludocktest-" + name]) {
    const label = "label=com.docker.compose.project=" + project;
    for (const args of [["ps", "-aq"], ["volume", "ls", "-q"], ["network", "ls", "-q"]]) {
      if (docker(...args, "--filter", label)) throw new Error(project + " is already in use");
    }
  }
  mkdirSync(dir);
}

export async function deploy(name, { recording = false } = {}) {
  confirmDaemon();
  const game = gameNamed(name);
  if (game.licence && process.env[game.licence.env] !== "TRUE") {
    throw new Error(`Set ${game.licence.env}=TRUE to accept ${game.licence.terms} for the test servers.`);
  }
  if (existsSync(dir) && !existsSync(join(dir, marker)) && readdirSync(dir).length) {
    throw new Error(`${dir} isn't empty; set LUDOCK_RIG_DIR to a new folder.`);
  }
  const others = started().filter((other) => other !== name);
  if (others.length) throw new Error(`${others.join(", ")} is up; run node real/rig.mjs remove ${others[0]} first.`);
  mkdirSync(join(dir, name, "data"), { recursive: true });
  // down removes only a folder that up made.
  writeFileSync(join(dir, marker), "");
  // Every port is published on loopback only.
  writeFileSync(join(dir, "ludock.override.yaml"), `services:
  ludock:
    image: ${image}
    pull_policy: never
    ports: !override
      - "127.0.0.1:3000:3000"
    environment:
      LUDOCK_SETUP_CODE: ${setupCode}
    volumes:
      # A named volume, since the rig folder may be kept in memory.
      - backups-copy:/backups-copy
volumes:
  backups-copy:
`);
  const service = { restart: "unless-stopped", ...game.service,
    ports: game.service.ports.map((port) => `127.0.0.1:${port}`),
    volumes: [...(game.data ? [`./data:${game.data}`] : []), ...(game.service.volumes || [])] };
  // Named volumes, such as a game's own install, live on Docker's disk; the
  // scratch folder may be kept in memory.
  const named = service.volumes.map((volume) => volume.split(":")[0]).filter((source) => !/^[./]/.test(source));
  // Compose reads JSON as YAML.
  writeFileSync(join(dir, name, "compose.yaml"), JSON.stringify({ services: { [name]: service },
    volumes: Object.fromEntries(named.map((volume) => [volume, {}])) }, null, 2));
  let launched = Date.now();
  const coldLimit = recording ? 600_000 : undefined;
  runDocker([...project(name), "up", "-d"], coldLimit);
  runDocker([...ludock, "up", "-d"], recording ? Math.max(1, coldLimit - (Date.now() - launched)) : undefined);

  await waitFor(async () => (await fetch("http://127.0.0.1:3000/api/v1/health")).ok, "Ludock", 90_000);
  const response = await fetch("http://127.0.0.1:3000/setup", {
    method: "POST", redirect: "manual",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({ bootstrapCode: setupCode, username: admin.username, password: admin.password, confirmation: admin.password }),
  });
  if (response.status !== 303) {
    if (recording) throw new Error("Initial Ludock setup returned HTTP " + response.status);
    console.log("Setup was already done, or failed with", response.status);
  }
  const container = docker(...project(name), "ps", "--all", "--quiet", name);
  if (!container) throw new Error("Compose did not return a game container");
  const imageID = docker("inspect", "--format", "{{.Image}}", container);
  console.log(name, docker("image", "inspect", "--format", "{{json .RepoDigests}} {{.Size}} bytes", imageID));
  const observer = {
    state: async () => JSON.parse(docker("inspect", "--format", "{{json .State}}", container)),
    logs: async since => dockerOutput(...project(name), "logs", "--no-color", "--no-log-prefix", "--tail=2000",
      ...(since ? ["--since", new Date(since).toISOString()] : []), name),
  };
  const ready = async () => {
    const start = launched || Date.now();
    const limit = recording ? 600_000 : game.timeout || 900_000;
    await waitFor(async () => {
      const state = await observer.state();
      if (!state.Running || state.Restarting) return false;
      if (game.ready === "healthy") return state.Health?.Status === "healthy";
      if (recording && state.Health?.Status === "starting") return false;
      // On a restart, the previous process's ready line is still in the log.
      return game.ready.test(await observer.logs(Date.parse(state.StartedAt)));
    }, name + " to accept players", limit - (Date.now() - start));
    console.log(name, launched ? "cold start" : "ready after restart", Math.round((Date.now() - start) / 1000) + "s");
    launched = 0;
  };
  return { observer, ready };
}

async function up() {
  const name = process.argv[3] || "minecraft";
  const { ready } = await deploy(name);
  await ready();
  console.log(`Ludock: http://127.0.0.1:3000 (${admin.username} / ${admin.password})
${name}: ready, data in ${join(dir, name, "data")}`);
}

// removeHelpers removes the file, backup, and console helpers the rig's
// Ludock started from its image, which may still hold a game's volumes.
function removeHelpers(names) {
  const projects = ["ludock", ...names].map(name => "ludocktest-" + name);
  const owners = projects.flatMap(project => docker("ps", "--all", "--quiet", "--no-trunc",
    "--filter", "label=com.docker.compose.project=" + project).split("\n")).filter(Boolean);
  const helpers = docker("ps", "--all", "--quiet", "--filter", "label=ludock.internal", "--filter", `ancestor=${image}`);
  for (const helper of helpers ? helpers.split("\n") : []) {
    try {
      const linked = docker("inspect", "--format", "{{.HostConfig.NetworkMode}}", helper);
      const mounts = JSON.parse(docker("inspect", "--format", "{{json .Mounts}}", helper)) || [];
      if (owners.some(id => linked === "container:" + id) || mounts.some(m =>
        m.Source?.startsWith(dir + "/") || projects.some(project => m.Name?.startsWith(project + "_")))) {
        docker("rm", "--force", "--volumes", helper);
      }
    } catch (error) {
      // Ludock removes its own helpers, so one can be gone by now. Any
      // other failure stops the teardown before game data is removed.
      if (docker("ps", "--all", "--quiet", "--filter", `id=${helper}`)) throw error;
    }
  }
}

// remove takes one game apart, so another can start beside the same Ludock.
function remove() {
  confirmDaemon();
  const name = process.argv[3];
  gameNamed(name);
  if (!existsSync(join(dir, marker)) || !started().includes(name)) throw new Error(`${name} isn't up in ${dir}.`);
  removeHelpers([name]);
  // A failed teardown stops here, before any game data is removed.
  docker(...project(name), "down", "--volumes", "--remove-orphans", "--timeout", "60");
  clear([name]);
}

// clear removes folders the rig made. Game data written by the containers
// belongs to their users, so a container removes it.
function clear(names) {
  const made = names.filter((name) => existsSync(join(dir, name)));
  if (made.length) docker("run", "--rm", "--network", "none", "--volume", `${dir}:/rig`, "alpine:3", "rm", "-rf",
    ...made.map((name) => `/rig/${name}`));
}

export function startBot(game, who, stdio) {
  const script = gameNamed(game).bot;
  if (!script) throw new Error("no headless player for " + game);
  const args = [join(import.meta.dirname, script), who];
  let env = process.env;
  if (script === "bot.mjs") {
    const modules = join(dir, "bot");
    if (!existsSync(join(modules, "node_modules", "mineflayer"))) {
      mkdirSync(modules, { recursive: true });
      execFileSync("npm", ["install", "--prefix", modules, "--no-save", "--no-audit", "--no-fund", "mineflayer@4.39.0"], { stdio: "inherit" });
    }
    args.push(games[game].service.environment.VERSION);
    env = { ...env, NODE_PATH: join(modules, "node_modules") };
  }
  return spawn(process.execPath, args, { stdio, env });
}

function bot() {
  const child = startBot(started()[0], process.argv[3] || "RigBot", "inherit");
  child.on("exit", code => process.exitCode = code ?? 1);
}

export function diagnostics(name) {
  confirmDaemon();
  if (!existsSync(join(dir, marker))) return;
  for (const [label, compose] of [["Ludock", ludock], [name, project(name)]]) {
    try {
      const lines = docker(...compose, "logs", "--no-color", "--tail=2000").split("\n");
      console.error(label + " log\n" + lines.map(line =>
        /password|secret|token|bootstrap|setup code|steam (?:login|auth) ticket/i.test(line) ? "[credential line omitted]" : line).join("\n"));
    } catch (error) { console.error("Could not read", label, "log:", error.message); }
  }
}

export function down(optional = false) {
  confirmDaemon();
  if (optional && !existsSync(join(dir, marker))) return;
  if (!existsSync(join(dir, marker))) throw new Error(`${dir} wasn't made by real/rig.mjs up; leaving it alone.`);
  // A failed teardown stops here, before any game data is removed.
  const names = started();
  docker(...ludock, "down", "--volumes", "--remove-orphans", "--timeout", "30");
  removeHelpers(names);
  for (const name of names) docker(...project(name), "down", "--volumes", "--remove-orphans", "--timeout", "60");
  clear([...names, "bot", "ludock.override.yaml"]);
  rmSync(join(dir, marker));
  try {
    rmdirSync(dir);
  } catch {
    // Not empty: it holds files the rig didn't make.
  }
  console.log("Removed the rig. Images stay; remove them with docker image rm if you pulled them for it.");
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  const command = { up, remove, bot, down }[process.argv[2]];
  if (!command) throw new Error("usage: node real/rig.mjs up [GAME] | remove GAME | bot [NAME] | down");
  await command();
}
