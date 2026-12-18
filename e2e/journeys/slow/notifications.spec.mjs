import { createServer } from "node:http";
import { once } from "node:events";
import { test, expect, asAdmin, createMember, signIn, submitTo } from "../fixtures.mjs";

asAdmin();
test.describe.configure({ mode: "parallel" });

async function openDestination(page, name) {
  const card = page.locator(`#notification-${name}-card`);
  if (!(await card.evaluate((details) => details.open))) await card.locator(":scope > summary").click();
  return card;
}

async function save(card, label) {
  await card.getByRole("button", { name: `Save ${label}` }).click();
  await expect(card.locator("form .alert--success")).toHaveText(`${label} settings saved.`);
}

/** Opens Advanced, which holds Recent deliveries, unless it is open. */
async function openDeliveries(page) {
  const advanced = page.locator("#advanced-settings");
  if (!(await advanced.evaluate((details) => details.open))) await advanced.locator(":scope > summary").click();
}

async function turnOff(page, name, label) {
  const card = await openDestination(page, name);
  await card.locator("input[name=enabled]").uncheck();
  await save(card, label);
  await expect(card.locator(":scope > summary")).toContainText("Off");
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
});

test("choosing webhook alerts, following a failed delivery and retrying it", async ({ page, session }) => {
  const unavailable = "Delivery to the webhook failed because it is temporarily unavailable. Try again later.";
  let status = 503;
  let attempts = 0;
  const hook = createServer((request, response) => {
    request.resume();
    attempts++;
    response.writeHead(status).end();
  }).listen(0, "127.0.0.1");
  await once(hook, "listening");
  const url = "http://127.0.0.1:" + hook.address().port + "/hook";
  try {
    await page.goto("/settings");
    await expect(page.locator("#notification-deliveries")).toBeHidden();
    let webhook = await openDestination(page, "webhook");
    await webhook.getByLabel("Webhook URL").fill(url);
    await webhook.getByLabel("Authorization header (optional)").fill("Bearer e2e-secret-header");
    await webhook.getByLabel("Send alerts to the webhook").check();
    await save(webhook, "Webhook");
    // Removing the optional header keeps the URL.
    await webhook.getByLabel("Remove the saved Authorization header").check();
    await save(webhook, "Webhook");
    await expect(webhook.getByLabel("Remove the saved Authorization header")).toHaveCount(0);
    await expect(webhook.getByLabel("Replace webhook URL")).toBeVisible();

    // Alert types default to everything except image and player alerts, a choice is
    // saved, and choosing none is refused.
    const types = webhook.locator(".notification-alerts");
    await expect(types.locator("summary")).toHaveText("Alert types Everything except image and player alerts");
    await types.locator("summary").click();
    await webhook.getByLabel("Newer images available").check();
    await webhook.getByLabel("Server problems").uncheck();
    await save(webhook, "Webhook");
    await expect(types.locator("summary")).toHaveText("Alert types Failed backups and schedules, Restores and updates, Newer images available");
    if (!(await types.evaluate((details) => details.open))) await types.locator("summary").click();
    for (const label of ["Failed backups and schedules", "Restores and updates", "Newer images available"]) {
      await webhook.getByLabel(label).uncheck();
    }
    await webhook.getByRole("button", { name: "Save Webhook" }).click();
    await expect(webhook.locator(".alert--error")).toHaveText("Choose at least one alert type");
    for (const label of ["Server problems", "Failed backups and schedules", "Restores and updates"]) {
      await webhook.getByLabel(label).check();
    }
    await save(webhook, "Webhook");
    await expect(types.locator("summary")).toHaveText("Alert types Everything except image and player alerts");

    // The test's result shows beside its button, and the card turns failing.
    await webhook.getByRole("button", { name: "Send test notification" }).click();
    await expect(webhook.locator(".notification-test-result")).toHaveText(`The test didn’t arrive. ${unavailable}`, { timeout: 30_000 });
    await expect(webhook.locator(":scope > summary")).toContainText("Failing");
    // The card says alerts aren't getting through, and the test's result
    // alone says why.
    await expect(webhook.locator(".notification-destination__health")).toContainText("Alerts aren’t reaching Webhook. Last tried");
    await expect(webhook.locator(".notification-destination__health")).not.toContainText(unavailable);

    await page.goto("/");
    const attention = page.getByRole("region", { name: "Needs attention" });
    await expect(attention).toContainText("Alerts aren’t reaching Webhook");
    await expect(attention).toContainText(unavailable);
    expect(await page.content()).not.toContain(url);

    // Members never see notification settings, so they aren't told.
    await createMember("alerted-member", "alerted member password");
    // A fresh profile, not the administrator this file signs in as.
    const member = await session({ storageState: { cookies: [], origins: [] } });
    await signIn(member, "alerted-member", "alerted member password");
    await expect(member.getByRole("heading", { level: 1, name: "Servers" })).toBeVisible();
    const fragment = await member.request.get("/fragments/attention");
    expect(fragment.ok()).toBe(true);
    expect(await fragment.text()).not.toContain("Alerts aren");

    // The link opens the destination's card.
    await page.goto("/");
    await page.getByRole("link", { name: "Check Webhook: Notifications, Alerts aren’t reaching Webhook" }).click();
    webhook = page.locator("#notification-webhook-card");
    await expect(webhook).toHaveAttribute("open", "");
    await expect(webhook.locator(".notification-destination__health")).toContainText(`Alerts aren’t reaching Webhook. ${unavailable} Last tried`);

    // Recent deliveries reads each one back as sent.
    await openDeliveries(page);
    const row = page.locator(".notification-deliveries-table tbody tr", { hasText: "Ludock test notification: Webhook delivery is working." }).first();
    await expect(row).toContainText("Test notification · Queued");
    await expect(row).toContainText("Failed");
    await expect(row).toContainText(unavailable);

    // A retry that gets through puts it back to On and clears the alert.
    status = 204;
    await row.getByRole("button", { name: "Retry Webhook notification" }).click();
    await expect(page.locator("#notification-deliveries .alert--success")).toContainText("Notification queued for retry.");
    await expect(row).toContainText("Delivered", { timeout: 30_000 });
    expect(attempts).toBe(2);
    await expect(page.locator("#notification-webhook-card > summary")).toContainText("On");
    await expect(page.locator("#notification-webhook-card .notification-destination__health")).toBeEmpty();
    await page.goto("/");
    await expect(page.locator("#attention")).not.toContainText("Alerts aren’t reaching");

    await page.goto("/settings");
    await turnOff(page, "webhook", "Webhook");
  } finally {
    hook.close();
  }
});

