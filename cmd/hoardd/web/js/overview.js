"use strict";
// overview.js: the Overview. It only shows and links (spec principle 2): the
// headline, one banner per open problem, the hub diagram, a night hour by
// hour and last night's numbers. Follows Main.dc.html.
(function () {
  route("/", renderOverview);

  async function renderOverview(v) {
    setHTML(v.el, html`
      <header class="section" id="ovHead"><h1 class="title">Loading…</h1></header>
      <div class="section" id="ovBanners"></div>
      <section class="section" aria-label="Where backups go"><div class="cap">Where everything goes · click anything to open it</div><div class="diagram-box" id="ovHub"></div></section>
      <section class="section" aria-label="A night"><div class="cap">A night, hour by hour</div><div id="ovNight"></div></section>
      <section class="section" aria-label="Last night"><div class="cap">Last night</div><div class="tiles" id="ovLast"></div></section>`);
    let cfg = null, hist = [], fc = null, cfgError = "";
    const load = async () => {
      try { cfg = await getConfig(); cfgError = ""; } catch (e) { cfgError = e.message; }
      try { hist = (await getJSON("/api/history")) || []; } catch (e) { /* keep the last list */ }
      try { fc = await getJSON("/api/forecast"); } catch (e) { /* the forecast is optional */ }
    };
    const paint = () => {
      if (v.closed || !S.status) return;
      const st = S.status;
      if (!cfg) {
        setHTMLIfChanged($("#ovHead"), html`<h1 class="title">The settings did not load</h1><p class="lead">${cfgError || "No answer yet."} The page tries again every minute.</p>`);
        return;
      }
      const probs = problems(st, cfg);
      const h = headline(st, cfg, probs);
      setHTMLIfChanged($("#ovHead"), html`<h1 class="title">${h.title}</h1><p class="lead">${h.line}</p>`);
      setHTMLIfChanged($("#ovBanners"), html`${probs.map(bannerHTML)}`);
      setHTMLIfChanged($("#ovHub"), hubHTML(hubModel(st, cfg, S.stats, fc)));
      setHTMLIfChanged($("#ovNight"), nightHTML(st, cfg));
      setHTMLIfChanged($("#ovLast"), lastNightHTML(st, hist));
    };
    v.on("status", paint);
    v.on("stats", paint);
    v.every(60000, async () => { await load(); paint(); });
    await load();
    await whenStatus();
    paint();
  }

  // One entry per open problem: {level, text (Raw), href, go}. Each says what
  // happened and the usual cause, and links to the page where it is solved.
  function problems(st, cfg) {
    const out = [];
    const add = (level, text, href, goText) => out.push({ level, text, href, go: goText || "Open →" });
    const { machines, folders } = sources(st);
    const page = c => c.kind === "server" ? link("folders", c.hostname) : link("machines", c.hostname);
    const limit = n => fmtGoDur(((cfg.schedule.stale_after_hosts || {})[n]) || cfg.schedule.stale_after) || "not set";
    if (!(cfg.offsite || []).length) {
      add("bad", html`<strong>Nothing is offsite.</strong> Every backup exists only on this server, so a fire or a theft here loses them all.`, "#/storage/new", "Add a storage →");
    }
    machines.concat(folders).forEach(c => {
      const n = c.hostname, a = c.anomaly;
      if (a) {
        const kept = a.held ? "The earlier backup is being kept until you decide."
          : a.hold_error ? (/lock/i.test(a.hold_error) ? "The earlier backup could not be protected: its storage is locked by a job that never finished." : "The earlier backup could not be protected yet.")
          : "The earlier backup is not protected yet; hoard keeps trying.";
        add("warn", html`<strong>${n} needs a look.</strong> ${fmtNum(a.files_before - a.files_after)} files disappeared between two backups. ${kept}`, page(c), "Review →");
      }
      if (c.stale) {
        add("bad", html`<strong>${n} is overdue.</strong> Its last backup was ${fmtAgo(c.last_snapshot)}; the limit is ${limit(n)}. ${c.kind === "server" ? "Usually its folders were not reachable or its runs failed." : "Usually the machine was off or its agent stopped."}`, page(c));
      } else if (isZero(c.last_snapshot)) {
        add("warn", html`<strong>${n} has not backed up yet.</strong> ${c.kind === "server" ? "Its first run has not happened; start it on its page." : "The machine is enrolled but no backup has finished. Check that its agent runs."}`, page(c));
      }
      if (c.kind === "server") {
        failedStorages(c, st).forEach(id => {
          const j = st.jobs["server-backup:" + n + "@" + id];
          add("bad", html`<strong>${n} could not go offsite to ${storageLabel(id)}.</strong> ${j.message}`, page(c));
        });
        if (!(c.offsite || []).length) add("warn", html`<strong>${n} is off.</strong> No offsite storage is ticked for this folder set, so it is not backed up.`, page(c), "Choose storages →");
        return;
      }
      const o = (st.outcomes || {})[n];
      if (o && !o.ok) add("bad", html`<strong>${n}'s last backup failed${o.consecutive_failures > 1 ? " " + o.consecutive_failures + " times in a row" : ""}.</strong> ${o.message}`, page(c));
      if ((c.missing_paths || []).length) add("warn", html`<strong>${n} does not back up a folder this server requires:</strong> <span class="mono">${c.missing_paths.join(", ")}</span>. Its remote management may be off or its settings changed.`, page(c));
      if (c.management_off) add("warn", html`<strong>${n} ignores the settings saved here.</strong> Remote management is off on the machine.`, page(c));
      if ((cfg.offsite || []).length && !(c.offsite || []).length) add("warn", html`<strong>${n} is not offsite.</strong> No storage is chosen for this machine, so its backups exist only on this server.`, page(c), "Choose storages →");
      if (st.private_repos && !c.own_repo && !isZero(c.last_snapshot)) add("warn", html`<strong>${n} needs enrolling again.</strong> It still uses the shared storage area, which machines can no longer reach.`, "#/machines/~new", "Enrol →");
    });
    (cfg.offsite || []).forEach(o => {
      const s = storageState(o.id, st);
      if (s.state === "bad") add("bad", html`<strong>${o.label} could not be reached or used.</strong> ${s.why} Check its address and password, and that it is online.`, link("storage", o.id));
    });
    const t = st.last_verify;
    if (t && !t.ok) add("bad", html`<strong>The last test restore failed.</strong> ${t.err || ""}`, "#/activity");
    if ((cfg.offsite || []).length && !cfg.recovery_kit_ack) add("warn", html`<strong>Your recovery kit is out of date.</strong> Without it the offsite copies cannot be read if this server is lost.`, "#/settings/kit", "Download it →");
    if (!st.auth_enabled) add("warn", html`<strong>The dashboard has no password.</strong> Anyone who can reach this page can read and delete every backup.`, "#/settings/login", "Set one →");
    return out;
  }

  function bannerHTML(p) {
    return html`<a class="banner ${p.level === "bad" ? "bad" : ""}" href="${p.href}">${dot(p.level)}<span class="banner-text">${p.text}</span><span class="banner-go">${p.go}</span></a>`;
  }

  function headline(st, cfg, probs) {
    const s = sources(st), all = s.machines.concat(s.folders);
    const day = Date.now() - 86400000;
    const ran = all.filter(c => !isZero(c.last_snapshot) && ms(c.last_snapshot) >= day).length;
    const overdue = all.filter(c => c.stale).length;
    const newest = Object.entries(st.jobs || {})
      .filter(([k, j]) => j.ok && (k.startsWith("mirror@") || k.startsWith("server-backup:")))
      .map(([, j]) => j.ended_at).sort((a, b) => ms(a) - ms(b)).pop();
    let title;
    if (!(cfg.offsite || []).length) title = "Nothing is offsite yet";
    else if (overdue) title = overdue === 1 ? "1 backup is overdue" : overdue + " backups are overdue";
    else if (probs.length) title = probs.length === 1 ? "1 thing needs a look" : probs.length + " things need a look";
    else title = "Everything is backed up and offsite";
    const when = t => dayDiff(t) === 0 ? fmtHM(t) + " today" : dayDiff(t) === 1 ? fmtHM(t) + " yesterday" : fmtWhen(t);
    const line = (all.length ? ran + " of " + all.length + " sources ran last night. " : "No machine or folder set is set up yet. ")
      + (newest ? "The newest copy offsite is from " + when(newest) + "." : "Nothing has gone offsite yet.");
    return { title, line };
  }

  function hubModel(st, cfg, stats, fc) {
    const { machines, folders } = sources(st);
    const chip = s => isHHMM(s) ? s : (s ? "every " + s : "");
    const node = (c, href) => ({ name: c.hostname, href, state: sourceState(c, st).state, chip: chip(c.schedule),
      running: !!c.busy, storages: c.offsite || [] });
    return {
      machines: machines.map(c => node(c, link("machines", c.hostname))),
      folders: folders.map(c => node(c, link("folders", c.hostname))),
      hub: { href: "#/storage", state: "ok", size: stats && stats.hot ? fmtBytes(stats.hot.total_size) : "",
        keep: keepShort(cfg.retention), offsiteAt: isHHMM(cfg.schedule.mirror) ? cfg.schedule.mirror : "", mirrorRunning: st.running === "mirror" },
      storages: (cfg.offsite || []).map(o => {
        const u = storageUsage(o.id, o.capacity_gb, stats, fc), chk = (st.jobs || {})["check@" + o.id];
        return { id: o.id, label: o.label, href: link("storage", o.id), state: storageState(o.id, st).state,
          usedPct: u.pct, usage: u.text + (u.full ? " · " + u.full : ""),
          line2: chk ? (chk.ok ? "integrity checked " + fmtDay(chk.ended_at) : "integrity check failed " + fmtDay(chk.ended_at)) : "integrity not checked yet" };
      }),
      addHref: "#/storage/new",
    };
  }

  // A night from the configured times. "here" lands on this server, "away"
  // leaves the building. Hours without a job are left out when the night
  // spans more than ten hours.
  function nightHTML(st, cfg) {
    const ev = [], loose = [], unknown = [];
    const add = (hhmm, text, kind) => ev.push({ hhmm, hour: Number(hhmm.slice(0, 2)), text, kind });
    sources(st).machines.forEach(c => {
      if (isHHMM(c.schedule)) add(c.schedule, c.hostname + " backs up", "here");
      else if (c.schedule) loose.push(c.hostname + " every " + c.schedule);
      else unknown.push(c.hostname);
    });
    const s = cfg.schedule || {};
    if (isHHMM(s.mirror)) add(s.mirror, "Machines go offsite", "away");
    if (isHHMM(s.check)) add(s.check, "Integrity check" + (s.check_weekday === null || s.check_weekday === undefined ? "" : " (" + DAYS[s.check_weekday] + "s)"), "away");
    if (isHHMM(s.verify)) add(s.verify, "Test restore", "here");
    (cfg.server_folders || []).forEach(f => { if ((f.storages || []).length && isHHMM(f.schedule)) add(f.schedule, f.name + " goes offsite", "away"); });
    if (!ev.length) return html`<div class="night"><p class="empty">No job has a time yet. Set the times under <a href="#/settings/schedule">Nightly schedule</a> and on each machine's page.</p></div>`;
    ev.sort((a, b) => a.hhmm < b.hhmm ? -1 : 1);
    let hours = [...new Set(ev.map(e => e.hour))];
    const lo = hours[0], hi = hours[hours.length - 1];
    if (hi - lo <= 9) hours = Array.from({ length: hi - lo + 1 }, (_, i) => lo + i);
    const notes = (loose.length ? " Not at a fixed time: " + loose.join(", ") + "." : "")
      + (unknown.length ? " No schedule is known for " + listWords(unknown) + " (its agent runs on a timer or by hand)." : "");
    return html`<div class="night"><div class="night-grid" style="grid-template-columns:repeat(${hours.length},minmax(88px,1fr));min-width:${hours.length * 94}px">
      ${hours.map(hr => html`<div class="night-col"><div class="night-hour">${pad2(hr)}:00</div>${ev.filter(e => e.hour === hr).map(e => html`<div class="night-ev ${e.kind}">${e.text} <span class="small">${e.hhmm}</span></div>`)}</div>`)}
      </div><p class="hint">Grey lands on this server. Teal leaves the building.${notes}</p></div>`;
  }

  function lastNightHTML(st, hist) {
    const day = Date.now() - 86400000;
    const s = sources(st), all = s.machines.concat(s.folders);
    const ran = all.filter(c => !isZero(c.last_snapshot) && ms(c.last_snapshot) >= day).length;
    const recent = (hist || []).filter(r => ms(r.ended_at) >= day);
    const sent = recent.filter(r => r.ok && r.bytes_added !== undefined && r.bytes_added !== null && (r.job === "mirror" || r.job.startsWith("server-backup:")));
    const bytes = sent.reduce((n, r) => n + r.bytes_added, 0);
    const failed = recent.filter(r => !r.ok && r.message !== "cancelled").length
      + Object.entries(st.outcomes || {}).filter(([k, o]) => !k.startsWith("server-backup:") && !o.ok && !isZero(o.at) && ms(o.at) >= day).length;
    const t = st.last_verify;
    const tile = (num, lbl, href) => html`<a class="tile" href="${href}"><div class="stat-num">${num}</div><div class="stat-lbl">${lbl}</div></a>`;
    const day1 = x => { const d = fmtDay(x); return d.charAt(0).toUpperCase() + d.slice(1); };
    return html`${tile(ran + " of " + all.length, "sources backed up", "#/machines")}
      ${tile(sent.length ? fmtBytes(bytes) : "—", sent.length ? "new data sent offsite" : "new data sent offsite: no copy has recorded an amount yet", "#/activity")}
      ${tile(String(failed), failed === 1 ? "failed job" : "failed jobs", "#/activity")}
      ${tile(t ? day1(t.time) : "—", t ? (t.ok ? (t.file ? "last test restore, passed" : "last test restore, skipped: nothing to test yet") : "last test restore, failed") : "no test restore has run yet", "#/activity")}`;
  }
})();
