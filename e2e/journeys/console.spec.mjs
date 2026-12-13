import { test, expect, asAdmin, serverRow, fake, dockerAction, restoreServer } from "./fixtures.mjs";

asAdmin();
test.describe.configure({ mode: "parallel" });

test("sending game commands, reading logs, and using the shell", async ({ page }) => {
  await page.goto("/");
  await serverRow(page, "Survival").getByRole("link", { name: "Console" }).click();
  const status = page.locator("[data-console-status]");
  const output = page.locator(".xterm-rows");
  await expect(status).toHaveText("Connected");
  await expect(status.locator(".marker")).toHaveClass(/marker--ok/);
  await expect(output).toContainText("Connected to the game console");

  const command = page.getByLabel("Game command");
  const draft = "say " + "a".repeat(1021);
  await command.focus();
  await page.keyboard.insertText(draft);
  await expect(command).toHaveValue(draft);
  await expect(page.getByRole("button", { name: "Send" })).toBeDisabled();
  await expect(page.getByRole("alert")).toContainText("1024 characters");

  await page.context().grantPermissions(["clipboard-write"]);
  await page.evaluate(() => navigator.clipboard.writeText("list\nsay hello"));
  await command.fill("say waiting");
  await command.press("ControlOrMeta+v");
  await expect(page.getByRole("alert")).toContainText("one command at a time");
  await command.press("Enter");
  await expect(command).toHaveValue("say waiting");

  await command.fill("list");
  await page.getByRole("button", { name: "Send" }).click();
  await expect(output).toContainText("There are 0 of a max of 10 players online:");
  await expect(page.locator("[data-console-feedback]")).toHaveText("Command sent. Check the output for its result.");
  await command.press("ArrowUp");
  await expect(command).toHaveValue("list");
  // A reply without a trailing newline still ends its line, so the next
  // command starts on its own.
  await page.getByRole("button", { name: "Send" }).click();
  await expect(output.locator(":scope > div").filter({ hasText: /^> list\s*$/ })).toHaveCount(2);
  // An address a player wrote, made to look like a trusted one, isn't a link.
  const address = "https://xn--mnecraft-k4a.net/claim";
  await command.fill(`say Free diamonds at ${address} today`);
  await page.getByRole("button", { name: "Send" }).click();
  await expect(output).toContainText("Command completed with no response");
  const said = output.locator(":scope > div", { hasText: "[Rcon] Free diamonds" }).locator("span").filter({ hasText: address });
  const box = await said.boundingBox();
  const text = await said.innerText();
  await page.mouse.move(box.x + (text.indexOf(address) + 12) * (box.width / text.length), box.y + box.height / 2);
  await page.waitForTimeout(300);
  await expect(page.locator(".xterm-screen")).not.toHaveClass(/xterm-cursor-pointer/);

  await page.getByRole("navigation", { name: "Console mode" }).getByRole("link", { name: "Logs", exact: true }).click();
  await expect(status).toHaveText("Connected");
  await expect(output).toContainText("Following the server’s logs");
  await expect(output).toContainText("Starting minecraft server version 1.21");
  // Credentials in the container's environment never reach the browser,
  // whatever the variable is called.
  await expect(output).toContainText("Stats plugin using [redacted] for postgres://stats:[redacted]@db/stats");
  await expect(output).not.toContainText("dev-db-secret");
  await expect(output).not.toContainText("dev-url-secret");
  await page.getByRole("button", { name: "Pause" }).click();
  await expect(page.getByText("Live display is paused.")).toBeVisible();

  await page.getByRole("navigation", { name: "Console mode" }).getByRole("link", { name: "Shell", exact: true }).click();
  await expect(output).toContainText("Administrator shell.");
  await page.getByLabel("Shell command").fill("echo hello");
  await page.getByRole("button", { name: "Send" }).click();
  await expect(output).toContainText("> echo hello");
  // A command that exits with a status of its own, as grep does when it
  // finds nothing, ran fine.
  await page.getByLabel("Shell command").fill("exit 3");
  await page.getByRole("button", { name: "Send" }).click();
  await expect(output).toContainText("[system] Exited with code 3.");
  await expect(output).not.toContainText("[error]");
});

