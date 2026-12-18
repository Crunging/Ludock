import { test, expect, asAdmin, serverRow, openServer, dockerAction, fake } from "./fixtures.mjs";
import { freshStack } from "../setup.mjs";

asAdmin();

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

test("adding a server Ludock doesn't recognize, from the server list", async ({ page }) => {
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

  await panel.getByRole("link", { name: "Open it" }).click();
  await expect(page.locator(".detail-header__game")).toHaveText("Satisfactory");
  await page.getByRole("button", { name: "Remove from Ludock" }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toContainText("Remove satisfactory from Ludock?");
  await dialog.getByRole("button", { name: "Remove server" }).click();
  await expect(page).toHaveURL(/\/$/);
  await expect(page.locator(".server-row")).toHaveCount(4);
});

test("a changed game comes first and re-adding a removed one restores its links", async ({ page }) => {
  await openServer(page, "enshrouded");
  const logs = await page.locator(".detail-actions").getByRole("link", { name: "Logs" }).getAttribute("href");
  await page.getByRole("button", { name: "Remove from Ludock" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Remove server" }).click();
  await expect(page).toHaveURL(/\/$/);
  const saved = await page.context().newPage();
  await saved.goto(logs);
  await expect(saved.locator(".server-state")).toHaveText("Removed from Ludock");
  await expect(saved.getByRole("alert")).toContainText("This server was removed from Ludock.");

  const panel = page.locator("#add-servers");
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

  await saved.getByRole("link", { name: "Reload", exact: true }).click();
  await expect(saved.getByRole("link", { name: "Logs", exact: true })).toHaveAttribute("aria-current", "page");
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
    await fake("/fake/recreate", { container: "factorio", label: "ludock.enable=true" }, stack.env.LUDOCK_E2E_SOCKET);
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
