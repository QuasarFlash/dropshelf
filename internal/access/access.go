// Package access holds the three decisions every layer makes about a drop: who may see it, who may
// edit it and who may administer it (design 2026-10-04 section 7). The API, the drop host and the
// deploy service all call these rather than carrying a copy of the rule.
package access

import (
	"context"

	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/store"
)

// CanAdminister reports whether p may change who can see the drop, add or remove people, change a
// role, or delete the drop: the owner and admins (design 2026-10-04 section 7). No grant confers it.
//
// An empty UserID is nobody, so it matches no owner. The drop host hands this function the zero
// principal for an anonymous visitor, and a Drop literal built in a handler or restored from an
// older row can carry an empty OwnerID, so a bare equality would make those two empties an owner.
func CanAdminister(p auth.Principal, drop *store.Drop) bool {
	if p.Admin {
		return true
	}
	return p.UserID != "" && p.UserID == drop.OwnerID
}

// CanEdit reports whether p may deploy, publish, rename, change retention and manage the drop's
// data: CanAdminister, or a resolved editor grant. It implies CanView.
//
// A denial is (false, nil), and an error means the grants table could not be read, with false
// beside it so a caller that reads the boolean first still shuts the door.
func CanEdit(ctx context.Context, grants store.GrantRepo, p auth.Principal, drop *store.Drop) (bool, error) {
	if drop.ArchivedAt != nil {
		return false, nil
	}
	if CanAdminister(p, drop) {
		return true, nil
	}
	// A private drop is its owner's alone for now: an editor's grant waits (design 2026-10-18 section 4).
	if drop.Visibility == store.VisibilityPrivate {
		return false, nil
	}
	role, err := roleOf(ctx, grants, p, drop)
	if err != nil {
		return false, err
	}
	return role == store.RoleEditor, nil
}

// CanView is design 2026-10-04 section 4, private added 2026-10-18 section 4: a public drop is open
// to every member without a read, a private one to its owner and admins alone without a read, and
// otherwise a resolved grant of either role decides, beside the owner and admins. An empty visibility
// is public: it is what a Drop built before the column existed carries. Any other value, an unknown
// one included, is the grant's to decide, which keeps it closed to everyone without one and is what
// makes CanEdit imply CanView on every value a Drop can carry.
//
// A denial is (false, nil), never an error: the caller turns it into the answer it gives for a drop
// that does not exist, and an error means the decision could not be made at all.
func CanView(ctx context.Context, grants store.GrantRepo, p auth.Principal, drop *store.Drop) (bool, error) {
	if CanViewWithRole(p, drop, "") {
		return true, nil
	}
	// Private answers without a read: nobody's grant counts (design 2026-10-18 section 4).
	if drop.Visibility == store.VisibilityPrivate {
		return false, nil
	}
	role, err := roleOf(ctx, grants, p, drop)
	if err != nil {
		// The error is the answer, and false goes with it so that a caller which reads the boolean
		// before the error still shuts the door.
		return false, err
	}
	return CanViewWithRole(p, drop, role), nil
}

// CanViewWithRole is CanView for a caller that has already read p's role on the drop through a
// resolved grant ("" for none), as a list of many people does with the drop's grants read once.
func CanViewWithRole(p auth.Principal, drop *store.Drop, role string) bool {
	if CanAdminister(p, drop) || drop.Visibility == store.VisibilityPublic || drop.Visibility == "" {
		return true
	}
	return drop.Visibility != store.VisibilityPrivate && role != ""
}

// roleOf asks the grants table, except for nobody: an anonymous visitor holds no grant, and asking
// with an empty user id would let a repository that is loose about the empty string answer yes.
func roleOf(ctx context.Context, grants store.GrantRepo, p auth.Principal, drop *store.Drop) (string, error) {
	if p.UserID == "" {
		return "", nil
	}
	return grants.Role(ctx, drop.ID, p.UserID)
}
