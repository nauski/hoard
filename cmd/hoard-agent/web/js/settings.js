"use strict";
// settings.js: Settings. Where this machine backs up to, its folders and skip
// rules, the schedule, and what the server decides. One Save. Paths and
// names come from the filesystem and the server: html`` and showText only.
(function () {
  route("/settings", renderSettings);

  const T = showText;

  async function renderSettings(v) {
    setHTML(v.el, html`<header class="page-head"><div><h1 class="title">Settings</h1>
        <p class="lead">Where this machine sends its backups, what it backs up and when. Nothing changes until you press Save.</p></div></header>
      <p class="msg" id="sMsg" role="status"></p>
      <div class="section" id="sForm"><p class="empty">Loading…</p></div>`);
    let cfg;
    try { cfg = await getJSON("/api/config"); } catch (e) {
      if (v.closed) return;
      setHTML($("#sForm"), html`<div class="attention bad"><h2>The settings could not be read</h2><p>${T(e.message)}</p><p>The agent may have stopped. Reload the page; if it stays like this, look at the agent's log.</p><div class="actions"><button type="button" class="btn" data-act="retry">Try again</button></div></div>`);
      v.act("retry", () => go("#/settings"));
      return;
    }
    await whenStatus();
    if (v.closed) return;
    const L = { paths: [...(cfg.paths || [])], excludes: [...(cfg.excludes || [])] };
    let offKey = null, saving = false;

    setHTML($("#sForm"), html`
      <section class="card" aria-label="The server"><h2>The server</h2>
        <div class="fields">
          <label class="field wide">Where backups are stored (address)<input id="sRepo" value="${cfg.repository || ""}" autocomplete="off" spellcheck="false"></label>
          <p class="hint wide">The storage on your hoard server that this machine sends its backups to. The address starts with <code>rest:</code>, followed by the server's name and port and a path.</p>
          <label class="field wide">The server's web address<input id="sServer" value="${cfg.server_url || ""}" autocomplete="off" spellcheck="false"></label>
          <p class="hint wide">Used to delete backups and to report progress to the server. Leave it empty to keep the current one; when none is set the agent works it out from the storage address above (the same server, port 8080).</p>
          <label class="field wide">Password file<input id="sPw" value="${cfg.password_file || ""}" autocomplete="off" spellcheck="false" placeholder="/run/secrets/hoard_hot_password"></label>
          <p class="hint wide">The file that contains the backup password. Leave it empty to use the password in the agent's environment (<code>RESTIC_PASSWORD</code>).</p>
        </div></section>
      <section class="card" aria-label="When"><h2>When</h2>
        <div class="fields">
          <label class="field">Backup schedule<input id="sSched" value="${cfg.schedule || ""}" autocomplete="off" spellcheck="false" placeholder="21:00 or 1h"></label>
          <label class="field">Upload speed limit (KiB/s, 0 = no limit)<input id="sUp" type="number" min="0" value="${cfg.limit_upload_kibps || 0}"></label>
          <label class="field">Download speed limit (KiB/s, 0 = no limit)<input id="sDown" type="number" min="0" value="${cfg.limit_download_kibps || 0}"></label>
        </div>
        <p class="hint" id="sSchedHint"></p>
        <label class="check"><input id="sNotify" type="checkbox"${cfg.notify_desktop !== false ? raw(" checked") : ""}> Show a desktop message when a backup finishes</label>
        <p class="hint">The message needs a desktop session on this machine. Leave the schedule empty to back up only when you press Back up now.</p></section>
      <section class="card" aria-label="Offsite storage"><h2>Offsite storage</h2><div id="sOff"></div></section>
      <section class="card" id="sReq" aria-label="Required by the server" hidden></section>
      <section class="card" aria-label="Folders"><h2>Folders to back up</h2>
        <p class="hint">Everything inside these folders is backed up. Anything outside them is not.</p>
        <div id="sPaths" class="list"></div>
        <div class="edit-row"><input id="sPathNew" data-enter="add-path" placeholder="Type or paste a folder, for example /home/me/Documents" autocomplete="off" spellcheck="false" aria-label="A folder to add"><button type="button" class="btn" data-act="add-path">Add</button></div>
        <div class="actions"><button type="button" class="btn" data-act="pick-path">Choose a folder…</button></div></section>
      <section class="card" aria-label="Skip rules"><h2>Skip rules</h2>
        <p class="hint">Files and folders that match a rule are left out of the backup. <code>**/node_modules</code> skips every folder called node_modules, <code>*.tmp</code> skips temporary files, <code>/home/me/Downloads</code> skips one folder.</p>
        <div id="sExcl" class="list"></div>
        <div class="edit-row"><input id="sExclNew" data-enter="add-excl" placeholder="A rule to add, for example **/node_modules" autocomplete="off" spellcheck="false" aria-label="A skip rule to add"><button type="button" class="btn" data-act="add-excl">Add</button></div></section>
      <div class="actions"><button type="button" class="btn pri" data-act="save" id="sSave">Save settings</button><span class="msg" id="sSaveMsg" role="status"></span></div>`);

    // ----- the two lists -----
    const rowsOf = (kind, label) => L[kind].length ? html`${L[kind].map((x, i) => html`<div class="edit-row"><input data-list="${kind}" value="${x}" autocomplete="off" spellcheck="false" aria-label="${label}"><button type="button" class="btn small" data-act="del-row" data-kind="${kind}" data-i="${i}">Remove</button></div>`)}`
      : html`<p class="empty">${kind === "paths" ? "No folders yet. Add one below." : "No skip rules."}</p>`;
    // what is typed in the rows is kept when a row is added or removed
    const sync = () => { for (const k of ["paths", "excludes"]) { const ins = $$("input[data-list=" + k + "]"); if (ins.length === L[k].length) L[k] = ins.map(i => i.value); } };
    function paintLists() {
      setHTML($("#sPaths"), rowsOf("paths", "A folder"));
      setHTML($("#sExcl"), rowsOf("excludes", "A skip rule"));
    }
    const clean = a => a.map(x => x.trim()).filter(Boolean);
    const addTo = (kind, inputSel, toast) => {
      sync();
      const el = $(inputSel), val = el.value.trim();
      if (!val) { flash($("#sSaveMsg"), kind === "paths" ? "Type or paste a folder first, or use Choose a folder." : "Type a rule first.", "err"); return; }
      if (L[kind].includes(val)) { flash($("#sSaveMsg"), "That is already in the list.", "err"); return; }
      L[kind].push(val); el.value = ""; paintLists();
      flash($("#sSaveMsg"), toast, "");
    };
    paintLists();
    v.act("add-path", () => addTo("paths", "#sPathNew", "Folder added to the list. It is saved when you press Save settings."));
    v.enter("add-path", () => addTo("paths", "#sPathNew", "Folder added to the list. It is saved when you press Save settings."));
    v.act("add-excl", () => addTo("excludes", "#sExclNew", "Rule added to the list. It is saved when you press Save settings."));
    v.enter("add-excl", () => addTo("excludes", "#sExclNew", "Rule added to the list. It is saved when you press Save settings."));
    v.act("del-row", btn => { sync(); L[btn.dataset.kind].splice(Number(btn.dataset.i), 1); paintLists(); });
    v.act("pick-path", () => {
      sync();
      const have = new Set(clean(L.paths));
      return pickFolder({ title: "Choose the folders to back up", have, onPick: p => { if (!L.paths.includes(p)) { L.paths.push(p); paintLists(); flash($("#sSaveMsg"), "Added " + T(p) + ". It is saved when you press Save settings.", ""); } } });
    });

    // ----- what follows the status: offsite choices, what the server decides -----
    function paintStatus() {
      const st = S.status;
      if (!st || v.closed) return;
      const mg = st.config && st.config.remote_management && st.config.managed;
      // offsite storage: redrawn only when the server's list changes, so a tick not yet saved survives the refresh
      const stores = st.offsite_storages, srv = st.offsite_server || [], box = $("#sOff");
      const key = JSON.stringify([stores, srv]);
      if (stores === null || stores === undefined) {
        setHTMLIfChanged(box, html`<p class="empty">The agent has not reached the server since it started, so the server's storages are not known yet. Once it has, they are listed here. Nothing about offsite storage is changed when you save.</p>`);
      } else if (key !== offKey) {
        const mine = new Set(offKey === null ? ((st.config && st.config.offsite) || []) : $$("input[data-off]:checked:not(:disabled)").map(i => i.value));
        offKey = key;
        setHTML(box, stores.length ? html`<p class="hint">Offsite storage is a copy of your backups kept somewhere else. Tick the places the server should also copy this machine's backups to.</p>
          ${stores.map(o => { const req = srv.includes(o.id); return html`<label class="check${req ? " locked" : ""}"><input type="checkbox" data-off value="${o.id}"${req || mine.has(o.id) ? raw(" checked") : ""}${req ? raw(" disabled") : ""}><span>${T(o.label)}${req ? html` <span class="chip">required by the server</span>` : ""}</span></label>`; })}
          ${stores.some(o => srv.includes(o.id)) ? html`<p class="hint">A storage marked “required by the server” is ticked and cannot be changed here: the server decides it.</p>` : ""}`
          : html`<p class="empty">The server has no offsite storage.</p>`);
      }
      // the schedule is the server's when the server sets one
      const sched = mg && mg.schedule;
      const si = $("#sSched");
      if (si) { si.disabled = !!sched; $("#sSchedHint").textContent = sched ? "The server sets this machine's schedule to " + T(sched) + ", so the schedule field is not used. What you type is kept for when the server stops setting one." : ""; }
      const req = $("#sReq");
      if (mg) {
        const li = a => (a || []).length ? (a || []).map(x => html`<div class="mono">${T(x)}</div>`) : html`<p class="empty">none</p>`;
        req.hidden = false;
        setHTMLIfChanged(req, html`<h2>Required by the server</h2><p class="hint">The server decides part of what this machine backs up. The items below are always applied and cannot be changed here. Folders and skip rules you add on this page are used in addition.</p>
          <div class="cap">Folders it requires</div><div class="list">${li(mg.paths)}</div>
          <div class="cap">Skip rules it sets</div><div class="list">${li(mg.excludes)}</div>
          <div class="cap">Schedule</div><p>${mg.schedule ? html`<span class="mono">${T(mg.schedule)}</span>` : "The server does not set a schedule."}</p>
          ${(st.ignored_excludes || []).length ? html`<p class="wait">Some of your own skip rules are not used, because they could reach a folder the server requires. A rule only works under a folder that you added yourself and that is outside every required folder. Not used: <span class="mono">${st.ignored_excludes.map(T).join(", ")}</span></p>` : ""}`);
      } else req.hidden = true;
    }
    paintStatus();
    v.on("status", paintStatus);

    // ----- save -----
    v.act("save", async () => {
      if (saving) return;
      saving = true;
      sync();
      const m = $("#sSaveMsg");
      say(m, "Saving…");
      const lim = [$("#sUp").value, $("#sDown").value];
      if (!$("#sRepo").value.trim()) { say(m, "Not saved: the storage address is empty. Type where backups are stored. Nothing was changed.", "err"); saving = false; return; }
      if (lim.some(x => x !== "" && !(parseInt(x, 10) >= 0))) { say(m, "Not saved: a speed limit must be 0 or a positive number. Nothing was changed.", "err"); saving = false; return; }
      const body = { repository: $("#sRepo").value.trim(), server_url: $("#sServer").value.trim(), password_file: $("#sPw").value.trim(),
        schedule: $("#sSched").value.trim(), paths: clean(L.paths), excludes: clean(L.excludes),
        limit_upload_kibps: parseInt($("#sUp").value, 10) || 0, limit_download_kibps: parseInt($("#sDown").value, 10) || 0,
        notify_desktop: $("#sNotify").checked };
      const st = S.status;
      // a storage the server assigns is locked; it stays in the wish when it was already saved there
      if (st && st.offsite_storages) body.offsite = $$("input[data-off]:checked").filter(i => !i.disabled || ((st.config && st.config.offsite) || []).includes(i.value)).map(i => i.value);
      try {
        const saved = await postJSON("/api/config", body);
        L.paths = [...(saved.paths || [])]; L.excludes = [...(saved.excludes || [])]; paintLists();
        $("#sServer").value = saved.server_url || ""; // what the agent holds: an empty field keeps the saved address
        flash(m, "Saved. The new settings are used from the next backup." + (!body.server_url && saved.server_url ? " The server's web address was empty, so the address already set (" + T(saved.server_url) + ") is kept." : ""), "ok");
      } catch (e) { say(m, failText(e, "Not saved", "Nothing was changed."), "err"); }
      saving = false;
      refreshStatus();
    });
  }
})();
