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
const shapes = { search: "M10.5 4a6.5 6.5 0 1 0 0 13 6.5 6.5 0 0 0 0-13zM15.5 15.5 21 21", share: "M18 8a3 3 0 1 0 0-6 3 3 0 0 0 0 6zM6 15a3 3 0 1 0 0-6 3 3 0 0 0 0 6zM18 22a3 3 0 1 0 0-6 3 3 0 0 0 0 6zM8.6 13.5l6.8 4M15.4 6.5l-6.8 4", close: "M6 6l12 12M18 6 6 18", check: "M4 12.5 9.5 18 20 6.5", pencil: "M17 3a2.83 2.83 0 1 1 4 4L7.5 20.5 2 22l1.5-5.5L17 3z" };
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
  try { await action(event); } catch (e) { $("dialog").close(); fail(e); } finally { if (b) b.disabled = false; }
};
// Nothing of Admin is left in the bar. "Workspace" is of an environment: signing in, waiting, a page that knows nothing of the server and Admin take it away.
const environmentBar = on => {
  if (!on) { $("actions").replaceChildren(); delete $("actions").dataset.stamp; }
  $("here").replaceChildren();
};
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
 * That one gone: the part itself, which is why it has tabIndex -1. Nothing had the focus there: nothing takes it.
 * Taking it scrolls nothing: who reads further down stays there. */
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
  ([...at.querySelectorAll("button,a,input,select")].find(same) || at).focus({ preventScroll: true });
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
  $("dialog").close();
  closeMenu();
  for (const id of ["nshead", "connecting", "who"]) $(id).replaceChildren();
  state.whoStamp = ""; // the name is drawn again for whoever signs in next
  state.copies = ""; // what the server said of its copies is nobody else's to read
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
// "Connect" is for whoever is approved, on every page. It is drawn once, so a poll takes no focus away. On the server a
// narrow screen hides it, and the menu at the name has a line for it: the style alone decides.
function drawConnecting() {
  const slot = $("connecting");
  if (state.cluster && (!state.me || state.me.state)) {
    if ($("drawer").dataset.panel === "connect") closePanel();
    slot.replaceChildren();
    return;
  }
  if (slot.children.length) return;
  // Focused by hand, as a click doesn't do that in every browser: the panel gives the focus back to it.
  const at = button("Connect", "", () => { at.focus(); openPanel("connect"); },
    { id: "connect", "data-panel": "connect", "aria-expanded": String($("drawer").dataset.panel === "connect"), "aria-controls": "drawer" });
  slot.replaceChildren(at);
}
// What stands right of the environment in the bar: "Connect", and on the server the name of who is signed in, one button
// with the number of what waits for them, and their menu. It is drawn in place and takes the focus back, so that a poll
// takes none away, and it decides nothing itself.
function drawWho() {
  // An answer that was still on its way brings no name back to the sign-in page; before "place" nobody knows where the page runs.
  if (state.signedOut || state.cluster === undefined) return;
  drawConnecting();
  if (!state.cluster) return; // nobody has a name on your own machine
  const waits = !state.me?.state;
  const list = waits ? notices() : [];
  // While the list of who waits was never read, nobody can say that nobody waits. An answer still on its way is no failure.
  const unreadYet = waits && !list.length && !!adminHere() && !state.requests && !!state.polled && !!state.unheard;
  const name = state.me?.login;
  const stamp = JSON.stringify([name, state.me?.state, !!adminHere(), unreadYet, list]);
  if (state.whoStamp === stamp) return;
  state.whoStamp = stamp;
  const focused = $("who").contains?.(document.activeElement); // asked first: a line of the menu goes with the menu
  if (menuButton?.id === "person") closeMenu(); // the menu that stood here goes along with the button it stood under
  const label = list.length ? `${name}, ${list.length} ${list.length === 1 ? "notification" : "notifications"}` : name;
  const at = el("button", { type: "button", id: "person", title: name, "aria-label": label, "aria-expanded": "false", onclick: () => toggleMenu(at, ...whoMenu(list, unreadYet)) },
    el("span", { className: "name", textContent: name }), list.length > 0 && el("span", { className: "count", textContent: String(list.length) }));
  $("who").replaceChildren(el("div", { className: "menuwrap" }, at));
  if (focused) at.focus();
}
// The way out, which works without knowing who is signed in.
const signOutButton = () => button("Sign out", "", guarded(async () => {
  await api("signout", {});
  localStorage.removeItem("session");
  signedOut("");
}));
// A panel slides out over the page. The line goes with the menu, so the button under it has the focus first: the panel
// gives it back there when it closes.
const panelLine = (name, title, props) => button(title, "", () => {
  const at = menuButton, again = $("drawer").dataset.panel === name;
  closeMenu();
  closePanel();
  at.focus();
  if (!again) openPanel(name);
}, { "data-panel": name, "aria-expanded": String($("drawer").dataset.panel === name), "aria-controls": "drawer", ...props });
// What waits for who looks, the way to Admin, "Connect" where the bar has no room for it, and the way out. Who isn't
// approved yet has the way out only.
function whoMenu(list, unreadYet) {
  if (state.me?.state) return [signOutButton()];
  // A line of the server has no page to go to: it is text, so that it doesn't look clickable.
  return [...list.map(n => n.href ? el("a", { href: n.href, className: "notice", textContent: n.text, onclick: closeMenu }) : el("p", { className: "notice", textContent: n.text })),
    unreadYet && el("p", { textContent: "Who waits can't be read yet." }),
    adminHere() && el("a", { href: "#/admin", textContent: "Admin", onclick: closeMenu }),
    panelLine("connect", "Connect", { className: "narrow" }), signOutButton()];
}
// Whether a name that the server gives is who looks here. The page knows no key of a person, so this decides only what
// the menu of the name shows, never a right. A Job names who started it by their login; the name on an environment is that login as
// the server writes it for a label: in lower case, what isn't a letter or a digit a hyphen, at most 40 of them.
const asLabel = login => login.toLowerCase().replace(/[^a-z0-9]/g, "-").slice(0, 40).replace(/^-+|-+$/g, "");
const ownLogin = login => !!login && !!state.me?.login && login.toLowerCase() === state.me.login.toLowerCase();
const ownName = name => !!name && !!state.me?.login && asLabel(name) === asLabel(state.me.login);
const toNs = ns => "#/ns/" + encodeURIComponent(ns); // the way to an environment, as "go" writes it
// The page of all environments, with what is chosen on it: the team, and behind it the state.
const toFound = (team, is) => "#/environments" + (team || is ? "/" + encodeURIComponent(team || "") : "") + (is ? "/" + is : "");
// What waits for who looks, as the menu of their name shows it: a line of text and where it goes. It is made of what the
// page already has, so it asks nothing by itself and keeps nothing. A deploy started
// on a laptop is not among the Jobs, so its line stays until a deploy goes from this page or the Job is gone.
function notices() {
  const asks = adminHere() ? (state.requests || []).map(p => ({ text: `${named(p.name)} asks to be let in${p.team ? ` for team ${p.team}` : ""}`, href: "#/admin/people" })) : [];
  const copies = isAdmin() && state.copies ? [{ text: state.copies }] : [];
  const ends = state.envs.filter(e => e.deleteAt && ownName(e.owner)).map(e => ({ text: `${named(e.name)} will be deleted ${ending(e)}`, href: toNs(e.name) }));
  const latest = new Map(); // the newest Job of every repository in every environment, as the page reads them: old first
  for (const j of state.jobs) latest.set(`${j.ns}/${j.repo}`, j);
  const deploys = [...latest.values()].filter(j => j.kind === "deploy" && j.failed && !j.cancelled && ownLogin(j.by))
    .map(j => ({ text: `Deploying ${named(j.repo)} in ${named(j.ns)} failed`, href: toNs(j.ns) }));
  return [...asks, ...copies, ...ends, ...deploys];
}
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
  if (e?.deleting) return "Being deleted.";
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
// The way to the Workspace panel stands on the page of every environment: it also shows what can't be deployed, and why.
const deployButton = (ns, props) => button("Workspace", "", () => openWorkspace(ns),
  { className: "primary", "data-panel": "workspace", "aria-expanded": String($("drawer").dataset.panel === "workspace"), "aria-controls": "drawer", ...props });
const last = () => { const n = localStorage.getItem("ns"), own = state.envs.filter(mine); return own.some(e => e.name === n) ? n : own[0]?.name; };

/* Model: the tree on the left */
// The list without what changes by itself, for what is drawn anew only when something else did: an open choice closes.
const steady = envs => envs.map(({ lastUse, goes, memoryGi, ...e }) => e);
const kinds = { PersistentVolumeClaim: "Volume" };
const took = (from, to) => { const s = Math.round((new Date(to) - new Date(from)) / 1000); return !from || !to || s < 0 ? "" : s < 60 ? `${s} s` : `${Math.floor(s / 60)} min ${s % 60} s`; };
const runOpen = run => ["queued", "starting", "running"].includes(run.state);
function runStatus(run) {
  if (run.state === "queued") return ["wait", "Queued"];
  if (run.state === "starting") return ["wait", "Starting"];
  if (run.state === "running") return ["wait", "Running"];
  if (run.state === "ended") return run.exit === 0 ? ["ok", "Succeeded"] : ["bad", `Exit ${run.exit ?? "?"}`];
  if (run.state === "out of memory") return ["bad", "Out of memory"];
  if (run.state === "lost") return ["bad", "Lost"];
  return ["", run.state || ""];
}
const runName = run => (run.command || "").replace(/\s+/g, " ").trim() || run.id;
const runTook = run => took(run.started, run.ended || new Date(Date.now()).toISOString());
// Whether who looks may do this there: "change", "own" or "times". On a laptop everything; on the server only what "may" names.
const may = (ns, what) => !state.cluster || !!state.envs.find(e => e.name === ns)?.may?.includes(what);
// A closed environment takes no work until it is open again, whoever asks.
const shut = ns => !!state.envs.find(e => e.name === ns)?.closed;
const works = ns => may(ns, "change") && !shut(ns);
const teamOf = ns => state.envs.find(e => e.name === ns)?.team;
// Whether it stands in the list of who looks: what is theirs or shared with them. Who leads its team may change everything
// there, so for them the names tell. A name of an owner is a label: this only decides what is shown, never a right.
const mine = e => {
  if (!state.cluster) return true;
  const leads = isAdmin() || leadsATeam() && state.me.adminOf.includes(e.team);
  return leads ? ownName(e.owner) || !!e.shared?.some(s => ownLogin(s.name)) : may(e.name, "change");
};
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
  const all = nodes.concat(v.workloads.filter(w => !w.infra && !w.repo).map(leaf));
  const runs = (v.runs || []).map(run => ({ key: "run/" + run.id, name: runName(run), kind: runTook(run), title: run.command || run.id, status: runStatus(run), run }));
  if (runs.length) all.push({ key: "runs", name: "Runs", kind: "", children: runs });
  return all;
}
const find = (nodes, key) => nodes.flatMap(n => [n, ...(n.children || [])]).find(n => n.key === key);
// The group Runs opens its first run; a run never opens of itself.
const nodeFor = (nodes, key) => (key === "runs" ? find(nodes, "runs")?.children?.[0] : find(nodes, key)) || nodes.find(n => n.key !== "runs");

/* Namespace page */
function namespacePage(ns) {
  if (!$("ns") || $("ns").dataset.ns !== ns) {
    state.filter = "";
    drawPage("", el("div", { id: "ns", "data-ns": ns },
      el("section", { id: "tree", "aria-label": "Repos and resources" }, searchBox("Filter", q => { state.filter = q; drawTree(ns); }), el("div", { id: "rows" })),
      el("section", { id: "right" }, el("div", { id: "trouble", role: "status", hidden: true }), el("div", { id: "ending", role: "status", hidden: true }), el("div", { id: "wake", role: "status", hidden: true }), el("article", { id: "detail", tabIndex: -1 }))));
    $("nshead").dataset.stamp = "";
    delete $("nshead").dataset.ns; // another page may have filled the bar: nothing that stands in it is of this one
    delete $("actions").dataset.stamp;
    detail.shown = "";
  }
  drawActions(ns);
  drawHead(ns);
  redrawConnect();
  // The panel is of the environment it was opened for: another one on the page closes it, with what was typed in it.
  if ($("drawer").dataset.panel !== "workspace") workspace = null;
  else if (workspace?.ns !== ns) {
    closePanel();
    $("workspace")?.focus(); // what opened it can be of the environment before
  } else drawWorkspace();
  drawTrouble(ns);
  drawEnding(ns);
  drawWake(ns);
  drawTree(ns);
  detail(ns);
}

// "Workspace" is of the environment on screen; only another one draws it anew.
function drawActions(ns) {
  if ($("actions").dataset.stamp === ns) return;
  $("actions").dataset.stamp = ns;
  $("actions").replaceChildren(deployButton(ns, { id: "workspace" }));
}

const openings = new Set(); // the environments that this tab is opening
// While something is noted to deploy again, the steps of it are named.
const redeploySteps = { cleaning: "Stopping", settling: "Almost done", clean: "Opening" };
// What reports a problem with the environment stands above its content, a line for each.
function drawTrouble(ns) {
  const info = state.envs.find(e => e.name === ns) || {}, left = info.redeploy?.join(", "), busy = openings.has(ns);
  const owns = state.cluster && may(ns, "own");
  // "Go on" and "Leave it empty" are for a note; without one, or for a new owner, "Open" is as before.
  const noted = !!left && owns && !busy && (info.closed ? !!opens(ns) && !info.takesOver : true);
  const open = !busy && !noted && !!opens(ns);
  const lines = [
    info.deleting && ["Being deleted", "Nothing can be done in it any more. Make a new one once it is gone."],
    info.closed && [(left && redeploySteps[info.cleanup]) || cleanups[info.cleanup] || "Closed", "Nothing is made or changed in it until it is open again." + (info.cleanedBy ? ` Cleaned up ${cleanedBy(info.cleanedBy)}.` : "")
      + (left ? ` Still to deploy: ${left}. It goes on by itself only from the page that asked, while that is in sight; or press "Go on" later.` : ""), open && "open", noted && "go"],
    !info.closed && left && ["Deploying", `Still to deploy: ${left}.`, noted && "go"],
    info.left && ["Not clean yet", info.left],
    info.notOpen && ["You can't open it", info.notOpen],
    // More memory or time than the team is allowed: it keeps it until somebody who may changes it.
    info.aboveLimit && ["Above the limit", "Because " + info.aboveLimit],
  ].filter(Boolean);
  const band = $("trouble"), stamp = JSON.stringify([ns, lines]);
  if (band.dataset.stamp === stamp) return;
  const focused = band.contains(document.activeElement);
  band.dataset.stamp = stamp;
  band.hidden = !lines.length;
  const buttons = kind => kind === "open" ? [button("Open", "", () => openDialog(ns), { className: "primary" })]
    : [button("Go on", "", guarded(() => goOn(ns)), { className: "primary" }), button("Leave it empty", "", guarded(() => goOn(ns, false)))];
  band.replaceChildren(...lines.map(([title, text, ...offers]) => el("div", { className: "line" },
    el("div", {}, el("b", { textContent: title }), el("span", { className: "soft", textContent: text })), ...offers.filter(Boolean).flatMap(buttons))));
  // The button that had the focus can be gone, after "Open".
  if (focused) (band.querySelector("button") || $("workspace"))?.focus();
}

