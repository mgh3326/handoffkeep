package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/guard"
)

var (
	ErrCheckRunInvalid     = errors.New("invalid_check_run")
	ErrCheckRunConflict    = errors.New("check_run_conflict")
	ErrCheckRunNotFound    = errors.New("check_run_not_found")
	ErrFindingTaskNotFound = errors.New("finding_task_not_found")
)

type CheckDrive struct {
	Name    string   `json:"name"`
	Verdict string   `json:"verdict"`
	Minutes *float64 `json:"minutes,omitempty"`
	Note    string   `json:"note,omitempty"`
}

type CheckFinding struct {
	Task int64  `json:"task"`
	Note string `json:"note"`
}

type CheckFigure struct {
	Name  string   `json:"name"`
	Value *float64 `json:"value"`
	Unit  string   `json:"unit,omitempty"`
	Limit *float64 `json:"limit,omitempty"`
	Note  string   `json:"note,omitempty"`
}

type CheckRunInput struct {
	StartedAt time.Time      `json:"started_at"`
	EndedAt   *time.Time     `json:"ended_at,omitempty"`
	Where     string         `json:"where"`
	Head      string         `json:"head"`
	Drives    []CheckDrive   `json:"drives"`
	Findings  []CheckFinding `json:"findings,omitempty"`
	Figures   []CheckFigure  `json:"figures,omitempty"`
	Note      string         `json:"note,omitempty"`
}

// CheckRunFile is the strict write boundary shared by the CLI and API.
// time.Time's JSON error omits the field name. Decode the two instants
// separately so callers can correct the right one without echoing its value.
type CheckRunFile CheckRunInput

