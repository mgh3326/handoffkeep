package mcp

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

const toolDiscussionTurn = "discussion_turn"

const discussionTurnDescription = "On an open task in the discussion lane, record one turn for 1 to 5 distinct MCP services (dots, duet, muse, pickle, gemini). Writes one task comment whose first line is Discussion-Turn: round=<1-3> participants=<comma-separated services>, followed by the optional note. The latest turn appears in each named service's agent_inbox until that service comments on the task. Creates no task, request or dots_note and has no agent_send hop or rate limit. Refuses invalid task, round, participants or note with invalid_context. It also refuses with invalid_context and reason 'discussion_turn is unavailable while YouTrack comment authority applies to this task (hk 9581)' when YouTrack comment authority is on and the task is unbound without a pending issue creation; this check is interim until hk 9581."

type discussionTurnInput struct {
	TaskID       int64    `json:"task_id" jsonschema:"Required. Open hk task id in the discussion lane. Example: 9517."`
	Round        int      `json:"round" jsonschema:"Required. Discussion round, from 1 to 3. Example: 1."`
	Participants []string `json:"participants" jsonschema:"Required. One to five distinct registered MCP services: dots, duet, muse, pickle or gemini. Example: [duet,muse]."`
	Note         string   `json:"note,omitempty" jsonschema:"Optional. Comment text after the Discussion-Turn header; valid task comment text."`
}

func registerDiscussionTurnTool(s *gmcp.Server, o operatorTools) {
	gmcp.AddTool(s, &gmcp.Tool{Name: toolDiscussionTurn, Description: discussionTurnDescription, Annotations: writeAnnotations()}, o.discussionTurn)
}

func (o operatorTools) discussionTurn(ctx context.Context, _ *gmcp.CallToolRequest, in discussionTurnInput) (*gmcp.CallToolResult, any, error) {
	if o.principal.Service == "" {
		return nil, nil, store.ErrServiceRequired
	}
	if in.TaskID < 1 || in.Round < 1 || in.Round > 3 || len(in.Participants) < 1 || len(in.Participants) > 5 {
		return nil, nil, errors.New("invalid_context")
	}
	seen := make(map[string]bool, len(in.Participants))
	for _, service := range in.Participants {
		if !store.ValidMCPService(service) || seen[service] {
			return nil, nil, errors.New("invalid_context")
		}
		seen[service] = true
	}
	task, found, err := o.service.Store.GetTask(ctx, in.TaskID)
	if err != nil {
		return nil, nil, err
	}
	if !found || store.IsSettledState(task.State) || task.Lane != store.LaneDiscussion {
		return nil, nil, errors.New("invalid_context")
	}
	body := fmt.Sprintf("Discussion-Turn: round=%d participants=%s", in.Round, strings.Join(in.Participants, ","))
	if in.Note != "" {
		body += "\n" + in.Note
	}
	write, err := o.write(toolDiscussionTurn, "")
	if err != nil {
		return nil, nil, err
	}
	comment, err := o.service.Store.CreateMCPDiscussionTurnComment(ctx, in.TaskID, body, write)
	if err != nil {
		if errors.Is(err, store.ErrTaskCommentInvalid) || errors.Is(err, store.ErrTaskCommentTooLong) {
			return nil, nil, errors.New("invalid_context")
		}
		return nil, nil, err
	}
	return jsonResult(map[string]any{"task_id": in.TaskID, "round": in.Round, "participants": in.Participants, "comment_id": comment.ID, "created_at": comment.CreatedAt})
}

type discussionTurnView struct {
	Kind      string    `json:"kind"`
	TaskID    int64     `json:"task_id"`
	Round     int       `json:"round"`
	Moderator string    `json:"moderator"`
	CommentID int64     `json:"comment_id"`
	CreatedAt time.Time `json:"created_at"`
}

func parseDiscussionTurnHeader(body string) (int, []string, bool) {
	line, _, _ := strings.Cut(body, "\n")
	if !strings.HasPrefix(line, "Discussion-Turn: round=") {
		return 0, nil, false
	}
	fields := strings.Split(strings.TrimPrefix(line, "Discussion-Turn: "), " ")
	if len(fields) != 2 || !strings.HasPrefix(fields[0], "round=") || !strings.HasPrefix(fields[1], "participants=") {
		return 0, nil, false
	}
	round, err := strconv.Atoi(strings.TrimPrefix(fields[0], "round="))
	participants := strings.Split(strings.TrimPrefix(fields[1], "participants="), ",")
	if err != nil || round < 1 || round > 3 || len(participants) < 1 || len(participants) > 5 {
		return 0, nil, false
	}
	seen := make(map[string]bool, len(participants))
	for _, participant := range participants {
		if !store.ValidMCPService(participant) || seen[participant] {
			return 0, nil, false
		}
		seen[participant] = true
	}
	return round, participants, true
}

func (o operatorTools) discussionTurnsForInbox(ctx context.Context) ([]discussionTurnView, error) {
	comments, err := o.service.Store.DiscussionTurnInboxComments(ctx, o.principal.Service)
	if err != nil {
		return nil, err
	}
	type pendingTurn struct {
		comment store.TaskComment
		round   int
		named   bool
		cleared bool
	}
	latest := make(map[int64]pendingTurn)
	for _, comment := range comments {
		taskID := comment.Comment.TaskID
		if comment.DiscussionTurn {
			round, participants, ok := parseDiscussionTurnHeader(comment.Comment.Body)
			if !ok {
				continue
			}
			named := false
			for _, participant := range participants {
				if participant == o.principal.Service {
					named = true
					break
				}
			}
			latest[taskID] = pendingTurn{comment: comment.Comment, round: round, named: named}
		} else if turn, ok := latest[taskID]; ok && comment.Comment.Author == o.principal.Service && comment.Comment.ID > turn.comment.ID {
			turn.cleared = true
			latest[taskID] = turn
		}
	}
	out := make([]discussionTurnView, 0, len(latest))
	for _, turn := range latest {
		if !turn.named || turn.cleared {
			continue
		}
		comment := turn.comment
		out = append(out, discussionTurnView{Kind: "discussion_turn", TaskID: comment.TaskID, Round: turn.round, Moderator: comment.Author, CommentID: comment.ID, CreatedAt: comment.CreatedAt})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].TaskID < out[j].TaskID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}
