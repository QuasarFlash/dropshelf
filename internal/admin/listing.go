package admin

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/dropshelf/dropshelf/internal/store"
)

// maxListingReason is how long a reason for denying a listing may be.
const maxListingReason = 500

// DenyListing stops a query that a drop lists from being offered to members' agents, with a
// reason the drop's managers read. The drop's page is not touched: the query runs there as it
// did. The denial is the drop's and the query's name's, so it holds through later versions that
// list the name. store.ErrNotFound when listed queries are off, there is no such drop, or its
// live version has no query of that name.
func (s *Service) DenyListing(ctx context.Context, a Actor, slug, name, reason string) error {
	drop, err := s.listingDrop(ctx, slug)
	if err != nil {
		return err
	}
	if reason = strings.TrimSpace(reason); utf8.RuneCountInString(reason) > maxListingReason {
		return inputErr("A reason is at most %d characters.", maxListingReason)
	}
	if drop.CurrentDeployID == nil {
		return store.ErrNotFound
	}
	if _, err := s.Store.Connectors().DeployQuery(ctx, *drop.CurrentDeployID, name); err != nil {
		return err
	}
	if err := s.Store.Connectors().DenyListing(ctx, drop.ID, name, a.UserID, reason, s.Now()); err != nil {
		return err
	}
	// The reason is the admin's own words and is not logged, as a query's note is not.
	s.event(a, "query.listing.deny", "drop", drop.Slug, map[string]any{"query": name})
	return nil
}

// AllowListing takes a denial back. Allowing what is not denied changes nothing and logs nothing.
func (s *Service) AllowListing(ctx context.Context, a Actor, slug, name string) error {
	drop, err := s.listingDrop(ctx, slug)
	if err != nil {
		return err
	}
	denied, err := s.Store.Connectors().ListingDenied(ctx, drop.ID, name)
	if err != nil || !denied {
		return err
	}
	if err := s.Store.Connectors().AllowListing(ctx, drop.ID, name); err != nil {
		return err
	}
	s.event(a, "query.listing.allow", "drop", drop.Slug, map[string]any{"query": name})
	return nil
}

func (s *Service) listingDrop(ctx context.Context, slug string) (*store.Drop, error) {
	if err := s.needConnectors(); err != nil {
		return nil, err
	}
	if !s.ListedQueries {
		return nil, store.ErrNotFound
	}
	return s.Store.Drops().GetBySlug(ctx, slug)
}
