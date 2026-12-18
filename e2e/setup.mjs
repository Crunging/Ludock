import { spawn, execFileSync } from "node:child_process";
import { createWriteStream, mkdirSync, mkdtempSync, statfsSync, writeFileSync, rmSync } from "node:fs";
import { request } from "node:http";
import { homedir, tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";

const port = Number(process.env.LUDOCK_E2E_PORT || 0);
const root = resolve(import.meta.dirname, "..");
export const admin = { username: "admin", password: "correct horse battery staple" };
const setupCode = "e2e-setup-code-0123456789abcdef-0123";

const exited = (child) => child.exitCode !== null || child.signalCode !== null || child.failed;

async function waitFor(check, what, child, timeout = 30_000) {
  const deadline = Date.now() + timeout;
  for (;;) {
    if (exited(child)) {
      throw new Error(`${child.log} exited while waiting for ${what}:\n${child.lines.join("")}`);
    }
    try {
      const result = await check();
      if (result) return result;
    } catch {
      // Not ready yet.
    }
    if (Date.now() > deadline) throw new Error(`Timed out waiting for ${what}:\n${child.lines.join("")}`);
    await new Promise((done) => setTimeout(done, 20));
  }
}

// Backups keep 5 GiB free in their folder and refuse to run below it, so
// stacks live in the temporary folder only when it has room to spare, as a
// small memory-backed /tmp often doesn't.
const room = 8 * 1024 ** 3;
function free(path) {
  try {
    const stat = statfsSync(path);
    return stat.bavail * stat.bsize;
  } catch {
    return 0;
  }
}
function scratch() {
  if (free(tmpdir()) >= room) return tmpdir();
  const cache = join(process.env.XDG_CACHE_HOME || join(homedir(), ".cache"), "ludock-e2e");
  mkdirSync(cache, { recursive: true });
  return free(cache) > free(tmpdir()) ? cache : tmpdir();
}

export function fake(path, query, socketPath = process.env.LUDOCK_E2E_SOCKET) {
  if (!socketPath) throw new Error("Fake Docker has not started");
  return new Promise((resolve, reject) => {
    const call = request({ socketPath, method: "POST",
      path: query ? path + "?" + new URLSearchParams(query) : path }, (response) => {
      response.on("error", reject);
      response.resume();
      // Docker returns 304 when a game is already started or stopped.
      if (response.statusCode >= 400) return reject(new Error(`Fake Docker returned ${response.statusCode} for ${path}`));
      response.on("end", resolve);
    });
    call.on("error", reject);
    call.end();
  });
}

function start(command, args, env, log, file) {
  const child = spawn(command, args, { env: { ...process.env, ...env }, stdio: ["ignore", "pipe", "pipe"] });
  const lines = [];
  Object.assign(child, { lines, log });
  // A command that can't start never exits; its error is its output.
  child.on("error", (error) => {
    lines.push(String(error));
    child.failed = true;
  });
  const saved = file && createWriteStream(file);
  if (saved) child.once("close", () => saved.end());
  for (const stream of [child.stdout, child.stderr]) {
    stream.on("data", (chunk) => {
      lines.push(chunk.toString());
      saved?.write(chunk);
      if (process.env.LUDOCK_E2E_LOGS) process.stdout.write(`[${log}] ${chunk}`);
    });
  }
  child.on("exit", (code) => {
    if (code && !child.stopping) console.error(`${log} exited with ${code}:\n${lines.join("")}`);
  });
  return child;
}

// "open" leaves setup to the test. "found" simulates a mount at /backups-copy.
async function startStack(dir, initialPort, children, { found, open, game }) {
  const bin = process.env.LUDOCK_E2E_BIN;
  const dockerDir = join(dir, "docker");
  // Backups go to the first root; the backups journey chooses the second
  // for second copies.
  const backups = join(dir, "backups") + ":" + join(dir, "copies");
  const mounted = found ? backups + ":" + join(dir, "found") : backups;
  const fixture = [];
  if (game) {
    const path = join(dir, "fixture.json");
    writeFileSync(path, JSON.stringify(game));
    fixture.push("-game-fixture", path);
  }
  const fake = start(join(bin, "fakedocker"), [...fixture, "-dir", dockerDir, "-backups", mounted, "-data", join(dir, "data")], {}, "fakedocker");
  children.push(fake);
  // The daemon prints its socket after seeding. Long paths make it switch to /tmp.
  const socket = await waitFor(() => fake.lines.join("").match(/^(\/.+\.sock)\n/m)?.[1],
    "fake Docker to finish seeding", fake);

  const launch = async (listen) => {
    const ludock = start(join(bin, "ludock"), ["serve"], {
      LUDOCK_LISTEN: `127.0.0.1:${listen}`,
      LUDOCK_DATA_DIR: join(dir, "data"),
      LUDOCK_DOCKER_SOCKET: socket,
      LUDOCK_SETUP_CODE: open ? undefined : setupCode,
      LUDOCK_SELF_CONTAINER: "ludock-dev",
      // Outside the fake container it stands for, Ludock proves it by its data.
      LUDOCK_DEV_SELF_PROOF: "1",
      LUDOCK_BACKUP_ROOTS: backups,
      LUDOCK_HELPER_IMAGE: "ghcr.io/crunging/ludock@sha256:" + "ab".repeat(32),
      // Its default level logs the address it listens on, which this reads.
      LUDOCK_LOG_LEVEL: "",
      ...(found ? { LUDOCK_DEV_COPY_ROOT: join(dir, "found") } : {}),
    }, "ludock", join(dir, "ludock.log"));
    children.push(ludock);
    // The port this Ludock bound, from its own log, so nothing else that
    // answers on a port can stand in for it.
    const port = await waitFor(() => ludock.lines.join("").match(/Ludock listening.*?localhost:(\d+)"/)?.[1],
      "Ludock to listen", ludock);
    const url = `http://127.0.0.1:${port}`;
    await waitFor(async () => (await fetch(`${url}/api/v1/health`)).ok, "Ludock's health check", ludock);
    return { ludock, url, port };
  };
  let running = await launch(initialPort);
  const baseURL = running.url;
  const restart = async () => {
    await stopStack([running.ludock]);
    children.splice(children.indexOf(running.ludock), 1);
    running = await launch(running.port);
  };

  const state = join(dir, "admin.json");
  const env = { LUDOCK_E2E_URL: baseURL, LUDOCK_E2E_ADMIN_STATE: state, LUDOCK_E2E_DIR: dir, LUDOCK_E2E_SOCKET: socket };
  if (open) return { env, restart };
  const headers = { Origin: baseURL };
  const call = (path, form) => fetch(baseURL + "/api/v1" + path, {
    method: form ? "POST" : "GET", redirect: "error", headers, body: form && new URLSearchParams(form),
  });
  const api = async (path, form) => {
    const response = await call(path, form);
    const result = await response.json();
    if (!response.ok) throw new Error(`${path}: ${response.status} ${result.error?.code}`);
    return result;
  };
  const setupResponse = await call("/setup", { bootstrapCode: setupCode, ...admin, confirmation: admin.password });
  if (!setupResponse.ok) throw new Error(`Setup failed with ${setupResponse.status}`);
  await setupResponse.body.cancel();
  const cookie = setupResponse.headers.getSetCookie().find((value) => value.startsWith("ludock_session="));
  const csrf = setupResponse.headers.get("X-CSRF-Token");
  if (!cookie || !csrf) throw new Error("Setup returned no session");
  headers.Cookie = cookie.split(";")[0];
  headers["X-CSRF-Token"] = csrf;
  const token = headers.Cookie.split("=")[1];
  writeFileSync(state, JSON.stringify({ cookies: [{ name: "ludock_session", value: token, domain: "127.0.0.1", path: "/",
    expires: -1, httpOnly: true, secure: false, sameSite: "Strict" }], origins: [] }));
  return { env, restart, api };
}

// stopStack stops Ludock before the fake daemon, which it may still need
// to finish its work.
async function stopStack(children) {
  for (const child of children.toReversed()) {
    child.stopping = true;
    child.kill("SIGTERM");
    await new Promise((done) => (exited(child) ? done() : child.once("exit", done)));
  }
}

export async function freshStack(index, { worker = false, ...options } = {}) {
  // Global teardown also clears the data of a worker that crashed.
  const dir = mkdtempSync(join(dirname(process.env.LUDOCK_E2E_BIN), "s"));
  const children = [];
  // A timed-out hook can abandon setup before it gets a teardown function.
  const kill = () => children.forEach((child) => child.kill("SIGTERM"));
  process.once("exit", kill);
  const stop = async () => {
    await stopStack(children);
    process.off("exit", kill);
    if (!process.env.LUDOCK_E2E_KEEP) rmSync(dir, { recursive: true, force: true });
  };
  try {
    // Worker and journey stacks can coexist when the caller sets a base port.
    const listen = port && port + index + (worker ? 0 : 50);
    return { ...await startStack(dir, listen, children, options), stop };
  } catch (error) {
    await stop();
    throw error;
  }
}

export function build({ gameParity = false } = {}) {
  const dir = mkdtempSync(join(scratch(), "ludock-e2e-"));
  const bin = join(dir, "bin");
  const env = { ...process.env, CGO_ENABLED: "0" };
  const flags = gameParity ? "-s -w -X main.fakeGameParity=true" : "-s -w";
  const args = ["build", "-ldflags=" + flags, "-o", bin + "/", "./cmd/ludock", "./cmd/fakedocker"];
  if (gameParity) args.push("./e2e/parity/commands");
  execFileSync("go", args, { cwd: root, env, stdio: "inherit" });

  process.env.LUDOCK_E2E_BIN = bin;
  return () => {
    if (!process.env.LUDOCK_E2E_KEEP) rmSync(dir, { recursive: true, force: true });
  };
}

export default function setup({ projects }) {
  if (process.env.LUDOCK_E2E_BIN) return;
  return build({ gameParity: projects.some(project => project.name === "game-parity") });
}
