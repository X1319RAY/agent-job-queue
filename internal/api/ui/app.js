// Browser UI for AJQ: list, detail, approve, cancel and submit, each
// offered only when the token holds the scope. Text from jobs is untrusted: it
// is only ever written with textContent, never as HTML.
"use strict";

const TOKEN_KEY = "ajq.token";
const $ = (id) => document.getElementById(id);
const PAGE_SIZE = 10;
const MAX_LIST_LIMIT = 1000;
const view = { expanded: new Set(), pages: 1, state: "", root: "", search: "", selected: "", timer: null, busy: false, me: null,
  lanes: [], laneTab: false, laneID: "", jobs: [], byId: new Map(), agents: [], workers: [], tokens: [], worker: "*", pending: 0,
  refreshPending: false, killSwitch: null, changingKillSwitch: false, killSwitchRevision: 0 };
const TERMINAL = new Set(["succeeded", "dead", "cancelled"]);
const KNOWN_AGENTS = ["agy", "claude", "codex"]; // Antigravity, Claude, Codex: the order every list uses
const STATE = {
  awaiting_approval: { label: "state.awaiting_approval", icon: "!" },
  retrying: { label: "state.retrying", icon: "↻" },
  queued: { label: "state.queued", icon: "…" },
  running: { label: "state.running", icon: "▶" },
  succeeded: { label: "state.succeeded", icon: "✓" },
  dead: { label: "state.dead", icon: "✕" },
  cancelled: { label: "state.cancelled", icon: "–" },
};
const KIND = { produce: "kind.produce", review: "kind.review", fix: "kind.fix" };
const REVIEW = { pending: "review.pending", changes_requested: "review.changes_requested", approved: "review.approved", escalated: "review.escalated" };

function el(tag, attrs, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === false || v === null || v === undefined) continue;
    if (k === "class") e.className = v;
    else if (k === "onclick") e.addEventListener("click", v);
    else e.setAttribute(k, v === true ? "" : v);
  }
  for (const c of children) {
    if (c === null || c === undefined || c === "" || c === false) continue;
    e.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  return e;
}

// --- token -----------------------------------------------------------------

// The token lives in sessionStorage (gone with the tab) unless the user asked
// this browser to remember it, in which case it is in localStorage.
function getToken() { return sessionStorage.getItem(TOKEN_KEY) || localStorage.getItem(TOKEN_KEY) || ""; }
function setToken(t, remember) {
  clearToken();
  (remember ? localStorage : sessionStorage).setItem(TOKEN_KEY, t);
}
function clearToken() { sessionStorage.removeItem(TOKEN_KEY); localStorage.removeItem(TOKEN_KEY); }

class Unauthorized extends Error {
  constructor(key) { super(t(key)); this.key = key; }
}

async function api(path, method, body) {
  const headers = { Authorization: "Bearer " + getToken() };
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const resp = await fetch(path, { method: method || "GET", headers, cache: "no-store",
    body: body === undefined ? undefined : JSON.stringify(body) });
  if (resp.status === 401) throw new Unauthorized("login.invalid");
  // A read that is refused means the token is useless here; a refused action
  // only means this token may not take it.
  if (resp.status === 403 && !method) throw new Unauthorized("login.scope");
  if (!resp.ok) {
    let msg = resp.status + " " + resp.statusText;
    try { const b = await resp.json(); if (b.message) msg = b.message; } catch (_) { /* not JSON */ }
    throw new Error(msg);
  }
  if (resp.status === 204) return null;
  return resp.json();
}

// --- formatting ------------------------------------------------------------

const pad = (n) => String(n).padStart(2, "0");

