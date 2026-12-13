import { execFileSync, spawnSync } from "node:child_process";
import { dirname } from "node:path/posix";

const [base, option] = process.argv.slice(2);
const read = (command, ...args) => execFileSync(command, args, { encoding: "utf8" });
const module = read("go", "list", "-m").trim();

// Match gives the ordinary packages. ForTest adds the imports of their tests.
// Keep the slowest suites first, even when only some packages need testing.
const format = '{{if or .Match .ForTest}}{{or .ForTest .ImportPath}} {{join .Deps " "}}{{end}}';
const graph = read("go", "list", "-race", "-test", "-f", format,
  "./internal/jobs", "./internal/web", "./internal/selfupdate", "./internal/backups", "./...")
  .trim().split("\n").filter(Boolean).map(line => line.split(" "));
const packages = new Set(graph.map(([pkg]) => pkg));

function affected(files) {
  const sources = new Set();
  const tests = new Set();
  for (const file of files) {
    if (file === "docs/REFERENCE.md") {
      tests.add(module + "/internal/games");
    } else if (file.startsWith("internal/web/assets/")) {
      if (file.endsWith(".go")) return packages;
      sources.add(module + "/internal/web");
    } else if (file.endsWith(".go") || file.endsWith(".templ")) {
      const pkg = module + "/" + dirname(file);
      if (!packages.has(pkg)) return packages;
      if (file.endsWith("_test.go")) tests.add(pkg);
      else sources.add(pkg);
    } else if (!/^(?:e2e\/|docs\/|[^/]+\.md$|LICENSE$)/.test(file)) {
      return packages;
    }
  }

  if (sources.size) {
    // These tests scan source files for alert types and Activity labels.
    tests.add(module + "/internal/notify");
    tests.add(module + "/internal/web/views");
    for (const [pkg, ...deps] of graph) {
      if (sources.has(pkg) || deps.some(dep => sources.has(dep))) tests.add(pkg);
    }
  }
  return tests;
}

function changes(base) {
  const tracked = read("git", "diff", "--merge-base", "--no-renames", "--name-only", "-z", base);
  const untracked = read("git", "ls-files", "--others", "--exclude-standard", "-z");
  return (tracked + untracked).split("\0").filter(Boolean);
}

const selected = base ? affected(changes(base)) : packages;
const skip = option === "--skip-jobs" ? module + "/internal/jobs" : null;
const targets = [...packages].filter(pkg => pkg !== skip && selected.has(pkg));
if (targets.length) {
  // -count=1 ignores test results restored from main's build cache.
  const args = ["test", "-race", "-count=1", "-p=6", ...targets];
  process.exitCode = spawnSync("go", args, { stdio: "inherit" }).status ?? 1;
} else {
  console.log("No affected Go packages on this runner.");
}
