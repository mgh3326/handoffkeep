package store

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func init() {
	registerTaskAreaCase("referenced-attachments/named-tasks", referencedNamedTasksCase)
	registerTaskAreaCase("referenced-attachments/cited-files", referencedCitedFilesCase)
	registerTaskAreaCase("referenced-attachments/cited-in-named-group", referencedCitedInNamedCase)
	registerTaskAreaCase("referenced-attachments/ordinary-task-and-archive", referencedOrdinaryAndArchiveCase)
	registerTaskAreaCase("referenced-attachments/own-list", referencedOwnListCase)
	registerTaskAreaCase("referenced-attachments/own-unlisted-cited", referencedOwnUnlistedCase)
	registerTaskAreaCase("referenced-attachments/two-named-cited", referencedTwoNamedCitedCase)
}

func referencedSHA(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:])
}

// referencedPut stores one file and attaches it to each task; with none it is
// held by no task. It returns the content address.
func referencedPut(t *testing.T, s *Store, name, mime string, tasks ...int64) string {
	t.Helper()
	x := Attachment{SHA256: referencedSHA(name), SizeBytes: 3, MIME: mime, OriginalName: name, CreatedBy: "node", RefKind: "none"}
	refs := []Attachment{x}
	if len(tasks) > 0 {
		refs = refs[:0]
		for _, id := range tasks {
			x.RefKind, x.RefID = "task", strconv.FormatInt(id, 10)
			refs = append(refs, x)
		}
	}
	for _, ref := range refs {
		_, _, err := s.PutAttachment(t.Context(), ref, 1<<40, 1<<40)
		flowMust(t, err)
	}
	return x.SHA256
}

func referencedRequest(t *testing.T, s *Store, title, body string) Task {
	t.Helper()
	task, err := s.CreateDotsRequest(t.Context(), "requester", DotsRequestInput{Title: title, Body: body})
	flowMust(t, err)
	return task
}

// referencedShape writes each group as "<task id>[*]: name, name*", a star
// marking a truncated group or a cited file.
func referencedShape(files ReferencedFiles) []string {
	out := []string{}
	for _, group := range files.Groups {
		names := make([]string, len(group.Attachments))
		for i, a := range group.Attachments {
			names[i] = a.OriginalName
			if a.Cited {
				names[i] += "*"
			}
		}
		mark := ""
		if group.Truncated {
			mark = "*"
		}
		out = append(out, fmt.Sprintf("%d%s: %s", group.TaskID, mark, strings.Join(names, ", ")))
	}
	return out
}

func referencedRead(t *testing.T, s *Store, task Task) ReferencedFiles {
	t.Helper()
	files, err := s.ReferencedAttachments(t.Context(), task)
	flowMust(t, err)
	if files.Groups == nil {
		t.Fatal("groups is nil")
	}
	return files
}

func wantReferenced(t *testing.T, files ReferencedFiles, truncated bool, groups ...string) {
	t.Helper()
	got := referencedShape(files)
	if !slices.Equal(got, groups) || files.Truncated != truncated {
		t.Fatalf("groups = %q truncated=%t, want %q truncated=%t", got, files.Truncated, groups, truncated)
	}
}

func referencedNamedTasksCase(t *testing.T, s *Store) {
	var ids []int64
	for i := range 6 {
		task := flowCaseTask(t, s, "implement")
		ids = append(ids, task.ID)
		referencedPut(t, s, fmt.Sprintf("file-%d.mp4", i), "video/mp4", task.ID)
	}
	bare := flowCaseTask(t, s, "implement")
	// The request is the next task filed, so its body can name itself.
	self := bare.ID + 1
	request := referencedRequest(t, s, fmt.Sprintf("검수 hk %d", ids[1]),
		fmt.Sprintf("영상은 hk %d, HK %d 에 있다. 이 요청은 hk %d", ids[1], ids[0], self))
	if request.ID != self {
		t.Fatalf("request id = %d, want %d", request.ID, self)
	}
	referencedPut(t, s, "own.png", "image/png", request.ID)
	files := referencedRead(t, s, request)
	wantReferenced(t, files, false,
		fmt.Sprintf("%d: file-1.mp4", ids[1]), fmt.Sprintf("%d: file-0.mp4", ids[0]))
	if want, _, err := s.GetTask(t.Context(), ids[1]); err != nil || files.Groups[0].Title != want.Title {
		t.Fatalf("title = %q, want %q err=%v", files.Groups[0].Title, want.Title, err)
	}

	// Six named tasks give five groups.
	var body strings.Builder
	var want []string
	for i, id := range ids {
		fmt.Fprintf(&body, "hk %d\n", id)
		if i < 5 {
			want = append(want, fmt.Sprintf("%d: file-%d.mp4", id, i))
		}
	}
	wantReferenced(t, referencedRead(t, s, referencedRequest(t, s, "여섯 작업", body.String())), true, want...)

	// A named task with no file, and one that does not exist, make no group.
	wantReferenced(t, referencedRead(t, s, referencedRequest(t, s, "빈 작업",
		fmt.Sprintf("hk %d hk 999999999", bare.ID))), false)
}

