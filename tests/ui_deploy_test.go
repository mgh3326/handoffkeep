package tests

// #529 — /ui/api/deploy-pending: per-service last deploy record + tasks merged
// after it. Fixture bodies are byte-for-byte the deploy-record/v0 shape of the
// real backfill records in production hk (deploy/handoffkeep/20260923T033049Z
// id 2646 · deploy/panewire-hub/20260923T033051Z id 2647 ·
// deploy/auto_trader/20260923T033052Z id 2648) — only the service/key/ref
// values needed by each case are changed.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

type deployRecordFixture struct {
	Schema         string  `json:"schema"`
	Target         string  `json:"target"`
	HeadSHA        *string `json:"head_sha"`
	PreviousRef    *string `json:"previous_ref"`
	Result         string  `json:"result"`
	FailedStep     *int    `json:"failed_step"`
	FailedStepName *string `json:"failed_step_name"`
	JobID          *string `json:"job_id"`
	ApprovalRef    *string `json:"approval_ref"`
	IncludedPRs    any     `json:"included_prs"`
	Source         string  `json:"source"`
	Service        string  `json:"service"`
	DeployedRef    *string `json:"deployed_ref"`
	DeployedAt     *string `json:"deployed_at"`
	Evidence       any     `json:"evidence"`
}

