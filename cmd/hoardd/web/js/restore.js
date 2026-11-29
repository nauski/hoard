"use strict";
// restore.js: restore files. Choose a machine or a folder set, choose a backup,
// browse it, find a file in every backup, compare two backups, download, restore
// to a folder, delete (a file from one backup, a file from all, a whole backup)
// and release a kept backup. This page reads and DELETES backups: every call
// carries the host (a folder set is served from its offsite storage, a machine
// from the copy on this server). File and folder names come from machines and
// from the filesystem: they reach the page only through html`` or textContent.
(function () {
  route("/restore", renderChoose);
  route("/restore/:host", renderHost);
  route("/restore/:host/:id", renderHost);

  const PAGE = 200;   // directory entries shown at once
  const VPAGE = 50;   // backups shown at once
  const sleep = n => new Promise(r => setTimeout(r, n));
  const SLOW = { timeout: 0 }; // everything that talks to a repository

  function parentDir(d) { const i = d.replace(/\/+$/, "").lastIndexOf("/"); return i <= 0 ? "/" : d.slice(0, i); }
  // Backups deleted here but still listed by the server until the delete has run.
  const pendingDel = new Set();
  async function loadVersions(host) {
    const all = await getJSON(qs("/api/snapshots", { host }), SLOW);
    return (all || []).filter(s => s.hostname === host && !pendingDel.has(s.short_id)).sort((a, b) => ms(b.time) - ms(a.time));
  }
  async function reconcileDeleted(host, id) {
    for (let i = 0; i < 45; i++) {
      await sleep(1000);
      try { const all = await getJSON(qs("/api/snapshots", { host }), SLOW); if (!(all || []).some(s => s.short_id === id)) break; } catch (e) { /* try again */ }
    }
    pendingDel.delete(id);
  }
  const sameSnap = (s, id) => !!id && (s.short_id === id || s.id === id || (s.id || "").startsWith(id));
  function keptChip(s) {
    const tags = s.tags || [], note = (tags.find(t => t.startsWith("note:")) || "").slice(5);
    return ["hold", "pin"].filter(t => tags.includes(t)).map(t => html`<span class="chip">${t === "hold" ? "kept until you decide" : "kept" + (note ? ": " + note : "")}</span>
      <button class="btn small" data-act="release" data-id="${s.short_id}" data-tag="${t}">Release</button>`);
  }
  const dlHref = (host, id, path) => qs("/api/download", { id, path, host });
  // The newest recorded result of a background job, to tell ours from an older one.
  async function lastEnded(job) {
    try { const st = await getJSON("/api/status"); return ((st.jobs || {})[job] || {}).ended_at || ""; } catch (e) { return ""; }
  }

  // The side list of every machine and folder set.
  function chooser(st, current) {
    const s = sources(st);
    const items = list => list.map(c => html`<a class="item" href="${link("restore", c.hostname)}"${c.hostname === current ? raw(' aria-current="true"') : ""}>${dot(sourceState(c, st).state)}<span class="grow">${c.hostname}</span><span class="meta">${isZero(c.last_snapshot) ? "no backup" : fmtAgo(c.last_snapshot, true)}</span></a>`);
    return html`<aside class="side" aria-label="Choose what to restore from"><div class="cap">Machines</div>
      ${s.machines.length ? items(s.machines) : html`<p class="hint">No machine yet.</p>`}
      <div class="cap">This server's folders</div>
      ${s.folders.length ? items(s.folders) : html`<p class="hint">No folder set yet.</p>`}</aside>`;
  }

  async function renderChoose(v) {
    setHTML(v.el, html`<p class="empty">Loading…</p>`);
    await whenStatus();
    if (v.closed) return;
    const paint = () => {
      const st = S.status, s = sources(st);
      const list = (title, rows, none) => html`<section class="card"><div class="cap">${title}</div>
        ${rows.length ? html`<div class="rows">${rows.map(c => html`<a class="item" href="${link("restore", c.hostname)}">${dot(sourceState(c, st).state)}<span class="grow">${c.hostname}</span><span class="meta">${isZero(c.last_snapshot) ? "no backup yet" : "last backup " + fmtAgo(c.last_snapshot)}</span></a>`)}</div>` : html`<p class="empty">${none}</p>`}</section>`;
      setHTMLIfChanged(v.el, html`<header class="page-head"><div><h1 class="title">Restore files</h1>
        <p class="lead">Choose a machine or a folder set of this server, then a backup, then the files.</p></div></header>
        ${list("Machines", s.machines, "No machine has been enrolled yet.")}
        ${list("This server's folders", s.folders, "No folder set yet.")}`);
    };
    v.on("status", paint);
    paint();
  }

  function delButtons() {
    return html`<button type="button" class="btn danger" id="rDelGo" data-act="del-go">Delete</button><button type="button" class="btn" data-act="del-cancel">Cancel</button>`;
  }
  function delDialog(isSet, storage, host) {
    return html`<dialog id="rDel" class="dialog" aria-labelledby="rDelTitle"><div class="form">
      <h2 id="rDelTitle">Delete a file from backups</h2>
      <div class="mono" id="rDelPath"></div>
      <label class="check"><input type="radio" name="rDelScope" value="version" checked data-change="del-scope"><span>From this backup only. The file stays in the other backups.
        ${isSet ? html`It is removed from the copy of this backup on ${storageLabel(storage)}, where it is shown from; other storages are not touched.` : "It is removed from this server's copy of this backup and from its copy on every offsite storage."}</span></label>
      <label class="check"><input type="radio" name="rDelScope" value="all" data-change="del-scope"><span>From ALL backups of ${host}. It is removed everywhere (${isSet ? "every offsite storage; this folder set has no copy on this server" : "this server and every offsite storage"}) and the space is freed. This cannot be undone.</span></label>
      <div id="rDelConfirmBox" hidden><label class="field"><span>Type the file name <span class="mono" id="rDelName"></span> to confirm</span><input id="rDelConfirm" autocomplete="off" spellcheck="false"></label></div>
      <p class="msg" id="rDelMsg"></p>
      <div class="actions" id="rDelActions">${delButtons()}</div></div></dialog>`;
  }

  async function renderHost(v) {
    const host = v.params.host;
    setHTML(v.el, html`<p class="empty">Loading…</p>`);
    await whenStatus();
    if (v.closed) return;
    const known = (S.status.clients || {})[host];
    if (!known) {
      setHTML(v.el, html`<div class="split">${chooser(S.status, "")}<div class="page"><h1 class="title">${host}</h1><p class="lead">This server knows no machine or folder set called ${host}. <a href="#/restore">Choose one from the list</a>.</p></div></div>`);
      return;
    }
    const isSet = known.kind === "server";
    const storage = known.storage || "";
    let curId = v.params.id || "";
    let compare = curId ? (v.query.get("compare") || "") : "";
    const V = { state: "loading", list: [], err: "", shown: VPAGE };
    const F = { state: curId ? "loading" : "none", entries: [], shown: PAGE, err: "", path: v.query.get("path") || "/", token: 0, note: "" };
    const D = { state: compare ? "loading" : "none", d: null, err: "" };
    const FD = { state: "none", list: [], q: "", err: "", token: 0 };
    const busy = new Set();
    let delCtx = { path: "", name: "" };

    setHTML(v.el, html`<div class="split"><div id="rSide"></div><div class="page">
      <header class="page-head" id="rHead"></header>
      <p class="msg" id="rMsg" role="status"></p>
      ${compare ? html`<section class="card" id="rDiff" aria-label="What changed"></section>` : ""}
      ${curId ? html`<section class="card" id="rFiles" aria-label="Files of the backup"></section>` : ""}
      <section class="card" aria-label="Find a file"><div class="cap">Find a file in every backup of ${host}</div>
        <label class="field">File name or pattern<input id="rFind" data-enter="find" autocomplete="off" spellcheck="false" placeholder="find by file name: report.pdf, *.jsonl"></label>
        <div class="actions"><button class="btn pri small" data-act="find">Find</button></div>
        <div id="rFound"></div></section>
      <section class="card" id="rVersions" aria-label="Backups"></section>
      ${delDialog(isSet, storage, host)}</div></div>`);
    const msg = (t, k) => { if (!v.closed) say($("#rMsg"), t, k); };
    const snapOf = id => V.list.find(s => sameSnap(s, id));
    const whenOf = id => { const s = snapOf(id); return s ? fmtWhen(s.time) : "backup " + id; };

    // ----- header and side list (follow the status) -----
    function paintHead() {
      if (v.closed) return;
      setHTMLIfChanged($("#rSide"), chooser(S.status, host));
      setHTMLIfChanged($("#rHead"), html`<div><h1 class="title">${host}</h1>
        <p class="lead">${isSet ? html`Backups of this folder set are shown from ${storageLabel(storage)}, its offsite storage. You can browse them and download single files.` : "Choose a backup below, then browse its files, download them or restore it to a folder on this server."}</p></div>
        <div class="actions"><a class="btn" href="${isSet ? link("folders", host) : link("machines", host)}">Back to its page</a></div>`);
    }

    // ----- the backups -----
    function versionsHTML() {
      const head = n => html`<div class="card-head"><h2>Backups</h2>${n === null ? "" : html`<span class="hint">${plural(n, "backup", "backups")}</span>`}</div>`;
      if (V.state === "loading") return html`${head(null)}<p class="empty">Loading the backups…</p>`;
      if (V.state === "error") return html`${head(null)}<p class="msg err">The backups could not be listed: ${V.err}. If a job is busy with the storage, try again in a moment; if it stays like this, check the storage under Storage.</p><div class="actions"><button class="btn" data-act="reload-versions">Try again</button></div>`;
      const list = V.list;
      if (!list.length) return html`${head(0)}<p class="empty">No backup of ${host} yet.</p>`;
      return html`${head(list.length)}
        ${isSet ? html`<p class="hint">Restoring a whole backup to a folder is not offered for folder sets: their backups are stored only on offsite storage, and the server refuses to restore them from here. Open a backup and download the files you need.</p>` : ""}
        ${list.length === 1 ? html`<p class="hint">Comparing needs two backups of the same ${isSet ? "folder set" : "machine"}. There is only one so far; "Changes" appears once a second backup exists.</p>` : ""}
        <div class="rows">${list.slice(0, V.shown).map((s, i) => {
          const sum = s.summary, parent = list[i + 1], paths = s.paths || [], kept = keptChip(s);
          return html`<div class="vrow" data-id="${s.short_id}"><div class="row">
            <span class="grow"><strong>${fmtWhen(s.time)}</strong> <span class="chip">${s.short_id}</span>${sameSnap(s, curId) ? html` <span class="chip">open above</span>` : ""}<br>
              <span class="meta">${sum ? plural(sum.total_files_processed, "file", "files") + " · " + fmtBytes(sum.total_bytes_processed) + (sum.data_added ? " · +" + fmtBytes(sum.data_added) + " new" : "") : "size not recorded"}</span>
              ${paths.length ? html`<br><span class="hint mono">${paths.slice(0, 5).join(", ")}${paths.length > 5 ? " and " + (paths.length - 5) + " more" : ""}</span>` : ""}
              ${kept.length ? html`<br>${kept}` : ""}</span>
            <span class="actions"><a class="btn small pri" href="${link("restore", host, s.short_id)}">Browse</a>
              ${parent ? html`<a class="btn small" href="${withQuery(link("restore", host, s.short_id), { compare: parent.short_id })}">Changes</a>` : ""}
              ${isSet ? "" : html`<button class="btn small" data-act="restore-form" data-id="${s.short_id}">Restore to a folder</button>`}
              <button class="btn small danger" data-act="del-version" data-id="${s.short_id}">Delete</button></span></div>
            <div class="vsub"></div></div>`;
        })}</div>
        ${list.length > V.shown ? html`<div class="actions"><button class="btn small" data-act="more-versions">Show ${Math.min(VPAGE, list.length - V.shown)} more of ${fmtNum(list.length - V.shown)} older backups</button></div>` : ""}`;
    }
    function paintVersions() { if (!v.closed) setHTML($("#rVersions"), versionsHTML()); }

    // After a change the ids may have changed (a rewrite gives a backup a new id):
    // follow the open backup by the id it had before, else say so.
    async function reloadVersions(afterRewrite) {
      try { V.list = await loadVersions(host); V.state = "ok"; V.err = ""; } catch (e) { V.state = "error"; V.err = e.message; }
      if (v.closed) return;
      if (V.state === "ok" && curId && !snapOf(curId)) {
        const moved = afterRewrite ? V.list.find(s => s.original && s.original.startsWith(curId)) : null;
        if (moved) {
          curId = moved.short_id;
          if (compare) { compare = ""; const d = $("#rDiff"); if (d) d.remove(); } // its older backup has a new id as well
          paintVersions();
          showFiles(F.path);
          return;
        }
        F.token++;
        F.state = "gone";
        F.note = afterRewrite ? "This backup was rewritten; pick it again from the list." : "This backup is not in the list of backups below. It may have been deleted or rewritten; pick it again from the list.";
        curId = "";
        history.replaceState(null, "", link("restore", host));
      }
      paintVersions(); paintFiles(); paintDiff();
    }

    // ----- the open backup -----
    function filesHTML() {
      if (F.state === "gone") return html`<div class="cap">Files</div><p class="note">${F.note}</p>`;
      const snap = snapOf(curId);
      const top = html`<div class="card-head"><h2>${snap ? "Backup of " + fmtWhen(snap.time) : "Backup " + curId}</h2><span class="chip">${curId}</span></div>
        <div class="actions">${F.path !== "/" ? html`<button class="btn small" data-act="up">Up</button>` : ""}<span class="mono">${F.path}</span></div>`;
      if (F.state === "loading") return html`${top}<p class="empty">Loading this folder…</p>`;
      if (F.state === "error") return html`${top}<p class="msg err">Could not list this folder: ${F.err}</p><div class="actions"><button class="btn" data-act="dir" data-path="${F.path}">Try again</button></div>`;
      if (!F.entries.length) return html`${top}<p class="empty">This folder is empty.</p>`;
      return html`${top}<div class="rows">${F.entries.slice(0, F.shown).map(e => e.type === "dir"
        ? html`<div class="row"><span class="grow"><button class="linkbtn" data-act="dir" data-path="${e.path}">${e.name}/</button></span><span class="meta">folder</span></div>`
        : html`<div class="row"><span class="grow">${e.name}<br><span class="meta">${e.type && e.type !== "file" ? e.type + " · " : ""}${fmtBytes(e.size)}${isZero(e.mtime) ? "" : " · " + fmtWhen(e.mtime)}</span></span>
            <span class="actions">${e.type === "file" ? html`<a class="btn small" href="${dlHref(host, curId, e.path)}" download="${e.name}">Download</a>` : ""}
            <button class="btn small danger" data-act="del-file" data-path="${e.path}" data-name="${e.name}">Delete</button></span></div>`)}</div>
        ${F.entries.length > F.shown ? html`<div class="actions"><button class="btn small" data-act="more-files">Show ${Math.min(PAGE, F.entries.length - F.shown)} more</button><span class="hint">Showing ${fmtNum(F.shown)} of ${fmtNum(F.entries.length)} entries.</span></div>` : ""}`;
    }
    function paintFiles() { const el = $("#rFiles"); if (el && !v.closed) setHTML(el, filesHTML()); }
    async function showFiles(path) {
      const tok = ++F.token, id = curId;
      F.path = path; F.state = "loading"; F.shown = PAGE; F.entries = [];
      history.replaceState(null, "", withQuery(link("restore", host, id), { path: path === "/" ? "" : path, compare }));
      paintFiles();
      try {
        const list = await getJSON(qs("/api/ls", { id, path, host }), SLOW);
        if (tok !== F.token || v.closed) return;
        F.entries = (Array.isArray(list) ? list : []).sort((a, b) => (a.type === "dir" ? 0 : 1) - (b.type === "dir" ? 0 : 1) || String(a.name).localeCompare(String(b.name)));
        F.state = "ok";
      } catch (e) {
        if (tok !== F.token || v.closed) return;
        F.state = "error"; F.err = e.message;
      }
      paintFiles();
    }

    // ----- what changed -----
    function diffHTML() {
      const top = html`<div class="card-head"><h2>What changed from ${whenOf(compare)} to ${whenOf(curId)}</h2>
        <a href="${withQuery(link("restore", host, curId), { path: F.path === "/" ? "" : F.path })}">Hide</a></div>`;
      if (D.state === "loading") return html`${top}<p class="empty">Comparing the two backups…</p>`;
      if (D.state === "error") return html`${top}<p class="msg err">The two backups could not be compared: ${D.err}</p><div class="actions"><button class="btn" data-act="retry-diff">Try again</button></div>`;
      const d = D.d, ch = (d.changes || []).slice(0, 200), total = (d.added || 0) + (d.removed || 0) + (d.changed || 0);
      return html`${top}<p><strong>+${fmtNum(d.added)} added · −${fmtNum(d.removed)} removed · ~${fmtNum(d.changed)} changed</strong></p>
        ${ch.length ? html`<div class="rows">${ch.map(c => html`<div class="mono">${c.modifier} ${c.path}</div>`)}</div>` : html`<p class="empty">Nothing changed between these two backups.</p>`}
        ${total > ch.length && ch.length ? html`<p class="hint">…showing the first ${fmtNum(ch.length)} of ${fmtNum(total)} changes</p>` : ""}`;
    }
    function paintDiff() { const el = $("#rDiff"); if (el && !v.closed && curId) setHTML(el, diffHTML()); }
    async function showDiff() {
      D.state = "loading"; paintDiff();
      try { D.d = await getJSON(qs("/api/diff", { a: compare, b: curId, host }), SLOW); D.state = "ok"; } catch (e) { D.state = "error"; D.err = e.message; }
      paintDiff();
    }

    // ----- find -----
    function foundHTML() {
      if (FD.state === "loading") return html`<p class="empty">Searching every version (this can take minutes on a large backup)…</p>`;
      if (FD.state === "error") return html`<p class="msg err">The search failed: ${FD.err}</p><div class="actions"><button class="btn" data-act="find">Try again</button></div>`;
      if (FD.state === "none") return html``;
      if (!FD.list.length) return html`<p class="empty">No file called ${FD.q} in any backup of ${host}.</p>`;
      return html`<div class="rows">${FD.list.map((f, i) => html`<div class="row"><span class="grow"><span class="mono">${f.path}</span><br>
          <span class="meta">${f.type === "dir" ? "folder · " : ""}${f.gone_time ? "missing since " + fmtWhen(f.gone_time) : "still there"} · in ${plural(f.versions, "backup", "backups")}, last in ${fmtWhen(f.last_time)}</span></span>
          <button class="btn small" data-act="open-found" data-index="${i}">Open that version</button></div>`)}</div>
        ${FD.list.length >= 200 ? html`<p class="hint">Showing the first 200 matches; use a longer name to narrow it down.</p>` : ""}`;
    }
    function paintFound() { if (!v.closed) setHTML($("#rFound"), foundHTML()); }
    async function find() {
      if (FD.state === "loading") return;
      const q = $("#rFind").value.trim();
      if (!q) { FD.state = "none"; setHTML($("#rFound"), html`<p class="msg">Type a file name or a pattern first, for example report.pdf or *.jsonl.</p>`); return; }
      const tok = ++FD.token;
      FD.q = q; FD.state = "loading"; paintFound();
      try { FD.list = (await getJSON(qs("/api/find", { host, q }), SLOW)) || []; FD.state = "ok"; } catch (e) { FD.state = "error"; FD.err = e.message; }
      if (tok === FD.token) paintFound();
    }

    // ----- waiting for a background job and showing its result -----
    async function jobResult(job, before) {
      for (let i = 0; i < 60; i++) {
        await sleep(1000);
        if (v.closed) return { closed: true };
        let st;
        try { st = await getJSON("/api/status"); } catch (e) { continue; }
        const j = (st.jobs || {})[job], fresh = j && j.ended_at !== before;
        if (fresh && !st.running) return { job: j };
        if (!st.running && i >= 4) return { job: fresh ? j : null };
      }
      return { slow: true };
    }
    async function settle(job, before, doneText, rewrote) {
      const r = await jobResult(job, before);
      if (r.closed) return;
      await reloadVersions(rewrote);
      if (r.slow) msg("This is taking longer than expected and goes on in the background. The list is as up to date as it can be; check Activity later.", "err");
      else if (!r.job) msg("The server recorded no result. Another job may have been running, so nothing was changed. Look at Activity, then try again.", "err");
      else if (r.job.ok) msg(doneText, "ok");
      else msg("It did not finish: " + r.job.message + ". What finished stays done; run the same delete again to finish the rest, or look at Activity for the log.", "err");
    }

    // ----- handlers: the backups -----
    v.act("reload-versions", async () => { V.state = "loading"; paintVersions(); await reloadVersions(false); });
    v.act("more-versions", () => { V.shown += VPAGE; paintVersions(); });
    v.act("release", async btn => {
      const id = btn.dataset.id, tag = btn.dataset.tag, row = btn.closest(".vrow");
      if (busy.has("rel" + id)) return;
      busy.add("rel" + id);
      const yes = await askConfirm($(".vsub", row), { yes: "Release", text: html`Backup ${id} is kept until you decide: the clean-up that removes old backups skips it, even when the keep rules would remove it. If you release it, it becomes an ordinary backup again and the next clean-up may remove it. Nothing is deleted now. Releasing gives the backup a new id.` });
      paintVersions();
      if (!yes) { busy.delete("rel" + id); return; }
      msg("Releasing the backup…");
      try { await postJSON("/api/untag", { id, tag, host }, SLOW); } catch (e) { msg("Could not release it: " + e.message, "err"); busy.delete("rel" + id); return; }
      busy.delete("rel" + id);
      await reloadVersions(true);
      msg("Released. The next clean-up may remove this backup if the keep rules say so.", "ok");
    });
    v.act("restore-form", btn => {
      const row = btn.closest(".vrow"), id = btn.dataset.id;
      setHTML($(".vsub", row), html`<div class="form"><label class="field">Folder on this server (empty = /data/restore/…)<input class="rTarget" data-enter="restore-go" autocomplete="off" spellcheck="false" placeholder="/data/restore/"></label>
        <p class="hint">The files of the backup of ${whenOf(id)} are written into that folder on this server, not on the machine. Files with the same name in it are replaced.</p>
        <div class="actions"><button class="btn pri small" data-act="restore-go" data-id="${id}">Start restore</button><button class="btn small" data-act="restore-cancel">Cancel</button></div><p class="msg rFormMsg"></p></div>`);
      $(".rTarget", row).focus();
    });
    v.act("restore-cancel", btn => setHTML($(".vsub", btn.closest(".vrow")), html``));
    const restoreGo = async el => {
      const row = el.closest(".vrow"), id = row.dataset.id, m = $(".rFormMsg", row);
      if (busy.has("restore")) return;
      busy.add("restore");
      say(m, "Starting the restore…");
      try {
        await postJSON("/api/restore", { id, target: $(".rTarget", row).value.trim(), overwrite: "always" });
        go("#/activity");
      } catch (e) { say(m, "Could not start the restore: " + e.message, "err"); } finally { busy.delete("restore"); }
    };
    v.act("restore-go", restoreGo);
    v.enter("restore-go", restoreGo);
    v.act("del-version", async btn => {
      const id = btn.dataset.id, row = btn.closest(".vrow");
      if (busy.has("del" + id)) return;
      busy.add("del" + id);
      const text = isSet
        ? html`Delete the whole backup of ${whenOf(id)} (${id}) of this folder set from ${storageLabel(storage)}, where it is shown from? Its backups on other storages are not affected. This cannot be undone.`
        : html`Delete the whole backup of ${whenOf(id)} (${id}) from this server and every offsite storage? Other backups are not affected. This cannot be undone.`;
      const yes = await askConfirm($(".vsub", row), { text, yes: "Delete this backup", danger: true });
      if (!yes) { busy.delete("del" + id); paintVersions(); return; }
      const before = await lastEnded("delete-version");
      const wasOpen = V.list.some(s => s.short_id === id && sameSnap(s, curId));
      pendingDel.add(id);
      V.list = V.list.filter(s => s.short_id !== id);
      if (wasOpen) {
        curId = ""; F.state = "gone"; F.note = "This backup is being deleted."; F.token++;
        history.replaceState(null, "", link("restore", host));
      }
      paintVersions(); paintFiles();
      try { await postJSON("/api/delete-version", { id, host }, SLOW); } catch (e) {
        pendingDel.delete(id); busy.delete("del" + id);
        msg("Could not delete the backup: " + e.message, "err");
        await reloadVersions(false);
        return;
      }
      msg("Deleting the backup " + id + "… (space is freed in the background)");
      await reconcileDeleted(host, id);
      busy.delete("del" + id);
      await settle("delete-version", before, isSet ? "The backup " + id + " was deleted from " + storageLabel(storage) + "." : "The backup " + id + " was deleted from this server and every offsite storage.", false);
    });

    // ----- handlers: files -----
    v.act("dir", btn => showFiles(btn.dataset.path));
    v.act("up", () => showFiles(parentDir(F.path)));
    v.act("more-files", () => { F.shown += PAGE; paintFiles(); });
    v.act("retry-diff", showDiff);
    v.act("find", find);
    v.enter("find", find);
    v.act("open-found", btn => {
      const f = FD.list[Number(btn.dataset.index)];
      if (f) go(withQuery(link("restore", host, f.last_id), { path: parentDir(f.path) }));
    });

    // ----- handlers: the delete dialog -----
    const dlg = () => $("#rDel");
    const scope = () => ($("input[name=rDelScope]:checked", dlg()) || {}).value || "version";
    v.act("del-file", btn => {
      delCtx = { path: btn.dataset.path, name: btn.dataset.name };
      $("#rDelPath").textContent = delCtx.path;
      $("#rDelName").textContent = delCtx.name;
      $("input[name=rDelScope][value=version]", dlg()).checked = true;
      $("#rDelConfirm").value = ""; $("#rDelConfirmBox").hidden = true;
      say($("#rDelMsg"), "");
      setHTML($("#rDelActions"), delButtons());
      dlg().showModal();
    });
    v.change("del-scope", () => { $("#rDelConfirmBox").hidden = scope() !== "all"; say($("#rDelMsg"), ""); });
    v.act("del-cancel", () => dlg().close());
    v.act("del-go", async () => {
      if (busy.has("file")) return;
      const all = scope() === "all", m = $("#rDelMsg"), { path, name } = delCtx;
      if (all && $("#rDelConfirm").value !== name) { say(m, "Type the file name first.", "err"); return; }
      busy.add("file");
      const acts = $("#rDelActions");
      const text = all
        ? html`Delete ${path} from ALL backups of ${host}? It is removed from every backup of ${isSet ? "this folder set on every offsite storage (it has no copy on this server)" : "this machine on this server and on every offsite storage"} and the space is freed. This cannot be undone.`
        : html`Delete ${path} from the backup of ${whenOf(curId)} (${curId})? It is removed from ${isSet ? "that backup on " + storageLabel(storage) + ", where it is shown from; other storages are not touched" : "this server's copy of that backup and from its copy on every offsite storage"}. The file stays in the other backups. This cannot be undone.`;
      const yes = await askConfirm(acts, { text, yes: "Delete", danger: true });
      setHTML(acts, delButtons());
      if (!yes) { busy.delete("file"); return; }
      const before = await lastEnded("purge");
      const body = { path, host };
      if (!all) body.version = curId;
      const was = F.entries;
      F.entries = F.entries.filter(e => e.path !== path); paintFiles();
      try { await postJSON("/api/purge", body, SLOW); } catch (e) {
        busy.delete("file");
        F.entries = was; paintFiles();
        say(m, "Could not delete it: " + e.message, "err");
        return;
      }
      busy.delete("file");
      dlg().close();
      msg(all ? "Deleting it from every backup… (space is freed in the background)" : "Removing it from this backup…");
      await settle("purge", before, all ? "Deleted from every backup of " + host + (isSet ? " on every offsite storage." : ", on this server and on every offsite storage.") : "Removed from this backup" + (isSet ? " on " + storageLabel(storage) + "." : ", on this server and on every offsite storage that holds a copy of it."), true);
    });
    $("#rDelConfirm").addEventListener("input", () => say($("#rDelMsg"), ""));
    dlg().addEventListener("cancel", e => { if (busy.has("file")) e.preventDefault(); }); // not while the question is open

    // ----- start -----
    paintHead();
    v.on("status", paintHead);
    paintVersions();
    paintFound();
    if (curId) showFiles(F.path);
    if (compare) showDiff();
    reloadVersions(false);
  }
})();
