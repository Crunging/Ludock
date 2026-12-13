import { existsSync, mkdirSync, readdirSync, readFileSync, readlinkSync, symlinkSync, unlinkSync, renameSync, rmSync, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { test, expect, asAdmin, serverRow, openServer, expectOperationSucceeded, signIn, createUser, shareServer, fake, dockerAction, restoreServer } from "./fixtures.mjs";

asAdmin();

/** Opens a backup row's menu and returns the named item in it. */
async function menuItem(row, role, name) {
  await row.getByRole("button", { name: /^More actions for the backup/ }).click();
  return row.locator(".action-menu__content").getByRole(role, { name, exact: true });
}

async function checkBackup(page, row) {
  await (await menuItem(row, "button", "Check backup")).click();
  await page.getByRole("dialog", { name: "Check this backup?" }).getByRole("button", { name: "Check backup" }).click();
}

// Each journey backs up a server of its own; the backup settings they
// change are shared, so the file runs in order.

// Compose made this one, so it is called, and its restore is typed, by its
// service's name rather than its container's.
test("backing up, downloading, checking, restoring, and deleting a backup", async ({ page, composeServer: ownServer }) => {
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
  await page.locator(".section-tabs").getByRole("link", { name: "Backups" }).click();
  // A server that is ready says nothing about readiness.
  await expect(page.locator("#create-backup")).toBeEnabled();
  await expect(page.locator("#detail-live .server-state")).toContainText("Keeps restarting");
  await expect(page.locator("#backup-readiness")).toBeEmpty();
  await expect(page.locator("main")).not.toContainText("How backups work");
  // A readiness check that answers while the confirmation is open leaves
  // the button it would send in place, so confirming still starts the backup.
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
  await confirm.getByRole("button", { name: "Create backup" }).click();
  // Progress shows where the backup started, and the tab catches up once
  // it finishes.
  await expect(page).toHaveURL(/\?tab=backups&operation=/);
  await expect(page.locator(".section-tabs").getByRole("link", { name: "Backups" })).toHaveAttribute("aria-current", "page");
  await expectOperationSucceeded(page);
  // The copy holds what the game last saved, so it is asked to save first.
  await expect(page.locator("#selected-operation")).toContainText("Save command sent before stopping.");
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
  await expect(page.locator("#selected-operation")).toHaveCount(0);
  await expect(page).toHaveURL(/\?tab=backups$/);

  // Checking the archive leaves the data alone. A restore replaces the
  // copy an earlier undo set aside, after naming it.
  const aside = "ludock-set-aside-6f9619ff-8b86-4011-b42d-00c04fc964ff";
  mkdirSync(join(ownServer.data, aside));
  await checkBackup(page, rows.first());
  await expect(page.locator("#selected-operation")).toContainText("Ludock verified the original archive");
  await expect(page.locator("#selected-operation")).toContainText("Backup from");
  expect(existsSync(join(ownServer.data, aside))).toBe(true);
  const check = page.url();
  await page.getByRole("link", { name: "Dismiss" }).click();
  await expect(rows.first().getByRole("link", { name: /^Check passed/ })).toBeVisible();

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
  // A rename while the form is open needs the new name as the page shows it.
  await fake("/fake/recreate", { container: ownServer.container, label: `ludock.name=${ownServer.name}   world` });
  ownServer.name += " world";
  await expect(page.getByRole("heading", { level: 1 })).toHaveText(ownServer.name);
  await submit.click();
  await expect(restore).toContainText(`This server is now called ${ownServer.name}.`);
  await expect(submit).toBeDisabled();
  await restore.getByLabel(`Type ${ownServer.name} to confirm`).fill(ownServer.name);
  await submit.click();
  await expect(page).toHaveURL(/\?tab=backups&operation=/);
  await expectOperationSucceeded(page);
  expect(existsSync(join(ownServer.data, aside))).toBe(false);

  // The restore kept a safety backup of the replaced data.
  await expect(rows).toHaveCount(2);
  // Its Activity entry offers that backup, here and on its own page.
  await expect(rows.first()).toContainText("Taken before a restore");
  const safety = await rows.first().locator('a[href$="/download"]').getAttribute("href");
  const offered = (scope) => scope.getByRole("link", { name: "Download the backup taken before this restore" });
  await expect(offered(page.locator("#selected-operation"))).toHaveAttribute("href", safety);
  const backupsTab = page.url();
  await page.locator("#selected-operation").getByRole("link", { name: "Open on its own page" }).click();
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
  // The notice comes with the refreshed list, not ahead of a slower read of it.
  await page.route(/\/fragments\/servers\/[^/]+\/backups$/, async (route) => {
    await new Promise((resolve) => setTimeout(resolve, 1500));
    await route.continue();
  });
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
  // Leaving the page before the restart is accepted would cancel it.
  const queued = page.waitForResponse((response) => response.request().method() === "POST" && /\/restart$/.test(response.url()));
  await restart.getByRole("button", { name: "Restart server" }).click();
  expect((await queued).ok()).toBe(true);
  await openServer(page, ownServer.name);
  await page.locator(".section-tabs").getByRole("link", { name: "Backups" }).click();
  await expect(page).toHaveURL(/\?tab=backups$/);
  // The backup appears once the restart has taken it.
  await expect(async () => {
    await page.reload();
    await expect(rows).toHaveCount(2, { timeout: 1_000 });
  }).toPass({ timeout: 45_000 });

  // With the server's container gone, its backups stay within reach: an
  // administrator can still download and delete them, and nothing offers a
  // new backup or a restore.
  await fake("/fake/remove", { container: ownServer.container });
  await expect(async () => {
    await page.reload();
    await expect(page.locator("main")).toContainText("Its backups stay here until you delete them.", { timeout: 1_000 });
  }).toPass({ timeout: 30_000 });
  await expect(rows).toHaveCount(2);
  await expect(page.locator("#create-backup")).toHaveCount(0);
  await expect(rows.getByRole("link", { name: "Restore…" })).toHaveCount(0);
  const kept = await menuItem(rows.first(), "link", "Download");
  const [left] = await Promise.all([page.waitForEvent("download"), kept.click()]);
  expect(readFileSync(await left.path()).subarray(257, 262).toString()).toBe("ustar");
  await (await menuItem(rows.last(), "button", "Delete")).click();
  await page.getByRole("dialog", { name: "Delete this backup?" }).getByRole("button", { name: "Delete backup" }).click();
  await expect(page.locator("#detail-status")).toHaveText("Backup deleted.");
  await expect(rows).toHaveCount(1);
  // Removed from Ludock, its backups would be out of reach, so that waits
  // until they are dealt with.
  const remove = page.locator(".remove-server");
  await page.locator(".section-tabs").getByRole("link", { name: "Overview" }).click();
  await expect(remove).toContainText("Delete this server’s backups on its Backups tab, or move them to its new server, before removing it from Ludock.");
  // Monitoring says what Ludock sees now, not the last state it checked.
  await expect(page.locator('section[aria-labelledby=availability-title] dt:has-text("Last seen") + dd')).toHaveText(
    "Ludock can’t find this server’s container in Docker.");
  await expect(remove.getByRole("button", { name: "Remove from Ludock" })).toHaveCount(0);
  await page.locator(".section-tabs").getByRole("link", { name: "Backups" }).click();
  await (await menuItem(rows.first(), "button", "Delete")).click();
  await page.getByRole("dialog", { name: "Delete this backup?" }).getByRole("button", { name: "Delete backup" }).click();
  await expect(rows).toHaveText(["No backups yet."]);
  await page.locator(".section-tabs").getByRole("link", { name: "Overview" }).click();
  await expect(remove).toContainText("Ludock can’t find this server in Docker.");
  // Its row says once that Docker can't find it.
  await page.goto("/");
  await expect(serverRow(page, ownServer.name).locator(".server-row__identity p")).toHaveText(["Ludock can’t find this server’s container in Docker."]);
  await openServer(page, ownServer.name);
  await remove.getByRole("button", { name: "Remove from Ludock" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Remove server" }).click();
  await expect(page).toHaveURL(/\/$/);
  await expect(serverRow(page, ownServer.name)).toHaveCount(0);
});

test("browsing a backup, downloading one file, and restoring it alone", async ({ page, session, ownServer }) => {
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
  await dockerAction(ownServer.container, "stop");
  await expect(actions.getByRole("button", { name: "Start", exact: true })).toBeVisible();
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

  // Browsing a backup changes nothing and walks it folder by folder.
  const backupCount = await page.locator("#backup-list tbody tr").count();
  await (await menuItem(page.locator("#backup-list tbody tr").first(), "link", "Browse files")).click();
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
  await expect(actions.getByRole("button", { name: "Stop", exact: true })).toBeVisible();
  await restoreLink.getByRole("button", { name: "Restore symbolic link" }).click();
  await expect(page.locator("#detail-status")).toContainText("The server is running now.");
  expect(readlinkSync(link)).toBe("changed");
  await linkActions.click();
  await restore.click();
  await expect(restoreLink).toContainText("Connected players will be disconnected.");
  await expect(restoreLink.getByLabel("Warn players and wait 1 minute")).toBeChecked();
  await restoreLink.getByLabel("Back up first").uncheck();
  await restoreLink.getByRole("button", { name: "Restore symbolic link" }).click();
  // A folder opened while the restore runs stays open and gets Restore back.
  await expect(page).toHaveURL(/[?&]operation=/);
  const progress = await session({ storageState: process.env.LUDOCK_E2E_ADMIN_STATE });
  await progress.goto(page.url());
  await page.goto(browseURL);
  await expectOperationSucceeded(progress);
  await progress.close();
  await expect(linkRow).toBeVisible();
  await expect(page.getByRole("link", { name: "Dismiss" })).toHaveCount(0);
  expect(readlinkSync(link)).toBe("private-world-target");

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
  const fileURL = await row.locator("a[download]").getAttribute("href");

  // Restoring one file names it in the usual confirmation, backs up the
  // server first unless told not to, replaces only that file, and starts
  // the server again.
  await row.getByRole("button", { name: "Actions for level.dat" }).click();
  await row.getByRole("button", { name: "Restore…" }).click();
  const confirm = page.getByRole("dialog", { name: "Restore the file “level.dat”?" });
  await expect(confirm).toContainText(`replaces ${level}`);
  await expect(confirm.getByLabel("Back up first")).toBeChecked();
  await confirm.getByRole("button", { name: "Restore file" }).click();
  await expectOperationSucceeded(page);
  await expect(page.locator("#selected-operation")).toContainText("restore-one/world/level.dat");
  expect(readFileSync(level, "utf8")).toBe("yesterday's world");
  expect(readFileSync(notes, "utf8")).toBe("today's notes");
  await expect(page.locator(".detail-header")).toContainText("Running");
  // The backup it took first is the newest; retention may have removed an
  // older one.
  await page.getByRole("link", { name: "Dismiss" }).click();
  await expect(page.locator("#backup-list tbody tr").first()).toContainText("Taken before a restore");

  // Someone who may create backups but isn't an administrator is offered
  // none of a backup's contents.
  const backupmaker = "backups-" + ownServer.container;
  await createUser(page, backupmaker, "backup maker password");
  await shareServer(page, ownServer.name, backupmaker, ["Create backups"]);
  const operator = await session({ storageState: { cookies: [], origins: [] } });
  await signIn(operator, backupmaker, "backup maker password");
  await openServer(operator, ownServer.name);
  await operator.locator(".section-tabs").getByRole("link", { name: "Backups" }).click();
  await expect(operator.locator("#backup-retention")).toBeVisible();
  await expect(operator.locator("#backup-list")).toHaveCount(0);
  await expect(operator.getByRole("link", { name: "Browse files" })).toHaveCount(0);
  const backupID = new URL(fileURL, page.url()).pathname.split("/")[4];
  await operator.goto(`${new URL(operator.url()).pathname}?tab=backups&browse=${backupID}`);
  await expect(operator.locator(".backup-browser")).toHaveCount(0);
  for (const path of [fileURL, fileURL.replace(/^\/servers\/([^/]+)\/backups\/([^/]+)\/file/, "/fragments/servers/$1/backups/$2/folder")]) {
    const refused = await operator.request.get(path, { maxRedirects: 0 });
    expect(refused.status()).not.toBe(200);
  }
  expect(backupCount).toBeGreaterThan(0);
});

test("keeping a backup with a note, seeing it outlast retention, and releasing it", async ({ page, ownServer }) => {
  await openServer(page, ownServer.name);
  await page.locator(".section-tabs").getByRole("link", { name: "Backups" }).click();
  const retention = page.locator("#backup-retention");
  await retention.getByText("Which backups Ludock keeps").click();
  await expect(retention).toContainText("The 3 newest, plus the last one of each of the 7 most recent days");
  await expect(retention).toContainText("Backups you keep are never removed.");
  const rows = page.locator("#backup-list tbody tr");
  const backUp = async () => {
    await expect(page.locator("#create-backup")).toBeEnabled();
    await page.getByRole("button", { name: "Create backup" }).click();
    await page.getByRole("dialog", { name: `Back up ${ownServer.name}?` }).getByRole("button", { name: "Create backup" }).click();
    await expectOperationSucceeded(page);
    await page.getByRole("link", { name: "Dismiss" }).click();
  };
  // Retention keeps the kept ones, the three newest of the rest, and the
  // last of the rest from each earlier day (Ludock and this journey share the
  // local time zone), so a run that crosses midnight keeps one more. Rows are
  // newest first.
  const listed = async () => (await rows.evaluateAll((trs) => trs.map((tr) => ({
    at: tr.querySelector("time").getAttribute("datetime"), kept: tr.classList.contains("backup-row--kept") }))))
    .map((row) => ({ ...row, day: new Date(row.at).toDateString() }));
  const expectRetained = (keptCount) => expect.poll(async () => {
    const all = await listed();
    const unkept = all.filter((row) => !row.kept);
    const lastOfDay = unkept.slice(3).every((row, index) => unkept[index + 2].day !== row.day);
    return lastOfDay && all.filter((row) => row.kept).length === keptCount && unkept.length >= 3;
  }).toBe(true);
  await backUp();

  await (await menuItem(rows.first(), "link", "Keep…")).click();
  const keep = page.locator("#keep-backup");
  await expect(keep).toContainText("Ludock never removes a kept backup");
  await keep.getByLabel(/Note/).fill("before 1.21 update");
  await keep.getByRole("button", { name: "Keep backup" }).click();
  await expect(keep).toHaveCount(0);
  const kept = rows.filter({ hasText: "before 1.21 update" });
  await expect(kept.locator("td").nth(2)).toContainText("Kept");
  await expect(kept.getByRole("button", { name: "Delete", includeHidden: true })).toBeDisabled();
  await expect(page.locator("#backup-usage")).toContainText("of it in kept backups");
  const browse = await kept.getByRole("link", { name: "Browse files", includeHidden: true }).getAttribute("href");

  // Four newer backups leave the three newest and the kept one.
  for (let count = 0; count < 4; count++) await backUp();
  await expectRetained(1);
  await expect(kept).toHaveCount(1);
  await expect(rows.first()).not.toContainText("before 1.21 update");

  // Released, it is the oldest, so the next backup removes it, unless it
  // is the last of an earlier day.
  const before = await listed();
  const released = before.find((row) => row.kept);
  const lastOfItsDay = !before.some((row) => !row.kept && row.at > released.at && row.day === released.day);
  await (await menuItem(kept, "button", "Release")).click();
  await expect(page.locator("#detail-status")).toContainText("Backup released.");
  await expect(kept).toHaveCount(0);
  await expect(page.locator(`#backup-list a[href="${browse}"]`)).toHaveCount(1);
  await expect(page.locator("#backup-usage")).not.toContainText("kept");
  await backUp();
  await expect(page.locator(`#backup-list a[href="${browse}"]`)).toHaveCount(lastOfItsDay ? 1 : 0);
  await expectRetained(0);
});

// savesIn lists the saved copies of Ludock's own data in folder.
const savesIn = (folder) => readdirSync(folder).filter((name) => /^ludock-data-\d{8}-\d{6}\.tar$/.test(name));

test("Ludock saving its own data beside the backups without being asked", async ({ page, ownServer }) => {
  const backupFolder = join(process.env.LUDOCK_E2E_DIR, "backups");
  await page.goto("/settings");
  const storage = page.locator("#backup-storage");
  const line = storage.locator("#ludock-data-save");
  await expect(line).toContainText("Ludock’s own data");
  // The first save follows backup storage turning itself on.
  await expect(async () => {
    await page.reload();
    await expect(line).toContainText(/Saved (just now|\d+ minutes? ago)/, { timeout: 1_000 });
  }).toPass({ timeout: 45_000 });
  await expect(storage.locator(".backup-storage__issues")).toHaveCount(0);

  // It is one owner-only file in the backup folder, and no server lists it.
  const saves = savesIn(backupFolder);
  expect(saves.length).toBeGreaterThan(0);
  expect(statSync(join(backupFolder, saves[0])).mode & 0o777).toBe(0o600);
  await openServer(page, ownServer.name);
  await page.locator(".section-tabs").getByRole("link", { name: "Backups" }).click();
  await expect(page.locator("#backup-list")).toBeVisible();
  await expect(page.locator("main")).not.toContainText("ludock-data");
});

test("keeping a second copy of every backup and restoring from it", async ({ page, ownServer }) => {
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
  // Ludock's own data goes there too, the newest save first.
  await expect.poll(() => savesIn(copyFolder).length, { timeout: 45_000 }).toBeGreaterThan(0);
  const saved = savesIn(copyFolder).at(-1);
  expect(readFileSync(join(copyFolder, saved))).toEqual(readFileSync(join(backupFolder, saved)));

  // Each backup is copied there once its server is back.
  mkdirSync(join(ownServer.data, "village"));
  writeFileSync(join(ownServer.data, "village", "level.dat"), "a saved world");
  await openServer(page, ownServer.name);
  await page.locator(".section-tabs").getByRole("link", { name: "Backups" }).click();
  await expect(page.locator("#create-backup")).toBeEnabled();
  await page.getByRole("button", { name: "Create backup" }).click();
  await page.getByRole("dialog", { name: `Back up ${ownServer.name}?` }).getByRole("button", { name: "Create backup" }).click();
  await expectOperationSucceeded(page);
  await page.getByRole("link", { name: "Dismiss" }).click();
  const rows = page.locator("#backup-list tbody tr");
  const href = await rows.first().getByRole("link", { name: "Download", includeHidden: true }).getAttribute("href");
  const id = href.split("/")[4];
  const row = page.locator("#backup-list tbody tr", { has: page.locator(`a[href^="${href}"]`) });
  await expect(async () => {
    await page.reload();
    await expect(row).toContainText("Second copy saved", { timeout: 1_000 });
  }).toPass({ timeout: 30_000 });
  const original = join(backupFolder, `${id}.tar`);
  const copy = join(copyFolder, `${id}.tar`);
  expect(readFileSync(copy)).toEqual(readFileSync(original));

  // With the archive gone from the backup folder, the copy stands in for it.
  rmSync(original);
  await page.reload();
  await expect(row).toContainText("Missing or damaged in the backup folder; using the second copy");
  const downloadLink = await menuItem(row, "link", "Download");
  const [download] = await Promise.all([page.waitForEvent("download"), downloadLink.click()]);
  expect(readFileSync(await download.path())).toEqual(readFileSync(copy));
  // While the second folder is away, nothing intact can be read, so the
  // backup isn't offered for a restore until the folder is back.
  renameSync(copyFolder, `${copyFolder}.away`);
  await page.reload();
  const away = page.locator("#backup-list tbody tr", { hasText: "Missing or damaged in the backup folder, and the second folder can’t be reached" });
  await expect(away).toHaveCount(1);
  await expect(away.getByRole("link", { name: "Restore…" })).toHaveCount(0);
  renameSync(`${copyFolder}.away`, copyFolder);
  await page.reload();
  await expect(row).toContainText("using the second copy");
  await (await menuItem(row, "link", "Browse files")).click();
  await expect(page.locator(".backup-browser .alert--warning")).toContainText("reading the second copy");
  // The original returns at the right size with a damaged tar header.
  // Opening a folder must keep reading the same copy.
  const damaged = readFileSync(copy);
  damaged[0] ^= 1;
  writeFileSync(original, damaged);
  await page.getByRole("link", { name: "village", exact: true }).click();
  await expect(page.locator("#backup-folder")).toContainText("level.dat");
  rmSync(original);
  await page.getByRole("link", { name: "All backups" }).click();
  await row.getByRole("link", { name: "Restore…" }).click();
  const restore = page.locator("form.danger-panel");
  await expect(restore.locator(".alert--warning")).toContainText("restores it from the second copy");
  await restore.getByLabel(`Type ${ownServer.name} to confirm`).fill(ownServer.name);
  writeFileSync(original, damaged);
  await restore.getByRole("button", { name: "Restore game data" }).click();
  await expectOperationSucceeded(page);
  await expect(page.locator("#selected-operation")).toContainText("Restored from the verified second copy");
  expect(readFileSync(original)).toEqual(damaged);
  await page.getByRole("link", { name: "Dismiss" }).click();

  await (await menuItem(row, "link", "Browse files")).click();
  await page.getByRole("link", { name: "Try the second copy" }).click();
  await expect(page.getByRole("link", { name: "village", exact: true })).toBeVisible();
  await page.getByRole("link", { name: "All backups" }).click();

  // The backup links back to the check and the copy that passed even with
  // a full-size original.
  await checkBackup(page, row);
  const second = page.locator("#selected-operation").getByRole("link", { name: "Download second copy" });
  await expect(second).toBeVisible();
  await page.getByRole("link", { name: "Dismiss" }).click();
  await expect(page.locator("#selected-operation")).toHaveCount(0);
  await expect(row.getByRole("link", { name: "Download second copy", includeHidden: true })).toHaveAttribute("href", `${href}?copy=1`);
  await row.getByRole("link", { name: /^Second copy passed/ }).click();
  const [intact] = await Promise.all([page.waitForEvent("download"), second.click()]);
  expect(readFileSync(await intact.path())).toEqual(readFileSync(copy));
  const browse = await menuItem(row, "link", "Browse second copy");
  await expect(page.locator("#selected-operation").getByRole("link", { name: "Browse second copy" })).toHaveAttribute("href", await browse.getAttribute("href"));
  await browse.click();
  await expect(page.locator(".backup-browser")).toContainText("browsing the second copy");
  await page.getByRole("link", { name: "village", exact: true }).click();
  const file = page.locator("#backup-folder .file-row", { hasText: "level.dat" });
  await file.getByRole("button", { name: "Actions for level.dat" }).click();
  const [level] = await Promise.all([page.waitForEvent("download"), file.getByRole("link", { name: "Download" }).click()]);
  expect(readFileSync(await level.path(), "utf8")).toBe("a saved world");
  await page.getByRole("link", { name: "All backups" }).click();

  // A later failure replaces the earlier success for this backup.
  writeFileSync(copy, damaged);
  await checkBackup(page, row);
  await expect(page.locator("#selected-operation")).toContainText("Failed");
  await page.getByRole("link", { name: "Dismiss" }).click();
  await expect(row.getByRole("link", { name: /^Check failed/ })).toBeVisible();
  await expect(rows.getByRole("link", { name: /^Second copy passed/ })).toHaveCount(0);
  await expect(row.getByRole("link", { name: "Download", exact: true, includeHidden: true })).toHaveAttribute("href", href);

  // Deleting the backup deletes its copy too.
  await (await menuItem(row, "button", "Delete")).click();
  await page.getByRole("dialog", { name: "Delete this backup?" }).getByRole("button", { name: "Delete backup" }).click();
  await expect(page.locator("#detail-status")).toHaveText("Backup deleted.");
  await expect(row).toHaveCount(0);
  // The copy is removed beside the deletion, so it may take a moment.
  await expect.poll(() => existsSync(copy)).toBe(false);

  // The restore's safety backup, lost from both folders, can only be removed.
  const safety = page.locator("#backup-list tbody tr", { hasText: "Taken before a restore" });
  const safetyId = (await safety.getByRole("link", { name: "Download", includeHidden: true }).getAttribute("href")).split("/")[4];
  // Its second copy is written after the restore ends, so it may not be
  // there yet; removed before that, it would come back.
  await expect.poll(() => existsSync(join(copyFolder, `${safetyId}.tar`))).toBe(true);
  for (const folder of [backupFolder, copyFolder]) rmSync(join(folder, `${safetyId}.tar`), { force: true });
  await page.reload();
  await expect(safety).toContainText("Its archive is missing or damaged in the backup folder, so it can’t be restored");
  await expect(safety.getByRole("link", { name: "Restore…" })).toHaveCount(0);
  await (await menuItem(safety, "button", "Delete")).click();
  const confirm = page.getByRole("dialog", { name: "Delete this backup?" });
  await expect(confirm).toContainText("already missing or damaged in the backup folder");
  await confirm.getByRole("button", { name: "Delete backup" }).click();
  await expect(safety).toHaveCount(0);

  await chooseCopy("No second copy");
  await expect(page.locator("#backup-storage")).not.toContainText("Second copy in");
});

test("removing a backup whose folder was lost", async ({ page, ownServer }) => {
  const backupFolder = join(process.env.LUDOCK_E2E_DIR, "backups");
  const oldFolder = join(process.env.LUDOCK_E2E_DIR, "copies");
  const lost = oldFolder + "-lost";
  const settings = page.locator("#backup-settings-form");
  const saveIn = async (folder) => {
    await page.goto("/settings");
    await page.locator("#advanced-settings > summary").click();
    await settings.getByLabel("Backup folder").fill(folder);
    await settings.getByRole("button", { name: "Save backup settings" }).click();
    await expect(settings.locator(".alert--success")).toContainText("Backup settings saved.");
  };
  // A backup saved in a folder on a disk that is later lost.
  await saveIn(oldFolder);
  await openServer(page, ownServer.name);
  await page.locator(".section-tabs").getByRole("link", { name: "Backups" }).click();
  await expect(page.locator("#create-backup")).toBeEnabled();
  await page.getByRole("button", { name: "Create backup" }).click();
  await page.getByRole("dialog", { name: `Back up ${ownServer.name}?` }).getByRole("button", { name: "Create backup" }).click();
  await expectOperationSucceeded(page);
  const href = await page.locator("#backup-list tbody tr").first().getByRole("link", { name: "Download", includeHidden: true }).getAttribute("href");
  const id = href.split("/")[4];
  await saveIn(backupFolder);
  renameSync(oldFolder, lost);
  try {
    await openServer(page, ownServer.name);
    await page.locator(".section-tabs").getByRole("link", { name: "Backups" }).click();
    const row = page.locator("#backup-list tbody tr", { has: page.locator(`a[href="${href}"]`) });
    await expect(row).toContainText("Its backup folder can’t be reached");
    await (await menuItem(row, "button", "Delete")).click();
    const dialog = page.getByRole("dialog", { name: "Remove this backup from Ludock?" });
    await expect(dialog).toContainText("its archive may still be there");
    await dialog.getByRole("button", { name: "Remove backup" }).click();
    await expect(page.locator("#detail-status")).toContainText("Backup removed from Ludock.");
    await expect(row).toHaveCount(0);
    expect(existsSync(join(lost, `${id}.tar`))).toBe(true);
  } finally {
    renameSync(lost, oldFolder);
    // Later journeys expect only their own files in that folder.
    for (const name of readdirSync(oldFolder)) rmSync(join(oldFolder, name), { force: true });
  }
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
    await page.getByRole("button", { name: "Create backup" }).click();
    await page.getByRole("dialog", { name: "Back up valheim?" }).getByRole("button", { name: "Create backup" }).click();
    await expectOperationSucceeded(page);
    await expect(page.locator("#selected-operation")).toContainText("The game saves its world when it stops.");
    await expect(page.locator("#selected-operation")).not.toContainText("No save command");
    await expect(failed).toHaveCount(0);
  } finally {
    await restoreServer(page, "valheim");
  }
});
