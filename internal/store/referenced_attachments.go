package store

import (
	"context"
	"slices"
	"strconv"
	"strings"
)

// The files a service request points at (hk 10403). A review request often
// keeps its pictures and videos on another task and names it as "hk <id>", or
// names only a file's content address; the console lists those files beside
// the request's own.
const (
	// referencedTaskLimit caps how many tasks one request may name.
	referencedTaskLimit = 5
	// referencedSHALimit caps how many content addresses one body may cite.
	referencedSHALimit = 20
	// referencedGroupLimit caps one group's files. Cited files sort first and
	// are fewer than this, so the cap never drops one.
	referencedGroupLimit = 100
)

// OwnAttachmentLimit caps the files a task's or a document's own list returns,
// newest first. The console's own list and the referenced-file exclusion both
// read it through OwnAttachments, so the two cannot drift apart.
const OwnAttachmentLimit = 100

// OwnAttachments returns the first OwnAttachmentLimit files of one holder, in
// ListAttachments' order, and whether the holder has more.
func (s *Store) OwnAttachments(ctx context.Context, refKind, refID string) ([]Attachment, bool, error) {
	rows, err := s.ListAttachments(ctx, refKind, refID, OwnAttachmentLimit+1)
	if err != nil {
		return nil, false, err
	}
	if len(rows) > OwnAttachmentLimit {
		return rows[:OwnAttachmentLimit], true, nil
	}
	return rows, false, nil
}

// ReferencedAttachment is one file a request points at. Cited is true when the
// request's body names its content address.
type ReferencedAttachment struct {
	Attachment
	Cited bool
}

// ReferencedGroup is the files of one task. TaskID 0, with an empty title,
// holds cited files that no task holds.
type ReferencedGroup struct {
	TaskID      int64
	Title       string
	Attachments []ReferencedAttachment
	Truncated   bool
}

// ReferencedFiles is every file a request points at, each listed once.
// Truncated means the request names more tasks or content addresses than were
// read.
type ReferencedFiles struct {
	Groups    []ReferencedGroup
	Truncated bool
}

// referencedKindOrder sorts videos, then images, then the rest, newest first.
const referencedKindOrder = `CASE WHEN LOWER(a.mime) LIKE 'video/%' THEN 0 WHEN LOWER(a.mime) LIKE 'image/%' THEN 1 ELSE 2 END, a.created_at DESC, a.sha256`

const referencedColumns = `a.sha256,a.size_bytes,a.mime,a.original_name,a.created_by,a.created_at,a.archived_at,a.archive_location,COALESCE(a.archive_file_id,'') AS archive_file_id`

func scanReferenced(row interface{ Scan(...any) error }, x *Attachment, extra any) error {
	var fileID string
	if err := row.Scan(&x.SHA256, &x.SizeBytes, &x.MIME, &x.OriginalName, &x.CreatedBy, &x.CreatedAt, &x.ArchivedAt, &x.ArchiveLocation, &fileID, extra); err != nil {
		return err
	}
	x.setArchiveURL(fileID)
	return nil
}

// sqlArgs collects the arguments of one statement and writes each one's
// placeholder. MySQL binds by position, so add must be called in the order the
// placeholders appear in the statement.
type sqlArgs struct {
	dialect storeDialect
	args    []any
}

func (p *sqlArgs) add(v any) string {
	p.args = append(p.args, v)
	if p.dialect == mysqlDialect {
		return "?"
	}
	return "$" + strconv.Itoa(len(p.args))
}

func addList[T any](p *sqlArgs, values []T) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = p.add(v)
	}
	return strings.Join(parts, ",")
}

