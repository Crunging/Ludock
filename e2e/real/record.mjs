import { once } from "node:events";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { chromium, expect } from "@playwright/test";
import { admin, signIn } from "../journeys/fixtures.mjs";
import { beginTrace, compare, record } from "../parity/record.mjs";
import { parityGames as games } from "./games.mjs";
import { deploy, diagnostics, down, reserveRecording, startBot } from "./rig.mjs";

const [name, output, commandsBin] = process.argv.slice(2);
if (!Object.hasOwn(games, name) || !output || !commandsBin) throw new Error("usage: node real/record.mjs GAME OUTPUT COMMANDS_BINARY");
if (process.env.LUDOCK_DOCKER_E2E !== "disposable-daemon") throw new Error("a disposable daemon is required");
const line = beginTrace(output, name);
const clients = new Map();
const bot = games[name].bot && {
  async join(who) {
    const previous = clients.get(who);
    if (previous) await expect.poll(() => previous.closed, { timeout: 30_000 }).toBe(true);
    const child = startBot(name, who, ["ignore", "pipe", "pipe"]);
    const client = { child, output: "", closed: false };
    clients.set(who, client);
    for (const stream of [child.stdout, child.stderr]) stream.on("data", data => {
      client.output = (client.output + data.toString()).slice(-64_000);
      process.stdout.write(data);
    });
    child.on("close", () => client.closed = true);
    await expect.poll(() => /\bjoined(?: at .*|\s*)$/m.test(client.output) || client.closed, { timeout: 120_000 }).toBe(true);
    if (client.closed) throw new Error(who + " disconnected before joining: " + client.output);
  },
  async heard(who, message) {
    const client = clients.get(who);
    await expect.poll(() => client.output, { timeout: 30_000 }).toContain(message);
    return who + ": " + message;
  },
};

let browser;
let reserved = false;
function reportFailure() {
  console.error("Observed trace so far:\n" + readFileSync(output, "utf8"));
  if (reserved) diagnostics(name);
}
try {
  reserveRecording(name);
  reserved = true;
  const { observer, ready } = await deploy(name, { recording: true });
  browser = await chromium.launch();
  const context = await browser.newContext({ baseURL: "http://127.0.0.1:3000" });
  context.setDefaultTimeout(30_000);
  const page = await context.newPage();
  await signIn(page, admin.username, admin.password);
  await record({ page, line, observer, ready, bot, commandsBin: resolve(commandsBin), fixtureDir: resolve(process.env.LUDOCK_RIG_DIR) });
  compare(output, name);
} catch (error) {
  reportFailure();
  throw error;
} finally {
  await browser?.close();
  for (const { child, closed } of clients.values()) {
    if (!closed) {
      const stopped = once(child, "close");
      child.kill("SIGKILL");
      await stopped;
    }
  }
  if (reserved) {
    try { down(true); }
    catch (error) { reportFailure(); throw error; }
  }
}
