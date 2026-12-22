import { test, expect, asAdmin, openServer, refreshOverview, openGameConsole, sendGameCommand } from "./fixtures.mjs";

asAdmin();
test.describe.configure({ mode: "parallel" });

test("an opted-in stop countdown follows players joining and leaving", async ({ page, ownServer }) => {
  await openServer(page, ownServer.name);
  await expect(page.getByLabel("Wait before alerting (seconds)")).toBeHidden();
  await page.locator("#monitoring-settings > summary").click();
  await expect(page.getByLabel("Monitor this server")).toBeChecked();
  const recovery = page.getByLabel("Restart it if the game stops answering");
  await expect(recovery).not.toBeChecked();
  const stopEmpty = page.getByLabel("Stop it when nobody is online");
  await expect(stopEmpty).not.toBeChecked();
  const automaticStop = page.getByText(/As early as .* unless someone joins/).locator("time");
  await stopEmpty.check();
  await expect(page.locator("#availability-result")).toHaveText("Monitoring settings saved.");
  const console = await page.context().newPage();
  await openGameConsole(console, ownServer.name);
  await sendGameCommand(console, "fake-join Ada");
  await expect(page.locator(".overview-players")).toContainText("Ada");
  await expect(automaticStop).toHaveCount(0);
  await sendGameCommand(console, "fake-leave Ada");
  await expect(automaticStop).toBeVisible();
  await page.reload();
  await expect(stopEmpty).toBeChecked();
  await expect(page.getByLabel("Minutes to wait while empty")).toHaveValue("30");
});

test("reading a server's resource history over an hour and a day", async ({ page }) => {
  await openServer(page, "Survival");
  // Ludock sampled the running server as it started.
  const history = page.locator("#resource-history");
  await expect(history.getByRole("heading", { name: "History" })).toBeVisible();
  const cpu = history.getByRole("img", { name: "CPU over the last hour: average 25.0%, peak 25.0%." });
  const memory = history.getByRole("img", { name: "Memory over the last hour: average 1.5 GiB, peak 1.5 GiB." });
  await expect(cpu).toBeVisible();
  await expect(memory).toBeVisible();
  await expect(history.getByRole("link", { name: "Hour", exact: true })).toHaveAttribute("aria-current", "true");

  // Focusing a chart reads out the latest minute in both charts, and the
  // pointer does the same where it rests.
  await cpu.focus();
  await expect(history.locator(".resource-chart__readout").first()).toContainText("25.0%");
  await expect(history.locator(".resource-chart__readout").last()).toContainText("1.5 GiB");
  await cpu.blur();
  await expect(history.locator(".resource-chart__readout").first()).toBeHidden();
  const box = await memory.boundingBox();
  await page.mouse.move(box.x + box.width - 1, box.y + box.height / 2);
  await expect(history.locator(".resource-chart__readout").first()).toContainText("25.0%");

  // The range changes in place and stays in the address.
  await page.evaluate(() => { window.stayedOnPage = true; });
  await history.getByRole("link", { name: "Day", exact: true }).click();
  await expect(history.getByRole("img", { name: /^CPU over the last day: / })).toBeVisible();
  await expect(history.getByRole("link", { name: "Day", exact: true })).toHaveAttribute("aria-current", "true");
  await expect(history.getByRole("link", { name: "Day", exact: true })).toBeFocused();
  await expect(page).toHaveURL(/\?range=day$/);
  expect(await page.evaluate(() => window.stayedOnPage)).toBe(true);

  // The overview's own refresh keeps the chosen range.
  await refreshOverview(page);
  await expect(history.getByRole("img", { name: /^CPU over the last day: / })).toBeVisible();

  await page.reload();
  await expect(history.getByRole("link", { name: "Day", exact: true })).toHaveAttribute("aria-current", "true");
});

test("switching a server's tabs keeps the page loaded", async ({ page }) => {
  await openServer(page, "Survival");
  // A full page load would drop this marker.
  await page.evaluate(() => { window.stayedOnPage = true; });
  const activity = page.locator(".section-tabs").getByRole("link", { name: "Activity" });
  const response = page.waitForResponse(/\?tab=activity$/);
  await activity.click();
  expect(await (await response).text()).not.toContain("csrf-token");
  await expect(page.getByRole("heading", { name: "Recent activity" })).toBeVisible();
  await expect(page).toHaveURL(/\?tab=activity$/);
  await expect(activity).toHaveAttribute("aria-current", "page");
  await expect(activity).toBeFocused();

  await page.locator(".section-tabs").getByRole("link", { name: "Backups" }).click();
  await expect(page.locator("#create-backup")).toBeEnabled();
  expect(await page.evaluate(() => window.stayedOnPage)).toBe(true);

  // A modified click opens the tab in a new browser tab and leaves this one.
  const [opened] = await Promise.all([page.context().waitForEvent("page"),
    page.locator(".section-tabs").getByRole("link", { name: "Schedules" }).click({ modifiers: ["ControlOrMeta"] })]);
  await expect(opened).toHaveURL(/\?tab=schedules$/);
  await opened.close();
  await expect(page).toHaveURL(/\?tab=backups$/);

  // Back and forward still land on the right tab.
  await page.goBack();
  await expect(page).toHaveURL(/\?tab=activity$/);
  await expect(page.getByRole("heading", { name: "Recent activity" })).toBeVisible();
  await page.goForward();
  await expect(page.locator("#create-backup")).toBeEnabled();
});

// Release one request at a time. htmx can still change the tab after Playwright sees the response.
async function hold(page, url, send) {
  let capture;
  const next = new Promise(resolve => { capture = resolve; });
  // One-shot routes can turn off interception and release the other held requests.
  await page.route(url, capture);
  await send();
  const route = await next;
  return async () => {
    await page.evaluate(url => {
      window.handled = new Promise(resolve => {
        document.addEventListener("htmx:finally:request", function done(event) {
          const response = event.detail.ctx.response;
          if (response?.raw.url !== url) return;
          document.removeEventListener("htmx:finally:request", done);
          resolve(response.status);
        });
      });
    }, route.request().url());
    await route.continue();
    expect(await page.evaluate(() => window.handled)).toBe(200);
    await page.unroute(url, capture);
  };
}

test("the last tab stays open when Start and earlier tabs answer late", async ({ page, stoppedServer: server }) => {
  await openServer(page, server.name);
  const start = await hold(page, `/servers/${server.id}/start`,
    () => page.locator(".detail-actions").getByRole("button", { name: "Start", exact: true }).click());
  const activity = page.locator(".section-tabs").getByRole("link", { name: "Activity" });
  const backups = page.locator(".section-tabs").getByRole("link", { name: "Backups" });
  const release = [];
  for (const tab of [activity, backups, activity, backups]) {
    release.push(await hold(page, /\?tab=(activity|backups)$/, () => tab.click()));
  }
  // The third answers before the fourth, then the second and the first.
  await release[2]();
  await expect(page.locator("#overview-live")).toBeVisible();
  await release[3]();
  await expect(page.locator("#backups-tab")).toBeVisible();
  // Start would normally take us to the operation in Activity.
  await start();
  expect((await page.requests()).some(request => request.url().includes("?tab=activity&operation="))).toBe(false);
  await release[1]();
  await release[0]();
  await expect(backups).toHaveAttribute("aria-current", "page");
  await expect(page).toHaveURL(/\?tab=backups$/);
});
