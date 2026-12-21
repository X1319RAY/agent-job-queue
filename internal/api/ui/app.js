// View of the ajq queue, with approve and cancel for tokens that hold those
// scopes. Text from jobs is untrusted: it is only ever written with
// textContent, never as HTML.
"use strict";

const TOKEN_KEY = "ajq.token";
const $ = (id) => document.getElementById(id);
const view = { state: "", root: "", selected: "", timer: null, busy: false, me: null };
const TERMINAL = new Set(["succeeded", "dead", "cancelled"]);

function el(tag, attrs, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (k === "class") e.className = v;
    else if (k === "onclick") e.addEventListener("click", v);
    else e.setAttribute(k, v);
  }
  for (const c of children) {
    if (c === null || c === undefined || c === "") continue;
    e.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  return e;
}

class Unauthorized extends Error {}

async function api(path, method) {
  const token = sessionStorage.getItem(TOKEN_KEY) || "";
  const resp = await fetch(path, { method: method || "GET", headers: { Authorization: "Bearer " + token }, cache: "no-store" });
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

function fmtTime(s) {
  if (!s) return "";
  const d = new Date(s);
  if (isNaN(d)) return s;
  const pad = (n) => String(n).padStart(2, "0");
  return `${pad(d.getMonth() + 1)}/${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

// IDs start with a timestamp, so the tail is what tells them apart.
function shortID(id) { return id.length > 8 ? "…" + id.slice(-8) : id; }

function badge(value, prefix) {
  return value ? el("span", { class: `badge ${prefix}-${value}` }, value) : "";
}

// --- login -----------------------------------------------------------------

function showLogin(message) {
  stopTimer();
  $("app").hidden = true;
  $("logout").hidden = true;
  $("whoami").textContent = "";
  $("login").hidden = false;
  $("login-error").textContent = message || "";
  $("token").focus();
}

function can(scope) { return !!view.me && view.me.scopes.includes(scope); }

function showApp() {
  view.me = null;
  $("login").hidden = true;
  $("app").hidden = false;
  $("logout").hidden = false;
  refresh();
}

function handleError(err) {
  if (err instanceof Unauthorized) {
    sessionStorage.removeItem(TOKEN_KEY);
    showLogin(err.message);
    return;
  }
  $("status").textContent = "取得に失敗しました: " + err.message;
  $("status").classList.add("error");
}

// --- list ------------------------------------------------------------------

async function refresh() {
  if (view.busy) return;
  view.busy = true;
  try {
    if (!view.me) {
      view.me = await api("/whoami");
      $("whoami").textContent = view.me.name;
    }
    const q = new URLSearchParams({ limit: "200" });
    if (view.state) q.set("state", view.state);
    if (view.root) q.set("root_id", view.root);
    const [jobs, agents] = await Promise.all([api("/jobs?" + q), api("/agents")]);
    renderAgents(agents.agents || []);
    renderJobs(jobs.jobs || []);
    if (view.selected) await renderDetail(view.selected);
    $("status").classList.remove("error");
    $("status").textContent = "最終更新 " + fmtTime(new Date().toISOString());
  } catch (err) {
    handleError(err);
  } finally {
    view.busy = false;
  }
  scheduleTimer();
}

function renderAgents(agents) {
  const box = $("agents");
  box.replaceChildren();
  const now = Date.now();
  for (const a of agents) {
    const paused = a.paused_until && new Date(a.paused_until).getTime() > now;
    box.append(el("span", { class: "agent " + (paused ? "paused" : "ok"), title: a.reason || "" },
      a.agent, paused ? ` 一時停止〜${fmtTime(a.paused_until)}` : " 稼働可"));
  }
}

function renderJobs(jobs) {
  const body = $("jobs");
  body.replaceChildren();
  $("empty").hidden = jobs.length > 0;
  for (const j of jobs) {
    const tr = el("tr", { class: j.id === view.selected ? "selected" : "", tabindex: "0", "data-id": j.id },
      el("td", {}, fmtTime(j.created_at)),
      el("td", { class: "mono", title: j.id }, shortID(j.id)),
      el("td", {}, j.kind, j.review_round ? ` #${j.review_round}` : ""),
      el("td", {}, j.agent),
      el("td", {}, badge(j.state, "state")),
      el("td", {}, badge(j.review_status, "review")),
      el("td", {}, `${j.attempt}/${j.max_attempts}`),
      el("td", {}, j.lease_owner || ""),
      el("td", {}, fmtTime(j.updated_at)));
    tr.addEventListener("click", () => select(j.id));
    tr.addEventListener("keydown", (e) => { if (e.key === "Enter") select(j.id); });
    body.append(tr);
  }
}

// --- detail ----------------------------------------------------------------

function select(id) {
  view.selected = id;
  history.replaceState(null, "", id ? "#job=" + encodeURIComponent(id) : "#");
  for (const tr of $("jobs").children) tr.classList.remove("selected");
  if (!id) { $("detail").hidden = true; return; }
  renderDetail(id).catch(handleError);
}

function setRoot(root) {
  view.root = root;
  $("root-filter").hidden = !root;
  $("root-id").textContent = root ? shortID(root) : "";
  refresh();
}

function pretty(raw) {
  if (raw === undefined || raw === null) return "";
  try { return JSON.stringify(typeof raw === "string" ? JSON.parse(raw) : raw, null, 2); } catch (_) { return String(raw); }
}

