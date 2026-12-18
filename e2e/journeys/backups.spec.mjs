import { existsSync, mkdirSync, readFileSync, readlinkSync, symlinkSync, unlinkSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { cli } from "../cli.mjs";
import { test, expect, admin, asAdmin, serverRow, openServer, createBackup, submitTo, dataSaves, expectOperationSucceeded, fake, dockerAction, restoreServer } from "./fixtures.mjs";

asAdmin();
test.describe.configure({ mode: "parallel" });

async function menuItem(row, role, name) {
  await row.getByRole("button", { name: /^More actions for the backup/ }).click();
  return row.locator(".action-menu__content").getByRole(role, { name, exact: true });
}

async function checkBackup(page, row) {
  await (await menuItem(row, "button", "Check backup")).click();
  await page.getByRole("dialog", { name: "Check this backup?" }).getByRole("button", { name: "Check backup" }).click();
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
test("backing up, downloading, checking, restoring, and deleting a backup", { tag: "@smoke" }, async ({ page, composeServer: ownServer }) => {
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
  await expect(page.locator("main")).not.toContainText("How backups work");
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

  // The rest of the page works with a finished backup. A stopped game can make one immediately.
  await dockerAction(ownServer.container, "stop");
  await expect(page.locator(".detail-actions").getByRole("button", { name: "Start", exact: true })).toBeEnabled();
  await createBackup(page, ownServer.name);
  const details = page.locator("#selected-operation");
  const rows = page.locator("#backup-list tbody tr");
  await expect(rows).toHaveCount(1);
  // A complete backup needs no state of its own; the stored value never shows.
  await expect(rows.first().locator("td").nth(2)).not.toContainText("complete");
  await expect(rows.first().getByRole("link", { name: "Restore…" })).toBeVisible();
  await expect(page.locator("#create-backup")).toBeEnabled();
  await expect(page.locator("#backup-readiness")).toBeEmpty();

  const [download] = await Promise.all([page.waitForEvent("download"), page.getByRole("link", { name: "Download backup" }).click()]);
  // The name says which server and when, for finding it without Ludock.
  expect(download.suggestedFilename()).toMatch(new RegExp(`^${ownServer.name}-backup-\\d{8}-\\d{6}\\.tar$`));
  const archive = readFileSync(await download.path());
  expect(archive.subarray(257, 262).toString()).toBe("ustar");

  await page.getByRole("link", { name: "Dismiss" }).click();
  await expect(details).toHaveCount(0);

  // Checking the archive leaves the data alone. A restore replaces the
  // copy an earlier undo set aside, after naming it.
  const aside = "ludock-set-aside-6f9619ff-8b86-4011-b42d-00c04fc964ff";
  mkdirSync(join(ownServer.data, aside));
  await checkBackup(page, rows.first());
  await expect(details).toContainText("Ludock verified the original archive");
  await expect(details).toContainText("Backup from");
  expect(existsSync(join(ownServer.data, aside))).toBe(true);
  const check = page.url();
  await page.getByRole("link", { name: "Dismiss" }).click();
  await expect(page).toHaveURL(/\?tab=backups$/);
  await expect(rows.first().getByRole("link", { name: /^Check passed/ })).toBeVisible();

  await dockerAction(ownServer.container, "start");
  // Coverage links to the same check as the backup's own page.
  await page.goto("/settings");
  const coverage = page.locator("#backup-coverage");
  await coverage.locator("summary").click();
  await coverage.locator("li", { hasText: ownServer.name }).getByRole("link", { name: /^Check passed/ }).click();
  await expect(page).toHaveURL(check);
  await page.getByRole("link", { name: "Dismiss" }).click();
  await rows.first().getByRole("link", { name: "Restore…" }).click();
  const restore = page.locator("form.danger-panel");
  await expect(restore).toContainText(`The data folder holds copies Ludock set aside earlier: ${aside}. They are replaced with everything else, and stay in the safety backup taken before the restore.`);
  // Someone after one file is pointed to browsing this backup instead.
  await expect(restore.getByRole("link", { name: "Browse this backup" })).toHaveAttribute("href", /tab=backups&browse=/);
  const submit = restore.getByRole("button", { name: "Restore game data" });
  await expect(submit).toBeDisabled();
  // A name typed differently says it must match.
  const typed = restore.getByLabel(`Type ${ownServer.name} to confirm`);
  await typed.fill(ownServer.name.toUpperCase());
  await expect(restore.getByText("The name must match exactly, including capitals and spaces.")).toBeVisible();
  await typed.fill(ownServer.name);
  await expect(restore.getByText("The name must match exactly, including capitals and spaces.")).toBeHidden();
  // A restart outside Ludock keeps the typed name and warning choice.
  const warn = restore.getByLabel("Warn players and wait 1 minute");
  const disconnect = restore.getByText("Connected players will be disconnected.");
  await warn.uncheck();
  await dockerAction(ownServer.container, "stop");
  await expect(warn).toBeHidden();
  await expect(disconnect).toBeHidden();
  await dockerAction(ownServer.container, "start");
  await expect(disconnect).toBeVisible();
  await expect(warn).toBeVisible();
  await expect(warn).not.toBeChecked();
  await expect(typed).toHaveValue(ownServer.name);
  // A replacement needs a fresh restore form, even when its new name is already visible.
  await fake("/fake/recreate", [
    ["container", ownServer.container],
    ["label", `ludock.name=${ownServer.name}   world`],
    ["label", "ludock.console=disabled"],
  ]);
  ownServer.name += " world";
  await expect(page.getByRole("heading", { level: 1 })).toHaveText(ownServer.name);
  await submit.click();
  await expect(page.locator("#detail-status")).toContainText("changed in Docker");
  await expect(restore).toHaveCount(0);
  await rows.first().getByRole("link", { name: "Restore…" }).click();
  await expect(submit).toBeDisabled();
  await expect(disconnect).toBeVisible();
  await expect(warn).toBeHidden();
  await restore.getByLabel(`Type ${ownServer.name} to confirm`).fill(ownServer.name);
  await submit.click();
  await expect(page).toHaveURL(/\?tab=backups&operation=/);
  await expectOperationSucceeded(page);
  await expect(details).toContainText("Save skipped: console unavailable.");
  expect(existsSync(join(ownServer.data, aside))).toBe(false);

  // The restore kept a safety backup of the replaced data.
  await expect(rows).toHaveCount(2);
  // Its Activity entry offers that backup, here and on its own page.
  await expect(rows.first()).toContainText("Taken before a restore");
  const safety = await rows.first().locator('a[href$="/download"]').getAttribute("href");
  const offered = (scope) => scope.getByRole("link", { name: "Download the backup taken before this restore" });
  await expect(offered(details)).toHaveAttribute("href", safety);
  const backupsTab = page.url();
  await details.getByRole("link", { name: "Open on its own page" }).click();
  await expect(offered(page.locator("#operation-summary"))).toHaveAttribute("href", safety);
  await page.goto(backupsTab);
  // The overview's last backup is the owner's own, not the newer safety backup.
  const lastBackup = page.locator(".overview-facts div", { has: page.locator("dt", { hasText: "Last backup" }) });
  await page.locator(".section-tabs").getByRole("link", { name: "Overview" }).click();
  await expect(lastBackup).not.toContainText("Taken before");
  await page.goto(backupsTab);
  await expect(page.locator("form.danger-panel")).toHaveCount(0);
  // Each backup has one button; the rest are in its menu.
  await expect(rows.last().locator(".backup-row__actions > .secondary-btn")).toHaveText(["Restore…"]);
  // The delete response itself must update both the notice and the list.
  await page.route(/\/fragments\/servers\/[^/]+\/backups(?:\?|$)/, route => route.fulfill({ status: 204 }));
  await (await menuItem(rows.last(), "button", "Delete")).click();
  await page.getByRole("dialog", { name: "Delete this backup?" }).getByRole("button", { name: "Delete backup" }).click();
  await expect(page.locator("#detail-status")).toHaveText("Backup deleted.");
  expect(await rows.count()).toBe(1);
  await page.unrouteAll();
  // With only the safety backup left, the overview says what it is.
  await page.locator(".section-tabs").getByRole("link", { name: "Overview" }).click();
  await expect(lastBackup).toContainText("Taken before a restore");

  // A restart from the server list can take a backup first.
  await page.goto("/");
  const row = serverRow(page, ownServer.name);
  await row.getByRole("button", { name: /More actions/ }).click();
  await row.getByRole("button", { name: "Restart…" }).click();
  const restart = page.getByRole("dialog", { name: `Restart ${ownServer.name}?` });
  await expect(row.locator(".action-menu__content")).toBeHidden();
  await restart.getByLabel("Back up first").check();
  const request = await submitTo(page, `/servers/${ownServer.id}/restart`, restart.getByRole("button", { name: "Restart server" }));
  expect(request.createBackup).toBe("true");
  expect(request.bindingRevision).toBeTruthy();
});

test("browsing a backup, downloading one file, and restoring it alone", async ({ page, member, ownServer }) => {
  const folder = join(ownServer.data, "restore-one");
  const level = join(folder, "world", "level.dat");
  const notes = join(folder, "notes.txt");
  rmSync(folder, { recursive: true, force: true });
  mkdirSync(join(folder, "world"), { recursive: true });
  writeFileSync(level, "yesterday's world");
  writeFileSync(notes, "yesterday's notes");
  const link = join(folder, "current");
  symlinkSync("private-world-target", link);
  mkdirSync(join(folder, "chunks"));
  for (let index = 1; index <= 501; index++) writeFileSync(join(folder, "chunks", `chunk-${index}.dat`), "");

  await openServer(page, ownServer.name);
  await page.locator(".section-tabs").getByRole("link", { name: "Backups" }).click();
  await expect(page.locator("#create-backup")).toBeEnabled();
  // Docker stops the game after the page loads and starts it again while
  // the owner is deciding whether to restore the link.
  const actions = page.locator(".detail-actions");
  const stop = actions.getByRole("button", { name: "Stop", exact: true });
  const start = actions.getByRole("button", { name: "Start", exact: true });
  await dockerAction(ownServer.container, "stop");
  await expect(start).toBeEnabled();
  await page.getByRole("button", { name: "Create backup" }).click();
  const backup = page.getByRole("dialog", { name: `Back up ${ownServer.name}?` });
  await expect(backup.getByLabel("Warn players and wait 1 minute")).toHaveCount(0);
  await backup.getByRole("button", { name: "Create backup" }).click();
  await expectOperationSucceeded(page);
  await page.getByRole("link", { name: "Dismiss" }).click();
  writeFileSync(level, "today's world");
  writeFileSync(notes, "today's notes");
  unlinkSync(link);
  symlinkSync("changed", link);

  const rows = page.locator("#backup-list tbody tr");
  await (await menuItem(rows, "link", "Browse files")).click();
  await expect(page.getByRole("heading", { name: /^Backup from/ })).toBeVisible();
  const names = page.locator("#backup-folder .file-row__name");
  await expect(names.filter({ hasText: "restore-one" })).toContainText("506 items");
  await page.getByRole("link", { name: "restore-one", exact: true }).click();
  await expect(names).toHaveText(["chunks 501 items", "world 1 item", "current symbolic link", "notes.txt"]);

  await expect(page.locator("#backup-folder")).not.toContainText("private-world-target");
  const browseURL = page.url();
  const linkRow = page.locator("#backup-folder .file-row").filter({ has: page.getByRole("button", { name: "Actions for current" }) });
  const linkActions = linkRow.getByRole("button", { name: "Actions for current" });
  const restore = linkRow.getByRole("button", { name: "Restore…" });
  await linkActions.click();
  await expect(linkRow.getByRole("link", { name: "Download" })).toHaveCount(0);
  await restore.click();
  const restoreLink = page.getByRole("dialog", { name: "Restore the symbolic link “current”?" });
  await expect(restoreLink).not.toContainText("Connected players will be disconnected.");
  await dockerAction(ownServer.container, "start");
  await expect(stop).toBeEnabled();
  await restoreLink.getByRole("button", { name: "Restore symbolic link" }).click();
  await expect(page.locator("#detail-status")).toContainText("The server is running now.");
  expect(readlinkSync(link)).toBe("changed");
  await linkActions.click();
  await restore.click();
  await expect(restoreLink).toContainText("Connected players will be disconnected.");
  await expect(restoreLink.getByLabel("Warn players and wait 1 minute")).toBeChecked();
  await restoreLink.getByLabel("Back up first").uncheck();
  const sent = await submitTo(page, `/servers/${ownServer.id}/restores`,
    restoreLink.getByRole("button", { name: "Restore symbolic link" }));
  expect(sent).toMatchObject({ backupId: new URL(browseURL).searchParams.get("browse"),
    item: "restore-one/current", warnPlayers: "true" });
  expect(sent.root).toBeTruthy();
  expect(sent.createBackup).toBeUndefined();
  expect(sent.expectedStopped).toBeUndefined();
  await dockerAction(ownServer.container, "stop");
  await expect(start).toBeEnabled();

  // Items past the first page can be restored too.
  await page.getByRole("link", { name: "chunks", exact: true }).click();
  await expect(page.locator("#backup-folder [role=status]")).toHaveText("Showing 500 of 501 items");
  const search = page.getByLabel("Search this folder");
  await search.fill("501.DAT");
  await search.press("Enter");
  await expect(names).toHaveText(["chunk-501.dat"]);
  await page.getByRole("link", { name: "Clear search" }).press("Enter");
  await expect(search).toBeFocused();
  await page.getByRole("button", { name: "Show 1 more" }).press("Space");
  const last = page.locator("#backup-folder .file-row", { hasText: "chunk-501.dat" });
  await expect(last.getByRole("button", { name: "Actions for chunk-501.dat" })).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(last.getByRole("button", { name: "Restore…" })).toBeVisible();
  await page.locator(".file-breadcrumbs").getByRole("link", { name: "restore-one" }).click();
  await page.getByRole("link", { name: "world", exact: true }).click();
  await expect(page.locator(".file-breadcrumbs a[aria-current=page]")).toHaveText("world");
  const row = page.locator("#backup-folder .file-row", { hasText: "level.dat" });
  await expect(row).toContainText("17 B");

  await row.getByRole("button", { name: "Actions for level.dat" }).click();
  const [download] = await Promise.all([page.waitForEvent("download"), row.getByRole("link", { name: "Download" }).click()]);
  expect(download.suggestedFilename()).toBe("level.dat");
  expect(readFileSync(await download.path(), "utf8")).toBe("yesterday's world");

  await row.getByRole("button", { name: "Actions for level.dat" }).click();
  await row.getByRole("button", { name: "Restore…" }).click();
  const confirm = page.getByRole("dialog", { name: "Restore the file “level.dat”?" });
  await expect(confirm).toContainText(`replaces ${level}`);
  await expect(confirm).not.toContainText("Connected players will be disconnected.");
  await expect(confirm.getByLabel("Back up first")).toBeChecked();
  await confirm.getByRole("button", { name: "Restore file" }).click();
  await expectOperationSucceeded(page);
  await expect(page.locator("#selected-operation")).toContainText("restore-one/world/level.dat");
  expect(readFileSync(level, "utf8")).toBe("yesterday's world");
  expect(readFileSync(notes, "utf8")).toBe("today's notes");
  await expect(start).toBeEnabled();
  // Only the file restore asked for a safety backup.
  await page.getByRole("link", { name: "Dismiss" }).click();
  await expect(rows).toHaveCount(2);
  await expect(rows.first()).toContainText("Taken before a restore");

  // Someone who may create backups but isn't an administrator is offered
  // none of a backup's contents.
  const { page: operator } = await member(ownServer, "backups.create");
  await openServer(operator, ownServer.name);
  await operator.locator(".section-tabs").getByRole("link", { name: "Backups" }).click();
  await expect(operator.locator("#backup-retention")).toBeVisible();
  await expect(operator.locator("#backup-list")).toHaveCount(0);
  await expect(operator.getByRole("link", { name: "Browse files" })).toHaveCount(0);
});

test("keeping and releasing a backup updates another open tab", async ({ page, stoppedServer: ownServer }) => {
  await openServer(page, ownServer.name);
  await page.locator(".section-tabs").getByRole("link", { name: "Backups" }).click();
  const retention = page.locator("#backup-retention");
  await retention.getByText("Which backups Ludock keeps").click();
  await expect(retention).toContainText("The 3 newest, plus the last one of each of the 7 most recent days");
  await expect(retention).toContainText("Backups you keep are never removed.");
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

test("retrying a failed copy and following the latest check from the backup list", async ({ page, stoppedServer: ownServer }) => {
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
  // A folder chosen by hand isn't one Ludock found.
  await expect(page.locator("#backup-storage")).not.toContainText("Ludock found this folder");
  // The copier works through game backups before Ludock's own data.
  await expect(page.locator("#ludock-data-save")).toContainText("Copied to the second folder", { timeout: 45_000 });
  const saved = dataSaves(copyFolder).at(-1);
  expect(saved).toBeDefined();
  expect(readFileSync(join(copyFolder, saved))).toEqual(readFileSync(join(backupFolder, saved)));

  mkdirSync(join(ownServer.data, "village"));
  writeFileSync(join(ownServer.data, "village", "level.dat"), "a saved world");
  await openServer(page, ownServer.name);
  await page.locator(".section-tabs").getByRole("link", { name: "Backups" }).click();
  const rows = page.locator("#backup-list tbody tr");
  renameSync(copyFolder, `${copyFolder}.away`);
  try {
    await createBackup(page, ownServer.name);
    await page.getByRole("link", { name: "Dismiss" }).click();
    await expect(rows.first()).toContainText("Second copy failed", { timeout: 30_000 });
  } finally {
    renameSync(`${copyFolder}.away`, copyFolder);
  }
  const href = await rows.first().getByRole("link", { name: "Download", includeHidden: true }).getAttribute("href");
  const id = href.split("/")[4];
  const row = page.locator("#backup-list tbody tr", { has: page.locator(`a[href^="${href}"]`) });
  await row.getByRole("button", { name: "Retry now" }).click();
  await expect(row).toContainText("Second copy saved", { timeout: 30_000 });
  const original = join(backupFolder, `${id}.tar`);
  const copy = join(copyFolder, `${id}.tar`);
  expect(readFileSync(copy)).toEqual(readFileSync(original));

  // Keep the selected copy as the owner navigates, even if a damaged original returns.
  rmSync(original);
  await page.reload();
  await expect(row).toContainText("Missing or damaged in the backup folder; using the second copy");
  await (await menuItem(row, "link", "Browse files")).click();
  await expect(page.locator(".backup-browser .alert--warning")).toContainText("reading the second copy");
  const damaged = readFileSync(copy);
  damaged[0] ^= 1;
  writeFileSync(original, damaged);
  await page.getByRole("link", { name: "village", exact: true }).click();
  await expect(page.locator("#backup-folder")).toContainText("level.dat");
  await page.getByRole("link", { name: "All backups" }).click();

  await checkBackup(page, row);
  const second = page.locator("#selected-operation").getByRole("link", { name: "Download second copy" });
  await expect(second).toHaveAttribute("href", `${href}?copy=1`);
  await page.getByRole("link", { name: "Dismiss" }).click();
  await expect(row.getByRole("link", { name: /^Second copy passed/ })).toBeVisible();
  await expect(await menuItem(row, "link", "Download second copy")).toHaveAttribute("href", `${href}?copy=1`);
  await page.keyboard.press("Escape");

  // A later failure replaces the earlier success for this backup.
  writeFileSync(copy, damaged);
  await checkBackup(page, row);
  await expect(page.locator("#selected-operation")).toContainText("Failed");
  await page.getByRole("link", { name: "Dismiss" }).click();
  await expect(row.getByRole("link", { name: /^Check failed/ })).toBeVisible();
  await expect(rows.getByRole("link", { name: /^Second copy passed/ })).toHaveCount(0);
  await expect(row.getByRole("link", { name: "Download", exact: true, includeHidden: true })).toHaveAttribute("href", href);

  await chooseCopy("No second copy");
  await expect(page.locator("#backup-storage")).not.toContainText("Second copy in");
});

test("a backup Docker fails says so plainly, and the Backups tab shows it until one succeeds", async ({ page }) => {
  await openServer(page, "valheim");
  await page.locator(".detail-actions").getByRole("button", { name: "Start" }).click();
  await expect(page.locator(".detail-actions").getByRole("button", { name: "Stop" })).toBeVisible();
  try {
    await page.locator(".section-tabs").getByRole("link", { name: "Backups" }).click();
    await expect(page.locator("#create-backup")).toBeEnabled({ timeout: 45_000 });
    await fake("/fake/fault", { match: "^POST .*/containers/create", status: "500" });
    try {
      await page.getByRole("button", { name: "Create backup" }).click();
      await page.getByRole("dialog", { name: "Back up valheim?" }).getByRole("button", { name: "Create backup" }).click();
      const selected = page.locator("#selected-operation");
      await expect(selected).toContainText("Failed", { timeout: 45_000 });
      // Docker failed, not the server's folders.
      await expect(selected).toContainText("Docker reported an error when Ludock started its helper for the server’s files");
      await expect(selected).not.toContainText("data folders");
    } finally {
      await fake("/fake/fault", { clear: "1" });
    }
    await page.goto("/settings");
    const coverage = page.locator("#backup-coverage");
    await coverage.locator("summary").click();
    const valheim = coverage.locator("li", { hasText: "valheim" });
    await expect(valheim).toContainText("Last attempt failed");
    await valheim.getByRole("link", { name: "valheim" }).click();
    const failed = page.locator("#backup-last-failed");
    await expect(failed).toContainText(/^The last backup, started \S.*, failed\./);
    await failed.getByRole("link", { name: "See what happened" }).click();
    await expect(page).toHaveURL(/\?tab=activity&operation=/);
    await expect(page.locator("#selected-operation")).toContainText("Docker reported an error");

    // The server went back to running, and Valheim saves on its own stop.
    await page.locator(".section-tabs").getByRole("link", { name: "Backups" }).click();
    await expect(page.locator("#create-backup")).toBeEnabled({ timeout: 45_000 });
    await createBackup(page, "valheim");
    await expect(page.locator("#selected-operation")).toContainText("The game saves its world when it stops.");
    await expect(page.locator("#selected-operation")).not.toContainText("No save command");
    await expect(failed).toHaveCount(0);
  } finally {
    await restoreServer("valheim");
  }
});
