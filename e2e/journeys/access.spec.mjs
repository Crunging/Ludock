import { test, expect, serverRow, openServer, refreshOverview } from "./fixtures.mjs";

test("sharing a server with someone new by invite link, and what they can see", { tag: "@smoke" }, async ({ session }) => {
  const admin = await session({ storageState: process.env.LUDOCK_E2E_ADMIN_STATE });
  await openServer(admin, "Survival");
  await admin.locator(".section-tabs").getByRole("link", { name: "Sharing" }).click();
  const sharing = admin.locator("#sharing");
  const form = sharing.locator("form.share-form");
  // The person list appears once other members exist.
  if (await form.getByLabel("Person").count()) await form.getByLabel("Person").selectOption("new");
  await form.getByLabel("Their username").fill("pal");
  await expect(form.getByLabel("Access")).toHaveValue("start");
  await form.getByLabel("Access").selectOption({ label: "Can see it" });
  await expect(form.getByText("Whether it’s running, who is online, and the address to join.")).toBeVisible();
  await form.getByRole("button", { name: "Share" }).click();
  await expect(sharing.locator(".alert--success")).toHaveText("Shared with pal. Send them this link to choose a password and sign in.");
  const result = sharing.getByRole("region", { name: "Invite link for pal" });
  const link = await result.getByRole("textbox").inputValue();
  await expect(result.getByRole("button", { name: "Copy link" })).toBeVisible();
  await expect(sharing.getByLabel("Access for pal")).toHaveValue("see");

  await admin.locator(".section-tabs").getByRole("link", { name: "Overview" }).click();
  await admin.getByText("Add a note for players", { exact: true }).click();
  const note = 'Join world "<script>"\nBring a pickaxe.';
  const editor = admin.getByRole("textbox", { name: "Note for players" });
  await editor.fill(note);
  await refreshOverview(admin);
  await expect(editor).toHaveValue(note);
  await admin.getByRole("button", { name: "Save note" }).click();
  await expect(admin.getByText("Edit note for players", { exact: true })).toBeVisible();

  // The friend chooses a password and finds only that server.
  const pal = await session();
  await pal.goto(link);
  await expect(pal).toHaveURL(/\/link$/);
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
  await address.fill("play.example.com:30000");
  await saveAddress.click();
  await expect(copy).toHaveAttribute("data-copy", "play.example.com:30000");
  await pal.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  await copy.click();
  expect(await pal.evaluate(() => navigator.clipboard.readText())).toBe("play.example.com:30000");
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
});
