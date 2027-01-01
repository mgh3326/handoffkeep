package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mgh3326/handoffkeep/internal/guard"
)

// ChatPruneMaxDelete bounds every retention run so a single execution can
// never empty a table at once.
const ChatPruneMaxDelete = 1000
const ChatConversationID = "operator-desk"

var chatQuestionIDRE = regexp.MustCompile(`^Q-[0-9]{8}-[0-9]{2,}$`)
var chatQuestionStates = map[string]bool{"pending": true, "resolved": true, "withdrawn": true}
var chatMessageRelayStates = map[string]bool{"stored": true, "delivered": true, "failed": true, "not_sent": true}
var chatAuthors = map[string]bool{"operator": true, "desk": true}

// Terminal states are the only rows the retention job may delete once they
// pass the one-year mark. A pending question is still waiting for an operator
// answer, and a stored or failed message is an operator directive the fleet
// has not received — live operations data preserved regardless of age. A
// state added to the vocabulary above defaults to preserved unless listed
// here, so a new state can never silently fall into the delete path.
var chatQuestionTerminalStates = map[string]bool{"resolved": true, "withdrawn": true}
var chatMessageTerminalRelayStates = map[string]bool{"delivered": true}

// The question retention path uses only terminal question states. Message
// retention has a separate author predicate so desk history cannot enter it.
var chatPruneTables = []struct {
	table, stateColumn string
	terminal           map[string]bool
}{
	{"chat_questions", "state", chatQuestionTerminalStates},
}

