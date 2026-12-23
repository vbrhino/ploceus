// Fails when internal/ui/static/app.js asks the API something that the demo doesn't answer. An argument: another app.js to check.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const read = path => readFileSync(new URL(path, import.meta.url), "utf8");
const app = process.argv[2] ? readFileSync(process.argv[2], "utf8") : read("../internal/ui/static/app.js");

let now = Date.now();
Date.now = () => now;
vm.runInThisContext(read("demo.js"));
const ask = async (path, body) => {
  const res = await fetch("/api/" + path, body && { method: "POST", body: JSON.stringify(body) });
  assert(res.ok, `${body?.action || ""} ${path}: ${res.status} ${res.ok || await res.text()}`);
  return res.json();
};
const pass = async (seconds, until) => { // as the UI does: ask, wait, ask again
  for (; seconds > 0 && !await until(); seconds--) now += 1000;
  assert(seconds > 0, "took too long: " + until);
};
const env = ns => ask("environments/" + ns), ns = "sam-test";

// The tree on the left and what it says of a deploy, by app.js itself, from what the demo answers.
const piece = (from, to) => app.slice(app.indexOf(from), app.indexOf(to)), state = { jobs: [] }, model = vm.createContext({ state });
vm.runInContext(piece("function ago(", "function route(") + piece("/* Model", "/* Namespace page */"), model);
const node = name => model.tree("sam-dev").find(x => x.name === name), says = name => [node(name).status[1], ...node(name).children.map(c => c.status[1])].join(", ");
state.view = await env("sam-dev");
assert.equal(says("shop"), "Deploy failed, Running, Running");
assert.match(model.deployNews(node("shop").deploy, node("shop").record), /^The last deploy \(feature\/checkout \w{7}\) failed 20 minutes ago: deploy command "Apply".*\nThe version below/);
state.jobs = [{ repo: "orders", ns: "sam-dev", kind: "deploy", running: false, failed: true, began: true }];
assert.equal(node("orders").status[1], "On a laptop"); // a deploy from elsewhere came after the failed one of this UI
state.jobs[0].began = false;
assert.equal(node("orders").status[1], "Failed"); // one that failed before it began is nowhere else
state.view.deploys.search = { ...state.view.deploys.shop, state: "unfinished" };
assert.equal(says("search"), "Deploy unfinished"); // never deployed before
Object.assign(state.view.deploys.search, { state: "failed", applied: true });
assert.equal(says("search"), "Not fully removed"); // applied, and no record of what runs
assert.match(model.deployNews(node("shop").deploy && { ...node("shop").deploy, applied: true }, node("shop").record), /was applied, but ended with an error [^\n]*$/);
for (const w of state.view.workloads) if (w.repo === "shop") w.asleep = true;
assert.equal(says("shop"), "Sleeping, Sleeping, Sleeping"); // the detail still tells of the failure
state.jobs = [];

// Every api(...) in app.js, with sample values for the variables it uses. An unknown variable fails too: add it here.
assert.equal(app.match(/\bfetch\(/g).length, 1, "app.js must only fetch in api()");
await ask("environments/sam-dev", { action: "deploy", repo: "shop", ref: "main" });
const w = { kind: "Deployment", name: "shop-web" };
const sample = { ns: "sam-dev", w, node: { name: "shop", job: { id: 1 } }, item: { name: "shop" }, at: { ns: "sam-dev" }, from: 0, body: undefined, encodeURIComponent };
sample.nsPath = (name, rest = "") => "environments/" + name + rest;
let calls = 0;
for (const { index } of app.matchAll(/(?<!function )\bapi\(/g)) {
  let end = index + 4;
  for (let depth = 1; depth; end++) depth += { "(": 1, ")": -1 }[app[end]] || 0;
  const args = app.slice(index + 4, end - 1);
  let path;
  try { [path] = vm.runInNewContext(`[${args}]`, sample); } catch (e) { assert.fail(`can't check api(${args}): ${e.message}`); }
  await ask(path);
  calls++;
}

// A service waits for the infra of its own repository, not for that of a neighbour.
await ask("environments/showcase", { action: "sleep" });
await ask("environments/showcase", { action: "wake" });
const waits = new Set();
await pass(60, async () => { const all = (await env("showcase")).workloads.filter(x => x.kind !== "PersistentVolumeClaim"); all.forEach(x => waits.add(x.queued)); return all.every(x => x.ready === 1); });
assert(waits.has("waits for opensearch") && waits.has("waits for postgres, redis"), [...waits].join());

// Every action: written out, or given to a helper such as run("sleep").
const helpers = [...app.matchAll(/const (\w+) = action =>/g)].map(m => m[1] + "\\(");
const actions = new Set([...app.matchAll(new RegExp(`(?:\\baction: |(?<!\\.)\\b(?:${helpers.join("|")}))"(\\w+)"`, "g"))].map(m => m[1]));
assert(calls > 5 && actions.size > 5, "found too few calls in app.js");
const last = ["destroy", "delete"];
for (const action of [...actions].filter(a => !last.includes(a)).concat(last.filter(a => actions.has(a)))) {
  await ask("environments/showcase", { action, owner: "sam", repo: "search", ref: "", workload: "search", confirm: action === "delete" ? "showcase" : "search" });
  await pass(90, async () => (await ask("jobs")).every(j => !j.running));
}

// The flows a visitor sees.
const apps = async () => (await env(ns)).workloads.filter(x => x.kind !== "PersistentVolumeClaim");
await ask("environments/" + ns, { action: "extend" });
assert((await ask("environments")).every(e => !e.deleteAt));
await ask("environments/" + ns, { action: "wake" });
const reasons = new Set();
await pass(60, async () => { const all = await apps(); all.forEach(x => reasons.add(x.queued)); return all.every(x => x.ready === 1); });
assert(reasons.has("waits for postgres"), [...reasons].join());
const { id } = await ask("environments/" + ns, { action: "deploy", repo: "orders", ref: "main" });
await pass(90, async () => !(await ask("jobs/" + id + "?from=0")).running);
assert.match((await ask("jobs/" + id + "?from=0")).text, /==> \S+ Done\n$/);
assert.deepEqual([(await env(ns)).deploys.orders.state, (await env(ns)).deploys.orders.applied], ["done", true]);
assert((await apps()).every(x => x.ready === 1));
// A second deploy of the same branch skips the wait, another branch does not.
for (const [ref, skips] of [["main", true], ["other", false]]) {
  const { id } = await ask("environments/" + ns, { action: "deploy", repo: "orders", ref });
  await pass(90, async () => !(await ask("jobs/" + id + "?from=0")).running);
  assert.equal((await ask("jobs/" + id + "?from=0")).text.includes("already run"), skips, ref);
}
console.log(`ok: ${calls} calls, ${actions.size} actions (${[...actions].join(", ")})`);