// ReferencedAttachments reads the files a service request points at. Only a
// service request is resolved: an ordinary task names many tasks as background,
// so it answers no group. The number of statements does not grow with the
// number of tasks or content addresses named.
func (s *Store) ReferencedAttachments(ctx context.Context, request Task) (ReferencedFiles, error) {
	out := ReferencedFiles{Groups: []ReferencedGroup{}}
	if !IsHKDotsRequest(request) {
		return out, nil
	}
	var body string
	if request.BodyDoc != "" {
		key, _, _ := strings.Cut(request.BodyDoc, "#")
		doc, found, err := s.GetDocument(ctx, key)
		if err != nil {
			return out, err
		}
		if found {
			body = doc.Body
		}
	}
	named := NamedTaskIDs(request.ID, referencedTaskLimit+1, request.Title, body)
	if len(named) > referencedTaskLimit {
		named, out.Truncated = named[:referencedTaskLimit], true
	}
	shas, more := citedSHAs(body, referencedSHALimit)
	out.Truncated = out.Truncated || more

	// The files the request's own list returns are on its page, so the groups
	// leave out exactly those, cited or not. Any other file the request holds is
	// read as if the request held none of it: its holder is dropped here.
	own, _, err := s.OwnAttachments(ctx, "task", strconv.FormatInt(request.ID, 10))
	if err != nil {
		return out, err
	}
	ownSHAs := make([]string, len(own))
	for i, a := range own {
		ownSHAs[i] = a.SHA256
	}
	cited, holders, err := s.citedHolders(ctx, shas)
	if err != nil {
		return out, err
	}
	for sha, ids := range holders {
		holders[sha] = slices.DeleteFunc(ids, func(id int64) bool { return id == request.ID })
	}
	cited = slices.DeleteFunc(cited, func(a Attachment) bool { return slices.Contains(ownSHAs, a.SHA256) })

	lookup := slices.Clone(named)
	for _, a := range cited {
		lookup = append(lookup, holders[a.SHA256]...)
	}
	titles, err := s.taskTitles(ctx, lookup)
	if err != nil {
		return out, err
	}
	named = slices.DeleteFunc(named, func(id int64) bool { _, ok := titles[id]; return !ok })

	// A cited file goes to the first named task holding it, else to the lowest
	// task holding it (0 when none does).
	citedSet := map[string]bool{}
	citedNamed := map[int64]bool{}
	loose := map[int64][]ReferencedAttachment{}
	for _, a := range cited {
		citedSet[a.SHA256] = true
		if i := slices.IndexFunc(named, func(id int64) bool { return slices.Contains(holders[a.SHA256], id) }); i >= 0 {
			citedNamed[named[i]] = true
			continue
		}
		var lowest int64
		if ids := holders[a.SHA256]; len(ids) > 0 {
			lowest = slices.Min(ids)
		}
		loose[lowest] = append(loose[lowest], ReferencedAttachment{Attachment: a, Cited: true})
	}

	// Named groups in response order: those with a cited file first, then the
	// others, each in the order named. A file two tasks hold stays in the
	// first.
	var first, rest []int64
	for _, id := range named {
		if citedNamed[id] {
			first = append(first, id)
		} else {
			rest = append(rest, id)
		}
	}
	files, err := s.referencedTaskFiles(ctx, append(slices.Clone(first), rest...), shas, ownSHAs)
	if err != nil {
		return out, err
	}
	addNamed := func(ids []int64) {
		for _, id := range ids {
			list := files[id]
			if len(list) == 0 {
				continue
			}
			group := ReferencedGroup{TaskID: id, Title: titles[id]}
			if len(list) > referencedGroupLimit {
				list, group.Truncated = list[:referencedGroupLimit], true
			}
			group.Attachments = make([]ReferencedAttachment, len(list))
			for i, a := range list {
				group.Attachments[i] = ReferencedAttachment{Attachment: a, Cited: citedSet[a.SHA256]}
			}
			out.Groups = append(out.Groups, group)
		}
	}
	addNamed(first)
	looseIDs := make([]int64, 0, len(loose))
	for id := range loose {
		looseIDs = append(looseIDs, id)
	}
	slices.Sort(looseIDs)
	for _, id := range looseIDs {
		out.Groups = append(out.Groups, ReferencedGroup{TaskID: id, Title: titles[id], Attachments: loose[id]})
	}
	addNamed(rest)
	return out, nil
}