func sortedStateKeys(states map[string]bool) []string {
	out := make([]string, 0, len(states))
	for s := range states {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

var (
	ErrChatQuestionNotFound = errors.New("chat_question_not_found")
	ErrChatQuestionConflict = errors.New("chat_question_conflict")
	// ErrChatQuestionStale refuses an assistant-channel answer whose expected
	// revision is behind the row's, whose question is no longer pending, or
	// whose answer slot is already taken — the 409 of the assistant path.
	ErrChatQuestionStale   = errors.New("chat_question_stale")
	ErrChatMessageNotFound = errors.New("chat_message_not_found")
	ErrChatMessageConflict = errors.New("chat_message_conflict")
	ErrChatConversation    = errors.New("chat_conversation_conflict")
)

// ChatQuestion is a desk session's durable question for the operator. The id
// is assigned by the producer (Q-YYYYMMDD-NN) and is the upsert key.
// Revision rises by one only when the upsert actually changes body or lane;
// AnswerMessageID points at the one accepted assistant-channel answer for the
// current revision and is NULL until then — a revision clears it (the old
// answer answered a different question text), and a human reply never fills
// it (a reply is not an answer).
type ChatQuestion struct {
	ID              string     `json:"id"`
	ConversationID  string     `json:"conversation_id"`
	Lane            string     `json:"lane"`
	Body            string     `json:"body"`
	State           string     `json:"state"`
	Revision        int        `json:"revision"`
	AnswerMessageID *int64     `json:"answer_message_id"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	ResolvedAt      *time.Time `json:"resolved_at"`
}

// ChatMessage is one operator-side chat row. Delivery state is durable here
// rather than in the relay path so it survives restarts.
type ChatMessage struct {
	ID                int64                  `json:"id"`
	ConversationID    string                 `json:"conversation_id"`
	Author            string                 `json:"author"`
	Body              string                 `json:"body"`
	SourceChannel     string                 `json:"source_channel"`
	OriginEventID     string                 `json:"origin_event_id"`
	OriginTimestamp   *time.Time             `json:"origin_timestamp"`
	QuestionRelations []ChatQuestionRelation `json:"question_relations"`
	RelayState        string                 `json:"relay_state"`
	CreatedAt         time.Time              `json:"created_at"`
	DeliveredAt       *time.Time             `json:"delivered_at"`
}

type ChatQuestionRelation struct {
	QuestionID   string `json:"question_id"`
	RelationKind string `json:"relation_kind"`
	QuestionText string `json:"question_text"`
}

// ChatAnswerInput names one pending question an assistant-channel message
// answers, plus the revision the caller read. The revision makes the write a
// compare-and-swap: a stale read or an already-answered slot is refused.
type ChatAnswerInput struct {
	QuestionID string `json:"question_id"`
	Revision   int    `json:"revision"`
}

type ChatMessagePost struct {
	Message              ChatMessage
	Questions            []ChatQuestion
	QuestionIDs          []string
	ProcessedQuestionIDs []string
	// Answers is the assistant channel's answer list. Each entry takes the
	// question's single answer slot in the same transaction as the message.
	Answers []ChatAnswerInput
}

const chatQuestionColumns = `id,conversation_id,lane,body,state,created_at,updated_at,resolved_at,revision,answer_message_id`
const chatMessageColumns = `id,conversation_id,author,body,source_channel,origin_event_id,origin_timestamp,relay_state,created_at,delivered_at`

// chatQuestionUpsert refreshes body/lane on the producer's id key. Revision
// rises exactly when the stored body or lane differs — same-content re-sends
// and transition-only touches never move it, so an assistant answer compares
// against the revision it actually read. The same CASE clears the answer
// slot: an answer taken under revision N answered that revision's body and
// lane, so a real revision must not let revision N+1 read as answered while
// its own answers are refused as stale. The answer row itself, its reply
// relation and its outbox row stay — revision N's history is not deleted.
const chatQuestionUpsert = `INSERT INTO chat_questions(id,conversation_id,lane,body,state,created_at,updated_at) VALUES($1,$2,$3,$4,'pending',$5,$5) ON CONFLICT (id) DO UPDATE SET lane=EXCLUDED.lane,body=EXCLUDED.body,updated_at=EXCLUDED.updated_at,revision=chat_questions.revision+CASE WHEN chat_questions.body IS DISTINCT FROM EXCLUDED.body OR chat_questions.lane IS DISTINCT FROM EXCLUDED.lane THEN 1 ELSE 0 END,answer_message_id=CASE WHEN chat_questions.body IS DISTINCT FROM EXCLUDED.body OR chat_questions.lane IS DISTINCT FROM EXCLUDED.lane THEN NULL ELSE chat_questions.answer_message_id END WHERE chat_questions.conversation_id=EXCLUDED.conversation_id RETURNING ` + chatQuestionColumns

func scanChatQuestion(row interface{ Scan(...any) error }, x *ChatQuestion) error {
	return row.Scan(&x.ID, &x.ConversationID, &x.Lane, &x.Body, &x.State, &x.CreatedAt, &x.UpdatedAt, &x.ResolvedAt, &x.Revision, &x.AnswerMessageID)
}

func scanChatQuestionCreated(row interface{ Scan(...any) error }, x *ChatQuestion, created *bool) error {
	return row.Scan(&x.ID, &x.ConversationID, &x.Lane, &x.Body, &x.State, &x.CreatedAt, &x.UpdatedAt, &x.ResolvedAt, &x.Revision, &x.AnswerMessageID, created)
}

func scanChatMessage(row interface{ Scan(...any) error }, x *ChatMessage) error {
	x.QuestionRelations = []ChatQuestionRelation{}
	return row.Scan(&x.ID, &x.ConversationID, &x.Author, &x.Body, &x.SourceChannel, &x.OriginEventID, &x.OriginTimestamp, &x.RelayState, &x.CreatedAt, &x.DeliveredAt)
}

func chatConversation(id string) (string, error) {
	if id == "" || id == ChatConversationID {
		return ChatConversationID, nil
	}
	return "", ErrChatConversation
}

func validChatQuestion(x ChatQuestion) bool {
	return (x.ConversationID == "" || x.ConversationID == ChatConversationID) && chatQuestionIDRE.MatchString(x.ID) && validName(x.Lane) && x.Body != "" && validText(x.Body, MaxBytes)
}

// UpsertChatQuestion inserts a question or refreshes an existing row with the
// same producer id. State and resolution time are owned by the transition
// path, so a repeated upsert never reopens or duplicates a row.
func (s *Store) UpsertChatQuestion(ctx context.Context, x ChatQuestion) (ChatQuestion, bool, error) {
	if !validChatQuestion(x) {
		return x, false, errors.New("invalid chat question")
	}
	if err := guard.Reject(x.Body); err != nil {
		return x, false, err
	}
	x.ConversationID = ChatConversationID
	now := time.Now().UTC()
	var out ChatQuestion
	var created bool
	err := s.retryTx(ctx, func() error {
		// created says what this attempt did: a retry that takes the update
		// path must not inherit the insert of an attempt that rolled back.
		created = false
		tx, release, err := s.begin(ctx)
		if err != nil {
			return err
		}
		defer release()
		defer tx.Rollback(ctx)
		if s.dialect == mysqlDialect {
			_, err = tx.Exec(ctx, `INSERT INTO chat_questions(id,conversation_id,lane,body,state,created_at,updated_at) VALUES(?,?,?,?, 'pending',?,?)`,
				x.ID, x.ConversationID, x.Lane, x.Body, now, now)
			if errors.Is(err, errUniqueViolation) {
				err = nil
				_, err = tx.Exec(ctx, `UPDATE chat_questions SET
					revision=revision+IF(body<>? OR lane<>?,1,0),
					answer_message_id=IF(body<>? OR lane<>?,NULL,answer_message_id),
					lane=?,body=?,updated_at=? WHERE id=? AND conversation_id=?`,
					x.Body, x.Lane, x.Body, x.Lane, x.Lane, x.Body, now, x.ID, x.ConversationID)
				if err == nil {
					var exists bool
					err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM chat_questions WHERE id=? AND conversation_id=?)`, x.ID, x.ConversationID).Scan(&exists)
					if err == nil && !exists {
						return ErrChatConversation
					}
				}
			} else if err == nil {
				created = true
			}
			if err == nil {
				err = scanChatQuestion(tx.QueryRow(ctx, `SELECT `+chatQuestionColumns+` FROM chat_questions WHERE id=?`, x.ID), &x)
			}
		} else {
			err = scanChatQuestionCreated(tx.QueryRow(ctx, chatQuestionUpsert+`,(xmax=0) AS created`, x.ID, x.ConversationID, x.Lane, x.Body, now), &x, &created)
		}
		if errors.Is(err, ErrNoRows) {
			return ErrChatConversation
		}
		if err != nil {
			return err
		}
		if s.dialect == mysqlDialect {
			err = mirrorChatQuestionMySQLTx(ctx, tx, x, created, now)
		} else {
			err = mirrorChatQuestionTx(ctx, pgxTx(tx), x, created, now)
		}
		if err != nil {
			return err
		}
		out = x
		return tx.Commit(ctx)
	})
	return out, created, err
}

// mirrorChatQuestionTx keeps a question's decision record in step with an
// upsert: a new question opens one, and a revised body or lane is copied to
// the open row. A redelivered upsert changes nothing.
func mirrorChatQuestionTx(ctx context.Context, tx pgx.Tx, q ChatQuestion, created bool, at time.Time) error {
	if created {
		return openDecisionTx(ctx, tx, decisionOpen{Source: DecisionSourceChat, SourceRef: q.ID, Lane: q.Lane, Question: q.Body, At: at})
	}
	_, err := tx.Exec(ctx, `UPDATE decision_requests SET question=$2,lane=$3,updated_at=$4 WHERE source='chat' AND source_ref=$1 AND status='open' AND (question<>$2 OR lane<>$3)`, q.ID, q.Body, q.Lane, at)
	return err
}

