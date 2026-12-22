import { test, expect, asAdmin, openServer, openGameConsole, sendGameCommand, submitTo } from "./fixtures.mjs";

asAdmin();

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

test("kicking a player leaves the name being typed for the allowlist", async ({ page, ownServer }) => {
  const console = await page.context().newPage();
  await openGameConsole(console, ownServer.name);
  await sendGameCommand(console, "fake-join Ada");
  await openServer(page, ownServer.name);
  await page.getByText("Allowlist and bans", { exact: true }).click();
  const field = page.locator(".player-lists").getByLabel("Player name");
  await field.fill("Juno");
  // Kicking refreshes the lists. A second click must not replace the result.
  const refreshed = page.waitForResponse("**/player-lists");
  let kicks = 0;
  page.on("request", (request) => { if (request.url().endsWith("/players/kick")) kicks++; });
  await page.getByRole("button", { name: "Ada: actions" }).click();
  await page.getByRole("button", { name: "Kick", exact: true }).dblclick();
  await refreshed;
  await expect(page.locator("#detail-status")).toContainText("Ada was kicked.");
  await page.evaluate(() => new Promise(requestAnimationFrame));
  await expect(field).toHaveValue("Juno");
  expect(kicks).toBe(1);
});
