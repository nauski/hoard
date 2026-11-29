"use strict";
// restore.js: Restore files. The backups of this machine, browsing one, finding a
// file in every backup, download, restore (to a folder, beside the original, in
// place) and delete (a file from one backup, a file from all, a whole backup).
// This page reads and DELETES backups, so:
//  - a delete is built once, as a frozen record (the full id of the backup or the
//    explicit "all", the exact path, the display strings); the question and the
//    request both come from that record and from nothing else;
//  - just before sending, the record is checked against what is on screen;
//  - nothing is shown as deleted until the data itself says so: the page reads the
//    backups again until the file or the backup is gone, and says "not confirmed"
//    when it is not.
// File and folder names come from the filesystem: they are shown only through
// showText and html`` or textContent; requests and data- attributes carry the raw value.
(function () {
  route("/restore", renderRestore);
  route("/restore/:id", renderRestore);

  const PAGE = 200;   // directory entries shown at once
  const VPAGE = 50;   // backups shown at once
  const WAIT = 90;    // seconds to wait for the server to finish a delete
  const SLOW = { timeout: 0 }; // everything that talks to the server's storage
  const sleep = n => new Promise(r => setTimeout(r, n));
  const T = showText;
  const FULL = /^[0-9a-f]{64}$/;
  const changedText = what => "This backup changed while the question was open. Nothing was " + what + ". Check the list and try again.";

  function parentDir(d) { const i = d.replace(/\/+$/, "").lastIndexOf("/"); return i <= 0 ? "/" : d.slice(0, i); }
  // A rewrite (a delete inside a backup) gives it a new id and records the id it had as `original`:
  // so a backup is followed through one rewrite by that id (restic does not keep the first id through two).
  const isOrWas = (s, id) => s.id === id || s.original === id;
  const norm = p => String(p).replace(/\/+$/, "") || "/";
  // A backup of the list by full id, short id or a prefix that names exactly one.
  function findSnap(list, id) {
    if (!id) return null;
    const exact = list.filter(s => s.id === id || s.short_id === id);
    if (exact.length) return exact.length === 1 ? exact[0] : null;
    const pre = list.filter(s => (s.id || "").startsWith(id));
    return pre.length === 1 ? pre[0] : null;
  }
  const keptNote = s => ((s.tags || []).find(t => t.startsWith("note:")) || "").slice(5);
  const isKept = s => (s.tags || []).some(t => t === "pin" || t === "hold");
  const dlHref = (id, path) => qs("/api/download", { id, path });
  function targetProblem(t) {
    if (!t) return "Type the folder to restore into, or choose one.";
    if (/[\u0000\n]/.test(t)) return "The folder contains a line break or a NUL character.";
    if (!t.startsWith("/")) return "The folder must be an absolute path, starting with /.";
    if (t.replace(/\/$/, "") === "") return "The folder cannot be / (use Restore in place to put files back where they were).";
    return "";
  }
  // Is `path` still in backup `id`? "present", "gone" (its folder lists without it) or "unknown".
  async function presence(id, path) {
    let p = norm(path);
    for (let first = true; p !== "/"; first = false) {
      const parent = parentDir(p);
      let list = null;
      try { list = await getJSON(qs("/api/ls", { id, path: parent }), SLOW); } catch (e) { list = null; }
      if (Array.isArray(list)) {
        const here = list.some(e => e.path === p);
        return here ? (first ? "present" : "unknown") : "gone"; // a folder that lists without its child: the path is gone
      }
      p = parent; // the folder itself is gone or unreadable: look one level up
    }
    return "unknown";
  }

  async function renderRestore(v) {
    const routeId = v.params.id || "";
    setHTML(v.el, html`<header class="page-head"><div><h1 class="title">Restore files</h1>
        <p class="lead">Every backup of this machine is listed below. Open one to browse its folders and download single files, restore a whole backup to a folder or back in place, or find a file in every backup.</p></div></header>
      <p class="msg" id="rMsg" role="status"></p>
      ${routeId ? html`<section class="card" id="rFiles" aria-label="Files of the backup"></section>` : ""}
      <section class="card" aria-label="Find a file"><h2>Find a file in every backup</h2>
        <label class="field">File name or pattern<input id="rFind" data-enter="find" autocomplete="off" spellcheck="false" placeholder="find by file name: report.pdf, *.jsonl"></label>
        <div class="actions"><button type="button" class="btn pri small" data-act="find">Find</button></div>
        <div id="rFound"></div></section>
      <section class="card" id="rVersions" aria-label="Backups"></section>
      <dialog id="rDel" class="dialog" aria-labelledby="rDelTitle"><div class="form">
        <h2 id="rDelTitle">Delete from backups</h2>
        <div class="mono" id="rDelPath"></div>
        <label class="check"><input type="radio" name="rDelScope" value="version" checked data-change="del-scope"><span id="rDelOne"></span></label>
        <label class="check"><input type="radio" name="rDelScope" value="all" data-change="del-scope"><span id="rDelAll"></span></label>
        <div id="rDelConfirmBox" hidden><label class="field"><span>To delete it from all backups, type the name <span class="mono" id="rDelName"></span></span><input id="rDelConfirm" autocomplete="off" spellcheck="false"></label></div>
        <div id="rDelMarkBox" hidden><p class="hint" id="rDelMark"></p><label class="check"><input type="checkbox" id="rDelCheck"><span>I have read the name above and want to delete it</span></label></div>
        <p class="msg" id="rDelMsg"></p>
        <div class="actions" id="rDelActions"></div></div></dialog>`);

    const V = { shown: VPAGE, sig: "", first: true };
    const F = { state: routeId ? "wait" : "none", entries: [], shown: PAGE, err: "", path: v.query.get("path") || "/", token: 0, note: "" };
    const FD = { state: "none", list: [], q: "", err: "", token: 0 };
    const WORK = { files: new Set(), versions: new Set() }; // being deleted on the server right now
    const busy = new Set();
    let curFull = "";                // the full id of the open backup
    let delBase = null;              // the file the delete dialog was opened for
    let pending = null;              // a restore this page started and has not yet reported on

    const msg = (t, k) => {
      const el = $("#rMsg");
      if (!el || v.closed) return;
      if (t instanceof Raw) setHTML(el, t); else el.textContent = t || "";
      el.className = "msg" + (k ? " " + k : "");
    };
    const list = () => B.list || [];
    const cur = () => list().find(s => s.id === curFull) || null;

    // ----- open questions: cancelled cleanly when what they ask about is repainted -----
    const asks = new Set();
    async function ask(el, o) {
      const t = { el, cancelled: false };
      asks.add(t);
      try { const r = await askConfirm(el, o); return t.cancelled ? null : r; } finally { asks.delete(t); }
    }
    function cancelAsks(root) {
      asks.forEach(t => {
        if (root && !root.contains(t.el)) return;
        t.cancelled = true;
        t.el.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); // askConfirm settles and removes its listeners
      });
    }

    // ----- records: what a delete is about -----
    const complete = op => op.kind === "file"
      ? typeof op.all === "boolean" && op.path.startsWith("/") && (op.all || FULL.test(op.id))
      : FULL.test(op.id);
    // Does the record still describe what is on screen?
    function stillThere(op) {
      if (v.closed || !B.list) return false;
      const s = list().find(x => x.id === op.id);
      if (op.kind === "file") {
        if (F.state !== "ok" || norm(parentDir(op.path)) !== norm(F.path)) return false;
        if (!F.entries.some(e => e.path === op.path)) return false;
        return op.all ? !!cur() : !!s && curFull === op.id;
      }
      return !!s;
    }
    // The body the agent expects: the page's intent is "all" (no version) or this one backup (its full id).
    const bodyOf = op => op.kind === "version" ? { id: op.id } : op.all ? { path: op.path } : { path: op.path, version: op.id };
    // The agent or the server refused: nothing was started. Every other failure (the agent's 15 s limit to the
    // server, a server error, no answer at all) can follow a delete that DID start, so its outcome is unknown.
    const refused = e => e.status === 400 || e.status === 404 || e.status === 409 || (e.status === 502 && /^no server URL/.test(e.message));
    // Re-checks and sends. Returns true once the server has answered 202, a string when the answer was lost
    // (a string saying why; follow then reads the backups to find out), false when nothing was sent (fail got the reason).
    async function startJob(op, fail) {
      if (!complete(op)) { fail("This delete is incomplete, so nothing was sent. Nothing was deleted. Check the list and try again."); return false; }
      if (!stillThere(op)) { fail(changedText("deleted")); return false; }
      try { await postJSON(op.url, bodyOf(op), SLOW); } catch (e) {
        if (refused(e)) { fail(failText(e, "Could not delete it", "Nothing was deleted.")); return false; }
        return e.network ? "The agent did not answer" : "The agent reported an error (" + showText(e.message) + ")";
      }
      return true;
    }
    // After the server's 202 (or a lost answer): show it as in progress and read the backups until the data says it is gone.
    async function follow(op, why) {
      if (op.kind === "version") WORK.versions.add(op.id); else WORK.files.add(op.path);
      msg((why ? why + ", so it is not known whether the delete started or finished. " : "") + "Deleting " + (op.kind === "version" ? "the backup of " + op.when : op.dPath) + "… This page reads the backups again until it is gone, and says so here.");
      paintVersions(); paintFiles();
      let result = "unknown";
      for (let i = 0; i < WAIT / 3 && !v.closed; i++) {
        await sleep(3000);
        if (v.closed) return;
        await loadBackups();
        if (B.err) continue;
        const r = await confirmGone(op);
        if (r === "gone") { result = "gone"; break; }
      }
      WORK.versions.delete(op.id); WORK.files.delete(op.path);
      if (v.closed) return;
      await reload(true);
      if (result === "gone") {
        msg(op.kind === "version" ? "The backup of " + op.when + " is deleted: the server no longer lists it."
          : op.all ? "Deleted " + op.dPath + " from every backup of this machine: none of the " + plural(list().length, "backup", "backups") + " still has it."
            : "Removed " + op.dPath + " from the backup of " + op.when + ": that backup no longer has it. Other backups are not changed.", "ok");
      } else {
        msg("Not confirmed: after " + WAIT + " seconds " + (op.kind === "version" ? "the server still lists the backup of " + op.when + "." : op.dPath + " is still in " + (op.all ? "a backup" : "the backup of " + op.when) + ", or could not be read.")
          + " The server may still be working, or the delete failed. Look at the server's Activity page, then try again if needed.", "err");
      }
    }
    // "gone" only when the data shows it: the backup is not listed, or no backup still has the file.
    async function confirmGone(op) {
      if (op.kind === "version") return list().some(s => isOrWas(s, op.id)) ? "present" : "gone";
      const targets = op.all ? list() : list().filter(s => isOrWas(s, op.id));
      if (!targets.length) return "unknown"; // the backup it was deleted from is not listed any more: say nothing about the file
      for (const s of targets) {
        const r = await presence(s.id, op.path);
        if (r !== "gone") return r;
      }
      return "gone";
    }

    // ----- the backups -----
    function versionsHTML() {
      const head = n => html`<div class="card-head"><h2>Backups of this machine</h2>${n === null ? "" : html`<span class="hint">${plural(n, "backup", "backups")}</span>`}</div>`;
      if (!B.list && !B.err) return html`${head(null)}<p class="empty">Loading the backups…</p>`;
      if (!B.list) return html`${head(null)}<p class="msg err">The backups could not be listed: ${T(B.err)}. The server may be off or busy; if it is on, check the address under <a href="#/settings">Settings</a>.</p><div class="actions"><button type="button" class="btn" data-act="reload">Try again</button></div>`;
      const l = B.list;
      if (!l.length) return html`${head(0)}<p class="empty">There is no backup of this machine on the server yet. <a href="#/">Make one on This machine</a>.</p>`;
      return html`${head(l.length)}${B.err ? html`<p class="msg err">The list could not be refreshed just now (${T(B.err)}); it shows what was read earlier.</p>` : ""}
        <div class="rows">${l.slice(0, V.shown).map(s => {
          const sum = s.summary, paths = s.paths || [], working = WORK.versions.has(s.id);
          return html`<div class="vrow" data-fid="${s.id}"><div class="row">
            <span class="grow"><strong>${fmtWhen(s.time)}</strong> <span class="chip">${s.short_id}</span>${s.id === curFull ? html` <span class="chip">open above</span>` : ""}${isKept(s) ? html` <span class="chip">kept until you decide${keptNote(s) ? ": " + T(keptNote(s)) : ""}</span>` : ""}<br>
              <span class="meta">${sum ? plural(sum.total_files_processed, "file", "files") + " · " + fmtBytes(sum.total_bytes_processed) + (sum.data_added ? " · +" + fmtBytes(sum.data_added) + " new" : "") : "size not recorded"}</span>
              ${paths.length ? html`<br><span class="hint mono">${paths.slice(0, 5).map(T).join(", ")}${paths.length > 5 ? " and " + (paths.length - 5) + " more" : ""}</span>` : ""}</span>
            ${working ? html`<span class="meta">Deleting…</span>` : html`<span class="actions"><a class="btn small pri" href="${link("restore", s.short_id)}">Browse</a>
              <button type="button" class="btn small" data-act="restore-form" data-fid="${s.id}">Restore to a folder</button>
              <button type="button" class="btn small danger" data-act="restore-inplace" data-fid="${s.id}">Restore in place</button>
              <button type="button" class="btn small danger" data-act="del-version" data-fid="${s.id}">Delete this backup</button></span>`}
            <div class="vsub"></div></div></div>`;
        })}</div>
        ${l.length > V.shown ? html`<div class="actions"><button type="button" class="btn small" data-act="more-versions">Show ${Math.min(VPAGE, l.length - V.shown)} more of ${fmtNum(l.length - V.shown)} older backups</button></div>` : ""}`;
    }
    function paintVersions() {
      if (v.closed) return;
      const el = $("#rVersions");
      cancelAsks(el); // a repainted row cannot keep its question
      setHTML(el, versionsHTML());
    }
    // The list is reloaded from the server. After a rewrite a backup has a new id: it is followed by its first id.
    async function reload(afterRewrite) {
      await loadBackups();
      if (v.closed) return;
      const l = B.list;
      let files = false;
      if (l) {
        if (V.first) {
          V.first = false;
          const s = routeId ? findSnap(l, routeId) : null;
          if (routeId && !s) { F.state = "gone"; F.note = "This backup is not in the list of backups below. It may have been deleted; pick one from the list."; history.replaceState(null, "", link("restore")); }
          else if (s) { curFull = s.id; F.state = "loading"; files = true; }
        } else if (curFull && !cur()) {
          const moved = afterRewrite ? l.find(s => s.original === curFull) : null;
          if (moved) { curFull = moved.id; files = true; }
          else { F.token++; F.state = "gone"; curFull = ""; F.note = "This backup is not in the list of backups below any more. It may have been deleted or rewritten; pick it again from the list."; history.replaceState(null, "", link("restore")); }
        }
        const sig = l.map(s => s.id + "|" + (s.tags || []).join(",")).join(";");
        if (sig !== V.sig || B.err) { V.sig = sig; cancelAsks(); paintVersions(); }
        paintFiles();
        if (files) showFiles(F.path);
      } else { paintVersions(); paintFiles(); }
    }

    // ----- the open backup -----
    function filesHTML() {
      if (F.state === "gone") return html`<div class="cap">Files</div><p class="note">${F.note}</p>`;
      const snap = cur();
      if (F.state === "wait" || !snap) return html`<div class="cap">Files</div><p class="empty">${B.err && !B.list ? "The backups could not be listed, so this backup cannot be opened yet. Use Try again below." : "Loading…"}</p>`;
      const top = html`<div class="card-head"><h2>Backup of ${fmtWhen(snap.time)}</h2><a href="#/restore">Close</a></div>
        <div class="actions">${norm(F.path) !== "/" ? html`<button type="button" class="btn small" data-act="up">Up</button>` : ""}<span class="mono">${T(F.path)}</span></div>`;
      if (F.state === "loading") return html`${top}<p class="empty">Loading this folder…</p>`;
      if (F.state === "error") return html`${top}<p class="msg err">Could not list this folder: ${T(F.err)}. The server may be busy; try again in a moment.</p><div class="actions"><button type="button" class="btn" data-act="dir" data-path="${F.path}">Try again</button></div>`;
      if (!F.entries.length) return html`${top}<p class="empty">This folder is empty.</p>`;
      return html`${top}<div class="rows">${F.entries.slice(0, F.shown).map(e => {
        const working = WORK.files.has(e.path), isDir = e.type === "dir";
        return html`<div class="row"><span class="grow">${isDir ? html`<button type="button" class="linkbtn" data-act="dir" data-path="${e.path}">${T(e.name)}/</button>` : T(e.name)}<br>
            <span class="meta">${working ? "Deleting…" : isDir ? "folder" : fmtBytes(e.size) + (isZero(e.mtime) ? "" : " · " + fmtWhen(e.mtime))}</span></span>
          ${working ? "" : html`<span class="actions">${e.type === "file" ? html`<a class="btn small" href="${dlHref(snap.id, e.path)}" download="${e.name}">Download</a>` : ""}
            <button type="button" class="btn small danger" data-act="del-file" data-path="${e.path}" data-name="${e.name}" data-type="${e.type}">Delete</button></span>`}</div>`;
      })}</div>
        ${F.entries.length > F.shown ? html`<div class="actions"><button type="button" class="btn small" data-act="more-files">Show ${Math.min(PAGE, F.entries.length - F.shown)} more</button><span class="hint">Showing ${fmtNum(F.shown)} of ${fmtNum(F.entries.length)} entries.</span></div>` : ""}`;
    }
    function paintFiles() { const el = $("#rFiles"); if (el && !v.closed) setHTML(el, filesHTML()); }
    async function showFiles(path) {
      const snap = cur();
      if (!snap) return;
      const tok = ++F.token;
      F.path = path; F.state = "loading"; F.shown = PAGE; F.entries = [];
      history.replaceState(null, "", withQuery(link("restore", snap.short_id), { path: norm(path) === "/" ? "" : path }));
      paintFiles();
      try {
        const l = await getJSON(qs("/api/ls", { id: snap.id, path }), SLOW);
        if (tok !== F.token || v.closed) return;
        F.entries = (Array.isArray(l) ? l : []).sort((a, b) => (a.type === "dir" ? 0 : 1) - (b.type === "dir" ? 0 : 1) || String(a.name).localeCompare(String(b.name)));
        F.state = "ok";
      } catch (e) {
        if (tok !== F.token || v.closed) return;
        F.state = "error"; F.err = e.message;
      }
      paintFiles();
    }

    // ----- find -----
    function foundHTML() {
      if (FD.state === "loading") return html`<p class="empty">Searching every backup (this can take minutes on a large backup)…</p>`;
      if (FD.state === "error") return html`<p class="msg err">The search failed: ${T(FD.err)}. The server may be off or busy.</p><div class="actions"><button type="button" class="btn" data-act="find">Try again</button></div>`;
      if (FD.state === "none") return html``;
      if (!FD.list.length) return html`<p class="empty">No file called ${T(FD.q)} in any backup of this machine.</p>`;
      return html`<div class="rows">${FD.list.map((f, i) => html`<div class="row"><span class="grow"><span class="mono">${T(f.path)}</span><br>
          <span class="meta">${f.type === "dir" ? "folder · " : ""}${f.gone_time ? "missing since " + fmtWhen(f.gone_time) : "still there"} · in ${plural(f.versions, "backup", "backups")}, last in the backup of ${fmtWhen(f.last_time)}</span></span>
          <span class="actions"><button type="button" class="btn small" data-act="open-found" data-index="${i}">Open that backup</button>
          <button type="button" class="btn small" data-act="restore-beside" data-index="${i}">Restore beside the original</button></span><div class="vsub"></div></div>`)}</div>
        <p class="hint">Restoring beside the original puts the newest copy next to where the file was, in a new folder named after the file with “.restored-” and the time added. Nothing is overwritten.</p>
        ${FD.list.length >= 200 ? html`<p class="hint">Showing the first 200 matches; use a longer name to narrow it down.</p>` : ""}`;
    }
    function paintFound() { if (!v.closed) setHTML($("#rFound"), foundHTML()); }
    async function find() {
      if (FD.state === "loading") return;
      const q = $("#rFind").value.trim();
      if (!q) { FD.state = "none"; setHTML($("#rFound"), html`<p class="msg">Type a file name or a pattern first, for example report.pdf or *.jsonl.</p>`); return; }
      const tok = ++FD.token;
      FD.q = q; FD.state = "loading"; paintFound();
      try { FD.list = (await getJSON(qs("/api/find", { q }), SLOW)) || []; FD.state = "ok"; } catch (e) { FD.state = "error"; FD.err = e.message; }
      if (tok === FD.token) paintFound();
    }

    // ----- restoring: the result is reported when the agent says the run ended -----
    function followRestore() {
      if (!pending || !S.status || v.closed) return;
      const live = S.status.live || {}, lr = S.status.last_run;
      if (live.running) { pending.seen = true; return; }
      if (!pending.seen && Date.now() - pending.t < 15000) return;
      const mine = lr && lr.kind === "restore" && okTime(lr.started_at) && ms(lr.started_at) >= pending.t - 3000;
      const p = pending; pending = null;
      if (!mine) { msg("The restore was accepted, but the agent has recorded no result for it. Look at This machine before trying again.", "err"); return; }
      if (lr.ok) msg(html`Restore finished: <span class="mono">${T(lr.message)}</span>`, "ok");
      else if (lr.message === "cancelled") msg("The restore was stopped before it finished. Some files may have been written.", "err");
      else msg(html`The restore failed: <span class="mono">${T(lr.message)}</span>. Likely cause: the server could not be reached or the folder cannot be written. Check the folder and the server, then try again.`, "err");
    }
    const okTime = t => !isZero(t) && isFinite(ms(t));
    async function sendRestore(body, m, what) {
      const t = Date.now();
      try { await postJSON(body.url, body.data, SLOW); } catch (e) { say(m, failText(e, "The restore was not started"), "err"); return false; }
      pending = { t, seen: false };
      setHTML(m, html`The agent accepted the restore (${what}). Watch it on <a href="#/">This machine</a>; the result is shown here when it ends.`);
      m.className = "msg ok";
      refreshStatus();
      return true;
    }
    v.on("status", followRestore);

    // ----- handlers: the backups -----
    v.act("reload", async () => { await reload(false); });
    v.act("more-versions", () => { V.shown += VPAGE; paintVersions(); });
    v.act("restore-form", btn => {
      const row = btn.closest(".vrow"), fid = btn.dataset.fid, s = list().find(x => x.id === fid);
      if (!s) { msg(changedText("restored"), "err"); return; }
      setHTML($(".vsub", row), html`<div class="form"><label class="field">Folder to restore into<input class="rTarget" data-enter="restore-go" data-fid="${fid}" autocomplete="off" spellcheck="false" placeholder="/home/me/restored"></label>
        <p class="hint">The files of the backup of ${fmtWhen(s.time)} are written into this folder on this machine, below it in their original folder structure. Files with the same name inside it are replaced; nothing outside it is touched.</p>
        <div class="actions"><button type="button" class="btn small" data-act="restore-pick">Choose a folder…</button><button type="button" class="btn pri small" data-act="restore-go" data-fid="${fid}">Start restore</button><button type="button" class="btn small" data-act="restore-cancel">Cancel</button></div><p class="msg" data-rmsg></p></div>`);
      $(".rTarget", row).focus();
    });
    v.act("restore-cancel", btn => setHTML($(".vsub", btn.closest(".vrow")), html``));
    v.act("restore-pick", async btn => {
      const row = btn.closest(".vrow"), dest = await pickFolder({ title: "Choose the folder to restore into", choose: "Choose this folder" });
      if (dest !== null && row.isConnected) { $(".rTarget", row).value = dest; $("[data-rmsg]", row).textContent = ""; }
    });
    const restoreGo = async el => {
      const row = el.closest(".vrow"), m = $("[data-rmsg]", row), fid = el.dataset.fid;
      if (busy.has("restore")) return;
      const target = $(".rTarget", row).value.trim(), s = list().find(x => x.id === fid);
      const bad = targetProblem(target);
      if (bad) { say(m, bad, "err"); return; }
      if (!s || !FULL.test(fid)) { say(m, changedText("restored"), "err"); return; }
      busy.add("restore");
      say(m, "Starting the restore…");
      try { await sendRestore({ url: "/api/restore", data: { id: fid, target, mode: "folder" } }, m, "into " + T(target)); } finally { busy.delete("restore"); }
    };
    v.act("restore-go", restoreGo);
    v.enter("restore-go", restoreGo);
    v.act("restore-inplace", async btn => {
      if (busy.has("op")) return;
      const s = list().find(x => x.id === btn.dataset.fid), row = btn.closest(".vrow");
      if (!s) { msg(changedText("restored"), "err"); return; }
      if (!FULL.test(s.id)) { msg(changedText("restored"), "err"); return; }
      const op = Object.freeze({ id: s.id, when: fmtWhen(s.time), where: (s.paths || []).length ? listWords(s.paths.map(T)) : "the folders it backed up" });
      busy.add("op");
      try {
        const slot = $(".vsub", row), WORD = "OVERWRITE";
        const asking = ask(slot, { text: html`Restore the backup of ${op.when} in place? This OVERWRITES the files in ${op.where} on this machine that differ from that backup; they become what they were in that backup. Files that are not in the backup are left alone. This cannot be undone.</p><p><label class="field"><span>Type ${WORD} to confirm</span><input class="rWord" autocomplete="off" spellcheck="false"></label></p><p class="hint rWordHint">`, yes: "Overwrite the files on this machine", danger: true });
        // The confirm button stays disabled, and the sentence below says why, until the field holds exactly the word.
        const word = $(".rWord", slot), go = $("[data-ask=yes]", slot), hint = $(".rWordHint", slot);
        const sync = () => { const ok = word.value === WORD; go.disabled = !ok; hint.textContent = ok ? "" : "The button stays disabled until the field says exactly " + WORD + " (capital letters)."; };
        word.addEventListener("input", sync);
        sync();
        const yes = await asking;
        if (v.closed) return;
        paintVersions();
        if (yes === null) { msg(changedText("restored"), "err"); return; }
        if (!yes) return;
        if (!list().some(x => x.id === op.id)) { msg(changedText("restored"), "err"); return; }
        const m = $("#rMsg"); say(m, "Starting the restore…");
        await sendRestore({ url: "/api/restore", data: { id: op.id, mode: "inplace" } }, m, "in place, from the backup of " + op.when);
      } finally { busy.delete("op"); }
    });
    v.act("del-version", async btn => {
      if (busy.has("op")) return;
      const s = list().find(x => x.id === btn.dataset.fid), row = btn.closest(".vrow");
      if (!s) { msg(changedText("deleted"), "err"); return; }
      const op = Object.freeze({ kind: "version", url: "/api/delete-version", id: s.id, when: fmtWhen(s.time) });
      busy.add("op");
      try {
        const yes = await ask($(".vsub", row), { text: html`Delete the whole backup of ${op.when} from the server and from every offsite storage? Other backups are not affected. This cannot be undone.`, yes: "Delete this backup", danger: true });
        if (v.closed) return;
        paintVersions();
        if (yes === null) { msg(changedText("deleted"), "err"); return; }
        if (!yes) return;
        const started = await startJob(op, t => msg(t, "err"));
        if (started && !v.closed) await follow(op, started === true ? "" : started);
      } finally { busy.delete("op"); }
    });

    // ----- handlers: files and find -----
    v.act("dir", btn => showFiles(btn.dataset.path));
    v.act("up", () => showFiles(parentDir(F.path)));
    v.act("more-files", () => { F.shown += PAGE; paintFiles(); });
    v.act("find", find);
    v.enter("find", find);
    v.act("open-found", btn => {
      const f = FD.list[Number(btn.dataset.index)];
      if (f) go(withQuery(link("restore", f.last_id), { path: parentDir(f.path) }));
    });
    v.act("restore-beside", async btn => {
      if (busy.has("op")) return;
      const f = FD.list[Number(btn.dataset.index)], slot = $(".vsub", btn.closest(".row"));
      if (!f) return;
      const op = Object.freeze({ path: f.path, dPath: T(f.path) });
      busy.add("op");
      try {
        const yes = await ask(slot, { text: html`Restore the newest copy of ${op.dPath} next to where it was? It goes into a new folder named after the file with “.restored-” and the time added. Nothing is overwritten.`, yes: "Restore beside the original" });
        setHTML(slot, html``);
        if (!yes || v.closed) return;
        const m = $("#rMsg"); say(m, "Starting the restore…");
        await sendRestore({ url: "/api/restore-path", data: { path: op.path } }, m, "beside " + op.dPath);
      } finally { busy.delete("op"); }
    });

    // ----- handlers: the delete dialog -----
    const dlg = () => $("#rDel");
    const delButtons = () => html`<button type="button" class="btn danger" data-act="del-go">Delete</button><button type="button" class="btn" data-act="del-cancel">Cancel</button>`;
    const scope = () => ($("input[name=rDelScope]:checked", dlg()) || {}).value || "version";
    const lockForm = on => $$("input", dlg()).forEach(i => { i.disabled = on; });
    const what = b => b.type === "dir" ? "the folder " + b.dPath + " and everything in it" : b.dPath;
    const scopeText = (b, all) => all
      ? html`From ALL backups of this machine. It is removed from every backup, on the server and on every offsite storage, and the space is freed. This cannot be undone.`
      : html`From this backup only (${b.when}). It stays in the other backups. It is removed from this backup on the server and on every offsite storage that keeps a copy of it.`;
    const fileText = op => op.all
      ? html`Delete ${what(op)} from ALL backups of this machine? It is removed from every backup, on the server and on every offsite storage, and the space is freed. This cannot be undone.`
      : html`Delete ${what(op)} from the backup of ${op.when} only? It is removed from that backup on the server and on every offsite storage that keeps a copy of it. It stays in the other backups. This cannot be undone.`;
    v.act("del-file", btn => {
      if (busy.has("op")) return;
      const snap = cur();
      if (!snap || F.state !== "ok") { msg(changedText("deleted"), "err"); return; }
      const path = btn.dataset.path, name = btn.dataset.name;
      delBase = Object.freeze({ id: snap.id, when: fmtWhen(snap.time), path, name, type: btn.dataset.type, dPath: T(path), dName: T(name), marked: T(path) !== path || T(name) !== name });
      $("#rDelPath").textContent = delBase.dPath;
      $("#rDelName").textContent = delBase.dName;
      setHTML($("#rDelOne"), scopeText(delBase, false));
      setHTML($("#rDelAll"), scopeText(delBase, true));
      $("input[name=rDelScope][value=version]", dlg()).checked = true;
      $("#rDelConfirm").value = ""; $("#rDelCheck").checked = false;
      $("#rDelConfirmBox").hidden = true; $("#rDelMarkBox").hidden = !delBase.marked;
      $("#rDelMark").textContent = "This name contains characters that cannot be typed (shown above as ⟨U+…⟩), so it cannot be confirmed by typing it.";
      lockForm(false);
      say($("#rDelMsg"), "");
      setHTML($("#rDelActions"), delButtons());
      dlg().showModal();
    });
    v.change("del-scope", () => { $("#rDelConfirmBox").hidden = scope() !== "all" || !!(delBase && delBase.marked); say($("#rDelMsg"), ""); });
    v.act("del-cancel", () => dlg().close());
    v.act("del-go", async () => {
      if (busy.has("op") || !delBase) return;
      const m = $("#rDelMsg"), acts = $("#rDelActions");
      // The record: what the dialog was opened for, plus the scope read once now. Text and request both come from it.
      const op = Object.freeze({ ...delBase, kind: "file", url: "/api/purge", all: scope() === "all" });
      if (op.all) {
        if (op.marked) { if (!$("#rDelCheck").checked) { say(m, "Tick the box first: it says you have read the name above.", "err"); return; } }
        else if ($("#rDelConfirm").value !== op.name) { say(m, "Type the file name first.", "err"); return; }
      }
      if (!complete(op)) { say(m, "This delete is incomplete, so nothing was sent. Nothing was deleted.", "err"); return; }
      if (!stillThere(op)) { say(m, changedText("deleted"), "err"); return; }
      busy.add("op"); lockForm(true);
      try {
        const yes = await ask(acts, { text: fileText(op), yes: "Delete", danger: true });
        if (v.closed) return;
        setHTML(acts, delButtons());
        if (yes === null) { say(m, changedText("deleted"), "err"); return; }
        if (!yes) return;
        const started = await startJob(op, t => say(m, t, "err"));
        if (!started || v.closed) return;
        lockForm(false);
        dlg().close();
        await follow(op, started === true ? "" : started);
      } finally { if (!v.closed) lockForm(false); busy.delete("op"); }
    });
    $("#rDelConfirm").addEventListener("input", () => say($("#rDelMsg"), ""));
    dlg().addEventListener("cancel", e => { if (busy.has("op")) e.preventDefault(); }); // not while the question is open

    // ----- start -----
    paintVersions();
    paintFiles();
    paintFound();
    await reload(false);
  }
})();
