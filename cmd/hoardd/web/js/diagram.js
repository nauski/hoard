"use strict";
// diagram.js: the Overview's hub diagram. Nodes are links positioned over one
// decorative SVG that only draws the lines; positions come from the counts.
const HUB = { W: 1000, leftW: 230, hubX: 390, hubW: 240, rightX: 760, rightW: 240,
  nodeH: 48, step: 58, labelH: 22, groupGap: 30, top: 30, storeH: 120, storeStep: 138,
  // the hub box is as tall as its content, which has fixed parts so the lines can end on them:
  // the head, the local-copy card (machine lines enter at its middle), the "straight through"
  // note (the dashed lines enter at its middle)
  hubH: 308, headH: 48, copyH: 150, laneGap: 14, laneH: 84 };
HUB.copyMid = HUB.headH + HUB.copyH / 2;
HUB.laneTop = HUB.headH + HUB.copyH + HUB.laneGap;
HUB.laneMid = HUB.laneTop + HUB.laneH / 2;

function hubLayout(m) {
  const H = HUB, L = { machines: [], folders: [], storages: [], labels: [] };
  let y = 8;
  const group = (title, nodes, into) => {
    if (!nodes.length) return;
    L.labels.push({ text: title, x: 0, y });
    y += H.labelH;
    nodes.forEach(n => { into.push(Object.assign({}, n, { x: 0, y, w: H.leftW, h: H.nodeH })); y += H.step; });
    y += H.groupGap;
  };
  group("Machines", m.machines, L.machines);
  group("This server's folders", m.folders, L.folders);
  const nodes = L.machines.concat(L.folders);
  const colTop = 8, colBottom = nodes.length ? nodes[nodes.length - 1].y + H.nodeH : colTop;
  // centred against the source column; when the column is shorter than the hub, the column moves down instead
  let hubY = nodes.length ? Math.round((colTop + colBottom) / 2 - H.hubH / 2) : H.top, shift = 0;
  if (hubY < H.top) { shift = H.top - hubY; hubY = H.top; }
  if (shift) { nodes.concat(L.labels).forEach(b => { b.y += shift; }); }
  const leftBottom = (nodes.length ? colBottom + shift : 0) + 12;
  L.hub = { x: H.hubX, y: hubY, w: H.hubW, h: H.hubH };
  L.labels.push({ text: "Offsite", x: H.rightX, y: 8 });
  let ry = H.top;
  m.storages.forEach(s => { L.storages.push(Object.assign({}, s, { x: H.rightX, y: ry, w: H.rightW, h: H.storeH })); ry += H.storeStep; });
  L.add = { x: H.rightX, y: ry, w: H.rightW, h: H.nodeH };
  ry += H.nodeH + 20;
  L.height = Math.max(leftBottom, L.hub.y + L.hub.h + 20, ry);
  return L;
}

function curve(x1, y1, x2, y2) {
  const mx = Math.round((x1 + x2) / 2);
  return "M" + x1 + " " + y1 + " C" + mx + " " + y1 + " " + mx + " " + y2 + " " + x2 + " " + y2;
}

function hubLines(L, m) {
  const out = [], hub = L.hub, inX = hub.x, outX = hub.x + hub.w;
  const tone = n => n.state === "bad" ? " ln-bad" : n.state === "warn" ? " ln-warn" : "";
  // n lines side by side around the middle of a part of the box, at most `room` px apart in all
  const spread = (n, i, mid, room) => Math.round(mid + (i - (n - 1) / 2) * Math.min(12, room / Math.max(1, n - 1)));
  const copyMid = hub.y + HUB.copyMid, laneMid = hub.y + HUB.laneMid;
  L.machines.forEach((n, i) => out.push({ d: curve(n.x + n.w, n.y + n.h / 2, inX, spread(L.machines.length, i, copyMid, HUB.copyH - 40)),
    cls: "ln-here" + tone(n), run: n.running }));
  L.folders.forEach((n, i) => out.push({ d: curve(n.x + n.w, n.y + n.h / 2, inX, spread(L.folders.length, i, laneMid, HUB.laneH - 30)),
    cls: "ln-thru" + tone(n), run: n.running }));
  const copyOutY = copyMid, laneOutY = laneMid;
  L.storages.forEach(s => {
    if (m.machines.some(n => n.storages.includes(s.id))) {
      const y = s.y + 32;
      out.push({ d: curve(outX, copyOutY, s.x, y), cls: "ln-away" + tone(s), run: m.hub.mirrorRunning, arrow: [s.x, y] });
    }
    if (m.folders.some(n => n.storages.includes(s.id))) {
      const y = s.y + 72;
      out.push({ d: curve(outX, laneOutY, s.x, y), cls: "ln-thru" + tone(s),
        run: m.folders.some(n => n.running && n.storages.includes(s.id)), arrow: [s.x, y] });
    }
  });
  return out;
}

