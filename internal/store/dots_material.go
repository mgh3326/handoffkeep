package store

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/mgh3326/handoffkeep/internal/guard"
)

// A service request may name its kind of work (hk 12437, operator decision
// 676 A). hk then refuses it before it is written, and so before an outside
// agent sees it, when the material of that kind is missing or cannot be opened.
// A request that names no work is stored as it always was, so an older CLI
// keeps working.
const (
	RequestWorkDraw     = "draw"
	RequestWorkTry      = "try"
	RequestWorkResearch = "research"
	RequestWorkOpinion  = "opinion"

	RequestNeedsNone     = "none"
	RequestNeedsOperator = "operator"
	RequestNeedsMac      = "mac"
)

const (
	maxRequestAttachments  = 20
	maxRequestLineBytes    = 1000
	maxRequestAddressBytes = 2048
)

// RequestWork is what a request that names its work says about itself. It is
// stored in tasks.refs.work, written only at creation, and returned by
// agent_inbox as "work". The stored body starts with the same facts, so a
// reader without the field still sees them.
type RequestWork struct {
	Kind         string   `json:"kind"`
	Attachments  []string `json:"attachments,omitempty"`
	ScreenCommit string   `json:"screen_commit,omitempty"`
	ScreenDate   string   `json:"screen_date,omitempty"`
	Keep         string   `json:"keep,omitempty"`
	MayChange    string   `json:"may_change,omitempty"`
	Address      string   `json:"address,omitempty"`
	Needs        []string `json:"needs,omitempty"`
}

// RequestFiles asks the file store about the attachments a request names.
// ObjectSizes returns the size of each content address the store holds; one it
// does not hold is absent. An error means the store did not answer for all of
// them in time. No file is read.
type RequestFiles interface {
	ObjectSizes(ctx context.Context, shas []string) (map[string]int64, error)
}

// The two refusals of a request that names its work. Each one's reason is
// store-authored Korean; it quotes nothing of the caller's but content
// addresses that have the sha256 shape.
var (
	// ErrRequestMaterialMissing: something the work needs is not there, or is
	// there and cannot be opened.
	ErrRequestMaterialMissing = errors.New("request_material_missing")
	// ErrRequestMaterialUnchecked: the file store did not answer, so nothing
	// is known about the files either way.
	ErrRequestMaterialUnchecked = errors.New("request_material_unchecked")
)

var (
	screenCommitRE = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	// bodySHA256RE finds a content address written in a request body.
	bodySHA256RE = regexp.MustCompile(`\b[0-9a-fA-F]{64}\b`)
	// bodyDocFileRE finds the document keys that end in a digest, such as
	// "reports/<job>/sha256/<digest>.md": that digest names a document, not an
	// attachment.
	bodyDocFileRE = regexp.MustCompile(`/[0-9a-fA-F]{64}\.[A-Za-z]+`)
)

var requestWorkNames = map[string]string{
	RequestWorkDraw:     "그리기",
	RequestWorkTry:      "써 보기",
	RequestWorkResearch: "조사",
	RequestWorkOpinion:  "의견",
}

var requestNeedsNames = map[string]string{
	RequestNeedsNone:     "없음",
	RequestNeedsOperator: "운영자",
	RequestNeedsMac:      "Mac",
}

// requestWork gathers the work fields of an input in their canonical form, or
// nil for a request that names no work and carries none of the fields.
func requestWork(in DotsRequestInput) *RequestWork {
	w := RequestWork{
		Kind:         strings.TrimSpace(in.Work),
		Attachments:  canonicalWords(in.Attachments),
		ScreenCommit: strings.ToLower(strings.TrimSpace(in.ScreenCommit)),
		ScreenDate:   strings.TrimSpace(in.ScreenDate),
		Keep:         strings.TrimSpace(in.Keep),
		MayChange:    strings.TrimSpace(in.MayChange),
		Address:      strings.TrimSpace(in.Address),
		Needs:        canonicalWords(in.Needs),
	}
	if w.Kind == "" && len(w.Attachments) == 0 && w.ScreenCommit == "" && w.ScreenDate == "" &&
		w.Keep == "" && w.MayChange == "" && w.Address == "" && len(w.Needs) == 0 {
		return nil
	}
	return &w
}

