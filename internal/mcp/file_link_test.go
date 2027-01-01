package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/clip"
	"github.com/mgh3326/handoffkeep/internal/filelink"
	"github.com/mgh3326/handoffkeep/internal/store"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

func shortLinkServer(t *testing.T, links *filelink.Links) (*gmcp.ClientSession, *memAttachmentDB, *memObjects) {
	t.Helper()
	db, objs, manager := newAttachmentManager(t)
	service := api.Service{Attachments: manager, FileLinks: links}
	return connectTestServer(t, New(service, "mcp-test")), db, objs
}

func attachmentGetURLText(t *testing.T, cs *gmcp.ClientSession, sha string) string {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &gmcp.CallToolParams{Name: "attachment_get_url", Arguments: map[string]any{"sha256": sha}})
	if err != nil {
		t.Fatalf("attachment_get_url: %v", err)
	}
	if res.IsError {
		t.Fatalf("attachment_get_url is an error result: %s", resultText(res))
	}
	return resultText(res)
}

func attachmentGetURLAnswer(t *testing.T, cs *gmcp.ClientSession, sha string) map[string]any {
	t.Helper()
	text := attachmentGetURLText(t, cs, sha)
	var answer map[string]any
	if err := json.Unmarshal([]byte(text), &answer); err != nil {
		t.Fatalf("attachment_get_url returned non-JSON %q: %v", text, err)
	}
	return answer
}

func TestAttachmentGetURLOffKeepsTheStoreLinkAndDescription(t *testing.T) {
	cs, db, objs, _ := newAttachmentTestServer(t)
	sha := storeRow(db, objs, "a.txt", "text/plain", []byte("hello"))
	answer := attachmentGetURLAnswer(t, cs, sha)
	url, _ := answer["url"].(string)
	if !strings.HasPrefix(url, "https://objects.invalid/hk/") || answer["expires_in_seconds"] != float64(600) {
		t.Fatalf("off answer=%v", answer)
	}
	if _, hasNote := answer["note"]; hasNote {
		t.Fatalf("off answer carries the short-link note: %v", answer)
	}
	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	description := ""
	for _, tool := range tools.Tools {
		if tool.Name == "attachment_get_url" {
			description = tool.Description
		}
	}
	if !strings.Contains(description, "Only GET works on the link, not HEAD.") {
		t.Fatalf("off description does not warn about HEAD: %q", description)
	}
	if strings.Contains(description, "server restart") {
		t.Fatalf("off description describes short links: %q", description)
	}
}

func TestAttachmentGetURLOnReturnsAShortLinkAndLogsNoLink(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	links := filelink.New("https://files.example.com", func() time.Time { return now })
	cs, db, objs := shortLinkServer(t, links)
	sha := storeRow(db, objs, "a.txt", "text/plain", []byte("hello"))

	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	answer := attachmentGetURLAnswer(t, cs, sha)
	url, _ := answer["url"].(string)
	if !strings.HasPrefix(url, "https://files.example.com/f/") || len(strings.TrimPrefix(url, "https://files.example.com/f/")) != 16 {
		t.Fatalf("short url=%q in answer %v", url, answer)
	}
	if answer["expires_in_seconds"] != float64(600) {
		t.Fatalf("expires_in_seconds=%v", answer["expires_in_seconds"])
	}
	note, _ := answer["note"].(string)
	for _, want := range []string{"GET", "follow the redirect", "curl -L", "copy it exactly", "server restart", "on a 403 with \"error code: 1010\" use curl -L or send your own User-Agent"} {
		if !strings.Contains(note, want) {
			t.Errorf("note %q omits %q", note, want)
		}
	}
	logText := logs.String()
	if !strings.Contains(logText, "mcp.file_link_created agent=none sha256="+clip.Bytes(sha, 12)) {
		t.Fatalf("creation log missing or mislabeled: %q", logText)
	}
	if strings.Contains(logText, url) || strings.Contains(logText, strings.TrimPrefix(url, "https://files.example.com/f/")) {
		t.Fatalf("creation log leaks the short link: %q", logText)
	}
	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	description := ""
	for _, tool := range tools.Tools {
		if tool.Name == "attachment_get_url" {
			description = tool.Description
		}
	}
	for _, want := range []string{"short /f/ link", "curl -L", "copy it exactly", "server restart"} {
		if !strings.Contains(description, want) {
			t.Errorf("on description omits %q: %q", want, description)
		}
	}
}

func TestAttachmentGetURLFallsBackWhenFullAndShortensAfterExpiry(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	links := filelink.New("https://files.example.com", func() time.Time { return now })
	cs, db, objs := shortLinkServer(t, links)
	for i := range filelink.MaxLive {
		if _, ok, err := links.Create(fmt.Sprintf("%064x", i+1)); err != nil || !ok {
			t.Fatalf("fill link %d: ok=%v err=%v", i+1, ok, err)
		}
	}
	sha := storeRow(db, objs, "a.txt", "text/plain", []byte("hello"))
	answer := attachmentGetURLAnswer(t, cs, sha)
	url, _ := answer["url"].(string)
	if !strings.HasPrefix(url, "https://objects.invalid/hk/") {
		t.Fatalf("full-table fallback url=%q in answer %v", url, answer)
	}
	if _, hasNote := answer["note"]; hasNote {
		t.Fatalf("store fallback carries the short-link note: %v", answer)
	}

	now = now.Add(filelink.TTL)
	answer = attachmentGetURLAnswer(t, cs, sha)
	url, _ = answer["url"].(string)
	if !strings.HasPrefix(url, "https://files.example.com/f/") {
		t.Fatalf("after expiry url=%q in answer %v, want a short link again", url, answer)
	}
}

type ampersandBackend struct {
	*spyBackend
	document store.Document
}

func (b ampersandBackend) GetDocument(context.Context, string) (store.Document, bool, error) {
	return b.document, true, nil
}

func TestToolJSONLeavesAmpersandUnescapedAndParsesToTheSameValue(t *testing.T) {
	const body = `a & b < c > d`
	document := store.Document{Key: "note/ampersand", Kind: "note", Body: body}
	cs := connectTestServer(t, New(ampersandBackend{spyBackend: &spyBackend{}, document: document}, "mcp-test"))
	res, err := cs.CallTool(t.Context(), &gmcp.CallToolParams{Name: "get_document", Arguments: map[string]any{"key": document.Key}})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("get_document is an error result: %s", resultText(res))
	}
	text := resultText(res)
	if strings.Contains(text, `\u0026`) || strings.Contains(text, `\u003c`) || strings.Contains(text, `\u003e`) {
		t.Fatalf("tool text HTML-escapes its value: %q", text)
	}
	var answer struct {
		Document struct {
			Body string `json:"body"`
		} `json:"document"`
	}
	if err := json.Unmarshal([]byte(text), &answer); err != nil {
		t.Fatalf("tool text is not valid JSON: %q: %v", text, err)
	}
	if answer.Document.Body != body {
		t.Fatalf("body=%q, want %q", answer.Document.Body, body)
	}
}
