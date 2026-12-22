package store

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/ytwrite"
)

// Comment refusal causes under comments authority youtrack in mode on
// (hk 9828): one case per row of docs/youtrack-write-protocol.md, shared by
// the PostgreSQL test and the MySQL twin (yt_comment_refusal_mysql_test.go).

type ytCommentRefusalCase struct {
	name  string
	slug  string
	setup func(t *testing.T, s *Store, slug string) int64
	want  func(slug string) string
}

func ytCommentRefusalCases() []ytCommentRefusalCase {
	return []ytCommentRefusalCase{
		{
			name: "row1_project_disagrees",
			slug: "r1",
			setup: func(t *testing.T, s *Store, slug string) int64 {
				s.SetYTIssuesMode(YTIssuesOff, "")
				was, now := slug+"-a", slug+"-b"
				ytcrProject(t, s, was, "0-2")
				ytcrProject(t, s, now, "0-3")
				task := ytcrTask(t, s, was)
				ytcrBind(t, s, task, "0-2")
				if _, _, err := s.SetTaskProject(t.Context(), task, now, "test", "move"); err != nil {
					t.Fatal(err)
				}
				return task
			},
			want: func(slug string) string {
				return fmt.Sprintf(`its YouTrack issue is in another YouTrack project than hk project %q; a retry does not help until the issue is moved`, slug+"-b")
			},
		},
		{
			name: "row1_project_empty",
			slug: "r1e",
			setup: func(t *testing.T, s *Store, slug string) int64 {
				s.SetYTIssuesMode(YTIssuesOff, "")
				project := slug + "-p"
				ytcrProject(t, s, project, "0-2")
				task := ytcrTask(t, s, project)
				ytcrBind(t, s, task, "0-2")
				// The project clear goes through a store transaction so MySQL
				// tags its sync_log row at commit (tx_helpers.go begin).
				tx, release, err := s.begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer release()
				defer tx.Rollback(t.Context())
				if err := s.lockTx(t.Context(), tx, coreTaskMutationLock); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(t.Context(), s.q(`UPDATE tasks SET project=NULL WHERE id=$1`, `UPDATE tasks SET project=NULL WHERE id=?`), task); err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				return task
			},
			want: func(string) string {
				return `its YouTrack issue is in another YouTrack project; its hk project is empty; a retry does not help until the issue is moved`
			},
		},
		{
			name: "row2_source_disagrees",
			slug: "r2",
			setup: func(t *testing.T, s *Store, slug string) int64 {
				s.SetYTIssuesMode(YTIssuesOff, "")
				project := slug + "-p"
				ytcrProject(t, s, project, "0-2")
				task := ytcrTask(t, s, project)
				ytcrBind(t, s, task, "0-2")
				now := time.Now().UTC()
				ytcrExec(t, s,
					`INSERT INTO task_origins(task_id,provider,namespace,external_id,snapshot_at,created_by,created_at,tenant,role)
					 VALUES($1,'youtrack','ytcr',$2,$3,'test',$4,$5,'origin')`,
					`INSERT INTO task_origins(task_id,provider,namespace,external_id,snapshot_at,created_by,created_at,tenant,role)
					 VALUES(?,'youtrack','ytcr',?,?,'test',?,?,'origin')`,
					task, "2-x-"+strconv.FormatInt(task, 10), now, now, ytcTenant)
				return task
			},
			want: func(string) string {
				return `its YouTrack link disagrees with task_origins; a retry does not help until that is fixed`
			},
		},
		{
			name: "row3_unbound_history",
			slug: "r3",
			setup: func(t *testing.T, s *Store, slug string) int64 {
				s.SetYTIssuesMode(YTIssuesOff, "")
				project := slug + "-p"
				ytcrProject(t, s, project, "0-2")
				task := ytcrTask(t, s, project)
				ytcrBind(t, s, task, "0-2")
				if _, err := s.UnbindYTTaskBinding(t.Context(), task, YTUnbindOptions{By: "operator", Reason: "test"}); err != nil {
					t.Fatal(err)
				}
				return task
			},
			want: func(string) string {
				return `it was unbound from its YouTrack issue; a retry does not help until it is bound again`
			},
		},
		{
			name: "row4_issue_refused",
			slug: "r4",
			setup: func(t *testing.T, s *Store, slug string) int64 {
				s.SetYTIssuesMode(YTIssuesOn, ytcTenant)
				project := slug + "-p"
				ytcrProject(t, s, project, "0-2")
				task := ytcrTask(t, s, project)
				opID := ytcrIssueOpID(t, s, task)
				if _, err := s.YTWriteLedger().Reject(t.Context(), time.Now().UTC(), opID, ytwrite.ReasonInvalidIssue, "test"); err != nil {
					t.Fatal(err)
				}
				return task
			},
			want: func(string) string {
				return `its YouTrack issue was refused (invalid_issue); a retry does not help`
			},
		},
		{
			name: "row5_issue_not_linked",
			slug: "r5",
			setup: func(t *testing.T, s *Store, slug string) int64 {
				s.SetYTIssuesMode(YTIssuesOn, ytcTenant)
				project := slug + "-p"
				ytcrProject(t, s, project, "0-2")
				task := ytcrTask(t, s, project)
				opID := ytcrIssueOpID(t, s, task)
				key := strconv.FormatInt(task, 10)
				// A conflicting map row makes the applied create publish no
				// binding (binding_conflict): the issue was created unlinked.
				ytcrAnchor(t, s, task, "2-777")
				if _, outcome, err := s.YTWriteLedger().Claim(t.Context(), time.Now().UTC(), opID); err != nil || outcome != ytwrite.ClaimClaimed {
					t.Fatalf("claim issue_create: %s %v", outcome, err)
				}
				maps := []ytwrite.MapRow{{EntityKind: "task", HKKey: key, YTID: "2-888", YTParentID: "0-2", OpID: opID}}
				applied, err := s.YTWriteLedger().Apply(t.Context(), time.Now().UTC(), opID, "2-888", maps)
				if err != nil || applied.State != ytwrite.StateApplied || applied.Reason != ytwrite.ReasonBindingConflict {
					t.Fatalf("apply issue_create: %+v %v", applied, err)
				}
				return task
			},
			want: func(string) string {
				return `its YouTrack issue was created but not linked; a retry does not help`
			},
		},
		{
			name: "row6_project_unmapped",
			slug: "r6",
			setup: func(t *testing.T, s *Store, slug string) int64 {
				s.SetYTIssuesMode(YTIssuesOff, "")
				project := slug + "-p"
				ytcrProject(t, s, project, "")
				return ytcrTask(t, s, project)
			},
			want: func(slug string) string {
				return fmt.Sprintf(`hk project %q has no YouTrack project; a retry does not help until it gets one`, slug+"-p")
			},
		},
		{
			name: "row7_intent_creating",
			slug: "r7",
			setup: func(t *testing.T, s *Store, slug string) int64 {
				s.SetYTIssuesMode(YTIssuesOn, ytcTenant)
				project := slug + "-p"
				ytcrProject(t, s, project, "")
				task := ytcrTask(t, s, project)
				// The task recorded an intent at create time; the project maps
				// now, so the intent pass will prepare its issue_create op.
				if err := s.PutYouTrackProject(t.Context(), YouTrackProject{HKProject: project, ProjectID: "0-2", ShortName: "HK"}); err != nil {
					t.Fatal(err)
				}
				return task
			},
			want: func(string) string {
				return `its YouTrack issue is about to be created; retry in a minute`
			},
		},
		{
			name: "row8_nothing_creating",
			slug: "r8",
			setup: func(t *testing.T, s *Store, slug string) int64 {
				s.SetYTIssuesMode(YTIssuesOff, "")
				project := slug + "-p"
				ytcrProject(t, s, project, "0-2")
				return ytcrTask(t, s, project)
			},
			want: func(string) string {
				return `it has no YouTrack issue and none is being created; a retry does not help`
			},
		},
	}
}

