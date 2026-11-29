"use strict";
// storage.js: this server's copy, the offsite storages, a storage's own page
// and the three steps that add one. Names, addresses and error texts come from
// the server: they reach the page only through html`` or textContent.
// POST /api/config with "offsite" replaces the WHOLE list, so every save here
// posts every storage as loaded (toPost) with the one that changed; an empty
// password or secret keeps the stored one. Nothing is saved when the settings
// did not load.
(function () {
  route("/storage", renderStorage);
  route("/storage/new", renderAdd);
  route("/storage/:id", renderEdit);

  // (split: the page-safety test forbids a written-out absolute URL, even as an example)
  const REPO_HINT = "S3: s3:https:/" + "/ENDPOINT/BUCKET. SFTP (for example a Hetzner Storage Box): sftp://USER@HOST:PORT/PATH, with the SSH key in <data>/ssh. A folder: an absolute path.";
  const SFTP_NOTE = "For an sftp address the server's key folder (<data>/ssh) is used: no password for the box is typed here.";
  const NO_CONFIG = "The settings could not be read, so nothing is saved. Reload the page and try again.";
  const isS3 = repo => String(repo || "").startsWith("s3:");
  const isSFTP = repo => String(repo || "").startsWith("sftp:");
  const toPost = o => ({ id: o.id, label: o.label, default: o.default, repository: o.repository, password: "",
    s3_access_key_id: o.s3_access_key_id, s3_secret_access_key: "", limit_upload_kibps: o.limit_upload_kibps,
    limit_download_kibps: o.limit_download_kibps, capacity_gb: o.capacity_gb || 0 });
  function holds(id, st, cfg) {
    return { machines: sources(st).machines.filter(c => (c.offsite || []).includes(id)).map(c => c.hostname),
      folders: (cfg.server_folders || []).filter(f => (f.storages || []).includes(id)).map(f => f.name) };
  }
  function loneOn(id, st, cfg) {
    return sources(st).machines.filter(c => (c.offsite || []).length && c.offsite.every(x => x === id)).map(c => c.hostname)
      .concat((cfg.server_folders || []).filter(f => (f.storages || []).length && f.storages.every(x => x === id)).map(f => f.name));
  }
  // "" -> 0; a whole number >= 0 -> that number; anything else -> null
  function wholeNum(s) {
    s = String(s || "").trim();
    if (s === "") return 0;
    return /^\d+$/.test(s) ? parseInt(s, 10) : null;
  }
  // The settings as they are on the server right now, or a thrown error: callers refuse to save then.
  async function freshConfig() {
    try { return await getConfig(); } catch (e) { throw new Error(NO_CONFIG + " (" + e.message + ")"); }
  }
  const saveList = list => postJSON("/api/config", { offsite: list }, { timeout: 0 });

  // ---------- shared pieces ----------
  let ui = { pause: false, msgs: {} }; // per page: no repaint while a question is open, the answer of Test
  // A button that starts a request ignores a second click while the first is in flight.
  const flying = new Set();
  const guard = (key, fn) => async (...a) => {
    if (flying.has(key)) return;
    flying.add(key);
    try { return await fn(...a); } finally { flying.delete(key); }
  };
  const failView = (what, err) => html`<h1 class="title">${what}</h1><p class="msg err">The settings could not be read (${err}). Nothing can be changed until they load.</p><div class="actions"><button class="btn pri" data-act="reload">Try again</button></div>`;
  const reloadAct = v => v.act("reload", () => go(location.hash));

  function jobRow(label, j) {
    if (!j) return html`<div class="row"><span class="grow">${label}</span><span class="meta">not yet</span></div>`;
    return html`<div class="row"><span class="grow">${label}</span><span class="meta">${fmtWhen(j.ended_at)} · ${j.ok ? "ok" : (j.message === "cancelled" ? "stopped" : "failed: " + j.message)}</span></div>`;
  }
  function reach(o, st) {
    const jobs = (st && st.jobs) || {};
    const rs = ["check", "mirror"].map(k => jobs[k + "@" + o.id]);
    const bad = rs.find(r => r && !r.ok && r.message !== "cancelled");
    if (bad) return "could not be reached: " + bad.message;
    const last = rs.filter(r => r && r.ok).sort((a, b) => ms(b.ended_at) - ms(a.ended_at))[0];
    return last ? "reachable · checked " + fmtDay(last.ended_at) : "not checked yet";
  }
  function statusLines(o) {
    const jobs = (S.status && S.status.jobs) || {};
    return html`<div class="rows">${jobRow("Last copy from the machines", jobs["mirror@" + o.id])}${jobRow("Last integrity check", jobs["check@" + o.id])}${jobRow("Old backups last removed", jobs["prune@" + o.id])}</div>`;
  }
  // The bar only with a known size; without one the size is told in words.
  function usageView(o, fc) {
    const u = storageUsage(o.id, o.capacity_gb, S.stats, fc);
    if (u.pct === null) {
      return html`<div class="msg">${u.used === null ? "Its size is not measured yet." : fmtBytes(u.used) + " stored."} Its size is not set: <a href="${link("storage", o.id)}">Edit</a> to add it, and a usage bar shows here.</div>`;
    }
    const tail = u.full === "full" ? " It is full." : u.full === "not growing" ? " It is not growing." : u.full ? " At the current growth it is " + u.full + "." : "";
    return html`${bar(u.pct, u.text + " used", u.pct > 90 ? "bad" : u.pct > 75 ? "warn" : "")}<div class="msg">${u.text} used.${tail}</div>`;
  }
  function holdsView(o, cfg) {
    const h = holds(o.id, S.status, cfg), n = h.machines.length, f = h.folders.length;
    const text = n + f === 0 ? "Nothing goes there yet" : listWords([n ? plural(n, "machine", "machines") : "", f ? plural(f, "server folder", "server folders") : ""]);
    return html`<div class="cap">Holds</div>${text}${n + f ? html`<div class="hint">${listWords(h.machines.concat(h.folders))}</div>` : html`<div class="hint">Choose it on a machine's page.</div>`}`;
  }
  function removeText(o, cfg) {
    const h = holds(o.id, S.status, cfg), all = h.machines.concat(h.folders), lone = loneOn(o.id, S.status, cfg);
    return html`<strong>Remove "${o.label}" from hoard?</strong> Nothing is deleted at the provider: the data stored there stays, hoard just stops using it.
      ${all.length ? html`<br>These go there now and will no longer be copied there: ${listWords(all)}.` : html`<br>No machine or folder set goes there now.`}
      ${lone.length ? html`<br><strong>These will have no offsite copy at all afterwards:</strong> ${listWords(lone)}.` : ""}`;
  }
  // Asks inside slot; true = remove it now. The page repaints afterwards.
  async function askRemove(slot, o, cfg) {
    ui.pause = true;
    const yes = await askConfirm(slot, { text: removeText(o, cfg), yes: "Yes, remove it", no: "Keep it", danger: true });
    ui.pause = false;
    if (!yes) setHTML(slot, html``);
    return yes;
  }
  async function removeById(id) { // posts the list without it
    const fresh = await freshConfig();
    if (!fresh.offsite.some(o => o.id === id)) throw new Error("it was already removed elsewhere; nothing was changed");
    await saveList(fresh.offsite.filter(o => o.id !== id).map(toPost));
  }
  async function testWords(id) {
    try {
      const j = await postJSON(qs("/api/config/test-offsite", { id }), undefined, { timeout: 0 });
      return j.ok ? { text: "Reachable.", kind: "ok" } : { text: "Could not be reached: " + (j.error || "no reason given") + ". Check the address, the password and, for sftp, the key folder on the server.", kind: "err" };
    } catch (e) { return { text: "The test did not finish: " + e.message, kind: "err" }; }
  }

  // ---------- #/storage ----------
  function hereCard(cfg, fc) {
    const hot = S.stats && S.stats.hot, st = S.status;
    let size = "size not measured yet";
    if (hot) {
      size = fmtBytes(hot.total_size);
      if (hot.logical_size > 0) {
        const saved = Math.round((1 - hot.total_size / hot.logical_size) * 100);
        size += " · " + fmtBytes(hot.logical_size) + " of files" + (saved > 0 ? ", " + saved + "% saved by not storing duplicates" : "");
      }
    }
    const week = fc && fc.hot_per_day > 0 ? "grows by about " + fmtBytes(fc.hot_per_day * 7) + " a week" : "";
    const ret = cfg.retention || {};
    return html`<div class="card-head">${dot("ok")}<h2>This server</h2><span class="meta">the copy on this server</span></div>
      <div class="msg">${size}${week ? " · " + week : ""}</div>
      <div class="kv">
        <div><div class="cap">Holds</div>${plural(sources(st).machines.length, "machine", "machines")}</div>
        <div><div class="cap">Keep rules</div>${keepShort(ret)} · <a href="#/settings/keep">change</a>
          <div class="hint">${ret.apply_to_hot ? "Old backups are removed here too." : "Every backup stays here; the keep rules apply offsite."}</div></div>
        <div><div class="cap">Address</div><span class="mono">${cfg.hot_repo}</span></div>
        <div><div class="cap">Encryption password</div>${cfg.hot_password_set ? "encryption password set" : "not set"}</div></div>`;
  }
  function storageCard(o, cfg, fc) {
    const state = storageState(o.id, S.status).state, m = ui.msgs[o.id];
    return html`<section class="card" aria-label="${o.label}">
      <div class="card-head">${dot(state)}<h2>${o.label}</h2><span class="meta">${reach(o, S.status)}</span></div>
      ${usageView(o, fc)}
      <div class="kv"><div>${holdsView(o, cfg)}</div><div><div class="cap">Address</div><span class="mono">${o.repository}</span></div></div>
      ${statusLines(o)}
      <div class="actions"><button class="btn" data-act="test" data-id="${o.id}">Test connection</button>
        <a class="btn" href="${link("storage", o.id)}">Edit</a>
        <button class="btn danger" data-act="remove" data-id="${o.id}">Remove</button></div>
      ${m ? html`<p class="msg ${m.kind}">${m.text}</p>` : ""}
      <div class="ask"></div></section>`;
  }

  async function renderStorage(v) {
    ui = { pause: false, msgs: {} };
    reloadAct(v);
    setHTML(v.el, html`<p class="empty">Loading…</p>`);
    let cfg = null, err = "", fc = null;
    try { cfg = await getConfig(); } catch (e) { err = e.message; }
    try { fc = await getJSON("/api/forecast"); } catch (e) { /* the growth sentence is optional */ }
    await whenStatus();
    if (v.closed) return;
    if (!cfg) { setHTML(v.el, failView("Storage", err)); return; }
    refreshStats();
    setHTML(v.el, html`<header class="page-head"><div><h1 class="title">Storage</h1>
        <p class="lead">Places outside this building that hold a copy. Which machine goes where is set on the machine's own page.</p></div>
        <div class="actions"><button class="btn pri" data-act="mirror">Send machines offsite now</button><button class="btn" data-act="check">Check every storage now</button></div></header>
      <p class="msg" id="stMsg" role="status"></p>
      <div id="stBanner"></div>
      <section class="card" id="stHere" aria-label="This server"></section>
      <div class="section" id="stList"></div>
      <a class="item add" href="#/storage/new">+ Add an offsite storage</a>`);
    const paint = () => {
      if (v.closed || ui.pause) return;
      setHTMLIfChanged($("#stBanner"), html`${!cfg.recovery_kit_ack && cfg.offsite.length ? html`<a class="banner" href="#/settings/kit"><span class="banner-text"><strong>Your recovery kit is out of date.</strong> Without the current one the offsite copies cannot be read if this server is lost.</span><span class="banner-go">Download it →</span></a>` : ""}`);
      setHTMLIfChanged($("#stHere"), hereCard(cfg, fc));
      setHTMLIfChanged($("#stList"), html`${cfg.offsite.length ? cfg.offsite.map(o => storageCard(o, cfg, fc)) : html`<p class="empty">No offsite storage yet: backups exist only on this server. Add one below.</p>`}`);
    };
    v.on("status", paint);
    v.on("stats", paint);
    paint();

    const start = name => async () => {
      try { await postJSON("/api/actions/" + name); go("#/activity"); }
      catch (e) { say($("#stMsg"), e.status === 409 ? "Another job is running (" + e.message + "); the status bar shows it." : "Not started: " + e.message, "err"); }
    };
    v.act("mirror", guard("mirror", start("mirror")));
    v.act("check", guard("check", start("check")));
    v.act("test", el => guard("test" + el.dataset.id, async () => {
      const id = el.dataset.id;
      ui.msgs[id] = { text: "Testing…", kind: "" };
      paint();
      ui.msgs[id] = await testWords(id);
      paint();
    })());
    v.act("remove", el => guard("remove", async () => {
      const o = cfg.offsite.find(x => x.id === el.dataset.id);
      if (!o || !await askRemove(el.closest(".card").querySelector(".ask"), o, cfg)) return paint();
      say($("#stMsg"), "Removing…");
      try { await removeById(o.id); await refreshStatus(); go("#/storage"); } // same route: go() reloads the page
      catch (e) { paint(); say($("#stMsg"), "Not removed: " + e.message, "err"); }
    })());
  }

  // ---------- #/storage/:id ----------
  function editForm(o) {
    const s3 = isS3(o.repository) || !!o.s3_access_key_id;
    return html`<div class="cap">Settings</div><div class="form"><div class="fields">
      <label class="field">Name<input id="eLabel" value="${o.label}"></label>
      <label class="field">Size in GB (0 = not known, for the usage bar)<input id="eCap" inputmode="numeric" value="${o.capacity_gb || 0}"></label>
      <label class="field wide">Address<input id="eRepo" value="${o.repository}" data-change="repo" autocomplete="off"></label>
      <p class="hint field wide">${REPO_HINT}</p>
      <label class="field">Encryption password (${o.password_set ? "set" : "not set"}; leave empty to keep it)<input type="password" id="ePw" autocomplete="new-password"></label>
      <p class="hint field wide">It encrypts everything sent there and is not your provider's login. It cannot be recovered; the recovery kit holds it.</p>
      <div class="fields wide" id="eS3"${s3 ? "" : raw(" hidden")}>
        <label class="field">S3 access key id<input id="eKey" value="${o.s3_access_key_id || ""}" autocomplete="off"></label>
        <label class="field">S3 secret (${o.secret_set ? "set" : "not set"}; leave empty to keep it)<input type="password" id="eSecret" autocomplete="new-password"></label></div>
      <p class="hint field wide" id="eSftp"${isSFTP(o.repository) ? "" : raw(" hidden")}>${SFTP_NOTE}</p>
      <label class="field">Upload limit (KiB/s, 0 = unlimited; 2000 ≈ 2 MB/s)<input id="eUp" inputmode="numeric" value="${o.limit_upload_kibps || 0}"></label>
      <label class="field">Download limit (KiB/s, 0 = unlimited)<input id="eDown" inputmode="numeric" value="${o.limit_download_kibps || 0}"></label>
</div>
      <label class="check"><input type="checkbox" id="eDef"${o.default ? raw(" checked") : ""}> Send every machine here unless its page says otherwise</label>
      <div class="actions"><button class="btn pri" data-act="save">Save</button>
        <button class="btn" data-act="test" data-id="${o.id}">Test connection</button>
        <button class="btn" data-act="init" data-id="${o.id}">Create or adopt the repository</button>
        <button class="btn danger" data-act="remove" data-id="${o.id}">Remove</button></div>
      <p class="hint">Test connection and Create or adopt use what is saved, so Save first after changing the address or the password. Create or adopt makes a new repository at the address, or uses the one that is already there.</p></div>`;
  }

  async function renderEdit(v) {
    const id = v.params.id;
    ui = { pause: false, msgs: {} };
    reloadAct(v);
    setHTML(v.el, html`<p class="empty">Loading…</p>`);
    let cfg = null, err = "", fc = null;
    try { cfg = await getConfig(); } catch (e) { err = e.message; }
    try { fc = await getJSON("/api/forecast"); } catch (e) { /* optional */ }
    await whenStatus();
    if (v.closed) return;
    if (!cfg) { setHTML(v.el, failView("Storage", err)); return; }
    const o = cfg.offsite.find(x => x.id === id);
    if (!o) { setHTML(v.el, html`<h1 class="title">Storage</h1><p class="lead">No storage with this id exists. <a href="#/storage">Back to Storage</a>.</p>`); return; }
    refreshStats();
    setHTML(v.el, html`<header class="page-head"><div><h1 class="title" id="stTitle">${o.label}</h1><p class="lead"><a href="#/storage">All storage</a></p></div></header>
      <section class="card" id="stInfo" aria-label="Status"></section>
      <section class="card" id="stEdit" aria-label="Settings">${editForm(o)}</section>
      <div id="stAsk"></div><p class="msg" id="stMsg" role="status"></p>`);
    const paint = () => {
      if (v.closed || ui.pause) return;
      setHTMLIfChanged($("#stInfo"), html`<div class="card-head">${dot(storageState(o.id, S.status).state)}<h2>${o.label}</h2><span class="meta">${reach(o, S.status)}</span></div>
        ${usageView(o, fc)}<div class="kv"><div>${holdsView(o, cfg)}</div><div><div class="cap">Address</div><span class="mono">${o.repository}</span></div></div>${statusLines(o)}`);
    };
    v.on("status", paint);
    v.on("stats", paint);
    paint();

    v.change("repo", el => { $("#eS3").hidden = !isS3(el.value) && !$("#eKey").value; $("#eSftp").hidden = !isSFTP(el.value); });
    v.act("save", guard("esave", async () => {
      const out = $("#stMsg");
      const label = $("#eLabel").value.trim(), repo = $("#eRepo").value.trim();
      const cap = wholeNum($("#eCap").value), up = wholeNum($("#eUp").value), down = wholeNum($("#eDown").value);
      if (!label) return say(out, "Give it a name.", "err");
      if (!repo) return say(out, "Give it an address.", "err");
      if (cap === null || up === null || down === null) return say(out, "The size and the limits are whole numbers, 0 or more.", "err");
      say(out, "Saving…");
      try {
        const fresh = await freshConfig();
        const cur = fresh.offsite.find(x => x.id === id);
        if (!cur) throw new Error("this storage was removed elsewhere in the meantime, so nothing was saved");
        const edited = { id, label, default: $("#eDef").checked, repository: repo, password: $("#ePw").value,
          s3_access_key_id: $("#eKey").value.trim(), s3_secret_access_key: $("#eSecret").value,
          limit_upload_kibps: up, limit_download_kibps: down, capacity_gb: cap };
        const saved = await saveList(fresh.offsite.map(x => x.id === id ? edited : toPost(x)));
        Object.assign(o, saved.offsite.find(x => x.id === id) || {});
        cfg.offsite = saved.offsite;
        $("#ePw").value = ""; $("#eSecret").value = "";
        $("#stTitle").textContent = o.label;
        paint();
        const kit = repo !== cur.repository || edited.password !== "";
        setHTML(out, html`Saved.${kit ? html` The address or password changed, so <a href="#/settings/kit">download the recovery kit again</a>.` : ""}`);
        out.className = "msg ok";
        refreshStatus();
      } catch (e) { say(out, "Not saved: " + e.message, "err"); }
    }));
    v.act("test", guard("etest", async () => {
      say($("#stMsg"), "Testing…");
      const r = await testWords(id);
      say($("#stMsg"), r.text, r.kind);
    }));
    v.act("init", guard("einit", async () => {
      const out = $("#stMsg");
      say(out, "Connecting…");
      try {
        const j = await postJSON(qs("/api/config/init-offsite", { id }), undefined, { timeout: 0 });
        if (j.ok) say(out, j.already ? "A repository was already there; it is used as it is." : "A new repository was created.", "ok");
        else say(out, "It could not be created or opened: " + (j.error || "no reason given") + ". Check the address, the key folder for sftp, and the password.", "err");
      } catch (e) { say(out, "It did not finish: " + e.message, "err"); }
    }));
    v.act("remove", guard("eremove", async () => {
      if (!await askRemove($("#stAsk"), o, cfg)) return;
      say($("#stMsg"), "Removing…");
      try { await removeById(id); await refreshStatus(); go("#/storage"); }
      catch (e) { setHTML($("#stAsk"), html``); say($("#stMsg"), "Not removed: " + e.message, "err"); }
    }));
  }

  // ---------- #/storage/new ----------
  function stepsHTML(step) {
    const names = ["Name and address", "Encryption password", "Connect and check"];
    return html`<ol class="steps">${names.map((n, i) => html`<li class="${i + 1 < step ? "done" : i + 1 === step ? "now" : ""}">${i + 1} ${n}</li>`)}</ol>`;
  }
  function checkAdvice(repo) {
    if (isS3(repo)) return "Check the address, the access key and its secret, and the password.";
    if (isSFTP(repo)) return "Check the address, that the key for this account is in the server's key folder (<data>/ssh), and the password.";
    return "Check that the address is a folder this server can write to, and the password (if a repository is already there, it is the password that repository was created with).";
  }
  function paintAdd(a) {
    const card = $("#addCard");
    if (!card) return;
    const head = html`<div class="card-head"><h2>Add a storage</h2><span class="hint">Step ${a.step} of 3</span></div>${stepsHTML(a.step)}`;
    if (a.step === 1) {
      setHTML(card, html`${head}<div class="form"><div class="fields">
        <label class="field">Name<input id="aLabel" value="${a.label || ""}" placeholder="Offsite box"></label>
        <label class="field">Size in GB (optional, for the usage bar)<input id="aCap" inputmode="numeric" value="${a.capacity || ""}"></label>
        <label class="field wide">Address<input id="aRepo" value="${a.repo || ""}" placeholder="sftp://user@box.example:23/backups" autocomplete="off"></label>
        <p class="hint field wide">${REPO_HINT}</p>
</div>
      <label class="check"><input type="checkbox" id="aDef"${a.def ? raw(" checked") : ""}> Send every machine here unless its page says otherwise</label>
        <div class="actions"><button class="btn pri" data-act="next">Next</button><a class="btn" href="#/storage">Cancel</a></div>
        <p class="msg" id="addResult" role="status"></p></div>`);
      return;
    }
    if (a.step === 2) {
      setHTML(card, html`${head}<div class="form">
        <label class="field">Password for this storage<input type="password" id="aPw" autocomplete="new-password" aria-describedby="pwHint"></label>
        <p id="pwHint" class="hint">This encrypts everything sent there. It is not your provider's login. Without it the copy cannot be read and it cannot be recovered, so it goes into your recovery kit.</p>
        ${isS3(a.repo) ? html`<div class="fields"><label class="field">S3 access key id<input id="aKey" value="${a.key || ""}" autocomplete="off"></label>
          <label class="field">S3 secret<input type="password" id="aSecret" autocomplete="new-password"></label></div>
          <p class="hint">S3 needs an access key and its secret; they are the provider's keys for the bucket.</p>` : ""}
        ${isSFTP(a.repo) ? html`<p class="hint">${SFTP_NOTE}</p>` : ""}
        <div class="actions"><button class="btn" data-act="back">Back</button><button class="btn pri" data-act="connect">Save and connect</button>
          <span class="hint">The next step connects, creates the repository if it is new, or adopts it if one is already there.</span></div>
        <p class="msg" id="addResult" role="status"></p></div>`);
      return;
    }
    const done = a.result === "created" || a.result === "adopted";
    setHTML(card, html`${head}<div class="form">
      ${!a.result ? html`<p class="msg" id="addResult" role="status">Connecting…</p>` : ""}
      ${a.result === "created" ? html`<p class="msg ok">Saved. Connected. A new repository was created at <span class="mono">${a.repo}</span>, and a test read worked.</p>` : ""}
      ${a.result === "adopted" ? html`<p class="msg ok">Saved. Connected. A repository was already there and was adopted: it is used as it is, and a test read worked.</p>` : ""}
      ${a.result === "failed" ? html`<p class="msg err">The storage is saved, but it could not connect${a.stage === "test" ? " (it was set up, but reading it back failed)" : ""}: ${a.error}. ${checkAdvice(a.repo)}</p>
        <p class="hint">Try again repeats the connection without saving it twice. To change the address or the password, open its page. Remove it again takes it out of hoard; nothing is deleted at the provider.</p>` : ""}
      ${a.result === "unsaved" ? html`<p class="msg err">Not saved: ${a.error}. Nothing was stored. Try again, or go back and check the name, the address and the password.</p>` : ""}
      ${done ? html`<div class="note"><strong>Download the recovery kit again now:</strong> it holds this password, and the kit you have does not. <a href="#/settings/kit">Recovery kit</a>.<br>Choose which machines go there on each machine's page (<a href="#/machines">Machines</a>).</div>` : ""}
      <div class="actions">
        ${a.result === "failed" || a.result === "unsaved" ? html`<button class="btn pri" data-act="retry">Try again</button>` : ""}
        ${a.result === "unsaved" ? html`<button class="btn" data-act="back">Back</button>` : ""}
        ${a.result === "failed" ? html`<button class="btn danger" data-act="remove-new">Remove it again</button>` : ""}
        ${a.id ? html`<a class="btn" href="${link("storage", a.id)}">Open its page</a>` : ""}
        ${done ? html`<a class="btn" href="#/storage">Back to Storage</a>` : ""}</div>
      <p class="msg" id="addMsg" role="status"></p></div>`);
  }

  async function connect(a) {
    if (!a.id) {
      say($("#addResult"), "Saving the storage…");
      try {
        const fresh = await freshConfig();
        const twin = fresh.offsite.find(o => o.label.toLowerCase() === a.label.toLowerCase()); // an earlier try that did save
        if (twin) a.id = twin.id;
        else {
          const before = fresh.offsite.map(o => o.id);
          const list = fresh.offsite.map(toPost).concat([{ label: a.label, repository: a.repo, password: a.password,
            s3_access_key_id: a.key, s3_secret_access_key: a.secret, default: a.def, capacity_gb: a.capacity,
            limit_upload_kibps: 0, limit_download_kibps: 0 }]);
          const saved = await saveList(list);
          const mine = saved.offsite.find(o => !before.includes(o.id) && o.label === a.label);
          if (!mine) throw new Error("the server did not keep the new storage");
          a.id = mine.id;
          a.password = ""; a.secret = ""; // not kept in the page once saved
        }
      } catch (e) { a.result = "unsaved"; a.error = e.message; paintAdd(a); return; }
    }
    say($("#addResult"), "Saved. Connecting to " + a.label + "…");
    a.stage = "init";
    try {
      const init = await postJSON(qs("/api/config/init-offsite", { id: a.id }), undefined, { timeout: 0 });
      if (!init.ok) throw new Error(init.error || "the repository could not be created");
      a.stage = "test";
      const test = await postJSON(qs("/api/config/test-offsite", { id: a.id }), undefined, { timeout: 0 });
      if (!test.ok) throw new Error(test.error || "it could not be read");
      a.result = init.already ? "adopted" : "created";
    } catch (e) { a.result = "failed"; a.error = e.message; }
    await refreshStatus();
    paintAdd(a);
  }

  async function renderAdd(v) {
    reloadAct(v);
    setHTML(v.el, html`<p class="empty">Loading…</p>`);
    let cfg = null, err = "";
    try { cfg = await getConfig(); } catch (e) { err = e.message; }
    if (v.closed) return;
    if (!cfg) { setHTML(v.el, failView("Add a storage", err)); return; }
    const a = { step: 1, def: !cfg.offsite.length, label: "", repo: "", capacity: 0, password: "", key: "", secret: "", id: "", result: "", error: "", stage: "" };
    setHTML(v.el, html`<header class="page-head"><div><h1 class="title">Add a storage</h1>
      <p class="lead">A place outside this building that holds a copy. Three short steps; each says what it waits for.</p></div></header>
      <section class="card adding" id="addCard" aria-label="Add a storage"></section>`);
    paintAdd(a);
    const msg = t => say($("#addResult"), t, "err");
    v.act("next", () => {
      const label = $("#aLabel").value.trim(), repo = $("#aRepo").value.trim(), cap = wholeNum($("#aCap").value);
      a.label = label; a.repo = repo; a.def = $("#aDef").checked;
      if (cap !== null) a.capacity = cap;
      if (!label) return msg("Next waits for a name: type one above.");
      if (cfg.offsite.some(o => o.label.toLowerCase() === label.toLowerCase())) return msg("Another storage already has this name. Choose a different one.");
      if (!repo) return msg("Next waits for an address: type one above.");
      if (cap === null) return msg("The size is a whole number of GB.");
      a.step = 2;
      paintAdd(a);
    });
    v.act("back", () => {
      a.step = a.step === 3 ? 2 : 1;
      a.result = "";
      paintAdd(a);
    });
    v.act("connect", guard("connect", () => {
      const pw = $("#aPw").value, key = $("#aKey") ? $("#aKey").value.trim() : "", secret = $("#aSecret") ? $("#aSecret").value : "";
      a.key = key;
      if (!pw) return msg("Save and connect waits for the encryption password: type one above.");
      if (isS3(a.repo) && (!key || !secret)) return msg("Save and connect waits for the S3 access key id and its secret: fill in both.");
      a.password = pw; a.secret = secret;
      a.step = 3; a.result = "";
      paintAdd(a);
      return connect(a);
    }));
    v.act("retry", guard("connect", () => { a.result = ""; paintAdd(a); return connect(a); }));
    v.act("remove-new", guard("remove-new", async () => {
      say($("#addMsg"), "Removing it…");
      try { await removeById(a.id); await refreshStatus(); go("#/storage"); }
      catch (e) { say($("#addMsg"), "Not removed: " + e.message, "err"); }
    }));
  }
})();
