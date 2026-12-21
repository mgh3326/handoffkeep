package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

func callDiscordTool(t *testing.T, cfg DiscordReadConfig, name string, args map[string]any) map[string]any {
	t.Helper()
	a, b := gmcp.NewInMemoryTransports()
	ss, err := New(&spyBackend{}, "test", cfg).Connect(t.Context(), a, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := gmcp.NewClient(&gmcp.Implementation{Name: "test", Version: "v0"}, nil).Connect(t.Context(), b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	r, err := cs.CallTool(t.Context(), &gmcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Content) != 1 {
		t.Fatalf("content=%#v", r.Content)
	}
	text, ok := r.Content[0].(*gmcp.TextContent)
	if !ok {
		t.Fatalf("content=%T", r.Content[0])
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text.Text), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDiscordReadEmptyAllowlistDeniesEveryToolWithoutRequest(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1) }))
	defer srv.Close()
	cfg := DiscordReadConfig{Token: "never-return-this-token", BaseURL: srv.URL}
	for _, tc := range []struct {
		name string
		args map[string]any
	}{{"discord_list_channels", nil}, {"discord_read_channel", map[string]any{"channel_id": "123"}}, {"discord_read_thread", map[string]any{"thread_id": "123"}}} {
		out := callDiscordTool(t, cfg, tc.name, tc.args)
		if out["error"] != "discord_channel_not_allowed" || out["reference_data"] != true || out["notice"] != discordReadNotice {
			t.Fatalf("%s: %#v", tc.name, out)
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("requests=%d", requests.Load())
	}
}

func TestDiscordListChannelsReturnsOnlyConfiguredChannelMetadata(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		_, _ = w.Write([]byte(`{"id":"123","name":"general","type":0,"guild_id":"456"}`))
	}))
	defer srv.Close()
	out := callDiscordTool(t, DiscordReadConfig{Token: "private", Channels: []string{"123"}, BaseURL: srv.URL}, "discord_list_channels", nil)
	channels := out["channels"].([]any)
	if len(channels) != 1 || len(paths) != 1 || paths[0] != "/channels/123" {
		t.Fatalf("channels=%#v paths=%v", channels, paths)
	}
	ch := channels[0].(map[string]any)
	if ch["id"] != "123" || ch["name"] != "general" || ch["type"] != float64(0) || ch["guild_id"] != "456" {
		t.Fatalf("channel=%#v", ch)
	}
}

func TestDiscordReadMessagesAllowlistPagingAndRedaction(t *testing.T) {
	secret := "token-never-return-this"
	var methods atomic.Int32
	var gotQueries []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods.Add(1)
		if r.Method != http.MethodGet {
			t.Errorf("method=%s", r.Method)
		}
		if r.Header.Get("Authorization") != "Bot "+secret {
			t.Errorf("authorization header missing")
		}
		if r.URL.Path == "/channels/123" {
			_, _ = w.Write([]byte(`{"id":"123","name":"general","type":0,"guild_id":"456"}`))
			return
		}
		gotQueries = append(gotQueries, r.URL.Query())
		messages := make([]string, 100)
		for i := range messages {
			messages[i] = fmt.Sprintf(`{"id":"%d","author":{"username":"person","bot":false},"timestamp":"2026-12-21T00:00:00Z","content":"%s%s","attachments":[{"filename":"%s.txt","size":3,"content_type":"text/plain","url":"https://secret.invalid"}],"message_reference":{"message_id":"9"}}`, 900-i, secret, strings.Repeat("x", 4001), secret)
		}
		_, _ = w.Write([]byte("[" + strings.Join(messages, ",") + "]"))
	}))
	defer srv.Close()
	cfg := DiscordReadConfig{Token: secret, Channels: []string{"123"}, BaseURL: srv.URL}
	ch := callDiscordTool(t, cfg, "discord_read_channel", map[string]any{"channel_id": "999"})
	if ch["error"] != "discord_channel_not_allowed" {
		t.Fatalf("deny=%#v", ch)
	}
	both := callDiscordTool(t, cfg, "discord_read_channel", map[string]any{"channel_id": "123", "before": "789", "after": "456"})
	if both["error"] != "discord_invalid_cursor" || methods.Load() != 0 {
		t.Fatalf("both cursors=%#v requests=%d", both, methods.Load())
	}
	out := callDiscordTool(t, cfg, "discord_read_channel", map[string]any{"channel_id": "123", "limit": 1000, "before": "789"})
	if out["reference_data"] != true || out["notice"] != discordReadNotice || out["error"] != "<nil>" && out["error"] != nil {
		t.Fatalf("response=%#v", out)
	}
	if len(gotQueries) != 1 || gotQueries[0].Get("limit") != "100" || gotQueries[0].Get("before") != "789" || gotQueries[0].Get("after") != "" {
		t.Fatalf("queries=%v", gotQueries)
	}
	after := callDiscordTool(t, cfg, "discord_read_channel", map[string]any{"channel_id": "123", "after": "456"})
	if after["error"] != nil || len(gotQueries) != 2 || gotQueries[1].Get("after") != "456" || gotQueries[1].Get("before") != "" {
		t.Fatalf("after response=%#v queries=%v", after, gotQueries)
	}
	msgs := out["messages"].([]any)
	if len(msgs) == 0 {
		t.Fatalf("messages=%d", len(msgs))
	}
	if out["next_before"] != msgs[len(msgs)-1].(map[string]any)["id"] || out["truncated"] != true {
		t.Fatalf("paging and truncation=%#v", out)
	}
	encoded, _ := json.Marshal(out)
	if len(encoded) > 256<<10 {
		t.Fatalf("response is %d bytes", len(encoded))
	}
	m := msgs[0].(map[string]any)
	if len(m["content"].(string)) != 4000 || m["truncated"] != true {
		t.Fatalf("content shape=%#v", m)
	}
	att := m["attachments"].([]any)[0].(map[string]any)
	if _, ok := att["url"]; ok {
		t.Fatalf("attachment includes URL: %#v", att)
	}
	if m["referenced_message_id"] != "9" || m["channel_id"] != "123" {
		t.Fatalf("message=%#v", m)
	}
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), secret) || !strings.Contains(string(b), "[REDACTED]") {
		t.Fatalf("token in response")
	}
	if methods.Load() != 2 {
		t.Fatalf("requests=%d", methods.Load())
	}
}