// canonicalWords trims and lower-cases each word and returns them sorted,
// without repeats, so the same facts in another order are the same request.
func canonicalWords(words []string) []string {
	if len(words) == 0 {
		return nil
	}
	out := make([]string, len(words))
	for i, word := range words {
		out[i] = strings.ToLower(strings.TrimSpace(word))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// requestWorkLines is the Korean lines the stored body starts with, one per
// fact.
func requestWorkLines(w RequestWork) string {
	var b strings.Builder
	line := func(label, value string) {
		if value != "" {
			b.WriteString("[" + label + "] " + value + "\n")
		}
	}
	line("작업 종류", requestWorkNames[w.Kind]+" ("+w.Kind+")")
	line("첨부", strings.Join(w.Attachments, ", "))
	var screen []string
	if w.ScreenCommit != "" {
		screen = append(screen, "커밋 "+w.ScreenCommit)
	}
	if w.ScreenDate != "" {
		screen = append(screen, "날짜 "+w.ScreenDate)
	}
	line("화면", strings.Join(screen, ", "))
	line("고정할 것", w.Keep)
	line("바꿔도 되는 것", w.MayChange)
	line("시험 주소", w.Address)
	needs := make([]string, len(w.Needs))
	for i, need := range w.Needs {
		needs[i] = requestNeedsNames[need]
	}
	line("필요한 것", strings.Join(needs, ", "))
	return b.String()
}

// checkRequestWorkKind refuses work fields without a work, and a work outside
// the four. Nothing else of the table can be judged without one.
func checkRequestWorkKind(w *RequestWork) error {
	if w == nil {
		return nil
	}
	if w.Kind == "" {
		return dotsRequestInvalid("일 종류 없이 자료를 보냈습니다: --work draw|try|research|opinion 을 같이 지정하세요")
	}
	if requestWorkNames[w.Kind] == "" {
		return dotsRequestInvalid("--work 는 draw, try, research, opinion 중 하나여야 합니다")
	}
	return nil
}

// requestBodySHAs returns the content addresses the body cites as files, in
// lower case, without repeats.
func requestBodySHAs(body string) []string {
	return canonicalWords(bodySHA256RE.FindAllString(bodyDocFileRE.ReplaceAllString(body, "/"), -1))
}

// requestMaterialProblems is the table: every item the request's work needs
// and does not have, and every field that is not in its form, each with the
// flag that supplies it. files holds the proven-present attachments' MIME
// types, given and cited in the body alike; now judges the screen date.
func requestMaterialProblems(in DotsRequestInput, w RequestWork, files []string, now time.Time) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	switch in.Type {
	case DotsRequestCreateMockup, DotsRequestCreateAsset:
		if w.Kind != RequestWorkDraw {
			add("--type %s 은 --work draw 로만 보냅니다", in.Type)
		}
	case DotsRequestReviewImplementation:
		if w.Kind != RequestWorkTry && w.Kind != RequestWorkOpinion {
			add("--type %s 은 --work try 또는 --work opinion 으로만 보냅니다", in.Type)
		}
	}

	// The form of what was given, whatever the work needs of it.
	if len(w.Attachments) > maxRequestAttachments {
		add("--attachment 는 최대 %d개입니다", maxRequestAttachments)
	}
	if slices.ContainsFunc(w.Attachments, func(sha string) bool { return !ValidSHA256(sha) }) {
		add("--attachment 값은 첨부의 sha256(hex 64자리)이어야 합니다")
	}
	if w.ScreenCommit != "" && !screenCommitRE.MatchString(w.ScreenCommit) {
		add("--screen-commit 은 커밋 SHA(hex 7~40자리)여야 합니다")
	}
	if w.ScreenDate != "" && !validScreenDate(w.ScreenDate, now) {
		add("--screen-date 는 YYYY-MM-DD 또는 RFC3339 시각이어야 하고 미래일 수 없습니다")
	}
	for _, field := range []struct{ flag, value string }{{"--keep", w.Keep}, {"--may-change", w.MayChange}} {
		if len(field.value) > maxRequestLineBytes || strings.ContainsFunc(field.value, isLineBreakOrControl) {
			add("%s 는 %d바이트 이하의 한 줄이어야 합니다", field.flag, maxRequestLineBytes)
		}
	}
	if w.Address != "" && !validRequestAddress(w.Address) {
		add("--address 는 써 볼 수 있는 https:// 링크여야 합니다")
	}
	if slices.ContainsFunc(w.Needs, func(need string) bool { return requestNeedsNames[need] == "" }) ||
		(len(w.Needs) > 1 && slices.Contains(w.Needs, RequestNeedsNone)) {
		add("--needs 는 none, operator, mac 중에서 고르고 none 은 혼자만 씁니다")
	}

	// The table.
	hasFile := len(w.Attachments) > 0 || len(requestBodySHAs(in.Body)) > 0
	screenNeeded := false
	switch w.Kind {
	case RequestWorkDraw:
		// Decisions 347 and 349: an asset made from source material has no
		// build, so it has no screen.
		screenNeeded = in.Type != DotsRequestCreateAsset || !hasDotsSourceMaterial(dotsRequestSections(in.Body)["[입력]"])
	case RequestWorkTry:
		screenNeeded = true
		if w.Address == "" && !hasFile {
			add("써 볼 것이 필요합니다: --address https://... 또는 --attachment SHA256")
		}
	case RequestWorkOpinion:
		screenNeeded = slices.ContainsFunc(files, isScreenMIME)
	}
	if w.Kind == RequestWorkDraw || w.Kind == RequestWorkOpinion {
		if w.Keep == "" {
			add(`고정할 것이 필요합니다: --keep "..."`)
		}
		if w.MayChange == "" {
			add(`바꿔도 되는 것이 필요합니다: --may-change "..."`)
		}
		if !hasFile && len(in.DocKeys) == 0 {
			add("자료가 필요합니다: --attachment SHA256 또는 --doc KEY")
		}
	}
	// Half a screen is refused on every work: a commit with no date, or a date
	// with no commit, does not say which screen is meant.
	if screenNeeded || w.ScreenCommit != "" || w.ScreenDate != "" {
		if w.ScreenCommit == "" {
			add("화면의 커밋이 필요합니다: --screen-commit SHA")
		}
		if w.ScreenDate == "" {
			add("화면의 날짜가 필요합니다: --screen-date YYYY-MM-DD")
		}
	}
	if len(w.Needs) == 0 {
		add("누가 더 필요한지 적어야 합니다: --needs none|operator|mac")
	}
	return problems
}

func isLineBreakOrControl(r rune) bool {
	return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
}

func isScreenMIME(mime string) bool {
	mime = strings.ToLower(mime)
	return strings.HasPrefix(mime, "image/") || strings.HasPrefix(mime, "video/")
}

// validScreenDate takes a day or an RFC3339 time that is not in the future. A
// day is judged against today in KST, the fleet's date.
func validScreenDate(value string, now time.Time) bool {
	if day, err := time.Parse(time.DateOnly, value); err == nil {
		return day.Format(time.DateOnly) <= now.In(time.FixedZone("KST", 9*3600)).Format(time.DateOnly)
	}
	at, err := time.Parse(time.RFC3339, value)
	return err == nil && !at.After(now)
}

func validRequestAddress(value string) bool {
	if len(value) > maxRequestAddressBytes || strings.ContainsFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false
	}
	u, err := url.Parse(value)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil
}

