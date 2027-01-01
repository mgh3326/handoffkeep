package store

import (
	"slices"
	"strings"
	"testing"
)

// The MySQL search statements are built here without a database: each must bind
// one argument per placeholder, and none may carry PostgreSQL-only syntax. The
// execution itself is covered by the //go:build mysql tests in CI.
func TestSearchMySQLStatementsBindEveryPlaceholder(t *testing.T) {
	type built struct {
		name string
		sql  string
		args []any
	}
	var cases []built
	docSQL, docArgs := docsSearchMySQL("needle", "s1", 1, 100, 21)
	cases = append(cases, built{"docs", docSQL, docArgs})
	docSQL, docArgs = docsSearchMySQL("two needles", "", 0, 100, 21)
	cases = append(cases, built{"docs two words", docSQL, docArgs})
	cases = append(cases, built{"docs range", docsRangeMySQL, []any{100, 499}})
	for _, c := range []struct {
		name     string
		lane     string
		comments bool
	}{
		{"tasks", "lane", false},
		{"tasks+comments", "lane", true},
		{"tasks no lane", "", true},
	} {
		sql, args := tasksSearchMySQL("needle", c.lane, 21, c.comments)
		cases = append(cases, built{c.name, sql, args})
		sql, args = tasksSearchMySQL("two needles", c.lane, 21, c.comments)
		cases = append(cases, built{c.name + " two words", sql, args})
	}
	for _, c := range cases {
		if got := countPlaceholders(c.sql); got != len(c.args) {
			t.Errorf("%s: %d placeholders, %d args\n%s", c.name, got, len(c.args), c.sql)
		}
		for _, pg := range []string{"$1", "$2", "$3", "$4", "ILIKE", "::", "DISTINCT ON", "to_tsvector", "plainto_tsquery", "ts_headline", "||", "split_part", "to_regclass"} {
			if strings.Contains(c.sql, pg) {
				t.Errorf("%s: PostgreSQL syntax %q in MySQL statement:\n%s", c.name, pg, c.sql)
			}
		}
	}
}

// Every LIKE in a MySQL search statement names the one explicit escape character,
// so no predicate falls back to the sql_mode-dependent backslash escape.
func TestSearchMySQLLikeNamesItsEscape(t *testing.T) {
	docSQL, _ := docsSearchMySQL("two needles", "s1", 1, 100, 21)
	tasksSQL, _ := tasksSearchMySQL("needle", "lane", 21, false)
	commentsSQL, _ := tasksSearchMySQL("needle", "lane", 21, true)
	statements := map[string]string{"docs": docSQL, "tasks": tasksSQL, "tasks+comments": commentsSQL}
	for name, sql := range statements {
		likes, escapes := strings.Count(sql, " LIKE "), strings.Count(sql, " ESCAPE '!'")
		if likes == 0 || likes != escapes {
			t.Errorf("%s: %d LIKE predicates, %d with ESCAPE '!'\n%s", name, likes, escapes, sql)
		}
	}
}

// Up to eight words are matched one by one; a longer query is one phrase, as it
// was typed.
func TestSearchWords(t *testing.T) {
	eight := "a b c d e f g h"
	for _, c := range []struct {
		q    string
		want []string
	}{
		{"one", []string{"one"}},
		{"  two\t words\n", []string{"two", "words"}},
		{eight, strings.Split(eight, " ")},
		{eight + " i", []string{eight + " i"}},
	} {
		if got := searchWords(c.q); !slices.Equal(got, c.want) {
			t.Errorf("searchWords(%q) = %q, want %q", c.q, got, c.want)
		}
	}
}

// countPlaceholders counts ? outside single-quoted SQL literals. The statements
// here put no ? inside a literal, so the count is the bound-argument count.
func countPlaceholders(sql string) int {
	n, inLit := 0, false
	for _, r := range sql {
		switch {
		case r == '\'':
			inLit = !inLit
		case r == '?' && !inLit:
			n++
		}
	}
	return n
}
