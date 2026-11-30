# hoard

A small, self-hosted **central backup system** that fixes the things IDrive's
Linux client gets wrong: no API, no dashboard, silent failure, and no way to see
or clean up what you've backed up. hoard is two tiny Go binaries — a **server**
that lives next to your storage and an **agent** that runs on each machine — both
with an embedded web UI, sitting in front of [restic](https://restic.net) and
[IDrive e2](https://www.idrive.com/e2/) (S3-compatible object storage).

Machines back up to the server; the server consolidates everything into a local
(**hot**) repository, mirrors it to one or more labelled **offsite storages** (S3, e.g.
IDrive e2, or SFTP) on a schedule, verifies integrity **and that backups actually restore**, enforces retention,
lets you **browse, restore, and clean up** what's stored, and **alerts you — by
webhook or email — the moment a client goes stale or a job fails** — so a backup
can never quietly rot for months.

<img alt="Server dashboard: the Overview" src="docs/images/hoard-server-dashboard.png">

> The server dashboard is dark. The agent's GUI has a 🌙/☀️ toggle; its screenshots follow your GitHub theme.

> **Why not just use the IDrive client?** Classic IDrive personal backup has no
> public API — the only interface is their proprietary Perl/Python `.bin`, the
> fragile, un-automatable thing this replaces. IDrive **e2** exposes a standard
> S3 endpoint, so we drive it with restic (encryption, dedup, and `restic check`
> integrity verification) instead of reverse-engineering a proprietary protocol
> whose server side can change without notice.

## Architecture

```
  ┌─ hoard-agent (desktop) ─┐        ┌───────────── hoard server (TrueNAS app) ─────────────┐
  │  web GUI: pick paths,   │        │  rest-server  →  HOT repo on pool (/data/hot)         │
  │  schedule, browse,      │─push──▶│        │                                              │
  │  live progress          │        │   hoardd:  API + dashboard + scheduler + browser      │
  └─────────────────────────┘        │        │                                              │
  ┌─ hoard-agent (laptop) ──┐        │        └── restic copy ─▶  OFFSITE storages (S3 / SFTP) │
  │  … or plain restic      │─push──▶│                                                       │
  └─────────────────────────┘        └───────────────────────────────────────────────────────┘
```

- **Hot repo** — a restic repository on your NAS pool. `rest-server` (bundled)
  gives clients an HTTP push target: `rest:http://server:8000/hot`.
- **Offsite storages** — a list of labelled, independent restic repos (an S3
  bucket, an SFTP box, a folder…), each with its own password and limits. The
  server runs `restic copy` hot→storage on a schedule for every storage a host is
  routed to; each repo is separately `restic check`-able, giving you verifiable
  tiers (a 3-2-1-shaped setup). A host without a choice of its own follows the defaults: it
  goes to every storage ticked "Use for every client that follows the defaults"; the **Where it goes** card on the machine's page picks
  other storages for that host, or none (then it exists only on the server).
- **Server (`hoardd`)** — serves the API + dashboard, runs the scheduler
  (offsite copy / integrity check / removal of old backups / freshness), Restore files, and alerts.
- **Agent (`hoard-agent`)** — per-machine web GUI to choose what to back up, run
  backups (with live progress), and browse/restore/clean up this machine's
  backups. Delegates deletions to the server (the only side that can reach the offsite storages).

## Components

| Part | What it is |
|------|------------|
| `hoardd` | Server binary: API, dashboard, scheduler, backup browser, alerts. |
| `hoard-agent` | Client binary: web GUI to select paths, back up, and browse/clean up. |
| `rest-server` | Upstream restic REST server; the client push target. Bundled in the server image. |
| `restic` | The backup engine. Bundled; also what the agent shells out to. |

## Features

- **Two web dashboards** — a server dashboard with a page per job (an Overview
  that draws where every backup goes, a page per machine, folder set and storage,
  Activity with the live run and what waits, Restore files, Settings in five short
  pages) and a per-machine agent GUI. No config files to hand-edit for day-to-day
  use.
- **A status bar on every page** — says what runs now (with progress and time
  left), what waits for it, or when the next job runs; it links to Activity.
- **Restore, not just download** — restore a whole snapshot, a chosen folder, or a
  single file to a destination you pick (or in place), with the same live progress
  + terminal feed as a backup. Getting data *back* is the whole point.
- **Verified restores ("fire drill")** — on a schedule the server restores a
  *sampled* file, hashes it, and confirms the bytes actually come back; a headline
  badge shows how long ago that last succeeded. `restic check` proves structure —
  this proves recovery.
- **Recovery kit** — one-click download of a plain-text file with your repo URLs,
  passwords, and copy-paste `restic restore` commands, so you can recover with
  stock restic even if hoard is gone. A first-run gate nudges you to save it.
- **Live running-backup view** — progress bar, files/bytes, elapsed, ETA, and a
  terminal feed of every file as it's processed, **aggregated across all clients**
  on the server.
- **Live server jobs + Stop** — the offsite copy, integrity check, removal of old
  backups and the server's own folder backups show progress, elapsed, time left,
  the files being read and a Stop button (a stopped copy is safe — restic copy is
  resumable); a job that has to wait for another is listed and can be skipped for
  the night.
- **Pause, resume, cancel** any running client backup from the agent *or* the
  server, even though agents bind localhost-only (control rides the client's
  status reports back to it).
- **Graphical folder picker** — choose what to back up by browsing or by pasting
  paths (each pasted path is checked on the server).
- **Restore files** — machine or folder set → backup → file tree → download,
  restore, or delete; **compare** any backup with the one before to see exactly
  what changed.
- **Delete that actually frees space** — remove a file from one backup or from
  **all backups** (an explicit choice, never the default), across this server *and*
  every offsite storage, with a type-to-confirm guard — and a
  **keep-rules preview** that dry-runs exactly which backups the rules would remove
  before you save them. Since 0.37 the server refuses an agent's delete when the agent is older than 0.37, so such an agent cannot delete from its own page until it is updated (nothing is deleted); deletes and restores answer "a job is already running" instead of starting silently.
- **Staleness & failure alerts** — webhook **or email (SMTP)**, when a client goes
  stale *or* its backups fail N times in a row (configurable threshold), plus a
  manual retry.
- **Bandwidth caps** — throttle transfer speed (KiB/s) on both the agent's push and
  the server's offsite mirror, so a first sync doesn't saturate your uplink.
- **Storage forecast** — projects where your repo size is heading from its recent
  growth trend ("~58 GiB by Oct 29").
- **Savings & freshness at a glance** — "120 GB logical → 78 GB stored, 35% saved",
  and per-client green/amber/red freshness chips.
- **One-command client enrollment** — the server mints a short-lived, single-use
  token; `hoard-agent -enroll <token> -enroll-server <url>` auto-configures a new
  machine (repo URL + password), no hand-managed secrets.
- **Desktop notifications** — the agent pops a native toast when a backup completes
  or fails, so you don't have to open the GUI.
- **The server's own folders** — pick folders of the machine hoard runs on in the
  dashboard and back each set up on its own schedule straight to offsite storage,
  without a local copy. Each set shows, alerts and can be browsed like a client.
- **Scheduled mirror / retention / integrity check** — nightly offsite copy,
  `restic forget --prune`, and periodic `restic check` with data re-reads.

## Restore files

Open **Restore files**, pick a machine or a folder set, then a backup, and walk
its files. Download any file, **restore** a file/folder/whole backup to a chosen
destination, **compare** a backup with the one before it, or delete a file — from
just that backup, or from **all backups** to reclaim the space for good.

<img alt="Restore files" src="docs/images/hoard-server-browser.png">

Because your data lives in two repos, deleting "from all backups" runs
`restic rewrite --exclude` + `prune` on the hot repo **and** every offsite storage — otherwise
the next mirror would copy the file straight back, or an offsite copy would keep holding it.
The dialog asks "From this backup only" or "From ALL backups of the machine" (nothing
is preselected for the second by accident: the API refuses a delete that names neither a
backup nor `all`), and the irreversible option makes you type the file name to confirm.

## The agent

Each machine runs `hoard-agent`, a local web GUI (default `http://127.0.0.1:7420`).
Pick folders with the browser, set a daily time (`21:00`) or an interval (`1h`; a
run missed while the machine was asleep or off starts as soon as it is back), hit **Back up now**, and watch
live progress. The same file browser is here too, scoped to this machine — and
its deletes are delegated to the server so they hit the offsite storages as well.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/hoard-agent-dashboard-dark.png">
  <img alt="Agent dashboard" src="docs/images/hoard-agent-dashboard-light.png">
</picture>

### From the terminal

`hoard` operates the same agent from a shell, which is handy on a headless machine
where the web page would need an SSH tunnel. It only talks to the running agent's
local API (`--agent URL`, or `$HOARD_AGENT`, default `http://127.0.0.1:7420`), so
the page, the command line and the terminal UI never disagree or start two backups.

```sh
hoard                       # full-screen terminal UI: Home, Folders, Restore, Settings
hoard status                # last backup, next run, running job, problems
hoard backup                # start a backup and watch it; Ctrl-C stops watching, not the backup
hoard pause | resume | stop
hoard folders               # what is backed up, and the skip rules
hoard add ~/Photos          # remove PATH, exclude PATTERN, include PATTERN work the same way
hoard schedule 21:00        # or: hoard schedule off
hoard versions              # the backups of this machine
hoard ls ~/Documents --at 2026-11-20
hoard find report.pdf
hoard restore ~/Documents/report.pdf             # next to the original, nothing overwritten
hoard restore ~/notes --at 845ca736 --to /tmp/r  # or --inplace (asks for OVERWRITE)
```

Every command takes `--json` and then prints one JSON document. Exit codes: 0 ok,
1 failed, 2 usage, 3 the agent is not running (`systemctl --user start hoard-agent`).
Settings the server's dashboard decides are refused with the same sentence the page
shows. Deleting backups is only in the terminal UI (Restore tab, `D`, then type
`DELETE`), never in the command line, so no script can delete a backup. The Home
Manager module installs `hoard` next to the agent.

## Watching & controlling live backups

While a backup runs, the agent shows a live panel: progress with a real elapsed
time and ETA, **pause / resume / cancel** controls, and a terminal-style feed of
every file being processed (colour-coded new / changed / unchanged).

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/hoard-running-agent-dark.png">
  <img alt="Agent running a backup" src="docs/images/hoard-running-agent-light.png">
</picture>

The server's **Activity** page rolls this up for the whole fleet — one panel per
machine currently backing up, each with the same live feed and controls. Pause or
stop a remote machine's backup right from here. Since agents bind localhost-only,
control travels back on the status reports each agent already sends the server
every second. The status bar above every page says what runs now (with progress
and time left), what waits for it, or when the next job runs.

The server's **own** jobs get the same visibility: start an offsite copy or an
integrity check and you get a live progress bar, elapsed time, time left, the files
being read and a Stop button — no more staring at a bare spinner wondering whether
a 30 GB offsite copy is halfway done or stuck. A scheduled job that finds another
one running **waits** instead of being skipped; while it waits it is listed under
Activity (with when it was due) and in the status bar, and **Skip tonight** takes
it off the list. A job that is already waiting is not queued twice.

<img alt="Activity: a backup running" src="docs/images/hoard-running-server.png">

## Quick start — server (Docker / TrueNAS)

1. **Create an offsite bucket** (for example on IDrive e2) and an access key. Note
   the S3 endpoint, e.g. `s3:https://s3.<region>.idrivee2.com/<bucket>`. More
   storages can be added later in the dashboard (Storage → Add an offsite storage).

2. **Write `config.json`** (see `config.example.json`). Keep secrets out of the
   file and pass them as env vars instead.

3. **Run it** (compose shown; on TrueNAS use the *Custom App* form / *Install via YAML*):

   ```yaml
   services:
     hoard:
       image: ghcr.io/nauski/hoard:0.28   # published per release; or build: .
       restart: unless-stopped
       ports:
         - "8080:8080"                 # dashboard + API
         - "8000:8000"                 # restic push target for clients
       volumes:
         - /mnt/pool/backups/hoard:/data
       environment:
         HOARD_HOT_PASSWORD: "your-hot-repo-password"
         HOARD_COLD_REPOSITORY: "s3:https://s3.<region>.idrivee2.com/your-bucket"
         HOARD_COLD_PASSWORD: "your-cold-repo-password"
         HOARD_COLD_S3_ACCESS_KEY_ID: "e2-access-key-id"
         HOARD_COLD_S3_SECRET_ACCESS_KEY: "e2-secret-key"
         HOARD_ALERT_WEBHOOK_URL: "https://ntfy.sh/your-topic"
   ```

   Mount your `config.json` at `/data/hoard.json` (or rely on env + defaults).

   `HOARD_COLD_*` only **seed the first offsite storage on a new install**; after
   that the storages live in the config file and the dashboard.

   **SFTP instead of S3** (for example a Hetzner Storage Box): set the storage's
   repository to `sftp://USER@HOST:23/hoard`, leave the S3 keys empty, and put
   an SSH key (`id_ed25519`) and `known_hosts` in `<data>/ssh`. The container
   links that folder to `/root/.ssh` at start.

4. **Initialize the repos once** (creates the hot repo and every offsite storage if missing):

   ```sh
   docker exec -it hoard hoardd -config /data/hoard.json -init
   ```

5. **Open the dashboard** at `http://server:8080`.

## Backing up the server's own folders

A NAS usually holds data that has no client of its own: database dumps, VM
backups, a Kubernetes backup bucket, old archives. hoard can send such folders
offsite directly. A local ("hot") copy would only duplicate data that already
sits on the same disks, so there is none: restic reads the folders and uploads
straight to the offsite storages you tick.

**1. Give hoard access to the folders.** Set `HOARD_SOURCE_ROOT` and mount the
folders below it, read-only:

```yaml
    volumes:
      - /mnt/pool/backups/hoard:/data
      - /mnt/Slow/Temp:/sources/Slow/Temp:ro
      - /mnt/Slow/S3/velero-backups:/sources/Slow/S3/velero-backups:ro
    environment:
      HOARD_SOURCE_ROOT: /sources
```

On TrueNAS add one read-only host-path mount per dataset under `/sources` in
the app's storage settings and add the environment variable; the existing
`/data` mount stays as it is. On a bare-metal install the root may be `/`.

`HOARD_SOURCE_ROOT` can only be set in the environment, never in the
dashboard, because it is a security boundary: **whoever can log in to the
dashboard can read every file below it** (browse a backup, download a file).
Set a dashboard password. Paths are checked after resolving symlinks, so a link
that leads out of the root is refused. Without the variable the Server
folders page says "No source root is configured" and no folder set can be saved.

**2. Define folder sets** under **Server folders**: a name, the folders (ticked
in a browser of the source root, or pasted as paths, one per line — each is
checked on the server), exclude patterns, a time of day (empty = only "Back up
now") and the offsite storages. Sets with
different schedules are simply different sets. In the config file this is
`server_folders` (see `config.example.json`).

**How a set behaves**

- It is a host of its own: its name is the snapshot host (`restic backup
  --host <name>`), so `retention.hosts`, `schedule.stale_after_hosts` and
  `anomaly.hosts` take that name, and it has its own page under Server
  folders and a node on the Overview. The name cannot be changed later (remove the set and add a new one)
  and must differ from every client. A client that backs up under a set's
  name anyway (possible in the shared repository) is not mirrored offsite and
  is alerted at every mirror until one of the two is renamed.
- Each storage gets its own backup run (job `server-backup:<name>`, one result
  per storage). A storage that fails is reported and the others still run.
  Failure alerts follow `alert.on_failure` / `alert.failure_threshold` per set
  and storage.
- A run waits for a running mirror, check or other job instead of being skipped;
  while it waits it is listed under Activity and in the status bar and can be
  skipped for that night. A set that is already waiting is not queued twice.
  The same holds the other way: a timed mirror, integrity check or restore
  fire-drill that finds a job running waits its turn on the same list, and
  waiting jobs run in the order they were due. Nothing is recorded while it
  waits; only if it is still waiting at its next time is that run recorded as
  failed ("did not run: waited since …") and alerted.
- Files that cannot be read are a warning with their count, not a failure. A
  selected folder that is missing, or that is a symbolic link (restic would
  store the link alone; select the folder it points to), fails the run before
  anything is written. A folder that is present but empty, such as the
  mountpoint of a dataset that is not mounted, fails the run because nothing
  was backed up ("no files found under the selected folders"). A folder set
  whose folders contain only symbolic links or special files counts as having
  no files, so its run fails and its empty backup is removed. hoard removes
  the empty backup that run wrote to the storage, so it does not count against
  the keep rules, and the result says so. If it cannot be removed, the result
  says that it was left in the repository and why; it is then not counted as a
  backup, and the mass-deletion check, where it is on, holds the backup before
  it. Both causes are alerted on the first failure, without waiting for
  `alert.failure_threshold`, and not again while the cause stays the same.
- No filesystem snapshot is taken: files are read as they are while they may
  be changing. Do not point a set at live database files; back up dumps.
- hoard leaves out its own data (the hot repositories and the directory of its
  state file) when they lie under a selected folder. It compares paths, so in
  a container it cannot see that a folder under `/sources` is the same
  directory as `/data`: if you mount the dataset that holds hoard's data under
  `/sources`, add that folder as an exclude yourself.
- Retention runs with the nightly mirror, also on a storage that receives
  nothing but folder sets, so such a storage needs `schedule.mirror` set too:
  without a mirror time nothing ever expires there. A set's snapshots are
  grouped by host only, so changing its folder list does not start a second
  series that never expires.
  Removing a set from hoard deletes nothing at the storage.
- Versions can be browsed, single files downloaded, and paths or whole
  versions deleted on **Restore files**. Browse, download, compare, "release"
  and delete only accept a version that belongs to that set; a
  version id of another host is refused, and a shortened version id must match
  exactly one version of the set. Deleting one version acts on the storage
  the versions are shown from (the first ticked storage that has any); "all
  versions" of a path is removed on every storage. A set on several
  storages is checked for disappeared files on each of them; while such a
  warning from another storage is open, Restore files shows the set's versions on
  that storage, so "See what disappeared" and "release" reach the kept earlier backup. Release
  it before you dismiss the warning. Restoring a whole set is done with
  restic and the recovery kit, which lists each storage's folder sets.

**Adopting a repository that already holds your data.** A storage whose restic
repository already exists (for example one filled by a script) can be added as
it is: *Test* passes and *Initialize* reports "already initialised" without
touching it. Clients can be mirrored into it too; it keeps its own chunker
parameters, which only means mirrored data deduplicates less against the hot
repository. Name a folder set after the host of the existing snapshots and its
first run uses the newest of them as parent: restic then reads every file once
(the paths differ, so expect many hours for terabytes; the Actions block shows
percent, files and an ETA) and uploads almost nothing. If the new set covers
far fewer files than that old snapshot, the mass-deletion check flags the
first run and holds the old snapshot until you release it in the browser.
Once the repository is a hoard storage, hoard's retention applies to every
host in it at the next mirror, not only to the hosts hoard writes: snapshots
of other hosts that the script left there expire by the default policy unless
`retention.hosts` says otherwise. Set the policy before adding the storage.

## Quick start — client

**Option A: the agent (recommended).** Run `hoard-agent`, point it at the server,
and use the GUI. On NixOS, this repo ships a home-manager module:

```nix
# flake inputs: hoard.url = "git+ssh://…/hoard.git";  (or github:…)
# home.nix imports: inputs.hoard.homeManagerModules.hoard-agent
services.hoard-agent = {
  enable = true;
  repository   = "rest:http://server:8000/hot";
  passwordFile = "/run/secrets/hoard_hot_password";  # from sops-nix / agenix
};
```

The GUI opens at `http://127.0.0.1:7420`; the server URL and password are pinned
declaratively, while paths/excludes/schedule live in the GUI.

> **One-command enrollment (no sops dance).** On the server dashboard, click
> **Generate enrollment token**, then on the new machine run the command it shows:
> `hoard-agent -enroll <token> -enroll-server http://server:8080`. The agent
> redeems the single-use, 15-minute token, writes its repo URL + password, and is
> ready to back up — handy for a quick or non-declarative host. (Convenience on a
> trusted LAN, not an auth boundary — see the security note.)

**Option B: plain restic.** The agent is optional — any restic works:

```sh
export RESTIC_REPOSITORY="rest:http://server:8000/hot"
export RESTIC_PASSWORD="your-hot-repo-password"
restic backup /home/me --host "$(hostname)"
```

**Prebuilt binaries.** Each release on GitHub carries a tarball per
architecture with the static `hoard-agent` and `hoardd` binaries and the systemd
units (restic itself is not included; install 0.17 or newer):

```sh
v=0.28; arch=amd64        # or arm64
curl -fsSL "https://github.com/nauski/hoard/releases/download/v$v/hoard_${v}_linux_${arch}.tar.gz" | tar -xz
sudo install "hoard_${v}_linux_${arch}/hoard-agent" /usr/local/bin/
```

To cut a release: bump `internal/version/VERSION`, commit, then
`git tag v$(cat internal/version/VERSION) && git push origin main --tags`.

**Option C: headless server (systemd timer).** On a machine with no desktop,
enroll once, list what to back up, and let a timer run one-shot backups. They
report to the server like the GUI agent, so live progress, pause and cancel
work from the dashboard.

```sh
hoard-agent -enroll <token> -enroll-server http://server:8080
$EDITOR ~/.config/hoard-agent/config.json     # set "paths" (and "excludes")
hoard-agent backup                            # first run, by hand
mkdir -p ~/.config/systemd/user && cp hoard_*/systemd/hoard-agent-backup.* ~/.config/systemd/user/   # from the release tarball
systemctl --user daemon-reload
systemctl --user enable --now hoard-agent-backup.timer
sudo loginctl enable-linger "$USER"
```

Also from the shell, using the same saved config:

```sh
hoard-agent backup -pin "before worktree cleanup"   # keep this snapshot past retention
hoard-agent find wt-perf                            # which backups have it, when it vanished
hoard-agent restore -path ~/non-work/wt-perf        # newest backup that has it -> wt-perf.restored-<time>
hoard-agent restore -path ~/notes.md -before "2026-11-14 14:00" -to /tmp/out
```

`find` matches file names (`wt-perf`, `*.jsonl`) across every backup of this
host, so it can take minutes on a large home. `restore` never writes over the
original unless you pass `-inplace`.

**Excludes and resource caps (agent `config.json`).** These are file-only
settings; saving in the GUI keeps them.

```json
{
  "exclude_files": ["/home/me/.config/backup-ignore.txt"],
  "exclude_caches": true,
  "exclude_if_present": [".nobackup"],
  "exclude_larger_than": "1G",
  "nice": 19,
  "ionice_class": "idle",
  "read_concurrency": 1,
  "no_scan": true
}
```

- An exclude file holds one restic pattern per line. A bare name (`node_modules`)
  matches at any depth; a leading `/` anchors at the filesystem root, not at the
  backup path (unlike gitignore); `!` re-includes, e.g. `node_modules` then
  `!/home/me/.claude/plugins/**/node_modules`.
- `hoard-agent backup -dry-run` prints how many files and bytes a backup would
  include after excludes, without writing anything. Run it before a first large
  backup.
- `nice` / `ionice_class` (`idle` or `best-effort`) lower the backup's priority;
  they matter in daemon mode (the timer unit already sets both). `no_scan` skips
  the pre-scan, saving one walk of the tree per run; progress then has no
  percentage.
- Each run's log line and GUI entry include wall time and restic's peak memory.

**restic version on the client.** Backups work with an old distro-packaged
restic, but restoring from the agent needs restic 0.17 or newer (the agent warns
at start if it is older). The mass-deletion alert does not depend on the client's
version: when a snapshot lacks the size summary that 0.17+ clients embed, the
server measures it with its own restic.

`hoard-agent backup` exits 0 when a snapshot was saved, including when some
files could not be read because they were changing (restic exit code 3; the
count is in the log line and the files are listed in the GUI), and 1 on failure.

Any way you choose, hoard handles everything downstream (offsite mirror, retention,
verification) and shows each host's freshness on the dashboard. If a host stops
checking in past `stale_after`, you get an alert.

> The bundled rest-server starts with `--no-auth` for a trusted LAN, and the
> dashboards/APIs are unauthenticated too. Anyone who can reach these ports can
> browse and **delete** backups — keep them on your LAN, or put auth in front
> before exposing them. See the security note below.

## Configuration

All fields are in `config.example.json`. Highlights:

- `schedule.mirror` / `schedule.check` — `"HH:MM"` local times (empty = disabled).
- `schedule.check_weekday` — `0`–`6` (Sun–Sat) to make the integrity check weekly.
- `schedule.verify` — `"HH:MM"` for the restore fire-drill (empty = disabled).
- `schedule.stale_after` — e.g. `"26h"`; a client with no newer snapshot is flagged
  and (if `alert.on_stale`) triggers a one-shot alert on the transition to stale.
- `schedule.stale_after_hosts` — per-host overrides, e.g. `{"hourly-vm": "3h"}`.
- `retention.keep_*` — `keep_last/hourly/daily/weekly/monthly/yearly` and
  `keep_within` (`"48h"`, `"7d"`), passed to `restic forget` host by host, then one
  `prune`. The dashboard's **retention preview** dry-runs the effect before you save.
- `retention.hosts` — per-host policies that replace the default for the named
  hosts, e.g. `{"hourly-vm": {"keep_within": "48h", "keep_daily": 14}}`.
- `retention.apply_to_hot` — off by default: retention then runs only on the
  offsite repo and the hot repo keeps every snapshot. Turn it on to also apply
  retention to the hot repo before each mirror; the first run after that removes
  whatever old snapshots have accumulated there (preview shows them first). With
  it off, snapshots the offsite repo has forgotten but hot still holds are copied
  again at the next mirror, so turn it on if you want offsite retention to stick.
- `offsite` — the list of offsite storages: `id` (set once from the label, never
  changed), `label`, `default` (receives hosts without a routing entry),
  `repository`, `password`, `s3_access_key_id`, `s3_secret_access_key`,
  `limit_upload_kibps` / `limit_download_kibps` (transfer caps in KiB/s for that
  storage's mirror, `0` = unlimited; each agent has the same knobs for its push),
  `capacity_gb` (optional size of the storage in GB, for the dashboard's usage
  bar and forecast).
- `routing` — per host, the storage ids it is copied to, e.g. `{"lab": []}` keeps
  `lab` hot-only. A host without an entry goes to every `default` storage. Snapshots
  copied before a storage was unticked stay there until retention or a delete
  removes them. An old `cold` / `mirror.exclude_hosts` config is migrated into this
  shape on first start and not written back.
- `server_folders` — folder sets of the server itself, each backed up straight to
  offsite storage: `name` (lowercase `a-z0-9-`, the snapshot host, never changed),
  `paths` (existing folders under `HOARD_SOURCE_ROOT`), `excludes` (restic
  patterns), `schedule` (`"HH:MM"`, empty = only manual) and `storages` (ids from
  `offsite`; empty = the set is off). A storage that is removed is dropped from
  every set. See [Backing up the server's own folders](#backing-up-the-servers-own-folders).
- `anomaly.files` / `anomaly.percent` — mass-deletion alert (defaults `10000` /
  `50`, `0` = off). When a host's newest backup has that many fewer files than the
  one before it (or that share of them), hoard alerts, flags the client on the
  dashboard, and tags the previous snapshot `hold`. When keeping the earlier backup
  fails (for example on a stale lock left by a crashed job), the dashboard shows why
  and offers to clear the lock (`restic unlock`, which removes only stale locks).
  Snapshots tagged `hold` or
  `pin` (from "Back up and pin" / `hoard-agent backup -pin`) are kept by every
  retention policy until released in the browser. `anomaly.hosts` sets
  thresholds per host, e.g. `{"hourly-vm": {"files": 2000, "percent": 50}}` when
  one deleted project there is only a few thousand files out of a million; each
  alert holds one more snapshot until you release it, so a low threshold on a
  host with routine large deletions means regular alerts and holds. Tagging gives a snapshot a new
  ID, so a held snapshot of a mirrored host is copied offsite once more.
- `alert.webhook_url` — a JSON POST target. The payload carries `title`, `content`,
  and `text` keys, covering ntfy, Discord-compatible relays, and most others.
- `alert.on_failure` / `alert.failure_threshold` — also alert when a client's
  backups fail this many times in a row.
- `smtp.host` / `port` / `username` / `from` / `to` — email alert channel alongside
  the webhook (the SMTP password is write-only: set via env or the GUI, never read
  back).

Secrets can always be supplied by env (`HOARD_*` for the server, `HOARD_AGENT_*`
for the agent), which takes precedence over the file. Repo passwords and the SMTP
password are **write-only** in the dashboards — the API returns only whether each
is set, never the value.

## HTTP API

**Server (`hoardd`)**

| Method + path | Purpose |
|---|---|
| `GET /api/status` | Running job + **live server-job view** (progress/tail), per-client freshness, verify badge, last result per job, the waiting jobs and the next scheduled job. |
| `GET /api/stats` | Repo sizes — logical vs stored (dedup/compression savings). |
| `GET /api/forecast` | Projected repo-size growth from recorded samples. |
| `GET /api/snapshots?host=` | Live `restic snapshots` from the hot repo; for a folder set of the server (`host`), its versions from its offsite storage. |
| `GET /api/find?host=&q=` | Search one host's backups by file name; per match, the last version that has it and when it vanished. |
| `POST /api/untag` | Remove the `pin` or `hold` tag from a snapshot (`{id, tag}`). |
| `POST /api/anomaly/dismiss` | Clear a client's mass-deletion flag (`{host}`). |
| `GET /api/history` | Recent job results (mirror/check/prune/purge/…). |
| `GET /api/ls?id=&path=` | List one directory level inside a snapshot. |
| `GET /api/diff?id=&parent=` | What changed between a version and the previous. |
| `GET /api/download?id=&path=` | Stream a file from a snapshot. |
| `GET /api/server/check?path=` | Whether a path can be a folder of a folder set (same errors as saving). |
| `GET /api/server/browse?dir=` | Sub-directories of a folder under `HOARD_SOURCE_ROOT`, for the folder picker (names only, no files). |
| `GET /api/recovery-kit` | Download the plain-text recovery kit. |
| `POST /api/restore` | Restore a snapshot / path to a destination. |
| `POST /api/actions/mirror` · `check` · `server-backup?name=` | Trigger a mirror, an integrity check or a server folder set now (202, or 409 if busy). |
| `POST /api/actions/cancel` | Cancel the running server job (409 if idle). |
| `POST /api/actions/skip` | Take a waiting job (server backup, timed mirror, check or test restore) off the waiting list for this time (`{job}`; 404 when it is not waiting). |
| `POST /api/clients/unlock` | Remove stale locks from a host's repository: its repository on this server, or each storage of a folder set (`{host}`). |
| `POST /api/purge` | Remove a path from one version (`version`) or, only when asked explicitly with `all: true`, from every version of a `host` (required), across hot + every offsite storage. 409 while a job runs. |
| `POST /api/delete-version` | Delete one whole snapshot (hot + its offsite twins). |
| `GET/POST /api/config` (+ `/config/{retention-preview,test-offsite,init-offsite,test-email,ack-kit}`) | Read/update settings; preview retention; test/init offsite; send a test email; ack the recovery kit. |
| `POST /api/clients/offsite` | Set which offsite storages a host goes to (`storages`: ids, or `null` for the defaults). |
| `POST /api/enroll/mint` · `redeem` | Mint / redeem a single-use client enrollment token. |
| `POST /api/clients/control` · `GET /api/running` | Pause/resume/cancel a client's backup; live cross-client running view. |
| `GET /healthz` | Liveness. |

`ls`, `diff`, `download`, `untag` and `delete-version` take an optional `host`; when it names a folder set of the server, the request is answered from that set's offsite repository instead of a hot repository.

Job results in `jobs` and `/api/history` carry `bytes_added` for copies offsite and server folder backups.

**Agent (`hoard-agent`)** — `GET/POST /api/config`, `GET /api/status` (with live
progress), `POST /api/backup`, `POST /api/restore`, `GET /api/browse` (folder
picker), plus `ls` / `download` (local) and `purge` / `delete-version` (delegated
to the server). A native desktop toast fires on backup completion/failure, and
`hoard-agent -enroll <token> -enroll-server <url>` redeems an enrollment token to
self-configure.

Only one restic operation runs at a time on the server; triggers return `409`
while busy, and a running mirror/check/prune/server backup can be stopped with
`POST /api/actions/cancel`.

## Build & develop

```sh
CGO_ENABLED=0 go build ./...      # two static binaries; web UIs are embedded
go vet ./...
v=$(cat internal/version/VERSION)       # the one version number; bump it for a release
docker build -t nauski/hoard:$v -t nauski/hoard:latest .   # server image (bundles restic + rest-server)
nix build .#hoardd .#hoard-agent        # or via the flake
```

The server dashboard is plain files in `cmd/hoardd/web/` (`index.html`, `app.css`, `js/*.js`) and the agent's is one `web/index.html`, both embedded with `go:embed` — no build step, no node_modules, no external requests. `scripts/dashboard-screenshots.sh` starts a scratch server with fixture data and screenshots every page at 1360 and 390 px. No external Go modules, so the flake's `vendorHash` is
`null`.

## Security note

hoard is built for a trusted LAN. The rest-server (`:8000`), the server dashboard
(`:8080`), and the agent GUI (`:7420`) are **unauthenticated**, and the browse /
download / delete endpoints expose backup contents and can permanently destroy
data. The recovery-kit and enrollment-redeem endpoints hand out the repo password
to anyone who can reach the open API — enrollment tokens add single-use + expiry
on top, but on the open API they're a convenience, not an auth boundary. The
agent's browse endpoint also lists the local filesystem as the running user. Keep
these bound to your LAN/localhost. Before exposing anything, add a
reverse proxy with auth and give rest-server a `.htpasswd`
(`HOARD_REST_OPTS=""` + a mounted credentials file, then
`rest:http://user:pass@server:8000/hot`).

**Dashboard password.** Set one in Settings (or seed it with
`HOARD_DASHBOARD_PASSWORD`). The dashboard and its whole API then need HTTP
Basic auth with that password (any user name): browsing, downloads, deletes,
settings and the recovery kit. Three routes stay outside it because clients
call them: `/healthz`, enrollment redemption (single-use token) and progress
reports (per-client login in private mode). With a password set, an agent's
"delete from server" actions are refused; do those on the dashboard. There is
no rate limit, so use a long password, and it travels unencrypted on your LAN
unless you put TLS in front. To remove it, delete `dashboard_password` from the
config file and restart.

**Private repositories (per-client credentials).** Set `HOARD_REST_PRIVATE=true`
on the server container. Each client that enrolls then gets its own repository
(`<data>/repos/<name>`), its own repository password and its own rest-server
login, and rest-server refuses it access to any other client's path. A
compromised client can therefore read and write only its own backups. The
server keeps every client's password in its config (and in the recovery kit).
Things to know:

- Clients enrolled before the switch still point at the shared repo, which
  rest-server no longer serves: enroll each again with a new token
  (`hoard-agent -enroll …`, agent 0.29+). The dashboard marks them
  "Enrol it again" on the machine's page. Their old backups stay browsable on the dashboard.
- Each new repository starts empty, so the first backup after re-enrolling
  uploads everything again, and identical files on two machines are stored
  once per machine on the NAS. They still deduplicate in the offsite repo.
- The client's repository URL contains its login
  (`rest:http://name:secret@server:8000/name/`); it lives in the agent's 0600
  config file.

**Managing clients from the server dashboard.** Each machine's page (**Machines**,
then the machine) sets what that machine must back up: required paths, excludes,
schedule and priority settings, its offsite storages, its keep rules and overdue
limit, plus "Back up now". It needs
private repositories (above) and agent 0.33+, and it is off until you opt in on
the client:

```sh
hoard-agent manage on        # then restart the agent if it runs as a service
```

The server's settings are a floor, not a replacement:

- **Paths:** the client always backs up the required paths and can add its own.
  It cannot remove a required one.
- **Excludes:** only the server's excludes apply inside required paths. A
  client's own exclude works only below a folder the client added itself that
  lies outside every required path; any other local exclude is ignored (the
  agent logs and shows which). Exclude files and the cache / marker / size
  exclusions apply to every path, so on a managed client they come from the
  server only.
- **Schedule:** the server's schedule runs when it sets one; the client can
  still start extra backups by hand.
- **Priority settings:** the server's when set, otherwise the client's.

How it travels, and what protects it:

- Nothing connects in to a client. The agent checks in with the server (every
  minute when it runs continuously, at the start of each run when a timer
  starts it) using its own login, and the reply carries any new settings.
- The server can never change the repository, the password file or the server
  address, cannot start a restore and cannot run commands.
- Each settings push is signed with that client's repository password, which is
  never sent over the network after enrollment, and carries a version number.
  Someone who can read or alter traffic on your LAN cannot forge, change or
  replay a push, even without TLS.

What "cannot remove" means in practice: whoever controls the client machine can
still edit its config, turn management off or stop the agent, so the agent's
refusal is a guard rail. The guarantee is on the server: after every backup it
checks that the snapshot covers every required path, and it alerts and marks
the machine "A folder this server requires is not in its backups" if not, and "It
ignores the settings saved here" (with an alert) when a client stops accepting its
settings. In the other direction,
whoever controls the server or knows the dashboard password can make a managed
client back up any file its user can read; that is why it is opt-in per
machine. "Back up now" only reaches agents that run continuously.

**Append-only.** Set `HOARD_REST_APPEND_ONLY=true` on the server container and
rest-server runs with `--append-only`: clients can add backups, find and restore,
but cannot delete or overwrite anything in the repo, so a mistake or compromise
on a client cannot destroy its history. Retention, deletes and unpin/release
still work from the server dashboard, because hoardd writes to the hot repo on
disk. This limits what port `:8000` can do; the dashboard on `:8080` can still
delete, so it needs the same care as before.

**Locks.** A backup that meets the server's prune or check waits up to 30
minutes for the repository instead of failing (needs restic 0.16+ on the
client), and server jobs wait up to 10 minutes for a running backup. Before each
nightly run the server clears stale locks left by a crashed backup.

## Status

The core loop (push → mirror → prune → check → freshness/alerts → dashboard), the
agent (GUI, live progress, folder picker, desktop notifications), the backup
browser (browse / diff / download / **restore** / delete one or all versions
across both repos), **restore fire-drill verification**, the **recovery kit**,
webhook **and email** alerting with a failure threshold, **bandwidth caps**,
**storage forecast**, **one-command client enrollment**, and **live + cancelable
server jobs** are all implemented and verified end-to-end against a live TrueNAS +
IDrive e2 setup.

Roadmap: authentication, Prometheus `/metrics`, and a
NixOS module for running the server on non-container hosts.
