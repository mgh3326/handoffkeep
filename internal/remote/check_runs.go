package remote

import (
	"context"
	"fmt"
	"net/url"
	"strconv"

	"github.com/mgh3326/handoffkeep/internal/store"
)

func (c Client) checkRuns(ctx context.Context, method, suffix, project string, params url.Values, input, output any) error {
	if params == nil {
		params = url.Values{}
	}
	params.Set("project", project)
	err := c.call(ctx, method, "/v1/check-runs"+suffix+"?"+params.Encode(), input, output)
	if _, ok := SecretPattern(err); ok && ErrorField(err) != "" {
		return fmt.Errorf("%w: %s", err, ErrorField(err))
	}
	return unsupportedRoute(err, "check_runs_unsupported", "the check runs routes")
}

func (c Client) AddCheckRun(ctx context.Context, project string, number *int64, in store.CheckRunInput) (store.CheckRunResult, error) {
	var out store.CheckRunResult
	q := url.Values{}
	if number != nil {
		q.Set("number", strconv.FormatInt(*number, 10))
	}
	err := c.checkRuns(ctx, "POST", "", project, q, in, &out)
	return out, err
}

func (c Client) ReplaceCheckRun(ctx context.Context, project string, number int64, in store.CheckRunInput) (store.CheckRunResult, error) {
	var out store.CheckRunResult
	err := c.checkRuns(ctx, "PUT", "/"+strconv.FormatInt(number, 10), project, nil, in, &out)
	return out, err
}

func (c Client) GetCheckRun(ctx context.Context, project string, number int64) (store.CheckRun, error) {
	var out store.CheckRun
	err := c.checkRuns(ctx, "GET", "/"+strconv.FormatInt(number, 10), project, nil, nil, &out)
	return out, err
}

func (c Client) ListCheckRuns(ctx context.Context, project string, limit int) ([]store.CheckRun, error) {
	var out struct {
		Runs []store.CheckRun `json:"runs"`
	}
	err := c.checkRuns(ctx, "GET", "", project, url.Values{"limit": {strconv.Itoa(limit)}}, nil, &out)
	return out.Runs, err
}

func (c Client) CheckRunDue(ctx context.Context, project string, rule *store.CheckRunRule) (store.CheckRunDue, error) {
	var out store.CheckRunDue
	var err error
	if rule == nil {
		err = c.checkRuns(ctx, "GET", "/due", project, nil, nil, &out)
	} else {
		err = c.checkRuns(ctx, "PUT", "/due", project, nil, rule, &out)
	}
	return out, err
}
