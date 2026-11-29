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
  const jobKey = r => r.job + "@" + (r.target || "") + "@" + ms(r.started_at);
  const hhmm = t => isZero(t) ? "" : fmtHM(t);
  function whenWords(t) {
    const d = dayDiff(t);
    return d === 0 ? "at " + fmtHM(t) : d === -1 ? "tomorrow at " + fmtHM(t) : "on " + fmtDate(t) + " at " + fmtHM(t);
  }

  // One stream line -> Raw. Lines are "<action>  <path>" (two spaces) from restic's
  // verbose output, "— … —" markers, or plain text of restic's own output.
  function lineHTML(l) {
    const m = /^(new|changed|error|unchanged|unmodified)\s+(.*)$/.exec(l);
    if (m) {
      const cls = m[1] === "new" ? "a-new" : m[1] === "changed" ? "a-changed" : m[1] === "error" ? "a-error" : "a-meta";
      return { meta: cls === "a-meta", r: html`<div><span class="a ${cls}">${m[1]}</span>${m[2]}</div>` };
    }
    if (l.startsWith("—")) return { meta: false, r: html`<div class="a-meta">${l}</div>` };
    return { meta: true, plain: true, r: html`<div>${l}</div>` };
  }
  // paintStream draws one card's stream unless it is paused; it keeps the view
  // at the bottom unless the reader scrolled up.
  function paintStream(box, lines, current, onlyChanged, isBackup) {
    if (box.dataset.paused === "1") return;
    const atBottom = box.scrollHeight - box.scrollTop - box.clientHeight < 40;
    const rows = lines.slice(-MAX_LINES).map(lineHTML).filter(x => !(isBackup && onlyChanged && x.meta)).map(x => x.r);
    (current || []).slice(0, 10).forEach(p => rows.push(html`<div class="reading"><span class="a a-reading">reading</span>${p}</div>`));
    setHTMLIfChanged(box, html`${rows.length ? rows : html`<div class="a-meta">Waiting for the first files…</div>`}`);
    if (atBottom) box.scrollTop = box.scrollHeight;
  }

  // ---------- what a running item says about itself ----------
  function baseOf(item) { return item.kind === "server" ? ((item.view && item.view.name) || item.job || "") : ""; }
  function startedAt(item) { return item.kind === "server" ? (item.view && item.view.started_at) : (item.live && item.live.started_at); }
  function elapsedOf(item) {
    if (item.kind === "client") {
      const p = (item.live && item.live.progress) || {};
      if (known(p.seconds_elapsed) && p.seconds_elapsed > 0) return p.seconds_elapsed;
    }
    const at = startedAt(item), now = S.status && S.status.now ? ms(S.status.now) : Date.now();
    return !isZero(at) && now > ms(at) ? (now - ms(at)) / 1000 : null;
  }
  function startedWhy(item, cfg) {
    const at = startedAt(item);
    if (isZero(at)) return "";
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
      case "verify": return "Restoring one file from a backup to prove it comes back.";
      case "restore": return "Restoring the files you asked for.";
      case "purge": case "delete-version": return "Deleting what you asked to delete.";
    }
    return "";
  }
  const isMachineBackup = item => item.kind === "client" && item.host !== "server-restore" && !(item.live && item.live.kind === "restore");
  function stopText(item) {
    return "Stop " + item.words.replace(" (paused)", "") + "? What was already sent stays where it is, and the next run continues from there.";
  }

  function counters(item) {
    const out = [], v = item.view, L = item.live, p = (L && L.progress) || {}, el = elapsedOf(item);
    out.push({ num: item.percent !== null ? Math.round(item.percent) + "%" : "—",
      lbl: item.secondsLeft ? "about " + fmtDur(item.secondsLeft) + " left" : item.percent !== null ? "time left not known yet" : "progress not known yet" });
    let bytes = null;
    if (item.kind === "client") {
      if (known(p.files_done)) out.push({ num: fmtNum(p.files_done), lbl: p.total_files > 0 ? "of " + fmtNum(p.total_files) + " files read" : "files read" });
      if (known(p.bytes_done)) { bytes = p.bytes_done; out.push({ num: fmtBytes(p.bytes_done), lbl: p.total_bytes > 0 ? "of " + fmtBytes(p.total_bytes) + " read" : "read so far" }); }
    } else if (v) {
      if (v.packs_total > 0) out.push({ num: fmtNum(v.packs_done), lbl: v.unit === "files" ? "of " + fmtNum(v.packs_total) + " files read" : "of " + fmtNum(v.packs_total) + " " + (v.unit || "parts") });
      if (v.bytes_done > 0) { bytes = v.bytes_done; out.push({ num: fmtBytes(v.bytes_done), lbl: v.bytes_total > 0 ? "of " + fmtBytes(v.bytes_total) + " read" : "read so far" }); }
    }
    if (bytes && el > 0) out.push({ num: fmtRate(bytes / el), lbl: "average speed" });
    if (item.kind === "client") {
      const n = known(p.error_count) ? p.error_count : (L.activity || []).filter(l => l.startsWith("error")).length;
      out.push({ num: fmtNum(n), lbl: "files it could not read" });
    } else if (v && v.unit === "files") out.push({ num: fmtNum(v.errors || 0), lbl: "files it could not read" });
    return out;
  }

  function headHTML(item, cfg) {
    const paused = item.kind === "client" && item.live && item.live.paused;
    return html`<div><div class="cap">Running now</div><h1 class="title">${item.words}</h1>
      <p class="lead">${[startedWhy(item, cfg), doesWhat(item)].filter(Boolean).join(" ")}</p></div>
      <div class="actions">${isMachineBackup(item) ? html`<button type="button" class="btn" data-act="${paused ? "resume" : "pause"}" data-host="${item.host}">${paused ? "Resume" : "Pause"}</button>` : ""}
      <button type="button" class="btn danger" data-act="stop" data-key="${item.key}">Stop this backup</button></div>`;
  }
  function statsHTML(item) {
    return html`${counters(item).map(x => html`<div><div class="stat-num">${x.num}</div><div class="stat-lbl">${x.lbl}</div></div>`)}`;
  }
  function toolsHTML(item, st) {
    return html`<div class="cap grow">What it is reading right now</div>
      ${isMachineBackup(item) ? html`<label class="check"><input type="checkbox" data-change="only-changed" data-key="${item.key}"${st.onlyChanged ? raw(" checked") : ""}> Only new and changed files</label>` : ""}
      <button type="button" class="btn small" data-act="scroll" data-key="${item.key}">${st.paused ? "Resume scrolling" : "Pause scrolling"}</button>`;
  }
  function hintHTML(item) {
    if (isMachineBackup(item)) return "Unchanged files are counted but not listed. Switch off “Only new and changed files” to see every line the machine reports. The finished backup appears under History.";
    if (item.kind === "server" && baseOf(item).startsWith("server-backup:")) return "Unchanged files are counted but not listed. The full log stays with this run under History.";
    return "The full log stays with this run under History.";
  }

  function newCard(key) {
    const d = document.createElement("div");
    d.className = "section";
    d.dataset.run = key;
    setHTML(d, html`<header class="page-head run-head"></header>
      <div class="ask"></div><p class="msg" data-msg role="status"></p>
      <section class="card" aria-label="Progress"><div class="run-bar"></div><div class="stats run-stats"></div><p class="hint run-time"></p></section>
      <section class="card" aria-label="Files being read"><div class="card-head run-tools"></div><div class="log" aria-live="off"></div><p class="hint run-hint"></p></section>`);
    return d;
  }
  const cardOf = (box, key) => $$("[data-run]", box).find(e => e.dataset.run === key);

  function repaintStream(el, item, st) {
    const s = item.kind === "client" ? { lines: item.live.activity || [], cur: (item.live.progress || {}).current_files || [] }
      : { lines: (item.view && item.view.tail) || [], cur: (item.view && item.view.current) || [] };
    paintStream($(".log", el), s.lines, s.cur, st.onlyChanged, isMachineBackup(item));
  }

  function paintRunning(v, cfg, state) {
    const box = $("#acRun"), items = runningNow(), keys = new Set(items.map(i => i.key));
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
      if (!el) { el = newCard(item.key); box.appendChild(el); }
      let st = state.cards.get(item.key);
      if (!st) { st = { onlyChanged: true, paused: false }; state.cards.set(item.key, st); }
      const paused = item.kind === "client" && item.live && item.live.paused;
      setHTMLIfChanged($(".run-head", el), headHTML(item, cfg));
      setHTMLIfChanged($(".run-bar", el), bar(item.percent, item.percent === null ? "progress not known" : Math.round(item.percent) + " percent done", "big" + (paused ? " warn" : "")));
      setHTMLIfChanged($(".run-stats", el), statsHTML(item));
      const sec = elapsedOf(item);
      setHTMLIfChanged($(".run-time", el), html`${sec !== null ? "Running for " + fmtDur(sec) + "." : ""}${item.kind === "server" && !item.view ? " This job does not report its progress." : ""}`);
      setHTMLIfChanged($(".run-tools", el), toolsHTML(item, st));
      setHTMLIfChanged($(".run-hint", el), html`${hintHTML(item)}`);
      repaintStream(el, item, st);
    });
  }

  // ---------- waiting ----------
  function paintWaiting() {
    const w = (S.status && S.status.waiting) || [];
    setHTMLIfChanged($("#acWait"), html`<div class="cap">Waiting for this to finish</div>
      <div class="rows">${w.length ? w.map(x => html`<div class="row">${dot("idle")}<span class="grow">${jobWords(x.job, "", "due")}</span>
        <span class="meta">due ${hhmm(x.due)}${isZero(x.since) ? "" : " · waiting since " + hhmm(x.since)}</span>
        <button type="button" class="btn small" data-act="skip" data-job="${x.job}">Skip tonight</button></div>`) : html`<p class="empty">Nothing is waiting.</p>`}</div>
      <p class="hint">The server does one job at a time. A job that has to wait is listed here, so it is never invisible.</p>`);
  }

  // ---------- history ----------
  function historyItems(hist, snaps, st) {
    const week = Date.now() - 7 * 86400000, sets = new Set(Object.values(st.clients || {}).filter(c => c.kind === "server").map(c => c.hostname));
    const items = [];
    (hist || []).forEach(r => {
      if (ms(r.ended_at) < week) return;
      const dur = fmtDur((ms(r.ended_at) - ms(r.started_at)) / 1000);
      const amount = r.bytes_added !== undefined && r.bytes_added !== null ? fmtBytes(r.bytes_added) + " added" : "";
      items.push({ at: r.ended_at, ok: r.ok, cancelled: r.message === "cancelled", words: resultWords(r),
        meta: [fmtHM(r.started_at), dur, amount].filter(Boolean).join(" · "), message: r.ok ? "" : r.message,
        href: link("activity", jobKey(r)), hrefText: "Log" });
    });
    (snaps || []).forEach(s => {
      if (ms(s.time) < week || sets.has(s.hostname)) return;
      items.push({ at: s.time, ok: true, words: s.hostname + " backed up",
        meta: [fmtHM(s.time), s.summary ? plural(s.summary.total_files_processed, "file", "files") : "", s.summary ? fmtBytes(s.summary.data_added) + " new" : ""].filter(Boolean).join(" · "),
        href: link("restore", s.hostname, s.short_id), hrefText: "Browse" });
    });
    Object.entries(st.outcomes || {}).forEach(([h, o]) => {
      if (h.startsWith("server-backup:") || o.ok || isZero(o.at) || ms(o.at) < week) return;
      items.push({ at: o.at, ok: false, words: h + "'s backup failed", meta: fmtHM(o.at), message: o.message, href: link("machines", h), hrefText: "Open" });
    });
    return items.sort((a, b) => ms(b.at) - ms(a.at));
  }
  function dayLabel(t) { const d = dayDiff(t); return d === 0 ? "Today" : d === 1 ? "Yesterday" : fmtDate(t); }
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
    setHTML(v.el, html`<div class="section"><div id="acAsked"></div><div class="section" id="acRun" style="gap:28px"></div>
      <section class="card" id="acWait" aria-label="Waiting"></section>
      <section class="card" id="acActions" aria-label="Start a job"><div class="cap">Start a job now</div>
        <div class="rows">
          <div class="row"><span class="grow"><strong>Send machines offsite now</strong><br><span class="meta">Copies the machines' new backups from this server to every offsite storage, as it does every night.</span></span><button type="button" class="btn pri" data-act="start" data-job="mirror">Send machines offsite now</button></div>
          <div class="row"><span class="grow"><strong>Check every storage now</strong><br><span class="meta">Reads back part of each offsite storage to make sure nothing is damaged.</span></span><button type="button" class="btn" data-act="start" data-job="check">Check every storage now</button></div>
        </div>
        <p class="hint">Only one job runs at a time. If one is running, the button says so and starts nothing. A folder set is started from its own page under Server folders; a machine from its page under Machines.</p>
        <p class="msg" id="acActMsg" role="status"></p></section>
      <section class="card" id="acHist" aria-label="History"></section></div>`);
    let cfg = null, hist = null, histErr = "", snaps = [], snapsErr = "", limit = PAGE, loadedOnce = false;
    const state = { cards: new Map(), items: [] };
    const asked = v.query.get("asked") || "", askedAt = Date.now();
    let askedSeen = false;

    getConfig().then(c => { cfg = c; }, () => {});
    await whenStatus();
    if (v.closed) return;

    const paintAsked = () => {
      if (asked && (S.running || []).some(c => c.host === asked && c.live && c.live.running)) askedSeen = true;
      const el = $("#acAsked");
      if (!asked || askedSeen) { setHTMLIfChanged(el, html``); return; }
      const wait = Date.now() - askedAt < 60000;
      setHTMLIfChanged(el, html`<p class="note">${wait ? html`<strong>Requested: ${asked}.</strong> Waiting for the machine to start.` : html`<strong>${asked} has not started yet.</strong>`}
        A machine whose agent runs all the time starts within a minute and then shows up here; one started by a timer cannot be started from here.${wait ? "" : html` Look at its page under <a href="${link("machines", asked)}">Machines</a>.`}</p>`);
    };
    const paintHist = () => {
      const el = $("#acHist");
      if (histErr && !hist) { setHTMLIfChanged(el, html`<div class="cap">History</div><p class="msg err">The history could not be read (${histErr}).</p><div class="actions"><button type="button" class="btn small" data-act="reload">Try again</button></div>`); return; }
      if (!hist) { setHTMLIfChanged(el, html`<div class="cap">History</div><p class="empty">Loading…</p>`); return; }
      setHTMLIfChanged(el, paintHistory(historyItems(hist, snaps, S.status || {}), snapsErr, limit));
    };
    const loadHist = once(async () => {
      try { hist = (await getJSON("/api/history")) || []; histErr = ""; } catch (e) { histErr = why(e); }
      try { snaps = (await getJSON("/api/snapshots", { timeout: 0 })) || []; snapsErr = ""; } catch (e) { snapsErr = why(e); }
      loadedOnce = true;
      if (!v.closed) paintHist();
    });
    let prevKeys = null;
    const paint = () => {
      if (v.closed) return;
      paintAsked();
      paintRunning(v, cfg, state);
      paintWaiting();
      paintHist();
      const k = state.items.map(i => i.key).join("|");
      if (prevKeys !== null && k !== prevKeys) loadHist(); // something started or finished: refresh the history
      prevKeys = k;
    };
    v.on("status", paint);
    paint();
    loadHist();
    v.every(1500, refreshStatus);
    v.every(30000, loadHist);

    v.act("reload", () => { histErr = ""; hist = null; paintHist(); loadHist(); });
    v.act("older", () => { limit += PAGE; paintHist(); });
    const itemOf = key => state.items.find(i => i.key === key);
    const busy = new Set();
    const guard = (id, fn) => async () => { if (busy.has(id)) return; busy.add(id); try { await fn(); } finally { busy.delete(id); } };
    v.act("stop", el => guard("stop" + el.dataset.key, async () => {
      const key = el.dataset.key, item = itemOf(key), card = cardOf($("#acRun"), key);
      if (!item || !card) return;
      const ask = $(".ask", card), msg = $("[data-msg]", card);
      const yes = await askConfirm(ask, { text: stopText(item), yes: "Stop it", danger: true });
      setHTML(ask, html``);
      if (!yes) return;
      say(msg, "Stopping…");
      try {
        if (item.kind === "server") await postJSON("/api/actions/cancel");
        else await postJSON("/api/clients/control", { host: item.host, action: "cancel" });
        say(msg, item.kind === "server" ? "Stop requested. The job ends within a few seconds." : "Stop requested. The machine stops at its next check-in, within a few seconds.", "ok");
      } catch (e) { say(msg, e.status === 409 ? "It had already finished." : "Not stopped: " + why(e), e.status === 409 ? "" : "err"); }
      await refreshStatus();
    })());
    const control = action => el => guard(action + el.dataset.host, async () => {
      const card = cardOf($("#acRun"), "client:" + el.dataset.host), msg = card && $("[data-msg]", card);
      try { await postJSON("/api/clients/control", { host: el.dataset.host, action }); say(msg, action === "pause" ? "Pause requested. It takes effect within a few seconds." : "Resume requested.", "ok"); }
      catch (e) { say(msg, "Not done: " + why(e), "err"); }
      await refreshStatus();
    })();
    v.act("pause", control("pause"));
    v.act("resume", control("resume"));
    v.act("scroll", el => {
      const key = el.dataset.key, st = state.cards.get(key), card = cardOf($("#acRun"), key), item = itemOf(key);
      if (!st || !card || !item) return;
      st.paused = !st.paused;
      $(".log", card).dataset.paused = st.paused ? "1" : "";
      setHTMLIfChanged($(".run-tools", card), toolsHTML(item, st));
      if (!st.paused) repaintStream(card, item, st);
    });
    v.change("only-changed", el => {
      const key = el.dataset.key, st = state.cards.get(key), card = cardOf($("#acRun"), key), item = itemOf(key);
      if (!st || !card || !item) return;
      st.onlyChanged = el.checked;
      setHTMLIfChanged($(".run-tools", card), toolsHTML(item, st));
      const log = $(".log", card), was = log.dataset.paused;
      log.dataset.paused = ""; // a changed filter repaints at once, even while scrolling is paused
      repaintStream(card, item, st);
      log.dataset.paused = was || "";
    });
    v.act("skip", el => guard("skip" + el.dataset.job, async () => {
      try { await postJSON("/api/actions/skip", { job: el.dataset.job }); say($("#acActMsg"), jobWords(el.dataset.job, "", "due") + " is skipped this time; it runs at its next scheduled time.", "ok"); }
      catch (e) { say($("#acActMsg"), e.status === 404 ? "It is no longer waiting (it may have started)." : "Not skipped: " + why(e), "err"); }
      await refreshStatus();
    })());
    v.act("start", el => guard("start", async () => {
      const job = el.dataset.job, msg = $("#acActMsg"), name = job === "mirror" ? "Sending machines offsite" : "Checking every storage";
      const run = runningNow().filter(i => i.kind === "server");
      if (run.length) { say(msg, "Not started: another job is running (" + run[0].words + "). Try again when it has finished; it is shown at the top of this page.", "err"); return; }
      say(msg, "Starting…");
      try { await postJSON("/api/actions/" + job); say(msg, name + " has started.", "ok"); }
      catch (e) { say(msg, e.status === 409 ? "Not started: another job is running (" + e.message + "). Try again when it has finished." : "Not started: " + why(e), "err"); }
      await refreshStatus();
    })());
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
      const dur = fmtDur((ms(r.ended_at) - ms(r.started_at)) / 1000);
      const res = r.message === "cancelled" ? "stopped" : r.ok ? "passed" : "failed";
      const facts = [["Started", fmtWhen(r.started_at)], ["Took", dur], ["Result", res]];
      if (r.bytes_added !== undefined && r.bytes_added !== null) facts.push(["Added", fmtBytes(r.bytes_added)]);
      setHTML(v.el, html`${back}<header class="page-head"><div><div class="cap">Job log</div><h1 class="title">${resultWords(r)}</h1></div></header>
        <section class="card"><div class="stats">${facts.map(f => html`<div><div class="stat-num">${f[1]}</div><div class="stat-lbl">${f[0]}</div></div>`)}</div>
          ${r.message ? html`<p class="${r.ok ? "lead" : "msg err"}">${r.message}</p>` : ""}</section>
        <section class="card"><div class="cap">What it wrote</div>
          ${r.output ? html`<pre class="log">${r.output}</pre>` : html`<p class="empty">This job stored no output.</p>`}</section>`);
    };
    v.act("retry", load);
    await load();
  }
})();
