package ciworkflow_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// TestPRStoreDBDecision runs pr-store-db's real decision step in a scratch git
// repository. A pull request tests every changed Go package that has
// DB-backed tests (hk 3528): a package is DB-backed when one of its _test.go
// files imports internal/testdb at the PR head, and a file belongs to the
// nearest enclosing directory that holds Go files. The store shards cover
// internal/store. Keep its children when store or testdb changes.
// When the diff cannot be listed the step tests every DB-backed package, and
// if discovery fails the test step expands ./... except store. Events other
// than pull_request never test here. The DB-backed set itself comes from
// scripts/ci-db-dirs.sh (hk 4342), so the scratch repository gets the real
// script.
func TestPRStoreDBDecision(t *testing.T) {
	var wf tierWorkflow
	if err := yaml.Unmarshal(readWorkflow(t, "ci.yml"), &wf); err != nil {
		t.Fatal(err)
	}
	var script, testScript string
	for _, s := range wf.Jobs[prStoreDB].Steps {
		if strings.Contains(s.Run, "go test") {
			testScript = s.Run
		}
		if strings.Contains(s.Run, "GITHUB_OUTPUT") {
			script = s.Run
		}
	}
	if script == "" {
		t.Fatal("pr-store-db has no decision step")
	}
	dbDirsScript, err := os.ReadFile(filepath.Join("..", "..", "scripts", "ci-db-dirs.sh"))
	if err != nil {
		t.Fatal(err)
	}

	// The base: store, mcp, api and ui have DB-backed tests; guard has tests
	// that only mention testdb; testdb is the package tests reach PostgreSQL
	// through.
	base := map[string]string{
		"README.md":                        "readme\n",
		"internal/store/old.go":            "package store\n",
		"internal/store/store_test.go":     dbTestGoFile("internal/store/store_test.go"),
		"internal/testdb/testdb.go":        "package testdb\n",
		"internal/mcp/old.go":              "package mcp\n",
		"internal/mcp/mcp_test.go":         dbTestGoFile("internal/mcp/mcp_test.go"),
		"internal/api/api.go":              "package api\n",
		"internal/api/api_test.go":         dbTestGoFile("internal/api/api_test.go"),
		"internal/ui/ui.go":                "package ui\n",
		"internal/ui/ui_test.go":           dbTestGoFile("internal/ui/ui_test.go"),
		"internal/ui/templates/board.html": "<p>board</p>\n",
		"internal/guard/guard.go":          "package guard\n",
		"internal/guard/guard_test.go":     "package guard\n\n// Not DB-backed: it only names testdb.URL and \"internal/testdb/testdb.go\".\n",
	}
	everyDB := []string{"./internal/api", "./internal/mcp", "./internal/store/child", "./internal/testdb", "./internal/ui"}

	base["internal/store/child/child_test.go"] = dbTestGoFile("internal/store/child/child_test.go")
	for _, c := range []struct {
		name    string
		event   string
		changed []string // files added or rewritten on top of the base
		dbTests []string // DB-backed test files added on top of the base
		removed []string // base files deleted
		base    string   // "" = the real base sha, else the literal value
		noIndex bool     // break the index so the DB-backed set cannot be computed
		want    []string // packages tested, sorted; nil = run=no
	}{
		{name: "workflow-only-skips", event: "pull_request", changed: []string{".github/workflows/ci.yml"}},
		{name: "docs-only-skips", event: "pull_request", changed: []string{"docs/ci.md", "README.md"}},
		{name: "non-db-package-skips", event: "pull_request", changed: []string{"internal/guard/guard.go", "internal/guard/guard_test.go"}},
		{name: "store-file-tests", event: "pull_request", changed: []string{"internal/store/task.go"}, want: []string{"./internal/store/child"}},
		{name: "store-only-skips", event: "pull_request", changed: []string{"internal/store/task.go"}, removed: []string{"internal/store/child/child_test.go"}},
		{name: "store-child-tests", event: "pull_request", changed: []string{"internal/store/child/code.go"}, want: []string{"./internal/store/child"}},
		{name: "testdb-file-tests", event: "pull_request", changed: []string{"internal/testdb/testdb.go"}, want: []string{"./internal/store/child", "./internal/testdb"}},
		{name: "similar-prefix-skips", event: "pull_request", changed: []string{"internal/storefront/x.go", "internal/store.go"}},
		{name: "moved-out-of-store-tests", event: "pull_request", removed: []string{"internal/store/old.go"}, changed: []string{"internal/guard/old.go"}, want: []string{"./internal/store/child"}},
		{name: "path-with-space-tests", event: "pull_request", changed: []string{"internal/store/a b.go"}, want: []string{"./internal/store/child"}},
		// #243 (hk 3465): store and mcp changed, only store ran, main went red.
		{name: "store-and-mcp-keep-child-and-mcp", event: "pull_request", changed: []string{"internal/store/x.go", "internal/mcp/y.go"}, want: []string{"./internal/mcp", "./internal/store/child"}},
		{name: "db-package-outside-store-tests", event: "pull_request", changed: []string{"internal/api/y.go"}, want: []string{"./internal/api"}},
		{name: "removed-file-in-db-package-tests", event: "pull_request", removed: []string{"internal/mcp/old.go"}, want: []string{"./internal/mcp"}},
		{name: "package-asset-tests-its-package", event: "pull_request", changed: []string{"internal/ui/templates/board.html"}, want: []string{"./internal/ui"}},
		{name: "new-db-package-at-head-tests", event: "pull_request", changed: []string{"internal/fresh/fresh.go"}, dbTests: []string{"internal/fresh/fresh_test.go"}, want: []string{"./internal/fresh"}},
		{name: "db-marker-removed-at-head-skips", event: "pull_request", removed: []string{"internal/api/api_test.go"}},
		{name: "empty-base-tests-every-db-package", event: "pull_request", changed: []string{"NOTES.md"}, base: "empty", want: everyDB},
		{name: "unknown-base-tests-every-db-package", event: "pull_request", changed: []string{"NOTES.md"}, base: "0123456789012345678901234567890123456789", want: everyDB},
		{name: "unknown-set-tests-everything", event: "pull_request", changed: []string{"internal/guard/guard.go"}, noIndex: true, want: []string{"./..."}},
		{name: "push-skips", event: "push", changed: []string{"internal/store/task.go", "internal/mcp/y.go"}},
		{name: "dispatch-skips", event: "workflow_dispatch", changed: []string{"internal/store/task.go", "internal/mcp/y.go"}},
		{name: "workflow-call-skips", event: "workflow_call", changed: []string{"internal/store/task.go", "internal/mcp/y.go"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			scratchGit(t, dir, "init", "-q", "-b", "main")
			for name, content := range base {
				scratchWrite(t, dir, name, content)
			}
			scratchWrite(t, dir, "scripts/ci-db-dirs.sh", string(dbDirsScript))
			scratchGit(t, dir, "add", "-A")
			scratchGit(t, dir, "commit", "-q", "-m", "base")
			baseSHA := scratchGit(t, dir, "rev-parse", "HEAD")
			for _, f := range c.removed {
				if err := os.Remove(filepath.Join(dir, f)); err != nil {
					t.Fatal(err)
				}
			}
			for _, f := range c.changed {
				scratchWrite(t, dir, f, f+" changed\n")
			}
			for _, f := range c.dbTests {
				scratchWrite(t, dir, f, dbTestGoFile(f))
			}
			scratchGit(t, dir, "add", "-A")
			scratchGit(t, dir, "commit", "-q", "-m", "change")
			switch c.base {
			case "":
			case "empty":
				baseSHA = ""
			default:
				baseSHA = c.base
			}
			if c.noIndex {
				if err := os.WriteFile(filepath.Join(dir, ".git", "index"), []byte("not an index"), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			out := filepath.Join(dir, "..", strings.ReplaceAll(c.name, "/", "_")+".out")
			cmd := exec.Command("bash", "-eo", "pipefail", "-c", script)
			cmd.Dir = dir
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "EVENT=" + c.event, "BASE_SHA=" + baseSHA, "GITHUB_OUTPUT=" + out}
			log, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("decision step failed: %v\n%s", err, log)
			}
			raw, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			outputs := map[string]string{}
			for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				k, v, _ := strings.Cut(line, "=")
				if _, dup := outputs[k]; dup {
					t.Fatalf("GITHUB_OUTPUT sets %s twice:\n%s", k, raw)
				}
				outputs[k] = v
			}
			if c.noIndex {
				// Exercise the fallback after the decision using a canned go list.
				// Print the arguments at the point where the test step would run.
				prefix, _, ok := strings.Cut(testScript, "go test -timeout")
				if !ok {
					t.Fatal("missing selected test invocation")
				}
				cmd := exec.Command("bash", "-eo", "pipefail", "-c", `go() {
      [ "$1" = list ] || exit 1
      printf '%s\n' "$PWD/internal/store" "$PWD/internal/store/child" "$PWD/internal/guard"
    }
    `+prefix+`printf '%s\n' "${pkgs[@]}"`)
				cmd.Dir = dir
				cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "PACKAGES=" + outputs["packages"]}
				root, err := filepath.EvalSymlinks(dir)
				if err != nil {
					t.Fatal(err)
				}
				result, err := cmd.CombinedOutput()
				if err != nil || !slices.Equal(strings.Fields(string(result)), []string{filepath.Join(root, "internal/store/child"), filepath.Join(root, "internal/guard")}) {
					t.Fatalf("fail-safe packages: %s, err=%v", result, err)
				}
			}
			wantRun := "no"
			if c.want != nil {
				wantRun = "yes"
			}
			got := strings.Fields(outputs["packages"])
			if outputs["run"] != wantRun || !slices.Equal(got, c.want) {
				t.Fatalf("run=%q packages=%q, want run=%s packages=%q\nGITHUB_OUTPUT:\n%s\nlog:\n%s", outputs["run"], got, wantRun, c.want, raw, log)
			}
		})
	}
}

