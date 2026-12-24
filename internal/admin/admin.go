// Package admin is every operation an admin or an operator performs on members and on drops they
// do not own (design 2026-09-25 section 6.1). The API's /admin routes and the server binary's
// toolbox are both thin adapters over it, so neither can skip a rule or an event line.
package admin

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/connector/mcpkind"
	"github.com/dropshelf/dropshelf/internal/deploy"
	"github.com/dropshelf/dropshelf/internal/obs"
	"github.com/dropshelf/dropshelf/internal/retention"
	"github.com/dropshelf/dropshelf/internal/store"
)

// Actor is who is making the change, as an argument and never from a context: the toolbox has no
// request to plant one in, and a service that reads its caller from the context cannot be tested
// without a fake request.
type Actor struct {
	Kind      string // obs.ActorUser or obs.ActorOperator
	UserID    string // empty for an operator
	Source    string // obs.SourceWeb, SourceAPI, SourceMCP or SourceCLI
	RequestID string // empty outside HTTP
	IP        string
	UserAgent string
	Host      string // the pod's hostname, for an operator
}

// principal is the actor as the deploy service's storage quota check sees it, which is the only
// thing that check reads it for. Every caller of this service is an admin or an operator, and an
// admin's uploads are exempt from the quota, so a version one of them publishes for a member is not
// refused for the member's quota either. Transfers are unchecked for the same reason.
func (a Actor) principal() auth.Principal {
	return auth.Principal{UserID: a.UserID, Admin: true}
}

var (
	ErrLastAdmin = errors.New("admin: the last enabled admin cannot be disabled")
	// ErrSelfDisable is an admin disabling their own account, which is refused whether or not
	// another admin is enabled. It is its own error because the API answers it in its own words.
	ErrSelfDisable = errors.New("admin: an admin cannot disable their own account")
	// ErrSameOwner is a TransferAll to the member the drops already belong to: a usage error, and
	// refused before anything moves.
	ErrSameOwner = errors.New("admin: the drops already belong to that member")
)

// lastAdminLock is the key the last-enabled-admin rule serialises on. It is DropRepo.LockOwner's
// transaction-scoped lock under a name no user id takes (ids are ULIDs, which have no colon), so it
// excludes one disable against another and nothing else; a hash collision with a real owner would
// cost that owner a short wait and could not admit anything.
const lastAdminLock = "admin:last-enabled-admin"

// transferPage is how many drops TransferAll moves per listing.
const transferPage = 100

type Service struct {
	Store   store.Store
	Deploys *deploy.Service
	Log     *slog.Logger
	Now     func() time.Time
	// OnUserChange invalidates this replica's session cache after a user row changes. The HTTP
	// surface passes it; the toolbox passes nil, because it runs in its own process and the 30
	// second bound the v0 design gives for every other replica covers it.
	OnUserChange func(userID string)

	// Connectors is the connectors runtime, nil when they are off; ConnectorDefaults are what a new
	// source starts with. Invalidate announces a change to every replica; nil uses connector.Notify
	// on the store.
	Connectors        *connector.Runtime
	ConnectorDefaults config.ConnectorDefaults
	Invalidate        func(ctx context.Context, inv connector.Invalidation) error
	// MCP makes calls on sources that are MCP servers and holds members' connections to them; nil
	// when connectors are off. PublicURL is the dashboard's address.
	MCP *mcpkind.Client
	// ListedQueries is whether a query a drop lists can be found and asked through the API.
	ListedQueries bool
	PublicURL     string
	// Rechecks is the scope re-check bookkeeping, shared by copies of the service; nil makes one.
	Rechecks *Rechecks
	// RetryDelay is how long a re-check that blocked queries it could not check waits before it tries
	// again in the background; zero is a minute. Each try waits twice as long, three tries at most.
	RetryDelay time.Duration
	// testBeforeWrite, set by a test, runs in a re-check after it has decided and before it writes.
	testBeforeWrite func()
}

// log is the logger the event lines go to. A Service built without one still writes them, to the
// default logger, rather than panicking in the middle of a write that has already committed; the
// API's handlers make the same choice for the same reason.
func (s *Service) log() *slog.Logger {
	if s.Log == nil {
		return slog.Default()
	}
	return s.Log
}

