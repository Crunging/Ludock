// Both suites get the same binaries, each with its own disposable stacks.
import { spawn } from "node:child_process";
import { once } from "node:events";
import { fileURLToPath } from "node:url";
import { build } from "./setup.mjs";

async function run(args, env = process.env) {
  const child = spawn(process.execPath, args, { cwd: import.meta.dirname, env, stdio: "inherit" });
  const [status] = await once(child, "exit");
  if (status !== 0) process.exitCode = 1;
}

const args = process.argv.slice(2);
const playwright = [fileURLToPath(import.meta.resolve("@playwright/test/cli")), "test", ...args];
// The disposable Docker config supplies its own deployment and must never
// inherit a fake stack through LUDOCK_E2E_BIN.
if (args.some(arg => ["--list", "--help", "-h", "--config", "-c"].includes(arg) || arg.startsWith("--config="))) {
  await run(playwright);
} else {
  const cleanup = build("./e2e/parity/commands");
  try {
    await Promise.all([
      run(["--test", "cli.test.mjs"], { ...process.env, LUDOCK_E2E_PORT: "" }),
      run(playwright),
    ]);
  } finally {
    cleanup();
  }
}