func TestDiscordReadThreadChecksAllowlistedParent(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if strings.HasSuffix(r.URL.Path, "/messages") {
			_, _ = w.Write([]byte("[]"))
		} else {
			_, _ = w.Write([]byte(`{"parent_id":"321","type":11}`))
		}
	}))
	defer srv.Close()
	cfg := DiscordReadConfig{Token: "secret", Channels: []string{"321"}, BaseURL: srv.URL}
	out := callDiscordTool(t, cfg, "discord_read_thread", map[string]any{"thread_id": "654"})
	if out["error"] != nil || out["reference_data"] != true || requests.Load() != 2 {
		t.Fatalf("out=%#v requests=%d", out, requests.Load())
	}
}

func TestDiscordReadThreadRejectsUnallowlistedParents(t *testing.T) {
	for _, threadType := range []int{10, 11, 12} {
		t.Run(fmt.Sprintf("thread_type_%d", threadType), func(t *testing.T) {
			var messageRequests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/messages") {
					messageRequests.Add(1)
					_, _ = w.Write([]byte("[]"))
					return
				}
				_, _ = fmt.Fprintf(w, `{"parent_id":"999","type":%d}`, threadType)
			}))
			defer srv.Close()
			out := callDiscordTool(t, DiscordReadConfig{Token: "private", Channels: []string{"321"}, BaseURL: srv.URL}, "discord_read_thread", map[string]any{"thread_id": "654"})
			if out["error"] != "discord_channel_not_allowed" || messageRequests.Load() != 0 {
				t.Fatalf("out=%#v message_requests=%d", out, messageRequests.Load())
			}
		})
	}
	var messageRequests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/messages") {
			messageRequests.Add(1)
			_, _ = w.Write([]byte("[]"))
			return
		}
		_, _ = w.Write([]byte(`{"parent_id":"999","type":4}`))
	}))
	defer srv.Close()
	out := callDiscordTool(t, DiscordReadConfig{Token: "private", Channels: []string{"321"}, BaseURL: srv.URL}, "discord_read_thread", map[string]any{"thread_id": "654"})
	if out["error"] != "discord_channel_not_allowed" || messageRequests.Load() != 0 {
		t.Fatalf("category out=%#v message_requests=%d", out, messageRequests.Load())
	}
}

func TestDiscordReadAfterCursorContinuesPastOutputCap(t *testing.T) {
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := 100
		if after := r.URL.Query().Get("after"); after != "" {
			_, _ = fmt.Sscanf(after, "%d", &start)
			start++
		}
		queries = append(queries, r.URL.Query().Get("after"))
		messages := make([]string, 0, 100)
		for id := start; id < start+100; id++ {
			messages = append(messages, fmt.Sprintf(`{"id":"%d","content":"%s"}`, id, strings.Repeat("x", 4000)))
		}
		_, _ = fmt.Fprintf(w, "[%s]", strings.Join(messages, ","))
	}))
	defer srv.Close()
	cfg := DiscordReadConfig{Token: "private", Channels: []string{"123"}, BaseURL: srv.URL}
	first := callDiscordTool(t, cfg, "discord_read_channel", map[string]any{"channel_id": "123", "after": "99"})
	if _, hasNextBefore := first["next_before"]; first["truncated"] != true || hasNextBefore {
		t.Fatalf("first page=%#v", first)
	}
	firstMessages := first["messages"].([]any)
	if len(firstMessages) == 0 {
		t.Fatal("first page returned no messages")
	}
	cursor := first["next_after"]
	newest := firstMessages[len(firstMessages)-1].(map[string]any)["id"]
	if cursor != newest {
		t.Fatalf("next_after=%v newest=%v", cursor, newest)
	}
	second := callDiscordTool(t, cfg, "discord_read_channel", map[string]any{"channel_id": "123", "after": cursor})
	secondMessages := second["messages"].([]any)
	if len(secondMessages) == 0 {
		t.Fatalf("second page returned no messages: %#v", second)
	}
	firstNewest, _ := strconv.Atoi(newest.(string))
	secondOldest, _ := strconv.Atoi(secondMessages[0].(map[string]any)["id"].(string))
	_, hasNextBefore := second["next_before"]
	if second["error"] != nil || hasNextBefore || secondOldest != firstNewest+1 || len(queries) != 2 || queries[1] != cursor {
		t.Fatalf("second page=%#v queries=%v", second, queries)
	}
}

