import { execFileSync } from "node:child_process";
import { parityGames as games } from "./games.mjs";

const names = Object.keys(games);
const base = process.argv[2];
const git = args => execFileSync("git", args, { encoding: "utf8" });
// Code that talks to a game, where a real one can answer differently from
// its fake: reading it, and the warnings and saves sent around a stop.
// Anything else that changes a trace has to change the stored one.
const shared = file => /^internal\/(?:games|gamequery|netconsole|players|console|jobs)\//.test(file) ||
  file.startsWith("e2e/real/") || file.startsWith("e2e/parity/") ||
  ["internal/helper/netconsole.go", ".github/workflows/game-parity.yaml", "scripts/background.sh", "Dockerfile"].includes(file);
const affected = new Set();
if (base) {
  const files = git(["diff", "--name-only", "--no-renames", "-z", base + "...HEAD"]).split("\0").filter(Boolean);
  for (const file of files) {
    if (file === "e2e/real/games.mjs") {
      const ancestor = git(["merge-base", base, "HEAD"]).trim();
      let previous = {};
      try {
        const old = git(["show", ancestor + ":" + file]);
        previous = (await import("data:text/javascript;base64," + Buffer.from(old).toString("base64"))).parityGames || {};
      } catch { /* A new or reorganized table affects all games. */ }
      const config = game => JSON.stringify(game, (_, v) => v instanceof RegExp ? v.toString() : v);
      for (const name of names) if (config(previous[name]) !== config(games[name])) affected.add(name);
    } else if (file.startsWith("e2e/parity/traces/")) {
      const name = file.slice("e2e/parity/traces/".length).replace(/\.trace$/, "");
      if (names.includes(name)) affected.add(name);
    } else if (names.some(name => file === "e2e/real/" + games[name].bot)) {
      for (const name of names) if (file === "e2e/real/" + games[name].bot) affected.add(name);
    } else if (shared(file) && !file.endsWith("_test.go")) {
      names.forEach(name => affected.add(name));
    }
  }
} else names.forEach(name => affected.add(name));
const selected = names.filter(name => affected.has(name));
console.log(JSON.stringify(selected.map(game => ({ game, image: games[game].service.image }))));
