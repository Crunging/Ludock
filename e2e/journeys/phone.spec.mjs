import AxeBuilder from "@axe-core/playwright";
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

// An administrator opens every main page on a narrow phone: each fits the
// screen without scrolling sideways, and has no accessibility problem axe can
// find, in the light and dark schemes.
test("Ludock is installable and its main pages fit a phone and pass an accessibility check", async ({ page }) => {
  // Every main page is checked twice, which takes 45 seconds on a CI runner
  // and has passed a minute on a slow one.
  test.slow();
  // The servers come first; the setup list folds to one line that opens in
  // place.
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
  await checklist.getByRole("button", { name: /left$/ }).click();
  await expect(checklist.locator("li").first()).toBeVisible();

  await openServer(page, "Survival");
  const id = page.url().match(/\/servers\/([^/?]+)/)[1];
  const pages = ["/", "/activity", "/users", "/settings", "/settings/system", "/account", `/files/${id}`, `/console/${id}`, "/no-such-page",
    ...["overview", "activity", "backups", "schedules", "sharing", "update"].map((tab) => `/servers/${id}?tab=${tab}`)];
  for (const path of pages) {
    await page.emulateMedia({ colorScheme: "light", reducedMotion: "reduce" });
    await page.goto(path);
    await expect(page.locator("h1").first()).toBeVisible();
    // Disclosures open too, such as Advanced settings and each user's password field.
    await page.locator("details:not([open]) > summary, [data-expands][aria-expanded=false]").evaluateAll((toggles) => toggles.forEach((toggle) => toggle.click()));
    const width = await page.evaluate(() => [document.documentElement.scrollWidth, document.documentElement.clientWidth]);
    expect(width[0], `${path} scrolls sideways`).toBeLessThanOrEqual(width[1]);
    for (const colorScheme of ["light", "dark"]) {
      await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
      const { violations } = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21aa"]).analyze();
      expect(violations.map((violation) => `${violation.id}: ${violation.nodes.map((node) => node.target).join(", ")}`), `${path} in ${colorScheme}`).toEqual([]);
    }
  }
});
