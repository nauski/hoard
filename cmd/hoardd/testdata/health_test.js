"use strict";
// Run by web_logic_test.go: node health_test.js <path to web/js/health.js>.
// Loads health.js in a bare context (no DOM, no network) and checks the
// decisions on fixtures that use the real JSON field names of the server.
const vm = require("vm"), fs = require("fs"), assert = require("assert");
const ctx = vm.createContext({});
vm.runInContext(fs.readFileSync(process.argv[2], "utf8"), ctx);
const H = vm.runInContext("Health", ctx);

const NOW = Date.parse("2026-11-29T10:00:00Z");
const ago = h => new Date(NOW - h * 3600000).toISOString();
const job = (name, target, h, ok = true, extra = {}) => ({ job: name, target, ended_at: ago(h), started_at: ago(h), ok, message: ok ? "" : "boom", ...extra });
const mach = (n, o = {}) => ({ hostname: n, last_snapshot: ago(3), stale: false, offsite: ["a"], schedule: "01:00", own_repo: true, ...o });
const folder = (n, o = {}) => ({ hostname: n, kind: "server", last_snapshot: ago(3), stale: false, offsite: ["a"], schedule: "03:00", ...o });
const good = () => ({
  status: {
    clients: { pc: mach("pc", { last_snapshot: ago(9) }), docs: folder("docs") },
    jobs: { "mirror@a": job("mirror", "a", 8, true, { bytes_added: 5 }), "server-backup:docs@a": job("server-backup:docs", "a", 7, true, { bytes_added: 7 }) },
    offsite: [{ id: "a", label: "Cloud A" }], outcomes: {}, auth_enabled: true, private_repos: true,
  },
  config: { offsite: [{ id: "a", label: "Cloud A" }], recovery_kit_ack: true, schedule: { mirror: "02:00", verify: "05:00", stale_after: "26h0m0s" }, server_folders: [{ name: "docs", schedule: "03:00", storages: ["a"] }] },
  history: [], now: NOW, statusError: "", statusOK: NOW,
});
const cases = [];
const t = (name, mut, want) => cases.push({ name, mut, want });

t("all good", () => {}, { title: "Everything is backed up and offsite", established: true });
t("zero sources", x => { x.status.clients = {}; x.status.jobs = {}; x.config.server_folders = []; }, { title: "Nothing is set up yet", established: false });
t("storage never received a copy", x => { x.status.jobs = {}; }, { title: "Nothing is offsite yet", established: false });
t("newest copy older than the threshold", x => { x.status.jobs["mirror@a"].ended_at = ago(60); x.status.jobs["server-backup:docs@a"].ended_at = ago(50); }, { titleNot: "Everything is backed up and offsite", established: false });
t("two storages, one stale", x => {
  x.config.offsite.push({ id: "b", label: "B" }); x.status.clients.pc.offsite = ["a", "b"];
  x.status.jobs["mirror@b"] = job("mirror", "b", 100);
}, { titleNot: "Everything is backed up and offsite", established: false, probText: "out of date" });
t("two storages, one never received", x => {
  x.config.offsite.push({ id: "b", label: "B" }); x.status.clients.pc.offsite = ["a", "b"];
}, { title: "1 thing needs a look", established: false });
t("machine with no storage assigned", x => { x.status.clients.pc.offsite = []; }, { titleNot: "Everything is backed up and offsite", established: false });
t("folder set that never ran", x => { x.status.clients.docs.last_snapshot = "0001-01-01T00:00:00Z"; delete x.status.jobs["server-backup:docs@a"]; }, { titleNot: "Everything is backed up and offsite", established: false, probText: "has not backed up yet" });
t("failed mirror", x => { x.status.jobs["mirror@a"] = job("mirror", "a", 1, false); }, { title: "1 thing needs a look", established: false, hub: "bad", probHref: "#/activity" });
t("failed check", x => { x.status.jobs["check@a"] = job("check", "a", 1, false, { message: "" }); }, { title: "1 thing needs a look", established: false, hub: "warn", probText: "failed without a message" });
t("failed test restore", x => { x.status.last_verify = { ok: false, err: "x" }; }, { title: "1 thing needs a look", hub: "bad" });
t("overdue machine", x => { x.status.clients.pc.stale = true; }, { title: "1 backup has a problem" });
t("one failed and one overdue count as two backups", x => { x.status.clients.pc.stale = true; x.status.jobs["server-backup:docs@a"] = job("server-backup:docs", "a", 1, false, { message: "disk gone" }); }, { title: "2 backups have a problem", established: false, sources: { pc: 1, docs: 1 } });
t("failed folder-set run is one problem line", x => { x.status.clients.docs.last_snapshot = "0001-01-01T00:00:00Z"; x.status.jobs["server-backup:docs@a"] = job("server-backup:docs", "a", 1, false, { message: "no files found" }); }, { title: "1 backup has a problem", established: false, sources: { docs: 1 }, probText: "no files found", probTextNot: "has not backed up yet" });
t("failed run to two storages is still one line", x => { x.config.offsite.push({ id: "b", label: "B" }); x.status.clients.docs.offsite = ["a", "b"]; x.status.jobs["server-backup:docs@a"] = job("server-backup:docs", "a", 1, false); x.status.jobs["server-backup:docs@b"] = job("server-backup:docs", "b", 1, false); }, { sources: { docs: 1 } });
t("many amber problems only", x => { for (let i = 0; i < 12; i++) x.status.clients["m" + i] = mach("m" + i, { offsite: [] }); }, { title: "12 things need a look", established: false });
t("red problems come first", x => { x.status.auth_enabled = false; x.status.clients.pc.stale = true; }, { title: "1 backup has a problem", firstLevel: "bad" });
t("no source and no password", x => { x.status.clients = {}; x.status.jobs = {}; x.config.server_folders = []; x.status.auth_enabled = false; }, { title: "1 thing needs a look" });
t("status missing", x => { x.status = null; }, { title: "The server is not answering", established: false });
t("status poll failing after a good load", x => { x.statusError = "the server did not answer"; }, { title: "The server is not answering", stale: true, established: false });
t("settings missing", x => { x.config = null; }, { title: "The settings did not load" });
t("no password is a problem", x => { x.status.auth_enabled = false; }, { title: "1 thing needs a look", established: false });

