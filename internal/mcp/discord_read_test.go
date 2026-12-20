package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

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

func TestDiscordReadMessagesAllowlistPagingAndRedaction(t *testing.T) {
	secret := "token-never-return-this"
	var methods atomic.Int32
	var gotQuery url.Values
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
		gotQuery = r.URL.Query()
		messages := make([]string, 100)
		for i := range messages {
			messages[i] = fmt.Sprintf(`{"id":"%d","author":{"username":"person","bot":false},"timestamp":"2026-12-21T00:00:00Z","content":"%s","attachments":[{"filename":"x.txt","size":3,"content_type":"text/plain","url":"https://secret.invalid"}],"message_reference":{"message_id":"9"}}`, 900-i, strings.Repeat("x", 4001))
		}
		_, _ = w.Write([]byte("[" + strings.Join(messages, ",") + "]"))
	}))
	defer srv.Close()
	cfg := DiscordReadConfig{Token: secret, Channels: []string{"123"}, BaseURL: srv.URL}
	ch := callDiscordTool(t, cfg, "discord_read_channel", map[string]any{"channel_id": "999"})
	if ch["error"] != "discord_channel_not_allowed" {
		t.Fatalf("deny=%#v", ch)
	}
	out := callDiscordTool(t, cfg, "discord_read_channel", map[string]any{"channel_id": "123", "limit": 1000, "before": "789", "after": "456"})
	if out["reference_data"] != true || out["notice"] != discordReadNotice || out["error"] != "<nil>" && out["error"] != nil {
		t.Fatalf("response=%#v", out)
	}
	if gotQuery.Get("limit") != "100" || gotQuery.Get("before") != "789" || gotQuery.Get("after") != "456" {
		t.Fatalf("query=%v", gotQuery)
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
	if strings.Contains(string(b), secret) {
		t.Fatalf("token in response")
	}
	if methods.Load() != 1 {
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
			_, _ = w.Write([]byte(`{"parent_id":"321"}`))
		}
	}))
	defer srv.Close()
	cfg := DiscordReadConfig{Token: "secret", Channels: []string{"321"}, BaseURL: srv.URL}
	out := callDiscordTool(t, cfg, "discord_read_thread", map[string]any{"thread_id": "654"})
	if out["error"] != nil || out["reference_data"] != true || requests.Load() != 2 {
		t.Fatalf("out=%#v requests=%d", out, requests.Load())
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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "failure "+secret, http.StatusInternalServerError)
	}))
	defer srv.Close()
	out := callDiscordTool(t, DiscordReadConfig{Token: secret, Channels: []string{"123"}, BaseURL: srv.URL}, "discord_read_channel", map[string]any{"channel_id": "123"})
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), secret) || out["error"] != "discord_unavailable" {
		t.Fatalf("response=%s", b)
	}
}
