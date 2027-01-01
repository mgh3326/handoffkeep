package store

import (
	"testing"
	"time"
)

// An attachment hk does not hold is judged by its upload rows, newest first.
// A row that can still finish wins; otherwise the newest judged row decides.
func TestAbsentUploadState(t *testing.T) {
	now := time.Date(2027, 1, 2, 3, 0, 0, 0, time.UTC)
	live := now.Add(time.Hour)
	past := now.Add(-time.Hour)
	row := func(status, reason string, expires time.Time) AttachmentUpload {
		return AttachmentUpload{Status: status, Reason: reason, ExpiresAt: expires}
	}
	for _, tc := range []struct {
		name    string
		uploads []AttachmentUpload
		want    absentUpload
		judged  bool
	}{
		{"completing", []AttachmentUpload{row(AttachmentUploadCompleting, "", live)}, absentUploadUnfinished, true},
		{"pending with its ticket valid", []AttachmentUpload{row(AttachmentUploadPending, "", live)}, absentUploadUnfinished, true},
		{"pending past its ticket", []AttachmentUpload{row(AttachmentUploadPending, "", past)}, absentUploadExpired, true},
		{"refused", []AttachmentUpload{row(AttachmentUploadRefused, "content_mismatch", live)}, absentUploadRefused, true},
		{"refused by a completion that found the ticket expired", []AttachmentUpload{row(AttachmentUploadRefused, AttachmentUploadReasonExpired, past)}, absentUploadExpired, true},
		{"valid pending beside an older refused one", []AttachmentUpload{row(AttachmentUploadPending, "", live), row(AttachmentUploadRefused, "content_mismatch", past)}, absentUploadUnfinished, true},
		{"valid pending beside a newer refused one", []AttachmentUpload{row(AttachmentUploadRefused, "content_mismatch", live), row(AttachmentUploadPending, "", live)}, absentUploadUnfinished, true},
		{"newest refused over an older expired one", []AttachmentUpload{row(AttachmentUploadRefused, "content_mismatch", live), row(AttachmentUploadPending, "", past)}, absentUploadRefused, true},
		{"newest expired over an older refused one", []AttachmentUpload{row(AttachmentUploadPending, "", past), row(AttachmentUploadRefused, "content_mismatch", live)}, absentUploadExpired, true},
		{"done rows are not judged", []AttachmentUpload{row(AttachmentUploadDone, "", live)}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, judged := absentUploadState(tc.uploads, now)
			if judged != tc.judged || got != tc.want {
				t.Fatalf("absentUploadState = (%q, %v), want (%q, %v)", got, judged, tc.want, tc.judged)
			}
		})
	}
}
