package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func init() {
	registerTaskAreaCase("playroom/comment-and-replay", playroomCaseCommentAndReplay)
	registerTaskAreaCase("playroom/outcomes-and-neighbors", playroomCaseOutcomes)
	registerTaskAreaCase("playroom/unsendable-outcome", playroomCaseUnsendable)
	registerTaskAreaCase("playroom/decision-wait-unchanged", playroomCaseDecisionWait)
	registerTaskAreaCase("playroom/notice-timing", playroomCaseNotice)
	registerTaskAreaCase("playroom/discussion-and-lane-check", playroomCaseDiscussionAndLaneCheck)
	registerTaskAreaCase("playroom/leak-and-shape", playroomCaseLeakAndShape)
}

func TestPlayroomCommentBody(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ptr := func(s string) *string { return &s }
	base := PlayroomNote{ID: "note_abc", Page: "abcdefgh", Item: 2, At: at}
	for _, tc := range []struct {
		name      string
		note      PlayroomNote
		wantLine2 string
		wantText  string
		wantFence int
	}{
		{
			name: "photo and choice",
			note: func() PlayroomNote {
				n := base
				n.Where = &PlayroomWhere{X: 0.41, Y: 0.2, IsPhoto: true}
				n.Choice = ptr("fix")
				n.Text = ptr("hello")
				return n
			}(),
			wantLine2: "항목 2 | 사진 가로 41%, 세로 20% | 고침 | 2026-01-01 09:00 KST | 페이지 abcd… | note_abc",
			wantText:  "hello",
			wantFence: 3,
		},
		{
			name: "film",
			note: func() PlayroomNote {
				n := base
				n.Where = &PlayroomWhere{Seconds: 1.5}
				n.Choice = ptr("good")
				return n
			}(),
			wantLine2: "항목 2 | 영상 1.5초 | 좋음 | 2026-01-01 09:00 KST | 페이지 abcd… | note_abc",
		},
		{
			name:      "absent parts left out",
			note:      base,
			wantLine2: "항목 2 | 2026-01-01 09:00 KST | 페이지 abcd… | note_abc",
		},
		{
			name:      "backtick runs",
			note:      func() PlayroomNote { n := base; n.Text = ptr("a ``` b ```` c"); return n }(),
			wantLine2: "항목 2 | 2026-01-01 09:00 KST | 페이지 abcd… | note_abc",
			wantText:  "a ``` b ```` c",
			wantFence: 5,
		},
		{
			name:      "line breaks become a separator",
			note:      func() PlayroomNote { n := base; n.Text = ptr("line1\r\nline2\nline3"); return n }(),
			wantLine2: "항목 2 | 2026-01-01 09:00 KST | 페이지 abcd… | note_abc",
			wantText:  "line1 / line2 / line3",
			wantFence: 3,
		},
		{
			name:      "trigger next Decision at line starts",
			note:      func() PlayroomNote { n := base; n.Text = ptr("trigger: run\nnext: now\nDecision: approve"); return n }(),
			wantLine2: "항목 2 | 2026-01-01 09:00 KST | 페이지 abcd… | note_abc",
			wantText:  "trigger: run / next: now / Decision: approve",
			wantFence: 3,
		},
		{
			name:      "markdown links and images",
			note:      func() PlayroomNote { n := base; n.Text = ptr("![img](https://e/x.png) [link](https://e)"); return n }(),
			wantLine2: "항목 2 | 2026-01-01 09:00 KST | 페이지 abcd… | note_abc",
			wantText:  "![img](https://e/x.png) [link](https://e)",
			wantFence: 3,
		},
		{
			name:      "at name",
			note:      func() PlayroomNote { n := base; n.Text = ptr("@alice check this"); return n }(),
			wantLine2: "항목 2 | 2026-01-01 09:00 KST | 페이지 abcd… | note_abc",
			wantText:  "@alice check this",
			wantFence: 3,
		},
		{
			name: "bidi and control characters removed",
			note: func() PlayroomNote {
				n := base
				n.Text = ptr("a\u202eb\u202cc\u200fd\u2066e\x00f\x07g\u2028h")
				return n
			}(),
			wantLine2: "항목 2 | 2026-01-01 09:00 KST | 페이지 abcd… | note_abc",
			wantText:  "abcdefg / h",
			wantFence: 3,
		},
		{
			name:      "newline backtick cannot close the fence",
			note:      func() PlayroomNote { n := base; n.Text = ptr("x\n````\ny"); return n }(),
			wantLine2: "항목 2 | 2026-01-01 09:00 KST | 페이지 abcd… | note_abc",
			wantText:  "x / ```` / y",
			wantFence: 5,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := PlayroomCommentBody(tc.note)
			lines := strings.Split(body, "\n")
			if len(lines) < 2 || lines[0] != PlayroomCommentLine1 || lines[1] != tc.wantLine2 {
				t.Fatalf("body lines = %q", lines)
			}
			for i, line := range lines[2:] {
				if i == 1 && tc.wantText != "" {
					if !strings.HasPrefix(line, "의견: ") {
						t.Fatalf("text line does not start with 의견: %q", line)
					}
					continue
				}
				for _, bad := range []string{"trigger:", "next:", "Decision", "@", "![", "["} {
					if strings.HasPrefix(line, bad) {
						t.Fatalf("line %q starts with %q", line, bad)
					}
				}
			}
			if tc.wantText == "" {
				if len(lines) != 2 {
					t.Fatalf("no text: body = %q", body)
				}
				return
			}
			fence := strings.Repeat("`", tc.wantFence)
			want := PlayroomCommentLine1 + "\n" + tc.wantLine2 + "\n" + fence + "\n의견: " + tc.wantText + "\n" + fence
			if body != want {
				t.Fatalf("body =\n%s\nwant\n%s", body, want)
			}
			for _, r := range body {
				if r == '\u202e' || r == '\u202c' || r == '\u200f' || r == '\u2066' || r == '\x00' || r == '\x07' || r == '\u2028' || (r < 0x20 && r != '\n') {
					t.Fatalf("body still holds %U", r)
				}
			}
		})
	}
}

