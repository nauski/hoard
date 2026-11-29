#!/usr/bin/env bash
# dashboard-screenshots.sh: start a scratch hoardd with fixture data and take
# full-page screenshots of every dashboard page at 1360 and 390 px, with the
# state each page was built for (a machine that is fine, one with files that
# disappeared and a lock that blocks protecting the earlier backup, an overdue
# one, a failed one, one that never checked in, one that is not offsite, folder
# sets that are fine / failed / never run, two storages, a running backup ...).
#
# Needs go, restic, node (22 or newer) and curl on PATH, and chromium or Chrome
# (else `nix run nixpkgs#chromium`). No network access and no real credentials:
# every repository is a local folder with the password "fixture". Nothing is
# written outside the scratch directory (not even Go's or restic's caches).
#
# Usage: scripts/dashboard-screenshots.sh [scratch-dir]
#   Pictures land in <scratch-dir>/shots, with report.txt (one line per
#   picture plus what the page logged: errors, failed requests, wide elements,
#   internal terms found in visible text). Exits non-zero when the server does
#   not start or a picture is missing or tiny.
# A job that WAITS for another cannot be shown: it needs a real long job that
# holds the server's job lock, so there is no such picture (the fixture shows a
# running machine backup instead).
set -euo pipefail
cd "$(dirname "$0")/.."
repo_dir=$PWD
for tool in go restic node curl; do
  command -v "$tool" >/dev/null || { echo "needs $tool on PATH" >&2; exit 1; }
done
browser=()
for b in chromium google-chrome-stable google-chrome; do
  if command -v "$b" >/dev/null; then browser=("$b"); break; fi
done
[ ${#browser[@]} -gt 0 ] || browser=(nix run nixpkgs#chromium --)
real_restic=$(command -v restic)

scratch=${1:-$(mktemp -d "${TMPDIR:-/tmp}/hoard-shots.XXXXXX")}
mkdir -p "$scratch"
scratch=$(cd "$scratch" && pwd)
[ "$scratch" != / ] && [ "$scratch" != "$HOME" ] || { echo "refusing to use $scratch as the scratch directory" >&2; exit 1; }
work=$scratch/work out=$scratch/shots
for _ in 1 2 3; do rm -rf "$work" "$out" 2>/dev/null && break; sleep 1; done
mkdir -p "$work/locks" "$out"
pids=()
cleanup() { for p in "${pids[@]:-}"; do if [ -n "$p" ]; then kill "$p" 2>/dev/null || true; wait "$p" 2>/dev/null || true; fi; done; }
trap cleanup EXIT
trap 'exit 130' INT TERM

# Keep every cache inside the scratch directory.
export GOCACHE=$work/gocache RESTIC_CACHE_DIR=$work/restic-cache XDG_CACHE_HOME=$work/xdg-cache XDG_CONFIG_HOME=$work/xdg-config
export RESTIC_PASSWORD=fixture

echo "building hoardd"
CGO_ENABLED=0 go build -o "$work/hoardd" ./cmd/hoardd

# restic as the server sees it: the real one, except that `tag` (keeping an
# earlier backup) fails with restic's own lock text while a marker file for that
# repository exists in $work/locks; `unlock` removes the marker. This is what a
# crashed job leaves behind, and it lets "Clear the stale lock" work for real.
cat > "$work/restic-fixture" <<EOF
#!/usr/bin/env bash
marker="$work/locks/\$(basename "\$RESTIC_REPOSITORY")"
for a in "\$@"; do
  case \$a in
    tag) if [ -e "\$marker" ]; then cat "\$marker" >&2; exit 1; fi ;;
    unlock) rm -f "\$marker" ;;
  esac
done
exec "$real_restic" "\$@"
EOF
chmod +x "$work/restic-fixture"

