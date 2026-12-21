// Browser UI for the ajq queue: list, detail, approve, cancel and submit, each
// offered only when the token holds the scope. Text from jobs is untrusted: it
// is only ever written with textContent, never as HTML.
"use strict";

const TOKEN_KEY = "ajq.token";
const $ = (id) => document.getElementById(id);
const view = { state: "", root: "", search: "", selected: "", timer: null, busy: false, me: null,
  jobs: [], byId: new Map(), agents: [], workers: [], worker: "*", pending: 0 };
const TERMINAL = new Set(["succeeded", "dead", "cancelled"]);
const KNOWN_AGENTS = ["claude", "codex"];
const STATE = {
  awaiting_approval: { label: "承認待ち", icon: "!" },
  queued: { label: "実行待ち", icon: "…" },
  running: { label: "実行中", icon: "▶" },
  succeeded: { label: "成功", icon: "✓" },
  dead: { label: "失敗", icon: "✕" },
  cancelled: { label: "取り消し", icon: "–" },
};
const KIND = { produce: "作業", review: "レビュー", fix: "修正" };
const REVIEW = { pending: "レビュー中", changes_requested: "修正依頼", approved: "レビュー OK", escalated: "要判断" };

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

class Unauthorized extends Error {}

async function api(path, method, body) {
  const headers = { Authorization: "Bearer " + getToken() };
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const resp = await fetch(path, { method: method || "GET", headers, cache: "no-store",
    body: body === undefined ? undefined : JSON.stringify(body) });
  if (resp.status === 401) throw new Unauthorized("トークンが正しくありません");
  // A read that is refused means the token is useless here; a refused action
  // only means this token may not take it.
  if (resp.status === 403 && !method) throw new Unauthorized("jobs:read スコープがありません");
  if (!resp.ok) {
    let msg = resp.status + " " + resp.statusText;
    try { const b = await resp.json(); if (b.message) msg = b.message; } catch (_) { /* not JSON */ }
    throw new Error(msg);
  }
  return resp.json();
}

// --- formatting ------------------------------------------------------------

const pad = (n) => String(n).padStart(2, "0");

