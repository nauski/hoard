"use strict";
// core.js: what every page uses. Plain script, no modules, no dependencies.
// Every string from a machine, the filesystem or the server reaches the page
// through html`` (which escapes every interpolation) or textContent; setHTML
// is the only place that writes markup into the page (the web test counts it;
// do not name that DOM property anywhere else in this file, comments included).

// ---------- DOM and escaping ----------
const $ = (sel, root) => (root || document).querySelector(sel);
const $$ = (sel, root) => Array.from((root || document).querySelectorAll(sel));

// esc is safe only for text content and QUOTED attribute values ("..." or '...').
// Never use it for an unquoted attribute, a URL scheme check, script or style text.
function esc(s) {
  return String(s).replace(/[&<>"']/g, c => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
}
// showText(s) -> string: for displaying an untrusted name or path. Replaces every C0/C1
// control character (including \r, \n, \t), U+2028, U+2029 and every bidirectional
// control (U+061C, U+200E, U+200F, U+202A-U+202E, U+2066-U+2069) with a visible marker
// such as "⟨U+202E⟩". Returns "" for null/undefined. The result still goes through
// html`` / textContent like any other string.
function showText(s) {
  if (s === null || s === undefined) return "";
  return String(s).replace(/[\u0000-\u001f\u007f-\u009f\u2028\u2029\u061c\u200e\u200f\u202a-\u202e\u2066-\u2069]/g,
    c => "⟨U+" + c.charCodeAt(0).toString(16).toUpperCase().padStart(4, "0") + "⟩");
}
// plainMsg(m): a job message in plain words. restic's "repository is locked" failure, also in
// results stored before hoard removed stale locks by itself, becomes one sentence.
function plainMsg(m) {
  return /remove stale locks|repository is (already )?locked|exit status 11\b/.test(m || "")
    ? "Another job was still using this storage, so this one did not run. hoard tries again at the next scheduled time." : m;
}
class Raw { constructor(s) { this.s = s; } toString() { return this.s; } }
// raw marks constant markup written in the code. Never pass data to it.
const raw = s => new Raw(String(s));
function part(v) {
  if (v instanceof Raw) return v.s;
  if (Array.isArray(v)) return v.map(part).join("");
  if (v === null || v === undefined || v === false) return "";
  return esc(v);
}
function html(strings, ...vals) {
  let out = strings[0];
  for (let i = 0; i < vals.length; i++) out += part(vals[i]) + strings[i + 1];
  return new Raw(out);
}
function setHTML(el, r) {
  if (!(r instanceof Raw)) throw new Error("setHTML takes the result of html``");
  el.innerHTML = r.s;
  el._sig = r.s;
}
function setHTMLIfChanged(el, r) {
  if (el._sig === r.s) return;
  setHTML(el, r);
}

// ---------- server ----------
// extra (optional): fetch options to merge, plus timeout in ms (default 15000, 0 = none).
async function request(method, path, body, extra) {
  const { timeout, ...more } = extra || {};
  const opts = { ...more, method, headers: { ...more.headers } };
  const limit = timeout === undefined ? 15000 : timeout;
  if (limit > 0 && typeof AbortSignal.timeout === "function") {
    const t = AbortSignal.timeout(limit);
    opts.signal = !more.signal ? t : typeof AbortSignal.any === "function" ? AbortSignal.any([more.signal, t]) : more.signal;
  }
  if (body !== undefined) {
    opts.headers["Content-Type"] = "application/json";
    opts.body = JSON.stringify(body);
  }
  let r;
  try { r = await fetch(path, opts); } catch (e) {
    const err = new Error(e && e.name === "TimeoutError" ? "the server did not answer in time" : "the server did not answer");
    err.network = true; // no answer at all, as opposed to an HTTP error answer
    throw err;
  }
  const text = await r.text();
  let data = null;
  if (text) { try { data = JSON.parse(text); } catch (e) { data = text; } }
  if (!r.ok) {
    const err = new Error(data && typeof data.error === "string" && data.error ? data.error : "the server answered " + r.status);
    err.status = r.status;
    err.data = data;
    throw err;
  }
  return data;
}
// extra (optional) is passed to request: use { timeout: 0 } for calls that talk to a
// repository and may take long (test, initialise, unlock, list, find, compare, preview).
const getJSON = (path, extra) => request("GET", path, undefined, extra);
const postJSON = (path, body, extra) => request("POST", path, body === undefined ? {} : body, extra);
function qs(path, params) {
  const u = new URLSearchParams();
  Object.entries(params || {}).forEach(([k, v]) => { if (v !== undefined && v !== null && v !== "") u.set(k, v); });
  const s = u.toString();
  return s ? path + "?" + s : path;
}
function link(...segments) { return "#/" + segments.map(s => encodeURIComponent(s)).join("/"); }
function withQuery(href, params) { return qs(href, params); }

// ---------- events and shared state ----------
const bus = {};
function on(name, fn) {
  (bus[name] = bus[name] || []).push(fn);
  return () => { bus[name] = (bus[name] || []).filter(f => f !== fn); };
}
function emit(name) {
  (bus[name] || []).slice().forEach(f => { try { f(); } catch (e) { console.error(e); } });
}
// statusOK: time of the last good poll; statusAlive: the last failure was an HTTP error answer, so the server is up
const S = { status: null, running: [], statusError: "", statusAlive: false, statusOK: 0, stats: null, statsWaiting: true };
// stats: the sizes the server measured in the background (cheap to read); statsWaiting: true until the
// first /api/stats attempt has answered or failed.
// once(fn) wraps an async fn so a second call while the first has not settled does nothing.
function once(fn) {
  let busy = false;
  return async (...a) => {
    if (busy) return;
    busy = true;
    try { await fn(...a); } catch (e) { console.error(e); } finally { busy = false; }
  };
}
const refreshStatus = once(async () => {
  try { S.status = await getJSON("/api/status"); S.statusError = ""; S.statusAlive = false; S.statusOK = Date.now(); } catch (e) { S.statusError = e.message || "the server did not answer"; S.statusAlive = !e.network && e.status !== undefined; }
  try { S.running = (await getJSON("/api/running")) || []; } catch (e) { /* keep the last list */ }
  if (S.status && S.status.version) {
    $("#ver").textContent = "v" + S.status.version;
    document.title = "hoard v" + S.status.version;
  }
  emit("status");
});
let statsSeen = "";
const refreshStats = once(async () => {
  try { S.stats = await getJSON("/api/stats"); } catch (e) { /* sizes are optional */ }
  const seen = JSON.stringify(S.stats);
  if (S.statsWaiting || seen !== statsSeen) { S.statsWaiting = false; statsSeen = seen; emit("stats"); }
});
function getConfig() { return getJSON("/api/config"); }
function whenStatus() {
  if (S.status) return Promise.resolve(S.status);
  return new Promise(resolve => {
    const off = on("status", () => { if (S.status) { off(); resolve(S.status); } });
  });
}

// ---------- formatting ----------
const NUM = new Intl.NumberFormat("en-US");
const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
const DAYS = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];
function fmtNum(n) { return NUM.format(n || 0); }
function fmtBytes(b) {
  b = Number(b) || 0;
  if (b < 1000) return b + " B";
  const u = ["KB", "MB", "GB", "TB", "PB"];
  let i = -1;
  do { b /= 1000; i++; } while (b >= 1000 && i < u.length - 1);
  return (b < 100 ? String(Math.round(b * 10) / 10) : String(Math.round(b))) + " " + u[i];
}
function fmtRate(bps) { return fmtBytes(bps) + "/s"; }
function isZero(t) { return !t || String(t).startsWith("0001"); }
function ms(t) { return new Date(t).getTime(); }
function pad2(n) { return String(n).padStart(2, "0"); }
function fmtHM(t) { const d = new Date(t); return pad2(d.getHours()) + ":" + pad2(d.getMinutes()); }
function fmtDate(t) { const d = new Date(t); return d.getDate() + " " + MONTHS[d.getMonth()]; }
function dayDiff(t) {
  const d = new Date(t), now = new Date();
  const day0 = x => new Date(x.getFullYear(), x.getMonth(), x.getDate()).getTime();
  return Math.round((day0(now) - day0(d)) / 86400000);
}
function fmtWhen(t) {
  if (isZero(t)) return "never";
  const d = new Date(t), diff = dayDiff(t);
  if (diff === 0) return "Today " + fmtHM(d);
  if (diff === 1) return "Yesterday " + fmtHM(d);
  return fmtDate(d) + (d.getFullYear() !== new Date().getFullYear() ? " " + d.getFullYear() : "") + " " + fmtHM(d);
}
function fmtDay(t) {
  if (isZero(t)) return "never";
  const diff = dayDiff(t);
  if (diff === 0) return "today";
  if (diff === 1) return "yesterday";
  return diff < 7 ? DAYS[new Date(t).getDay()] : fmtDate(t);
}
function fmtAgo(t, short) {
  if (isZero(t)) return "never";
  const s = Math.max(0, (Date.now() - ms(t)) / 1000);
  const unit = (n, one, many, abbr) => n + " " + (short ? abbr : (n === 1 ? one : many));
  if (s < 60) return "just now";
  if (s < 3600) return unit(Math.round(s / 60), "minute", "minutes", "min") + " ago";
  if (s < 172800) return unit(Math.round(s / 3600), "hour", "hours", "h") + " ago";
  return unit(Math.round(s / 86400), "day", "days", "d") + " ago";
}
function fmtDur(sec) {
  sec = Math.max(0, Math.round(sec || 0));
  if (sec < 60) return sec + " s";
  const m = Math.round(sec / 60);
  if (m < 60) return m + " min";
  const h = Math.floor(m / 60);
  return h + " h" + (m % 60 ? " " + (m % 60) + " min" : "");
}
function plural(n, one, many) { return fmtNum(n) + " " + (n === 1 ? one : many); }
function listWords(a) {
  a = (a || []).filter(Boolean);
  if (a.length <= 1) return a.join("");
  return a.slice(0, -1).join(", ") + " and " + a[a.length - 1];
}
// parseDur reads a Go duration ("26h0m0s", "36h", "90m") as seconds.
function parseDur(s) {
  let total = 0;
  String(s || "").replace(/(\d+(?:\.\d+)?)(h|ms|m|s)/g, (_, n, u) => { total += Number(n) * ({ h: 3600, m: 60, s: 1, ms: 0.001 }[u]); return ""; });
  return total;
}
function shortDur(s) {
  s = String(s || "");
  for (let i = 0; i < 2; i++) s = s.replace(/([^\d])0s$/, "$1").replace(/([^\d])0m$/, "$1");
  return s === "0s" ? "" : s;
}
function fmtGoDur(s) {
  const sec = parseDur(s);
  if (!sec) return "";
  const h = sec / 3600;
  if (h >= 48 && h % 24 === 0) return (h / 24) + " days";
  if (h >= 1) return plural(Math.round(h), "hour", "hours");
  return plural(Math.round(sec / 60), "minute", "minutes");
}
function isHHMM(s) { return /^([01]\d|2[0-3]):[0-5]\d$/.test(s || ""); }
function lines(text) { return String(text || "").split("\n").map(x => x.trim()).filter(Boolean); }

function keepParts(r) {
  r = r || {};
  const p = [];
  if (r.keep_last) p.push(["last", r.keep_last]);
  if (r.keep_hourly) p.push(["hourly", r.keep_hourly]);
  if (r.keep_daily) p.push(["daily", r.keep_daily]);
  if (r.keep_weekly) p.push(["weekly", r.keep_weekly]);
  if (r.keep_monthly) p.push(["monthly", r.keep_monthly]);
  if (r.keep_yearly) p.push(["yearly", r.keep_yearly]);
  return p;
}
function keepShort(r) {
  const p = keepParts(r).map(([k, n]) => k === "last" ? "last " + n : n + " " + k);
  if (r && r.keep_within) p.push("all within " + r.keep_within);
  return p.length ? p.join(" · ") : "keeps every backup";
}
function keepSentence(r) {
  const p = keepParts(r).map(([k, n]) => k === "last" ? "the last " + n : n + " " + k);
  const within = r && r.keep_within ? "every backup made up to " + r.keep_within + " before the newest one" : "";
  if (!p.length) return within ? "Keeps " + within + "." : "Keeps every backup.";
  return "Keeps " + listWords(p) + " backups" + (within ? ", and " + within : "") + ".";
}

// ---------- plain words for jobs ----------
function jobWords(base, where, form) {
  const to = where ? " to " + where : "", on = where ? " on " + where : "";
  if (base && base.startsWith("server-backup:")) {
    const n = base.slice(14);
    return { now: "Backing up " + n + to, done: n + " went offsite" + to, failed: n + " could not go offsite" + to, due: n + " goes offsite" }[form];
  }
  const W = {
    mirror: { now: "Machines going offsite" + to, done: "Machines went offsite" + to, failed: "Machines could not go offsite" + to, due: "Machines go offsite" },
    prune: { now: "Removing old backups" + on, done: "Old backups removed" + on, failed: "Removing old backups" + on + " failed", due: "Removing old backups" },
    "prune-hot": { now: "Removing old backups on this server", done: "Old backups removed on this server", failed: "Removing old backups on this server failed", due: "Removing old backups on this server" },
    check: { now: "Checking " + (where || "the offsite storages"), done: (where || "Offsite storage") + " checked", failed: "Checking " + (where || "offsite storage") + " failed", due: "Integrity check" },
    verify: { now: "Test restore from " + (where || "every storage"), done: "Test restore from " + (where || "every storage") + " passed", failed: "Test restore from " + (where || "a storage") + " failed", due: "Test restore" },
    restore: { now: "Restoring files", done: "Files restored", failed: "Restoring files failed", due: "Restoring files" },
    purge: { now: "Deleting files from backups", done: "Files deleted from backups", failed: "Deleting files from backups failed", due: "Deleting files" },
    "delete-version": { now: "Deleting a backup", done: "Backup deleted", failed: "Deleting a backup failed", due: "Deleting a backup" },
  };
  const w = W[base];
  return w ? (w[form] || w.now) : String(base || "A job");
}
function storageLabel(id) {
  if (id === "hot") return "this server's copy"; // the test restore's result for the copy here
  const o = ((S.status && S.status.offsite) || []).find(x => x.id === id);
  return o ? o.label : id;
}
function resultWords(r) {
  const where = r.target ? storageLabel(r.target) : "";
  if (r.message === "cancelled") return jobWords(r.job, where, "now") + " (stopped)";
  return jobWords(r.job, where, r.ok ? "done" : "failed");
}

// ---------- sources and their state ----------
function sources(st) {
  const rows = Object.values((st && st.clients) || {}).sort((a, b) => a.hostname < b.hostname ? -1 : 1);
  return { machines: rows.filter(c => c.kind !== "server"), folders: rows.filter(c => c.kind === "server") };
}
function failedStorages(c, st) {
  return (c.offsite || []).filter(id => {
    const j = ((st && st.jobs) || {})["server-backup:" + c.hostname + "@" + id];
    return j && !j.ok && j.message !== "cancelled";
  });
}
function sourceState(c, st, snaps) {
  if (c.stale) return { state: "bad", why: "overdue" };
  if (c.kind === "server") {
    if (failedStorages(c, st).length) return { state: "bad", why: "last backup failed" };
  } else {
    const o = ((st && st.outcomes) || {})[c.hostname];
    if (o && !o.ok) return { state: "bad", why: "last backup failed" };
  }
  if (c.anomaly) return { state: "warn", why: "files disappeared" };
  if (isZero(c.last_snapshot)) return { state: "warn", why: "no backup yet" };
  if ((c.missing_paths || []).length) return { state: "warn", why: "a required folder is missing" };
  if (c.management_off) return { state: "warn", why: "ignores the settings saved here" };
  if (!(c.offsite || []).length) return { state: "warn", why: c.kind === "server" ? "off: no storage ticked" : "not offsite" };
  if (c.kind !== "server" && st && st.private_repos && !c.own_repo) return { state: "warn", why: "needs enrolling again" };
  // a machine is not offsite until a copy made after its newest backup exists (rule in health.js)
  if (c.kind !== "server" && typeof Health !== "undefined" && (c.offsite || []).some(id => Health.copyState(c, id, st, null, Date.now(), snaps) === "uncovered")) return { state: "warn", why: "not offsite yet" };
  return { state: "ok", why: "" };
}
function storageState(id, st) {
  const jobs = (st && st.jobs) || {};
  for (const j of ["mirror", "check", "prune"]) {
    const r = jobs[j + "@" + id];
    if (r && !r.ok && r.message !== "cancelled") return { state: "bad", why: plainMsg(r.message) };
  }
  return { state: "ok", why: "" };
}

// ---------- what runs now ----------
function runningNow() {
  const out = [], st = S.status;
  if (!st) return out;
  const sj = st.server_job;
  if (st.running && st.running !== "restore") {
    const base = sj && sj.name ? sj.name : st.running;
    const where = sj && sj.target && base !== "prune-hot" ? sj.target : "";
    const pct = sj && typeof sj.percent === "number" && sj.percent >= 0 ? sj.percent : null;
    let left = null;
    if (pct !== null && pct > 0 && pct < 100 && sj.started_at) {
      const el = (ms(st.now) - ms(sj.started_at)) / 1000;
      left = el * (100 - pct) / pct;
    }
    out.push({ kind: "server", key: "server", words: jobWords(base, where, "now"), percent: pct, secondsLeft: left, job: st.running, view: sj || null });
  }
  (S.running || []).forEach(c => {
    const L = c.live || {};
    if (!L.running) return;
    const p = L.progress || {};
    const pct = typeof p.percent_done === "number" ? p.percent_done * 100 : null;
    const words = (c.host === "server-restore" ? "Restoring files to this server" : (L.kind === "restore" ? "Restoring files on " + c.host : "Backing up " + c.host)) + (L.paused ? " (paused)" : "");
    out.push({ kind: "client", key: "client:" + c.host, host: c.host, words, percent: pct, secondsLeft: p.seconds_remaining > 0 ? p.seconds_remaining : null, live: L });
  });
  return out;
}

// ---------- storage usage ----------
// sizeWords(st): what to say about a storage's cached size entry while it has no figure.
function sizeWords(st) {
  return st && st.measuring ? "Measuring its size for the first time…" : S.statsWaiting ? "measuring…" : "Its size could not be measured yet.";
}
// measured(st): "measured <when>" for a cached size entry, "" without a figure.
function measured(st) { return st && st.measured_at ? "measured " + fmtWhen(st.measured_at) : ""; }
function storageUsage(id, capacityGB, stats, forecast) {
  const st = stats && stats[id];
  const used = st && st.measured_at ? st.total_size : null;
  const cap = capacityGB > 0 ? capacityGB * 1e9 : 0;
  const fc = ((forecast && forecast.offsite) || []).find(o => o.id === id);
  const out = { used, pct: null, text: used === null ? sizeWords(st) : fmtBytes(used) + " stored", full: "", when: measured(st) };
  if (used !== null && cap) {
    out.pct = Math.min(100, used / cap * 100);
    out.text = fmtBytes(used) + " of " + fmtBytes(cap);
    if (fc && fc.per_day > 0) {
      const days = (cap - used) / fc.per_day;
      out.full = days <= 0 ? "full" : days < 60 ? "full in about " + Math.round(days) + " days" : "full in about " + Math.round(days / 30.4) + " months";
    } else if (fc) {
      out.full = "not growing";
    }
  }
  return out;
}

// ---------- small pieces of markup ----------
function dot(state) { return html`<span class="dot ${state || "idle"}" aria-hidden="true"></span>`; }
function bar(pct, label, cls) {
  const known = typeof pct === "number" && isFinite(pct);
  return html`<div class="bar ${cls || ""} ${known ? "" : "unknown"}" role="img" aria-label="${label}"><span style="width:${known ? Math.max(1, Math.min(100, pct)) : 100}%"></span></div>`;
}
// items: [{href, text, state?, meta?, current?}]; add: {href, text} or null
function sideList(title, items, add, hint) {
  const cur = items.find(i => i.current);
  return html`<aside class="side" aria-label="${title}">${sideFold(title, cur ? cur.text : "", html`<div class="cap">${title}</div>
    ${items.map(i => html`<a class="item" href="${i.href}"${i.current ? raw(' aria-current="true"') : ""}>${i.state ? dot(i.state) : ""}<span class="grow">${i.text}</span>${i.meta ? html`<span class="meta">${i.meta}</span>` : ""}</a>`)}
    ${add ? html`<a class="item add" href="${add.href}">${add.text}</a>` : ""}
    ${hint ? html`<p class="hint">${hint}</p>` : ""}`)}</aside>`;
}
// sideFold(title, current, inner): the list twice. At desktop width the plain list shows; at phone width a
// <details> control ("work-vm ▾ · all machines") opens it, so the page content is not pushed down.
// The open state survives a repaint of the list (the status refreshes it) and is reset on each page change.
let sideOpen = false;
function sideFold(title, current, inner) {
  const all = "all " + title.toLowerCase();
  return html`<details class="side-fold"${sideOpen ? raw(" open") : ""}><summary>${current ? html`<span class="sf-cur">${current}</span> <span aria-hidden="true">▾</span> · ${all}` : html`<span>All ${title.toLowerCase()}</span> <span aria-hidden="true">▾</span>`}</summary><div class="side-body">${inner}</div></details><div class="side-wide">${inner}</div>`;
}
document.addEventListener("toggle", e => { if (e.target.classList && e.target.classList.contains("side-fold")) sideOpen = e.target.open; }, true);
function say(el, text, kind) {
  if (!el) return;
  el.textContent = text || "";
  el.className = "msg" + (kind ? " " + kind : "");
}

// askConfirm(el, { text, yes, no, danger }) -> Promise<boolean>
// Replaces el's content with the sentence(s) in `text` (a string, or an html`` result),
// a button labelled `yes` (styled as dangerous when `danger` is true) and a button
// labelled `no` (default "Cancel"); resolves true/false on the click and restores
// nothing itself: the caller repaints. Keyboard: focus goes to the `no` button; Escape = no.
function askConfirm(el, { text, yes, no, danger }) {
  return new Promise(resolve => {
    setHTML(el, html`<div class="note"><p>${text}</p><div class="actions"><button type="button" class="btn ${danger ? "danger" : "pri"}" data-ask="yes">${yes}</button><button type="button" class="btn" data-ask="no">${no || "Cancel"}</button></div></div>`);
    const done = r => { el.removeEventListener("click", onClick); el.removeEventListener("keydown", onKey); resolve(r); };
    const onClick = e => { const b = e.target.closest("[data-ask]"); if (b && el.contains(b)) done(b.dataset.ask === "yes"); };
    const onKey = e => { if (e.key === "Escape") { e.preventDefault(); done(false); } };
    el.addEventListener("click", onClick);
    el.addEventListener("keydown", onKey);
    $("[data-ask=no]", el).focus();
  });
}

// ---------- router and views ----------
class View {
  constructor(el, params, query) {
    this.el = el; this.params = params; this.query = query;
    this.closed = false; this.cleanups = []; this.handlers = { act: {}, change: {}, enter: {} };
  }
  on(event, fn) { this.cleanups.push(on(event, fn)); }
  every(msec, fn) {
    const run = once(() => this.closed ? undefined : fn()); // an async fn is awaited; overlapping ticks are skipped
    const t = setInterval(() => { if (!this.closed && !document.hidden) run(); }, msec);
    this.cleanups.push(() => clearInterval(t));
    this.on("visible", run); // the tab came back: do not wait for the next tick
  }
  act(name, fn) { this.handlers.act[name] = fn; }
  change(name, fn) { this.handlers.change[name] = fn; }
  enter(name, fn) { this.handlers.enter[name] = fn; }
  close() { this.closed = true; this.cleanups.forEach(f => f()); this.cleanups = []; }
  fail(e) {
    if (this.closed) return;
    setHTML(this.el, html`<div class="attention bad"><h2>This page could not be shown</h2><p>${e && e.message ? e.message : String(e)}</p><p>Reload the page. If it stays like this, look at the server's log.</p></div>`);
  }
}
const routes = [];
let view = null;
function route(pattern, fn) {
  const parts = pattern.split("/").filter(Boolean);
  routes.push({ parts, fn, params: parts.filter(p => p.startsWith(":")).length });
  routes.sort((a, b) => a.params - b.params); // literal routes win
}
function parseHash() {
  let h = location.hash.replace(/^#/, "");
  const old = { overview: "/", browse: "/restore", settings: "/settings/keep" }; // 0.36 bookmarks
  if (Object.hasOwn(old, h)) { location.replace("#" + old[h]); return null; }
  if (!h.startsWith("/")) h = "/" + h;
  const q = h.indexOf("?");
  const path = q < 0 ? h : h.slice(0, q);
  const segs = path.split("/").filter(Boolean).map(s => { try { return decodeURIComponent(s); } catch (e) { return s; } });
  return { segs, query: new URLSearchParams(q < 0 ? "" : h.slice(q + 1)) };
}
function markMenu(first) {
  $$("#menuLinks a").forEach(a => {
    if (a.dataset.nav === first) a.setAttribute("aria-current", "page"); else a.removeAttribute("aria-current");
  });
}
function render() {
  const r = parseHash();
  if (!r) return;
  if (view) view.close();
  sideOpen = false;
  const el = $("#content");
  setHTML(el, html``);
  el._sig = undefined;
  $("#menu").classList.remove("open");
  $("#menuToggle").setAttribute("aria-expanded", "false");
  for (const rt of routes) {
    if (rt.parts.length !== r.segs.length) continue;
    const params = {};
    const ok = rt.parts.every((p, i) => {
      if (p.startsWith(":")) { params[p.slice(1)] = r.segs[i]; return true; }
      return p === r.segs[i];
    });
    if (!ok) continue;
    view = new View(el, params, r.query);
    markMenu(r.segs[0] || "");
    window.scrollTo(0, 0);
    const v = view;
    Promise.resolve().then(() => rt.fn(v)).catch(e => v.fail(e));
    return;
  }
  view = new View(el, {}, r.query);
  markMenu(null); // nothing in the menu is current
  setHTML(el, html`<h1 class="title">Page not found</h1><p class="lead">There is no page at this address. <a href="#/">Go to the overview</a>.</p>`);
}
function go(href) {
  if (location.hash === href) render(); else location.hash = href;
}
function placeholder(v, title) {
  setHTML(v.el, html`<header class="page-head"><div><h1 class="title">${title}</h1><p class="lead">This page is being rebuilt.</p></div></header>`);
}

// Delegated listeners: pages register handlers by name on their view.
function dispatch(kind, attr, e) {
  const el = e.target.closest("[" + attr + "]");
  if (!el || !view || !$("#content").contains(el)) return;
  const fn = view.handlers[kind][el.getAttribute(attr)];
  if (!fn) return;
  if (kind !== "change") e.preventDefault();
  fn(el, e);
}
document.addEventListener("click", e => dispatch("act", "data-act", e));
document.addEventListener("change", e => dispatch("change", "data-change", e));
document.addEventListener("keydown", e => { if (e.key === "Enter") dispatch("enter", "data-enter", e); });

function start() {
  $("#menuToggle").addEventListener("click", () => {
    const open = $("#menu").classList.toggle("open");
    $("#menuToggle").setAttribute("aria-expanded", open ? "true" : "false");
  });
  window.addEventListener("hashchange", render);
  render();
  refreshStatus();
  refreshStats();
  setInterval(() => { if (!document.hidden) refreshStatus(); }, 5000);
  setInterval(() => { if (!document.hidden) refreshStats(); }, 5000);
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) return;
    refreshStatus();
    refreshStats();
    emit("visible");
  });
}
// Scripts are at the end of <body>: every page file has registered its routes
// before DOMContentLoaded fires.
document.addEventListener("DOMContentLoaded", start);
