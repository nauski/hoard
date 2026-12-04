// Package restic is a thin wrapper around the restic CLI. It shells out rather
// than embedding restic-as-a-library on purpose: the CLI is the stable,
// well-tested surface, its --json output is easy to consume, and we never have
// to track restic's internal API. Each call gets its repo credentials via env
// so nothing sensitive lands on argv.
package restic

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nauski/hoard/internal/config"
)

// Client runs restic commands against a single repository.
type Client struct {
	bin         string
	repo        config.Repo
	retryLock   string
	backupArgs  []string // extra `restic backup` flags
	wrap        []string // command prefix for backups, e.g. nice -n 19
	groupByHost []string // hosts whose forget groups by host only
	// lockPatience: how long after the first "repository is locked" failure
	// a command is retried (each retry after removing stale locks). Zero:
	// one unlock and one retry.
	lockPatience time.Duration
	label        string // storage name for logs; never the repository URL
}

// WithLockPatience keeps retrying a command that fails on a locked repository
// (removing stale locks before each attempt) until d has passed since its
// first lock failure. Background jobs use 35 minutes: by then a lock left by a
// killed process is stale by age and `restic unlock` removes it.
func (c *Client) WithLockPatience(d time.Duration) *Client {
	c.lockPatience = d
	return c
}

// JobLockPatience is the lock patience of background jobs: longer than the 30
// minutes after which restic treats an unrefreshed lock as stale.
const JobLockPatience = 35 * time.Minute

// WithLabel names the storage in logs (the repository URL may hold credentials).
func (c *Client) WithLabel(label string) *Client {
	c.label = label
	return c
}

// ErrLocked: a command still found the repository locked after hoard removed
// the stale locks and retried. Its text is shown to people as is.
var ErrLocked = errors.New("Another job was still using this storage, so this one did not run. hoard tries again at the next scheduled time.")

// isLocked reports whether err is restic's "repository is locked" failure:
// exit code 11 (0.17+), or the message older versions print.
func isLocked(err error) bool {
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 11 {
		return true
	}
	return err != nil && strings.Contains(err.Error(), "repository is already locked")
}

// Plain turns a stored or returned error text that is restic's lock failure
// into ErrLocked's plain sentence; any other text is returned unchanged.
func Plain(msg string) string {
	if strings.Contains(msg, "remove stale locks") || strings.Contains(msg, "repository is already locked") ||
		strings.Contains(msg, "exit status 11") || strings.Contains(msg, "repository is locked") {
		return ErrLocked.Error()
	}
	return msg
}

// withLock runs one repository command (attempt). When it fails because the
// repository is locked it removes stale locks (`restic unlock`, never
// --remove-all, so a lock of a live process stays) and runs it again, for
// lockPatience after the first lock failure (at least once). Still locked
// after that: ErrLocked.
func (c *Client) withLock(ctx context.Context, attempt func() error) error {
	var first time.Time
	for {
		err := attempt()
		if !isLocked(err) {
			return err
		}
		if first.IsZero() {
			first = time.Now()
		} else if time.Since(first) >= c.lockPatience || ctx.Err() != nil {
			slog.Warn("repository still locked, giving up", "storage", c.label, "err", err)
			return ErrLocked
		} else if c.retryLock == "" {
			// No --retry-lock wait inside restic: do not spin.
			select {
			case <-ctx.Done():
				return ErrLocked
			case <-time.After(30 * time.Second):
			}
		}
		slog.Info("repository locked, removing stale locks and trying again", "storage", c.label)
		if _, uerr := c.run1(ctx, "unlock"); uerr != nil {
			slog.Warn("unlock failed", "storage", c.label, "err", uerr)
		}
	}
}

// WithBackupArgs adds extra flags to every `restic backup` this client runs
// (exclude files, --no-scan, --dry-run, ...).
func (c *Client) WithBackupArgs(args []string) *Client {
	c.backupArgs = args
	return c
}

// WithWrapper runs backups through a command prefix such as
// ["nice", "-n", "19", "ionice", "-c", "3"]. Those tools exec restic in place,
// so the process handle given to OnStart is still restic itself.
func (c *Client) WithWrapper(prefix []string) *Client {
	c.wrap = prefix
	return c
}

// WithRetryLock makes every command wait up to d (a restic duration such as
// "30m") for a locked repository instead of failing at once, so a backup that
// meets the server's prune (or the reverse) queues behind it. Needs restic
// 0.16+; older binaries reject the flag, so only set it after checking Version.
func (c *Client) WithRetryLock(d string) *Client {
	c.retryLock = d
	return c
}

// WithGroupByHost names the hosts whose retention groups snapshots by host
// only. Those are the server's folder sets: their path list may change, and
// with the default host,paths grouping a changed list would start a new group
// while the old one never expired.
func (c *Client) WithGroupByHost(hosts []string) *Client {
	c.groupByHost = hosts
	return c
}

// New returns a Client for the given repo. bin defaults to "restic" if empty.
func New(bin string, repo config.Repo) *Client {
	if bin == "" {
		bin = "restic"
	}
	return &Client{bin: bin, repo: repo}
}

