import { test, expect, asAdmin, openGameConsole, sendGameCommand, openServer } from "./fixtures.mjs";

asAdmin();

test("cancelling a restart from Activity updates the open server page and tells the players", async ({ page, ownServer }) => {
  const console = await page.context().newPage();
  await openGameConsole(console, ownServer.name);
  await sendGameCommand(console, "fake-join Ada");
  await openServer(page, ownServer.name);
  await expect(page.locator(".overview-players .player-name")).toHaveText(["Ada"]);
  await page.locator(".detail-actions").getByRole("button", { name: "Restart" }).click();
  const dialog = page.getByRole("dialog", { name: `Restart ${ownServer.name}?` });
  await expect(dialog.getByLabel("Warn players and wait 1 minute")).toBeChecked();
  await expect(dialog.getByLabel("Back up first")).not.toBeChecked();
  await dialog.getByRole("button", { name: "Restart server" }).click();
  const operation = page.locator("#selected-operation");
  await expect(operation).toContainText("Giving players 1 minute");

  const activity = await page.context().newPage();
  await activity.goto("/activity");
  const row = activity.locator("#activity-list tbody tr", { hasText: ownServer.name }).filter({ hasText: "Restart" }).first();
  await expect(row).toContainText("Giving players 1 minute");
  await row.getByRole("button", { name: "Cancel restart" }).click();
  await expect(activity.locator("#activity-status")).toHaveText("Cancelled. Nothing was changed.");
  await expect(row.getByRole("button", { name: "Cancel restart" })).toHaveCount(0);
  await expect(row).toContainText("Cancelled by admin before it changed anything.");
  await expect(operation).toContainText("Cancelled by admin before it changed anything.");
  await expect(page.locator(".detail-header__identity")).toContainText("Running");
  await sendGameCommand(console, "fake-said");
  await expect(console.locator(".xterm-rows")).toContainText("Said: Server restart in 1 minute. | Server restart cancelled.");
});
