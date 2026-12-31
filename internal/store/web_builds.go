package store

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mgh3326/handoffkeep/internal/guard"
)

// The web build register (hk 12134) keeps one row for each uploaded version of a
// playable web build or review page. A row stays after its page is taken down;
// only its address goes.
//
// The address is a secret link. Nothing here puts it, or a part of it, into an
// error or a log line (url.Parse errors carry their input, so none is returned
// or wrapped), and only WebBuildWithAddress hands it out.

var (
	ErrWebBuildInvalid      = errors.New("invalid_web_build")
	ErrWebBuildConflict     = errors.New("web_build_conflict")
	ErrWebBuildAddressInUse = errors.New("web_build_address_in_use")
	ErrWebBuildNotFound     = errors.New("web_build_not_found")
	ErrWebBuildDown         = errors.New("web_build_down")
)

// WebBuildStateFirst is where every build starts; WebBuildStateDown is final
// and drops the address.
const (
	WebBuildStateFirst = "first"
	WebBuildStateDown  = "down"
)

var (
	webBuildGameRE    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	webBuildVersionRE = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,40}$`)

	webBuildStates = []string{WebBuildStateFirst, "agent_review", "fixing", "your_turn", "done", WebBuildStateDown}
	webBuildKinds  = []string{"trial", "review", "release_candidate"}
	webBuildHosts  = []string{"vercel", "cloudflare"}
)

// WebBuildStates, WebBuildKinds and WebBuildHosts are the closed vocabularies.
func WebBuildStates() []string { return slices.Clone(webBuildStates) }
func WebBuildKinds() []string  { return slices.Clone(webBuildKinds) }
func WebBuildHosts() []string  { return slices.Clone(webBuildHosts) }

const (
	webBuildAddressMaxBytes = 500
	webBuildRepoMaxBytes    = 255
	// webBuildWriteLock serializes adds and renewals (lockorder.go): the
	// previous_id chain and the one-holder address rule both read across rows.
	webBuildWriteLock int64 = 8241873600
)

// WebBuildInput is one uploaded version as its writer states it. Address and
// SHA256 are optional; SHA256 and SizeBytes come together.
type WebBuildInput struct {
	Game      string     `json:"game"`
	Name      string     `json:"name"`
	Version   string     `json:"version"`
	Kind      string     `json:"kind"`
	Repo      string     `json:"repo"`
	CommitSHA string     `json:"commit_sha"`
	TaskID    int64      `json:"task_id"`
	Host      string     `json:"host"`
	Address   string     `json:"address,omitempty"`
	SHA256    string     `json:"sha256,omitempty"`
	SizeBytes *int64     `json:"size_bytes,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Changes   string     `json:"changes"`
}

// WebBuildRenewal is where the same bytes were put up again.
type WebBuildRenewal struct {
	Address   string     `json:"address"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// WebBuild is one row of the register.
type WebBuild struct {
	ID        int64  `json:"id"`
	Game      string `json:"game"`
	Name      string `json:"name"`
	Version   string `json:"version"`
	Kind      string `json:"kind"`
	Repo      string `json:"repo"`
	CommitSHA string `json:"commit_sha"`
	TaskID    int64  `json:"task_id"`
	Host      string `json:"host"`
	// Address is the secret link. Only WebBuildWithAddress fills it, and JSON
	// never writes it: an answer says HasAddress instead.
	Address    string     `json:"-"`
	HasAddress bool       `json:"has_address"`
	SHA256     string     `json:"sha256,omitempty"`
	SizeBytes  *int64     `json:"size_bytes,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	// Expired is computed on read from ExpiresAt and the server's time.
	// Nothing stores it and the state does not change.
	Expired        bool      `json:"expired"`
	State          string    `json:"state"`
	StateChangedAt time.Time `json:"state_changed_at"`
	Changes        string    `json:"changes"`
	PreviousID     *int64    `json:"previous_id,omitempty"`
	CreatedBy      string    `json:"created_by"`
	UpdatedBy      string    `json:"updated_by"`
}

// WebBuildResult is an add's answer. Duplicate marks a repeat of an add that
// had already landed: Build is that first row.
type WebBuildResult struct {
	Build     WebBuild `json:"build"`
	Duplicate bool     `json:"duplicate"`
}

// WebBuildFilter selects a page of the register, newest first. Latest keeps
// only each game's newest row; State then applies to what is left. After is
// the last id of the page before.
type WebBuildFilter struct {
	Game   string
	State  string
	Latest bool
	Limit  int
	After  int64
}

