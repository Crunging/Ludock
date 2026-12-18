import { renameSync, rmSync } from "node:fs";
import { join } from "node:path";
import { cli } from "../cli.mjs";
import { test, expect, admin, asAdmin, openServer, createBackup, submitTo, fake, dockerAction } from "./fixtures.mjs";

asAdmin();
test.describe.configure({ mode: "parallel" });

async function menuItem(row, role, name) {
  await row.getByRole("button", { name: /^More actions for the backup/ }).click();
  return row.locator(".action-menu__content").getByRole(role, { name, exact: true });
}

test("a backup made from the command line can be kept in the open panel", { tag: ["@cli", "@smoke"] }, async ({ page, stoppedServer: server }) => {
  const ludock = cli();
  await ludock(["login", admin.username, "--password-stdin"], admin.password + "\n");
  try {
    await openServer(page, server.name);
    await page.getByRole("link", { name: "Last backup" }).click();
    const list = page.locator("#backup-list");
    await expect(list).toBeVisible();
    await page.locator("#create-backup").click();
    const dialog = page.getByRole("dialog", { name: /Back up/ });
    await dialog.getByText("Command line", { exact: true }).click();
    const line = await dialog.locator("code").textContent();
    expect(line).toBe("ludock backups create " + server.id + " --wait");
    await dialog.getByRole("button", { name: "Cancel" }).click();
    const job = await ludock([...line.split(" ").slice(1), "--yes"]);
    expect(job).toMatchObject({ status: "succeeded", serverId: server.id });
    const row = list.locator("tbody tr");
    await expect(row).toHaveCount(1, { timeout: 20_000 });
    await (await menuItem(row, "link", "Keep…")).click();
    const keep = page.locator("#keep-backup");
    await keep.getByLabel(/Note/).fill("before the map change");
    await keep.getByRole("button", { name: "Keep backup" }).click();
    await expect(row).toContainText("before the map change");
    const archives = await ludock(["backups", "list", server.id]);
    expect(archives.items).toMatchObject([{ id: job.result.backupId, note: "before the map change" }]);
    await ludock(["backups", "release", server.id, job.result.backupId, "--yes"]);
    await expect(row).not.toContainText("before the map change", { timeout: 20_000 });
  } finally {
    await ludock(["logout"]);
  }
});

// A Compose server uses its service name for the restore confirmation.
test("a late readiness check keeps the player warning shown in the backup dialog", { tag: "@smoke" }, async ({ page, ownServer }) => {
  // The game recovers before the readiness check, while the header still
  // shows it restarting. The backup must offer to warn players.
  await fake("/fake/crashloop", { container: ownServer.container });
  await openServer(page, ownServer.name);
  const live = "**/fragments/servers/*/live?*";
  await page.route(live, (route) => route.fulfill({ status: 204 }));
  await page.route("**/backups/preflight", async (route) => {
    await dockerAction(ownServer.container, "stop");
    await dockerAction(ownServer.container, "start");
    await route.continue();
  }, { times: 1 });
  const tab = page.locator(".section-tabs").getByRole("link", { name: "Backups" });
  await tab.click();
  // A server that is ready says nothing about readiness.
  await expect(page.locator("#create-backup")).toBeEnabled();
  await expect(page.locator("#detail-live .server-state")).toContainText("Keeps restarting");
  await expect(page.locator("#backup-readiness")).toBeEmpty();
  // An earlier readiness check can finish while the dialog is open.
  // Confirm must still send the choices shown in that dialog.
  let release;
  const held = new Promise((resolve) => { release = resolve; });
  await page.route("**/backups/preflight", async (route) => {
    await held;
    await route.continue();
  });
  await page.evaluate(() => {
    htmx.ajax("GET", location.pathname.replace("/servers/", "/fragments/servers/") + "/backups/preflight",
      { target: "#backup-readiness", swap: "outerHTML" });
  });
  await page.getByRole("button", { name: "Create backup" }).click();
  const confirm = page.getByRole("dialog", { name: `Back up ${ownServer.name}?` });
  await expect(confirm).toContainText("Connected players will be disconnected.");
  await expect(confirm.getByLabel("Warn players and wait 1 minute")).toBeChecked();
  await page.unroute(live);
  const preflight = page.waitForResponse("**/backups/preflight");
  release();
  await preflight;
  await page.unroute("**/backups/preflight");
  const sent = await submitTo(page, `/servers/${ownServer.id}/backups`, confirm.getByRole("button", { name: "Create backup" }));
  expect(sent.warnPlayers).toBe("true");
  expect(sent.expectedStopped).toBeUndefined();
  expect(sent.bindingRevision).toBeTruthy();
});

