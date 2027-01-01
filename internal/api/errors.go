package api

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"strings"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/mgh3326/handoffkeep/internal/attachments"
	"github.com/mgh3326/handoffkeep/internal/guard"
	"github.com/mgh3326/handoffkeep/internal/mysqlurl"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/telemetry"
	"github.com/mgh3326/handoffkeep/internal/ytwrite"
)

// Every JSON error body is {"error": "<snake_code>"}, optionally with extra
// detail keys ("reason", "pattern", "conflicts", "similar_tasks",
// "request_id"). Handlers
// write a known failure with writeError and hand anything returned by the
// store or a service to appErr, which maps it through errorRules.

func jsonOut(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError writes the standard error body for a failure the handler has
// already classified.
func writeError(w http.ResponseWriter, status int, code string) {
	jsonOut(w, status, map[string]string{"error": code})
}

// writeParamError is the one helper for a refusal that names its parameter
// (hk 6479). The code stays the old one, so old clients keep working; param
// names the rejected query parameter and allowed carries what it accepts — a
// "1..1000" range string or the accepted vocabulary. An optional
// store-authored reason is kept for refusals whose reason old clients read
// (the area vocabulary). Never build these bodies ad-hoc in a handler; call
// this.
func writeParamError(w http.ResponseWriter, status int, code, param string, allowed any, reason ...string) {
	body := map[string]any{"error": code, "param": param, "allowed": allowed}
	if len(reason) > 0 && reason[0] != "" {
		body["reason"] = reason[0]
	}
	jsonOut(w, status, body)
}

// errorRule maps one sentinel error to its HTTP status and wire code. When
// reason is set, the text after "<sentinel text>: " is returned as "reason";
// only set it for sentinels whose reason is store-authored, never echoed
// input.
type errorRule struct {
	err    error
	status int
	code   string
	reason bool
}

// errorRules is the one table from sentinel to response. Order matters only
// where one error could match two rules; the first match wins.
var errorRules = []errorRule{
	{store.ErrDiscussionLaneReserved, http.StatusBadRequest, "invalid_context", true},
	{store.ErrDialectUnsupported, http.StatusNotImplemented, "dialect_unsupported", false},
	{ytwrite.ErrNotFound, http.StatusNotFound, "ytwrite_not_found", false},
	{ytwrite.ErrState, http.StatusConflict, "ytwrite_state", false},
	{ytwrite.ErrInvalid, http.StatusBadRequest, "ytwrite_invalid", false},
	{ytwrite.ErrConflictingResult, http.StatusConflict, "ytwrite_conflicting_result", false},
	{store.ErrYTAuthorityRefused, http.StatusConflict, "yt_authority_refused", true},
	{store.ErrYTCommentUnsendable, http.StatusBadRequest, "yt_comment_unsendable", true},
	{store.ErrInvalidSync, http.StatusBadRequest, "invalid_context", false},
	{store.ErrDocPruneInvalid, http.StatusBadRequest, "invalid_doc_prune", true},
	{store.ErrDocumentTooLarge, http.StatusRequestEntityTooLarge, "document_too_large", true},
	{store.ErrSpawnInvalid, http.StatusBadRequest, "invalid_context", true},
	{store.ErrTaskWaitInvalid, http.StatusBadRequest, "invalid_context", true},
	{store.ErrTaskWaitNotFound, http.StatusNotFound, "task_wait_not_found", false},
	{store.ErrLaneLookInvalid, http.StatusBadRequest, "lane_look_invalid", true},
	{attachments.ErrDisabled, http.StatusServiceUnavailable, "attachments_disabled", false},
	{attachments.ErrArchiveOff, http.StatusConflict, "attachment_archive_off", false},
	{store.ErrAttachmentArchived, http.StatusConflict, "attachment_archived", false},
	{store.ErrAttachmentNotFound, http.StatusNotFound, "not_found", false},
	{store.ErrAttachmentNotArchivable, http.StatusConflict, "attachment_not_archivable", false},
	{store.ErrAttachmentArchiveMismatch, http.StatusConflict, "attachment_archive_mismatch", false},
	{attachments.ErrTooLarge, http.StatusRequestEntityTooLarge, "attachment_too_large", false},
	{store.ErrAttachmentStorageCap, http.StatusInsufficientStorage, "attachment_storage_cap", false},
	{store.ErrAttachmentPutCap, http.StatusTooManyRequests, "attachment_put_cap", false},
	{store.ErrSearchTimeout, http.StatusServiceUnavailable, "search_timeout", false},
	{store.ErrSearchUnavailable, http.StatusServiceUnavailable, "search_unavailable", false},
	{attachments.ErrObjectStore, http.StatusBadGateway, "attachment_object_store_unavailable", false},
	{attachments.ErrDirectUploadDisabled, http.StatusServiceUnavailable, "attachment_direct_upload_disabled", false},
	{store.ErrAttachmentStagingCap, http.StatusInsufficientStorage, "attachment_staging_cap", false},
	{attachments.ErrUploadNotFound, http.StatusNotFound, "attachment_upload_not_found", false},
	{attachments.ErrUploadExpired, http.StatusGone, "attachment_upload_expired", false},
	{attachments.ErrUploadInProgress, http.StatusConflict, "attachment_upload_in_progress", false},
	{attachments.ErrUploadNotReceived, http.StatusConflict, "attachment_upload_not_received", false},
	{attachments.ErrUploadRefused, http.StatusUnprocessableEntity, "attachment_upload_refused", true},
	{store.ErrClosureInvalid, http.StatusBadRequest, "closure_invalid", true},
	{store.ErrTaskConflict, http.StatusConflict, "task_conflict", true},
	{store.ErrTaskMergePath, http.StatusConflict, "task_merge_path", false},
	{store.ErrTaskJobRequired, http.StatusConflict, "task_job_required", true},
	{store.ErrTriageGate, http.StatusConflict, "triage_gate", true},
	{store.ErrTicketSetConflict, http.StatusConflict, "ticket_set_conflict", true},
	{store.ErrTicketSetInvalid, http.StatusBadRequest, "ticket_set_invalid", true},
	{store.ErrDuplicateOfRequired, http.StatusBadRequest, "duplicate_of_required", true},
	{store.ErrTaskParentCycle, http.StatusConflict, "parent_cycle", true},
	{store.ErrTaskParentInvalid, http.StatusBadRequest, "parent_invalid", true},
	{store.ErrRelationCycle, http.StatusConflict, "relation_cycle", true},
	{store.ErrTaskProjectRequired, http.StatusBadRequest, "task_project_required", true},
	{store.ErrTaskProjectUnknown, http.StatusBadRequest, "task_project_unknown", true},
	{store.ErrTaskAreaUnknown, http.StatusBadRequest, "invalid_request", true},
	{store.ErrDispositionOperatorOnly, http.StatusConflict, "disposition_operator_only", false},
	{store.ErrDispositionStale, http.StatusConflict, "disposition_stale", false},
	{store.ErrTaskNotFound, http.StatusNotFound, "not_found", false},
	{store.ErrProjectNotFound, http.StatusNotFound, "project_not_found", false},
	{store.ErrCheckRunInvalid, http.StatusBadRequest, "invalid_check_run", true},
	{store.ErrCheckRunConflict, http.StatusConflict, "check_run_conflict", true},
	{store.ErrCheckRunNotFound, http.StatusNotFound, "check_run_not_found", false},
	{store.ErrFindingTaskNotFound, http.StatusNotFound, "finding_task_not_found", true},
	{store.ErrWebBuildInvalid, http.StatusBadRequest, "invalid_web_build", true},
	{store.ErrWebBuildConflict, http.StatusConflict, "web_build_conflict", false},
	{store.ErrWebBuildAddressInUse, http.StatusConflict, "web_build_address_in_use", false},
	{store.ErrWebBuildNotFound, http.StatusNotFound, "web_build_not_found", false},
	{store.ErrWebBuildDown, http.StatusConflict, "web_build_down", false},
	{store.ErrMilestoneNotFound, http.StatusNotFound, "milestone_not_found", false},
	{store.ErrMilestoneProject, http.StatusBadRequest, "milestone_project", false},
	{store.ErrTaskTerminal, http.StatusConflict, "task_terminal", false},
	{store.ErrInvalidTaskPriority, http.StatusBadRequest, "invalid_task_priority", false},
	{store.ErrInvalidCloseRule, http.StatusBadRequest, "invalid_close_rule", false},
	{store.ErrDecisionRequestOpen, http.StatusConflict, "decision_request_open", false},
	{store.ErrDecisionRequestStale, http.StatusConflict, "decision_request_stale", false},
	{store.ErrDecisionRequestResolved, http.StatusConflict, "decision_request_resolved", false},
	{store.ErrDecisionEventKeyConflict, http.StatusConflict, "decision_event_key_conflict", false},
	{store.ErrDecisionAttemptNotFound, http.StatusNotFound, "not_found", false},
	{store.ErrDecisionAttemptNotPending, http.StatusConflict, "decision_attempt_not_pending", false},
	{store.ErrDecisionAttemptDenied, http.StatusConflict, "decision_attempt_denied", false},
	{store.ErrDecisionAttachmentNotFound, http.StatusBadRequest, "decision_attachment_not_found", false},
	{store.ErrDocNotFound, http.StatusBadRequest, "doc_not_found", false},
	{store.ErrDecisionNewTaskProject, http.StatusBadRequest, "decision_new_task_project", false},
	{store.ErrRelayEventNotFound, http.StatusNotFound, "not_found", false},
	{store.ErrDeviationRefRequired, http.StatusBadRequest, "deviation_ref_required", false},
	{store.ErrDecidedByRequired, http.StatusBadRequest, "decided_by_required", false},
	{store.ErrBenchCatalogMonotonicity, http.StatusBadRequest, "bench_catalog_not_monotonic", false},
	{store.ErrBenchCatalogScoredSolUnrated, http.StatusBadRequest, "bench_catalog_scored_sol_unrated", false},
	{store.ErrDecisionRefRequired, http.StatusBadRequest, "decision_ref_required", false},
	{store.ErrBenchRepsRetryable, http.StatusServiceUnavailable, "bench_reps_retryable", false},
	{store.ErrChatQuestionNotFound, http.StatusNotFound, "not_found", false},
	{store.ErrChatMessageNotFound, http.StatusNotFound, "not_found", false},
	{store.ErrChatQuestionConflict, http.StatusConflict, "chat_question_conflict", false},
	{store.ErrChatQuestionStale, http.StatusConflict, "chat_question_stale", false},
	{store.ErrDecisionAssistantKind, http.StatusBadRequest, "decision_assistant_kind", false},
	{store.ErrInvalidProvenance, http.StatusBadRequest, "invalid_provenance", false},
	{store.ErrProvenanceRefMismatch, http.StatusConflict, "provenance_ref_mismatch", false},
	{store.ErrDecisionRequestHumanOnly, http.StatusConflict, "decision_request_human_only", true},
	{store.ErrPlacementConflict, http.StatusConflict, "placement_conflict", false},
	{store.ErrJobNotFound, http.StatusNotFound, "not_found", false},
	{store.ErrBenchRepNotFound, http.StatusNotFound, "not_found", false},
	{store.ErrJobIDTaken, http.StatusConflict, "job_id_taken", false},
	{store.ErrJobStateConflict, http.StatusConflict, "job_state_conflict", true},
	{store.ErrJobOwnerMismatch, http.StatusConflict, "job_owner_mismatch", false},
	{store.ErrOutboxEventNotFound, http.StatusNotFound, "not_found", false},
	{store.ErrOutboxConflict, http.StatusConflict, "notification_outbox_conflict", false},
	{store.ErrOutboxNotReceived, http.StatusConflict, "notification_outbox_not_received", false},
	{store.ErrChatConversation, http.StatusConflict, "chat_conversation_conflict", false},
	{store.ErrChatMessageConflict, http.StatusConflict, "chat_message_conflict", false},
	{store.ErrDecisionRecordNotFound, http.StatusNotFound, "not_found", false},
	{store.ErrDecisionRecordNotOpen, http.StatusConflict, "decision_request_not_open", false},
	{store.ErrLedgerAckBackward, http.StatusConflict, "ledger_ack_backward", true},
	{store.ErrChangeNotFound, http.StatusNotFound, "not_found", false},
	{store.ErrChangeDependencyCycle, http.StatusConflict, "change_dependency_cycle", false},
	{store.ErrVerificationExists, http.StatusConflict, "verification_exists", false},
	{store.ErrInvalidChangeWrite, http.StatusBadRequest, "invalid_context", true},
	{store.ErrInvalidPlacement, http.StatusBadRequest, "invalid_context", true},
	{store.ErrServiceRequired, http.StatusForbidden, "service_required", false},
	{store.ErrServiceRequestConflict, http.StatusConflict, "service_request_conflict", false},
	{store.ErrDotsRequestInvalid, http.StatusBadRequest, "invalid_context", true},
	{store.ErrRequestMaterialMissing, http.StatusBadRequest, "request_material_missing", true},
	{store.ErrRequestMaterialUnchecked, http.StatusServiceUnavailable, "request_material_unchecked", true},
	{store.ErrDotsResultNotFound, http.StatusNotFound, "not_found", false},
	{store.ErrDotsAdoptionFinal, http.StatusConflict, "dots_adoption_final", false},
	{store.ErrNoOpenDotsQuestion, http.StatusConflict, "no_open_dots_question", true},
	{store.ErrDotsQuestionAmbiguous, http.StatusConflict, "dots_question_ambiguous", true},
	{store.ErrInvalidDeployService, http.StatusBadRequest, "invalid_deploy_service", true},
	{store.ErrServiceNotFound, http.StatusNotFound, "not_found", false},
	{store.ErrOrderTaskStarted, http.StatusConflict, "order_task_started", true},
	{store.ErrOrderNoLane, http.StatusConflict, "order_no_lane", false},
	{store.ErrOrderKeyConflict, http.StatusConflict, "order_key_conflict", false},
	{store.ErrOrderNotOpen, http.StatusConflict, "order_not_open", false},
	{store.ErrOrderNoTarget, http.StatusConflict, "order_no_target", false},
	{store.ErrOrderNotFound, http.StatusNotFound, "not_found", false},
	{store.ErrOrderInvalid, http.StatusBadRequest, "order_invalid", true},
	{store.ErrOrderAckInvalid, http.StatusBadRequest, "invalid_context", true},
	{store.ErrInvalidTask, http.StatusBadRequest, "invalid_context", false},
}

// ErrorAnswer is the response to one error returned by the store or a service:
// its status and JSON body ({"error": code} plus detail keys).
type ErrorAnswer struct {
	Status int
	Body   map[string]any
	// Internal marks a failure of the server or its store, not of the request:
	// the route logs the error, which the client never sees.
	Internal bool
	// Retryable marks a write that was rolled back whole. The answer carries
	// Retry-After: 1.
	Retryable bool
}

// Code is the answer's wire code.
func (a ErrorAnswer) Code() string {
	code, _ := a.Body["error"].(string)
	return code
}

func codeAnswer(status int, code string) ErrorAnswer {
	return ErrorAnswer{Status: status, Body: map[string]any{"error": code}}
}

func internalAnswer(status int, code string) ErrorAnswer {
	return ErrorAnswer{Status: status, Body: map[string]any{"error": code}, Internal: true}
}

// AnswerError sorts an error returned by the store or a service, for /v1 and
// for the console's /ui/api, so both name one failure the same way. Sentinels
// go through errorRules; a failure of the database or network is Internal.
// known is false for an error nothing here names: /v1 answers it as a rejected
// request, the console as a server fault.
func AnswerError(r *http.Request, e error) (answer ErrorAnswer, known bool) {
	// These codes are the error's own text: fixed strings or store-built
	// validator messages, never echoed input.
	if errors.Is(e, attachments.ErrMIME) || errors.Is(e, attachments.ErrExtension) || errors.Is(e, store.ErrInvalidDecisionRequest) {
		return codeAnswer(http.StatusBadRequest, e.Error()), true
	}
	detailed := func(status int, body map[string]any) (ErrorAnswer, bool) {
		return ErrorAnswer{Status: status, Body: body}, true
	}
	var repConflict *store.BenchRepConflictError
	if errors.As(e, &repConflict) {
		return detailed(http.StatusConflict, map[string]any{"error": "bench_rep_conflict", "conflicts": repConflict.Conflicts})
	}
	var outcomeConflict *store.BenchRepOutcomeConflictError
	if errors.As(e, &outcomeConflict) {
		return detailed(http.StatusConflict, map[string]any{"error": "bench_rep_outcome_conflict", "field": outcomeConflict.Field})
	}
	var similar *store.SimilarTasksError
	if errors.As(e, &similar) {
		return detailed(http.StatusConflict, map[string]any{"error": "similar_tasks", "similar_tasks": similar.Tasks})
	}
	// The 409 names the record's current owner, so a stale writer can see who
	// holds the job (hk 5276).
	var ownerMismatch *store.JobOwnerMismatchError
	if errors.As(e, &ownerMismatch) {
		return detailed(http.StatusConflict, map[string]any{"error": "job_owner_mismatch", "owner_node": ownerMismatch.Owner.Node, "owner_epoch": ownerMismatch.Owner.Epoch})
	}
	for _, rule := range errorRules {
		if !errors.Is(e, rule.err) {
			continue
		}
		answer := codeAnswer(rule.status, rule.code)
		if rule.reason {
			if reason, ok := strings.CutPrefix(e.Error(), rule.err.Error()+": "); ok && reason != "" {
				answer.Body["reason"] = reason
			}
		}
		return answer, true
	}
	if p, ok := guard.SecretPattern(e); ok {
		body := map[string]any{"error": "secret_like_content", "pattern": p}
		var refusal *store.FieldSecretError
		if errors.As(e, &refusal) {
			body["field"] = refusal.Field
		}
		return detailed(http.StatusBadRequest, body)
	}
	if outcome := classifyStoreFailure(e); outcome != storeNone {
		return storeFailureAnswer(r, outcome), true
	}
	if isInternal(e) {
		return internalAnswer(http.StatusInternalServerError, "internal_error"), true
	}
	return ErrorAnswer{}, false
}

// appErr writes the response for an error returned by the store or a
// service, as AnswerError sorts it. An Internal answer is logged. An error
// AnswerError does not know is a rejected request: 400 invalid_context.
func appErr(w http.ResponseWriter, r *http.Request, e error) {
	answer, known := AnswerError(r, e)
	switch {
	case known && answer.Internal:
		if answer.Retryable {
			w.Header().Set("Retry-After", "1")
		}
		writeInternalStatus(w, r, answer.Status, answer.Code(), e)
		return
	case known:
		jsonOut(w, answer.Status, answer.Body)
		return
	}
	var decodeField *DecodeFieldError
	if errors.As(e, &decodeField) && decodeField.Field != "" {
		jsonOut(w, http.StatusBadRequest, map[string]string{"error": "invalid_context", "field": decodeField.Field})
		return
	}
	writeError(w, http.StatusBadRequest, "invalid_context")
}

// writeInternal logs an infrastructure failure as one api.internal_error line
// and answers 500 with code. request_id ties the client's error to this log
// line and to Sentry. trace_id, present only for a sampled OTLP trace, joins
// the line and the error to that trace.
func writeInternal(w http.ResponseWriter, r *http.Request, code string, e error) {
	writeInternalStatus(w, r, http.StatusInternalServerError, code, e)
}

// writeInternalStatus is writeInternal with the status the failure calls for:
// 500 for an internal failure, 503 when the store is unavailable.
func writeInternalStatus(w http.ResponseWriter, r *http.Request, status int, code string, e error) {
	requestID := telemetry.RequestID(r.Context())
	traceID := telemetry.TraceID(r.Context())
	client := clientOf(r.Context())
	log.Printf("api.internal_error request_id=%s trace_id=%s route=%q client=%q code=%s err=%q", requestID, traceID, r.Pattern, client, code, e.Error())
	body := map[string]string{"error": code}
	if requestID != "" {
		body["request_id"] = requestID
	}
	if traceID != "" {
		body["trace_id"] = traceID
	}
	jsonOut(w, status, body)
}

// mysqlClientErrors are the MySQL errors answered 400 invalid_context: data
// and constraint faults in the request's values (the equivalents of PostgreSQL
// classes 22 and 23), and the numbers answered through their sentinels with no
// errorRules row, which fall through to 400 as they always have: 1062, 1451,
// 1452, 3819, 4025 (mapDriverError's unique, foreign-key and check sentinels).
// 1205 and 1213 are not here: a rolled-back lock wait or deadlock is answered
// 503 store_retryable (see classifyStoreFailure). Every other MySQLError that
// is neither here nor a store failure is a 500 internal_error.
var mysqlClientErrors = map[uint16]bool{
	1048: true, // ER_BAD_NULL_ERROR
	1264: true, // ER_WARN_DATA_OUT_OF_RANGE
	1265: true, // ER_WARN_DATA_TRUNCATED
	1292: true, // ER_TRUNCATED_WRONG_VALUE
	1366: true, // ER_TRUNCATED_WRONG_VALUE_FOR_FIELD
	1406: true, // ER_DATA_TOO_LONG
	1690: true, // ER_DATA_OUT_OF_RANGE
	3140: true, // ER_INVALID_JSON_TEXT
	1022: true, // ER_DUP_KEY (a duplicate key on a table)
	1169: true, // ER_DUP_UNIQUE (a unique constraint refused the write)
	1216: true, // ER_NO_REFERENCED_ROW (a child row with no parent)
	1217: true, // ER_ROW_IS_REFERENCED (a parent row that children still reference)
	1367: true, // ER_ILLEGAL_VALUE_FOR_TYPE
	1586: true, // ER_DUP_ENTRY_WITH_KEY_NAME
	1062: true, // ER_DUP_ENTRY (unique sentinel)
	1451: true, // ER_ROW_IS_REFERENCED_2 (foreign-key sentinel)
	1452: true, // ER_NO_REFERENCED_ROW_2 (foreign-key sentinel)
	3819: true, // ER_CHECK_CONSTRAINT_VIOLATED (check sentinel)
	4025: true, // ER_CONSTRAINT_FAILED (check sentinel)
}

// mysqlUnreachableErrors are the MySQL errors raised before any statement
// reaches the server: a refused or unknown login, a shutdown, a database or
// host the server will not serve, a connection or resource limit, and the
// client-side connection errors that fail a dial.
var mysqlUnreachableErrors = map[uint16]bool{
	1040: true, // ER_CON_COUNT_ERROR
	1044: true, // ER_DBACCESS_DENIED_ERROR
	1045: true, // ER_ACCESS_DENIED_ERROR
	1049: true, // ER_BAD_DB_ERROR
	1053: true, // ER_SERVER_SHUTDOWN
	1129: true, // ER_HOST_IS_BLOCKED
	1130: true, // ER_HOST_NOT_PRIVILEGED
	1203: true, // ER_TOO_MANY_USER_CONNECTIONS
	1226: true, // ER_USER_LIMIT_REACHED
	3159: true, // ER_SECURE_TRANSPORT_REQUIRED
	2002: true, // CR_CONNECTION_ERROR
	2003: true, // CR_CONN_HOST_ERROR
}

// mysqlSentUnknownErrors are the MySQL errors for a connection lost after the
// statement may have reached the server: the server killed or went away under
// the statement, or the client timed out waiting on it.
var mysqlSentUnknownErrors = map[uint16]bool{
	1927: true, // ER_CONNECTION_KILLED
	4031: true, // ER_CLIENT_INTERACTION_TIMEOUT
	2006: true, // CR_SERVER_GONE_ERROR
	2013: true, // CR_SERVER_LOST
}

// storeFailure is what a store failure means for the answer, by the decision
// table of hk 8190. storeNone is any failure that is not a store failure.
type storeFailure int

const (
	storeNone storeFailure = iota
	// storeUnreachable: nothing reached the server. 503 store_unavailable for
	// every method.
	storeUnreachable
	// storeSentUnknown: the connection was lost after the statement may have
	// been sent. A read answers 503 store_unavailable; a write answers 503
	// store_outcome_unknown, because it may already have been stored.
	storeSentUnknown
	// storeRetryable: the transaction was rolled back (a serialization failure
	// or a deadlock), so nothing was stored. 503 store_retryable with
	// Retry-After for every method.
	storeRetryable
)

// classifyStoreFailure sorts a store failure by the typed errors it wraps:
// driver error types, PostgreSQL SQLSTATEs and MySQL error numbers. It never
// reads the error's text. A failure that names none of them is storeNone.
func classifyStoreFailure(e error) storeFailure {
	// go-sql-driver returns driver.ErrBadConn only when it sent nothing.
	if errors.Is(e, driver.ErrBadConn) {
		return storeUnreachable
	}
	var connect *pgconn.ConnectError
	if errors.As(e, &connect) {
		return storeUnreachable
	}
	var pin *mysqlurl.PinError
	if errors.As(e, &pin) {
		return storeUnreachable
	}
	// A TLS refusal, by the system CA or the pinned one, is a store that cannot
	// be used. It is matched before the network errors because a handshake
	// failure is also a net.Error.
	var unknownAuthority x509.UnknownAuthorityError
	var invalidCert x509.CertificateInvalidError
	var hostname x509.HostnameError
	var verifyErr *tls.CertificateVerificationError
	if errors.As(e, &unknownAuthority) || errors.As(e, &invalidCert) || errors.As(e, &hostname) || errors.As(e, &verifyErr) {
		return storeUnreachable
	}
	var dial *net.OpError
	if errors.As(e, &dial) && dial.Op == "dial" {
		return storeUnreachable
	}
	var pg *pgconn.PgError
	if errors.As(e, &pg) {
		switch {
		case pg.Code == "08001" || pg.Code == "08004":
			return storeUnreachable
		case strings.HasPrefix(pg.Code, "08") || pg.Code == "57P01" || pg.Code == "57P02" || pg.Code == "57P03":
			return storeSentUnknown
		case pg.Code == "40001" || pg.Code == "40P01":
			return storeRetryable
		}
	}
	var my *mysql.MySQLError
	if errors.As(e, &my) {
		switch {
		case mysqlUnreachableErrors[my.Number]:
			return storeUnreachable
		case mysqlSentUnknownErrors[my.Number]:
			return storeSentUnknown
		case my.Number == 1205 || my.Number == 1213:
			return storeRetryable
		}
	}
	if errors.Is(e, mysql.ErrInvalidConn) || errors.Is(e, sql.ErrConnDone) {
		return storeSentUnknown
	}
	// Any other network failure that is not a dial lost the connection after
	// the statement may have been sent. A context deadline or cancellation also
	// implements net.Error, but it is not a lost connection: it stays a 500.
	var netErr net.Error
	if errors.As(e, &netErr) && !errors.Is(e, context.DeadlineExceeded) && !errors.Is(e, context.Canceled) {
		return storeSentUnknown
	}
	return storeNone
}

// storeFailureAnswer is the 503 for a classified store failure. Only a
// store_retryable answer is Retryable.
func storeFailureAnswer(r *http.Request, outcome storeFailure) ErrorAnswer {
	switch {
	case outcome == storeRetryable:
		answer := internalAnswer(http.StatusServiceUnavailable, "store_retryable")
		answer.Retryable = true
		return answer
	case outcome == storeSentUnknown && isWriteRequest(r):
		return internalAnswer(http.StatusServiceUnavailable, "store_outcome_unknown")
	}
	return internalAnswer(http.StatusServiceUnavailable, "store_unavailable")
}

// isWriteRequest reports whether the request may change stored data: every
// method except GET, HEAD and OPTIONS.
func isWriteRequest(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}

// isInternal reports whether e is a failure of the server's dependencies
// rather than of the request. Postgres data exceptions (class 22) and
// integrity violations (class 23) are caused by the request's values, so
// they stay client errors; the MySQL equivalents are in mysqlClientErrors.
// A store failure is internal too (see classifyStoreFailure).
func isInternal(e error) bool {
	if classifyStoreFailure(e) != storeNone {
		return true
	}
	var pg *pgconn.PgError
	if errors.As(e, &pg) {
		class := pg.Code[:min(2, len(pg.Code))]
		return class != "22" && class != "23"
	}
	var my *mysql.MySQLError
	if errors.As(e, &my) {
		return !mysqlClientErrors[my.Number]
	}
	return pgconn.Timeout(e) ||
		errors.Is(e, context.DeadlineExceeded) ||
		errors.Is(e, context.Canceled) ||
		errors.Is(e, pgx.ErrTxClosed)
}
