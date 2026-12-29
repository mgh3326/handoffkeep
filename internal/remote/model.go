package remote

import (
	"context"
	"fmt"
	"net/url"

	"github.com/mgh3326/handoffkeep/internal/store"
)

func (c Client) GetProjectMetadata(ctx context.Context, name string) (store.ProjectMetadata, error) {
	var out store.ProjectMetadata
	err := c.call(ctx, "GET", "/v1/tasks/projects/"+url.PathEscape(name)+"/metadata", nil, &out)
	return out, err
}
func (c Client) SetProjectMetadata(ctx context.Context, p store.ProjectMetadata) (store.ProjectMetadata, error) {
	var out store.ProjectMetadata
	err := c.call(ctx, "PUT", "/v1/tasks/projects/"+url.PathEscape(p.Name)+"/metadata", p, &out)
	return out, err
}

// CreateMilestone files a milestone of an existing project (POST /v1/milestones).
func (c Client) CreateMilestone(ctx context.Context, m store.ProjectMilestone) (store.ProjectMilestone, error) {
	var out store.ProjectMilestone
	err := c.call(ctx, "POST", "/v1/milestones", m, &out)
	return out, err
}

// ListMilestones returns the milestones of project, or of every project when
// project is "", with their task counts (GET /v1/milestones).
func (c Client) ListMilestones(ctx context.Context, project string) ([]store.MilestoneSummary, error) {
	var out struct {
		Milestones []store.MilestoneSummary `json:"milestones"`
	}
	path := "/v1/milestones"
	if project != "" {
		path += "?" + url.Values{"project": {project}}.Encode()
	}
	err := c.call(ctx, "GET", path, nil, &out)
	return out.Milestones, err
}
func (c Client) SetTaskMilestone(ctx context.Context, id int64, milestone *int64) (store.Task, error) {
	var out store.Task
	err := c.call(ctx, "POST", fmt.Sprintf("/v1/tasks/%d/milestone", id), map[string]any{"milestone_id": milestone}, &out)
	return out, err
}

func (c Client) PatchProjectMetadata(ctx context.Context, name string, p store.ProjectMetadataPatch) (store.ProjectMetadata, error) {
	var out store.ProjectMetadata
	err := c.call(ctx, "PATCH", "/v1/tasks/projects/"+url.PathEscape(name)+"/metadata", p, &out)
	return out, err
}

func (c Client) SetTaskProjectWithMetadata(ctx context.Context, id int64, project, note string, patch store.ProjectMetadataPatch) (store.Task, error) {
	var out store.Task
	err := c.call(ctx, "POST", fmt.Sprintf("/v1/tasks/%d/project", id), map[string]any{"project": project, "note": note, "metadata": patch}, &out)
	return out, err
}

func (c Client) PatchMilestone(ctx context.Context, id int64, p store.MilestonePatch) (store.ProjectMilestone, error) {
	var out store.ProjectMilestone
	err := c.call(ctx, "PATCH", fmt.Sprintf("/v1/milestones/%d", id), p, &out)
	return out, err
}
