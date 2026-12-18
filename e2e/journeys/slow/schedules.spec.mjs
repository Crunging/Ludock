import { test, expect, asAdmin, openGameConsole, sendGameCommand, openServer } from "../fixtures.mjs";

asAdmin();

test("a waiting restart can be cancelled from the live schedule", async ({ page, ownServer }) => {
  await openGameConsole(page, ownServer.name);
  await sendGameCommand(page, "fake-join Mara");
  await openServer(page, ownServer.name);
  await page.locator(".section-tabs").getByRole("link", { name: "Schedules" }).click();
  const form = page.locator("#schedule-form");
  await form.getByLabel("Back up first").uncheck();
  // The browser fills in its time zone when the form opens.
  await expect(form.locator("input[name=timezone]")).not.toHaveValue("");
  await form.locator("#schedule-more summary").click();
  await form.getByLabel("Time zone").fill("UTC");
  await form.getByLabel("Once").check();
  await form.getByLabel("Wait until no one is online").check();
  await form.getByLabel("Wait up to (minutes)").fill("30");
  await form.getByLabel("Skip this run").check();
  await form.getByLabel("Warn players in the game").uncheck();
  // Use the next minute if this one could end while the form is saving.
  const utc = new Date(Date.now() + 15_000).toISOString();
  await form.getByLabel("Date").fill(utc.slice(0, 10));
  await form.getByLabel("Time", { exact: true }).fill(utc.slice(11, 16));
  await form.getByRole("button", { name: "Add schedule" }).click();
  await expect(page).toHaveURL(/saved=created/);
  const row = page.locator("#schedule-list tbody tr", { hasText: utc.slice(11, 16) });
  await expect(row).toContainText("Waits up to 30 minutes for everyone to leave, then skips");
  await expect(row.locator(".schedule-next-run")).toContainText("When the server is empty", { timeout: 45_000 });
  await expect(row.locator(".schedule-next-run")).toContainText("then skipping");
  await expect(row.locator(".schedule-result")).toContainText("Waiting for players to leave");
  const tabs = page.locator(".section-tabs");
  await tabs.getByRole("link", { name: "Activity" }).click();
  await expect(page.locator(".activity-waiting")).toContainText("A scheduled restart is waiting for players to leave, until");
  await tabs.getByRole("link", { name: "Overview" }).click();
  await expect(page.locator(".overview-facts").first()).toContainText("Restart waiting for players to leave, until");
  await tabs.getByRole("link", { name: "Schedules" }).click();
  await row.getByRole("button", { name: "Cancel this run" }).click();
  await expect(page.locator("#detail-status")).toHaveText("Cancelled. The schedule’s next run is unchanged.");
  await expect(row.getByRole("button", { name: "Cancel this run" })).toHaveCount(0);
  await expect(row.locator(".schedule-result")).toContainText("Cancelled by admin while it waited for players to leave");
  await expect(row.locator(".schedule-next-run")).not.toContainText("When the server is empty");
});
