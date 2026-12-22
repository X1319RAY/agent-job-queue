const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");

test("one-minute refresh redraws detail while leaving each reader snapshot intact", async () => {
  const content = { scrollTop: 0, replaceChildren(...nodes) { this.nodes = nodes; this.scrollTop = 0; } };
  const dialog = { open: false, showModal() { this.open = true; }, close() { this.open = false; } };
  const nodes = {
    "reader-dialog": dialog, "reader-content": content, "reader-title": {},
    "reader-close": { focus() {} }, "reader-status": {}, "reader-copy": {},
    jobs: { scrollTop: 0 }, auto: { checked: true }, app: { hidden: false },
  };
  const document = { scrollingElement: { scrollTop: 0 }, addEventListener() {}, getElementById: id => nodes[id] || {} };
  const history = { state: { ajqDetail: true }, pushState(state) { this.state = state; } };
  const trigger = { focus() { this.focused = true; } };
  nodes.detail = { querySelector: () => trigger };
  let scheduled;
  const context = vm.createContext({ document, history, URLSearchParams,
    localStorage: { getItem: () => "en" }, navigator: { language: "en" },
    setTimeout(fn, delay) { scheduled = { fn, delay }; }, clearTimeout() {} });
  for (const name of ["i18n.js", "app.js"]) vm.runInContext(fs.readFileSync(__dirname + "/ui/" + name, "utf8"), context);
  vm.runInContext(`
    view.me = {};
    view.selected = "job1";
    api = async path => path === "/jobs/job1" ? { prompt: "new prompt", result_json: {text: "new answer"}, state: "succeeded" } : {};
    renderWorkers = renderWorkerFilter = renderAgents = renderPending = renderJobs = setStatus = () => {};
    drawDetail = (id, job) => { globalThis.draws = (globalThis.draws || 0) + 1; globalThis.latest = job; };
    el = (tag, attrs, ...children) => ({tag, attrs, children});
    handleError = err => { throw err; };
  `, context);
  for (const kind of ["answer", "prompt", "result_json"]) {
    context.openReader(kind, "snapshot **bold** <script>alert(1)</script>");
    const original = content.nodes;
    content.scrollTop = 240;
    context.scheduleTimer();
    assert.equal(scheduled.delay, 60000);
    const draws = context.draws || 0;
    await scheduled.fn();
    assert.equal(context.draws, draws + 1);
    assert.equal(dialog.open, true);
    assert.equal(content.nodes, original);
    assert.equal(context.latest.state, "succeeded");
    assert.equal(vm.runInContext("reader.text", context), "snapshot **bold** <script>alert(1)</script>");
    assert.ok(!JSON.stringify(original).includes('\"tag\":\"script\"'));
    assert.equal(content.scrollTop, 240);
    assert.equal(original[0].tag, kind === "answer" ? "p" : "pre");
    context.finishReader();
    assert.equal(dialog.open, false);
    assert.equal(trigger.focused, true);
    history.state = { ajqDetail: true };
  }
});