now=$(date +%s)
export NOW=$now WORK=$work
rt() { date -d "@$((now - $1 * 60))" '+%Y-%m-%d %H:%M:%S'; }       # minutes ago -> restic --time
files() { mkdir -p "$1"; for i in $(seq 1 "$2"); do echo "$i" > "$1/file-$i.txt"; done; }
snap() { restic -q -r "$1" backup --host "$2" --time "$(rt "$3")" "$4" >/dev/null; }   # repo host minutes-ago dir
shortid() { restic -r "$1" snapshots --json --host "$2" | node -e 'const s=JSON.parse(require("fs").readFileSync(0,"utf8")).sort((a,b)=>a.time<b.time?-1:1); console.log(s['"$3"'].short_id)'; }

echo "making fixture repositories (small scratch data)"
for r in hot box cloud repos/work-vm repos/new-pc; do mkdir -p "$work/$r"; restic -q -r "$work/$r" init >/dev/null; done
src=$work/src root=$work/sources
files "$src/laptop" 30;   snap "$work/hot" laptop 360 "$src/laptop"
files "$src/studio" 18;   snap "$work/hot" studio 1500 "$src/studio"; echo new > "$src/studio/added.txt"; snap "$work/hot" studio 200 "$src/studio"
files "$src/desktop" 20;  snap "$work/hot" desktop 7200 "$src/desktop"
files "$src/build-box" 9; snap "$work/hot" build-box 180 "$src/build-box"
files "$src/scratch" 5;   snap "$work/hot" scratch 180 "$src/scratch"
files "$src/work-vm" 40;  snap "$work/repos/work-vm" work-vm 1680 "$src/work-vm"
rm "$src/work-vm"/file-{3..40}.txt; snap "$work/repos/work-vm" work-vm 240 "$src/work-vm"
files "$root/k8s" 12; head -c 120000000 /dev/urandom > "$root/k8s/volume.bin"; snap "$work/box" k8s-backups 1200 "$root/k8s"
files "$root/archive" 25; snap "$work/box" old-archive 1800 "$root/archive"; snap "$work/cloud" old-archive 1800 "$root/archive"
rm "$root/archive"/file-{2..25}.txt; snap "$work/box" old-archive 480 "$root/archive"; snap "$work/cloud" old-archive 480 "$root/archive"
mkdir -p "$root/empty-share"; files "$root/new-share" 6
export WV_PREV=$(shortid "$work/repos/work-vm" work-vm 0) WV_NEW=$(shortid "$work/repos/work-vm" work-vm 1)
export AR_PREV=$(shortid "$work/box" old-archive 0) AR_NEW=$(shortid "$work/box" old-archive 1)
export LAPTOP_ID=$(shortid "$work/hot" laptop 0) STUDIO_PREV=$(shortid "$work/hot" studio 0) STUDIO_NEW=$(shortid "$work/hot" studio 1)
export BOX_BYTES=$(restic -r "$work/box" stats --mode raw-data --json | node -e 'console.log(JSON.parse(require("fs").readFileSync(0,"utf8")).total_size)')

