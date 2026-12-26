// Package codestyle holds the AGENTS.md rules that a test can check on the
// source text: each names the one place a pattern may live. A failure means a
// second copy appeared; use the shared one instead of widening the rule.
package codestyle_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

type rule struct {
	name    string
	files   string // a git pathspec
	pattern *regexp.Regexp
	allowed []string // files that may match
	use     string
}

var rules = []rule{
	{
		name:    "branch on an error by its text",
		files:   "internal/**/*.go",
		pattern: regexp.MustCompile(`(HasPrefix|HasSuffix|Contains|EqualFold)\((err|e)\.Error\(\)|\b(err|e)\.Error\(\) (==|!=)|switch (err|e)\.Error\(\)`),
		// encoding/json and net/http give these failures no type; the YouTrack
		// client looks for its own token in the text it is about to log.
		allowed: []string{"internal/api/api.go", "internal/youtrack/client.go"},
		use:     "a sentinel and errors.Is",
	},
	{
		name:    "compile a SHA-256 or git object id pattern",
		files:   "*.go",
		pattern: regexp.MustCompile("MustCompile\\(`\\^\\[0-9a-f\\]\\{(40|64)\\}\\$`\\)"),
		// A dots run token has the same shape but is a random token, not a digest.
		allowed: []string{"internal/store/hex_ids.go", "internal/store/dots_run_token.go"},
		use:     "store.ValidSHA256 or store.ValidGitSHA",
	},
	{
		name:    "cut a string by runes",
		files:   "*.go",
		pattern: regexp.MustCompile(`func (truncate|clip|first|cut)(Runes|Text|Bytes)\(`),
		// firstBytes also drops everything from the first invalid byte on, which
		// clip.Bytes does not.
		allowed: []string{"internal/store/decision_ref.go"},
		use:     "internal/clip",
	},
	{
		name:    "answer a failed store call of the console with a fixed code",
		files:   "internal/ui/*.go",
		pattern: regexp.MustCompile(`log\.Printf\([^\n]*err\b[^\n]*\)\n\s*writeJSONError\(w, http\.StatusInternalServerError`),
		use:     "writeStoreError or readFailed",
	},
	{
		name:    "call fetch",
		files:   "web/console/src/*.ts*",
		pattern: regexp.MustCompile(`(?m)^[^/*\n]*\bfetch\(`),
		allowed: []string{"web/console/src/shared/http.ts"},
		use:     "getJSON, postJSON or postForm of shared/http.ts",
	},
	{
		name:    "format a time in the browser's locale or timezone",
		files:   "web/console/src/*.ts*",
		pattern: regexp.MustCompile(`Intl\.DateTimeFormat|\.toLocale(Date|Time)?String\(`),
		use:     "shared/time.ts",
	},
	{
		name:    "define a shared console helper again",
		files:   "web/console/src/*.ts*",
		pattern: regexp.MustCompile(`(?m)^(const|function) (docHref|announce|isRecord|fail|optionalText|nullableText)\b`),
		use:     "shared/links.ts, shared/announce.ts or shared/payload.ts",
	},
}

func TestOnePatternPerConcern(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rules {
		t.Run(r.name, func(t *testing.T) {
			list := exec.Command("git", "ls-files", "--cached", "--others", "--exclude-standard", "--", r.files)
			list.Dir = root
			out, err := list.Output()
			if err != nil {
				t.Fatal(err)
			}
			checked, used := 0, map[string]bool{}
			for _, file := range strings.Fields(string(out)) {
				if strings.HasSuffix(file, "_test.go") || strings.Contains(file, ".test.") {
					continue
				}
				source, err := os.ReadFile(filepath.Join(root, file))
				if os.IsNotExist(err) {
					continue // removed but not yet committed
				}
				if err != nil {
					t.Fatal(err)
				}
				checked++
				at := r.pattern.FindIndex(source)
				if at == nil {
					continue
				}
				if slices.Contains(r.allowed, file) {
					used[file] = true
					continue
				}
				t.Errorf("%s:%d: do not %s here; use %s", file, 1+strings.Count(string(source[:at[0]]), "\n"), r.name, r.use)
			}
			if checked == 0 {
				t.Fatalf("no file matches %q", r.files)
			}
			for _, file := range r.allowed {
				if !used[file] {
					t.Errorf("%s no longer needs its exception; drop it", file)
				}
			}
		})
	}
}
