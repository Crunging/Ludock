// Deploys the image under test with compose.yaml plus a test override, starts
// a small Compose game stack, and completes first-administrator setup.
import { execFileSync, spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, realpathSync, writeFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { request } from "@playwright/test";
import { admin, asAdmin, test } from "./journeys/fixtures.mjs";

const root = resolve(import.meta.dirname, "..");
const image = process.env.LUDOCK_TEST_IMAGE || "ludock:test";
export const ludockImage = image;
// The same build reporting another version, for Ludock updating itself.
export const nextImage = process.env.LUDOCK_TEST_NEXT_IMAGE;
// That build with a health check that never passes.
export const unhealthyImage = process.env.LUDOCK_TEST_UNHEALTHY_IMAGE;
// Reuse the built image's Alpine shell. The lifecycle journeys push this tag
// to their local registry so a game update doesn't depend on Docker Hub.
export const gameImage = "localhost:5000/ludocktest-game:e2e";
const setupCode = "docker-e2e-setup-code-0123456789abcdef";

export function docker(...args) {
  return execFileSync("docker", args, { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] }).trim();
}

// The Compose commands and stack that setup started, for the journeys.
export const ludock = () => JSON.parse(process.env.LUDOCK_DOCKER_LUDOCK);
export const game = () => JSON.parse(process.env.LUDOCK_DOCKER_GAME);
export const stack = () => process.env.LUDOCK_DOCKER_STACK;
export const gameContainer = () => docker(...game(), "ps", "--quiet", "game");
export const healthy = async () => (await fetch(new URL("/api/v1/health", process.env.LUDOCK_E2E_URL),
  { signal: AbortSignal.timeout(3_000) }).catch(() => ({ ok: false }))).ok;

export function asContainerAdmin() {
  asAdmin();
  test.afterEach(async ({}, result) => {
    // A later journey can replace this Ludock container and its logs.
    if (result.status !== result.expectedStatus) {
      spawnSync("docker", [...ludock(), "logs", "--no-color", "ludock"], { stdio: "inherit" });
    }
  });
}

async function waitFor(check, what, timeout = 90_000) {
  const deadline = Date.now() + timeout;
  for (;;) {
    try {
      if (await check()) return;
    } catch {
      // Not ready yet.
    }
    if (Date.now() > deadline) throw new Error(`Timed out waiting for ${what}`);
    await new Promise((done) => setTimeout(done, 500));
  }
}

export default async function setup({ projects }) {
  if (process.env.LUDOCK_DOCKER_E2E !== "disposable-daemon") {
    throw new Error("Set LUDOCK_DOCKER_E2E=disposable-daemon to confirm this Docker daemon runs no real game servers.");
  }
  const { baseURL } = projects[0].use;
  process.env.LUDOCK_E2E_URL = baseURL;
  const host = process.env.DOCKER_HOST;
  if (host && !host.startsWith("unix:///")) throw new Error("The container journeys need a local Unix socket.");
  const dir = realpathSync(mkdtempSync(join(process.env.RUNNER_TEMP || tmpdir(), "ludock-docker-e2e-")));
  const stack = join(dir, "stacks", "game");
  mkdirSync(join(stack, "data"), { recursive: true });
  writeFileSync(join(stack, "data", "server.properties"), "motd=Hello from the container test\n");
  docker("tag", image, gameImage);
  writeFileSync(join(stack, "compose.yaml"), `services:
  game:
    image: ${gameImage}
    entrypoint: []
    # Ludock refuses backups of servers that need forced termination.
    command: ["sh", "-c", "trap 'exit 0' TERM; mkdir -p /data/world; while true; do echo tick $$(date +%s); sleep 2 & wait $$!; done"]
    # Like most game images, it reports its health: Ludock shows it starting
    # until it passes, and an update waits for the replacement to pass.
    healthcheck:
      test: ["CMD", "test", "-d", "/data/world"]
      interval: 1s
    labels:
      ludock.enable: "true"
      ludock.name: Test Game
      ludock.files: /data
    volumes:
      - ./data:/data
      # An unnamed volume, whose data an update must keep.
      - /state
`);
  const override = join(dir, "compose.override.yaml");
  writeFileSync(override, `services:
  ludock:
    image: ${image}
    pull_policy: never
    ports: !override
      - "127.0.0.1:3000:3000"
    environment:
      LUDOCK_SETUP_CODE: ${setupCode}
${host ? `    volumes:
      - type: bind
        source: ${JSON.stringify(host.slice("unix://".length))}
        target: /var/run/docker.sock
        read_only: true
        bind:
          create_host_path: false` : ""}
`);
  const ludock = ["compose", "--project-name", "ludocktest-e2e-ludock", "-f", join(root, "compose.yaml"), "-f", override];
  const game = ["compose", "--project-name", "ludocktest-e2e-game", "--project-directory", stack, "-f", join(stack, "compose.yaml")];
  docker(...game, "up", "-d");
  docker(...ludock, "up", "-d");
  process.env.LUDOCK_DOCKER_LUDOCK = JSON.stringify(ludock);
  process.env.LUDOCK_DOCKER_GAME = JSON.stringify(game);
  process.env.LUDOCK_DOCKER_STACK = stack;

  await waitFor(healthy, `Ludock's health check at ${baseURL}`);
  const state = join(dir, "admin.json");
  const api = await request.newContext({ baseURL });
  try {
    const response = await api.post("/setup", { maxRedirects: 0, headers: { Origin: baseURL },
      form: { bootstrapCode: setupCode, username: admin.username, password: admin.password, confirmation: admin.password } });
    if (response.status() !== 303) throw new Error(`Setup failed with ${response.status()} ${response.statusText()}`);
    await api.storageState({ path: state });
  } finally {
    await api.dispose();
  }
  process.env.LUDOCK_E2E_ADMIN_STATE = state;

  return async () => {
    if (process.env.LUDOCK_E2E_LOGS) spawnSync("docker", [...ludock, "logs", "--no-color", "ludock"], { stdio: "inherit" });
    // An update hands the unnamed /state volume over by name, so down -v
    // leaves it behind.
    let volumes = [];
    try {
      const containers = docker(...game, "ps", "--all", "--quiet").split("\n").filter(Boolean);
      if (containers.length) {
        volumes = docker("inspect", "--format", "{{range .Mounts}}{{if eq .Type \"volume\"}}{{.Name}} {{end}}{{end}}",
          ...containers).split(/\s+/).filter(Boolean);
      }
    } catch (error) {
      console.error(String(error));
    }
    for (const project of [ludock, game]) {
      try {
        docker(...project, "down", "--volumes", "--remove-orphans", "--timeout", "5");
      } catch (error) {
        console.error(String(error));
      }
    }
    if (volumes.length) {
      try {
        docker("volume", "rm", "--force", ...volumes);
      } catch (error) {
        console.error(String(error));
      }
    }
    rmSync(dir, { recursive: true, force: true });
  };
}
