import { cpSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { test, expect, asAdmin, openServer, serverRow, createBackup, expectOperationSucceeded, fake, createUser, shareServer, signIn } from "./fixtures.mjs";

asAdmin();
// Each journey backs up and recreates a server of its own.
test.describe.configure({ mode: "parallel" });

const marker = (folder) => join(folder, "restore.txt");

async function backUp(page, server) {
  await openServer(page, server.name);
  await page.locator(".section-tabs").getByRole("link", { name: "Backups" }).click();
  await createBackup(page, server.name);
  await page.getByRole("link", { name: "Dismiss" }).click();
}

// A reload can reuse discovery from before Docker replaced the game.
async function expectNewestBackup(page, text) {
  const row = page.locator("#backup-list tbody tr").first();
  await expect(async () => {
    await page.reload();
    await expect(row).toContainText(text, { timeout: 1_000 });
  }).toPass({ timeout: 15_000 });
  return row;
}

test("restoring a backup taken before the server's data moved to another folder", async ({ page, stoppedServer: server }) => {
  const data = server.data;
  const moved = data + "-moved";
  writeFileSync(marker(data), "from the backup");
  await backUp(page, server);
  try {
    // The data moves to another host folder behind the same path in the server.
    cpSync(data, moved, { recursive: true });
    writeFileSync(marker(moved), "after the move");
    writeFileSync(marker(data), "left behind");
    await fake("/fake/recreate", { container: server.container, mount: `${data}=${moved}` });

    const row = await expectNewestBackup(page, "Taken when the server’s data lived somewhere else");

    // Browsing it says so before restoring one file.
    await row.getByRole("button", { name: /^More actions for the backup/ }).click();
    await row.getByRole("link", { name: "Browse files" }).click();
    await expect(page.locator(".backup-browser .alert--info")).toHaveText(
      "This backup was taken when the server’s data lived somewhere else. Restoring from it puts files where the server keeps its data now.");
    await page.getByRole("link", { name: "All backups" }).click();

    await row.getByRole("link", { name: "Restore…" }).click();
    const restore = page.locator("form.danger-panel");
    await expect(restore.locator(".restore-moved")).toHaveText(
      `This backup was taken when the server’s data lived somewhere else. Restoring it replaces the game data in ${data} where the server keeps it now.`);
    await restore.getByLabel(`Type ${server.name} to confirm`).fill(server.name);
    await restore.getByRole("button", { name: "Restore game data" }).click();
    await expectOperationSucceeded(page);
    await expect(page.locator("#selected-operation")).toContainText("The backup was taken before the server’s data moved.");

    expect(readFileSync(marker(moved), "utf8")).toBe("from the backup");
    expect(readFileSync(marker(data), "utf8")).toBe("left behind");
    // The safety backup is of the data where it is now, so it restores as usual.
    const rows = page.locator("#backup-list tbody tr");
    await expect(rows).toHaveCount(2);
    await expect(rows.first()).toContainText("Taken before a restore");
    await expect(rows.first()).not.toContainText("lived somewhere else");

    await page.goto("/activity");
    await expect(page.locator("main")).toContainText("The backup was taken before the server’s data moved.");
  } finally {
    rmSync(moved, { recursive: true, force: true });
  }
});

test("a backup of other folders inside the server says why it can't be restored", async ({ page, stoppedServer: server }) => {
  const data = server.data;
  await backUp(page, server);
  // The server now keeps its data one folder down.
  cpSync(join(data, "world"), join(data, "kept"), { recursive: true });
  await fake("/fake/recreate", { container: server.container, label: `ludock.files=${join(data, "kept")}` });

  const row = await expectNewestBackup(page, `Can’t be restored here. This backup has the folder ${data}, which the server no longer has. ` +
    `The server now has the folder ${join(data, "kept")}, which this backup doesn’t.`);
  await expect(row.getByRole("link", { name: "Restore…" })).toHaveCount(0);
  await expect(row.getByRole("button", { name: "Restore…" })).toHaveCount(0);
});

test("undoing a restore that was stopped partway", async ({ page, session, stoppedServer: server }) => {
  const state = page.locator("#detail-live .server-state");
  const actions = page.locator(".detail-actions");
  const tabs = page.locator(".section-tabs");
  writeFileSync(marker(server.data), "from the backup");
  await backUp(page, server);
  writeFileSync(marker(server.data), "current");

  // Another manager starts the game after its files move out, before the backup moves in.
  await expect(state).toHaveText("Stopped");
  await fake("/fake/start-after", { container: server.container, step: "moveOld" });
  await page.locator("#backup-list tbody tr").first().getByRole("link", { name: "Restore…" }).click();
  const form = page.locator("form.danger-panel");
  await form.getByLabel(`Type ${server.name} to confirm`).fill(server.name);
  await form.getByRole("button", { name: "Restore game data" }).click();
  await expect(page).toHaveURL(/[?&]operation=/);
  const restoreID = new URL(page.url()).searchParams.get("operation");
  const details = page.locator("#selected-operation");
  await expect(details).toContainText("Failed", { timeout: 45_000 });
  await expect(details).toContainText(`The restore was stopped partway. The server’s previous data is safe in the folder .ludock-restore-${restoreID}`);
  await expect(state).toHaveText("Running");
  // The game, started on the emptied folder, writes a new world.
  writeFileSync(join(server.data, "generated.txt"), "written meanwhile");

  const moved = server.data + "-moved";
  cpSync(server.data, moved, { recursive: true });
  await fake("/fake/recreate", { container: server.container, mount: `${server.data}=${moved}` });
  await openServer(page, server.name);
  await expect(page.locator(".alert--warning")).toContainText("the server’s data folders or game have changed since");
  await tabs.getByRole("link", { name: "Backups" }).click();
  await expect(page.locator("#backup-list")).toBeVisible();
  await expect(page.getByRole("button", { name: "Create backup" })).toHaveCount(0);
  await expect(page.locator("#backup-list").getByRole("link", { name: "Restore…" })).toHaveCount(0);

  await tabs.getByRole("link", { name: "Schedules" }).click();
  const schedule = page.locator("#schedule-form");
  await expect(schedule.getByLabel("Back up first")).not.toBeChecked();
  await expect(schedule).toContainText("Until the earlier restore is undone, a scheduled backup, or a restart that backs up first, is refused when it runs");
  await page.goto("/");
  const row = serverRow(page, server.name);
  await row.getByRole("button", { name: /More actions/ }).click();
  await row.getByRole("button", { name: "Restart…" }).click();
  const restart = page.getByRole("dialog", { name: `Restart ${server.name}?` });
  await expect(restart.getByRole("button", { name: "Restart server" })).toBeVisible();
  await expect(restart.getByLabel("Back up first")).toHaveCount(0);
  await restart.getByRole("button", { name: "Cancel" }).click();

  const attention = page.locator(".needs-attention__list li", { hasText: server.name });
  const item = attention.filter({ hasText: "Restore stopped partway" });
  await expect(item).toContainText(`The restore of ${server.name} stopped partway, and its data folders or game changed since. ` +
    "Put them back as they were where the server is defined, then undo the restore.");
  await expect(item.getByRole("button", { name: "Undo the restore" })).toHaveCount(0);
  await item.getByRole("link", { name: /Review server/ }).click();
  await expect(page.getByRole("heading", { level: 1, name: server.name })).toBeVisible();
  await tabs.getByRole("link", { name: "Update" }).click();
  await expect(page.locator("#update-panel h2")).toBeVisible();
  await expect(page.locator("#update-panel")).not.toContainText("tick Back up first");
  await fake("/fake/recreate", { container: server.container, mount: `${server.data}=${server.data}` });
  await expect(page.locator(".alert--warning")).toHaveCount(0, { timeout: 15_000 });
  await expect(page.locator("#update-panel")).toContainText("tick Back up first");
  rmSync(moved, { recursive: true, force: true });

  // Started on the emptied folder, the game keeps exiting.
  await fake("/fake/crashloop", { container: server.container });
  await expect(state).toHaveText("Keeps restarting", { timeout: 15_000 });
  await expect(page.locator("#detail-live")).toContainText("The game keeps stopping and Docker keeps starting it again.");
  await expect(actions.getByRole("button", { name: "Stop" })).toBeEnabled();
  await expect(actions.getByRole("button", { name: "Restart" })).toHaveCount(0);

  const watcher = "watcher-" + server.container;
  await createUser(page, watcher, "watcher password one");
  await shareServer(page, server.name, watcher, "Can see it");
  const member = await session({ storageState: { cookies: [], origins: [] } });
  await signIn(member, watcher, "watcher password one");
  await openServer(member, server.name);
  await expect(member.locator("#detail-live")).toContainText("The game keeps stopping and Docker keeps starting it again.");
  await expect(member.locator("#detail-live")).not.toContainText("Stop it, check its logs");

  await page.goto("/");
  await expect(item).toContainText(`The restore of ${server.name} was stopped partway. Its previous data is safe but not in place: undo the restore to put it back.`);
  await item.getByRole("button", { name: "Undo the restore" }).click();
  const dialog = page.getByRole("dialog", { name: `Undo the restore of ${server.name}?` });
  await expect(dialog).toContainText("even though it was started outside Ludock");
  await expect(dialog).toContainText(`ludock-set-aside-${restoreID}`);
  await dialog.getByRole("button", { name: "Undo the restore" }).click();
  await expect(page.locator("#action-error")).toContainText(`Undoing the restore of ${server.name}.`);

  const aside = join(server.data, `ludock-set-aside-${restoreID}`, "generated.txt");
  await expect(attention.filter({ hasText: "Restore failed, then undone" })).toBeVisible({ timeout: 45_000 });
  await expect(item).toHaveCount(0);
  expect(readFileSync(marker(server.data), "utf8")).toBe("current");
  expect(readFileSync(aside, "utf8")).toBe("written meanwhile");

  // Undo uses the state it found, even though the original restore began with the game stopped.
  await openServer(page, server.name);
  await expect(state).toHaveText("Running");
  await expect(actions.getByRole("button", { name: "Stop" })).toBeEnabled();
  await fake("/fake/crashloop", { container: server.container });
  await expect(state).toHaveText("Keeps restarting");
  await fake("/fake/crashloop", { container: server.container, run: "1" });

  // The backup check forces fresh discovery during this brief run between crashes.
  await tabs.getByRole("link", { name: "Backups" }).click();
  await expect(page.getByRole("button", { name: "Create backup" })).toBeEnabled();
  await tabs.getByRole("link", { name: "Activity" }).click();
  await page.locator("#activity-list").getByRole("link", { name: /Undo restore/ }).click();
  const activity = page.locator("#operation-summary");
  await expect(activity.getByText("Succeeded", { exact: true })).toBeVisible();
  await expect(activity).toContainText(
    `Ludock finished undoing a restore that was stopped partway: the server’s previous data is back in place. Anything Ludock moved out of the way of the server’s previous data went to the folder ludock-set-aside-${restoreID} in its data.`);

  await activity.getByRole("link", { name: server.name, exact: true }).click();
  await expect(state).toHaveText("Keeps restarting");
  await expect(actions.getByRole("button", { name: "Restart" })).toHaveCount(0);
  await actions.getByRole("button", { name: "Stop" }).click();
  const stop = page.getByRole("dialog", { name: `Stop ${server.name}?` });
  await expect(stop).toBeVisible();
  await expect(stop).not.toContainText("Warn players");
  await stop.getByRole("button", { name: "Stop server" }).click();
  await expect(actions.getByRole("button", { name: "Start" })).toBeVisible({ timeout: 15_000 });
});
