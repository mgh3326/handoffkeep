package attachmentarchive

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/client"
)

// fakeClock is a clock that moves only when sleep advances it, so the wait
// tests run without real time.
type fakeClock struct {
	t time.Time
}

func (c *fakeClock) Now() time.Time { return c.t }

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	c.t = c.t.Add(d)
	return nil
}

// archiveRunner builds a runner on the fake clock. readFile and verify stay
// nil for the production defaults unless the test replaces them.
func archiveRunner(api API, opts Options, clock *fakeClock) *runner {
	r := &runner{api: api, opts: opts, now: clock.Now}
	r.ready = &readyWait{now: clock.Now, sleep: clock.Sleep}
	return r
}

// flakyReadFile answers the first fails[p] reads of p with err, then
// delegates to os.ReadFile. calls counts the attempts per path.
type flakyReadFile struct {
	err   error
	fails map[string]int
	calls map[string]int
}

func (f *flakyReadFile) read(p string) ([]byte, error) {
	f.calls[p]++
	if f.fails[p] > 0 {
		f.fails[p]--
		return nil, &fs.PathError{Op: "open", Path: p, Err: f.err}
	}
	return os.ReadFile(p)
}

// flakyVerify answers the first fails calls with err, then delegates to
// verifyFile. calls counts every attempt.
type flakyVerify struct {
	err   error
	fails int
	calls int
}

func (f *flakyVerify) verify(p string, size int64, sha string) (bool, error) {
	f.calls++
	if f.fails > 0 {
		f.fails--
		return false, &fs.PathError{Op: "read", Path: p, Err: f.err}
	}
	return verifyFile(p, size, sha)
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)}
}

// seedManifest writes an existing manifest for taskID holding one unrelated
// entry, so a test can prove the run keeps it.
func seedManifest(t *testing.T, root string, taskID int64) string {
	t.Helper()
	dir := filepath.Join(root, filepath.FromSlash(taskDir(taskID)))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := ManifestEntry{
		SHA256:       strings.Repeat("a", 64),
		Size:         3,
		MIME:         "text/plain",
		OriginalName: "old.bin",
		Path:         "fleet-artifacts/archive/tasks/1/attachments/" + strings.Repeat("a", 64) + "-old.bin",
		ArchivedAt:   time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
		Source:       "hk",
	}
	if err := writeManifest(dir, Manifest{Attachments: []ManifestEntry{old}}); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, ManifestName)
}

// A manifest read that answers not-ready twice and then succeeds adds the
// entry, keeps the existing entries and records the candidate.
func TestManifestNotReadyIsRetried(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EDEADLK, syscall.EAGAIN} {
		t.Run(errno.Error(), func(t *testing.T) {
			dir := archiveRoot(t)
			body := []byte("manifest wait body")
			c := candidate(body, 31, 31, 32)
			api := &fakeAPI{candidates: []client.ArchiveCandidate{c}, bodies: map[string][]byte{c.SHA256: body}}
			stuck := seedManifest(t, dir, 32)
			clock := newFakeClock()
			start := clock.t
			r := archiveRunner(api, Options{Root: dir, Apply: true}, clock)
			flaky := &flakyReadFile{err: errno, fails: map[string]int{stuck: 2}, calls: map[string]int{}}
			r.readFile = flaky.read
			sum, err := r.run(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if sum.Recorded != 1 || len(sum.Failed) != 0 {
				t.Fatalf("summary = %+v", sum)
			}
			if got := flaky.calls[stuck]; got != 3 {
				t.Fatalf("manifest read attempts = %d, want 2 not-ready then 1 success", got)
			}
			if got := clock.t.Sub(start); got != 2*notReadyPoll {
				t.Fatalf("waited %v, want two polls of %v", got, notReadyPoll)
			}
			m := readManifest(t, manifestPath(dir, 31))
			if len(m.Attachments) != 1 || m.Attachments[0].SHA256 != c.SHA256 {
				t.Fatalf("task 31 manifest = %+v", m)
			}
			m = readManifest(t, manifestPath(dir, 32))
			if len(m.Attachments) != 2 {
				t.Fatalf("task 32 manifest lost entries: %+v", m)
			}
			seen := map[string]bool{}
			for _, e := range m.Attachments {
				seen[e.SHA256] = true
			}
			if !seen[c.SHA256] || !seen[strings.Repeat("a", 64)] {
				t.Fatalf("task 32 manifest entries = %+v", m.Attachments)
			}
			for _, call := range api.calls {
				if call == "record:"+c.SHA256 {
					return
				}
			}
			t.Fatalf("candidate was not recorded: %v", api.calls)
		})
	}
}

