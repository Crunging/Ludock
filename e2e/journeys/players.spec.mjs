import { test, expect, asAdmin, openGameConsole, sendGameCommand, serverRow, openServer, submitTo } from "./fixtures.mjs";

asAdmin();
test.describe.configure({ mode: "parallel" });

function onlineNames(page) {
  return page.locator(".overview-players").getByRole("list", { name: "Online players" }).locator(".player-name");
}

test("the allowlist accepts a full player name without truncating pasted names", { tag: "@smoke" }, async ({ page, ownServer }) => {
  await openServer(page, ownServer.name);
  await page.getByText("Allowlist and bans", { exact: true }).click();
  const lists = page.locator(".player-lists");
  const allowed = lists.locator(".player-list", { has: page.getByRole("heading", { name: "Allowlist" }) });
  // Whether the allowlist is on is the server's own setting, shown as it is.
  await expect(allowed).toContainText("Off in the server’s settings, so anyone can join.");
  await expect(allowed).toContainText("Nobody is on the allowlist.");

  const field = allowed.getByLabel("Player name");
  const add = allowed.getByRole("button", { name: "Add to allowlist" });
  // Truncating a pasted name to 16 characters could add a different player.
  for (const invalid of ["@a", "Voyager_123456789"]) {
    await field.fill(invalid);
    await expect(field).toHaveValue(invalid);
    await add.click();
    expect(await field.evaluate((input) => input.validity.patternMismatch)).toBe(true);
  }

  await field.fill("Juno_2");
  const body = await submitTo(page, `/servers/${ownServer.id}/players/allow`, add);
  expect(body.player).toBe("Juno_2");
});

test("the live roster offers moderation only to someone with console access", async ({ page, member, ownServer }) => {
  await openServer(page, ownServer.name);
  const players = page.locator(".overview-players");
  await expect(players).toContainText(/0\s*of 10 online/, { timeout: 30_000 });
  await expect(players.locator(".player-slot")).toHaveCount(10);
  await expect(players.locator(".player-slot--taken")).toHaveCount(0);

  const console = await page.context().newPage();
  await openGameConsole(console, ownServer.name);
  await sendGameCommand(console, "fake-join Mara");
  await sendGameCommand(console, "fake-join Theo");
  await expect(players).toContainText(/2\s*of 10 online/);
  await expect(onlineNames(page)).toHaveText(["Mara", "Theo"]);
  await expect(players.locator(".player-slot--taken")).toHaveCount(2);

  // A ban lasts, so it asks first; cancelling sends nothing.
  await page.getByRole("button", { name: "Theo: actions" }).click();
  await page.getByRole("button", { name: "Ban…" }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toContainText("Ban Theo?");
  await expect(dialog).toContainText("You can lift it under Allowlist and bans.");
  await dialog.getByRole("button", { name: "Cancel" }).click();
  await expect(dialog).toBeHidden();
  await expect(onlineNames(page)).toHaveText(["Mara", "Theo"]);

  const { page: watcher } = await member(ownServer, "logs.read");
  await openServer(watcher, ownServer.name);
  await expect(onlineNames(watcher)).toHaveText(["Mara", "Theo"]);
  await expect(watcher.getByRole("button", { name: "Mara: actions" })).toHaveCount(0);
  await expect(watcher.getByText("Allowlist and bans", { exact: true })).toHaveCount(0);

  await page.goto("/");
  const survival = serverRow(page, ownServer.name).locator(".server-row__players");
  await expect(survival).toContainText("2/10");
  await expect(survival).toContainText("Mara, Theo");
  await expect(serverRow(page, "valheim").locator(".server-row__players")).toContainText("—Not running");

  // The open list updates as soon as someone leaves.
  await sendGameCommand(console, "fake-leave Theo");
  await expect(survival).toContainText("1/10");
  await expect(survival).not.toContainText("Theo");
  await sendGameCommand(console, "fake-leave Mara");
  await expect(survival).toContainText("0/10");
});
