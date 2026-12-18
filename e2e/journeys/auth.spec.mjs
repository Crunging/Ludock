import { test, expect, admin } from "./fixtures.mjs";

test("signing in, returning to the requested page, and signing out", { tag: "@smoke" }, async ({ page }) => {
  await page.goto("/activity?status=failed");
  await expect(page).toHaveURL(/\/login\?next=/);
  await expect(page.getByRole("heading", { name: "Sign in to Ludock" })).toBeVisible();

  await page.getByLabel("Username").fill(admin.username);
  await page.getByLabel("Password", { exact: true }).fill("not the right password");
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.locator(".login-card__error")).toContainText("Invalid username or password");

  await page.getByLabel("Password", { exact: true }).fill(admin.password);
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page).toHaveURL(/\/activity\?status=failed$/);
  await expect(page.getByRole("heading", { name: "Activity" })).toBeVisible();

  await page.getByRole("button", { name: "Sign out" }).first().click();
  await expect(page).toHaveURL(/\/login$/);
  await page.goto("/");
  await expect(page).toHaveURL(/\/login/);
});
