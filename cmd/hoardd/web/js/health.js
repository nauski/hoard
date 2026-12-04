"use strict";
// health.js: the Overview's decisions as plain functions. No DOM, no network,
// no other script: they take the status, the config, the history and a `now`
// timestamp (ms) and return plain data. overview.js only renders the results,
// and cmd/hoardd/testdata/health_test.js runs them under node.
//
// The reassuring headline ("Everything is backed up and offsite") is said only
// when all of this is established:
//   1. there is at least one source (machine or folder set);
//   2. every source has a finished backup and the server does not call it stale;
//   3. every source is assigned to at least one offsite storage and, for EACH
//      storage it is assigned to, that storage's last copy job for it (the
//      mirror job for a machine, the server-backup job for a folder set)
//      succeeded and ended no longer ago than the source's overdue limit
//      (stale_after, per host override; 36 hours when the config gives none);
//      and, for a MACHINE, that copy covers a backup of it (rule below);
//   4. no open problem of any class exists.
//
// The offsite rule for a machine (the server records ONE mirror result per
// storage, not which machines it carried; the status has no time at which a
// machine was assigned to a storage, so that condition cannot be checked):
//   - copyState "ok":        the successful copy ended at or after the machine's
//                            newest backup (last_snapshot);
//   - "pending":             the newest backup is newer than the copy, but an older
//                            backup of the machine (the snapshot list, `snaps`) is
//                            older than the copy, so SOME backup is covered; the
//                            headline stays reassuring, the line under it says
//                            "<n> backups made since the last copy go offsite at <time>";
//   - "uncovered":           every backup is newer than the copy: the machine is
//                            NOT offsite yet (amber problem, no reassuring headline);
//   - "unknown":             the snapshot list is not known: not reassuring either;
//   - "failed" / "old":      the last copy failed / ended longer ago than the limit (red);
//   - "never":               no copy ever finished (amber, as before).
// Folder sets are backed up straight to their storages, so their job result is enough.
// Otherwise the headline names the most serious class: "<n> backups have a
// problem" counts the sources with a red problem (a failed or overdue backup, a
// copy that is out of date), each once; with none, "<n> things need a look"
// counts all open problems. Problems come most serious first.
const Health = (function () {
  const HOUR = 3600000, FALLBACK = 36 * HOUR;
  const DAYNAMES = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];
  const zero = t => !t || String(t).startsWith("0001");
  const when = t => new Date(t).getTime();
  const isHHMM = s => /^([01]\d|2[0-3]):[0-5]\d$/.test(s || "");
  const dur = s => { // a Go duration ("26h0m0s", "90m") in ms; 0 when unreadable
    let t = 0;
    String(s || "").replace(/(\d+(?:\.\d+)?)(ms|h|m|s)/g, (_, n, u) => { t += Number(n) * { h: 3600000, m: 60000, s: 1000, ms: 1 }[u]; return ""; });
    return t;
  };
  const num = n => typeof n === "number" && isFinite(n);

  function sources(st) {
    const rows = Object.values((st && st.clients) || {}).sort((a, b) => a.hostname < b.hostname ? -1 : 1);
    return { machines: rows.filter(c => c.kind !== "server"), folders: rows.filter(c => c.kind === "server") };
  }
  // a job message in plain words (plainMsg in core.js; absent when this file runs alone)
  const plain = m => typeof plainMsg === "function" ? plainMsg(m) : m;
  function allSources(st) { const s = sources(st); return s.machines.concat(s.folders); }
  // the overdue limit of one source, in ms
  function limitMs(cfg, name) {
    const s = (cfg && cfg.schedule) || {};
    return dur((s.stale_after_hosts || {})[name]) || dur(s.stale_after) || FALLBACK;
  }
  const copyKey = (c, id) => c.kind === "server" ? "server-backup:" + c.hostname + "@" + id : "mirror@" + id;
  const failedJob = j => j && !j.ok && j.message !== "cancelled";
  const labelOf = (st, cfg, id) => {
    if (id === "hot") return "this server's copy"; // the test restore's result for the copy here
    const o = ((cfg && cfg.offsite) || []).concat((st && st.offsite) || []).find(x => x.id === id);
    return o && o.label ? o.label : id;
  };

  // When each storage last received a copy: [{id, label, at}] (at is "" when never).
  function lastCopies(st, cfg) {
    const jobs = (st && st.jobs) || {};
    return ((cfg && cfg.offsite) || []).map(o => {
      let at = "";
      Object.entries(jobs).forEach(([k, j]) => {
        if (!j.ok || zero(j.ended_at)) return;
        if (k === "mirror@" + o.id || (k.startsWith("server-backup:") && k.endsWith("@" + o.id))) {
          if (!at || when(j.ended_at) > when(at)) at = j.ended_at;
        }
      });
      return { id: o.id, label: o.label || o.id, at };
    });
  }

  // Did this source's copy to this storage succeed, recently, and does it cover a backup?
  // "ok" | "pending" | "uncovered" | "unknown" | "never" | "old" | "failed" (rule at the top).
  // snaps: optional {host: [snapshot times]}.
  // A copy carries only the backups that existed when it STARTED, so that is the
  // moment a backup must precede to count as copied (the end time would also
  // clear a backup finished while the copy was running).
  function copyFrom(j) { return zero(j.started_at) ? 0 : when(j.started_at); }
  function copyState(c, id, st, cfg, now, snaps) {
    const j = ((st && st.jobs) || {})[copyKey(c, id)];
    if (!j) return "never";
    if (failedJob(j)) return "failed";
    if (!j.ok || zero(j.ended_at)) return "never";
    if (now - when(j.ended_at) > limitMs(cfg, c.hostname)) return "old";
    if (c.kind === "server" || zero(c.last_snapshot) || when(c.last_snapshot) <= copyFrom(j)) return "ok";
    const ts = snaps && snaps[c.hostname];
    if (!Array.isArray(ts)) return "unknown";
    return ts.some(t => when(t) <= copyFrom(j)) ? "pending" : "uncovered";
  }
  // backups of a machine made after its last copy to a storage (needs the snapshot list)
  function waitingCount(c, id, st, snaps) {
    const j = ((st && st.jobs) || {})[copyKey(c, id)], ts = snaps && snaps[c.hostname];
    return j && Array.isArray(ts) ? ts.filter(t => when(t) > copyFrom(j)).length : 0;
  }
  // machines whose newest backup is newer than a copy: the ones whose snapshot list matters
  function needsSnaps(st, cfg, now) {
    return sources(st).machines.filter(c => !c.stale && (c.offsite || []).some(id => ["pending", "uncovered", "unknown"].includes(copyState(c, id, st, cfg, now)))).map(c => c.hostname);
  }
  const nextCopy = cfg => isHHMM(((cfg && cfg.schedule) || {}).mirror) ? "at " + cfg.schedule.mirror : "at the next copy";
  function stamp(t, now) {
    const d = new Date(t), hm = d.toLocaleTimeString("en-GB", { hour: "2-digit", minute: "2-digit" });
    return d.toDateString() === new Date(now).toDateString() ? hm + " today" : hm + " on " + d.toLocaleDateString("en-GB", { day: "numeric", month: "short" });
  }
  // One plain sentence for a machine and one storage, by state ("" when there is nothing to say).
  function copyWords(c, id, st, cfg, now, snaps) {
    const s = copyState(c, id, st, cfg, now, snaps), l = labelOf(st, cfg, id), j = ((st && st.jobs) || {})[copyKey(c, id)];
    if (s === "uncovered") return "Not offsite yet: its newest backup (" + stamp(c.last_snapshot, now) + ") has not been copied to " + l + "; the next copy is " + nextCopy(cfg) + ".";
    if (s === "pending") { const n = waitingCount(c, id, st, snaps); return (n === 1 ? "1 backup" : n + " backups") + " made since the last copy to " + l + (n === 1 ? " goes" : " go") + " offsite " + nextCopy(cfg) + "."; }
    if (s === "unknown") return "Not confirmed yet: it is not known whether a backup of it was copied to " + l + ".";
    if (s === "never") return "No copy to " + l + " has finished yet.";
    if (s === "failed") return "The last copy to " + l + " failed.";
    if (s === "old") return "The last copy to " + l + " finished " + hoursAgo(now, j.ended_at) + ", longer ago than the limit of " + hoursText(limitMs(cfg, c.hostname)) + ".";
    return "";
  }

  // The state of the hub box: a failed server job makes it amber or red.
  function serverJobs(st) {
    const out = [];
    Object.entries((st && st.jobs) || {}).forEach(([k, j]) => {
      if (!failedJob(j) || k.startsWith("server-backup:")) return; // those belong to their folder set
      const base = k.split("@")[0], id = k.includes("@") ? k.slice(k.indexOf("@") + 1) : "";
      // a result without a storage id is from before storages had ids: any per-storage result of the same job replaces it
      if (!id && Object.keys(st.jobs).some(o => o.startsWith(base + "@"))) return;
      if (["mirror", "check", "prune", "prune-hot", "verify"].includes(base)) out.push({ base, id, at: j.ended_at, message: plain(j.message) || "" });
    });
    const v = st && st.last_verify;
    if (v && !v.ok && !out.some(x => x.base === "verify")) out.push({ base: "verify", id: "", at: v.time, message: v.err || "" });
    return out;
  }
  function hubState(st) {
    const f = serverJobs(st);
    if (f.some(x => ["mirror", "prune-hot", "verify"].includes(x.base))) return "bad";
    return f.length ? "warn" : "ok";
  }
  const FAIL_WORDS = {
    mirror: w => "Machines could not go offsite" + (w ? " to " + w : "") + ".",
    check: w => "The integrity check of " + (w || "the offsite storage") + " failed.",
    prune: w => "Removing old backups on " + (w || "an offsite storage") + " failed.",
    "prune-hot": () => "Removing old backups on this server failed.",
    verify: w => "The last test restore" + (w ? " from " + w : "") + " failed.",
  };

  // One entry per open problem: {level, strong, text, href, go}. Plain strings.
  function problems(st, cfg, now, snaps) {
    const out = [];
    let cur = ""; // the source the problem belongs to; "" for a problem of the server itself
    const add = (level, strong, text, href, go) => out.push({ level, strong, text, href, go: go || "Open →", src: cur });
    const { machines, folders } = sources(st), all = machines.concat(folders);
    const jobs = (st && st.jobs) || {}, stores = cfg.offsite || [];
    const page = c => c.kind === "server" ? "#/folders/" + encodeURIComponent(c.hostname) : "#/machines/" + encodeURIComponent(c.hostname);
    if (!stores.length && all.length) {
      add("bad", "Nothing is offsite.", "Every backup exists only on this server, so a fire or a theft here loses them all.", "#/storage/new", "Add a storage →");
    }
    all.forEach(c => {
      const n = c.hostname, a = c.anomaly;
      cur = n;
      // a folder set whose last run failed says so once, as the failure with its reason
      const failedTo = c.kind === "server" ? (c.offsite || []).filter(id => failedJob(jobs[copyKey(c, id)])) : [];
      if (a) {
        const kept = a.held ? "The earlier backup is being kept until you decide."
          : a.hold_error ? "The earlier backup could not be protected yet."
          : "The earlier backup is not protected yet; hoard keeps trying.";
        const gone = num(a.files_before) && num(a.files_after) ? Math.max(0, a.files_before - a.files_after).toLocaleString("en-US") + " files" : "Files";
        add("warn", n + " needs a look.", gone + " disappeared between two backups. " + kept, page(c), "Review →");
      }
      if (c.stale && c.kind === "server" && !c.schedule) {
        // no time set: nothing is late, it runs only by hand (machines: an empty schedule only means "not known", so they keep the old words)
        add("bad", n + " has no time set, so it runs only when you press Back up now.", "Set a time on its page.", page(c), "Set a time →");
      } else if (c.stale) {
        const lim = dur(((cfg.schedule || {}).stale_after_hosts || {})[n]) || dur((cfg.schedule || {}).stale_after);
        const since = zero(c.last_snapshot) ? "It has never finished a backup" : "Its last backup was " + hoursAgo(now, c.last_snapshot);
        add("bad", n + " is overdue.", since + (lim ? "; the limit is " + hoursText(lim) : "") + ". " + (c.kind === "server" ? "Usually its folders were not reachable or its runs failed." : "Usually the machine was off or its agent stopped."), page(c));
      } else if (zero(c.last_snapshot) && !failedTo.length) {
        add("warn", n + " has not backed up yet.", c.kind === "server" ? "Its first run has not happened; start it on its page." : "The machine is enrolled but no backup has finished. Check that its agent runs.", page(c));
      }
      const mine = c.offsite || [];
      if (c.kind === "server") {
        if (failedTo.length) {
          const msgs = failedTo.map(id => plain(jobs[copyKey(c, id)].message) || "It failed without a message; see its log.");
          const why = new Set(msgs).size === 1 ? msgs[0] : failedTo.map((id, i) => labelOf(st, cfg, id) + ": " + msgs[i]).join(" ");
          add("bad", n + " could not go offsite to " + listOf(failedTo.map(id => labelOf(st, cfg, id))) + ".", why, page(c));
        }
        if (!mine.length) add("warn", n + " is off.", "No offsite storage is ticked for this folder set, so it is not backed up.", page(c), "Choose storages →");
      } else {
        const o = ((st && st.outcomes) || {})[n];
        if (o && !o.ok) add("bad", n + "'s last backup failed" + (o.consecutive_failures > 1 ? " " + o.consecutive_failures + " times in a row" : "") + ".", plain(o.message) || "It failed without a message; see its log.", page(c));
        if ((c.missing_paths || []).length) add("warn", n + " does not back up a folder this server requires: " + c.missing_paths.join(", ") + ".", "Its remote management may be off or its settings changed.", page(c));
        if (c.management_off) add("warn", n + " ignores the settings saved here.", "Remote management is off on the machine.", page(c));
        if (stores.length && !mine.length) add("warn", n + " is not offsite.", "No storage is chosen for this machine, so its backups exist only on this server.", page(c), "Choose storages →");
        if (st.private_repos && !c.own_repo && !zero(c.last_snapshot)) add("warn", n + " needs enrolling again.", "It still uses the shared storage area, which machines can no longer reach.", "#/machines/~new", "Enrol →");
      }
      if (!c.stale && !zero(c.last_snapshot)) {
        mine.forEach(id => {
          const s = copyState(c, id, st, cfg, now, snaps), l = labelOf(st, cfg, id);
          if (s === "never") add("warn", n + " has not gone offsite to " + l + " yet.", "No copy to it has finished.", page(c));
          else if (s === "uncovered") add("warn", n + " is not offsite yet.", "Its newest backup (" + stamp(c.last_snapshot, now) + ") has not been copied to " + l + "; the next copy is " + nextCopy(cfg) + ".", page(c));
          else if (s === "old") add("bad", n + "'s copy to " + l + " is out of date.", "The last one finished " + hoursAgo(now, jobs[copyKey(c, id)].ended_at) + ", longer ago than the limit of " + hoursText(limitMs(cfg, n)) + ".", page(c));
        });
      }
    });
    cur = "";
    serverJobs(st).forEach(f => {
      let w = FAIL_WORDS[f.base](f.id ? labelOf(st, cfg, f.id) : "");
      const t = !zero(f.at) && typeof fmtWhen === "function" ? fmtWhen(f.at) : ""; // core.js's formatter (absent when this file runs alone)
      if (t) w = w.replace(/\.$/, /^(Today|Yesterday) /.test(t) ? " " + t.toLowerCase().replace(" ", " at ") + "." : " on " + t + ".");
      add(f.base === "check" || f.base === "prune" ? "warn" : "bad", w, f.message || "It failed without a message; see its log.", "#/activity", "Open the log →");
    });
    if (!(cfg.schedule || {}).verify) add("warn", "Test restores are off.", "Set a time under Settings → Nightly schedule.", "#/settings/schedule", "Set a time →");
    if (stores.length && !cfg.recovery_kit_ack) add("warn", "Your recovery kit is out of date.", "Without it the offsite copies cannot be read if this server is lost.", "#/settings/kit", "Download it →");
    if (!st.auth_enabled) add("warn", "The dashboard has no password.", "Anyone who can reach this page can read and delete every backup.", "#/settings/login", "Set one →");
    return out.filter(p => p.level === "bad").concat(out.filter(p => p.level !== "bad")); // most serious first
  }
  const listOf = a => a.length < 2 ? a.join("") : a.slice(0, -1).join(", ") + " and " + a[a.length - 1];
  function hoursText(ms) {
    const h = ms / HOUR;
    return h >= 48 && h % 24 === 0 ? h / 24 + " days" : Math.round(h) + (Math.round(h) === 1 ? " hour" : " hours");
  }
  function hoursAgo(now, t) {
    const s = Math.max(0, (now - when(t)) / 1000);
    if (s < 3600) return "less than an hour ago";
    if (s < 172800) return Math.round(s / 3600) + " hours ago";
    return Math.round(s / 86400) + " days ago";
  }

  // The headline. in: {status, config, history, now, statusError, statusOK, snaps}.
  // out: {title, kind, stale, asOf, probs, total, ran, overdue, copies, copiesDiffer, established, waiting}
  function assess(inp) {
    const st = inp.status, cfg = inp.config, now = inp.now;
    const r = { title: "", kind: "ok", stale: false, asOf: inp.statusOK || 0, probs: [], total: 0, ran: 0, overdue: 0, copies: [], copiesDiffer: false, established: false, waiting: { n: 0, at: "" } };
    if (!st || inp.statusError) {
      r.kind = "nostatus"; r.title = "The server is not answering"; r.stale = !!st;
      return r;
    }
    if (!cfg) { r.kind = "nocfg"; r.title = "The settings did not load"; return r; }
    const all = allSources(st), day = now - 24 * HOUR;
    r.total = all.length;
    r.ran = all.filter(c => !zero(c.last_snapshot) && when(c.last_snapshot) >= day).length;
    r.overdue = all.filter(c => c.stale).length;
    r.probs = problems(st, cfg, now, inp.snaps);
    r.copies = lastCopies(st, cfg);
    const ts = r.copies.filter(c => c.at).map(c => when(c.at));
    r.copiesDiffer = r.copies.some(c => !c.at) ? ts.length > 0 : ts.length > 1 && Math.max(...ts) - Math.min(...ts) > HOUR;
    const everyBacked = all.every(c => !c.stale && !zero(c.last_snapshot));
    const states = c => (c.offsite || []).map(id => copyState(c, id, st, cfg, now, inp.snaps));
    const everyOffsite = all.every(c => (c.offsite || []).length && states(c).every(x => x === "ok" || x === "pending"));
    // backups of machines that wait for the next copy (reassuring: older ones are covered)
    all.forEach(c => { const w = Math.max(0, ...(c.offsite || []).map(id => copyState(c, id, st, cfg, now, inp.snaps) === "pending" ? waitingCount(c, id, st, inp.snaps) : 0)); r.waiting.n += w; });
    r.waiting.at = nextCopy(cfg);
    r.established = all.length > 0 && everyBacked && everyOffsite && !r.probs.length;
    const anyCopy = r.copies.some(c => c.at);
    const n = r.probs.length;
    // the most serious class first: sources with a red problem (failed, overdue, out of date), counted once each
    const bad = new Set(r.probs.filter(p => p.level === "bad" && p.src).map(p => p.src)).size;
    if (all.length && (!(cfg.offsite || []).length || !anyCopy)) r.title = "Nothing is offsite yet";
    else if (bad) r.title = bad === 1 ? "1 backup has a problem" : bad + " backups have a problem";
    else if (n) r.title = n === 1 ? "1 thing needs a look" : n + " things need a look";
    else if (!all.length) r.title = "Nothing is set up yet";
    else if (r.established) r.title = "Everything is backed up and offsite";
    else r.title = "Not everything is confirmed yet"; // a rule failed that no problem names
    return r;
  }

  // A night from the configured times, in order, starting after the longest quiet gap.
  function night(st, cfg) {
    const ev = [], unplaced = [];
    const add = (hhmm, text, kind) => ev.push({ hhmm, min: Number(hhmm.slice(0, 2)) * 60 + Number(hhmm.slice(3)), text, kind });
    sources(st).machines.forEach(c => { if (isHHMM(c.schedule)) add(c.schedule, c.hostname + " backs up", "here"); else unplaced.push(c.hostname); });
    const s = cfg.schedule || {};
    if (isHHMM(s.mirror)) add(s.mirror, "Machines go offsite", "away");
    if (isHHMM(s.check)) add(s.check, "Integrity check" + (Number.isInteger(s.check_weekday) && s.check_weekday >= 0 && s.check_weekday <= 6 ? " (" + DAYNAMES[s.check_weekday] + "s)" : ""), "here");
    if (isHHMM(s.verify)) add(s.verify, "Test restore" + (Number.isInteger(s.verify_weekday) && s.verify_weekday >= 0 && s.verify_weekday <= 6 ? " (" + DAYNAMES[s.verify_weekday] + "s)" : ""), "here");
    (cfg.server_folders || []).forEach(f => {
      if (!(f.storages || []).length) return;
      if (isHHMM(f.schedule)) add(f.schedule, f.name + " goes offsite", "away"); else unplaced.push(f.name);
    });
    unplaced.sort();
    if (!ev.length) return { events: [], hours: [], unplaced };
    // start where the longest empty stretch of the clock ends, so 23:00 comes before 02:00
    const mins = [...new Set(ev.map(e => e.min))].sort((a, b) => a - b);
    let start = mins[0], best = -1;
    mins.forEach((m, i) => {
      const gap = (m - mins[(i + mins.length - 1) % mins.length] + 1440) % 1440 || 1440;
      if (gap > best) { best = gap; start = m; }
    });
    const rel = e => (e.min - start + 1440) % 1440;
    ev.sort((a, b) => rel(a) - rel(b) || (a.text < b.text ? -1 : 1));
    let hours = [...new Set(ev.map(e => Math.floor(e.min / 60)))];
    const span = Math.floor((start % 60 + rel(ev[ev.length - 1])) / 60) + 1;
    if (span <= 10) hours = Array.from({ length: span }, (_, i) => (Math.floor(start / 60) + i) % 24);
    else hours.sort((a, b) => ((a * 60 - start + 1440) % 1440) - ((b * 60 - start + 1440) % 1440));
    return { events: ev, hours, unplaced };
  }

  // Last 24 hours. hist is the list from /api/history, or null/undefined when it
  // could not be read: then the numbers that come from it are null, never 0.
  function lastNight(st, hist, now) {
    const all = allSources(st), day = now - 24 * HOUR;
    const out = { ran: all.filter(c => !zero(c.last_snapshot) && when(c.last_snapshot) >= day).length, total: all.length,
      historyOk: Array.isArray(hist), failed: null, copies: null, bytes: null, bytesAtLeast: false, missingAmount: 0 };
    if (out.historyOk) {
      const recent = hist.filter(r => !zero(r.ended_at) && when(r.ended_at) >= day);
      out.failed = recent.filter(r => !r.ok && r.message !== "cancelled").length
        + Object.entries((st && st.outcomes) || {}).filter(([k, o]) => !k.startsWith("server-backup:") && !o.ok && !zero(o.at) && when(o.at) >= day).length;
      const sent = recent.filter(r => r.ok && (r.job === "mirror" || String(r.job).startsWith("server-backup:")));
      out.copies = sent.length;
      out.missingAmount = sent.filter(r => !num(r.bytes_added)).length;
      out.bytes = sent.reduce((n, r) => n + (num(r.bytes_added) ? r.bytes_added : 0), 0);
      // the server keeps the last 200 results only: a full list may have lost last night's start
      const truncated = hist.length >= 200 && hist.every(r => zero(r.ended_at) || when(r.ended_at) >= day);
      out.bytesAtLeast = out.missingAmount > 0 || truncated;
    }
    return out;
  }

  return { assess, problems, night, lastNight, hubState, lastCopies, copyState, copyWords, needsSnaps, nextCopy, stamp, limitMs, sources, serverJobs };
})();
