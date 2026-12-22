import { test, expect, asAdmin, openServer } from "./fixtures.mjs";

asAdmin();

test("pausing an update in another tab preserves the open schedule draft", { tag: "@smoke" }, async ({ page, ownServer }) => {
  await openServer(page, ownServer.name);
  await page.locator(".section-tabs").getByRole("link", { name: "Schedules" }).click();
  const form = page.locator("#schedule-form");
  await expect(form.locator("input[name=timezone]")).not.toHaveValue("");
  await form.getByLabel("Action").selectOption("update");
  await expect(form.getByLabel("Back up before replacing the server")).toBeChecked();
  await expect(page.locator("#schedule-preview")).toContainText("If the image is current, nothing happens.");
  await form.locator("#schedule-more summary").click();
  await form.getByLabel("Time zone").fill("Europe/Berlin");

  // A one-time run in the past is refused and the draft stays.
  await form.getByLabel("Once").check();
  await form.getByLabel("Date").fill("2020-01-01");
  await expect(page.locator("#schedule-preview")).toContainText("Choose a future date");
  await form.getByRole("button", { name: "Add schedule" }).click();
  await expect(page.locator("#schedule-form .alert--error")).toContainText("One-time schedules need a date and time in the future.");

  await form.getByLabel("On chosen days").check();
  await form.getByRole("button", { name: "Weekdays" }).click();
  await form.getByLabel("Time", { exact: true }).fill("05:30");
  await expect(form.getByLabel("Warn players in the game")).toBeChecked();
  await expect(page.locator("#schedule-preview")).toContainText("05:30 (Europe/Berlin)");
  await form.getByRole("button", { name: "Add schedule" }).click();

  const row = page.locator("#schedule-list tbody tr", { hasText: "weekdays" });
  await expect(row).toContainText("Update");
  await expect(row).toContainText("05:30, weekdays");
  await expect(row).toContainText("Warns players 5 and 1 minutes before");

  await row.getByRole("link", { name: "Edit" }).click();
  const time = form.getByLabel("Time", { exact: true });
  await time.fill("07:15");
  const other = await page.context().newPage();
  await other.goto("/servers/" + ownServer.id + "?tab=schedules");
  const same = other.locator("#schedule-list tbody tr");
  await same.getByRole("button", { name: "Pause" }).press("Enter");
  await expect(same.getByRole("button", { name: "Resume" })).toBeFocused();
  await page.evaluate(() => document.dispatchEvent(new Event("refresh")));
  await expect(row.locator("td").nth(2)).toHaveText("Paused");
  await expect(time).toHaveValue("07:15");

  await form.getByRole("button", { name: "Save changes" }).click();
  await expect(form.locator(".schedule-conflict")).toContainText("This schedule changed elsewhere. Your draft is still here");
  await expect(time).toHaveValue("07:15");
  await form.getByRole("button", { name: "Keep my draft" }).click();
  await expect(form.getByText("This schedule stays paused when saved.")).toBeVisible();
  await form.getByRole("button", { name: "Save changes" }).click();
  await expect(page).toHaveURL(/saved=saved/);
  await expect(row).toContainText("07:15, weekdays");
  await expect(row.locator("td").nth(2)).toHaveText("Paused");
});
