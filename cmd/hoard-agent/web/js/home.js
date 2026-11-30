"use strict";
// home.js: This machine. One sentence about the last backup, where it goes and
// when the next one is, the buttons that start a backup, the live view of a run
// (progress, counters, the stream of file paths, pause and stop), the last
// result with its error in full, and what is backed up. Paths, host names and
// error texts reach the page only through showText and html`` or textContent.
(function () {
  route("/", renderHome);

  const MAX_LINES = 300; // lines kept in the page for the stream
  const known = n => typeof n === "number" && isFinite(n);
  const cnt = n => known(n) && n >= 0 ? n : null; // a count, size or duration that can be shown
  const okTime = t => !isZero(t) && isFinite(ms(t));
  const spanOf = (a, b) => okTime(a) && okTime(b) && ms(b) >= ms(a) ? fmtDur((ms(b) - ms(a)) / 1000) : "";
  const T = showText;

  // ---------- where backups go ----------
  function serverWords(cfg) {
    const a = ((cfg && cfg.repository) || "").replace(/^rest:/, "");
    let host = "";
    try { host = new URL(a).host; } catch (e) { host = ""; }
    return host || a;
  }

  // ---------- what a backup says about itself ----------
  // The newest backup of this machine that ran in this agent's lifetime, not a restore.
  function sessionBackup(st) {
    const lr = st.last_run;
    return lr && okTime(lr.started_at) && lr.kind !== "restore" ? lr : null;
  }
  function sessionRestore(st) {
    const lr = st.last_run;
    return lr && okTime(lr.started_at) && lr.kind === "restore" ? lr : null;
  }
  const stopped = lr => !!lr && !lr.ok && lr.message === "cancelled";
  // Headline: one sentence, then the state its dot shows.
  function headline(st) {
    const live = st.live || {}, lr = sessionBackup(st), newest = B.list && B.list[0];
    if (live.running) return live.kind === "restore" ? { text: "Restoring files now", dot: "run" } : { text: live.paused ? "Backing up now (paused)" : "Backing up now", dot: "run" };
    if (lr && !lr.ok && !stopped(lr) && (!newest || ms(lr.ended_at) > ms(newest.time))) return { text: "The last backup failed", dot: "bad" };
    const times = [newest && newest.time, lr && lr.ok && lr.ended_at].filter(okTime);
    if (times.length) {
      const t = times.sort((a, b) => ms(b) - ms(a))[0];
      return { text: "Backed up " + fmtAgo(t), dot: Date.now() - ms(t) > 2 * 86400000 ? "warn" : "ok" };
    }
    if (B.list) return { text: "No backup yet", dot: "warn" };
    if (B.err) return { text: "The last backup is not known", dot: "idle" };
    return { text: "Looking for the last backup…", dot: "idle" };
  }
  function leadText(st) {
    const cfg = st.config || {}, live = st.live || {}, out = [];
    const where = serverWords(cfg);
    out.push(where ? html`Backups go to <span class="mono">${T(where)}</span>.` : html`No server address is set yet. <a href="#/settings">Set it in Settings</a>.`);
    if (Array.isArray(st.offsite_storages)) {
      const mine = new Set([...(st.offsite_server || []), ...(cfg.offsite || [])]);
      const l = st.offsite_storages.filter(o => mine.has(o.id)).map(o => o.label);
      out.push(l.length ? html`A copy also goes offsite to ${T(l.length > 1 ? l.slice(0, -1).join(", ") + " and " + l[l.length - 1] : l[0])}.` : "No offsite copy is set for this machine.");
    }
    if (B.err && !live.running) out.push("The agent could not read the backups from the server when it last asked. The reason is shown under Restore files.");
    else if (B.at && !live.running) out.push("The list of backups was last read from the server " + fmtAgo(new Date(B.at).toISOString()) + ".");
    else if (live.running) out.push("A backup is sending data to it now.");
    if (st.next_run && okTime(st.next_run)) out.push("Next backup: " + fmtWhen(st.next_run) + ".");
    else out.push("No schedule is set, so a backup runs only when you start one.");
    if (live.running && live.paused) out.push("The backup is paused; it continues when you resume it.");
    return html`${out.map((x, i) => html`${i ? " " : ""}${x}`)}`;
  }

  // restic reports some errors as a JSON line ({"message_type":"exit_error","message":"Fatal: ..."}), usually after
  // a prefix. Returns the human message of such text, or "" when the text is not that.
  function resticMessage(text) {
    const s = String(text || ""), i = s.indexOf("{");
    if (i < 0) return "";
    try { const j = JSON.parse(s.slice(i)); return j && typeof j.message === "string" ? j.message : ""; } catch (e) { return ""; }
  }
  // Why a backup failed, in words: the likely cause and the next step. The error text itself is shown too.
  function whyFailed(msg) {
    const m = String(msg || "").toLowerCase();
    let cause = "The backup program stopped with the error shown below.";
    if (/connection refused|no such host|dial|timeout|timed out|unreachable|network is/.test(m)) cause = "The server could not be reached. It may be off, or this machine may have no network.";
    else if (/password/.test(m)) cause = "The backup password was refused or could not be read.";
    else if (/no paths|no folders|nothing to back up/.test(m)) cause = "No folders are chosen to back up.";
    else if (/locked/.test(m)) cause = "The storage on the server is locked, usually by another job that is still running or that crashed.";
    else if (/no space|disk full/.test(m)) cause = "A disk is full.";
    return cause;
  }

  // ---------- the live view ----------
  function lineHTML(l) {
    l = String(l);
    // the action is the leading word only; the rest (a path with \\r, U+2028 ... in it) is never matched
    const w = ["new", "changed", "error", "unchanged", "unmodified"].find(a => l.startsWith(a + " "));
    if (w) {
      const cls = w === "new" ? "a-new" : w === "changed" ? "a-changed" : w === "error" ? "a-error" : "a-meta";
      return { meta: cls === "a-meta", r: html`<div><span class="a ${cls}">${w}</span>${T(l.slice(w.length).replace(/^ +/, ""))}</div>` };
    }
    if (l.startsWith("—")) return { meta: false, r: html`<div class="a-meta">${T(l)}</div>` };
    return { meta: true, r: html`<div>${T(l)}</div>` };
  }
  function selecting(box) {
    const g = window.getSelection && window.getSelection();
    return !!g && !g.isCollapsed && (box.contains(g.anchorNode) || box.contains(g.focusNode));
  }
  // Draws the stream unless it is paused; keeps the view at the bottom unless the reader scrolled up.
  function paintStream(box, lines, current, onlyChanged, isBackup) {
    if (box.dataset.paused === "1") return false;
    if (selecting(box)) return true;
    const atBottom = box.scrollHeight - box.scrollTop - box.clientHeight < 40;
    const rows = lines.slice(-MAX_LINES).map(lineHTML).filter(x => !(isBackup && onlyChanged && x.meta)).map(x => x.r);
    (current || []).slice(0, 10).forEach(p => rows.push(html`<div class="reading"><span class="a a-reading">reading</span>${T(p)}</div>`));
    setHTMLIfChanged(box, html`${rows.length ? rows : html`<div class="a-meta">Waiting for the first files…</div>`}`);
    if (atBottom) box.scrollTop = box.scrollHeight;
    return false;
  }
  function elapsedOf(live) {
    const p = live.progress || {};
    if (known(p.seconds_elapsed) && p.seconds_elapsed > 0) return p.seconds_elapsed;
    return okTime(live.started_at) && S.status && okTime(S.status.now) && ms(S.status.now) > ms(live.started_at) ? (ms(S.status.now) - ms(live.started_at)) / 1000 : null;
  }
  function counters(live) {
    const out = [], p = live.progress || {}, el = elapsedOf(live);
    const pct = known(p.percent_done) ? Math.max(0, Math.min(100, p.percent_done * 100)) : null;
    const left = cnt(p.seconds_remaining) > 0 ? p.seconds_remaining : null;
    out.push({ num: pct !== null ? Math.round(pct) + "%" : "—", lbl: left ? "about " + fmtDur(left) + " left" : pct !== null ? "time left not known yet" : "progress not known yet" });
    if (cnt(p.files_done) !== null) out.push({ num: fmtNum(p.files_done), lbl: cnt(p.total_files) > 0 ? "of " + fmtNum(p.total_files) + " files read" : "files read" });
    if (cnt(p.bytes_done) !== null) out.push({ num: fmtBytes(p.bytes_done), lbl: cnt(p.total_bytes) > 0 ? "of " + fmtBytes(p.total_bytes) + " read" : "read so far" });
    if (cnt(p.bytes_done) > 0 && known(el) && el >= 5) out.push({ num: fmtRate(Math.round(p.bytes_done / el)), lbl: "average speed" }); // a few seconds of data first
    if (cnt(p.error_count) !== null) out.push({ num: fmtNum(p.error_count), lbl: "files it could not read" });
    else out.push({ num: fmtNum((live.activity || []).filter(l => String(l).startsWith("error ")).length), lbl: "files it could not read (at least)" });
    return { list: out, pct, el };
  }
  const isBackupRun = live => live.kind !== "restore";
  function newRun() {
    const d = document.createElement("div");
    d.className = "section";
    setHTML(d, html`<div class="ask"></div><p class="msg" data-msg role="status"></p>
      <section class="card" aria-label="Progress"><div class="card-head run-head"></div><div class="run-bar"></div><div class="stats run-stats"></div><p class="hint run-time"></p></section>
      <section class="card" aria-label="Files being read"><div class="card-head run-tools"></div><div class="log" aria-live="off"></div><p class="hint"><span class="run-hint"></span> <span class="run-sel"></span></p></section>`);
    return d;
  }

  // ---------- the page ----------
  async function renderHome(v) {
    setHTML(v.el, html`<header class="page-head"><div id="hHead"></div></header>
      <p class="msg" id="hMsg" role="status"></p>
      <div class="section" id="hRun"></div>
      <section class="card" id="hActions" aria-label="Start a backup"></section>
      <section class="card" id="hLast" aria-label="Last backup"></section>
      <section class="card" id="hWhat" aria-label="What is backed up"></section>`);
    await whenStatus();
    if (v.closed) return;
    const run = { el: null, onlyChanged: true, scrollPaused: false, asking: false, controlling: false, wasPaused: false, tools: false };
    let starting = false, keepOpen = false, wasRunning = isRunning();

    function paintHead(st) {
      const h = headline(st);
      setHTMLIfChanged($("#hHead"), html`<h1 class="headline">${dot(h.dot)}${h.text}</h1><p class="lead">${leadText(st)}</p>`);
    }

    function paintRun(st) {
      const box = $("#hRun"), live = st.live || {};
      if (!live.running) {
        if (run.el) { run.el.remove(); run.el = null; run.tools = false; run.scrollPaused = false; run.onlyChanged = true; }
        return;
      }
      if (!run.el) { run.el = newRun(); box.appendChild(run.el); say($("#hMsg"), ""); }
      const el = run.el, c = counters(live), backup = isBackupRun(live);
      const paused = !!live.paused;
      if (paused !== run.wasPaused) { run.wasPaused = paused; say($("[data-msg]", el), ""); }
      setHTMLIfChanged($(".run-head", el), html`<div><div class="cap">${backup ? "Backing up now" : "Restoring files now"}</div><h2>${paused ? "Paused" : backup ? "Sending what changed to the server" : "Writing the files you asked for"}</h2></div>
        <div class="actions">${backup ? html`<button type="button" class="btn" data-act="${paused ? "resume" : "pause"}">${paused ? "Resume" : "Pause"}</button>` : ""}
        <button type="button" class="btn danger" data-act="stop">${backup ? "Stop this backup" : "Stop this restore"}</button></div>`);
      setHTMLIfChanged($(".run-bar", el), bar(c.pct, c.pct === null ? "progress not known" : Math.round(c.pct) + " percent done", "big" + (paused ? " warn" : "")));
      setHTMLIfChanged($(".run-stats", el), html`${c.list.map(x => html`<div><div class="stat-num">${x.num}</div><div class="stat-lbl">${x.lbl}</div></div>`)}`);
      setHTMLIfChanged($(".run-time", el), html`${c.el !== null ? "Running for " + fmtDur(c.el) + "." : ""}`);
      if (!run.tools) {
        run.tools = true; // drawn once: the controls keep keyboard focus
        setHTML($(".run-tools", el), html`<div class="cap grow">What it is reading right now</div>
          ${backup ? html`<label class="check"><input type="checkbox" data-change="only-changed" checked> Only new and changed files</label>` : ""}
          <button type="button" class="btn small" data-act="scroll" aria-pressed="false">Pause scrolling</button>`);
      }
      setHTMLIfChanged($(".run-hint", el), html`${backup ? "Unchanged files are counted but not listed. Switch off “Only new and changed files” to see every line the backup reports. The result appears under Last backup when it is done." : "The result appears under Last backup when it is done."}`);
      repaintStream(st);
    }
    function repaintStream(st) {
      if (!run.el) return;
      const live = (st || S.status).live || {};
      const sel = paintStream($(".log", run.el), live.activity || [], (live.progress || {}).current_files || [], run.onlyChanged, isBackupRun(live));
      const note = $(".run-sel", run.el);
      if (note) note.textContent = sel ? "Paused while you select text." : "";
    }

    function paintActions(st) {
      const live = st.live || {}, cfg = st.effective || st.config || {};
      const noFolders = !(cfg.paths || []).length;
      const busy = !!live.running;
      const lr = sessionBackup(st), failed = !!lr && !lr.ok && !stopped(lr) && !busy;
      setHTMLIfChanged($("#hActions"), html`<div class="cap">Start a backup</div>
        <div class="actions"><button type="button" class="btn pri" data-act="backup"${busy ? raw(" disabled") : ""}>Back up now</button>
          <button type="button" class="btn" data-act="keep"${busy ? raw(" disabled") : ""}>Back up now and keep this one</button></div>
        ${busy ? html`<p class="wait">A ${live.kind === "restore" ? "restore" : "backup"} is running, so a new backup cannot start. You can start one when it has finished.</p>` : ""}
        <p class="hint">Keeping means the server's automatic clean-up will not remove this backup, even when older backups are removed. It stays until you release it on the server's dashboard.</p>
        ${noFolders && !busy ? html`<p class="wait">No folders are chosen yet, so a backup would have nothing to save. <a href="#/settings">Choose folders in Settings</a>.</p>` : ""}
        ${failed ? html`<p class="hint">The last backup failed. Pressing Back up now tries it again.</p>` : ""}
        <div id="hAsk"></div>`);
      if (keepOpen) showKeepForm();
    }

    function showKeepForm() {
      const ask = $("#hAsk");
      if (!ask || $("#hNote")) return;
      setHTML(ask, html`<div class="note kept-form"><label class="field">Why keep it? (optional, shown with the backup on the server)<input id="hNote" data-enter="keep-go" autocomplete="off" spellcheck="false" placeholder="before the big cleanup"></label>
        <div class="actions"><button type="button" class="btn pri" data-act="keep-go">Back up and keep</button><button type="button" class="btn" data-act="keep-no">Cancel</button></div></div>`);
      $("#hNote").focus();
    }

    function paintLast(st) {
      const lr = sessionBackup(st), rs = sessionRestore(st), live = st.live || {}, newest = B.list && B.list[0];
      const parts = [];
      if (lr) {
        const sm = lr.summary || {}, warns = lr.warnings || sm.warnings || [], nWarn = cnt(sm.warning_count) || warns.length;
        const state = stopped(lr) ? { d: "warn", w: "Stopped before it finished" } : !lr.ok ? { d: "bad", w: "Failed" } : nWarn ? { d: "warn", w: "Finished, but some files could not be read" } : { d: "ok", w: "Finished without problems" };
        const facts = [["Finished", okTime(lr.ended_at) ? fmtWhen(lr.ended_at) : "—"], ["Took", spanOf(lr.started_at, lr.ended_at) || "—"]];
        if (lr.ok) {
          if (cnt(sm.total_files_processed) !== null) facts.push(["Files", fmtNum(sm.total_files_processed)]);
          if (cnt(sm.total_bytes_processed) !== null) facts.push(["Size", fmtBytes(sm.total_bytes_processed)]);
          if (cnt(sm.files_new) !== null) facts.push(["New files", fmtNum(sm.files_new)]);
          if (cnt(sm.data_added_packed) !== null) facts.push(["New data stored", fmtBytes(sm.data_added_packed)]);
        }
        parts.push(html`<div class="card-head"><h2>Last backup</h2><span class="chip">${dot(state.d)} ${state.w}</span></div>
          <div class="stats">${facts.map(f => html`<div><div class="stat-num">${f[1]}</div><div class="stat-lbl">${f[0]}</div></div>`)}</div>
          ${!lr.ok && !stopped(lr) ? html`<div class="attention bad"><h2>What happened</h2><p>${whyFailed(lr.message)}</p><p>The error it reported:</p><pre class="errbox">${T(resticMessage(lr.message) || lr.message || "no error text")}</pre>
            ${resticMessage(lr.message) ? html`<details class="warns"><summary>The raw error text</summary><pre class="log">${T(lr.message)}</pre></details>` : ""}
            <p>Next step: make sure the server is on and the address under <a href="#/settings">Settings</a> is right, then press Back up now to try again. If it keeps failing, look at the server's Activity page.</p></div>` : ""}
          ${stopped(lr) ? html`<p class="hint">You stopped this backup. What was already sent stays on the server; the next backup continues from there.</p>` : ""}
          ${nWarn ? html`<details class="warns"><summary>${plural(nWarn, "file", "files")} could not be read (changing or unreadable during the backup)</summary><pre class="log">${warns.map(T).join("\n")}</pre></details>` : ""}`);
      } else if (newest) {
        const sm = newest.summary;
        parts.push(html`<div class="card-head"><h2>Last backup</h2><span class="chip">${dot("ok")} Finished</span></div>
          <div class="stats"><div><div class="stat-num">${fmtWhen(newest.time)}</div><div class="stat-lbl">Made</div></div>
          ${sm ? html`<div><div class="stat-num">${fmtNum(sm.total_files_processed)}</div><div class="stat-lbl">Files</div></div><div><div class="stat-num">${fmtBytes(sm.total_bytes_processed)}</div><div class="stat-lbl">Size</div></div>` : ""}</div>
          <p class="hint">This is the newest backup on the server. This agent has not run one since it started, so there is no more detail.</p>`);
      } else if (B.list) {
        parts.push(html`<h2>Last backup</h2><p class="empty">There is no backup of this machine on the server yet. Press Back up now to make the first one.</p>`);
      } else if (B.err && !live.running) {
        parts.push(html`<h2>Last backup</h2><p class="msg err">The list of backups could not be read: ${T(B.err)}. The server may be off or unreachable; this does not mean there is no backup. Check the address under <a href="#/settings">Settings</a>.</p><div class="actions"><button type="button" class="btn small" data-act="reload">Try again</button></div>`);
      } else {
        parts.push(html`<h2>Last backup</h2><p class="empty">${live.running ? "The list of backups is read when this backup is done." : "Loading…"}</p>`);
      }
      if (rs) {
        parts.push(html`<div class="cap">Last restore</div><p>${rs.ok ? "Finished " + fmtWhen(rs.ended_at) + ": " : stopped(rs) ? "Stopped " + fmtWhen(rs.ended_at) + "." : "Failed " + fmtWhen(rs.ended_at) + ": "}${rs.message && !stopped(rs) ? html`<span class="mono">${T(rs.message)}</span>` : ""}</p>`);
      }
      setHTMLIfChanged($("#hLast"), html`${parts}`);
    }

    function paintWhat(st) {
      const cfg = st.effective || st.config || {}, mg = st.config && st.config.remote_management && st.config.managed;
      const req = new Set((mg && mg.paths) || []);
      const paths = cfg.paths || [], ex = cfg.excludes || [];
      const rules = [];
      if (cfg.exclude_caches) rules.push("folders marked as caches");
      if (cfg.exclude_larger_than) rules.push("files larger than " + T(cfg.exclude_larger_than));
      if ((cfg.exclude_if_present || []).length) rules.push("folders containing " + listWords(cfg.exclude_if_present.map(T)));
      const ignored = st.ignored_excludes || [];
      setHTMLIfChanged($("#hWhat"), html`<div class="card-head"><h2>What is backed up</h2><a href="#/settings">Change in Settings</a></div>
        ${paths.length ? html`<div class="list">${paths.map(p => html`<div class="mono">${T(p)}${req.has(p) ? html` <span class="chip">chosen on the server</span>` : ""}</div>`)}</div>` : html`<p class="empty">No folders are chosen.</p>`}
        <p class="hint">${ex.length ? "Files and folders matching " + plural(ex.length, "skip rule", "skip rules") + " are left out: " : "No skip rules are set."}${ex.slice(0, 6).map(T).join(", ")}${ex.length > 6 ? " and " + (ex.length - 6) + " more" : ""}${rules.length ? ". Also left out: " + rules.join(", ") : ""}.</p>
        ${ignored.length ? html`<p class="wait">Some of your own skip rules are not used, because they could reach a folder the server requires: <span class="mono">${ignored.map(T).join(", ")}</span>. See Settings.</p>` : ""}
        <div class="note"><strong>Not covered:</strong> everything outside the folders above is not backed up, and neither is anything a skip rule leaves out.</div>`);
    }

    function paint() {
      if (v.closed || !S.status) return;
      const st = S.status;
      paintHead(st); paintRun(st); paintActions(st); paintLast(st); paintWhat(st);
      const r = isRunning();
      if (wasRunning && !r) loadBackups();
      wasRunning = r;
    }
    v.on("status", paint);
    v.on("backups", paint);
    paint();
    if (!isRunning()) loadBackups();
    v.every(60000, () => isRunning() ? undefined : loadBackups());

    // ----- starting -----
    async function startBackup(pin) {
      if (starting) return;
      starting = true;
      const m = $("#hMsg");
      say(m, "Starting the backup…");
      try {
        await postJSON("/api/backup", typeof pin === "string" ? { pin } : {});
        say(m, "The agent accepted the backup. It appears below within a few seconds.", "ok");
        keepOpen = false;
      } catch (e) { say(m, failText(e, "The backup was not started"), "err"); }
      starting = false;
      await refreshStatus();
    }
    v.act("backup", () => startBackup());
    v.act("reload", async () => { await loadBackups(); });
    v.act("keep", () => { keepOpen = true; showKeepForm(); });
    v.act("keep-no", () => { keepOpen = false; setHTML($("#hAsk"), html``); });
    const keepGo = () => { const note = ($("#hNote") || {}).value || ""; return startBackup(note.trim() || "kept from this machine's page"); };
    v.act("keep-go", keepGo);
    v.enter("keep-go", keepGo);

    // ----- controlling a run -----
    v.act("stop", async () => {
      if (run.asking || !run.el) return;
      const el = run.el, ask = $(".ask", el), m = $("[data-msg]", el), live = (S.status || {}).live || {};
      run.asking = true;
      const backup = isBackupRun(live);
      const yes = await askConfirm(ask, { text: backup ? "Stop this backup? What was already sent stays on the server; the next backup continues from there." : "Stop this restore? It stops where it is; the files already written stay.", yes: "Stop it", danger: true });
      run.asking = false;
      if (el.isConnected) setHTML(ask, html``);
      if (!yes) return;
      await refreshStatus();
      if (v.closed) return;
      if (!isRunning()) { flash($("#hMsg"), "That run has already finished. Nothing was stopped.", ""); return; }
      flash(m, "Stopping…");
      try { await postJSON("/api/backup/cancel"); flash(m, "Stop requested. It ends within a few seconds.", "ok"); } catch (e) { flash(m, "Not stopped: " + T(e.message), "err"); }
      await refreshStatus();
    });
    const control = action => async () => {
      if (run.controlling || !run.el) return;
      run.controlling = true;
      const m = $("[data-msg]", run.el);
      let res = ["Not done", "err"];
      try { await postJSON("/api/backup/" + action); res = [action === "pause" ? "Paused." : "Resumed.", "ok"]; } catch (e) { res = ["Not done: " + T(e.message), "err"]; }
      run.controlling = false;
      await refreshStatus(); // the repaint clears the message of the old state, so the answer is shown after it
      if (!v.closed && run.el) flash($("[data-msg]", run.el), res[0], res[1]);
    };
    v.act("pause", control("pause"));
    v.act("resume", control("resume"));
    v.act("scroll", btn => {
      if (!run.el) return;
      run.scrollPaused = !run.scrollPaused;
      $(".log", run.el).dataset.paused = run.scrollPaused ? "1" : "";
      btn.textContent = run.scrollPaused ? "Resume scrolling" : "Pause scrolling"; // in place: the button keeps focus
      btn.setAttribute("aria-pressed", run.scrollPaused ? "true" : "false");
      if (!run.scrollPaused) repaintStream();
    });
    v.change("only-changed", el => {
      if (!run.el) return;
      run.onlyChanged = el.checked;
      const log = $(".log", run.el), was = log.dataset.paused;
      log.dataset.paused = ""; // a changed filter repaints at once, even while scrolling is paused
      repaintStream();
      log.dataset.paused = was || "";
    });
  }
})();
