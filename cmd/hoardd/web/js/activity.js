"use strict";
// activity.js: what is running now (a server job and/or machine backups, with
// the live stream of file paths), the jobs waiting for the server, the actions
// that start a job, the history, and one job's stored log. Paths and messages
// come from machines and the filesystem: they reach the page only through
// html`` or textContent, and run keys only through html`` and dataset.
(function () {
  route("/activity", renderActivity);
  route("/activity/:key", renderLog);

  const MAX_LINES = 300; // lines kept in the page per stream
  const PAGE = 60; // history rows shown before "Show older"
  const why = e => e.message;
  const known = n => typeof n === "number" && isFinite(n);
  const cnt = n => known(n) && n >= 0 ? n : null; // a count, size or duration that can be shown
  const dash = (n, f) => cnt(n) === null ? "—" : f(n);
  const okTime = t => !isZero(t) && isFinite(ms(t));
  const clock = t => okTime(t) ? fmtHM(t) : "—";
  const spanOf = (a, b) => okTime(a) && okTime(b) && ms(b) >= ms(a) ? fmtDur((ms(b) - ms(a)) / 1000) : "";
  const pctOf = n => known(n) ? Math.max(0, Math.min(100, n)) : null; // unknown stays unknown
  const jobKey = r => r.job + "@" + (r.target || "") + "@" + ms(r.started_at);
  const hhmm = t => okTime(t) ? fmtHM(t) : "";
  // say(el, ...) with a timeout: a status message goes away after about ten seconds.
  function flash(el, text, kind) {
    if (!el) return;
    clearTimeout(el._t);
    say(el, text, kind);
    if (text) el._t = setTimeout(() => say(el, ""), 10000);
  }
  function whenWords(t) {
    if (!okTime(t)) return "";
    const d = dayDiff(t);
    return d === 0 ? "at " + fmtHM(t) : d === -1 ? "tomorrow at " + fmtHM(t) : "on " + fmtDate(t) + " at " + fmtHM(t);
  }

  // One stream line -> Raw. Lines are "<action>  <path>" (two spaces) from restic's
  // verbose output, "— … —" markers, or plain text of restic's own output.
  function lineHTML(l) {
    l = String(l);
    // the action is the leading word only; the rest (a path with \r, U+2028 ... in it) is never matched
    const w = ["new", "changed", "error", "unchanged", "unmodified"].find(a => l.startsWith(a + " "));
    if (w) {
      const cls = w === "new" ? "a-new" : w === "changed" ? "a-changed" : w === "error" ? "a-error" : "a-meta";
      return { meta: cls === "a-meta", r: html`<div><span class="a ${cls}">${w}</span>${showText(l.slice(w.length).replace(/^ +/, ""))}</div>` };
    }
    if (l.startsWith("—")) return { meta: false, r: html`<div class="a-meta">${showText(l)}</div>` };
    return { meta: true, plain: true, r: html`<div>${showText(l)}</div>` };
  }
  // paintStream draws one card's stream unless it is paused; it keeps the view
  // at the bottom unless the reader scrolled up.
  // It returns true while the reader has text selected in the stream (then it leaves it alone).
  function selecting(box) {
    const g = window.getSelection && window.getSelection();
    return !!g && !g.isCollapsed && (box.contains(g.anchorNode) || box.contains(g.focusNode));
  }
  function paintStream(box, lines, current, onlyChanged, isBackup) {
    if (box.dataset.paused === "1") return false;
    if (selecting(box)) return true;
    const atBottom = box.scrollHeight - box.scrollTop - box.clientHeight < 40;
    const rows = lines.slice(-MAX_LINES).map(lineHTML).filter(x => !(isBackup && onlyChanged && x.meta)).map(x => x.r);
    (current || []).slice(0, 10).forEach(p => rows.push(html`<div class="reading"><span class="a a-reading">reading</span>${showText(p)}</div>`));
    setHTMLIfChanged(box, html`${rows.length ? rows : html`<div class="a-meta">Waiting for the first files…</div>`}`);
    if (atBottom) box.scrollTop = box.scrollHeight;
    return false;
  }

  // ---------- what a running item says about itself ----------
  function baseOf(item) { return item.kind === "server" ? ((item.view && item.view.name) || item.job || "") : ""; }
  function startedAt(item) { return item.kind === "server" ? (item.view && item.view.started_at) : (item.live && item.live.started_at); }
  function elapsedOf(item) {
    if (item.kind === "client") {
      const p = (item.live && item.live.progress) || {};
      if (known(p.seconds_elapsed) && p.seconds_elapsed > 0) return p.seconds_elapsed;
    }
    const at = startedAt(item), now = S.status && okTime(S.status.now) ? ms(S.status.now) : Date.now();
    return okTime(at) && now > ms(at) ? (now - ms(at)) / 1000 : null;
  }
  function startedWhy(item, cfg) {
    const at = startedAt(item);
    if (!okTime(at)) return "";
    let sched = "";
    const clients = (S.status && S.status.clients) || {};
    if (item.kind === "client") sched = (clients[item.host] || {}).schedule;
    else {
      const b = baseOf(item);
      if (b.startsWith("server-backup:")) sched = (clients[b.slice(14)] || {}).schedule;
      else if (cfg && cfg.schedule && ["mirror", "check", "verify"].includes(b)) sched = cfg.schedule[b];
    }
    const t = fmtHM(at);
    return "Started " + t + (isHHMM(sched) && sched === t ? " on its schedule." : ".");
  }
  function doesWhat(item) {
    if (item.kind === "client") {
      if (item.host === "server-restore") return "Restoring the files you asked for.";
      return item.live && item.live.kind === "restore" ? "Restoring the files you asked for." : "Reading its files and sending what changed to this server.";
    }
    const b = baseOf(item), target = (item.view && item.view.target) || "";
    if (b.startsWith("server-backup:")) return "Reading the folders and sending what changed straight to " + (target || "offsite storage") + ".";
    switch (b) {
      case "mirror": return "Copying the machines' new backups from this server to " + (target || "offsite storage") + ".";
      case "check": return "Reading back part of " + (target || "the offsite storage") + " to make sure nothing is damaged.";
      case "prune": case "prune-hot": return "Removing backups the keep rules no longer need.";
      case "verify": return "Restoring sampled files from every storage and comparing them with the originals.";
      case "restore": return "Restoring the files you asked for.";
      case "purge": case "delete-version": return "Deleting what you asked to delete.";
    }
    return "";
  }
  const isMachineBackup = item => item.kind === "client" && item.host !== "server-restore" && !(item.live && item.live.kind === "restore");
  // What stopping does depends on the kind of job: "sent" (backup, copy offsite), "again" (check, test restore), "stops" (the rest).
  function stopKind(item) {
    if (item.kind === "client") return isMachineBackup(item) ? "sent" : "stops";
    const b = baseOf(item);
    if (b.startsWith("server-backup:") || b === "mirror") return "sent";
    return b === "check" || b === "verify" ? "again" : "stops";
  }
  function stopText(item) {
    const k = stopKind(item);
    return "Stop " + item.words.replace(" (paused)", "") + "? " + (k === "sent" ? "What was already sent stays; the next run continues from there."
      : k === "again" ? "It can simply be run again." : "It stops where it is; what was already done is not undone.");
  }
  // runId changes with every run, so a card and a confirmation belong to one run only.
  function runId(item) {
    const at = startedAt(item), t = okTime(at) ? ms(at) : "";
    return item.kind === "server" ? "server|" + baseOf(item) + "|" + ((item.view && item.view.target) || "") + "|" + t : "client|" + item.host + "|" + t;
  }

  // The folder set or machine a backup run belongs to: {c: its status row, thing}; null for other jobs.
  function backupOf(item) {
    const clients = (S.status && S.status.clients) || {}, b = baseOf(item);
    if (item.kind === "server" && b.startsWith("server-backup:")) return { c: clients[b.slice(14)], thing: "set" };
    return isMachineBackup(item) ? { c: clients[item.host], thing: "machine" } : null;
  }
  function counters(item) {
    const out = [], v = item.view, L = item.live, p = (L && L.progress) || {}, el = elapsedOf(item);
    out.push({ num: item.percent !== null ? Math.round(item.percent) + "%" : "—",
      lbl: item.secondsLeft ? "about " + fmtDur(item.secondsLeft) + " left" : item.percent !== null ? "time left not known yet" : "progress not known yet" });
    let bytes = null;
    if (item.kind === "client") {
      if (cnt(p.files_done) !== null) out.push({ num: fmtNum(p.files_done), lbl: cnt(p.total_files) > 0 ? "of " + fmtNum(p.total_files) + " files read" : "files read" });
      if (cnt(p.bytes_done) !== null) { bytes = p.bytes_done; out.push({ num: fmtBytes(p.bytes_done), lbl: cnt(p.total_bytes) > 0 ? "of " + fmtBytes(p.total_bytes) + " read" : "read so far" }); }
    } else if (v) {
      if (cnt(v.packs_total) > 0) out.push({ num: dash(v.packs_done, fmtNum), lbl: v.unit === "files" ? "of " + fmtNum(v.packs_total) + " files read" : "of " + fmtNum(v.packs_total) + " " + showText(v.unit || "parts") });
      if (cnt(v.bytes_done) > 0) { bytes = v.bytes_done; out.push({ num: fmtBytes(v.bytes_done), lbl: cnt(v.bytes_total) > 0 ? "of " + fmtBytes(v.bytes_total) + " read" : "read so far" }); }
    }
    if (bytes && known(el) && el >= 5) out.push({ num: fmtRate(Math.round(bytes / el)), lbl: "reading speed" }); // a few seconds of data first
    if (item.kind === "client") {
      if (cnt(p.error_count) !== null) out.push({ num: fmtNum(p.error_count), lbl: "files it could not read" });
      else out.push({ num: fmtNum((L.activity || []).filter(l => String(l).startsWith("error ")).length), lbl: "files it could not read (at least)" });
    } else if (v && v.unit === "files") out.push({ num: dash(v.errors || 0, fmtNum), lbl: "files it could not read" });
    return out;
  }

  // Only a job with a live view (mirror, check, server backup) has a cancel function on the server; a machine's run is stopped through its agent.
  const canStop = item => item.kind === "client" || !!item.view;
  function headHTML(item, cfg) {
    const paused = item.kind === "client" && item.live && item.live.paused;
    return html`<div><div class="cap">Running now</div><h1 class="title">${item.words}</h1>
      <p class="lead">${[startedWhy(item, cfg), doesWhat(item)].filter(Boolean).join(" ")}</p></div>
      <div class="actions">${isMachineBackup(item) ? html`<button type="button" class="btn" data-act="${paused ? "resume" : "pause"}" data-host="${item.host}">${paused ? "Resume" : "Pause"}</button>` : ""}
      ${canStop(item) ? html`<button type="button" class="btn danger" data-act="stop" data-key="${item.key}">${stopKind(item) === "sent" ? "Stop this backup" : "Stop this job"}</button>` : html`<p class="hint">This job cannot be stopped from here; it finishes on its own.</p>`}</div>`;
  }
  function statsHTML(item) {
    return html`${counters(item).map(x => html`<div><div class="stat-num">${x.num}</div><div class="stat-lbl">${x.lbl}</div></div>`)}`;
  }
  function toolsHTML(item, st) {
    return html`<div class="cap grow">What it is reading right now</div>
      ${isMachineBackup(item) ? html`<label class="check"><input type="checkbox" data-change="only-changed" data-key="${item.key}"${st.onlyChanged ? raw(" checked") : ""}> Only new and changed files</label>` : ""}
      <button type="button" class="btn small" data-act="scroll" data-key="${item.key}" aria-pressed="${st.paused ? "true" : "false"}">${st.paused ? "Resume scrolling" : "Pause scrolling"}</button>`;
  }
  function hintHTML(item) {
    if (isMachineBackup(item)) return "Unchanged files are counted but not listed. Switch off “Only new and changed files” to see every line the machine reports. The finished backup appears under History.";
    if (item.kind === "server" && baseOf(item).startsWith("server-backup:")) return "Unchanged files are counted but not listed. The full log stays with this run under History.";
    return "The full log stays with this run under History.";
  }

  function newCard(key, host) {
    const d = document.createElement("div");
    d.className = "section";
    d.dataset.run = key;
    if (host) d.dataset.host = host;
    setHTML(d, html`<header class="page-head run-head"></header>
      <div class="ask"></div><p class="msg" data-msg role="status"></p>
      <section class="card" aria-label="Progress"><div class="run-bar"></div><p class="hint run-first"></p><div class="stats run-stats"></div><p class="hint run-time"></p></section>
      <section class="card" aria-label="Files being read"><div class="card-head run-tools"></div><div class="log" aria-live="off"></div><p class="hint run-new"></p><p class="hint"><span class="run-hint"></span> <span class="run-sel"></span></p></section>`);
    return d;
  }
  const cardOf = (box, key) => $$("[data-run]", box).find(e => e.dataset.run === key);

  function repaintStream(el, item, st) {
    const s = item.kind === "client" ? { lines: item.live.activity || [], cur: (item.live.progress || {}).current_files || [] }
      : { lines: (item.view && item.view.tail) || [], cur: (item.view && item.view.current) || [] };
    const sel = paintStream($(".log", el), s.lines, s.cur, st.onlyChanged, isMachineBackup(item));
    const note = $(".run-sel", el);
    if (note) note.textContent = sel ? "Paused while you select text." : "";
  }

  function paintRunning(v, cfg, state) {
    // every run gets an identity that changes with the run (see runId); percent is clamped or unknown
    const box = $("#acRun"), items = runningNow().map(i => { const j = { ...i, percent: pctOf(i.percent), secondsLeft: cnt(i.secondsLeft) }; j.key = runId(j); return j; }), keys = new Set(items.map(i => i.key));
    state.items = items;
    $$("[data-run]", box).forEach(e => { if (!keys.has(e.dataset.run)) { e.remove(); state.cards.delete(e.dataset.run); } });
    let idle = $("[data-idle]", box);
    if (!items.length) {
      if (!idle) { idle = document.createElement("header"); idle.className = "page-head"; idle.dataset.idle = "1"; box.appendChild(idle); }
      const nx = S.status && S.status.next;
      setHTMLIfChanged(idle, html`<div><div class="cap">Activity</div><h1 class="title">Nothing is running.</h1>
        <p class="lead">${nx && !isZero(nx.at) ? "Next: " + jobWords(nx.job, "", "due") + " " + whenWords(nx.at) + "." : "Nothing is scheduled."}</p></div>`);
    } else if (idle) idle.remove();
    items.forEach(item => {
      let el = cardOf(box, item.key);
      let st = state.cards.get(item.key);
      if (!el) { el = newCard(item.key, item.host); box.appendChild(el); st = null; }
      if (!st) { st = { onlyChanged: true, paused: false, asking: false, stopping: false, wasPaused: false }; state.cards.set(item.key, st); }
      const paused = !!(item.kind === "client" && item.live && item.live.paused);
      if (paused !== st.wasPaused) { st.wasPaused = paused; say($("[data-msg]", el), ""); } // the state the message described changed
      setHTMLIfChanged($(".run-head", el), headHTML(item, cfg));
      setHTMLIfChanged($(".run-bar", el), bar(item.percent, item.percent === null ? "progress not known" : Math.round(item.percent) + " percent done", "big" + (paused ? " warn" : "")));
      setHTMLIfChanged($(".run-stats", el), statsHTML(item));
      const sec = elapsedOf(item);
      setHTMLIfChanged($(".run-time", el), html`${sec !== null ? "Running for " + fmtDur(sec) + "." : ""}${item.kind === "server" && !item.view ? " This job does not report its progress." : ""}`);
      if (!el._tools) { el._tools = true; setHTML($(".run-tools", el), toolsHTML(item, st)); } // drawn once: the controls keep keyboard focus
      setHTMLIfChanged($(".run-hint", el), html`${hintHTML(item)}`);
      const bk = backupOf(item);
      // the status row tells whether an earlier backup exists; without the row nothing is claimed
      setHTMLIfChanged($(".run-first", el), html`${bk && bk.c && isZero(bk.c.last_snapshot) ? "First backup of this " + bk.thing + ": every file is listed as new, and it reads every file once." : ""}`);
      setHTMLIfChanged($(".run-new", el), html`${bk ? "new = not in the previous backup of this " + bk.thing + ". Only data the storage does not have yet is sent; how much is shown when the run finishes." : ""}`);
      repaintStream(el, item, st);
    });
  }

  // ---------- waiting ----------
  const jobName = job => String(job).startsWith("server-backup:") ? "The backup of " + showText(String(job).slice(14)) : jobWords(job, "", "due");
  function paintWaiting() {
    const w = (S.status && S.status.waiting) || [];
    setHTMLIfChanged($("#acWaitRows"), html`<div class="rows">${w.length ? w.map(x => html`<div><div class="row">${dot("idle")}<span class="grow">${jobWords(x.job, "", "due")}</span>
        <span class="meta">due ${hhmm(x.due)}${okTime(x.since) ? " · waiting since " + hhmm(x.since) : ""}</span>
        <button type="button" class="btn small" data-act="skip" data-job="${x.job}">Skip tonight</button></div><div class="skip-ask" data-skip-ask="${x.job}"></div></div>`) : html`<p class="empty">Nothing is waiting.</p>`}</div>`);
  }

  // ---------- history ----------
  function historyItems(hist, snaps, st) {
    const week = Date.now() - 7 * 86400000, sets = new Set(Object.values(st.clients || {}).filter(c => c.kind === "server").map(c => c.hostname));
    const items = [];
    (hist || []).forEach(r => {
      if (!okTime(r.ended_at) || ms(r.ended_at) < week) return;
      const amount = cnt(r.bytes_added) !== null ? fmtBytes(r.bytes_added) + " added" : "";
      const cancelled = r.message === "cancelled"; // the words already say "(stopped)"
      items.push({ at: r.ended_at, ok: r.ok, cancelled, job: r.job, words: resultWords(r),
        meta: [okTime(r.started_at) ? fmtHM(r.started_at) : "", spanOf(r.started_at, r.ended_at), amount].filter(Boolean).join(" · "), message: r.ok || cancelled ? "" : showText(plainMsg(r.message)),
        href: link("activity", jobKey(r)), hrefText: "Log" });
    });
    (snaps || []).forEach(s => {
      if (!okTime(s.time) || ms(s.time) < week || sets.has(s.hostname)) return;
      const sm = s.summary || {};
      items.push({ at: s.time, ok: true, words: showText(s.hostname) + " backed up",
        meta: [fmtHM(s.time), cnt(sm.total_files_processed) !== null ? plural(sm.total_files_processed, "file", "files") : "— files", cnt(sm.data_added) !== null ? fmtBytes(sm.data_added) + " new" : "— new"].join(" · "),
        href: link("restore", s.hostname, s.short_id), hrefText: "Browse" });
    });
    // a folder set whose run failed is already listed as that job, with its reason: not a second time
    const failedSets = new Set(items.filter(i => !i.ok && !i.cancelled && i.job && i.job.startsWith("server-backup:")).map(i => i.job.slice(14)));
    Object.entries(st.outcomes || {}).forEach(([h, o]) => {
      if (h.startsWith("server-backup:") || failedSets.has(h) || o.ok || !okTime(o.at) || ms(o.at) < week) return;
      items.push({ at: o.at, ok: false, words: showText(h) + "'s backup failed", meta: fmtHM(o.at), message: showText(plainMsg(o.message)), href: link("machines", h), hrefText: "Open" });
    });
    return items.sort((a, b) => ms(b.at) - ms(a.at));
  }
  function dayLabel(t) { if (!okTime(t)) return "—"; const d = dayDiff(t); return d === 0 ? "Today" : d === 1 ? "Yesterday" : fmtDate(t); }
  function paintHistory(items, snapsFailed, limit) {
    const shown = items.slice(0, limit || PAGE);
    let last = "";
    const rows = shown.map(i => {
      const day = dayLabel(i.at), head = day !== last ? html`<div class="cap hist-day">${day}</div>` : "";
      last = day;
      return html`${head}<div class="row">${dot(i.cancelled ? "warn" : i.ok ? "ok" : "bad")}<span class="grow"><strong>${i.words}</strong>${i.message ? html`<br><span class="meta">${i.message}</span>` : ""}</span>
        <span class="meta">${i.meta}</span><a href="${i.href}">${i.hrefText}</a></div>`;
    });
    return html`<div class="cap">History · the last seven days</div>
      <div class="rows">${rows.length ? rows : html`<p class="empty">Nothing finished in the last seven days.</p>`}</div>
      ${items.length > shown.length ? html`<div class="actions"><button type="button" class="btn small" data-act="older">Show older (${fmtNum(items.length - shown.length)} more)</button></div>` : ""}
      ${snapsFailed ? html`<p class="hint">Backups of machines could not be listed (${snapsFailed}). Jobs of the server are shown.</p>` : ""}`;
  }

  // ---------- the page ----------
  async function renderActivity(v) {
    setHTML(v.el, html`<div class="section"><div id="acAsked"></div><p class="msg" id="acTop" role="status"></p><div class="section" id="acRun" style="gap:28px"></div>
      <section class="card" id="acWait" aria-label="Waiting"><div class="cap">Waiting for this to finish</div><div id="acWaitRows"></div>
        <p class="hint">The server does one job at a time. A job that has to wait is listed here, so it is never invisible.</p><p class="msg" id="acWaitMsg" role="status"></p></section>
      <section class="card" id="acActions" aria-label="Start a job"><div class="cap">Start a job now</div>
        <div class="rows">
          <div class="row"><span class="grow"><strong>Send machines offsite now</strong><br><span class="meta">Copies the machines' new backups from this server to every offsite storage, as it does every night.</span></span><button type="button" class="btn pri" data-act="start" data-job="mirror">Send machines offsite now</button></div>
          <div class="row"><span class="grow"><strong>Check every storage now</strong><br><span class="meta">Reads back part of each offsite storage to make sure nothing is damaged.</span></span><button type="button" class="btn" data-act="start" data-job="check">Check every storage now</button></div>
        </div>
        <p class="hint">Only one job runs at a time. If one is running, the button says so and starts nothing. A folder set is started from its own page under Server folders; a machine from its page under Machines.</p>
        <p class="msg" id="acActMsg" role="status"></p></section>
      <section class="card" id="acHist" aria-label="History"></section></div>`);
    let cfg = null, hist = null, histErr = "", snaps = [], snapsErr = "", limit = PAGE;
    const state = { cards: new Map(), items: [] };
    const asked = v.query.get("asked") || "", askedAt = Date.now();
    let askedSeen = false;

    getConfig().then(c => { cfg = c; }, () => {});
    await whenStatus();
    if (v.closed) return;

    const paintAsked = () => {
      const el = $("#acAsked"), c = ((S.status && S.status.clients) || {})[asked], isSet = !!c && c.kind === "server";
      const running = isSet ? runningNow().some(i => i.kind === "server" && baseOf(i) === "server-backup:" + asked)
        : (S.running || []).some(x => x.host === asked && x.live && x.live.running);
      if (asked && running) askedSeen = true;
      if (!asked || askedSeen) { setHTMLIfChanged(el, html``); return; }
      const wait = Date.now() - askedAt < 60000, name = showText(asked);
      setHTMLIfChanged(el, html`<p class="note">${wait ? html`<strong>Requested: ${name}.</strong> Waiting for it to start.` : html`<strong>${name} has not started yet.</strong>`}
        ${isSet ? "A folder set starts as soon as the server is not busy with another job, then shows up here."
          : "A machine whose agent runs all the time starts within a minute and then shows up here; one started by a timer cannot be started from here."}${wait ? "" : html` Look at its page under <a href="${link(isSet ? "folders" : "machines", asked)}">${isSet ? "Server folders" : "Machines"}</a>.`}</p>`);
    };
    const paintHist = () => {
      const el = $("#acHist");
      if (histErr && !hist) { setHTMLIfChanged(el, html`<div class="cap">History</div><p class="msg err">The history could not be read (${histErr}).</p><div class="actions"><button type="button" class="btn small" data-act="reload">Try again</button></div>`); return; }
      if (!hist) { setHTMLIfChanged(el, html`<div class="cap">History</div><p class="empty">Loading…</p>`); return; }
      setHTMLIfChanged(el, paintHistory(historyItems(hist, snaps, S.status || {}), snapsErr, limit));
    };
    // The history is fetched when the page opens, when a job starts or finishes, and at most once a
    // minute otherwise. A request for another fetch while one runs is remembered and done afterwards.
    let loading = false, again = false;
    const loadHist = async () => {
      if (loading) { again = true; return; }
      loading = true;
      try {
        do {
          again = false;
          try { hist = (await getJSON("/api/history")) || []; histErr = ""; } catch (e) { histErr = why(e); }
          try { snaps = (await getJSON("/api/snapshots", { timeout: 0 })) || []; snapsErr = ""; } catch (e) { snapsErr = why(e); }
          if (!v.closed) paintHist();
        } while (again && !v.closed);
      } finally { loading = false; }
    };
    let prevKeys = null;
    const paint = () => {
      if (v.closed) return;
      paintAsked();
      paintRunning(v, cfg, state);
      paintWaiting();
      paintHist();
      const k = state.items.map(i => i.key).join("|");
      if (prevKeys !== null && k !== prevKeys) { loadHist(); say($("#acActMsg"), ""); } // something started or finished
      prevKeys = k;
    };
    v.on("status", paint);
    paint();
    loadHist();
    v.every(1500, refreshStatus);
    v.every(60000, () => { if (!loading) return loadHist(); });

    v.act("reload", () => { histErr = ""; hist = null; paintHist(); loadHist(); });
    v.act("older", () => { limit += PAGE; paintHist(); });
    const itemOf = key => state.items.find(i => i.key === key);
    const stillRunning = (key, card) => !!itemOf(key) && card.isConnected && state.cards.has(key);
    // Stop: only the request itself is guarded (st.stopping); the confirmation belongs to the card, so a
    // card that goes away takes its confirmation and its flags with it.
    v.act("stop", async el => {
      const key = el.dataset.key, item = itemOf(key), card = cardOf($("#acRun"), key), st = state.cards.get(key);
      if (!item || !card || !st || st.asking || st.stopping || !canStop(item)) return;
      const ask = $(".ask", card), msg = $("[data-msg]", card);
      st.asking = true;
      const yes = await askConfirm(ask, { text: stopText(item), yes: "Stop it", danger: true });
      st.asking = false;
      if (card.isConnected) setHTML(ask, html``);
      if (!yes) return;
      await refreshStatus();
      if (v.closed) return;
      if (!stillRunning(key, card)) { flash($("#acTop"), "That job has already finished. Nothing was stopped.", ""); return; }
      st.stopping = true;
      flash(msg, "Stopping…");
      let note = null;
      try {
        if (item.kind === "server") await postJSON("/api/actions/cancel");
        else await postJSON("/api/clients/control", { host: item.host, action: "cancel" });
        note = [item.kind === "server" ? "Stop requested. The job ends within a few seconds." : "Stop requested. The machine stops at its next check-in, within a few seconds.", "ok"];
      } catch (e) {
        if (e.status === 409) { // the server had nothing to stop: look again before saying why
          await refreshStatus();
          note = itemOf(key) ? ["The server could not stop it. It is still running.", "err"] : ["It had already finished.", ""];
        } else note = ["Not stopped: " + why(e), "err"];
      }
      st.stopping = false;
      if (card.isConnected) flash(msg, note[0], note[1]); // the message belongs to this run and goes with its card
      await refreshStatus();
    });
    const control = action => el => {
      const it = state.items.find(i => i.kind === "client" && i.host === el.dataset.host), card = it && cardOf($("#acRun"), it.key), st = it && state.cards.get(it.key);
      if (!card || !st || st.controlling) return;
      const msg = $("[data-msg]", card);
      st.controlling = true;
      return postJSON("/api/clients/control", { host: it.host, action })
        .then(() => flash(msg, action === "pause" ? "Pause requested. It takes effect within a few seconds." : "Resume requested.", "ok"),
          e => flash(msg, "Not done: " + why(e), "err"))
        .then(() => { st.controlling = false; return refreshStatus(); });
    };
    v.act("pause", control("pause"));
    v.act("resume", control("resume"));
    v.act("scroll", el => {
      const key = el.dataset.key, st = state.cards.get(key), card = cardOf($("#acRun"), key), item = itemOf(key);
      if (!st || !card || !item) return;
      st.paused = !st.paused;
      $(".log", card).dataset.paused = st.paused ? "1" : "";
      el.textContent = st.paused ? "Resume scrolling" : "Pause scrolling"; // in place: the button keeps focus
      el.setAttribute("aria-pressed", st.paused ? "true" : "false");
      if (!st.paused) repaintStream(card, item, st);
    });
    v.change("only-changed", el => {
      const key = el.dataset.key, st = state.cards.get(key), card = cardOf($("#acRun"), key), item = itemOf(key);
      if (!st || !card || !item) return;
      st.onlyChanged = el.checked; // the checkbox itself stays in place
      const log = $(".log", card), was = log.dataset.paused;
      log.dataset.paused = ""; // a changed filter repaints at once, even while scrolling is paused
      repaintStream(card, item, st);
      log.dataset.paused = was || "";
    });
    v.act("skip", async el => {
      const job = el.dataset.job, slot = $$("[data-skip-ask]", $("#acWaitRows")).find(x => x.dataset.skipAsk === job), msg = $("#acWaitMsg");
      if (!slot || slot._asking) return;
      slot._asking = true;
      const yes = await askConfirm(slot, { text: jobName(job) + " will not run tonight. It runs again at its next scheduled time.", yes: "Skip tonight", danger: true });
      slot._asking = false;
      if (slot.isConnected) setHTML(slot, html``);
      if (!yes) return;
      try { await postJSON("/api/actions/skip", { job }); flash(msg, jobName(job) + " will not run tonight; it runs at its next scheduled time.", "ok"); }
      catch (e) { flash(msg, e.status === 404 ? "It is no longer waiting (it may have started)." : "Not skipped: " + why(e), "err"); }
      await refreshStatus();
    });
    let starting = false;
    v.act("start", async el => {
      if (starting) return;
      starting = true;
      try {
        const job = el.dataset.job, msg = $("#acActMsg"), name = job === "mirror" ? "Sending machines offsite" : "Checking every storage";
        const refuse = () => {
          const run = runningNow().filter(i => i.kind === "server");
          flash(msg, (run.length ? run[0].words : "Another job") + " is running; this can start when it has finished.", "err");
        };
        if (runningNow().some(i => i.kind === "server")) { refuse(); return; }
        say(msg, "Starting…");
        try { await postJSON("/api/actions/" + job); flash(msg, name + " has started.", "ok"); }
        catch (e) {
          if (e.status === 409) { await refreshStatus(); refuse(); } else flash(msg, "Not started: " + why(e), "err");
        }
        await refreshStatus();
      } finally { starting = false; }
    });
  }

  // ---------- #/activity/:key ----------
  async function renderLog(v) {
    const key = v.params.key;
    const back = html`<p><a href="#/activity">← Back to Activity</a></p>`;
    const load = async () => {
      setHTML(v.el, html`${back}<p class="empty">Loading…</p>`);
      let hist;
      try { hist = (await getJSON("/api/history")) || []; } catch (e) {
        if (v.closed) return;
        setHTML(v.el, html`${back}<p class="msg err">The history could not be read (${why(e)}).</p><div class="actions"><button type="button" class="btn" data-act="retry">Try again</button></div>`);
        return;
      }
      if (v.closed) return;
      const r = hist.find(x => jobKey(x) === key);
      if (!r) { setHTML(v.el, html`${back}<h1 class="title">Job not found</h1><p class="lead">This job is no longer in the history (it keeps the last 200 jobs).</p>`); return; }
      await whenStatus();
      if (v.closed) return;
      const dur = spanOf(r.started_at, r.ended_at) || "—";
      const res = r.message === "cancelled" ? "stopped" : r.ok ? "passed" : "failed";
      const facts = [["Started", okTime(r.started_at) ? fmtWhen(r.started_at) : "—"], ["Took", dur], ["Result", res]];
      if (cnt(r.bytes_added) !== null) facts.push(["Added", fmtBytes(r.bytes_added)]);
      setHTML(v.el, html`${back}<header class="page-head"><div><div class="cap">Job log</div><h1 class="title">${resultWords(r)}</h1></div></header>
        <section class="card"><div class="stats">${facts.map(f => html`<div><div class="stat-num">${f[1]}</div><div class="stat-lbl">${f[0]}</div></div>`)}</div>
          ${r.message && r.message !== "cancelled" ? html`<p class="${r.ok ? "lead" : "msg err"}">${showText(plainMsg(r.message))}</p>` : ""}</section>
        <section class="card"><div class="cap">What it wrote</div>
          ${r.output ? html`<pre class="log">${String(r.output).split("\n").map(showText).join("\n")}</pre>` : html`<p class="empty">This job stored no output.</p>`}</section>`);
    };
    v.act("retry", load);
    await load();
  }
})();
