package attachmentarchive

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"syscall"
	"testing"
	"time"
)

func TestRestoreSizeLimitBoundary(t *testing.T) {
	if !restoreSizeWithinLimit(restoreMaxBytes) {
		t.Fatalf("exact restore limit %d was refused", restoreMaxBytes)
	}
	if restoreSizeWithinLimit(restoreMaxBytes + 1) {
		t.Fatalf("size %d passed restore limit %d", restoreMaxBytes+1, restoreMaxBytes)
	}
}

// eagainReader fails its first eagain reads with EAGAIN, as a non-blocking
// read of a FIFO or a file that is not ready does on Darwin, then serves data.
type eagainReader struct {
	eagain int
	data   string
}

func (r *eagainReader) Read(p []byte) (int, error) {
	if r.eagain > 0 {
		r.eagain--
		return 0, &fs.PathError{Op: "read", Path: "not-ready", Err: syscall.EAGAIN}
	}
	if r.data == "" {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func TestNotReadyWaiterWaitsForData(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got, err := io.ReadAll(notReadyWaiter{ctx: ctx, r: &eagainReader{eagain: 3, data: "payload"}})
	if err != nil || string(got) != "payload" {
		t.Fatalf("read %q, err %v; want the data after EAGAIN, not the EAGAIN", got, err)
	}
}

func TestNotReadyWaiterEndsWithReadContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := io.ReadAll(notReadyWaiter{ctx: ctx, r: &eagainReader{eagain: 1 << 30, data: "never"}})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v; want the read context's deadline, so the caller times out", err)
	}
}
