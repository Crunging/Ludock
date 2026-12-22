import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { test, expect, asAdmin, serverRow, submitTo, fake } from "./fixtures.mjs";

asAdmin();
// Journeys that change files have a server of their own.
test.describe.configure({ mode: "parallel" });

async function openFiles(page, server) {
  await page.goto("/");
  await serverRow(page, server).getByRole("button", { name: /More actions/ }).click();
  await serverRow(page, server).getByRole("link", { name: "Files" }).click();
  await expect(page.locator(".file-row__name").first()).toBeVisible();
}

/** The file list's row for exactly name. */
function row(page, name) {
  return page.locator(".file-row", { has: page.locator(".file-row__name").getByText(name, { exact: true }) });
}

/** Drops tree on the upload area as a browser would: names map to file
 * contents or to subtrees, and each folder's reader returns one entry a call. */
async function dropTree(page, tree) {
  await page.evaluate((tree) => {
    const entry = (name, value) => typeof value === "string"
      ? { isFile: true, isDirectory: false, name, file: (done) => done(new File([value], name)) }
      : { isFile: false, isDirectory: true, name, createReader() {
        const children = Object.entries(value).map(([child, inner]) => entry(child, inner));
        return { readEntries: (done) => queueMicrotask(() => done(children.splice(0, 1))) };
      } };
    const event = new Event("drop", { bubbles: true, cancelable: true });
    const items = Object.entries(tree).map(([name, value]) => ({ kind: "file", webkitGetAsEntry: () => entry(name, value) }));
    Object.defineProperty(event, "dataTransfer", { value: { items, files: [] } });
    document.querySelector("[data-dropzone]").dispatchEvent(event);
  }, tree);
}

test("Files opens before a folder is read, then shows it", async ({ page, ownServer }) => {
  await page.goto("/");
  const server = (await serverRow(page, ownServer.name).getByRole("link", { name: ownServer.name, exact: true }).getAttribute("href")).split("/").pop();
  let answer;
  const held = new Promise(resolve => { answer = resolve; });
  let reads = 0;
  await page.route(`**/fragments/files/${server}?*`, async route => { reads++; await held; await route.continue(); });
  await page.goto(`/files/${server}`);
  await expect(page.getByText("Opening this folder…")).toBeVisible();
  await expect(page.getByRole("button", { name: "New folder" })).toBeDisabled();
  await expect(page.getByRole("button", { name: "Choose files" })).toBeDisabled();
  answer();
  await expect(row(page, "server.properties")).toBeVisible();
  await expect(page.getByRole("button", { name: "Choose files" })).toBeEnabled();

  // A change afterwards reads the folder once.
  expect(reads).toBe(1);
  await page.getByRole("button", { name: "New folder" }).click();
  await page.getByRole("dialog").getByRole("textbox").fill("extras");
  await page.getByRole("dialog").getByRole("button", { name: "Create" }).click();
  await expect(row(page, "extras")).toBeVisible();
  expect(reads).toBeLessThanOrEqual(2);

  // Kept ready for a while, the folder now comes with the page.
  await page.reload();
  await expect(row(page, "extras")).toBeVisible();
  expect(reads).toBeLessThanOrEqual(2);
});

test("pressing a link starts loading its page", async ({ page, ownServer }) => {
  await page.goto("/");
  await serverRow(page, ownServer.name).getByRole("link", { name: ownServer.name, exact: true }).click({ delay: 300 });
  await expect(page.getByRole("heading", { name: ownServer.name, level: 1 })).toBeVisible();
  expect(await page.evaluate(() => performance.getEntriesByType("navigation")[0].deliveryType)).toBe("navigational-prefetch");
});

