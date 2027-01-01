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

// The tasks area's behaviour tests run on MySQL: a case is a function of a
// freshly migrated Store. A case registers itself from init() in its own file,
// so areas and PRs never edit a shared list. A case's area is the part of its
// name before the first "/", or its whole name when it has no "/".
//
// Each area has one top-level test, and the CI shard scripts deal those tests
// across the shards. TestTasksAreaEveryAreaHasTests fails, without a database,
// when an area has no top-level test.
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

// runTaskAreaMySQL runs one area's cases, each on its own migrated database.
// The database lease also fails the test when a case left a sync_log row
// without a sync_id.
func runTaskAreaMySQL(t *testing.T, area string) {
	for _, c := range taskAreaCasesOf(t, area) {
		t.Run(c.name, func(t *testing.T) { c.run(t, mysqlSchemaStore(t)) })
	}
}

// TestTasksAreaEveryAreaHasTests fails, without a database, for a registered
// case whose area has no top-level test. It reads the package's test files,
// whatever their build tags, and looks for calls of the form
// runTaskAreaMySQL(t, "<area>") made inside a Test function.
func TestTasksAreaEveryAreaHasTests(t *testing.T) {
	helpers := []string{"runTaskAreaMySQL"}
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

func TestMySQLTasksAreaTargetService(t *testing.T) { runTaskAreaMySQL(t, "TargetService") }
func TestMySQLTasksAreaAttachments(t *testing.T)   { runTaskAreaMySQL(t, "attachments") }
func TestMySQLTasksAreaChanges(t *testing.T)       { runTaskAreaMySQL(t, "changes") }
func TestMySQLTasksAreaCheckRun(t *testing.T)      { runTaskAreaMySQL(t, "check-run") }
func TestMySQLTasksAreaCloseRule(t *testing.T)     { runTaskAreaMySQL(t, "close_rule") }
func TestMySQLTasksAreaComments(t *testing.T)      { runTaskAreaMySQL(t, "comments") }
func TestMySQLTasksAreaCore(t *testing.T)          { runTaskAreaMySQL(t, "core") }
func TestMySQLTasksAreaDecisions(t *testing.T)     { runTaskAreaMySQL(t, "decisions") }
func TestMySQLTasksAreaDeploy(t *testing.T)        { runTaskAreaMySQL(t, "deploy") }
func TestMySQLTasksAreaDocRefs(t *testing.T)       { runTaskAreaMySQL(t, "doc_refs") }
func TestMySQLTasksAreaDocuments(t *testing.T)     { runTaskAreaMySQL(t, "documents") }
func TestMySQLTasksAreaDots(t *testing.T)          { runTaskAreaMySQL(t, "dots") }
func TestMySQLTasksAreaDrift(t *testing.T)         { runTaskAreaMySQL(t, "drift") }
func TestMySQLTasksAreaFlow(t *testing.T)          { runTaskAreaMySQL(t, "flow") }
func TestMySQLTasksAreaHierarchy(t *testing.T)     { runTaskAreaMySQL(t, "hierarchy") }
func TestMySQLTasksAreaHygiene(t *testing.T)       { runTaskAreaMySQL(t, "hygiene") }
func TestMySQLTasksAreaIntake(t *testing.T)        { runTaskAreaMySQL(t, "intake") }
func TestMySQLTasksAreaLedger(t *testing.T)        { runTaskAreaMySQL(t, "ledger") }
func TestMySQLTasksAreaOrders(t *testing.T)        { runTaskAreaMySQL(t, "orders") }
func TestMySQLTasksAreaOrigins(t *testing.T)       { runTaskAreaMySQL(t, "origins") }
func TestMySQLTasksAreaPlayroom(t *testing.T)      { runTaskAreaMySQL(t, "playroom") }
func TestMySQLTasksAreaProject(t *testing.T)       { runTaskAreaMySQL(t, "project") }
func TestMySQLTasksAreaReads(t *testing.T)         { runTaskAreaMySQL(t, "reads") }
func TestMySQLTasksAreaReferencedAttachments(t *testing.T) {
	runTaskAreaMySQL(t, "referenced-attachments")
}
func TestMySQLTasksAreaRelayJobs(t *testing.T)    { runTaskAreaMySQL(t, "relay-jobs") }
func TestMySQLTasksAreaSourceEvents(t *testing.T) { runTaskAreaMySQL(t, "source_events") }
func TestMySQLTasksAreaSpawn(t *testing.T)        { runTaskAreaMySQL(t, "spawn") }
func TestMySQLTasksAreaTaskClose(t *testing.T)    { runTaskAreaMySQL(t, "task-close") }
func TestMySQLTasksAreaTasks(t *testing.T)        { runTaskAreaMySQL(t, "tasks") }
func TestMySQLTasksAreaThreads(t *testing.T)      { runTaskAreaMySQL(t, "threads") }
func TestMySQLTasksAreaTranslations(t *testing.T) { runTaskAreaMySQL(t, "translations") }
func TestMySQLTasksAreaWaits(t *testing.T)        { runTaskAreaMySQL(t, "waits") }
