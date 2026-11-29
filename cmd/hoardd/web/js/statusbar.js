"use strict";
// statusbar.js: the strip above every page. Idle: one quiet line with the next
// job. Running: what runs in plain words, progress, time left, what waits.
// The whole strip is a link to Activity.
(function () {
  function paint() {
    const el = $("#statusbar"), st = S.status;
    if (!st) {
      el.className = "statusbar" + (S.statusError ? " sb-err" : "");
      setHTMLIfChanged(el, html`<span class="sb-text">${S.statusError ? "The server does not answer (" + S.statusError + "). The page keeps trying." : "Loading…"}</span>`);
      return;
    }
    const now = runningNow(), waiting = st.waiting || [];
    if (!now.length) {
      el.className = "statusbar";
      const n = st.next;
      setHTMLIfChanged(el, html`${dot("idle")}<span class="sb-text">${n ? "Idle. Next: " + jobWords(n.job, "", "due") + " at " + fmtHM(n.at) + "." : "Idle. Nothing is scheduled."}</span>`);
      return;
    }
    const first = now[0], rest = now.slice(1);
    const meta = first.percent === null ? "" : Math.floor(first.percent) + "%" + (first.secondsLeft ? " · " + fmtDur(first.secondsLeft) + " left" : "");
    el.className = "statusbar sb-run" + (first.percent === null ? " sb-unknown" : "");
    setHTMLIfChanged(el, html`${dot("run")}<span class="sb-what">${first.words}</span>
      <span class="sb-bar" role="img" aria-label="${meta || "progress not known yet"}"><span class="sb-fill" style="width:${first.percent === null ? 100 : Math.max(2, first.percent)}%"></span></span>
      ${meta ? html`<span class="chip sb-chip">${meta}</span>` : ""}
      ${rest.length ? html`<span class="sb-also">also: ${rest.map(r => r.words).join(", ")}</span>` : ""}
      ${waiting.length ? html`<span class="sb-then">then: ${waiting.map(w => jobWords(w.job, "", "due")).join(", ")}</span>` : ""}
      <span class="sb-watch">Watch →</span>`);
  }
  on("status", paint);
})();