func (c *Client) env() []string {
	env := []string{
		"RESTIC_REPOSITORY=" + c.repo.Repository,
		"RESTIC_PASSWORD=" + c.repo.Password,
	}
	if c.repo.S3AccessKeyID != "" {
		env = append(env,
			"AWS_ACCESS_KEY_ID="+c.repo.S3AccessKeyID,
			"AWS_SECRET_ACCESS_KEY="+c.repo.S3SecretAccessKey,
		)
	}
	return env
}

// globalArgs returns restic persistent flags (bandwidth caps, lock wait) to
// prepend before the subcommand. Empty when none are configured.
func (c *Client) globalArgs() []string {
	var g []string
	if c.retryLock != "" {
		g = append(g, "--retry-lock", c.retryLock)
	}
	if c.repo.LimitUploadKiBps > 0 {
		g = append(g, "--limit-upload", strconv.Itoa(c.repo.LimitUploadKiBps))
	}
	if c.repo.LimitDownloadKiBps > 0 {
		g = append(g, "--limit-download", strconv.Itoa(c.repo.LimitDownloadKiBps))
	}
	return g
}

// run executes restic with the given args and returns stdout, removing stale
// locks and retrying when the repository is locked (see withLock).
func (c *Client) run(ctx context.Context, args ...string) (out []byte, err error) {
	err = c.withLock(ctx, func() error {
		out, err = c.run1(ctx, args...)
		return err
	})
	return out, err
}

// run1 is one attempt of run.
func (c *Client) run1(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, c.bin, append(c.globalArgs(), args...)...)
	cmd.Env = append(cmd.Environ(), c.env()...)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		return out.Bytes(), fmt.Errorf("restic %s: %w: %s", args[0], err, msg)
	}
	return out.Bytes(), nil
}

// Snapshot is a single restic snapshot (subset of fields we surface).
type Snapshot struct {
	ID       string    `json:"id"`
	ShortID  string    `json:"short_id"`
	Time     time.Time `json:"time"`
	Hostname string    `json:"hostname"`
	Username string    `json:"username"`
	Paths    []string  `json:"paths"`
	Tags     []string  `json:"tags"`
	// Original is the ID this snapshot had before `restic tag` rewrote it.
	Original string           `json:"original,omitempty"`
	Summary  *SnapshotSummary `json:"summary,omitempty"`
}

// SnapshotSummary is the backup summary restic embeds in each snapshot (0.17+).
// TotalBytesProcessed is the version's logical size (what was backed up);
// DataAdded is what that backup cost in the repo after deduplication.
type SnapshotSummary struct {
	TotalBytesProcessed uint64 `json:"total_bytes_processed"`
	DataAdded           uint64 `json:"data_added"`
	TotalFilesProcessed int    `json:"total_files_processed"`
}

// Snapshots lists snapshots in the repo, newest first. Uses --no-lock so it
// keeps working while a prune/rewrite holds the exclusive lock (a delete in
// progress must not make the browser read fail and blank the list).
func (c *Client) Snapshots(ctx context.Context) ([]Snapshot, error) {
	out, err := c.run(ctx, "snapshots", "--json", "--no-lock")
	if err != nil {
		return nil, err
	}
	var snaps []Snapshot
	if err := json.Unmarshal(out, &snaps); err != nil {
		return nil, fmt.Errorf("parse snapshots: %w", err)
	}
	return snaps, nil
}

// Copy copies all snapshots from src into this (destination) repo. Requires
// restic >= 0.14. Both repos' credentials are passed through env. Output is
// streamed line-by-line through hooks so callers can show live progress.
//
// hosts restricts the copy to those snapshot hostnames; empty copies every host.
func (c *Client) CopyFrom(ctx context.Context, src config.Repo, hosts []string, hooks StreamHooks) (string, error) {
	args := []string{
		"copy",
		"--from-repo", src.Repository,
	}
	for _, h := range hosts {
		args = append(args, "--host", h)
	}
	var out string
	err := c.withLock(ctx, func() error {
		cmd := exec.CommandContext(ctx, c.bin, append(c.globalArgs(), args...)...)
		env := append(cmd.Environ(), c.env()...)
		env = append(env, "RESTIC_FROM_PASSWORD="+src.Password)
		env = append(env, "RESTIC_PROGRESS_FPS=1")
		if src.S3AccessKeyID != "" {
			// Only one repo can use AWS_* env; if the source is also S3 this needs
			// per-repo config. For hot(local)->cold(e2) the source is local, so the
			// destination (this client) owns the AWS_* vars set in env().
			env = append(env, "RESTIC_FROM_REPOSITORY="+src.Repository)
		}
		cmd.Env = env
		var err error
		out, err = streamRun(cmd, hooks.dispatch)
		return err
	})
	return out, err
}

// BackupResult summarizes a completed backup (parsed from restic --json).
type BackupResult struct {
	SnapshotID      string `json:"snapshot_id"`
	FilesNew        int    `json:"files_new"`
	FilesChanged    int    `json:"files_changed"`
	DataAddedPacked uint64 `json:"data_added_packed"`
	TotalFiles      int    `json:"total_files_processed"`
	TotalBytes      uint64 `json:"total_bytes_processed"`
	// Warnings lists files restic could not read ("<path>: <message>"), capped
	// at maxWarnings; WarningCount is the uncapped total. Set by Backup, not
	// by restic's summary.
	Warnings     []string `json:"warnings,omitempty"`
	WarningCount int      `json:"warning_count,omitempty"`
	// PeakRSSKiB is restic's peak memory during the run, for tuning caps.
	PeakRSSKiB int64 `json:"peak_rss_kib,omitempty"`
}