function fmtTime(s) {
  if (!s) return "";
  const d = new Date(s);
  if (isNaN(d)) return s;
  if (currentLang === "en") return d.toLocaleString("en-US", { month: "short", day: "numeric", hour: "numeric", minute: "2-digit", second: "2-digit" });
  return `${pad(d.getMonth() + 1)}/${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

// fmtFull is the absolute time with the year, for tooltips next to "○分前".
function fmtFull(s) {
  if (!s) return "";
  const d = new Date(s);
  if (isNaN(d)) return s;
  if (currentLang === "en") return d.toLocaleString("en-US", { year: "numeric", month: "short", day: "numeric", hour: "numeric", minute: "2-digit", second: "2-digit" });
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

// ago is "○分前" in a <time> element whose tooltip gives the absolute time.
function ago(s, prefix, suffix) {
  return el("time", { datetime: s || false, title: (prefix || "") + fmtFull(s) }, fmtAgo(s) + (suffix || ""));
}

function fmtAgo(s) {
  const d = new Date(s);
  if (!s || isNaN(d)) return "";
  const m = Math.floor((Date.now() - d) / 60000);
  if (m < 1) return t("time.now");
  if (m < 60) return t("time.minutes", { m });
  if (m < 24 * 60) return t("time.hours", { hours: Math.floor(m / 60) });
  if (currentLang === "en") return d.toLocaleString("en-US", { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" });
  return `${pad(d.getMonth() + 1)}/${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function fmtDur(ms) {
  if (!(ms >= 0)) return "";
  const s = Math.round(ms / 1000);
  if (s < 60) return t("time.seconds", { s });
  const m = Math.floor(s / 60);
  if (m < 60) return t("time.duration_minutes", { m, seconds: pad(s % 60) });
  return t("time.duration_hours", { hours: Math.floor(m / 60), minutes: pad(m % 60) });
}

// How long the job ran, or has been running so far.
function duration(j) {
  if (!j.started_at) return "";
  const end = j.finished_at ? new Date(j.finished_at) : (j.state === "running" ? new Date() : null);
  return end ? fmtDur(end - new Date(j.started_at)) : "";
}

// IDs start with a timestamp, so the tail is what tells them apart.
function shortID(id) { return id && id.length > 8 ? "…" + id.slice(-8) : id || ""; }

function firstLine(s) { return (s || "").trim().split(/\r?\n/, 1)[0]; }

// The last part of the working directory usually names the project.
function project(workdir) { return (workdir || "").replace(/[\\/]+$/, "").split(/[\\/]/).pop(); }

// guessTitle makes a one-line title from a prompt for jobs submitted without
// one: a leading 【…】 label, or the first sentence without asides in
// parentheses, plus the second sentence when the first says too little.
function guessTitle(prompt) {
  const text = (prompt || "").trim();
  const label = text.match(/^【([^】]{1,80})】/);
  if (label) return label[1];
  const line = firstLine(text).replace(/^#+\s*/, "").replace(/（[^）]*）|\([^)]*\)/g, "").trim();
  const sentences = line.split(/(?<=[。．！？])|(?<=[.!?])\s+/).map((x) => x.trim()).filter(Boolean);
  let t = sentences[0] || "";
  if (t.length < 24 && sentences[1]) t = t.replace(/[。．.]$/, "") + " — " + sentences[1].replace(/^\u3042\u306a\u305f\u306e\u5f79\u5272\u306f/, "");
  t = t.replace(/[。．]$/, "");
  return t.length > 90 ? t.slice(0, 89) + "…" : t;
}

// jobTitle says what a job is for: its own title, the title of the workflow
// it belongs to, or a guess from the prompt.
function jobTitle(j) {
  if (j.title) return j.title;
  if (j.kind !== "produce") {
    const root = view.byId.get(j.root_id);
    if (root) return jobTitle(root);
    const m = (j.prompt || "").match(/## Original task\n([\s\S]*?)(?:\n## |$)/);
    if (m) return guessTitle(m[1]);
    return t("job.fallback", { id: shortID(j.root_id), kind: t(KIND[j.kind] || j.kind) });
  }
  return guessTitle(j.prompt) || t("job.empty_body");
}

function kindLabel(j) {
  if (j.kind === "produce") return "";
  return t(KIND[j.kind] || j.kind) + (j.review_round ? t("job.round", { round: j.review_round }) : "");
}

// --- environments (agent@worker) ---

function workerName(name) {
  const w = view.workers.find((x) => x.name === name);
  return w ? w.display_name : name;
}

// Where a job runs: the worker that ran it, else the one it is aimed at,
// else "" (any worker that has the agent may take it).
function jobWorker(j) { return j.lease_owner || j.target_worker || ""; }

const AGENT_NAMES = { agy: "Antigravity" };
function agentName(a) { return a ? AGENT_NAMES[a] || a.charAt(0).toUpperCase() + a.slice(1) : ""; }

// agentList names agents in KNOWN_AGENTS order, unknown ones after.
function agentList(agents) {
  const rank = (a) => (KNOWN_AGENTS.indexOf(a) + KNOWN_AGENTS.length + 1) % (KNOWN_AGENTS.length + 1);
  return [...agents].sort((a, b) => rank(a) - rank(b)).map(agentName).join(t("agent.separator"));
}

function envLabel(j) {
  const w = jobWorker(j);
  return `${agentName(j.agent)}@${w ? workerName(w) : "—"}`;
}

function envTitle(j) {
  if (j.lease_owner) return t("worker.ran", { worker: j.lease_owner }) + (j.target_worker ? t("worker.target", { worker: j.target_worker }) : "");
  if (j.target_worker) return t("worker.assigned", { worker: j.target_worker });
  return t("worker.any_agent", { agent: agentName(j.agent) });
}

// whoCanRun says whether a connected worker can run a job for agent, aimed at
// target ("" = any worker). Presence is what the server has seen since it
// last started, so a worker that has not polled yet counts as disconnected.
// isNew: a new job needs a target when several workers are registered; an
// older job without one still runs on any worker that takes it.
function whoCanRun(id, target, isNew) {
  const label = (w) => w.display_name;
  const agent = agentName(id);
  if (target) {
    const w = view.workers.find((x) => x.name === target);
    if (!w || !w.online) return { ok: false, text: t("worker.disconnected", { worker: w ? label(w) : target }) };
    if (!w.agents.includes(id)) return { ok: false, text: t("worker.unsupported", { worker: label(w), agent }) };
    return { ok: true, text: t("worker.can_run", { worker: label(w) }) };
  }
  const able = view.workers.filter((w) => w.online && w.agents.includes(id));
  if (isNew && view.workers.length > 1) return { ok: false, text: t("worker.multiple") +
    (able.length ? t("worker.connected_list", { agent, workers: able.map(label).join(t("list.separator")) }) : t("sentence.end")) };
  if (!able.length) return { ok: false, text: t("worker.no_agent", { agent }) };
  return { ok: true, text: t("worker.available", { agent, workers: able.map(label).join(t("list.separator")) }) };
}

function renderWorkers() {
  const box = $("workers");
  box.replaceChildren(...view.workers.map((w) => el("span", {
    class: "agent " + (w.online ? "ok" : "off"),
    title: (w.online ? t("worker.online") : t("worker.offline")) + `(${w.name})` + (w.agents.length ? t("worker.agents_tooltip", { agents: agentList(w.agents) }) : "") +
      (w.last_seen ? t("worker.last_tooltip", { time: fmtTime(w.last_seen) }) : "") },
  machine(w.name, true),
  // On phones only the badge and the ●/○ mark show (CSS hides .agent-text), so the bar fits.
  el("span", { class: "agent-text" }, w.online ? ` ${agentList(w.agents) || "—"}` : t("worker.offline_space")))));
  updateFades();
}

// --- edge fades: rows that scroll sideways on phones (header, state chips) ---
// A fade on the side that has more to scroll to, so the cut-off reads as
// "scroll for more". The classes are only set when the row overflows.
const fadeBoxes = [];

function updateFade(box) {
  const max = box.scrollWidth - box.clientWidth;
  box.classList.toggle("fade-l", max > 1 && box.scrollLeft > 1);
  box.classList.toggle("fade-r", max > 1 && box.scrollLeft < max - 1);
}

function updateFades() { for (const b of fadeBoxes) updateFade(b); }

function watchFade(box) {
  fadeBoxes.push(box);
  box.addEventListener("scroll", () => updateFade(box), { passive: true });
  if (window.ResizeObserver) new ResizeObserver(() => updateFade(box)).observe(box);
  else window.addEventListener("resize", () => updateFade(box));
}

// --- workers dialog: status and the allowed_workdirs each worker reported (read only) ---

function pathList(paths, empty) {
  if (!paths || !paths.length) return el("p", { class: "muted small" }, empty);
  return el("ul", { class: "paths" }, ...paths.map((p) => el("li", null, el("code", null, p))));
}

function workerCard(w) {
  return el("section", { class: "worker-card", "data-worker": w.name },
    el("div", { class: "worker-head" }, machine(w.name, true),
      el("span", { class: "muted" }, w.name),
      el("span", { class: "tag" }, w.online ? t("worker.online") : t("worker.offline")),
      w.last_seen ? el("span", { class: "muted small" }, t("worker.last") + fmtTime(w.last_seen)) : "",
      w.agents.length ? el("span", { class: "muted small" }, t("worker.agent") + agentList(w.agents)) : ""),
    el("h3", null, t("worker.paths")),
    pathList(w.allowed_workdirs, t("worker.unreported")),
    el("h3", null, t("worker.models")),
    modelStatus(w));
}

const MODEL_SOURCES = { static: "models.source.static", cache: "models.source.cache",
  command: "models.source.command", builtin: "models.source.builtin" };

// modelStatus is one line per agent: how many models the worker found at
// startup, where it read them, and why it fell back to the built-in list.
function modelStatus(w) {
  const agents = Object.keys(w.models || {});
  if (!agents.length) return el("p", { class: "muted small" }, t("worker.models_unreported"));
  const rank = (a) => (KNOWN_AGENTS.indexOf(a) + KNOWN_AGENTS.length + 1) % (KNOWN_AGENTS.length + 1);
  agents.sort((a, b) => rank(a) - rank(b) || a.localeCompare(b));
  return el("ul", { class: "paths" }, ...agents.map((a) => {
    const m = w.models[a];
    const parts = [agentName(a) + ": " + t("worker.models_count", { count: (m.models || []).length }),
      t(MODEL_SOURCES[m.source] || MODEL_SOURCES.builtin)];
    if (m.fetched_at) parts.push(t("worker.models_fetched") + fmtTime(m.fetched_at));
    return el("li", null, parts.join(" · "), m.error ? el("span", { class: "muted small" }, " — " + m.error) : "");
  }));
}

// BUILTIN_MODELS are the suggestions used until a worker reports its own list.
// Inputs stay free text, so a name missing here can still be typed. Keep them
// in step with BuiltinModels in internal/adapter/models.go.
const BUILTIN_MODELS = {
  agy: [],
  claude: ["haiku", "sonnet", "opus", "fable"],
  codex: ["gpt-6-luna", "gpt-6.1-terra", "gpt-6.2-sol", "gpt-6.3-astra"],
};

// modelChoices returns [{id, label}] for agent from the lists worker reported
// (for "", every worker's lists merged, first seen first, labelled with the
// workers that have it). The built-in names are used when none was reported.
function modelChoices(agent, worker) {
  const seen = new Map();
  for (const w of view.workers) {
    if (worker && w.name !== worker) continue;
    for (const m of w.models?.[agent]?.models || []) {
      const c = seen.get(m.id) || { id: m.id, name: m.display_name || "", on: [] };
      c.on.push(w.display_name || w.name);
      seen.set(m.id, c);
    }
  }
  if (!seen.size) return (BUILTIN_MODELS[agent] || []).map((id) => ({ id, label: "" }));
  return [...seen.values()].map((c) => ({ id: c.id, label: [c.name, worker ? "" : "(" + c.on.join(", ") + ")"].filter(Boolean).join(" ") }));
}

// reportedModels is the set of model IDs worker (for "", any worker) read
// from its CLI for agent. Built-in fallbacks do not count; null means nothing
// was read, so no note is shown.
function reportedModels(agent, worker) {
  let ids = null;
  for (const w of view.workers) {
    if (worker && w.name !== worker) continue;
    const list = w.models?.[agent];
    if (!list || list.source === "builtin") continue;
    ids ||= new Set();
    for (const m of list.models || []) ids.add(m.id);
  }
  return ids;
}

// modelNote warns about a model missing from the reported lists. It is only a
// note: the value is still saved and jobs still run with it.
function modelNote(agent, worker, value) {
  const ids = value ? reportedModels(agent, worker) : null;
  if (!ids || ids.has(value)) return "";
  return worker ? t("models.not_listed", { worker: workerName(worker) }) : t("models.not_listed_any");
}

// fillModelLists rebuilds the models-<agent> datalists shared by the tier
// table and the new-job form, for one worker or ("") all of them.
function fillModelLists(worker = "") {
  for (const agent of KNOWN_AGENTS) {
    const list = $("models-" + agent);
    if (list) list.replaceChildren(...modelChoices(agent, worker).map((m) => el("option", { value: m.id }, m.label)));
  }
}

// renderModels draws the tier table of the worker picked in models-worker:
// "" is the shared table. A worker's own table overrides it field by field,
// so its blank fields show the shared value (or the CLI default) as placeholder.
function renderModels(models) {
  if (models) view.models = models;
  const shared = view.models || {};
  const w = view.workers.find((x) => x.name === view.modelsWorker);
  const worker = w ? w.name : "";
  view.modelsWorker = worker;
  fillModelLists(worker);
  const pick = $("models-worker");
  pick.replaceChildren(el("option", { value: "", "data-i18n": "models.shared" }, t("models.shared")),
    ...view.workers.map((x) => el("option", { value: x.name }, x.display_name || x.name)));
  pick.value = worker;
  pick.onchange = () => { view.modelsWorker = pick.value; renderModels(); };
  const table = w ? w.tiers || {} : shared;
  const form = $("models-form");
  const editable = can("models:write");
  const fields = el("div", { class: "grid" });
  // One row per agent (the grid has three columns), light to deep.
  for (const agent of KNOWN_AGENTS) {
    for (const tier of ["light", "standard", "deep"]) {
      const name = agent + "/" + tier;
      const value = table[agent]?.[tier] || "";
      const fallback = w ? shared[agent]?.[tier] || "" : "";
      const input = el("input", { name, list: "models-" + agent, value,
        readonly: !editable, maxlength: 256, placeholder: fallback || t("models.default"),
        "data-i18n-placeholder": fallback ? null : "models.default", spellcheck: "false" });
      const note = el("small", { class: "model-note", "data-for": name }, modelNote(agent, worker, value));
      input.oninput = () => { note.textContent = modelNote(agent, worker, input.value.trim()); };
      fields.append(el("label", { class: "field" }, agentName(agent) + " / " + tier, input, note));
    }
  }
  const status = el("p", { role: "status" });
  form.replaceChildren(fields, status);
  if (!editable) {
    form.onsubmit = null;
    status.dataset.i18n = "models.readonly";
    status.textContent = t("models.readonly");
    return;
  }
  const save = el("button", { type: "submit", class: "btn filled", "data-i18n": "models.save" }, t("models.save"));
  form.append(save);
  // Reset drops the worker's own table ({}), so the shared one applies again.
  if (w) form.append(" ", el("button", { type: "button", class: "btn", "data-i18n": "models.reset", onclick: async () => {
    try {
      await api("/workers/" + encodeURIComponent(worker) + "/tiers", "PUT", {});
      w.tiers = {};
      renderModels();
    } catch (err) {
      delete status.dataset.i18n;
      status.textContent = err.message;
    }
  } }, t("models.reset")));
  form.onsubmit = async (event) => {
    event.preventDefault();
    const next = {};
    for (const [key, value] of new FormData(form)) {
      const [agent, tier] = key.split("/");
      if (value.trim()) (next[agent] ||= {})[tier] = value.trim();
    }
    save.disabled = true;
    try {
      if (w) {
        await api("/workers/" + encodeURIComponent(worker) + "/tiers", "PUT", next);
        w.tiers = next;
      } else {
        await api("/models", "PUT", next);
        view.models = next;
      }
      status.dataset.i18n = "models.saved";
      status.textContent = t("models.saved");
    } catch (err) {
      delete status.dataset.i18n;
      status.textContent = err.message;
    } finally {
      save.disabled = false;
    }
  };
}

async function openWorkers() {
  try {
    view.workers = (await api("/workers")).workers || [];
    renderModels(await api("/models"));
  } catch (ex) {
    return handleError(ex);
  }
  renderWorkers();
  $("worker-cards").replaceChildren(...view.workers.map(workerCard));
  if (!$("workers-dialog").open) $("workers-dialog").showModal();
}

function tokenSummary(scopes) {
  const keys = [];
  if (scopes.includes("jobs:create")) keys.push("tokens.create");
  else if (scopes.includes("jobs:propose")) keys.push("tokens.propose");
  for (const [scope, key] of [
    ["jobs:approve", "tokens.approve"], ["jobs:cancel", "tokens.cancel"],
    ["models:write", "tokens.models"], ["jobs:read", "tokens.read"], ["worker", "tokens.run"],
    ["tokens:write", "tokens.write"],
  ]) {
    if (scopes.includes(scope)) keys.push(key);
  }
  return keys.map(key => t(key)).join(t("list.separator"));
}

// The colour from GET /tokens is fresh even for a token issued after sign-in.
function tokenAvatar(token) {
  const m = mini(token.name, false);
  if (token.color) m.style.setProperty("--c", token.color);
  return m;
}

function tokenCard(token) {
  return el("section", { class: "worker-card token-card" },
    el("div", { class: "worker-head" }, tokenAvatar(token),
      el("strong", null, token.display_name), token.display_name !== token.name && el("span", { class: "muted" }, token.name),
      token.worker && el("span", { class: "tag" }, t("tokens.worker")),
      token.name === view.me?.name && el("span", { class: "muted small" }, t("tokens.you"))),
    el("p", { class: "small" }, tokenSummary(token.scopes)),
    el("div", { class: "token-scopes small" }, ...token.scopes.map(scope => el("code", null, scope))),
    can("tokens:write") && displayNameEditor(token));
}

function displayNameEditor(token) {
  const input = el("input", { type: "text", value: token.display_name === token.name ? "" : token.display_name,
    placeholder: token.name, autocomplete: "off" });
  const save = el("button", { type: "submit", class: "btn small filled" }, t("tokens.save_name"));
  const status = el("p", { class: "small", role: "status" });
  const form = el("form", { class: "token-name-form" },
    el("label", { class: "field" }, t("tokens.display_name"), input),
    el("div", { class: "actions end" }, save), status);
  form.addEventListener("submit", async event => {
    event.preventDefault();
    save.disabled = true;
    status.textContent = "";
    try {
      await api("/tokens/" + encodeURIComponent(token.name) + "/display-name", "PUT", { display_name: input.value });
      view.tokens = (await api("/tokens")).tokens || [];
      $("token-cards").replaceChildren(...view.tokens.map(tokenCard));
      refresh();
    } catch (err) {
      if (err instanceof Unauthorized) return handleError(err);
      status.textContent = err.message;
    } finally {
      save.disabled = false;
    }
  });
  return el("details", null, el("summary", null, t("tokens.edit_name")), form);
}

// --- issuing a token (tokens:write) ---
// The new value lives only in the result input until Done, closing the
// dialog or signing out; it is never kept in view or in storage.

function renderTokenIssue() {
  $("token-issue").hidden = !can("tokens:write");
}

function formScopes(form) {
  return [...form.querySelectorAll('input[name="scopes"]:checked')].map((box) => box.value);
}

function updateTokenForm() {
  const form = $("token-form");
  form.color.disabled = form.auto_color.checked;
  message($("token-form-summary"), () => tokenSummary(formScopes(form)));
}

function showTokenResult(value) {
  $("token-value").value = value;
  $("token-copy-status").textContent = "";
  $("token-result").hidden = false;
}

function clearTokenResult() {
  $("token-value").value = "";
  $("token-copy-status").textContent = "";
  $("token-result").hidden = true;
}

// navigator.clipboard needs a secure context, which plain http on a
// Tailscale address is not, so fall back to selecting the input.
async function copyToken() {
  const input = $("token-value");
  try {
    if (navigator.clipboard && window.isSecureContext) await navigator.clipboard.writeText(input.value);
    else {
      input.select();
      if (!document.execCommand("copy")) throw new Error("copy");
    }
    message($("token-copy-status"), () => t("tokens.copied"));
  } catch {
    input.select();
    message($("token-copy-status"), () => t("tokens.copy_failed"));
  }
}

async function issueToken(event) {
  event.preventDefault();
  const form = $("token-form");
  const body = { name: form.name.value.trim(), display_name: form.display_name.value.trim(),
    scopes: formScopes(form), color: form.auto_color.checked ? "" : form.color.value };
  if (body.scopes.includes("jobs:approve")) body.approve_unlimited = true;
  const error = $("token-form-error");
  error.textContent = "";
  form.querySelector('button[type="submit"]').disabled = true;
  try {
    const res = await api("/tokens", "POST", body);
    showTokenResult(res.token);
    if (res.info.color && view.me.colors) view.me.colors[res.info.name] = res.info.color;
    form.reset();
    updateTokenForm();
    $("token-issue").open = false;
    view.tokens = (await api("/tokens")).tokens || [];
    $("token-cards").replaceChildren(...view.tokens.map(tokenCard));
  } catch (ex) {
    if (ex instanceof Unauthorized) return handleError(ex);
    error.textContent = ex.message;
  } finally {
    form.querySelector('button[type="submit"]').disabled = false;
  }
}

// --- webhook notifications (tokens:write) ---
// The URL field is always empty: the server never returns the URL, only a hint.

function renderNotify(v) {
  const form = $("notify-form");
  form.kind.value = v.kind || "";
  form.url.value = "";
  message($("notify-status"), () => v.configured ? t("notify.on") + " " + (v.url_hint || "") : t("notify.off"));
}

async function loadNotify() {
  const box = $("notify-settings");
  box.hidden = !can("tokens:write");
  $("notify-error").textContent = "";
  if (box.hidden) return;
  try {
    renderNotify(await api("/notify"));
  } catch (ex) {
    if (ex instanceof Unauthorized) return handleError(ex);
    $("notify-error").textContent = ex.message;
  }
}

async function saveNotify(event) {
  event.preventDefault();
  const form = $("notify-form");
  const kind = form.kind.value;
  const body = kind ? { kind, url: form.url.value.trim(), ui_url: location.origin + "/ui/" } : { kind: "", url: "" };
  $("notify-error").textContent = "";
  try {
    renderNotify(await api("/notify", "PUT", body));
  } catch (ex) {
    if (ex instanceof Unauthorized) return handleError(ex);
    $("notify-error").textContent = ex.message;
  }
}

async function testNotify() {
  $("notify-error").textContent = "";
  try {
    await api("/notify/test", "POST");
    message($("notify-status"), () => t("notify.sent"));
  } catch (ex) {
    if (ex instanceof Unauthorized) return handleError(ex);
    $("notify-error").textContent = ex.message;
  }
}

async function openTokens() {
  clearTokenResult();
  renderTokenIssue();
  updateTokenForm();
  loadNotify();
  try {
    view.tokens = (await api("/tokens")).tokens || [];
  } catch (ex) {
    return handleError(ex);
  }
  $("token-cards").replaceChildren(...view.tokens.map(tokenCard));
  if (!$("tokens-dialog").open) $("tokens-dialog").showModal();
}

function envTag(j) {
  return el("span", { class: "tag env" + (jobWorker(j) ? "" : " unset"), title: envTitle(j) }, envLabel(j));
}

// --- who asks whom: a coloured icon for the requester and for the agent ---

// A colour set in the tokens file ("colors", sent by /whoami) wins. Then the
// built-in agents and ajq itself; any other name gets one from the palette by
// a hash, so it keeps the same colour on every screen.
const KNOWN_COLORS = { system: "var(--ajq-system)", claude: "var(--ajq-claude)", codex: "var(--ajq-codex)", agy: "var(--ajq-agy)" };

function setColor(name) {
  const c = view.me && view.me.colors;
  return c && Object.hasOwn(c, name) ? c[name] : "";
}
const PALETTE = Array.from({ length: 8 }, (_, i) => `var(--ajq-name-${i + 1})`);

function colorFor(name) {
  if (setColor(name)) return setColor(name);
  if (Object.hasOwn(KNOWN_COLORS, name)) return KNOWN_COLORS[name];
  let h = 0;
  for (const ch of name || "") h = (h * 31 + ch.codePointAt(0)) >>> 0;
  return PALETTE[h % PALETTE.length];
}

// Two letters for agents (claude and codex share a first letter), one for people.
function initials(name, isAgent) {
  if (name === "system") return "⚙";
  const s = (name || "?").replace(/[^A-Za-z0-9\u3040-\u30ff\u4e00-\u9fff]/g, "");
  return isAgent ? s.charAt(0).toUpperCase() + s.charAt(1).toLowerCase() : s.charAt(0).toUpperCase();
}

// Machines (workers) get their own palette and shape, a pill with the short
// name, so "PC" and "Server" never look like a person or an agent. The colour
// comes from the token name, so it stays the same however many are added.
const MACHINE_PALETTE = Array.from({ length: 8 }, (_, i) => `var(--ajq-machine-${i + 1})`);

function machineColor(name) {
  if (setColor(name)) return setColor(name);
  let h = 0;
  for (const ch of name || "") h = (h * 31 + ch.codePointAt(0)) >>> 0;
  return MACHINE_PALETTE[h % MACHINE_PALETTE.length];
}

// machine(name) is the badge for a worker; "" means not decided yet.
function machine(name, solid) {
  if (!name) return el("span", { class: "mach unset", title: t("worker.undecided_title") }, t("worker.undecided"));
  const e = el("span", { class: "mach" + (solid ? " solid" : ""), title: name }, workerName(name));
  e.style.setProperty("--c", machineColor(name));
  return e;
}

function mini(name, isAgent) {
  const e = el("span", { class: "mini" + (isAgent ? " sq" : ""), "aria-hidden": "true" }, initials(name, isAgent));
  e.style.setProperty("--c", colorFor(name)); // CSSOM, which the CSP allows (unlike style attributes)
  return e;
}

// flow shows "requester → agent@worker". Review and fix jobs are made by ajq
// itself, so their requester reads t("flow.auto").
function flow(j, big) {
  const who = j.created_by || "?";
  const w = jobWorker(j);
  return el("span", { class: "flow" + (big ? " big" : ""), title: t("flow.tooltip", { who: who === "system" ? t("flow.system") : who, env: envLabel(j), title: envTitle(j) }) },
    el("span", { class: "who" }, mini(who, false), who === "system" ? t("flow.auto") : who),
    el("span", { class: "arrow", "aria-label": t("flow.from") }, "→"),
    el("span", { class: "env" + (w ? "" : " unset") }, mini(j.agent, true), agentName(j.agent), machine(w)));
}

function displayState(j) {
  return j.state === "queued" && j.attempt > 1 ? "retrying" : j.state;
}

function statePill(state) {
  const s = STATE[state] || { label: state };
  return el("span", { class: `pill st-${state}` }, t(s.label));
}

function reviewPill(status) {
  return status ? el("span", { class: `pill rv-${status}` }, t(REVIEW[status] || status)) : "";
}

function permTag(p) {
  return p === "workspace_write" ? el("span", { class: "tag write", title: "workspace_write" }, t("permission.write"))
    : el("span", { class: "tag read", title: "read_only" }, t("permission.read"));
}

function avatar(state) {
  const s = STATE[state] || { icon: "?", label: state };
  return el("span", { class: `avatar st-${state}`, title: t(s.label), "aria-label": t(s.label) }, s.icon);
}

let snackTimer = null;
// Keep the renderer for transient UI messages so a language switch can update them.
function message(node, render) {
  node.renderMessage = render;
  node.textContent = render();
}

function toast(render, isError) {
  const s = $("snackbar");
  message(s, render);
  s.classList.toggle("error", !!isError);
  s.hidden = false;
  clearTimeout(snackTimer);
  snackTimer = setTimeout(() => { s.hidden = true; }, isError ? 6000 : 3000);
}

function setStatus(render, isError) {
  message($("status"), render);
  $("status").classList.toggle("error", !!isError);
}

// navigator.clipboard needs a secure context, which plain HTTP on a tailnet
// address is not, so fall back to the older copy command there.
async function copyText(text, status) {
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text);
    } else {
      const ta = el("textarea", { readonly: true, class: "offscreen" });
      ta.value = text;
      (status ? $("reader-dialog") : document.body).append(ta);
      try {
        ta.select();
        if (!document.execCommand("copy")) throw new Error("copy refused");
      } finally {
        ta.remove();
      }
    }
    if (status) message(status, () => t("copy.success"));
    else toast(() => t("copy.success"));
  } catch (_) {
    if (status) message(status, () => t("copy.failure"));
    else toast(() => t("copy.failure"), true);
  }
}

function copyButton(text, label) {
  return el("button", { type: "button", class: "icon-btn", title: t("copy.title"), onclick: () => copyText(text) }, label || t("copy.button"));
}

// --- login -----------------------------------------------------------------

function showLogin(key) {
  view.me = null;
  view.killSwitch = null;
  renderKillSwitch();
  view.lanes = [];
  if (view.laneTab) showLanes(false);
  stopTimer();
  $("app").hidden = true;
  $("logout").hidden = true;
  $("app-lang").hidden = true;
  $("whoami").hidden = true;
  $("tokens-btn").hidden = true;
  if ($("tokens-dialog").open) $("tokens-dialog").close();
  if ($("reader-dialog").open) {
    finishReader(false);
    history.replaceState({ ajqDetail: history.state?.ajqDetail }, "");
  }
  clearTokenResult();
  $("login").hidden = false;
  message($("login-error"), () => key ? t(key) : "");
  document.title = "AJQ";
  $("token").focus();
}

function can(scope) { return !!view.me && view.me.scopes.includes(scope); }
function canStopQueue() { return can("tokens:write") || view.me?.role === "orchestrator"; }

function renderKillSwitch() {
  const engaged = view.killSwitch?.engaged;
  const state = engaged === true ? "killswitch.stopped" : engaged === false ? "killswitch.active" : "killswitch.unknown";
  const status = $("killswitch-state");
  status.textContent = t(state);
  status.className = engaged === true ? "error" : "";
  const { changed_by: by, changed_at: at } = view.killSwitch || {};
  const details = $("killswitch-details");
  details.hidden = !by || !at;
  details.textContent = details.hidden ? "" : t("killswitch.details", { by, at: fmtFull(at) });
  const stop = $("killswitch-stop");
  const release = $("killswitch-release");
  stop.hidden = engaged !== false || !canStopQueue();
  release.hidden = engaged !== true || !can("tokens:write");
  stop.disabled = release.disabled = view.changingKillSwitch;
  const permission = $("killswitch-permission");
  const required = engaged === false && stop.hidden ? "killswitch.stop_permission"
    : engaged === true && release.hidden ? "killswitch.release_permission" : "";
  permission.hidden = !required;
  permission.textContent = required ? t(required) : "";
}

async function refreshKillSwitch(me) {
  const revision = view.killSwitchRevision;
  let state = null;
  try {
    state = await api("/killswitch", "GET");
  } catch (err) {
    if (err instanceof Unauthorized && view.me === me) throw err;
  }
  // A read started before a stop or release can return after the write.
  if (view.me === me && view.killSwitchRevision === revision) {
    view.killSwitch = state;
    renderKillSwitch();
  }
}

async function changeKillSwitch(engaged) {
  if (view.changingKillSwitch || view.killSwitch?.engaged !== !engaged) return;
  if (!(engaged ? canStopQueue() : can("tokens:write"))) return;
  if (!confirm(t(engaged ? "killswitch.confirm_stop" : "killswitch.confirm_release"))) return;
  const me = view.me;
  view.changingKillSwitch = true;
  view.killSwitchRevision++;
  renderKillSwitch();
  try {
    const state = await api("/killswitch", "POST", { engaged });
    if (view.me === me) view.killSwitch = state;
  } catch (err) {
    if (view.me === me) {
      if (err instanceof Unauthorized) handleError(err);
      else toast(() => t("killswitch.action_error") + err.message, true);
    }
  } finally {
    view.changingKillSwitch = false;
    renderKillSwitch();
    if (!$("app").hidden) refresh();
  }
}

function canSubmit() { return can("jobs:create") || can("jobs:propose"); }

function showApp() {
  view.me = null;
  view.killSwitch = null;
  renderKillSwitch();
  $("login").hidden = true;
  $("app").hidden = false;
  $("logout").hidden = false;
  $("app-lang").hidden = false;
  renderFilters();
  refresh();
}

function handleError(err) {
  if (err instanceof Unauthorized) {
    clearToken();
    showLogin(err.key);
    return;
  }
  setStatus(() => t("status.fetch_error") + err.message, true);
}

// --- list ------------------------------------------------------------------

function isFiltered() {
  return view.state || view.root || view.worker !== "*" || view.search.trim();
}

function listLimit() {
  return Math.min(PAGE_SIZE * view.pages, MAX_LIST_LIMIT);
}

function jobListQuery() {
  const filtered = isFiltered();
  const q = new URLSearchParams({ limit: filtered ? "200" : String(listLimit()) });
  if (!filtered) q.set("include_reviews", "true");
  if (view.state) q.set("state", view.state);
  if (view.root) q.set("root_id", view.root);
  return q.toString();
}

function changeLocalFilter(field, value) {
  const previous = jobListQuery();
  if (view[field] !== value) view.pages = 1;
  view[field] = value;
  renderJobs();
  if (jobListQuery() !== previous) refresh();
}

function loadMore() {
  if (isFiltered() || listLimit() >= MAX_LIST_LIMIT || $("more").hidden) return;
  view.pages++;
  $("more").hidden = true;
  refresh();
}

async function refresh() {
  if (view.busy || view.changingKillSwitch) {
    view.refreshPending = true;
    return;
  }
  view.busy = true;
  view.refreshPending = false;
  const q = jobListQuery();
  let killSwitch;
  try {
    if (!view.me) {
      view.me = await api("/whoami");
      $("whoami").textContent = view.me.name;
      $("whoami").hidden = false;
      $("tokens-btn").hidden = false;
      $("new-job").hidden = !canSubmit();
      $("approval-note").hidden = can("jobs:create");
    }
    const me = view.me;
    killSwitch = refreshKillSwitch(me);
    const [jobs, agents, pending, workers, lanes] = await Promise.all([
      api("/jobs?" + q), api("/agents"), api("/jobs?state=awaiting_approval&limit=1000"), api("/workers"), api("/sessions"), killSwitch]);
    if (view.me !== me) return;
    // Snapshot after the requests so scrolling while they were pending is kept.
    const page = document.scrollingElement;
    const pageTop = page.scrollTop;
    const listTop = $("jobs").scrollTop;
    view.workers = workers.workers || [];
    view.lanes = lanes.sessions || [];
    if (view.laneTab) await renderLanes();
    renderWorkers();
    renderWorkerFilter();
    view.jobs = jobs.jobs || [];
    view.byId = new Map(view.jobs.map((j) => [j.id, j]));
    view.agents = agents.agents || [];
    renderAgents(view.agents);
    renderPending((pending.jobs || []).length);
    renderJobs();
    $("jobs").scrollTop = listTop;
    page.scrollTop = pageTop;
    if (view.selected) await renderDetail(view.selected);
    const updated = new Date();
    setStatus(() => t("status.updated") + updated.toLocaleTimeString(currentLang === "ja" ? "ja-JP" : "en-US"));
  } catch (err) {
    handleError(err);
  } finally {
    await killSwitch?.catch(() => {});
    view.busy = false;
  }
  if (!$("app").hidden && (view.refreshPending || jobListQuery() !== q)) return refresh();
  scheduleTimer();
}

function renderAgents(agents) {
  const box = $("agent-list");
  box.replaceChildren();
  const now = Date.now();
  for (const a of agents) {
    const paused = a.paused_until && new Date(a.paused_until).getTime() > now;
    // "稼働可" is hidden on phones (.agent-text); a pause stays visible.
    box.append(el("span", { class: "agent " + (paused ? "paused" : "ok"), title: (paused && a.reason) || "" },
      agentName(a.agent), paused ? t("agent.paused", { time: fmtTime(a.paused_until) }) : el("span", { class: "agent-text" }, t("agent.available"))));
  }
  updateFades();
}

// Show the number of jobs waiting for approval on the filter chip and the tab title.
function renderPending(n) {
  view.pending = n;
  $("pending").querySelector(".count").textContent = n;
  $("pending").classList.toggle("attention", n > 0);
  document.title = (n > 0 ? `(${n}) ` : "") + "AJQ";
}

function renderFilters() {
  for (const c of $("filters").querySelectorAll(".chip")) {
    const on = c.dataset.state === view.state;
    c.classList.toggle("active", on);
    c.setAttribute("aria-pressed", on ? "true" : "false");
  }
}

// The environment filter lists the registered workers plus "not decided yet".
function renderWorkerFilter() {
  const sel = $("worker-filter");
  const names = [...new Set([...view.workers.map((w) => w.name), ...view.jobs.map(jobWorker).filter(Boolean)])].sort();
  const want = [currentLang, "*", ...names, ""].join("\n");
  if (sel.dataset.options !== want) {
    sel.replaceChildren(el("option", { value: "*" }, t("worker.all")),
      ...names.map((n) => el("option", { value: n }, workerName(n) === n ? n : `${workerName(n)} (${n})`)),
      el("option", { value: "" }, t("worker.any")));
    sel.dataset.options = want;
  }
  sel.value = view.worker;
}

function matches(j, words) {
  if (!words.length) return true;
  const hay = [jobTitle(j), envLabel(j), j.id, j.prompt, j.idempotency_key, j.workdir, j.created_by, j.agent, j.kind, j.lease_owner]
    .join("\n").toLowerCase();
  return words.every((w) => hay.includes(w));
}

// Review and fix jobs are listed right under the job they belong to, oldest
// first, so a workflow reads top to bottom.
function ordered(jobs) {
  const shown = new Set(jobs.map((j) => j.id));
  const children = new Map();
  for (const j of jobs) {
    if (j.root_id && shown.has(j.root_id)) {
      if (!children.has(j.root_id)) children.set(j.root_id, []);
      children.get(j.root_id).push(j);
    }
  }
  const out = [];
  for (const j of jobs) {
    if (j.root_id && shown.has(j.root_id)) continue;
    const group = (children.get(j.id) || []).reverse();
    const reviews = group.filter(c => c.kind === "review");
    const open = group.length > 0 && view.expanded.has(j.id);
    out.push([j, { open, reviews: reviews.length, total: group.length }]);
    if (!open) continue;
    // List responses omit verdicts. A fix confirms a change request in that round.
    const fixes = new Set(group.filter(c => c.kind === "fix").map(c => c.review_round));
    for (const c of group) {
      let verdict = "";
      if (c.kind === "review" && c.review_round) {
        if (fixes.has(c.review_round)) verdict = "changes_requested";
        else if (c === reviews.at(-1) && !view.state && !view.search.trim() && view.worker === "*") {
          verdict = j.review_status;
        }
      }
      out.push([c, { child: true, last: c === group.at(-1), verdict }]);
    }
  }
  return out;
}

function visibleJobs() {
  const words = view.search.toLowerCase().split(/\s+/).filter(Boolean);
  return ordered(view.jobs.filter((j) => (view.worker === "*" || jobWorker(j) === view.worker) && matches(j, words)));
}

// errorTag shows why a job failed (error_class, e.g. "timeout") in the list.
// Only failed jobs get it: a job being retried keeps its last error, but its
// state already says it is going again. The message goes in the tooltip as an
// attribute value, never as HTML.
function errorTag(j) {
  if (j.state !== "dead" || !(j.error_class || j.error_message)) return "";
  const msg = (j.error_message || "").slice(0, 300);
  return el("span", { class: "tag err", title: msg ? `${j.error_class || t("detail.error")}: ${msg}` : j.error_class },
    j.error_class || t("detail.error"));
}

function reviewToggle(id, group) {
  const { open, reviews, total } = group;
  const button = el("button", { type: "button", class: "review-toggle", "aria-expanded": String(open),
    onclick: (e) => {
      e.stopPropagation();
      if (open) view.expanded.delete(id);
      else view.expanded.add(id);
      renderJobs();
      const row = Array.from($("jobs").children).find(li => li.dataset.id === id);
      row?.querySelector(".review-toggle")?.focus({ preventScroll: true });
    } }, open ? "▾ " : "▸ ", reviews ? t("job.reviews", { count: reviews }) : t("job.children", { count: total }));
  return button;
}

function jobRow(j, group = {}) {
  const branch = group.child ? (group.last ? " child last" : " child") : group.open ? " parent" : "";
  const kind = kindLabel(j);
  const meta = el("div", { class: "meta" },
    statePill(displayState(j)),
    group.total ? reviewToggle(j.id, group) : "",
    reviewPill(j.kind === "produce" ? j.review_status : group.verdict),
    el("div", { class: "flow-row" }, flow(j)),
    j.tier && j.tier !== "standard" ? el("span", { class: "tag" }, j.tier) : "",
    permTag(j.permission),
    el("span", { class: "tag mono", title: t("detail.workdir_prefix") + j.workdir }, project(j.workdir)),
    j.mode === "resume" && j.kind === "produce" ? el("span", { class: "tag" }, t("job.resume")) : "",
    j.attempt > 1 || j.state === "dead" ? el("span", { class: "tag" }, t("detail.attempt_count", { attempt: j.attempt, max: j.max_attempts })) : "",
    errorTag(j));
  const side = el("div", { class: "side" },
    ago(j.created_at, t("detail.created_prefix")),
    duration(j) ? el("span", {}, t("detail.duration_prefix") + duration(j)) : "");
  if (j.state === "awaiting_approval" && can("jobs:approve")) {
    side.append(el("button", { type: "button", class: "btn approve small",
      onclick: (e) => { e.stopPropagation(); act(j, "approve"); } }, t("action.approve")));
  }
  const li = el("li", { class: "job" + branch + (j.id === view.selected ? " selected" : ""),
    tabindex: "0", "data-id": j.id, title: (j.prompt || "").slice(0, 400) },
    avatar(displayState(j)),
    el("div", { class: "job-main" },
      el("div", { class: "title" }, kind ? el("span", { class: "kind" }, kind + " ·") : "", jobTitle(j)),
      meta),
    side);
  li.addEventListener("click", () => select(j.id));
  li.addEventListener("keydown", (e) => { if (e.target === li && e.key === "Enter") select(j.id); });
  return li;
}

function renderJobs() {
  const list = $("jobs");
  const rows = visibleJobs();
  list.replaceChildren(...rows.map(([j, group]) => jobRow(j, group)));
  $("empty").hidden = rows.length > 0;
  $("empty").textContent = view.jobs.length ? t("jobs.no_match") : t("jobs.empty");
  const limit = listLimit();
  $("more").hidden = !!isFiltered() || limit >= MAX_LIST_LIMIT ||
    view.jobs.filter(j => j.kind !== "review").length < limit;
}

// --- detail ----------------------------------------------------------------

// Opening a job from the list pushes a history entry, so the back button (or
// the back gesture on a phone, where the detail covers the screen) closes it.
function select(id, fromHistory) {
  if (id && view.laneTab) showLanes(false);
  const prev = view.selected;
  view.selected = id;
  if (!fromHistory) {
    const url = id ? "#job=" + encodeURIComponent(id) : location.pathname + location.search;
    if (id && !prev) history.pushState({ ajqDetail: true }, "", url);
    else history.replaceState(id ? history.state : null, "", url);
  }
  for (const li of $("jobs").children) li.classList.toggle("selected", li.dataset.id === id);
  document.body.classList.toggle("sheet-open", !!id);
  if (!id) { $("detail").hidden = true; return; }
  const row = $("jobs").querySelector(`li[data-id="${CSS.escape(id)}"]`);
  if (row) row.scrollIntoView({ block: "nearest" });
  renderDetail(id).catch(handleError);
}

function closeDetail() {
  if (history.state && history.state.ajqDetail) history.back(); // popstate closes it
  else select("");
}

// Moves the selection up or down the visible list (keyboard j/k).
function step(delta) {
  const rows = [...$("jobs").children];
  if (!rows.length) return;
  const i = rows.findIndex((li) => li.dataset.id === view.selected);
  const next = i < 0 ? (delta > 0 ? 0 : rows.length - 1) : Math.min(rows.length - 1, Math.max(0, i + delta));
  select(rows[next].dataset.id);
}

function setRoot(root) {
  if (view.root !== root) view.pages = 1;
  view.root = root;
  if (root) view.expanded.add(root);
  if (isFiltered()) $("more").hidden = true;
  $("root-filter").hidden = !root;
  $("root-id").textContent = root ? shortID(root) : "";
  refresh();
}

function setState(state) {
  if (view.state !== state) view.pages = 1;
  view.state = state;
  if (isFiltered()) $("more").hidden = true;
  renderFilters();
  refresh();
}

function parseResult(raw) {
  if (raw === undefined || raw === null) return null;
  if (typeof raw !== "string") return raw;
  try { return JSON.parse(raw); } catch (_) { return raw; }
}

function pretty(raw) {
  if (raw === undefined || raw === null) return "";
  const v = parseResult(raw);
  return typeof v === "string" ? v : JSON.stringify(v, null, 2);
}

// --- minimal Markdown for answers ---
// Agents answer in Markdown, so the answer is shown with a small subset of it:
// paragraphs, headings (as bold lines), lists, fenced code, `code`, **bold**
// and rules. Everything else stays as plain text; links are not made (no
// href built from job text). The text is untrusted, so this only builds
// elements with el(), which writes text nodes; it never uses innerHTML.

function inlineMd(text) {
  const out = [];
  const re = /`([^`\n]+)`|\*\*([^*\n]+?)\*\*/g;
  let last = 0;
  let m;
  while ((m = re.exec(text))) {
    if (m.index > last) out.push(text.slice(last, m.index));
    out.push(m[1] !== undefined ? el("code", null, m[1]) : el("strong", null, m[2]));
    last = re.lastIndex;
  }
  if (last < text.length) out.push(text.slice(last));
  return out;
}

function markdown(src) {
  const lines = String(src).replace(/\r\n?/g, "\n").split("\n");
  const blocks = [];
  let para = [];
  let list = null;
  const flushPara = () => { if (para.length) blocks.push(el("p", null, ...inlineMd(para.join("\n")))); para = []; };
  const flushList = () => { if (list) blocks.push(list); list = null; };
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const fence = line.match(/^\s*(```|~~~)/);
    if (fence) {
      flushPara(); flushList();
      const body = [];
      for (i++; i < lines.length && !lines[i].trim().startsWith(fence[1]); i++) body.push(lines[i]);
      blocks.push(el("pre", null, el("code", null, body.join("\n"))));
      continue;
    }
    if (/^\s*([-*_])(\s*\1){2,}\s*$/.test(line)) { flushPara(); flushList(); blocks.push(el("hr")); continue; }
    const item = line.match(/^\s*(?:([-*+])|(\d{1,9})[.)])\s+(.*)$/);
    if (item) {
      flushPara();
      const tag = item[1] ? "UL" : "OL";
      if (!list || list.tagName !== tag) {
        flushList();
        list = el(tag.toLowerCase(), item[2] && item[2] !== "1" ? { start: item[2] } : null);
      }
      list.append(el("li", null, ...inlineMd(item[3])));
      continue;
    }
    const head = line.match(/^#{1,6}\s+(.*)$/);
    if (head) { flushPara(); flushList(); blocks.push(el("p", { class: "md-h" }, ...inlineMd(head[1]))); continue; }
    if (!line.trim()) { flushPara(); flushList(); continue; }
    if (list && /^\s{2,}\S/.test(line)) { list.lastChild.append("\n", ...inlineMd(line.trim())); continue; } // item continued
    flushList();
    para.push(line);
  }
  flushPara(); flushList();
  return blocks;
}

