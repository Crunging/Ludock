import { request } from "node:http";
import { join } from "node:path";
import { test, expect, signIn, createUser, serverRow, openServer, shareServer, expectOperationSucceeded, fake } from "./fixtures.mjs";

test.describe.configure({ mode: "parallel" });

/** Recreates a container with changed environment variables and labels, or a new name, as Portainer or Compose would; a bare KEY removes it. */
function recreate(container, { env = [], label = [], name }) {
  const query = new URLSearchParams({ container });
  if (name) query.set("name", name);
  for (const entry of env) query.append("env", entry);
  for (const entry of label) query.append("label", entry);
  return new Promise((resolve, reject) => {
    const call = request({ socketPath: join(process.env.LUDOCK_E2E_DIR, "docker", "docker.sock"), method: "POST",
      path: "/fake/recreate?" + query }, (response) => {
      response.resume();
      response.on("end", resolve);
    });
    call.on("error", reject);
    call.end();
  });
}

async function deleteUser(adminPage, username) {
  await adminPage.goto("/users");
  await adminPage.locator(".user-row", { hasText: username }).getByRole("button", { name: "Delete" }).click();
  await adminPage.getByRole("dialog", { name: `Delete ${username}?` }).getByRole("button", { name: "Delete user" }).click();
  await expect(adminPage.locator("#users .alert--success")).toHaveText(`Deleted ${username}.`);
}

test("sharing survives a duplicate Compose container and a change of password or label", async ({ session }) => {
  const adminPage = await session({ storageState: process.env.LUDOCK_E2E_ADMIN_STATE });
  await createUser(adminPage, "steady", "steady password one");
  await shareServer(adminPage, "Survival", "steady", ["Send console commands"]);
  const operator = await session();
  await signIn(operator, "steady", "steady password one");
  try {
    // Only the duplicate emits events while it hides Survival and then goes away.
    const survival = serverRow(operator, "Survival");
    await expect(survival).toBeVisible();
    await fake("/fake/game", { game: "minecraft-compose", name: "games-minecraft-1" });
    try {
      await expect(operator.getByText("No shared servers available right now")).toBeVisible();
    } finally {
      await fake("/fake/remove", { container: "games-minecraft-1" });
    }
    await expect(survival).toBeVisible();

    // Another password, the console password set in the environment, and a
    // new Ludock label.
    await recreate("minecraft", { env: ["DB_PASS=rotated-db-secret", "RCON_PASSWORD=dev-rcon-secret"],
      label: ["ludock.console.password-env=RCON_PASSWORD"] });

    // The console reaches the new container, so Ludock has seen it.
    await operator.goto("/");
    await survival.getByRole("link", { name: "Console" }).click();
    await expect(operator.locator("[data-console-status]")).toHaveText("Connected");
    await operator.getByLabel("Game command").fill("list");
    await operator.getByRole("button", { name: "Send" }).click();
    await expect(operator.locator(".xterm-rows")).toContainText("There are 0 of a max of 10 players online:");

    await openServer(adminPage, "Survival");
    await expect(adminPage.getByRole("heading", { name: "This server changed in Docker" })).toHaveCount(0);
    // Needs attention shows nothing at all when nothing is wrong.
    const loaded = adminPage.waitForResponse((response) => response.url().includes("/fragments/attention"));
    await adminPage.goto("/");
    await loaded;
    await expect(adminPage.locator("#attention")).not.toContainText("Server changed");
  } finally {
    await recreate("minecraft", { env: ["DB_PASS=dev-db-secret", "RCON_PASSWORD"], label: ["ludock.console.password-env"] });
    await deleteUser(adminPage, "steady");
  }
});

