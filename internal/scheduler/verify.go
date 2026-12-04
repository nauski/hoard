package scheduler

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/restic"
	"github.com/nauski/hoard/internal/state"
)

// The sample of one source on one storage: at most verifyMaxFiles files of at
// most verifyMaxFileBytes each, verifyMaxBytes together.
const (
	verifyMaxFiles     = 12
	verifyMaxFileBytes = 512 << 20
	verifyMaxBytes     = 1 << 30
)

// hereLabel names this server's copy in job messages and the live view.
const hereLabel = "this server's copy"

// Verify runs the test restore: from this server's copy and from every
// offsite storage, the newest version of every source there gives a sample
// of files, which is restored with content verification and checked (see
// testSource). One result is recorded per storage (verify@hot, verify@<id>).
func (s *Scheduler) Verify(ctx context.Context) {
	if !s.acquire("verify") {
		return
	}
	defer s.release()
	s.verify(ctx)
}

// testSrc is one source to test on one storage. sn is nil when the storage
// has no version of it; live are a folder set's folders (nil for a machine).
type testSrc struct {
	name string
	repo *restic.Client
	sn   *restic.Snapshot
	live []string
	err  error
}

// verify does the work of Verify with the job lock held.
func (s *Scheduler) verify(ctx context.Context) {
	jctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.beginJob("verify", cancel)
	defer s.endJob()

	start := time.Now()
	base := s.testRestoreDir()
	_ = os.RemoveAll(base) // left behind by a run that was killed
	runDir := filepath.Join(base, start.Format("20060102-150405"))
	defer os.RemoveAll(base)

	machines, hotSrcs, hotErr := s.hotSources(jctx)

	var items []state.VerifyItem
	var bad []string
	var files, matched int
	var bytes uint64
	// run tests one storage and records its result; false when cancelled.
	run := func(id, label string, srcs []testSrc, listErr error) bool {
		s.phaseJobAt("verify", label)
		res := state.JobResult{Job: "verify", Target: id, StartedAt: time.Now()}
		var mine []state.VerifyItem
		for i, src := range srcs {
			if listErr != nil {
				break
			}
			it := s.testSource(jctx, src, filepath.Join(runDir, id, fmt.Sprint(i)))
			if jctx.Err() != nil {
				res.EndedAt, res.Message = time.Now(), "cancelled"
				s.record(res)
				return false
			}
			it.Storage = id
			s.jobLine(src.name + ": " + itemWords(it))
			mine = append(mine, it)
			files, bytes, matched = files+it.Files, bytes+it.Bytes, matched+it.Matched
		}
		items = append(items, mine...)
		res.EndedAt = time.Now()
		if listErr != nil {
			res.Message = "it could not be read: " + redactURLCredentials(listErr.Error())
		} else {
			res.OK, res.Message = storageWords(mine)
		}
		s.record(res)
		if !res.OK {
			bad = append(bad, label)
			s.log.Error("test restore failed", "storage", label, "err", res.Message)
			s.alert("restore verification FAILED", label+": "+res.Message)
		}
		return true
	}

	if !run(HotKey, hereLabel, hotSrcs, hotErr) {
		return
	}
	for _, o := range s.cfg.Load().Offsite {
		srcs, err := s.offsiteSources(jctx, o, machines)
		if !run(o.ID, o.Label, srcs, err) {
			return
		}
	}

	sum := state.VerifyResult{Time: time.Now(), OK: len(bad) == 0, Bytes: bytes}
	sum.Summary = count(files, "file", "files") + ", " + humanBytes(bytes) + " came back intact"
	if matched > 0 {
		sum.Summary += fmt.Sprintf("; %d matched the original files", matched)
	}
	if !sum.OK {
		sum.Err = "failed on " + strings.Join(bad, ", ")
		sum.Summary = "The test restore " + sum.Err
	}
	s.store.SetVerify(sum, items)
	s.log.Info("test restore done", "ok", sum.OK, "summary", sum.Summary)
}

// hotSources lists every machine with a backup on this server, each with its
// newest version there. When the copy cannot be read, machines still come
// from the last refresh (for the offsite storages).
func (s *Scheduler) hotSources(ctx context.Context) (machines []string, srcs []testSrc, err error) {
	snaps, err := s.hot.Snapshots(ctx)
	if err != nil {
		for h, c := range s.store.Snapshot().Clients {
			if c.Storage == "" {
				machines = append(machines, h)
			}
		}
		sort.Strings(machines)
		return machines, nil, err
	}
	snaps = usable(snaps)
	for _, sn := range snaps {
		if !slices.Contains(machines, sn.Hostname) {
			machines = append(machines, sn.Hostname)
		}
	}
	sort.Strings(machines)
	for _, h := range machines {
		sn := newestSnapshot(snaps, h)
		repo, err := s.hot.ForSnapshot(ctx, sn.ID)
		srcs = append(srcs, testSrc{name: h, repo: repo, sn: sn, err: err})
	}
	return machines, srcs, nil
}

