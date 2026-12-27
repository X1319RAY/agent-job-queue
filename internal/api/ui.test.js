const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const read = name => fs.readFileSync(__dirname + "/ui/" + name);

test("j/k scrolling keeps the selected row clear of the sticky header and the FAB", () => {
  const css = read("style.css").toString();
  const js = read("app.js").toString();
  assert.match(css, /\.appbar \{[^}]*position: sticky; top: 0/);
  assert.match(css, /html \{[^}]*scroll-padding-top: calc\(var\(--appbar-h\) \+ \d+px\)/);
  assert.match(css, /html \{[^}]*scroll-padding-bottom: var\(--fab-space\)/);
  assert.match(css, /\.detail \{[^}]*position: sticky; top: calc\(var\(--appbar-h\)/);
  assert.match(js, /row\.scrollIntoView\(\{ block: "nearest" \}\)/);
  assert.match(js, /setProperty\("--appbar-h", bar\.offsetHeight \+ "px"\)/);
  assert.match(js, /trackAppbarHeight\(\);/);
});

test("installed app links square PNG icons", () => {
  const html = read("index.html").toString();
  assert.match(html, /rel="manifest" href="manifest.webmanifest"/);
  assert.match(html, /rel="apple-touch-icon" href="icon-180.png"/);
  const manifest = JSON.parse(read("manifest.webmanifest"));
  assert.equal(manifest.start_url, "./");
  for (const size of [180, 192, 512]) {
    const src = `icon-${size}.png`;
    if (size !== 180) assert.ok(manifest.icons.some(i => i.src === src && i.sizes === `${size}x${size}` && i.type === "image/png"));
    const png = read(src);
    assert.equal(png.toString("ascii", 1, 4), "PNG");
    assert.equal(png.readUInt32BE(16), size);
    assert.equal(png.readUInt32BE(20), size);
  }
});

test("refresh preserves list position and selected job after fetching", async () => {
  const page = { scrollTop: 620 };
  const jobs = { scrollTop: 85, replaceChildren() { page.scrollTop = this.scrollTop = 0; } };
  const document = { scrollingElement: page, addEventListener() {}, getElementById: id => id === "jobs" ? jobs : {} };
  const context = vm.createContext({ document, URLSearchParams });
  context.localStorage = { getItem: () => "ja" };
  context.navigator = { language: "ja" };
  vm.runInContext(read("i18n.js").toString(), context);
  vm.runInContext(read("app.js").toString(), context);
  vm.runInContext(`
    view.me = {};
    view.selected = "job1";
    view.pages = 2;
    api = async path => {
      if (path.startsWith("/jobs?limit=")) globalThis.listRequest = path;
      return {};
    };
    renderWorkers = renderWorkerFilter = renderAgents = renderPending = setStatus = scheduleTimer = () => {};
    renderDetail = async id => { globalThis.detail = id; };
    handleError = err => { throw err; };
  `, context);
  await context.refresh();
  assert.equal(page.scrollTop, 620);
  assert.equal(jobs.scrollTop, 85);
  assert.equal(context.detail, "job1");
  assert.equal(context.listRequest, "/jobs?limit=20&include_reviews=true");
});

// modelUI loads app.js with a fake DOM that keeps the datalists it is given.
function modelUI() {
  const html = read("index.html").toString();
  const model = { value: "custom-model", setAttribute(k, v) { this[k] = v; } };
  const form = { model, agent: {}, target_worker: {} };
  const lists = {};
  for (const m of html.matchAll(/<datalist id="(models-[^"]+)">/g)) {
    lists[m[1]] = { replaceChildren(...nodes) { this.options = nodes.map(n => n.attrs.value); } };
  }
  const document = { addEventListener() {}, getElementById: id => id === "job-form" ? form : lists[id] || { replaceChildren() {} } };
  const context = vm.createContext({ document });
  context.localStorage = { getItem: () => "ja" };
  context.navigator = { language: "ja" };
  vm.runInContext(read("i18n.js").toString(), context);
  vm.runInContext(read("app.js").toString(), context);
  const inputs = [];
  context.can = () => false;
  context.whoCanRun = () => ({});
  context.el = (tag, attrs, ...children) => {
    if (tag === "input") inputs.push(attrs);
    return { tag, attrs, children, dataset: {}, append() {}, addEventListener() {} };
  };
  return { context, model, form, lists, inputs };
}

