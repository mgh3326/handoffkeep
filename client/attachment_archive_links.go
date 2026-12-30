package client

import (
	"context"
	"net/url"
	"strconv"
)

// ArchivedLocation is one archived attachment and where its copy is, relative
// to the archive root.
type ArchivedLocation struct {
	SHA256   string `json:"sha256"`
	Location string `json:"location"`
}

// ArchiveLink names the Drive file id of the copy at Location.
type ArchiveLink struct {
	SHA256   string `json:"sha256"`
	Location string `json:"location"`
	FileID   string `json:"file_id"`
}

// ArchiveLinkRefusal is one link hk did not record. Reason is not_found,
// not_archived, location_mismatch or invalid_file_id.
type ArchiveLinkRefusal struct {
	SHA256 string `json:"sha256"`
	Reason string `json:"reason"`
}

// ArchiveLinksResult counts one batch of links.
type ArchiveLinksResult struct {
	Recorded  int                  `json:"recorded"`
	Unchanged int                  `json:"unchanged"`
	Refused   []ArchiveLinkRefusal `json:"refused"`
}

// ArchiveLinksMissing pages the archived attachments hk has no Drive file id
// for, in sha order. limit is the page size, at most 500; after is the last
// sha of the previous page, empty for the first.
func (c Client) ArchiveLinksMissing(ctx context.Context, after string, limit int) ([]ArchivedLocation, error) {
	q := url.Values{"missing": {"1"}}
	if after != "" {
		q.Set("after", after)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var out struct {
		Attachments []ArchivedLocation `json:"attachments"`
	}
	err := c.transport().Call(ctx, "GET", "/v1/attachments/archive-links?"+q.Encode(), nil, &out)
	return out.Attachments, err
}

// RecordArchiveLinks records up to 500 Drive file ids.
func (c Client) RecordArchiveLinks(ctx context.Context, links []ArchiveLink) (ArchiveLinksResult, error) {
	var out ArchiveLinksResult
	err := c.transport().Call(ctx, "POST", "/v1/attachments/archive-links", map[string]any{"links": links}, &out)
	return out, err
}