func deployFixtureBody(t *testing.T, service, result, deployedRef, deployedAt string, failedStep *int) string {
	t.Helper()
	rec := deployRecordFixture{
		Schema:     "deploy-record/v0",
		Target:     "ncp",
		Result:     result,
		FailedStep: failedStep,
		Source:     "backfill",
		Service:    service,
		Evidence:   map[string]string{"deployed_ref": "test fixture — real shape, synthetic values"},
	}
	if deployedRef != "" {
		rec.DeployedRef = &deployedRef
	}
	if deployedAt != "" {
		rec.DeployedAt = &deployedAt
	}
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// deployChainBody writes a record with the fields the chain view reads:
// head_sha (the running commit), target (the environment), included_prs (the
// PR→sha link) and failed_step_name (the failure reason). It is the
// hk-follow writer's shape; only the values are synthetic.
func deployChainBody(t *testing.T, service, result, headSHA, deployedRef, deployedAt string, failedStep *int, failedStepName string, prs []string) string {
	t.Helper()
	rec := deployRecordFixture{
		Schema:     "deploy-record/v0",
		Target:     "ncp",
		Result:     result,
		FailedStep: failedStep,
		Source:     "hk-follow",
		Service:    service,
		Evidence:   map[string]string{"deployed_ref": "test fixture — real shape, synthetic values"},
	}
	if headSHA != "" {
		rec.HeadSHA = &headSHA
	}
	if deployedRef != "" {
		rec.DeployedRef = &deployedRef
	}
	if deployedAt != "" {
		rec.DeployedAt = &deployedAt
	}
	if failedStepName != "" {
		rec.FailedStepName = &failedStepName
	}
	if prs != nil {
		rec.IncludedPRs = prs
	}
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func seedDeployDoc(t *testing.T, s *store.Store, key, body string) {
	t.Helper()
	if _, _, err := s.PutDocument(t.Context(), store.Document{Key: key, Kind: "report", Session: "deploy-test", Body: body, CreatedBy: "deploy-test"}); err != nil {
		t.Fatal(err)
	}
}

// deployDB opens a direct connection for the two things the store API does
// not expose on purpose: wiping deploy/ fixtures and inserting a merged
// task_event at a controlled timestamp with a controlled refs snapshot.
func deployDB(t *testing.T) *pgx.Conn { return deployDBAt(t, testdb.URL(t)) }

func deployDBAt(t *testing.T, dbURL string) *pgx.Conn {
	t.Helper()
	db, err := pgx.Connect(t.Context(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close(context.Background()) })
	return db
}

func wipeDeployDocs(t *testing.T, db *pgx.Conn) {
	t.Helper()
	if _, err := db.Exec(t.Context(), `DELETE FROM documents WHERE key LIKE 'deploy/%'`); err != nil {
		t.Fatal(err)
	}
}

func seedMergedEvent(t *testing.T, db *pgx.Conn, s *store.Store, title, pr string, at time.Time) int64 {
	t.Helper()
	task := createUITask(t, s, uiLane(t, "deploy"), title)
	refs, err := json.Marshal(map[string]string{"pr": pr})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(t.Context(), `UPDATE tasks SET state='merged', refs=$2::jsonb, updated_at=$3 WHERE id=$1`, task.ID, string(refs), at); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(t.Context(), `INSERT INTO task_events(task_id,"from","to","by",note,refs,at) VALUES($1,'join','merged','deploy-test','',$2::jsonb,$3)`, task.ID, string(refs), at); err != nil {
		t.Fatal(err)
	}
	return task.ID
}

// Each task contributes only its latest merge. Fill the bounded scan with
// distinct merged tasks rather than repeated historical merges of one task.
func seedMergedEventsBulk(t *testing.T, db *pgx.Conn, s *store.Store, n int, at time.Time) {
	t.Helper()
	lane := uiLane(t, "deploy-bulk")
	_, err := db.Exec(t.Context(), `WITH inserted AS (
 INSERT INTO tasks(lane,title,kind,state,created_by,created_at,updated_at,last_activity_at)
 SELECT $1,'bulk merged','implement','merged','deploy-test',$2,$2,$2 FROM generate_series(1,$3)
 RETURNING id)
 INSERT INTO task_events(task_id,"from","to","by",note,refs,at)
 SELECT id,'join','merged','deploy-test','','{}'::jsonb,$2 FROM inserted`, lane, at, n)
	if err != nil {
		t.Fatal(err)
	}
}

func getDeployPending(t *testing.T, h *httptest.Server, assertion string) map[string]any {
	t.Helper()
	response := uiRequest(t, h.Client(), http.MethodGet, h.URL+"/ui/api/deploy-pending", assertion, "")
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("deploy-pending status=%d body=%s", response.StatusCode, responseText(t, response))
	}
	var out map[string]any
	if err := json.NewDecoder(response.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func serviceView(t *testing.T, response map[string]any, service string) map[string]any {
	t.Helper()
	services, ok := response["services"].([]any)
	if !ok {
		t.Fatalf("services missing: %v", response)
	}
	for _, raw := range services {
		svc := raw.(map[string]any)
		if svc["service"] == service {
			return svc
		}
	}
	t.Fatalf("service %s not in response", service)
	return nil
}

func mergedIDs(svc map[string]any) []float64 {
	out := []float64{}
	for _, raw := range svc["merged_since"].([]any) {
		out = append(out, raw.(map[string]any)["task_id"].(float64))
	}
	return out
}

func TestUIDeployPendingServiceLines(t *testing.T) {
	s := uiStore(t)
	db := deployDB(t)
	wipeDeployDocs(t, db)
	fixture := newUIJWTFixture(t)
	h := newUITestServer(t, s, fixture, "", "", 0)
	defer h.Close()
	assertion := fixture.token(t, "admin@example.com", "ui-audience", time.Now().Add(time.Hour), nil)

	// The boundary is derived from now() so each run's events rank newest in
	// the DESC scan window — a fixed date decays once the shared test DB
	// accumulates more merged events than the handler's scan limit.
	deployedAt := time.Now().UTC().Add(-time.Hour).Truncate(time.Second).Format(time.RFC3339)
	seedDeployDoc(t, s, "deploy/handoffkeep/20260923T033049Z", deployFixtureBody(t, "handoffkeep", "success", "92ee9e2d0ddc47593677adcc9e83040dd9873463", deployedAt, nil))
	// auto_trader: the production backfill has deployed_at=null — the merged
	// boundary falls back to the record key's timestamp (never the document's
	// recorded_at), the same instant the lag count and the operator-desk
	// notice measure from.
	seedDeployDoc(t, s, "deploy/auto_trader/20260923T033052Z", deployFixtureBody(t, "auto_trader", "success", "sha256:e0580273a4c31cd56a1028389212a1e101c40f130231f6dd2c49b3b5bc0214f6", "", nil))

	base, err := time.Parse(time.RFC3339, deployedAt)
	if err != nil {
		t.Fatal(err)
	}
	// Boundary: strictly after deployed_at. Same-second and earlier merges
	// belong to the deployed build and must not appear. task_events is
	// append-only, so earlier runs' merges legitimately coexist — assert the
	// boundary ids by membership, not set equality.
	included := seedMergedEvent(t, db, s, "post-deploy merge", "https://github.com/mgh3326/handoffkeep/pull/38", base.Add(time.Hour))
	excluded := []int64{
		seedMergedEvent(t, db, s, "same-second merge", "https://github.com/mgh3326/handoffkeep/pull/39", base),
		seedMergedEvent(t, db, s, "pre-deploy merge", "https://github.com/mgh3326/handoffkeep/pull/40", base.Add(-time.Hour)),
		// Repo attribution is exact: a repo whose name only contains the
		// service repo, a different owner, and a non-URL pr all stay
		// unattributed.
		seedMergedEvent(t, db, s, "repo prefix", "https://github.com/mgh3326/handoffkeep2/pull/1", base.Add(2*time.Hour)),
		seedMergedEvent(t, db, s, "other owner", "https://github.com/other/handoffkeep/pull/9", base.Add(2*time.Hour)),
		seedMergedEvent(t, db, s, "non-url pr", "handoffkeep#41", base.Add(2*time.Hour)),
		seedMergedEvent(t, db, s, "no pr", "", base.Add(2*time.Hour)),
	}
	otherRepo := seedMergedEvent(t, db, s, "auto_trader merge", "https://github.com/mgh3326/auto_trader/pull/7", base.Add(2*time.Hour))
	// The key instant itself and anything before it belong to the recorded
	// build: the boundary is strict, as it is for deployed_at.
	atKey := time.Date(2026, 9, 23, 3, 30, 52, 0, time.UTC)
	atExcluded := []int64{
		seedMergedEvent(t, db, s, "auto_trader at the record key", "https://github.com/mgh3326/auto_trader/pull/5", atKey),
		seedMergedEvent(t, db, s, "auto_trader before the record key", "https://github.com/mgh3326/auto_trader/pull/6", atKey.Add(-time.Hour)),
	}

	response := getDeployPending(t, h, assertion)

	hk := serviceView(t, response, "handoffkeep")
	current := hk["current"].(map[string]any)
	if current["deployed_ref"] != "92ee9e2d0ddc47593677adcc9e83040dd9873463" || current["deployed_at"] != deployedAt || current["result"] != "success" {
		t.Fatalf("handoffkeep current=%v", current)
	}
	if hk["latest"] != nil {
		t.Fatalf("handoffkeep latest should be absent when it equals current: %v", hk["latest"])
	}
	if hk["merged_boundary"] != "deployed_at" {
		t.Fatalf("handoffkeep merged_boundary=%v", hk["merged_boundary"])
	}
	ids := mergedIDs(hk)
	found := false
	for _, id := range ids {
		if id == float64(included) {
			found = true
		}
	}
	if !found {
		t.Fatalf("handoffkeep merged_since ids=%v missing %d", ids, included)
	}
	for _, id := range excluded {
		for _, got := range ids {
			if got == float64(id) {
				t.Fatalf("handoffkeep merged_since contains excluded task %d: %v", id, ids)
			}
		}
	}

	at := serviceView(t, response, "auto_trader")
	if at["merged_boundary"] != "deploy_record_key" {
		t.Fatalf("auto_trader merged_boundary=%v, want deploy_record_key", at["merged_boundary"])
	}
	atIDs := mergedIDs(at)
	atFound := false
	for _, id := range atIDs {
		if id == float64(otherRepo) {
			atFound = true
		}
		for _, excluded := range atExcluded {
			if id == float64(excluded) {
				t.Fatalf("auto_trader merged_since contains task %d at or before its record key: %v", excluded, atIDs)
			}
		}
	}
	if !atFound {
		t.Fatalf("auto_trader merged_since ids=%v missing %d: the list must be measured from the record key like the lag count", atIDs, otherRepo)
	}
	if at["state"] != "pending" {
		t.Fatalf("auto_trader state=%v, want pending: a success with merges since its boundary", at["state"])
	}

	pw := serviceView(t, response, "panewire-hub")
	if pw["record_count"] != float64(0) || pw["current"] != nil || pw["merged_boundary"] != "no_current" {
		t.Fatalf("panewire-hub should be record-less: %v", pw)
	}
	if response["pr_source"] != "refs.pr" {
		t.Fatalf("pr_source=%v", response["pr_source"])
	}
}

func TestUIDeployPendingFailedAndRolledBack(t *testing.T) {
	s := uiStore(t)
	db := deployDB(t)
	wipeDeployDocs(t, db)
	fixture := newUIJWTFixture(t)
	h := newUITestServer(t, s, fixture, "", "", 0)
	defer h.Close()
	assertion := fixture.token(t, "admin@example.com", "ui-audience", time.Now().Add(time.Hour), nil)

	// handoffkeep: an older success plus a newer failed attempt that stopped
	// after the deploy step — current stays the success, latest carries the
	// failed record and the serving-maybe-changed caveat.
	seedDeployDoc(t, s, "deploy/handoffkeep/20260920T010000Z", deployFixtureBody(t, "handoffkeep", "success", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "2026-09-20T01:00:00Z", nil))
	step := 7
	seedDeployDoc(t, s, "deploy/handoffkeep/20260923T020000Z", deployFixtureBody(t, "handoffkeep", "failed", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "2026-09-23T02:00:00Z", &step))
	// auto_trader: rolled_back latest — current stays the prior success.
	seedDeployDoc(t, s, "deploy/auto_trader/20260920T010000Z", deployFixtureBody(t, "auto_trader", "success", "sha256:0000000000000000000000000000000000000000000000000000000000000000", "2026-09-20T01:00:00Z", nil))
	seedDeployDoc(t, s, "deploy/auto_trader/20260923T030000Z", deployFixtureBody(t, "auto_trader", "rolled_back", "", "2026-09-23T03:00:00Z", &step))
	// panewire-hub: only a failed record — no success means no current and no
	// merged list, but the failure itself is still visible.
	seedDeployDoc(t, s, "deploy/panewire-hub/20260923T040000Z", deployFixtureBody(t, "panewire-hub", "failed", "", "2026-09-23T04:00:00Z", nil))

	response := getDeployPending(t, h, assertion)

	hk := serviceView(t, response, "handoffkeep")
	if hk["current"].(map[string]any)["deployed_ref"] != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("current must stay the last success: %v", hk["current"])
	}
	latest := hk["latest"].(map[string]any)
	if latest["result"] != "failed" || latest["serving_maybe_changed"] != true {
		t.Fatalf("handoffkeep latest=%v", latest)
	}

	at := serviceView(t, response, "auto_trader")
	if at["latest"].(map[string]any)["result"] != "rolled_back" {
		t.Fatalf("auto_trader latest=%v", at["latest"])
	}
	if at["current"].(map[string]any)["result"] != "success" {
		t.Fatalf("auto_trader current=%v", at["current"])
	}

	pw := serviceView(t, response, "panewire-hub")
	if pw["current"] != nil || pw["latest"].(map[string]any)["result"] != "failed" || pw["merged_boundary"] != "no_current" {
		t.Fatalf("panewire-hub failed-only view wrong: %v", pw)
	}
}

// Regression (tester BLOCKER): "latest attempt" is selected by contract time
// (deployed_at, key-time fallback), not document key order — a failed attempt
// whose deployed_at postdates the last success must surface even when its key
// sorts earlier.
func TestUIDeployPendingLatestByContractTime(t *testing.T) {
	s := uiStore(t)
	db := deployDB(t)
	wipeDeployDocs(t, db)
	fixture := newUIJWTFixture(t)
	h := newUITestServer(t, s, fixture, "", "", 0)
	defer h.Close()
	assertion := fixture.token(t, "admin@example.com", "ui-audience", time.Now().Add(time.Hour), nil)

	// Later key, earlier deployed_at: the success.
	seedDeployDoc(t, s, "deploy/handoffkeep/20260924T000000Z", deployFixtureBody(t, "handoffkeep", "success", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "2026-09-20T00:00:00Z", nil))
	// Earlier key, later deployed_at: the more recent attempt, failed.
	seedDeployDoc(t, s, "deploy/handoffkeep/20260923T000000Z", deployFixtureBody(t, "handoffkeep", "failed", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "2026-09-25T00:00:00Z", nil))

	response := getDeployPending(t, h, assertion)
	hk := serviceView(t, response, "handoffkeep")
	if hk["current"].(map[string]any)["deployed_ref"] != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("current=%v", hk["current"])
	}
	latest, ok := hk["latest"].(map[string]any)
	if !ok || latest["result"] != "failed" || latest["record_key"] != "deploy/handoffkeep/20260923T000000Z" {
		t.Fatalf("newer failed attempt by deployed_at must surface as latest: %v", hk["latest"])
	}
}

// The first scan window is bounded, but a full window that holds no success
// pages deeper rather than asserting "no success" on a partial scan. 201
// failed records — the exact tester counterexample — must exhaust the space
// and clear the cap flag, since nothing was left unscanned.
func TestUIDeployPendingDocsCapped(t *testing.T) {
	s := uiStore(t)
	db := deployDB(t)
	wipeDeployDocs(t, db)
	fixture := newUIJWTFixture(t)
	h := newUITestServer(t, s, fixture, "", "", 0)
	defer h.Close()
	assertion := fixture.token(t, "admin@example.com", "ui-audience", time.Now().Add(time.Hour), nil)

	for i := 0; i < 201; i++ {
		seedDeployDoc(t, s, "deploy/panewire-hub/20260102T"+time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC).Add(time.Duration(i)*time.Second).Format("150405")+"Z",
			deployFixtureBody(t, "panewire-hub", "failed", "", "2026-01-02T00:00:00Z", nil))
	}
	response := getDeployPending(t, h, assertion)
	pw := serviceView(t, response, "panewire-hub")
	if pw["docs_capped"] == true || pw["record_count"] != float64(201) || pw["current"] != nil {
		t.Fatalf("exhausted scan must clear docs_capped and report honest no-success: %v", pw)
	}
}