// scratchGit runs git in dir with a fixed identity and no user config, the
// way the workflow steps run it on a clean runner.
func scratchGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func scratchWrite(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// dbTestGoFile is a DB-backed test file: it imports internal/testdb. The
// import is an escaped literal here so that this file does not itself carry
// the marker.
func dbTestGoFile(name string) string {
	return "package " + filepath.Base(filepath.Dir(name)) + "\n\nimport (\n\t\"testing\"\n\n\t\"github.com/mgh3326/handoffkeep/internal/testdb\"\n)\n"
}

// TestCIDBNeededClassifier runs scripts/ci-db-needed.sh, the classifier
// main-linux uses to decide whether a packages selection needs PostgreSQL
// (hk 4342). It answers yes for the full suite, for a subtree that contains
// a DB-backed package and for ./internal/testdb itself, and no for packages
// whose tests never reach the database. When the DB-backed set cannot be
// computed it answers yes, the same fail-safe pr-store-db takes.
func TestCIDBNeededClassifier(t *testing.T) {
	dir := t.TempDir()
	scratchGit(t, dir, "init", "-q", "-b", "main")
	files := map[string]string{
		"internal/store/store.go":      "package store\n",
		"internal/store/store_test.go": dbTestGoFile("internal/store/store_test.go"),
		"internal/testdb/testdb.go":    "package testdb\n",
		"internal/mcp/mcp.go":          "package mcp\n",
		"internal/mcp/mcp_test.go":     "package mcp\n",
		"internal/guard/guard.go":      "package guard\n",
		"internal/guard/guard_test.go": "package guard\n",
	}
	for name, content := range files {
		scratchWrite(t, dir, name, content)
	}
	scratchGit(t, dir, "add", "-A")
	scratchGit(t, dir, "commit", "-q", "-m", "base")

	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "ci-db-needed.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name     string
		packages string
		dir      string // "" = the scratch repo, "empty" = a directory that is no repo
		want     string
	}{
		{name: "store-subtree", packages: "./internal/store/...", want: "yes"},
		{name: "store-package", packages: "./internal/store", want: "yes"},
		{name: "store-package-trailing-slash", packages: "./internal/store/", want: "yes"},
		{name: "testdb-package", packages: "./internal/testdb", want: "yes"},
		{name: "internal-subtree", packages: "./internal/...", want: "yes"},
		{name: "full-suite", packages: "./...", want: "yes"},
		{name: "mixed-with-db", packages: "./internal/guard ./internal/store/...", want: "yes"},
		{name: "non-db-package", packages: "./internal/guard", want: "no"},
		{name: "non-db-package-trailing-slash", packages: "./internal/guard/", want: "no"},
		{name: "non-db-subtree", packages: "./internal/guard/...", want: "no"},
		{name: "package-without-db-tests", packages: "./internal/mcp", want: "no"},
		{name: "mixed-without-db", packages: "./internal/guard ./internal/mcp/...", want: "no"},
		{name: "empty-classifier-fails-safe", packages: "./internal/guard", dir: "empty", want: "yes"},
	} {
		t.Run(c.name, func(t *testing.T) {
			work := dir
			if c.dir == "empty" {
				work = t.TempDir()
			}
			cmd := exec.Command("bash", append([]string{script}, strings.Fields(c.packages)...)...)
			cmd.Dir = work
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + work, "GIT_CONFIG_NOSYSTEM=1"}
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("ci-db-needed.sh %q: %v", c.packages, err)
			}
			if got := strings.TrimSpace(string(out)); got != c.want {
				t.Fatalf("ci-db-needed.sh %q = %q, want %q", c.packages, got, c.want)
			}
		})
	}
}