// offsiteSources lists what o holds: the machines routed to it (of machines)
// and the folder sets stored there, each with its newest version on o.
func (s *Scheduler) offsiteSources(ctx context.Context, o config.Offsite, machines []string) ([]testSrc, error) {
	repo := s.offsiteC(o)
	snaps, err := repo.Snapshots(ctx)
	if err != nil {
		return nil, err
	}
	snaps = usable(snaps)
	cfg := s.cfg.Load()
	var out []testSrc
	for _, h := range machines {
		if _, isSet := cfg.ServerFolder(h); isSet || !slices.Contains(s.offsiteFor(h), o.ID) {
			continue // a hot host named like a folder set is never copied (see mirrorTo)
		}
		out = append(out, testSrc{name: h, repo: repo, sn: newestSnapshot(snaps, h)})
	}
	for _, f := range cfg.ServerFoldersOn(o.ID) {
		out = append(out, testSrc{name: f.Name, repo: repo, sn: newestSnapshot(snaps, f.Name), live: f.Paths})
	}
	return out, nil
}

// usable drops the versions that say they hold no file (a run over folders
// that were not mounted): there is nothing to restore from them.
func usable(snaps []restic.Snapshot) []restic.Snapshot {
	return slices.DeleteFunc(slices.Clone(snaps), func(sn restic.Snapshot) bool {
		return sn.Summary != nil && sn.Summary.TotalFilesProcessed == 0
	})
}

// testRestoreDir is the scratch folder of test restores, in hoard's data
// folder (the container's temp folder is small).
func (s *Scheduler) testRestoreDir() string {
	d := os.TempDir()
	if p := s.cfg.Load().StatePath; p != "" {
		d = filepath.Dir(p)
	}
	return filepath.Join(d, "test-restore")
}

// testSource restores a sample of src's newest version into dir (removed
// afterwards) with restic's content verification and checks that exactly
// the sampled files came back, with their sizes. A folder set's file whose
// original still has the size and modification time of the backup must also
// have the original's content.
func (s *Scheduler) testSource(ctx context.Context, src testSrc, dir string) state.VerifyItem {
	it := state.VerifyItem{Source: src.name}
	switch {
	case src.err != nil:
		it.Error = redactURLCredentials(src.err.Error())
		return it
	case src.sn == nil:
		it.OK, it.Note = true, "no backup here yet"
		return it
	}
	it.Version = src.sn.ShortID
	var res reservoir
	if err := src.repo.EachFile(ctx, src.sn.ID, res.add); err != nil {
		it.Error = "its files could not be listed: " + redactURLCredentials(err.Error())
		return it
	}
	pick := sampleFiles(res.files, rand.Shuffle)
	if len(pick) == 0 {
		it.OK, it.Note = true, "no file to test"
		return it
	}
	defer os.RemoveAll(dir)
	paths := make([]string, len(pick))
	for i, f := range pick {
		paths[i] = f.Path
	}
	if err := src.repo.RestoreFiles(ctx, src.sn.ID, paths, dir); err != nil {
		it.Error = "the restore failed: " + redactURLCredentials(err.Error())
		return it
	}
	got, err := restoredFiles(dir)
	if err != nil {
		it.Error = "the restored files could not be read: " + err.Error()
		return it
	}
	var problems []string
	for _, f := range pick {
		size, ok := got[f.Path]
		delete(got, f.Path)
		switch {
		case !ok:
			problems = append(problems, f.Path+" did not come back")
			continue
		case size != f.Size:
			problems = append(problems, fmt.Sprintf("%s came back with %d bytes instead of %d", f.Path, size, f.Size))
			continue
		}
		it.Files++
		it.Bytes += f.Size
		if src.live != nil {
			switch compareOriginal(filepath.Join(dir, filepath.FromSlash(f.Path)), f, src.live) {
			case originalSame:
				it.Matched++
			case originalDiffers:
				problems = append(problems, f.Path+" came back different from the original")
			}
		}
	}
	for p := range got {
		problems = append(problems, p+" came back without being asked for")
	}
	sort.Strings(problems)
	it.OK, it.Error = len(problems) == 0, strings.Join(problems, "; ")
	return it
}

// reservoir keeps a uniform random sample of at most verifyPool of the files
// sampleFiles could pick, so a snapshot of millions of files costs a few
// hundred KB instead of tens of GB. Over that many, the size thirds of the
// sample are a close enough picture of the snapshot's.
type reservoir struct {
	files []restic.LsEntry
	seen  int
}

const verifyPool = 3000

func (r *reservoir) add(f restic.LsEntry) {
	if _, err := restic.ExcludeLiteral(f.Path); err != nil || f.Size == 0 || f.Size > verifyMaxFileBytes {
		return
	}
	f.Name, f.Type = "", "" // only Path and Size are used
	r.seen++
	if len(r.files) < verifyPool {
		r.files = append(r.files, f)
	} else if i := rand.Intn(r.seen); i < verifyPool {
		r.files[i] = f
	}
}