// dotsRequestReplay answers a keyed request that was already filed: the first
// request, before anything about its material is asked again, so a file
// archived since does not turn a retry into a refusal. The same key with other
// input is refused as createDotsRequestTx refuses it.
func (s *Store) dotsRequestReplay(ctx context.Context, request preparedDotsRequest) (Task, bool, error) {
	if request.input.IdempotencyKey == "" {
		return Task{}, false, nil
	}
	tx, release, err := s.begin(ctx)
	if err != nil {
		return Task{}, false, err
	}
	defer release()
	defer tx.Rollback(ctx)
	existing, found, err := taskBySourceTx(ctx, tx, "dots", request.sourceRef)
	if err != nil || !found {
		return Task{}, false, err
	}
	if err := s.checkDotsRequestReplayTx(ctx, tx, existing, request); err != nil {
		return Task{}, false, err
	}
	return existing, true, nil
}

// checkRequestMaterial refuses a request whose work lacks its material, naming
// every missing item at once. It reads the attachment rows in one statement,
// asks the file store once for all of them, and writes nothing.
func (s *Store) checkRequestMaterial(ctx context.Context, in DotsRequestInput, w RequestWork) error {
	inBody := requestBodySHAs(in.Body)
	shas := slices.Clone(inBody)
	for _, sha := range w.Attachments {
		// A value that is not a sha256 is the table's to refuse.
		if ValidSHA256(sha) && !slices.Contains(shas, sha) {
			shas = append(shas, sha)
		}
	}
	slices.Sort(shas)
	// from names where the caller wrote the address.
	from := func(sha string) string {
		if slices.Contains(w.Attachments, sha) {
			return "--attachment " + sha
		}
		return "본문의 sha256 " + sha
	}

	rows, err := s.AttachmentsBySHA(ctx, shas)
	if err != nil {
		return err
	}
	var absent, held, mimes []string
	var problems []string
	for _, sha := range shas {
		x, ok := rows[sha]
		switch {
		case !ok:
			absent = append(absent, sha)
		case x.ArchivedAt != nil || x.ArchiveLocation != "" || x.HotDeletedAt != nil:
			// hk refuses to open or to attach a file once its archive copy is
			// recorded, whether or not the hot object is gone yet.
			problems = append(problems, from(sha)+": Drive 보관으로 옮겨진 첨부라 hk에서 열 수 없습니다. 파일을 다시 올리거나 다른 첨부를 쓰세요")
			mimes = append(mimes, x.MIME)
		default:
			held = append(held, sha)
			mimes = append(mimes, x.MIME)
		}
	}
	now := time.Now().UTC()
	absentStates, err := s.absentUploadStates(ctx, absent, now)
	if err != nil {
		return err
	}
	for _, sha := range absent {
		note, ok := absentUploadNotes[absentStates[sha]]
		if !ok {
			note = absentUploadNotes[""]
		}
		problems = append(problems, from(sha)+": "+note)
	}

	uncited, err := s.missingDocs(ctx, in.DocKeys)
	if err != nil {
		return err
	}
	for _, key := range uncited {
		// A key is the caller's input: one that looks like a secret is not
		// written back.
		if guard.Reject(key) != nil {
			key = "(값 생략)"
		}
		problems = append(problems, "--doc "+key+": hk에 없는 문서입니다")
	}
	var unanswered error
	if len(held) > 0 {
		var sizes map[string]int64
		if in.Files == nil {
			unanswered = errors.New("no file store")
		} else {
			sizes, unanswered = in.Files.ObjectSizes(ctx, held)
		}
		if unanswered == nil {
			for _, sha := range held {
				size, ok := sizes[sha]
				switch {
				case !ok:
					problems = append(problems, from(sha)+": 파일 저장소에 파일이 없습니다. handoffkeep attach put 으로 다시 올리세요")
				case size != rows[sha].SizeBytes:
					problems = append(problems, fmt.Sprintf("%s: 저장소의 크기 %d바이트가 기록 %d바이트와 다릅니다", from(sha), size, rows[sha].SizeBytes))
				}
			}
		}
	}

	problems = append(requestMaterialProblems(in, w, mimes, now), problems...)
	list := ""
	if len(problems) > 0 {
		list = "\n- " + strings.Join(problems, "\n- ")
	}
	if unanswered != nil {
		log.Printf("dots.request_material_check_failed files=%d err=%q", len(held), unanswered)
		reason := "파일 저장소가 답하지 않아 첨부 " + strconv.Itoa(len(held)) + "개를 확인하지 못했습니다. 요청을 보내지 않았으니 잠시 뒤 다시 보내세요"
		if list != "" {
			reason += ". 이와 별개로 빠진 것:" + list
		}
		return fmt.Errorf("%w: %s", ErrRequestMaterialUnchecked, reason)
	}
	if list != "" {
		return fmt.Errorf("%w: 요청을 보내지 않았습니다. 빠진 것:%s", ErrRequestMaterialMissing, list)
	}
	return nil
}

