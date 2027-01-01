package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSearchTimeoutEnv(t *testing.T) {
	cases := []struct {
		name string
		env  string
		want time.Duration
	}{
		{"unset", "", defaultSearchTimeout},
		{"duration", "3s", 3 * time.Second},
		{"spaces", " 250ms ", 250 * time.Millisecond},
		{"not a duration", "soon", defaultSearchTimeout},
		{"zero", "0s", defaultSearchTimeout},
		{"negative", "-1s", defaultSearchTimeout},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("HANDOFFKEEP_SEARCH_TIMEOUT", c.env)
			if got := searchTimeout(); got != c.want {
				t.Fatalf("searchTimeout() = %s, want %s", got, c.want)
			}
		})
	}
}

// A search blocked on a lock must give up at its deadline with
// ErrSearchTimeout, and the cancel must reach the server: the blocked session
// has to leave the lock queue while the lock is still held. A client that
// merely stopped waiting would leave the statement queued until the lock is
// released.
func TestSearchTimeoutCancelsServerQuery(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()

	holder, err := s.mysqlPool.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err = holder.ExecContext(ctx, `LOCK TABLES documents WRITE`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := holder.ExecContext(context.Background(), `UNLOCK TABLES`); err != nil {
			t.Error(err)
		}
	}()

	t.Setenv("HANDOFFKEEP_SEARCH_TIMEOUT", "200ms")
	start := time.Now()
	_, err = s.Search(ctx, "배포", "docs", "", 10)
	elapsed := time.Since(start)
	if !errors.Is(err, ErrSearchTimeout) {
		t.Fatalf("Search under a held lock: err = %v, want ErrSearchTimeout", err)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("Search returned after %s, want about its 200ms deadline", elapsed)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting int
		if err := holder.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.processlist WHERE db = DATABASE() AND state = 'Waiting for table metadata lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d search session(s) still queued on documents 5s after the deadline: the cancel did not reach the server", waiting)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