const maxWarnings = 200

// exitHint names restic's documented exit codes (0.17+).
func exitHint(code int) string {
	switch code {
	case 10:
		return "repository does not exist"
	case 11:
		return "repository is locked"
	case 12:
		return "wrong repository password"
	}
	return ""
}

// Progress is a live snapshot of an in-flight backup, parsed from restic's
// --json "status" messages. It carries everything needed to render a progress
// bar with an ETA and the file currently being read.
type Progress struct {
	PercentDone      float64  `json:"percent_done"` // 0..1
	FilesDone        int      `json:"files_done"`
	TotalFiles       int      `json:"total_files"`
	BytesDone        uint64   `json:"bytes_done"`
	TotalBytes       uint64   `json:"total_bytes"`
	SecondsElapsed   int      `json:"seconds_elapsed"`
	SecondsRemaining int      `json:"seconds_remaining"` // restic's ETA
	ErrorCount       int      `json:"error_count"`       // files restic could not read so far
	CurrentFiles     []string `json:"current_files"`
}

// BackupHooks are optional callbacks fired during a backup so callers can show
// live status, stream per-file activity, and control the process.
type BackupHooks struct {
	// OnProgress fires for each "status" message (a few times/sec).
	OnProgress func(Progress)
	// OnActivity fires for each per-file "verbose_status" message with the
	// restic action ("new"/"changed"/"unchanged"/…) and the file path.
	OnActivity func(action, item string)
	// OnStart fires once with the restic process, so the caller can suspend
	// (SIGSTOP/SIGCONT) or otherwise signal it.
	OnStart func(*os.Process)
}

// Backup backs up the given paths to this repo. excludes are restic --exclude
// patterns; host overrides the snapshot hostname; tags are applied to the
// snapshot. --verbose is passed so every file emits a verbose_status event.
// Cancel by cancelling ctx. It parses and returns the final summary.
func (c *Client) Backup(ctx context.Context, paths, excludes []string, host string, tags []string, hooks BackupHooks) (res *BackupResult, out string, err error) {
	err = c.withLock(ctx, func() error {
		res, out, err = c.backup1(ctx, paths, excludes, host, tags, hooks)
		return err
	})
	return res, out, err
}

// backup1 is one attempt of Backup.
func (c *Client) backup1(ctx context.Context, paths, excludes []string, host string, tags []string, hooks BackupHooks) (*BackupResult, string, error) {
	if len(paths) == 0 {
		return nil, "", fmt.Errorf("no paths configured to back up")
	}
	args := []string{"backup", "--json", "--verbose"}
	if host != "" {
		args = append(args, "--host", host)
	}
	for _, t := range tags {
		args = append(args, "--tag", t)
	}
	for _, e := range excludes {
		args = append(args, "--exclude", e)
	}
	args = append(args, c.backupArgs...)
	args = append(args, paths...)

	argv := append(append(append([]string(nil), c.wrap...), c.bin), append(c.globalArgs(), args...)...)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = append(cmd.Environ(), c.env()...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", err
	}
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err := cmd.Start(); err != nil {
		return nil, "", err
	}
	if hooks.OnStart != nil && cmd.Process != nil {
		hooks.OnStart(cmd.Process)
	}

	// Stream stdout line by line: "status" → progress, "verbose_status" → the
	// per-file activity feed, "summary" → the result. Only a short tail of raw
	// output is retained for diagnostics.
	var result *BackupResult
	var tailLines []string
	var warnings []string
	warnCount := 0
	// onError records one restic {"message_type":"error"} line; other lines
	// are ignored, so it is safe to feed it raw stderr.
	onError := func(line []byte) {
		var e struct {
			MessageType string `json:"message_type"`
			Item        string `json:"item"`
			Error       struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(line, &e) != nil || e.MessageType != "error" {
			return
		}
		w := e.Item + ": " + e.Error.Message
		warnCount++
		if len(warnings) < maxWarnings {
			warnings = append(warnings, w)
		}
		if hooks.OnActivity != nil {
			hooks.OnActivity("error", w)
		}
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 1024*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		var probe struct {
			MessageType string `json:"message_type"`
		}
		if json.Unmarshal(line, &probe) != nil {
			continue
		}
		switch probe.MessageType {
		case "status":
			if hooks.OnProgress != nil {
				var p Progress
				if json.Unmarshal(line, &p) == nil {
					hooks.OnProgress(p)
				}
			}
		case "verbose_status":
			if hooks.OnActivity != nil {
				var v struct {
					Action string `json:"action"`
					Item   string `json:"item"`
				}
				if json.Unmarshal(line, &v) == nil && v.Item != "" {
					hooks.OnActivity(v.Action, v.Item)
				}
			}
		case "error":
			onError(line)
			tailLines = appendTail(tailLines, string(line))
		case "summary":
			var s BackupResult
			if json.Unmarshal(line, &s) == nil {
				result = &s
			}
			tailLines = appendTail(tailLines, string(line))
		}
	}

	waitErr := cmd.Wait()
	for _, l := range bytes.Split(errb.Bytes(), []byte("\n")) {
		onError(l)
	}
	if result != nil {
		result.Warnings, result.WarningCount = warnings, warnCount
		if ru, ok := cmd.ProcessState.SysUsage().(*syscall.Rusage); ok {
			result.PeakRSSKiB = int64(ru.Maxrss) // Linux reports KiB
		}
	}
	out := strings.Join(tailLines, "\n")
	if waitErr != nil {
		code := -1
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			code = ee.ExitCode()
		}
		// Exit 3 = snapshot saved, some files unreadable: a warning, not a failure.
		if code == 3 && result != nil && result.SnapshotID != "" {
			return result, out, nil
		}
		msg := strings.TrimSpace(errb.String())
		if hint := exitHint(code); hint != "" {
			msg = hint + ": " + msg
		}
		return result, out, fmt.Errorf("restic backup: %w: %s", waitErr, msg)
	}
	return result, out, nil
}

