export type RecordState =
  | "open"
  | "overdue"
  | "uncleaned"
  | "answered"
  | "default_applied"
  | "withdrawn"
  | "superseded"
  | "unrecorded"
  | "unknown";
export type SubmitResult =
  | "answered"
  | "conflict"
  | "stale_revision"
  | "pending_confirmation"
  | "expired"
  | "superseded"
  | "unknown";
export type ScreenState =
  | "loading"
  | "editing"
  | "confirming"
  | "sending"
  | "unconfirmed"
  | "send_failed"
  | "read_failed"
  | "partial";
export type Tab = "open" | "overdue" | "answered" | "cleanup";
export type DecisionRecord = {
  id: number;
  source: string;
  source_ref: string;
  task_id: number | null;
  lane: string;
  question: string;
  question_ko?: string;
  question_ko_stale?: boolean;
  due_at: string | null;
  overdue: boolean;
  status: string;
  request_state: string;
  request_id: string;
  revision: number;
  created_at: string;
  answered_at: string | null;
  superseded_by: string;
  superseded_record_id?: number | null;
  answer: string;
};
// OptionAttachment is one picture, video or sound shown with an option: the stored
// content address and caption, plus the MIME type and original name the
// server reads from the attachments table so the page can render it in place.
export type OptionAttachment = {
  sha256: string;
  caption?: string;
  mime?: string;
  original_name?: string;
  size_bytes?: number;
};
export type Option = {
  key: string;
  label: string;
  recommended?: boolean;
  attachments?: OptionAttachment[];
};
export type Resolution = {
  kind: string;
  option?: string;
  text?: string;
  receipt?: string;
};
// PointerLink is one task, document or attachment a pointer line names. A
// named target that is not there has `missing` and no `url`.
export type PointerLink = {
  kind: "task" | "document" | "attachment";
  ref: string;
  url?: string;
  missing?: boolean;
  title?: string;
  title_ko?: string;
  title_ko_stale?: boolean;
  state?: string;
  mime?: string;
  size_bytes?: number;
};
/** One line the request points at: its document, or one of its refs. */
export type Pointer = { text: string; links: PointerLink[] };
export type Request = {
  id: string;
  revision: number;
  state: string;
  question: string;
  reason?: string;
  recommendation_reason?: string;
  unverified?: string[];
  one_fix?: string;
  grounds?: string[];
  question_ko?: string;
  question_ko_stale?: boolean;
  options: Option[];
  options_ko?: Option[];
  options_ko_stale?: boolean;
  allow_free: boolean;
  default_action: string;
  default_option?: string;
  default_trigger?: string;
  due_at?: string;
  doc?: string;
  refs?: string[];
  pointers?: Pointer[];
  superseded_by?: string;
  human_only: boolean;
  answer_policy: string;
  resolution?: Resolution;
};
export type Attempt = {
  id: number;
  channel: string;
  provenance: string;
  actor: string;
  result: string;
  revision_request_id: string;
  question_revision: number;
  received_at: string;
};
export type Detail = {
  generated_at: string;
  record: DecisionRecord;
  task: {
    id: number;
    title: string;
    title_ko?: string;
    title_ko_stale?: boolean;
    state: string;
    lane: string;
    project?: string | null;
  } | null;
  request: Request | null;
  history: Request[];
  attempts: Attempt[];
  answerable: boolean;
  disabled_reason: string;
};
export type DecisionListData = {
  generated_at: string;
  tab: Tab;
  counts: { open: number; overdue: number };
  truncated: boolean;
  items: DecisionRecord[];
};
export type ResolveBody = {
  request_id: string;
  option: string;
  text: string;
  event_key: string;
};
