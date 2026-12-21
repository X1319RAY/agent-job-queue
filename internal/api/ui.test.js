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
