//go:build linux || darwin

package attachmentarchive

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSystemAttributes(t *testing.T) {
	dir := t.TempDir()
	var attrs SystemAttributes
	if _, err := attrs.ReadAttribute(filepath.Join(dir, "gone"), DriveIDAttribute); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing file: %v", err)
	}
	name := filepath.Join(dir, "f")
	if err := os.WriteFile(name, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// A plain file has no Drive id: the attribute is absent, or (a Linux name
	// without a namespace) this system cannot have it.
	if _, err := attrs.ReadAttribute(name, DriveIDAttribute); !errors.Is(err, ErrNoAttribute) && !errors.Is(err, ErrAttributesUnsupported) {
		t.Fatalf("plain file: %v", err)
	}
	if err := unix.Setxattr(name, "user.hk-test", []byte("value-1"), 0); err != nil {
		t.Skipf("this filesystem takes no user attributes: %v", err)
	}
	if got, err := attrs.ReadAttribute(name, "user.hk-test"); err != nil || got != "value-1" {
		t.Fatalf("read %q %v", got, err)
	}
	if _, err := attrs.ReadAttribute(name, "user.hk-absent"); !errors.Is(err, ErrNoAttribute) {
		t.Fatalf("absent attribute: %v", err)
	}
}
