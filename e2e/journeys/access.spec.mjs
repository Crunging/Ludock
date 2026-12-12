import { randomBytes } from "node:crypto";
import { test, expect, signIn, createUser, serverRow, openServer, shareServer, chooseAccess, dockerAction } from "./fixtures.mjs";

async function openSharing(page, server) {
  await openServer(page, server);
  await page.locator(".section-tabs").getByRole("link", { name: "Sharing" }).click();
  await expect(page).toHaveURL(/\?tab=sharing$/);
  return page.locator("#sharing");
}

const shareRow = (sharing, username) => sharing.locator(".share-row", { has: sharing.page().getByText(username, { exact: true }) });

test("sharing a server with someone new by invite link, and what they can see", async ({ session }) => {
  const admin = await session({ storageState: process.env.LUDOCK_E2E_ADMIN_STATE });
  const sharing = await openSharing(admin, "Survival");
  const form = sharing.locator("form.share-form");
  // The person list appears once other members exist.
  if (await form.getByLabel("Person").count()) await form.getByLabel("Person").selectOption("new");
  await form.getByLabel("Their username").fill("pal");
  await expect(form.getByLabel("Access")).toHaveValue("run");
  await chooseAccess(form, "Can see it");
  await expect(form.getByText("Whether it’s running, who is online, and the address to join.")).toBeVisible();
  await form.getByRole("button", { name: "Share" }).click();
  await expect(sharing.locator(".alert--success")).toHaveText("Shared with pal. Send them this link to choose a password and sign in.");
  const result = sharing.getByRole("region", { name: "Invite link for pal" });
  const link = await result.getByRole("textbox").inputValue();
  await expect(result.getByRole("button", { name: "Copy link" })).toBeVisible();
  await expect(shareRow(sharing, "pal").getByLabel("Access for pal")).toHaveValue("see");

  await admin.locator(".section-tabs").getByRole("link", { name: "Overview" }).click();
  await admin.getByText("Add a note for players", { exact: true }).click();
  const note = 'Join world "<script>"\nBring a pickaxe.';
  const editor = admin.getByRole("textbox", { name: "Note for players" });
  await editor.fill(note);
  await admin.evaluate(() => new Promise(resolve => {
    document.querySelector("#overview-live").addEventListener("htmx:after:settle", () => resolve(), { once: true });
    document.body.dispatchEvent(new Event("availability-changed", { bubbles: true }));
  }));
  await expect(editor).toHaveValue(note);
  await admin.getByRole("button", { name: "Save note" }).click();
  await expect(admin.getByText("Edit note for players", { exact: true })).toBeVisible();

  // The friend chooses a password and finds only that server.
  const pal = await session();
  await pal.goto(link);
  await pal.getByLabel("New password").fill("pal chose this password");
  await pal.getByLabel("Confirm password").fill("pal chose this password");
  await pal.getByRole("button", { name: "Save and sign in" }).click();
  await expect(pal.locator(".server-row")).toHaveCount(1);
  const row = serverRow(pal, "Survival");
  const copy = row.getByRole("button", { name: "Copy address for Survival" });
  await expect(copy).toBeVisible();
  const detected = await copy.getAttribute("data-copy");

  // A friend with the page already open gets the address they can use.
  const editAddress = admin.getByText("Edit join address", { exact: true });
  const address = admin.getByRole("textbox", { name: "Join address" });
  const saveAddress = admin.getByRole("button", { name: "Save address" });
  await editAddress.click();
  await expect(address).toHaveValue("");
  await address.fill("0.0.0.0:25565");
  await saveAddress.click();
  await expect(admin.locator("#join-address-result .alert--error")).toContainText("0.0.0.0 and ::");
  await address.fill("play.example.com:30000");
  await saveAddress.click();
  await expect(copy).toHaveAttribute("data-copy", "play.example.com:30000");
  await expect(row.getByRole("button", { name: "Stop" })).toHaveCount(0);
  await expect(row.getByRole("link", { name: "Console" })).toHaveCount(0);
  await pal.getByRole("link", { name: "Survival", exact: true }).click();
  await expect(pal.locator(".section-tabs").getByRole("link")).toHaveText(["Overview", "Activity"]);
  await expect(pal.locator(".player-note")).toHaveText(note, { useInnerText: true });
  await expect(pal.locator("[name=note], [name=address], [data-keep-draft]")).toHaveCount(0);
  await expect(pal.locator(".copy-address code")).toHaveText("play.example.com:30000");
  await editAddress.click();
  await expect(address).toHaveValue("play.example.com:30000");
  await address.fill("");
  await saveAddress.click();
  await expect(pal.locator(".copy-address code")).toHaveText(detected);
  await admin.getByText("Edit note for players", { exact: true }).click();
  await expect(editor).toHaveValue(note);
  await editor.fill("");
  await admin.getByRole("button", { name: "Save note" }).click();
  await expect(admin.getByText("Add a note for players", { exact: true })).toBeVisible();
  await expect(pal.locator(".detail-actions")).toHaveCount(0);
  // Their menu and the server's page hold only what they can use: no
  // Docker details, and nothing that says to ask an administrator.
  await expect(pal.getByRole("navigation", { name: "Primary navigation" }).getByRole("link")).toHaveText(["Servers", "Activity"]);
  const facts = pal.locator(".overview-facts dt, .overview-details dt");
  await expect(facts.first()).toBeVisible();
  for (const docker of ["Ports", "Container", "Image"]) await expect(facts.filter({ hasText: docker })).toHaveCount(0);
  await expect(pal.locator(".detail-header code")).toHaveCount(0);
  // Activity offers only results that can apply to them: no updates.
  await pal.locator(".section-tabs").getByRole("link", { name: "Activity" }).click();
  await expect(pal.getByLabel("Result").locator("option")).toHaveText(["Any result", "Queued", "Running", "Succeeded", "Skipped", "Failed", "Interrupted", "Cancelled"]);
  await pal.locator(".section-tabs").getByRole("link", { name: "Overview" }).click();
  await expect(pal.getByText("administrator", { exact: false })).toHaveCount(0);

  // Requests the page doesn't offer are refused.
  const id = pal.url().match(/\/servers\/([^/?]+)/)[1];
  const csrf = await pal.locator('meta[name="csrf-token"]').getAttribute("content");
  const headers = { "HX-Request": "true" };
  for (const action of ["start", "stop", "restart", "sharing"]) {
    const response = await pal.request.post(`/servers/${id}/${action}`, { form: { _csrf: csrf, person: "new", username: "sneaky", level: "full" }, headers });
    expect(response.status(), action).toBe(403);
  }
  // The console page, opened by hand, says they can't use it and names no
  // mode of its own.
  await pal.goto(`/console/${id}`);
  await expect(pal.getByRole("alert")).toHaveText("You can’t use this server’s console or logs.");
  await expect(pal.locator(".console-header__status")).toHaveCount(0);
  await pal.goto("/users");
  await expect(pal).toHaveURL(/\/$/);
  await expect(pal.getByRole("link", { name: "Users" })).toHaveCount(0);
  expect((await pal.request.get("/servers/00000000-0000-4000-8000-000000000000")).status()).toBe(404);
});