// WebBuildPage is one page; NextAfter is nil on the last one.
type WebBuildPage struct {
	Builds    []WebBuild `json:"builds"`
	NextAfter *int64     `json:"next_after"`
}

func invalidWebBuild(field string) error { return fmt.Errorf("%w: %s", ErrWebBuildInvalid, field) }

// checkWebBuildSecret refuses credential-shaped free text, naming the field.
// The address is exempt: its long random part is expected.
func checkWebBuildSecret(field, value string) error {
	if err := guard.Reject(value); err != nil {
		return &FieldSecretError{Field: field, Err: err}
	}
	return nil
}

// validWebBuildText reports whether s is 1..max characters, not all blank.
func validWebBuildText(s string, max int) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0) && strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= max
}

func validWebBuildLine(s string, max int) bool {
	return validWebBuildText(s, max) && !strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	})
}

// validWebAddress reports whether s is an address a row may hold: an absolute
// https URL with a host, no user part, no port other than 443. It says only
// yes or no, so no part of s reaches an error.
func validWebAddress(s string) bool {
	if len(s) > webBuildAddressMaxBytes || !utf8.ValidString(s) ||
		strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && (u.Port() == "" || u.Port() == "443")
}

// webBuildTime is t as a row stores it, or false when no dialect can hold it.
func webBuildTime(t *time.Time) (*time.Time, bool) {
	if t == nil {
		return nil, true
	}
	at := t.UTC().Truncate(time.Microsecond)
	return &at, at.Year() >= 1000 && at.Year() <= 9999
}

// check validates what needs no database read and returns the input as stored.
func (in WebBuildInput) check() (WebBuildInput, error) {
	switch {
	case !webBuildGameRE.MatchString(in.Game):
		return in, invalidWebBuild("game")
	case !validWebBuildText(in.Name, 60):
		return in, invalidWebBuild("name")
	case !webBuildVersionRE.MatchString(in.Version):
		return in, invalidWebBuild("version")
	case !slices.Contains(webBuildKinds, in.Kind):
		return in, invalidWebBuild("kind")
	case len(in.Repo) > webBuildRepoMaxBytes || !repoRE.MatchString(in.Repo):
		return in, invalidWebBuild("repo")
	case !ValidGitSHA(in.CommitSHA):
		return in, invalidWebBuild("commit_sha")
	case in.TaskID < 1:
		return in, invalidWebBuild("task_id")
	case !slices.Contains(webBuildHosts, in.Host):
		return in, invalidWebBuild("host")
	case in.Address != "" && !validWebAddress(in.Address):
		return in, invalidWebBuild("address")
	case in.SHA256 != "" && !ValidSHA256(in.SHA256), in.SHA256 == "" && in.SizeBytes != nil:
		return in, invalidWebBuild("sha256")
	case in.SHA256 != "" && in.SizeBytes == nil, in.SizeBytes != nil && *in.SizeBytes < 0:
		return in, invalidWebBuild("size_bytes")
	case !validWebBuildLine(in.Changes, 200):
		return in, invalidWebBuild("changes")
	}
	expires, ok := webBuildTime(in.ExpiresAt)
	if !ok {
		return in, invalidWebBuild("expires_at")
	}
	in.ExpiresAt = expires
	for _, f := range []struct{ field, value string }{
		{"name", in.Name}, {"version", in.Version}, {"repo", in.Repo}, {"changes", in.Changes},
	} {
		if err := checkWebBuildSecret(f.field, f.value); err != nil {
			return in, err
		}
	}
	return in, nil
}

// sameAs reports whether two adds state the same values.
func (in WebBuildInput) sameAs(other WebBuildInput) bool {
	a, b := in, other
	a.SizeBytes, b.SizeBytes, a.ExpiresAt, b.ExpiresAt = nil, nil, nil, nil
	if a != b {
		return false
	}
	if (in.SizeBytes == nil) != (other.SizeBytes == nil) || in.SizeBytes != nil && *in.SizeBytes != *other.SizeBytes {
		return false
	}
	if (in.ExpiresAt == nil) != (other.ExpiresAt == nil) {
		return false
	}
	return in.ExpiresAt == nil || in.ExpiresAt.Equal(*other.ExpiresAt)
}

