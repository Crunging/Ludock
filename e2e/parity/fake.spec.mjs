import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { test, expect } from "@playwright/test";
import { parityGames as games } from "../real/games.mjs";
import { freshStack } from "../setup.mjs";
import { beginTrace, compare, record } from "./record.mjs";
import { observe } from "./observe.mjs";

for (const [name, game] of Object.entries(games)) {
  test(name, async ({ browser }, info) => {
    test.setTimeout(300_000);
    const stack = await freshStack(info.parallelIndex, { game: { name, ...game } });
    try {
      const dir = stack.env.LUDOCK_E2E_DIR;
      const context = await browser.newContext({ baseURL: stack.env.LUDOCK_E2E_URL, storageState: stack.env.LUDOCK_E2E_ADMIN_STATE });
      const observer = observe(stack.env.LUDOCK_E2E_SOCKET, name);
      const file = info.outputPath(name + ".trace");
      const line = beginTrace(file, name);
      const bot = game.bot && {
        join: (who, terminal) => terminal.send("fake-join " + who),
        async heard(who, message) {
          const file = join(dir, "docker/chat.jsonl");
          await expect.poll(() => existsSync(file) && readFileSync(file, "utf8").split("\n").some(line => {
            if (!line) return false;
            const [recipient, text] = JSON.parse(line);
            return recipient === who && text === message;
          })).toBe(true);
          return who + ": " + message;
        },
      };
      await record({ page: await context.newPage(), line, observer, bot, ready: async () => {}, synchronousReplies: true,
        commandsBin: join(process.env.LUDOCK_E2E_BIN, "commands"), fixtureDir: join(dir, "docker") });
      await context.close();
      compare(file, name);
    } finally {
      await stack.stop();
    }
  });
}
