package attachments

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
)

const DefaultRestoreHold = 7 * 24 * time.Hour

func RestoreHoldFromEnv() (time.Duration, error) {
	raw := strings.TrimSpace(os.Getenv("HANDOFFKEEP_ATTACH_RESTORE_HOLD"))
	if raw == "" {
		return DefaultRestoreHold, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < time.Hour {
		return 0, fmt.Errorf("HANDOFFKEEP_ATTACH_RESTORE_HOLD: want a duration of at least 1h")
	}
	return d, nil
}

// RestoreContent spools once so a database retry can rewind without a
// second body buffer. Only the locked store callback can publish the bytes.
func (m *Manager) RestoreContent(ctx context.Context, sha, nonce string, body io.Reader) error {
	if !m.Enabled {
		return ErrDisabled
	}
	if !store.ValidSHA256(sha) {
		return store.ErrAttachmentNotFound
	}
	a, ok, err := m.Store.GetAttachment(ctx, sha)
	if err != nil {
		return err
	}
	if !ok {
		return store.ErrAttachmentNotFound
	}
	if a.SizeBytes > 256<<20 {
		return ErrTooLarge
	}
	f, err := os.CreateTemp("", "hk-fetch-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(body, a.SizeBytes+1))
	if err != nil {
		return err
	}
	if n != a.SizeBytes || hex.EncodeToString(h.Sum(nil)) != sha {
		return store.ErrAttachmentArchiveMismatch
	}
	hold := m.RestoreHold
	if hold == 0 {
		hold = DefaultRestoreHold
	}
	a.ObjectLocation = ObjectLocation(m.Config)
	db, ok := m.Store.(interface {
		WriteRestore(context.Context, store.Attachment, int64, int64, store.RestoreWrite) error
	})
	if !ok {
		return ErrDisabled
	}
	return db.WriteRestore(ctx, a, m.Config.StorageCap, m.Config.PutCap, store.RestoreWrite{Nonce: nonce, Hold: hold, Write: func(ctx context.Context) error {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		if err := m.Objects.Put(ctx, key(sha), f, n, a.MIME); err != nil {
			return fmt.Errorf("%w: %v", ErrObjectStore, err)
		}
		return nil
	}})
}
