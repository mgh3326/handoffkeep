package store

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestTargetServiceCheckLabels reads the CHECKs of the latest migration that
// sets them: a migration that replaces them moves this test to its constants.
func TestTargetServiceCheckLabels(t *testing.T) {
	for name, check := range map[string]string{
		"tasks":       tasksTargetServiceAgentRequestsCheck,
		"task_orders": taskOrdersTargetServiceGeminiCheck,
	} {
		t.Run(name, func(t *testing.T) {
			_, rest, found := strings.Cut(check, "target_service IN (")
			list, _, closed := strings.Cut(rest, ")")
			if !found || !closed {
				t.Fatalf("missing service list in %q", check)
			}
			labels := strings.Split(list, ",")
			for i, label := range labels {
				labels[i] = strings.Trim(strings.TrimSpace(label), "'")
			}
			slices.Sort(labels)
			want := MCPServices()
			slices.Sort(want)
			if !slices.Equal(labels, want) {
				t.Fatalf("CHECK labels = %q, MCPServices() = %q", labels, want)
			}
		})
	}
}

func init() {
	registerTaskAreaCase("TargetService", targetServiceCase)
}

func targetServiceCase(t *testing.T, s *Store) {
	ctx := t.Context()
	parent := ordersTask(t, s, "Order target service fixture")
	request := DotsRequestInput{Title: "Research", Body: "Investigate", IdempotencyKey: "request"}
	order := ordersInput(parent, "order")

	for _, invalid := range []string{"Dots", "Gemini", "claude"} {
		request.TargetService, order.TargetService = invalid, invalid
		if _, err := s.CreateDotsRequest(ctx, "caller", request); !errors.Is(err, ErrDotsRequestInvalid) {
			t.Fatalf("request with %q: %v", invalid, err)
		}
		if _, err := s.CreateTaskOrder(ctx, order); !errors.Is(err, ErrOrderInvalid) {
			t.Fatalf("order with %q: %v", invalid, err)
		}
	}
	var tasks, orders int
	if err := s.db().QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM tasks), (SELECT COUNT(*) FROM task_orders)`).Scan(&tasks, &orders); err != nil {
		t.Fatal(err)
	}
	if tasks != 1 || orders != 0 {
		t.Fatalf("invalid writes left %d tasks and %d orders", tasks, orders)
	}

	// An order without a target stays without one; its request would be dots'.
	for _, tc := range []struct{ target, stored, otherRequest, otherOrder string }{
		{"", "dots", "muse", "dots"},
		{"dots", "dots", "muse", ""},
		{"duet", "duet", "muse", "muse"},
		{"gemini", "gemini", "duet", "duet"},
	} {
		t.Run("target "+tc.target, func(t *testing.T) {
			request.IdempotencyKey, request.TargetService = "request-"+tc.target, tc.target
			order.Key, order.TargetService = "order-"+tc.target, tc.target

			task, err := s.CreateDotsRequest(ctx, "caller", request)
			if err != nil || task.Lane != LaneAgentRequests {
				t.Fatalf("create request: lane = %q, want %q, err = %v", task.Lane, LaneAgentRequests, err)
			}
			checkTargetServiceJSON(t, task, task.TargetService, tc.stored)
			stored, found, err := s.GetTask(ctx, task.ID)
			if err != nil || !found {
				t.Fatalf("read request: found = %v, err = %v", found, err)
			}
			checkTargetServiceJSON(t, stored, stored.TargetService, tc.stored)
			replayed, err := s.CreateDotsRequest(ctx, "caller", request)
			if err != nil || replayed.ID != task.ID {
				t.Fatalf("replay request: id = %d, want %d, err = %v", replayed.ID, task.ID, err)
			}
			request.TargetService = tc.otherRequest
			if _, err := s.CreateDotsRequest(ctx, "caller", request); !errors.Is(err, ErrDotsRequestInvalid) || !strings.Contains(err.Error(), "idempotency key was already used") {
				t.Fatalf("request target conflict: %v", err)
			}

			first, err := s.CreateTaskOrder(ctx, order)
			if err != nil || first.Duplicate {
				t.Fatalf("create order: duplicate = %v, err = %v", first.Duplicate, err)
			}
			checkTargetServiceJSON(t, first.Order, first.Order.TargetService, tc.target)
			read, found, err := s.GetTaskOrder(ctx, first.Order.ID)
			if err != nil || !found {
				t.Fatalf("read order: found = %v, err = %v", found, err)
			}
			checkTargetServiceJSON(t, read, read.TargetService, tc.target)
			again, err := s.CreateTaskOrder(ctx, order)
			if err != nil || !again.Duplicate || again.Order.ID != first.Order.ID {
				t.Fatalf("replay order: duplicate = %v, id = %q, want %q, err = %v", again.Duplicate, again.Order.ID, first.Order.ID, err)
			}
			order.TargetService = tc.otherOrder
			if _, err := s.CreateTaskOrder(ctx, order); !errors.Is(err, ErrOrderKeyConflict) {
				t.Fatalf("order target conflict: %v", err)
			}
		})
	}

	issued, err := s.CreateDotsRequest(ctx, "duet", DotsRequestInput{Title: "Ask gemini", Body: "Investigate", IdempotencyKey: "duet-gemini", TargetService: "gemini"})
	if err != nil || issued.Lane != LaneAgentRequests || issued.CreatedBy != "duet" {
		t.Fatalf("duet request to gemini: task = %+v, err = %v", issued, err)
	}
	checkTargetServiceJSON(t, issued, issued.TargetService, "gemini")

	rerunTargetServiceGemini(t, s)

	insertTask := s.q(
		`INSERT INTO tasks(lane,title,kind,state,created_by,created_at,updated_at,last_activity_at,source,source_ref,target_service) VALUES($1,'Research','verify','backlog','caller',$2,$2,$2,'dots','hk-constraint',$3)`,
		`INSERT INTO tasks(lane,title,kind,state,created_by,created_at,updated_at,last_activity_at,source,source_ref,target_service) VALUES(?,'Research','verify','backlog','caller',?,?,?,'dots','hk-constraint',?)`)
	now := time.Now().UTC()
	for _, tc := range []struct{ lane, target string }{
		{"dots", "duet"}, {"dots", "Dots"}, {"service-requests", "duet "},
		{"dots", "gemini"}, {"service-requests", "Gemini"}, {"service-requests", "claude"},
		{"service-requests", "dots"}, {"other", "duet"}, {LaneAgentRequests, "claude"},
	} {
		args := []any{tc.lane, now, tc.target}
		if s.dialect == mysqlDialect {
			args = []any{tc.lane, now, now, now, tc.target}
		}
		_, err := s.db().Exec(ctx, insertTask, args...)
		if !errors.Is(err, errCheckViolation) || !strings.Contains(err.Error(), "tasks_target_service_check") {
			t.Errorf("insert task with lane %q and target %q: %v", tc.lane, tc.target, err)
		}
	}

	for _, target := range []string{"Dots", "Gemini", "claude"} {
		_, err := s.db().Exec(ctx, s.orderSQL(`INSERT INTO task_orders(id,task_id,words,channel,actor,verified,idempotency_key,created_at,target_lane,target_service)
			VALUES('ord-abcdefghij',$1,'Investigate','cli','operator',true,'constraint',$2,'test','`+target+`')`), parent.task.ID, now)
		if !errors.Is(err, errCheckViolation) || !strings.Contains(err.Error(), "task_orders_target_service_check") {
			t.Errorf("insert order with target %q: %v", target, err)
		}
	}
}

// rerunTargetServiceGemini runs the latest target_service migration again:
// PostgreSQL skips it by its recorded ID. MySQL can lose that record to an
// interrupted run, so there each step's guard must skip its ALTER by itself.
func rerunTargetServiceGemini(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	if s.dialect != mysqlDialect {
		if err := s.migrate(ctx); err != nil {
			t.Fatalf("re-run: %v", err)
		}
		return
	}
	conn, err := s.mysqlPool.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	guarded := 0
	for _, m := range mysqlMigrations {
		if m.id != targetServiceGeminiMigrationID {
			continue
		}
		for _, step := range m.steps {
			_, name, value, _, _ := parseMySQLGuard(step)
			// The statement is invalid, so it fails if the guard lets it run.
			if err := execMySQLStep(ctx, conn, mysqlUnlessCheckLists(name, value, "INVALID SQL")); err != nil {
				t.Fatalf("re-run of %s is not skipped: %v", name, err)
			}
			if err := execMySQLStep(ctx, conn, mysqlUnlessCheckLists(name, "unlisted", "INVALID SQL")); err == nil {
				t.Fatalf("guard of %s skips a value its CHECK does not list", name)
			}
			guarded++
		}
	}
	if guarded != 2 {
		t.Fatalf("guarded steps = %d, want 2", guarded)
	}
}

func checkTargetServiceJSON(t *testing.T, value any, field *string, want string) {
	t.Helper()
	if want == "" && field != nil || want != "" && (field == nil || *field != want) {
		t.Fatalf("TargetService = %v, want %q (empty means nil)", field, want)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &object); err != nil {
		t.Fatal(err)
	}
	got, exists := object["target_service"]
	if want == "" && exists || want != "" && string(got) != `"`+want+`"` {
		t.Fatalf("target_service JSON = %s, want %q (empty means omitted)", got, want)
	}
}
