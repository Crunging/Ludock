import { test, expect, asAdmin, openServer, refreshOverview, expectOperationSucceeded, fake, openGameConsole, sendGameCommand, monitoringSettings } from "./fixtures.mjs";

asAdmin();
// Each worker has its own Survival server, so a restart can't interrupt another worker.
test.describe.configure({ mode: "parallel" });

test("the overview shows players below the server facts and keeps Details open on refresh", async ({ page }) => {
  const desktop = page.viewportSize();
  await page.setViewportSize({ width: 390, height: 844 });
  await openServer(page, "Survival");
  const facts = page.locator(".overview-facts").first();
  const players = page.getByRole("region", { name: "Players" });
  const details = page.locator("#overview-details");

  // A live answer can change both positions between separate measurements.
  const gap = await players.getByRole("heading", { level: 2, name: "Players" }).evaluate(heading =>
    heading.getBoundingClientRect().top - document.querySelector(".overview-facts").getBoundingClientRect().bottom);
  expect(gap).toBeGreaterThan(0);
  expect(gap).toBeLessThan(80);
  await expect(details).not.toHaveAttribute("open");
  await expect(players.getByText(/of 10 online/)).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);

  await page.setViewportSize(desktop);
  await expect(facts.locator("dt")).toHaveText(["State", "Game", "Connect", "Last backup", "Next scheduled"]);
  await expect(players.locator(".overview-players")).toContainText(/of 10 online/);
  await expect(players.getByText("Allowlist and bans", { exact: true })).toBeVisible();
  await expect(page.getByRole("region", { name: "Resources" }).locator("dt")).toHaveText(["CPU", "Memory", "Disk"]);

  await expect(details.getByText("itzg/minecraft-server:java21")).toBeHidden();
  await details.getByText("Details", { exact: true }).click();
  await expect(details.getByText("itzg/minecraft-server:java21")).toBeVisible();
  await expect(details).toContainText("25565/tcp");
  await expect(details).toContainText("100% is one core.");
  await expect(details).toContainText("Health check");
  await expect(details.getByText("Edit name in Ludock")).toBeVisible();
  await expect(details).toContainText("Container minecraft");
  await refreshOverview(page);
  await expect(details.getByText("itzg/minecraft-server:java21")).toBeVisible();
  for (const docker of ["Ports", "Image", "Health check", "one core"]) await expect(facts).not.toContainText(docker);

  await expect(page.locator("#availability-title + p")).toBeVisible();
  await expect(page.getByLabel("Restart it if the game stops answering")).toBeVisible();
  await expect(page.getByLabel("Monitor this server")).toBeHidden();
});

