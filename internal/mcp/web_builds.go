package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/store"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The web build tools (hk 12134) are registered with the low-level AddTool.
// The typed one puts the rejected value into its schema errors, and an argument
// here may be the address, which is a secret link. These handlers decode their
// arguments themselves and name only the field at fault.

const webBuildAddressNote = " 주소(비밀 링크)는 이 응답을 포함해 어떤 응답에도 돌려주지 않으며 콘솔에서만 보입니다."

func webBuildProperty(kind, description string, enum ...string) map[string]any {
	p := map[string]any{"type": kind, "description": description}
	if len(enum) > 0 {
		p["enum"] = enum
	}
	return p
}

func webBuildSchema(properties map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "additionalProperties": false, "properties": properties}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func registerWebBuildTools(s *gmcp.Server, o operatorTools) {
	s.AddTool(&gmcp.Tool{
		Name:        "web_builds_list",
		Description: "게임의 웹 빌드 기록을 id 내림차순(최신 먼저)으로 조회합니다. has_address는 주소가 있는지, expired는 만료됐는지를 알려 줍니다. next_after가 있으면 after에 넣어 다음 쪽을 읽습니다." + webBuildAddressNote,
		Annotations: readOnlyAnnotations(),
		InputSchema: webBuildSchema(map[string]any{
			"game":   webBuildProperty("string", "선택. 이 게임만 조회합니다."),
			"state":  webBuildProperty("string", "선택. 이 상태만 조회합니다.", store.WebBuildStates()...),
			"latest": webBuildProperty("boolean", "선택. true면 게임마다 가장 새 행만 남긴 뒤 state를 적용합니다."),
			"limit":  webBuildProperty("integer", "선택. 기본 50건, 최대 100건."),
			"after":  webBuildProperty("integer", "선택. 앞 쪽의 next_after 값."),
		}),
	}, o.webBuildsList)
	s.AddTool(&gmcp.Tool{
		Name:        "web_build_add",
		Description: "올린 웹 빌드 한 버전을 기록합니다. 상태는 first로 시작하고, previous_id는 같은 게임의 가장 새 행입니다. 같은 game과 version을 같은 값으로 다시 넣으면 duplicate=true, 값이 다르면 web_build_conflict, down이 아닌 다른 행이 쓰는 주소면 web_build_address_in_use로 거절합니다." + webBuildAddressNote,
		Annotations: writeAnnotations(),
		InputSchema: webBuildSchema(map[string]any{
			"game":       webBuildProperty("string", "게임 키. 소문자·숫자·하이픈, 영숫자로 시작, 40자 이하."),
			"name":       webBuildProperty("string", "게임 이름. 1~60자."),
			"version":    webBuildProperty("string", "버전. A-Z a-z 0-9 . _ + - 로 1~40자."),
			"kind":       webBuildProperty("string", "빌드 종류.", store.WebBuildKinds()...),
			"repo":       webBuildProperty("string", "저장소, owner/name."),
			"commit_sha": webBuildProperty("string", "전체 40자 커밋 SHA."),
			"task_id":    webBuildProperty("integer", "이 빌드의 hk 작업 번호."),
			"host":       webBuildProperty("string", "올린 곳.", store.WebBuildHosts()...),
			"address":    webBuildProperty("string", "선택. https 비밀 링크, 500바이트 이하. 저장만 하고 돌려주지 않습니다."),
			"sha256":     webBuildProperty("string", "선택. 올린 바이트의 SHA-256(소문자 64자). size_bytes와 함께 씁니다."),
			"size_bytes": webBuildProperty("integer", "선택. 올린 바이트 크기(0 이상). sha256과 함께 씁니다."),
			"expires_at": webBuildProperty("string", "선택. 주소가 만료되는 시각(RFC3339)."),
			"changes":    webBuildProperty("string", "이 버전에서 바뀐 점. 한 줄, 1~200자."),
		}, "game", "name", "version", "kind", "repo", "commit_sha", "task_id", "host", "changes"),
	}, o.webBuildAdd)
	s.AddTool(&gmcp.Tool{
		Name:        "web_build_set_state",
		Description: "웹 빌드의 상태를 바꿉니다. 어느 상태든 다른 상태로 바꿀 수 있지만 down은 되돌릴 수 없고(web_build_down) 주소를 지웁니다. 이미 그 상태면 아무것도 바꾸지 않습니다." + webBuildAddressNote,
		Annotations: destructiveWriteAnnotations(),
		InputSchema: webBuildSchema(map[string]any{
			"id":    webBuildProperty("integer", "빌드 id."),
			"state": webBuildProperty("string", "바꿀 상태.", store.WebBuildStates()...),
		}, "id", "state"),
	}, o.webBuildSetState)
}

