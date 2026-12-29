package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mgh3326/handoffkeep/internal/clip"
	"github.com/mgh3326/handoffkeep/internal/guard"
)

// JobResultMaxBytes caps the result object written with state=completed.
const JobResultMaxBytes = 64 << 10

// JobSelectionMaxBytes caps the selection object a job records.
const JobSelectionMaxBytes = 32 << 10

// jobFieldMax caps every allowlisted scalar field.
const jobFieldMax = 256

var (
	ErrJobNotFound      = errors.New("job_not_found")
	ErrJobIDTaken       = errors.New("job_id_taken")
	ErrJobStateConflict = errors.New("job_state_conflict")
	// ErrJobOwnerMismatch refuses an update whose expected_owner is not the
	// record's owner, or whose owner epoch does not move forward (hk 5276).
	ErrJobOwnerMismatch = errors.New("job_owner_mismatch")
)

// JobOwner is the job's fence: the node that may write it and the epoch of
// that grant. Epoch 0 with an empty node means no owner (unfenced).
type JobOwner struct {
	Node  string `json:"node"`
	Epoch int64  `json:"epoch"`
}

// JobOwnerMismatchError is ErrJobOwnerMismatch carrying the record's current
// owner, so the 409 can name it. errors.Is matches the sentinel.
type JobOwnerMismatchError struct {
	Owner JobOwner
}

func (e *JobOwnerMismatchError) Error() string { return ErrJobOwnerMismatch.Error() }
func (e *JobOwnerMismatchError) Unwrap() error { return ErrJobOwnerMismatch }

// jobIDRE is runtug's validID alphabet: <task>-<role>-<suffix> and
// mergewake's mwr-<pr>-<sha7>-p<n>-<unix> both fit it.
var jobIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// hostIDRE is the fleet host id alphabet: the node's HUB_MACHINE_ID.
var hostIDRE = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

// ValidHostID reports whether host is a fleet host id. Every package that
// accepts a host or machine id checks it here.
func ValidHostID(host string) bool { return hostIDRE.MatchString(host) }

var jobStates = map[string]bool{
	"claimed": true, "spawned": true, "completed": true, "escalated": true, "lost": true,
}

// jobTerminal names the states a record can never leave.
var jobTerminal = map[string]bool{"completed": true, "escalated": true, "lost": true}

// jobRank orders the state machine: claimed -> spawned -> a terminal state.
// A move is legal when it does not go down in rank; a terminal record is
// never rewritten, not even to itself.
var jobRank = map[string]int{"claimed": 0, "spawned": 1, "completed": 2, "escalated": 2, "lost": 2}

// ValidJobID reports whether id is a legal job id (runtug's validID, minus
// the "." and ".." corner cases the length range already excludes).
var jobRemoteNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

func ValidJobID(id string) bool { return jobIDRE.MatchString(id) }

// ValidJobHost reports whether host is a legal fleet host id.
func ValidJobHost(host string) bool { return ValidHostID(host) }