// Regression (mergewake r2): a capped scan whose every scanned document is
// invalid took the empty-parsed return and reported no_record. A valid record
// may sit beyond the cap, so the state must be partial there too.
func TestUIDeployPendingCappedInvalidOnlyIsPartial(t *testing.T) {
	s := uiStore(t)
	db := deployDB(t)
	wipeDeployDocs(t, db)
	fixture := newUIJWTFixture(t)
	h := newUITestServer(t, s, fixture, "", "", 0)
	defer h.Close()
	assertion := fixture.token(t, "admin@example.com", "ui-audience", time.Now().Add(time.Hour), nil)

	base := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	for i := 0; i <= 2000; i++ {
		seedDeployDoc(t, s, "deploy/handoffkeep/"+base.Add(time.Duration(i)*time.Second).Format("20060102T150405Z"), "not a deploy record")
	}
	hk := serviceView(t, getDeployPending(t, h, assertion), "handoffkeep")
	if hk["docs_capped"] != true || hk["state"] != "partial" || hk["current"] != nil {
		t.Fatalf("capped invalid-only scan must be partial: %v", hk)
	}
	if hk["record_count"] != float64(2000) {
		t.Fatalf("record_count=%v, want the 2000 scanned at the hard cap", hk["record_count"])
	}
}

