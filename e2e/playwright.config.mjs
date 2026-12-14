// Each worker reuses its own Ludock and fake Docker across journeys.
import { availableParallelism, freemem } from "node:os";
import { defineConfig } from "@playwright/test";

// A worker takes about 600 MB with its browser and servers, and a machine
// that runs out of memory stalls every journey at once, so a run takes
// workers for at most half the memory free when it starts, from two to nine,
// leaving the rest to whatever else runs. CI runs each project in jobs of
// its own and sets --workers there.
const workers = Math.max(2, Math.min(9, Math.floor(freemem() / 2 / (600 * 1024 ** 2))));
const share = (count) => (process.env.CI ? {} : { workers: count });

export default defineConfig({
  testDir: "journeys",
  fullyParallel: false,
  workers,
  projects: [
    // Start journeys that wait on Ludock's clocks first so their waits overlap.
    { name: "slow", testMatch: "slow/*.spec.mjs", ...share(6) },
    // Two games wait for a player warning. The third worker runs the shorter games.
    { name: "game-parity", testDir: "parity", fullyParallel: true, ...share(3) },
    // Let short journeys use the CPUs freed as the slower ones finish.
    { name: "quick", testIgnore: "slow/**", ...share(Math.max(3, Math.min(6, availableParallelism()))) },
  ],
  // A retry shows whether a failure is flaky, but a flaky journey still fails.
  retries: process.env.CI ? 1 : 0,
  failOnFlakyTests: !!process.env.CI,
  timeout: 60_000,
  expect: { timeout: 10_000 },
  reporter: process.env.CI ? [["github"], ["list"]] : "list",
  globalSetup: "./setup.mjs",
  outputDir: "test-results",
  use: {
    viewport: { width: 1280, height: 860 },
    trace: "retain-on-failure",
    screenshot: "only-on-failure",
    launchOptions: process.env.LUDOCK_E2E_CHROMIUM ? { executablePath: process.env.LUDOCK_E2E_CHROMIUM } : {},
  },
});
