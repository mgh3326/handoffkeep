package api

import (
	"bytes"
	"context"
	"crypto/x509"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
)

// TestStoreFailureDecisionTable answers each row of the hk 8190 decision table
// for a read (GET) and a write (POST). Each row lists a typed error per kind of
// failure; every error is wrapped as the store wraps it, so the match has to
// find it through the chain.
func TestStoreFailureDecisionTable(t *testing.T) {
	refused := refusedPGConnectError(t)
	rows := []struct {
		name   string
		errs   []error
		read   string
		write  string
		status int
	}{
		{
			name: "before any statement reaches the server",
			errs: []error{
				driver.ErrBadConn,
				refused,
				&pgconn.PgError{Code: "08001"},
				&pgconn.PgError{Code: "08004"},
				&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED},
				x509.UnknownAuthorityError{},
				&mysql.MySQLError{Number: 1045},
				&mysql.MySQLError{Number: 1040},
				&mysql.MySQLError{Number: 2003},
				&mysql.MySQLError{Number: 3159},
			},
			read:   "store_unavailable",
			write:  "store_unavailable",
			status: http.StatusServiceUnavailable,
		},
		{
			name: "connection lost after the statement may have been sent",
			errs: []error{
				mysql.ErrInvalidConn,
				sql.ErrConnDone,
				&pgconn.PgError{Code: "08006"},
				&pgconn.PgError{Code: "57P01"},
				&pgconn.PgError{Code: "57P02"},
				&pgconn.PgError{Code: "57P03"},
				&mysql.MySQLError{Number: 2013},
				&mysql.MySQLError{Number: 2006},
				&mysql.MySQLError{Number: 1927},
				&mysql.MySQLError{Number: 4031},
				&net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")},
			},
			read:   "store_unavailable",
			write:  "store_outcome_unknown",
			status: http.StatusServiceUnavailable,
		},
		{
			name: "rolled back and safe to retry",
			errs: []error{
				&pgconn.PgError{Code: "40001"},
				&pgconn.PgError{Code: "40P01"},
				&mysql.MySQLError{Number: 1205},
				&mysql.MySQLError{Number: 1213},
			},
			read:   "store_retryable",
			write:  "store_retryable",
			status: http.StatusServiceUnavailable,
		},
		{
			name: "data or constraint fault in the request's values",
			errs: []error{
				&mysql.MySQLError{Number: 1022},
				&mysql.MySQLError{Number: 1048},
				&mysql.MySQLError{Number: 1062},
				&mysql.MySQLError{Number: 1169},
				&mysql.MySQLError{Number: 1216},
				&mysql.MySQLError{Number: 1217},
				&mysql.MySQLError{Number: 1367},
				&mysql.MySQLError{Number: 1406},
				&mysql.MySQLError{Number: 1451},
				&mysql.MySQLError{Number: 1452},
				&mysql.MySQLError{Number: 1586},
				&mysql.MySQLError{Number: 3819},
				&mysql.MySQLError{Number: 4025},
			},
			read:   "invalid_context",
			write:  "invalid_context",
			status: http.StatusBadRequest,
		},
	}
	for _, row := range rows {
		for _, cause := range row.errs {
			err := fmt.Errorf("store: write task: %w", cause)
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				want := row.read
				if method == http.MethodPost {
					want = row.write
				}
				t.Run(fmt.Sprintf("%s/%s/%s", row.name, method, cause), func(t *testing.T) {
					w, logs := answerProbe(t, method, err)
					checkStoreAnswer(t, w, logs, want, row.status)
				})
			}
		}
	}
}

// TestRetryAfterOnlyForRetryable checks that Retry-After: 1 is set on the
// store_retryable answer and on no other 503. checkStoreAnswer reads the header.
func TestRetryAfterOnlyForRetryable(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"retryable", &mysql.MySQLError{Number: 1213}, "1"},
		{"outcome unknown on a write", &mysql.MySQLError{Number: 2013}, ""},
		{"unreachable", &mysql.MySQLError{Number: 1045}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, _ := answerProbe(t, http.MethodPost, tc.err)
			if got := w.Header().Get("Retry-After"); got != tc.want {
				t.Fatalf("Retry-After=%q want %q", got, tc.want)
			}
		})
	}
}

