package remote

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/store"
)

func TestCheckRunsUnsupported(t *testing.T) {
	h := httptest.NewServer(http.NotFoundHandler())
	defer h.Close()
	c := Client{URL: h.URL, Token: "test"}
	ctx := t.Context()
	_, a := c.AddCheckRun(ctx, "game", nil, store.CheckRunInput{})
	_, b := c.ReplaceCheckRun(ctx, "game", 4, store.CheckRunInput{})
	_, d := c.GetCheckRun(ctx, "game", 4)
	_, e := c.ListCheckRuns(ctx, "game", 20)
	_, f := c.CheckRunDue(ctx, "game", nil)
	_, g := c.CheckRunDue(ctx, "game", &store.CheckRunRule{Off: true})
	for i, err := range []error{a, b, d, e, f, g} {
		if err == nil || !strings.Contains(err.Error(), "check_runs_unsupported") {
			t.Errorf("call %d: %v", i, err)
		}
	}
}
