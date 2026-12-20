package api

import (
	"context"
	"net/http"

	"github.com/dropshelf/dropshelf/internal/access"
	"github.com/dropshelf/dropshelf/internal/slug"
	"github.com/dropshelf/dropshelf/internal/store"
)

// VersionRepr is one deploy as the versions table shows it: the deploy, who made it, whether its
// objects are gone, whether it is the live one, and where to preview it when it can be.
type VersionRepr struct {
	DeployRepr
	// Base is the version this one was built on, Root the published version under it, and
	// Publishable whether a publish would go through now without force (design 2026-11-11 section 6.6).
	Base        *string   `json:"base,omitempty"`
	Root        *string   `json:"root,omitempty"`
	Publishable bool      `json:"publishable"`
	CreatedBy   OwnerRepr `json:"createdBy"`
	Purged      bool      `json:"purged"`
	Live        bool      `json:"live"`
	PreviewURL  string    `json:"previewUrl,omitempty"`
}

// previewable reports whether a deploy has objects an editor can look at. A purged one has none,
// and neither does a pending or a failed one: pending has not finished writing them and failed had
// its own cleanup remove them.
func previewable(d *store.Deploy) bool {
	if d.PurgedAt != nil {
		return false
	}
	return d.Status == store.DeployLive || d.Status == store.DeployReady || d.Status == store.DeploySuperseded
}

func (b *reprBuilder) version(ctx context.Context, drop *store.Drop, d *store.Deploy, deps []store.Deploy) VersionRepr {
	v := VersionRepr{DeployRepr: *deployRepr(d), CreatedBy: b.owner(ctx, d.CreatedBy), Purged: d.PurgedAt != nil,
		Live: drop.CurrentDeployID != nil && *drop.CurrentDeployID == d.ID, Base: d.BaseID}
	if root, err := b.st.Deploys().Root(ctx, d.ID); err == nil && root != nil {
		v.Root = &root.ID
	}
	if b.deploys != nil {
		ok, moved, err := b.deploys.Publishable(ctx, drop, d, deps)
		if err != nil {
			b.log.Warn("whether a version can be published could not be decided", "deploy", d.ID, "error", err)
		}
		v.Publishable = err == nil && ok
		if moved != nil && d.HeldBy != nil {
			held := liveMovedRepr(moved)
			v.Held = &held
		}
	}
	if previewable(d) {
		// A version has an address of its own, "v<n>--<slug>.<baseDomain>". The drop's own address is
		// deliberately not it: that one always serves the live version, so nothing an editor opens
		// here can change what they see at the drop itself. The builder answers "" when no such
		// address can be built, and then this version carries no preview link at all, the same as a
		// purged one.
		//
		// A nil builder is deliberately not guarded against. dropURL, its neighbour in reprBuilder,
		// is called unconditionally wherever a drop is rendered, and a Deps that forgot to wire
		// PreviewURL should fail as loudly rather than quietly drop the Preview control from every
		// drop of a running instance, which is the silent feature loss this change exists to remove.
		v.PreviewURL = slug.PreviewURL(b.previewURL(drop.Slug, d.Version), d.Version, drop.ArchiveGeneration)
	}
	return v
}

// listVersions is every deploy of a drop, newest first, for anyone who may see the drop. It is a
// read of the drop rather than of the drop's management, so a viewer of a restricted drop sees the
// history; what to do with it is publishVersion's decision and not this one's.
func (h *handlers) listVersions(w http.ResponseWriter, r *http.Request) {
	drop, ok := h.dropFor(w, r)
	if !ok {
		return
	}
	deps, err := h.Store.Deploys().ListByDrop(r.Context(), drop.ID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	editor, err := access.CanEdit(r.Context(), h.Store.Grants(), principal(r), drop)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	b := h.repr(r)
	out := PageRepr[VersionRepr]{Items: make([]VersionRepr, 0, len(deps))}
	for i := range deps {
		v := b.version(r.Context(), drop, &deps[i], deps)
		if !editor && unpublished(&deps[i]) {
			v.Note, v.Held = "", nil
		}
		out.Items = append(out.Items, v)
	}
	writeJSON(w, http.StatusOK, out)
}

// unpublished says a deploy was never the live version: a draft, or one that never finished. Its
// content is an editor's (its files and preview are editor-only), so a viewer reading the history
// gets its number and status but not its note or the paths a publish since would collide with.
func unpublished(d *store.Deploy) bool {
	return d.Status != store.DeployLive && d.Status != store.DeploySuperseded
}

// publishVersion makes one kept version the live one (design 2026-09-14 section 6.3). The answer is
// the drop re-read by id, so it describes what is live now.
//
// The drop is resolved from the slug and run through editedDrop before anything else, and that
// order is the whole of the authorisation: deploy.Service.Publish takes the principal only for the
// storage quota's admin exemption and checks no permission, by design, so a handler that reached it
// first would publish for whoever asked. The id in
// the path is never what selects the drop either. The handler reads the deploy and answers
// store.ErrNotFound when it belongs to another drop, and Publish, which looks for the id among that
// drop's own deploys, answers the same, so a caller who names a deploy of a drop they manage nothing
// of moves nothing and learns nothing: the answer is the 404 an id that does not exist gets, from
// the handler's check first and from the service's if that check were ever removed.
//
// Every refusal below that is the service's. ErrPending, ErrDropDeleted and store.ErrNotFound reach
// it as well as the four publish errors, and MapError has a case for each, so none of them arrives
// at the client as a bare 500.
func (h *handlers) publishVersion(w http.ResponseWriter, r *http.Request) {
	drop, ok := h.editedDrop(w, r)
	if !ok {
		return
	}
	// The deploy is read before anything is published, for the event's version number: a version
	// never changes once assigned, so reading it first is as good as reading it after, and a failed
	// read answers the request before it has changed anything. A deploy of some other drop is the
	// 404 Publish would give it, so this read teaches a caller nothing Publish would not.
	target, err := h.Store.Deploys().Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if target.DropID != drop.ID {
		writeErr(w, r, store.ErrNotFound)
		return
	}
	force := r.URL.Query().Get("force") == "true"
	root, err := h.Store.Deploys().Root(r.Context(), target.ID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if err := h.Deploys.Publish(r.Context(), principal(r), drop, target.ID, force); err != nil {
		writeErr(w, r, err)
		return
	}
	detail := map[string]any{"deploy": target.ID, "version": target.Version}
	if root != nil {
		detail["root"] = root.ID
	}
	if force {
		detail["force"] = true
	}
	h.dropEvent(r, "drop.publish", drop, drop.Slug, detail)
	// By id, not by slug, for the reason patchDrop reads it that way: the answer has to describe the
	// drop this request changed, and a slug is only that drop's name for as long as the row lives.
	fresh, err := h.Store.Drops().Get(r.Context(), drop.ID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, h.repr(r).drop(r.Context(), fresh))
}
