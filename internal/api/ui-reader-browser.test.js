const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const { spawnSync } = require("node:child_process");

// Optional real-browser regression test, using the installed Chrome binary.
// AJQ_CHROME=/path/to/chrome node --test internal/api/ui-reader-browser.test.js
const chrome = process.env.AJQ_CHROME;
const fixture = String.raw`document.addEventListener("DOMContentLoaded", async () => {
  await new Promise(resolve=>setTimeout(resolve,0));
  const result = document.createElement("output"); result.id = "test-result"; document.body.append(result);
  const verify = (condition, message) => { if (!condition) throw Error(message); };
  try {
    const lines = Array.from({length: 300}, (_,i) => "Line " + i + " long content").join("\n\n");
    const job = {id:"job1",title:"Test",prompt:lines,state:"running",kind:"produce",agent:"codex",permission:"read_only",mode:"execute",workdir:"/tmp",result_json:{text:lines+"\n\n<script>unexpected</scr"+"ipt>"}};
    api = async path => path === "/whoami" ? {name:"Test",scopes:["jobs:read"]} : path.includes("/events") ? {events:[]} : path.startsWith("/jobs/job1") ? structuredClone(job) : path.startsWith("/jobs?") ? {jobs:[structuredClone(job)]} : {};
    view.me = {name:"Test",scopes:["jobs:read"]};
    $("app").hidden = false; $("login").hidden = true;
    $("tokens-btn").hidden = false;
    $("logout").hidden = false;
    verify(matchMedia("(prefers-color-scheme: dark)").matches === (document.documentElement.dataset.testTheme === "dark"), "requested color scheme");
    const verifySurfaceButton = button => {
      const style = getComputedStyle(button);
      const theme = getComputedStyle(document.documentElement);
      const sample = document.createElement("span");
      sample.style.backgroundColor = theme.getPropertyValue("--ajq-action-bg").trim();
      document.body.append(sample);
      const expected = getComputedStyle(sample).backgroundColor;
      sample.remove();
      verify(expected !== "rgba(0, 0, 0, 0)" && style.backgroundColor === expected, "action surface " + button.textContent);
      verify(style.borderColor === "rgba(0, 0, 0, 0)", "transparent border " + button.textContent);
    };
    for (const lang of ["ja", "en"]) {
      setLang(lang);
      const buttons = [$("tokens-btn"), $("logout")];
      for (const button of buttons) {
        const bounds = button.getBoundingClientRect();
        verify(button.tagName === "BUTTON" && bounds.width >= 44 && bounds.height >= 44, "header tap target " + button.id);
        verifySurfaceButton(button);
        verify(bounds.left >= 0 && bounds.right <= document.documentElement.clientWidth, "header button fits " + button.id);
        button.focus();
        verify(document.activeElement === button && getComputedStyle(button).outlineColor === getComputedStyle(button.closest(".appbar")).color && getComputedStyle(button).outlineWidth === "2px", "header focus " + button.id);
      }
      const logout = $("logout").getBoundingClientRect();
      for (const control of [$("tokens-btn"), $("app-lang")]) {
        const other = control.getBoundingClientRect();
        verify(Math.max(logout.left - other.right, other.left - logout.right, logout.top - other.bottom, other.top - logout.bottom) >= 10, "logout spacing " + control.id);
      }
    }
    select("job1");
    await refresh();
    for (const [lang, label] of [["ja", "結果のJSONを見る"], ["en", "View result JSON"]]) {
      setLang(lang);
      drawDetail("job1", view.detail.j, view.detail.ev);
      verify(document.querySelector('[data-reader="result_json"]').textContent === label, "localized JSON button " + lang);
    }
    for (const control of document.querySelectorAll(".detail .icon-btn")) {
      verifySurfaceButton(control);
      verify(control.offsetHeight >= 44 && control.offsetWidth >= 44, "detail tap target " + control.textContent);
    }
    let copied;
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText: async text => { copied = text; } } });
    for (const kind of ["answer", "prompt", "result_json"]) {
      verify(!document.querySelector("details[data-key=result]"), "no JSON disclosure");
      const trigger = document.querySelector('[data-reader="'+kind+'"]');
      if (kind === "result_json") {
        verify(trigger.textContent === t("reader.result_json"), "direct JSON label");
        verify(document.querySelectorAll('[data-reader="result_json"]').length === 1, "single JSON action");
      }
      verify(trigger.tagName === "BUTTON" && trigger.getClientRects().length && trigger.offsetHeight >= 44, "visible tap target " + kind);
      verifySurfaceButton(trigger);
      trigger.focus();
      verify(document.activeElement === trigger, "keyboard focus " + kind);
      trigger.click();
      verify($("reader-dialog").open && document.activeElement === $("reader-close"), "direct modal and focus " + kind);
      const body = $("reader-content"), node = body.firstChild, selection = getSelection();
      const text = node.firstChild;
      selection.removeAllRanges();
      const range = document.createRange(); range.setStart(text,0); range.setEnd(text,Math.min(4,text.length)); selection.addRange(range);
      const selected = selection.toString();
      verify(selected.length > 0, "selection setup " + kind);
      const openingText = reader.text;
      if (kind === "result_json") verify(openingText === JSON.stringify(job.result_json, null, 2), "full JSON");
      for (const id of ["reader-copy", "reader-close"]) {
        verify($(id).offsetHeight >= 44 && $(id).offsetWidth >= 44, "dialog tap target " + id);
      }
      verifySurfaceButton($("reader-copy"));
      body.scrollTop = 400; const top=body.scrollTop;
      verify(top>0, "scroll setup "+kind);
      job.state = job.state === "running" ? "succeeded" : "running";
      job.prompt += "\nupdated";
      job.result_json = {text: job.result_json.text + "\nupdated"};
      await new Promise(resolve=>setTimeout(resolve,60100));
      verify($("reader-dialog").open && body.firstChild===node && body.scrollTop===top && selection.toString()===selected, "snapshot "+kind+" open="+$("reader-dialog").open+" node="+(body.firstChild===node)+" scroll="+body.scrollTop+" expected="+top+" selection="+selection.toString()+" expected="+selected);
      verify(reader.text === openingText, "snapshot text " + kind);
      $("reader-copy").click();
      await new Promise(resolve=>setTimeout(resolve,0));
      verify(copied === openingText, "copy snapshot " + kind);
      verify($("reader-status").textContent === t("copy.success"), "copy feedback " + kind);
      verify(!body.querySelector("script"), "unsafe HTML");
      verify(view.detail.j.state === job.state, "detail status");
      if (kind === "answer") $("reader-close").click();
      else if (kind === "prompt") history.back();
      else $("reader-dialog").dispatchEvent(new Event("cancel", {cancelable:true}));
      await new Promise(resolve=>window.addEventListener("popstate",resolve,{once:true}));
      verify(!$("reader-dialog").open && view.selected==="job1", "close history "+kind);
      verify(document.activeElement.dataset.reader === kind, "focus restoration " + kind);
    }
    result.textContent="PASS";
  } catch(err){ result.textContent="FAIL "+err.stack; }
});
`;