// The decision test exercises discovery and diff failures too. Here prove
// that the replacement for store's PR coverage actually runs on every PR.
func TestPRStoreCoverage(t *testing.T) {
	var wf tierWorkflow
	if err := yaml.Unmarshal(readWorkflow(t, "ci.yml"), &wf); err != nil {
		t.Fatal(err)
	}
	if !unfilteredPR(wf) {
		t.Fatal("store coverage requires every pull request")
	}
	shard := wf.Jobs["mysql-store-shard"]
	if shard.If != prStoreDBSuite || shard.Needs != nil || shard.Env["HANDOFFKEEP_TEST_NO_DB"] != nil {
		t.Fatal("store shards must run regardless of changed paths")
	}
	for _, engine := range []string{"mysql", "postgres"} {
		if shard.Services[engine] == nil {
			t.Errorf("missing %s", engine)
		}
	}
	const mysql = "HANDOFFKEEP_TEST_MYSQL_URL"
	const pg = "HANDOFFKEEP_TEST_DB_URL"
	if !strings.HasPrefix(fmt.Sprint(shard.Env[mysql]), "mysql://") || !strings.HasPrefix(fmt.Sprint(shard.Env[pg]), "postgres://") {
		t.Fatal("both engines must be addressed")
	}
	for _, step := range shard.Steps {
		if step.If != "" || step.Env[mysql] != nil || step.Env[pg] != nil || step.Env["HANDOFFKEEP_TEST_NO_DB"] != nil {
			t.Fatal("shard step can suppress database tests")
		}
	}
	for _, p := range shardJobProblems("mysql-store-shard", shard) {
		t.Error(p)
	}
	for _, p := range storeShardCommandProblems(shard) {
		t.Error(p)
	}
	for _, name := range []string{"main-store-1", "main-store-2", "main-packages", "deploy-linux"} {
		j := wf.Jobs[name]
		if j.Env[mysql] != shard.Env[mysql] || !reflect.DeepEqual(j.Services["mysql"], shard.Services["mysql"]) || j.Services["postgres"] == nil {
			t.Errorf("%s must run both engines with the shard's MySQL settings", name)
		}
	}
	j := wf.Jobs[prStoreDB]
	found := false
	for _, step := range j.Steps {
		if strings.Contains(step.Run, "docker run -d --name mysql") {
			found = true
			if step.If != "${{ steps.decide.outputs.run == 'yes' }}" || !strings.Contains(step.Run, fmt.Sprint(mysqlService(wf)["image"])) || !strings.Contains(step.Run, "--tmpfs /var/lib/mysql") {
				t.Error("PR MySQL must match the sharded service and be decision-gated")
			}
		}
		if strings.Contains(step.Run, "go test") && step.Env[mysql] != shard.Env[mysql] {
			t.Error("PR tests need MySQL")
		}
	}
	if !found {
		t.Error("PR needs MySQL")
	}
}

