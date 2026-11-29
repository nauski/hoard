"use strict";
// machines.js: the Machines list, one machine's page and the enrol flow.
// Follows Machines.dc.html. Looking happens in the cards; each card opens its
// own editor in place. Everything the 0.36 Manage and Offsite dialogs did is
// here.
(function () {
  route("/machines", renderList);
  route("/machines/~new", renderEnrol);
  route("/machines/:host", renderMachine);

  function side(st, current) {
    const items = sources(st).machines.map(c => ({
      href: link("machines", c.hostname), text: c.hostname, state: sourceState(c, st).state,
      meta: isZero(c.last_snapshot) ? "no backup" : fmtAgo(c.last_snapshot, true), current: c.hostname === current }));
    return sideList("Machines", items, { href: "#/machines/~new", text: "+ Add a machine" });
  }

  function sentence(c, cfgNow, hostSnaps) {
    const s = [];
    const where = (c.offsite || []).map(storageLabel);
    if (c.busy) s.push("Backing up now.");
    if (isZero(c.last_snapshot)) s.push("No backup has finished yet.");
    else if (c.stale) s.push("Overdue: the last backup was " + fmtAgo(c.last_snapshot) + ".");
    else s.push("Backed up " + fmtAgo(c.last_snapshot) + ".");
    if (!where.length) s.push("Not offsite: no storage is chosen for this machine.");
    else if (isZero(c.last_snapshot)) s.push("Nothing to copy to " + listWords(where) + " yet.");
    else {
      s.push("Its backups are kept on this server and go to " + listWords(where) + ".");
      // not offsite until a copy made after the newest backup exists (rule in health.js)
      c.offsite.forEach(id => { const w = Health.copyWords(c, id, S.status, cfgNow, Date.now(), hostSnaps); if (w) s.push(w); });
    }
    return s.join(" ");
  }

  // ---------- list ----------
  async function renderList(v) {
    setHTML(v.el, html`<p class="empty">Loading…</p>`);
    const st = await whenStatus();
    if (v.closed) return;
    const paint = () => {
      const st = S.status, rows = sources(st).machines;
      const shared = rows.filter(c => !c.own_repo && !isZero(c.last_snapshot)).map(c => c.hostname);
      setHTMLIfChanged(v.el, html`
        <header class="page-head"><div><h1 class="title">Machines</h1>
          <p class="lead">Every machine that backs up to this server. Folders of this server itself are under <a href="#/folders">Server folders</a>.</p></div>
          <div class="actions"><a class="btn pri" href="#/machines/~new">Add a machine</a></div></header>
        <section class="card"><div class="rows">
          ${rows.length ? rows.map(c => {
            const s = sourceState(c, st);
            return html`<a class="row" href="${link("machines", c.hostname)}">${dot(s.state)}<span class="grow"><strong>${c.hostname}</strong><br><span class="meta">${s.why ? s.why.charAt(0).toUpperCase() + s.why.slice(1) + ". " : ""}${isZero(c.last_snapshot) ? (s.why === "no backup yet" ? "" : "No backup yet.") : "Backed up " + fmtAgo(c.last_snapshot) + "."}</span></span><span class="meta">${(c.offsite || []).length ? "offsite: " + (c.offsite || []).map(storageLabel).join(", ") : "not offsite"}</span></a>`;
          }) : html`<p class="empty">No machine backs up here yet. <a href="#/machines/~new">Add the first one</a>.</p>`}
        </div></section>
        <p class="note">${st.private_repos
          ? html`Every machine enrolled since private storage areas were turned on has its own login; other machines cannot read its backups.${shared.length ? html` Still on the shared area (enrol them again): ${shared.join(", ")}.` : ""}`
          : html`All machines share one storage area and password. Set <span class="mono">HOARD_REST_PRIVATE=true</span> on the server to give each machine its own.`}</p>`);
    };
    v.on("status", paint);
    paint();
  }

  // ---------- one machine ----------
  async function renderMachine(v) {
    const host = v.params.host;
    setHTML(v.el, html`<p class="empty">Loading…</p>`);
    await whenStatus();
    if (v.closed) return;
    if (!(S.status.clients || {})[host] || S.status.clients[host].kind === "server") {
      setHTML(v.el, html`<div class="split">${side(S.status, host)}<div class="page"><h1 class="title">${host}</h1>
        <p class="lead">No machine called ${host} is known here. <a href="#/machines">Back to the machines</a>.</p></div></div>`);
      return;
    }
    setHTML(v.el, html`<div class="split"><div id="mSide"></div><div class="page">
      <header class="page-head" id="mHead"></header>
      <div class="section" id="mAttention"></div>
      <div class="cards"><section class="card" id="mWhen" aria-label="When"></section><section class="card" id="mWhere" aria-label="Where it goes"></section></div>
      <section class="card" id="mWhat" aria-label="What is backed up"></section>
      <section class="card" id="mRecent" aria-label="Recent backups"><div class="cap">Recent backups</div><div id="mSnaps"></div><div id="mKeep"></div></section>
      <p class="msg" id="mMsg"></p></div></div>`);

    // Page data. cc: /api/clients/config; cfg: /api/config (both quick, loaded together);
    // snaps: this host's backups, listed by the server with restic (slow, loaded on its own).
    let cc = null, cfg = null, loadError = "", settingsLoading = true;
    let snaps = null, snapsState = "loading", snapsError = "";
    let backupNote = null, pending = null;
    const hostSnaps = () => snapsState === "ok" && snaps ? { [host]: snaps.map(x => x.time) } : undefined;
    const ac = new AbortController(); // the long listing stops when the page is left
    v.cleanups.push(() => ac.abort());
    const row = () => S.status.clients[host] || { hostname: host };
    const settings = () => (cc && (cc.desired || (cc.info && cc.info.settings))) || null;
    const ready = () => !!(cc && cfg);
    const seen = () => !!(cc && cc.info && !isZero(cc.info.seen_at));
    const curSched = () => (settings() || {}).schedule || row().schedule || ""; // shown, prefilled and compared: one value

    const settle = p => p.then(r => ({ r }), e => ({ e }));
    async function loadSettings() {
      const [a, b] = await Promise.all([settle(getJSON(qs("/api/clients/config", { host }), { signal: ac.signal })), settle(getConfig())]);
      cc = a.e ? null : a.r;
      cfg = b.e ? null : b.r;
      loadError = (a.e || b.e) ? ((a.e || b.e).message || "no reason given") : "";
      settingsLoading = false;
    }
    async function loadSnaps() {
      snapsState = "loading";
      paintSnaps();
      try {
        snaps = ((await getJSON(qs("/api/snapshots", { host }), { timeout: 0, signal: ac.signal })) || []).filter(s => s.hostname === host).sort((a, b) => ms(b.time) - ms(a.time));
        snapsState = "ok";
      } catch (e) { snaps = null; snapsState = "error"; snapsError = e.message || "no reason given"; }
      paintSnaps();
      if (v.closed) return;
      paintLive(); // the sentence and the card below say whether the newest backup is covered by a copy
      if (ready() && !$("#mWhere .form")) setHTMLIfChanged($("#mWhere"), whereView());
    }
    const failView = title => html`${title ? html`<div class="cap">${title}</div>` : ""}<p class="msg err">The settings did not load: ${loadError}. Try again.</p><button class="btn" data-act="reload-settings">Try again</button>`;
    const loadingView = title => html`${title ? html`<div class="cap">${title}</div>` : ""}<p class="empty">Loading…</p>`;
    function paintLive() {
      if (v.closed) return;
      const c = row();
      setHTMLIfChanged($("#mSide"), side(S.status, host));
      setHTMLIfChanged($("#mHead"), html`<div><h1 class="title">${host}</h1><p class="lead">${sentence(c, cfg, hostSnaps())}</p>${backupNoteView()}</div>
        <div class="actions"><button class="btn pri" data-act="backup">Back up now</button><a class="btn" href="${link("restore", host)}">Restore files</a></div>`);
      setHTMLIfChanged($("#mAttention"), html`${attention(c)}`);
    }
    function paintCards() {
      if (v.closed) return;
      const ids = [["#mWhen", "When"], ["#mWhere", "Where it goes"], ["#mWhat", "What is backed up"], ["#mKeep", ""]];
      if (settingsLoading) { ids.forEach(([id, t]) => setHTML($(id), loadingView(t))); return; }
      if (!ready()) { ids.forEach(([id, t]) => setHTML($(id), failView(t))); return; }
      say($("#offMsg"), "");
      setHTML($("#mWhen"), whenView());
      setHTML($("#mWhere"), whereView());
      setHTML($("#mWhat"), whatView());
      setHTML($("#mKeep"), keepView());
    }
    function paintSnaps() { if (!v.closed) setHTMLIfChanged($("#mSnaps"), snapsView()); }
    async function reload(msgText) { // settings only: a save never lists the backups again
      await loadSettings();
      paintLive();
      paintCards();
      if (msgText) say($("#mMsg"), msgText, "ok");
    }

    // ----- Back up now -----
    // A request only reaches an agent that runs all the time (it has a schedule of its own and
    // takes requests from here); an agent started by a timer on the machine never asks.
    function backupWhy(c) {
      if (isZero(c.seen_at)) return html`This machine has not checked in yet, so it cannot be asked from here. Start the backup on the machine.`;
      if (!c.managed) return html`The machine ignores requests from here. Turn that on with <span class="mono">hoard-agent manage on</span> on the machine, then restart the agent.`;
      if (!c.schedule) return html`Its agent is started by a timer on the machine, so it cannot be started from here. Start the backup on the machine.`;
      return "";
    }
    const backupNoteView = () => backupNote ? html`<p class="msg ${backupNote.kind || ""}">${backupNote.text}${backupNote.link ? html` <a href="${backupNote.link}">See it under Activity</a>` : ""}</p>` : "";

    // ----- attention -----
    function attention(c) {
      const out = [], a = c.anomaly, st = S.status;
      if (a) {
        const lock = /\block(ed)?\b/i.test(a.hold_error || "");
        const since = ((a.hold_error || "").match(/lock was created at (\d{4}-\d\d-\d\d \d\d:\d\d)/) || [])[1];
        out.push(html`<section class="attention" aria-label="Needs a look">
          <h2>${fmtNum(a.files_before - a.files_after)} files disappeared between two backups</h2>
          <p>The backup before had ${fmtNum(a.files_before)} files; the one of ${fmtWhen(a.at)} had ${fmtNum(a.files_after)}. That is usually a changed exclude list, sometimes a folder or disk that was not mounted. ${a.held ? "The earlier backup is being kept until you decide." : "The earlier backup is not protected yet; hoard keeps trying."}</p>
          ${!a.held && a.hold_error ? html`<p><strong>Blocked:</strong> ${lock ? "the earlier backup could not be marked as kept, because the storage is locked by a backup or job that never finished" + (since ? " (" + since + ")" : "") + "." : "the earlier backup could not be marked as kept:"} <span class="mono">${a.hold_error}</span></p>` : ""}
          <div class="actions">
            <a class="btn warn" href="${withQuery(link("restore", host, a.new_id), { compare: a.prev_id })}">See what disappeared</a>
            ${lock ? html`<button class="btn warn" data-act="unlock">Clear the stale lock</button>` : ""}
            <button class="btn warn ghost" data-act="dismiss">It was intended, dismiss</button></div>
          ${a.held ? html`<p class="hint">Dismissing keeps the earlier backup until you release it under <a href="${link("restore", host)}">Restore files</a>.</p>` : ""}
          <p class="msg" id="anMsg"></p></section>`);
      }
      const o = (st.outcomes || {})[host];
      if (o && !o.ok) out.push(html`<section class="attention bad"><h2>The last backup failed${isZero(o.at) ? "" : " " + fmtAgo(o.at) + " (" + fmtWhen(o.at) + ")"}${o.consecutive_failures > 1 ? ", " + o.consecutive_failures + " times in a row" : ""}</h2>
        <p class="mono">${o.message}</p><p>The machine's agent log has the details. Fix the cause there, then back up again.</p><div class="actions"><button class="btn warn" data-act="backup">Back up again</button></div>${backupNoteView()}</section>`);
      if (c.stale) out.push(html`<section class="attention bad"><h2>Overdue</h2>
        <p>The last backup was ${fmtAgo(c.last_snapshot)}; the limit is ${limitText()}. Usually the machine was off or asleep, or its agent stopped. Start the agent on the machine, then press Back up now.</p><div class="actions"><button class="btn warn" data-act="backup">Back up now</button></div>${backupNoteView()}</section>`);
      if ((c.missing_paths || []).length) out.push(html`<section class="attention"><h2>A folder this server requires is not in its backups</h2>
        <p>Missing: <span class="mono">${c.missing_paths.join(", ")}</span>. The machine may ignore settings saved here, or its settings changed. Check the folders and the machine's agent.</p>
        <div class="actions"><button class="btn warn" data-act="edit" data-card="what">Check the folders</button></div><p class="msg"></p></section>`);
      if (c.management_off) out.push(html`<section class="attention"><h2>It ignores the settings saved here</h2>
        <p>The machine decides by itself what it backs up. Run <span class="mono">hoard-agent manage on</span> on the machine, then restart the agent.</p></section>`);
      if (!(c.offsite || []).length) out.push(html`<section class="attention"><h2>Not offsite</h2>
        <p>No offsite storage is chosen for this machine, so its backups exist only on this server.</p>
        <div class="actions"><button class="btn warn" data-act="edit" data-card="where">Choose storages</button></div><p class="msg" id="offMsg"></p></section>`);
      if (st.private_repos && !c.own_repo && !isZero(c.last_snapshot)) out.push(html`<section class="attention"><h2>Enrol it again</h2>
        <p>This machine still uses the shared storage area, which machines can no longer reach. Enrol it again to give it its own login; its old backups stay readable here.</p>
        <div class="actions"><a class="btn warn" href="#/machines/~new">Add a machine</a></div></section>`);
      return out;
    }
    function limitText() {
      const own = cfg && (cfg.schedule.stale_after_hosts || {})[host];
      return own ? fmtGoDur(own) : (cfg ? fmtGoDur(cfg.schedule.stale_after) + " (the general rule)" : "not known");
    }

    // ----- When -----
    function whenView(editing) {
      const sched = curSched();
      const own = (cfg.schedule.stale_after_hosts || {})[host] || "";
      if (!editing) return html`<div class="cap">When</div>
        <div>${isHHMM(sched) ? html`Every night at <span class="chip">${sched}</span>` : sched ? "Every " + sched : "No schedule is known: the machine starts its backups by a timer or by hand."}</div>
        <p class="hint">Alert me if no backup for ${limitText()}.</p>
        <button class="linkbtn" data-act="edit" data-card="when">Change schedule</button>`;
      return html`<div class="cap">When</div><div class="form">
        ${!cc.own_repo ? html`<p class="hint">This machine uses the shared storage area, so its schedule is set on the machine itself.</p>`
          : !seen() ? html`<p class="hint">This machine has not checked in yet, so its folders are not known here. Set the schedule after its first check-in.</p>`
          : html`<label class="field">Back up at (a time such as 21:00, or an interval such as 2h; empty = only by hand or by a timer on the machine)<input id="fWhenSched" value="${sched}"></label>`}
        <label class="field">Overdue after (for example 36h; empty = the general rule, ${fmtGoDur(cfg.schedule.stale_after) || "not set"})<input id="fWhenStale" value="${shortDur(own)}"></label>
        <div class="actions"><button class="btn pri" data-act="save-when">Save</button><button class="btn" data-act="cancel-edit">Cancel</button></div>
        <div id="whenAdopt"></div><p class="msg" id="whenMsg"></p></div>`;
    }

    // ----- Where -----
    function whereView(editing) {
      const c = row(), stores = S.status.offsite || [], wish = (cc.info && cc.info.offsite_wish) || [];
      const routed = c.offsite_server; // null = follows the defaults
      if (!editing) {
        const mirror = id => (S.status.jobs || {})["mirror@" + id], none = isZero(c.last_snapshot);
        // the server records one mirror run for all machines, not which machines it carried: it counts for this one only
        // when it ended after the machine's newest backup (Health.copyState)
        const where = id => { const m = mirror(id), cs = Health.copyState(c, id, S.status, cfg, Date.now(), hostSnaps()); return none ? "nothing to copy yet" : !m ? "goes here; no copy has finished yet" : !m.ok ? "last copy of the machines failed" : cs === "ok" ? "goes here; last copy of the machines " + fmtWhen(m.ended_at) : Health.copyWords(c, id, S.status, cfg, Date.now(), hostSnaps()); };
        return html`<div class="cap">Where it goes</div>
          <div class="row">${dot(isZero(c.last_snapshot) ? "idle" : "ok")}<span class="grow">This server</span><span class="meta">${c.size ? fmtBytes(c.size) + " in the newest backup" : "no backup yet"}</span></div>
          ${(c.offsite || []).map(id => { const m = mirror(id); return html`<div class="row">${dot(none ? "idle" : storageState(id, S.status).state)}<span class="grow">${storageLabel(id)}${wish.includes(id) && !(routed || []).includes(id) ? html` <span class="meta">(chosen on the machine itself)</span>` : ""}</span><span class="meta">${where(id)}</span></div>`; })}
          ${(c.offsite || []).length ? "" : html`<p class="hint">Not offsite: no storage is chosen for this machine.</p>`}
          <button class="linkbtn" data-act="edit" data-card="where">Change storages</button>`;
      }
      const defs = stores.filter(o => o.default).map(o => o.label);
      return html`<div class="cap">Where it goes</div><div class="form">
        <label class="check"><input type="radio" name="whereMode" value="follow"${routed ? "" : raw(" checked")}> Follow the defaults (${defs.length ? defs.join(", ") : "none"})</label>
        <label class="check"><input type="radio" name="whereMode" value="choose"${routed ? raw(" checked") : ""}> Choose:</label>
        ${stores.length ? stores.map(o => {
          const chosen = routed ? routed.includes(o.id) : o.default, wishOnly = wish.includes(o.id) && !chosen;
          return html`<label class="check${wishOnly ? " locked" : ""}" style="margin-left:28px"><input type="checkbox" data-change="where-box" data-id="${o.id}"${chosen || wishOnly ? raw(" checked") : ""}${wishOnly ? raw(" disabled") : ""}> ${o.label}${wishOnly ? " (chosen on the machine itself)" : ""}</label>`;
        }) : html`<p class="hint">No offsite storage exists yet. <a href="#/storage/new">Add one</a>.</p>`}
        <p class="hint">Unticking a storage stops new copies. Backups already there stay until you delete them.</p>
        <div class="actions"><button class="btn pri" data-act="save-where">Save</button><button class="btn" data-act="cancel-edit">Cancel</button></div>
        <p class="msg" id="whereMsg"></p><div id="whereAsk"></div></div>`;
    }

    // ----- What -----
    function stateSentence() {
      const info = cc.info || {};
      if (!seen()) return html`This machine has not checked in yet (it needs <span class="mono">hoard-agent</span> 0.33 or newer). Settings saved here wait for it.`;
      if (!info.managed) return html`The machine ignores settings saved here. Turn that on there with <span class="mono">hoard-agent manage on</span>, then restart the agent. Shown here is what it runs now.`;
      if (cc.pending) return "Saved settings (version " + cc.desired_version + ") wait for the machine to fetch them; it last checked in " + fmtAgo(info.seen_at) + " and runs version " + (info.applied_version || 0) + ".";
      return "In sync: the machine checked in " + fmtAgo(info.seen_at) + (cc.desired ? " and runs version " + cc.desired_version + " of the settings saved here." : " and runs its own settings, shown here.");
    }
    function whatView(editing) {
      const s = settings() || {}, info = cc.info || {}, loc = info.settings || {};
      const folders = (s.paths && s.paths.length) ? s.paths : (row().paths || []);
      if (!editing) {
        const ex = s.excludes || [], exf = s.exclude_files || [];
        const skip = [ex.length ? plural(ex.length, "pattern", "patterns") : "", exf.length ? plural(exf.length, "exclude file", "exclude files") : "",
          s.exclude_caches ? "cache folders" : "", s.exclude_larger_than ? "files larger than " + s.exclude_larger_than : "",
          (s.exclude_if_present || []).length ? "folders containing " + s.exclude_if_present.join(", ") : ""].filter(Boolean);
        const req = (cc.desired || {}).paths || [], extra = (loc.paths || []).filter(p => !req.includes(p));
        return html`<div class="cap">What is backed up</div>
          ${folders.length ? folders.map(p => html`<div class="mono">${p}</div>`) : html`<p class="empty">No folder is known yet.</p>`}
          <p class="hint">${skip.length ? "Skips " + listWords(skip) + "." : "Skips nothing."}</p>
          ${ex.length || exf.length ? html`<details><summary class="hint">Show the exclude list</summary>${ex.concat(exf).map(x => html`<div class="mono">${x}</div>`)}</details>` : ""}
          <div class="note"><strong>Not covered:</strong> everything on this machine outside the folders above is not backed up.</div>
          <p class="hint">${info.agent_version ? "Agent " + info.agent_version + ". " : ""}${stateSentence()}</p>
          ${seen() && (extra.length || (loc.excludes || []).length) ? html`<p class="hint"><strong>Chosen on the machine itself:</strong> ${extra.length ? "extra folders " + extra.join(", ") : "no extra folders"}${(loc.excludes || []).length ? "; its own excludes " + loc.excludes.join(", ") : ""}.</p>` : ""}
          ${(info.ignored_excludes || []).length ? html`<p class="msg err">Ignored on the machine because they could reach a folder this server requires: ${info.ignored_excludes.join(", ")}</p>` : ""}
          <button class="linkbtn" data-act="edit" data-card="what">Edit folders and excludes</button>`;
      }
      if (!cc.own_repo) return html`<div class="cap">What is backed up</div><p class="hint">This machine uses the shared storage area, so what it backs up is set on the machine itself. Enrol it again to change it from here.</p><button class="btn" data-act="cancel-edit">Close</button>`;
      return html`<div class="cap">What is backed up</div><div class="form"><div class="fields">
        <label class="field wide">Folders the machine must back up (one absolute path per line; the machine can add its own, not remove these)<textarea id="fPaths">${(s.paths || []).join("\n")}</textarea></label>
        <label class="field wide">Excludes (one pattern per line; only these apply inside the folders above)<textarea id="fExcludes">${(s.excludes || []).join("\n")}</textarea></label>
        <label class="field wide">Exclude files on the machine (one path per line)<textarea id="fExFiles">${(s.exclude_files || []).join("\n")}</textarea></label>
        <label class="field">Skip files larger than<input id="fLarger" value="${s.exclude_larger_than || ""}" placeholder="1G"></label>
        <label class="field">Skip folders containing (comma-separated)<input id="fIfPresent" value="${(s.exclude_if_present || []).join(", ")}" placeholder=".nobackup"></label>
        <label class="field">Priority (nice, 0–19)<input id="fNice" inputmode="numeric" value="${s.nice || 0}"></label>
        <label class="field">Disk priority<select id="fIonice"><option value="">normal</option><option value="idle"${s.ionice_class === "idle" ? raw(" selected") : ""}>only when the disk is idle</option><option value="best-effort"${s.ionice_class === "best-effort" ? raw(" selected") : ""}>best effort</option></select></label>
        <label class="field">Files read at once (0 = the default)<input id="fReadConc" inputmode="numeric" value="${s.read_concurrency || 0}"></label>
        <label class="check"><input type="checkbox" id="fCaches"${s.exclude_caches ? raw(" checked") : ""}> Skip cache folders (marked with <span class="mono">CACHEDIR.TAG</span>)</label>
        <label class="check"><input type="checkbox" id="fNoScan"${s.no_scan ? raw(" checked") : ""}> No pre-scan (starts faster, shows no percentage)</label>
        </div><div class="actions"><button class="btn pri" data-act="save-what">Save for this machine</button><button class="btn" data-act="cancel-edit">Cancel</button></div>
        <div id="whatAdopt"></div><p class="msg" id="whatMsg"></p></div>`;
    }

    // ----- Recent backups and keep rules -----
    function snapsView() {
      if (snapsState === "loading") return html`<p class="empty">Loading the backups…</p>`;
      if (snapsState === "error") return html`<p class="msg err">The backups could not be listed: ${snapsError}.</p><button class="btn" data-act="reload-snaps">Try again</button>`;
      const list = (snaps || []).slice(0, 5);
      return list.length ? html`<div class="rows">${list.map(s => html`<div class="row"><span class="grow">${fmtWhen(s.time)}</span>
          <span class="meta">${s.summary ? plural(s.summary.total_files_processed, "file", "files") : ""}</span>
          <span class="meta">${s.summary ? fmtBytes(s.summary.data_added) + " new" : ""}</span>
          ${(s.tags || []).some(t => t === "hold" || t === "pin") ? html`<span class="chip">kept</span>` : ""}
          <a href="${link("restore", host, s.short_id)}">Browse</a></div>`)}</div>
          <a href="${link("restore", host)}">All backups →</a>`
        : html`<p class="empty">No backup yet.</p>`;
    }
    function keepView(editing) {
      const own = (cfg.retention.hosts || {})[host];
      const rules = own || cfg.retention;
      if (!editing) return html`<p class="hint">${keepSentence(rules)} ${own ? "These rules are for this machine only. " : ""}<button class="linkbtn" data-act="edit" data-card="keep">${own ? "Change this machine's rules" : "Different rules for this machine"}</button></p>`;
      const r = rules, f = (id, label, val) => html`<label class="field">${label}<input id="${id}" inputmode="numeric" value="${val || 0}"></label>`;
      return html`<div class="form"><p class="hint">How many backups of this machine to keep, by age. These replace the general rules for this machine.</p><div class="fields">
        ${f("kLast", "Last", r.keep_last)}${f("kHourly", "Hourly", r.keep_hourly)}${f("kDaily", "Daily", r.keep_daily)}
        ${f("kWeekly", "Weekly", r.keep_weekly)}${f("kMonthly", "Monthly", r.keep_monthly)}${f("kYearly", "Yearly", r.keep_yearly)}
        <label class="field">Everything within (for example 48h, 7d; empty = off)<input id="kWithin" value="${r.keep_within || ""}"></label></div>
        <div class="actions"><button class="btn pri" data-act="save-keep">Save</button>${own ? html`<button class="btn" data-act="drop-keep">Use the general rules</button>` : ""}<button class="btn" data-act="cancel-edit">Cancel</button></div>
        <p class="msg" id="keepMsg"></p></div>`;
    }

    // ----- saving -----
    const num = id => parseInt($("#" + id).value, 10) || 0;
    // Saves the settings with `patch` changed and everything else as the server has it. When the
    // server has no settings saved for the machine, the machine's own would become required
    // ones: that needs `adopt` (the user confirmed); the thrown error carries what would be saved.
    async function saveSettings(patch, adopt) {
      const fresh = await getJSON(qs("/api/clients/config", { host }), { timeout: 0 });
      const saved = fresh.desired || null, reported = (fresh.info && fresh.info.settings) || null;
      const checkedIn = !!(fresh.info && !isZero(fresh.info.seen_at));
      const settings = Object.assign({ paths: [], excludes: [], exclude_files: [], exclude_if_present: [], exclude_larger_than: "",
        exclude_caches: false, schedule: "", no_scan: false, read_concurrency: 0, nice: 0, ionice_class: "" }, saved || (checkedIn ? reported : null) || {}, patch);
      if (!saved && checkedIn && !adopt) throw Object.assign(new Error("needs confirmation"), { adopt: settings });
      return postJSON("/api/clients/config", { host, settings }, { timeout: 0 });
    }
    function askAdopt(box, s, what, button, run) {
      pending = { box, run };
      setHTML($("#" + box), html`<div class="note"><p>Saving ${what} here also makes the server keep this machine's current settings: ${plural((s.paths || []).length, "folder", "folders")}, ${plural((s.excludes || []).length + (s.exclude_files || []).length, "exclude", "excludes")}. The machine keeps what it added itself.</p>
        <div class="actions"><button class="btn pri" data-act="adopt-save">${button}</button><button class="btn" data-act="adopt-cancel">Cancel</button></div></div>`);
    }
    const savedText = ver => "Saved as version " + ver + ". The machine fetches it within a minute.";
    async function saveStale(value) {
      const fresh = await getConfig();
      const hosts = Object.assign({}, fresh.schedule.stale_after_hosts || {});
      if (value) hosts[host] = value; else delete hosts[host];
      await postJSON("/api/config", { schedule: Object.assign({}, fresh.schedule, { stale_after_hosts: hosts }) });
    }

    v.act("edit", el => {
      const card = el.dataset.card;
      if (!ready()) {
        const box = el.closest(".attention"), m = (box && $(".msg", box)) || $("#mMsg");
        say(m, settingsLoading ? "The settings are still loading." : "The settings did not load: " + (loadError || "no reason given") + ". Try again.", settingsLoading ? "" : "err");
        return;
      }
      if (card === "when") setHTML($("#mWhen"), whenView(true));
      if (card === "where") { setHTML($("#mWhere"), whereView(true)); $("#mWhere").scrollIntoView({ block: "nearest" }); }
      if (card === "what") { setHTML($("#mWhat"), whatView(true)); $("#mWhat").scrollIntoView({ block: "nearest" }); }
      if (card === "keep") setHTML($("#mKeep"), keepView(true));
    });
    v.act("cancel-edit", () => { pending = null; paintCards(); });
    v.act("reload-settings", async () => {
      settingsLoading = true;
      paintCards();
      await reload();
    });
    v.act("reload-snaps", () => loadSnaps());
    v.act("adopt-save", () => { if (pending) pending.run(true); });
    v.act("adopt-cancel", () => { if (pending) setHTML($("#" + pending.box), html``); pending = null; });
    v.change("where-box", () => { const c = $("input[name=whereMode][value=choose]"); if (c) c.checked = true; });

    async function doSaveWhen(adopt) {
      const m = $("#whenMsg");
      let ver = 0;
      try {
        say(m, "");
        const sched = $("#fWhenSched"), stale = $("#fWhenStale").value.trim();
        const schedChanged = !!sched && sched.value.trim() !== curSched();
        const staleChanged = stale !== shortDur((cfg.schedule.stale_after_hosts || {})[host] || "");
        if (!schedChanged && !staleChanged) { say(m, "Nothing was changed."); return; }
        if (schedChanged) {
          try { ver = (await saveSettings({ schedule: sched.value.trim() }, adopt)).version; } catch (e) {
            if (e.adopt) { askAdopt("whenAdopt", e.adopt, "a schedule", "Save schedule and these settings", doSaveWhen); return; }
            throw e;
          }
        }
        if (staleChanged) {
          try { await saveStale(stale); } catch (e) {
            if (!ver) throw e;
            await loadSettings();
            paintLive();
            say(m, "The schedule was saved as version " + ver + ". The overdue limit was not saved: " + e.message, "err");
            return;
          }
        }
        await reload((ver ? savedText(ver) + " " : "") + (staleChanged ? "The overdue limit is saved." : ""));
      } catch (e) { say(m, "Not saved: " + e.message, "err"); }
    }
    v.act("save-when", () => doSaveWhen(false));
    v.act("save-where", async () => {
      try {
        const follow = $("input[name=whereMode][value=follow]").checked;
        const ids = $$("#mWhere input[data-change=where-box]:not(:disabled)").filter(x => x.checked).map(x => x.dataset.id);
        const stores = S.status.offsite || [], wish = (cc && cc.info && cc.info.offsite_wish) || [];
        // what will be ticked after saving: the ticked boxes, the machine's own choices, or the defaults
        const will = follow ? stores.filter(o => o.default).length : ids.length + wish.filter(id => !ids.includes(id)).length;
        if (!will && !await askConfirm($("#whereAsk"), { text: "No storage is chosen: " + host + "'s backups will exist only on this server. Save anyway?", yes: "Save anyway", no: "Cancel", danger: true })) { paintCards(); return; }
        await postJSON("/api/clients/offsite", { host, storages: follow ? null : ids });
        await refreshStatus();
        await reload("Saved. The next copy offsite follows this choice.");
      } catch (e) { say($("#whereMsg"), "Not saved: " + e.message, "err"); }
    });
    async function doSaveWhat(adopt) {
      try {
        say($("#whatMsg"), "");
        const j = await saveSettings({ paths: lines($("#fPaths").value), excludes: lines($("#fExcludes").value), exclude_files: lines($("#fExFiles").value),
          exclude_if_present: $("#fIfPresent").value.split(",").map(x => x.trim()).filter(Boolean), exclude_larger_than: $("#fLarger").value.trim(),
          exclude_caches: $("#fCaches").checked, no_scan: $("#fNoScan").checked, read_concurrency: num("fReadConc"), nice: num("fNice"), ionice_class: $("#fIonice").value }, adopt);
        await reload(savedText(j.version));
      } catch (e) {
        if (e.adopt) { askAdopt("whatAdopt", e.adopt, "these folders", "Save these settings", doSaveWhat); return; }
        say($("#whatMsg"), "Not saved: " + e.message, "err");
      }
    }
    v.act("save-what", () => doSaveWhat(false));
    async function saveKeep(rule) {
      const fresh = await getConfig();
      const hosts = Object.assign({}, fresh.retention.hosts || {});
      if (rule) hosts[host] = rule; else delete hosts[host];
      await postJSON("/api/config", { retention: Object.assign({}, fresh.retention, { hosts }) });
    }
    v.act("save-keep", async () => {
      try {
        await saveKeep({ keep_last: num("kLast"), keep_hourly: num("kHourly"), keep_daily: num("kDaily"), keep_weekly: num("kWeekly"),
          keep_monthly: num("kMonthly"), keep_yearly: num("kYearly"), keep_within: $("#kWithin").value.trim() });
        await reload("Saved. The rules apply at the next copy offsite.");
      } catch (e) { say($("#keepMsg"), "Not saved: " + e.message, "err"); }
    });
    v.act("drop-keep", async () => {
      try { await saveKeep(null); await reload("Saved. This machine follows the general rules again."); }
      catch (e) { say($("#keepMsg"), "Not saved: " + e.message, "err"); }
    });
    v.act("backup", async () => {
      const why = backupWhy(row());
      if (why) { backupNote = { text: why, kind: "err" }; paintLive(); return; }
      try {
        await postJSON("/api/clients/backup", { host });
        backupNote = { text: "The request was sent. The machine starts within a minute.", kind: "ok", link: withQuery("#/activity", { asked: host }) };
      } catch (e) { backupNote = { text: "Could not ask the machine: " + e.message, kind: "err" }; }
      paintLive();
    });
    v.act("unlock", async () => {
      say($("#anMsg"), "Clearing the stale lock…");
      try { await postJSON("/api/clients/unlock", { host }, { timeout: 0 }); await refreshStatus(); paintLive(); say($("#anMsg"), "Abandoned locks were removed. A lock that a job still running uses stays.", "ok"); }
      catch (e) { say($("#anMsg"), "Could not clear it: " + e.message, "err"); }
    });
    v.act("dismiss", async () => {
      try { await postJSON("/api/anomaly/dismiss", { host }, { timeout: 0 }); await refreshStatus(); }
      catch (e) { say($("#anMsg"), "Not dismissed: " + e.message, "err"); }
    });

    v.on("status", paintLive);
    paintLive();
    paintCards();
    paintSnaps();
    loadSnaps(); // slow and separate: only #mSnaps is repainted when it answers
    await loadSettings();
    paintLive();
    paintCards();
  }

  // ---------- enrol ----------
  async function renderEnrol(v) {
    await whenStatus();
    if (v.closed) return;
    const known = new Set(Object.keys(S.status.clients || {}));
    setHTML(v.el, html`<div class="split">${side(S.status, "")}<div class="page">
      <header class="page-head"><div><h1 class="title">Add a machine</h1><p class="lead">A one-time code sets the machine up: its address here, its own login and its encryption password. Nothing to copy by hand.</p></div></header>
      <section class="card"><ol class="rows" style="margin:0;padding:0;list-style:none">
        <li class="row">1. Install <span class="mono">hoard-agent</span> on the machine (README: "Quick start — client").</li>
        <li class="row"><span class="grow">2. Create a one-time code here.</span><button class="btn pri" data-act="mint">Create a code</button></li>
        <li class="row">3. Run the command below on the machine. It appears in the list after its first check-in.</li></ol>
        <div id="enrolOut"></div><p class="msg" id="enrolMsg"></p></section>
      <div class="section" id="enrolNew"></div></div></div>`);
    v.act("mint", async () => {
      try {
        const j = await postJSON("/api/enroll/mint");
        const cmd = "hoard-agent -enroll " + j.token + " -enroll-server " + location.origin;
        setHTML($("#enrolOut"), html`<div class="note"><div class="mono" id="enrolCmd">${cmd}</div></div>
          <div class="actions"><button class="btn small" data-act="copy">Copy</button><span class="hint">It works once and expires at ${fmtHM(j.expires_at)}.</span></div>`);
        say($("#enrolMsg"), "");
      } catch (e) { say($("#enrolMsg"), "No code was created: " + e.message, "err"); }
    });
    v.act("copy", async () => {
      try { await navigator.clipboard.writeText($("#enrolCmd").textContent); say($("#enrolMsg"), "Copied.", "ok"); }
      catch (e) { say($("#enrolMsg"), "The browser did not allow copying. Select the command and copy it.", "err"); }
    });
    v.on("status", () => {
      const fresh = Object.keys(S.status.clients || {}).filter(h => !known.has(h) && S.status.clients[h].kind !== "server");
      setHTMLIfChanged($("#enrolNew"), html`${fresh.map(h => html`<a class="banner" href="${link("machines", h)}">${dot("ok")}<span class="banner-text"><strong>${h}</strong> has checked in.</span><span class="banner-go">Open →</span></a>`)}`);
    });
  }
})();
