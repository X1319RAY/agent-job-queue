// Browser UI for the ajq queue: list, detail, approve, cancel and submit, each
// offered only when the token holds the scope. Text from jobs is untrusted: it
// is only ever written with textContent, never as HTML.
"use strict";

const TOKEN_KEY = "ajq.token";
const $ = (id) => document.getElementById(id);
const view = { state: "", root: "", search: "", selected: "", timer: null, busy: false, me: null, jobs: [], agents: [], pending: 0 };
const TERMINAL = new Set(["succeeded", "dead", "cancelled"]);
const KNOWN_AGENTS = ["claude", "codex"];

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

function fmtTime(s) {
  if (!s) return "";
  const d = new Date(s);
  if (isNaN(d)) return s;
  const pad = (n) => String(n).padStart(2, "0");
  return `${pad(d.getMonth() + 1)}/${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

function fmtDur(ms) {
  if (!(ms >= 0)) return "";
  const s = Math.round(ms / 1000);
  if (s < 60) return `${s}秒`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}分${String(s % 60).padStart(2, "0")}秒`;
  return `${Math.floor(m / 60)}時間${String(m % 60).padStart(2, "0")}分`;
}

// How long the job ran, or has been running so far.
function duration(j) {
  if (!j.started_at) return "";
  const end = j.finished_at ? new Date(j.finished_at) : (j.state === "running" ? new Date() : null);
  return end ? fmtDur(end - new Date(j.started_at)) : "";
}

// IDs start with a timestamp, so the tail is what tells them apart.
function shortID(id) { return id.length > 8 ? "…" + id.slice(-8) : id; }

function firstLine(s) { return (s || "").trim().split(/\r?\n/, 1)[0]; }

function badge(value, prefix) {
  return value ? el("span", { class: `badge ${prefix}-${value}` }, value) : "";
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
    setStatus("コピーしました");
  } catch (_) {
    setStatus("コピーできませんでした", true);
  }
}

function copyButton(text, label) {
  return el("button", { type: "button", class: "small", title: "クリップボードにコピー", onclick: () => copyText(text) }, label || "コピー");
}

// --- login -----------------------------------------------------------------

function showLogin(message) {
  stopTimer();
  $("app").hidden = true;
  $("logout").hidden = true;
  $("whoami").textContent = "";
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
      $("new-job").hidden = !canSubmit();
    }
    const q = new URLSearchParams({ limit: "200" });
    if (view.state) q.set("state", view.state);
    if (view.root) q.set("root_id", view.root);
    const [jobs, agents, pending] = await Promise.all([
      api("/jobs?" + q), api("/agents"), api("/jobs?state=awaiting_approval&limit=1000")]);
    view.jobs = jobs.jobs || [];
    view.agents = agents.agents || [];
    renderAgents(view.agents);
    renderPending((pending.jobs || []).length);
    renderJobs();
    if (view.selected) await renderDetail(view.selected);
    setStatus("最終更新 " + fmtTime(new Date().toISOString()));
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

// The count of jobs waiting for a human is kept in the tab title too, so it
// can be seen from another tab.
function renderPending(n) {
  view.pending = n;
  const b = $("pending");
  b.textContent = `承認待ち ${n}`;
  b.classList.toggle("attention", n > 0);
  b.setAttribute("aria-pressed", view.state === "awaiting_approval" ? "true" : "false");
  document.title = (n > 0 ? `(${n}) ` : "") + "ajq キュー";
}

function matches(j, words) {
  if (!words.length) return true;
  const hay = [j.id, j.prompt, j.idempotency_key, j.workdir, j.created_by, j.agent, j.kind, j.lease_owner].join("\n").toLowerCase();
  return words.every((w) => hay.includes(w));
}

function visibleJobs() {
  const words = view.search.toLowerCase().split(/\s+/).filter(Boolean);
  return view.jobs.filter((j) => matches(j, words));
}

function renderJobs() {
  const body = $("jobs");
  body.replaceChildren();
  const jobs = visibleJobs();
  $("empty").hidden = jobs.length > 0;
  $("empty").textContent = view.jobs.length ? "検索に一致するジョブはありません。" : "ジョブはありません。";
  for (const j of jobs) {
    const cls = [j.id === view.selected ? "selected" : "", j.state === "awaiting_approval" ? "needs-approval" : ""].join(" ").trim();
    const summary = firstLine(j.prompt);
    const tr = el("tr", { class: cls, tabindex: "0", "data-id": j.id },
      el("td", {}, fmtTime(j.created_at)),
      el("td", { class: "mono", title: j.id }, shortID(j.id)),
      el("td", {}, j.kind, j.review_round ? ` #${j.review_round}` : ""),
      el("td", {}, j.agent),
      el("td", {}, badge(j.state, "state")),
      el("td", {}, badge(j.review_status, "review")),
      el("td", {}, `${j.attempt}/${j.max_attempts}`),
      el("td", {}, j.lease_owner || ""),
      el("td", {}, duration(j)),
      el("td", {}, j.created_by),
      el("td", { class: "summary", title: (j.prompt || "").slice(0, 500) }, summary));
    tr.addEventListener("click", () => select(j.id));
    tr.addEventListener("keydown", (e) => { if (e.key === "Enter") select(j.id); });
    body.append(tr);
  }
}

