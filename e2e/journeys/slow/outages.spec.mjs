import { test, expect, asAdmin, dockerAction, monitoringSettings, openServer, restoreServer, serverRow } from "../fixtures.mjs";

asAdmin();

test("an outage reaches an open server list when its grace period ends, and clears", async ({ page }) => {
  test.setTimeout(150_000);
  try {
    // Starting through Ludock replaces the monitoring pause left by a previous stop.
    const grace = "10";
    await openServer(page, "valheim");
    await monitoringSettings(page);
    await page.getByLabel("Monitor this server").check();
    const wait = page.getByLabel("Wait before alerting (seconds)");
    if (await wait.inputValue() !== grace) {
      const saved = page.waitForResponse((response) => response.request().method() === "POST" && response.url().endsWith("/availability"));
      await wait.fill(grace);
      await wait.press("Tab");
      expect((await saved).ok()).toBe(true);
    }
    await page.locator(".detail-actions").getByRole("button", { name: "Start" }).click();
    await expect(page.locator(".detail-actions").getByRole("button", { name: "Stop" })).toBeVisible();
    const detail = await page.context().newPage();
    await openServer(detail, "valheim");

    await page.goto("/");
    const attention = page.locator("#attention");
    await expect(attention).not.toContainText("Server down");
    await dockerAction("valheim", "stop");
    const row = serverRow(page, "valheim");
    await expect(row).toContainText("Stopped");
    await expect(attention).toContainText("Server down", { timeout: 60_000 });
    await expect(row.locator(".server-row__state")).toContainText("Down");
    await expect(page.locator("#fleet")).toContainText("1 down");
    await expect(detail.locator(".detail-header__identity")).toContainText("Down", { timeout: 30_000 });

    // Start takes priority over Logs during an outage.
    await expect(row.getByRole("button", { name: "Start" })).toHaveClass(/secondary-btn--accent/);
    await expect(row.getByRole("link", { name: "Logs" })).not.toHaveClass(/secondary-btn--accent/);
    const monitoring = detail.getByRole("region", { name: "Monitoring" });
    await expect(monitoring).toContainText("Ludock didn’t stop it. Start it here, or read its logs to see why.", { timeout: 30_000 });
    await expect(monitoring.getByRole("link", { name: "read its logs" })).toHaveAttribute("href", /\?mode=logs$/);
    await expect(detail.locator(".detail-actions").getByRole("button", { name: "Start" })).toHaveClass(/primary-btn/);
    await expect(detail.locator(".detail-actions").getByRole("link", { name: "Logs" })).not.toHaveClass(/primary-btn/);
    await attention.getByRole("button", { name: "Start valheim" }).click();
    await expect(attention).not.toContainText("Server down", { timeout: 30_000 });
    await expect(row.getByRole("button", { name: "Stop" })).toBeVisible();

    await monitoringSettings(detail);
    await detail.getByLabel("Monitor this server").uncheck();
    await expect(detail.locator("#availability-title + p")).toHaveText("Monitoring is off.");
  } finally {
    await restoreServer("valheim");
  }
});