test("a refused delete picks up the keep and release from the other tab", async ({ page, stoppedServer: ownServer }) => {
  await openServer(page, ownServer.name);
  await page.locator(".section-tabs").getByRole("link", { name: "Backups" }).click();
  await createBackup(page, ownServer.name);
  await page.getByRole("link", { name: "Dismiss" }).click();

  const row = page.locator("#backup-list tbody tr");
  const remove = row.getByRole("button", { name: "Delete", includeHidden: true });
  await expect(remove).toBeEnabled();
  const other = await page.context().newPage();
  await other.goto(page.url());
  const otherRow = other.locator("#backup-list tbody tr");
  await (await menuItem(otherRow, "link", "Keep…")).click();
  const keep = other.locator("#keep-backup");
  await expect(keep).toContainText("Ludock never removes a kept backup");
  await keep.getByLabel(/Note/).fill("before 1.21 update");

  // A list received while Delete is pending must still be shown after its refusal.
  let capture;
  const deleting = new Promise(resolve => { capture = resolve; });
  await page.route("**/backups/*/delete", capture, { times: 1 });
  await (await menuItem(row, "button", "Delete")).click();
  await page.getByRole("dialog").getByRole("button", { name: "Delete backup" }).click();
  const request = await deleting;
  const refresh = page.waitForResponse(/\/fragments\/servers\/[^/]+\/backups\?/);
  await keep.getByRole("button", { name: "Keep backup" }).click();
  await expect(keep).toHaveCount(0);
  await expect(otherRow).toContainText("before 1.21 update");
  await (await refresh).finished();
  await expect(row.getByRole("button", { name: "Deleting…", includeHidden: true })).toBeDisabled();
  await request.continue();
  await expect(page.locator("#detail-status")).toContainText("This backup is kept.");
  await expect(row).toContainText("before 1.21 update");
  await expect(row).toContainText("Kept");
  await expect(remove).toBeDisabled();
  await expect(page.locator("#backup-usage")).toContainText("of it in kept backups");

  await (await menuItem(row, "button", "Release")).click();
  await expect(page.locator("#detail-status")).toContainText("Backup released.");
  await expect(row).not.toContainText("before 1.21 update");
  await expect(remove).toBeEnabled();
  await expect(page.locator("#backup-usage")).not.toContainText("kept");
  await expect(otherRow).not.toContainText("before 1.21 update");
});

test("a retried copy becomes available to download and restore in the open panel", async ({ page, stoppedServer: server }) => {
  const backupFolder = join(process.env.LUDOCK_E2E_DIR, "backups");
  const copyFolder = join(process.env.LUDOCK_E2E_DIR, "copies");
  const settings = page.locator("#backup-settings-form");
  const chooseCopy = async (label) => {
    await page.goto("/settings");
    await page.locator("#advanced-settings > summary").click();
    await settings.getByLabel("Also copy backups to").selectOption({ label });
    await settings.getByRole("button", { name: "Save backup settings" }).click();
    await expect(settings.locator(".alert--success")).toContainText("Backup settings saved.");
  };
  await chooseCopy(copyFolder);
  await expect(page.locator("#backup-storage")).toContainText(`Second copy in${copyFolder}`);
  // The copier works through game backups before Ludock's own data.
  await expect(page.locator("#ludock-data-save")).toContainText("Copied to the second folder", { timeout: 45_000 });
  await openServer(page, server.name);
  await page.locator(".section-tabs").getByRole("link", { name: "Backups" }).click();
  const rows = page.locator("#backup-list tbody tr");
  renameSync(copyFolder, `${copyFolder}.away`);
  try {
    await createBackup(page, server.name);
    await page.getByRole("link", { name: "Dismiss" }).click();
    await expect(rows.first()).toContainText("Second copy failed", { timeout: 30_000 });
  } finally {
    renameSync(`${copyFolder}.away`, copyFolder);
  }
  const row = rows.first();
  await row.getByRole("button", { name: "Retry now" }).click();
  await expect(row).toContainText("Second copy saved", { timeout: 30_000 });
  const id = (await row.getAttribute("id")).slice("backup-".length);
  rmSync(join(backupFolder, id + ".tar"));
  await page.reload();
  await expect(row).toContainText("Missing or damaged in the backup folder; using the second copy");
  const download = await menuItem(row, "link", "Download");
  const [archive] = await Promise.all([page.waitForEvent("download"), download.click()]);
  expect(archive.suggestedFilename()).toContain(server.name);
  expect(await archive.failure()).toBeNull();
  await row.getByRole("link", { name: "Restore…" }).click();
  const restore = page.locator("form.danger-panel");
  const submit = restore.getByRole("button", { name: "Restore game data" });
  await expect(submit).toBeDisabled();
  // A name typed differently says it must match.
  const typed = restore.getByLabel(`Type ${server.name} to confirm`);
  await typed.fill(server.name.toUpperCase());
  await expect(restore.getByText("The name must match exactly, including capitals and spaces.")).toBeVisible();
  await typed.fill(server.name);
  await expect(restore.getByText("The name must match exactly, including capitals and spaces.")).toBeHidden();
  const body = await submitTo(page, "/servers/" + server.id + "/restores", submit);
  expect(body).toMatchObject({ backupId: id, confirmation: server.name, shownName: server.name });
  expect(body.bindingRevision).toBeTruthy();
  expect(body.warnPlayers).toBeUndefined();

  await chooseCopy("No second copy");
  await expect(page.locator("#backup-storage")).not.toContainText("Second copy in");
});
