package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
)

// playroomNotes fetches review-page notes from playroom (mgh3326/playroom)
// every minute and leaves each one as a task comment marked unauthenticated
// (hk 12130). HANDOFFKEEP_PLAYROOM_ORIGIN and HANDOFFKEEP_PLAYROOM_NOTES_KEY
// configure it; both unset turns the worker off, one without the other or a
// bad origin stops serve. No message or log line holds the key.

const (
	playroomNotesTicker      = time.Minute
	playroomNotesHTTPTimeout = 10 * time.Second
	playroomNotesBodyMax     = 1 << 20
	playroomNotesMaxPages    = 10
)

type playroomNotesStore interface {
	PlayroomCursor(context.Context, string) (string, error)
	SetPlayroomCursor(context.Context, string, string, time.Time) error
	IngestPlayroomNote(context.Context, []byte, time.Time) (string, error)
	RetryPlayroomNotes(context.Context, time.Time, func() time.Time) (store.PlayroomRetry, error)
	NotifyPlayroomNotes(context.Context, time.Time) ([]store.PlayroomNoteNotice, error)
}

type playroomNotesWorker struct {
	store  playroomNotesStore
	origin string
	key    string
	now    func() time.Time
	client *http.Client
}

// playroomNotesFromEnv validates the two settings and builds the worker, or
// nil when both are unset. Errors name the variable and quote no value, and
// never hold the key.
func playroomNotesFromEnv(st playroomNotesStore) (*playroomNotesWorker, error) {
	origin := strings.TrimSpace(os.Getenv("HANDOFFKEEP_PLAYROOM_ORIGIN"))
	key := strings.TrimSpace(os.Getenv("HANDOFFKEEP_PLAYROOM_NOTES_KEY"))
	if origin == "" && key == "" {
		return nil, nil
	}
	if origin == "" {
		return nil, errors.New("HANDOFFKEEP_PLAYROOM_ORIGIN must be set when HANDOFFKEEP_PLAYROOM_NOTES_KEY is")
	}
	if key == "" {
		return nil, errors.New("HANDOFFKEEP_PLAYROOM_NOTES_KEY must be set when HANDOFFKEEP_PLAYROOM_ORIGIN is")
	}
	if !validPlayroomOrigin(origin) {
		return nil, errors.New("HANDOFFKEEP_PLAYROOM_ORIGIN must be an https origin with no path, query or user part")
	}
	return &playroomNotesWorker{store: st, origin: origin, key: key}, nil
}

