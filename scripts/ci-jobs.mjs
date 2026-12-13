// Prints, as step outputs, the CI jobs whose result a pull request's changes
// can alter. Without a base (a push to main) every job runs.
import { execFileSync } from "node:child_process";
import { dirname } from "node:path/posix";

const base = process.argv[2];
const everything = ["journeys", "amd64", "arm64", "scan"];
// The first match decides the journey and container jobs for each file.
const rules = [
  [/^\.github\/workflows\/ci\.yaml$|^scripts\/ci-jobs\.mjs$/, everything],
  // The rootless journey runs behind the nginx configuration documented here.
  [/^docs\/REFERENCE\.md$/, ["amd64"]],
  // .dockerignore keeps these out of the image, and no journey reads them.
  [/_test\.go$|\/testdata\/|\.templ$|\.md$|^LICENSE$|^docs\/|^third_party\/|^internal\/db\/dbtest\//, []],
  [/^\.github\/|^e2e\/notify\/|^e2e\/screenshots\.mjs$|^scripts\/(?:check-|test-go\.mjs$)/, []],
  // The image's base and its dependencies are what the scan reads.
  [/^Dockerfile$|^\.dockerignore$|^scripts\/scan-image\.sh$/, ["amd64", "arm64", "scan"]],
  [/^go\.(?:mod|sum)$/, everything],
  [/^e2e\/docker/, ["amd64", "arm64"]],
  // Run the whole project because adding or moving a spec can change both shards.
  [/^e2e\/journeys\/[^/]+\.spec\.mjs$/, ["quick"]],
  [/^e2e\/journeys\/slow\/[^/]+\.spec\.mjs$/, ["slow"]],
  [/^e2e\/real\/[^/]+\.mjs$|^e2e\/parity\/traces\/[^/]+\.trace$/, ["game-parity"]],
  [/^e2e\/parity\/(?:fake\.spec|record)\.mjs$/, ["game-parity"]],
  // The connection journey uses parity/observe.mjs and setup builds parity/commands.
  [/^e2e\/(?:parity|real)\/|^e2e\/journeys\/.*\.spec\.mjs$/, ["journeys"]],
  [/^cmd\/fakedocker\/|^internal\/docker\/fakedocker\/|^e2e\/(?:setup|playwright\.config)\.mjs$/, ["journeys"]],
  // Pages, styles and scripts are the same on every processor.
  [/^internal\/web\/(?:views|assets)\//, ["journeys", "amd64"]],
  [/^/, ["journeys", "amd64", "arm64"]],
];
const files = base ? execFileSync("git", ["diff", "--name-only", "--no-renames", "-z", base + "...HEAD"],
  { encoding: "utf8" }).split("\0").filter(Boolean) : [];
const run = new Set(base ? files.flatMap(file => rules.find(([pattern]) => pattern.test(file))[1]) : everything);

// These packages import jobs, so its in-package tests can't import them back.
const importers = new Set(["internal/app", "internal/web", "internal/web/views"]);
const testJobs = !base || files.some(file => {
  if (file.startsWith("internal/jobs/")) return true;
  if (file.endsWith("_test.go") || file.endsWith(".md") || file === "LICENSE") return false;
  if (file.startsWith("e2e/") || file.startsWith("internal/web/assets/")) return file.endsWith(".go");
  return !importers.has(dirname(file));
});

// Slow journeys mostly wait on Ludock's clocks, so they can use more workers.
const journeys = [
  { part: "quick 1/2", project: "quick", shard: "1/2", workers: 4 },
  { part: "quick 2/2", project: "quick", shard: "2/2", workers: 4 },
  { part: "slow 1/2", project: "slow", shard: "1/2", workers: 10 },
  { part: "slow 2/2", project: "slow", shard: "2/2", workers: 10 },
  { part: "fake games", project: "game-parity", shard: "1/1", workers: 3 },
].filter(({ project }) => run.has("journeys") || run.has(project));

// Each container journey file runs in its own job on each architecture and on
// rootless AMD64. The scan's downloads would slow the rest.
const container = [
  ["amd64", "linux/amd64", "ubuntu-latest", "container"],
  ["amd64", "linux/amd64", "ubuntu-latest", "lifecycle"],
  ["amd64", "linux/amd64", "ubuntu-24.04", "rootless-container"],
  ["amd64", "linux/amd64", "ubuntu-24.04", "rootless-lifecycle"],
  ["arm64", "linux/arm64", "ubuntu-24.04-arm", "container"],
  ["arm64", "linux/arm64", "ubuntu-24.04-arm", "lifecycle"],
  ["scan", "linux/amd64", "ubuntu-latest", "scan"],
].filter(([job]) => run.has(job)).map(([, platform, runner, part]) => ({ platform, runner, part }));
console.log("test_jobs=" + testJobs);
console.log("journeys=" + JSON.stringify(journeys));
console.log("container=" + JSON.stringify(container));
