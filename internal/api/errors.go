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
	{store.ErrDotsRequestInvalid, http.StatusBadRequest, "invalid_context", true},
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
	{store.ErrOrderNotFound, http.StatusNotFound, "not_found", false},
	{store.ErrOrderInvalid, http.StatusBadRequest, "order_invalid", true},
}

// appErr writes the response for an error returned by the store or a
// service. Sentinels go through errorRules. An infrastructure failure (the
// database or network, not the request) is logged and answered 500
// internal_error. Anything else is a rejected request: 400 invalid_context.
func appErr(w http.ResponseWriter, r *http.Request, e error) {
	// These codes are the error's own text: fixed strings or store-built
	// validator messages, never echoed input.
	if errors.Is(e, attachments.ErrMIME) || errors.Is(e, attachments.ErrExtension) || errors.Is(e, store.ErrInvalidDecisionRequest) {
		writeError(w, http.StatusBadRequest, e.Error())
		return
	}
	var repConflict *store.BenchRepConflictError
	if errors.As(e, &repConflict) {
		jsonOut(w, http.StatusConflict, map[string]any{"error": "bench_rep_conflict", "conflicts": repConflict.Conflicts})
		return
	}
	var outcomeConflict *store.BenchRepOutcomeConflictError
	if errors.As(e, &outcomeConflict) {
		jsonOut(w, http.StatusConflict, map[string]any{"error": "bench_rep_outcome_conflict", "field": outcomeConflict.Field})
		return
	}
	var similar *store.SimilarTasksError
	if errors.As(e, &similar) {
		jsonOut(w, http.StatusConflict, map[string]any{"error": "similar_tasks", "similar_tasks": similar.Tasks})
		return
	}
	// The 409 names the record's current owner, so a stale writer can see who
	// holds the job (hk 5276).
	var ownerMismatch *store.JobOwnerMismatchError
	if errors.As(e, &ownerMismatch) {
		jsonOut(w, http.StatusConflict, map[string]any{"error": "job_owner_mismatch", "owner_node": ownerMismatch.Owner.Node, "owner_epoch": ownerMismatch.Owner.Epoch})
		return
	}
	for _, rule := range errorRules {
		if !errors.Is(e, rule.err) {
			continue
		}
		body := map[string]string{"error": rule.code}
		if rule.reason {
			if reason, ok := strings.CutPrefix(e.Error(), rule.err.Error()+": "); ok && reason != "" {
				body["reason"] = reason
			}
		}
		jsonOut(w, rule.status, body)
		return
	}
	if p, ok := guard.SecretPattern(e); ok {
		jsonOut(w, http.StatusBadRequest, map[string]string{"error": "secret_like_content", "pattern": p})
		return
	}
	if isStoreUnavailable(e) {
		writeInternalStatus(w, r, http.StatusServiceUnavailable, "store_unavailable", e)
		return
	}
	if isInternal(e) {
		writeInternal(w, r, "internal_error", e)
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
// 1452, 3819, 4025 (mapDriverError's unique, foreign-key and check sentinels)
// and 1205, 1213 (its serialization and deadlock sentinels). Every other
// MySQLError not in mysqlUnavailableErrors is a 500 internal_error.
var mysqlClientErrors = map[uint16]bool{
	1048: true, // ER_BAD_NULL_ERROR
	1264: true, // ER_WARN_DATA_OUT_OF_RANGE
	1265: true, // ER_WARN_DATA_TRUNCATED
	1292: true, // ER_TRUNCATED_WRONG_VALUE
	1366: true, // ER_TRUNCATED_WRONG_VALUE_FOR_FIELD
	1406: true, // ER_DATA_TOO_LONG
	1690: true, // ER_DATA_OUT_OF_RANGE
	3140: true, // ER_INVALID_JSON_TEXT
	1062: true, // ER_DUP_ENTRY (unique sentinel)
	1451: true, // ER_ROW_IS_REFERENCED_2 (foreign-key sentinel)
	1452: true, // ER_NO_REFERENCED_ROW_2 (foreign-key sentinel)
	3819: true, // ER_CHECK_CONSTRAINT_VIOLATED (check sentinel)
	4025: true, // ER_CONSTRAINT_FAILED (check sentinel)
	1205: true, // ER_LOCK_WAIT_TIMEOUT (serialization sentinel)
	1213: true, // ER_LOCK_DEADLOCK (deadlock sentinel)
}

// mysqlUnavailableErrors are the MySQL errors that mean the server cannot be
// used at all: too many connections, a refused or unknown login, a shutdown,
// a database or host the server will not serve, a resource or connection
// limit, a lost or refused connection, and the client-side connection errors.
var mysqlUnavailableErrors = map[uint16]bool{
	1040: true, // ER_CON_COUNT_ERROR
	1044: true, // ER_DBACCESS_DENIED_ERROR
	1045: true, // ER_ACCESS_DENIED_ERROR
	1049: true, // ER_BAD_DB_ERROR
	1053: true, // ER_SERVER_SHUTDOWN
	1129: true, // ER_HOST_IS_BLOCKED
	1130: true, // ER_HOST_NOT_PRIVILEGED
	1203: true, // ER_TOO_MANY_USER_CONNECTIONS
	1226: true, // ER_USER_LIMIT_REACHED
	1927: true, // ER_CONNECTION_KILLED
	3159: true, // ER_SECURE_TRANSPORT_REQUIRED
	4031: true, // ER_CLIENT_INTERACTION_TIMEOUT
	2002: true, // CR_CONNECTION_ERROR
	2003: true, // CR_CONN_HOST_ERROR
	2006: true, // CR_SERVER_GONE_ERROR
	2013: true, // CR_SERVER_LOST
}

// isStoreUnavailable reports whether e says the store cannot be reached or
// used, so the request is fine and the answer is 503 store_unavailable. It
// covers a TLS refusal (the system CA or the pinned CA, by the typed errors
// and mysqlurl.PinError), a dropped or refused connection, a dial failure,
// PostgreSQL connection-class errors, and the MySQL numbers in
// mysqlUnavailableErrors. It matches types and numbers only, never text.
func isStoreUnavailable(e error) bool {
	if errors.Is(e, driver.ErrBadConn) || errors.Is(e, mysql.ErrInvalidConn) || errors.Is(e, sql.ErrConnDone) {
		return true
	}
	var connect *pgconn.ConnectError
	if errors.As(e, &connect) {
		return true
	}
	var pg *pgconn.PgError
	if errors.As(e, &pg) && pgUnavailable(pg.Code) {
		return true
	}
	var pin *mysqlurl.PinError
	if errors.As(e, &pin) {
		return true
	}
	var unknownAuthority x509.UnknownAuthorityError
	var invalidCert x509.CertificateInvalidError
	var hostname x509.HostnameError
	var verifyErr *tls.CertificateVerificationError
	if errors.As(e, &unknownAuthority) || errors.As(e, &invalidCert) || errors.As(e, &hostname) || errors.As(e, &verifyErr) {
		return true
	}
	var my *mysql.MySQLError
	if errors.As(e, &my) && mysqlUnavailableErrors[my.Number] {
		return true
	}
	var dial *net.OpError
	return errors.As(e, &dial) && dial.Op == "dial"
}

// pgUnavailable reports whether a PostgreSQL SQLSTATE means the server is
// down or refusing connections: class 08 (connection exception) and the
// shutdown and cannot-connect codes of class 57.
func pgUnavailable(code string) bool {
	return strings.HasPrefix(code, "08") || code == "57P01" || code == "57P02" || code == "57P03"
}

// isInternal reports whether e is a failure of the server's dependencies
// rather than of the request. Postgres data exceptions (class 22) and
// integrity violations (class 23) are caused by the request's values, so
// they stay client errors; the MySQL equivalents are in mysqlClientErrors.
// A store-unavailable failure is internal too (see isStoreUnavailable).
func isInternal(e error) bool {
	if isStoreUnavailable(e) {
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
	var netErr net.Error
	if errors.As(e, &netErr) {
		return true
	}
	return pgconn.Timeout(e) ||
		errors.Is(e, context.DeadlineExceeded) ||
		errors.Is(e, context.Canceled) ||
		errors.Is(e, pgx.ErrTxClosed)
}
