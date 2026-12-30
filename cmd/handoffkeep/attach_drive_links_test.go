package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/attachmentarchive"
)

// fakeAttributes answers by file base name and notes every path it was asked
// for. It never touches the file.
type fakeAttributes struct {
	ids   map[string]string
	errs  map[string]error
	asked []string
}

func (f *fakeAttributes) ReadAttribute(name, attribute string) (string, error) {
	if attribute != "com.google.drivefs.item-id#S" {
		return "", errors.New("wrong attribute " + attribute)
	}
	f.asked = append(f.asked, name)
	base := filepath.Base(name)
	if err := f.errs[base]; err != nil {
		return "", err
	}
	id, ok := f.ids[base]
	if !ok {
		return "", fs.ErrNotExist
	}
	return id, nil
}

// linkServer serves the missing rows in sha order, paged as hk pages them, and
// keeps each batch it was sent.
type linkServer struct {
	rows    []map[string]string
	batches [][]map[string]string
	refuse  string
	status  int
}

func (s *linkServer) start(t *testing.T) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/attachments/archive-links":
			q := r.URL.Query()
			if q.Get("missing") != "1" || q.Get("limit") == "" {
				t.Errorf("query = %s", r.URL.RawQuery)
			}
			limit := 0
			_ = json.Unmarshal([]byte(q.Get("limit")), &limit)
			page := []map[string]string{}
			for _, row := range s.rows {
				if row["sha256"] > q.Get("after") && len(page) < limit {
					page = append(page, row)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"attachments": page})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/attachments/archive-links":
			var in struct {
				Links []map[string]string `json:"links"`
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Errorf("record body: %v", err)
			}
			s.batches = append(s.batches, in.Links)
			if s.status != 0 {
				w.WriteHeader(s.status)
				_, _ = io.WriteString(w, `{"error":"internal_error"}`)
				return
			}
			refused := []map[string]string{}
			for _, link := range in.Links {
				if link["sha256"] == s.refuse {
					refused = append(refused, map[string]string{"sha256": s.refuse, "reason": "location_mismatch"})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"recorded": len(in.Links) - len(refused), "unchanged": 0, "refused": refused})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	t.Setenv("HANDOFFKEEP_URL", server.URL)
	t.Setenv("HANDOFFKEEP_TOKEN", "fixture-token")
}

// linkRoot is a marked archive root whose content files cannot be opened, so a
// code path that opens one fails.
func linkRoot(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, attachmentarchive.MarkerFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "a"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, "a", name), []byte("content"), 0o000); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func linkRow(c, location string) map[string]string {
	return map[string]string{"sha256": strings.Repeat(c, 64), "location": location}
}

func runDriveLinks(t *testing.T, attrs attachmentarchive.AttributeReader, args ...string) (attachmentarchive.LinksSummary, string, error) {
	t.Helper()
	var out bytes.Buffer
	err := attachDriveLinksCmd(args, &out, attrs)
	var sum attachmentarchive.LinksSummary
	if out.Len() > 0 {
		if e := json.Unmarshal(out.Bytes(), &sum); e != nil {
			t.Fatalf("output %q: %v", out.String(), e)
		}
	}
	return sum, out.String(), err
}

