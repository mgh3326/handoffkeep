package store

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The tasks area's behaviour tests run on both dialects: a case is a function
// of a freshly migrated Store that uses only the store's public methods and no
// dialect-specific SQL (fixtures included). A case registers itself from init()
// in its own file, so areas and PRs never edit a shared list. A case's area is
// the part of its name before the first "/", or its whole name when it has no
// "/".
//
// Each area has one top-level test per dialect, and the CI shard scripts deal
// those tests across the shards: runTaskAreaPostgres runs an area here, and
// runTaskAreaMySQL (tasks_area_mysql_test.go) runs it on MySQL.
// TestTasksAreaEveryAreaHasTests fails, without a database, when an area has
// no top-level test on one of the dialects.
type taskAreaCase struct {
	name string
	run  func(t *testing.T, s *Store)
}

var taskAreaCases []taskAreaCase

func registerTaskAreaCase(name string, run func(t *testing.T, s *Store)) {
	taskAreaCases = append(taskAreaCases, taskAreaCase{name, run})
}

// taskAreaOf returns the area a case name belongs to.
func taskAreaOf(name string) string {
	area, _, _ := strings.Cut(name, "/")
	return area
}

// taskAreaCasesOf returns the registered cases of one area, sorted by name. An
// area with no cases fails the test: its top-level test would pass without
// running anything.
func taskAreaCasesOf(t *testing.T, area string) []taskAreaCase {
	t.Helper()
	var out []taskAreaCase
	for _, c := range taskAreaCases {
		if taskAreaOf(c.name) == area {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		t.Fatalf("area %q has no registered cases", area)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

// runTaskAreaPostgres runs one area's cases on PostgreSQL, each on a fresh schema.
func runTaskAreaPostgres(t *testing.T, area string) {
	for _, c := range taskAreaCasesOf(t, area) {
		t.Run(c.name, func(t *testing.T) { c.run(t, schemaStore(t, "tasks_area")) })
	}
}

// TestTasksAreaEveryAreaHasTests fails, without a database, for a registered
// case whose area has no top-level test on one dialect. It reads the package's
// test files, whatever their build tags, and looks for calls of the form
// runTaskAreaPostgres(t, "<area>") or runTaskAreaMySQL(t, "<area>") made inside
// a Test function.
func TestTasksAreaEveryAreaHasTests(t *testing.T) {
	helpers := []string{"runTaskAreaPostgres", "runTaskAreaMySQL"}
	covered := map[string]map[string]bool{}
	for _, h := range helpers {
		covered[h] = map[string]bool{}
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, e.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Body == nil || !strings.HasPrefix(fn.Name.Name, "Test") {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) != 2 {
					return true
				}
				fun, ok := call.Fun.(*ast.Ident)
				if !ok {
					return true
				}
				areas, isHelper := covered[fun.Name]
				lit, isLit := call.Args[1].(*ast.BasicLit)
				if !isHelper || !isLit || lit.Kind != token.STRING {
					return true
				}
				area, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				areas[area] = true
				return true
			})
		}
	}
	for _, h := range helpers {
		reported := map[string]bool{}
		for _, c := range taskAreaCases {
			area := taskAreaOf(c.name)
			if covered[h][area] || reported[area] {
				continue
			}
			reported[area] = true
			t.Errorf("area %q (case %q) has no top-level test: add a Test function that calls %s(t, %q)", area, c.name, h, area)
		}
	}
}

func TestTasksAreaPostgresTargetService(t *testing.T) { runTaskAreaPostgres(t, "TargetService") }
func TestTasksAreaPostgresAttachments(t *testing.T)   { runTaskAreaPostgres(t, "attachments") }
func TestTasksAreaPostgresChanges(t *testing.T)       { runTaskAreaPostgres(t, "changes") }
func TestTasksAreaPostgresCheckRun(t *testing.T)      { runTaskAreaPostgres(t, "check-run") }
func TestTasksAreaPostgresCloseRule(t *testing.T)     { runTaskAreaPostgres(t, "close_rule") }
func TestTasksAreaPostgresComments(t *testing.T)      { runTaskAreaPostgres(t, "comments") }
func TestTasksAreaPostgresCore(t *testing.T)          { runTaskAreaPostgres(t, "core") }
func TestTasksAreaPostgresDecisions(t *testing.T)     { runTaskAreaPostgres(t, "decisions") }
func TestTasksAreaPostgresDeploy(t *testing.T)        { runTaskAreaPostgres(t, "deploy") }
func TestTasksAreaPostgresDocRefs(t *testing.T)       { runTaskAreaPostgres(t, "doc_refs") }
func TestTasksAreaPostgresDocuments(t *testing.T)     { runTaskAreaPostgres(t, "documents") }
func TestTasksAreaPostgresDots(t *testing.T)          { runTaskAreaPostgres(t, "dots") }
func TestTasksAreaPostgresDrift(t *testing.T)         { runTaskAreaPostgres(t, "drift") }
func TestTasksAreaPostgresFlow(t *testing.T)          { runTaskAreaPostgres(t, "flow") }
func TestTasksAreaPostgresHierarchy(t *testing.T)     { runTaskAreaPostgres(t, "hierarchy") }
func TestTasksAreaPostgresHygiene(t *testing.T)       { runTaskAreaPostgres(t, "hygiene") }
func TestTasksAreaPostgresIntake(t *testing.T)        { runTaskAreaPostgres(t, "intake") }
func TestTasksAreaPostgresLedger(t *testing.T)        { runTaskAreaPostgres(t, "ledger") }
func TestTasksAreaPostgresOrders(t *testing.T)        { runTaskAreaPostgres(t, "orders") }
func TestTasksAreaPostgresOrigins(t *testing.T)       { runTaskAreaPostgres(t, "origins") }
func TestTasksAreaPostgresPlayroom(t *testing.T)      { runTaskAreaPostgres(t, "playroom") }
func TestTasksAreaPostgresProject(t *testing.T)       { runTaskAreaPostgres(t, "project") }
func TestTasksAreaPostgresReads(t *testing.T)         { runTaskAreaPostgres(t, "reads") }
func TestTasksAreaPostgresReferencedAttachments(t *testing.T) {
	runTaskAreaPostgres(t, "referenced-attachments")
}
func TestTasksAreaPostgresRelayJobs(t *testing.T)    { runTaskAreaPostgres(t, "relay-jobs") }
func TestTasksAreaPostgresSourceEvents(t *testing.T) { runTaskAreaPostgres(t, "source_events") }
func TestTasksAreaPostgresSpawn(t *testing.T)        { runTaskAreaPostgres(t, "spawn") }
func TestTasksAreaPostgresTaskClose(t *testing.T)    { runTaskAreaPostgres(t, "task-close") }
func TestTasksAreaPostgresTasks(t *testing.T)        { runTaskAreaPostgres(t, "tasks") }
func TestTasksAreaPostgresThreads(t *testing.T)      { runTaskAreaPostgres(t, "threads") }
func TestTasksAreaPostgresTranslations(t *testing.T) { runTaskAreaPostgres(t, "translations") }
func TestTasksAreaPostgresWaits(t *testing.T)        { runTaskAreaPostgres(t, "waits") }