func TestDiscordReadForbiddenAndMissingAreSameRefusal(t *testing.T) {
	var status int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
	defer srv.Close()
	cfg := DiscordReadConfig{Token: "private", Channels: []string{"123"}, BaseURL: srv.URL}
	status = http.StatusForbidden
	forbidden := callDiscordTool(t, cfg, "discord_read_channel", map[string]any{"channel_id": "123"})
	status = http.StatusNotFound
	notFound := callDiscordTool(t, cfg, "discord_read_channel", map[string]any{"channel_id": "123"})
	if forbidden["error"] != "discord_channel_not_allowed" || notFound["error"] != forbidden["error"] || forbidden["detail"] != nil || notFound["detail"] != nil {
		t.Fatalf("403=%#v 404=%#v", forbidden, notFound)
	}
}

func TestDiscordReadDefaultClientHasTimeout(t *testing.T) {
	client := defaultDiscordReadHTTPClient()
	if client.Timeout != 10*time.Second {
		t.Fatalf("timeout=%v", client.Timeout)
	}
}

func TestDiscordReadThreadDoesNotInheritFromCategory(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"parent_id":"321","type":0}`))
	}))
	defer srv.Close()
	out := callDiscordTool(t, DiscordReadConfig{Token: "private", Channels: []string{"321"}, BaseURL: srv.URL}, "discord_read_thread", map[string]any{"thread_id": "654"})
	if out["error"] != "discord_channel_not_allowed" || requests.Load() != 1 {
		t.Fatalf("out=%#v requests=%d", out, requests.Load())
	}
}

func TestDecodeDiscordMessagesKeepsCompleteItemsAtInputCap(t *testing.T) {
	body := `[{"id":"1","content":"kept"},{"id":"2","content":"` + strings.Repeat("x", discordReadMessagesMaxBytes) + `"}]`
	messages, truncated, err := decodeDiscordReadMessages([]byte(body[:discordReadMessagesMaxBytes]), true)
	if err != nil || !truncated || len(messages) != 1 || messages[0].ID != "1" {
		t.Fatalf("messages=%d truncated=%v err=%v", len(messages), truncated, err)
	}
}

func TestTruncateDiscordMessageAtUTF8Boundary(t *testing.T) {
	content := strings.Repeat("a", 3999) + "🎯tail"
	got := truncateUTF8(content, 4000)
	if len(got) != 3999 || !json.Valid([]byte(`"`+got+`"`)) {
		t.Fatalf("length=%d valid=%v", len(got), json.Valid([]byte(`"`+got+`"`)))
	}
}

func TestDiscordReadRateLimitRetryAndRefusal(t *testing.T) {
	for _, tc := range []struct {
		retry string
		want  string
		count int32
	}{{"1", "", 2}, {"30", "discord_rate_limited", 1}} {
		t.Run(tc.retry, func(t *testing.T) {
			var n atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if n.Add(1) == 1 {
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = fmt.Fprintf(w, `{"retry_after":%s}`, tc.retry)
					return
				}
				_, _ = w.Write([]byte(`[]`))
			}))
			defer srv.Close()
			cfg := DiscordReadConfig{Token: "private-token", Channels: []string{"123"}, BaseURL: srv.URL}
			out := callDiscordTool(t, cfg, "discord_read_channel", map[string]any{"channel_id": "123"})
			if (tc.want == "" && out["error"] != nil) || (tc.want != "" && out["error"] != tc.want) {
				t.Fatalf("out=%#v", out)
			}
			if n.Load() != tc.count {
				t.Fatalf("requests=%d", n.Load())
			}
		})
	}
}

func TestDiscordReadErrorsDoNotEchoToken(t *testing.T) {
	secret := "super-secret-discord-token"
	var logs bytes.Buffer
	oldWriter := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(oldWriter)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "failure "+secret, http.StatusInternalServerError)
	}))
	defer srv.Close()
	out := callDiscordTool(t, DiscordReadConfig{Token: secret, Channels: []string{"123"}, BaseURL: srv.URL}, "discord_read_channel", map[string]any{"channel_id": "123"})
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), secret) || strings.Contains(logs.String(), secret) || out["error"] != "discord_unavailable" {
		t.Fatalf("response=%s", b)
	}
}