test("changing someone's access and stopping sharing from the server's page", async ({ session }) => {
  const admin = await session({ storageState: process.env.LUDOCK_E2E_ADMIN_STATE });
  const pal = await session();
  await signIn(pal, "pal", "pal chose this password");
  await pal.getByRole("link", { name: "Survival", exact: true }).click();
  const survivalURL = pal.url();

  // Can run it: start, stop, restart, the console, and logs.
  let sharing = await openSharing(admin, "Survival");
  let row = shareRow(sharing, "pal");
  await chooseAccess(row, "Can run it");
  await row.getByRole("button", { name: "Save" }).click();
  await expect(sharing.locator(".alert--success")).toHaveText("Changed pal’s access to “Can run it”.");
  await expect(pal.locator(".section-tabs").getByRole("link")).toHaveText(["Overview", "Activity"]);
  await expect(pal.locator(".detail-actions").getByRole("button", { name: "Stop" })).toBeVisible();
  await expect(pal.locator(".detail-actions").getByRole("link", { name: "Console" })).toBeVisible();
  await expect(pal.locator(".detail-actions").getByRole("link", { name: "Files" })).toHaveCount(0);
  await expect(pal.getByLabel("Monitor this server")).toHaveCount(0);
  await expect(pal.getByText("Ask an administrator")).toHaveCount(0);

  // Full access adds files, backups, and schedules, never sharing.
  sharing = await openSharing(admin, "Survival");
  row = shareRow(sharing, "pal");
  await chooseAccess(row, "Full access");
  await row.getByRole("button", { name: "Save" }).click();
  await expect(sharing.locator(".alert--success")).toHaveText("Changed pal’s access to “Full access”.");
  await expect(pal.locator(".section-tabs").getByRole("link")).toHaveText(["Overview", "Activity", "Backups", "Schedules"]);
  await expect(pal.locator(".detail-actions").getByRole("link", { name: "Files" })).toBeVisible();

  // The users page lists what each person can use.
  await admin.goto("/users");
  const user = admin.locator(".user-row", { has: admin.getByText("pal", { exact: true }) });
  await expect(user.getByRole("list", { name: "Servers shared with pal" })).toHaveText("Survival Full access");

  // Stopping takes effect immediately, even for a page already open.
  const older = await session({ storageState: process.env.LUDOCK_E2E_ADMIN_STATE });
  const previous = await openSharing(older, "Survival");
  sharing = await openSharing(admin, "Survival");
  await shareRow(sharing, "pal").getByRole("button", { name: "Stop sharing" }).click();
  await admin.getByRole("dialog", { name: "Stop sharing Survival with pal?" }).getByRole("button", { name: "Stop sharing" }).click();
  await expect(sharing.locator(".alert--success")).toHaveText("Stopped sharing with pal.");
  await expect(shareRow(sharing, "pal")).toHaveCount(0);
  await expect(sharing.locator("form.share-form").getByLabel("Person").locator("option", { hasText: "pal" })).toHaveCount(1);
  await expect(pal.getByRole("heading", { name: "Sharing ended" })).toBeVisible();
  await expect(pal.getByText("Your access to this server ended")).toBeVisible();
  // Saving an older form cannot restore access.
  await shareRow(previous, "pal").getByRole("button", { name: "Save" }).click();
  await expect(previous.locator(".alert--error")).toContainText("access changed");
  await expect(shareRow(previous, "pal")).toHaveCount(0);
  await pal.goto("/");
  await expect(pal.getByText("No servers shared with you yet")).toBeVisible();
  await pal.goto(survivalURL);
  await expect(pal.getByText("Your access to this server ended")).toBeVisible();
  await admin.goto("/users");
  await expect(user).toContainText("Nothing shared yet");

  // Disabling the account signs them out.
  await user.getByRole("button", { name: "Disable" }).click();
  await expect(user).toContainText("Disabled");
  await pal.goto("/");
  await expect(pal).toHaveURL(/\/login/);
  await user.getByRole("button", { name: "Delete" }).click();
  await admin.getByRole("dialog", { name: "Delete pal?" }).getByRole("button", { name: "Delete user" }).click();
  await expect(admin.locator("#users .alert--success")).toHaveText("Deleted pal.");
});

