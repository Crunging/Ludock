import { test, expect, signIn, createUser, serverRow, openServer, shareServer, dockerAction, fake } from "./fixtures.mjs";
import { freshStack } from "../setup.mjs";

// The fake daemon runs "satisfactory" on an image Ludock doesn't recognize,
// "valheim-old" labeled ludock.enable: "false", and "portainer" and
// "factorio" with the Docker socket, beside the four servers it finds by
// itself.

async function openAddServers(page) {
  await page.getByText("Missing a server?").click();
  const panel = page.locator("#add-servers");
  await expect(panel.getByRole("heading", { name: "Add a server" })).toBeVisible();
  return panel;
}

function candidate(panel, name) {
  return panel.locator(".add-servers__item", { has: panel.page().locator(".add-servers__name").getByText(name, { exact: true }) });
}

// The journeys below build on the first one's satisfactory and the fourth's
// friend1, but each sets them up itself when it runs alone.

/** Adds satisfactory and starts it, unless an earlier journey did. */
async function runningSatisfactory(page) {
  await page.goto("/");
  if (!(await serverRow(page, "satisfactory").count())) {
    const panel = await openAddServers(page);
    await candidate(panel, "satisfactory").getByRole("button", { name: "Add satisfactory" }).click();
    await expect(panel.getByRole("status")).toContainText("Added satisfactory.");
  }
  const row = serverRow(page, "satisfactory");
  const start = row.getByRole("button", { name: "Start" });
  if (await start.count()) await start.click();
  await expect(row).toContainText("Running");
}

/** Creates friend1 with satisfactory shared, unless an earlier journey did. */
async function friendWithSatisfactory(page) {
  await runningSatisfactory(page);
  await page.goto("/users");
  if (await page.locator(".user-row", { hasText: "friend1" }).count()) return;
  await createUser(page, "friend1", "friend password one");
  await shareServer(page, "satisfactory", "friend1", "Can see it");
}