// A stored copy whose verify read answers not-ready is read again from the
// start, both when the copy was already present and on the read-back after a
// fresh write.
func TestStoredCopyNotReadyIsRetried(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EDEADLK, syscall.EAGAIN} {
		for _, present := range []bool{true, false} {
			name := errno.Error() + "/read-back"
			if present {
				name = errno.Error() + "/present"
			}
			t.Run(name, func(t *testing.T) {
				dir := archiveRoot(t)
				body := []byte("stored copy wait body")
				c := candidate(body, 33)
				api := &fakeAPI{candidates: []client.ArchiveCandidate{c}, bodies: map[string][]byte{c.SHA256: body}}
				if present {
					abs := filepath.Join(dir, filepath.FromSlash(storedPath(c)))
					if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(abs, body, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				clock := newFakeClock()
				r := archiveRunner(api, Options{Root: dir, Apply: true}, clock)
				flaky := &flakyVerify{err: errno, fails: 2}
				r.verify = flaky.verify
				sum, err := r.run(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				if sum.Recorded != 1 || len(sum.Failed) != 0 {
					t.Fatalf("summary = %+v", sum)
				}
				if flaky.calls != 3 {
					t.Fatalf("verify attempts = %d, want 2 not-ready then 1 success", flaky.calls)
				}
				if present && sum.AlreadyPresent != 1 || !present && sum.Copied != 1 {
					t.Fatalf("summary = %+v", sum)
				}
			})
		}
	}
}

// A manifest that never becomes ready fails with manifest_failed after the
// per-file bound on the fake clock; the next candidate is still processed,
// nothing is recorded for the failed one and the manifest bytes are
// unchanged.
func TestNeverReadyManifestFailsAtPerFileBound(t *testing.T) {
	dir := archiveRoot(t)
	body1 := []byte("first never ready")
	body2 := []byte("second ready")
	c1 := candidate(body1, 41)
	c2 := candidate(body2, 42)
	api := &fakeAPI{candidates: []client.ArchiveCandidate{c1, c2}, bodies: map[string][]byte{c1.SHA256: body1, c2.SHA256: body2}}
	stuck := seedManifest(t, dir, 41)
	before, err := os.ReadFile(stuck)
	if err != nil {
		t.Fatal(err)
	}
	clock := newFakeClock()
	start := clock.t
	r := archiveRunner(api, Options{Root: dir, Apply: true}, clock)
	flaky := &flakyReadFile{err: syscall.EDEADLK, fails: map[string]int{stuck: 1 << 30}, calls: map[string]int{}}
	r.readFile = flaky.read
	sum, err := r.run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Failed) != 1 || sum.Failed[0].SHA256 != c1.SHA256 || sum.Failed[0].Reason != ReasonManifestFailed {
		t.Fatalf("summary = %+v", sum)
	}
	if sum.Recorded != 1 {
		t.Fatalf("the next candidate was not recorded: %+v", sum)
	}
	for _, call := range api.calls {
		if call == "record:"+c1.SHA256 {
			t.Fatalf("the failed candidate was recorded: %v", api.calls)
		}
	}
	if got := clock.t.Sub(start); got != notReadyPerFile {
		t.Fatalf("waited %v, want the per-file bound %v", got, notReadyPerFile)
	}
	if flaky.calls[stuck] < 2 {
		t.Fatalf("manifest read attempts = %d, want retries", flaky.calls[stuck])
	}
	after, err := os.ReadFile(stuck)
	if err != nil || string(after) != string(before) {
		t.Fatalf("the manifest changed: %q err=%v", after, err)
	}
}

// Many never-ready files wait at most the per-run bound on the fake clock;
// once it is used up a not-ready file fails at once.
func TestNeverReadyFilesHitRunBound(t *testing.T) {
	dir := archiveRoot(t)
	const n = 10
	var cs []client.ArchiveCandidate
	bodies := map[string][]byte{}
	fails := map[string]int{}
	calls := map[string]int{}
	for i := 0; i < n; i++ {
		body := []byte(fmt.Sprintf("never ready body %d", i))
		c := candidate(body, int64(100+i))
		cs = append(cs, c)
		bodies[c.SHA256] = body
		fails[manifestPath(dir, c.TaskID)] = 1 << 30
	}
	api := &fakeAPI{candidates: cs, bodies: bodies}
	clock := newFakeClock()
	start := clock.t
	r := archiveRunner(api, Options{Root: dir, Apply: true}, clock)
	r.readFile = (&flakyReadFile{err: syscall.EDEADLK, fails: fails, calls: calls}).read
	sum, err := r.run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := clock.t.Sub(start); got != notReadyPerRun {
		t.Fatalf("waited %v, want the per-run bound %v", got, notReadyPerRun)
	}
	if len(sum.Failed) != n || sum.Recorded != 0 {
		t.Fatalf("summary = %+v", sum)
	}
	for _, f := range sum.Failed {
		if f.Reason != ReasonManifestFailed {
			t.Fatalf("failure = %+v", f)
		}
	}
	// The first files each wait their per-file bound; once the run bound is
	// spent a not-ready file fails on its first read.
	late := manifestPath(dir, 109)
	if calls[late] != 1 {
		t.Fatalf("a file after the run bound was read %d times, want 1", calls[late])
	}
}

// A cancelled context ends a wait without another try.
func TestCancelledContextEndsWait(t *testing.T) {
	dir := archiveRoot(t)
	body := []byte("cancel the wait")
	c := candidate(body, 51)
	api := &fakeAPI{candidates: []client.ArchiveCandidate{c}, bodies: map[string][]byte{c.SHA256: body}}
	stuck := seedManifest(t, dir, 51)
	ctx, cancel := context.WithCancel(context.Background())
	clock := newFakeClock()
	r := archiveRunner(api, Options{Root: dir, Apply: true}, clock)
	calls := 0
	r.readFile = func(p string) ([]byte, error) {
		calls++
		if p == stuck {
			cancel()
			return nil, &fs.PathError{Op: "open", Path: p, Err: syscall.EDEADLK}
		}
		return os.ReadFile(p)
	}
	sum, err := r.run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("manifest read attempts = %d, want the wait to end before a retry", calls)
	}
	if len(sum.Failed) != 1 || sum.Failed[0].Reason != ReasonManifestFailed {
		t.Fatalf("summary = %+v", sum)
	}
}