func (file *CheckRunFile) UnmarshalJSON(data []byte) error {
	var input struct {
		CheckRunInput
		Start json.RawMessage `json:"started_at"`
		End   json.RawMessage `json:"ended_at"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&input); err != nil {
		return err
	}
	if len(input.Start) > 0 {
		if err := json.Unmarshal(input.Start, &input.StartedAt); err != nil {
			return invalidRun("started_at")
		}
	}
	if len(input.End) > 0 {
		if err := json.Unmarshal(input.End, &input.EndedAt); err != nil {
			return invalidRun("ended_at")
		}
	}
	if err := input.CheckRunInput.checkPrecision(data); err != nil {
		return err
	}
	*file = CheckRunFile(input.CheckRunInput)
	return nil
}

// The wire and JSON columns must round-trip every accepted measurement.
// Compare the original decimal with the shortest spelling the typed client
// will send. 0.01 and 1e-2 are equal, but adjacent integers above 2^53 can
// collapse to the same float. Never treat a lossy add as an idempotent retry.
func (in CheckRunInput) checkPrecision(data []byte) error {
	var raw struct {
		Figures []struct{ Value, Limit json.Number } `json:"figures"`
		Drives  []struct{ Minutes json.Number }      `json:"drives"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	exact := func(token json.Number, v *float64) bool {
		if v == nil {
			return true
		}
		if *v == 0 {
			mantissa, _, _ := strings.Cut(strings.ToLower(token.String()), "e")
			return strings.Trim(mantissa, "-.0") == ""
		}
		source, ok := new(big.Rat).SetString(token.String())
		return ok && source.Cmp(runDecimal(*v)) == 0
	}
	for i, f := range raw.Figures {
		if !exact(f.Value, in.Figures[i].Value) {
			return invalidRun(fmt.Sprintf("figures[%d].value", i))
		}
		if !exact(f.Limit, in.Figures[i].Limit) {
			return invalidRun(fmt.Sprintf("figures[%d].limit", i))
		}
	}
	for i, d := range raw.Drives {
		if !exact(d.Minutes, in.Drives[i].Minutes) {
			return invalidRun(fmt.Sprintf("drives[%d].minutes", i))
		}
	}
	return nil
}

func runDecimal(v float64) *big.Rat {
	r, _ := new(big.Rat).SetString(strconv.FormatFloat(v, 'g', -1, 64))
	return r
}

type CheckRun struct {
	Project string `json:"project"`
	Number  int64  `json:"number"`
	CheckRunInput
	UpdatedBy string       `json:"updated_by"`
	UpdatedAt time.Time    `json:"updated_at"`
	Findings  []RunFinding `json:"findings,omitempty"`
	Figures   []RunFigure  `json:"figures,omitempty"`
}

type RunFinding struct {
	CheckFinding
	Title        string `json:"title"`
	TitleKO      string `json:"title_ko,omitempty"`
	TitleKOStale bool   `json:"title_ko_stale,omitempty"`
	State        string `json:"state"`
}

type RunFigure struct {
	CheckFigure
	Previous    *float64 `json:"previous,omitempty"`
	PreviousRun int64    `json:"previous_run,omitempty"`
	Change      *float64 `json:"change,omitempty"`
}

type CheckRunResult struct {
	Run     CheckRun `json:"run"`
	Created bool     `json:"created"`
}

// CheckRunProject is one project with recorded check runs, ordered by its
// newest run update and then by project name.
type CheckRunProject struct {
	Name    string    `json:"name"`
	Updated time.Time `json:"updated_at"`
}

// ListCheckRunProjects returns projects that have at least one recorded run,
// newest run first. The name tie-break makes the default project stable.
func (s *Store) ListCheckRunProjects(ctx context.Context) ([]CheckRunProject, error) {
	rows, err := s.db().Query(ctx, `SELECT project, MAX(updated_at) AS newest FROM check_runs GROUP BY project ORDER BY newest DESC, project ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	projects := []CheckRunProject{}
	for rows.Next() {
		var project CheckRunProject
		if err = rows.Scan(&project.Name, &project.Updated); err != nil {
			return nil, err
		}
		projects = append(projects, project)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return projects, nil
}

func invalidRun(field string) error { return fmt.Errorf("%w: %s", ErrCheckRunInvalid, field) }

// FieldSecretError is a secret refusal that names the field it was found in.
type FieldSecretError struct {
	Field string
	Err   error
}

func (e *FieldSecretError) Error() string { return e.Field + ": " + e.Err.Error() }
func (e *FieldSecretError) Unwrap() error { return e.Err }

func checkRunText(field, value string, max int, required bool) error {
	if !validText(value, max) || (required && strings.TrimSpace(value) == "") {
		return invalidRun(field)
	}
	if err := guard.Reject(value); err != nil {
		return &FieldSecretError{Field: field, Err: err}
	}
	return nil
}

// A difference of two accepted values must still fit in a JSON float.
func finiteRunValue(v float64) bool { return math.Abs(v) <= math.MaxFloat64/2 }

func (in CheckRunInput) validate() error {
	if in.StartedAt.IsZero() || in.StartedAt.UTC().Year() < 1 || in.StartedAt.UTC().Year() > 9999 {
		return invalidRun("started_at")
	}
	if in.EndedAt != nil && (in.EndedAt.Before(in.StartedAt) || in.EndedAt.UTC().Year() > 9999) {
		return invalidRun("ended_at")
	}
	if err := checkRunText("where", in.Where, 1024, true); err != nil {
		return err
	}
	if err := checkRunText("head", in.Head, 1024, true); err != nil {
		return err
	}
	if err := checkRunText("note", in.Note, MaxBytes, false); err != nil {
		return err
	}
	if len(in.Drives) < 1 || len(in.Drives) > 50 {
		return invalidRun("drives")
	}
	if len(in.Findings) > 50 {
		return invalidRun("findings")
	}
	if len(in.Figures) > 50 {
		return invalidRun("figures")
	}
	for i, d := range in.Drives {
		field := fmt.Sprintf("drives[%d].", i)
		if err := checkRunText(field+"name", d.Name, 256, true); err != nil {
			return err
		}
		if d.Verdict != "pass" && d.Verdict != "fail" {
			return invalidRun(field + "verdict")
		}
		if d.Minutes != nil && (*d.Minutes < 0 || !finiteRunValue(*d.Minutes)) {
			return invalidRun(field + "minutes")
		}
		if err := checkRunText(field+"note", d.Note, MaxBytes, false); err != nil {
			return err
		}
	}
	for i, f := range in.Findings {
		field := fmt.Sprintf("findings[%d].", i)
		if f.Task < 1 {
			return invalidRun(field + "task")
		}
		if err := checkRunText(field+"note", f.Note, MaxBytes, true); err != nil {
			return err
		}
	}
	names := map[string]bool{}
	for i, f := range in.Figures {
		field := fmt.Sprintf("figures[%d].", i)
		if err := checkRunText(field+"name", f.Name, 256, true); err != nil {
			return err
		}
		if names[f.Name] {
			return invalidRun(field + "name")
		}
		names[f.Name] = true
		if f.Value == nil || !finiteRunValue(*f.Value) {
			return invalidRun(field + "value")
		}
		if f.Limit != nil && !finiteRunValue(*f.Limit) {
			return invalidRun(field + "limit")
		}
		if err := checkRunText(field+"unit", f.Unit, 128, false); err != nil {
			return err
		}
		if err := checkRunText(field+"note", f.Note, MaxBytes, false); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) lockCheckProject(ctx context.Context, tx transaction, project string) error {
	var name string
	err := tx.QueryRow(ctx, s.q("SELECT name FROM task_projects WHERE name=$1 FOR UPDATE", "SELECT name FROM task_projects WHERE name=? FOR UPDATE"), project).Scan(&name)
	if errors.Is(err, ErrNoRows) {
		return ErrProjectNotFound
	}
	return err
}

// AddCheckRun serializes allocation on the project, including the first add.
// A retry looks up the instant before applying the first-number restriction.
func (s *Store) AddCheckRun(ctx context.Context, project string, number *int64, in CheckRunInput, by string) (CheckRunResult, error) {
	return s.writeCheckRun(ctx, project, number, false, in, by)
}

func (s *Store) ReplaceCheckRun(ctx context.Context, project string, number int64, in CheckRunInput, by string) (CheckRunResult, error) {
	return s.writeCheckRun(ctx, project, &number, true, in, by)
}

// JSONB reads -0 back as 0. Normalize both sides of a retry comparison
// without changing the caller's slices or their pointers.
func marshalCheckReport(in CheckRunInput) ([]byte, error) {
	positiveZero := func(v *float64) *float64 {
		if v != nil && *v == 0 && math.Signbit(*v) {
			return new(float64)
		}
		return v
	}
	in.Drives = slices.Clone(in.Drives)
	for i, d := range in.Drives {
		in.Drives[i].Minutes = positiveZero(d.Minutes)
	}
	in.Figures = slices.Clone(in.Figures)
	for i, f := range in.Figures {
		in.Figures[i].Value = positiveZero(f.Value)
		in.Figures[i].Limit = positiveZero(f.Limit)
	}
	return json.Marshal(in)
}

func (s *Store) writeCheckRun(ctx context.Context, project string, number *int64, replace bool, in CheckRunInput, by string) (CheckRunResult, error) {
	var out CheckRunResult
	if !validName(project) {
		return out, invalidRun("project")
	}
	if err := checkRunText("updated_by", by, 256, true); err != nil {
		return out, err
	}
	// Limit the user-supplied seed to a positive 32-bit integer. Automatic
	// allocation and replacement use the full signed BIGINT sequence.
	if number != nil && (*number < 1 || (!replace && *number > math.MaxInt32)) {
		return out, invalidRun("number")
	}
	if err := in.validate(); err != nil {
		return out, err
	}
	in.StartedAt = in.StartedAt.UTC()
	if in.EndedAt != nil {
		end := in.EndedAt.UTC()
		in.EndedAt = &end
	}
	body, err := marshalCheckReport(in)
	if err != nil {
		return out, err
	}
	if len(body) > DocumentMaxBytes {
		return out, invalidRun("file")
	}
	start := in.StartedAt.Format(time.RFC3339Nano)
	err = s.retryTx(ctx, func() error {
		tx, release, err := s.begin(ctx)
		if err != nil {
			return err
		}
		defer release()
		defer tx.Rollback(ctx)
		if err = s.lockCheckProject(ctx, tx, project); err != nil {
			return err
		}
		var existing int64
		var raw []byte
		err = tx.QueryRow(ctx, s.q("SELECT run_number,content FROM check_runs WHERE project=$1 AND started_at=$2", "SELECT run_number,content FROM check_runs WHERE project=? AND started_at=?"), project, start).Scan(&existing, &raw)
		if err != nil && !errors.Is(err, ErrNoRows) {
			return err
		}
		if existing != 0 && (!replace || existing != *number) {
			var old CheckRunInput
			if _, err = scanJSONB(raw, &old); err != nil {
				return err
			}
			canonical, err := marshalCheckReport(old)
			if err != nil {
				return err
			}
			if replace || !bytes.Equal(canonical, body) || number != nil && *number != existing {
				return fmt.Errorf("%w: started_at: replace %d", ErrCheckRunConflict, existing)
			}
			runs, err := s.readCheckRuns(ctx, tx, project, existing, 1)
			if err != nil {
				return err
			}
			out = CheckRunResult{Run: runs[0]}
			return tx.Commit(ctx)
		}
		now := time.Now().UTC().Truncate(time.Microsecond)
		var n int64
		if replace {
			n = *number
			count, err := tx.Exec(ctx, s.q(
				`UPDATE check_runs SET started_at=$1,content=$2,updated_by=$3,updated_at=$4 WHERE project=$5 AND run_number=$6`,
				`UPDATE check_runs SET started_at=?,content=?,updated_by=?,updated_at=? WHERE project=? AND run_number=?`), start, string(body), by, now, project, n)
			if err != nil {
				return err
			}
			if count == 0 && existing != n {
				return ErrCheckRunNotFound
			}
		} else {
			var last int64
			if err = tx.QueryRow(ctx, s.q("SELECT COALESCE(MAX(run_number),0) FROM check_runs WHERE project=$1", "SELECT COALESCE(MAX(run_number),0) FROM check_runs WHERE project=?"), project).Scan(&last); err != nil {
				return err
			}
			if last == math.MaxInt64 {
				return invalidRun("number")
			}
			n = last + 1
			if number != nil {
				if last != 0 {
					return invalidRun("number")
				}
				n = *number
			}
			_, err = tx.Exec(ctx, s.q(
				`INSERT INTO check_runs(project,run_number,started_at,content,updated_by,updated_at) VALUES($1,$2,$3,$4,$5,$6)`,
				`INSERT INTO check_runs(project,run_number,started_at,content,updated_by,updated_at) VALUES(?,?,?,?,?,?)`), project, n, start, string(body), by, now)
			if err != nil {
				return err
			}
		}
		// Enrich before commit so a missing task rolls the write back.
		runs, err := s.readCheckRuns(ctx, tx, project, n, 1)
		if err != nil {
			return err
		}
		out = CheckRunResult{Run: runs[0], Created: !replace}
		return tx.Commit(ctx)
	})
	return out, err
}

// ListCheckRuns returns one exact number when positive, otherwise the latest page.
func (s *Store) ListCheckRuns(ctx context.Context, project string, number int64, limit int) ([]CheckRun, error) {
	if !validName(project) {
		return nil, invalidRun("project")
	}
	if number < 0 {
		return nil, invalidRun("number")
	}
	if limit == 0 {
		limit = 20
	}
	if limit < 1 || limit > 100 {
		return nil, invalidRun("limit")
	}
	if number > 0 {
		limit = 1
	}
	known, err := s.TaskProjectExists(ctx, project)
	if err != nil {
		return nil, err
	}
	if !known {
		return nil, ErrProjectNotFound
	}
	return s.readCheckRuns(ctx, s.db(), project, number, limit)
}

const checkLookback = 200

// Fetch the page and its history in one snapshot, including when a replace
// races a read. Only the visible findings need task lookups.
func (s *Store) readCheckRuns(ctx context.Context, q querier, project string, number int64, limit int) ([]CheckRun, error) {
	p := &sqlArgs{dialect: s.dialect}
	query := "SELECT run_number,content,updated_by,updated_at FROM check_runs WHERE project=" + p.add(project)
	if number > 0 {
		query += " AND run_number<=" + p.add(number)
	}
	query += " ORDER BY run_number DESC LIMIT " + p.add(limit+checkLookback)
	rs, err := q.Query(ctx, query, p.args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	runs := []CheckRun{}
	var ids []int64
	for rs.Next() {
		r := CheckRun{Project: project}
		var raw []byte
		if err = rs.Scan(&r.Number, &raw, &r.UpdatedBy, &r.UpdatedAt); err != nil {
			return nil, err
		}
		if len(runs) < limit {
			if _, err = scanJSONB(raw, &r.CheckRunInput); err != nil {
				return nil, err
			}
			for _, f := range r.CheckRunInput.Findings {
				ids = append(ids, f.Task)
			}
		} else {
			var history struct {
				Figures []CheckFigure `json:"figures"`
			}
			if _, err = scanJSONB(raw, &history); err != nil {
				return nil, err
			}
			r.CheckRunInput.Figures = history.Figures
		}

		runs = append(runs, r)
	}
	if err = rs.Err(); err != nil {
		return nil, err
	}
	rs.Close()
	if number > 0 && (len(runs) == 0 || runs[0].Number != number) {
		return nil, ErrCheckRunNotFound
	}
	visible := runs[:min(limit, len(runs))]
	if len(ids) > 0 {
		p = &sqlArgs{dialect: s.dialect}
		tasks, err := q.Query(ctx, "SELECT id,title,state FROM tasks WHERE id IN ("+addList(p, ids)+")", p.args...)
		if err != nil {
			return nil, err
		}
		defer tasks.Close()
		current := map[int64]RunFinding{}
		for tasks.Next() {
			var f RunFinding
			if err = tasks.Scan(&f.Task, &f.Title, &f.State); err != nil {
				return nil, err
			}
			current[f.Task] = f
		}
		if err = tasks.Err(); err != nil {
			return nil, err
		}
		for i := range visible {
			for j, f := range visible[i].CheckRunInput.Findings {
				live, ok := current[f.Task]
				if !ok {
					return nil, fmt.Errorf("%w: findings[%d].task", ErrFindingTaskNotFound, j)
				}
				live.Note = f.Note
				visible[i].Findings = append(visible[i].Findings, live)
			}
		}
	}
	compareCheckFigures(runs, len(visible))
	return visible, nil
}

func compareCheckFigures(runs []CheckRun, count int) {
	type prior struct {
		index  int
		figure CheckFigure
	}
	seen := map[string]prior{}
	for i := len(runs) - 1; i >= 0; i-- {
		for _, f := range runs[i].CheckRunInput.Figures {
			last, ok := seen[f.Name]
			seen[f.Name] = prior{i, f}
			if i >= count {
				continue
			}
			result := RunFigure{CheckFigure: f}
			if ok && last.index-i <= checkLookback && last.figure.Unit == f.Unit {
				result.Previous = last.figure.Value
				result.PreviousRun = runs[last.index].Number
				// Use decimal arithmetic on the validated wire values.
				delta, _ := new(big.Rat).Sub(runDecimal(*f.Value), runDecimal(*result.Previous)).Float64()
				result.Change = &delta
			}
			runs[i].Figures = append(runs[i].Figures, result)
		}
	}
}