func validPlayroomOrigin(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return u.Scheme == "https" && u.Host != "" && u.User == nil && u.Opaque == "" &&
		u.Path == "" && u.RawPath == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

func (w *playroomNotesWorker) nowUTC() time.Time {
	if w.now != nil {
		return w.now().UTC()
	}
	return time.Now().UTC()
}

func (w *playroomNotesWorker) Run(ctx context.Context) {
	ticker := time.NewTicker(playroomNotesTicker)
	defer ticker.Stop()
	for ctx.Err() == nil {
		w.pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type playroomPage struct {
	notes [][]byte
	next  string
}

type playroomPassCounts struct {
	received, pages, notices        int
	commented, noTask, taskNotFound int
	secret, unsendable, malformed   int
	invalidID, duplicate, waiting   int
}

func (w *playroomNotesWorker) pass(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	now := w.nowUTC()
	var counts playroomPassCounts
	failed := ""

	w.retryWaiting(ctx, now)

	cursor, err := w.store.PlayroomCursor(ctx, w.origin)
	if err != nil {
		if ctx.Err() == nil {
			failed = "cursor_read"
		}
	} else {
	pages:
		for counts.pages < playroomNotesMaxPages {
			if ctx.Err() != nil {
				return
			}
			page, reason := w.fetchPage(ctx, cursor)
			if reason != "" {
				if ctx.Err() == nil {
					failed = reason
				}
				break
			}
			counts.pages++
			for _, raw := range page.notes {
				counts.received++
				outcome, err := w.store.IngestPlayroomNote(ctx, raw, now)
				if err != nil {
					if ctx.Err() == nil {
						failed = "db"
					}
					break pages
				}
				switch outcome {
				case store.PlayroomOutcomeCommented:
					counts.commented++
				case store.PlayroomOutcomeNoTask:
					counts.noTask++
				case store.PlayroomOutcomeTaskNotFound:
					counts.taskNotFound++
				case store.PlayroomOutcomeSecret:
					counts.secret++
				case store.PlayroomOutcomeUnsendable:
					counts.unsendable++
				case store.PlayroomOutcomeMalformed:
					counts.malformed++
				case store.PlayroomOutcomeInvalidID:
					counts.invalidID++
				case store.PlayroomOutcomeDuplicate:
					counts.duplicate++
				case store.PlayroomOutcomeWaiting:
					counts.waiting++
				}
			}
			if err := w.store.SetPlayroomCursor(ctx, w.origin, page.next, now); err != nil {
				if ctx.Err() == nil {
					failed = "cursor_write"
				}
				break
			}
			cursor = page.next
			if len(page.notes) == 0 {
				break
			}
		}
	}

	if ctx.Err() == nil {
		notices, err := w.store.NotifyPlayroomNotes(ctx, now)
		counts.notices = len(notices)
		if err != nil && failed == "" {
			failed = "notify"
		}
	}
	if ctx.Err() != nil {
		return
	}
	if counts.received == 0 && failed == "" {
		return
	}
	if failed != "" {
		log.Printf("playroom_notes.pass_failed reason=%s received=%d pages=%d commented=%d waiting=%d no_task=%d task_not_found=%d secret=%d unsendable=%d malformed=%d invalid_id=%d duplicate=%d notices=%d",
			failed, counts.received, counts.pages, counts.commented, counts.waiting, counts.noTask, counts.taskNotFound,
			counts.secret, counts.unsendable, counts.malformed, counts.invalidID, counts.duplicate, counts.notices)
		return
	}
	log.Printf("playroom_notes.pass received=%d pages=%d commented=%d waiting=%d no_task=%d task_not_found=%d secret=%d unsendable=%d malformed=%d invalid_id=%d duplicate=%d notices=%d",
		counts.received, counts.pages, counts.commented, counts.waiting, counts.noTask, counts.taskNotFound,
		counts.secret, counts.unsendable, counts.malformed, counts.invalidID, counts.duplicate, counts.notices)
}

// retryWaiting tries the notes whose comment was refused for now, before the
// fetch. Its failure is one log line of counts and never stops the pass.
func (w *playroomNotesWorker) retryWaiting(ctx context.Context, passNow time.Time) {
	retried, err := w.store.RetryPlayroomNotes(ctx, passNow, w.nowUTC)
	if ctx.Err() != nil || (err == nil && retried.Failed == 0) {
		return
	}
	reason := "try"
	if err != nil {
		reason = "db"
	}
	log.Printf("playroom_notes.retry_failed reason=%s commented=%d waiting=%d unsendable=%d secret=%d task_not_found=%d failed=%d",
		reason, retried.Commented, retried.Waiting, retried.Unsendable, retried.Secret, retried.TaskNotFound, retried.Failed)
}

// fetchPage reads one answer of GET /notes?after=<cursor>. The returned
// reason is a fixed token, never a URL, key, body or driver error.
func (w *playroomNotesWorker) fetchPage(ctx context.Context, cursor string) (playroomPage, string) {
	target := w.origin + "/notes"
	if cursor != "" {
		target += "?after=" + url.QueryEscape(cursor)
	}
	reqCtx, cancel := context.WithTimeout(ctx, playroomNotesHTTPTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target, nil)
	if err != nil {
		return playroomPage{}, "request"
	}
	req.Header.Set("Authorization", "Bearer "+w.key)
	client := http.Client{Timeout: playroomNotesHTTPTimeout}
	if w.client != nil {
		client = *w.client
		if client.Timeout == 0 {
			client.Timeout = playroomNotesHTTPTimeout
		}
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return playroomPage{}, "request"
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return playroomPage{}, "status"
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, playroomNotesBodyMax+1))
	if err != nil {
		return playroomPage{}, "body_read"
	}
	if len(body) > playroomNotesBodyMax {
		return playroomPage{}, "body_too_large"
	}
	return parsePlayroomPage(body, cursor)
}

// parsePlayroomPage accepts unknown JSON fields, requires a notes array and a
// next cursor string of digits that never goes below cursor and, when notes
// came, never equals it.
func parsePlayroomPage(body []byte, cursor string) (playroomPage, string) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return playroomPage{}, "invalid_json"
	}
	rawNotes, ok := fields["notes"]
	if !ok {
		return playroomPage{}, "invalid_json"
	}
	var notes []json.RawMessage
	if err := json.Unmarshal(rawNotes, &notes); err != nil || notes == nil {
		return playroomPage{}, "invalid_json"
	}
	rawNext, ok := fields["next"]
	if !ok {
		return playroomPage{}, "invalid_next"
	}
	var next string
	if err := json.Unmarshal(rawNext, &next); err != nil || !playroomDigits(next) {
		return playroomPage{}, "invalid_next"
	}
	base := cursor
	if base == "" {
		base = "0"
	}
	if cursor != "" && playroomCompareDigits(next, cursor) < 0 {
		return playroomPage{}, "next_regressed"
	}
	if len(notes) > 0 && playroomCompareDigits(next, base) == 0 {
		return playroomPage{}, "next_stuck"
	}
	page := playroomPage{notes: make([][]byte, len(notes)), next: next}
	for i, raw := range notes {
		page.notes[i] = raw
	}
	return page, ""
}

func playroomDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func playroomCompareDigits(a, b string) int {
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	if a == "" {
		a = "0"
	}
	if b == "" {
		b = "0"
	}
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}
