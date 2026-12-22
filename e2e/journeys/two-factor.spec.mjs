import { createHmac } from "node:crypto";
import { test, expect, signIn, createMember } from "./fixtures.mjs";

/** The authenticator code for a base32 secret, steps of 30 seconds from now. */
function totp(secret, stepsAhead = 0) {
  const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";
  let bits = "";
  for (const char of secret.replace(/\s/g, "")) bits += alphabet.indexOf(char).toString(2).padStart(5, "0");
  const key = Buffer.from(bits.match(/.{8}/g).map((byte) => parseInt(byte, 2)));
  const counter = Buffer.alloc(8);
  counter.writeBigUInt64BE(BigInt(Math.floor(Date.now() / 30_000) + stepsAhead));
  const sum = createHmac("sha1", key).update(counter).digest();
  const offset = sum[sum.length - 1] & 0x0f;
  return String((sum.readUInt32BE(offset) & 0x7fffffff) % 1_000_000).padStart(6, "0");
}

async function enterCode(page, code) {
  await expect(page.getByRole("heading", { name: "Enter your code" })).toBeVisible();
  await page.getByLabel("Authentication code").fill(code);
  await page.getByRole("button", { name: "Continue" }).click();
}

test("two-factor sign-in asks for a code from an authenticator app or a recovery code", async ({ session }) => {
  await createMember("carol", "carol long password");
  const laptop = await session();
  const phone = await session();
  await signIn(laptop, "carol", "carol long password");
  await signIn(phone, "carol", "carol long password");
  await phone.goto("/activity");

  // A wrong code doesn't turn it on, and the same setup key stays on screen.
  await laptop.goto("/account");
  await laptop.getByRole("button", { name: "Set up two-factor sign-in" }).click();
  const secret = (await laptop.locator(".two-factor__key").textContent()).replace(/\s/g, "");
  await expect(laptop.getByRole("img", { name: "QR code for your authenticator app" })).toBeVisible();
  const section = laptop.locator("#two-factor");
  await section.getByLabel("Current password").fill("carol long password");
  await section.getByLabel("Code from the app").fill(totp(secret, 5));
  await section.getByRole("button", { name: "Turn on two-factor sign-in" }).click();
  await expect(laptop.locator("#account-status")).toContainText("That code didn't work.");
  expect((await laptop.locator(".two-factor__key").textContent()).replace(/\s/g, "")).toBe(secret);
  await section.getByLabel("Current password").fill("carol long password");
  await section.getByLabel("Code from the app").fill(totp(secret));
  await section.getByRole("button", { name: "Turn on two-factor sign-in" }).click();
  await expect(laptop.locator("#account-status")).toHaveText("Two-factor sign-in is on. Other sessions have been signed out.");
  const codes = await laptop.getByRole("list", { name: "Recovery codes" }).getByRole("listitem").allTextContents();
  expect(codes).toHaveLength(10);
  await expect(laptop.locator(".session-row")).toHaveCount(1);
  // Neither the setup key nor the recovery codes are shown again.
  await laptop.goto("/account");
  await expect(laptop.getByRole("list", { name: "Recovery codes" })).toHaveCount(0);
  await expect(laptop.locator(".two-factor__key")).toHaveCount(0);
  await expect(laptop.locator("#two-factor")).toContainText("10 recovery codes left.");

  // The phone was signed out, and says so; the password alone no longer signs in.
  await expect(phone).toHaveURL(/\/login\?next=%2Factivity$/);
  await expect(phone.getByRole("status")).toHaveText("Your session ended. Sign in again to carry on.");
  await signIn(phone, "carol", "carol long password");
  // The code that turned it on was used, so sign in with the next one.
  await enterCode(phone, totp(secret, 1));
  await expect(phone.getByRole("heading", { name: "Servers", exact: true })).toBeVisible();

  // A recovery code works in place of an authenticator code.
  const tablet = await session();
  await signIn(tablet, "carol", "carol long password");
  await enterCode(tablet, codes[0].toUpperCase());
  await expect(tablet.getByRole("heading", { name: "Servers", exact: true })).toBeVisible();
  await tablet.goto("/account");
  await expect(tablet.locator("#two-factor")).toContainText("9 recovery codes left.");
});
