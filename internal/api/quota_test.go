package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
)

// Every case fails before the store, so these need no database. The accepted
// accepted contribution bodies are exercised end to end by TestQuotaFreeContributionsAPIPostgres.
func TestQuotaFreeBucketRejections(t *testing.T) {
	const devin, codex = "devin:0123456789abcdef", "codex:0123456789abcdef"
	h := Server{Tokens: Tokens{"client": "test-token"}, QuotaAccounts: QuotaAccounts{"client": {devin: true, codex: true}}}.Handler()
	const holder = `"holder":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`
	obs := func(rest string) string {
		return `{` + holder + `,"observation":{"id":0,"kind":"auto","measured_at":"2026-10-30T00:00:00Z",` + rest + `}}`
	}
	for _, tc := range []struct{ name, key, body string }{
		{"free-only without free_bucket", devin, obs(`"buckets":[]`)},
		{"missing buckets and free_bucket", devin, obs(`"x":1`)},
		{"null free_bucket free-only", devin, obs(`"buckets":[],"free_bucket":null`)},
		{"empty free_bucket", devin, obs(`"buckets":[],"free_bucket":{}`)},
		{"bad state", devin, obs(`"buckets":[],"free_bucket":{"state":"full"}`)},
		{"exhausted without resets_at", devin, obs(`"buckets":[],"free_bucket":{"state":"exhausted"}`)},
		{"exhausted zero resets_at", devin, obs(`"buckets":[],"free_bucket":{"state":"exhausted","resets_at":"0001-01-01T00:00:00Z"}`)},
		{"exhausted bad resets_at", devin, obs(`"buckets":[],"free_bucket":{"state":"exhausted","resets_at":"tomorrow"}`)},
		{"available with resets_at", devin, obs(`"buckets":[],"free_bucket":{"state":"available","resets_at":"2026-10-30T01:00:00Z"}`)},
		{"unknown with resets_at", devin, obs(`"buckets":[],"free_bucket":{"state":"unknown","resets_at":"2026-10-30T01:00:00Z"}`)},
		{"unknown free_bucket field", devin, obs(`"buckets":[],"free_bucket":{"state":"available","used_pct":1}`)},
		{"unknown observation field", devin, obs(`"buckets":[],"free_bucket":{"state":"available"},"extra":1`)},
		{"non-devin account", codex, obs(`"buckets":[],"free_bucket":{"state":"available"}`)},
		{"manual kind", devin, `{` + holder + `,"observation":{"kind":"manual","window":"7d","measured_at":"2026-10-30T00:00:00Z","expires_at":"2026-10-31T00:00:00Z","buckets":[],"free_bucket":{"state":"available"}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("PUT", "/v1/quota/accounts/"+tc.key+"/observation", strings.NewReader(tc.body))
			r.Header.Set("Authorization", "Bearer test-token")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 400 {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
		})
	}
}

func TestQuotaFreeContributionRejections(t *testing.T) {
	const devin, codex = "devin:0123456789abcdef", "codex:0123456789abcdef"
	now := time.Now().UTC()
	reset := now.Add(time.Hour)
	valid := []store.QuotaFreeContribution{{Host: "host-a", State: "available", ObservedAt: now}}
	tooMany := make([]store.QuotaFreeContribution, 33)
	for i := range tooMany {
		tooMany[i] = store.QuotaFreeContribution{Host: fmt.Sprintf("host-%d", i), State: "unknown", ObservedAt: now}
	}
	badHost := []store.QuotaFreeContribution{{Host: "bad host", State: "available", ObservedAt: now}}
	duplicate := []store.QuotaFreeContribution{{Host: "host-a", State: "available", ObservedAt: now}, {Host: "host-a", State: "unknown", ObservedAt: now}}
	exhaustedNoReset := []store.QuotaFreeContribution{{Host: "host-a", State: "exhausted", ObservedAt: now}}
	availableWithReset := []store.QuotaFreeContribution{{Host: "host-a", State: "available", ResetsAt: &reset, ObservedAt: now}}
	zeroObservedAt := []store.QuotaFreeContribution{{Host: "host-a", State: "available"}}
	futureObservedAt := []store.QuotaFreeContribution{{Host: "host-a", State: "available", ObservedAt: now.Add(2 * time.Minute)}}
	cases := []struct {
		name          string
		key           string
		kind          string
		contributions []store.QuotaFreeContribution
	}{
		{"33 entries", devin, "auto", tooMany},
		{"bad host", devin, "auto", badHost},
		{"duplicate host", devin, "auto", duplicate},
		{"exhausted without resets_at", devin, "auto", exhaustedNoReset},
		{"available with resets_at", devin, "auto", availableWithReset},
		{"zero observed_at", devin, "auto", zeroObservedAt},
		{"observed_at two minutes ahead", devin, "auto", futureObservedAt},
		{"non-devin account", codex, "auto", valid},
		{"manual observation", devin, "manual", valid},
	}
	h := Server{Tokens: Tokens{"writer": "test-token"}, QuotaAccounts: QuotaAccounts{"writer": {devin: true, codex: true}}}.Handler()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			observation := store.QuotaObservation{Kind: tc.kind, MeasuredAt: now, Buckets: []store.QuotaBucket{}, FreeBucket: &store.QuotaFreeBucket{State: "available", Contributions: tc.contributions}}
			if tc.kind == "manual" {
				observation.Window = "7d"
				observation.ExpiresAt = &reset
			}
			body, err := json.Marshal(map[string]any{"holder": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "observation": observation})
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodPut, "/v1/quota/accounts/"+tc.key+"/observation", strings.NewReader(string(body)))
			r.Header.Set("Authorization", "Bearer test-token")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			var result map[string]string
			if w.Code != http.StatusBadRequest || json.Unmarshal(w.Body.Bytes(), &result) != nil || result["error"] != "invalid_quota_observation" {
				t.Fatalf("status=%d body=%s", w.Code, w.Body)
			}
		})
	}
}

func TestQuotaFreeContributionsAPIPostgres(t *testing.T) {
	_, st := relaneAPIServer(t)
	ctx := context.Background()
	const key, holder = "devin:abababababababab", "abababababababababababababababab"
	if _, err := st.LeaseQuota(ctx, key, "writer", holder, 120); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Server{Service: Service{Store: st}, Tokens: Tokens{"writer": "token-w", "reader": "token-r"}, QuotaAccounts: QuotaAccounts{"writer": {key: true}}}.Handler())
	t.Cleanup(srv.Close)
	call := func(method, path, token string, body any) (int, []byte) {
		t.Helper()
		requestBody := strings.NewReader("")
		if body != nil {
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			requestBody = strings.NewReader(string(encoded))
		}
		req, err := http.NewRequest(method, srv.URL+path, requestBody)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		responseBody, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, responseBody
	}
	now := time.Now().UTC().Truncate(time.Second)
	expected := []store.QuotaFreeContribution{
		{Host: "host-a", State: "available", ObservedAt: now.Add(-time.Minute)},
		{Host: "host-user-0123456789abcdef0123456789abcdef", State: "exhausted", ResetsAt: ptrTime(now.Add(time.Hour)), ObservedAt: now.Add(-30 * time.Second)},
	}
	observation := store.QuotaObservation{Kind: "auto", MeasuredAt: now, Buckets: []store.QuotaBucket{}, FreeBucket: &store.QuotaFreeBucket{State: "unknown", Contributions: expected}}
	status, body := call(http.MethodPut, "/v1/quota/accounts/"+key+"/observation", "token-w", map[string]any{"holder": holder, "observation": observation})
	var created store.QuotaObservation
	if status != http.StatusCreated || json.Unmarshal(body, &created) != nil || created.FreeBucket == nil || created.FreeBucket.State != "unknown" || created.FreeBucket.ResetsAt != nil || !reflect.DeepEqual(created.FreeBucket.Contributions, expected) {
		t.Fatalf("put status=%d body=%s decoded=%+v", status, body, created)
	}
	status, body = call(http.MethodGet, "/v1/quota/accounts/"+key+"/latest", "token-r", nil)
	var latest store.QuotaLatest
	if status != http.StatusOK || json.Unmarshal(body, &latest) != nil || latest.Observation == nil || latest.Observation.FreeBucket == nil || latest.Observation.FreeBucket.State != "unknown" || latest.Observation.FreeBucket.ResetsAt != nil || !reflect.DeepEqual(latest.Observation.FreeBucket.Contributions, expected) {
		t.Fatalf("latest status=%d body=%s decoded=%+v", status, body, latest)
	}
	since := now.Add(-time.Minute).Format(time.RFC3339)
	status, body = call(http.MethodGet, "/v1/quota/accounts/"+key+"/observations?since="+since, "token-r", nil)
	var history []store.QuotaObservation
	if status != http.StatusOK || json.Unmarshal(body, &history) != nil || len(history) != 1 || history[0].FreeBucket == nil || !reflect.DeepEqual(history[0].FreeBucket.Contributions, expected) {
		t.Fatalf("history status=%d body=%s decoded=%+v", status, body, history)
	}
	emptyBody := json.RawMessage(`{"holder":"` + holder + `","observation":{"kind":"auto","measured_at":"` + now.Format(time.RFC3339) + `","buckets":[],"free_bucket":{"state":"unknown","contributions":[]}}}`)
	status, body = call(http.MethodPut, "/v1/quota/accounts/"+key+"/observation", "token-w", emptyBody)
	var emptyCreated store.QuotaObservation
	if status != http.StatusCreated || !strings.Contains(string(body), `"contributions":[]`) || json.Unmarshal(body, &emptyCreated) != nil || emptyCreated.FreeBucket == nil || emptyCreated.FreeBucket.Contributions == nil || len(emptyCreated.FreeBucket.Contributions) != 0 {
		t.Fatalf("explicit empty put status=%d body=%s decoded=%+v", status, body, emptyCreated)
	}
	status, body = call(http.MethodGet, "/v1/quota/accounts/"+key+"/latest", "token-r", nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"contributions":[]`) || json.Unmarshal(body, &latest) != nil || latest.Observation == nil || latest.Observation.FreeBucket == nil || latest.Observation.FreeBucket.Contributions == nil || len(latest.Observation.FreeBucket.Contributions) != 0 {
		t.Fatalf("latest explicit empty status=%d body=%s decoded=%+v", status, body, latest)
	}
	status, body = call(http.MethodGet, "/v1/quota/accounts/"+key+"/observations?since="+since, "token-r", nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"contributions":[]`) || json.Unmarshal(body, &history) != nil || len(history) != 2 || history[1].FreeBucket == nil || history[1].FreeBucket.Contributions == nil || len(history[1].FreeBucket.Contributions) != 0 {
		t.Fatalf("history explicit empty status=%d body=%s decoded=%+v", status, body, history)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

func TestQuotaBalanceRejections(t *testing.T) {
	const key = "codex:0123456789abcdef"
	h := Server{Tokens: Tokens{"client": "test-token"}, QuotaAccounts: QuotaAccounts{"client": {key: true}}}.Handler()
	const holder = `"holder":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`
	obs := func(rest string) string {
		return `{` + holder + `,"observation":{"kind":"auto","measured_at":"2026-10-30T00:00:00Z","buckets":[{"window":"5h","used_pct":10,"scope":"account"}],` + rest + `}}`
	}
	for _, tc := range []struct{ name, body string }{
		{"negative balance", obs(`"balance":-1`)},
		{"string balance", obs(`"balance":"5"`)},
		{"bool balance", obs(`"balance":true`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("PUT", "/v1/quota/accounts/"+key+"/observation", strings.NewReader(tc.body))
			r.Header.Set("Authorization", "Bearer test-token")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			var got map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got["error"] != "invalid_context" || got["field"] != "balance" {
				t.Fatalf("body=%s err=%v", w.Body, err)
			}
		})
	}
}

func TestQuotaBalanceAPIPostgres(t *testing.T) {
	_, st := relaneAPIServer(t)
	ctx := context.Background()
	const key = "codex:dddddddddddddddd"
	const holder = "dddddddddddddddddddddddddddddddd"
	if _, err := st.LeaseQuota(ctx, key, "writer", holder, 120); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Server{
		Service:       Service{Store: st},
		Tokens:        Tokens{"writer": "token-w", "reader": "token-r"},
		QuotaAccounts: QuotaAccounts{"writer": {key: true}},
	}.Handler())
	t.Cleanup(srv.Close)
	call := func(method, path, token, body string) (int, []byte) {
		t.Helper()
		var rdr *strings.Reader
		if body == "" {
			rdr = strings.NewReader("")
		} else {
			rdr = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, srv.URL+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, out
	}
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second).Format(time.RFC3339)
	put := `{"holder":"` + holder + `","observation":{"kind":"auto","measured_at":"` + at + `","buckets":[{"window":"5h","used_pct":10,"scope":"account"}],"balance":7.25}}`
	code, out := call(http.MethodPut, "/v1/quota/accounts/"+key+"/observation", "token-w", put)
	var created store.QuotaObservation
	if code != http.StatusCreated || json.Unmarshal(out, &created) != nil || created.Balance == nil || *created.Balance != 7.25 {
		t.Fatalf("put balance %d %s", code, out)
	}
	code, out = call(http.MethodGet, "/v1/quota/accounts/"+key+"/latest", "token-r", "")
	var latest store.QuotaLatest
	if code != http.StatusOK || json.Unmarshal(out, &latest) != nil || latest.Observation == nil || latest.Observation.Balance == nil || *latest.Observation.Balance != 7.25 {
		t.Fatalf("latest balance %d %s", code, out)
	}
	since := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	code, out = call(http.MethodGet, "/v1/quota/accounts/"+key+"/observations?since="+since, "token-r", "")
	var rows []store.QuotaObservation
	if code != http.StatusOK || json.Unmarshal(out, &rows) != nil || len(rows) != 1 || rows[0].Balance == nil || *rows[0].Balance != 7.25 {
		t.Fatalf("history balance %d %s", code, out)
	}
	bad := `{"holder":"` + holder + `","observation":{"kind":"auto","measured_at":"` + at + `","buckets":[{"window":"5h","used_pct":10,"scope":"account"}],"balance":-1}}`
	code, out = call(http.MethodPut, "/v1/quota/accounts/"+key+"/observation", "token-w", bad)
	var got map[string]string
	if code != http.StatusBadRequest || json.Unmarshal(out, &got) != nil || got["error"] != "invalid_context" || got["field"] != "balance" {
		t.Fatalf("negative balance %d %s", code, out)
	}
}

func TestQuotaRequestGuards(t *testing.T) {
	h := Server{Tokens: Tokens{"client": "test-token"}, QuotaAccounts: QuotaAccounts{"client": {"codex:0123456789abcdef": true}}}.Handler()
	for _, tc := range []struct {
		method, path, body, token string
		status                    int
	}{
		{"GET", "/v1/quota/accounts/codex:0123456789abcdef/latest", "", "", 401},
		{"GET", "/v1/quota/accounts/invalid/latest", "", "test-token", 400},
		{"GET", "/v1/quota/accounts/codex:0123456789abcdef/observations", "", "test-token", 400},
		{"GET", "/v1/quota/accounts/codex:0123456789abcdef/observations?since=bad", "", "test-token", 400},
		{"GET", "/v1/quota/accounts/codex:0123456789abcdef/observations?since=2026-10-01T00:00:00Z&until=bad", "", "test-token", 400},
		{"GET", "/v1/quota/accounts/codex:0123456789abcdef/observations?since=2026-10-02T00:00:00Z&until=2026-10-01T00:00:00Z", "", "test-token", 400},
		{"GET", "/v1/quota/accounts/codex:0123456789abcdef/observations?since=2026-10-01T00:00:00Z&limit=5001", "", "test-token", 400},
		{"POST", "/v1/quota/accounts/codex:0123456789abcdef/lease", `{"holder":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","ttl_s":121}`, "test-token", 400},
		{"POST", "/v1/quota/accounts/codex:0123456789abcdef/lease", `{"holder":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"} {}`, "test-token", 400},
		{"POST", "/v1/quota/accounts/codex:0123456789abcdef/lease", strings.Repeat(" ", 33<<10), "test-token", 400},
		{"DELETE", "/v1/quota/accounts/codex:0123456789abcdef/lease", `{"holder":"wrong"}`, "test-token", 400},
		{"PUT", "/v1/quota/accounts/codex:0123456789abcdef/observation", `{"holder":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","observation":{"kind":"auto"}}`, "test-token", 400},
	} {
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.token != "" {
			r.Header.Set("Authorization", "Bearer "+tc.token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatalf("%s %s: %d %s", tc.method, tc.path, w.Code, w.Body)
		}
	}
}

// The scope check runs after quotaAuth's key validation and before the store,
// so these guards need no database.
func TestQuotaWriteScope(t *testing.T) {
	h := Server{
		Tokens: Tokens{"granted": "token-a", "peer": "token-b", "none": "token-c", "pool": "token-pool", "all": "token-all"},
		QuotaAccounts: QuotaAccounts{
			"granted": {"codex:0123456789abcdef": true},
			"peer":    {"codex:aaaaaaaabbbbbbbb": true},
			"pool":    {"codex": true},
			"all":     {"*": true},
		},
	}.Handler()
	for _, tc := range []struct {
		name, method, path, body, token string
		status                          int
	}{
		{"put foreign", "PUT", "/v1/quota/accounts/codex:0123456789abcdef/observation", `{}`, "token-b", 403},
		{"lease foreign", "POST", "/v1/quota/accounts/codex:0123456789abcdef/lease", `{}`, "token-b", 403},
		{"release foreign", "DELETE", "/v1/quota/accounts/codex:0123456789abcdef/lease", `{}`, "token-b", 403},
		{"put ungranted", "PUT", "/v1/quota/accounts/claude:0123456789abcdef/observation", `{}`, "token-a", 403},
		{"lease no grants", "POST", "/v1/quota/accounts/codex:0123456789abcdef/lease", `{}`, "token-c", 403},
		// A granted key passes the scope check and reaches body handling.
		{"put granted", "PUT", "/v1/quota/accounts/codex:0123456789abcdef/observation", `{}`, "token-a", 400},
		{"lease granted", "POST", "/v1/quota/accounts/codex:0123456789abcdef/lease", `{}`, "token-a", 400},
		{"release granted", "DELETE", "/v1/quota/accounts/codex:0123456789abcdef/lease", `{}`, "token-a", 400},
		{"put bad key", "PUT", "/v1/quota/accounts/invalid/observation", `{}`, "token-a", 400},
		// Pool grants cover every account key of the pool, nothing outside it.
		{"pool grant own pool", "POST", "/v1/quota/accounts/codex:bbbbbbbb11111111/lease", `{}`, "token-pool", 400},
		{"pool grant other pool", "POST", "/v1/quota/accounts/claude:bbbbbbbb11111111/lease", `{}`, "token-pool", 403},
		{"wildcard grant any pool", "POST", "/v1/quota/accounts/claude:bbbbbbbb11111111/lease", `{}`, "token-all", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			r.Header.Set("Authorization", "Bearer "+tc.token)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("%s %s: %d %s", tc.method, tc.path, w.Code, w.Body)
			}
			if tc.status == 403 && !strings.Contains(w.Body.String(), "quota_account_forbidden") {
				t.Fatalf("error body: %s", w.Body)
			}
		})
	}
}

// Quota grant lines never refuse startup: an unknown client, a bad key or an
// empty client id is logged to stderr and skipped, leaving no scope.
func TestQuotaGrantFile(t *testing.T) {
	for name, body := range map[string]string{
		"bad key":        "HANDOFFKEEP_TOKEN_a=x\nHANDOFFKEEP_QUOTA_a=codex:nothex\n",
		"colonless key":  "HANDOFFKEEP_TOKEN_a=x\nHANDOFFKEEP_QUOTA_a=codex0123456789abcdef\n",
		"unknown client": "HANDOFFKEEP_TOKEN_a=x\nHANDOFFKEEP_QUOTA_b=codex:0123456789abcdef\n",
		"empty client":   "HANDOFFKEEP_TOKEN_a=x\nHANDOFFKEEP_QUOTA_=codex:0123456789abcdef\n",
		"empty value":    "HANDOFFKEEP_TOKEN_a=x\nHANDOFFKEEP_QUOTA_a=\n",
		"no equals":      "HANDOFFKEEP_TOKEN_a=x\nHANDOFFKEEP_QUOTA_a\n",
	} {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "auth.env")
			if err := os.WriteFile(p, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			_, grants, err := LoadTokens(p)
			if err != nil {
				t.Fatalf("quota grant refused startup: %v", err)
			}
			if len(grants) != 0 {
				t.Fatalf("skipped grant left scope: %v", grants)
			}
		})
	}
	p := filepath.Join(t.TempDir(), "auth.env")
	body := "HANDOFFKEEP_TOKEN_a=x\nHANDOFFKEEP_QUOTA_a=codex:0123456789abcdef\nHANDOFFKEEP_QUOTA_a=claude:0123456789abcdef\nHANDOFFKEEP_TOKEN_b=y\nHANDOFFKEEP_QUOTA_b=claude,devin,*\n"
	if err := os.WriteFile(p, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	_, grants, err := LoadTokens(p)
	if err != nil {
		t.Fatal(err)
	}
	if !grants["a"]["codex:0123456789abcdef"] || !grants["a"]["claude:0123456789abcdef"] || len(grants["a"]) != 2 {
		t.Fatalf("grants=%v", grants)
	}
	// Pool and wildcard entries parse alongside exact keys.
	if !grants["b"]["claude"] || !grants["b"]["devin"] || !grants["b"]["*"] || len(grants["b"]) != 3 {
		t.Fatalf("grants=%v", grants)
	}
}