const webBuildColumns = `id,game,name,version,kind,repo,commit_sha,task_id,host,address IS NOT NULL,COALESCE(sha256,''),size_bytes,created_at,expires_at,state,state_changed_at,changes,previous_id,created_by,updated_by`

func scanWebBuild(r row, now time.Time) (WebBuild, error) {
	var b WebBuild
	err := r.Scan(&b.ID, &b.Game, &b.Name, &b.Version, &b.Kind, &b.Repo, &b.CommitSHA, &b.TaskID, &b.Host, &b.HasAddress,
		&b.SHA256, &b.SizeBytes, &b.CreatedAt, &b.ExpiresAt, &b.State, &b.StateChangedAt, &b.Changes, &b.PreviousID,
		&b.CreatedBy, &b.UpdatedBy)
	if err != nil {
		return WebBuild{}, err
	}
	b.CreatedAt, b.StateChangedAt = b.CreatedAt.UTC(), b.StateChangedAt.UTC()
	if b.ExpiresAt != nil {
		at := b.ExpiresAt.UTC()
		b.ExpiresAt, b.Expired = &at, now.After(at)
	}
	return b, nil
}

func (s *Store) readWebBuild(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) row
}, id int64, now time.Time) (WebBuild, error) {
	b, err := scanWebBuild(q.QueryRow(ctx, s.q(
		"SELECT "+webBuildColumns+" FROM web_builds WHERE id=$1",
		"SELECT "+webBuildColumns+" FROM web_builds WHERE id=?"), id), now)
	if errors.Is(err, ErrNoRows) {
		return WebBuild{}, ErrWebBuildNotFound
	}
	return b, err
}

// GetWebBuild reads one row without its address. now decides Expired.
func (s *Store) GetWebBuild(ctx context.Context, id int64, now time.Time) (WebBuild, error) {
	return s.readWebBuild(ctx, s.db(), id, now.UTC())
}

// WebBuildWithAddress is the one read that returns the secret address, for the
// operator's console page (hk 12135). Nothing that answers /v1, the CLI or MCP
// may call it, and its caller must not log the result.
func (s *Store) WebBuildWithAddress(ctx context.Context, id int64, now time.Time) (WebBuild, error) {
	b, err := s.readWebBuild(ctx, s.db(), id, now.UTC())
	if err != nil {
		return WebBuild{}, err
	}
	err = s.db().QueryRow(ctx, s.q(
		"SELECT COALESCE(address,'') FROM web_builds WHERE id=$1",
		"SELECT COALESCE(address,'') FROM web_builds WHERE id=?"), id).Scan(&b.Address)
	// The row may have gone down between the two reads.
	b.HasAddress = b.Address != ""
	return b, err
}

