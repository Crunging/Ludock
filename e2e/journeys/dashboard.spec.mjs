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

/** Reloads the list as a live update does; the page has no Refresh button. */
async function refreshList(page) {
  await expect(page.getByRole("button", { name: "Refresh" })).toHaveCount(0);
  await page.locator("#server-filters").evaluate((form) => form.requestSubmit());
}

test("finding servers and starting and stopping one from the list", { tag: "@smoke" }, async ({ page }) => {
  // Pages are compressed; the server list repeats its markup for each server.
  const response = await page.goto("/");
  expect(response.headers()["content-encoding"]).toBe("gzip");
  await expect(page.locator(".server-row")).toHaveCount(8);
  await expect(serverRow(page, "Survival")).toContainText("Running");
  await expect(serverRow(page, "Survival")).toContainText("25565");
  // The strip under the title counts every server, whatever the filters.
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
  await valheim.getByRole("button", { name: "Start" }).click();
  await expect(valheim).toContainText("Running");
  await expect(fleet).toHaveText("6 running, 2 stopped");
  await expect(serverRow(other, "valheim")).toContainText("Running");
  await expect(find).toBeFocused();
  await expect(match).toHaveText("valheim");
  await find.press("Enter");
  await expect(other.getByRole("heading", { name: "valheim", exact: true })).toBeVisible();
  await other.close();
  await expect(page.locator(".server-row")).toHaveCount(1);
  await expect(search).toHaveValue("valhe");

  // The filter survives a reload, and clearing it shows everything again.
  await page.reload();
  await expect(page.locator(".server-row")).toHaveCount(1);
  // Refreshes replace the state choices; choosing one afterwards still filters.
  await search.fill("");
  await expect(page.locator(".server-row")).toHaveCount(8);
  await page.getByLabel("State").selectOption("running");
  await expect(page).toHaveURL(/\/\?state=running$/);
  await expect(page.locator(".server-row")).toHaveCount(6);
  await expect(page.getByLabel("State")).toHaveValue("running");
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

test("a stop answered after a refresh still reaches the page", async ({ page }) => {
  await page.goto("/");
  // The stop is refused as unauthenticated after the list has refreshed. The
  // page's own handler sends a bare 401 to sign-in, which needs the button
  // that sent the stop to still be in the page.
  let release;
  const held = new Promise((resolve) => { release = resolve; });
  await page.route(/\/servers\/[^/]+\/stop$/, async (route) => {
    await held;
    await route.fulfill({ status: 401, body: "" });
  });
  await serverRow(page, "Survival").getByRole("button", { name: "Stop" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Stop server" }).click();
  const refreshed = page.waitForResponse(/\/fragments\/servers/);
  await refreshList(page);
  await refreshed;
  const signIn = page.waitForRequest(/\/login$/);
  release();
  await signIn;
});

test("cancelling a restart keeps focus and a stop confirmation stays with its container", async ({ page, ownServer }) => {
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
  await fake("/fake/recreate", { container: ownServer.container, label: "ludock.name=" + ownServer.name });
  await stop.getByRole("button", { name: "Stop server" }).click();
  await expect(page.locator("#action-error")).toContainText("changed in Docker");
  await expect(serverRow(page, ownServer.name)).toContainText("Running");
});

test("the More menu on the last server opens past the end of the list", async ({ page }) => {
  await page.goto("/");
  await page.getByPlaceholder("Find a server…").fill("valh");
  await expect(page.locator(".server-row")).toHaveCount(1);

  await serverRow(page, "valheim").getByRole("button", { name: /More actions/ }).click();
  const files = serverRow(page, "valheim").getByRole("link", { name: "Files" });
  // The list must not clip the menu: the browser hits the item near its bottom edge.
  await files.scrollIntoViewIfNeeded();
  await expect.poll(() => files.evaluate((link) => {
    const box = link.getBoundingClientRect();
    return link.contains(document.elementFromPoint(box.x + box.width / 2, box.bottom - 4));
  })).toBe(true);
  await files.click();
  await expect(page).toHaveURL(/\/files\//);
});

test("list refreshes show local times from the first frame", async ({ page }) => {
  await page.goto("/?search=valh");
  await expect(page.locator(".server-row")).toHaveCount(1);
  // Records every time label the list shows while a refresh adds a server:
  // a refresh morphs the list, so rows already there don't change.
  const shown = await page.evaluate(() => new Promise((resolve) => {
    const servers = document.getElementById("servers");
    const texts = [];
    const record = () => servers.querySelectorAll("time").forEach((time) => texts.push(time.textContent));
    const observer = new MutationObserver(record);
    observer.observe(servers, { childList: true, subtree: true, characterData: true });
    document.body.addEventListener("htmx:after:settle", function settled(event) {
      if (event.target !== servers) return;
      document.body.removeEventListener("htmx:after:settle", settled);
      // The swap settles in the task that changed the list, before the
      // observer is told.
      if (observer.takeRecords().length) record();
      observer.disconnect();
      resolve(texts);
    });
    const search = document.querySelector("#server-filters input[type=search]");
    search.value = "";
    search.form.requestSubmit();
  }));
  expect(shown.length).toBeGreaterThan(0);
  expect(shown.filter((text) => text.includes("UTC"))).toEqual([]);
});

test("on a phone, navigation stays in reach and servers stay compact", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/");
  const menu = page.getByRole("button", { name: "Account menu" });
  const signOut = page.getByRole("button", { name: "Sign out" });
  const settings = page.getByRole("link", { name: "Settings" });
  await expect(settings).toBeInViewport();
  await expect(signOut).toBeHidden();
  await menu.click();
  await expect(menu).toHaveAttribute("aria-expanded", "true");
  await expect(signOut).toBeInViewport();
  await page.keyboard.press("Escape");
  await expect(signOut).toBeHidden();
  await expect(menu).toBeFocused();

  // A server's name, state, address, last backup, and actions fit in a
  // short card, so several fit on one screen.
  for (const row of await page.locator(".server-row").all()) {
    expect((await row.boundingBox()).height).toBeLessThan(220);
  }

  await settings.click();
  await expect(page).toHaveURL(/\/settings$/);
});

test("copying a server's address", async ({ page, context }) => {
  await page.clock.install();
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.goto("/");
  const copy = serverRow(page, "Survival").getByRole("button", { name: "Copy address for Survival" });
  await copy.click();
  await expect(copy).toHaveText("✓");
  expect(await page.evaluate(() => navigator.clipboard.readText())).toMatch(/:25565$/);
  // The icon comes back, ready for another copy.
  await page.clock.fastForward(2000);
  await expect(copy.locator("svg")).toBeVisible();
});

test("filters changed while the list is loading all apply", async ({ page }) => {
  await page.clock.install();
  await page.goto("/");
  await expect(page.locator(".server-row").first()).toBeVisible();
  // hold() refreshes the list and holds its response, so the changes made
  // before the returned release() land while it loads.
  let gate = null;
  await page.route("**/fragments/servers?*", async (route) => {
    const held = gate;
    gate = null;
    if (held) {
      held.arrived();
      await held.released;
    }
    await route.continue();
  });
  const hold = async () => {
    let arrived, release;
    const reached = new Promise((resolve) => { arrived = resolve; });
    gate = { arrived, released: new Promise((resolve) => { release = resolve; }) };
    await refreshList(page);
    await reached;
    return release;
  };

  // A state chosen alone.
  let release = await hold();
  await page.getByLabel("State").selectOption("running");
  release();
  await expect(page).toHaveURL(/\/\?state=running$/);
  await expect(page.getByLabel("State")).toHaveValue("running");

  // A search, then a state chosen and set back, which leaves the search.
  release = await hold();
  await page.getByPlaceholder("Find a server…").fill("valh");
  await page.clock.fastForward(400);
  await page.getByLabel("State").selectOption("exited");
  await page.getByLabel("State").selectOption("all");
  release();
  await expect(page.locator("#server-count")).toHaveText("1 of 8 servers");
  await expect(page).toHaveURL(/\/\?search=valh$/);
});