function fmtTime(s) {
  if (!s) return "";
  const d = new Date(s);
  if (isNaN(d)) return s;
  return `${pad(d.getMonth() + 1)}/${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

function fmtAgo(s) {
  const d = new Date(s);
  if (!s || isNaN(d)) return "";
  const m = Math.floor((Date.now() - d) / 60000);
  if (m < 1) return "たった今";
  if (m < 60) return `${m}分前`;
  if (m < 24 * 60) return `${Math.floor(m / 60)}時間前`;
  return `${pad(d.getMonth() + 1)}/${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function fmtDur(ms) {
  if (!(ms >= 0)) return "";
  const s = Math.round(ms / 1000);
  if (s < 60) return `${s}秒`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}分${pad(s % 60)}秒`;
  return `${Math.floor(m / 60)}時間${pad(m % 60)}分`;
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
  if (t.length < 24 && sentences[1]) t = t.replace(/[。．.]$/, "") + " — " + sentences[1].replace(/^あなたの役割は/, "");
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
    return `ジョブ ${shortID(j.root_id)} の${KIND[j.kind] || j.kind}`;
  }
  return guessTitle(j.prompt) || "(本文なし)";
}

function kindLabel(j) {
  if (j.kind === "produce") return "";
  return `${KIND[j.kind] || j.kind}${j.review_round ? " " + j.review_round + "回目" : ""}`;
}

// --- environments (agent@worker) ---

function workerName(name) {
  const w = view.workers.find((x) => x.name === name);
  return w ? w.display_name : name;
}

// Where a job runs: the worker that ran it, else the one it is aimed at,
// else "" (any worker that has the agent may take it).
function jobWorker(j) { return j.lease_owner || j.target_worker || ""; }

function agentName(a) { return a ? a.charAt(0).toUpperCase() + a.slice(1) : ""; }

function envLabel(j) {
  const w = jobWorker(j);
  return `${agentName(j.agent)}@${w ? workerName(w) : "—"}`;
}

function envTitle(j) {
  if (j.lease_owner) return `実行したワーカー: ${j.lease_owner}` + (j.target_worker ? `(指定: ${j.target_worker})` : "");
  if (j.target_worker) return `実行先の指定: ${j.target_worker}`;
  return `実行先は未定: ${j.agent} を持つどのワーカーでも実行できます`;
}

// whoCanRun says whether a connected worker can run a job for agent, aimed at
// target ("" = any worker). Presence is what the server has seen since it
// last started, so a worker that has not polled yet counts as disconnected.
function whoCanRun(agent, target) {
  const label = (w) => w.display_name;
  if (target) {
    const w = view.workers.find((x) => x.name === target);
    if (!w || !w.online) return { ok: false, text: `${w ? label(w) : target} は今つながっていません。つながるまで実行されません。` };
    if (!w.agents.includes(agent)) return { ok: false, text: `${label(w)} は ${agent} を受け付けていません(設定の agents に無い)。このままでは実行されません。` };
    return { ok: true, text: `${label(w)} で実行できます。` };
  }
  const able = view.workers.filter((w) => w.online && w.agents.includes(agent));
  if (!able.length) return { ok: false, text: `${agent} を受け付けている、つながっているワーカーがありません。` };
  return { ok: true, text: `実行先は登録時に作業ディレクトリから決まります(決まらなければ登録でエラーになります)。${agent} を受け付けて接続中: ${able.map(label).join("、")}` };
}

function renderWorkers() {
  const box = $("workers");
  box.replaceChildren(...view.workers.map((w) => el("span", {
    class: "agent " + (w.online ? "ok" : "off"),
    title: (w.online ? "接続中" : "未接続") + `(${w.name})` + (w.last_seen ? ` 最終 ${fmtTime(w.last_seen)}` : "") +
      (w.workdirs_mismatch ? " ⚠ workdirs がずれています" : "") },
  machine(w.name, true), w.online ? ` ${w.agents.join("・") || "—"}` : " 未接続",
  w.workdirs_mismatch ? el("span", { class: "warn-dot", "aria-label": "workdirs がずれています" }, " ⚠") : "")));
}

// --- workers dialog: server workdirs vs the worker's allowed_workdirs ---

function pathList(paths, empty) {
  if (!paths || !paths.length) return el("p", { class: "muted small" }, empty);
  return el("ul", { class: "paths" }, ...paths.map((p) => el("li", null, el("code", null, p))));
}

function workerCard(w) {
  const m = w.workdirs_mismatch;
  const card = el("section", { class: "worker-card", "data-worker": w.name },
    el("div", { class: "worker-head" }, machine(w.name, true),
      el("span", { class: "muted" }, w.name),
      el("span", { class: "tag " + (w.online ? "ok" : "") }, w.online ? "接続中" : "未接続"),
      w.last_seen ? el("span", { class: "muted small" }, "最終 " + fmtTime(w.last_seen)) : "",
      w.agents.length ? el("span", { class: "muted small" }, "担当: " + w.agents.join("・")) : ""),
    el("div", { class: "two" },
      el("div", null, el("h3", null, "サーバーの workdirs(振り分け先)"),
        pathList(w.workdirs, "未設定: このワーカーには、ほかのどのワーカーにも当てはまらないジョブが振り分けられないまま渡ります(移行用の動き)。")),
      el("div", null, el("h3", null, "ワーカーの allowed_workdirs(報告)"),
        pathList(w.allowed_workdirs, "未報告: ワーカーが古い版か、サーバーの再起動後にまだ問い合わせが来ていません。"))));
  if (m && m.not_allowed.length) {
    card.append(el("p", { class: "hint warn" }, "⚠ ワーカーが許可していないので、振り分けても実行されず待ち続けます: ", m.not_allowed.join("、")));
  }
  if (m && m.not_routed.length) {
    card.append(el("p", { class: "hint warn" }, "⚠ ワーカーは許可していますが、サーバーが振り分けません(登録が 400 になります): ", m.not_routed.join("、")));
  }
  if (!m && w.workdirs.length && w.allowed_workdirs) card.append(el("p", { class: "hint ok" }, "✓ 一致しています"));
  if (can("admin")) card.append(workerEditForm(w));
  return card;
}

function workerEditForm(w) {
  const dn = el("input", { name: "display_name", maxlength: "32", value: w.display_name === w.name ? "" : w.display_name, placeholder: w.name });
  const wd = el("textarea", { name: "workdirs", rows: "3", spellcheck: "false" });
  wd.value = (w.workdirs || []).join("\n");
  const err = el("p", { class: "error", role: "alert" });
  const form = el("form", { class: "worker-edit" },
    el("h3", null, "サーバー側の設定を変える(管理者)"),
    el("label", { class: "field" }, "表示名(空ならトークン名)", dn),
    el("label", { class: "field" }, "workdirs(1行に1つ、絶対パス)", wd),
    err,
    el("div", { class: "actions" },
      w.allowed_workdirs ? el("button", { type: "button", class: "btn text", onclick: () => { wd.value = w.allowed_workdirs.join("\n"); } },
        "allowed_workdirs を写す") : "",
      el("button", { type: "submit", class: "btn filled" }, "保存")));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    err.textContent = "";
    const body = { display_name: dn.value.trim(), workdirs: wd.value.split("\n").map((s) => s.trim()).filter(Boolean) };
    try {
      await api("/workers/" + encodeURIComponent(w.name), "PUT", body);
      toast(`${body.display_name || w.name} の設定を保存しました`);
      await openWorkers();
    } catch (ex) {
      if (ex instanceof Unauthorized) { $("workers-dialog").close(); return handleError(ex); }
      err.textContent = "保存できませんでした: " + ex.message;
    }
  });
  return form;
}

async function openWorkers() {
  try {
    view.workers = (await api("/workers")).workers || [];
  } catch (ex) {
    return handleError(ex);
  }
  renderWorkers();
  $("worker-cards").replaceChildren(...view.workers.map(workerCard));
  if (!$("workers-dialog").open) $("workers-dialog").showModal();
}

function envTag(j) {
  return el("span", { class: "tag env" + (jobWorker(j) ? "" : " unset"), title: envTitle(j) }, envLabel(j));
}

// --- who asks whom: a coloured icon for the requester and for the agent ---

// Fixed colours for the names seen every day; any other name gets one from
// the palette by a hash, so it keeps the same colour on every screen.
const KNOWN_COLORS = { reed: "#3f6fd8", muse: "#8e44ad", system: "#6b6b75", claude: "#d4702a", codex: "#178a73" };
const PALETTE = ["#c2417a", "#5b6ee1", "#2f8f9e", "#9a7b16", "#7a52c7", "#3d8b3d", "#c4542d", "#4f6b8a"];

function colorFor(name) {
  if (KNOWN_COLORS[name]) return KNOWN_COLORS[name];
  let h = 0;
  for (const ch of name || "") h = (h * 31 + ch.codePointAt(0)) >>> 0;
  return PALETTE[h % PALETTE.length];
}

// Two letters for agents (claude and codex share a first letter), one for people.
function initials(name, isAgent) {
  if (name === "system") return "⚙";
  const s = (name || "?").replace(/[^A-Za-z0-9぀-ヿ一-鿿]/g, "");
  return isAgent ? s.charAt(0).toUpperCase() + s.charAt(1).toLowerCase() : s.charAt(0).toUpperCase();
}

// Machines (workers) get their own palette and shape, a pill with the short
// name, so "MV" and "DW" never look like a person or an agent. The colour
// comes from the token name, so it stays the same however many are added.
const MACHINE_PALETTE = ["#0f766e", "#7c5a12", "#a21caf", "#4338ca", "#be123c", "#15803d", "#c2410c", "#0369a1"];

function machineColor(name) {
  let h = 0;
  for (const ch of name || "") h = (h * 31 + ch.codePointAt(0)) >>> 0;
  return MACHINE_PALETTE[h % MACHINE_PALETTE.length];
}

// machine(name) is the badge for a worker; "" means not decided yet.
function machine(name, solid) {
  if (!name) return el("span", { class: "mach unset", title: "実行先は未定" }, "未定");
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
// itself, so their requester reads "自動".
function flow(j, big) {
  const who = j.created_by || "?";
  const w = jobWorker(j);
  return el("span", { class: "flow" + (big ? " big" : ""), title: `${who === "system" ? "ajq(自動)" : who} から ${envLabel(j)} へ。${envTitle(j)}` },
    el("span", { class: "who" }, mini(who, false), who === "system" ? "自動" : who),
    el("span", { class: "arrow", "aria-label": "から" }, "→"),
    el("span", { class: "env" + (w ? "" : " unset") }, mini(j.agent, true), agentName(j.agent), machine(w)));
}

function statePill(state) {
  const s = STATE[state] || { label: state };
  return el("span", { class: `pill st-${state}` }, s.label);
}

function reviewPill(status) {
  return status ? el("span", { class: `pill rv-${status}` }, REVIEW[status] || status) : "";
}

function permTag(p) {
  return p === "workspace_write" ? el("span", { class: "tag write", title: "workspace_write" }, "書き込みあり")
    : el("span", { class: "tag read", title: "read_only" }, "読むだけ");
}

function avatar(state) {
  const s = STATE[state] || { icon: "?", label: state };
  return el("span", { class: `avatar st-${state}`, title: s.label, "aria-label": s.label }, s.icon);
}

let snackTimer = null;
function toast(text, isError) {
  const s = $("snackbar");
  s.textContent = text;
  s.classList.toggle("error", !!isError);
  s.hidden = false;
  clearTimeout(snackTimer);
  snackTimer = setTimeout(() => { s.hidden = true; }, isError ? 6000 : 3000);
}

function setStatus(text, isError) {
  $("status").textContent = text;
  $("status").classList.toggle("error", !!isError);
}

// navigator.clipboard needs a secure context, which plain HTTP on a tailnet
// address is not, so fall back to the older copy command there.
async function copyText(text) {
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text);
    } else {
      const ta = el("textarea", { readonly: true, class: "offscreen" });
      ta.value = text;
      document.body.append(ta);
      ta.select();
      const ok = document.execCommand("copy");
      ta.remove();
      if (!ok) throw new Error("copy refused");
    }
    toast("コピーしました");
  } catch (_) {
    toast("コピーできませんでした", true);
  }
}

function copyButton(text, label) {
  return el("button", { type: "button", class: "icon-btn", title: "クリップボードにコピー", onclick: () => copyText(text) }, label || "コピー");
}

// --- login -----------------------------------------------------------------

function showLogin(message) {
  stopTimer();
  $("app").hidden = true;
  $("logout").hidden = true;
  $("whoami").hidden = true;
  $("login").hidden = false;
  $("login-error").textContent = message || "";
  document.title = "ajq キュー";
  $("token").focus();
}

function can(scope) { return !!view.me && view.me.scopes.includes(scope); }
function canSubmit() { return can("jobs:create") || can("jobs:propose"); }

function showApp() {
  view.me = null;
  $("login").hidden = true;
  $("app").hidden = false;
  $("logout").hidden = false;
  renderFilters();
  refresh();
}

function handleError(err) {
  if (err instanceof Unauthorized) {
    clearToken();
    showLogin(err.message);
    return;
  }
  setStatus("取得に失敗しました: " + err.message, true);
}

// --- list ------------------------------------------------------------------

async function refresh() {
  if (view.busy) return;
  view.busy = true;
  try {
    if (!view.me) {
      view.me = await api("/whoami");
      $("whoami").textContent = view.me.name;
      $("whoami").hidden = false;
      $("new-job").hidden = !canSubmit();
    }
    const q = new URLSearchParams({ limit: "200" });
    if (view.state) q.set("state", view.state);
    if (view.root) q.set("root_id", view.root);
    const [jobs, agents, pending, workers] = await Promise.all([
      api("/jobs?" + q), api("/agents"), api("/jobs?state=awaiting_approval&limit=1000"), api("/workers")]);
    view.workers = workers.workers || [];
    renderWorkers();
    renderWorkerFilter();
    view.jobs = jobs.jobs || [];
    view.byId = new Map(view.jobs.map((j) => [j.id, j]));
    view.agents = agents.agents || [];
    renderAgents(view.agents);
    renderPending((pending.jobs || []).length);
    renderJobs();
    if (view.selected) await renderDetail(view.selected);
    setStatus("最終更新 " + fmtTime(new Date().toISOString()).slice(6));
  } catch (err) {
    handleError(err);
  } finally {
    view.busy = false;
  }
  scheduleTimer();
}

function renderAgents(agents) {
  const box = $("agent-list");
  box.replaceChildren();
  const now = Date.now();
  for (const a of agents) {
    const paused = a.paused_until && new Date(a.paused_until).getTime() > now;
    box.append(el("span", { class: "agent " + (paused ? "paused" : "ok"), title: a.reason || "" },
      a.agent, paused ? ` 一時停止〜${fmtTime(a.paused_until)}` : " 稼働可"));
  }
}

// The count of jobs waiting for a human is kept in the tab title too, so it
// can be seen from another tab.
function renderPending(n) {
  view.pending = n;
  $("pending").querySelector(".count").textContent = n;
  $("pending").classList.toggle("attention", n > 0);
  document.title = (n > 0 ? `(${n}) ` : "") + "ajq キュー";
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
  const want = ["*", ...names, ""].join("\n");
  if (sel.dataset.options !== want) {
    sel.replaceChildren(el("option", { value: "*" }, "すべての環境"),
      ...names.map((n) => el("option", { value: n }, workerName(n) === n ? n : `${workerName(n)} (${n})`)),
      el("option", { value: "" }, "未定(どこでも)"));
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
    out.push([j, false]);
    for (const c of (children.get(j.id) || []).reverse()) out.push([c, true]);
  }
  return out;
}

function visibleJobs() {
  const words = view.search.toLowerCase().split(/\s+/).filter(Boolean);
  return ordered(view.jobs.filter((j) => (view.worker === "*" || jobWorker(j) === view.worker) && matches(j, words)));
}

function jobRow(j, child) {
  const kind = kindLabel(j);
  const meta = el("div", { class: "meta" },
    statePill(j.state),
    reviewPill(j.kind === "produce" ? j.review_status : ""),
    flow(j),
    permTag(j.permission),
    el("span", { class: "tag mono", title: "作業ディレクトリ: " + j.workdir }, project(j.workdir)),
    j.mode === "resume" && j.kind === "produce" ? el("span", { class: "tag" }, "続き") : "",
    j.attempt > 1 || j.state === "dead" ? el("span", { class: "tag" }, `試行 ${j.attempt}/${j.max_attempts}`) : "",
    "");
  const side = el("div", { class: "side" },
    el("span", { title: "作成 " + fmtTime(j.created_at) }, fmtAgo(j.created_at)),
    duration(j) ? el("span", {}, "所要 " + duration(j)) : "");
  if (j.state === "awaiting_approval" && can("jobs:approve")) {
    side.append(el("button", { type: "button", class: "btn approve small",
      onclick: (e) => { e.stopPropagation(); act(j, "approve"); } }, "承認"));
  }
  const li = el("li", { class: "job" + (child ? " child" : "") + (j.id === view.selected ? " selected" : ""),
    tabindex: "0", "data-id": j.id, title: (j.prompt || "").slice(0, 400) },
    avatar(j.state),
    el("div", { class: "job-main" },
      el("div", { class: "title" }, kind ? el("span", { class: "kind" }, kind + " ·") : "", jobTitle(j)),
      meta),
    side);
  li.addEventListener("click", () => select(j.id));
  li.addEventListener("keydown", (e) => { if (e.key === "Enter") select(j.id); });
  return li;
}

function renderJobs() {
  const list = $("jobs");
  const rows = visibleJobs();
  list.replaceChildren(...rows.map(([j, child]) => jobRow(j, child)));
  $("empty").hidden = rows.length > 0;
  $("empty").textContent = view.jobs.length ? "検索に一致するジョブはありません。" : "ジョブはありません。";
}

// --- detail ----------------------------------------------------------------

// Opening a job from the list pushes a history entry, so the back button (or
// the back gesture on a phone, where the detail covers the screen) closes it.
function select(id, fromHistory) {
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
  view.root = root;
  $("root-filter").hidden = !root;
  $("root-id").textContent = root ? shortID(root) : "";
  refresh();
}

function setState(state) {
  view.state = state;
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

async function renderDetail(id) {
  const [j, ev] = await Promise.all([api("/jobs/" + encodeURIComponent(id)), api("/jobs/" + encodeURIComponent(id) + "/events")]);
  if (view.selected !== id) return; // the user picked another job meanwhile
  // Keep the reader's place when the auto refresh redraws the panel.
  const box = $("detail");
  const keepScroll = box.dataset.id === id ? box.scrollTop : 0;
  const openDetails = new Set([...box.querySelectorAll("details[open]")].map((d) => d.dataset.key));
  const root = j.root_id || j.id;
  const kind = kindLabel(j);

  const rows = [
    ["ID", el("span", {}, el("span", { class: "mono" }, j.id), " ", copyButton(j.id))],
    ["種類", `${j.kind} / ${j.mode} / ${j.permission}` + (j.kind === "produce" ? (j.auto_review ? "(自動レビューあり)" : "(自動レビューなし)") : "")],
    ["実行環境", `${envLabel(j)}(${envTitle(j)})`],
    ["担当", j.agent + (j.review_agent ? ` (レビュー: ${j.review_agent})` : "")],
    ["レビュー", j.review_status ? `${REVIEW[j.review_status] || j.review_status}(${j.review_round}/${j.max_review_rounds} 回)` : ""],
    ["試行", `${j.attempt}/${j.max_attempts}`],
    ["リース", j.state === "running" && j.lease_until ? `${j.lease_owner} 〜${fmtTime(j.lease_until)}` : ""],
    ["作業ディレクトリ", el("span", { class: "mono" }, j.workdir)],
    ["セッション", j.agent_session_id ? el("span", {}, el("span", { class: "mono" }, j.agent_session_id), " ", copyButton(j.agent_session_id)) : ""],
    ["キー", el("span", { class: "mono" }, j.idempotency_key)],
    ["作成", `${fmtTime(j.created_at)}(${j.created_by})`],
    ["開始", fmtTime(j.started_at)],
    ["終了", fmtTime(j.finished_at)],
    ["所要時間", duration(j)],
    ["次の実行", fmtTime(j.not_before)],
  ];
  const dl = el("dl");
  for (const [k, v] of rows) if (v) dl.append(el("dt", {}, k), el("dd", {}, v));

  const actions = el("div", { class: "actions" },
    j.state === "awaiting_approval" && can("jobs:approve")
      ? el("button", { type: "button", class: "btn approve", title: "a キー", onclick: () => act(j, "approve") }, "✓ 承認して実行") : "",
    !TERMINAL.has(j.state) && can("jobs:cancel")
      ? el("button", { type: "button", class: "btn danger", onclick: () => act(j, "cancel") }, "取り消し") : "",
    j.agent_session_id && TERMINAL.has(j.state) && canSubmit()
      ? el("button", { type: "button", class: "btn tonal", title: "同じセッションを再開して、続きの指示を出します", onclick: () => openNewJob(j, true) }, "続きを依頼") : "",
    j.kind === "produce" && canSubmit()
      ? el("button", { type: "button", class: "btn outlined", onclick: () => openNewJob(j, false) }, "複製して新規") : "");

  const parts = [
    el("div", { class: "detail-head" },
      avatar(j.state),
      el("h2", {}, kind ? kind + " · " : "", jobTitle(j)),
      el("button", { type: "button", class: "icon-btn", title: "閉じる(Esc)", "aria-label": "閉じる", onclick: closeDetail }, "✕")),
    el("div", { class: "detail-sub" },
      statePill(j.state), reviewPill(j.review_status),
      flow(j, true), permTag(j.permission),
      el("span", { class: "tag mono", title: "作業ディレクトリ: " + j.workdir }, project(j.workdir)),
      el("span", { class: "muted small" }, `${fmtAgo(j.created_at)}に登録`)),
    el("div", { class: "detail-nav" },
      el("button", { type: "button", class: "btn text small", onclick: () => setRoot(root) }, "このワークフローだけ表示"),
      j.parent_id ? el("button", { type: "button", class: "btn text small", onclick: () => select(j.parent_id) }, "親ジョブへ") : ""),
  ];
  if (actions.childElementCount) parts.push(actions);
  if (j.state === "awaiting_approval") {
    parts.push(el("p", { class: "note" }, "承認すると、このプロンプトでエージェントが動き出します。下のプロンプトと権限を確かめてください。"));
  }
  if (j.state === "awaiting_approval" || j.state === "queued") {
    const r = whoCanRun(j.agent, j.target_worker);
    parts.push(el("p", { class: "hint " + (r.ok ? "ok" : "warn") }, (r.ok ? "✓ " : "⚠ ") + r.text));
  }
  if (j.error_class || j.error_message) {
    parts.push(el("h3", {}, "エラー"), el("pre", { class: "error" }, [j.error_class, j.error_message].filter(Boolean).join(": ")));
  }
  const result = parseResult(j.result_json);
  const answer = result && typeof result === "object" ? result.text : "";
  if (answer) {
    parts.push(el("h3", {}, "回答", copyButton(answer)), el("pre", { class: "answer" }, answer));
  }
  if (result && typeof result === "object" && Array.isArray(result.artifacts) && result.artifacts.length) {
    const list = el("ul", { class: "artifacts" });
    for (const a of result.artifacts) list.append(el("li", {}, el("span", { class: "mono" }, a.path), a.bytes !== undefined ? ` (${a.bytes} バイト)` : ""));
    parts.push(el("h3", {}, "成果物"), list);
    if (result.artifact_dir) parts.push(el("p", { class: "muted mono" }, result.artifact_dir));
  }
  parts.push(el("h3", {}, "プロンプト", copyButton(j.prompt)), el("pre", {}, j.prompt));
  if (j.expected_artifacts && j.expected_artifacts.length) {
    parts.push(el("h3", {}, "期待する成果物"), el("pre", {}, j.expected_artifacts.join("\n")));
  }
  parts.push(el("h3", {}, "詳細"), dl);
  if (j.result_json) {
    parts.push(el("details", { "data-key": "result", open: openDetails.has("result") },
      el("summary", {}, "結果の JSON 全体"), el("pre", {}, pretty(j.result_json))));
  }

  const evList = el("ol", { class: "events" });
  for (const e of ev.events || []) {
    const trans = e.from_state || e.to_state ? ` ${e.from_state || "∅"} → ${e.to_state || "∅"}` : "";
    const li = el("li", {},
      el("span", { class: "muted" }, fmtTime(e.at)), " ",
      el("strong", {}, e.type), trans,
      e.attempt ? ` (試行 ${e.attempt})` : "", ` — ${e.actor}`);
    if (e.detail) li.append(el("pre", {}, pretty(e.detail)));
    evList.append(li);
  }
  parts.push(el("h3", {}, `イベント(${(ev.events || []).length})`), evList);

  box.replaceChildren(...parts);
  box.dataset.id = id;
  box.hidden = false;
  box.scrollTop = keepScroll;
}

// --- actions ---------------------------------------------------------------

// The confirmation repeats what will run, because approving starts an agent.
async function act(j, action) {
  const where = jobWorker(j) ? `${envLabel(j)}(${jobWorker(j)})` : `${envLabel(j)}(未定: ${j.agent} を持つどのワーカーでも)`;
  const run = whoCanRun(j.agent, j.target_worker);
  const what = `「${jobTitle(j)}」\n\n実行環境: ${where}\n${run.ok ? "" : "⚠ "}${run.text}\n${j.kind} / ${j.mode} / ${j.permission}\n作業ディレクトリ: ${j.workdir}\nID: ${j.id}`;
  const question = action === "approve"
    ? `このジョブを承認して実行待ちにしますか?\n\n${what}\n\nプロンプトの先頭: ${firstLine(j.prompt).slice(0, 200)}\n\nプロンプト全体は詳細欄で確認できます。`
    : `このジョブを取り消しますか? 元に戻せません。\n\n${what}` +
      (j.root_id ? "\n\nワークフローの途中のジョブなので、ワークフローはエスカレーションになります。"
                 : "\n\n終わっていないレビューや修正のジョブも一緒に取り消されます。");
  if (!confirm(question)) return;
  try {
    await api("/jobs/" + encodeURIComponent(j.id) + "/" + action, "POST");
    toast((action === "approve" ? "承認しました: " : "取り消しました: ") + jobTitle(j));
  } catch (err) {
    if (err instanceof Unauthorized) return handleError(err);
    toast((action === "approve" ? "承認" : "取り消し") + "に失敗しました: " + err.message, true);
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

function fillOptions(select, values, current) {
  select.replaceChildren(...values.map((v) => el("option", { value: v }, v)));
  select.value = current;
}

// openNewJob opens the submit form, empty or copied from job src. With resume,
// the new job continues src's agent session instead of starting a new one.
function openNewJob(src, resume) {
  const f = $("job-form");
  const recent = view.jobs.filter((j) => j.kind === "produce");
  const base = src || recent[0] || {};
  const agents = [...new Set([...KNOWN_AGENTS, ...view.agents.map((a) => a.agent), base.agent].filter(Boolean))];
  fillOptions(f.agent, agents, base.agent || "claude");
  f.agent.disabled = !!resume; // a session belongs to one CLI
  f.permission.value = base.permission || "read_only";
  // A workdir and a session live on one machine, so a copy or a continuation
  // defaults to the worker that ran the original.
  const target = src ? (src.target_worker || src.lease_owner || "") : "";
  const names = [...new Set([...view.workers.map((w) => w.name), target].filter(Boolean))];
  f.target_worker.replaceChildren(el("option", { value: "" }, "自動(作業ディレクトリから決める)"),
    ...names.map((n) => el("option", { value: n }, workerName(n) === n ? n : `${workerName(n)} (${n})`)));
  f.target_worker.value = target;
  updateTargetHint();
  f.workdir.value = base.workdir || "";
  $("workdirs").replaceChildren(...[...new Set(view.jobs.map((j) => j.workdir))].map((w) => el("option", { value: w })));
  f.elements.title.value = src ? (resume ? "続き: " + jobTitle(src) : jobTitle(src)).slice(0, 200) : "";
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
  f.dataset.session = resume ? src.agent_session_id : "";
  $("job-form-title").textContent = resume ? "続きを依頼(セッションを再開)" : (src ? "複製して新規ジョブ" : "新規ジョブ");
  $("resume-note").hidden = !resume;
  $("resume-session").textContent = resume ? src.agent_session_id : "";
  $("job-form-error").textContent = "";
  $("job-dialog").showModal();
  (src ? f.prompt : f.elements.title).focus();
}

function updateTargetHint() {
  const f = $("job-form");
  const r = whoCanRun(f.agent.value, f.target_worker.value);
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
    permission: f.permission.value,
    workdir: f.workdir.value.trim(),
    prompt: f.prompt.value,
    auto_review: f.auto_review.checked,
    max_attempts: Number(f.max_attempts.value) || 0,
    max_review_rounds: Number(f.max_review_rounds.value) || 0,
    require_approval: f.require_approval.checked || f.require_approval.disabled,
  };
  if (f.elements.title.value.trim()) job.title = f.elements.title.value.trim();
  if (f.dataset.session) job.agent_session_id = f.dataset.session;
  if (f.target_worker.value) job.target_worker = f.target_worker.value;
  if (f.review_agent.value.trim()) job.review_agent = f.review_agent.value.trim();
  const arts = f.expected_artifacts.value.split(/\r?\n/).map((s) => s.trim()).filter(Boolean);
  if (arts.length) job.expected_artifacts = arts;
  if (f.output_schema.value.trim()) {
    try { job.output_schema = JSON.parse(f.output_schema.value); } catch (_) { throw new Error("出力スキーマが JSON として読めません"); }
  }
  return job;
}

async function submitJob(e) {
  e.preventDefault();
  const f = $("job-form");
  let job;
  try { job = readJobForm(); } catch (err) { $("job-form-error").textContent = err.message; return; }
  const what = `実行環境: ${agentName(job.agent)}@${job.target_worker ? workerName(job.target_worker) : "—(どこでも)"}\n${job.mode} / ${job.permission}\n作業ディレクトリ: ${job.workdir}\n` +
    "承認なしで、すぐに実行待ちになります。";
  if (!job.require_approval && !confirm("このジョブを登録しますか?\n\n" + what)) return;
  f.submit_btn.disabled = true;
  try {
    const j = await api("/jobs", "POST", job);
    $("job-dialog").close();
    toast(`登録しました(${(STATE[j.state] || {}).label || j.state}): ${jobTitle(j)}`);
    select(j.id);
    refresh();
  } catch (err) {
    if (err instanceof Unauthorized) { $("job-dialog").close(); return handleError(err); }
    $("job-form-error").textContent = "登録できませんでした: " + err.message;
  } finally {
    f.submit_btn.disabled = false;
  }
}

// --- keyboard --------------------------------------------------------------

function onKey(e) {
  if ($("app").hidden || document.querySelector("dialog[open]") || e.ctrlKey || e.metaKey || e.altKey) return;
  const t = e.target;
  if (t instanceof HTMLInputElement || t instanceof HTMLTextAreaElement || t instanceof HTMLSelectElement) {
    if (e.key === "Escape" && t.id === "search") { t.value = ""; view.search = ""; renderJobs(); t.blur(); }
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
  if ($("auto").checked && !$("app").hidden && !document.hidden) view.timer = setTimeout(refresh, 5000);
}

// --- start -----------------------------------------------------------------

document.addEventListener("DOMContentLoaded", () => {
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
  $("worker-filter").addEventListener("change", (e) => { view.worker = e.target.value; renderJobs(); });
  $("search").addEventListener("input", (e) => { view.search = e.target.value; renderJobs(); });
  $("root-clear").addEventListener("click", () => setRoot(""));
  $("refresh").addEventListener("click", refresh);
  $("help-btn").addEventListener("click", () => $("help").toggleAttribute("hidden"));
  $("auto").addEventListener("change", scheduleTimer);
  $("new-job").addEventListener("click", () => openNewJob(null, false));
  $("job-form").addEventListener("submit", submitJob);
  $("job-form").agent.addEventListener("change", updateTargetHint);
  $("job-form").target_worker.addEventListener("change", updateTargetHint);
  $("job-cancel").addEventListener("click", () => $("job-dialog").close());
  $("workers").addEventListener("click", openWorkers);
  $("workers-close").addEventListener("click", () => $("workers-dialog").close());
  document.addEventListener("keydown", onKey);
  window.addEventListener("popstate", () => {
    const h = location.hash.match(/^#job=(.+)$/);
    select(h ? decodeURIComponent(h[1]) : "", true);
  });
  document.addEventListener("visibilitychange", () => { if (!document.hidden && !$("app").hidden) refresh(); else stopTimer(); });

  const m = location.hash.match(/^#job=(.+)$/);
  if (m) { view.selected = decodeURIComponent(m[1]); document.body.classList.add("sheet-open"); }
  if (getToken()) showApp(); else showLogin("");
});
