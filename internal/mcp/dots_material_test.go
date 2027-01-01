package mcp

import (
	"context"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/store"
)

type heldSizes map[string]int64

func (h heldSizes) ObjectSizes(context.Context, []string) (map[string]int64, error) { return h, nil }

// Acceptance 4 of hk 12437: agent_inbox shows an accepted request's work, its
// attachments on the request itself, and the Korean lines at the top of the
// body; the work stays on the task when the request moves.
func TestAgentInboxShowsRequestWork(t *testing.T) {
	st, _ := newOperatorStoreWithPool(t)
	ctx := context.Background()
	sha := strings.Repeat("a", 64)
	if _, _, err := st.PutAttachment(ctx, store.Attachment{SHA256: sha, SizeBytes: 4, MIME: "image/png", OriginalName: "screen.png", CreatedBy: "caller", RefKind: "none", ObjectLocation: "test"}, 1<<40, 1<<40); err != nil {
		t.Fatal(err)
	}
	task, err := st.CreateDotsRequest(ctx, "caller", store.DotsRequestInput{
		Title: "Opinion", Body: "Which reads better?", TargetService: store.MCPServiceDots,
		Work: "opinion", Attachments: []string{sha}, ScreenCommit: "9f14c82", ScreenDate: "2027-01-01",
		Keep: "색", MayChange: "배치", Address: "https://example.test/build", Needs: []string{"operator", "mac"},
		Files: heldSizes{sha: 4},
	})
	if err != nil {
		t.Fatal(err)
	}
	access := newAccessFixture(t)
	srv := httptest.NewServer(HTTPHandler(api.Service{Store: st}, nil, access.verifier, access.services))
	t.Cleanup(srv.Close)
	session := connectMCP(t, srv.URL, map[string]string{
		"Cf-Access-Jwt-Assertion": access.token(t, jwt.MapClaims{"email": access.email}),
	})
	type inbox struct {
		Requests []struct {
			Task        store.Task         `json:"task"`
			Body        string             `json:"body"`
			Work        *store.RequestWork `json:"work"`
			Attachments []attachmentView   `json:"attachments"`
		} `json:"requests"`
	}
	want := &store.RequestWork{
		Kind: "opinion", Attachments: []string{sha}, ScreenCommit: "9f14c82", ScreenDate: "2027-01-01",
		Keep: "색", MayChange: "배치", Address: "https://example.test/build", Needs: []string{"mac", "operator"},
	}
	lines := "[작업 종류] 의견 (opinion)\n" +
		"[첨부] " + sha + "\n" +
		"[화면] 커밋 9f14c82, 날짜 2027-01-01\n" +
		"[고정할 것] 색\n" +
		"[바꿔도 되는 것] 배치\n" +
		"[시험 주소] https://example.test/build\n" +
		"[필요한 것] Mac, 운영자\n" +
		"Which reads better?"
	check := func(stage string) {
		t.Helper()
		out := callTool[inbox](t, session, "agent_inbox", map[string]any{})
		if len(out.Requests) != 1 || out.Requests[0].Task.ID != task.ID {
			t.Fatalf("%s: requests=%+v", stage, out.Requests)
		}
		got := out.Requests[0]
		if !reflect.DeepEqual(got.Work, want) || got.Body != lines {
			t.Fatalf("%s: work=%+v body=%q", stage, got.Work, got.Body)
		}
		if len(got.Attachments) != 1 || got.Attachments[0].SHA256 != sha {
			t.Fatalf("%s: attachments=%+v", stage, got.Attachments)
		}
	}
	check("filed")
	if _, err := st.ReplyDots(ctx, "operator:test@example.com", "chatgpt", "dots", store.DotsReplyInput{TaskID: task.ID, Kind: "START", Body: "start", IdempotencyKey: "start", ExpectedUpdatedAt: &task.UpdatedAt}); err != nil {
		t.Fatal(err)
	}
	check("started")
}