// storeShardCommandProblems checks the whole selector and go test argument
// list: an extra filter such as -skip would silently skip MySQL-only tests.
func storeShardCommandProblems(j tierJob) []string {
	var out []string
	var selector, goTest bool
	const selectorLine = `RUN_REGEX=$(bash shard-scripts/scripts/store-test-shard.sh "$SHARD" "$SHARDS" mysql)`
	want := []string{"-p", "2", "-tags=mysql", "-v", "-timeout", "30m", "-run", "$RUN_REGEX", "./internal/store"}
	for _, step := range j.Steps {
		for _, line := range strings.Split(step.Run, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.Contains(trimmed, "store-test-shard.sh") {
				if trimmed != selectorLine {
					out = append(out, fmt.Sprintf("store shard selector must be exactly %q, got %q", selectorLine, trimmed))
				} else {
					selector = true
				}
				continue
			}
			tokens := shellWords(trimmed)
			for i := 0; i+1 < len(tokens); i++ {
				if tokens[i] != "go" || tokens[i+1] != "test" {
					continue
				}
				goTest = true
				if !strings.Contains(trimmed, `-run "$RUN_REGEX"`) {
					out = append(out, `store shard go test must expand $RUN_REGEX in double quotes: -run "$RUN_REGEX"`)
				}
				var args []string
				for j := i + 2; j < len(tokens); {
					token := tokens[j]
					if token == "|" || token == "||" || token == "&&" || token == "&" || token == ";" {
						break
					}
					if next := redirectionEnd(tokens, j); next > j {
						j = next
						continue
					}
					args = append(args, token)
					j++
				}
				if !slices.Equal(args, want) {
					out = append(out, fmt.Sprintf("store shard go test must use exactly %q, got %q", want, args))
				}
			}
		}
	}
	if !selector {
		out = append(out, "store shards must select their tests with shard-scripts/scripts/store-test-shard.sh")
	}
	if !goTest {
		out = append(out, "store shards must run go test")
	}
	return out
}