// Regression (tester SHOULD): the last success may sit beyond the first
// window — a full page of failed attempts must not hide it. The handler
// pages deeper and the oldest success becomes current.
func TestUIDeployPendingDocsDeepScanFindsOlderSuccess(t *testing.T) {
	s := uiStore(t)
	db := deployDB(t)
	wipeDeployDocs(t, db)
	fixture := newUIJWTFixture(t)
	h := newUITestServer(t, s, fixture, "", "", 0)
	defer h.Close()
	assertion := fixture.token(t, "admin@example.com", "ui-audience", time.Now().Add(time.Hour), nil)

	// Oldest key = the only success; the 200 newer keys are all failed.
	seedDeployDoc(t, s, "deploy/handoffkeep/20260102T000000Z",
		deployFixtureBody(t, "handoffkeep", "success", "cccccccccccccccccccccccccccccccccccccccc", "2026-01-02T00:00:00Z", nil))
	for i := 1; i <= 200; i++ {
		seedDeployDoc(t, s, "deploy/handoffkeep/20260102T"+time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC).Add(time.Duration(i)*time.Second).Format("150405")+"Z",
			deployFixtureBody(t, "handoffkeep", "failed", "", "2026-01-02T00:00:00Z", nil))
	}
	response := getDeployPending(t, h, assertion)
	hk := serviceView(t, response, "handoffkeep")
	current, ok := hk["current"].(map[string]any)
	if !ok || current["deployed_ref"] != "cccccccccccccccccccccccccccccccccccccccc" || current["result"] != "success" {
		t.Fatalf("older success beyond the window must surface as current: %v", hk["current"])
	}
	if hk["docs_capped"] == true || hk["record_count"] != float64(201) {
		t.Fatalf("scan reached the end — docs_capped must clear: %v", hk)
	}
	if hk["latest"].(map[string]any)["result"] != "failed" {
		t.Fatalf("newer failed attempt must still show as latest: %v", hk["latest"])
	}
}