// Presence guards run before the store: authentication, body shape, field
// validation, then the same per-client grant the observation PUT uses.
func TestQuotaPresenceGuards(t *testing.T) {
	h := Server{
		Tokens:        Tokens{"granted": "token-a", "peer": "token-b", "none": "token-c"},
		QuotaAccounts: QuotaAccounts{"granted": {"codex:0123456789abcdef": true}, "peer": {"codex:aaaaaaaabbbbbbbb": true}},
	}.Handler()
	now := time.Now().UTC().Format(time.RFC3339)
	body := func(host, key, at string) string {
		return `{"host_id":"` + host + `","account_key":"` + key + `","last_seen":"` + at + `"}`
	}
	for _, tc := range []struct {
		name, method, path, body, token, err string
		status                               int
	}{
		{"get unauthenticated", "GET", "/v1/quota/presence", "", "", "unauthorized", 401},
		{"put unauthenticated", "PUT", "/v1/quota/presence", body("host-a", "codex:0123456789abcdef", now), "", "unauthorized", 401},
		{"put foreign", "PUT", "/v1/quota/presence", body("host-a", "codex:0123456789abcdef", now), "token-b", "quota_account_forbidden", 403},
		{"put ungranted", "PUT", "/v1/quota/presence", body("host-a", "claude:0123456789abcdef", now), "token-a", "quota_account_forbidden", 403},
		{"put no grants", "PUT", "/v1/quota/presence", body("host-a", "codex:0123456789abcdef", now), "token-c", "quota_account_forbidden", 403},
		{"put bad host", "PUT", "/v1/quota/presence", body("host/a", "codex:0123456789abcdef", now), "token-a", "invalid_quota_presence", 400},
		{"put long host", "PUT", "/v1/quota/presence", body(strings.Repeat("h", 65), "codex:0123456789abcdef", now), "token-a", "invalid_quota_presence", 400},
		{"put bad key", "PUT", "/v1/quota/presence", body("host-a", "codex:raw-identity", now), "token-a", "invalid_quota_presence", 400},
		{"put future", "PUT", "/v1/quota/presence", body("host-a", "codex:0123456789abcdef", time.Now().Add(time.Hour).UTC().Format(time.RFC3339)), "token-a", "invalid_quota_presence", 400},
		{"put past retention", "PUT", "/v1/quota/presence", body("host-a", "codex:0123456789abcdef", time.Now().Add(-31*24*time.Hour).UTC().Format(time.RFC3339)), "token-a", "invalid_quota_presence", 400},
		{"put missing last_seen", "PUT", "/v1/quota/presence", `{"host_id":"host-a","account_key":"codex:0123456789abcdef"}`, "token-a", "invalid_quota_presence", 400},
		{"put unknown field", "PUT", "/v1/quota/presence", `{"host_id":"host-a","account_key":"codex:0123456789abcdef","last_seen":"` + now + `","hostname":"x"}`, "token-a", "invalid_quota_request", 400},
		{"put trailing", "PUT", "/v1/quota/presence", body("host-a", "codex:0123456789abcdef", now) + ` {}`, "token-a", "invalid_quota_request", 400},
		{"put oversized", "PUT", "/v1/quota/presence", strings.Repeat(" ", 33<<10), "token-a", "invalid_quota_request", 400},
		{"get bad host filter", "GET", "/v1/quota/presence?host_id=host%2Fa", "", "token-c", "invalid_quota_presence_filter", 400},
		{"get bad key filter", "GET", "/v1/quota/presence?account_key=invalid", "", "token-c", "invalid_quota_presence_filter", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.token != "" {
				r.Header.Set("Authorization", "Bearer "+tc.token)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.err) {
				t.Fatalf("%s %s: %d %s", tc.method, tc.path, w.Code, w.Body)
			}
		})
	}
}

