"use strict";
// restore.js: restore files. Choose a machine or a folder set, choose a backup,
// browse it, find a file in every backup, compare two backups, download, restore
// to a folder, delete (a file from one backup, a file from all, a whole backup)
// and release a kept backup. This page reads and DELETES backups, so:
//  - a delete is built once, as a frozen record (source, full backup id or the
//    explicit "all", exact path, display strings); the question and the request
//    body both come from that record and from nothing else;
//  - just before sending, the record is checked against what is on screen;
//  - nothing is shown as removed until the server has said so (202, then the
//    recorded result of the job, newer than a reference taken before sending).
// File and folder names come from machines and from the filesystem: they are
// shown only through showText and html`` or textContent; requests and data-
// attributes carry the raw value.
(function () {
  route("/restore", renderChoose);
  route("/restore/:host", renderHost);
  route("/restore/:host/:id", renderHost);

  const PAGE = 200;   // directory entries shown at once
  const VPAGE = 50;   // backups shown at once
  const WAIT = 90;    // seconds to wait for the recorded result of a job
  const sleep = n => new Promise(r => setTimeout(r, n));
  const SLOW = { timeout: 0 }; // everything that talks to a repository
  const T = showText;
  const FULL = /^[0-9a-f]{64}$/;
  const changedText = what => "This backup changed while the question was open. Nothing was " + what + ". Check the list and try again.";

  function parentDir(d) { const i = d.replace(/\/+$/, "").lastIndexOf("/"); return i <= 0 ? "/" : d.slice(0, i); }
  const norm = p => String(p).replace(/\/+$/, "") || "/";
  async function loadVersions(host) {
    const all = await getJSON(qs("/api/snapshots", { host }), SLOW);
    return (all || []).filter(s => s.hostname === host).sort((a, b) => ms(b.time) - ms(a.time));
  }
  // A backup of this list by full id, short id or a prefix that names exactly one.
  function findSnap(list, id) {
    if (!id) return null;
    const exact = list.filter(s => s.id === id || s.short_id === id);
    if (exact.length) return exact.length === 1 ? exact[0] : null;
    const pre = list.filter(s => (s.id || "").startsWith(id));
    return pre.length === 1 ? pre[0] : null;
  }
  const keptWords = (t, note) => t === "hold" ? "kept until you decide" : "kept" + (note ? ": " + T(note) : "");
  // restic keeps the FIRST id of a rewritten backup in `original`: that is how a backup is followed through rewrites.
  const lineage = s => s.original || s.id;
  const noteOf = s => ((s.tags || []).find(t => t.startsWith("note:")) || "").slice(5);
  function keptChip(s) {
    const held = ["hold", "pin"].filter(t => (s.tags || []).includes(t)), note = noteOf(s);
    if (!held.length) return "";
    return html`${held.map(t => html`<span class="chip">${keptWords(t, note)}</span> `)}<button class="btn small" data-act="release" data-fid="${s.id}">${held.length > 1 ? "Release both" : "Release"}</button>`;
  }
  const dlHref = (host, id, path) => qs("/api/download", { id, path, host });
  // Reference point for a job's result: the end time of its latest recorded run.
  // Throws when the status cannot be read: then nothing is sent.
  async function endedAt(job) {
    const st = await getJSON("/api/status");
    return ((st.jobs || {})[job] || {}).ended_at || "";
  }
  // Words for a failed request. 409 and 400 mean nothing was started.
  function failText(e, lead, tail) {
    if (e.network) return "The server did not answer, so it is not known whether this started. Look at Activity before trying again.";
    if (e.status === 409) {
      const m = /^a job is already running: (.+)$/.exec(e.message || "");
      const what = m ? jobWords(m[1].split("@")[0], "", "now") : "A restore";
      return T(what) + " is running. Nothing was started; try again when it has finished.";
    }
    return lead + ": " + T(e.message) + "." + (tail ? " " + tail : "");
  }
  function targetProblem(t) {
    if (!t) return "Type the folder on this server to restore into.";
    if (/[\u0000\n]/.test(t)) return "The folder contains a line break or a NUL character.";
    if (!t.startsWith("/")) return "The folder must be an absolute path, starting with /.";
    const p = t.replace(/\/$/, "");
    if (p === "") return "The folder cannot be / (restoring there would overwrite the whole server).";
    if (p.split("/").slice(1).some(x => x === "" || x === "." || x === "..")) return "The folder must be a plain path, without ., .. or //.";
    return "";
  }

  // The side list of every machine and folder set.
  function chooser(st, current) {
    const s = sources(st);
    const items = list => list.map(c => html`<a class="item" href="${link("restore", c.hostname)}"${c.hostname === current ? raw(' aria-current="true"') : ""}>${dot(sourceState(c, st).state)}<span class="grow">${T(c.hostname)}</span><span class="meta">${isZero(c.last_snapshot) ? "no backup" : fmtAgo(c.last_snapshot, true)}</span></a>`);
    return html`<aside class="side" aria-label="Choose what to restore from">${sideFold("Machines and folder sets", current ? T(current) : "", html`<div class="cap">Machines</div>
      ${s.machines.length ? items(s.machines) : html`<p class="hint">No machine yet.</p>`}
      <div class="cap">This server's folders</div>
      ${s.folders.length ? items(s.folders) : html`<p class="hint">No folder set yet.</p>`}`)}</aside>`;
  }

  async function renderChoose(v) {
    setHTML(v.el, html`<p class="empty">Loading…</p>`);
    await whenStatus();
    if (v.closed) return;
    const paint = () => {
      const st = S.status, s = sources(st);
      const list = (title, rows, none) => html`<section class="card"><div class="cap">${title}</div>
        ${rows.length ? html`<div class="rows">${rows.map(c => html`<a class="item" href="${link("restore", c.hostname)}">${dot(sourceState(c, st).state)}<span class="grow">${T(c.hostname)}</span><span class="meta">${isZero(c.last_snapshot) ? "no backup yet" : "last backup " + fmtAgo(c.last_snapshot)}</span></a>`)}</div>` : html`<p class="empty">${none}</p>`}</section>`;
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
  function delDialog() {
    return html`<dialog id="rDel" class="dialog" aria-labelledby="rDelTitle"><div class="form">
      <h2 id="rDelTitle">Delete a file from backups</h2>
      <div class="mono" id="rDelPath"></div>
      <label class="check"><input type="radio" name="rDelScope" value="version" checked data-change="del-scope"><span id="rDelOne"></span></label>
      <label class="check"><input type="radio" name="rDelScope" value="all" data-change="del-scope"><span id="rDelAll"></span></label>
      <div id="rDelConfirmBox" hidden><label class="field"><span>Type the file name <span class="mono" id="rDelName"></span> to confirm</span><input id="rDelConfirm" autocomplete="off" spellcheck="false"></label></div>
      <div id="rDelMarkBox" hidden><p class="hint" id="rDelMark"></p><label class="check"><input type="checkbox" id="rDelCheck"><span>I have read the name above and want to delete it</span></label></div>
      <p class="msg" id="rDelMsg"></p>
      <div class="actions" id="rDelActions">${delButtons()}</div></div></dialog>`;
  }

  async function renderHost(v) {
    const host = v.params.host, routeId = v.params.id || "";
    setHTML(v.el, html`<p class="empty">Loading…</p>`);
    await whenStatus();
    if (v.closed) return;
    const known = (S.status.clients || {})[host];
    if (!known) {
      setHTML(v.el, html`<div class="split">${chooser(S.status, "")}<div class="page"><h1 class="title">${T(host)}</h1><p class="lead">This server knows no machine or folder set called ${T(host)}. <a href="#/restore">Choose one from the list</a>.</p></div></div>`);
      return;
    }
    const isSet = known.kind === "server";
    // Storage names are read when a sentence is composed, never earlier.
    const stor = () => T(storageLabel(((S.status.clients || {})[host] || known).storage || ""));
    const dHost = T(host);
    let curFull = "", cmpFull = "", curKey = "";        // full ids of the open backup and of the one it is compared with
    const compareRoute = routeId ? (v.query.get("compare") || "") : "";
    const V = { state: "loading", list: [], err: "", shown: VPAGE, seq: 0, sig: "", first: true };
    const F = { state: routeId ? "wait" : "none", entries: [], shown: PAGE, err: "", path: v.query.get("path") || "/", token: 0, note: "" };
    const D = { state: compareRoute ? "loading" : "none", d: null, err: "" };
    const FD = { state: "none", list: [], q: "", err: "", token: 0 };
    const WORK = { files: new Set(), versions: new Set() }; // being removed on the server right now
    const busy = new Set();
    let delBase = null;          // the file the delete dialog was opened for

    setHTML(v.el, html`<div class="split"><div id="rSide"></div><div class="page">
      <header class="page-head" id="rHead"></header>
      <p class="msg" id="rMsg" role="status"></p>
      ${compareRoute ? html`<section class="card" id="rDiff" aria-label="What changed"></section>` : ""}
      ${routeId ? html`<section class="card" id="rFiles" aria-label="Files of the backup"></section>` : ""}
      <section class="card" aria-label="Find a file"><div class="cap">Find a file in every backup of ${dHost}</div>
        <label class="field">File name or pattern<input id="rFind" data-enter="find" autocomplete="off" spellcheck="false" placeholder="find by file name: report.pdf, *.jsonl"></label>
        <div class="actions"><button class="btn pri small" data-act="find">Find</button></div>
        <div id="rFound"></div></section>
      <section class="card" id="rVersions" aria-label="Backups"></section>
      ${delDialog()}</div></div>`);
    const msg = (t, k) => {
      const el = $("#rMsg");
      if (!el || v.closed) return;
      if (t instanceof Raw) setHTML(el, t); else el.textContent = t || "";
      el.className = "msg" + (k ? " " + k : "");
    };
    const cur = () => V.list.find(s => s.id === curFull) || null;
    const cmp = () => V.list.find(s => s.id === cmpFull) || null;
    const whenOf = s => s ? fmtWhen(s.time) : "an unknown backup";

    // ----- open questions: cancelled cleanly when what they ask about is repainted -----
    const asks = new Set();
    // Resolves true/false like askConfirm, or null when the question was cancelled.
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

    // ----- records: what a delete or release is about -----
    const complete = op => !!op.host && (op.kind === "file"
      ? typeof op.all === "boolean" && op.path.startsWith("/") && (op.all || FULL.test(op.id))
      : FULL.test(op.id));
    // Does the record still describe what is on screen?
    function stillThere(op) {
      if (v.closed || op.host !== host || V.state !== "ok") return false;
      const s = V.list.find(x => x.id === op.id);
      if (op.kind === "file") {
        if (F.state !== "ok" || norm(parentDir(op.path)) !== norm(F.path)) return false;
        if (!F.entries.some(e => e.path === op.path)) return false;
        return op.all ? !!cur() : !!s && curFull === op.id;
      }
      if (!s) return false;
      return op.kind !== "release" || op.tags.every(t => (s.tags || []).includes(t));
    }
    const bodyOf = op => op.kind === "version" ? { host: op.host, id: op.id }
      : op.all ? { host: op.host, path: op.path, all: true } : { host: op.host, path: op.path, version: op.id };
    // Reads the reference, re-checks, sends. Returns { before } once the server has answered 202, else null (fail got the reason).
    async function startJob(op, fail) {
      let before;
      try { before = await endedAt(op.job); } catch (e) {
        fail("Nothing was deleted: the server's status could not be read (" + T(e.message) + "), so the result could not be followed. Try again in a moment.");
        return null;
      }
      if (!complete(op)) { fail("This delete is incomplete, so nothing was sent. Nothing was deleted. Check the list and try again."); return null; }
      if (!stillThere(op)) { fail(changedText("deleted")); return null; }
      try { await postJSON(op.url, bodyOf(op), SLOW); } catch (e) { fail(failText(e, "Could not delete it", "Nothing was deleted.")); return null; }
      return { before };
    }
    // The recorded result of the job, accepted only when it ended after `before`.
    async function awaitResult(job, before) {
      const t0 = before && !isZero(before) ? ms(before) : -Infinity;
      for (let i = 0; i < WAIT; i++) {
        await sleep(1000);
        if (v.closed) return { closed: true };
        let st;
        try { st = await getJSON("/api/status"); } catch (e) { continue; }
        const j = (st.jobs || {})[job];
        if (j && !isZero(j.ended_at) && ms(j.ended_at) > t0) return { job: j };
      }
      return { unknown: true };
    }
    function storageLinks(labels) {
      const offs = (S.status && S.status.offsite) || [];
      return labels.map((l, i) => { const o = offs.find(x => x.label === l); return html`${i ? ", " : ""}${o ? html`<a href="${link("storage", o.id)}">${T(l)}</a>` : T(l)}`; });
    }
    function outcome(op, r) {
      if (r.unknown) return [html`The outcome is not known: the server has recorded no result yet. Look at <a href="#/activity">Activity</a> before trying again.`, "err"];
      const j = r.job;
      if (j.ok) {
        if (op.kind === "version") return [isSet ? "The backup " + op.short + " was deleted from " + stor() + "." : "The backup " + op.short + " was deleted from this server and every offsite storage.", "ok"];
        return [op.all
          ? "Deleted " + op.dPath + " from every backup of " + dHost + (isSet ? " on every offsite storage." : ", on this server and on every offsite storage.")
          : "Removed " + op.dPath + " from the backup of " + op.when + (isSet ? " on " + stor() + "." : ", on this server and on every offsite storage that keeps a copy of it."), "ok"];
      }
      const m = /^incomplete: failed on (.+)$/.exec(j.message || "");
      if (op.kind === "version" && !isSet && m) {
        const labels = m[1].split(", ");
        return [html`The backup ${op.short} is gone from this server, but ${labels.length > 1 ? "these storages still have a copy of" : "this storage still has a copy of"} it: ${storageLinks(labels)}. Deleting it again from here is not possible, because the copy on this server is gone. Open that storage's page to remove the copy there.`, "err"];
      }
      return [html`It did not finish: ${T(plainMsg(j.message))}. What finished stays done; run the same delete again to finish the rest, or look at <a href="#/activity">Activity</a> for the log.`, "err"];
    }
    // After the server's 202: show it as in progress, wait for its result, reload from the server, say what happened.
    async function follow(op, before) {
      if (op.kind === "version") WORK.versions.add(op.id); else WORK.files.add(op.path);
      msg("Removing " + (op.kind === "version" ? "the backup " + op.short : op.dPath) + "… The page follows it and shows the result here.");
      paintVersions(); paintFiles();
      const r = await awaitResult(op.job, before);
      WORK.versions.delete(op.id); WORK.files.delete(op.path);
      if (r.closed) return;
      await reloadVersions(op.kind !== "version", true);
      const [t, k] = outcome(op, r);
      msg(t, k);
    }

    // ----- header and side list (follow the status) -----
    function paintHead() {
      if (v.closed) return;
      setHTMLIfChanged($("#rSide"), chooser(S.status, host));
      setHTMLIfChanged($("#rHead"), html`<div><h1 class="title">${dHost}</h1>
        <p class="lead">${isSet ? html`Backups of this folder set are shown from ${stor()}, its offsite storage. You can browse them and download single files.` : "Choose a backup below, then browse its files, download them or restore it to a folder on this server."}</p></div>
        <div class="actions"><a class="btn" href="${isSet ? link("folders", host) : link("machines", host)}">Back to its page</a></div>`);
    }

    // ----- the backups -----
    function versionsHTML() {
      const head = n => html`<div class="card-head"><h2>Backups</h2>${n === null ? "" : html`<span class="hint">${plural(n, "backup", "backups")}</span>`}</div>`;
      if (V.state === "loading") return html`${head(null)}<p class="empty">Loading the backups…</p>`;
      if (V.state === "error") return html`${head(null)}<p class="msg err">The backups could not be listed: ${T(V.err)}. If a job is busy with the storage, try again in a moment; if it stays like this, check the storage under Storage.</p><div class="actions"><button class="btn" data-act="reload-versions">Try again</button></div>`;
      const list = V.list;
      if (!list.length) return html`${head(0)}<p class="empty">No backup of ${dHost} yet.</p>`;
      return html`${head(list.length)}
        ${isSet ? html`<p class="hint">Restoring a whole backup to a folder is not offered for folder sets: their backups are stored only on offsite storage, and the server refuses to restore them from here. Open a backup and download the files you need.</p>` : ""}
        ${list.length === 1 ? html`<p class="hint">Comparing needs two backups of the same ${isSet ? "folder set" : "machine"}. There is only one so far; "Changes" appears once a second backup exists.</p>` : ""}
        <div class="rows">${list.slice(0, V.shown).map((s, i) => {
          const sum = s.summary, parent = list[i + 1], paths = s.paths || [], kept = keptChip(s), working = WORK.versions.has(s.id);
          return html`<div class="vrow" data-id="${s.short_id}" data-fid="${s.id}"><div class="row">
            <span class="grow"><strong>${fmtWhen(s.time)}</strong> <span class="chip">${s.short_id}</span>${s.id === curFull ? html` <span class="chip">open above</span>` : ""}<br>
              <span class="meta">${sum ? plural(sum.total_files_processed, "file", "files") + " · " + fmtBytes(sum.total_bytes_processed) + (sum.data_added ? " · +" + fmtBytes(sum.data_added) + " new" : "") : "size not recorded"}</span>
              ${paths.length ? html`<br><span class="hint mono">${paths.slice(0, 5).map(T).join(", ")}${paths.length > 5 ? " and " + (paths.length - 5) + " more" : ""}</span>` : ""}
              ${kept && !working ? html`<br>${kept}` : ""}</span>
            ${working ? "" : html`<span class="actions"><a class="btn small pri" href="${link("restore", host, s.short_id)}">Browse</a>
              ${parent ? html`<a class="btn small" href="${withQuery(link("restore", host, s.short_id), { compare: parent.short_id })}">Changes</a>` : ""}
              ${isSet ? "" : html`<button class="btn small" data-act="restore-form" data-fid="${s.id}">Restore to a folder</button>`}
              <button class="btn small danger" data-act="del-version" data-fid="${s.id}">Delete</button></span>`}</div>
            <div class="vsub">${working ? html`<p class="msg">Removing…</p>` : ""}</div></div>`;
        })}</div>
        ${list.length > V.shown ? html`<div class="actions"><button class="btn small" data-act="more-versions">Show ${Math.min(VPAGE, list.length - V.shown)} more of ${fmtNum(list.length - V.shown)} older backups</button></div>` : ""}`;
    }
    function paintVersions() {
      if (v.closed) return;
      const el = $("#rVersions");
      cancelAsks(el); // a repainted row cannot keep its question
      setHTML(el, versionsHTML());
    }

    // The list is reloaded by sequence number: an older answer never overwrites a newer one.
    // After a change the ids may have changed (a rewrite gives a backup a new id).
    async function reloadVersions(afterRewrite, refreshFolder) {
      const mine = ++V.seq;
      let list = null, err = "";
      try { list = await loadVersions(host); } catch (e) { err = e.message || "unknown error"; }
      if (mine !== V.seq || v.closed) return;
      if (!list) { V.state = "error"; V.err = err; cancelAsks(); paintVersions(); paintFiles(); return; }
      const sig = list.map(s => s.id + "|" + (s.tags || []).join(",")).join(";");
      const changed = V.first || V.state !== "ok" || sig !== V.sig;
      V.list = list; V.state = "ok"; V.err = ""; V.sig = sig;
      let files = !!refreshFolder && !!curFull, diff = false;
      if (V.first) {
        V.first = false;
        // A machine is checked like a folder set: the id must be in THIS source's list.
        const s = routeId ? findSnap(list, routeId) : null;
        if (routeId && !s) {
          F.state = "foreign"; F.note = html`This backup does not belong to ${dHost}.`;
          history.replaceState(null, "", link("restore", host));
        } else if (s) { curFull = s.id; F.state = "loading"; files = true; }
        const c = compareRoute && s ? findSnap(list, compareRoute) : null;
        if (c && c.id !== s.id) { cmpFull = c.id; diff = true; } else if (compareRoute) { const d = $("#rDiff"); if (d) d.remove(); D.state = "none"; }
      } else if (curFull && !cur()) {
        const moved = afterRewrite && curKey ? list.find(s => lineage(s) === curKey) : null;
        if (moved) {
          curFull = moved.id; files = true;
          if (cmpFull) { cmpFull = ""; D.state = "none"; const d = $("#rDiff"); if (d) d.remove(); } // its older backup has a new id as well
        } else {
          F.token++; F.state = "gone"; files = false; curFull = ""; cmpFull = ""; D.state = "none";
          const d = $("#rDiff"); if (d) d.remove();
          F.note = afterRewrite ? "This backup was rewritten; pick it again from the list." : "This backup is not in the list of backups below. It may have been deleted or rewritten; pick it again from the list.";
          history.replaceState(null, "", link("restore", host));
        }
      }
      if (cur()) curKey = lineage(cur());
      if (changed) { cancelAsks(); paintVersions(); paintFiles(); paintDiff(); }
      if (files) showFiles(F.path);
      if (diff) showDiff();
    }

    // ----- the open backup -----
    function filesHTML() {
      if (F.state === "foreign" || F.state === "gone") return html`<div class="cap">Files</div><p class="note">${F.note}</p>`;
      const snap = cur();
      if (F.state === "wait" || !snap) return html`<div class="cap">Files</div><p class="empty">${V.state === "error" ? "The backups could not be listed, so this backup cannot be opened yet. Use Try again below." : "Loading…"}</p>`;
      const top = html`<div class="card-head"><h2>Backup of ${fmtWhen(snap.time)}</h2><span class="chip">${snap.short_id}</span></div>
        <div class="actions">${norm(F.path) !== "/" ? html`<button class="btn small" data-act="up">Up</button>` : ""}<span class="mono">${T(F.path)}</span></div>`;
      if (F.state === "loading") return html`${top}<p class="empty">Loading this folder…</p>`;
      if (F.state === "error") return html`${top}<p class="msg err">Could not list this folder: ${T(F.err)}</p><div class="actions"><button class="btn" data-act="dir" data-path="${F.path}">Try again</button></div>`;
      if (!F.entries.length) return html`${top}<p class="empty">This folder is empty.</p>`;
      return html`${top}<div class="rows">${F.entries.slice(0, F.shown).map(e => e.type === "dir"
        ? html`<div class="row"><span class="grow"><button class="linkbtn" data-act="dir" data-path="${e.path}">${T(e.name)}/</button></span><span class="meta">${WORK.files.has(e.path) ? "Removing…" : "folder"}</span>${WORK.files.has(e.path) ? "" : html`<span class="actions"><button class="btn small danger" data-act="del-file" data-path="${e.path}" data-name="${e.name}">Delete</button></span>`}</div>`
        : html`<div class="row"><span class="grow">${T(e.name)}<br><span class="meta">${e.type && e.type !== "file" ? e.type + " · " : ""}${fmtBytes(e.size)}${isZero(e.mtime) ? "" : " · " + fmtWhen(e.mtime)}</span></span>
            ${WORK.files.has(e.path) ? html`<span class="meta">Removing…</span>` : html`<span class="actions">${e.type === "file" ? html`<a class="btn small" href="${dlHref(host, snap.id, e.path)}" download="${e.name}">Download</a>` : ""}
            <button class="btn small danger" data-act="del-file" data-path="${e.path}" data-name="${e.name}">Delete</button></span>`}</div>`)}</div>
        ${F.entries.length > F.shown ? html`<div class="actions"><button class="btn small" data-act="more-files">Show ${Math.min(PAGE, F.entries.length - F.shown)} more</button><span class="hint">Showing ${fmtNum(F.shown)} of ${fmtNum(F.entries.length)} entries.</span></div>` : ""}`;
    }
    function paintFiles() { const el = $("#rFiles"); if (el && !v.closed) setHTML(el, filesHTML()); }
    async function showFiles(path) {
      const snap = cur();
      if (!snap) return;
      const tok = ++F.token;
      F.path = path; F.state = "loading"; F.shown = PAGE; F.entries = [];
      history.replaceState(null, "", withQuery(link("restore", host, snap.short_id), { path: norm(path) === "/" ? "" : path, compare: cmp() ? cmp().short_id : "" }));
      paintFiles();
      try {
        const list = await getJSON(qs("/api/ls", { id: snap.id, path, host }), SLOW);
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
      const top = html`<div class="card-head"><h2>What changed from ${whenOf(cmp())} to ${whenOf(cur())}</h2>
        <a href="${withQuery(link("restore", host, cur() ? cur().short_id : ""), { path: norm(F.path) === "/" ? "" : F.path })}">Hide</a></div>`;
      if (D.state === "loading") return html`${top}<p class="empty">Comparing the two backups…</p>`;
      if (D.state === "error") return html`${top}<p class="msg err">The two backups could not be compared: ${T(D.err)}</p><div class="actions"><button class="btn" data-act="retry-diff">Try again</button></div>`;
      const d = D.d, ch = (d.changes || []).slice(0, 200), total = (d.added || 0) + (d.removed || 0) + (d.changed || 0);
      return html`${top}<p><strong>+${fmtNum(d.added)} added · −${fmtNum(d.removed)} removed · ~${fmtNum(d.changed)} changed</strong></p>
        ${total > ch.length && ch.length ? html`<p class="hint">Showing the first ${fmtNum(ch.length)} of ${fmtNum(total)} changes.</p>` : ""}
        ${ch.length ? html`<div class="diff-list">${ch.map(c => html`<div class="mono">${T(c.modifier)} ${T(c.path)}</div>`)}</div>` : html`<p class="empty">Nothing changed between these two backups.</p>`}`;
    }
    function paintDiff() { const el = $("#rDiff"); if (el && !v.closed && cur()) setHTML(el, diffHTML()); }
    async function showDiff() {
      const a = cmp(), b = cur();
      if (!a || !b) return;
      D.state = "loading"; paintDiff();
      try { D.d = await getJSON(qs("/api/diff", { a: a.id, b: b.id, host }), SLOW); D.state = "ok"; } catch (e) { D.state = "error"; D.err = e.message; }
      paintDiff();
    }

    // ----- find -----
    function foundHTML() {
      if (FD.state === "loading") return html`<p class="empty">Searching every version (this can take minutes on a large backup)…</p>`;
      if (FD.state === "error") return html`<p class="msg err">The search failed: ${T(FD.err)}</p><div class="actions"><button class="btn" data-act="find">Try again</button></div>`;
      if (FD.state === "none") return html``;
      if (!FD.list.length) return html`<p class="empty">No file called ${T(FD.q)} in any backup of ${dHost}.</p>`;
      return html`<div class="rows">${FD.list.map((f, i) => html`<div class="row"><span class="grow"><span class="mono">${T(f.path)}</span><br>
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

    // ----- handlers: the backups -----
    v.act("reload-versions", async () => { V.state = "loading"; paintVersions(); await reloadVersions(false); });
    v.act("more-versions", () => { V.shown += VPAGE; paintVersions(); });
    v.act("release", async btn => {
      if (busy.has("op")) return;
      const s = V.list.find(x => x.id === btn.dataset.fid), row = btn.closest(".vrow");
      if (!s) { msg(changedText("released"), "err"); return; }
      const held = ["hold", "pin"].filter(t => (s.tags || []).includes(t)), note = noteOf(s);
      const op = Object.freeze({ kind: "release", host, id: s.id, key: lineage(s), short: s.short_id, when: fmtWhen(s.time), tags: Object.freeze(held), note, dNames: listWords(held.map(t => keptWords(t, note))) });
      if (!op.tags.length || !FULL.test(op.id)) { msg("This backup is not kept, or its id is incomplete. Nothing was released. Check the list and try again.", "err"); return; }
      busy.add("op");
      try {
        const both = op.tags.length > 1;
        const yes = await ask($(".vsub", row), { yes: both ? "Release both" : "Release", text: html`Backup ${op.short} of ${op.when} is ${op.dNames}: the clean-up that removes old backups skips it, even when the keep rules would remove it. If you release ${both ? "both" : "it"}, it becomes an ordinary backup again and the next clean-up may remove it. Nothing is deleted now. Releasing gives the backup a new id${both ? " each time; the two are released one after the other" : ""}.` });
        if (v.closed) return;
        paintVersions();
        if (yes === null) { msg(changedText("released"), "err"); return; }
        if (!yes) return;
        if (!stillThere(op)) { msg(changedText("released"), "err"); return; }
        msg("Releasing the backup…");
        const done = []; let id = op.id, text = "", kind = "ok";
        for (let i = 0; i < op.tags.length; i++) {
          const tag = op.tags[i];
          try { await postJSON("/api/untag", { host: op.host, id, tag }, SLOW); } catch (e) {
            text = (done.length ? "Released: " + done.join("; ") + ". " : "") + failText(e, "Could not release " + keptWords(tag, op.note), "Nothing else was released."); kind = "err"; break;
          }
          done.push(keptWords(tag, op.note));
          if (i + 1 < op.tags.length) { // the backup has a new id now: find it before releasing the next reason
            await reloadVersions(true);
            if (v.closed) return;
            const n = V.list.find(x => lineage(x) === op.key);
            if (!n) { text = "Released: " + done.join("; ") + ". The backup's new id could not be found, so the other reason was not released. Check the list."; kind = "err"; break; }
            id = n.id;
          }
        }
        if (!text) text = "Released: " + done.join("; ") + ". The next clean-up may remove this backup if the keep rules say so.";
        await reloadVersions(true);
        msg(text, kind);
      } finally { busy.delete("op"); }
    });
    v.act("restore-form", btn => {
      const row = btn.closest(".vrow"), fid = btn.dataset.fid, s = V.list.find(x => x.id === fid);
      if (!s) { msg(changedText("restored"), "err"); return; }
      setHTML($(".vsub", row), html`<div class="form"><label class="field">Folder on this server<input class="rTarget" data-enter="restore-go" data-fid="${fid}" autocomplete="off" spellcheck="false" placeholder="/data/restore/my-restore"></label>
        <p class="hint">The files of the backup of ${fmtWhen(s.time)} are written on the SERVER, into that folder, not on the machine. The server checks the folder only when the restore starts, so a folder it cannot use shows up as a failed restore under Activity. Files with the same name in it are replaced.</p>
        <div class="actions"><button class="btn pri small" data-act="restore-go" data-fid="${fid}">Start restore</button><button class="btn small" data-act="restore-cancel">Cancel</button></div><p class="msg" data-rmsg></p></div>`);
      $(".rTarget", row).focus();
    });
    v.act("restore-cancel", btn => setHTML($(".vsub", btn.closest(".vrow")), html``));
    const restoreGo = async el => {
      const row = el.closest(".vrow"), m = $("[data-rmsg]", row), fid = el.dataset.fid;
      if (busy.has("restore")) return;
      const target = $(".rTarget", row).value.trim(), s = V.list.find(x => x.id === fid);
      const op = Object.freeze({ host, id: fid, target });
      const bad = targetProblem(op.target);
      if (bad) { say(m, bad, "err"); return; }
      if (!s || !FULL.test(op.id) || !stillThere({ kind: "version", host: op.host, id: op.id })) { say(m, changedText("restored"), "err"); return; }
      busy.add("restore");
      say(m, "Starting the restore…");
      try {
        await postJSON("/api/restore", { id: op.id, host: op.host, target: op.target, overwrite: "always" });
        if (v.closed) return;
        setHTML(m, html`Restore started. Its result appears under <a href="#/activity">Activity</a>.`);
        m.className = "msg ok";
      } catch (e) { if (!v.closed) say(m, failText(e, "Could not start the restore"), "err"); } finally { busy.delete("restore"); }
    };
    v.act("restore-go", restoreGo);
    v.enter("restore-go", restoreGo);
    v.act("del-version", async btn => {
      if (busy.has("op")) return;
      const s = V.list.find(x => x.id === btn.dataset.fid), row = btn.closest(".vrow");
      if (!s) { msg(changedText("deleted"), "err"); return; }
      const op = Object.freeze({ kind: "version", job: "delete-version", url: "/api/delete-version", host, isSet, dHost, id: s.id, short: s.short_id, when: fmtWhen(s.time) });
      busy.add("op");
      try {
        const text = isSet
          ? html`Delete the whole backup of ${op.when} (${op.short}) of this folder set from ${stor()}, where it is shown from? Its backups on other storages are not affected. This cannot be undone.`
          : html`Delete the whole backup of ${op.when} (${op.short}) of ${op.dHost} from this server and every offsite storage? Other backups are not affected. This cannot be undone.`;
        const yes = await ask($(".vsub", row), { text, yes: "Delete this backup", danger: true });
        if (v.closed) return;
        paintVersions();
        if (yes === null) { msg(changedText("deleted"), "err"); return; }
        if (!yes) return;
        const r = await startJob(op, t => msg(t, "err"));
        if (r && !v.closed) await follow(op, r.before);
      } finally { busy.delete("op"); }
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
    const lockForm = on => $$("input", dlg()).forEach(i => { i.disabled = on; });
    const scopeText = (base, all) => all
      ? html`From ALL backups of ${base.dHost}. It is removed everywhere (${isSet ? "every offsite storage; this folder set has no copy on this server" : "this server and every offsite storage"}) and the space is freed. This cannot be undone.`
      : html`From this backup only (${base.when}). The file stays in the other backups. ${isSet ? html`It is removed from the copy of this backup on ${stor()}, where it is shown from; other storages are not touched.` : "It is removed from this server's copy of this backup and from its copy on every offsite storage."}`;
    const fileText = op => op.all
      ? html`Delete ${op.dPath} from ALL backups of ${op.dHost}? It is removed from every backup of ${isSet ? "this folder set on every offsite storage (it has no copy on this server)" : "this machine on this server and on every offsite storage"} and the space is freed. This cannot be undone.`
      : html`Delete ${op.dPath} from the backup of ${op.when} (${op.short})? It is removed from ${isSet ? "that backup on " + stor() + ", where it is shown from; other storages are not touched" : "this server's copy of that backup and from its copy on every offsite storage"}. The file stays in the other backups. This cannot be undone.`;
    v.act("del-file", btn => {
      if (busy.has("op")) return;
      const snap = cur();
      if (!snap || F.state !== "ok") { msg(changedText("deleted"), "err"); return; }
      const path = btn.dataset.path, name = btn.dataset.name;
      delBase = Object.freeze({ host, isSet, dHost, id: snap.id, short: snap.short_id, when: fmtWhen(snap.time), path, name, dPath: T(path), dName: T(name), marked: T(path) !== path || T(name) !== name });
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
      const op = Object.freeze({ ...delBase, kind: "file", job: "purge", url: "/api/purge", all: scope() === "all" });
      if (op.marked) { if (!$("#rDelCheck").checked) { say(m, "Tick the box first: it says you have read the name above.", "err"); return; } }
      else if (op.all && $("#rDelConfirm").value !== op.name) { say(m, "Type the file name first.", "err"); return; }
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
        await follow(op, started.before);
      } finally { if (!v.closed) lockForm(false); busy.delete("op"); }
    });
    $("#rDelConfirm").addEventListener("input", () => say($("#rDelMsg"), ""));
    dlg().addEventListener("cancel", e => { if (busy.has("op")) e.preventDefault(); }); // not while the question is open
    v.on("visible", () => reloadVersions(false));

    // ----- start -----
    paintHead();
    v.on("status", paintHead);
    paintVersions();
    paintFiles();
    paintDiff();
    paintFound();
    reloadVersions(false);
  }
})();
