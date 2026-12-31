package remote

import (
	"context"
	"fmt"
	"net/url"
	"strconv"

	"github.com/mgh3326/handoffkeep/internal/store"
)

func (c Client) webBuilds(ctx context.Context, method, path string, input, output any) error {
	err := c.call(ctx, method, "/v1/web-builds"+path, input, output)
	if _, ok := SecretPattern(err); ok && ErrorField(err) != "" {
		return fmt.Errorf("%w: %s", err, ErrorField(err))
	}
	return unsupportedRoute(err, "web_builds_unsupported", "the web builds routes")
}

// AddWebBuild records an uploaded version. No answer carries an address.
func (c Client) AddWebBuild(ctx context.Context, in store.WebBuildInput) (store.WebBuildResult, error) {
	var out store.WebBuildResult
	err := c.webBuilds(ctx, "POST", "", in, &out)
	return out, err
}

func (c Client) ListWebBuilds(ctx context.Context, f store.WebBuildFilter) (store.WebBuildPage, error) {
	q := url.Values{}
	if f.Game != "" {
		q.Set("game", f.Game)
	}
	if f.State != "" {
		q.Set("state", f.State)
	}
	if f.Latest {
		q.Set("latest", "1")
	}
	if f.Limit != 0 {
		q.Set("limit", strconv.Itoa(f.Limit))
	}
	if f.After != 0 {
		q.Set("after", strconv.FormatInt(f.After, 10))
	}
	path := ""
	if len(q) > 0 {
		path = "?" + q.Encode()
	}
	var out store.WebBuildPage
	err := c.webBuilds(ctx, "GET", path, nil, &out)
	return out, err
}

func (c Client) GetWebBuild(ctx context.Context, id int64) (store.WebBuild, error) {
	var out store.WebBuild
	err := c.webBuilds(ctx, "GET", "/"+strconv.FormatInt(id, 10), nil, &out)
	return out, err
}

func (c Client) SetWebBuildState(ctx context.Context, id int64, state string) (store.WebBuild, error) {
	var out store.WebBuild
	err := c.webBuilds(ctx, "PUT", "/"+strconv.FormatInt(id, 10)+"/state", map[string]string{"state": state}, &out)
	return out, err
}

func (c Client) RenewWebBuild(ctx context.Context, id int64, in store.WebBuildRenewal) (store.WebBuild, error) {
	var out store.WebBuild
	err := c.webBuilds(ctx, "PUT", "/"+strconv.FormatInt(id, 10)+"/address", in, &out)
	return out, err
}
