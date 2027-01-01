package store

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	materialFile = strings.Repeat("a", 64)
	materialNow  = time.Date(2027, 1, 2, 3, 0, 0, 0, time.UTC)
)

// completeRequest is a request that has everything its work needs and nothing
// more, so taking one field away leaves exactly that item missing.
func completeRequest(work string) DotsRequestInput {
	in := DotsRequestInput{Title: "T", Body: "B", Work: work, Needs: []string{"none"}}
	screen := func() { in.ScreenCommit, in.ScreenDate = "9f14c82", "2027-01-01" }
	switch work {
	case RequestWorkDraw:
		in.Keep, in.MayChange, in.Attachments = "colors", "layout", []string{materialFile}
		screen()
	case RequestWorkTry:
		in.Address = "https://example.test/build"
		screen()
	case RequestWorkOpinion:
		in.Keep, in.MayChange, in.DocKeys = "colors", "layout", []string{"design/a"}
	}
	return in
}

// Every cell of the table of hk 12437, with the item present and missing, and
// the type rules. want lists the flag each problem must name, one per problem.
func TestRequestMaterialTable(t *testing.T) {
	const assetSource = "[입력] 원본: dashcam video 00:10-00:40"
	const assetBuild = "[입력] 커밋 9f14c82, 캡처 환경: 로컬"
	without := func(in *DotsRequestInput, item string) {
		switch item {
		case "keep":
			in.Keep = ""
		case "may-change":
			in.MayChange = ""
		case "material":
			in.Attachments, in.DocKeys, in.Address = nil, nil, ""
		case "commit":
			in.ScreenCommit = ""
		case "date":
			in.ScreenDate = ""
		case "screen":
			in.ScreenCommit, in.ScreenDate = "", ""
		case "needs":
			in.Needs = nil
		}
	}
	type row struct {
		name  string
		work  string
		edit  func(*DotsRequestInput)
		mimes []string
		want  []string
	}
	rows := []row{}
	// Present: the complete request of each work passes.
	for _, work := range []string{RequestWorkDraw, RequestWorkTry, RequestWorkResearch, RequestWorkOpinion} {
		rows = append(rows, row{name: work + " complete", work: work})
	}
	// Missing: one item at a time.
	for _, c := range []struct {
		work, item string
		want       []string
	}{
		{RequestWorkDraw, "keep", []string{"--keep"}},
		{RequestWorkDraw, "may-change", []string{"--may-change"}},
		{RequestWorkDraw, "material", []string{"--attachment SHA256 또는 --doc"}},
		{RequestWorkDraw, "commit", []string{"--screen-commit"}},
		{RequestWorkDraw, "date", []string{"--screen-date"}},
		{RequestWorkDraw, "screen", []string{"--screen-commit", "--screen-date"}},
		{RequestWorkDraw, "needs", []string{"--needs"}},
		{RequestWorkTry, "material", []string{"--address https://... 또는 --attachment"}},
		{RequestWorkTry, "commit", []string{"--screen-commit"}},
		{RequestWorkTry, "date", []string{"--screen-date"}},
		{RequestWorkTry, "screen", []string{"--screen-commit", "--screen-date"}},
		{RequestWorkTry, "needs", []string{"--needs"}},
		{RequestWorkTry, "keep", nil},
		{RequestWorkTry, "may-change", nil},
		{RequestWorkOpinion, "keep", []string{"--keep"}},
		{RequestWorkOpinion, "may-change", []string{"--may-change"}},
		{RequestWorkOpinion, "material", []string{"--attachment SHA256 또는 --doc"}},
		{RequestWorkOpinion, "screen", nil},
		{RequestWorkOpinion, "needs", []string{"--needs"}},
		{RequestWorkResearch, "keep", nil},
		{RequestWorkResearch, "may-change", nil},
		{RequestWorkResearch, "material", nil},
		{RequestWorkResearch, "screen", nil},
		{RequestWorkResearch, "needs", []string{"--needs"}},
	} {
		rows = append(rows, row{name: c.work + " without " + c.item, work: c.work, want: c.want,
			edit: func(in *DotsRequestInput) { without(in, c.item) }})
	}
	rows = append(rows,
		row{name: "draw with a document instead of a file", work: RequestWorkDraw, edit: func(in *DotsRequestInput) {
			in.Attachments, in.DocKeys = nil, []string{"design/a"}
		}},
		row{name: "draw with a file cited in the body", work: RequestWorkDraw, edit: func(in *DotsRequestInput) {
			in.Attachments, in.Body = nil, "see "+materialFile
		}},
		row{name: "draw with an address is not material", work: RequestWorkDraw, edit: func(in *DotsRequestInput) {
			in.Attachments, in.Address = nil, "https://example.test/x"
		}, want: []string{"--attachment SHA256 또는 --doc"}},
		row{name: "try with a file instead of an address", work: RequestWorkTry, edit: func(in *DotsRequestInput) {
			in.Address, in.Attachments = "", []string{materialFile}
		}},
		row{name: "try with a document is not something to try", work: RequestWorkTry, edit: func(in *DotsRequestInput) {
			in.Address, in.DocKeys = "", []string{"design/a"}
		}, want: []string{"--address"}},

		// opinion: the screen only for a picture or a video.
		row{name: "opinion on a picture without a screen", work: RequestWorkOpinion, mimes: []string{"image/png"}, want: []string{"--screen-commit", "--screen-date"}},
		row{name: "opinion on a video without a screen", work: RequestWorkOpinion, mimes: []string{"text/plain", "video/mp4"}, want: []string{"--screen-commit", "--screen-date"}},
		row{name: "opinion on a picture with a screen", work: RequestWorkOpinion, mimes: []string{"image/png"}, edit: func(in *DotsRequestInput) {
			in.ScreenCommit, in.ScreenDate = "9f14c82", "2027-01-01T09:00:00+09:00"
		}},
		row{name: "opinion on a pdf", work: RequestWorkOpinion, mimes: []string{"application/pdf"}},
		row{name: "half a screen on research", work: RequestWorkResearch, edit: func(in *DotsRequestInput) { in.ScreenCommit = "9f14c82" }, want: []string{"--screen-date"}},

		// CREATE_ASSET with source material has no screen (decisions 347, 349).
		row{name: "asset from source material", work: RequestWorkDraw, edit: func(in *DotsRequestInput) {
			without(in, "screen")
			in.Type, in.Body = DotsRequestCreateAsset, assetSource
		}},
		row{name: "asset from a build needs the screen", work: RequestWorkDraw, edit: func(in *DotsRequestInput) {
			without(in, "screen")
			in.Type, in.Body = DotsRequestCreateAsset, assetBuild
		}, want: []string{"--screen-commit", "--screen-date"}},
		row{name: "mockup from source material needs the screen", work: RequestWorkDraw, edit: func(in *DotsRequestInput) {
			without(in, "screen")
			in.Type, in.Body = DotsRequestCreateMockup, assetSource
		}, want: []string{"--screen-commit", "--screen-date"}},

		// Forms.
		row{name: "short commit", work: RequestWorkTry, edit: func(in *DotsRequestInput) { in.ScreenCommit = "9f14c8" }, want: []string{"--screen-commit"}},
		row{name: "40 hex commit", work: RequestWorkTry, edit: func(in *DotsRequestInput) { in.ScreenCommit = strings.Repeat("1", 40) }},
		row{name: "41 hex commit", work: RequestWorkTry, edit: func(in *DotsRequestInput) { in.ScreenCommit = strings.Repeat("1", 41) }, want: []string{"--screen-commit"}},
		// materialNow is 2027-01-02 12:00 in KST.
		row{name: "today", work: RequestWorkTry, edit: func(in *DotsRequestInput) { in.ScreenDate = "2027-01-02" }},
		row{name: "tomorrow", work: RequestWorkTry, edit: func(in *DotsRequestInput) { in.ScreenDate = "2027-01-03" }, want: []string{"--screen-date"}},
		row{name: "a later time", work: RequestWorkTry, edit: func(in *DotsRequestInput) { in.ScreenDate = "2027-01-02T03:00:01Z" }, want: []string{"--screen-date"}},
		row{name: "not a date", work: RequestWorkTry, edit: func(in *DotsRequestInput) { in.ScreenDate = "yesterday" }, want: []string{"--screen-date"}},
		row{name: "http address", work: RequestWorkTry, edit: func(in *DotsRequestInput) { in.Address = "http://example.test" }, want: []string{"--address"}},
		row{name: "address with a password", work: RequestWorkTry, edit: func(in *DotsRequestInput) { in.Address = "https://u:p@example.test" }, want: []string{"--address"}},
		row{name: "two lines to keep", work: RequestWorkDraw, edit: func(in *DotsRequestInput) { in.Keep = "a\nb" }, want: []string{"--keep"}},
		row{name: "not a sha256", work: RequestWorkDraw, edit: func(in *DotsRequestInput) { in.Attachments = []string{"abc"} }, want: []string{"--attachment"}},
		row{name: "operator and mac", work: RequestWorkResearch, edit: func(in *DotsRequestInput) { in.Needs = []string{"operator", "mac"} }},
		row{name: "none and mac", work: RequestWorkResearch, edit: func(in *DotsRequestInput) { in.Needs = []string{"none", "mac"} }, want: []string{"--needs"}},
		row{name: "unknown need", work: RequestWorkResearch, edit: func(in *DotsRequestInput) { in.Needs = []string{"phone"} }, want: []string{"--needs"}},
		row{name: "21 files", work: RequestWorkDraw, edit: func(in *DotsRequestInput) {
			in.Attachments = nil
			for i := range maxRequestAttachments + 1 {
				in.Attachments = append(in.Attachments, strings.Repeat("0", 62)+hex.EncodeToString([]byte{byte(i)}))
			}
		}, want: []string{"--attachment 는 최대 20개"}},
	)
	// Type rules. The request is otherwise complete, so only the type is wrong.
	for _, typ := range []string{DotsRequestCreateMockup, DotsRequestCreateAsset, DotsRequestReviewImplementation} {
		allowed := []string{RequestWorkDraw}
		if typ == DotsRequestReviewImplementation {
			allowed = []string{RequestWorkTry, RequestWorkOpinion}
		}
		for _, work := range []string{RequestWorkDraw, RequestWorkTry, RequestWorkResearch, RequestWorkOpinion} {
			var want []string
			if !slices.Contains(allowed, work) {
				want = []string{"--type " + typ}
			}
			rows = append(rows, row{name: typ + " with " + work, work: work, want: want,
				edit: func(in *DotsRequestInput) { in.Type = typ }})
		}
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			in := completeRequest(tc.work)
			if tc.edit != nil {
				tc.edit(&in)
			}
			problems := requestMaterialProblems(in, *requestWork(in), tc.mimes, materialNow)
			if len(problems) != len(tc.want) {
				t.Fatalf("problems=%q, want %q", problems, tc.want)
			}
			for _, want := range tc.want {
				if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, want) }) {
					t.Errorf("no problem names %q: %q", want, problems)
				}
			}
		})
	}
}