// Regression (tester BLOCKER r4): key order and contract time can reorder
// ACROSS pages — an older-key record may carry a later deployed_at. A full
// first window that already contains a success must still page deeper: the
// true current is the newest success by deployed_at over the whole scanned
// space, not the first page's success.
func TestUIDeployPendingDocsCrossPageContractTime(t *testing.T) {
	s := uiStore(t)
	db := deployDB(t)
	wipeDeployDocs(t, db)
	fixture := newUIJWTFixture(t)
	h := newUITestServer(t, s, fixture, "", "", 0)
	defer h.Close()
	assertion := fixture.token(t, "admin@example.com", "ui-audience", time.Now().Add(time.Hour), nil)

	// Oldest key, but the contract-newest success (deployed_at 01-10).
	seedDeployDoc(t, s, "deploy/handoffkeep/20260101T000000Z",
		deployFixtureBody(t, "handoffkeep", "success", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "2026-01-10T00:00:00Z", nil))
	// Newer key, contract-older success (deployed_at 01-02) — lands in the
	// first window.
	seedDeployDoc(t, s, "deploy/handoffkeep/20260102T000000Z",
		deployFixtureBody(t, "handoffkeep", "success", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "2026-01-02T00:00:00Z", nil))
	// 199 failed records fill the rest of the first window.
	for i := 1; i <= 199; i++ {
		seedDeployDoc(t, s, "deploy/handoffkeep/20260103T"+time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC).Add(time.Duration(i)*time.Second).Format("150405")+"Z",
			deployFixtureBody(t, "handoffkeep", "failed", "", "2026-01-03T00:00:00Z", nil))
	}
	response := getDeployPending(t, h, assertion)
	hk := serviceView(t, response, "handoffkeep")
	current, ok := hk["current"].(map[string]any)
	if !ok || current["deployed_ref"] != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
		t.Fatalf("current must be the success with the latest deployed_at across pages: %v", hk["current"])
	}
	if hk["docs_capped"] == true || hk["record_count"] != float64(201) {
		t.Fatalf("scan reached the end — docs_capped must clear: %v", hk)
	}
}

// The deep scan is bounded by deployDocsHardCap — past it the flag stays up
// and the UI warns that older records may exist rather than claiming none.
func TestUIDeployPendingDocsHardCap(t *testing.T) {
	s := uiStore(t)
	db := deployDB(t)
	wipeDeployDocs(t, db)
	fixture := newUIJWTFixture(t)
	h := newUITestServer(t, s, fixture, "", "", 0)
	defer h.Close()
	assertion := fixture.token(t, "admin@example.com", "ui-audience", time.Now().Add(time.Hour), nil)

	base := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 2001; i++ {
		seedDeployDoc(t, s, "deploy/panewire-hub/20260102T"+base.Add(time.Duration(i)*time.Second).Format("150405")+"Z",
			deployFixtureBody(t, "panewire-hub", "failed", "", "2026-01-02T00:00:00Z", nil))
	}
	response := getDeployPending(t, h, assertion)
	pw := serviceView(t, response, "panewire-hub")
	if pw["docs_capped"] != true || pw["current"] != nil {
		t.Fatalf("hard-capped scan must keep docs_capped and not fabricate current: %v", pw)
	}
}