func TestPlayroomParseAndFence(t *testing.T) {
	page := "pageMARKER0123456789ab"
	raw := func(v map[string]any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	valid := map[string]any{"id": "note-1", "task": 12, "page": page, "item": 1, "where": map[string]any{"x": 0.5, "y": 1}, "text": "hi", "choice": "good", "at": "2026-01-01T00:00:00.000Z", "unknown": map[string]any{"x": 1}}
	note, status := parsePlayroomNote(raw(valid))
	sum := sha256.Sum256([]byte(page))
	if status != playroomParseOK || note.ID != "note-1" || note.TaskID == nil || *note.TaskID != 12 || note.PageSHA256 != hex.EncodeToString(sum[:]) || note.Where == nil || !note.Where.IsPhoto || note.Where.X != 0.5 || note.Item != 1 {
		t.Fatalf("valid note = %+v status=%d", note, status)
	}
	for _, id := range []string{"", "a b", strings.Repeat("a", 65), "bad!"} {
		bad := copyMap(valid)
		bad["id"] = id
		if _, status := parsePlayroomNote(raw(bad)); status != playroomParseInvalidID {
			t.Errorf("id %q status=%d, want invalid id", id, status)
		}
	}
	for _, change := range []func(map[string]any){
		func(m map[string]any) { m["task"] = "12" },
		func(m map[string]any) { m["task"] = 0 },
		func(m map[string]any) { m["page"] = "" },
		func(m map[string]any) { m["item"] = 0 },
		func(m map[string]any) { m["item"] = nil },
		func(m map[string]any) { m["where"] = map[string]any{"x": 1.2, "y": 0} },
		func(m map[string]any) { m["where"] = map[string]any{"x": 0.5} },
		func(m map[string]any) { m["where"] = map[string]any{"t": -1} },
		func(m map[string]any) { m["where"] = map[string]any{"t": 1, "x": 0.5} },
		func(m map[string]any) { m["text"] = strings.Repeat("a", 501) },
		func(m map[string]any) { m["choice"] = "great" },
		func(m map[string]any) { m["at"] = "not-a-time" },
		func(m map[string]any) { m["at"] = nil },
	} {
		bad := copyMap(valid)
		change(bad)
		if n, status := parsePlayroomNote(raw(bad)); status != playroomParseMalformed || n.ID != "note-1" || n.Malformed != true {
			t.Errorf("malformed %v: note=%+v status=%d", bad, n, status)
		}
	}
	// Null task, where, text and choice are the contract's empty parts.
	empty := map[string]any{"id": "note-2", "task": nil, "page": page, "item": 100, "where": map[string]any{"t": 1.5}, "text": nil, "choice": nil, "at": "2026-01-01T00:00:00+09:00"}
	n, status := parsePlayroomNote(raw(empty))
	if status != playroomParseOK || n.TaskID != nil || n.Text != nil || n.Choice != nil || n.Where == nil || n.Where.IsPhoto || n.Where.Seconds != 1.5 || !n.At.Equal(time.Date(2025, 12, 31, 15, 0, 0, 0, time.UTC)) {
		t.Fatalf("empty parts = %+v status=%d", n, status)
	}
	// A 500-character text is accepted, 501 is malformed.
	okText := copyMap(valid)
	okText["text"] = strings.Repeat("가", 500)
	if _, status := parsePlayroomNote(raw(okText)); status != playroomParseOK {
		t.Fatalf("500 chars status=%d", status)
	}
	// Fence length is one more than the longest run, at least three.
	for text, want := range map[string]int{"": 3, "a ` b": 3, "a `` b": 3, "a ``` b": 4, "``````": 7} {
		if got := playroomFenceLen(text); got != want {
			t.Errorf("fence(%q)=%d, want %d", text, got, want)
		}
	}
}

func copyMap(m map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

func playroomRawNote(id string, task any, page, text string, at time.Time, choice any, where any) []byte {
	m := map[string]any{
		"id": id, "task": task, "page": page, "item": 2,
		"where": where, "text": nil, "choice": choice,
		"at": at.UTC().Format(time.RFC3339Nano),
	}
	if text != "" {
		m["text"] = text
	}
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return b
}

func playroomExec(t *testing.T, s *Store, query string, args ...any) {
	t.Helper()
	ctx := t.Context()
	tx, release, err := s.begin(ctx)
	flowMust(t, err)
	defer release()
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, s.q(query, mysqlPlaceholders(query)), args...)
	flowMust(t, err)
	flowMust(t, tx.Commit(ctx))
}

func playroomTask(t *testing.T, s *Store) Task {
	t.Helper()
	x := flowCaseTask(t, s, "implement")
	// A lane whose name is unique within the case, so a notice targets it.
	lane := flowCaseName("playroom-lane")
	playroomExec(t, s, `UPDATE tasks SET lane=$1 WHERE id=$2`, lane, x.ID)
	x = flowCaseGet(t, s, x.ID)
	if x.Lane != lane {
		t.Fatalf("task lane=%q, want %q", x.Lane, lane)
	}
	return x
}

func playroomCount(t *testing.T, s *Store, query string, args ...any) int64 {
	t.Helper()
	var n int64
	err := s.db().QueryRow(t.Context(), s.q(query, mysqlPlaceholders(query)), args...).Scan(&n)
	flowMust(t, err)
	return n
}

func playroomCaseCommentAndReplay(t *testing.T, s *Store) {
	ctx := t.Context()
	x := playroomTask(t, s)
	at := time.Date(2026, 12, 31, 1, 2, 3, 0, time.UTC)
	page := "pageREPLAY0123456789ab"
	a := playroomRawNote("aaa111", x.ID, page, "first note", at, "fix", map[string]any{"x": 0.41, "y": 0.2})
	b := playroomRawNote("bbb222", x.ID, page, "second note", at.Add(time.Second), "good", nil)
	for _, raw := range [][]byte{a, b} {
		outcome, err := s.IngestPlayroomNote(ctx, raw, at.Add(2*time.Second))
		flowMust(t, err)
		if outcome != PlayroomOutcomeCommented {
			t.Fatalf("ingest outcome=%q, want commented", outcome)
		}
	}
	if n := playroomCount(t, s, `SELECT count(*) FROM task_comments WHERE task_id=$1 AND author=$2`, x.ID, PlayroomAuthor); n != 2 {
		t.Fatalf("comments=%d, want 2", n)
	}
	// The same answer read again: no second comment, duplicate outcomes.
	for _, raw := range [][]byte{a, b} {
		outcome, err := s.IngestPlayroomNote(ctx, raw, at.Add(3*time.Second))
		flowMust(t, err)
		if outcome != PlayroomOutcomeDuplicate {
			t.Fatalf("replay outcome=%q, want duplicate", outcome)
		}
	}
	if n := playroomCount(t, s, `SELECT count(*) FROM task_comments WHERE task_id=$1 AND author=$2`, x.ID, PlayroomAuthor); n != 2 {
		t.Fatalf("comments after replay=%d, want 2", n)
	}
	if err := s.SetPlayroomCursor(ctx, "https://playroom.example", "2", at); err != nil {
		t.Fatal(err)
	}
	cursor, err := s.PlayroomCursor(ctx, "https://playroom.example")
	if err != nil || cursor != "2" {
		t.Fatalf("cursor=%q err=%v", cursor, err)
	}
	// Rows hold the page digest and the comment id, never the note text or page.
	sum := sha256.Sum256([]byte(page))
	var digest string
	var commentID int64
	err = s.db().QueryRow(ctx, s.q(`SELECT page_sha256,comment_id FROM playroom_notes WHERE note_id=$1`, `SELECT page_sha256,comment_id FROM playroom_notes WHERE note_id=?`), "aaa111").Scan(&digest, &commentID)
	flowMust(t, err)
	if digest != hex.EncodeToString(sum[:]) || commentID == 0 {
		t.Fatalf("row digest=%q comment_id=%d", digest, commentID)
	}
	var body string
	err = s.db().QueryRow(ctx, s.q(`SELECT body FROM task_comments WHERE id=$1`, `SELECT body FROM task_comments WHERE id=?`), commentID).Scan(&body)
	flowMust(t, err)
	if !strings.Contains(body, "의견: first note") || !strings.HasPrefix(body, PlayroomCommentLine1+"\n") {
		t.Fatalf("comment body=%q", body)
	}
}

func playroomCaseOutcomes(t *testing.T, s *Store) {
	ctx := t.Context()
	x := playroomTask(t, s)
	at := time.Date(2026, 12, 31, 2, 0, 0, 0, time.UTC)
	notes := []struct {
		id   string
		raw  []byte
		want string
	}{
		{"ok-1", playroomRawNote("ok-1", x.ID, "pagesuccess0123456789a", "first good", at, "good", nil), PlayroomOutcomeCommented},
		{"no-task", playroomRawNote("no-task", nil, "pagesuccess0123456789a", "no task", at.Add(time.Second), "fix", nil), PlayroomOutcomeNoTask},
		{"missing-task", playroomRawNote("missing-task", int64(987654321), "pagesuccess0123456789a", "missing", at.Add(2*time.Second), nil, nil), PlayroomOutcomeTaskNotFound},
		{"secret-note", playroomRawNote("secret-note", x.ID, "pagesuccess0123456789a", "AKIA"+"ABCDEFGHIJKLMNOP", at.Add(3*time.Second), nil, nil), PlayroomOutcomeSecret},
		{"bad-choice", playroomRawNote("bad-choice", x.ID, "pagesuccess0123456789a", "bad", at.Add(4*time.Second), "great", nil), PlayroomOutcomeMalformed},
		{"long-text", playroomRawNote("long-text", x.ID, "pagesuccess0123456789a", strings.Repeat("가", 501), at.Add(5*time.Second), nil, nil), PlayroomOutcomeMalformed},
		{"bad id", []byte(`{"id":"bad id","task":1,"page":"p","item":1,"text":"x","at":"2026-01-01T00:00:00Z"}`), PlayroomOutcomeInvalidID},
		{"ok-2", playroomRawNote("ok-2", x.ID, "pagesuccess0123456789a", "second good", at.Add(6*time.Second), "unsure", nil), PlayroomOutcomeCommented},
	}
	for _, n := range notes {
		got, err := s.IngestPlayroomNote(ctx, n.raw, at.Add(10*time.Second))
		flowMust(t, err)
		if got != n.want {
			t.Errorf("%s outcome=%q, want %q", n.id, got, n.want)
		}
	}
	if n := playroomCount(t, s, `SELECT count(*) FROM task_comments WHERE task_id=$1 AND author=$2`, x.ID, PlayroomAuthor); n != 2 {
		t.Fatalf("comments=%d, want the two around the skips", n)
	}
	if n := playroomCount(t, s, `SELECT count(*) FROM playroom_notes WHERE note_id=$1`, "bad id"); n != 0 {
		t.Fatalf("invalid id left %d rows", n)
	}
	for id, want := range map[string]string{
		"ok-1": PlayroomOutcomeCommented, "no-task": PlayroomOutcomeNoTask, "missing-task": PlayroomOutcomeTaskNotFound,
		"secret-note": PlayroomOutcomeSecret, "bad-choice": PlayroomOutcomeMalformed, "long-text": PlayroomOutcomeMalformed, "ok-2": PlayroomOutcomeCommented,
	} {
		var outcome string
		err := s.db().QueryRow(ctx, s.q(`SELECT outcome FROM playroom_notes WHERE note_id=$1`, `SELECT outcome FROM playroom_notes WHERE note_id=?`), id).Scan(&outcome)
		flowMust(t, err)
		if outcome != want {
			t.Errorf("%s outcome=%q, want %q", id, outcome, want)
		}
	}
}

func playroomCaseUnsendable(t *testing.T, s *Store) {
	ctx := t.Context()
	s.SetYTCommentsMode(YTCommentsOn)
	t.Cleanup(func() {
		s.SetYTCommentsMode(YTCommentsOff)
		_, _, _ = s.SetYTAuthority(context.Background(), []YTAuthorityKind{YTAuthorityComments}, YTAuthorityHK, "tester", "playroom cleanup")
	})
	if _, _, err := s.SetYTAuthority(ctx, []YTAuthorityKind{YTAuthorityComments}, YTAuthorityYouTrack, "tester", "playroom test"); err != nil {
		t.Fatal(err)
	}
	x := playroomTask(t, s)
	at := time.Date(2026, 12, 31, 3, 0, 0, 0, time.UTC)
	note := playroomRawNote("unsendable-1", x.ID, "pageunsend0123456789ab", "note that has no YouTrack copy", at, "fix", nil)
	outcome, err := s.IngestPlayroomNote(ctx, note, at)
	flowMust(t, err)
	if outcome != PlayroomOutcomeUnsendable {
		t.Fatalf("outcome=%q, want unsendable", outcome)
	}
	if n := playroomCount(t, s, `SELECT count(*) FROM task_comments WHERE task_id=$1 AND author=$2`, x.ID, PlayroomAuthor); n != 0 {
		t.Fatalf("unsendable left %d comments", n)
	}
	if n := playroomCount(t, s, `SELECT count(*) FROM playroom_notes WHERE note_id=$1 AND outcome=$2`, "unsendable-1", PlayroomOutcomeUnsendable); n != 1 {
		t.Fatalf("unsendable row=%d", n)
	}
}

type playroomSnapshot struct {
	task   string
	decide string
	wait   string
}

func playroomSnapshotOf(t *testing.T, s *Store, taskID int64) playroomSnapshot {
	t.Helper()
	ctx := t.Context()
	var snap playroomSnapshot
	var state, title string
	var awaiting int64
	var updated time.Time
	flowMust(t, s.db().QueryRow(ctx, s.q(`SELECT state,CASE WHEN awaiting_decision THEN 1 ELSE 0 END,title,updated_at FROM tasks WHERE id=$1`, `SELECT state,CASE WHEN awaiting_decision THEN 1 ELSE 0 END,title,updated_at FROM tasks WHERE id=?`), taskID).Scan(&state, &awaiting, &title, &updated))
	snap.task = state + "|" + playroomItoa(awaiting) + "|" + title + "|" + updated.UTC().Format(time.RFC3339Nano)
	rows, err := s.db().Query(ctx, s.q(`SELECT id,status,question,answer,answered_by,updated_at FROM decision_requests WHERE task_id=$1 ORDER BY id`, `SELECT id,status,question,answer,answered_by,updated_at FROM decision_requests WHERE task_id=? ORDER BY id`), taskID)
	flowMust(t, err)
	var b strings.Builder
	for rows.Next() {
		var id int64
		var status, question, answer, answeredBy string
		var at time.Time
		flowMust(t, rows.Scan(&id, &status, &question, &answer, &answeredBy, &at))
		b.WriteString(playroomItoa(id) + "|" + status + "|" + question + "|" + answer + "|" + answeredBy + "|" + at.UTC().Format(time.RFC3339Nano) + ";")
	}
	flowMust(t, rows.Err())
	rows.Close()
	snap.decide = b.String()
	rows, err = s.db().Query(ctx, s.q(`SELECT on_kind,on_ref,reason,source,since,cleared_at,cleared_by,clear_note FROM task_waits WHERE task_id=$1 ORDER BY id`, `SELECT on_kind,on_ref,reason,source,since,cleared_at,cleared_by,clear_note FROM task_waits WHERE task_id=? ORDER BY id`), taskID)
	flowMust(t, err)
	b.Reset()
	for rows.Next() {
		var kind, ref, reason, source, clearedBy, clearNote string
		var since time.Time
		var clearedAt *time.Time
		flowMust(t, rows.Scan(&kind, &ref, &reason, &source, &since, &clearedAt, &clearedBy, &clearNote))
		cl := "null"
		if clearedAt != nil {
			cl = clearedAt.UTC().Format(time.RFC3339Nano)
		}
		b.WriteString(kind + "|" + ref + "|" + reason + "|" + source + "|" + since.UTC().Format(time.RFC3339Nano) + "|" + cl + "|" + clearedBy + "|" + clearNote + ";")
	}
	flowMust(t, rows.Err())
	rows.Close()
	snap.wait = b.String()
	return snap
}

func playroomCaseDecisionWait(t *testing.T, s *Store) {
	ctx := t.Context()
	x := playroomTask(t, s)
	at := time.Date(2026, 12, 31, 4, 0, 0, 0, time.UTC)
	playroomExec(t, s, `UPDATE tasks SET awaiting_decision=$1 WHERE id=$2`, true, x.ID)
	playroomExec(t, s, `INSERT INTO decision_requests(source,source_ref,task_id,job_id,lane,question,status,created_at,updated_at) VALUES('task_request',$1,$2,'',$3,'question?','open',$4,$5)`, flowCaseName("dr"), x.ID, x.Lane, at, at)
	playroomExec(t, s, `INSERT INTO task_waits(task_id,on_kind,on_ref,reason,since,source) VALUES($1,'operator','','wait for the operator',$2,'session:tester')`, x.ID, at)
	before := playroomSnapshotOf(t, s, x.ID)
	note := playroomRawNote("decision-wait", x.ID, "pagedecision0123456789", "opinion only", at, "unsure", nil)
	outcome, err := s.IngestPlayroomNote(ctx, note, at)
	flowMust(t, err)
	if outcome != PlayroomOutcomeCommented {
		t.Fatalf("outcome=%q, want commented", outcome)
	}
	after := playroomSnapshotOf(t, s, x.ID)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("a note changed the waiting task:\nbefore=%+v\nafter=%+v", before, after)
	}
}

