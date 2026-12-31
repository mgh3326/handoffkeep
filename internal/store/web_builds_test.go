package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/guard"
)

const webTestCommit = "0123456789abcdef0123456789abcdef01234567"

func sampleWebBuild(task int64, game, version, address string) WebBuildInput {
	return WebBuildInput{Game: game, Name: "길 건너기", Version: version, Kind: "trial", Repo: "example-owner/example-game",
		CommitSHA: webTestCommit, TaskID: task, Host: "vercel", Address: address, Changes: "첫 빌드"}
}

func TestWebBuildFieldRules(t *testing.T) {
	size := func(n int64) *int64 { return &n }
	at := func(year int) *time.Time { v := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC); return &v }
	digest := strings.Repeat("a", 64)
	secret := "ghp_" + strings.Repeat("a", 36)
	longAddress := "https://a.example.com/" + strings.Repeat("x", 500-len("https://a.example.com/"))
	for _, tc := range []struct {
		field    string
		accepted []func(*WebBuildInput)
		refused  []func(*WebBuildInput)
	}{
		{"game",
			[]func(*WebBuildInput){func(in *WebBuildInput) { in.Game = "0-road-" + strings.Repeat("a", 33) }},
			[]func(*WebBuildInput){
				func(in *WebBuildInput) { in.Game = "-road" }, func(in *WebBuildInput) { in.Game = "Road" },
				func(in *WebBuildInput) { in.Game = strings.Repeat("a", 41) }, func(in *WebBuildInput) { in.Game = "" }}},
		{"name",
			[]func(*WebBuildInput){func(in *WebBuildInput) { in.Name = strings.Repeat("길", 60) }},
			[]func(*WebBuildInput){
				func(in *WebBuildInput) { in.Name = strings.Repeat("길", 61) }, func(in *WebBuildInput) { in.Name = " " },
				func(in *WebBuildInput) { in.Name = "a\x00" }}},
		{"version",
			[]func(*WebBuildInput){func(in *WebBuildInput) { in.Version = "1.2.3+Build_4-rc" }},
			[]func(*WebBuildInput){
				func(in *WebBuildInput) { in.Version = "1 2" }, func(in *WebBuildInput) { in.Version = strings.Repeat("1", 41) },
				func(in *WebBuildInput) { in.Version = "" }}},
		{"kind",
			[]func(*WebBuildInput){
				func(in *WebBuildInput) { in.Kind = "review" }, func(in *WebBuildInput) { in.Kind = "release_candidate" }},
			[]func(*WebBuildInput){func(in *WebBuildInput) { in.Kind = "release" }}},
		{"repo",
			[]func(*WebBuildInput){func(in *WebBuildInput) { in.Repo = "o.w-n_er/n.a-m_e" }},
			[]func(*WebBuildInput){
				func(in *WebBuildInput) { in.Repo = "name" }, func(in *WebBuildInput) { in.Repo = "a/b/c" },
				func(in *WebBuildInput) { in.Repo = "o/" + strings.Repeat("a", 254) }}},
		{"commit_sha",
			[]func(*WebBuildInput){func(in *WebBuildInput) { in.CommitSHA = strings.Repeat("f", 40) }},
			[]func(*WebBuildInput){
				func(in *WebBuildInput) { in.CommitSHA = "0123456" },
				func(in *WebBuildInput) { in.CommitSHA = strings.Repeat("F", 40) }}},
		{"task_id",
			[]func(*WebBuildInput){func(in *WebBuildInput) { in.TaskID = 1 }},
			[]func(*WebBuildInput){func(in *WebBuildInput) { in.TaskID = 0 }, func(in *WebBuildInput) { in.TaskID = -1 }}},
		{"host",
			[]func(*WebBuildInput){func(in *WebBuildInput) { in.Host = "cloudflare" }},
			[]func(*WebBuildInput){func(in *WebBuildInput) { in.Host = "netlify" }}},
		{"address",
			[]func(*WebBuildInput){
				func(in *WebBuildInput) { in.Address = "" },
				func(in *WebBuildInput) { in.Address = "https://a.example.com:443/p?q=1#f" },
				func(in *WebBuildInput) { in.Address = longAddress },
				// The long random part of a secret link is expected.
				func(in *WebBuildInput) { in.Address = "https://a.example.com/?k=" + secret }},
			[]func(*WebBuildInput){
				func(in *WebBuildInput) { in.Address = "http://a.example.com/" },
				func(in *WebBuildInput) { in.Address = "https://user@a.example.com/" },
				func(in *WebBuildInput) { in.Address = "https://a.example.com:8443/" },
				func(in *WebBuildInput) { in.Address = "https:///p" },
				func(in *WebBuildInput) { in.Address = "https:a.example.com" },
				func(in *WebBuildInput) { in.Address = "a.example.com/p" },
				func(in *WebBuildInput) { in.Address = "https://a.example.com/a b" },
				func(in *WebBuildInput) { in.Address = "https://a.example.com/a\nb" },
				func(in *WebBuildInput) { in.Address = "https://a.example.com/%zz" },
				func(in *WebBuildInput) { in.Address = longAddress + "x" }}},
		{"sha256",
			[]func(*WebBuildInput){func(in *WebBuildInput) { in.SHA256, in.SizeBytes = digest, size(0) }},
			[]func(*WebBuildInput){
				func(in *WebBuildInput) { in.SHA256, in.SizeBytes = "abc", size(1) },
				func(in *WebBuildInput) { in.SizeBytes = size(1) }}},
		{"size_bytes",
			[]func(*WebBuildInput){func(in *WebBuildInput) { in.SHA256, in.SizeBytes = digest, size(1<<40) }},
			[]func(*WebBuildInput){
				func(in *WebBuildInput) { in.SHA256 = digest },
				func(in *WebBuildInput) { in.SHA256, in.SizeBytes = digest, size(-1) }}},
		{"changes",
			[]func(*WebBuildInput){func(in *WebBuildInput) { in.Changes = strings.Repeat("길", 200) }},
			[]func(*WebBuildInput){
				func(in *WebBuildInput) { in.Changes = strings.Repeat("길", 201) }, func(in *WebBuildInput) { in.Changes = "" },
				func(in *WebBuildInput) { in.Changes = "a\nb" }, func(in *WebBuildInput) { in.Changes = "a\u2028b" }}},
		{"expires_at",
			[]func(*WebBuildInput){func(in *WebBuildInput) { in.ExpiresAt = at(9999) }},
			[]func(*WebBuildInput){func(in *WebBuildInput) { in.ExpiresAt = at(10000) }}},
	} {
		for i, change := range tc.accepted {
			in := sampleWebBuild(1, "road", "1.0", "https://a.example.com/x")
			change(&in)
			if _, err := in.check(); err != nil {
				t.Errorf("%s accepted[%d]: %v", tc.field, i, err)
			}
		}
		for i, change := range tc.refused {
			in := sampleWebBuild(1, "road", "1.0", "https://a.example.com/x")
			change(&in)
			_, err := in.check()
			if !errors.Is(err, ErrWebBuildInvalid) || err.Error() != "invalid_web_build: "+tc.field {
				t.Errorf("%s refused[%d]: %v", tc.field, i, err)
			}
		}
	}
	for field, change := range map[string]func(*WebBuildInput){
		"name":    func(in *WebBuildInput) { in.Name = secret },
		"version": func(in *WebBuildInput) { in.Version = secret },
		"repo":    func(in *WebBuildInput) { in.Repo = "example/" + secret },
		"changes": func(in *WebBuildInput) { in.Changes = secret },
	} {
		in := sampleWebBuild(1, "road", "1.0", "")
		change(&in)
		_, err := in.check()
		var refusal *FieldSecretError
		if _, ok := guard.SecretPattern(err); !ok || !errors.As(err, &refusal) || refusal.Field != field {
			t.Errorf("secret %s: %v", field, err)
		}
	}
}

