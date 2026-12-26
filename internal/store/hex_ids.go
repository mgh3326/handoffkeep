package store

import "regexp"

var (
	sha256HexRE          = regexp.MustCompile(`^[0-9a-f]{64}$`)
	gitSHARE             = regexp.MustCompile(`^[0-9a-f]{40}$`)
	attachmentUploadIDRE = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// ValidSHA256 reports whether s is a SHA-256 digest in lower-case hex: the
// content address of an attachment, a document body or a report.
func ValidSHA256(s string) bool { return sha256HexRE.MatchString(s) }

// ValidGitSHA reports whether s is a full git object id: a head, base or
// merge commit.
func ValidGitSHA(s string) bool { return gitSHARE.MatchString(s) }

// ValidAttachmentUploadID reports whether s is a direct upload's id.
func ValidAttachmentUploadID(s string) bool { return attachmentUploadIDRE.MatchString(s) }