// sampleFiles picks up to verifyMaxFiles regular files spread over sizes:
// sorted by size they are split into a large, a medium and a small third, and
// one at a time is taken from each in turn, largest first, at random within
// it. A file over verifyMaxFileBytes, or over what is left of verifyMaxBytes,
// is skipped. shuffle is rand.Shuffle.
func sampleFiles(files []restic.LsEntry, shuffle func(int, func(int, int))) []restic.LsEntry {
	var ok []restic.LsEntry
	for _, f := range files {
		if _, err := restic.ExcludeLiteral(f.Path); err == nil && f.Size > 0 && f.Size <= verifyMaxFileBytes {
			ok = append(ok, f)
		}
	}
	sort.Slice(ok, func(i, j int) bool { return ok[i].Size < ok[j].Size })
	n := len(ok)
	thirds := [][]restic.LsEntry{ok[2*n/3:], ok[n/3 : 2*n/3], ok[:n/3]}
	for _, t := range thirds {
		shuffle(len(t), func(i, j int) { t[i], t[j] = t[j], t[i] })
	}
	var out []restic.LsEntry
	var total uint64
	for took := true; took && len(out) < verifyMaxFiles; {
		took = false
		for i := range thirds {
			for len(thirds[i]) > 0 && len(out) < verifyMaxFiles {
				f := thirds[i][0]
				thirds[i] = thirds[i][1:]
				if total+f.Size <= verifyMaxBytes {
					out, total, took = append(out, f), total+f.Size, true
					break
				}
			}
		}
	}
	return out
}

// restoredFiles maps every file under dir to its size, by its path in the
// backup ("/" + its path below dir).
func restoredFiles(dir string) (map[string]uint64, error) {
	out := map[string]uint64{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out["/"+filepath.ToSlash(rel)] = uint64(info.Size())
		return nil
	})
	return out, err
}

const (
	originalChanged = iota // changed, gone or unreadable: checked against the backup only
	originalSame
	originalDiffers
)

// compareOriginal compares a restored file of a folder set with its live
// original f.Path, which must lie in one of the set's folders. Only an
// original with the size and modification time the backup recorded is
// compared (by sha256).
func compareOriginal(restored string, f restic.LsEntry, folders []string) int {
	if !slices.ContainsFunc(folders, func(d string) bool {
		d = filepath.Clean(d)
		return f.Path == d || strings.HasPrefix(f.Path, strings.TrimSuffix(d, "/")+"/")
	}) {
		return originalChanged
	}
	info, err := os.Lstat(f.Path)
	if err != nil || !info.Mode().IsRegular() || uint64(info.Size()) != f.Size || !info.ModTime().Equal(f.MTime) {
		return originalChanged
	}
	live, err := fileSum(f.Path)
	if err != nil {
		return originalChanged
	}
	if back, err := fileSum(restored); err != nil || back != live {
		return originalDiffers
	}
	return originalSame
}

func fileSum(p string) (string, error) {
	fh, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer fh.Close()
	h := sha256.New()
	if _, err := io.Copy(h, fh); err != nil {
		return "", err
	}
	return string(h.Sum(nil)), nil
}

// itemWords is one source's result, for the live view.
func itemWords(it state.VerifyItem) string {
	switch {
	case !it.OK:
		return it.Error
	case it.Note != "":
		return it.Note
	}
	return count(it.Files, "file", "files") + ", " + humanBytes(it.Bytes) + " came back intact"
}

// storageWords is the result of one storage in plain words, e.g. "9 sources,
// 87 files, 4.2 GiB came back intact; 31 matched the original files".
func storageWords(items []state.VerifyItem) (bool, string) {
	var fails, untested []string
	tested, files, matched := 0, 0, 0
	var bytes uint64
	for _, it := range items {
		switch {
		case !it.OK:
			fails = append(fails, it.Source+": "+it.Error)
		case it.Note != "":
			untested = append(untested, it.Source+" ("+it.Note+")")
		default:
			tested++
			files, bytes, matched = files+it.Files, bytes+it.Bytes, matched+it.Matched
		}
	}
	if len(fails) > 0 {
		return false, strings.Join(fails, "; ")
	}
	var parts []string
	if tested > 0 {
		p := count(tested, "source", "sources") + ", " + count(files, "file", "files") + ", " + humanBytes(bytes) + " came back intact"
		if matched > 0 {
			p += fmt.Sprintf("; %d matched the original files", matched)
		}
		parts = append(parts, p)
	}
	if len(untested) > 0 {
		parts = append(parts, "not tested: "+strings.Join(untested, ", "))
	}
	if len(parts) == 0 {
		return true, "nothing to test here yet"
	}
	return true, strings.Join(parts, "; ")
}

// count is "1 file" or "n files".
func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