// citedHolders returns the stored files among shas, in group file order, and
// the task ids each is attached to.
func (s *Store) citedHolders(ctx context.Context, shas []string) ([]Attachment, map[string][]int64, error) {
	holders := map[string][]int64{}
	if len(shas) == 0 {
		return nil, holders, nil
	}
	p := &sqlArgs{dialect: s.dialect}
	rows, err := s.db().Query(ctx, `SELECT `+referencedColumns+`,COALESCE(r.ref_id,'') FROM attachments a
		LEFT JOIN attachment_refs r ON r.sha256=a.sha256 AND r.ref_kind='task'
		WHERE a.sha256 IN (`+addList(p, shas)+`) ORDER BY `+referencedKindOrder, p.args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var out []Attachment
	seen := map[string]bool{}
	for rows.Next() {
		var x Attachment
		var ref string
		if err := scanReferenced(rows, &x, &ref); err != nil {
			return nil, nil, err
		}
		if !seen[x.SHA256] {
			seen[x.SHA256] = true
			out = append(out, x)
		}
		if ValidTaskRefID(ref) {
			id, _ := strconv.ParseInt(ref, 10, 64)
			holders[x.SHA256] = append(holders[x.SHA256], id)
		}
	}
	return out, holders, rows.Err()
}

// taskTitles returns the title of every task in ids that exists.
func (s *Store) taskTitles(ctx context.Context, ids []int64) (map[int64]string, error) {
	out := map[int64]string{}
	if len(ids) == 0 {
		return out, nil
	}
	p := &sqlArgs{dialect: s.dialect}
	rows, err := s.db().Query(ctx, `SELECT id,title FROM tasks WHERE id IN (`+addList(p, ids)+`)`, p.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var title string
		if err := rows.Scan(&id, &title); err != nil {
			return nil, err
		}
		out[id] = title
	}
	return out, rows.Err()
}

// referencedTaskFiles reads the files of the tasks in ids in one statement. A
// file several of them hold is listed under the earliest in ids. Each task
// gives at most referencedGroupLimit+1 files, cited ones first, so the caller
// can tell a cut group. excluded files are left out.
func (s *Store) referencedTaskFiles(ctx context.Context, ids []int64, cited, excluded []string) (map[int64][]Attachment, error) {
	out := map[int64][]Attachment{}
	if len(ids) == 0 {
		return out, nil
	}
	refs := make([]string, len(ids))
	for i, id := range ids {
		refs[i] = strconv.FormatInt(id, 10)
	}
	p := &sqlArgs{dialect: s.dialect}
	query := `SELECT sha256,size_bytes,mime,original_name,created_by,created_at,archived_at,archive_location,archive_file_id,grp FROM (
		SELECT ` + referencedColumns + `,f.grp, ROW_NUMBER() OVER (PARTITION BY f.grp ORDER BY `
	if len(cited) > 0 {
		query += `CASE WHEN a.sha256 IN (` + addList(p, cited) + `) THEN 0 ELSE 1 END, `
	}
	query += referencedKindOrder + `) AS rn FROM (SELECT r.sha256, MIN(CASE r.ref_id`
	for i, ref := range refs {
		query += ` WHEN ` + p.add(ref) + ` THEN ` + strconv.Itoa(i)
	}
	query += ` END) AS grp FROM attachment_refs r WHERE r.ref_kind='task' AND r.ref_id IN (` + addList(p, refs) + `)`
	if len(excluded) > 0 {
		query += ` AND r.sha256 NOT IN (` + addList(p, excluded) + `)`
	}
	query += ` GROUP BY r.sha256) f JOIN attachments a ON a.sha256=f.sha256
		) ranked WHERE rn <= ` + p.add(referencedGroupLimit+1) + ` ORDER BY grp, rn`
	rows, err := s.db().Query(ctx, query, p.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var x Attachment
		var group int
		if err := scanReferenced(rows, &x, &group); err != nil {
			return nil, err
		}
		out[ids[group]] = append(out[ids[group]], x)
	}
	return out, rows.Err()
}
