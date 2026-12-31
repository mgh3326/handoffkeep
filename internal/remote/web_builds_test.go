package remote

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/store"
)

func TestWebBuildRequests(t *testing.T) {
	var got []string
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.RequestURI()+" "+strings.TrimSpace(string(body)))
		_, _ = w.Write([]byte(`{}`))
	}))
	defer h.Close()
	c, ctx := Client{URL: h.URL, Token: "tok"}, t.Context()
	_, addErr := c.AddWebBuild(ctx, store.WebBuildInput{Game: "road", Address: "https://road.example.com/"})
	_, listErr := c.ListWebBuilds(ctx, store.WebBuildFilter{})
	_, filterErr := c.ListWebBuilds(ctx, store.WebBuildFilter{Game: "road", State: "done", Latest: true, Limit: 5, After: 9})
	_, getErr := c.GetWebBuild(ctx, 7)
	_, stateErr := c.SetWebBuildState(ctx, 7, "done")
	_, renewErr := c.RenewWebBuild(ctx, 7, store.WebBuildRenewal{Address: "https://road.example.com/2"})
	for _, err := range []error{addErr, listErr, filterErr, getErr, stateErr, renewErr} {
		if err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		`POST /v1/web-builds {"game":"road","name":"","version":"","kind":"","repo":"","commit_sha":"","task_id":0,"host":"","address":"https://road.example.com/","changes":""}`,
		`GET /v1/web-builds `,
		`GET /v1/web-builds?after=9&game=road&latest=1&limit=5&state=done `,
		`GET /v1/web-builds/7 `,
		`PUT /v1/web-builds/7/state {"state":"done"}`,
		`PUT /v1/web-builds/7/address {"address":"https://road.example.com/2"}`,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
}

func TestWebBuildsUnsupported(t *testing.T) {
	h := httptest.NewServer(http.NotFoundHandler())
	defer h.Close()
	_, err := Client{URL: h.URL, Token: "tok"}.GetWebBuild(t.Context(), 1)
	if err == nil || !strings.HasPrefix(err.Error(), "web_builds_unsupported:") {
		t.Fatal(err)
	}
}