// TestStoreFailureClassifiesByType checks that a plain error whose text reads
// like a driver failure is not a store failure: it stays a 400, because the
// classification matches types and numbers only.
func TestStoreFailureClassifiesByType(t *testing.T) {
	text := errors.New("pq: connection refused; deadlock detected; sql: connection is already closed; dial tcp: unexpected EOF")
	w, logs := answerProbe(t, http.MethodPost, fmt.Errorf("store: write task: %w", text))
	checkStoreAnswer(t, w, logs, "invalid_context", http.StatusBadRequest)
}

// A context deadline is a net.Error, but it is not a lost connection. It is
// not one of the store failures of the decision table, so it stays a 500 for
// reads and writes alike.
func TestContextDeadlineIsNotAStoreFailure(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		w, logs := answerProbe(t, method, fmt.Errorf("store: write task: %w", context.DeadlineExceeded))
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), `"error":"internal_error"`) {
			t.Fatalf("%s: status=%d body=%s, want 500 internal_error", method, w.Code, w.Body.String())
		}
		if !strings.Contains(logs, "code=internal_error ") {
			t.Fatalf("%s: log line %q lacks code=internal_error", method, logs)
		}
	}
}

// answerProbe runs appErr for err on one route and returns the recorder and the
// log output. The route is registered for every method, so a read and a write
// reach the same handler.
func answerProbe(t *testing.T, method string, err error) (*httptest.ResponseRecorder, string) {
	t.Helper()
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/probe", func(w http.ResponseWriter, r *http.Request) {
		appErr(w, r, err)
	})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(method, "/v1/probe", nil))
	return w, logs.String()
}

// checkStoreAnswer asserts one answer: its status, its error code, Retry-After
// only for store_retryable, and one api.internal_error line per 503 that names
// the code and the route. A 400 is not logged as an internal error.
func checkStoreAnswer(t *testing.T, w *httptest.ResponseRecorder, logs, want string, status int) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status=%d want %d body=%s", w.Code, status, w.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["error"] != want {
		t.Fatalf("error=%q want %q", body["error"], want)
	}
	retry := w.Header().Get("Retry-After")
	if want == "store_retryable" && retry != "1" {
		t.Fatalf("Retry-After=%q want \"1\" on store_retryable", retry)
	}
	if want != "store_retryable" && retry != "" {
		t.Fatalf("Retry-After=%q on %s; only store_retryable carries it", retry, want)
	}
	if status == http.StatusBadRequest {
		if strings.Contains(logs, "api.internal_error") {
			t.Fatalf("a client error was logged as internal: %q", logs)
		}
		return
	}
	if n := strings.Count(logs, "api.internal_error "); n != 1 {
		t.Fatalf("want one api.internal_error line, got %d: %q", n, logs)
	}
	for _, part := range []string{"code=" + want + " ", `route="/v1/probe"`} {
		if !strings.Contains(logs, part) {
			t.Fatalf("log line %q lacks %q", logs, part)
		}
	}
}

// TestNoDefaultForFieldIsAServerFault guards hk 8190's review finding: MySQL 1364
// (a NOT NULL column with no default that the statement left out) is a code or
// schema mismatch on the server, not a fault in the request's values. It answers
// 500 internal_error for reads and writes alike, and the 500 is logged, so an
// operator sees a broken deploy instead of a caller's 400.
func TestNoDefaultForFieldIsAServerFault(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		w, logs := answerProbe(t, method, fmt.Errorf("store: write task: %w", &mysql.MySQLError{Number: 1364}))
		checkStoreAnswer(t, w, logs, "internal_error", http.StatusInternalServerError)
	}
}