// shellWords splits one shell command line, keeping quoted words together.
func shellWords(line string) []string {
	var words []string
	var word strings.Builder
	var quote byte
	escaped, inWord := false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if escaped {
			word.WriteByte(c)
			escaped, inWord = false, true
			continue
		}
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			} else {
				word.WriteByte(c)
			}
		case quote == '"':
			switch c {
			case '"':
				quote = 0
			case '\\':
				if i+1 < len(line) && strings.ContainsRune("\"\\$`\n", rune(line[i+1])) {
					i++
					word.WriteByte(line[i])
				} else {
					word.WriteByte(c)
				}
			default:
				word.WriteByte(c)
			}
		default:
			switch c {
			case ' ', '\t':
				if inWord {
					words = append(words, word.String())
					word.Reset()
					inWord = false
				}
			case '\'', '"':
				quote, inWord = c, true
			case '\\':
				escaped, inWord = true, true
			default:
				word.WriteByte(c)
				inWord = true
			}
		}
	}
	if inWord {
		words = append(words, word.String())
	}
	return words
}

func TestStoreCoverageRejectsExcludedShard(t *testing.T) {
	src := string(readWorkflow(t, "ci.yml"))
	needle := "      matrix:\n        shard: [1, 2, 3]\n"
	if strings.Count(src, needle) != 1 {
		t.Fatalf("expected one mysql-store-shard matrix, found %d", strings.Count(src, needle))
	}
	mutated := strings.Replace(src, needle, needle+"        exclude:\n          - shard: 3\n", 1)
	var wf tierWorkflow
	if err := yaml.Unmarshal([]byte(mutated), &wf); err != nil {
		t.Fatal(err)
	}
	if problems := shardJobProblems("mysql-store-shard", wf.Jobs["mysql-store-shard"]); len(problems) == 0 {
		t.Fatal("excluding shard 3 was accepted")
	}
}