// decodeRuntugPresence mirrors runtug's fleet.go decoder: a bare non-null
// array first, then a non-null list under records/presence/rows.
func decodeRuntugPresence(body []byte) ([]store.QuotaPresence, bool) {
	var rows []store.QuotaPresence
	if json.Unmarshal(body, &rows) == nil && rows != nil {
		return rows, true
	}
	var env map[string]json.RawMessage
	if json.Unmarshal(body, &env) != nil {
		return nil, false
	}
	for _, k := range []string{"records", "presence", "rows"} {
		if v, ok := env[k]; ok && json.Unmarshal(v, &rows) == nil && rows != nil {
			return rows, true
		}
	}
	return nil, false
}

func TestQuotaPresenceAPIPostgres(t *testing.T) {
	_, st := relaneAPIServer(t)
	srv := httptest.NewServer(Server{
		Service:       Service{Store: st},
		Tokens:        Tokens{"writer": "token-w", "reader": "token-r"},
		QuotaAccounts: QuotaAccounts{"writer": {"codex:0123456789abcdef": true}},
		HostGrants:    HostGrants{"writer": {"host-0123456789abcdef": true}},
	}.Handler())
	t.Cleanup(srv.Close)
	call := func(method, path, token, body string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, out
	}
	// An empty table is an empty list, never JSON null: runtug must parse it.
	code, out := call("GET", "/v1/quota/presence", "token-r", "")
	if rows, ok := decodeRuntugPresence(out); code != 200 || !ok || len(rows) != 0 {
		t.Fatalf("empty presence %d %s", code, out)
	}
	seen := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	put := `{"host_id":"host-0123456789abcdef","account_key":"codex:0123456789abcdef","last_seen":"` + seen.Format(time.RFC3339) + `"}`
	if code, out = call("PUT", "/v1/quota/presence", "token-w", put); code != 200 {
		t.Fatalf("put presence %d %s", code, out)
	}
	// A reader without grants may read but not write.
	if code, out = call("PUT", "/v1/quota/presence", "token-r", put); code != 403 {
		t.Fatalf("ungranted put %d %s", code, out)
	}
	stale := `{"host_id":"host-0123456789abcdef","account_key":"codex:0123456789abcdef","last_seen":"` + seen.Add(-time.Hour).Format(time.RFC3339) + `"}`
	code, out = call("PUT", "/v1/quota/presence", "token-w", stale)
	var stored store.QuotaPresence
	if code != 200 || json.Unmarshal(out, &stored) != nil || !stored.LastSeen.Equal(seen) {
		t.Fatalf("stale put %d %s", code, out)
	}
	for _, path := range []string{"/v1/quota/presence", "/v1/quota/presence?account_key=codex:0123456789abcdef", "/v1/quota/presence?host_id=host-0123456789abcdef"} {
		code, out = call("GET", path, "token-r", "")
		rows, ok := decodeRuntugPresence(out)
		if code != 200 || !ok || len(rows) != 1 || rows[0].HostID != "host-0123456789abcdef" || rows[0].AccountKey != "codex:0123456789abcdef" || !rows[0].LastSeen.Equal(seen) {
			t.Fatalf("GET %s: %d %s", path, code, out)
		}
	}
	code, out = call("GET", "/v1/quota/presence?account_key=claude:0123456789abcdef", "token-r", "")
	if rows, ok := decodeRuntugPresence(out); code != 200 || !ok || len(rows) != 0 {
		t.Fatalf("filtered-out presence %d %s", code, out)
	}
}