port=18080
while (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; do port=$((port + 1)); done
dport=$((port + 1))
while (exec 3<>"/dev/tcp/127.0.0.1/$dport") 2>/dev/null; do dport=$((dport + 1)); done
export PORT=$port

# The two stale-lock findings: the earlier backup of work-vm (on this server)
# and of old-archive (on the storage "box") cannot be kept because of a lock.
lock_text() { printf 'Fatal: unable to create lock in backend: repository is already locked by PID 4242 on hoard by root (UID 0, GID 0)\nlock was created at %s (312h0m0s ago)\nstorage ID 1a2b3c4d\nthe `unlock` command can be used to remove stale locks\n' "$(date -d "@$((now - 13 * 86400))" '+%Y-%m-%d %H:%M:%S')"; }
lock_text > "$work/locks/work-vm"
lock_text > "$work/locks/box"

# Config and state are written directly, in the shapes of internal/config and
# internal/state. Times are relative to now so the page reads the same on any day.
node <<'JS'
const fs = require("fs"), E = process.env, W = E.WORK, now = Number(E.NOW);
const at = m => new Date((now - m * 60) * 1000).toISOString();
const root = W + "/sources", src = W + "/src";
const cfg = {
  listen_addr: "127.0.0.1:" + E.PORT, state_path: W + "/state.json",
  hot: { repository: W + "/hot", password: "fixture" },
  offsite: [
    { id: "box", label: "Offsite box", default: true, repository: W + "/box", password: "fixture", capacity_gb: 1 },
    { id: "cloud", label: "Cloud bucket", default: false, repository: W + "/cloud", password: "fixture" },
  ],
  routing: { scratch: [], studio: ["box", "cloud"] },
  server_folders: [
    { name: "k8s-backups", paths: [root + "/k8s"], schedule: "06:00", storages: ["box"] },
    { name: "old-archive", paths: [root + "/archive"], schedule: "07:00", storages: ["box", "cloud"] },
    { name: "empty-share", paths: [root + "/empty-share"], schedule: "05:30", storages: ["box"] },
    { name: "new-share", paths: [root + "/new-share"], schedule: "08:00", storages: ["box", "cloud"] },
  ],
  schedule: { mirror: "03:00", check: "04:30", check_weekday: 0, verify: "05:00", stale_after: "36h" },
  retention: { keep_daily: 7, keep_weekly: 4, keep_monthly: 12 },
  alert: { on_stale: true, on_failure: true, failure_threshold: 3 },
  anomaly: { files: 10000, percent: 50 },
  recovery_kit_ack: false,
  clients: {
    "work-vm": { password: "fixture", http_password: "fixture-login", managed_version: 1,
      managed: { paths: [src + "/work-vm"], excludes: ["**/.cache", "**/node_modules"], exclude_files: [], exclude_if_present: [".nobackup"],
        exclude_larger_than: "", exclude_caches: true, schedule: "04:00", no_scan: false, read_concurrency: 0, nice: 10, ionice_class: "idle" } },
    "new-pc": { password: "fixture", http_password: "fixture-login-2" },
  },
};
fs.writeFileSync(W + "/hoard.json", JSON.stringify(cfg, null, 2));

const lock = fs.readFileSync(W + "/locks/work-vm", "utf8").trim();
const holdError = "restic tag: exit status 1: " + lock;
const seen = (m, sched, extra) => ({ seen_at: at(m), agent_version: "0.37", managed: true, applied_version: 0,
  settings: { paths: [src + "/x"], excludes: ["**/.cache"], schedule: sched }, ...extra });
const h = (job, target, started, ended, ok, message, extra) => ({ job, target, started_at: at(started), ended_at: at(ended), ok, message, ...extra });
const history = [
  h("check", "box", 2880, 2860, true, "Offsite box integrity verified"),
  h("check", "cloud", 2860, 2859, false, "restic check: exit status 1: Fatal: unable to open repository: connection refused"),
  h("verify", "", 1740, 1739, true, "verified file-7.txt"),
  h("mirror", "box", 1260, 1254, true, "copied to Offsite box · now 61.0 GiB", { bytes_added: 240000000, output: "copy done\n3 snapshots copied" }),
  h("prune", "box", 1254, 1250, true, "retention applied to Offsite box · freed 1.2 GiB"),
  h("mirror", "cloud", 1250, 1250, true, "nothing to mirror to Cloud bucket", { bytes_added: 0 }),
  h("server-backup:k8s-backups", "box", 1200, 1180, true, "backed up to Offsite box · 1.1 GiB added", { bytes_added: 1200000000 }),
  h("server-backup:old-archive", "box", 480, 478, true, "backed up to Offsite box · 1.0 KiB added", { bytes_added: 1000 }),
  h("server-backup:old-archive", "cloud", 478, 476, true, "backed up to Cloud bucket · 1.0 KiB added · warning: 2 files could not be read", { bytes_added: 1000 }),
  h("server-backup:empty-share", "box", 330, 330, false, "no files found under the selected folders, nothing backed up to Offsite box"),
].map(j => j.target === "" ? (delete j.target, j) : j);
const key = j => j.job + (j.target ? "@" + j.target : "");
const lastByJob = {};
history.forEach(j => { lastByJob[key(j)] = j; });

const state = {
  clients: {
    "work-vm": { hostname: "work-vm", snapshot_id: E.WV_NEW, last_snapshot: at(240), own_repo: true,
      anomaly: { at: at(240), prev_id: E.WV_PREV, new_id: E.WV_NEW, files_before: 40, files_after: 2, bytes_before: 4000, bytes_after: 200, held: false, hold_error: holdError } },
    "old-archive": { hostname: "old-archive", storage: "box", snapshot_id: E.AR_NEW, last_snapshot: at(480),
      anomaly: { at: at(480), prev_id: E.AR_PREV, new_id: E.AR_NEW, files_before: 25, files_after: 1, held: false, storage: "box", hold_error: holdError } },
  },
  client_outcomes: {
    "build-box": { ok: false, message: "restic backup: exit status 1: Fatal: unable to open config file: connection refused", consecutive_failures: 3, at: at(25) },
    "empty-share": { ok: false, message: "no files found under the selected folders, nothing backed up to Offsite box", consecutive_failures: 1, at: at(330) },
  },
  client_info: {
    laptop: seen(1, "02:00"), studio: seen(2, "01:00"), desktop: seen(7000, "2h"), "build-box": seen(5, "03:30"), scratch: seen(3, "6h"),
    "work-vm": { ...seen(1, "04:00"), managed: true, applied_version: 1, settings: { paths: [src + "/work-vm", "/home/user/scratch"], excludes: ["**/.cache"], schedule: "04:00" }, ignored_excludes: ["/home/user/**"] },
  },
  last_verify: { time: at(1740), ok: true, client: "laptop", file: src + "/laptop/file-7.txt", bytes: 2 },
  history, last_by_job: lastByJob,
  // sizes of "box" over the last weeks, growing about 3 MB a day, for "full in about N months"
  size_samples: [40, 30, 20, 10, 3].map(d => ({ at: at(d * 1440), hot_stored: 100000000, cold_stored: 0,
    offsite: { box: Math.max(1, Number(E.BOX_BYTES) - 3000000 * d) } })),
};
fs.writeFileSync(W + "/state.json", JSON.stringify(state, null, 2));
JS

echo "starting hoardd on 127.0.0.1:$port"
HOARD_SOURCE_ROOT="$root" "$work/hoardd" -config "$work/hoard.json" -restic "$work/restic-fixture" >"$work/hoardd.log" 2>&1 &
pids+=($!)
for _ in $(seq 1 60); do curl -sf "http://127.0.0.1:$port/healthz" >/dev/null && break; sleep 0.5; done
curl -sf "http://127.0.0.1:$port/healthz" >/dev/null || { echo "hoardd did not start; see $work/hoardd.log" >&2; exit 1; }

# A machine backup that is running: laptop (not enrolled, so no login is needed)
# posts a live report every 3 s, as an agent does.
live() {
  cat <<EOF
{"host": "laptop", "live": {"running": true, "paused": false, "kind": "backup", "started_at": "$(date -d "@$((now - 600))" '+%Y-%m-%dT%H:%M:%S%:z')",
 "progress": {"percent_done": 0.41, "files_done": 261804, "total_files": 634427, "bytes_done": 23000000000, "total_bytes": 56000000000,
   "seconds_elapsed": 600, "seconds_remaining": 720, "current_files": ["/home/user/projects/relay/testdata/large-mailbox.tar"], "error_count": 0},
 "activity": ["new  /home/user/projects/mailflow/src/store/index.go", "new  /home/user/projects/mailflow/src/store/index_test.go",
   "changed  /home/user/projects/mailflow/go.sum", "unchanged  /home/user/notes/todo.md", "changed  /home/user/notes/2026-11-29.md",
   "new  /home/user/projects/relay/internal/queue/retry.go", "changed  /home/user/.config/editor/settings.json"]}}
EOF
}
( while true; do live | curl -s -o /dev/null -X POST -H 'Content-Type: application/json' --data-binary @- "http://127.0.0.1:$port/api/report"; sleep 3; done ) &
pids+=($!)
# The first rounds of reading (folder sets, the lock retry) run in the background.
for _ in $(seq 1 40); do
  curl -sf "http://127.0.0.1:$port/api/status" | grep -q '"old-archive"' && break; sleep 0.5
done
sleep 6

echo "starting the browser"
"${browser[@]}" --headless=new --disable-gpu --no-sandbox --no-first-run --no-default-browser-check --hide-scrollbars \
  --user-data-dir="$work/chrome" --remote-debugging-port="$dport" about:blank >"$work/browser.log" 2>&1 &
pids+=($!)
for _ in $(seq 1 60); do curl -sf "http://127.0.0.1:$dport/json/version" >/dev/null && break; sleep 0.5; done
curl -sf "http://127.0.0.1:$dport/json/version" >/dev/null || { echo "the browser did not start; see $work/browser.log" >&2; exit 1; }

mirror_key=$(date -d "@$((now - 1260 * 60))" +%s)000   # job key of the copy offsite at 1260 minutes ago
check_key=$(date -d "@$((now - 2860 * 60))" +%s)000    # the failed integrity check of cloud (log)
export MIRROR_KEY=$mirror_key CHECK_KEY=$check_key
echo "taking screenshots"
cat > "$work/shoot.mjs" <<'JS'
// Drives headless Chrome over the DevTools port: one full-page picture per route and width,
// plus a few operated states. Prints one line per picture; problems the page showed follow it.
import fs from "node:fs";
const [port, dport, outdir] = process.argv.slice(2), E = process.env, base = `http://127.0.0.1:${port}/`;
const enc = encodeURIComponent;
const routes = [
  "/", "/machines", "/machines/laptop", "/machines/studio", "/machines/work-vm", "/machines/desktop", "/machines/build-box",
  "/machines/scratch", "/machines/new-pc", "/machines/~new",
  "/folders", "/folders/k8s-backups", "/folders/old-archive", "/folders/empty-share", "/folders/new-share", "/folders/~new",
  "/storage", "/storage/box", "/storage/cloud", "/storage/new",
  "/activity", `/activity/${enc("mirror@box@" + E.MIRROR_KEY)}`, `/activity/${enc("check@cloud@" + E.CHECK_KEY)}`,
  "/restore", "/restore/laptop", `/restore/laptop/${E.LAPTOP_ID}?path=${enc(E.WORK + "/src/laptop")}`, `/restore/work-vm/${E.WV_NEW}?compare=${E.WV_PREV}`,
  `/restore/studio/${E.STUDIO_NEW}?compare=${E.STUDIO_PREV}`, "/restore/old-archive", "/restore/new-pc",
  "/settings/keep", "/settings/schedule", "/settings/alerts", "/settings/kit", "/settings/login", "/nothing-here",
].map(r => ({ route: r, name: r.replace(/^\//, "").replace(/\?.*/, "").replace(/%40/g, "_").replace(/[^A-Za-z0-9._-]/g, "_") || "overview" }));
// operated states: steps run after the page has settled; shot = viewport only (dialogs sit in the viewport)
const operated = [
  { name: "storage_new-step2", route: "/storage/new", steps: [["set", "#aLabel", "Backup disk"], ["set", "#aRepo", "/mnt/backup-disk"], ["click", "[data-act=next]"], ["wait", 1500]] },
  { name: "restore_laptop-delete-dialog", route: `/restore/laptop/${E.LAPTOP_ID}?path=${enc(E.WORK + "/src/laptop")}`, steps: [["click", "[data-act=del-file]"], ["wait", 600]], viewport: true },
  { name: "restore_laptop-delete-dialog-all", route: `/restore/laptop/${E.LAPTOP_ID}?path=${enc(E.WORK + "/src/laptop")}`, steps: [["click", "[data-act=del-file]"], ["wait", 400], ["click", "input[name=rDelScope][value=all]"], ["wait", 400]], viewport: true },
  { name: "menu-open", route: "/", steps: [["click", "#menuToggle"], ["wait", 400]], viewport: true, only: [390] },
  { name: "machines_work-vm-stale-lock-cleared", route: "/machines/work-vm", steps: [["click", "[data-act=unlock]"], ["wait", 3000]] },
];
fs.writeFileSync(outdir + "/plan.txt", [...routes.flatMap(r => [1360, 390].map(w => `${r.name}-${w}.png`)),
  ...operated.flatMap(o => (o.only || [1360, 390]).map(w => `${o.name}-${w}.png`))].join("\n") + "\n");

const targets = await (await fetch(`http://127.0.0.1:${dport}/json`)).json();
const ws = new WebSocket(targets.find(t => t.type === "page").webSocketDebuggerUrl);
await new Promise((ok, no) => { ws.onopen = ok; ws.onerror = no; });
let seq = 0, issues = [];
const waiting = new Map(), listeners = new Map();
ws.onmessage = m => {
  const d = JSON.parse(m.data);
  if (d.id && waiting.has(d.id)) { const w = waiting.get(d.id); waiting.delete(d.id); d.error ? w.no(new Error(d.error.message)) : w.ok(d.result); return; }
  (listeners.get(d.method) || []).forEach(f => f(d.params));
};
const send = (method, params = {}) => new Promise((ok, no) => { const id = ++seq; waiting.set(id, { ok, no }); ws.send(JSON.stringify({ id, method, params })); });
const on = (ev, f) => listeners.set(ev, [...(listeners.get(ev) || []), f]);
const sleep = ms => new Promise(r => setTimeout(r, ms));
const ev = async expr => { const r = await send("Runtime.evaluate", { expression: expr, returnByValue: true, awaitPromise: true }); if (r.exceptionDetails) throw new Error(r.exceptionDetails.text + " " + JSON.stringify(r.exceptionDetails.exception && r.exceptionDetails.exception.description)); return r.result.value; };
for (const d of ["Page", "Runtime", "Network", "Log"]) await send(d + ".enable");
await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-reduced-motion", value: "reduce" }] });
on("Runtime.exceptionThrown", p => issues.push("EXCEPTION " + (p.exceptionDetails.exception ? p.exceptionDetails.exception.description : p.exceptionDetails.text).split("\n")[0]));
on("Runtime.consoleAPICalled", p => { if (p.type === "error" || p.type === "warning") issues.push("CONSOLE " + p.type + " " + p.args.map(a => a.value ?? a.description).join(" ").slice(0, 200)); });
on("Log.entryAdded", p => { if (p.entry.level === "error" && !(p.entry.url || "").endsWith("/favicon.ico")) issues.push("LOG " + p.entry.text.slice(0, 160) + " " + (p.entry.url || "")); });
const urls = new Map();
on("Network.requestWillBeSent", p => urls.set(p.requestId, p.request.url));
on("Network.responseReceived", p => { if (p.response.status >= 400 && !p.response.url.endsWith("/favicon.ico")) issues.push(`HTTP ${p.response.status} ${p.response.url.replace(base, "/")}`); });
on("Network.loadingFailed", p => { if (!p.canceled) issues.push("REQUEST FAILED " + (urls.get(p.requestId) || "").replace(base, "/") + " " + p.errorText); });

const BANNED = [["hot", /\bhot\b/i], ["cold", /\bcold\b/i], ["mirror", /\bmirror(s|ing|ed)?\b/i], ["anomaly", /\banomal/i], ["mass deletion", /mass[- ]deletion/i],
  ["vanished", /vanish/i], ["held/hold", /\b(held|hold|holds|holding)\b/i], ["pin", /\bpin(ned)?\b/i], ["stale", /\bstale\b/i], ["snapshot", /\bsnapshots?\b/i],
  ["prune", /\bprun(e|ed|ing)\b/i], ["retention", /\bretention\b/i], ["forget", /\bforget\b/i], ["verify", /\bverif(y|ied|ication)\b/i],
  ["fire drill", /fire[- ]drill/i], ["restore check", /restore check/i], ["purge", /\bpurg(e|ed|ing)\b/i], ["routing", /\brouting\b/i],
  ["managed", /\bmanaged\b/i], ["packs", /\bpacks?\b/i], ["tag", /\btags?\b/i], ["check (alone)", /\b(the|a|last|next|weekly|nightly|daily)\s+check\b/i]];
// visible text outside code spans, plus placeholders, titles and aria labels
const VISIBLE = `(() => {
  const out = [], skip = e => e.closest(".mono, code, pre, .log, script, style");
  const w = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  for (let n; (n = w.nextNode());) {
    const e = n.parentElement;
    if (!e || skip(e) || !(e.offsetParent || getComputedStyle(e).position === "fixed")) continue;
    const t = n.textContent.trim(); if (t) out.push(t);
  }
  document.querySelectorAll("[placeholder],[title],[aria-label]").forEach(e => { if (!skip(e)) ["placeholder", "title", "aria-label"].forEach(a => { const v = e.getAttribute(a); if (v) out.push(v); }); });
  return out;
})()`;
const WIDE = `(() => {
  const iw = innerWidth, out = [];
  const scrolls = e => { for (let p = e.parentElement; p && p !== document.body; p = p.parentElement) { const o = getComputedStyle(p).overflowX; if (o === "auto" || o === "scroll" || o === "hidden") return true; } return false; };
  document.querySelectorAll("body *").forEach(e => { const r = e.getBoundingClientRect(); if (r.width && r.right > iw + 1 && !scrolls(e)) out.push(e.tagName.toLowerCase() + (e.className && e.className.baseVal === undefined ? "." + String(e.className).trim().split(/\\s+/).join(".") : "") + " right=" + Math.round(r.right) + " " + (e.textContent || "").trim().slice(0, 40)); });
  return out.slice(0, 6);
})()`;
// clipped text: an element whose text is cut off without an ellipsis (scrollWidth over clientWidth with overflow hidden and no text-overflow)
const CLIPPED = `(() => [...document.querySelectorAll("body *")].filter(e => { const s = getComputedStyle(e); return e.clientWidth > 0 && e.scrollWidth > e.clientWidth + 1 && s.overflowX === "hidden" && s.textOverflow !== "ellipsis" && e.children.length === 0 && e.textContent.trim(); }).slice(0, 5).map(e => e.tagName.toLowerCase() + "." + String(e.className).trim() + " " + e.textContent.trim().slice(0, 40)))()`;

async function settle() {
  let good = 0;
  for (let i = 0; i < 100 && good < 3; i++) {
    const busy = await ev(`!document.body || /Loading…|Loading this|Measuring|Checking the folders|not measured yet/.test(document.body.innerText)`);
    good = busy ? 0 : good + 1;
    await sleep(busy ? 300 : 250);
  }
  await sleep(500);
  return good >= 3;
}
async function open(route, width) {
  await send("Emulation.setDeviceMetricsOverride", { width, height: 900, deviceScaleFactor: 1, mobile: false });
  await send("Page.navigate", { url: "about:blank" }); await sleep(250);
  issues = [];
  const loaded = new Promise(r => { on("Page.loadEventFired", () => r()); setTimeout(r, 8000); });
  await send("Page.navigate", { url: base + "#" + route });
  await loaded; await sleep(200);
  return settle();
}
async function step([kind, a, b]) {
  if (kind === "wait") return sleep(a);
  if (kind === "click") return ev(`(() => { const e = document.querySelector(${JSON.stringify(a)}); if (!e) throw new Error("no element " + ${JSON.stringify(a)}); e.click(); return true; })()`);
  if (kind === "set") return ev(`(() => { const e = document.querySelector(${JSON.stringify(a)}); if (!e) throw new Error("no element " + ${JSON.stringify(a)}); e.value = ${JSON.stringify(b)}; e.dispatchEvent(new Event("input", { bubbles: true })); e.dispatchEvent(new Event("change", { bubbles: true })); return true; })()`);
}
const lines = [];
async function shoot(name, route, width, steps, viewport) {
  const file = `${name}-${width}.png`;
  let line = `${file.padEnd(52)} `;
  try {
    const settled = await open(route, width);
    for (const s of steps || []) await step(s);
    if (steps && steps.length) await settle();
    let h = 900;
    if (!viewport) {
      h = await ev(`Math.max(document.documentElement.scrollHeight, document.body.scrollHeight)`);
      h = Math.min(Math.max(h, 600), 12000);
      await send("Emulation.setDeviceMetricsOverride", { width, height: h, deviceScaleFactor: 1, mobile: false });
      await sleep(400);
      h = Math.min(Math.max(await ev(`Math.max(document.documentElement.scrollHeight, document.body.scrollHeight)`), 600), 12000);
      await send("Emulation.setDeviceMetricsOverride", { width, height: h, deviceScaleFactor: 1, mobile: false });
      await sleep(300);
    }
    const shot = await send("Page.captureScreenshot", { format: "png" });
    fs.writeFileSync(`${outdir}/${file}`, Buffer.from(shot.data, "base64"));
    const probs = [];
    if (!settled) probs.push("STILL LOADING after 30 s");
    const sw = await ev(`document.documentElement.scrollWidth`);
    if (sw > width + 1) probs.push(`SIDEWAYS SCROLL: page is ${sw}px wide at ${width}; wide: ` + (await ev(WIDE)).join(" | "));
    const clipped = await ev(CLIPPED); if (clipped.length) probs.push("CLIPPED TEXT: " + clipped.join(" | "));
    const visible = (await ev(VISIBLE)).join(" · ");
    for (const [label, re] of BANNED) { const m = re.exec(visible); if (m) probs.push(`TERM "${label}": …${visible.slice(Math.max(0, m.index - 40), m.index + 50)}…`); }
    probs.push(...[...new Set(issues)]);
    line += `${width}x${h} ${probs.length ? "\n    " + probs.join("\n    ") : "ok"}`;
  } catch (e) { line += "FAILED " + e.message; }
  console.log(line); lines.push(line);
}
for (const r of routes) for (const w of [1360, 390]) await shoot(r.name, r.route, w);
for (const o of operated) for (const w of o.only || [1360, 390]) await shoot(o.name, o.route, w, o.steps, o.viewport);
ws.close();
JS
node "$work/shoot.mjs" "$port" "$dport" "$out" | tee "$out/report.txt"

# every picture must exist and not be tiny
missing=0
while read -r f; do
  s=$(stat -c %s "$out/$f" 2>/dev/null || echo 0)
  if [ "$s" -lt 8000 ]; then echo "MISSING OR TINY ($s bytes): $f" >&2; missing=$((missing + 1)); fi
done < "$out/plan.txt"
echo
echo "A job that waits for another is not in the pictures: it needs a real long job that holds the job lock."
echo "output directory: $out"
echo "scratch data, hoardd.log and browser.log: $work"
ls -l "$out" | sed -n '2,$p'
if [ "$missing" -gt 0 ]; then echo "$missing picture(s) missing or too small" >&2; exit 1; fi
echo "$(grep -c . "$out/plan.txt") pictures"
cd "$repo_dir"