func mirrorChatQuestionMySQLTx(ctx context.Context, tx transaction, q ChatQuestion, created bool, at time.Time) error {
	if created {
		_, _, err := mysqlOpenDecisionTx(ctx, tx, decisionOpen{Source: DecisionSourceChat, SourceRef: q.ID, Lane: q.Lane, Question: q.Body, At: at})
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE decision_requests SET question=?,lane=?,updated_at=? WHERE source='chat' AND source_ref=? AND status='open' AND (question<>? OR lane<>?)`,
		q.Body, q.Lane, at, q.ID, q.Body, q.Lane)
	return err
}

// closeChatDecisionTx mirrors a pending question leaving pending: resolved
// is an answer, withdrawn supersedes the row.
func closeChatDecisionTx(ctx context.Context, tx pgx.Tx, id, to, answer, by string, at time.Time) error {
	if to == "withdrawn" {
		return supersedeDecisionTx(ctx, tx, []string{DecisionSourceChat}, id, "withdrawn", at)
	}
	return answerDecisionTx(ctx, tx, []string{DecisionSourceChat}, id, answer, by, at)
}

func (s *Store) GetChatQuestion(ctx context.Context, id string) (ChatQuestion, bool, error) {
	if !chatQuestionIDRE.MatchString(id) {
		return ChatQuestion{}, false, errors.New("invalid chat question id")
	}
	var x ChatQuestion
	err := scanChatQuestion(s.db().QueryRow(ctx, s.q(`SELECT `+chatQuestionColumns+` FROM chat_questions WHERE id=$1`, `SELECT `+chatQuestionColumns+` FROM chat_questions WHERE id=?`), id), &x)
	if errors.Is(err, ErrNoRows) {
		return ChatQuestion{}, false, nil
	}
	if err != nil {
		return ChatQuestion{}, false, err
	}
	return x, true, nil
}

// TransitionChatQuestion moves a pending question to resolved or withdrawn.
// resolved_at records only an actual resolution; withdrawal leaves it NULL.
// by is the authenticated caller, recorded as the decision record's answerer.
func (s *Store) TransitionChatQuestion(ctx context.Context, id, to, by string) (ChatQuestion, error) {
	if !chatQuestionIDRE.MatchString(id) || (to != "resolved" && to != "withdrawn") {
		return ChatQuestion{}, errors.New("invalid chat question transition")
	}
	now := time.Now().UTC()
	var x ChatQuestion
	var out ChatQuestion
	err := s.retryTx(ctx, func() error {
		tx, release, err := s.begin(ctx)
		if err != nil {
			return err
		}
		defer release()
		defer tx.Rollback(ctx)
		if s.dialect == mysqlDialect {
			var affected int64
			affected, err = tx.Exec(ctx, `UPDATE chat_questions SET state=?,resolved_at=CASE WHEN ?='resolved' THEN ? ELSE resolved_at END,updated_at=? WHERE id=? AND state='pending'`, to, to, now, now, id)
			if err == nil && affected == 0 {
				err = ErrNoRows
			} else if err == nil {
				err = scanChatQuestion(tx.QueryRow(ctx, `SELECT `+chatQuestionColumns+` FROM chat_questions WHERE id=? AND state=?`, id, to), &x)
			}
		} else {
			err = scanChatQuestion(tx.QueryRow(ctx, `UPDATE chat_questions SET state=$2,resolved_at=CASE WHEN $2='resolved' THEN $3 ELSE resolved_at END,updated_at=$3 WHERE id=$1 AND state='pending' RETURNING `+chatQuestionColumns, id, to, now), &x)
		}
		if err == nil {
			if s.dialect == mysqlDialect {
				if to == "withdrawn" {
					err = mysqlSupersedeDecisionTx(ctx, tx, []string{DecisionSourceChat}, id, "withdrawn", now)
				} else {
					_, err = tx.Exec(ctx, `UPDATE decision_requests SET status='answered',answer='',answered_by=?,answered_at=?,updated_at=? WHERE source='chat' AND source_ref=? AND status='open'`, by, now, now, id)
				}
			} else {
				err = closeChatDecisionTx(ctx, pgxTx(tx), id, to, "", by, now)
			}
			if err != nil {
				return err
			}
			out = x
			return tx.Commit(ctx)
		}
		if !errors.Is(err, ErrNoRows) {
			return err
		}
		// Read on this transaction: asking the pool for a second connection while
		// holding one deadlocks a full pool (hk 9696).
		if err = scanChatQuestion(tx.QueryRow(ctx, s.q(`SELECT `+chatQuestionColumns+` FROM chat_questions WHERE id=$1`, `SELECT `+chatQuestionColumns+` FROM chat_questions WHERE id=?`), id), &x); err != nil {
			if errors.Is(err, ErrNoRows) {
				return ErrChatQuestionNotFound
			}
			return err
		}
		return ErrChatQuestionConflict
	})
	return out, err
}

// ListChatQuestions returns questions in id order, which matches creation
// order for the Q-YYYYMMDD-NN format. afterID is an exclusive cursor.
func (s *Store) ListChatQuestions(ctx context.Context, lane, state, afterID string, limit int) ([]ChatQuestion, error) {
	if (lane != "" && !validName(lane)) || (state != "" && !chatQuestionStates[state]) || (afterID != "" && !chatQuestionIDRE.MatchString(afterID)) {
		return nil, errors.New("invalid chat question query")
	}
	if limit < 1 {
		limit = 20
	}
	if limit > 1000 {
		limit = 1000
	}
	q, args := `SELECT `+chatQuestionColumns+` FROM chat_questions WHERE 1=1`, []any{}
	if lane != "" {
		args = append(args, lane)
		q += s.q(fmt.Sprintf(" AND lane=$%d", len(args)), " AND lane=?")
	}
	if state != "" {
		args = append(args, state)
		q += s.q(fmt.Sprintf(" AND state=$%d", len(args)), " AND state=?")
	}
	if afterID != "" {
		args = append(args, afterID)
		q += s.q(fmt.Sprintf(" AND id>$%d", len(args)), " AND id>?")
	}
	args = append(args, limit)
	q += s.q(fmt.Sprintf(" ORDER BY id ASC LIMIT $%d", len(args)), " ORDER BY id ASC LIMIT ?")
	rows, err := s.db().Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ChatQuestion{}
	for rows.Next() {
		var x ChatQuestion
		if err := scanChatQuestion(rows, &x); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// CreateChatMessage keeps the legacy store call working. The server chooses
// stored for operator messages and not_sent for desk messages.
func (s *Store) CreateChatMessage(ctx context.Context, x ChatMessage) (ChatMessage, error) {
	message, _, err := s.PostChatMessage(ctx, ChatMessagePost{Message: x})
	return message, err
}

// PostChatMessage commits the body, Q changes and relation snapshots together.
// The event-key lookup happens before any Q mutation, including on replay.
// Relations are read after the write retry has returned: a read that fails
// after a legacy commit must not be retried as a second insert.
func (s *Store) PostChatMessage(ctx context.Context, post ChatMessagePost) (ChatMessage, bool, error) {
	var out ChatMessage
	var created bool
	err := s.retryTx(ctx, func() error {
		var err error
		out, created, err = s.postChatMessageOnce(ctx, post)
		return err
	})
	if err != nil {
		return ChatMessage{}, false, err
	}
	if err := s.loadChatRelations(ctx, []*ChatMessage{&out}); err != nil {
		return ChatMessage{}, false, err
	}
	return out, created, nil
}

// postChatMessageOnce is one attempt of PostChatMessage's transaction.
func (s *Store) postChatMessageOnce(ctx context.Context, post ChatMessagePost) (ChatMessage, bool, error) {
	m := post.Message
	var err error
	m.ConversationID, err = chatConversation(m.ConversationID)
	if err != nil {
		return ChatMessage{}, false, err
	}
	if m.SourceChannel == "" {
		m.SourceChannel = "legacy"
	}
	if !chatAuthors[m.Author] || m.Body == "" || !validText(m.Body, MaxBytes) ||
		(m.SourceChannel != "legacy" && m.SourceChannel != "web" && m.SourceChannel != "claude_stop" && m.SourceChannel != "assistant") ||
		(m.SourceChannel == "web" && m.Author != "operator") ||
		(m.SourceChannel == "assistant" && m.Author != "operator") ||
		(m.SourceChannel == "claude_stop" && m.Author != "desk") ||
		(m.SourceChannel != "assistant" && len(post.Answers) != 0) ||
		(m.OriginEventID != "" && (len(m.OriginEventID) > 256 || !validText(m.OriginEventID, 256) || strings.ContainsAny(m.OriginEventID, "\n\r"))) ||
		(m.SourceChannel != "legacy" && m.OriginEventID == "") ||
		len(post.Questions) > 1000 || len(post.QuestionIDs) > 1000 || len(post.ProcessedQuestionIDs) > 1000 || len(post.Answers) > 1000 ||
		(m.Author == "operator" && (len(post.Questions) != 0 || len(post.ProcessedQuestionIDs) != 0)) ||
		(m.Author == "desk" && len(post.QuestionIDs) != 0) {
		return ChatMessage{}, false, errors.New("invalid chat message")
	}
	if err := guard.Reject(m.Body); err != nil {
		return ChatMessage{}, false, err
	}
	for i := range post.Questions {
		if post.Questions[i].ConversationID != "" && post.Questions[i].ConversationID != m.ConversationID {
			return ChatMessage{}, false, ErrChatConversation
		}
		post.Questions[i].ConversationID = m.ConversationID
		if !validChatQuestion(post.Questions[i]) {
			return ChatMessage{}, false, errors.New("invalid chat question")
		}
		if err := guard.Reject(post.Questions[i].Body); err != nil {
			return ChatMessage{}, false, err
		}
	}
	for _, id := range append(append([]string{}, post.QuestionIDs...), post.ProcessedQuestionIDs...) {
		if !chatQuestionIDRE.MatchString(id) {
			return ChatMessage{}, false, errors.New("invalid chat question id")
		}
	}
	answered := map[string]bool{}
	for _, a := range post.Answers {
		if !chatQuestionIDRE.MatchString(a.QuestionID) {
			return ChatMessage{}, false, errors.New("invalid chat question id")
		}
		if a.Revision < 1 || answered[a.QuestionID] {
			return ChatMessage{}, false, errors.New("invalid chat answer")
		}
		answered[a.QuestionID] = true
	}
	for _, id := range post.QuestionIDs {
		if answered[id] {
			// One message cannot both reply-relate and answer the same
			// question; the answer path writes the relation itself.
			return ChatMessage{}, false, errors.New("invalid chat answer")
		}
	}
	sort.Slice(post.Questions, func(i, j int) bool { return post.Questions[i].ID < post.Questions[j].ID })
	for i := 1; i < len(post.Questions); i++ {
		if post.Questions[i-1].ID == post.Questions[i].ID {
			return ChatMessage{}, false, errors.New("duplicate chat question")
		}
	}
	post.QuestionIDs = uniqueSorted(post.QuestionIDs)
	post.ProcessedQuestionIDs = uniqueSorted(post.ProcessedQuestionIDs)
	sort.Slice(post.Answers, func(i, j int) bool { return post.Answers[i].QuestionID < post.Answers[j].QuestionID })
	// Only the semantic fields enter the fingerprint. Current Q state and
	// timestamps cannot change what a prior event meant.
	type questionPayload struct{ ID, Lane, Body string }
	qs := make([]questionPayload, 0, len(post.Questions))
	for _, q := range post.Questions {
		qs = append(qs, questionPayload{q.ID, q.Lane, q.Body})
	}
	payload, _ := json.Marshal(struct {
		Author, Body                      string
		Questions                         []questionPayload
		QuestionIDs, ProcessedQuestionIDs []string
		Answers                           []ChatAnswerInput `json:",omitempty"`
	}{m.Author, m.Body, qs, post.QuestionIDs, post.ProcessedQuestionIDs, post.Answers})
	hash := fmt.Sprintf("%x", sha256.Sum256(payload))
	tx, release, err := s.begin(ctx)
	if err != nil {
		return ChatMessage{}, false, err
	}
	defer release()
	defer tx.Rollback(ctx)
	if m.OriginEventID != "" {
		key := strings.Join([]string{m.ConversationID, m.SourceChannel, m.OriginEventID}, "\x1f")
		if s.dialect == mysqlDialect {
			if _, err := mysqlTransactionLock(ctx, tx, mysqlLockKey("text", key), false); err != nil {
				return ChatMessage{}, false, err
			}
		} else if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1)::bigint)`, key); err != nil {
			return ChatMessage{}, false, err
		}
		var old ChatMessage
		var oldHash string
		err = scanChatMessageWithHash(tx.QueryRow(ctx, sqlFor(tx, `SELECT `+chatMessageColumns+`,semantic_hash FROM chat_messages WHERE conversation_id=$1 AND source_channel=$2 AND origin_event_id=$3`, `SELECT `+chatMessageColumns+`,semantic_hash FROM chat_messages WHERE conversation_id=? AND source_channel=? AND origin_event_id=?`), m.ConversationID, m.SourceChannel, m.OriginEventID), &old, &oldHash)
		if err == nil {
			if oldHash != hash {
				return ChatMessage{}, false, ErrChatMessageConflict
			}
			if err := tx.Commit(ctx); err != nil {
				return ChatMessage{}, false, err
			}
			return old, false, nil
		}
		if !errors.Is(err, ErrNoRows) {
			return ChatMessage{}, false, err
		}
	}
	now := time.Now().UTC()
	if m.Author == "desk" {
		m.RelayState = "not_sent"
	} else {
		m.RelayState = "stored"
	}
	m.ID, m.CreatedAt, m.DeliveredAt = 0, now, nil
	if s.dialect == mysqlDialect {
		id, err := tx.InsertID(ctx, `INSERT INTO chat_messages(conversation_id,author,body,source_channel,origin_event_id,origin_timestamp,semantic_hash,relay_state,created_at) VALUES(?,?,?,?,?,?,?,?,?)`,
			m.ConversationID, m.Author, m.Body, m.SourceChannel, m.OriginEventID, m.OriginTimestamp, hash, m.RelayState, now)
		if err != nil {
			return ChatMessage{}, false, err
		}
		if err := scanChatMessage(tx.QueryRow(ctx, `SELECT `+chatMessageColumns+` FROM chat_messages WHERE id=?`, id), &m); err != nil {
			return ChatMessage{}, false, err
		}
	} else if err := scanChatMessage(tx.QueryRow(ctx, `INSERT INTO chat_messages(conversation_id,author,body,source_channel,origin_event_id,origin_timestamp,semantic_hash,relay_state,created_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING `+chatMessageColumns, m.ConversationID, m.Author, m.Body, m.SourceChannel, m.OriginEventID, m.OriginTimestamp, hash, m.RelayState, now), &m); err != nil {
		return ChatMessage{}, false, err
	}
	for _, q := range post.Questions {
		var stored ChatQuestion
		var created bool
		var err error
		if s.dialect == mysqlDialect {
			_, err = tx.Exec(ctx, `INSERT INTO chat_questions(id,conversation_id,lane,body,state,created_at,updated_at) VALUES(?,?,?,?, 'pending',?,?)`, q.ID, m.ConversationID, q.Lane, q.Body, now, now)
			if errors.Is(err, errUniqueViolation) {
				err = nil
				_, err = tx.Exec(ctx, `UPDATE chat_questions SET revision=revision+IF(body<>? OR lane<>?,1,0),answer_message_id=IF(body<>? OR lane<>?,NULL,answer_message_id),lane=?,body=?,updated_at=? WHERE id=? AND conversation_id=?`,
					q.Body, q.Lane, q.Body, q.Lane, q.Lane, q.Body, now, q.ID, m.ConversationID)
			} else if err == nil {
				created = true
			}
			if err == nil {
				err = scanChatQuestion(tx.QueryRow(ctx, `SELECT `+chatQuestionColumns+` FROM chat_questions WHERE id=? AND conversation_id=?`, q.ID, m.ConversationID), &stored)
			}
			if errors.Is(err, ErrNoRows) {
				return ChatMessage{}, false, ErrChatConversation
			}
		} else {
			err = scanChatQuestionCreated(tx.QueryRow(ctx, chatQuestionUpsert+`,(xmax=0) AS created`, q.ID, m.ConversationID, q.Lane, q.Body, now), &stored, &created)
		}
		if errors.Is(err, ErrNoRows) {
			return ChatMessage{}, false, ErrChatConversation
		}
		if err != nil {
			return ChatMessage{}, false, err
		}
		if s.dialect == mysqlDialect {
			err = mirrorChatQuestionMySQLTx(ctx, tx, stored, created, now)
		} else {
			err = mirrorChatQuestionTx(ctx, pgxTx(tx), stored, created, now)
		}
		if err != nil {
			return ChatMessage{}, false, err
		}
	}
	addRelation := func(id, kind string) error {
		var conversation, body string
		err := tx.QueryRow(ctx, sqlFor(tx, `SELECT conversation_id,body FROM chat_questions WHERE id=$1 FOR SHARE`, `SELECT conversation_id,body FROM chat_questions WHERE id=? FOR SHARE`), id).Scan(&conversation, &body)
		if errors.Is(err, ErrNoRows) {
			return ErrChatQuestionNotFound
		}
		if err != nil {
			return err
		}
		if conversation != m.ConversationID {
			return ErrChatConversation
		}
		_, err = tx.Exec(ctx, sqlFor(tx, `INSERT INTO chat_message_questions(message_id,question_id,relation_kind,question_text) VALUES($1,$2,$3,$4)`, `INSERT INTO chat_message_questions(message_id,question_id,relation_kind,question_text) VALUES(?,?,?,?)`), m.ID, id, kind, body)
		return err
	}
	for _, q := range post.Questions {
		if err := addRelation(q.ID, "posted"); err != nil {
			return ChatMessage{}, false, err
		}
	}
	for _, id := range post.QuestionIDs {
		if err := addRelation(id, "reply"); err != nil {
			return ChatMessage{}, false, err
		}
	}
	for _, id := range post.ProcessedQuestionIDs {
		if err := addRelation(id, "resolve"); err != nil {
			return ChatMessage{}, false, err
		}
		var state string
		if err := tx.QueryRow(ctx, sqlFor(tx, `SELECT state FROM chat_questions WHERE id=$1`, `SELECT state FROM chat_questions WHERE id=?`), id).Scan(&state); err != nil {
			return ChatMessage{}, false, err
		}
		if state == "withdrawn" {
			return ChatMessage{}, false, ErrChatQuestionConflict
		}
		var tag int64
		var err error
		if s.dialect == mysqlDialect {
			tag, err = tx.Exec(ctx, `UPDATE chat_questions SET state='resolved',resolved_at=COALESCE(resolved_at,?),updated_at=? WHERE id=? AND state='pending'`, now, now, id)
		} else {
			tag, err = tx.Exec(ctx, `UPDATE chat_questions SET state='resolved',resolved_at=COALESCE(resolved_at,$2),updated_at=$2 WHERE id=$1 AND state='pending'`, id, now)
		}
		if err != nil {
			return ChatMessage{}, false, err
		} else if tag != 0 {
			var err error
			if s.dialect == mysqlDialect {
				_, err = tx.Exec(ctx, `UPDATE decision_requests SET status='answered',answer=?,answered_by=?,answered_at=?,updated_at=? WHERE source='chat' AND source_ref=? AND status='open'`, m.Body, m.Author, now, now, id)
			} else {
				err = closeChatDecisionTx(ctx, pgxTx(tx), id, "resolved", m.Body, m.Author, now)
			}
			if err != nil {
				return ChatMessage{}, false, err
			}
		}
	}
	// Assistant-channel answers: each takes the question's one answer slot
	// under the row lock. State, the caller's expected revision and the empty
	// slot are the CAS predicate — any mismatch is a stale answer and the
	// whole post (message, relations, notifications) rolls back.
	for _, a := range post.Answers {
		var qLane, qConversation, qState, qBody string
		var qRevision int
		var qAnswered *int64
		err := tx.QueryRow(ctx, sqlFor(tx, `SELECT lane,conversation_id,state,revision,answer_message_id,body FROM chat_questions WHERE id=$1 FOR UPDATE`, `SELECT lane,conversation_id,state,revision,answer_message_id,body FROM chat_questions WHERE id=? FOR UPDATE`), a.QuestionID).Scan(&qLane, &qConversation, &qState, &qRevision, &qAnswered, &qBody)
		if errors.Is(err, ErrNoRows) {
			return ChatMessage{}, false, ErrChatQuestionNotFound
		}
		if err != nil {
			return ChatMessage{}, false, err
		}
		if qConversation != m.ConversationID {
			return ChatMessage{}, false, ErrChatConversation
		}
		if qState != "pending" || qRevision != a.Revision || qAnswered != nil {
			return ChatMessage{}, false, ErrChatQuestionStale
		}
		answerArgs := []any{a.QuestionID, m.ID, now, a.Revision}
		if s.dialect == mysqlDialect {
			answerArgs = []any{m.ID, now, a.QuestionID, a.Revision}
		}
		if tag, err := tx.Exec(ctx, sqlFor(tx, `UPDATE chat_questions SET answer_message_id=$2,updated_at=$3 WHERE id=$1 AND state='pending' AND revision=$4 AND answer_message_id IS NULL`, `UPDATE chat_questions SET answer_message_id=?,updated_at=? WHERE id=? AND state='pending' AND revision=? AND answer_message_id IS NULL`), answerArgs...); err != nil {
			return ChatMessage{}, false, err
		} else if tag != 1 {
			return ChatMessage{}, false, ErrChatQuestionStale
		}
		if _, err := tx.Exec(ctx, sqlFor(tx, `INSERT INTO chat_message_questions(message_id,question_id,relation_kind,question_text) VALUES($1,$2,'reply',$3)`, `INSERT INTO chat_message_questions(message_id,question_id,relation_kind,question_text) VALUES(?,?,'reply',?)`), m.ID, a.QuestionID, qBody); err != nil {
			return ChatMessage{}, false, err
		}
		eventID := chatAnsweredEventID(a.QuestionID, a.Revision)
		text := assistantLaneText("[via berry] "+a.QuestionID+" answered: ", m.Body)
		if err := insertNotificationOutbox(ctx, tx, OutboxKindChatAnswer, qLane, eventID, text, now); err != nil {
			return ChatMessage{}, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return ChatMessage{}, false, err
	}
	return m, true, nil
}

