const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");

function setup(me) {
  const nodes = new Map();
  const context = vm.createContext({
    document: {
      scrollingElement: { scrollTop: 0 },
      addEventListener() {},
      getElementById(id) {
        if (!nodes.has(id)) nodes.set(id, {});
        return nodes.get(id);
      },
    },
    localStorage: { getItem: () => "en" },
    navigator: { language: "en" },
    confirm: () => true,
  });
  for (const file of ["i18n.js", "app.js"]) {
    vm.runInContext(fs.readFileSync(__dirname + "/ui/" + file, "utf8"), context);
  }
  context.me = me;
  vm.runInContext("view.me = me;", context);
  return { context, node: context.document.getElementById };
}

test("kill switch state and actions follow the current role and language", () => {
  for (const [me, canStop, canRelease] of [
    [{ scopes: ["jobs:read"] }, false, false],
    [{ scopes: ["jobs:read"], role: "orchestrator" }, true, false],
    [{ scopes: ["jobs:read", "tokens:write"] }, true, true],
  ]) {
    const { context, node } = setup(me);
    vm.runInContext("view.killSwitch = { engaged: false }; renderKillSwitch();", context);
    assert.equal(node("killswitch-state").textContent, "Queue active");
    assert.equal(node("killswitch-stop").hidden, !canStop);
    assert.equal(node("killswitch-release").hidden, true);
    vm.runInContext('currentLang = "ja"; view.killSwitch = { engaged: true }; renderKillSwitch();', context);
    assert.equal(node("killswitch-state").textContent, "キュー停止中");
    assert.equal(node("killswitch-stop").hidden, true);
    assert.equal(node("killswitch-release").hidden, !canRelease);
    vm.runInContext("view.killSwitch = null; renderKillSwitch();", context);
    assert.equal(node("killswitch-state").textContent, "状態を取得できません");
    assert.equal(node("killswitch-release").hidden, true);
  }
});

test("kill switch actions confirm, submit once, and render the server response", async () => {
  const { context, node } = setup({ scopes: ["tokens:write"] });
  context.refresh = async () => {};
  const requests = [];
  let reply;
  context.api = (path, method, body) => {
    requests.push([path, method, body.engaged]);
    return new Promise(resolve => { reply = resolve; });
  };
  vm.runInContext("view.killSwitch = { engaged: false }; renderKillSwitch();", context);
  context.confirm = () => false;
  await context.changeKillSwitch(true);
  assert.deepEqual(requests, []);

  context.confirm = () => true;
  const stop = context.changeKillSwitch(true);
  await context.changeKillSwitch(true);
  assert.equal(node("killswitch-stop").disabled, true);
  assert.deepEqual(requests, [["/killswitch", "POST", true]]);
  reply({ engaged: true });
  await stop;
  assert.equal(node("killswitch-release").hidden, false);
  assert.equal(node("killswitch-release").disabled, false);

  const release = context.changeKillSwitch(false);
  reply({ engaged: false });
  await release;
  assert.deepEqual(requests[1], ["/killswitch", "POST", false]);
  assert.equal(node("killswitch-stop").hidden, false);

  vm.runInContext('view.me = { scopes: [], role: "orchestrator" }; view.killSwitch = { engaged: true };', context);
  await context.changeKillSwitch(false);
  assert.equal(requests.length, 2);
});

test("refresh reads the kill switch and handles an unavailable status", async () => {
  const { context, node } = setup({ scopes: ["tokens:write"] });
  const requests = [];
  let unavailable = false;
  context.URLSearchParams = URLSearchParams;
  context.api = async (path, method) => {
    if (path !== "/killswitch") return {};
    requests.push(method);
    if (unavailable) throw new Error("status unavailable");
    return { engaged: true };
  };
  vm.runInContext(`
    renderWorkers = renderWorkerFilter = renderAgents = renderPending = renderJobs = setStatus = scheduleTimer = () => {};
    handleError = err => { throw err; };
  `, context);

  await context.refresh();
  assert.equal(node("killswitch-state").textContent, "Queue stopped");
  assert.equal(node("killswitch-release").hidden, false);
  assert.equal(node("killswitch-release").disabled, false);

  unavailable = true;
  await context.refresh();
  assert.equal(node("killswitch-state").textContent, "Status unavailable");
  assert.equal(node("killswitch-release").hidden, true);
  assert.deepEqual(requests, ["GET", "GET"]);
});