test("dropping folders asks before replacing files, including ones that just appeared", async ({ page, ownServer }) => {
  const folder = join(ownServer.data, "mods");
  mkdirSync(join(folder, "pack", "config"), { recursive: true });
  writeFileSync(join(folder, "mod-1.jar"), "old");
  writeFileSync(join(folder, "pack", "config", "b.toml"), "old");
  writeFileSync(join(folder, "pack", "a.toml"), "a\n");
  await openFiles(page, ownServer.name);
  await page.getByRole("link", { name: "mods", exact: true }).click();
  await expect(row(page, "pack")).toBeVisible();

  // A mixed drop asks about all existing names together. Cancelling uploads nothing.
  const drop = { "mod-1.jar": "new mod\n", pack: { "c.toml": "c\n", config: { "b.toml": "new b\n" } },
    shaders: { "one.glsl": "1", "two.glsl": "2", deep: { "three.glsl": "3" } } };
  await dropTree(page, drop);
  const question = page.locator("#confirm-dialog");
  await expect(question.locator("h2")).toHaveText("Replace what’s already here?");
  await expect(question.locator("#confirm-dialog-detail")).toHaveText("2 names you chose are already in this folder: “mod-1.jar” and “pack”. " +
    "Files with the same names are replaced, including inside folders, and that can’t be undone.");
  await question.getByRole("button", { name: "Cancel" }).click();
  await expect(page.locator("[data-choose-files]")).toBeEnabled();
  expect(readFileSync(join(folder, "mod-1.jar"), "utf8")).toBe("old");
  expect(existsSync(join(folder, "shaders"))).toBe(false);
  await dropTree(page, drop);
  await question.getByRole("button", { name: "Upload and replace" }).click();
  await expect(page.locator("#file-feedback")).toHaveText("6 files uploaded.");
  expect(readFileSync(join(folder, "mod-1.jar"), "utf8")).toBe("new mod\n");
  expect(readFileSync(join(folder, "pack", "config", "b.toml"), "utf8")).toBe("new b\n");
  expect(readFileSync(join(folder, "pack", "a.toml"), "utf8")).toBe("a\n");
  expect(readFileSync(join(folder, "shaders", "deep", "three.glsl"), "utf8")).toBe("3");

  // A file created after the folder loaded needs its own confirmation.
  writeFileSync(join(folder, "behind.txt"), "game\n");
  await page.locator("[data-upload-input]").setInputFiles([{ name: "behind.txt", mimeType: "text/plain", buffer: Buffer.from("mine\n") },
    { name: "mod-1.jar", mimeType: "application/java-archive", buffer: Buffer.from("second mod\n") }]);
  await expect(question.locator("#confirm-dialog-detail")).toContainText("1 name you chose is already in this folder: “mod-1.jar”.");
  await question.getByRole("button", { name: "Upload and replace" }).click();
  await expect(question.locator("#confirm-dialog-detail")).toHaveText("1 file you chose is already here: “behind.txt”. " +
    "Replacing it can’t be undone; otherwise it stays as it is.");
  await question.getByRole("button", { name: "Cancel" }).click();
  await expect(page.locator("#file-feedback")).toHaveText("Uploaded 1 of 2 files. “behind.txt” wasn’t uploaded: a file with that name is already here.");
  expect(readFileSync(join(folder, "mod-1.jar"), "utf8")).toBe("second mod\n");
  expect(readFileSync(join(folder, "behind.txt"), "utf8")).toBe("game\n");
});

