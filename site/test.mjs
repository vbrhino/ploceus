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
const piece = (from, to) => { // a marker that moved would cut out almost nothing, or almost everything, without a word
  const at = app.indexOf(from), end = app.indexOf(to);
  assert(at >= 0 && end > at, `app.js has no piece from "${from}" to "${to}"`);
  return app.slice(at, end);
}, state = { jobs: [] }, model = vm.createContext({ state });
// What a part that is drawn anew keeps of who stands in it: with the pieces that draw a part, a check needs it.
const keeps = piece("/* A part that is drawn anew", "/* Signing in");
vm.runInContext(piece("function ago(", "function route(") + piece("/* Model", "/* Namespace page */"), model);
const node = name => model.tree("sam-dev").find(x => x.name === name), says = name => [node(name).status[1], ...node(name).children.map(c => c.status[1])].join(", ");
state.view = await env("sam-dev");
assert.equal(says("shop"), "Deploy failed, Running, Running");
assert.match(model.deployNews(node("shop")), /^The last deploy \(feature\/checkout \w{7}\) failed 20 minutes ago: deploy command "Apply".*\nThe version below/);
const since = minutes => new Date(now - minutes * 60e3).toISOString(); // the last deploy of orders started 3 hours ago
// What the page makes of an instant: en-GB words in the zone of whoever reads it. A date written here is wrong on a
// machine that reads the same instant as another day, which is every machine west of UTC-3 and east of UTC+5:16.
const monthName = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
const dayOf = (stamp, year = false) => { const d = new Date(stamp); return `${d.getDate()} ${monthName[d.getMonth()]}${year ? ` ${d.getFullYear()}` : ""}`; };
const momentOf = stamp => { const d = new Date(stamp); return `${dayOf(stamp)}, ${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`; };
state.jobs = [{ repo: "orders", ns: "sam-dev", kind: "deploy", running: false, failed: true, began: true, started: since(240) }];
assert.equal(node("orders").status[1], "On a laptop"); // a deploy from elsewhere came after the failed one of this UI
// Catches: a service that runs on a laptop no longer saying so in the environment.
assert.equal(model.workloadStatus({ kind: "Deployment", laptop: "on laptop since then", wanted: 0, trouble: { state: "" } })[1], "On a laptop");
state.jobs[0].started = since(1);
assert.equal(node("orders").status[1], "Failed"); // a failed job hides behind an older success
Object.assign(state.jobs[0], { began: false, started: since(240) });
assert.equal(node("orders").status[1], "Failed"); // one that failed before it began is nowhere else
state.view.deploys.search = { ...state.view.deploys.shop, state: "unfinished" };
assert.equal(says("search"), "Deploy unfinished"); // never deployed before
Object.assign(state.view.deploys.search, { state: "failed", applied: true });
assert.equal(says("search"), "Not fully removed"); // applied, and no record of what runs
assert.match(model.deployNews({ ...node("shop"), deploy: { ...node("shop").deploy, applied: true } }), /was applied, but ended with an error [^\n]*$/);
for (const w of state.view.workloads) if (w.repo === "shop") w.asleep = true;
assert.equal(says("shop"), "Sleeping, Sleeping, Sleeping"); // the detail still tells of the failure
// Catches: a page that reads "Deploying" while it waits or stops, or doesn't say who started or cancelled it, or why a
// removal failed; and a removal that failed long ago standing over a deploy that came after it.
const started = { repo: "shop", ns: "sam-dev", kind: "deploy", running: true, failed: false, began: true, started: since(1), by: "alice" };
const reads = job => { state.jobs = [{ ...started, ...job }]; return [node("shop").status[1], model.jobNews(node("shop").job)].join("|"); };
assert.equal(reads({}), "Deploying|Deploying, by alice.");
assert.equal(reads({ waiting: "waits for 2 other deploys" }), "Waiting|Waits for 2 other deploys.");
assert.equal(reads({ cancelled: true, cancelledBy: "bea" }), "Stopping|Stopping after this step. Cancelled by bea.");
assert.equal(reads({ running: false, failed: true, cancelled: true, cancelledBy: "bea", began: false }), "Cancelled|Cancelled by bea.");
const removal = { kind: "destroy", began: false, running: false, failed: true, reason: "a finalizer holds it" };
assert.equal(reads({ ...removal, started: since(1) }), "Failed|Removing it failed: a finalizer holds it");
assert.doesNotMatch(reads({ ...removal, started: since(60 * 48) }), /Failed\|/);
state.jobs = [];

assert.equal(says("payments"), "Deploy failed, Crashing");
assert.match(model.deployNews(node("payments")), /was applied, but .*exit code 1\nKubernetes keeps trying/);
// Catches: "Kubernetes keeps trying" while everything sleeps and nothing is tried.
const awake = state.view;
state.view = { ...awake, workloads: awake.workloads.map(w => w.name === "payments" ? { ...w, asleep: true, wanted: 0 } : w) };
assert.equal(says("payments"), "Sleeping, Sleeping");
assert.doesNotMatch(model.deployNews(node("payments")), /Kubernetes/);
// Catches: "Kubernetes keeps trying" for a service that runs on a laptop.
state.view = { ...awake, workloads: awake.workloads.map(w => w.name === "payments" ? { ...w, wanted: 1, laptop: "on a laptop" } : w) };
assert.doesNotMatch(model.deployNews(node("payments")), /Kubernetes/);
state.view = awake;
const part = (name, reason) => ({ name, w: { trouble: { reason } } });
assert.equal(model.causes({ children: [part("web", "web-1 crashed"), part("api", "exceeded quota")] }).join(), "web-1 crashed,api: exceeded quota"); // which part?
assert.equal(model.causes(part("api", "exceeded quota")).join(), "exceeded quota");
const status = (kind, trouble) => model.workloadStatus({ kind, ready: 1, wanted: 1, phase: "Running", trouble }).join();
const cause = (kind, trouble) => status(kind, trouble).split(",")[1];
assert.equal(cause("Deployment", { state: "Can't start", reason: "x" }), "Can't start"); // the old version still serves
assert.equal(status("Job", { state: "Crashing", reason: "x" }), "bad,Crashing"); // a job that crashes reads Running
assert.equal(status("Deployment", { state: "Can't start", reason: "x" }), "bad,Can't start"); // broken shown like starting
assert.equal(status("Deployment", { state: "No node", reason: "x" }), "wait,No node"); // waiting shown as broken
assert.equal(model.workloadStatus({ kind: "Job", phase: "Failed", trouble: { state: "Crashing", reason: "x" } })[1], "Failed");
// A broken part shows on its group, when no deploy has news.
const broken = { state: "Crashing", reason: "x" }, healthy = state.view;
state.view = { ...healthy, deploys: {}, workloads: healthy.workloads.map(w => ["shop-api", "redis"].includes(w.name) ? { ...w, asleep: false, ready: 1, wanted: 1, trouble: broken } : w) };
for (const name of ["shop", "Infra"]) assert.equal(node(name).status.join(), "bad,Has a problem", name);
state.view = healthy;

// The page of a repository shows why its parts don't run, also when only the reason changed.
// What stands under an element, and which of them a simple selector of the page names.
const beneath = e => [e, ...(e.children || []).filter(c => c && typeof c === "object").flatMap(beneath)];
const fits = (e, sel) => sel.split(",").some(s => s[0] === "." ? (e.className || "").split(" ").includes(s.slice(1)) : e.tag === s);
const tookFocus = []; // what the page last took the focus to
const element = (tag, props = {}, ...children) => {
  const e = { tag, ...props, children: children.flat().filter(Boolean) };
  const born = all => all.flat().filter(Boolean).map(c => { if (c && typeof c === "object") c.parent = e; return c; });
  e.children = born(e.children);
  e.replaceChildren = (...all) => { e.children = born(all); };
  e.append = (...all) => { e.children.push(...born(all)); };
  e.prepend = (...all) => { e.children.unshift(...born(all)); };
  e.setAttribute = (key, value) => { e[key] = value; };
  e.getAttribute = key => e[key]; // what the page wrote with setAttribute, as a browser reads it back
  e.contains = node => beneath(e).includes(node);
  e.querySelectorAll = sel => beneath(e).slice(1).filter(m => fits(m, sel));
  e.querySelector = sel => e.querySelectorAll(sel)[0] || null;
  e.focus = () => { if (!e.disabled) tookFocus.push(e); }; // as in a browser, a disabled one takes nothing
  e.select = () => { e.selectionStart = 0; e.selectionEnd = (e.value || "").length; }; // what a field with the text selected says
  e.setSelectionRange = (from, to) => { e.selectionStart = from; e.selectionEnd = to; };
  e.addEventListener = (what, at) => { (e.heard ||= {})[what] = at; };
  e.closest = selector => (e.className || "").split(" ").includes(selector.replace(/^\./, "")) ? e : e.parent?.closest?.(selector) || null;
  e.style = {}; // the page writes where a menu hangs
  e.getBoundingClientRect = () => e.rect || { left: 0, top: 0, right: 0, bottom: 0, width: 0, height: 0 }; // no layout: a check says where it stands
  e.remove = () => { const i = (e.parent?.children || []).indexOf(e); if (i >= 0) e.parent.children.splice(i, 1); };
  e.after = node => { const p = e.parent; if (!p) return; p.children.splice(p.children.indexOf(e) + 1, 0, node); node.parent = p; }; // the menu a button opens stands next to it
  return e;
}, box = element("article");
Object.assign(box, { replaceChildren: (...all) => { box.children = all; }, querySelector: () => null, dataset: {} });
Object.assign(model, { el: element, $: () => box, route: () => ({ key: "env/shop" }), badge: () => "", button: () => "", icon: name => element("svg", { name }), guarded: f => f, deployLogs: async () => {}, document: {} });
// What the page keeps in this browser: what it holds, and a way to say it can't be read or written at all.
const store = { data: new Map(), blocked: false, get(k) { if (this.blocked) throw new Error("blocked"); return this.data.has(k) ? this.data.get(k) : null }, set(k, v) { if (this.blocked) throw new Error("blocked"); this.data.set(k, String(v)) }, keys: () => [...store.data.keys()] };
model.localStorage = { getItem: k => store.get(k), setItem: (k, v) => store.set(k, v) };
Object.assign(state, { items: [], envs: [], tab: "logs" });
vm.runInContext(keeps + piece("/* Detail panel */", "async function showText"), model);
const whys = () => { model.detail("sam-dev"); return box.children.filter(c => c?.className === "why").map(c => c.textContent); };
const api = state.view.workloads.find(w => w.name === "shop-api");
for (const reason of ["shop-api-1 crashed", "shop-api-1 has no node"]) {
  api.trouble = { state: "Crashing", reason };
  assert.equal(whys().at(-1), reason); // no cause on the page, or one that is stale
}
// Catches: the page not showing which service lacks a probe, in the tree or in its detail, or marking one that has it.
const texts = e => typeof e === "string" ? [e] : [e.textContent, ...e.children.flatMap(texts)].filter(Boolean);
Object.assign(model, { document: {}, dot: () => "", workloadLogs: async () => {} });
Object.assign(state, { filter: "" });
vm.runInContext(piece("function drawTree(", "/* The menu under"), model);
for (const [name, marked] of [["orders-worker", true], ["redis", false]]) {
  model.route = () => ({ key: "Deployment/" + name });
  model.drawTree("sam-dev");
  const row = texts(box).join("|");
  assert.equal(row.includes(name + "|Deployment, no probe"), marked, row);
  model.detail("sam-dev");
  const page = texts(box).join("|");
  assert.equal(page.includes("Readiness"), marked, page);
  assert.equal(page.includes(`Readiness|No readiness probe on container ${name}: `) && page.includes("Add a readinessProbe."), marked, page);
}
// Catches: the panel of a run not saying that an agent started it, or saying so of a run of a person.
const { route } = model, { runs } = state.view;
model.runLogs = async () => {};
for (const [who, says] of [[{ by: "sam" }, "sam (not checked)"], [{ by: "sam", agent: true }, "sam, through an agent (not checked)"], [{ by: "", agent: true }, "an agent (not checked)"]]) {
  const run = { id: "0a1b2c3d", job: "run-probe", command: "make", state: "ended", started: "", ended: "", why: "", ...who };
  state.view.runs = [run];
  model.route = () => ({ key: "run/0a1b2c3d" });
  model.detail.shown = "";
  model.detail("sam-dev");
  assert(texts(box).join("|").includes(`Started by|${says}`), texts(box).join("|"));
}
// The two runs of the demo: one of them through an agent.
state.view.runs = runs;
for (const [id, says] of [["7d4f6a8b", "sam, through an agent (not checked)"], ["5a1e2b3c", "sam (not checked)"]]) {
  model.route = () => ({ key: "run/" + id });
  model.detail.shown = "";
  model.detail("sam-dev");
  assert(texts(box).join("|").includes(`Started by|${says}`), texts(box).join("|"));
}
Object.assign(model, { route });
// Catches: the panel of a run not saying how its tests went, counting what it doesn't show wrong, or reading a name as HTML.
const testsShown = tests => {
  state.view.runs = [{ id: "0a1b2c3d", job: "run-probe", command: "make", state: "ended", started: "", ended: "", why: "", by: "sam", tests }];
  model.route = () => ({ key: "run/0a1b2c3d" });
  model.detail.shown = "";
  model.detail("sam-dev");
  const at = box.children.findIndex(c => c?.className === "why" || c?.className === "why ok");
  assert(at < 0 || at < box.children.findIndex(c => c?.className === "tabs"), "not above the log");
  return at < 0 ? "" : texts(box.children[at]).join("|");
};
const img = "<img src=x onerror=alert(1)>", failure = { suite: "cart", name: img, why: "boom" };
assert.equal(testsShown({ ran: 120, failed: 1, skipped: 1, failures: [failure] }), `120 tests, 1 failed, 1 skipped|cart ${img}|\nboom`);
assert.equal(testsShown({ ran: 120, failed: 3, skipped: 0, failures: [failure] }), `120 tests, 3 failed, 0 skipped|cart ${img}|\nboom|and 2 more; the reports say which`);
assert.equal(testsShown({ ran: 1, failed: 0, skipped: 0, failures: [] }), "1 test, 0 failed, 0 skipped");
assert(box.children.some(c => c?.className === "why ok"));
assert.equal(testsShown({ ran: 1, failed: 0, skipped: 0, partial: true, failures: [] }), "1 test, 0 failed, 0 skipped|Not every report was read, so more tests can have failed.");
assert(!box.children.some(c => c?.className === "why ok"), "a part of the reports shown as good");
assert.equal(testsShown(undefined), "");
// The run of the demo that failed says which test did.
state.view.runs = runs;
model.route = () => ({ key: "run/7d4f6a8b" });
model.detail.shown = "";
model.detail("sam-dev");
assert(texts(box).join("|").includes("12 tests, 1 failed, 1 skipped|cart adds an item"), texts(box).join("|"));
// Catches: a running deploy without a button to cancel it, one that is offered twice, and a question whose answer doesn't
// cancel the job on the page.
const buttons = [], asks = [];
model.route = () => ({ key: "env/shop" });
Object.assign(model, { button: (text, _, onclick) => { buttons.push({ text, onclick }); return text; }, act: async (ns, body) => asks.push([ns, body]),
  dialog: (title, submit, onsubmit) => asks.push([title, onsubmit()]) });
vm.runInContext(piece("function cancelDialog(", "function deleteDialog("), model);
const cancels = job => { state.jobs = [{ ...started, id: "7", ...job }]; buttons.length = 0; model.detail.shown = ""; model.detail("sam-dev"); return buttons.filter(b => b.text === "Cancel"); };
assert.equal(cancels({ running: false }).length + cancels({ cancelled: true }).length, 0);
cancels({ uid: "u7" })[0].onclick();
await 0;
assert.deepEqual(asks.map(a => a[0]).sort(), ["Stop deploying shop?", "sam-dev"]);
assert.equal(JSON.stringify(asks.find(a => a[0] === "sam-dev")[1]), '{"action":"cancel","job":"7","uid":"u7"}');
Object.assign(model, { button: () => "" });
state.jobs = [];
// Catches: the server's page saying that this machine has no log, and a page that stops at a job that was deleted.
const logged = async (cluster, job, answer) => {
  const shownIn = { replaceChildren: (...all) => { shownIn.box = all.at(-1); } };
  const scope = vm.createContext({ state: { cluster, jobs: [] }, steps: model.steps, took: model.took, nsPath: (ns, path) => ns + path, refresh: async () => {}, fail: () => {},
    el: element, sentence: t => t, api: answer, setTimeout: next => next() });
  vm.runInContext(piece("const noLog", "async function workloadLogs"), scope);
  await scope.deployLogs(shownIn, "sam-dev", { name: "shop", job }, () => true);
  return texts(shownIn.box).join("|");
};
vm.runInContext(piece("// A deploy log is a list of steps", "const noLog"), model);
model.took = vm.runInContext("took", model);
const elsewhere = "No log of this deploy here: it ran on another machine, it was cancelled before it started, or its log is no longer kept.";
assert.equal(await logged(true, undefined, async () => ({ output: "" })), elsewhere);
assert.equal(await logged(false, undefined, async () => ({ output: "" })), "No deploy log on this machine.");
assert.equal(await logged(true, { id: "d" }, async () => { throw Object.assign(new Error("no"), { status: 404 }); }), elsewhere);
// Catches: a deploy that was cancelled while it waits, whose Job and log are gone, explained only as one that ran elsewhere.
const noJobHere = async p => p.startsWith("jobs/") ? Promise.reject(Object.assign(new Error("no"), { status: 404 })) : { output: "" };
for (const job of [undefined, { id: "d" }]) assert.match(await logged(true, job, noJobHere), /cancelled before it started/);

// Catches: the sentence or the red border staying when the parts recover while the deploy still reads failed.
model.route = () => ({ key: "env/shop" });
state.view = { ...healthy, deploys: { shop: { ...healthy.deploys.shop, state: "failed", applied: true } } };
const shopApi = state.view.workloads.find(w => w.name === "shop-api");
for (const w of state.view.workloads) if (w.repo === "shop") Object.assign(w, { asleep: false, wanted: 1, ready: 1, trouble: { state: "", reason: "" } });
shopApi.ready = 0;
const lines = () => { model.detail("sam-dev"); return box.children.filter(c => c?.className?.startsWith("why")).map(c => [c.className, c.textContent.includes("Kubernetes keeps trying")].join()); };
assert.deepEqual(lines(), ["why,true"]);
shopApi.ready = 1;
assert.deepEqual(lines(), ["why,false"]);

// Catches: a demo that never recovers, a recovery that no longer names the failure, or no sign of the restarts.
now += 2 * 60e3;
state.view = await env("sam-dev");
assert.equal(state.view.workloads.find(w => w.name === "payments").trouble.state, ""); // the demo crashes for ever
assert.equal(says("payments"), "Recovered, Running");
assert.match(model.deployNews(node("payments")), /^It runs now, though .* ended with an error \d+ minutes ago: .*exit code 1$/);
model.route = () => ({ key: "env/payments" });
assert.deepEqual(lines(), ["why ok,false"]);
// Catches: a green "Recovered" over a part of the repository that failed.
const recovered = state.view;
state.view = { ...recovered, workloads: [...recovered.workloads, { ...recovered.workloads.find(w => w.name === "payments"), name: "seed", kind: "Job", phase: "Failed" }] };
assert.equal(says("payments"), "Deploy failed, Running, Failed");
assert.deepEqual(lines(), ["why,false"]);
state.view = recovered;
model.route = () => ({ key: "Deployment/payments" });
model.detail("sam-dev");
assert(texts(box).join("|").includes("Restarted|6 times, last after exit code 1"), texts(box).join("|"));

vm.runInContext(piece("const panelHead", "function emptyPage()"), model);
Object.assign(model, { button: (text, _, onclick, props = {}) => ({ textContent: text, ...props, children: [] }), searchBox: () => element("div"), closePanel: () => {} });
model.route = () => ({ key: "env/shop", ns: "sam-dev" });
Object.assign(state, { cluster: true, noDeploys: true, view: healthy });
const redrawn = () => { model.detail.shown = ""; model.detail("sam-dev"); return texts(box); };
assert(!redrawn().includes("Remove"), texts(box).join("|"));
Object.assign(state, { cluster: false, noDeploys: false, view: healthy });
assert(redrawn().includes("Remove"), "the laptop keeps Remove"); // or the check above proves nothing
// Catches: the catalog of the server not shown, an entry without its reason, or a button that deploys what the server
// can't in the environment the panel was opened for, there or on the page of a repository that the catalog names.
const listed = { name: "shop", description: "", needs: [], repository: "https://git.example/team/shop", branch: "main", blocker: "" };
Object.assign(state, { cluster: true, noDeploys: true, items: [listed, { ...listed, name: "typo", repository: "", branch: "", blocker: "the entry can't be read" }] });
vm.runInContext(piece("/* The catalog, and what it can go into", "/* Values that somebody else"), model);
model.deployAway = ns => "ploceus deploy <folder> -n " + ns;
Object.assign(model, { api: () => new Promise(() => {}), fail: () => {} }); // what the panel reads again is checked below
const panelOf = (at, repo = "", ref = "") => vm.runInContext(
  `workspace = { ns: ${JSON.stringify(at)}, repo: ${JSON.stringify(repo)}, ref: ${JSON.stringify(ref)} }; panels.workspace()`, model);
const words = panelOf("sam-dev").flatMap(texts).join("|");
assert(words.includes("Workspace: sam-dev") && words.includes("Deploy a repo") && words.includes(listed.repository) && words.includes("Branch: main") && words.includes("the entry can't be read"), words);
// Catches: a "Deploy" for what this environment can't take, and nothing words of why nothing can be deployed at all.
assert(!/\|Deploy(\||$)/.test(words) && words.includes("ploceus deploy <folder> -n sam-dev"), words);
assert(!redrawn().includes("Deploy again"), texts(box).join("|"));
// The panel by app.js itself: the list, the row that opens, and what a deploy sends.
const made = [], scrolled = [], panelAsked = [], closedBy = [], sends = [], jumps = [];
const recordAct = async (ns, body) => sends.push([ns, body.repo, body.ref, body.repository]); // what a deploy takes with it
const before = { el: model.el, $: model.$, route: model.route, button: model.button, searchBox: model.searchBox, api: model.api, act: model.act, go: model.go, refresh: model.refresh, closePanel: model.closePanel, fail: model.fail };
Object.assign(model, {
  api: path => { panelAsked.push(path); return new Promise(() => {}); },
  el: (tag, props, ...children) => { const e = Object.assign(element(tag, props, ...children), { tagName: tag, scrollIntoView: () => scrolled.push(e) }); made.push(e); return e; },
  button: (textContent, _, onclick, props = {}) => Object.assign(element("button", { textContent, ...props }), { onclick }),
  searchBox: (_, oninput) => element("div", { className: "search" }, element("input", { oninput: e => oninput(e.target.value.trim().toLowerCase()) })),
  act: recordAct,
  go: (ns, key) => jumps.push([ns, key]), refresh: async () => {}, closePanel: () => closedBy.push("panel"), fail: () => {},
});
const openAt = (at, repo = "", ref = "") => {
  made.length = 0;
  box.dataset.panel = "workspace"; // as openPanel leaves it
  const nodes = panelOf(at, repo, ref), list = made.find(e => e.className === "list");
  const row = name => list.children.find(c => texts(c)[0] === name);
  const press = (name, what) => beneath(row(name)).find(e => e.tag === "button" && (e["aria-label"] === what || e.textContent === what))?.onclick;
  const api = {
    nodes, list, row,
    all: () => nodes.flatMap(texts),
    offered: () => list.children.filter(c => beneath(c).some(e => e.tag === "button" && e["aria-label"] === "Deploy " + texts(c)[0])).map(c => texts(c)[0]),
    open: () => list.children.filter(c => c.className.includes("open")).map(c => texts(c)[0]),
    why: () => nodes.flatMap(beneath).filter(n => n.className === "why" && !n.hidden).map(n => n.textContent).join("|"),
    deploy: name => press(name, "Deploy " + name), cancel: name => press(name, "Cancel"),
    form: () => beneath(list).find(e => e.tag === "form"),
    // the version at rest is a button with a pencil; while it is changed, it is a field in the same place
    at: () => beneath(list).find(e => e.className === "branch"),
    said: () => { const b = api.at(); return b && texts(b).join("") }, // what the button at rest has written on it
    field: () => beneath(list).find(e => e.tag === "input" && e["aria-label"] === "Branch or commit"),
    main: () => beneath(list).find(e => e.tag === "button" && (e["aria-label"] || "").startsWith("Use ")),
    change: () => api.at()?.onclick, type: what => { const f = api.field(); f.value = what; f.oninput({ target: f }) }, useMain: () => api.main()?.onclick,
    escape: () => vm.runInContext("workspace.escape()", model),
    send: async () => { const f = beneath(list).find(e => e.tag === "form"); return f.onsubmit({ preventDefault() {}, currentTarget: { querySelector: () => beneath(f).find(e => e.tag === "button" && e.type === "submit") } }); },
    refused: () => beneath(list).find(e => e.role === "alert"),
    redraw: () => vm.runInContext("drawWorkspace()", model),
    focus: () => vm.runInContext("workspace.wanted()", model),
  };
  return api;
};
const environment = (name, team, more) => ({ name, team, may: ["change"], ...more }), repository = (name, ...teams) => ({ ...listed, name, teams });
state.noDeploys = false;
const envsOfBefore = state.envs;
state.envs = [environment("sam-dev", "blue")];
listed.teams = ["blue"];
let p = openAt("sam-dev", "shop");
assert.deepEqual(panelAsked, ["catalog", "catalog/organisations"]);
// Catches: the panel of the server asking for a list of branches, which nothing has, or sending no version at all.
assert.equal(p.said(), "main", "the branch of the catalog, in the row that Deploy again named");
assert.deepEqual(p.open(), ["shop"]);
// Catches: the panel offering what only another team may deploy, or a "Deploy" that jumps to another environment.
state.envs = [environment("sam-dev", "blue"), environment("green-dev", "green"), environment("old-dev", undefined), environment("red-dev", "<b>red</b>")];
state.items = [repository("ours", "blue"), repository("everybodys", "all"), repository("theirs", "green")];
assert.deepEqual(openAt("green-dev").offered(), ["everybodys", "theirs"]); // or the check below proves nothing
p = openAt("sam-dev");
assert.deepEqual(p.offered(), ["ours", "everybodys"]);
assert(p.all().includes("Not for team blue."), p.all().join("|")); // a repository of another team says so in its row
scrolled.length = 0, tookFocus.length = 0;
p.deploy("ours")();
assert.deepEqual([p.open(), p.offered()], [["ours"], ["everybodys"]], "choosing a repo opens its row in the list, with no second Deploy");
assert.deepEqual([scrolled, tookFocus.at(-1)], [[p.row("ours")], p.at()], "and its version is brought into sight with the focus");
assert.equal(p.said(), "main");
assert.equal(p.main().hidden, true, "the branch of the catalog stands here, so there is no button for it");
p.cancel("ours")();
assert.deepEqual([p.open(), p.offered()], [[], ["ours", "everybodys"]], "Cancel closes the row again");
// Catches: a deploy without the address that the row showed, or with that of the repository of another team.
state.items = [{ ...repository("shop", "green"), repository: "https://git.example/green/shop" }, { ...repository("shop", "blue"), repository: "https://git.example/blue/shop" }];
p = openAt("sam-dev", "shop");
p.change()(); // the pencil: the button becomes a field with the whole name in it
assert.deepEqual([p.field().value, p.field().selectionStart, p.field().selectionEnd], ["main", 0, 4], "and the branch that stood there is selected");
p.type("feature/checkout"); // what was typed, not the branch of the catalog
await p.send();
assert.deepEqual(sends, [["sam-dev", "shop", "feature/checkout", "https://git.example/blue/shop"]]);
assert.deepEqual([jumps, closedBy], [[["sam-dev", "env/shop"]], ["panel"]], "the panel closes and the logs of that repo stand open");
// Catches: a row that fills in nothing but the branch of the catalog, so the same version is typed in again and again.
assert.equal(openAt("sam-dev", "shop").said(), "feature/checkout", "the row fills in what went last time, in this browser");
store.data.clear(); // the tests below start from the catalog again
// Catches: the deploy using route().ns at the click: the panel of a, then b on screen, and nothing goes to either.
{
  const page = vm.createContext({ state: { filter: "" }, workspace: { ns: "a" }, el: element, searchBox: () => element("div"), drawPage: () => {}, spot: {},
    detail: Object.assign(() => {}, { shown: "" }), drawActions: () => {}, drawHead: () => {}, drawTrouble: () => {}, drawEnding: () => {}, drawWake: () => {}, drawTree: () => {}, redrawConnect: () => {},
    drawWorkspace: () => {}, closePanel: () => closedBy.push("closed") });
  Object.assign(page, { $: id => page.spot[id] ||= Object.assign(element("div"), { dataset: {} }) });
  vm.runInContext(piece("/* Namespace page */", "function drawActions("), page);
  page.$("drawer").dataset.panel = "workspace";
  closedBy.length = 0;
  page.namespacePage("a");
  assert.deepEqual(closedBy, [], "the panel of a stays while a is on the page");
  page.namespacePage("b");
  assert.deepEqual(closedBy, ["closed"], "another environment on the page closes the panel, with what was typed in it");
}
sends.length = 0; jumps.length = 0; closedBy.length = 0;
model.route = () => ({ page: "ns", ns: "other", key: "" });
state.envs = [...state.envs, environment("other", "blue")];
p = openAt("sam-dev", "shop");
await p.send();
assert.deepEqual(sends, [["sam-dev", "shop", "main", "https://git.example/blue/shop"]], "every action uses the environment the panel was opened for");
model.route = before.route;
state.envs = state.envs.filter(e => e.name !== "other");
// Catches: an empty panel without a word on why and who changes that, or a name of a team read as markup.
state.items = [repository("theirs", "green")];
assert.match(openAt("red-dev").why(), /none ready for team <b>red<\/b>\. A cluster admin names the teams/);
assert.match(openAt("old-dev").why(), /only into environments of a team.*ploceus deploy <folder> -n old-dev$/);
assert.equal(openAt("green-dev").why(), "", "there is something this environment can deploy");
assert(made.every(e => !("innerHTML" in e)));
// Catches: a blocked repository, or the reason the catalog gives for it, gone from the list.
state.items = [repository("ours", "blue"), { ...repository("legacy", "blue"), blocker: "ploceus.yaml has no deploy section" }];
p = openAt("sam-dev");
assert(p.all().includes("ploceus.yaml has no deploy section") && p.offered().join() === "ours", p.all().join("|"));
// Catches: the teams of a repository shown to who is no global admin.
state.items = [repository("theirs", "green", "<b>red</b>")];
state.me = { admin: false };
assert(!openAt("sam-dev").all().some(t => t.startsWith("Teams:")));
state.me = { admin: true };
assert(openAt("sam-dev").all().includes("Teams: green, <b>red</b>"));
// Catches: a poll that draws the open row anew, and with it the version that was typed in it.
state.envs = [environment("sam-dev", "green")];
state.items = [repository("ours", "all")];
p = openAt("sam-dev", "ours");
const untouched = p.list.children[0];
p.redraw();
assert.equal(p.list.children[0], untouched, "a poll that changes nothing draws nothing anew");
p.change()();
p.type("typed");
state.envs = [environment("sam-dev", "blue")]; // what decides about the buttons did change: the list is drawn again
p.redraw();
assert.deepEqual(p.open(), ["ours"]);
assert.equal(p.field().value, "typed", "and the version that was typed stands there still");
assert.equal(p.at(), undefined, "the row is a field still: a poll doesn't make it a button again");
// Catches: a refused deploy that closes the panel, loses the version, or says nothing where the row stands.
model.act = async () => { throw Object.assign(new Error("the entry can't be read"), { status: 400 }); };
closedBy.length = 0;
p = openAt("sam-dev", "ours");
p.change()();
p.type("typed");
await p.send();
assert.deepEqual([closedBy.length, p.field().value, p.refused().textContent, p.refused().hidden], [0, "typed", "the entry can't be read", false]);
assert.equal(p.main().textContent, "main", "and the branch of the catalog is one click away from what was typed");
// Catches: "Deploy" still offered when the environment closes while its panel stands open.
state.envs = [environment("sam-dev", "blue", { closed: true })];
p.redraw();
assert.deepEqual([p.open(), p.offered(), p.why()], [[], [], "It is closed."], "the open row goes with the Deploy it can no longer send");
state.envs = [environment("sam-dev", "blue")];
// Catches: a row that "Deploy again" opens standing outside the sight of the panel, or without the focus.
scrolled.length = 0, tookFocus.length = 0;
p = openAt("sam-dev", "ours");
p.focus();
assert.deepEqual([scrolled, tookFocus.at(-1)], [[p.row("ours")], p.at()], "the row is brought into sight and its version has the focus");
// Catches: the panel on a laptop offering a working copy, or asking for branches that nothing has.
Object.assign(state, { cluster: false, noDeploys: false });
store.data.clear();
model.act = recordAct; // the row of tests above left a refusal behind
panelAsked.length = 0;
state.items = [repository("ours", "all")];
p = openAt("sam-dev", "ours");
assert.deepEqual(panelAsked, [], "a laptop reads no catalog");
assert.equal(p.said(), "main", "and its row stands with a branch like any other");
assert(!beneath(p.row("ours")).some(e => e.tag === "select"), "there is no working copy to choose");
// Catches: a laptop that deploys nothing, or the branch of the catalog where a version was named.
sends.length = 0;
p = openAt("sam-dev", "ours", "feature/x");
await p.send();
assert.deepEqual(sends, [["sam-dev", "ours", "feature/x", undefined]], "the version Deploy again named goes, with no address");
store.data.clear(); // the next row starts from the catalog again
p = openAt("sam-dev", "ours");
await p.send();
assert.deepEqual(sends.at(-1), ["sam-dev", "ours", "main", undefined], "and the branch of the catalog when nothing was named");
// Catches: the version of "Deploy again" filled in at another repository too, which would deploy the wrong one there.
store.data.clear();
state.items = [repository("ours", "all"), repository("everybodys", "all")];
p = openAt("sam-dev", "ours", "feature/x");
p.deploy("everybodys")();
assert.equal(p.said(), "main", "another repository has its own branch");
// Catches: "Deploy again" on the server filling in the branch of the catalog instead of the version that ran.
state.cluster = true;
state.envs = [environment("sam-dev", "blue"), environment("other", "blue")];
model.api = () => new Promise(() => {});
p = openAt("sam-dev", "ours", "v1");
assert.equal(p.said(), "v1");
p.deploy("everybodys")();
assert.equal(p.said(), "main", "another repository has its own branch");
{
  // Catches: an answer to a deploy taken for the row or the panel that stands by then: a refusal nobody hears, one in the
  // row of another repository, or the panel of another environment closed and left.
  const heard = [];
  model.fail = e => { if (e) heard.push(e.message); };
  let answer;
  model.act = () => new Promise((resolve, reject) => { answer = { resolve, reject }; });
  const meanwhile = async (then, refused = true) => {
    heard.length = 0, closedBy.length = 0, jumps.length = 0;
    const panel = openAt("sam-dev", "ours"), sent = panel.send(), row = panel.refused();
    const now = then(panel) || panel;
    answer[refused ? "reject" : "resolve"](refused ? new Error("no room") : {});
    await sent;
    return { panel: now, row };
  };
  for (const [what, then] of [["the panel was closed", () => { delete box.dataset.panel; }],
    ["the row was closed", panel => panel.cancel("ours")()],
    ["a search hides the row", panel => beneath(panel.nodes.flatMap(beneath).find(n => n.className === "search")).find(e => e.tag === "input").oninput({ target: { value: "body" } })]]) {
    const { row } = await meanwhile(then);
    assert.deepEqual([heard, row.textContent, closedBy, jumps], [["no room"], "", [], []], what);
  }
  // The catalog that answers meanwhile no longer has the repository, and with it goes its row.
  {
    const items = state.items, asking = model.api;
    let arrive;
    const catalog = new Promise(resolve => { arrive = resolve; });
    model.api = path => path === "catalog" ? catalog : new Promise(() => {});
    heard.length = 0, closedBy.length = 0, jumps.length = 0;
    const dropped = openAt("sam-dev", "ours"), sent = dropped.send();
    arrive([]);
    await new Promise(next => setTimeout(next, 0));
    answer.reject(new Error("no room"));
    await sent;
    assert.deepEqual([dropped.list.children.length, heard, closedBy, jumps], [0, ["no room"], [], []], "the catalog dropped the repository");
    state.items = items, model.api = asking;
  }
  const { panel: other } = await meanwhile(panel => panel.deploy("everybodys")());
  assert.deepEqual([heard, other.open(), other.refused().textContent || "", other.refused().hidden], [["no room"], ["everybodys"], "", true], "another row was chosen");
  await meanwhile(() => openAt("other", "ours"), false);
  assert.deepEqual([closedBy, jumps, heard], [[], [], []], "the panel of another environment stays, and so does the page");
  await meanwhile(() => { delete box.dataset.panel; }, false);
  assert.deepEqual([closedBy, jumps], [[], []], "a closed panel takes nobody anywhere");
  // Catches: the catalog answering after the panel is gone, and the bar saying that "null" can't be read;
  // or a row that the late catalog opens without bringing it into sight with the focus.
  const forgotten = () => { delete box.dataset.panel; vm.runInContext("workspace = null", model); };
  const late = () => { let answerNow; return [new Promise(resolve => { answerNow = resolve; }), v => answerNow(v)]; };
  for (const closed of [false, true]) {
    const [catalog, arrive] = late();
    model.api = path => path === "catalog" ? catalog : new Promise(() => {});
    state.items = [];
    heard.length = 0, scrolled.length = 0, tookFocus.length = 0;
    p = openAt("sam-dev", "ours");
    if (closed) forgotten();
    arrive([repository("ours", "all")]);
    await new Promise(next => setTimeout(next, 0));
    assert.deepEqual(heard, []);
    assert.deepEqual([scrolled, tookFocus], closed ? [[], []] : [[p.row("ours")], [p.at()]]);
  }
  {
    // The version at rest and the field that changes it: the same place, the whole name in its title, Escape back to rest,
    // and the branch of the catalog one click away.
    store.data.clear();
    Object.assign(state, { cluster: true, noDeploys: false, me: { login: "ada", admin: true } });
    model.api = () => new Promise(() => {});
    model.act = recordAct;
    state.envs = [environment("sam-dev", "blue")];
    const long = "feature/checkout-that-goes-on-for-a-while";
    state.items = [repository("ours", "blue"), { ...repository("away", "blue"), branch: long }, { ...repository("plain", "blue"), branch: "" }];
    p = openAt("sam-dev");
    p.deploy("away")();
    assert.equal(p.said(), long, "the branch of the catalog stands in the row, however long it is");
    assert.equal(p.at().title, long, "and its whole name stands in the title of the button");
    assert.equal(p.at()["aria-label"], `Branch or commit, ${long}, change`, "with a name for a screen reader");
    assert(beneath(p.at()).some(e => e.tag === "svg" && e.name === "pencil"), "and a pencil says that it can be changed");
    assert.deepEqual([p.at().type, p.main().type], ["button", "button"], "neither sends the form of the row by itself");
    assert.equal(p.main().hidden, true, "with nothing else filled in, the button of the branch is out of the way");
    // Catches: the button of the branch away from the branch, down among "Cancel" and "Deploy", or inside the label.
    const [beside] = p.form().children;
    assert.deepEqual([beside.className, beside.children.map(e => e.tag), beside.children[1]], ["version", ["label", "button"], p.main()]);
    assert.deepEqual(p.form().children.at(-1).children.map(e => e.textContent), ["Cancel", "Deploy"]);
    const others = () => beneath(p.row("away")).filter(e => e.textContent !== undefined && !e.hidden && e.textContent !== p.said()).map(e => e.textContent).join("|");
    const asUsual = others();
    p.change()();
    assert.equal(others(), asUsual, "the field takes the button's place, and nothing else in the row changes");
    assert.deepEqual([p.field().value, p.field().selectionStart, p.field().selectionEnd], [long, 0, long.length], "with the whole name selected");
    assert.deepEqual([p.field().autocomplete, p.field().spellcheck], ["off", false], "nothing offered, nothing corrected");
    p.type("feature/x");
    assert.deepEqual([p.main().textContent, p.main()["aria-label"], p.main().hidden], [long, `Use ${long}`, false], "something else filled in: the branch of the catalog is a button away");
    p.type(long);
    assert.equal(p.main().hidden, true, "and that button is away again when what stands here is that branch");
    p.type("feature/x");
    p.field().onblur?.({}); // the focus going elsewhere changes nothing
    assert(!!p.field() && !p.at(), "the field stays a field");
    tookFocus.length = 0;
    p.useMain()();
    assert.deepEqual([p.said(), tookFocus.at(-1)], [long, p.at()], "the button fills it in, stands at rest again and has the focus");
    p.change()();
    p.type("feature/x");
    tookFocus.length = 0;
    assert.equal(p.escape(), true, "the panel takes the first Escape");
    assert.deepEqual([p.said(), tookFocus.at(-1), p.open()], [long, p.at(), ["away"]], "what stood at rest stands there, the button has the focus and the panel stays open");
    // Catches: a laptop drawing the version another way than the server does, or offering a working copy again.
    const version = () => { const q = openAt("sam-dev"); q.deploy("ours")(); return [q.said(), q.at()["aria-label"], beneath(q.at()).some(e => e.tag === "svg" && e.name === "pencil"), !!q.field(), beneath(q.row("ours")).some(e => e.tag === "select")] };
    const onServer = version();
    assert.deepEqual(onServer, ["main", "Branch or commit, main, change", true, false, false]);
    state.cluster = false;
    assert.deepEqual(version(), onServer, "the same row on a laptop and on the server");
    state.cluster = true;
    // Catches: a repository whose catalog names no branch, deploying something nobody named, or saying nothing about it.
    p = openAt("sam-dev");
    p.deploy("plain")();
    assert.deepEqual([p.said(), p.at().title, p.at()["aria-label"]], ["default branch", "default branch", "Branch or commit, default branch, change"]);
    assert.equal(p.main().hidden, true, "and with nothing filled in there is no button to go back");
    sends.length = 0;
    await p.send();
    assert.deepEqual(sends, [["sam-dev", "plain", undefined, "https://git.example/team/shop"]], "and a deploy names no version at all");
    // Catches: no way back from a version to the default branch of a repository whose catalog names none, a button that
    // fills something in or loses the focus, a `ref` that says "default branch" or names the last one, and the last one
    // filled in again after such a deploy.
    for (const cluster of [true, false]) {
      state.cluster = cluster;
      store.data.clear();
      const address = cluster ? "https://git.example/team/shop" : undefined;
      const plain = () => { const q = openAt("sam-dev"); q.deploy("plain")(); return q };
      p = plain();
      p.change()();
      p.type("  ");
      assert.equal(p.main().hidden, true, "white space is nothing filled in");
      p.type("feature/x");
      assert.deepEqual([p.main().textContent, p.main()["aria-label"], p.main().hidden], ["default branch", "Use the default branch", false]);
      await p.send();
      p = plain();
      assert.deepEqual([p.said(), p.main().hidden], ["feature/x", false], "what went last is filled in, with the way back at rest");
      tookFocus.length = 0;
      p.useMain()();
      assert.deepEqual([p.said(), p.main().hidden, tookFocus.at(-1)], ["default branch", true, p.at()]);
      p.change()();
      assert.equal(p.field().value, "", "the button fills in nothing");
      sends.length = 0;
      await p.send();
      assert.deepEqual(sends, [["sam-dev", "plain", undefined, address]], "no ref");
      assert.equal(plain().said(), "default branch", "and the next row says so again");
    }
    state.cluster = true;
    store.data.clear();
    // Catches: an emptied field that deploys nothing, instead of the branch of the catalog.
    p = openAt("sam-dev");
    p.deploy("ours")();
    p.change()();
    p.type("");
    sends.length = 0;
    await p.send();
    assert.deepEqual(sends, [["sam-dev", "ours", "main", "https://git.example/team/shop"]], "emptied, it is the branch of the catalog");
    // What this browser keeps: what went last time, for this person and this repository, and nothing else.
    store.data.clear();
    const kept = () => { const q = openAt("sam-dev"); q.deploy("ours")(); return q.said() };
    p = openAt("sam-dev");
    p.deploy("ours")();
    p.change()();
    p.type("v9");
    sends.length = 0;
    await p.send();
    assert.deepEqual(sends.at(-1), ["sam-dev", "ours", "v9", "https://git.example/team/shop"]);
    assert.equal(kept(), "v9", "the row fills in what went last time");
    assert.equal(openAt("sam-dev", "ours", "").said(), "v9", "a last deploy of the working copy names no branch, so the row goes by what went before it");
    p = openAt("sam-dev");
    p.deploy("away")();
    assert.equal(p.said(), long, "another repository has its own, and doesn't borrow this one's");
    model.act = async () => { throw Object.assign(new Error("no room"), { status: 400 }); };
    p = openAt("sam-dev");
    p.deploy("ours")();
    p.change()();
    p.type("v7");
    await p.send();
    assert.equal(kept(), "v9", "and what the server refused isn't kept");
    model.act = recordAct;
    store.blocked = true;
    assert.equal(kept(), "main", "a browser that won't say anything: the branch of the catalog");
    sends.length = 0;
    p = openAt("sam-dev");
    p.deploy("ours")();
    await p.send();
    assert.deepEqual(sends, [["sam-dev", "ours", "main", "https://git.example/team/shop"]], "and the deploy goes all the same");
    store.blocked = false;
    const key = who => "branch:" + JSON.stringify([who, "ours", "https://git.example/team/shop"]);
    store.set(key("ada"), "<b>not a version</b>");
    assert.equal(kept(), "main", "something else standing there is no help");
    store.set(key("ada"), "x".repeat(300));
    assert.equal(kept(), "main", "and so is a name too long to be one");
    store.set(key("ada"), "Feature-X/y#2@v1");
    assert.equal(kept(), "Feature-X/y#2@v1", "a name of its own, such as the server takes it, is");
    for (const name of ["HEAD~1", "feature/é", "v1.0^", "@{u}"]) {
      store.set(key("ada"), name);
      assert.equal(kept(), name, "a name that a checkout takes and a catalog doesn't is filled in again");
    }
    for (const name of ["", "-x", "a b", "a\tb", "a\u0007b", "a\u00a0b", "x".repeat(201)]) {
      store.set(key("ada"), name);
      assert.equal(kept(), "main", JSON.stringify(name));
    }
    store.set(key("ada"), "x".repeat(200));
    assert.equal(kept(), "x".repeat(200));
    store.data.clear();
    store.set(key("someone-else"), "v8");
    assert.equal(kept(), "main", "and what another person deployed here isn't this one's");
    store.data.clear();
    // Catches: "Deploy again" filling in what went last instead of the version it names, a deploy that sends another
    // version than the row shows after the button of the branch or Escape, and a laptop that forgets what went last.
    const address = "https://git.example/team/shop";
    const sent = async q => { sends.length = 0; await q.send(); return sends.map(s => s[2]) };
    const ours = () => { const q = openAt("sam-dev"); q.deploy("ours")(); return q };
    store.set(key("ada"), "kept");
    p = openAt("sam-dev", "ours", "again");
    assert.deepEqual([p.said(), await sent(p)], ["again", ["again"]], "Deploy again names another one than the browser keeps");
    store.set(key("ada"), "kept");
    p = ours();
    assert.deepEqual([p.said(), p.main().hidden], ["kept", false], "something else at rest: the button of the branch stands there");
    p.useMain()();
    assert.deepEqual([p.said(), await sent(p)], ["main", ["main"]], "clicked at rest");
    store.data.clear();
    p = ours();
    p.change()();
    p.type("typed");
    p.useMain()();
    assert.deepEqual(await sent(p), ["main"], "clicked from the field");
    store.set(key("ada"), "kept");
    p = ours();
    p.change()();
    p.type("typed");
    p.escape();
    assert.deepEqual(await sent(p), ["kept"], "after Escape, what stood at rest");
    state.cluster = false;
    store.data.clear();
    p = ours();
    p.change()();
    p.type("HEAD~1");
    await p.send();
    assert.equal(ours().said(), "HEAD~1", "a laptop fills in again what went last");
    state.cluster = true;
    store.data.clear();
  }
}
delete box.dataset.panel;
Object.assign(model, before);
Object.assign(state, { envs: envsOfBefore, me: undefined, items: [listed] });
state.noDeploys = true;
Object.assign(state, { cluster: false, noDeploys: false });
assert(redrawn().includes("Deploy again"), "the laptop keeps Deploy again"); // or the check above proves nothing
assert(panelOf("sam-dev").flatMap(texts).includes("Deploy"), "the laptop keeps Deploy");
// Catches: "Deploy again" that opens something besides the panel, or opens it without the repository and its last version.
const wasPanel = [model.openPanel, model.showPanel, model.button];
const openedTo = [];
Object.assign(model, { openPanel: name => openedTo.push(name), showPanel: () => {},
  button: (textContent, _, onclick, props = {}) => Object.assign(element("button", { textContent, ...props }), { onclick }) });
redrawn(); // drawn anew with the stub above, so its button can be pressed
beneath(box).find(e => e.textContent === "Deploy again").onclick();
assert.equal(JSON.stringify([openedTo, vm.runInContext("[workspace.ns, workspace.repo, workspace.ref]", model)]),
  JSON.stringify([["workspace"], ["sam-dev", "shop", node("shop").record?.ref ?? node("shop").deploy?.ref]]), texts(box).join("|"));
Object.assign(model, { openPanel: wasPanel[0], showPanel: wasPanel[1], button: wasPanel[2] });
state.items = [];
// Catches: a server's page that says nothing of the organisations or reads nothing anew, one on a laptop that asks what
// only the server has, a search that is lost when the answer comes, or a row that stands open without the address of the
// repository it was opened for, and with the version typed in it taken away.
{
  const asked = [], answers = {}, was = { el: model.el, $: model.$, api: model.api, button: model.button, searchBox: model.searchBox, fail: model.fail, guarded: model.guarded };
  const answered = () => new Promise(next => setTimeout(next, 0));
  let search;
  const organisations = [{ name: "example", repositories: 42, readAt: "2030-01-01T12:05:00Z", nextAt: "2030-01-01T12:15:00Z" },
    { name: "other", repositories: 0, problem: "GitHub answers with status 500", nextAt: "2030-01-01T12:20:00Z" }];
  const clock = momentOf; // of another day, so with its date
  Object.assign(model, { fail: e => { throw e; }, guarded: f => f, $: () => ({ replaceChildren() {}, showModal() {}, close() {}, dataset: { panel: "workspace" } }),
    api: path => { asked.push(path); return Promise.resolve(answers[path] || []); },
    button: (textContent, _, onclick, props = {}) => Object.assign(element("button", { textContent, ...props }), { onclick }),
    searchBox: (_, oninput) => { search = oninput; return element("div"); },
    el: (tag, props, ...children) => element(tag, props, ...children) });
  const shop = repository("shop", "all"), tool = repository("tool", "all");
  Object.assign(state, { cluster: true, me: {}, items: [shop], organisations: undefined, envs: [environment("sam-dev", "blue")] });
  answers.catalog = [shop, tool];
  answers["catalog/organisations"] = organisations;
  const panel = panelOf("sam-dev"), rows = panel.flatMap(beneath).find(e => e.className === "list");
  search("to");
  await answered();
  const said = panel.flatMap(texts);
  assert.deepEqual(asked, ["catalog", "catalog/organisations"]);
  assert(said.includes(`example: 42 repositories, read at ${clock("2030-01-01T12:05:00Z")}`), said.join("|"));
  assert(said.includes(`other: not read yet. GitHub answers with status 500; asked again at ${clock("2030-01-01T12:20:00Z")}`), said.join("|"));
  assert(said.includes("tool") && !said.includes("shop"), "the search: " + said.join("|"));
  // Catches: the organisations of the panel that stand without room, or that are there while they have nothing to say.
  const orgs = panel.flatMap(e => beneath(e)).filter(e => e.className === "orgs");
  assert.equal(orgs.length, 1, said.join("|"));
  assert(!orgs[0].hidden, "there is something of the organisations to read");
  state.organisations = [];
  search("to");
  assert(orgs[0].hidden, "nothing where there is no organisation");
  state.organisations = organisations;
  search("to");
  // Catches: the row that stands open losing the address of the repository it was opened for, or the version typed in it.
  asked.length = 0;
  answers.catalog = [{ ...shop }, { ...tool }];
  const opened = panelOf("sam-dev", "shop"), openRows = opened.flatMap(beneath).find(e => e.className === "list");
  beneath(openRows).find(e => e.className === "branch").onclick(); // the pencil, and the version can be typed in
  const typed_ = beneath(openRows).find(e => e.tag === "input");
  typed_.value = "typed";
  typed_.oninput({ target: typed_ });
  await answered();
  assert.deepEqual(asked, ["catalog", "catalog/organisations"]);
  assert(texts(openRows).includes(shop.repository), texts(openRows).join("|"));
  assert.equal(beneath(openRows).find(e => e.tag === "input").value, "typed");
  // One that the answer brings for the first time is opened then.
  asked.length = 0;
  state.items = [];
  const late = panelOf("sam-dev", "tool").flatMap(beneath).find(e => e.className === "list");
  await answered();
  assert(texts(late).includes(tool.repository), texts(late).join("|"));
  assert(beneath(late).some(e => e.className === "branch"), "and its row stands open with its version");
  // Catches: the row that was closed opening again when the next answer comes.
  const closed = panelOf("sam-dev", "tool").flatMap(beneath).find(e => e.className === "list");
  beneath(closed).find(e => e.tag === "button" && e.textContent === "Cancel").onclick();
  answers.catalog = [{ ...shop }, { ...tool }];
  await answered();
  assert(!beneath(closed).some(e => e.tag === "input"), texts(closed).join("|"));
  const today = new Date().toISOString(); // not that of the start: midnight can pass in between
  assert.equal(model.organisationSays({ name: "example", repositories: 1, readAt: today }), `example: 1 repository, read at ${momentOf(today).split(", ")[1]}`);
  // The organisations that can't be asked keep the catalog that can.
  state.items = [];
  model.fail = () => {};
  model.api = path => path === "catalog" ? Promise.resolve([tool]) : Promise.reject(new Error("away"));
  panelOf("sam-dev");
  await answered();
  assert.deepEqual(state.items, [tool]);
  model.api = path => { asked.push(path); return Promise.resolve(answers[path] || []); };
  asked.length = 0;
  Object.assign(state, { cluster: false });
  panelOf("sam-dev");
  assert.deepEqual(asked.filter(p => p.startsWith("catalog")), []);
  Object.assign(model, was);
  Object.assign(state, { items: [], organisations: undefined, me: undefined });
}

// Catches: a page that doesn't heed where it comes from, so the server's offers to deploy and asks nobody to sign in, or
// holds back what the server can do: make, keep and delete.
let menu, asked = 0;
const more = { setAttribute() {}, after: m => { menu = m; }, dataset: {} };
Object.assign(model, { $: id => id === "menu" ? null : more, document: { addEventListener() {}, body: { classList: { toggle() {} } } }, setTimeout: () => 0, localStorage: { getItem: () => null }, guarded: f => f,
  api: async path => path === "place" ? { cluster: true, deploys: false } : [], refresh: async () => {}, poll: async () => {}, signedIn: async () => { asked++; return true; } });
vm.runInContext(piece("const spell", "function ago(") + piece("const deployAway", "const last =") + piece("let menuButton", "/* Detail panel */") + piece("async function start()", "guarded(start)"), model);
Object.assign(state, { envs: [{ name: "sam-dev", may: ["change", "own", "times"] }] });
await model.start();
assert.equal(asked, 1, "the server asks to sign in");
// Catches: a catalog that can't be read leaving the page without its environments.
const answers = model.api;
let told;
Object.assign(model, { fail: e => { told = e.message; }, api: async path => { if (path === "catalog") throw new Error("no catalog"); return answers(path); } });
await model.start();
assert.deepEqual([asked, told], [2, "no catalog"]);
model.api = answers;
// Catches: a panel that is hidden when this server deploys nowhere, so nothing on the page says why.
const panelButton = vm.runInContext('deployButton("sam-dev")', model);
assert(!panelButton.disabled && panelButton.textContent === "Workspace" && panelButton["data-panel"] === "workspace" &&
  panelButton["aria-controls"] === "drawer" && panelButton["aria-expanded"] === "false", JSON.stringify(panelButton));
const offered = () => vm.runInContext('actionsOf("sam-dev")', model).join();
assert.equal(offered(), "sleep,clean,delete"); // "Share" is for one with a team and an owner
// Catches: a member who may only look, or who has no right at all, without "Sleep settings".
state.envs[0].may = ["change", "own"];
assert.equal(offered(), "sleep,clean,delete");
state.envs[0].may = ["own"];
assert.equal(offered(), "sleep,clean,delete");
state.envs[0].may = [];
assert.equal(offered(), "sleep");
state.envs[0].may = ["change", "own", "times"];
Object.assign(state, { cluster: false, noDeploys: false });
assert(vm.runInContext('deployButton("sam-dev").textContent', model) === "Workspace", "the laptop opens the same panel");
// Catches: the server's page offers no new environment in the choice, doesn't say that it comes without credentials, or
// takes whoever makes one for its owner.
let dialog;
const stored = {};
Object.assign(model, { dialog: (title, submit, onsubmit, ...content) => { dialog = { onsubmit, content: content.filter(Boolean) }; }, act: async () => {}, go: () => {},
  button: (textContent, _, onclick, props = {}) => Object.assign(element("button", { textContent, ...props }), { onclick }), dot: kind => element("span", { className: "dot " + kind }),
  icon: name => element("svg", { name }), searchBox: (placeholder, oninput) => element("div", { className: "search" }, element("input", { oninput: e => oninput(e.target.value) })),
  innerWidth: 800, innerHeight: 600,
  localStorage: { getItem: () => "alice", setItem: (key, value) => { stored[key] = value; } } });
vm.runInContext(piece("/* A choice the page makes itself", "// An environment that the server may not") + piece("function valueForm(", "// What was left empty") + piece("function formDialog(", "/* The policy, for a global admin") + piece("const rule", "/* Panels slide"), model);
let envForm; // of "New environment"; who is in no team gets a plain dialog
model.formDialog = (title, f) => { envForm = f; dialog = { onsubmit: () => f.node.onsubmit({ preventDefault() {} }), content: f.node.children }; };
Object.assign(model, { api: async () => ({ teams: ["blue"] }), refresh: async () => {}, $: () => Object.assign(box, { close() {} }) });
const create = async cluster => {
  Object.assign(state, { cluster });
  await model.newDialog();
  await dialog.onsubmit();
  return dialog.content.flatMap(texts).join("|");
};
Object.assign(state, { cluster: true });
const pick_ = vm.runInContext('envSelect("sam-dev")', model);
pick_.children[0].onclick(); // the choice of the environment is a list of the page's own: it opens under the button
const choice = texts(pick_).join("|");
model.closeMenu();
assert(choice.includes("sam-dev") && choice.includes("New environment"), choice);
assert((await create(true)).includes("No credentials are made here: use it through this page."));
assert.equal(stored.owner, undefined, "the name on the server");
assert(!(await create(false)).includes("No credentials"));
assert.equal(stored.owner, "alice", "the laptop remembers the owner"); // or the check above proves nothing
// Catches: the server's dialog asking for an owner, or sending one or no team, offering the teams of when the page was
// opened, or a button that makes nothing for who is in no team; and the laptop's dialog without its owner.
const sent = [], fields = [];
let teamsNow = ["blue", "green"];
Object.assign(model, { api: async path => { assert.equal(path, "me"); return { login: "Bea-B", teams: teamsNow }; }, act: async (ns, body) => sent.push(body),
  el: (tag, props, ...children) => { const e = element(tag, props, ...children); if (tag === "input" || tag === "select") fields.push(e); return e; }, fail: e => { throw e; } });
let raw; // as el() gets it: it drops null, false and "", and prints a 0
model.dialog = (title, submit, onsubmit, ...content) => { raw = content; envForm = !submit && undefined; dialog = { onsubmit, content: content.filter(Boolean) }; };
Object.assign(state, { cluster: true, me: { login: "Bea-B", teams: ["old"] } });
await model.newDialog();
const select = fields.find(f => f.tag === "select");
assert.deepEqual(select.children.map(o => o.value), ["blue", "green"]);
assert.equal(fields.length, 2, "a name and a team");
[envForm.inputs[0].value, select.value] = ["mine", "green"];
await dialog.onsubmit();
assert.equal(JSON.stringify(sent), '[{"action":"create","team":"green"}]');
assert.equal(envForm.submit.textContent, "Create");
assert(envForm.inputs[0].required && envForm.inputs[0].pattern, "a name is checked before it is sent");
teamsNow = undefined;
await model.newDialog();
assert(!envForm && dialog.content.flatMap(texts).join("|").includes("You are in no team"), dialog.content.flatMap(texts).join("|"));
// Catches: a stray "0" in the dialog, and a field that submits on Enter what has no team.
assert(!raw.includes(0) && !dialog.content.flatMap(texts).includes("Name"), String(raw));
Object.assign(state, { cluster: false });
fields.length = 0;
await model.newDialog();
assert.equal(envForm.inputs[1].value, "alice", "the owner of the laptop");
// Catches: a dialog opened with the teams of before, or nothing said, when who is here can't be asked.
const noneSaidof = [];
Object.assign(state, { cluster: true });
Object.assign(model, { api: async () => { throw new Error("who may sign in can't be read; try again"); }, fail: e => noneSaidof.push(e.message) });
model.dialog = () => noneSaidof.push("a dialog");
await model.newDialog();
assert.deepEqual(noneSaidof, ["who may sign in can't be read; try again"]);
Object.assign(model, { el: element, api: answers });
model.$ = () => box; // as before

// Catches: a refused "New environment" that closes the dialog, loses the name or shows no reason, a list that doesn't
// show what was made all the same, an ended session that leaves the dialog over the sign-in, and a reason that is lost
// when the dialog was closed while it was made.
const making = async outcome => {
  const seen = { read: 0, went: [], banner: [] }, box_ = Object.assign(element("dialog"), { open: false, showModal() { this.open = true; }, close() { this.open = false; } });
  const page = vm.createContext({
    state: { cluster: true, me: { teams: ["old"] } }, el: (tag, props, ...children) => Object.assign(element(tag, props, ...children), { isConnected: true }),
    api: async () => ({ teams: ["blue"] }), act: async () => outcome(box_), go: ns => seen.went.push(ns), refresh: async () => { seen.read++; },
    localStorage: { getItem: () => "", setItem() {} }, button: text => element("button", { textContent: text }), $: () => box_, fail: e => seen.banner.push(e.message),
  });
  vm.runInContext(piece("/* Values that somebody", "/* The policy, for a global admin") + piece("const rule", "/* Panels slide"), page);
  await page.newDialog();
  const [node] = box_.children, input = node.children.flatMap(e => [e, ...e.children || []]).find(e => e.tag === "input");
  input.value = "sam-dev";
  await node.onsubmit({ preventDefault() {} });
  return { ...seen, open: box_.open, typed: input.value, said: node.children.flatMap(texts).join("|") };
};
const refusing = (status, message) => () => { throw Object.assign(new Error(message), { status }); };
const taken = `environment "sam-dev" belongs to another person, shown as bea; pick another name`;
for (const status of [409, 502]) {
  const no = await making(refusing(status, taken));
  assert.deepEqual([no.open, no.typed, no.read, no.went, no.banner], [true, "sam-dev", 1, [], []], `${status}`);
  assert(no.said.includes(taken) && !no.said.includes("Making it") && !no.said.includes("Now:") && !no.said.includes("can't be read"), no.said);
}
const out = await making(refusing(401, "sign in"));
assert.deepEqual([out.open, out.read, out.went], [false, 0, []]);
const left = await making(box_ => { box_.close(); refusing(502, "no variables yet")(); });
assert.deepEqual([left.banner, left.read], [["no variables yet"], 1]);
const created = await making(() => ({}));
assert.deepEqual([created.open, created.went, created.read], [false, ["sam-dev"], 1]);

// Signing in, by app.js itself, in a page that only keeps what it is told.
const visit = async (search, { session, key, back, hash = "#/ns/a", answer = {}, held, wait = () => {} } = {}) => {
  const kept = map => ({ getItem: k => map.get(k) ?? null, setItem: (k, v) => map.set(k, v), removeItem: k => map.delete(k) });
  const local = new Map(session ? [["session", session]] : []), tab = new Map([["key", key], ["back", back]].filter(e => e[1])), nodes = {}, sent = [], steps = [], cut = [];
  const nav = {}, closed = { panel: 0 }, page = vm.createContext({
    state: { cluster: true, envs: [], jobs: [] }, turn: 0, URLSearchParams, Error, el: element, button: (text, _, onclick) => Object.assign(element("button", { textContent: text }), { onclick }),
    $: id => id === "menu" ? null : nodes[id] ||= Object.assign(element("div"), { dataset: {}, close() {} }), document: { querySelector: () => nav, addEventListener() {} }, closePanel: () => { closed.panel++; }, clearTimeout() {},
    setTimeout: (next, ms) => wait(next, ms, { said: () => said(), page }),
    localStorage: kept(local), sessionStorage: kept(tab),
    location: { search, pathname: "/", hash, assign: url => steps.push("to " + url) },
    history: { replaceState: (_, __, url) => steps.push("address " + url) },
    fetch: async (path, init) => {
      steps.push("ask " + path);
      sent.push([path, init.headers.Authorization, init.body, !!init.signal]);
      if (held && path === "/api/session") await held;
      const usual = { place: { cluster: true, deploys: true }, catalog: [], jobs: [], environments: [], people: [] }[path.slice(5)] || { login: "bea", session: "new", url: "https://gh.test", key: "k2" };
      const needs = ["environments", "jobs"].includes(path.slice(5)) && !init.headers.Authorization;
      let given = answer[path.slice(5)];
      if (typeof given === "function") given = await given(); // an answer that isn't there yet
      if (given instanceof Error) throw given;
      const [status, body] = given || (needs ? [401, "sign in first"] : [200, usual]);
      return { ok: status === 200, status, json: async () => body, text: async () => String(body) };
    },
    // The page's own limit for a question that never ends: a check says which questions got one, and what the limit is.
    AbortSignal: { timeout: ms => { cut.push(ms); return { addEventListener() {} }; } },
  });
  vm.runInContext(piece("async function api(", "const nsPath") + piece("let errorTimer", "const guarded") + piece("const guarded", "/* Signing in") + piece("/* Signing in", "const later =") +
    piece("const isAdmin", "async function requests(") + piece("let menuButton", "/* Detail panel */"), page);
  const said = () => [nodes.app, nodes.who].flatMap(e => e ? texts(e) : []).join("|");
  const on = held !== undefined || await page.signedIn().catch(() => false);
  const menu = () => { page.closeMenu(); const all = e => [e, ...(e.children || []).flatMap(all)], at = all(nodes.who).find(e => e.tag === "button"); at.onclick(); return all(nodes.who).find(e => e.id === "menu"); };
  return { page, on, sent, steps, local, tab, nav, nodes, said, closed, menu, cut };
};
// Catches: a code that stays in the address, or is still there when the page asks something.
let v = await visit("?code=c&state=s", { key: "k" });
assert.deepEqual(v.steps, ["address /#/ns/a", "ask /api/session", "ask /api/me"]);
assert.deepEqual([v.on, v.sent[0][2], v.sent[1][1], v.local.get("session"), v.tab.size], [true, '{"code":"c","state":"s","key":"k"}', "Bearer new", "new", 0]);
assert(v.said().includes("bea"), v.said());
assert.deepEqual(v.menu().children.map(e => e.textContent), ["Connect", "Sign out"], "no Admin for who isn't one");
assert(!v.menu().children.some(e => e.className === "notice" || e.tag === "hr"), "nothing waits, so nothing that a line stands under");
// Catches: signing out that leaves the session in the browser, or a page that stays as it was.
v.page.$("actions").replaceChildren("Workspace");
await v.menu().children.at(-1).onclick();
assert.deepEqual([v.sent.at(-1)[0], v.local.size, v.page.state.signedOut, v.nodes.actions.children.length, v.nodes.connecting.children.length], ["/api/signout", 0, true, 0, 0]);
assert(v.said().includes("Sign in"), v.said());
// Catches: a link that somebody else made signing this browser in as them.
v = await visit("?code=theirs&state=s");
assert.deepEqual([v.on, v.sent, v.steps], [false, [], ["address /#/ns/a"]]);
assert(v.said().includes("Not signed in|Sign in"), v.said());
// Catches: saying no at GitHub and seeing a page as if nothing was asked.
v = await visit("?error=access_denied&state=s", { key: "k" });
assert.deepEqual([v.on, v.sent], [false, []]);
assert(v.said().includes("Not signed in"), v.said());
// Catches: a refusal that isn't shown, such as whom to ask.
v = await visit("?code=c&state=s", { key: "k", answer: { session: [403, "bea isn't approved"] } });
assert(!v.on && v.said().includes("bea isn't approved|Sign in") && !v.local.size, v.said());
// Catches: a session that is over and stays in the browser, or a page that goes on asking with it.
v = await visit("", { session: "old", answer: { me: [401, "sign in first"] } });
assert.deepEqual([v.on, v.local.size, v.page.state.signedOut, v.page.turn], [false, 0, true, 1]);
assert(v.said().includes("Sign in"), v.said());
// The button of the page that asks to sign in, and a press of it.
const signInButton = v => v.nodes.app.children[0].children[0].children.at(-1);
const pressSignIn = v => signInButton(v).onclick();
// Catches: a button that doesn't go to the provider, or forgets the key that this tab needs when it comes back.
v = await visit("");
assert.equal(signInButton(v).textContent, "Sign in"); // "place" names no provider, so the button names nothing
await pressSignIn(v);
assert.deepEqual([v.steps, v.tab.get("key")], [["ask /api/login", "to https://gh.test"], "k2"]);
// Catches: a page at another address that says nothing when asked to sign in.
v = await visit("", { answer: { login: [409, "sign in at http://there"] } });
await pressSignIn(v);
assert(v.said().includes("sign in at http://there"), v.said());
// Catches: the address of a terminal that is lost over a sign-in, that comes back a second time, or that a second try
// after a refusal forgets; and another address touched when none was kept.
const terminal = "#/terminal/" + "ABCDEFGH".padEnd(52, "2") + "/4711/laptop";
v = await visit("", { hash: terminal });
await pressSignIn(v);
assert.equal(v.tab.get("back"), terminal);
v = await visit("?code=c&state=s", { hash: "", key: "k", back: terminal });
assert.deepEqual([v.steps.slice(0, 3), v.tab.has("back")], [["address /", "ask /api/session", "address /" + terminal], false]);
v = await visit("?code=c&state=s", { hash: "", key: "k", back: terminal, answer: { session: [403, "no"] } });
await pressSignIn(v);
assert.equal(v.tab.get("back"), terminal);
v = await visit("?code=c&state=s", { hash: "", key: "k" });
assert.equal(v.steps.filter(s => s.startsWith("address")).length, 1, v.steps.join());

// Catches: a question that never ends leaving the page still for ever, one that says only the browser's own words for
// it, and a change that is cut off although it may have happened.
{
  v = await visit("", { session: "s" });
  assert.deepEqual(v.sent.map(s => [s[0], s[3]]), [["/api/me", true]], "a question that only reads gets a limit");
  const cut = [];
  Object.assign(v.page, {
    AbortSignal: {
      timeout: ms => {
        const s = { end: null };
        s.addEventListener = (_, at) => { s.end = at; };
        cut.push({ ms, stop: () => s.end(Object.assign(new Error("The operation was aborted due to timeout"), { name: "TimeoutError" })) });
        return s;
      },
    },
    fetch: (path, init) => new Promise((yes, no) => {
      if (init.signal) init.signal.addEventListener("abort", why => no(why));
      else yes({ ok: true, status: 200, json: async () => ({ done: true }), text: async () => "" });
    }),
  });
  const never = v.page.api("environments");
  assert.equal(cut.length, 1, "a question that never ends isn't cut off");
  assert.equal(cut[0].ms, 20000, "the limit isn't what the page says");
  cut[0].stop();
  assert.equal(await never.then(() => "an answer", e => e.message), "the server didn't answer within 20 seconds");
  assert.deepEqual(await v.page.api("environments/a", { action: "wake" }), { done: true }, "a change waits as long as the server takes");
  assert.equal(cut.length, 1, "a change is cut off, though it may have happened");
  // Catches: the browser's own words for an answer that starts and then stops.
  v.page.fetch = async () => ({ ok: true, status: 200, json: async () => { throw Object.assign(new Error("signal timed out"), { name: "TimeoutError" }); } });
  await assert.rejects(v.page.api("environments"), /^Error: the server didn't answer within 20 seconds$/);
  // Catches: an error without a text, as over HTTP/2, taken for no error at all.
  v.page.fetch = async () => ({ ok: false, status: 502, statusText: "", text: async () => "" });
  await assert.rejects(v.page.api("people"), { message: "the server answered with error 502", status: 502 });
}

// What `ploceus login` asks, by app.js itself.
const asking = hash => {
  const nodes = {}, went = [], sent = [], location = { hash, replace: url => went.push(url) };
  const page = vm.createContext({ redrawConnect: () => {}, state: { cluster: true }, location, el: element, requests: async () => {}, drawTeams: () => {}, drawWho: () => {}, guarded: f => f, document: { querySelector: () => ({ hidden: false }) }, fail: () => {},
    button: (text, _, onclick) => Object.assign(element("button", { textContent: text }), { onclick }),
    $: id => nodes[id] ||= Object.assign(element("div"), { dataset: {} }), history: { replaceState: (_, __, url) => sent.push("address " + url) },
    api: async (path, body) => { sent.push(path + (body ? " " + JSON.stringify(body) : "")); return path === "terminal" ? { code: "key.a b" } : []; },
    last: () => undefined, emptyPage: () => nodes.app.replaceChildren("empty") });
  vm.runInContext(piece("function route(", "const go =") + piece("/* `ploceus login`", "/* Routing and polling */") + piece("let turn = 0", '$("scrim").onclick') + piece("const environmentBar", "function takeSignIn("), page);
  const shown_ = () => nodes.app?.children || [], texts_ = () => shown_().flatMap(texts).join("|");
  const find = label => { const all = e => [e, ...e.children?.flatMap(all) || []]; return shown_().flatMap(all).find(e => e.textContent === label); };
  return { page, location, went, sent, nodes, texts: texts_, find };
};
// Catches: a page that shows the code, a question without the warning, a poll that empties the field or changes the
// address, and a change of the address in an open tab that shows the old question.
let q = asking("#/terminal/" + "ABCDEFGH".padEnd(52, "2") + "/4711/sam%27s%20laptop");
await q.page.refresh();
assert(q.texts().includes("Type the code of your terminal|Only then does that terminal get your rights: it can do what you can for 12 hours. It says that it runs on sam's laptop, which isn't checked. If you didn't just run ploceus login yourself, say no."), q.texts());
assert(!/ABCD-?EFGH/i.test(q.texts()), q.texts());
const asked_inside = e => [e, ...e.children?.flatMap(asked_inside) || []];
const asked_field = () => q.nodes.app.children.flatMap(asked_inside).find(e => "autocomplete" in e);
const asked_form = () => q.nodes.app.children.flatMap(asked_inside).find(e => e.onsubmit);
const asked_warning = () => q.nodes.app.children.flatMap(asked_inside).find(e => e.role === "alert");
const asked_input = asked_field();
asked_input.value = "abcd";
await q.page.refresh();
assert.deepEqual([asked_field() === asked_input, asked_input.value, q.sent, asked_warning().hidden], [true, "abcd", [], true]);
// Catches: a yes without the code of this terminal, one that sends something, or a warning that shows the code.
for (const typed of ["", "abcd", "ABCD-EFGX", "ABCD-EFGH2", "MNOPQRST"]) {
  asked_input.value = typed;
  await asked_form().onsubmit();
  assert.deepEqual([q.sent, q.went, asked_warning().hidden], [[], [], false], typed);
  assert(!/ABCD-?EFGH/i.test(q.texts()), q.texts());
}
// Catches: a code that is refused for its case, spaces or dash, or goes anywhere but to this machine.
asked_input.value = " abcd - efgh ";
await asked_form().onsubmit();
assert.deepEqual([q.sent, q.went, asked_warning().hidden], [[`terminal {"challenge":"${"ABCDEFGH".padEnd(52, "2")}"}`], ["http://127.0.0.1:4711/?code=key.a%20b"], true]);
q.location.hash = "#/terminal/" + "MNOPQRST".padEnd(52, "2") + "/4712/x";
await q.page.refresh();
assert(!/MNOP-?QRST/.test(q.texts()) && asked_field() !== asked_input, q.texts());
asked_field().value = "mnopqrst";
await asked_form().onsubmit();
assert.equal(q.went.at(-1), "http://127.0.0.1:4712/?code=key.a%20b");
// Catches: "No" that sends something, or a question that doesn't come back after it.
q.sent.length = 0;
q.find("No").onclick();
assert.equal(q.location.hash, "#/");
await q.page.refresh();
assert.deepEqual([q.texts(), q.sent.some(s => s.startsWith("terminal"))], ["empty", false]);
q.location.hash = terminal;
await q.page.refresh();
assert(q.find("No"), q.texts());
// Catches: "Workspace" of an environment left in the bar over the question of a terminal.
q = asking(terminal);
q.page.$("actions").replaceChildren("Workspace");
await q.page.refresh();
assert.deepEqual([!!q.find("No"), q.nodes.actions.children.length], [true, 0]);
// Catches: a link with a way to another host, a port of the system, or a challenge that the code isn't cut from.
const bad = "ABCDEFGH".padEnd(52, "2");
for (const address of [`${bad}/80/x`, `${bad}/65536/x`, `${bad}/4e4/x`, `${bad}/4711@evil.test/x`, `${bad}//x`, `${bad.toLowerCase()}/4711/x`, `${bad.slice(1)}/4711/x`, `%zz/4711/x`, ""]) {
  q = asking("#/terminal/" + address);
  await q.page.refresh();
  assert.deepEqual([q.texts().includes("This isn't an address of ploceus login."), !!q.find("No"), q.sent], [true, false, []], address);
}
// Catches: a page on a laptop that asks what only the server can answer.
q = asking(terminal);
q.page.state.cluster = false;
await q.page.refresh().catch(() => {});
assert.deepEqual([q.sent[0], !!q.find("No")], ["environments", false]);

// Catches: a poll that asks without a session while the sign-in is still on its way, and puts the page back to signing
// in, or one that goes on asking once the page asks to sign in.
const boot = async (search, key, answers = {}) => {
  let release, tick, drawn = 0;
  const held = new Promise(r => { release = r; });
  const v = await visit(search, { key, held, answer: answers });
  const nodes = v.page.$, settle = () => new Promise(r => setTimeout(r, 5));
  let lists = 0, at = Date.now(); // the page's own clock, so that a check can say how old what it drew is
  const clock = class extends Date {
    constructor(...once) { super(...(once.length ? once : [at])); }
    static now() { return at; }
  };
  Object.assign(v.page, { redrawConnect: () => {}, Date: clock, document: { hidden: false, addEventListener() {}, querySelector: () => v.nav, body: { classList: { toggle() {} } } }, $: id => id === "menu" ? null : Object.defineProperty(nodes(id), "childNodes", { get() { return this.children; }, configurable: true }),
    route: () => ({ page: "" }), last: () => undefined, requests: async () => { lists++; }, emptyPage: () => { drawn++; nodes("app").replaceChildren("the page of environments"); }, namespacePage() {}, history: { replaceState() {} }, window: {}, drawTree() {}, detail() {}, drawEnvironments() {}, drawTeams() {},
    setInterval: f => { tick = f; } });
  vm.runInContext(piece("function ago(", "function route(") + piece("let turn = 0", '$("scrim").onclick') + piece("window.onhashchange", "function noServer(") + app.slice(app.indexOf("function noServer(")), v.page);
  await settle();
  const line = () => v.nodes.stale;
  return { v, answers, release: async () => { release(); await settle(); }, tick: async () => { tick(); await settle(); }, drawn: () => drawn, lists: () => lists, later: ms => { at += ms; },
    line: () => line(), shown: () => !!line() && !line().hidden };
};
let b = await boot("?code=c&state=s", "k");
await b.tick();
await b.release();
assert.deepEqual([!!b.v.page.state.signedOut, b.drawn(), b.v.local.get("session")], [false, 1, "new"]);
const asksOn = b.v.sent.length;
await b.tick();
assert(b.v.sent.length > asksOn, "the page doesn't go on asking"); // or the check above proves nothing
// Catches: a page that never asks who waits, so no admin sees a request.
assert.equal(b.lists(), 2, "who waits isn't asked");
// Catches: the poll or a change of the address asking for environments while the page waits for approval.
b.v.page.state.waiting = true;
const sentBefore = b.v.sent.length;
await b.tick();
b.v.page.window.onhashchange();
await b.tick();
assert.equal(b.v.sent.length, sentBefore, "asks while waiting");
b = await boot("", undefined);
const asked_ = b.v.sent.length;
await b.tick();
assert.equal(b.v.sent.length, asked_, "asks while nobody is signed in");
// Catches: a page that stays empty when the server doesn't answer, and a poll that then draws the page of a laptop.
b = await boot("?code=c&state=s", "k", { place: new Error("no answer from http://ui.ploceus.localhost:18088") });
assert.deepEqual(b.v.sent.map(s => s[0]), ["/api/place"], "the page asked more than place");
assert(b.v.said().includes("The server doesn't answer|no answer from http://ui.ploceus.localhost:18088|Try again"), b.v.said());
// Catches: "Workspace" or a name in the bar of a page that knows nothing about the server.
const bareBar = v => ["actions", "who"].every(id => !v.nodes[id]?.children.length);
assert(bareBar(b.v), "the bar has something on the page of no server");
// Catches: a panel that stays open over that page.
assert.equal(b.v.closed.panel, 1, "an open panel stays");
const askedWithNoServer = b.v.sent.length;
await b.tick();
assert.deepEqual([b.v.sent.length, b.drawn()], [askedWithNoServer, 0], "a poll goes on while the server doesn't answer");
// Catches: "Try again" that asks nothing, and a page that stacks up while the server still doesn't answer.
const again = b.v.nodes.app.children[0].children[0].children.at(-1);
assert.equal(again.textContent, "Try again");
again.onclick();
await b.tick();
assert.deepEqual(b.v.sent.map(s => s[0]), ["/api/place", "/api/place"], b.v.sent.map(s => s[0]).join());
assert.equal(b.v.nodes.app.children.length, 1, "the page is drawn over the old one");
// Catches: a page that still says the server doesn't answer once it does: the sign-in goes on, and the polls with it.
delete b.answers.place; // the server answers
again.onclick(); // the sign-in is on its way: what it asks next waits for the provider
await b.tick();
assert.deepEqual(b.v.sent.map(s => s[0]), ["/api/place", "/api/place", "/api/place", "/api/session"], b.v.sent.map(s => s[0]).join());
await b.release();
assert.deepEqual([b.drawn(), b.v.local.get("session")], [1, "new"], "the page doesn't go on signing in");
// Catches: a first visit that keeps saying the server doesn't answer, as there is no environment to draw over it.
assert(b.v.said().includes("the page of environments") && !b.v.said().includes("answer"), b.v.said());
assert.equal(b.v.nodes.who.children.length, 1, "the name never comes once the server answers");
const askedAgain = b.v.sent.length;
await b.tick();
assert(b.v.sent.length > askedAgain, "no poll goes on once the server answered");
// Catches: a bar with something to click in on the page to sign in.
b = await boot("", undefined, { place: new Error("no answer") });
assert(bareBar(b.v), "the bar has something on the page of no server");
delete b.answers.place; // the server answers: who isn't signed in is what the page has to say
b.v.nodes.app.children[0].children[0].children.at(-1).onclick(); // "Try again"
await b.tick();
assert(b.v.said().includes("Sign in"), b.v.said());
assert(bareBar(b.v), "the bar has something on the page that asks to sign in");
// What "place" says of sign-in is kept before who is signed in is asked, and every page that asks to sign in reads it there.
const atGithub = [200, { cluster: true, deploys: true, signIn: "github" }];
// Catches: "place" naming github while the button still reads "Sign in", because "start" keeps the field where the page
// that asks to sign in can't read it, or keeps it only after that page was drawn.
b = await boot("", undefined, { place: atGithub });
assert.equal(signInButton(b.v).textContent, "Sign in with GitHub", b.v.said());
// Catches: the button with the name in it starting nothing: no "/api/login", and no address of the provider.
await pressSignIn(b.v);
assert.deepEqual(b.v.sent.map(s => s[0]), ["/api/place", "/api/login"], b.v.steps.join());
assert.deepEqual([b.v.steps.at(-1), b.v.tab.get("key")], ["to https://gh.test", "k2"], b.v.steps.join());
// Catches: github named for another provider, and the server's own text taken for a name and put in the button.
for (const named of [{}, { signIn: "<b>x</b>" }, { signIn: "gitlab" }]) {
  b = await boot("", undefined, { place: [200, { cluster: true, deploys: true, ...named }] });
  assert.equal(signInButton(b.v).textContent, "Sign in", JSON.stringify(named));
}
// Catches: the name gone from the page after "Sign out", or after a session that ended while the page asked who is signed in.
b = await boot("?code=c&state=s", "k", { place: atGithub });
await b.tick();
await b.release();
await b.v.menu().children.at(-1).onclick(); // "Sign out"
assert.equal(signInButton(b.v).textContent, "Sign in with GitHub", b.v.said());
b = await boot("?code=c&state=s", "k", { place: atGithub, me: [401, "sign in first"] });
await b.release();
assert.equal(signInButton(b.v).textContent, "Sign in with GitHub", b.v.said());
// Catches: the polls that asked nothing while "place" stayed unanswered counted as an answer, so the first failure
// after "Try again" gives an age of nothing instead of saying that nothing came.
b = await boot("?code=c&state=s", "k", { place: new Error("no answer"), environments: new Error("no answer") });
await b.tick(); // a poll goes on while the page knows nothing, and asks nothing
delete b.answers.place; // "Try again" gets an answer this time
b.v.nodes.app.children[0].children[0].children.at(-1).onclick();
await b.release();
assert(b.v.said().includes("The server doesn't answer|no answer|Try again"), b.v.said());
assert.equal(b.shown(), false, "the bar gives an age for a page that was never drawn");
// Catches: an empty page that says nothing, an age about nothing in the bar, and a page of no answer that stays once
// the server answers again. The first "environments" fails, once without an answer and once from behind one.
for (const [no, why] of [[new Error("no answer"), "no answer"], [[503, "no pod"], "no pod"]]) {
  b = await boot("?code=c&state=s", "k", { environments: no });
  await b.release();
  assert.equal(b.drawn(), 0, "the page of environments stands before anything was heard");
  assert.equal(b.shown(), false, "the bar gives an age for a page that was never drawn");
  assert(b.v.said().includes(`The server doesn't answer|${why}|Try again`), b.v.said());
  delete b.answers.environments; // the server answers: one poll goes by, nobody clicks anything
  await b.tick();
  assert.equal(b.drawn(), 1, "the first answer doesn't draw over the page of no answer");
  assert(!b.v.said().includes("The server doesn't answer"), b.v.said());
  assert(b.v.said().includes("the page of environments"), b.v.said());
}
// Answers that are given by hand: each question takes the next one of the list.
const byHand = () => {
  const give = [];
  return [give, () => new Promise((yes, no) => give.push({ yes, no }))];
};
const unheard = async () => {
  const b = await boot("?code=c&state=s", "k", { environments: new Error("no answer") });
  await b.release();
  return b;
};
const page = b => b.v.nodes.app.children[0];
// Catches: a page that empties while the next question is still open, and one drawn anew by every failure, which takes
// the focus from "Try again".
b = await unheard();
let stood = page(b), [give, pending] = byHand();
b.answers.environments = pending;
await b.tick();
assert(page(b) === stood && b.v.said().includes("The server doesn't answer|no answer|Try again"), b.v.said());
give[0].no(new Error("still no answer"));
await b.release(); // lets the answer come in, without a poll
assert(page(b) === stood, "a failed poll draws the page anew");
assert(b.v.said().includes("The server doesn't answer|still no answer|Try again"), b.v.said());
// Catches: a page drawn by a change of the address that isn't counted, so the next failure draws over it.
b = await unheard();
delete b.answers.environments;
b.v.page.window.onhashchange();
await b.release(); // no poll: it would do the drawing itself
assert(b.v.said().includes("the page of environments"), b.v.said());
b.answers.environments = new Error("no answer");
await b.tick();
assert(b.v.said().includes("the page of environments"), "a failed poll draws over what a change of the address drew");
assert.equal(b.line().textContent, "No answer from the server: this is from just now.");
// Catches: an answer that a later poll overtook, so that drew nothing, counted as heard.
b = await unheard();
[give, pending] = byHand();
b.answers.environments = pending;
await b.tick();
await b.tick();
give[0].yes([200, []]);
await b.release();
give[1].no(new Error("no answer"));
await b.release();
assert.equal(b.drawn(), 0);
assert.equal(b.shown(), false, "the bar gives an age for a page that was never drawn");
assert(b.v.said().includes("The server doesn't answer|no answer|Try again"), b.v.said());
// Catches: a server that says no after it didn't answer, and a page that goes on saying that it doesn't.
b = await unheard();
b.answers.environments = [403, "no"];
await b.tick();
assert(!b.v.said().includes("The server doesn't answer"), b.v.said());
assert.equal(b.v.nodes.error.textContent, "no");
// Catches: a page that empties once the environments are there, while the one that is asked for is still on its way.
b = await unheard();
[give, pending] = byHand();
Object.assign(b.v.page, { route: () => ({ page: "ns", ns: "a" }), nsPath: ns => "environments/" + ns });
Object.assign(b.answers, { environments: [200, [{ name: "a" }]], "environments/a": pending });
await b.tick();
assert.equal(give.length, 1, "the view isn't asked");
assert(b.v.said().includes("The server doesn't answer|no answer|Try again"), b.v.said());
// "Try again" while a poll is still open. Catches: that poll drawing a page on which nothing is asked any more, taking
// the page of "place" away, or writing its own reason on it.
const tryAgain = b => page(b).children[0].children.at(-1).onclick();
for (const late of [[200, []], [403, "no"], new Error("the poll's reason")]) {
  b = await unheard();
  [give, pending] = byHand();
  b.answers.environments = pending;
  await b.tick();
  b.answers.place = new Error("no place");
  tryAgain(b);
  await b.release();
  late instanceof Error ? give[0].no(late) : give[0].yes(late);
  await b.release();
  assert.equal(b.drawn(), 0, "a poll from before draws over the page of no place");
  assert(b.v.said().includes("The server doesn't answer|no place|Try again"), b.v.said());
}
// Catches: an age in the bar, at once or later, over the page of no answer, for what a poll drew while "place" was open.
b = await unheard();
let [givePlace, pendingPlace] = byHand();
b.answers.place = pendingPlace;
tryAgain(b);
delete b.answers.environments;
await b.release();
b.v.page.state.starting = false; // the interval of boot() polls all the same
b.v.page.window.onhashchange(); // draws while "place" is open
await b.release();
assert.equal(b.drawn(), 1);
b.answers.environments = new Error("no answer");
await b.tick();
assert.equal(b.shown(), true);
givePlace[0].no(new Error("no place"));
await b.release();
assert.equal(b.shown(), false, "the bar gives an age over the page of no place");
delete b.answers.place;
tryAgain(b);
await b.release();
assert(b.v.said().includes("The server doesn't answer|no answer|Try again"), b.v.said());
assert.equal(b.shown(), false, "the bar gives an age of what was drawn before the page knew nothing");
// Catches: the page saying the server doesn't answer when it is there and only said no.
b = await boot("?code=c&state=s", "k", { environments: [403, "no"] });
await b.release();
assert(!b.v.said().includes("The server doesn't answer"), b.v.said());
assert.deepEqual([b.v.nodes.error.textContent, b.shown()], ["no", false], "an answer that says no is taken as no answer");
// Catches: a first question that is refused leaving an empty page, one that says the server doesn't answer when it is
// there and only said no, one without the reason, and one that stops asking once the server answers.
for (const path of ["environments", "jobs"]) {
  b = await boot("?code=c&state=s", "k", { [path]: [403, "you aren't approved for this installation"] });
  await b.release();
  assert.equal(b.drawn(), 0, `the empty page stands when ${path} is refused`);
  assert(b.v.said().includes("The page can't be drawn|you aren't approved for this installation|The page asks again by itself"), b.v.said());
  assert(!b.v.said().includes("The server doesn't answer"), b.v.said());
  assert.equal(b.v.nodes.error.textContent, "you aren't approved for this installation", `the reason of the refused ${path}`);
  assert.equal(b.shown(), false, `the bar gives an age for a page that ${path} left undrawn`);
  delete b.answers[path]; // the server answers after all: one poll goes by, nobody clicks anything
  await b.tick();
  assert.equal(b.drawn(), 1, `the first answer doesn't draw over the page ${path} refused`);
  assert(!b.v.said().includes("can't be drawn"), b.v.said());
}
// Catches: a poll that is refused only after signing out, drawing its page over the one that asks to sign in.
b = await boot("?code=c&state=s", "k", { environments: new Error("no answer") });
await b.release();
assert(b.v.said().includes("The server doesn't answer"), b.v.said());
let refuse;
b.answers.environments = () => new Promise(r => { refuse = r; });
await b.tick(); // on its way
b.v.page.signedOut("");
refuse([403, "no"]);
await b.release();
assert(!b.v.said().includes("can't be drawn"), b.v.said());
assert(b.v.said().includes("Sign in"), b.v.said());
// Catches: a first answer that the page doesn't count as one, so the poll after it says the server doesn't answer over
// the page it drew itself.
b = await boot("?code=c&state=s", "k");
await b.tick();
await b.release();
assert.equal(b.drawn(), 1);
b.answers.environments = new Error("no answer");
await b.tick();
assert(b.v.said().includes("the page of environments"), "the first answer isn't taken as an answer");
assert.equal(b.line().textContent, "No answer from the server: this is from just now.", "the bar says nothing after the first answer");
// Catches: "this is from 5 hours ago" over an empty page, the hours being those of the approval that came in between.
b = await boot("?code=c&state=s", "k");
await b.tick();
await b.release();
b.v.page.state.me = { login: "bea", state: "waiting", since: "2026-01-02T03:04:05Z" };
b.v.page.waitingPage(); // the page of who waits, and hours of it before the approval takes it away
b.later(5 * 60 * 60e3);
await b.v.page.approved();
b.answers.environments = new Error("no answer");
await b.tick();
assert.equal(b.shown(), false, "the bar gives an age of what the page never heard");
assert(b.v.said().includes("The server doesn't answer|no answer|Try again"), b.v.said());
// Catches: a line in the bar that a screen reader never hears, or one that stands there before the page has a word from the server.
const inBar = read("../internal/ui/static/index.html").match(/<p id="stale"[^>]*>/)?.[0] || "";
assert(inBar.includes('role="status"') && inBar.includes("hidden"), `the line in the bar: ${inBar}`);
// Catches: old statuses that look new when the server stops answering, and a bar that still says so once it answers.
b = await boot("?code=c&state=s", "k");
await b.tick();
await b.release();
assert.equal(b.drawn(), 1);
b.later(5 * 60e3); // five minutes of polls that are answered
await b.tick();
assert.equal(b.shown(), false, "the bar speaks after a poll that was answered");
b.later(5 * 60e3); // and then the server stops answering
b.answers.environments = new Error("no answer");
await b.tick();
assert.equal(b.shown(), true, "the bar says nothing when the server gives no answer");
assert.equal(b.line().textContent, "No answer from the server: this is from 5 minutes ago.");
assert(b.v.said().includes("the page of environments"), "a poll that gets no answer takes the page away");
b.later(5 * 60e3);
await b.tick();
assert.equal(b.line().textContent, "No answer from the server: this is from 10 minutes ago.", "the bar stops at one poll that gets no answer");
delete b.answers.environments;
await b.tick();
assert.equal(b.shown(), false, "the bar says it is stale after the server answered again");
b.answers.environments = [403, "the people can't be read"]; // an answer: the server is there and said no
await b.tick();
assert.equal(b.shown(), false, "the bar speaks of an answer that came with a status");
// Catches: a server that is away behind what answers for it, whose old statuses then look new.
for (const status of [500, 502, 503]) {
  delete b.answers.environments;
  await b.tick();
  b.later(5 * 60e3);
  b.answers.environments = [status, "no pod"];
  await b.tick();
  assert.equal(b.shown(), true, `the bar says nothing on a ${status}`);
  b.answers.environments = [403, "no"]; // nothing new is drawn by it
  b.later(5 * 60e3);
  await b.tick();
  assert.equal(b.shown(), true, `a 403 after a ${status} takes the line away`);
  b.answers.environments = new Error("no answer");
  await b.tick();
  assert.equal(b.line().textContent, "No answer from the server: this is from 10 minutes ago.", `after a ${status}`);
}
// Catches: the bar talking over the page of who waits, or of who is signed out.
b.answers.environments = new Error("no answer");
await b.tick();
assert.equal(b.shown(), true, "the bar goes quiet while the server gives no answer");
b.v.page.waitingPage();
assert.equal(b.shown(), false, "the bar speaks on the page of who waits");
b.v.page.state.waiting = false;
await b.tick();
assert.equal(b.shown(), true, "the bar stops speaking for good");
const onItsWay = b.tick(); // a poll that fails only after the page asks to sign in
b.v.page.signedOut("");
assert.equal(b.shown(), false, "the bar speaks on the page of who is signed out");
await onItsWay;
assert.equal(b.shown(), false, "a poll that was on its way speaks on the page of who is signed out");

// Catches: one 503 leaving the page without the name and "Sign out", a page that doesn't say that it waits, one that asks
// anything else meanwhile, and one that needs a new sign-in or keeps the waiting text after the approval. The three zones
// catch a page that puts the instant in its own zone, and a check here that reads it in the zone of the machine.
const zoneWas = process.env.TZ;
for (const zone of ["UTC", "Pacific/Kiritimati", "America/Los_Angeles"]) {
  process.env.TZ = zone;
  const answers_ = { me: [503, "who may sign in can't be read; try again"] }, seen = [];
  const nextAnswers = [[200, { login: "bea", state: "waiting", since: "2026-01-02T03:04:05Z" }], [200, { login: "bea" }]];
  v = await visit("", { session: "s", answer: answers_, wait: (next, ms, { said }) => { if (ms !== 10000 || !nextAnswers.length) return; seen.push(said()); answers_.me = nextAnswers.shift(); next(); } });
  assert.deepEqual([v.on, v.sent.map(s => s[0]).join(), v.page.state.waiting], [true, "/api/me,/api/me,/api/me", false], zone);
  assert(seen[1].includes(`Waiting for approval|bea, you asked to be let in on ${momentOf("2026-01-02T03:04:05Z")}. An admin`) && seen[1].includes("bea"), `${zone}: ${seen[1]}`);
  v.menu(); // "Sign out" stands under the name
  assert(v.said().includes("bea|Connect|Sign out") && !v.said().includes("Waiting for approval"), `${zone}: ${v.said()}`);
}
if (zoneWas === undefined) delete process.env.TZ; else process.env.TZ = zoneWas;
// Catches: a page that waits for good after a lost connection or a gateway's error, though it says that it goes on.
const flaky = { me: [200, { login: "bea", state: "waiting", since: "2026-01-02T03:04:05Z" }] };
const then_ = [new Error("Failed to fetch"), [502, "no server"], [200, { login: "bea" }]];
v = await visit("", { session: "s", answer: flaky, wait: (next, ms) => { if (ms !== 10000 || !then_.length) return; flaky.me = then_.shift(); next(); } });
assert.deepEqual([v.on, v.sent.length, v.page.state.waiting], [true, 4, false]);
// Catches: who was blocked with kubectl, and kept their session, reading that they wait and that the page goes on.
let toBlocked, blockedMenu; // asserted outside: what is thrown in there, the page catches
v = await visit("", { session: "s", answer: { me: [200, { login: "bea", state: "blocked" }] },
  wait: (next, ms, { said, page }) => {
    if (ms !== 10000) return;
    toBlocked = said();
    const all = e => [e, ...(e.children || []).flatMap(all)], who = page.$("who");
    all(who).find(e => e.tag === "button").onclick();
    blockedMenu = all(who).find(e => e.id === "menu").children.map(e => e.textContent);
    page.signedOut(""); next();
  } });
// Catches: "Connect" for who isn't approved, in the menu at the name.
assert.deepEqual(blockedMenu, ["Sign out"]);
assert(toBlocked.includes("Not approved|You aren't approved for this installation; ask an admin."), toBlocked);
// Catches: who is blocked on the page, so that their session is gone, and still sees that they wait, or a page that goes
// on asking; and a new sign-in that doesn't show why it gives nothing.
const blocked = { me: [200, { login: "bea", state: "waiting", since: "2026-01-02T03:04:05Z" }] };
v = await visit("", { session: "s", answer: blocked, wait: (next, ms) => { if (ms === 10000) { blocked.me = [401, "sign in first"]; next(); } } });
assert.deepEqual([v.on, v.local.size, v.sent.length], [false, 0, 2]);
assert(v.said().includes("Sign in") && !v.said().includes("Waiting for approval"), v.said());
v = await visit("?code=c&state=s", { key: "k", answer: { session: [403, "You have no access"] } });
assert(v.said().includes("You have no access|Sign in"), v.said());
// Catches: a page that goes on asking after "Sign out" while it waits.
v = await visit("", { session: "s", answer: { me: [200, { login: "bea", state: "waiting", since: "2026-01-02T03:04:05Z" }] },
  wait: (next, ms, { page }) => { if (ms === 10000) { page.signedOut(""); next(); } } });
assert.deepEqual([v.on, v.sent.length, v.nodes.who.children.length], [false, 1, 0]);
// Catches: "me" that says no or nothing leaving an empty page that goes on asking, one that says only the browser's own
// words, one that gives no way out, and one that can't be left without a new sign-in.
for (const [no, why] of [[[403, "the list of people can't be read"], "the list of people can't be read"], [[500, "no pod"], "no pod"], [new Error("no answer"), "no answer"]]) {
  const said_ = [], answers_ = { me: no };
  v = await visit("", { session: "s", answer: answers_, wait: (next, ms, { said }) => { if (ms !== 10000) return; said_.push(said()); answers_.me = [200, { login: "bea" }]; next(); } });
  assert(said_[0].includes(`Who you are can't be read|${why}|The page asks again by itself.|Sign out`), `${why}: ${said_[0]}`);
  assert.deepEqual(v.sent.map(s => s[0]), ["/api/me", "/api/me"], "the page doesn't ask again by itself");
  assert(v.said().includes("bea"), "the page goes on by itself once the server can say who is here");
}
// Catches: a way out that isn't there, one that needs to know who is signed in, and an answer that was still on its way
// drawing that page back over the one that asks to sign in.
let out_;
v = await visit("", { session: "s", answer: { me: [503, "no pod"] }, wait: (next, ms, { page }) => {
  if (ms !== 10000) return;
  const all = e => [e, ...(e.children || []).flatMap(all)];
  out_ = all(page.$("app")).find(e => e.textContent === "Sign out");
  out_.onclick();
  next();
} });
assert(out_, "the page gives a way out");
assert.deepEqual(v.sent.find(s => s[0] === "/api/signout").slice(1, 3), ["Bearer s", "{}"], "signing out without knowing who it is");
assert.deepEqual([v.on, v.local.size], [false, 0], "the session is gone from the browser");
assert(v.said().includes("Sign in") && !v.said().includes("Who you are can't be read"), v.said());
// Catches: a choice of teams that isn't there, sends nothing or another team, or is drawn anew at every look, so that it
// closes under somebody's hand; and one that doesn't show what holds after it changed elsewhere.
const picking = { login: "bea", state: "waiting", since: "2026-01-02T03:04:05Z", teams: ["blue", "green"] };
const picks = { me: [200, picking] }, choices = [];
const chosen = e => e?.onchange ? e : e?.children?.map(chosen).find(Boolean);
v = await visit("", { session: "s", answer: picks, wait: (next, ms, { page }) => {
  if (ms !== 10000) return;
  choices.push(chosen(page.$("app")));
  if (choices.length === 1) { choices[0].value = "blue"; choices[0].onchange().then(next); return; }
  if (choices.length === 2) picks.me = [200, { ...picking, team: "blue" }];
  if (choices.length === 3) picks.me = [200, { ...picking, team: "green" }];
  if (choices.length === 4) page.signedOut("");
  next();
} });
assert.deepEqual(choices[0].children.map(o => o.value), ["", "blue", "green"]);
assert.deepEqual(v.sent.filter(s => s[2]).map(s => s.slice(0, 1).concat(s[2])), [["/api/me", '{"team":"blue"}']]);
assert.deepEqual([choices[1] === choices[0], choices[2] === choices[0], choices[3] === choices[0], choices[3]?.value], [true, true, false, "green"]);
// Catches: a pick that fails and leaves the choice showing what nobody keeps, without a word.
const unpicked = () => [200, { ...picking, team: undefined }], failing = { me: unpicked() }, tried = [], noneSaid = [];
v = await visit("", { session: "s", answer: failing, wait: (next, ms, { page }) => {
  if (ms !== 10000) return;
  tried.push(chosen(page.$("app")));
  if (tried.length === 1) {
    page.fail = e => e && noneSaid.push(e.message);
    failing.me = [503, "the choice can't be written down; try again"];
    tried[0].value = "blue";
    tried[0].onchange().then(() => { failing.me = unpicked(); next(); });
    return;
  }
  page.signedOut("");
  next();
} });
assert.deepEqual([noneSaid, tried[1] === tried[0], tried[1].value], [["the choice can't be written down; try again"], false, ""]);
assert(!/innerHTML|outerHTML|insertAdjacentHTML|document\.write/.test(app), "text from the cluster may only be set as text");

// Every api(...) in app.js, with sample values for the variables it uses. An unknown variable fails too: add it here.
assert.equal(app.match(/\bfetch\(/g).length, 1, "app.js must only fetch in api()");
await ask("environments/sam-dev", { action: "deploy", repo: "shop", ref: "main" });
const w = { kind: "Deployment", name: "shop-web" };
const sample = { ns: "sam-dev", p: { key: "0123456789abcdef0123", name: "sam" }, w, node: { name: "shop", job: { id: 1 } }, item: { name: "shop" }, open: { item: { name: "shop" } }, at: { ns: "sam-dev" }, from: 0, body: undefined, job: { id: "1" }, run: { id: "5a1e2b3c", job: "run-shop-5a1e2b3c" }, wanted: "", name: { value: "sam" }, who: { number: "1", login: "sam" }, team: "blue", choice: { value: "blue" }, repositories: [], now: { chosen: [] }, encodeURIComponent };
sample.nsPath = (name, rest = "") => "environments/" + name + rest;
let calls = 0;
for (const { index } of app.matchAll(/(?<!function )\bapi\(/g)) {
  let end = index + 4;
  for (let depth = 1; depth; end++) depth += { "(": 1, ")": -1 }[app[end]] || 0;
  const args = app.slice(index + 4, end - 1);
  if (/^"(login|session|signout|terminal|policy|audit|cluster|catalog\/organisations)\b/.test(args)) continue; // the server's page only: the demo is the UI on a laptop
  let path;
  try { [path] = vm.runInNewContext(`[${args}]`, sample); } catch (e) { assert.fail(`can't check api(${args}): ${e.message}`); }
  await ask(path);
  calls++;
}

// A service waits for the infra of its own repository, not for that of a neighbour.
await ask("environments/showcase", { action: "sleep" });
// Catches: a demo that shows empty logs for what sleeps.
const sleeper = (await env("showcase")).workloads.find(x => x.asleep);
const refused = await fetch("/api/environments/showcase/logs/" + sleeper.name);
assert.deepEqual([refused.ok, await refused.text()], [false, `${sleeper.name} sleeps; "ploceus wake -n showcase" starts it`]);
await ask("environments/showcase", { action: "wake" });
const waits = new Set();
await pass(60, async () => { const all = (await env("showcase")).workloads.filter(x => x.kind !== "PersistentVolumeClaim"); all.forEach(x => waits.add(x.queued)); return all.every(x => x.ready === 1); });
assert(waits.has("waits for opensearch") && waits.has("waits for postgres, redis"), [...waits].join());

// Every action: written out, or given to a helper such as run("sleep").
const helpers = [...app.matchAll(/const (\w+) = action =>/g)].map(m => m[1] + "\\(");
const actions = new Set([...app.matchAll(new RegExp(`(?:\\baction: |(?<!\\.)\\b(?:${helpers.join("|")}))"(\\w+)"`, "g"))].map(m => m[1]));
assert(calls > 5 && actions.size > 5, "found too few calls in app.js");
for (const serverOnly of ["set", "times"]) assert(actions.delete(serverOnly), serverOnly);
const last = ["destroy", "delete"];
for (const action of [...actions].filter(a => !last.includes(a) && a !== "cancel").concat(last.filter(a => actions.has(a)))) {
  if (action === "install") {
    await ask("shared", { action, version: "" });
    continue;
  }
  if (action === "add") {
    await ask("people", { action, number: "1001", login: "eve", team: "blue" });
    continue;
  }
  if (action === "stop") continue; // the seeded run and its stop have a check of their own
  const person = ["approve", "refuse", "block", "unblock", "appoint", "dismiss"].includes(action), team = ["make", "admin", "member", "drop", "remove", "limit", "catalog"].includes(action);
  await ask(person ? "people/0123456789abcdef0123" : team ? "teams/blue" : "environments/showcase", { action, owner: "sam", repo: "search", ref: "", workload: "search", confirm: action === "delete" ? "showcase" : "search" });
  await pass(90, async () => (await ask("jobs")).every(j => !j.running));
}

// Catches: a demo that cancels a later install of the name.
const { id: install } = await ask("shared", { action: "install" });
await assert.rejects(async () => ask("shared", { action: "cancel", job: install, uid: "gone" }), /it already ended/);
await ask("shared", { action: "cancel", job: install, uid: (await ask("jobs")).find(j => j.id === install).uid });

// Catches: a demo that refuses a taken name in other words than the server.
await assert.rejects(async () => ask("environments/" + ns, { action: "create", owner: "somebody-else" }), /environment "[\w-]+" belongs to another person, shown as \S+; pick another name/);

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
assert.match((await ask("jobs/" + id + "?from=0")).text, /note: orders-worker: no readiness probe[^]*==> \S+ Done\ntook [\d.]+ s\n/);
assert.deepEqual((await apps()).filter(x => x.noProbe).map(x => x.name), ["orders-worker"]); // Catches: a demo that shows no note or no mark.
assert.deepEqual([(await env(ns)).deploys.orders.state, (await env(ns)).deploys.orders.applied], ["done", true]);
assert((await apps()).every(x => x.ready === 1));
// A second deploy of the same branch skips the build and the wait, another branch of the repository does not.
for (const [ref, skips] of [["main", true], ["feature/split-delivery", false]]) {
  const { id } = await ask("environments/" + ns, { action: "deploy", repo: "orders", ref });
  await pass(90, async () => !(await ask("jobs/" + id + "?from=0")).running);
  const { text } = await ask("jobs/" + id + "?from=0");
  assert.deepEqual([text.includes("not built again"), text.includes("already run")], [skips, skips], ref);
}
// Catches: a demo that takes a version git doesn't know, so that the page sends one off and it fails in the job.
await assert.rejects(async () => ask("environments/" + ns, { action: "deploy", repo: "orders", ref: "feature/nothing" }), /unknown ref feature\/nothing/);
assert(!(await ask("jobs")).some(j => j.repo === "orders" && j.running), "and no job starts for it");
// Catches: a demo where a cancelled deploy goes on, ends well or doesn't say that it was cancelled.
const { id: stopped } = await ask("environments/" + ns, { action: "deploy", repo: "shop", ref: "main" });
// Catches: a demo that cancels a later job of the name, or lists no UID to say which one is meant.
const stoppedJob = (await ask("jobs")).find(j => j.id === stopped);
assert(stoppedJob.uid, "a listed job names its UID");
await assert.rejects(async () => ask("environments/" + ns, { action: "cancel", job: stopped, uid: "gone" }), /it already ended/);
assert(!(await ask("jobs")).find(j => j.id === stopped).cancelled);
await ask("environments/" + ns, { action: "cancel", job: stopped, uid: stoppedJob.uid });
assert((await ask("jobs")).find(j => j.id === stopped).cancelled);
await pass(10, async () => !(await ask("jobs/" + stopped + "?from=0")).running);
const { shop } = (await env(ns)).deploys;
assert.deepEqual([(await ask("jobs/" + stopped + "?from=0")).failed, shop.state, shop.reason], [true, "failed", "stopped before the end"]);
await assert.rejects(async () => ask("environments/" + ns, { action: "cancel", job: stopped }), /it already ended/);
await assert.rejects(async () => ask("environments/" + ns, { action: "cancel", job: "none" }), /there is no deploy or removal none/);
// Catches: a demo without times after a deploy or a wake.
const measured = await env(ns);
const stepsOf = list => list[0].steps.map(s => s.name).join();
assert.equal(measured.times.orders.length, 3);
assert.match(stepsOf(measured.times.orders), /^Check out,Read manifest,Prepare infra,.*Build service,.*Wait until it runs$/);
assert(measured.workloads.some(x => x.infra && x.wakes.length && stepsOf(x.wakes) === "In the queue,Starting"));
// Catches: a tab Times that shows nothing, or not the steps of what is on the page.
state.view = measured;
Object.assign(state, { jobs: [], items: [], envs: [], tab: "times" });
const woken = measured.workloads.find(x => x.infra && x.wakes.length);
const inSeconds = steps => (steps.reduce((sum, s) => sum + s.ms, 0) / 1000).toFixed(1) + " s";
for (const [key, list, step] of [["env/orders", measured.times.orders, "Build service"], [`${woken.kind}/${woken.name}`, woken.wakes, "Starting"]]) {
  model.route = () => ({ key });
  model.detail(ns);
  const page = texts(box), latest = text => page[page.indexOf(text) + 1]; // a row: its title, then the latest first
  assert.equal(latest(step), inSeconds(list[0].steps.filter(s => s.name === step)), `${key}: ${page.join("|")}`);
  assert.equal(latest("Total"), inSeconds(list[0].steps), `${key}: ${page.join("|")}`);
}
// Catches: a wake that was cut off reads as a very fast one.
const queued = { name: "In the queue", ms: 2000 };
const cells = texts(model.timesTable([{ at: "", steps: [queued, { name: "Starting", ms: 3000 }] }, { at: "", steps: [queued] }]));
assert.deepEqual(cells.slice(cells.indexOf("Total")), ["Total", "5.0 s"]);
// Catches: a tab Logs that stops asking once it is told why there are none, so a wake never brings them.
const replies = [async () => { throw new Error("web sleeps"); }, async () => ({ output: "up" })], drawn = [];
const pane = { replaceChildren: (...all) => { pane.box = all.at(-1); } };
const logsTab = vm.createContext({
  el: (tag, props, ...children) => Object.assign(element(tag, props, ...children), { childNodes: [] }),
  api: () => replies.shift()(), nsPath: (ns, path) => ns + path, localStorage: { getItem: () => null }, document: {},
  setTimeout: next => { drawn.push(texts(pane.box).join()); next(); },
});
vm.runInContext(piece("async function workloadLogs", "/* The catalog, and what it can go into"), logsTab);
await logsTab.workloadLogs(pane, ns, { name: "web" }, () => drawn.length < 2);
assert.deepEqual(drawn, ["web sleeps", "up"]);
// Catches: a button on the server that changes what who looks may not change, one that stays after the right went, one
// that is gone on a laptop, a "false" on the page where a button was left out, and a deploy offered to an environment
// that may not be changed.
const spot = {}, shown_ = () => ({ dataset: {}, children: [], contains: () => false, querySelector: () => null, querySelectorAll: () => [], setAttribute() {}, focus() {},
  replaceChildren(...all) { assert(all.every(c => typeof c === "object" || typeof c === "string"), "drawn: " + all); this.children = all; }, after(menu) { this.menu = menu; } });
const rights = vm.createContext({ ownName: () => "", state: {}, last: () => "a", go: () => {}, el: element, icon: name => element("svg", { name }), button: (textContent, _, onclick, props = {}) => ({ textContent, ...props, children: [] }),
  $: id => id === "menu" ? null : spot[id] ||= shown_(), document: { addEventListener() {}, title: "", querySelector: () => spot.nav ||= shown_() }, setTimeout: () => 0, guarded: f => f, dot: () => "", badge: () => "", closePanel: () => {},
  deployLogs: async () => {}, workloadLogs: async () => {}, searchBox: () => element("div"), panelHead: () => element("div"), api: path => path === "teams" ? Promise.resolve([]) : new Promise(() => {}), fail: () => {} });
vm.runInContext(piece("function valueForm(", "/* Small dialogs */") + piece("const later =", "function route(") + piece("const deployAway", "const last =") + piece("const isAdmin", "async function requests(") + piece("/* Model", "/* Namespace page */") +
  piece("function drawActions", "// An environment that the server may not") + piece("let tipOf = null", "function drawTree(") + piece("let menuButton", "async function showText") + piece("/* The catalog, and what it can go into", "/* Values that somebody else") +
  piece("const environmentBar", "function takeSignIn(") + piece("/* Admin pages", "/* `ploceus login`") +
  "const panels = {" + piece("  workspace() {", "  connect() {") + "};", rights);
const part_ = (name, repo, more) => ({ kind: "Deployment", name, repo, wanted: 1, ready: 1, trouble: { state: "", reason: "" }, ...more });
const offers = async (cluster, may, closed, asleep = true) => {
  Object.assign(rights.state, { cluster, noDeploys: false, tab: "logs", items: [{ name: "shop", description: "", needs: [], blocker: "", teams: ["blue"] }],
    envs: [{ name: "a", team: "blue", person: "o", deleteAt: "2099-01-01T00:00:00Z", volumes: 0, may, closed, times: { own: {}, policy: { sleepAfter: "8h", deleteAfter: "7d" } } }], jobs: [{ id: "7", ns: "a", repo: "shop", kind: "deploy", running: true, started: since(1) }],
    view: { workloads: [part_("web", "shop"), part_("db", "", asleep ? { asleep: true, wanted: 0 } : { queued: "waits for its turn" })], repos: { shop: { ref: "main" } }, deploys: {}, times: {}, infra: { version: "", components: [] } } });
  const all = [];
  for (const draw of ["drawActions", "drawHead", "drawTrouble", "drawEnding", "drawWake"]) rights[draw]("a");
  for (const key of ["env/shop", "Deployment/web"]) {
    rights.route = () => ({ key });
    rights.detail("a");
    all.push(...texts(spot.detail));
  }
  vm.runInContext('workspace = { ns: "a" }', rights);
  const panel = vm.runInContext("panels.workspace()", rights);
  all.push(...["actions", "nshead", "trouble", "ending", "wake"].flatMap(id => texts(spot[id])), ...panel.flatMap(texts));
  if (panel[1].children.some(b => b.textContent === "Sleep settings")) all.push(...texts(await rights.sleepForm("a", { stands: () => true, close: () => {} })));
  const offered = ["Closed", "Cancel, back to sleep", "Workspace", "Extend", "Wake", "Sleep settings", "Sleep now", "Persistent", "Sleep after, without use", "Save", "Share", "Redeploy", "Delete environment", "Cancel", "Deploy again", "Remove", "Restart", "Deploy"];
  return offered.filter(b => all.includes(b));
};
const times_ = ["Persistent", "Sleep after, without use"];
const everything = ["Workspace", "Extend", "Wake", "Sleep settings", "Sleep now", ...times_, "Save", "Delete environment", "Cancel", "Deploy again", "Remove", "Restart", "Deploy"];
// Catches: sharing offered on a laptop, where nobody signs in, or to who may not delete the environment.
const served = everything.toSpliced(8, 0, "Share", "Redeploy");
assert.deepEqual(await offers(false, undefined), everything, "a laptop");
// Catches: the panel hidden where nothing can be deployed, so nothing on the page says why not; a member who may only
// look without the times, or with a "Save".
const looks = ["Workspace", "Sleep settings", ...times_];
assert.deepEqual(await offers(true, []), looks, "may only look, right after who may all");
assert.deepEqual(await offers(true, ["change", "own", "times"]), served, "the rights came back");
assert.deepEqual(await offers(true, undefined), looks, "no may on the server");
// "Cancel" stands for the running deploy here, and "Save" for nobody who may set no times.
assert.deepEqual(await offers(true, ["change"]), ["Workspace", "Extend", "Wake", "Sleep settings", "Sleep now", ...times_, "Cancel", "Deploy again", "Remove", "Restart", "Deploy"]);
assert.deepEqual(await offers(true, ["own"]), [...looks, "Share", "Redeploy", "Delete environment"]);
// "Cancel" is here that of the window "Sleep settings".
assert.deepEqual(await offers(true, ["times"]), [...looks, "Save", "Cancel"].toSorted((a, b) => everything.indexOf(a) - everything.indexOf(b)));
// Catches: a laptop that starts to look at `may`.
assert.deepEqual(await offers(false, ["times"], false, false), await offers(false, undefined, false, false));
// Catches: a closed environment without its badge, or a button for what is refused there, also on a page that was open
// when it was closed; and one that stays without its buttons after it was opened.
const stillOffered = ["Closed", "Workspace", "Extend", "Sleep settings", ...times_, "Save", "Share", "Redeploy", "Delete environment", "Cancel"];
assert.deepEqual(await offers(true, ["change", "own", "times"], true), stillOffered, "closed");
assert(!texts(spot.wake).some(t => /Volumes are kept|calls off/.test(t)), "a closed one that will be deleted keeps no volume: " + texts(spot.wake));
assert.deepEqual(await offers(true, ["change", "own", "times"], false), served, "open again");
const onLaptop = stillOffered.filter(b => !["Share", "Redeploy"].includes(b));
assert.deepEqual(await offers(false, undefined, true), onLaptop, "closed, on a laptop");
const waiting = await offers(false, undefined, false, false);
assert(["Sleep now", "Cancel, back to sleep"].every(b => waiting.includes(b)), "open, what sleeps and what waits");
assert.deepEqual(await offers(false, undefined, true, false), onLaptop, "closed while it waits");
// Catches: the button of the panel that stands open drawn again as if it were shut, or the panel opened for an
// environment that isn't on the page: the button of the one that is there says nothing is open.
const theButton = () => beneath(spot.actions).find(e => e.textContent === "Workspace")["aria-expanded"];
const redrawButtons = () => { delete spot.actions.dataset.stamp; rights.drawActions("a"); };
spot.drawer.dataset.panel = "workspace";
redrawButtons();
assert.equal(theButton(), "true", "the panel stands, so the button says so");
spot.drawer.dataset.panel = "local";
redrawButtons();
assert.equal(theButton(), "false", "another panel stands");
delete spot.drawer.dataset.panel;
// Catches: "Persistent" open to who the server refuses it, closed to who would undo it, and an environment with more
// than its team may have that looks like any other.
const limited = async more => {
  Object.assign(rights.state, { cluster: true, envs: [{ name: "a", may: ["times"], noKeep: true, ...more }], view: { workloads: [] } });
  delete spot.nshead.dataset.stamp;
  rights.drawHead("a");
  rights.drawTrouble("a");
  const form = await rights.sleepForm("a", { stands: () => true, close: () => {} });
  return [[...texts(spot.nshead), ...texts(spot.trouble), ...texts(form)], beneath(form).find(e => e.type === "checkbox")];
};
const notAllowed = " The limit of the team doesn't allow it.";
let [said_, box_persistent] = await limited();
assert(box_persistent.disabled && !box_persistent.checked && said_.includes(notAllowed) && !said_.includes("Above the limit"), "refused keeping: " + said_);
[said_, box_persistent] = await limited({ persistent: true, aboveLimit: "it is kept for ever" });
assert(!box_persistent.disabled && box_persistent.checked && !said_.includes(notAllowed), "a persistent one can be undone: " + said_);
assert(["Persistent", "Above the limit", "Because it is kept for ever"].every(t => said_.includes(t)), "above: " + said_);
// Catches: a mark in the bar for what is no problem.
assert(!texts(spot.nshead).includes("Persistent"), "the head: " + texts(spot.nshead));
// Catches: an environment that can't expire looks like any other, or whose window has no way out; "Extend" for who may
// not change it, where it doesn't help, or next to the one of the band; and a period that it promises and never keeps.
const stuckEnv = async more => {
  Object.assign(rights.state, { cluster: true, envs: [{ name: "a", may: ["change"], sleepAfter: "8h", deleteAfter: "7d", cantExpire: "it has no record", ...more }], view: { workloads: [] } });
  delete spot.nshead.dataset.stamp;
  delete spot.ending.dataset.stamp;
  rights.drawHead("a");
  rights.drawEnding("a");
  const form = await rights.sleepForm("a", { stands: () => true, close: () => {} });
  return { bar: [...texts(spot.nshead), ...texts(spot.ending), rights.lifetime(rights.state.envs[0])].join("|"), window: texts(form).join("|") };
};
const count = (text, what) => text.split("|").filter(t => t === what).length;
let drawnStuck = await stuckEnv({});
assert.deepEqual([count(drawnStuck.bar, "Can't expire"), count(drawnStuck.bar, "Extend"), count(drawnStuck.window, "Extend")], [1, 0, 1], drawnStuck.bar);
assert(drawnStuck.bar.includes("Because it has no record") && drawnStuck.bar.endsWith("Can't expire: it has no record."), drawnStuck.bar);
assert(drawnStuck.window.includes("Can't expire: it has no record."), drawnStuck.window);
assert.equal(count((await stuckEnv({ may: [] })).window, "Extend"), 0);
assert.equal(count((await stuckEnv({ noExtend: true })).window, "Extend"), 0);
drawnStuck = await stuckEnv({ deleteAt: "2099-01-01T00:00:00Z", volumes: 0, later: true });
assert.deepEqual([count(drawnStuck.bar, "Extend"), count(drawnStuck.window, "Extend")], [1, 0], drawnStuck.bar);
// Catches: a date that the policy doesn't give reads like any other.
assert(drawnStuck.bar.includes("later than the policy gives") && !(await stuckEnv({ deleteAt: "2099-01-01T00:00:00Z", volumes: 0 })).bar.includes("later than"), drawnStuck.bar);
assert(!(await stuckEnv({ cantExpire: undefined })).bar.includes("Can't expire"));
// Catches: a demo without the age, the last use or the date of deletion, or with a date for what is never deleted.
await ask("environments/kept-one", { action: "create", owner: "sam" });
await ask("environments/kept-one", { action: "persist" });
const noneSaidtimes = Object.fromEntries((await ask("environments")).map(e => [e.name, [!!e.created, !!e.lastUse, !!e.goes]]));
assert.deepEqual([noneSaidtimes["sam-dev"], noneSaidtimes["sam-test"], noneSaidtimes["sam-spike"], noneSaidtimes["kept-one"]],
  [[true, true, true], [true, true, true], [true, false, false], [true, true, false]]);
await ask("environments/kept-one", { action: "delete", confirm: "kept-one" });
// Catches: a demo that shows no environment that can't expire, or where "Extend" leaves it so.
const spiked = async () => (await ask("environments")).filter(e => e.cantExpire).map(e => e.name);
assert.deepEqual(await spiked(), ["sam-spike"]);
await ask("environments/sam-spike", { action: "extend" });
assert.deepEqual(await spiked(), []);
// Catches: a clean-up of which the page says nothing, "Open" before it is clean, for who may not or where it is refused,
// a second clean-up offered, and a name of a repository that isn't in the catalog shown.
const shownFor = (env, cluster = true) => {
  Object.assign(rights.state, { cluster, items: [{ name: "shop", description: "", needs: [] }], jobs: [], envs: [{ name: "a", may: ["own"], ...env }],
    view: { workloads: [], repos: { shop: { ref: "main" }, "<img src=x>": {} }, deploys: {}, times: {}, infra: { version: "", components: [] } } });
  delete spot.actions.dataset.stamp;
  delete spot.nshead.dataset.stamp;
  delete spot.trouble.dataset.stamp;
  rights.drawActions("a");
  rights.drawHead("a");
  rights.drawTrouble("a");
  const asking = rights.api;
  rights.api = () => new Promise(() => {}); // the panel reads the catalog and the teams again: no answer here
  vm.runInContext('workspace = { ns: "a" }', rights);
  const row = vm.runInContext("panels.workspace()", rights)[1];
  rights.api = asking;
  return [...texts(spot.actions), ...texts(spot.nshead), ...texts(spot.trouble), ...texts(row)].join("|");
};
for (const [cleanup, badge, open] of [["cleaning", "Cleaning up", false], ["settling", "Almost done", false], ["clean", "Clean", true], [undefined, "Closed", false]]) {
  const said = shownFor({ closed: true, cleanup }).split("|");
  assert(said.includes(badge), cleanup + ": " + said);
  assert.equal(said.includes("Open"), open, cleanup + ": " + said);
  assert.equal(said.includes("Redeploy"), !cleanup, cleanup + ": " + said);
}
assert.match(shownFor({ closed: true, cleanup: "cleaning", left: "pod web comes back" }), /Not clean yet\|pod web comes back/);
assert(!shownFor({ closed: true, cleanup: "clean", may: ["change"] }).split("|").includes("Open"));
assert(!shownFor({ closed: true, cleanup: "clean" }, false).split("|").includes("Open"));
const notHere = shownFor({ closed: true, cleanup: "clean", notOpen: "an admin of team x opens it" });
assert(!notHere.split("|").includes("Open") && notHere.includes("an admin of team x opens it"), notHere);
// Catches: a page that doesn't say that nobody cleaned it up, or who did.
assert.match(shownFor({ closed: true, cleanup: "clean", cleanedBy: "-" }), /Cleaned up by itself, as its owner left/);
assert.match(shownFor({ closed: true, cleanup: "cleaning", cleanedBy: "alice" }), /Cleaned up by alice/);
const dialogs = [];
Object.assign(rights, { dialog: (title, submit, onsubmit, ...content) => dialogs.push([title, ...content.flatMap(c => c ? texts(c) : [])].join("|")) });
vm.runInContext(piece("const again = names", "// The window \"Share\""), rights);
shownFor({ closed: true, cleanup: "clean", cleaned: ["shop", "<img src=x>"], takesOver: "ada" });
rights.openDialog("a");
assert.match(dialogs[0], /Deploy again afterwards: shop\./);
assert(!dialogs[0].includes("<img"), dialogs[0]);
assert.match(dialogs[0], /it becomes ada's/);
// Catches: Escape that closes the panel instead of the menu, or leaves the focus on the menu it took away; and a menu
// that was drawn away along with its button and still counts as open, for the next click or for Escape.
{
  const said = [], on = [], bar = element("div", {}); // what the page did, and what it put on the page to listen
  const find = (e, id) => e.id === id ? e : e.children?.map(c => find(c, id)).find(Boolean) || null;
  const keys = vm.createContext({
    workspace: null, state: {}, el: element, closePanel: () => said.push("panel"), setTimeout: () => 0,
    $: id => id === "menu" ? find(bar, id) : Object.assign(element("div"), { open: false }),
    document: { addEventListener: (what, at) => on.push([what, at]), querySelector: () => ({ hidden: false }) },
  });
  vm.runInContext(piece("let menuButton", "/* Detail panel */") + piece("let tipOf = null", "function cantExpireTag(") + piece('document.addEventListener("keydown"', "window.onhashchange"), keys);
  // Of what the page put there, Escape is heard by the one for the keyboard; a click beside a menu is the other one.
  const press = e => on.filter(([what]) => what === "keydown").at(-1)[1](e);
  const drawn = id => {
    const at = Object.assign(element("button", { id }), { focus: () => said.push("focus " + id) });
    bar.replaceChildren(element("div", {}, at)); // the menu stands beside the button that opened it
    return at;
  };
  let at = drawn("more");
  keys.toggleMenu(at, element("button", { textContent: "Sleep" }));
  press({ key: "Escape" });
  assert.deepEqual([at["aria-expanded"], at.parent.children.length, said], ["false", 1, ["focus more"]], said.join("|"));
  press({ key: "Escape" });
  assert.deepEqual(said, ["focus more", "panel"], said.join("|"));
  keys.toggleMenu(at);
  at = drawn("person");
  keys.toggleMenu(at);
  assert.deepEqual([at["aria-expanded"], !!find(bar, "menu")], ["true", true], "one click opens it");
  keys.toggleMenu(at);
  assert.deepEqual([at["aria-expanded"], !!find(bar, "menu")], ["false", false], "and the next closes it");
  keys.toggleMenu(at);
  drawn("more");
  press({ key: "Escape" });
  assert.deepEqual(said, ["focus more", "panel", "panel"], said.join("|"));
}
// Catches: a menu that hangs off the left edge of the screen, because the bar wrapped and its button stands at the left.
{
  const menus = [], stood = [];
  let stands = 120, wide = 0, stoodAt = 58; // where the browser puts the menu: the page asks, and a stand-in has no layout
  const narrow = vm.createContext({
    state: {}, setTimeout: () => 0, innerWidth: 320, innerHeight: 667, document: { addEventListener() {} },
    el: (tag, props, ...children) => {
      const m = element(tag, props, ...children);
      // what the menu is called while the page measures it, and after: the style of the list must be on it to be measured
      if (props.id === "menu") { m.rect = { left: stands, width: wide, top: stoodAt }; m.getBoundingClientRect = () => { stood.push(m.className || ""); return m.rect; }; menus.push(m); }
      return m;
    },
  });
  vm.runInContext(piece("let menuButton", "/* Detail panel */"), narrow);
  narrow.toggleMenu(element("button", { id: "person" }), element("a", { textContent: "Admin" }));
  assert.equal(menus[0].style.right, "0px", "with room beside it, the menu hangs under its button as the page says");
  stands = -110;
  narrow.toggleMenu(element("button", { id: "more" }), element("button", { textContent: "Sleep" }));
  assert.equal(menus[1].style.right, "-118px", "and stays 8px inside the left edge of the screen");
  // Catches: the list of a choice that hangs at the right edge of its button, or goes past the right edge of the screen
  // when the bar wrapped, or stands there without ever having been measured.
  const forList = () => element("button", { id: "nshead", "aria-haspopup": "listbox" });
  stands = 20; wide = 200;
  narrow.toggleMenu(forList(), element("div", {}));
  assert.deepEqual([menus[2].style.left, menus[2].style.right], ["0px", undefined], "the list hangs at the left edge of its button and nothing corrects the right one");
  assert.deepEqual([stood.at(-1), menus[2].className], ["choices", "choices open"], "it has the style of the list while it is measured, and is put where it stands only after, so that it glides in");
  stands = 250;
  narrow.toggleMenu(forList(), element("div", {}));
  assert.equal(menus[3].style.left, "-138px", "and the list stays 8px inside the right edge of the screen");
  // Catches: a list as high as if the bar had one line, so that it ends below the screen where the bar wrapped.
  for (const top of [58, 96]) {
    stoodAt = top;
    narrow.toggleMenu(forList(), element("div", {}));
    const end = top + parseFloat(menus.at(-1).style.maxHeight);
    assert(end < 667 && end > 667 - 24, "the list gets the room between where it stands and the end of the screen: " + end);
  }
}
// Catches: an open menu that keeps the page from asking the server once the focus left it, be it for the button of
// another menu or from its own button; one that closes while the focus only moves along its button and lines; one that
// closes when a click takes the focus nowhere; and one that pulls the focus back to its button.
{
  let taken = 0, asked = 0, tick;
  const inWrap = id => {
    const wrap = element("div", { className: "menuwrap" }), button = Object.assign(element("button", { id }), { focus: () => { taken++; } });
    wrap.append(button);
    return [wrap, button];
  };
  const [wrap, at] = inWrap("person"), [, other] = inWrap("notices");
  const page = vm.createContext({
    state: {}, el: element, setTimeout: () => 0, setInterval: f => { tick = f; }, poll: () => { asked++; },
    document: { hidden: false, addEventListener() {} },
    $: id => id === "menu" ? wrap.children.find(e => e.id === "menu") || null : Object.assign(element("div"), { open: false }),
  });
  vm.runInContext(piece("let menuButton", "/* Detail panel */") + app.slice(app.indexOf("setInterval(")), page);
  // As a browser does: blur at what loses the focus, focusout there and at everything around it.
  const leaves = (from, to) => {
    const e = { target: from, relatedTarget: to };
    from.onblur?.(e);
    for (let n = from; n; n = n.parent) n.heard?.focusout?.(e);
  };
  const first = element("a", { textContent: "Admin" }), last = element("button", { textContent: "Sign out" });
  const open = () => { if (!page.$("menu")) page.toggleMenu(at, first, last); };
  open();
  tick();
  assert.equal(asked, 0, "an open menu keeps the page from asking");
  for (const [from, to, why] of [
    [at, first, "from the button into its menu"], [first, last, "from one line to the next"], [first, at, "back to the button"],
    [last, null, "a click on nothing or another window, from a line: the click closes it"], [at, null, "and from the button"],
  ]) {
    leaves(from, to);
    assert(page.$("menu"), why);
  }
  for (const [from, why] of [[last, "Tab past the last line, to the button of another menu"], [at, "Shift+Tab from the button itself"]]) {
    open();
    const before = asked;
    leaves(from, other);
    assert.equal(page.$("menu"), null, why);
    assert.equal(at["aria-expanded"], "false", "and its button says so");
    tick();
    assert.equal(asked, before + 1, "the next poll asks again");
  }
  assert.equal(taken, 0, "and nothing takes the focus back");
  // The button keeps listening after its menu is gone: it must not close the menu of another.
  const [, more] = inWrap("more");
  page.toggleMenu(more, element("button", { textContent: "Sleep" }));
  leaves(at, other);
  assert.equal(more["aria-expanded"], "true", "the focus leaving a button closes its own menu only");
}
// Catches: a click beside an open menu that closes nothing, because a click inside the menu used up the listener that
// menu had; a listener that closes the menu at a click inside it; a listener for every menu that is opened; and a button
// drawn outside a .menuwrap, whose menu the click that opens it closes again.
{
  let heard = []; // what stands on the document, as a browser keeps it
  const waits = []; // what the page put off with setTimeout
  const top = element("div"), places = {};
  const find = (e, id) => e.id === id ? e : e.children?.map(c => find(c, id)).find(Boolean) || null;
  const line = element("p", { textContent: "Nothing waits for you." }), beside = element("div", { id: "app" }); // out of every wrap
  const place = () => { const e = element("div"); e.dataset = {}; top.append(e); return e; }; // a part of the bar, as the page has them
  const page = vm.createContext({ mine: () => true,
    state: { cluster: true, polled: true, me: { login: "sam" }, jobs: [], envs: [] }, el: element, innerWidth: 800, innerHeight: 600,
    setTimeout: next => waits.push(next),
    button: (textContent, _, onclick, props = {}) => Object.assign(element("button", { textContent, ...props }), { onclick }),
    $: id => id === "menu" ? find(top, id) : places[id] ||= place(),
    adminHere: () => false, whoMenu: () => [line], notices: () => [], works: () => true, opens: () => false, deployButton: () => null,
    document: { addEventListener: (what, at, opts) => heard.push({ what, at, once: !!opts?.once }) },
  });
  vm.runInContext(piece("let menuButton", "/* Detail panel */") + piece("function drawConnecting(", "// The way out") +
    piece("function drawActions", "// What reports a problem") +
    piece("/* A choice the page makes itself", "// An environment that the server may not"), page);
  page.dot = kind => element("span", { className: "dot " + kind });
  page.icon = name => element("svg", { name });
  page.cleanups = {}; page.go = () => {}; page.newDialog = () => {};
  page.drawWho();
  page.drawActions("a");
  page.$("nshead").replaceChildren(vm.runInContext('envSelect("a")', page)); // the choice of the environment, as the bar has it
  const stands = () => find(top, "menu");
  // As a browser does: what was clicked answers first, then every listener of the document, and those with "once" go.
  const click = target => {
    target.onclick?.();
    for (const l of heard.filter(l => l.what === "click")) l.at({ target });
    heard = heard.filter(l => !(l.what === "click" && l.once));
    for (const next of waits.splice(0)) next();
  };
  const spots = { person: find(top, "person"),
    choice: places.nshead.children[0].children[0] }; // one .menuwrap per button of the bar, the choice of the environment among them
  for (const [id, at] of Object.entries(spots)) {
    for (let i = 0; i < 3; i++) { // open and close three times
      click(at);
      assert(stands(), id + ": the click that opens a menu stands in its .menuwrap and closes nothing");
      click(stands().querySelector(".options") || stands().children[0]); // in the choice the first child is "New environment", which closes it
      assert(stands(), id + ": a click inside the menu closes nothing and uses up nothing");
      click(beside);
      assert.equal(stands(), null, id + ": and the next click beside it closes it");
      assert.equal(at["aria-expanded"], "false", id + ": and its button says so");
    }
  }
  assert.equal(heard.filter(l => l.what === "click").length, 1, "one listener for the whole page, not one for every menu");
}
// Catches: the choice of the environment drawn as a field the browser fills itself, so that it says nothing of how the
// others stand, offers no new environment above the list, and is not to go through with the keyboard; and a list the
// arrows walk out of, one that Enter takes from the top, or one that loses the focus when it closes.
{
  const top = element("div", {}), nodes = {}, went = [], waits = [], heard = [];
  const find = (e, id) => e.id === id ? e : e.children?.map(c => find(c, id)).find(Boolean) || null;
  const page = vm.createContext({ mine: () => true,
    workspace: null, state: { cluster: true, view: { workloads: [] }, envs: [{ name: "sam-dev" },
      { name: "soon", deleteAt: "2099-01-01T00:00:00Z", persistent: true },
      { name: "shut", closed: true, cleanup: "cleaning" }, { name: "shut-clean", closed: true, persistent: true },
      { name: "stuck", cantExpire: "it has no record", persistent: true }, { name: "kept", persistent: true }] },
    el: element, dot: kind => element("span", { className: "dot " + kind }), icon: name => element("svg", { name }),
    button: (textContent, _, onclick, props = {}) => Object.assign(element("button", { textContent, ...props }), { onclick }),
    searchBox: (placeholder, oninput) => element("div", { className: "search" },
      element("input", { type: "search", "aria-label": placeholder, oninput: e => oninput(e.target.value.trim().toLowerCase()) })),
    cleanups: { cleaning: "Cleaning up", settling: "Almost done", clean: "Clean" },
    go: ns => went.push(ns), newDialog: () => went.push("new"),
    $: id => id === "menu" ? find(top, id) : nodes[id] ||= Object.assign(element("div", { id }), { dataset: {} }),
    document: { addEventListener: (what, at) => heard.push([what, at]), activeElement: null },
    innerWidth: 800, innerHeight: 600,
    setTimeout: next => { waits.push(next); return waits.length; },
    clearTimeout: id => { waits[id - 1] = null; }, // the rest of the typeahead counts from the last letter typed
  });
  vm.runInContext(piece("let menuButton", "/* Detail panel */") + piece("let tipOf = null", "function cantExpireTag(") + piece('document.addEventListener("keydown"', "window.onhashchange") +
    piece("/* A choice the page makes itself", "// An environment that the server may not"), page);
  let at;
  const shown = ns => { top.replaceChildren(vm.runInContext(`envSelect(${JSON.stringify(ns)})`, page)); at = top.children[0].children[0]; };
  shown("sam-dev");
  const menu = () => find(top, "menu"), list = () => menu().querySelector(".options");
  const field = () => menu().querySelector("input"), stays = () => field() || list();
  const rows = () => list().querySelectorAll(".row");
  const open = () => { page.closeMenu(); tookFocus.length = 0; at.onclick(); };
  const press = (key, more = {}) => stays().heard.keydown({ key, preventDefault() {}, ...more });
  assert.deepEqual([top.children[0].className, at.tag], ["menuwrap", "button"], "one .menuwrap and one button in it, as the one at the name");
  assert.deepEqual([at["aria-haspopup"], at["aria-expanded"], at["aria-label"], at.textContent, at.title],
    ["listbox", "false", "Environment, sam-dev", "sam-dev", "sam-dev"], "the button says what is chosen, what it opens, and the whole name where the head cuts it off");
  open();
  assert.equal(at["aria-expanded"], "true");
  assert.equal(top.children[0].children.indexOf(menu()), top.children[0].children.indexOf(at) + 1, "the list stands after the button it opened, in its .menuwrap");
  assert.equal(menu().className.split(" ")[0], "choices", "and is a #menu of its own class, so the style of the other menus is left be");
  // Catches: "New environment" under the rows, inside what scrolls, or the focus on it instead of on the list.
  assert.deepEqual(menu().children.map(e => e.tag), ["button", "div"], "the way to a new environment stands above the list, outside what scrolls");
  assert.deepEqual([menu().children[0].textContent, menu().children[0].className], ["New environment", "primary"]);
  assert.deepEqual(list().children.map(e => e.tag), ["div", "div", "div", "div", "div", "div"], "and nothing else is in what scrolls");
  assert.deepEqual([list().getAttribute("role"), list()["aria-label"], list().tabIndex], ["listbox", "Environment", 0], "the list is one listbox, named, and takes the focus itself");
  assert.deepEqual(tookFocus, [list()], "the focus goes to the list, not to a row");
  assert.deepEqual([...new Set(rows().map(r => r.getAttribute("role")))], ["option"], "every row is an option");
  assert.deepEqual(rows().map(r => r.title), rows().map(r => r.children[2].textContent), "the whole name stands in the title of the row");
  // How each environment stands, from the list the page already has.
  assert.deepEqual(rows().map(r => [r.children[1].className.trim(), r.children[3]?.textContent || ""]), [
    ["dot ok", ""], ["dot bad", "Will be deleted"], ["dot", "Cleaning up"], ["dot", "Closed"], ["dot wait", "Can't expire"], ["dot ok", "Persistent"],
  ], "one that ends, is closed, can't expire or is persistent says so beside its name, and the first of those that fits wins");
  assert.deepEqual(rows().map(r => r.children[0].children.length), [1, 0, 0, 0, 0, 0], "only the chosen row has its tick, and every row keeps that room");
  // Catches: "Can't expire" said nowhere on a narrow screen, of one that will be deleted, is closed or is somebody else's.
  {
    const was = page.state.envs, stuck = "it has no record";
    page.state.envs = [{ name: "sam-dev", cantExpire: stuck }, { name: "soon", deleteAt: "2099-01-01T00:00:00Z", cantExpire: stuck },
      { name: "shut", closed: true, cantExpire: stuck }, { name: "of-bo", owner: "bo", cantExpire: stuck }];
    page.mine = e => !e.owner;
    page.named = name => name;
    shown("of-bo");
    open();
    assert.deepEqual(rows().map(r => r.children.slice(3).map(e => [e.textContent, e.className])), [
      [["Can't expire", "note tag"]], [["Will be deleted", "note"], ["Can't expire", "note tag"]], [["Closed", "note"], ["Can't expire", "note tag"]],
      [["of bo", "note"], ["Can't expire", "note tag"]]]);
    page.closeMenu();
    page.state.envs = was;
    page.mine = () => true;
    shown("sam-dev");
    open();
  }
  assert.equal(rows()[0].children[0].children[0].name, "check", "the tick is the one shape of its own");
  assert.deepEqual(rows().map(r => r["aria-selected"]), ["true", "false", "false", "false", "false", "false"]);
  assert(rows().every(r => r.id), "every row has a name, so that one can be named as the one the arrows stand on");
  assert.equal(list()["aria-activedescendant"], rows()[0].id, "it opens on the chosen row");
  press("ArrowDown");
  assert.equal(list()["aria-activedescendant"], rows()[1].id, "one row down");
  press("ArrowUp");
  press("ArrowUp");
  assert.equal(list()["aria-activedescendant"], rows()[0].id, "and the arrows stop at the first row");
  press("End");
  assert.equal(list()["aria-activedescendant"], rows().at(-1).id, "End goes to the last");
  press("Home");
  assert.equal(list()["aria-activedescendant"], rows()[0].id, "Home to the first");
  press("ArrowDown");
  went.length = 0; tookFocus.length = 0;
  press("Enter");
  assert.deepEqual(went, ["soon"], "Enter takes the row the arrows stand on, not the first one");
  assert.equal(menu(), null, "and the list closes");
  assert.deepEqual(tookFocus, [at], "the button has the focus back");
  assert.equal(at["aria-expanded"], "false", "and its button says so");
  open();
  went.length = 0;
  press("Enter"); // the list opens on the chosen row
  assert.deepEqual([went, menu()], [[], null], "choosing what is chosen already only closes the list");
  open();
  tookFocus.length = 0;
  rows()[3].onclick();
  assert.deepEqual([went, tookFocus], [["shut-clean"], [at]], "a click takes that row and leaves the focus on the button");
  open();
  went.length = 0; tookFocus.length = 0;
  menu().children[0].onclick();
  assert.deepEqual([went, menu(), tookFocus], [["new"], null, [at]], "the new environment closes the list before it opens its dialog");
  // Letters go to the next row that begins with them, and begin anew after a moment of rest.
  open();
  press("S");
  assert.equal(list()["aria-activedescendant"], rows()[1].id, "a letter goes to the next row that begins with it, whatever its case");
  press("h");
  assert.equal(list()["aria-activedescendant"], rows()[2].id, "what was typed together is one word");
  assert.equal(waits.filter(Boolean).length, 1, "and the rest is measured from the last letter typed, not from the first");
  waits.splice(0).filter(Boolean).forEach(next => next());
  press("k");
  assert.equal(list()["aria-activedescendant"], rows()[5].id, "and after a rest it begins anew");
  // Catches: a word that leaves the row it names, because every letter looks from the next row on.
  page.closeMenu();
  const six = page.state.envs;
  page.state.envs = ["api", "shop", "shop-web"].map(name => ({ name }));
  shown("api");
  open();
  for (const letter of "shop") {
    press(letter);
    assert.equal(list()["aria-activedescendant"], rows()[1].id, `after "${letter}" the word still names the row it stands on`);
  }
  went.length = 0;
  press("Enter");
  assert.deepEqual(went, ["shop"]);
  waits.splice(0);
  page.state.envs = six;
  shown("sam-dev");
  open();
  // Escape is the listener that is there for every menu of the bar.
  const escape = heard.filter(([what]) => what === "keydown").at(-1)[1];
  tookFocus.length = 0;
  escape({ key: "Escape" });
  assert.deepEqual([menu(), tookFocus], [null, [at]], "Escape closes the list and gives the focus back to the button");
  // The search field, and what one types in it.
  open();
  assert.equal(field(), null, "a list of 6 rows is short enough to look through");
  page.closeMenu();
  at.onkeydown({ key: "ArrowDown", preventDefault() {} });
  assert(menu(), "ArrowDown on the closed button opens the list too");
  assert.equal(list()["aria-activedescendant"], rows()[0].id, "on the chosen row");
  page.closeMenu();
  at.onkeydown({ key: "ArrowUp", preventDefault() {} });
  assert.equal(list()["aria-activedescendant"], rows().at(-1).id, "and ArrowUp opens it on the last row");
  page.closeMenu();
  page.state.envs = ["api", "api-web", "db", "mail", "queue", "shop", "shop-web", "web"].map(name => ({ name }));
  shown("shop");
  open();
  assert.equal(field().getAttribute("aria-label"), "Search environment", "from 8 rows the list has a search field");
  assert.deepEqual(tookFocus, [field()], "and the focus stays on it, not on the list");
  assert.equal(field()["aria-controls"], list().id, "which it names the list it filters");
  // Catches: two tab stops for one list, and a field that doesn't say that it works an open list.
  assert.deepEqual([list().tabIndex, field().role, field()["aria-expanded"]], [-1, "combobox", "true"]);
  assert.equal(field()["aria-activedescendant"], rows()[5].id, "the row the arrows stand on is named by the field");
  field().value = "WEB";
  field().oninput({ target: field() });
  assert.deepEqual(rows().map(r => r.children[2].textContent), ["api-web", "shop-web", "web"], "a row stays when its name contains what was typed, in any case");
  // Catches: "New environment" gone while one searches, or drawn under the search field.
  assert.deepEqual(menu().children.map(e => e.textContent || e.className), ["New environment", "search", "options"]);
  press("ArrowDown");
  assert.equal(field()["aria-activedescendant"], rows()[1].id, "the arrows go on in what is left");
  press("End");
  assert.equal(field()["aria-activedescendant"], rows()[1].id, "Home and End are the field's while it has text");
  field().value = "shop";
  field().oninput({ target: field() });
  assert.deepEqual([rows().length, field()["aria-activedescendant"]], [2, rows()[1].id], "and the arrows stay on their row when what is typed leaves it there");
  field().value = "";
  field().oninput({ target: field() });
  press("End");
  assert.equal(field()["aria-activedescendant"], rows().at(-1).id, "and the list's once it is empty");
  field().value = "nothing like this";
  field().oninput({ target: field() });
  assert.deepEqual([rows().length, texts(list())], [0, ["Nothing matches."]], "and it says so when no row is left");
  went.length = 0;
  press("Enter");
  assert.deepEqual([went, menu()], [[], menu()], "and Enter then chooses nothing, so that the list still stands");
  went.length = 0;
  press("Enter");
  assert.deepEqual([went, !!menu()], [[], true], "Enter does nothing then");
  page.state.envs = ["api", "db", "mail", "queue", "shop", "web", "api-web"].map(name => ({ name }));
  shown("shop");
  open();
  assert.equal(field(), null, "7 rows are still looked through without a search field");
  shown("nowhere");
  assert.deepEqual([at.textContent, at["aria-label"]], ["nowhere", "Environment, nowhere"], "the button names the environment you stand on, also one the list doesn't hold");
}
// Catches: a page of an environment one may not look into that draws the choice anew and leaves the focus on nothing, or
// that takes the focus to the choice from somewhere else.
{
  const nodes = {};
  const page = vm.createContext({ mine: () => true,
    state: { envs: [{ name: "a" }] }, el: element, localStorage: { setItem() {} }, cleanups: {}, drawPage() {}, go() {}, newDialog() {}, dot: () => "", icon: () => "",
    button: (textContent, _, onclick, props = {}) => Object.assign(element("button", { textContent, ...props }), { onclick }),
    $: id => nodes[id] ||= Object.assign(element("div", { id }), { dataset: {} }), document: { activeElement: null },
  });
  vm.runInContext(piece("/* A choice the page makes itself", "function drawHead("), page);
  page.closedPage("a", "no");
  page.document.activeElement = nodes.nshead.children[0].children[0];
  tookFocus.length = 0;
  page.closedPage("b", "no");
  assert.deepEqual(tookFocus, [nodes.nshead.children[0].children[0]], "the choice that was drawn anew has the focus");
  page.document.activeElement = element("button");
  tookFocus.length = 0;
  page.closedPage("c", "no");
  assert.deepEqual(tookFocus, [], "and takes it from nobody elsewhere");
}
// Catches: a page that stops being that of an environment while the panel stays, and sends to it: one that may not be
// looked into (also the panel's own), no environment left, and the question of a terminal. Another panel stays.
{
  const nodes = {};
  const page = vm.createContext({ toFound: () => "", mine: () => true,
    state: { envs: [{ name: "a" }] }, el: element, localStorage: { setItem() {} }, cleanups: {}, drawPage() {}, go() {}, newDialog() {}, dot: () => "", icon: () => "",
    button: (textContent, _, onclick, props = {}) => Object.assign(element("button", { textContent, ...props }), { onclick }),
    $: id => nodes[id] ||= Object.assign(element("div", { id }), { dataset: {} }), document: { activeElement: null },
    opener: null, showPanel() {}, environmentBar() {}, guarded: f => f, route: () => ({ ns: "", key: "" }), location: { hash: "#/terminal" },
  });
  vm.runInContext(piece("/* A choice the page makes itself", "function drawHead(") + piece("function closePanel()", "function showPanel(") +
    piece("function emptyPage()", "/* Admin pages") + piece("/* `ploceus login`", "/* Routing and polling */"), page);
  for (const [what, leave] of [["another one that may not be looked into", () => page.closedPage("b", "no")], ["its own", () => page.closedPage("a", "no")],
    ["none left", () => page.emptyPage()], ["a terminal asks", () => page.terminalQuestion()]]) {
    for (const [panel, stays] of [["workspace", undefined], ["local", "local"]]) {
      page.$("drawer").dataset.panel = panel;
      leave();
      assert.equal(page.$("drawer").dataset.panel, stays, what);
    }
  }
}
// Catches: a poll that draws the bar anew and leaves nobody standing where the choice of the environment was, and one
// that closes or draws anew a list of environments while somebody stands in it.
{
  const nodes = {}, asked = [];
  let tick = () => {};
  const find = (e, id) => e.id === id ? e : e.children?.map(c => find(c, id)).find(Boolean) || null;
  const page = vm.createContext({ toFound: () => "", leadsATeam: () => "",
    state: { cluster: true, envs: [{ name: "sam-dev" }], view: { workloads: [] } },
    el: element, badge: () => "", dot: kind => element("span", { className: "dot " + kind }), icon: name => element("svg", { name }),
    button: (textContent, _, onclick, props = {}) => Object.assign(element("button", { textContent, ...props }), { onclick }),
    searchBox: (placeholder, oninput) => element("div", { className: "search" }, element("input", { oninput: e => oninput(e.target.value) })),
    go: ns => asked.push("to " + ns), newDialog: () => asked.push("new"), isAdmin: () => false,
    $: id => id === "menu" ? find(nodes.nshead, id) : nodes[id] ||= Object.assign(element("div", { id }), { dataset: {} }),
    document: { addEventListener() {}, activeElement: null },
    innerWidth: 800, innerHeight: 600, setTimeout: () => 0, setInterval: next => { tick = next; },
    // As a poll that brings a list that changed: an open one that it reaches is gone with the button it stood under.
    poll: () => { asked.push("poll"); page.state.envs = [...page.state.envs, { name: "new-" + page.state.envs.length }]; page.drawHead("sam-dev"); },
  });
  vm.runInContext(piece("/* Model", "/* Namespace page */") + piece("let tipOf = null", "function drawTree(") +
    piece("let menuButton", "/* Detail panel */") + piece("/* A choice the page makes itself", "// An environment that the server may not") +
    app.slice(app.indexOf("setInterval(")), page);
  page.drawHead("sam-dev");
  const at = nodes.nshead.children[0].children[0];
  assert.deepEqual([at.textContent, at["aria-label"]], ["sam-dev", "Environment, sam-dev"], "the bar shows the environment one stands on");
  page.document.activeElement = at;
  page.state.envs = [{ name: "sam-dev" }, { name: "sam-test" }]; // something the bar shows changed, so it is drawn anew
  tookFocus.length = 0;
  page.drawHead("sam-dev");
  const again = nodes.nshead.children[0].children[0];
  assert(again !== at, "the choice was drawn anew");
  assert.deepEqual(tookFocus, [again], "and stands where it was, with the focus on it");
  again.onclick();
  const open = find(nodes.nshead, "menu");
  page.document.activeElement = open; // as while one is in the list itself
  asked.length = 0;
  tick();
  assert.deepEqual(asked, [], "the page asks nothing while the list stands open");
  assert.equal(find(nodes.nshead, "menu"), open, "and the same list still stands after the poll");
  // Catches: a poll that was on its way when the list opened, drawing it away.
  page.state.envs = [...page.state.envs, { name: "sam-late" }];
  page.drawHead("sam-dev");
  assert.equal(find(nodes.nshead, "menu"), open, "the list stands, though the answer brought another");
  page.closeMenu();
  asked.length = 0;
  tick();
  assert.deepEqual(asked, ["poll"], "the poll asks again once the list is closed");
  assert.equal(find(nodes.nshead, "menu"), null, "and nothing is left of the list that was closed");
  const made = app.slice(app.indexOf("/* A choice the page makes itself"), app.indexOf("// An environment that the server may not"));
  assert(!/\bapi\(|\bfetch\(/.test(made), "the choice of the environment asks nothing new: it shows the list the page already has");
}
// Catches: a poll that draws the panel of a repository anew and leaves who stands in its buttons at the top of the page
// again: that one again, the panel itself when it is gone, and nobody when the focus stood outside the panel.
{
  const was = rights.button;
  assert(/id: "detail", tabIndex: -1/.test(app), "the panel of a repository takes the focus itself, for when the button it stood in is gone");
  rights.button = (textContent, _, onclick, props = {}) => Object.assign(element("button", { textContent, ...props }), { onclick });
  const panel = Object.assign(shown_(), { contains: node => beneath(panel).includes(node), querySelectorAll: sel => beneath(panel).slice(1).filter(m => fits(m, sel)), focus: () => tookFocus.push(panel) });
  spot.detail = panel;
  offers(true, ["change", "own", "times"]);
  rights.state.jobs = []; // no deploy runs, so "Remove" can be pressed
  rights.route = () => ({ key: "env/shop" });
  const drawn = () => { rights.detail.shown = ""; rights.detail("a"); };
  const at = label => beneath(panel).find(e => e.tag === "button" && e.textContent === label);
  drawn();
  assert(at("Remove"), "the button of a repository one may remove: " + beneath(panel).filter(e => e.tag === "button").map(e => e.textContent).join("|"));
  rights.document.activeElement = at("Remove");
  rights.state.view.workloads[0].trouble = { state: "Can't start", reason: "web-1 crashed" }; // the panel has to be drawn anew
  tookFocus.length = 0;
  drawn();
  assert.deepEqual(tookFocus.map(e => e.textContent), ["Remove"], "the same button again");
  rights.document.activeElement = at("Remove");
  rights.route = () => ({ key: "Deployment/web" }); // the button it stood on is gone
  tookFocus.length = 0;
  drawn();
  assert.deepEqual(tookFocus, [panel], "the panel itself, when the button it stood on is gone");
  rights.document.activeElement = element("button", { textContent: "somewhere else" });
  tookFocus.length = 0;
  drawn();
  assert.deepEqual(tookFocus, [], "nobody, when the focus stood outside the panel");
  // Catches: the focus lost on a button that is drawn again but can't be pressed, as while a deploy runs.
  rights.route = () => ({ key: "env/shop" });
  drawn();
  rights.document.activeElement = at("Remove");
  rights.state.jobs = [{ repo: "shop", ns: "a", kind: "deploy", running: true, failed: false, began: true, started: new Date(now).toISOString(), by: "al" }];
  tookFocus.length = 0;
  drawn();
  assert.equal(at("Remove").disabled, true);
  assert.deepEqual(tookFocus, [panel], "the panel itself, when the button can't be pressed");
  rights.state.jobs = [];
  tookFocus.length = 0;
  rights.button = was;
}
// Catches: giving offered to who is no global admin, on a laptop or where a cluster admin closed; and the head of the
// page saying or offering it, which is for the page of all environments.
const giving = (env, me = { admin: true }, cluster = true) => {
  Object.assign(rights.state, { me });
  const said = shownFor(env, cluster).split("|"), can = vm.runInContext(`givable("a")`, rights);
  rights.state.me = undefined;
  assert(!said.includes("Not given to anybody") && !said.includes("Give to somebody"), "the head: " + said);
  return can;
};
const owned = { person: "p", team: "blue" };
assert.deepEqual([giving({}), giving(owned), giving({ closed: true }), giving({}, { admin: false }), giving({}, { admin: true }, false)], [true, true, false, false, false]);
// Catches: a question that leaves out what stops, what is installed or deployed again, who reads the volumes or that
// some of it couldn't be read; who has it offered it again, or somebody blocked; and another account or team sent than
// the one that was picked.
const questions = [], given = [];
const teamsList = [{ name: "blue", members: [{ key: "p", name: "olga" }, { key: "q", name: "quin" }, { key: "b", name: "bo", blocked: true }] }, { name: "red", members: [{ key: "r", name: "rex" }] }, { name: "green", members: [] }];
const there = { repos: { shop: {}, hidden: {} }, infra: { components: ["postgres"] }, workloads: [{ name: "shop-web", kind: "Deployment" }, { name: "postgres", kind: "StatefulSet", infra: true }, { name: "data-db-0", kind: "PersistentVolumeClaim" }] };
let unreadable = false;
Object.assign(rights, { nsPath: ns => ns, guarded: f => f, fail: () => {}, act: async (ns, body) => given.push([ns, body]), dialog: (title, submit, onsubmit, ...content) => questions.push({ submit, onsubmit, content: content.flat().filter(Boolean) }),
  api: async path => { if (path === "teams") return teamsList; if (unreadable) throw new Error("the server may not look"); return there; } });
Object.assign(rights.state, { items: [{ name: "shop" }], envs: [{ name: "a", person: "p", team: "blue", cleaned: ["mail"] }] });
rights.state.items.push({ name: "mail" });
await vm.runInContext('giveDialog("a")', rights);
const question = questions[0].content.flatMap(texts).join("|");
for (const said of [/all keys of before end/, /shared with nobody/, /Stops: shop-web\./, /such as a CronJob, a DaemonSet or a pod of its own, isn't named here and is deleted too/, /installed again with a deploy: postgres\./, /Deploy again afterwards: mail, shop\./, /1 to deploy again that isn't in the catalog/,
  /new owner can read that: data-db-0\./, /ConfigMaps and Secrets stay/, /Type a to confirm/]) assert.match(question, said);
const all_ = e => [e, ...(e.children || []).flatMap(all_)];
const [teamBox, personBox, typedBox] = questions[0].content.flatMap(all_).filter(e => e.required);
assert.deepEqual([teamBox.children.map(o => o.value), personBox.children.map(o => o.value)], [["blue", "red"], ["q"]]);
Object.assign(teamBox, { value: "red" });
teamBox.onchange();
assert.deepEqual(personBox.children.map(o => o.value), ["r"]);
Object.assign(personBox, { value: "r" });
Object.assign(typedBox, { value: "typed" }); // the server compares it with the name
await questions[0].onsubmit();
assert.deepEqual(JSON.parse(JSON.stringify(given)), [["a", { action: "give", person: "r", login: "rex", team: "red", confirm: "typed" }]]);
unreadable = true;
await vm.runInContext('giveDialog("a")', rights);
assert.match(questions[1].content.flatMap(texts).join("|"), /can't be read, so its workloads, infra, volumes and repositories to deploy again may not be named here: the server may not look/);
assert(questions[1].submit, "it can still be given");
// Catches: a question that says nothing runs, or names nothing else that goes, where only infra is read.
unreadable = false;
there.workloads = [{ name: "postgres", kind: "StatefulSet", infra: true }];
await vm.runInContext('giveDialog("a")', rights);
assert.match(questions[2].content.flatMap(texts).join("|"), /Besides infra, no Deployment, StatefulSet or Job is there now\.\|Anything else that runs there, such as a CronJob/);
// Catches: a form that doesn't open, or names infra, for an environment that never had any and is empty.
Object.assign(there, { repos: {}, infra: { components: [] }, workloads: [] });
await vm.runInContext('giveDialog("a")', rights);
const bare = questions[3].content.flatMap(texts).join("|");
assert.match(bare, /Type a to confirm/);
assert.doesNotMatch(bare, /installed again/);
// Catches: the dialog that a question opens, such as the answer to a taken back share, closed by the one who opened it.
const order = [], forms = [];
const boxed = vm.createContext({ el: (tag, props) => (tag === "form" && forms.push(props), props), button: () => ({}), guarded: f => f, fail: () => {},
  refresh: async () => order.push("refresh"), $: () => ({ replaceChildren() {}, showModal() {}, close: () => order.push("close") }) });
vm.runInContext(piece("function dialog(", "function destroyDialog("), boxed);
boxed.dialog("t", ["Go", ""], async () => () => order.push("next"));
await forms[0].onsubmit({});
assert.deepEqual(order, ["close", "next", "refresh"]);
// Catches: the answer of a change closed again as the reading after it fails.
Object.assign(boxed, { guarded: f => async e => { try { await f(e); } catch { order.push("closed by the failure"); } }, refresh: async () => { throw new Error("no answer"); }, fail: e => order.push(e.message) });
order.length = 0;
boxed.dialog("t", ["Go", ""], async () => () => order.push("next"));
await forms.at(-1).onsubmit({});
assert.deepEqual(order, ["close", "next", "no answer"]);
// Catches: who may only look told to pick a repository, in an environment with nothing in it.
const emptyNest = may => {
  Object.assign(rights.state, { cluster: true, envs: [{ name: "a", may }], jobs: [], view: { workloads: [], repos: {}, deploys: {}, times: {}, infra: { version: "", components: [] } } });
  rights.route = () => ({ key: "" });
  rights.detail("a");
  return texts(spot.detail).join("|");
};
assert.match(emptyNest([]), /Nothing is deployed here\./);
assert.match(emptyNest(["change"]), /Pick a repository from the catalog/);
// Catches: who may not deploy there told to deploy from their machine.
rights.state.noDeploys = true;
assert.match(emptyNest([]), /Nothing is deployed here\./);
assert.match(emptyNest(["change"]), /Deploy from your machine/);
rights.state.noDeploys = false;
// Catches: the page of a repository that keeps its buttons when its environment is closed while it is open, and an
// empty environment that is closed and still asks for a repository.
Object.assign(rights.state, { cluster: false, envs: [{ name: "a" }], jobs: [], view: { workloads: [part_("web", "shop")], repos: { shop: { ref: "main" } }, deploys: {}, times: {}, infra: { version: "", components: [] } } });
rights.route = () => ({ key: "env/shop" });
const onPage = () => { rights.detail("a"); return texts(spot.detail); };
assert(onPage().includes("Remove"), texts(spot.detail).join("|"));
rights.state.envs = [{ name: "a", closed: true }];
rights.state.view.workloads = [part_("web", "shop")];
assert(!onPage().includes("Remove"), texts(spot.detail).join("|"));
rights.state.envs = [{ name: "a", may: ["change"], closed: true }];
rights.state.view = { workloads: [], repos: {}, deploys: {}, times: {}, infra: { version: "", components: [] } };
rights.route = () => ({ key: "" });
assert.match(onPage().join("|"), /Nothing is deployed here\./);
const panelFor = (at, envs) => {
  vm.runInContext(`workspace = { ns: ${JSON.stringify(at)} }`, rights);
  Object.assign(rights.state, { cluster: true, envs, items: [{ name: "shop", description: "", needs: [], blocker: "", teams: ["blue"] }] });
  return vm.runInContext("panels.workspace()", rights).flatMap(texts);
};
// Catches: a deploy offered to an environment you may only look at, or to one that is closed.
const one = name => [{ name, team: "blue", may: ["change"] }];
assert(!panelFor("theirs", [{ name: "theirs", team: "blue", may: [] }]).includes("Deploy"), panelFor("theirs", [{ name: "theirs", team: "blue", may: [] }]).join("|"));
assert(panelFor("mine", one("mine")).includes("Deploy"), panelFor("mine", one("mine")).join("|")); // or the check above proves nothing
assert(!panelFor("shut", [{ name: "shut", team: "blue", may: ["change"], closed: true }]).includes("Deploy"), "a closed environment");

// Catches: a choice with the owner, who has it already or who is blocked, a share or a take back of somebody else, and
// what taking back doesn't reach gone with the window drawn anew.
const asked_of = [], failed = [];
let readFails = false, refusal = "", teamless = false;
let sharedWith = [{ key: "s", name: "sal" }];
const sharing = vm.createContext({
  el: element, button: (textContent, _, onclick, props = {}) => Object.assign(element("button", { textContent, ...props }), { onclick }), guarded: f => f, fail: e => failed.push(e.message),
  icon: name => element("svg", { name }), dot: () => "", document: { addEventListener() {} }, setTimeout: () => 0, innerWidth: 800, innerHeight: 600, refresh: async () => {},
  api: async path => readFails ? Promise.reject(new Error("no answer")) : path === "teams" ? [{ name: "green", members: [{ key: "g", name: "gus" }] }, { name: "blue", members: [{ key: "o", name: "olga" }, { key: "s", name: "sal" }, { key: "t", name: "tom" }, { key: "u", name: "una" }, { key: "b", name: "bo", blocked: true }] }]
    : [{ name: "a", team: teamless ? undefined : "blue", person: "o", shared: sharedWith }],
  act: async (ns, body) => { if (refusal) throw new Error(refusal); asked_of.push(`${ns} ${JSON.stringify(body)}`); return { left: ["goes on"] }; },
});
const saying = piece("// What a change that took rights away", "// The window \"Share\"");
Object.assign(sharing, { may: ns => ns === "a", state: { envs: [] }, cleanUpOf: ns => asked_of.push("clean " + ns) });
vm.runInContext(saying + piece("// The window \"Share\"", "const rule") + piece("let menuButton", "/* Detail panel */") + piece("/* A choice the page makes itself", "// An environment that the server may not"), sharing);
let shareNode, wentBack = 0;
const share = async () => { wentBack = 0; shareNode = await sharing.shareForm("a", { stands: () => true, close: () => wentBack++, learned: () => {} }); };
const inForm = () => beneath(shareNode), says_ = () => texts(shareNode).join("|");
const named_ = label => inForm().find(e => e["aria-label"] === label);
const theButton_ = (label, className) => inForm().find(e => e.tag === "button" && e.textContent === label && (!className || e.className === className));
const listed_who = () => { sharing.closeMenu(); inForm().find(e => e.className === "choice").onclick(); return inForm().filter(e => e.className?.startsWith("row")); };
await share();
assert.deepEqual(listed_who().map(r => r.title), ["tom", "una"]);
assert.equal(inForm().find(e => e.className === "choice")["aria-label"], "Share with, tom", "a reader hears the name, not the key");
// Catches: a refusal that loses whom was chosen, or says nothing.
listed_who()[1].onclick();
refusal = "una never signed in";
await theButton_("Share").onclick();
assert(says_().includes(refusal) && inForm().find(e => e.className === "choice").textContent === "una" && !wentBack && !theButton_("Share").disabled, says_());
refusal = "";
await theButton_("Share").onclick();
assert.deepEqual([asked_of.at(-1), wentBack], ['a {"action":"share","person":"u","login":"una"}', 1]);
// Catches: a share that is taken back without the question.
const asks_ = asked_of.length;
named_("Take back sal").onclick();
assert.deepEqual([asked_of.length, says_().includes("No environment is cleaned up")], [asks_, true]);
theButton_("Cancel").onclick();
assert.deepEqual([asked_of.length, !!named_("Take back sal"), says_().includes("No environment is cleaned up")], [asks_, true, false]);
named_("Take back sal").onclick();
sharedWith = [{ key: "s", name: "" }];
await theButton_("Take back", "danger").onclick();
assert.equal(asked_of.at(-1), 'a {"action":"unshare","person":"s","login":"sal"}');
assert(texts(shareNode).includes("goes on"), "what it doesn't reach stays in the window");
// Catches: who left, without a name, shown as an empty row.
assert(texts(shareNode).includes("s"), "the key of who has no name");
// Catches: what taking back doesn't reach lost because reading the list again failed.
sharedWith = [{ key: "s", name: "sal" }];
await share();
named_("Take back sal").onclick();
readFails = true;
await theButton_("Take back", "danger").onclick();
assert(texts(shareNode).includes("goes on") && says_().includes("can't be read: no answer"), says_());
// Catches: a form that stays empty when who is in the team can't be read.
await share();
assert(says_().includes("can't be read: no answer"), says_());
readFails = false;
// Catches: an environment of nobody offered a share, or an empty form that doesn't say why there is none.
teamless = true;
await share();
assert(!theButton_("Share") && says_().includes("belongs to nobody"), says_());
teamless = false;
tookFocus.length = 0; // as the checks before this one left it

// Catches: a list of who waits that shows no number or link, a button that approves somebody else or sends another name,
// a list that isn't read and drawn again after a decision, a decision that is made without the question, one that sends
// another action, a block that doesn't say what it doesn't reach, and a page that goes on asking for the list when it was
// told that this is no admin.
const nodes = {}, posted = [], closed = [], waiter = { key: "0123456789abcdef0123", name: "eve", number: "666", state: "waiting", since: "2026-01-02T03:04:05Z", profile: "https://github.com/eve" };
const known = [{ ...waiter, name: "amy", state: "approved", admin: true }, { ...waiter, name: "bo", state: "refused", since: "a while ago" }, { ...waiter, name: "cy", state: "blocked" }];
let listed_ = async path => path === "people" ? [waiter] : known, asked_to, drawer = [], who = [];
const blue = { name: "blue", members: [{ key: "1".repeat(20), name: "amy", role: "admin" }, { key: "2".repeat(20), name: "gil", role: "member" }] };
let teams_ = [];
const envsOf = [{ name: "amys", person: "1".repeat(20), team: "blue" }, { name: "amy-red", person: waiter.key, team: "red" },
  { name: "gils", person: "2".repeat(20), team: "blue" }, { name: "gil-shut", person: "2".repeat(20), team: "blue", closed: true }, { name: "gil-red", person: "2".repeat(20), team: "red" }];
const adminPage = vm.createContext({
  state: { cluster: true, me: { admin: true, login: "ada" }, envs: envsOf, jobs: [], polled: true }, may: ns => ns !== "not-mine", opens: () => false, givable: () => false, cleanUpOf: ns => posted.push(["clean", ns]), rule: {}, el: element, closePanel: () => closed.push("closed"), button: (text, _, onclick, props = {}) => Object.assign(element("button", { textContent: text, ...props }), { onclick }),
  panelHead: title => element("h1", { textContent: title }), guarded: f => f, fail: () => {}, setTimeout: () => 0, clearTimeout() {}, route: () => ({ page: "admin", ns: "teams" }), history: { replaceState: (_, __, url) => posted.push(["address", url]) }, document: { title: "", addEventListener() {}, querySelector: () => nav_ },
  $: id => nodes[id] ||= Object.assign(element("div"), { dataset: {}, replaceChildren: (...all) => { if (id === "app" || id === "drawer") drawer = all; if (id === "who") who = all; } }),
  dialog: (title, submit, onsubmit, ...content) => { asked_to = { title, submit: onsubmit, said: content.flatMap(texts).join("|"), typed: content.at(-1).children.at(-1) }; },
  api: async (path, body) => { posted.push([path, body && JSON.stringify(body)]); return body ? body.action === "block" ? { left: ["keys stay"], teams: ["team blue has no admin"] } : {} : path === "teams" ? teams_ : listed_(path); },
});
let nav_ = {};
vm.runInContext(saying + piece("const panels = {", "  workspace() {") + "};" + piece("// Who waits, for a global admin", "function emptyPage()") + piece("let menuButton", "/* Detail panel */") + piece("function drawConnecting(", "function waitingPage(") + piece("const environmentBar", "function takeSignIn(") + piece("/* Admin pages", "/* `ploceus login`"), adminPage);
await adminPage.requests();
let list_ = vm.runInContext("peoplePage()", adminPage);
const inWho = () => { const all = e => [e, ...(e.children || []).flatMap(all)]; return all({ textContent: "", children: who }); };
// What the button at the name says: its label for a reader, and the number in it.
const nameSays = () => [inWho().find(e => e.id === "person")?.["aria-label"] ?? "no name", inWho().find(e => e.className === "count")?.textContent ?? ""];
// The lines in its menu about what waits.
const waitLines = menu => menu.children.filter(e => e.className === "notice" || e.tag === "p");
assert.deepEqual(nameSays(), ["ada, 1 notification", "1"], "the name counts who waits");
assert.match(list_.flatMap(texts).join("|"), new RegExp(`Waiting\\|eve\\|Account number 666, asked ${momentOf(waiter.since)}.*\\|Approve\\|Refuse\\|Block\\|Everybody else\\|amy\\|global admin.*\\|Block\\|bo\\|refused.*\\|Approve\\|Block\\|cy\\|blocked.*\\|Unblock`));
const buttonsOf = name => vm.runInContext("peoplePage()", adminPage).filter(e => e.className === "list").flatMap(e => e.children.flat()).find(c => texts(c).includes(name)).children[1].children;
const press = (name, label) => buttonsOf(name).find(x => x.textContent === label).onclick();
assert.doesNotMatch(list_.flatMap(texts).join("|"), /Invalid Date/); // a date that was broken by hand
assert.equal(buttonsOf("eve")[0].textContent, "Approve");
assert.equal(vm.runInContext("peoplePage()", adminPage).find(e => e.className === "list").children[0].children[0].children[0].children[0].href, "https://github.com/eve");
adminPage.route = () => ({ page: "admin", ns: "people" });
listed_ = async path => path === "people" ? [] : known;
posted.length = 0;
await press("eve", "Approve");
assert.deepEqual(posted.map(p => p.join(" ")), ['people/0123456789abcdef0123 {"action":"approve","login":"eve"}', "people ", "people/decided ", "teams "]);
assert.deepEqual([drawer.flatMap(texts).includes("Nobody is waiting."), nameSays()], [true, ["ada", ""]], "the old list stays");
// Catches: a name that every poll draws anew, so who stands on it loses the focus; a menu that decides instead of
// leading; a notice that marks the page it leads to; and a number that stays behind the list it came from.
listed_ = async path => path === "people" ? [waiter] : known;
await adminPage.requests();
const nameButton = () => inWho().find(e => e.id === "person");
const underTheNameThere = () => inWho().find(e => e.id === "menu");
const whoFill = nodes.who.replaceChildren.bind(nodes.who);
let nameTimes = 0;
nodes.who.replaceChildren = (...all) => { nameTimes++; whoFill(...all); };
await adminPage.requests(); // a poll that finds the same list
assert.equal(nameTimes, 0, "a poll that changes nothing leaves the name where it stands");
// Catches: a poll that takes the focus off the name or off a link in its menu, one that pulls it there from elsewhere,
// and one that closes the menu of another button.
adminPage.document.activeElement = null;
const unfocused = adminPage.el;
adminPage.el = (...all) => { const e = unfocused(...all); if (e.id === "person") e.focus = () => { adminPage.document.activeElement = e; }; return e; };
nodes.who.contains = node => inWho().includes(node);
const two = [waiter, { ...waiter, key: "9".repeat(20), name: "gus" }];
const polls = async list => { listed_ = async path => path === "people" ? list : known; await adminPage.requests(); };
await polls([]);
await polls([waiter]); // a name that knows how to take the focus
nameButton().focus();
nameTimes = 0;
await polls(two);
assert.deepEqual([nameTimes, nameSays()], [1, ["ada, 2 notifications", "2"]], "two wait, and the name is drawn in its place");
assert.equal(adminPage.document.activeElement, nameButton(), "the focus stays on the name");
nameButton().onclick();
adminPage.document.activeElement = underTheNameThere().children[1];
await polls([waiter]);
assert.deepEqual([underTheNameThere(), adminPage.document.activeElement], [undefined, nameButton()], "the focus goes from a link to the name");
const other = element("button");
adminPage.document.activeElement = other;
await polls(two);
assert.equal(adminPage.document.activeElement, other, "a poll pulls no focus to the name");
const chooserWrap = element("div", {}, element("button", { id: "nshead" }));
adminPage.toggleMenu(chooserWrap.children[0], element("p"));
await polls([waiter]);
assert.equal(chooserWrap.children.length, 2, "the menu of another button stays open");
adminPage.closeMenu();
await polls(two);
nameButton().onclick();
assert.deepEqual(waitLines(underTheNameThere()).map(e => [e.tag, e.href, e.textContent]), [
  ["a", "#/admin/people", "\u2068eve\u2069 asks to be let in"], ["a", "#/admin/people", "\u2068gus\u2069 asks to be let in"]],
  "the menu is a way to each of them");
assert.deepEqual(underTheNameThere().children.slice(2).map(e => e.textContent), ["Admin", "Connect", "Sign out"], "and then what else it has");
assert(!underTheNameThere().children.some(e => e["aria-current"]), "a notice marks nothing");
adminPage.closeMenu();
// Catches: a 0 in the button, which el() would set as text.
const plain = adminPage.el, handed = [];
adminPage.el = (tag, props, ...children) => { handed.push(...children.flat()); return plain(tag, props, ...children); };
listed_ = async path => path === "people" ? [] : known;
await adminPage.requests();
adminPage.el = plain;
assert(!handed.includes(0), "no number when nobody waits");
nameButton().onclick();
assert.deepEqual(waitLines(underTheNameThere()), [], "and no line");
adminPage.closeMenu();
listed_ = async path => path === "people" ? [{ ...waiter, team: "blue" }] : known;
await adminPage.requests();
assert.deepEqual(Array.from(vm.runInContext("notices()", adminPage), n => [n.text, n.href]),
  [["\u2068eve\u2069 asks to be let in for team blue", "#/admin/people"]], "a notice is a line of text and the way to it");
assert(/\bcheck: "M[^"]+"/.test(app.match(/const shapes = \{[^}]*\}/)[0]), "the tick of the chosen row is drawn of a shape, as the other icons");
assert(/\bpencil: "M[^"]+"/.test(app.match(/const shapes = \{[^}]*\}/)[0]), "the pencil that says the version can be changed is drawn of a shape, as the other icons");
listed_ = async path => path === "people" ? [waiter] : known;
await adminPage.requests();
for (const [name, label, sent, warns] of [["amy", "Block", '{"action":"block","login":"amy","confirm":"Amy"}', /stop being a global admin.*Keys that an admin gave out.*goes on/],
  ["cy", "Unblock", '{"action":"unblock","login":"cy"}', /sign in anew/], ["bo", "Approve", '{"action":"approve","login":"bo"}', null]]) {
  posted.length = 0;
  asked_to = null;
  await press(name, label);
  if (warns) {
    assert.deepEqual([posted, asked_to.title], [[], `${label} \u2068${name}\u2069, number 666?`]);
    assert.match(asked_to.said, warns);
    // Catches: a confirmation that the page fills in by itself.
    if (label === "Block") {
      assert.match(asked_to.said, /Type \|amy\| to confirm/);
      assert.match(asked_to.said, /Cleaned up at once[^|]*: amy-red\./); // that of the key of who is blocked, in every team
      asked_to.typed.value = "Amy"; // what was typed is sent: the server says whether it is the name
    }
    await asked_to.submit();
  }
  assert.equal(posted[0][1], sent);
  if (label === "Block") assert(drawer.flatMap(texts).join("|").includes("\u2068amy\u2069, number 666, is blocked.|keys stay|team blue has no admin"), "what a block doesn't reach");
}
// Catches: a question that doesn't say what the right gives or takes, a confirmation that is left out or filled in by the
// page, another action, clean-up promised of what they keep through a team, and an answer that isn't shown.
const sam = { ...waiter, key: "2".repeat(20), name: "sam", state: "approved" }, keptList = listed_;
listed_ = async path => path === "people" ? [] : [sam, { ...sam, key: waiter.key, name: "amy", admin: true }];
teams_ = [{ name: "blue", members: [{ key: waiter.key, name: "amy", role: "member" }] }, { name: "red", members: [] }];
adminPage.state.envs = [...envsOf, { name: "amy-blue", person: waiter.key, team: "blue" }];
await adminPage.requests();
for (const [name, label, sent, says] of [
  ["sam", "Make global admin", '{"action":"appoint","login":"sam","confirm":"Sam"}', /every environment, every team and all people/],
  ["amy", "Take away global admin", '{"action":"dismiss","login":"amy","confirm":"Sam"}', /They lose.*roles in teams stay.*goes on.*Cleaned up at once[^|]*: amy-red\./]]) {
  posted.length = 0;
  asked_to = null;
  await press(name, label);
  assert.equal(posted.length, 0);
  assert.match(asked_to.said, says);
  assert.match(asked_to.said, new RegExp(`Type \\|${name}\\| to confirm`));
  asked_to.typed.value = "Sam";
  await asked_to.submit();
  assert.equal(posted[0][1], sent);
}
assert.doesNotMatch(asked_to.said, /amy-blue/);
listed_ = keptList;
adminPage.state.envs = envsOf;
await adminPage.requests();
// Catches: an answer that doesn't name what was closed or what may be left, a button to clean up for who may not, one for
// the wrong environment, and a name from outside taken for anything but text.
const reported = adminPage.told("x is blocked.", { left: ["l"], closed: ["<b>own</b>"], could: ["other", "not-mine"], moreCould: 3, moreClosed: 2 });
const shownBox = adminPage.toldBox(reported), everything_ = e => [e, ...e.children?.filter(Boolean).flatMap(everything_) || []];
assert(texts(shownBox).join("|").includes("Being cleaned up by themselves: <b>own</b> and 2 more."), texts(shownBox).join("|"));
assert(texts(shownBox).includes("And 3 more.") && texts(shownBox).includes("not-mine"));
const offers_ = everything_(shownBox).filter(e => e.textContent === "Redeploy");
assert.deepEqual(offers_.map(b => b["aria-label"]), ["Redeploy other"]);
offers_[0].onclick();
assert.deepEqual(posted.at(-1), ["clean", "other"]);
// Catches: an environment that runs on for a doubt not said on the page, or without its button.
const stayed = texts(vm.runInContext('toldBox(told("x", { notClosed: ["kept"], moreNotClosed: 2 }))', adminPage)).join("|");
assert.match(stayed, /Not cleaned up: [^|]*run on[^|]*\|kept\|Redeploy\|And 2 more that run on\./);
// Catches: the answer to a removal from a team that stands nowhere, as the page of teams doesn't show or redraw it.
const plainApi = adminPage.api;
adminPage.api = async (path, body) => body ? { left: ["pods go on"], closed: ["gils"] } : plainApi(path);
adminPage.route = () => ({ page: "admin", ns: "teams" });
drawer = [];
await adminPage.changeTeam("blue", { action: "drop", person: "2".repeat(20), login: "gil" });
assert(drawer.flatMap(texts).join("|").includes("\u2068gil\u2069 is out of team blue.|pods go on|Being cleaned up by themselves: gils."), drawer.flatMap(texts).join("|"));
adminPage.api = plainApi;
adminPage.state.said = null;
adminPage.route = () => ({ page: "admin", ns: "people" });
listed_ = async () => [waiter];
await adminPage.requests();
press("eve", "Refuse");
assert.match(asked_to.said, /14 days/);
posted.length = 0;
await asked_to.submit();
assert.equal(posted[0][1], '{"action":"refuse","login":"eve"}');
// Catches: an approval without the team that the row shows, or for another one.
listed_ = async path => path === "people" ? [{ ...waiter, team: "blue" }] : known;
teams_ = [blue, { name: "empty", members: [] }];
await adminPage.requests();
assert(vm.runInContext("peoplePage()", adminPage).flatMap(texts).join("|").includes("Account number 666, team blue, asked"));
posted.length = 0;
await press("eve", "Approve");
assert.equal(posted[0][1], '{"action":"approve","login":"eve","team":"blue"}');
// Catches: who was refused approved without the team that the row shows.
listed_ = async path => path === "people" ? [] : [{ ...waiter, name: "bo", state: "refused", team: "blue" }, { ...waiter, key: "1".repeat(20), name: "me", state: "approved", you: true, admin: true }];
await adminPage.requests();
posted.length = 0;
await press("bo", "Approve");
assert.equal(posted[0][1], '{"action":"approve","login":"bo","team":"blue"}');
// Catches: "Block" offered to who looks, which the server refuses, or gone for everybody; the right of who looks that
// they can't give up, and a global admin offered of who isn't approved.
assert.deepEqual([buttonsOf("me").filter(Boolean).map(b => b.textContent), buttonsOf("bo").filter(Boolean).map(b => b.textContent)], [["Take away global admin"], ["Approve", "Block"]]);
// Catches: a team whose only admin is blocked shown as looked after or as empty, their entry without a way to remove it,
// and a team removed without the question or another one.
teams_ = [{ name: "gone", members: [{ key: "3".repeat(20), name: "cy", role: "admin", blocked: true }] }];
listed_ = async path => path === "people" ? [] : known;
await adminPage.requests();
const stopped_ = vm.runInContext("teamsPage()", adminPage).flatMap(texts).join("|");
assert.match(stopped_, /gone\|No admin: make somebody one\.\|\u2068cy\u2069[^|]*\|blocked, admin\|Remove\|.*Remove team/);
assert(!/Nobody is in it|Make member/.test(stopped_), stopped_);
posted.length = 0;
asked_to = null;
await vm.runInContext("teamsPage()", adminPage).flatMap(e => [e, ...e.children || []]).find(x => x["aria-label"] === "Remove team gone").onclick();
assert.deepEqual([posted, asked_to.title], [[], "Remove team gone?"]);
await asked_to.submit();
assert.equal(posted[0].join(" "), 'teams/gone {"action":"remove"}');
teams_ = [blue, { name: "empty", members: [] }];
listed_ = async path => path === "people" ? [{ ...waiter, team: "blue" }] : known;
await adminPage.requests();
// Catches: a button that lets in before the number and age of the account are on the page, one that stays after another
// name is typed, an answer for an earlier name that counts, a name taken for markup, and a number by hand that isn't sent.
const lookups_ = [], fetched = adminPage.api;
adminPage.api = (path, body) => {
  if (path.startsWith("people/account")) return new Promise((resolve, reject) => lookups_.push({ path, resolve, reject }));
  if (!body) return fetched(path);
  posted.push([path, JSON.stringify(body)]);
  return Promise.resolve({ result: "let in", role: "member" });
};
teams_ = [blue];
adminPage.state.said = null;
adminPage.route = () => ({ page: "admin", ns: "people" });
listed_ = async path => path === "people" ? [] : known;
await adminPage.requests();
nodes.dialog = Object.assign(element("dialog"), { showModal() {}, close() {} });
everything_(element("div", {}, ...vm.runInContext("peoplePage()", adminPage))).find(e => e.textContent === "Let somebody in").onclick();
const added_ = () => {
  const all = everything_(nodes.dialog.children[0]), inputs = all.filter(e => e.tag === "input"), pick = all.find(e => e.tag === "select");
  return { form: nodes.dialog.children[0], name: inputs[0], number: inputs[1], team: pick, submit: all.find(e => e.type === "submit"),
    look: all.find(e => e.textContent === "Look up"), shown: () => texts(nodes.dialog.children[0]).join("|"), all: () => everything_(nodes.dialog.children[0]) };
};
let dialog_ = added_();
const typed_ = (input, text) => { input.value = text; input.oninput?.(); };
for (const input of [dialog_.number, dialog_.team]) input.value = "";
assert(dialog_.submit.disabled, "before anything is typed");
typed_(dialog_.name, "amos");
assert(dialog_.submit.disabled, "a name alone");
let looking = dialog_.look.onclick();
assert(dialog_.submit.disabled, "while it is looked up");
assert.equal(lookups_[0].path, "people/account?name=amos");
lookups_[0].resolve({ name: "<b>amos</b>", number: "4242", made: "2011-01-25T18:44:36Z", profile: "https://github.com/amos" });
await looking;
assert(!dialog_.submit.disabled, "the account is there");
assert.match(dialog_.shown(), new RegExp(`<b>amos<\/b>\\|Account number 4242, made on ${dayOf("2011-01-25T18:44:36Z", true)}`));
assert.equal(dialog_.all().find(e => e.tag === "a").href, "https://github.com/amos");
typed_(dialog_.name, "amo");
assert(dialog_.submit.disabled && !dialog_.shown().includes("4242"), "another name");
looking = dialog_.look.onclick();
typed_(dialog_.name, "bert");
const later = dialog_.look.onclick();
lookups_[2].resolve({ name: "bert", number: "7" });
await later;
lookups_[1].resolve({ name: "amo", number: "666" });
await looking;
assert(!dialog_.shown().includes("666") && dialog_.shown().includes("Account number 7, age unknown"), "a late answer");
looking = dialog_.look.onclick();
lookups_[3].reject(Object.assign(new Error("GitHub can't be asked"), { status: 502 }));
await looking;
assert(dialog_.submit.disabled && dialog_.shown().includes("GitHub can't be asked"));
posted.length = 0;
await dialog_.form.onsubmit({ preventDefault() {} });
assert.equal(posted.length, 0, "sent without an account");
typed_(dialog_.number, "77");
assert(!dialog_.submit.disabled && dialog_.all().some(e => e.tag === "p" && e.hidden === false && e.textContent.startsWith("Nothing is looked up")));
dialog_.team.value = "blue";
await dialog_.form.onsubmit({ preventDefault() {} });
assert.equal(posted[0][1], '{"action":"add","number":"77","login":"bert","team":"blue"}');
// Catches: somebody let in told with the look of an error.
assert.equal(everything_(element("div", {}, ...vm.runInContext("peoplePage()", adminPage))).find(e => e.role === "status").className, "why ok");
assert(adminPage.state.said[0].includes("\u2068bert\u2069, number 77, is let in") && adminPage.state.said[0].endsWith("In team blue: member."), adminPage.state.said[0]);
everything_(element("div", {}, ...vm.runInContext("peoplePage()", adminPage))).find(e => e.textContent === "Let somebody in").onclick();
dialog_ = added_();
for (const input of [dialog_.number, dialog_.team]) input.value = "";
typed_(dialog_.name, "amos");
looking = dialog_.look.onclick();
lookups_[4].resolve({ name: "Amos", number: "4242" });
await looking;
posted.length = 0;
await dialog_.form.onsubmit({ preventDefault() {} });
assert.equal(posted[0][1], '{"action":"add","number":"4242","login":"Amos","team":""}');
// Catches: an answer that reads as if somebody was let in who was in already, or that leaves out the role.
assert.deepEqual([["let in", ""], ["in already", ""], ["renamed", "admin"]].map(([result, role]) => adminPage.addedText({ result, role }, "x", "blue")),
  ["x is let in, and can work at the first sign-in.", "x was in already.", "x was in already: the name is up to date now. In team blue: admin."]);
adminPage.api = fetched;
adminPage.state.said = null;

// Catches: a wrong word on the number or the limit of a team, or a team above its limit that doesn't stand out.
const counted = team => { const at = element("p"); adminPage.drawCount(at, team); return `${at.className}: ${texts(at).join("")}`; };
assert.deepEqual([{ environments: 1 }, { environments: 5, limits: { environments: 5 } }, { environments: 7, limits: { environments: 5 } }, { limits: { environments: 5 } }, { environments: 2, limits: { unreadable: true } }].map(counted),
  ["soft: 1 environment, no limit.", "soft: 5 of 5 environments.", "why: 7 of 5 environments: above its limit.", "soft: Its environments can't be counted now, its limit is 5.",
    "why: 2 environments. Its limits can't be read: it gets nothing new until a global admin sets them anew."]);
// Catches: limits on time or memory that the panel of teams doesn't show or calls "no limit", the environments above them
// missing or of another team, and ones that stay after the limit was raised while a name is being typed.
vm.runInContext(piece("const spell", "function lifetime("), adminPage);
assert.equal(counted({ environments: 2, limits: { sleepAfter: "8h" } }), "soft: 2 environments, no limit on their number.");
assert.equal(counted({ environments: 2, limits: { unreadable: true, why: "the values are wrong" } }), "why: 2 environments. It gets nothing new: the values are wrong.");
const periods = limits => {
  const at = element("div");
  adminPage.drawPeriods(at, { name: "blue", limits });
  return texts(at).join("|");
};
adminPage.state.envs = [{ name: "amys", team: "blue", aboveLimit: "it sleeps after 1d" }, { name: "gils", team: "blue" }, { name: "gil-red", team: "red", aboveLimit: "it is kept" }];
assert.equal(periods({ sleepAfter: "8h", deleteAfter: "14d" }), "At most: sleep after 8 hours, delete after 14 days.|amys is above the limit: it sleeps after 1d.");
adminPage.state.envs = [];
assert.equal(periods({ sleepAfter: "1h" }), "At most: sleep after 1 hour.");
assert.equal(periods(), "");
// Catches: a standard limit that reads as one set on the team, or says so at each number.
assert.equal(periods({ memoryGi: 8, sleepAfter: "1h", deleteAfter: "1d", fromValues: ["environments", "sleepAfter", "deleteAfter"] }),
  "At most: 8Gi of memory for each environment, sleep after 1 hour, delete after 1 day.|From the values of the chart: the number of environments, the times.");
assert.equal(counted({ environments: 2, limits: { memoryGi: 16 } }), "soft: 2 environments, no limit on their number.");
assert.equal(periods({ memoryGi: 16 }), "At most: 16Gi of memory for each environment.");
assert.equal(periods({ memoryGi: 16, sleepAfter: "1h" }), "At most: 16Gi of memory for each environment, sleep after 1 hour.");
teams_ = [{ name: "blue", members: [], limits: { sleepAfter: "8h" } }];
adminPage.route = () => ({ page: "admin", ns: "teams" });
await adminPage.requests();
drawer = vm.runInContext("teamsPage()", adminPage);
const periodsOfBlue = adminPage.state.periods.get("blue");
teams_ = [{ name: "blue", members: [], limits: { sleepAfter: "2d" } }];
await adminPage.requests();
assert.deepEqual(texts(periodsOfBlue), ["At most: sleep after 2 days."]);
// Catches: a new standard that redraws the panel, or that the dialog doesn't get.
const unmoved = drawer;
teams_ = [{ name: "blue", members: [], limits: { sleepAfter: "2d" }, standard: { memoryGi: 8 } }];
await adminPage.requests();
assert.deepEqual([drawer === unmoved, adminPage.state.teams[0].standard.memoryGi], [true, 8]);
adminPage.state.envs = envsOf;
// Catches: a new number that redraws the page of teams, which empties a name that is being typed, or one that stays the old one.
const numbered = n => { teams_ = [{ name: "blue", members: [], environments: n, limits: { environments: 5 } }]; return adminPage.requests(); };
adminPage.route = () => ({ page: "admin", ns: "teams" });
await numbered(4);
const before_ = drawer, line = adminPage.state.counts.get("blue");
listed_ = async path => path === "people" ? [waiter] : known; // somebody new waits as well
await numbered(6);
assert.deepEqual([drawer === before_, texts(line).join("")], [true, "6 of 5 environments: above its limit."]);
adminPage.route = () => ({ page: "admin", ns: "people" });
teams_ = [blue, { name: "empty", members: [] }];
await adminPage.requests();
// Catches: a page of teams without its members or a word on a team without an admin, and a button that changes another
// team, another person or gives another role.
const panel = () => vm.runInContext("teamsPage()", adminPage);
assert.match(panel().flatMap(texts).join("|"), /blue\|\u2068amy\u2069[^|]*\|admin\|Make member\|Remove\|\u2068gil\u2069[^|]*\|member\|Make admin\|Remove\|.*empty\|No admin: make somebody one.\|Nobody is in it/);
const all = e => [e, ...e.children?.flatMap(all) || []];
const pressed = async label => {
  posted.length = 0;
  await panel().flatMap(all).find(x => x["aria-label"] === label).onclick();
  return posted[0].join(" ");
};
const form = panel().find(e => e.onsubmit), [name, first] = form.children;
name.value = "red";
first.value = waiter.key;
posted.length = 0;
await form.onsubmit();
const someone = '"person":"0123456789abcdef0123","login":"amy"';
assert.equal(posted[0].join(" "), `teams/red {"action":"make",${someone}}`);
assert.equal(await pressed("Make amy a member of blue"), `teams/blue {"action":"member","person":"${"1".repeat(20)}","login":"amy"}`);
assert.equal(await pressed("Make gil an admin of blue"), `teams/blue {"action":"admin","person":"${"2".repeat(20)}","login":"gil"}`);
// Catches: who is taken out without the question, one that names what stays or leaves out what is cleaned up.
posted.length = 0;
await panel().flatMap(all).find(x => x["aria-label"] === "Remove gil from blue").onclick();
assert.deepEqual([posted, asked_to.title], [[], "Remove \u2068gil\u2069 from blue?"]);
assert.match(asked_to.said, /Cleaned up at once, with everything that runs there: gils\./);
assert.doesNotMatch(asked_to.said, /gil-shut|gil-red/);
await asked_to.submit();
assert.equal(posted[0].join(" "), `teams/blue {"action":"drop","person":"${"2".repeat(20)}","login":"gil"}`);
// Catches: clean-up promised of what a global admin keeps.
blue.members.push({ key: waiter.key, name: "amy2", role: "member" });
const listedOthers = adminPage.state.others;
adminPage.state.others = [{ key: waiter.key, admin: true }];
await panel().flatMap(all).find(x => x["aria-label"] === "Remove amy2 from blue").onclick();
assert.match(asked_to.said, /global admin, so nothing of theirs is cleaned up/);
adminPage.state.others = listedOthers;
blue.members.pop();
for (const [label, action] of [["Add a member to empty", "member"], ["Add an admin to empty", "admin"]]) {
  const shown = panel(), at = shown.flatMap(all).find(x => x["aria-label"] === "Somebody to add to empty");
  at.value = waiter.key;
  posted.length = 0;
  await shown.flatMap(all).find(x => x["aria-label"] === label).onclick();
  assert.equal(posted[0].join(" "), `teams/empty {"action":"${action}",${someone}}`);
}
// Catches: the page of teams drawn anew for somebody who only waits, which empties a name being typed, or not drawn
// when a team changed.
adminPage.route = () => ({ page: "admin", ns: "teams" });
listed_ = async path => path === "people" ? [waiter] : known;
await adminPage.requests();
drawer = [];
listed_ = async path => path === "people" ? [] : known;
await adminPage.requests();
assert.equal(drawer.length, 0, "drawn anew for who waits");
teams_ = [blue];
await adminPage.requests();
assert(drawer.flatMap(texts).includes("blue"), "a change of the teams isn't drawn");
listed_ = async () => { throw Object.assign(new Error("no"), { status: 403 }); };
posted.length = 0;
await adminPage.requests();
// Catches: the page of teams left standing for who lost the right of admin, and drawn as one that isn't theirs.
assert.deepEqual(nameSays(), ["ada", ""], "the name counts no request for who may decide nothing");
adminPage.adminPage(); // what the next poll draws
assert.match(drawer.flatMap(texts).join("|"), /Only for admins/, "the page of teams stays for who may not see it");
await adminPage.requests();
assert.equal(posted.length, 1, "asks again after a 403");
// Catches: the number kept for who is no admin at all, or the server asked about people for them.
adminPage.state.requests = [waiter];
adminPage.state.whoStamp = "";
adminPage.state.notAdmin = false; // of the 403 above, the right to decide is back
adminPage.drawWho(); // the name of who may decide, with one who waits
assert.deepEqual(nameSays(), ["ada, 1 notification", "1"], "a number to take away");
for (const me of [{ login: "ada" }, undefined]) {
  Object.assign(adminPage.state, { me });
  posted.length = 0;
  await adminPage.requests();
  assert.deepEqual([nameSays(), closed.at(-1), posted], [[me ? "ada" : "no name", ""], "closed", []]);
}
// The page of who waits, for whoever is here, by app.js itself. The API answers from "answers"; a function there may throw.
const waitingFor = (me, answers) => {
  const nodes = {}, sent = [], closed = [];
  let drawer = [], app = [];
  const box_ = id => { const n = Object.assign(element("div"), { dataset: {}, close() {} }), fill = n.replaceChildren; return Object.assign(n, { replaceChildren: (...all) => { fill(...all); drawer = all; if (id === "app") app = all; } }); };
  const page = vm.createContext({
    state: { cluster: true, me: me && { login: "ada", ...me }, envs: [], jobs: [], polled: true }, rule: {}, el: element, clearTimeout() {}, setTimeout: () => 0, may: () => false, opens: () => false, givable: () => false,
    route: () => ({ page: "", ns: "" }), document: { title: "", addEventListener() {}, querySelector: () => ({ hidden: null }) }, history: { replaceState() {} },
    button: (text, _, onclick, props = {}) => Object.assign(element("button", { textContent: text, ...props }), { onclick }),
    panelHead: title => element("h1", { textContent: title }), closePanel: () => { closed.push("closed"); if (nodes.drawer) delete nodes.drawer.dataset.panel; },
    $: id => nodes[id] ||= box_(id),
    api: async (path, body) => {
      if (sent.push(body ? `${path} ${JSON.stringify(body)}` : path) > 20) throw new Error("goes on asking");
      const answer = answers[body ? "post" : path];
      const given = typeof answer === "function" ? answer() : answer ?? [];
      return path === "me" && !body ? { login: "ada", ...given } : given;
    },
  });
  vm.runInContext(piece("const later =", "function route(") + piece("let errorTimer", "/* Signing in") + saying + piece("const panels = {", "  workspace() {") + "};" + piece("// Who waits, for a global admin", "function emptyPage()") + piece("let menuButton", "/* Detail panel */") + piece("function drawConnecting(", "function waitingPage(") + piece("/* Admin pages", "/* `ploceus login`"), page);
  const panel = () => vm.runInContext("peoplePage()", page);
  const teams = () => vm.runInContext("teamsPage()", page);
  return { page, nodes, sent, closed, panel, teams, all: () => app, said: () => panel().flatMap(texts).join("|"),
    drawn: () => drawer.flatMap(texts).join("|"), onThePage: () => app.flatMap(texts).join("|") };
};
const forbidden = () => { throw Object.assign(new Error("no"), { status: 403 }); };
// What the button at the name says: its label for a reader, and the number in it.
const nameOf = ({ nodes }) => {
  const all = e => [e, ...(e.children || []).flatMap(all)];
  const at = nodes.who ? all(nodes.who) : [];
  return [at.find(e => e.id === "person")?.["aria-label"] ?? "no name", at.find(e => e.className === "count")?.textContent ?? ""];
};
const asker = { ...waiter, team: "blue" };
// What the menu under the name offers.
const underTheName = ({ page, nodes }) => {
  const all = e => [e, ...(e.children || []).flatMap(all) || []];
  page.closeMenu();
  all(nodes.who).find(e => e.tag === "button").onclick();
  const items = all(nodes.who).find(e => e.id === "menu").children.map(e => e.textContent);
  page.closeMenu();
  return items;
};

// Catches: a team admin without the count, the rows or the number for the teams, offered to block, or not told for which
// teams they decide.
let wp = waitingFor({ adminOf: ["blue"] }, { people: [asker] });
await wp.page.requests();
assert.deepEqual(nameOf(wp), ["ada, 1 notification", "1"]);
assert.match(wp.said(), new RegExp(`You decide who asks for team blue; a global admin decides about the rest\\..*\\|eve\\|Account number 666, team blue, asked ${momentOf(asker.since)}[^|]*\\|Approve\\|Refuse$`));
wp = waitingFor({ adminOf: ["blue", "red"] }, {});
await wp.page.requests();
assert.deepEqual(nameOf(wp), ["ada", ""]);
assert(wp.said().includes("teams blue, red;"), wp.said());
// Catches: a page of teams that says nothing while there are none, and one that tells an admin of a team to make a team,
// which only a global admin may do.
wp = waitingFor({ admin: true }, { teams: [] });
await wp.page.requests();
assert.match(wp.teams().flatMap(texts).join("|"), /No teams yet\. Make one with its first admin\./, wp.teams().flatMap(texts).join("|"));
wp = waitingFor({ adminOf: ["blue"] }, { teams: [] });
await wp.page.requests();
assert.doesNotMatch(wp.teams().flatMap(texts).join("|"), /No teams yet/, "an admin of a team never stands here with no team");
// Catches: a member, or somebody who is only in teams, whose page asks about people.
for (const me of [{ teams: ["blue"] }, { adminOf: [] }]) {
  wp = waitingFor(me, { people: [asker] });
  await wp.page.requests();
  assert.deepEqual([wp.sent, nameOf(wp)], [[], ["ada", ""]], "the name of a member, and nothing asked about people");
}
// Catches: a name that still counts who waits after a 403, or a page that goes on asking.
wp = waitingFor({ adminOf: ["blue"] }, { people: forbidden });
await wp.page.requests();
await wp.page.requests();
assert.deepEqual([wp.sent, nameOf(wp)[0], wp.closed], [["people"], "ada", []]);
// Catches: a menu that says nothing to who may decide while the list of who waits was never
// read, one that hides their other lines or counts the unread list as one, and one that goes on saying it after the first
// answer.
for (const [me, list, label, says] of [[{ admin: true }, [asker], "me, 2 notifications", "asks to be let in"],
  [{ adminOf: ["blue"] }, [], "me", ""]]) {
  const answers = { me: { ...me, login: "me" }, people: () => { throw new Error("no answer"); } };
  wp = waitingFor(undefined, answers);
  vm.runInContext(piece("async function approved(", "// \"Connect\" is for whoever"), wp.page);
  const all = e => [e, ...(e.children || []).flatMap(all)];
  const menu = () => {
    wp.page.closeMenu();
    all(wp.nodes.who).find(e => e.tag === "button").onclick();
    const said = all(wp.nodes.who).find(e => e.id === "menu").children.filter(e => e.className === "notice" || e.tag === "p").map(e => e.textContent).join("|");
    wp.page.closeMenu();
    return said;
  };
  assert.equal(await wp.page.approved(), true);
  await assert.rejects(wp.page.requests(), /no answer/);
  wp.page.drawWho(); // the poll of the environments draws it, whatever came of the list
  assert.deepEqual([nameOf(wp), menu()], [["me", ""], "Who waits can't be read yet."]);
  if (list.length) {
    wp.page.state.jobs = [{ ns: "a", repo: "shop", kind: "deploy", failed: true, by: "me" }];
    wp.page.drawWho();
    assert.deepEqual([nameOf(wp), menu()], [["me, 1 notification", "1"], "Deploying \u2068shop\u2069 in \u2068a\u2069 failed"], "their other lines");
  }
  answers.people = list;
  await wp.page.requests();
  assert.equal(nameOf(wp)[0], label, "the first answer takes over");
  assert(says ? menu().includes(says) : menu() === "", menu());
}
// Catches: the line of the copies standing for who is no global admin, asked again at every poll, left out of the number,
// staying on after the trouble went, and taking the line of who asks to be let in away when its own answer fails.
const linesOfName = ({ page, nodes }) => {
  const all = e => [e, ...(e.children || []).flatMap(all)];
  page.closeMenu();
  all(nodes.who).find(e => e.tag === "button").onclick();
  const said = all(nodes.who).find(e => e.id === "menu").children.filter(e => (e.className || "").split(" ").includes("notice")).map(e => [e.tag, e.textContent]);
  page.closeMenu();
  return said;
};
for (const me of [{ adminOf: ["blue"] }, { teams: ["blue"] }]) {
  wp = waitingFor(me, { copies: { trouble: "Copies of the backup: no copy can be made" } });
  await wp.page.requests();
  assert.deepEqual([wp.sent.includes("copies"), linesOfName(wp)], [false, []], "who leads a team, or is only a member of one, asks nothing of the copies and gets no line");
}
const answers_ = { people: [asker], copies: { trouble: "Copies of the backup: <b>gone</b> is missing" } };
wp = waitingFor({ admin: true }, answers_);
await wp.page.requests();
await new Promise(r => setTimeout(r, 0)); // the answer of the copies comes on its own, after those of who waits
assert.deepEqual(linesOfName(wp), [["a", "\u2068eve\u2069 asks to be let in for team blue"], ["p", "Copies of the backup: <b>gone</b> is missing"]], "one line of the server's own, read as text, without a link, under who asks");
assert.deepEqual(nameOf(wp), ["ada, 2 notifications", "2"], "and counted with the others");
wp.sent.length = 0;
vm.runInContext("copiesAt = Date.now()", wp.page); // the minute of the question hasn't come round again
await wp.page.requests();
assert(!wp.sent.includes("copies"), "asked again at the next poll");
vm.runInContext("copiesAt = 0", wp.page); // and it has now
answers_.copies = { trouble: "" };
await wp.page.requests();
await new Promise(r => setTimeout(r, 0));
assert.deepEqual([linesOfName(wp), nameOf(wp)], [[ ["a", "\u2068eve\u2069 asks to be let in for team blue"] ], ["ada, 1 notification", "1"]], "and the line goes when the trouble goes");
// Catches: an answer about the copies that fails and says nothing, or takes the line of who asks to be let in away.
wp = waitingFor({ admin: true }, { people: [asker], copies: () => { throw new Error("no answer"); } });
await wp.page.requests();
await new Promise(r => setTimeout(r, 0));
assert.deepEqual(linesOfName(wp), [["a", "\u2068eve\u2069 asks to be let in for team blue"], ["p", "How the copies of the backup stand can't be read"]], "who asks keeps their line, and the copies say they can't be read");
// Catches: copies that nobody hears of while the list of people can't be read, and a line that stays with who is a global
// admin no more.
wp = waitingFor({ admin: true }, { people: () => { throw new Error("no answer"); }, copies: { trouble: "No copy of the backup was made yet" } });
await assert.rejects(wp.page.requests(), /no answer/);
await new Promise(r => setTimeout(r, 0));
assert.deepEqual(linesOfName(wp), [["p", "No copy of the backup was made yet"]]);
wp.page.state.notAdmin = true;
wp.page.drawWho();
assert.deepEqual(linesOfName(wp), []);
// Catches: a global admin who is one no more losing the button, though they are an admin of a team.
let refusals = 1;
wp = waitingFor({ admin: true, adminOf: ["blue"] }, { people: () => refusals-- ? forbidden() : [asker] });
await wp.page.requests();
assert.deepEqual([wp.sent, nameOf(wp)], [["copies", "people", "people", "people/decided", "teams"], ["ada, 1 notification", "1"]]);
// Catches: the same, as the server answers it: nothing is refused, so the page goes on offering "Block" and the pages
// of Admin to who became an admin of a team, and on the page of teams also "Make team".
const own = admin => ({ ...asker, key: "1".repeat(20), name: "me", state: "approved", you: true, ...(admin && { admin }) });
const answered = { people: [asker], "people/decided": [own(true)], me: { adminOf: ["blue"] } };
wp = waitingFor({ admin: true }, answered);
await wp.page.requests();
assert(wp.said().includes("Block"), "a global admin blocks"); // or the check below proves nothing
answered.teams = [{ name: "blue", members: [{ key: own().key, name: "me", role: "admin" }] }];
await wp.page.requests();
wp.page.route = () => ({ page: "admin", ns: "teams" });
answered["people/decided"] = [own(false)];
await wp.page.requests();
assert.deepEqual(nameOf(wp), ["ada, 1 notification", "1"], "the number for who leads a team");
assert(wp.drawn().includes("A global admin adds people") && !/Make team|Remove team/.test(wp.drawn()), wp.drawn());
wp.page.route = () => ({ page: "admin", ns: "people" });
answered["people/decided"] = [own(true)];
wp.page.state.notAdmin = false;
await wp.page.requests();
answered["people/decided"] = [own(false)];
await wp.page.requests();
assert(wp.drawn().includes("team blue;") && !/Block|Everybody else/.test(wp.drawn()), wp.drawn());
wp.sent.length = 0;
await wp.page.requests();
assert.deepEqual(wp.sent, ["people", "people/decided", "teams"]);

// Catches: who gives up their own right and never reads what it closed, as the panel that would say it is gone.
let mine = true;
wp = waitingFor({ admin: true }, { people: () => mine ? [] : forbidden(), "people/decided": [own(true)], me: {}, environments: [], post: () => { mine = false; return { left: ["pods go on"], closed: ["mine"] }; } });
await wp.page.requests();
let gone_;
Object.assign(wp.page, { may: () => false, dialog: (title, submit, onsubmit, ...content) => { gone_ = [title, ...content.flatMap(texts)].join("|"); } });
const then = await wp.page.decide({ ...own(true), name: "me" }, { action: "dismiss", login: "me", confirm: "me" });
await then();
assert.match(gone_, /no global admin any more\|You are no global admin any more\.\|pods go on\|Being cleaned up by themselves: mine\./);
assert.deepEqual([nameOf(wp)[0], wp.page.state.me.admin], ["ada", undefined]);

// Catches: an answer that comes after signing out, drawn as a page of Admin over the one that asks to sign in.
for (const [me, late] of [[{ admin: true }, "teams"], [{ adminOf: ["blue"] }, "teams"], [{ admin: true }, "people"]]) {
  const answers = { teams: [] };
  wp = waitingFor(me, answers);
  wp.page.route = () => ({ page: "admin", ns: "teams" });
  answers[late] = () => { wp.page.state.signedOut = true; return late === "teams" ? [{ name: "blue", members: [] }] : forbidden(); };
  await wp.page.requests();
  assert.deepEqual([wp.drawn(), nameOf(wp)[0]], ["", "no name"], `${late} after signing out`);
}
// Catches: a change of the teams that throws who reads far down the page back to its top.
{
  const answers = { teams: [] };
  wp = waitingFor({ admin: true }, answers);
  const $ = wp.page.$;
  wp.page.$ = id => id === "adminmain" ? wp.all().find(e => e.id === id) : $(id);
  wp.page.route = () => ({ page: "admin", ns: "teams" });
  await wp.page.requests();
  const before_ = wp.page.$("adminmain");
  before_.scrollTop = 300;
  answers.teams = [{ name: "blue", members: [] }];
  await wp.page.requests();
  assert.deepEqual([wp.page.$("adminmain") === before_, wp.page.$("adminmain").scrollTop], [false, 300]);
}

// Catches: a refused approval that says nothing or something else, or leaves the row of before on the page.
for (const fails of [false, true]) {
  const again = () => { if (fails) throw new Error("Failed to fetch"); return []; };
  const answers = { people: [asker], post: () => { throw Object.assign(new Error("eve asks for another team now; look at the list again"), { status: 409 }); } };
  wp = waitingFor({ adminOf: ["blue"] }, answers);
  wp.page.route = () => ({ page: "admin", ns: "people" });
  await wp.page.requests();
  answers.people = again;
  wp.sent.length = 0;
  await wp.panel().find(e => e.className === "list").children[0].children[1].children[0].onclick();
  assert.deepEqual(wp.sent.slice(0, 2), ['people/0123456789abcdef0123 {"action":"approve","login":"eve","team":"blue"}', "people"]);
  assert.deepEqual([wp.nodes.error.textContent, wp.nodes.error.hidden], ["eve asks for another team now; look at the list again", false]);
  if (!fails) assert(wp.onThePage().includes("Nobody is waiting."), wp.onThePage()); // read, but not drawn anew
}

// A team admin who leads blue and is only a member of red, with their own row among the others.
const meKey = "9".repeat(20), me_ = { ...asker, key: meKey, name: "me", number: "9", state: "approved", you: true };
const gil = { ...me_, key: "2".repeat(20), name: "gil", number: "22", you: false }, boss = { ...gil, key: "4".repeat(20), name: "boss", number: "44", admin: true };
const leading = (mine = "admin") => [{ name: "blue", members: [{ key: meKey, name: "me", role: mine }, { key: gil.key, name: "gil", role: "member" }, { key: boss.key, name: "boss", role: "admin" }, { key: "5", name: "bea", role: "member", blocked: true }] },
  { name: "red", members: [{ key: meKey, name: "me", role: "member" }, { key: "6", name: "rex", role: "member" }] }];
const leads = async (answers = {}, adminOf = ["blue"]) => {
  const full = { people: [], "people/decided": [gil, me_, boss], teams: leading(), me: { adminOf: [] }, environments: [], post: {}, ...answers };
  const made = waitingFor({ adminOf }, full);
  let asked, boxes = [];
  Object.assign(made.page, { may: () => false, guarded: f => f, dialog: (title, submit, onsubmit, ...content) => { asked = { title, submit: onsubmit, said: content.flatMap(texts).join("|") }; boxes.push(asked); } });
  await made.page.requests();
  const teams = () => vm.runInContext("teamsPage()", made.page);
  const buttons = () => teams().flatMap(e => [e, ...(e.children || []).flatMap(c => [c, ...c?.children?.flatMap(x => [x, ...x?.children || []]) || []])]).filter(e => e?.onclick);
  const press = label => buttons().find(b => b["aria-label"] === label).onclick();
  return { ...made, answers: full, teams, press, buttons, boxes, asked: () => asked };
};
// Catches: a team admin shown a team where they are only a member, or offered what only a global admin may do.
let lead = await leads();
const theirs_ = lead.teams().flatMap(texts).join("|");
assert.match(theirs_, /A global admin adds people and makes teams\..*\|blue\|\u2068me\u2069, number 9\|admin\|Make member\|Remove\|\u2068gil\u2069, number 22\|member\|Make admin\|Remove\|\u2068boss\u2069, number 44\|.*\|\u2068bea\u2069\|blocked, member\|Remove\|/);
assert(!/\|red\||rex|Make team|Remove team|Add as/.test(theirs_), theirs_);
// Catches: who leads two teams offered the people of one for the other.
lead = await leads({ teams: [...leading(), { name: "green", members: [{ key: meKey, name: "me", role: "admin" }] }] }, ["blue", "green"]);
assert(!/Add as|Somebody to add|Make team/.test(lead.teams().flatMap(texts).join("|") + lead.buttons().map(b => b["aria-label"]).join()), "offered to add");
// Catches: the own row of a team admin taken for a global admin who is one no more, which asks for ever.
assert.deepEqual(lead.sent, ["people", "people/decided", "teams"]);
// Catches: a team that somebody is made admin of, or no longer leads, while the page is open, not told or still shown.
assert(lead.said().includes("teams blue, green;"), lead.said());
lead.answers.teams = leading("member").concat({ name: "green", members: [{ key: meKey, name: "me", role: "admin" }] });
lead.sent.length = 0;
await lead.page.requests();
assert(lead.said().includes("team green;") && !lead.teams().flatMap(texts).includes("blue"), lead.said());
assert.deepEqual(lead.sent, ["people", "people/decided", "teams"]);
// Catches: the name counting a request for who leads no team any more, while the server still refuses nothing.
lead.answers.teams = leading("member");
await lead.page.requests();
assert.deepEqual(nameOf(lead), ["ada", ""], "no request counted for who leads nothing");
lead.page.adminPage(); // what the next poll draws
assert(lead.drawn().includes("Only for admins"), "the page of teams stays for who leads nothing");

// Catches: a button of a team admin that sends another action, team or person; a removal without the environments of
// that person in that team, or without its answer.
lead = await leads({ post: { left: ["pods go on"] } });
lead.page.state.envs = [{ name: "gil-blue", person: gil.key, team: "blue" }, { name: "gil-red", person: gil.key, team: "red" }];
for (const [label, action] of [["Make gil an admin of blue", "admin"], ["Make boss a member of blue", "member"]]) {
  lead.sent.length = 0;
  await lead.press(label);
  assert.equal(lead.sent[0], `teams/blue {"action":"${action}","person":"${label.includes("gil") ? gil.key : boss.key}","login":"${label.split(" ")[1]}"}`);
}
lead.press("Remove gil from blue");
assert.equal(lead.asked().title, "Remove \u2068gil\u2069, number 22, from blue?");
assert.match(lead.asked().said, /They lose.*there: gil-blue\./);
assert.doesNotMatch(lead.asked().said, /gil-red/);
lead.page.route = () => ({ page: "admin", ns: "teams" });
lead.sent.length = 0;
assert.equal(await lead.asked().submit(), undefined);
assert.equal(lead.sent[0], `teams/blue {"action":"drop","person":"${gil.key}","login":"gil"}`);
assert(lead.drawn().includes("\u2068gil\u2069, number 22, is out of team blue.|pods go on"), lead.drawn());
// Catches: clean-up promised to a team admin of what a global admin keeps.
lead.press("Remove boss from blue");
assert.match(lead.asked().said, /They are a global admin, so nothing of theirs is cleaned up/);

// Catches: who removes or demotes themselves told about "them", left without the answer as the page or "me" is gone, or
// keeping the buttons.
for (const [label, first, meFails] of [["Make me a member of blue", "You are a member of team blue now.", false], ["Remove me from blue", "You are out of team blue.", false], ["Remove me from blue", "You are out of team blue.", true]]) {
  lead = await leads({ post: { left: ["What they started goes on, which they may have copied: their-ns"] }, environments: [{ name: "fresh" }] });
  if (meFails) lead.answers.me = () => { throw new Error("me fails"); };
  let gone = false;
  lead.answers.people = () => gone ? forbidden() : [];
  const post = lead.answers.post;
  lead.answers.post = () => { gone = true; return post; };
  lead.page.route = () => ({ page: "admin", ns: "teams" });
  await lead.press(label);
  if (label.startsWith("Remove")) {
    assert.match(lead.asked().said, /You lose your place in the team, and with it what you may do there\..*of yours/);
    lead.boxes.length = 0;
    await (await lead.asked().submit())();
  }
  assert(lead.asked().said.startsWith(`${first}|What you started goes on, which you may have copied: their-ns`), lead.asked().said);
  assert.deepEqual(nameOf(lead), ["ada", ""], "no request counted for who leads nothing");
  lead.page.adminPage(); // what the next poll draws
  assert(lead.drawn().includes("Only for admins"), lead.drawn());
  assert.deepEqual([lead.page.state.envs.map(e => e.name), lead.nodes.error?.textContent || ""], [["fresh"], meFails ? "me fails" : ""]);
}
// Catches: who demotes themselves in one of two teams, while "me" fails, still shown that team.
lead = await leads({ teams: [...leading(), { name: "green", members: [{ key: meKey, name: "me", role: "admin" }] }], post: { left: ["x"] }, me: () => { throw new Error("me fails"); } }, ["blue", "green"]);
lead.answers["people/decided"] = [gil]; // no own row to tell it by
await (await lead.page.changeTeam("blue", { action: "member", person: meKey, login: "me" }))?.();
assert.deepEqual([...lead.page.state.me.adminOf], ["green"]);
// Catches: a global admin who gives up their right while "me" fails and keeps what only the right gives.
lead = waitingFor({ admin: true }, { "people/decided": [own(true)], me: () => { throw new Error("me fails"); }, post: { left: ["x"] } });
await lead.page.requests();
Object.assign(lead.page, { may: () => false, dialog: () => {} });
await lead.page.decide(own(true), { action: "dismiss", login: "me", confirm: "me" });
assert.deepEqual(underTheName(lead), ["Connect", "Sign out"], "no Admin for who is none any more");
// Catches: a global admin who takes themselves out told about "them", or losing the page that they keep.
const both = { ...me_, admin: true };
lead = waitingFor({ admin: true }, { "people/decided": [both], teams: leading(), me: { admin: true }, environments: [], post: { left: ["x"], could: ["other"], notClosed: ["kept"] } });
let box_;
Object.assign(lead.page, { may: () => false, guarded: f => f, dialog: (title, submit, onsubmit, ...content) => { box_ = { submit: onsubmit, said: content.flatMap(texts).join("|") }; } });
await lead.page.requests();
lead.page.route = () => ({ page: "admin", ns: "teams" });
lead.page.dropDialog("blue", { key: meKey, name: "me" });
assert.match(box_.said, /You are a global admin, so nothing of yours is cleaned up\./);
await (await box_.submit())();
assert.match(box_.said, /these of your own run on.*\|kept\|You could change these.*\|other/);
assert.deepEqual(underTheName(lead), ["Admin", "Connect", "Sign out"], "they keep the pages of Admin");
lead.page.adminPage(); // what the next poll draws
assert(!lead.drawn().includes("Only for admins"), lead.drawn());
// Catches: the answer about oneself, read in its dialog, left standing in the page as well.
assert(!lead.drawn().includes("You could change these"), lead.drawn());
// Catches: the question about oneself that speaks of somebody else.
let self_;
lead.page.dialog = (title, submit, onsubmit, ...content) => { self_ = content.flatMap(texts).join("|"); };
lead.page.decisionDialog("Take away global admin", own(true));
assert.match(self_, /You lose what only the right gives.*no role of yours.*you started.*of yours/);
assert(!/\b(They|they|theirs?|them)\b/.test(self_), self_);

// Catches: a failure about somebody who is gone from the list that doesn't say to look again, or that leaves the row.
for (const change of [p => p.decide(gil, { action: "approve", login: "gil" }), p => p.changeTeam("blue", { action: "admin", person: gil.key, login: "gil" })]) {
  lead = await leads({ post: () => { throw Object.assign(new Error("there is no such person"), { status: 404 }); } });
  lead.sent.length = 0;
  await assert.rejects(change(lead.page), { message: "there is no such person; look at the list again" });
  assert.equal(lead.sent[1], "people", "read again");
}

{
// The forms for settings, by app.js itself. "answers" is as above, and a POST is answered by "post".
const settingsPage = (answers = {}, me = { admin: true }, part = "settings") => {
  const sent = [], infra = [], nodes = {}, followed = [], waits = [];
  const make = (tag, props = {}, ...children) => {
    const e = element(tag, props, ...children);
    e.prepend = (...all) => { e.children.unshift(...all); };
    // As in a browser: only a control or what has a tabIndex takes the focus; how it was asked to is kept.
    const took = e.focus;
    e.focus = how => {
      if (e.disabled || !(["button", "a", "input", "select"].includes(e.tag) || e.tabIndex !== undefined)) return;
      e.tookHow = how;
      page.document.activeElement = e;
      took();
    };
    return e;
  };
  // badge and dot stand together in app.js; here they are made outside the context, so that one can call the other.
  const dot = kind => make("span", { className: "dot " + kind });
  const page = vm.createContext({
    dot, badge: ([kind, text]) => make("span", { className: "pill" }, dot(kind), text),
    state: { cluster: true, me, envs: [], jobs: [], teams: [] }, el: make, URLSearchParams, clearTimeout() {}, guarded: f => f, sent, rule: {}, named: (name, number) => `${name}${number === undefined ? "" : ", number " + number}`, auditReader: () => () => {},
    setTimeout: next => { waits.push(next); return waits.length; }, // the page's own waiting: a check lets it go
    toNs: ns => "#/ns/" + encodeURIComponent(ns),
    nav: { hidden: null },
    button: (text, _, onclick, props = {}) => Object.assign(make("button", { textContent: text, ...props }), { onclick }),
    panelHead: title => make("h1", { textContent: title }), closePanel: () => { delete (nodes.drawer ||= page.$("drawer")).dataset.panel; },
    route: () => ({ page: "admin", ns: page.at }), at: part, history: { replaceState: (_, __, url) => sent.push("address " + url) }, location: { hash: "" },
    document: { title: "", addEventListener() {}, querySelector: () => page.nav, hidden: false, activeElement: null },
    $: id => nodes[id] ||= Object.assign(make("div"), { dataset: {}, shut: 0, showModal() { this.shut = 0; }, close() { this.shut++; } }),
    api: async (path, body) => {
      (/^(shared|jobs)\b/.test(path) ? infra : sent).push(body ? `${path} ${JSON.stringify(body)}` : path); // the shared infra is checked on its own
      const answer = answers[body ? "post " + path : path.split("?")[0]];
      if (answer === undefined) return body ? {} : [];
      return typeof answer === "function" ? answer(body) : answer;
    },
    refresh: async () => {},
    fail: () => {}, dialog: (title, submit, onsubmit) => { page.asked = { title, onsubmit }; }, may: (ns, what) => what === "times", sleepsNow: () => false,
    deployLogs: async (pane, ns, node) => { followed.push(node.job.id); },
  });
  vm.runInContext(`Date.now = () => ${now}`, page); // the clock of the checks
  page.act = (ns, body) => page.api("environments/" + ns, body);
  vm.runInContext(piece("const later =", "function ago(") + piece("const ending =", "function drawEnding(") + piece("let errorTimer", "/* Signing in") + saying +
    piece("const panels = {", "  workspace() {") + "};" + piece("// Who waits, for a global admin", "const moment =") + piece("let menuButton", "/* Detail panel */") + piece("function drawConnecting(", "function waitingPage(") +
    piece("/* Admin pages", "/* `ploceus login`") + piece("/* Values that somebody", "/* Small dialogs */"), page);
  const all = e => !e || typeof e === "string" ? [] : [e, ...(e.children || []).flatMap(all)];
  const panel = async () => {
    nodes.app ||= page.$("app");
    page.adminPage();
    await new Promise(r => setTimeout(r, 0));
    nodes.pages = nodes.app.children.length > 1 ? nodes.app.children[0] : null; // the menu of the admin pages
    nodes.page = nodes.app.children.at(-1);
    nodes.infra = nodes.page.children[1];
    return nodes.page;
  };
  const read = form => all(form).flatMap(e => [e.textContent, ...(e.children || []).filter(c => typeof c === "string")]).filter(Boolean).join("|");
  const field = (form, name) => all(form).find(e => e.tag === "input" && e.name === name);
  const type = (form, name, value) => { const input = field(form, name); input.value = value; input.oninput?.(); };
  const save = form => all(form).find(e => e.tag === "form").onsubmit({ preventDefault() {} });
  const press = (form, text) => all(form).find(e => e.tag === "button" && e.textContent === text)?.onclick();
  return { page, sent, infra, followed, nodes, waits, panel, read, field, type, save, press };
};
const timesForm = async sp => { // the content of the window "Sleep settings"
  const node = sp.page.$("dialog");
  node.shut = 0;
  node.replaceChildren(await sp.page.sleepForm("a", { stands: () => true, close: () => node.close() }));
};
// Catches: shared infra of which the page doesn't say what runs, a second button while an install runs, one that can't
// be cancelled, a failure without its reason, and an install or a cancel that sends something else than what is typed.
const installed = { version: "1.3.0", components: ["jaeger", "mocks"] };
const infraPanel = async jobs => {
  const sp = settingsPage({ policy: {}, shared: installed, jobs }, { admin: true }, "infra");
  await sp.panel();
  await new Promise(r => setTimeout(r, 0));
  return sp;
};
let ip = await infraPanel([{ id: "d0-1", kind: "deploy", running: true }]);
assert.match(ip.read(ip.nodes.infra), /Version 1\.3\.0 runs: jaeger, mocks\..*Version, empty: the newest.*Install/);
assert.equal(texts(ip.nodes.page).filter(t => t === "Shared infra").length, 1, "the page says its name once, not twice");
assert.deepEqual(ip.followed, [], "the deploy of an environment is no install");
ip.type(ip.nodes.infra, "version", " 1.4.0 ");
await ip.save(ip.nodes.infra);
assert.equal(ip.infra.find(s => s.startsWith("shared {")), 'shared {"action":"install","version":"1.4.0"}');
ip = await infraPanel([{ id: "d1-1", uid: "u1", kind: "shared", running: true, by: "bea" }]);
assert.match(ip.read(ip.nodes.infra), /Installing, by bea\..*Cancel/);
assert.doesNotMatch(ip.read(ip.nodes.infra), /\|Install\|/);
assert.equal(ip.followed[0], "d1-1");
ip.press(ip.nodes.infra, "Cancel");
await ip.page.asked.onsubmit();
assert(ip.infra.includes('shared {"action":"cancel","job":"d1-1","uid":"u1"}'), ip.infra.join());
ip = await infraPanel([{ id: "d1-1", kind: "shared", running: false, failed: true, reason: "Helm can't roll out the infra" }]);
assert.match(ip.read(ip.nodes.infra), /The install failed: Helm can't roll out the infra.*/);
assert.match(ip.read(ip.nodes.infra), /Install/);
// Catches: nothing installed told as a version, a cancel that reads like a failure or offers a second cancel, a Job
// that waits told as one that runs, and a panel that stays empty when the server can't be asked.
for (const [answers, says, not] of [
  [{ shared: { components: [] }, jobs: [] }, /No shared infra is installed\./, /Cancel/],
  [{ jobs: [{ id: "d1-1", kind: "shared", running: true, waiting: "waits for its turn" }] }, /It waits for its turn\..*Cancel/, /Installing/],
  [{ jobs: [{ id: "d1-1", kind: "shared", running: true, cancelled: true, cancelledBy: "bea" }] }, /Stopping\. Cancelled by bea\./, /\|Cancel(\||$)/],
  [{ jobs: [{ id: "d1-1", kind: "shared", running: false, failed: true, cancelled: true, cancelledBy: "bea" }] }, /The install was cancelled by bea\./, /failed/],
  [{ shared: () => { throw new Error("no answer"); } }, /The shared infra can't be shown: no answer/, /Install/],
]) {
  const sp = settingsPage({ policy: {}, shared: installed, ...answers }, { admin: true }, "infra");
  await sp.panel();
  await new Promise(r => setTimeout(r, 0));
  assert.match(sp.read(sp.nodes.infra), says);
  assert.doesNotMatch(sp.read(sp.nodes.infra), not);
}
const conflict = () => { throw Object.assign(new Error("changed meanwhile"), { status: 409 }); };
// Catches: an install that is followed from the other admin page, or after that page is left.
const running = { policy: {}, shared: installed, jobs: [{ id: "d1-1", kind: "shared", running: true, by: "bea" }] };
const shown = settingsPage(running, { admin: true }, "settings");
await shown.panel();
assert.deepEqual(shown.followed, [], "a page that shows no install follows none");
const lives = [];
let letGo;
const follow = settingsPage(running, { admin: true }, "infra");
follow.page.deployLogs = async (pane, ns, node, live) => { pane.isConnected = true; follow.followed.push(node.job.id); lives.push(live); await new Promise(r => { letGo = r; }); };
await follow.panel();
assert.deepEqual(follow.followed, ["d1-1"], "the install that runs is followed");
assert.equal(lives[0](), true, "and it goes on while that page stands");
letGo(); // the log of one install ends
await new Promise(r => setTimeout(r, 0));
assert.deepEqual(follow.followed, ["d1-1", "d1-1"], "asked again while the page stands");
follow.page.at = "settings"; // the address moves on
assert.equal(lives.at(-1)(), false, "and followed no more");
letGo();
await new Promise(r => setTimeout(r, 0));
assert.equal(follow.followed.length, 2, "no third look");

// The page of the cluster, from made-up answers of the API. The demo is a laptop and never opens it.
{
  const mib = 1048576, gib = 1073741824;
  const use = (cpuMilli, memoryBytes) => ({ cpuMilli, memoryBytes });
  const readAt = stamp => new Date(stamp).toLocaleTimeString("en-GB", { hour: "2-digit", minute: "2-digit" });
  const whole = {
    at: new Date(now).toISOString(), metrics: "ok", problems: [],
    total: { capacity: use(16000, 64 * gib), used: use(4100, 47 * gib), usedOf: use(16000, 64 * gib), unmeasured: 0 },
    nodes: [
      { name: "node-1", ready: true, cordoned: false, pressure: [], cpuMilli: 8000, memoryBytes: 32 * gib, used: use(2400, 25 * gib) },
      { name: "node-2", ready: false, cordoned: true, pressure: ["disk", "memory", "pid"], cpuMilli: 8000, memoryBytes: 32 * gib, used: use(1700, 22 * gib) },
    ],
    groups: [
      { kind: "environments", pods: 9, used: use(3200, 30 * gib), items: [
        { environment: "bea-test", owner: "bea", team: "green", volumeBytes: 0, pods: 5, used: use(1100, 18 * gib) },
        { environment: "sam-test", owner: "sam", team: "blue", volumeBytes: 30 * gib, pods: 4, used: use(2100, 12 * gib) },
      ] },
      { kind: "builds", pods: 2, used: use(300, 2 * gib), builder: use(100, 512 * mib), items: [
        { job: "d1", what: "deploy", repo: "shop", environment: "sam-test", by: "sam", pods: 1, used: use(200, gib) },
        { job: "d2", what: "destroy", repo: "shop", environment: "sam-test", by: "bea", pods: 1, used: use(100, 512 * mib) },
        { job: "d3", what: "shared", pods: 1, used: use(50, 300 * mib) },
      ] },
      { kind: "group", name: "Runners", pods: 6, used: use(500, 11 * gib) },
      { kind: "other", pods: 14, used: use(100, 4 * gib) },
    ],
    dashboard: "https://dashboard.example/cluster",
  };
  const clusterSeen = async (answers, me = { admin: true }) => {
    const sp = settingsPage(answers, me, "cluster");
    await sp.panel();
    sp.box = sp.nodes.page.children[1]; // under the name of the page stands the page itself
    sp.words = () => texts(sp.box).join("|");
    sp.asks = () => sp.sent.filter(s => s === "cluster").length;
    sp.next = async () => { assert(sp.waits.length, "the page waits for nothing"); sp.waits.shift()(); await new Promise(r => setTimeout(r, 0)); };
    return sp;
  };
  const piece = box => name => beneath(box).find(e => e.className === name);
  const groupRows = box => piece(box)("groups").children.filter(e => (e.className || "").includes("row") && !(e.className || "").includes("head"));
  const groupNames = box => groupRows(box).map(e => texts(e.children[0])[0]);
  const cellValues = row => beneath(row).filter(e => e.className === "cell").map(e => e.children.length ? e.children.at(-1).textContent : e.textContent);
  const openGroup = (sp, label) => sp.press(sp.box, label);

  // Catches: the page of the cluster saying nothing of its bars, its nodes and who uses what, and a node that is short
  // of disk or not ready standing without a word for it.
  const cl = await clusterSeen({ cluster: whole });
  assert.equal(cl.nodes.page.children[0].textContent, "Cluster", "the page says which of them it is");
  assert.deepEqual(piece(cl.box)("bars").children.map(b => beneath(b).filter(e => e.tag === "meter").map(m => [m["aria-label"], m.min, m.max, m.value])),
    [[["CPU", 0, 16000, 4100]], [["Memory", 0, 64 * gib, 47 * gib]]], "a meter for CPU and one for memory");
  assert(cl.words().includes("4.1 of 16 cores") && cl.words().includes("47 of 64 Gi"), cl.words());
  const nodeRows = piece(cl.box)("rows");
  assert.deepEqual(nodeRows.children.map(r => texts(r)), [
    ["node-1", "Ready", "CPU", "30%", "Memory", "78%"],
    ["node-2", "Not ready", "Cordoned", "Disk almost full", "Memory almost full", "Too many processes", "CPU", "21%", "Memory", "69%"],
  ], "the nodes in the order of the answer, each with what it is short of");
  assert.deepEqual(nodeRows.children.map(r => beneath(r).filter(e => (e.className || "").startsWith("dot"))
    .flatMap(e => e.className.split(" ").filter(word => word !== "dot"))), [["ok"], ["bad", "", "bad", "bad", "bad"]], "a problem has the look of one, and the word beside it");
  assert.deepEqual(groupNames(cl.box), ["Environments", "Runners", "Builds and deploys", "Everything else"], "the largest first, and Everything else last of all");
  assert.deepEqual(groupRows(cl.box).map(cellValues), [["9", "3.2", "30 Gi"], ["6", "0.5", "11 Gi"], ["2", "0.3", "2.0 Gi"], ["14", "0.1", "4.0 Gi"]]);
  assert.deepEqual(groupRows(cl.box).map(e => e.children[0]["aria-expanded"]), ["false", undefined, "false", undefined], "closed at first, and only two of them open");
  assert(!cl.words().includes("bea-test"), "what stands under a closed group is not drawn at all");
  openGroup(cl, "Environments");
  assert.deepEqual(piece(cl.box)("items").children.map(r => texts(r)), [
    ["bea-test", "of \u2068bea\u2069, team green, no volumes", "Pods", "5", "CPU", "1.1", "Memory", "18 Gi"],
    ["sam-test", "of \u2068sam\u2069, team blue, volumes 30 Gi", "Pods", "4", "CPU", "2.1", "Memory", "12 Gi"],
  ], "an environment: the way to it, who it belongs to, what it takes, and what its volumes ask for");
  assert.equal(piece(cl.box)("items").children[0].children[0].children[0].href, "#/ns/bea-test", "its name leads to the environment");
  openGroup(cl, "Builds and deploys");
  assert.deepEqual(beneath(cl.box).filter(e => e.className === "items")[1].children.map(r => texts(r)), [
    ["Deploy", "shop, sam-test, by \u2068sam\u2069", "Pods", "1", "CPU", "0.2", "Memory", "1.0 Gi"],
    ["Removal", "shop, sam-test, by \u2068bea\u2069", "Pods", "1", "CPU", "0.1", "Memory", "512 Mi"],
    ["Shared infra", "Pods", "1", "CPU", "0.1", "Memory", "300 Mi"],
    ["The builder, for all of them", "CPU", "0.1", "Memory", "512 Mi"],
  ], "a build in words, and the builder as a row of its own");
  const link = beneath(cl.box).find(e => e.tag === "a" && e.textContent === "Dashboard");
  assert.deepEqual([link.href, link.rel, link.target], ["https://dashboard.example/cluster", "noreferrer noopener", "_blank"], "the dashboard opens elsewhere");

  // Catches: 40 mCPU standing there as 0, and a whole of 16.4 cores as 16.4.
  const as = code => vm.runInContext(code, cl.page);
  assert.deepEqual([0, 40, 49, 50, 4100, 9949, 10000, 16400].map(m => as(`cores({ cpuMilli: ${m} })`)),
    ["0.0", "less than 0.1", "less than 0.1", "0.1", "4.1", "9.9", "10", "16"]);
  assert.deepEqual([0, 0.04 * mib, 0.4 * mib, 500 * 1024, 512 * mib, 900 * mib, gib, 47 * gib].map(b => as(`gib(${b})`)),
    ["0.0 Gi", "less than 0.1 Mi", "0.4 Mi", "0.5 Mi", "512 Mi", "900 Mi", "1.0 Gi", "47 Gi"]);
  assert.deepEqual([[2400, 8000], [5, 1000], [1, 1000], [10, 1000], [0, 1000], [22, 32]].map(([a, b]) => as(`perCent(${a}, ${b})`)),
    ["30%", "less than 1%", "less than 1%", "1%", "0%", "69%"]);
  assert.deepEqual([as("perCent(undefined, 1000)"), as("perCent(5, 0)")], ["", ""], "what isn't measured has no number");

  // Catches: what is left out standing there as 0: no metrics, a node without a measurement, an environment without its
  // volumes, and no total at all.
  const noUse = {
    at: new Date(now).toISOString(), metrics: "absent", problems: ["this cluster has no metrics, so use isn't shown"],
    total: { capacity: use(16000, 64 * gib), unmeasured: 2 },
    nodes: [{ name: "node-1", ready: true, cordoned: false, pressure: [], cpuMilli: 8000, memoryBytes: 32 * gib },
      { name: "node-2", ready: true, cordoned: false, pressure: [], cpuMilli: 8000, memoryBytes: 32 * gib }],
    groups: [{ kind: "environments", items: [{ environment: "sam-test", owner: "sam", team: "blue" }, { environment: "no-team" }] },
      { kind: "builds", items: [] }, { kind: "other" }],
  };
  const nu = await clusterSeen({ cluster: noUse });
  assert.deepEqual(beneath(nu.box).filter(e => e.tag === "meter"), [], "no bar where there is no use");
  assert(nu.words().includes("16 cores and 64 Gi for pods") && nu.words().includes("2 nodes aren't measured."), nu.words());
  const one = await clusterSeen({ cluster: { ...noUse, total: { ...noUse.total, unmeasured: 1 }, nodes: [noUse.nodes[0]] } });
  assert(one.words().includes("1 node isn't measured."), one.words());
  // Only a page with bars says what they leave out.
  for (const [unmeasured, said] of [[1, "1 node isn't measured: the bars leave it out."], [2, "2 nodes aren't measured: the bars leave them out."]]) {
    const part = await clusterSeen({ cluster: { ...noUse, total: { ...noUse.total, used: use(4100, 47 * gib), usedOf: use(8000, 32 * gib), unmeasured } } });
    assert(part.words().includes(said), part.words());
  }
  assert.deepEqual(piece(nu.box)("rows").children.map(r => texts(r)), [["node-1", "Ready", "not measured"], ["node-2", "Ready", "not measured"]], "a node that isn't measured says so");
  openGroup(nu, "Environments");
  assert.deepEqual(piece(nu.box)("items").children.map(r => texts(r)),
    [["sam-test", "of \u2068sam\u2069, team blue, volumes unknown", "Pods", "CPU", "Memory"], ["no-team", "volumes unknown", "Pods", "CPU", "Memory"]], "volumes that can't be read aren't 0");
  assert.deepEqual(groupRows(nu.box).map(cellValues), [["", "", ""], ["", "", ""], ["", "", ""]], "and a group without use has empty cells");
  assert.deepEqual(groupNames(nu.box), ["Environments", "Builds and deploys", "Everything else"], "with nothing to sort by, the order of the answer stands");
  openGroup(nu, "Builds and deploys");
  assert(nu.words().includes("None now.") && nu.words().includes("Everything else"), "builds with none running, and Everything else without a number");
  const noTotal = { at: new Date(now).toISOString(), metrics: "failed", problems: ["the nodes can't be read", "the metrics of the cluster didn't answer"],
    groups: [{ kind: "other", pods: 2, used: use(100, gib) }] };
  const nt = await clusterSeen({ cluster: noTotal });
  assert(!nt.words().includes("Nodes") && !piece(nt.box)("rows") && !beneath(nt.box).some(e => e.tag === "meter"), nt.words());
  assert.deepEqual(texts(nt.box).filter(Boolean).slice(0, 2), ["the nodes can't be read", "the metrics of the cluster didn't answer"], "the problems stand above the rest");
  assert(nt.words().includes("Everything else"), "and the rest of the answer is drawn");

  // Catches: "Everything else" standing where the answer put it, and a group of a kind the page doesn't know breaking it.
  const odd = { ...whole, groups: [
    { kind: "storage", name: "Disks", pods: 3, used: use(100, 40 * gib), items: [{ environment: "nope" }] },
    { kind: "mystery", pods: 1, used: use(900, gib) },
    { kind: "environments", pods: 1, used: use(900, gib), items: [] },
    { kind: "builds", pods: 1, used: use(800, gib), items: [] },
    { kind: "other", pods: 1, used: use(900, gib) }],
  };
  const od = await clusterSeen({ cluster: odd });
  assert.deepEqual(groupNames(od.box), ["Disks", "mystery", "Environments", "Builds and deploys", "Everything else"],
    "a kind the page doesn't know says its name, else its kind; CPU breaks a tie in memory; an even tie keeps its order");
  assert.deepEqual(groupRows(od.box).map(cellValues), [["3", "0.1", "40 Gi"], ["1", "0.9", "1.0 Gi"], ["1", "0.9", "1.0 Gi"], ["1", "0.8", "1.0 Gi"], ["1", "0.9", "1.0 Gi"]]);
  assert(!beneath(od.box).some(e => e.tag === "button" && e.textContent === "Disks"), "and nothing is listed under a group the page doesn't know");
  assert(od.words().includes("4.1 of 16 cores") && od.words().includes("node-1"), "an unknown kind breaks nothing else");

  // Catches: markup in a name of the cluster becoming markup, and "javascript:" from the values of the chart becoming a link.
  const forged = { ...whole, groups: [
    { kind: "group", name: "<img src=x onerror=alert(1)>", pods: 1, used: use(10, gib) },
    { kind: "environments", pods: 1, used: use(10, gib), items: [{ environment: "<img src=x onerror=alert(1)>", owner: "<b>x</b>", team: "<i>y</i>", pods: 1, used: use(10, gib) }] },
    { kind: "other", pods: 1, used: use(10, gib) }] };
  const fg = await clusterSeen({ cluster: forged });
  openGroup(fg, "<img src=x onerror=alert(1)>"); // a group that is itself called that
  openGroup(fg, "Environments");
  assert(!beneath(fg.box).some(e => ["img", "b", "i"].includes(e.tag)), "markup in a name stays text");
  assert(fg.words().includes("<img src=x onerror=alert(1)>") && fg.words().includes("of \u2068<b>x</b>\u2069, team <i>y</i>"), fg.words());
  assert(!piece(fg.box)("items").children[0].children[0].children[0].href.includes("<"), "and the way to an environment is an address, not markup");
  const wrong = await clusterSeen({ cluster: { ...whole, dashboard: "javascript:alert(1)" } });
  assert(!beneath(wrong.box).some(e => e.tag === "a" && e.textContent === "Dashboard"), "an address that isn't a web page is no link");
  assert(!beneath(nu.box).some(e => e.tag === "a" && e.textContent === "Dashboard"), "and neither is an address that is left out");

  // Catches: 63 environments standing there at once.
  const many = { ...whole, groups: [{ kind: "environments", pods: 63, used: use(6300, 63 * gib),
    items: Array.from({ length: 63 }, (_, i) => ({ environment: `env-${i}`, pods: 1, used: use(100, gib) })) }, { kind: "other", pods: 1, used: use(1, gib) }] };
  const aLot = await clusterSeen({ cluster: many });
  openGroup(aLot, "Environments");
  let shown = piece(aLot.box)("items");
  assert.equal(shown.children.filter(e => (e.className || "").includes("row")).length, 20, "never more than 20 at once");
  assert(beneath(shown).some(e => e.tag === "button" && e.textContent === "Show all 63"), aLot.words());
  aLot.page.document.activeElement = beneath(shown).find(e => e.textContent === "Show all 63");
  openGroup(aLot, "Show all 63");
  // Catches: the focus falling to the page's start when what had it is gone.
  assert.equal(aLot.page.document.activeElement, aLot.box, "what had the focus is gone: the page's own part takes it");
  assert.equal(aLot.box.tookHow?.preventScroll, true, "and takes it without scrolling there");
  shown = piece(aLot.box)("items");
  assert.equal(shown.children.filter(e => (e.className || "").includes("row")).length, 63, "and all of them when somebody asks");
  assert(!beneath(shown).some(e => e.tag === "button" && e.textContent === "Show all 63"), "once, not again");

  // Catches: an open group closing, or who stands on the page losing it, at the next answer; and a bar drawn anew.
  let turn = 0;
  const moved = { cluster: () => ({ ...[whole, { ...whole, total: { ...whole.total, used: use(9100, 52 * gib) } }][turn++], at: new Date(now + turn * 60e3).toISOString() }) };
  const op = await clusterSeen(moved);
  openGroup(op, "Environments");
  const opened = beneath(op.box).find(e => e.tag === "button" && e.textContent === "Environments");
  assert.equal(opened["aria-expanded"], "true", "a real button says whether its group is open");
  const bars = beneath(op.box).filter(e => e.tag === "meter");
  op.page.document.activeElement = opened;
  tookFocus.length = 0;
  await op.next();
  assert.equal(op.asks(), 2, "again 10 seconds after each answer");
  assert.equal(beneath(op.box).find(e => e.tag === "button" && e.textContent === "Environments")["aria-expanded"], "true", "the group that was open is open still");
  assert(beneath(op.box).some(e => e.tag === "a" && e.textContent === "sam-test"), "and what stood under it stands there");
  assert.deepEqual(beneath(op.box).filter(e => e.tag === "meter"), bars, "the page draws the bars it has already");
  assert.equal(tookFocus.at(-1)?.textContent, "Environments", "and who stood on the page stands there again");
  // Catches: the page jumping to what has the focus, at every answer, under who reads further down.
  assert.equal(tookFocus.at(-1).tookHow?.preventScroll, true, "without scrolling there");
  assert(op.words().includes("9.1 of 16 cores") && op.words().includes("52 of 64 Gi"), op.words());
  let same = 0;
  const once = { cluster: () => ({ ...whole, at: new Date(now + same++ * 60e3).toISOString() }) };
  const sm = await clusterSeen(once);
  const drawn = sm.box.children;
  await sm.next();
  assert.equal(sm.asks(), 2);
  assert.equal(sm.box.children, drawn, "an answer that reads the same without its time draws nothing new");

  // Catches: the page going on asking after it was left, in a tab that is hidden, with a window open, or twice at once.
  const left = await clusterSeen({ cluster: whole });
  left.page.at = "log"; // the address has moved on, the old page stands until the next one is drawn
  await left.next();
  assert.equal(left.asks(), 1, "a page that was left is asked about no more");
  // Catches: the page that was come back to before the next one was drawn never reading again.
  left.page.at = "cluster";
  await left.panel();
  await left.next();
  assert.equal(left.asks(), 2, "come back to, it reads again");
  left.page.at = "log";
  await left.panel();
  await left.next();
  assert.deepEqual([left.asks(), left.waits.length], [2, 0], "with the next page drawn it is followed no more");
  // Catches: the same while an answer is under way, which is then not drawn.
  let arrive;
  const under = await clusterSeen({ cluster: () => new Promise(r => { arrive = () => r(whole); }) });
  under.page.at = "log";
  arrive();
  await new Promise(r => setTimeout(r, 0));
  assert.equal(under.words(), "Reading what uses the cluster.", "an answer for a page that was left is not drawn");
  under.page.at = "cluster";
  await under.next();
  assert.equal(under.asks(), 2, "and come back to, it asks again");
  // Catches: asking going on after the page is gone while the address stays: a session that ended, a right that was taken.
  const ended = await clusterSeen({ cluster: whole });
  ended.page.$("app").replaceChildren();
  await ended.next();
  assert.deepEqual([ended.asks(), ended.waits.length], [1, 0], "what stands in its place ends the asking");
  let refuse;
  const out = await clusterSeen({ cluster: () => new Promise((_, no) => { refuse = () => no(new Error("sign in")); }) });
  out.page.$("app").replaceChildren();
  refuse();
  await new Promise(r => setTimeout(r, 0));
  assert.equal(out.waits.length, 0, "also when the question itself ended the session");
  const gone = await clusterSeen({ cluster: whole });
  gone.page.state.me = {};
  await gone.panel();
  await gone.next();
  assert.match(gone.read(gone.page.$("app")), /Only for global admins/);
  assert.deepEqual([gone.asks(), gone.waits.length], [1, 0], "and so does a right that was taken away");
  const hid = await clusterSeen({ cluster: whole });
  hid.page.document.hidden = true;
  await hid.next();
  assert.equal(hid.asks(), 1, "a tab that is hidden asks nothing");
  hid.page.document.hidden = false;
  await hid.next();
  assert.equal(hid.asks(), 2, "and it asks again when it is shown");
  const win = await clusterSeen({ cluster: whole });
  win.page.$("dialog").open = true;
  await win.next();
  assert.equal(win.asks(), 1, "a window that is open asks nothing");
  let holdOn;
  const slow = { cluster: () => new Promise(r => { holdOn = () => r(whole); }) };
  const twice = await clusterSeen(slow);
  assert.equal(twice.words(), "Reading what uses the cluster.", "before the first answer the page says what it is doing");
  twice.page.at = "log";
  await twice.panel();
  twice.page.at = "cluster";
  await twice.panel();
  assert.equal(twice.asks(), 1, "never two questions at once");
  assert.equal(twice.waits.length, 1, "the page that stands waits for the question that is on its way");
  holdOn();
  await new Promise(r => setTimeout(r, 0));
  assert.equal(twice.asks(), 1, "and an answer that came for a page that was left asks nothing anew");
  await twice.next();
  assert.equal(twice.asks(), 2, "the page that stands asks in its own turn");

  // Catches: an error taking away what was read, and standing there without a time; and the first answer missing.
  let asked = 0;
  const failing = { cluster: () => ++asked === 1 ? whole : asked === 2 ? Promise.reject(new Error("the cluster says no")) : { ...whole, total: { ...whole.total, used: use(5000, 50 * gib) } } };
  const er = await clusterSeen(failing);
  await er.next();
  let said = er.words();
  assert.equal(beneath(er.box).filter(e => e.role === "alert").map(e => e.textContent).join(), "What uses the cluster can't be shown: the cluster says no", said);
  assert(said.includes("node-1") && said.includes("4.1 of 16 cores"), "what was read before stays under it: " + said);
  assert(said.includes(`Read at ${readAt(whole.at)}`), said);
  await er.next();
  assert(!er.words().includes("can't be shown"), "the next answer takes the error away");
  assert(er.words().includes("5.0 of 16 cores") && er.words().includes("50 of 64 Gi"), er.words());
  let holdNothing;
  const never = { cluster: () => new Promise(r => { holdNothing = () => r(Promise.reject(new Error("nothing answers"))); }) };
  const none = await clusterSeen(never);
  holdNothing();
  await new Promise(r => setTimeout(r, 0));
  assert.equal(texts(none.box).filter(Boolean).join(), "What uses the cluster can't be shown: nothing answers", "before the first answer there is nothing to keep");

  // Catches: the page of the cluster standing for who may not open it, and asking the API there.
  for (const [me, says] of [[{ adminOf: ["blue"] }, "Only for global admins"], [{ teams: ["blue"] }, "Only for global admins"], [{}, "Only for global admins"]]) {
    const sp = settingsPage({ cluster: whole }, me, "cluster");
    await sp.panel();
    assert.match(sp.read(sp.nodes.page), new RegExp(`${says}\\|Ask a global admin\\.\\|Back to environments`), JSON.stringify(me));
    assert(!sp.sent.includes("cluster"), `${JSON.stringify(me)} asks nothing of the cluster: ${sp.sent.join()}`);
  }
  const offPage = settingsPage({ cluster: whole }, { admin: true }, "cluster");
  offPage.page.state.cluster = false;
  await offPage.panel();
  assert(!offPage.sent.includes("cluster"), "a laptop asks nothing of the cluster");
  assert(!offPage.nodes.pages, "and has no pages of Admin at all");
}

const policyNow = { sleepAfter: "8h", deleteAfter: "7d", warning: "3d" };
const soon = { deletions: [{ name: "old-env", at: new Date(now + 36e5).toISOString(), anyway: false }, { name: "done-env", at: "2020-01-01T00:00:00Z", anyway: true }], unknown: 2 };

// Catches: a policy that is saved before the names were shown, without them, or with other values than they were asked
// for; a body without what was shown.
let sp = settingsPage({ policy: { ...policyNow }, "policy/deletions": soon });
let form = await sp.panel();
assert.deepEqual(["sleepAfter", "deleteAfter", "warning"].map(n => sp.field(form, n).value), ["8h", "7d", "3d"]);
sp.type(form, "deleteAfter", "1d");
await sp.save(form);
assert.deepEqual(sp.sent, ["policy", "policy/deletions?sleepAfter=8h&deleteAfter=1d&warning=3d"]);
assert.match(sp.read(form), /deleted within three days:\|old-env, on [^|]+\|done-env, any moment now, as with the present policy\|Of 2 environments it isn't known\./);
await sp.press(form, "Save this policy");
assert.equal(sp.sent[2], 'policy {"action":"set","sleepAfter":"8h","deleteAfter":"1d","warning":"3d","shown":{"sleepAfter":"8h","deleteAfter":"7d","warning":"3d"}}');
assert(sp.read(form).includes("Saved."));
// Catches: a question that stays after the values changed, so that its answer saves what no names were asked for.
await sp.save(form);
sp.type(form, "warning", "2d");
assert(!sp.read(form).includes("Save this policy"), sp.read(form));
// Catches: nothing said when nothing would be deleted.
sp = settingsPage({ policy: { ...policyNow }, "policy/deletions": { deletions: [] } });
form = await sp.panel();
await sp.save(form);
assert(sp.read(form).includes("no environment is deleted within three days") && !sp.read(form).includes("isn't known"), sp.read(form));
// Catches: a policy that is saved while what it would delete can't be had.
sp = settingsPage({ policy: { ...policyNow }, "policy/deletions": () => { throw new Error("the cluster is away"); } });
form = await sp.panel();
await sp.save(form);
assert(sp.read(form).includes("Not saved: what this would delete can't be worked out: the cluster is away") && !sp.read(form).includes("Save this policy"), sp.read(form));
assert(!sp.sent.some(s => s.includes('"action"')), sp.sent.join());
// Catches: a 409 that loses what was typed, doesn't say what holds now, or leaves every next save refused.
const held = { policy: { ...policyNow }, "policy/deletions": { deletions: [] }, "post policy": conflict };
sp = settingsPage(held);
form = await sp.panel();
sp.type(form, "sleepAfter", "2h");
await sp.save(form);
held.policy = { ...policyNow, sleepAfter: "4h" };
await sp.press(form, "Save this policy");
assert.equal(sp.field(form, "sleepAfter").value, "2h");
assert.match(sp.read(form), /Now: 4h.*changed meanwhile/);
held["post policy"] = {};
await sp.save(form);
assert(sp.read(form).includes("Now: 4h") && sp.read(form).includes("Save this policy"), sp.read(form)); // Catches: gone before the answer
await sp.press(form, "Save this policy");
assert(!sp.read(form).includes("Now: 4h"), sp.read(form));
assert(sp.sent.at(-1).endsWith('"shown":{"sleepAfter":"4h","deleteAfter":"7d","warning":"3d"}}'), sp.sent.join("\n"));
// Catches: a policy that can't be read shown as empty without a word, or one that can't be set anew.
sp = settingsPage({ policy: { unreadable: 'delete-after: "soon" is no period' }, "policy/deletions": { deletions: [] } });
form = await sp.panel();
assert(sp.read(form).includes('delete-after: "soon" is no period. Saving replaces it.'), sp.read(form));
sp.type(form, "sleepAfter", "8h");
await sp.save(form);
await sp.press(form, "Save this policy");
assert(sp.sent.at(-1).includes('"shown":{"unreadable":'), sp.sent.join("\n"));
// Catches: a save after a save that still says what was shown before it, so it is refused, or one that takes what
// somebody else saved in between as shown, and writes over it; and a warning that stays.
const repaired = { policy: { unreadable: "x" }, "policy/deletions": { deletions: [] }, "post policy": () => { repaired.policy = { ...policyNow, sleepAfter: "1h" }; return {}; } };
sp = settingsPage(repaired);
form = await sp.panel();
const hidden = e => !e || typeof e === "string" ? [] : [...(e.hidden ? [e.textContent] : []), ...(e.children || []).flatMap(hidden)];
assert(!hidden(form).some(t => t?.includes("can't be read")));
for (const [name, value] of Object.entries(policyNow)) sp.type(form, name, value);
await sp.save(form);
await sp.press(form, "Save this policy");
assert(hidden(form).some(t => t?.includes("can't be read")), sp.read(form));
await sp.save(form);
await sp.press(form, "Save this policy");
assert(sp.sent.at(-1).endsWith('"shown":{"sleepAfter":"8h","deleteAfter":"7d","warning":"3d"}}'), sp.sent.join("\n"));
// Catches: a second request for a double click on "Save" or "Save this policy". A disabled button takes no click.
const slow = [];
sp = settingsPage({ policy: { ...policyNow }, "policy/deletions": () => new Promise(r => slow.push(() => r({ deletions: [] }))), "post policy": () => new Promise(r => slow.push(() => r({}))) });
form = await sp.panel();
const click = (form, text) => {
  const find = e => e?.tag === "button" && e.textContent === text ? e : (e?.children || []).map(find).find(Boolean);
  const b = find(form); // one that is gone takes no click either
  return b && !b.disabled && (b.onclick ? b.onclick() : sp.save(form));
};
const asks = what => sp.sent.filter(s => s.startsWith(what)).length;
let first_ = click(form, "Save"), second_ = click(form, "Save");
slow.splice(0).forEach(go => go());
await Promise.all([first_, second_]);
assert.equal(asks("policy/deletions"), 1);
first_ = click(form, "Save this policy");
second_ = click(form, "Save this policy");
slow.splice(0).forEach(go => go());
await Promise.all([first_, second_]);
assert.equal(asks("policy {"), 1);
// Catches: a wrong period told as if the names couldn't be found, which sends the admin after the cluster.
sp = settingsPage({ policy: { ...policyNow }, "policy/deletions": () => { throw Object.assign(new Error('"x" is not a period'), { status: 400 }); } });
form = await sp.panel();
await sp.save(form);
assert(sp.read(form).includes('"x" is not a period') && !sp.read(form).includes("worked out"), sp.read(form));
// Catches: "Now:" beside fields that are as they were shown, after a 409 about something else.
sp = settingsPage({ policy: { ...policyNow }, "policy/deletions": { deletions: [] }, "post policy": () => { throw Object.assign(new Error("changed meanwhile"), { status: 409 }); } });
form = await sp.panel();
await sp.save(form);
await sp.press(form, "Save this policy");
assert(sp.read(form).includes("changed meanwhile") && !sp.read(form).includes("Now:"), sp.read(form));
// Catches: the next dialog of limits or times filled with what was there before the save.
const saved = { people: [], "people/decided": [], teams: [{ name: "blue", limits: { environments: 3 } }], "post teams/blue": () => { saved.teams = [{ name: "blue", limits: { environments: 5 } }]; return {}; } };
sp = settingsPage(saved);
await sp.page.requests();
sp.page.limitsDialog("blue");
await sp.save(sp.nodes.dialog);
sp.page.limitsDialog("blue");
assert.equal(sp.field(sp.nodes.dialog, "environments").value, "5");
// Catches: a second admin of a team who overwrites the first, a 409 that doesn't show what holds now beside what was
// typed, a choice sent as one text, markup read as markup, and a catalog that stays as it was after a save.
const picked = { people: [], "people/decided": [], teams: [{ name: "blue", repositories: ["<b>x</b>"], standardRepositories: ["example"] }], catalog: [], "catalog/organisations": [], "post teams/blue": conflict };
sp = settingsPage(picked);
await sp.page.requests();
const reread = [];
sp.page.readAgain = () => reread.push(true);
sp.page.repositoriesDialog("blue");
assert.deepEqual([sp.field(sp.nodes.dialog, "repositories").value, sp.field(sp.nodes.dialog, "repositories").placeholder], ["<b>x</b>", "example, the default"]);
sp.type(sp.nodes.dialog, "repositories", "  other, example/shop  ");
picked.teams = [{ name: "blue", repositories: ["third"] }];
await sp.save(sp.nodes.dialog);
assert.equal(sp.sent.find(t => t.includes('"catalog"')), 'teams/blue {"action":"catalog","repositories":["other","example/shop"],"shown":["<b>x</b>"]}');
assert(sp.read(sp.nodes.dialog).includes("Now: third") && sp.field(sp.nodes.dialog, "repositories").value.includes("other, example/shop"), sp.read(sp.nodes.dialog));
assert.equal(reread.length, 0);
picked["post teams/blue"] = {};
await sp.save(sp.nodes.dialog);
assert(sp.sent.filter(t => t.includes('"catalog"')).at(-1).endsWith('"shown":["third"]}'), sp.sent.join("\n"));
assert.equal(reread.length, 1);
// Catches: the dialog of the choice that says again what the text of the server says, and one that promises a default
// the values name none of.
const choiceFault = { people: [], "people/decided": [], teams: [{ name: "blue", repositoriesProblem: "its choice of repositories can't be read, so it gets nothing from any organisation; choose them anew" }], catalog: [], "catalog/organisations": [] };
sp = settingsPage(choiceFault);
await sp.page.requests();
sp.page.repositoriesDialog("blue");
const faultText = sp.read(sp.nodes.dialog);
assert(faultText.includes("Its choice of repositories can't be read, so it gets nothing from any organisation; choose them anew."), faultText);
assert(!faultText.includes("Nothing from any organisation"), faultText);
assert.equal(sp.field(sp.nodes.dialog, "repositories").placeholder, "none: the values name no organisation, or can't be read");
const owning = own => ({ name: "a", may: ["times"], times: { own, policy: { sleepAfter: "8h", deleteAfter: "7d" } } });
const kept_ = { environments: [owning({ sleepAfter: "4h" })], "post environments/a": () => { kept_.environments = [owning({ sleepAfter: "2h" })]; return {}; } };
sp = settingsPage(kept_);
sp.page.state.envs = kept_.environments;
sp.page.refresh = async () => { sp.page.state.envs = await sp.page.api("environments"); };
await timesForm(sp);
sp.type(sp.nodes.dialog, "sleepAfter", "2h");
await sp.save(sp.nodes.dialog);
await timesForm(sp);
assert.equal(sp.field(sp.nodes.dialog, "sleepAfter").value, "2h");
// Catches: a question about values that were typed over while its names were asked for.
let answer;
sp = settingsPage({ policy: { ...policyNow }, "policy/deletions": () => new Promise(r => { answer = r; }) });
form = await sp.panel();
const asking = sp.save(form);
sp.type(form, "sleepAfter", "2h");
answer({ deletions: [] });
await asking;
assert(!sp.read(form).includes("Save this policy"), sp.read(form));
// Catches: a form of empty fields for a policy that couldn't be asked, and a present policy that can't be read after a
// 409 shown as no policy.
sp = settingsPage({ policy: () => { throw new Error("no answer"); } });
form = await sp.panel();
assert(sp.read(form).includes("The policy can't be shown: no answer") && !sp.field(form, "warning"), sp.read(form));
const gone = { policy: { ...policyNow }, "policy/deletions": { deletions: [] }, "post policy": conflict };
sp = settingsPage(gone);
form = await sp.panel();
await sp.save(form);
gone.policy = { unreadable: "x" };
await sp.press(form, "Save this policy");
assert(sp.read(form).includes("Now: can't be read"), sp.read(form));

// Catches: a time of the values that doesn't say who decides it, a button that offers to save one, a save that goes out
// with another value for it, a warning that a saved policy would repair wrong values, and marks of before a 409.
const none = { deletions: [] };
const marks = (sp, form) => sp.read(form).split("|").filter(t => t === "managed in git").length;
sp = settingsPage({ policy: { ...policyNow, managed: ["deleteAfter"] }, "policy/deletions": none, "post policy": {} });
form = await sp.panel();
assert(marks(sp, form) === 1 && sp.read(form).includes("|Save") && !sp.read(form).includes("Show what"), sp.read(form));
sp.type(form, "deleteAfter", "1d");
sp.type(form, "sleepAfter", "2h"); // another field changed too: still no save
await sp.save(form);
assert.equal(sp.sent.at(-1), "policy/deletions?sleepAfter=2h&deleteAfter=1d&warning=3d");
assert(!sp.read(form).includes("Save this policy") && sp.read(form).includes("Managed in git: change policy.deleteAfter in the values of the chart. An upgrade makes it hold."), sp.read(form));
sp.type(form, "deleteAfter", "168h"); // the same time, written otherwise
await sp.save(form);
await sp.press(form, "Save this policy");
assert(sp.sent.at(-1).endsWith('"deleteAfter":"168h","warning":"3d","shown":{"sleepAfter":"8h","deleteAfter":"7d","warning":"3d","managed":["deleteAfter"]}}'), sp.sent.join("\n"));
await sp.save(form);
await sp.press(form, "Save this policy");
assert(sp.sent.at(-1).endsWith('"managed":["deleteAfter"]}}'), sp.sent.join("\n")); // Catches: the second save refused
// All three: the button says what it does, and nothing is offered, also when nothing differs.
sp = settingsPage({ policy: { ...policyNow, managed: ["sleepAfter", "deleteAfter", "warning"] }, "policy/deletions": none });
form = await sp.panel();
assert(marks(sp, form) === 3 && sp.read(form).includes("Show what this would delete") && !sp.read(form).split("|").includes("Save"), sp.read(form));
await sp.save(form);
assert(!sp.read(form).includes("Save this policy") && sp.read(form).includes("change policy.sleepAfter, policy.deleteAfter, policy.warning in the values"), sp.read(form));
sp.type(form, "deleteAfter", "1d");
await sp.save(form);
assert(sp.read(form).includes("change policy.deleteAfter in the values") && !sp.sent.some(s => s.includes('"action"')), sp.read(form));
// None: as before.
sp = settingsPage({ policy: { ...policyNow }, "policy/deletions": none });
form = await sp.panel();
assert(marks(sp, form) === 0 && sp.read(form).split("|").includes("Save") && !sp.read(form).includes("git"), sp.read(form));
await sp.save(form);
assert(sp.read(form).includes("Save this policy") && !sp.read(form).includes("Managed in git"), sp.read(form));
// Wrong values: named, and no save. A wrong stored one beside a good one of the values can be replaced.
sp = settingsPage({ policy: { warning: "1d", unreadable: "policy.deleteAfter in the values of the chart: x", managed: ["deleteAfter", "warning"] }, "policy/deletions": none });
form = await sp.panel();
assert(sp.read(form).includes("policy.deleteAfter in the values of the chart: x.") && !sp.read(form).includes("Saving replaces") && sp.read(form).includes("Show what this would delete"), sp.read(form));
for (const [name, value] of Object.entries(policyNow)) sp.type(form, name, value);
await sp.save(form);
assert(!sp.read(form).includes("Save this policy"), sp.read(form));
sp = settingsPage({ policy: { deleteAfter: "7d", unreadable: "sleep-after: x", managed: ["deleteAfter"] }, "policy/deletions": none });
form = await sp.panel();
assert(sp.read(form).includes("sleep-after: x. Saving replaces it."), sp.read(form));
for (const [name, value] of Object.entries(policyNow)) sp.type(form, name, value);
await sp.save(form);
assert(sp.read(form).includes("Save this policy"), sp.read(form));
// Git takes a time over between the question and its answer.
const taken = { policy: { ...policyNow }, "policy/deletions": none, "post policy": () => { taken.policy = { ...policyNow, deleteAfter: "30d", managed: ["deleteAfter"] }; return conflict(); } };
sp = settingsPage(taken);
form = await sp.panel();
await sp.save(form);
await sp.press(form, "Save this policy");
assert(marks(sp, form) === 1 && sp.read(form).includes("Now: 30d"), sp.read(form));
await sp.save(form);
assert(!sp.read(form).includes("Save this policy") && sp.read(form).includes("change policy.deleteAfter"), sp.read(form));

// Catches: limits sent as text, an empty field sent as 0 or "", what isn't a number dropped, a body without what the
// dialog was filled with, and limits of before the dialog was opened.
const teamNow = { name: "blue", members: [{ key: "me", name: "me", role: "admin" }], limits: { environments: 3, sleepAfter: "8h" } };
sp = settingsPage({ teams: [teamNow] });
sp.page.state.teams = [teamNow];
sp.page.requests = async () => {};
sp.page.limitsDialog("blue");
let dlg = sp.nodes.dialog;
assert.deepEqual(["environments", "memoryGi", "sleepAfter", "deleteAfter"].map(n => sp.field(dlg, n).value), ["3", "", "8h", ""]);
assert(sp.read(dlg).includes("is no limit where there is none. none is no limit, whatever the standard. The two times go together"), sp.read(dlg));
assert(sp.read(dlg).includes("Periods are typed as 8h or 3d.") && !sp.read(dlg).includes("or never"), sp.read(dlg)); // Catches: never offered where it is refused
sp.type(dlg, "environments", "0");
sp.type(dlg, "sleepAfter", "");
sp.type(dlg, "memoryGi", "16");
await sp.save(dlg);
assert.deepEqual(sp.sent, ['teams/blue {"action":"limit","environments":0,"memoryGi":16,"shown":{"environments":3,"sleepAfter":"8h"}}']);
assert.equal(dlg.shut, 1);
sp.page.limitsDialog("blue");
sp.type(dlg, "environments", "many");
await sp.save(dlg);
assert(sp.sent.at(-1).includes('"environments":"many"'), sp.sent.at(-1));
// Catches: a refused value or a 409 that closes the dialog, loses what was typed or doesn't say what holds now.
const refusing = { teams: [{ name: "blue", limits: { environments: 7 } }], "post teams/blue": () => { throw Object.assign(new Error('"x" is not a period'), { status: 400 }); } };
sp = settingsPage(refusing);
sp.page.state.teams = [teamNow];
sp.page.limitsDialog("blue");
dlg = sp.nodes.dialog;
sp.type(dlg, "deleteAfter", "x");
await sp.save(dlg);
assert.deepEqual([dlg.shut, sp.field(dlg, "deleteAfter").value, sp.sent.length], [0, "x", 1]);
assert(sp.read(dlg).includes('"x" is not a period') && !sp.read(dlg).includes("Now:"), sp.read(dlg));
refusing["post teams/blue"] = conflict;
await sp.save(dlg);
assert.deepEqual([dlg.shut, sp.field(dlg, "deleteAfter").value], [0, "x"]);
assert.match(sp.read(dlg), /Now: 7\|.*Now: no limit.*changed meanwhile/);
assert.equal(sp.read(dlg).match(/Now:/g).length, 2, sp.read(dlg)); // Catches: "Now:" beside what is as it was shown
await sp.save(dlg);
assert(sp.sent.at(-2).includes('"shown":{"environments":7}'), sp.sent.join("\n"));
// Catches: limits that can't be read shown as none without a word, and a dialog for a team that isn't there any more.
sp = settingsPage();
sp.page.state.teams = [{ name: "blue", limits: { unreadable: true } }];
sp.page.limitsDialog("blue");
assert(sp.read(sp.nodes.dialog).includes("The limits can't be read. Saving replaces all of them."), sp.read(sp.nodes.dialog));
// Catches: a "none" beside limits that can't be read that the dialog hides, so that saving anew takes it away.
sp.page.state.teams = [{ name: "blue", limits: { unreadable: true, noLimit: ["memoryGi"] } }];
sp.page.requests = async () => {};
sp.page.limitsDialog("blue");
assert.equal(sp.field(sp.nodes.dialog, "memoryGi").value, "none");
await sp.save(sp.nodes.dialog);
assert.deepEqual(JSON.parse(sp.sent.at(-1).slice("teams/blue ".length)), { action: "limit", noLimit: ["memoryGi"], shown: { unreadable: true, noLimit: ["memoryGi"] } });
sp.page.limitsDialog("red");
assert(sp.read(sp.nodes.error || sp.page.$("error")).includes("there is no team red"));
// Catches: an inherited limit in a field, which a save would make the team's own; "none" that isn't sent or shown; a hint
// that doesn't say what an empty field means; and a delete after of "none" sent without its sleep after.
const limitNames = ["environments", "memoryGi", "sleepAfter", "deleteAfter"];
const shownAs = () => limitNames.map(n => sp.field(dlg, n).value), hinted = () => limitNames.map(n => sp.field(dlg, n).placeholder);
const inherited = { name: "blue", limits: { environments: 0, sleepAfter: "12h", deleteAfter: "14d", fromValues: ["environments", "sleepAfter", "deleteAfter"], noLimit: ["memoryGi"] }, standard: { environments: 0, memoryGi: 8, sleepAfter: "12h", deleteAfter: "14d" } };
sp = settingsPage();
sp.page.state.teams = [inherited];
sp.page.requests = async () => {};
sp.page.limitsDialog("blue");
dlg = sp.nodes.dialog;
assert.deepEqual(shownAs(), ["", "none", "", ""]);
assert.deepEqual(hinted(), ["0, the standard", "8, the standard", "12h, the standard", "14d, the standard"]);
await sp.save(dlg);
assert.deepEqual(JSON.parse(sp.sent[0].slice("teams/blue ".length)), { action: "limit", noLimit: ["memoryGi"], shown: inherited.limits });
sp.page.limitsDialog("blue");
sp.type(dlg, "sleepAfter", "1h");
assert.deepEqual(hinted().slice(2), ["12h, the standard", "no limit"]);
sp.type(dlg, "sleepAfter", "None");
sp.type(dlg, "deleteAfter", "none");
sp.type(dlg, "environments", "none");
sp.type(dlg, "memoryGi", "");
await sp.save(dlg);
assert.deepEqual(JSON.parse(sp.sent.at(-1).slice("teams/blue ".length)), { action: "limit", noLimit: ["environments", "sleepAfter"], shown: inherited.limits });
sp.page.limitsDialog("blue");
sp.type(dlg, "deleteAfter", "none");
const sentBefore = sp.sent.length;
await sp.save(dlg);
assert(sp.sent.length === sentBefore && sp.read(dlg).includes("Delete after goes with sleep after"), sp.read(dlg));
sp.type(dlg, "sleepAfter", "2h");
await sp.save(dlg);
assert.deepEqual(JSON.parse(sp.sent.at(-1).slice("teams/blue ".length)), { action: "limit", sleepAfter: "2h", noLimit: ["memoryGi"], shown: inherited.limits });
// Without a standard an empty field is no limit.
sp.page.state.teams = [{ name: "blue" }];
sp.page.limitsDialog("blue");
assert.deepEqual(hinted(), ["no limit", "no limit", "no limit", "no limit"]);
// Catches: a fault in the values told as one that a global admin repairs here, and own limits that it hides.
const why = "teamLimits.memoryGi in the values of the chart: too little; correct it there and upgrade";
sp.page.state.teams = [{ name: "blue", limits: { environments: 2, unreadable: true, why }, standard: { sleepAfter: "8h" } }];
sp.page.limitsDialog("blue");
assert.deepEqual(shownAs(), ["2", "", "", ""]);
assert.deepEqual(hinted(), ["the standard, if any", "the standard, if any", "8h, the standard", "the standard, if any"]);
assert(sp.read(dlg).includes(`Nothing new: ${why}.`) && !sp.read(dlg).includes("Saving replaces"), sp.read(dlg));

// Catches: a times dialog that sends what was left empty, or not the own times that it showed; one without what the team
// allows, that saving counts as use, or when it would sleep and be deleted at the earliest.
const timed = own => ({ name: "a", team: "blue", may: ["times"], times: { own, policy: { sleepAfter: "8h", deleteAfter: "7d" } } });
const times = { teams: [{ name: "blue", limits: { sleepAfter: "12h", deleteAfter: "14d" } }] };
sp = settingsPage(times, { adminOf: ["blue"] });
sp.page.state.envs = [timed({ sleepAfter: "4h" })];
await timesForm(sp);
dlg = sp.nodes.dialog;
assert.deepEqual(["sleepAfter", "deleteAfter"].map(n => sp.field(dlg, n).value), ["4h", ""]);
const at = hours => vm.runInContext("later", sp.page)(new Date(now + hours * 36e5).toISOString(), 0);
let said = sp.read(dlg);
assert(said.includes("sleep after 8h, delete after 7d") && said.includes("allows at most: sleep after 12h and delete after 14d.") && said.includes("Saving counts as use"), said);
assert(said.includes(`it sleeps ${at(4)} at the earliest, and is deleted ${at(4 + 7 * 24)} at the earliest.`), said);
sp.type(dlg, "sleepAfter", "");
sp.type(dlg, "deleteAfter", "1d");
assert(sp.read(dlg).includes(`it sleeps ${at(8)} at the earliest, and is deleted ${at(32)} at the earliest.`), sp.read(dlg));
await sp.save(dlg);
assert.equal(sp.sent.at(-1), 'environments/a {"action":"times","deleteAfter":"1d","shown":{"sleepAfter":"4h"}}');
// Catches: a second save that isn't told what holds now, or keeps being refused.
times["post environments/a"] = conflict;
times.environments = [timed({ sleepAfter: "6h" })];
await timesForm(sp);
sp.type(dlg, "sleepAfter", "2h");
await sp.save(dlg);
assert.equal(sp.field(dlg, "sleepAfter").value, "2h");
assert.match(sp.read(dlg), /Now: 6h\|.*changed meanwhile/);
assert(!sp.read(dlg).includes("Now: as the policy says"), sp.read(dlg)); // that field is as it was shown
await sp.save(dlg);
assert(sp.sent.at(-2).includes('"shown":{"sleepAfter":"6h"}'), sp.sent.join("\n"));
// Catches: an environment that went, or whose times aren't theirs any more, answered with empty present values.
times.environments = [];
await timesForm(sp);
sp.type(dlg, "sleepAfter", "2h");
await sp.save(dlg);
assert(sp.read(dlg).includes("The present values can't be read: the times of a aren't yours to set any more"), sp.read(dlg));
// Catches: a team without limits, or with limits that can't be had, told as another of the two; a global admin not told
// that they may go above, and nothing said of an environment that is persistent.
for (const [teams, me, said] of [
  [[{ name: "blue", limits: {} }], {}, "Team blue has no limit on time."],
  [[{ name: "blue", limits: { unreadable: true } }], {}, "The limits of team blue can't be read."],
  [[{ name: "blue", limits: { unreadable: true, why: "it is wrong in the values" } }], {}, "Nothing new in team blue: it is wrong in the values."],
  [() => { throw new Error("away"); }, {}, "What team blue allows can't be read: away"],
  [[{ name: "blue", limits: { deleteAfter: "1d" } }], { admin: true }, "at most: delete after 1d. A global admin may go above that."],
]) {
  sp = settingsPage({ teams }, me);
  sp.page.state.envs = [{ ...timed({}), persistent: true }];
  await timesForm(sp);
  assert(sp.read(sp.nodes.dialog).includes(said) && sp.read(sp.nodes.dialog).includes("It is persistent, so these count once it isn't."), sp.read(sp.nodes.dialog));
  // Catches: a time at which a persistent one would sleep and be deleted.
  assert(!sp.read(sp.nodes.dialog).includes("at the earliest"), sp.read(sp.nodes.dialog));
}
sp = settingsPage({ teams: [] });
sp.page.state.envs = [timed({})];
await timesForm(sp);
// Catches: an earliest time worked out of what is no period, or of "never".
sp.type(sp.nodes.dialog, "sleepAfter", "soon");
assert(!sp.read(sp.nodes.dialog).includes("at the earliest"), sp.read(sp.nodes.dialog));
sp.type(sp.nodes.dialog, "sleepAfter", "never");
assert(sp.read(sp.nodes.dialog).includes("It never sleeps by itself, so it is never deleted by itself."));
sp.type(sp.nodes.dialog, "sleepAfter", "1h30m");
sp.type(sp.nodes.dialog, "deleteAfter", "never");
assert(sp.read(sp.nodes.dialog).includes("at the earliest, and is never deleted by itself."), sp.read(sp.nodes.dialog));

// Catches: an admin page that stands for who is no global admin, and the policy they would ask for; a page that stays
// for who is a global admin no more; a frame drawn again over what somebody typed; and the panel of an environment page
// left open over an admin page.
for (const [me, part, says] of [
  [{ adminOf: ["blue"] }, "settings", "Only for global admins"], [{ teams: ["blue"] }, "settings", "Only for global admins"],
  [{ adminOf: ["blue"] }, "infra", "Only for global admins"], [{ teams: ["blue"] }, "people", "Only for admins"],
  [{ teams: ["blue"] }, "teams", "Only for admins"], [{ teams: ["blue"] }, "log", "Only for admins"],
]) {
  sp = settingsPage({ teams: [], people: [], "people/decided": [] }, me, part);
  await sp.page.requests();
  assert.match(sp.read(await sp.panel()), new RegExp(`${says}\\|Ask a global admin\\.\\|Back to environments`), `${JSON.stringify(me)} ${part}`);
  assert(!sp.sent.some(s => s.startsWith("policy")), sp.sent.join());
}
const rights = { teams: [teamNow], people: [], "people/decided": [], policy: { ...policyNow } };
sp = settingsPage(rights);
await sp.page.requests();
form = await sp.panel();
// Catches: no way to the admin pages from the name, or one for who may not have them.
const person = sp.nodes.who.children[0].children[0]; // #who is drawn by the list of who waits
person.onclick();
assert.deepEqual(sp.nodes.who.children[0].children[1].children.map(e => e.textContent), ["Admin", "Connect", "Sign out"], "the menu under the name");
assert.equal(sp.nodes.who.children[0].children[1].children[0].href, "#/admin");
assert.equal(person["aria-expanded"], "true");
assert.deepEqual(sp.nodes.pages.children.map(e => e.textContent), ["People", "Teams", "Environments", "Shared infra", "Cluster", "Settings", "Log"], "every page of a global admin, in their order");
assert.deepEqual([sp.nodes.here.children.map(e => e.textContent), sp.nodes.nshead.children.length, sp.nodes.actions.children.length, "stamp" in sp.nodes.nshead.dataset],
  [["Admin", "Back to environments"], 0, 0, false], "the head says where you are, and nothing of an environment");
assert.equal(form.children[0].textContent, "Settings", "the page says which of them it is");
assert.equal(form.children[0].tag, "h1");
assert.equal(sp.page.document.title, "Settings - Admin - Ploceus");
assert.equal(sp.nodes.pages.children.find(e => e["aria-current"] === "page").textContent, "Settings", "the menu says which one is open");
let drawn = 0;
const frame = sp.nodes.app.replaceChildren; // counting, but still drawing: the page checks what stands there
sp.nodes.app.replaceChildren = (...all) => { drawn++; frame(...all); };
sp.type(form, "sleepAfter", "3h");
sp.page.limitsDialog("blue");
dlg = sp.nodes.dialog;
sp.type(dlg, "memoryGi", "8");
rights.people = [{ ...waiter, name: "new" }];
rights.teams = [{ ...teamNow, limits: {} }];
await sp.page.requests();
sp.page.adminPage(); // what a poll draws again
assert.deepEqual([drawn, sp.field(form, "sleepAfter").value, sp.field(dlg, "memoryGi").value], [0, "3h", "8"]);
// Catches: the right going, and the page and the menu of the pages going with it.
rights.people = () => { throw Object.assign(new Error("no"), { status: 403 }); };
sp.page.state.me = { admin: true, adminOf: [] };
await sp.page.requests();
sp.page.adminPage();
assert.equal(drawn, 1, "drawn once more, for the right");
assert(/Only for global admins/.test(sp.read(sp.nodes.app)) && !sp.read(sp.nodes.app).includes("Shared infra"), sp.read(sp.nodes.app));
// Catches: an address of an admin page that isn't one.
sp = settingsPage(rights, { admin: true }, "nonsense");
assert.match(sp.read(await sp.panel()), /This page doesn't exist/);
assert.doesNotMatch(sp.read(sp.nodes.app), /Ask a global admin/, "a page that is no page of Admin says nothing about who to ask");
// Catches: a panel of an environment page that stays open over an admin page, and an environment that is drawn anew there.
sp = settingsPage(rights);
sp.page.$("drawer").dataset.panel = "infra";
sp.page.$("here").replaceChildren("as it was");
sp.page.$("nshead").dataset.stamp = "as it was";
sp.page.$("nshead").replaceChildren("the environment");
sp.page.adminPage();
assert.deepEqual([sp.nodes.drawer.dataset.panel, sp.nodes.nshead.children.length, "stamp" in sp.nodes.nshead.dataset], [undefined, 0, false]);
assert.deepEqual(sp.nodes.here.children.map(e => e.textContent), ["Admin", "Back to environments"], "and the head is drawn anew");
// Catches: the way to Admin that who leads a team hasn't got, or has although they are nothing at all; and the pages
// that aren't theirs, of which they see none.
sp = settingsPage({ teams: [teamNow], people: [], "people/decided": [] }, { adminOf: ["blue"] });
await sp.page.requests();
assert.match(sp.read(await sp.panel()), /Only for global admins/, "the settings of the server are for global admins only");
assert.deepEqual(sp.nodes.pages.children.map(e => e.textContent), ["People", "Teams", "Environments", "Log"], "the pages of an admin of a team");
assert.deepEqual(underTheName(sp), ["Admin", "Connect", "Sign out"], "Admin for who leads a team");
sp.page.state.me = {};
await sp.page.requests(); // the right goes while the page stands
assert.deepEqual(underTheName(sp), ["Connect", "Sign out"], "no Admin for who is none at all");
await sp.panel(); // what the next poll draws
assert.deepEqual([sp.nodes.pages, sp.read(sp.nodes.app).includes("Teams")], [null, false], "and no page of Admin");
// Catches: #/admin alone that goes to no page, or to one that who looks may not see.
sp = settingsPage(rights, { admin: true }, "");
assert.match(sp.read(await sp.panel()), /People\|Reading the list\.\.\./, "the first page that fits a global admin");
assert(sp.sent.includes("address #/admin/people"), sp.sent.join());
sp = settingsPage({ teams: [teamNow], people: [], "people/decided": [] }, { adminOf: ["blue"] }, "");
await sp.page.requests();
assert.match(sp.read(await sp.panel()), /People\|You decide who asks for team blue.*\|Waiting\|Nobody is waiting\./);
assert(!/Everybody else/.test(sp.read(await sp.panel())), "no Everybody else for who decides for their teams only");
assert(sp.sent.includes("address #/admin/people"), sp.sent.join());
// Catches: the settings of the server on a laptop, which never had them, and a page that is no admin page at all.
for (const [cluster, me, part, says, menu] of [[false, { admin: true }, "settings", /Only for global admins/, false], [false, { admin: true }, "nonsense", /This page doesn't exist/, false],
  [false, { adminOf: ["blue"] }, "settings", /Only for global admins/, false], [true, { adminOf: ["blue"] }, "", /Reading the list\.\.\./, true],
  [true, { admin: true }, "nonsense", /This page doesn't exist/, true]]) {
  sp = settingsPage(rights, me, part);
  sp.page.state.cluster = cluster;
  assert.match(sp.read(await sp.panel()), says, part);
  assert.equal(sp.nodes.pages !== null, menu, "the menu of the pages that are theirs to see");
  assert(!sp.sent.some(s => s.startsWith("policy") || s.startsWith("shared")), sp.sent.join());
}

// Catches: no button for the limits of a team, or one for who may not set them; and a team admin without the one that
// opens their choice of repositories.
for (const [admin, offered] of [[true, true], [false, false]]) {
  const teamsPanel = waitingFor({ admin, adminOf: ["blue"] }, { teams: leading(), "people/decided": [{ ...me_, admin }] });
  await teamsPanel.page.requests();
  const labels = e => [e?.["aria-label"], ...(e?.children || []).flatMap(labels)];
  const shown = vm.runInContext("teamsPage()", teamsPanel.page).flatMap(labels);
  assert.deepEqual([shown.includes("Repositories of blue"), shown.includes("Limits of blue")], [true, offered]);
}

}
// Catches: a name that is read as HTML, or that turns around the number or the buttons beside it, in any list of people.
const odd = ["<b>x</b>", "\u202Eeve", "\u202E\u2066eve", "eve\u2069\u202E"], nodesOf = e => [e, ...e.children?.filter(Boolean).flatMap(nodesOf) || []];
const isolated = (shown, name) => shown.flatMap(nodesOf).filter(e => e.dir === "auto" && texts(e).join("|") === name).length;
assert.match(read("../internal/ui/static/style.css"), /\.item b\{unicode-bidi:isolate\}/);
for (const name of odd) {
  const person = { ...asker, name };
  wp = waitingFor({ admin: true }, { people: [person], "people/decided": [{ ...person, state: "approved", profile: "" }], teams: [{ name: "blue", members: [{ key: person.key, name, role: "admin" }] }] });
  await wp.page.requests();
  assert.equal(isolated(wp.panel(), name), 2, "who waits and everybody else");
  assert(wp.said().includes(`${name}|Account number 666, team blue`), wp.said());
  // Catches: a notice in the menu that lets the name turn the line around.
  assert.deepEqual(Array.from(vm.runInContext("notices()", wp.page), n => n.text),
    [`\u2068${name.replace(/[\u2066-\u2069]/g, "")}\u2069 asks to be let in for team blue`], "what the menu says");
  wp.page.state.envs = [{ name: "old", team: "blue", cantExpire: "it has no record" }, { name: "fine", team: "blue" }, { name: "other", team: "red", cantExpire: "it has no record" }];
  const teams = vm.runInContext("teamsPage()", wp.page);
  assert.equal(isolated(teams, `\u2068${name.replace(/[\u2066-\u2069]/g, "")}\u2069, number 666`), 1, "a member of a team");
  assert(teams.flatMap(texts).includes(`\u2068${name.replace(/[\u2066\u2069]/g, "")}\u2069, number 666`), "in a choice");
  // Catches: a question that shows the name without its number, or lets it turn that around.
  let shown;
  wp.page.dialog = (title, submit, onsubmit, ...content) => { shown = { title, content }; };
  const clean = `\u2068${name.replace(/[\u2066-\u2069]/g, "")}\u2069, number 666`;
  wp.page.decisionDialog("Block", person);
  assert.equal(shown.title, `Block ${clean}?`);
  assert.equal(shown.content.flat().flatMap(nodesOf).find(e => e.textContent === name && !e.dir)?.tag, "bdi", "the name to type");
  wp.page.dropDialog("blue", { key: person.key, name });
  assert.equal(shown.title, `Remove ${clean}, from blue?`);
  sharedWith = [{ key: "s", name }];
  await share();
  assert.equal(isolated([shareNode], name), 1, "who it is shared with");
}

// Catches: no page of the log for one kind of admin, a page that stays for who is none any more, or a poll that asks
// for the log or draws over what is typed.
const entry = { at: "2026-01-02T03:04:05Z", who: "<b>x</b>", checked: true, action: "sleep", env: "alpha", team: "blue", what: "web", outcome: "done" };
let answer = { entries: [entry, { ...entry, who: "old\u202E", checked: false, at: "once" }, { ...entry, who: "", checked: false }] };
const logAsked = () => wp.sent.filter(s => s.startsWith("audit"));
const logPageFor = async me => {
  const p = waitingFor(me, { teams: leading(), "people/decided": [{ ...me_, admin: !!me.admin }], "audit?": () => answer,
    "audit?environment=alpha&person=a%20%26b&since=7d": () => answer });
  p.page.route = () => ({ page: "admin", ns: "log" });
  await p.page.requests();
  return p;
};
const opened_ = async () => { const page = vm.runInContext("logPage()", wp.page); await new Promise(r => setTimeout(r, 0)); return page; };
for (const me of [{ admin: true }, { adminOf: ["blue"] }]) {
  wp = await logPageFor(me);
  assert.deepEqual([wp.sent.filter(s => s === "teams").length, logAsked()], [1, []], "a poll asks for the teams, never for the log");
}
wp = await logPageFor({ admin: true });
let panel_ = await opened_(); // the page of the log, which reads it once
const [, filters, found] = panel_, shownLog = () => found.children.flatMap(texts).join("|");
assert.deepEqual(logAsked(), ["audit?"], logAsked().join());
wp.page.state.requestsStamp = ""; // what a poll asks, with nothing changed about the people
await wp.page.requests();
assert.deepEqual(logAsked(), ["audit?"], "a poll never reads the log again, nor draws over what is typed");
// Catches: a name read as markup or one that turns the rest around, "(not checked)" at a name that was checked, at none,
// or missing at one that wasn't, and a time that can't be read shown as "Invalid Date".
const rows_ = found.children[0].children.map(row => row.children[0]);
assert.deepEqual(rows_.map(r => [r.children[0].dir, r.children[0].textContent, r.children.includes(" (not checked)")]),
  [["auto", "<b>x</b>", false], ["auto", "old\u202E", true], ["auto", "-", false]]);
const iso = text => `\u2068${text}\u2069`;
assert.match(texts(rows_[0]).at(-1), new RegExp(`^${momentOf(entry.at)}, ${iso("sleep")}, environment ${iso("alpha")}, team ${iso("blue")}, ${iso("web")}, ${iso("done")}$`));
assert(texts(rows_[1]).at(-1).startsWith(iso("once") + ", "), shownLog());
// Catches: a filter that isn't in the request, or is sent as typed into the address, and an answer that is incomplete or
// with damaged entries without a word about it.
const [env_, person_, since_] = filters.children;
Object.assign(env_, { value: " alpha " });
Object.assign(person_, { value: "a &b" });
Object.assign(since_, { value: "7d" });
answer = { entries: [entry], more: true, unreadable: 2 };
filters.onsubmit({ preventDefault() {} });
await new Promise(r => setTimeout(r, 0));
assert.equal(logAsked().at(-1), "audit?environment=alpha&person=a%20%26b&since=7d");
assert.match(shownLog(), /Only the newest 1 are shown: choose a person or an environment\.\|2 entries can't be read\./);
answer = { entries: [] };
filters.onsubmit({ preventDefault() {} });
await new Promise(r => setTimeout(r, 0));
assert.equal(shownLog(), "Nothing in the log fits.");
// Catches: a late answer standing under newer filters, and a refusal that leaves the entries of the filters before.
let late;
answer = new Promise(r => { late = r; });
filters.onsubmit({ preventDefault() {} });
answer = Promise.reject(new Error("period is such as 8h"));
answer.catch(() => {});
filters.onsubmit({ preventDefault() {} });
await new Promise(r => setTimeout(r, 0));
late({ entries: [entry] });
await new Promise(r => setTimeout(r, 0));
assert.equal(shownLog(), "The log can't be shown: period is such as 8h");
// Catches: the log of everything that stands on the page of who is only an admin of a team now, and one that is drawn
// anew for their teams.
for (const [first, then_, times] of [[{ admin: true, adminOf: ["blue"] }, { adminOf: ["blue"] }, 2], [{ adminOf: ["blue"] }, { adminOf: ["blue"] }, 1]]) {
  const p = await logPageFor(first);
  await p.page.adminPage(); // the log that stands there
  Object.assign(p.page.state, { me: then_, notAdmin: !then_.admin });
  p.page.state.requestsStamp = "";
  await p.page.requests();
  assert.equal(p.sent.filter(s => s.startsWith("audit")).length, times, p.sent.join());
}
const askedBefore = logAsked().length;
Object.assign(wp.page.state, { me: { login: "ada", teams: ["blue"] }, notAdmin: false });
await wp.page.requests();
assert.deepEqual(nameOf(wp), ["ada", ""], "no request counted for who decides nothing");
wp.page.adminPage(); // what the next poll draws
assert(wp.drawn().includes("Only for admins"), wp.drawn());
assert.equal(logAsked().length, askedBefore, "and no log asked for by who may not read one");

// Admin > Teams and the page of all environments, by app.js itself.
const inTeams = (me, envs, limits = {}) => {
  const nodes = {}, opened = [], sent = [], went = [];
  const answers = { people: [], copies: { trouble: "" }, "people/decided": [{ key: "me", name: "me", number: "1", state: "approved", you: true, ...(me.admin && { admin: true }) }],
    teams: [{ name: "blue", members: [{ key: "me", name: "me", role: "admin" }], limits }, { name: "red", members: [] }], environments: envs, jobs: [] };
  const page = vm.createContext({ redrawConnect: () => {},
    state: { cluster: true, me, envs, jobs: [], polled: true }, rule: {}, setTimeout: () => 0, el: element, document: { title: "", activeElement: null, addEventListener() {},
      querySelector: () => beneath(nodes.app || {}).slice(1).find(e => e.className === "pages") || null }, history: { replaceState: (_, __, url) => { went.push(url); page.location.hash = url; } }, location: { hash: "" }, localStorage: { getItem: () => null, setItem() {} }, fail: () => {}, guarded: f => f,
    innerWidth: 800, innerHeight: 600, dot: kind => element("span", { className: "dot " + kind }), icon: name => element("svg", { name }), go: ns => went.push("go " + ns), newDialog: () => opened.push("new"),
    searchBox: (placeholder, oninput) => element("div", { className: "search" }, element("input", { "aria-label": placeholder, oninput: e => oninput(e.target.value.trim().toLowerCase()) })),
    nsPath: ns => "environments/" + ns, namespacePage: ns => opened.push("page " + ns),
    policySettings: () => {}, sharedSettings: () => {},
    button: (text, _, onclick, props = {}) => Object.assign(element("button", { textContent: text, ...props }), { onclick }),
    panelHead: title => element("h1", { textContent: title }), closePanel: () => {}, emptyPage: () => {}, last: () => undefined,
    openDialog: ns => opened.push("open " + ns), giveDialog: ns => opened.push("give " + ns),
    // As getElementById: the node that stands in the page, not one kept aside.
    $: id => beneath(nodes.app || {}).slice(1).find(e => e.id === id) || (nodes[id] ||= Object.defineProperty(Object.assign(element("div"), { dataset: {}, close() {}, focus: () => opened.push("focus " + id) }), "childNodes", { get() { return this.children; } })),
    api: async path => (sent.push(path), typeof answers[path] === "function" ? answers[path]() : answers[path]),
  });
  vm.runInContext(piece("const later =", "function route(") + piece("function route(", "const go =") + piece("const ending =", "/* The wake band") +
    piece("/* A choice the page makes itself", "// An environment that the server may not") + piece("let tipOf = null", "function drawTree(") +
    piece("/* Model", "/* Namespace page */") + saying + piece("const environments =", "function formDialog(") + piece("const panels = {", "  workspace() {") + "};" + piece("// Who waits, for a global admin", "function emptyPage()") + piece("let menuButton", "/* Detail panel */") + piece("function drawConnecting(", "function waitingPage(") + piece("function signedOut(", "// Whether the page may go on") + piece("let turn = 0", '$("scrim").onclick') + piece("const environmentBar", "function takeSignIn(") + piece("/* Admin pages", "/* Routing and polling */"), page);
  vm.runInContext(`Date.now = () => ${now}`, page); // the clock of the checks
  const panel = () => vm.runInContext("teamsPage()", page);
  const all = e => [e, ...e.children?.filter(c => c && typeof c === "object").flatMap(all) || []];
  // The page of all environments, as the address opens it.
  const found = () => vm.runInContext("found", page);
  const visit = async (hash = "#/environments") => { page.location.hash = hash; await page.refresh(); await new Promise(r => setTimeout(r, 0)); };
  const items = () => all(found().list).filter(e => e.className === "item");
  const names = () => items().map(e => all(e).find(c => c.tag === "a").textContent);
  const buttons = () => all(found().list).filter(e => e.tag === "button").map(e => e["aria-label"] || e.textContent);
  const row = name => texts(items().find(e => all(e).some(c => c.tag === "a" && c.textContent === name))).join("|");
  const read = () => texts(found().list).join("|");
  const type = text => { const field = found().field; field.value = text; field.oninput({ target: field }); };
  // What a choice offers, and a press on one of its rows.
  const rowsOf = slot => { slot.children[0].children[0].onclick(); return all(slot).filter(e => e.role === "option"); };
  const offers = slot => { const shown = slot.children[0] ? rowsOf(slot).map(e => e.title) : []; page.closeMenu(); return shown; };
  const choose = (slot, title) => rowsOf(slot).find(e => e.title === title).onclick();
  // The choice of the environment in the bar.
  const list = ns => vm.runInContext(`envList(${JSON.stringify(ns)})`, page);
  return { page, nodes, opened, sent, went, answers, panel, all, found, visit, names, buttons, row, read, type, offers, choose, list };
};
const inDays = n => new Date(now + n * 864e5).toISOString();
const environment_ = (name, more) => ({ name, owner: "olga", team: "blue", person: "p", may: ["own"], created: inDays(-10), lastUse: inDays(-2), ...more });
const theList = [
  environment_("later", { goes: inDays(5), memoryGi: 3.5 }), environment_("undated", {}), environment_("soon-b", { goes: inDays(1) }),
  environment_("soon-a", { goes: inDays(1) }), environment_("left", { cleanup: "clean", closed: true, ownerLeft: true, takesOver: "ada", goes: inDays(9), memoryGi: 0.1 }),
  environment_("nobodys", { person: undefined, goes: inDays(8), memoryGi: 0.2 }), environment_("refused", { cleanup: "clean", closed: true, ownerLeft: true, notOpen: "no", goes: inDays(30) }),
  environment_("unseen", { person: undefined, may: [] , goes: inDays(2)}), environment_("teamless", { team: undefined, person: undefined, goes: inDays(3) }),
  environment_("reds", { team: "red" }), environment_("shut", { team: "red", closed: true }),
];
let t = inTeams({ admin: true }, theList, { memoryGi: 16 });
await t.page.requests();
await t.visit();
// Catches: who nobody owns behind the others, and another order than the soonest date and then the name, one without a
// date first.
assert.deepEqual(t.names(), ["teamless", "nobodys", "left", "refused", "soon-a", "soon-b", "unseen", "later", "reds", "shut", "undated"]);
assert.equal(t.found().count.textContent, "11 of 11 environments");
// Catches: "Take over" for what isn't clean or who looks can't open, "Give to somebody" missing for a global admin, and a
// button that is of another environment.
assert.deepEqual(t.buttons().filter(b => b.startsWith("Take")), ["Take over left"]);
assert.equal(t.buttons().filter(b => b.startsWith("Give")).length, 10);
assert(!t.buttons().includes("Give shut to somebody"), "not of one that a cluster admin closed");
const press_ = label => t.all(t.found().list).find(e => e["aria-label"] === label).onclick();
press_("Take over left");
press_("Give later to somebody");
assert.deepEqual(t.opened, ["open left", "give later"]);
// Catches: the owner, the team, the age, the last use or the date left out, a kept one with a date or without a reason,
// memory without the limit beside it, unknown memory read as none, and a name that doesn't lead to its environment.
assert.match(t.row("later"), /owner \u2068olga\u2069, team blue, memory 3\.5Gi of 16Gi, made 10 days ago, used 2 days ago, deleted on [A-Z]\w\w.* if nobody uses it/);
assert.match(t.row("undated"), /memory not known.*when it is deleted can't be told/);
assert.match(t.row("teamless"), /no team/);
assert(!/memory/.test(t.row("reds")), "no limit there: " + t.row("reds"));
assert.equal(t.all(t.found().list).find(e => e.tag === "a" && e.textContent === "later").href, "#/ns/later");
// Catches: a sum on Admin > Teams that reads like a limit or counts what isn't known, and environments listed there.
let shownTeams = t.panel();
const periodsOf = team => texts(t.page.state.periods.get(team)).join("|");
assert(periodsOf("blue").includes("Memory of all together: 3.8Gi, a sum that has no limit. Of 5 environments it isn't known."), periodsOf("blue"));
assert(!periodsOf("red").includes("Memory of all together"), "no limit there");
assert(!t.all(element("div", {}, ...shownTeams)).some(e => e.className === "item" && texts(e).includes("later")), "no list of environments on Teams");
// Catches: a sum of nothing that is known read as no memory, as when the list of memory fails.
const none = inTeams({ admin: true }, [environment_("e", {}), environment_("f", {})], { memoryGi: 16 });
await none.page.requests();
none.panel();
assert(texts(none.page.state.periods.get("blue")).join("|").includes("Memory of all together: not known, a sum that has no limit."));
// Catches: a reason for no date that is another one, or an owner read as markup or as none.
for (const [more, said] of [[{ persistent: true }, "persistent, so never deleted"], [{ cantExpire: "it has no record" }, "can't expire: it has no record"],
  [{ deleteAfter: "never" }, "never deleted by itself"], [{ sleepAfter: "never" }, "never deleted by itself"], [{ cleanup: "cleaning" }, "being cleaned up"],
  [{ goes: inDays(-1) }, "deleted any moment now if nobody uses it"], [{ owner: "<img src=x>" }, "owner \u2068<img src=x>\u2069"], [{ owner: undefined }, "no owner"], [{ lastUse: undefined }, "last use not known"]]) {
  const one = inTeams({ admin: true }, [environment_("e", more)]);
  await one.page.requests();
  await one.visit();
  assert(one.row("e").includes(said), said + ": " + one.row("e"));
  // Catches: memory told where the team has no limit on it.
  assert(!/memory/i.test(one.read()), one.read());
}
// Catches: a state of an environment that the page shows otherwise than the choice of the environment does.
{
  const states = inTeams({ admin: true }, [environment_("ending", { deleteAt: inDays(1) }), environment_("kept", { persistent: true }), environment_("stuck", { cantExpire: "no record" }),
    environment_("going", { deleting: true, deleteAt: inDays(-1), persistent: true })]);
  await states.page.requests();
  await states.visit();
  for (const [name, dot, note] of [["ending", "bad", "Will be deleted"], ["kept", "ok", "Persistent"], ["stuck", "wait", "Can't expire"], ["going", "bad", "Being deleted"]]) {
    const item = states.all(states.found().list).find(e => e.className === "item" && texts(e).includes(name));
    assert(states.all(item).some(e => e.className === "dot " + dot) && texts(item).includes(note), name + ": " + texts(item).join("|"));
  }
  // Catches: "Can't expire" gone from the row of one that will be deleted or is closed, and so has another note.
  states.answers.environments = [environment_("ending", { deleteAt: inDays(1), cantExpire: "no record" }), environment_("shut", { closed: true, cantExpire: "no record" })];
  await states.page.refresh();
  for (const [name, note] of [["ending", "Will be deleted"], ["shut", "Closed"]]) {
    const item = states.all(states.found().list).find(e => e.className === "item" && texts(e).includes(name));
    assert.deepEqual(states.all(item).filter(e => e.className?.startsWith("note")).map(e => e.textContent), [note, "Can't expire"]);
  }
}
// Catches: a team admin given what only a global admin may.
t = inTeams({ adminOf: ["blue"] }, theList);
await t.page.requests();
await t.visit();
assert.deepEqual(t.buttons(), ["Take over left"]);
// Catches: "Give to somebody" for a member, and the page asking for the teams of who has none to lead.
t = inTeams({ teams: ["blue"] }, theList);
await t.visit();
assert.deepEqual([t.buttons(), t.sent.includes("teams")], [["Take over left"], false]);

// Catches: the number of a team that doesn't lead to its environments, or that a poll draws anew while somebody stands on it.
t = inTeams({ admin: true }, theList);
await t.page.requests();
t.answers.teams = [{ name: "blue", members: [], environments: 8 }, { name: "red", members: [] }];
await t.page.requests();
shownTeams = t.panel();
const number = t.page.state.counts.get("blue").children[0];
assert.deepEqual([number.tag, number.href, number.textContent], ["a", "#/environments/blue", "8 environments"]);
await t.page.requests();
assert.equal(t.page.state.counts.get("blue").children[0], number, "what reads the same isn't drawn anew");
// Catches: no way to what belongs to nobody, one that stands where there are none, or for an admin of a team, and one
// that leads to the page without that state chosen.
const orphans = () => t.page.state.nobodysAt;
assert.deepEqual([texts(orphans()), orphans().hidden], [["Environments that belong to nobody: 4"], false]);
const way = orphans().children[0];
assert.equal(way.href, "#/environments//nobody");
await t.visit(way.href);
assert.deepEqual(t.names(), ["teamless", "nobodys", "left", "refused"]);
assert.equal(t.found().states.children[0].children[0].textContent, "State: belongs to nobody");
// Catches: a state that stays chosen for the next way to the page, such as after the link was opened in another tab.
await t.visit("#/admin/teams");
await t.visit("#/environments/blue");
assert.equal(t.found().states.children[0].children[0].textContent, "State: all");
for (const [me, envs] of [[{ admin: true }, [environment_("e", {})]], [{ adminOf: ["blue"] }, theList]]) {
  const other = inTeams(me, envs);
  await other.page.requests();
  other.panel();
  assert(!other.page.state.nobodysAt.children.length && other.page.state.nobodysAt.hidden, JSON.stringify(me));
}

// Catches: an environment of a team that is gone that stands nowhere or can't be given, and every other team taken for
// gone by who reads only the teams they lead.
const orphaned = [environment_("lost", { team: "green" }), environment_("kept", { team: "red" })];
t = inTeams({ admin: true }, orphaned);
await t.page.requests();
await t.visit();
assert(t.row("lost").includes("team green, which isn't there"), t.row("lost"));
assert(t.buttons().includes("Give lost to somebody"));
t.choose(t.found().states, "belongs to nobody");
assert.deepEqual(t.names(), ["lost"]);
t = inTeams({ adminOf: ["blue"] }, orphaned);
await t.page.requests();
await t.visit();
assert(!t.read().includes("isn't there"), t.read());

// The page of all environments.
const many = [environment_("ada-dev", { owner: "ada", team: "blue" }), environment_("eve-spike", { owner: "eve", team: "red", persistent: true }),
  environment_("free", { owner: "bo", team: undefined, closed: true }), environment_("gil-test", { owner: "gil", team: "blue", deleteAt: inDays(1) })];
t = inTeams({ login: "ada", teams: ["blue"] }, many);
t.page.$("actions").replaceChildren("Workspace");
let closed_ = 0;
t.page.closePanel = () => closed_++;
await t.visit();
// Catches: "#/environments" sent to the last environment on the server, "Workspace" or a chosen environment in the bar, a
// panel that stays open, and the title of another page.
assert.deepEqual([t.went, t.nodes.actions.children.length, closed_, t.page.document.title], [[], 0, 1, "Environments - Ploceus"]);
const barChoice = () => t.nodes.nshead.children[0].children[0];
assert.deepEqual([barChoice().textContent, barChoice()["aria-label"]], ["Environment", "Environment"]);
assert.deepEqual([t.offers(t.found().teams), t.offers(t.found().states)],
  [["all", "blue", "red", "No team"], ["all", "will be deleted", "closed", "persistent", "can't expire", "belongs to nobody"]]);
// Catches: the search that looks at the name only, or minds capitals; and a question to the server per key.
const asked_before = t.sent.length;
t.type("EVE");
assert.deepEqual([t.names(), t.found().count.textContent], [["eve-spike"], "1 of 4 environments"]);
t.type("bo");
assert.deepEqual(t.names(), ["free"], "by the owner");
t.type("-te");
assert.deepEqual(t.names(), ["gil-test"], "by the name");
assert.equal(t.sent.length, asked_before, "typing asks the server nothing");
t.type("");
for (const [state_, names_] of [["will be deleted", ["gil-test"]], ["closed", ["free"]], ["persistent", ["eve-spike"]], ["can't expire", []]]) {
  t.choose(t.found().states, state_);
  assert.deepEqual(t.names(), names_, state_);
}
t.answers.environments = [...many, environment_("stuck", { cantExpire: "no record" })];
await t.page.refresh();
assert.deepEqual(t.names(), ["stuck"], "can't expire");
t.answers.environments = many;
await t.page.refresh();
t.choose(t.found().states, "all");
// Catches: a team chosen that the address doesn't keep, or "No team" that shows those of a team.
t.choose(t.found().teams, "blue");
assert.deepEqual([t.went.at(-1), t.names()], ["#/environments/blue", ["ada-dev", "gil-test"]]);
t.choose(t.found().teams, "No team");
assert.deepEqual([t.went.at(-1), t.names()], ["#/environments/-", ["free"]]);
t.choose(t.found().teams, "all");
assert.deepEqual([t.went.at(-1), t.names().length], ["#/environments", 4]);
// Catches: a poll that forgets what is typed or chosen, draws rows anew that read the same, or takes the focus away.
t.choose(t.found().teams, "blue");
t.type("a");
const search_ = t.found().field, unmoved_ = t.found().list.children[0];
await t.page.refresh();
assert(t.found().field === search_ && t.found().list.children[0] === unmoved_, "nothing is drawn anew");
assert.deepEqual([search_.value, t.names(), closed_], ["a", ["ada-dev"], 1], "and the panel is left alone");
t.page.document.activeElement = t.all(t.found().list).find(e => e.tag === "a" && e.textContent === "ada-dev");
tookFocus.length = 0;
t.answers.environments = [...many, environment_("ada-two", { owner: "ada" })];
await t.page.refresh();
assert.deepEqual([t.names(), search_.value, tookFocus.map(e => e.textContent)], [["ada-dev", "ada-two"], "a", ["ada-dev"]], "the same name has the focus");
t.page.document.activeElement = t.all(t.found().list).find(e => e.tag === "a" && e.textContent === "ada-two");
tookFocus.length = 0;
t.answers.environments = many;
await t.page.refresh();
assert.deepEqual(tookFocus, [t.found().list], "the list, when the one it stood on is gone");
t.type("");
t.choose(t.found().states, "will be deleted");
await t.page.refresh();
assert.deepEqual([t.names(), t.found().states.children[0].children[0].textContent, t.page.location.hash], [["gil-test"], "State: will be deleted", "#/environments/blue/ending"], "a poll keeps team and state");
// Catches: a choice of a team that forgets the state that is chosen.
t.choose(t.found().teams, "red");
assert.equal(t.page.location.hash, "#/environments/red/ending");
t.choose(t.found().teams, "blue");
// Catches: a poll that brings a new team and drops the focus from "Team", or closes the list that is open there.
{
  const slot = t.found().teams, button_ = () => slot.children[0].children[0];
  t.page.document.activeElement = button_();
  tookFocus.length = 0;
  t.answers.environments = [...many, environment_("new-team", { team: "teal" })];
  await t.page.refresh();
  assert.deepEqual(tookFocus, [button_()], "the button drawn anew has the focus");
  t.page.document.activeElement = null;
  button_().onclick();
  t.answers.environments = many;
  await t.page.refresh();
  assert(t.all(slot).some(e => e.id === "menu"), "the open list stays");
  t.page.closeMenu();
}
t.choose(t.found().states, "all");
// Catches: the focus lost when the button that had it goes while its row stays; and the count read out again by a poll.
{
  const clean = environment_("left", { cleanup: "clean", closed: true, ownerLeft: true, takesOver: "ada" });
  const one = inTeams({ admin: true }, [clean]);
  await one.page.requests();
  await one.visit();
  one.page.document.activeElement = one.all(one.found().list).find(e => e["aria-label"] === "Take over left");
  let said = one.found().count.textContent, written = 0;
  Object.defineProperty(one.found().count, "textContent", { get: () => said, set: text => { written++; said = text; } });
  tookFocus.length = 0;
  one.answers.environments = [{ ...clean, takesOver: undefined }];
  await one.page.refresh();
  assert.deepEqual([one.names(), tookFocus, written], [["left"], [one.found().list], 0]);
}
// Catches: a team without environments, or one that doesn't exist, as an empty page, or without the way back.
for (const [envs_, team] of [[many, "green"], [[environment_("ada-dev", {})], "green"]]) {
  const no = inTeams({ login: "ada" }, envs_);
  await no.visit("#/environments/" + team);
  assert(no.read().startsWith("Nothing matches.|All environments"), no.read());
  assert.equal(no.found().teams.children[0].children[0].textContent, "Team: green");
  no.all(no.found().list).find(e => e.tag === "button").onclick();
  assert.deepEqual([no.went.at(-1), no.names().length], ["#/environments", envs_.length]);
}
// Catches: a choice of teams where there is only one.
t = inTeams({ login: "ada" }, [environment_("a", {}), environment_("b", {})]);
await t.visit();
assert.equal(t.found().teams.children.length, 0);

// The list in the bar, and where the page opens.
const mates = [environment_("mine", { owner: "ada-b", may: ["change", "own"] }), environment_("shared", { owner: "eve", may: ["change"] }),
  environment_("mates", { owner: "eve", may: [] })];
const names_ = list => Array.from(list.rows, r => r.value);
t = inTeams({ login: "Ada.B" }, mates);
// Catches: a member's list with one of a teammate that isn't shared, or without one that is; "All environments" while the
// list lacks none, or none while it does.
assert.deepEqual([names_(t.list("mine")), t.list("mine").more], [["mine", "shared"], true]);
// Catches: the one on screen of somebody else not in the list, not last, or without its owner beside it.
assert.deepEqual([names_(t.list("mates")), t.list("mates").rows.at(-1).note, t.list("mates").more], [["mine", "shared", "mates"], "of \u2068eve\u2069", false]);
t.page.state.envs = [environment_("free", { owner: "", may: [] })];
assert.equal(t.list("free").rows[0].note, "of nobody");
assert.equal(t.list("free").rows[0].kind, "ok", "its state is in its dot");
// Catches: "All environments" on a laptop, where everything is one's own.
Object.assign(t.page.state, { cluster: false, envs: mates });
assert.deepEqual([names_(t.list("mine")), t.list("mine").more], [["mine", "shared", "mates"], false]);
// Catches: an admin of a team, and a global admin, who get everything in the list.
const sixty = Array.from({ length: 60 }, (_, i) => environment_(`p${i % 25}-${i}`, { owner: `p${i % 25}`, may: ["change", "own", "times"] }));
sixty[7].shared = [{ key: "me", name: "Ada.B" }];
sixty[9].owner = "ada-b";
sixty[11] = environment_("other-team", { team: "red", owner: "eve", may: ["change"] }); // shared with them where they are a member
for (const me of [{ login: "Ada.B", admin: true }, { login: "Ada.B", adminOf: ["blue"] }]) {
  const lead = inTeams(me, sixty);
  assert.deepEqual(names_(lead.list("")), me.admin ? [sixty[7].name, sixty[9].name] : [sixty[7].name, sixty[9].name, "other-team"], JSON.stringify(me));
  assert.equal(lead.list("").more, true);
}
// Catches: the link to all under the rows inside what scrolls, or one that leaves the list open, which holds the poll still.
t = inTeams({ login: "Ada.B" }, mates);
const chooser_ = vm.runInContext('envSelect("mine")', t.page);
chooser_.children[0].onclick();
const menu_ = t.all(chooser_).find(e => e.id === "menu");
assert.deepEqual([menu_.children.map(e => e.tag), menu_.children.at(-1).href, menu_.children.at(-1).textContent], [["button", "div", "a"], "#/environments", "All environments"]);
menu_.children.at(-1).onclick();
assert(!t.all(chooser_).some(e => e.id === "menu"), "the list is closed");

// The page opens with one's own, by the list of the server. The real "last" and "emptyPage".
const opening = (me, envs, remembered) => {
  const o = inTeams(me, envs);
  Object.assign(o.page, { localStorage: { getItem: () => remembered, setItem() {} } });
  vm.runInContext(piece("const last =", "/* Model") + piece("function emptyPage()", "/* Admin pages"), o.page);
  o.answers["environments/mine"] = o.answers["environments/shared"] = o.answers["environments/mates"] = {};
  return o;
};
const theirs = [environment_("mates", { owner: "eve", may: [], deleteAt: inDays(1) }), ...mates.slice(0, 2)];
// Catches: the page opening with an environment of somebody else, remembered or first.
for (const remembered of ["mates", "gone", null]) {
  const o = opening({ login: "Ada.B" }, theirs, remembered);
  await o.visit("#/");
  assert.equal(o.went.at(-1), "#/ns/mine", String(remembered));
}
let o = opening({ login: "Ada.B" }, theirs, "shared");
await o.visit("#/");
assert.equal(o.went.at(-1), "#/ns/shared", "the remembered one of one's own");
// Catches: an address of another's environment that leads away from it.
o = opening({ login: "Ada.B" }, theirs, null);
await o.visit("#/ns/mates");
assert.deepEqual([o.went, o.opened], [[], ["page mates"]]);
// Catches: the band naming the environment of somebody else; the one on screen is named whoever owns it.
const band = ns => {
  const at = Object.assign(element("div"), { dataset: {} }), was = o.page.$;
  o.page.$ = () => at;
  vm.runInContext(`drawEnding(${JSON.stringify(ns)})`, o.page);
  o.page.$ = was;
  return beneath(at).map(e => e.textContent).filter(Boolean).join("|");
};
o.page.state.view = { workloads: [] };
assert(!band("mine").includes("mates"), band("mine"));
assert(band("mates").includes("mates will be deleted"), band("mates"));
// Catches: with no environment of one's own, a page that goes to that of somebody else, or says that there are none; and a
// way to the others where there are none.
o = opening({ login: "nobody" }, [environment_("mates", { may: [] })], "mates");
await o.visit("#/");
const emptyWords = () => texts(o.nodes.app).join("|");
assert.deepEqual([o.went.at(-1), o.opened], ["#/", []]);
assert(emptyWords().startsWith("You have no environment yet|") && emptyWords().includes("New environment") && emptyWords().includes("All environments"), emptyWords());
assert.equal(beneath(o.nodes.app).find(e => e.tag === "a").href, "#/environments");
const stood_ = o.nodes.app.children[0];
await o.page.refresh();
assert.equal(o.nodes.app.children[0], stood_, "a poll leaves it");
o.answers.environments = [];
await o.page.refresh();
assert(emptyWords().startsWith("You have no environment yet|") && !emptyWords().includes("All environments"), emptyWords());
// Catches: a laptop that has a page of all environments.
o = opening({}, mates, null);
o.page.state.cluster = false;
await o.visit("#/environments");
assert.equal(o.went.at(-1), "#/ns/mine");

// The pages of People and Teams as they stand, drawn by the poll: nothing here asks for a page to be made.
const listPage = async part => {
  const t = inTeams({ admin: true }, []), clock = { at: now };
  t.page.Date = class extends Date { constructor(...once) { super(...(once.length ? once : [clock.at])); } static now() { return clock.at; } };
  const waits = { key: "w", name: "eve", number: "666", state: "waiting", since: new Date(now).toISOString() };
  t.answers.people = [waits];
  t.page.emptyPage = () => t.page.$("app").replaceChildren(element("main")); // another page draws over this one
  const settle = () => new Promise(r => setImmediate(r));
  const poll = async () => { await t.page.refresh(); await settle(); };
  const open = async hash => { t.page.location.hash = hash; await poll(); };
  const shown = () => texts(t.nodes.app || element("div")).join("|");
  const main = () => t.page.$("adminmain"), alert_ = () => beneath(t.nodes.app).find(e => e.role === "alert");
  return { ...t, clock, poll, open, settle, shown, main, alert_, hash: "#/admin/" + part };
};
const noPod = () => { throw new Error("no pod"); };
const cantRead = /The list can't be read: no pod\./;
for (const [part, reading, stands] of [["people", "Reading the list...", "eve"], ["teams", "Reading the teams...", "blue"]]) {
  // Catches: a page that stays at "Reading..." when the list fails while it is open.
  let l = await listPage(part);
  const list = l.answers.people;
  let release;
  l.answers.people = () => new Promise((_, no) => { release = no; });
  await l.open(l.hash);
  assert(l.shown().includes(reading), l.shown());
  release(new Error("no pod"));
  await l.settle();
  assert.match(l.shown(), /The list can't be read: no pod\.\| The page asks again by itself\./, l.shown());
  assert(!l.shown().includes(reading), l.shown());
  // Catches: old data that looks current, a line whose age stands still, and a page that is drawn anew, and so read out
  // again, at every poll with the same reason.
  l = await listPage(part);
  await l.open(l.hash);
  l.answers.people = noPod;
  await l.poll();
  assert.match(l.shown(), cantRead, l.shown());
  assert.match(l.shown(), /What stands here is from just now\./, l.shown());
  assert(l.shown().includes(stands), "what was read stays: " + l.shown());
  const before = [l.main(), l.alert_()];
  l.clock.at += 5 * 60e3;
  await l.poll();
  assert.match(l.shown(), /What stands here is from 5 minutes ago\./, l.shown());
  assert(l.main() === before[0] && l.alert_() === before[1], "drawn anew for the same reason");
  assert(!texts(l.alert_()).join("").includes("What stands here"), "an age that is read out at every minute");
  // Catches: a line that keeps saying it after a good answer with the same list as before.
  l.answers.people = list;
  await l.poll();
  assert(!l.shown().includes("can't be read"), l.shown());
  assert(l.shown().includes(stands), l.shown());
  // Catches: the same, on a page that was opened while the list failed.
  await l.open("#/");
  l.answers.people = noPod;
  await l.poll();
  await l.open(l.hash);
  assert.match(l.shown(), cantRead, l.shown());
  l.answers.people = list;
  await l.poll();
  assert(!l.shown().includes("can't be read"), l.shown());
  // Catches: rounds that are slower than the poll, of which none is ever drawn.
  l = await listPage(part);
  const rounds = [];
  l.answers.people = () => new Promise((yes, no) => rounds.push({ yes, no }));
  await l.open(l.hash);
  await l.poll();
  rounds[0].yes(list);
  await l.settle();
  assert(l.shown().includes(stands) && !l.shown().includes(reading), l.shown());
  // Catches: an older round that fails, or answers, after a newer one and overrules it.
  await l.poll();
  rounds[2].yes(list);
  await l.settle();
  const good = l.shown();
  rounds[1].no(new Error("no pod"));
  await l.settle();
  assert.deepEqual([l.shown(), l.page.state.unheard], [good, ""]);
  await l.poll();
  await l.poll();
  rounds[4].no(new Error("no pod"));
  await l.settle();
  rounds[3].yes(list);
  await l.settle();
  assert.match(l.shown(), cantRead, "an older answer takes away what a newer one said");
  // Catches: a round that fails after signing out and is still taken in.
  await l.poll();
  l.page.state.signedOut = true;
  l.page.state.unheard = "";
  rounds[5].no(new Error("no pod"));
  await l.settle();
  assert.equal(l.page.state.unheard, "");
}
// Catches: a list that fails drawing its page over the one that says the server doesn't answer.
{
  const l = await listPage("people");
  let release;
  l.answers.people = () => new Promise((_, no) => { release = no; });
  l.answers.environments = () => { throw new Error("no answer"); };
  l.page.location.hash = l.hash;
  await assert.rejects(l.page.refresh(), /no answer/);
  vm.runInContext(piece("function noServer(", "// Below 500"), l.page);
  l.page.stale(new Error("no answer"));
  assert(l.shown().includes("The server doesn't answer"), l.shown());
  release(new Error("no pod"));
  await l.settle();
  assert(l.shown().includes("The server doesn't answer"), l.shown());
}
// Catches: a member who has no page of teams, and no request for the teams that go with it.
t = inTeams({ teams: ["blue"] }, theList);
await t.page.requests();
t.page.adminPage(); // what the address of an admin page draws for them
assert.deepEqual([t.sent, texts(t.nodes.app).join("|")], [[], "Only for admins|Ask a global admin.|Back to environments"], "no page of teams for a member");
// Catches: the page of teams that stays for who leads a team no more.
t = inTeams({ adminOf: ["blue"] }, [environment_("e", {})]);
t.page.location.hash = "#/admin/teams";
await t.page.requests();
await t.page.adminPage();
assert(t.page.state.counts.has("blue"), texts(t.nodes.app).join("|"));
t.answers.teams = [{ name: "blue", members: [{ key: "me", name: "me", role: "member" }] }];
await t.page.requests(); // the poll that hears it
assert(texts(t.nodes.app).join("|").includes("Only for admins"), texts(t.nodes.app).join("|"));
// Catches: the numbers of Teams that stay as they were after "Take over" or "Give", as they are read before the
// environments; and a poll that draws the page over a name that is being typed.
t = inTeams({ admin: true }, [environment_("e", { goes: inDays(3) })]);
t.page.location.hash = "#/admin/teams";
await t.page.requests();
await t.page.adminPage(); // the page of teams, as the address opens it
const shown_first = t.nodes.app.children[1], field_ = shown_first.children.find(e => e.onsubmit).children[0];
field_.value = "half a na";
const drew = [], frame_ = t.nodes.app.replaceChildren; // counting, but still drawing: the page checks what stands there
t.nodes.app.replaceChildren = (...all) => { drew.push(all); frame_(...all); };
assert.equal(t.page.state.nobodysAt.hidden, true);
t.answers.environments = [environment_("e", { goes: inDays(3) }), environment_("new", { person: undefined })];
await t.page.refresh();
assert.deepEqual([drew, field_.value, texts(t.page.state.nobodysAt)], [[], "half a na", ["Environments that belong to nobody: 1"]]);
// Catches: somebody new who waits, which mustn't empty a name that is being typed, and a team that is new, which is shown.
const polled = async () => { await t.page.refresh(); await new Promise(r => setTimeout(r, 0)); }; // the poll of the people finishes after the page was drawn
t.answers.people = [{ key: "gi", name: "gil", number: "22", state: "pending" }];
await polled();
assert.deepEqual(drew, [], "somebody new who waits leaves the page where it is");
t.answers.teams = [...t.answers.teams, { name: "green", members: [] }];
await polled();
assert.equal(drew.length, 1, "a team that is new draws the page anew");
assert(texts(t.nodes.app.children[1]).join("|").includes("green"), texts(t.nodes.app.children[1]).join("|"));
// Catches: a page that is drawn anew keeps what was typed in a field that stands for nothing the server knows, and where
// the cursor stood; a field nobody typed in is left empty. And signing out remembers none of it.
{
  const name = () => t.all(t.nodes.app).find(e => e.tag === "input" && e["aria-label"] === "Name of the new team");
  name().value = "half a na"; name().selectionStart = 8;
  const before = name();
  t.answers["people/decided"] = [...t.answers["people/decided"], { key: "bo", name: "bo", number: "33", state: "approved" }];
  await polled();
  assert(name() !== before, "the page was drawn anew");
  assert.deepEqual([name().value, name().selectionStart], ["half a na", 8], "what was typed, and where the cursor stood");
  tookFocus.length = 0;
  vm.runInContext('signedOut("")', t.page);
  assert.deepEqual(tookFocus, [], "signing out takes the focus nowhere");
  assert(!texts(t.nodes.app).join("|").includes("half a na"), texts(t.nodes.app).join("|"));
}
// Catches: a poll that draws the page of People anew keeps who stands in it: that one again, known from another of the
// same name by the row around it; the page itself when that one is gone; nobody when the focus stood outside the page;
// and for the one who stood in the menu of the pages, the page that is open.
{
  const on = inTeams({ admin: true }, []);
  const born = on.page.el; // a browser knows what a row says; the stand-in is told here
  on.page.el = (tag, props = {}, ...children) => { const e = born(tag, props, ...children); if ((e.className || "").includes("item")) e.textContent = texts(e).join(" "); return e; };
  on.answers.people = [...on.answers.people, { key: "am1", name: "amy", number: "666", state: "pending" }, { key: "am2", name: "amy", number: "999", state: "pending" }];
  on.page.location.hash = "#/admin/people";
  await on.page.requests();
  await on.page.adminPage();
  const line = label => on.all(on.nodes.app).filter(e => e.tag === "button" && e["aria-label"] === label);
  assert.equal(line("Approve amy").length, 2, on.all(on.nodes.app).filter(e => e.tag === "button").map(e => e["aria-label"]).join("|"));
  const asked = () => line("Approve amy").find(e => e.closest(".item").textContent.includes("999"));
  on.page.document.activeElement = asked();
  tookFocus.length = 0;
  const again = async () => { await on.page.refresh(); await new Promise(r => setTimeout(r, 0)); }; // the answers about people finish after the page was drawn
  on.answers["people/decided"] = [...on.answers["people/decided"], { key: "bo", name: "bo", number: "33", state: "approved" }];
  await again();
  assert.deepEqual(tookFocus.map(e => e.closest(".item")?.textContent.match(/number (\d+)/)?.[1]), ["999"], "the same one, not the other of the same name");
  on.page.document.activeElement = asked();
  tookFocus.length = 0;
  on.answers.people = on.answers.people.filter(p => p.key !== "am2"); // the one it stood on is gone
  await again();
  assert.deepEqual(tookFocus.map(e => e.id), ["adminmain"], "the page itself, when the one it stood on is gone");
  on.page.document.activeElement = element("button", { textContent: "elsewhere" });
  tookFocus.length = 0;
  on.answers["people/decided"] = [...on.answers["people/decided"], { key: "di", name: "di", number: "44", state: "approved" }];
  await again();
  assert.deepEqual(tookFocus, [], "nobody, when the focus stood outside the page");
  on.page.document.activeElement = on.all(on.nodes.app).find(e => e.tag === "a" && e.textContent === "Teams");
  tookFocus.length = 0;
  on.answers["people/decided"] = [...on.answers["people/decided"], { key: "el", name: "el", number: "55", state: "approved" }];
  await again();
  assert.deepEqual(tookFocus.map(e => [e.textContent, e["aria-current"]]), [["People", "page"]], "the page that is open, for the one who stood in the menu");
  // Catches: a choice in the menu of the pages that leaves the focus at the top of the page. No answer changes here, so
  // only the address draws.
  on.page.document.activeElement = on.all(on.nodes.app).find(e => e.tag === "a" && e.textContent === "Teams");
  tookFocus.length = 0;
  on.page.location.hash = "#/admin/teams";
  await again();
  assert.deepEqual(tookFocus.map(e => [e.textContent, e["aria-current"]]), [["Teams", "page"]], "the choice that was made");
  // Catches: a button that loses the focus because what its row says changed.
  const member = role => [{ name: "blue", members: [{ key: "bo", name: "bo", role }], limits: {} }];
  on.answers.teams = member("member");
  await again();
  const remove = () => on.all(on.nodes.app).find(e => e["aria-label"] === "Remove bo from blue");
  on.page.document.activeElement = remove();
  tookFocus.length = 0;
  on.answers.teams = member("admin");
  await again();
  assert.deepEqual(tookFocus.map(e => e["aria-label"]), ["Remove bo from blue"], "the same button, whatever its row says by now");
}
// Catches: a poll that leaves the name of a new team beside another first admin than the one chosen, or another person
// beside "Add as admin"; and a name that stays after its team is made.
{
  const on = inTeams({ admin: true }, []);
  const person = (key, number) => ({ key, name: key, number, state: "approved" });
  on.answers["people/decided"] = [...on.answers["people/decided"], person("bo", "33")];
  on.page.location.hash = "#/admin/teams";
  await on.page.requests();
  await on.page.adminPage();
  const field = label => on.all(on.nodes.app).find(e => e["aria-label"] === label);
  const name = () => field("Name of the new team"), first = () => field("First admin of the new team"), added = () => field("Somebody to add to blue");
  const polled = async () => { await on.page.refresh(); await new Promise(r => setTimeout(r, 0)); };
  const fill = () => { name().value = "green"; first().value = "bo"; added().value = "bo"; on.page.document.activeElement = added(); tookFocus.length = 0; };
  fill();
  const before = first();
  on.answers["people/decided"] = [person("al", "11"), ...on.answers["people/decided"]];
  await polled();
  assert(first() !== before, "the page was drawn anew");
  assert.deepEqual([name().value, first().value, added().value], ["green", "bo", "bo"], "the name, and both choices");
  assert.deepEqual(tookFocus.map(e => e["aria-label"]), ["Somebody to add to blue"]);
  fill();
  name().value = "green";
  on.answers["people/decided"] = on.answers["people/decided"].filter(p => p.key !== "bo"); // the chosen one is gone
  await polled();
  assert(!name().value, "a name whose first admin is gone isn't kept: " + name().value);
  assert.deepEqual(tookFocus.map(e => e.id), ["adminmain"], "no focus beside a choice that was lost");
  name().value = "green";
  first().value = "al";
  on.page.document.activeElement = name();
  on.answers["teams/green"] = {};
  const teams = on.answers.teams;
  Object.defineProperty(on.answers, "teams", { configurable: true, get: () => on.sent.includes("teams/green") ? [...teams, { name: "green", members: [] }] : teams });
  await name().parent.onsubmit({});
  await new Promise(r => setTimeout(r, 0));
  assert(texts(on.nodes.app).join("|").includes("green"), "the team is shown");
  assert(!name().value, "the name of a team that is made is used up: " + name().value);
}
// Catches: the page of teams opened by address before the first answer about them: the answer draws it, also one that is
// as an earlier one.
const early = inTeams({ adminOf: ["blue"] }, [environment_("e", {})]);
early.page.location.hash = "#/admin/teams";
await early.page.adminPage(); // nothing was heard from the server yet
assert.equal(texts(early.nodes.app.children[1]).join("|"), "Teams|Reading the teams...", texts(early.nodes.app.children[1]).join("|"));
await early.page.requests();
const teamsShown = () => texts(early.nodes.app.children[1]).includes("blue");
assert(teamsShown(), texts(early.nodes.app).join("|"));
early.page.location.hash = "#/admin/settings"; // away, and back to a page that hasn't read the teams
await early.page.adminPage();
early.page.location.hash = "#/admin/teams";
early.page.state.teams = undefined; // as before the first answer, with the answer of before still in hand
await early.page.adminPage();
assert(texts(early.nodes.app).join("|").includes("Reading the teams"), texts(early.nodes.app).join("|"));
await early.page.requests();
assert(!texts(early.nodes.app).join("|").includes("Reading the teams"), texts(early.nodes.app).join("|"));
assert(teamsShown(), texts(early.nodes.app).join("|"));
// Catches: an address of an admin page that is sent to an environment instead, and "Workspace" left showing there.
const onAdmin = inTeams({ admin: true }, [environment_("sam-dev", {})]);
onAdmin.page.last = () => "sam-dev";
const went = [];
onAdmin.page.history = { replaceState: (_, __, url) => { went.push(url); onAdmin.page.location.hash = url; } };
onAdmin.page.location.hash = "#/admin/infra";
const workspaceThere = () => { onAdmin.page.$("actions").replaceChildren("Workspace"); };
workspaceThere();
await onAdmin.page.refresh();
assert.deepEqual(went, [], "no address of an environment");
assert.equal(onAdmin.nodes.app.className, "admin", "the frame of an admin page");
assert.deepEqual(onAdmin.nodes.app.children.map(e => e.tag), ["nav", "main"], "the menu of the pages and the page itself");
assert.deepEqual(onAdmin.nodes.app.children[0].children.map(e => e.textContent), ["People", "Teams", "Environments", "Shared infra", "Cluster", "Settings", "Log"]);
assert.equal(onAdmin.nodes.app.children[1].children[0].textContent, "Shared infra", "the page says which of them it is");
assert.equal(onAdmin.nodes.actions.children.length, 0, '"Workspace" goes on Admin');
assert(onAdmin.sent.includes("environments"), "the poll of the environments went as usual");
// Catches: an environment page that says "Admin" in its bar after an admin page.
onAdmin.page.last = () => undefined;
onAdmin.page.location.hash = "#/";
await onAdmin.page.refresh();
assert.equal(onAdmin.nodes.here.children.length, 0);
// Catches: the question of a terminal under the bar of Admin.
onAdmin.page.location.hash = "#/admin/settings";
workspaceThere();
await onAdmin.page.refresh();
assert.deepEqual([onAdmin.nodes.actions.children.length, onAdmin.nodes.here.children.length], [0, 2]);
onAdmin.page.location.hash = "#/terminal/" + "ABCDEFGH".padEnd(52, "2") + "/4711/laptop";
await onAdmin.page.refresh();
assert.equal(onAdmin.nodes.here.children.length, 0);
// Catches: the name and its menu back on the sign-in page, drawn by a list that was still on its way at "Sign out".
const slow = inTeams({ admin: true }, []);
let sendTeams;
const teamsThen = slow.answers.teams;
slow.answers.teams = new Promise(r => { sendTeams = r; });
const asking_ = slow.page.requests();
slow.page.state.signedOut = true; // as "Sign out" leaves it: nothing in #who, and no stamp of it
sendTeams(teamsThen);
await asking_;
assert.deepEqual(slow.nodes.who?.children || [], []);
// Catches: an answer to an older question about people drawing its list, its number and its page over a newer answer's.
{
  const two = inTeams({ admin: true, login: "ada" }, [environment_("e", {})]);
  two.page.location.hash = "#/admin/people";
  let older, newer;
  const first = new Promise(yes => { older = yes; });
  const last = new Promise(yes => { newer = yes; });
  two.answers.people = first;
  const askingOld = two.page.requests();
  two.answers.people = last;
  const askingNew = two.page.requests();
  newer([{ name: "amy", state: "waiting", since: "2026-01-02T03:04:05Z" }]);
  await askingNew;
  older([{ name: "gil", state: "waiting", since: "2026-01-02T03:04:05Z" }]);
  await askingOld;
  const shown = texts(two.nodes.app).join("|");
  assert(shown.includes("amy") && !shown.includes("gil"), shown);
  assert.equal(nameOf(two)[0], "ada, 1 notification", "the number of the newer answer stands");
}
// Catches: an answer about who is signed in that comes after signing out, drawing the page of who waits over the one
// that asks to sign in.
{
  const late = inTeams({ admin: true }, []);
  vm.runInContext(piece("async function approved(", "// \"Connect\" is for whoever") + piece("function waitingPage(", "const later ="), late.page);
  let tell;
  late.answers.me = new Promise(yes => { tell = yes; });
  const asking = late.page.approved();
  late.page.signedOut(""); // the way out is taken while the answer is on its way
  tell({ login: "bea", state: "waiting", since: "2026-01-02T03:04:05Z" });
  await new Promise(yes => setTimeout(yes, 0)); // the answer is in: what did it draw?
  const shown = texts(late.nodes.app).join("|");
  assert(shown.includes("Sign in") && !shown.includes("Waiting for approval"), shown);
  assert.deepEqual(late.nodes.who?.children || [], [], "no name comes back");
  assert.equal(await asking, false);
}

// What the menu of the name says of what waits for who looks themselves: an environment of their own that will be deleted, and a
// deploy of their own that failed. It reads only what the poll of the environments and the Jobs already brought.
const dueAt = inDays(2);
const ownEnv = (name, more) => ({ name, owner: "ada-l", team: "blue", person: "me", may: ["own"], created: inDays(-10), lastUse: inDays(-2), deleteAt: dueAt, ...more });
const ownJob = (more) => ({ id: "d1", uid: "u1", ns: "sam-dev", repo: "shop", kind: "deploy", running: false, failed: true, began: true, started: inDays(-1), by: "Ada.L", ...more });
const waitsFor = (me, envs, jobs) => { const b = inTeams(me, envs); b.answers.jobs = jobs; return b; };
const polled_ = async b => { await b.page.refresh(); await new Promise(r => setTimeout(r, 0)); }; // the poll of the people finishes after the page was drawn
const saidBy = b => Array.from(vm.runInContext("notices()", b.page), n => [n.text, n.href]);
// The same moment the band above an environment gives.
const onDate = stamp => new Date(stamp).toLocaleString("en-GB", { weekday: "short", day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
// Catches: a menu that says nothing of an environment that will be deleted, or of a deploy of your own that failed; one
// that takes the name of an owner as it stands, where the server writes it from a login in another case and with other
// characters; and one that names what waits in another order than requests, deletions, deploys.
let bn = waitsFor({ admin: true, login: "Ada.L" }, [ownEnv("mine"), ownEnv("theirs", { owner: "bea" }), ownEnv("nobodys", { owner: "" })],
  [ownJob(), ownJob({ id: "d2", repo: "orders", by: "bea" })]);
bn.answers.people = [{ key: "gi".padEnd(20, "0"), name: "gil", number: "22", state: "waiting", since: inDays(-1), team: "blue" }];
await polled_(bn);
assert.deepEqual(nameOf(bn), ["Ada.L, 3 notifications", "3"], "one of each kind, and nobody else's");
assert.deepEqual(saidBy(bn), [
  ["\u2068gil\u2069 asks to be let in for team blue", "#/admin/people"],
  [`\u2068mine\u2069 will be deleted on ${onDate(dueAt)}`, "#/ns/mine"],
  ["Deploying \u2068shop\u2069 in \u2068sam-dev\u2069 failed", "#/ns/sam-dev"]], "what the menu says, in order, and the way each leads");
bn.page.closeMenu();
const under = e => [e, ...(e.children || []).flatMap(under)];
under(bn.nodes.who).find(e => e.tag === "button").onclick();
assert.deepEqual(under(bn.nodes.who).find(e => e.id === "menu").children.filter(e => e.className === "notice" || e.tag === "p").map(e => [e.tag, e.href, e.textContent]),
  saidBy(bn).map(([text, href]) => ["a", href, text]), "the menu is a way to each, and decides nothing");
bn.page.closeMenu();
// Catches: a menu that keeps an environment whose deletion was called off, or one that is gone.
bn.answers.environments = [ownEnv("mine", { deleteAt: "" })]; // "Extend", and the server gives no date any more
await polled_(bn);
assert.deepEqual(saidBy(bn).map(n => n[1]), ["#/admin/people", "#/ns/sam-dev"], "an extended one is gone at the next poll");
bn.answers.environments = [];
await polled_(bn);
assert.deepEqual(nameOf(bn), ["Ada.L, 2 notifications", "2"], "and a deleted one");
// Catches: a number that counts a cancelled deploy, a removal, a removal that came after the deploy, one that runs again,
// one that a later deploy followed, or one that somebody else started.
for (const [jobs, shown] of [[[], false], [[ownJob()], true], [[ownJob({ cancelled: true, cancelledBy: "ada-l" })], false],
  [[ownJob({ kind: "destroy", reason: "a finalizer holds it" })], false], [[ownJob(), ownJob({ id: "d3", kind: "destroy", failed: true, reason: "a finalizer holds it" })], false],
  [[ownJob(), ownJob({ id: "d2", running: true, failed: false })], false],
  [[ownJob(), ownJob({ id: "d2", failed: false })], false], [[ownJob({ by: "bea" })], false], [[ownJob({ by: "ADA.L" })], true],
  [[ownJob({ by: "ada-l" })], false], [[ownJob(), ownJob({ id: "d2", ns: "other", failed: false })], true]]) {
  bn.answers.jobs = jobs;
  await polled_(bn);
  assert.equal(saidBy(bn).some(n => n[0].includes("Deploying")), shown, JSON.stringify(jobs));
}
// Catches: a number only for who may decide a request, so who looks at their own environments hears nothing of them; and
// a menu that asks the server after people, or about the environments again, to fill itself.
const member = waitsFor({ login: "Ada.L" }, [ownEnv("mine")], [ownJob()]);
await polled_(member);
assert.deepEqual([member.sent, nameOf(member)], [["environments", "jobs"], ["Ada.L, 2 notifications", "2"]], "the number of a member, with nothing asked for it");
member.page.location.hash = "#/admin/people";
await polled_(member);
assert.deepEqual(nameOf(member), ["Ada.L, 2 notifications", "2"], "the number holds on a page of Admin, where these two are read too");
// Catches: a number, or a line that the list can't be read, before the environments and the Jobs were read: on the
// page of `ploceus login`, which reads neither, or while the server can't give the Jobs; and one that never comes after.
for (const [envs, jobs, label] of [[[ownEnv("mine")], [ownJob()], "Ada.L, 2 notifications"], [[], [], "Ada.L"]]) {
  const fresh_ = waitsFor({ login: "Ada.L" }, envs, jobs);
  Object.assign(fresh_.page.state, { envs: [], polled: false }); // as the page starts
  fresh_.page.location.hash = "#/terminal/x";
  await polled_(fresh_);
  assert.deepEqual(nameOf(fresh_), ["Ada.L", ""], "the page of ploceus login");
  fresh_.page.location.hash = "";
  fresh_.answers.jobs = Promise.reject(new Error("the server can't say"));
  await assert.rejects(fresh_.page.refresh(), /can't say/);
  fresh_.page.drawWho();
  assert.deepEqual(nameOf(fresh_), ["Ada.L", ""], "the Jobs were never read");
  fresh_.answers.jobs = jobs;
  await polled_(fresh_);
  assert.equal(nameOf(fresh_)[0], label, "the number comes with the first poll");
}
// Catches: who waits hidden until a poll, and their number left standing once nothing is known to wait.
const unread_ = waitsFor({ admin: true, login: "Ada.L" }, [], []);
Object.assign(unread_.page.state, { polled: false });
unread_.page.location.hash = "#/terminal/x";
unread_.answers.people = [{ key: "gi".padEnd(20, "0"), name: "gil", number: "22", state: "waiting", since: inDays(-1), team: "blue" }];
await polled_(unread_);
assert.deepEqual(nameOf(unread_), ["Ada.L, 1 notification", "1"]);
unread_.answers.people = [];
await polled_(unread_);
assert.deepEqual(nameOf(unread_), ["Ada.L", ""]);
// Catches: a menu that says the list of who waits can't be read while it is only on its way, as on every ordinary load.
const slow_ = waitsFor({ admin: true, login: "Ada.L" }, [], []);
Object.assign(slow_.page.state, { polled: false });
let sendPeople;
slow_.answers.people = new Promise(r => { sendPeople = r; });
await polled_(slow_);
const linesOf = b => { b.page.closeMenu(); under(b.nodes.who).find(e => e.tag === "button").onclick(); const said = under(b.nodes.who).find(e => e.id === "menu").children.filter(e => e.tag === "p").map(e => e.textContent); b.page.closeMenu(); return said; };
assert.deepEqual([nameOf(slow_), linesOf(slow_)], [["Ada.L", ""], []], "the list is still on its way");
sendPeople([]);
await new Promise(r => setTimeout(r, 0));
assert.deepEqual([nameOf(slow_), linesOf(slow_)], [["Ada.L", ""], []], "and nobody waits, with no line about it");
// Catches: a list that can't be read and is only said at the next poll, as it fails after the environments came.
const failed_ = waitsFor({ admin: true, login: "Ada.L" }, [], []);
let failPeople;
failed_.answers.people = new Promise((_, r) => { failPeople = r; });
await polled_(failed_);
failPeople(new Error("no answer"));
await new Promise(r => setTimeout(r, 0));
assert.deepEqual([nameOf(failed_), linesOf(failed_)], [["Ada.L", ""], ["Who waits can't be read yet."]]);
// Catches: a line that the list can't be read before the environments and the Jobs were read.
const early_ = waitsFor({ admin: true, login: "Ada.L" }, [], []);
Object.assign(early_.page.state, { polled: false, unheard: "no answer" });
early_.page.drawWho();
assert.deepEqual(linesOf(early_), []);
// Catches: a name or a number on a page of your own machine, which knows nobody and has no server that could decide anything.
const laptop = waitsFor({ login: "Ada.L" }, [ownEnv("mine")], [ownJob()]);
laptop.page.state.cluster = false;
await polled_(laptop);
assert.deepEqual([laptop.sent, laptop.nodes.who?.children.length || 0, laptop.nodes.connecting.children.map(e => e.textContent)], [["environments", "jobs"], 0, ["Connect"]]);

// Catches: a head or an empty environment drawn anew by every poll, as times change all the time, so that an open choice
// of environments closes by itself.
const moving = lastUse => ({ name: "a", may: ["own"], lastUse, goes: lastUse, memoryGi: lastUse.length });
Object.assign(rights.state, { cluster: true, jobs: [], items: [], envs: [moving("x")], view: { workloads: [], repos: {}, deploys: {}, times: {}, infra: { version: "", components: [] } } });
rights.route = () => ({ key: "" });
delete spot.nshead.dataset.stamp;
rights.detail.shown = "";
rights.drawHead("a");
rights.detail("a");
const head_ = spot.nshead.children, empty_ = spot.detail.children;
rights.state.envs = [moving("xy")];
rights.drawHead("a");
rights.detail("a");
assert.deepEqual([spot.nshead.children === head_, spot.detail.children === empty_], [true, true]);

// Catches: an environment left with half its head and its buttons when you come back from an admin page.
rights.route = () => ({ page: "admin", ns: "settings" });
rights.adminPage();
assert.deepEqual([spot.nshead.children.length, spot.actions.children.length, "stamp" in spot.nshead.dataset, "stamp" in spot.actions.dataset],
  [0, 0, false, false], "nothing of the environment is left in the head");
rights.route = () => ({ key: "" });
rights.drawHead("a");
rights.drawActions("a");
assert(spot.nshead.children.length && spot.actions.children.length, "the whole environment is drawn again: " + [...texts(spot.nshead), ...texts(spot.actions)].join("|"));

// Catches: a line of the menu without its panel, and the panel of who waits come back.
const html = read("../internal/ui/static/index.html");
const named = [...app.matchAll(/panelLine\("(\w+)"/g)].map(m => m[1]);
assert.deepEqual(named, ["connect"]);
assert.deepEqual(named.filter(n => typeof vm.runInContext("panels", model)[n] !== "function"), []);
assert(!named.includes("waiting") && !/id="asking"/.test(html), "who waits is a page of Admin now, and opens no panel");
// Catches: the window that the panel took the place of, left in the page or in the code that drew it.
assert(!/id="sheet"/.test(html) && !/\$\("sheet"\)/.test(app), "the deploy window is gone, and the panel is the one place");
// Catches: a button in the bar beside the name for what its menu has, and the name somewhere else than at the end.
const bar_ = html.slice(html.indexOf('<header id="bar">'), html.indexOf("</header>"));
assert(!/data-panel|<nav|<button|id="bell"/.test(bar_), bar_);
assert.deepEqual(["nshead", "actions", "connecting", "who"].sort((a, b) => bar_.indexOf(`id="${a}"`) - bar_.indexOf(`id="${b}"`)), ["nshead", "actions", "connecting", "who"], "the choice, \"Workspace\", \"Connect\", the name");
assert(!named.includes("settings") && !/id="setting"/.test(html), "the panel of settings is gone with its button");
assert(/<div id="here"><\/div>/.test(html), "the bar has a place for where you are");
// Catches: a name in the middle of a bar without "Workspace", such as that of an admin page, or away from it where it stands.
assert(/#who\{[^}]*margin-left:auto\}/.test(read("../internal/ui/static/style.css")) && read("../internal/ui/static/style.css").includes("#actions:not(:empty)~#connecting,#actions:not(:empty)~#who,#connecting:not(:empty)~#who{margin-left:0}"));
// Catches: an admin page with no height of its own to scroll in, or a menu of the pages that stands beside the contents
// where there is no room for it.
const css = read("../internal/ui/static/style.css");
assert(/\.page\{height:100%;overflow:auto/.test(css), "the page scrolls by itself");
assert(/#app\.admin\{display:grid/.test(css) && /\.pages\{/.test(css), "the menu of the pages stands beside them");
const narrow = css.slice(css.indexOf("@media(max-width:860px)"));
assert(/#app\.admin\{display:block/.test(narrow) && /\.pages\{display:flex;flex-wrap:wrap/.test(narrow), "under 860px the menu stands above, in a row that wraps");
// Catches: the page of the cluster going sideways from 360px, and a row that keeps its numbers beside its name and
// without their word under 700px.
assert(/\.cluster\{[^}]*min-width:0/.test(css) && /\.cluster \.row\{[^}]*grid-template-columns:minmax\(0,1fr\) auto/.test(css), "a row gives way, not the page");
assert(/\.cluster \.row \.name\{[^}]*overflow-wrap:anywhere/.test(css) && /\.cluster \.cell\{[^}]*overflow-wrap:anywhere/.test(css), "a long name or number breaks where it has to");
const under700 = css.slice(css.indexOf("@media(max-width:699px)"));
assert(under700.startsWith("@media(max-width:699px){.page.admin .cluster .row{grid-template-columns:minmax(0,1fr)}"), "under 700px the numbers go under their name");
assert(/\.cluster \.cell \.word\{display:none;/.test(css) && /\.cluster \.cell \.word\{display:inline\}/.test(under700), "and every number carries its word there");
assert(/\.cluster \.head\{display:none\}/.test(under700), "the words above the groups go with the columns they name");
// Catches: the notice under the name, whose lines have no room between them, whose long name is cut off instead of
// broken, and whose menu is as wide as the one line it was made for.
const notice = css.match(/#menu \.notice\{([^}]*)\}/)?.[1] || "";
assert(/white-space:normal/.test(notice) && /line-height:1\.35/.test(notice) && /padding:/.test(notice) && /overflow-wrap:anywhere/.test(notice), "the lines of a notice have room between them and a long name is broken: " + notice);
assert(/#menu:has\(\.notice\)\{width:min\(\d+px,calc\(100vw - \d+px\)\)\}/.test(css), "the menu of a notice takes the room there is");
// Catches: a line of the server's own that looks clickable, or is set in the small type of a note instead of the type of
// the other lines.
assert(/#menu p:not\(\.notice\)\{/.test(css) && !/#menu p\{/.test(css), "a line of the server is set like the other lines, not like a note");
assert(/#menu\{[^}]*right:0[^}]*min-width:2\d\dpx[^}]*max-width:min\(\d+px,calc\(100vw - \d+px\)\)/.test(css), "and stands no past the edge of the screen");
// Catches: the choice of the environment hanging at the right edge of its button, its list not scrolling by itself with
// the way to a new environment inside what scrolls, its rows without room to press, a long name pushed out of the row
// instead of cut off, or a list that stands there without gliding in.
const choice_ = css.match(/#menu\.choices\{([^}]*)\}/)?.[1] || "";
assert(/left:0/.test(choice_) && /right:auto/.test(choice_), "the list hangs at the left edge of its button: " + choice_);
assert(/;width:max-content;min-width:min\(max\(2\d\dpx,100%\),\d+px,calc\(100vw - \d+px\)\)/.test(choice_), "and is at least as wide as the button, but never wider than the screen: " + choice_);
assert(/#nshead \.menuwrap\{min-width:0\}/.test(css), "nor is what the button stands in, however long the name");
assert(/overflow:hidden/.test(choice_), "and what doesn't fit scrolls inside it: " + choice_);
assert(!/\btop:|\bbottom:/.test(choice_), "and it opens under its button, as the other menus, never over it");
assert(/opacity:0[^}]*translateY\(-\d+px\)[^}]*transition:opacity \.12s,transform \.12s/.test(choice_), "it opens with a transition of opacity and a few pixels: " + choice_);
assert(/#menu\.choices\.open\{opacity:1;transform:none\}/.test(css), "and stands whole once it is open");
assert(/@media\(prefers-reduced-motion:reduce\)\{\*\{animation:none!important;transition:none!important\}\}/.test(css), "the rule that is there turns that off");
assert(/#menu\.choices \.options\{[^}]*flex:0 1 auto;[^}]*overflow:auto/.test(css), "the list is as high as its rows, gets less where there is no room, and scrolls by itself: a basis of 0 leaves no row to see");
assert(/#menu\.choices>button\{flex:none;[^}]*margin:/.test(css), "and the way to a new environment keeps its height above it");
// Catches: the list of "Share with" cut off by its window.
assert(/#dialog #menu\.choices\{position:static/.test(css));
// Catches: the version at rest and the field that changes it standing in places of different size, a width that the
// name or the weight of the text decides, or a long branch name broken over lines instead of cut off.
const rules_ = [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)].map(m => [m[1].replace(/\/\*[\s\S]*?\*\//g, "").trim().split(","), m[2]]);
const given_ = (selector, property) => rules_.filter(([to]) => to.includes(selector))
  .flatMap(([, body]) => body.split(";").map(d => d.split(":")).filter(([p]) => p.trim() === property).map(([, v]) => v.trim()));
const [atRest_, inField_] = ["#drawer .chosen .branch", "#drawer .chosen label input"].map(selector =>
  Object.fromEntries(["width", "max-width", "min-width", "flex", "flex-basis"].map(p => [p, given_(selector, p).join()])));
assert(/^\d+(px|rem)$/.test(atRest_.width), "the branch has a width of its own, not one of its font or its content: " + atRest_.width);
assert(JSON.stringify(atRest_) === JSON.stringify(inField_), "the field is as wide as the button it replaces: " + JSON.stringify([atRest_, inField_]));
assert(atRest_["max-width"] === "100%" && atRest_["min-width"] === "0", "and both give way in a narrow panel: " + JSON.stringify(atRest_));
assert(given_("#drawer .chosen", "grid-template-columns").join() === "minmax(0,1fr)" && given_("#drawer .chosen label", "max-width").join() === "100%",
  "nor does what they stand in grow wider than the row for them");
const high_ = re => (css.match(re)?.[1] || "").match(/min-height:(\d+px)/)?.[1];
assert(high_(/(?<![\w.])button\{([^}]*)\}/) === high_(/(?<![\w.])input,select\{([^}]*)\}/), "and as high, from the same height of a control");
const cut_ = css.match(/#drawer \.chosen \.branch span\{([^}]*)\}/)?.[1] || "";
assert(/overflow:hidden/.test(cut_) && /text-overflow:ellipsis/.test(cut_) && /white-space:nowrap/.test(cut_) && /min-width:0/.test(cut_), "a long name is cut off with an ellipsis: " + cut_);
// Catches: a disabled field that can't be read: everybody reads the times in them.
const light = name => { const hex = css.match(new RegExp(`--${name}:(#\\w{6})`))[1];
  return [1, 3, 5].map(i => parseInt(hex.slice(i, i + 2), 16) / 255).map(c => c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4).reduce((all, c, i) => all + c * [0.2126, 0.7152, 0.0722][i], 0); };
const disabled = css.match(/(?<![\w.])input:disabled\{([^}]*)\}/)[1];
assert(/color:var\(--soft\)/.test(disabled) && /opacity:1/.test(disabled), disabled);
// Catches: a field that is off and looks as one that is on, or whose dimmed ground takes its text away.
const grounds = [css.match(/(?<![\w.])input,select\{([^}]*)\}/)[1], disabled].map(body => body.match(/background:var\(--(\w+)\)/)?.[1]);
assert(grounds[1] && grounds[1] !== grounds[0], "a ground of its own: " + grounds);
assert((light("soft") + 0.05) / (light(grounds[1]) + 0.05) >= 4.5);
assert(/border-color:transparent/.test(disabled) && /cursor:not-allowed/.test(disabled) && css.includes("select:disabled,input:disabled{"), disabled);
assert(css.includes("input[type=checkbox]:disabled,input[type=radio]:disabled{opacity:.5}") && /label\.check:has\(input:disabled\)[^{]*\{color:var\(--soft\);cursor:not-allowed\}/.test(css), "a box that is off, with its words");
const row_ = css.match(/#menu\.choices \.row\{([^}]*)\}/)?.[1] || "";
assert(/min-height:38px/.test(row_), "a row has room to press: " + row_);
assert(/#menu\.choices \.options\{[^}]*gap:0;/.test(css), "the rows stand against each other: the options of the deploy dialog have a gap of their own");
assert(/#menu\.choices \.options\{[^}]*outline-offset:-2px/.test(css), "the ring of the focused list is drawn inside it: outside, the menu cuts it off");
assert(/#menu\.choices \.note\{[^}]*white-space:nowrap/.test(css), "a note stays on one line");
assert(/#menu\.choices \.name\{[^}]*text-overflow:ellipsis[^}]*white-space:nowrap/.test(css), "a long name is cut off in the row");
assert(/#menu\.choices \.tick\{[^}]*width:\d+px[^}]*color:var\(--accent\)/.test(css), "the tick has its room and the colour of the page");
assert(/#menu\.choices \.row\.on\{background:var\(--sel\)\}/.test(css), "the row the arrows stand on is to see, in the colour of the page");
assert(/#nshead \.choice\{[^}]*font-weight:600/.test(css), "the choice of the environment is the head of the page it stands in");
assert(/#nshead \.choice\{[^}]*max-width:min\(\d+px,100%\)[^}]*overflow:hidden/.test(css), "a name longer than the head is cut off there, not pushed past it");
assert(/\.choice::after\{content:""[^}]*border-right[^}]*border-bottom/.test(css), "the button has a chevron of its own, not a picture of one");
// Catches: a button in the bar that opens what is a page of Admin now, and one that is left without its panel.
assert(!named.includes("teams") && !named.includes("log"), "the teams and the log open no panel");
assert(!/id="(teaming|logging)"/.test(html), html);
// Catches: a demo that makes an environment whose name ends another one, or refuses one that only ends like another.
const make = async (name, body) => (await fetch("/api/environments/" + name, { method: "POST", body: JSON.stringify({ action: "create", ...body }) })).ok;
assert.deepEqual([await make("dev", { owner: "sam" }), await make("x-sam-dev", { team: "blue" }), await make("samdev", { owner: "sam" }), await make("sam-dev", { owner: "sam" })], [false, false, true, true]);
// The actions of an environment in the panel Workspace, by app.js itself: the panel, its windows, the poll and Escape.
const workspaceOf = ({ cluster = true, envs, items = [], teams = [{ name: "blue", members: [{ key: "o", name: "olga" }, { key: "t", name: "tom" }] }], asleep = false } = {}) => {
  const sent = [], told = [], heard = [], nodes = {}, refused = {}, held = {}, answered = {}, views = {};
  const page = vm.createContext({ redrawConnect: () => {},
    state: { cluster, me: {}, items, envs, view: { repos: {}, workloads: [{ kind: "Deployment", name: "web", wanted: asleep ? 0 : 1, asleep }] } },
    known: () => [], el: element, icon: name => element("svg", { name }), dot: () => "", guarded: f => f, fail: e => e && told.push(e.message), setTimeout: () => 0, innerWidth: 800, innerHeight: 600,
    button: (textContent, _, onclick, props = {}) => Object.assign(element("button", { textContent, ...props }), { onclick }),
    searchBox: () => element("div"), drawPage: () => {}, drawActions: () => {}, drawHead: () => {}, drawTrouble: () => {}, drawEnding: () => {}, drawWake: () => {}, drawTree: () => {},
    detail: Object.assign(() => {}, { shown: "" }), route: () => ({ ns: "sam-dev" }),
    // A menu stands where it was put, in the window.
    nsPath: ns => "environments/" + ns,
    $: id => id === "menu" ? beneath(nodes.dialog || element("div")).find(e => e.id === "menu") || null : nodes[id] ||= Object.assign(element("div"), { dataset: {}, closing: [],
      showModal() { this.open = true; }, addEventListener(what, at) { if (what === "close") this.closing.push(at); },
      close() { if (!this.open) return; this.open = false; for (const at of this.closing.splice(0)) at(); } }),
    document: { addEventListener: (what, at) => heard.push([what, at]), activeElement: null, body: { classList: { toggle() {} } }, querySelectorAll: () => [] },
    api: async path => {
      if (path === "teams") { if (typeof teams === "function") return teams(); return teams; }
      if (views[path]) return views[path]();
      if (path === "catalog") return items;
      return path === "environments" ? page.state.envs : [];
    },
    act: async (ns, body) => {
      sent.push([ns, body]);
      if (held[body.action]) await new Promise(yes => { held[body.action] = { yes }; });
      if (refused[body.action]) throw Object.assign(new Error(refused[body.action]), { status: refused.status || 400 });
      if (body.action === "sleep") page.state.view.workloads[0] = { kind: "Deployment", name: "web", wanted: 0, asleep: true };
      if (body.action === "clean") page.state.envs = page.state.envs.map(e => e.name === ns ? { ...e, cleanup: "cleaning", closed: true } : e);
      return answered[body.action] || {};
    },
    refresh: async () => page.drawWorkspace(),
  });
  vm.runInContext(keeps + saying + piece("const guarded", "// Nothing of Admin") + piece("const later =", "function route(") + piece("const isAdmin", "async function requests(") + piece("/* Model", "/* Namespace page */") +
    piece("/* Namespace page */", "function drawActions(") + piece("/* The catalog, and what it can go into", "/* Small dialogs */") + piece("function dialog(", "function destroyDialog(") + piece("function deleteDialog(", "// From an answer") +
    piece("// From an answer about other environments", "// It names what is there now") + piece("// The window \"Share\"", "const rule") + piece("let menuButton", "/* Detail panel */") +
    piece("/* A choice the page makes itself", "// An environment that the server may not") + piece("let opener", "  connect() {") + "};" +
    piece("let tipOf = null", "function cantExpireTag(") + piece('document.addEventListener("keydown"', "window.onhashchange"), page);
  // What is seen and pressed is the window while one is open, else the panel.
  const drawer = () => page.$("drawer"), dialog_ = () => page.$("dialog"), top = () => dialog_().open ? dialog_() : drawer(), all = () => beneath(top());
  const visible = e => { for (; e && e !== top(); e = e.parent) if (e.hidden) return false; return true; };
  const shownAll = () => all().filter(visible);
  const says = () => shownAll().flatMap(e => [e.textContent, ...e.children.filter(c => typeof c === "string")]).filter(Boolean).join("|");
  const find = label => shownAll().find(e => e.tag === "button" && e.textContent === label);
  const later_ = () => new Promise(r => setTimeout(r, 0));
  const press = async label => { const b = find(label); assert(b, label + " isn't there: " + says()); await b.onclick({ currentTarget: b }); await later_(); };
  const row = () => beneath(drawer()).find(e => e.className === "actions").children.map(b => b.textContent);
  const form = () => shownAll().find(e => e.tag === "form");
  const input = name => shownAll().find(e => e.tag === "input" && e.name === name);
  const type = (name, value) => { input(name).value = value; input(name).oninput?.(); };
  const tick = on => { const box = input("persistent"); box.checked = on; box.onchange?.(); };
  const save = async () => { await form().onsubmit({ preventDefault() {} }); await later_(); };
  // The listener of the page, and then what the browser does with Escape in an open window, unless the page took it.
  const escape = () => {
    let taken = false;
    heard.filter(([what]) => what === "keydown").at(-1)[1]({ key: "Escape", preventDefault: () => { taken = true; } });
    if (!taken) dialog_().close();
  };
  const open = async name => { page.openWorkspace(name || "sam-dev"); await later_(); };
  const actions = () => sent.map(([, body]) => body.action);
  return { page, sent, told, refused, held, answered, views, drawer, dialog: dialog_, says, row, find, press, form, input, type, tick, save, escape, open, actions, later_, shownAll };
};
const own_ = (more = {}) => ({ name: "sam-dev", team: "blue", person: "o", may: ["change", "own", "times"], times: { own: { sleepAfter: "4h" }, policy: { sleepAfter: "8h", deleteAfter: "7d" } }, ...more });
const everyAction = ["Sleep settings", "Share", "Redeploy", "Delete environment"];

// Catches: "Save" with nothing changed sending "times", which counts as use; a window that stays, or one that leaves the
// focus anywhere but on the button of its action.
let ws_ = workspaceOf({ envs: [own_()] });
await ws_.open();
assert.deepEqual(ws_.row(), everyAction);
await ws_.press("Sleep settings");
assert(ws_.dialog().open && ws_.form() && ws_.says().startsWith("Sleep settings of sam-dev|") && ws_.row().length === 4, "a window over the panel: " + ws_.says());
assert.equal(tookFocus.at(-1), ws_.find("Cancel"), "the window that was read has the focus on its way out");
tookFocus.length = 0;
await ws_.save();
assert.deepEqual(ws_.sent, []);
assert(!ws_.dialog().open && tookFocus.at(-1) === ws_.find("Sleep settings"), ws_.says());

// Catches: the box off with "unpersist" first, so that it sleeps by the old times in between.
ws_ = workspaceOf({ envs: [own_({ persistent: true })] });
await ws_.open();
await ws_.press("Sleep settings");
ws_.tick(false);
ws_.type("sleepAfter", "2h");
await ws_.save();
assert.deepEqual(ws_.actions(), ["times", "unpersist"]);
assert.equal(JSON.stringify(ws_.sent[0][1]), '{"action":"times","sleepAfter":"2h","shown":{"sleepAfter":"4h"}}');

// Catches: a form that doesn't say the times are saved when "unpersist" fails after them, or that sends them again.
ws_ = workspaceOf({ envs: [own_({ persistent: true })] });
ws_.refused.unpersist = "no room.";
await ws_.open();
await ws_.press("Sleep settings");
ws_.tick(false);
ws_.type("sleepAfter", "2h");
await ws_.save();
assert(ws_.form() && ws_.says().includes("The times are saved. It is still persistent: no room.|"), ws_.says());
delete ws_.refused.unpersist;
ws_.sent.length = 0;
await ws_.save();
assert.deepEqual(ws_.actions(), ["unpersist"]);
assert(!ws_.dialog().open, ws_.says());

// Catches: "Save" that goes by what held when the form opened: a box left ticked that sends nothing although it isn't
// persistent any more, or times saved without a word that it is persistent by now.
for (const [was, ticked, said, then] of [
  [true, true, "it isn't persistent any more meanwhile. Another \"Save\" makes it persistent", ["persist"]],
  [false, false, "it was made persistent meanwhile. Another \"Save\" makes it not persistent", ["times", "unpersist"]],
]) {
  ws_ = workspaceOf({ envs: [own_({ persistent: was })] });
  await ws_.open();
  await ws_.press("Sleep settings");
  ws_.tick(ticked);
  if (!ticked) ws_.type("sleepAfter", "2h");
  ws_.page.state.envs = [own_({ persistent: !was })];
  ws_.page.drawWorkspace();
  await ws_.save();
  assert.deepEqual(ws_.sent, [], said);
  assert(ws_.form() && ws_.says().includes("Nothing was saved: " + said), ws_.says());
  await ws_.save();
  assert.deepEqual(ws_.actions(), then);
  assert(!ws_.dialog().open, ws_.says());
}

// Catches: times that can be typed while the box is on, or that go along with "persist"; and a time at which a
// persistent one would sleep.
ws_ = workspaceOf({ envs: [own_()] });
await ws_.open();
await ws_.press("Sleep settings");
assert(!ws_.input("sleepAfter").disabled && ws_.says().includes("at the earliest"), ws_.says());
ws_.type("sleepAfter", "2h");
ws_.tick(true);
assert(ws_.input("sleepAfter").disabled && ws_.input("deleteAfter").disabled && !ws_.says().includes("at the earliest"), ws_.says());
ws_.tick(false);
assert(!ws_.input("sleepAfter").disabled && ws_.says().includes("at the earliest"), ws_.says());
ws_.tick(true);
await ws_.save();
assert.deepEqual(ws_.actions(), ["persist"]);

// Catches: a member who may only look with no button, an empty field or a "Save"; fields that aren't disabled, or that
// send something; and "team" said for one without a team.
const holds = more => own_({ may: [], times: undefined, sleepAfter: "8h", deleteAfter: "never", ...more });
for (const [team, only] of [["blue", "Only an admin of the team can change this."], [undefined, "Only a global admin can change this."]]) {
  ws_ = workspaceOf({ envs: [holds({ team })] });
  await ws_.open();
  assert.deepEqual(ws_.row(), ["Sleep settings"]);
  await ws_.press("Sleep settings");
  assert.deepEqual(["sleepAfter", "deleteAfter"].map(n => [ws_.input(n).value, ws_.input(n).disabled]), [["8h", true], ["never", true]]);
  assert(ws_.input("persistent").disabled && !ws_.find("Save") && !ws_.find("Cancel") && ws_.find("Close") && !ws_.find("Sleep now"), ws_.says());
  assert(ws_.says().includes(`|${only}`) && !ws_.says().includes("Sleeps after") && !ws_.says().includes("Never deleted by"), ws_.says());
  await ws_.save();
  assert.deepEqual(ws_.sent, []);
  await ws_.press("Close");
  assert(!ws_.dialog().open && tookFocus.at(-1) === ws_.find("Sleep settings"), ws_.says());
}

// Catches: who has only "change" without "Sleep now", or with "Save"; "Sleep now" that also saves.
ws_ = workspaceOf({ envs: [holds({ may: ["change"] })] });
await ws_.open();
await ws_.press("Sleep settings");
assert(ws_.find("Sleep now") && !ws_.find("Save") && ws_.input("sleepAfter").disabled && ws_.input("persistent").disabled, ws_.says());
await ws_.press("Sleep now");
assert.deepEqual(ws_.actions(), ["sleep"]);
assert(!ws_.dialog().open && ws_.row().join() === "Sleep settings", ws_.says());

// Catches: an empty field that doesn't say what the policy gives, and a persistent one with times that can be typed.
ws_ = workspaceOf({ envs: [own_()] });
await ws_.open();
await ws_.press("Sleep settings");
assert.deepEqual(["sleepAfter", "deleteAfter"].map(n => [ws_.input(n).value, ws_.input(n).placeholder]), [["4h", "8h, by the policy"], ["", "7d, by the policy"]]);
ws_ = workspaceOf({ envs: [own_({ persistent: true })] });
await ws_.open();
await ws_.press("Sleep settings");
assert(ws_.input("sleepAfter").disabled && ws_.input("deleteAfter").disabled && !ws_.input("persistent").disabled, ws_.says());

// Catches: a laptop that offers times nobody can save, or that doesn't say what sets them, or loses its box.
ws_ = workspaceOf({ cluster: false, envs: [{ name: "sam-dev", sleepAfter: "8h", deleteAfter: "7d" }] });
await ws_.open();
await ws_.press("Sleep settings");
assert.deepEqual(["sleepAfter", "deleteAfter"].map(n => [ws_.input(n).value, ws_.input(n).disabled]), [["8h", true], ["7d", true]]);
assert(ws_.find("Sleep now") && ws_.find("Save") && !ws_.input("persistent").disabled && ws_.says().includes("The policy says this: ploceus policy set."), ws_.says());
await ws_.save();
assert.deepEqual(ws_.sent, []);
await ws_.press("Sleep settings");
ws_.tick(true);
await ws_.save();
assert.deepEqual(ws_.actions(), ["persist"]);

// Catches: an environment that can't expire without a word of it; "Extend" for who may not change it, with "noExtend" or
// an announced date; a window that keeps what held before "Extend"; and a refusal of it that closes the window.
const stuck = more => own_({ cantExpire: "it has no record of its last use", ...more });
for (const [more, offered] of [[{}, true], [{ may: ["times"] }, false], [{ noExtend: true }, false], [{ deleteAt: "2099-01-01T00:00:00Z" }, false]]) {
  ws_ = workspaceOf({ envs: [stuck(more)] });
  await ws_.open();
  await ws_.press("Sleep settings");
  assert.equal(!!ws_.find("Extend"), offered, JSON.stringify(more) + ws_.says());
  assert(ws_.says().includes("Can't expire: it has no record of its last use.") && ws_.says().split("Can't expire").length === 2, ws_.says());
}
ws_ = workspaceOf({ envs: [stuck()] });
await ws_.open();
await ws_.press("Sleep settings");
ws_.refused.extend = "no key";
await ws_.press("Extend");
assert(ws_.dialog().open && ws_.shownAll().some(e => e.role === "alert" && e.textContent === "no key"), ws_.says());
delete ws_.refused.extend;
ws_.page.refresh = async () => { ws_.page.state.envs = [own_({ times: { own: { sleepAfter: "6h" }, policy: {} } })]; };
await ws_.press("Extend");
await ws_.later_();
assert(ws_.dialog().open && !ws_.says().includes("Can't expire") && ws_.input("sleepAfter").value === "6h", ws_.says());
assert.deepEqual(ws_.actions(), ["extend", "extend"]);

// Catches: "Share" for one without an owner; none for one that is shared while the team has nobody else, who then can't be
// taken back; one that stands for nobody; and a button that goes, or a window without a word, when the team can't be read.
const alone = [{ name: "blue", members: [{ key: "o", name: "olga" }] }];
for (const [env, teams, offered] of [[own_({ person: undefined }), undefined, false], [own_({ shared: [{ key: "s", name: "sal" }] }), alone, true], [own_(), alone, false],
  [own_(), () => new Promise(() => {}), true], [own_(), () => { throw new Error("away"); }, true]]) {
  ws_ = workspaceOf({ envs: [env], ...(teams && { teams }) });
  await ws_.open();
  assert.equal(ws_.row().includes("Share"), offered, ws_.says());
}
await ws_.press("Share");
assert(ws_.says().includes("Who it is shared with can't be read: away"), ws_.says());

// Catches: a window that stands empty while its answer is on the way, or that has no way out then.
ws_ = workspaceOf({ envs: [own_()], teams: () => new Promise(() => {}) });
await ws_.open();
await ws_.press("Share");
assert.equal(ws_.says(), "Share sam-dev|Reading who is in the team.|Close");
await ws_.press("Close");
await ws_.press("Sleep settings");
assert.equal(ws_.says(), "Sleep settings of sam-dev|Reading what holds now.|Close");

// Catches: the focus on nothing after "Take back" drew its button away, or after closing when the button of the window
// is gone.
ws_ = workspaceOf({ envs: [own_({ shared: [{ key: "t", name: "tom" }] })], teams: [{ name: "blue", members: [{ key: "o", name: "olga" }] }] });
await ws_.open();
await ws_.press("Share");
await ws_.press("Take back");
ws_.page.api = async path => path === "teams" ? [{ name: "blue", members: [{ key: "o", name: "olga" }] }] : [own_()];
ws_.page.state.envs = [own_()]; // nobody is left to share with, so the button goes with the answer
tookFocus.length = 0;
await ws_.shownAll().find(e => e.tag === "button" && e.textContent === "Take back" && e.className === "danger").onclick({});
assert(ws_.dialog().open && tookFocus.at(-1) === ws_.find("Close"), ws_.says());
assert.deepEqual(ws_.row(), ["Sleep settings", "Redeploy", "Delete environment"]);
await ws_.press("Close");
assert.equal(tookFocus.at(-1), ws_.drawer(), "the panel, when the button is gone");

// Catches: the button "Workspace" without the name that the band looks for, so that "Extend" leaves the focus nowhere.
{
  const spots = {}, button_ = (textContent, _, onclick, props = {}) => Object.assign(element("button", { textContent, ...props }), { onclick });
  const page = vm.createContext({ redrawConnect: () => {}, state: { envs: [{ name: "a", deleteAt: "2099-01-01T00:00:00Z" }] }, el: element, button: button_, guarded: f => f, act: async () => {}, refresh: async () => {},
    $: id => spots[id] ||= Object.assign(element("div"), { dataset: {} }), works: () => true, opens: () => false, may: () => true, shut: () => false, later: () => "", go: () => {}, openWorkspace: () => {}, document: { activeElement: null } });
  vm.runInContext(piece("const deployButton", "const last =") + piece("function drawActions", "/* The wake band"), page);
  page.drawActions("a");
  assert.equal(spots.actions.children[0].id, "workspace");
  spots.workspace = spots.actions.children[0];
  page.drawEnding("a");
  tookFocus.length = 0;
  await beneath(spots.ending).find(e => e.tag === "button" && e.textContent === "Extend").onclick();
  assert.deepEqual(tookFocus, [spots.workspace]);
}

// Catches: the band there for another environment that will be deleted, with a button to it, or gone for the one on screen.
{
  const spot_ = Object.assign(element("div"), { dataset: {} }), soon = "2099-01-01T00:00:00Z";
  const page = vm.createContext({ state: { envs: [{ name: "a" }, { name: "other", deleteAt: soon }] }, el: element, guarded: f => f, mine: () => true, may: () => true, later: () => "then",
    button: (textContent, _, onclick, props = {}) => element("button", { textContent, ...props }), $: () => spot_, document: { activeElement: null } });
  vm.runInContext(piece("const ending =", "/* The wake band"), page);
  page.drawEnding("a");
  assert.deepEqual([spot_.hidden, spot_.children.length], [true, 0]);
  page.state.envs = [{ name: "a", deleteAt: soon }, { name: "other", deleteAt: soon }];
  page.drawEnding("a");
  const said = beneath(spot_).map(e => e.textContent).filter(Boolean).join("|");
  assert.deepEqual([spot_.hidden, said.includes("a will be deleted on then"), said.includes("other")], [false, true, false], said);
  assert.deepEqual(beneath(spot_).filter(e => e.tag === "button").map(e => e.textContent), ["Extend"]);
}

// The band of what waits to run, by app.js itself: the whole line it makes of the queued workloads.
const wakeBand = workloads => {
  const spot_ = Object.assign(element("div"), { dataset: {} });
  const page = vm.createContext({ state: { view: { workloads }, envs: [{ name: "a" }] }, el: element, guarded: f => f, act: async () => {}, refresh: async () => {}, works: () => true, shut: () => false,
    button: (textContent, _, onclick, props = {}) => element("button", { textContent, ...props }), $: () => spot_, document: { activeElement: null } });
  vm.runInContext(piece("/* The wake band", "/* A choice the page makes itself"), page);
  page.drawWake("a");
  return beneath(spot_).map(e => e.textContent).filter(Boolean).join("|");
};
const waits_ = (name, why) => ({ kind: "Deployment", name, queued: why });
const room_ = (name, need, node = "node-1", use = "81% memory and 38% CPU") => `no node has room: ${name} needs ${need}, the emptiest node (${node}) is at ${use}`;
const count_ = (said, what) => said.split(what).length - 1;

// Catches: the reason of room standing behind every name, so that the emptiest node is read out three times.
assert.equal(wakeBand([waits_("payments", room_("payments", "512 MiB")), waits_("shop-api", room_("shop-api", "256 MiB"))]),
  "Waiting for room in the cluster|2 still queued: payments needs 512 MiB, shop-api needs 256 MiB: no node has room, the emptiest node (node-1) is at 81% memory and 38% CPU. You can close this page.|Cancel, back to sleep");
// Catches: one queued workload told in other words than the waker gives it, or its need left out.
assert.equal(wakeBand([waits_("payments", room_("payments", "512 MiB"))]),
  "Waiting for room in the cluster|1 still queued: no node has room: payments needs 512 MiB, the emptiest node (node-1) is at 81% memory and 38% CPU. You can close this page.|Cancel, back to sleep");
// Catches: another reason lost, or its words taken for room and joined into the line about room.
assert.equal(wakeBand([waits_("payments", room_("payments", "512 MiB")), waits_("db", "waits for postgres")]),
  "Waiting for room in the cluster|2 still queued: no node has room: payments needs 512 MiB, the emptiest node (node-1) is at 81% memory and 38% CPU, db (waits for postgres). You can close this page.|Cancel, back to sleep");
// Catches: a reason that isn't about room read once for all who wait for it, with nobody named.
assert.equal(wakeBand([waits_("db", "waits for postgres"), waits_("queue", "waits for postgres")]),
  "Waiting for room in the cluster|2 still queued: waits for postgres. You can close this page.|Cancel, back to sleep");
// Catches: two nodes joined into one line, so that the second one is never named.
{
  const said = wakeBand([waits_("payments", room_("payments", "512 MiB")), waits_("shop-api", room_("shop-api", "256 MiB")),
    waits_("blog", room_("blog", "1 GiB", "node-2", "12% memory and 9% CPU")), waits_("cdn", room_("cdn", "64 MiB", "node-2", "12% memory and 9% CPU"))]);
  assert.equal(count_(said, "no node has room"), 2, said);
  for (const group of ["payments needs 512 MiB, shop-api needs 256 MiB: no node has room, the emptiest node (node-1) is at 81% memory and 38% CPU",
    "blog needs 1 GiB, cdn needs 64 MiB: no node has room, the emptiest node (node-2) is at 12% memory and 9% CPU"]) assert(said.includes(group), group + "\n" + said);
}

// Catches: an answer that comes after its window was closed closing or filling another window, or a refusal that is lost
// then; and an action that goes to another environment than the window is of.
for (const [label, action, start] of [
  ["Sleep settings", "times", async () => { ws_.type("sleepAfter", "2h"); return ws_.save(); }],
  ["Sleep settings", "sleep", async () => ws_.press("Sleep now")],
  ["Sleep settings", "extend", async () => ws_.press("Extend")],
  ["Share", "share", async () => ws_.press("Share")],
]) {
  for (const answer of ["yes", "no"]) {
    ws_ = workspaceOf({ envs: [own_({ cantExpire: "x" }), own_({ name: "other" })] });
    ws_.held[action] = true;
    await ws_.open();
    await ws_.press(label);
    const going = start();
    await ws_.later_();
    ws_.escape();
    ws_.page.namespacePage("other");
    assert(!ws_.drawer().dataset.panel, "the panel closes when another environment comes on screen");
    await ws_.open("other");
    await ws_.press("Sleep settings");
    assert(ws_.says().startsWith("Sleep settings of other|"), ws_.says());
    const standing = ws_.says();
    if (answer === "no") ws_.refused[action] = "too short";
    ws_.held[action].yes();
    await going;
    await ws_.later_();
    assert(ws_.dialog().open && ws_.says() === standing, `${action} ${answer}: ${ws_.says()}`);
    assert.deepEqual(ws_.told, answer === "no" ? ["too short"] : [], `${action} ${answer}`);
    assert.deepEqual(ws_.sent.map(([ns]) => ns), ["sam-dev"]);
  }
}
// What was only read, comes late too.
{
  const answers_ = [];
  ws_ = workspaceOf({ envs: [own_()], teams: () => new Promise(yes => answers_.push(yes)) });
  await ws_.open();
  await ws_.press("Share");
  await ws_.press("Close");
  await ws_.press("Delete environment");
  const standing = ws_.says();
  for (const yes of answers_) yes([{ name: "blue", members: [] }]);
  await ws_.later_();
  await ws_.later_();
  assert(ws_.dialog().open && ws_.says() === standing, ws_.says());
}

// Catches: a refusal that closes the window, loses what was typed or says nothing.
ws_ = workspaceOf({ envs: [own_()] });
ws_.refused.times = '"x" is not a period';
await ws_.open();
await ws_.press("Sleep settings");
ws_.type("sleepAfter", "x");
await ws_.save();
assert.equal(ws_.input("sleepAfter")?.value, "x");
assert(ws_.shownAll().some(e => e.role === "alert" && e.textContent === '"x" is not a period'), ws_.says());

// Catches: Escape that closes the window along with the list that is open in it.
ws_ = workspaceOf({ envs: [own_()] });
await ws_.open();
await ws_.press("Share");
ws_.shownAll().find(e => e.className === "choice").onclick();
assert(ws_.page.$("menu"));
ws_.escape();
assert(!ws_.page.$("menu") && ws_.dialog().open, ws_.says());
ws_.escape();
assert(!ws_.dialog().open);

// Catches: a poll that draws the open window anew, or the panel closed by the Escape that closes a window.
ws_ = workspaceOf({ envs: [own_()] });
await ws_.open();
await ws_.press("Sleep settings");
ws_.type("sleepAfter", "2h");
const standing = ws_.form();
ws_.page.state.envs = [own_({ may: ["own"] })];
ws_.page.drawWorkspace();
assert(ws_.form() === standing && ws_.input("sleepAfter").value === "2h", ws_.says());
for (const label of ["Share", "Sleep settings", "Redeploy", "Delete environment"]) {
  ws_ = workspaceOf({ envs: [own_()] });
  await ws_.open();
  await ws_.press(label);
  tookFocus.length = 0;
  ws_.escape();
  assert(!ws_.dialog().open && ws_.drawer().dataset.panel === "workspace" && tookFocus.at(-1) === ws_.find(label), label + ws_.says());
}
ws_.escape();
assert(!ws_.drawer().dataset.panel);

// Catches: a window that opens without the focus on its button, so that closing it gives the focus to nobody; an action
// without the typed name; the panel of "Workspace" left over the band that says the environment is being cleaned up;
// and a row that offers "Redeploy" again after a clean-up started.
ws_ = workspaceOf({ envs: [own_()] });
await ws_.open();
for (const [label, title] of [["Delete environment", "Delete environment sam-dev?"], ["Redeploy", "Redeploy sam-dev?"]]) {
  ws_.dialog().close();
  tookFocus.length = 0;
  const pressed = ws_.find(label);
  await ws_.press(label);
  assert(tookFocus[0] === pressed, label);
  if (label === "Redeploy") await ws_.save(); // "Next", to the name
  const asked_ = beneath(ws_.page.$("dialog"));
  assert(asked_.some(e => e.textContent === title) && asked_.some(e => e.tag === "input" && e.required), title);
}
tookFocus.length = 0;
await beneath(ws_.page.$("dialog")).find(e => e.tag === "form").onsubmit({ preventDefault() {} });
assert.deepEqual(ws_.actions(), ["clean"]);
assert(!ws_.dialog().open && !ws_.drawer().dataset.panel, "the panel goes with the window: " + ws_.says());
assert.equal(tookFocus.at(-1), ws_.page.$("workspace"), "and the focus goes to the button of the bar: " + tookFocus.map(e => e.textContent || e.tag));
await ws_.open();
assert.deepEqual(ws_.row(), ["Sleep settings", "Share", "Delete environment"], ws_.says());
tookFocus.length = 0;

// Catches: the panel going with a window that stays, because the server gave an answer to read, or refused: what it
// said stands in the window, and "Redeploy" stands in the panel to ask again.
for (const [answer, why] of [[{ output: "what is deployed again stays as the first clean-up said it" }, ""], [{}, "environment sam-dev is being cleaned up"]]) {
  const w = workspaceOf({ envs: [own_()], items: [{ name: "shop", description: "", needs: [], repository: "https://git.example/team/shop", branch: "main", blocker: "", teams: ["blue"] }] });
  w.page.state.view = { repos: { shop: { ref: "main", commit: "a".repeat(40) } }, workloads: [] };
  if (why) w.refused.clean = why; else w.answered.clean = answer;
  await w.open();
  await w.press("Redeploy");
  await w.save(); // "Next", to the name
  w.shownAll().find(e => e.tag === "input").value = "sam-dev";
  await w.save();
  assert.deepEqual(w.actions(), ["clean"], w.says());
  assert.equal(w.drawer().dataset.panel, "workspace", w.says());
  if (why) assert.deepEqual([w.dialog().open, w.told.join()], [false, why], w.says());
  else assert(w.dialog().open && w.says().includes(answer.output), w.says());
}
{
// Catches: the first Escape in the version field closing the panel, or leaving the field a field instead of the button.
ws_ = workspaceOf({ envs: [own_()], items: [{ name: "shop", description: "", needs: [], repository: "https://git.example/team/shop", branch: "main", blocker: "", teams: ["blue"] }] });
await ws_.open();
const at = () => ws_.shownAll().find(e => e.className === "branch"), field = () => ws_.shownAll().find(e => e.tag === "input" && e["aria-label"] === "Branch or commit");
const chosen = ws_.shownAll().find(e => e.tag === "button" && e["aria-label"] === "Deploy shop");
assert(chosen, ws_.says());
await chosen.onclick({ currentTarget: chosen });
await ws_.later_();
assert(at() && !field(), ws_.says());
await at().onclick({ currentTarget: at() });
assert(field() && !at(), "the field takes the place of the button");
field().value = "feature/x";
field().oninput?.({ target: field() });
tookFocus.length = 0;
ws_.escape();
assert(at() && !field() && tookFocus.at(-1) === at(), "the first Escape puts the button back, with the focus");
assert(ws_.drawer().dataset.panel === "workspace", "and the panel stays open for the next one");
ws_.escape();
assert(!ws_.drawer().dataset.panel, "the next one closes the panel");
}
// The bar of an environment with what stands above its content, by app.js itself: the name and its menu, the tag, the
// lines of what is wrong, and the panels that the menu opens.
const barPage = ({ cluster = true, envs = [{ name: "a", may: ["change", "own"] }], me = { login: "ada" }, at = { page: "ns", ns: "a" } } = {}) => {
  const nodes = {}, heard = [], opened = [];
  const byId = (e, id) => e.id === id ? e : (e.children || []).filter(c => c && typeof c === "object").map(c => byId(c, id)).find(Boolean) || null;
  const make = (...all) => {
    const e = element(...all);
    e.focus = () => { tookFocus.push(e); page.document.activeElement = e; };
    return e;
  };
  const page = vm.createContext({
    workspace: null, state: { cluster, me: cluster ? me : undefined, envs, jobs: [], requests: [], items: [], polled: true,
      view: { workloads: [], repos: {}, deploys: {}, times: {}, infra: { version: "", components: [] }, local: { on: false, ports: {} } } },
    el: make, icon: name => element("svg", { name }), dot: () => "", guarded: f => f, fail() {}, setTimeout: () => 0, clearTimeout() {}, innerWidth: 800, innerHeight: 600,
    button: (textContent, _, onclick, props = {}) => Object.assign(make("button", { textContent, ...props }), { onclick }),
    $: id => ["person", "menu", "workspace"].includes(id) ? Object.values(nodes).map(n => byId(n, id)).find(Boolean) || null
      : nodes[id] ||= Object.assign(make("div", { id }), { dataset: {}, showModal() {}, close() {} }),
    document: { activeElement: null, addEventListener: (what, on) => heard.push([what, on]), body: { classList: { toggle() {} } }, querySelectorAll: () => [] },
    location: { origin: "https://ploceus.example" }, navigator: {}, getSelection: () => ({ selectAllChildren: e => { page.selected = e; } }),
    route: () => at, localStorage: { getItem: () => null, setItem() {} }, last: () => undefined, go() {}, newDialog() {},
    openDialog: ns => opened.push("open " + ns), sleepDialog: ns => opened.push("sleep settings of " + ns), openWorkspace() {},
    drawPage() {}, searchBox: () => element("div"), drawEnding() {}, drawWake() {}, drawTree() {}, detail: Object.assign(() => {}, { shown: "" }), drawWorkspace() {},
  });
  vm.runInContext(saying + piece("const later =", "function route(") + piece("const deployAway", "const last =") + piece("const ending =", "function drawEnding(") +
    piece("const isAdmin", "async function requests(") + piece("/* Model", "/* Namespace page */") + piece("/* Namespace page */", "function drawActions(") +
    piece("function drawActions", "/* The ending band") + piece("let tipOf = null", "function drawTree(") +
    piece("/* A choice the page makes itself", "// An environment that the server may not") + piece("let menuButton", "/* Detail panel */") +
    piece("function drawConnecting(", "function waitingPage(") + piece("const environmentBar", "function takeSignIn(") + piece("let opener", "// Who waits, for a global admin") +
    piece('document.addEventListener("keydown"', "window.onhashchange"), page);
  const all = id => beneath(page.$(id));
  const person = () => page.$("person");
  const menu = () => { if (!page.$("menu")) person().onclick(); return page.$("menu"); };
  const lines = () => menu().children.map(e => e.textContent);
  const menu_ = () => menu().children;
  const choose = text => menu().children.find(e => e.textContent === text).onclick();
  const escape = () => heard.filter(([what]) => what === "keydown").at(-1)[1]({ key: "Escape", preventDefault() {} });
  const connecting = () => page.$("connecting").children[0];
  return { page, opened, all, person, lines, menu_, choose, escape, connecting, says: id => texts(page.$(id)).join("|") };
};

// Catches: a problem that the environment has and nothing above its content says, one of them hiding another, and a band
// that stands empty.
let bar = barPage();
const troubles = env => {
  bar.page.state.envs = [{ name: "a", may: ["own"], ...env }];
  bar.page.drawTrouble("a");
  return bar.page.$("trouble").hidden ? [] : bar.page.$("trouble").children.map(line => texts(line.children[0]).join("|"));
};
const shutSays = "Nothing is made or changed in it until it is open again.";
for (const [env, lines] of [
  [{}, []], [{ closed: true }, [`Closed|${shutSays}`]], [{ closed: true, cleanup: "settling", cleanedBy: "bea" }, [`Almost done|${shutSays} Cleaned up by bea.`]],
  [{ left: "pod web comes back" }, ["Not clean yet|pod web comes back"]], [{ notOpen: "an admin of team x opens it" }, ["You can't open it|an admin of team x opens it"]],
  [{ deleting: true }, ["Being deleted|Nothing can be done in it any more. Make a new one once it is gone."]],
  [{ aboveLimit: "it is kept for ever" }, ["Above the limit|Because it is kept for ever"]],
  [{ closed: true, left: "l", notOpen: "n", aboveLimit: "w" }, [`Closed|${shutSays}`, "Not clean yet|l", "You can't open it|n", "Above the limit|Because w"]],
]) assert.deepEqual(troubles(env), lines, JSON.stringify(env));
// Catches: a band that a poll that changes nothing draws anew, which a reader hears again.
const standingLines = bar.page.$("trouble").children;
bar.page.drawTrouble("a");
assert.equal(bar.page.$("trouble").children, standingLines);
// Catches: "Open" gone, or there for who can't open it; and the focus on nothing once it was opened.
const openButton = () => bar.all("trouble").find(e => e.tag === "button" && e.textContent === "Open");
for (const [env, there] of [[{ closed: true, cleanup: "clean" }, true], [{ closed: true, cleanup: "clean", may: ["change"] }, false],
  [{ closed: true, cleanup: "clean", notOpen: "n" }, false], [{ closed: true, cleanup: "cleaning" }, false]]) {
  troubles(env);
  assert.equal(!!openButton(), there, JSON.stringify(env));
}
bar = barPage({ envs: [{ name: "a", may: ["own"], closed: true, cleanup: "clean" }] });
bar.page.drawActions("a");
bar.page.drawTrouble("a");
openButton().onclick();
assert.deepEqual(bar.opened, ["open a"]);
bar.page.document.activeElement = openButton();
tookFocus.length = 0;
bar.page.state.envs = [{ name: "a", may: ["own"] }];
bar.page.drawTrouble("a");
assert.deepEqual(tookFocus, [bar.page.$("workspace")], 'to "Workspace", as the button is gone');

// Catches: "Menu", "Local" or "Help" still in the bar or in the menu; no "Connect" on a laptop or on the server; "Connect"
// for who waits for approval, in the bar or in the menu; a poll that draws it anew, so that it loses the focus.
bar = barPage();
bar.page.drawWho();
assert.deepEqual([bar.person()["aria-label"], bar.person().children.map(e => e.textContent), bar.lines()], ["ada", ["ada"], ["Connect", "Sign out"]]);
const barButton = button_ => [button_.textContent, button_.className || "", button_["data-panel"], button_["aria-controls"], button_["aria-expanded"]];
assert.deepEqual(barButton(bar.connecting()), ["Connect", "", "connect", "drawer", "false"]);
const standingButton = bar.connecting();
bar.page.drawWho();
assert.equal(bar.connecting(), standingButton);
bar = barPage({ cluster: false });
bar.page.drawWho();
assert.deepEqual([bar.page.$("who").children.length, barButton(bar.connecting())], [0, ["Connect", "", "connect", "drawer", "false"]]);
bar = barPage({ me: { login: "ada", state: "waiting" } });
bar.page.drawWho();
assert.deepEqual([bar.page.$("connecting").children.length, bar.lines()], [0, ["Sign out"]]);
bar = barPage();
bar.page.drawWho();
bar.connecting().onclick();
bar.page.state.me = { login: "ada", state: "waiting" }; // blocked while the panel stands
bar.page.drawWho();
assert.deepEqual([bar.page.$("connecting").children.length, bar.page.$("drawer").dataset.panel], [0, undefined]);
// Catches: no "Connect" without an environment, on Admin or on Environments, where "Workspace" and the rest of the
// environment are taken away.
bar = barPage({ envs: [] });
bar.page.drawWho();
vm.runInContext("environmentBar(false)", bar.page);
assert.deepEqual([bar.page.$("actions").children.length, bar.connecting()?.textContent], [0, "Connect"]);
const onLaptop_ = await boot("", undefined, { place: [200, { cluster: false }], environments: [500, "no"], jobs: [200, []] });
assert.equal(onLaptop_.v.nodes.connecting?.children.length, 1, "also when the environments can't be read");

// Catches: under 600 px on the server no way to "Connect", or two; on a laptop, which the style doesn't call "server", none;
// and the name left in the middle where there is no "Workspace", as the hidden "Connect" still counts as filled.
const narrowCss = read("../internal/ui/static/style.css");
assert(narrowCss.includes("#menu .narrow{display:none}\n@media(max-width:599px){.server #connecting{display:none}.server #actions:empty~#who{margin-left:auto}.server #menu .narrow{display:flex}}"), "the two ways change places");
assert.deepEqual([narrowCss.match(/#connecting\{display:none/g).length, narrowCss.match(/\.narrow\{display:/g).length], [1, 2], "no other rule hides or shows them");
assert(/classList\.toggle\("server", !!state\.cluster\)/.test(app), "the page says to the style where it comes from");
bar = barPage();
bar.page.drawWho();
assert.deepEqual(bar.menu_().filter(e => e.className === "narrow").map(e => [e.textContent, e["data-panel"]]), [["Connect", "connect"]]);

// Catches: the focus on nothing once the panel is closed, opened by the button or by the line of the menu, also after a
// poll drew the name anew; the menu left standing over the panel; a second click or the same line that doesn't close;
// two panels at once, or the focus given back to what opened the one before.
for (const [from, redrawn] of [["button", false], ["line", false], ["line", true]]) {
  bar = barPage();
  bar.page.drawWho();
  const before = bar.person();
  tookFocus.length = 0;
  if (from === "button") bar.connecting().onclick(); else bar.choose("Connect");
  assert.deepEqual([bar.page.$("drawer").dataset.panel, bar.page.$("menu")], ["connect", null]);
  if (redrawn) {
    bar.page.state.envs = [{ name: "a", owner: "ada", deleteAt: "2099-01-01T00:00:00Z" }];
    bar.page.drawWho();
    before.isConnected = false;
  }
  tookFocus.length = 0;
  bar.escape();
  assert.deepEqual([bar.page.$("drawer").dataset.panel, tookFocus.at(-1)], [undefined, from === "button" ? bar.connecting() : bar.person()], from);
  if (from === "button") { bar.connecting().onclick(); bar.connecting().onclick(); } else { bar.choose("Connect"); bar.choose("Connect"); }
  assert.equal(bar.page.$("drawer").dataset.panel, undefined, "a second time closes");
}
bar = barPage();
bar.page.drawWho();
const workspaceButton = element("button");
bar.page.document.activeElement = workspaceButton;
bar.page.$("drawer").dataset.panel = "workspace";
bar.connecting().onclick();
assert.equal(bar.page.$("drawer").dataset.panel, "connect");
tookFocus.length = 0;
bar.escape();
assert.deepEqual(tookFocus, [bar.connecting()]);

// The panel "Connect", by app.js itself.
const connect = ({ cluster = true, admin = false, envs = [{ name: "a", team: "blue" }], at = { page: "ns", ns: "a" }, origin, workloads = [{ name: "a-api", kind: "Deployment", repo: "a" }] } = {}) => {
  const bar = barPage({ cluster, envs, at, me: { login: "ada", admin } }), page = bar.page, later = [];
  Object.assign(page.state, { viewOf: at.ns, view: { ...page.state.view, workloads } });
  if (origin) page.location.origin = origin;
  page.setTimeout = f => { later.push(f); };
  page.drawWho();
  bar.connecting().onclick();
  const all = () => bar.all("drawer"), shown = e => !e || e === page.$("drawer") || !e.hidden && shown(e.parent);
  const visible = () => all().filter(shown);
  const tab = title => all().find(e => e.role === "tab" && e.textContent === title);
  const open = title => tab(title).onclick();
  const rows = () => visible().filter(e => e.className === "cmd").map(row => {
    const at = tag => beneath(row).find(e => e.tag === tag);
    return { title: at("h3").textContent.replace(/^\d\. /, ""), note: at("p").textContent, command: at("pre")?.textContent || "", pre: at("pre"), copy: at("button"), link: at("a")?.href };
  });
  const row = title => rows().find(r => r.title === title);
  const commands = () => rows().map(r => r.command).filter(Boolean);
  // Every command of the panel, tab by tab, each one once; "Set up" stands above all of them.
  const every = () => ["My machine", "AI agent", "IDE"].flatMap((t, i) => { open(t); return commands().slice(i ? setup() : 0); });
  const setup = () => visible().filter(e => e.className === "setup").flatMap(beneath).filter(e => e.tag === "pre").length;
  const box = () => all().find(e => e.type === "checkbox");
  const readOnly = on => { box().checked = on; box().onchange({ target: box() }); };
  const said = () => visible().flatMap(e => e.textContent ? [e.textContent] : e.children.filter(c => typeof c === "string")).join("|");
  return { bar, page, later, all, visible, tab, open, rows, row, commands, every, setup, box, readOnly, said };
};
const agentRow = ["claude mcp add --scope user ploceus -- ploceus mcp", JSON.stringify({ mcpServers: { ploceus: { command: "/path/to/ploceus", args: ["mcp"] } } }, null, 2)];
const machine = ["ploceus status -n a", "ploceus explain -n a", "ploceus connect -n a", "ploceus run a-api -n a -- <command>", "ploceus run a-api --replace -n a -- <command>", "ploceus deploy <folder> -n a", "ploceus push -n a"];
const ide = ["ploceus run a-api -n a --env-file .env", "ploceus run a-api --replace -n a --env-file .env"];
const whole = [...machine, ...agentRow, "Why doesn't a run?", ...ide];

// Catches: a command twice, or one that "Local" or "Help" had and that is gone, on the server and on a laptop; a
// sign-in or credentials on a laptop; "login" for an environment of the command line, or its credentials for another.
for (const [how, login] of [[{}, "ploceus login https://ploceus.example"], [{ envs: [{ name: "a" }] }, "ploceus env create a --owner <who>"], [{ cluster: false }, ""]]) {
  const c = connect(how), all = c.every();
  assert.deepEqual(all, [...(login ? [login] : []), ...whole], JSON.stringify(how));
  assert.equal(new Set(all).size, all.length, "each once");
  assert.equal(c.setup(), login ? 1 : 0);
}
let c = connect();
assert.deepEqual([c.all().find(e => e.tag === "h1").textContent, c.all().filter(e => e.role === "tab").map(e => e.textContent)], ["Connect", ["My machine", "AI agent", "IDE"]]);
assert.deepEqual(c.rows().slice(0, 2).map(r => r.title), ["Get ploceus", "Sign in"]);
assert(c.row("Get ploceus").note.includes("no release yet") && c.row("Get ploceus").link.endsWith("/CONTRIBUTING.md#build-and-test"), c.said());
assert(c.row("Sign in").note.includes("Once in 12 hours"), c.said());
// Catches: the row of "ploceus explain" in another tab, out of its place, or without what it gives.
assert.deepEqual(c.rows().slice(2, 4).map(r => r.title), ["See what runs", "Why something doesn't run"], c.rows().map(r => r.title).join());
assert(c.row("Why something doesn't run").note.includes("the telling lines of the log"), c.said());
// Catches: the command for credentials, run as shown, drops the times of an environment without a word about it.
assert(connect({ envs: [{ name: "a" }] }).row("Credentials for this environment").note.includes("--delete-after"));

// Catches: the page of a laptop starting something there: a button in the panel that is no tab, "Copy" or "Close".
c = connect({ cluster: false });
for (const t of ["My machine", "AI agent", "IDE"]) {
  c.open(t);
  const others = c.all().filter(e => e.tag === "button" && e.role !== "tab").map(e => e["aria-label"] === "Close" ? "Close" : e.textContent);
  assert.deepEqual([...new Set(others)].sort(), ["Close", "Copy"], t);
  assert.deepEqual(c.visible().filter(e => e.tag === "input").map(e => e.type), t === "AI agent" ? ["checkbox"] : [], t);
}

// Catches: a global admin told to deploy from their machine, or not told why they can't; no deploy for an environment of
// the command line, whose commands get its own key.
c = connect({ admin: true });
assert.deepEqual(c.commands().filter(t => /^ploceus (deploy|push) /.test(t)), []);
for (const title of ["Deploy a repository", "Send your last commit"]) assert(c.row(title).note.includes('"Workspace"') && !c.row(title).pre, title);
c.open("AI agent");
assert(c.said().includes("it can't deploy to an environment of a person"), c.said());
c = connect({ admin: true, envs: [{ name: "a" }] });
assert.equal(c.commands().filter(t => /^ploceus (deploy|push) /.test(t)).length, 2);
c = connect();
c.open("AI agent");
assert(!c.said().includes("environment of a person") && c.said().includes("your rights") && c.said().includes("makes and deletes no environment"), c.said());

// Catches: "ploceus login" with an address that it refuses, or none although it takes it.
for (const [origin, takes] of [["https://ploceus.example", true], ["https://10.0.0.1:8443", true], ["http://ploceus.localhost:18088", true], ["http://127.0.0.1:18091", true],
  ["http://localhost", true], ["http://10.0.0.1:8080", false], ["http://ploceus.example", false], ["http://localhost.example", false], ["http://[::1]:8080", false]]) {
  const row = connect({ origin }).row("Sign in");
  assert.deepEqual([row.command, row.note.includes("doesn't take")], [takes ? `ploceus login ${origin}` : "", !takes], origin);
}

// Catches: "Read only" missing in the command or in the JSON, or stoodRow "--", where Claude Code would take it for itself.
c = connect();
c.open("AI agent");
assert.equal(c.box().checked, false);
c.readOnly(true);
assert.equal(c.row("Claude Code").command, "claude mcp add --scope user ploceus -- ploceus mcp --read-only");
assert.deepEqual(JSON.parse(c.row("Another agent").command), { mcpServers: { ploceus: { command: "/path/to/ploceus", args: ["mcp", "--read-only"] } } });
assert(c.row("Claude Code").note.includes("claude mcp get ploceus") && c.row("Another agent").note.includes("full path"), c.said());
c.readOnly(false);
assert.deepEqual(c.commands().slice(1, 3), agentRow);

// Catches: "AI agent" or "Set up" empty without an environment.
for (const how of [{ envs: [], at: { page: "" } }, { envs: [], at: { page: "admin", ns: "people" } }]) {
  c = connect(how);
  assert.deepEqual(c.commands(), ["ploceus login https://ploceus.example", "ploceus status -n <namespace>", "ploceus explain -n <namespace>", "ploceus connect -n <namespace>", "ploceus run <workload> -n <namespace> -- <command>",
    "ploceus run <workload> --replace -n <namespace> -- <command>", "ploceus deploy <folder> -n <namespace>", "ploceus push -n <namespace>"], how.at.page);
  c.open("AI agent");
  assert.deepEqual(c.commands().slice(1), [...agentRow, "Which environments are there?"]);
}

// Catches: "Copied" while the clipboard refused or isn't there, a copy of something else, or "Copy" not coming back.
for (const clipboard of [{ writeText: async t => { c.copied = t; } }, { writeText: async () => { throw new Error("denied"); } }, undefined]) {
  c = connect();
  c.page.navigator.clipboard = clipboard;
  const { copy, pre } = c.row("Services on localhost");
  assert.equal(copy["aria-label"], "Copy: Services on localhost");
  await copy.onclick();
  const works = !!clipboard && c.copied === "ploceus connect -n a";
  assert.deepEqual([copy.textContent, c.page.selected, c.said().includes("Copied")], works ? ["Copied", undefined, true] : ["Selected", pre, false]);
  assert.equal(c.said().includes("the text is selected"), !works);
  c.later.forEach(f => f());
  assert.equal(copy.textContent, "Copy");
  // Catches: a second click before "Copy" is back, which leaves "Copied" on the button for good.
  await copy.onclick();
  await copy.onclick();
  c.later.forEach(f => f());
  assert.equal(copy.textContent, "Copy");
}

// Catches: arrows, Home or End that do nothing, a tab that isn't the one in the order of Tab, and a tab forgotten when the
// panel is closed and opened again.
c = connect();
const chosenTab = () => c.all().filter(e => e.role === "tab" && e["aria-selected"] === "true" && e.tabIndex === 0).map(e => e.textContent).join();
const key = k => c.all().find(e => e.role === "tablist").onkeydown({ key: k, preventDefault() {} });
assert.equal(chosenTab(), "My machine");
for (const [k, to] of [["ArrowRight", "AI agent"], ["End", "IDE"], ["ArrowRight", "My machine"], ["ArrowLeft", "IDE"], ["Home", "My machine"], ["x", "My machine"], ["End", "IDE"]]) {
  tookFocus.length = 0;
  key(k);
  assert.equal(chosenTab(), to, k);
  if (k !== "x") assert.deepEqual(tookFocus, [c.tab(to)], k);
}
c.bar.escape();
c.bar.connecting().onclick();
assert.equal(chosenTab(), "IDE");

// Catches: a poll that changes the tab or the box, draws a command anew so that a selection goes, or takes the focus; a
// poll that leaves the commands of another environment standing.
c = connect();
c.open("AI agent");
c.readOnly(true);
let stoodRow = c.row("Claude Code");
tookFocus.length = 0;
c.page.redrawConnect();
assert.deepEqual([c.box().checked, c.tab("AI agent")["aria-selected"], c.row("Claude Code").pre === stoodRow.pre, c.row("Claude Code").copy === stoodRow.copy, tookFocus.length], [true, "true", true, true, 0]);
c.open("My machine");
stoodRow = c.row("Services on localhost");
c.page.route = () => ({ page: "ns", ns: "b" });
c.page.state.envs = [{ name: "b", team: "blue" }];
c.page.state.viewOf = "b";
c.page.redrawConnect();
assert.deepEqual([c.row("Services on localhost").command, c.row("Services on localhost").pre === stoodRow.pre, tookFocus.length], ["ploceus connect -n b", true, 0]);
// Of the command line by now: other steps, and who stood on a "Copy" stands on that one again.
c.page.document.activeElement = c.row("Services on localhost").copy;
c.page.state.envs = [{ name: "b" }];
c.page.redrawConnect();
assert(c.row("Credentials for this environment") && !c.row("Sign in"), c.said());
assert.equal(tookFocus.length, 0, "a part that kept its commands takes no focus");
// Catches: the focus dropped to the document when the "Copy" it stands on goes: its part takes it, which it can only so.
c.page.state.envs = [{ name: "b", team: "blue" }];
c.page.redrawConnect();
c.page.document.activeElement = c.row("Sign in").copy;
tookFocus.length = 0;
c.page.state.envs = [{ name: "b" }];
c.page.redrawConnect();
assert.deepEqual([tookFocus.length, tookFocus[0]?.tabIndex, beneath(tookFocus[0]).some(e => e.textContent === "2. Credentials for this environment")], [1, -1, true]);
// And the commands of a tab, where the one for a folder goes for who is a global admin by now.
c = connect();
c.page.document.activeElement = c.row("Send your last commit").copy;
tookFocus.length = 0;
c.page.state.me = { login: "ada", admin: true };
c.page.redrawConnect();
assert.deepEqual([tookFocus.length, tookFocus[0]?.tabIndex], [1, -1], c.said());
c.page.document.activeElement = null;

// Catches: an open panel that keeps the commands of the environment before, on the page of a terminal or of an
// environment that the server may not look into.
for (const here of ["terminal", "ns"]) {
  let redrawn = 0;
  const page = vm.createContext({ state: { cluster: true }, turn: 0, route: () => ({ page: here, ns: "b" }), requests: async () => {}, drawWho: () => {}, drawTeams: () => {},
    api: async path => { if (path === "environments") return [{ name: "b" }]; if (path === "jobs") return []; throw Object.assign(new Error("no"), { status: 403 }); },
    nsPath: ns => ns, environmentBar: () => {}, terminalQuestion: () => {}, closedPage: () => {}, fresh: () => {}, fail: e => { throw e; }, redrawConnect: () => redrawn++ });
  page.goOnByItself = () => {};
  vm.runInContext("let drawnPage;\n" + piece("async function refresh()", "drawnPage = at.page;") + "}", page);
  await page.refresh();
  assert.equal(redrawn, 1, here);
}

// Catches: a link to a heading that the guide or the guidelines don't have, and one that reaches back to this page.
const anchors = text => [...text.matchAll(/^#+ (.+)$/gm)].map(m => m[1].toLowerCase().replace(/[^a-z0-9 -]/g, "").replace(/ /g, "-"));
const repo = "https://github.com/vbrhino/ploceus/blob/main/";
c = connect();
for (const t of ["My machine", "AI agent", "IDE"]) {
  c.open(t);
  const guide = c.all().filter(e => e.tag === "a" && e.textContent === "Guide");
  assert.equal(guide.length, 1);
  const [file, heading] = guide[0].href.replace(repo, "").split("#");
  assert.deepEqual([file, guide[0].target, guide[0].rel, anchors(read("../docs/guide.md")).filter(a => a === heading).length], ["docs/guide.md", "_blank", "noopener", 1], `${t}: ${heading}`);
}
assert(anchors(read("../CONTRIBUTING.md")).includes(c.row("Get ploceus").link.split("#")[1]), "how to build it");

// Catches: a command that names a subcommand or a flag that ploceus doesn't have.
const usage = read("../cmd/ploceus/main.go").match(/const usage = `([\s\S]*?)`/)[1].split("\n").slice(2);
const blocks = usage.reduce((all, line) => (/^ {2}\S/.test(line) ? all.push(line.trim()) : all.push(all.pop() + " " + line.trim()), all), []);
const flagsOf = text => text.match(/(?<![\w-])--?[a-z][a-z-]*/g) || [];
let checked = 0;
for (const how of [{}, { envs: [{ name: "a" }] }]) {
  c = connect(how);
  c.open("AI agent");
  c.readOnly(true);
  for (const command of [...c.every(), c.open("AI agent") || c.row("Claude Code").command]) {
    const line = command.split("ploceus -- ").at(-1).split(" -- <")[0];
    if (!line.startsWith("ploceus ")) continue;
    const [, verb, second] = line.split(" "), name = verb === "env" ? `env ${second}` : verb;
    const block = blocks.find(b => b.startsWith(name + " "));
    assert(block, "no command " + name);
    for (const flag of flagsOf(line)) assert(flagsOf(block).includes(flag), `${name} has no ${flag}`);
    checked++;
  }
  c.readOnly(false);
}
assert(checked > 15, String(checked));

// Catches: the panel on a page of Admin taking the name of the page for that of an environment.
c = connect({ at: { page: "admin", ns: "people" } });
assert(c.commands().every(t => !t.includes("-n people")) && c.commands().some(t => t.includes("-n <namespace>")), c.said());

// Catches: "Can't expire" without its reason on focus or under the pointer, a reason that Escape or the pointer can't get
// rid of, or that goes while the pointer is on it; an Escape that closes more than the reason; a click that opens nothing.
const stuck_ = [{ name: "a", may: ["change"], cantExpire: "it has no record" }, { name: "b" }];
bar = barPage({ envs: stuck_ });
bar.page.drawHead("a");
const tag = () => bar.all("nshead").find(e => e.className === "tag"), wrap = () => tag().parent;
const tip = () => bar.all("nshead").find(e => e.role === "tooltip");
const shows = () => wrap().className.split(" ").includes("open");
assert.deepEqual([tag().tag, tag().textContent, tag()["aria-describedby"], tip().textContent, shows()], ["button", "Can't expire", tip().id, "Because it has no record", false]);
// Catches: the reason on the focus that a click gives, or that a closed window gives back.
tag().matches = () => false;
tag().onfocus();
assert(!shows(), "not for the focus of a pointer");
tag().matches = () => true;
tag().onfocus();
assert(shows(), "on focus");
bar.page.$("drawer").dataset.panel = "connect";
bar.escape();
assert.deepEqual([shows(), bar.page.$("drawer").dataset.panel], [false, "connect"], "Escape closes the reason and nothing else");
bar.escape();
assert.equal(bar.page.$("drawer").dataset.panel, undefined, "and the next one what stands behind it");
wrap().onmouseenter();
assert(shows(), "under the pointer");
wrap().onmouseleave();
assert(!shows(), "and gone with it");
wrap().matches = () => true;
tag().onfocus();
tag().onblur();
assert(shows(), "it stays while the pointer is on it");
wrap().matches = () => false;
tag().onblur();
assert(!shows(), "and goes with the focus");
tip().rect = { right: 900 };
tag().onfocus();
assert.equal(tip().style.left, "-108px", "inside the screen");
tag().onclick();
assert.deepEqual([bar.opened, shows()], [["sleep settings of a"], false]);
tookFocus.length = 0;
bar.page.$("dialog").heard.close();
assert.deepEqual(tookFocus, [tag()], "the window that closes gives the focus back to the tag");
// Catches: a poll that changes nothing drawing the tag anew, so that its reason goes.
tag().onfocus();
const standingTag = tag();
bar.page.drawHead("a");
assert(tag() === standingTag && shows(), "the same one, with its reason");
// Catches: the focus taken from the tag by a list that changed, or given to the choice although it didn't have it.
const redraw = () => { bar.page.state.envs = [...bar.page.state.envs, { name: "n" + bar.page.state.envs.length, may: ["change"] }]; tookFocus.length = 0; bar.page.drawHead("a"); };
bar.page.document.activeElement = tag();
redraw();
assert.deepEqual(tookFocus, [tag()], "the tag keeps it");
bar.page.document.activeElement = bar.all("nshead").find(e => e.className === "choice");
redraw();
assert.deepEqual(tookFocus, [bar.all("nshead").find(e => e.className === "choice")], "the choice keeps it");
bar.page.document.activeElement = null;
redraw();
assert.deepEqual(tookFocus, [], "and nothing takes it from elsewhere");
// Catches: the tag gone from the row of the environment in the list.
bar.all("nshead").find(e => e.className === "choice").onclick();
assert.deepEqual(bar.page.$("nshead").querySelectorAll(".tag").map(e => [e.tag, e.textContent]), [["span", "Can't expire"], ["button", "Can't expire"]]);

// Catches: another environment on screen that leaves the focus on a button that is gone, when the bar was drawn anew.
bar = barPage({ envs: [{ name: "a" }, { name: "b" }] });
bar.page.namespacePage("a");
vm.runInContext('workspace = { ns: "a" }', bar.page);
bar.page.$("drawer").dataset.panel = "workspace";
const gone = bar.page.$("workspace");
vm.runInContext("opener = null", bar.page);
tookFocus.length = 0;
bar.page.namespacePage("b");
assert(bar.page.$("workspace") !== gone, "drawn anew"); // or the check below proves nothing
assert.deepEqual([bar.page.$("drawer").dataset.panel, tookFocus.at(-1)], [undefined, bar.page.$("workspace")]);

// Catches: "Workspace" left on the page of who waits for approval.
v = await visit("", { session: "s" });
v.page.state.me = { login: "bea", state: "waiting", since: "2026-01-02T03:04:05Z" };
v.page.$("actions").replaceChildren("Workspace");
v.page.waitingPage();
assert.equal(v.nodes.actions.children.length, 0);

// Catches: a list that is drawn again while a deploy is asked, with a second "Deploy" that works for that row; and one
// that stays dead after the server said no.
const shopRow = { name: "shop", description: "", needs: ["redis", "db"], version: "1.2", blocker: "", teams: ["blue"], repository: "https://git.example/shop", branch: "main" };
const panelWith = async (more = {}) => {
  const made = workspaceOf({ envs: [own_()], ...more }), api_ = made.page.api;
  made.page.api = async path => path === "catalog" ? [shopRow] : api_(path);
  made.page.state.items = [shopRow];
  await made.open();
  await made.later_();
  return made;
};
let ws2 = await panelWith();
const deploys = () => ws2.shownAll().filter(e => e.tag === "button" && e.textContent === "Deploy");
ws2.held.deploy = true;
await ws2.press("Deploy");
const submit = deploys()[0];
const asking_2 = ws2.form().onsubmit({ preventDefault() {}, currentTarget: { querySelector: () => submit } });
await ws2.later_();
await ws2.press("Cancel");
assert.deepEqual(deploys().map(b => !!b.disabled), [true], "the closed row");
assert.equal(ws2.actions().length, 1);
ws2.refused.deploy = "no room";
ws2.held.deploy.yes();
await asking_2;
assert.deepEqual(deploys().map(b => !!b.disabled), [false], "it works again after the refusal");

// Catches: a row that doesn't say what is prepared first or which infra it needs, a catalog that doesn't say where it
// comes from, one who may only look not told so, and a poll that leaves the panel as it was when the environment closes.
ws2 = await panelWith();
assert(ws2.says().includes("Infra: redis, db") && ws2.says().includes("An admin lists these in the ConfigMap ploceus-catalog, or names an organisation in the values of the chart"), ws2.says());
await ws2.press("Deploy");
assert(ws2.says().includes("Prepared first: redis, db (1.2)"), ws2.says());
ws2.page.state.envs = [own_({ closed: true })];
ws2.page.namespacePage("sam-dev");
assert(ws2.says().includes("It is closed.") && !deploys().length, ws2.says());
ws2 = await panelWith({ envs: [own_({ may: [] })] });
assert(ws2.says().includes("You may only look here.") && !deploys().length, ws2.says());

// Catches: "Redeploy" from "Share" that leaves no "Share" behind when its window goes, by "Cancel", Escape or its end; a
// "Share" that forgot what "Take back" couldn't reach; one over the page that asks to sign in; a late answer of
// "Redeploy" from a "Share" that was closed drawing over what stands by then; and the panel closed by a "Redeploy" that
// "Share" opened, where what it told has to come back.
{
  const shared = [own_({ shared: [{ key: "t", name: "tom" }] })];
  const toShare = async () => {
    const w = workspaceOf({ envs: shared });
    w.answered.unshare = { left: ["The keys of the pods go on."], could: ["sam-dev"] };
    w.views["environments/sam-dev"] = () => ({ repos: {} });
    await w.open();
    await w.press("Share");
    await w.shownAll().find(e => e["aria-label"] === "Take back tom").onclick();
    await w.press("Take back");
    assert(w.says().includes("The keys of the pods go on."), w.says());
    return w;
  };
  const toClean = async w => {
    await w.shownAll().find(e => e["aria-label"] === "Redeploy sam-dev").onclick();
    await w.later_();
    assert(w.says().startsWith("Redeploy sam-dev?"), w.says());
    await w.save(); // "Next", to the name
  };
  const back = async w => {
    await w.later_();
    assert(w.dialog().open && w.says().startsWith("Share sam-dev|") && w.says().includes("The keys of the pods go on."), w.says());
  };
  for (const leave of [w => w.press("Cancel"), w => w.escape()]) {
    const w = await toShare();
    await toClean(w);
    await leave(w);
    await back(w);
    // and again, and then the window "Share" gives the focus back to its button
    await toClean(w);
    await leave(w);
    await back(w);
    tookFocus.length = 0;
    await w.press("Close");
    assert(!w.dialog().open && tookFocus.at(-1).textContent === "Share", tookFocus.at(-1)?.textContent);
  }
  let w = await toShare();
  await toClean(w);
  w.shownAll().find(e => e.tag === "input").value = "sam-dev";
  await w.shownAll().find(e => e.tag === "form").onsubmit({ preventDefault() {} });
  assert(w.actions().includes("clean"), w.actions().join());
  await back(w);
  assert.equal(w.drawer().dataset.panel, "workspace", "the panel stands, for what the window of \"Share\" opened comes back to it: " + w.says());
  // Catches: a refusal of "Redeploy", or of reading for it, that stands behind the "Share" that came back, or takes it away.
  const refusedIn = async (w, why) => {
    await back(w);
    assert(w.shownAll().some(e => e.role === "alert" && e.textContent === why), w.says());
  };
  w = await toShare();
  w.refused.clean = "type the name of the environment to confirm";
  await toClean(w);
  w.shownAll().find(e => e.tag === "input").value = "sam";
  await w.shownAll().find(e => e.tag === "form").onsubmit({ preventDefault() {} });
  await refusedIn(w, w.refused.clean);
  w = await toShare();
  w.views["environments/sam-dev"] = () => { throw new Error("no answer"); };
  await w.shownAll().find(e => e["aria-label"] === "Redeploy sam-dev").onclick();
  await w.later_();
  assert.match(w.says(), /What ran here can't be read, so nothing is deployed again: no answer/);
  await w.press("Cancel");
  await back(w);
  w = await toShare();
  await toClean(w);
  w.page.state.signedOut = true;
  w.dialog().close();
  await w.later_();
  assert(!w.dialog().open, w.says());
  w = await toShare();
  let answer;
  w.views["environments/sam-dev"] = () => new Promise(r => { answer = r; });
  w.shownAll().find(e => e["aria-label"] === "Redeploy sam-dev").onclick();
  await w.later_();
  await w.press("Close");
  await w.press("Sleep settings");
  const standing = w.says();
  answer({ repos: {} });
  await w.later_();
  assert.deepEqual([w.says(), w.dialog().open], [standing, true]);
}
// Catches: a list left open in a window that closes, which holds the poll still.
{
  const w = workspaceOf({ envs: [own_()] });
  await w.open();
  await w.press("Share");
  w.shownAll().find(e => e.className === "choice").onclick();
  assert(vm.runInContext("menuButton", w.page), "the list is open");
  w.dialog().close();
  assert.equal(vm.runInContext("menuButton", w.page), null);
}
// Catches: "Extend" that draws the window anew without the times that were typed, or an emptied one filled again; and
// what was typed taken for saved, so that "Save" sends nothing.
{
  const w = workspaceOf({ envs: [own_({ cantExpire: "it has no record of its last use" })] });
  await w.open();
  await w.press("Sleep settings");
  w.type("sleepAfter", "");
  w.type("deleteAfter", "3d");
  const before = w.input("sleepAfter");
  await w.press("Extend");
  await w.later_();
  assert(w.input("sleepAfter") !== before, "the window was drawn anew");
  assert.deepEqual([w.input("sleepAfter").value, w.input("deleteAfter").value], ["", "3d"]);
  await w.save();
  assert.equal(JSON.stringify(w.sent.at(-1)[1]), '{"action":"times","deleteAfter":"3d","shown":{"sleepAfter":"4h"}}');
}
// Catches: the policy that changed meanwhile standing only in words after a 409, with the old one still in the empty fields.
{
  const w = workspaceOf({ envs: [own_()] });
  w.refused.times = "changed meanwhile";
  w.refused.status = 409;
  await w.open();
  await w.press("Sleep settings");
  assert.equal(w.input("deleteAfter").placeholder, "7d, by the policy");
  w.type("sleepAfter", "2h");
  w.page.state.envs = [own_({ times: { own: { sleepAfter: "4h" }, policy: { sleepAfter: "9h", deleteAfter: "5d" } } })];
  await w.save();
  assert.deepEqual([w.input("sleepAfter").placeholder, w.input("deleteAfter").placeholder, w.input("sleepAfter").value],
    ["9h, by the policy", "5d, by the policy", "2h"]);
}
// Catches: a bar that wraps again, a part of it that shrinks although only the choice may, a long name of an environment or
// of a person that pushes the rest off the screen, the age of the page inside the bar, and what slides over it in its row.
const style = read("../internal/ui/static/style.css"), rule = (sel, css_ = style) => css_.match(new RegExp(`(?:^|[}\\n])${sel.replace(/[.#()*+:[\]\\]/g, "\\$&")}\\{([^}]*)\\}`))?.[1] || "";
const under600 = style.match(/@media\(max-width:600px\)\{(.*)\}\n/)[1], under480 = style.slice(style.indexOf("@media(max-width:480px)"));
assert(!/flex-wrap:wrap/.test(rule("#bar")) && !/#bar\{[^}]*flex-wrap/.test(style), "one row at every width");
assert(/gap:12px/.test(rule("#bar")) && /#bar\{gap:8px/.test(under480), "one gap for all");
for (const sel of [".logo", "#actions", "#who", ".tagwrap"]) assert(/flex:none/.test(rule(sel)), sel + " doesn't shrink");
assert(/min-width:90px/.test(rule("#nshead")) && /text-overflow:ellipsis/.test(rule("#nshead .choice")) && /display:block/.test(rule("#nshead .choice")) && /text-align:left/.test(rule("#nshead .choice")), "the choice is cut off at its end");
assert(/position:absolute/.test(rule("#nshead .choice::after")), "and keeps its chevron");
assert(/max-width:160px[^}]*text-overflow:ellipsis/.test(rule("#person .name")) && /#person \.name\{max-width:90px\}/.test(under480), "a long name of a person");
assert.equal(under600, ".logo span,#nshead .tagwrap{display:none}", "what isn't in a narrow bar; the tag in the list stays");
assert(/<a class="logo" href="#\/" aria-label="Ploceus">/.test(html), "the logo keeps its name without the word");
assert(/<\/header>\s*<p id="stale"/.test(html) && /grid-template-rows:auto auto minmax\(0,1fr\)/.test(style), "a line of its own under the bar");
assert(/grid-area:2\/1/.test(rule("#stale")) && ["#app", "#scrim", "#drawer"].every(sel => style.includes(`${sel}{grid-area:3/1;`)), "and the content in the row below it");

// Catches: the form of an open row beside its text, a label that breaks, a button with a long branch that leaves the panel,
// a round button that a long title presses narrow or pulls down, and a button that breaks its words.
assert(/grid-template-columns:minmax\(0,1fr\)/.test(rule(".item.open")), "the form stands under the text");
assert(/white-space:nowrap/.test(rule("#drawer .chosen label")) && /flex-wrap:wrap/.test(rule("#drawer .chosen .version")));
assert(/max-width:100%[^}]*overflow:hidden[^}]*text-overflow:ellipsis/.test(rule("#drawer .chosen .version>button")));
assert(/flex:none/.test(rule(".round")) && /align-self:flex-start/.test(rule(".round")), "a round button stays round, at the top");
assert(/white-space:nowrap/.test(rule("button")), "a button stays on one line");
// Catches: two weights in one menu, no line under what waits, and a line where nothing waits.
const weight = css.match(/(?<![\w.])button\{font:(\d+) /)[1];
assert(rule("#menu a").includes(`font-weight:${weight};`), "a link of the menu weighs what its buttons do");
assert(/#menu \.notice\+:not\(\.notice\)::before\{content:"";[^}]*border-top:1px solid/.test(css));

// Catches: "Search name or owner" cut off in its field, where there is room and on a narrow screen.
assert(/width:18rem;max-width:100%/.test(rule(".found .filters .search")), "the search has room for what it asks");
assert(style.includes("\n@media(max-width:600px){.found .filters{justify-self:stretch}.found .filters .search{width:100%}}\n"), "and the whole row under 600px");
// Catches: a name in the list squeezed away by the notes beside it, on a phone.
const phoneRows = style.match(/@media\(max-width:600px\)\{(#menu\.choices \.row\{.*)\}\n/)?.[1] || "";
assert(/^#menu\.choices \.row\{grid-template-columns:auto auto minmax\(0,1fr\);grid-auto-flow:row;/.test(phoneRows), "no column for a note: " + phoneRows);
assert(/#menu\.choices \.note\{grid-column:3;[^}]*max-width:100%;white-space:normal;overflow-wrap:anywhere/.test(phoneRows), "each note under the name, and broken where it is too long");
assert(style.indexOf(phoneRows) > style.indexOf("#menu.choices .note{color"), "after the rules it overrides");
assert(!/#menu\.choices \.row\{[^}]*(?<![-\w])(gap|padding):/.test(under480), "and the narrowest screens keep the room between the lines");

// Catches: the list left open over another environment, by Back or Forward: the choice and the tag then name the one before.
bar = barPage({ envs: [{ name: "a", may: ["own"], cantExpire: "it has no record of its last use" }, { name: "b", may: ["own"] }] });
const headOf = () => bar.page.$("nshead");
bar.page.namespacePage("a");
headOf().children[0].children[0].onclick();
assert(bar.page.$("menu"), "the list stands open");
bar.page.document.activeElement = bar.page.$("menu");
tookFocus.length = 0;
bar.page.namespacePage("b");
assert.equal(bar.page.$("menu"), null, "the list of the environment before is closed");
const ofB = headOf().children[0].children[0];
assert.equal(texts(ofB).join(""), "b", "the choice names the environment on the page");
assert.equal(headOf().children.filter(Boolean).length, 1, "and no tag of the one before stands beside it");
assert.deepEqual(tookFocus.slice(-1), [ofB], "the focus of the list goes to the choice");
// Catches: the same after the page of a closed environment, which draws its own choice: its list left over the one gone back to.
vm.runInContext(piece("function closedPage(", "// Why an environment is never deleted"), bar.page);
bar.page.namespacePage("a");
bar.page.closedPage("b", "It is closed.");
headOf().children[0].children[0].onclick();
assert(bar.page.$("menu"), "the list of the closed one stands open");
bar.page.namespacePage("a");
assert.equal(bar.page.$("menu"), null, "it is closed by the way back");
assert.equal(texts(headOf().children[0].children[0]).join(""), "a");

// Redeploy: the form, the window with the name, and going on once it is clean.
{
  const sha = "a".repeat(40), other = "b".repeat(40);
  const repo = (name, more = {}) => ({ name, repository: "https://git.example/team/" + name, branch: "main", teams: ["blue"], needs: [], ...more });
  const catalog = [repo("shop", { repository: "https://git.example/<b>shop</b>" }), repo("pinned"), repo("copy"), repo("short"), repo("theirs", { teams: ["green"] }),
    repo("broken", { blocker: "add teams" }), repo("nobranch", { branch: "" }), repo("odd")];
  const repos = { shop: { ref: "<i>x</i>", commit: sha }, pinned: { ref: sha, commit: sha }, copy: { ref: "", commit: other }, short: { ref: "main", commit: "abc" },
    theirs: { ref: "main", commit: sha }, broken: { ref: "main", commit: sha }, nobranch: { ref: sha.slice(0, 8), commit: sha }, odd: { ref: "HEAD~1", commit: sha }, "<img src=x>": { ref: "main", commit: sha } };
  const formOf = async ({ branch = false, views = {}, noDeploys = false, view = { repos }, organisations = [] } = {}) => {
    const w = workspaceOf({ envs: [own_()], items: catalog });
    Object.assign(w.page.state, { noDeploys });
    w.page.known = names => names.filter(n => catalog.some(i => i.name === n));
    vm.runInContext(piece("const openings", "// While something") + piece("// The environments whose list", "function fresh()"), w.page);
    w.page.refresh = async () => {};
    w.views["catalog"] = () => catalog;
    w.views["catalog/organisations"] = () => organisations;
    Object.assign(w.views, views);
    await w.page.cleanDialog("sam-dev", view, undefined, branch, "gone");
    w.rows = () => w.shownAll().filter(e => e.tag === "label" && e.children.some(c => c.type === "checkbox"));
    w.box = name => w.shownAll().find(e => e.type === "checkbox" && e.name === name);
    w.body = async () => {
      await w.save();
      w.shownAll().find(e => e.tag === "input").value = "sam-dev";
      await w.save();
      return w.sent.at(-1)[1];
    };
    return w;
  };

  // Catches: a working copy with a commit that is offered, a name that the catalog doesn't know that is shown, markup of
  // a record or an address taken for markup, and another ref than the commit on record.
  let w = await formOf();
  let said = w.says();
  assert.match(said, /Not deployed again: a working copy: deploy it from the laptop again/);
  for (const why of [/the catalog doesn't give it to this team/, /Not deployed again: add teams/, /no whole commit is on record/]) assert.match(said, why);
  assert.match(said, /1 that ran isn't in the catalog/);
  assert(!said.includes("<img"), said);
  assert(said.includes("https://git.example/<b>shop</b> \u00b7 <i>x</i> \u00b7 aaaaaaa"), said);
  assert.equal(w.box("copy").disabled, true);
  assert.equal(w.box("copy").checked, false);
  w.box("odd").checked = false;
  w.box("odd").onchange();
  await w.save();
  said = w.says();
  assert.match(said, new RegExp(`Deployed again once it is clean: nobranch \\(${sha}\\), pinned \\(${sha}\\), shop \\(${sha}\\)\\.`));
  assert.match(said, /Not deployed again: broken, copy, odd, short, theirs, 1 that the catalog doesn't show\./);
  assert(!said.includes("<img"), said);
  w.shownAll().find(e => e.tag === "input").value = "sam-dev";
  await w.save();
  // As the server takes it: repositories that have no address send none.
  assert.equal(JSON.stringify(w.sent.at(-1)[1]), JSON.stringify({ action: "clean", confirm: "sam-dev", deploy: ["nobranch", "pinned", "shop"].map(name =>
    ({ repo: name, ref: sha, repository: catalog.find(i => i.name === name).repository })) }));

  // Catches: the choice of the branch that sends a commit, also when the ref on record is one.
  w = await formOf();
  const radio = w.shownAll().filter(e => e.type === "radio")[1];
  radio.checked = true;
  radio.onchange();
  assert.match(w.says(), /the catalog names no branch for it/);
  assert.match(w.says(), /the server takes no branch or commit like this/);
  assert.equal((await w.body()).deploy.map(d => `${d.repo} ${d.ref}`).join(), "pinned main,short main");
  w = await formOf({ branch: true });
  assert.equal(w.shownAll().filter(e => e.type === "radio")[1].checked, true);

  // Catches: what can't be read told as "left the catalog", or a clean-up that can't be asked then.
  for (const [opts, why] of [[{ views: { catalog: () => { throw new Error("away"); } } }, /The catalog can't be read, so nothing is deployed again: away/],
    [{ view: null }, /What ran here can't be read, so nothing is deployed again: gone/], [{ noDeploys: true }, /Deploys can't be started here/]]) {
    w = await formOf(opts);
    assert.match(w.says(), why);
    assert.equal(w.rows().length, 0);
    assert(!/in the catalog/.test(w.says()), w.says());
    assert.equal(JSON.stringify(await w.body()), JSON.stringify({ action: "clean", confirm: "sam-dev" }));
  }
  w = await formOf({ organisations: [{ name: "o", problem: "GitHub doesn't answer" }] });
  assert.match(w.says(), /1 that ran can't be told: an organisation couldn't be read\. GitHub doesn't answer/);

  // Catches: going on that another tab, or one after an error or a reload, does unasked, or does twice.
  const going_ = async (answer, envs) => {
    const w = await formOf();
    w.answered.clean = answer;
    await w.body();
    w.sent.length = 0;
    for (const env of envs) {
      w.page.state.envs = [own_(env)];
      w.page.goOnByItself();
      await w.later_();
    }
    return w.sent.map(([, body]) => JSON.stringify(body));
  };
  const open = JSON.stringify({ action: "open", deploy: true });
  const stopping = { closed: true, cleanup: "cleaning", redeploy: ["shop"] }, clean = { ...stopping, cleanup: "clean" };
  assert.deepEqual(await going_({ noted: true }, [stopping, clean, clean]), [open]);
  assert.deepEqual(await going_({}, [clean]), [], "the list wasn't taken");
  assert.deepEqual(await going_({ noted: true }, [{}, clean]), [], "the note went meanwhile");
  assert.deepEqual(await going_({ noted: true }, [{ ...clean, takesOver: "ada" }]), [], "opening would drop the list");
  w = await formOf();
  w.sent.length = 0;
  w.page.state.envs = [own_(clean)];
  w.page.goOnByItself();
  assert.deepEqual(w.sent, [], "a tab that didn't ask");
  w.answered.clean = { noted: true };
  await w.body();
  w.refused.open = "environment sam-dev isn't clean yet";
  w.page.state.envs = [own_(clean)];
  w.sent.length = 0;
  w.page.goOnByItself();
  await w.later_();
  w.page.goOnByItself();
  await w.later_();
  assert.deepEqual(w.actions(), ["open"], "once, also after an error");
  assert.equal(w.told.join(), w.refused.open);

  // Catches: a list that wasn't taken and nobody hears it.
  w = await formOf();
  w.answered.clean = { output: "what is deployed again stays as the first clean-up said it" };
  await w.body();
  assert(w.dialog().open && w.says().includes(w.answered.clean.output), w.says());
  w.shownAll().find(e => e.tag === "button" && e.textContent === "Close").onclick();
  assert(!w.dialog().open);
  w = await formOf();
  w.answered.clean = { output: "is being cleaned up", noted: true };
  await w.body();
  assert(!w.dialog().open, w.says());

  // Catches: what "Go on" doesn't deploy and nobody is told, and success told as a failure.
  for (const [answer, told] of [[{ output: "deploying shop again" }, ""], [{ output: "", notDeployed: ["shop isn't deployed again: moved", "blog isn't deployed yet, go on later: away"] },
    "shop isn't deployed again: moved. blog isn't deployed yet, go on later: away"]]) {
    w = await formOf();
    w.answered.open = answer;
    await w.page.goOn("sam-dev");
    assert.equal(w.told.join(), told);
  }

  // Catches: a poll that no longer goes on by itself.
  w = await formOf();
  w.answered.clean = { noted: true };
  await w.body();
  w.sent.length = 0;
  Object.assign(w.page, { turn: 0, drawnPage: "", route: () => ({ page: "terminal", ns: "sam-dev" }), requests: async () => {}, drawWho: () => {}, drawTeams: () => {},
    environmentBar: () => {}, closedPage: () => {}, fresh: () => {}, adminPage: () => {}, environmentsPage: () => {} });
  w.page.route = () => ({ page: "admin", ns: "" });
  w.page.state.envs = [own_({ closed: true, cleanup: "clean", redeploy: ["shop"] })];
  vm.runInContext("var drawnPage;\n" + piece("async function refresh()", "drawnPage = at.page;") + "}", w.page);
  await w.page.refresh();
  await w.later_();
  await w.page.refresh();
  await w.later_();
  assert.equal(JSON.stringify(w.sent.map(([, body]) => body)), JSON.stringify([{ action: "open", deploy: true }]));

  // Catches: nobody but the tab that asked can go on or leave it empty, "Go on" for who may not, and steps without a name.
  const b = barPage();
  const sent = [];
  Object.assign(b.page, { act: async (ns, body) => sent.push(body), refresh: async () => {} });
  vm.runInContext(piece("// The environments whose list", "function fresh()"), b.page);
  const band = env => {
    b.page.state.envs = [{ name: "a", may: ["own"], ...env }];
    b.page.drawTrouble("a");
    return [b.says("trouble"), b.all("trouble").filter(e => e.tag === "button")];
  };
  for (const [env, step, offers] of [
    [stopping, "Stopping", []], [{ ...stopping, cleanup: "settling" }, "Almost done", []], [clean, "Opening", ["Go on", "Leave it empty"]],
    [{ redeploy: ["shop", "blog"] }, "Deploying", ["Go on", "Leave it empty"]], [{ ...clean, may: [] }, "Opening", []],
    [{ ...clean, takesOver: "ada" }, "Opening", ["Open"]], [{ closed: true, cleanup: "clean" }, "Clean", ["Open"]],
  ]) {
    const [said, buttons] = band(env);
    assert(said.startsWith(step + "|"), JSON.stringify(env) + said);
    assert.deepEqual(buttons.map(x => x.textContent), offers, JSON.stringify(env));
    if (env.redeploy) assert.match(said, /Still to deploy: shop(, blog)?\./);
  }
  let [, buttons] = band(clean);
  await buttons[0].onclick();
  [, buttons] = band({ redeploy: ["shop"] });
  await buttons[1].onclick();
  assert.equal(JSON.stringify(sent), JSON.stringify([{ action: "open", deploy: true }, { action: "open" }]));
}

// Runs on the page: list, state, detail, log, stop, gone run, and the demo.
{
  const runView = (runs, more = {}) => ({ closed: false, last: "", infra: { chart: "", version: "", components: [], shared: [] }, workloads: [], runs, repos: {}, deploys: {}, times: {}, ...more });
  const runState = { cluster: false, envs: [{ name: "sam-dev" }], jobs: [], items: [], view: runView([]), filter: "", tab: "logs", noDeploys: false, me: undefined };
  const runNodes = {}, runButtons = [], runActs = [], runFailures = [], runRefreshes = [], runStore = new Map(), current = { key: "" };
  let stopAnswer = { output: "" };
  const runNode = id => runNodes[id] ||= Object.assign(element("div", { id }), { dataset: {}, showModal() { this.open = true; }, close() { this.open = false; } });
  const runCtx = vm.createContext({
    state: runState, el: element, $: runNode, setTimeout: () => 0, current,
    badge: ([kind, text]) => element("span", { className: "pill " + kind }, element("span", { className: "dot " + kind }), text),
    dot: kind => element("span", { className: "dot " + kind }),
    button: (textContent, _, onclick, props = {}) => { const b = Object.assign(element("button", { textContent, ...props }), { onclick }); runButtons.push(b); return b; },
    icon: name => element("svg", { name }),
    guarded: action => async event => {
      event?.preventDefault?.();
      runFailures.length = 0;
      try { await action(event); } catch (e) { runNodes.dialog?.close?.(); runFailures.push(e.message); }
    },
    act: async (ns, body) => { runActs.push([ns, body]); return stopAnswer; },
    fail: e => { if (e) runFailures.push(e.message); },
    refresh: async () => runRefreshes.push("refresh"),
    api: async () => ({ output: "" }),
    nsPath: (ns, rest = "") => "environments/" + ns + rest,
    localStorage: { getItem: k => runStore.has(k) ? runStore.get(k) : null, setItem: (k, v) => runStore.set(k, String(v)) },
    document: { hidden: false, activeElement: null },
    location: { hash: "", origin: "https://ploceus.example" },
    encodeURIComponent, innerWidth: 800, innerHeight: 600,
    deployLogs: async () => {}, openWorkspace: () => {}, openPanel: () => {}, closePanel: () => {},
  });
  vm.runInContext(piece("/* A part that is drawn anew", "/* Signing in") + piece("const later =", "/* Namespace page */") +
    piece("/* Detail panel */", "async function showText") + piece("function drawTree(", "/* The menu under") +
    piece("function dialog(", "function destroyDialog(") + piece("function cancelDialog(", "function deleteDialog(") +
    piece("async function workloadLogs", "/* The catalog, and what it can go into"), runCtx);
  vm.runInContext("route = () => ({ key: current.key }); runLogs = async () => {};", runCtx);
  const runTexts = e => texts(e);
  const ended = (id, exit, command = "cmd " + id, state = "ended") => ({ id, job: "job-" + id, repo: "shop", command, by: "alice", state, ...(exit !== undefined && { exit }), started: "2020-01-01T10:00:00Z", ended: "2020-01-01T10:01:05Z", why: "" });

  // State as word with a dot; the head of Runs has no state of its own.
  const states = vm.runInContext(`[
    runStatus({ state: "queued" }), runStatus({ state: "starting" }), runStatus({ state: "running" }),
    runStatus({ state: "ended", exit: 0 }), runStatus({ state: "ended", exit: 1 }),
    runStatus({ state: "out of memory", exit: 137 }), runStatus({ state: "lost" })
  ]`, runCtx);
  assert.deepEqual(JSON.parse(JSON.stringify(states)), [["wait", "Queued"], ["wait", "Starting"], ["wait", "Running"], ["ok", "Succeeded"], ["bad", "Exit 1"], ["bad", "Out of memory"], ["bad", "Lost"]]);

  // Catches: an empty group shown for an environment without runs, or one whose answer has no runs at all.
  const withoutRuns = runView([]); delete withoutRuns.runs;
  for (const view of [runView([]), withoutRuns]) {
    runState.view = view;
    assert(!runCtx.tree("sam-dev").some(n => n.key === "runs"), JSON.stringify(view));
  }

  // List: after everything else; command on one line; empty command is the id; duration and long title.
  const multiline = "mvn test\n  -q <b>tag</b>";
  const longCommand = "echo zebra <b>x</b> " + "x".repeat(300);
  const run1 = ended("r1", 0, multiline);
  const run2 = { id: "r2", job: "job-r2", repo: "shop", command: "", by: "", state: "running", started: "2020-01-01T10:00:00Z", ended: "", why: "waits for its turn" };
  const run3 = ended("r3", 1, longCommand);
  runState.cluster = false; runState.envs = [{ name: "sam-dev" }]; runState.filter = "";
  runState.view = runView([run1, run2, run3]);
  const listed = runCtx.tree("sam-dev"), group = listed.at(-1);
  assert.deepEqual([group.key, group.name, group.kind, listed.filter(n => n.key === "runs").length, group.children.length], ["runs", "Runs", "", 1, 3]);
  assert.deepEqual(group.children.map(c => [c.key, c.name, c.status[0], c.status[1]]), [
    ["run/r1", "mvn test -q <b>tag</b>", "ok", "Succeeded"],
    ["run/r2", "r2", "wait", "Running"],
    ["run/r3", "echo zebra <b>x</b> " + "x".repeat(300), "bad", "Exit 1"],
  ]);
  assert.equal(group.children[0].kind, "1 min 5 s");
  assert.match(group.children[1].kind, /^\d+ (s|min)/, group.children[1].kind);
  assert.equal(group.children[0].title, multiline);
  assert.equal(group.children[2].title, longCommand);
  const css = read("../internal/ui/static/style.css");
  assert(/\.part\.runline b\{[^}]*overflow:hidden[^}]*text-overflow:ellipsis[^}]*white-space:nowrap/.test(css), "the run command is cut by the style");

  // Catches: Runs standing before a repository, Infra or a workload of its own.
  runState.view = runView([run1], {
    repos: { shop: { ref: "main", commit: "a".repeat(40), at: "2020-01-01T10:00:00Z", created: "2020-01-01T10:00:00Z", manifest: "" } },
    workloads: [{ repo: "shop", name: "shop-web" }, { infra: true, name: "redis" }, { name: "loose" }].map(w => ({ kind: "Deployment", wanted: 1, ready: 1, trouble: { state: "", reason: "" }, ...w })),
  });
  assert.deepEqual(Array.from(runCtx.tree("sam-dev"), n => n.key), ["env/shop", "infra", "Deployment/loose", "runs"]);
  runState.view = runView([run1, run2, run3]);

  // The list filter finds a run by its command; the group head shows no state; the long name carries the whole in title.
  current.key = "";
  runCtx.drawTree("sam-dev");
  const headNode = beneath(runNode("rows")).find(e => e["data-key"] === "runs");
  assert(headNode && !beneath(headNode).some(e => (e.className || "").split(" ").includes("state")), "the head of Runs shows no state of its own");
  const longButton = beneath(runNode("rows")).find(e => e["data-key"] === "run/r3");
  assert.equal(longButton.title, longCommand);
  // Catches: a row that shows the state or the duration of a run, and not both.
  const rowOf = id => runTexts(beneath(runNode("rows")).find(e => e["data-key"] === "run/" + id)).join("|");
  assert(rowOf("r1").includes("Succeeded, 1 min 5 s"), rowOf("r1"));
  assert.match(rowOf("r2"), /Running, \d+ min \d+ s/);
  runState.filter = "zebra";
  runCtx.drawTree("sam-dev");
  const filteredText = runTexts(runNode("rows")).join("|");
  assert(filteredText.includes("zebra") && !filteredText.includes("mvn test"), filteredText);
  runState.filter = "";

  // Catches: a run opening by itself before the repositories; runs alone leave the empty nest and stand as a group.
  runState.view = runView([run1, run2, run3]);
  current.key = "";
  runCtx.detail.shown = ""; runCtx.detail.key = "";
  runCtx.detail("sam-dev");
  assert(runTexts(runNode("detail")).includes("This nest is still empty"), runTexts(runNode("detail")).join("|"));
  runCtx.drawTree("sam-dev");
  assert(beneath(runNode("rows")).some(e => e["data-key"] === "runs"), "the group stands in the list with runs alone");
  const withRepo = runView([run1, run2, run3], {
    repos: { shop: { ref: "main", commit: "a".repeat(40), at: "2020-01-01T10:00:00Z", created: "2020-01-01T10:00:00Z", manifest: "" } },
    workloads: [{ kind: "Deployment", name: "shop-web", repo: "shop", wanted: 1, ready: 1, trouble: { state: "", reason: "" } }],
  });
  runState.view = withRepo;
  current.key = "";
  runCtx.detail.shown = ""; runCtx.detail.key = "";
  runCtx.detail("sam-dev");
  assert.equal(beneath(runNode("detail")).find(e => e.tag === "h2").textContent, "shop", "the repository opens, not a run");

  // The group runs opens its first run; a run gone while open falls back to what opens by itself.
  current.key = "runs";
  runCtx.detail.shown = ""; runCtx.detail.key = "";
  runCtx.detail("sam-dev");
  assert.equal(beneath(runNode("detail")).find(e => e.tag === "h2").textContent, "mvn test -q <b>tag</b>");
  current.key = "run/gone";
  runCtx.detail.shown = ""; runCtx.detail.key = "";
  runCtx.detail("sam-dev");
  assert.equal(beneath(runNode("detail")).find(e => e.tag === "h2").textContent, "shop", "a run gone while open goes on to the repository");

  // Detail: the command as text, badge, facts, Logs only, and Stop only for who may change an unfinished run.
  const openRun = { id: "rr1", job: "job-rr1", repo: "shop", command: "make <b>test</b>", by: "alice", state: "running", started: "2020-01-01T10:00:00Z", ended: "", why: "waits for its turn" };
  const showRun = (run, { may = ["change"], closed = false, cluster = true, key } = {}) => {
    runButtons.length = 0; runActs.length = 0; runFailures.length = 0; runRefreshes.length = 0;
    runState.cluster = cluster; runState.envs = [{ name: "sam-dev", may, closed, persistent: true }]; runState.view = runView([run]);
    current.key = key ?? "run/" + run.id;
    runCtx.detail.shown = ""; runCtx.detail.key = "";
    runCtx.detail("sam-dev");
    return runButtons.slice();
  };
  let shownButtons = showRun(openRun);
  const detailText = runTexts(runNode("detail"));
  const joinedDetail = detailText.join("|");
  assert.equal(beneath(runNode("detail")).find(e => e.tag === "h2").textContent, "make <b>test</b>");
  assert(beneath(runNode("detail")).find(e => e.tag === "h2").children.length === 0, "the command is text, never HTML");
  for (const part of ["Running", "Run", "rr1", "Repository", "shop", "Started by", "alice (not checked)", "Started", "Took", "Waits", "waits for its turn"]) assert(joinedDetail.includes(part), part + ": " + joinedDetail);
  const tabButtons = beneath(runNode("detail")).filter(e => e.role === "tab");
  assert.deepEqual(tabButtons.map(b => b.textContent), ["Logs"]);
  assert(shownButtons.some(b => b.textContent === "Stop"), "Stop for who may change a running run");

  // Stop is not offered to who may only see, nor for one that ended; it is offered in a closed environment too.
  assert(!showRun(openRun, { may: [] }).some(b => b.textContent === "Stop"), "no Stop for who may only see");
  for (const run of [ended("done", 0, "true"), ended("bad", 1, "false"), { ...ended("oom", 137, "true"), state: "out of memory" }, { ...ended("lost", undefined, "true"), state: "lost" }]) {
    assert(!showRun(run).some(b => b.textContent === "Stop"), run.state + " ended, no Stop");
  }
  for (const state of ["queued", "starting", "running"]) assert(showRun({ ...openRun, state }, { closed: true }).some(b => b.textContent === "Stop"), state + " in a closed environment");

  // Catches: the wrong run stopped, a command with <b> shown as HTML in the question, the refresh missing, or a stop that worked in the red box of errors.
  const another = { ...openRun, id: "rr2", job: "job-rr2", command: "other <b>run</b>" };
  runButtons.length = 0;
  runState.cluster = true; runState.envs = [{ name: "sam-dev", may: ["change"], closed: true }]; runState.view = runView([openRun, another]);
  current.key = "run/rr2";
  runCtx.detail.shown = ""; runCtx.detail.key = ""; runCtx.detail("sam-dev");
  runButtons.find(b => b.textContent === "Stop").onclick();
  const stopForm = runNode("dialog").children[0];
  const questionText = runTexts(stopForm).join("|");
  assert(questionText.includes("Stop this run?"), questionText);
  assert(questionText.includes("other <b>run</b>"), questionText);
  assert(questionText.includes("stays in the log as long as its pod is there"), questionText);
  assert(!beneath(stopForm).some(e => e.tag === "b"), "the command in the question is text, never HTML");
  stopAnswer = { output: "run rr2 is being stopped" };
  await stopForm.onsubmit({ preventDefault() {} });
  assert.deepEqual(JSON.parse(JSON.stringify(runActs)), [["sam-dev", { action: "stop", run: "rr2" }]]);
  assert.deepEqual([runNode("dialog").open, runRefreshes.length, runFailures.length], [false, 1, 0]);

  // Catches: a run that opens without its log, and a log that isn't read once more when its run ends.
  const opened = [];
  runCtx.opened = opened;
  vm.runInContext("runLogs = async (pane, ns, run) => { opened.push([ns, run.id, run.state]); };", runCtx);
  runNode("detail").querySelector = () => runNode("detail").children.find(c => c.className === "pane");
  showRun(openRun);
  runState.view = runView([{ ...openRun, state: "ended", exit: 0, ended: "2020-01-01T10:01:05Z" }]);
  runCtx.detail("sam-dev");
  assert.deepEqual(JSON.parse(JSON.stringify(opened)), [["sam-dev", "rr1", "running"], ["sam-dev", "rr1", "ended"]]);

  // Catches: a log that jumps to its top at every poll, since the pane is taken out for a duration that went on; and a duration that stands still.
  vm.runInContext("clock = 0; Date.now = () => clock;", runCtx);
  const at = seconds => vm.runInContext(`clock = Date.parse("2020-01-01T10:00:00Z") + ${seconds} * 1000`, runCtx);
  const factOf = name => runTexts(beneath(runNode("detail")).find(e => e.tag === "dl").children.find(f => runTexts(f)[0] === name)).slice(1).join("");
  at(5);
  showRun(openRun);
  const { replaceChildren } = runNode("detail");
  let redrawn = 0;
  runNode("detail").replaceChildren = (...all) => { redrawn++; replaceChildren(...all); };
  assert.equal(factOf("Took"), "5 s");
  const startedAt5 = factOf("Started");
  at(3 * 3600 + 8);
  runState.view = runView([{ ...openRun }]);
  runCtx.detail("sam-dev");
  assert.deepEqual([redrawn, factOf("Took")], [0, "180 min 8 s"], "the pane stays where it is and Took goes on");
  assert.notEqual(factOf("Started"), startedAt5, "Started goes on too");
  runNode("detail").replaceChildren = replaceChildren;

  // Catches: the log of a run asked for ever after it ended; the path is that of its Job, plain timestamp lines and no pod choice.
  const logCalls = [], logDelays = [];
  const pane = { replaceChildren(...all) { pane.all = all; pane.box = all.at(-1); } };
  const logCtx = vm.createContext({
    el: (tag, props, ...children) => Object.assign(element(tag, props, ...children), { childNodes: [] }),
    api: async path => { logCalls.push(path); return { output: "2026-01-01T00:00:00Z hello <b>world</b>\n" }; },
    nsPath: (ns, rest = "") => "environments/" + ns + rest,
    localStorage: { getItem: () => null, setItem() {} }, document: { hidden: false },
    setTimeout: next => { logDelays.push(3000); next(); }, state: {},
  });
  vm.runInContext(piece("async function workloadLogs", "/* The catalog, and what it can go into"), logCtx);
  await logCtx.runLogs(pane, "sam-dev", { ...run1, state: "ended" }, () => logCalls.length < 3);
  assert.deepEqual(logCalls, ["environments/sam-dev/logs/job-r1"], "the log of an ended run is read once");
  assert.deepEqual(logDelays, [], "an ended run is left alone");
  assert(runTexts(pane.all[0]).some(t => t.includes("Timestamps")) && !runTexts(pane.all[0]).some(t => /Pod:|Container:/.test(t)), runTexts(pane.all[0]).join("|"));
  const logText = runTexts(pane.box).join("|");
  assert(logText.includes("2026-01-01 00:00:00Z") && logText.includes("hello <b>world</b>"), logText);
  logCalls.length = 0; logDelays.length = 0;
  await logCtx.runLogs(pane, "sam-dev", { ...run1, state: "running", ended: "" }, () => logCalls.length < 3);
  assert.equal(logCalls.length, 3, "a running run asks again");
  assert.deepEqual(logDelays, [3000, 3000], "every 3 s");

  // Catches: an ended run whose log stays empty, since its one read was skipped on a hidden page or got no answer.
  const readEnded = async (failures, hiddenFor = 0) => {
    let reads = 0, rounds = 0;
    logCtx.document.hidden = hiddenFor > 0;
    logCtx.setTimeout = next => { logCtx.document.hidden = ++rounds < hiddenFor; next(); };
    logCtx.api = async () => {
      const status = failures[reads++];
      if (status !== undefined) throw Object.assign(new Error("failed " + status), status && { status });
      return { output: "2026-01-01T00:00:00Z done\n" };
    };
    await logCtx.runLogs(pane, "sam-dev", run1, () => rounds < 10);
    return [reads, rounds, runTexts(pane.box).join("|").replace(/.*(done|failed \w+).*/, "$1")];
  };
  assert.deepEqual(await readEnded([], 2), [1, 2, "done"], "read when the page is looked at again");
  assert.deepEqual(await readEnded([0, 502]), [3, 2, "done"], "asked again until the server answers");
  assert.deepEqual(await readEnded([404]), [1, 0, "failed 404"], "that the pod is gone is final");

  // Demo: one environment with a run that goes on and one that failed with exit 1, logs for both, and stop works.
  const withRuns = await env("sam-dev");
  const going = withRuns.runs.find(r => r.state === "running"), failed = withRuns.runs.find(r => r.state === "ended" && r.exit === 1);
  assert(going && failed, JSON.stringify(withRuns.runs));
  for (const run of [going, failed]) {
    const { output } = await ask("environments/sam-dev/logs/" + run.job);
    assert.match(output, /^\d{4}-\S+ /, run.job + ": " + output);
  }
  const stopped = await ask("environments/sam-dev", { action: "stop", run: going.id });
  assert.match(stopped.output, new RegExp("run " + going.id + " is being stopped"));
  const afterStop = await env("sam-dev");
  assert.deepEqual([afterStop.runs.find(r => r.id === going.id).state, afterStop.runs.find(r => r.id === going.id).exit], ["ended", 143]);
}

// "Open in Ploceus", by all of app.js: a page of its own with the elements of index.html and answers given here.
{
  const soon = () => new Promise(r => setTimeout(r, 10));
  const open = async ({ hash = "", search = "", envs = [], items = [], teams = ["blue"], answers = {}, session = "s", tab = new Map(), local, clipboard } = {}) => {
    const sent = [], roots = [], doc = { activeElement: null, title: "", hidden: false };
    const make = tag => {
      const e = element(tag), kept = e.setAttribute;
      let own;
      Object.defineProperties(e, {
        textContent: { get: () => own ?? e.children.map(c => typeof c === "string" ? c : c.textContent).join(""), set: v => { own = undefined; e.children = v === "" ? [] : [String(v)]; } },
        childNodes: { get: () => e.children }, firstChild: { get: () => e.children[0] || null },
        isConnected: { get: () => { let at = e; for (; at.parent; at = at.parent) if (!at.parent.children.includes(at)) return false; return roots.includes(at); } },
      });
      Object.assign(e, { tagName: tag, dataset: {}, classList: { toggle() {} }, scrollIntoView() {}, focus: () => { if (!e.disabled) doc.activeElement = e; },
        setAttribute: (k, v) => { kept(k, v); if (k.startsWith("data-")) e.dataset[k.slice(5)] = v; } });
      return e;
    };
    const fixed = Object.fromEntries(["here", "nshead", "actions", "connecting", "who", "stale", "app", "scrim", "drawer", "error", "dialog"].map(id => [id, Object.assign(make("div"), { id })]));
    roots.push(...Object.values(fixed));
    Object.assign(fixed.dialog, { showModal() { this.open = true; }, close() { this.open = false; this.heard?.close?.(); this.heard = {}; } });
    let at = hash, page, tick;
    const location = { origin: "https://ploceus.example", pathname: "/", search, assign: () => {}, get hash() { return at; }, set hash(v) { if (v === at) return; at = v; setTimeout(() => page.onhashchange?.(), 0); } };
    const kept = map => ({ getItem: k => map.get(k) ?? null, setItem: (k, v) => map.set(k, String(v)), removeItem: k => map.delete(k) });
    local ||= new Map(session ? [["session", session]] : []);
    Object.assign(doc, { createElement: make, createElementNS: (_, tag) => make(tag), addEventListener() {}, querySelector: () => null, querySelectorAll: () => [], body: make("body"),
      getElementById: id => roots.flatMap(beneath).find(e => e.id === id) || null });
    const view = { workloads: [], repos: {}, deploys: {}, runs: [], times: {}, closed: false, infra: { version: "", components: [], shared: [] } };
    const given = { place: { cluster: true, deploys: true }, me: { login: "ada", teams }, jobs: [], environments: envs, catalog: items, "catalog/organisations": [], teams: [], session: { session: "s" }, login: { url: "https://gh.test", key: "k" }, ...answers };
    page = vm.createContext({
      document: doc, location, localStorage: kept(local), sessionStorage: kept(tab), navigator: { clipboard }, getSelection: () => ({ selectAllChildren: e => { page.selected = e; } }),
      history: { replaceState: (_, __, url) => { at = url.includes("#") ? url.slice(url.indexOf("#")) : ""; } },
      fetch: async (path, init) => {
        const name = path.slice(5);
        sent.push([init.method || "GET", name]);
        let body = name in given ? given[name] : name.startsWith("environments/") ? view : {};
        if (typeof body === "function") body = await body(init.body && JSON.parse(init.body));
        const status = body instanceof Error ? 500 : 200;
        return { ok: status === 200, status, json: async () => structuredClone(body), text: async () => body.message };
      },
      setInterval: f => { tick = f; }, setTimeout: () => 0, clearTimeout() {}, AbortSignal: { timeout: () => undefined }, URLSearchParams, innerWidth: 800, innerHeight: 600,
    });
    page.window = page;
    vm.runInContext(app, page);
    await soon();
    const all = id => beneath(fixed[id]).filter(e => typeof e === "object");
    const buttons = (id = "app") => all(id).filter(e => e.tag === "button");
    return {
      sent, local, tab, given, fixed, doc, location, get page() { return page; },
      // What the page itself says: the bar is another matter.
      text: () => all("app").flatMap(e => [...(e.children.filter(c => typeof c === "string"))]).join("|"),
      all, buttons, names: () => buttons().map(b => b.textContent), press: async (name, id) => { const b = buttons(id).find(b => (b["aria-label"] || b.textContent) === name); assert(b, `no button "${name}": ${buttons(id).map(b => b["aria-label"] || b.textContent)}`); await b.onclick({ currentTarget: b }); await soon(); },
      poll: async () => { tick(); await soon(); },
      // The row of the panel that stands open, and what has the focus.
      row: () => all("drawer").filter(e => (e.className || "").split(" ").includes("open") && e.className.startsWith("item")).map(e => e.textContent).join("|"),
    };
  };
  const env = (name, team = "blue", more) => ({ name, team, may: ["change"], ...more });
  const item = (name, repository, ...teams) => ({ name, repository, teams: teams.length ? teams : ["blue"], needs: [], description: "", owner: "", version: "", branch: "main", blocker: "" });
  const shop = item("shop", "https://github.com/example/shop"), link = "#/repo/github.com/example/shop";
  const onlyReads = p => assert.deepEqual(p.sent.filter(([method]) => method !== "GET"), []);

  // Catches: a link that deploys or makes something by itself, or that sends somebody with one environment on.
  for (const envs of [[env("dev")], [env("dev"), env("test")]]) {
    const p = await open({ hash: link, envs, items: [shop] });
    await p.poll();
    assert.deepEqual([p.names(), p.location.hash, p.fixed.drawer.dataset.panel, p.doc.title], [envs.map(e => e.name), link, undefined, "shop - Ploceus"]);
    assert(p.text().includes("github.com/example/shop"), p.text());
    onlyReads(p);
  }
  // Catches: the other repository of two with one name, on the page or in the row that opens.
  {
    const two = [item("shop", "https://git.example/green/shop", "blue", "green"), item("shop", "https://git.example/Blue/shop.git", "blue")];
    const p = await open({ hash: "#/repo/GIT.example/Blue/shop", envs: [env("dev")], items: two });
    await p.press("dev");
    assert(p.row().includes("/Blue/shop") && !p.row().includes("green"), p.row());
    const g = await open({ hash: "#/repo/git.example/green/shop", envs: [env("dev"), env("g-dev", "green")], teams: ["blue", "green"], items: [two[0], { ...two[1], teams: ["blue"] }] });
    assert.deepEqual(g.names(), ["dev", "g-dev"]);
    // Only at github.com the path counts in any case.
    const c = await open({ hash: "#/repo/git.example/blue/shop", envs: [env("dev")], items: two });
    assert.deepEqual(c.names(), []);
    const hub = await open({ hash: "#/repo/GitHub.com/Example/SHOP", envs: [env("dev")], items: [shop] });
    assert.deepEqual(hub.names(), ["dev"]);
  }
  // Catches: an environment that can't get it: closed, of another team, only to look at, not of a team.
  {
    // Catches: your own among those of others, for who may change them all.
    const all = await open({ hash: link, items: [shop], answers: { me: { login: "ada", admin: true, teams: ["blue"] } }, envs: [env("ann", "blue", { owner: "ann" }), env("zoe", "blue", { owner: "ada" })] });
    assert.deepEqual(all.names(), ["zoe", "ann"]);
    const p = await open({ hash: link, items: [shop], teams: ["blue", "green"], envs: [env("fine"), env("shut", "blue", { closed: true }), env("green-dev", "green"), env("look", "blue", { may: [] }), env("loose", "")] });
    assert.deepEqual(p.names(), ["fine"]);
  }
  // Catches: a button that leads elsewhere: another environment, a panel on another row, or no focus on the version.
  {
    const p = await open({ hash: link, envs: [env("dev"), env("test")], items: [item("orders", "https://github.com/example/orders"), shop] });
    await p.press("test");
    assert.deepEqual([p.location.hash, p.fixed.drawer.dataset.panel], ["#/ns/test", "workspace"]);
    assert(p.fixed.drawer.textContent.includes("Workspace: test") && p.row().includes("github.com/example/shop"), p.row());
    assert.equal(p.doc.activeElement.className, "branch");
    await p.poll();
    assert.deepEqual([p.fixed.drawer.dataset.panel, p.doc.activeElement.className], ["workspace", "branch"]);
    onlyReads(p);
    // Catches: the panel that opens again, or on another environment, after it was closed.
    p.page.closePanel();
    p.location.hash = "#/ns/dev";
    await soon();
    await p.poll();
    assert.equal(p.fixed.drawer.dataset.panel, undefined);
    // Catches: leaving the page and finding it still standing, or its link drawing nothing the second time.
    p.location.hash = link;
    await soon();
    assert.deepEqual(p.names(), ["dev", "test"]);
  }
  // Catches: a page that tells apart what isn't in the catalog from what another team has.
  {
    const absent = await open({ hash: link, envs: [env("dev")] });
    const theirs = await open({ hash: link, envs: [env("dev")], items: [{ ...shop, teams: ["green"] }] });
    assert.equal(theirs.text(), absent.text());
    assert.deepEqual([theirs.names(), absent.names(), theirs.doc.title], [[], [], absent.doc.title]);
    assert(absent.text().includes("This repository can't be deployed here by you") && absent.text().includes("ploceus-catalog"), absent.text());
  }
  // Catches: text of a link that becomes markup, an address or a request, or that stretches the page.
  for (const hash of ["#/repo/<img src=x onerror=alert(1)>", "#/repo/javascript:alert(1)", "#/repo/%/%E0%A4%A", "#/repo/github.com/" + "a".repeat(5000), "#/repo/", "#/repo"]) {
    const p = await open({ hash, envs: [env("dev")], items: [shop] });
    assert(p.text().includes("This repository can't be deployed here by you"), hash + ": " + p.text());
    const [shown] = p.all("app").filter(e => e.tag === "p");
    assert(shown.textContent.length <= 200 && hash.replace("#/repo/", "").replace("#/repo", "").startsWith(shown.textContent), shown.textContent);
    assert(!p.all("app").some(e => e.tag === "img" || e.tag === "a" || "href" in e || "innerHTML" in e), hash);
    assert.deepEqual([...new Set(p.sent.map(s => s[1]))].sort(), ["catalog", "environments", "jobs", "me", "place"], hash);
    onlyReads(p);
  }
  // Catches: a poll that takes a button or the focus away, and a list that doesn't follow the environments.
  {
    const p = await open({ hash: link, envs: [env("dev"), env("test")], items: [shop] });
    const second = p.buttons()[1];
    second.focus();
    await p.poll();
    await p.poll();
    assert(p.buttons()[1] === second && p.doc.activeElement === second, "a poll drew the buttons anew");
    p.given.environments = [env("dev"), env("new"), env("test")];
    await p.poll();
    assert.deepEqual([p.names(), p.doc.activeElement.textContent, p.doc.activeElement.isConnected], [["dev", "new", "test"], "test", true]);
    p.given.environments = [env("dev")];
    await p.poll();
    assert.deepEqual([p.names(), p.doc.activeElement.className], [["dev"], "stack"]);
  }
  // Catches: the link lost by signing in.
  {
    const out = await open({ hash: link, envs: [env("dev")], items: [shop], session: "" });
    await out.press("Sign in");
    const back = await open({ search: "?code=c&state=s", hash: "", envs: [env("dev")], items: [shop], session: "", tab: out.tab });
    assert.deepEqual([back.location.hash, back.names()], [link, ["dev"]]);
  }
  // Catches: "Copy link" giving a link that doesn't come back to the same row, for names that need care; none where
  // there is no address; and "Copied" where nothing was.
  {
    const items = [item("one", "https://github.com/Example/my.shop.git"), item("two", "https://git.example:8443/team/my%20repo(2)"), item("three", "")];
    let copied;
    const p = await open({ hash: "#/ns/dev", envs: [env("dev")], items, clipboard: { writeText: async t => { copied = t; } } });
    p.page.openWorkspace("dev");
    await soon();
    const links = () => p.buttons("drawer").filter(b => b.textContent === "Copy link").map(b => [b["aria-label"], b.title]);
    assert.deepEqual(links(), [], "a button in a row that isn't open");
    await p.press("Deploy three", "drawer");
    assert.deepEqual(links(), []);
    for (const i of items.slice(0, 2)) {
      await p.press("Deploy " + i.name, "drawer");
      assert.deepEqual(links(), [["Copy link for " + i.name, "Markdown for the README of this repository"]]);
      assert(!p.fixed.drawer.textContent.includes("Copied"), "a row says what another one did");
      await p.press("Copy link for " + i.name, "drawer");
      assert(p.fixed.drawer.textContent.includes("Copied"), "nothing says it was copied");
      const [, address] = copied.match(/^\[Open in Ploceus\]\((https:\/\/ploceus\.example\/#\/repo\/[^()\s]+)\)$/) || [];
      assert(address, copied);
      const there = await open({ hash: address.slice(address.indexOf("#")), envs: [env("dev")], items });
      await there.press("dev");
      assert(there.row().startsWith(i.name) && there.row().includes(i.repository), `${copied}: ${there.row()}`);
    }
    const none = await open({ hash: "#/ns/dev", envs: [env("dev")], items });
    none.page.openWorkspace("dev");
    await soon();
    await none.press("Deploy one", "drawer");
    await none.press("Copy link for one", "drawer");
    assert.equal(none.page.selected.textContent, "[Open in Ploceus](https://ploceus.example/#/repo/github.com/Example/my.shop)");
    assert(!none.page.selected.hidden && none.fixed.drawer.textContent.includes("the text is selected"), "what is selected can't be seen");
    // Catches: the page or the button on your own machine, where a link leads nobody else anywhere.
    const own = await open({ hash: "#/repo/github.com/Example/my.shop", envs: [env("dev")], items, answers: { place: { cluster: false, deploys: true } } });
    assert.equal(own.location.hash, "#/ns/dev");
    own.page.openWorkspace("dev");
    await soon();
    await own.press("Deploy one", "drawer");
    assert(!own.buttons("drawer").some(b => b.textContent === "Copy link"), "a link to your own machine");
  }
  // Catches: no way on where no environment fits, and a new one that leads away or isn't listed.
  {
    const made = [];
    const p = await open({ hash: link, items: [shop], answers: { "environments/new": body => { made.push(body); p.given.environments = [env("new")]; return {}; } } });
    assert.deepEqual(p.names(), ["New environment"]);
    await p.press("New environment");
    const form = p.all("dialog").find(e => e.tag === "form");
    p.all("dialog").find(e => e.name === "name").value = "new";
    p.all("dialog").find(e => e.tag === "select").value = "blue";
    await form.onsubmit({ preventDefault() {} });
    await soon();
    assert.deepEqual([made, p.location.hash, p.names()], [[{ action: "create", team: "blue" }], link, ["new"]]);
    // Who is in no team that may get it is offered none.
    const no = await open({ hash: link, items: [{ ...shop, teams: ["all"] }], teams: [] });
    assert.deepEqual(no.names(), []);
    assert(no.text().includes("None of your environments can get it."), no.text());
  }
  // Catches: "New environment" where a new one wouldn't help either.
  {
    const p = await open({ hash: link, envs: [env("dev")], items: [{ ...shop, blocker: "the address can't be read" }] });
    assert(p.text().includes("the address can't be read"), p.text());
    assert.deepEqual(p.names(), []);
    const off = await open({ hash: link, envs: [env("dev")], items: [shop], answers: { place: { cluster: true, deploys: false } } });
    assert(off.text().includes("Deploys can't be started from this page."), off.text());
    assert.deepEqual(off.names(), []);
  }
  // Catches: "can't be deployed" while the catalog isn't read, and a failure to read it that says nothing or stays.
  {
    let release;
    const p = await open({ hash: link, envs: [env("dev")], answers: { catalog: () => new Promise(r => { release = r; }) } });
    assert(p.text().includes("Reading the catalog") && !p.text().includes("can't be deployed"), p.text());
    release(new Error("the catalog is away"));
    await soon();
    assert(p.text().includes("the catalog is away") && !p.text().includes("can't be deployed"), p.text());
    assert.deepEqual(p.names(), ["Try again"]);
    p.given.catalog = [shop];
    await p.press("Try again");
    assert.deepEqual(p.names(), ["dev"]);
  }
}

// Catches: the page of a sleeping service asking while it is hidden, asking by itself again and again, reloading too
// early or too late, and never offering another try.
{
  const page = read("../internal/visit/door.html");
  const scriptAt = page.indexOf("<script>"), scriptEnd = page.indexOf("</script>", scriptAt);
  assert(scriptAt >= 0 && scriptEnd > scriptAt, "door.html has no script");
  const script = page.slice(scriptAt + "<script>".length, scriptEnd);
  assert(page.includes("It didn't wake.") && page.includes(">Try again<"), "the page has no way to try again");
  const flush = () => new Promise(resolve => setTimeout(resolve, 0));
  const answer = (body, { status = 200, door = true } = {}) => ({
    status,
    headers: { get: name => door && name === "X-Ploceus-Door" ? "1" : null },
    json: async () => body,
  });
  const open = (visibility, reply) => {
    const calls = [], timers = [], listeners = {};
    const document = {
      visibilityState: visibility,
      elements: {
        state: { textContent: "" },
        late: { hidden: true },
        again: { hidden: true, addEventListener(type, fn) { this.click = fn; } },
      },
      getElementById(id) { return this.elements[id]; },
      addEventListener(type, fn) { (listeners[type] ||= []).push(fn); },
    };
    const context = {
      document, location: { reload: () => context.reloaded++ }, reloaded: 0,
      Date: { now: () => context.now }, now: Date.now(),
      setInterval: (fn, ms) => { timers.push({ fn, ms }); return timers.length; },
      clearInterval: () => {},
      fetch: async (url, init) => { calls.push([url, init]); return reply(calls.length, url, init); },
    };
    vm.createContext(context);
    vm.runInContext(script, context);
    return {
      context, calls, timers, listeners, document, elements: document.elements,
      tick: async (ms = 0) => { context.now += ms; for (const one of timers) one.fn(); await flush(); },
    };
  };
  const posts = (p, calls = p.calls) => calls.filter(([, init]) => init?.method === "POST").length;

  // A page that is loaded ahead wakes nothing; a visible one sends one POST and then only asks.
  {
    const p = open("hidden", () => answer({ state: "asleep" }));
    await flush();
    assert.deepEqual([p.calls.length, p.timers.length], [0, 0], "a hidden page asked");
    p.document.visibilityState = "visible";
    for (const one of p.listeners.visibilitychange) one();
    await flush();
    assert.deepEqual([posts(p), p.timers.length], [1, 1], "a visible page didn't send one POST");
    assert.equal(p.calls.find(([, init]) => init?.method === "POST")[1].headers["X-Ploceus-Visit"], "1");
    for (let i = 0; i < 4; i++) await p.tick(2000);
    assert.equal(posts(p), 1, "a poll sent another POST");
    assert(p.calls.every(([, init]) => init?.redirect === "manual"), "a fetch follows a redirect");
  }

  // Catches: a page that doesn't show how far it is, a poll of a hidden tab, and a POST when the tab comes back.
  {
    const lines = {
      asleep: "Waking it up.",
      queued: "In the queue: it starts once there is room and what it needs runs.",
      starting: "Starting.",
      slow: "It takes longer than usual. Whoever deployed it sees why in Ploceus.",
    };
    let state = "asleep";
    const p = open("visible", (n, url, init) => init?.method === "POST" ? answer(null, { status: 202 }) : answer({ state }));
    await flush();
    assert.equal(p.elements.state.textContent, lines.asleep, "the page doesn't show how far it is");
    for (const name of ["queued", "starting", "slow"]) {
      state = name;
      await p.tick(2000);
      assert.equal(p.elements.state.textContent, lines[name], "the page doesn't show " + name);
    }
    p.document.visibilityState = "hidden";
    const asked = p.calls.length;
    await p.tick(2000);
    assert.equal(p.calls.length, asked, "a hidden tab asked");
    p.document.visibilityState = "visible";
    for (const one of p.listeners.visibilitychange) one();
    await flush();
    assert.equal(posts(p), 1, "coming back sent another POST");
  }

  // Thirty seconds of asleep give the message and the button, and still no POST by itself.
  {
    const p = open("visible", (n, url, init) => init?.method === "POST" ? answer(null, { status: 202 }) : answer({ state: "asleep" }));
    await flush();
    assert.deepEqual([p.elements.late.hidden, p.elements.again.hidden], [true, true], "the button came at once");
    for (let i = 0; i < 14; i++) await p.tick(2000);
    assert.deepEqual([p.elements.late.hidden, p.elements.again.hidden], [true, true], "the button came too early");
    await p.tick(2000);
    assert.deepEqual([p.elements.late.hidden, p.elements.again.hidden], [false, false], "30 s asleep gave no button");
    assert.equal(posts(p), 1, "it asked again by itself");
    p.elements.again.click();
    await flush();
    assert.equal(posts(p), 2, "Try again sent no POST");
    assert.deepEqual([p.elements.late.hidden, p.elements.again.hidden], [true, true], "Try again kept the message");
  }

  // An answer without the door header is the service again: a 200 reloads now, a 502, 503 or 504 after thirty
  // seconds at most, and a redirect that the door's policy blocks at once.
  for (const status of [502, 503, 504]) {
    const p = open("visible", (n, url, init) => init?.method === "POST" ? answer(null, { status: 202 }) : answer(null, { status, door: false }));
    await flush();
    assert.equal(p.context.reloaded, 0, "reloaded on the first " + status);
    for (let i = 0; i < 14; i++) await p.tick(2000);
    assert.equal(p.context.reloaded, 0, "reloaded before 30 s on " + status);
    await p.tick(2000);
    assert.equal(p.context.reloaded, 1, "didn't reload after 30 s on " + status);
  }
  {
    const p = open("visible", (n, url, init) => init?.method === "POST" ? answer(null, { status: 202 }) : answer(null, { status: 0, door: false }));
    await flush();
    assert.equal(p.context.reloaded, 1, "a redirect that the policy blocks didn't reload");
  }
  {
    // Catches: two waits short of 30 s counted as one long one.
    let away = true;
    const p = open("visible", (n, url, init) => {
      if (init?.method === "POST") return answer(null, { status: 202 });
      return away ? answer(null, { status: 503, door: false }) : answer({ state: "queued" });
    });
    await flush();
    for (let i = 0; i < 5; i++) await p.tick(2000);
    away = false;
    await p.tick(2000);
    away = true;
    for (let i = 0; i < 5; i++) await p.tick(2000);
    assert.equal(p.context.reloaded, 0, "reloaded before 30 s");
    for (let i = 0; i < 5; i++) await p.tick(2000);
    assert.equal(p.context.reloaded, 0, "two short waits were counted as one long");
    for (let i = 0; i < 6; i++) await p.tick(2000);
    assert.equal(p.context.reloaded, 1, "didn't reload 30 s after the door answered");
  }
  {
    const p = open("visible", (n, url, init) => init?.method === "POST" ? answer(null, { status: 202 }) : answer({ state: "asleep" }, { door: false }));
    await flush();
    assert.equal(p.context.reloaded, 1, "a 200 without the door header didn't reload");
  }

  // A network error is no answer: it asks on, and reloads nothing.
  {
    const p = open("visible", (n, url, init) => {
      if (init?.method === "POST") return answer(null, { status: 202 });
      throw new Error("away");
    });
    await flush();
    const asked = p.calls.length;
    await p.tick(2000);
    assert.deepEqual([p.calls.length, p.context.reloaded], [asked + 1, 0], "a network error stopped the questions");
  }
}

console.log(`ok: ${calls} calls, ${actions.size} actions (${[...actions].join(", ")})`);
