import { join } from "node:path";
import { test, expect, asAdmin, fake, monitoringSettings, openServer, restoreServer } from "../fixtures.mjs";

asAdmin();

const GiB = 1024 ** 3;

test("a nearly full disk alerts on a stopped server until space is freed", async ({ page }) => {
  test.setTimeout(180_000);
  const path = join(process.env.LUDOCK_E2E_DIR, "docker", "data", "valheim");
  const disk = (percent) => fake("/fake/disk", { path, used: percent * GiB, available: (100 - percent) * GiB });
  try {
    await disk(95);
    await openServer(page, "valheim");
    await expect(page.locator(".detail-actions").getByRole("button", { name: "Start", exact: true })).toBeVisible();
    // Changing the threshold forces a measurement next tick even if this worker just checked the disk.
    const settings = await monitoringSettings(page);
    await expect(settings.getByLabel("Monitor this server")).toBeChecked();
    const level = settings.getByLabel("Disk alert level (% full)");
    await level.fill("91");
    await level.press("Tab");
    await expect(page.locator("#availability-result")).toHaveText("Monitoring settings saved.");

    await page.goto("/");
    const item = page.locator(".needs-attention__list li").filter({ hasText: `${path} is 95% full` });
    await expect(item).toBeVisible({ timeout: 45_000 });
    await expect(page.locator("#attention .needs-attention__error")).toHaveCount(0);
    await item.getByRole("link", { name: "Check disk space" }).click();
    await expect(page.getByRole("heading", { level: 1, name: "valheim" })).toBeVisible();
    const figure = page.locator(".overview-disk");
    const monitoring = page.getByRole("region", { name: "Monitoring" });
    await expect(figure.locator("code")).toHaveText(path);
    await expect(figure).toContainText("95% full");
    await expect(figure).toContainText("5 GiB free of 100 GiB");
    await expect(monitoring.locator(".metadata-list")).toContainText("Disk nearly full");

    // Keep the page open for the one-minute recheck. With no viewers Ludock waits five minutes.
    await disk(50);
    await expect(figure).toContainText("50% full", { timeout: 90_000 });
    await expect(monitoring).not.toContainText("Disk nearly full");
  } finally {
    await fake("/fake/disk", { path });
    await restoreServer(page, "valheim");
  }
});
