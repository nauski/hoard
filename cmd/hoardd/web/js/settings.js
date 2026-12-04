"use strict";
// settings.js: five pages, each saving only its own section.
// POST /api/config replaces every top-level section it contains wholesale and
// leaves the others alone, so a page posts exactly one section, built from the
// config as the server has it at that moment plus only the fields the page
// edits (the entries it only lists, such as retention.hosts, are carried through
// unchanged). Nothing is saved when the settings did not load.
(function () {
  route("/settings", () => location.replace("#/settings/keep"));
  route("/settings/:section", renderSection);

  const SECTIONS = [["keep", "How long backups are kept"], ["schedule", "Nightly schedule"], ["alerts", "Alerts"], ["kit", "Recovery kit"], ["login", "Dashboard login"]];
  const LEADS = {
    keep: "How many backups to keep, by age. The rules run after each copy offsite.",
    schedule: "When the server's own jobs run. Machines and folder sets have their times on their own pages.",
    alerts: "Where hoard tells you about trouble.",
    kit: "One plain-text file with everything needed to read the backups without hoard: the addresses, passwords and restore commands.",
    login: "Protects this dashboard and its whole API: browsing, downloads, deletes, settings and the recovery kit.",
  };
  const GONE = "not among today's machines or folder sets (its earlier backups may still exist)";

  // ---------- reading the forms ----------
  const n = id => { const x = parseInt($("#" + id).value, 10); return isNaN(x) ? 0 : x; };
  const keepBody = cfg => ({ retention: { keep_last: n("kLast"), keep_hourly: n("kHourly"), keep_daily: n("kDaily"),
    keep_weekly: n("kWeekly"), keep_monthly: n("kMonthly"), keep_yearly: n("kYearly"), keep_within: $("#kWithin").value.trim(),
    apply_to_hot: $("#kHot").checked, hosts: cfg.retention.hosts || {} } });
  const scheduleBody = cfg => ({ schedule: { mirror: $("#scMirror").value.trim(), check: $("#scCheck").value.trim(),
    check_weekday: $("#scWeekday").value === "" ? null : Number($("#scWeekday").value), verify: $("#scVerify").value.trim(),
    verify_weekday: $("#scVerifyWeekday").value === "" ? null : Number($("#scVerifyWeekday").value),
    stale_after: $("#scStale").value.trim(), stale_after_hosts: cfg.schedule.stale_after_hosts || {} } });
  function alertsBody() {
    const percent = n("anPercent"), hosts = {};
    $("#anHosts").value.split(",").map(x => x.trim()).filter(Boolean).forEach(x => {
      const i = x.lastIndexOf("="), name = x.slice(0, i).trim(), num = x.slice(i + 1).trim();
      if (i > 0 && name && /^\d+$/.test(num)) hosts[name] = { files: parseInt(num, 10), percent }; // checkAlerts refuses anything else before a save
    });
    return { alert: { webhook_url: $("#alWebhook").value.trim(), on_stale: $("#alOnStale").checked, on_failure: $("#alOnFailure").checked,
        failure_threshold: n("alThreshold") || 3 },
      anomaly: { files: n("anFiles"), percent, hosts },
      smtp: { host: $("#smHost").value.trim(), port: $("#smPort").value.trim(), username: $("#smUser").value.trim(),
        from: $("#smFrom").value.trim(), to: $("#smTo").value.trim(), password: $("#smPass").value } };
  }

  // What the page checks before it posts; "" = fine, otherwise the sentence to show.
  const whole = (id, what) => /^\d*$/.test($("#" + id).value.trim()) ? "" : what + " must be a whole number (or empty for 0).";
  function checkKeep() {
    for (const [id, what] of [["kLast", "Last"], ["kHourly", "Hourly"], ["kDaily", "Daily"], ["kWeekly", "Weekly"], ["kMonthly", "Monthly"], ["kYearly", "Yearly"]]) {
      const e = whole(id, what);
      if (e) return e;
    }
    return "";
  }
  const goDur = s => s === "" || /^(\d+(\.\d+)?(h|m|s|ms))+$/.test(s);
  function checkSchedule() {
    for (const [id, what] of [["scMirror", "Copy offsite at"], ["scCheck", "Integrity check at"], ["scVerify", "Test restore at"]]) {
      const t = $("#" + id).value.trim();
      if (t !== "" && !isHHMM(t)) return what + " must be a time as HH:MM, for example 02:30. Any other form never runs.";
    }
    if (!goDur($("#scStale").value.trim())) return "Overdue after must be hours and minutes such as 26h or 90m.";
    return "";
  }
  function checkAlerts() {
    for (const [id, what] of [["alThreshold", "The number of failures"], ["anFiles", "The number of files"], ["anPercent", "The share of files"]]) {
      const e = whole(id, what);
      if (e) return e;
    }
    if (n("anPercent") > 100) return "The share of files is a percent, at most 100.";
    for (const x of $("#anHosts").value.split(",").map(s => s.trim()).filter(Boolean)) {
      const i = x.lastIndexOf("=");
      if (i <= 0 || !x.slice(0, i).trim() || !/^\d+$/.test(x.slice(i + 1).trim())) return "Lower limits for single machines: write each as name=number, separated by commas (for example nas=2000, laptop=500). \"" + x + "\" does not fit.";
    }
    return "";
  }

  // A button that starts a request ignores a second click while the first is in flight.
  const flying = new Set();
  const guard = (key, fn) => async (...a) => {
    if (flying.has(key)) return;
    flying.add(key);
    try { return await fn(...a); } finally { flying.delete(key); }
  };

  const sideItems = cur => SECTIONS.map(([k, t]) => ({ href: link("settings", k), text: t, current: k === cur }));
  const side = cur => sideList("Settings", sideItems(cur), null, "One topic per page. Each page saves on its own, so a change here cannot disturb another section.");

  async function renderSection(v) {
    const sec = v.params.section, found = SECTIONS.find(s => s[0] === sec);
    flying.clear(); // a confirmation left open on the previous page never settles; do not let its key block this one
    const alive = () => !v.closed;
    if (!found) {
      setHTML(v.el, html`<div class="split">${side(sec)}<div class="page"><h1 class="title">Settings</h1><p class="lead">There is no such settings page. Choose one from the list.</p></div></div>`);
      return;
    }
    setHTML(v.el, html`<div class="split">${side(sec)}<div class="page">
      <header class="page-head"><div><h1 class="title">${found[1]}</h1><p class="lead">${LEADS[sec]}</p></div></header>
      <div id="sBody"><p class="empty">Loading…</p></div></div></div>`);
    let cfg = null;
    const paint = () => {
      const f = { keep: keepForm, schedule: scheduleForm, alerts: alertsForm, kit: kitForm, login: loginForm }[sec];
      setHTML($("#sForm"), f(cfg));
      if (sec === "schedule") night(cfg);
    };
    const load = async () => {
      setHTML($("#sBody"), html`<p class="empty">Loading…</p>`);
      try { cfg = await getConfig(); } catch (e) {
        if (v.closed) return;
        cfg = null;
        setHTML($("#sBody"), html`<p class="msg err">The settings did not load (${e.message}), so nothing can be saved. Reload the page.</p><div class="actions"><button class="btn pri" data-act="reload">Try again</button></div>`);
        return;
      }
      // Whether a machine still exists is told by the status; wait a moment for it, no longer.
      if (!S.status) await Promise.race([whenStatus(), new Promise(r => setTimeout(r, 3000))]);
      if (v.closed) return;
      setHTML($("#sBody"), html`<div id="sForm"></div><p class="msg" id="sMsg" role="status"></p>`);
      paint();
    };
    const doSave = () => save(sec, cfg, c => { cfg = c; paint(); }, alive);
    v.act("reload", () => load());
    v.act("save", guard("save", doSave));
    v.act("preview", guard("preview", () => preview(cfg, alive)));
    v.on("status", () => { if (!v.closed && !$("#sOver [data-ask]")) paintOver(cfg, sec, false); }); // the status tells which names still exist
    v.act("webhook-show", el => {
      const i = $("#alWebhook"), shown = i.type === "text";
      i.type = shown ? "password" : "text";
      el.textContent = shown ? "Show" : "Hide";
      el.setAttribute("aria-pressed", shown ? "false" : "true");
    });
    v.act("test-email", guard("save", async () => {
      if (!await doSave() || v.closed) return;
      say($("#sMsg"), "Sending…");
      try {
        const j = await postJSON("/api/config/test-email", undefined, { timeout: 0 });
        if (v.closed) return;
        if (j && j.ok) say($("#sMsg"), "Sent. Check the inbox of " + cfg.smtp.to + ".", "ok");
        else say($("#sMsg"), "Not sent: " + ((j && j.error) || "no reason given") + ". Check the mail server, port, user name and password, then try again.", "err");
      } catch (e) { if (!v.closed) say($("#sMsg"), "Not sent: " + e.message, "err"); }
    }));
    v.change("night", () => night(cfg));
    v.act("kit-download", guard("kit", async () => {
      const yes = await askConfirm($("#kitAsk"), { text: "The recovery kit contains your repository passwords and storage secrets in plain text. Store it in a password manager. Never share it. Anyone with this file can read or delete your backups. Download now?", yes: "Download", danger: true });
      if (v.closed) return;
      setHTML($("#kitAsk"), html``);
      if (yes) location.href = "/api/recovery-kit";
    }));
    v.act("kit-ack", guard("kit", async () => {
      say($("#sMsg"), "Saving…");
      try {
        cfg = await postJSON("/api/config/ack-kit");
        refreshStatus();
        if (v.closed) return;
        paint();
        say($("#sMsg"), "Noted. The kit no longer shows as out of date.", "ok");
      } catch (e) { if (!v.closed) say($("#sMsg"), "Not noted: " + e.message, "err"); }
    }));
    v.act("drop-override", el => guard("drop", async () => {
      const host = el.dataset.host, row = el.closest(".row");
      const isKeep = sec === "keep", key = isKeep ? "retention" : "schedule", field = isKeep ? "hosts" : "stale_after_hosts";
      const yes = await askConfirm(row, isKeep
        ? { text: "Remove the keep rule of " + host + "? Backups stored under " + host + " will follow the general rule from the next clean-up. If that rule keeps fewer backups, older ones of " + host + " are removed then.", yes: "Remove it", danger: true }
        : { text: "Remove the overdue limit of " + host + "? Only the overdue warning for " + host + " changes; no backup is touched.", yes: "Remove it" });
      if (v.closed) return;
      if (!yes) return paintOver(cfg, sec, true);
      try {
        const fresh = await getConfig();
        if (v.closed) return;
        if (!(fresh[key][field] || {})[host]) { cfg = fresh; paintOver(cfg, sec, true); return say($("#sMsg"), "That entry was already gone; nothing was changed.", "err"); }
        const map = Object.assign({}, fresh[key][field]);
        delete map[host];
        cfg = await postJSON("/api/config", { [key]: Object.assign({}, fresh[key], { [field]: map }) });
        if (v.closed) return;
        paintOver(cfg, sec, true);
        say($("#sMsg"), "Removed.", "ok");
      } catch (e) { if (v.closed) return; paintOver(cfg, sec, true); say($("#sMsg"), "Not removed: " + e.message, "err"); }
    })());
    await load();
  }

  function paintOver(cfg, sec, force) {
    const el = $("#sOver");
    if (!el || !cfg) return;
    (force ? setHTML : setHTMLIfChanged)(el, sec === "keep" ? overrides(cfg, cfg.retention.hosts, r => keepSentence(r)) : overrides(cfg, cfg.schedule.stale_after_hosts, d => "Overdue after " + shortDur(d) + "."));
  }

  // Saves the page's own section. Returns true when it was saved. onSaved(newConfig) repaints.
  async function save(sec, cfg, onSaved, alive) {
    const msg = $("#sMsg");
    if (!cfg) return say(msg, "Not saved: the settings did not load. Reload the page.", "err"), false;
    let bad = "";
    if (sec === "login") {
      const a = $("#lgPw").value, b = $("#lgPw2").value;
      if (!a) bad = "Type the new password first. An empty password is not saved.";
      else if (a !== b) bad = "The two passwords are not the same. Type it again in both fields.";
    } else bad = { keep: checkKeep, schedule: checkSchedule, alerts: checkAlerts }[sec]();
    if (bad) return say(msg, "Not saved: " + bad, "err"), false;
    say(msg, "Saving…");
    try {
      const fresh = await getConfig(); // the section as the server has it right now
      if (!alive()) return false;
      if (sec === "schedule" && parseDur($("#scStale").value) === 0 && parseDur(fresh.schedule.stale_after) > 0) {
        say(msg, "");
        const yes = await askConfirm($("#scAsk"), { text: "\"Overdue after\" is " + shortDur(fresh.schedule.stale_after) + " now. Saved empty, no machine or folder set is ever marked overdue or alerted, except those with their own limit. Save it empty?", yes: "Save it empty" });
        if (!alive()) return false;
        setHTML($("#scAsk"), html``);
        if (!yes) return say(msg, "Not saved: \"Overdue after\" was left as it was.", "err"), false;
        say(msg, "Saving…");
      }
      const body = sec === "login" ? { dashboard_password: $("#lgPw").value } : { keep: keepBody, schedule: scheduleBody, alerts: alertsBody }[sec](fresh);
      const next = await postJSON("/api/config", body, { timeout: 0 });
      if (!alive()) return false;
      onSaved(next);
      say($("#sMsg"), sec === "login" ? "Saved. The browser asks for it from now on (any user name)."
        : "Saved." + (sec === "keep" ? " Nothing was removed yet: old backups are cleared with the next copy offsite." : ""), "ok");
      return true;
    } catch (e) {
      if (!alive()) return false;
      say(msg, "Not saved: " + e.message + (e.network ? ". Nothing was changed; try again when the server answers." : ""), "err");
      return false;
    }
  }

  // ---------- small pieces ----------
  const field = (id, label, val, extra) => html`<label class="field">${label}<input id="${id}" value="${val}" ${raw(extra || "")}></label>`;
  const numField = (id, label, val, hint) => html`<label class="field">${label}<input id="${id}" inputmode="numeric" value="${val || 0}">${hint ? html`<span class="hint">${hint}</span>` : ""}</label>`;
  // Which of the names still exist is told by the status; until it is known no name is called gone and nothing can be removed.
  function overrides(cfg, map, text) {
    const known = !!S.status, st = (S.status && S.status.clients) || {};
    const folders = (cfg.server_folders || []).map(f => f.name);
    const names = Object.keys(map || {}).sort();
    if (!names.length) return html`<p class="hint">No machine or folder set has its own rule.</p>`;
    const check = known ? "" : S.statusError ? "Could not check which of these still exist: " + S.statusError : "Checking which of these still exist…";
    return html`${check ? html`<p class="hint">${check}</p>` : ""}<div class="rows">${names.map(h => {
      const isFolder = folders.includes(h), exists = isFolder || Object.values(st).some(c => c.hostname === h && c.kind !== "server");
      const gone = known && !exists;
      return html`<div class="row"><span class="grow">${known && exists ? html`<a href="${link(isFolder ? "folders" : "machines", h)}">${h}</a>` : html`<span class="mono">${h}</span>`}${gone ? html` <span class="meta">${GONE}</span>` : ""}
        <span class="meta">${known ? (isFolder ? "folder set" : exists ? "machine" : "") : ""}</span><br>${text(map[h])}</span>
        ${gone ? html`<button class="btn small danger" data-act="drop-override" data-host="${h}">Remove</button>` : ""}</div>`;
    })}</div>`;
  }

  // ---------- how long backups are kept ----------
  function keepForm(cfg) {
    const r = cfg.retention || {};
    const f = (id, label, val, words) => html`<label class="field">${label}<input id="${id}" inputmode="numeric" value="${val || 0}"><span class="hint">${words}</span></label>`;
    return html`<div class="card"><div class="form"><div class="fields">
        ${f("kLast", "Last", r.keep_last, "Keep the newest N backups, whatever their age.")}
        ${f("kHourly", "Hourly", r.keep_hourly, "Keep one backup for each of the last N hours.")}
        ${f("kDaily", "Daily", r.keep_daily, "Keep one backup for each of the last N days.")}
        ${f("kWeekly", "Weekly", r.keep_weekly, "Keep one backup for each of the last N weeks.")}
        ${f("kMonthly", "Monthly", r.keep_monthly, "Keep one backup for each of the last N months.")}
        ${f("kYearly", "Yearly", r.keep_yearly, "Keep one backup for each of the last N years.")}
        <label class="field">Everything within<input id="kWithin" value="${r.keep_within || ""}" placeholder="48h"><span class="hint">Keeps every backup made this long before the machine's newest one. Written as 48h, 7d or 1y6m; empty = off.</span></label></div>
      <p class="hint">A backup is kept when any of these rules wants it.</p>
      <label class="check"><input type="checkbox" id="kHot"${r.apply_to_hot ? raw(" checked") : ""}><span>Also remove old backups from the copy on this server</span></label>
      <p class="hint">Off: the rules apply offsite only. On: they apply on this server as well.</p>
      <div><div class="cap spaced">Different rules</div><div id="sOver">${overrides(cfg, r.hosts, x => keepSentence(x))}</div>
        <p class="hint">Rules for one machine or folder set are set on its page.</p></div>
      <div class="note">Saving does not delete anything. Old backups are removed when the nightly copy offsite runs. Preview shows what that would remove with these numbers.</div>
      <div class="actions"><button class="btn pri" data-act="save">Save</button><button class="btn" data-act="preview">Preview what would be removed</button></div>
      <div id="sPreview" role="status"></div></div></div>
      <details class="more"><summary>How this works</summary><div class="more-body">
        <p>All zero and empty: every backup is kept.</p>
        <p>"Everything within" counts back from the machine's newest backup, not from today: with 7d, a machine whose newest backup is from 1 March keeps everything from 22 February on, even if it never backs up again.</p>
        <p>With "Also remove old backups from the copy on this server" off, every backup stays on this server and the rules apply offsite only. On, the next copy offsite removes what the rules no longer need here as well (Preview shows it).</p></div></details>`;
  }
  async function preview(cfg, alive) {
    const out = $("#sPreview"), bad = checkKeep();
    if (!cfg) return say($("#sMsg"), "The settings did not load, so there is nothing to preview. Reload the page.", "err");
    if (bad) return setHTML(out, html`<p class="msg err">${bad}</p>`);
    setHTML(out, html`<p class="empty">Looking at every storage… this can take a while.</p>`);
    let j;
    try { j = await postJSON("/api/config/retention-preview", keepBody(cfg).retention, { timeout: 0 }); } catch (e) {
      if (!alive()) return;
      return setHTML(out, html`<p class="msg err">The preview did not finish: ${e.message}. Nothing was removed. Try again.</p>`);
    }
    if (!alive()) return;
    const byHost = list => { const m = {}; (list || []).forEach(s => { m[s.hostname] = (m[s.hostname] || 0) + 1; }); return Object.entries(m).map(([h, c]) => h + ": " + c).join(", "); };
    const lines = list => html`<div class="rows">${(list || []).slice(0, 20).map(s => html`<div class="row"><span class="mono">${s.short_id}</span><span>${s.hostname}</span><span class="meta">${fmtWhen(s.time)}</span></div>`)}
      ${(list || []).length > 20 ? html`<div class="row"><span class="meta">and ${(list || []).length - 20} more</span></div>` : ""}</div>`;
    const offsite = j.offsite || [];
    setHTML(out, html`<div class="note"><p>Preview only: nothing was removed.</p></div>
      ${offsite.map(o => o.error ? html`<p class="msg err">${o.label}: could not be read: ${plainMsg(o.error)} The storage may be unreachable: look at it on the <a href="#/storage">Storage page</a>.</p>`
        : html`<div><strong>${o.label}</strong>: would remove ${plural(o.count, "backup", "backups")}${o.count ? " (" + byHost(o.snapshots) + ")" : ""}${o.count ? lines(o.snapshots) : ""}</div>`)}
      ${!offsite.length ? html`<p class="empty">No offsite storage is set up, so there is nothing to preview there.</p>` : ""}
      ${j.hot_count !== undefined && j.hot_count !== null ? html`<div><strong>This server</strong>: would remove ${plural(j.hot_count, "backup", "backups")}${j.hot_count ? " (" + byHost(j.hot_snapshots) + ")" : ""}${j.hot_count ? lines(j.hot_snapshots) : ""}</div>` : ""}`);
  }

  // ---------- nightly schedule ----------
  function timeField(id, label, val, hint) {
    const odd = val && !isHHMM(val);
    return html`<div class="field"><label for="${id}">${label}</label>
      <input id="${id}" inputmode="numeric" placeholder="HH:MM" autocomplete="off" value="${val || ""}" data-change="night">
      <span class="hint">${odd ? html`<span class="wait">This time is not in HH:MM form, so it never runs. Enter it as HH:MM.</span> ` : ""}${hint}</span></div>`;
  }
  function scheduleForm(cfg) {
    const s = cfg.schedule || {}, wd = s.check_weekday, vd = s.verify_weekday;
    return html`<div class="card"><div class="form"><div class="fields">
        ${timeField("scMirror", "Copy offsite at", s.mirror, "Machines go offsite at this time. Empty = never.")}
        ${timeField("scCheck", "Integrity check at", s.check, "Reads the offsite storages to prove they are intact. Empty = never.")}
        <label class="field">Integrity check on<select id="scWeekday" data-change="night"><option value=""${wd === null || wd === undefined ? raw(" selected") : ""}>every day</option>
          ${DAYS.map((d, i) => html`<option value="${i}"${wd === i ? raw(" selected") : ""}>${d}</option>`)}</select></label>
        ${timeField("scVerify", "Test restore at", s.verify, "Restores sampled files from every storage and compares them with the originals. Empty = off.")}
        <label class="field">Test restore on<select id="scVerifyWeekday" data-change="night"><option value=""${vd === null || vd === undefined ? raw(" selected") : ""}>every day</option>
          ${DAYS.map((d, i) => html`<option value="${i}"${vd === i ? raw(" selected") : ""}>${d}</option>`)}</select></label>
        <label class="field">Overdue after<input id="scStale" value="${shortDur(s.stale_after)}" placeholder="26h"><span class="hint">A machine or folder set without a newer backup is marked overdue and, when "Alert when a backup is overdue" is on, alerted once. For example 26h. Leaving it empty turns the overdue warning off for every machine and folder set without its own limit (below).</span></label></div>
      <p class="hint">Times are the server's local time and must be written HH:MM; the server runs nothing at any other form.</p>
      <div><div class="cap">The night, in time order</div><div id="sNight"></div></div>
      <div><div class="cap">Different overdue limits</div><div id="sOver">${overrides(cfg, s.stale_after_hosts, d => "Overdue after " + shortDur(d) + ".")}</div>
        <p class="hint">The limit of one machine or folder set is set on its page.</p></div>
      <div class="actions"><button class="btn pri" data-act="save">Save</button></div><div id="scAsk"></div></div></div>`;
  }
  // The night as the form stands now, with each folder set's own time from the config.
  function night(cfg) {
    const el = $("#sNight");
    if (!el || !cfg) return;
    const val = id => $("#" + id).value.trim(), ev = [], never = [];
    const add = (id, text) => { const t = val(id); if (!t) return; if (isHHMM(t)) ev.push({ t, text }); else never.push(text); };
    add("scMirror", "Machines go offsite");
    const wd = val("scWeekday");
    add("scCheck", "Integrity check, " + (wd === "" ? "every day" : "on " + DAYS[Number(wd)] + "s only"));
    const vd = val("scVerifyWeekday");
    add("scVerify", "Test restore, " + (vd === "" ? "every day" : "on " + DAYS[Number(vd)] + "s only"));
    (cfg.server_folders || []).forEach(f => {
      if (!f.schedule) return;
      if (isHHMM(f.schedule)) ev.push({ t: f.schedule, text: f.name + " (folder set) goes offsite", href: link("folders", f.name) });
      else never.push(f.name + " (folder set)");
    });
    ev.sort((a, b) => a.t < b.t ? -1 : a.t > b.t ? 1 : 0);
    const clash = new Set(ev.filter((e, i) => ev.some((o, j) => j !== i && o.t === e.t)).map(e => e.t));
    setHTML(el, html`${ev.length ? html`<div class="rows">${ev.map(e => html`<div class="row"><span class="mono">${e.t}</span><span class="grow">${e.href ? html`<a href="${e.href}">${e.text}</a>` : e.text}</span>${clash.has(e.t) ? html`<span class="wait">same time as another job</span>` : ""}</div>`)}</div>`
      : html`<p class="empty">Nothing is scheduled at a time of day.</p>`}
      ${clash.size ? html`<p class="wait">Jobs at the same time slow each other down. Move one of them.</p>` : ""}
      ${never.length ? html`<p class="wait">Never runs (the time is not HH:MM): ${listWords(never)}.</p>` : ""}
      <p class="hint">Machines back up at their own times, set on each machine's page.</p>`);
  }

  // ---------- alerts ----------
  function alertsForm(cfg) {
    const a = cfg.alert || {}, an = cfg.anomaly || {}, sm = cfg.smtp || {};
    const hosts = Object.entries(an.hosts || {}).map(([h, x]) => h + "=" + (x.files || 0)).join(", ");
    return html`<div class="section"><div class="card"><div class="cap">Where and when</div><div class="form">
        <div class="field wide"><label for="alWebhook">Webhook address</label>
          <input id="alWebhook" type="password" value="${a.webhook_url || ""}" placeholder="ntfy.sh/your-topic" autocomplete="off" spellcheck="false">
          <span class="hint">Every alert is sent here. Hidden until you press Show, as it can contain a secret token. Empty = no webhook.</span>
          <div class="actions"><button type="button" class="btn small" data-act="webhook-show" aria-pressed="false">Show</button></div></div>
        <label class="check"><input type="checkbox" id="alOnStale"${a.on_stale ? raw(" checked") : ""}><span>Alert when a backup is overdue</span></label>
        <p class="hint">Sent once when a machine or folder set goes past its overdue limit. Off: no overdue alert.</p>
        <label class="check"><input type="checkbox" id="alOnFailure"${a.on_failure ? raw(" checked") : ""}><span>Alert when backups keep failing</span></label>
        <p class="hint">A failed backup is reported once it has failed the number below in a row; two kinds are reported at once. Off: none of these alerts is sent.</p>
        <div class="fields"><label class="field">After this many failures in a row<input id="alThreshold" inputmode="numeric" value="${a.failure_threshold || 3}"><span class="hint">Failures of the same machine, or of the same folder set to the same storage. Default 3.</span></label></div></div></div>
      <details class="more"><summary>How this works</summary><div class="more-body">
        <p>The webhook address can contain a secret token, so it is hidden until you press Show. hoard sends each alert to it, and to the e-mail address below if one is set; with neither, nothing is sent. It works with ntfy, Discord-compatible relays and most others. Saving with it empty removes the stored address.</p>
        <p>The overdue alert is sent once when a machine or folder set goes past its overdue limit (see Nightly schedule), and not again until it has backed up and gone overdue again. With no limit set there, nothing is ever overdue and nothing is sent.</p>
        <p>A failed backup is reported once the number of failures below is reached, and again only after a success has reset the count; the count applies to every failure except the two reported at once. Two kinds of failure are reported the first time they happen, with no counting: a folder set that backed up nothing (no files found), and a folder set whose folder is missing, lies outside the source root or is a link (the same cause is not repeated while it stays the same). With the switch off, none of these alerts is sent.</p>
        <p>Separate warning, with no switch: when a machine's latest backup lacks a folder this server requires of it, one alert is sent the first time hoard notices it, after the requirement was saved. It is sent whatever the two switches say and cannot be turned off here.</p>
        <p>Also never switched off here: a failed copy offsite, a failed clean-up of old backups, a failed integrity check (each time it happens), and files that disappeared from a backup (unless both limits below are 0).</p></div></details>
      <div class="card"><div class="cap">Files disappeared</div><div class="form"><div class="fields">
        ${numField("anFiles", "Number of files", an.files, "Alert and keep the earlier backup when at least this many files are gone. 0 = off.")}
        ${numField("anPercent", "Share of the files (percent)", an.percent, "Or when this share of them is gone. 0 = off.")}
        <label class="field wide">Lower limits for single machines<input id="anHosts" value="${hosts}" placeholder="host=2000, other=500" spellcheck="false">
          <span class="hint">Written as name=number, separated by commas. The share above applies to them too.</span></label></div></div></div>
      <details class="more"><summary>How this works</summary><div class="more-body">
        <p>A backup with that many fewer files than the one before is flagged: you are alerted and the earlier backup is kept until you decide.</p>
        <p>The lower limits are for a machine where losing one project is already too much. 0 in the number fields = off.</p></div></details>
      <div class="card"><div class="cap">E-mail</div><div class="form"><div class="fields">
        ${field("smHost", "Mail server", sm.host || "", 'placeholder="smtp.example.com"')}${field("smPort", "Port", sm.port || "", 'inputmode="numeric" placeholder="587"')}
        ${field("smUser", "User name", sm.username || "", 'autocomplete="off"')}
        <label class="field">Password (${sm.password_set ? "set" : "not set"})<input id="smPass" type="password" autocomplete="new-password" placeholder="${sm.password_set ? "unchanged" : ""}"><span class="hint">Empty keeps the stored password; it cannot be cleared here.</span></label>
        ${field("smFrom", "From", sm.from || "", 'placeholder="hoard@example.com"')}${field("smTo", "To", sm.to || "", 'placeholder="you@example.com"')}</div>
        <p class="hint">Sent with the same alerts as the webhook. Empty mail server, From or To = no e-mail.</p></div></div>
      <div class="actions"><button class="btn pri" data-act="save">Save</button><button class="btn" data-act="test-email">Send a test e-mail</button></div>
      <p class="hint">The test e-mail saves this page first, then sends with what is saved.</p></div>`;
  }

  // ---------- recovery kit ----------
  function kitForm(cfg) {
    return html`<div class="card"><div class="note"><strong>Why it matters.</strong> The offsite copies are encrypted. Without the passwords in this kit they cannot be read if this server is lost, not even by hoard.</div>
      ${cfg.recovery_kit_ack ? html`<p class="msg ok">You confirmed that you saved the current kit.</p>`
        : html`<p class="wait">The kit changed since you last saved it (a storage or a password was added or changed). Download it again.</p>`}
      <div class="actions"><a class="btn pri" href="/api/recovery-kit" download data-act="kit-download">Download the recovery kit</a>
        <button class="btn" data-act="kit-ack">I have saved it safely</button></div>
      <div id="kitAsk"></div>
      <p class="hint">Keep it in a password manager, not on this server. After you download it, press "I have saved it safely" so this page stops warning you.</p></div>`;
  }

  // ---------- dashboard login ----------
  function loginForm(cfg) {
    return html`<div class="card">${cfg.dashboard_password_set ? html`<p class="msg ok">A password is set.</p>`
        : html`<p class="wait">No password is set: anyone who can reach this page can read and delete every backup.</p>`}
      <div class="form"><div class="fields">
        <label class="field">New password<input id="lgPw" type="password" autocomplete="new-password"></label>
        <label class="field">Repeat it<input id="lgPw2" type="password" autocomplete="new-password"></label></div>
        <p class="hint">After you save it, the browser asks for the password again (use any user name). An empty password is not saved.</p>
        <div class="actions"><button class="btn pri" data-act="save">${cfg.dashboard_password_set ? "Change the password" : "Set the password"}</button></div></div>
      <p class="hint">To remove the password, delete <span class="mono">dashboard_password</span> from the config file on the server and restart hoard.</p></div>`;
  }
})();
