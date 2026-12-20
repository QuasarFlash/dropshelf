package deploy

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/dropshelf/dropshelf/internal/access"
	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/retention"
	"github.com/dropshelf/dropshelf/internal/store"
)

var (
	ErrArchiveConflict = errors.New("the drop changed or expired, refresh and try again")
	ErrArchiveQuota    = errors.New("archive storage limit reached")
)

// CapacityError says how many bytes must be freed before the move can succeed.
type CapacityError struct {
	Kind    error
	Missing int64
}

func (e *CapacityError) Error() string { return fmt.Sprintf("%s: free %d bytes", e.Kind, e.Missing) }
func (e *CapacityError) Unwrap() error { return e.Kind }

// ArchiveRevision identifies what the confirmation showed. It never grants access.
// Changes to the time limit only affect new archives.
func ArchiveRevision(d *store.Drop, age time.Duration) string {
	if d.ArchivedAt != nil {
		age = 0
	}
	// A new draft can be returned before its first read from the store, which
	// keeps timestamps to the millisecond.
	var expiry any
	if d.ExpiresAt != nil {
		expiry = d.ExpiresAt.UnixMilli()
	}
	data, _ := json.Marshal([]any{d.ID, d.Slug, d.OwnerID, d.ArchiveGeneration, d.CurrentDeployID,
		d.RetentionDays, expiry, d.Visibility, d.ArchivedAt != nil, age})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// LockReviewed checks the row fields in the dashboard's archiveRevision after
// taking the write lock. A publish can change the version without changing
// the archive generation while a confirmed action waits for that lock.
func LockReviewed(ctx context.Context, repo store.DropRepo, expected *store.Drop) (*store.Drop, error) {
	d, err := repo.LockDrop(ctx, expected.ID)
	if err != nil {
		return nil, err
	}
	// The request already checked the configured time limit. Only the stored
	// fields can change while it waits for the lock.
	if ArchiveRevision(d, 0) != ArchiveRevision(expected, 0) {
		return nil, ErrArchiveConflict
	}
	return d, nil
}

func lifetimeEnded(d *store.Drop, now time.Time) bool {
	return (d.ExpiresAt != nil && !now.Before(*d.ExpiresAt)) || (d.ArchiveExpiresAt != nil && !now.Before(*d.ArchiveExpiresAt))
}

// ChangeArchive keeps the published version reference even while the host is offline.
// expected identifies the drop and the state the member saw in the confirmation.
func (s *Service) ChangeArchive(ctx context.Context, p auth.Principal, expected *store.Drop, archive bool) (*store.Drop, error) {
	if p.Kind == auth.KindToken || !access.CanAdminister(p, expected) {
		return nil, ErrForbidden
	}
	var result *store.Drop
	err := s.Store.Tx(ctx, func(tx store.Store) error {
		repo := tx.Drops()
		if err := repo.LockOwner(ctx, expected.OwnerID); err != nil {
			return err
		}
		d, err := LockReviewed(ctx, repo, expected)
		if err != nil {
			return err
		}
		now := s.Now()
		if (d.ArchivedAt != nil) == archive || lifetimeEnded(d, now) {
			return ErrArchiveConflict
		}
		owner, err := tx.Users().Get(ctx, d.OwnerID)
		if err != nil {
			return err
		}
		var at, deadline, expiry *time.Time
		var bytes int64
		if archive {
			busy, err := repo.ArchiveBusy(ctx, d.ID, now)
			if err != nil {
				return err
			}
			if busy {
				return ErrPending
			}
			bytes, err = repo.RetainedBytes(ctx, d.ID)
			if err != nil {
				return err
			}
			if max := s.MaxArchivedBytesPerUser; max > 0 && !owner.IsAdmin {
				stats, err := repo.OwnerStats(ctx, []string{owner.ID})
				if err != nil {
					return err
				}
				if room := max - stats[owner.ID].ArchivedBytes; bytes > room {
					return &CapacityError{ErrArchiveQuota, bytes - room}
				}
			}
		} else if !owner.IsAdmin {
			if err := s.checkRestore(ctx, tx, d); err != nil {
				return err
			}
		}
		// A quota query can have waited across the deadline.
		now = s.Now()
		if lifetimeEnded(d, now) {
			return ErrArchiveConflict
		}
		if archive {
			at = &now
			if s.ArchiveMaxAge > 0 {
				end := now.Add(s.ArchiveMaxAge)
				deadline = &end
			}
		} else {
			expiry = retention.FromDays(d.RetentionDays).ExpiresAt(now)
		}
		if err := repo.SetArchive(ctx, d.ID, at, deadline, expiry, bytes, now); err != nil {
			return err
		}
		result, err = repo.Get(ctx, d.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	if s.OnChange != nil {
		s.OnChange(result.Slug)
	}
	if s.OnServingChange != nil {
		s.OnServingChange(result.ID)
	}
	return result, nil
}

// An admin restoring for someone else spends that owner's slot and live bytes.
func (s *Service) checkRestore(ctx context.Context, tx store.Store, d *store.Drop) error {
	maxDrops, maxBytes, err := s.effectiveLimits(ctx, tx, d.OwnerID)
	if err != nil {
		return err
	}
	if maxDrops > 0 {
		count, err := tx.Drops().CountLiveByOwner(ctx, d.OwnerID)
		if err != nil {
			return err
		}
		if count >= maxDrops {
			return ErrDropLimit
		}
	}
	if d.CurrentDeployID == nil {
		return nil
	}
	pub, err := tx.Deploys().Get(ctx, *d.CurrentDeployID)
	if err != nil {
		return err
	}
	if pub.Status != store.DeployLive || pub.PurgedAt != nil || pub.DropID != d.ID {
		return ErrArchiveConflict
	}
	if maxBytes > 0 && pub.TotalBytes > 0 {
		used, err := tx.Drops().SumUsedBytesByOwner(ctx, d.OwnerID, d.ID)
		if err != nil {
			return err
		}
		if room := maxBytes - used; pub.TotalBytes > room {
			return &CapacityError{ErrByteQuota, pub.TotalBytes - room}
		}
	}
	return nil
}

// A file upload can spend minutes being prepared. Check the original generation
// inside the insert transaction so even a fast archive and restore cancels it.
func checkUploadGeneration(ctx context.Context, tx store.Store, expected *store.Drop) error {
	d, err := tx.Drops().LockDrop(ctx, expected.ID)
	if err != nil {
		return err
	}
	if d.ArchivedAt != nil || d.ArchiveGeneration != expected.ArchiveGeneration || d.OwnerID != expected.OwnerID {
		return ErrMoved
	}
	return nil
}