// The refusals before the first statement need no database.
func TestWebBuildRefusalsBeforeStore(t *testing.T) {
	s, ctx, now := new(Store), t.Context(), time.Now()
	if _, err := s.SetWebBuildState(ctx, 1, "review", "tester", now); !errors.Is(err, ErrWebBuildInvalid) {
		t.Errorf("state: %v", err)
	}
	if _, err := s.RenewWebBuild(ctx, 1, WebBuildRenewal{}, "tester", now); !errors.Is(err, ErrWebBuildInvalid) {
		t.Errorf("renew without address: %v", err)
	}
	for _, f := range []WebBuildFilter{{Game: "Road"}, {State: "open"}, {Limit: 101}, {Limit: -1}, {After: -1}} {
		if _, err := s.ListWebBuilds(ctx, f, now); !errors.Is(err, ErrWebBuildInvalid) {
			t.Errorf("list %+v: %v", f, err)
		}
	}
}

func TestWebBuildJSONHasNoAddress(t *testing.T) {
	body, err := json.Marshal(WebBuildResult{Build: WebBuild{Address: "https://marker.example.com/marker?marker", HasAddress: true}})
	if err != nil || strings.Contains(string(body), "marker") || !strings.Contains(string(body), `"has_address":true`) || !strings.Contains(string(body), `"expired":false`) {
		t.Fatalf("%s %v", body, err)
	}
}

