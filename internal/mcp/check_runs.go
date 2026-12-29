package mcp

import (
	"context"
	"strings"

	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

type checkRunsListInput struct {
	Project string `json:"project" jsonschema:"점검 기록을 볼 프로젝트 이름"`
	Number  int64  `json:"number,omitempty" jsonschema:"특정 실행 번호"`
	Limit   int    `json:"limit,omitempty" jsonschema:"기본 20건, 최대 100건"`
}

func (o operatorTools) checkRunsList(ctx context.Context, _ *gmcp.CallToolRequest, in checkRunsListInput) (*gmcp.CallToolResult, any, error) {
	runs, err := o.service.Store.ListCheckRuns(ctx, strings.TrimSpace(in.Project), in.Number, in.Limit)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(map[string]any{"runs": runs})
}