// offsite rule for machines (health.js): a copy counts only when it ended after the newest backup
const withSnaps = (x, times) => { x.snaps = { pc: times.map(ago) }; };
t("machine enrolled after the last copy, one backup: not offsite", x => { x.status.clients.pc.last_snapshot = ago(3); withSnaps(x, [3]); },
  { title: "1 thing needs a look", titleNot: "Everything is backed up and offsite", established: false, probText: "pc is not offsite yet", probTextNot: "has not gone offsite", hubSource: "warn"});
t("older covered backup and a newer one: reassuring, waits for the next copy", x => { x.status.clients.pc.last_snapshot = ago(3); withSnaps(x, [3, 20]); },
  { title: "Everything is backed up and offsite", established: true, waiting: 1, waitingAt: "at 02:00", hubSource: "ok" });
t("newer backup but snapshot list not known: not reassuring", x => { x.status.clients.pc.last_snapshot = ago(3); },
  { titleNot: "Everything is backed up and offsite", established: false });
t("copy failed: red", x => { x.status.clients.pc.last_snapshot = ago(3); withSnaps(x, [3, 20]); x.status.jobs["mirror@a"] = job("mirror", "a", 1, false); },
  { title: "1 thing needs a look", established: false, hub: "bad" });
t("copy older than the limit: red", x => { x.status.clients.pc.last_snapshot = ago(3); withSnaps(x, [3, 70]); x.status.jobs["mirror@a"].ended_at = ago(60); },
  { title: "1 backup has a problem", established: false, probText: "out of date" });
t("no copy ever: as before", x => { delete x.status.jobs["mirror@a"]; x.status.clients.pc.last_snapshot = ago(3); },
  { title: "1 thing needs a look", established: false, probText: "has not gone offsite to Cloud A yet" });

let fails = 0;
cases.forEach(c => {
  try {
    const x = good();
    c.mut(x);
    const r = H.assess(x);
    if (c.want.title !== undefined) assert.strictEqual(r.title, c.want.title);
    if (c.want.titleNot !== undefined) assert.notStrictEqual(r.title, c.want.titleNot);
    if (c.want.established !== undefined) assert.strictEqual(r.established, c.want.established);
    if (c.want.stale !== undefined) assert.strictEqual(r.stale, c.want.stale);
    if (c.want.hub) assert.strictEqual(H.hubState(x.status), c.want.hub);
    if (c.want.probText) assert.ok(r.probs.some(p => (p.strong + " " + p.text).includes(c.want.probText)), "no problem mentions: " + c.want.probText);
    if (c.want.probTextNot) assert.ok(!r.probs.some(p => (p.strong + " " + p.text).includes(c.want.probTextNot)), "a problem mentions: " + c.want.probTextNot);
    if (c.want.sources) Object.entries(c.want.sources).forEach(([k, v]) => assert.strictEqual(r.probs.filter(p => p.src === k).length, v, "lines for " + k));
    if (c.want.firstLevel) assert.strictEqual(r.probs[0].level, c.want.firstLevel);
    if (c.want.waiting !== undefined) assert.strictEqual(r.waiting.n, c.want.waiting);
    if (c.want.waitingAt) assert.strictEqual(r.waiting.at, c.want.waitingAt);
    if (c.want.hubSource) assert.strictEqual(H.copyState(x.status.clients.pc, "a", x.status, x.config, NOW, x.snaps) === "uncovered" ? "warn" : "ok", c.want.hubSource);
    if (c.want.probHref) assert.ok(r.probs.some(p => p.href === c.want.probHref));
    if (r.title !== "Everything is backed up and offsite") assert.strictEqual(r.established, false);
  } catch (e) { fails++; console.error("FAIL " + c.name + ": " + e.message); }
});