// The detail panel is replaced on every refresh. A reader owns its
// opening snapshot and lives outside that panel.
let reader = null;

function readerButton(kind, text) {
  const label = t(kind === "result_json" ? "reader.result_json" : "reader.open");
  return el("button", { type: "button", class: "icon-btn", "data-reader": kind,
    "aria-label": kind === "result_json" ? label : label + ": " + t(`detail.${kind}`),
    onclick: () => openReader(kind, text) }, label);
}

function openReader(kind, text, fromHistory = false) {
  reader = { kind, text: String(text), id: view.selected };
  $("reader-title").textContent = t(`detail.${kind}`);
  const body = $("reader-content");
  body.className = kind === "answer" ? "md" : "";
  body.replaceChildren(...(kind === "answer" ? markdown(text) : [el("pre", null, text)]));
  body.scrollTop = 0;
  message($("reader-status"), () => "");
  if (!fromHistory) history.pushState({ ...history.state, ajqReader: kind }, "");
  $("reader-dialog").showModal();
  $("reader-close").focus();
}

function finishReader(restoreFocus = true) {
  const snapshot = reader;
  reader = null;
  $("reader-dialog").close();
  $("reader-content").replaceChildren();
  message($("reader-status"), () => "");
  if (restoreFocus && snapshot?.id === view.selected) {
    const trigger = $("detail").querySelector(`[data-reader="${snapshot.kind}"]`);
    (trigger || $("detail")).focus({ preventScroll: true });
  }
}

