import { test, expect, asAdmin, openServer, submitTo } from "./fixtures.mjs";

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
