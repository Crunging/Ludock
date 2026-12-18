import { execFile } from "node:child_process";
import { promisify } from "node:util";
import { join } from "node:path";

const run = promisify(execFile);

// Always use the stack's address and a private session in its scratch folder.
export function cli(env = process.env, name = "admin") {
  const command = join(process.env.LUDOCK_E2E_BIN, "ludock");
  const session = join(env.LUDOCK_E2E_DIR, name + ".session");
  return async (args, input = "") => {
    const stream = args[0] === "logs" || args[0] === "console";
    const result = run(command, ["--url", env.LUDOCK_E2E_URL, "--session", session,
      ...(stream ? [] : ["--json"]), ...args], { timeout: 45_000 });
    result.child.stdin.end(input);
    const { stdout } = await result;
    return stream ? stdout : JSON.parse(stdout);
  };
}
