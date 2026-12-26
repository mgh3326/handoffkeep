package clip

import "testing"

func TestClip(t *testing.T) {
	for _, tc := range []struct {
		name string
		cut  func(string, int) string
		in   string
		n    int
		want string
	}{
		{"runes fits", Runes, "가나다", 3, "가나다"},
		{"runes cuts", Runes, "가나다라", 3, "가나다"},
		{"runes negative", Runes, "가", -1, ""},
		{"within fits", RunesWithin, "가나다", 3, "가나다"},
		{"within counts the mark", RunesWithin, "가나다라", 3, "가나…"},
		{"within one", RunesWithin, "가나", 1, "…"},
		{"within zero", RunesWithin, "가", 0, ""},
		{"marked fits", RunesMarked, "가나다", 3, "가나다"},
		{"marked adds the mark", RunesMarked, "가나다라", 3, "가나다…"},
		{"bytes fits", Bytes, "가나", 6, "가나"},
		{"bytes keeps whole runes", Bytes, "가나", 5, "가"},
		{"bytes inside the first rune", Bytes, "가나", 2, ""},
		{"bytes negative", Bytes, "a", -1, ""},
	} {
		if got := tc.cut(tc.in, tc.n); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