function closeReader() {
  if (history.state?.ajqReader) history.back();
  else finishReader();
}

function readerText(j, kind) {
  if (kind === "prompt") return j.prompt;
  if (kind === "result_json") return j.result_json == null ? null : pretty(j.result_json);
  if (kind === "answer") return parseResult(j.result_json)?.text;
}

async function renderDetail(id) {
  const [j, ev] = await Promise.all([api("/jobs/" + encodeURIComponent(id)), api("/jobs/" + encodeURIComponent(id) + "/events")]);
  if (view.selected !== id) return;
  if (j.lane_id && j.generation_id) {
    const lane = await api("/sessions/" + encodeURIComponent(j.lane_id));
    j.generation = lane.generations.find(g => g.id === j.generation_id)?.generation;
    if (view.selected !== id) return;
  }
  view.detail = { id, j, ev };
  drawDetail(id, j, ev);
  const kind = history.state?.ajqReader;
  if (kind && !reader && !$("app").hidden) {
    const text = readerText(j, kind);
    if (text != null) openReader(kind, text, true);
  }
}

function drawDetail(id, j, ev) {
  if (view.selected !== id) return; // the user picked another job meanwhile
  // Keep the reader's place when the auto refresh redraws the panel.
  const box = $("detail");
  const sameJob = box.dataset.id === id;
  const keepScroll = sameJob ? box.scrollTop : 0;
  const answerTop = sameJob ? box.querySelector(".answer")?.scrollTop : 0;
  const root = j.root_id || j.id;
  const kind = kindLabel(j);

  const rows = [
    ["ID", el("span", {}, el("span", { class: "mono" }, j.id), " ", copyButton(j.id))],
    ["Tier", j.tier || "standard"],
    [t("detail.model"), j.model || ""],
    [t("detail.actual_model"), j.result_json?.model
      ? j.result_json.model + (j.result_json.model_source === "cli" ? t("detail.reported") : t("detail.requested"))
      : j.resolved_model ? j.resolved_model + t("detail.requested") : j.attempt ? t("detail.default") : t("detail.unavailable")],
    [t("detail.kind"), `${j.kind} / ${j.mode} / ${j.permission}` + (j.kind === "produce" ? (j.auto_review ? t("detail.auto_review") : t("detail.no_review")) : "")],
    [t("detail.environment"), `${envLabel(j)}(${envTitle(j)})`],
    [t("detail.agent"), agentName(j.agent) + (j.review_agent ? t("detail.reviewer", { agent: agentName(j.review_agent) }) : "")],
    [t("detail.review"), j.review_status ? t("detail.review_count", { status: t(REVIEW[j.review_status] || j.review_status), round: j.review_round, max: j.max_review_rounds }) : ""],
    [t("detail.attempt"), `${j.attempt}/${j.max_attempts}`],
    [t("detail.lease"), j.state === "running" && j.lease_until ? `${j.lease_owner} 〜${fmtTime(j.lease_until)}` : ""],
    [t("detail.workdir"), el("span", { class: "mono" }, j.workdir)],
    [t("detail.session"), j.agent_session_id ? el("span", {}, el("span", { class: "mono" }, j.agent_session_id), " ", copyButton(j.agent_session_id)) : ""],
    [t("detail.key"), el("span", { class: "mono" }, j.idempotency_key)],
    [t("detail.created"), `${fmtTime(j.created_at)}(${j.created_by})`],
    [t("detail.started"), fmtTime(j.started_at)],
    [t("detail.finished"), fmtTime(j.finished_at)],
    [t("detail.duration"), duration(j)],
    [t("detail.next"), fmtTime(j.not_before)],
  ];
  if (j.budget_usage) {
    const { runtime_ms, claims, same_cause } = j.budget_usage;
    const causes = Object.keys(same_cause).sort().map(cause => `${cause} × ${same_cause[cause]}`);
    rows.push([t("detail.budget_usage"), el("div", {},
      el("div", {}, t("detail.budget_totals", { runtime: fmtDur(runtime_ms), claims })),
      el("div", {}, t("detail.budget_causes", { causes: causes.join(", ") || t("detail.budget_no_causes") })))]);
  }
  const dl = el("dl");
  for (const [k, v] of rows) if (v) dl.append(el("dt", {}, k), el("dd", {}, v));

  const actions = el("div", { class: "actions" },
    j.state === "awaiting_approval" && can("jobs:approve")
      ? el("button", { type: "button", class: "btn approve", title: t("action.approve_key"), onclick: () => act(j, "approve") }, t("action.approve_run")) : "",
    !TERMINAL.has(j.state) && can("jobs:cancel")
      ? el("button", { type: "button", class: "btn danger", onclick: () => act(j, "cancel") }, t("action.cancel")) : "",
    j.agent_session_id && TERMINAL.has(j.state) && canSubmit()
      ? el("button", { type: "button", class: "btn tonal", title: t("action.resume_title"), onclick: () => openNewJob(j, true) }, t("action.resume")) : "",
    j.kind === "produce" && canSubmit()
      ? el("button", { type: "button", class: "btn outlined", onclick: () => openNewJob(j, false) }, t("action.duplicate")) : "");

  const parts = [
    el("div", { class: "detail-head" },
      avatar(displayState(j)),
      // Clamped to two lines by CSS; the full text is in the tooltip and the prompt below.
      el("h2", { title: (kind ? kind + " · " : "") + jobTitle(j) }, kind ? kind + " · " : "", jobTitle(j)),
      el("button", { type: "button", class: "icon-btn", title: t("action.close_key"), "aria-label": t("action.close"), onclick: closeDetail }, "✕")),
    el("div", { class: "detail-sub" },
      statePill(displayState(j)), reviewPill(j.review_status),
      el("div", { class: "flow-row" }, flow(j, true)), permTag(j.permission),
      el("span", { class: "tag mono", title: t("detail.workdir_prefix") + j.workdir }, project(j.workdir)),
      el("span", { class: "muted small" }, ago(j.created_at, t("detail.created_prefix"), t("detail.registered")))),
    el("div", { class: "detail-nav" },
      el("button", { type: "button", class: "btn text small", onclick: () => setRoot(root) }, t("detail.workflow")),
      j.parent_id ? el("button", { type: "button", class: "btn text small", onclick: () => select(j.parent_id) }, t("detail.parent")) : ""),
  ];
  if (j.lane_id) {
    parts.push(el("button", { class: "btn text", onclick: () => showLanes(true, j.lane_id) },
      t("lane.tab") + " · " + j.lane_id + (j.generation ? " #" + j.generation : "")));
    if (j.session_preamble) parts.push(laneDisclosure("lane.pre", j.session_preamble));
    if (j.result_json?.session_signal) parts.push(laneDisclosure("lane.signal", pretty(j.result_json.session_signal)));
  } else if (j.agent_session_id && TERMINAL.has(j.state) && canManage(j.created_by)) {
    actions.append(el("button", {class:"btn text", onclick: () => adoptSession(j)}, t("lane.adopt")));
  }
  if (actions.childElementCount) parts.push(actions);
  if (j.state === "awaiting_approval") {
    parts.push(el("p", { class: "note" }, t("detail.approval_note")));
  }
  if (j.state === "awaiting_approval" || j.state === "queued") {
    const r = whoCanRun(j.agent, j.target_worker);
    parts.push(el("p", { class: "hint " + (r.ok ? "ok" : "warn") }, (r.ok ? "✓ " : "⚠ ") + r.text));
  }
  if (j.error_class || j.error_message) {
    parts.push(el("h3", {}, t("detail.error")), el("pre", { class: "error" }, [j.error_class, j.error_message].filter(Boolean).join(": ")));
  }
  const result = parseResult(j.result_json);
  const answer = result && typeof result === "object" ? result.text : "";
  if (answer) {
    parts.push(el("h3", {}, t("detail.answer"), copyButton(answer), readerButton("answer", answer)), el("div", { class: "answer md" }, ...markdown(answer)));
  }
  if (result && typeof result === "object" && Array.isArray(result.artifacts) && result.artifacts.length) {
    const list = el("ul", { class: "artifacts" });
    for (const a of result.artifacts) list.append(el("li", {}, el("span", { class: "mono" }, a.path), a.bytes !== undefined ? t("detail.bytes", { bytes: a.bytes }) : ""));
    parts.push(el("h3", {}, t("detail.artifacts")), list);
    if (result.artifact_dir) parts.push(el("p", { class: "muted mono" }, result.artifact_dir));
  }
  parts.push(el("h3", {}, t("detail.prompt"), copyButton(j.prompt), readerButton("prompt", j.prompt)), el("pre", {}, j.prompt));
  if (j.expected_artifacts && j.expected_artifacts.length) {
    parts.push(el("h3", {}, t("detail.expected")), el("pre", {}, j.expected_artifacts.join("\n")));
  }
  parts.push(el("h3", {}, t("detail.details")), dl);
  if (j.result_json != null) {
    parts.push(el("div", { class: "actions" }, readerButton("result_json", pretty(j.result_json))));
  }

  const evList = el("ol", { class: "events" });
  for (const e of ev.events || []) {
    const trans = e.from_state || e.to_state ? ` ${e.from_state || "∅"} → ${e.to_state || "∅"}` : "";
    const li = el("li", {},
      el("span", { class: "muted" }, fmtTime(e.at)), " ",
      el("strong", {}, e.type), trans,
      e.attempt ? t("detail.event_attempt", { attempt: e.attempt }) : "", ` — ${e.actor}`);
    if (e.detail) li.append(el("pre", {}, pretty(e.detail)));
    evList.append(li);
  }
  parts.push(el("h3", {}, t("detail.events", { count: (ev.events || []).length })), evList);

  box.replaceChildren(...parts);
  box.dataset.id = id;
  box.hidden = false;
  box.scrollTop = keepScroll;
  const answerBox = box.querySelector(".answer");
  if (answerBox && answerTop) answerBox.scrollTop = answerTop;
}

