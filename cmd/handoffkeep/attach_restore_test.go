package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/attachmentarchive"
)

type restoreReply struct {
	status   int
	location string
	code     string
}

type restoreRecorder struct {
	mu      sync.Mutex
	replies map[string]restoreReply
	gets    []string
	puts    []recordedRestore
}

type recordedRestore struct {
	name string
	mime string
	ref  string
	body []byte
}

func (r *restoreRecorder) handler(w http.ResponseWriter, req *http.Request) {
	sha := strings.TrimPrefix(req.URL.Path, "/v1/attachments/")
	r.mu.Lock()
	defer r.mu.Unlock()
	if req.Method == http.MethodGet {
		r.gets = append(r.gets, sha)
		reply := r.replies[sha]
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(reply.status)
		switch reply.status {
		case http.StatusOK:
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = io.WriteString(w, "unused hot body")
		case http.StatusGone:
			_, _ = fmt.Fprintf(w, `{"error":"attachment_archived","sha256":%q,"location":%q}`, sha, reply.location)
		case http.StatusNotFound:
			_, _ = io.WriteString(w, `{"error":"not_found"}`)
		default:
			code := reply.code
			if code == "" {
				code = "internal_error"
			}
			_, _ = fmt.Fprintf(w, `{"error":%q}`, code)
		}
		return
	}
	if req.Method == http.MethodPut && req.URL.Path == "/v1/attachments" {
		b, _ := io.ReadAll(req.Body)
		r.puts = append(r.puts, recordedRestore{name: req.Header.Get("X-HK-Name"), mime: req.Header.Get("Content-Type"), ref: req.Header.Get("X-HK-Ref"), body: b})
		w.Header().Set("Content-Type", "application/json")
		if r.replies["put"].status != 0 && r.replies["put"].status != http.StatusCreated {
			w.WriteHeader(r.replies["put"].status)
			_, _ = fmt.Fprintf(w, `{"error":%q}`, r.replies["put"].code)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"attachment":{"sha256":"ok"},"created":true}`)
		return
	}
	http.NotFound(w, req)
}

func restoreSHA(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func makeRestoreRoot(t *testing.T, task int64, entries map[string]struct {
	data []byte
	name string
	mime string
	path string
}) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, attachmentarchive.MarkerFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := attachmentarchive.Manifest{}
	for sha, item := range entries {
		rel := item.path
		if rel == "" {
			rel = filepath.ToSlash(filepath.Join("fleet-artifacts/archive/tasks", fmt.Sprint(task), "attachments", sha+"-"+item.name))
		}
		manifest.Attachments = append(manifest.Attachments, attachmentarchive.ManifestEntry{SHA256: sha, Size: int64(len(item.data)), MIME: item.mime, OriginalName: item.name, Path: rel})
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, filepath.FromSlash(rel))), 0o755); err != nil {
			t.Fatal(err)
		}
		if item.data != nil {
			if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(rel)), item.data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	manifestPath := filepath.Join(root, "fleet-artifacts/archive/tasks", fmt.Sprint(task), attachmentarchive.ManifestName)
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func runRestore(t *testing.T, server *httptest.Server, root string, digests []string, flags ...string) (string, error) {
	t.Helper()
	args := []string{"attach", "restore", "--url", server.URL, "--token", "fixture", "--root", root, "--task", "77"}
	args = append(args, flags...)
	args = append(args, digests...)
	var out bytes.Buffer
	err := run(args, &out, io.Discard)
	return out.String(), err
}

func archiveSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	got := map[string]string{}
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			got[key] = "symlink:" + target
		} else if info.Mode().IsRegular() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			got[key] = fmt.Sprintf("%o:%x", info.Mode().Perm(), b)
		} else {
			got[key] = fmt.Sprintf("mode:%o", info.Mode())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func requireUnchangedArchive(t *testing.T, before, after map[string]string) {
	t.Helper()
	if !mapsEqual(before, after) {
		t.Fatalf("archive tree changed: before=%v after=%v", before, after)
	}
}

func requireRestoreExitOne(t *testing.T, err error) {
	t.Helper()
	var exit exitCodeError
	if !errors.As(err, &exit) || exit.code != 1 {
		t.Fatalf("err=%v, want exit code 1", err)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestAttachRestoreDryRunAndApply(t *testing.T) {
	data := []byte("archived bytes")
	sha := restoreSHA(data)
	location := filepath.ToSlash(filepath.Join("fleet-artifacts/archive/tasks/42/attachments", sha+"-original.txt"))
	root := makeRestoreRoot(t, 77, map[string]struct {
		data []byte
		name string
		mime string
		path string
	}{sha: {data: data, name: "original.txt", mime: "text/plain", path: location}})
	storageManifestDir := filepath.Join(root, "fleet-artifacts/archive/tasks/42")
	if err := os.MkdirAll(storageManifestDir, 0o700); err != nil {
		t.Fatal(err)
	}
	storageManifest, err := json.Marshal(attachmentarchive.Manifest{Attachments: []attachmentarchive.ManifestEntry{{SHA256: sha, Size: int64(len(data)), MIME: "text/plain", OriginalName: "original.txt", Path: location}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storageManifestDir, attachmentarchive.ManifestName), storageManifest, 0o600); err != nil {
		t.Fatal(err)
	}
	recorder := &restoreRecorder{replies: map[string]restoreReply{sha: {status: http.StatusGone, location: location}}}
	server := httptest.NewServer(http.HandlerFunc(recorder.handler))
	defer server.Close()

	before := archiveSnapshot(t, root)
	out, err := runRestore(t, server, root, []string{sha})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	var dry attachmentarchive.RestoreSummary
	if err := json.Unmarshal([]byte(out), &dry); err != nil {
		t.Fatalf("dry summary %q: %v", out, err)
	}
	if !dry.DryRun || dry.Requested != 1 || dry.Restored != 0 || dry.AlreadyHot != 0 || len(dry.Planned) != 1 || dry.Planned[0] != sha || len(recorder.puts) != 0 {
		t.Fatalf("dry summary=%+v puts=%d", dry, len(recorder.puts))
	}
	requireUnchangedArchive(t, before, archiveSnapshot(t, root))

	var appliedOut bytes.Buffer
	err = run([]string{"attach", "restore", sha, "--apply", "--task", "77", "--root", root, "--url", server.URL, "--token", "fixture"}, &appliedOut, io.Discard)
	if err != nil {
		t.Fatalf("apply: %v (%s)", err, appliedOut.String())
	}
	var applied attachmentarchive.RestoreSummary
	if err := json.Unmarshal(appliedOut.Bytes(), &applied); err != nil {
		t.Fatalf("apply summary %q: %v", appliedOut.String(), err)
	}
	if applied.DryRun || applied.Restored != 1 || len(applied.Failed) != 0 || len(recorder.puts) != 1 {
		t.Fatalf("apply summary=%+v puts=%+v", applied, recorder.puts)
	}
	put := recorder.puts[0]
	if put.name != "original.txt" || put.mime != "text/plain" || put.ref != "task:77" || !bytes.Equal(put.body, data) {
		t.Fatalf("put metadata/content=%+v", put)
	}
	requireUnchangedArchive(t, before, archiveSnapshot(t, root))
}

func TestAttachRestoreAlreadyHotAndContinueAfterFailure(t *testing.T) {
	one, two, three := []byte("one"), []byte("two"), []byte("three")
	sha1, sha2, sha3 := restoreSHA(one), restoreSHA(two), restoreSHA(three)
	loc1 := filepath.ToSlash(filepath.Join("fleet-artifacts/archive/tasks/77/attachments", sha1+"-one.txt"))
	loc3 := filepath.ToSlash(filepath.Join("fleet-artifacts/archive/tasks/77/attachments", sha3+"-three.txt"))
	root := makeRestoreRoot(t, 77, map[string]struct {
		data []byte
		name string
		mime string
		path string
	}{sha1: {data: one, name: "one.txt", mime: "text/plain", path: loc1}, sha3: {data: three, name: "three.txt", mime: "text/plain", path: loc3}})
	recorder := &restoreRecorder{replies: map[string]restoreReply{
		sha1: {status: http.StatusGone, location: loc1},
		sha2: {status: http.StatusInternalServerError, code: "internal_error"},
		sha3: {status: http.StatusGone, location: loc3},
	}}
	server := httptest.NewServer(http.HandlerFunc(recorder.handler))
	defer server.Close()
	before := archiveSnapshot(t, root)
	out, err := runRestore(t, server, root, []string{sha1, sha2, sha3}, "--apply")
	var exit exitCodeError
	if !errors.As(err, &exit) || exit.code != 1 {
		t.Fatalf("err=%v want exit 1", err)
	}
	var sum attachmentarchive.RestoreSummary
	if err := json.Unmarshal([]byte(out), &sum); err != nil {
		t.Fatalf("summary %q: %v", out, err)
	}
	if sum.Restored != 2 || len(sum.Failed) != 1 || sum.Failed[0].SHA256 != sha2 || sum.Failed[0].Reason != attachmentarchive.RestoreLookupFailed || len(recorder.puts) != 2 {
		t.Fatalf("summary=%+v puts=%d", sum, len(recorder.puts))
	}
	if got := strings.Join(recorder.gets, ","); got != strings.Join([]string{sha1, sha2, sha3}, ",") {
		t.Fatalf("lookup order=%s", got)
	}

	recorder.replies[sha1] = restoreReply{status: http.StatusOK}
	out, err = runRestore(t, server, root, []string{sha1})
	if err != nil {
		t.Fatalf("already hot: %v", err)
	}
	if !strings.Contains(out, `"already_hot":1`) || len(recorder.puts) != 2 {
		t.Fatalf("already-hot summary=%q puts=%d", out, len(recorder.puts))
	}
	recorder.replies[sha1] = restoreReply{status: http.StatusNotFound}
	out, err = runRestore(t, server, root, []string{sha1})
	requireRestoreExitOne(t, err)
	var missing attachmentarchive.RestoreSummary
	if err := json.Unmarshal([]byte(out), &missing); err != nil {
		t.Fatalf("not-found summary %q: %v", out, err)
	}
	if len(missing.Failed) != 1 || missing.Failed[0].Reason != attachmentarchive.RestoreNotFound {
		t.Fatalf("not-found summary=%+v", missing)
	}
	requireUnchangedArchive(t, before, archiveSnapshot(t, root))
}

func TestAttachRestoreRejectsLocationsManifestAndBytes(t *testing.T) {
	data := []byte("right bytes")
	sha := restoreSHA(data)
	other := strings.Repeat("b", 64)
	valid := filepath.ToSlash(filepath.Join("fleet-artifacts/archive/tasks/77/attachments", sha+"-x.txt"))
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "outside.txt")
	if err := os.WriteFile(outsideFile, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		location string
		setup    func(*testing.T, string)
		want     string
	}{
		{name: "dotdot", location: "fleet-artifacts/archive/tasks/77/attachments/../../../../outside", want: attachmentarchive.RestoreLocationRefused},
		{name: "absolute", location: "/tmp/" + sha + "-x.txt", want: attachmentarchive.RestoreLocationRefused},
		{name: "other digest", location: filepath.ToSlash(filepath.Join("fleet-artifacts/archive/tasks/77/attachments", other+"-x.txt")), want: attachmentarchive.RestoreLocationRefused},
		{name: "missing manifest", location: valid, setup: func(t *testing.T, root string) {
			_ = os.Remove(filepath.Join(root, "fleet-artifacts/archive/tasks/77/manifest.json"))
		}, want: attachmentarchive.RestoreManifestFailed},
		{name: "mismatched bytes", location: valid, setup: func(t *testing.T, root string) {
			p := filepath.Join(root, filepath.FromSlash(valid))
			if err := os.WriteFile(p, []byte("different"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, want: attachmentarchive.RestoreFileMismatch},
		{name: "longer than manifest size", location: valid, setup: func(t *testing.T, root string) {
			p := filepath.Join(root, filepath.FromSlash(valid))
			if err := os.WriteFile(p, append(bytes.Clone(data), []byte("extra")...), 0o600); err != nil {
				t.Fatal(err)
			}
		}, want: attachmentarchive.RestoreFileMismatch},
		{name: "directory read", location: valid, setup: func(t *testing.T, root string) {
			p := filepath.Join(root, filepath.FromSlash(valid))
			_ = os.Remove(p)
			if err := os.Mkdir(p, 0o700); err != nil {
				t.Fatal(err)
			}
		}, want: attachmentarchive.RestoreReadFailed},
		{name: "symlink escape", location: valid, setup: func(t *testing.T, root string) {
			p := filepath.Join(root, filepath.FromSlash(valid))
			_ = os.Remove(p)
			if err := os.Symlink(outsideFile, p); err != nil {
				t.Fatal(err)
			}
		}, want: attachmentarchive.RestoreLocationRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := makeRestoreRoot(t, 77, map[string]struct {
				data             []byte
				name, mime, path string
			}{sha: {data: data, name: "x.txt", mime: "text/plain", path: valid}})
			if tc.setup != nil {
				tc.setup(t, root)
			}
			recorder := &restoreRecorder{replies: map[string]restoreReply{sha: {status: http.StatusGone, location: tc.location}}}
			server := httptest.NewServer(http.HandlerFunc(recorder.handler))
			defer server.Close()
			before := archiveSnapshot(t, root)
			out, err := runRestore(t, server, root, []string{sha})
			requireRestoreExitOne(t, err)
			var sum attachmentarchive.RestoreSummary
			if err := json.Unmarshal([]byte(out), &sum); err != nil {
				t.Fatalf("summary %q: %v", out, err)
			}
			if len(sum.Failed) != 1 || sum.Failed[0].Reason != tc.want {
				t.Fatalf("summary=%+v, want %s", sum, tc.want)
			}
			requireUnchangedArchive(t, before, archiveSnapshot(t, root))
		})
	}
}

func TestAttachRestoreArgumentErrorsMakeNoRequest(t *testing.T) {
	data := []byte("archived")
	sha := restoreSHA(data)
	root := makeRestoreRoot(t, 77, map[string]struct {
		data             []byte
		name, mime, path string
	}{sha: {data: data, name: "a.txt", mime: "text/plain"}})
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		http.Error(w, "unexpected", http.StatusInternalServerError)
	}))
	defer server.Close()
	before := archiveSnapshot(t, root)
	for _, args := range [][]string{{"not-a-sha"}, {sha, sha}} {
		full := []string{"attach", "restore", "--url", server.URL, "--token", "fixture", "--root", root, "--task", "77"}
		full = append(full, args...)
		if err := run(full, io.Discard, io.Discard); err == nil {
			t.Fatalf("args %v accepted", args)
		}
	}
	full := []string{"attach", "restore", "--url", server.URL, "--token", "fixture", "--root", root, "--task", "0", sha}
	if err := run(full, io.Discard, io.Discard); err == nil {
		t.Fatal("bad task accepted")
	}
	if requests != 0 {
		t.Fatalf("made %d API requests", requests)
	}
	requireUnchangedArchive(t, before, archiveSnapshot(t, root))
}

// openFIFOWriter returns a writer on fifo that is already connected. A blocking
// open of a FIFO waits for a reader, so a test that opens the writer in a
// goroutine can wait for ever if the restore has not opened its reader yet.
// The helper holds a non-blocking reader (the gate) open first, so the writer's
// open completes whatever the order of events. The caller closes the gate when
// it is done with the writer's reader side; t.Cleanup closes it otherwise.
func openFIFOWriter(t *testing.T, fifo string) (*os.File, func()) {
	t.Helper()
	gate, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	closeGate := func() { once.Do(func() { _ = gate.Close() }) }
	t.Cleanup(closeGate)
	type opened struct {
		f   *os.File
		err error
	}
	connected := make(chan opened, 1)
	go func() {
		f, err := os.OpenFile(fifo, os.O_WRONLY, 0)
		connected <- opened{f: f, err: err}
	}()
	select {
	case got := <-connected:
		if got.err != nil {
			t.Fatal(got.err)
		}
		return got.f, closeGate
	case <-time.After(5 * time.Second):
		t.Fatal("writer did not connect while a reader was open")
		return nil, nil
	}
}

func TestAttachRestoreReadTimeoutContinues(t *testing.T) {
	blockedData := []byte("never written")
	blockedSHA := restoreSHA(blockedData)
	nextData := []byte("next file")
	nextSHA := restoreSHA(nextData)
	blockedPath := filepath.ToSlash(filepath.Join("fleet-artifacts/archive/tasks/77/attachments", blockedSHA+"-blocked.bin"))
	nextPath := filepath.ToSlash(filepath.Join("fleet-artifacts/archive/tasks/77/attachments", nextSHA+"-next.txt"))
	root := makeRestoreRoot(t, 77, map[string]struct {
		data             []byte
		name, mime, path string
	}{
		blockedSHA: {data: nil, name: "blocked.bin", mime: "application/octet-stream", path: blockedPath},
		nextSHA:    {data: nextData, name: "next.txt", mime: "text/plain", path: nextPath},
	})
	fifo := filepath.Join(root, filepath.FromSlash(blockedPath))
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	recorder := &restoreRecorder{replies: map[string]restoreReply{blockedSHA: {status: http.StatusGone, location: blockedPath}, nextSHA: {status: http.StatusGone, location: nextPath}}}
	server := httptest.NewServer(http.HandlerFunc(recorder.handler))
	defer server.Close()
	writer, _ := openFIFOWriter(t, fifo)
	defer writer.Close()
	before := archiveSnapshot(t, root)
	out, err := runRestore(t, server, root, []string{blockedSHA, nextSHA}, "--read-timeout", "30ms", "--apply")
	requireRestoreExitOne(t, err)
	var sum attachmentarchive.RestoreSummary
	if err := json.Unmarshal([]byte(out), &sum); err != nil {
		t.Fatalf("summary %q: %v", out, err)
	}
	if sum.Restored != 1 || len(sum.Failed) != 1 || sum.Failed[0].Reason != attachmentarchive.RestoreReadTimeout || sum.Failed[0].SHA256 != blockedSHA {
		t.Fatalf("summary=%+v", sum)
	}
	requireUnchangedArchive(t, before, archiveSnapshot(t, root))
}

func TestAttachRestoreBlockedManifestTimesOutAndContinues(t *testing.T) {
	data := []byte("archived but manifest is blocked")
	sha := restoreSHA(data)
	hotSHA := restoreSHA([]byte("already hot"))
	location := filepath.ToSlash(filepath.Join("fleet-artifacts/archive/tasks/77/attachments", sha+"-blocked.txt"))
	root := makeRestoreRoot(t, 77, map[string]struct {
		data             []byte
		name, mime, path string
	}{sha: {data: data, name: "blocked.txt", mime: "text/plain", path: location}})
	manifestPath := filepath.Join(root, "fleet-artifacts/archive/tasks/77/manifest.json")
	if err := os.Remove(manifestPath); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(manifestPath, 0o600); err != nil {
		t.Fatal(err)
	}
	recorder := &restoreRecorder{replies: map[string]restoreReply{sha: {status: http.StatusGone, location: location}, hotSHA: {status: http.StatusOK}}}
	server := httptest.NewServer(http.HandlerFunc(recorder.handler))
	defer server.Close()
	writer, _ := openFIFOWriter(t, manifestPath)
	defer writer.Close()
	before := archiveSnapshot(t, root)
	out, err := runRestore(t, server, root, []string{sha, hotSHA}, "--read-timeout", "30ms")
	requireRestoreExitOne(t, err)
	var sum attachmentarchive.RestoreSummary
	if err := json.Unmarshal([]byte(out), &sum); err != nil {
		t.Fatalf("summary %q: %v", out, err)
	}
	if sum.AlreadyHot != 1 || len(sum.Failed) != 1 || sum.Failed[0].SHA256 != sha || sum.Failed[0].Reason != attachmentarchive.RestoreReadTimeout {
		t.Fatalf("summary=%+v", sum)
	}
	requireUnchangedArchive(t, before, archiveSnapshot(t, root))
}

func TestAttachRestoreManifestFIFOWithoutWriterDoesNotBlockBatch(t *testing.T) {
	data := []byte("archived bytes")
	sha := restoreSHA(data)
	hotSHA := restoreSHA([]byte("already hot"))
	location := filepath.ToSlash(filepath.Join("fleet-artifacts/archive/tasks/77/attachments", sha+"-fifo.txt"))
	root := makeRestoreRoot(t, 77, map[string]struct {
		data             []byte
		name, mime, path string
	}{sha: {data: data, name: "fifo.txt", mime: "text/plain", path: location}})
	manifestPath := filepath.Join(root, "fleet-artifacts/archive/tasks/77/manifest.json")
	if err := os.Remove(manifestPath); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(manifestPath, 0o600); err != nil {
		t.Fatal(err)
	}
	recorder := &restoreRecorder{replies: map[string]restoreReply{sha: {status: http.StatusGone, location: location}, hotSHA: {status: http.StatusOK}}}
	server := httptest.NewServer(http.HandlerFunc(recorder.handler))
	defer server.Close()
	before := archiveSnapshot(t, root)
	type restoreResult struct {
		out string
		err error
	}
	finished := make(chan restoreResult, 1)
	go func() {
		args := []string{"attach", "restore", "--url", server.URL, "--token", "fixture", "--root", root, "--task", "77", "--read-timeout", "50ms", sha, hotSHA}
		var output bytes.Buffer
		err := run(args, &output, io.Discard)
		finished <- restoreResult{out: output.String(), err: err}
	}()
	select {
	case got := <-finished:
		requireRestoreExitOne(t, got.err)
		var sum attachmentarchive.RestoreSummary
		if err := json.Unmarshal([]byte(got.out), &sum); err != nil {
			t.Fatalf("summary %q: %v", got.out, err)
		}
		if sum.AlreadyHot != 1 || len(sum.Failed) != 1 || sum.Failed[0].SHA256 != sha || sum.Failed[0].Reason != attachmentarchive.RestoreManifestFailed {
			t.Fatalf("summary=%+v", sum)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("restore batch blocked opening a manifest FIFO without a writer")
	}
	requireUnchangedArchive(t, before, archiveSnapshot(t, root))
}

func TestAttachRestoreStopsAtManifestSizePlusOne(t *testing.T) {
	data := []byte("short manifest size")
	sha := restoreSHA(data)
	location := filepath.ToSlash(filepath.Join("fleet-artifacts/archive/tasks/77/attachments", sha+"-stream.bin"))
	root := makeRestoreRoot(t, 77, map[string]struct {
		data             []byte
		name, mime, path string
	}{sha: {data: data, name: "stream.bin", mime: "application/octet-stream", path: location}})
	fifo := filepath.Join(root, filepath.FromSlash(location))
	if err := os.Remove(fifo); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	recorder := &restoreRecorder{replies: map[string]restoreReply{sha: {status: http.StatusGone, location: location}}}
	server := httptest.NewServer(http.HandlerFunc(recorder.handler))
	defer server.Close()
	writer, closeGate := openFIFOWriter(t, fifo)
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		defer writer.Close()
		chunk := bytes.Repeat([]byte("x"), 1024)
		for {
			if _, err := writer.Write(chunk); err != nil {
				return
			}
		}
	}()
	before := archiveSnapshot(t, root)
	out, err := runRestore(t, server, root, []string{sha}, "--read-timeout", "1s")
	// The writer blocks on a full pipe until the gate closes; closing it ends the writer.
	closeGate()
	select {
	case <-writerDone:
	case <-time.After(10 * time.Second):
		t.Fatal("writer stayed blocked after the restore returned and the gate closed")
	}
	requireRestoreExitOne(t, err)
	var sum attachmentarchive.RestoreSummary
	if err := json.Unmarshal([]byte(out), &sum); err != nil {
		t.Fatalf("summary %q: %v", out, err)
	}
	if len(sum.Failed) != 1 || sum.Failed[0].Reason != attachmentarchive.RestoreFileMismatch {
		t.Fatalf("summary=%+v", sum)
	}
	requireUnchangedArchive(t, before, archiveSnapshot(t, root))
}

func TestAttachRestoreOversizeManifestRefusesBeforeOpeningFile(t *testing.T) {
	sha := strings.Repeat("a", 64)
	location := filepath.ToSlash(filepath.Join("fleet-artifacts/archive/tasks/77/attachments", sha+"-oversize.bin"))
	root := makeRestoreRoot(t, 77, map[string]struct {
		data             []byte
		name, mime, path string
	}{sha: {name: "oversize.bin", mime: "application/octet-stream", path: location}})
	manifestPath := filepath.Join(root, "fleet-artifacts/archive/tasks/77/manifest.json")
	manifest := attachmentarchive.Manifest{Attachments: []attachmentarchive.ManifestEntry{{SHA256: sha, Size: (64 << 20) + 1, MIME: "application/octet-stream", OriginalName: "oversize.bin", Path: location}}}
	content, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, content, 0o600); err != nil {
		t.Fatal(err)
	}
	recorder := &restoreRecorder{replies: map[string]restoreReply{sha: {status: http.StatusGone, location: location}}}
	server := httptest.NewServer(http.HandlerFunc(recorder.handler))
	defer server.Close()
	before := archiveSnapshot(t, root)
	for _, apply := range []bool{false, true} {
		flags := []string{}
		if apply {
			flags = append(flags, "--apply")
		}
		out, err := runRestore(t, server, root, []string{sha}, flags...)
		requireRestoreExitOne(t, err)
		var sum attachmentarchive.RestoreSummary
		if err := json.Unmarshal([]byte(out), &sum); err != nil {
			t.Fatalf("summary %q: %v", out, err)
		}
		if len(sum.Failed) != 1 || sum.Failed[0].Reason != "file_too_large" {
			t.Fatalf("summary=%+v", sum)
		}
	}
	if len(recorder.puts) != 0 {
		t.Fatalf("oversized file uploaded %d times", len(recorder.puts))
	}
	requireUnchangedArchive(t, before, archiveSnapshot(t, root))
}

func TestAttachRestoreRefusalReportsCode(t *testing.T) {
	data := []byte("restore refusal")
	sha := restoreSHA(data)
	location := filepath.ToSlash(filepath.Join("fleet-artifacts/archive/tasks/77/attachments", sha+"-refuse.txt"))
	root := makeRestoreRoot(t, 77, map[string]struct {
		data             []byte
		name, mime, path string
	}{sha: {data: data, name: "refuse.txt", mime: "text/plain", path: location}})
	recorder := &restoreRecorder{replies: map[string]restoreReply{sha: {status: http.StatusGone, location: location}, "put": {status: http.StatusConflict, code: "attachment_archived"}}}
	server := httptest.NewServer(http.HandlerFunc(recorder.handler))
	defer server.Close()
	before := archiveSnapshot(t, root)
	dryOut, dryErr := runRestore(t, server, root, []string{sha})
	if dryErr != nil {
		t.Fatalf("dry run: %v", dryErr)
	}
	var dry attachmentarchive.RestoreSummary
	if err := json.Unmarshal([]byte(dryOut), &dry); err != nil {
		t.Fatalf("dry summary %q: %v", dryOut, err)
	}
	if len(dry.Planned) != 1 || dry.Planned[0] != sha || len(recorder.puts) != 0 {
		t.Fatalf("dry summary=%+v puts=%d", dry, len(recorder.puts))
	}
	out, err := runRestore(t, server, root, []string{sha}, "--apply")
	requireRestoreExitOne(t, err)
	var sum attachmentarchive.RestoreSummary
	if err := json.Unmarshal([]byte(out), &sum); err != nil {
		t.Fatalf("summary %q: %v", out, err)
	}
	if len(sum.Failed) != 1 || sum.Failed[0].Reason != attachmentarchive.RestoreRefused || sum.Failed[0].Detail != "attachment_archived" {
		t.Fatalf("summary=%+v", sum)
	}
	requireUnchangedArchive(t, before, archiveSnapshot(t, root))
}

func TestAttachRestoreReadTimeoutDefault(t *testing.T) {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	got := fs.Duration("read-timeout", 5*time.Minute, "")
	if *got != 5*time.Minute {
		t.Fatalf("default read timeout=%s", *got)
	}
}