// Regression (tester NICE): the merged-events scan fetches limit+1 rows, so a
// fleet sitting exactly at the bound is NOT flagged truncated — only a row
// left unscanned is. It runs in a throwaway schema: the case needs a known
// whole-table count of merged events, which the shared schema cannot give.
func TestUIDeployPendingEventsCappedExactLimit(t *testing.T) {
	s, dbURL := schemaTestStore(t, "ui_deploy_events")
	db := deployDBAt(t, dbURL)
	wipeDeployDocs(t, db)
	fixture := newUIJWTFixture(t)
	h := newUITestServer(t, s, fixture, "", "", 0)
	defer h.Close()
	assertion := fixture.token(t, "admin@example.com", "ui-audience", time.Now().Add(time.Hour), nil)

	const limit = 1000 // must equal deployEventsLimit in internal/ui/deploys.go
	if _, err := db.Exec(t.Context(), `SET session_replication_role='replica'`); err == nil {
		if _, err := db.Exec(t.Context(), `DELETE FROM task_events WHERE "to"='merged'`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(t.Context(), `SET session_replication_role='origin'`); err != nil {
			t.Fatal(err)
		}
	}
	var total int
	if err := db.QueryRow(t.Context(), `SELECT count(*) FROM task_events WHERE "to"='merged'`).Scan(&total); err != nil {
		t.Fatal(err)
	}

	if total < limit {
		// Fill to exactly the bound: nothing is left unscanned, so no service
		// may report events_capped regardless of where its boundary sits.
		seedMergedEventsBulk(t, db, s, limit-total, time.Now())
		seedDeployDoc(t, s, "deploy/handoffkeep/20260923T050000Z",
			deployFixtureBody(t, "handoffkeep", "success", "dddddddddddddddddddddddddddddddddddddddd", time.Now().Add(-time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339), nil))
		response := getDeployPending(t, h, assertion)
		if capped, ok := response["events_capped"].(bool); ok && capped {
			t.Fatalf("exactly %d merged events — nothing was truncated but events_capped is set", limit)
		}
		wipeDeployDocs(t, db)
	} else {
		t.Fatalf("exact-limit case unrunnable: %d merged events survive in the throwaway schema", total)
	}

	// A row beyond the bound is real truncation: when the oldest scanned
	// event is still after a service's boundary, the flag must fire.
	seedMergedEventsBulk(t, db, s, 1, time.Now())
	var oldest time.Time
	if err := db.QueryRow(t.Context(),
		`SELECT at FROM task_events WHERE "to"='merged' ORDER BY at DESC, id DESC OFFSET $1 LIMIT 1`, limit-1).Scan(&oldest); err != nil {
		t.Fatal(err)
	}
	seedDeployDoc(t, s, "deploy/handoffkeep/20260923T060000Z",
		deployFixtureBody(t, "handoffkeep", "success", "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", oldest.Add(-time.Second).UTC().Format(time.RFC3339), nil))
	// A handler caches its deploy-pending document for 15s, so the reseeded
	// state must be read through a fresh handler (test server).
	fresh := newUITestServer(t, s, fixture, "", "", 0)
	defer fresh.Close()
	response := getDeployPending(t, fresh, assertion)
	if response["events_capped"] != true {
		t.Fatalf("scan truncated and oldest scanned event is post-boundary — events_capped must be set: %v", response)
	}
}

func TestUIDeployPendingInvalidRecords(t *testing.T) {
	s := uiStore(t)
	db := deployDB(t)
	wipeDeployDocs(t, db)
	fixture := newUIJWTFixture(t)
	h := newUITestServer(t, s, fixture, "", "", 0)
	defer h.Close()
	assertion := fixture.token(t, "admin@example.com", "ui-audience", time.Now().Add(time.Hour), nil)

	// Malformed body, wrong schema, and a service/key mismatch all count as
	// invalid — never silently parsed into a deploy line.
	seedDeployDoc(t, s, "deploy/handoffkeep/20260923T010000Z", `{"schema":"deploy-record/v0","service":"auto_trader","result":"success"}`)
	seedDeployDoc(t, s, "deploy/handoffkeep/20260923T020000Z", `{"schema":"other/v9","service":"handoffkeep","result":"success"}`)
	seedDeployDoc(t, s, "deploy/handoffkeep/20260923T030000Z", `not json`)
	seedDeployDoc(t, s, "deploy/handoffkeep/20260923T040000Z", deployFixtureBody(t, "handoffkeep", "success", "cccccccccccccccccccccccccccccccccccccccc", "2026-09-23T04:00:00Z", nil))

	response := getDeployPending(t, h, assertion)
	hk := serviceView(t, response, "handoffkeep")
	if hk["record_count"] != float64(4) || hk["invalid_count"] != float64(3) {
		t.Fatalf("record/invalid counts: %v", hk)
	}
	if hk["current"].(map[string]any)["deployed_ref"] != "cccccccccccccccccccccccccccccccccccccccc" {
		t.Fatalf("current=%v", hk["current"])
	}
}

// #620 AC4 — invalid_count alone could never say which key to fix. The
// response now carries an "invalid" list: every scanned document that failed
// the record contract, with every failed check named. Fixture reproduces the
// 09-24 operational record deploy/handoffkeep/20260923T1456Z — the key lost
// its seconds AND deployed_at was not RFC3339, so one document carries both
// reasons. A malformed key was silently ignored before #620; it is a format
// error now so the operator can see and rewrite it.
func TestUIDeployPendingInvalidListReasons(t *testing.T) {
	s := uiStore(t)
	db := deployDB(t)
	wipeDeployDocs(t, db)
	fixture := newUIJWTFixture(t)
	h := newUITestServer(t, s, fixture, "", "", 0)
	defer h.Close()
	assertion := fixture.token(t, "admin@example.com", "ui-audience", time.Now().Add(time.Hour), nil)

	// The incident document: key timestamp has no seconds and deployed_at is
	// not RFC3339 — both reasons on one record.
	seedDeployDoc(t, s, "deploy/handoffkeep/20260923T1456Z",
		deployFixtureBody(t, "handoffkeep", "success", "cccccccccccccccccccccccccccccccccccccccc", "2026-09-23T14:56", nil))
	// Bad key only — a fully valid body under a key this view cannot time.
	seedDeployDoc(t, s, "deploy/handoffkeep/20260923T1456",
		deployFixtureBody(t, "handoffkeep", "failed", "", "2026-09-23T05:00:00Z", nil))
	// Bad deployed_at only — the key is contract-shaped.
	seedDeployDoc(t, s, "deploy/handoffkeep/20260923T060000Z",
		deployFixtureBody(t, "handoffkeep", "success", "dddddddddddddddddddddddddddddddddddddddd", "yesterday", nil))
	// Bad body only — unparseable JSON under a good key.
	seedDeployDoc(t, s, "deploy/handoffkeep/20260923T070000Z", `not json`)
	// One fully valid record anchors the block and must not appear in the list.
	seedDeployDoc(t, s, "deploy/handoffkeep/20260923T080000Z",
		deployFixtureBody(t, "handoffkeep", "success", "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", "2026-09-23T08:00:00Z", nil))

	response := getDeployPending(t, h, assertion)
	hk := serviceView(t, response, "handoffkeep")
	if hk["record_count"] != float64(5) || hk["invalid_count"] != float64(4) {
		t.Fatalf("record/invalid counts: %v", hk)
	}
	invalid, ok := hk["invalid"].([]any)
	if !ok || len(invalid) != 4 {
		t.Fatalf("invalid list missing or wrong size: %v", hk["invalid"])
	}
	// Scan order is newest key first — assert the exact sequence so a
	// count-only or unordered payload cannot pass.
	want := []struct {
		key     string
		reasons []string
	}{
		{"deploy/handoffkeep/20260923T1456Z", []string{"key", "deployed_at"}},
		{"deploy/handoffkeep/20260923T1456", []string{"key"}},
		{"deploy/handoffkeep/20260923T070000Z", []string{"schema"}},
		{"deploy/handoffkeep/20260923T060000Z", []string{"deployed_at"}},
	}
	for i, raw := range invalid {
		row := raw.(map[string]any)
		if row["key"] != want[i].key {
			t.Fatalf("invalid[%d].key=%v, want %s (list must be newest-key-first)", i, row["key"], want[i].key)
		}
		reasons := []string{}
		for _, r := range row["reasons"].([]any) {
			reasons = append(reasons, r.(string))
		}
		if fmt.Sprintf("%v", reasons) != fmt.Sprintf("%v", want[i].reasons) {
			t.Fatalf("invalid[%d] %s reasons=%v, want %v", i, want[i].key, reasons, want[i].reasons)
		}
	}
	if hk["current"].(map[string]any)["deployed_ref"] != "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee" {
		t.Fatalf("valid record must still be current: %v", hk["current"])
	}
}

func TestUIDeployPendingAuthBoundary(t *testing.T) {
	s := uiStore(t)
	fixture := newUIJWTFixture(t)
	h := newUITestServer(t, s, fixture, "", "", 0)
	defer h.Close()

	response := uiRequest(t, h.Client(), http.MethodGet, h.URL+"/ui/api/deploy-pending", "", "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status=%d", response.StatusCode)
	}
	response.Body.Close()
	// The endpoint is GET-only: an authenticated POST never reaches it.
	assertion := fixture.token(t, "admin@example.com", "ui-audience", time.Now().Add(time.Hour), nil)
	response = uiRequest(t, h.Client(), http.MethodPost, h.URL+"/ui/api/deploy-pending", assertion, "")
	if response.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST status=%d", response.StatusCode)
	}
	response.Body.Close()

	// An allowlisted service principal is authenticated but not an operator —
	// the deploy view is document-derived reading material, same 403 as
	// /ui/api/board/doc.
	service := newP3UITestServer(t, s, fixture, "", "", []string{"glance-fixture"})
	defer service.Close()
	serviceAssertion := p3ServiceAssertion(t, fixture)
	response = p3Request(t, service.Client(), http.MethodGet, service.URL+"/ui/api/deploy-pending", serviceAssertion, nil, "")
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("service principal status=%d", response.StatusCode)
	}
	response.Body.Close()
}