// A digest in a document key names a document, not an attachment.
func TestRequestBodySHAs(t *testing.T) {
	a, b, c := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	body := "sha256:" + strings.ToUpper(b) + " and " + a + ", again " + a +
		"\nhk:doc reports/job/sha256/" + c + ".md\nshort " + strings.Repeat("d", 63) + " long " + strings.Repeat("e", 65)
	if got := requestBodySHAs(body); !slices.Equal(got, []string{a, b}) {
		t.Fatalf("got %q", got)
	}
}

// A request that names no work is prepared as it always was: the same body and
// the same digest. One that names it leads with the facts, and the same facts
// in another order are the same request.
func TestPrepareDotsRequestWork(t *testing.T) {
	plain := DotsRequestInput{Title: "T", Body: "B\n", Project: "p", IdempotencyKey: "k"}
	got, err := prepareDotsRequest("caller", "caller", plain, true)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("T\x00B\n\x00caller\x00p"))
	if got.work != nil || got.item.Body != "B\n" || got.digest != hex.EncodeToString(sum[:]) {
		t.Fatalf("plain request changed: body=%q digest=%s work=%+v", got.item.Body, got.digest, got.work)
	}

	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	in := completeRequest(RequestWorkDraw)
	in.IdempotencyKey, in.Type = "k", ""
	in.Attachments, in.Needs = []string{b, a, b}, []string{"operator", "mac"}
	in.Address = "https://example.test/x"
	first, err := prepareDotsRequest("caller", "caller", in, true)
	if err != nil {
		t.Fatal(err)
	}
	want := "[작업 종류] 그리기 (draw)\n" +
		"[첨부] " + a + ", " + b + "\n" +
		"[화면] 커밋 9f14c82, 날짜 2027-01-01\n" +
		"[고정할 것] colors\n" +
		"[바꿔도 되는 것] layout\n" +
		"[시험 주소] https://example.test/x\n" +
		"[필요한 것] Mac, 운영자\n" +
		"B"
	if first.item.Body != want {
		t.Fatalf("body=\n%s\nwant\n%s", first.item.Body, want)
	}
	in.Attachments, in.Needs = []string{a, b}, []string{"mac", "operator"}
	again, err := prepareDotsRequest("caller", "caller", in, true)
	if err != nil || again.digest != first.digest {
		t.Fatalf("reordered digest=%s want %s err=%v", again.digest, first.digest, err)
	}
	in.Keep = "other"
	changed, err := prepareDotsRequest("caller", "caller", in, true)
	if err != nil || changed.digest == first.digest {
		t.Fatalf("changed input kept the digest, err=%v", err)
	}

	for name, bad := range map[string]DotsRequestInput{
		"fields without work": {Title: "T", Body: "B", Keep: "x"},
		"unknown work":        {Title: "T", Body: "B", Work: "paint"},
	} {
		if _, err := prepareDotsRequest("caller", "caller", bad, true); err == nil || !strings.HasPrefix(err.Error(), "invalid_context: ") || !strings.Contains(err.Error(), "--work") {
			t.Errorf("%s: err=%v", name, err)
		}
	}
}