func playroomOutbox(t *testing.T, s *Store, taskID int64) []NotificationOutbox {
	t.Helper()
	all, err := s.ListUnsentNotifications(t.Context(), 1000, time.Time{})
	flowMust(t, err)
	prefix := "playroom-notes:" + playroomItoa(taskID) + ":"
	var out []NotificationOutbox
	for _, n := range all {
		if strings.HasPrefix(n.EventID, prefix) {
			out = append(out, n)
		}
	}
	return out
}

func playroomCaseNotice(t *testing.T, s *Store) {
	ctx := t.Context()
	x := playroomTask(t, s)
	start := time.Date(2026, 12, 31, 5, 0, 0, 0, time.UTC)
	const marker = "NOTICE-TEXT-MARKER"
	for i := 0; i < 5; i++ {
		at := start.Add(time.Duration(i) * 30 * time.Second)
		raw := playroomRawNote("notice-"+playroomItoa(int64(i)), x.ID, "pagenotice0123456789a", marker+" "+playroomItoa(int64(i)), at, "fix", nil)
		outcome, err := s.IngestPlayroomNote(ctx, raw, at)
		flowMust(t, err)
		if outcome != PlayroomOutcomeCommented {
			t.Fatalf("note %d outcome=%q", i, outcome)
		}
	}
	// An unnotified row that is not commented is never counted or notified.
	playroomExec(t, s, `INSERT INTO playroom_notes(note_id,task_id,page_sha256,outcome,noted_at,fetched_at) VALUES($1,$2,$3,'no_task',$4,$5)`, "not-commented", x.ID, playroomPageHash("p"), start, start)
	newest := start.Add(2 * time.Minute)
	got, err := s.NotifyPlayroomNotes(ctx, newest.Add(PlayroomNoteQuiet-time.Second))
	flowMust(t, err)
	if len(got) != 0 {
		t.Fatalf("early notice=%+v", got)
	}
	if n := playroomCount(t, s, `SELECT count(*) FROM playroom_notes WHERE notified_at IS NOT NULL`); n != 0 {
		t.Fatalf("early notified rows=%d", n)
	}
	got, err = s.NotifyPlayroomNotes(ctx, newest.Add(PlayroomNoteQuiet))
	flowMust(t, err)
	if len(got) != 1 || got[0].TaskID != x.ID || got[0].Count != 5 {
		t.Fatalf("notice=%+v, want one for 5 notes", got)
	}
	outbox := playroomOutbox(t, s, x.ID)
	if len(outbox) != 1 || outbox[0].TargetLane != x.Lane || outbox[0].Kind != OutboxKindTaskDrift || strings.Contains(outbox[0].Text, marker) || !strings.Contains(outbox[0].Text, "5") || !strings.Contains(outbox[0].Text, "인증하지 않은") || !strings.Contains(outbox[0].Text, "comments "+playroomItoa(x.ID)) {
		t.Fatalf("outbox=%+v", outbox)
	}
	if n := playroomCount(t, s, `SELECT count(*) FROM playroom_notes WHERE outcome=$1 AND notified_at IS NULL`, PlayroomOutcomeCommented); n != 0 {
		t.Fatalf("unnotified commented rows=%d", n)
	}
	if n := playroomCount(t, s, `SELECT count(*) FROM playroom_notes WHERE note_id='not-commented' AND notified_at IS NULL`); n != 1 {
		t.Fatalf("non-commented row was notified")
	}
	// A second pass at the same time queues nothing more.
	got, err = s.NotifyPlayroomNotes(ctx, newest.Add(PlayroomNoteQuiet))
	flowMust(t, err)
	if len(got) != 0 || len(playroomOutbox(t, s, x.ID)) != 1 {
		t.Fatalf("second pass notices=%+v outbox=%d", got, len(playroomOutbox(t, s, x.ID)))
	}
	// A later note waiting its own three minutes gives one more notice.
	later := newest.Add(time.Minute)
	raw := playroomRawNote("notice-later", x.ID, "pagenotice0123456789a", marker+" later", later, "good", nil)
	_, err = s.IngestPlayroomNote(ctx, raw, later)
	flowMust(t, err)
	got, err = s.NotifyPlayroomNotes(ctx, later.Add(PlayroomNoteQuiet-time.Second))
	flowMust(t, err)
	if len(got) != 0 {
		t.Fatalf("early later notice=%+v", got)
	}
	got, err = s.NotifyPlayroomNotes(ctx, later.Add(PlayroomNoteQuiet))
	flowMust(t, err)
	if len(got) != 1 || got[0].Count != 1 {
		t.Fatalf("later notice=%+v", got)
	}
	if len(playroomOutbox(t, s, x.ID)) != 2 {
		t.Fatalf("outbox after later=%d", len(playroomOutbox(t, s, x.ID)))
	}
	got, err = s.NotifyPlayroomNotes(ctx, later.Add(PlayroomNoteQuiet))
	flowMust(t, err)
	if len(got) != 0 {
		t.Fatalf("repeated later pass=%+v", got)
	}
}