func uniqueSorted(ids []string) []string {
	out := append([]string{}, ids...)
	sort.Strings(out)
	return slicesCompact(out)
}
func slicesCompact(ids []string) []string {
	if len(ids) == 0 {
		return ids
	}
	n := 1
	for _, id := range ids[1:] {
		if id != ids[n-1] {
			ids[n] = id
			n++
		}
	}
	return ids[:n]
}
func scanChatMessageWithHash(row interface{ Scan(...any) error }, x *ChatMessage, hash *string) error {
	x.QuestionRelations = []ChatQuestionRelation{}
	return row.Scan(&x.ID, &x.ConversationID, &x.Author, &x.Body, &x.SourceChannel, &x.OriginEventID, &x.OriginTimestamp, &x.RelayState, &x.CreatedAt, &x.DeliveredAt, hash)
}

func (s *Store) loadChatRelations(ctx context.Context, messages []*ChatMessage) error {
	if len(messages) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(messages))
	byID := make(map[int64]*ChatMessage, len(messages))
	for _, m := range messages {
		ids = append(ids, m.ID)
		byID[m.ID] = m
		m.QuestionRelations = []ChatQuestionRelation{}
	}
	query, args := `SELECT message_id,question_id,relation_kind,question_text FROM chat_message_questions WHERE message_id=ANY($1) ORDER BY message_id,relation_kind,question_id`, []any{ids}
	if s.dialect == mysqlDialect {
		query = `SELECT message_id,question_id,relation_kind,question_text FROM chat_message_questions WHERE message_id IN (` + placeholders(len(ids)) + `) ORDER BY message_id,relation_kind,question_id`
		args = make([]any, len(ids))
		for i, id := range ids {
			args[i] = id
		}
	}
	rows, err := s.db().Query(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var r ChatQuestionRelation
		if err := rows.Scan(&id, &r.QuestionID, &r.RelationKind, &r.QuestionText); err != nil {
			return err
		}
		byID[id].QuestionRelations = append(byID[id].QuestionRelations, r)
	}
	return rows.Err()
}