func TestUIDeployRecentContract(t *testing.T) {
	s, _ := attentionSchemaStore(t, "ui_deploy_recent")
	for i := 1; i <= 12; i++ {
		at := time.Date(2026, 9, 23, i, 0, 0, 0, time.UTC)
		result := "success"
		if i == 12 {
			result = "failed"
		}
		seedDeployDoc(t, s, "deploy/handoffkeep/"+at.Format("20060102T150405Z"), deployFixtureBody(t, "handoffkeep", result, fmt.Sprintf("ref-%d", i), at.Format(time.RFC3339), nil))
	}
	seedDeployDoc(t, s, "deploy/handoffkeep/20260923T130000Z", "invalid")
	fixture := newUIJWTFixture(t)
	h := newUITestServer(t, s, fixture, "", "", 0)
	defer h.Close()
	assertion := fixture.token(t, "admin@example.com", "ui-audience", time.Now().Add(time.Hour), nil)
	svc := serviceView(t, getDeployPending(t, h, assertion), "handoffkeep")
	want := []string{"current", "doc_url", "invalid", "invalid_count", "latest", "merged_boundary", "merged_since", "recent", "record_count", "repo", "service", "state", "target"}
	keys := make([]string, 0, len(svc))
	for key := range svc {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("keys = %v", keys)
	}
	recent := svc["recent"].([]any)
	if len(recent) != 10 {
		t.Fatalf("recent length = %d", len(recent))
	}
	for i, item := range recent {
		row := item.(map[string]any)
		if row["deployed_ref"] != fmt.Sprintf("ref-%d", 12-i) {
			t.Fatalf("recent[%d]=%v", i, row)
		}
	}
	if recent[0].(map[string]any)["result"] != "failed" || svc["current"].(map[string]any)["deployed_ref"] != "ref-11" || len(svc["invalid"].([]any)) != 1 {
		t.Fatalf("service = %v", svc)
	}
}

func TestUIDeployRegisteredServicesAndAlias(t *testing.T) {
	s, db := attentionSchemaStore(t, "ui_deploy_registry")
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	seedDeployDoc(t, s, "deploy/panewire/20261107T010000Z", deployFixtureBody(t, "panewire", "success", "ref", at.Format(time.RFC3339), nil))
	seedDeployDoc(t, s, "deploy/panewire/sha-bad", "bad")
	seedDeployDoc(t, s, "deploy/panewire/20261107T020000Z", deployFixtureBody(t, "pacelever", "success", "foreign", at.Add(time.Minute).Format(time.RFC3339), nil))
	seedMergedEvent(t, db, s, "before", "https://github.com/mgh3326/panewire/pull/1", at.Add(-time.Minute))
	after := seedMergedEvent(t, db, s, "after", "https://github.com/mgh3326/panewire/pull/2", at.Add(time.Minute))
	fixture := newUIJWTFixture(t)
	h := newUITestServer(t, s, fixture, "", "", 0)
	defer h.Close()
	assertion := fixture.token(t, "admin@example.com", "ui-audience", time.Now().Add(time.Hour), nil)
	response := getDeployPending(t, h, assertion)
	svc := serviceView(t, response, "panewire-hub")
	if svc["merged_boundary"] != "deployed_at" || !reflect.DeepEqual(mergedIDs(svc), []float64{float64(after)}) {
		t.Fatalf("alias boundary: %v", svc)
	}
	invalids := svc["invalid"].([]any)
	if len(invalids) != 2 {
		t.Fatalf("invalid records: %v", invalids)
	}
	for _, raw := range invalids {
		invalid := raw.(map[string]any)
		if invalid["prefix"] != "deploy/panewire/" || len(invalid["reasons"].([]any)) == 0 {
			t.Fatalf("invalid: %v", invalid)
		}
	}
	serviceView(t, response, "mergewake")
	serviceView(t, response, "pacelever")
	if _, err := s.DeactivateDeployService(t.Context(), "pacelever"); err != nil {
		t.Fatal(err)
	}
	// A handler caches its deploy-pending document for 15s, so the
	// deactivated service is read through a fresh handler (test server).
	fresh := newUITestServer(t, s, fixture, "", "", 0)
	defer fresh.Close()
	response = getDeployPending(t, fresh, assertion)
	for _, raw := range response["services"].([]any) {
		if raw.(map[string]any)["service"] == "pacelever" {
			t.Fatal("inactive service shown")
		}
	}
}