// ListWebBuilds returns one page, newest first by id.
func (s *Store) ListWebBuilds(ctx context.Context, f WebBuildFilter, now time.Time) (WebBuildPage, error) {
	out := WebBuildPage{Builds: []WebBuild{}}
	if f.Game != "" && !webBuildGameRE.MatchString(f.Game) {
		return out, invalidWebBuild("game")
	}
	if f.State != "" && !slices.Contains(webBuildStates, f.State) {
		return out, invalidWebBuild("state")
	}
	if f.Limit == 0 {
		f.Limit = 50
	}
	if f.Limit < 1 || f.Limit > 100 {
		return out, invalidWebBuild("limit")
	}
	if f.After < 0 {
		return out, invalidWebBuild("after")
	}
	p := &sqlArgs{dialect: s.dialect}
	var where []string
	if f.Game != "" {
		where = append(where, "w.game="+p.add(f.Game))
	}
	if f.State != "" {
		where = append(where, "w.state="+p.add(f.State))
	}
	if f.After > 0 {
		where = append(where, "w.id<"+p.add(f.After))
	}
	if f.Latest {
		where = append(where, "NOT EXISTS (SELECT 1 FROM web_builds n WHERE n.game=w.game AND n.id>w.id)")
	}
	query := "SELECT " + webBuildColumns + " FROM web_builds w"
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	// One row past the page says whether another page follows.
	query += " ORDER BY w.id DESC LIMIT " + p.add(f.Limit+1)
	rows, err := s.db().Query(ctx, query, p.args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		b, err := scanWebBuild(rows, now.UTC())
		if err != nil {
			return out, err
		}
		out.Builds = append(out.Builds, b)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	if len(out.Builds) > f.Limit {
		out.Builds = out.Builds[:f.Limit]
		next := out.Builds[f.Limit-1].ID
		out.NextAfter = &next
	}
	return out, nil
}

// webBuildWrite runs one register write in its own transaction, retried once on
// a MySQL deadlock.
func (s *Store) webBuildWrite(ctx context.Context, by string, write func(tx transaction) error) error {
	if strings.TrimSpace(by) == "" || !validText(by, 256) {
		return invalidWebBuild("updated_by")
	}
	return s.retryTx(ctx, func() error {
		tx, release, err := s.begin(ctx)
		if err != nil {
			return err
		}
		defer release()
		defer tx.Rollback(ctx)
		if err = write(tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
}

// checkWebAddressFree refuses an address another row holds. A down row has no
// address, so a match is always a live one. The caller holds webBuildWriteLock.
func (s *Store) checkWebAddressFree(ctx context.Context, tx transaction, address string, self int64) error {
	var holder int64
	err := tx.QueryRow(ctx, s.q(
		"SELECT id FROM web_builds WHERE address=$1 AND state<>$2 AND id<>$3 LIMIT 1",
		"SELECT id FROM web_builds WHERE address=? AND state<>? AND id<>? LIMIT 1"), address, WebBuildStateDown, self).Scan(&holder)
	if errors.Is(err, ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return ErrWebBuildAddressInUse
}

// AddWebBuild records an uploaded version in state first. previous_id is the
// newest row of the same game. A repeat with the same game, version and values
// returns the first row as a duplicate; any other value is refused.
func (s *Store) AddWebBuild(ctx context.Context, in WebBuildInput, by string, now time.Time) (WebBuildResult, error) {
	var out WebBuildResult
	in, err := in.check()
	if err != nil {
		return out, err
	}
	now = now.UTC().Truncate(time.Microsecond)
	err = s.webBuildWrite(ctx, by, func(tx transaction) error {
		out = WebBuildResult{}
		if err := s.lockTx(ctx, tx, webBuildWriteLock); err != nil {
			return err
		}
		// A retry is answered before the rules that only a new row must pass:
		// by then its expiry may be past and its address is its own.
		var id int64
		old := WebBuildInput{Game: in.Game, Version: in.Version}
		err := tx.QueryRow(ctx, s.q(
			`SELECT id,name,kind,repo,commit_sha,task_id,host,COALESCE(address,''),COALESCE(sha256,''),size_bytes,expires_at,changes FROM web_builds WHERE game=$1 AND version=$2`,
			`SELECT id,name,kind,repo,commit_sha,task_id,host,COALESCE(address,''),COALESCE(sha256,''),size_bytes,expires_at,changes FROM web_builds WHERE game=? AND version=?`),
			in.Game, in.Version).Scan(&id, &old.Name, &old.Kind, &old.Repo, &old.CommitSHA, &old.TaskID, &old.Host, &old.Address, &old.SHA256, &old.SizeBytes, &old.ExpiresAt, &old.Changes)
		if err == nil {
			if !in.sameAs(old) {
				return ErrWebBuildConflict
			}
			out.Duplicate = true
			out.Build, err = s.readWebBuild(ctx, tx, id, now)
			return err
		}
		if !errors.Is(err, ErrNoRows) {
			return err
		}
		if in.ExpiresAt != nil && !in.ExpiresAt.After(now) {
			return invalidWebBuild("expires_at")
		}
		var task int64
		err = tx.QueryRow(ctx, s.q("SELECT id FROM tasks WHERE id=$1", "SELECT id FROM tasks WHERE id=?"), in.TaskID).Scan(&task)
		if errors.Is(err, ErrNoRows) {
			return invalidWebBuild("task_id")
		}
		if err != nil {
			return err
		}
		if in.Address != "" {
			if err := s.checkWebAddressFree(ctx, tx, in.Address, 0); err != nil {
				return err
			}
		}
		var previous *int64
		var newest int64
		err = tx.QueryRow(ctx, s.q(
			"SELECT id FROM web_builds WHERE game=$1 ORDER BY id DESC LIMIT 1",
			"SELECT id FROM web_builds WHERE game=? ORDER BY id DESC LIMIT 1"), in.Game).Scan(&newest)
		switch {
		case err == nil:
			previous = &newest
		case !errors.Is(err, ErrNoRows):
			return err
		}
		id, err = tx.InsertID(ctx, s.q(
			`INSERT INTO web_builds(game,name,version,kind,repo,commit_sha,task_id,host,address,sha256,size_bytes,created_at,expires_at,state,state_changed_at,changes,previous_id,created_by,updated_by)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19) RETURNING id`,
			`INSERT INTO web_builds(game,name,version,kind,repo,commit_sha,task_id,host,address,sha256,size_bytes,created_at,expires_at,state,state_changed_at,changes,previous_id,created_by,updated_by)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`),
			in.Game, in.Name, in.Version, in.Kind, in.Repo, in.CommitSHA, in.TaskID, in.Host, nullIfEmpty(in.Address), nullIfEmpty(in.SHA256),
			in.SizeBytes, now, in.ExpiresAt, WebBuildStateFirst, now, in.Changes, previous, by, by)
		if err != nil {
			return err
		}
		out.Build, err = s.readWebBuild(ctx, tx, id, now)
		return err
	})
	if err != nil {
		return WebBuildResult{}, err
	}
	return out, nil
}

// lockWebBuild locks one row and reads what a change is judged by.
func (s *Store) lockWebBuild(ctx context.Context, tx transaction, id int64) (state string, created time.Time, err error) {
	err = tx.QueryRow(ctx, s.q(
		"SELECT state,created_at FROM web_builds WHERE id=$1 FOR UPDATE",
		"SELECT state,created_at FROM web_builds WHERE id=? FOR UPDATE"), id).Scan(&state, &created)
	if errors.Is(err, ErrNoRows) {
		err = ErrWebBuildNotFound
	}
	return state, created, err
}

// SetWebBuildState moves a row to any state, except out of down. Going down
// drops the address in the same statement. Setting the state a row already has
// changes nothing.
func (s *Store) SetWebBuildState(ctx context.Context, id int64, state, by string, now time.Time) (WebBuild, error) {
	var out WebBuild
	if !slices.Contains(webBuildStates, state) {
		return out, invalidWebBuild("state")
	}
	now = now.UTC().Truncate(time.Microsecond)
	err := s.webBuildWrite(ctx, by, func(tx transaction) error {
		current, _, err := s.lockWebBuild(ctx, tx, id)
		if err != nil {
			return err
		}
		if current != state {
			if current == WebBuildStateDown {
				return ErrWebBuildDown
			}
			drop := ""
			if state == WebBuildStateDown {
				drop = ",address=NULL"
			}
			if _, err = tx.Exec(ctx, s.q(
				"UPDATE web_builds SET state=$1,state_changed_at=$2,updated_by=$3"+drop+" WHERE id=$4",
				"UPDATE web_builds SET state=?,state_changed_at=?,updated_by=?"+drop+" WHERE id=?"), state, now, by, id); err != nil {
				return err
			}
		}
		out, err = s.readWebBuild(ctx, tx, id, now)
		return err
	})
	if err != nil {
		return WebBuild{}, err
	}
	return out, nil
}

// RenewWebBuild gives a row that is not down a new address and expiry, after
// the same bytes were put up again. A renewal without an expiry has none.
func (s *Store) RenewWebBuild(ctx context.Context, id int64, in WebBuildRenewal, by string, now time.Time) (WebBuild, error) {
	var out WebBuild
	if !validWebAddress(in.Address) {
		return out, invalidWebBuild("address")
	}
	expires, ok := webBuildTime(in.ExpiresAt)
	if !ok {
		return out, invalidWebBuild("expires_at")
	}
	now = now.UTC().Truncate(time.Microsecond)
	err := s.webBuildWrite(ctx, by, func(tx transaction) error {
		if err := s.lockTx(ctx, tx, webBuildWriteLock); err != nil {
			return err
		}
		state, created, err := s.lockWebBuild(ctx, tx, id)
		if err != nil {
			return err
		}
		if state == WebBuildStateDown {
			return ErrWebBuildDown
		}
		if expires != nil && !expires.After(created) {
			return invalidWebBuild("expires_at")
		}
		if err = s.checkWebAddressFree(ctx, tx, in.Address, id); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, s.q(
			"UPDATE web_builds SET address=$1,expires_at=$2,updated_by=$3 WHERE id=$4",
			"UPDATE web_builds SET address=?,expires_at=?,updated_by=? WHERE id=?"), in.Address, expires, by, id); err != nil {
			return err
		}
		out, err = s.readWebBuild(ctx, tx, id, now)
		return err
	})
	if err != nil {
		return WebBuild{}, err
	}
	return out, nil
}
