// Package clip cuts text to a length. The functions differ in what the limit
// counts and in whether the cut shows, so each says so in its name; pick one
// of them instead of writing another.
package clip

import "unicode/utf8"

const ellipsis = "…"

// Runes returns the first n runes of s, with no mark of the cut.
func Runes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:max(n, 0)])
}

// RunesWithin cuts s to at most n runes in all: the "…" that marks a cut is
// one of them. Use it where a receiver enforces the limit.
func RunesWithin(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	if n < 1 {
		return ""
	}
	return Runes(s, n-1) + ellipsis
}

// RunesMarked returns the first n runes of s followed by "…" when it cut, so
// a cut result has n+1 runes.
func RunesMarked(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return Runes(s, n) + ellipsis
}

// Bytes cuts s to at most n bytes without splitting a UTF-8 rune, with no
// mark of the cut.
func Bytes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
