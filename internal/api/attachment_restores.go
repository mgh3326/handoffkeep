package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/attachments"
	"github.com/mgh3326/handoffkeep/internal/store"
)

func (s Server) restore(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.auth(w, r)
	if !ok {
		return
	}
	defer r.Body.Close()
	sha := r.PathValue("sha")
	if !store.ValidSHA256(sha) {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	m := s.Service.Attachments
	if m == nil || !m.Enabled {
		appErr(w, r, attachments.ErrDisabled)
		return
	}
	ctx := r.Context()
	db := s.Service.Store
	var err error
	switch {
	case r.Method == http.MethodPut:
		err = m.RestoreContent(ctx, sha, r.Header.Get("X-HK-Restore-Nonce"), r.Body)
	case strings.HasSuffix(r.Pattern, "/fail"):
		var in struct {
			Nonce  string `json:"nonce"`
			Reason string `json:"reason"`
		}
		if err = decode(r, &in, bodySmall); err == nil {
			err = db.FailRestore(ctx, sha, in.Nonce, in.Reason)
		}
	default:
		var out store.RestoreStatus
		code := http.StatusOK
		if r.Method == http.MethodPost {
			out, err = db.RequestRestore(ctx, sha, actor)
			if out.State != "hot" {
				code = http.StatusAccepted
			}
		} else {
			out, err = db.RestoreStatus(ctx, sha)
		}
		if err == nil {
			jsonOut(w, code, out)
			return
		}
	}
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, map[string]bool{"ok": true})
}

type restoreQueue interface {
	RestoreWake() <-chan struct{}
	ClaimRestore(context.Context, string) (*store.RestoreClaim, error)
}

func waitRestore(ctx context.Context, stop <-chan struct{}, db restoreQueue, worker string, wait time.Duration) (*store.RestoreClaim, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if stop != nil {
		go func() {
			select {
			case <-stop:
				cancel()
			case <-ctx.Done():
			}
		}()
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// A concurrent wake and deadline must not start another database look.
		if wait > 0 {
			select {
			case <-deadline.C:
				return nil, nil
			default:
			}
		}
		wake := db.RestoreWake()
		claim, err := db.ClaimRestore(ctx, worker)
		if err != nil || claim != nil || wait == 0 {
			return claim, err
		}
		poll := time.NewTimer(5 * time.Second)
		select {
		case <-ctx.Done():
			poll.Stop()
			return nil, ctx.Err()
		case <-deadline.C:
			poll.Stop()
			return nil, nil
		case <-wake:
			poll.Stop()
		case <-poll.C:
		}
	}
}

func (s Server) restoreClaim(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	defer r.Body.Close()
	var in struct {
		Worker      string `json:"worker"`
		WaitSeconds int    `json:"wait_seconds"`
	}
	if err := decode(r, &in, bodySmall); err != nil {
		appErr(w, r, err)
		return
	}
	if in.WaitSeconds < 0 || in.WaitSeconds > 25 {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	if s.Service.Attachments == nil || !s.Service.Attachments.Enabled {
		appErr(w, r, attachments.ErrDisabled)
		return
	}
	claim, err := waitRestore(r.Context(), s.RestoreStop, s.Service.Store, in.Worker, time.Duration(in.WaitSeconds)*time.Second)
	if err != nil {
		appErr(w, r, err)
		return
	}
	if claim == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	jsonOut(w, http.StatusOK, claim)
}