/* The ending band warns before the environment on screen is deleted. */
const ending = e => new Date(e.deleteAt) < new Date() ? "any moment now" : "on " + later(e.deleteAt, 0);
function drawEnding(ns) {
  const here = state.envs.find(e => e.name === ns && e.deleteAt);
  const title = here && `${ns} will be deleted ${ending(here)}`, change = may(ns, "change");
  const text = here && `It has not been used for a long time. ${here.later ? "That date is later than the policy gives. " : ""}${here.volumes ? `Its ${here.volumes === 1 ? "volume" : here.volumes + " volumes"} and all data in ${here.volumes === 1 ? "it" : "them"} will be lost. ` : ""}${change ? "Extend to start its idle time again." : ""}`;
  const band = $("ending"), stamp = JSON.stringify([title, text, change]);
  if (band.dataset.stamp === stamp) return;
  const focus = band.contains(document.activeElement) && document.activeElement.dataset.env;
  band.dataset.stamp = stamp;
  band.hidden = !here;
  band.replaceChildren(...(here ? [el("div", {}, el("b", { textContent: title }), el("span", { className: "soft", textContent: text })),
      change ? button("Extend", "", guarded(async () => { await act(ns, { action: "extend" }); await refresh(); $("workspace")?.focus(); }), { className: "primary", "data-env": ns, "aria-label": "Extend " + ns }) : ""] : []));
  if (focus) ([...band.querySelectorAll("button")].find(b => b.dataset.env === focus) || $("workspace"))?.focus();
}

