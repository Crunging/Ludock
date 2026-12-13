import { test, expect, asAdmin, openGameConsole, sendGameCommand, openServer } from "../fixtures.mjs";

asAdmin();
test.describe.configure({ mode: "parallel" });

async function restartForm(page, server) {
  await openServer(page, server);
  await page.locator(".section-tabs").getByRole("link", { name: "Schedules" }).click();
  const form = page.locator("#schedule-form");
  await form.getByLabel("Back up first").uncheck();
  // The browser fills in its time zone when the form opens.
  await expect(form.locator("input[name=timezone]")).not.toHaveValue("");
  await form.locator("#schedule-more summary").click();
  await form.getByLabel("Time zone").fill("UTC");
  await form.getByLabel("Once").check();
  return form;
}

async function scheduleOnce(page, form, when) {
  const utc = when.toISOString();
  await form.getByLabel("Date").fill(utc.slice(0, 10));
  await form.getByLabel("Time", { exact: true }).fill(utc.slice(11, 16));
  await form.getByRole("button", { name: "Add schedule" }).click();
  await expect(page).toHaveURL(/saved=created/);
  return page.locator("#schedule-list tbody tr", { hasText: utc.slice(11, 16) });
}

// The list refreshes only after changes made on the page.
async function expectAfterReload(page, locator, text, timeout = 45_000) {
  await expect(async () => {
    await page.reload();
    await expect(locator).toContainText(text, { timeout: 1000 });
  }).toPass({ timeout, intervals: [2000] });
}

async function addWaitingRestart(page, server) {
  const form = await restartForm(page, server);
  await form.getByLabel("Wait until no one is online").check();
  await form.getByLabel("Wait up to (minutes)").fill("30");
  await form.getByLabel("Skip this run").check();
  await form.getByLabel("Warn players in the game").uncheck();
  // Use the next minute if this one could end while the form is saving.
  const row = await scheduleOnce(page, form, new Date(Date.now() + 15_000));
  await expect(row).toContainText("Waits up to 30 minutes for everyone to leave, then skips");
  await expectAfterReload(page, row.locator(".schedule-next-run"), "When the server is empty");
  return row;
}

test("a scheduled restart waits for players to leave, and a waiting run can be cancelled", async ({ page, ownServer, otherServer }) => {
  test.setTimeout(150_000);
  const console = await page.context().newPage();
  await openGameConsole(console, ownServer.name);
  await sendGameCommand(console, "fake-join Mara");
  await openGameConsole(console, otherServer.name);
  await sendGameCommand(console, "fake-join Iris");
  // Use the idle console tab for the other server so both schedules can start on the same tick.
  try {
    const [cancelled, row] = await Promise.all([
      addWaitingRestart(console, otherServer.name),
      addWaitingRestart(page, ownServer.name),
    ]);
    await cancelled.getByRole("button", { name: "Cancel this run" }).click();
    await expect(console.locator("#detail-status")).toHaveText("Cancelled. The schedule’s next run is unchanged.");
    await expect(cancelled.getByRole("button", { name: "Cancel this run" })).toHaveCount(0);
    await expect(cancelled.locator(".schedule-result")).toContainText("Cancelled by admin while it waited for players to leave");
    await expect(cancelled.locator(".schedule-next-run")).not.toContainText("When the server is empty");

    await expect(row.locator(".schedule-next-run")).toContainText("then skipping");
    await expect(row.locator(".schedule-result")).toContainText("Waiting for players to leave");
    await page.locator(".section-tabs").getByRole("link", { name: "Activity" }).click();
    await expect(page.locator(".activity-waiting")).toContainText("A scheduled restart is waiting for players to leave, until");
    await page.locator(".section-tabs").getByRole("link", { name: "Overview" }).click();
    await expect(page.locator(".overview-facts").first()).toContainText("Restart waiting for players to leave, until");
  } finally {
    await openGameConsole(console, ownServer.name);
    await sendGameCommand(console, "fake-leave Mara");
    await openGameConsole(console, otherServer.name);
    await sendGameCommand(console, "fake-leave Iris");
  }
  // The restart goes ahead once the server is empty.
  await page.locator(".section-tabs").getByRole("link", { name: "Schedules" }).click();
  await expect(page).toHaveURL(/tab=schedules/);
  const row = page.locator("#schedule-list tbody tr");
  await expectAfterReload(page, row.locator(".schedule-result"), "Succeeded", 75_000);
  await expect(row.locator("td").nth(2)).toHaveText("Done");
  await row.getByRole("link", { name: "View activity" }).click();
  await expect(page.locator("#selected-operation")).toContainText("Restart");
  await expect(page.locator("#selected-operation")).toContainText("Succeeded");
});

test("pausing a scheduled restart tells the players who heard its warning", async ({ page, ownServer }) => {
  test.setTimeout(120_000);
  const form = await restartForm(page, ownServer.name);
  await form.getByLabel("Wait until no one is online").uncheck();
  await form.getByLabel("Warning lead times (minutes)").fill("2");
  // The form drops seconds. A run 90–150 seconds away leaves at least
  // 30 seconds of the two-minute warning window when filling the form.
  const row = await scheduleOnce(page, form, new Date(Date.now() + 150_000));
  await expect(row).toContainText("Warns players 2 minutes before");
  const logs = await page.context().newPage();
  await logs.goto(`/console/${ownServer.id}?mode=logs`);
  const output = logs.locator(".xterm-rows");
  await expect(output).toContainText("Server restart in 2 minutes.", { timeout: 60_000 });
  await row.getByRole("button", { name: "Pause" }).click();
  await expect(row.locator(".schedule-next-run")).toHaveText("Paused");
  await expect(output).toContainText("Server restart cancelled.");
});
