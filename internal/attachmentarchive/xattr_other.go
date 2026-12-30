//go:build !linux && !darwin

package attachmentarchive

// SystemAttributes is the reader on a system without getxattr.
type SystemAttributes struct{}

// ReadAttribute implements AttributeReader.
func (SystemAttributes) ReadAttribute(string, string) (string, error) {
	return "", ErrAttributesUnsupported
}
