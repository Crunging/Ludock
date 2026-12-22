// Shared journey helpers. Every page fails its test on uncaught script
// errors; failed requests the journey expects are checked explicitly.
import { randomBytes } from "node:crypto";
import { rmSync } from "node:fs";
import { join } from "node:path";
import { test as base, expect } from "@playwright/test";
import { admin, fake, freshStack } from "../setup.mjs";

export { admin, expect, fake };

const offline = new WeakSet();
let adminAPI;

/** Lets a journey take a page offline; htmx logs the requests and event streams that fail. */
export function expectOffline(page) {
  offline.add(page);
}

function watch(page, problems) {
  // Real Docker changes the host's network when it recreates a container, so
  // Chrome drops requests in flight. It logs why just before htmx reports each.
  let dropped = 0;
  page.on("pageerror", (error) => problems.push(String(error)));
  page.on("console", (message) => {
    if (message.type() !== "error") return;
    // Browsers log failed responses; journeys assert on the page instead.
    if (/Failed to load resource/.test(message.text())) {
      if (/net::ERR_NETWORK_CHANGED/.test(message.text())) dropped++;
      return;
    }
    if (dropped && /^htmx: htmx:error: Failed to fetch/.test(message.text())) {
      dropped--;
      return;
    }
    if (offline.has(page) && /^htmx: htmx:(sse:)?error: /.test(message.text())) return;
    problems.push(message.text());
  });
  // Ludock asks in its own dialogs; a browser dialog is a regression.
  page.on("dialog", (dialog) => {
    problems.push(`browser ${dialog.type()} dialog: ${dialog.message()}`);
    dialog.dismiss();
  });
  return page;
}

export const test = base.extend({
  // The dashboard adds servers in beforeAll. Container journeys supply their own URL.
  _stack: [async ({}, use, info) => {
    if (!process.env.LUDOCK_E2E_BIN) return use();
    const stack = await freshStack(info.parallelIndex, { worker: true });
    Object.assign(process.env, stack.env);
    adminAPI = stack.api;
    try {
      await use();
    } finally {
      await stack.stop();
    }
  }, { scope: "worker", auto: true, timeout: 60_000 }],
  baseURL: async ({ baseURL }, use) => use(process.env.LUDOCK_E2E_URL || baseURL),
  page: async ({ page }, use) => {
    const problems = [];
    page.context().on("page", (tab) => watch(tab, problems));
    await use(watch(page, problems));
    expect(problems, "browser errors").toEqual([]);
  },
  ownServer: async ({}, use) => {
    const server = await addServer();
    try {
      await use(server);
    } finally {
      await server.remove();
    }
  },
  stoppedServer: async ({ ownServer }, use) => {
    await dockerAction(ownServer.container, "stop");
    await use(ownServer);
  },
  // session(options) opens another browser profile, such as a second user or
  // device, with the same checks as page.
  session: async ({ browser }, use) => {
    const problems = [];
    const contexts = [];
    await use(async (options = {}) => {
      const context = await browser.newContext(options);
      contexts.push(context);
      return watch(await context.newPage(), problems);
    });
    for (const context of contexts) await context.close();
    expect(problems, "browser errors").toEqual([]);
  },
});

/** Journeys in a file run as the setup administrator. */
export function asAdmin() {
  test.use({ storageState: async ({}, use) => use(process.env.LUDOCK_E2E_ADMIN_STATE) });
}

export async function signIn(page, username, password) {
  await page.goto("/login");
  await page.getByLabel("Username").fill(username);
  await page.getByLabel("Password", { exact: true }).fill(password);
  await page.getByRole("button", { name: "Sign in" }).click();
}

export function serverRow(page, name) {
  return page.locator(".server-row", { has: page.getByRole("link", { name, exact: true }) });
}

export async function openServer(page, name) {
  await page.goto("/");
  await page.getByRole("link", { name, exact: true }).click();
  await expect(page.getByRole("heading", { level: 1, name })).toBeVisible();
}

export async function refreshOverview(page) {
  // A 304 skips the swap. A live refresh can race ours, so keep this until the overview settles.
  const url = "**/fragments/servers/*/overview";
  const reload = route => route.continue({
    headers: { ...route.request().headers(), "if-none-match": undefined },
  });
  await page.route(url, reload);
  await page.locator("#overview-live").evaluate(overview => new Promise(resolve => {
    overview.addEventListener("htmx:after:settle", function settled(event) {
      if (event.target !== overview) return;
      overview.removeEventListener("htmx:after:settle", settled);
      resolve();
    });
    document.dispatchEvent(new Event("availability-changed"));
  }));
  await page.unroute(url, reload);
}

