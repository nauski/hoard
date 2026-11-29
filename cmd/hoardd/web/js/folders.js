"use strict";
// folders.js: folder sets of this server, backed up straight to offsite
// storage. Folder names and paths come from the server's filesystem: they are
// written with html`` or textContent and kept in dataset; the tree is built
// with the DOM API.
(function () {
  route("/folders", renderList);
  route("/folders/~new", v => renderSet(v, ""));
  route("/folders/:name", v => renderSet(v, v.params.name));

  const NO_ROOT = "No source root is configured, so no folders can be chosen. Set HOARD_SOURCE_ROOT on the server to the folder that contains them (in the container usually /sources, with each folder mounted read-only below it) and restart hoard. The README section \"Backing up the server's own folders\" shows how.";
  const why = e => e.network ? "the server did not answer" : e.message;
  const below = (p, parent) => p !== parent && p.startsWith(parent.replace(/\/+$/, "") + "/");

  function side(st, current, root) {
    const items = sources(st).folders.map(c => ({ href: link("folders", c.hostname), text: c.hostname, state: sourceState(c, st).state,
      meta: isZero(c.last_snapshot) ? "no backup" : fmtAgo(c.last_snapshot, true), current: c.hostname === current }));
    return sideList("Server folders", items, root ? { href: "#/folders/~new", text: "+ Add a folder set" } : null);
  }
  function sentence(c) {
    const s = [];
    if (c.busy) s.push("Backing up now.");
    if (!(c.offsite || []).length) return s.concat("Off: no storage is ticked, so it is not backed up.").join(" ");
    if (isZero(c.last_snapshot)) s.push("No backup yet.");
    else if (c.stale) s.push("Overdue: the last backup was " + fmtAgo(c.last_snapshot) + ".");
    else s.push("Backed up " + fmtAgo(c.last_snapshot) + ".");
    s.push("It goes straight to " + listWords(c.offsite.map(storageLabel)) + ".");
    return s.join(" ");
  }

  async function renderList(v) {
    setHTML(v.el, html`<p class="empty">Loading…</p>`);
    let cfg = null, err = "";
    try { cfg = await getConfig(); } catch (e) { err = e.message; }
    await whenStatus();
    if (v.closed) return;
    const paint = () => {
      const st = S.status, rows = sources(st).folders, root = cfg && cfg.source_root;
      setHTMLIfChanged(v.el, html`<header class="page-head"><div><h1 class="title">Server folders</h1>
          <p class="lead">Folders of this server itself, backed up straight to offsite storage on their own schedule, without a local copy.</p></div>
          ${root ? html`<div class="actions"><a class="btn pri" href="#/folders/~new">Add a folder set</a></div>` : ""}</header>
        ${cfg ? (root ? "" : html`<p class="note">${NO_ROOT}</p>`) : html`<p class="msg err">The settings could not be read (${err}). Reload the page.</p>`}
        <section class="card"><div class="rows">${rows.length ? rows.map(c => {
          const s = sourceState(c, st);
          return html`<a class="row" href="${link("folders", c.hostname)}">${dot(s.state)}<span class="grow"><strong>${c.hostname}</strong><br><span class="meta">${sentence(c)}</span></span><span class="meta">${isHHMM(c.schedule) ? "at " + c.schedule : "by hand"}</span></a>`;
        }) : html`<p class="empty">No folder set yet.</p>`}</div></section>`);
    };
    v.on("status", paint);
    paint();
  }

  async function renderSet(v, name) {
    setHTML(v.el, html`<p class="empty">Loading…</p>`);
    let cfg = null, loadErr = "";
    try { cfg = await getConfig(); } catch (e) { loadErr = e.message; }
    await whenStatus();
    if (v.closed) return;
    if (!cfg) { setHTML(v.el, html`<p class="msg err">The settings could not be read (${loadErr}). Reload the page; nothing can be changed until they load.</p>`); return; }
    const root = cfg.source_root || "";
    const saved = name ? (cfg.server_folders || []).find(f => f.name === name) : null;
    if (name && !saved) {
      setHTML(v.el, html`<div class="split">${side(S.status, name, root)}<div class="page"><h1 class="title">${name}</h1><p class="lead">No folder set called ${name} exists. <a href="#/folders">Back to the list</a>.</p></div></div>`);
      return;
    }
    const isNew = !saved;
    let sel = saved ? saved.paths.slice() : [];
    let snaps = [], snapsState = "loading", snapsErr = "", keepEditing = false;

    setHTML(v.el, html`<div class="split"><div id="fSide"></div><div class="page">
      <header class="page-head" id="fHead"></header>
      <div class="section" id="fAttention"></div>
      <section class="card" id="fEdit" aria-label="Folders, time and storages"></section>
      ${isNew ? "" : html`<div class="cards"><section class="card" id="fWhere" aria-label="Where it goes"></section><section class="card" id="fWhen" aria-label="When"></section></div>
      <section class="card" id="fRecent" aria-label="Recent backups"></section>`}
      <p class="msg" id="fMsg"></p></div></div>`);

    const row = () => (S.status.clients || {})[name] || { hostname: name, kind: "server", offsite: saved ? saved.storages : [] };

    function paintLive() {
      if (v.closed) return;
      const c = row();
      setHTMLIfChanged($("#fSide"), side(S.status, name, root));
      setHTMLIfChanged($("#fHead"), html`<div><h1 class="title">${isNew ? "New folder set" : name}</h1><p class="lead">${isNew ? "Save the folder set first; then it can be backed up." : sentence(c)}</p></div>
        ${isNew ? "" : html`<div class="actions"><button class="btn pri" data-act="backup">Back up now</button><a class="btn" href="${link("restore", name)}">Restore files</a><span class="msg backmsg" role="status"></span></div>`}`);
      const ids = (S.status.offsite || []).map(o => o.id).join(",");
      if (ids !== storeSig) syncStores(ids);
      if (isNew) return;
      setHTMLIfChanged($("#fAttention"), html`${attention(c)}`);
      setHTMLIfChanged($("#fWhere"), whereView(c));
    }

    function attention(c) {
      const out = [], a = c.anomaly, st = S.status;
      if (a) {
        const lock = /\block(ed)?\b/i.test(a.hold_error || "");
        out.push(html`<section class="attention" aria-label="Needs a look"><h2>${fmtNum(a.files_before - a.files_after)} files disappeared between two backups</h2>
          <p>The backup before had ${fmtNum(a.files_before)} files; the one of ${fmtWhen(a.at)} had ${fmtNum(a.files_after)}${a.storage ? " (found on " + storageLabel(a.storage) + ")" : ""}. That is usually a dataset that was not mounted or a changed exclude list. ${a.held ? "The earlier backup is being kept until you decide." : "The earlier backup is not protected yet; hoard keeps trying."}</p>
          ${!a.held && a.hold_error ? html`<p><strong>Blocked:</strong> ${lock ? "the earlier backup could not be marked as kept, because the storage is locked by a job that never finished." : "the earlier backup could not be marked as kept:"} <span class="mono">${a.hold_error}</span></p>` : ""}
          <div class="actions"><a class="btn warn" href="${withQuery(link("restore", name, a.new_id), { compare: a.prev_id })}">See what disappeared</a>
            ${lock ? html`<button class="btn warn" data-act="unlock">Clear the stale lock</button>` : ""}
            <button class="btn warn ghost" data-act="dismiss">It was intended, dismiss</button></div>
          <p class="msg" id="anMsg"></p><div id="anAsk"></div></section>`);
      }
      failedStorages(c, st).forEach(id => {
        const j = st.jobs["server-backup:" + name + "@" + id], n = ((st.outcomes || {})["server-backup:" + name + "@" + id] || {}).consecutive_failures || 1;
        out.push(html`<section class="attention bad"><h2>It could not go offsite to ${storageLabel(id)}${n > 1 ? ", " + n + " times in a row" : ""}</h2>
          ${j.message ? html`<p class="mono">${j.message}</p>` : html`<p>It failed without a message; <a href="#/activity">see its log under Activity</a>.</p>`}
          <p>${/no files found/i.test(j.message || "") ? "Nothing was backed up, so the empty backup was removed; the earlier backups are untouched. " : ""}The usual cause is a folder that is not mounted (a dataset that is empty or missing here), a folder outside the source root, a folder that became a link, or a storage that cannot be reached. Check the folders below and the mounts on this server, then press Back up now.</p>
          <div class="actions"><button class="btn warn" data-act="backup">Back up now</button><span class="msg backmsg" role="status"></span></div></section>`);
      });
      if (c.stale) out.push(html`<section class="attention bad"><h2>Overdue</h2><p>The last backup was ${fmtAgo(c.last_snapshot)}; the limit is ${limitText()}. Check its runs under <a href="#/activity">Activity</a>.</p></section>`);
      if (!(c.offsite || []).length) out.push(html`<section class="attention"><h2>Off</h2><p>No offsite storage is ticked for this folder set, so it is not backed up. Tick one below and save.</p></section>`);
      return out;
    }
    function limitText() {
      const own = (cfg.schedule.stale_after_hosts || {})[name];
      return own ? fmtGoDur(own) : fmtGoDur(cfg.schedule.stale_after) + " (the general rule)";
    }
    function whereView(c) {
      const st = S.status;
      return html`<div class="cap">Where it goes</div>
        ${(c.offsite || []).map(id => {
          const j = (st.jobs || {})["server-backup:" + name + "@" + id];
          const state = !j ? "idle" : !j.ok ? "bad" : /warning:/.test(j.message || "") ? "warn" : "ok";
          const text = !j ? "not run yet" : !j.ok ? "failed: " + (j.message || "it failed without a message; see its log") : "backed up " + fmtWhen(j.ended_at) + ((j.message || "").match(/warning: (.*)$/) ? " · " + j.message.match(/warning: (.*)$/)[1] : "");
          return html`<div class="row">${dot(state)}<span class="grow">${storageLabel(id)}</span><span class="meta">${text}</span></div>`;
        })}
        ${(c.offsite || []).length ? "" : html`<p class="hint">No storage is ticked.</p>`}
        <p class="hint">No copy on this server: these folders already are on it.</p>`;
    }

    // ----- the edit form -----
    function editView() {
      const f = saved || { name: "", paths: [], excludes: [], schedule: "", storages: [] };
      return html`<div class="cap">Folders, time and storages</div><div class="form"><div class="fields">
        ${isNew ? html`<label class="field">Name (a–z, 0–9 and -; it cannot be changed later)<input id="fsName" placeholder="e.g. truenas" autocomplete="off"></label>`
          : html`<div class="field">Name (fixed after the first save)<div class="mono">${f.name}</div></div>`}
        <label class="field">Back up at<input id="fsTime" inputmode="numeric" placeholder="HH:MM" autocomplete="off" value="${f.schedule || ""}"><span class="hint">A time of day such as 02:30. Empty = only with Back up now.</span></label>
        <div class="field wide"><span><strong>Folders</strong></span>
        ${root ? html`<label class="field wide">Paste a folder path, or several, one per line. Press Enter to add.<textarea id="fsPaste" rows="3" data-enter="paste" spellcheck="false" placeholder="${root}/…"></textarea></label>
          <div class="actions"><button class="btn pri small" data-act="paste">Add these folders</button></div>
          <div class="msg" id="fsPasteMsg" role="status"></div>`
          : html`<p class="note">${NO_ROOT}</p>`}
        <div class="rows" id="fsPaths"></div>
        ${root ? html`<span class="hint">Or browse this server's folders (tick to choose; a chosen folder includes everything below it)</span><div class="tree" id="fsTree"></div>` : ""}</div>
        <label class="field wide">Excludes (one pattern per line)<textarea id="fsEx">${(f.excludes || []).join("\n")}</textarea></label>
        <div class="field wide"><span>Offsite storages (none ticked = the set is off)</span><div id="fsStores">${storesView(f.storages || [])}</div></div>
        </div>
        <div class="actions"><button class="btn pri" data-act="save">Save</button>${isNew ? "" : html`<button class="btn danger" data-act="remove">Remove</button>`}</div>
        <div id="fsAsk"></div><p class="msg" id="fsSaveMsg"></p></div>`;
    }
    function storesView(ticked) {
      const stores = cfg.offsite || [];
      return stores.length ? stores.map(o => html`<label class="check"><input type="checkbox" class="fsStore" data-id="${o.id}"${ticked.includes(o.id) ? raw(" checked") : ""}> ${o.label}</label>`)
        : html`<p class="hint">No offsite storage exists yet. <a href="#/storage/new">Add one</a>.</p>`;
    }
    // A storage added or removed elsewhere since the page loaded: re-read the config and repaint the boxes, keeping the ticks.
    let storeSig = ((S.status && S.status.offsite) || []).map(o => o.id).join(",");
    async function syncStores(ids) {
      storeSig = ids;
      try { cfg = await getConfig(); } catch (e) { storeSig = ""; return; }
      if (v.closed || !$("#fsStores")) return;
      setHTML($("#fsStores"), storesView($$(".fsStore").filter(x => x.checked).map(x => x.dataset.id)));
    }
    function paintPaths() {
      setHTML($("#fsPaths"), sel.length ? html`${sel.map(p => html`<div class="row"><span class="grow mono">${p}</span><button class="btn small" data-act="unpick" data-path="${p}">Remove</button></div>`)}`
        : html`<p class="empty">No folder chosen yet.</p>`);
      syncTree();
    }
    function addPath(p) {
      if (sel.some(s => s === p || below(p, s))) return false; // already covered
      sel = sel.filter(s => !below(s, p)).concat(p);
      return true;
    }
    // One tree row: open button, tick box, the folder's name (textContent).
    function treeNode(d) {
      const node = document.createElement("div");
      node.className = "tree-node";
      node.dataset.path = d.path;
      const rowEl = document.createElement("div");
      rowEl.className = "tree-row";
      const open = document.createElement("button");
      open.type = "button";
      open.className = "btn small open";
      open.dataset.act = "open";
      open.textContent = "▸";
      open.setAttribute("aria-label", "Show the folders inside " + d.name);
      const lab = document.createElement("label");
      lab.className = "check";
      const box = document.createElement("input");
      box.type = "checkbox";
      box.dataset.change = "pick";
      const nm = document.createElement("span");
      nm.className = "mono";
      nm.textContent = d.name;
      lab.append(box, nm);
      rowEl.append(open, lab);
      const kids = document.createElement("div");
      kids.className = "tree-kids";
      kids.hidden = true;
      node.append(rowEl, kids);
      return node;
    }
    // The "loaded" mark is set only on success, so a failed listing can be tried again.
    async function loadDir(box, dir) {
      if (box.dataset.busy) return;
      box.dataset.busy = "1";
      box.textContent = "Loading…";
      try {
        const j = await getJSON(qs("/api/server/browse", { dir }), { timeout: 0 });
        box.textContent = "";
        box.dataset.loaded = "1";
        if (!(j.dirs || []).length) { box.textContent = "No folders inside."; return; }
        j.dirs.forEach(d => box.appendChild(treeNode(d)));
        syncTree();
      } catch (e) {
        if (!v.closed) setHTML(box, html`<p class="msg err">The folders inside could not be listed: ${why(e)}.</p><button type="button" class="btn small" data-act="retry-dir">Try again</button>`);
      } finally { delete box.dataset.busy; }
    }
    function syncTree() {
      $$("#fsTree .tree-node").forEach(node => {
        const p = node.dataset.path, box = node.querySelector("input[data-change=pick]");
        const covered = sel.some(s => below(p, s));
        box.checked = covered || sel.includes(p);
        box.disabled = covered;
        node.firstElementChild.classList.toggle("covered", covered);
      });
    }
    function formSet() {
      return { name: isNew ? $("#fsName").value.trim() : saved.name, paths: sel.slice(), excludes: lines($("#fsEx").value),
        schedule: $("#fsTime").value.trim(), storages: $$(".fsStore").filter(x => x.checked).map(x => x.dataset.id) };
    }
    const dirty = () => isNew || JSON.stringify(formSet()) !== JSON.stringify({ name: saved.name, paths: saved.paths, excludes: saved.excludes || [], schedule: saved.schedule || "", storages: saved.storages || [] });
    // change(list) returns the new list, or null when nothing is to be posted.
    async function postSets(change) {
      const fresh = await getConfig();
      const list = change(fresh.server_folders || []);
      if (!list) return false;
      await postJSON("/api/config", { server_folders: list });
      return true;
    }
    let saving = false;
    async function save(asNew) {
      const f = formSet(), m = $("#fsSaveMsg");
      if (saving) return false;
      if (!f.name) { say(m, "Give the folder set a name first.", "err"); return false; }
      if (!f.paths.length) { say(m, "Choose at least one folder first.", "err"); return false; }
      if (f.schedule !== "" && !isHHMM(f.schedule)) { say(m, "Not saved: \"Back up at\" must be a time as HH:MM, for example 02:30 (two digits, a colon, two digits, 00:00 to 23:59). Leave it empty to back up only with Back up now.", "err"); return false; }
      saving = true;
      try {
        const done = await postSets(list => isNew || asNew ? list.concat([f]) : list.some(x => x.name === f.name) ? list.map(x => x.name === f.name ? f : x) : null);
        if (!done) {
          say(m, "", "err");
          setHTML(m, html`This folder set was removed in the meantime. Nothing was saved. <button class="btn small" data-act="save-new">Save it as a new set</button> <a class="btn small" href="#/folders">Back to the list</a>`);
          return false;
        }
      } catch (e) { say(m, "Not saved: " + e.message, "err"); return false; }
      finally { saving = false; }
      await refreshStatus();
      if (isNew || asNew) { go(link("folders", f.name)); return true; }
      say(m, "Saved.", "ok");
      saved.paths = f.paths; saved.excludes = f.excludes; saved.schedule = f.schedule; saved.storages = f.storages;
      try { cfg = await getConfig(); } catch (e) { /* the cards keep the last values */ }
      if (!v.closed) { paintLive(); setHTML($("#fWhen"), whenView()); }
      return true;
    }

    v.act("save", () => save());
    v.act("save-new", () => save(true));
    v.act("remove", async () => {
      const where = (saved.storages || []).map(storageLabel);
      const yes = await askConfirm($("#fsAsk"), { yes: "Remove it", danger: true,
        text: 'Remove the folder set "' + name + '" from hoard? ' + (where.length ? "The backups already offsite are not deleted; they stay on " + listWords(where) + "." : "Its backups are not deleted.") });
      setHTML($("#fsAsk"), html``);
      if (!yes) return;
      try { await postSets(list => list.filter(x => x.name !== name)); await refreshStatus(); go("#/folders"); }
      catch (e) { say($("#fsSaveMsg"), "Not removed: " + e.message, "err"); }
    });
    let starting = false;
    v.act("backup", async el => {
      const m = el.closest(".actions").querySelector(".backmsg"), f = formSet();
      if (starting) return;
      if (!f.storages.length) { say(m, "No offsite storage is ticked for this folder set, so it is not backed up. Tick one below and save.", "err"); return; }
      if (dirty()) { say(m, "Save your changes first.", "err"); return; }
      say(m, "");
      starting = true;
      try { await postJSON(qs("/api/actions/server-backup", { name })); go("#/activity"); }
      catch (e) { say($("#fMsg"), e.status === 409 ? "Another job is running (" + e.message + "). Try again when it has finished; the status bar shows it." : "Not started: " + e.message, "err"); }
      finally { starting = false; }
    });
    let pasting = false;
    v.act("paste", async () => {
      const box = $("#fsPaste"), msg = $("#fsPasteMsg");
      if (pasting) return;
      const want = Array.from(new Set(lines(box.value))), bad = [], seen = new Set(), found = [], before = sel.slice();
      let down = "";
      if (!want.length) { say(msg, "Paste a path first.", "err"); return; }
      pasting = true;
      try {
        for (let i = 0; i < want.length; i++) {
          if (v.closed) return;
          say(msg, "Checking " + (i + 1) + " of " + want.length + "…");
          const p = want[i];
          try {
            const r = await getJSON(qs("/api/server/check", { path: p }), { timeout: 0 });
            if (r.ok) { addPath(r.path); found.push(r.path); seen.add(p); } else { bad.push({ p, why: r.error }); seen.add(p); }
          } catch (e) {
            if (e.network) { down = why(e); break; } // the lines not checked yet stay in the field
            bad.push({ p, why: e.message }); seen.add(p);
          }
        }
      } finally { pasting = false; }
      // keep what was typed meanwhile: remove only the lines that were accepted
      const okSet = new Set(want.filter(p => seen.has(p) && !bad.some(b => b.p === p)));
      box.value = box.value.split("\n").filter(l => !okSet.has(l.trim())).join("\n");
      paintPaths();
      const uniq = Array.from(new Set(found)), added = uniq.filter(p => sel.includes(p) && !before.includes(p)).length, covered = uniq.length - added;
      const ok = added ? "Added " + plural(added, "folder", "folders") + (covered ? "; " + covered + (covered === 1 ? " was already covered by its parent folder" : " were already covered by their parent folders") : "") + "."
        : (uniq.length ? "Already covered by the folders chosen." : "");
      setHTML(msg, html`${ok ? html`<p class="msg ok">${ok}</p>` : ""}${down ? html`<p class="msg err">The folders could not be checked: ${down}. ${plural(want.length - seen.size, "line was", "lines were")} not checked and ${want.length - seen.size === 1 ? "stays" : "stay"} in the field.</p>` : ""}${bad.length ? html`<p class="msg err">${plural(bad.length, "line was", "lines were")} not added and ${bad.length === 1 ? "stays" : "stay"} in the field:</p>
        <ul>${bad.map(b => html`<li><span class="mono">${b.p}</span>: ${b.why}</li>`)}</ul>` : ""}`);
    });
    // Enter adds what is in the field; Shift+Enter starts a new line (paste also keeps its line breaks).
    v.enter("paste", (el, e) => {
      if (e.isComposing) return;
      if (!e.shiftKey) { $("[data-act=paste]").click(); return; }
      el.setRangeText("\n", el.selectionStart, el.selectionEnd, "end");
    });
    v.act("retry-dir", el => {
      const kids = el.parentElement, node = kids.closest(".tree-node");
      loadDir(kids, node ? node.dataset.path : root);
    });
    v.act("unpick", el => { sel = sel.filter(p => p !== el.dataset.path); paintPaths(); });
    v.act("open", el => {
      const node = el.closest(".tree-node"), kids = node.querySelector(".tree-kids");
      kids.hidden = !kids.hidden;
      el.textContent = kids.hidden ? "▸" : "▾";
      if (!kids.hidden && !kids.dataset.loaded) loadDir(kids, node.dataset.path);
    });
    v.change("pick", el => {
      const p = el.closest(".tree-node").dataset.path;
      sel = sel.filter(x => x !== p);
      if (el.checked) addPath(p);
      paintPaths();
    });
    v.act("unlock", async () => {
      say($("#anMsg"), "Clearing stale locks on its storages…");
      try { await postJSON("/api/clients/unlock", { host: name }, { timeout: 0 }); await refreshStatus(); say($("#anMsg"), "Abandoned locks were removed. A lock that a job still running uses stays.", "ok"); }
      catch (e) { say($("#anMsg"), "Could not clear it: " + e.message, "err"); }
    });
    v.act("dismiss", async () => {
      const c = row(), a = c.anomaly || {};
      if (a.storage && a.held && a.storage !== c.storage) {
        const yes = await askConfirm($("#anAsk"), { yes: "Dismiss anyway",
          text: html`The kept backup ${a.prev_id} is on ${storageLabel(a.storage)}. After dismissing, Restore files shows this folder set on its first storage again, so it can no longer be released from here.<br><br>Release it first (See what disappeared, then Release) unless you want to keep it. Dismiss anyway?` });
        setHTML($("#anAsk"), html``);
        if (!yes) return;
      }
      try { await postJSON("/api/anomaly/dismiss", { host: name }, { timeout: 0 }); await refreshStatus(); }
      catch (e) { say($("#anMsg"), "Not dismissed: " + e.message, "err"); }
    });

    // ----- When and Recent (saved sets only) -----
    function whenView() {
      const own = (cfg.schedule.stale_after_hosts || {})[name] || "";
      return html`<div class="cap">When</div><div>${isHHMM(saved.schedule) ? html`Every night at <span class="chip">${saved.schedule}</span>` : "Only when you press Back up now."}</div>
        <p class="hint">Alert me if no backup for ${limitText()}.</p>
        <div class="actions"><label class="field">Overdue after (empty = the general rule)<input id="fStale" value="${shortDur(own)}" placeholder="${shortDur(cfg.schedule.stale_after)}"></label><button class="btn small" data-act="save-stale">Save</button></div>
        <p class="msg" id="staleMsg"></p>`;
    }
    function recentView(editing) {
      const own = (cfg.retention.hosts || {})[name], r = own || cfg.retention;
      const list = (snaps || []).slice(0, 5);
      const head = html`<div class="cap">Recent backups</div>
        ${snapsState === "loading" ? html`<p class="empty">Loading the backups…</p>`
          : snapsState === "failed" ? html`<p class="msg err">The backups could not be listed: ${snapsErr}.</p><button class="btn small" data-act="retry-snaps">Try again</button>`
          : list.length ? html`<div class="rows">${list.map(s => html`<div class="row"><span class="grow">${fmtWhen(s.time)}</span><span class="meta">${s.summary ? plural(s.summary.total_files_processed, "file", "files") : ""}</span><span class="meta">${s.summary ? fmtBytes(s.summary.data_added) + " new" : ""}</span>${(s.tags || []).some(t => t === "hold" || t === "pin") ? html`<span class="chip">kept</span>` : ""}<a href="${link("restore", name, s.short_id)}">Browse</a></div>`)}</div><a href="${link("restore", name)}">All backups →</a>`
          : html`<p class="empty">No backup yet.</p>`}
        <div class="note"><strong>Not covered:</strong> everything on this server outside these folders is not backed up.</div>`;
      if (!editing) return html`${head}<p class="hint">${keepSentence(r)} ${own ? "These rules are for this folder set only. " : ""}<button class="linkbtn" data-act="edit-keep">${own ? "Change its rules" : "Different rules for this folder set"}</button></p>`;
      const f = (id, label, val) => html`<label class="field">${label}<input id="${id}" inputmode="numeric" value="${val || 0}"></label>`;
      return html`${head}<div class="form"><div class="fields">${f("kLast", "Last", r.keep_last)}${f("kHourly", "Hourly", r.keep_hourly)}${f("kDaily", "Daily", r.keep_daily)}${f("kWeekly", "Weekly", r.keep_weekly)}${f("kMonthly", "Monthly", r.keep_monthly)}${f("kYearly", "Yearly", r.keep_yearly)}
        <label class="field">Everything within (for example 48h, 7d; empty = off)<input id="kWithin" value="${r.keep_within || ""}"></label></div>
        <div class="actions"><button class="btn pri" data-act="save-keep">Save</button>${own ? html`<button class="btn" data-act="drop-keep">Use the general rules</button>` : ""}<button class="btn" data-act="cancel-edit">Cancel</button></div><p class="msg" id="keepMsg"></p></div>`;
    }
    const num = id => parseInt($("#" + id).value, 10) || 0;
    async function saveKeep(rule) {
      const fresh = await getConfig();
      const hosts = Object.assign({}, fresh.retention.hosts || {});
      if (rule) hosts[name] = rule; else delete hosts[name];
      await postJSON("/api/config", { retention: Object.assign({}, fresh.retention, { hosts }) });
      cfg = await getConfig();
      keepEditing = false;
      paintRecent();
    }
    const paintRecent = () => setHTML($("#fRecent"), recentView(keepEditing));
    v.act("edit-keep", () => { keepEditing = true; paintRecent(); });
    v.act("cancel-edit", () => { keepEditing = false; paintRecent(); });
    async function loadSnaps() {
      snapsState = "loading"; paintRecent();
      try { snaps = ((await getJSON(qs("/api/snapshots", { host: name }), { timeout: 0 })) || []).filter(s => s.hostname === name).sort((a, b) => ms(b.time) - ms(a.time)); snapsState = "ok"; }
      catch (e) { snapsState = "failed"; snapsErr = why(e); }
      if (!v.closed) paintRecent();
    }
    v.act("retry-snaps", () => loadSnaps());
    v.act("save-keep", async () => {
      try { await saveKeep({ keep_last: num("kLast"), keep_hourly: num("kHourly"), keep_daily: num("kDaily"), keep_weekly: num("kWeekly"), keep_monthly: num("kMonthly"), keep_yearly: num("kYearly"), keep_within: $("#kWithin").value.trim() }); say($("#fMsg"), "Saved. The rules apply at its next run.", "ok"); }
      catch (e) { say($("#keepMsg"), "Not saved: " + e.message, "err"); }
    });
    v.act("drop-keep", async () => {
      try { await saveKeep(null); say($("#fMsg"), "Saved. It follows the general rules again.", "ok"); }
      catch (e) { say($("#keepMsg"), "Not saved: " + e.message, "err"); }
    });
    v.act("save-stale", async () => {
      try {
        const fresh = await getConfig(), hosts = Object.assign({}, fresh.schedule.stale_after_hosts || {}), val = $("#fStale").value.trim();
        if (val) hosts[name] = val; else delete hosts[name];
        await postJSON("/api/config", { schedule: Object.assign({}, fresh.schedule, { stale_after_hosts: hosts }) });
        cfg = await getConfig();
        setHTML($("#fWhen"), whenView());
        say($("#staleMsg"), "Saved.", "ok");
      } catch (e) { say($("#staleMsg"), "Not saved: " + e.message, "err"); }
    });

    setHTML($("#fEdit"), editView());
    paintPaths();
    if (root) loadDir($("#fsTree"), root);
    v.on("status", paintLive);
    paintLive();
    if (!isNew) {
      setHTML($("#fWhen"), whenView());
      loadSnaps();
    }
  }
})();