// redirectionEnd returns the next token index after a shell redirection at j,
// or j when tokens[j] is an ordinary argument. A standalone operator consumes
// its target token; attached forms such as 2>&1 consume only themselves.
func redirectionEnd(tokens []string, j int) int {
	token := tokens[j]
	i := 0
	for i < len(token) && token[i] >= '0' && token[i] <= '9' {
		i++
	}
	rest := token[i:]
	switch {
	case strings.HasPrefix(rest, "&>>"):
		rest = rest[3:]
	case strings.HasPrefix(rest, "&>"):
		rest = rest[2:]
	case strings.HasPrefix(rest, ">>"):
		rest = rest[2:]
	case strings.HasPrefix(rest, ">"), strings.HasPrefix(rest, "<"):
		rest = rest[1:]
	default:
		return j
	}
	if rest == "" {
		return j + 2
	}
	return j + 1
}

func TestStoreCoverageRejectsGoTestFilter(t *testing.T) {
	src := string(readWorkflow(t, "ci.yml"))
	needle := `go test -p 2 -tags=mysql -v -timeout 30m -run "$RUN_REGEX" ./internal/store 2>&1`
	if strings.Count(src, needle) != 1 {
		t.Fatalf("expected one store shard go test line, found %d", strings.Count(src, needle))
	}
	for _, tc := range []struct{ name, replacement string }{
		{"skip-before-package", `go test -p 2 -tags=mysql -v -timeout 30m -run "$RUN_REGEX" -skip '^TestMySQL' ./internal/store 2>&1`},
		{"skip-after-redirection", `go test -p 2 -tags=mysql -v -timeout 30m -run "$RUN_REGEX" ./internal/store 2>&1 -skip '^TestMySQL'`},
		{"single-quoted-run-regex", `go test -p 2 -tags=mysql -v -timeout 30m -run '$RUN_REGEX' ./internal/store 2>&1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mutated := strings.Replace(src, needle, tc.replacement, 1)
			var wf tierWorkflow
			if err := yaml.Unmarshal([]byte(mutated), &wf); err != nil {
				t.Fatal(err)
			}
			if problems := storeShardCommandProblems(wf.Jobs["mysql-store-shard"]); len(problems) == 0 {
				t.Fatalf("%s was accepted", tc.name)
			}
		})
	}
}

func unfilteredPR(wf tierWorkflow) bool {
	trigger, ok := wf.On["pull_request"]
	return ok && trigger == nil
}

func TestStoreRejectsPathFilters(t *testing.T) {
	for _, key := range []string{"paths", "paths-ignore"} {
		src := strings.Replace(string(readWorkflow(t, "ci.yml")), "  pull_request:\n", "  pull_request:\n    "+key+": ['internal/store/**']\n", 1)
		var wf tierWorkflow
		if err := yaml.Unmarshal([]byte(src), &wf); err != nil {
			t.Fatal(err)
		}
		if unfilteredPR(wf) {
			t.Errorf("%s leaves unrelated PRs uncovered", key)
		}
	}
}