for (const theme of ["light", "dark"]) for (const size of ["390,844", "1280,900"]) {
  test("reader stays stable in Chrome at " + size + " (" + theme + ")", { skip: !chrome }, () => {
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), "ajq-reader-test-"));
    try {
      for (const name of ["app.js", "i18n.js", "style.css"]) {
        fs.copyFileSync(path.join(__dirname, "ui", name), path.join(dir, name));
      }
      const html = fs.readFileSync(path.join(__dirname, "ui", "index.html"), "utf8");
      fs.writeFileSync(path.join(dir, "index.html"), html.replace("<html ", `<html data-test-theme="${theme}" `).replace("</body>", "<script>" + fixture + "</script></body>"));
      const args = ["--headless", "--disable-gpu", "--no-first-run", "--user-data-dir=" + path.join(dir, "profile"),
        "--window-size=" + size, "--virtual-time-budget=190000", "--dump-dom", "file://" + path.join(dir, "index.html")];
      if (theme === "dark") args.unshift("--force-dark-mode");
      if (process.env.AJQ_CHROME_NO_SANDBOX === "1") args.unshift("--no-sandbox");
      const run = spawnSync(chrome, args, { encoding: "utf8", timeout: 60000, maxBuffer: 8 * 1024 * 1024 });
      assert.equal(run.status, 0, run.error?.message || run.stderr);
      const result = run.stdout.match(/<output id="test-result">([\s\S]*?)<\/output>/);
      assert.equal(result?.[1], "PASS");
    } finally {
      fs.rmSync(dir, { recursive: true, force: true });
    }
  });
}