func referencedCitedFilesCase(t *testing.T, s *Store) {
	low := flowCaseTask(t, s, "implement")
	high := flowCaseTask(t, s, "implement")
	held := referencedPut(t, s, "held.mp4", "video/mp4", high.ID, low.ID)
	referencedPut(t, s, "other.mp4", "video/mp4", low.ID)
	loose := referencedPut(t, s, "loose.png", "image/png")

	wantReferenced(t, referencedRead(t, s, referencedRequest(t, s, "해시 하나", "파일 "+held+"를 봐 주세요 "+held)), false,
		fmt.Sprintf("%d: held.mp4*", low.ID))
	files := referencedRead(t, s, referencedRequest(t, s, "묶이지 않은 해시",
		"sha256:"+loose+" /ui/files/"+held+" "+referencedSHA("unknown")))
	wantReferenced(t, files, false, "0: loose.png*", fmt.Sprintf("%d: held.mp4*", low.ID))
	if files.Groups[0].Title != "" || files.Groups[1].Title != low.Title {
		t.Fatalf("titles = %q, %q", files.Groups[0].Title, files.Groups[1].Title)
	}
	wantReferenced(t, referencedRead(t, s, referencedRequest(t, s, "모르는 해시",
		referencedSHA("unknown")+" "+strings.ToUpper(held)+" "+held+"ab")), false)

	// A cited file the request holds itself is left out, in a named group too.
	request := referencedRequest(t, s, fmt.Sprintf("내 파일 hk %d", low.ID), held)
	referencedPut(t, s, "held.mp4", "video/mp4", request.ID)
	wantReferenced(t, referencedRead(t, s, request), false, fmt.Sprintf("%d: other.mp4", low.ID))

	// Only the first 20 cited addresses are read.
	var body strings.Builder
	for i := range 20 {
		body.WriteString(referencedSHA(fmt.Sprintf("filler-%d", i)) + " ")
	}
	wantReferenced(t, referencedRead(t, s, referencedRequest(t, s, "해시 스물하나", body.String()+loose)), true)
}

func referencedCitedInNamedCase(t *testing.T, s *Store) {
	lower := flowCaseTask(t, s, "implement")
	plain := flowCaseTask(t, s, "implement")
	big := flowCaseTask(t, s, "implement")
	// The oldest file of a kind that sorts last: only the citation keeps it.
	cited := referencedPut(t, s, "notes.txt", "text/plain", lower.ID, big.ID)
	referencedPut(t, s, "old.png", "image/png", big.ID)
	referencedPut(t, s, "shared.png", "image/png", plain.ID, big.ID)
	referencedPut(t, s, "plain.zip", "application/zip", plain.ID)
	referencedPut(t, s, "plain.webm", "video/webm", plain.ID)
	referencedPut(t, s, "plain.jpg", "image/jpeg", plain.ID)
	for i := range 97 {
		referencedPut(t, s, fmt.Sprintf("img-%02d.png", i), "image/png", big.ID)
	}
	referencedPut(t, s, "clip.mp4", "video/mp4", big.ID)

	request := referencedRequest(t, s, "순서", fmt.Sprintf("hk %d 와 hk %d, 파일 %s", plain.ID, big.ID, cited))
	files := referencedRead(t, s, request)
	if len(files.Groups) != 2 || files.Groups[0].TaskID != big.ID || files.Groups[1].TaskID != plain.ID {
		t.Fatalf("groups = %q", referencedShape(files))
	}
	first, second := files.Groups[0], files.Groups[1]
	// big holds 101 files: the cap cuts the oldest uncited one, never the
	// cited one, which comes first.
	if !first.Truncated || len(first.Attachments) != 100 || second.Truncated {
		t.Fatalf("group sizes = %d truncated=%t, %d truncated=%t", len(first.Attachments), first.Truncated, len(second.Attachments), second.Truncated)
	}
	names := []string{}
	for _, a := range first.Attachments {
		names = append(names, a.OriginalName)
	}
	if !first.Attachments[0].Cited || names[0] != "notes.txt" || names[1] != "clip.mp4" || names[2] != "img-96.png" || names[99] != "shared.png" || slices.Contains(names, "old.png") {
		t.Fatalf("first group = %q", names)
	}
	// The file both named tasks hold stays in the first group only.
	wantReferenced(t, ReferencedFiles{Groups: []ReferencedGroup{second}}, false,
		fmt.Sprintf("%d: plain.webm, plain.jpg, plain.zip", plain.ID))
	seen := map[string]int{}
	for _, group := range files.Groups {
		for _, a := range group.Attachments {
			seen[a.SHA256]++
		}
	}
	if seen[cited] != 1 {
		t.Fatalf("cited file listed %d times", seen[cited])
	}
}