function hubHTML(m) {
  const L = hubLayout(m), ls = hubLines(L, m), h = L.hub;
  const box = b => "left:" + b.x + "px;top:" + b.y + "px;width:" + b.w + "px;height:" + b.h + "px";
  const node = n => html`<a class="dnode" data-state="${n.state}" href="${n.href}" style="${box(n)}">${dot(n.state)}<span class="grow">${n.name}</span>${n.chip ? html`<span class="chip">${n.chip}</span>` : ""}</a>`;
  const arrow = l => l.arrow ? html`<path d="M${l.arrow[0] - 8} ${l.arrow[1] - 6} L${l.arrow[0] + 2} ${l.arrow[1]} L${l.arrow[0] - 8} ${l.arrow[1] + 6}" class="${l.cls.replace("ln-thru", "ln-away")}"/>` : "";
  return html`<div class="diagram-wrap"><div class="diagram" style="width:${HUB.W}px;height:${L.height}px">
    <svg class="lines" aria-hidden="true" width="${HUB.W}" height="${L.height}" viewBox="0 0 ${HUB.W} ${L.height}" fill="none" stroke-width="2">
      ${ls.map(l => html`<path d="${l.d}" class="${l.cls}${l.run ? " ln-run" : ""}"/>${arrow(l)}`)}
    </svg>
    ${L.labels.map(b => html`<div class="dlabel cap" style="left:${b.x}px;top:${b.y}px">${b.text}</div>`)}
    ${L.machines.map(node)}${L.folders.map(node)}
    <a class="dhub" href="${m.hub.href}" style="${box(h)}">
      <div class="dhub-head" style="height:${HUB.headH}px;padding-top:0;padding-bottom:0">${dot(m.hub.state)}<span class="dhub-name">hoard</span><span class="hint">this server</span></div>
      <div class="dhub-copy" style="height:${HUB.copyH}px;box-sizing:border-box;overflow:hidden"><div class="hint">Copy of the machines on this server</div>
        <div class="stat-num">${m.hub.size || "unknown"}</div>
        <div class="muted small">${m.hub.keep}</div>
        ${m.hub.offsiteAt ? html`<div class="muted small">goes offsite at <span class="chip">${m.hub.offsiteAt}</span></div>` : html`<div class="muted small">no time is set for going offsite</div>`}</div>
      <div class="dhub-lane" style="margin-top:${HUB.laneGap}px;height:${HUB.laneH}px;box-sizing:border-box;overflow:hidden"><strong>Straight through.</strong> Folders already on this server skip the local copy.</div>
    </a>
    ${L.storages.map(s => html`<a class="dstore" data-state="${s.state}" href="${s.href}" style="${box(s)}">
      <div class="dstore-head">${dot(s.state)}<span class="grow">${s.label}</span></div>
      ${s.usedPct === null ? "" : bar(s.usedPct, s.usage)}
      <div class="muted small">${s.usage}${s.measured ? " · " + s.measured : ""}</div><div class="muted small">${s.line2}</div></a>`)}
    <a class="dadd" href="${m.addHref}" style="${box(L.add)}">+ Add an offsite storage</a>
  </div></div>
  <div class="legend"><span><i aria-hidden="true"></i>backs up to this server</span><span><i class="away" aria-hidden="true"></i>leaves the building</span><span><i class="thru" aria-hidden="true"></i>straight offsite, no local copy</span><span><i class="warn" aria-hidden="true"></i>needs a look</span></div>`;
}