// MarkChatMessageDelivered records the first successful relay. Subsequent
// calls are intentionally idempotent and return the original delivery time.
func (s *Store) MarkChatMessageDelivered(ctx context.Context, id int64) (ChatMessage, error) {
	if id < 1 {
		return ChatMessage{}, errors.New("invalid chat message delivery")
	}
	var x ChatMessage
	var err error
	if s.dialect == mysqlDialect {
		_, err = s.db().Exec(ctx, `UPDATE chat_messages SET relay_state='delivered',delivered_at=UTC_TIMESTAMP(6) WHERE id=? AND author='operator' AND relay_state='stored'`, id)
		if err == nil {
			err = scanChatMessage(s.db().QueryRow(ctx, `SELECT `+chatMessageColumns+` FROM chat_messages WHERE id=? AND author='operator' AND relay_state='delivered'`, id), &x)
		}
	} else {
		err = scanChatMessage(s.db().QueryRow(ctx, `UPDATE chat_messages SET relay_state='delivered',delivered_at=now() WHERE id=$1 AND author='operator' AND relay_state='stored' RETURNING `+chatMessageColumns, id), &x)
	}
	if err == nil {
		if err := s.loadChatRelations(ctx, []*ChatMessage{&x}); err != nil {
			return ChatMessage{}, err
		}
		return x, nil
	}
	if !errors.Is(err, ErrNoRows) {
		return ChatMessage{}, err
	}
	if err = scanChatMessage(s.db().QueryRow(ctx, s.q(`SELECT `+chatMessageColumns+` FROM chat_messages WHERE id=$1`, `SELECT `+chatMessageColumns+` FROM chat_messages WHERE id=?`), id), &x); err != nil {
		if errors.Is(err, ErrNoRows) {
			return ChatMessage{}, ErrChatMessageNotFound
		}
		return ChatMessage{}, err
	}
	if x.Author != "operator" {
		return ChatMessage{}, ErrChatMessageConflict
	}
	if err := s.loadChatRelations(ctx, []*ChatMessage{&x}); err != nil {
		return ChatMessage{}, err
	}
	return x, nil
}

