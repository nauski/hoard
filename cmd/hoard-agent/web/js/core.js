"use strict";
// core.js: what every page uses. Plain script, no modules, no dependencies.
// Every string from the filesystem, the server or restic reaches the page
// through html`` (which escapes every interpolation) or textContent; setHTML
// is the only place that writes markup into the page (the web test counts it;
// do not name that DOM property anywhere else in this file, comments included).
// A copy of the helpers of the server dashboard: the two programs embed their
// pages separately.

// ---------- DOM and escaping ----------
const $ = (sel, root) => (root || document).querySelector(sel);
const $$ = (sel, root) => Array.from((root || document).querySelectorAll(sel));

// esc is safe only for text content and QUOTED attribute values ("..." or '...').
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

// ---------- the agent ----------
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
    const err = new Error(e && e.name === "TimeoutError" ? "the agent did not answer in time" : "the agent did not answer");
    err.network = true; // no answer at all, as opposed to an HTTP error answer
    throw err;
  }
  const text = await r.text();
  let data = null;
  if (text) { try { data = JSON.parse(text); } catch (e) { data = text; } }
  if (!r.ok) {
    const err = new Error(data && typeof data.error === "string" && data.error ? data.error : "the agent answered " + r.status);
    err.status = r.status;
    err.data = data;
    throw err;
  }
  return data;
}
// { timeout: 0 } for calls that talk to the server's storage and may take long (list, browse, find, delete).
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
// status: the last answer of /api/status; statusError: why the last poll failed ("" when it worked)
const S = { status: null, statusError: "", statusOK: 0 };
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
  try { S.status = await getJSON("/api/status"); S.statusError = ""; S.statusOK = Date.now(); } catch (e) { S.statusError = e.message || "the agent did not answer"; }
  if (S.status && S.status.version) {
    $("#ver").textContent = "v" + S.status.version;
    document.title = "hoard agent v" + S.status.version;
  }
  const host = S.status && S.status.config && S.status.config.host;
  if (host) $("#host").textContent = showText(host);
  emit("status");
});
function whenStatus() {
  if (S.status) return Promise.resolve(S.status);
  return new Promise(resolve => {
    const off = on("status", () => { if (S.status) { off(); resolve(S.status); } });
  });
}
const isRunning = () => !!(S.status && S.status.live && S.status.live.running);

// The backups on the server. Reading them asks the server's storage, which can take
// seconds, so it is a call of its own and a failure keeps the last list.
const B = { list: null, err: "", at: 0 };
// The same backup follows a rewrite under a new id: restic keeps the first id in `original`.
const lineage = s => s.original || s.id;
async function loadBackups() {
  try {
    const all = await getJSON("/api/snapshots", { timeout: 60000 });
    B.list = (Array.isArray(all) ? all : []).sort((a, b) => ms(b.time) - ms(a.time));
    B.err = ""; B.at = Date.now();
  } catch (e) { B.err = e.message || "unknown error"; }
  emit("backups");
  return B.list;
}

// ---------- formatting ----------
const NUM = new Intl.NumberFormat("en-US");
const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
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
  if (diff === -1) return "Tomorrow " + fmtHM(d);
  return fmtDate(d) + (d.getFullYear() !== new Date().getFullYear() ? " " + d.getFullYear() : "") + " " + fmtHM(d);
}
function fmtAgo(t) {
  if (isZero(t)) return "never";
  const s = Math.max(0, (Date.now() - ms(t)) / 1000);
  const unit = (n, one, many) => n + " " + (n === 1 ? one : many);
  if (s < 60) return "just now";
  if (s < 3600) return unit(Math.round(s / 60), "minute", "minutes") + " ago";
  if (s < 172800) return unit(Math.round(s / 3600), "hour", "hours") + " ago";
  return unit(Math.round(s / 86400), "day", "days") + " ago";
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

// ---------- small pieces of markup ----------
function dot(state) { return html`<span class="dot ${state || "idle"}" aria-hidden="true"></span>`; }
function bar(pct, label, cls) {
  const known = typeof pct === "number" && isFinite(pct);
  return html`<div class="bar ${cls || ""} ${known ? "" : "unknown"}" role="img" aria-label="${label}"><span style="width:${known ? Math.max(1, Math.min(100, pct)) : 100}%"></span></div>`;
}
function say(el, text, kind) {
  if (!el) return;
  el.textContent = text || "";
  el.className = "msg" + (kind ? " " + kind : "");
}
// say with a timeout: a message goes away after about ten seconds.
function flash(el, text, kind) {
  if (!el) return;
  clearTimeout(el._t);
  say(el, text, kind);
  if (text) el._t = setTimeout(() => say(el, ""), 10000);
}
// Words for a failed request. 409 and 400 are answers: the server (or the agent) refused and nothing was started.
function failText(e, lead, tail) {
  if (e.network) return "The agent did not answer, so it is not known whether this started. Reload the page and look before trying again.";
  const reason = showText(e.message);
  if (e.status === 409) return "Nothing was started: " + reason + ". Try again when it has finished.";
  if (e.status === 502) return lead + ": " + reason + ". The agent could not reach the server's storage; check that the server is on and the address under Settings is right." + (tail ? " " + tail : "");
  return lead + ": " + reason + "." + (tail ? " " + tail : "");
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
  }
  act(name, fn) { this.handlers.act[name] = fn; }
  change(name, fn) { this.handlers.change[name] = fn; }
  enter(name, fn) { this.handlers.enter[name] = fn; }
  close() { this.closed = true; this.cleanups.forEach(f => f()); this.cleanups = []; }
  fail(e) {
    if (this.closed) return;
    setHTML(this.el, html`<div class="attention bad"><h2>This page could not be shown</h2><p>${e && e.message ? e.message : String(e)}</p><p>Reload the page. If it stays like this, look at the agent's log.</p></div>`);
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
  const old = { backup: "/", browse: "/restore", settings: "/settings" }; // bookmarks of the old page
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
  markMenu(null);
  setHTML(el, html`<h1 class="title">Page not found</h1><p class="lead">There is no page at this address. <a href="#/">Go to This machine</a>.</p>`);
}
function go(href) {
  if (location.hash === href) render(); else location.hash = href;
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

// The status is read every second while a backup runs (smooth progress) and every 5 seconds otherwise.
async function statusLoop() {
  if (!document.hidden) await refreshStatus();
  setTimeout(statusLoop, isRunning() ? 1000 : 5000);
}
function start() {
  $("#menuToggle").addEventListener("click", () => {
    const open = $("#menu").classList.toggle("open");
    $("#menuToggle").setAttribute("aria-expanded", open ? "true" : "false");
  });
  window.addEventListener("hashchange", render);
  render();
  statusLoop();
  document.addEventListener("visibilitychange", () => { if (!document.hidden) refreshStatus(); });
}
// Scripts are at the end of <body>: every page file has registered its routes
// before DOMContentLoaded fires.
document.addEventListener("DOMContentLoaded", start);
