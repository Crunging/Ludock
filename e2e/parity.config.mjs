import panel from "./playwright.config.mjs";

// Each comparison starts a fresh installation. Two games wait a full
// minute for the warning countdown recorded against the real game.
export default {
  ...panel,
  name: "game-parity",
  testDir: "parity",
  fullyParallel: true,
  workers: Math.min(3, panel.workers),
  outputDir: "test-results/game-parity",
};