// MarkChatMessageFailed records a relay failure. Only stored rows can fail;
// delivered history is terminal.
func (s *Store) MarkChatMessageFailed(ctx context.Context, id int64) (ChatMessage, error) {
	if id < 1 {
		return ChatMessage{}, errors.New("invalid chat message failure")
	}
	var x ChatMessage
	var err error
	if s.dialect == mysqlDialect {
		var matched int64
		matched, err = s.db().Exec(ctx, `UPDATE chat_messages SET relay_state='failed' WHERE id=? AND author='operator' AND relay_state='stored'`, id)
		if err == nil {
			if matched == 0 {
				err = ErrNoRows
			} else {
				err = scanChatMessage(s.db().QueryRow(ctx, `SELECT `+chatMessageColumns+` FROM chat_messages WHERE id=? AND author='operator' AND relay_state='failed'`, id), &x)
			}
		}
	} else {
		err = scanChatMessage(s.db().QueryRow(ctx, `UPDATE chat_messages SET relay_state='failed' WHERE id=$1 AND author='operator' AND relay_state='stored' RETURNING `+chatMessageColumns, id), &x)
	}
	if err == nil {
		if err := s.loadChatRelations(ctx, []*ChatMessage{&x}); err != nil {
			return ChatMessage{}, err
		}
		return x, nil
	}
	if !errors.Is(err, ErrNoRows) {
		return ChatMessage{}, err
	}
	if err = scanChatMessage(s.db().QueryRow(ctx, s.q(`SELECT `+chatMessageColumns+` FROM chat_messages WHERE id=$1`, `SELECT `+chatMessageColumns+` FROM chat_messages WHERE id=?`), id), &x); err != nil {
		if errors.Is(err, ErrNoRows) {
			return ChatMessage{}, ErrChatMessageNotFound
		}
		return ChatMessage{}, err
	}
	return ChatMessage{}, ErrChatMessageConflict
}

