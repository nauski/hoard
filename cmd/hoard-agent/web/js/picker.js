"use strict";
// picker.js: the folder picker, a dialog that lists the folders of this machine.
// pickFolder({ title, choose, have, onPick }) -> Promise<string|null>
//  - without onPick it resolves with the one folder the person chooses, or null on Close;
//  - with onPick the dialog stays open and calls onPick(path) for every folder added
//    (`have` is the set of folders already added, shown as "added"); it resolves null on Close.
// Folder names come from the filesystem: they are shown through showText and html``.
(function () {
  const P = { cur: "", parent: "", home: "", entries: [], err: "", loading: false, making: false, msg: "", opts: {}, resolve: null, seq: 0 };
  const dlg = () => $("#picker");

  function paint() {
    const o = P.opts, many = typeof o.onPick === "function";
    const added = p => many && o.have && o.have.has(p);
    const list = P.err ? html`<p class="msg err">${P.err}</p>`
      : P.loading ? html`<p class="empty">Loading…</p>`
      : P.entries.length ? html`<div class="rows">${P.entries.map(e => html`<div class="row"><span class="grow"><button type="button" class="linkbtn" data-pk="open" data-path="${e.path}">${showText(e.name)}/</button></span>
          ${added(e.path) ? html`<span class="meta">added</span>` : html`<button type="button" class="btn small" data-pk="choose" data-path="${e.path}">${many ? "Add" : "Choose"}</button>`}</div>`)}</div>`
      : html`<p class="empty">There are no folders inside this one.</p>`;
    setHTML(dlg(), html`<div class="form"><h2 id="pkTitle">${o.title || "Pick a folder"}</h2>
      <div class="actions">${P.parent ? html`<button type="button" class="btn small" data-pk="up">Up</button>` : ""}
        ${P.home ? html`<button type="button" class="btn small" data-pk="home">Home folder</button>` : ""}</div>
      <label class="field">Folder (type or paste a path, then press Enter)<input id="pkPath" value="${P.cur}" autocomplete="off" spellcheck="false"></label>
      <div class="pick-list">${list}</div>
      ${P.making ? html`<div class="edit-row"><input id="pkName" placeholder="Name of the new folder" autocomplete="off" spellcheck="false"><button type="button" class="btn small pri" data-pk="mk-go">Create</button><button type="button" class="btn small" data-pk="mk-no">Cancel</button></div>` : ""}
      <p class="msg ${P.msg ? "err" : ""}" role="status">${P.msg}</p>
      <div class="actions">${P.cur && !added(P.cur) ? html`<button type="button" class="btn pri" data-pk="here">${many ? "Add this folder" : "Choose this folder"}</button>` : ""}
        <button type="button" class="btn" data-pk="mk">New folder here</button><button type="button" class="btn" data-pk="close">Close</button></div>
      ${P.cur && added(P.cur) ? html`<p class="hint">This folder is already in the list.</p>` : ""}</div>`);
  }
  async function goTo(path) {
    const mine = ++P.seq;
    P.loading = true; P.err = ""; P.msg = ""; paint();
    try {
      const d = await getJSON(qs("/api/browse", { path }));
      if (mine !== P.seq) return;
      P.cur = d.path; P.parent = d.parent || ""; P.home = d.home || ""; P.entries = d.entries || [];
    } catch (e) {
      if (mine !== P.seq) return;
      P.err = "That folder could not be read: " + showText(e.message) + ". Check the path, or go Up and pick another folder.";
    }
    P.loading = false; paint();
  }
  function finish(r) {
    const f = P.resolve; P.resolve = null;
    if (dlg().open) dlg().close();
    if (f) f(r);
  }
  async function make() {
    const name = ($("#pkName") || {}).value;
    if (!name || !name.trim()) { P.msg = "Type a name for the new folder first."; paint(); return; }
    try {
      const d = await postJSON("/api/mkdir", { path: P.cur, name: name.trim() });
      P.making = false;
      await goTo(d.path);
    } catch (e) { P.msg = "The folder was not created: " + showText(e.message) + "."; paint(); }
  }
  function pickFolder(o) {
    if (P.resolve) finish(null);
    P.opts = o || {}; P.making = false; P.entries = []; P.cur = "";
    return new Promise(resolve => {
      P.resolve = resolve;
      dlg().showModal();
      goTo("");
    });
  }
  window.pickFolder = pickFolder;

  document.addEventListener("DOMContentLoaded", () => {
    const d = dlg();
    d.addEventListener("click", e => {
      const b = e.target.closest("[data-pk]");
      if (!b || !d.contains(b)) return;
      const k = b.dataset.pk, many = typeof P.opts.onPick === "function";
      if (k === "open") goTo(b.dataset.path);
      else if (k === "up") goTo(P.parent);
      else if (k === "home") goTo(P.home);
      else if (k === "close") finish(null);
      else if (k === "mk") { P.making = true; P.msg = ""; paint(); const n = $("#pkName"); if (n) n.focus(); }
      else if (k === "mk-no") { P.making = false; P.msg = ""; paint(); }
      else if (k === "mk-go") make();
      else if (k === "choose" || k === "here") {
        const p = k === "here" ? P.cur : b.dataset.path;
        if (many) { P.opts.onPick(p); P.opts.have.add(p); paint(); } else finish(p);
      }
    });
    d.addEventListener("keydown", e => {
      if (e.key !== "Enter") return;
      if (e.target.id === "pkPath") { e.preventDefault(); goTo(e.target.value.trim()); }
      else if (e.target.id === "pkName") { e.preventDefault(); make(); }
    });
    d.addEventListener("close", () => { if (P.resolve) finish(null); });
  });
})();