test("a new game pauses shared access until an administrator confirms it", async ({ session }) => {
  const adminPage = await session({ storageState: process.env.LUDOCK_E2E_ADMIN_STATE });
  await createUser(adminPage, "friend", "friend password one");
  await shareServer(adminPage, "enshrouded", "friend", ["Restart", "Set up their own schedules"]);
  await expect(adminPage.locator("#sharing .alert--success")).toHaveText("Shared with friend.");
  const friend = await session();
  await signIn(friend, "friend", "friend password one");
  await friend.getByRole("link", { name: "enshrouded", exact: true }).click();
  const serverURL = friend.url();
  await friend.locator(".section-tabs").getByRole("link", { name: "Schedules" }).click();
  await friend.locator("#schedule-form").getByRole("button", { name: "Add schedule" }).click();
  await expect(friend.locator("#schedule-list tbody tr")).toHaveCount(1);
  let friendDeleted = false;
  try {
    await recreate("enshrouded", { label: ["ludock.game=valheim"] });
    // The confirmation reaches the page the owner already has open.
    const notice = adminPage.locator(".notice-panel");
    await expect(notice.getByRole("heading", { name: "This server changed in Docker" })).toBeVisible();
    await expect(adminPage.locator("#sharing-help")).toContainText("An administrator must confirm the change");

    const level = adminPage.getByLabel("Access for friend");
    await level.selectOption("see");
    await adminPage.locator(".share-row").getByRole("button", { name: "Save" }).click();
    await expect(adminPage.locator("#sharing .alert--error")).toContainText("The server changed in Docker");
    await expect(level).toHaveValue("custom");

    // The administrator keeps full use of the server and sees why sharing
    // is paused.
    // Pages reuse discovery for two seconds; Docker's events refresh it.
    await expect(async () => {
      await adminPage.goto("/");
      await expect(serverRow(adminPage, "enshrouded")).toContainText("Changed in Docker. Sharing is paused until you confirm.", { timeout: 1_000 });
    }).toPass({ timeout: 15_000 });
    await expect(adminPage.locator(".needs-attention")).toContainText("Server changed");
    await openServer(adminPage, "enshrouded");
    await expect(notice).toContainText("Its game or data folders changed.");
    await expect(adminPage.locator(".detail-actions").getByRole("button", { name: "Start" })).toBeEnabled();
    await expect(adminPage.locator(".section-tabs").getByRole("link")).toContainText(["Overview", "Activity", "Schedules"]);
    await adminPage.locator(".section-tabs").getByRole("link", { name: "Schedules" }).click();
    await expect(adminPage.locator("#schedule-list")).toContainText("The server’s game or data folders changed.");

    // The friend can't use the server until then, and is told it is
    // paused, with nothing about what changed.
    const paused = "enshrouded is paused until an administrator confirms a change to it";
    await friend.goto(serverURL);
    await expect(friend.getByRole("heading", { level: 1, name: "Server paused" })).toBeVisible();
    await expect(friend.getByText(paused)).toBeVisible();
    await expect(friend.getByRole("button")).toHaveText(["Sign out"]);
    await friend.goto("/");
    await expect(friend.getByText(paused + ".")).toBeVisible();
    await expect(friend.getByText("No servers shared with you yet")).toHaveCount(0);
    await expect(friend.getByText(/valheim|folder/i)).toHaveCount(0);

    await adminPage.goto("/users");
    const shared = adminPage.getByRole("list", { name: "Servers shared with friend" });
    await expect(shared).toContainText("enshrouded Custom · Sharing paused");
    await shared.getByRole("link", { name: "enshrouded" }).click();
    await notice.getByRole("button", { name: "Confirm and restore access" }).click();
    await expect(adminPage.locator(".notice-panel")).toHaveCount(0);

    // The friend's server and schedule come back as they were.
    await friend.getByRole("link", { name: "enshrouded", exact: true }).click();
    await expect(friend.getByRole("heading", { level: 1, name: "enshrouded" })).toBeVisible();
    await friend.locator(".section-tabs").getByRole("link", { name: "Schedules" }).click();
    const schedule = friend.locator("#schedule-list tbody tr");
    await expect(schedule).toHaveCount(1);
    await expect(schedule).not.toContainText("changed");
    await expect(schedule).toContainText("Restart");

    // Deleting the friend stops their schedule until an administrator saves
    // it, which makes it theirs.
    await adminPage.goto("/users");
    await expect(shared).toHaveText("enshrouded Custom");
    await adminPage.locator(".user-row", { hasText: "friend" }).getByRole("button", { name: "Delete" }).click();
    const confirm = adminPage.getByRole("dialog", { name: "Delete friend?" });
    await expect(confirm).toContainText("Their schedule stops until an administrator saves it again.");
    await confirm.getByRole("button", { name: "Delete user" }).click();
    await expect(adminPage.locator("#users .alert--success")).toHaveText("Deleted friend.");
    friendDeleted = true;
    await openServer(adminPage, "enshrouded");
    await adminPage.locator(".section-tabs").getByRole("link", { name: "Schedules" }).click();
    const orphan = adminPage.locator("#schedule-list tbody tr");
    await expect(orphan).toContainText("Set up by a deleted account");
    await expect(orphan).toContainText("Its owner’s account was deleted.");
    await expect(orphan.locator("td").nth(2)).toHaveText("Suspended");
    await orphan.getByRole("link", { name: "Edit" }).click();
    await expect(adminPage.locator("#schedule-form")).toContainText("saving makes it yours");
    await adminPage.locator("#schedule-form").getByRole("button", { name: "Save changes" }).click();
    await expect(orphan).not.toContainText("deleted");
    await expect(orphan).not.toContainText("Set up by");
    await orphan.getByRole("button", { name: "Delete" }).click();
    await adminPage.getByRole("dialog", { name: "Delete this schedule?" }).getByRole("button", { name: "Delete schedule" }).click();
    await expect(adminPage.locator("#schedule-list")).toContainText("No schedules.");
  } finally {
    if (!friendDeleted) await deleteUser(adminPage, "friend");
    await recreate("enshrouded", { label: ["ludock.game"] });
  }
});

