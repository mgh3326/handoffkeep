package attachmentarchive

import "testing"

func TestRestoreSizeLimitBoundary(t *testing.T) {
	if !restoreSizeWithinLimit(restoreMaxBytes) {
		t.Fatalf("exact restore limit %d was refused", restoreMaxBytes)
	}
	if restoreSizeWithinLimit(restoreMaxBytes + 1) {
		t.Fatalf("size %d passed restore limit %d", restoreMaxBytes+1, restoreMaxBytes)
	}
}
