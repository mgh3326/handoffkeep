package tests

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
)

func TestUIWorkRecords(t *testing.T) {
	url := testDatabase(t)
	s, err := store.Open(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	pool := openTestDB(t, url)
	suffix := fmt.Sprint(time.Now().UnixNano())
	projects := []string{"work-a-" + suffix, "work-b-" + suffix}
	var tasks []store.Task
	for _, project := range projects {
		if _, err := s.AddTaskProject(t.Context(), project, "test"); err != nil {
			t.Fatal(err)
		}
		task, err := s.CreateTask(t.Context(), store.Task{Lane: "work-test", Title: "work record", Kind: "implement", CreatedBy: "test", Project: &project})
		if err != nil {
			t.Fatal(err)
		}
		tasks = append(tasks, task)
	}
	task := tasks[0]
	if _, _, err := s.AddTaskOrigin(t.Context(), task.ID, "test", store.TaskOriginInput{Provider: "github", Namespace: "example/repo", ExternalID: "42", DisplayRef: "#42"}); err != nil {
		t.Fatal(err)
	}
	for _, doc := range []store.Document{
		{Key: "work/one", Kind: "report", Body: "example", CreatedBy: "test", TaskID: &task.ID, OriginClass: "job"},
		{Key: "work/two", Kind: "note", Body: "example", CreatedBy: "test", TaskID: &task.ID},
		{Key: "work/other", Kind: "note", Body: "example", CreatedBy: "test", TaskID: &tasks[1].ID, OriginClass: "authored"},
	} {
		if _, _, err := s.PutDocument(t.Context(), doc); err != nil {
			t.Fatal(err)
		}
	}
	changeRes, err := pool.ExecContext(t.Context(), `INSERT INTO changes(repo,pr_number,state,opened_at,created_at,updated_at) VALUES('example/repo',42,'open',now(),now(),now())`)
	if err != nil {
		t.Fatal(err)
	}
	changeID, err := changeRes.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(t.Context(), `INSERT INTO change_tasks(change_id,task_id,relation,created_at) VALUES(?,?,'implements',now())`, changeID, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(t.Context(), `INSERT INTO reviews(change_id,reviewed_head,round,pass,lens,high,recorded_at) VALUES(?,'head',1,1,'security',NULL,now()),(?,'head',1,1,'correctness',2,now())`, changeID, changeID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 101; i++ {
		id := fmt.Sprintf("work-%s-%03d", suffix, i)
		if _, _, err := s.ClaimJob(t.Context(), store.Job{JobID: id, TaskID: &task.ID, Host: "test-host", CreatedBy: "test"}); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.ExecContext(t.Context(), `UPDATE jobs SET skills='[{"name":"test","source":"local","version_or_hash":"v1","calls":2}]', skills_supported=true WHERE job_id=?`, id); err != nil {
			t.Fatal(err)
		}
	}
	fixture := newUIJWTFixture(t)
	h := newUITestServer(t, s, fixture, "", "", 0)
	defer h.Close()
	assertion := fixture.token(t, "admin@example.com", "ui-audience", time.Now().Add(time.Hour), nil)
	var list struct {
		Tasks []struct {
			ID int64 `json:"id"`
		} `json:"tasks"`
	}
	if status := boardJSON(t, h.Client(), h.URL+"/ui/api/board/tasks?project="+projects[0], assertion, &list); status != http.StatusOK || len(list.Tasks) != 1 || list.Tasks[0].ID != task.ID {
		t.Fatalf("list status=%d rows=%+v", status, list.Tasks)
	}
	var p struct {
		Projects []string `json:"projects"`
	}
	if status := boardJSON(t, h.Client(), h.URL+"/ui/api/board/projects", assertion, &p); status != http.StatusOK || !strings.Contains(strings.Join(p.Projects, ","), projects[0]) || !strings.Contains(strings.Join(p.Projects, ","), projects[1]) {
		t.Fatalf("projects=%+v status=%d", p, status)
	}
	var d map[string]any
	path := fmt.Sprintf("%s/ui/api/board/tasks/%d", h.URL, task.ID)
	if status := boardJSON(t, h.Client(), path, assertion, &d); status != http.StatusOK {
		t.Fatalf("detail status=%d", status)
	}
	for _, key := range []string{"task", "events", "dwell", "participants", "decision_requests", "origins", "changes", "jobs"} {
		if _, ok := d[key]; !ok {
			t.Errorf("missing %s", key)
		}
	}
	if len(d["origins"].([]any)) != 1 || len(d["changes"].([]any)[0].(map[string]any)["reviews"].([]any)) != 2 || len(d["jobs"].([]any)) != 100 || d["jobs_truncated"] != true {
		t.Fatalf("detail=%v", d)
	}
	docs := d["documents"].([]any)
	if len(docs) != 2 || d["documents_truncated"] != false {
		t.Fatalf("documents=%v", docs)
	}
	if docs[0].(map[string]any)["origin_class"] != "job" || docs[1].(map[string]any)["origin_class"] != "" {
		t.Fatalf("document classes=%v", docs)
	}
	for _, raw := range docs {
		if _, ok := raw.(map[string]any)["body"]; ok {
			t.Fatal("document body leaked")
		}
	}
	for _, j := range d["jobs"].([]any) {
		job := j.(map[string]any)
		if _, ok := job["result"]; ok {
			t.Fatal("result leaked")
		}
		if _, ok := job["usage"]; ok {
			t.Fatal("usage leaked")
		}
		if len(job["skills"].([]any)) != 1 {
			t.Fatal("missing skills")
		}
	}
	for _, statement := range []string{
		`ALTER TABLE task_origins DROP CHECK task_origins_provider_check`,
		`ALTER TABLE task_origins DROP INDEX task_origins_youtrack_task`,
		`ALTER TABLE task_origins DROP INDEX task_origins_youtrack_external`,
		`ALTER TABLE task_origins RENAME COLUMN provider TO invalid_provider`,
	} {
		if _, err := pool.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	res := uiRequest(t, h.Client(), http.MethodGet, path, assertion, "")
	defer res.Body.Close()
	if res.StatusCode != http.StatusInternalServerError || !strings.Contains(responseText(t, res), `"error":"internal_error"`) {
		t.Fatal("expected JSON 500")
	}
}