func referencedOrdinaryAndArchiveCase(t *testing.T, s *Store) {
	done := flowCaseTask(t, s, "implement")
	_, err := s.CloseTaskCompleted(t.Context(), done.ID, "hk:doc research/referenced-case", "tester", "done", "referenced-case-close")
	flowMust(t, err)
	sha := referencedPut(t, s, "kept.mp4", "video/mp4", done.ID)

	// An ordinary task that names other tasks resolves nothing.
	project := flowCaseProject
	ordinary, err := s.CreateTask(t.Context(), Task{Lane: flowCaseName("lane"), Title: fmt.Sprintf("hk %d 후속 %s", done.ID, sha), Kind: "implement", Priority: 5, CreatedBy: "flow-case", Project: &project})
	flowMust(t, err)
	wantReferenced(t, referencedRead(t, s, ordinary), false)

	request := referencedRequest(t, s, fmt.Sprintf("보관 hk %d", done.ID), "본문")
	before := referencedRead(t, s, request)
	if a := before.Groups[0].Attachments[0]; a.ArchivedAt != nil || a.ArchiveLocation != "" || a.CreatedBy != "node" || a.SizeBytes != 3 {
		t.Fatalf("live attachment = %+v", a.Attachment)
	}
	now := time.Now().UTC().Add(30 * 24 * time.Hour).Truncate(time.Microsecond)
	location := "fleet-artifacts/archive/tasks/" + strconv.FormatInt(done.ID, 10) + "/kept.mp4"
	_, err = s.RecordAttachmentArchive(t.Context(), sha, location, 3, now)
	flowMust(t, err)
	after := referencedRead(t, s, request)
	if a := after.Groups[0].Attachments[0]; a.ArchivedAt == nil || !a.ArchivedAt.Equal(now) || a.ArchiveLocation != location {
		t.Fatalf("archived attachment = %+v", a.Attachment)
	}
	if !reflect.DeepEqual(referencedShape(before), referencedShape(after)) {
		t.Fatalf("archiving changed the listing: %q then %q", referencedShape(before), referencedShape(after))
	}
}

// The read's statement count does not grow with the tasks or addresses named.
func TestReferencedAttachmentsStatementCountIsFixed(t *testing.T) {
	s, counter := countingStore(t, "referenced_statements")
	var ids []int64
	var shas []string
	for i := range 5 {
		task := flowCaseTask(t, s, "implement")
		ids = append(ids, task.ID)
		shas = append(shas, referencedPut(t, s, fmt.Sprintf("count-%d.png", i), "image/png", task.ID))
	}
	for i := range 15 {
		shas = append(shas, referencedPut(t, s, fmt.Sprintf("loose-%d.png", i), "image/png"))
	}
	count := func(request Task) int64 {
		counter.Reset()
		if files := referencedRead(t, s, request); len(files.Groups) == 0 {
			t.Fatal("no groups")
		}
		return counter.QueryCount()
	}
	one := referencedRequest(t, s, "하나", fmt.Sprintf("hk %d %s", ids[0], shas[5]))
	body := strings.Join(shas, " ")
	for _, id := range ids {
		body += fmt.Sprintf(" hk %d", id)
	}
	many := referencedRequest(t, s, "여럿", body)
	if a, b := count(one), count(many); a != b {
		t.Fatalf("statements = %d for one name, %d for five tasks and twenty addresses", a, b)
	}
}

// referencedEqualTimes gives every listed file one created_at, so the own list
// and the exclusion break the tie by content address alone.
func referencedEqualTimes(t *testing.T, s *Store, shas []string) {
	t.Helper()
	at := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	for _, sha := range shas {
		_, err := s.db().Exec(t.Context(), s.q(`UPDATE attachments SET created_at=$1 WHERE sha256=$2`, `UPDATE attachments SET created_at=? WHERE sha256=?`), at, sha)
		flowMust(t, err)
	}
}

// referencedHundredOneNames are the names of 101 files; their content addresses
// are known before anything is stored. With one created_at the own list keeps
// the 100 smallest addresses, so the largest one is the file it leaves out. It
// returns that address and the file's name.
func referencedHundredOneNames() (names []string, leftOut, leftOutName string) {
	var shas []string
	for i := range 101 {
		name := fmt.Sprintf("eq-%03d.png", i)
		names = append(names, name)
		shas = append(shas, referencedSHA(name))
	}
	leftOut = slices.Max(shas)
	for _, name := range names {
		if referencedSHA(name) == leftOut {
			leftOutName = name
		}
	}
	return names, leftOut, leftOutName
}

