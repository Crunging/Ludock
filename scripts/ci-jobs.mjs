// Prints, as step outputs, the CI jobs whose result a pull request's changes
// can alter. Without a base (a push to main) every job runs.
import { execFileSync } from "node:child_process";
import { dirname } from "node:path/posix";

const base = process.argv[2];
const everything = ["cli", "journeys", "amd64", "arm64", "scan"];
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
  [/^e2e\/cli\.test\.mjs$/, ["cli"]],
  // Only the backup handoff uses the remote client in a browser journey.
  [/^internal\/cli\/[^/]+\.go$|^e2e\/cli\.mjs$/, ["cli", "handoff"]],
  [/^e2e\/run\.mjs$/, ["cli", "panel"]],
  [/^e2e\/journeys\/.*\.spec\.mjs$/, ["panel"]],
  // The CLI also observes the game container to fail a specific start.
  [/^e2e\/parity\/observe\.mjs$/, ["cli", "game-parity"]],
  [/^e2e\/(?:(?:parity|real)\/|parity\.config\.mjs$)/, ["game-parity"]],
  [/^e2e\/playwright\.config\.mjs$/, ["journeys"]],
  [/^cmd\/fakedocker\/|^internal\/docker\/fakedocker\/|^e2e\/setup\.mjs$/, ["cli", "journeys"]],
  // The API uses view helpers for fields such as the server address.
  [/^internal\/web\/views\//, ["cli", "journeys", "amd64"]],
  [/^internal\/web\/assets\//, ["journeys", "amd64"]],
  [/^/, ["cli", "journeys", "amd64", "arm64"]],
];
const files = base ? execFileSync("git", ["diff", "--name-only", "--no-renames", "-z", base + "...HEAD"],
  { encoding: "utf8" }).split("\0").filter(Boolean) : [];
const run = new Set(base ? files.flatMap(file => rules.find(([pattern]) => pattern.test(file))[1]) : everything);

// The job tests can't import their own callers and don't run the CLI.
const outsideJobs = new Set(["internal/app", "internal/web", "internal/web/views", "internal/cli"]);
const testJobs = !base || files.some(file => {
  if (file.startsWith("internal/jobs/")) return true;
  if (file.endsWith("_test.go") || file.endsWith(".md") || file === "LICENSE") return false;
  if (file.startsWith("e2e/") || file.startsWith("internal/web/assets/")) return file.endsWith(".go");
  return !outsideJobs.has(dirname(file));
});

const journeys = [];
if (run.has("journeys") || run.has("panel")) {
  journeys.push({ part: "panel", project: "panel", workers: 4 });
} else if (run.has("handoff")) {
  journeys.push({ part: "CLI and panel", project: "panel", workers: 1, grep: "--grep @cli" });
}
// The panel and CLI share one build. CLI tests alone need no Chromium.
if (run.has("cli")) {
  if (!journeys.length) journeys.push({ part: "CLI" });
  journeys[0].cli = true;
}
if (run.has("journeys") || run.has("game-parity")) {
  journeys.push({ part: "fake games", project: "game-parity", workers: 3 });
}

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
