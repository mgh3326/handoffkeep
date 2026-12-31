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

// notReadyReader fails its first fails reads with errno, as a non-blocking
// read of a FIFO or a file that is not ready does on Darwin, then serves
// data.
type notReadyReader struct {
	fails int
	errno syscall.Errno
	data  string
}

func (r *notReadyReader) Read(p []byte) (int, error) {
	if r.fails > 0 {
		r.fails--
		return 0, &fs.PathError{Op: "read", Path: "not-ready", Err: r.errno}
	}
	if r.data == "" {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func TestNotReadyWaiterWaitsForData(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EAGAIN, syscall.EDEADLK} {
		t.Run(errno.Error(), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			got, err := io.ReadAll(notReadyWaiter{ctx: ctx, r: &notReadyReader{fails: 3, errno: errno, data: "payload"}})
			if err != nil || string(got) != "payload" {
				t.Fatalf("read %q, err %v; want the data after %s, not the error", got, err, errno)
			}
		})
	}
}

func TestNotReadyWaiterEndsWithReadContext(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EAGAIN, syscall.EDEADLK} {
		t.Run(errno.Error(), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
			defer cancel()
			_, err := io.ReadAll(notReadyWaiter{ctx: ctx, r: &notReadyReader{fails: 1 << 30, errno: errno, data: "never"}})
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("err %v; want the read context's deadline, so the caller times out", err)
			}
		})
	}
}