func ytcrEnable(t *testing.T, s *Store) {
	t.Helper()
	s.SetYTCommentsMode(YTCommentsOn)
	if _, _, err := s.SetYTAuthority(t.Context(), []YTAuthorityKind{YTAuthorityComments}, YTAuthorityYouTrack, "operator", "comment refusal test"); err != nil {
		t.Fatal(err)
	}
}

func ytcrCheckCase(t *testing.T, s *Store, tc ytCommentRefusalCase) {
	t.Helper()
	task := tc.setup(t, s, tc.slug)
	_, err := s.CreateTaskComment(t.Context(), task, "worker", "refusal body")
	if !errors.Is(err, ErrYTCommentUnsendable) {
		t.Fatalf("comment on task %d: err = %v, want ErrYTCommentUnsendable", task, err)
	}
	got, ok := strings.CutPrefix(err.Error(), ErrYTCommentUnsendable.Error()+": ")
	if !ok {
		t.Fatalf("error text = %q, want the sentinel prefix", err.Error())
	}
	if want := tc.want(tc.slug); got != want {
		t.Fatalf("reason = %q, want %q", got, want)
	}
}

func ytcrExec(t *testing.T, s *Store, postgres, mysql string, args ...any) {
	t.Helper()
	if _, err := s.db().Exec(t.Context(), s.q(postgres, mysql), args...); err != nil {
		t.Fatalf("%s: %v", postgres, err)
	}
}

func ytcrProject(t *testing.T, s *Store, project, projectID string) {
	t.Helper()
	if _, err := s.AddTaskProject(t.Context(), project, "test"); err != nil {
		t.Fatalf("add project %s: %v", project, err)
	}
	if projectID == "" {
		return
	}
	if err := s.PutYouTrackProject(t.Context(), YouTrackProject{HKProject: project, ProjectID: projectID, ShortName: "HK"}); err != nil {
		t.Fatalf("map project %s: %v", project, err)
	}
}