test("a friend can read logs on one server and only start another", async ({ session, ownServer }) => {
  // A retry runs on the same install, so the account is new each time.
  const name = "picky-" + randomBytes(3).toString("hex");
  const admin = await session({ storageState: process.env.LUDOCK_E2E_ADMIN_STATE });
  await createUser(admin, name, "picky password one");
  await shareServer(admin, "Survival", name, ["Read logs"]);
  const row = shareRow(admin.locator("#sharing"), name);
  await expect(row.getByLabel(`Access for ${name}`)).toHaveValue("custom");
  await expect(row.getByLabel("See the server")).toBeChecked();
  await expect(row.getByLabel("Read logs")).toBeChecked();
  await expect(row.getByLabel("Start", { exact: true })).not.toBeChecked();

  const picky = await session();
  await signIn(picky, name, "picky password one");
  await picky.getByRole("link", { name: "Survival", exact: true }).click();
  await expect(picky.locator(".detail-actions").getByRole("link", { name: "Logs" })).toBeVisible();
  await expect(picky.locator(".detail-actions").getByRole("button")).toHaveCount(0);

  await dockerAction(ownServer.container, "stop");
  await picky.goto("/");
  await shareServer(admin, ownServer.name, name, "Can start it");
  const world = serverRow(picky, ownServer.name);
  await world.getByRole("button", { name: "Start", exact: true }).click();
  await expect(world).toContainText("Running");
  await world.getByRole("link", { name: ownServer.name, exact: true }).click();
  await expect(picky.getByRole("heading", { level: 1 })).toHaveText(ownServer.name);
  await expect(picky.locator(".detail-actions")).toHaveCount(0);
  await admin.goto("/users");
  const shares = admin.getByRole("list", { name: `Servers shared with ${name}` });
  await expect(shares).toContainText("Survival Custom");
  await expect(shares).toContainText(`${ownServer.name} Can start it`);
});

test("making someone an administrator and back starts them with nothing shared", async ({ session }) => {
  // A retry runs on the same install, so the account is new each time.
  const name = "deputy-" + randomBytes(3).toString("hex");
  const admin = await session({ storageState: process.env.LUDOCK_E2E_ADMIN_STATE });
  await createUser(admin, name, "deputy password one");
  await shareServer(admin, "valheim", name, "Full access");
  await admin.goto("/users");
  const user = admin.locator(".user-row", { has: admin.getByText(name, { exact: true }) });
  await user.getByRole("button", { name: "Make administrator" }).click();
  await admin.getByRole("dialog", { name: `Make ${name} an administrator?` }).getByRole("button", { name: "Make administrator" }).click();
  await expect(user).toContainText("Administrator · every server and setting");

  const deputy = await session();
  await signIn(deputy, name, "deputy password one");
  await expect(deputy.getByRole("link", { name: "Users" })).toBeVisible();
  await expect(serverRow(deputy, "Survival")).toBeVisible();

  await user.getByRole("button", { name: "Make member" }).click();
  await admin.getByRole("dialog", { name: `Make ${name} a member?` }).getByRole("button", { name: "Make member" }).click();
  await expect(user).toContainText("Nothing shared yet");
  await deputy.goto("/");
  await expect(deputy.getByText("No servers shared with you yet")).toBeVisible();
});
