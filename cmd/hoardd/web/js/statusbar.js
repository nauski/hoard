"use strict";
// statusbar.js: the strip above every page. Idle: one quiet line with the next
// job. Running: what runs in plain words, progress, time left, what waits.
// The whole strip is a link to Activity.
(function () {
  function paint() {
    const el = $("#statusbar"), st = S.status;
    if (S.statusError) {
      // the last poll failed: say so, whatever the last good answer was
      el.className = "statusbar sb-err";
      setHTMLIfChanged(el, html`${dot("bad")}<span class="sb-text">${S.statusAlive ? "The server answered with an error: " + S.statusError + ". The page keeps trying." : "The server is not answering." + (S.statusOK ? " Last heard from it at " + fmtHM(S.statusOK) + "." : "") + " The page keeps trying."}</span>`);
      return;
    }
    if (!st) {
      el.className = "statusbar";
      setHTMLIfChanged(el, html`<span class="sb-text">Loading…</span>`);
      return;
    }
    const now = runningNow(), waiting = st.waiting || [];
    if (!now.length) {
      el.className = "statusbar";
      const n = st.next, at = n && !isZero(n.at) && !isNaN(ms(n.at)) ? " at " + fmtHM(n.at) : "";
      setHTMLIfChanged(el, html`${dot("idle")}<span class="sb-text">${n ? "Idle. Next: " + jobWords(n.job, "", "due") + at + "." : "Idle. Nothing is scheduled."}</span>`);
      return;
    }
    const first = now[0], rest = now.slice(1);
    const pct = Number.isFinite(first.percent) ? Math.min(100, Math.max(0, first.percent)) : null;
    const meta = pct === null ? "" : Math.floor(pct) + "%" + (first.secondsLeft ? " · " + fmtDur(first.secondsLeft) + " left" : "");
    el.className = "statusbar sb-run" + (pct === null ? " sb-unknown" : "");
    setHTMLIfChanged(el, html`${dot("run")}<span class="sb-what">${first.words}</span>
      <span class="sb-bar" role="img" aria-label="${meta || "progress not known yet"}"><span class="sb-fill" style="width:${pct === null ? 100 : Math.max(2, pct)}%"></span></span>
      ${meta ? html`<span class="chip sb-chip">${meta}</span>` : ""}
      ${rest.length ? html`<span class="sb-also">also: ${rest.map(r => r.words).join(", ")}</span>` : ""}
      ${waiting.length ? html`<span class="sb-then">then: ${waiting.map(w => jobWords(w.job, "", "due")).join(", ")}</span>` : ""}
      <span class="sb-watch">Watch →</span>`);
  }
  on("status", paint);
})();