// ListChatMessages returns messages in durable insertion order. afterID is an
// exclusive cursor; undelivered restricts to rows still awaiting relay.
func (s *Store) ListChatMessages(ctx context.Context, author string, undelivered bool, afterID int64, limit int) ([]ChatMessage, error) {
	if (author != "" && !chatAuthors[author]) || afterID < 0 {
		return nil, errors.New("invalid chat message query")
	}
	if limit < 1 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	q, args := `SELECT `+chatMessageColumns+` FROM chat_messages WHERE 1=1`, []any{}
	if author != "" {
		args = append(args, author)
		q += s.q(fmt.Sprintf(" AND author=$%d", len(args)), " AND author=?")
	}
	if undelivered {
		q += " AND author='operator' AND relay_state='stored'"
	}
	if afterID > 0 {
		args = append(args, afterID)
		q += s.q(fmt.Sprintf(" AND id>$%d", len(args)), " AND id>?")
	}
	args = append(args, limit)
	q += s.q(fmt.Sprintf(" ORDER BY id ASC LIMIT $%d", len(args)), " ORDER BY id ASC LIMIT ?")
	rows, err := s.db().Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ChatMessage{}
	for rows.Next() {
		var x ChatMessage
		if err := scanChatMessage(rows, &x); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	ptrs := make([]*ChatMessage, 0, len(out))
	for i := range out {
		ptrs = append(ptrs, &out[i])
	}
	if err := s.loadChatRelations(ctx, ptrs); err != nil {
		return nil, err
	}
	return out, nil
}

// chatPruneCutoff is one year before now, in UTC. A Feb 29 run gives Feb 28:
// MySQL's DATE_SUB and PostgreSQL's now() - interval '1 year' both clamp to the
// end of February, where Go's AddDate would roll over to Mar 1 and prune a
// day of retained operator messages early.
func chatPruneCutoff(now time.Time) time.Time {
	now = now.UTC()
	if now.Month() == time.February && now.Day() == 29 {
		return time.Date(now.Year()-1, time.February, 28, now.Hour(), now.Minute(), now.Second(), now.Nanosecond(), time.UTC)
	}
	return now.AddDate(-1, 0, 0)
}

// PruneChat deletes terminal-state chat rows older than one year — resolved
// and withdrawn questions, delivered messages. Non-terminal rows (pending
// questions, stored or failed messages) are live operations data and are
// preserved regardless of age. Each table's delete is bounded by limit so one
// run can never empty a table at once; remaining expired rows are removed by
// subsequent runs.
func (s *Store) PruneChat(ctx context.Context, limit int) (int64, error) {
	// One retention cutoff for every table in this transaction. PostgreSQL's
	// now() is the transaction's time; MySQL's UTC_TIMESTAMP is per statement,
	// so the MySQL statements take this Go time instead (design §11.4).
	cutoff := chatPruneCutoff(time.Now())
	if limit < 1 || limit > ChatPruneMaxDelete {
		limit = ChatPruneMaxDelete
	}
	var out int64
	err := s.retryTx(ctx, func() error {
		var err error
		out, err = s.pruneChatOnce(ctx, cutoff, limit)
		return err
	})
	return out, err
}

// pruneChatOnce is one attempt of PruneChat's transaction.
func (s *Store) pruneChatOnce(ctx context.Context, cutoff time.Time, limit int) (int64, error) {
	tx, release, err := s.begin(ctx)
	if err != nil {
		return 0, err
	}
	defer release()
	defer tx.Rollback(ctx)
	var total int64
	for _, t := range chatPruneTables {
		var tag int64
		var err error
		if s.dialect == mysqlDialect {
			states := sortedStateKeys(t.terminal)
			query := `SELECT id FROM ` + t.table + ` WHERE created_at<? AND ` + t.stateColumn + ` IN (` + placeholders(len(states)) + `) ORDER BY created_at ASC,id ASC LIMIT ? FOR UPDATE`
			args := append(make([]any, 0, len(states)+2), cutoff)
			for _, state := range states {
				args = append(args, state)
			}
			args = append(args, limit)
			rows, e := tx.Query(ctx, query, args...)
			if e != nil {
				return 0, e
			}
			var ids []any
			for rows.Next() {
				var id string
				if e := rows.Scan(&id); e != nil {
					rows.Close()
					return 0, e
				}
				ids = append(ids, id)
			}
			rows.Close()
			if e := rows.Err(); e != nil {
				return 0, e
			}
			if len(ids) > 0 {
				delArgs := append([]any{}, ids...)
				tag, err = tx.Exec(ctx, `DELETE FROM `+t.table+` WHERE id IN (`+placeholders(len(ids))+`)`, delArgs...)
			}
		} else {
			tag, err = tx.Exec(ctx, `DELETE FROM `+t.table+` WHERE id IN (SELECT id FROM `+t.table+` WHERE created_at < now() - interval '1 year' AND `+t.stateColumn+` = ANY($1) ORDER BY created_at ASC, id ASC LIMIT $2)`, sortedStateKeys(t.terminal), limit)
		}
		if err != nil {
			return 0, err
		}
		total += tag
	}
	// Desk rows are conversation history, not operator directives. The
	// directive retention rule only applies to delivered operator messages.
	var tag int64
	if s.dialect == mysqlDialect {
		rows, err := tx.Query(ctx, `SELECT id FROM chat_messages WHERE author='operator' AND relay_state='delivered' AND created_at<? ORDER BY created_at,id LIMIT ? FOR UPDATE`, cutoff, limit)
		if err != nil {
			return 0, err
		}
		var ids []any
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return 0, err
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
		if len(ids) > 0 {
			if _, err := tx.Exec(ctx, `DELETE FROM chat_message_questions WHERE message_id IN (`+placeholders(len(ids))+`)`, ids...); err != nil {
				return 0, err
			}
			tag, err = tx.Exec(ctx, `DELETE FROM chat_messages WHERE id IN (`+placeholders(len(ids))+`)`, ids...)
			if err != nil {
				return 0, err
			}
		}
	} else {
		tag, err = tx.Exec(ctx, `DELETE FROM chat_messages WHERE id IN (SELECT id FROM chat_messages WHERE author='operator' AND relay_state='delivered' AND created_at < now() - interval '1 year' ORDER BY created_at,id LIMIT $1)`, limit)
	}
	if err != nil {
		return 0, err
	}
	total += tag
	return total, tx.Commit(ctx)
}