// --- detail ----------------------------------------------------------------

function select(id) {
  view.selected = id;
  history.replaceState(null, "", id ? "#job=" + encodeURIComponent(id) : "#");
  for (const tr of $("jobs").children) tr.classList.toggle("selected", tr.dataset.id === id);
  if (!id) { $("detail").hidden = true; return; }
  const row = $("jobs").querySelector(`tr[data-id="${CSS.escape(id)}"]`);
  if (row) row.scrollIntoView({ block: "nearest" });
  renderDetail(id).catch(handleError);
}

// Moves the selection up or down the visible list (keyboard j/k).
function step(delta) {
  const rows = [...$("jobs").children];
  if (!rows.length) return;
  const i = rows.findIndex((tr) => tr.dataset.id === view.selected);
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
  $("state").value = state;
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

  const rows = [
    ["ID", el("span", {}, el("span", { class: "mono" }, j.id), " ", copyButton(j.id))],
    ["状態", badge(j.state, "state")],
    ["レビュー", j.review_status ? el("span", {}, badge(j.review_status, "review"), ` round ${j.review_round}/${j.max_review_rounds}`) : ""],
    ["種類", `${j.kind} / ${j.mode} / ${j.permission}` + (j.kind === "produce" ? (j.auto_review ? "(自動レビューあり)" : "(自動レビューなし)") : "")],
    ["担当", j.agent + (j.review_agent ? ` (レビュー: ${j.review_agent})` : "")],
    ["試行", `${j.attempt}/${j.max_attempts}`],
    ["ワーカー", j.lease_owner ? j.lease_owner + (j.state === "running" && j.lease_until ? `(リース〜${fmtTime(j.lease_until)})` : "") : (j.pin_worker ? `固定: ${j.pin_worker}` : "")],
    ["作業ディレクトリ", el("span", { class: "mono" }, j.workdir)],
    ["セッション", j.agent_session_id ? el("span", {}, el("span", { class: "mono" }, j.agent_session_id), " ", copyButton(j.agent_session_id)) : ""],
    ["キー", el("span", { class: "mono" }, j.idempotency_key)],
    ["作成", `${fmtTime(j.created_at)}(${j.created_by})`],
    ["開始", fmtTime(j.started_at)],
    ["終了", fmtTime(j.finished_at)],
    ["所要時間", duration(j)],
    ["次の実行", fmtTime(j.not_before)],
  ];
  const root = j.root_id || j.id;
  const dl = el("dl");
  for (const [k, v] of rows) if (v) dl.append(el("dt", {}, k), el("dd", {}, v));

  const actions = el("div", { class: "actions" },
    j.state === "awaiting_approval" && can("jobs:approve")
      ? el("button", { type: "button", class: "primary", title: "a キー", onclick: () => act(j, "approve") }, "承認") : "",
    !TERMINAL.has(j.state) && can("jobs:cancel")
      ? el("button", { type: "button", class: "danger", onclick: () => act(j, "cancel") }, "取り消し") : "",
    j.kind === "produce" && canSubmit()
      ? el("button", { type: "button", onclick: () => openNewJob(j, false) }, "複製して新規") : "",
    j.agent_session_id && TERMINAL.has(j.state) && canSubmit()
      ? el("button", { type: "button", title: "同じセッションを再開して、続きの指示を出します", onclick: () => openNewJob(j, true) }, "続きを依頼") : "");

  const parts = [
    el("div", { class: "detail-head" },
      el("h2", {}, "ジョブ詳細"),
      el("button", { type: "button", onclick: () => setRoot(root) }, "このワークフローだけ表示"),
      j.parent_id ? el("button", { type: "button", onclick: () => select(j.parent_id) }, "親ジョブ") : "",
      el("button", { type: "button", title: "Esc キー", onclick: () => select("") }, "閉じる")),
    dl,
  ];
  if (actions.childElementCount) parts.push(actions);
  if (j.error_class || j.error_message) {
    parts.push(el("h3", {}, "エラー"), el("pre", { class: "error" }, [j.error_class, j.error_message].filter(Boolean).join(": ")));
  }
  const result = parseResult(j.result_json);
  const answer = result && typeof result === "object" ? result.text : "";
  if (answer) {
    parts.push(el("h3", {}, "回答 ", copyButton(answer)), el("pre", { class: "answer" }, answer));
  }
  if (result && typeof result === "object" && Array.isArray(result.artifacts) && result.artifacts.length) {
    const list = el("ul", { class: "artifacts" });
    for (const a of result.artifacts) list.append(el("li", {}, el("span", { class: "mono" }, a.path), a.bytes !== undefined ? ` (${a.bytes} バイト)` : ""));
    parts.push(el("h3", {}, "成果物"), list);
    if (result.artifact_dir) parts.push(el("p", { class: "muted mono" }, result.artifact_dir));
  }
  parts.push(el("h3", {}, "プロンプト ", copyButton(j.prompt)), el("pre", {}, j.prompt));
  if (j.expected_artifacts && j.expected_artifacts.length) {
    parts.push(el("h3", {}, "期待する成果物"), el("pre", {}, j.expected_artifacts.join("\n")));
  }
  if (j.result_json) {
    parts.push(el("details", { "data-key": "result", open: openDetails.has("result") },
      el("summary", {}, "結果(JSON 全体)"), el("pre", {}, pretty(j.result_json))));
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
  const what = `${j.agent} / ${j.kind} / ${j.mode} / ${j.permission}\n作業ディレクトリ: ${j.workdir}\nID: ${j.id}`;
  const question = action === "approve"
    ? `このジョブを承認して実行待ちにしますか?\n\n${what}\n\n内容: ${firstLine(j.prompt).slice(0, 200)}\n\nプロンプト全体は詳細欄で確認してください。`
    : `このジョブを取り消しますか? 元に戻せません。\n\n${what}` +
      (j.root_id ? "\n\nワークフローの途中のジョブなので、ワークフローはエスカレーションになります。"
                 : "\n\n終わっていないレビューや修正のジョブも一緒に取り消されます。");
  if (!confirm(question)) return;
  try {
    await api("/jobs/" + encodeURIComponent(j.id) + "/" + action, "POST");
    setStatus((action === "approve" ? "承認しました: " : "取り消しました: ") + shortID(j.id));
  } catch (err) {
    if (err instanceof Unauthorized) return handleError(err);
    setStatus((action === "approve" ? "承認" : "取り消し") + "に失敗しました: " + err.message, true);
    return;
  }
  refresh();
}

// --- new job ---------------------------------------------------------------

// A fresh key per opened form, so pressing submit twice registers one job.
function newKey() {
  const d = new Date();
  const pad = (n) => String(n).padStart(2, "0");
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
  f.workdir.value = base.workdir || "";
  $("workdirs").replaceChildren(...[...new Set(view.jobs.map((j) => j.workdir))].map((w) => el("option", { value: w })));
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
  f.prompt.focus();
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
  if (f.dataset.session) job.agent_session_id = f.dataset.session;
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
  const what = `${job.agent} / ${job.mode} / ${job.permission}\n作業ディレクトリ: ${job.workdir}\n` +
    (job.require_approval ? "承認待ちで登録します(承認するまで動きません)。" : "すぐに実行待ちになります(承認なし)。");
  if (!job.require_approval && !confirm("このジョブを登録しますか?\n\n" + what)) return;
  f.submit_btn.disabled = true;
  try {
    const j = await api("/jobs", "POST", job);
    $("job-dialog").close();
    setStatus(`登録しました: ${shortID(j.id)}(${j.state})`);
    view.selected = j.id;
    history.replaceState(null, "", "#job=" + encodeURIComponent(j.id));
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
  if ($("app").hidden || $("job-dialog").open || e.ctrlKey || e.metaKey || e.altKey) return;
  const t = e.target;
  if (t instanceof HTMLInputElement || t instanceof HTMLTextAreaElement || t instanceof HTMLSelectElement) {
    if (e.key === "Escape" && t.id === "search") { t.value = ""; view.search = ""; renderJobs(); t.blur(); }
    return;
  }
  const keys = {
    j: () => step(1), ArrowDown: () => step(1),
    k: () => step(-1), ArrowUp: () => step(-1),
    Escape: () => select(""),
    "/": () => $("search").focus(),
    r: () => refresh(),
    n: () => { if (canSubmit()) openNewJob(null, false); },
    a: () => { const b = $("detail").querySelector("button.primary"); if (b && !$("detail").hidden) b.click(); },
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
  $("state").addEventListener("change", (e) => setState(e.target.value));
  $("pending").addEventListener("click", () => setState(view.state === "awaiting_approval" ? "" : "awaiting_approval"));
  $("search").addEventListener("input", (e) => { view.search = e.target.value; renderJobs(); });
  $("root-clear").addEventListener("click", () => setRoot(""));
  $("refresh").addEventListener("click", refresh);
  $("auto").addEventListener("change", scheduleTimer);
  $("new-job").addEventListener("click", () => openNewJob(null, false));
  $("job-form").addEventListener("submit", submitJob);
  $("job-cancel").addEventListener("click", () => $("job-dialog").close());
  document.addEventListener("keydown", onKey);
  document.addEventListener("visibilitychange", () => { if (!document.hidden && !$("app").hidden) refresh(); else stopTimer(); });

  const m = location.hash.match(/^#job=(.+)$/);
  if (m) view.selected = decodeURIComponent(m[1]);
  if (getToken()) showApp(); else showLogin("");
});