// decodeWebBuildArgs reads a call's arguments. A refusal names a field of v,
// never what was sent.
func decodeWebBuildArgs(req *gmcp.CallToolRequest, v any) error {
	if len(req.Params.Arguments) == 0 {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(req.Params.Arguments))
	d.DisallowUnknownFields()
	err := d.Decode(v)
	if err == nil {
		return nil
	}
	field := "arguments"
	var typeErr *json.UnmarshalTypeError
	var timeErr *time.ParseError
	if errors.As(err, &typeErr) && typeErr.Field != "" {
		field = typeErr.Field
	} else if errors.As(err, &timeErr) {
		field = "expires_at"
	}
	return fmt.Errorf("%w: %s", store.ErrWebBuildInvalid, field)
}

// webBuildAnswer is a call's result. A refusal is the body /v1 answers for the
// same failure, so it carries the same code.
func webBuildAnswer(ctx context.Context, method string, v any, err error) (*gmcp.CallToolResult, error) {
	if err == nil {
		res, _, err := jsonResult(v)
		return res, err
	}
	// The method says whether a lost connection leaves a write's outcome unknown.
	r, reqErr := http.NewRequestWithContext(ctx, method, "/mcp", nil)
	if reqErr != nil {
		return nil, reqErr
	}
	answer, known := api.AnswerError(r, err)
	body := answer.Body
	if !known {
		body = map[string]any{"error": "invalid_context"}
	}
	if answer.Internal {
		log.Printf("mcp.web_build_failed code=%s err=%q", answer.Code(), err.Error())
	}
	text, err := marshalToolJSON(body)
	if err != nil {
		return nil, err
	}
	return &gmcp.CallToolResult{Content: []gmcp.Content{&gmcp.TextContent{Text: string(text)}}, IsError: true}, nil
}

func (o operatorTools) webBuildsList(ctx context.Context, req *gmcp.CallToolRequest) (*gmcp.CallToolResult, error) {
	var in struct {
		Game   string `json:"game"`
		State  string `json:"state"`
		Latest bool   `json:"latest"`
		Limit  int    `json:"limit"`
		After  int64  `json:"after"`
	}
	var page store.WebBuildPage
	err := decodeWebBuildArgs(req, &in)
	if err == nil {
		page, err = o.service.Store.ListWebBuilds(ctx, store.WebBuildFilter{
			Game: in.Game, State: in.State, Latest: in.Latest, Limit: in.Limit, After: in.After,
		}, time.Now().UTC())
	}
	return webBuildAnswer(ctx, http.MethodGet, page, err)
}

func (o operatorTools) webBuildAdd(ctx context.Context, req *gmcp.CallToolRequest) (*gmcp.CallToolResult, error) {
	var in store.WebBuildInput
	var result store.WebBuildResult
	err := decodeWebBuildArgs(req, &in)
	if err == nil {
		result, err = o.service.Store.AddWebBuild(ctx, in, writeAuthor(o.principal), time.Now().UTC())
	}
	return webBuildAnswer(ctx, http.MethodPost, result, err)
}

func (o operatorTools) webBuildSetState(ctx context.Context, req *gmcp.CallToolRequest) (*gmcp.CallToolResult, error) {
	var in struct {
		ID    int64  `json:"id"`
		State string `json:"state"`
	}
	var build store.WebBuild
	err := decodeWebBuildArgs(req, &in)
	if err == nil && in.ID < 1 {
		// /v1 answers a malformed id as invalid_context.
		err = errors.New("id")
	}
	if err == nil {
		build, err = o.service.Store.SetWebBuildState(ctx, in.ID, in.State, writeAuthor(o.principal), time.Now().UTC())
	}
	return webBuildAnswer(ctx, http.MethodPut, build, err)
}