// last night: history missing gives null, never 0; partly missing amounts say "at least"
const lnCases = [
  ["history missing", x => H.lastNight(x.status, null, NOW), r => r.historyOk === false && r.failed === null && r.bytes === null && r.copies === null],
  ["history empty is zero failed", x => H.lastNight(x.status, [], NOW), r => r.historyOk && r.failed === 0 && r.copies === 0],
  ["amounts all there", x => H.lastNight(x.status, [job("mirror", "a", 2, true, { bytes_added: 100 })], NOW), r => r.bytes === 100 && !r.bytesAtLeast],
  ["amounts partly missing", x => H.lastNight(x.status, [job("mirror", "a", 2, true, { bytes_added: 100 }), job("server-backup:docs", "a", 3, true)], NOW), r => r.bytes === 100 && r.bytesAtLeast && r.missingAmount === 1],
  ["old jobs are not last night", x => H.lastNight(x.status, [job("mirror", "a", 40, false)], NOW), r => r.failed === 0 && r.copies === 0],
  ["cancelled is not a failure", x => H.lastNight(x.status, [job("mirror", "a", 2, false, { message: "cancelled" })], NOW), r => r.failed === 0],
];
lnCases.forEach(([name, run, ok]) => {
  const r = run(good());
  if (!ok(r)) { fails++; console.error("FAIL last night / " + name + ": " + JSON.stringify(r)); }
});

// the night strip: an evening job comes before an early-morning one
const n = H.night({ clients: { pc: mach("pc", { schedule: "23:30" }), odd: mach("odd", { schedule: "2h" }) } },
  { schedule: { mirror: "02:00", check: "04:00", check_weekday: 9 }, server_folders: [] });
const order = n.events.map(e => e.hhmm).join(",");
if (order !== "23:30,02:00,04:00") { fails++; console.error("FAIL night order: " + order); }
if (n.unplaced.join() !== "odd") { fails++; console.error("FAIL night unplaced: " + n.unplaced); }
if (n.events.some(e => /undefined/.test(e.text))) { fails++; console.error("FAIL night undefined weekday"); }

// showText lives in core.js: load it with a stub document (it only registers a listener)
const cctx = vm.createContext({ document: { addEventListener() {} }, Intl, URLSearchParams, AbortSignal });
vm.runInContext(fs.readFileSync(process.argv[3], "utf8"), cctx);
const showText = vm.runInContext("showText", cctx);
const stCases = [["/home/a/b.txt", "/home/a/b.txt"], ["a\u202Eexe.txt", "a\u27e8U+202E\u27e9exe.txt"], ["a\r\nb", "a\u27e8U+000D\u27e9\u27e8U+000A\u27e9b"],
  ["a\u2028b", "a\u27e8U+2028\u27e9b"], ["a\tb", "a\u27e8U+0009\u27e9b"], [null, ""], [undefined, ""], ["x\u0085\u2067", "x\u27e8U+0085\u27e9\u27e8U+2067\u27e9"]];
stCases.forEach(([i, want], k) => { const got = showText(i); if (got !== want) { fails++; console.error("FAIL showText #" + k + ": " + JSON.stringify(got)); } });

// A backup that finished while the copy was running was not carried by it:
// copy 5 h..3 h ago, backup 4 h ago -> not "ok"; backup 6 h ago -> "ok".
{
  const st = h => ({ jobs: { "mirror@a": job("mirror", "a", 3, true, { started_at: ago(5) }) } });
  const m = h => ({ hostname: "pc", last_snapshot: ago(h) });
  const during = H.copyState(m(4), "a", st(), {}, NOW, { pc: [ago(4)] });
  const before = H.copyState(m(6), "a", st(), {}, NOW, { pc: [ago(6)] });
  if (during === "ok" || before !== "ok") { fails++; console.error("FAIL copy start rule: during=" + during + " before=" + before); }
}

const total = cases.length + lnCases.length + 3 + stCases.length + 1;
if (fails) { console.error(fails + " of " + total + " checks failed"); process.exit(1); }
console.log("ok " + total + " checks");
