package store

import (
	"slices"
	"strings"
	"testing"
)

func TestNamedTaskIDsReadsTextsInOrder(t *testing.T) {
	got := NamedTaskIDs(3, 5, "검수 HK 12, hk 3", "hk 7 hk 12 thk 8 hk:doc/9 hk", "14 hk\n15")
	if want := []int64{12, 7, 15}; !slices.Equal(got, want) {
		t.Fatalf("ids = %v, want %v", got, want)
	}
	if got := NamedTaskIDs(0, 2, "hk 1 hk 2", "hk 3"); !slices.Equal(got, []int64{1, 2}) {
		t.Fatalf("capped ids = %v", got)
	}
}

func TestCitedSHAsTakesWholeLowerCaseAddresses(t *testing.T) {
	a, b := strings.Repeat("a", 64), strings.Repeat("1", 64)
	text := "파일" + b + "를 봐: /ui/files/" + a + " " + b + " " + strings.Repeat("B", 64) + " " + strings.Repeat("c", 63) + " " + strings.Repeat("d", 65)
	got, more := citedSHAs(text, 20)
	if want := []string{b, a}; !slices.Equal(got, want) || more {
		t.Fatalf("cited = %v more=%t, want %v", got, more, want)
	}
	if got, more := citedSHAs(text, 1); !slices.Equal(got, []string{b}) || !more {
		t.Fatalf("capped = %v more=%t", got, more)
	}
}
