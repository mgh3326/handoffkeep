//go:build mysql

package store

import (
	"testing"

	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// runTaskAreaMySQL runs one area's dialect-neutral cases of
// tasks_area_cases_test.go on MySQL, each on its own database. The database
// cleanup also fails the test when a case left a sync_log row without a sync_id.
func runTaskAreaMySQL(t *testing.T, area string) {
	for _, c := range taskAreaCasesOf(t, area) {
		t.Run(c.name, func(t *testing.T) {
			s, err := Open(t.Context(), testdb.MySQLDatabase(t))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(s.Close)
			c.run(t, s)
		})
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
