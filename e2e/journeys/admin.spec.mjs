import { test, expect, asAdmin, createMember } from "./fixtures.mjs";

asAdmin();
test.describe.configure({ mode: "parallel" });

test("backup limits reject incomplete numbers and keep focus while saving", async ({ page }) => {
  await page.goto("/settings");
  const backups = page.locator("#backup-settings-form");
  const storage = page.locator("#backup-storage");
  await expect(storage).not.toContainText("Total limit");
  await page.locator("#advanced-settings > summary").click();
  const limit = backups.getByLabel("Total limit for all backups (GiB)");
  const save = backups.getByRole("button", { name: "Save backup settings" });
  // Each section's Save waits for a change to it.
  await expect(limit).toHaveValue("");
  await expect(save).toBeDisabled();
  await limit.pressSequentially("-");
  await expect(save).toBeEnabled();
  await save.click();
  expect(await limit.evaluate((field) => field.validationMessage)).not.toBe("");
  // While a section saves, it can't change, so nothing typed meanwhile is
  // lost when the saved section comes back.
  let answer;
  const answered = new Promise((done) => { answer = done; });
  await page.route("**/settings/backups", async (route) => { await answered; await route.continue(); });
  const reserve = backups.getByLabel("Minimum free space (GiB)");
  const reserved = await reserve.inputValue();
  await limit.fill("2.5");
  await Promise.all([page.waitForRequest("**/settings/backups"), save.click()]);
  await reserve.click();
  await page.keyboard.type("9");
  await expect(reserve).toHaveValue(reserved);
  answer();
  await expect(backups.locator(".alert--success")).toContainText("Backup settings saved.");
  await page.unroute("**/settings/backups");
  await expect(reserve).toHaveValue(reserved);
  await expect(reserve).toBeEditable();
  await expect(reserve).toBeFocused();
  await expect(storage).toContainText("Total limit2.5 GiB");
  await expect(save).toBeDisabled();
  // An incomplete number must not clear a saved limit.
  await limit.fill("");
  await limit.pressSequentially("-");
  await save.click();
  expect(await limit.evaluate((field) => field.validity.badInput)).toBe(true);
  await limit.fill("");
  await save.click();
  await expect(storage).not.toContainText("Total limit");
});

test("someone made an administrator while a deletion is answering stays one", async ({ page }) => {
  await createMember("alice", "alice-password-123");
  await createMember("bob", "bob-password-1234");
  await page.goto("/users");
  // Alice's deletion is done on the server, but its answer arrives last.
  let release;
  const held = new Promise((resolve) => { release = resolve; });
  await page.route(/\/users\/[^/]+\/delete$/, async (route) => {
    const response = await route.fetch();
    await held;
    await route.fulfill({ response });
  });
  const alice = page.locator(".user-row", { hasText: "alice" });
  await alice.getByRole("button", { name: "Delete" }).click();
  await page.getByRole("dialog", { name: "Delete alice?" }).getByRole("button", { name: "Delete user" }).click();
  const bob = page.locator(".user-row", { hasText: "bob" });
  const promoted = page.waitForResponse(/\/users\/[^/]+\/access$/);
  await bob.getByRole("button", { name: "Make administrator" }).click();
  await page.getByRole("dialog", { name: "Make bob an administrator?" }).getByRole("button", { name: "Make administrator" }).click();
  await promoted;
  const deleted = page.waitForResponse(/\/users\/[^/]+\/delete$/);
  release();
  await deleted;
  await expect(bob.getByRole("button", { name: "Make member" })).toBeVisible();
  await expect(bob).toContainText("Administrator · every server and setting");
});