// RestoreProgress mirrors restic restore's --json "status" message.
type RestoreProgress struct {
	PercentDone    float64 `json:"percent_done"`
	FilesRestored  int     `json:"files_restored"`
	TotalFiles     int     `json:"total_files"`
	BytesRestored  uint64  `json:"bytes_restored"`
	TotalBytes     uint64  `json:"total_bytes"`
	SecondsElapsed int     `json:"seconds_elapsed"`
}

// RestoreResult is restic restore's final --json "summary".
type RestoreResult struct {
	TotalFiles    int    `json:"total_files"`
	FilesRestored int    `json:"files_restored"`
	TotalBytes    uint64 `json:"total_bytes"`
	BytesRestored uint64 `json:"bytes_restored"`
}

// RestoreHooks are optional callbacks fired during a restore (same pattern as
// BackupHooks) so callers can show live status and control the process.
type RestoreHooks struct {
	OnProgress func(RestoreProgress)
	OnActivity func(action, item string)
	OnStart    func(*os.Process)
}

// Restore restores snapID (optionally only subpath) into target. subpath, if
// set, is applied via restic's --include, taken literally (see ExcludeLiteral;
// it must be absolute and clean), so it matches either a single file or a
// directory subtree (the "id:subpath" spec form only supports
// directories and hard-errors on a file path, so we don't use it). overwrite
// is one of always|if-changed|if-newer|never. If verify is set, restic
// re-reads restored files and checks their content against the repo. Cancel
// via ctx.
func (c *Client) Restore(ctx context.Context, snapID, subpath, target, overwrite string, verify bool, hooks RestoreHooks) (res *RestoreResult, out string, err error) {
	var includes []string
	if subpath != "" {
		includes = []string{subpath}
	}
	err = c.withLock(ctx, func() error {
		res, out, err = c.restore1(ctx, snapID, includes, target, overwrite, verify, hooks)
		return err
	})
	return res, out, err
}

// RestoreFiles restores exactly the files paths (absolute, clean, taken
// literally) of snapID into target, re-reading them to check their content
// against the repository.
func (c *Client) RestoreFiles(ctx context.Context, snapID string, paths []string, target string) error {
	return c.withLock(ctx, func() error {
		_, _, err := c.restore1(ctx, snapID, paths, target, "always", true, RestoreHooks{})
		return err
	})
}

// restore1 is one attempt of Restore.
func (c *Client) restore1(ctx context.Context, snapID string, includes []string, target, overwrite string, verify bool, hooks RestoreHooks) (*RestoreResult, string, error) {
	if target == "" {
		return nil, "", fmt.Errorf("no restore target")
	}
	if overwrite == "" {
		overwrite = "always"
	}
	// restic restore needs --verbose=2 (unlike backup, where a single
	// --verbose suffices) to emit per-file verbose_status events.
	args := []string{"restore", snapID, "--target", target, "--overwrite", overwrite, "--json", "--verbose=2"}
	for _, p := range includes {
		lit, err := ExcludeLiteral(p) // same matcher: taken literally
		if err != nil {
			return nil, "", fmt.Errorf("restore %q: %w", p, err)
		}
		args = append(args, "--include", lit)
	}
	if verify {
		args = append(args, "--verify")
	}

	cmd := exec.CommandContext(ctx, c.bin, append(c.globalArgs(), args...)...)
	cmd.Env = append(cmd.Environ(), c.env()...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", err
	}
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err := cmd.Start(); err != nil {
		return nil, "", err
	}
	if hooks.OnStart != nil && cmd.Process != nil {
		hooks.OnStart(cmd.Process)
	}

	var result *RestoreResult
	var tailLines []string
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 1024*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		var probe struct {
			MessageType string `json:"message_type"`
		}
		if json.Unmarshal(line, &probe) != nil {
			continue
		}
		switch probe.MessageType {
		case "status":
			if hooks.OnProgress != nil {
				var p RestoreProgress
				if json.Unmarshal(line, &p) == nil {
					hooks.OnProgress(p)
				}
			}
		case "verbose_status":
			if hooks.OnActivity != nil {
				var v struct {
					Action string `json:"action"`
					Item   string `json:"item"`
				}
				if json.Unmarshal(line, &v) == nil && v.Item != "" {
					hooks.OnActivity(v.Action, v.Item)
				}
			}
		case "summary":
			var s RestoreResult
			if json.Unmarshal(line, &s) == nil {
				result = &s
			}
			tailLines = appendTail(tailLines, string(line))
		case "error":
			tailLines = appendTail(tailLines, string(line))
		}
	}

	waitErr := cmd.Wait()
	out := strings.Join(tailLines, "\n")
	if waitErr != nil {
		msg := strings.TrimSpace(errb.String())
		return result, out, fmt.Errorf("restic restore: %w: %s", waitErr, msg)
	}
	return result, out, nil
}

