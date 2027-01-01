package store

import (
	"strings"
	"testing"
	"time"
)

// TestDeployReadsBatchedAnswers pins what the batched deploy reads answer for
// several prefixes and services at once: one with no record, one with only
// failures, one whose newest success is past the first page of the scan, and
// one with changes merged behind its boundary and one merged before it. The
// expected values are written out here.
func TestDeployReadsBatchedAnswers(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	day := func(d, h int) time.Time { return time.Date(2026, 10, d, h, 0, 0, 0, time.UTC) }
	services := []DeployService{
		{Name: "alpha", Repo: "org/alpha", RecordPrefixes: []string{"deploy/alpha/"}, Active: true},
		{Name: "beta", Repo: "org/beta", RecordPrefixes: []string{"deploy/beta/"}, Active: true},
		{Name: "gamma", Repo: "org/gamma", RecordPrefixes: []string{"deploy/gamma/"}, Active: true},
		{Name: "delta", Repo: "org/delta", RecordPrefixes: []string{"deploy/delta/"}, Active: true},
	}
	for _, svc := range services {
		if _, err := s.PutDeployService(ctx, svc); err != nil {
			t.Fatal(err)
		}
	}

	// alpha: success, failure, success. Its newest success is Oct 3.
	seedDeployRecord(t, s, "alpha", "success", day(1, 0))
	seedDeployRecord(t, s, "alpha", "failed", day(2, 0))
	seedDeployRecord(t, s, "alpha", "success", day(3, 0))
	// beta: no record at all.
	// gamma: failures only, so it has no boundary.
	seedDeployRecord(t, s, "gamma", "failed", day(1, 0))
	seedDeployRecord(t, s, "gamma", "failed", day(2, 0))
	// delta: one success on Oct 1, then more failures than one scan page newer
	// than it, so the boundary is found on the second page.
	seedDeployRecord(t, s, "delta", "success", day(1, 0))
	for i := range lastSuccessPageSize + 3 {
		seedDeployRecord(t, s, "delta", "failed", day(2, 0).Add(time.Duration(i)*time.Second))
	}

	// Merged changes: alpha has one merge before its boundary (not counted),
	// four after it; delta has two after its boundary; gamma and beta none.
	merges := []struct {
		repo string
		pr   int
		at   time.Time
	}{
		{"org/alpha", 100, day(2, 12)},
		{"org/alpha", 101, day(4, 0)},
		{"org/alpha", 102, day(5, 0)},
		{"org/alpha", 103, day(6, 0)},
		{"org/alpha", 104, day(7, 0)},
		{"org/delta", 201, day(5, 0)},
		{"org/delta", 202, day(6, 0)},
	}
	for _, m := range merges {
		mysqlSetupExec(t, s, `INSERT INTO changes(repo, pr_number, state, merged_at, opened_at, created_at, updated_at) VALUES(?, ?, 'merged', ?, ?, ?, ?)`, m.repo, m.pr, m.at, m.at, m.at, m.at)
	}

	pages, err := s.ListDeployRecordsByPrefix(ctx, []string{"deploy/alpha/", "deploy/beta/", "deploy/gamma/", "deploy/delta/"}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 4 {
		t.Fatalf("ListDeployRecordsByPrefix answered %d prefixes, want 4", len(pages))
	}
	wantPages := []struct {
		prefix string
		keys   []string
		more   bool
	}{
		{"deploy/alpha/", []string{"deploy/alpha/20261003T000000Z", "deploy/alpha/20261002T000000Z"}, true},
		{"deploy/beta/", nil, false},
		{"deploy/gamma/", []string{"deploy/gamma/20261002T000000Z", "deploy/gamma/20261001T000000Z"}, false},
		{"deploy/delta/", []string{"deploy/delta/20261002T000202Z", "deploy/delta/20261002T000201Z"}, true},
	}
	for _, w := range wantPages {
		page := pages[w.prefix]
		var keys []string
		for _, rec := range page.Records {
			keys = append(keys, rec.Key)
		}
		if strings.Join(keys, ",") != strings.Join(w.keys, ",") || page.More != w.more {
			t.Errorf("%s page keys=%q more=%v, want keys=%q more=%v", w.prefix, keys, page.More, w.keys, w.more)
		}
	}

	statuses, err := s.DeployLagStatuses(ctx, services)
	if err != nil {
		t.Fatal(err)
	}
	wantStatuses := []struct {
		service     string
		hasDeployed bool
		deployedAt  time.Time
		lagCount    int
		lagging     bool
	}{
		{"alpha", true, day(3, 0), 4, true},
		{"beta", false, time.Time{}, 0, false},
		{"gamma", false, time.Time{}, 0, false},
		{"delta", true, day(1, 0), 2, false},
	}
	for _, w := range wantStatuses {
		st, ok := statuses[w.service]
		if !ok {
			t.Errorf("%s: no status answered", w.service)
			continue
		}
		if st.HasDeployed != w.hasDeployed || st.LagCount != w.lagCount || st.Lagging != w.lagging {
			t.Errorf("%s: has_deployed=%v lag=%d lagging=%v, want %v %d %v", w.service, st.HasDeployed, st.LagCount, st.Lagging, w.hasDeployed, w.lagCount, w.lagging)
		}
		if w.hasDeployed && (st.DeployedAt == nil || !st.DeployedAt.Equal(w.deployedAt)) {
			t.Errorf("%s: deployed_at=%v, want %s", w.service, st.DeployedAt, w.deployedAt)
		}
		if !w.hasDeployed && st.DeployedAt != nil {
			t.Errorf("%s: deployed_at=%v, want none", w.service, st.DeployedAt)
		}
	}
}