// dropEvent is event for a drop: target kind drop, and the drop's type in the details (design
// 2026-10-02 section 4.8).
func (s *Service) dropEvent(a Actor, name string, d *store.Drop, details map[string]any) {
	if details == nil {
		details = map[string]any{}
	}
	details["type"] = d.Type
	s.event(a, name, "drop", d.Slug, details)
}

// Event writes one event line for an admin action, as every method of the service does.
func (s *Service) Event(a Actor, name, targetKind, target string, details map[string]any) {
	s.event(a, name, targetKind, target, details)
}

func (s *Service) event(a Actor, name, targetKind, target string, details map[string]any) {
	if a.Host != "" {
		if details == nil {
			details = map[string]any{}
		}
		details["host"] = a.Host
	}
	obs.LogEvent(s.log(), obs.Event{Name: name, ActorKind: a.Kind, ActorID: a.UserID, Source: a.Source,
		TargetKind: targetKind, Target: target, RequestID: a.RequestID, IP: a.IP, UserAgent: a.UserAgent, Details: details})
}

// userChanged tells the session cache. It runs after the row is committed, because invalidating
// first would let a read already in flight seed the cache with the old row, and it runs on every
// successful call, a repeat included: an invalidation that changes nothing is cheap, and the API has
// always answered a repeat that way.
func (s *Service) userChanged(userID string) {
	if s.OnUserChange != nil {
		s.OnUserChange(userID)
	}
}

// dropChanged tells the drop host, which caches the drop row by slug.
func (s *Service) dropChanged(slug string) {
	if s.Deploys.OnChange != nil {
		s.Deploys.OnChange(slug)
	}
}

// DisableUser stops a member's sessions and tokens. The one rule: the last enabled admin stays
// enabled, from either surface, because a locked-out instance has no way back in. An admin disabling
// themselves is refused before that rule is consulted, even with other admins enabled.
//
// The rule is a count and a write, and it holds only if no other disable commits between them. So
// both are in one transaction behind lastAdminLock: two admins disabling each other at once would
// otherwise each count the other as enabled, and on Postgres, whose transactions are READ COMMITTED,
// counting inside the transaction does not stop that by itself. The second disable waits at the
// lock, and its count then sees the first one's commit.
func (s *Service) DisableUser(ctx context.Context, a Actor, userID string) (*store.User, error) {
	if a.UserID != "" && a.UserID == userID {
		return nil, ErrSelfDisable
	}
	var u *store.User
	changed := false
	err := s.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.Drops().LockOwner(ctx, lastAdminLock); err != nil {
			return err
		}
		var err error
		if u, err = tx.Users().Get(ctx, userID); err != nil {
			return err
		}
		if u.DisabledAt != nil {
			return nil // nothing changes, so it is not an event
		}
		if u.IsAdmin {
			users, err := tx.Users().List(ctx)
			if err != nil {
				return err
			}
			enabled := 0
			for _, other := range users {
				if other.IsAdmin && other.DisabledAt == nil && other.ID != u.ID {
					enabled++
				}
			}
			if enabled == 0 {
				return ErrLastAdmin
			}
		}
		now := s.Now()
		if err := tx.Users().SetDisabled(ctx, u.ID, &now); err != nil {
			return err
		}
		// A disable is a sign-out too: every session and drop cookie issued before now is refused
		// from here on, within the cache windows, rather than at the cookies' expiry.
		if err := tx.Users().SetSessionsValidAfter(ctx, u.ID, now); err != nil {
			return err
		}
		u.DisabledAt = &now
		changed = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.userChanged(u.ID)
	if changed {
		s.event(a, "user.disable", "user", u.ID, map[string]any{"email": u.Email})
	}
	return u, nil
}

// EnableUser re-enables a member. It needs no lock: enabling can only add to the admins the rule
// above counts.
func (s *Service) EnableUser(ctx context.Context, a Actor, userID string) (*store.User, error) {
	u, err := s.Store.Users().Get(ctx, userID)
	if err != nil {
		return nil, err
	}
	changed := u.DisabledAt != nil
	if changed {
		if err := s.Store.Users().SetDisabled(ctx, u.ID, nil); err != nil {
			return nil, err
		}
		u.DisabledAt = nil
	}
	s.userChanged(u.ID)
	if changed {
		s.event(a, "user.enable", "user", u.ID, map[string]any{"email": u.Email})
	}
	return u, nil
}