test("adding a server Ludock doesn't recognize, from the server list", async ({ session }) => {
  const page = await session({ storageState: process.env.LUDOCK_E2E_ADMIN_STATE });
  await page.goto("/");
  await expect(page.locator(".server-row")).toHaveCount(4);
  // The owner can change the container in Docker while the dashboard is open.
  await dockerAction("satisfactory", "start");
  const panel = await openAddServers(page);
  const satisfactory = candidate(panel, "satisfactory");
  await expect(satisfactory).toContainText("ich777/steamcmd:satisfactory");
  await expect(satisfactory).toContainText("Running");
  await dockerAction("satisfactory", "stop");
  const heading = panel.getByRole("heading", { name: "Add a server" });
  await panel.getByRole("button", { name: "Refresh containers" }).press("Enter");
  await expect(satisfactory).toContainText("Stopped · Ports 7777/udp");
  await expect(heading).toBeFocused();
  // The game is suggested from the image's tag.
  await expect(satisfactory.getByLabel("Game for satisfactory")).toHaveValue("satisfactory");
  // Opted out by its owner, in control of Docker, or Ludock itself.
  for (const name of ["valheim-old", "portainer", "ludock-dev"]) {
    await expect(candidate(panel, name)).toHaveCount(0);
  }
  // Why they aren't listed is one link away, not spelled out here.
  await expect(panel.getByRole("link", { name: "See why" })).toHaveAttribute("href", /REFERENCE\.md#which-containers-ludock-manages$/);

  await satisfactory.getByRole("button", { name: "Add satisfactory" }).press("Enter");
  await expect(panel.getByRole("status")).toContainText("Added satisfactory.");
  await expect(heading).toBeFocused();
  await expect(candidate(panel, "satisfactory")).toHaveCount(0);
  await expect(page.locator(".server-row")).toHaveCount(5);
  const row = serverRow(page, "satisfactory");
  await expect(row).toContainText("Satisfactory");
  await expect(row).toContainText("7777");

  // It works as a server straight away.
  await row.getByRole("button", { name: "Start" }).click();
  await expect(row).toContainText("Running");
  await panel.getByRole("link", { name: "Open it" }).click();
  await expect(page.getByRole("heading", { level: 1, name: "satisfactory" })).toBeVisible();
  await expect(page.locator(".detail-header__game")).toHaveText("Satisfactory");
  await expect(page.getByRole("button", { name: "Remove from Ludock" })).toBeVisible();
});

test("a game that can control the host isn't added, and says how to add it", async ({ session }) => {
  const page = await session({ storageState: process.env.LUDOCK_E2E_ADMIN_STATE });
  await page.goto("/");
  const panel = await openAddServers(page);
  // Factorio's image is recognized, but it mounts the Docker socket.
  await expect(serverRow(page, "factorio")).toHaveCount(0);
  await expect(candidate(panel.getByRole("list", { name: "Containers you can add" }), "factorio")).toHaveCount(0);
  const skipped = panel.locator("#add-servers-host");
  await expect(skipped.getByRole("heading", { name: "Not added because they can control the host" })).toBeVisible();
  await expect(skipped).toContainText("Whoever uses its console or files could take over this whole machine");
  await expect(skipped).toContainText('add the label ludock.enable: "true" where it is defined');
  const factorio = candidate(skipped, "factorio");
  await expect(factorio).toContainText("factoriotools/factorio:stable");
  await expect(factorio).toContainText("Can control the host");
  await expect(factorio.getByRole("button")).toHaveCount(0);
  // A tool that controls Docker isn't a game and isn't explained.
  await expect(candidate(skipped, "portainer")).toHaveCount(0);
});

test("a container its owner labeled ludock.enable: \"false\" can't be added", async ({ session }) => {
  const page = await session({ storageState: process.env.LUDOCK_E2E_ADMIN_STATE });
  await page.goto("/");
  const panel = await openAddServers(page);
  await expect(candidate(panel, "valheim-old")).toHaveCount(0);
  const servers = await page.locator(".server-row").count();
  // Not even by a request the page never sends.
  const csrf = await page.locator('meta[name="csrf-token"]').getAttribute("content");
  const response = await page.request.post("/servers/add", { form: { _csrf: csrf, container: "valheim-old" },
    headers: { "HX-Request": "true" } });
  expect(await response.text()).toContain("This container can’t be added.");
  await page.reload();
  await expect(page.locator(".server-row")).toHaveCount(servers);
  await expect(serverRow(page, "valheim-old")).toHaveCount(0);
});

test("a non-administrator sees no containers and can't add or remove servers", async ({ session }) => {
  const admin = await session({ storageState: process.env.LUDOCK_E2E_ADMIN_STATE });
  await runningSatisfactory(admin);
  await createUser(admin, "friend1", "friend password one");
  const friend = await session();
  await signIn(friend, "friend1", "friend password one");
  await expect(friend.getByText("No servers shared with you yet")).toBeVisible();
  await expect(friend.getByText("Missing a server?")).toHaveCount(0);
  const csrf = await friend.locator('meta[name="csrf-token"]').getAttribute("content");
  const list = await friend.request.get("/fragments/unmanaged", { headers: { "HX-Request": "true" } });
  expect(list.status()).toBe(403);
  expect(await list.text()).not.toContain("satisfactory");
  const add = await friend.request.post("/servers/add", { form: { _csrf: csrf, container: "portainer" },
    headers: { "HX-Request": "true" } });
  expect(add.status()).toBe(403);

  // Once shared, the added server shows up, without the administrator's controls.
  await shareServer(admin, "satisfactory", "friend1", "Can see it");
  await openServer(friend, "satisfactory");
  await expect(friend.getByRole("heading", { name: "Remove from Ludock" })).toHaveCount(0);
  const remove = await friend.request.post(friend.url() + "/remove", { form: { _csrf: csrf }, headers: { "HX-Request": "true" } });
  expect(remove.status()).toBe(403);
});

test("removing servers and adding them back keeps their sharing", async ({ session }) => {
  const page = await session({ storageState: process.env.LUDOCK_E2E_ADMIN_STATE });
  await friendWithSatisfactory(page);
  const friend = await session();
  await signIn(friend, "friend1", "friend password one");
  await expect(serverRow(friend, "satisfactory")).toBeVisible();

  await openServer(page, "satisfactory");
  const logs = await page.locator(".detail-actions").getByRole("link", { name: "Logs" }).getAttribute("href");
  await page.getByRole("button", { name: "Remove from Ludock" }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toContainText("Remove satisfactory from Ludock?");
  await dialog.getByRole("button", { name: "Remove server" }).click();
  await expect(page).toHaveURL(/\/$/);
  await expect(page.locator(".server-row")).toHaveCount(4);
  await expect(friend.getByText("No servers shared with you yet")).toBeVisible();
  const saved = await session({ storageState: process.env.LUDOCK_E2E_ADMIN_STATE });
  await saved.goto(logs);
  await expect(saved.locator(".server-state")).toHaveText("Removed from Ludock");
  await expect(saved.getByRole("alert")).toContainText("This server was removed from Ludock.");
  // The friend's share waits for the server, out of sight meanwhile.
  await page.goto("/users");
  await expect(page.locator(".user-row", { hasText: "friend1" })).toContainText("Nothing shared yet");

  // The container is untouched and offered again; adding it brings back its
  // sharing.
  await page.goto("/");
  const panel = await openAddServers(page);
  const satisfactory = candidate(panel, "satisfactory");
  await expect(satisfactory).toContainText("Running");
  const add = satisfactory.getByRole("button", { name: "Add satisfactory" });
  await expect(add).toHaveAccessibleDescription("Adding it back keeps sharing with 1 person.");
  await add.click();
  await expect(panel.getByRole("status")).toContainText("Added satisfactory.");
  await expect(serverRow(friend, "satisfactory")).toBeVisible();

  await saved.getByRole("link", { name: "Reload", exact: true }).click();
  await expect(saved.getByRole("link", { name: "Logs", exact: true })).toHaveAttribute("aria-current", "page");
  await saved.close();

  // A server Ludock found by itself can be removed too, and its game is
  // suggested when it is offered again.
  await openServer(page, "enshrouded");
  await page.getByRole("button", { name: "Remove from Ludock" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Remove server" }).click();
  await expect(page).toHaveURL(/\/$/);
  await expect(serverRow(page, "enshrouded")).toHaveCount(0);

  // A server lost after an image change comes before one deliberately removed.
  await openServer(page, "valheim");
  const name = "Weekend-" + "a".repeat(60);
  const viewport = page.viewportSize();
  try {
    await fake("/fake/recreate", { container: "valheim", label: "ludock.name=" + name });
    await expect(page.getByRole("heading", { level: 1, name })).toBeVisible();
    await fake("/fake/recreate", { container: "valheim", image: "example.local/custom:latest" });
    await expect(page.locator("#detail-live")).toContainText("Ludock doesn’t recognize its image");
    await page.getByRole("link", { name: "Review containers" }).click();
    await expect(page.locator(".needs-attention")).toContainText("Image not recognized");
    const first = panel.locator(".add-servers__item").first();
    await expect(first.getByRole("button", { name: "Add valheim" })).toHaveAccessibleDescription(`Possible match for “${name}”.`);
    await page.setViewportSize({ width: 375, height: 812 });
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
  } finally {
    await fake("/fake/recreate", { container: "valheim", image: "lloesche/valheim-server", label: "ludock.name" });
    await page.setViewportSize(viewport);
  }

  const enshrouded = candidate(panel, "enshrouded");
  await expect(enshrouded.getByLabel("Game for enshrouded")).toHaveValue("enshrouded");
  await enshrouded.getByRole("button", { name: "Add enshrouded" }).click();
  await expect(serverRow(page, "enshrouded")).toContainText("Enshrouded");

  // Leave the fleet as other journeys expect it.
  await openServer(page, "satisfactory");
  await page.getByRole("button", { name: "Remove from Ludock" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Remove server" }).click();
  await expect(page.locator(".server-row")).toHaveCount(4);
  await dockerAction("satisfactory", "stop");
  await page.goto("/users");
  await page.locator(".user-row", { hasText: "friend1" }).getByRole("button", { name: "Delete" }).click();
  await page.getByRole("dialog", { name: "Delete friend1?" }).getByRole("button", { name: "Delete user" }).click();
  await expect(page.locator("#users .alert--success")).toHaveText("Deleted friend1.");
});

test.describe("a game its owner labeled in although it can control the host", () => {
  // Labeling factorio in adds a server, so this runs on an install of its own.
  let stack;
  test.beforeAll(async ({}, info) => {
    stack = await freshStack(info.parallelIndex);
  });
  test.afterAll(async () => {
    await stack?.stop();
  });

  test("is managed, and its Sharing tab warns what sharing hands over", async ({ session }) => {
    const page = await session({ baseURL: stack.env.LUDOCK_E2E_URL, storageState: stack.env.LUDOCK_E2E_ADMIN_STATE });
    await fake("/fake/recreate", { container: "factorio", label: "ludock.enable=true" }, stack.env.LUDOCK_E2E_DIR);
    await page.goto("/");
    await expect(serverRow(page, "factorio")).toContainText("Factorio");
    await openServer(page, "factorio");
    await page.locator(".section-tabs").getByRole("link", { name: "Sharing" }).click();
    const warning = page.locator("#sharing-host-warning");
    await expect(warning).toContainText("This container can control the host");
    await expect(warning).toContainText("Share it only as Can see it, or with people you would trust with the host.");
    await expect(page.locator("#share-form select[name=level]")).toHaveValue("see");
    // An ordinary server carries no warning.
    await openServer(page, "Survival");
    await page.locator(".section-tabs").getByRole("link", { name: "Sharing" }).click();
    await expect(page.locator("#sharing")).toBeVisible();
    await expect(page.locator("#sharing-host-warning")).toHaveCount(0);
    await expect(page.locator("#share-form select[name=level]")).toHaveValue("run");
  });
});
