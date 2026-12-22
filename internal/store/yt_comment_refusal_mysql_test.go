//go:build mysql

package store

import (
	"testing"

	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// TestMySQLYTCommentRefusalReasonPerRow runs the same table as
// TestYTCommentRefusalReasonPerRow on MySQL (hk 9828).
func TestMySQLYTCommentRefusalReasonPerRow(t *testing.T) {
	s, err := Open(t.Context(), testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ytcrEnable(t, s)
	for _, tc := range ytCommentRefusalCases() {
		t.Run(tc.name, func(t *testing.T) {
			ytcrCheckCase(t, s, tc)
		})
	}
}
