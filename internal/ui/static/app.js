"use strict";
const $ = id => document.getElementById(id);
const state = { envs: [], items: [], view: null, jobs: [], filter: "", tab: "logs" };

/* Building blocks. Everything from the cluster or a repo is set as text, never as HTML. */
function el(tag, props = {}, ...children) {
  const node = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) k.includes("-") || k === "role" ? node.setAttribute(k, v) : node[k] = v;
  node.append(...children.flat().filter(c => c !== null && c !== undefined && c !== false && c !== ""));
  return node;
}
const shapes = { search: "M10.5 4a6.5 6.5 0 1 0 0 13 6.5 6.5 0 0 0 0-13zM15.5 15.5 21 21", more: "M5 12h.01M12 12h.01M19 12h.01", close: "M6 6l12 12M18 6 6 18", bell: "M18 8A6 6 0 0 0 6 8c0 7-3 9-3 9h18s-3-2-3-9M13.7 21a2 2 0 0 1-3.4 0" };
function icon(name) {
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg"), path = document.createElementNS("http://www.w3.org/2000/svg", "path");
  svg.setAttribute("viewBox", "0 0 24 24"); svg.setAttribute("aria-hidden", "true"); path.setAttribute("d", shapes[name]);
  svg.append(path);
  return svg;
}
const button = (text, name, onclick, props = {}) => el("button", { type: "button", onclick, ...props }, name && icon(name), text);
const dot = kind => el("span", { className: "dot " + kind });
const badge = ([kind, text]) => el("span", { className: "pill" }, dot(kind), text);
const searchBox = (placeholder, oninput, id = "") => el("div", { className: "search" }, icon("search"), el("input", { id, type: "search", placeholder, "aria-label": placeholder, oninput: e => oninput(e.target.value.trim().toLowerCase()) }));

async function api(path, body) {
  const session = state.cluster && localStorage.getItem("session");
  const headers = { ...(body && { "X-Ploceus": "1" }), ...(session && { Authorization: "Bearer " + session }) };
  // A read that stops answering would hold the page still for ever. A change is never cut off: it may have happened.
  const limit = 20000;
  try {
    const res = await fetch("/api/" + path, { headers, ...(body && { method: "POST", body: JSON.stringify(body) }), ...(!body && { signal: AbortSignal.timeout(limit) }) });
    if (res.status === 401) {
      if (localStorage.getItem("session") === session) localStorage.removeItem("session"); // not one that came since
      if (!state.signedOut) signedOut("");
    }
    if (!res.ok) throw Object.assign(new Error((await res.text()).trim() || res.statusText || `the server answered with error ${res.status}`), { status: res.status });
    return await res.json(); // awaited here: the limit also cuts off a body that stops coming
  } catch (e) {
    // What the browser calls a cut-off question says nothing to who reads it.
    if (!body && ["TimeoutError", "AbortError"].includes(e.name)) throw new Error(`the server didn't answer within ${limit / 1000} seconds`);
    throw e;
  }
}
const nsPath = (ns, rest = "") => "environments/" + encodeURIComponent(ns) + rest;
const act = (ns, body) => api(nsPath(ns), body);

let errorTimer;
function fail(error) {
  if (error?.status === 401) return; // the page asks to sign in instead
  clearTimeout(errorTimer);
  $("error").textContent = error ? error.message : "";
  $("error").hidden = !error;
  if (error) errorTimer = setTimeout(() => fail(null), 12000);
}
const guarded = action => async event => {
  event?.preventDefault?.();
  const b = event?.submitter || (event?.currentTarget?.tagName === "BUTTON" ? event.currentTarget : null);
  if (b) b.disabled = true;
  fail(null);
  try { await action(event); } catch (e) { $("dialog").close(); $("sheet").close(); fail(e); } finally { if (b) b.disabled = false; }
};
// The bar of an environment page: its panel buttons show, and nothing of Admin is left in it. Not to signing in, to waiting, to a page that knows nothing of the server, or to Admin itself.
const environmentBar = on => { document.querySelector("#bar nav").hidden = !on; $("here").replaceChildren(); };
// One page at a time in #app; the class is the frame an admin page brings with it.
const drawPage = (frame, ...all) => { $("app").className = frame; $("app").replaceChildren(...all); };
// The page that stands where nothing could be drawn: what the server said, and what to do about it. The first answer
// draws over it; a poll leaves its button alone and doesn't read the same reason out again.
function pageSays(title, why, ...rest) {
  const stood = state.noAnswer;
  if (stood && stood.title === title && $("app").children[0] === stood.page) {
    if (stood.said.textContent !== why) stood.said.textContent = why;
    return;
  }
  const said = el("p", { textContent: why, role: "status" });
  const page = el("main", { className: "page" }, el("div", { className: "empty" }, el("h2", { textContent: title }), said, ...rest));
  state.noAnswer = { page, said, title };
  drawPage("", page);
}
// Said where the page does its own asking, so nobody has to press anything.
const asksAgain = () => el("p", { textContent: "The page asks again by itself.", role: "status" });

/* A part that is drawn anew keeps who stands in it: that one again, known by what names it — its aria-label, else its
 * text, and by the account of the row it stands in, so that two of the same name don't take each other's place.
 * That one gone: the part itself, which is why it has tabIndex -1. Nothing had the focus there: nothing takes it. */
// Not by what the row says, which changes while it stays the same row.
const accountOf = at => at.closest?.(".item")?.getAttribute("data-person");
function held(at) {
  const on = at?.contains?.(document.activeElement) ? document.activeElement : null;
  return on && { name: on.getAttribute("aria-label") || on.textContent, row: accountOf(on) };
}
// A disabled one can't take it, and one beside a lost choice would send what nobody saw.
function focusAgain(at, was, lost = []) {
  if (!was) return;
  const same = e => (e.getAttribute("aria-label") || e.textContent) === was.name && (!was.row || accountOf(e) === was.row) &&
    !e.disabled && !lost.some(group => group.contains(e));
  ([...at.querySelectorAll("button,a,input,select")].find(same) || at).focus();
}
// What was typed or chosen in a field that stands for nothing the server knows, and where the cursor stands: back after
// the redraw. A field that the server fills keeps what the server says. A choice that is offered no more is lost, and
// with it what was typed beside it, so that it isn't sent with another one. Returns where that happened.
const fieldOf = at => at.name || at.getAttribute("aria-label");
const fieldsOf = (at, kind) => [...(at?.querySelectorAll?.(kind) || [])];
const typedIn = at => fieldsOf(at, "input,select").filter(f => f.value).map(f => [fieldOf(f), f.value, f.selectionStart ?? f.value.length]);
function typedBack(at, all) {
  const lost = [], found = kind => all.map(([key, value, cursor]) => [fieldsOf(at, kind).find(f => fieldOf(f) === key), value, cursor]).filter(([field]) => field);
  for (const [choice, value] of found("select")) {
    if ([...choice.children].some(option => option.value === value)) choice.value = value;
    else lost.push(choice.closest(".buttons"));
  }
  for (const [field, value, cursor] of found("input")) {
    if (field.value || lost.some(group => group.contains(field))) continue;
    field.value = value;
    field.setSelectionRange?.(cursor, cursor);
  }
  return lost;
}

/* Signing in, on the server. The session is kept here and goes along with every question; there are no cookies. */
// What comes back from GitHub stands in the address: it is taken out before anything else happens with the page.
function takeSignIn(location, history) {
  const query = new URLSearchParams(location.search), back = { code: query.get("code"), state: query.get("state") };
  if (!back.state) return null;
  history.replaceState(null, "", location.pathname + location.hash);
  return back;
}
const returned = takeSignIn(location, history);

function signedOut(why) {
  state.signedOut = true;
  turn++; // what is still on its way draws nothing
  closePanel();
  for (const id of ["dialog", "sheet"]) $(id).close();
  closeMenu();
  for (const id of ["nshead", "actions", "bell", "who"]) $(id).replaceChildren();
  state.whoStamp = ""; // the name is drawn again for whoever signs in next
  state.bellStamp = ""; // and the bell for whoever signs in next
  delete $("nshead").dataset.stamp;
  $("stale").hidden = true; // nothing on this page came from a poll
  environmentBar(false);
  const said = el("p", { textContent: why, role: "status" });
  const signIn = async () => {
    try {
      const { url, key } = await api("login", {});
      sessionStorage.setItem("key", key); // only this tab can finish what it began
      // The provider sends the browser back without what followed "#", which is what was asked for.
      if (location.hash) sessionStorage.setItem("back", location.hash);
      location.assign(url);
    } catch (e) { said.textContent = e.message; }
  };
  // Only a provider the page has a name for gives its name in the button; what the server calls the rest is no text to show.
  drawPage("", el("main", { className: "page" }, el("div", { className: "empty" }, el("h2", { textContent: "Ploceus" }), said,
    button(state.signIn === "github" ? "Sign in with GitHub" : "Sign in", "", signIn, { className: "primary" }))));
}
// Whether the page may go on. A code without the key of this tab is a link that somebody else made: nothing is sent.
async function signedIn() {
  const key = sessionStorage.getItem("key");
  if (returned?.code && key) {
    sessionStorage.removeItem("key");
    try {
      localStorage.setItem("session", (await api("session", { ...returned, key })).session);
      const back = sessionStorage.getItem("back");
      if (back) {
        sessionStorage.removeItem("back");
        history.replaceState(null, "", location.pathname + back);
      }
    } catch (e) {
      signedOut(e.message);
      return false;
    }
  }
  if (!localStorage.getItem("session")) {
    signedOut(returned ? "Not signed in" : "");
    return false;
  }
  return approved();
}
// Who is signed in, asked again until the server can say and they are approved: after that the page goes on by itself.
// Waiting takes hours, so only the end of the session stops this; a sleeping laptop or a lost connection doesn't.
async function approved() {
  for (;;) {
    try {
      state.me = await api("me");
      if (state.signedOut) return false; // an answer that came after signing out brings no name back
      drawWho();
      if (!state.me.state) break;
      waitingPage();
    } catch (e) {
      if (state.signedOut) return false; // an answer that came after signing out draws no page over the one that asks to sign in
      if (e.status === 401) return false; // the page asks to sign in by now
      // The server is there and says no, or says nothing: the page says which, and gives the way out.
      pageSays("Who you are can't be read", e.message, asksAgain(), signOutButton());
    }
    await new Promise(r => setTimeout(r, 10000));
    if (state.signedOut) return false;
  }
  if (state.waiting) {
    state.waiting = false;
    state.waitingStamp = "";
    state.heard = ""; // what stands here now came from no poll
    environmentBar(true);
    drawPage("");
  }
  return true;
}
// The name at the right of the bar: one button, and in its menu the way to Admin and the way out.
function drawWho() {
  if (state.signedOut) return; // an answer that was still on its way brings no name back to the sign-in page
  const stamp = JSON.stringify([state.me?.login, adminHere()]);
  if (state.whoStamp === stamp) return;
  state.whoStamp = stamp;
  closeMenu(); // the menu that stood here goes along with the button it stood under
  const at = button(state.me.login, "", () => toggleMenu(at, ...whoMenu()), { id: "person", "aria-expanded": "false" });
  $("who").replaceChildren(el("div", { className: "menuwrap" }, at));
}
// The way out, which works without knowing who is signed in.
const signOutButton = () => button("Sign out", "", guarded(async () => {
  await api("signout", {});
  localStorage.removeItem("session");
  signedOut("");
}));
const whoMenu = () => [adminHere() && el("a", { href: "#/admin", textContent: "Admin", onclick: closeMenu }), signOutButton()];
// Whether a name that the server gives is who looks here. The page knows no key of a person, so this decides only what
// the bell shows, never a right. A Job names who started it by their login; the name on an environment is that login as
// the server writes it for a label: in lower case, what isn't a letter or a digit a hyphen, at most 40 of them.
const asLabel = login => login.toLowerCase().replace(/[^a-z0-9]/g, "-").slice(0, 40).replace(/^-+|-+$/g, "");
const ownLogin = login => !!login && !!state.me?.login && login.toLowerCase() === state.me.login.toLowerCase();
const ownName = name => !!name && !!state.me?.login && asLabel(name) === asLabel(state.me.login);
const toNs = ns => "#/ns/" + encodeURIComponent(ns); // the way to an environment, as "go" writes it
// What waits for who looks, as the bell sees it: a line of text and where it goes. The bell and the page it opens read
// nothing else: only what the page already has, so the bell asks nothing by itself and keeps nothing. A deploy started
// on a laptop is not among the Jobs, so its line stays until a deploy goes from this page or the Job is gone.
function notices() {
  const asks = adminHere() ? (state.requests || []).map(p => ({ text: `${named(p.name)} asks to be let in${p.team ? ` for team ${p.team}` : ""}`, href: "#/admin/people" })) : [];
  const ends = state.envs.filter(e => e.deleteAt && ownName(e.owner)).map(e => ({ text: `${named(e.name)} will be deleted ${ending(e)}`, href: toNs(e.name) }));
  const latest = new Map(); // the newest Job of every repository in every environment, as the page reads them: old first
  for (const j of state.jobs) latest.set(`${j.ns}/${j.repo}`, j);
  const deploys = [...latest.values()].filter(j => j.kind === "deploy" && j.failed && !j.cancelled && ownLogin(j.by))
    .map(j => ({ text: `Deploying ${named(j.repo)} in ${named(j.ns)} failed`, href: toNs(j.ns) }));
  return [...asks, ...ends, ...deploys];
}
// The bell in the bar, for everybody signed in on the server: the number of what waits for them beside it, and a menu
// of the ways to them. It is drawn in place and takes the focus back, so that a poll takes none away, and it decides
// nothing itself.
function drawBell() {
  if (state.signedOut || !state.cluster) return; // an answer that was still on its way brings no bell back to the sign-in page; a page on your own machine knows nobody's name
  const list = notices(), unread = !!adminHere() && !state.requests; // then nobody can say that nobody waits
  // Without a line, the bell says something only once the environments and the Jobs were read, and the list of who waits
  // was read or couldn't be: an answer still on its way is neither "nothing waits" nor a failure.
  const claims = list.length > 0 || !!state.polled && (!unread || !!state.unheard);
  const stamp = JSON.stringify([claims, unread, list]);
  if (state.bellStamp === stamp) return;
  state.bellStamp = stamp;
  const focused = $("bell").contains?.(document.activeElement); // asked first: a link in the menu goes with the menu
  if (menuButton?.id === "notices") closeMenu(); // the menu that stood here goes along with the button it stood under
  if (!claims) return $("bell").replaceChildren();
  const at = button("", "bell", () => toggleMenu(at, ...bellMenu(list, unread)), { id: "notices", "aria-label": `Notifications, ${list.length || (unread ? "who waits can't be read yet" : "none")}`, "aria-expanded": "false" });
  $("bell").replaceChildren(el("div", { className: "menuwrap" }, at, list.length > 0 && el("span", { className: "count", textContent: String(list.length) })));
  if (focused) at.focus();
}
const bellMenu = (list, unread) => list.length ? list.map(n => el("a", { href: n.href, className: "notice", textContent: n.text, onclick: closeMenu }))
  : [el("p", { textContent: unread ? "Who waits can't be read yet." : "Nothing waits for you." })];
// Drawn again only when something changed, or the choice of a team closes under somebody's hand.
function waitingPage() {
  const { login, state: standing, since, team, teams } = state.me;
  const stamp = () => JSON.stringify([login, standing, since, state.me.team, teams]);
  if (state.waiting && stamp() === state.waitingStamp) return;
  state.waitingStamp = stamp();
  const text = standing === "waiting" ? `${login}, you asked to be let in on ${new Date(since).toLocaleString("en-GB", { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" })}. An admin has to approve you. This page goes on by itself then.`
    : "You aren't approved for this installation; ask an admin.";
  const choice = standing === "waiting" && teams && el("select", {}, el("option", { value: "", textContent: "Choose a team", disabled: true }), teams.map(name => el("option", { value: name, textContent: name })));
  if (choice) {
    choice.value = team || "";
    choice.onchange = async () => {
      fail(null);
      try {
        await api("me", { team: choice.value });
        state.me.team = choice.value;
        state.waitingStamp = stamp();
      } catch (e) {
        state.waitingStamp = ""; // the next look at the server draws what holds
        fail(e);
      }
    };
  }
  state.waiting = true;
  $("stale").hidden = true; // nothing on this page came from a poll
  environmentBar(false);
  drawPage("", el("main", { className: "page" }, el("div", { className: "empty" }, el("h2", { textContent: standing === "waiting" ? "Waiting for approval" : "Not approved" }), el("p", { textContent: text, role: "status" }),
    choice && el("label", {}, "The team you ask for", choice))));
}