// --- actions ---------------------------------------------------------------

// The confirmation repeats what will run, because approving starts an agent.
async function act(j, action) {
  const where = jobWorker(j) ? `${envLabel(j)}(${jobWorker(j)})` : t("action.any_worker", { env: envLabel(j), agent: agentName(j.agent) });
  const run = whoCanRun(j.agent, j.target_worker);
  const what = t("action.summary", { title: jobTitle(j), where, warning: run.ok ? "" : "⚠ ", run: run.text, kind: j.kind, mode: j.mode, permission: j.permission, workdir: j.workdir, id: j.id });
  const question = action === "approve"
    ? t("action.confirm_approve", { what, prompt: firstLine(j.prompt).slice(0, 200) })
    : t("action.confirm_cancel", { what }) +
      (j.root_id ? t("action.escalate")
                 : t("action.cancel_children"));
  if (!confirm(question)) return;
  try {
    await api("/jobs/" + encodeURIComponent(j.id) + "/" + action, "POST");
    toast(() => (action === "approve" ? t("action.approved") : t("action.cancelled")) + jobTitle(j));
  } catch (err) {
    if (err instanceof Unauthorized) return handleError(err);
    toast(() => (action === "approve" ? t("action.approve") : t("action.cancel")) + t("action.failed") + err.message, true);
    return;
  }
  refresh();
}

