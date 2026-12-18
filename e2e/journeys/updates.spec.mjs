import { test, expect, asAdmin, dockerAction, openServer, submitTo } from "./fixtures.mjs";

asAdmin();

test("an update asks again if the game started while its confirmation was open", async ({ page, stoppedServer: server }) => {
  await openServer(page, server.name);
  await page.locator(".section-tabs").getByRole("link", { name: "Update" }).click();
  const form = page.locator("#update-panel form");
  await expect(form.getByRole("button", { name: "Update server" })).toBeHidden();
  await page.getByText("Update without checking", { exact: true }).click();
  await expect(form.locator(".metadata-list")).toContainText(server.image);
  await expect(form.getByLabel("Back up first")).toBeChecked();
  const warn = form.getByLabel("Warn players and wait 1 minute");
  await expect(warn).toBeHidden();
  const submit = form.getByRole("button", { name: "Update server" });
  const confirm = page.getByRole("dialog", { name: `Update ${server.name}?` });
  await submit.click();
  await expect(confirm).toBeVisible();
  await expect(confirm).not.toContainText("Connected players will be disconnected.");
  // The header catches up, but the open dialog never asked to disconnect players.
  await dockerAction(server.container, "start");
  await expect(page.locator("#detail-live .server-state")).toContainText("Running");
  await confirm.getByRole("button", { name: "Update server" }).click();
  await expect(page.locator("#update-status")).toContainText("The server is running now.");
  await expect(warn).toBeVisible();
  await expect(warn).toBeChecked();
  await submit.click();
  await expect(confirm).toContainText("Connected players will be disconnected. Ludock replaces the server with the newest image.");
  const body = await submitTo(page, "/servers/" + server.id + "/updates", confirm.getByRole("button", { name: "Update server" }));
  expect(body).toMatchObject({ warnPlayers: "true", createBackup: "true" });
  expect(body.bindingRevision).toBeTruthy();
});
