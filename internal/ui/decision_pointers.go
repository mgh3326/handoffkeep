package ui

import (
	"context"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/mgh3326/handoffkeep/internal/store"
)

// A decision request points at its material with one document key (doc) and
// free-text lines (refs). The lines are written by hand, so one line may name
// a task, a document or an attachment in several forms, or none of them (a
// commit, a pull request). The console shows each line with a link to
// everything it names (hk 10824). The forms read here are:
//
//	hk 12 · hk #12 · hk:12 · hk=12 · hk task 12 · hk:task/12      a task
//	hk doc a/b · hk:doc a/b · hk:doc/a/b                          a document
//	a/b (the whole line, only when that document exists)          a document
//	any document form followed by #section                        that section
//	hk:attachment/<sha256> · a bare sha256 of a stored file       an attachment
//	https://<this console>/ui/tasks|doc|files/<id>                any of them
//
// Everything else stays text. A shortened sha256 names no one file for
// certain, so it stays text too.

const (
	pointerTask       = "task"
	pointerDocument   = "document"
	pointerAttachment = "attachment"

	// decisionPointerMaxLinks bounds the links of one line, so a long line
	// costs a bounded number of lookups.
	decisionPointerMaxLinks = 10
)

// decisionPointerRE matches one token. A URL comes first and is taken whole,
// so an address that contains "hk 12" or a hash is never read as a pointer.
var decisionPointerRE = regexp.MustCompile(`(?i)(https?://\S+)` +
	`|hk:attachment/([0-9a-f]{64})` +
	`|hk(?::doc[/: ]|\s+doc\s)\s*([a-z0-9._/-]+(?:#[^\s#]+)?)` +
	`|hk(?::task[/: ]|\s+task\s|[:=]|\s)\s*#?([1-9][0-9]{0,17})` +
	`|([0-9a-f]{64})`)

// decisionPointerTarget is one thing a line names, before it is looked up.
type decisionPointerTarget struct {
	kind string
	ref  string // the task id, the document key or the sha256
	// section is the part of a document after "#", without the "#".
	section string
	// explicit is false for a form that is only a pointer when its target
	// exists: a bare key or a bare hash. Such a target is dropped when it
	// does not; an explicit one is shown as missing.
	explicit bool
}

type decisionPointerLink struct {
	Kind         string `json:"kind"`
	Ref          string `json:"ref"`
	URL          string `json:"url,omitempty"`
	Missing      bool   `json:"missing,omitempty"`
	Title        string `json:"title,omitempty"`
	TitleKO      string `json:"title_ko,omitempty"`
	TitleKOStale bool   `json:"title_ko_stale,omitempty"`
	State        string `json:"state,omitempty"`
	MIME         string `json:"mime,omitempty"`
	SizeBytes    int64  `json:"size_bytes,omitempty"`
}

type decisionPointer struct {
	Text  string                `json:"text"`
	Links []decisionPointerLink `json:"links"`
}