// A malformed manifest fails at once: no wait, no retry, bytes unchanged.
func TestMalformedManifestFailsAtOnce(t *testing.T) {
	dir := archiveRoot(t)
	body := []byte("malformed manifest body")
	c := candidate(body, 61)
	api := &fakeAPI{candidates: []client.ArchiveCandidate{c}, bodies: map[string][]byte{c.SHA256: body}}
	mdir := filepath.Join(dir, filepath.FromSlash(taskDir(61)))
	if err := os.MkdirAll(mdir, 0o755); err != nil {
		t.Fatal(err)
	}
	stuck := filepath.Join(mdir, ManifestName)
	if err := os.WriteFile(stuck, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	clock := newFakeClock()
	start := clock.t
	r := archiveRunner(api, Options{Root: dir, Apply: true}, clock)
	flaky := &flakyReadFile{calls: map[string]int{}}
	r.readFile = flaky.read
	sum, err := r.run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Failed) != 1 || sum.Failed[0].Reason != ReasonManifestFailed || !strings.Contains(sum.Failed[0].Detail, "manifest_unreadable") {
		t.Fatalf("summary = %+v", sum)
	}
	if flaky.calls[stuck] != 1 {
		t.Fatalf("manifest read attempts = %d, want 1", flaky.calls[stuck])
	}
	if got := clock.t.Sub(start); got != 0 {
		t.Fatalf("waited %v on a malformed manifest", got)
	}
	after, err := os.ReadFile(stuck)
	if err != nil || string(after) != "{not json" {
		t.Fatalf("the malformed manifest changed: %q err=%v", after, err)
	}
}

// A permission error on the manifest read fails at once: no wait, no retry.
func TestPermissionErrorFailsAtOnce(t *testing.T) {
	dir := archiveRoot(t)
	body := []byte("permission denied body")
	c := candidate(body, 71)
	api := &fakeAPI{candidates: []client.ArchiveCandidate{c}, bodies: map[string][]byte{c.SHA256: body}}
	stuck := seedManifest(t, dir, 71)
	clock := newFakeClock()
	start := clock.t
	r := archiveRunner(api, Options{Root: dir, Apply: true}, clock)
	flaky := &flakyReadFile{err: fs.ErrPermission, fails: map[string]int{stuck: 1 << 30}, calls: map[string]int{}}
	r.readFile = flaky.read
	sum, err := r.run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Failed) != 1 || sum.Failed[0].Reason != ReasonManifestFailed {
		t.Fatalf("summary = %+v", sum)
	}
	if flaky.calls[stuck] != 1 {
		t.Fatalf("manifest read attempts = %d, want 1", flaky.calls[stuck])
	}
	if got := clock.t.Sub(start); got != 0 {
		t.Fatalf("waited %v on a permission error", got)
	}
}