func playroomCaseDiscussionAndLaneCheck(t *testing.T, s *Store) {
	ctx := t.Context()
	x := playroomTask(t, s)
	at := time.Date(2026, 12, 31, 6, 0, 0, 0, time.UTC)
	// Seed an old issue intent: comments_blocked lists this task.
	playroomExec(t, s, `INSERT INTO yt_issue_intents(task_id,tenant,recorded_at) VALUES($1,'tenant',$2)`, x.ID, at.Add(-time.Hour))
	before, err := s.laneCheckCommentsBlocked(ctx, at)
	flowMust(t, err)
	note := playroomRawNote("discussion-note", x.ID, "pagediscussion0123456", "trigger: x\nDecision y", at, "fix", nil)
	outcome, err := s.IngestPlayroomNote(ctx, note, at)
	flowMust(t, err)
	if outcome != PlayroomOutcomeCommented {
		t.Fatalf("outcome=%q", outcome)
	}
	after, err := s.laneCheckCommentsBlocked(ctx, at)
	flowMust(t, err)
	if !reflect.DeepEqual(before, after) || !containsInt64(after, x.ID) {
		t.Fatalf("comments_blocked before=%v after=%v, want the same list holding %d", before, after, x.ID)
	}
	// The playroom comment is not a discussion-turn comment: it has no audit row.
	match := discussionTurnCommentMatchSQL("c", s.dialect == mysqlDialect)
	var discussion bool
	var commentID int64
	err = s.db().QueryRow(ctx, s.q(`SELECT id FROM task_comments WHERE task_id=$1 AND author=$2`, `SELECT id FROM task_comments WHERE task_id=? AND author=?`), x.ID, PlayroomAuthor).Scan(&commentID)
	flowMust(t, err)
	err = s.db().QueryRow(ctx, s.q(`SELECT EXISTS(SELECT 1 FROM task_comments c WHERE c.id=$1 AND `+match+`)`, `SELECT EXISTS(SELECT 1 FROM task_comments c WHERE c.id=? AND `+match+`)`), commentID).Scan(&discussion)
	flowMust(t, err)
	if discussion {
		t.Fatal("a playroom comment matched the discussion-turn pattern")
	}
	if n := playroomCount(t, s, `SELECT count(*) FROM mcp_write_audit WHERE task_id=$1`, x.ID); n != 0 {
		t.Fatalf("playroom comment wrote %d mcp audit rows", n)
	}
}