// absentUpload is what hk can say about an attachment it does not hold: an
// upload still on its way, one refused, or one whose ticket ran out.
type absentUpload string

const (
	absentUploadUnfinished absentUpload = "unfinished"
	absentUploadRefused    absentUpload = "refused"
	absentUploadExpired    absentUpload = "expired"
)

// absentUploadNotes is the Korean reason for each state. The "" entry is an
// attachment with no upload row at all.
var absentUploadNotes = map[absentUpload]string{
	absentUploadUnfinished: "업로드가 끝나지 않았습니다. 업로드를 끝낸 뒤 다시 보내세요",
	absentUploadRefused:    "업로드가 거절되어 hk에 없는 첨부입니다. handoffkeep attach put 으로 다시 올리세요",
	absentUploadExpired:    "업로드 기한이 지나 hk에 없는 첨부입니다. handoffkeep attach put 으로 다시 올리세요",
	"":                     "hk에 없는 첨부입니다. handoffkeep attach put 으로 올리세요",
}

// absentUploadState judges the uploads of one sha256, newest first. An upload
// that can still finish (completing, or pending with its ticket still valid)
// wins over any refused or expired one; otherwise the newest judged upload
// decides. A done upload is not judged: it holds its attachment. judged is
// false when no upload is judged.
func absentUploadState(uploads []AttachmentUpload, now time.Time) (state absentUpload, judged bool) {
	for _, u := range uploads {
		s, ok := judgeUpload(u, now)
		if !ok {
			continue
		}
		if s == absentUploadUnfinished {
			return s, true
		}
		if !judged {
			state, judged = s, true
		}
	}
	return state, judged
}