const later = (iso, h) => new Date(new Date(iso).getTime() + h * 36e5).toLocaleString("en-GB", { weekday: "short", day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
const spell = p => p.replace(/^(\d+)([dhm])$/, (_, n, unit) => `${n} ${{ d: "day", h: "hour", m: "minute" }[unit]}${n === "1" ? "" : "s"}`);
function lifetime(e) {
  if (e?.persistent) return "Never sleeps, never deleted.";
  if (e?.cantExpire && !e.deleteAt) return `Can't expire: ${e.cantExpire}.`;
  if (!e?.sleepAfter) return "";
  if (e.sleepAfter === "never") return "Never sleeps by itself.";
  return `Sleeps after ${spell(e.sleepAfter)} without use. ` + (e.deleteAfter === "never" ? "Never deleted by itself." : `Deleted after ${spell(e.deleteAfter)} asleep, with a warning first.`);
}
function ago(iso) {
  const s = Math.max(0, (Date.now() - new Date(iso)) / 1000);
  if (s < 60) return "just now";
  const [n, unit] = s < 3600 ? [s / 60, "minute"] : s < 86400 ? [s / 3600, "hour"] : [s / 86400, "day"];
  return unit === "day" && n < 2 ? "yesterday" : `${Math.floor(n)} ${unit}${Math.floor(n) === 1 ? "" : "s"} ago`;
}
function route() {
  // An address that can't be read is taken as it stands: it is whatever somebody typed or followed.
  const [, page, ns, ...key] = location.hash.split("/").map(part => { try { return decodeURIComponent(part); } catch { return part; } });
  return { page: page || "", ns, key: key.join("/") };
}
const go = (ns, key = "") => { location.hash = "#/ns/" + encodeURIComponent(ns) + (key && "/" + key.split("/").map(encodeURIComponent).join("/")); };
// The server in the cluster can't do what needs a laptop: the page says which command does, there.
const deployAway = ns => `Deploy from your machine: ploceus deploy <folder> -n ${ns}`;
const deployButton = ns => works(ns) ? button("Deploy repo", "", () => deploySheet(ns), { className: "primary", ...(state.noDeploys && { disabled: true, title: deployAway(ns) }) }) : "";
const last = () => { const n = localStorage.getItem("ns"); return state.envs.some(e => e.name === n) ? n : state.envs[0]?.name; };

/* Model: the tree on the left */
// The list without what changes by itself, for what is drawn anew only when something else did: an open choice closes.
const steady = envs => envs.map(({ lastUse, goes, memoryGi, ...e }) => e);
const kinds = { PersistentVolumeClaim: "Volume" };
// Whether who looks may do this there: "change", "own" or "times". On a laptop everything; on the server only what "may" names.
const may = (ns, what) => !state.cluster || !!state.envs.find(e => e.name === ns)?.may?.includes(what);
// A closed environment takes no work until it is open again, whoever asks.
const shut = ns => !!state.envs.find(e => e.name === ns)?.closed;
const works = ns => may(ns, "change") && !shut(ns);
const teamOf = ns => state.envs.find(e => e.name === ns)?.team;
// Whether the catalog lets that environment get that repository. On a laptop there are no teams.
const takes = (ns, item) => !state.cluster || !!teamOf(ns) && !!item.teams?.some(t => t === "all" || t === teamOf(ns));
// How far a clean-up is. A cluster admin closes without one.
const cleanups = { cleaning: "Cleaning up", settling: "Almost done", clean: "Clean" };
const cleanedBy = by => by === "-" ? "by itself, as its owner left" : "by " + by;
const opens = ns => { const e = state.envs.find(e => e.name === ns); return state.cluster && e?.cleanup === "clean" && may(ns, "own") && !e.notOpen; };
// Giving is for global admins, and not of one that a cluster admin closed.
const givable = ns => { const e = state.envs.find(e => e.name === ns); return state.cluster && isAdmin() && !!e && !(e.closed && !e.cleanup); };
// Of names that a person may have forged, only those of the catalog are shown.
const known = names => (names || []).filter(n => state.items.some(i => i.name === n));
function workloadStatus(w) {
  const trouble = w.trouble.state && [["Crashing", "Can't start"].includes(w.trouble.state) ? "bad" : "wait", w.trouble.state];
  if (w.kind === "Job") return w.phase === "Running" && trouble || [{ Completed: "ok", Failed: "bad" }[w.phase] || "wait", w.phase];
  if (w.kind === "PersistentVolumeClaim") return w.phase === "Bound" ? ["ok", "Bound"] : ["wait", w.phase];
  if (w.laptop) return ["wait", "On a laptop"];
  if (w.queued) return ["wait", "Queued"];
  if (w.asleep) return ["", "Sleeping"];
  if (w.wanted === 0) return ["", "Scaled to 0"];
  return trouble || (w.ready >= w.wanted ? ["ok", "Running"] : ["wait", "Starting"]);
}
// How the last deploy ended, when that is news. What runs now is on the parts themselves.
const endings = { running: ["wait", "Deploying"], failed: ["bad", "Deploy failed"], unfinished: ["bad", "Deploy unfinished"], left: ["bad", "Not fully removed"], recovered: ["ok", "Recovered"] };
const version = d => [d.ref || "working copy", d.commit.slice(0, 7)].filter(Boolean).join(" ");
const tried = c => ["Deployment", "StatefulSet"].includes(c.w.kind) && c.w.wanted > 0 && !c.w.laptop && c.status[0] !== "ok"; // by Kubernetes, right now
function deployNews({ deploy: d, record, children }) {
  if (d?.state === "left") return "Removing it stopped halfway, or still goes on elsewhere. Remove it again to finish.";
  if (d?.state === "recovered") return `It runs now, though the last deploy (${version(d)}) ended with an error ${ago(d.ended)}: ${d.reason}`;
  if (d?.state === "failed") return `The last deploy (${version(d)}) ${d.applied ? "was applied, but ended with an error" : "failed"} ${ago(d.ended)}: ${d.reason}` + (!d.applied && record ? "\nThe version below was deployed before it." : d.applied && children.some(tried) ? "\nKubernetes keeps trying, so it may still start by itself." : "");
  if (d?.state === "unfinished") return `The last deploy (${version(d)}) started ${ago(d.started)} and never ended. Deploy again to finish it.`;
  return "";
}
// What the deploy or removal that was started has to say, beside what the environment remembers.
function jobNews(j) {
  if (!j) return "";
  const removal = j.kind === "destroy", by = name => name ? " by " + name : "";
  if (j.running && j.cancelled) return "Stopping after this step." + (j.cancelledBy ? ` Cancelled by ${j.cancelledBy}.` : "");
  if (j.running && j.waiting) return sentence(j.waiting);
  if (j.running) return j.by ? `${removal ? "Removing" : "Deploying"}, by ${j.by}.` : "";
  if (!j.failed) return "";
  if (j.cancelled) return "Cancelled" + by(j.cancelledBy) + ".";
  return removal && j.reason ? "Removing it failed: " + j.reason : "";
}
const sentence = text => text.startsWith("waits ") ? "W" + text.slice(1) + "." : text;
// Why parts don't run. On the page of their repository a reason has to say which part it is about.
function causes(node) {
  return (node.children || [node]).filter(c => c.w?.trouble.reason)
    .map(({ name, w: { trouble: { reason } } }) => !node.children || reason.startsWith(name) ? reason : `${name}: ${reason}`);
}
function tree(ns) {
  const latest = {}; // a volume of a StatefulSet is called <claim>-<StatefulSet>-<number>
  const v = { ...state.view, workloads: state.view.workloads.map(w => {
    if (w.kind !== "PersistentVolumeClaim" || w.repo || w.infra) return w;
    const owner = state.view.workloads.find(s => s.kind === "StatefulSet" && /-\d+$/.test(w.name) && w.name.replace(/-\d+$/, "").endsWith("-" + s.name));
    return owner ? { ...w, repo: owner.repo, infra: owner.infra } : w;
  }).sort((a, b) => (a.kind === "PersistentVolumeClaim") - (b.kind === "PersistentVolumeClaim")) };
  // The environment knows how a deploy ended once it began, but its entry may still be that of an earlier one.
  // A deploy that started later also hides a removal that failed.
  for (const j of state.jobs) if (j.ns === ns) latest[j.repo] = !j.running && (j.began || j.kind === "destroy") && new Date(v.deploys[j.repo]?.started) >= new Date(j.started) ? undefined : j;
  const names = new Set([...Object.keys(v.repos), ...Object.keys(v.deploys), ...Object.values(latest).filter(j => j?.running || (j?.failed && j.kind === "deploy")).map(j => j.repo)]);
  const leaf = w => ({ key: w.kind + "/" + w.name, name: w.name, kind: kinds[w.kind] || w.kind, status: workloadStatus(w), w });
  const nodes = [...names].sort().map(name => {
    const job = latest[name], children = v.workloads.filter(w => w.repo === name).map(leaf);
    let deploy = v.deploys[name];
    if (deploy?.applied && deploy.state !== "running" && !v.repos[name]) deploy = { ...deploy, state: "left" }; // destroy takes the record of what runs first
    if (deploy?.state === "recovered" && children.some(c => c.status[0] === "bad")) deploy = { ...deploy, state: "failed" }; // a job that failed
    const status = job?.running ? ["wait", job.cancelled ? "Stopping" : job.waiting ? "Waiting" : job.kind === "destroy" ? "Removing" : "Deploying"] : job?.failed ? ["bad", job.cancelled ? "Cancelled" : "Failed"] : deploy?.state !== "running" && children.length && children.every(c => c.status[1] === "Sleeping") ? ["", "Sleeping"]
      : endings[deploy?.state] ? endings[deploy.state]
      : children.some(c => c.w.laptop) ? ["wait", "On a laptop"] : children.some(c => c.status[0] === "bad") ? ["bad", "Has a problem"] : children.some(c => c.status[0] === "wait") ? ["wait", "Starting"] : ["ok", "Live"];
    return { key: "env/" + name, name, kind: "Repo", status, job, deploy, record: v.repos[name], times: v.times[name], children };
  });
  const infra = v.workloads.filter(w => w.infra && !w.repo).map(leaf);
  if (infra.length) nodes.push({ key: "infra", name: "Infra", kind: "Version " + v.infra.version, children: infra,
    status: infra.some(c => c.status[0] === "bad") ? ["bad", "Has a problem"] : infra.some(c => c.status[0] === "wait") ? ["wait", "Starting"] : infra.every(c => c.status[1] === "Sleeping") ? ["", "Sleeping"] : ["ok", "Live"] });
  return nodes.concat(v.workloads.filter(w => !w.infra && !w.repo).map(leaf));
}
const find = (nodes, key) => nodes.flatMap(n => [n, ...(n.children || [])]).find(n => n.key === key);

/* Namespace page */
function namespacePage(ns) {
  if (!$("ns") || $("ns").dataset.ns !== ns) {
    state.filter = "";
    drawPage("", el("div", { id: "ns", "data-ns": ns },
      el("section", { id: "tree", "aria-label": "Repos and resources" }, searchBox("Filter", q => { state.filter = q; drawTree(ns); }), el("div", { id: "rows" })),
      el("section", { id: "right" }, el("div", { id: "ending", role: "status", hidden: true }), el("div", { id: "wake", role: "status", hidden: true }), el("article", { id: "detail", tabIndex: -1 }))));
    $("nshead").dataset.stamp = "";
    delete $("actions").dataset.stamp;
    detail.shown = "";
  }
  drawActions(ns);
  drawHead(ns);
  if ($("drawer").dataset.panel === "local" && localStamp() !== $("drawer").dataset.stamp) redrawLocal();
  drawEnding(ns);
  drawWake(ns);
  drawTree(ns);
  detail(ns);
}

// Drawn anew when the right to change comes or goes, and when it is closed or opened.
function drawActions(ns) {
  const stamp = JSON.stringify([ns, works(ns), opens(ns)]);
  if ($("actions").dataset.stamp === stamp) return;
  $("actions").dataset.stamp = stamp;
  $("actions").replaceChildren(...[opens(ns) && button("Open", "", () => openDialog(ns), { className: "primary" }), deployButton(ns),
    el("div", { className: "menuwrap" }, button("", "more", () => environmentMenu(ns), { id: "more", "aria-label": "Environment actions", "aria-expanded": "false" }))].filter(Boolean));
}

/* The ending band warns before an environment is deleted, also when that is not the one on screen. */
const ending = e => new Date(e.deleteAt) < new Date() ? "any moment now" : "on " + later(e.deleteAt, 0);
function drawEnding(ns) {
  const here = state.envs.find(e => e.name === ns && e.deleteAt), others = state.envs.filter(e => e.name !== ns && e.deleteAt);
  const title = here && `${ns} will be deleted ${ending(here)}`, change = may(ns, "change");
  const text = here && `It has not been used for a long time. ${here.later ? "That date is later than the policy gives. " : ""}${here.volumes ? `Its ${here.volumes === 1 ? "volume" : here.volumes + " volumes"} and all data in ${here.volumes === 1 ? "it" : "them"} will be lost. ` : ""}${change ? "Extend to start its idle time again." : ""}`;
  const band = $("ending"), stamp = JSON.stringify([title, text, change, others.map(e => [e.name, ending(e)])]);
  if (band.dataset.stamp === stamp) return;
  const focus = state.toEnding === ns ? ns : band.contains(document.activeElement) && document.activeElement.dataset.env;
  state.toEnding = "";
  band.dataset.stamp = stamp;
  band.hidden = !here && !others.length;
  band.replaceChildren(...(here ? [el("div", {}, el("b", { textContent: title }), el("span", { className: "soft", textContent: text })),
      change ? button("Extend", "", guarded(async () => { await act(ns, { action: "extend" }); await refresh(); $("more").focus(); }), { className: "primary", "data-env": ns, "aria-label": "Extend " + ns }) : ""] : []),
    ...(others.length ? [el("p", {}, here ? "Also:" : "Will be deleted:", others.map(e => button(`${e.name} ${ending(e)}`, "", () => { state.toEnding = e.name; go(e.name); }, { "data-env": e.name })))] : []));
  if (focus) ([...band.querySelectorAll("button")].find(b => b.dataset.env === focus) || $("more")).focus();
}

/* The wake band says what an environment waits for, until everything runs. */
function drawWake(ns) {
  const all = state.view.workloads.filter(w => ["Deployment", "StatefulSet"].includes(w.kind));
  const queued = all.filter(w => w.queued), starting = all.filter(w => w.waking && w.ready < w.wanted), asleep = all.filter(w => w.asleep && !w.queued);
  const reasons = [...new Set(queued.map(w => w.queued))];
  const why = reasons.length < 2 ? reasons[0] : reasons.map(r => `${queued.filter(w => w.queued === r).map(w => w.name).join(", ")} (${r})`).join(", ");
  const run = action => guarded(async () => { await act(ns, { action }); await refresh(); });
  const [title, text, button_] = queued.length + starting.length
    ? [starting.length ? `Waking: ${starting.map(w => w.name).join(", ")} starting` : "Waiting for room in the cluster", queued.length ? `${queued.length} still queued: ${why}. You can close this page.` : "Almost there.", button("Cancel, back to sleep", "", run("sleep"))]
    : asleep.length ? [asleep.length === all.length ? "Sleeping" : `${asleep.length} of ${all.length} sleeping`, !state.envs.find(e => e.name === ns)?.deleteAt ? "Volumes are kept." : shut(ns) ? "" : "Waking it also calls off the deletion.", button("Wake", "", run("wake"), { className: "primary" })] : [];
  const change = works(ns), stamp = JSON.stringify([title, text, change]);
  if ($("wake").dataset.stamp === stamp) return;
  $("wake").dataset.stamp = stamp;
  $("wake").hidden = !title;
  $("wake").replaceChildren(...(title ? [el("div", {}, el("b", { textContent: title }), el("span", { className: "soft", textContent: text })), change ? button_ : ""] : []));
}

const envSelect = ns => el("select", { "aria-label": "Environment", onchange: e => e.target.value === "+" ? (e.target.value = ns, newDialog()) : go(e.target.value) },
  state.envs.map(e => el("option", { value: e.name, textContent: e.name + (e.deleteAt ? " (will be deleted)" : ""), selected: e.name === ns })), el("option", { value: "+", textContent: "New environment..." }));

// An environment that the server may not look into still has the choice of the others, and says what to do.
function closedPage(ns, why) {
  localStorage.setItem("ns", ns);
  if ($("app").firstChild?.getAttribute?.("data-closed") === ns) return;
  $("nshead").replaceChildren(envSelect(ns));
  $("actions").replaceChildren();
  drawPage("", el("main", { className: "page", "data-closed": ns }, el("div", { className: "empty" }, el("h2", { textContent: ns }), el("p", { textContent: why }))));
}

function drawHead(ns) {
  const info = state.envs.find(e => e.name === ns), scaled = state.view.workloads.filter(w => w.wanted || w.asleep);
  const asleep = scaled.some(w => w.asleep);
  const unowned = state.cluster && isAdmin() && !!info && !(info.person && info.team);
  const stamp = JSON.stringify([steady(state.envs), asleep, unowned, givable(ns)]);
  if ($("nshead").dataset.stamp === stamp) return;
  $("nshead").dataset.stamp = stamp;
  $("nshead").replaceChildren(envSelect(ns),
    info?.closed ? el("span", { className: "pill", textContent: cleanups[info.cleanup] || "Closed", title: "Nothing is made or changed in it until it is open again" }) : "",
    unowned ? el("p", { className: "soft" }, "Not given to anybody") : "",
    unowned && givable(ns) ? button("Give to somebody", "", () => giveDialog(ns)) : "",
    info?.cleanedBy ? el("p", { className: "soft", textContent: "Cleaned up " + cleanedBy(info.cleanedBy) }) : "",
    info?.left ? el("p", { className: "why", textContent: "Not clean yet: " + info.left }) : "",
    info?.notOpen ? el("p", { className: "why", textContent: "You can't open it: " + info.notOpen }) : "",
    asleep ? badge(["", "Sleeping"]) : "", !info?.persistent ? "" : el("span", { className: "pill", textContent: "Kept", title: "Never sleeps and is never deleted automatically" }),
    ...(info?.cantExpire ? cantExpire(info) : []), ...(info?.aboveLimit ? aboveLimit(info) : []));
}

// Why an environment is never deleted although nobody decided that, and the way out, for who may change it. With a date
// the band above has the button.
function cantExpire({ name, cantExpire: why, noExtend, deleteAt }) {
  return [el("span", { className: "pill", textContent: "Can't expire" }), el("p", { className: "why", textContent: "Because " + why }),
    !noExtend && !deleteAt && may(name, "change") ? button("Extend", "", guarded(async () => { await act(name, { action: "extend" }); await refresh(); }), { "aria-label": "Extend " + name }) : ""];
}

// More memory or time than the team is allowed: it keeps it until somebody who may changes it.
function aboveLimit({ aboveLimit: why }) {
  return [el("span", { className: "pill", textContent: "Above the limit" }), el("p", { className: "why", textContent: "Because " + why })];
}

function drawTree(ns) {
  const nodes = tree(ns), selected = route().key || nodes[0]?.key;
  const hit = n => (n.name + " " + n.kind).toLowerCase().includes(state.filter);
  const pick = (n, className, ...content) => el("button", { type: "button", className: "pick " + className, "data-key": n.key, "aria-current": String(n.key === selected), onclick: () => go(ns, n.key) }, content);
  // The head only names the group. Every part shows its own state, so the head adds only what the parts can't tell.
  const head = n => pick(n, "head", el("b", { textContent: n.name }), el("small", { textContent: n.record || n.deploy ? (n.record || n.deploy).ref || "Working copy" : n.kind }),
    (n.job?.running || n.job?.failed || endings[n.deploy?.state] || !n.children.length) && el("span", { className: "state" }, dot(n.status[0]), n.status[1]));
  const part = n => pick(n, "part", dot(n.status[0]), el("b", { textContent: n.name }), el("small", { textContent: n.status[0] === "ok" ? n.kind + (n.w.noProbe ? ", no probe" : "") : n.status[1] }));
  const cards = nodes.filter(n => hit(n) || n.children?.some(hit)).map(n => {
    if (!n.children) return el("div", { className: "nest" }, part(n));
    return el("div", { className: "nest" }, head(n), n.children.filter(c => hit(n) || hit(c)).map(part));
  });
  const focus = document.activeElement?.closest?.("#rows") && document.activeElement.dataset.key;
  $("rows").replaceChildren(...(cards.length ? cards : nodes.length ? [el("p", { className: "soft", textContent: "Nothing matches this filter." })] : []));
  if (focus) [...$("rows").querySelectorAll(".pick")].find(b => b.dataset.key === focus)?.focus();
}

/* The menu under a button: the one of an environment, and the one at the name. A click elsewhere, the focus going out of
 * it and Escape close it; none of them takes the focus back, except Escape, which gives it to the button. */
let menuButton = null, menuNode = null; // the button the menu stands under, to give the focus back to it
// One listener for the whole page: one per menu is used up by a click inside it, and the menu then stands for good, with
// the poll waiting while it does. No setTimeout to wait the click that opens a menu out: that button is in a .menuwrap too.
document.addEventListener("click", e => { if (!e.target.closest(".menuwrap")) closeMenu(); });
function closeMenu() {
  if (!menuNode) return;
  menuNode.remove();
  menuButton.setAttribute("aria-expanded", "false");
  menuButton = menuNode = null;
}
function toggleMenu(at, ...items) {
  const open = menuButton; // one that was drawn away along with its button counts for nothing
  closeMenu();
  if (open === at) return;
  menuButton = at;
  menuNode = el("div", { id: "menu" }, ...items);
  at.setAttribute("aria-expanded", "true");
  at.after(menuNode);
  // The bar wraps on a narrow screen, so the button can stand at its left edge while the menu hangs at the right of it.
  menuNode.style.right = Math.min(0, menuNode.getBoundingClientRect().left - 8) + "px";
  // Where the focus went can't be told without a relatedTarget: a click on nothing, another window. There the click closes it.
  const left = e => { if (menuButton === at && e.relatedTarget && e.relatedTarget.closest(".menuwrap") !== at.closest(".menuwrap")) closeMenu(); };
  menuNode.addEventListener("focusout", left);
  at.onblur = left; // the button is no part of the menu; a property, since #more outlives its menus
}
function environmentMenu(ns) {
  const info = state.envs.find(e => e.name === ns), asleep = state.view.workloads.some(w => w.asleep);
  // The menu stands under its button: every line closes it and leaves the focus there, so that a dialog gives it back.
  const leave = () => { closeMenu(); $("more")?.focus(); };
  const run = action => guarded(async () => { leave(); await act(ns, { action }); await refresh(); });
  const admin = () => [state.cluster && may(ns, "own") && button("Share", "", () => { leave(); shareDialog(ns); }), state.cluster && may(ns, "times") && button("Times", "", () => { leave(); timesDialog(ns); }), may(ns, "times") && (info.persistent ? button("Stop keeping", "", run("unpersist")) : !info.noKeep && button("Keep forever", "", run("persist"))),
    givable(ns) && button("Give to somebody", "", () => { leave(); giveDialog(ns); }, { className: "danger" }),
    state.cluster && may(ns, "own") && !info.cleanup && button("Clean up", "", () => { leave(); cleanDialog(ns); }, { className: "danger" }),
    button("New environment", "", () => { leave(); newDialog(); }), may(ns, "own") && button("Delete environment", "", () => { leave(); deleteDialog(ns); }, { className: "danger" })];
  toggleMenu($("more"), works(ns) && (asleep ? button("Wake", "", run("wake")) : button("Sleep", "", run("sleep"))),
    admin(),
    el("p", { className: "soft", textContent: lifetime(info) }));
}

/* Detail panel */
let token = 0;
function detail(ns) {
  const nodes = tree(ns), node = find(nodes, route().key) || nodes[0], box = $("detail");
  const change = may(ns, "change"), work = works(ns);
  const stamp = JSON.stringify([ns, node ? { ...node, children: node.children?.map(c => [c.key, c.w.url, c.w.trouble.reason, c.status]) } : [state.view.last, steady(state.envs.filter(e => e.name === ns))], state.tab, change, work]);
  if (stamp === detail.shown) return;
  const same = detail.key === ns + "/" + node?.key + "/" + state.tab + "/" + (node?.job?.id || "") + "/" + (node?.record?.at || "") + "/" + (node?.deploy?.ended || "");
  detail.shown = stamp;
  const was = held(box);
  if (!node) {
    detail.key = "";
    const info = state.envs.find(e => e.name === ns);
    box.replaceChildren(el("div", { className: "empty" }, el("h2", { textContent: "This nest is still empty" }),
      el("p", { textContent: `${!work ? "Nothing is deployed here." : state.noDeploys ? deployAway(ns) + "." : "Pick a repository from the catalog to start."}${info?.persistent || info?.deleteAt ? "" : " " + lifetime(info)}` }), deployButton(ns)));
    focusAgain(box, was);
    return;
  }
  detail.key = ns + "/" + node.key + "/" + state.tab + "/" + (node.job?.id || "") + "/" + (node.record?.at || "") + "/" + (node.deploy?.ended || "");
  const w = node.w, env = node.key.startsWith("env/"), busy = node.job?.running || node.deploy?.state === "running", item = env && state.items.find(i => i.name === node.name && takes(ns, i));
  const actions = !change ? [] : env ? [node.job?.running && !node.job.cancelled && button("Cancel", "", () => cancelDialog(ns, node.job)),
      work && item && !item.blocker && !state.noDeploys && button("Deploy again", "", () => deploySheet(ns, node.name, (node.record || node.deploy)?.ref), { disabled: !!busy }),
      work && !state.noDeploys && (node.record || node.deploy) && button("Remove", "", () => destroyDialog(ns, node.name), { disabled: !!busy })]
    : work && w && ["Deployment", "StatefulSet"].includes(w.kind) ? [!w.asleep && !w.laptop && button("Restart", "", guarded(async () => { await act(ns, { action: "restart", workload: w.name }); await refresh(); }))] : [];
  const urls = (env ? node.children.map(c => c.w.url) : [w?.url]).filter(Boolean);
  const facts = [urls.length && ["Open", urls.map(u => el("a", { href: u, target: "_blank", rel: "noopener", textContent: u }))],
    item?.repository && ["Source", [el("a", { href: item.repository, target: "_blank", rel: "noopener", textContent: item.repository })]],
    node.record && ["Version", [node.record.ref || "Working copy"]], node.record?.commit && ["Commit", [node.record.commit.slice(0, 7)]],
    w && ["Deployment", "StatefulSet"].includes(w.kind) && ["Replicas", [`${w.ready}/${w.wanted}`]], w?.memory && ["Memory", [w.memory]], w?.restarts && ["Restarted", [w.restarts]], w?.noProbe && ["Readiness", [`No readiness probe on container ${w.noProbe}: a container without one counts as ready as soon as it starts. Add a readinessProbe.`]], w?.laptop && ["Runs", [w.laptop]],
    node.key === "infra" && ["Version", [state.view.infra.version]], node.key === "infra" && ["Parts", [state.view.infra.components.join(", ") || "none"]],
    node.key === "infra" && state.view.infra.shared?.length > 0 && ["Shared", [state.view.infra.shared.join(", ") + " (one copy for all environments)"]],
    (node.record?.created || w?.created) && ["Created", [ago(node.record?.created || w.created)]], (node.record?.at || w?.updated) && ["Updated", [ago(node.record?.at || w.updated)]]].filter(Boolean);
  const told = env && !busy && deployNews(node), recovered = node.deploy?.state === "recovered", started = env && jobNews(node.job);
  const news = [told, ...causes(node)].filter(Boolean);
  const tabs = node.key === "infra" || w?.kind === "PersistentVolumeClaim" ? (w ? ["yaml"] : []) : w?.kind === "Job" ? ["logs", "yaml"] : ["logs", "times", "yaml"];
  const tab = tabs.includes(state.tab) ? state.tab : tabs[0];
  const pane = same && box.querySelector(".pane") || el("div", { className: "pane" });
  box.replaceChildren(el("header", {}, el("h2", { textContent: node.name }), badge(node.status), actions.some(Boolean) && el("div", { className: "do" }, actions)),
    started ? el("p", { className: node.job.running ? "soft" : "why", textContent: started }) : "",
    ...news.map(text => el("p", { className: recovered && text === told ? "why ok" : "why", textContent: text })),
    el("dl", { className: "facts" }, facts.map(([t, d]) => el("div", {}, el("dt", { textContent: t }), el("dd", {}, d)))),
    tabs.length ? el("div", { className: "tabs", role: "tablist" }, tabs.map(t => button({ logs: "Logs", times: "Times", yaml: "YAML" }[t], "", () => { state.tab = t; detail(ns); }, { role: "tab", "aria-selected": String(t === tab) }))) : "",
    tabs.length ? pane : "");
  focusAgain(box, was);
  if (tab === "times") return pane.replaceChildren(timesTable(env ? node.times : w.wakes));
  if (same || !tabs.length) return;
  const mine = ++token, live = () => mine === token && pane.isConnected;
  const load = tab === "yaml" ? env ? showText(pane, async () => node.record?.manifest || "") : showText(pane, async () => (await api(nsPath(ns, `/yaml/${w.kind}/${encodeURIComponent(w.name)}`))).output)
    : env ? deployLogs(pane, ns, node, live) : workloadLogs(pane, ns, w, live);
  load.catch(e => { if (live()) pane.replaceChildren(el("div", { className: "empty", textContent: e.message })); });
}

// Where the time of the last deploys or wakes went: a row per step, a column per time, the latest first.
function timesTable(list) {
  if (!list?.length) return el("div", { className: "empty", textContent: "Nothing measured yet." });
  const names = [...new Set(list.flatMap(t => t.steps.map(s => s.name)))];
  const sum = steps => steps.length ? (steps.reduce((ms, s) => ms + s.ms, 0) / 1000).toFixed(1) + " s" : "";
  const row = (title, cells) => el("tr", {}, el("th", { scope: "row", textContent: title }), cells.map(c => el("td", { textContent: c })));
  const open = steps => steps.length === 1 && steps[0].name === "In the queue"; // a wake that never ran has no total
  return el("div", { className: "scroll", tabIndex: 0 }, el("table", { className: "times" },
    el("thead", {}, el("tr", {}, el("th", { scope: "col", textContent: "Step" }), list.map(t => el("th", { scope: "col", textContent: ago(t.at) })))),
    el("tbody", {}, names.map(n => row(n, list.map(t => sum(t.steps.filter(s => s.name === n)))))),
    el("tfoot", {}, row("Total", list.map(t => open(t.steps) ? "" : sum(t.steps))))));
}

async function showText(pane, get) {
  const text = await get();
  pane.replaceChildren(el("div", { className: "scroll", tabIndex: 0, textContent: text || "Nothing to show yet." }));
}

// A deploy log is a list of steps: "==> <time> <name>", closed by Done or Failed.
function steps(text) {
  const list = [];
  for (const line of text.split("\n")) {
    const m = /^==> (\S+) (.*)$/.exec(line);
    if (m) list.push({ at: m[1], name: m[2], lines: [] });
    else if (line && list.length) list.at(-1).lines.push(line);
    else if (line) list.push({ at: "", name: "Start", lines: [line] });
  }
  const closed = ["Done", "Failed"].includes(list.at(-1)?.name) ? list.pop() : null, end = closed?.name || "", endAt = closed?.at;
  return { list, end, endAt };
}

const took = (from, to) => { const s = Math.round((new Date(to) - new Date(from)) / 1000); return !from || !to || s < 0 ? "" : s < 60 ? `${s} s` : `${Math.floor(s / 60)} min ${s % 60} s`; };

// A deploy that was cancelled while it waits leaves no Job and no log of its own.
const noLog = () => state.cluster ? "No log of this deploy here: it ran on another machine, it was cancelled before it started, or its log is no longer kept." : "No deploy log on this machine.";

async function deployLogs(pane, ns, node, live) {
  const box = el("div", { className: "scroll", tabIndex: 0 }), opened = new Map();
  pane.replaceChildren(box);
  let text = "", drawn = null;
  for (let from = 0, running = true; running && live();) {
    if (node.job) {
      // One that was cancelled while it waited is gone.
      const j = await api(`jobs/${node.job.id}?from=${from}`).catch(e => { if (e.status === 404) return { text: "", next: from }; throw e; });
      text += j.text; from = j.next; running = j.running;
      if (!running && j.failed && !text.includes("Failed")) text += `\n==> ${new Date().toISOString()} Failed`;
    } else { text = (await api(nsPath(ns, "/deploylog/" + encodeURIComponent(node.name)))).output; running = false; }
    if (!live()) return;
    const waiting = running && !text && state.jobs.find(j => j.id === node.job?.id)?.waiting;
    if (text + waiting !== drawn) {
      drawn = text + waiting;
      const { list, end, endAt } = steps(text), bottom = box.scrollHeight - box.scrollTop - box.clientHeight < 60;
      box.replaceChildren(...(list.length ? list.map((s, i) => {
        const now = i === list.length - 1, kind = now && end === "Failed" ? "bad" : now && running ? "wait" : "ok";
        const d = el("details", { className: "run " + kind, open: opened.get(i) ?? (kind !== "ok") },
          el("summary", { "data-n": String(i + 1), onclick: () => opened.set(i, !d.open) }, el("b", { textContent: s.name }), el("time", { textContent: took(s.at, list[i + 1]?.at || endAt) })),
          el("pre", { textContent: s.lines.join("\n") || "No output." }));
        return d;
      }) : [el("p", { className: "soft", textContent: running ? waiting ? sentence(waiting) : "Starting" : noLog() })]));
      if (bottom && running) box.scrollTop = box.scrollHeight;
    }
    if (running) await new Promise(r => setTimeout(r, state.cluster ? 2000 : 700));
  }
  if (node.job && live()) refresh().catch(fail);
}

async function workloadLogs(pane, ns, w, live) {
  const box = el("div", { className: "scroll", tabIndex: 0 });
  const stamps = el("input", { type: "checkbox", checked: localStorage.getItem("stamps") !== "off" });
  const pod = el("select", { "aria-label": "Pod" }), container = el("select", { "aria-label": "Container" });
  let lines = [], drawn = "";
  const fill = (select, all, names) => {
    const keep = select.value;
    select.replaceChildren(el("option", { value: "", textContent: all }), ...[...new Set(names)].map(n => el("option", { value: n, textContent: n, selected: n === keep })));
  };
  const draw = () => {
    const bottom = box.scrollHeight - box.scrollTop - box.clientHeight < 60;
    const rows = lines.filter(l => (!pod.value || l.pod === pod.value) && (!container.value || l.container === container.value));
    box.replaceChildren(...(rows.length ? rows.map(l => el("div", {}, stamps.checked && l.at && el("span", { className: "t", textContent: l.at.slice(0, 22).replace("T", " ") + "  " }),
      l.pod && el("span", { className: "p", textContent: l.pod + "  " }), l.container && el("span", { className: "c", textContent: l.container + "  " }), l.text)) : ["No output."]));
    if (bottom) box.scrollTop = box.scrollHeight;
  };
  stamps.onchange = () => { localStorage.setItem("stamps", stamps.checked ? "on" : "off"); draw(); };
  pod.onchange = container.onchange = draw;
  pane.replaceChildren(el("div", { className: "opts" }, el("label", {}, stamps, "Timestamps"), el("label", {}, "Pod:", pod), el("label", {}, "Container:", container)), box);
  while (live()) {
    if (!document.hidden) {
      // Why there are no logs stands where they would, and the next round asks again: a wake brings them.
      const { output } = await api(nsPath(ns, "/logs/" + encodeURIComponent(w.name))).catch(e => ({ output: e.message }));
      if (!live()) return;
      if (output !== drawn || !box.childNodes.length) {
        drawn = output;
        lines = output.split("\n").filter(Boolean).map(line => {
          const m = /^\[pod\/([^/]+)\/([^\]]+)\] (\d{4}-\S+) ?(.*)$/.exec(line);
          return m ? { pod: m[1], container: m[2], at: m[3], text: m[4] } : { text: line };
        });
        fill(pod, "All pods", lines.map(l => l.pod).filter(Boolean)); fill(container, "All containers", lines.map(l => l.container).filter(Boolean));
        draw();
      }
    }
    await new Promise(r => setTimeout(r, 3000));
  }
}

/* Choosing a repo to deploy: the catalog left, its options right */
const repoRow = (i, props = {}, extra) => el(props.onclick ? "button" : "div", { className: "item" + (i.blocker ? " off" : ""), ...(props.onclick ? { type: "button" } : {}), ...props },
  el("div", {}, el("b", { textContent: i.name }), i.description && el("span", { textContent: i.description }), i.blocker && el("span", { textContent: i.blocker })), extra || "");

// What the server knows of an organisation whose public repositories are in its catalog.
function organisationSays(o) {
  // With the date when it isn't today: a list can be days old while GitHub is away.
  const at = stamp => new Date(stamp).toLocaleString("en-GB", { ...(new Date(stamp).toDateString() !== new Date().toDateString() && { day: "numeric", month: "short" }), hour: "2-digit", minute: "2-digit" });
  const read = o.readAt ? `${o.repositories} ${o.repositories === 1 ? "repository" : "repositories"}, read at ${at(o.readAt)}` : "not read yet";
  const chose = o.teams ? ` (chosen by team ${o.teams.join(", ")})` : ""; // only a global admin hears it
  return `${o.name}${chose}: ${read}` + (o.problem ? `. ${o.problem}${o.nextAt ? "; asked again at " + at(o.nextAt) : ""}` : "");
}
// The catalog of the server changes by itself: it is read again when it is looked at. A failure keeps what was there.
function readAgain(then) {
  if (!state.cluster) return;
  const keep = key => answer => { state[key] = answer; then(); };
  api("catalog").then(keep("items")).catch(fail);
  api("catalog/organisations").then(keep("organisations")).catch(fail);
}

function deploySheet(ns, preset, ref) {
  if (!ns) return newDialog();
  let chosen = null, query = "";
  const submit = el("button", { type: "submit", className: "primary", textContent: "Deploy", disabled: true });
  const list = el("div", { className: "list" }), options = el("div", { className: "options" }, el("p", { className: "soft", textContent: "Choose a repo on the left." }));
  // The server can't list branches: there it is typed, and the catalog fills in one.
  const branch = state.cluster ? el("input", { autocomplete: "off" }) : el("select", {});
  const target = el("select", {}, state.envs.filter(e => works(e.name)).map(e => el("option", { value: e.name, textContent: e.name, selected: e.name === ns })));
  // Why the list is empty however one searches, or nothing.
  const none = () => !teamOf(ns) ? `The server deploys only into environments of a team, which ${ns} isn't. On your own machine: ploceus deploy <folder> -n ${ns}`
    : `No repository can be deployed here: the catalog has none ready for team ${teamOf(ns)}. A cluster admin names the teams of a repository in ploceus-catalog, or an organisation in the values of the chart. An admin of the team can choose others on the page of the teams.`;
  const draw = () => {
    const ready = state.items.filter(i => !i.blocker && takes(ns, i)), hits = ready.filter(i => (i.name + " " + i.description).toLowerCase().includes(query));
    list.replaceChildren(...hits.map(i => repoRow(i, { onclick: () => choose(i), "aria-pressed": String(i.name === chosen?.name) })),
      el("p", { className: "soft", textContent: state.cluster && !ready.length ? none() : `${state.items.filter(i => i.blocker).length} other repos can't be deployed yet. The catalog says why.` }));
  };
  const choose = item => {
    chosen = item; submit.disabled = false;
    // Only environments that may get it: the choice made before stays when it is one.
    const to = takes(target.value, item) ? target.value : ns;
    target.replaceChildren(...state.envs.filter(e => works(e.name) && takes(e.name, item)).map(e => el("option", { value: e.name, textContent: e.name, selected: e.name === to })));
    draw();
    if (state.cluster) branch.value = ref || item.branch || "";
    else {
      branch.replaceChildren(el("option", { value: "", textContent: "Working copy" }));
      api("branches?repo=" + encodeURIComponent(item.name)).then(names => { if (chosen === item) branch.append(...names.map(b => el("option", { value: b, textContent: b, selected: b === ref }))); }).catch(fail);
    }
    options.replaceChildren(el("h2", { textContent: item.name }), state.cluster && item.repository && el("p", { className: "soft", textContent: item.repository }) || "", el("label", {}, "Environment", target), el("label", {}, state.cluster ? "Branch or commit" : "Version", branch),
      item.needs.length ? el("p", { className: "soft", textContent: "Prepared first: " + item.needs.join(", ") + (item.version ? ` (${item.version})` : "") }) : "");
    submit.focus();
  };
  $("sheet").replaceChildren(el("form", { onsubmit: guarded(async () => {
    const to = target.value, name = chosen.name;
    // The address that the sheet showed: the server refuses when the name is another repository by now.
    const repository = state.cluster && chosen.repository || undefined; // left out where there is none
    await act(to, { action: "deploy", repo: name, ref: branch.value, repository });
    state.tab = "logs";
    closePanel();
    $("sheet").close();
    go(to, "env/" + name);
    await refresh();
  }) }, el("h2", { textContent: "Deploy a repo" }), el("div", { className: "two" }, el("div", { className: "choose" }, searchBox("Search repos", q => { query = q; draw(); }), list), options),
    el("div", { className: "foot" }, button("Cancel", "", () => $("sheet").close()), submit)));
  draw();
  $("sheet").showModal();
  // Once something is chosen it stays, with what was typed beside it.
  const choosePreset = () => {
    const item = !chosen && state.items.find(i => i.name === preset && !i.blocker && takes(ns, i));
    if (item) choose(item);
  };
  choosePreset();
  readAgain(() => { draw(); choosePreset(); });
}

/* Values that somebody else can change meanwhile. A refusal leaves what was typed; after a 409 the present values stand
   beside it, and the next save is about those. */
function valueForm({ fields, shown, read, save, typing, about = [], below = [], buttons = [] }) {
  const inputs = fields.map(f => el("input", { name: f.name, value: String(shown[f.name] ?? ""), autocomplete: "off", ...(f.hint && { placeholder: f.hint }) }));
  const present = fields.map(() => el("span", { className: "soft" }));
  const said = el("p", { className: "why", role: "alert", hidden: true });
  const submit = el("button", { type: "submit", className: "primary", textContent: "Save" });
  const typed = () => Object.fromEntries(fields.map((f, i) => [f.name, inputs[i].value.trim()]));
  const say = text => { said.textContent = text; said.hidden = !text; };
  let own = shown; // what the fields were filled with, or what was last saved from them
  const attempt = async action => {
    say("");
    try {
      const written = await action(shown);
      if (written) { // what holds now; an action that wrote nothing gives none
        shown = own = written;
        for (const beside of present) beside.textContent = "";
      }
    } catch (e) {
      say(e.message);
      if (e.status !== 409) return;
      try { shown = await read(); } catch (again) { return say(`${e.message}\nThe present values can't be read: ${again.message}`); }
      fields.forEach((f, i) => {
        const differs = String(shown[f.name] ?? "") !== String(own[f.name] ?? "");
        present[i].textContent = shown.unreadable ? "Now: can't be read" : differs ? `Now: ${shown[f.name] ?? f.empty}` : "";
      });
    }
  };
  for (const input of inputs) input.oninput = () => typing?.(typed());
  const node = el("form", { className: "values", onsubmit: async event => {
    event.preventDefault();
    submit.disabled = true;
    await attempt(seen => save(typed(), seen));
    submit.disabled = false;
  } }, ...about, ...fields.map((f, i) => el("label", {}, f.label, inputs[i], ...(f.note ? [f.note] : []), present[i])), ...below, said, el("div", { className: "foot" }, ...buttons, submit));
  return { node, attempt, typed, submit, inputs };
}
// What was left empty isn't sent: the server says what that means.
const filled = values => Object.fromEntries(Object.entries(values).filter(([, v]) => v !== ""));
const periods = "Periods are typed as 8h, 3d or never.";
const environments = n => `${n} ${n === 1 ? "environment" : "environments"}`;

function formDialog(title, form) {
  $("dialog").replaceChildren(form.node);
  form.node.prepend(el("h2", { textContent: title }));
  $("dialog").showModal();
}
const closeButton = () => button("Cancel", "", () => $("dialog").close());

/* The policy, for a global admin. Before it is saved the page names what it would delete soon. A time that the values of
   the chart give can be typed over to see that, not saved. */
const policyFields = [{ name: "sleepAfter", label: "Sleep after, without use" }, { name: "deleteAfter", label: "Delete after, asleep" }, { name: "warning", label: "Warn before deleting" }];
// Only what the two texts are is judged: the server says which ones are periods.
const samePeriod = (typed, held) => held !== undefined && (typed === held || seconds(typed) === seconds(held));
async function policySettings(box) {
  let policy;
  try { policy = await api("policy"); } catch (e) { return box.replaceChildren(el("p", { className: "why", role: "alert", textContent: `The policy can't be shown: ${e.message}` })); }
  const question = el("div", {}), done = el("p", { className: "soft", role: "status" });
  const clear = () => { question.replaceChildren(); done.textContent = ""; };
  const broken = el("p", { className: "why" });
  const fields = policyFields.map(f => ({ ...f, empty: "none", note: el("span", { className: "soft" }) }));
  const managed = () => policy.managed || [];
  // A time of the chart without a value is one that can't be used.
  const wrongInGit = () => managed().some(name => !policy[name]);
  let form;
  const mark = () => {
    for (const f of fields) f.note.textContent = managed().includes(f.name) ? "managed in git" : "";
    broken.hidden = !policy.unreadable;
    broken.textContent = policy.unreadable ? `The policy can't be read, so nothing is deleted: ${policy.unreadable}.${wrongInGit() ? "" : " Saving replaces it."}` : "";
    form.submit.textContent = managed().length === fields.length || wrongInGit() ? "Show what this would delete" : "Save";
  };
  const offer = values => {
    const differs = managed().filter(name => !samePeriod(values[name], policy[name]));
    const change = differs.length ? differs : managed().length === fields.length ? managed() : [];
    if (change.length) return el("p", { className: "soft", textContent: `Managed in git: change ${change.map(name => "policy." + name).join(", ")} in the values of the chart. An upgrade makes it hold.` });
    const yes = button("Save this policy", "", async () => {
      yes.disabled = true;
      await form.attempt(async seen => {
        question.replaceChildren();
        await api("policy", { action: "set", sleepAfter: values.sleepAfter, deleteAfter: values.deleteAfter, warning: values.warning, shown: seen });
        done.textContent = "Saved.";
        broken.hidden = true;
        return { ...values, ...(policy.managed && { managed: policy.managed }) }; // not asked again: what somebody saves after this has to be refused next time
      });
    }, { className: "primary" });
    return el("div", { className: "foot" }, button("Don't save", "", clear), yes);
  };
  form = valueForm({ fields, shown: policy, typing: clear, below: [question, done],
    read: async () => { policy = await api("policy"); mark(); return policy; },
    about: [el("p", { className: "soft", textContent: `For every environment without times of its own. ${periods} A warning longer than "delete after" counts as long as that.` }),
      broken],
    save: async values => {
      clear();
      let found;
      try { found = await api("policy/deletions?" + new URLSearchParams(values)); } catch (e) {
        if (e.status === 400) throw e; // it says what is wrong with a period
        throw new Error(`Not saved: what this would delete can't be worked out: ${e.message}`);
      }
      if (JSON.stringify(form.typed()) !== JSON.stringify(values)) return; // typed on meanwhile: no question about old values
      const goes = found.deletions.map(d => el("li", { textContent: `${d.name}, ${ending({ deleteAt: d.at })}${d.anyway ? ", as with the present policy" : ""}` }));
      question.replaceChildren(el("p", { textContent: goes.length ? "With this policy these are deleted within three days:" : "With this policy no environment is deleted within three days." }),
        goes.length ? el("ul", {}, goes) : "", found.unknown ? el("p", { className: "why", textContent: `Of ${environments(found.unknown)} it isn't known.` }) : "",
        offer(values));
    },
  });
  mark();
  box.replaceChildren(form.node);
}

/* The shared infra, for a global admin: what runs, and the Job that installs or upgrades it. */
async function sharedSettings(box) {
  const again = () => sharedSettings(box);
  let infra, job;
  try {
    [infra, job] = await Promise.all([api("shared"), api("jobs").then(all => all.findLast(j => j.kind === "shared"))]);
  } catch (e) { return box.replaceChildren(el("p", { className: "why", role: "alert", textContent: `The shared infra can't be shown: ${e.message}` })); }
  const version = el("input", { name: "version", autocomplete: "off", placeholder: "the newest" });
  const install = el("form", { className: "values", onsubmit: guarded(async () => {
    const wanted = version.value.trim();
    await api("shared", { action: "install", version: wanted });
    await again();
  }) }, el("label", {}, "Version, empty: the newest", version), el("div", { className: "foot" }, el("button", { type: "submit", className: "primary", textContent: "Install" })));
  const stop = () => dialog("Stop installing the shared infra?", ["Stop", "danger", "Keep going"], async () => { await api("shared", { action: "cancel", job: job.id, uid: job.uid }); again(); },
    el("p", { textContent: "Helm finishes what it is doing. Before that, nothing changes." }));
  const going = () => job.cancelled ? `Stopping. Cancelled by ${job.cancelledBy}.` : job.waiting ? `It ${job.waiting}.` : `Installing, by ${job.by}.`;
  const output = el("div", {});
  box.replaceChildren(...[
    el("p", { textContent: infra.version ? `Version ${infra.version} runs: ${infra.components.join(", ")}.` : "No shared infra is installed." }),
    job?.running ? el("div", {}, el("p", { role: "status", textContent: going() }), !job.cancelled && button("Cancel", "", stop)) : install,
    job?.failed && el("p", { className: "why", role: "alert", textContent: job.cancelled ? `The install was cancelled by ${job.cancelledBy}.` : `The install failed: ${job.reason}` }),
    job && output].filter(Boolean));
  if (!job) return;
  // One that is drawn again, or a page that was left, is followed no more.
  const live = () => output.isConnected && route().page === "admin" && route().ns === "infra";
  deployLogs(output, "", { name: "", job }, live).then(() => job.running && live() && again()).catch(fail);
}

/* The limits of a team, for a global admin. They replace each other as a whole. A limit from the values of the chart
   stands as an empty field, so that saving sends nothing that was inherited. */
const limitFields = [{ name: "environments", label: "Environments, at most" }, { name: "memoryGi", label: "Memory of each environment, in Gi" },
  { name: "sleepAfter", label: "Sleep after, at most" }, { name: "deleteAfter", label: "Delete after, at most" }];
// What stands in the fields: undefined where the team sets nothing, "none" where it has no limit on purpose.
function ownLimits({ fromValues = [], noLimit = [], unreadable, why, ...holds }) {
  const own = {};
  for (const { name } of limitFields) own[name] = noLimit.includes(name) ? "none" : fromValues.includes(name) ? undefined : holds[name];
  // A fault in the values leaves what the team set itself readable.
  return { ...own, unreadable: unreadable && !why };
}
// What an empty field means.
function hintOf(name, standard, why) {
  if (standard[name] !== undefined) return `${standard[name]}, the standard`;
  return why ? "the standard, if any" : "no limit";
}
function limitsDialog(team) {
  const teamIn = teams => {
    const found = teams?.find(t => t.name === team);
    if (!found) throw new Error(`there is no team ${team}`);
    return { limits: found.limits || {}, standard: found.standard || {} };
  };
  let now;
  try { now = teamIn(state.teams); } catch (e) { return fail(e); }
  const fields = limitFields.map(f => ({ ...f }));
  // The two times are one: beside a sleep after of its own, an empty delete after is no limit.
  const hints = (values = {}) => {
    for (const f of fields) {
      const alone = f.name === "deleteAfter" && values.sleepAfter;
      f.empty = alone ? "no limit" : hintOf(f.name, now.standard, now.limits.why);
      f.hint = f.empty;
    }
  };
  const typing = values => {
    hints(values);
    fields.forEach((f, i) => { form.inputs[i].placeholder = f.hint; });
  };
  hints(ownLimits(now.limits));
  const fault = () => now.limits.why ? `Nothing new: ${now.limits.why}.` : now.limits.unreadable ? "The limits can't be read. Saving replaces all of them." : "";
  const broken = el("p", { className: "why", textContent: fault() });
  const form = valueForm({ fields, shown: ownLimits(now.limits), typing, buttons: [closeButton()],
    read: async () => {
      now = teamIn(await api("teams"));
      broken.textContent = fault();
      typing(form.typed());
      return ownLimits(now.limits);
    },
    about: [el("p", { className: "soft", textContent: `Empty takes the standard of the values of the chart, and is no limit where there is none. none is no limit, whatever the standard. The two times go together: a team with one of its own, or none for sleep after, takes neither of the standard. A lower limit stops and deletes nothing. Periods are typed as 8h or 3d.` }), broken],
    save: async values => {
      const to = filled(values), noLimit = [];
      for (const key of ["environments", "memoryGi", "sleepAfter"]) {
        if (to[key]?.toLowerCase() !== "none") continue;
        noLimit.push(key);
        delete to[key];
      }
      if (to.deleteAfter?.toLowerCase() === "none") {
        if (!to.sleepAfter && !noLimit.includes("sleepAfter")) throw new Error("Delete after goes with sleep after: type a time or none there.");
        delete to.deleteAfter;
      }
      // What isn't a number goes as it was typed, and the server refuses it.
      for (const key of ["environments", "memoryGi"]) if (/^\d+$/.test(to[key])) to[key] = Number(to[key]);
      if (noLimit.length) to.noLimit = noLimit;
      const body = { action: "limit", ...to, shown: now.limits };
      await api("teams/" + encodeURIComponent(team), body);
      $("dialog").close();
      await requests().catch(fail);
    },
  });
  formDialog(`Limits of team ${team}`, form);
}

/* The organisations and repositories that a team chose in place of those of the values. */
function repositoriesDialog(team) {
  const teamIn = teams => {
    const found = teams?.find(t => t.name === team);
    if (!found) throw new Error(`there is no team ${team}`);
    return { chosen: found.repositories || [], standard: (found.standardRepositories || []).join(", "), problem: found.repositoriesProblem };
  };
  let now;
  try { now = teamIn(state.teams); } catch (e) { return fail(e); }
  const own = () => ({ ...(now.chosen.length && { repositories: now.chosen.join(", ") }), ...(now.problem && { unreadable: true }) });
  const hint = () => now.standard ? `${now.standard}, the default` : "none: the values name no organisation, or can't be read";
  // The server says the whole of what is wrong and what to do; the dialog only makes it a sentence of its own.
  const fault = () => now.problem ? now.problem[0].toUpperCase() + now.problem.slice(1) + "." : "";
  const broken = el("p", { className: "why", textContent: fault() });
  const field = { name: "repositories", label: "Organisations and repositories", hint: hint(), empty: hint() };
  const form = valueForm({ fields: [field], shown: own(), buttons: [closeButton()],
    read: async () => {
      now = teamIn(await api("teams"));
      broken.textContent = fault();
      return own();
    },
    about: [el("p", { className: "soft", textContent: `What the team can deploy from public repositories at GitHub: organisations, or organisation/repository, separated by commas. What is chosen replaces the default as a whole; empty is the default.` }),
      el("p", { className: "soft", textContent: `Who deploys a repository can read its source, and its code runs as admin of the environment. Only public repositories come this way. Nothing that runs is touched; "Deploy again" brings the repository that has the name then.` }), broken],
    save: async values => {
      const repositories = values.repositories.split(/[\s,]+/).filter(Boolean);
      await api("teams/" + encodeURIComponent(team), { action: "catalog", repositories, shown: now.chosen });
      $("dialog").close();
      readAgain(() => {});
      await requests().catch(fail);
    },
  });
  formDialog(`Repositories of team ${team}`, form);
}

/* The times of one environment, within the limits of its team. */
// Only to say when it would be: whether a text is a period, the server says.
function seconds(text) {
  if (text === "never") return Infinity;
  const days = /^(\d+)d$/.exec(text);
  if (days) return days[1] * 86400;
  if (!/^(\d+[hms])+$/.test(text)) return NaN;
  return [...text.matchAll(/(\d+)([hms])/g)].reduce((all, [, n, unit]) => all + n * { h: 3600, m: 60, s: 1 }[unit], 0);
}
function earliest(sleepAfter, deleteAfter) {
  const sleep = seconds(sleepAfter), asleep = seconds(deleteAfter);
  if (Number.isNaN(sleep + asleep)) return "";
  const at = s => later(new Date(Date.now() + s * 1000).toISOString(), 0);
  if (sleep === Infinity) return "It never sleeps by itself, so it is never deleted by itself.";
  return `Saved now and not used, it sleeps ${at(sleep)} at the earliest, ` + (asleep === Infinity ? "and is never deleted by itself." : `and is deleted ${at(sleep + asleep)} at the earliest.`);
}
const timesDialog = guarded(async ns => {
  const info = state.envs.find(e => e.name === ns);
  if (!info?.times) return;
  let policy = info.times.policy, most = "";
  if (info.team) {
    try {
      const limits = (await api("teams")).find(t => t.name === info.team)?.limits || {};
      const allows = [limits.sleepAfter && `sleep after ${limits.sleepAfter}`, limits.deleteAfter && `delete after ${limits.deleteAfter}`].filter(Boolean);
      most = limits.why ? `Nothing new in team ${info.team}: ${limits.why}.` : limits.unreadable ? `The limits of team ${info.team} can't be read.` : allows.length ? `Team ${info.team} allows at most: ${allows.join(" and ")}.${isAdmin() ? " A global admin may go above that." : ""}` : `Team ${info.team} has no limit on time.`;
    } catch (e) { most = `What team ${info.team} allows can't be read: ${e.message}`; }
  }
  const then = el("p", { className: "soft", role: "status" });
  const say = values => { then.textContent = info.persistent ? "" : earliest(values.sleepAfter || policy.sleepAfter || "", values.deleteAfter || policy.deleteAfter || ""); };
  const follows = () => `Empty follows the policy: sleep after ${policy.sleepAfter}, delete after ${policy.deleteAfter}.`;
  const followed = el("p", { className: "soft", textContent: follows() });
  const form = valueForm({ fields: [{ name: "sleepAfter", label: "Sleep after, without use", empty: "as the policy says" }, { name: "deleteAfter", label: "Delete after, asleep", empty: "as the policy says" }],
    shown: info.times.own, typing: say, buttons: [closeButton()], below: [then],
    read: async () => {
      const times = (await api("environments")).find(e => e.name === ns)?.times;
      if (!times) throw new Error(`the times of ${ns} aren't yours to set any more`);
      policy = times.policy;
      followed.textContent = follows();
      say(form.typed());
      return times.own;
    },
    about: [followed, el("p", { className: "soft", textContent: `${most} ${periods} Saving counts as use: its idle time starts again.${info.persistent ? " It is kept, so these count once it isn't." : ""}`.trim() })],
    save: async (values, seen) => {
      await act(ns, { action: "times", ...filled(values), shown: seen });
      $("dialog").close();
      await refresh().catch(fail);
    },
  });
  say(form.typed());
  formDialog(`Times of ${ns}`, form);
});

/* Small dialogs */
function dialog(title, submit, onsubmit, ...content) {
  $("dialog").replaceChildren(el("form", { onsubmit: guarded(async e => {
    const then = await onsubmit?.(e);
    $("dialog").close();
    if (typeof then === "function") await then(); // another dialog, which the close above would have taken along
    await refresh().catch(fail); // not closing that one
  }) },
    el("h2", { textContent: title }), ...content,
    el("div", { className: "foot" }, button(submit ? submit[2] || "Cancel" : "Close", "", () => $("dialog").close()), submit && el("button", { type: "submit", className: submit[1], textContent: submit[0] }))));
  $("dialog").showModal();
}
function destroyDialog(ns, repo) {
  dialog(`Remove ${repo}?`, ["Remove", "danger"], async () => { state.tab = "logs"; await act(ns, { action: "destroy", repo, confirm: repo }); },
    el("p", { textContent: `Removes everything this repository deployed in ${ns}, plus infra that no other repository here needs. Volumes stay.` }));
}
function cancelDialog(ns, job) {
  const removal = job.kind === "destroy";
  dialog(`Stop ${removal ? "removing" : "deploying"} ${job.repo}?`, ["Stop", "danger", "Keep going"], () => act(ns, { action: "cancel", job: job.id, uid: job.uid }),
    el("p", { textContent: removal ? "What it already removed stays removed." : "What it already applied stays." }));
}
function deleteDialog(ns) {
  const typed = el("input", { autocomplete: "off", required: true });
  dialog(`Delete environment ${ns}?`, ["Delete", "danger"], async () => { await act(ns, { action: "delete", confirm: typed.value }); location.hash = "#/"; },
    el("p", { textContent: "Removes every repo and volume in it. This can't be undone." }), el("label", {}, `Type ${ns} to confirm`, typed));
}
const again = names => names.length ? el("p", { textContent: `Deploy again afterwards: ${names.join(", ")}.` }) : "";
// From an answer about other environments than the one on the page: its repositories are read first.
const cleanUpOf = guarded(async ns => cleanDialog(ns, await api(nsPath(ns))));
function cleanDialog(ns, view = state.view) {
  const typed = el("input", { autocomplete: "off", required: true });
  dialog(`Clean up ${ns}?`, ["Clean up", "danger"], () => act(ns, { action: "clean", confirm: typed.value }),
    el("p", { textContent: `Everything in ${ns} stops, and all keys of before end. Volumes stay.` }),
    el("p", { textContent: "Its Services, network policies, ConfigMaps and Secrets stay too. Who doesn't trust those makes a new environment." }),
    again(known(Object.keys(view.repos))), el("label", {}, `Type ${ns} to confirm`, typed));
}
// It names what is there now, so it reads that first; what can't be read it says.
const giveDialog = guarded(async ns => {
  const teams = await api("teams");
  let view, unread;
  try { view = await api(nsPath(ns)); } catch (e) { unread = e.message; }
  const info = state.envs.find(e => e.name === ns);
  // Who has it in that team isn't offered: that is "Clean up".
  const members = t => t.members.filter(m => !m.blocked && !(t.name === info?.team && m.key === info.person));
  const open = teams.filter(t => members(t).length);
  const team = el("select", { required: true }, open.map(t => el("option", { value: t.name, textContent: t.name })));
  const person = el("select", { required: true }), typed = el("input", { autocomplete: "off", required: true });
  let listed = [];
  const fill = () => {
    listed = members(open.find(t => t.name === team.value) || open[0]);
    person.replaceChildren(...listed.map(m => el("option", { value: m.key, textContent: m.name })));
  };
  if (open.length) { team.value = open[0].name; fill(); team.onchange = fill; }
  const workloads = view?.workloads || [], named = list => list.map(w => w.name).join(", ");
  const volumes = workloads.filter(w => w.kind === "PersistentVolumeClaim"), running = workloads.filter(w => w.kind !== "PersistentVolumeClaim" && !w.infra);
  // A clean-up empties the record of repositories and notes them.
  const repos = [...new Set([...info?.cleaned || [], ...Object.keys(view?.repos || {})])], others = repos.length - known(repos).length;
  const line = text => el("p", { textContent: text });
  dialog(`Give ${ns} to somebody`, open.length > 0 && ["Give", "danger"], () => {
    const { key, name } = listed.find(m => m.key === person.value);
    return act(ns, { action: "give", person: key, login: name, team: team.value, confirm: typed.value });
  },
    line(`Everything in ${ns} stops, and all keys of before end. It is shared with nobody any more.`),
    unread ? el("p", { className: "why", textContent: `What is there now can't be read, so its workloads, infra, volumes and repositories to deploy again may not be named here: ${unread}` }) : [
      line(running.length ? `Stops: ${named(running)}.` : "Besides infra, no Deployment, StatefulSet or Job is there now."),
      line("Anything else that runs there, such as a CronJob, a DaemonSet or a pod of its own, isn't named here and is deleted too."),
      view.infra.components.length ? line(`Infra, installed again with a deploy: ${view.infra.components.join(", ")}.`) : ""],
    again(known(repos)), others ? line(`And ${others} to deploy again that ${others > 1 ? "aren't" : "isn't"} in the catalog.`) : "",
    line(`Volumes stay with what is in them, and the new owner can read that${volumes.length ? `: ${named(volumes)}` : ""}.`),
    line("Services, network policies, ConfigMaps and Secrets stay too."),
    open.length ? [el("label", {}, "Team", team), el("label", {}, "Person", person), el("label", {}, `Type ${ns} to confirm`, typed)] : line("No team has anybody who can get it."));
});
function openDialog(ns) {
  const info = state.envs.find(e => e.name === ns), progress = el("p", { className: "soft", role: "status" });
  dialog(`Open ${ns}?`, ["Open", "primary"], async () => {
    progress.textContent = "Making it. Waiting for its variables can take a few minutes.";
    await act(ns, { action: "open" });
  }, el("p", { textContent: "It opens with nothing running in it." }),
    info.takesOver ? el("p", { textContent: `Its owner is out of the team: it becomes ${info.takesOver}'s, and is shared with nobody.` }) : "",
    again(known(info.cleaned)), progress);
}
// What a change that took rights away did and didn't reach, after its first line: texts, and environments as { ns }.
function told(first, answer, you) {
  const names = (list, more) => (list || []).join(", ") + (more ? `${list?.length ? " and " : ""}${more} more` : "");
  const lines = [first, ...(answer.left || []).map(line => you ? yours(line) : line), ...answer.teams || []];
  if (answer.closed || answer.moreClosed) lines.push("Being cleaned up by themselves: " + names(answer.closed, answer.moreClosed) + ".");
  if (answer.notClosed || answer.moreNotClosed) lines.push(`Not cleaned up: these of ${you ? "your" : "their"} own run on, as the server can't tell their owner or team for sure:`, ...(answer.notClosed || []).map(ns => ({ ns })));
  if (answer.moreNotClosed) lines.push(`And ${answer.moreNotClosed} more that run on.`);
  if (answer.could || answer.moreCould) lines.push(`${you ? "You" : "They"} could change these, and may have left something that goes on:`, ...(answer.could || []).map(ns => ({ ns })));
  if (answer.moreCould) lines.push(`And ${answer.moreCould} more.`);
  return lines;
}
function toldBox(lines) { // lines.well: nothing in it went wrong or is left to do
  const row = ns => el("div", { className: "item" }, el("b", { textContent: ns }),
    may(ns, "own") && el("div", { className: "buttons" }, button("Clean up", "", () => cleanUpOf(ns), { "aria-label": "Clean up " + ns })));
  return el("div", { className: lines.well ? "why ok" : "why", role: "status" }, lines.map(line => line.ns ? row(line.ns) : el("p", { textContent: line })));
}
// About oneself. "They" and "you" take the same verbs, so swapping the words is enough, also in what the server says.
const yours = text => text.replace(/(?<![\w-])(they|their|theirs|them)(?![\w-])/gi, word => {
  const you = { they: "you", their: "your", theirs: "yours", them: "you" }[word.toLowerCase()];
  return word[0] === "T" ? "Y" + you.slice(1) : you;
});
// Isolated by characters, where no element fits, so a name mustn't bring its own. With the number, as a name can look
// like that of somebody else.
const named = (name, number) => `\u2068${name.replace(/[\u2066-\u2069]/g, "")}\u2069` + (number === undefined ? "" : `, number ${number}`);
const amid = (name, number) => named(name, number) + (number === undefined ? "" : ","); // where the sentence goes on
// What is cleaned up by itself once they are blocked, out of a team or no global admin, as far as the lists of this page
// know. reached says whether the change ends their place there.
function closing(key, reached = () => true, you) {
  const names = state.envs.filter(e => e.person === key && !e.closed && reached(e)).map(e => e.name);
  return el("p", { textContent: names.length ? `Cleaned up at once, with everything that runs there: ${names.join(", ")}. Volumes stay. What the server can't tell for sure it leaves running, and the answer names it.` : `This page knows of no environment of ${you ? "yours" : "theirs"} that would be cleaned up.` });
}
// Who may change it besides its owner and the team admins. What taking that back doesn't reach stays in the dialog.
async function shareDialog(ns, left) {
  // Before anything is read again: a read that fails must not take it along.
  const said = left && toldBox(left);
  if (said) $("dialog").firstChild.append(said);
  let envs, teams;
  try { envs = await api("environments"); teams = await api("teams"); } catch (e) { return fail(e); }
  const info = envs.find(e => e.name === ns);
  if (!info) return $("dialog").close();
  if (!info.team) return dialog(`Share ${ns}`, false, null, el("p", { textContent: `${ns} belongs to nobody, so it can't be shared.` }));
  const shared = info.shared || [];
  const others = (teams.find(t => t.name === info.team)?.members || []).filter(m => !m.blocked && m.key !== info.person && !shared.some(s => s.key === m.key));
  const choice = el("select", { "aria-label": "Share with" }, others.map(m => el("option", { value: m.key, textContent: m.name })));
  const back = s => button("Take back", "", () => dialog(`Take back ${s.name || s.key}?`, ["Take back", "danger"], async () => {
    const answer = await act(ns, { action: "unshare", person: s.key, login: s.name });
    return () => shareDialog(ns, told(`${s.name || s.key} can't change ${ns} by this share any more.`, answer));
  }, el("p", { textContent: `They can't change ${ns} by this share any more. No environment is cleaned up: what they started there goes on.` })),
  { "aria-label": "Take back " + (s.name || s.key) });
  dialog(`Share ${ns}`, others.length > 0 && ["Share", "primary"], async () => {
    const m = others.find(o => o.key === choice.value);
    await act(ns, { action: "share", person: m.key, login: m.name });
  }, el("p", { className: "soft", textContent: "Who it is shared with can change it as you can, but not delete, share or keep it." }),
    said,
    shared.length ? el("div", { className: "list" }, shared.map(s => el("div", { className: "item" }, el("b", { dir: "auto", textContent: s.name || s.key }), el("div", { className: "buttons" }, back(s))))) : el("p", { textContent: "It is shared with nobody." }),
    others.length ? el("label", {}, "Share with", choice) : el("p", { textContent: "There is nobody else in the team to share it with." }));
}
const rule = { required: true, pattern: "[a-z0-9]([a-z0-9\\-]{0,38}[a-z0-9])?", title: "Lowercase letters, digits and hyphens", autocomplete: "off" };
// On the server an environment belongs to who signed in and to one of their teams; on a laptop its owner is typed.
async function newDialog() {
  // Asked again: the teams of who is here can have changed since the page was opened.
  if (state.cluster) try { state.me = await api("me"); } catch (e) { return fail(e); }
  const teams = state.cluster && state.me.teams || [];
  if (state.cluster && !teams.length) return dialog("New environment", false, null,
    el("p", { className: "why", textContent: "You are in no team, and an environment belongs to one. A global admin makes teams and puts you in one." }),
    el("p", { className: "soft", textContent: "No credentials are made here: use it through this page." }));
  const team = state.cluster && el("select", { required: true }, teams.map(t => el("option", { value: t, textContent: t })));
  const progress = el("p", { className: "soft", role: "status" });
  const shown = { name: "", ...(!state.cluster && { owner: localStorage.getItem("owner") || "" }) };
  const form = valueForm({ fields: [{ name: "name", label: "Name" }, ...(state.cluster ? [] : [{ name: "owner", label: "Owner" }])], shown, buttons: [closeButton()],
    read: async () => shown, // a taken name is a 409 too, and there is nothing present to show beside it
    below: [team && el("label", {}, "Team", team), el("p", { className: "soft", textContent: "Lowercase letters, digits and hyphens." }),
      state.cluster && el("p", { className: "soft", textContent: "No credentials are made here: use it through this page." }), progress].filter(Boolean),
    save: async ({ name, owner }) => {
      progress.textContent = "Making it. Waiting for its variables can take a few minutes.";
      try {
        await act(name, state.cluster ? { action: "create", team: team.value } : { action: "create", owner });
      } catch (e) {
        progress.textContent = "";
        if (e.status === 401) return $("dialog").close(); // the page asks to sign in by now
        refresh().catch(fail); // it can be there all the same, such as when its variables didn't come
        if ($("dialog").open && form.node.isConnected) throw e;
        return fail(e); // closed meanwhile
      }
      if (!state.cluster) localStorage.setItem("owner", owner); // the server's page knows who you are
      go(name);
      $("dialog").close();
      await refresh().catch(fail);
    },
  });
  for (const input of form.inputs) Object.assign(input, rule);
  form.submit.textContent = "Create";
  formDialog("New environment", form);
}
/* Panels slide over the environment, which stays exactly where it is. */
let opener = null;
function openPanel(name) {
  if ($("drawer").dataset.panel === name) return closePanel();
  if (!$("drawer").dataset.panel) opener = document.activeElement;
  $("drawer").dataset.panel = name;
  $("drawer").replaceChildren(...panels[name]());
  $("drawer").dataset.stamp = localStamp();
  $("drawer").setAttribute("aria-label", $("drawer").querySelector("h1").textContent);
  $("drawer").scrollTop = 0;
  showPanel(name);
  ($("drawer").querySelector("input") || $("drawer")).focus({ preventScroll: true });
}
const localStamp = () => JSON.stringify([route().ns, state.view?.local]);
function redrawLocal() {
  $("drawer").dataset.stamp = localStamp();
  $("drawer").replaceChildren(...panels.local());
  $("drawer").focus({ preventScroll: true });
}
function closePanel() {
  if (!$("drawer").dataset.panel) return;
  delete $("drawer").dataset.panel;
  showPanel("");
  opener?.focus?.({ preventScroll: true });
}
function showPanel(name) {
  document.body.classList.toggle("panel", !!name);
  $("drawer").inert = !name;
  $("app").inert = !!name;
  for (const b of document.querySelectorAll("[data-panel]")) if (b.tagName === "BUTTON") b.setAttribute("aria-expanded", String(b.dataset.panel === name));
}
const panelHead = title => el("div", { className: "top" }, el("h1", { textContent: title }), button("", "close", closePanel, { className: "round", "aria-label": "Close" }));
const panels = {
  catalog() {
    const list = el("div", { className: "list" }), count = el("p", { className: "soft" }), organisations = el("div", { className: "orgs" });
    let query = "";
    const draw = q => {
      query = q;
      if (state.cluster) {
        const some = (state.organisations || []).map(o => el("p", { className: "soft", textContent: organisationSays(o) }));
        organisations.hidden = !some.length; // nothing where there is no organisation to say of
        organisations.replaceChildren(...some);
      }
      const hits = state.items.filter(i => (i.name + " " + i.description + " " + i.needs.join(" ")).toLowerCase().includes(q));
      count.textContent = `${hits.length} of ${state.items.length} repositories` + (state.cluster ? "" : `, ${hits.filter(i => !i.blocker).length} ready to deploy`);
      list.replaceChildren(...hits.map(i => {
        // On the server: the environment that is looked at when it takes it, else the first that does. On a laptop with
        // environments and none that takes a deploy, there is nowhere to deploy to.
        const to = state.cluster && [route().ns || last(), ...state.envs.map(e => e.name)].find(ns => works(ns) && takes(ns, i));
        const nowhere = state.cluster ? !to : state.envs.length && !state.envs.some(e => works(e.name));
        const row = repoRow(i, {}, i.blocker || state.noDeploys || nowhere ? "" : button("Deploy", "", () => deploySheet(to || route().ns || last(), i.name), { "aria-label": "Deploy " + i.name }));
        row.children[0].append(...[state.me?.admin && i.teams && "Teams: " + i.teams.join(", "), i.needs.length && "Infra: " + i.needs.join(", "), state.cluster && i.repository, i.branch && "Branch: " + i.branch].filter(Boolean).map(t => el("span", { textContent: t })));
        return row;
      }));
    };
    draw("");
    readAgain(() => draw(query));
    const away = state.cluster && el("p", { className: "soft", textContent: `An admin lists these in the ConfigMap ploceus-catalog, or names an organisation in the values of the chart, whose public repositories every team can deploy unless its admin chose others.${state.noDeploys ? " " + deployAway(route().ns || "<namespace>") : ""}` });
    return [panelHead("Catalog"), away, state.cluster && organisations, searchBox("Search repos", draw), count, list].filter(Boolean);
  },
  local() {
    const ns = route().ns, view = state.view, title = panelHead("Work on your own machine");
    const block = (t, note, c) => [el("h2", { textContent: t }), el("p", { className: "soft", textContent: note }), el("pre", { textContent: c })];
    if (state.cluster) {
      const at = ns || "<namespace>", env = state.envs.find(e => e.name === ns);
      // One that is made here has a person and a team; one of the command line has neither, and credentials of its own.
      const person = !env || !!env.team; // not env.person: only who owns it gets that
      // The commands of a repository never get the key of a global admin, so there is no deploy from their machine.
      const refused = person && isAdmin();
      const deploys = (t, note, c) => refused
        ? [el("h2", { textContent: t }), el("p", { className: "soft", textContent: `As a global admin you can't do this from your machine, where the commands of the repository would get your key. Use "Deploy repo" on this page.` })]
        : block(t, note, c);
      return [title, el("p", { className: "soft", textContent: "This page comes from the server in the cluster. What follows runs on your own machine." }),
        ...(person
          ? block("Sign in first", "The commands below use the key of your sign-in, which may change what you may change on this page. Once in 12 hours.", "ploceus login")
          : block("Credentials for this environment", "It was made from the command line, and deploy, connect and run use its credentials. This command writes them, for cluster admins: if it has times of its own, add them with --sleep-after and --delete-after, or it follows the policy again. <who> is the name on the label of the environment, not a login.", `ploceus env create ${at} --owner <who>`)),
        ...deploys("Deploy a repository", (state.noDeploys ? "Deploys can't be started from this page." : "This page deploys a branch or commit of the catalog. Your machine also deploys what isn't pushed.") + (person ? " The commands of the repository get your key, for an hour." : ""), `ploceus deploy <folder> -n ${at}`),
        ...block("Services on localhost", "Every service gets its own port on your machine.", `ploceus connect -n ${at}`),
        ...block("Run a service here", "It gets the variables it has in the environment.", `ploceus run <workload> -n ${at} -- <command>`),
        ...deploys("Send your last commit", "Add --watch to send every new commit. Run it in the folder of the repo.", `ploceus push -n ${at}`)].flat();
    }
    if (!ns || !view) return [title, el("p", { className: "soft", textContent: "Create an environment first." })];
    const { on, here, ports } = view.local;
    const toggle = action => guarded(async () => { await act(ns, { action }); await refresh(); });
    const service = view.workloads.find(w => w.repo && w.kind === "Deployment")?.name || "<workload>";
    return [title,
      el("div", { className: "switch" }, el("div", {}, el("b", { textContent: on ? `${ns} is on localhost` : `Put ${ns} on localhost` }),
        el("span", { className: "soft", textContent: on ? here ? "Until you disconnect or stop the UI. Services that restart come back by themselves." : "Connected from a terminal." : "Every service gets its own port on this machine. Sleeping services wake first." })),
        on ? here && button("Disconnect", "", toggle("disconnect")) : shut(ns) && view.workloads.some(w => w.asleep && !w.queued) ? "" : button("Connect", "", toggle("connect"), { className: "primary" })), // connecting wakes first
      on && el("dl", { className: "ports" }, Object.entries(ports).sort().map(([key, port]) => el("div", {}, el("dt", { textContent: key }),
        el("dd", {}, el("code", { textContent: `localhost:${port}` }), button("Copy", "", async e => { const b = e.currentTarget; await navigator.clipboard.writeText(`localhost:${port}`); b.textContent = "Copied"; setTimeout(() => { b.textContent = "Copy"; }, 1500); }, { "aria-label": `Copy the address of ${key}` }))))),
      ...block("Run a service here", "It gets the variables it has in the environment, with localhost addresses. For an IDE, use --env-file <file> instead of a command.", `ploceus run ${service} -n ${ns} -- <command>`),
      ...block("Run it in place of the one in the cluster", "Its traffic comes to your machine and it stops in the cluster until your command ends, so messages are handled once.", `ploceus run ${service} --replace -n ${ns} -- <command>`),
      ...block("Debug it from your IDE", `In place of the one in the cluster too, but your IDE starts the program. Disconnect ${ns} first, and start it with the variables of that file when the command says so. To end, press Ctrl-C and stop the program yourself: Ploceus can't, and a program that still runs can reach the environment when you connect again.`, `ploceus run ${service} --replace -n ${ns} --env-file .env`),
      ...block("Send your last commit", "Add --watch to send every new commit. Run it in the folder of the repo.", `ploceus push -n ${ns}`)].filter(Boolean);
  },
  help() {
    const ns = route().ns || last() || "<namespace>", block = (t, c) => [el("h2", { textContent: t }), el("pre", { textContent: c })];
    return [panelHead("Help"), el("p", { className: "soft", textContent: "Everything in this UI is also a command." }),
      ...block("Deploy a repository", `ploceus deploy <folder> -n ${ns}`), ...block("Status", `ploceus status -n ${ns}`),
      ...block("Use it from an AI agent (MCP over stdio)", "ploceus mcp")];
  },
};
// Who waits, for a global admin of the server or an admin of a team, with who else is known and the teams: the latter of
// their teams only. Who is told that they are neither any more isn't asked about it again.
const isAdmin = () => !!state.me?.admin && !state.notAdmin;
const leadsATeam = () => !state.notLead && state.me?.adminOf?.length > 0;
// Whose the pages of the server itself are: a global admin all of them, an admin of a team those about their teams.
const adminHere = () => state.cluster && (isAdmin() || leadsATeam());
// A round of questions about people can take longer than a poll: its answer counts, unless that of a newer one did already.
let peopleTurn = 0, peopleTaken = 0;
// Whether this round's answer counts: not after signing out, nor after the answer to a newer one.
const takePeople = mine => {
  if (state.signedOut || mine < peopleTaken) return false;
  peopleTaken = mine;
  return true;
};
async function requests() {
  if (!state.cluster || state.signedOut) return;
  const admin = isAdmin();
  if (!admin && !leadsATeam()) return noRequests();
  const mine = ++peopleTurn;
  let list, others, teams;
  try {
    list = await api("people");
    others = await api("people/decided");
    teams = await api("teams");
  } catch (e) {
    if (!takePeople(mine)) return;
    if (e.status !== 403) {
      cantRead(e.message);
      throw e;
    }
    if (!admin) state.notLead = true;
    state.notAdmin = true; // they were one when they signed in
    return requests();
  }
  if (!takePeople(mine)) return;
  state.unheard = ""; // what stands here came from the server again
  state.listened = new Date().toISOString(); // the age of what the pages of People and Teams leave standing
  // Who is a global admin no more but still an admin of a team is refused nothing: only their own row tells.
  if (admin && others.some(p => p.you && !p.admin)) {
    state.me = await api("me");
    state.notAdmin = true;
    return requests();
  }
  if (!admin) {
    // Whom they lead can change while the page is open: their own row and the teams tell, without asking more.
    const you = others.find(p => p.you);
    if (you) state.me.adminOf = teams.filter(t => t.members.some(m => m.key === you.key && m.role === "admin")).map(t => t.name);
    if (!leadsATeam()) return noRequests();
    teams = teams.filter(t => state.me.adminOf.includes(t.name)); // also a member of others, which aren't theirs to change
  }
  drawWho(); // "Admin" stands in the menu only while the right does
  // The log that stands there is that of everything: who leads a team now reads that of their teams, so the page goes.
  if (!admin && state.ledAll && route().page === "admin" && route().ns === "log") redrawAdmin();
  state.ledAll = admin;
  // The numbers are drawn in place and stay out of the stamps: a redraw would empty a name that is being typed.
  const still = teams.map(({ environments, limits, standard, ...team }) => team);
  state.teams = teams;
  for (const t of teams) if (state.counts?.has(t.name)) { drawCount(state.counts.get(t.name), t); drawPeriods(state.periods.get(t.name), t); }
  drawEnvironments();
  const stamp = JSON.stringify([list, others, still, state.said, admin, state.me.adminOf]);
  // The teams only for what they show: somebody new who waits mustn't empty a name that is being typed.
  const shown = JSON.stringify([others, still, state.said]);
  if (stamp !== state.requestsStamp) {
    Object.assign(state, { requests: list, others, requestsStamp: stamp });
    if (route().page === "admin" && route().ns === "people") redrawAdmin(); // the page of People goes with the list
  }
  // The page of teams goes with them; one that still reads them goes with the first answer, also one as an earlier one.
  if (route().page === "admin" && route().ns === "teams" && shown !== state.teamsStamp) redrawAdmin();
  state.teamsStamp = shown;
  drawBell();
}
// The bell and the pages of People and Teams say that the list can't be read, rather than that nobody waits.
function cantRead(why) {
  const news = state.unheard !== why;
  state.unheard = why;
  state.requestsStamp = state.teamsStamp = ""; // the first good answer draws, also one that is as the last one
  drawBell();
  // Only the page that stands there, and only for another reason: a reader reads it out.
  if (news && route().page === "admin" && ["people", "teams"].includes(route().ns) && adminShown && $("app").children[0] === adminShown.node) redrawAdmin();
  else if (state.listAge) state.listAge.textContent = listAge();
}
// How many environments a team has, and of how many it may. A lower limit than it has takes none away.
function drawCount(at, { environments: has, limits = {} }) {
  const max = limits.environments, above = has > max;
  const have = has === undefined ? "Its environments can't be counted now" : max === undefined ? `${has} ${has === 1 ? "environment" : "environments"}` : `${has} of ${max} environments`;
  const limit = limits.why ? `. It gets nothing new: ${limits.why}.` : limits.unreadable ? ". Its limits can't be read: it gets nothing new until a global admin sets them anew."
    : max === undefined ? limits.sleepAfter || limits.memoryGi ? ", no limit on their number." : ", no limit." : has === undefined ? `, its limit is ${max}.` : above ? ": above its limit." : ".";
  at.textContent = have + limit;
  at.className = above || limits.unreadable ? "why" : "soft";
}
// The most memory and time that a team is allowed, and which of its environments have more.
function drawPeriods(at, { name, limits = {} }) {
  const { memoryGi, sleepAfter, deleteAfter, fromValues = [] } = limits;
  const allowed = [memoryGi && `${memoryGi}Gi of memory for each environment`, sleepAfter && `sleep after ${spell(sleepAfter)}`, deleteAfter && `delete after ${spell(deleteAfter)}`].filter(Boolean);
  const most = allowed.length && `At most: ${allowed.join(", ")}.`;
  // Said once for the team, not at each number.
  const inherited = [fromValues.includes("environments") && "the number of environments", fromValues.includes("memoryGi") && "memory", fromValues.includes("sleepAfter") && "the times"].filter(Boolean);
  at.replaceChildren(...[most && el("p", { className: "soft", textContent: most }),
    inherited.length > 0 && el("p", { className: "soft", textContent: `From the values of the chart: ${inherited.join(", ")}.` }),
    ...state.envs.filter(e => e.team === name && e.aboveLimit).map(e => el("p", { className: "why", textContent: `${e.name} is above the limit: ${e.aboveLimit}.` }))].filter(Boolean));
}
// Nobody owns one without a person or a team, or a clean one whose owner left. Only who may delete it gets the person.
const unowned = e => !e.team || may(e.name, "own") && !e.person || e.cleanup === "clean" && !!e.ownerLeft;
// When it goes if nobody uses it, or why it doesn't.
function fate(e) {
  if (e.goes) return `deleted ${ending({ deleteAt: e.goes })} if nobody uses it`;
  if (e.persistent) return "kept, so never deleted";
  if (e.cantExpire) return `can't expire: ${e.cantExpire}`;
  if (e.sleepAfter === "never" || e.deleteAfter === "never") return "never deleted by itself";
  return e.cleanup && e.cleanup !== "clean" ? "being cleaned up" : "when it is deleted can't be told";
}
function environmentRow(e, most) {
  const facts = [e.owner ? "owner " + named(e.owner) : "no owner",
    most && (e.memoryGi === undefined ? "memory not known" : `memory ${e.memoryGi}Gi of ${most}Gi`),
    e.created && "made " + ago(e.created), e.lastUse ? "used " + ago(e.lastUse) : "last use not known", fate(e)];
  return el("div", { className: "item" }, el("div", {}, el("b", { textContent: e.name }), el("span", { textContent: facts.filter(Boolean).join(", ") })),
    el("div", { className: "buttons" }, e.takesOver && opens(e.name) ? button("Take over", "", () => openDialog(e.name), { "aria-label": "Take over " + e.name }) : "",
      givable(e.name) ? button("Give to somebody", "", () => giveDialog(e.name), { "aria-label": `Give ${e.name} to somebody` }) : ""));
}
// The environments of one team, or under "" of none, which have a heading only when there are any.
function environmentList(team) {
  const soonest = e => Date.parse(e.goes) || Infinity;
  const list = state.envs.filter(e => (e.team || "") === team)
    .sort((a, b) => unowned(b) - unowned(a) || (soonest(a) > soonest(b)) - (soonest(a) < soonest(b)) || a.name.localeCompare(b.name));
  if (!list.length) return [];
  const most = state.teams?.find(t => t.name === team)?.limits?.memoryGi;
  const known = list.filter(e => e.memoryGi !== undefined), unknown = list.length - known.length;
  const sum = Math.round(known.reduce((all, e) => all + e.memoryGi, 0) * 10) / 10;
  return [team ? "" : el("h2", { textContent: "Belongs to nobody" }),
    most ? el("p", { className: "soft", textContent: `Memory of all together: ${known.length ? sum + "Gi" : "not known"}, a sum that has no limit.${known.length && unknown ? ` Of ${environments(unknown)} it isn't known.` : ""}` }) : "",
    el("div", { className: "list" }, list.map(e => environmentRow(e, most)))].filter(Boolean);
}
// In place, as the numbers: a name that is being typed stays. Only what reads otherwise is drawn anew.
function drawEnvironments() {
  state.rows?.forEach((at, team) => {
    const parts = environmentList(team), reads = node => [node.textContent, node["aria-label"], ...Array.from(node.children || [], reads)];
    const stamp = JSON.stringify(parts.map(reads));
    if (at.drawn === stamp) return;
    at.drawn = stamp;
    const focus = at.contains?.(document.activeElement) && document.activeElement.getAttribute("aria-label");
    at.replaceChildren(...parts);
    if (focus) ([...at.querySelectorAll("button")].find(b => b.getAttribute("aria-label") === focus) || $("adminmain"))?.focus();
  });
}
function noRequests() {
  drawWho();
  drawBell();
  if (route().page === "admin") adminPage(); // the pages of Admin go with the right that opened them
}
// Reads the log into found, by what the filters say now. Only the answer to the last question is shown.
function auditReader(found, fields) {
  let asked = 0;
  return async () => {
    const mine = ++asked;
    const query = fields.filter(f => f.value?.trim()).map(f => f.name + "=" + encodeURIComponent(f.value.trim())).join("&");
    const show = (...all) => { if (mine === asked) found.replaceChildren(...all.filter(Boolean)); };
    show(el("p", { className: "soft", textContent: "Reading the log..." }));
    try {
      const { entries, more, unreadable } = await api("audit?" + query);
      show(more && el("p", { className: "why", textContent: `Only the newest ${entries.length} are shown: choose a person or an environment.` }),
        unreadable > 0 && el("p", { className: "why", textContent: unreadable === 1 ? "1 entry can't be read." : `${unreadable} entries can't be read.` }),
        entries.length ? el("div", { className: "list" }, entries.map(auditRow)) : el("p", { textContent: "Nothing in the log fits." }));
    } catch (e) { show(el("p", { className: "why", role: "alert", textContent: `The log can't be shown: ${e.message}` })); }
  };
}
// Everything in an entry is text of the cluster, and each part is kept from turning the others around.
function auditRow(e) {
  const part = (text, label = "") => text && label + named(text);
  const about = [Date.parse(e.at) ? moment(e.at) : part(e.at), part(e.action), part(e.env, "environment "), part(e.team, "team "), part(e.what), part(e.detail), part(e.outcome)];
  return el("div", { className: "item" }, el("div", {}, el("b", { dir: "auto", textContent: e.who || "-" }), e.who && !e.checked && " (not checked)",
    el("span", { textContent: about.filter(Boolean).join(", ") })));
}
const moment = stamp => new Date(stamp).toLocaleString("en-GB", { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
const personRow = (p, about, ...buttons) => el("div", { className: "item", "data-person": p.key }, el("div", {},
  el("b", { dir: "auto" }, p.profile ? el("a", { href: p.profile, target: "_blank", rel: "noopener", textContent: p.name }) : p.name),
  el("span", { textContent: about })), el("div", { className: "buttons" }, buttons));
// Who isn't there for this admin any more stands on a list that is out of date.
const lookAgain = e => e.status === 404 ? Object.assign(new Error(e.message + "; look at the list again"), { status: 404 }) : e;
async function decide(p, body) {
  state.said = null;
  let answer;
  try { answer = await api("people/" + encodeURIComponent(p.key), body); } catch (e) {
    await requests().catch(() => {}); // the list is out of date; why it was refused is what gets said
    throw lookAgain(e);
  }
  const own = body.action === "dismiss" && p.you;
  // What a block or a removal doesn't reach stays in the panel until the next decision.
  if (answer.left) state.said = told(own ? "You are no global admin any more." : `${amid(p.name, p.number)} ${body.action === "dismiss" ? "is no global admin any more" : "is blocked"}.`, answer, own);
  if (!own) return requests();
  state.notAdmin = true;
  return ownChange("You are no global admin any more");
}
// After a change of one's own rights. What it took is noted by the caller first, so that the buttons go also when "me"
// can't be read. The answer stands in a dialog, as the panel may be gone with the right.
async function ownChange(title) {
  const said = state.said;
  state.said = null;
  const [me, envs] = await Promise.allSettled([api("me"), api("environments")]);
  if (me.status === "fulfilled") state.me = me.value;
  if (envs.status === "fulfilled") state.envs = envs.value;
  const failed = [me, envs].find(read => read.status === "rejected");
  if (failed) fail(failed.reason);
  await requests().catch(fail);
  return said && (() => dialog(title, false, null, toldBox(said)));
}
async function changeTeam(team, body, done) {
  state.said = null;
  const you = state.others?.find(p => p.you), own = ["member", "drop"].includes(body.action) && !!you && you.key === body.person;
  let answer;
  try { answer = await api("teams/" + encodeURIComponent(team), body); } catch (e) {
    await requests().catch(() => {});
    throw lookAgain(e);
  }
  done?.();
  // Only who lost a right has an answer to read.
  if (answer.left) {
    const who = own ? "You are" : `${amid(body.login, state.others?.find(p => p.key === body.person)?.number)} is`;
    state.said = told(`${who} ${body.action === "drop" ? `out of team ${team}.` : `a member of team ${team} now.`}`, answer, own);
  }
  if (!own) return requests();
  if (state.me.adminOf) state.me.adminOf = state.me.adminOf.filter(name => name !== team);
  return ownChange("Your place in a team changed");
}
function dropDialog(team, m) {
  const person = state.others?.find(p => p.key === m.key), you = person?.you, say = text => you ? yours(text) : text;
  dialog(`Remove ${amid(m.name, person?.number)} from ${team}?`, ["Remove", "danger"], () => changeTeam(team, { action: "drop", person: m.key, login: m.name }),
    el("p", { textContent: say("They lose their place in the team, and with it what they may do there.") }),
    // A global admin keeps their rights without a role, so nothing of theirs is cleaned up.
    person?.admin ? el("p", { textContent: say("They are a global admin, so nothing of theirs is cleaned up.") }) : closing(m.key, e => e.team === team, you));
}
function removalDialog(team) {
  dialog(`Remove team ${team}?`, ["Remove", "danger"], () => changeTeam(team, { action: "remove" }),
    el("p", { textContent: "Who is in it loses their place. A team that has environments stays." }));
}
// What each decision does, said before it is made.
function question(label, p) {
  if (label === "Make global admin") return "They may then do everything: every environment, every team and all people, also appoint and remove global admins. It counts at their next request.";
  if (label === "Take away global admin") return "They lose what only the right gives: the environments, teams and people that no role of theirs in a team covers. Their roles in teams stay, with what those allow, and so do their sessions. Keys that an admin gave out as files keep working, and what they started in environments of others goes on.";
  if (label === "Refuse") return "They get no session. They can ask again after 14 days.";
  if (label === "Unblock") return "They are approved again, after they sign in anew. It doesn't make them a global admin again. Their roles in teams count again, and with them what they may do.";
  return "Their sessions end and signing in gives them none." + (p.admin ? " They stop being a global admin, and unblocking doesn't give that back." : "") +
    " Keys that an admin gave out as files keep working, and what they started in environments of others goes on.";
}
function decisionDialog(label, p) {
  const typed = el("input", { autocomplete: "off", required: true });
  const send = {
    Refuse: () => ({ action: "refuse", login: p.name }),
    Unblock: () => ({ action: "unblock", login: p.name }),
    Block: () => ({ action: "block", login: p.name, confirm: typed.value }),
    "Make global admin": () => ({ action: "appoint", login: p.name, confirm: typed.value }),
    "Take away global admin": () => ({ action: "dismiss", login: p.name, confirm: typed.value }),
  }[label];
  // Their own in a team that they are in stay.
  const outside = e => state.teams.some(t => t.name === e.team && !t.members.some(m => m.key === p.key));
  const you = label === "Take away global admin" && p.you, who = named(p.name, p.number);
  const closes = { Block: () => closing(p.key), "Take away global admin": () => closing(p.key, outside, you) }[label];
  const confirms = !["Refuse", "Unblock"].includes(label);
  const title = { "Make global admin": `Make ${amid(p.name, p.number)} a global admin?`, "Take away global admin": `Take global admin away from ${who}?` }[label] || `${label} ${who}?`;
  dialog(title, [label, "danger"], () => decide(p, send()),
    el("p", { textContent: you ? yours(question(label, p)) : question(label, p) }),
    // An element isolates the name here: it is typed over, and characters would be copied with it.
    ...(confirms ? [closes?.(), el("label", {}, el("span", {}, "Type ", el("bdi", { textContent: p.name }), " to confirm"), typed)].filter(Boolean) : []));
}
const decisionButton = (label, p) => button(label, "", () => decisionDialog(label, p), { "aria-label": `${label} ${p.name}` });
// Who never signed in, let in by name. The button works when the account stands there, or when its number was typed.
function addDialog() {
  const name = el("input", { autocomplete: "off", required: true }), number = el("input", { autocomplete: "off" });
  const team = el("select", {}, el("option", { value: "", textContent: "no team" }), (state.teams || []).map(t => el("option", { value: t.name, textContent: t.name })));
  const found = el("div", { role: "status" });
  const byHand = el("p", { className: "soft", hidden: true, textContent: "Nothing is looked up with a number that you give: check that it is the account you mean." });
  const submit = el("button", { type: "submit", className: "primary", textContent: "Let in", disabled: true });
  let account, asked = 0; // only the answer about the name that stands there now counts
  const ready = () => { submit.disabled = !name.value.trim() || !(number.value.trim() || account); byHand.hidden = !number.value.trim(); };
  const say = (...all) => found.replaceChildren(...all);
  const why = e => el("p", { className: "why", role: "alert", textContent: e.message });
  const forget = () => { asked++; account = undefined; say(); ready(); };
  name.oninput = forget;
  number.oninput = forget;
  const look = async () => {
    number.value = "";
    forget();
    const mine = asked;
    say(el("p", { className: "soft", textContent: "Looking it up..." }));
    let answer;
    try { answer = await api("people/account?name=" + encodeURIComponent(name.value.trim())); } catch (e) {
      if (mine === asked) say(why(e));
      return;
    }
    if (mine !== asked) return;
    account = answer;
    const made = Date.parse(account.made) ? "made on " + new Date(account.made).toLocaleDateString("en-GB", { day: "numeric", month: "short", year: "numeric" }) : "age unknown";
    say(personRow(account, [`Account number ${account.number}`, made, account.state && `on the list already: ${account.state}`].filter(Boolean).join(", ")));
    ready();
  };
  const send = async event => {
    event.preventDefault();
    if (submit.disabled) return;
    const who = number.value.trim() ? { number: number.value.trim(), login: name.value.trim() } : { number: account.number, login: account.name };
    const at = team.value;
    submit.disabled = true;
    state.said = null;
    try {
      const answer = await api("people", { action: "add", number: who.number, login: who.login, team: at });
      state.said = Object.assign([addedText(answer, amid(who.login, who.number), at)], { well: true });
    } catch (e) {
      say(why(e));
      return ready();
    }
    $("dialog").close();
    await requests().catch(fail);
  };
  $("dialog").replaceChildren(el("form", { onsubmit: send }, el("h2", { textContent: "Let somebody in" }),
    el("p", { textContent: "Type the name at GitHub and look it up. With another provider, or when GitHub doesn't answer, give the number (sub) of the account yourself: nothing is looked up then." }),
    el("label", {}, "Name", name), el("div", { className: "buttons" }, button("Look up", "", look)), found,
    el("label", {}, "Number (sub), instead of looking up", number), byHand, el("label", {}, "Team", team),
    el("div", { className: "foot" }, button("Cancel", "", () => $("dialog").close()), submit)));
  $("dialog").showModal();
}
// What is true after letting somebody in.
function addedText({ result, role }, who, team) {
  const first = { "let in": `${who} is let in, and can work at the first sign-in.`, renamed: `${who} was in already: the name is up to date now.` }[result] || `${who} was in already.`;
  return role ? `${first} In team ${team}: ${role}.` : first;
}
function emptyPage() {
  drawPage("", el("main", { className: "page" }, el("div", { className: "empty" }, el("h2", { textContent: "No environments yet" }),
    el("p", { textContent: "An environment is your own place to run repos together." }), button("New environment", "", newDialog, { className: "primary" }))));
}

/* Admin pages. The frame stands until the address or the right changes; a poll never draws over what somebody typed. */
// What the pages of People and Teams say of the list behind them: while it is on its way, what they are doing; when it
// can't be read, why, and how old what an earlier answer left standing is. The bell says the same in fewer words.
function listSays(reading, stands) {
  state.listAge = null;
  if (!state.unheard) return !stands && el("p", { className: "soft", textContent: reading });
  const why = el("span", { role: "alert", textContent: `The list can't be read: ${state.unheard}.` });
  if (!stands) return el("p", { className: "why" }, why, el("span", { textContent: " The page asks again by itself." }));
  state.listAge = el("span", { textContent: listAge() }); // apart from the reason, so that growing older isn't read out
  return el("p", { className: "why" }, why, state.listAge);
}
const listAge = () => ` What stands here is from ${ago(state.listened)}.`;
// Who waits, and everybody else who is known: for a global admin all of them, for an admin of a team only who asks for
// one of their teams. What a decision didn't reach stands here until the next one.
function peoplePage() {
  // Opened by address before the first answer about who waits: the answer draws it, also one that is as an earlier one.
  if (!state.requests) { state.requestsStamp = ""; return [listSays("Reading the list...", false)]; }
  const all = isAdmin(), mine = state.me?.adminOf || [];
  const rows = (state.requests || []).map(p => personRow(p, [`Account number ${p.number}`, p.team && `team ${p.team}`, `asked ${moment(p.since)}`].filter(Boolean).join(", "),
    button("Approve", "", guarded(async () => { await decide(p, { action: "approve", login: p.name, team: p.team }); }), { className: "primary", "aria-label": "Approve " + p.name }),
    decisionButton("Refuse", p), all && decisionButton("Block", p)));
  const others = (all && state.others || []).map(p => personRow(p, [p.admin ? "global admin" : p.state, `number ${p.number}`, p.team && `team ${p.team}`, p.state !== "approved" && Date.parse(p.since) && `since ${moment(p.since)}`].filter(Boolean).join(", "),
    p.state === "refused" && button("Approve", "", guarded(async () => { await decide(p, { action: "approve", login: p.name, team: p.team }); }), { "aria-label": "Approve " + p.name }),
    p.state === "approved" && decisionButton(p.admin ? "Take away global admin" : "Make global admin", p),
    p.state === "blocked" ? decisionButton("Unblock", p) : !p.you && decisionButton("Block", p)));
  const who = all ? "Whoever is approved sees the environments of their teams, and changes their own and those shared with them; a team admin changes all of their team."
    : `You decide who asks for ${mine.length > 1 ? "teams" : "team"} ${mine.join(", ")}; a global admin decides about the rest.`;
  return [listSays("", true), el("p", { className: "soft", textContent: who + " A name can look like that of somebody else: check the number." }),
    all && state.said && toldBox(state.said),
    all && el("div", { className: "buttons" }, button("Let somebody in", "", addDialog)),
    el("h2", { textContent: "Waiting" }),
    rows.length ? el("div", { className: "list" }, rows) : el("p", { textContent: "Nobody is waiting." }),
    others.length && el("h2", { textContent: "Everybody else" }), others.length && el("div", { className: "list" }, others)].filter(Boolean);
}
// The teams with their people, numbers, limits and environments. Numbers, limits and environments are drawn in place,
// so a name that is being typed stays.
function teamsPage() {
  // Opened by address before the first answer about the teams: the answer draws it, also one that is as an earlier one.
  if (!state.teams) { state.teamsStamp = ""; return [listSays("Reading the teams...", false)]; }
  const all = isAdmin(), approved = (state.others || []).filter(p => p.state === "approved");
  const choice = (label, people) => el("select", { "aria-label": label }, people.map(p => el("option", { value: p.key, textContent: named(p.name, p.number) })));
  const chosen = select => approved.find(p => p.key === select.value);
  const name = el("input", { ...rule, placeholder: "name of a new team", "aria-label": "Name of the new team" });
  const first = choice("First admin of the new team", approved);
  const change = (team, body) => guarded(async () => { (await changeTeam(team, body))?.(); }); // of oneself, the answer is a dialog
  // The name is used up: emptied in the field that stands there, before the page is drawn anew with what it holds.
  const used = () => { for (const f of fieldsOf($("adminmain"), "input")) if (fieldOf(f) === fieldOf(name)) f.value = ""; };
  const make = guarded(async () => { const p = chosen(first); await changeTeam(name.value, { action: "make", person: p.key, login: p.name }, used); });
  state.counts = new Map(); // by team, to draw the numbers again without the page
  state.periods = new Map(); // and the limits on memory and time
  state.rows = new Map(); // and the environments; under "", those of no team
  const environmentsOf = team => { const at = el("div", {}); state.rows.set(team, at); return at; };
  const nobody = all && environmentsOf("");
  const teams = (state.teams || []).flatMap(t => {
    const count = el("p", {});
    state.counts.set(t.name, count);
    drawCount(count, t);
    const periods = el("div", {});
    state.periods.set(t.name, periods);
    drawPeriods(periods, t);
    const rows = t.members.map(m => el("div", { className: "item", "data-person": m.key }, el("div", {}, el("b", { dir: "auto", textContent: named(m.name, state.others?.find(p => p.key === m.key)?.number) }), el("span", { textContent: m.blocked ? "blocked, " + m.role : m.role })), el("div", { className: "buttons" },
      m.blocked ? "" : m.role === "admin" ? button("Make member", "", change(t.name, { action: "member", person: m.key, login: m.name }), { "aria-label": `Make ${m.name} a member of ${t.name}` })
        : button("Make admin", "", change(t.name, { action: "admin", person: m.key, login: m.name }), { "aria-label": `Make ${m.name} an admin of ${t.name}` }),
      button("Remove", "", () => dropDialog(t.name, m), { "aria-label": `Remove ${m.name} from ${t.name}` }))));
    const outside = all ? approved.filter(p => !t.members.some(m => m.key === p.key)) : [];
    const added = choice("Somebody to add to " + t.name, outside);
    return [el("h2", { textContent: t.name }),
      !t.members.some(m => m.role === "admin" && !m.blocked) && el("p", { className: "soft", textContent: "No admin: make somebody one." }),
      rows.length ? el("div", { className: "list" }, rows) : el("p", { textContent: "Nobody is in it." }),
      count, periods, environmentsOf(t.name),
      outside.length > 0 && el("div", { className: "buttons" }, added,
        button("Add as member", "", guarded(async () => { const p = chosen(added); await changeTeam(t.name, { action: "member", person: p.key, login: p.name }); }), { "aria-label": "Add a member to " + t.name }),
        button("Add as admin", "", guarded(async () => { const p = chosen(added); await changeTeam(t.name, { action: "admin", person: p.key, login: p.name }); }), { "aria-label": "Add an admin to " + t.name })),
      el("div", { className: "buttons" },
        button("Repositories", "", () => repositoriesDialog(t.name), { "aria-label": "Repositories of " + t.name }),
        all && button("Limits", "", () => limitsDialog(t.name), { "aria-label": "Limits of " + t.name }),
        all && button("Remove team", "", () => removalDialog(t.name), { className: "danger", "aria-label": "Remove team " + t.name }))];
  });
  drawEnvironments();
  return [listSays("", true), el("p", { className: "soft", textContent: "A team is a list of people and their role in it. An environment that is made here belongs to one: only that team sees it, and its owner, the team admins and who it is shared with change it." }),
    !all && el("p", { className: "soft", textContent: "A global admin adds people and makes teams." }),
    state.said && toldBox(state.said),
    all && !teams.length && el("p", { className: "soft", textContent: "No teams yet. Make one with its first admin." }),
    all && el("form", { className: "buttons", onsubmit: make }, name, first, el("button", { type: "submit", className: "primary", textContent: "Make team" })),
    nobody, ...teams].filter(Boolean);
}
// Who asked the server for which change. Read once for the filters that stand, never by a poll.
function logPage() {
  const field = (name, placeholder) => el("input", { name, placeholder, "aria-label": placeholder, autocomplete: "off" });
  const fields = [field("environment", "environment"), field("person", "name of a person"), field("since", "period, such as 7d")];
  const found = el("div", {}), read = auditReader(found, fields);
  read();
  return [el("p", { className: "soft", textContent: isAdmin() ? "Who asked the server for which change, newest first."
    : "Who asked the server for which change in your teams, newest first." }),
    el("form", { className: "buttons", onsubmit: e => { e.preventDefault(); read(); } }, fields, el("button", { type: "submit", textContent: "Show" })), found];
}
// "global" names the pages that an admin of a team can't open either.
const adminPages = {
  people: { title: "People", may: adminHere, nodes: peoplePage },
  teams: { title: "Teams", may: adminHere, nodes: teamsPage },
  infra: { title: "Shared infra", may: () => state.cluster && isAdmin(), global: true, nodes: () => { const at = el("div", {}); sharedSettings(at); return [at]; } },
  settings: { title: "Settings", may: () => state.cluster && isAdmin(), global: true, nodes: () => { const at = el("div", {}); policySettings(at); return [at]; } },
  log: { title: "Log", may: adminHere, nodes: logPage },
};
let adminShown = null; // what stands there: the part, the pages that are theirs to see, and the node that was drawn
// What stands there is drawn of what was known before; after the right or the teams changed under it, it goes anew.
// The page that is drawn anew stays where it was read to, keeps who stands in it and what was typed or chosen in its
// fields that stand for nothing the server knows.
const redrawAdmin = () => {
  const top = $("adminmain")?.scrollTop;
  const was = held($("adminmain")), typed = typedIn($("adminmain"));
  adminShown = null;
  adminPage();
  const main = $("adminmain");
  if (top && main) main.scrollTop = top;
  focusAgain(main, was, typedBack(main, typed));
};
function adminPage() {
  const seen = Object.keys(adminPages).filter(name => adminPages[name].may());
  let part = route().ns;
  if (!part && seen.length) { part = seen[0]; history.replaceState(null, "", "#/admin/" + part); } // #/admin alone goes to the first page that fits
  // An address without a part asks for the first page, also for who may see none of them.
  const asked = part || Object.keys(adminPages)[0];
  const page = Object.hasOwn(adminPages, asked) ? adminPages[asked] : null, right = seen.join();
  if (adminShown && adminShown.at === (part || "") && adminShown.right === right && $("app").children[0] === adminShown.node) return;
  const inPages = document.querySelector(".pages")?.contains?.(document.activeElement);
  environmentBar(false);
  closePanel();
  for (const id of ["nshead", "actions"]) { $(id).replaceChildren(); delete $(id).dataset.stamp; } // the environment is drawn anew when you go back
  $("here").replaceChildren(el("b", { textContent: "Admin" }), el("a", { href: "#/", textContent: "Back to environments" }));
  const may = !!page && page.may();
  // The page takes the focus back when a button under it goes away; see drawEnvironments.
  const main = may ? el("main", { className: "page admin", id: "adminmain", tabIndex: -1 }, el("h1", { textContent: page.title }), ...page.nodes())
    : el("main", { className: "page" }, el("div", { className: "empty" },
      el("h2", { textContent: page ? (page.global ? "Only for global admins" : "Only for admins") : "This page doesn't exist" }),
      page && el("p", { textContent: "Ask a global admin." }),
      el("a", { href: "#/", textContent: "Back to environments" })));
  const pages = el("nav", { className: "pages", "aria-label": "Admin" },
    seen.map(name => el("a", { href: "#/admin/" + name, textContent: adminPages[name].title, ...(name === part && { "aria-current": "page" }) })));
  drawPage(seen.length ? "admin" : "", ...(seen.length ? [pages, main] : [main]));
  // Who stood in the menu of the pages stands on the page that is open; where none of them stands, nothing takes the focus.
  if (inPages) [...pages.children].find(a => a.getAttribute("aria-current") === "page")?.focus();
  adminShown = { at: part || "", right, node: seen.length ? pages : main };
  document.title = (may ? `${page.title} - Admin` : "Admin") + " - Ploceus";
}

/* `ploceus login` asks through the address of this page whether a terminal may act for you. */
function terminalQuestion() {
  const asked = state.question;
  if (asked?.at === location.hash && $("app").children[0] === asked.node) return; // a poll mustn't take a button away
  const { ns: challenge, key } = route(), [port, ...machine] = key.split("/");
  const valid = /^[A-Z2-7]{52}$/.test(challenge) && /^\d+$/.test(port) && port >= 1024 && port <= 65535;
  // The person types the code of their own terminal: who sent them a link to another one can't be told it here.
  const typed = el("input", { autocomplete: "off", spellcheck: false, "aria-label": "The code that your terminal shows" });
  const wrong = el("p", { className: "why", role: "alert", hidden: true, textContent: "That isn't the code of this sign-in. Look at your terminal again; if you didn't just run ploceus login yourself, say no." });
  const yes = guarded(async () => {
    wrong.hidden = typed.value.toUpperCase().replace(/[\s-]/g, "") === challenge.slice(0, 8);
    if (!wrong.hidden) return;
    const { code } = await api("terminal", { challenge });
    // Only ever this machine, and never an address from the link: who made it would get the code.
    location.replace(`http://127.0.0.1:${Number(port)}/?code=${encodeURIComponent(code)}`);
  });
  const question = () => [el("h2", { textContent: "Type the code of your terminal" }),
    el("p", { textContent: `Only then does that terminal get your rights: it can do what you can for 12 hours. It says that it runs on ${machine.join("/")}, which isn't checked. If you didn't just run ploceus login yourself, say no.` }),
    el("form", { onsubmit: yes }, typed, wrong, el("button", { type: "submit", className: "primary", textContent: "Yes, give it my rights" }), button("No", "", () => { location.hash = "#/"; }))];
  const node = el("main", { className: "page" }, el("div", { className: "empty" },
    valid ? question() : el("p", { textContent: "This isn't an address of ploceus login." })));
  for (const id of ["nshead", "actions"]) { $(id).replaceChildren(); delete $(id).dataset.stamp; }
  environmentBar(true);
  drawPage("", node);
  state.question = { at: location.hash, node };
  document.title = "ploceus login - Ploceus";
}

/* Routing and polling */
let turn = 0, drawnPage = "";
// What the page last heard from the server: empty means nothing of it was drawn.
function fresh() { state.heard = new Date().toISOString(); $("stale").hidden = true; }
const unanswered = () => !!state.noAnswer && $("app").children[0] === state.noAnswer.page; // the page that says what the server said stands
async function refresh() {
  if (state.signedOut || state.waiting || state.nowhere) return;
  requests().catch(fail);
  const mine = ++turn, { page, ns } = route();
  if (page === "terminal" && state.cluster) {
    drawnPage = page; // whatever comes after it is drawn again
    terminalQuestion();
    return fresh();
  }
  const [envs, jobs] = await Promise.all([api("environments"), api("jobs")]);
  if (mine !== turn) return;
  Object.assign(state, { envs, jobs, polled: true });
  drawBell(); // what the bell says of these two is read again with them, also on a page of Admin
  drawEnvironments();
  if (page === "admin") {
    drawnPage = page; // the ordinary page is drawn anew afterwards
    adminPage();
    return fresh();
  }
  if (page !== "ns" || !envs.some(e => e.name === ns)) {
    if (last()) { history.replaceState(null, "", "#/ns/" + encodeURIComponent(last())); return refresh(); }
    history.replaceState(null, "", "#/");
  }
  environmentBar(true);
  const at = route();
  if (at.page === "ns") {
    let view;
    try { view = await api(nsPath(at.ns)); } catch (e) {
      if (e.status !== 403) throw e;
      if (mine === turn) { closedPage(at.ns, e.message); fresh(); }
      return;
    }
    if (mine !== turn) return;
    state.view = view;
    localStorage.setItem("ns", at.ns);
    namespacePage(at.ns);
  } else if (drawnPage !== at.page || !$("app").childNodes.length || unanswered()) { $("nshead").replaceChildren(); $("actions").replaceChildren(); emptyPage(); }
  drawnPage = at.page;
  document.title = (at.ns || "Environments") + " - Ploceus";
  fresh();
}

for (const b of document.querySelectorAll("#bar [data-panel]")) b.onclick = () => openPanel(b.dataset.panel);
$("scrim").onclick = closePanel;
document.addEventListener("keydown", e => {
  if (e.key !== "Escape") return;
  if ($("menu")) { const back = menuButton; closeMenu(); back.focus(); return; }
  if (!$("dialog").open && !$("sheet").open) closePanel();
});
window.onhashchange = () => { if (route().page === "ns" && state.view && $("ns")?.dataset.ns === route().ns) { drawTree(route().ns); detail(route().ns); } refresh().catch(fail); };
// The page of a server that doesn't answer, and "Try again". It stands where nothing was drawn, and the first answer draws over it.
function noServer(why) {
  pageSays("The server doesn't answer", why, button("Try again", "", guarded(() => start()), { className: "primary" }));
}
// A poll that fails leaves what stands there and says in the bar how old it is; with nothing heard yet, it says that instead.
function stale(error) {
  if (state.signedOut || state.waiting) return; // a poll that was on its way when that page came
  if (!state.heard) { noServer(error?.message); return; } // an age of nothing would be a lie: nothing stands here
  const line = $("stale");
  line.textContent = `No answer from the server: this is from ${ago(state.heard)}.`;
  line.hidden = false;
}
// Below 500 the server is there and said no, such as 403. From 500 on it can be what stands in front of a server that is away.
const poll = () => refresh().catch(e => {
  fail(e);
  if (state.nowhere || state.signedOut) return; // asked before "Try again" or "Sign out": the page is that of "place", or that of signing in, now
  if (!e.status || e.status >= 500) stale(e);
  else if (!state.heard && e.status !== 401) pageSays("The page can't be drawn", e.message, asksAgain()); // the first question: nothing stands here to keep
  else if (unanswered()) drawPage(""); // it answers after all
});
async function start() {
  state.starting = true; // signing in takes a while: a poll meanwhile would ask without a session
  try {
    let place;
    try {
      place = await api("place");
    } catch (e) {
      // Without an answer to "place" the page knows nothing: not where it runs, nor who is signed in. It says so and asks again.
      state.nowhere = true;
      turn++; // what a poll still has on its way draws nothing
      state.heard = "";
      $("stale").hidden = true;
      closePanel();
      environmentBar(false);
      noServer(e.message);
      return;
    }
    if (state.nowhere) environmentBar(true); // the pages to sign in and to wait hide them again by themselves
    state.nowhere = false;
    Object.assign(state, { cluster: place.cluster, noDeploys: !place.deploys, signIn: place.signIn });
    if (state.cluster && !await signedIn()) return;
    state.items = await api("catalog").catch(e => { fail(e); return []; }); // the environments show without it
    await poll(); // the first answer counts as one that came, the first failure is taken as any other
  } finally { state.starting = false; } // "Try again" runs this again: a poll must go on either way
}
guarded(start)();
setInterval(() => { if (!state.starting && !document.hidden && !$("dialog").open && !$("sheet").open && !$("menu")) poll(); }, 3000);