func TestWebBuilds(t *testing.T) { exerciseWebBuilds(t, schemaStore(t, "webbuilds")) }

func TestWebBuildsConcurrent(t *testing.T) {
	exerciseWebBuildsConcurrent(t, schemaStore(t, "webbuildsrace"))
}

func webTestTask(t *testing.T, s *Store) int64 {
	t.Helper()
	task, err := s.CreateTask(t.Context(), Task{Lane: "game", Project: projectPtr("handoffkeep"), Title: "web build", Kind: "implement", CreatedBy: "tester"})
	if err != nil {
		t.Fatal(err)
	}
	return task.ID
}

// webAddressRows counts rows in SQL, so a test sees the column and not a read's
// view of it.
func webAddressRows(t *testing.T, s *Store, where string, args ...any) int {
	t.Helper()
	p := &sqlArgs{dialect: s.dialect}
	for _, a := range args {
		where = strings.Replace(where, "?", p.add(a), 1)
	}
	var n int
	if err := s.db().QueryRow(t.Context(), "SELECT COUNT(*) FROM web_builds WHERE "+where, p.args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func exerciseWebBuilds(t *testing.T, s *Store) {
	ctx := t.Context()
	task := webTestTask(t, s)
	now := time.Date(2026, 12, 31, 1, 0, 0, 123456000, time.UTC)
	address := func(n int) string { return fmt.Sprintf("https://build-%d.example.com/play?k=%d", n, n) }
	add := func(in WebBuildInput) WebBuild {
		t.Helper()
		got, err := s.AddWebBuild(ctx, in, "writer", now)
		if err != nil || got.Duplicate {
			t.Fatalf("add %s %s: %+v %v", in.Game, in.Version, got, err)
		}
		return got.Build
	}

	// A chain of three versions of one game; another game starts its own.
	expires := now.Add(time.Hour)
	bytes := int64(12345)
	firstInput := sampleWebBuild(task, "road", "1.0", address(1))
	firstInput.SHA256, firstInput.SizeBytes, firstInput.ExpiresAt = strings.Repeat("a", 64), &bytes, &expires
	first := add(firstInput)
	other := add(sampleWebBuild(task, "tower", "1.0", ""))
	second := add(sampleWebBuild(task, "road", "1.1", address(2)))
	third := add(sampleWebBuild(task, "road", "1.2", address(3)))
	if first.PreviousID != nil || other.PreviousID != nil || second.PreviousID == nil || *second.PreviousID != first.ID ||
		third.PreviousID == nil || *third.PreviousID != second.ID {
		t.Fatalf("chain: %+v %+v %+v %+v", first, other, second, third)
	}
	want := WebBuild{ID: first.ID, Game: "road", Name: "길 건너기", Version: "1.0", Kind: "trial", Repo: "example-owner/example-game",
		CommitSHA: webTestCommit, TaskID: task, Host: "vercel", HasAddress: true, SHA256: strings.Repeat("a", 64), SizeBytes: &bytes,
		CreatedAt: now, ExpiresAt: &expires, State: "first", StateChangedAt: now, Changes: "첫 빌드", CreatedBy: "writer", UpdatedBy: "writer"}
	if !reflect.DeepEqual(first, want) || other.HasAddress || other.ExpiresAt != nil || other.SizeBytes != nil || other.SHA256 != "" {
		t.Fatalf("row: %+v, other %+v", first, other)
	}

	// A duplicate is the first row, untouched, even after its expiry passed.
	repeat, err := s.AddWebBuild(ctx, firstInput, "someone-else", now.Add(2*time.Hour))
	if err != nil || !repeat.Duplicate || repeat.Build.ID != first.ID || repeat.Build.UpdatedBy != "writer" || !repeat.Build.Expired {
		t.Fatalf("duplicate: %+v %v", repeat, err)
	}
	later, size := expires.Add(time.Hour), bytes+1
	for field, change := range map[string]func(*WebBuildInput){
		"name":    func(in *WebBuildInput) { in.Name = "다른 이름" },
		"kind":    func(in *WebBuildInput) { in.Kind = "review" },
		"repo":    func(in *WebBuildInput) { in.Repo = "example-owner/other" },
		"commit":  func(in *WebBuildInput) { in.CommitSHA = strings.Repeat("b", 40) },
		"task":    func(in *WebBuildInput) { in.TaskID = webTestTask(t, s) },
		"host":    func(in *WebBuildInput) { in.Host = "cloudflare" },
		"address": func(in *WebBuildInput) { in.Address = address(9) },
		"bare":    func(in *WebBuildInput) { in.Address = "" },
		"sha256":  func(in *WebBuildInput) { in.SHA256 = strings.Repeat("b", 64) },
		"size":    func(in *WebBuildInput) { in.SizeBytes = &size },
		"nobytes": func(in *WebBuildInput) { in.SHA256, in.SizeBytes = "", nil },
		"expires": func(in *WebBuildInput) { in.ExpiresAt = &later },
		"noexp":   func(in *WebBuildInput) { in.ExpiresAt = nil },
		"changes": func(in *WebBuildInput) { in.Changes = "다른 설명" },
	} {
		in := firstInput
		change(&in)
		if _, err := s.AddWebBuild(ctx, in, "writer", now); !errors.Is(err, ErrWebBuildConflict) {
			t.Errorf("conflict on %s: %v", field, err)
		}
	}

	// One address, one row that is not down, across games.
	if _, err := s.AddWebBuild(ctx, sampleWebBuild(task, "tower", "2.0", address(1)), "writer", now); !errors.Is(err, ErrWebBuildAddressInUse) {
		t.Fatalf("address in use: %v", err)
	}
	// Refusals that need the store: a task that does not exist, an expiry that
	// is not after the row's creation.
	if _, err := s.AddWebBuild(ctx, sampleWebBuild(999999999, "tower", "2.0", ""), "writer", now); !errors.Is(err, ErrWebBuildInvalid) || !strings.HasSuffix(err.Error(), "task_id") {
		t.Fatalf("missing task: %v", err)
	}
	past := sampleWebBuild(task, "tower", "2.0", "")
	past.ExpiresAt = &now
	if _, err := s.AddWebBuild(ctx, past, "writer", now); !errors.Is(err, ErrWebBuildInvalid) || !strings.HasSuffix(err.Error(), "expires_at") {
		t.Fatalf("expiry at creation: %v", err)
	}
	if _, err := s.AddWebBuild(ctx, sampleWebBuild(task, "tower", "2.0", ""), " ", now); !errors.Is(err, ErrWebBuildInvalid) {
		t.Fatalf("no writer: %v", err)
	}
	if n := webAddressRows(t, s, "1=1"); n != 4 {
		t.Fatalf("refusals wrote rows: %d", n)
	}

	// Expired is computed on read; the state column does not move.
	for _, tc := range []struct {
		at      time.Time
		expired bool
	}{{now, false}, {expires, false}, {expires.Add(time.Microsecond), true}} {
		got, err := s.GetWebBuild(ctx, first.ID, tc.at)
		if err != nil || got.Expired != tc.expired || got.State != "first" {
			t.Fatalf("expired at %v: %+v %v", tc.at, got, err)
		}
	}
	if n := webAddressRows(t, s, "id=? AND state='first'", first.ID); n != 1 {
		t.Fatal("expiry changed the state column")
	}

	// Only the one read hands out the address.
	got, err := s.GetWebBuild(ctx, first.ID, now)
	if err != nil || got.Address != "" || !got.HasAddress {
		t.Fatalf("get: %+v %v", got, err)
	}
	secretRead, err := s.WebBuildWithAddress(ctx, first.ID, now)
	if err != nil || secretRead.Address != address(1) || !secretRead.HasAddress {
		t.Fatalf("with address: %v %v", secretRead.HasAddress, err)
	}

	// Renew.
	renewed, err := s.RenewWebBuild(ctx, first.ID, WebBuildRenewal{Address: address(4)}, "renewer", now.Add(time.Minute))
	if err != nil || renewed.ExpiresAt != nil || renewed.Expired || !renewed.HasAddress || renewed.UpdatedBy != "renewer" ||
		renewed.CreatedBy != "writer" || renewed.State != "first" || !renewed.StateChangedAt.Equal(now) {
		t.Fatalf("renew: %+v %v", renewed, err)
	}
	if read, err := s.WebBuildWithAddress(ctx, first.ID, now); err != nil || read.Address != address(4) {
		t.Fatalf("renewed address: %v", err)
	}
	// Its own address again, with a new expiry.
	renewed, err = s.RenewWebBuild(ctx, first.ID, WebBuildRenewal{Address: address(4), ExpiresAt: &later}, "renewer", now)
	if err != nil || renewed.ExpiresAt == nil || !renewed.ExpiresAt.Equal(later) {
		t.Fatalf("renew same address: %+v %v", renewed, err)
	}
	if _, err := s.RenewWebBuild(ctx, first.ID, WebBuildRenewal{Address: address(2)}, "renewer", now); !errors.Is(err, ErrWebBuildAddressInUse) {
		t.Fatalf("renew to a held address: %v", err)
	}
	if _, err := s.RenewWebBuild(ctx, first.ID, WebBuildRenewal{Address: address(5), ExpiresAt: &now}, "renewer", now.Add(time.Hour)); !errors.Is(err, ErrWebBuildInvalid) {
		t.Fatalf("renew with expiry at creation: %v", err)
	}
	// The old address is free once no row holds it.
	add(sampleWebBuild(task, "tower", "2.0", address(1)))

	// Every state change, then down.
	clock := now
	for _, state := range []string{"agent_review", "fixing", "your_turn", "done", "first", "done", "fixing", "agent_review", "your_turn"} {
		clock = clock.Add(time.Second)
		got, err := s.SetWebBuildState(ctx, second.ID, state, "mover", clock)
		if err != nil || got.State != state || !got.StateChangedAt.Equal(clock) || got.UpdatedBy != "mover" || !got.HasAddress {
			t.Fatalf("to %s: %+v %v", state, got, err)
		}
		same, err := s.SetWebBuildState(ctx, second.ID, state, "other", clock.Add(time.Hour))
		if err != nil || !same.StateChangedAt.Equal(clock) || same.UpdatedBy != "mover" {
			t.Fatalf("%s again: %+v %v", state, same, err)
		}
	}
	for _, from := range []WebBuild{second, other} {
		down, err := s.SetWebBuildState(ctx, from.ID, "down", "mover", clock)
		if err != nil || down.State != "down" || down.HasAddress || !down.StateChangedAt.Equal(clock) {
			t.Fatalf("down: %+v %v", down, err)
		}
	}
	if n := webAddressRows(t, s, "id=? AND address IS NULL", second.ID); n != 1 {
		t.Fatal("a down row kept its address")
	}
	if read, err := s.WebBuildWithAddress(ctx, second.ID, now); err != nil || read.Address != "" || read.HasAddress {
		t.Fatalf("down address: %v %v", read.HasAddress, err)
	}
	for _, state := range []string{"first", "agent_review", "fixing", "your_turn", "done"} {
		if _, err := s.SetWebBuildState(ctx, second.ID, state, "mover", clock); !errors.Is(err, ErrWebBuildDown) {
			t.Fatalf("down to %s: %v", state, err)
		}
	}
	if again, err := s.SetWebBuildState(ctx, second.ID, "down", "other", clock.Add(time.Hour)); err != nil || again.UpdatedBy != "mover" {
		t.Fatalf("down again: %+v %v", again, err)
	}
	if _, err := s.RenewWebBuild(ctx, second.ID, WebBuildRenewal{Address: address(6)}, "renewer", now); !errors.Is(err, ErrWebBuildDown) {
		t.Fatalf("renew down: %v", err)
	}
	// The address a down row held is free.
	fourth := add(sampleWebBuild(task, "road", "1.3", address(2)))
	if fourth.PreviousID == nil || *fourth.PreviousID != third.ID {
		t.Fatalf("previous after down: %+v", fourth)
	}

	// Unknown ids.
	const unknown = 999999999
	_, getErr := s.GetWebBuild(ctx, unknown, now)
	_, stateErr := s.SetWebBuildState(ctx, unknown, "done", "mover", now)
	_, renewErr := s.RenewWebBuild(ctx, unknown, WebBuildRenewal{Address: address(7)}, "renewer", now)
	_, readErr := s.WebBuildWithAddress(ctx, unknown, now)
	for i, err := range []error{getErr, stateErr, renewErr, readErr} {
		if !errors.Is(err, ErrWebBuildNotFound) {
			t.Errorf("unknown %d: %v", i, err)
		}
	}

	exerciseWebBuildList(t, s, task, now)
}

func exerciseWebBuildList(t *testing.T, s *Store, task int64, now time.Time) {
	ctx := t.Context()
	ids := func(builds []WebBuild) []int64 {
		out := []int64{}
		for _, b := range builds {
			if b.Address != "" {
				t.Fatal("list returned an address")
			}
			out = append(out, b.ID)
		}
		return out
	}
	list := func(f WebBuildFilter) WebBuildPage {
		t.Helper()
		page, err := s.ListWebBuilds(ctx, f, now)
		if err != nil {
			t.Fatalf("%+v: %v", f, err)
		}
		return page
	}
	for i := range 3 {
		if _, err := s.AddWebBuild(ctx, sampleWebBuild(task, "maze", fmt.Sprintf("0.%d", i), ""), "writer", now); err != nil {
			t.Fatal(err)
		}
	}
	all := ids(list(WebBuildFilter{Limit: 100}).Builds)
	sorted := slices.Clone(all)
	slices.Sort(sorted)
	slices.Reverse(sorted)
	if len(all) < 8 || !slices.Equal(all, sorted) {
		t.Fatalf("not newest first: %v", all)
	}
	// Pages over more rows than the limit miss and repeat none, also when the
	// last page is exactly full.
	for _, limit := range []int{1, 3, len(all), len(all) - 1} {
		var paged []int64
		var after int64
		for pages := 0; ; pages++ {
			if pages > len(all) {
				t.Fatal("paging does not end")
			}
			page := list(WebBuildFilter{Limit: limit, After: after})
			paged = append(paged, ids(page.Builds)...)
			if page.NextAfter == nil {
				break
			}
			after = *page.NextAfter
		}
		if !slices.Equal(paged, all) {
			t.Fatalf("limit %d: %v, want %v", limit, paged, all)
		}
	}
	latest := list(WebBuildFilter{Latest: true}).Builds
	games := map[string]string{}
	for _, b := range latest {
		if _, twice := games[b.Game]; twice {
			t.Fatalf("two rows of %s: %v", b.Game, ids(latest))
		}
		games[b.Game] = b.Version
	}
	if !reflect.DeepEqual(games, map[string]string{"maze": "0.2", "road": "1.3", "tower": "2.0"}) {
		t.Fatalf("latest: %v", games)
	}
	versions := func(f WebBuildFilter) []string {
		var out []string
		for _, b := range list(f).Builds {
			out = append(out, b.Game+" "+b.Version)
		}
		return out
	}
	// road 1.1 and tower 1.0 are down; neither is its game's newest.
	for _, tc := range []struct {
		filter WebBuildFilter
		want   []string
	}{
		{WebBuildFilter{Game: "road"}, []string{"road 1.3", "road 1.2", "road 1.1", "road 1.0"}},
		{WebBuildFilter{State: "down"}, []string{"road 1.1", "tower 1.0"}},
		{WebBuildFilter{Game: "road", State: "down"}, []string{"road 1.1"}},
		{WebBuildFilter{Game: "road", State: "first", Limit: 2}, []string{"road 1.3", "road 1.2"}},
		{WebBuildFilter{Game: "road", Latest: true}, []string{"road 1.3"}},
		{WebBuildFilter{State: "down", Latest: true}, nil},
		{WebBuildFilter{Game: "road", State: "first", Latest: true}, []string{"road 1.3"}},
		{WebBuildFilter{Game: "unknown"}, nil},
	} {
		if got := versions(tc.filter); !slices.Equal(got, tc.want) {
			t.Errorf("%+v: %v, want %v", tc.filter, got, tc.want)
		}
	}
	page := list(WebBuildFilter{Latest: true, Limit: 2})
	if page.NextAfter == nil || len(list(WebBuildFilter{Latest: true, Limit: 2, After: *page.NextAfter}).Builds) != 1 {
		t.Fatalf("latest paging: %+v", page)
	}
}

func exerciseWebBuildsConcurrent(t *testing.T, s *Store) {
	ctx := t.Context()
	task := webTestTask(t, s)
	now := time.Now().UTC()
	const rounds = 10
	// together starts both adds at once and returns their errors.
	together := func(a, b WebBuildInput) [2]error {
		start, done := make(chan struct{}), make(chan struct{})
		var errs [2]error
		for i, in := range []WebBuildInput{a, b} {
			go func() {
				<-start
				_, errs[i] = s.AddWebBuild(ctx, in, "writer", now)
				done <- struct{}{}
			}()
		}
		close(start)
		<-done
		<-done
		return errs
	}
	for i := range rounds {
		errs := together(sampleWebBuild(task, "chain", fmt.Sprintf("%d.a", i), ""), sampleWebBuild(task, "chain", fmt.Sprintf("%d.b", i), ""))
		if errs[0] != nil || errs[1] != nil {
			t.Fatalf("round %d: %v", i, errs)
		}
	}
	page, err := s.ListWebBuilds(ctx, WebBuildFilter{Game: "chain", Limit: 100}, now)
	if err != nil || len(page.Builds) != 2*rounds {
		t.Fatalf("%d rows %v", len(page.Builds), err)
	}
	// Newest first: each row names the next one, so no two share a previous_id.
	for i, b := range page.Builds {
		if i == len(page.Builds)-1 {
			if b.PreviousID != nil {
				t.Fatalf("oldest row: %+v", b)
			}
		} else if b.PreviousID == nil || *b.PreviousID != page.Builds[i+1].ID {
			t.Fatalf("row %d is off the chain: %+v after %d", i, b, page.Builds[i+1].ID)
		}
	}
	for i := range rounds {
		address := fmt.Sprintf("https://race-%d.example.com/", i)
		errs := together(sampleWebBuild(task, "left", fmt.Sprint(i), address), sampleWebBuild(task, "right", fmt.Sprint(i), address))
		refused := 0
		for _, err := range errs {
			if errors.Is(err, ErrWebBuildAddressInUse) {
				refused++
			} else if err != nil {
				t.Fatalf("round %d: %v", i, err)
			}
		}
		if refused != 1 || webAddressRows(t, s, "address=?", address) != 1 {
			t.Fatalf("round %d: %d refused, %v", i, refused, errs)
		}
	}
}
