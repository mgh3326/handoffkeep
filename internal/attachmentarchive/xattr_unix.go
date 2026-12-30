//go:build linux || darwin

package attachmentarchive

import (
	"errors"
	"io/fs"

	"golang.org/x/sys/unix"
)

// SystemAttributes reads extended attributes with getxattr, which takes a path
// and opens nothing.
type SystemAttributes struct{}

// ReadAttribute implements AttributeReader.
func (SystemAttributes) ReadAttribute(name, attribute string) (string, error) {
	// A Drive file id is at most 100 bytes; a longer value is not one.
	buf := make([]byte, 256)
	n, err := unix.Getxattr(name, attribute, buf)
	switch {
	case err == nil:
		return string(buf[:n]), nil
	case errors.Is(err, unix.ERANGE):
		return "", nil
	case errors.Is(err, errnoNoAttribute):
		return "", ErrNoAttribute
	case errors.Is(err, unix.ENOTSUP), errors.Is(err, unix.EOPNOTSUPP):
		return "", ErrAttributesUnsupported
	}
	return "", &fs.PathError{Op: "getxattr", Path: name, Err: err}
}