// judgeUpload reads one upload row with the same ticket rule the completion
// uses: the ticket is valid while now is before its expires_at.
func judgeUpload(u AttachmentUpload, now time.Time) (absentUpload, bool) {
	switch {
	case u.Status == AttachmentUploadCompleting:
		return absentUploadUnfinished, true
	case u.Status == AttachmentUploadPending && now.Before(u.ExpiresAt):
		return absentUploadUnfinished, true
	case u.Status == AttachmentUploadPending:
		return absentUploadExpired, true
	case u.Status == AttachmentUploadRefused && u.Reason == AttachmentUploadReasonExpired:
		return absentUploadExpired, true
	case u.Status == AttachmentUploadRefused:
		return absentUploadRefused, true
	}
	return "", false
}

// absentUploadStates returns the state of each of shas that has an upload
// judged by absentUploadState. A sha with no judged upload is absent from the
// map. It reads all the uploads in one statement, newest first.
func (s *Store) absentUploadStates(ctx context.Context, shas []string, now time.Time) (map[string]absentUpload, error) {
	out := map[string]absentUpload{}
	if len(shas) == 0 {
		return out, nil
	}
	p := &sqlArgs{dialect: s.dialect}
	rows, err := s.db().Query(ctx, `SELECT `+uploadColumns+` FROM attachment_uploads WHERE sha256 IN (`+addList(p, shas)+`) ORDER BY created_at DESC, id DESC`, p.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	bySHA := map[string][]AttachmentUpload{}
	for rows.Next() {
		u, err := scanUpload(rows)
		if err != nil {
			return nil, err
		}
		bySHA[u.SHA256] = append(bySHA[u.SHA256], u)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for sha, uploads := range bySHA {
		if state, judged := absentUploadState(uploads, now); judged {
			out[sha] = state
		}
	}
	return out, nil
}

// missingDocs returns the cited keys that name no stored document, in one
// statement.
func (s *Store) missingDocs(ctx context.Context, keys []string) ([]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	p := &sqlArgs{dialect: s.dialect}
	column := "key"
	if s.dialect == mysqlDialect {
		column = "`key`"
	}
	rows, err := s.db().Query(ctx, `SELECT `+column+` FROM documents WHERE `+column+` IN (`+addList(p, keys)+`)`, p.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	stored := map[string]bool{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		stored[key] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var missing []string
	for _, key := range keys {
		if !stored[key] {
			missing = append(missing, key)
		}
	}
	return missing, nil
}

// linkRequestFilesTx attaches the files a request names to its task, in the
// transaction that creates it. It locks their rows first, as every writer of an
// attachment ref does (lockorder.go), so a file cannot be archived between the
// check and the link. One statement locks them all and one inserts all refs.
func linkRequestFilesTx(ctx context.Context, tx transaction, dialect storeDialect, taskID int64, shas []string) error {
	if len(shas) == 0 {
		return nil
	}
	p := &sqlArgs{dialect: dialect}
	rows, err := tx.Query(ctx, `SELECT sha256 FROM attachments WHERE archived_at IS NULL AND hot_deleted_at IS NULL AND sha256 IN (`+addList(p, shas)+`) ORDER BY sha256 FOR UPDATE`, p.args...)
	if err != nil {
		return err
	}
	locked := 0
	for rows.Next() {
		locked++
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if locked != len(shas) {
		return fmt.Errorf("%w: 확인한 뒤에 첨부가 보관으로 옮겨졌습니다. 요청을 보내지 않았으니 다시 보내세요", ErrRequestMaterialMissing)
	}
	p = &sqlArgs{dialect: dialect}
	ref := strconv.FormatInt(taskID, 10)
	values := make([]string, len(shas))
	for i, sha := range shas {
		values[i] = "(" + p.add(sha) + ",'task'," + p.add(ref) + ")"
	}
	query := `INSERT INTO attachment_refs(sha256,ref_kind,ref_id) VALUES ` + strings.Join(values, ",")
	if dialect == mysqlDialect {
		query += ` ON DUPLICATE KEY UPDATE sha256=sha256`
	} else {
		query += ` ON CONFLICT DO NOTHING`
	}
	_, err = tx.Exec(ctx, query, p.args...)
	return err
}

// validRequestWork reports whether a stored refs.work is well-formed. It is
// looser than the table: a stored request must stay able to move.
func validRequestWork(w RequestWork) bool {
	if requestWorkNames[w.Kind] == "" || len(w.Attachments) > maxRequestAttachments || len(w.Needs) > 3 {
		return false
	}
	return !slices.ContainsFunc(w.values(), func(v string) bool { return !validText(v, 4096) })
}

// values is every text the work carries, for the size and secret checks.
func (w RequestWork) values() []string {
	out := []string{w.Kind, w.ScreenCommit, w.ScreenDate, w.Keep, w.MayChange, w.Address}
	return append(append(out, w.Needs...), w.Attachments...)
}
