const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const { spawnSync } = require("node:child_process");

// Optional real-browser regression test, using the installed Chrome binary.
// AJQ_CHROME=/path/to/chrome node --test internal/api/ui-job-badges-browser.test.js
const chrome = process.env.AJQ_CHROME;
const fixture = String.raw`document.addEventListener("DOMContentLoaded", () => {
  const result = document.createElement("output");
  result.id = "test-result";
  document.body.append(result);
  try {
    const verify = (condition, message) => { if (!condition) throw Error(message); };
    const mobile = matchMedia("(max-width: 600px)").matches;
    verify(mobile === (document.documentElement.dataset.testMobile === "true"), "requested viewport breakpoint");
    const verifyLayout = container => {
      const flow = container.querySelector(".flow");
      if (!mobile) {
        verify(getComputedStyle(flow.parentElement).display === "contents", "desktop flow remains inline");
        return;
      }
      const bounds = flow.getBoundingClientRect();
      for (const badge of container.querySelectorAll(".tag, .pill")) {
        const rect = badge.getBoundingClientRect();
        verify(rect.top >= bounds.bottom, "badge below flow: " + badge.textContent);
        verify(rect.right <= container.getBoundingClientRect().right, "badge fits: " + badge.textContent);
        verify(getComputedStyle(badge).whiteSpace === "nowrap", "badge stays intact");
      }
    };
    $("app").hidden = false;
    for (const lang of ["ja", "en"]) {
      setLang(lang);
      for (const permission of ["read_only", "workspace_write"]) {
        for (const review_status of ["", "approved", "changes_requested"]) {
          const job = {id:"job1", title:"Test", state:"succeeded", kind:"produce", agent:"codex",
            created_by:"AI", target_worker:"pc", permission, review_status, mode:"execute", workdir:"/tmp/project"};
          const frame = document.createElement("div");
          frame.style.width = mobile ? "260px" : "900px";
          frame.append(jobRow(job));
          document.body.append(frame);
          verifyLayout(frame.querySelector(".meta"));
          view.selected = job.id;
          drawDetail(job.id, job, {events: []});
          verifyLayout($("detail").querySelector(".detail-sub"));
          frame.remove();
        }
      }
    }
    const root = { id: "p", title: "Workflow", kind: "produce", state: "succeeded", review_status: "approved",
      agent: "codex", permission: "read_only", workdir: "/tmp/project" };
    view.jobs = [
      { ...root, review_status: "", id: "r2", root_id: "p", kind: "review", review_round: 2 },
      { ...root, review_status: "", id: "f", root_id: "p", kind: "fix", review_round: 1 },
      { ...root, review_status: "", id: "r1", root_id: "p", kind: "review", review_round: 1 },
      root,
    ];
    renderJobs();
    const list = $("jobs");
    const toggle = () => list.querySelector(".review-toggle");
    verify(list.children.length === 1 && toggle().textContent.includes("Reviews 2"), "folded summary");
    toggle().click();
    renderJobs();
    verify(list.querySelector(".parent") && list.querySelectorAll(".child").length === 3, "expanded tree");
    verify(list.querySelector(".child .rv-changes_requested") && list.querySelector(".last .rv-approved"), "review outcomes");
    for (const row of list.children) verify(row.scrollWidth <= row.clientWidth, "tree fits");
    toggle().click();
    verify(list.children.length === 1 && toggle().getAttribute("aria-expanded") === "false", "fold again");
    result.textContent = "PASS";
  } catch (err) { result.textContent = "FAIL " + err.message; }
});`;

for (const size of ["390,844", "1280,900"]) test("job badge layout in Chrome at " + size, { skip: !chrome }, () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "ajq-job-badges-"));
  try {
    for (const name of ["app.js", "i18n.js", "style.css"]) {
      fs.copyFileSync(path.join(__dirname, "ui", name), path.join(dir, name));
    }
    const html = fs.readFileSync(path.join(__dirname, "ui", "index.html"), "utf8");
    fs.writeFileSync(path.join(dir, "index.html"), html.replace("<html ", `<html data-test-mobile="${size === "390,844"}" `).replace("</body>", "<script>" + fixture + "</script></body>"));
    const args = ["--headless", "--disable-gpu", "--no-first-run", "--user-data-dir=" + path.join(dir, "profile"),
      "--window-size=" + size, "--virtual-time-budget=5000", "--dump-dom", "file://" + path.join(dir, "index.html")];
    if (process.env.AJQ_CHROME_NO_SANDBOX === "1") args.unshift("--no-sandbox");
    const run = spawnSync(chrome, args, { encoding: "utf8", timeout: 60000 });
    assert.equal(run.status, 0, run.error?.message || run.stderr);
    assert.equal(run.stdout.match(/<output id="test-result">([\s\S]*?)<\/output>/)?.[1], "PASS");
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});
