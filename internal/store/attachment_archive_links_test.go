package store

import (
	"strings"
	"testing"
)

func TestArchiveDriveURL(t *testing.T) {
	for _, id := range []string{strings.Repeat("a", 20), strings.Repeat("Z", 100), "1Bx-_9" + strings.Repeat("k", 27)} {
		if !ValidArchiveFileID(id) || ArchiveDriveURL(id) != "https://drive.google.com/file/d/"+id+"/view" {
			t.Errorf("%q refused: %q", id, ArchiveDriveURL(id))
		}
	}
	for _, id := range []string{"", strings.Repeat("a", 19), strings.Repeat("a", 101), "local" + strings.Repeat("a", 30), "local-" + strings.Repeat("9", 20), strings.Repeat("a", 20) + "/", strings.Repeat("a", 20) + "?x", strings.Repeat("a", 20) + "\n"} {
		if ValidArchiveFileID(id) || ArchiveDriveURL(id) != "" {
			t.Errorf("%q accepted", id)
		}
	}
}