// --- new job ---------------------------------------------------------------

// A fresh key per opened form, so pressing submit twice registers one job.
function newKey() {
  const d = new Date();
  return `ui-${d.getFullYear()}${pad(d.getMonth() + 1)}${pad(d.getDate())}-${pad(d.getHours())}${pad(d.getMinutes())}${pad(d.getSeconds())}-` +
    Math.random().toString(36).slice(2, 8);
}

function fillOptions(select, values, current, label = (v) => v) {
  select.replaceChildren(...values.map((v) => el("option", { value: v }, label(v))));
  select.value = current;
}

// openNewJob opens the submit form, empty or copied from job src. With resume,
// the new job continues src's agent session instead of starting a new one.
function openNewJob(src, resume) {
  const f = $("job-form");
  const recent = view.jobs.filter((j) => j.kind === "produce");
  const base = src || recent[0] || {};
  const agents = [...new Set([...KNOWN_AGENTS, ...view.agents.map((a) => a.agent), base.agent].filter(Boolean))];
  fillOptions(f.agent, agents, base.agent || "claude", agentName);
  fillModelLists();
  f.agent.disabled = !!resume; // a session belongs to one CLI
  f.tier.value = src?.tier || "standard";
  f.model.value = src?.model || "";
  f.permission.value = base.permission || "read_only";
  // A workdir and a session live on one machine, so a copy or a continuation
  // defaults to the worker that ran the original.
  const target = src ? (src.target_worker || src.lease_owner || "") : "";
  const names = [...new Set([...view.workers.map((w) => w.name), target].filter(Boolean))];
  // One registered worker: it is the only choice (the server would fill it in
  // anyway). Two or more: the user must pick one, as the server requires.
  const opts = names.map((n) => el("option", { value: n }, workerName(n) === n ? n : `${workerName(n)} (${n})`));
  if (names.length !== 1) {
    const key = names.length ? "job.choose_worker" : "job.no_workers";
    opts.unshift(el("option", { value: "", disabled: true, "data-i18n": key }, t(key)));
  }
  f.target_worker.replaceChildren(...opts);
  f.target_worker.required = names.length > 1;
  f.target_worker.value = target || (names.length === 1 ? names[0] : "");
  updateTargetHint();
  f.workdir.value = base.workdir || "";
  $("workdirs").replaceChildren(...[...new Set(view.jobs.map((j) => j.workdir))].map((w) => el("option", { value: w })));
  f.elements.title.value = src ? (resume ? t("job.continue_prefix") + jobTitle(src) : jobTitle(src)).slice(0, 200) : "";
  f.prompt.value = src && !resume ? src.prompt : "";
  f.auto_review.checked = src ? !!src.auto_review : true;
  f.require_approval.checked = true;
  f.require_approval.disabled = !can("jobs:create"); // propose-only tokens always wait
  f.review_agent.value = (src && src.review_agent) || "";
  f.max_attempts.value = (src && src.max_attempts) || 3;
  f.max_review_rounds.value = (src && src.max_review_rounds) || 2;
  f.expected_artifacts.value = src && src.expected_artifacts ? src.expected_artifacts.join("\n") : "";
  f.output_schema.value = src && src.output_schema ? pretty(src.output_schema) : "";
  f.dataset.key = newKey();
  f.dataset.session = resume && !src.lane_id ? src.agent_session_id : "";
  f.lane.replaceChildren(el("option", {value:""}, t("lane.choose")), ...view.lanes.filter(l => l.state !== "closed").map(l =>
    el("option", {value:l.id}, [l.project, agentName(l.agent), l.role].join(" / "))));
  f.lane.value = resume && src.lane_id ? src.lane_id : "";
  if (resume && src.lane_id && !f.lane.value) return handleError(new Error("lane_closed"));
  f.lane.disabled = !!resume;
  f.project.value = f.lane_role.value = "";
  chooseLane(f);
  const title = $("job-form-title");
  title.dataset.i18n = resume ? "job.resume_title" : (src ? "job.duplicate_title" : "job.new");
  title.textContent = t(title.dataset.i18n);
  $("resume-note").hidden = !f.dataset.session;
  $("resume-session").textContent = f.dataset.session;
  message($("job-form-error"), () => "");
  $("job-dialog").showModal();
  (src ? f.prompt : f.elements.title).focus();
}

