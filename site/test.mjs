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
  e.setSelectionRange = (from, to) => { e.selectionStart = from; e.selectionEnd = to; };
  e.addEventListener = (what, at) => { (e.heard ||= {})[what] = at; };
  e.closest = selector => (e.className || "").split(" ").includes(selector.replace(/^\./, "")) ? e : e.parent?.closest?.(selector) || null;
  e.style = {}; // the page writes where a menu hangs
  e.getBoundingClientRect = () => e.rect || { left: 0, top: 0, right: 0, bottom: 0, width: 0, height: 0 }; // no layout: a check says where it stands
  e.remove = () => { const i = (e.parent?.children || []).indexOf(e); if (i >= 0) e.parent.children.splice(i, 1); };
  e.after = node => { const p = e.parent; if (!p) return; p.children.splice(p.children.indexOf(e) + 1, 0, node); node.parent = p; }; // the menu a button opens stands next to it
  return e;
}, box = element("article");
Object.assign(box, { replaceChildren: (...all) => { box.children = all; }, querySelector: () => null });
Object.assign(model, { el: element, $: () => box, route: () => ({ key: "env/shop" }), badge: () => "", button: () => "", guarded: f => f, deployLogs: async () => {}, document: {} });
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

// Catches: the server's page offers what only a laptop can, or its Local panel breaks for want of what is on localhost.
vm.runInContext(piece("const panelHead", "function emptyPage()"), model);
Object.assign(model, { button: (text, _, onclick, props = {}) => ({ textContent: text, ...props, children: [] }), searchBox: () => element("div"), closePanel: () => {} });
model.route = () => ({ key: "env/shop", ns: "sam-dev" });
Object.assign(state, { cluster: true, noDeploys: true, view: { ...healthy, local: undefined } });
const local = vm.runInContext("panels.local()", model).flatMap(texts).join("|");
assert(local.includes("ploceus connect -n sam-dev") && !local.includes("|Connect|"), local);
// Catches: a command block without the way to the credentials it needs (a sign-in for an environment of a person, a file
// for one without), or a deploy offered to a global admin that the command refuses.
const beforeCommands = { envs: state.envs, me: state.me };
const commands = (team, admin) => { // no "person", as for who it is shared with
  Object.assign(state, { envs: [{ name: "sam-dev", team }], me: { admin } });
  const shown = vm.runInContext("panels.local()", model).flatMap(texts);
  return [shown.filter(t => t.startsWith("ploceus ")).map(t => t.split(" ").slice(1, t.includes("env create") ? 3 : 2).join(" ")).join(), shown.join("|")];
};
assert.equal(commands("blue", false)[0], "login,deploy,connect,run,push");
assert.equal(commands(undefined, false)[0], "env create,deploy,connect,run,push");
assert.equal(commands(undefined, true)[0], "env create,deploy,connect,run,push");
const [leftForAdmin, saidToAdmin] = commands("blue", true);
assert.equal(leftForAdmin, "login,connect,run");
assert(saidToAdmin.includes('"Deploy repo"'), saidToAdmin);
// Catches: the command for credentials, run as shown, drops the times of an environment without a word about it.
assert(commands(undefined, false)[1].includes("--delete-after"));
Object.assign(state, beforeCommands);
const redrawn = () => { model.detail.shown = ""; model.detail("sam-dev"); return texts(box); };
assert(!redrawn().includes("Remove"), texts(box).join("|"));
Object.assign(state, { cluster: false, noDeploys: false, view: healthy });
assert(redrawn().includes("Remove"), "the laptop keeps Remove"); // or the check above proves nothing
// Catches: a button that connects to a closed environment in which something sleeps, which is refused; or none although
// nothing there sleeps.
const connectButton = (closed, asleep, queued) => {
  Object.assign(state, { envs: [{ name: "sam-dev", closed }], view: { ...healthy, local: { on: false, ports: {} }, workloads: healthy.workloads.map(w => ({ ...w, asleep, queued })) } });
  return vm.runInContext("panels.local()", model).flatMap(texts).includes("Connect");
};
const envsBefore = state.envs;
assert.deepEqual([connectButton(false, true), connectButton(true, false), connectButton(true, true), connectButton(true, true, "waits for its turn")], [true, true, false, true]);
Object.assign(state, { envs: envsBefore, view: healthy });

// Catches: the catalog of the server not shown, an entry without its reason, or a button that deploys what the server
// can't, there or on the page of a repository that the catalog names.
const listed = { name: "shop", description: "", needs: [], repository: "https://git.example/team/shop", branch: "main", blocker: "" };
Object.assign(state, { cluster: true, noDeploys: true, items: [listed, { ...listed, name: "typo", repository: "", branch: "", blocker: "the entry can't be read" }] });
vm.runInContext(piece("const repoRow", "function deploySheet("), model);
model.deployAway = ns => "ploceus deploy <folder> -n " + ns;
Object.assign(model, { api: () => new Promise(() => {}), fail: () => {} }); // what the panel reads again is checked below
const shown = vm.runInContext("panels.catalog()", model).flatMap(texts).join("|");
assert(shown.includes(listed.repository) && shown.includes("Branch: main") && shown.includes("the entry can't be read") && !/\|Deploy(\||$)/.test(shown), shown);
assert(!redrawn().includes("Deploy again"), texts(box).join("|"));
// Catches: the sheet of the server asks for branches, which only a laptop can list, or sends no branch.
const made = [], sheetCalls = [];
const sheet = { replaceChildren: () => {}, showModal() {}, close() {} };
const before = { el: model.el, $: model.$ };
Object.assign(model, { api: path => { sheetCalls.push(path); return new Promise(() => {}); }, el: (tag, props, ...children) => { const e = Object.assign(element(tag, props, ...children), { tagName: tag, focus() {} }); made.push(e); return e; },
  $: () => sheet, guarded: f => f, fail: () => {} });
vm.runInContext(piece("function deploySheet(", "/* Small dialogs */"), model);
state.noDeploys = false;
const envsOfBefore = state.envs;
state.envs = [{ name: "sam-dev", team: "blue", may: ["change"] }];
listed.teams = ["blue"];
model.deploySheet("sam-dev", "shop");
assert.deepEqual(sheetCalls, ["catalog", "catalog/organisations"]);
assert.equal(made.find(e => e.tagName?.toLowerCase() === "input")?.value, "main", "the branch of the catalog");
// Catches: the sheet offering what only another team may deploy, or an environment of another team for what is chosen.
const environment = (name, team) => ({ name, team, may: ["change"] }), repository = (name, ...teams) => ({ ...listed, name, teams });
state.envs = [environment("sam-dev", "blue"), environment("green-dev", "green"), environment("old-dev", undefined), environment("red-dev", "<b>red</b>")];
state.items = [repository("ours", "blue"), repository("everybodys", "all"), repository("theirs", "green")];
const openSheet = (at, preset) => {
  made.length = 0;
  model.deploySheet(at, preset);
  const list = made.find(e => e.className === "list"), target = made.find(e => e.tagName === "select");
  return {
    offered: () => list.children.filter(c => c.onclick).map(c => texts(c.children[0])[0]), says: () => list.children.at(-1).textContent,
    pick: name => list.children.find(c => c.onclick && texts(c.children[0])[0] === name).onclick(), targets: () => target.children.map(o => o.value),
    chosen: () => made.filter(e => e.tagName === "h2").map(e => e.textContent).slice(1),
  };
};
assert.deepEqual(openSheet("green-dev").offered(), ["everybodys", "theirs"]); // or the check below proves nothing
let open = openSheet("sam-dev", "theirs");
assert.deepEqual([open.offered(), open.chosen()], [["ours", "everybodys"], []]);
open.pick("ours");
assert.deepEqual(open.targets(), ["sam-dev"]);
open.pick("everybodys");
assert.deepEqual(open.targets(), ["sam-dev", "green-dev", "red-dev"]);
// Catches: a deploy without the address that the sheet showed, or with that of the repository of another team.
state.items = [{ ...repository("shop", "green"), repository: "https://git.example/green/shop" }, { ...repository("shop", "blue"), repository: "https://git.example/blue/shop" }];
{
  const bodies = [], was = { act: model.act, closePanel: model.closePanel, go: model.go, refresh: model.refresh };
  Object.assign(model, { act: async (ns, body) => bodies.push([body.repo, body.repository]), closePanel() {}, go() {}, refresh: async () => {} });
  openSheet("sam-dev", "shop");
  await made.find(e => e.tagName === "form").onsubmit({ preventDefault() {} });
  assert.deepEqual(bodies, [["shop", "https://git.example/blue/shop"]]);
  Object.assign(model, was);
}
// Catches: an empty sheet without a word on why and who changes that, or a name of a team read as markup.
state.items = [repository("theirs", "green")];
assert.match(openSheet("red-dev").says(), /none ready for team <b>red<\/b>\. A cluster admin names the teams/);
assert.match(openSheet("old-dev").says(), /only into environments of a team.*ploceus deploy <folder> -n old-dev$/);
assert.match(openSheet("green-dev").says(), /^0 other repos/);
assert(made.every(e => !("innerHTML" in e)));
Object.assign(model, before);
// Catches: "Deploy" in the catalog or "Deploy again" for what no environment of who looks takes, a "Deploy" that opens
// the sheet of an environment that doesn't take it, or the teams of a repository shown to who is no global admin.
const sheets = [], sheetFor = model.deploySheet, buttonFor = model.button;
model.button = (text, _, onclick) => { buttons.push({ text, onclick }); return text; };
model.deploySheet = (...at) => sheets.push(at);
model.last = () => "sam-dev";
const catalogWith = (...items) => { state.items = items; buttons.length = 0; return vm.runInContext("panels.catalog()", model).flatMap(texts); };
state.me = { admin: false };
assert(!catalogWith(repository("theirs", "elsewhere")).includes("Deploy"));
assert(catalogWith(repository("theirs", "green")).includes("Deploy"));
buttons.find(b => b.text === "Deploy").onclick();
assert.deepEqual(sheets, [["green-dev", "theirs"]]);
assert(!catalogWith(repository("theirs", "green")).some(t => t.startsWith("Teams:")));
state.me = { admin: true };
assert(catalogWith(repository("theirs", "green", "<b>red</b>")).includes("Teams: green, <b>red</b>"));
state.items = [repository("shop", "green")];
assert(!redrawn().includes("Deploy again"), texts(box).join("|"));
state.items = [{ ...repository("shop", "green"), repository: "https://git.example/green/shop" }, { ...repository("shop", "blue"), repository: "https://git.example/blue/shop" }];
assert(redrawn().includes("Deploy again") && texts(box).some(t => t === "https://git.example/blue/shop"), texts(box).join("|")); // Catches: the other team's
state.items = [repository("shop", "blue")];
assert(redrawn().includes("Deploy again"), texts(box).join("|"));
Object.assign(model, { deploySheet: sheetFor, button: buttonFor });
Object.assign(state, { envs: envsOfBefore, me: undefined, items: [listed] });
Object.assign(model, before);
state.noDeploys = true;
Object.assign(state, { cluster: false, noDeploys: false });
assert(redrawn().includes("Deploy again"), "the laptop keeps Deploy again"); // or the check above proves nothing
assert(vm.runInContext("panels.catalog()", model).flatMap(texts).includes("Deploy"), "the laptop keeps Deploy");
state.items = [];
// Catches: a server's page that says nothing of the organisations or reads nothing anew, one on a laptop that asks what
// only the server has, a search that is lost when the answer comes, a sheet without the address, or a choice and what
// was typed beside it that the answer takes away.
{
  const asked = [], answers = {}, was = { el: model.el, $: model.$, api: model.api, searchBox: model.searchBox, fail: model.fail, guarded: model.guarded };
  const answered = () => new Promise(next => setTimeout(next, 0));
  let search, made = [];
  const organisations = [{ name: "example", repositories: 42, readAt: "2030-01-01T12:05:00Z", nextAt: "2030-01-01T12:15:00Z" },
    { name: "other", repositories: 0, problem: "GitHub answers with status 500", nextAt: "2030-01-01T12:20:00Z" }];
  const clock = momentOf; // of another day, so with its date
  Object.assign(model, { fail: e => { throw e; }, guarded: f => f, $: () => ({ replaceChildren() {}, showModal() {}, close() {} }),
    api: path => { asked.push(path); return Promise.resolve(answers[path] || []); },
    searchBox: (_, oninput) => { search = oninput; return element("div"); },
    el: (tag, props, ...children) => { const e = Object.assign(element(tag, props, ...children), { tagName: tag, focus() {} }); made.push(e); return e; } });
  const shop = repository("shop", "all"), tool = repository("tool", "all");
  Object.assign(state, { cluster: true, me: {}, items: [shop], organisations: undefined, envs: [environment("sam-dev", "blue")] });
  answers.catalog = [shop, tool];
  answers["catalog/organisations"] = organisations;
  const panel = vm.runInContext("panels.catalog()", model);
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
  asked.length = 0, made = [];
  answers.catalog = [{ ...shop }, { ...tool }];
  model.deploySheet("sam-dev", "shop");
  const branch = made.find(e => e.tagName === "input"), options = made.find(e => e.className === "options");
  branch.value = "typed";
  await answered();
  assert.deepEqual(asked, ["catalog", "catalog/organisations"]);
  assert(texts(options).includes(shop.repository), texts(options).join("|"));
  assert.equal(branch.value, "typed");
  // One that the answer brings for the first time is chosen then.
  asked.length = 0, made = [];
  state.items = [];
  model.deploySheet("sam-dev", "tool");
  await answered();
  assert(texts(made.find(e => e.className === "options")).includes(tool.repository));
  const today = new Date(now).toISOString();
  assert.equal(model.organisationSays({ name: "example", repositories: 1, readAt: today }), `example: 1 repository, read at ${momentOf(today).split(", ")[1]}`);
  // The organisations that can't be asked keep the catalog that can.
  state.items = [];
  model.fail = () => {};
  model.api = path => path === "catalog" ? Promise.resolve([tool]) : Promise.reject(new Error("away"));
  vm.runInContext("panels.catalog()", model);
  await answered();
  assert.deepEqual(state.items, [tool]);
  model.api = path => { asked.push(path); return Promise.resolve(answers[path] || []); };
  asked.length = 0;
  Object.assign(state, { cluster: false });
  vm.runInContext("panels.catalog()", model);
  model.deploySheet("sam-dev", "shop");
  assert.deepEqual(asked.filter(p => p.startsWith("catalog")), []);
  Object.assign(model, was);
  Object.assign(state, { items: [], organisations: undefined, me: undefined });
}