func TestQuotaObservationHistoryAPIPostgres(t *testing.T) {
	_, st := relaneAPIServer(t)
	ctx := context.Background()
	const key = "codex:fedcba9876543210"
	const holder = "cccccccccccccccccccccccccccccccc"
	if _, err := st.LeaseQuota(ctx, key, "publisher", holder, 120); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	for i, pct := range []float64{10, 20, 30} {
		at := base.Add(time.Duration(i) * time.Hour)
		if _, _, err := st.PutQuota(ctx, key, "publisher", holder, store.QuotaObservation{
			Kind: "auto", MeasuredAt: at,
			Buckets: []store.QuotaBucket{{Window: "5h", UsedPct: pct, Scope: "account"}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(Server{Service: Service{Store: st}, Tokens: Tokens{"svc-panewire": "token-r"}}.Handler())
	t.Cleanup(srv.Close)
	call := func(path, token string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, body
	}
	path := "/v1/quota/accounts/" + key + "/observations?since=" + base.Add(time.Hour).Format(time.RFC3339) + "&until=" + base.Add(2*time.Hour).Format(time.RFC3339)
	status, body := call(path, "token-r")
	var rows []store.QuotaObservation
	if status != http.StatusOK || json.Unmarshal(body, &rows) != nil || len(rows) != 2 || rows[0].Buckets[0].UsedPct != 20 || rows[1].Buckets[0].UsedPct != 30 {
		t.Fatalf("service read %d %s rows=%+v", status, body, rows)
	}
	status, body = call("/v1/quota/accounts/"+key+"/observations?since=2026-10-02T00:00:00Z&until=2026-10-03T00:00:00Z", "token-r")
	if status != http.StatusOK || string(body) != "[]\n" {
		t.Fatalf("empty range %d %s", status, body)
	}
	status, body = call("/v1/quota/accounts/claude:0123456789abcdef/observations?since=2026-10-01T00:00:00Z", "token-r")
	if status != http.StatusNotFound || !strings.Contains(string(body), `"error":"not_found"`) {
		t.Fatalf("unknown account %d %s", status, body)
	}
	if status, _ = call("/v1/quota/accounts/"+key+"/observations?since=2026-10-01T00:00:00Z", ""); status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated read status=%d", status)
	}
}
