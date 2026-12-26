package ui

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/store"
)

func (h *Handler) decisionsAPI(w http.ResponseWriter, r *http.Request, identity cfaccess.Identity) {
	if identity.ServiceName != "" {
		writeJSONError(w, http.StatusForbidden, "forbidden")
		return
	}
	now := time.Now().UTC()
	if r.URL.Path == "/ui/api/decisions" {
		tab := r.URL.Query().Get("tab")
		if tab == "" {
			tab = "open"
		}
		result, err := h.store.ListDecisionTab(r.Context(), tab, now, 200)
		if errors.Is(err, store.ErrInvalidDecisionTab) {
			writeJSONError(w, http.StatusBadRequest, "invalid_context")
			return
		}
		if err != nil {
			decisionsFailed(w, r, err)
			return
		}
		type translatedItem struct {
			store.DecisionTabItem
			QuestionKO      string `json:"question_ko,omitempty"`
			QuestionKOStale bool   `json:"question_ko_stale,omitempty"`
		}
		sources := make([]store.TranslationSource, 0, len(result.Items))
		for _, item := range result.Items {
			if strings.HasPrefix(item.SourceRef, "dr-") {
				sources = append(sources, store.TranslationSource{EntityID: item.SourceRef, Field: "question", Original: item.Question})
			}
		}
		translations, err := h.store.ListTranslations(r.Context(), "decision_request", sources)
		if err != nil {
			decisionsFailed(w, r, err)
			return
		}
		items := make([]translatedItem, 0, len(result.Items))
		for _, item := range result.Items {
			v := translatedItem{DecisionTabItem: item}
			for _, tr := range translations {
				if tr.EntityID == item.SourceRef {
					v.QuestionKO = tr.Text
					v.QuestionKOStale = tr.Stale
				}
			}
			items = append(items, v)
		}
		writeBoardJSON(w, struct {
			GeneratedAt time.Time `json:"generated_at"`
			Tab         string    `json:"tab"`
			Counts      struct {
				Open    int `json:"open"`
				Overdue int `json:"overdue"`
			} `json:"counts"`
			Truncated bool             `json:"truncated"`
			Items     []translatedItem `json:"items"`
		}{GeneratedAt: now, Tab: tab, Counts: struct {
			Open    int `json:"open"`
			Overdue int `json:"overdue"`
		}{result.Open, result.Overdue}, Truncated: result.Truncated, Items: items})
		return
	}
	raw := strings.TrimPrefix(r.URL.Path, "/ui/api/decisions/")
	if !taskIDPattern.MatchString(raw) {
		writeJSONError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	id, _ := strconv.ParseInt(raw, 10, 64)
	record, found, err := h.store.GetDecisionRecord(r.Context(), id, now)
	if err != nil {
		decisionsFailed(w, r, err)
		return
	}
	if !found {
		writeJSONError(w, http.StatusNotFound, "not_found")
		return
	}
	var task *struct {
		ID           int64   `json:"id"`
		Title        string  `json:"title"`
		TitleKO      string  `json:"title_ko,omitempty"`
		TitleKOStale bool    `json:"title_ko_stale,omitempty"`
		State        string  `json:"state"`
		Lane         string  `json:"lane"`
		Project      *string `json:"project"`
	}
	type requestView struct {
		decisionRequestView
		HumanOnly    bool   `json:"human_only"`
		AnswerPolicy string `json:"answer_policy"`
		// Pointers is doc and refs again, each line with the links it names;
		// refs itself stays the stored text, because the request's version
		// is a hash of it.
		Pointers []decisionPointer `json:"pointers"`
	}
	var request *requestView
	history := []decisionRequestView{}
	attempts := []store.DecisionAttempt{}
	reason := "source_elsewhere"
	if record.TaskID != nil {
		t, ok, e := h.store.GetTask(r.Context(), *record.TaskID)
		if e != nil {
			decisionsFailed(w, r, e)
			return
		}
		if ok {
			task = &struct {
				ID           int64   `json:"id"`
				Title        string  `json:"title"`
				TitleKO      string  `json:"title_ko,omitempty"`
				TitleKOStale bool    `json:"title_ko_stale,omitempty"`
				State        string  `json:"state"`
				Lane         string  `json:"lane"`
				Project      *string `json:"project"`
			}{ID: t.ID, Title: t.Title, State: t.State, Lane: t.Lane, Project: t.Project}
			translations, e := h.store.ListTranslations(r.Context(), "task", []store.TranslationSource{{EntityID: strconv.FormatInt(t.ID, 10), Field: "title", Original: t.Title}})
			if e != nil {
				decisionsFailed(w, r, e)
				return
			}
			if len(translations) > 0 {
				task.TitleKO = translations[0].Text
				task.TitleKOStale = translations[0].Stale
			}
			entries := store.DecisionRequestHistory(t)
			for _, entry := range entries {
				v := projectDecisionRequest(entry, t.State, now)
				history = append(history, v)
				if record.Source == store.DecisionSourceTaskRequest && entry.Request.ID == record.SourceRef {
					policy := entry.Request.EffectivePolicy(t.Refs.Disposition != nil)
					request = &requestView{v, entry.Request.HumanOnly, policy, nil}
					reason = ""
					if !entry.Current || (record.Status == store.DecisionStatusSuperseded && record.SupersededBy != "withdrawn") {
						reason = "superseded"
					} else if entry.Request.Status != store.DecisionRequestOpen || record.Status != store.DecisionStatusOpen {
						reason = "closed"
					}
				}
			}
			attempts, e = h.store.ListDecisionAttempts(r.Context(), t.ID, 1000)
			if e != nil {
				decisionsFailed(w, r, e)
				return
			}
		}
	}
	if record.Source == store.DecisionSourceTaskRequest && request == nil {
		reason = "superseded"
	}
	replacement, err := h.store.DecisionReplacement(r.Context(), record.SupersededBy)
	if err != nil {
		decisionsFailed(w, r, err)
		return
	}
	if err := h.translateDecisionViews(r.Context(), history); err != nil {
		decisionsFailed(w, r, err)
		return
	}
	// An option's pictures and videos are shown in place: one lookup gives
	// every one of them its MIME type and original name.
	media, err := h.store.AttachmentsBySHA(r.Context(), decisionMediaSHAs(history))
	if err != nil {
		decisionsFailed(w, r, err)
		return
	}
	for i := range history {
		for j := range history[i].Options {
			for k := range history[i].Options[j].Attachments {
				attachment := &history[i].Options[j].Attachments[k]
				if stored, ok := media[attachment.SHA256]; ok {
					attachment.MIME = stored.MIME
					attachment.OriginalName = stored.OriginalName
					attachment.SizeBytes = stored.SizeBytes
				}
			}
		}
	}
	if request != nil {
		for _, v := range history {
			if v.ID == request.ID {
				request.decisionRequestView = v
				break
			}
		}
		if request.Pointers, err = h.decisionPointers(r.Context(), request.Doc, request.Refs, r.Host); err != nil {
			decisionsFailed(w, r, err)
			return
		}
	}
	var recordTranslation store.Translation
	if strings.HasPrefix(record.SourceRef, "dr-") {
		rows, e := h.store.ListTranslations(r.Context(), "decision_request", []store.TranslationSource{{EntityID: record.SourceRef, Field: "question", Original: record.Question}})
		if e != nil {
			decisionsFailed(w, r, e)
			return
		}
		if len(rows) > 0 {
			recordTranslation = rows[0]
		}
	}
	type recordView struct {
		store.DecisionRecord
		SupersededRecordID *int64 `json:"superseded_record_id"`
		QuestionKO         string `json:"question_ko,omitempty"`
		QuestionKOStale    bool   `json:"question_ko_stale,omitempty"`
	}
	writeBoardJSON(w, struct {
		GeneratedAt    time.Time               `json:"generated_at"`
		Record         recordView              `json:"record"`
		Task           any                     `json:"task"`
		Request        any                     `json:"request"`
		History        []decisionRequestView   `json:"history"`
		Attempts       []store.DecisionAttempt `json:"attempts"`
		Answerable     bool                    `json:"answerable"`
		DisabledReason string                  `json:"disabled_reason"`
	}{now, recordView{DecisionRecord: record, SupersededRecordID: replacement, QuestionKO: recordTranslation.Text, QuestionKOStale: recordTranslation.Stale}, task, request, history, attempts, reason == "", reason})
}

func decisionsFailed(w http.ResponseWriter, r *http.Request, err error) {
	log.Printf("ui.decisions_error err=%q", err)
	writeStoreError(w, r, err)
}