func isPointerWordByte(b byte) bool {
	return b == '_' || b == '-' || b == '/' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// parseDecisionPointer lists what a line names, in order and once each. host
// is the console's own host: an address of another site is never a pointer.
func parseDecisionPointer(line, host string) []decisionPointerTarget {
	out := []decisionPointerTarget{}
	push := func(target decisionPointerTarget) {
		for _, seen := range out {
			if seen.kind == target.kind && seen.ref == target.ref && seen.section == target.section {
				return
			}
		}
		if len(out) < decisionPointerMaxLinks {
			out = append(out, target)
		}
	}
	add := func(kind, ref string, explicit bool) {
		push(decisionPointerTarget{kind: kind, ref: ref, explicit: explicit})
	}
	line = strings.TrimSpace(line)
	if target, ok := documentTarget(line, false); ok && strings.Contains(target.ref, "/") {
		push(target)
		return out
	}
	for _, m := range decisionPointerRE.FindAllStringSubmatchIndex(line, -1) {
		if m[0] > 0 && (isPointerWordByte(line[m[0]-1]) || line[m[0]-1] == '.' || line[m[0]-1] == '@') {
			continue
		}
		group := func(i int) string {
			if m[2*i] < 0 {
				return ""
			}
			return line[m[2*i]:m[2*i+1]]
		}
		// A number or a hash that runs on into a longer word is not one.
		runsOn := m[1] < len(line) && isPointerWordByte(line[m[1]])
		switch {
		case group(1) != "":
			if kind, ref, ok := consolePointer(group(1), host); ok {
				add(kind, ref, true)
			}
		case group(2) != "" && !runsOn:
			add(pointerAttachment, strings.ToLower(group(2)), true)
		case group(3) != "":
			// The key ends a sentence more often than a key ends in a dot.
			if target, ok := documentTarget(strings.TrimRight(group(3), "./,;:)"), true); ok {
				push(target)
			}
		case group(4) != "" && !runsOn:
			add(pointerTask, group(4), true)
		case group(5) != "" && !runsOn:
			add(pointerAttachment, strings.ToLower(group(5)), false)
		}
	}
	return out
}

// documentTarget reads "key" or "key#section", the two forms a request's doc
// may take (store.ValidBodyDoc). The key alone is what is looked up.
func documentTarget(raw string, explicit bool) (decisionPointerTarget, bool) {
	if key, section, found := strings.Cut(raw, "#"); validDocumentKey(key) && (!found || store.ValidBodyDoc(raw)) {
		return decisionPointerTarget{kind: pointerDocument, ref: key, section: section, explicit: explicit}, true
	}
	return decisionPointerTarget{}, false
}

// consolePointer reads an address of this console's own task, document or
// file page.
func consolePointer(raw, host string) (kind, ref string, ok bool) {
	u, err := url.Parse(strings.TrimRight(raw, ".,;:)]}>\"'"))
	if err != nil || host == "" || !strings.EqualFold(u.Host, host) {
		return "", "", false
	}
	if id, found := strings.CutPrefix(u.Path, "/ui/tasks/"); found && taskIDPattern.MatchString(id) {
		return pointerTask, id, true
	}
	if key, found := strings.CutPrefix(u.Path, "/ui/doc/"); found && validDocumentKey(key) {
		return pointerDocument, key, true
	}
	if sha, found := strings.CutPrefix(u.Path, "/ui/files/"); found && attachmentSHA256RE.MatchString(sha) {
		return pointerAttachment, sha, true
	}
	return "", "", false
}

// decisionPointers reads the material of one request: its document first, then
// every ref line, each with the links it resolves to. A line that names
// nothing keeps its text and an empty list.
func (h *Handler) decisionPointers(ctx context.Context, doc string, refs []string, host string) ([]decisionPointer, error) {
	texts := make([]string, 0, len(refs)+1)
	parsed := make([][]decisionPointerTarget, 0, len(refs)+1)
	if doc != "" {
		texts = append(texts, doc)
		target, ok := documentTarget(doc, true)
		if !ok {
			target = decisionPointerTarget{kind: pointerDocument, ref: doc, explicit: true}
		}
		parsed = append(parsed, []decisionPointerTarget{target})
	}
	for _, ref := range refs {
		texts = append(texts, ref)
		parsed = append(parsed, parseDecisionPointer(ref, host))
	}
	ids, shas := []int64{}, []string{}
	documents := map[string]bool{}
	for _, targets := range parsed {
		for _, target := range targets {
			switch target.kind {
			case pointerTask:
				if id, err := strconv.ParseInt(target.ref, 10, 64); err == nil {
					ids = append(ids, id)
				}
			case pointerAttachment:
				shas = append(shas, target.ref)
			case pointerDocument:
				if _, asked := documents[target.ref]; asked {
					continue
				}
				found, err := h.store.DocumentKeyExists(ctx, target.ref)
				if err != nil {
					return nil, err
				}
				documents[target.ref] = found
			}
		}
	}
	files, err := h.store.AttachmentsBySHA(ctx, shas)
	if err != nil {
		return nil, err
	}
	tasks, err := h.pointerTasks(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]decisionPointer, 0, len(texts))
	for i, targets := range parsed {
		pointer := decisionPointer{Text: texts[i], Links: []decisionPointerLink{}}
		for _, target := range targets {
			link := decisionPointerLink{Kind: target.kind, Ref: target.ref}
			found := false
			switch target.kind {
			case pointerTask:
				var task decisionPointerLink
				if task, found = tasks[target.ref]; found {
					link = task
				}
			case pointerDocument:
				if found = documents[target.ref]; found {
					link.URL = (&url.URL{Path: "/ui/doc/" + target.ref, Fragment: target.section}).String()
				}
			case pointerAttachment:
				var file store.Attachment
				if file, found = files[target.ref]; found {
					link.URL = "/ui/files/" + target.ref
					link.Title, link.MIME, link.SizeBytes = file.OriginalName, file.MIME, file.SizeBytes
				}
			}
			if !found {
				if !target.explicit {
					continue
				}
				link.Missing = true
			}
			pointer.Links = append(pointer.Links, link)
		}
		out = append(out, pointer)
	}
	return out, nil
}

// pointerTasks reads the named tasks as links, keyed by id text.
func (h *Handler) pointerTasks(ctx context.Context, ids []int64) (map[string]decisionPointerLink, error) {
	tasks, err := h.store.TasksByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[string]decisionPointerLink, len(tasks))
	sources := make([]store.TranslationSource, 0, len(tasks))
	for _, task := range tasks {
		id := strconv.FormatInt(task.ID, 10)
		out[id] = decisionPointerLink{Kind: pointerTask, Ref: id, URL: "/ui/tasks/" + id, Title: task.Title, State: task.State}
		sources = append(sources, store.TranslationSource{EntityID: id, Field: "title", Original: task.Title})
	}
	translations, err := h.store.ListTranslations(ctx, "task", sources)
	if err != nil {
		return nil, err
	}
	for _, translation := range translations {
		if link, ok := out[translation.EntityID]; ok {
			link.TitleKO, link.TitleKOStale = translation.Text, translation.Stale
			out[translation.EntityID] = link
		}
	}
	return out, nil
}