// hk 3523 — the deploy view shows the chain from the records only: the
// running SHA, the environment, the PR→SHA link, the failure name and a state
// the records prove. Holds/refusals write no record, so states a record cannot
// carry (not built, check failed, awaiting approval) are never invented.
func TestUIDeployPendingChainAndState(t *testing.T) {
	s := uiStore(t)
	db := deployDB(t)
	wipeDeployDocs(t, db)
	fixture := newUIJWTFixture(t)
	h := newUITestServer(t, s, fixture, "", "", 0)
	defer h.Close()
	assertion := fixture.token(t, "admin@example.com", "ui-audience", time.Now().Add(time.Hour), nil)

	head := "1111111111111111111111111111111111111111"
	next := "2222222222222222222222222222222222222222"
	deployedAt := "2026-09-20T01:00:00Z"
	base, err := time.Parse(time.RFC3339, deployedAt)
	if err != nil {
		t.Fatal(err)
	}

	// handoffkeep: a success with its running SHA and one included PR, and a
	// different task merged after it — the newest attempt succeeded, the next
	// deploy has work.
	seedDeployDoc(t, s, "deploy/handoffkeep/20260920T010000Z",
		deployChainBody(t, "handoffkeep", "success", head, "ghcr.io/mgh3326/handoffkeep@sha256:aaaa", deployedAt, nil, "", []string{"https://github.com/mgh3326/handoffkeep/pull/11"}))
	seedMergedEvent(t, db, s, "waiting for the next deploy", "https://github.com/mgh3326/handoffkeep/pull/12", base.Add(time.Hour))

	// auto_trader: a success, then an attempt whose new revision served and
	// failed its health check (step 7) — the failure name is the reason.
	step := 7
	seedDeployDoc(t, s, "deploy/auto_trader/20260920T010000Z",
		deployChainBody(t, "auto_trader", "success", head, "sha256:bbbb", deployedAt, nil, "", nil))
	seedDeployDoc(t, s, "deploy/auto_trader/20260923T020000Z",
		deployChainBody(t, "auto_trader", "failed", next, "", "2026-09-23T02:00:00Z", &step, "healthz_auto_trader", nil))

	// panewire-hub: only a failure with no deploy step — the deploy itself
	// failed, and no success means no running SHA.
	seedDeployDoc(t, s, "deploy/panewire-hub/20260923T040000Z",
		deployChainBody(t, "panewire-hub", "failed", next, "", "2026-09-23T04:00:00Z", nil, "", nil))

	// pacelever: an interrupted tick writes a failed step-6 record whose
	// serving version is unknown — never "deploy_failed" (the old version
	// serving) and never a current SHA.
	six := 6
	seedDeployDoc(t, s, "deploy/pacelever/20260923T050000Z",
		deployChainBody(t, "pacelever", "failed", next, "", "2026-09-23T05:00:00Z", &six, "interrupted", nil))

	response := getDeployPending(t, h, assertion)

	hk := serviceView(t, response, "handoffkeep")
	if hk["state"] != "pending" {
		t.Fatalf("handoffkeep state=%v, want pending (success, one merge waiting)", hk["state"])
	}
	current, ok := hk["current"].(map[string]any)
	if !ok {
		t.Fatalf("handoffkeep current=%v", hk["current"])
	}
	if current["head_sha"] != head {
		t.Fatalf("current head_sha=%v, want the running SHA %s", current["head_sha"], head)
	}
	if current["target"] != "ncp" {
		t.Fatalf("current target=%v", current["target"])
	}
	if current["failed_step_name"] != nil {
		t.Fatalf("a success record has no failure name: %v", current["failed_step_name"])
	}
	prs, ok := current["included_prs"].([]any)
	if !ok || len(prs) != 1 || prs[0] != "https://github.com/mgh3326/handoffkeep/pull/11" {
		t.Fatalf("included_prs=%v, want the record's PR list", current["included_prs"])
	}
	if hk["latest"] != nil {
		t.Fatalf("handoffkeep latest must be absent when the newest record is the current one: %v", hk["latest"])
	}
	if ids := mergedIDs(hk); len(ids) == 0 {
		t.Fatalf("merged_since=%v, want the task merged after the deploy", ids)
	}

	at := serviceView(t, response, "auto_trader")
	if at["state"] != "health_failed" {
		t.Fatalf("auto_trader state=%v, want health_failed (step 7)", at["state"])
	}
	latest, ok := at["latest"].(map[string]any)
	if !ok {
		t.Fatalf("auto_trader latest=%v", at["latest"])
	}
	if latest["head_sha"] != next {
		t.Fatalf("latest head_sha=%v, want the attempted SHA %s", latest["head_sha"], next)
	}
	if latest["failed_step"] != float64(7) || latest["failed_step_name"] != "healthz_auto_trader" {
		t.Fatalf("latest failure step=%v name=%v", latest["failed_step"], latest["failed_step_name"])
	}
	if at["current"].(map[string]any)["head_sha"] != head {
		t.Fatalf("the running SHA must stay the last success: %v", at["current"])
	}

	pw := serviceView(t, response, "panewire-hub")
	if pw["state"] != "deploy_failed" || pw["current"] != nil {
		t.Fatalf("panewire-hub state=%v current=%v, want deploy_failed with no running SHA", pw["state"], pw["current"])
	}

	if mergewake := serviceView(t, response, "mergewake"); mergewake["state"] != "no_record" {
		t.Fatalf("mergewake state=%v, want no_record", mergewake["state"])
	}

	pl := serviceView(t, response, "pacelever")
	if pl["state"] != "serving_unknown" || pl["current"] != nil {
		t.Fatalf("pacelever state=%v current=%v, want serving_unknown with no running SHA", pl["state"], pl["current"])
	}
	if pl["latest"].(map[string]any)["failed_step_name"] != "interrupted" {
		t.Fatalf("pacelever latest=%v", pl["latest"])
	}
}
