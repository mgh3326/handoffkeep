package client_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/client"
)

func TestArchiveLinksWireShape(t *testing.T) {
	sha, after := strings.Repeat("b", 64), strings.Repeat("a", 64)
	hk := newFakeHK(t)
	hk.on("GET", "/v1/attachments/archive-links?after="+after+"&limit=2&missing=1", http.StatusOK,
		`{"attachments":[{"sha256":"`+sha+`","location":"fleet-artifacts/archive/tasks/7/attachments/b.txt"}]}`, nil)
	hk.on("POST", "/v1/attachments/archive-links", http.StatusOK,
		`{"recorded":1,"unchanged":2,"refused":[{"sha256":"`+sha+`","reason":"location_mismatch"}]}`, nil)
	c := client.Client{URL: hk.URL, Token: fixtureToken}

	rows, err := c.ArchiveLinksMissing(context.Background(), after, 2)
	if err != nil || len(rows) != 1 || rows[0].SHA256 != sha || rows[0].Location != "fleet-artifacts/archive/tasks/7/attachments/b.txt" {
		t.Fatalf("missing=%+v err=%v", rows, err)
	}
	link := client.ArchiveLink{SHA256: sha, Location: rows[0].Location, FileID: strings.Repeat("f", 33)}
	out, err := c.RecordArchiveLinks(context.Background(), []client.ArchiveLink{link})
	if err != nil || out.Recorded != 1 || out.Unchanged != 2 || !slices.Equal(out.Refused, []client.ArchiveLinkRefusal{{SHA256: sha, Reason: "location_mismatch"}}) {
		t.Fatalf("result=%+v err=%v", out, err)
	}
	got := hk.requests()
	var body struct {
		Links []map[string]string `json:"links"`
	}
	if len(got) != 2 || json.Unmarshal(got[1].body, &body) != nil || len(body.Links) != 1 ||
		body.Links[0]["sha256"] != sha || body.Links[0]["location"] != link.Location || body.Links[0]["file_id"] != link.FileID {
		t.Fatalf("requests=%+v body=%+v", got, body)
	}
}

// The 410 answer carries the Drive link when hk knows it, and the error text
// names it; without one the error is the code alone, as before.
func TestAttachmentArchivedErrorNamesTheDriveLink(t *testing.T) {
	linked, bare := strings.Repeat("a", 64), strings.Repeat("b", 64)
	const url = "https://drive.google.com/file/d/1AbCdEfGhIjKlMnOpQrStUv/view"
	hk := newFakeHK(t)
	for _, suffix := range []string{"", "?presign=1"} {
		hk.on("GET", "/v1/attachments/"+linked+suffix, http.StatusGone, `{"error":"attachment_archived","sha256":"`+linked+`","location":"a/b.txt","drive_url":"`+url+`"}`, nil)
		hk.on("GET", "/v1/attachments/"+bare+suffix, http.StatusGone, `{"error":"attachment_archived","sha256":"`+bare+`","location":"a/c.txt"}`, nil)
	}
	c := client.Client{URL: hk.URL, Token: fixtureToken}
	for sha, want := range map[string]string{linked: url, bare: ""} {
		_, _, getErr := c.GetAttachment(context.Background(), sha)
		_, urlErr := c.AttachmentURL(context.Background(), sha)
		for _, err := range []error{getErr, urlErr} {
			var archived *client.AttachmentArchivedError
			if !errors.As(err, &archived) || archived.DriveURL != want || client.ErrorCode(err) != "attachment_archived" {
				t.Fatalf("%s: err=%#v", sha, err)
			}
			text := "attachment_archived"
			if want != "" {
				text += ": " + want
			}
			if err.Error() != text {
				t.Fatalf("error text=%q, want %q", err.Error(), text)
			}
		}
	}
}