// Catches: a page that doesn't heed where it comes from, so the server's offers to deploy and asks nobody to sign in, or
// holds back what the server can do: make, keep and delete.
let menu, asked = 0;
const more = { setAttribute() {}, after: m => { menu = m; } };
Object.assign(model, { $: id => id === "menu" ? null : more, document: { addEventListener() {} }, setTimeout: () => 0, localStorage: { getItem: () => null }, guarded: f => f,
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
assert.equal(vm.runInContext('deployButton("sam-dev").disabled', model), true);
const offered = () => { menu = null; model.closeMenu(); model.environmentMenu("sam-dev"); return texts(menu).join("|"); };
assert(/Keep forever\|Clean up\|New environment\|Delete environment/.test(offered()) && /Sleep|Wake/.test(offered()), offered());
// Catches: times offered to who may not set them, or not to who may.
assert(offered().includes("Times|Keep forever"), offered());
state.envs[0].may = ["change", "own"];
assert(!offered().includes("Times"), offered());
state.envs[0].may = ["change", "own", "times"];
Object.assign(state, { cluster: false, noDeploys: false });
assert(!vm.runInContext('deployButton("sam-dev").disabled', model), "the laptop can deploy");
// Catches: the server's page offers no new environment in the choice, doesn't say that it comes without credentials, or
// takes whoever makes one for its owner.
let dialog;
const stored = {};
Object.assign(model, { dialog: (title, submit, onsubmit, ...content) => { dialog = { onsubmit, content: content.filter(Boolean) }; }, act: async () => {}, go: () => {},
  localStorage: { getItem: () => "alice", setItem: (key, value) => { stored[key] = value; } } });
vm.runInContext(piece("const envSelect", "// An environment that the server may not") + piece("function valueForm(", "// What was left empty") + piece("function formDialog(", "const closeButton") + piece("const rule", "/* Panels slide"), model);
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
const choice = texts(vm.runInContext('envSelect("sam-dev")', model)).join("|");
assert(choice.includes("New environment..."), choice);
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
const told_of = [];
Object.assign(state, { cluster: true });
Object.assign(model, { api: async () => { throw new Error("who may sign in can't be read; try again"); }, fail: e => told_of.push(e.message) });
model.dialog = () => told_of.push("a dialog");
await model.newDialog();
assert.deepEqual(told_of, ["who may sign in can't be read; try again"]);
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
    state: { cluster: true }, turn: 0, URLSearchParams, Error, el: element, button: (text, _, onclick) => Object.assign(element("button", { textContent: text }), { onclick }),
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
    piece("const isAdmin", "async function requests(") + piece("let menuButton", "function environmentMenu("), page);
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
assert.deepEqual(v.menu().children.map(e => e.textContent), ["Sign out"], "no Admin for who isn't one");
// Catches: signing out that leaves the session in the browser, or a page that stays as it was.
await v.menu().children[0].onclick();
assert.deepEqual([v.sent.at(-1)[0], v.local.size, v.page.state.signedOut, v.nav.hidden], ["/api/signout", 0, true, true]);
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
  const page = vm.createContext({ state: { cluster: true }, location, el: element, requests: async () => {}, drawEnvironments: () => {}, drawBell: () => {}, guarded: f => f, document: { querySelector: () => ({ hidden: false }) }, fail: () => {},
    button: (text, _, onclick) => Object.assign(element("button", { textContent: text }), { onclick }),
    $: id => nodes[id] ||= Object.assign(element("div"), { dataset: {} }), history: { replaceState: (_, __, url) => sent.push("address " + url) },
    api: async (path, body) => { sent.push(path + (body ? " " + JSON.stringify(body) : "")); return path === "terminal" ? { code: "key.a b" } : []; },
    last: () => undefined, emptyPage: () => nodes.app.replaceChildren("empty") });
  vm.runInContext(piece("function route(", "const go =") + piece("/* `ploceus login`", "/* Routing and polling */") + piece("let turn = 0", 'for (const b of document.querySelectorAll("#bar') + piece("const environmentBar", "function takeSignIn("), page);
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
  Object.assign(v.page, { Date: clock, document: { hidden: false, addEventListener() {}, querySelector: () => v.nav }, $: id => id === "menu" ? null : Object.defineProperty(nodes(id), "childNodes", { get() { return this.children; }, configurable: true }),
    route: () => ({ page: "" }), last: () => undefined, requests: async () => { lists++; }, emptyPage: () => { drawn++; nodes("app").replaceChildren("the page of environments"); }, namespacePage() {}, history: { replaceState() {} }, window: {}, drawTree() {}, detail() {}, drawEnvironments() {}, drawBell() {},
    setInterval: f => { tick = f; } });
  vm.runInContext(piece("function ago(", "function route(") + piece("let turn = 0", 'for (const b of document.querySelectorAll("#bar') + piece("window.onhashchange", "function noServer(") + app.slice(app.indexOf("function noServer(")), v.page);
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
// Catches: panel buttons that stay on a page that knows nothing about the server.
assert.equal(b.v.nav.hidden, true, "the panel buttons stay on the page of no server");
// Catches: a panel that stays open over that page, its button gone.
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
assert.equal(b.v.nav.hidden, false, "the panel buttons never come back once the server answers");
const askedAgain = b.v.sent.length;
await b.tick();
assert(b.v.sent.length > askedAgain, "no poll goes on once the server answered");
// Catches: panel buttons that come back before the page knows who looks, so the page to sign in has a bar to click in.
b = await boot("", undefined, { place: new Error("no answer") });
assert.equal(b.v.nav.hidden, true, "the panel buttons stay on the page of no server");
delete b.answers.place; // the server answers: who isn't signed in is what the page has to say
b.v.nodes.app.children[0].children[0].children.at(-1).onclick(); // "Try again"
await b.tick();
assert(b.v.said().includes("Sign in"), b.v.said());
assert.equal(b.v.nav.hidden, true, "the panel buttons come back on the page that asks to sign in");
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
await b.v.menu().children[0].onclick(); // "Sign out"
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
  assert.deepEqual([v.on, v.sent.map(s => s[0]).join(), v.nav.hidden, v.page.state.waiting], [true, "/api/me,/api/me,/api/me", false, false], zone);
  assert(seen[1].includes(`Waiting for approval|bea, you asked to be let in on ${momentOf("2026-01-02T03:04:05Z")}. An admin`) && seen[1].includes("bea"), `${zone}: ${seen[1]}`);
  v.menu(); // "Sign out" stands under the name
  assert(v.said().includes("bea|Sign out") && !v.said().includes("Waiting for approval"), `${zone}: ${v.said()}`);
}
if (zoneWas === undefined) delete process.env.TZ; else process.env.TZ = zoneWas;
// Catches: a page that waits for good after a lost connection or a gateway's error, though it says that it goes on.
const flaky = { me: [200, { login: "bea", state: "waiting", since: "2026-01-02T03:04:05Z" }] };
const then_ = [new Error("Failed to fetch"), [502, "no server"], [200, { login: "bea" }]];
v = await visit("", { session: "s", answer: flaky, wait: (next, ms) => { if (ms !== 10000 || !then_.length) return; flaky.me = then_.shift(); next(); } });
assert.deepEqual([v.on, v.sent.length, v.page.state.waiting], [true, 4, false]);
// Catches: who was blocked with kubectl, and kept their session, reading that they wait and that the page goes on.
let toBlocked; // asserted outside: what is thrown in there, the page catches
v = await visit("", { session: "s", answer: { me: [200, { login: "bea", state: "blocked" }] },
  wait: (next, ms, { said, page }) => { if (ms === 10000) { toBlocked = said(); page.signedOut(""); next(); } } });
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
assert.deepEqual([v.on, v.sent.length, v.nav.hidden], [false, 1, true]);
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
const unpicked = () => [200, { ...picking, team: undefined }], failing = { me: unpicked() }, tried = [], told_ = [];
v = await visit("", { session: "s", answer: failing, wait: (next, ms, { page }) => {
  if (ms !== 10000) return;
  tried.push(chosen(page.$("app")));
  if (tried.length === 1) {
    page.fail = e => e && told_.push(e.message);
    failing.me = [503, "the choice can't be written down; try again"];
    tried[0].value = "blue";
    tried[0].onchange().then(() => { failing.me = unpicked(); next(); });
    return;
  }
  page.signedOut("");
  next();
} });
assert.deepEqual([told_, tried[1] === tried[0], tried[1].value], [["the choice can't be written down; try again"], false, ""]);
assert(!/innerHTML|outerHTML|insertAdjacentHTML|document\.write/.test(app), "text from the cluster may only be set as text");

