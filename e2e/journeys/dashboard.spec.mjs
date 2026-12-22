import { test, expect, asAdmin, serverRow, openServer, addServer, fake } from "./fixtures.mjs";

asAdmin();

// Four servers of its own beside the stack's four make a list long enough
// to filter, which a shorter one isn't.
let extra = [];
test.beforeAll(async () => {
  extra = await Promise.all([1, 2, 3, 4].map(() => addServer()));
});
test.afterAll(async () => {
  await Promise.all(extra.map((server) => server.remove()));
});

test("finding servers and starting and stopping one from the list", { tag: "@smoke" }, async ({ page }) => {
  // Pages are compressed; the server list repeats its markup for each server.
  const response = await page.goto("/");
  expect(response.headers()["content-encoding"]).toBe("gzip");
  await expect(page.locator(".server-row")).toHaveCount(8);
  await expect(serverRow(page, "Survival")).toContainText("Running");
  await expect(serverRow(page, "Survival")).toContainText("25565");
  const fleet = page.locator("#fleet");
  await expect(fleet).toHaveText("5 running, 3 stopped");

  // Typing keeps going while results arrive: the keyboard types into
  // whatever has focus, so a replaced search box would lose the "e".
  const search = page.getByPlaceholder("Find a server…");
  await page.keyboard.press("/");
  await expect(search).toBeFocused();
  await page.keyboard.type("valh");
  await expect(page.locator(".server-row")).toHaveCount(1);
  await expect(page.locator("#server-count")).toHaveText("1 of 8 servers");
  await expect(fleet).toHaveText("5 running, 3 stopped");
  await page.keyboard.type("e");
  await expect(search).toHaveValue("valhe");
  await expect(search).toBeFocused();
  await expect(page).toHaveURL(/\/\?search=valhe$/);

  // Another game’s page follows this one too, even while finding it by name.
  const other = await page.context().newPage();
  await openServer(other, "Survival");
  await other.keyboard.press("/");
  const find = other.getByRole("searchbox", { name: "Find server" });
  await expect(find).toBeFocused();
  await find.fill("valh");
  const match = other.getByRole("navigation", { name: "Choose a server" }).getByRole("link");
  await expect(match).toHaveText("valheim");
  await expect(serverRow(other, "valheim")).toContainText("Stopped");

  // Live refreshes after an action keep the filter.
  const valheim = serverRow(page, "valheim");
  // Replacing the state choices would close their open menu.
  await page.getByLabel("State").evaluate((select) => { window.states = select; });
  await valheim.getByRole("button", { name: "Start" }).click();
  await expect(valheim).toContainText("Running");
  await expect(fleet).toHaveText("6 running, 2 stopped");
  expect(await page.evaluate(() => window.states.isConnected)).toBe(true);
  await expect(serverRow(other, "valheim")).toContainText("Running");
  await expect(find).toBeFocused();
  await expect(match).toHaveText("valheim");
  await find.press("Enter");
  await expect(other.getByRole("heading", { name: "valheim", exact: true })).toBeVisible();
  await other.close();
  await expect(page.locator(".server-row")).toHaveCount(1);
  await expect(search).toHaveValue("valhe");

  await search.fill("no such server");
  await expect(page.locator(".server-list__empty")).toContainText("No servers match your filters.");
  await page.getByRole("button", { name: "Clear filters" }).click();
  await expect(page.locator(".server-row")).toHaveCount(8);
  await expect(search).toHaveValue("");
  await expect(search).toBeFocused();
  await expect(page).toHaveURL(/\/$/);

  await valheim.getByRole("button", { name: "Stop" }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toContainText("Stop valheim?");
  await dialog.getByRole("button", { name: "Stop server" }).click();
  await expect(valheim).toContainText("Stopped", { timeout: 30_000 });
});

test("cancelling a restart keeps focus and a stop confirmation stays with its container", async ({ page, ownServer }) => {
  // Browsers offer the clipboard API only to HTTPS and localhost.
  await page.addInitScript(() => Object.defineProperty(window, "isSecureContext", { value: false }));
  await page.context().grantPermissions(["clipboard-read"]);
  // Two servers share a name. The confirmation should say which one would restart.
  await fake("/fake/recreate", { container: ownServer.container, label: "ludock.name=Survival" });
  await page.goto("/");
  const other = serverRow(page, `Survival (${ownServer.container})`);
  await expect(other).toBeVisible();
  const survival = serverRow(page, "Survival (minecraft)");
  const more = survival.getByRole("button", { name: /More actions/ });
  await more.click();
  await survival.getByRole("button", { name: "Restart…" }).click();
  await expect(page.getByRole("dialog", { name: "Restart Survival (minecraft)?" })).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog")).toBeHidden();
  await expect(more).toBeFocused();

  await other.getByRole("button", { name: "Stop" }).click();
  const stop = page.getByRole("dialog", { name: `Stop Survival (${ownServer.container})?` });
  await expect(stop).toBeVisible();
  await stop.getByText("Command line").click();
  await stop.getByRole("button", { name: "Copy command" }).click();
  await expect(stop.getByRole("button", { name: "Copied" })).toBeVisible();
  expect(await page.evaluate(() => navigator.clipboard.readText())).toContain("ludock servers stop " + ownServer.id);
  await fake("/fake/recreate", { container: ownServer.container, label: "ludock.name=" + ownServer.name });
  await stop.getByRole("button", { name: "Stop server" }).click();
  await expect(page.locator("#action-error")).toContainText("changed in Docker");
  await expect(serverRow(page, ownServer.name)).toContainText("Running");
});