func ytcrTask(t *testing.T, s *Store, project string) int64 {
	t.Helper()
	x, err := s.CreateTask(t.Context(), Task{Lane: "ytcr-lane", Title: "ytcr task " + project, Kind: "implement", CreatedBy: "test", Project: &project})
	if err != nil {
		t.Fatalf("create task in %s: %v", project, err)
	}
	return x.ID
}

func ytcrBind(t *testing.T, s *Store, task int64, projectID string) {
	t.Helper()
	id := strconv.FormatInt(task, 10)
	b := YTTaskBinding{TaskID: task, Tenant: ytcTenant, IssueID: "2-" + id, IssueReadable: "HK-" + id, ProjectID: projectID, BoundBy: "operator"}
	verified, err := s.YTCanaryCandidate(t.Context(), task)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddYTTaskBinding(t.Context(), b, verified); err != nil {
		t.Fatalf("bind task %d: %v", task, err)
	}
}

func ytcrIssueOpID(t *testing.T, s *Store, task int64) int64 {
	t.Helper()
	var id int64
	err := s.db().QueryRow(t.Context(), s.q(
		`SELECT id FROM yt_write_ops WHERE principal=$1 AND kind=$2 AND idem_key=$3 AND entity_kind='task' AND entity_id=$4`,
		`SELECT id FROM yt_write_ops WHERE principal=? AND kind=? AND idem_key=? AND entity_kind='task' AND entity_id=?`),
		YTIssuePrincipal, ytwrite.KindIssueCreate, ytwrite.IssueKey(task), strconv.FormatInt(task, 10)).Scan(&id)
	if err != nil {
		t.Fatalf("issue_create op of task %d: %v", task, err)
	}
	return id
}

func ytcrAnchor(t *testing.T, s *Store, task int64, issue string) {
	t.Helper()
	key := strconv.FormatInt(task, 10)
	anchor, _, err := s.YTWriteLedger().Prepare(t.Context(), time.Now().UTC(), ytwrite.NewOp{
		Principal: "test", Kind: ytwrite.KindCommentAppend, Key: "ytcr-anchor-" + key, PayloadSHA: "x",
		Payload: []byte(`{"body":"x"}`), EntityKind: "task", EntityID: "999999", YTTargetID: "2-1", Actor: "a", Tenant: ytcTenant})
	if err != nil {
		t.Fatalf("prepare anchor: %v", err)
	}
	ytcrExec(t, s,
		`INSERT INTO yt_entity_map(entity_kind,hk_key,yt_id,op_id,created_at) VALUES('task',$1,$2,$3,$4)`,
		`INSERT INTO yt_entity_map(entity_kind,hk_key,yt_id,op_id,created_at) VALUES('task',?,?,?,?)`,
		key, issue, anchor.ID, time.Now().UTC())
}

func TestYTCommentRefusalReasonPerRow(t *testing.T) {
	for _, tc := range ytCommentRefusalCases() {
		t.Run(tc.name, func(t *testing.T) {
			s := schemaStore(t, "ytcr_"+tc.slug)
			ytcrEnable(t, s)
			ytcrCheckCase(t, s, tc)
		})
	}
}

func TestYTCommentRefusalLogsOneLineWithoutBody(t *testing.T) {
	s := schemaStore(t, "ytcr_log")
	ytcrEnable(t, s)
	s.SetYTIssuesMode(YTIssuesOff, "")

	refusedProject := "ytcr-log-refused"
	ytcrProject(t, s, refusedProject, "0-2")
	refused := ytcrTask(t, s, refusedProject)

	acceptedProject := "ytcr-log-accepted"
	ytcrProject(t, s, acceptedProject, "0-2")
	accepted := ytcrTask(t, s, acceptedProject)
	ytcrBind(t, s, accepted, "0-2")

	logs := ytbLog(t)
	const body = "ytcr-secret-body-<token>"
	if _, err := s.CreateTaskComment(t.Context(), refused, "worker", body); !errors.Is(err, ErrYTCommentUnsendable) {
		t.Fatalf("refused comment err = %v", err)
	}
	if _, err := s.CreateTaskComment(t.Context(), accepted, "worker", "accepted body"); err != nil {
		t.Fatalf("accepted comment err = %v", err)
	}
	out := logs()
	wantLine := fmt.Sprintf(`ytwrite.comment_refused task_id=%d project=%q cause=no_issue`, refused, refusedProject)
	count := 0
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, "ytwrite.comment_refused ") {
			continue
		}
		count++
		if !strings.Contains(line, wantLine) {
			t.Errorf("refusal line = %q, want it to contain %q", line, wantLine)
		}
	}
	if count != 1 {
		t.Fatalf("ytwrite.comment_refused lines = %d, logs %q", count, out)
	}
	if strings.Contains(out, body) {
		t.Fatalf("logs contain the refused body: %q", out)
	}
}
