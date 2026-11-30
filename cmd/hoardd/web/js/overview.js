"use strict";
// overview.js: the Overview. It only shows and links (spec principle 2): the
// headline, one banner per open problem, the hub diagram, a night hour by
// hour and last night's numbers. Follows Main.dc.html.
(function () {
  route("/", renderOverview);
  const SHOWN = 3; // banners shown before "and <n> more"
  let allBanners = false; // the choice outlives the periodic repaint and a visit to another page

  async function renderOverview(v) {
    setHTML(v.el, html`
      <header class="section" id="ovHead"><h1 class="title">Loading…</h1></header>
      <div class="section" id="ovBanners"></div>
      <section class="section" aria-label="Where backups go"><div class="cap">Where everything goes · click anything to open it</div><div class="diagram-box" id="ovHub"></div></section>
      <section class="section" aria-label="A night"><div class="cap">A night, hour by hour</div><div id="ovNight"></div></section>
      <section class="section" aria-label="Last night"><div class="cap">Last night</div><div class="tiles" id="ovLast"></div></section>`);
    let cfg = null, hist = null, fc = null, cfgError = "", loaded = false, snaps = null;
    const load = async () => {
      try { cfg = await getConfig(); cfgError = ""; } catch (e) { cfgError = e.message; }
      try { hist = (await getJSON("/api/history")) || []; } catch (e) { /* keep the last list; null until one loaded */ }
      try { fc = await getJSON("/api/forecast"); } catch (e) { /* the forecast is optional */ }
      // the snapshot list is read only when a machine's newest backup is newer than its last copy (rule in health.js)
      if (cfg && S.status && Health.needsSnaps(S.status, cfg, Date.now()).length) {
        try {
          const by = {};
          ((await getJSON("/api/snapshots", { timeout: 0 })) || []).forEach(x => { (by[x.hostname] = by[x.hostname] || []).push(x.time); });
          snaps = by;
        } catch (e) { /* snaps stays as it was: "not confirmed yet" until it can be read */ }
      }
      loaded = true;
    };
    const paint = () => {
      if (v.closed || !loaded) return; // until the first load is done the page says "Loading…" only
      const r = Health.assess({ status: S.status, config: cfg, history: hist, now: Date.now(), statusError: S.statusError, statusOK: S.statusOK, snaps });
      const asOf = r.asOf ? " as of " + fmtHM(r.asOf) : "";
      const body = ["#ovBanners", "#ovHub", "#ovNight", "#ovLast"].map(x => $(x));
      body.forEach(el => el.classList.toggle("is-stale", r.kind !== "ok"));
      if (r.kind === "nostatus") {
        setHTMLIfChanged($("#ovHead"), html`<h1 class="title stale-title">${r.title}</h1><p class="lead">${S.statusError || "No answer yet."} ${S.status ? "Everything below is the last known picture" + asOf + ", not the current state." : "There is no picture to show yet."} The page tries again every few seconds.</p>`);
        if (!S.status || !cfg) return;
      } else if (r.kind === "nocfg") {
        setHTMLIfChanged($("#ovHead"), html`<h1 class="title stale-title">${r.title}</h1><p class="lead">${cfgError || "No answer yet."} The page tries again every minute.</p>`);
        return;
      } else {
        setHTMLIfChanged($("#ovHead"), html`<h1 class="title">${r.title}</h1><p class="lead">${leadLine(r)}</p>`);
      }
      const st = S.status;
      const probs = r.kind === "ok" ? r.probs : Health.problems(st, cfg, S.statusOK || Date.now(), snaps);
      const more = probs.length - SHOWN;
      setHTMLIfChanged($("#ovBanners"), html`${(more > 0 && !allBanners ? probs.slice(0, SHOWN) : probs).map(bannerHTML)}${more > 0 ? html`<button type="button" class="linkbtn" data-act="banners" aria-expanded="${allBanners ? "true" : "false"}">${allBanners ? "show fewer" : "and " + more + " more: show all"}</button>` : ""}`);
      setHTMLIfChanged($("#ovHub"), hubHTML(hubModel(st, cfg, S.stats, fc, snaps)));
      setHTMLIfChanged($("#ovNight"), nightHTML(Health.night(st, cfg)));
      setHTMLIfChanged($("#ovLast"), lastNightHTML(Health.lastNight(st, hist, Date.now())));
    };
    v.act("banners", () => { allBanners = !allBanners; paint(); const b = $("#ovBanners button"); if (b) b.focus(); });
    v.on("status", paint);
    v.on("stats", paint);
    v.every(60000, async () => { await load(); paint(); });
    await load();
    paint();
  }

  function bannerHTML(p) {
    return html`<a class="banner ${p.level === "bad" ? "bad" : ""}" href="${p.href}">${dot(p.level)}<span class="banner-text"><strong>${p.strong}</strong> ${p.text}</span><span class="banner-go">${p.go}</span></a>`;
  }

  // The line under the headline: the counts, and when each storage last received a copy.
  function leadLine(r) {
    const when = t => dayDiff(t) === 0 ? fmtHM(t) + " today" : dayDiff(t) === 1 ? fmtHM(t) + " yesterday" : fmtWhen(t);
    let s = r.total ? r.ran + " of " + r.total + (r.total === 1 ? " source" : " sources") + " backed up in the last 24 hours. " : "No machine or folder set is set up yet. ";
    if (!r.copies.length) return s + "No offsite storage is set up.";
    const w = r.waiting.n ? " " + (r.waiting.n === 1 ? "1 backup made since the last copy goes" : r.waiting.n + " backups made since the last copy go") + " offsite " + r.waiting.at + "." : "";
    if (r.copiesDiffer) return s + "Last copy offsite: " + r.copies.map(c => c.label + " " + (c.at ? when(c.at) : "never")).join(", ") + "." + w;
    const at = r.copies.map(c => c.at).filter(Boolean).sort((a, b) => ms(a) - ms(b)).pop();
    return s + (at ? "The newest copy offsite is from " + when(at) + "." : "Nothing has gone offsite yet.") + w;
  }

  function hubModel(st, cfg, stats, fc, snaps) {
    const { machines, folders } = sources(st);
    const chip = s => isHHMM(s) ? s : (s ? "every " + s : "");
    const node = (c, href) => ({ name: c.hostname, href, state: sourceState(c, st, snaps).state, chip: chip(c.schedule),
      running: !!c.busy, storages: c.offsite || [] });
    return {
      machines: machines.map(c => node(c, link("machines", c.hostname))),
      folders: folders.map(c => node(c, link("folders", c.hostname))),
      hub: { href: "#/storage", state: Health.hubState(st), size: stats && stats.hot && stats.hot.measured_at ? fmtBytes(stats.hot.total_size) : sizeWords(stats && stats.hot),
        keep: keepShort(cfg.retention), offsiteAt: isHHMM(cfg.schedule.mirror) ? cfg.schedule.mirror : "", mirrorRunning: st.running === "mirror" },
      storages: (cfg.offsite || []).map(o => {
        const u = storageUsage(o.id, o.capacity_gb, stats, fc), chk = (st.jobs || {})["check@" + o.id];
        return { id: o.id, label: o.label, href: link("storage", o.id), state: storageState(o.id, st).state,
          usedPct: u.pct, usage: u.text + (u.full ? " · " + u.full : ""), measured: u.when,
          line2: chk ? (chk.ok ? "integrity checked " + fmtDay(chk.ended_at) : "integrity check failed " + fmtDay(chk.ended_at)) : "integrity not checked yet" };
      }),
      addHref: "#/storage/new",
    };
  }

  // A night from Health.night(). "here" lands on this server, "away" leaves the
  // building. Hours without a job are left out when the night spans more than ten hours.
  function nightHTML(n) {
    if (!n.events.length) return html`<div class="night"><p class="empty">No job has a time yet. Set the times under <a href="#/settings/schedule">Nightly schedule</a> and on each machine's page.</p>${n.unplaced.length ? html`<p class="hint">${n.unplaced.map(x => x + ": no fixed time").join("; ")}</p>` : ""}</div>`;
    const hours = n.hours;
    return html`<div class="night"><div class="night-grid" style="grid-template-columns:repeat(${hours.length},minmax(88px,1fr));min-width:${hours.length * 94}px">
      ${hours.map(hr => html`<div class="night-col"><div class="night-hour">${pad2(hr)}:00</div>${n.events.filter(e => Math.floor(e.min / 60) === hr).map(e => html`<div class="night-ev ${e.kind}">${e.text} <span class="small">${e.hhmm}</span></div>`)}</div>`)}
      </div><p class="hint">Grey lands on this server. Teal leaves the building.${n.unplaced.length ? " " + n.unplaced.map(x => x + ": no fixed time").join("; ") + "." : ""}</p></div>`;
  }

  function lastNightHTML(n) {
    const t = S.status && S.status.last_verify;
    const tile = (num, lbl, href) => html`<a class="tile" href="${href}"><div class="stat-num">${num}</div><div class="stat-lbl">${lbl}</div></a>`;
    const day1 = x => { const d = fmtDay(x); return d.charAt(0).toUpperCase() + d.slice(1); };
    const noHist = "history could not be read";
    let sent, sentLbl;
    if (!n.historyOk) { sent = "—"; sentLbl = "new data sent offsite: " + noHist; }
    else if (!n.copies) { sent = "—"; sentLbl = "new data sent offsite: no copy finished in the last 24 hours"; }
    else if (n.missingAmount === n.copies) { sent = "—"; sentLbl = "new data sent offsite: the copies recorded no amount"; }
    else { sent = (n.bytesAtLeast ? "at least " : "") + fmtBytes(n.bytes); sentLbl = "new data sent offsite" + (n.bytesAtLeast ? ": some copies recorded no amount" : ""); }
    return html`${tile(n.ran + " of " + n.total, "sources backed up", "#/machines")}
      ${tile(sent, sentLbl, "#/activity")}
      ${n.failed === null ? tile("—", "failed jobs: " + noHist, "#/activity") : tile(String(n.failed), n.failed === 1 ? "failed job" : "failed jobs", "#/activity")}
      ${tile(t ? day1(t.time) : "—", t ? (t.ok ? (t.file ? "last test restore, passed" : "last test restore, skipped: nothing to test yet") : "last test restore, failed") : "no test restore has run yet", "#/activity")}`;
  }
})();