function updateTargetHint() {
  const f = $("job-form");
  fillModelLists(f.target_worker.value || "");
  f.model.setAttribute("list", "models-" + f.agent.value);
  const r = whoCanRun(f.agent.value, f.target_worker.value, true);
  const h = $("target-hint");
  h.textContent = (r.ok ? "✓ " : "⚠ ") + r.text;
  h.className = "hint wide " + (r.ok ? "ok" : "warn");
}

function readJobForm() {
  const f = $("job-form");
  const job = {
    idempotency_key: f.dataset.key,
    kind: "produce",
    agent: f.agent.value,
    mode: f.dataset.session ? "resume" : "new",
    tier: f.tier.value,
    permission: f.permission.value,
    workdir: f.workdir.value.trim(),
    prompt: f.prompt.value,
    auto_review: f.auto_review.checked,
    max_attempts: Number(f.max_attempts.value) || 0,
    max_review_rounds: Number(f.max_review_rounds.value) || 0,
    require_approval: f.require_approval.checked || f.require_approval.disabled,
  };
  if (f.model.value.trim()) job.model = f.model.value.trim();
  if (f.elements.title.value.trim()) job.title = f.elements.title.value.trim();
  if (f.project.value.trim()) job.session = { project:f.project.value.trim(), role:f.lane_role.value.trim() || "main" };
  if (f.dataset.session) job.agent_session_id = f.dataset.session;
  if (f.target_worker.value) job.target_worker = f.target_worker.value;
  if (f.review_agent.value.trim()) job.review_agent = f.review_agent.value.trim();
  const arts = f.expected_artifacts.value.split(/\r?\n/).map((s) => s.trim()).filter(Boolean);
  if (arts.length) job.expected_artifacts = arts;
  if (f.output_schema.value.trim()) {
    try { job.output_schema = JSON.parse(f.output_schema.value); } catch (_) { throw new SyntaxError("job.bad_schema"); }
  }
  return job;
}

async function submitJob(e) {
  e.preventDefault();
  const f = $("job-form");
  let job;
  try { job = readJobForm(); } catch (err) { message($("job-form-error"), () => err instanceof SyntaxError ? t(err.message) : err.message); return; }
  const what = t("job.summary", { agent: agentName(job.agent), worker: job.target_worker ? workerName(job.target_worker) : t("job.anywhere"), mode: job.mode, permission: job.permission, workdir: job.workdir }) +
    t("job.immediate");
  if (!job.require_approval && !confirm(t("job.confirm") + what)) return;
  f.submit_btn.disabled = true;
  try {
    const j = await api("/jobs", "POST", job);
    $("job-dialog").close();
    toast(() => t("job.submitted", { state: t((STATE[j.state] || {}).label || j.state), title: jobTitle(j) }));
    select(j.id);
    refresh();
  } catch (err) {
    if (err instanceof Unauthorized) { $("job-dialog").close(); return handleError(err); }
    message($("job-form-error"), () => t("job.submit_error") + err.message);
  } finally {
    f.submit_btn.disabled = false;
  }
}

// The header is sticky and its height varies (agent chips wrap on desktop,
// phones differ), so CSS reads the real height from --appbar-h.
function trackAppbarHeight() {
  const bar = document.querySelector(".appbar");
  if (!bar || typeof ResizeObserver === "undefined") return;
  const set = () => document.documentElement.style.setProperty("--appbar-h", bar.offsetHeight + "px");
  new ResizeObserver(set).observe(bar);
  set();
}

// --- keyboard --------------------------------------------------------------

function onKey(e) {
  if ($("app").hidden || document.querySelector("dialog[open]") || e.ctrlKey || e.metaKey || e.altKey) return;
  const t = e.target;
  if (t instanceof HTMLInputElement || t instanceof HTMLTextAreaElement || t instanceof HTMLSelectElement) {
    if (e.key === "Escape" && t.id === "search") { t.value = ""; changeLocalFilter("search", ""); t.blur(); }
    return;
  }
  const keys = {
    j: () => step(1), ArrowDown: () => step(1),
    k: () => step(-1), ArrowUp: () => step(-1),
    Escape: () => closeDetail(),
    "/": () => $("search").focus(),
    r: () => refresh(),
    n: () => { if (canSubmit()) openNewJob(null, false); },
    a: () => { const b = $("detail").querySelector("button.approve"); if (b && !$("detail").hidden) b.click(); },
    "?": () => $("help").toggleAttribute("hidden"),
  };
  const f = keys[e.key];
  if (f) { e.preventDefault(); f(); }
}

// --- timer -----------------------------------------------------------------

function stopTimer() { clearTimeout(view.timer); view.timer = null; }

function scheduleTimer() {
  stopTimer();
  if ($("auto").checked && !$("app").hidden && !document.hidden) view.timer = setTimeout(refresh, 60000);
}

function changeLanguage(lang) {
  const page = document.scrollingElement;
  const pageTop = page.scrollTop;
  const listTop = $("jobs").scrollTop;
  const dialog = document.querySelector("dialog[open]");
  const dialogTop = dialog?.scrollTop;
  setLang(lang);
  for (const id of ["login-error", "status", "snackbar", "job-form-error"]) {
    const node = $(id);
    if (node.renderMessage) node.textContent = node.renderMessage();
  }
  if (!$("app").hidden) {
    renderKillSwitch();
    renderWorkers();
    renderWorkerFilter();
    renderAgents(view.agents);
    if (view.laneTab) renderLanes().catch(handleError);
    renderPending(view.pending);
    renderJobs();
    if ($("job-dialog").open) updateTargetHint();
    if ($("workers-dialog").open) {
      $("worker-cards").replaceChildren(...view.workers.map(workerCard));
    }
    if ($("tokens-dialog").open) {
      $("token-cards").replaceChildren(...view.tokens.map(tokenCard));
      updateTokenForm();
    }
    if (view.detail?.id === view.selected) drawDetail(view.selected, view.detail.j, view.detail.ev);
    $("jobs").scrollTop = listTop;
    page.scrollTop = pageTop;
    if (dialog) dialog.scrollTop = dialogTop;
  }
}

// --- start -----------------------------------------------------------------

