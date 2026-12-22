package client_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/client"
)

// The 410 attachment_archived answer carries the sha and location and unwraps
// to the HTTPError (410, attachment_archived). The location is in the error
// fields, never its text.
func TestAttachmentArchivedErrorForURLAndRead(t *testing.T) {
	sha := strings.Repeat("a", 64)
	const location = "fleet-artifacts/archive/tasks/7/attachments/a.txt"
	body := `{"error":"attachment_archived","sha256":"` + sha + `","location":"` + location + `"}`
	hk := newFakeHK(t)
	hk.on("GET", "/v1/attachments/"+sha+"?presign=1", http.StatusGone, body, nil)
	hk.on("GET", "/v1/attachments/"+sha, http.StatusGone, body, nil)
	c := client.Client{URL: hk.URL, Token: fixtureToken}

	_, err := c.AttachmentURL(context.Background(), sha)
	checkArchivedError(t, err, sha, location)

	_, _, err = c.GetAttachment(context.Background(), sha)
	checkArchivedError(t, err, sha, location)
}

func checkArchivedError(t *testing.T, err error, sha, location string) {
	t.Helper()
	var archived *client.AttachmentArchivedError
	if !errors.As(err, &archived) {
		t.Fatalf("err=%v (%T), want *client.AttachmentArchivedError", err, err)
	}
	if archived.SHA256 != sha || archived.Location != location {
		t.Fatalf("archived=%+v, want sha %q and location %q", archived, sha, location)
	}
	var he *client.HTTPError
	if !errors.As(err, &he) || he.Status != http.StatusGone || he.Code != "attachment_archived" {
		t.Fatalf("err unwraps to %+v, want HTTPError 410 attachment_archived", he)
	}
	if code := client.ErrorCode(err); code != "attachment_archived" {
		t.Fatalf("ErrorCode=%q want attachment_archived", code)
	}
	if strings.Contains(err.Error(), location) {
		t.Fatalf("error text leaks the location: %q", err.Error())
	}
}

// Only the 410 attachment_archived answer gets the archived error; every
// other failure keeps the error it had before.
func TestAttachmentArchivedErrorOnlyForArchived410(t *testing.T) {
	missing := strings.Repeat("b", 64)
	failing := strings.Repeat("c", 64)
	other := strings.Repeat("d", 64)
	hk := newFakeHK(t)
	hk.on("GET", "/v1/attachments/"+missing+"?presign=1", http.StatusNotFound, `{"error":"not_found"}`, nil)
	hk.on("GET", "/v1/attachments/"+missing, http.StatusNotFound, `{"error":"not_found"}`, nil)
	hk.on("GET", "/v1/attachments/"+failing+"?presign=1", http.StatusInternalServerError, `{"error":"internal_error"}`, nil)
	hk.on("GET", "/v1/attachments/"+failing, http.StatusInternalServerError, `{"error":"internal_error"}`, nil)
	hk.on("GET", "/v1/attachments/"+other+"?presign=1", http.StatusGone, `{"error":"other"}`, nil)
	hk.on("GET", "/v1/attachments/"+other, http.StatusGone, `{"error":"other"}`, nil)
	c := client.Client{URL: hk.URL, Token: fixtureToken}

	for name, sha := range map[string]string{"404": missing, "500": failing, "other 410": other} {
		t.Run("url/"+name, func(t *testing.T) {
			_, err := c.AttachmentURL(context.Background(), sha)
			if err == nil || err.Error() != "attachment_url_failed" {
				t.Fatalf("err=%v want attachment_url_failed", err)
			}
			var archived *client.AttachmentArchivedError
			if errors.As(err, &archived) {
				t.Fatalf("non-archived answer became *AttachmentArchivedError: %+v", archived)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		sha    string
		status int
		code   string
	}{
		{"404", missing, http.StatusNotFound, "not_found"},
		{"500", failing, http.StatusInternalServerError, "internal_error"},
		{"other 410", other, http.StatusGone, "other"},
	} {
		t.Run("read/"+tc.name, func(t *testing.T) {
			_, _, err := c.GetAttachment(context.Background(), tc.sha)
			var archived *client.AttachmentArchivedError
			if errors.As(err, &archived) {
				t.Fatalf("non-archived answer became *AttachmentArchivedError: %+v", archived)
			}
			var he *client.HTTPError
			if !errors.As(err, &he) || he.Status != tc.status || he.Code != tc.code {
				t.Fatalf("err=%v, want HTTPError %d %s", err, tc.status, tc.code)
			}
		})
	}
}