async function renderDetail(id) {
  const [j, ev] = await Promise.all([api("/jobs/" + encodeURIComponent(id)), api("/jobs/" + encodeURIComponent(id) + "/events")]);
  if (view.selected !== id) return; // the user picked another job meanwhile
  const rows = [
    ["ID", el("span", { class: "mono" }, j.id)],
    ["状態", badge(j.state, "state")],
    ["レビュー", j.review_status ? el("span", {}, badge(j.review_status, "review"), ` round ${j.review_round}/${j.max_review_rounds}`) : ""],
    ["種類", `${j.kind} / ${j.mode} / ${j.permission}`],
    ["担当", j.agent + (j.review_agent ? ` (レビュー: ${j.review_agent})` : "")],
    ["試行", `${j.attempt}/${j.max_attempts}`],
    ["ワーカー", j.lease_owner ? j.lease_owner + (j.state === "running" && j.lease_until ? `(リース〜${fmtTime(j.lease_until)})` : "") : (j.pin_worker ? `固定: ${j.pin_worker}` : "")],
    ["作業ディレクトリ", el("span", { class: "mono" }, j.workdir)],
    ["セッション", j.agent_session_id ? el("span", { class: "mono" }, j.agent_session_id) : ""],
    ["作成", `${fmtTime(j.created_at)}(${j.created_by})`],
    ["開始", fmtTime(j.started_at)],
    ["終了", fmtTime(j.finished_at)],
    ["次の実行", fmtTime(j.not_before)],
  ];
  const root = j.root_id || j.id;
  const dl = el("dl");
  for (const [k, v] of rows) if (v) dl.append(el("dt", {}, k), el("dd", {}, v));

  const actions = el("div", { class: "actions" },
    j.state === "awaiting_approval" && can("jobs:approve")
      ? el("button", { type: "button", class: "primary", onclick: () => act(j, "approve") }, "承認") : "",
    !TERMINAL.has(j.state) && can("jobs:cancel")
      ? el("button", { type: "button", class: "danger", onclick: () => act(j, "cancel") }, "取り消し") : "");

  const parts = [
    el("div", { class: "detail-head" },
      el("h2", {}, "ジョブ詳細"),
      el("button", { type: "button", onclick: () => setRoot(root) }, "このワークフローだけ表示"),
      j.parent_id ? el("button", { type: "button", onclick: () => select(j.parent_id) }, "親ジョブ") : "",
      el("button", { type: "button", onclick: () => select("") }, "閉じる")),
    dl,
  ];
  if (actions.childElementCount) parts.push(actions);
  if (j.error_class || j.error_message) {
    parts.push(el("h3", {}, "エラー"), el("pre", { class: "error" }, [j.error_class, j.error_message].filter(Boolean).join(": ")));
  }
  parts.push(el("h3", {}, "プロンプト"), el("pre", {}, j.prompt));
  if (j.expected_artifacts && j.expected_artifacts.length) {
    parts.push(el("h3", {}, "期待する成果物"), el("pre", {}, j.expected_artifacts.join("\n")));
  }
  if (j.result_json) parts.push(el("h3", {}, "結果"), el("pre", {}, pretty(j.result_json)));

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
  parts.push(el("h3", {}, "イベント"), evList);

  const box = $("detail");
  box.replaceChildren(...parts);
  box.hidden = false;
  for (const tr of $("jobs").children) {
    tr.classList.toggle("selected", tr.dataset.id === id);
  }
}

// --- actions ---------------------------------------------------------------

// The confirmation repeats what will run, because approving starts an agent.
async function act(j, action) {
  const what = `${j.agent} / ${j.kind} / ${j.mode} / ${j.permission}\n作業ディレクトリ: ${j.workdir}\nID: ${j.id}`;
  const question = action === "approve"
    ? `このジョブを承認して実行待ちにしますか?\n\n${what}\n\nプロンプトは詳細欄で確認してください。`
    : `このジョブを取り消しますか? 元に戻せません。\n\n${what}` +
      (j.root_id ? "\n\nワークフローの途中のジョブなので、ワークフローはエスカレーションになります。"
                 : "\n\n終わっていないレビューや修正のジョブも一緒に取り消されます。");
  if (!confirm(question)) return;
  try {
    await api("/jobs/" + encodeURIComponent(j.id) + "/" + action, "POST");
    $("status").classList.remove("error");
    $("status").textContent = (action === "approve" ? "承認しました: " : "取り消しました: ") + shortID(j.id);
  } catch (err) {
    if (err instanceof Unauthorized) return handleError(err);
    $("status").textContent = (action === "approve" ? "承認" : "取り消し") + "に失敗しました: " + err.message;
    $("status").classList.add("error");
    return;
  }
  refresh();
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
    sessionStorage.setItem(TOKEN_KEY, t);
    showApp();
  });
  $("logout").addEventListener("click", () => { sessionStorage.removeItem(TOKEN_KEY); showLogin(""); });
  $("state").addEventListener("change", (e) => { view.state = e.target.value; refresh(); });
  $("root-clear").addEventListener("click", () => setRoot(""));
  $("refresh").addEventListener("click", refresh);
  $("auto").addEventListener("change", scheduleTimer);
  document.addEventListener("visibilitychange", () => { if (!document.hidden && !$("app").hidden) refresh(); else stopTimer(); });

  const m = location.hash.match(/^#job=(.+)$/);
  if (m) view.selected = decodeURIComponent(m[1]);
  if (sessionStorage.getItem(TOKEN_KEY)) showApp(); else showLogin("");
});