document.addEventListener("DOMContentLoaded", () => {
  for (const id of ["app-lang", "login-lang", "job-lang", "workers-lang", "tokens-lang"]) {
    $(id).addEventListener("change", e => changeLanguage(e.target.value));
  }
  $("login-form").addEventListener("submit", (e) => {
    e.preventDefault();
    const t = $("token").value.trim();
    $("token").value = "";
    if (!t) return;
    setToken(t, $("remember").checked);
    showApp();
  });
  $("logout").addEventListener("click", () => { clearToken(); showLogin(""); });
  for (const c of $("filters").querySelectorAll(".chip")) {
    c.addEventListener("click", () => setState(c.dataset.state === view.state && c.dataset.state ? "" : c.dataset.state));
  }
  $("worker-filter").addEventListener("change", (e) => { changeLocalFilter("worker", e.target.value); });
  $("search").addEventListener("input", (e) => { changeLocalFilter("search", e.target.value); });
  $("root-clear").addEventListener("click", () => setRoot(""));
  $("refresh").addEventListener("click", refresh);
  $("killswitch-stop").addEventListener("click", () => changeKillSwitch(true));
  $("killswitch-release").addEventListener("click", () => changeKillSwitch(false));
  $("more").addEventListener("click", loadMore);
  $("help-btn").addEventListener("click", () => $("help").toggleAttribute("hidden"));
  $("auto").addEventListener("change", scheduleTimer);
  $("new-job").addEventListener("click", () => openNewJob(null, false));
  $("lane-tab").addEventListener("click", () => showLanes(!view.laneTab));
  $("job-form").lane.addEventListener("change", () => chooseLane($("job-form")));
  $("job-form").addEventListener("submit", submitJob);
  $("job-form").agent.addEventListener("change", updateTargetHint);
  $("job-form").target_worker.addEventListener("change", updateTargetHint);
  $("job-cancel").addEventListener("click", () => $("job-dialog").close());
  $("workers").addEventListener("click", openWorkers);
  $("tokens-btn").addEventListener("click", openTokens);
  $("tokens-close").addEventListener("click", () => $("tokens-dialog").close());
  $("tokens-dialog").addEventListener("close", clearTokenResult);
  $("token-form").addEventListener("submit", issueToken);
  $("token-form").addEventListener("change", updateTokenForm);
  $("token-copy").addEventListener("click", copyToken);
  $("token-done").addEventListener("click", clearTokenResult);
  $("notify-form").addEventListener("submit", saveNotify);
  $("notify-test").addEventListener("click", testNotify);
  watchFade($("filters"));
  watchFade($("agents"));
  $("reader-close").addEventListener("click", closeReader);
  $("reader-copy").addEventListener("click", () => { if (reader) copyText(reader.text, $("reader-status")); });
  $("reader-dialog").addEventListener("cancel", e => { e.preventDefault(); closeReader(); });
  $("workers-close").addEventListener("click", () => $("workers-dialog").close());
  document.addEventListener("keydown", onKey);
  trackAppbarHeight();
  window.addEventListener("popstate", () => {
    const h = location.hash.match(/^#job=(.+)$/);
    const id = h ? decodeURIComponent(h[1]) : "";
    if (reader) {
      finishReader(id === view.selected);
      if (id === view.selected && !history.state?.ajqReader) return;
    }
    select(id, true);
  });
  document.addEventListener("visibilitychange", () => { if (!document.hidden && !$("app").hidden) refresh(); else stopTimer(); });

  const m = location.hash.match(/^#job=(.+)$/);
  if (m) { view.selected = decodeURIComponent(m[1]); document.body.classList.add("sheet-open"); }
  if (getToken()) showApp(); else showLogin("");
});

// Session lanes
function chooseLane(f) {
  const l = view.lanes.find(x => x.id === f.lane.value);
  f.project.disabled = f.lane_role.disabled = f.agent.disabled =
    f.target_worker.disabled = f.workdir.disabled = !!l || !!f.dataset.session;
  f.project.value = l?.project || "";
  f.lane_role.value = l?.role || "";
  if (l) {
    f.agent.value = l.agent;
    f.target_worker.value = l.target_worker;
    f.workdir.value = l.workdir;
  }
  updateTargetHint();
}

function showLanes(on, id = "") {
  if (on && view.selected) select("");
  view.laneTab = on;
  view.laneID = id;
  $("lane-panel").hidden = !on;
  $("job-panel").hidden = on;
  $("lane-tab").setAttribute("aria-pressed", String(on));
  $("lane-tab").classList.toggle("active", on);
  if (on) renderLanes().catch(handleError);
}
function laneDisclosure(key, text) {
  return el("details", {"data-key":key}, el("summary", {}, t(key)), el("pre", {}, text));
}
// Lane changes need jobs:create and the lane's creator or the owner (see
// laneAdmin in sessions.go). Approvers holding jobs:create are unlimited,
// because limited approvers cannot also submit.
function canManage(creator) {
  return can("jobs:create") && (creator === view.me.name || can("tokens:write") || can("jobs:approve"));
}
function laneActions(l) {
  if (!canManage(l.created_by) || l.state === "closed") return [];
  const actions = ["edit"];
  if (l.state === "active" && !l.rotation_request) actions.push("rotate");
  if (l.state === "blocked") actions.push("retry", "replace");
  if (l.state !== "rotating") actions.push("close");
  return actions;
}
async function adoptSession(j) {
  const project = prompt(t("lane.project"));
  if (!project) return;
  const role = prompt(t("lane.role"), "main");
  if (!role) return;
  try {
    const l = await api("/sessions","POST",{project,role,agent:j.agent,adopt_session_id:j.agent_session_id});
    showLanes(true,l.id);
    refresh();
  } catch (err) { handleError(err); }
}
async function changeLane(l, action) {
  let path = "/sessions/" + encodeURIComponent(l.id), method = "POST", body = {};
  if (action === "edit") {
    body.charter = prompt(t("lane.charter"),l.charter);
    if (body.charter === null) return;
    method = "PUT";
  } else if (action === "close") {
    if (!confirm(t("lane.close") + " · " + l.project + "/" + l.role)) return;
    path += "/close";
  } else {
    body.detail = prompt(t("lane.reason"));
    if (!body.detail?.trim()) return;
    if (action === "rotate") {
      path += "/rotate";
      body.handoff = prompt(t("lane.source"), "agent");
      if (!body.handoff) return;
      body.target_worker = prompt(t("job.worker_label"),l.target_worker);
      if (!body.target_worker) return;
      body.workdir = prompt(t("job.workdir"),l.workdir);
      if (!body.workdir) return;
    } else {
      path += "/unblock";
      body.action = action === "retry" ? "retry" : "rotate";
    }
  }
  try { await api(path,method,body); await renderLanes(); refresh(); }
  catch (err) { handleError(err); }
}
function laneRow(l) {
  const g = l.current_generation;
  const warnings = [
    g.degraded && t("lane.degraded"), !l.online && t("worker.offline"),
    l.consecutive_failures >= l.policy.warn_after_failures && t("lane.failures") + " " + l.consecutive_failures,
    l.rotation_request && t("lane.pending")
  ].filter(Boolean);
  return el("div", {class:"lane-row"},
    el("button",{class:"btn tonal",onclick:()=>showLanes(true,l.id)},l.role + " · " + agentName(l.agent) + "@" + workerName(l.target_worker)),
    el("span",{class:"tag"},l.state), el("code",{},l.workdir),
    "#" + g.generation + " · " + t("lane.jobs") + " " + g.job_count,
    g.agent_session_id ? el("span",{},g.agent_session_id.slice(0,8),copyButton(g.agent_session_id)) : "",
    fmtTime(g.last_used_at), t("state.queued") + " " + l.queued + " · " + t("state.running") + " " + l.running,
    warnings.length ? el("strong",{class:"warn"},"⚠ " + warnings.join(" · ")) : "");
}
function laneJobLink(id, text) {
  return el("button",{class:"btn text",onclick:()=>select(id)},text || id);
}
async function renderLanes() {
  const panel = $("lane-panel"), id = view.laneID;
  const nodes = [];
  if (!id) {
    let project;
    for (const l of view.lanes) {
      if (project !== l.project) nodes.push(el("h2",{},project = l.project));
      nodes.push(laneRow(l));
    }
    if (!nodes.length) nodes.push(el("p",{},t("lane.empty")));
  } else {
    const path = "/sessions/" + encodeURIComponent(id);
    const [l, list, history] = await Promise.all([api(path),api("/jobs?limit=1000&lane_id="+encodeURIComponent(id)),api(path+"/events")]);
    if (view.laneID !== id || !view.laneTab) return;
    nodes.push(el("button",{class:"btn text",onclick:()=>showLanes(true)},"← "+t("lane.tab")),
      el("h2",{},l.project),laneRow(l),el("h3",{},t("lane.charter")),el("pre",{},l.charter));
    if (l.blocked_reason) nodes.push(el("p",{class:"warn"},l.blocked_reason.reason+" · "+t("lane.block")));
    if (l.rotation_request) nodes.push(laneDisclosure("lane.pending",pretty(l.rotation_request)));
    nodes.push(el("div",{class:"actions"},...laneActions(l).map(a =>
      el("button",{class:"btn outlined",onclick:()=>changeLane(l,a)},t(`lane.${a}`)))));
    const addJobs = gen => {
      for (const j of list.jobs.filter(j => j.generation_id === gen))
        nodes.push(el("div",{},laneJobLink(j.id,jobTitle(j)),statePill(displayState(j))));
    };
    if (list.jobs.some(j => !j.generation_id)) { nodes.push(el("h3",{},t("lane.unbound"))); addJobs(undefined); }
    for (const g of l.generations) {
      nodes.push(el("h3",{},t("lane.generation")+" "+g.generation+" · "+g.state+" · "+g.switch_trigger),
        el("p",{},g.agent_session_id," · "+g.worker+" · "+g.workdir," · "+t("lane.jobs")+" "+g.job_count,
          g.last_input_tokens == null ? "" : " · "+t("lane.inputs")+" "+g.last_input_tokens));
      if (g.switch_reason) nodes.push(el("p",{},g.switch_reason.reason," ",g.switch_reason.detail," · ",g.switch_reason.requested_by));
      if (g.degraded) nodes.push(el("strong",{class:"warn"},t("lane.degraded")));
      if (g.handoff_job_id) nodes.push(laneJobLink(g.handoff_job_id));
      if (g.handoff_json) nodes.push(laneDisclosure("lane.handoff",pretty(g.handoff_json)));
      addJobs(g.id);
    }
    nodes.push(laneDisclosure("lane.history",pretty(history.events)));
  }
  const opened = [...panel.querySelectorAll("details")].map(d=>d.open);
  panel.replaceChildren(...nodes);
  panel.querySelectorAll("details").forEach((d,i)=>{d.open = !!opened[i];});
}