func TestAttachDriveLinksDryRunThenApply(t *testing.T) {
	id := strings.Repeat("A", 33)
	server := &linkServer{rows: []map[string]string{
		linkRow("a", "a/ready"),
		linkRow("b", "a/gone"),
		linkRow("c", "a/no-attribute"),
		linkRow("d", "a/uploading"),
		linkRow("e", "a/short"),
	}}
	server.start(t)
	attrs := &fakeAttributes{
		ids:  map[string]string{"ready": id, "uploading": "local-" + id, "short": "abc"},
		errs: map[string]error{"no-attribute": attachmentarchive.ErrNoAttribute},
	}
	root := linkRoot(t, "ready", "no-attribute", "uploading", "short")

	sum, raw, err := runDriveLinks(t, attrs, "--root", root)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !sum.DryRun || sum.Missing != 5 || sum.Found != 1 || sum.Recorded != 0 || sum.NoFile != 1 || sum.NoID != 3 || len(sum.Refused) != 0 {
		t.Fatalf("dry run summary=%+v", sum)
	}
	if len(server.batches) != 0 {
		t.Fatalf("dry run wrote %v", server.batches)
	}
	for _, key := range []string{`"dry_run"`, `"missing"`, `"found"`, `"recorded"`, `"unchanged"`, `"no_file"`, `"no_id"`, `"refused"`} {
		if !strings.Contains(raw, key) {
			t.Fatalf("summary lacks %s: %s", key, raw)
		}
	}

	sum, _, err = runDriveLinks(t, attrs, "--root", root, "--apply")
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if sum.DryRun || sum.Recorded != 1 || sum.NoFile != 1 || sum.NoID != 3 || len(sum.Refused) != 0 {
		t.Fatalf("apply summary=%+v", sum)
	}
	want := map[string]string{"sha256": strings.Repeat("a", 64), "location": "a/ready", "file_id": id}
	if len(server.batches) != 1 || len(server.batches[0]) != 1 || !maps.Equal(server.batches[0][0], want) {
		t.Fatalf("batches=%v", server.batches)
	}
	if attrs.asked[0] != filepath.Join(root, "a", "ready") {
		t.Fatalf("asked %v", attrs.asked)
	}
}

func TestAttachDriveLinksPagesAndLimits(t *testing.T) {
	const n = 1203
	id := strings.Repeat("B", 28)
	server := &linkServer{}
	attrs := &fakeAttributes{ids: map[string]string{"f": id}}
	for i := range n {
		sha := strings.Repeat("0", 60) + strings.Repeat("0", 4-len(hex4(i))) + hex4(i)
		server.rows = append(server.rows, map[string]string{"sha256": sha, "location": "a/f"})
	}
	server.start(t)
	root := linkRoot(t, "f")

	sum, _, err := runDriveLinks(t, attrs, "--root", root, "--apply")
	if err != nil || sum.Missing != n || sum.Recorded != n {
		t.Fatalf("summary=%+v err=%v", sum, err)
	}
	var sizes []int
	var sent []string
	for _, batch := range server.batches {
		sizes = append(sizes, len(batch))
		for _, link := range batch {
			sent = append(sent, link["sha256"])
		}
	}
	if !slices.Equal(sizes, []int{500, 500, 203}) || !slices.IsSorted(sent) || len(slices.Compact(sent)) != n {
		t.Fatalf("batches=%v", sizes)
	}

	server.batches = nil
	sum, _, err = runDriveLinks(t, attrs, "--root", root, "--apply", "--limit", "502")
	if err != nil || sum.Missing != 502 || sum.Recorded != 502 || len(server.batches) != 2 || len(server.batches[1]) != 2 {
		t.Fatalf("limited summary=%+v batches=%d err=%v", sum, len(server.batches), err)
	}
}

func hex4(i int) string {
	const digits = "0123456789abcdef"
	out := ""
	for {
		out = string(digits[i%16]) + out
		i /= 16
		if i == 0 {
			return out
		}
	}
}