// Job is the cross-host job record. Only allowlisted metadata is stored —
// never brief text, command lines, pane output or absolute local paths.
type Job struct {
	JobID      string          `json:"job_id"`
	TaskID     *int64          `json:"task_id"`
	Host       string          `json:"host"`
	State      string          `json:"state"`
	Role       string          `json:"role,omitempty"`
	Label      string          `json:"label,omitempty"`
	Family     string          `json:"family,omitempty"`
	Profile    string          `json:"profile,omitempty"`
	Model      string          `json:"model,omitempty"`
	Harness    *string         `json:"harness,omitempty"`
	Effort     *string         `json:"effort,omitempty"`
	Pool       string          `json:"pool,omitempty"`
	OwnerLane  string          `json:"owner_lane,omitempty"`
	ParentLane string          `json:"parent_lane,omitempty"`
	ParentJob  string          `json:"parent_job,omitempty"`
	PaneID     string          `json:"pane_id,omitempty"`
	Worktree   *JobWorktree    `json:"worktree,omitempty"`
	ReportDoc  string          `json:"report_doc,omitempty"`
	Result     json.RawMessage `json:"result,omitempty"`
	// Selection is panewire's record of why it chose this model and host. The
	// shape is panewire's; the store keeps unknown keys (see jobexplain.go for
	// the keys hk renders).
	Selection         json.RawMessage `json:"selection,omitempty"`
	Usage             *JobUsage       `json:"usage,omitempty"`
	CreatedBy         string          `json:"created_by"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
	ClaimedAt         *time.Time      `json:"claimed_at,omitempty"`
	SpawnedAt         *time.Time      `json:"spawned_at,omitempty"`
	SpawnedReceivedAt *time.Time      `json:"spawned_received_at,omitempty"`
	ReadyAt           *time.Time      `json:"ready_at,omitempty"`
	ReadyReceivedAt   *time.Time      `json:"ready_received_at,omitempty"`
	EndedAt           *time.Time      `json:"ended_at,omitempty"`
	EndedReceivedAt   *time.Time      `json:"ended_received_at,omitempty"`
	ReportSHA256      *string         `json:"report_sha256,omitempty"`
	ReportVersion     *int            `json:"report_version,omitempty"`
	Skills            []JobSkill      `json:"skills"`
	SkillsSupported   *bool           `json:"skills_supported,omitempty"`
	EndReason         *string         `json:"end_reason,omitempty"`
	DiffStat          *JobDiffStat    `json:"diff_stat,omitempty"`
	Summary           *JobSummary     `json:"summary,omitempty"`
	// OwnerNode and OwnerEpoch are the fence (hk 5276). Always present on a
	// read: "" and 0 mean no owner.
	OwnerNode  string `json:"owner_node"`
	OwnerEpoch int64  `json:"owner_epoch"`
}

type JobSkill struct {
	Name          string `json:"name"`
	Source        string `json:"source"`
	VersionOrHash string `json:"version_or_hash"`
	Calls         int64  `json:"calls"`
}
type JobDiffStat struct {
	Files      int `json:"files"`
	Insertions int `json:"insertions"`
	Deletions  int `json:"deletions"`
}
type JobSummary struct {
	Text   string `json:"text"`
	Source string `json:"source"`
}

// JobUsage is the token usage a job's harness session recorded. A nil count
// is unknown, never zero. Source names the harness record it was read from;
// RecordedAt is set by the store on every write and ignored on input.
type JobUsage struct {
	InputTokens      *int64     `json:"input_tokens"`
	OutputTokens     *int64     `json:"output_tokens"`
	ReasoningTokens  *int64     `json:"reasoning_tokens"`
	CacheReadTokens  *int64     `json:"cache_read_tokens"`
	CacheWriteTokens *int64     `json:"cache_write_tokens"`
	Source           string     `json:"source,omitempty"`
	RecordedAt       *time.Time `json:"recorded_at,omitempty"`
}

// jobUsageSourceMax bounds JobUsage.Source.
const jobUsageSourceMax = 64

func checkJobUsage(u *JobUsage) error {
	for _, n := range []*int64{u.InputTokens, u.OutputTokens, u.ReasoningTokens, u.CacheReadTokens, u.CacheWriteTokens} {
		if n != nil && *n < 0 {
			return errors.New("invalid job usage: token counts must be >= 0")
		}
	}
	if len(u.Source) > jobUsageSourceMax {
		return errors.New("invalid job usage source")
	}
	return checkJobField(u.Source)
}

// JobWorktree records where a job runs: the remote, the checked out branch
// (null on a detached worktree) and the head commit.
type JobWorktree struct {
	Origin string  `json:"origin"`
	Branch *string `json:"branch"`
	Head   string  `json:"head"`
}

// JobUpdate is one PUT body: the fields present are merged over the record.
// Pointer fields distinguish "absent" from an explicit value.
type JobUpdate struct {
	State      *string         `json:"state"`
	Role       *string         `json:"role"`
	Label      *string         `json:"label"`
	Family     *string         `json:"family"`
	Profile    *string         `json:"profile"`
	Model      *string         `json:"model"`
	Harness    *string         `json:"harness"`
	Effort     *string         `json:"effort"`
	Pool       *string         `json:"pool"`
	OwnerLane  *string         `json:"owner_lane"`
	ParentLane *string         `json:"parent_lane"`
	ParentJob  *string         `json:"parent_job"`
	PaneID     *string         `json:"pane_id"`
	Worktree   *JobWorktree    `json:"worktree"`
	ReportDoc  *string         `json:"report_doc"`
	Result     json.RawMessage `json:"result"`
	// Selection replaces the stored selection as a whole.
	Selection json.RawMessage `json:"selection"`
	// Usage replaces the stored usage as a whole. It can be written after termination.
	Usage           *JobUsage    `json:"usage"`
	At              *time.Time   `json:"at"`
	ReadyAt         *time.Time   `json:"ready_at"`
	ReportSHA256    *string      `json:"report_sha256"`
	ReportVersion   *int         `json:"report_version"`
	Skills          *[]JobSkill  `json:"skills"`
	SkillsSupported *bool        `json:"skills_supported"`
	EndReason       *string      `json:"end_reason"`
	DiffStat        *JobDiffStat `json:"diff_stat"`
	// Owner sets the fence to {node, epoch}; its epoch must be greater than the
	// stored one. ExpectedOwner conditions the whole update: when present it
	// must equal the stored owner, else nothing is applied (hk 5276). Both in
	// one update is the atomic transfer. Without ExpectedOwner the update is
	// unfenced, as before.
	Owner         *JobOwner `json:"owner"`
	ExpectedOwner *JobOwner `json:"expected_owner"`
}

// terminalOnly reports an update a terminal record accepts: the late-write
// set (usage, skills and the once-only report pair), or an owner-only
// transfer (hk 5303). A transfer must carry expected_owner, so the fence
// holds; an owner write combined with any other field is refused. The
// terminal record's state, result and every other field stay immutable.
func (u JobUpdate) terminalOnly() bool {
	if u.Owner != nil {
		return u.ExpectedOwner != nil && !u.lateWrite() && u.noOtherWrite()
	}
	return u.lateWrite() && u.noOtherWrite()
}

// OwnerPairOnly reports an update that sets nothing but the owner fence, and
// sets both halves of it: owner and expected_owner. It is the only write a
// job-owner grant may make on a host the client holds no host grant for (hk
// 7169). expected_owner is required so the grant is a compare-and-swap: an
// owner alone would write the fence with no condition on the stored owner.
// The fence rules still apply to it in UpdateJob.
func (u JobUpdate) OwnerPairOnly() bool {
	return u.Owner != nil && u.ExpectedOwner != nil && !u.lateWrite() && u.noOtherWrite()
}

// lateWrite reports a write from the terminal late-write set.
func (u JobUpdate) lateWrite() bool {
	return u.Usage != nil || u.Skills != nil || u.SkillsSupported != nil || u.ReportDoc != nil || u.ReportSHA256 != nil
}

// noOtherWrite reports that no field outside the late-write set and the
// owner pair is set. ExpectedOwner is a condition, not a write.
func (u JobUpdate) noOtherWrite() bool {
	return u.State == nil && u.Role == nil && u.Label == nil && u.Family == nil && u.Profile == nil && u.Model == nil && u.Harness == nil && u.Effort == nil && u.Pool == nil && u.OwnerLane == nil && u.ParentLane == nil && u.ParentJob == nil && u.PaneID == nil && u.Worktree == nil && u.Result == nil && u.Selection == nil && u.At == nil && u.ReadyAt == nil && u.ReportVersion == nil && u.EndReason == nil && u.DiffStat == nil
}

// checkJobOwner validates one owner pair. An owner that is set needs a node;
// a negative epoch is refused for either side.
func checkJobOwner(o *JobOwner, setting bool) error {
	if o.Epoch < 0 {
		return errors.New("invalid job owner epoch")
	}
	if err := checkJobField(o.Node); err != nil {
		return err
	}
	if setting && o.Node == "" {
		return errors.New("invalid job owner")
	}
	return nil
}

func validJobField(s string) bool { return len(s) <= jobFieldMax && !stringContainsNUL(s) }

func stringContainsNUL(s string) bool { return strings.ContainsRune(s, 0) }

// checkJobField scans one stored free-text field like a text attachment:
// secret-shaped content (a credential in a remote, a token pasted into a
// label) is refused before it becomes fleet-readable.
func checkJobField(s string) error {
	if !validJobField(s) {
		return errors.New("invalid job field")
	}
	return guard.Reject(s)
}

// checkJobWorktree rejects remote forms that smuggle data the record must
// not hold: a URL userinfo (user:token@host) and an absolute local path.
// An ssh remote (git@host:repo) carries no credential and stays legal.
func checkJobWorktree(w *JobWorktree) error {
	for _, s := range []string{w.Origin, w.Head} {
		if err := checkJobField(s); err != nil {
			return err
		}
	}
	if w.Branch != nil {
		if err := checkJobField(*w.Branch); err != nil {
			return err
		}
	}
	if w.Origin == "" || w.Head == "" {
		return errors.New("invalid worktree")
	}
	return checkJobOrigin(w.Origin)
}

// checkJobOrigin admits only remote forms that cannot carry a credential or
// a local path: an http(s)/ssh/git URL (any scheme casing) with no userinfo,
// or the scp-style ssh form whose user is exactly "git".
func checkJobOrigin(o string) error {
	if i := strings.Index(o, "://"); i >= 0 {
		u, err := url.Parse(o)
		if err != nil || u.Host == "" {
			return errors.New("worktree origin must be a remote URL")
		}
		switch strings.ToLower(u.Scheme) {
		case "http", "https", "ssh", "git":
		default:
			return errors.New("worktree origin must be a remote, not a local path")
		}
		if u.User != nil {
			return errors.New("worktree origin must not embed credentials")
		}
		return nil
	}
	if jobRemoteNameRE.MatchString(o) {
		// A bare remote name ("origin") names no host, path or credential.
		return nil
	}
	host, path, ok := strings.Cut(o, ":")
	// A credential can hide in any part of a scheme-less origin
	// (user:secret@host:path), so the only '@' allowed is git@ on the host.
	if strings.Contains(path, "@") {
		return errors.New("worktree origin must not embed credentials")
	}
	if !ok || path == "" || strings.ContainsAny(host, "/\\") || strings.HasPrefix(path, "/") || strings.HasPrefix(path, "\\") {
		return errors.New("worktree origin must be a remote, not a local path")
	}
	if user, h, hasUser := strings.Cut(host, "@"); hasUser && (user != "git" || h == "") {
		return errors.New("worktree origin must not embed credentials")
	}
	return nil
}

// checkJobResult scans a decoded result value: every map key and string
// value is checked for NUL (Postgres refuses it in jsonb) and scanned like
// a text attachment. Decoding first means a \\uXXXX escape cannot hide a
// secret-shaped string from the scan.
func checkJobResult(v any) error {
	switch x := v.(type) {
	case string:
		if stringContainsNUL(x) {
			return errors.New("job result contains NUL")
		}
		// encoding/json turns an unpaired surrogate escape into U+FFFD;
		// Postgres refuses the escape in jsonb, so it is a 400, not a 500.
		if strings.ContainsRune(x, '\uFFFD') {
			return errors.New("job result contains an invalid unicode escape")
		}
		return guard.Reject(x)
	case []any:
		for _, e := range x {
			if err := checkJobResult(e); err != nil {
				return err
			}
		}
	case map[string]any:
		for k, e := range x {
			if stringContainsNUL(k) {
				return errors.New("job result contains NUL")
			}
			if strings.ContainsRune(k, '\uFFFD') {
				return errors.New("job result contains an invalid unicode escape")
			}
			if err := guard.Reject(k); err != nil {
				return err
			}
			if err := checkJobResult(e); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkJobSelection requires a size-capped JSON object and scans it like a
// result. Keys are not allowlisted: panewire owns the shape.
func checkJobSelection(raw json.RawMessage) error {
	if len(raw) > JobSelectionMaxBytes {
		return errors.New("job selection too large")
	}
	var obj any
	de := json.NewDecoder(strings.NewReader(string(raw)))
	de.UseNumber()
	if !json.Valid(raw) || de.Decode(&obj) != nil {
		return errors.New("job selection must be a JSON object")
	}
	if _, isObj := obj.(map[string]any); !isObj {
		return errors.New("job selection must be a JSON object")
	}
	return checkJobResult(obj)
}

// checkJobUpdate validates an update before it reaches the row. Result is
// checked here because it is request-shaped: object type, size and content.
func checkJobUpdate(u JobUpdate) error {
	if u.State != nil && !jobStates[*u.State] {
		return fmt.Errorf("invalid job state")
	}
	for _, f := range []*string{
		u.Role, u.Label, u.Family, u.Profile, u.Model, u.Harness, u.Effort, u.Pool, u.EndReason,
		u.OwnerLane, u.ParentLane, u.PaneID, u.ReportDoc,
	} {
		if f != nil {
			if err := checkJobField(*f); err != nil {
				return err
			}
		}
	}
	if u.At != nil && u.State == nil {
		return errors.New("at requires state")
	}
	now := time.Now().UTC()
	for _, t := range []*time.Time{u.At, u.ReadyAt} {
		if t != nil && t.After(now.Add(time.Hour)) {
			return errors.New("time is in the future")
		}
	}
	if u.EndReason != nil && len(*u.EndReason) > 128 {
		return errors.New("end reason too long")
	}
	if u.DiffStat != nil && (u.DiffStat.Files < 0 || u.DiffStat.Insertions < 0 || u.DiffStat.Deletions < 0 || u.DiffStat.Files > 2147483647 || u.DiffStat.Insertions > 2147483647 || u.DiffStat.Deletions > 2147483647) {
		return errors.New("invalid diff stat")
	}
	if u.ReportSHA256 != nil && !ValidSHA256(*u.ReportSHA256) {
		return errors.New("invalid report hash")
	}
	if u.ReportVersion != nil && (*u.ReportVersion < 1 || *u.ReportVersion > 2147483647) {
		return errors.New("invalid report version")
	}
	if u.Skills != nil {
		if len(*u.Skills) > 100 {
			return errors.New("too many skills")
		}
		seen := map[[2]string]bool{}
		for _, skill := range *u.Skills {
			if len(skill.Name) < 1 || len(skill.Name) > 128 || len(skill.Source) < 1 || len(skill.Source) > 64 || len(skill.VersionOrHash) > 128 || skill.Calls < 0 {
				return errors.New("invalid skill")
			}
			for _, f := range []string{skill.Name, skill.Source, skill.VersionOrHash} {
				if err := checkJobField(f); err != nil {
					return err
				}
			}
			key := [2]string{skill.Name, skill.Source}
			if seen[key] {
				return errors.New("duplicate skill")
			}
			seen[key] = true
		}
	}
	if u.Owner != nil {
		if err := checkJobOwner(u.Owner, true); err != nil {
			return err
		}
	}
	if u.ExpectedOwner != nil {
		if err := checkJobOwner(u.ExpectedOwner, false); err != nil {
			return err
		}
	}
	if u.ParentJob != nil && *u.ParentJob != "" {
		if !ValidJobID(*u.ParentJob) {
			return fmt.Errorf("invalid parent_job")
		}
		if err := guard.Reject(*u.ParentJob); err != nil {
			return err
		}
	}
	if u.Worktree != nil {
		if err := checkJobWorktree(u.Worktree); err != nil {
			return err
		}
	}
	if u.Usage != nil {
		if err := checkJobUsage(u.Usage); err != nil {
			return err
		}
	}
	if len(u.Selection) > 0 {
		if err := checkJobSelection(u.Selection); err != nil {
			return err
		}
	}
	if len(u.Result) > 0 {
		if len(u.Result) > JobResultMaxBytes {
			return fmt.Errorf("job result too large")
		}
		var obj any
		de := json.NewDecoder(strings.NewReader(string(u.Result)))
		de.UseNumber()
		if err := de.Decode(&obj); err != nil {
			return fmt.Errorf("job result must be a JSON object")
		}
		if _, isObj := obj.(map[string]any); !isObj {
			return fmt.Errorf("job result must be a JSON object")
		}
		if value, ok := obj.(map[string]any)["summary"]; ok {
			text, ok := value.(string)
			if !ok || utf8.RuneCountInString(text) < 1 || utf8.RuneCountInString(text) > 500 {
				return errors.New("invalid summary")
			}
		}
		if u.State == nil || *u.State != "completed" {
			return fmt.Errorf("job result requires state completed")
		}
		if err := checkJobResult(obj); err != nil {
			return err
		}
	}
	return nil
}

const jobColumns = `job_id,task_id,host,state,role,label,family,profile,model,pool,owner_lane,parent_lane,parent_job,pane_id,worktree,report_doc,result,created_by,created_at,updated_at,input_tokens,output_tokens,reasoning_tokens,cache_read_tokens,cache_write_tokens,usage_source,usage_recorded_at,harness,effort,claimed_at,spawned_at,spawned_received_at,ready_at,ready_received_at,ended_at,ended_received_at,report_sha256,report_version,skills,skills_supported,end_reason,diff_files,diff_insertions,diff_deletions,selection,owner_node,owner_epoch`

func scanJob(row interface{ Scan(...any) error }) (Job, error) {
	var j Job
	var worktree, result, skills, selection []byte
	var files, insertions, deletions *int
	var usage JobUsage
	var source *string
	err := row.Scan(&j.JobID, &j.TaskID, &j.Host, &j.State, &j.Role, &j.Label,
		&j.Family, &j.Profile, &j.Model, &j.Pool, &j.OwnerLane, &j.ParentLane,
		&j.ParentJob, &j.PaneID, &worktree, &j.ReportDoc, &result,
		&j.CreatedBy, &j.CreatedAt, &j.UpdatedAt,
		&usage.InputTokens, &usage.OutputTokens, &usage.ReasoningTokens,
		&usage.CacheReadTokens, &usage.CacheWriteTokens, &source, &usage.RecordedAt, &j.Harness, &j.Effort, &j.ClaimedAt, &j.SpawnedAt, &j.SpawnedReceivedAt, &j.ReadyAt, &j.ReadyReceivedAt, &j.EndedAt, &j.EndedReceivedAt, &j.ReportSHA256, &j.ReportVersion, &skills, &j.SkillsSupported, &j.EndReason, &files, &insertions, &deletions, &selection, &j.OwnerNode, &j.OwnerEpoch)
	if err != nil {
		return j, err
	}
	j.Selection = selection
	// Usage exists once it was written; the write always sets recorded_at.
	if usage.RecordedAt != nil {
		if source != nil {
			usage.Source = *source
		}
		j.Usage = &usage
	}
	var wt JobWorktree
	if ok, err := scanJSONB(worktree, &wt); err != nil {
		return j, err
	} else if ok {
		j.Worktree = &wt
	}
	j.Result = result
	if _, err := scanJSONB(skills, &j.Skills); err != nil {
		return j, err
	}
	if files != nil && insertions != nil && deletions != nil {
		j.DiffStat = &JobDiffStat{*files, *insertions, *deletions}
	}
	var obj map[string]any
	if json.Unmarshal(result, &obj) == nil {
		if text, ok := obj["summary"].(string); ok {
			j.Summary = &JobSummary{text, "worker"}
		}
	}
	if j.Summary == nil && jobTerminal[j.State] {
		reason := "no exit reason recorded"
		if j.EndReason != nil {
			reason = *j.EndReason
		}
		diff := "diff: not recorded"
		if j.DiffStat != nil {
			diff = fmt.Sprintf("diff: %d files, +%d -%d", j.DiffStat.Files, j.DiffStat.Insertions, j.DiffStat.Deletions)
		}
		j.Summary = &JobSummary{clip.Runes(fmt.Sprintf("%s: %s; %s", j.State, reason, diff), 500), "server_fallback"}
	}
	return j, nil
}

// ClaimJob inserts the claim row. An identical replay (same job_id, task_id
// and host) returns the stored row with created=false; a different claim on
// a taken id is ErrJobIDTaken.
func (s *Store) ClaimJob(ctx context.Context, j Job) (Job, bool, error) {
	if !ValidJobID(j.JobID) || !ValidJobHost(j.Host) || (j.TaskID != nil && *j.TaskID < 1) || j.CreatedBy == "" || !validJobField(j.CreatedBy) {
		return j, false, errors.New("invalid job claim")
	}
	if err := guard.Reject(j.JobID); err != nil {
		return j, false, err
	}
	j.State = "claimed"
	now := time.Now().UTC()
	if j.ClaimedAt != nil && j.ClaimedAt.After(now.Add(time.Hour)) {
		existing, found, err := s.GetJob(ctx, j.JobID)
		if err != nil {
			return j, false, err
		}
		if found {
			if !sameTaskID(existing.TaskID, j.TaskID) || existing.Host != j.Host {
				return existing, false, ErrJobIDTaken
			}
			return existing, false, nil
		}
		return j, false, errors.New("claim time is in the future")
	}
	j.CreatedAt, j.UpdatedAt = now, now
	if s.dialect == mysqlDialect {
		err := s.claimInsert(ctx, j.TaskID, func(tx transaction) error {
			_, err := tx.Exec(ctx, `INSERT INTO jobs(job_id,task_id,host,state,role,label,family,profile,model,pool,owner_lane,parent_lane,parent_job,pane_id,worktree,report_doc,result,created_by,created_at,updated_at,claimed_at) VALUES(?,?,?, 'claimed','','','','','','','','','','',NULL,'',NULL,?,?,?,?)`, j.JobID, j.TaskID, j.Host, j.CreatedBy, now, now, j.ClaimedAt)
			return err
		})
		if err == nil {
			stored, found, e := s.GetJob(ctx, j.JobID)
			return stored, found, e
		}
		if !errors.Is(err, errUniqueViolation) {
			return j, false, err
		}
		existing, found, err := s.GetJob(ctx, j.JobID)
		if err != nil {
			return j, false, err
		}
		if !found {
			return j, false, errors.New("job claim raced")
		}
		if !sameTaskID(existing.TaskID, j.TaskID) || existing.Host != j.Host {
			return existing, false, ErrJobIDTaken
		}
		return existing, false, nil
	}
	var stored Job
	err := s.claimInsert(ctx, j.TaskID, func(tx transaction) (err error) {
		stored, err = scanJob(tx.QueryRow(ctx,
			`INSERT INTO jobs(job_id,task_id,host,state,role,label,family,profile,model,pool,owner_lane,parent_lane,parent_job,pane_id,worktree,report_doc,result,created_by,created_at,updated_at,claimed_at) VALUES($1,$2,$3,'claimed','','','','','','','','','','',NULL,'',NULL,$4,$5,$5,$6)
		 ON CONFLICT (job_id) DO NOTHING RETURNING `+jobColumns,
			j.JobID, j.TaskID, j.Host, j.CreatedBy, now, j.ClaimedAt))
		return err
	})
	if err == nil {
		return stored, true, nil
	}
	if !errors.Is(err, ErrNoRows) {
		return j, false, err
	}
	existing, found, err := s.GetJob(ctx, j.JobID)
	if err != nil {
		return j, false, err
	}
	if !found {
		return j, false, errors.New("job claim raced")
	}
	if !sameTaskID(existing.TaskID, j.TaskID) || existing.Host != j.Host {
		return existing, false, ErrJobIDTaken
	}
	return existing, false, nil
}

// claimInsert runs a claim's insert in its own transaction. A claim that binds
// a task takes the task-mutation lock first (lockorder.go): jobs has no foreign
// key to tasks, so this is what keeps a claim from landing between the server's
// check for a live job and its close of the task (task_close.go).
func (s *Store) claimInsert(ctx context.Context, taskID *int64, insert func(transaction) error) error {
	return s.retryTx(ctx, func() error {
		tx, release, err := s.begin(ctx)
		if err != nil {
			return err
		}
		defer release()
		defer tx.Rollback(ctx)
		if taskID != nil {
			if err := s.lockTx(ctx, tx, flowTaskMutationLockID); err != nil {
				return err
			}
		}
		if err := insert(tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
}

func sameTaskID(a, b *int64) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

// GetJob returns one job record by id.
func (s *Store) GetJob(ctx context.Context, id string) (Job, bool, error) {
	j, err := scanJob(s.db().QueryRow(ctx, s.q(`SELECT `+jobColumns+` FROM jobs WHERE job_id=$1`, `SELECT `+jobColumns+` FROM jobs WHERE job_id=?`), id))
	if errors.Is(err, ErrNoRows) {
		return j, false, nil
	}
	if err != nil {
		return j, false, err
	}
	return j, true, nil
}

// ListJobsByTask returns every job claimed for a task, oldest claim first.
func (s *Store) ListJobsByTask(ctx context.Context, taskID int64, limit int) ([]Job, error) {
	out := []Job{}
	rows, err := s.db().Query(ctx, s.q(`SELECT `+jobColumns+` FROM jobs WHERE task_id=$1 ORDER BY created_at ASC, job_id ASC LIMIT $2`, `SELECT `+jobColumns+` FROM jobs WHERE task_id=? ORDER BY created_at ASC, job_id ASC LIMIT ?`), taskID, limit)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return out, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// UpdateJob merges the allowlisted fields of u over the record. States only
// move forward, a terminal record accepts only the late-write set (usage,
// skills and the once-only report pair, or a fenced owner-only transfer), and
// result is write-once together with state=completed — violations are
// ErrJobStateConflict.
func (s *Store) UpdateJob(ctx context.Context, id string, u JobUpdate) (Job, error) {
	var out Job
	err := s.retryTx(ctx, func() error {
		var err error
		out, err = s.updateJobOnce(ctx, id, u)
		return err
	})
	return out, err
}

// updateJobOnce is one attempt of UpdateJob's transaction.
func (s *Store) updateJobOnce(ctx context.Context, id string, u JobUpdate) (Job, error) {
	var j Job
	if !ValidJobID(id) {
		return j, errors.New("invalid job id")
	}
	if err := checkJobUpdate(u); err != nil {
		return j, err
	}
	tx, release, err := s.begin(ctx)
	if err != nil {
		return j, err
	}
	defer release()
	defer tx.Rollback(ctx)
	// A new role (applyJobRoleTx) locks the job's task row below: the
	// task-mutation lock comes first, before the job row (lock order,
	// lockorder.go).
	if err = s.lockTx(ctx, tx, flowTaskMutationLockID); err != nil {
		return j, err
	}
	j, err = scanJob(tx.QueryRow(ctx, sqlFor(tx, `SELECT `+jobColumns+` FROM jobs WHERE job_id=$1 FOR UPDATE`, `SELECT `+jobColumns+` FROM jobs WHERE job_id=? FOR UPDATE`), id))
	if errors.Is(err, ErrNoRows) {
		return j, ErrJobNotFound
	}
	if err != nil {
		return j, err
	}
	// The fence is checked under the row lock, before any state rule, so a
	// stale owner is told who owns the job even when the record is terminal.
	// A refused fence applies none of the update.
	if u.ExpectedOwner != nil && (j.OwnerNode != u.ExpectedOwner.Node || j.OwnerEpoch != u.ExpectedOwner.Epoch) {
		return j, &JobOwnerMismatchError{Owner: JobOwner{Node: j.OwnerNode, Epoch: j.OwnerEpoch}}
	}
	// A reassign must move the epoch forward, so an old grant cannot be
	// replayed over a newer one.
	if u.Owner != nil && u.Owner.Epoch <= j.OwnerEpoch {
		return j, &JobOwnerMismatchError{Owner: JobOwner{Node: j.OwnerNode, Epoch: j.OwnerEpoch}}
	}
	if jobTerminal[j.State] && !u.terminalOnly() {
		return j, fmt.Errorf("%w: state %s is terminal", ErrJobStateConflict, j.State)
	}
	if jobTerminal[j.State] && (u.ReportDoc != nil || u.ReportSHA256 != nil) {
		// The report pair lands once, together, while the record's report is
		// still empty; afterwards only the stored values replay as a no-op.
		if j.ReportDoc == "" && j.ReportSHA256 == nil {
			if u.ReportDoc == nil || *u.ReportDoc == "" || u.ReportSHA256 == nil {
				return j, errors.New("terminal report write requires report_doc and report_sha256")
			}
		} else {
			same := (u.ReportDoc == nil || *u.ReportDoc == j.ReportDoc) &&
				(u.ReportSHA256 == nil || j.ReportSHA256 != nil && *u.ReportSHA256 == *j.ReportSHA256)
			if !same {
				return j, fmt.Errorf("%w: state %s is terminal", ErrJobStateConflict, j.State)
			}
			if u.Usage == nil && u.Skills == nil && u.SkillsSupported == nil {
				return j, nil
			}
		}
	}
	if u.State != nil && jobRank[*u.State] < jobRank[j.State] {
		return j, fmt.Errorf("%w: %s cannot move to %s", ErrJobStateConflict, j.State, *u.State)
	}
	// completed reports work the pane did, so it needs a recorded spawn;
	// escalated and lost may end a claim that never spawned.
	if u.State != nil && *u.State == "completed" && j.State != "spawned" {
		return j, fmt.Errorf("%w: %s cannot move to completed", ErrJobStateConflict, j.State)
	}
	if u.ReadyAt != nil && (j.State != "spawned" || u.State != nil && jobTerminal[*u.State]) {
		return j, errors.New("ready requires spawned state")
	}
	if (u.EndReason != nil || u.DiffStat != nil) && (u.State == nil || !jobTerminal[*u.State] || jobTerminal[j.State]) {
		return j, errors.New("outcome requires terminal transition")
	}
	if (u.ReportSHA256 != nil || u.ReportVersion != nil) && j.ReportDoc == "" && (u.ReportDoc == nil || *u.ReportDoc == "") {
		return j, errors.New("report pin requires report")
	}
	supported := j.SkillsSupported
	if u.SkillsSupported != nil {
		supported = u.SkillsSupported
	}
	skills := j.Skills
	if u.Skills != nil {
		skills = *u.Skills
	}
	if len(skills) > 0 && (supported == nil || !*supported) {
		return j, errors.New("skills require support")
	}
	now := time.Now().UTC()
	if u.State != nil && *u.State != j.State {
		if *u.State == "spawned" {
			j.SpawnedAt = u.At
			j.SpawnedReceivedAt = &now
		}
		if jobTerminal[*u.State] {
			j.EndedAt = u.At
			j.EndedReceivedAt = &now
		}
	}
	if u.ReadyAt != nil && j.ReadyReceivedAt == nil {
		j.ReadyAt = u.ReadyAt
		j.ReadyReceivedAt = &now
	}
	if u.Harness != nil {
		j.Harness = u.Harness
	}
	if u.Effort != nil {
		j.Effort = u.Effort
	}
	if u.ReportSHA256 != nil {
		j.ReportSHA256 = u.ReportSHA256
	}
	if u.ReportVersion != nil {
		j.ReportVersion = u.ReportVersion
	}
	if u.Skills != nil {
		j.Skills = *u.Skills
	}
	if u.SkillsSupported != nil {
		j.SkillsSupported = u.SkillsSupported
	}
	if u.EndReason != nil {
		j.EndReason = u.EndReason
	}
	if u.DiffStat != nil {
		j.DiffStat = u.DiffStat
	}
	// The update is valid; merge the present fields over the record.
	previousRole, previousState := j.Role, j.State
	if u.State != nil {
		j.State = *u.State
	}
	for dst, src := range map[*string]*string{
		&j.Role: u.Role, &j.Label: u.Label, &j.Family: u.Family,
		&j.Profile: u.Profile, &j.Model: u.Model, &j.Pool: u.Pool,
		&j.OwnerLane: u.OwnerLane, &j.ParentLane: u.ParentLane,
		&j.ParentJob: u.ParentJob, &j.PaneID: u.PaneID,
		&j.ReportDoc: u.ReportDoc,
	} {
		if src != nil {
			*dst = *src
		}
	}
	if u.Worktree != nil {
		j.Worktree = u.Worktree
	}
	if u.Result != nil {
		j.Result = u.Result
	}
	if u.Selection != nil {
		j.Selection = u.Selection
	}
	if u.Owner != nil {
		j.OwnerNode = u.Owner.Node
		j.OwnerEpoch = u.Owner.Epoch
	}
	// An owner-only transfer on a terminal record changes only owner_node and
	// owner_epoch (hk 5303), so it keeps the stored updated_at.
	if !(jobTerminal[j.State] && u.Owner != nil && u.noOtherWrite() && !u.lateWrite()) {
		j.UpdatedAt = time.Now().UTC()
	}
	if u.Usage != nil {
		usage := *u.Usage
		usage.RecordedAt = &j.UpdatedAt
		j.Usage = &usage
	}
	var usage JobUsage
	var usageSource *string
	if j.Usage != nil {
		usage = *j.Usage
		usageSource = &usage.Source
	}
	var worktreeArg, resultArg, skillsArg, selectionArg any
	var diffFiles, diffInsertions, diffDeletions *int
	if j.DiffStat != nil {
		diffFiles = &j.DiffStat.Files
		diffInsertions = &j.DiffStat.Insertions
		diffDeletions = &j.DiffStat.Deletions
	}
	if j.Skills != nil {
		raw, err := json.Marshal(j.Skills)
		if err != nil {
			return j, err
		}
		skillsArg = string(raw)
	}
	if j.Worktree != nil {
		worktree, err := json.Marshal(j.Worktree)
		if err != nil {
			return j, err
		}
		worktreeArg = string(worktree)
	}
	if j.Result != nil {
		resultArg = string(j.Result)
	}
	if j.Selection != nil {
		selectionArg = string(j.Selection)
	}
	updateSQL := sqlFor(tx,
		`UPDATE jobs SET state=$2,role=$3,label=$4,family=$5,profile=$6,model=$7,pool=$8,owner_lane=$9,parent_lane=$10,parent_job=$11,pane_id=$12,worktree=$13::jsonb,report_doc=$14,result=$15::jsonb,updated_at=$16,
		 input_tokens=$17,output_tokens=$18,reasoning_tokens=$19,cache_read_tokens=$20,cache_write_tokens=$21,usage_source=$22,usage_recorded_at=$23, harness=$24,effort=$25,spawned_at=$26,spawned_received_at=$27,ready_at=$28,ready_received_at=$29,ended_at=$30,ended_received_at=$31,report_sha256=$32,report_version=$33,skills=$34::jsonb,skills_supported=$35,end_reason=$36,diff_files=$37,diff_insertions=$38,diff_deletions=$39,selection=$40::jsonb, owner_node=$41, owner_epoch=$42
		 WHERE job_id=$1 RETURNING `+jobColumns,
		`UPDATE jobs SET state=?,role=?,label=?,family=?,profile=?,model=?,pool=?,owner_lane=?,parent_lane=?,parent_job=?,pane_id=?,worktree=?,report_doc=?,result=?,updated_at=?,
		 input_tokens=?,output_tokens=?,reasoning_tokens=?,cache_read_tokens=?,cache_write_tokens=?,usage_source=?,usage_recorded_at=?,harness=?,effort=?,spawned_at=?,spawned_received_at=?,ready_at=?,ready_received_at=?,ended_at=?,ended_received_at=?,report_sha256=?,report_version=?,skills=?,skills_supported=?,end_reason=?,diff_files=?,diff_insertions=?,diff_deletions=?,selection=?,owner_node=?,owner_epoch=? WHERE job_id=?`)
	args := []any{
		j.JobID, j.State, j.Role, j.Label, j.Family, j.Profile, j.Model, j.Pool,
		j.OwnerLane, j.ParentLane, j.ParentJob, j.PaneID, worktreeArg, j.ReportDoc,
		resultArg, j.UpdatedAt,
		usage.InputTokens, usage.OutputTokens, usage.ReasoningTokens, usage.CacheReadTokens, usage.CacheWriteTokens, usageSource, usage.RecordedAt, j.Harness, j.Effort, j.SpawnedAt, j.SpawnedReceivedAt, j.ReadyAt, j.ReadyReceivedAt, j.EndedAt, j.EndedReceivedAt, j.ReportSHA256, j.ReportVersion, skillsArg, j.SkillsSupported, j.EndReason, diffFiles, diffInsertions, diffDeletions, selectionArg, j.OwnerNode, j.OwnerEpoch}
	if s.dialect == mysqlDialect {
		args = append(args[1:], args[0])
		if _, err = tx.Exec(ctx, updateSQL, args...); err == nil {
			j, err = scanJob(tx.QueryRow(ctx, `SELECT `+jobColumns+` FROM jobs WHERE job_id=?`, id))
		}
	} else {
		j, err = scanJob(tx.QueryRow(ctx, updateSQL, args...))
	}
	if err != nil {
		return j, err
	}
	// A job that ends supersedes its open decision records; the
	// task-mutation lock above covers them (decision_records.go).
	if s.dialect != mysqlDialect && j.State != previousState && DecisionEndsJob(j.State) {
		if err = supersedeJobDecisionsTx(ctx, pgxTx(tx), j.JobID, j.State, j.UpdatedAt); err != nil {
			return j, err
		}
	}
	// A job that gains a role can move its task forward (panewire.job).
	if u.Role != nil && *u.Role != "" && *u.Role != previousRole {
		if err = s.applyJobRoleTx(ctx, tx, j, j.UpdatedAt); err != nil {
			return j, err
		}
	}
	return j, tx.Commit(ctx)
}