// appendTail keeps the most recent ~20 non-status lines for diagnostics.
func appendTail(lines []string, s string) []string {
	lines = append(lines, s)
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	return lines
}

// Check verifies repository integrity. readData also re-reads a subset of pack
// files (slower, stronger); pass "" to skip, or "5%" for a sampled read.
// Output is streamed line-by-line through hooks.
func (c *Client) Check(ctx context.Context, readDataSubset string, hooks StreamHooks) (string, error) {
	args := []string{"check"}
	if readDataSubset != "" {
		args = append(args, "--read-data-subset", readDataSubset)
	}
	return c.stream(ctx, args, hooks)
}

// stream runs a long command through streamRun, retrying on a locked
// repository (see withLock).
func (c *Client) stream(ctx context.Context, args []string, hooks StreamHooks) (out string, err error) {
	err = c.withLock(ctx, func() error {
		cmd := exec.CommandContext(ctx, c.bin, append(c.globalArgs(), args...)...)
		cmd.Env = append(cmd.Environ(), c.env()...)
		out, err = streamRun(cmd, hooks.dispatch)
		return err
	})
	return out, err
}

// retentionArgs builds the --keep-* flags for a retention policy.
func retentionArgs(r config.Retention) []string {
	var a []string
	if r.Last > 0 {
		a = append(a, "--keep-last", itoa(r.Last))
	}
	if r.Hourly > 0 {
		a = append(a, "--keep-hourly", itoa(r.Hourly))
	}
	if r.Daily > 0 {
		a = append(a, "--keep-daily", itoa(r.Daily))
	}
	if r.Weekly > 0 {
		a = append(a, "--keep-weekly", itoa(r.Weekly))
	}
	if r.Monthly > 0 {
		a = append(a, "--keep-monthly", itoa(r.Monthly))
	}
	if r.Yearly > 0 {
		a = append(a, "--keep-yearly", itoa(r.Yearly))
	}
	if r.Within != "" {
		a = append(a, "--keep-within", r.Within)
	}
	return a
}

// Hostnames returns the distinct snapshot hostnames in the repo, sorted.
func (c *Client) Hostnames(ctx context.Context) ([]string, error) {
	snaps, err := c.Snapshots(ctx)
	if err != nil {
		return nil, err
	}
	var hosts []string
	for _, s := range snaps {
		if s.Hostname != "" && !slices.Contains(hosts, s.Hostname) {
			hosts = append(hosts, s.Hostname)
		}
	}
	slices.Sort(hosts)
	return hosts, nil
}

// forgetArgs is the per-host forget invocation; nil when the host's policy
// keeps nothing explicitly (restic refuses a forget with no policy, and we
// never want "no policy" to mean "delete"). byHost groups by host only.
func forgetArgs(r config.Retention, host string, byHost bool) []string {
	keep := retentionArgs(r.For(host))
	if len(keep) == 0 {
		return nil
	}
	group := "host,paths"
	if byHost {
		group = "host"
	}
	args := []string{"forget", "--host", host, "--group-by", group, "--keep-tag", TagHold, "--keep-tag", TagPin}
	return append(args, keep...)
}

// Snapshots carrying one of these tags survive every retention policy until a
// person removes the tag: TagHold is set by the server on the last snapshot
// before a mass deletion, TagPin by a user ("back up and pin").
const (
	TagHold = "hold"
	TagPin  = "pin"
)

// Tag adds and/or removes tags on one snapshot. restic rewrites the snapshot,
// so its ID changes; the new one records the old ID as Original. Takes an
// exclusive repo lock, so it fails while a backup is running.
func (c *Client) Tag(ctx context.Context, id string, add, remove []string) error {
	args := []string{"tag"}
	for _, t := range add {
		args = append(args, "--add", t)
	}
	for _, t := range remove {
		args = append(args, "--remove", t)
	}
	_, err := c.run(ctx, append(args, id)...)
	return err
}

// ForgetPrune applies the retention policy host by host (r.Hosts overrides
// the default per hostname), then prunes unreferenced data once. Output is
// streamed line-by-line through hooks.
func (c *Client) ForgetPrune(ctx context.Context, r config.Retention, hooks StreamHooks) (string, error) {
	hosts, err := c.Hostnames(ctx)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	stream := func(args []string) error {
		o, err := c.stream(ctx, args, hooks)
		out.WriteString(o)
		out.WriteString("\n")
		return err
	}
	for _, h := range hosts {
		if args := forgetArgs(r, h, slices.Contains(c.groupByHost, h)); args != nil {
			if err := stream(args); err != nil {
				return out.String(), err
			}
		}
	}
	err = stream([]string{"prune"})
	return out.String(), err
}