test("tuning a server's monitoring and following a restart", async ({ page, ownServer }) => {
  await openServer(page, ownServer.name);
  // Watched without anyone turning it on; the settings wait behind a disclosure.
  await expect(page.locator("#availability-title + p")).toHaveText(/^(No outage detected|Paused briefly after a restart or stop|Checking it for the first time)\.$/);
  await expect(page.getByLabel("Wait before alerting (seconds)")).toBeHidden();
  const settings = await monitoringSettings(page);
  await expect(page.getByLabel("Monitor this server")).toBeChecked();
  await expect(settings.getByRole("link", { name: "Settings → Notifications" })).toHaveAttribute("href", "/settings#notification-settings-title");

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
  await monitoringSettings(page);

  // Monitoring settings save as they change.
  await page.getByLabel("Wait before alerting (seconds)").fill("180");
  await page.getByLabel("Wait before alerting (seconds)").press("Tab");
  await expect(page.locator("#availability-result")).toHaveText("Monitoring settings saved.");
  await page.reload();
  await monitoringSettings(page);
  await expect(page.getByLabel("Wait before alerting (seconds)")).toHaveValue("180");

  // Turning monitoring off sticks, and leaves its settings open to turn it back on.
  await page.getByLabel("Monitor this server").uncheck();
  await expect(page.locator("#availability-result")).toHaveText("Monitoring settings saved.");
  await page.reload();
  await expect(page.locator("#monitoring-settings")).toHaveAttribute("open");
  await expect(page.getByLabel("Monitor this server")).not.toBeChecked();
  await expect(page.locator("#availability-title + p")).toHaveText("Monitoring is off.");
  await expect(automaticStop).toHaveCount(0);
  await page.getByLabel("Monitor this server").check();
  await expect(page.locator("#availability-result")).toHaveText("Monitoring settings saved.");

  await page.locator(".detail-actions").getByRole("button", { name: "Restart" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Restart server" }).click();
  await expectOperationSucceeded(page);
  await expect(page.locator("#activity-list")).toContainText("Save command sent before stopping.");

  await page.getByLabel("Result").selectOption("succeeded");
  await expect(page.locator(".activity-filter-count")).toHaveText(/^Showing 1 of 1\.$/);
  await expect(page).toHaveURL(/status=succeeded/);
});

test("a restart rides out Docker restarting under it and says it waited", async ({ page }) => {
  await openServer(page, "Survival");
  await page.locator(".detail-actions").getByRole("button", { name: "Restart" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Restart server" }).click();
  const operation = page.locator("#selected-operation");
  await expect(operation).toContainText("Waiting for save");
  await fake("/fake/outage", { seconds: "3" });
  await expectOperationSucceeded(page);
  await expect(operation).toContainText("Waited for Docker to answer again.");
  await expect(page.locator(".detail-actions").getByRole("button", { name: "Stop" })).toBeEnabled();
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

test("a later tab wins over following earlier work", async ({ page, stoppedServer: server }) => {
  await openServer(page, server.name);
  const follow = await hold(page, /\?tab=activity&operation=/,
    () => page.locator(".detail-actions").getByRole("button", { name: "Start", exact: true }).click());
  const backups = page.locator(".section-tabs").getByRole("link", { name: "Backups" });
  const openBackups = await hold(page, /\?tab=backups$/, () => backups.click());

  // The old target is still connected until Backups answers.
  await follow();
  await expect(page.locator("#overview-live")).toBeVisible();
  await openBackups();
  await expect(page).toHaveURL(/\?tab=backups$/);
  await expect(backups).toHaveAttribute("aria-current", "page");
  await expect(page.locator("#create-backup")).toBeEnabled();
});

test("a tab opened while an action is sending stays open", async ({ page, stoppedServer: server }) => {
  await openServer(page, server.name);
  await page.locator(".section-tabs").getByRole("link", { name: "Backups" }).click();
  await page.getByRole("button", { name: "Create backup" }).click();
  const dialog = page.getByRole("dialog", { name: `Back up ${server.name}?` });
  const backup = await hold(page, `/servers/${server.id}/backups`,
    () => dialog.getByRole("button", { name: "Create backup" }).click());
  const activity = page.locator(".section-tabs").getByRole("link", { name: "Activity" });
  await activity.click();
  await expect(page.getByRole("heading", { name: "Recent activity" })).toBeVisible();
  await backup();
  // Following the backup could take us away after Activity already showed success.
  const urls = (await page.requests()).map(request => request.url());
  expect(urls.find(url => url.includes("?tab=backups&operation="))).toBeUndefined();
  await expect(page.locator("#activity-list")).toContainText("Succeeded", { timeout: 45_000 });
  await expect(page).toHaveURL(/\?tab=activity$/);
  await expect(activity).toHaveAttribute("aria-current", "page");
});

test("a filter answering after another tab opened leaves that tab alone", async ({ page }) => {
  await openServer(page, "Survival");
  await page.locator(".section-tabs").getByRole("link", { name: "Activity" }).click();
  await expect(page.getByRole("heading", { name: "Recent activity" })).toBeVisible();
  // htmx wires up a new view once it settles, a moment after showing it.
  await expect(page.locator("#detail-body")).not.toHaveClass(/htmx-added/);
  // Holding an earlier live refresh would block the filter in the same queue.
  const filter = await hold(page, /\/fragments\/servers\/[^/]+\/activity\?.*status=failed/,
    () => page.getByLabel("Result").selectOption("failed"));
  await page.locator(".section-tabs").getByRole("link", { name: "Backups" }).click();
  await expect(page.locator("#backups-tab")).toBeVisible();
  await filter();
  await expect(page).toHaveURL(/\?tab=backups$/);
  await expect(page.locator("#backups-tab")).toBeVisible();
});

test("quick repeated clicks end on the last tab clicked", async ({ page }) => {
  await openServer(page, "Survival");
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
  await release[1]();
  await release[0]();
  await expect(backups).toHaveAttribute("aria-current", "page");
  await expect(page).toHaveURL(/\?tab=backups$/);
});

test("tabs clicked faster than they open end on the last one", async ({ page }) => {
  await openServer(page, "Survival");
  // Nothing holds these pages back: clicks land while earlier tabs are opening.
  for (const gap of [0, 40]) {
    await page.evaluate(async (gap) => {
      for (const name of ["Activity", "Backups", "Schedules", "Update", "Activity", "Schedules", "Backups"]) {
        [...document.querySelectorAll(".section-tabs a")].find((tab) => tab.textContent.trim() === name).click();
        await new Promise((done) => setTimeout(done, gap));
      }
    }, gap);
    await expect(page.locator(".section-tabs").getByRole("link", { name: "Backups" })).toHaveAttribute("aria-current", "page");
    await expect(page.locator("#backups-tab")).toBeVisible();
    await expect(page).toHaveURL(/\?tab=backups$/);
    await page.locator(".section-tabs").getByRole("link", { name: "Overview" }).click();
    await expect(page.locator("#overview-live")).toBeVisible();
  }
});

test("a tab clicked the moment the last one appears stays in the page", async ({ page }) => {
  await openServer(page, "Survival");
  await page.evaluate(() => {
    window.samePage = true;
    // The click lands as soon as the Activity tab's content is in the page,
    // before anything else gets a turn.
    let clicked = false;
    document.addEventListener("htmx:before:settle", (event) => {
      if (clicked || event.detail.task?.target?.id !== "detail-body") return;
      clicked = true;
      setTimeout(() => document.getElementById("tab-schedules").click(), 0);
    });
  });
  await page.locator(".section-tabs").getByRole("link", { name: "Activity" }).click();
  await expect(page.locator(".section-tabs").getByRole("link", { name: "Schedules" })).toHaveAttribute("aria-current", "page");
  await expect(page).toHaveURL(/\?tab=schedules$/);
  expect(await page.evaluate(() => window.samePage)).toBe(true);
});
