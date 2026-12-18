import { test, expect, asAdmin, serverRow, expectOffline } from "./fixtures.mjs";

asAdmin();

const list = /\/fragments\/servers(\?|$)/;
const refresh = page => page.evaluate(() => window.htmx.trigger(document.body, "servers-changed"));

test("reconnecting keeps the open menu and leaves an unconfirmed change visible", async ({ page, context }) => {
  expectOffline(page);
  await page.goto("/");
  const notice = page.locator("[data-connection-notice]");
  const reconnect = async () => {
    const response = page.waitForResponse(list);
    await context.setOffline(false);
    return response;
  };

  // Let the first player counts settle before remembering the list on screen.
  await expect(page.locator(".server-row")).toHaveCount(4);
  await expect(page.locator(".server-row").getByText("Checking…", { exact: true })).toHaveCount(0);
  const [first] = await Promise.all([page.waitForResponse(list), refresh(page)]);
  const tag = first.headers().etag;
  expect(tag).toBeTruthy();
  const survival = serverRow(page, "Survival");
  await survival.getByRole("button", { name: /More actions/ }).click();
  const restart = survival.getByRole("button", { name: "Restart…" });
  await expect(restart).toBeVisible();

  await context.setOffline(true);
  await refresh(page);
  await expect(notice).toContainText("Can’t reach Ludock. Showing the last known state");
  await expect(page.locator(".server-row")).toHaveCount(4);
  const caughtUp = await reconnect();
  expect(caughtUp.request().headers()["if-none-match"]).toBe(tag);
  expect(caughtUp.request().headers()["x-csrf-token"]).toBeUndefined();
  expect(caughtUp.status()).toBe(304);
  await expect(notice).toBeEmpty();
  await expect(restart).toBeVisible();
  await page.keyboard.press("Escape");

  // A refresh cannot tell the user whether an earlier change took effect.
  await context.setOffline(true);
  const valheim = serverRow(page, "valheim");
  await valheim.getByRole("button", { name: "Start" }).click();
  await expect(notice).toContainText("Ludock didn’t answer, so your change may not have been made.");
  await expect(valheim.getByRole("button", { name: "Start" })).toBeEnabled();
  await reconnect();
  await expect(notice).toContainText("your change may not have been made");
  await notice.getByRole("button", { name: "Dismiss" }).click();
  await expect(notice).toBeEmpty();
  await expect(valheim).toContainText("Stopped");
});
