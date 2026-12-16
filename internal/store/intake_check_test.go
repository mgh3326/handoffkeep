package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// CheckIntake and Search refuse text PostgreSQL cannot hold before they touch
// the database. These run without a pool: a refusal returns before any query,
// so a nil pool would panic if a refused input got through.
func TestCheckIntakeRefusesNULBeforeTheDatabase(t *testing.T) {
	project := "mcp-project"
	base := IntakeInput{Source: "chatgpt", SourceRef: "chatgpt-test", Title: "intake", Body: "body", Project: &project, CreatedBy: "tester"}
	cases := map[string]func(*IntakeInput){
		"title": func(in *IntakeInput) { in.Title = "nul\x00title" },
		"body":  func(in *IntakeInput) { in.Body = "nul\x00body" },
		"project": func(in *IntakeInput) {
			bad := "nul\x00project"
			in.Project = &bad
		},
	}
	for field, mutate := range cases {
		in := base
		mutate(&in)
		if err := CheckIntake(in); err == nil {
			t.Errorf("%s with a NUL byte: CheckIntake accepted it", field)
		}
	}
	if err := CheckIntake(base); err != nil {
		t.Fatalf("valid intake refused: %v", err)
	}
}

func TestSearchRefusesNULBeforeTheDatabase(t *testing.T) {
	var s Store // no pool: a refused query must return before any database call
	if _, err := s.Search(context.Background(), "nul\x00query", "tasks", "", 5); err == nil {
		t.Fatal("Search accepted a query with a NUL byte")
	}
	long := strings.Repeat("a", 513)
	if _, err := s.Search(context.Background(), long, "tasks", "", 5); err == nil {
		t.Fatal("Search accepted a query over 512 bytes")
	}
}

func TestIntakeTaskRefusesReservedDotsSourceRef(t *testing.T) {
	in := IntakeInput{Source: "dots", SourceRef: "hk-reserved", Title: "Reserved reference", CreatedBy: "tester"}
	const want = "invalid_context: source ref reserved for dots requests"
	if err := CheckIntake(in); !errors.Is(err, ErrDotsRequestInvalid) || err.Error() != want {
		t.Fatalf("CheckIntake error = %v, want %q", err, want)
	}
	var s Store
	if _, _, err := s.IntakeTask(t.Context(), in); !errors.Is(err, ErrDotsRequestInvalid) || err.Error() != want {
		t.Fatalf("IntakeTask error = %v, want %q", err, want)
	}
	in.SourceRef = "external-ref"
	if err := CheckIntake(in); err != nil {
		t.Fatalf("external dots reference refused: %v", err)
	}
}

func TestEmitTicketSetRefusesReservedDotsSourceRef(t *testing.T) {
	in := ticketSetFixture("hk-reserved")
	const want = "invalid_context: source ref reserved for dots requests"
	if err := checkTicketSet(in); err != nil {
		t.Fatalf("non-dots set refused: %v", err)
	}
	in.Source = "dots"
	if err := checkTicketSet(in); !errors.Is(err, ErrDotsRequestInvalid) || err.Error() != want {
		t.Fatalf("checkTicketSet error = %v, want %q", err, want)
	}
	var s Store
	if _, _, err := s.EmitTicketSet(t.Context(), in); !errors.Is(err, ErrDotsRequestInvalid) || err.Error() != want {
		t.Fatalf("EmitTicketSet error = %v, want %q", err, want)
	}
	in.SourceRef = "external-ref"
	if err := checkTicketSet(in); err != nil {
		t.Fatalf("external dots set refused: %v", err)
	}
}

func TestIntakeTaskRefusesExistingReservedDotsSourceRef(t *testing.T) {
	forEachDotsNoteDialect(t, func(t *testing.T, s *Store) {
		request := reservedDotsRequest(t, s)
		in := IntakeInput{Source: request.Source, SourceRef: request.SourceRef, Title: "Reserved reference", CreatedBy: "tester"}
		const want = "invalid_context: source ref reserved for dots requests"
		if _, _, err := s.IntakeTask(t.Context(), in); !errors.Is(err, ErrDotsRequestInvalid) || err.Error() != want {
			t.Fatalf("IntakeTask error = %v, want %q", err, want)
		}
	})
}

func TestIntakeTicketSetRefusesExistingReservedDotsSourceRef(t *testing.T) {
	forEachDotsNoteDialect(t, func(t *testing.T, s *Store) {
		request := reservedDotsRequest(t, s)
		in := ticketSetFixture(request.SourceRef)
		in.Source = request.Source
		const want = "invalid_context: source ref reserved for dots requests"
		if _, _, err := s.EmitTicketSet(t.Context(), in); !errors.Is(err, ErrDotsRequestInvalid) || err.Error() != want {
			t.Fatalf("EmitTicketSet error = %v, want %q", err, want)
		}
	})
}

func reservedDotsRequest(t *testing.T, s *Store) Task {
	t.Helper()
	request, err := s.CreateDotsRequest(t.Context(), "tester", DotsRequestInput{
		Title: "Review", Body: "Review the plan", IdempotencyKey: "reserved-reference",
	})
	if err != nil {
		t.Fatal(err)
	}
	if request.Source != "dots" || !strings.HasPrefix(request.SourceRef, "hk-") {
		t.Fatalf("request source = %q/%q, want dots/hk- prefix", request.Source, request.SourceRef)
	}
	return request
}