test("saving Discord and Telegram settings without showing secrets again", async ({ page }) => {
  // Delivery stays off, so nothing is sent to the made-up webhook or bot.
  const webhook = "https://discord.com/api/webhooks/123/e2e-secret-token";
  await page.goto("/settings");
  const discord = await openDestination(page, "discord");
  await expect(discord.getByLabel("Send alerts to Discord")).toBeChecked();
  await discord.getByLabel("Send alerts to Discord").uncheck();
  await discord.getByLabel("Webhook URL").fill("https://example.com/not-discord");
  await discord.getByRole("button", { name: "Save Discord" }).click();
  await expect(discord.locator(".alert--error")).toHaveText("Use a Discord HTTPS webhook URL");
  await discord.getByLabel("Webhook URL").fill(webhook);
  await save(discord, "Discord");
  await expect(discord.getByLabel("Replace webhook URL")).toHaveValue("");
  await expect(discord.locator(":scope > summary")).toContainText("Off");
  expect(await page.content()).not.toContain("e2e-secret-token");

  const telegram = await openDestination(page, "telegram");
  await telegram.getByLabel("Bot token").fill("not-a-token");
  await telegram.getByLabel("Chat ID").fill("-100123");
  await telegram.getByLabel("Send alerts to Telegram").check();
  await telegram.getByRole("button", { name: "Save Telegram" }).click();
  await expect(telegram.locator(".alert--error")).toContainText("Enter the bot token from BotFather");
  // The visible field keeps what was entered; the token is not echoed.
  await expect(telegram.getByLabel("Chat ID")).toHaveValue("-100123");
  await expect(telegram.getByLabel("Bot token")).toHaveValue("");
  await telegram.getByLabel("Bot token").fill("123456:e2e-secret-bot-token-abcdefghijklmnop");
  await telegram.getByLabel("Send alerts to Telegram").uncheck();
  await save(telegram, "Telegram");

  await page.reload();
  await expect((await openDestination(page, "discord")).getByLabel("Replace webhook URL")).toHaveValue("");
  // Switching it off was a choice, and it sticks.
  await expect((await openDestination(page, "discord")).getByLabel("Send alerts to Discord")).not.toBeChecked();
  await expect(page.locator("#notification-discord-card > summary")).toContainText("Off");
  await expect((await openDestination(page, "telegram")).getByLabel("Chat ID")).toHaveValue("-100123");
  const content = await page.content();
  expect(content).not.toContain("e2e-secret-token");
  expect(content).not.toContain("e2e-secret-bot-token");
});