/* The wake band says what an environment waits for, until everything runs. */
// The reason of the waker for a workload with no place on a node names that workload inside its own words: "no node has
// room: web needs 512 MiB, the emptiest node (node-1) is at 81% memory and 38% CPU" (internal/wake/wake.go). Workloads
// that wait for the same room differ in nothing but their name and their need, so the band says the rest once.
const room = /^no node has room: (.*), (the emptiest node \(.*)$/;
function reasonsOf(queued) {
  const roomy = new Map(), other = new Map(); // what the reasons share -> the part of each that is its own
  for (const w of queued) {
    const m = room.exec(w.queued);
    const group = m ? roomy : other, key = m ? m[2] : w.queued;
    if (!group.has(key)) group.set(key, []);
    group.get(key).push(m ? m[1] : w.name);
  }
  const alone = roomy.size + other.size < 2; // one reason for all of them: its own words, with no name added to it
  return [...roomy].map(([end, needs]) => needs.length < 2 ? `no node has room: ${needs[0]}, ${end}` : `${needs.join(", ")}: no node has room, ${end}`)
    .concat([...other].map(([reason, names]) => alone ? reason : `${names.join(", ")} (${reason})`));
}
function drawWake(ns) {
  const all = state.view.workloads.filter(w => ["Deployment", "StatefulSet"].includes(w.kind));
  const queued = all.filter(w => w.queued), starting = all.filter(w => w.waking && w.ready < w.wanted), asleep = all.filter(w => w.asleep && !w.queued);
  const why = reasonsOf(queued).join(", ");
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

/* A choice the page makes itself: one button that opens a list of its own rows under it. The focus stays on one element
 * — the search field from 8 rows on, else the list itself — and that element names the row the arrows stand on, so who
 * reads the page hears one row at a time and not the whole list. What closes the list, and what the poll does while it
 * stands, are those of every menu of the bar. */
let rowIds = 0; // the list and every row get a name, so that one row can be the one the arrows stand on
function chooser({ label, value, rows, onpick, head, foot, prefix }) {
  const chosen = rows.find(r => r.value === value)?.text || value; // a value can be a key that means nothing to who reads
  const at = button(chosen ? prefix ? `${label}: ${chosen}` : chosen : label, "", () => open(),
    { className: "choice", title: chosen || label, "aria-haspopup": "listbox", "aria-expanded": "false", "aria-label": chosen ? `${label}, ${chosen}` : label });
  at.onkeydown = e => { if (e.key === "ArrowDown" || e.key === "ArrowUp") { e.preventDefault(); open(e.key); } };
  if (head) { // as every row: the list closes and the button has the focus back, also for a dialog the line opens
    const was = head.onclick;
    head.onclick = () => { closeMenu(); at.focus(); was?.(); };
  }
  if (foot) foot.onclick = () => { closeMenu(); at.focus(); }; // a link: the browser follows it
  // The list is gone and the button has the focus back before anything is chosen: what onpick draws can take the page away.
  const pick = row => { closeMenu(); at.focus(); if (row.value !== value) onpick?.(row.value); };
  const open = arrow => {
    let shown = rows, line = [], on = 0, typed = "", anew;
    const list = el("div", { className: "options", id: "list" + (++rowIds), role: "listbox", "aria-label": label, tabIndex: rows.length >= 8 ? -1 : 0 }); // beside a search field it is no tab stop of its own
    // From 8 rows the list is longer than one looks through: there what one types takes rows away instead of jumping in it.
    const search = rows.length >= 8 && searchBox(`Search ${label.toLowerCase()}`, text => rest(text));
    const field = search && search.querySelector("input");
    const stays = field || list; // the one element the focus stays on
    if (field) for (const [k, v] of Object.entries({ role: "combobox", "aria-expanded": "true", "aria-controls": list.id })) field.setAttribute(k, v);
    const row = r => el("div", { className: "row", role: "option", id: "row" + (++rowIds), "aria-selected": String(r.value === value),
        title: r.text, onclick: () => pick(r) },
      // The tick stands in a room every row has, so that the names of the rows begin in one line.
      el("span", { className: "tick" }, r.value === value && icon("check")), r.kind === null ? el("span") : dot(r.kind || ""), // null: nothing that has a state
      el("span", { className: "name", textContent: r.text }), r.note && el("span", { className: r.tag ? "note tag" : "note", textContent: r.note }),
      r.stuck && el("span", { className: "note tag", textContent: "Can't expire" }));
    // The row the arrows stand on: the focused element names it, and nothing else takes the focus.
    const move = to => {
      on = Math.max(0, Math.min(shown.length - 1, to));
      for (const l of line) l.className = "row";
      stays.setAttribute("aria-activedescendant", line[on]?.id || "");
      if (line[on]) line[on].className = "row on";
      line[on]?.scrollIntoView?.({ block: "nearest" });
    };
    const draw = () => {
      line = shown.map(row);
      list.replaceChildren(...line, shown.length ? "" : el("p", { className: "soft", textContent: rows.length ? "Nothing matches." : "You have no environment." }));
      move(on);
    };
    // What was typed only takes rows away: the arrows stay on their row, or go to the first of what is left.
    const rest = text => {
      const was = shown[on]?.value;
      shown = rows.filter(r => r.text.toLowerCase().includes(text));
      on = Math.max(0, shown.findIndex(r => r.value === was));
      draw();
    };
    // Without a search field, letters go to the next row that begins with them; 700 ms of rest begins them anew.
    const type = key => {
      clearTimeout(anew);
      typed += key.toLowerCase();
      anew = setTimeout(() => { typed = ""; }, 700);
      // One letter goes on from this row; a longer word may be the name of this very row, so it begins here.
      for (let i = typed.length > 1 ? 0 : 1; i <= shown.length; i++) {
        const to = (on + i) % shown.length;
        if (shown[to].text.toLowerCase().startsWith(typed)) return move(to);
      }
    };
    const keys = e => {
      if (e.key === "ArrowDown" || e.key === "ArrowUp") { e.preventDefault(); move(on + (e.key === "ArrowDown" ? 1 : -1)); }
      else if (e.key === "Home" || e.key === "End") { if (!field?.value) { e.preventDefault(); move(e.key === "Home" ? 0 : shown.length - 1); } }
      else if (e.key === "Enter") { e.preventDefault(); if (shown[on]) pick(shown[on]); }
      else if (!field && e.key.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey) type(e.key);
    };
    stays.addEventListener("keydown", keys);
    on = arrow === "ArrowUp" ? rows.length - 1 : rows.findIndex(r => r.value === value);
    draw();
    toggleMenu(at, head, search, list, foot);
    stays.focus();
  };
  return el("div", { className: "menuwrap" }, at);
}
// How each environment stands, from the list the page already has: the bands, the menu of the name, this choice and the
// page of all environments say the same.
const envRows = envs => envs.map(e => ({ value: e.name, text: e.name,
  stuck: !!e.cantExpire && !!(e.deleteAt || e.closed), // another note stands there, and a narrow bar has no tag
  ...(e.deleting ? { kind: "bad", note: "Being deleted" }
    : e.deleteAt ? { kind: "bad", note: "Will be deleted" }
    : e.closed ? { note: cleanups[e.cleanup] || "Closed" }
    : e.cantExpire ? { kind: "wait", note: "Can't expire", tag: true }
    : e.persistent ? { kind: "ok", note: "Persistent" }
    : { kind: "ok" }) }));
// One's own, and last the one on screen when it is somebody else's. "more": there are environments that the list lacks.
function envList(ns) {
  const own = state.envs.filter(mine), here = state.envs.find(e => e.name === ns && !mine(e));
  const other = here ? [{ ...envRows([here])[0], note: "of " + (here.owner ? named(here.owner) : "nobody"), tag: false, stuck: !!here.cantExpire }] : [];
  return { rows: [...envRows(own), ...other], more: own.length + other.length < state.envs.length };
}
const envSelect = ns => {
  const { rows, more } = envList(ns);
  return chooser({ label: "Environment", value: ns, rows, onpick: go,
    head: button("New environment", "", () => newDialog(), { className: "primary" }),
    foot: more && el("a", { href: toFound(), textContent: "All environments" }) });
};

// An environment that the server may not look into still has the choice of the others, and says what to do.
function closedPage(ns, why) {
  localStorage.setItem("ns", ns);
  if ($("app").firstChild?.getAttribute?.("data-closed") === ns) return;
  // The page stops being that of the environment the panel was opened for, here and wherever else that happens.
  const panel = $("drawer").dataset.panel === "workspace";
  const had = panel || !!document.activeElement && $("nshead").contains(document.activeElement);
  if (panel) closePanel();
  $("nshead").replaceChildren(envSelect(ns));
  $("actions").replaceChildren();
  drawPage("", el("main", { className: "page", "data-closed": ns }, el("div", { className: "empty" }, el("h2", { textContent: ns }), el("p", { textContent: why }))));
  if (had) $("nshead").querySelector(".choice").focus();
}

// Why an environment is never deleted although nobody decided that: a tag, with the reason in a popover on hover and on
// focus. A click opens the window that has the reason too, and the way out, also where nothing can hover.
let tipOf = null; // the tag whose popover stands, for Escape
function hideTip() {
  if (tipOf) tipOf.className = "tagwrap";
  tipOf = null;
}
function cantExpireTag(ns, why) {
  const tip = el("span", { className: "tip", id: "whyexpire", role: "tooltip", textContent: "Because " + why });
  const show = () => {
    hideTip();
    tipOf = wrap;
    wrap.className = "tagwrap open";
    tip.style.left = "0px";
    tip.style.left = Math.min(0, innerWidth - 8 - tip.getBoundingClientRect().right) + "px"; // inside the screen
  };
  const at = el("button", { type: "button", className: "tag", textContent: "Can't expire", "aria-describedby": tip.id,
    onfocus: () => { if (at.matches?.(":focus-visible") !== false) show(); }, // the focus of the keyboard, not that of a click
    onclick: () => {
    hideTip();
    // The window gives the focus back to the tag, which may be drawn anew by then, or gone.
    $("dialog").addEventListener("close", () => ($("nshead").querySelector(".tag") || $("nshead").querySelector(".choice"))?.focus(), { once: true });
    sleepDialog(ns);
  } });
  const wrap = el("span", { className: "tagwrap", onmouseenter: show, onmouseleave: () => { if (document.activeElement !== at) hideTip(); } }, at, tip);
  at.onblur = () => { if (!wrap.matches?.(":hover")) hideTip(); };
  return wrap;
}

function drawHead(ns) {
  const why = state.envs.find(e => e.name === ns)?.cantExpire;
  const stamp = JSON.stringify([ns, envList(ns), why]); // all that stands here
  if ($("nshead").dataset.stamp === stamp) return;
  // A poll that was on its way leaves an open list, and the next one draws. The list of another environment goes.
  if (menuButton && $("nshead").contains(menuButton) && $("nshead").dataset.ns === ns) return;
  Object.assign($("nshead").dataset, { stamp, ns });
  // A poll takes nobody away from the choice or the tag.
  const on = document.activeElement, had = !!on && $("nshead").contains(on) && (on.className === "tag" ? ".tag" : ".choice");
  hideTip();
  $("nshead").replaceChildren(envSelect(ns), why ? cantExpireTag(ns, why) : "");
  if (had) ($("nshead").querySelector(had) || $("nshead").querySelector(".choice"))?.focus();
}

function drawTree(ns) {
  const nodes = tree(ns), selected = nodeFor(nodes, route().key)?.key;
  const hit = n => (n.name + " " + n.kind).toLowerCase().includes(state.filter);
  const pick = (n, className, ...content) => el("button", { type: "button", className: "pick " + className, "data-key": n.key, "aria-current": String(n.key === selected), ...(n.title && { title: n.title }), onclick: () => go(ns, n.key) }, content);
  // The head only names the group. Every part shows its own state, so the head adds only what the parts can't tell.
  const head = n => {
    const sub = n.record || n.deploy ? (n.record || n.deploy).ref || "Working copy" : n.kind;
    return pick(n, "head", el("b", { textContent: n.name }), sub && el("small", { textContent: sub }),
      (n.job?.running || n.job?.failed || endings[n.deploy?.state] || !n.children.length) && el("span", { className: "state" }, dot(n.status[0]), n.status[1]));
  };
  const part = n => pick(n, "part" + (n.run ? " runline" : ""), dot(n.status[0]), el("b", { textContent: n.name }), el("small", { textContent: n.run ? [n.status[1], n.kind].filter(Boolean).join(", ") : n.status[0] === "ok" ? n.kind + (n.w?.noProbe ? ", no probe" : "") : n.status[1] }));
  const cards = nodes.filter(n => hit(n) || n.children?.some(hit)).map(n => {
    if (!n.children) return el("div", { className: "nest" }, part(n));
    return el("div", { className: "nest" }, head(n), n.children.filter(c => hit(n) || hit(c)).map(part));
  });
  const focus = document.activeElement?.closest?.("#rows") && document.activeElement.dataset.key;
  $("rows").replaceChildren(...(cards.length ? cards : nodes.length ? [el("p", { className: "soft", textContent: "Nothing matches this filter." })] : []));
  if (focus) [...$("rows").querySelectorAll(".pick")].find(b => b.dataset.key === focus)?.focus();
}

/* The menu under a button: a list of choices, and the one at the name. A click elsewhere, the focus going out of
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
  // A list of the page's own hangs at the left edge of its button and keeps to the right edge of the screen; the other
  // menus hang at the right edge and keep to the left one. The list glides in from the button once it was measured.
  const list = at.getAttribute?.("aria-haspopup") === "listbox";
  menuNode = el("div", { id: "menu", ...(list && { className: "choices" }) }, ...items);
  at.setAttribute("aria-expanded", "true");
  at.after(menuNode);
  // The button can stand near the left edge of the screen while the menu hangs at the right of it.
  let stood = menuNode.getBoundingClientRect();
  if (list) {
    // How far down the button stands goes by the window it is in, so the room below it is measured, not assumed.
    menuNode.style.maxHeight = innerHeight - stood.top - 16 + "px";
    stood = menuNode.getBoundingClientRect();
    menuNode.style.left = Math.min(0, innerWidth - 8 - stood.width - stood.left) + "px";
    menuNode.className = "choices open";
  } else menuNode.style.right = Math.min(0, stood.left - 8) + "px";
  // Where the focus went can't be told without a relatedTarget: a click on nothing, another window. There the click closes it.
  const left = e => { if (menuButton === at && e.relatedTarget && e.relatedTarget.closest(".menuwrap") !== at.closest(".menuwrap")) closeMenu(); };
  menuNode.addEventListener("focusout", left);
  at.onblur = left; // the button is no part of the menu; a property, since the button outlives its menus
}

/* Detail panel */
let token = 0;
function detail(ns) {
  const nodes = tree(ns), node = nodeFor(nodes, route().key), box = $("detail");
  const change = may(ns, "change"), work = works(ns);
  // The duration of a run differs at every poll. Drawn anew for it, the log would jump to its top each time.
  const stamp = JSON.stringify([ns, node ? { ...node, ...(node.run && { kind: "" }), children: node.children?.map(c => [c.key, c.w?.url, c.w?.trouble.reason, c.status, c.run]) } : [state.view.last, steady(state.envs.filter(e => e.name === ns))], state.tab, change, work]);
  const run = node?.run;
  if (stamp === detail.shown) { if (run) detail.times(run); return; }
  const same = detail.key === ns + "/" + node?.key + "/" + state.tab + "/" + (node?.job?.id || "") + "/" + (node?.record?.at || "") + "/" + (node?.deploy?.ended || "") + "/" + (run ? JSON.stringify(run) : "");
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
  detail.key = ns + "/" + node.key + "/" + state.tab + "/" + (node.job?.id || "") + "/" + (node.record?.at || "") + "/" + (node.deploy?.ended || "") + "/" + (run ? JSON.stringify(run) : "");
  const w = node.w, env = node.key.startsWith("env/"), busy = node.job?.running || node.deploy?.state === "running", item = env && state.items.find(i => i.name === node.name && takes(ns, i));
  const actions = !change ? [] : run ? (runOpen(run) ? [button("Stop", "", () => stopRunDialog(ns, run), { className: "danger" })] : [])
    : env ? [node.job?.running && !node.job.cancelled && button("Cancel", "", () => cancelDialog(ns, node.job)),
      work && item && !item.blocker && !state.noDeploys && button("Deploy again", "", () => openWorkspace(ns, node.name, (node.record || node.deploy)?.ref), { disabled: !!busy }),
      work && !state.noDeploys && (node.record || node.deploy) && button("Remove", "", () => destroyDialog(ns, node.name), { disabled: !!busy })]
    : work && w && ["Deployment", "StatefulSet"].includes(w.kind) ? [!w.asleep && !w.laptop && button("Restart", "", guarded(async () => { await act(ns, { action: "restart", workload: w.name }); await refresh(); }))] : [];
  const urls = (env ? node.children.map(c => c.w.url) : w ? [w.url] : []).filter(Boolean);
  const began = el("span"), lasted = el("span");
  detail.times = run => { began.textContent = ago(run.started); lasted.textContent = runTook(run); };
  if (run) detail.times(run);
  const facts = run ? [
    ["Run", [run.id]],
    run.repo && ["Repository", [run.repo]],
    (run.by || run.agent) && ["Started by", [`${run.by && run.agent ? `${run.by}, through an agent` : run.by || "an agent"} (not checked)`]],
    run.started && ["Started", [began]],
    run.started && ["Took", [lasted]],
    run.why && ["Waits", [run.why]],
  ].filter(Boolean) : [urls.length && ["Open", urls.map(u => el("a", { href: u, target: "_blank", rel: "noopener", textContent: u }))],
    item?.repository && ["Source", [el("a", { href: item.repository, target: "_blank", rel: "noopener", textContent: item.repository })]],
    node.record && ["Version", [node.record.ref || "Working copy"]], node.record?.commit && ["Commit", [node.record.commit.slice(0, 7)]],
    w && ["Deployment", "StatefulSet"].includes(w.kind) && ["Replicas", [`${w.ready}/${w.wanted}`]], w?.memory && ["Memory", [w.memory]], w?.restarts && ["Restarted", [w.restarts]], w?.noProbe && ["Readiness", [`No readiness probe on container ${w.noProbe}: a container without one counts as ready as soon as it starts. Add a readinessProbe.`]], w?.laptop && ["Runs", [w.laptop]],
    node.key === "infra" && ["Version", [state.view.infra.version]], node.key === "infra" && ["Parts", [state.view.infra.components.join(", ") || "none"]],
    node.key === "infra" && state.view.infra.shared?.length > 0 && ["Shared", [state.view.infra.shared.join(", ") + " (one copy for all environments)"]],
    (node.record?.created || w?.created) && ["Created", [ago(node.record?.created || w.created)]], (node.record?.at || w?.updated) && ["Updated", [ago(node.record?.at || w.updated)]]].filter(Boolean);
  const told = env && !busy && deployNews(node), recovered = node.deploy?.state === "recovered", started = env && jobNews(node.job);
  const news = [told, ...causes(node)].filter(Boolean);
  const tabs = run ? ["logs"] : node.key === "infra" || w?.kind === "PersistentVolumeClaim" ? (w ? ["yaml"] : []) : w?.kind === "Job" ? ["logs", "yaml"] : ["logs", "times", "yaml"];
  const tab = tabs.includes(state.tab) ? state.tab : tabs[0];
  const pane = same && box.querySelector(".pane") || el("div", { className: "pane" });
  box.replaceChildren(el("header", {}, el("h2", { textContent: node.name }), badge(node.status), actions.some(Boolean) && el("div", { className: "do" }, actions)),
    started ? el("p", { className: node.job.running ? "soft" : "why", textContent: started }) : "",
    ...news.map(text => el("p", { className: recovered && text === told ? "why ok" : "why", textContent: text })),
    el("dl", { className: "facts" }, facts.map(([t, d]) => el("div", {}, el("dt", { textContent: t }), el("dd", {}, d)))),
    run?.tests ? testsNews(run.tests) : "",
    tabs.length ? el("div", { className: "tabs", role: "tablist" }, tabs.map(t => button({ logs: "Logs", times: "Times", yaml: "YAML" }[t], "", () => { state.tab = t; detail(ns); }, { role: "tab", "aria-selected": String(t === tab) }))) : "",
    tabs.length ? pane : "");
  focusAgain(box, was);
  if (tab === "times") return pane.replaceChildren(timesTable(env ? node.times : w.wakes));
  if (same || !tabs.length) return;
  const mine = ++token, live = () => mine === token && pane.isConnected;
  const load = tab === "yaml" ? env ? showText(pane, async () => node.record?.manifest || "") : showText(pane, async () => (await api(nsPath(ns, `/yaml/${w.kind}/${encodeURIComponent(w.name)}`))).output)
    : run ? runLogs(pane, ns, run, live) : env ? deployLogs(pane, ns, node, live) : workloadLogs(pane, ns, w, live);
  load.catch(e => { if (live()) pane.replaceChildren(el("div", { className: "empty", textContent: e.message })); });
}

// What the reports of a run that ended say of its tests, and each failed one.
function testsNews({ ran, failed, skipped, partial, failures }) {
  return el("div", { className: failed || partial ? "why" : "why ok" },
    el("p", { textContent: `${ran} ${ran === 1 ? "test" : "tests"}, ${failed} failed, ${skipped} skipped` }),
    failures.map(f => el("p", {}, el("b", { textContent: [f.suite, f.name].filter(Boolean).join(" ") }), el("span", { className: "soft", textContent: "\n" + f.why }))),
    failed > failures.length && el("p", { textContent: `and ${failed - failures.length} more; the reports say which` }),
    partial && el("p", { textContent: "Not every report was read, so more tests can have failed." }));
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

const runOver = state => ["ended", "out of memory", "lost"].includes(state);
// The log of a run is that of its command alone: plain lines with a timestamp and no pod or container.
async function runLogs(pane, ns, run, live) {
  const box = el("div", { className: "scroll", tabIndex: 0 });
  const stamps = el("input", { type: "checkbox", checked: localStorage.getItem("stamps") !== "off" });
  let lines = [], drawn = "";
  const draw = () => {
    const bottom = box.scrollHeight - box.scrollTop - box.clientHeight < 60;
    box.replaceChildren(...(lines.length ? lines.map(l => el("div", {}, stamps.checked && l.at && el("span", { className: "t", textContent: l.at.slice(0, 22).replace("T", " ") + "  " }), l.text)) : ["No output."]));
    if (bottom) box.scrollTop = box.scrollHeight;
  };
  stamps.onchange = () => { localStorage.setItem("stamps", stamps.checked ? "on" : "off"); draw(); };
  pane.replaceChildren(el("div", { className: "opts" }, el("label", {}, stamps, "Timestamps")), box);
  while (live()) {
    // A run that ended is left alone only once the server answered: not while hidden, nor after a lost connection.
    let answered = false;
    if (!document.hidden) {
      const { output } = await api(nsPath(ns, "/logs/" + encodeURIComponent(run.job))).then(a => (answered = true, a), e => (answered = e.status < 500, { output: e.message }));
      if (!live()) return;
      if (output !== drawn || !box.childNodes.length) {
        drawn = output;
        lines = output.split("\n").filter(Boolean).map(line => {
          const m = /^(\d{4}-\S+) ?(.*)$/.exec(line);
          return m ? { at: m[1], text: m[2] } : { text: line };
        });
        draw();
      }
    }
    if (answered && runOver(run.state)) return;
    await new Promise(r => setTimeout(r, 3000));
  }
}

/* The catalog, and what it can go into the environment of the Workspace panel */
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
// Whether this repository can go into this environment: the panel never jumps to another one.
const takesHere = (ns, i) => works(ns) && takes(ns, i) && !i.blocker && !state.noDeploys;
// Two repositories of the catalog can share a name; the address is what a deploy sends, so that is the row.
const sameRepo = (a, b) => a.name === b.name && a.repository === b.repository;
const whoNames = "A cluster admin names the teams of a repository in ploceus-catalog, or an organisation in the values of the chart. An admin of the team can choose others on the page of the teams.";
// An address of a repository as a link to the page writes it, and as two of them are compared: the host, and at
// github.com the path, count in any case.
const bare = address => (address || "").replace(/^https?:\/\//i, "").replace(/\/+$/, "").replace(/\.git$/i, "");
function written(address) {
  const [host, ...path] = bare(address).split("/"), at = host.toLowerCase(), rest = path.join("/");
  return at && rest ? `${at}/${at === "github.com" ? rest.toLowerCase() : rest}` : "";
}
// Markdown ends an address at a bracket that "encodeURIComponent" leaves.
const linkPart = part => encodeURIComponent(part).replace(/[()]/g, c => c === "(" ? "%28" : "%29");
const readmeLink = address => `[Open in Ploceus](${location.origin}${location.pathname}#/repo/${bare(address).split("/").map(linkPart).join("/")})`;
// Why nothing at all can be deployed here, said once above the list rather than at every row.
function nothingToDeploy(ns) {
  if (shut(ns)) return "It is closed.";
  if (!may(ns, "change")) return "You may only look here.";
  if (state.noDeploys) return deployAway(ns) + ".";
  if (!state.cluster) return "";
  if (!teamOf(ns)) return `The server deploys only into environments of a team, which ${ns} isn't. On your own machine: ploceus deploy <folder> -n ${ns}`;
  return state.items.some(i => !i.blocker && takes(ns, i)) ? ""
    : `No repository can be deployed here: the catalog has none ready for team ${teamOf(ns)}. ${whoNames}`;
}
// The panel keeps the environment it was opened for: what comes on screen meanwhile changes nothing of what is sent.
let workspace = null; // of the panel that stands: its environment, the row that is open, and what to draw again
function openWorkspace(ns, repo = "", ref = "", address) {
  workspace = { ns, repo, ref, address }; // address: which of two with one name, where the opener knows
  openPanel("workspace");
  // A row that "Deploy again" opens is brought into sight and has the focus, also when the catalog only brings it later.
  if (repo) workspace.wanted?.();
}
// "Sleep now" is for what is awake and wanted.
const sleepsNow = ns => works(ns) && state.view.workloads.some(w => ["Deployment", "StatefulSet"].includes(w.kind) && !w.asleep && w.wanted > 0);
const actionTitles = { sleep: "Sleep settings", share: "Share", clean: "Redeploy", delete: "Delete environment" };
// What who looks may do to an environment, as the row of the panel offers it. teams: the answer of "teams"; anything
// else while it isn't read or can't be, and then "Share" stands, so that its form can say why.
function actionsOf(ns, teams) {
  const info = state.envs.find(e => e.name === ns) || {}, own = may(ns, "own");
  const somebody = () => !Array.isArray(teams) || teams.find(t => t.name === info.team)?.members?.some(m => !m.blocked && m.key !== info.person);
  return ["sleep", // whoever sees an environment may read when it sleeps
    state.cluster && own && info.team && info.person && (info.shared?.length || somebody()) && "share",
    state.cluster && own && !info.cleanup && "clean",
    own && "delete"].filter(Boolean);
}
// A poll draws the list anew only when what decides about the buttons did; the open row and what was typed in it stay.
const workspaceStamp = () => JSON.stringify([works(workspace.ns), shut(workspace.ns), state.noDeploys, teamOf(workspace.ns)]);
function drawWorkspace() {
  if (!workspace || $("drawer").dataset.panel !== "workspace") return;
  workspace.actions();
  const stamp = workspaceStamp();
  if (stamp === workspace.stamp) return;
  workspace.stamp = stamp;
  workspace.draw();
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
      if (e.written) { // saved before the rest failed
        shown = own = e.written;
        for (const beside of present) beside.textContent = "";
      }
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
    if (!save) return;
    submit.disabled = true;
    await attempt(seen => save(typed(), seen));
    submit.disabled = false;
  } }, ...about, ...fields.map((f, i) => el("label", {}, f.label, inputs[i], ...(f.note ? [f.note] : []), present[i])), ...below, said, el("div", { className: "foot" }, ...buttons, save && submit));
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
// A window about one environment: it stands at once and says what it waits for. What answers after it was closed, or
// after another one took its place, changes no window: only a refusal shows, in the bar of errors.
function envDialog(title, reading, form) {
  const body = el("div", { className: "values" }, el("p", { className: "soft", role: "status", textContent: reading }),
    el("div", { className: "foot" }, button("Close", "", () => $("dialog").close())));
  const frame = el("div", { className: "window" }, el("h2", { textContent: title }), body);
  const stands = () => $("dialog").open && $("dialog").children[0] === frame;
  $("dialog").replaceChildren(frame);
  $("dialog").addEventListener("close", closeMenu, { once: true }); // a list left open would hold the poll still
  $("dialog").showModal();
  form({ stands, close: () => { if (stands()) $("dialog").close(); } }).then(node => {
    if (!stands()) return;
    body.replaceChildren(node);
    node.leave.focus({ preventScroll: true });
  }).catch(fail);
}
const sleepDialog = (ns, unsaved) => envDialog(`Sleep settings of ${ns}`, "Reading what holds now.", at => sleepForm(ns, at, unsaved));
const shareDialog = (ns, learned = () => {}, answered, reopen, why) =>
  envDialog(`Share ${ns}`, "Reading who is in the team.", at => shareForm(ns, { ...at, learned, answered, reopen, why }));
// "Sleep now" is a button of its own; "Save" sends only what changed, as setting times counts as use. Who may set
// nothing reads the same fields.
async function sleepForm(ns, { stands, close }, unsaved = {}) {
  const info = state.envs.find(e => e.name === ns) || {}, sets = may(ns, "times"), server = state.cluster && sets && info.times;
  const done = async () => { close(); await refresh().catch(fail); };
  const refused = el("p", { className: "why", role: "alert", hidden: true });
  // A button that changes something at once; a refusal stays in the window.
  const now = (text, action, then, props) => button(text, "", async e => {
    const pressed = e.currentTarget;
    pressed.disabled = true;
    refused.hidden = true;
    try { await act(ns, { action }); } catch (x) {
      pressed.disabled = false;
      if (!stands()) return fail(x);
      return Object.assign(refused, { textContent: x.message, hidden: false });
    }
    await then();
  }, props);
  const sleep = sleepsNow(ns) && now("Sleep now", "sleep", done, { className: "first" });
  const extend = info.cantExpire && !info.noExtend && !info.deleteAt && may(ns, "change") &&
    now("Extend", "extend", async () => {
      await refresh().catch(fail);
      // The window is drawn anew: what was typed and not saved goes along.
      if (stands()) sleepDialog(ns, Object.fromEntries(Object.entries(form.typed()).filter(([name, value]) => value !== String(shown[name] ?? ""))));
    }, { "aria-label": "Extend " + ns });
  let policy = server?.policy, most = "";
  if (server && info.team) {
    try {
      const limits = (await api("teams")).find(t => t.name === info.team)?.limits || {};
      const allows = [limits.sleepAfter && `sleep after ${limits.sleepAfter}`, limits.deleteAfter && `delete after ${limits.deleteAfter}`].filter(Boolean);
      most = limits.why ? `Nothing new in team ${info.team}: ${limits.why}.` : limits.unreadable ? `The limits of team ${info.team} can't be read.` : allows.length ? `Team ${info.team} allows at most: ${allows.join(" and ")}.${isAdmin() ? " A global admin may go above that." : ""}` : `Team ${info.team} has no limit on time.`;
    } catch (e) { most = `What team ${info.team} allows can't be read: ${e.message}`; }
  }
  let persistent = !!info.persistent; // as the form last showed or said it
  const kept = !info.persistent && !!info.noKeep;
  const box = el("input", { type: "checkbox", name: "persistent", checked: !!info.persistent, disabled: !sets || kept });
  const check = el("label", { className: "check" }, box, el("span", {}, el("b", { textContent: "Persistent" }),
    el("span", { className: "soft", textContent: " Never sleeps and is never deleted by itself." }),
    kept ? el("span", { className: "soft", textContent: " The limit of the team doesn't allow it." }) : ""));
  const then = el("p", { className: "soft", role: "status" });
  const say = values => { if (server) then.textContent = box.checked ? "" : earliest(values.sleepAfter || policy.sleepAfter || "", values.deleteAfter || policy.deleteAfter || ""); };
  const follows = () => `Empty follows the policy: sleep after ${policy.sleepAfter}, delete after ${policy.deleteAfter}.`;
  const followed = server && el("p", { className: "soft", textContent: follows() });
  const hint = name => server && policy[name] ? `${policy[name]}, by the policy` : "";
  const fields = [{ name: "sleepAfter", label: "Sleep after, without use", empty: "as the policy says" }, { name: "deleteAfter", label: "Delete after, asleep", empty: "as the policy says" }]
    .map(f => ({ ...f, hint: hint(f.name) }));
  const shown = server ? server.own : { sleepAfter: info.sleepAfter, deleteAfter: info.deleteAfter };
  // What holds now stands in the fields; in words only where they can't show it.
  const unshown = !info.cantExpire && fields.some(f => !shown[f.name] && !f.hint) && lifetime(info);
  const only = !state.cluster ? "The policy says this: ploceus policy set." : sets ? "" : info.team ? "Only an admin of the team can change this." : "Only a global admin can change this.";
  const leave = button(sets ? "Cancel" : "Close", "", close);
  const form = valueForm({ fields, shown, typing: say, buttons: [sleep, leave].filter(Boolean),
    about: [info.cantExpire && el("div", { className: "why stuck" }, el("p", { textContent: `Can't expire: ${info.cantExpire}.` }), extend || ""),
      unshown && el("p", { className: "soft", textContent: unshown })].filter(Boolean),
    below: [check, only && el("p", { className: "soft", textContent: only }),
      ...server ? [then, followed, el("p", { className: "soft", textContent: `${most} ${periods} Saving counts as use: its idle time starts again.${info.persistent ? " It is persistent, so these count once it isn't." : ""}`.trim() })] : [],
      refused].filter(Boolean),
    read: async () => {
      if (!server) return shown;
      const times = (await api("environments")).find(e => e.name === ns)?.times;
      if (!times) throw new Error(`the times of ${ns} aren't yours to set any more`);
      policy = times.policy;
      followed.textContent = follows();
      for (const input of form.inputs) input.placeholder = hint(input.name);
      say(form.typed());
      return times.own;
    },
    save: sets && (async (values, seen) => {
      const changed = !!server && fields.some(f => values[f.name] !== String(seen[f.name] ?? ""));
      try {
        // A poll draws no open form anew, so the box is compared with what holds now, not with what it was opened with.
        const holds = (await api("environments")).find(e => e.name === ns);
        if (holds && !!holds.persistent !== persistent) {
          persistent = !!holds.persistent;
          throw new Error(`Nothing was saved: it ${persistent ? "was made persistent" : "isn't persistent any more"} meanwhile. Another "Save" ${box.checked ? "makes it persistent" : "makes it not persistent"}, as the box says.`);
        }
        if (box.checked) {
          if (!persistent) await act(ns, { action: "persist" });
        } else {
          // The times first: it never sleeps by the old ones in between.
          if (changed) await act(ns, { action: "times", ...filled(values), shown: seen });
          if (persistent) try { await act(ns, { action: "unpersist" }); } catch (e) {
            if (!changed) throw e;
            throw Object.assign(new Error(`The times are saved. It is still persistent: ${e.message.replace(/\.$/, "")}.`), { written: values });
          }
        }
      } catch (e) {
        if (!stands()) fail(e);
        throw e;
      }
      await done();
    }),
  });
  for (const input of form.inputs) input.value = unsaved[input.name] ?? input.value;
  const lock = () => {
    for (const input of form.inputs) input.disabled = !server || box.checked;
    say(form.typed());
  };
  box.onchange = lock;
  lock();
  form.node.leave = leave;
  return form.node;
}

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
function stopRunDialog(ns, run) {
  dialog("Stop this run?", ["Stop", "danger", "Keep going"], () => act(ns, { action: "stop", run: run.id }),
    el("p", { textContent: run.command || run.id }),
    el("p", { textContent: "What it wrote so far stays in the log as long as its pod is there." }));
}
function deleteDialog(ns) {
  const typed = el("input", { autocomplete: "off", required: true });
  dialog(`Delete environment ${ns}?`, ["Delete", "danger"], async () => { await act(ns, { action: "delete", confirm: typed.value }); location.hash = "#/"; },
    el("p", { textContent: "Removes every repo and volume in it. This can't be undone." }), el("label", {}, `Type ${ns} to confirm`, typed));
}
const again = names => names.length ? el("p", { textContent: `Deploy again afterwards: ${names.join(", ")}.` }) : "";
// From an answer about other environments than the one on the page: its repositories are read first.
// stands: whether the window that asked is still there. A later one is left alone, also by a failure.
// back: what stood there, which returns when the window of "Redeploy" closes, however it does, with why it was refused:
// a window covers the bar of errors.
const cleanUpOf = async (ns, stands = () => true, back) => {
  fail(null);
  let view, unread;
  try { view = await api(nsPath(ns)); } catch (e) { unread = e.message; }
  if (!stands()) return;
  let refused;
  // The branch is chosen: who could change this environment can have left a commit on record that nobody trusts.
  const drawn = cleanDialog(ns, view || null, e => { refused = e.message; }, true, unread, false);
  if (back) $("dialog").addEventListener("close", () => back(refused), { once: true });
  await drawn;
};
// A commit and not a branch: the record keeps a commit that was asked for as its ref.
const isCommit = r => /^[0-9a-f]{4,64}$/.test(r.ref) && !!r.commit?.startsWith(r.ref);
const wholeCommit = /^([0-9a-f]{40}|[0-9a-f]{64})$/;
// What the server takes as a ref; one that it refuses would stop the whole request.
const serverRef = ref => /^[A-Za-z0-9][A-Za-z0-9._\/+#@-]{0,199}$/.test(ref) && !ref.includes("..") && !ref.includes("//") && !ref.endsWith(".lock");
// What of a repository that ran can be deployed again: with its item of the catalog and the ref that is sent, or why not.
function redeployOf(ns, name, ran, items, branch) {
  const named = items.filter(i => i.name === name);
  if (!named.length) return null; // a name that a person may have forged: counted, never shown
  const item = named.find(i => takes(ns, i));
  const no = why => ({ name, ran, item, why });
  if (!ran.ref) return no("a working copy: deploy it from the laptop again");
  if (!item) return no("the catalog doesn't give it to this team");
  if (item.blocker) return no(item.blocker);
  const ref = !branch ? (wholeCommit.test(ran.commit) ? ran.commit : "") : isCommit(ran) ? item.branch : ran.ref;
  if (!ref) return no(branch ? "the catalog names no branch for it" : "no whole commit is on record");
  if (!serverRef(ref)) return no("the server takes no branch or commit like this");
  return { name, ran, item, ref };
}
// "Redeploy": what to deploy again, and then the name to type, in one window. view: what the environment holds; null:
// it couldn't be read, with why in unread. panel: the window stands over the panel "Workspace" of this environment, so
// the panel goes with the window once the server took the request; a window that "Share" opened over its answer keeps
// that answer, and so keeps the panel.
function cleanDialog(ns, view = state.view, heard, branch = false, unread = "", panel = true) {
  const form = el("form"), list = el("div", { className: "values" }), ticks = new Map();
  const line = (text, props = {}) => el("p", { textContent: text, ...props });
  const next = el("button", { type: "submit", className: "primary", textContent: "Next", disabled: true });
  const cancel = () => button("Cancel", "", () => $("dialog").close());
  let items = [], organisations = [], cannot = "", chosen = null, without = [];
  const stands = () => $("dialog").open && $("dialog").children[0] === form;
  const rows = () => Object.entries(view?.repos || {}).sort(([a], [b]) => a < b ? -1 : 1)
    .map(([name, ran]) => redeployOf(ns, name, ran, items, branch));
  const draw = () => {
    if (cannot) return list.replaceChildren(line(cannot, { className: "why" }));
    const all = rows(), others = all.filter(r => !r).length;
    const problems = organisations.filter(o => o.problem).map(o => o.problem);
    list.replaceChildren(...all.filter(Boolean).map(r => {
      const box = el("input", { type: "checkbox", name: r.name, checked: !r.why && ticks.get(r.name) !== false, disabled: !!r.why,
        onchange: () => ticks.set(r.name, box.checked) });
      const about = [r.item?.repository, r.ran.ref || "working copy", r.ran.commit?.slice(0, 7)].filter(Boolean).join(" \u00b7 ");
      return el("label", { className: "check" }, box, el("span", {}, el("b", { textContent: r.name }), el("span", { className: "soft", textContent: " " + about }),
        r.why ? el("span", { className: "soft", textContent: ". Not deployed again: " + r.why }) : ""));
    }), !all.length ? line("No repository is on record here, so none is deployed again.") : "",
    others ? line(problems.length ? `${others} that ran can't be told: an organisation couldn't be read. ${problems.join(". ")}`
      : `${others} that ran ${others > 1 ? "aren't" : "isn't"} in the catalog and ${others > 1 ? "aren't" : "isn't"} deployed again.`) : "");
  };
  const choice = (value, label) => {
    const box = el("input", { type: "radio", name: "version", checked: branch === value, onchange: () => { branch = value; draw(); } });
    return el("label", { className: "check" }, box, el("span", { textContent: label }));
  };
  const confirm = () => {
    const all = rows().filter(Boolean);
    chosen = cannot ? [] : all.filter(r => !r.why && ticks.get(r.name) !== false);
    const names = new Set(chosen.map(r => r.name));
    without = Object.keys(view?.repos || {}).filter(n => !names.has(n)).sort();
    const shown = known(without), hidden = without.length - shown.length;
    const typed = el("input", { autocomplete: "off", required: true });
    form.replaceChildren(el("h2", { textContent: `Redeploy ${ns}?` }),
      line(`Everything in ${ns} stops, and all keys of before end. Volumes stay, except those of runs.`),
      line(chosen.length ? `Deployed again once it is clean: ${chosen.map(r => `${r.name} (${r.ref})`).join(", ")}.` : "Nothing is deployed again."),
      without.length ? line(`Not deployed again: ${[...shown, hidden ? `${hidden} that the catalog doesn't show` : ""].filter(Boolean).join(", ")}.`) : "",
      chosen.length ? line("Keep this page in sight until it is clean, then it goes on by itself; or press \"Go on\" later.", { className: "soft" }) : "",
      el("label", {}, `Type ${ns} to confirm`, typed),
      el("div", { className: "foot" }, cancel(), el("button", { type: "submit", className: "danger", textContent: "Redeploy" })));
    form.typed = typed;
  };
  form.onsubmit = guarded(async () => {
    if (!chosen) return confirm();
    const deploy = chosen.map(r => ({ repo: r.name, ref: r.ref, ...(r.item.repository && { repository: r.item.repository }) }));
    const again = deploy.length ? { deploy } : {};
    const answer = await act(ns, { action: "clean", confirm: form.typed.value, ...again }).catch(e => { heard?.(e); throw e; });
    if (answer?.noted) going.add(ns);
    // The first list counts: whoever chose another hears it before the window goes.
    if (deploy.length && !answer?.noted) {
      form.replaceChildren(el("h2", { textContent: `Redeploy ${ns}?` }), line(answer?.output || "Your list wasn't taken."),
        el("div", { className: "foot" }, button("Close", "", () => $("dialog").close())));
    } else {
      $("dialog").close();
      // What the page says of the clean-up stands under the panel, so the panel of the environment closes with the window.
      if (panel && workspace?.ns === ns && $("drawer").dataset.panel === "workspace") { closePanel(); $("workspace")?.focus(); }
    }
    await refresh().catch(fail);
  });
  form.replaceChildren(el("h2", { textContent: `Redeploy ${ns}?` }),
    line(`Everything in ${ns} stops, and all keys of before end. Volumes stay, except those of runs. Then it opens, and the repositories that you tick are deployed again.`),
    line("Its Services, network policies, ConfigMaps and Secrets stay too. Who doesn't trust those makes a new environment."),
    choice(false, "The same commit"), choice(true, "The branch as it is now"),
    line("Somebody you don't trust could change this environment? Take the branch. After the same commit, \"Deploy again\" fills in that commit.", { className: "soft" }),
    list, el("div", { className: "foot" }, cancel(), next));
  list.replaceChildren(line("Reading what can be deployed again.", { className: "soft" }));
  $("dialog").replaceChildren(form);
  $("dialog").showModal();
  const read = async () => {
    if (state.noDeploys) cannot = "Deploys can't be started here, so nothing is deployed again.";
    else if (!view) cannot = `What ran here can't be read, so nothing is deployed again: ${unread}`;
    else {
      try {
        [items, organisations] = await Promise.all([api("catalog"), api("catalog/organisations")]);
      } catch (e) {
        cannot = `The catalog can't be read, so nothing is deployed again: ${e.message}`;
      }
    }
    if (!stands()) return;
    draw();
    next.disabled = false;
  };
  return read();
}
// It names what is there now, so it reads that first; what can't be read it says.
const giveDialog = guarded(async ns => {
  const teams = await api("teams");
  let view, unread;
  try { view = await api(nsPath(ns)); } catch (e) { unread = e.message; }
  const info = state.envs.find(e => e.name === ns);
  // Who has it in that team isn't offered: that is "Redeploy".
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
    line(`Volumes stay with what is in them, except those of runs, and the new owner can read that${volumes.length ? `: ${named(volumes)}` : ""}.`),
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
function toldBox(lines, stands, back) { // lines.well: nothing in it went wrong or is left to do
  const row = ns => el("div", { className: "item" }, el("b", { textContent: ns }),
    may(ns, "own") && el("div", { className: "buttons" }, button("Redeploy", "", () => cleanUpOf(ns, stands, back), { "aria-label": "Redeploy " + ns })));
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
  return el("p", { textContent: names.length ? `Cleaned up at once, with everything that runs there: ${names.join(", ")}. Volumes stay, except those of runs. What the server can't tell for sure it leaves running, and the answer names it.` : `This page knows of no environment of ${you ? "yours" : "theirs"} that would be cleaned up.` });
}
// The window "Share": who may change it besides its owner and the team admins. What taking that back
// doesn't reach stays in the form.
async function shareForm(ns, { stands, close, learned, answered, reopen, why: notDone }) {
  const node = el("div", { className: "values" });
  const leave = node.leave = button("Close", "", close), foot = el("div", { className: "foot" }, leave);
  const refused = el("p", { className: "why", role: "alert", hidden: !notDone, textContent: notDone || "" });
  let chosen;
  // A change the server refused stays in the form with what was chosen.
  const change = async (pressed, body) => {
    pressed.disabled = true;
    refused.hidden = true;
    try {
      return await act(ns, body);
    } catch (e) {
      pressed.disabled = false;
      if (stands()) Object.assign(refused, { textContent: e.message, hidden: false });
      else fail(e);
    }
  };
  const draw = async () => {
    const said = answered && toldBox(answered, stands, reopen && (why => reopen(answered, why)));
    let envs, teams;
    try { envs = await api("environments"); teams = await api("teams"); } catch (e) {
      learned(e);
      return node.replaceChildren(...[said, el("p", { className: "why", role: "alert", textContent: `Who it is shared with can't be read: ${e.message}` }), foot].filter(Boolean));
    }
    const info = envs.find(e => e.name === ns), why = !info ? `${ns} isn't there any more.` : !info.team ? `${ns} belongs to nobody, so it can't be shared.` : "";
    learned(teams);
    if (why) return node.replaceChildren(...[said, el("p", { textContent: why }), foot].filter(Boolean));
    const shared = info.shared || [];
    const others = (teams.find(t => t.name === info.team)?.members || []).filter(m => !m.blocked && m.key !== info.person && !shared.some(s => s.key === m.key));
    const row = s => {
      const who = s.name || s.key, name = el("b", { dir: "auto", textContent: who });
      const item = el("div", { className: "item" });
      const takeBack = button("Take back", "", () => {
        const no = button("Cancel", "", () => { item.replaceChildren(name, el("div", { className: "buttons" }, takeBack)); takeBack.focus(); });
        const yes = button("Take back", "", async () => {
          const answer = await change(yes, { action: "unshare", person: s.key, login: s.name });
          if (!answer) return;
          answered = told(`${who} can't change ${ns} by this share any more.`, answer);
          if (stands()) {
            await draw();
            leave.focus({ preventScroll: true }); // the button that was pressed is drawn away
          }
          await refresh().catch(fail);
        }, { className: "danger" });
        item.replaceChildren(el("div", {}, el("b", { dir: "auto", textContent: `Take back ${who}?` }),
          el("span", { textContent: `They can't change ${ns} by this share any more. No environment is cleaned up: what they started there goes on.` })),
        el("div", { className: "buttons" }, no, yes));
        no.focus();
      }, { "aria-label": "Take back " + who });
      item.replaceChildren(name, el("div", { className: "buttons" }, takeBack));
      return item;
    };
    const choice = el("div", { className: "add" });
    const choose = () => {
      const pick = chooser({ label: "Share with", value: chosen, rows: others.map(m => ({ value: m.key, text: m.name })), onpick: key => { chosen = key; choose(); choice.querySelector(".choice").focus(); } });
      const share = button("Share", "", async () => {
        const m = others.find(o => o.key === chosen);
        if (!await change(share, { action: "share", person: m.key, login: m.name })) return;
        close();
        await refresh().catch(fail);
      }, { className: "primary" });
      choice.replaceChildren(el("span", { textContent: "Share with" }), pick, share);
    };
    if (!others.some(m => m.key === chosen)) chosen = others[0]?.key;
    if (others.length) choose();
    node.replaceChildren(...[el("p", { className: "soft", textContent: "Who it is shared with can change it as you can, but not delete it, share it or make it persistent." }),
      said, shared.length ? el("div", { className: "list" }, shared.map(row)) : el("p", { textContent: "It is shared with nobody." }),
      others.length ? choice : el("p", { textContent: "There is nobody else in the team to share it with." }), refused, foot].filter(Boolean));
  };
  await draw();
  return node;
}
const rule = { required: true, pattern: "[a-z0-9]([a-z0-9\\-]{0,38}[a-z0-9])?", title: "Lowercase letters, digits and hyphens", autocomplete: "off" };
// On the server an environment belongs to who signed in and to one of their teams; on a laptop its owner is typed.
async function newDialog(made = go) {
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
      made(name);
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
  if (!$("drawer").contains?.(document.activeElement)) opener = document.activeElement;
  $("drawer").dataset.panel = name;
  $("drawer").replaceChildren(...panels[name]());
  $("drawer").setAttribute("aria-label", $("drawer").querySelector("h1").textContent);
  $("drawer").scrollTop = 0;
  showPanel(name);
  (name === "workspace" && $("drawer").querySelector("input") || $("drawer")).focus({ preventScroll: true });
}
function closePanel() {
  if (!$("drawer").dataset.panel) return;
  delete $("drawer").dataset.panel;
  showPanel("");
  // What opened it can be drawn anew by now: the same one again, else "Workspace".
  const back = opener?.isConnected === false ? $(opener.id) || $("workspace") : opener;
  back?.focus?.({ preventScroll: true });
}
function showPanel(name) {
  document.body.classList.toggle("panel", !!name);
  $("drawer").inert = !name;
  $("app").inert = !!name;
  for (const b of document.querySelectorAll("[data-panel]")) if (b.tagName === "BUTTON") b.setAttribute("aria-expanded", String(b.dataset.panel === name));
}
const panelHead = title => el("div", { className: "top" }, el("h1", { textContent: title }), button("", "close", closePanel, { className: "round", "aria-label": "Close" }));
// The environment on screen: Admin and the question of a terminal have other things in their address.
const shownEnv = () => ["admin", "environments", "terminal", "repo"].includes(route().page) ? undefined : route().ns;
// Copies what "node" shows and says so on the button and in "said". Without a clipboard, over plain http, the text is selected.
async function copyText(text, node, at, said) {
  const words = at.words ??= at.textContent; // a second click reads "Copied" there
  let done = true;
  try { await navigator.clipboard.writeText(text); } catch { done = false; node.hidden = false; getSelection().selectAllChildren(node); }
  at.textContent = done ? "Copied" : "Selected";
  said.textContent = done ? "Copied" : "The browser gives no clipboard: the text is selected, copy it yourself.";
  setTimeout(() => { at.textContent = words; }, 1500);
}
const panels = {
  workspace() {
    // What the server answers comes later, when "workspace" can be nothing or that of another panel: this one holds its own.
    const mine = workspace, ns = mine.ns;
    const stands = () => workspace === mine && $("drawer").dataset.panel === "workspace";
    const list = el("div", { className: "list" }), count = el("p", { className: "soft" }), organisations = el("div", { className: "orgs" }), none = el("p", { className: "why", hidden: true });
    let query = "", open = null; // open: the one row that stands open, with its field and what the server said of a refusal
    let asked = []; // the repositories whose deploy is on its way: a row that is drawn anew offers no second one
    const onItsWay = i => asked.some(a => sameRepo(a, i));
    // The row of actions; each of them opens a window.
    const bar = el("div", { className: "actions", role: "group", "aria-label": "Environment actions", tabIndex: -1 });
    let teams, offered = "";
    const drawBar = () => {
      const can = actionsOf(ns, teams);
      if (can.join() === offered) return;
      offered = can.join();
      const was = held(bar);
      bar.replaceChildren(...can.map(a => button(actionTitles[a], a === "share" ? "share" : "", () => press(a),
        { "data-action": a, ...((a === "clean" || a === "delete") && { className: "danger" }) })));
      focusAgain(bar, was);
    };
    const focusAction = a => ([...bar.children].find(b => b.getAttribute("data-action") === a) || $("drawer")).focus({ preventScroll: true });
    const press = (action, answered, why) => {
      // A closed window gives the focus back to its button, which a click doesn't give it in every browser.
      focusAction(action);
      $("dialog").addEventListener("close", () => { if (stands()) focusAction(action); }, { once: true });
      // "Redeploy" replaces the window "Share", which comes back with what it told. Not over the page that asks to sign in.
      if (action === "share") return shareDialog(ns, learned, answered, (told, why) => { if (!state.signedOut && stands()) press("share", told, why); }, why);
      ({ sleep: sleepDialog, clean: cleanDialog, delete: deleteDialog })[action](ns);
    };
    mine.actions = drawBar;
    const learned = answer => { teams = answer; if (stands()) drawBar(); };
    // The version: at rest a button with the branch and a pencil, and the same place while it is typed in. What this
    // person last deployed of this repository is kept in this browser, under a key that names who, what and where.
    const versionOf = i => i.name === mine.repo ? mine.ref : ""; // "Deploy again" names a version of its own repository only
    const main = i => i.branch || ""; // without one the repository's own default branch decides, so nothing is named
    const says = v => v || "default branch";
    const aRef = /^(?!-)[^\s\p{Cc}]{1,200}$/u; // the store isn't ours; git takes more names than a catalog, such as HEAD~1
    const keyOf = i => "branch:" + JSON.stringify([state.me?.login || "", i.name, i.repository || ""]); // one person, one repository
    const lastOf = i => {
      try { const raw = localStorage.getItem(keyOf(i)); return typeof raw === "string" && aRef.test(raw) ? raw : "" } catch { return "" } // blocked, or something else: the main branch
    };
    const keep = (i, ref) => { try { localStorage.setItem(keyOf(i), ref) } catch {} }; // a store that is full or blocked holds nobody up
    const filled = i => versionOf(i) || lastOf(i) || main(i); // "Deploy again", else what went last, else the branch of the catalog
    const wantsMain = i => open.value.trim() !== main(i);
    // At rest: the branch cut off with an ellipsis and whole in its title, with a pencil to change it.
    const atRest = i => el("button", { type: "button", className: "branch", title: says(open.rest), "aria-label": `Branch or commit, ${says(open.rest)}, change`,
      onclick: () => { open.editing = true; open.value = open.rest; open.at = null; draw(); open.at?.focus({ preventScroll: true }); open.at?.select?.() } },
      el("span", { textContent: says(open.rest) }), icon("pencil"));
    const inField = i => el("input", { "aria-label": "Branch or commit", value: open.value, placeholder: says(main(i)), autocomplete: "off", spellcheck: false,
      oninput: e => { open.value = e.target.value; if (open.main) open.main.hidden = !wantsMain(i) } }); // the field stays a field when the focus leaves it
    // Back to the branch of the catalog, or to none; only while something else stands here, in the field by what is typed.
    const toMain = i => el("button", { type: "button", textContent: says(main(i)), title: says(main(i)), "aria-label": main(i) ? "Use " + main(i) : "Use the default branch", hidden: !wantsMain(i),
      onclick: () => { open.rest = open.value = main(i); open.editing = false; open.at = null; draw(); open.at?.focus({ preventScroll: true }) } });
    const choose = i => {
      open = { item: i, at: null, main: null, said: el("p", { className: "why", role: "alert", hidden: true }), rest: filled(i), value: "", editing: false };
      open.value = open.rest;
      draw();
      mine.wanted = () => { open?.at?.closest(".item")?.scrollIntoView?.({ block: "nearest" }); open?.at?.focus({ preventScroll: true }) };
    };
    // Escape in the field puts back what stood at rest and is used up: the panel stays open for the next one.
    mine.escape = () => {
      if (!stands() || !open?.editing) return false;
      open.editing = false; open.value = open.rest; open.at = null;
      draw();
      open.at?.focus({ preventScroll: true });
      return true;
    };
    // "Deploy again" names a row before the catalog is read: it opens when the answer brings it, unless another was chosen.
    const wanted = () => {
      if (!mine.repo || open) return false;
      const i = state.items.find(x => x.name === mine.repo && (mine.address === undefined || x.repository === mine.address) && takesHere(ns, x));
      if (i) choose(i);
      return !!i;
    };
    const copied = el("p", { className: "soft", role: "status" });
    // Only on the server: a link to the page of your own machine leads nobody else anywhere.
    const copyLink = i => {
      if (!state.cluster || !written(i.repository)) return "";
      copied.textContent = "";
      const shownText = el("pre", { hidden: true }); // shows the link where the browser gives no clipboard, to be selected
      const at = button("Copy link", "", () => {
        shownText.textContent = readmeLink(i.repository);
        return copyText(shownText.textContent, shownText, at, copied);
      }, { title: "Markdown for the README of this repository", "aria-label": "Copy link for " + i.name });
      return el("div", {}, at, shownText, copied);
    };
    // Choosing a row is what opens it: the version comes into sight and has the focus, as it does for "Deploy again".
    const deploy = i => button("Deploy", "", () => { choose(i); mine.wanted(); }, { "aria-label": "Deploy " + i.name, disabled: onItsWay(i) });
    const row = i => {
      const shown = open && sameRepo(open.item, i);
      if (shown) { open.at = open.editing ? inField(i) : atRest(i); open.main = toMain(i); }
      return el("div", { className: "item" + (i.blocker ? " off" : "") + (shown ? " open" : "") },
        el("div", {}, el("b", { textContent: i.name }), i.description && el("span", { textContent: i.description }), i.blocker && el("span", { textContent: i.blocker }),
          ...[state.me?.admin && i.teams && "Teams: " + i.teams.join(", "), i.needs.length && "Infra: " + i.needs.join(", "), state.cluster && i.repository, i.branch && "Branch: " + i.branch,
            state.cluster && !!teamOf(ns) && !takes(ns, i) && `Not for team ${teamOf(ns)}.`].filter(Boolean).map(t => el("span", { textContent: t }))),
        shown ? el("form", { className: "chosen", onsubmit: send }, el("div", { className: "version" }, el("label", {}, "Branch or commit", open.at), open.main),
          i.needs.length ? el("p", { className: "soft", textContent: "Prepared first: " + i.needs.join(", ") + (i.version ? ` (${i.version})` : "") }) : "", open.said, copyLink(i),
          el("div", { className: "buttons" }, button("Cancel", "", () => { open = null; mine.repo = ""; mine.wanted = null; draw(); }), // a catalog that comes later opens no row the user just closed
          el("button", { type: "submit", className: "primary", textContent: "Deploy", disabled: onItsWay(i) })))
          : takesHere(ns, i) && deploy(i));
    };
    const send = async event => {
      event.preventDefault();
      // While the server answers, the row can be closed, another one chosen, or the panel gone.
      const sent = open, i = sent.item, submit = event.currentTarget.querySelector("button[type=submit]");
      if (onItsWay(i)) return;
      asked.push(i);
      fail(null);
      Object.assign(sent.said, { textContent: "", hidden: true });
      submit.disabled = true; // no second one while the first is on its way
      const ref = sent.value.trim() || main(i) || undefined; // emptied means the branch of the catalog; where there is none, no ref is sent
      try {
        // The address the row showed: the server refuses when the name is another repository by now.
        const repository = (state.cluster && i.repository) || undefined; // left out where there is none
        await act(ns, { action: "deploy", repo: i.name, ref, repository });
      } catch (e) {
        asked = asked.filter(a => a !== i);
        submit.disabled = false;
        if (stands()) draw(); // the button that stands now works again
        // What was typed stays in the row, and so does why the server said no; without the row the bar of errors says it.
        if (stands() && list.contains(sent.said)) Object.assign(sent.said, { textContent: e.message, hidden: false });
        else fail(e);
        return;
      }
      keep(i, ref || ""); // what the server took is what the next row fills in, also that nothing was named; what it refused isn't kept
      // Who closed the panel, or has that of another environment open by now, is not taken away from there.
      if (stands()) {
        state.tab = "logs";
        closePanel();
        go(ns, "env/" + i.name);
      }
      asked = asked.filter(a => a !== i);
      await refresh().catch(fail);
    };
    const draw = () => {
      const hits = state.items.filter(i => (i.name + " " + i.description + " " + i.needs.join(" ")).toLowerCase().includes(query));
      // A row that can't be deployed here any more — the environment closed, its team went — loses its open form.
      const found = open && hits.find(i => sameRepo(open.item, i));
      if (found && !takesHere(ns, found)) open = null;
      count.textContent = `${hits.length} of ${state.items.length} repositories` + (state.cluster ? "" : `, ${hits.filter(i => !i.blocker).length} ready to deploy`);
      const why = nothingToDeploy(ns);
      Object.assign(none, { textContent: why, hidden: !why });
      if (state.cluster) {
        const some = (state.organisations || []).map(o => el("p", { className: "soft", textContent: organisationSays(o) }));
        organisations.hidden = !some.length; // nothing where there is no organisation to say of
        organisations.replaceChildren(...some);
      }
      const was = held(list); // the list is drawn anew in place: who stands in it, and the row that is open, stay
      list.replaceChildren(...hits.map(row));
      focusAgain(list, was);
    };
    const away = state.cluster && el("p", { className: "soft", textContent: `An admin lists these in the ConfigMap ploceus-catalog, or names an organisation in the values of the chart, whose public repositories every team can deploy unless its admin chose others.${state.noDeploys ? " " + deployAway(ns) : ""}` });
    const rest = el("div", { className: "deploys" }, ...[el("h2", { textContent: "Deploy a repo" }), none, searchBox("Search repos", text => { query = text; draw(); }), count, list,
      state.cluster && organisations, away].filter(Boolean));
    drawBar();
    if (state.cluster && teamOf(ns) && may(ns, "own")) api("teams").then(learned, learned);
    mine.draw = draw;
    mine.stamp = workspaceStamp(); // the first poll that changes nothing draws nothing anew
    wanted();
    draw();
    readAgain(() => {
      const opened = wanted();
      draw();
      if (opened && stands()) mine.wanted(); // as for one that opens at once: in sight, with the focus
    });
    return [panelHead(`Workspace: ${ns}`), bar, rest];
  },
  connect() {
    const said = el("p", { className: "soft", role: "status" });
    const guide = el("a", { target: "_blank", rel: "noopener", textContent: "Guide" });
    const setup = el("div", { className: "setup" }), rows = el("div", { tabIndex: -1 }), about = el("p", { className: "soft" });
    const box = el("input", { type: "checkbox", checked: readOnly, "aria-label": "Read only", onchange: e => { readOnly = e.target.checked; draw(); } });
    const check = el("label", { className: "check" }, box, "Read only");
    const pane = el("div", { id: "connectpane", role: "tabpanel" }, about, check, rows);
    const tabs = connectTabs.map(t => button(t.title, "", () => choose(t), { role: "tab", id: "tab-" + t.id, "aria-controls": "connectpane" }));
    const choose = tab => {
      connectTab = tab.id;
      said.textContent = "";
      draw();
    };
    const move = e => {
      const at = connectTabs.findIndex(t => t.id === connectTab), n = connectTabs.length;
      const to = { ArrowLeft: at + n - 1, ArrowRight: at + 1, Home: 0, End: n - 1 }[e.key];
      if (to === undefined) return;
      e.preventDefault();
      choose(connectTabs[to % n]);
      tabs[to % n].focus();
    };
    // Each command stays in its node while the same ones are there: a selection and the focus outlive a poll.
    const fill = (at, list, numbered) => {
      const shape = JSON.stringify(list.map(r => [r.title, !!r.command]));
      if (at.shape !== shape) {
        const was = held(at);
        at.shape = shape;
        at.parts = list.map((r, i) => {
          const note = el("p", { className: "soft" }), pre = r.command ? el("pre") : null;
          const copy = pre && button("Copy", "", () => copyText(pre.textContent, pre, copy, said), { "aria-label": "Copy: " + r.title });
          const link = r.link && el("a", { href: r.link[1], target: "_blank", rel: "noopener", textContent: r.link[0] });
          const head = el("div", { className: "want" }, el("h3", { textContent: (numbered ? `${i + 1}. ` : "") + r.title }), copy);
          return { note, pre, node: el("div", { className: "cmd" }, ...[head, note, link, pre].filter(Boolean)) };
        });
        at.replaceChildren(...at.parts.map(p => p.node));
        focusAgain(at, was);
      }
      list.forEach((r, i) => {
        const { note, pre } = at.parts[i];
        if (note.textContent !== r.note) note.textContent = r.note;
        if (pre && pre.textContent !== r.command) pre.textContent = r.command;
      });
    };
    const steps = el("div", { tabIndex: -1 }); // takes the focus of a "Copy" that is gone
    setup.append(el("h2", { textContent: "Set up" }), steps);
    const draw = () => {
      const c = connectContext(), tab = connectTabs.find(t => t.id === connectTab);
      connectTabs.forEach((t, i) => { tabs[i].setAttribute("aria-selected", String(t === tab)); tabs[i].tabIndex = t === tab ? 0 : -1; });
      pane.setAttribute("aria-labelledby", "tab-" + tab.id);
      const first = commandsOf("setup", c);
      setup.hidden = !first.length;
      fill(steps, first, true);
      const text = tab.about?.(c) || "";
      about.hidden = !text;
      if (about.textContent !== text) about.textContent = text;
      check.hidden = !tab.readOnly;
      fill(rows, commandsOf(tab.id, c));
      guide.href = `${repository}/blob/main/docs/guide.md#${tab.guide}`;
    };
    connected = draw;
    draw();
    return [panelHead("Connect"), el("div", { className: "tabs", role: "tablist", "aria-label": "What to connect", onkeydown: move }, tabs), setup, pane, said, guide];
  },
};
/* "Connect": what runs on your own machine starts with a command, and the page only shows it. */
const repository = "https://github.com/vbrhino/ploceus";
// The tab and the box stay as they were chosen, while the page stands.
let connectTab = "machine", readOnly = false, connected = null; // connected: draws the panel that stands
function redrawConnect() { if ($("drawer").dataset.panel === "connect") connected(); }
// As "ploceus login" takes it: https, and http only on this machine.
const loginTakes = origin => /^https:|^http:\/\/(127\.0\.0\.1|localhost|[^/:]*\.localhost)(:\d+)?$/.test(origin);
function connectContext() {
  const ns = shownEnv(), env = state.envs.find(e => e.name === ns), server = !!state.cluster;
  // One that is made here has a person and a team; one of the command line has neither, and credentials of its own.
  const person = !env || !!env.team; // not env.person: only who owns it gets that
  const workload = ns && state.viewOf === ns && state.view?.workloads.find(w => w.repo && w.kind === "Deployment")?.name;
  const admin = server && !!isAdmin();
  return { server, person, admin, ns, at: ns || "<namespace>", workload: workload || "<workload>", mcp: readOnly ? ["mcp", "--read-only"] : ["mcp"] };
}
const connectTabs = [
  { id: "machine", title: "My machine", guide: "work-on-your-own-machine" },
  { id: "agent", title: "AI agent", guide: "coding-agents", readOnly: true,
    about: c => "The agent runs on your machine with your rights. It can look, explain, deploy, restart, wake and sleep, with \"Read only\" look alone; it makes and deletes no environment. Logs and output can hold text that tries to steer it, so let it ask before it deploys." +
      (c.admin ? " As a global admin it can't deploy to an environment of a person: your key never goes to the commands of a repository." : "") },
  { id: "ide", title: "IDE", guide: "from-an-ide" },
];
// A new command is a row here. where: "server" or "laptop"; who: whose the environment is, "person" or "command line";
// keyed: it runs the commands of the repository with your key, which a global admin's never is.
const connectCommands = [
  { tab: "setup", where: "server", title: "Get ploceus", note: () => "There is no release yet.", link: ["Build it yourself", `${repository}/blob/main/CONTRIBUTING.md#build-and-test`] },
  { tab: "setup", where: "server", who: "person", title: "Sign in",
    note: () => loginTakes(location.origin) ? "The commands below use the key of your sign-in, which may change what you may change on this page. Once in 12 hours."
      : "\"ploceus login\" doesn't take the address of this page: it takes https, and http only on your own machine.",
    command: () => loginTakes(location.origin) && `ploceus login ${location.origin}` },
  { tab: "setup", where: "server", who: "command line", title: "Credentials for this environment",
    note: () => "It was made from the command line, and deploy, connect and run use its credentials. This command writes them, for cluster admins: if it has times of its own, add them with --sleep-after and --delete-after, or it follows the policy again. <who> is the name on the label of the environment, not a login.",
    command: c => `ploceus env create ${c.at} --owner <who>` },
  { tab: "machine", title: "See what runs", note: () => "Every workload, its state and its address.", command: c => `ploceus status -n ${c.at}` },
  { tab: "machine", title: "Why something doesn't run", note: () => "The causes in order, what to do about each, and the telling lines of the log.", command: c => `ploceus explain -n ${c.at}` },
  { tab: "machine", title: "Services on localhost", note: () => "Every service gets its own port on your machine, and each address is printed. Sleeping services are woken and answer once they run; Ctrl-C ends it.", command: c => `ploceus connect -n ${c.at}` },
  { tab: "machine", title: "Run a service here", note: () => "It gets the variables it has in the environment, with localhost addresses.", command: c => `ploceus run ${c.workload} -n ${c.at} -- <command>` },
  { tab: "machine", title: "Run it in place of the one in the cluster", note: () => "Its traffic comes to your machine and it stops in the cluster until your command ends, so messages are handled once.", command: c => `ploceus run ${c.workload} --replace -n ${c.at} -- <command>` },
  { tab: "machine", title: "Deploy a repository", keyed: true,
    note: c => (state.noDeploys ? "Deploys can't be started from this page." : "The page deploys a branch or a commit of the catalog.") + " This sends the files as they are, also those that aren't committed." +
      (c.server && c.person ? " The commands of the repository get your key, for an hour." : ""),
    command: c => `ploceus deploy <folder> -n ${c.at}` },
  { tab: "machine", title: "Send your last commit", keyed: true, note: () => "Add --watch to send every new commit. Run it in the folder of the repo.", command: c => `ploceus push -n ${c.at}` },
  { tab: "ide", title: "Start a service from your IDE", note: () => "It writes the variables the service has in the environment, with localhost addresses, to that file, and connects until Ctrl-C. Start the program with them.",
    command: c => `ploceus run ${c.workload} -n ${c.at} --env-file .env` },
  { tab: "ide", title: "Debug it from your IDE", note: c => `In place of the one in the cluster too, but your IDE starts the program. End "ploceus connect" of ${c.at} first, and start it with the variables of that file when the command says so. To end, press Ctrl-C and stop the program yourself: Ploceus can't, and a program that still runs can reach the environment when you connect again.`,
    command: c => `ploceus run ${c.workload} --replace -n ${c.at} --env-file .env` },
  // Everything after "--" goes to the server, and without "--scope user" it holds only in the folder where it is typed.
  { tab: "agent", title: "Claude Code", note: () => "\"claude mcp get ploceus\" says whether it is connected.", command: c => `claude mcp add --scope user ploceus -- ploceus ${c.mcp.join(" ")}` },
  { tab: "agent", title: "Another agent", note: () => "Most take a configuration like this. /path/to/ploceus is the full path of the program.",
    command: c => JSON.stringify({ mcpServers: { ploceus: { command: "/path/to/ploceus", args: c.mcp } } }, null, 2) },
  { tab: "agent", title: "Try", note: () => "A question to ask it.", command: c => c.ns ? `Why doesn't ${c.ns} run?` : "Which environments are there?" },
];
function commandsOf(tab, c) {
  return connectCommands.filter(r => r.tab === tab && (!r.where || r.where === (c.server ? "server" : "laptop")) && (!r.who || r.who === (c.person ? "person" : "command line")))
    .map(r => r.keyed && c.person && c.admin
      ? { title: r.title, note: "As a global admin you can't do this from your machine, where the commands of the repository would get your key. Use \"Workspace\" on the page of the environment.", command: "" }
      : { title: r.title, link: r.link, note: r.note(c), command: r.command?.(c) || "" });
}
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
// How the copies of the backup stand, for one line at the name: asked at most once a minute, and beside the questions
// about who waits, so that a slow answer holds nothing up and a failed one changes nothing of what they say.
const copiesEvery = 60e3;
let copiesAt = 0;
async function copiesNews() {
  if (Date.now() - copiesAt < copiesEvery) return;
  copiesAt = Date.now();
  let trouble;
  try {
    ({ trouble } = await api("copies"));
  } catch { trouble = "How the copies of the backup stand can't be read"; } // the line of who asks stays, this one says it can't be read
  if (state.signedOut) return; // an answer that came after signing out brings no line back
  if ((state.copies || "") === (trouble || "")) return; // nothing to draw anew
  state.copies = trouble || "";
  drawWho();
}
async function requests() {
  if (!state.cluster || state.signedOut) return;
  const admin = isAdmin();
  if (!admin && !leadsATeam()) return noRequests();
  if (admin) copiesNews(); // first and not awaited: it also goes on while the lists below can't be read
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
  // The log that stands there is that of everything: who leads a team now reads that of their teams, so the page goes.
  if (!admin && state.ledAll && route().page === "admin" && route().ns === "log") redrawAdmin();
  state.ledAll = admin;
  // The numbers are drawn in place and stay out of the stamps: a redraw would empty a name that is being typed.
  const still = teams.map(({ environments, limits, standard, ...team }) => team);
  state.teams = teams;
  drawTeams();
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
  drawWho(); // the menu of the name says who waits, and has "Admin" only while the right does
}
// The menu of the name and the pages of People and Teams say that the list can't be read, rather than that nobody waits.
function cantRead(why) {
  const news = state.unheard !== why;
  state.unheard = why;
  state.requestsStamp = state.teamsStamp = ""; // the first good answer draws, also one that is as the last one
  drawWho();
  // Only the page that stands there, and only for another reason: a reader reads it out.
  if (news && route().page === "admin" && ["people", "teams"].includes(route().ns) && adminShown && $("app").children[0] === adminShown.node) redrawAdmin();
  else if (state.listAge) state.listAge.textContent = listAge();
}
// How many environments a team has, and of how many it may. A lower limit than it has takes none away. The number leads
// to the page of them, and is drawn anew only when it reads otherwise, so that a poll takes nobody off it.
function drawCount(at, { name, environments: has, limits = {} }) {
  const max = limits.environments, above = has > max;
  const have = has === undefined ? "Its environments can't be counted now" : max === undefined ? `${has} ${has === 1 ? "environment" : "environments"}` : `${has} of ${max} environments`;
  const limit = limits.why ? `. It gets nothing new: ${limits.why}.` : limits.unreadable ? ". Its limits can't be read: it gets nothing new until a global admin sets them anew."
    : max === undefined ? limits.sleepAfter || limits.memoryGi ? ", no limit on their number." : ", no limit." : has === undefined ? `, its limit is ${max}.` : above ? ": above its limit." : ".";
  at.className = above || limits.unreadable ? "why" : "soft";
  if (at.drawn === have + limit) return;
  at.drawn = have + limit;
  const on = !!at.contains?.(document.activeElement);
  const number = has === undefined ? el("span", { textContent: have }) : el("a", { href: toFound(name), textContent: have, "aria-label": `${have} of team ${name}` });
  at.replaceChildren(number, el("span", { textContent: limit }));
  if (on) number.focus?.();
}
// The most memory and time that a team is allowed, and which of its environments have more.
function drawPeriods(at, { name, limits = {} }) {
  const { memoryGi, sleepAfter, deleteAfter, fromValues = [] } = limits;
  const allowed = [memoryGi && `${memoryGi}Gi of memory for each environment`, sleepAfter && `sleep after ${spell(sleepAfter)}`, deleteAfter && `delete after ${spell(deleteAfter)}`].filter(Boolean);
  const most = allowed.length && `At most: ${allowed.join(", ")}.`;
  // Said once for the team, not at each number.
  const inherited = [fromValues.includes("environments") && "the number of environments", fromValues.includes("memoryGi") && "memory", fromValues.includes("sleepAfter") && "the times"].filter(Boolean);
  const theirs = memoryGi ? state.envs.filter(e => e.team === name) : [];
  const known = theirs.filter(e => e.memoryGi !== undefined), unknown = theirs.length - known.length;
  const sum = Math.round(known.reduce((all, e) => all + e.memoryGi, 0) * 10) / 10;
  at.replaceChildren(...[most && el("p", { className: "soft", textContent: most }),
    inherited.length > 0 && el("p", { className: "soft", textContent: `From the values of the chart: ${inherited.join(", ")}.` }),
    theirs.length > 0 && el("p", { className: "soft", textContent: `Memory of all together: ${known.length ? sum + "Gi" : "not known"}, a sum that has no limit.${known.length && unknown ? ` Of ${environments(unknown)} it isn't known.` : ""}` }),
    ...state.envs.filter(e => e.team === name && e.aboveLimit).map(e => el("p", { className: "why", textContent: `${e.name} is above the limit: ${e.aboveLimit}.` }))].filter(Boolean));
}
// Nobody owns one without a person or a team, or a clean one whose owner left. Only who may delete it gets the person.
const unowned = e => !e.team || may(e.name, "own") && !e.person || e.cleanup === "clean" && !!e.ownerLeft;
// When it goes if nobody uses it, or why it doesn't.
function fate(e) {
  if (e.deleting) return "being deleted";
  if (e.goes) return `deleted ${ending({ deleteAt: e.goes })} if nobody uses it`;
  if (e.persistent) return "persistent, so never deleted";
  if (e.cantExpire) return `can't expire: ${e.cantExpire}`;
  if (e.sleepAfter === "never" || e.deleteAfter === "never") return "never deleted by itself";
  return e.cleanup && e.cleanup !== "clean" ? "being cleaned up" : "when it is deleted can't be told";
}
// A team that was removed leaves what it had to nobody. Only a global admin reads every team, so only they can tell.
const teamGone = e => isAdmin() && !!e.team && !!state.teams && !state.teams.some(t => t.name === e.team);
const nobodys = e => unowned(e) || teamGone(e);
// What "State" on the page of all environments offers: the value, the word, and which environments have it.
const foundStates = [["", "all", () => true], ["ending", "will be deleted", e => !!(e.deleteAt || e.deleting)], ["closed", "closed", e => !!e.closed],
  ["persistent", "persistent", e => !!e.persistent], ["stuck", "can't expire", e => !!e.cantExpire], ["nobody", "belongs to nobody", nobodys]];
const noTeam = "-"; // no team can be called this
function environmentRow(e, most) {
  const [{ kind, note, tag, stuck }] = envRows([e]);
  const facts = [e.owner ? "owner " + named(e.owner) : "no owner", teamGone(e) ? `team ${e.team}, which isn't there` : e.team ? "team " + e.team : "no team",
    most && (e.memoryGi === undefined ? "memory not known" : `memory ${e.memoryGi}Gi of ${most}Gi`),
    e.created && "made " + ago(e.created), e.lastUse ? "used " + ago(e.lastUse) : "last use not known", fate(e)];
  return el("div", { className: "item" }, el("div", {}, el("div", { className: "title" }, dot(kind || ""), el("b", {}, el("a", { href: toNs(e.name), textContent: e.name })),
      note ? el("span", { className: tag ? "note tag" : "note", textContent: note }) : "",
      stuck ? el("span", { className: "note tag", textContent: "Can't expire" }) : ""), el("span", { textContent: facts.filter(Boolean).join(", ") })),
    el("div", { className: "buttons" }, e.takesOver && opens(e.name) ? button("Take over", "", () => openDialog(e.name), { "aria-label": "Take over " + e.name }) : "",
      givable(e.name) ? button("Give to somebody", "", () => giveDialog(e.name), { "aria-label": `Give ${e.name} to somebody` }) : ""));
}
// The page that stands: what was typed on it, and the parts that are drawn in place. What is chosen is in the address.
let found = null;
function environmentsPage() {
  if (!found || $("app").children[0] !== found.node) {
    const at = { text: "", teams: el("div"), states: el("div"), count: el("p", { className: "soft", role: "status" }), list: el("div", { tabIndex: -1 }) };
    const search = searchBox("Search name or owner", text => { at.text = text; drawEnvironments(); });
    at.field = search.querySelector("input");
    at.node = el("main", { className: "page found" }, el("h1", { textContent: "Environments" }), el("div", { className: "filters" }, search, at.teams, at.states), at.count, at.list);
    found = at;
    closePanel();
    environmentBar(false); // "Workspace" is of an environment
    delete $("nshead").dataset.stamp;
    drawPage("", at.node);
  }
  drawHead(""); // the choice of the environment, with nothing chosen
  drawEnvironments();
}
// A choice above the rows, drawn anew only when it offers or says something else; an open one stays.
function drawFilter(slot, label, value, options, onpick, shown = true) {
  const stamp = JSON.stringify([shown, value, options]);
  if (slot.drawn === stamp || menuButton && slot.contains(menuButton)) return;
  slot.drawn = stamp;
  const had = slot.contains(document.activeElement);
  slot.replaceChildren(shown ? chooser({ label, value, prefix: true, onpick, rows: options.map(([value, text]) => ({ value, text, kind: null })) }) : "");
  if (had) (slot.querySelector(".choice") || found.list).focus();
}
const chosenState = () => foundStates.some(([value]) => value === route().key) ? route().key : "";
const chooseFound = (team, is) => { history.replaceState(null, "", toFound(team, is)); drawEnvironments(); };
function showAll() {
  found.text = found.field.value = "";
  chooseFound("", "");
  found.field.focus();
}
// The rows, in place: a poll draws them anew only when they read otherwise, and what is typed and chosen stays.
function drawEnvironments() {
  if (!found || route().page !== "environments" || $("app").children[0] !== found.node) return;
  const team = route().ns || "", is = chosenState(), teamOfRow = e => e.team || noTeam;
  const teams = [...new Set(state.envs.map(teamOfRow))].sort((a, b) => (a === noTeam) - (b === noTeam) || a.localeCompare(b));
  const offered = team && !teams.includes(team) ? [...teams, team] : teams; // one without environments, chosen by address
  drawFilter(found.teams, "Team", team, [["", "all"], ...offered.map(t => [t, t === noTeam ? "No team" : t])], to => chooseFound(to, chosenState()), teams.length > 1 || !!team);
  drawFilter(found.states, "State", is, foundStates.map(([value, text]) => [value, text]), to => chooseFound(route().ns || "", to));
  const [, , has] = foundStates.find(([value]) => value === is);
  const hits = state.envs.filter(e => (!team || teamOfRow(e) === team) && has(e) && [e.name, e.owner || ""].some(word => word.toLowerCase().includes(found.text)))
    .map(e => ({ e, nobodys: nobodys(e), soonest: Date.parse(e.goes) || Infinity })) // once each, not at every comparison
    .sort((a, b) => b.nobodys - a.nobodys || (a.soonest > b.soonest) - (a.soonest < b.soonest) || a.e.name.localeCompare(b.e.name));
  const count = `${hits.length} of ${environments(state.envs.length)}`;
  if (found.count.textContent !== count) found.count.textContent = count; // read out only when it changes
  const limits = new Map((state.teams || []).map(t => [t.name, t.limits?.memoryGi]));
  const parts = hits.length ? [el("div", { className: "list" }, hits.map(({ e }) => environmentRow(e, limits.get(e.team))))]
    : [el("p", { textContent: "Nothing matches." }), team || found.text || is ? button("All environments", "", showAll) : ""].filter(Boolean);
  const reads = node => [node.textContent, node["aria-label"], node.href, node.className, ...Array.from(node.children || [], reads)];
  const stamp = JSON.stringify(parts.map(reads));
  if (found.list.drawn === stamp) return;
  found.list.drawn = stamp;
  const was = held(found.list);
  found.list.replaceChildren(...parts);
  focusAgain(found.list, was);
}
// What Admin > Teams says of the environments, in place: a poll brings them and the teams each by itself.
function drawTeams() {
  for (const t of state.teams || []) if (state.counts?.has(t.name)) { drawCount(state.counts.get(t.name), t); drawPeriods(state.periods.get(t.name), t); }
  drawNobodys();
}
function drawNobodys() {
  const at = state.nobodysAt;
  if (!at) return;
  const number = isAdmin() ? state.envs.filter(nobodys).length : 0;
  at.hidden = !number;
  if (at.drawn === number) return;
  at.drawn = number;
  const on = !!at.contains?.(document.activeElement);
  const link = number > 0 && el("a", { href: toFound("", "nobody"), textContent: `Environments that belong to nobody: ${number}` });
  at.replaceChildren(link || "");
  if (on && link) link.focus?.();
}
function noRequests() {
  drawWho();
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
  if ($("drawer").dataset.panel === "workspace") closePanel();
  const others = state.envs.length > 0; // none of them is theirs, or one would be on screen
  drawPage("", el("main", { className: "page", "data-others": String(others) }, el("div", { className: "empty" }, el("h2", { textContent: "You have no environment yet" }),
    el("p", { textContent: "An environment is your own place to run repos together." }), button("New environment", "", () => newDialog(), { className: "primary" }),
    others ? el("a", { href: toFound(), textContent: "All environments" }) : "")));
}

/* Admin pages. The frame stands until the address or the right changes; a poll never draws over what somebody typed. */
// What the pages of People and Teams say of the list behind them: while it is on its way, what they are doing; when it
// can't be read, why, and how old what an earlier answer left standing is. The menu of the name says the same in fewer words.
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
// The teams with their people, numbers and limits. The numbers are drawn in place, so a name that is being typed stays.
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
  state.nobodysAt = el("p", { className: "soft" }); // and the way to the environments of nobody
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
      count, periods,
      outside.length > 0 && el("div", { className: "buttons" }, added,
        button("Add as member", "", guarded(async () => { const p = chosen(added); await changeTeam(t.name, { action: "member", person: p.key, login: p.name }); }), { "aria-label": "Add a member to " + t.name }),
        button("Add as admin", "", guarded(async () => { const p = chosen(added); await changeTeam(t.name, { action: "admin", person: p.key, login: p.name }); }), { "aria-label": "Add an admin to " + t.name })),
      el("div", { className: "buttons" },
        button("Repositories", "", () => repositoriesDialog(t.name), { "aria-label": "Repositories of " + t.name }),
        all && button("Limits", "", () => limitsDialog(t.name), { "aria-label": "Limits of " + t.name }),
        all && button("Remove team", "", () => removalDialog(t.name), { className: "danger", "aria-label": "Remove team " + t.name }))];
  });
  drawNobodys();
  return [listSays("", true), el("p", { className: "soft", textContent: "A team is a list of people and their role in it. An environment that is made here belongs to one: only that team sees it, and its owner, the team admins and who it is shared with change it." }),
    !all && el("p", { className: "soft", textContent: "A global admin adds people and makes teams." }),
    state.said && toldBox(state.said),
    all && !teams.length && el("p", { className: "soft", textContent: "No teams yet. Make one with its first admin." }),
    all && el("form", { className: "buttons", onsubmit: make }, name, first, el("button", { type: "submit", className: "primary", textContent: "Make team" })),
    state.nobodysAt, ...teams].filter(Boolean);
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
/* What uses the cluster: its nodes, and who of the environments, the builds and the rest uses CPU and memory. The page
   asks when it opens and 10 seconds after each answer, and only while it stands and the address names it. */
const clusterEvery = 10000;
let clusterAsked = false; // a question that is on its way: the page never has two at once
const clusterShown = 20; // never more items than this stand under a group at once
const Gi = 1 << 30, Mi = 1 << 20;
// CPU in cores, memory in Gi or, under 1 Gi, in Mi: one decimal under 10 and whole above; above nothing and under what
// one decimal can name, it says so instead of standing for nothing.
const amount = n => n > 0 && n < 0.05 ? "less than 0.1" : n >= 10 ? `${Math.round(n)}` : n.toFixed(1);
const cores = a => amount(a.cpuMilli / 1000);
const gis = bytes => { const [n, word] = bytes > 0 && bytes < Gi ? [bytes / Mi, "Mi"] : [bytes / Gi, "Gi"]; return [amount(n), word]; };
const gib = bytes => gis(bytes).join(" ");
// Where two amounts are said in the same word, it stands once: "47 of 64 Gi".
const between = (a, b) => `${a[0]}${a[1] === b[1] ? "" : " " + a[1]} of ${b.join(" ")}`;
// One or more, in words: "1 node", "2 nodes". The number comes as it was read or as the line above made it.
const many = (n, word) => `${n} ${String(n) === "1" ? word : word + "s"}`;
// Whole percent; above nothing and under 1 says so, as 0% would read like nothing at all.
const perCent = (used, of) => of > 0 && used !== undefined ? used > 0 && used * 100 < of ? "less than 1%" : `${Math.round(used * 100 / of)}%` : "";
const shortOf = { disk: "Disk almost full", memory: "Memory almost full", pid: "Too many processes" };
const buildWords = { deploy: "Deploy", destroy: "Removal", shared: "Shared infra" };
const groupWords = { environments: "Environments", builds: "Builds and deploys", other: "Everything else" };
const clock = stamp => new Date(stamp).toLocaleTimeString("en-GB", { hour: "2-digit", minute: "2-digit" });
// The word beside a number stands in the row too: under 700px the numbers go under their name and need it there.
const clusterCell = (word, text) => el("div", { className: "cell" }, el("span", { className: "word", textContent: word }), el("span", { textContent: `${text ?? ""}` }));
const clusterCells = (...all) => el("div", { className: "cells" }, ...all);
const groupName = g => groupWords[g.kind] || g.name || g.kind; // a kind the page doesn't know says what it is called
// The page checks the address again: only a web page somewhere else, and never one the browser would run itself.
const clusterLink = url => /^https?:\/\//.test(url || "") ? el("a", { href: url, textContent: "Dashboard", target: "_blank", rel: "noreferrer noopener" }) : "";
let clusterAt = null; // what stands on the page: its parts, which groups are open, and what was read
function clusterPage() {
  // The page that stands keeps its parts: drawn anew it is the same page, and it asks again in its own time.
  if (!clusterAt || !$("app").contains(clusterAt.box)) clusterAt = { box: el("div", { className: "cluster", tabIndex: -1 }), open: new Set(), whole: new Set(), bars: {}, read: null, why: "" };
  drawCluster(clusterAt);
  askCluster(clusterAt);
  return [clusterAt.box];
}
async function askCluster(at) {
  if (at.asked) return; // this page of the cluster already has a question on its way
  at.asked = true;
  const wait = (ms = clusterEvery) => new Promise(r => setTimeout(r, ms));
  // The box is followed as long as it is in #app, and asked about only while the address names this page: the old page
  // stays until the next one can be drawn, and can be come back to before that. The first time round it isn't drawn yet.
  const here = () => route().page === "admin" && route().ns === "cluster";
  do {
    // Another address, a hidden tab and an open window are waited out: while they last, nothing is asked.
    if (!here() || document.hidden || $("dialog").open || clusterAsked) await wait(1000);
    else {
      clusterAsked = true;
      let answer, why = "";
      try { answer = await api("cluster"); } catch (e) { why = e.message; }
      clusterAsked = false;
      if (!$("app").contains(at.box)) return;
      if (!here()) continue; // an answer that was under way when the page was left draws nothing
      if (answer) at.read = answer; // what was read before stays under the reason it can't be shown now
      at.why = why;
      drawCluster(at);
      await wait();
    }
  } while ($("app").contains(at.box));
}
// Drawn anew only when the answer reads otherwise without its time, or what stands above it changed. Which groups are
// open, and who stands on the page, stay as they were.
function drawCluster(at) {
  const found = at.read, { at: read, ...rest } = found || {};
  const stamp = JSON.stringify([at.why, [...at.open], [...at.whole], found ? rest : null]);
  if (stamp === at.shown) return;
  at.shown = stamp;
  const was = held(at.box);
  at.box.replaceChildren(...[
    at.why && el("p", { className: "why", role: "alert", textContent: `What uses the cluster can't be shown: ${at.why}` }),
    !found && !at.why && el("p", { className: "soft", role: "status", textContent: "Reading what uses the cluster." }),
    found && at.why && Date.parse(read) && el("p", { className: "soft", textContent: `Read at ${clock(read)}` }),
    ...(found?.problems || []).map(p => el("p", { className: "why", textContent: p })),
    found?.total && clusterTotal(at, found.total),
    found?.total && el("h2", { textContent: "Nodes" }),
    found?.total && el("div", { className: "rows" }, (found.nodes || []).map(clusterNode)),
    found && clusterGroups(at, found),
    clusterLink(found?.dashboard)].filter(Boolean));
  focusAgain(at.box, was);
}
// The bar the page has already keeps its place: a new answer only moves what stands in it.
function clusterBar(at, key, label, used, of, words) {
  const meter = at.bars[key] || (at.bars[key] = el("meter", { min: 0, "aria-label": label }));
  meter.max = of;
  meter.value = used;
  return el("div", { className: "bar" }, el("label", {}, el("span", { textContent: label }), meter), el("span", { className: "soft", textContent: words }));
}
function clusterTotal(at, total) {
  return el("div", { className: "totals" }, ...[
    total.used ? el("div", { className: "bars" },
      clusterBar(at, "cpu", "CPU", total.used.cpuMilli, total.usedOf.cpuMilli, `${cores(total.used)} of ${cores(total.usedOf)} cores`),
      clusterBar(at, "memory", "Memory", total.used.memoryBytes, total.usedOf.memoryBytes, between(gis(total.used.memoryBytes), gis(total.usedOf.memoryBytes))))
      : el("p", { className: "soft", textContent: `${many(cores(total.capacity), "core")} and ${gib(total.capacity.memoryBytes)} for pods` }),
    total.unmeasured > 0 && el("p", { className: "soft", textContent: `${many(total.unmeasured, "node")} ${total.unmeasured === 1 ? "isn't" : "aren't"} measured${!total.used ? "" : total.unmeasured === 1 ? ": the bars leave it out" : ": the bars leave them out"}.` })].filter(Boolean));
}
function clusterNode(n) {
  return el("div", { className: "item row" },
    el("div", { className: "name" }, el("bdi", { textContent: n.name }), badge(n.ready ? ["ok", "Ready"] : ["bad", "Not ready"]),
      n.cordoned && badge(["", "Cordoned"]), ...(n.pressure || []).map(p => badge(["bad", shortOf[p] || p]))),
    n.used ? clusterCells(clusterCell("CPU", perCent(n.used.cpuMilli, n.cpuMilli)), clusterCell("Memory", perCent(n.used.memoryBytes, n.memoryBytes)))
      : el("span", { className: "soft", textContent: "not measured" }));
}
// The largest first, by memory and then by CPU, and "Everything else" last of all. Where no use is known there is
// nothing to sort by, and the order of the answer stands.
function clusterGroups(at, found) {
  const all = found.groups || [];
  const order = all.some(g => g.used) ? [...all].sort((a, b) => (a.kind === "other") - (b.kind === "other") ||
    (b.used?.memoryBytes || 0) - (a.used?.memoryBytes || 0) || (b.used?.cpuMilli || 0) - (a.used?.cpuMilli || 0)) : all;
  return el("div", { className: "groups" }, el("h2", { textContent: "Who uses it" }),
    el("div", { className: "row head" }, el("span", { className: "name" }), clusterCells(el("span", { textContent: "Pods" }), el("span", { textContent: "CPU" }), el("span", { textContent: "Memory" }))),
    ...order.flatMap(g => clusterGroup(at, g)));
}
function clusterGroup(at, g) {
  const key = `${g.kind}/${g.name || ""}`, open = at.open.has(key), listed = g.kind === "environments" || g.kind === "builds";
  const row = el("div", { className: "item row" },
    listed ? button(groupName(g), "", () => { open ? at.open.delete(key) : at.open.add(key); drawCluster(at); }, { className: "name", "aria-expanded": String(open) })
      : el("span", { className: "name", textContent: groupName(g) }),
    clusterCells(clusterCell("Pods", g.pods ?? ""), clusterCell("CPU", g.used ? cores(g.used) : ""), clusterCell("Memory", g.used ? gib(g.used.memoryBytes) : "")));
  if (!listed || !open) return [row]; // what stands under a closed group isn't drawn at all
  const whole = at.whole.has(key), shown = whole ? g.items || [] : (g.items || []).slice(0, clusterShown);
  return [row, el("div", { className: "items" }, [
    g.items === undefined && el("p", { className: "soft", textContent: "Can't be listed." }),
    g.items !== undefined && !g.items.length && el("p", { className: "soft", textContent: "None now." }),
    ...shown.map(i => g.kind === "environments" ? clusterEnvironment(i) : clusterBuild(i)),
    g.builder && clusterBuilder(g.builder),
    (g.items || []).length > shown.length && el("div", { className: "buttons" },
      button(`Show all ${g.items.length}`, "", () => { at.whole.add(key); drawCluster(at); }))].filter(Boolean))];
}
// An environment: the way to it, who it belongs to, and what it takes. Its volumes are what they ask for, not what they use.
function clusterEnvironment(i) {
  return el("div", { className: "item row" },
    el("div", { className: "name" }, el("a", { href: toNs(i.environment), textContent: i.environment }),
      el("span", { className: "soft", textContent: [i.owner && `of ${named(i.owner)}`, i.team && `team ${i.team}`,
        i.volumeBytes === undefined ? "volumes unknown" : i.volumeBytes ? `volumes ${gib(i.volumeBytes)}` : "no volumes"].filter(Boolean).join(", ") })),
    clusterCells(clusterCell("Pods", i.pods ?? ""), clusterCell("CPU", i.used ? cores(i.used) : ""), clusterCell("Memory", i.used ? gib(i.used.memoryBytes) : "")));
}
function clusterBuild(i) {
  return el("div", { className: "item row" },
    el("div", { className: "name" }, el("b", { textContent: buildWords[i.what] || i.what || "A build" }),
      el("span", { className: "soft", textContent: [i.repo, i.environment, i.by && `by ${named(i.by)}`].filter(Boolean).join(", ") })),
    clusterCells(clusterCell("Pods", i.pods ?? ""), clusterCell("CPU", i.used ? cores(i.used) : ""), clusterCell("Memory", i.used ? gib(i.used.memoryBytes) : "")));
}
function clusterBuilder(a) {
  return el("div", { className: "item row" }, el("div", { className: "name" }, el("span", { textContent: "The builder, for all of them" })),
    clusterCells(clusterCell("CPU", cores(a)), clusterCell("Memory", gib(a.memoryBytes))));
}
// "global" names the pages that an admin of a team can't open either.
const adminPages = {
  people: { title: "People", may: adminHere, nodes: peoplePage },
  teams: { title: "Teams", may: adminHere, nodes: teamsPage },
  infra: { title: "Shared infra", may: () => state.cluster && isAdmin(), global: true, nodes: () => { const at = el("div", {}); sharedSettings(at); return [at]; } },
  cluster: { title: "Cluster", may: () => state.cluster && isAdmin(), global: true, nodes: clusterPage },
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
  // Coming here closes what slid over the page before; drawing anew leaves "Connect" that is open on Admin.
  if (!$("here").firstChild || $("drawer").dataset.panel === "workspace") closePanel();
  environmentBar(false);
  $("nshead").replaceChildren(); delete $("nshead").dataset.stamp; // the environment is drawn anew when you go back
  $("here").replaceChildren(el("b", { textContent: "Admin" }), el("a", { href: "#/", textContent: "Back to environments" }));
  const may = !!page && page.may();
  // The page takes the focus back when a button under it goes away; see redrawAdmin.
  const main = may ? el("main", { className: "page admin", id: "adminmain", tabIndex: -1 }, el("h1", { textContent: page.title }), ...page.nodes())
    : el("main", { className: "page" }, el("div", { className: "empty" },
      el("h2", { textContent: page ? (page.global ? "Only for global admins" : "Only for admins") : "This page doesn't exist" }),
      page && el("p", { textContent: "Ask a global admin." }),
      el("a", { href: "#/", textContent: "Back to environments" })));
  const pages = el("nav", { className: "pages", "aria-label": "Admin" },
    // The environments have a page that is everybody's; the menu leads there, so there is no second one.
    seen.flatMap(name => [el("a", { href: "#/admin/" + name, textContent: adminPages[name].title, ...(name === part && { "aria-current": "page" }) }),
      name === "teams" && el("a", { href: toFound(), textContent: "Environments" })]));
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
  if ($("drawer").dataset.panel === "workspace") closePanel();
  for (const id of ["nshead", "actions"]) { $(id).replaceChildren(); delete $(id).dataset.stamp; }
  environmentBar(true);
  drawPage("", node);
  state.question = { at: location.hash, node };
  document.title = "ploceus login - Ploceus";
}

/* "Open in Ploceus": the page behind the link of a README, on the server. What the link says is only compared and shown. */
let opening = null; // the page that stands: its address, its nodes, and how reading the catalog went
function repoPage() {
  if (!opening || opening.hash !== location.hash || $("app").children[0] !== opening.node) {
    const { ns: host, key } = route(), address = [host, key].filter(Boolean).join("/");
    const at = { hash: location.hash, address, title: el("h2"), body: el("div", { className: "stack", tabIndex: -1 }) };
    at.node = el("main", { className: "page" }, el("div", { className: "empty" }, at.title, el("p", { textContent: [...address].slice(0, 200).join("") }), at.body));
    opening = at;
    closePanel();
    environmentBar(false); // "Workspace" is of an environment
    for (const id of ["nshead", "actions"]) { $(id).replaceChildren(); delete $(id).dataset.stamp; }
    drawPage("", at.node);
    readRepo(at);
  }
  drawRepo();
}
function readRepo(at) {
  at.reading = true;
  at.why = "";
  api("catalog").then(items => { state.items = items; }, e => { at.why = e.message; }).then(() => {
    at.reading = false;
    if (opening === at) drawRepo();
  });
}
// The button of an environment: the panel opens on the row once the view of that environment is there.
function openThere(ns, item) {
  state.toPanel = { ns, repo: item.name, address: item.repository };
  go(ns);
}
// Drawn in place, and only when it says something else: a poll takes no button away and moves no focus.
function drawRepo() {
  const at = opening;
  if (!at || $("app").children[0] !== at.node) return;
  const want = written(at.address), teams = state.me?.teams || [];
  const allows = (i, team) => !!i.teams?.some(t => t === "all" || t === team);
  const found = state.items.filter(i => want && written(i.repository) === want && i.teams?.some(t => t === "all" || teams.includes(t)));
  const name = found[0]?.name || "Open in Ploceus";
  const envs = [...state.envs.filter(mine), ...state.envs.filter(e => !mine(e))].map(e => [e.name, found.find(i => takesHere(e.name, i))]).filter(([, i]) => i);
  const blocker = found.length && found.every(i => i.blocker) ? found[0].blocker : state.noDeploys ? "Deploys can't be started from this page." : "";
  const canMake = teams.some(t => found.some(i => allows(i, t)));
  if (at.title.textContent !== name) at.title.textContent = name;
  document.title = name + " - Ploceus";
  const stamp = JSON.stringify([!!found.length, at.reading, at.why, envs.map(([ns, i]) => [ns, i.name, i.repository]), blocker, canMake]);
  if (at.stamp === stamp) return;
  at.stamp = stamp;
  const say = text => el("p", { textContent: text });
  const parts = !found.length ? want && at.reading ? [say("Reading the catalog ...")]
      : want && at.why ? [el("p", { className: "why", role: "alert", textContent: at.why }), button("Try again", "", () => { readRepo(at); drawRepo(); }, { className: "primary" })]
      : [say("This repository can't be deployed here by you."), say(whoNames)]
    : envs.length ? [say("Choose an environment. Nothing is deployed until you press \"Deploy\" there."),
        el("div", { className: "buttons" }, envs.map(([ns, i]) => button(ns, "", () => openThere(ns, i))))]
    : blocker ? [say(blocker)]
    : [say("None of your environments can get it."), canMake ? button("New environment", "", () => newDialog(() => {}), { className: "primary" }) : ""];
  const was = held(at.body);
  at.body.replaceChildren(...parts.filter(Boolean));
  focusAgain(at.body, was);
}

/* Routing and polling */
let turn = 0, drawnPage = "";
// The environments whose list this tab sent, to open once they are clean. In memory only: another tab, or this one
// after a reload, never goes on unasked.
const going = new Set();
// Opens one and deploys what is noted, or leaves it empty. Once: an error isn't tried again.
async function goOn(ns, deploy = true) {
  going.delete(ns);
  openings.add(ns);
  const again = deploy ? { deploy } : {};
  let answer;
  try { answer = await act(ns, { action: "open", ...again }); } finally { openings.delete(ns); }
  await refresh();
  // Its line is gone from the note, or waits there without a reason: the answer is the one place that says why.
  if (answer?.notDeployed) fail(new Error(answer.notDeployed.join(". ")));
}
function goOnByItself() {
  for (const ns of going) {
    const e = state.envs.find(e => e.name === ns);
    if (!e?.redeploy?.length) going.delete(ns);
    // Not of a new owner: opening would drop the list.
    else if (e.cleanup === "clean" && opens(ns) && !e.takesOver) goOn(ns).catch(fail); // not awaited: it can take minutes
  }
}
// What the page last heard from the server: empty means nothing of it was drawn.
function fresh() { state.heard = new Date().toISOString(); $("stale").hidden = true; }
const unanswered = () => !!state.noAnswer && $("app").children[0] === state.noAnswer.page; // the page that says what the server said stands
async function refresh() {
  if (state.signedOut || state.waiting || state.nowhere) return;
  requests().catch(fail);
  const mine = ++turn, { page, ns } = route();
  if (state.toPanel && !(page === "ns" && ns === state.toPanel.ns)) state.toPanel = null; // who went elsewhere gets no panel there
  if (page === "terminal" && state.cluster) {
    drawnPage = page; // whatever comes after it is drawn again
    terminalQuestion();
    redrawConnect();
    return fresh();
  }
  const [envs, jobs] = await Promise.all([api("environments"), api("jobs")]);
  if (mine !== turn) return;
  Object.assign(state, { envs, jobs, polled: true });
  goOnByItself();
  drawWho(); // what the menu of the name says of these two is read again with them, also on a page of Admin
  drawTeams();
  if (page === "admin") {
    drawnPage = page; // the ordinary page is drawn anew afterwards
    adminPage();
    redrawConnect();
    return fresh();
  }
  if (page === "environments" && state.cluster) {
    drawnPage = page;
    environmentsPage();
    redrawConnect();
    document.title = "Environments - Ploceus";
    return fresh();
  }
  if (page === "repo" && state.cluster) {
    drawnPage = page;
    repoPage();
    redrawConnect();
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
      if (mine === turn) { state.toPanel = null; closedPage(at.ns, e.message); redrawConnect(); fresh(); }
      return;
    }
    if (mine !== turn) return;
    Object.assign(state, { view, viewOf: at.ns });
    localStorage.setItem("ns", at.ns);
    namespacePage(at.ns);
    const to = state.toPanel;
    state.toPanel = null;
    if (to) openWorkspace(to.ns, to.repo, "", to.address);
  } else {
    // The page that says there is none of one's own leads to the others only while there are any.
    const said = $("app").children?.[0]?.getAttribute?.("data-others");
    if (drawnPage !== at.page || !$("app").childNodes.length || unanswered() || said && said !== String(envs.length > 0)) {
      $("nshead").replaceChildren(); $("actions").replaceChildren(); emptyPage();
    }
    redrawConnect();
  }
  drawnPage = at.page;
  document.title = (at.ns || "Environments") + " - Ploceus";
  fresh();
}

$("scrim").onclick = closePanel;
document.addEventListener("keydown", e => {
  if (e.key !== "Escape") return;
  if (tipOf && tipOf.isConnected !== false) { e.preventDefault?.(); hideTip(); return; }
  // Else the same Escape would close the window that the list stands in.
  if ($("menu")) { e.preventDefault?.(); const back = menuButton; closeMenu(); back.focus(); return; }
  // A version that is being typed is put back first, and that Escape is used up: the panel stays open for the next one.
  if (!$("dialog").open && !workspace?.escape?.()) closePanel();
});
window.onhashchange = () => { if (route().page === "ns" && state.view && $("ns")?.dataset.ns === route().ns) { drawTree(route().ns); detail(route().ns); } refresh().catch(fail); };
// The page of a server that doesn't answer, and "Try again". It stands where nothing was drawn, and the first answer draws over it.
function noServer(why) {
  pageSays("The server doesn't answer", why, button("Try again", "", guarded(() => start()), { className: "primary" }));
}
// A poll that fails leaves what stands there and says under the bar how old it is; with nothing heard yet, it says that instead.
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
    document.body.classList.toggle("server", !!state.cluster); // for the style: what a narrow screen of the server hides
    if (!state.cluster) drawWho(); // nobody signs in there
    else if (!await signedIn()) return;
    // The page of a link reads the catalog itself, and says that it does.
    if (!(state.cluster && route().page === "repo")) state.items = await api("catalog").catch(e => { fail(e); return []; }); // the environments show without it
    await poll(); // the first answer counts as one that came, the first failure is taken as any other
  } finally { state.starting = false; } // "Try again" runs this again: a poll must go on either way
}
guarded(start)();
setInterval(() => { if (!state.starting && !document.hidden && !$("dialog").open && !$("menu")) poll(); }, 3000);