// TransferDrop gives a live drop to another member, who must exist. It names the new owner, so it
// cannot leave a drop ownerless, and nothing else moves ownership.
func (s *Service) TransferDrop(ctx context.Context, a Actor, slug, toUserID string) (*store.Drop, error) {
	drop, err := s.Store.Drops().Reserved(ctx, slug)
	if err != nil {
		return nil, err
	}
	return s.TransferConfirmed(ctx, a, drop, toUserID)
}

// TransferConfirmed uses the drop the admin reviewed. The move is not checked against the recipient's drop cap or storage quota. It is an admin action,
// as an admin's own uploads are exempt, and refusing a TransferAll halfway through an offboarding
// is worse than a recipient left over quota: the admin panel shows each member's live bytes, so the
// admin sees the result, and the recipient's next upload is refused until they delete something.
func (s *Service) TransferConfirmed(ctx context.Context, a Actor, drop *store.Drop, toUserID string) (*store.Drop, error) {
	if _, err := s.Store.Users().Get(ctx, toUserID); err != nil {
		return nil, err
	}
	return s.move(ctx, a, drop, toUserID)
}

// move is transfer once the recipient is known to exist. TransferAll checks that once and not once
// per drop.
func (s *Service) move(ctx context.Context, a Actor, drop *store.Drop, toUserID string) (*store.Drop, error) {
	from := drop.OwnerID
	err := s.Store.Tx(ctx, func(tx store.Store) error {
		repo := tx.Drops()
		current, err := deploy.LockReviewed(ctx, repo, drop)
		if err != nil {
			return err
		}
		if err = repo.SetOwner(ctx, current.ID, toUserID, s.Now()); err != nil {
			return err
		}
		drop, err = repo.Get(ctx, current.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.dropChanged(drop.Slug) // the drop host caches the row, and the owner is in it
	s.dropEvent(a, "drop.transfer", drop, map[string]any{"from": from, "to": toUserID})
	return drop, nil
}

// TransferAll moves every live drop one member owns to another, one transfer and one event each,
// and returns the slugs moved. Offboarding is the use: disable, then transfer. A recipient that does
// not exist, or that is the member the drops came from, is refused before anything moves.
func (s *Service) TransferAll(ctx context.Context, a Actor, fromUserID, toUserID string) ([]string, error) {
	if fromUserID == toUserID {
		return nil, ErrSameOwner
	}
	if _, err := s.Store.Users().Get(ctx, toUserID); err != nil {
		return nil, err
	}
	var moved []string
	for {
		// Always the first page, never a cursor: every transfer takes its drop out of fromUserID's
		// listing, so what was the next page is the first page by the time it is asked for. That is
		// also why a transfer to fromUserID itself is refused above; it would never empty the listing.
		page, err := s.Store.Drops().ListByOwner(ctx, fromUserID, store.ListOptions{Limit: transferPage, State: store.StateAll})
		if err != nil {
			return moved, err
		}
		for i := range page.Items {
			if _, err := s.move(ctx, a, &page.Items[i], toUserID); err != nil {
				return moved, err
			}
			moved = append(moved, page.Items[i].Slug)
		}
		if page.NextCursor == "" {
			return moved, nil
		}
	}
}

// ForceDelete releases the name of an active or archived drop from the toolbox.
func (s *Service) ForceDelete(ctx context.Context, a Actor, slug string) error {
	drop, err := s.Store.Drops().Reserved(ctx, slug)
	if err != nil {
		return err
	}
	return s.DeleteConfirmed(ctx, a, drop)
}

// DeleteConfirmed keeps the drop identity checked by a dashboard confirmation.
func (s *Service) DeleteConfirmed(ctx context.Context, a Actor, drop *store.Drop) error {
	if err := s.Deploys.Delete(ctx, drop); err != nil {
		return err
	}
	s.dropEvent(a, "admin.force_delete", drop, map[string]any{"owner": drop.OwnerID})
	return nil
}

// Publish makes one of a drop's versions the live one, through the deploy service's Publish and so
// through every refusal it makes, and returns the deploy it resolved, as read before the publish.
// store.ErrNotFound when the drop has no such version.
func (s *Service) Publish(ctx context.Context, a Actor, slug string, version int, force bool) (*store.Deploy, error) {
	drop, err := s.Store.Drops().GetBySlug(ctx, slug)
	if err != nil {
		return nil, err
	}
	d, err := s.Store.Deploys().DeployByVersion(ctx, drop.ID, version)
	if err != nil {
		return nil, err
	}
	if err := s.Deploys.Publish(ctx, a.principal(), drop, d.ID, force); err != nil {
		return nil, err
	}
	s.dropEvent(a, "drop.publish", drop, map[string]any{"deploy": d.ID, "version": d.Version})
	return d, nil
}

// SetRetention changes a drop's retention through the field-scoped write the API's drop PATCH uses,
// so it cannot carry a stale copy of any other column. The caller parses the policy through the
// instance's retention rules, as the API does, so an operator cannot keep a drop forever on an
// instance that forbids it either.
func (s *Service) SetRetention(ctx context.Context, a Actor, slug string, p retention.Policy) error {
	drop, err := s.Store.Drops().GetBySlug(ctx, slug)
	if err != nil {
		return err
	}
	_, err = s.SetRetentionConfirmed(ctx, a, drop, p)
	return err
}

// SetRetentionConfirmed starts the new lifetime when the reviewed drop is locked.
func (s *Service) SetRetentionConfirmed(ctx context.Context, a Actor, drop *store.Drop, p retention.Policy) (*store.Drop, error) {
	var updated *store.Drop
	err := s.Store.Tx(ctx, func(tx store.Store) error {
		repo := tx.Drops()
		current, err := deploy.LockReviewed(ctx, repo, drop)
		if err != nil {
			return err
		}
		now := s.Now()
		if current.ArchivedAt != nil || (current.ExpiresAt != nil && !now.Before(*current.ExpiresAt)) {
			return deploy.ErrArchiveConflict
		}
		if err := repo.SetRetention(ctx, current.ID, p.Days, p.ExpiresAt(now), now); err != nil {
			return err
		}
		updated, err = repo.Get(ctx, current.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.dropChanged(drop.Slug)
	s.dropEvent(a, "drop.retention", drop, map[string]any{"from": retention.FromDays(drop.RetentionDays).String(), "to": p.String()})
	return updated, nil
}

// SetVisibility changes a drop's visibility through the field-scoped write the API's drop PATCH
// uses. deploy.ErrInvalidVisibility for a value that is not one, before anything is read.
func (s *Service) SetVisibility(ctx context.Context, a Actor, slug, visibility string) error {
	if err := s.Deploys.CheckVisibility(visibility); err != nil {
		return err
	}
	drop, err := s.Store.Drops().GetBySlug(ctx, slug)
	if err != nil {
		return err
	}
	// The rule the API's PATCH keeps: a drop whose live version runs under a restricted-only grant
	// stays restricted or private (grants addendum 10). *RestrictedGrantError when it would not.
	if s.Connectors != nil {
		if err := s.VisibilityAllowed(ctx, drop, visibility); err != nil {
			return err
		}
	}
	if err := s.Store.Drops().SetVisibility(ctx, drop.ID, visibility, s.Now()); err != nil {
		return err
	}
	s.dropChanged(drop.Slug)
	// An empty stored visibility reads as public, as it does in the API's representation.
	from := drop.Visibility
	if from == "" {
		from = store.VisibilityPublic
	}
	s.dropEvent(a, "drop.visibility", drop, map[string]any{"from": from, "to": visibility})
	return nil
}

// RevokeToken revokes any member's token. A bearer request reads the token row, so it stops at once
// on every replica and there is no cache to tell. store.ErrNotFound when it is already gone.
func (s *Service) RevokeToken(ctx context.Context, a Actor, tokenID string) error {
	if err := s.Store.Tokens().Revoke(ctx, tokenID); err != nil {
		return err
	}
	s.event(a, "token.revoke", "token", tokenID, nil)
	return nil
}
