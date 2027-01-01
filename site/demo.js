"use strict";
/* Answers the API of docs/api.md from memory, for the demo. Time only moves when the UI asks something. */
(() => {
const minute = 60e3, hour = 60 * minute, day = 24 * hour;
const iso = t => new Date(t).toISOString().replace(/\.\d+Z$/, "Z");
const version = "1.4.0", domain = "ploceus.localhost:18088", sharedParts = ["keycloak"];

// Ports and memory (MiB). The queue below assumes that every app asks more than the 4% a full node has left.
const parts = { postgres: [5432, 256], redis: [6379, 64], rabbitmq: [5672, 192], opensearch: [9200, 900] };
const repo = (name, description, needs, apps, branches = ["main"]) => ({ name, description, needs, apps, branches });
const repos = [
  repo("shop", "Web shop and its API", ["postgres", "redis", "keycloak"], { "shop-api": 512, "shop-web": 384 }, ["main", "feature/checkout"]),
  repo("orders", "Takes and handles orders", ["postgres", "rabbitmq"], { "orders-api": 512, "orders-worker": 448 }, ["main", "feature/split-delivery"]),
  repo("payments", "Payments and refunds", ["postgres", "rabbitmq"], { payments: 512 }, ["main", "fix/refund-rounding"]),
  repo("reports", "Daily sales reports", ["postgres"], { reports: 640 }, ["trunk", "feature/older"]),
  repo("search", "Product search", ["opensearch"], { search: 512 }, ["main", "feature/synonyms"]),
  repo("mail", "Sends mail for the other services", ["rabbitmq"], { mail: 384 }),
];
const blocked = [["warehouse", "Not checked out locally"], ["handbook", "ploceus.yaml has no deploy section"]]
  .map(([name, blocker]) => ({ name, blocker, description: "", owner: "", repository: "", needs: [], version: "" }));
const catalog = [...repos.map(({ name, description, needs, branches }) => ({ name, description, needs, owner: "", repository: "", version: "", branch: branches[0], blocker: "" })), ...blocked];
const manifest = r => `name: ${r.name}
infra:
  needs: [${r.needs.join(", ")}]
build:
  service: {context: .}
deploy:
  - name: Set the image
    command: cd k8s && kustomize edit set image service=\${PLOCEUS_BUILD_SERVICE_IMAGE}
  - name: Apply
    command: kubectl apply -k k8s
`;

const envs = {}, jobs = [];
const hex = n => Array.from({ length: n }, () => Math.floor(Math.random() * 16).toString(16)).join("");
const byName = (a, b) => a.name < b.name ? -1 : 1;
const scaled = env => env.workloads.filter(w => w.kind !== "PersistentVolumeClaim");
const own = (env, name) => env.workloads.filter(w => w.repo === name);
const waiting = w => w.ready < w.wanted;
const names = list => list.map(w => w.name).join(", ");

function newEnv(name, owner, at = Date.now()) {
  return envs[name] = { name, owner, created: at, last: at, persistent: false, deleteAt: 0, cantExpire: "", repos: {}, deploys: {}, logs: {}, times: {}, runs: [], runLogs: {}, workloads: [], components: [], shared: [] };
}
const seconds = ms => (ms / 1000).toFixed(1) + " s";
const rounded = (ms, to) => Math.round(ms / to) * to;
// As kube.Remember: the latest first, and a fixed number of them.
function remember(list, took) { list.unshift(took); list.length = Math.min(list.length, 5); }
function touch(env) { env.last = Date.now(); env.deleteAt = 0; env.cantExpire = ""; }

function put(env, name, more, at, startsIn) {
  let w = env.workloads.find(x => x.name === name);
  if (!w) env.workloads.push(w = { name, kind: "Deployment", infra: false, repo: "", url: "", phase: "", laptop: "", wakes: [], queued: "", waking: false, asleep: false, created: at, ...more });
  Object.assign(w, { trouble: "", restarts: "", updated: at, wanted: 1, ready: 0, readyAt: at + startsIn, pod: hex(5) });
  env.workloads.sort(byName);
}
function putParts(env, needs, at, startsIn) {
  for (const name of needs.filter(n => parts[n] && !env.components.includes(n))) {
    const volume = name === "postgres" || name === "opensearch";
    put(env, name, { infra: true, kind: volume ? "StatefulSet" : "Deployment", size: parts[name][1], port: parts[name][0] }, at, startsIn);
    if (volume && !env.workloads.some(w => w.name === `data-${name}-0`))
      env.workloads.push({ name: `data-${name}-0`, kind: "PersistentVolumeClaim", phase: "Bound", created: at, updated: at });
    env.components.push(name);
  }
  env.shared = sharedParts.filter(n => env.shared.includes(n) || needs.includes(n));
  env.components.sort();
}
function putRepo(env, r, ref, at, startsIn, commit = hex(40)) {
  for (const [name, size] of Object.entries(r.apps))
    put(env, name, { repo: r.name, size, port: 8080, url: /-(api|worker)$|^mail$/.test(name) ? "" : `http://${name}-${env.name}.${domain}` }, at, startsIn);
  env.repos[r.name] = { commit, ref, at: iso(at), created: env.repos[r.name]?.created || iso(at), manifest: manifest(r), resources: Object.keys(r.apps).map(n => "deployment.apps/" + n) };
}

/* Sleeping and waking, after internal/wake/wake.go: infra first. The node of the demo has room for one service start at a time. */
function sleep(env) {
  for (const w of scaled(env)) if (!w.laptop) Object.assign(w, { asleep: true, queued: "", waking: false, wanted: 0, ready: 0 });
}
function wake(env, only = () => true) {
  const queue = scaled(env).filter(w => w.asleep && !w.queued && only(w));
  for (const w of queue) Object.assign(w, { queued: "waits for its turn", queuedAt: Date.now() });
  return queue.length;
}
const needsPart = (repo, w) => repos.find(r => r.name === repo).needs.includes(w.name);
function tick(env) {
  const now = Date.now(), all = scaled(env);
  for (const w of all) if (waiting(w) && now >= w.readyAt) {
    if (w.waking) w.wakes[0].steps.push({ name: "Starting", ms: rounded(w.readyAt - w.updated, 1000) });
    Object.assign(w, { ready: w.wanted, waking: false, trouble: "" });
  }
  const blockers = all.filter(w => w.infra && (w.queued || w.waking));
  let busy = all.some(w => !w.infra && w.waking);
  for (const w of all.filter(w => w.queued && now - w.queuedAt > 2500).sort((a, b) => b.infra - a.infra)) {
    const missing = w.infra ? [] : blockers.filter(b => needsPart(w.repo, b));
    if (missing.length) w.queued = "waits for " + names(missing);
    else if (!w.infra && busy) w.queued = `no node has room: ${w.name} needs ${w.size} MiB, the emptiest node (node-1) is at 81% memory and 38% CPU`;
    else {
      remember(w.wakes = w.wakes.filter(t => t.steps.length > 1), { at: iso(now), steps: [{ name: "In the queue", ms: rounded(now - w.queuedAt, 1000) }] });
      Object.assign(w, { asleep: false, queued: "", waking: true, wanted: 1, updated: now, readyAt: now + (w.infra ? 5500 : 4500), restarts: "", pod: hex(5) });
      busy ||= !w.infra;
    }
  }
}

/* A job is a list of [seconds to wait, line or action]. An action that returns false is tried again. */
function start(env, name, kind, todo, attempt) {
  if (jobs.some(j => j.running && j.repo === name && j.ns === env.name)) throw new Error("this repo already has a running job here");
  const job = { id: String(jobs.length + 1), uid: `demo-${jobs.length + 1}`, repo: name, ns: env.name, kind, running: true, failed: false, text: "", at: Date.now(), started: iso(Date.now()), marks: [], todo };
  jobs.push(job);
  if (kind === "deploy") env.deploys[name] = { state: "running", reason: "", applied: false, commit: "", ref: "", started: iso(Date.now()), ended: "", ...attempt };
  return { id: job.id };
}
function advance(job) {
  const env = envs[job.ns];
  while (job.running && job.todo.length && Date.now() >= job.at + job.todo[0][0] * 1000) {
    const [wait, what] = job.todo[0];
    if (typeof what === "function") {
      if (!env || what(job) === false) break;
      job.at = Math.max(job.at + wait * 1000, Date.now());
    } else {
      job.at += wait * 1000;
      job.text += what.replace(/^==>/, "==> " + iso(job.at)) + "\n";
      if (what.startsWith("==>")) job.marks.push([what.slice(4), rounded(job.at, 100)]);
      if (what === "==> Done") keepTimes(env, job);
    }
    job.todo.shift();
  }
  if (!env || !job.todo.length) job.running = false;
  if (!env || job.kind !== "deploy") return;
  env.logs[job.repo] = job.text;
  if (!job.running) Object.assign(env.deploys[job.repo], { ended: iso(job.at), state: job.failed ? "failed" : "done", reason: job.failed ? /^error: (.*)$/m.exec(job.text)[1] : "" });
}
// As internal/deploy/stopwatch.go: a step lasts until the next one begins.
function keepTimes(env, job) {
  const steps = job.marks.slice(0, -1).map(([name, from], i) => ({ name, ms: job.marks[i + 1][1] - from }));
  const list = env.times[job.repo] ||= [], total = t => seconds(t.steps.reduce((ms, s) => ms + s.ms, 0));
  const before = list[0] ? `, and ${total(list[0])} the time before` : "";
  remember(list, { at: iso(job.at), steps });
  job.text += [`took ${total(list[0])}${before}`, ...steps.map(s => seconds(s.ms).padStart(8) + "  " + s.name)].join("\n") + "\n";
}
function deploy(env, r, ref = "") {
  const mine = w => w.infra || w.repo === r.name;
  // As internal/checkout on this machine: git decides what a name is, and what it doesn't know is refused before a job.
  if (ref && !r.branches.includes(ref) && !/^[0-9a-f]{7,40}$/.test(ref)) throw new Error(`unknown ref ${ref}`);
  const away = own(env, r.name).find(w => w.laptop);
  touch(env);
  // A branch doesn't move in the demo, so the same one is the same commit. The working copy ("") may differ.
  const same = !!ref && env.repos[r.name]?.ref === ref && own(env, r.name).every(w => !w.asleep && !waiting(w));
  const todo = [[0.2, "==> Read manifest"]], attempt = { ref, commit: same ? env.repos[r.name].commit : hex(40) };
  if (away) {
    todo.push([1, `error: ${away.name} runs ${away.laptop}; end that command (Ctrl-C) first. If that laptop is gone, ${away.name} returns by itself after about a minute`],
      [0, "==> Failed"], [0, job => { job.failed = true; }]);
    return start(env, r.name, "deploy", todo, attempt);
  }
  const job = start(env, r.name, "deploy", todo, attempt);
  // As internal/checkout: checking out is a step, but not in the log, which doesn't exist yet.
  if (ref) {
    jobs[job.id - 1].marks.push(["Check out", rounded(Date.now(), 100)]);
    todo[0][0] = 0.8;
  }
  const woken = wake(env, mine);
  const missing = r.needs.filter(n => parts[n] && !env.components.includes(n)), all = [...env.components, ...missing].sort().join(", ");
  const image = `registry.local:5000/${env.name}/${r.name}-service`, apps = Object.keys(r.apps);
  todo.push([0.8, "1 images, 2 deploy commands"], [0, "==> Prepare infra"], [0.4, `infra ${version}: ${missing.length ? "rolling out " + all : `up to date (${all})`}`],
    [0, () => !missing.length || !scaled(env).some(w => w.infra && w.queued)],
    [0, () => putParts(env, r.needs, Date.now(), 4000)], [0, () => !missing.length || !scaled(env).some(w => w.infra && waiting(w))]);
  if (r.needs.some(n => sharedParts.includes(n))) todo.push([0, "infra shared: " + sharedParts.join(", ")]);
  if (woken) todo.push([0.3, "==> Wake what this needs"]);
  todo.push([0, () => !scaled(env).some(w => w.infra ? needsPart(r.name, w) && (w.queued || w.waking) : w.repo === r.name && w.queued)]);
  const build = same ? [[0.1, "same source as the last build, so not built again; ploceus deploy --build builds anyway"]]
    : [[0.7, "#1 load build definition from Dockerfile"], [1.2, "#5 [build 2/3] COPY . ."], [1.6, "#6 [build 3/3] RUN make"], [2, "#8 pushing " + image + ":dev"]];
  todo.push([0.3, "==> Build service"], ...build,
    [0.8, "==> Start the deploy commands"], [0.4, "==> Set the image"], [0, "+ cd k8s && kustomize edit set image service=${PLOCEUS_BUILD_SERVICE_IMAGE}"],
    [0.6, "==> Apply"], [0, "+ kubectl apply -k k8s"], ...apps.flatMap(a => [[0.2, `service/${a} ${same ? "unchanged" : "configured"}`], [0, `deployment.apps/${a} ${same ? "unchanged" : "configured"}`]]),
    [0.2, () => { env.deploys[r.name].applied = true; same ? env.repos[r.name].at = iso(Date.now()) : putRepo(env, r, ref, Date.now(), 5000, attempt.commit); }], [0, "==> Wait until it runs"],
    ...apps.filter(a => a === "orders-worker").map(a => [0, `note: ${a}: no readiness probe on container ${a}; a container without one counts as ready as soon as it starts, so add a readinessProbe`]),
    ...(same ? [[0, "no deployment or statefulset changed, and they already run"]] : [[0.3, "waiting for " + apps.join(", ")], [0, () => !own(env, r.name).some(waiting)]]),
    [1, "==> Done"]);
  return { id: job.id };
}
function destroy(env, name) {
  const gone = own(env, name);
  return start(env, name, "destroy", [...gone.map(w => [0.8, `deployment.apps "${w.name}" deleted`]), [0.6, () => {
    delete env.repos[name];
    delete env.deploys[name];
    delete env.times[name];
    const needs = Object.keys(env.repos).flatMap(n => repos.find(r => r.name === n).needs);
    env.components = env.components.filter(c => needs.includes(c));
    env.shared = env.shared.filter(c => needs.includes(c));
    env.workloads = env.workloads.filter(w => !gone.includes(w) && !(w.infra && !env.components.includes(w.name))); // volumes stay
    touch(env);
  }]]);
}

function cancel(env, id, uid) {
  const job = jobs.find(j => j.id === id && j.ns === env.name);
  if (!job) throw new Error(`there is no deploy or removal ${id} in ${env.name}`);
  if (uid && job.uid !== uid) throw new Error("it already ended"); // the page holds a job of that name that is gone
  if (!job.running) throw new Error("it already ended");
  if (job.cancelled) return;
  Object.assign(job, { cancelled: true, at: Date.now(), todo: [[1.5, "error: stopped before the end"], [0, "==> Failed"], [0, j => { j.failed = true; }]] });
}

const said = {
  postgres: ["checkpoint starting: time", "checkpoint complete: wrote 14 buffers"], redis: ["Background saving started", "DB saved on disk"],
  rabbitmq: ["accepting AMQP connection", "connection authenticated"], opensearch: ["cluster health is GREEN", "refreshed index products"],
  "orders-worker": ["order 1042 handled in 38 ms", "waiting for messages", "order 1043 handled in 41 ms"], mail: ["queue is empty", "sent order confirmation"],
};
function logs(env, w) {
  if (w.laptop) throw new Error(`${w.name} runs on a laptop, so it has no pod here; its output is in the terminal of the command that replaced it`);
  if (w.asleep) throw new Error(w.queued ? `${w.name} has no pod yet; "ploceus status -n ${env.name}" shows how far it is` : `${w.name} sleeps; "ploceus wake -n ${env.name}" starts it`);
  if (!w.ready) return "";
  const pod = w.kind === "StatefulSet" ? w.name + "-0" : `${w.name}-7d9f6c5b8-${w.pod}`, every = 7000, from = Math.max(w.updated, Date.now() - 20 * every);
  const lines = said[w.name] || ["GET /health 200 1 ms", "GET /products 200 12 ms", "POST /cart 201 19 ms", "GET /products/17 200 8 ms"];
  const line = (t, text) => `[pod/${pod}/${w.name}] ${new Date(t).toISOString()} ${text}`;
  const out = [line(from, w.updated === from ? "started" : lines[0])];
  for (let n = Math.ceil(from / every); n * every <= Date.now(); n++) out.push(line(n * every + n % 9 * 37, lines[n % lines.length]));
  return out.join("\n");
}
const yaml = (env, kind, w) => kind === "PersistentVolumeClaim"
  ? `apiVersion: v1\nkind: ${kind}\nmetadata:\n  name: ${w.name}\n  namespace: ${env.name}\nspec:\n  accessModes: [ReadWriteOnce]\n  resources:\n    requests:\n      storage: 1Gi\nstatus:\n  phase: Bound\n`
  : `apiVersion: apps/v1\nkind: ${kind}\nmetadata:\n  name: ${w.name}\n  namespace: ${env.name}\nspec:\n  replicas: ${w.wanted}\n  selector:\n    matchLabels:\n      app: ${w.name}\n  template:\n    metadata:\n      labels:\n        app: ${w.name}\n    spec:\n      containers:\n      - name: ${w.name}\n        ports:\n        - containerPort: ${w.port}\n        resources:\n          requests:\n            memory: ${w.size}Mi\nstatus:\n  readyReplicas: ${w.ready}\n`;

// As internal/lifetime tells it, with the policy of the demo: 8h without use, 7d asleep, 3d of warning.
const goes = e => e.persistent || e.cantExpire ? 0 : Math.max(e.deleteAt || e.last + 7 * day + 8 * hour, Date.now() + (e.deleteAt ? 0 : 3 * day));
const summary = e => ({ name: e.name, owner: e.owner, created: iso(e.created), ...(!e.cantExpire && { lastUse: iso(e.last) }), ...(goes(e) && { goes: iso(goes(e)) }), sleepAfter: "8h", deleteAfter: "7d", persistent: e.persistent, closed: false,
  ...(e.cantExpire && { cantExpire: e.cantExpire }), deleteAt: e.deleteAt ? iso(e.deleteAt) : "", volumes: e.deleteAt ? e.workloads.filter(w => w.kind === "PersistentVolumeClaim").length : 0 });
const shown = w => ({ name: w.name, kind: w.kind, ready: w.ready || 0, wanted: w.wanted ?? 1, asleep: !!w.asleep, infra: !!w.infra, url: w.url || "", repo: w.repo || "", phase: w.phase,
  queued: w.queued || "", waking: !!w.waking, wakes: w.wakes || [], laptop: w.laptop || "", restarts: w.ready && w.restarts || "", noProbe: w.name === "orders-worker" ? w.name : "", trouble: w.trouble && !w.asleep ? { state: "Crashing", reason: `${w.name}-7d9f6c5b8-${w.pod} ${w.trouble}` } : { state: "", reason: "" }, created: iso(w.created), updated: iso(w.updated),
  memory: w.size ? `${w.name} requests ${w.size} MiB${w.infra ? "" : " (set by Ploceus)"}, used up to ${Math.round(w.size * 0.8)} MiB` : "" });
// As internal/view works it out: a failed deploy that was applied, and everything of it runs by now.
const outcome = (env, name, d) => d.state === "failed" && d.applied && own(env, name).length && own(env, name).every(w => w.ready && !waiting(w)) ? { ...d, state: "recovered" } : d;
const view = e => ({ closed: false, last: iso(e.last), infra: { chart: "", version: e.components.length ? version : "", components: e.components, shared: e.shared },
  workloads: e.workloads.map(shown), runs: e.runs, repos: e.repos, deploys: Object.fromEntries(Object.entries(e.deploys).map(([name, d]) => [name, outcome(e, name, d)])), times: e.times });

const actions = {
  create: (env, { ns, owner }) => {
    if (envs[ns] && envs[ns].owner !== owner) throw new Error(`environment "${ns}" belongs to another person, shown as ${envs[ns].owner}; pick another name`);
    // A host ending on the longer name ends on the shorter one too, so it could be of either. The demo makes no such pair.
    const other = [...Object.keys(envs), "ploceus-shared"].find(n => ns.endsWith("-" + n) || n.endsWith("-" + ns));
    if (other === "ploceus-shared" && owner) throw new Error(`environment "${ns}" can't be made: an address can't tell it apart from the shared infra in ploceus-shared; pick another name`);
    if (other) throw new Error(owner ? `environment "${ns}" can't be made beside environment "${other}": one name ends the other, so an address can't tell them apart; pick another name`
      : `the name ${ns} can't be told apart from another one in addresses; pick another one`);
    touch(envs[ns] || newEnv(ns, owner));
  },
  persist: env => { touch(env); env.persistent = true; },
  unpersist: env => { touch(env); env.persistent = false; },
  extend: touch,
  sleep,
  wake: env => { touch(env); wake(env); },
  restart: (env, { workload }) => { touch(env); Object.assign(env.workloads.find(w => w.name === workload), { ready: 0, updated: Date.now(), readyAt: Date.now() + 4000, restarts: "", pod: hex(5) }); },
  destroy: (env, { repo }) => destroy(env, repo),
  cancel: (env, { job, uid }) => cancel(env, job, uid),
  stop: (env, { run }) => {
    const found = (env.runs || []).find(r => r.id === run);
    if (!found) throw new Error(`there is no run ${run} here`);
    if (!["queued", "starting", "running"].includes(found.state)) return { output: `run ${run} has ended already` };
    Object.assign(found, { state: "ended", exit: 143, ended: iso(Date.now()), why: "" });
    env.runLogs[found.job] = (env.runLogs[found.job] || "") + `${iso(Date.now())} stopped\n`;
    return { output: `run ${run} is being stopped` };
  },
  share: () => {}, // the demo is a laptop: nothing is shared there
  clean: () => {}, // nor is anything cleaned up or opened
  open: () => {},
  give: () => {},
  unshare: () => ({ left: ["What they started in this environment goes on, and so do the keys of its pods, which they may have copied: cleaning it up ends both"] }),
  delete: (env, { ns, confirm }) => { if (confirm !== ns) throw new Error("type the name of the environment to confirm"); delete envs[ns]; },
  deploy: (env, { repo, ref }) => deploy(env, repos.find(r => r.name === repo), ref),
};

function answer(path, query, body) {
  for (const env of Object.values(envs)) tick(env);
  for (const job of jobs) if (job.running) advance(job);
  const [root, name, sub, a, b] = path.split("/").map(decodeURIComponent), env = envs[name];
  if (root === "environments" && name && !sub && body) {
    if (!actions[body.action] || (!env && body.action !== "create")) throw new Error("unknown action");
    return actions[body.action](env, { ...body, ns: name }) || { output: "" };
  }
  if (root === "people") { // the demo is a laptop: nobody is on a list there
    if (!body && name === "account") return { key: "0123456789abcdef0123", name: query.get("name"), number: "1001", made: "2019-03-04T09:00:00Z", profile: "https://github.com/" + encodeURIComponent(query.get("name")) };
    if (!body) return [];
    if (body.action === "add") return { result: "let in", ...(body.team && { role: "member" }) };
    if (!["approve", "refuse", "block", "unblock", "appoint", "dismiss"].includes(body.action)) throw new Error("unknown action");
    return ["block", "dismiss"].includes(body.action) ? { left: ["Keys that an admin gave out as files keep working where nothing is cleaned up: ploceus env create",
      "What they started in environments of others goes on, and so do the keys of the pods there, which they may have copied: cleaning one up ends both"] } : {};
  }
  if (root === "teams") { // nor is there a team
    if (!body) return [];
    if (!["make", "admin", "member", "drop", "remove", "limit", "catalog"].includes(body.action)) throw new Error("unknown action");
    return {};
  }
  if (root === "shared") { // the demo is a laptop: the page doesn't offer it there
    if (!body) return { version, components: sharedParts };
    if (body.action === "cancel") { const job = jobs.find(j => j.id === body.job); if (body.uid && job?.uid !== body.uid) throw new Error("it already ended"); return {}; }
    if (body.action !== "install") throw new Error("unknown action");
    const at = Date.now();
    jobs.push({ id: String(jobs.length + 1), uid: `demo-${jobs.length + 1}`, repo: "", ns: "", kind: "shared", running: false, failed: false, started: iso(at), text: `==> ${iso(at)} Install the shared infra\nshared infra ${body.version || version}: ${sharedParts.join(", ")}\n==> ${iso(at)} Done\n` });
    return { id: String(jobs.length) };
  }
  if (body) return;
  if (root === "place") return { cluster: false, deploys: true }; // the demo is the UI on a laptop
  if (root === "me") return { login: "" }; // where there is nobody to sign in
  if (root === "copies") return { trouble: "" }; // the demo is a laptop: it keeps no backup to make copies of
  if (root === "catalog") return catalog;
  if (root === "jobs" && !name) return jobs.map(({ id, uid, repo, ns, kind, running, failed, started, text, cancelled }) => ({ id, uid, repo, ns, kind, running, failed, started, began: text.includes("==> "), cancelled: !!cancelled && (running || failed) }));
  const job = root === "jobs" && jobs[name - 1];
  if (job) return { running: job.running, failed: job.failed, next: job.text.length, text: job.text.slice(Number(query.get("from"))) };
  if (root !== "environments") return;
  if (!name) return Object.values(envs).sort(byName).map(summary);
  if (!env) return;
  if (!sub) return view(env);
  if (sub === "deploylog") return { output: env.logs[a] || "" };
  if (sub === "logs") {
    const run = (env.runs || []).find(r => r.job === a || r.id === a);
    if (run) return { output: env.runLogs?.[run.job] || "" };
  }
  const w = env.workloads.find(x => x.name === (sub === "yaml" ? b : a));
  if (w && sub === "logs") return { output: logs(env, w) };
  if (w && sub === "yaml") return { output: yaml(env, a, w) };
}

const network = globalThis.fetch;
globalThis.fetch = async (target, init) => {
  if (!String(target).startsWith("/api/")) return network(target, init);
  const [path, query] = target.slice(5).split("?");
  await new Promise(r => setTimeout(r, 60));
  try {
    const found = answer(path, new URLSearchParams(query), init?.body && JSON.parse(init.body));
    return found === undefined ? new Response("the demo has no answer for " + path, { status: 404 }) : Response.json(found);
  } catch (e) { return new Response(e.message, { status: 502 }); }
};

/* What the visitor finds */
function seed(name, age, idle, deployed) {
  const now = Date.now(), env = newEnv(name, "sam", now - idle);
  env.created = now - age;
  for (const [n, ref, ago] of deployed) {
    const r = repos.find(x => x.name === n), at = now - ago;
    putParts(env, r.needs, now - age, 0);
    putRepo(env, r, ref, at, 0);
    env.repos[n].created = iso(now - age);
    env.deploys[n] = { state: "done", reason: "", applied: true, commit: env.repos[n].commit, ref, started: iso(at - minute), ended: iso(at) };
    env.logs[n] = [[60, "Read manifest", "1 images, 2 deploy commands"], [58, "Prepare infra", `infra ${version}: up to date (${env.components.join(", ")})`], [55, "Build service", "#8 pushing registry.local:5000/" + name + "/" + n + "-service:dev"],
      [14, "Set the image", "+ cd k8s && kustomize edit set image service=${PLOCEUS_BUILD_SERVICE_IMAGE}"], [12, "Apply", Object.keys(r.apps).map(a => `deployment.apps/${a} configured`).join("\n")],
      [10, "Wait until it runs", "waiting for " + Object.keys(r.apps).join(", ")], [0, "Done", ""]].map(([s, step, text]) => `==> ${iso(at - s * 1000)} ${step}\n${text}\n`).join("");
  }
  tick(env);
  return env;
}
const dev = seed("sam-dev", 6 * day, 4 * minute, [["orders", "feature/split-delivery", 3 * hour], ["payments", "main", 5 * minute], ["shop", "main", 26 * hour]]);
Object.assign(dev.workloads.find(w => w.name === "orders-api"), { ready: 0, wanted: 0, laptop: `on laptop sam-laptop since ${iso(Date.now() - 40 * minute)}` });
// A failed deploy leaves what ran.
dev.deploys.shop = { state: "failed", reason: 'deploy command "Apply": exit status 1', applied: false, commit: hex(40), ref: "feature/checkout", started: iso(Date.now() - 21 * minute), ended: iso(Date.now() - 20 * minute) };
dev.logs.shop = `==> ${iso(Date.now() - 21 * minute)} Read manifest\n1 images, 2 deploy commands\n==> ${iso(Date.now() - 20 * minute)} Apply\n+ kubectl apply -k k8s\nerror: no objects passed to apply\nerror: deploy command "Apply": exit status 1\n==> ${iso(Date.now() - 20 * minute)} Failed\n`;
// One service crashes, until what it waits for is there.
const crash = "crashed 5 times: exit code 1";
const payments = dev.workloads.find(w => w.name === "payments");
Object.assign(payments, { ready: 0, readyAt: Date.now() + 1.5 * minute, trouble: crash, restarts: "6 times, last after exit code 1" });
Object.assign(dev.deploys.payments, { state: "failed", reason: `deployed, but not running: payments; payments-7d9f6c5b8-${payments.pod} ${crash}` });
dev.logs.payments = dev.logs.payments.replace(/==> (\S+) Done\n+$/, `error: ${dev.deploys.payments.reason}\nKubernetes keeps trying, so it may still start by itself; ploceus status -n sam-dev tells. Deploy again only when you changed something.\n==> $1 Failed\n`);
const runStart = Date.now() - 4 * minute, failedStart = Date.now() - 25 * minute;
dev.runs = [
  { id: "5a1e2b3c", job: "run-shop-5a1e2b3c", repo: "shop", command: "go test ./...", by: "sam", state: "running", started: iso(runStart), ended: "", why: "" },
  { id: "7d4f6a8b", job: "run-shop-7d4f6a8b", repo: "shop", command: "npm test", by: "sam", agent: true, state: "ended", exit: 1, started: iso(failedStart), ended: iso(Date.now() - 18 * minute), why: "",
    tests: { ran: 12, failed: 1, skipped: 1, failures: [{ suite: "cart", name: "adds an item", why: "Cannot find module './cart'" }] } },
];
dev.runLogs = {
  "run-shop-5a1e2b3c": `${iso(runStart)} === RUN   TestCart\n${iso(runStart + 15e3)} --- PASS: TestCart (0.02s)\n${iso(runStart + 45e3)} === RUN   TestCheckout\n`,
  "run-shop-7d4f6a8b": `${iso(failedStart)} > shop@1.0.0 test\n${iso(failedStart + minute)} Cannot find module './cart'\n${iso(Date.now() - 18 * minute)} npm test failed\n`,
};
const old = seed("sam-test", 40 * day, 16 * day, [["reports", "trunk", 16 * day]]);
sleep(old);
old.deleteAt = Date.now() + 2 * day;
const spike = seed("sam-spike", 60 * day, 30 * day, [["search", "main", 30 * day]]);
sleep(spike);
spike.cantExpire = "it has no record of its last use";
seed("showcase", 90 * day, 2 * day, [["shop", "main", 9 * day], ["search", "main", 12 * day]]).persistent = true;

globalThis.document?.addEventListener("click", e => {
  if (!e.target.closest?.(`a[href*="${domain}"]`)) return;
  e.preventDefault();
  globalThis.fail(new Error("This is a demo: nothing runs at that address."));
});
})();