export async function openGameConsole(page, server) {
  await page.goto("/");
  await serverRow(page, server).getByRole("link", { name: "Console" }).click();
  await expect(page.locator("[data-console-status]")).toHaveText("Connected");
}

// Successful commands request a player reading ahead of the next poll.
// See cmd/fakedocker/games.go for the fake-* commands.
export async function sendGameCommand(page, text) {
  const command = page.getByLabel("Game command");
  await command.fill(text);
  await page.getByRole("button", { name: "Send" }).click();
  await expect(command).toHaveValue("");
}

// Check the panel's submission when the CLI or Go tests already cover the result.
export async function submitTo(page, path, button) {
  const url = new URL(path, page.url()).href;
  await page.route(url, route => route.fulfill({ status: 204 }), { times: 1 });
  const [request] = await Promise.all([page.waitForRequest(url, { timeout: 5_000 }), button.click()]);
  expect(request.method()).toBe("POST");
  expect(request.headers()["x-csrf-token"]).toBeTruthy();
  return request.postDataJSON();
}

/** Waits for the operation the server's page follows to finish. */
export async function expectOperationSucceeded(page) {
  await expect(page).toHaveURL(/[?&]operation=/);
  await expect(page.locator("#selected-operation")).toContainText("Succeeded", { timeout: 45_000 });
}

export async function createBackup(page, name) {
  await page.getByRole("button", { name: "Create backup" }).click();
  await page.getByRole("dialog", { name: `Back up ${name}?` }).getByRole("button", { name: "Create backup" }).click();
  await expectOperationSucceeded(page);
}

export async function confirmLudockUpdate(page, timeout) {
  // A poll can show the outcome before Settings reloads. If the new page
  // still says Ludock is updating, it will reload again.
  const updating = page.locator("#ludock-notice [data-await-restart]");
  await Promise.all([
    page.waitForEvent("domcontentloaded", {
      predicate: async () => (await updating.count()) === 0,
      timeout,
    }),
    page.getByRole("dialog", { name: "Update Ludock?" }).getByRole("button", { name: "Update Ludock" }).click(),
    expect(updating).toContainText("Ludock is updating."),
  ]);
}

/** Changes a container behind Ludock's back, as another manager would. */
export function dockerAction(container, action) {
  return fake(`/v1.41/containers/${container}/${action}`);
}

/**
 * Adds a running Minecraft server like Survival to the fake daemon and waits
 * for Ludock to find it. Returns its name in Ludock, its container's name,
 * its image, which no other server uses, its Ludock ID and data folder, and
 * remove(), which takes it out of Ludock and then Docker, so nothing waits on
 * it as missing.
 */
export async function addServer() {
  const container = "mc-" + randomBytes(4).toString("hex");
  const name = "Realm " + container;
  const data = join(process.env.LUDOCK_E2E_DIR, "docker", "data", container);
  const server = { name, container, image: "itzg/minecraft-server:" + container, id: undefined, data };
  const unmanage = () => expect(async () => {
    await adminAPI(`/servers/${server.id}/remove`, {});
  }).toPass({ timeout: 30_000 });
  const remove = async () => {
    // Work still finishing, such as a cancelled restart, holds removal
    // back. Work a failed journey left running ends once its container
    // is gone, so a server never outlives its journey into the next.
    const removed = !server.id || await unmanage().then(() => true, () => false);
    await fake("/fake/remove", { container: server.container });
    if (!removed) await unmanage();
    rmSync(data, { recursive: true, force: true });
  };
  try {
    await fake("/fake/game", { game: "minecraft", name: container });
    await expect.poll(async () => {
      const { items } = await adminAPI("/servers");
      server.id = items.find(row => row.name === name)?.id;
      return server.id;
    }, { message: `Ludock found ${name}`, timeout: 20_000 }).toBeTruthy();
  } catch (error) {
    await remove();
    throw error;
  }
  server.remove = remove;
  return server;
}

export function createMember(username, password) {
  return adminAPI("/users", { username, password, role: "member", access: "password" });
}