test("the console connects on reload after a server starts elsewhere", async ({ page }) => {
  await page.goto("/");
  await serverRow(page, "valheim").getByRole("link", { name: "Logs" }).click();
  await page.getByRole("navigation", { name: "Console mode" }).getByRole("link", { name: "Shell", exact: true }).click();
  await expect(page.locator(".console-warning")).toContainText("Commands need a running server.");
  await expect(page.getByRole("button", { name: "Send" })).toBeDisabled();
  const status = page.locator("[data-console-status]");
  await expect(status).toHaveText("Server not running");

  await dockerAction("valheim", "start");
  try {
    await page.getByRole("link", { name: "Reload", exact: true }).click();
    await expect(status).toHaveText("Connected");
  } finally {
    await restoreServer(page, "valheim");
  }
});

test("a command sent just before leaving the page still runs", async ({ page }) => {
  const open = async () => {
    await page.goto("/");
    await serverRow(page, "Survival").getByRole("link", { name: "Console" }).click();
    await expect(page.locator("[data-console-status]")).toHaveText("Connected");
  };
  const send = async (command) => {
    await page.getByLabel("Game command").fill(command);
    await page.getByRole("button", { name: "Send" }).click();
    await expect(page.locator("[data-console-feedback]")).toHaveText("Command sent. Check the output for its result.");
  };
  await open();
  await send("fake-join Pat");
  await page.goto("/");

  await open();
  await send("list");
  await expect(page.locator(".xterm-rows")).toContainText("There are 1 of a max of 10 players online: Pat");
  await send("fake-leave Pat");
  await expect(page.locator(".xterm-rows")).toContainText("Pat left the game");
});

test("a command sent after the server stopped says why it can't run", async ({ page }) => {
  await page.goto("/");
  await serverRow(page, "Survival").getByRole("link", { name: "Console" }).click();
  await expect(page.locator("[data-console-status]")).toHaveText("Connected");

  const list = await page.context().newPage();
  await list.goto("/");
  const survival = serverRow(list, "Survival");
  await survival.getByRole("button", { name: "Stop" }).click();
  await list.getByRole("dialog").getByRole("button", { name: "Stop server" }).click();
  await expect(survival).toContainText("Stopped", { timeout: 30_000 });
  await expect(page.locator(".server-state")).toHaveText("Stopped");

  await page.getByLabel("Game command").fill("list");
  await page.getByRole("button", { name: "Send" }).click();
  await expect(page.locator(".xterm-rows")).toContainText("[error] The game server must be running to accept console commands");

  await survival.getByRole("button", { name: "Start" }).click();
  await expect(survival).toContainText("Running", { timeout: 30_000 });
  await expect(page.locator(".server-state")).toHaveText("Running");
});

// Ludock, or Docker under it, can take a minute to restart: the console keeps
// reconnecting by itself that long.
test("the console reconnects by itself after Docker or Ludock was away", async ({ page }) => {
  await page.clock.install();
  await page.clock.resume();
  let away = false;
  const sockets = [];
  await page.routeWebSocket(/\/console\//, (ws) => {
    if (away) return ws.close();
    sockets.push(ws);
    ws.connectToServer();
  });
  await page.goto("/");
  await serverRow(page, "Survival").getByRole("link", { name: "Console" }).click();
  const status = page.locator("[data-console-status]");
  await expect(status).toHaveText("Connected");

  // Docker restarting under Ludock isn't a lost permission.
  await fake("/fake/outage", { seconds: 4 });
  await expect(page.getByText("Connection lost. Reconnecting…")).toBeVisible();
  await expect(status).toHaveText("Connected", { timeout: 30_000 });

  away = true;
  sockets.forEach((ws) => ws.close());
  // A second at a time, so each refused attempt ends before the next is due.
  for (let second = 0; second < 60; second++) {
    await page.clock.fastForward(1000);
    await page.waitForTimeout(20);
  }
  await expect(page.getByText("Connection lost. Reconnecting…")).toBeVisible();
  away = false;
  await page.clock.fastForward("00:15");
  await expect(status).toHaveText("Connected");
});