test("moving a renamed server keeps its saved name, backups, schedules and sharing", async ({ session, ownServer }) => {
  const adminPage = await session({ storageState: process.env.LUDOCK_E2E_ADMIN_STATE });
  await createUser(adminPage, "mover", "mover password one");
  try {
    await shareServer(adminPage, ownServer.name, "mover", "Can run it");
    const tabs = adminPage.locator(".section-tabs");
    await tabs.getByRole("link", { name: "Overview" }).click();
    // Another game is already called Survival.
    const renamed = "Survival";
    const editName = async (value) => {
      await adminPage.getByText("Details", { exact: true }).click();
      await adminPage.getByText("Edit name in Ludock").click();
      await adminPage.getByRole("textbox", { name: "Name in Ludock" }).fill(value);
      await adminPage.getByRole("button", { name: "Save name" }).click();
    };
    await editName(" Friends   world ");
    ownServer.name = "Friends world";
    await expect(adminPage.getByRole("heading", { level: 1 })).toHaveText(ownServer.name);
    await adminPage.getByText("Add a note for players", { exact: true }).click();
    await adminPage.getByRole("textbox", { name: "Note for players" }).fill("Password: friends");
    await adminPage.getByRole("button", { name: "Save note" }).click();
    await expect(adminPage.locator(".player-note")).toHaveText("Password: friends");
    await adminPage.getByText("Edit join address", { exact: true }).click();
    await adminPage.getByRole("textbox", { name: "Join address" }).fill("[2001:db8::5]:25566");
    await adminPage.getByRole("button", { name: "Save address" }).click();
    await expect(adminPage.locator(".copy-address code")).toHaveText("[2001:db8::5]:25566");
    await tabs.getByRole("link", { name: "Backups" }).click();
    await adminPage.getByRole("button", { name: "Create backup" }).click();
    await adminPage.getByRole("dialog", { name: `Back up ${ownServer.name}?` }).getByRole("button", { name: "Create backup" }).click();
    await expectOperationSucceeded(adminPage);
    await tabs.getByRole("link", { name: "Schedules" }).click();
    await adminPage.locator("#schedule-form").getByRole("button", { name: "Add schedule" }).click();
    // Saving reloads the page; a goto sent while that reload commits is dropped.
    await expect(adminPage).toHaveURL(/saved=created/);
    await expect(adminPage.locator("#schedule-list tbody tr")).toHaveCount(1);

    await recreate(ownServer.container, { name: `${ownServer.container}-world`, label: [`ludock.name=${renamed}`] });
    ownServer.container += "-world";
    const destination = `${renamed} (${ownServer.container})`;
    const item = adminPage.locator(".needs-attention li", { hasText: ownServer.name });
    await expect(async () => {
      await adminPage.goto("/");
      await expect(item).toContainText(`Looks like it was renamed to ${destination}`, { timeout: 1_000 });
    }).toPass({ timeout: 15_000 });
    const friend = await session();
    await signIn(friend, "mover", "mover password one");
    await expect(friend.getByText("No shared servers available right now")).toBeVisible();
    await expect(friend.locator("#servers")).not.toContainText(ownServer.name);
    await item.getByRole("button", { name: `Move them from ${ownServer.name} to ${destination}` }).click();
    const confirm = adminPage.getByRole("dialog", { name: `Move ${ownServer.name} to ${destination}?` });
    await expect(confirm).toContainText("Ludock will move 1 backup, 1 schedule, and sharing with 1 person to");
    await confirm.getByRole("button", { name: `Move to ${destination}` }).click();
    const result = adminPage.locator("#action-error");
    await expect(result).toContainText(`Moved ${ownServer.name} to ${renamed}: 1 backup, 1 schedule, and sharing with 1 person.`);
    await result.getByRole("link", { name: `Open ${ownServer.name}` }).click();
    await expect(adminPage.getByRole("heading", { level: 1 })).toHaveText(ownServer.name);
    ownServer.id = adminPage.url().match(/\/servers\/([^/?]+)/)[1];

    // The friend sees the move, then the new name without a reload.
    const shared = serverRow(friend, ownServer.name);
    await expect(shared.locator(".copy-address code")).toHaveText("[2001:db8::5]:25566");
    await shared.getByRole("link", { name: ownServer.name }).click();
    await expect(friend).toHaveTitle(`${ownServer.name} · Ludock`);
    await editName("");
    await expect(adminPage.getByRole("heading", { level: 1 })).toHaveText(renamed);
    await expect(friend).toHaveTitle(`${renamed} · Ludock`);
    await expect(adminPage.locator(".player-note")).toHaveText("Password: friends");
    await tabs.getByRole("link", { name: "Backups" }).click();
    await expect(adminPage.locator("#backup-list tbody tr")).toHaveCount(1);
    await tabs.getByRole("link", { name: "Schedules" }).click();
    await expect(adminPage.locator("#schedule-list tbody tr")).toHaveCount(1);
    await adminPage.goto("/");
    await expect(serverRow(adminPage, ownServer.name)).toHaveCount(0);

    await adminPage.goto("/users");
    await expect(adminPage.getByRole("list", { name: "Servers shared with mover" })).toHaveText(`${destination} Can run it`);
    const option = `select[name="serverId"] option[value="${ownServer.id}"]`;
    await adminPage.goto("/activity");
    await expect(adminPage.locator(option)).toHaveText(destination);
    await friend.goto("/activity");
    await expect(friend.locator(option)).toHaveText(renamed);
  } finally {
    await deleteUser(adminPage, "mover");
  }
});