// referencedOwnListCase: a request holds 101 files, all also on a named task.
// Only the file its own list leaves out may appear, once, in the named group.
func referencedOwnListCase(t *testing.T, s *Store) {
	named := flowCaseTask(t, s, "implement")
	names, leftOut, leftOutName := referencedHundredOneNames()
	plain := referencedRequest(t, s, "own list", fmt.Sprintf("hk %d", named.ID))
	var shas []string
	for _, name := range names {
		shas = append(shas, referencedPut(t, s, name, "image/png", named.ID, plain.ID))
	}
	referencedEqualTimes(t, s, shas)

	own, more, err := s.OwnAttachments(t.Context(), "task", strconv.FormatInt(plain.ID, 10))
	flowMust(t, err)
	if !more || len(own) != OwnAttachmentLimit {
		t.Fatalf("own list = %d files, more=%t", len(own), more)
	}
	ownSet := map[string]bool{}
	for _, a := range own {
		ownSet[a.SHA256] = true
	}
	if ownSet[leftOut] {
		t.Fatal("the largest address is on the own list; the tie order is not by address")
	}
	// Without the citation: the named group is exactly the files the own list
	// does not return, each once.
	var left []string
	for _, sha := range shas {
		if !ownSet[sha] {
			left = append(left, sha)
		}
	}
	files := referencedRead(t, s, plain)
	wantReferenced(t, files, false, fmt.Sprintf("%d: %s", named.ID, leftOutName))
	if got := files.Groups[0].Attachments[0].SHA256; !slices.Equal(left, []string{got}) {
		t.Fatalf("group holds %q, the own list leaves out %q", got, left)
	}

	// With the citation the same file is on the named group, marked cited, once.
	cited := referencedRequest(t, s, "own list cited", fmt.Sprintf("hk %d %s", named.ID, leftOut))
	for _, name := range names {
		referencedPut(t, s, name, "image/png", named.ID, plain.ID, cited.ID)
	}
	referencedEqualTimes(t, s, shas)
	citedOwn, _, err := s.OwnAttachments(t.Context(), "task", strconv.FormatInt(cited.ID, 10))
	flowMust(t, err)
	if len(citedOwn) != len(own) || citedOwn[0].SHA256 != own[0].SHA256 || citedOwn[99].SHA256 != own[99].SHA256 {
		t.Fatal("the cited request's own list differs from the plain request's")
	}
	wantReferenced(t, referencedRead(t, s, cited), false, fmt.Sprintf("%d: %s*", named.ID, leftOutName))
}

// referencedOwnUnlistedCase: the request holds 101 files and no named task
// does. The file its own list leaves out is cited, so it is grouped as a file
// no task holds, as if the request held nothing.
func referencedOwnUnlistedCase(t *testing.T, s *Store) {
	names, leftOut, leftOutName := referencedHundredOneNames()
	request := referencedRequest(t, s, "own unlisted", "파일 "+leftOut)
	var shas []string
	for _, name := range names {
		shas = append(shas, referencedPut(t, s, name, "image/png", request.ID))
	}
	referencedEqualTimes(t, s, shas)
	own, _, err := s.OwnAttachments(t.Context(), "task", strconv.FormatInt(request.ID, 10))
	flowMust(t, err)
	for _, a := range own {
		if a.SHA256 == leftOut {
			t.Fatal("the cited file is on the own list")
		}
	}
	wantReferenced(t, referencedRead(t, s, request), false, "0: "+leftOutName+"*")
}

// referencedTwoNamedCitedCase: a file two named tasks hold and the body cites
// is listed once, in the first of them; uncited, it is listed once too.
func referencedTwoNamedCitedCase(t *testing.T, s *Store) {
	a := flowCaseTask(t, s, "implement")
	b := flowCaseTask(t, s, "implement")
	shared := referencedPut(t, s, "two-named.mp4", "video/mp4", a.ID, b.ID)
	wantReferenced(t, referencedRead(t, s, referencedRequest(t, s, "두 작업 인용",
		fmt.Sprintf("hk %d hk %d 파일 %s", a.ID, b.ID, shared))), false, fmt.Sprintf("%d: two-named.mp4*", a.ID))
	wantReferenced(t, referencedRead(t, s, referencedRequest(t, s, "두 작업",
		fmt.Sprintf("hk %d hk %d", a.ID, b.ID))), false, fmt.Sprintf("%d: two-named.mp4", a.ID))
}