// ForgetDryRun reports which snapshots the retention policy WOULD forget,
// host by host, without touching the repo (--dry-run). Read-only.
func (c *Client) ForgetDryRun(ctx context.Context, r config.Retention) ([]Snapshot, error) {
	hosts, err := c.Hostnames(ctx)
	if err != nil {
		return nil, err
	}
	var rm []Snapshot
	for _, h := range hosts {
		args := forgetArgs(r, h, slices.Contains(c.groupByHost, h))
		if args == nil {
			continue
		}
		out, err := c.run(ctx, append(args, "--dry-run", "--json")...)
		if err != nil {
			return nil, err
		}
		if len(bytes.TrimSpace(out)) == 0 {
			continue
		}
		var groups []struct {
			Remove []Snapshot `json:"remove"`
		}
		if err := json.Unmarshal(out, &groups); err != nil {
			return nil, fmt.Errorf("parse forget: %w", err)
		}
		for _, g := range groups {
			rm = append(rm, g.Remove...)
		}
	}
	return rm, nil
}

// Stats returns the repo's restore-size stats as raw JSON for the dashboard.
type Stats struct {
	TotalSize      uint64 `json:"total_size"`
	TotalFileCount uint64 `json:"total_file_count"`
	SnapshotsCount int    `json:"snapshots_count"`
	LogicalSize    uint64 `json:"logical_size,omitempty"`
}

// StatsMode returns repo size stats for a restic --mode (e.g. "raw-data" for the
// deduplicated stored size, "restore-size" for the logical size).
// --no-lock: reading a size never waits for or takes a lock.
func (c *Client) StatsMode(ctx context.Context, mode string) (*Stats, error) {
	out, err := c.run(ctx, "stats", "--json", "--no-lock", "--mode", mode)
	if err != nil {
		return nil, err
	}
	var s Stats
	if err := json.Unmarshal(out, &s); err != nil {
		return nil, fmt.Errorf("parse stats: %w", err)
	}
	return &s, nil
}

// SnapshotStats walks one snapshot and returns its file count and logical
// size. It works for snapshots made by any restic version, unlike the summary
// embedded in the snapshot (0.17+ clients only), at the cost of a tree walk.
func (c *Client) SnapshotStats(ctx context.Context, snapID string) (*Stats, error) {
	out, err := c.run(ctx, "stats", "--json", "--no-lock", "--mode", "restore-size", snapID)
	if err != nil {
		return nil, err
	}
	var s Stats
	if err := json.Unmarshal(out, &s); err != nil {
		return nil, fmt.Errorf("parse stats: %w", err)
	}
	return &s, nil
}

// Version returns the major and minor version of the restic binary at bin.
func Version(ctx context.Context, bin string) (major, minor int, err error) {
	out, err := exec.CommandContext(ctx, bin, "version").Output()
	if err != nil {
		return 0, 0, fmt.Errorf("restic version: %w", err)
	}
	if _, err := fmt.Sscanf(string(out), "restic %d.%d", &major, &minor); err != nil {
		return 0, 0, fmt.Errorf("cannot read restic version from %q", strings.TrimSpace(string(out)))
	}
	return major, minor, nil
}

// Stats returns repository size stats (raw-data mode, deduplicated stored size).
func (c *Client) Stats(ctx context.Context) (*Stats, error) {
	return c.StatsMode(ctx, "raw-data")
}

// LsEntry is one file or directory inside a snapshot.
type LsEntry struct {
	Name  string    `json:"name"`
	Path  string    `json:"path"`
	Type  string    `json:"type"` // "dir" or "file"
	Size  uint64    `json:"size"`
	MTime time.Time `json:"mtime"`
}

