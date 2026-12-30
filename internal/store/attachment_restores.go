package store

import (
	"context"
	"crypto/rand"
	"errors"
	"log"
	"strings"
	"time"
)

var ErrRestoreClaimLost = errors.New("restore_claim_lost")

type RestoreStatus struct {
	SHA256      string     `json:"sha256"`
	State       string     `json:"state"`
	RequestedBy string     `json:"requested_by,omitempty"`
	RequestedAt time.Time  `json:"requested_at,omitzero"`
	Attempts    int        `json:"attempts"`
	Reason      string     `json:"reason,omitempty"`
	UpdatedAt   time.Time  `json:"updated_at,omitzero"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
}

type RestoreClaim struct {
	RestoreStatus
	Nonce        string     `json:"nonce"`
	LeaseUntil   *time.Time `json:"lease_until"`
	Location     string     `json:"location"`
	SizeBytes    int64      `json:"size_bytes"`
	MIME         string     `json:"mime"`
	OriginalName string     `json:"original_name"`
}

func (s *Store) lockRestore(ctx context.Context, tx transaction, sha string) (RestoreClaim, error) {
	x := RestoreClaim{RestoreStatus: RestoreStatus{SHA256: sha}}
	err := tx.QueryRow(ctx, s.orderSQL(`SELECT state,requested_by,requested_at,attempts,reason,updated_at,finished_at,lease_nonce,lease_until FROM attachment_restores WHERE sha256=$1 FOR UPDATE`), sha).Scan(&x.State, &x.RequestedBy, &x.RequestedAt, &x.Attempts, &x.Reason, &x.UpdatedAt, &x.FinishedAt, &x.Nonce, &x.LeaseUntil)
	if errors.Is(err, ErrNoRows) {
		return x, nil
	}
	return x, err
}

// A claim searches without holding queue locks. Recheck its eligibility
// under both locks, including after a competing worker has committed.
func (s *Store) withRestore(ctx context.Context, sha string, move func(transaction, Attachment, RestoreClaim) error) error {
	if !ValidSHA256(sha) {
		return invalidTask("invalid restore digest")
	}
	return s.retryTx(ctx, func() error {
		tx, release, err := s.begin(ctx)
		if err != nil {
			return err
		}
		defer release()
		defer tx.Rollback(ctx)
		a := Attachment{SHA256: sha}
		err = tx.QueryRow(ctx, s.orderSQL(`SELECT archived_at,hot_deleted_at,archive_location,size_bytes,mime,original_name FROM attachments WHERE sha256=$1 FOR UPDATE`), sha).Scan(&a.ArchivedAt, &a.HotDeletedAt, &a.ArchiveLocation, &a.SizeBytes, &a.MIME, &a.OriginalName)
		if errors.Is(err, ErrNoRows) {
			return ErrAttachmentNotFound
		}
		if err != nil {
			return err
		}
		x, err := s.lockRestore(ctx, tx, sha)
		if err != nil {
			return err
		}
		if err = move(tx, a, x); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
}

func (s *Store) RestoreStatus(ctx context.Context, sha string) (RestoreStatus, error) {
	var out RestoreStatus
	err := s.withRestore(ctx, sha, func(_ transaction, a Attachment, x RestoreClaim) error {
		out = x.RestoreStatus
		if a.ArchivedAt == nil && out.State == "" {
			out.State = "hot"
		}
		if out.State == "" {
			return ErrAttachmentNotFound
		}
		return nil
	})
	return out, err
}

func (s *Store) RequestRestore(ctx context.Context, sha, actor string) (RestoreStatus, error) {
	if !ValidSHA256(sha) || !ValidActor(actor) {
		return RestoreStatus{}, invalidTask("invalid restore request")
	}
	var out RestoreStatus
	var requested bool
	err := s.withRestore(ctx, sha, func(tx transaction, a Attachment, x RestoreClaim) error {
		requested = false
		out = x.RestoreStatus
		switch {
		case a.ArchivedAt == nil:
			out = RestoreStatus{SHA256: sha, State: "hot"}
			return nil
		case a.HotDeletedAt == nil:
			return ErrAttachmentArchived
		case x.State == "waiting" || x.State == "copying":
			return nil
		}
		now := time.Now().UTC().Truncate(time.Microsecond)
		out = RestoreStatus{SHA256: sha, State: "waiting", RequestedBy: actor, RequestedAt: now, UpdatedAt: now}
		requested = true
		if x.State == "" {
			_, err := tx.Exec(ctx, s.orderSQL(`INSERT INTO attachment_restores (sha256,state,requested_by,requested_at,attempts,lease_nonce,reason,updated_at) VALUES ($1,'waiting',$2,$3,0,'','',$4)`), sha, actor, now, now)
			return err
		}
		_, err := tx.Exec(ctx, s.orderSQL(`UPDATE attachment_restores SET state='waiting',requested_by=$1,requested_at=$2,attempts=0,lease_nonce='',lease_until=NULL,reason='',updated_at=$3,finished_at=NULL WHERE sha256=$4`), actor, now, now, sha)
		return err
	})
	if err == nil && requested {
		log.Printf("attachment.restore_requested sha256=%s requested_by=%q", sha, actor)
		s.restoreMu.Lock()
		if s.restoreWake != nil {
			close(s.restoreWake)
			s.restoreWake = nil
		}
		s.restoreMu.Unlock()
	}
	return out, err
}

// Subscribe before checking the queue, so a request between SELECT and
// sleep cannot be missed. Other processes are observed by the periodic poll.
func (s *Store) RestoreWake() <-chan struct{} {
	s.restoreMu.Lock()
	defer s.restoreMu.Unlock()
	if s.restoreWake == nil {
		s.restoreWake = make(chan struct{})
	}
	return s.restoreWake
}

func (s *Store) finishRestore(ctx context.Context, tx transaction, sha, state, reason string, now time.Time) error {
	_, err := tx.Exec(ctx, s.orderSQL(`UPDATE attachment_restores SET state=$1,reason=$2,lease_until=NULL,updated_at=$3,finished_at=$4 WHERE sha256=$5`), state, reason, now, now, sha)
	return err
}

func (s *Store) ClaimRestore(ctx context.Context, worker string) (*RestoreClaim, error) {
	if !validText(worker, 128) || strings.TrimSpace(worker) == "" {
		return nil, invalidTask("invalid restore worker")
	}
	for {
		var sha string
		err := s.db().QueryRow(ctx, s.orderSQL(`SELECT sha256 FROM attachment_restores WHERE state='waiting' OR (state='copying' AND lease_until <= $1) ORDER BY requested_at,sha256 LIMIT 1`), time.Now().UTC()).Scan(&sha)
		if errors.Is(err, ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		var claim *RestoreClaim
		var terminal string
		err = s.withRestore(ctx, sha, func(tx transaction, a Attachment, x RestoreClaim) error {
			claim, terminal = nil, ""
			now := time.Now().UTC().Truncate(time.Microsecond)
			if x.State != "waiting" && (x.State != "copying" || x.LeaseUntil == nil || x.LeaseUntil.After(now)) {
				return nil
			}
			if a.ArchivedAt == nil {
				terminal = "done"
				return s.finishRestore(ctx, tx, sha, terminal, "", now)
			}
			if x.Attempts >= 5 {
				terminal = "failed"
				return s.finishRestore(ctx, tx, sha, terminal, "attempts_exhausted", now)
			}
			until := now.Add(10 * time.Minute)
			x.State, x.Attempts, x.Nonce, x.LeaseUntil, x.UpdatedAt = "copying", x.Attempts+1, rand.Text(), &until, now
			x.Location, x.SizeBytes, x.MIME, x.OriginalName = a.ArchiveLocation, a.SizeBytes, a.MIME, a.OriginalName
			claim = &x
			_, err := tx.Exec(ctx, s.orderSQL(`UPDATE attachment_restores SET state='copying',attempts=$1,lease_nonce=$2,lease_until=$3,updated_at=$4 WHERE sha256=$5`), x.Attempts, x.Nonce, until, now, sha)
			return err
		})
		if err != nil {
			return nil, err
		}
		switch terminal {
		case "done":
			log.Printf("attachment.restore_done sha256=%s", sha)
		case "failed":
			log.Printf("attachment.restore_failed sha256=%s reason=%q", sha, "attempts_exhausted")
		}
		if claim != nil {
			log.Printf("attachment.restore_claimed sha256=%s worker=%q attempts=%d", sha, worker, claim.Attempts)
			return claim, nil
		}
	}
}

func (s *Store) FailRestore(ctx context.Context, sha, nonce, reason string) error {
	// Stable failure codes from internal/attachmentarchive/restore.go.
	switch reason {
	case "not_found", "lookup_failed", "location_refused", "manifest_failed", "file_mismatch", "read_failed", "read_timeout", "restore_refused", "file_too_large":
	default:
		return invalidTask("invalid restore reason")
	}
	err := s.withRestore(ctx, sha, func(tx transaction, a Attachment, x RestoreClaim) error {
		if a.ArchivedAt == nil || x.State != "copying" || x.Nonce != nonce {
			return ErrRestoreClaimLost
		}
		return s.finishRestore(ctx, tx, sha, "failed", reason, time.Now().UTC())
	})
	if err == nil {
		log.Printf("attachment.restore_failed sha256=%s reason=%q", sha, reason)
	}
	return err
}

type RestoreStats struct {
	Waiting, Copying, Failed int64
	OldestWaitingSeconds     float64
}

func (s *Store) RestoreStats(ctx context.Context) (RestoreStats, error) {
	var v RestoreStats
	var oldest *time.Time
	err := s.db().QueryRow(ctx, `SELECT COUNT(CASE WHEN state='waiting' THEN 1 END), COUNT(CASE WHEN state='copying' THEN 1 END), COUNT(CASE WHEN state='failed' THEN 1 END), MIN(CASE WHEN state='waiting' THEN requested_at END) FROM attachment_restores WHERE state IN ('waiting','copying','failed')`).Scan(&v.Waiting, &v.Copying, &v.Failed, &oldest)
	if oldest != nil {
		v.OldestWaitingSeconds = max(0, time.Now().UTC().Sub(*oldest).Seconds())
	}
	return v, err
}

// RestoreWrite publishes verified bytes only while the generation and
// queue lease are locked. Write must rewind its source on transaction retry.
type RestoreWrite struct {
	Nonce string
	Hold  time.Duration
	Write func(context.Context) error
}

func (s *Store) WriteRestore(ctx context.Context, a Attachment, storageCap, putCap int64, w RestoreWrite) error {
	if w.Write == nil || w.Hold < time.Hour {
		return invalidTask("invalid restore write")
	}
	a.Restore = a.RestoreGeneration()
	a.RefKind, a.RefID = "none", ""
	err := s.retryTx(ctx, func() error {
		_, _, err := s.putAttachmentOnce(ctx, a, storageCap, putCap, nil, &w)
		return err
	})
	switch {
	case err == nil:
		log.Printf("attachment.restore_done sha256=%s", a.SHA256)
	case errors.Is(err, ErrAttachmentPutCap), errors.Is(err, ErrAttachmentStorageCap):
		log.Printf("attachment.restore_failed sha256=%s reason=%q", a.SHA256, err.Error())
	}
	return err
}
