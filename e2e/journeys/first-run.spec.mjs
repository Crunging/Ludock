import { test, expect, admin, fake } from "./fixtures.mjs";
import { freshStack } from "../setup.mjs";

test("a new owner confirms nightly backups for the servers found at setup", async ({ session }, info) => {
  const stack = await freshStack(info.parallelIndex, { open: true });
  let page;
  try {
    page = await session({ baseURL: stack.env.LUDOCK_E2E_URL, timezoneId: "Europe/Berlin" });
    // A new install opens on setup, which needs no code from the log yet.
    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Set up Ludock" })).toBeVisible();
    await expect(page.getByText("For the first 10 minutes after Ludock starts, anyone who can open this page can set it up.")).toBeVisible();
    await expect(page.getByLabel("Setup code")).toHaveCount(0);
    await page.getByLabel("Username").fill(admin.username);
    await page.getByLabel("Password", { exact: true }).fill(admin.password);
    await page.getByLabel("Confirm password").fill(admin.password);
    await page.getByRole("button", { name: "Create administrator" }).click();
    await expect(page.getByRole("heading", { level: 1, name: "Servers" })).toBeVisible();
    const checklist = page.getByRole("region", { name: "Finish setting up" });
    await expect(checklist.locator("li strong")).toHaveText(["Get alerts", "Back up your servers", "Restart servers that stop answering",
      "Check the address players use", "Add the servers Ludock didn’t find", "Protect your sign-in"]);
    const backups = checklist.locator("li", { has: page.getByText("Back up your servers", { exact: true }) });
    await backups.getByRole("button", { name: "Back up every night" }).click();
    const dialog = page.getByRole("dialog", { name: "Back up the selected servers every night?" });
    await expect(dialog).toContainText("for everyone to leave");
    await expect(dialog).toContainText("Each running server goes offline for a few minutes during its backup, then goes back to how it was.");
    // The replacement keeps its name and slot. Review both servers again.
    await fake("/fake/recreate", { container: "valheim" }, stack.env.LUDOCK_E2E_SOCKET);
    await dialog.getByRole("button", { name: "Back up every night" }).click();
    await expect(checklist).toContainText("Backup plans changed. No schedules were added.");
    await backups.getByRole("button", { name: "Back up every night" }).click();
    await dialog.getByRole("button", { name: "Back up every night" }).click();
    await expect(backups).toHaveCount(0);
    // A refresh from the replacement can arrive just after the confirmation.
    await page.evaluate(() => new Promise(resolve => {
      const list = document.querySelector("#checklist");
      list.addEventListener("htmx:finally:request", () => resolve(), { once: true });
      document.body.dispatchEvent(new Event("refresh", { bubbles: true }));
    }));
    await expect(checklist.locator(".alert--success")).toHaveText(
      "Nightly backups scheduled: Survival at 04:00, valheim at 04:15 (Europe/Berlin).");
  } finally {
    // Close the dashboard's event stream before stopping its server.
    await page?.close();
    await stack.stop();
  }
});