// Ls lists the immediate children of dir within snapshot snapID (one level, not
// recursive). dir defaults to "/". Directories sort before files, then by name.
func (c *Client) Ls(ctx context.Context, snapID, dir string) ([]LsEntry, error) {
	if dir == "" {
		dir = "/"
	}
	dir = path.Clean(dir)
	out, err := c.run(ctx, "ls", snapID, dir, "--json", "--no-lock")
	if err != nil {
		return nil, err
	}
	var entries []LsEntry
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 1024*1024), 8*1024*1024)
	for sc.Scan() {
		var n struct {
			MessageType string    `json:"message_type"`
			Name        string    `json:"name"`
			Type        string    `json:"type"`
			Path        string    `json:"path"`
			Size        uint64    `json:"size"`
			MTime       time.Time `json:"mtime"`
		}
		if json.Unmarshal(sc.Bytes(), &n) != nil || n.MessageType != "node" {
			continue
		}
		// Keep only direct children of dir.
		if path.Dir(n.Path) != dir {
			continue
		}
		entries = append(entries, LsEntry{Name: n.Name, Path: n.Path, Type: n.Type, Size: n.Size, MTime: n.MTime})
	}
	sort.Slice(entries, func(i, j int) bool {
		if (entries[i].Type == "dir") != (entries[j].Type == "dir") {
			return entries[i].Type == "dir" // dirs first
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	return entries, nil
}

// ListFiles returns every regular file in snapshot snapID (recursive), with
// path + size. Fine for small snapshots; a large one belongs to EachFile.
func (c *Client) ListFiles(ctx context.Context, snapID string) ([]LsEntry, error) {
	var files []LsEntry
	err := c.EachFile(ctx, snapID, func(f LsEntry) { files = append(files, f) })
	return files, err
}

// EachFile calls fn for every regular file in snapshot snapID (recursive) as
// restic lists it, so a snapshot of millions of files is never held in memory
// (holding it once took hoardd to 36 GB). Uses --no-lock.
func (c *Client) EachFile(ctx context.Context, snapID string, fn func(LsEntry)) error {
	cmd := exec.CommandContext(ctx, c.bin, append(c.globalArgs(), "ls", snapID, "--json", "--no-lock")...)
	cmd.Env = append(cmd.Environ(), c.env()...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err := cmd.Start(); err != nil {
		return err
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 1024*1024), 8*1024*1024)
	for sc.Scan() {
		var n struct {
			MessageType string    `json:"message_type"`
			Name        string    `json:"name"`
			Type        string    `json:"type"`
			Path        string    `json:"path"`
			Size        uint64    `json:"size"`
			MTime       time.Time `json:"mtime"`
		}
		if json.Unmarshal(sc.Bytes(), &n) != nil || n.MessageType != "node" || n.Type != "file" {
			continue
		}
		fn(LsEntry{Name: n.Name, Path: n.Path, Type: n.Type, Size: n.Size, MTime: n.MTime})
	}
	scanErr := sc.Err()
	if scanErr != nil {
		_ = cmd.Process.Kill() // stop restic writing into a pipe nobody reads
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("restic ls: %w: %s", err, strings.TrimSpace(errb.String()))
	}
	return scanErr
}

// Dump streams the contents of a single file (filePath) from snapshot snapID to
// w, for downloads. For a directory restic would emit a tar; we only expose it
// for files in the UI.
func (c *Client) Dump(ctx context.Context, snapID, filePath string, w io.Writer) error {
	return c.withLock(ctx, func() error { return c.dump1(ctx, snapID, filePath, w) })
}

// dump1 is one attempt of Dump; a locked repository fails before any byte is written.
func (c *Client) dump1(ctx context.Context, snapID, filePath string, w io.Writer) error {
	cmd := exec.CommandContext(ctx, c.bin, append(c.globalArgs(), "dump", snapID, filePath)...)
	cmd.Env = append(cmd.Environ(), c.env()...)
	var errb bytes.Buffer
	cmd.Stdout = w
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("restic dump: %w: %s", err, strings.TrimSpace(errb.String()))
	}
	return nil
}

// Prune removes data no longer referenced by any snapshot, reclaiming space.
func (c *Client) Prune(ctx context.Context) (string, error) {
	out, err := c.run(ctx, "prune")
	return string(out), err
}

// ErrUnsafePath marks a path that cannot be removed from snapshots safely:
// empty, "/", not absolute, not clean (".", "..", "//") or holding a NUL or a
// newline.
var ErrUnsafePath = errors.New("this name cannot be removed safely from here")

// ExcludeLiteral returns the restic exclude pattern that matches exactly p
// and nothing else. restic matches each path component with filepath.Match,
// where *, ?, [ and \ are special and a backslash makes the next character
// literal; a component that is exactly ** is special too, and escaping its
// stars makes it literal. Verified against restic 0.19 (exclude_test.go).
func ExcludeLiteral(p string) (string, error) {
	if len(p) > 1 {
		p = strings.TrimSuffix(p, "/") // a folder may be named with its slash
	}
	if p == "/" || !path.IsAbs(p) || path.Clean(p) != p || strings.ContainsAny(p, "\x00\n") {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, p)
	}
	var b strings.Builder
	for _, r := range p {
		if strings.ContainsRune(`*?[\`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String(), nil
}

// excludeArgs are the --exclude flags that remove p and everything under it.
func excludeArgs(p string) ([]string, error) {
	lit, err := ExcludeLiteral(p)
	if err != nil {
		return nil, err
	}
	return []string{"--exclude", lit, "--exclude", lit + "/**"}, nil
}

// RewriteExcludePath removes targetPath (a file or directory, with everything
// under it, taken literally) from every snapshot of host, rewriting them in
// place (--forget). It does NOT prune; call Prune afterwards to reclaim space.
// host must not be empty: that would rewrite the snapshots of every host.
func (c *Client) RewriteExcludePath(ctx context.Context, host, targetPath string) (string, error) {
	ex, err := excludeArgs(targetPath)
	if err != nil {
		return "", err
	}
	if host == "" {
		return "", errors.New("rewrite: missing host")
	}
	out, err := c.run(ctx, append([]string{"rewrite", "--forget", "--host", host}, ex...)...)
	return string(out), err
}

// RewriteExcludePathSnap removes targetPath (taken literally) from a single
// snapshot (by ID), rewriting it in place (--forget). Does not prune.
func (c *Client) RewriteExcludePathSnap(ctx context.Context, snapID, targetPath string) (string, error) {
	ex, err := excludeArgs(targetPath)
	if err != nil {
		return "", err
	}
	if snapID == "" {
		return "", errors.New("rewrite: missing snapshot id")
	}
	out, err := c.run(ctx, append([]string{"rewrite", snapID, "--forget"}, ex...)...)
	return string(out), err
}

// ForgetSnapshot deletes a single snapshot by ID. It does not prune.
func (c *Client) ForgetSnapshot(ctx context.Context, snapID string) (string, error) {
	out, err := c.run(ctx, "forget", snapID)
	return string(out), err
}

// Unlock removes stale locks (from processes that died, e.g. a killed backup)
// so a subsequent rewrite/prune can acquire the repository. It uses restic's
// default behavior, which only clears stale locks — a lock held by a live
// process (an in-flight backup) is left alone.
func (c *Client) Unlock(ctx context.Context) error {
	_, err := c.run1(ctx, "unlock")
	return err
}

// EnsureInit initializes the repo if it does not yet exist. It is safe to call
// on an already-initialized repo (returns nil).
func (c *Client) EnsureInit(ctx context.Context) error {
	if _, err := c.run(ctx, "cat", "config"); err == nil {
		return nil // already initialized
	}
	_, err := c.run(ctx, "init")
	return err
}

// InitLike initializes the repo if it does not exist yet, copying the chunker
// parameters of `like` when given, so identical files in both repositories
// produce identical blobs and still deduplicate when both are copied into one
// offsite repo. An existing repository is never touched: created is false and
// it keeps its own parameters (mirroring into it still works, it only
// deduplicates less).
func (c *Client) InitLike(ctx context.Context, like *config.Repo) (created bool, err error) {
	if _, err := c.run(ctx, "cat", "config"); err == nil {
		return false, nil
	}
	args := []string{"init"}
	if like != nil {
		args = append(args, "--copy-chunker-params", "--from-repo", like.Repository)
	}
	cmd := exec.CommandContext(ctx, c.bin, args...)
	cmd.Env = append(cmd.Environ(), c.env()...)
	if like != nil {
		cmd.Env = append(cmd.Env, "RESTIC_FROM_PASSWORD="+like.Password)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return false, fmt.Errorf("restic init: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return true, nil
}

// StreamHooks are optional callbacks fired while a long-running command
// (copy/check/forget --prune) streams its output line by line.
type StreamHooks struct {
	// OnProgress fires whenever a line matches restic's textual progress
	// format ("[m:ss] pct%  done / total packs").
	OnProgress func(pct float64, done, total int)
	// OnActivity fires for every output line, so callers can show a live tail.
	OnActivity func(line string)
}

// progressRE matches restic's textual progress lines, e.g.:
// "[0:01] 48.39%  15 / 31 packs copied"
var progressRE = regexp.MustCompile(`^\[[0-9:]+\]\s+([0-9]+(?:\.[0-9]+)?)%\s+([0-9]+)\s*/\s*([0-9]+)\b`)

// parseProgress extracts percent/done/total from a restic textual progress
// line. ok is false if the line doesn't match.
func parseProgress(line string) (float64, int, int, bool) {
	m := progressRE.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil {
		return 0, 0, 0, false
	}
	pct, _ := strconv.ParseFloat(m[1], 64)
	done, _ := strconv.Atoi(m[2])
	total, _ := strconv.Atoi(m[3])
	return pct, done, total, true
}

// streamRun runs cmd, feeding each merged stdout/stderr line to onLine, and
// returns the tail of all output. os/exec serializes writes when
// Stdout==Stderr, so merging both into a single pipe is race-free.
func streamRun(cmd *exec.Cmd, onLine func(string)) (string, error) {
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		return "", err
	}
	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			line := strings.TrimRight(sc.Text(), "\r")
			buf.WriteString(line)
			buf.WriteByte('\n')
			if onLine != nil {
				onLine(line)
			}
		}
		// Always drain the rest of the pipe. If the scanner bailed early (e.g. a
		// pathologically long line -> bufio.ErrTooLong), the child would otherwise
		// block writing to a pipe nobody reads and cmd.Wait() would hang forever.
		_, _ = io.Copy(io.Discard, pr)
	}()
	err := cmd.Wait()
	pw.Close()
	<-done
	out := tail(buf.String(), 4000)
	// Enrich the bare "exit status N" with restic's own last message so failure
	// alerts/logs stay informative (c.run did this before streaming).
	if err != nil {
		if msg := lastLine(out); msg != "" {
			err = fmt.Errorf("%w: %s", err, msg)
		}
	}
	return out, err
}

// lastLine returns the last non-empty line of s (trimmed), or "".
func lastLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(lines[i]); t != "" {
			return t
		}
	}
	return ""
}

// dispatch builds an onLine callback that fans out to the activity hook and
// the parsed-progress hook.
func (h StreamHooks) dispatch(line string) {
	if h.OnActivity != nil {
		h.OnActivity(line)
	}
	if p, d, t, ok := parseProgress(line); ok && h.OnProgress != nil {
		h.OnProgress(p, d, t)
	}
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	// Keep whole trailing lines.
	sc := bufio.NewScanner(strings.NewReader(s[len(s)-n:]))
	var lines []string
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if len(lines) > 1 {
		lines = lines[1:] // drop the first, likely-truncated line
	}
	return strings.Join(lines, "\n")
}

func itoa(i int) string { return fmt.Sprintf("%d", i) }