func TestAttachDriveLinksRefusals(t *testing.T) {
	id := strings.Repeat("C", 33)
	outside := linkRoot(t, "ready")
	server := &linkServer{rows: []map[string]string{
		linkRow("a", "../ready"),
		linkRow("b", "a/../a/ready"),
		linkRow("c", "/etc/hosts"),
		linkRow("d", "link/ready"),
		linkRow("e", ""),
		linkRow("f", "a/ready"),
	}}
	server.start(t)
	attrs := &fakeAttributes{ids: map[string]string{"ready": id}}
	root := linkRoot(t, "ready")
	if err := os.Symlink(filepath.Join(outside, "a"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}

	sum, _, err := runDriveLinks(t, attrs, "--root", root, "--apply")
	var exit exitCodeError
	if !errors.As(err, &exit) || exit.code != 1 {
		t.Fatalf("err=%v", err)
	}
	var refused []string
	for _, x := range sum.Refused {
		if x.Reason != "location_refused" {
			t.Fatalf("refused=%+v", sum.Refused)
		}
		refused = append(refused, x.SHA256[:1])
	}
	if !slices.Equal(refused, []string{"a", "b", "c", "d", "e"}) || sum.Missing != 6 || sum.Recorded != 1 {
		t.Fatalf("summary=%+v", sum)
	}
	// A refused location is never read.
	if !slices.Equal(attrs.asked, []string{filepath.Join(root, "a", "ready")}) {
		t.Fatalf("asked %v", attrs.asked)
	}

	// hk refusing an item also fails the run.
	server.rows = []map[string]string{linkRow("f", "a/ready")}
	server.refuse = strings.Repeat("f", 64)
	sum, _, err = runDriveLinks(t, attrs, "--root", root, "--apply")
	if !errors.As(err, &exit) || len(sum.Refused) != 1 || sum.Refused[0].Reason != "location_mismatch" {
		t.Fatalf("server refusal summary=%+v err=%v", sum, err)
	}
}

func TestAttachDriveLinksFailures(t *testing.T) {
	id := strings.Repeat("D", 33)
	server := &linkServer{rows: []map[string]string{linkRow("a", "a/denied"), linkRow("b", "a/ready")}}
	server.start(t)
	attrs := &fakeAttributes{ids: map[string]string{"ready": id}, errs: map[string]error{"denied": fs.ErrPermission}}
	root := linkRoot(t, "denied", "ready")

	// A file whose attribute cannot be read does not stop the others, and the
	// run fails.
	sum, _, err := runDriveLinks(t, attrs, "--root", root, "--apply")
	if err == nil || sum.Missing != 2 || sum.Recorded != 1 || sum.NoID != 0 {
		t.Fatalf("summary=%+v err=%v", sum, err)
	}

	server.status = http.StatusInternalServerError
	if _, _, err := runDriveLinks(t, attrs, "--root", root, "--apply"); err == nil {
		t.Fatal("a failed record call did not fail the run")
	}
	server.status = 0

	unsupported := &fakeAttributes{errs: map[string]error{"denied": attachmentarchive.ErrAttributesUnsupported}}
	if _, _, err := runDriveLinks(t, unsupported, "--root", root); !errors.Is(err, attachmentarchive.ErrAttributesUnsupported) {
		t.Fatalf("unsupported system: %v", err)
	}

	unmarked := t.TempDir()
	before := len(attrs.asked)
	if _, raw, err := runDriveLinks(t, attrs, "--root", unmarked, "--apply"); err == nil || !strings.Contains(err.Error(), "archive_root_unmarked") || raw != "" || len(attrs.asked) != before {
		t.Fatalf("unmarked root: output=%q err=%v", raw, err)
	}
}

// `attach get` of an archived file prints the Drive link in its error, and
// `attach drive-links` is reachable through the attach command.
func TestAttachCmdDriveLink(t *testing.T) {
	sha := strings.Repeat("a", 64)
	const url = "https://drive.google.com/file/d/1AbCdEfGhIjKlMnOpQrStUv/view"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusGone)
		_, _ = io.WriteString(w, `{"error":"attachment_archived","sha256":"`+sha+`","location":"a/b.txt","drive_url":"`+url+`"}`)
	}))
	t.Cleanup(server.Close)
	t.Setenv("HANDOFFKEEP_URL", server.URL)
	t.Setenv("HANDOFFKEEP_TOKEN", "fixture-token")

	if err := attachCmd([]string{"get", sha}, io.Discard); err == nil || err.Error() != "attachment_archived: "+url {
		t.Fatalf("attach get error = %v", err)
	}
	if err := attachCmd([]string{"drive-links", "--root", t.TempDir()}, io.Discard); err == nil || !strings.Contains(err.Error(), "archive_root_unmarked") {
		t.Fatalf("attach drive-links: %v", err)
	}
}