test("a save is refused when the file changed after the editor opened", async ({ page, ownServer }) => {
  const properties = join(ownServer.data, "server.properties");
  await openFiles(page, ownServer.name);
  await page.getByRole("button", { name: "server.properties", exact: true }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByRole("button", { name: "Edit" }).click();
  const editor = dialog.getByRole("textbox", { name: "Edit server.properties" });
  await editor.fill("motd=Mine\n");
  // The game rewrites the file meanwhile.
  writeFileSync(properties, "motd=Written by the game\n");
  await dialog.getByRole("button", { name: "Save" }).click();
  await expect(dialog.locator(".alert--error")).toContainText("The file changed since you opened it, so your edit was not saved.");
  await expect(editor).toHaveValue("motd=Mine\n");
  expect(readFileSync(properties, "utf8")).toBe("motd=Written by the game\n");
  // Escape doesn't throw the unsaved text away. Browsers let a page refuse
  // to close a dialog only so many times in a row.
  for (let press = 0; press < 4; press++) await editor.press("Escape");
  await expect(editor).toHaveValue("motd=Mine\n");
  await dialog.getByRole("button", { name: "Cancel" }).click();
  await expect(dialog.locator("pre")).toContainText("motd=Written by the game");

  // The replacement has the same text, so checking the file contents alone would allow the save.
  await dialog.getByRole("button", { name: "Edit" }).click();
  await editor.fill("motd=Mine\n");
  await fake("/fake/recreate", { container: ownServer.container });
  await dialog.getByRole("button", { name: "Save" }).click();
  await expect(dialog.getByRole("alert")).toContainText("The server changed in Docker");
  await expect(editor).toHaveValue("motd=Mine\n");
  expect(readFileSync(properties, "utf8")).toBe("motd=Written by the game\n");

  await page.context().clearCookies();
  await dialog.getByRole("button", { name: "Save" }).click();
  await expect(dialog.getByRole("alert")).toContainText("You’re signed out");
  await expect(editor).toHaveValue("motd=Mine\n");
});

test("an upload whose result is lost stops the next batch and keeps the confirmed count", async ({ page, ownServer }) => {
  await openFiles(page, ownServer.name);
  // A file over 16 MiB is sent on its own, so the next one waits for it.
  await fake("/fake/lose-upload");
  const large = test.info().outputPath("lost.bin");
  const next = test.info().outputPath("never.txt");
  writeFileSync(large, Buffer.alloc(17 * 1024 * 1024, 1));
  writeFileSync(next, "not sent");
  await page.locator("[data-upload-input]").setInputFiles([large, next]);
  await expect(page.locator("#file-feedback p")).toHaveText("Uploaded 0 of 2 files.");
  await expect(page.locator("#file-feedback li")).toHaveText([
    "The result for “lost.bin” could not be confirmed. The upload may have completed. Review the folder before uploading again.",
    "The remaining file wasn’t uploaded."]);
  await expect(page.locator(".file-row__name")).toContainText(["lost.bin"]);
  await expect(page.locator(".file-row__name", { hasText: "never.txt" })).toHaveCount(0);

  // A cancelled upload counts the files confirmed and names the batch being
  // sent, any of which may have been written. Batches span folders.
  let held;
  const uploads = (url) => url.pathname.endsWith("/upload");
  await page.route(uploads, (route) => {
    if (held === undefined) {
      held = null;
      return route.continue();
    }
    held = route;
  });
  const spread = {};
  for (let folder = 1; folder <= 15; folder++) {
    const files = {};
    for (let file = 1; file <= 10; file++) files[`c-${String(file).padStart(2, "0")}.txt`] = "c\n";
    spread[`d-${String(folder).padStart(2, "0")}`] = files;
  }
  await dropTree(page, spread);
  await expect.poll(() => Boolean(held)).toBe(true);
  await page.getByRole("button", { name: "Cancel upload" }).click();
  await expect(page.locator("#file-feedback")).toHaveText("Upload cancelled. 100 of 150 files are confirmed uploaded, and any of the 50 being sent, " +
    "“d-11/c-01.txt” to “d-15/c-10.txt”, may have been written too. Cancelling doesn’t undo them; check the folder before trying again.");
  expect(readdirSync(join(ownServer.data, "d-10"))).toHaveLength(10);
  expect(existsSync(join(ownServer.data, "d-11"))).toBe(false);
  await held.abort().catch(() => {});
  await page.unroute(uploads);
});

test("Unpack confirms the selected archive and sends its folder and name", { tag: "@smoke" }, async ({ page, ownServer }) => {
  const folder = join(ownServer.data, "worlds");
  mkdirSync(folder);
  writeFileSync(join(folder, "Skyblock.zip"), "");
  await openFiles(page, ownServer.name);
  await page.getByRole("link", { name: "worlds", exact: true }).click();
  await page.getByRole("button", { name: "Actions for Skyblock.zip", exact: true }).click();
  await page.getByRole("button", { name: "Unpack", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Unpack “Skyblock.zip”?" });
  await expect(dialog).toContainText("Nothing that exists is replaced.");
  const body = await submitTo(page, `/files/${ownServer.id}/unpack`, dialog.getByRole("button", { name: "Unpack" }));
  expect(body).toMatchObject({ path: "worlds/Skyblock.zip", type: "file" });
  expect(body.root).toBe(await page.locator("[data-files-root]").getAttribute("data-files-root"));
  expect(body.bindingRevision).toBeTruthy();
});

test("moving and downloading a selection", async ({ page, ownServer }) => {
  const folder = join(ownServer.data, "move-test");
  mkdirSync(join(folder, "dest", "inner"), { recursive: true });
  writeFileSync(join(folder, "a.txt"), "a");
  writeFileSync(join(folder, "b.txt"), "b");
  writeFileSync(join(folder, "dest", "b.txt"), "older b");
  await openFiles(page, ownServer.name);
  await page.getByRole("link", { name: "move-test" }).click();
  await page.getByRole("button", { name: "Select" }).click();
  await page.getByRole("checkbox", { name: "Select a.txt" }).check();
  await page.getByRole("checkbox", { name: "Select b.txt" }).check();
  const bar = page.locator("[data-selection-bar]");

  const [download] = await Promise.all([page.waitForEvent("download"), bar.getByRole("button", { name: "Download" }).click()]);
  expect(download.suggestedFilename()).toBe("move-test selection.tar");
  const archive = readFileSync(await download.path());
  expect(archive.subarray(0, 5).toString()).toBe("a.txt");
  expect(archive.includes(Buffer.from("b.txt"))).toBe(true);

  await bar.getByRole("button", { name: "Move…" }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog.getByRole("heading")).toHaveText("Move 2 items");
  const move = dialog.getByRole("button", { name: "Move here" });
  await expect(move).toBeDisabled();
  await dialog.getByRole("button", { name: "dest", exact: true }).click();
  await expect(dialog.getByRole("button", { name: "inner" })).toBeVisible();
  // A name already in the folder is never replaced.
  await move.click();
  await expect(dialog.locator(".alert--error")).toHaveText("A file or folder with that name already exists");
  expect(readFileSync(join(folder, "dest", "b.txt"), "utf8")).toBe("older b");

  // The form still points at dest until inner has loaded.
  let capture;
  const browsing = new Promise(resolve => { capture = resolve; });
  await page.route("**/fragments/files/*/move?*", capture, { times: 1 });
  await dialog.getByRole("button", { name: "inner" }).click();
  const inner = await browsing;
  await expect(move).toBeDisabled();
  await expect(dialog.getByRole("button", { name: "Cancel" })).toBeEnabled();
  await inner.continue();
  await move.click();
  await expect(page.locator("#file-feedback")).toHaveText("Moved 2 items to “move-test/dest/inner”.");
  await expect(page.locator(".file-row__name")).toHaveText(["dest"]);
  expect(readdirSync(join(folder, "dest", "inner")).sort()).toEqual(["a.txt", "b.txt"]);
});
