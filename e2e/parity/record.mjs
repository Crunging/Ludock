import { execFileSync, spawnSync } from "node:child_process";
import { appendFileSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { stripVTControlCharacters } from "node:util";
import { expect } from "@playwright/test";

export const expected = name => join(import.meta.dirname, "traces", name + ".trace");
export function beginTrace(file, name) {
  writeFileSync(file, `[${name}]\n`);
  return (key, value) => appendFileSync(file, key + ": " + value + "\n");
}

const wait = { timeout: 90_000 };
const compact = text => text.replace(/\s+/g, " ").trim();
const plain = text => stripVTControlCharacters(text).replaceAll("\r", "");
const normalize = text => plain(text).trim()
  .replace(/\b(?:\d{1,3}\.){3}\d{1,3}:\d+\b/g, "<address>")
  .replace(/\b\d{4}-\d\d-\d\d[ T]\d\d:\d\d:\d\d(?:[.:]\d+)?Z?\b/g, "<time>")
  .replace(/\b\d{1,2}\.\d{1,2}\.\d{4} \d{1,2}:\d\d:\d\d/g, "<time>")
  .replace(/\b(?:v|version )?\d+\.\d+\.\d+(?:\.\d+)?\b/gi, "<version>");
const fact = (root, label) => root.locator("dt").filter({ hasText: new RegExp("^" + label + "$") }).locator("xpath=following-sibling::dd[1]");
const texts = async loc => (await loc.allTextContents()).map(compact);

function listOrder(reply) {
  return reply.replace(/RigPlayer, RigGuest/g, "RigGuest, RigPlayer")
    .replace(/^(RigPlayer \(<address>\))\n(RigGuest \(<address>\))$/gm, "$2\n$1");
}

// The terminal interleaves the Docker log and command output. The command's
// completed Activity entry bounds its reply, including a successful empty reply.
async function gameConsole(context, id, observer) {
  const page = await context.newPage();
  const messages = [];
  page.on("websocket", socket => socket.on("framereceived", ({ payload }) => messages.push(JSON.parse(payload))));
  await page.goto("/console/" + id + "?mode=game");
  await expect(page.locator("[data-console-status]")).toHaveText("Connected", wait);
  const completed = () => page.evaluate(async id => {
    const response = await fetch("/activity?show=everything&action=Ran+a+console+command&serverId=" + id,
      { signal: AbortSignal.timeout(30_000) });
    if (!response.ok) throw new Error("Activity returned HTTP " + response.status);
    const audit = new DOMParser().parseFromString(await response.text(), "text/html");
    return [...audit.querySelectorAll(".audit-entry")].filter(entry =>
      entry.textContent.includes("Ran a console command") && /Succeeded|Failed/.test(entry.textContent)).length;
  }, id);
  // Each recording starts with a fresh installation and sends commands only here.
  let sent = 0;
  return {
    page,
    async send(command, listFromLog) {
      await page.getByLabel("Game command").fill(command);
      const since = Date.now();
      const offset = messages.length;
      await page.getByRole("button", { name: "Send", exact: true }).click();
      sent++;
      // Skip the 100 ms retry. Source RCON usually waits longer for more reply packets.
      await expect.poll(completed, {
        ...wait, intervals: [250, 500, 1_000], message: `game answered ${command}`,
      }).toBe(sent);
      let stdin, reply;
      await expect.poll(async () => {
        const output = messages.slice(offset);
        const failure = output.find(m => m.type === "error");
        stdin = output.find(m => m.type === "system" && m.data.includes("Command sent"));
        if (failure || stdin) {
          reply = failure ? "ERROR: " + failure.data : stdin.data;
          return true;
        }
        // The console can still be streaming older log lines when the reply arrives.
        let logs = "\n" + plain(await observer.logs());
        const fragments = [];
        for (const m of output.filter(m => m.type === "stdout" || m.type === "stderr")) {
          const data = plain(m.data);
          const at = data.endsWith("\n") ? logs.indexOf("\n" + data) : -1;
          if (at >= 0) logs = logs.slice(0, at + 1) + logs.slice(at + 1 + data.length);
          else if (data.trim()) fragments.push(data);
        }
        reply = normalize(fragments.join(""));
        return !!reply;
      }, { timeout: 10_000, message: "console reply to " + command }).toBe(true);
      if (stdin && listFromLog) {
        let reply;
        await expect.poll(async () => {
          reply = listFromLog(await observer.logs(since));
          return !!reply;
        }, { ...wait, message: "player list in the server log" }).toBe(true);
        return normalize(reply);
      }
      return reply;
    },
  };
}

export async function record({ page, line, observer, ready, bot, commandsBin, fixtureDir, synchronousReplies = false }) {
  const context = page.context();
  await page.goto("/");
  const row = page.locator(".server-row");
  await expect(row).toHaveCount(1, wait);
  const title = await row.locator(".server-row__name").innerText();
  const game = await row.locator(".server-row__game").innerText();
  line("detected", game);
  const addr = await texts(row.locator(".copy-address code"));
  line("connect", addr.length ? addr[0].replace(/^(?:127\.0\.0\.1|localhost)(?=:|$)/, "<host>") : "no public port");
  const checklist = page.locator(".checklist__item");
  await expect(checklist.first()).toBeAttached(wait);
  for (const item of await checklist.all()) {
    const label = await item.locator("strong").first().textContent();
    if (/backup|back up|restart|address|add the servers/i.test(label)) {
      const detail = compact(await item.locator(".checklist__text .muted").textContent());
      line("setup", label + " — " + detail.replaceAll(title, "<server>").replaceAll("127.0.0.1", "<host>"));
    }
  }
  await row.locator(".server-row__name").click();
  const detail = new URL(page.url()).pathname;
  const id = detail.split("/").at(-1);
  const system = await context.newPage();
  await system.goto("/settings/system");
  const supported = system.getByRole("row").filter({ has: system.getByRole("cell", { name: game, exact: true }) });
  const [, , consoleName, status, players, moderation, warnings, updates] = await texts(supported.getByRole("cell"));
  line("integration", [consoleName, status, players, moderation, "warn " + warnings, "updates on restart " + updates].join(" | "));
  await system.close();
  // Startup can fail after discovery (for example, an incompatible game update).
  await ready();
  await page.goto(detail);
  const gameState = page.locator(".overview-game dd");
  const online = page.locator(".overview-players dd");
  const names = online.locator(".player-name");
  const reading = async label => {
    await expect(online).not.toContainText("Checking who’s online", wait);
    const parts = await texts(online.locator(":scope > span:not(.overview-players__checked,.player-slots,.overview-meter)"));
    line(label, parts.filter(p => !p.includes("Checked ")).join(" ") + " | names " + JSON.stringify((await texts(names)).sort()));
  };
  // A cold server can have a failed reading from before its readiness line.
  // A later completed sample distinguishes that from a game that cannot list.
  if (await online.getByText("Couldn’t read players", { exact: true }).count()) {
    const first = await online.locator("time").getAttribute("datetime");
    await expect(online.locator("time")).not.toHaveAttribute("datetime", first, wait);
  }
  await reading("players on startup");
  const statusText = await gameState.locator(":scope > span:not(.marker)").evaluateAll(nodes => nodes.map(node => {
    const copy = node.cloneNode(true);
    for (const clock of copy.querySelectorAll("time")) clock.remove();
    return copy.textContent.trim().replace(/,$/, "");
  }));
  line("game status", statusText.map(compact).join(" | "));
  line("ports", (await texts(page.locator(".overview-ports code"))).sort().join(", ") || "none");
  if (await page.locator(".detail-actions").getByRole("link", { name: "Files" }).count()) {
    await expect(page.locator(".overview-disks code").first()).toBeAttached(wait);
  }
  const roots = await texts(page.locator(".overview-disks code"));
  line("data folders", roots.map(p => p.startsWith(fixtureDir + "/") ? "<fixture>/" + p.slice(fixtureDir.length + 1) : p).sort().join(", ") || "none");
  const recipe = JSON.parse(execFileSync(commandsBin, [game], { encoding: "utf8" }));
  const listFromLog = input => {
    const result = spawnSync(commandsBin, [game, "list-reply"], { input, encoding: "utf8" });
    if (result.status === 1) return "";
    if (result.status !== 0) throw result.error || new Error(result.stderr);
    return result.stdout;
  };
  const terminal = recipe.transport && await gameConsole(context, id, observer);
  const command = async (cmd, purpose, target) => {
    const since = Date.now();
    const reply = await terminal.send(cmd, recipe.transport === "container-stdin" && cmd === recipe.players && listFromLog);
    line(purpose, cmd + " → " + JSON.stringify(cmd === recipe.players ? listOrder(reply) : reply));
    if (target && recipe.transport === "container-stdin") {
      // The fakes finish logging a command before the next list reply.
      // Real games can answer later, e.g. after a Vintage Story account lookup.
      await terminal.send(recipe.players, listFromLog);
      // Vintage Story sometimes echoes the name separately from /kick.
      const echo = s => s.endsWith(cmd) || (cmd === recipe.kick && s === target);
      let result = [];
      const readReply = async () => {
        result = plain(await observer.logs(since)).split("\n").map(s => normalize(s).replace(/^:\s*/, ""))
          .filter(s => !echo(s) && (s.includes(target) || /no targets|unknown command|no such player|not found|not online/i.test(s)));
        return result.length;
      };
      if (synchronousReplies) await readReply();
      else await expect.poll(readReply, { timeout: 15_000 }).toBeGreaterThan(0).catch(() => {});
      line("  game reply", JSON.stringify(result));
    }
  };
  const say = "Ludock parity message";
  const player = "RigPlayer";
  const guest = "RigGuest";
  const populated = async expectedNames => {
    await expect.poll(async () => (await texts(names)).sort(), { ...wait, intervals: [100, 250] })
      .toEqual(expectedNames.toSorted());
  };
  if (bot) {
    await bot.join(player, terminal);
    await bot.join(guest, terminal);
    await populated([player, guest]);
    await reading("players after joining");
  }
  if (terminal) {
    line("shortcuts", (await terminal.page.locator("[data-console-command]").evaluateAll(nodes => nodes.map(n => n.dataset.consoleCommand.trim()))).join(" | "));
    if (recipe.players) await command(recipe.players, "console");
    const save = terminal.page.getByRole("button", { name: "Save world", exact: true });
    if (await save.count()) await command(await save.getAttribute("data-console-command"), "save");
    if (!bot) {
      for (const action of ["kick", "ban"]) {
        if (recipe[action]) await command(recipe[action], action + " absent player", "RigAbsent");
      }
    }
    if (recipe.broadcast) {
      await command(recipe.broadcast.replace("{message}", say), "say", !bot && say);
      if (bot) line("player heard", await bot.heard(player, say, terminal));
    }
  }
  const lists = page.locator("#player-lists");
  async function allowlist(action) {
    await lists.locator("summary").click();
    const list = lists.locator("section").filter({ has: page.getByRole("heading", { name: "Allowlist" }) });
    if (action === "add") {
      await list.getByLabel("Player name").fill(player);
      await list.getByRole("button", { name: "Add to allowlist" }).click();
      await expect(list.locator(".player-name")).toHaveText([player], wait);
    } else {
      await list.getByRole("button", { name: "Remove: " + player }).click();
      await expect(list.locator(".player-name")).toHaveCount(0, wait);
    }
    line("allowlist " + action, JSON.stringify(await texts(list.locator(".player-name"))));
    await lists.locator("summary").click();
  }
  if (bot && await lists.count()) {
    await allowlist("add");
    await allowlist("remove");
  }
  async function moderate(action, who, remaining) {
    await page.getByRole("button", { name: who + ": actions" }).click();
    await page.getByRole("button", { name: action === "ban" ? "Ban…" : "Kick", exact: true }).click();
    if (action === "ban") await page.getByRole("dialog").getByRole("button", { name: "Ban player" }).click();
    await populated(remaining);
    line(action, compact(await page.locator("#detail-status").innerText()) + " | online " + JSON.stringify((await texts(names)).sort()));
  }
  if (bot && /kick/i.test(moderation)) await moderate("kick", guest, [player]);

  async function lifecycle(action, warn) {
    await page.goto(detail);
    await page.locator(".detail-actions").getByRole("button", { name: action, exact: true }).click();
    const dialog = page.getByRole("dialog");
    const warning = dialog.getByLabel("Warn players and wait 1 minute");
    const offered = await warning.count();
    if (offered) await warning.setChecked(warn);
    const before = await observer.state();
    const since = Date.now();
    await dialog.getByRole("button", { name: action + " server" }).click();
    const operation = page.locator("#selected-operation");
    if (warn && offered && bot) {
      await expect(operation).toContainText("Giving players 1 minute", wait);
      line("restart warning heard", await bot.heard(player, "Server restart in 1 minute.", terminal));
    }
    const result = fact(operation, "Status");
    await expect(result).toHaveText(/Succeeded|Failed|Cancelled/, { timeout: 300_000 });
    line(action, compact(await result.innerText()) + " | warning " + (offered ? warn ? "requested" : "off" : "unavailable"));
    for (const note of await texts(operation.locator(".section-note,.operation-error"))) line("  result", note);
    const after = await observer.state();
    if (action === "Stop") {
      line("  exit", `${after.Status} code=${after.ExitCode} oom=${after.OOMKilled}`);
      const evidence = [];
      for (const logLine of plain(await observer.logs(since)).split("\n")) {
        const echoed = logLine.trim().replace(/^:\s*/, "");
        const kind = recipe.stop && echoed === recipe.stop ? "command " + recipe.stop :
          /(?:saving|saved) (?:the |world|map|game|before exit|chunks)|world saved|saving finished/i.test(logLine) ? "save" :
          /(?:shutting down|stopping server|server shutdown)/i.test(logLine) ? "shutdown" : "";
        if (kind && evidence.at(-1) !== kind) evidence.push(kind);
      }
      line("  game log", evidence.join(" → ") || "no save or shutdown message");
    } else {
      line("  process", after.Status + (after.StartedAt !== before.StartedAt ? ", new run" : ", same run"));
      if (after.Running && after.StartedAt !== before.StartedAt) await ready();
    }
    await expect(result).toHaveText("Succeeded");
  }
  await lifecycle("Restart", true);
  if (recipe.players && bot) {
    await terminal.page.reload();
    await expect(terminal.page.locator("[data-console-status]")).toHaveText("Connected", wait);
    await command(recipe.players, "console after restart");
  }
  if (bot && /ban/i.test(moderation)) {
    await page.goto(detail);
    await bot.join(player, terminal);
    // Real clients exercise automatic polling on first join. Refresh the panel on rejoin.
    if (recipe.players) expect(await terminal.send(recipe.players, listFromLog)).toContain(player);
    await populated([player]);
    await moderate("ban", player, []);
    if (await lists.count()) {
      await lists.locator("summary").click();
      await expect(lists.getByRole("button", { name: "Lift ban: " + player })).toBeVisible(wait);
      await lists.getByRole("button", { name: "Lift ban: " + player }).click();
      await expect(lists).toContainText("Nobody is banned.", wait);
      line("ban lifted", compact(await lists.locator('[aria-live="polite"]').innerText()));
    }
  }
  await lifecycle("Stop", false);
  line("recording", "complete");
}

export function compare(file, name) {
  expect(readFileSync(file, "utf8"), `${name} compared with ${expected(name)}`).toBe(readFileSync(expected(name), "utf8"));
}
