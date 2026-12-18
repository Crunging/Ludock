// Each worker reuses its own Ludock and fake Docker across journeys.
import { availableParallelism, freemem } from "node:os";
import { defineConfig } from "@playwright/test";

// Each stack and browser takes about 600 MiB. Leave half the free memory
// for the CLI suite and other work. CI sets --workers for each job.
const room = Math.floor(freemem() / 2 / (600 * 1024 ** 2));
const workers = Math.max(2, Math.min(room, 6, Math.max(3, availableParallelism())));

export default defineConfig({
  name: "panel",
  testDir: "journeys",
  workers,
  // A retry shows whether a failure is flaky, but a flaky journey still fails.
  retries: process.env.CI ? 1 : 0,
  failOnFlakyTests: !!process.env.CI,
  timeout: 60_000,
  expect: { timeout: 10_000 },
  reporter: process.env.CI ? [["github"], ["list"]] : "list",
  globalSetup: "./setup.mjs",
  outputDir: "test-results/panel",
  use: {
    viewport: { width: 1280, height: 860 },
    trace: "retain-on-failure",
    screenshot: "only-on-failure",
    launchOptions: process.env.LUDOCK_E2E_CHROMIUM ? { executablePath: process.env.LUDOCK_E2E_CHROMIUM } : {},
  },
});
