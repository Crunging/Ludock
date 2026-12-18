import axe from "axe-core";
import { test, expect, asAdmin, openServer } from "./fixtures.mjs";

asAdmin();
test.use({
  context: async ({ playwright, baseURL, storageState, launchOptions }, use) => {
    // Only full Chromium evaluates installability, and a private profile cannot install apps.
    const context = await playwright.chromium.launchPersistentContext("", {
      ...launchOptions, channel: process.env.GITHUB_ACTIONS ? "chrome" : "chromium", baseURL,
      viewport: { width: 360, height: 740 }, isMobile: true, hasTouch: true, reducedMotion: "reduce",
    });
    try {
      await context.setStorageState(storageState);
      await use(context);
    } finally {
      await context.close();
    }
  },
});

test("Ludock is installable and its main pages fit a phone and pass an accessibility check", async ({ page }) => {
  test.slow();
  await page.goto("/");
  const cdp = await page.context().newCDPSession(page);
  const { manifest, errors } = await cdp.send("Page.getAppManifest");
  expect(errors).toEqual([]);
  expect(manifest.name).toBe("Ludock");
  expect((await cdp.send("Page.getInstallabilityErrors")).installabilityErrors).toEqual([]);
  expect((await cdp.send("Page.getManifestIcons")).primaryIcon).toBeTruthy();
  const dimensions = await page.evaluate((icons) => Promise.all(icons.map(async ({ url }) => {
    const icon = new Image();
    icon.src = url;
    await icon.decode();
    return [icon.naturalWidth, icon.naturalHeight];
  })), manifest.icons);
  expect(dimensions).toEqual(expect.arrayContaining([[192, 192], [512, 512]]));

  const checklist = page.getByRole("region", { name: "Finish setting up" });
  await expect(checklist.locator("li").first()).toBeAttached();
  await expect(page.locator(".server-row").first()).toBeInViewport();

  const menu = page.getByRole("button", { name: "Account menu" });
  const signOut = page.getByRole("button", { name: "Sign out" });
  const settings = page.getByRole("link", { name: "Settings" });
  await expect(settings).toBeInViewport();
  await expect(signOut).toBeHidden();
  await menu.click();
  await expect(menu).toHaveAttribute("aria-expanded", "true");
  await expect(signOut).toBeInViewport();
  await page.keyboard.press("Escape");
  await expect(signOut).toBeHidden();
  await expect(menu).toBeFocused();

  // A server's name, state, address, last backup, and actions fit in a
  // short card, so several fit on one screen.
  for (const row of await page.locator(".server-row").all()) {
    expect((await row.boundingBox()).height).toBeLessThan(220);
  }

  await checklist.getByRole("button", { name: /left$/ }).click();
  await expect(checklist.locator("li").first()).toBeVisible();

  await openServer(page, "Survival");
  const id = page.url().match(/\/servers\/([^/?]+)/)[1];
  const pages = ["/", "/activity", "/users", "/settings", "/settings/system", "/account", `/files/${id}`, `/console/${id}`, "/no-such-page",
    ...["overview", "activity", "backups", "schedules", "sharing", "update"].map((tab) => `/servers/${id}?tab=${tab}`)];
  await page.context().addInitScript({ content: axe.source });
  const tabs = await Promise.all([page, page.context().newPage(), page.context().newPage()]);
  await Promise.all(tabs.map(async (tab) => {
    while (pages.length) await checkPage(tab, pages.shift());
  }));
});

async function checkPage(page, path) {
  await page.emulateMedia({ colorScheme: "light", reducedMotion: "reduce" });
  await page.goto(path);
  await expect(page.locator("h1").first()).toBeVisible();
  await page.locator("details:not([open]) > summary, [data-expands][aria-expanded=false]").evaluateAll((toggles) => toggles.forEach((toggle) => toggle.click()));
  const width = await page.evaluate(() => [document.documentElement.scrollWidth, document.documentElement.clientWidth]);
  expect(width[0], `${path} scrolls sideways`).toBeLessThanOrEqual(width[1]);
  await checkAccessibility(page, path + " in light");
  await page.emulateMedia({ colorScheme: "dark", reducedMotion: "reduce" });
  await checkAccessibility(page, path + " in dark");
}

async function checkAccessibility(page, label) {
  // Running axe in place saves a tab per scan but can miss cross-origin frames.
  expect(page.frames().length, label).toBe(1);
  const failures = await page.evaluate(async () => {
    const { violations } = await window.axe.run(document, {
      runOnly: { type: "tag", values: ["wcag2a", "wcag2aa", "wcag21aa"] },
    });
    return violations.map(({ id, nodes }) => `${id}: ${nodes.map((node) => node.target).join(", ")}`);
  });
  expect(failures, label).toEqual([]);
}
