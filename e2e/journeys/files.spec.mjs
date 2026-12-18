import { randomBytes } from "node:crypto";
import { existsSync, mkdirSync, readdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { test, expect, asAdmin, serverRow, submitTo, fake, dockerAction } from "./fixtures.mjs";

asAdmin();
// Journeys that change files have a server of their own.
test.describe.configure({ mode: "parallel" });

async function openFiles(page, server = "Survival") {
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

async function setUploadLimit(page, limit, notice) {
  await page.goto("/settings");
  if ((await page.locator("#advanced-settings").getAttribute("open")) === null) {
    await page.locator("#advanced-settings > summary").click();
  }
  const form = page.locator("#upload-limit-form");
  await form.getByLabel("Largest file").fill(limit);
  await form.getByRole("button", { name: "Save upload limit" }).click();
  await expect(form.locator(".alert--success")).toHaveText(notice);
}

test("browsing, previewing, uploading, and changing server files", async ({ page, ownServer }) => {
  // A restore that stopped partway keeps the previous data in its own folder,
  // which Files neither shows nor lets anyone take.
  const stage = join(ownServer.data, ".ludock-restore-6f9619ff-8b86-4011-b42d-00c04fc964ff");
  mkdirSync(join(stage, "old"), { recursive: true });
  writeFileSync(join(stage, "old", "level.dat"), "previous");
  await openFiles(page, ownServer.name);
  const names = page.locator(".file-row__name");
  await expect(names).toHaveText(["world", "server.properties"]);

  await page.getByRole("button", { name: "server.properties", exact: true }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog.locator("pre")).toContainText(`motd=Hello from ${ownServer.container}`);
  await dialog.getByRole("button", { name: "Close" }).click();

  // Upload a text file and one past the preview limit.
  await page.locator("[data-upload-input]").setInputFiles([
    { name: "notes.txt", mimeType: "text/plain", buffer: Buffer.from("uploaded notes\n") },
    { name: "big.log", mimeType: "text/plain", buffer: Buffer.from(randomBytes(400 * 1024).toString("hex")) },
  ]);
  await expect(page.locator("#file-feedback")).toHaveText("2 files uploaded.");
  await expect(names).toHaveText(["world", "big.log", "notes.txt", "server.properties"]);
  await page.getByRole("button", { name: "big.log", exact: true }).click();
  await expect(dialog).toContainText("Files over 512 KiB aren’t shown here.");
  await dialog.getByRole("button", { name: "Close" }).click();

  // Uploads have no size limit until an administrator sets one under
  // Settings → Advanced; a file over it is then refused.
  const files = page.url();
  await setUploadLimit(page, "1 MiB", "Upload limit saved.");
  try {
    await page.goto(files);
    await page.locator("[data-upload-input]").setInputFiles({
      name: "huge.bin", mimeType: "application/octet-stream", buffer: Buffer.alloc(1024 * 1024 + 1),
    });
    await expect(page.locator("#file-feedback")).toContainText("Could not upload “huge.bin”: File exceeds the upload size limit of 1 MiB.");
  } finally {
    await setUploadLimit(page, "", "Upload limit removed.");
  }
  await page.goto(files);

  const [download] = await Promise.all([page.waitForEvent("download"), (async () => {
    await page.locator(".file-row", { hasText: "notes.txt" }).getByRole("button", { name: "Actions for notes.txt", exact: true }).click();
    await page.getByRole("link", { name: "Download" }).click();
  })()]);
  expect(download.suggestedFilename()).toBe("notes.txt");
  expect(readFileSync(await download.path(), "utf8")).toBe("uploaded notes\n");

  // Folders: browse into one, sort naturally, and filter.
  await page.getByRole("link", { name: "world" }).click();
  await expect(names).toHaveText(["level.dat"]);
  await page.getByRole("button", { name: "level.dat", exact: true }).click();
  await expect(dialog).toContainText("This file can’t be shown as text.");
  await dialog.getByRole("button", { name: "Close" }).click();
  await page.locator(".file-breadcrumbs").getByRole("link", { name: ownServer.container }).click();

  await page.getByRole("button", { name: "New folder" }).click();
  await dialog.getByLabel("Folder name").fill(".ludock-restore-mine");
  await dialog.getByRole("button", { name: "Create folder" }).click();
  await expect(dialog.locator(".alert--error")).toHaveText("Names starting with .ludock- are kept for Ludock’s own work folders. Choose another name.");
  await dialog.getByLabel("Folder name").fill("world");
  await dialog.getByRole("button", { name: "Create folder" }).click();
  await expect(dialog.locator(".alert--error")).toHaveText("A file or folder with that name already exists");
  await dialog.getByLabel("Folder name").fill("mods");
  await dialog.getByRole("button", { name: "Create folder" }).click();
  await expect(page.locator("#file-feedback")).toHaveText("Created “mods”.");

  // The game removes the open folder, then puts it back.
  await page.getByRole("link", { name: "mods" }).click();
  await expect(page.locator(".file-list")).toContainText("This folder is empty");
  rmSync(join(ownServer.data, "mods"), { recursive: true });
  await page.getByRole("button", { name: "Refresh" }).click();
  await expect(page.getByRole("button", { name: "New folder" })).toBeDisabled();
  await expect(page.getByRole("button", { name: "Choose files" })).toBeDisabled();
  mkdirSync(join(ownServer.data, "mods"));
  await page.getByRole("button", { name: "Try again" }).click();
  await expect(page.getByRole("button", { name: "Choose files" })).toBeEnabled();

  // One refused upload must not stop the files on either side of it.
  const mods = ["mod-1.jar", ".ludock-mod.jar", "mod-2.jar"].map(name => ({
    name, mimeType: "application/java-archive", buffer: Buffer.from(name),
  }));
  await page.locator("[data-upload-input]").setInputFiles(mods);
  await expect(page.locator("#file-feedback")).toHaveText("Uploaded 2 of 3 files. Could not upload “.ludock-mod.jar”: " +
    "Names starting with .ludock- are kept for Ludock’s own work folders. Choose another name.");
  await expect(names).toHaveText(["mod-1.jar", "mod-2.jar"]);

  // A chosen folder goes up with its folders, in one request however many
  // folders its files are in.
  const picked = test.info().outputPath("pack");
  mkdirSync(join(picked, "config", "deep"), { recursive: true });
  writeFileSync(join(picked, "a.toml"), "a\n");
  writeFileSync(join(picked, "config", "b.toml"), "b\n");
  writeFileSync(join(picked, "config", "deep", "c.toml"), "c\n");
  const puts = [];
  const countPuts = (request) => { if (request.method() === "PUT" && request.url().includes("/upload?")) puts.push(request.url()); };
  page.on("request", countPuts);
  await page.locator("[data-upload-folder-input]").setInputFiles(picked);
  await expect(page.locator("#file-feedback")).toHaveText("3 files uploaded.");
  page.off("request", countPuts);
  expect(puts).toHaveLength(1);
  expect(readFileSync(join(ownServer.data, "mods", "pack", "config", "deep", "c.toml"), "utf8")).toBe("c\n");

  // A file too deep is refused on the page, and its folders don't count
  // toward a batch's, so the rest still goes in one request.
  const tree = {};
  for (let index = 0; index < 77; index++) tree[`g${String(index).padStart(2, "0")}`] = { a: { b: { "c.txt": "c" } } };
  let deepest = { "deep.txt": "d" };
  for (let level = 0; level < 33; level++) deepest = { d: deepest };
  tree.d = deepest.d;
  puts.length = 0;
  page.on("request", countPuts);
  await dropTree(page, { spread: tree });
  await expect(page.locator("#file-feedback")).toContainText("Uploaded 77 of 78 files.");
  await expect(page.locator("#file-feedback")).toContainText("This file is more than 32 folders below the folder you upload into, so it wasn’t uploaded.");
  page.off("request", countPuts);
  expect(puts).toHaveLength(1);

  // A folder here that is a link to somewhere else is never written through.
  const elsewhere = test.info().outputPath("elsewhere");
  mkdirSync(elsewhere);
  symlinkSync(elsewhere, join(ownServer.data, "mods", "linked"));
  await page.getByRole("button", { name: "Refresh" }).click();
  await expect(page.locator(".file-row__name", { hasText: "linked" })).toHaveCount(1);
  await dropTree(page, { linked: { "x.txt": "x" } });
  await page.locator("#confirm-dialog").getByRole("button", { name: "Upload and replace" }).click();
  await expect(page.locator("#file-feedback")).toHaveText("Uploaded 0 of 1 file. Could not upload “linked/x.txt”: " +
    "The path changed, is unsafe, or cannot be accessed");
  expect(readdirSync(elsewhere)).toHaveLength(0);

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
  expect(readFileSync(join(ownServer.data, "mods", "mod-1.jar"))).toEqual(mods[0].buffer);
  expect(existsSync(join(ownServer.data, "mods", "shaders"))).toBe(false);
  await dropTree(page, drop);
  await question.getByRole("button", { name: "Upload and replace" }).click();
  await expect(page.locator("#file-feedback")).toHaveText("6 files uploaded.");
  expect(readFileSync(join(ownServer.data, "mods", "mod-1.jar"), "utf8")).toBe("new mod\n");
  expect(readFileSync(join(ownServer.data, "mods", "pack", "config", "b.toml"), "utf8")).toBe("new b\n");
  expect(readFileSync(join(ownServer.data, "mods", "pack", "a.toml"), "utf8")).toBe("a\n");
  expect(readFileSync(join(ownServer.data, "mods", "shaders", "deep", "three.glsl"), "utf8")).toBe("3");

  // The server never replaces a file unasked: one made since the folder was
  // listed isn't covered by the question about listed ones, is asked about
  // after the server answers, once for all such files, and declining leaves
  // it.
  writeFileSync(join(ownServer.data, "mods", "behind.txt"), "game\n");
  await page.locator("[data-upload-input]").setInputFiles([{ name: "behind.txt", mimeType: "text/plain", buffer: Buffer.from("mine\n") },
    { name: "mod-2.jar", mimeType: "application/java-archive", buffer: Buffer.from("new mod 2\n") }]);
  await expect(question.locator("#confirm-dialog-detail")).toContainText("1 name you chose is already in this folder: “mod-2.jar”.");
  await question.getByRole("button", { name: "Upload and replace" }).click();
  await expect(question.locator("#confirm-dialog-detail")).toHaveText("1 file you chose is already here: “behind.txt”. " +
    "Replacing it can’t be undone; otherwise it stays as it is.");
  await question.getByRole("button", { name: "Cancel" }).click();
  await expect(page.locator("#file-feedback")).toHaveText("Uploaded 1 of 2 files. “behind.txt” wasn’t uploaded: a file with that name is already here.");
  expect(readFileSync(join(ownServer.data, "mods", "mod-2.jar"), "utf8")).toBe("new mod 2\n");
  expect(readFileSync(join(ownServer.data, "mods", "behind.txt"), "utf8")).toBe("game\n");
  mkdirSync(join(ownServer.data, "mods", "late"));
  writeFileSync(join(ownServer.data, "mods", "late", "x.toml"), "game\n");
  writeFileSync(join(ownServer.data, "mods", "late", "y.toml"), "game\n");
  await dropTree(page, { late: { "x.toml": "mine x\n", "y.toml": "mine y\n", "z.toml": "mine z\n" } });
  await expect(question.locator("#confirm-dialog-detail")).toHaveText("2 files you chose are already here: “late/x.toml” and “late/y.toml”. " +
    "Replacing them can’t be undone; otherwise they stay as they are.");
  await question.getByRole("button", { name: "Upload and replace" }).click();
  await expect(page.locator("#file-feedback")).toHaveText("3 files uploaded.");
  expect(readFileSync(join(ownServer.data, "mods", "late", "y.toml"), "utf8")).toBe("mine y\n");
  await page.locator(".file-breadcrumbs").getByRole("link", { name: ownServer.container }).click();

  await page.locator(".file-row", { hasText: "mods" }).getByRole("button", { name: "Actions for mods" }).click();
  await page.getByRole("button", { name: "Rename" }).click();
  const newName = dialog.getByLabel("New name");
  const rename = dialog.getByRole("button", { name: "Rename" });
  const tooLong = "w".repeat(252) + ".dat";
  await newName.fill(tooLong);
  await rename.click();
  await expect(newName).toHaveValue(tooLong);
  await expect(dialog.getByRole("alert")).toContainText("255");
  await newName.fill("world");
  await rename.click();
  await expect(dialog.locator(".alert--error")).toHaveText("A file or folder with that name already exists");
  await newName.fill("plugins");
  await rename.click();
  await expect(page.locator("#file-feedback")).toHaveText("Renamed “mods” to “plugins”.");

  await rowAction(page, "plugins", "Delete");
  await dialog.getByRole("button", { name: "Delete folder" }).click();
  await expect(page.locator("#file-feedback")).toHaveText("Deleted “plugins”.");
  await page.getByLabel("Filter filenames").fill("server");
  await expect(names).toHaveText(["server.properties"]);

  // Refreshing picks up a stop in Docker and keeps the filter and order.
  await page.getByLabel("Sort by").selectOption("name-desc");
  await expect(page).toHaveURL(/sort=name-desc/);
  await dockerAction(ownServer.container, "stop");
  await page.getByRole("button", { name: "Refresh" }).click();
  await expect(page.locator(".files-header .server-state")).toHaveText("Stopped");
  await expect(page).toHaveURL(/q=server/);
  await expect(names).toHaveText(["server.properties"]);
  await expect(page.locator(".file-filter-summary")).toContainText("Showing 1 of 4 entries");
  expect(readFileSync(join(stage, "old", "level.dat"), "utf8")).toBe("previous");

  // The page names the server it belongs to and leads back to it.
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("Files");
  await page.getByRole("link", { name: ownServer.name, exact: true }).click();
  await expect(page.getByRole("heading", { level: 1, name: ownServer.name })).toBeVisible();
});

test("browsing a large folder a page at a time", async ({ page, ownServer }) => {
  const folder = join(ownServer.data, "crowded");
  mkdirSync(folder);
  for (let index = 0; index < 520; index++) writeFileSync(join(folder, `chunk-${index}.dat`), "");
  await openFiles(page, ownServer.name);
  await page.getByRole("link", { name: "crowded" }).click();
  const names = page.locator(".file-row__name");
  await expect(page.getByRole("status").filter({ hasText: "entries" })).toHaveText("Showing 500 of 520 entries");
  await expect(names).toHaveCount(500);
  await expect(names.first()).toHaveText("chunk-0.dat");
  await expect(names.last()).toHaveText("chunk-499.dat");
  // The sort is queued while Show more is still loading.
  let expansion;
  await page.route("**/fragments/files/**", (route) => { expansion = route; }, { times: 1 });
  await page.getByRole("button", { name: "Show 20 more" }).click();
  await expect.poll(() => Boolean(expansion)).toBe(true);
  await page.getByLabel("Sort by").selectOption("name-desc");
  await expansion.continue();
  await expect(names.first()).toHaveText("chunk-519.dat");
  await expect(names).toHaveCount(520);
  await expect(names.last()).toHaveText("chunk-0.dat");
  await expect(page.getByRole("button", { name: /Show \d+ more/ })).toHaveCount(0);
  await page.getByRole("button", { name: "Select", exact: true }).click();
  const last = page.getByRole("checkbox", { name: "Select chunk-0.dat" });
  await last.check();
  writeFileSync(join(folder, "chunk-520.dat"), "");
  await page.getByRole("button", { name: "Refresh" }).click();
  await expect(names.first()).toHaveText("chunk-520.dat");
  await expect(last).toBeChecked();
  await page.reload();
  await expect(names).toHaveCount(521);
  await page.getByRole("button", { name: "Select", exact: true }).click();
  await page.getByRole("checkbox", { name: "Select all shown" }).check();
  const bar = page.locator("[data-selection-bar]");
  await expect(bar).toContainText("Choose up to 500 at a time");
  await expect(bar.getByRole("button", { name: "Download" })).toBeDisabled();
  const filter = page.getByLabel("Filter filenames");
  await filter.fill("chunk-51");
  await expect(names).toHaveText([...Array.from({ length: 10 }, (_, index) => `chunk-${519 - index}.dat`), "chunk-51.dat"]);
  await expect(bar.getByRole("button", { name: "Download" })).toBeEnabled();
  await filter.clear();
  await expect(names).toHaveCount(521);

  await page.getByRole("navigation", { name: "Current folder" }).getByRole("link").first().click();
  await page.getByRole("link", { name: "crowded" }).click();
  await page.getByRole("button", { name: "Show 21 more" }).press("Enter");
  await expect(page.getByRole("button", { name: "chunk-500.dat", exact: true })).toBeFocused();
});

test("the last sort chosen while a filter is loading applies", async ({ page }) => {
  await openFiles(page);
  // Holds the filter's answer, so two sorts are chosen while it loads.
  let release;
  const held = new Promise((resolve) => { release = resolve; });
  let waiting = false;
  await page.route("**/fragments/files/**", async (route) => {
    if (!waiting) {
      waiting = true;
      await held;
    }
    await route.continue();
  });
  // Type while the folder is visible but htmx is still loading.
  let script;
  await page.route("**/vendor/htmx.min.js*", (route) => { script = route; }, { times: 1 });
  await page.reload({ waitUntil: "commit" });
  await expect.poll(() => Boolean(script)).toBe(true);
  await page.getByLabel("Filter filenames").fill("o");
  await script.continue();
  await expect.poll(() => waiting).toBe(true);
  await page.getByLabel("Sort by").selectOption("name-desc");
  await page.getByLabel("Sort by").selectOption("size-desc");
  release();
  await expect(page).toHaveURL(/q=o&root=[^&]+&sort=size-desc$/);
  await expect(page.getByLabel("Sort by")).toHaveValue("size-desc");
  await page.unroute("**/fragments/files/**");
});


test("editing a text file in the browser and saving it", async ({ page, ownServer }) => {
  const properties = join(ownServer.data, "server.properties");
  // The browser edits LF text, even when the game wrote a BOM and CRLF.
  const original = Buffer.from("\ufeffop=alex\r\nlevel=4\r\n");
  writeFileSync(properties, original);
  await openFiles(page, ownServer.name);
  await page.getByRole("button", { name: "server.properties", exact: true }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByRole("button", { name: "Edit" }).click();
  await expect(dialog).toContainText("A running game may overwrite this file, or ignore the change until it restarts.");
  const editor = dialog.getByRole("textbox", { name: "Edit server.properties" });
  await expect(editor).toHaveValue("op=alex\nlevel=4\n");
  // Text over the limit is refused and stays in the editor to shorten.
  const long = "x".repeat(520 * 1024);
  await editor.fill(long);
  await dialog.getByRole("button", { name: "Save" }).click();
  await expect(dialog.locator(".alert--error")).toHaveText("The file would be over 512 KiB, so it can’t be saved here.");
  expect(await editor.inputValue()).toBe(long);
  expect(readFileSync(properties)).toEqual(original);
  // Exactly what is typed is saved, including no final newline.
  await editor.fill("\nmotd=Edited in the browser\nmax-players=5");
  await dialog.getByRole("button", { name: "Save" }).click();
  await expect(dialog.locator(".alert--success")).toHaveText("Saved “server.properties”.");
  await expect(dialog.locator("pre")).toContainText("motd=Edited in the browser");
  const saved = "\ufeff\r\nmotd=Edited in the browser\r\nmax-players=5";
  expect(readFileSync(properties, "utf8")).toBe(saved);

  // Cancel leaves the file as it was, and Save waits while it loads.
  await dialog.getByRole("button", { name: "Edit" }).click();
  await dialog.getByRole("textbox").fill("discarded");
  let release;
  const held = new Promise((resolve) => { release = resolve; });
  await page.route("**/fragments/files/**/preview?*", async (route) => { await held; await route.continue(); });
  await dialog.getByRole("button", { name: "Cancel" }).click();
  await expect(dialog.getByRole("button", { name: "Save" })).toBeDisabled();
  release();
  await expect(dialog.locator("pre")).toContainText("max-players=5");
  await page.unroute("**/fragments/files/**/preview?*");
  expect(readFileSync(properties, "utf8")).toBe(saved);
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
  // Escape doesn't throw the unsaved text away.
  await editor.press("Escape");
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
});

test("a save or upload whose result is lost is reported as unconfirmed, not failed", async ({ page, ownServer }) => {
  const properties = join(ownServer.data, "server.properties");
  await openFiles(page, ownServer.name);
  await page.getByRole("button", { name: "server.properties", exact: true }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByRole("button", { name: "Edit" }).click();
  const editor = dialog.getByRole("textbox", { name: "Edit server.properties" });
  await editor.fill("motd=Maybe saved\n");
  // The daemon loses the result after the helper wrote the file.
  await fake("/fake/lose-upload");
  await dialog.getByRole("button", { name: "Save" }).click();
  await expect(dialog.locator(".alert--error")).toHaveText(
    "The save of “server.properties” could not be confirmed. It may have completed. Copy your text, then reopen the file to check it before saving again.");
  await expect(editor).toHaveValue("motd=Maybe saved\n");
  expect(readFileSync(properties, "utf8")).toBe("motd=Maybe saved\n");
  await dialog.getByRole("button", { name: "Cancel" }).click();
  await expect(dialog.locator("pre")).toContainText("motd=Maybe saved");
  await dialog.getByRole("button", { name: "Close" }).click();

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

  // Both are in the audit log, since either may have happened.
  for (const [action, label] of [["server.file.edited", "Edited a file"], ["server.file.uploaded", "Uploaded a file"]]) {
    await page.goto("/activity?show=everything&action=" + action);
    await expect(page.locator(".audit-entry").first()).toContainText(label);
  }
});

test("file controls follow a member’s access", async ({ member, ownServer }) => {
  const { page: viewer, grant } = await member(ownServer, "files.read");
  await openFiles(viewer, ownServer.name);
  expect(await viewer.locator("#file-list").getAttribute("data-names")).toBeNull();
  await viewer.getByRole("button", { name: "server.properties", exact: true }).click();
  const dialog = viewer.getByRole("dialog");
  await expect(dialog.locator("pre")).toContainText("motd=");
  await expect(dialog.getByRole("link", { name: "Download" })).toBeVisible();
  await expect(dialog.getByRole("button", { name: "Edit" })).toHaveCount(0);
  // Asking for the editor directly still shows only the preview.
  const root = await viewer.locator("[data-files-root]").getAttribute("data-files-root");
  const fragment = await viewer.request.get(`${new URL(viewer.url()).pathname.replace("/files/", "/fragments/files/")}/preview?root=${root}&path=server.properties&edit=1`);
  const body = await fragment.text();
  expect(body).toContain("Contents of server.properties");
  expect(body).not.toContain("data-file-editor");

  // Readers can download files, but have no actions for symbolic links.
  symlinkSync("server.properties", join(ownServer.data, "linked.properties"));
  writeFileSync(join(ownServer.data, "viewer-pack.zip"), "");
  await viewer.reload();
  await viewer.getByRole("button", { name: "Select" }).click();
  const bar = viewer.locator("[data-selection-bar]");
  await expect(row(viewer, "linked.properties").getByRole("button")).toHaveCount(0);
  const link = viewer.getByRole("checkbox", { name: "Select linked.properties" });
  await expect(link).toHaveCount(0);
  await expect(bar.getByRole("button", { name: "Download" })).toBeVisible();
  await expect(bar.getByRole("button", { name: /Move|Delete/ })).toHaveCount(0);
  await viewer.getByRole("button", { name: "Actions for viewer-pack.zip" }).click();
  await expect(viewer.locator("#file-list").getByRole("link", { name: "Download" }).first()).toBeVisible();
  await expect(viewer.getByRole("button", { name: "Unpack" })).toHaveCount(0);

  // Keep the selection while the owner adds and removes editing.
  const readOnly = viewer.getByText("You can browse and download files, but not change them.");
  await viewer.getByRole("button", { name: "Actions for viewer-pack.zip" }).click();
  await viewer.getByRole("checkbox", { name: "Select server.properties" }).check();
  await grant("files.read", "files.write");
  await viewer.getByRole("button", { name: "Refresh" }).click();
  await expect(viewer.getByRole("button", { name: "Choose files" })).toBeEnabled();
  await expect(bar.getByRole("button", { name: "Move…" })).toBeEnabled();
  await expect(readOnly).toHaveCount(0);
  await link.check();
  await expect(bar.getByRole("button", { name: "Move…" })).toBeDisabled();
  await expect(bar.getByRole("button", { name: "Download" })).toBeDisabled();
  await expect(bar.getByRole("button", { name: "Delete…" })).toBeEnabled();
  await grant("files.read");
  await viewer.getByRole("button", { name: "Refresh" }).click();
  await expect(readOnly).toBeVisible();
  await expect(link).toHaveCount(0);
  await expect(bar.getByRole("button", { name: /Move|Delete/ })).toHaveCount(0);
  await expect(bar.getByRole("button", { name: "Download" })).toBeEnabled();
});

async function rowAction(page, name, action) {
  await page.getByRole("button", { name: `Actions for ${name}`, exact: true }).click();
  await page.getByRole("button", { name: action, exact: true }).click();
}

test("Unpack confirms the selected archive and sends its folder and name", { tag: "@smoke" }, async ({ page, ownServer }) => {
  const folder = join(ownServer.data, "worlds");
  mkdirSync(folder);
  writeFileSync(join(folder, "Skyblock.zip"), "");
  await openFiles(page, ownServer.name);
  await page.getByRole("link", { name: "worlds", exact: true }).click();
  await rowAction(page, "Skyblock.zip", "Unpack");
  const dialog = page.getByRole("dialog", { name: "Unpack “Skyblock.zip”?" });
  await expect(dialog).toContainText("Nothing that exists is replaced.");
  const body = await submitTo(page, `/files/${ownServer.id}/unpack`, dialog.getByRole("button", { name: "Unpack" }));
  expect(body).toMatchObject({ path: "worlds/Skyblock.zip", type: "file" });
  expect(body.root).toBe(await page.locator("[data-files-root]").getAttribute("data-files-root"));
  expect(body.bindingRevision).toBeTruthy();
});

test("a change's notice arrives with the folder it changed, so no old row is left to click", async ({ page, ownServer }) => {
  await openFiles(page, ownServer.name);
  const names = page.locator(".file-row__name");
  await expect(names).toHaveText(["world", "server.properties"]);
  const list = /\/fragments\/files\/[^/?]+\?/;
  const { promise: refreshing, resolve } = Promise.withResolvers();
  await page.route(list, resolve, { times: 1 });
  const feedback = page.locator("#file-feedback");
  const shown = () => names.allTextContents();

  await page.locator("[data-upload-input]").setInputFiles([{ name: "notes.txt", mimeType: "text/plain", buffer: Buffer.from("notes\n") }]);
  // Upload waits for a separate folder read. Rename and Delete must include it in their own replies.
  const refresh = await refreshing;
  await expect(feedback).not.toHaveText("1 file uploaded.");
  await refresh.continue();
  await expect(feedback).toHaveText("1 file uploaded.");
  await page.route(list, route => route.fulfill({ status: 204 }));
  expect(await shown()).toEqual(["world", "notes.txt", "server.properties"]);

  const dialog = page.getByRole("dialog");
  await row(page, "notes.txt").getByRole("button", { name: "Actions for notes.txt" }).click();
  await page.getByRole("button", { name: "Rename" }).click();
  await dialog.getByLabel("New name").fill("a.txt");
  await dialog.getByRole("button", { name: "Rename" }).click();
  await expect(feedback).toHaveText("Renamed “notes.txt” to “a.txt”.");
  expect(await shown()).toEqual(["world", "a.txt", "server.properties"]);

  await row(page, "a.txt").getByRole("button", { name: "Actions for a.txt" }).click();
  await page.getByRole("button", { name: "Delete" }).click();
  await dialog.getByRole("button", { name: "Delete file" }).click();
  await expect(feedback).toHaveText("Deleted “a.txt”.");
  expect(await shown()).toEqual(["world", "server.properties"]);

  // Docker points the same game at other data while the confirmation is open.
  await rowAction(page, "server.properties", "Delete");
  await expect(dialog).toBeVisible();
  const moved = join(ownServer.data, "replacement");
  mkdirSync(moved);
  writeFileSync(join(moved, "server.properties"), "motd=New");
  await fake("/fake/recreate", { container: ownServer.container, mount: `${ownServer.data}=${moved}` });
  await dialog.getByRole("button", { name: "Delete file" }).click();
  await expect(dialog.getByRole("alert")).toContainText("The server changed in Docker");
  expect(readFileSync(join(moved, "server.properties"), "utf8")).toBe("motd=New");
});

test("selecting several entries and deleting them", async ({ page, ownServer }) => {
  const folder = join(ownServer.data, "logs");
  mkdirSync(folder);
  for (const name of ["2026-01.log", "2026-02.log", "latest.log"]) writeFileSync(join(folder, name), name);
  await openFiles(page, ownServer.name);
  // Selecting stays out of the way until someone asks for it.
  await expect(page.locator(".file-row__select").first()).toBeHidden();
  await expect(page.locator("[data-selection-bar]")).toBeHidden();
  await page.getByRole("link", { name: "logs", exact: true }).click();
  await page.getByRole("button", { name: "Select" }).click();
  const bar = page.locator("[data-selection-bar]");
  await expect(bar).toContainText("0 selected");
  await expect(bar.getByRole("button", { name: "Delete…" })).toBeDisabled();
  await page.getByRole("checkbox", { name: "Select all shown" }).check();
  await expect(bar).toContainText("3 selected");
  const filter = page.getByLabel("Filter filenames");
  await filter.fill("2026-");
  await expect(bar).toContainText("2 selected");
  await filter.clear();
  await expect(page.getByRole("checkbox", { name: "Select latest.log" })).toBeVisible();
  await page.getByLabel("Sort by").selectOption("name-desc");
  await expect(page.locator(".file-row__name").first()).toHaveText("latest.log");
  await bar.getByRole("button", { name: "Delete…" }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog.getByRole("heading")).toHaveText("Delete 2 items?");
  await expect(dialog.locator("li")).toHaveText(["2026-02.log", "2026-01.log"]);
  // The second file becomes a folder while Delete is open. Nothing in the selection may go.
  const replaced = join(folder, "2026-01.log");
  rmSync(replaced);
  mkdirSync(replaced);
  writeFileSync(join(replaced, "saved.txt"), "keep");
  await dialog.getByRole("button", { name: "Delete 2 items" }).click();
  await expect(dialog.getByRole("alert")).toContainText("Refresh the folder");
  expect(readFileSync(join(folder, "2026-02.log"), "utf8")).toBe("2026-02.log");
  expect(readFileSync(join(replaced, "saved.txt"), "utf8")).toBe("keep");
  await dialog.getByRole("button", { name: "Close" }).click();
  await page.getByRole("button", { name: "Refresh", exact: true }).click();
  await expect(bar).toContainText("1 selected");
  await page.getByRole("checkbox", { name: "Select 2026-01.log" }).check();
  await bar.getByRole("button", { name: "Delete…" }).click();
  await dialog.getByRole("button", { name: "Delete 2 items" }).click();
  await expect(page.locator("#file-feedback")).toHaveText("Deleted 2 items.");
  expect(await page.locator(".file-row__name").allTextContents()).toEqual(["latest.log"]);
  await expect(bar).toBeHidden();
  expect(readdirSync(folder)).toEqual(["latest.log"]);

  // A phone hides the column headings. Select all still works.
  await page.setViewportSize({ width: 375, height: 812 });
  await page.getByRole("button", { name: "Select" }).click();
  await page.getByRole("checkbox", { name: "Select all shown" }).check();
  await expect(bar).toContainText("1 selected");
  await bar.getByRole("button", { name: "Cancel" }).click();
  await expect(bar).toBeHidden();
  await expect(page.locator("[data-file-select]")).not.toBeChecked();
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