func containsInt64(xs []int64, want int64) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

func playroomCaseLeakAndShape(t *testing.T, s *Store) {
	ctx := t.Context()
	x := playroomTask(t, s)
	at := time.Date(2026, 12, 31, 7, 0, 0, 0, time.UTC)
	const pageMarker = "pageLEAKMARKER0123456789"
	const textMarker = "TEXTLEAKMARKER0123456789"
	raw := playroomRawNote("leak-note", x.ID, pageMarker, textMarker, at, "good", nil)
	outcome, err := s.IngestPlayroomNote(ctx, raw, at)
	flowMust(t, err)
	if outcome != PlayroomOutcomeCommented {
		t.Fatalf("outcome=%q", outcome)
	}
	if err := s.SetPlayroomCursor(ctx, "https://playroom.example", "42", at); err != nil {
		t.Fatal(err)
	}
	// No playroom_notes row holds the full page id; the table holds only its digest.
	rows, err := s.db().Query(ctx, `SELECT note_id,page_sha256,outcome FROM playroom_notes`)
	flowMust(t, err)
	for rows.Next() {
		var noteID, digest, outcome string
		flowMust(t, rows.Scan(&noteID, &digest, &outcome))
		if strings.Contains(noteID+digest+outcome, pageMarker) {
			t.Fatalf("playroom_notes holds the page id in row %q", noteID)
		}
	}
	flowMust(t, rows.Err())
	rows.Close()
	var pageDigest string
	err = s.db().QueryRow(ctx, s.q(`SELECT page_sha256 FROM playroom_notes WHERE note_id=$1`, `SELECT page_sha256 FROM playroom_notes WHERE note_id=?`), "leak-note").Scan(&pageDigest)
	flowMust(t, err)
	if pageDigest != playroomPageHash(pageMarker) {
		t.Fatalf("page digest=%q", pageDigest)
	}
	// The text is in the comment, and not in playroom_notes or playroom_cursor.
	if n := playroomCount(t, s, `SELECT count(*) FROM task_comments WHERE task_id=$1 AND body LIKE $2`, x.ID, "%"+textMarker+"%"); n != 1 {
		t.Fatalf("comment carrying text=%d, want 1", n)
	}
	for _, query := range []string{
		`SELECT count(*) FROM playroom_notes WHERE page_sha256 LIKE '%` + textMarker + `%'`,
		`SELECT count(*) FROM playroom_cursor WHERE origin LIKE '%` + textMarker + `%' OR cursor_value LIKE '%` + textMarker + `%'`,
		`SELECT count(*) FROM playroom_notes WHERE note_id LIKE '%` + textMarker + `%'`,
	} {
		var n int64
		flowMust(t, s.db().QueryRow(ctx, query).Scan(&n))
		if n != 0 {
			t.Fatalf("text leaked into a stored row: %s -> %d", query, n)
		}
	}
	// The body never starts a stranger line and never leaves its fence.
	var body string
	err = s.db().QueryRow(ctx, s.q(`SELECT body FROM task_comments WHERE task_id=$1 AND author=$2`, `SELECT body FROM task_comments WHERE task_id=? AND author=?`), x.ID, PlayroomAuthor).Scan(&body)
	flowMust(t, err)
	lines := strings.Split(body, "\n")
	if len(lines) != 5 || lines[0] != PlayroomCommentLine1 || lines[2] != "```" || !strings.HasPrefix(lines[3], "의견: ") || lines[4] != "```" {
		t.Fatalf("comment shape = %q", lines)
	}
}
