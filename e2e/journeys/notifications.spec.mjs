import { test, expect, asAdmin, submitTo } from "./fixtures.mjs";

asAdmin();

async function openDestination(page, name) {
  const card = page.locator(`#notification-${name}-card`);
  if (!(await card.evaluate((details) => details.open))) await card.locator(":scope > summary").click();
  return card;
}

test("the delivery forms send the selected destination’s fields", { tag: "@smoke" }, async ({ page }) => {
  await page.goto("/settings");
  const submit = (key, card, name) => submitTo(page, "/settings/notifications/" + key, card.getByRole("button", { name: "Save " + name }));

  const ntfy = await openDestination(page, "ntfy");
  await expect(ntfy.getByRole("button", { name: "Send test notification" })).toBeDisabled();
  await ntfy.getByLabel("Server URL").fill("https://alerts.example.org");
  await ntfy.getByLabel("Topic").fill("e2e-secret-topic");
  await ntfy.getByLabel("Access token (optional)").fill("tk_e2esecret");
  // A destination set up for the first time is on once saved.
  await expect(ntfy.getByLabel("Send alerts to ntfy")).toBeChecked();
  expect(await submit("ntfy", ntfy, "ntfy")).toMatchObject({
    enabled: "true", url: "https://alerts.example.org", topic: "e2e-secret-topic", token: "tk_e2esecret",
  });

  const gotify = await openDestination(page, "gotify");
  await gotify.getByLabel("Server URL").fill("https://alerts.example.org/push/");
  await gotify.getByLabel("Application token").fill("Ae2esecret");
  await gotify.getByLabel("Send alerts to Gotify").check();
  expect(await submit("gotify", gotify, "Gotify")).toMatchObject({
    enabled: "true", url: "https://alerts.example.org/push/", token: "Ae2esecret",
  });

  const email = await openDestination(page, "email");
  await email.getByLabel("Mail server").fill("127.0.0.1");
  await email.getByLabel("Security").selectOption("none");
  await email.getByLabel("Port", { exact: true }).fill("2525");
  await email.getByLabel("From").fill("Ludock <ludock@example.com>");
  await email.getByLabel("To", { exact: true }).fill("admin@example.com, ops@example.com");
  await email.getByLabel("Send alerts by email").check();
  expect(await submit("email", email, "Email")).toMatchObject({
    enabled: "true", host: "127.0.0.1", security: "none", port: "2525", sender: "Ludock <ludock@example.com>",
    recipients: "admin@example.com, ops@example.com",
  });

  // A rejected submission should keep the chat ID but clear the secret.
  const telegram = await openDestination(page, "telegram");
  await telegram.getByLabel("Bot token").fill("not-a-token");
  await telegram.getByLabel("Chat ID").fill("-100123");
  await telegram.getByLabel("Send alerts to Telegram").check();
  await telegram.getByRole("button", { name: "Save Telegram" }).click();
  await expect(telegram.locator(".alert--error")).toContainText("Enter the bot token from BotFather");
  await expect(telegram.getByLabel("Chat ID")).toHaveValue("-100123");
  await expect(telegram.getByLabel("Bot token")).toHaveValue("");
});