// Every api(...) in app.js, with sample values for the variables it uses. An unknown variable fails too: add it here.
assert.equal(app.match(/\bfetch\(/g).length, 1, "app.js must only fetch in api()");
await ask("environments/sam-dev", { action: "deploy", repo: "shop", ref: "main" });
const w = { kind: "Deployment", name: "shop-web" };
const sample = { ns: "sam-dev", p: { key: "0123456789abcdef0123", name: "sam" }, w, node: { name: "shop", job: { id: 1 } }, item: { name: "shop" }, at: { ns: "sam-dev" }, from: 0, body: undefined, job: { id: "1" }, wanted: "", name: { value: "sam" }, who: { number: "1", login: "sam" }, team: "blue", choice: { value: "blue" }, repositories: [], now: { chosen: [] }, encodeURIComponent };
sample.nsPath = (name, rest = "") => "environments/" + name + rest;
let calls = 0;
for (const { index } of app.matchAll(/(?<!function )\bapi\(/g)) {
  let end = index + 4;
  for (let depth = 1; depth; end++) depth += { "(": 1, ")": -1 }[app[end]] || 0;
  const args = app.slice(index + 4, end - 1);
  if (/^"(login|session|signout|terminal|policy|audit|catalog\/organisations)\b/.test(args)) continue; // the server's page only: the demo is the UI on a laptop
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
// A second deploy of the same branch skips the build and the wait, another branch does not.
for (const [ref, skips] of [["main", true], ["other", false]]) {
  const { id } = await ask("environments/" + ns, { action: "deploy", repo: "orders", ref });
  await pass(90, async () => !(await ask("jobs/" + id + "?from=0")).running);
  const { text } = await ask("jobs/" + id + "?from=0");
  assert.deepEqual([text.includes("not built again"), text.includes("already run")], [skips, skips], ref);
}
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
vm.runInContext(piece("async function workloadLogs", "/* Choosing a repo"), logsTab);
await logsTab.workloadLogs(pane, ns, { name: "web" }, () => drawn.length < 2);
assert.deepEqual(drawn, ["web sleeps", "up"]);
// Catches: a button on the server that changes what who looks may not change, one that stays after the right went, one
// that is gone on a laptop, a "false" on the page where a button was left out, and a deploy offered to an environment
// that may not be changed.
const spot = {}, shown_ = () => ({ dataset: {}, children: [], contains: () => false, querySelector: () => null, querySelectorAll: () => [], setAttribute() {}, focus() {},
  replaceChildren(...all) { assert(all.every(c => typeof c === "object" || typeof c === "string"), "drawn: " + all); this.children = all; }, after(menu) { this.menu = menu; } });
const rights = vm.createContext({ state: {}, last: () => "a", el: element, button: (textContent, _, onclick, props = {}) => ({ textContent, ...props, children: [] }),
  $: id => id === "menu" ? null : spot[id] ||= shown_(), document: { addEventListener() {}, title: "", querySelector: () => spot.nav ||= shown_() }, setTimeout: () => 0, guarded: f => f, dot: () => "", badge: () => "", closePanel: () => {},
  deployLogs: async () => {}, workloadLogs: async () => {}, searchBox: () => element("div"), panelHead: () => element("div"), api: () => new Promise(() => {}), fail: () => {} });
vm.runInContext(piece("const later =", "function route(") + piece("const deployAway", "const last =") + piece("const isAdmin", "async function requests(") + piece("/* Model", "/* Namespace page */") +
  piece("function drawActions", "// An environment that the server may not") + piece("function drawHead(", "function drawTree(") + piece("let menuButton", "async function showText") + piece("const repoRow", "function deploySheet(") +
  piece("const environmentBar", "function takeSignIn(") + piece("/* Admin pages", "/* `ploceus login`") +
  "const panels = {" + piece("  catalog() {", "  local() {") + "};", rights);
const part_ = (name, repo, more) => ({ kind: "Deployment", name, repo, wanted: 1, ready: 1, trouble: { state: "", reason: "" }, ...more });
const offers = (cluster, may, closed, asleep = true) => {
  Object.assign(rights.state, { cluster, noDeploys: false, tab: "logs", items: [{ name: "shop", description: "", needs: [], blocker: "", teams: ["blue"] }],
    envs: [{ name: "a", team: "blue", deleteAt: "2099-01-01T00:00:00Z", volumes: 0, may, closed }], jobs: [{ id: "7", ns: "a", repo: "shop", kind: "deploy", running: true, started: since(1) }],
    view: { workloads: [part_("web", "shop"), part_("db", "", asleep ? { asleep: true, wanted: 0 } : { queued: "waits for its turn" })], repos: { shop: { ref: "main" } }, deploys: {}, times: {}, infra: { version: "", components: [] } } });
  const all = [];
  for (const draw of ["drawActions", "drawHead", "drawEnding", "drawWake"]) rights[draw]("a");
  for (const key of ["env/shop", "Deployment/web"]) {
    rights.route = () => ({ key });
    rights.detail("a");
    all.push(...texts(spot.detail));
  }
  spot.more = shown_();
  rights.closeMenu();
  rights.environmentMenu("a");
  all.push(...["actions", "nshead", "ending", "wake"].flatMap(id => texts(spot[id])), ...texts(spot.more.menu), ...vm.runInContext("panels.catalog()", rights).flatMap(texts));
  const offered = ["Closed", "Sleep", "Cancel, back to sleep", "Deploy repo", "Extend", "Wake", "Share", "Keep forever", "Clean up", "New environment", "Delete environment", "Cancel", "Deploy again", "Remove", "Restart", "Deploy"];
  return offered.filter(b => all.includes(b));
};
const changes = ["Deploy repo", "Extend", "Wake", "Cancel", "Deploy again", "Remove", "Restart", "Deploy"];
const everything = ["Deploy repo", "Extend", "Wake", "Keep forever", "New environment", "Delete environment", "Cancel", "Deploy again", "Remove", "Restart", "Deploy"];
// Catches: sharing offered on a laptop, where nobody signs in, or to who may not delete the environment.
const served = everything.toSpliced(3, 0, "Share").toSpliced(5, 0, "Clean up");
assert.deepEqual(offers(false, undefined), everything, "a laptop");
assert.deepEqual(offers(true, []), ["New environment"], "may only look, right after who may all");
assert.deepEqual(offers(true, ["change", "own", "times"]), served, "the rights came back");
assert.deepEqual(offers(true, undefined), ["New environment"], "no may on the server");
assert.deepEqual(offers(true, ["change"]), ["Deploy repo", "Extend", "Wake", "New environment", "Cancel", "Deploy again", "Remove", "Restart", "Deploy"]);
assert.deepEqual(offers(true, ["own"]), ["Share", "Clean up", "New environment", "Delete environment"]);
assert.deepEqual(offers(true, ["times"]), ["Keep forever", "New environment"]);
// Catches: "Times" offered on a laptop, where the server's action isn't there.
for (const [cluster, offered] of [[false, false], [true, true]]) {
  offers(cluster, ["times"]);
  assert.equal(texts(spot.more.menu).includes("Times"), offered);
}
// Catches: a closed environment without its badge, or a button for what is refused there, also on a page that was open
// when it was closed; and one that stays without its buttons after it was opened.
const stillOffered = ["Closed", "Extend", "Share", "Keep forever", "Clean up", "New environment", "Delete environment", "Cancel"];
assert.deepEqual(offers(true, ["change", "own", "times"], true), stillOffered, "closed");
assert(!texts(spot.wake).some(t => /Volumes are kept|calls off/.test(t)), "a closed one that will be deleted keeps no volume: " + texts(spot.wake));
assert.deepEqual(offers(true, ["change", "own", "times"], false), served, "open again");
const onLaptop = stillOffered.filter(b => !["Share", "Clean up"].includes(b));
assert.deepEqual(offers(false, undefined, true), onLaptop, "closed, on a laptop");
assert(["Sleep", "Cancel, back to sleep"].every(b => offers(false, undefined, false, false).includes(b)), "open, what sleeps and what waits");
assert.deepEqual(offers(false, undefined, true, false), onLaptop, "closed while it waits");
// Catches: "Keep forever" offered to who the server refuses it, "Stop keeping" gone with it, and an environment with more
// than its team may have that looks like any other.
const limited = more => {
  Object.assign(rights.state, { cluster: true, envs: [{ name: "a", may: ["times"], noKeep: true, ...more }], view: { workloads: [] } });
  delete spot.nshead.dataset.stamp;
  spot.more = shown_();
  rights.closeMenu();
  rights.drawHead("a");
  rights.environmentMenu("a");
  return [...texts(spot.nshead), ...texts(spot.more.menu)];
};
assert(!limited().includes("Keep forever") && !limited().includes("Above the limit"), "refused keeping: " + limited());
const above = limited({ persistent: true, aboveLimit: "it is kept for ever" });
assert(["Stop keeping", "Above the limit", "Because it is kept for ever"].every(t => above.includes(t)), "above: " + above);
// Catches: an environment that can't expire looks like any other, or has no way out; "Extend" for who may not change it,
// where it doesn't help, or twice next to the one of the band; and a period that it promises and never keeps.
const stuckEnv = more => {
  Object.assign(rights.state, { cluster: true, envs: [{ name: "a", may: ["change"], sleepAfter: "8h", deleteAfter: "7d", cantExpire: "it has no record", ...more }], view: { workloads: [] } });
  delete spot.nshead.dataset.stamp;
  delete spot.ending.dataset.stamp;
  rights.drawHead("a");
  rights.drawEnding("a");
  return [...texts(spot.nshead), ...texts(spot.ending), rights.lifetime(rights.state.envs[0])].join("|");
};
const count = (text, what) => text.split("|").filter(t => t === what).length;
let drawnStuck = stuckEnv({});
assert.deepEqual([count(drawnStuck, "Can't expire"), count(drawnStuck, "Extend")], [1, 1], drawnStuck);
assert(drawnStuck.includes("Because it has no record") && drawnStuck.endsWith("Can't expire: it has no record."), drawnStuck);
assert.equal(count(stuckEnv({ may: [] }), "Extend"), 0);
assert.equal(count(stuckEnv({ noExtend: true }), "Extend"), 0);
drawnStuck = stuckEnv({ deleteAt: "2099-01-01T00:00:00Z", volumes: 0, later: true });
assert.equal(count(drawnStuck, "Extend"), 1, drawnStuck);
// Catches: a date that the policy doesn't give reads like any other.
assert(drawnStuck.includes("later than the policy gives") && !stuckEnv({ deleteAt: "2099-01-01T00:00:00Z", volumes: 0 }).includes("later than"), drawnStuck);
assert(!stuckEnv({ cantExpire: undefined }).includes("Can't expire"));
// Catches: a demo without the age, the last use or the date of deletion, or with a date for what is never deleted.
await ask("environments/kept-one", { action: "create", owner: "sam" });
await ask("environments/kept-one", { action: "persist" });
const told_times = Object.fromEntries((await ask("environments")).map(e => [e.name, [!!e.created, !!e.lastUse, !!e.goes]]));
assert.deepEqual([told_times["sam-dev"], told_times["sam-test"], told_times["sam-spike"], told_times["kept-one"]],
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
  Object.assign(rights.state, { cluster, items: [{ name: "shop" }], jobs: [], envs: [{ name: "a", may: ["own"], ...env }],
    view: { workloads: [], repos: { shop: { ref: "main" }, "<img src=x>": {} }, deploys: {}, times: {}, infra: { version: "", components: [] } } });
  delete spot.actions.dataset.stamp;
  delete spot.nshead.dataset.stamp;
  rights.drawActions("a");
  rights.drawHead("a");
  spot.more = shown_();
  rights.closeMenu();
  rights.environmentMenu("a");
  return [...texts(spot.actions), ...texts(spot.nshead), ...texts(spot.more.menu)].join("|");
};
for (const [cleanup, badge, open] of [["cleaning", "Cleaning up", false], ["settling", "Almost done", false], ["clean", "Clean", true], [undefined, "Closed", false]]) {
  const said = shownFor({ closed: true, cleanup }).split("|");
  assert(said.includes(badge), cleanup + ": " + said);
  assert.equal(said.includes("Open"), open, cleanup + ": " + said);
  assert.equal(said.includes("Clean up"), !cleanup, cleanup + ": " + said);
}
assert.match(shownFor({ closed: true, cleanup: "cleaning", left: "pod web comes back" }), /Not clean yet: pod web comes back/);
assert(!shownFor({ closed: true, cleanup: "clean", may: ["change"] }).split("|").includes("Open"));
assert(!shownFor({ closed: true, cleanup: "clean" }, false).split("|").includes("Open"));
const notHere = shownFor({ closed: true, cleanup: "clean", notOpen: "an admin of team x opens it" });
assert(!notHere.split("|").includes("Open") && notHere.includes("an admin of team x opens it"), notHere);
// Catches: a page that doesn't say that nobody cleaned it up, or who did.
assert.match(shownFor({ closed: true, cleanup: "clean", cleanedBy: "-" }), /Cleaned up by itself, as its owner left/);
assert.match(shownFor({ closed: true, cleanup: "cleaning", cleanedBy: "alice" }), /Cleaned up by alice/);
const dialogs = [];
Object.assign(rights, { dialog: (title, submit, onsubmit, ...content) => dialogs.push([title, ...content.flatMap(c => c ? texts(c) : [])].join("|")) });
vm.runInContext(piece("const again = names", "// Who may change it besides its owner"), rights);
shownFor({ closed: true, cleanup: "clean", cleaned: ["shop", "<img src=x>"], takesOver: "ada" });
rights.openDialog("a");
rights.cleanDialog("a");
for (const said of dialogs) {
  assert.match(said, /Deploy again afterwards: shop\./);
  assert(!said.includes("<img"), said);
}
assert.match(dialogs[0], /it becomes ada's/);
assert.match(dialogs[1], /all keys of before end\. Volumes stay.*Services, network policies, ConfigMaps and Secrets stay/);
// Catches: Escape that closes the panel instead of the menu, or leaves the focus on the menu it took away; and a menu
// that was drawn away along with its button and still counts as open, for the next click or for Escape.
{
  const said = [], on = [], bar = element("div", {}); // what the page did, and what it put on the page to listen
  const find = (e, id) => e.id === id ? e : e.children?.map(c => find(c, id)).find(Boolean) || null;
  const keys = vm.createContext({
    state: {}, el: element, closePanel: () => said.push("panel"), setTimeout: () => 0,
    $: id => id === "menu" ? find(bar, id) : Object.assign(element("div"), { open: false }),
    document: { addEventListener: (what, at) => on.push([what, at]), querySelector: () => ({ hidden: false }) },
  });
  vm.runInContext(piece("let menuButton", "function environmentMenu(") + piece('document.addEventListener("keydown"', "window.onhashchange"), keys);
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
  const menus = [];
  let stands = 120; // where the browser puts the left edge of the menu: the page asks, and a stand-in has no layout
  const narrow = vm.createContext({
    state: {}, setTimeout: () => 0, document: { addEventListener() {} },
    el: (tag, props, ...children) => {
      const m = element(tag, props, ...children);
      if (props.id === "menu") { m.rect = { left: stands }; menus.push(m); }
      return m;
    },
  });
  vm.runInContext(piece("let menuButton", "function environmentMenu("), narrow);
  narrow.toggleMenu(element("button", { id: "person" }), element("a", { textContent: "Admin" }));
  assert.equal(menus[0].style.right, "0px", "with room beside it, the menu hangs under its button as the page says");
  stands = -110;
  narrow.toggleMenu(element("button", { id: "more" }), element("button", { textContent: "Sleep" }));
  assert.equal(menus[1].style.right, "-118px", "and stays 8px inside the left edge of the screen");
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
  vm.runInContext(piece("let menuButton", "function environmentMenu(") + app.slice(app.indexOf("setInterval(")), page);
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
  const page = vm.createContext({
    state: { cluster: true, polled: true, me: { login: "sam" }, jobs: [], envs: [] }, el: element, setTimeout: next => waits.push(next),
    button: (textContent, _, onclick, props = {}) => Object.assign(element("button", { textContent, ...props }), { onclick }),
    $: id => id === "menu" ? find(top, id) : places[id] ||= place(),
    adminHere: () => false, whoMenu: () => [line], notices: () => [], works: () => true, opens: () => false, deployButton: () => null,
    environmentMenu: () => page.toggleMenu(find(top, "more"), line),
    document: { addEventListener: (what, at, opts) => heard.push({ what, at, once: !!opts?.once }) },
  });
  vm.runInContext(piece("let menuButton", "function environmentMenu(") + piece("function drawWho(", "// The way out") +
    piece("// The bell in the bar", "// Drawn again only when") + piece("function drawActions", "/* The ending band"), page);
  page.drawWho();
  page.drawBell();
  page.drawActions("a");
  const stands = () => find(top, "menu");
  // As a browser does: what was clicked answers first, then every listener of the document, and those with "once" go.
  const click = target => {
    target.onclick?.();
    for (const l of heard.filter(l => l.what === "click")) l.at({ target });
    heard = heard.filter(l => !(l.what === "click" && l.once));
    for (const next of waits.splice(0)) next();
  };
  for (const id of ["person", "notices", "more"]) {
    const at = find(top, id);
    for (let i = 0; i < 3; i++) { // open and close three times
      click(at);
      assert(stands(), id + ": the click that opens a menu stands in its .menuwrap and closes nothing");
      click(stands().children[0]);
      assert(stands(), id + ": a click inside the menu closes nothing and uses up nothing");
      click(beside);
      assert.equal(stands(), null, id + ": and the next click beside it closes it");
      assert.equal(at["aria-expanded"], "false", id + ": and its button says so");
    }
  }
  assert.equal(heard.filter(l => l.what === "click").length, 1, "one listener for the whole page, not one for every menu");
}
// Catches: every line of the menu of an environment closes the menu and leaves the focus on the button it stood under, so
// that a dialog that opens or closes gives it back; and a line that breaks when that button is gone.
{
  const was = rights.button, left = [];
  Object.assign(rights, {
    button: (textContent, _, onclick, props = {}) => Object.assign(element("button", { textContent, ...props }), { onclick }),
    act: async () => {}, refresh: async () => {},
    shareDialog: () => left.push("share"), timesDialog: () => left.push("times"), giveDialog: () => left.push("give"),
    newDialog: () => left.push("new"), deleteDialog: () => left.push("delete"),
  });
  offers(true, ["change", "own", "times"]); // an environment one may do everything to
  spot.more = Object.assign(shown_(), { focus: () => left.push("more") });
  rights.environmentMenu("a");
  const lines = beneath(spot.more.menu).filter(e => e.tag === "button");
  assert(lines.length > 5, lines.map(e => e.textContent).join("|"));
  for (const line of lines) {
    left.length = 0;
    line.onclick?.();
    assert.deepEqual(left.slice(0, 1), ["more"], line.textContent + " leaves the focus on the button it stood under");
    assert.equal(vm.runInContext("menuNode", rights), null, line.textContent + " closes the menu it stands in");
    rights.environmentMenu("a");
  }
  const dollar = rights.$;
  rights.$ = id => id === "more" ? null : dollar(id); // the button is gone before the answer comes back
  beneath(spot.more.menu).find(e => e.textContent === "Wake").onclick();
  rights.$ = dollar;
  rights.button = was;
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
// Catches: the button of an answer opening a dialog with the repositories of the environment on the page, not of its own.
let asked_view = "";
Object.assign(rights, { nsPath: ns => ns, api: async path => { asked_view = path; return { repos: { shop: {} } }; } });
Object.assign(rights.state, { view: { repos: {} }, items: [{ name: "shop" }] });
dialogs.length = 0;
await vm.runInContext('cleanUpOf("other")', rights);
assert.equal(asked_view, "other");
assert.match(dialogs[0], /Clean up other\?.*Deploy again afterwards: shop\./);
// Catches: giving offered to who is no global admin, on a laptop or where a cluster admin closed, and an environment
// without a person that doesn't say so or has no button on the page itself.
const giving = (env, me = { admin: true }, cluster = true) => {
  Object.assign(rights.state, { me });
  const said = shownFor(env, cluster).split("|");
  rights.state.me = undefined;
  return [said.includes("Not given to anybody"), said.filter(t => t === "Give to somebody").length];
};
const owned = { person: "p", team: "blue" };
assert.deepEqual(giving({}), [true, 2]);
assert.deepEqual(giving(owned), [false, 1]);
assert.deepEqual(giving({ ...owned, closed: true, cleanup: "clean" }), [false, 1]);
assert.deepEqual(giving({ closed: true }), [true, 0]);
assert.deepEqual(giving({}, { admin: false }), [false, 0]);
assert.deepEqual(giving({}, { admin: true }, false), [false, 0]);
// Catches: a question that leaves out what stops, what is installed or deployed again, who reads the volumes or that
// some of it couldn't be read; who has it offered it again, or somebody blocked; and another account or team sent than
// the one that was picked.
const questions = [], given = [];
const teamsList = [{ name: "blue", members: [{ key: "p", name: "olga" }, { key: "q", name: "quin" }, { key: "b", name: "bo", blocked: true }] }, { name: "red", members: [{ key: "r", name: "rex" }] }, { name: "green", members: [] }];
const there = { repos: { shop: {}, hidden: {} }, infra: { components: ["postgres"] }, workloads: [{ name: "shop-web", kind: "Deployment" }, { name: "postgres", kind: "StatefulSet", infra: true }, { name: "data-db-0", kind: "PersistentVolumeClaim" }] };
let unreadable = false;
Object.assign(rights, { guarded: f => f, fail: () => {}, act: async (ns, body) => given.push([ns, body]), dialog: (title, submit, onsubmit, ...content) => questions.push({ submit, onsubmit, content: content.flat().filter(Boolean) }),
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
const options = [];
Object.assign(rights, { el: (tag, props, ...children) => { const e = { ...element(tag, props, ...children), tagName: tag }; if (tag === "option") options.push(props.value); return e; },
  api: async () => [] });
spot.sheet = { replaceChildren() {}, showModal() {}, close() {} };
vm.runInContext(piece("function deploySheet(", "/* Small dialogs */"), rights);
Object.assign(rights.state, { cluster: true, envs: [{ name: "theirs", may: [] }, { name: "mine", may: ["change"] }] });
rights.deploySheet("theirs");
assert.deepEqual(options, ["mine"]);
// Catches: a deploy offered to a closed environment.
options.length = 0;
Object.assign(rights.state, { envs: [{ name: "shut", may: ["change"], closed: true }, { name: "mine", may: ["change"], closed: false }] });
rights.deploySheet("shut");
assert.deepEqual(options, ["mine"]);

// Catches: a choice with the owner, who has it already or who is blocked, a share or a take back of somebody else, and
// what taking back doesn't reach gone with the dialog drawn anew.
const asked_of = [], opened = {}, failed = [], shareForm = element("form");
let readFails = false;
let sharedWith = [{ key: "s", name: "sal" }];
const sharing = vm.createContext({
  el: element, button: (textContent, _, onclick, props = {}) => Object.assign(element("button", { textContent, ...props }), { onclick }), guarded: f => f, fail: e => failed.push(e.message), $: () => ({ close() {}, firstChild: shareForm }),
  api: async path => readFails ? Promise.reject(new Error("no answer")) : path === "teams" ? [{ name: "green", members: [{ key: "g", name: "gus" }] }, { name: "blue", members: [{ key: "o", name: "olga" }, { key: "s", name: "sal" }, { key: "t", name: "tom" }, { key: "b", name: "bo", blocked: true }] }]
    : [{ name: "a", team: "blue", person: "o", shared: sharedWith }],
  act: async (ns, body) => { asked_of.push(`${ns} ${JSON.stringify(body)}`); return { left: ["goes on"] }; },
  dialog: (title, submit, onsubmit, ...content) => Object.assign(opened, { submit, onsubmit, content: content.filter(Boolean) }),
});
const saying = piece("// What a change that took rights away", "// Who may change it besides");
Object.assign(sharing, { may: ns => ns === "a", state: { envs: [] }, cleanUpOf: ns => asked_of.push("clean " + ns) });
vm.runInContext(saying + piece("// Who may change it besides", "const rule"), sharing);
const tree_ = e => [e, ...e.children?.filter(Boolean).flatMap(tree_) || []];
const inDialog = () => opened.content.flatMap(tree_);
await sharing.shareDialog("a");
assert.deepEqual(inDialog().filter(e => e.value).map(e => e.value), ["t"]);
inDialog().find(e => e["aria-label"] === "Share with").value = "t";
await opened.onsubmit();
assert.equal(asked_of.at(-1), 'a {"action":"share","person":"t","login":"tom"}');
sharedWith = [];
const gone = inDialog().find(e => e["aria-label"] === "Take back sal");
sharedWith = [{ key: "s", name: "" }];
// Catches: a share that is taken back without the question.
const asks_ = asked_of.length;
await gone.onclick();
assert.deepEqual([asked_of.length, inDialog().flatMap(texts).join("").includes("No environment is cleaned up")], [asks_, true]);
const drawn_ = await opened.onsubmit();
assert.equal(asked_of.at(-1), 'a {"action":"unshare","person":"s","login":"sal"}');
await drawn_(); // what dialog() does once it closed the question
assert(opened.content.flatMap(texts).includes("goes on"), "what it doesn't reach");
// Catches: who left, without a name, shown as an empty row.
assert(opened.content.flatMap(texts).includes("s"), "the key of who has no name");
// Catches: what taking back doesn't reach lost because reading the list again failed.
const drawnBefore = shareForm.children.length;
readFails = true;
await sharing.shareDialog("a", ["still goes on"]);
assert(shareForm.children.slice(drawnBefore).flatMap(texts).includes("still goes on"), "left, when the read fails");
assert.deepEqual(failed, ["no answer"]);
readFails = false;
// Catches: an environment of nobody offered a share, or an empty dialog that doesn't say why there is none.
const teamless = sharing.api;
sharing.api = async path => path === "teams" ? [] : [{ name: "a", shared: [] }];
await sharing.shareDialog("a");
assert.equal(opened.submit, false);
assert(opened.content.flatMap(texts).some(t => t.includes("belongs to nobody")), "no team");
sharing.api = teamless;

// Catches: a list of who waits that shows no number or link, a button that approves somebody else or sends another name,
// a list that isn't read and drawn again after a decision, a decision that is made without the question, one that sends
// another action, a block that doesn't say what it doesn't reach, and a page that goes on asking for the list when it was
// told that this is no admin.
const nodes = {}, posted = [], closed = [], waiter = { key: "0123456789abcdef0123", name: "eve", number: "666", state: "waiting", since: "2026-01-02T03:04:05Z", profile: "https://github.com/eve" };
const known = [{ ...waiter, name: "amy", state: "approved", admin: true }, { ...waiter, name: "bo", state: "refused", since: "a while ago" }, { ...waiter, name: "cy", state: "blocked" }];
let listed_ = async path => path === "people" ? [waiter] : known, asked_to, drawer = [], bell = [];
const blue = { name: "blue", members: [{ key: "1".repeat(20), name: "amy", role: "admin" }, { key: "2".repeat(20), name: "gil", role: "member" }] };
let teams_ = [];
const envsOf = [{ name: "amys", person: "1".repeat(20), team: "blue" }, { name: "amy-red", person: waiter.key, team: "red" },
  { name: "gils", person: "2".repeat(20), team: "blue" }, { name: "gil-shut", person: "2".repeat(20), team: "blue", closed: true }, { name: "gil-red", person: "2".repeat(20), team: "red" }];
const adminPage = vm.createContext({
  state: { cluster: true, me: { admin: true }, envs: envsOf, jobs: [], polled: true }, may: ns => ns !== "not-mine", opens: () => false, givable: () => false, cleanUpOf: ns => posted.push(["clean", ns]), rule: {}, el: element, closePanel: () => closed.push("closed"), button: (text, _, onclick, props = {}) => Object.assign(element("button", { textContent: text, ...props }), { onclick }),
  panelHead: title => element("h1", { textContent: title }), guarded: f => f, fail: () => {}, setTimeout: () => 0, clearTimeout() {}, route: () => ({ page: "admin", ns: "teams" }), history: { replaceState: (_, __, url) => posted.push(["address", url]) }, document: { title: "", addEventListener() {}, querySelector: () => nav_ },
  $: id => nodes[id] ||= Object.assign(element("div"), { dataset: {}, replaceChildren: (...all) => { if (id === "app" || id === "drawer") drawer = all; if (id === "bell") bell = all; } }),
  dialog: (title, submit, onsubmit, ...content) => { asked_to = { title, submit: onsubmit, said: content.flatMap(texts).join("|"), typed: content.at(-1).children.at(-1) }; },
  api: async (path, body) => { posted.push([path, body && JSON.stringify(body)]); return body ? body.action === "block" ? { left: ["keys stay"], teams: ["team blue has no admin"] } : {} : path === "teams" ? teams_ : listed_(path); },
});
let nav_ = {};
vm.runInContext(saying + piece("const panels = {", "  catalog() {") + "};" + piece("// Who waits, for a global admin", "function emptyPage()") + piece("let menuButton", "function environmentMenu(") + piece("function drawWho(", "function waitingPage(") + piece("const environmentBar", "function takeSignIn(") + piece("/* Admin pages", "/* `ploceus login`"), adminPage);
await adminPage.requests();
let list_ = vm.runInContext("peoplePage()", adminPage);
const inBell = () => { const all = e => [e, ...(e.children || []).flatMap(all)]; return all({ textContent: "", children: bell }); };
const bellSays = () => [inBell().find(e => e.id === "notices")?.["aria-label"] ?? "no bell", texts({ textContent: "", children: bell }).join("|")];
assert.deepEqual(bellSays(), ["Notifications, 1", "1"], "the bell counts who waits");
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
assert.deepEqual([drawer.flatMap(texts).includes("Nobody is waiting."), bellSays()], [true, ["Notifications, none", ""]], "the old list stays");
// Catches: a bell that every poll draws anew, so who stands in the bar loses the focus; a menu that decides instead of
// leading; a notice that marks the page it leads to; and a number that stays behind the list it came from.
listed_ = async path => path === "people" ? [waiter] : known;
await adminPage.requests();
const bellButton = () => inBell().find(e => e.id === "notices");
const underTheBell = () => inBell().find(e => e.id === "menu");
const bellFill = nodes.bell.replaceChildren.bind(nodes.bell);
let bellTimes = 0;
nodes.bell.replaceChildren = (...all) => { bellTimes++; bellFill(...all); };
await adminPage.requests(); // a poll that finds the same list
assert.equal(bellTimes, 0, "a poll that changes nothing leaves the bell where it stands");
// Catches: a poll that takes the focus off the bell or off a link in its menu, one that pulls it there from elsewhere,
// and one that closes the menu of the name.
adminPage.document.activeElement = null;
const focusable = adminPage.button;
adminPage.button = (...all) => { const b = focusable(...all); b.focus = () => { adminPage.document.activeElement = b; }; return b; };
nodes.bell.contains = node => inBell().includes(node);
const two = [waiter, { ...waiter, key: "9".repeat(20), name: "gus" }];
const polls = async list => { listed_ = async path => path === "people" ? list : known; await adminPage.requests(); };
await polls([]);
await polls([waiter]); // a bell that knows how to take the focus
bellButton().focus();
bellTimes = 0;
await polls(two);
assert.deepEqual([bellTimes, bellSays()], [1, ["Notifications, 2", "2"]], "two wait, and the bell is drawn in its place");
assert.equal(adminPage.document.activeElement, bellButton(), "the focus stays on the bell");
bellButton().onclick();
adminPage.document.activeElement = underTheBell().children[1];
await polls([waiter]);
assert.deepEqual([underTheBell(), adminPage.document.activeElement], [undefined, bellButton()], "the focus goes from a link to the bell");
const other = element("button");
adminPage.document.activeElement = other;
await polls(two);
assert.equal(adminPage.document.activeElement, other, "a poll pulls no focus to the bell");
const nameWrap = element("div", {}, element("button", { id: "person" }));
adminPage.toggleMenu(nameWrap.children[0], element("p"));
await polls([waiter]);
assert.equal(nameWrap.children.length, 2, "the menu of the name stays open");
adminPage.closeMenu();
await polls(two);
bellButton().onclick();
assert.deepEqual(underTheBell().children.map(e => [e.tag, e.href, e.textContent]), [
  ["a", "#/admin/people", "\u2068eve\u2069 asks to be let in"], ["a", "#/admin/people", "\u2068gus\u2069 asks to be let in"]],
  "the menu is a way to each of them, and nothing else");
assert(!underTheBell().children.some(e => e.tag === "button" || e["aria-current"]), "the bell decides nothing and marks nothing");
adminPage.closeMenu();
// Catches: a 0 beside the bell, which el() would set as text.
const plain = adminPage.el, handed = [];
adminPage.el = (tag, props, ...children) => { handed.push(...children.flat()); return plain(tag, props, ...children); };
listed_ = async path => path === "people" ? [] : known;
await adminPage.requests();
adminPage.el = plain;
assert(!handed.includes(0), "no number when nobody waits");
bellButton().onclick();
assert.deepEqual(texts(underTheBell()).join("|"), "Nothing waits for you.");
adminPage.closeMenu();
listed_ = async path => path === "people" ? [{ ...waiter, team: "blue" }] : known;
await adminPage.requests();
assert.deepEqual(Array.from(vm.runInContext("notices()", adminPage), n => [n.text, n.href]),
  [["\u2068eve\u2069 asks to be let in for team blue", "#/admin/people"]], "a notice is a line of text and the way to it");
assert(/\bbell: "M[^"]+"/.test(read("../internal/ui/static/app.js").match(/const shapes = \{[^}]*\}/)[0]), "the bell is drawn of a shape, as the other icons");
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
const offers_ = everything_(shownBox).filter(e => e.textContent === "Clean up");
assert.deepEqual(offers_.map(b => b["aria-label"]), ["Clean up other"]);
offers_[0].onclick();
assert.deepEqual(posted.at(-1), ["clean", "other"]);
// Catches: an environment that runs on for a doubt not said on the page, or without its button.
const stayed = texts(vm.runInContext('toldBox(told("x", { notClosed: ["kept"], moreNotClosed: 2 }))', adminPage)).join("|");
assert.match(stayed, /Not cleaned up: [^|]*run on[^|]*\|kept\|Clean up\|And 2 more that run on\./);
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
const counted = team => { const at = {}; adminPage.drawCount(at, team); return `${at.className}: ${at.textContent}`; };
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
assert.deepEqual([drawer === before_, line.textContent], [true, "6 of 5 environments: above its limit."]);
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
assert.deepEqual(bellSays(), ["Notifications, none", ""], "the bell counts no request for who may decide nothing");
adminPage.adminPage(); // what the next poll draws
assert.match(drawer.flatMap(texts).join("|"), /Only for admins/, "the page of teams stays for who may not see it");
await adminPage.requests();
assert.equal(posted.length, 1, "asks again after a 403");
// Catches: the bell kept for who is no admin at all, or the server asked about people for them.
adminPage.state.requests = [waiter];
adminPage.state.bellStamp = "";
adminPage.state.notAdmin = false; // of the 403 above, the right to decide is back
adminPage.drawBell(); // the bell of who may decide, with one who waits
assert.deepEqual(bellSays(), ["Notifications, 1", "1"], "a bell to take away");
for (const me of [{}, undefined]) {
  Object.assign(adminPage.state, { me });
  posted.length = 0;
  await adminPage.requests();
  assert.deepEqual([bellSays(), closed.at(-1), posted], [["Notifications, none", ""], "closed", []]);
}
// The page of who waits, for whoever is here, by app.js itself. The API answers from "answers"; a function there may throw.
const waitingFor = (me, answers) => {
  const nodes = {}, sent = [], closed = [];
  let drawer = [], app = [];
  const box_ = id => { const n = Object.assign(element("div"), { dataset: {}, close() {} }), fill = n.replaceChildren; return Object.assign(n, { replaceChildren: (...all) => { fill(...all); drawer = all; if (id === "app") app = all; } }); };
  const page = vm.createContext({
    state: { cluster: true, me, envs: [], jobs: [], polled: true }, rule: {}, el: element, clearTimeout() {}, setTimeout: () => 0, may: () => false, opens: () => false, givable: () => false,
    route: () => ({ page: "", ns: "" }), document: { title: "", addEventListener() {}, querySelector: () => ({ hidden: null }) }, history: { replaceState() {} },
    button: (text, _, onclick, props = {}) => Object.assign(element("button", { textContent: text, ...props }), { onclick }),
    panelHead: title => element("h1", { textContent: title }), closePanel: () => { closed.push("closed"); if (nodes.drawer) delete nodes.drawer.dataset.panel; },
    $: id => nodes[id] ||= box_(id),
    api: async (path, body) => {
      if (sent.push(body ? `${path} ${JSON.stringify(body)}` : path) > 20) throw new Error("goes on asking");
      const answer = answers[body ? "post" : path];
      return typeof answer === "function" ? answer() : answer ?? [];
    },
  });
  vm.runInContext(piece("const later =", "function route(") + piece("let errorTimer", "/* Signing in") + saying + piece("const panels = {", "  catalog() {") + "};" + piece("// Who waits, for a global admin", "function emptyPage()") + piece("let menuButton", "function environmentMenu(") + piece("function drawWho(", "function waitingPage(") + piece("/* Admin pages", "/* `ploceus login`"), page);
  const panel = () => vm.runInContext("peoplePage()", page);
  const teams = () => vm.runInContext("teamsPage()", page);
  return { page, nodes, sent, closed, panel, teams, all: () => app, said: () => panel().flatMap(texts).join("|"),
    drawn: () => drawer.flatMap(texts).join("|"), onThePage: () => app.flatMap(texts).join("|") };
};
const forbidden = () => { throw Object.assign(new Error("no"), { status: 403 }); };
// What the bell in the bar says: its label for a reader, and the number that stands beside it.
const bellOf = ({ nodes }) => {
  const all = e => [e, ...(e.children || []).flatMap(all)];
  const at = nodes.bell || { textContent: "", children: [] };
  return [all(at).find(e => e.tag === "button")?.["aria-label"] ?? "no bell", texts(at).join("|")];
};
const asker = { ...waiter, team: "blue" };
// What the menu under the name offers: the way to Admin, and the way out.
const underTheName = ({ page, nodes }) => {
  const all = e => [e, ...(e.children || []).flatMap(all) || []];
  page.closeMenu();
  all(nodes.who).find(e => e.tag === "button").onclick();
  const items = all(nodes.who).find(e => e.id === "menu").children.map(e => e.textContent);
  page.closeMenu();
  return items;
};

// Catches: a team admin without the count, the rows or the bell of the teams, offered to block, or not told for which
// teams they decide.
let wp = waitingFor({ adminOf: ["blue"] }, { people: [asker] });
await wp.page.requests();
assert.deepEqual(bellOf(wp), ["Notifications, 1", "1"]);
assert.match(wp.said(), new RegExp(`You decide who asks for team blue; a global admin decides about the rest\\..*\\|eve\\|Account number 666, team blue, asked ${momentOf(asker.since)}[^|]*\\|Approve\\|Refuse$`));
wp = waitingFor({ adminOf: ["blue", "red"] }, {});
await wp.page.requests();
assert.deepEqual(bellOf(wp), ["Notifications, none", ""]);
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
  assert.deepEqual([wp.sent, bellOf(wp)], [[], ["Notifications, none", ""]], "the bell of a member, and nothing asked about people");
}
// Catches: a bell that still counts who waits after a 403, or a page that goes on asking.
wp = waitingFor({ adminOf: ["blue"] }, { people: forbidden });
await wp.page.requests();
await wp.page.requests();
assert.deepEqual([wp.sent, bellOf(wp)[0], wp.closed], [["people"], "Notifications, none", []]);
// Catches: a bell that says "none" or "Nothing waits for you" to who may decide while the list of who waits was never
// read, one that hides their other lines or counts the unread list as one, and one that goes on saying it after the first
// answer.
for (const [me, list, label, says] of [[{ admin: true }, [asker], "Notifications, 2", "asks to be let in"],
  [{ adminOf: ["blue"] }, [], "Notifications, none", "Nothing waits for you."]]) {
  const answers = { me: { ...me, login: "me" }, people: () => { throw new Error("no answer"); } };
  wp = waitingFor(undefined, answers);
  vm.runInContext(piece("async function approved(", "// The name at the right"), wp.page);
  const all = e => [e, ...(e.children || []).flatMap(all)];
  const menu = () => {
    wp.page.closeMenu();
    all(wp.nodes.bell).find(e => e.tag === "button").onclick();
    const said = all(wp.nodes.bell).find(e => e.id === "menu").children.map(e => e.textContent).join("|");
    wp.page.closeMenu();
    return said;
  };
  assert.equal(await wp.page.approved(), true);
  await assert.rejects(wp.page.requests(), /no answer/);
  wp.page.drawBell(); // the poll of the environments draws it, whatever came of the list
  assert.deepEqual([bellOf(wp), menu()], [["Notifications, who waits can't be read yet", ""], "Who waits can't be read yet."]);
  if (list.length) {
    wp.page.state.jobs = [{ ns: "a", repo: "shop", kind: "deploy", failed: true, by: "me" }];
    wp.page.drawBell();
    assert.deepEqual([bellOf(wp), menu()], [["Notifications, 1", "1"], "Deploying \u2068shop\u2069 in \u2068a\u2069 failed"], "their other lines");
  }
  answers.people = list;
  await wp.page.requests();
  assert.equal(bellOf(wp)[0], label, "the first answer takes over");
  assert(menu().includes(says), menu());
}
// Catches: a global admin who is one no more losing the button, though they are an admin of a team.
let refusals = 1;
wp = waitingFor({ admin: true, adminOf: ["blue"] }, { people: () => refusals-- ? forbidden() : [asker] });
await wp.page.requests();
assert.deepEqual([wp.sent, bellOf(wp)], [["people", "people", "people/decided", "teams"], ["Notifications, 1", "1"]]);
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
assert.deepEqual(bellOf(wp), ["Notifications, 1", "1"], "the bell of who leads a team");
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
assert.deepEqual([bellOf(wp)[0], wp.page.state.me.admin], ["Notifications, none", undefined]);

// Catches: an answer that comes after signing out, drawn as a page of Admin over the one that asks to sign in.
for (const [me, late] of [[{ admin: true }, "teams"], [{ adminOf: ["blue"] }, "teams"], [{ admin: true }, "people"]]) {
  const answers = { teams: [] };
  wp = waitingFor(me, answers);
  wp.page.route = () => ({ page: "admin", ns: "teams" });
  answers[late] = () => { wp.page.state.signedOut = true; return late === "teams" ? [{ name: "blue", members: [] }] : forbidden(); };
  await wp.page.requests();
  assert.deepEqual([wp.drawn(), bellOf(wp)[0]], ["", "no bell"], `${late} after signing out`);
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
// Catches: the bell counting a request for who leads no team any more, while the server still refuses nothing.
lead.answers.teams = leading("member");
await lead.page.requests();
assert.deepEqual(bellOf(lead), ["Notifications, none", ""], "no request counted for who leads nothing");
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
  assert.deepEqual(bellOf(lead), ["Notifications, none", ""], "no request counted for who leads nothing");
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
assert.deepEqual(underTheName(lead), ["Sign out"], "no Admin for who is none any more");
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
assert.deepEqual(underTheName(lead), ["Admin", "Sign out"], "they keep the pages of Admin");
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
  const sent = [], infra = [], nodes = {}, followed = [];
  const make = (tag, props = {}, ...children) => {
    const e = element(tag, props, ...children);
    e.prepend = (...all) => { e.children.unshift(...all); };
    return e;
  };
  const page = vm.createContext({
    state: { cluster: true, me, envs: [], jobs: [], teams: [] }, el: make, URLSearchParams, clearTimeout() {}, setTimeout: () => 0, guarded: f => f, sent, rule: {}, named: (name, number) => `${name}${number === undefined ? "" : ", number " + number}`, auditReader: () => () => {},
    nav: { hidden: null },
    button: (text, _, onclick, props = {}) => Object.assign(make("button", { textContent: text, ...props }), { onclick }),
    panelHead: title => make("h1", { textContent: title }), closePanel: () => { delete (nodes.drawer ||= page.$("drawer")).dataset.panel; },
    route: () => ({ page: "admin", ns: page.at }), at: part, history: { replaceState: (_, __, url) => sent.push("address " + url) }, location: { hash: "" }, document: { title: "", addEventListener() {}, querySelector: () => page.nav },
    $: id => nodes[id] ||= Object.assign(make("div"), { dataset: {}, shut: 0, showModal() { this.shut = 0; }, close() { this.shut++; } }),
    api: async (path, body) => {
      (/^(shared|jobs)\b/.test(path) ? infra : sent).push(body ? `${path} ${JSON.stringify(body)}` : path); // the shared infra is checked on its own
      const answer = answers[body ? "post " + path : path.split("?")[0]];
      if (answer === undefined) return body ? {} : [];
      return typeof answer === "function" ? answer(body) : answer;
    },
    refresh: async () => {},
    fail: () => {}, dialog: (title, submit, onsubmit) => { page.asked = { title, onsubmit }; },
    deployLogs: async (pane, ns, node) => { followed.push(node.job.id); },
  });
  vm.runInContext(`Date.now = () => ${now}`, page); // the clock of the checks
  page.act = (ns, body) => page.api("environments/" + ns, body);
  vm.runInContext(piece("const later =", "function ago(") + piece("const ending =", "function drawEnding(") + piece("let errorTimer", "/* Signing in") + saying +
    piece("const panels = {", "  catalog() {") + "};" + piece("// Who waits, for a global admin", "const moment =") + piece("let menuButton", "function environmentMenu(") + piece("function drawWho(", "function waitingPage(") +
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
  return { page, sent, infra, followed, nodes, panel, read, field, type, save, press };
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
await vm.runInContext('timesDialog("a")', sp.page);
await sp.save(sp.nodes.dialog);
await vm.runInContext('timesDialog("a")', sp.page);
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
await vm.runInContext('timesDialog("a")', sp.page);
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
await vm.runInContext('timesDialog("a")', sp.page);
sp.type(dlg, "sleepAfter", "2h");
await sp.save(dlg);
assert.equal(sp.field(dlg, "sleepAfter").value, "2h");
assert.match(sp.read(dlg), /Now: 6h\|.*changed meanwhile/);
assert(!sp.read(dlg).includes("Now: as the policy says"), sp.read(dlg)); // that field is as it was shown
await sp.save(dlg);
assert(sp.sent.at(-2).includes('"shown":{"sleepAfter":"6h"}'), sp.sent.join("\n"));
// Catches: an environment that went, or whose times aren't theirs any more, answered with empty present values.
times.environments = [];
await vm.runInContext('timesDialog("a")', sp.page);
await sp.save(dlg);
assert(sp.read(dlg).includes("The present values can't be read: the times of a aren't yours to set any more"), sp.read(dlg));
// Catches: a team without limits, or with limits that can't be had, told as another of the two; a global admin not told
// that they may go above, and nothing said of an environment that is kept.
for (const [teams, me, said] of [
  [[{ name: "blue", limits: {} }], {}, "Team blue has no limit on time."],
  [[{ name: "blue", limits: { unreadable: true } }], {}, "The limits of team blue can't be read."],
  [[{ name: "blue", limits: { unreadable: true, why: "it is wrong in the values" } }], {}, "Nothing new in team blue: it is wrong in the values."],
  [() => { throw new Error("away"); }, {}, "What team blue allows can't be read: away"],
  [[{ name: "blue", limits: { deleteAfter: "1d" } }], { admin: true }, "at most: delete after 1d. A global admin may go above that."],
]) {
  sp = settingsPage({ teams }, me);
  sp.page.state.envs = [{ ...timed({}), persistent: true }];
  await vm.runInContext('timesDialog("a")', sp.page);
  assert(sp.read(sp.nodes.dialog).includes(said) && sp.read(sp.nodes.dialog).includes("It is kept, so these count once it isn't."), sp.read(sp.nodes.dialog));
  // Catches: a time at which a kept one would sleep and be deleted.
  assert(!sp.read(sp.nodes.dialog).includes("at the earliest"), sp.read(sp.nodes.dialog));
}
sp = settingsPage({ teams: [] });
sp.page.state.envs = [timed({})];
await vm.runInContext('timesDialog("a")', sp.page);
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
assert.deepEqual(sp.nodes.who.children[0].children[1].children.map(e => e.textContent), ["Admin", "Sign out"], "the menu under the name");
assert.equal(sp.nodes.who.children[0].children[1].children[0].href, "#/admin");
assert.equal(person["aria-expanded"], "true");
assert.deepEqual(sp.nodes.pages.children.map(e => e.textContent), ["People", "Teams", "Shared infra", "Settings", "Log"], "every page of a global admin, in their order");
assert.equal(sp.page.nav.hidden, true, "the buttons of the bar go");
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
assert.deepEqual(sp.nodes.pages.children.map(e => e.textContent), ["People", "Teams", "Log"], "the pages of an admin of a team");
assert.deepEqual(underTheName(sp), ["Admin", "Sign out"], "Admin for who leads a team");
sp.page.state.me = {};
await sp.page.requests(); // the right goes while the page stands
assert.deepEqual(underTheName(sp), ["Sign out"], "no Admin for who is none at all");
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
  // Catches: a notice of the bell that lets the name turn the line around.
  assert.deepEqual(Array.from(vm.runInContext("notices()", wp.page), n => n.text),
    [`\u2068${name.replace(/[\u2066-\u2069]/g, "")}\u2069 asks to be let in for team blue`], "what the bell says");
  wp.page.state.envs = [{ name: "old", team: "blue", cantExpire: "it has no record" }, { name: "fine", team: "blue" }, { name: "other", team: "red", cantExpire: "it has no record" }];
  const teams = vm.runInContext("teamsPage()", wp.page);
  // Catches: a page of teams that says nothing of one that can't expire, or names it under another team.
  const drawnRows = [...wp.page.state.rows].map(([team, at]) => `${team}: ${texts(at).join("|")}`).join();
  assert.equal(drawnRows.match(/can't expire: it has no record/g).length, 1, drawnRows); // there is no team red
  assert.match(drawnRows, /\|old\|[^|]*can't expire: it has no record/);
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
  await sharing.shareDialog("a");
  assert.equal(isolated(opened.content, name), 1, "who it is shared with");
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
Object.assign(wp.page.state, { me: { teams: ["blue"] }, notAdmin: false });
await wp.page.requests();
assert.deepEqual(bellOf(wp), ["Notifications, none", ""], "no request counted for who decides nothing");
wp.page.adminPage(); // what the next poll draws
assert(wp.drawn().includes("Only for admins"), wp.drawn());
assert.equal(logAsked().length, askedBefore, "and no log asked for by who may not read one");

// The environments under each team in "Teams", by app.js itself.
const inTeams = (me, envs, limits = {}) => {
  const nodes = {}, opened = [], sent = [];
  const answers = { people: [], "people/decided": [{ key: "me", name: "me", number: "1", state: "approved", you: true, ...(me.admin && { admin: true }) }],
    teams: [{ name: "blue", members: [{ key: "me", name: "me", role: "admin" }], limits }, { name: "red", members: [] }], environments: envs, jobs: [] };
  const page = vm.createContext({
    state: { cluster: true, me, envs, jobs: [], polled: true }, rule: {}, setTimeout: () => 0, el: element, document: { title: "", activeElement: null, addEventListener() {},
      querySelector: sel => sel === "#bar nav" ? (nodes.nav ||= { hidden: null }) : beneath(nodes.app || {}).slice(1).find(e => e.className === "pages") || null }, history: { replaceState() {} }, location: { hash: "" }, localStorage: { getItem: () => null }, fail: () => {}, guarded: f => f,
    policySettings: () => {}, sharedSettings: () => {},
    button: (text, _, onclick, props = {}) => Object.assign(element("button", { textContent: text, ...props }), { onclick }),
    panelHead: title => element("h1", { textContent: title }), closePanel: () => {}, emptyPage: () => {}, last: () => undefined,
    openDialog: ns => opened.push("open " + ns), giveDialog: ns => opened.push("give " + ns),
    // As getElementById: the node that stands in the page, not one kept aside.
    $: id => beneath(nodes.app || {}).slice(1).find(e => e.id === id) || (nodes[id] ||= Object.assign(element("div"), { dataset: {}, childNodes: [], close() {}, focus: () => opened.push("focus " + id) })),
    api: async path => (sent.push(path), typeof answers[path] === "function" ? answers[path]() : answers[path]),
  });
  vm.runInContext(piece("const later =", "function route(") + piece("function route(", "const go =") + piece("const ending =", "function drawEnding(") +
    piece("/* Model", "/* Namespace page */") + saying + piece("const environments =", "function formDialog(") + piece("const panels = {", "  catalog() {") + "};" + piece("// Who waits, for a global admin", "function emptyPage()") + piece("let menuButton", "function environmentMenu(") + piece("function drawWho(", "function waitingPage(") + piece("function signedOut(", "// Whether the page may go on") + piece("let turn = 0", 'for (const b of document.querySelectorAll("#bar') + piece("const environmentBar", "function takeSignIn(") + piece("/* Admin pages", "/* Routing and polling */"), page);
  vm.runInContext(`Date.now = () => ${now}`, page); // the clock of the checks
  const panel = () => vm.runInContext("teamsPage()", page);
  const at = team => page.state.rows.get(team);
  const all = e => [e, ...e.children?.filter(c => c && typeof c === "object").flatMap(all) || []];
  const names = team => all(at(team)).filter(e => e.tag === "b").map(e => e.textContent);
  const buttons = team => all(at(team)).filter(e => e.tag === "button").map(e => e["aria-label"]);
  const row = (team, name) => texts(all(at(team)).find(e => e.className === "item" && texts(e).includes(name))).join("|");
  const read = team => texts(at(team)).join("|");
  return { page, nodes, opened, sent, answers, panel, at, names, buttons, row, read, all };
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
t.panel();
// Catches: who nobody owns behind the others, another order than the soonest date and then the name, one without a date
// first, one of another team or of none under a team, and no heading over those of nobody.
assert.deepEqual(t.names("blue"), ["nobodys", "left", "refused", "soon-a", "soon-b", "unseen", "later", "undated"]);
assert.deepEqual([t.names(""), t.names("red")], [["teamless"], ["reds", "shut"]]);
assert(t.read("").startsWith("|Belongs to nobody|") || t.read("").includes("Belongs to nobody"), t.read(""));
const panelText = t.panel();
assert(panelText.indexOf(t.at("")) < panelText.findIndex(e => e.textContent === "blue"), "those of nobody stand above the teams");
// Catches: "Take over" for what isn't clean or who looks can't open, "Give to somebody" missing for a global admin, and a
// button that is of another environment.
assert.deepEqual(t.buttons("blue").filter(b => b.startsWith("Take")), ["Take over left"]);
assert.equal(t.buttons("blue").filter(b => b.startsWith("Give")).length, 8);
assert.deepEqual(t.buttons("red"), ["Give reds to somebody"], "not of one that a cluster admin closed");
const press_ = label => t.all(t.at("blue")).find(e => e["aria-label"] === label).onclick();
press_("Take over left");
press_("Give later to somebody");
assert.deepEqual(t.opened, ["open left", "give later"]);
// Catches: the owner, the age, the last use or the date left out, a kept one with a date or without a reason, memory
// without the limit beside it, unknown memory read as none, and a sum that reads like a limit or counts what isn't known.
assert.match(t.row("blue", "later"), /owner \u2068olga\u2069, memory 3\.5Gi of 16Gi, made 10 days ago, used 2 days ago, deleted on [A-Z]\w\w.* if nobody uses it/);
assert.match(t.row("blue", "undated"), /memory not known.*when it is deleted can't be told/);
assert(t.read("blue").includes("Memory of all together: 3.8Gi, a sum that has no limit. Of 5 environments it isn't known."), t.read("blue"));
assert(!t.read("red").includes("Memory of all together"), "no limit there");
// Catches: a sum of nothing that is known read as no memory, as when the list of memory fails.
const none = inTeams({ admin: true }, [environment_("e", {}), environment_("f", {})], { memoryGi: 16 });
await none.page.requests();
none.panel();
assert(none.read("blue").includes("Memory of all together: not known, a sum that has no limit.|"), none.read("blue"));
// Catches: a reason for no date that is another one, or an owner read as markup or as none.
for (const [more, said] of [[{ persistent: true }, "kept, so never deleted"], [{ cantExpire: "it has no record" }, "can't expire: it has no record"],
  [{ deleteAfter: "never" }, "never deleted by itself"], [{ sleepAfter: "never" }, "never deleted by itself"], [{ cleanup: "cleaning" }, "being cleaned up"],
  [{ goes: inDays(-1) }, "deleted any moment now if nobody uses it"], [{ owner: "<img src=x>" }, "owner \u2068<img src=x>\u2069"], [{ owner: undefined }, "no owner"], [{ lastUse: undefined }, "last use not known"]]) {
  const one = inTeams({ admin: true }, [environment_("e", more)]);
  await one.page.requests();
  one.panel();
  assert(one.row("blue", "e").includes(said), said + ": " + one.row("blue", "e"));
  // Catches: memory told where the team has no limit on it.
  assert(!/memory/i.test(one.read("blue")), one.read("blue"));
}
// Catches: a team admin given what only a global admin may, or shown what is of no team or of a team that they don't lead.
t = inTeams({ adminOf: ["blue"] }, theList);
await t.page.requests();
t.panel();
assert.deepEqual([...t.page.state.rows.keys()], ["blue"]);
assert.deepEqual(t.buttons("blue"), ["Take over left"]);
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
assert.deepEqual(t.names("blue"), ["e"], t.read("blue"));
t.answers.teams = [{ name: "blue", members: [{ key: "me", name: "me", role: "member" }] }];
await t.page.requests(); // the poll that hears it
assert(texts(t.nodes.app).join("|").includes("Only for admins"), texts(t.nodes.app).join("|"));
// Catches: the list that stays as it was after "Take over" or "Give", as the numbers are read before the environments;
// a poll that draws the panel over a name that is being typed, or rows that are drawn anew although they read the same;
// and a button that loses the focus, or is left without it when its environment went.
t = inTeams({ admin: true }, [environment_("e", { goes: inDays(3) })]);
t.page.location.hash = "#/admin/teams";
await t.page.requests();
await t.page.adminPage(); // the page of teams, as the address opens it
const shown_first = t.nodes.app.children[1], field_ = shown_first.children.find(e => e.onsubmit).children[0];
field_.value = "half a na";
const at_ = t.at("blue");
const drew = [], frame_ = t.nodes.app.replaceChildren; // counting, but still drawing: the page checks what stands there
t.nodes.app.replaceChildren = (...all) => { drew.push(all); frame_(...all); };
const before_rows = at_.children;
t.answers.environments = [environment_("e", { goes: inDays(3), lastUse: inDays(-2) })];
await t.page.refresh();
assert.deepEqual(drew, [], "a poll doesn't draw the page over what is typed");
assert.equal(at_.children, before_rows);
const focused = [];
at_.contains = () => true;
at_.querySelectorAll = () => t.all(at_).filter(e => e.tag === "button").map(b => Object.assign(b, { focus: () => focused.push(b["aria-label"]), getAttribute: () => b["aria-label"] }));
t.page.document.activeElement = { getAttribute: () => "Give e to somebody" };
t.answers.environments = [environment_("e", { goes: inDays(4) }), environment_("new", {})];
await t.page.refresh();
assert.deepEqual([t.names("blue"), field_.value, focused], [["e", "new"], "half a na", ["Give e to somebody"]]);
t.answers.environments = [environment_("new", {})];
await t.page.refresh();
assert.deepEqual([t.names("blue"), t.opened, tookFocus.splice(0).map(e => e.id)], [["new"], [], ["adminmain"]], "the page that is drawn anew is left with the focus");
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
assert.deepEqual(early.names("blue"), ["e"], early.read("blue"));
early.page.location.hash = "#/admin/settings"; // away, and back to a page that hasn't read the teams
await early.page.adminPage();
early.page.location.hash = "#/admin/teams";
early.page.state.teams = undefined; // as before the first answer, with the answer of before still in hand
await early.page.adminPage();
assert(texts(early.nodes.app).join("|").includes("Reading the teams"), texts(early.nodes.app).join("|"));
await early.page.requests();
assert(!texts(early.nodes.app).join("|").includes("Reading the teams"), texts(early.nodes.app).join("|"));
assert.deepEqual(early.names("blue"), ["e"], early.read("blue"));
// Catches: an address of an admin page that is sent to an environment instead, and the buttons of the bar left showing there.
const onAdmin = inTeams({ admin: true }, [environment_("sam-dev", {})]);
onAdmin.page.last = () => "sam-dev";
const went = [];
onAdmin.page.history = { replaceState: (_, __, url) => { went.push(url); onAdmin.page.location.hash = url; } };
onAdmin.page.location.hash = "#/admin/infra";
await onAdmin.page.refresh();
assert.deepEqual(went, [], "no address of an environment");
assert.equal(onAdmin.nodes.app.className, "admin", "the frame of an admin page");
assert.deepEqual(onAdmin.nodes.app.children.map(e => e.tag), ["nav", "main"], "the menu of the pages and the page itself");
assert.deepEqual(onAdmin.nodes.app.children[0].children.map(e => e.textContent), ["People", "Teams", "Shared infra", "Settings", "Log"]);
assert.equal(onAdmin.nodes.app.children[1].children[0].textContent, "Shared infra", "the page says which of them it is");
assert.equal(onAdmin.nodes.nav.hidden, true, "the buttons of the bar go");
assert(onAdmin.sent.includes("environments"), "the poll of the environments went as usual");
// Catches: an environment page without the buttons of its bar after an admin page.
onAdmin.page.last = () => undefined;
onAdmin.page.location.hash = "#/";
await onAdmin.page.refresh();
assert.equal(onAdmin.nodes.nav.hidden, false);
// Catches: the question of a terminal under the bar of Admin.
onAdmin.page.location.hash = "#/admin/settings";
await onAdmin.page.refresh();
assert.deepEqual([onAdmin.nodes.nav.hidden, onAdmin.nodes.here.children.length], [true, 2]);
onAdmin.page.location.hash = "#/terminal/" + "ABCDEFGH".padEnd(52, "2") + "/4711/laptop";
await onAdmin.page.refresh();
assert.deepEqual([onAdmin.nodes.nav.hidden, onAdmin.nodes.here.children.length], [false, 0]);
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
// Catches: an answer to an older question about people drawing its list, its bell and its page over a newer answer's.
{
  const two = inTeams({ admin: true }, [environment_("e", {})]);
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
  assert.equal(bellOf(two)[0], "Notifications, 1", "the bell of the newer answer stands");
}
// Catches: an answer about who is signed in that comes after signing out, drawing the page of who waits over the one
// that asks to sign in.
{
  const late = inTeams({ admin: true }, []);
  vm.runInContext(piece("async function approved(", "// The name at the right") + piece("function waitingPage(", "const later ="), late.page);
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

// What the bell says of what waits for who looks themselves: an environment of their own that will be deleted, and a
// deploy of their own that failed. It reads only what the poll of the environments and the Jobs already brought.
const dueAt = inDays(2);
const bellEnv = (name, more) => ({ name, owner: "ada-l", team: "blue", person: "me", may: ["own"], created: inDays(-10), lastUse: inDays(-2), deleteAt: dueAt, ...more });
const bellJob = (more) => ({ id: "d1", uid: "u1", ns: "sam-dev", repo: "shop", kind: "deploy", running: false, failed: true, began: true, started: inDays(-1), by: "Ada.L", ...more });
const bellFor = (me, envs, jobs) => { const b = inTeams(me, envs); b.answers.jobs = jobs; return b; };
const polled_ = async b => { await b.page.refresh(); await new Promise(r => setTimeout(r, 0)); }; // the poll of the people finishes after the page was drawn
const saidBy = b => Array.from(vm.runInContext("notices()", b.page), n => [n.text, n.href]);
// The same moment the band above an environment gives.
const onDate = stamp => new Date(stamp).toLocaleString("en-GB", { weekday: "short", day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
// Catches: a bell that says nothing of an environment that will be deleted, or of a deploy of your own that failed; one
// that takes the name of an owner as it stands, where the server writes it from a login in another case and with other
// characters; and one that names what waits in another order than requests, deletions, deploys.
let bn = bellFor({ admin: true, login: "Ada.L" }, [bellEnv("mine"), bellEnv("theirs", { owner: "bea" }), bellEnv("nobodys", { owner: "" })],
  [bellJob(), bellJob({ id: "d2", repo: "orders", by: "bea" })]);
bn.answers.people = [{ key: "gi".padEnd(20, "0"), name: "gil", number: "22", state: "waiting", since: inDays(-1), team: "blue" }];
await polled_(bn);
assert.deepEqual(bellOf(bn), ["Notifications, 3", "3"], "one of each kind, and nobody else's");
assert.deepEqual(saidBy(bn), [
  ["\u2068gil\u2069 asks to be let in for team blue", "#/admin/people"],
  [`\u2068mine\u2069 will be deleted on ${onDate(dueAt)}`, "#/ns/mine"],
  ["Deploying \u2068shop\u2069 in \u2068sam-dev\u2069 failed", "#/ns/sam-dev"]], "what the bell says, in order, and the way each leads");
bn.page.closeMenu();
const under = e => [e, ...(e.children || []).flatMap(under)];
under(bn.nodes.bell).find(e => e.tag === "button").onclick();
assert.deepEqual(under(bn.nodes.bell).find(e => e.id === "menu").children.map(e => [e.tag, e.href, e.textContent]),
  saidBy(bn).map(([text, href]) => ["a", href, text]), "the menu is a way to each, and decides nothing");
bn.page.closeMenu();
// Catches: a bell that keeps an environment whose deletion was called off, or one that is gone.
bn.answers.environments = [bellEnv("mine", { deleteAt: "" })]; // "Extend", and the server gives no date any more
await polled_(bn);
assert.deepEqual(saidBy(bn).map(n => n[1]), ["#/admin/people", "#/ns/sam-dev"], "an extended one is gone at the next poll");
bn.answers.environments = [];
await polled_(bn);
assert.deepEqual(bellOf(bn), ["Notifications, 2", "2"], "and a deleted one");
// Catches: a bell that counts a cancelled deploy, a removal, a removal that came after the deploy, one that runs again,
// one that a later deploy followed, or one that somebody else started.
for (const [jobs, shown] of [[[], false], [[bellJob()], true], [[bellJob({ cancelled: true, cancelledBy: "ada-l" })], false],
  [[bellJob({ kind: "destroy", reason: "a finalizer holds it" })], false], [[bellJob(), bellJob({ id: "d3", kind: "destroy", failed: true, reason: "a finalizer holds it" })], false],
  [[bellJob(), bellJob({ id: "d2", running: true, failed: false })], false],
  [[bellJob(), bellJob({ id: "d2", failed: false })], false], [[bellJob({ by: "bea" })], false], [[bellJob({ by: "ADA.L" })], true],
  [[bellJob({ by: "ada-l" })], false], [[bellJob(), bellJob({ id: "d2", ns: "other", failed: false })], true]]) {
  bn.answers.jobs = jobs;
  await polled_(bn);
  assert.equal(saidBy(bn).some(n => n[0].includes("Deploying")), shown, JSON.stringify(jobs));
}
// Catches: a bell only for who may decide a request, so who looks at their own environments hears nothing of them; and
// a bell that asks the server after people, or about the environments again, to fill itself.
const member = bellFor({ login: "Ada.L" }, [bellEnv("mine")], [bellJob()]);
await polled_(member);
assert.deepEqual([member.sent, bellOf(member)], [["environments", "jobs"], ["Notifications, 2", "2"]], "the bell of a member, with nothing asked for it");
member.page.location.hash = "#/admin/people";
await polled_(member);
assert.deepEqual(bellOf(member), ["Notifications, 2", "2"], "the bell holds on a page of Admin, where these two are read too");
// Catches: a bell that says "none" or "Nothing waits for you" before the environments and the Jobs were read: on the
// page of `ploceus login`, which reads neither, or while the server can't give the Jobs; and one that never comes after.
for (const [envs, jobs, label] of [[[bellEnv("mine")], [bellJob()], "Notifications, 2"], [[], [], "Notifications, none"]]) {
  const fresh_ = bellFor({ login: "Ada.L" }, envs, jobs);
  Object.assign(fresh_.page.state, { envs: [], polled: false }); // as the page starts
  fresh_.page.location.hash = "#/terminal/x";
  await polled_(fresh_);
  assert.equal(bellOf(fresh_)[0], "no bell", "the page of ploceus login");
  fresh_.page.location.hash = "";
  fresh_.answers.jobs = Promise.reject(new Error("the server can't say"));
  await assert.rejects(fresh_.page.refresh(), /can't say/);
  fresh_.page.drawBell();
  assert.equal(bellOf(fresh_)[0], "no bell", "the Jobs were never read");
  fresh_.answers.jobs = jobs;
  await polled_(fresh_);
  assert.equal(bellOf(fresh_)[0], label, "the bell comes with the first poll");
}
// Catches: who waits hidden until a poll, and their number left standing once nothing is known to wait.
const unread_ = bellFor({ admin: true, login: "Ada.L" }, [], []);
Object.assign(unread_.page.state, { polled: false });
unread_.page.location.hash = "#/terminal/x";
unread_.answers.people = [{ key: "gi".padEnd(20, "0"), name: "gil", number: "22", state: "waiting", since: inDays(-1), team: "blue" }];
await polled_(unread_);
assert.deepEqual(bellOf(unread_), ["Notifications, 1", "1"]);
unread_.answers.people = [];
await polled_(unread_);
assert.deepEqual(bellOf(unread_), ["no bell", ""]);
// Catches: a bell that says the list of who waits can't be read while it is only on its way, as on every ordinary load.
const slow_ = bellFor({ admin: true, login: "Ada.L" }, [], []);
Object.assign(slow_.page.state, { polled: false });
let sendPeople;
slow_.answers.people = new Promise(r => { sendPeople = r; });
await polled_(slow_);
assert.deepEqual(bellOf(slow_), ["no bell", ""], "the list is still on its way");
sendPeople([]);
await new Promise(r => setTimeout(r, 0));
assert.equal(bellOf(slow_)[0], "Notifications, none", "the bell comes with the list");
// Catches: a list that can't be read and is only said at the next poll, as it fails after the environments came.
const failed_ = bellFor({ admin: true, login: "Ada.L" }, [], []);
let failPeople;
failed_.answers.people = new Promise((_, r) => { failPeople = r; });
await polled_(failed_);
failPeople(new Error("no answer"));
await new Promise(r => setTimeout(r, 0));
assert.equal(bellOf(failed_)[0], "Notifications, who waits can't be read yet");
// Catches: a bell on a page of your own machine, which knows nobody's name and has no server that could decide anything.
const laptop = bellFor({ login: "Ada.L" }, [bellEnv("mine")], [bellJob()]);
laptop.page.state.cluster = false;
await polled_(laptop);
assert.deepEqual([laptop.sent, bellOf(laptop)], [["environments", "jobs"], ["no bell", ""]]);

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

// Catches: a button of the bar without its panel, a bell in the bar that nothing draws, and the panel of who waits come back.
const html = read("../internal/ui/static/index.html");
const named = [...html.matchAll(/data-panel="(\w+)"/g)].map(m => m[1]);
assert.deepEqual(named.filter(n => typeof vm.runInContext("panels", model)[n] !== "function"), []);
assert(!named.includes("waiting") && !/id="asking"/.test(html), "who waits is a page of Admin now, and opens no panel");
const bar_ = html.slice(html.indexOf('<header id="bar">'), html.indexOf("</header>"));
assert(/<div id="bell"><\/div>/.test(bar_), "the bar has a place for the bell");
assert(bar_.indexOf('data-panel="help"') < bar_.indexOf('id="bell"') && bar_.indexOf('id="bell"') < bar_.indexOf('id="who"'), "the bell stands between the panels and the name");
assert(!named.includes("settings") && !/id="setting"/.test(html), "the panel of settings is gone with its button");
assert(/<div id="here"><\/div>/.test(html), "the bar has a place for where you are");
// Catches: a name in the middle of a bar without panel buttons, such as that of an admin page.
assert(read("../internal/ui/static/style.css").includes("#bar nav[hidden]~#who{margin-left:auto}"));
// Catches: an admin page with no height of its own to scroll in, or a menu of the pages that stands beside the contents
// where there is no room for it.
const css = read("../internal/ui/static/style.css");
assert(/\.page\{height:100%;overflow:auto/.test(css), "the page scrolls by itself");
assert(/#app\.admin\{display:grid/.test(css) && /\.pages\{/.test(css), "the menu of the pages stands beside them");
const narrow = css.slice(css.indexOf("@media(max-width:860px)"));
assert(/#app\.admin\{display:block/.test(narrow) && /\.pages\{display:flex;flex-wrap:wrap/.test(narrow), "under 860px the menu stands above, in a row that wraps");
// Catches: the notice under the bell, whose lines have no room between them, whose long name is cut off instead of
// broken, and whose menu is as wide as the one line it was made for.
const notice = css.match(/#menu a\.notice\{([^}]*)\}/)?.[1] || "";
assert(/white-space:normal/.test(notice) && /line-height:1\.35/.test(notice) && /padding:/.test(notice) && /overflow-wrap:anywhere/.test(notice), "the lines of a notice have room between them and a long name is broken: " + notice);
assert(/#menu:has\(a\.notice\)\{width:min\(\d+px,calc\(100vw - \d+px\)\)\}/.test(css), "the menu of a notice takes the room there is");
assert(/#menu\{[^}]*right:0[^}]*min-width:2\d\dpx[^}]*max-width:min\(\d+px,calc\(100vw - \d+px\)\)/.test(css), "and stands no past the edge of the screen");
// Catches: a button in the bar that opens what is a page of Admin now, and one that is left without its panel.
assert(!named.includes("teams") && !named.includes("log"), "the teams and the log open no panel");
assert(!/id="(teaming|logging)"/.test(html), html);
// Catches: a demo that makes an environment whose name ends another one, or refuses one that only ends like another.
const make = async (name, body) => (await fetch("/api/environments/" + name, { method: "POST", body: JSON.stringify({ action: "create", ...body }) })).ok;
assert.deepEqual([await make("dev", { owner: "sam" }), await make("x-sam-dev", { team: "blue" }), await make("samdev", { owner: "sam" }), await make("sam-dev", { owner: "sam" })], [false, false, true, true]);
console.log(`ok: ${calls} calls, ${actions.size} actions (${[...actions].join(", ")})`);
