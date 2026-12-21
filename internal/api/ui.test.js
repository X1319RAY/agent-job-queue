const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const read = name => fs.readFileSync(__dirname + "/ui/" + name);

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
  vm.runInContext(read("app.js").toString(), context);
  vm.runInContext(`
    view.me = {};
    view.selected = "job1";
    api = async () => ({});
    renderWorkers = renderWorkerFilter = renderAgents = renderPending = setStatus = scheduleTimer = () => {};
    renderDetail = async id => { globalThis.detail = id; };
    handleError = err => { throw err; };
  `, context);
  await context.refresh();
  assert.equal(page.scrollTop, 620);
  assert.equal(jobs.scrollTop, 85);
  assert.equal(context.detail, "job1");
});

test("tier and direct model inputs share agent suggestions and allow custom names", () => {
  const html = read("index.html").toString();
  const model = { value: "custom-model", setAttribute(k, v) { this[k] = v; } };
  const form = { model, agent: {}, target_worker: {} };
  const document = { addEventListener() {}, getElementById: id => id === "job-form" ? form : { replaceChildren() {} } };
  const context = vm.createContext({ document });
  vm.runInContext(read("app.js").toString(), context);
  const inputs = {};
  context.can = () => false;
  context.whoCanRun = () => ({});
  context.el = (tag, attrs) => {
    if (tag === "input") inputs[attrs.name] = attrs;
    return { append() {} };
  };
  context.renderModels({ claude: { deep: "custom-model" } });
  assert.equal(inputs["claude/deep"].value, "custom-model");
  for (const [agent, names] of Object.entries({
    claude: ["haiku", "sonnet", "opus", "fable"],
    codex: ["gpt-6-luna", "gpt-6.1-terra", "gpt-6.2-sol", "gpt-6.3-astra"],
  })) {
    form.agent.value = agent;
    context.updateTargetHint();
    assert.equal(model.value, "custom-model");
    const list = html.match(new RegExp(`<datalist id="${model.list}">([\\s\\S]*?)</datalist>`));
    assert.ok(list, agent);
    assert.deepEqual([...list[1].matchAll(/<option value="([^"]+)"/g)].map(m => m[1]), names);
    for (const tier of ["light", "standard", "deep"]) assert.equal(inputs[agent + "/" + tier].list, model.list);
  }
});