test("tier and direct model inputs share agent suggestions and allow custom names", () => {
  const { context, model, form, lists, inputs } = modelUI();
  context.renderModels({ claude: { deep: "custom-model" } });
  const byName = Object.fromEntries(inputs.map(i => [i.name, i]));
  assert.equal(byName["claude/deep"].value, "custom-model");
  for (const [agent, names] of Object.entries({
    agy: [],
    claude: ["haiku", "sonnet", "opus", "fable"],
    codex: ["gpt-6-luna", "gpt-6.1-terra", "gpt-6.2-sol", "gpt-6.3-astra"],
  })) {
    form.agent.value = agent;
    context.updateTargetHint();
    assert.equal(model.value, "custom-model");
    assert.ok(lists[model.list], agent);
    assert.deepEqual(lists[model.list].options, names);
    for (const tier of ["light", "standard", "deep"]) assert.equal(byName[agent + "/" + tier].list, model.list);
  }
});

test("model form lists Antigravity, Claude, then Codex, each light to deep", () => {
  const { context, inputs } = modelUI();
  context.renderModels({});
  assert.deepEqual(inputs.map(i => i.name), ["agy", "claude", "codex"].flatMap(a => ["light", "standard", "deep"].map(t => a + "/" + t)));
  assert.match(read("style.css").toString(), /#models-form \.grid \{ grid-template-columns: repeat\(3, 1fr\); \}/);
});

// tierUI loads app.js with persistent fake elements so the worker picker and
// the save handler can be driven.
function tierUI(workers) {
  const nodes = {};
  const document = { addEventListener() {}, getElementById: id => (nodes[id] ||= { id, replaceChildren(...c) { this.children = c; }, append(...c) { this.children.push(...c); } }) };
  const context = vm.createContext({ document, encodeURIComponent });
  context.localStorage = { getItem: () => "en" };
  context.navigator = { language: "en" };
  vm.runInContext(read("i18n.js").toString(), context);
  vm.runInContext(read("app.js").toString(), context);
  const made = [];
  context.el = (tag, attrs, ...children) => {
    const n = { tag, attrs: attrs || {}, children, dataset: {}, append(...c) { children.push(...c); }, set textContent(v) { children.splice(0, children.length, v); }, get textContent() { return children.join(""); } };
    made.push(n);
    return n;
  };
  context.can = () => true;
  context.machine = name => name;
  context.view = vm.runInContext("view", context);
  context.view.workers = workers;
  const puts = [];
  context.api = async (path, method, body) => { puts.push([path, method, body]); return body; };
  const text = n => typeof n === "string" ? n : (n.children || []).map(text).join("");
  return { context, nodes, made, puts, text };
}

const reportingWorkers = () => [
  { name: "dw", display_name: "DW", online: true, agents: ["codex", "agy"], tiers: { codex: { deep: "gpt-own" } },
    models: { codex: { source: "cache", fetched_at: "2026-12-24T03:00:00Z", models: [{ id: "gpt-6.3-astra", display_name: "GPT-6.3 Astra" }, { id: "gpt-own" }] },
              agy: { source: "builtin", models: [], error: "agy models: exit status 1" } } },
  { name: "mv", display_name: "MV", online: false, agents: ["codex"], tiers: {},
    models: { codex: { source: "cache", models: [{ id: "gpt-6.3-astra" }, { id: "gpt-6.2-sol" }] } } },
];

test("model suggestions come from reported lists, merged across workers, else built in", () => {
  const { context } = tierUI(reportingWorkers());
  const ids = (agent, worker) => [...context.modelChoices(agent, worker).map(m => m.id)];
  assert.deepEqual(ids("codex", ""), ["gpt-6.3-astra", "gpt-own", "gpt-6.2-sol"]);
  assert.deepEqual(ids("codex", "mv"), ["gpt-6.3-astra", "gpt-6.2-sol"]);
  assert.match(context.modelChoices("codex", "")[0].label, /GPT-6\.3 Astra.*DW, MV/);
  assert.deepEqual(ids("claude", "dw"), ["haiku", "sonnet", "opus", "fable"]);
});

test("tier table is chosen per worker, falls back to the shared table and saves to the worker", async () => {
  const { context, nodes, made, puts, text } = tierUI(reportingWorkers());
  context.renderModels({ codex: { deep: "gpt-6.3-astra", light: "gpt-6-luna" } });
  const picker = nodes["models-worker"];
  assert.deepEqual(picker.children.map(o => o.attrs.value), ["", "dw", "mv"]);
  assert.equal(made.filter(n => n.tag === "input").find(i => i.attrs.name === "codex/deep").attrs.value, "gpt-6.3-astra");

  picker.value = "dw";
  picker.onchange();
  const inputs = Object.fromEntries(made.filter(n => n.tag === "input").slice(-9).map(i => [i.attrs.name, i]));
  assert.equal(inputs["codex/deep"].attrs.value, "gpt-own");
  assert.equal(inputs["codex/light"].attrs.value, "");
  assert.equal(inputs["codex/light"].attrs.placeholder, "gpt-6-luna");
  assert.deepEqual(nodes["models-codex"].children.map(o => o.attrs.value), ["gpt-6.3-astra", "gpt-own"]);

  const form = nodes["models-form"];
  context.FormData = class { constructor() { return [["codex/standard", " gpt-6.3-astra "], ["agy/deep", ""]]; } };
  await form.onsubmit({ preventDefault() {} });
  assert.deepEqual(JSON.parse(JSON.stringify(puts.at(-1))), ["/workers/dw/tiers", "PUT", { codex: { standard: "gpt-6.3-astra" } }]);
  assert.deepEqual(JSON.parse(JSON.stringify(context.view.workers[0].tiers)), { codex: { standard: "gpt-6.3-astra" } });
  assert.match(text(form), /Saved/);
});

test("a worker's table can be reset to the shared table, which the shared view does not offer", async () => {
  const { context, made, puts } = tierUI(reportingWorkers());
  context.renderModels({ codex: { light: "gpt-6-luna" } });
  const resets = () => made.filter(n => n.tag === "button" && n.attrs["data-i18n"] === "models.reset");
  assert.equal(resets().length, 0);
  context.view.modelsWorker = "dw";
  context.renderModels();
  const reset = resets().at(-1);
  assert.ok(reset);
  await reset.attrs.onclick();
  assert.deepEqual(JSON.parse(JSON.stringify(puts.at(-1))), ["/workers/dw/tiers", "PUT", {}]);
  assert.deepEqual(JSON.parse(JSON.stringify(context.view.workers[0].tiers)), {});
  const inputs = Object.fromEntries(made.filter(n => n.tag === "input").slice(-9).map(i => [i.attrs.name, i]));
  assert.equal(inputs["codex/deep"].attrs.value, "");
  assert.equal(inputs["codex/light"].attrs.placeholder, "gpt-6-luna");
});

test("models missing from a worker's list are noted but still saved", async () => {
  const { context, nodes, made, puts } = tierUI(reportingWorkers());
  context.view.modelsWorker = "mv";
  context.renderModels({});
  assert.match(context.modelNote("codex", "mv", "gpt-own"), /MV/);
  assert.equal(context.modelNote("codex", "mv", "gpt-6.2-sol"), "");
  assert.match(context.modelNote("codex", "", "gpt-9"), /\S/);
  assert.equal(context.modelNote("codex", "", "gpt-own"), "");
  // Built-in fallbacks and unreported agents never produce a note.
  assert.equal(context.modelNote("agy", "dw", "gemini-x"), "");
  assert.equal(context.modelNote("claude", "", "claude-opus-5-5"), "");
  const input = made.filter(n => n.tag === "input").find(i => i.attrs.name === "codex/deep");
  const note = made.filter(n => n.tag === "small").find(n => n.attrs["data-for"] === "codex/deep");
  input.value = "gpt-own";
  input.oninput();
  assert.match(note.textContent, /MV/);
  context.FormData = class { constructor() { return [["codex/deep", "gpt-own"]]; } };
  await nodes["models-form"].onsubmit({ preventDefault() {} });
  assert.equal(puts.at(-1)[0], "/workers/mv/tiers");
});

test("worker cards show each agent's model list source and errors", () => {
  const { context, text } = tierUI(reportingWorkers());
  const card = text(context.workerCard(context.view.workers[0]));
  assert.match(card, /Antigravity.*built-in.*agy models: exit status 1/);
  assert.match(card, /Codex.*2.*models_cache\.json/);
  assert.match(text(context.workerCard({ name: "x", display_name: "X", agents: [], tiers: {} })), /restart/i);
});

test("agents are offered and named Antigravity, Claude, Codex", () => {
  const c = translations("en");
  vm.runInContext(read("app.js").toString(), c);
  assert.deepEqual([...vm.runInContext("KNOWN_AGENTS", c)], ["agy", "claude", "codex"]);
  assert.deepEqual(["agy", "claude", "codex", "other"].map(c.agentName), ["Antigravity", "Claude", "Codex", "Other"]);
  vm.runInContext('view.workers = [{ name: "w", display_name: "W", online: true, agents: ["agy"] }]', c);
  assert.match(c.whoCanRun("agy", "", false).text, /Antigravity/);
  assert.match(c.whoCanRun("claude", "w", false).text, /Claude/);
});

test("model form explains read-only access only without models:write", () => {
  const form = {
    replaceChildren(...nodes) { this.nodes = nodes; },
    append(node) { this.nodes.push(node); },
  };
  const document = { addEventListener() {}, getElementById: () => form };
  const context = vm.createContext({ document });
  context.localStorage = { getItem: () => "ja" };
  context.navigator = { language: "ja" };
  vm.runInContext(read("i18n.js").toString(), context);
  vm.runInContext(read("app.js").toString(), context);
  context.el = (tag, attrs, ...children) => ({ tag, attrs, children, dataset: {}, append(node) { children.push(node); } });
  for (const editable of [false, true, false]) {
    context.can = scope => editable && scope === "models:write";
    context.renderModels({});
    assert.equal(JSON.stringify(form.nodes).includes("編集には models:write 権限が必要です（現在のトークンにはありません）"), !editable);
    assert.equal(form.nodes.some(node => node.tag === "button"), editable);
    for (const label of form.nodes[0].children) assert.equal(label.children[1].attrs.readonly, !editable);
  }
});

test("propose-only users see why approval is mandatory", async () => {
  assert.match(read("index.html").toString(), /id="approval-note" hidden data-i18n="job.approval_note">Submitting without approval requires jobs:create/);
  const note = {};
  const document = { scrollingElement: {}, addEventListener() {}, getElementById: id => id === "approval-note" ? note : {} };
  const context = vm.createContext({ document, URLSearchParams });
  context.localStorage = { getItem: () => "ja" };
  context.navigator = { language: "ja" };
  vm.runInContext(read("i18n.js").toString(), context);
  vm.runInContext(read("app.js").toString(), context);
  vm.runInContext("renderWorkers = renderWorkerFilter = renderAgents = renderPending = renderJobs = setStatus = scheduleTimer = () => {}", context);
  context.handleError = err => { throw err; };
  for (const scope of ["jobs:propose", "jobs:create"]) {
    vm.runInContext("view.me = null", context);
    context.api = async path => path === "/whoami" ? { scopes: [scope] } : {};
    await context.refresh();
    assert.equal(note.hidden, scope === "jobs:create");
  }
});

function translations(language = "en-US", stored = null) {
  const context = vm.createContext({
    navigator: { language },
    localStorage: { getItem: key => key === "ajq.lang" ? stored : null },
    document: { addEventListener() {} },
  });
  vm.runInContext(read("i18n.js").toString(), context);
  return context;
}

test("translation dictionaries cover all UI keys", () => {
  const context = translations();
  const messages = vm.runInContext("MESSAGES", context);
  assert.deepEqual(Object.keys(messages.ja).sort(), Object.keys(messages.en).sort());
  const html = read("index.html").toString();
  const js = read("app.js").toString();
  vm.runInContext(js, context);
  const keys = [
    ...Array.from(html.matchAll(/data-i18n(?:-title|-placeholder|-aria-label)?="([^"]+)"/g), m => m[1]),
    ...Array.from(js.matchAll(/\bt\(["']([^"']+)["']/g), m => m[1]),
    ...Object.values(vm.runInContext("STATE", context)).map(state => state.label),
    ...Object.values(vm.runInContext("KIND", context)),
    ...Object.values(vm.runInContext("REVIEW", context)),
    ...Object.values(vm.runInContext("MODEL_SOURCES", context)),
  ];
  assert.ok(keys.length > 20);
  for (const key of keys) for (const lang of ["ja", "en"]) assert.ok(Object.hasOwn(messages[lang], key), lang + ": " + key);
});

test("UI source uses English defaults and translation keys", () => {
  const html = read("index.html").toString().replace(/<!--[\s\S]*?-->/g, "").replaceAll('<option value="ja">日本語</option>', "");
  const js = read("app.js").toString().replace(/^\s*\/\/.*$/gm, "").replace(/\/\*[\s\S]*?\*\//g, "");
  for (const source of [html, js]) assert.doesNotMatch(source, /[\u3040-\u30ff\u3400-\u9fff]/);
  assert.match(html, /<script src="i18n.js" defer><\/script>\s*<script src="app.js" defer>/);
});

test("language preference and translation fallback", () => {
  for (const [browser, stored, expected] of [["ja-JP", null, "ja"], ["fr", null, "en"], ["ja", "en", "en"], ["en", "ja", "ja"], ["ja", "invalid", "ja"]]) {
    const context = translations(browser, stored);
    const messages = vm.runInContext("MESSAGES", context);
    assert.equal(context.t("login.title"), messages[expected]["login.title"]);
    messages[expected]["test.substitution"] = "Hello {name}";
    assert.equal(context.t("test.substitution", { name: "Ada" }), "Hello Ada");
    messages.en["test.fallback"] = "Hello {name}";
    assert.equal(context.t("test.fallback", { name: "Ada" }), "Hello Ada");
    assert.equal(context.t("missing.key"), "missing.key");
  }
});


test("setLang saves preference and reapplies translated attributes", () => {
  const context = translations("ja-JP");
  const attributes = {};
  const node = { getAttribute: () => "login.title", setAttribute: (key, value) => { attributes[key] = value; } };
  const selectors = ["app-lang", "login-lang", "job-lang", "workers-lang", "tokens-lang"].map(() => ({}));
  const ids = ["app-lang", "login-lang", "job-lang", "workers-lang", "tokens-lang"];
  const saved = {};
  context.document = {
    documentElement: {}, querySelectorAll: () => [node],
    getElementById: id => selectors[ids.indexOf(id)],
  };
  context.localStorage.setItem = (key, value) => { saved[key] = value; };
  context.setLang("en");
  assert.equal(saved["ajq.lang"], "en");
  assert.equal(context.document.documentElement.lang, "en");
  assert.equal(node.textContent, "Sign in with a token");
  for (const attr of ["title", "placeholder", "aria-label"]) assert.equal(attributes[attr], node.textContent);
  assert.ok(selectors.every(select => select.value === "en"));
  context.setLang("ja");
  assert.equal(node.textContent, "トークンでログイン");
  assert.ok(selectors.every(select => select.value === "ja"));
});

test("switching languages redraws the current view without resetting forms", () => {
  const context = translations("ja");
  const page = { scrollTop: 620 };
  const list = { scrollTop: 85 };
  const dialog = { open: true, scrollTop: 45 };
  const nodes = {
    jobs: list, app: { hidden: false }, "job-dialog": dialog,
    "workers-dialog": { open: false }, "job-form": { prompt: { value: "draft" } },
  };
  context.document = {
    scrollingElement: page, querySelector: () => dialog,
    addEventListener() {}, getElementById: id => nodes[id] || {},
  };
  vm.runInContext(read("app.js").toString(), context);
  vm.runInContext(`
    view.selected = "job1";
    view.detail = { id: "job1", j: {}, ev: {} };
    setLang = lang => { currentLang = lang; };
    renderWorkers = renderWorkerFilter = renderAgents = renderPending = () => {};
    renderJobs = () => { document.scrollingElement.scrollTop = $("jobs").scrollTop = 0; };
    drawDetail = id => { globalThis.detail = id; };
    updateTargetHint = () => { globalThis.updatedHint = true; };
  `, context);
  context.changeLanguage("en");
  assert.equal(page.scrollTop, 620);
  assert.equal(list.scrollTop, 85);
  assert.equal(dialog.scrollTop, 45);
  assert.equal(context.detail, "job1");
  assert.equal(context.updatedHint, true);
  assert.equal(nodes["job-form"].prompt.value, "draft");
});

test("tab title shows the number of jobs awaiting approval", () => {
  const chip = { classList: { toggle() {} }, querySelector: () => ({}) };
  const document = { addEventListener() {}, getElementById: () => chip, title: "" };
  const context = vm.createContext({ document });
  context.localStorage = { getItem: () => "en" };
  context.navigator = { language: "en" };
  vm.runInContext(read("i18n.js").toString(), context);
  vm.runInContext(read("app.js").toString(), context);
  context.renderPending(3);
  assert.equal(document.title, "(3) AJQ");
  context.renderPending(0);
  assert.equal(document.title, "AJQ");
});

test("app and manifest are named AJQ", () => {
  assert.equal(JSON.parse(read("manifest.webmanifest").toString()).name, "AJQ");
  assert.match(read("index.html").toString(), /<title>AJQ<\/title>/);
  assert.doesNotMatch(read("app.js").toString(), /ajq queue/);
});

test("token scope summary explains submission approval", () => {
  for (const lang of ["en", "ja"]) {
    const context = translations(lang);
    vm.runInContext(read("app.js").toString(), context);
    const propose = context.tokenSummary(["jobs:read", "jobs:propose"]);
    const create = context.tokenSummary(["jobs:read", "jobs:propose", "jobs:create"]);
    const approval = lang === "ja" ? "登録したジョブは必ず承認待ちになる" : "Submissions always wait for approval";
    const direct = lang === "ja" ? "承認なしでジョブを流せる" : "Can submit jobs without approval";
    assert.ok(propose.includes(approval));
    assert.ok(!propose.includes(direct));
    assert.ok(create.includes(direct));
    assert.ok(!create.includes(approval));
  }
});

test("token dialog leaves the CLI to the README", () => {
  assert.doesNotMatch(read("index.html").toString(), /ajq token new/);
  const messages = vm.runInContext("MESSAGES", translations("ja"));
  for (const lang of ["ja", "en"]) for (const text of Object.values(messages[lang])) assert.doesNotMatch(text, /ajq token new/);
});

test("token summary names tokens:write", () => {
  const context = translations("ja");
  vm.runInContext(read("app.js").toString(), context);
  assert.ok(context.tokenSummary(["tokens:write"]).includes("トークンを発行できる"));
});

function tokenUI(scopes, clipboard) {
  const make = () => ({ hidden: true, value: "", textContent: "", dataset: {}, classList: { toggle() {} } });
  const nodes = {};
  for (const id of ["token-issue", "token-result", "token-value", "token-copy-status", "token-form-summary", "token-form-error"]) nodes[id] = make();
  const copied = [];
  nodes["token-value"].select = () => copied.push("selected");
  const document = {
    addEventListener() {}, getElementById: id => nodes[id] || make(),
    execCommand: cmd => { copied.push(cmd); return true; },
  };
  const context = vm.createContext({ document, isSecureContext: false });
  context.window = context;
  context.localStorage = { getItem: () => "en" };
  context.navigator = { language: "en", clipboard };
  vm.runInContext(read("i18n.js").toString(), context);
  vm.runInContext(read("app.js").toString(), context);
  vm.runInContext(`view.me = { name: "reed", scopes: ${JSON.stringify(scopes)} }`, context);
  return { context, nodes, copied };
}

test("only tokens:write sees the issue form", () => {
  for (const [scopes, hidden] of [[["jobs:read"], true], [["jobs:read", "tokens:write"], false]]) {
    const { context, nodes } = tokenUI(scopes);
    context.renderTokenIssue();
    assert.equal(nodes["token-issue"].hidden, hidden);
  }
});

test("issued token is shown once, copied without a secure context, then forgotten", async () => {
  const { context, nodes, copied } = tokenUI(["jobs:read", "tokens:write"], undefined);
  context.showTokenResult("ajq_dummy-value");
  assert.equal(nodes["token-result"].hidden, false);
  assert.equal(nodes["token-value"].value, "ajq_dummy-value");
  await context.copyToken();
  assert.deepEqual(copied, ["selected", "copy"]);
  assert.equal(nodes["token-copy-status"].textContent, "Copied");
  context.clearTokenResult();
  assert.equal(nodes["token-result"].hidden, true);
  assert.equal(nodes["token-value"].value, "");
  assert.equal(nodes["token-copy-status"].textContent, "");
  assert.doesNotMatch(JSON.stringify(vm.runInContext("view", context)), /ajq_dummy-value/);
});

test("lane selection pins the destination and uses job submission scopes", () => {
  const c = translations("en");
  vm.runInContext(read("app.js").toString(), c);
  const form = Object.fromEntries(["agent","workdir","target_worker","project","lane_role","lane"].map(k=>[k,{}]));
  form.dataset = {};
  form.lane.value = "L";
  c.updateTargetHint = () => {};
  vm.runInContext('view.lanes=[{id:"L",agent:"codex",target_worker:"w",workdir:"/a",project:"p",role:"editor"}]', c);
  c.chooseLane(form);
  assert.equal(form.workdir.value, "/a");
  assert.equal(form.target_worker.disabled, true);
  assert.equal(form.project.value, "p");
  for (const [scopes, creator, allowed] of [
    [["jobs:read"],"me",false], [["jobs:propose"],"me",false], [["jobs:create"],"me",true],
    [["jobs:create"],"other",false], [["jobs:create","tokens:write"],"other",true]]) {
    vm.runInContext('view.me={name:"me",scopes:'+JSON.stringify(scopes)+'}',c);
    assert.equal(c.laneActions({state:"active",created_by:creator}).length > 0, allowed);
  }
});

test("session list and detail show history and degraded handoffs", async () => {
  const c = translations("en");
  vm.runInContext(read("app.js").toString(), c);
  const panel = {querySelectorAll:()=>[],replaceChildren(...children){this.children=children;}};
  c.document.getElementById=()=>panel;
  c.el=(tag,attrs,...children)=>({tag,children});
  c.lane={id:"lane",project:"demo",agent:"codex",role:"editor",state:"active",policy:{warn_after_failures:3},
    current_generation:{generation:2,degraded:true},generations:[{generation:2,degraded:true,handoff_json:{purpose:"continue"}}]};
  c.api=async path=>path.endsWith("/events")?{events:[]}:path.startsWith("/jobs")?{jobs:[]}:c.lane;
  vm.runInContext('view.lanes=[lane];view.laneTab=true;view.me={scopes:["jobs:read"]}',c);
  await c.renderLanes();
  assert.match(JSON.stringify(panel.children),/editor/);
  vm.runInContext('view.laneID="lane"',c);
  await c.renderLanes();
  const page=JSON.stringify(panel.children);
  assert.match(page,/Degraded handoff/);
  assert.match(page,/continue/);
  assert.doesNotMatch(page,/Rotate session/);
});

test("display name editor targets the immutable token name and preserves input on failure", async () => {
  const { context } = tokenUI(["jobs:read", "tokens:write"]);
  const calls = [];
  context.el = (tag, attrs, ...children) => ({
    tag, attrs, children, value: attrs?.value, addEventListener(_, handler) { this.submit = handler; },
  });
  context.api = async (...args) => { calls.push(args); throw new Error("save failed"); };
  const editor = context.displayNameEditor({ name: "Claude", display_name: "Claude" });
  const form = editor.children[1];
  const input = form.children[0].children[1];
  input.value = "Claude@DW";
  await form.submit({ preventDefault() {} });
  assert.equal(calls[0][0], "/tokens/Claude/display-name");
  assert.equal(calls[0][1], "PUT");
  assert.equal(calls[0][2].display_name, "Claude@DW");
  assert.equal(input.value, "Claude@DW");
  assert.equal(form.children[2].textContent, "save failed");
  assert.equal(form.children[1].children[0].disabled, false);
  for (const editable of [false, true]) {
    context.can = () => editable;
    context.tokenAvatar = () => ({});
    const card = context.tokenCard({ name: "Claude", display_name: "Claude", scopes: [] });
    assert.equal(!!card.children[3], editable);
  }
});

test("default list requests ten non-reviews and filtered history retains 200 jobs", () => {
  const context = vm.createContext({ document: { addEventListener() {} }, URLSearchParams,
    localStorage: { getItem: () => "en" }, navigator: { language: "en" } });
  vm.runInContext(read("i18n.js").toString(), context);
  vm.runInContext(read("app.js").toString(), context);
  const query = () => new URLSearchParams(vm.runInContext("jobListQuery()", context));
  assert.equal(query().get("limit"), "10");
  vm.runInContext("view.pages = 2", context);
  assert.equal(query().get("limit"), "20");
  assert.equal(query().get("include_reviews"), "true");
  for (const [field, value, reset] of [["state", "queued", ""], ["root", "root1", ""],
    ["worker", "win", "*"], ["search", "older job", ""]]) {
    vm.runInContext("view." + field + " = " + JSON.stringify(value), context);
    assert.equal(query().get("limit"), "200");
    assert.equal(query().has("include_reviews"), false);
    vm.runInContext("view." + field + " = " + JSON.stringify(reset), context);
  }
});

test("older jobs button counts non-reviews, resets on filters and caps at 1000", () => {
  const nodes = { jobs: { replaceChildren() {} }, empty: {}, more: {} };
  const context = vm.createContext({ document: { addEventListener() {}, getElementById: id => nodes[id] ||= {} },
    URLSearchParams, localStorage: { getItem: () => "en" }, navigator: { language: "en" } });
  vm.runInContext(read("i18n.js").toString(), context);
  vm.runInContext(read("app.js").toString(), context);
  vm.runInContext(`
    jobRow = () => ({});
    renderFilters = () => {};
    refresh = () => { globalThis.request = jobListQuery(); };
    view.jobs = Array.from({length: 9}, (_, i) => ({id: String(i), kind: "produce"}));
    view.jobs.push({id: "r", kind: "review"});
    renderJobs();
  `, context);
  assert.equal(nodes.more.hidden, true);
  vm.runInContext('view.jobs.push({id: "f", kind: "fix"}); renderJobs()', context);
  assert.equal(nodes.more.hidden, false);
  assert.match(read("index.html").toString(), /id="more"[^>]*hidden[^>]*data-i18n="jobs.more"/);
  assert.match(read("app.js").toString(), /\$\("more"\)\.addEventListener\("click", loadMore\)/);
  context.loadMore();
  assert.equal(new URLSearchParams(context.request).get("limit"), "20");
  context.renderJobs();
  assert.equal(nodes.more.hidden, true);
  for (const [change, clear] of [
    ['setState("queued")', 'setState("")'],
    ['setRoot("root1")', 'setRoot("")'],
    ['changeLocalFilter("worker", "win")', 'changeLocalFilter("worker", "*")'],
    ['changeLocalFilter("search", "older")', 'changeLocalFilter("search", "")'],
  ]) {
    vm.runInContext("view.pages = 2; " + change + "; renderJobs()", context);
    assert.equal(vm.runInContext("view.pages", context), 1);
    assert.equal(nodes.more.hidden, true);
    assert.equal(new URLSearchParams(context.jobListQuery()).get("limit"), "200");
    vm.runInContext(clear, context);
    assert.equal(new URLSearchParams(context.jobListQuery()).get("limit"), "10");
  }
  vm.runInContext('view.pages = 100; view.jobs = Array.from({length: 1000}, (_, i) => ({id: String(i), kind: "produce"})); renderJobs()', context);
  assert.equal(nodes.more.hidden, true);
  assert.equal(new URLSearchParams(context.jobListQuery()).get("limit"), "1000");
});

test("only queued attempts after the first display as retrying", () => {
  const c = vm.createContext({ document: { addEventListener() {} } });
  vm.runInContext(read("app.js").toString(), c);
  for (const [state, attempt, expected] of [["queued", 1, "queued"], ["queued", 2, "retrying"], ["running", 2, "running"]]) {
    assert.equal(c.displayState({ state, attempt }), expected);
  }
});

test("review tree folds by root and keeps orphan rows visible", () => {
  const c = vm.createContext({ document: { addEventListener() {} } });
  vm.runInContext(read("app.js").toString(), c);
  const jobs = [{id:"b", kind:"review"}, {id:"f", kind:"fix"}, {id:"a", kind:"review"}]
    .map(j => ({...j, root_id:"p"}));
  jobs.push({id:"p", kind:"produce", review_status:"approved"});
  const ids = rows => Array.from(rows, ([j]) => j.id);
  assert.deepEqual(ids(c.ordered(jobs)), ["p"]);
  assert.deepEqual(ids(c.ordered(jobs.slice(0, 1))), ["b"]);
  vm.runInContext('view.expanded.add("p")', c);
  assert.deepEqual(ids(c.ordered(jobs)), ["p", "a", "f", "b"]);
});

test("agent without limit history is shown as available alongside a paused agent", () => {
  const badges = [];
  const box = {
    replaceChildren() { badges.length = 0; },
    append(badge) { badges.push(badge); },
  };
  const document = { addEventListener() {}, getElementById: () => box };
  const context = vm.createContext({
    document,
    localStorage: { getItem: () => "ja" },
    navigator: { language: "ja" },
  });
  vm.runInContext(read("i18n.js").toString(), context);
  vm.runInContext(read("app.js").toString(), context);
  context.el = (tag, attrs, ...children) => ({ tag, attrs, children });
  context.renderAgents([
    { agent: "claude", consecutive_limits: 0 },
    { agent: "codex", paused_until: new Date(Date.now() + 3600000).toISOString(), reason: "rate limit" },
  ]);
  assert.equal(badges.length, 2);
  assert.equal(badges[0].attrs.class, "agent ok");
  assert.equal(badges[0].children[0], "Claude");
  assert.equal(badges[0].children[1].children[0].trim(), "稼働可");
  assert.equal(badges[1].attrs.class, "agent paused");
  assert.equal(badges[1].attrs.title, "rate limit");
});
