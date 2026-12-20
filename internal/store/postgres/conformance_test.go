// The conformance suite: store.Store's contract, held against this driver through TestConformance.
package postgres

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/store"
)

// Opener returns a migrated, empty store. The suite closes it.
type Opener func(t *testing.T) store.Store

// T is a fixed instant with a non-zero millisecond component, so every round-trip assertion
// pins the fraction and a driver that stored whole seconds would fail the suite.
var T = time.Date(2026, 9, 5, 10, 0, 0, 123_000_000, time.UTC)

func newID() string { return ulid.Make().String() }

// openStore opens the driver for one test and closes it when that test ends. Close is asserted
// rather than discarded: this suite is the contract a driver is held to, and a Close that
// reports a failure is a driver failing it. t.Errorf rather than require.NoError because a cleanup
// that calls FailNow would abandon the cleanups queued behind it.
func openStore(t *testing.T, open Opener) store.Store {
	t.Helper()
	s := open(t)
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("closing the store: %v", err)
		}
	})
	return s
}

func user(email string) *store.User {
	return &store.User{ID: newID(), Email: email, Name: "N", CreatedAt: T, LastLoginAt: T}
}

// Run executes the whole suite against the driver.
func runConformance(t *testing.T, open Opener) {
	t.Run("Ping", func(t *testing.T) {
		s := openStore(t, open)
		require.NoError(t, s.Ping(context.Background()))
	})
	t.Run("SchemaVersion", func(t *testing.T) {
		s := openStore(t, open)
		applied, known, err := s.SchemaVersion(context.Background())
		require.NoError(t, err)
		require.Positive(t, known, "the driver embeds its migrations")
		require.Equal(t, known, applied, "a migrated store has applied every migration it knows")
	})
	t.Run("Users", func(t *testing.T) { testUsers(t, open) })
	t.Run("UsersGetMany", func(t *testing.T) { testUsersGetMany(t, open) })
	t.Run("KnownGroups", func(t *testing.T) { testKnownGroupsIsDistinctAndSorted(t, open) })
	t.Run("ConnectorSources", func(t *testing.T) { testConnectorSources(t, open) })
	t.Run("ConnectorSourceDelete", func(t *testing.T) { testConnectorSourceDelete(t, open) })
	t.Run("ConnectorDeployQueries", func(t *testing.T) { testConnectorDeployQueries(t, open) })
	t.Run("ConnectorApprovals", func(t *testing.T) { testConnectorApprovals(t, open) })
	t.Run("ConnectorStats", func(t *testing.T) { testConnectorStats(t, open) })
	t.Run("ConnectorSourceUsage", func(t *testing.T) { testConnectorSourceUsage(t, open) })
	t.Run("ConnectorResealSecret", func(t *testing.T) { testConnectorResealSecret(t, open) })
	t.Run("ConnectorGrantIDs", func(t *testing.T) { testConnectorGrantIDs(t, open) })
	t.Run("ConnectorRowsGoWithTheDrop", func(t *testing.T) { testConnectorRowsGoWithTheDrop(t, open) })
	t.Run("QueryNotifications", func(t *testing.T) { testQueryNotifications(t, open) })
	t.Run("ConnectorSourceDeleteDetails", func(t *testing.T) { testConnectorSourceDeleteDetails(t, open) })
	t.Run("ConnectionRoundTrip", func(t *testing.T) { testConnectionRoundTrip(t, open) })
	t.Run("ArgsReadBackAsWritten", func(t *testing.T) { testArgsReadBackAsWritten(t, open) })
	t.Run("ConnectionCascadesWithSource", func(t *testing.T) { testConnectionCascadesWithSource(t, open) })
	t.Run("LockConnectionBlocksSecondTx", func(t *testing.T) { testLockConnectionBlocksSecondTx(t, open) })
	t.Run("ConsentsMissing", func(t *testing.T) { testConsentsMissing(t, open) })
	t.Run("QueryConsentsNewestFirst", func(t *testing.T) { testQueryConsentsNewestFirst(t, open) })
	t.Run("DeleteDropConsents", func(t *testing.T) { testDeleteDropConsents(t, open) })
	t.Run("AccessChoice", func(t *testing.T) { testAccessChoice(t, open) })
	t.Run("DropQueryToolRow", func(t *testing.T) { testDropQueryToolRow(t, open) })
	t.Run("DropQueryCollectionRead", func(t *testing.T) { testDropQueryKeepsItsCollectionRead(t, open) })
	t.Run("SourceWithoutSecret", func(t *testing.T) { testSourceWithoutSecret(t, open) })
	t.Run("QueryNotificationRowsAreChecked", func(t *testing.T) { testQueryNotificationRowsAreChecked(t, open) })
	t.Run("ConnectorGrants", func(t *testing.T) { testConnectorGrants(t, open) })
	t.Run("ConnectorServedQueries", func(t *testing.T) { testConnectorServedQueries(t, open) })
	t.Run("QueryBlockedNotifications", func(t *testing.T) { testQueryBlockedNotifications(t, open) })
	t.Run("ApprovalListShowsUnservedSQL", func(t *testing.T) { testApprovalListShowsUnservedSQL(t, open) })
	t.Run("UserEmailCanonical", func(t *testing.T) { testUserEmailCanonical(t, open) })
	t.Run("UserFieldWrites", func(t *testing.T) { testUserFieldWrites(t, open) })
	t.Run("UserSessionsValidAfter", func(t *testing.T) { testUserSessionsValidAfter(t, open) })
	t.Run("Identities", func(t *testing.T) { testIdentities(t, open) })
	t.Run("Drops", func(t *testing.T) { testDrops(t, open) })
	t.Run("DropFieldWrites", func(t *testing.T) { testDropFieldWrites(t, open) })
	t.Run("DropVisibilityAndRename", func(t *testing.T) { testDropVisibilityAndRename(t, open) })
	t.Run("DropNameAndDescription", func(t *testing.T) { testDropNameAndDescription(t, open) })
	t.Run("DropPublishAndUnpublishedDelete", func(t *testing.T) { testDropPublishAndUnpublishedDelete(t, open) })
	t.Run("DropOwnerLock", func(t *testing.T) { testDropOwnerLock(t, open) })
	t.Run("DropSlugIncludingDeleted", func(t *testing.T) { testDropSlugIncludingDeleted(t, open) })
	t.Run("DropListing", func(t *testing.T) { testDropListing(t, open) })
	t.Run("DropListByType", func(t *testing.T) { testDropListByType(t, open) })
	t.Run("DropVisibleTo", func(t *testing.T) { testDropVisibleTo(t, open) })
	t.Run("DropClaims", func(t *testing.T) { testDropClaims(t, open) })
	t.Run("Deploys", func(t *testing.T) { testDeploys(t, open) })
	t.Run("DeployVersions", func(t *testing.T) { testDeployVersions(t, open) })
	t.Run("DeployPlanned", func(t *testing.T) { testDeployPlanned(t, open) })
	t.Run("DeployRoot", func(t *testing.T) { testDeployRoot(t, open) })
	t.Run("DeployTransition", func(t *testing.T) { testDeployTransition(t, open) })
	t.Run("DeployTransitionUnleased", func(t *testing.T) { testDeployTransitionUnleased(t, open) })
	t.Run("DeployPurging", func(t *testing.T) { testDeployPurging(t, open) })
	t.Run("DeployClaims", func(t *testing.T) { testDeployClaims(t, open) })
	t.Run("KeptVersions", func(t *testing.T) { testKeptVersions(t, open) })
	t.Run("DeployWaiting", func(t *testing.T) { testDeployWaiting(t, open) })
	t.Run("DropListingTotal", func(t *testing.T) { testDropListingTotal(t, open) })
	t.Run("Tx", func(t *testing.T) { testTx(t, open) })
	t.Run("Savepoint", func(t *testing.T) { testSavepoint(t, open) })
	t.Run("Tokens", func(t *testing.T) { testTokens(t, open) })
	t.Run("Grants", func(t *testing.T) { testGrants(t, open) })
	t.Run("VisibleToCountsGrantsOnEveryVisibility", func(t *testing.T) { testVisibleToCountsGrantsOnEveryVisibility(t, open) })
	t.Run("SharedWith", func(t *testing.T) { testSharedWith(t, open) })
	t.Run("PrivateVisibility", func(t *testing.T) { testPrivateVisibility(t, open) })
	t.Run("Assets", func(t *testing.T) { testAssets(t, open) })
	t.Run("AssetsConcurrentReservations", func(t *testing.T) { testAssetsConcurrentReservations(t, open) })
	t.Run("DropLimits", func(t *testing.T) { testDropLimits(t, open) })
	t.Run("OAuthGrants", func(t *testing.T) { testOAuthGrants(t, open) })
	t.Run("OAuthGrantRevokeAndExpiry", func(t *testing.T) { testOAuthGrantRevokeAndExpiry(t, open) })
	t.Run("OAuthCodes", func(t *testing.T) { testOAuthCodes(t, open) })
	t.Run("UploadTickets", func(t *testing.T) { testUploadTickets(t, open) })
	t.Run("BrowserLinks", func(t *testing.T) { testBrowserLinks(t, open) })
	t.Run("Social", func(t *testing.T) { testSocial(t, open) })
	t.Run("CommentReplies", func(t *testing.T) { testCommentReplies(t, open) })
	t.Run("CommentResolving", func(t *testing.T) { testCommentResolving(t, open) })
	t.Run("CommentReactions", func(t *testing.T) { testCommentReactions(t, open) })
	t.Run("CommentAnchors", func(t *testing.T) { testCommentAnchors(t, open) })
	t.Run("CommentNumbers", func(t *testing.T) { testCommentNumbers(t, open) })
	t.Run("CommentNumbersUnderConcurrentWrites", func(t *testing.T) { testCommentNumbersConcurrent(t, open) })
	t.Run("CommentMentions", func(t *testing.T) { testCommentMentions(t, open) })
	t.Run("CommentEditing", func(t *testing.T) { testCommentEditing(t, open) })
	t.Run("ChangeRequests", func(t *testing.T) { testChangeRequests(t, open) })
	t.Run("Notifications", func(t *testing.T) { testNotifications(t, open) })
	t.Run("AgentIdentity", func(t *testing.T) { testAgentIdentity(t, open) })
	t.Run("NotificationGroupingByThread", func(t *testing.T) { testNotificationGroupingByThread(t, open) })
	t.Run("Quotas", func(t *testing.T) { testQuotas(t, open) })
	t.Run("OwnerStatsAndLiveBytes", func(t *testing.T) { testOwnerStatsAndLiveBytes(t, open) })
	t.Run("ReservedBytes", func(t *testing.T) { testReservedBytes(t, open) })
	t.Run("AdminDropFilters", func(t *testing.T) { testAdminDropFilters(t, open) })
	t.Run("UsersListAndTokensAll", func(t *testing.T) { testUsersListAndTokensAll(t, open) })
	t.Run("Docs", func(t *testing.T) { testDocs(t, open) })
	t.Run("DocOwnership", func(t *testing.T) { testDocOwnership(t, open) })
	t.Run("DocSharedCollections", func(t *testing.T) { testDocSharedCollections(t, open) })
	t.Run("DocQuotas", func(t *testing.T) { testDocQuotas(t, open) })
	t.Run("DocConcurrentCreates", func(t *testing.T) { testDocConcurrentCreates(t, open) })
	t.Run("DocRevOrder", func(t *testing.T) { testDocRevOrder(t, open) })
	t.Run("DocListing", func(t *testing.T) { testDocListing(t, open) })
	t.Run("DocAggregate", func(t *testing.T) { testDocAggregate(t, open) })
	t.Run("DocCollectionsExportAndWipe", func(t *testing.T) { testDocCollectionsExportAndWipe(t, open) })
	t.Run("DocImport", func(t *testing.T) { testDocImport(t, open) })
	t.Run("DocImportAuthorship", func(t *testing.T) { testDocImportAuthorship(t, open) })
	t.Run("DocImportLimits", func(t *testing.T) { testDocImportLimits(t, open) })
	t.Run("DocImportReportsEverythingOverALimit", func(t *testing.T) { testDocImportReportsEverythingOverALimit(t, open) })
	t.Run("DocDeleteDocs", func(t *testing.T) { testDocDeleteDocs(t, open) })
	t.Run("DocDeleteDocsEdges", func(t *testing.T) { testDocDeleteDocsEdges(t, open) })
}

func testUsers(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("a@example.com")
	require.NoError(t, s.Users().Create(ctx, u))

	got, err := s.Users().Get(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, u.Email, got.Email)
	require.True(t, got.CreatedAt.Equal(T))
	require.Nil(t, got.DisabledAt)

	byEmail, err := s.Users().GetByEmail(ctx, "a@example.com")
	require.NoError(t, err)
	require.Equal(t, u.ID, byEmail.ID)

	dup := user("a@example.com")
	require.ErrorIs(t, s.Users().Create(ctx, dup), store.ErrConflict)

	// Case-insensitive uniqueness is the store's own contract rather than the caller's discipline.
	// The auth layer canonicalises every address it looks up or stores, so it is correct today, but a
	// byte-exact column would let any future non-auth writer put one address in the table twice, and
	// then a new subject presenting A@example.com could open an enabled account beside a disabled
	// a@example.com. The store is where that has to be closed; testUserEmailCanonical below covers the
	// addresses the SQL index alone could not.
	variant := user("A@Example.com")
	require.ErrorIs(t, s.Users().Create(ctx, variant), store.ErrConflict, "a case variant is the same address")
	_, err = s.Users().Get(ctx, variant.ID)
	require.ErrorIs(t, err, store.ErrNotFound, "and the refused row was not written")

	// GetByEmail matches case-insensitively, so a caller that did not canonicalise still finds the
	// one row rather than being told the address is free.
	byVariant, err := s.Users().GetByEmail(ctx, "A@EXAMPLE.COM")
	require.NoError(t, err)
	require.Equal(t, u.ID, byVariant.ID)
	require.Equal(t, "a@example.com", byVariant.Email, "the row holds the canonical address")
	_, err = s.Users().GetByEmail(ctx, "a@example.co")
	require.ErrorIs(t, err, store.ErrNotFound, "and it is still an exact match apart from case")

	_, err = s.Users().Get(ctx, "missing")
	require.ErrorIs(t, err, store.ErrNotFound)

	dis := T.Add(time.Hour)
	got.IsAdmin = true
	got.Name = "Renamed"
	require.NoError(t, s.Users().UpdateProfile(ctx, got))
	require.NoError(t, s.Users().SetDisabled(ctx, u.ID, &dis))
	again, err := s.Users().Get(ctx, u.ID)
	require.NoError(t, err)
	require.True(t, again.IsAdmin)
	require.Equal(t, "Renamed", again.Name)
	require.NotNil(t, again.DisabledAt)
	require.True(t, again.DisabledAt.Equal(dis))
}

// testUserEmailCanonical pins case-insensitive email uniqueness for an address a unique index on
// lower(email) cannot carry on its own. Postgres's lower() follows the cluster's locale, so an
// index-only guarantee holds for a@ and A@ and quietly lapses for ä@ and Ä@:
// both could exist, and a lookup for either would miss the other. That is exactly the future-writer
// gap the index was added to close, so the store folds in Go instead, through
// store.CanonicalEmail, on every write and on every lookup argument. None of the assertions below
// depends on which SQL lower() is underneath.
func testUserEmailCanonical(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()

	// Creation stores the canonical address rather than the form the caller passed, which is what
	// makes every later comparison a comparison of canonical forms.
	u := user("Ä@Example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	got, err := s.Users().Get(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, "ä@example.com", got.Email, "the row holds the canonical address, not the caller's form")

	// Creation refuses every variant of it. Surrounding space is not a new address either.
	for _, variant := range []string{"ä@example.com", "Ä@EXAMPLE.COM", "ä@Example.com", "  ä@example.com  "} {
		dup := user(variant)
		require.ErrorIs(t, s.Users().Create(ctx, dup), store.ErrConflict, "%q is the same address", variant)
		_, err := s.Users().Get(ctx, dup.ID)
		require.ErrorIs(t, err, store.ErrNotFound, "and the refused row was not written")
	}

	// Lookup finds the one row through every variant, so a caller that did not canonicalise is told
	// the address is taken rather than free.
	for _, variant := range []string{"Ä@Example.com", "ä@example.com", "Ä@EXAMPLE.COM", "  ä@EXAMPLE.com  "} {
		found, err := s.Users().GetByEmail(ctx, variant)
		require.NoError(t, err, "%q must find the row that holds the address", variant)
		require.Equal(t, u.ID, found.ID)
	}
	_, err = s.Users().GetByEmail(ctx, "a@example.com")
	require.ErrorIs(t, err, store.ErrNotFound, "folding case is not folding the letter itself")

	// A profile update goes through the same fold: a move onto a variant of a taken address is a
	// conflict, and the refused write leaves the row alone.
	other := user("ö@example.com")
	require.NoError(t, s.Users().Create(ctx, other))
	other.Email = "Ä@Example.com"
	require.ErrorIs(t, s.Users().UpdateProfile(ctx, other), store.ErrConflict, "a non-ASCII case variant is taken here too")
	unmoved, err := s.Users().Get(ctx, other.ID)
	require.NoError(t, err)
	require.Equal(t, "ö@example.com", unmoved.Email, "and the refused write left the row alone")

	// A move onto a free address canonicalises as a create does, so the moved row is still findable
	// through any variant rather than only through the bytes the caller happened to write.
	other.Email = "Ü@Example.COM"
	require.NoError(t, s.Users().UpdateProfile(ctx, other))
	moved, err := s.Users().Get(ctx, other.ID)
	require.NoError(t, err)
	require.Equal(t, "ü@example.com", moved.Email, "the move stored the canonical address")
	byVariant, err := s.Users().GetByEmail(ctx, "ü@EXAMPLE.com")
	require.NoError(t, err)
	require.Equal(t, other.ID, byVariant.ID)
	_, err = s.Users().GetByEmail(ctx, "ö@example.com")
	require.ErrorIs(t, err, store.ErrNotFound, "and the address it moved off is free again")

	// U+0130 (İ) pins the same rule for a character outside the Latin-1 range the cases above use.
	// Go's simple case mapping folds it to a bare "i", which is also what Postgres's lower() gives
	// under a UTF-8 locale but not under every locale. Folding in Go is what makes the store keep and
	// find the same string for it, so an address a provider spelled this way lands on one account
	// rather than two.
	dotted := user("İ@example.com")
	require.NoError(t, s.Users().Create(ctx, dotted))
	stored, err := s.Users().Get(ctx, dotted.ID)
	require.NoError(t, err)
	require.Equal(t, "i@example.com", stored.Email)
	for _, variant := range []string{"İ@example.com", "i@example.com", "İ@EXAMPLE.COM", "I@example.com"} {
		found, err := s.Users().GetByEmail(ctx, variant)
		require.NoError(t, err, "%q must find the row that holds the address", variant)
		require.Equal(t, dotted.ID, found.ID)
	}
	require.ErrorIs(t, s.Users().Create(ctx, user("İ@Example.com")), store.ErrConflict, "and it is one address, not two")
}

// SetSessionsValidAfter is the sign-out column: written by logout and by an admin disable, read by
// every credential check. It is field-scoped, so it neither disturbs nor is disturbed by the other
// writers of a user row.
func testUserSessionsValidAfter(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("out@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	got, err := s.Users().Get(ctx, u.ID)
	require.NoError(t, err)
	require.Nil(t, got.SessionsValidAfter, "a fresh row has never signed out")

	at := T.Add(time.Hour)
	require.NoError(t, s.Users().SetSessionsValidAfter(ctx, u.ID, at))
	got, err = s.Users().Get(ctx, u.ID)
	require.NoError(t, err)
	require.NotNil(t, got.SessionsValidAfter)
	require.True(t, got.SessionsValidAfter.Equal(at))
	require.Equal(t, "N", got.Name, "the profile columns are untouched")

	// A profile write from a login that read the row before the sign-out must not clear it.
	stale := *u
	require.NoError(t, s.Users().UpdateProfile(ctx, &stale))
	got, err = s.Users().Get(ctx, u.ID)
	require.NoError(t, err)
	require.NotNil(t, got.SessionsValidAfter)

	require.ErrorIs(t, s.Users().SetSessionsValidAfter(ctx, "nobody", at), store.ErrNotFound)
}

// testUserFieldWrites pins the split between the two writers on a user row. A login owns the profile
// columns and an admin owns disabled_at, and each one reads the row before it writes, so a whole-row
// write from either would carry the other's stale value back to the database. The invariants below are
// what makes the interleaving harmless, so they are asserted here rather than in one caller's package:
// under Postgres READ COMMITTED neither read takes a row lock.
func testUserFieldWrites(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()

	// UpdateProfile writes the profile columns and leaves disabled_at alone, even when the user value
	// it is handed says the account is enabled. This is the login write arriving after a disable.
	u := user("login@example.com")
	u.Picture = "https://example.com/a.png"
	require.NoError(t, s.Users().Create(ctx, u))
	dis := T.Add(time.Hour)
	require.NoError(t, s.Users().SetDisabled(ctx, u.ID, &dis))

	stale, err := s.Users().Get(ctx, u.ID)
	require.NoError(t, err)
	stale.DisabledAt = nil // the value a login read before the disable committed
	stale.Email, stale.Name, stale.Picture = "moved@example.com", "New Name", "https://example.com/b.png"
	stale.IsAdmin = true
	stale.LastLoginAt = T.Add(2 * time.Hour)
	require.NoError(t, s.Users().UpdateProfile(ctx, stale))

	got, err := s.Users().Get(ctx, u.ID)
	require.NoError(t, err)
	require.NotNil(t, got.DisabledAt, "UpdateProfile must not re-enable a disabled account")
	require.True(t, got.DisabledAt.Equal(dis))
	require.Equal(t, "moved@example.com", got.Email)
	require.Equal(t, "New Name", got.Name)
	require.Equal(t, "https://example.com/b.png", got.Picture)
	require.True(t, got.IsAdmin)
	require.True(t, got.LastLoginAt.Equal(T.Add(2*time.Hour)))
	require.True(t, got.CreatedAt.Equal(T))

	// SetDisabled writes disabled_at and leaves the profile columns as the login left them. This is
	// the admin write arriving after a login has already recomputed is_admin and the email.
	require.NoError(t, s.Users().SetDisabled(ctx, u.ID, nil))
	got, err = s.Users().Get(ctx, u.ID)
	require.NoError(t, err)
	require.Nil(t, got.DisabledAt, "a nil at must re-enable")
	require.Equal(t, "moved@example.com", got.Email)
	require.True(t, got.IsAdmin)
	require.True(t, got.LastLoginAt.Equal(T.Add(2*time.Hour)))

	again := T.Add(3 * time.Hour)
	require.NoError(t, s.Users().SetDisabled(ctx, u.ID, &again))
	got, err = s.Users().Get(ctx, u.ID)
	require.NoError(t, err)
	require.NotNil(t, got.DisabledAt)
	require.True(t, got.DisabledAt.Equal(again))
	require.Equal(t, "moved@example.com", got.Email)
	require.Equal(t, "New Name", got.Name)
	require.Equal(t, "https://example.com/b.png", got.Picture)
	require.True(t, got.IsAdmin, "SetDisabled must not overwrite a recomputed admin flag")
	require.True(t, got.LastLoginAt.Equal(T.Add(2*time.Hour)), "SetDisabled must not overwrite last_login_at")
	require.True(t, got.CreatedAt.Equal(T))

	// A missing row is ErrNotFound from either method, and a taken email is still a conflict.
	require.ErrorIs(t, s.Users().SetDisabled(ctx, "missing", &again), store.ErrNotFound)
	require.ErrorIs(t, s.Users().SetDisabled(ctx, "missing", nil), store.ErrNotFound)
	ghost := user("ghost@example.com")
	require.ErrorIs(t, s.Users().UpdateProfile(ctx, ghost), store.ErrNotFound)
	other := user("other@example.com")
	require.NoError(t, s.Users().Create(ctx, other))
	other.Email = "moved@example.com"
	require.ErrorIs(t, s.Users().UpdateProfile(ctx, other), store.ErrConflict)
	other.Email = "MOVED@Example.com"
	require.ErrorIs(t, s.Users().UpdateProfile(ctx, other), store.ErrConflict, "a case variant is the same address here too")
	unmoved, err := s.Users().Get(ctx, other.ID)
	require.NoError(t, err)
	require.Equal(t, "other@example.com", unmoved.Email, "and the refused write left the row alone")

	// The member's own columns. Nothing above has written them, so they start empty, which is what
	// makes the clear further down distinguishable from never having had an avatar at all.
	before, err := s.Users().Get(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, "", before.Bio)
	require.Nil(t, before.AvatarHash)
	require.Equal(t, "", before.AvatarType)

	// SetProfile owns bio. Every other column on the row, the two avatar ones included, is as the
	// login and the admin left it.
	require.NoError(t, s.Users().SetProfile(ctx, u.ID, "I make dashboards."))
	got, err = s.Users().Get(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, "I make dashboards.", got.Bio)
	require.Nil(t, got.AvatarHash, "SetProfile must not touch the avatar")
	require.Equal(t, "", got.AvatarType)
	require.Equal(t, "moved@example.com", got.Email)
	require.Equal(t, "New Name", got.Name)
	require.Equal(t, "https://example.com/b.png", got.Picture)
	require.True(t, got.IsAdmin, "SetProfile must not overwrite a recomputed admin flag")
	require.NotNil(t, got.DisabledAt, "SetProfile must not re-enable a disabled account")
	require.True(t, got.DisabledAt.Equal(again))
	require.True(t, got.LastLoginAt.Equal(T.Add(2*time.Hour)))

	// SetAvatar owns avatar_hash and avatar_type, and only those two.
	hash := "abc123"
	require.NoError(t, s.Users().SetAvatar(ctx, u.ID, &hash, "image/png"))
	got, err = s.Users().Get(ctx, u.ID)
	require.NoError(t, err)
	require.NotNil(t, got.AvatarHash)
	require.Equal(t, "abc123", *got.AvatarHash)
	require.Equal(t, "image/png", got.AvatarType)
	require.Equal(t, "I make dashboards.", got.Bio, "SetAvatar must not touch the bio")
	require.Equal(t, "moved@example.com", got.Email)
	require.Equal(t, "New Name", got.Name)
	require.Equal(t, "https://example.com/b.png", got.Picture, "the provider's picture is not the avatar's to overwrite")
	require.True(t, got.IsAdmin)
	require.NotNil(t, got.DisabledAt, "SetAvatar must not re-enable a disabled account")
	require.True(t, got.DisabledAt.Equal(again))
	require.True(t, got.LastLoginAt.Equal(T.Add(2*time.Hour)))

	// A second bio edit, this time with an avatar in place. Without it SetProfile would only ever be
	// asserted against empty avatar columns, and a SET list that also blanked them would pass.
	require.NoError(t, s.Users().SetProfile(ctx, u.ID, "I make dashboards and maps."))
	got, err = s.Users().Get(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, "I make dashboards and maps.", got.Bio)
	require.NotNil(t, got.AvatarHash, "SetProfile must not clear an avatar that is there")
	require.Equal(t, "abc123", *got.AvatarHash)
	require.Equal(t, "image/png", got.AvatarType, "nor the type that goes with it")
	require.NotNil(t, got.DisabledAt, "SetProfile must not re-enable a disabled account")
	require.True(t, got.DisabledAt.Equal(again))

	// A sign-in in between leaves both alone. The value the login hands over is a user it built from
	// the identity provider, which knows nothing of these three columns, so they are zero on it: a
	// whole-row write would erase a person's bio and avatar on every sign in, and this is what says
	// UpdateProfile does not list them.
	fromLogin, err := s.Users().Get(ctx, u.ID)
	require.NoError(t, err)
	fromLogin.Name = "Renamed by login"
	fromLogin.Bio, fromLogin.AvatarHash, fromLogin.AvatarType = "", nil, ""
	require.NoError(t, s.Users().UpdateProfile(ctx, fromLogin))
	got, err = s.Users().Get(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, "Renamed by login", got.Name)
	require.Equal(t, "I make dashboards and maps.", got.Bio, "a sign in must not erase the bio")
	require.NotNil(t, got.AvatarHash, "a sign in must not erase the avatar")
	require.Equal(t, "abc123", *got.AvatarHash)
	require.Equal(t, "image/png", got.AvatarType)

	// A nil hash clears both avatar columns. The type goes with the hash, because a type left behind
	// would describe an object that is no longer there.
	require.NoError(t, s.Users().SetAvatar(ctx, u.ID, nil, ""))
	got, err = s.Users().Get(ctx, u.ID)
	require.NoError(t, err)
	require.Nil(t, got.AvatarHash, "cleared")
	require.Equal(t, "", got.AvatarType, "and the type is cleared with it")
	require.Equal(t, "I make dashboards and maps.", got.Bio, "the bio is not the avatar's to clear")
	require.Equal(t, "Renamed by login", got.Name)
	require.Equal(t, "https://example.com/b.png", got.Picture)
	require.True(t, got.IsAdmin)
	require.NotNil(t, got.DisabledAt, "clearing an avatar must not re-enable a disabled account")
	require.True(t, got.DisabledAt.Equal(again))

	// The store keeps the promise its interface makes rather than trusting the caller to: a content
	// type handed over with a nil hash is ignored, so a careless caller cannot leave a type behind
	// describing an object that was just removed.
	require.NoError(t, s.Users().SetAvatar(ctx, u.ID, &hash, "image/png"))
	require.NoError(t, s.Users().SetAvatar(ctx, u.ID, nil, "image/png"))
	got, err = s.Users().Get(ctx, u.ID)
	require.NoError(t, err)
	require.Nil(t, got.AvatarHash)
	require.Equal(t, "", got.AvatarType, "a type passed with a nil hash is not stored")

	// Create carries all three, so a row seeded with a profile on it reads back whole. Without this
	// the insert could drop them and every assertion above would still pass on the default.
	seeded := user("seeded@example.com")
	seededHash := "def456"
	seeded.Bio, seeded.AvatarHash, seeded.AvatarType = "Seeded.", &seededHash, "image/webp"
	require.NoError(t, s.Users().Create(ctx, seeded))
	got, err = s.Users().Get(ctx, seeded.ID)
	require.NoError(t, err)
	require.Equal(t, "Seeded.", got.Bio)
	require.NotNil(t, got.AvatarHash)
	require.Equal(t, "def456", *got.AvatarHash)
	require.Equal(t, "image/webp", got.AvatarType)

	// A missing row is ErrNotFound from either writer rather than a silent no-op, clearing included.
	require.ErrorIs(t, s.Users().SetProfile(ctx, newID(), "x"), store.ErrNotFound)
	require.ErrorIs(t, s.Users().SetAvatar(ctx, newID(), &hash, "image/png"), store.ErrNotFound)
	require.ErrorIs(t, s.Users().SetAvatar(ctx, newID(), nil, ""), store.ErrNotFound)
}

func testIdentities(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("i@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	id := &store.Identity{Subject: "https://issuer|abc", UserID: u.ID, CreatedAt: T, LastLoginAt: T}
	require.NoError(t, s.Identities().Create(ctx, id))
	got, err := s.Identities().Get(ctx, id.Subject)
	require.NoError(t, err)
	require.Equal(t, u.ID, got.UserID)
	later := T.Add(2 * time.Hour)
	require.NoError(t, s.Identities().Touch(ctx, id.Subject, later))
	got, err = s.Identities().Get(ctx, id.Subject)
	require.NoError(t, err)
	require.True(t, got.LastLoginAt.Equal(later))
	_, err = s.Identities().Get(ctx, "nope")
	require.ErrorIs(t, err, store.ErrNotFound)
	require.ErrorIs(t, s.Identities().Create(ctx, id), store.ErrConflict)
}

func newDrop(owner, slug string) *store.Drop {
	days := 7
	exp := T.Add(7 * 24 * time.Hour)
	return &store.Drop{Type: store.TypeSite, ID: newID(), Slug: slug, OwnerID: owner, RetentionDays: &days, ExpiresAt: &exp, CreatedAt: T, UpdatedAt: T}
}

func testDrops(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("s@example.com")
	require.NoError(t, s.Users().Create(ctx, u))

	a := newDrop(u.ID, "alpha")
	require.NoError(t, s.Drops().Create(ctx, a))
	require.ErrorIs(t, s.Drops().Create(ctx, newDrop(u.ID, "alpha")), store.ErrConflict, "live slug is unique")

	got, err := s.Drops().GetBySlug(ctx, "alpha")
	require.NoError(t, err)
	require.Equal(t, a.ID, got.ID)
	require.Equal(t, 7, *got.RetentionDays)
	require.True(t, got.ExpiresAt.Equal(*a.ExpiresAt))
	require.Nil(t, got.CurrentDeployID)

	fired, err := s.Drops().SetCurrentDeploy(ctx, a.ID, "01DEPLOY", nil, T.Add(time.Minute))
	require.NoError(t, err)
	require.True(t, fired)
	require.NoError(t, s.Drops().SetRetention(ctx, a.ID, nil, nil, T.Add(time.Minute)))
	got, err = s.Drops().Get(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, "01DEPLOY", *got.CurrentDeployID)
	require.Nil(t, got.RetentionDays, "forever")
	require.Nil(t, got.ExpiresAt)

	n, err := s.Drops().CountLiveByOwner(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, 1, n)

	byType, err := s.Drops().CountLiveByType(ctx)
	require.NoError(t, err)
	require.Equal(t, map[string]int{store.TypeSite: 1}, byType)

	require.NoError(t, s.Drops().SoftDelete(ctx, a.ID, store.ReasonDeleted, T.Add(time.Hour)))
	require.ErrorIs(t, s.Drops().SoftDelete(ctx, a.ID, store.ReasonDeleted, T.Add(time.Hour)), store.ErrNotFound, "second delete")
	_, err = s.Drops().GetBySlug(ctx, "alpha")
	require.ErrorIs(t, err, store.ErrNotFound, "deleted rows are invisible by slug")
	byID, err := s.Drops().Get(ctx, a.ID)
	require.NoError(t, err, "but still readable by id")
	require.Equal(t, store.ReasonDeleted, byID.DeletedReason)
	require.NotNil(t, byID.DeletedAt)

	// Nor can a field-scoped write reach a soft-deleted row.
	fired, err = s.Drops().SetCurrentDeploy(ctx, a.ID, "01OTHER", nil, T.Add(2*time.Hour))
	require.ErrorIs(t, err, store.ErrNotFound, "a deleted drop is not pointed anywhere")
	require.False(t, fired)

	n, err = s.Drops().CountLiveByOwner(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, 0, n)
	require.NoError(t, s.Drops().Create(ctx, newDrop(u.ID, "alpha")), "slug reusable after soft delete")

	require.NoError(t, s.Drops().HardDelete(ctx, a.ID))
	_, err = s.Drops().Get(ctx, a.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
}

// testDropFieldWrites pins the column ownership store.DropRepo describes, because
// it is what the drop host's answers rest on: current_deploy_id is the flip's alone, and a retention
// change cannot carry it.
//
// The case it exists for is a real one. The retention change read a drop row, decoded a request body
// off the network, and wrote the row back whole, so a deploy that flipped in that window was
// reverted: a first deploy going live had its pointer written back to null, which left a published
// drop saying nothing was published on every replica, and a redeploy going live put the drop back on
// the deploy it had just superseded, whose objects the reaper purges once its grace elapses. So
// SetRetention writes two columns and updated_at by id and carries nothing else, and there is no
// whole-row drop write left to make the mistake with.
func testDropFieldWrites(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("fields@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	a := newDrop(u.ID, "fields")
	require.NoError(t, s.Drops().Create(ctx, a))
	d := deploy(a.ID, u.ID)
	d.Status, d.LeaseUntil = store.DeployLive, nil
	require.NoError(t, s.Deploys().Create(ctx, d))

	// The flip, through its own field-scoped write.
	fired, err := s.Drops().SetCurrentDeploy(ctx, a.ID, d.ID, nil, T.Add(time.Minute))
	require.NoError(t, err)
	require.True(t, fired)

	// The retention change, made from a copy of the row read before that flip. The copy says nothing
	// is serving and carries the old retention; neither can reach the row, because the write names
	// its own columns rather than taking the copy.
	stale := *a
	require.Nil(t, stale.CurrentDeployID, "the copy the retention change would have written back")
	foreverAt := T.Add(2 * time.Hour)
	require.NoError(t, s.Drops().SetRetention(ctx, stale.ID, nil, nil, foreverAt))

	got, err := s.Drops().Get(ctx, a.ID)
	require.NoError(t, err)
	require.NotNil(t, got.CurrentDeployID, "a retention change must not write the deploy pointer back to null")
	require.Equal(t, d.ID, *got.CurrentDeployID)
	require.Nil(t, got.RetentionDays, "forever")
	require.Nil(t, got.ExpiresAt)
	require.True(t, got.UpdatedAt.Equal(foreverAt))
	require.Equal(t, "fields", got.Slug, "and nothing else moved")
	require.Equal(t, u.ID, got.OwnerID)
	require.True(t, got.CreatedAt.Equal(T))

	// And back to a window, the other direction a client can ask for.
	days := 30
	exp := T.Add(30 * 24 * time.Hour)
	require.NoError(t, s.Drops().SetRetention(ctx, a.ID, &days, &exp, T.Add(3*time.Hour)))
	got, err = s.Drops().Get(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, 30, *got.RetentionDays)
	require.True(t, got.ExpiresAt.Equal(exp))
	require.Equal(t, d.ID, *got.CurrentDeployID, "still serving what it was serving")

	// SetRetention holds the same line SoftDelete's own contract does: a soft-deleted row is not
	// visible to it, so a retention change cannot keep alive a drop the reaper is about to purge.
	require.NoError(t, s.Drops().SoftDelete(ctx, a.ID, store.ReasonDeleted, T.Add(5*time.Hour)))
	require.ErrorIs(t, s.Drops().SetRetention(ctx, a.ID, &days, &exp, T.Add(6*time.Hour)), store.ErrNotFound,
		"SetRetention does not write a soft-deleted row")
	deleted, err := s.Drops().Get(ctx, a.ID)
	require.NoError(t, err)
	require.NotNil(t, deleted.DeletedAt)
	require.True(t, deleted.UpdatedAt.Equal(T.Add(5*time.Hour)), "and did not touch updated_at either")

	require.ErrorIs(t, s.Drops().SetRetention(ctx, newID(), &days, &exp, T), store.ErrNotFound, "nor a row that never existed")
}

// A name or description is NULL until something sets it: the page's fill writes NULL fields only,
// and an empty string written by a person is "none", which the fill leaves alone (design 2026-10-18
// section 2). A fill is not the person's change, so it leaves updated_at where it was.
func testDropNameAndDescription(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("names@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	a := newDrop(u.ID, "names")
	require.NoError(t, s.Drops().Create(ctx, a))
	got, err := s.Drops().Get(ctx, a.ID)
	require.NoError(t, err)
	require.Nil(t, got.Name)
	require.Nil(t, got.Description)

	require.NoError(t, s.Drops().FillNameDescription(ctx, a.ID, "Lunch vote", "", T))
	got, err = s.Drops().Get(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, "Lunch vote", *got.Name)
	require.Nil(t, got.Description, "an empty fill writes nothing")
	require.True(t, got.UpdatedAt.Equal(T), "a fill is not a change of the person's")

	require.NoError(t, s.Drops().FillNameDescription(ctx, a.ID, "Other", "From the page", T))
	got, err = s.Drops().Get(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, "Lunch vote", *got.Name, "a fill never overwrites")
	require.Equal(t, "From the page", *got.Description)

	later := T.Add(time.Minute)
	none := ""
	require.NoError(t, s.Drops().SetNameDescription(ctx, a.ID, &none, nil, later))
	got, err = s.Drops().Get(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, "", *got.Name, "explicitly none")
	require.Equal(t, "From the page", *got.Description, "a nil field is left as it is")
	require.True(t, got.UpdatedAt.Equal(later))

	require.NoError(t, s.Drops().FillNameDescription(ctx, a.ID, "Again", "", T))
	got, err = s.Drops().Get(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, "", *got.Name, "none is not NULL: the fill leaves it")

	require.ErrorIs(t, s.Drops().SetNameDescription(ctx, "missing", &none, nil, later), store.ErrNotFound)

	// A row created with a name keeps it.
	b := newDrop(u.ID, "named")
	name := "Team lunch"
	b.Name = &name
	require.NoError(t, s.Drops().Create(ctx, b))
	got, err = s.Drops().Get(ctx, b.ID)
	require.NoError(t, err)
	require.Equal(t, "Team lunch", *got.Name)
}

func testDropVisibilityAndRename(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("vis@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	a := newDrop(u.ID, "vis-a")
	require.NoError(t, s.Drops().Create(ctx, a))

	// A row created without a visibility is public: that is the column default and what every v0
	// drop was.
	got, err := s.Drops().Get(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, store.VisibilityPublic, got.Visibility)

	b := newDrop(u.ID, "vis-b")
	b.Visibility = store.VisibilityRestricted
	require.NoError(t, s.Drops().Create(ctx, b))
	got, err = s.Drops().Get(ctx, b.ID)
	require.NoError(t, err)
	require.Equal(t, store.VisibilityRestricted, got.Visibility, "a visibility given at creation is stored")

	at := T.Add(time.Hour)
	require.NoError(t, s.Drops().SetVisibility(ctx, a.ID, store.VisibilityRestricted, at))
	got, err = s.Drops().Get(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, store.VisibilityRestricted, got.Visibility)
	require.True(t, got.UpdatedAt.Equal(at))
	require.Equal(t, "vis-a", got.Slug, "and nothing else moved")
	require.ErrorIs(t, s.Drops().SetVisibility(ctx, newID(), store.VisibilityPublic, at), store.ErrNotFound)

	// Rename: the new name is free, so it lands; the old name is free at once.
	require.NoError(t, s.Drops().SetSlug(ctx, a.ID, "vis-renamed", at.Add(time.Minute)))
	got, err = s.Drops().Get(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, "vis-renamed", got.Slug)
	require.True(t, got.UpdatedAt.Equal(at.Add(time.Minute)), "and updated_at moved with the name")
	require.Equal(t, store.VisibilityRestricted, got.Visibility, "a rename carries no other column")
	_, err = s.Drops().GetBySlug(ctx, "vis-a")
	require.ErrorIs(t, err, store.ErrNotFound, "the old name is free")
	// Taken by a live row: refused, and the row is unchanged.
	require.ErrorIs(t, s.Drops().SetSlug(ctx, a.ID, "vis-b", at), store.ErrConflict)
	got, err = s.Drops().Get(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, "vis-renamed", got.Slug)
	// A deleted row's name is free for a rename, as it is for a create.
	gone := newDrop(u.ID, "vis-gone")
	require.NoError(t, s.Drops().Create(ctx, gone))
	require.NoError(t, s.Drops().SoftDelete(ctx, gone.ID, store.ReasonDeleted, at))
	require.NoError(t, s.Drops().SetSlug(ctx, a.ID, "vis-gone", at))
	require.ErrorIs(t, s.Drops().SetSlug(ctx, gone.ID, "whatever", at), store.ErrNotFound, "a deleted row cannot be renamed")
	require.ErrorIs(t, s.Drops().SetVisibility(ctx, gone.ID, store.VisibilityRestricted, at), store.ErrNotFound,
		"nor can a deleted row's visibility be changed")

	// vis-buried is held by a soft-deleted row and by nothing else, which is what makes the call
	// below a test of the live-rows-only half of the contract: vis-gone cannot be, because the rename
	// above gave that name to a live row as well, so it would answer true either way.
	buried := newDrop(u.ID, "vis-buried")
	require.NoError(t, s.Drops().Create(ctx, buried))
	require.NoError(t, s.Drops().SoftDelete(ctx, buried.ID, store.ReasonDeleted, at))

	// ExistingSlugs answers for live rows only, in one call.
	taken, err := s.Drops().ExistingSlugs(ctx, []string{"vis-gone", "vis-b", "vis-a", "vis-buried", "never"})
	require.NoError(t, err)
	require.Equal(t, map[string]bool{"vis-gone": true, "vis-b": true}, taken,
		"vis-buried is absent: a name only a deleted row holds is free")
	empty, err := s.Drops().ExistingSlugs(ctx, nil)
	require.NoError(t, err)
	require.Empty(t, empty)
}

// testDropPublishAndUnpublishedDelete pins the two field-scoped writes the lifecycle publishes and
// gives up with, and the reason both exist rather than being decisions a caller makes from a row it
// read. On Postgres a re-read inside a transaction takes no row lock and the failure path's read is
// outside a transaction altogether, so a caller that reads, decides and then writes is deciding
// from a copy. Here the condition is in the statement that writes.
func testDropPublishAndUnpublishedDelete(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("publish@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	a := newDrop(u.ID, "publish")
	require.NoError(t, s.Drops().Create(ctx, a))
	d := deploy(a.ID, u.ID)
	require.NoError(t, s.Deploys().Create(ctx, d))

	// A drop with nothing serving is what a failed first deploy frees, and the condition is met.
	unpublished := newDrop(u.ID, "unpublished")
	require.NoError(t, s.Drops().Create(ctx, unpublished))
	freed, err := s.Drops().SoftDeleteUnpublished(ctx, unpublished.ID, "", store.ReasonFailedFirstDeploy, T.Add(time.Minute))
	require.NoError(t, err)
	require.True(t, freed, "a drop that never published is a drop a failed first deploy frees")
	gone, err := s.Drops().Get(ctx, unpublished.ID)
	require.NoError(t, err)
	require.NotNil(t, gone.DeletedAt)
	require.Equal(t, store.ReasonFailedFirstDeploy, gone.DeletedReason)
	// And a second call finds nothing left to free rather than rewriting the timestamp.
	again, err := s.Drops().SoftDeleteUnpublished(ctx, unpublished.ID, "", store.ReasonFailedFirstDeploy, T.Add(2*time.Minute))
	require.NoError(t, err)
	require.False(t, again, "a row that is already deleted has nothing left to free")

	// A drop with a draft is not one a failure path may free: the draft is somebody's work.
	drafted := newDrop(u.ID, "drafted")
	require.NoError(t, s.Drops().Create(ctx, drafted))
	draft := deploy(drafted.ID, u.ID)
	draft.Status, draft.LeaseUntil = store.DeployReady, nil
	fin := T.Add(time.Minute)
	draft.FinishedAt = &fin
	require.NoError(t, s.Deploys().Create(ctx, draft))
	freed, err = s.Drops().SoftDeleteUnpublished(ctx, drafted.ID, "", store.ReasonFailedFirstDeploy, T.Add(2*time.Minute))
	require.NoError(t, err)
	require.False(t, freed, "a drop holding a ready deploy is not freed")
	kept, err := s.Drops().Get(ctx, drafted.ID)
	require.NoError(t, err)
	require.Nil(t, kept.DeletedAt)
	// The draft that protects a drop is that drop's own: another drop with nothing of its own is
	// still freed while this one stands, which is what the correlation in the condition buys.
	bare := newDrop(u.ID, "bare")
	require.NoError(t, s.Drops().Create(ctx, bare))
	freed, err = s.Drops().SoftDeleteUnpublished(ctx, bare.ID, "", store.ReasonFailedFirstDeploy, T.Add(3*time.Minute))
	require.NoError(t, err)
	require.True(t, freed, "another drop's draft does not hold this one open")

	// Publication moves the pointer and updated_at, and carries no other column: the retention this
	// row holds was written after the copy above was read, and it survives.
	foreverAt := T.Add(30 * time.Minute)
	require.NoError(t, s.Drops().SetRetention(ctx, a.ID, nil, nil, foreverAt))
	publishedAt := T.Add(time.Hour)
	fired, err := s.Drops().SetCurrentDeploy(ctx, a.ID, d.ID, nil, publishedAt)
	require.NoError(t, err)
	require.True(t, fired, "a drop that points nowhere yet is published by expecting no previous pointer")
	got, err := s.Drops().Get(ctx, a.ID)
	require.NoError(t, err)
	require.NotNil(t, got.CurrentDeployID)
	require.Equal(t, d.ID, *got.CurrentDeployID)
	require.True(t, got.UpdatedAt.Equal(publishedAt))
	require.Nil(t, got.RetentionDays, "publication carries no retention of its own")
	require.Nil(t, got.ExpiresAt)
	require.Equal(t, "publish", got.Slug, "and nothing else moved")
	require.Equal(t, u.ID, got.OwnerID)

	// The drop has published now, so the failure path's delete refuses it. This is the interleaving
	// that made the condition a statement: a flip commits, and the first deploy's cleanup then asks
	// to free the slug of a drop somebody is serving.
	freed, err = s.Drops().SoftDeleteUnpublished(ctx, a.ID, "", store.ReasonFailedFirstDeploy, T.Add(2*time.Hour))
	require.NoError(t, err)
	require.False(t, freed, "a drop that has published is not a drop a failed first deploy may delete")
	served, err := s.Drops().Get(ctx, a.ID)
	require.NoError(t, err)
	require.Nil(t, served.DeletedAt, "and the row is untouched")
	require.True(t, served.UpdatedAt.Equal(publishedAt))

	// An outright delete still goes through SoftDelete, which is the user's own act and does not ask
	// whether anything is serving. From then on publication cannot resurrect the row.
	// The pointer condition, which is what makes two publications on one drop exclusive. It is
	// null-safe in both directions: a nil expects a row that points nowhere and matches nothing once
	// the row points somewhere, and an expectation of the wrong id matches nothing either. Neither is
	// an error, because a pointer that moved is a fact the caller answers rather than a fault.
	second := &store.Deploy{ID: newID(), DropID: a.ID, Status: store.DeployReady, Source: "api", CreatedBy: u.ID, CreatedAt: T}
	require.NoError(t, s.Deploys().Create(ctx, second))
	fired, err = s.Drops().SetCurrentDeploy(ctx, a.ID, second.ID, nil, T.Add(90*time.Minute))
	require.NoError(t, err)
	require.False(t, fired, "a row that already points somewhere is not one a first publication may take")
	wrong := newID()
	fired, err = s.Drops().SetCurrentDeploy(ctx, a.ID, second.ID, &wrong, T.Add(91*time.Minute))
	require.NoError(t, err)
	require.False(t, fired, "nor one whose pointer is not what the caller read")
	still, err := s.Drops().Get(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, d.ID, *still.CurrentDeployID, "and a write that did not fire wrote nothing")
	require.True(t, still.UpdatedAt.Equal(publishedAt))
	fired, err = s.Drops().SetCurrentDeploy(ctx, a.ID, second.ID, &d.ID, T.Add(92*time.Minute))
	require.NoError(t, err)
	require.True(t, fired, "and the pointer the row actually holds moves it")
	moved, err := s.Drops().Get(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, second.ID, *moved.CurrentDeployID)
	require.NoError(t, s.Drops().SetRetention(ctx, a.ID, nil, nil, foreverAt), "and carried no retention with it")

	// An outright delete still goes through SoftDelete, which is the user's own act and does not ask
	// whether anything is serving. From then on publication cannot resurrect the row, and a row that
	// is gone is told apart from a pointer that moved: ErrNotFound rather than false.
	require.NoError(t, s.Drops().SoftDelete(ctx, a.ID, store.ReasonDeleted, T.Add(3*time.Hour)))
	_, err = s.Drops().SetCurrentDeploy(ctx, a.ID, d.ID, &second.ID, T.Add(4*time.Hour))
	require.ErrorIs(t, err, store.ErrNotFound,
		"a flip whose drop was deleted while its deploy ran fails rather than bringing the drop back")
	_, err = s.Drops().SetCurrentDeploy(ctx, newID(), d.ID, nil, T)
	require.ErrorIs(t, err, store.ErrNotFound, "nor a row that never existed")
}

// testDropOwnerLock pins LockOwner's contract, which is the half a single-process test can pin: it
// is refused outside a transaction, and inside one it does not fail. The exclusion itself is a
// property of two concurrent transactions, so it is demonstrated where two of them can be driven,
// in internal/deploy's interleaving tests against a live Postgres.
func testDropOwnerLock(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("lock@example.com")
	require.NoError(t, s.Users().Create(ctx, u))

	require.ErrorIs(t, s.Drops().LockOwner(ctx, u.ID), store.ErrOutsideTx,
		"a lock released before the insert it is meant to cover is not a lock, so asking for one outside a transaction is refused")
	require.NoError(t, s.Tx(ctx, func(tx store.Store) error {
		if err := tx.Drops().LockOwner(ctx, u.ID); err != nil {
			return err
		}
		// Twice in one transaction is what a retry looks like, and it must not deadlock against
		// itself: an advisory lock is re-entrant for the transaction holding it.
		if err := tx.Drops().LockOwner(ctx, u.ID); err != nil {
			return err
		}
		n, err := tx.Drops().CountLiveByOwner(ctx, u.ID)
		if err != nil {
			return err
		}
		require.Zero(t, n)
		return tx.Drops().Create(ctx, newDrop(u.ID, "locked"))
	}))
	n, err := s.Drops().CountLiveByOwner(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, 1, n, "the lock is released with the transaction and the insert it covered stands")
}

// testDropSlugIncludingDeleted pins the lookup the drop host resolves a slug with. It is the one
// lookup that sees deleted rows, and every rule about which row it picks is here: the live row wins,
// the newest deletion wins among the rest, and a purged name is unknown again.
func testDropSlugIncludingDeleted(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("del@example.com")
	require.NoError(t, s.Users().Create(ctx, u))

	_, err := s.Drops().GetBySlugIncludingDeleted(ctx, "never-existed")
	require.ErrorIs(t, err, store.ErrNotFound, "a name no row holds is not found")

	first := newDrop(u.ID, "reused")
	require.NoError(t, s.Drops().Create(ctx, first))
	got, err := s.Drops().GetBySlugIncludingDeleted(ctx, "reused")
	require.NoError(t, err)
	require.Equal(t, first.ID, got.ID, "a live row is what a live slug resolves to")
	require.Nil(t, got.DeletedAt)

	// Deleted, and now the difference from GetBySlug: the drop host has to be able to say the drop
	// was deleted, and when, rather than that the name was never used.
	deletedFirst := T.Add(time.Hour)
	require.NoError(t, s.Drops().SoftDelete(ctx, first.ID, store.ReasonDeleted, deletedFirst))
	_, err = s.Drops().GetBySlug(ctx, "reused")
	require.ErrorIs(t, err, store.ErrNotFound, "GetBySlug still sees live rows only")
	got, err = s.Drops().GetBySlugIncludingDeleted(ctx, "reused")
	require.NoError(t, err)
	require.Equal(t, first.ID, got.ID, "and the deleted row is what this lookup answers with")
	require.NotNil(t, got.DeletedAt)
	require.True(t, got.DeletedAt.Equal(deletedFirst))
	require.Equal(t, store.ReasonDeleted, got.DeletedReason)

	// A second life for the same name, deleted later. Two deleted rows now hold the slug, and the
	// newest deletion is the one a visitor following a link just lost.
	second := newDrop(u.ID, "reused")
	require.NoError(t, s.Drops().Create(ctx, second))
	deletedSecond := T.Add(2 * time.Hour)
	require.NoError(t, s.Drops().SoftDelete(ctx, second.ID, store.ReasonExpired, deletedSecond))
	got, err = s.Drops().GetBySlugIncludingDeleted(ctx, "reused")
	require.NoError(t, err)
	require.Equal(t, second.ID, got.ID, "the most recently deleted row wins")
	require.True(t, got.DeletedAt.Equal(deletedSecond))
	require.Equal(t, store.ReasonExpired, got.DeletedReason, "with its own reason, not the older row's")

	// The reuse case: a live row for a slug that has been deleted twice. The live row wins outright,
	// so a drop host shows the new drop rather than a page about somebody else's deletion.
	third := newDrop(u.ID, "reused")
	require.NoError(t, s.Drops().Create(ctx, third))
	got, err = s.Drops().GetBySlugIncludingDeleted(ctx, "reused")
	require.NoError(t, err)
	require.Equal(t, third.ID, got.ID, "the live row wins over every deleted one")
	require.Nil(t, got.DeletedAt)

	// And what the reaper leaves behind. With every row purged the name is unknown again, which is
	// the generic page returning rather than a defect.
	require.NoError(t, s.Drops().SoftDelete(ctx, third.ID, store.ReasonDeleted, T.Add(3*time.Hour)))
	for _, id := range []string{first.ID, second.ID, third.ID} {
		require.NoError(t, s.Drops().HardDelete(ctx, id))
	}
	_, err = s.Drops().GetBySlugIncludingDeleted(ctx, "reused")
	require.ErrorIs(t, err, store.ErrNotFound, "a purged name is not found again")
}

// testDropListByType is the ?type= filter (design 2026-10-02 section 4.4): absent lists all drops, a
// type with no drops is an empty page rather than an error.
func testDropListByType(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	empty, err := s.Drops().CountLiveByType(ctx)
	require.NoError(t, err)
	require.Equal(t, map[string]int{store.TypeSite: 0}, empty, "an install with no drops still has a count for site, at zero")

	u := user("types@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	require.NoError(t, s.Drops().Create(ctx, newDrop(u.ID, "one")))

	all, err := s.Drops().ListByOwner(ctx, u.ID, store.ListOptions{})
	require.NoError(t, err)
	require.Len(t, all.Items, 1)

	typed, err := s.Drops().ListByOwner(ctx, u.ID, store.ListOptions{Types: []string{store.TypeSite}})
	require.NoError(t, err)
	require.Len(t, typed.Items, 1)
	require.Equal(t, store.TypeSite, typed.Items[0].Type)

	mine, err := s.Drops().ListByOwner(ctx, u.ID, store.ListOptions{Types: []string{"bogus"}})
	require.NoError(t, err)
	require.Empty(t, mine.Items, "the owner's listing filters too")

	none, err := s.Drops().ListAll(ctx, store.ListOptions{Types: []string{"bogus"}})
	require.NoError(t, err)
	require.Empty(t, none.Items)
}

func testDropListing(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u1, u2 := user("l1@example.com"), user("l2@example.com")
	require.NoError(t, s.Users().Create(ctx, u1))
	require.NoError(t, s.Users().Create(ctx, u2))
	for i := 0; i < 5; i++ {
		st := newDrop(u1.ID, fmt.Sprintf("mine-%d", i))
		st.UpdatedAt = T.Add(time.Duration(i) * time.Minute)
		require.NoError(t, s.Drops().Create(ctx, st))
	}
	require.NoError(t, s.Drops().Create(ctx, newDrop(u2.ID, "theirs")))
	require.NoError(t, s.Drops().Create(ctx, newDrop(u2.ID, "snake_case")))
	require.NoError(t, s.Drops().Create(ctx, newDrop(u2.ID, "plain")))
	gone := newDrop(u1.ID, "gone")
	require.NoError(t, s.Drops().Create(ctx, gone))
	require.NoError(t, s.Drops().SoftDelete(ctx, gone.ID, store.ReasonDeleted, T))

	p1, err := s.Drops().ListByOwner(ctx, u1.ID, store.ListOptions{Limit: 2})
	require.NoError(t, err)
	require.Len(t, p1.Items, 2)
	require.Equal(t, "mine-4", p1.Items[0].Slug, "newest updated first")
	require.Equal(t, "mine-3", p1.Items[1].Slug)
	require.NotEmpty(t, p1.NextCursor)

	p2, err := s.Drops().ListByOwner(ctx, u1.ID, store.ListOptions{Limit: 2, Cursor: p1.NextCursor})
	require.NoError(t, err)
	require.Equal(t, []string{"mine-2", "mine-1"}, []string{p2.Items[0].Slug, p2.Items[1].Slug})

	p3, err := s.Drops().ListByOwner(ctx, u1.ID, store.ListOptions{Limit: 2, Cursor: p2.NextCursor})
	require.NoError(t, err)
	require.Len(t, p3.Items, 1)
	require.Equal(t, "mine-0", p3.Items[0].Slug)
	require.Empty(t, p3.NextCursor, "last page")

	all, err := s.Drops().ListAll(ctx, store.ListOptions{Limit: 100})
	require.NoError(t, err)
	require.Len(t, all.Items, 8, "deleted drops are excluded")

	q, err := s.Drops().ListAll(ctx, store.ListOptions{Limit: 100, Query: "THEIR"})
	require.NoError(t, err)
	require.Len(t, q.Items, 1)
	require.Equal(t, "theirs", q.Items[0].Slug)

	// The query is a literal substring, never a pattern: LIKE metacharacters match themselves.
	under, err := s.Drops().ListAll(ctx, store.ListOptions{Limit: 100, Query: "_"})
	require.NoError(t, err)
	require.Len(t, under.Items, 1, "_ is a literal underscore, not any single character")
	require.Equal(t, "snake_case", under.Items[0].Slug)

	pct, err := s.Drops().ListAll(ctx, store.ListOptions{Limit: 100, Query: "%"})
	require.NoError(t, err)
	require.Empty(t, pct.Items, "%% is a literal percent sign, not a wildcard")

	backslash, err := s.Drops().ListAll(ctx, store.ListOptions{Limit: 100, Query: `\`})
	require.NoError(t, err)
	require.Empty(t, backslash.Items, "an escape character in the query is itself escaped")

	// A cursor the store never issued is caller error, mapped to 400 by the API, not a 500. The
	// cursor is opaque, so the suite only feeds it values no encoding could have produced.
	for _, bad := range []string{
		"not-base64!!",
		base64.RawURLEncoding.EncodeToString([]byte("garbage")),
		base64.RawURLEncoding.EncodeToString([]byte(T.Format(time.RFC3339Nano))), // a lone timestamp, no id
		p1.NextCursor + "!",
	} {
		_, err = s.Drops().ListAll(ctx, store.ListOptions{Cursor: bad})
		require.ErrorIs(t, err, store.ErrInvalidCursor, bad)
	}
}

// testDropVisibleTo holds the visibility filter to the three things it admits and to nothing else.
// The fixture is built so that every assertion rests on one branch of the clause: priv and restr are
// restricted rows that only the filter excludes, so a dropped clause cannot be masked by the owner
// condition, and each carries a resolved grant, so the grant branch is what returns them (priv is the
// second granted row the paging needs; the name is from when it was a private drop); unlinked is
// restricted and carries a grant that no login has resolved, so it is what a query matching any
// grant row, rather than one resolved to this user, would wrongly return.
func testDropVisibleTo(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	owner, viewer, stranger := user("vo@example.com"), user("vv@example.com"), user("vs@example.com")
	for _, u := range []*store.User{owner, viewer, stranger} {
		require.NoError(t, s.Users().Create(ctx, u))
	}
	// Each row gets its own updated_at, so the list order is fixed and the keyset cursor below walks
	// a known sequence rather than whatever order the ids happened to fall in.
	mk := func(slug, vis string, minute int) *store.Drop {
		st := newDrop(owner.ID, slug)
		st.Visibility = vis
		st.UpdatedAt = T.Add(time.Duration(minute) * time.Minute)
		require.NoError(t, s.Drops().Create(ctx, st))
		return st
	}
	mk("pub", store.VisibilityPublic, 0)
	priv := mk("priv", store.VisibilityRestricted, 1)
	restr := mk("restr", store.VisibilityRestricted, 2)
	unlinked := mk("unlinked", store.VisibilityRestricted, 3)
	require.NoError(t, s.Grants().Add(ctx, &store.Grant{DropID: restr.ID, Email: viewer.Email, AddedBy: owner.ID, AddedAt: T}))
	// A grant counts on every visibility (design 2026-10-04 section 4).
	require.NoError(t, s.Grants().Add(ctx, &store.Grant{DropID: priv.ID, Email: viewer.Email, AddedBy: owner.ID, AddedAt: T}))
	// A grant for an address no one has logged in with is unresolved, and an unresolved grant opens
	// nothing for anybody.
	require.NoError(t, s.Grants().Add(ctx, &store.Grant{DropID: unlinked.ID, Email: "nobody@example.com", AddedBy: owner.ID, AddedAt: T}))

	slugs := func(p store.Page[store.Drop]) []string {
		out := []string{}
		for _, it := range p.Items {
			out = append(out, it.Slug)
		}
		return out
	}
	all, err := s.Drops().ListByOwner(ctx, owner.ID, store.ListOptions{Limit: 10})
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"pub", "priv", "restr", "unlinked"}, slugs(all), "no filter, every row")

	own, err := s.Drops().ListByOwner(ctx, owner.ID, store.ListOptions{Limit: 10, VisibleTo: owner.ID})
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"pub", "priv", "restr", "unlinked"}, slugs(own), "the owner sees everything")

	granted, err := s.Drops().ListByOwner(ctx, owner.ID, store.ListOptions{Limit: 10, VisibleTo: viewer.ID})
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"pub", "priv", "restr"}, slugs(granted), "a grantee sees public and every drop shared with them")

	other, err := s.Drops().ListByOwner(ctx, owner.ID, store.ListOptions{Limit: 10, VisibleTo: stranger.ID})
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"pub"}, slugs(other), "a stranger sees public alone")

	// The filter belongs to the query, not to the page: a page is a page of visible rows, and the
	// cursor walks the visible ones alone.
	first, err := s.Drops().ListByOwner(ctx, owner.ID, store.ListOptions{Limit: 1, VisibleTo: viewer.ID})
	require.NoError(t, err)
	require.Equal(t, []string{"restr"}, slugs(first), "newest visible first, the invisible newer rows skipped")
	require.NotEmpty(t, first.NextCursor)
	second, err := s.Drops().ListByOwner(ctx, owner.ID, store.ListOptions{Limit: 1, VisibleTo: viewer.ID, Cursor: first.NextCursor})
	require.NoError(t, err)
	require.Equal(t, []string{"priv"}, slugs(second), "the next page is the next visible row")
	require.NotEmpty(t, second.NextCursor)
	third, err := s.Drops().ListByOwner(ctx, owner.ID, store.ListOptions{Limit: 1, VisibleTo: viewer.ID, Cursor: second.NextCursor})
	require.NoError(t, err)
	require.Equal(t, []string{"pub"}, slugs(third))
	require.Empty(t, third.NextCursor, "last page")

	// The filter composes with the query and the cursor like any other condition.
	q, err := s.Drops().ListByOwner(ctx, owner.ID, store.ListOptions{Limit: 2, VisibleTo: viewer.ID, Query: "r"})
	require.NoError(t, err)
	require.Equal(t, []string{"restr", "priv"}, slugs(q))
	require.Empty(t, q.NextCursor)
}

func testDropClaims(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("c@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	now := T
	past, future := now.Add(-time.Hour), now.Add(time.Hour)
	expired := newDrop(u.ID, "expired")
	expired.ExpiresAt = &past
	alive := newDrop(u.ID, "alive")
	alive.ExpiresAt = &future
	forever := newDrop(u.ID, "forever")
	forever.ExpiresAt, forever.RetentionDays = nil, nil
	for _, st := range []*store.Drop{expired, alive, forever} {
		require.NoError(t, s.Drops().Create(ctx, st))
	}

	claimed, err := s.Drops().ClaimExpired(ctx, now, 10)
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	require.Equal(t, "expired", claimed[0].Slug)
	require.Equal(t, store.ReasonExpired, claimed[0].DeletedReason)
	require.NotNil(t, claimed[0].DeletedAt)
	require.True(t, claimed[0].DeletedAt.Equal(now), "deleted_at is the claim instant, not the expiry")
	require.Nil(t, claimed[0].LeaseUntil, "expiry does not lease, the purge claim does")

	again, err := s.Drops().ClaimExpired(ctx, now, 10)
	require.NoError(t, err)
	require.Empty(t, again, "already claimed")

	lease := now.Add(5 * time.Minute)
	// The cutoff is the grace period between expiry and purge. The row was deleted at now, so a cutoff
	// one second earlier leaves it alone and a cutoff of now takes it.
	early, err := s.Drops().ClaimForPurge(ctx, now.Add(-time.Second), now, lease, 10)
	require.NoError(t, err)
	require.Empty(t, early, "deleted after the cutoff, not yet purgeable")
	purge, err := s.Drops().ClaimForPurge(ctx, now, now, lease, 10)
	require.NoError(t, err)
	require.Len(t, purge, 1)
	require.Equal(t, expired.ID, purge[0].ID)
	// The returned row carries the new lease, not now: a driver that swapped the two arguments
	// would write a lease already in the past and every worker would claim the same row.
	require.NotNil(t, purge[0].LeaseUntil)
	require.True(t, purge[0].LeaseUntil.Equal(lease), "returned lease is leaseUntil, got %s", purge[0].LeaseUntil)
	stored, err := s.Drops().Get(ctx, expired.ID)
	require.NoError(t, err)
	require.True(t, stored.LeaseUntil.Equal(lease), "and it is what was written")

	blocked, err := s.Drops().ClaimForPurge(ctx, now.Add(time.Minute), now.Add(time.Minute), now.Add(6*time.Minute), 10)
	require.NoError(t, err)
	require.Empty(t, blocked, "lease held by another worker")

	retaken, err := s.Drops().ClaimForPurge(ctx, lease.Add(time.Second), lease.Add(time.Second), lease.Add(6*time.Minute), 10)
	require.NoError(t, err)
	require.Len(t, retaken, 1, "lapsed lease is retaken")
	require.True(t, retaken[0].LeaseUntil.Equal(lease.Add(6*time.Minute)), "with the new lease")
}

func deploy(drop, by string) *store.Deploy {
	lease := T.Add(2 * time.Minute)
	return &store.Deploy{ID: newID(), DropID: drop, Status: store.DeployPending, Source: "api", CreatedBy: by, CreatedAt: T, LeaseUntil: &lease}
}

func testDeploys(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("d@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	st := newDrop(u.ID, "dep")
	require.NoError(t, s.Drops().Create(ctx, st))

	d1 := deploy(st.ID, u.ID)
	require.NoError(t, s.Deploys().Create(ctx, d1))
	require.ErrorIs(t, s.Deploys().Create(ctx, deploy(st.ID, u.ID)), store.ErrConflict, "one pending per drop")

	got, err := s.Deploys().Get(ctx, d1.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployPending, got.Status)
	require.True(t, got.LeaseUntil.Equal(*d1.LeaseUntil))

	newLease := T.Add(10 * time.Minute)
	require.NoError(t, s.Deploys().RenewLease(ctx, d1.ID, newLease))
	got, err = s.Deploys().Get(ctx, d1.ID)
	require.NoError(t, err)
	require.True(t, got.LeaseUntil.Equal(newLease))
	require.ErrorIs(t, s.Deploys().RenewLease(ctx, "missing", newLease), store.ErrNotFound)

	// RenewLeaseHeld is the conditional half, and it is what a pass working through a batch of
	// claimed rows renews with: a pass that has outrun its own claim must not be able to take the
	// row back. The comparison is the exact complement of the claims', so a lease is held through its
	// own instant and lapsed strictly after it.
	longer := newLease.Add(time.Minute)
	held, err := s.Deploys().RenewLeaseHeld(ctx, d1.ID, newLease, longer)
	require.NoError(t, err)
	require.True(t, held, "a lease is still held at exactly lease_until")
	got, err = s.Deploys().Get(ctx, d1.ID)
	require.NoError(t, err)
	require.True(t, got.LeaseUntil.Equal(longer), "and the renewal moved it")

	held, err = s.Deploys().RenewLeaseHeld(ctx, d1.ID, longer.Add(time.Millisecond), T.Add(time.Hour))
	require.NoError(t, err)
	require.False(t, held, "a lapsed lease is not one this caller may extend")
	held, err = s.Deploys().RenewLeaseHeld(ctx, "missing", newLease, longer)
	require.NoError(t, err)
	require.False(t, held, "and a row nobody can find is a refusal rather than an error, as every condition here is")
	got, err = s.Deploys().Get(ctx, d1.ID)
	require.NoError(t, err)
	require.True(t, got.LeaseUntil.Equal(longer), "a refused renewal writes nothing")

	fin := T.Add(time.Minute)
	got.Status = store.DeployLive
	got.FileCount = 3
	got.TotalBytes = 1234
	got.FinishedAt = &fin
	got.LeaseUntil = nil
	require.NoError(t, s.Deploys().Update(ctx, got))

	// A pending deploy without a lease could never be reclaimed: ClaimLapsedPending works through
	// the lease, so the row would hold the drop's one pending slot forever. The store rejects it.
	noLease := deploy(st.ID, u.ID)
	noLease.LeaseUntil = nil
	require.Error(t, s.Deploys().Create(ctx, noLease), "a pending deploy must carry a lease")
	_, err = s.Deploys().Get(ctx, noLease.ID)
	require.ErrorIs(t, err, store.ErrNotFound, "and no row is left behind")

	d2 := deploy(st.ID, u.ID)
	require.NoError(t, s.Deploys().Create(ctx, d2), "a new pending deploy is allowed once the first is live")

	list, err := s.Deploys().ListByDrop(ctx, st.ID)
	require.NoError(t, err)
	require.Len(t, list, 2)
	require.Equal(t, d2.ID, list[0].ID, "newest first")
	require.Equal(t, 3, list[1].FileCount)

	require.NoError(t, s.Deploys().DeleteByDrop(ctx, st.ID))
	list, err = s.Deploys().ListByDrop(ctx, st.ID)
	require.NoError(t, err)
	require.Empty(t, list)
}

// testDeployVersions is the numbering contract: every deploy has a number within its drop, counting
// from 1, assigned by the driver and never reused. It is what a preview address names, so a repeat
// or a silent zero is two versions at one address.
func testDeployVersions(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("dv@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	st := newDrop(u.ID, "dver")
	require.NoError(t, s.Drops().Create(ctx, st))
	other := newDrop(u.ID, "dver-other")
	require.NoError(t, s.Drops().Create(ctx, other))

	// settle moves a pending deploy to a terminal status so the drop's one pending slot is free.
	settle := func(d *store.Deploy, status store.DeployStatus) {
		t.Helper()
		fin := T.Add(time.Minute)
		d.Status, d.FinishedAt, d.LeaseUntil = status, &fin, nil
		require.NoError(t, s.Deploys().Update(ctx, d))
	}

	first := deploy(st.ID, u.ID)
	require.NoError(t, s.Deploys().Create(ctx, first))
	require.Equal(t, 1, first.Version, "Create writes the assigned number back into the struct")
	settle(first, store.DeployFailed)

	second := deploy(st.ID, u.ID)
	require.NoError(t, s.Deploys().Create(ctx, second))
	require.Equal(t, 2, second.Version, "a failed deploy still consumed its number")
	settle(second, store.DeployLive)

	o := deploy(other.ID, u.ID)
	require.NoError(t, s.Deploys().Create(ctx, o))
	require.Equal(t, 1, o.Version, "versions are scoped to the drop, so a second drop starts again at 1")

	got, err := s.Deploys().DeployByVersion(ctx, st.ID, 2)
	require.NoError(t, err)
	require.Equal(t, second.ID, got.ID)

	// The property that replaces "another drop's deploy is refused". A version number is only
	// meaningful within its drop, so both drops have a version 1, and the lookup being scoped is
	// what keeps them apart: there is no cross-drop read to refuse.
	mine, err := s.Deploys().DeployByVersion(ctx, st.ID, 1)
	require.NoError(t, err)
	require.Equal(t, first.ID, mine.ID)
	theirs, err := s.Deploys().DeployByVersion(ctx, other.ID, 1)
	require.NoError(t, err)
	require.Equal(t, o.ID, theirs.ID)
	require.NotEqual(t, mine.ID, theirs.ID, "one number, two drops, two deploys")

	_, err = s.Deploys().DeployByVersion(ctx, st.ID, 99)
	require.ErrorIs(t, err, store.ErrNotFound)

	// ListByDrop orders by version now, newest first. The two deploys above share the fixed clock T
	// and carry ascending ULIDs, so "created_at DESC, id DESC" returns [2, 1] as well and this
	// assertion would pass whether or not the ordering was ever changed. Backdating the second one
	// separates the two orders: by time it is oldest, by version it is newest.
	back := deploy(st.ID, u.ID)
	back.CreatedAt = T.Add(-time.Hour)
	require.NoError(t, s.Deploys().Create(ctx, back))
	require.Equal(t, 3, back.Version, "the number follows insertion, not the timestamp")
	settle(back, store.DeployLive)

	list, err := s.Deploys().ListByDrop(ctx, st.ID)
	require.NoError(t, err)
	require.Len(t, list, 3)
	require.Equal(t, []int{3, 2, 1}, []int{list[0].Version, list[1].Version, list[2].Version},
		"ordered by version; the old created_at ordering would put the backdated row last")
}

// testDeployTransition pins the conditional write every status change goes through, and it is the
// contract two Criticals turned on: the janitor writing failed over a deploy that had gone live, and
// a flip writing live over a deploy the janitor had failed and purged. store.DeployRepo has both.
// What the store owes each caller is that the status it read is checked by the statement that
// writes, and that a write which did not fire says so instead of looking like success.
func testDeployTransition(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("trans@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	st := newDrop(u.ID, "trans")
	require.NoError(t, s.Drops().Create(ctx, st))
	d := deploy(st.ID, u.ID)
	require.NoError(t, s.Deploys().Create(ctx, d))

	// The flip: pending to live, from the status its own read returned.
	fin := T.Add(time.Minute)
	live := *d
	live.Status, live.FileCount, live.TotalBytes, live.FinishedAt, live.LeaseUntil = store.DeployLive, 3, 1234, &fin, nil
	fired, err := s.Deploys().Transition(ctx, &live, store.DeployPending)
	require.NoError(t, err)
	require.True(t, fired, "the row was pending, which is what this caller read")
	got, err := s.Deploys().Get(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployLive, got.Status)
	require.Equal(t, 3, got.FileCount)
	require.Nil(t, got.LeaseUntil)

	// The janitor, arriving with a copy read before that flip. This is the write that turned a
	// published drop into a purged one, and it does not fire.
	stale := *d
	require.Equal(t, store.DeployPending, stale.Status, "the copy the janitor claimed")
	stale.Status, stale.Error, stale.FinishedAt, stale.LeaseUntil = store.DeployFailed, "abandoned", &fin, nil
	fired, err = s.Deploys().Transition(ctx, &stale, store.DeployPending)
	require.NoError(t, err)
	require.False(t, fired, "the row is no longer pending, so a write from that copy is refused")
	unchanged, err := s.Deploys().Get(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployLive, unchanged.Status, "and it wrote nothing at all")
	require.Empty(t, unchanged.Error)
	require.Equal(t, 3, unchanged.FileCount)

	// The other direction, which is the same defect mirrored: a flip whose re-read saw pending
	// writing live over a deploy the janitor failed and purged in between.
	failed := *d
	failed.Status, failed.Error, failed.PurgedAt = store.DeployFailed, "abandoned", &fin
	fired, err = s.Deploys().Transition(ctx, &failed, store.DeployLive)
	require.NoError(t, err)
	require.True(t, fired)
	revived := *d
	revived.Status = store.DeployLive
	fired, err = s.Deploys().Transition(ctx, &revived, store.DeployPending)
	require.NoError(t, err)
	require.False(t, fired, "a failed and purged deploy cannot be written live from a stale pending read")
	still, err := s.Deploys().Get(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployFailed, still.Status)
	require.NotNil(t, still.PurgedAt, "and its purge stamp stands")

	// A write that carries no status change passes the status it read, and gets the same guarantee.
	purge := *still
	purged := T.Add(2 * time.Minute)
	purge.PurgedAt, purge.LeaseUntil = &purged, nil
	fired, err = s.Deploys().Transition(ctx, &purge, store.DeployFailed)
	require.NoError(t, err)
	require.True(t, fired)

	// A row that is gone is reported the same way a row that moved is: false, and no error. A caller
	// that may not act on a deploy it can no longer find has one answer for both.
	missing := *d
	missing.ID = newID()
	fired, err = s.Deploys().Transition(ctx, &missing, store.DeployPending)
	require.NoError(t, err)
	require.False(t, fired, "a deploy nobody can find is not one this caller may act on either")
}

// testDeployTransitionUnleased pins the lease half of the same contract, which publishing a kept
// version needs and a flip must not have. The reaper's claim leases a finished row and leaves its
// status alone, so the status condition alone would let a publish write live over a version whose
// objects that pass is already deleting; store.DeployRepo says the rest.
func testDeployTransitionUnleased(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("unleased@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	st := newDrop(u.ID, "unleased")
	require.NoError(t, s.Drops().Create(ctx, st))
	d := deploy(st.ID, u.ID)
	fin := T.Add(time.Minute)
	d.Status, d.FinishedAt, d.LeaseUntil = store.DeploySuperseded, &fin, nil
	require.NoError(t, s.Deploys().Create(ctx, d))

	// Unleased, so it behaves exactly as Transition does.
	now := T.Add(time.Hour)
	back := *d
	back.Status, back.SupersededAt = store.DeployLive, nil
	fired, err := s.Deploys().TransitionUnleased(ctx, &back, store.DeploySuperseded, now)
	require.NoError(t, err)
	require.True(t, fired, "a version nothing holds is one a publish may take")
	got, err := s.Deploys().Get(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployLive, got.Status)

	// Put it back and let the reaper claim it: a lease that has not lapsed refuses the write, and
	// the refusal is a fact rather than an error, like every other condition here.
	superseded := *got
	superseded.Status, superseded.SupersededAt = store.DeploySuperseded, &fin
	fired, err = s.Deploys().Transition(ctx, &superseded, store.DeployLive)
	require.NoError(t, err)
	require.True(t, fired)
	claimed, err := s.Deploys().ClaimUnpurged(ctx, []store.DeployStatus{store.DeploySuperseded},
		now, now, now.Add(5*time.Minute), 0, 10)
	require.NoError(t, err)
	require.Len(t, claimed, 1, "the reaper has to have claimed it for this to be about anything")

	again := *d
	again.Status, again.SupersededAt, again.LeaseUntil = store.DeployLive, nil, nil
	fired, err = s.Deploys().TransitionUnleased(ctx, &again, store.DeploySuperseded, now)
	require.NoError(t, err)
	require.False(t, fired, "a version the reaper holds is not one a publish may take")
	held, err := s.Deploys().Get(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeploySuperseded, held.Status, "and the write left the row alone")
	require.NotNil(t, held.LeaseUntil, "the claim's lease included")

	// The plain Transition has no such condition, which is what a flip depends on: a pending deploy
	// holds the lease that says its upload is still its replica's.
	fired, err = s.Deploys().Transition(ctx, &again, store.DeploySuperseded)
	require.NoError(t, err)
	require.True(t, fired, "the unconditional-on-lease write is still there for the flip")

	// And a lease that has lapsed is no lease: the claim it came from is one nobody renewed.
	lapsed := *held
	lapsed.Status, lapsed.LeaseUntil = store.DeploySuperseded, nil
	fired, err = s.Deploys().Transition(ctx, &lapsed, store.DeployLive)
	require.NoError(t, err)
	require.True(t, fired)
	stillLeased := *held
	stillLeased.Status = store.DeploySuperseded
	fired, err = s.Deploys().Transition(ctx, &stillLeased, store.DeploySuperseded)
	require.NoError(t, err)
	require.True(t, fired, "the lease is put back so that only time is what differs")
	// The boundary, which is where the two lease predicates in this package have to agree: a lease is
	// held through its own instant and lapses strictly after it, which is the comparison both claims
	// make when they decide a lease is free to take. At exactly lease_until nothing may claim the row
	// and nothing may write through it either.
	at := *held.LeaseUntil
	boundary := *d
	boundary.Status, boundary.SupersededAt, boundary.LeaseUntil = store.DeployLive, nil, nil
	fired, err = s.Deploys().TransitionUnleased(ctx, &boundary, store.DeploySuperseded, at)
	require.NoError(t, err)
	require.False(t, fired, "at exactly lease_until the lease is still held")
	stillClaimable, err := s.Deploys().ClaimUnpurged(ctx, []store.DeployStatus{store.DeploySuperseded},
		at, at, at.Add(time.Minute), 0, 10)
	require.NoError(t, err)
	require.Empty(t, stillClaimable, "and the claim reads the same instant the same way")

	after := *d
	after.Status, after.SupersededAt, after.LeaseUntil = store.DeployLive, nil, nil
	fired, err = s.Deploys().TransitionUnleased(ctx, &after, store.DeploySuperseded, at.Add(time.Millisecond))
	require.NoError(t, err)
	require.True(t, fired, "and one millisecond later it holds nothing")
}

// testDeployPurging: MarkPurging fires only under a live lease on a finished row that is not live,
// and from then on TransitionUnleased refuses the row whatever its lease says. purged_at never goes
// back to null through a whole-row write from a stale copy.
func testDeployPurging(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("purging@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	drop := newDrop(u.ID, "purging")
	require.NoError(t, s.Drops().Create(ctx, drop))
	d := deploy(drop.ID, u.ID)
	d.Status = store.DeploySuperseded
	end := T
	d.FinishedAt, d.SupersededAt = &end, &end
	require.NoError(t, s.Deploys().Create(ctx, d))

	now := T.Add(time.Hour)
	marked, err := s.Deploys().MarkPurging(ctx, d.ID, now)
	require.NoError(t, err)
	require.False(t, marked, "no lease, no purge")

	claimed, err := s.Deploys().ClaimUnpurged(ctx, []store.DeployStatus{store.DeploySuperseded}, now, now, now.Add(time.Minute), 0, 10)
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	marked, err = s.Deploys().MarkPurging(ctx, d.ID, now)
	require.NoError(t, err)
	require.True(t, marked)
	again, err := s.Deploys().MarkPurging(ctx, d.ID, now.Add(time.Second))
	require.NoError(t, err)
	require.True(t, again, "a repeat under the same lease fires")
	got, err := s.Deploys().Get(ctx, d.ID)
	require.NoError(t, err)
	require.NotNil(t, got.PurgingAt)
	require.True(t, got.PurgingAt.Equal(now), "and keeps the first stamp")

	lapsed := now.Add(2 * time.Minute)
	live := *got
	live.Status, live.SupersededAt, live.LeaseUntil = store.DeployLive, nil, nil
	fired, err := s.Deploys().TransitionUnleased(ctx, &live, store.DeploySuperseded, lapsed)
	require.NoError(t, err)
	require.False(t, fired, "a lapsed lease does not make a purging row publishable")

	// A stale copy written back after the purge finished keeps the stamp.
	stale := *got
	done := now.Add(30 * time.Second)
	got.PurgedAt, got.LeaseUntil = &done, nil
	fired, err = s.Deploys().Transition(ctx, got, store.DeploySuperseded)
	require.NoError(t, err)
	require.True(t, fired)
	stale.PurgedAt = nil
	fired, err = s.Deploys().Transition(ctx, &stale, store.DeploySuperseded)
	require.NoError(t, err)
	require.True(t, fired)
	final, err := s.Deploys().Get(ctx, d.ID)
	require.NoError(t, err)
	require.NotNil(t, final.PurgedAt, "purged_at does not go back to null")
	marked, err = s.Deploys().MarkPurging(ctx, d.ID, now)
	require.NoError(t, err)
	require.False(t, marked, "nor is a purged row stamped again")
}

func testDeployClaims(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("dc@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	stA, stB, stC := newDrop(u.ID, "a"), newDrop(u.ID, "b"), newDrop(u.ID, "c")
	for _, st := range []*store.Drop{stA, stB, stC} {
		require.NoError(t, s.Drops().Create(ctx, st))
	}
	now := T.Add(time.Hour)

	lapsed := deploy(stA.ID, u.ID) // lease at T+2m, now is T+1h
	require.NoError(t, s.Deploys().Create(ctx, lapsed))
	fresh := deploy(stB.ID, u.ID)
	freshLease := now.Add(time.Minute)
	fresh.LeaseUntil = &freshLease
	require.NoError(t, s.Deploys().Create(ctx, fresh))

	pendingLease := now.Add(5 * time.Minute)
	claimed, err := s.Deploys().ClaimLapsedPending(ctx, now, pendingLease, 10)
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	require.Equal(t, lapsed.ID, claimed[0].ID)
	// The claim's whole point is the new lease, so the returned row must carry it and not now:
	// a driver that swapped the two arguments would hand out a lease that has already lapsed.
	require.NotNil(t, claimed[0].LeaseUntil)
	require.True(t, claimed[0].LeaseUntil.Equal(pendingLease), "returned lease is leaseUntil, got %s", claimed[0].LeaseUntil)
	stored, err := s.Deploys().Get(ctx, lapsed.ID)
	require.NoError(t, err)
	require.True(t, stored.LeaseUntil.Equal(pendingLease), "and it is what was written")
	again, err := s.Deploys().ClaimLapsedPending(ctx, now, pendingLease, 10)
	require.NoError(t, err)
	require.Empty(t, again, "lease now held")

	old := deploy(stC.ID, u.ID)
	oldAt := now.Add(-10 * time.Minute)
	old.Status = store.DeploySuperseded
	old.SupersededAt = &oldAt
	old.LeaseUntil = nil
	require.NoError(t, s.Deploys().Create(ctx, old))
	recent := deploy(stC.ID, u.ID)
	recentAt := now.Add(-10 * time.Second)
	recent.Status = store.DeploySuperseded
	recent.SupersededAt = &recentAt
	recent.LeaseUntil = nil
	require.NoError(t, s.Deploys().Create(ctx, recent))

	cutoff := now.Add(-time.Minute)
	supLease := now.Add(5 * time.Minute)
	sup, err := s.Deploys().ClaimUnpurged(ctx, []store.DeployStatus{store.DeploySuperseded}, cutoff, now, supLease, 0, 10)
	require.NoError(t, err)
	require.Len(t, sup, 1, "only the one older than the grace period")
	require.Equal(t, old.ID, sup[0].ID)
	// ClaimUnpurged takes cutoff, now and leaseUntil positionally: the returned lease pins which
	// one is written, so swapping now and leaseUntil cannot pass unnoticed.
	require.NotNil(t, sup[0].LeaseUntil)
	require.True(t, sup[0].LeaseUntil.Equal(supLease), "returned lease is leaseUntil, got %s", sup[0].LeaseUntil)
	held, err := s.Deploys().Get(ctx, old.ID)
	require.NoError(t, err)
	require.True(t, held.LeaseUntil.Equal(supLease), "and it is what was written")

	purged := now
	sup[0].PurgedAt = &purged
	sup[0].LeaseUntil = nil
	require.NoError(t, s.Deploys().Update(ctx, &sup[0]))
	noneLease := now.Add(2 * time.Hour)
	none, err := s.Deploys().ClaimUnpurged(ctx, []store.DeployStatus{store.DeploySuperseded}, now.Add(time.Hour), now.Add(time.Hour), noneLease, 0, 10)
	require.NoError(t, err)
	require.Len(t, none, 1, "recent one is claimable once past the cutoff; purged one never again")
	require.Equal(t, recent.ID, none[0].ID)
	require.True(t, none[0].LeaseUntil.Equal(noneLease))

	failed := deploy(stA.ID, u.ID)
	failed.ID = newID()
	failed.Status = store.DeployFailed
	failedAt := now.Add(-time.Minute)
	failed.FinishedAt = &failedAt
	failed.LeaseUntil = nil
	require.NoError(t, s.Deploys().Create(ctx, failed))
	failedLease := now.Add(7 * time.Minute)
	f, err := s.Deploys().ClaimUnpurged(ctx, []store.DeployStatus{store.DeployFailed}, now, now, failedLease, 0, 10)
	require.NoError(t, err)
	require.Len(t, f, 1)
	require.Equal(t, failed.ID, f[0].ID)
	require.NotNil(t, f[0].LeaseUntil)
	require.True(t, f[0].LeaseUntil.Equal(failedLease), "returned lease is leaseUntil, got %s", f[0].LeaseUntil)
}

// testKeptVersions pins the ranking rule of design 2026-09-14 section 6.5: per drop, the newest keep
// candidates by created_at are never claimable, whatever their status among ready and superseded,
// and a draft newer than the live deploy is therefore safe.
//
// Every clause of the statement is held up by a row only that clause excludes: the live deploy and
// the failed one for the status filter, a purged row for purged_at, one drop beside another for the
// partition, and a superseded deploy inside the grace period for the cutoff. A tie in created_at is
// broken by id descending, so the newer-looking id is the one kept, and that is asserted too because
// the kept count depends on the order the tie is resolved in.
func testKeptVersions(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("kv@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	st := newDrop(u.ID, "kv")
	require.NoError(t, s.Drops().Create(ctx, st))
	other := newDrop(u.ID, "kv-other")
	require.NoError(t, s.Drops().Create(ctx, other))
	now := T.Add(24 * time.Hour)
	ended := now.Add(-time.Hour) // every candidate is past any cutoff used below

	// mk creates a deploy that ended an hour ago, holds no lease, and was created when it says.
	mk := func(dropID string, status store.DeployStatus, createdAt time.Time) *store.Deploy {
		d := deploy(dropID, u.ID)
		d.Status, d.LeaseUntil, d.CreatedAt = status, nil, createdAt
		d.FinishedAt = &ended
		if status == store.DeploySuperseded {
			d.SupersededAt = &ended
		}
		require.NoError(t, s.Deploys().Create(ctx, d))
		return d
	}
	v1 := mk(st.ID, store.DeploySuperseded, T)
	v2 := mk(st.ID, store.DeploySuperseded, T.Add(time.Minute))
	live := mk(st.ID, store.DeployLive, T.Add(2*time.Minute))
	draft := mk(st.ID, store.DeployReady, T.Add(3*time.Minute)) // newer than the live one
	pointed, err := s.Drops().SetCurrentDeploy(ctx, st.ID, live.ID, nil, now)
	require.NoError(t, err)
	require.True(t, pointed)
	o1 := mk(other.ID, store.DeploySuperseded, T)
	failed := mk(st.ID, store.DeployFailed, T.Add(4*time.Minute))
	// The oldest candidate of all, and the one the purged_at filter alone keeps out: it is past every
	// cutoff, beyond every kept count used here, and unleased.
	gone := mk(st.ID, store.DeploySuperseded, T.Add(-time.Minute))
	gone.PurgedAt = &ended
	require.NoError(t, s.Deploys().Update(ctx, gone))

	versions := []store.DeployStatus{store.DeployReady, store.DeploySuperseded}
	lease := now.Add(5 * time.Minute)
	// keep 2: of kv's three candidates (draft, v2, v1 by creation, newest first) only v1 is beyond
	// the kept two. kv-other has one candidate and keeps it.
	got, err := s.Deploys().ClaimUnpurged(ctx, versions, now, now, lease, 2, 10)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, v1.ID, got[0].ID)
	require.True(t, got[0].LeaseUntil.Equal(lease))
	// The boundary named by identity rather than by a count: the second newest is the last one kept,
	// so it was not touched, and the drop next door did not spend kv's budget.
	secondNewest, err := s.Deploys().Get(ctx, v2.ID)
	require.NoError(t, err)
	require.Nil(t, secondNewest.LeaseUntil, "the keep-th newest is never claimable")
	untouched, err := s.Deploys().Get(ctx, o1.ID)
	require.NoError(t, err)
	require.Nil(t, untouched.LeaseUntil, "another drop's versions do not consume this drop's kept count")

	// The lease holds: the same call at the same instant finds nothing, because the row it would
	// claim is already claimed.
	held, err := s.Deploys().ClaimUnpurged(ctx, versions, now, now, lease.Add(time.Hour), 2, 10)
	require.NoError(t, err)
	require.Empty(t, held, "a leased row is not claimable again while the lease stands")
	// And it lapses: past the lease the same row is claimable, with the new lease written.
	after := lease.Add(time.Second)
	relet := after.Add(10 * time.Minute)
	again, err := s.Deploys().ClaimUnpurged(ctx, versions, after, after, relet, 2, 10)
	require.NoError(t, err)
	require.Len(t, again, 1)
	require.Equal(t, v1.ID, again[0].ID)
	require.True(t, again[0].LeaseUntil.Equal(relet))

	// keep 0 keeps nothing: every candidate past the cutoff, the draft included, minus the one
	// whose lease still stands. The live deploy is never a candidate, nor is the failed one under
	// these statuses, nor the purged one under any.
	got, err = s.Deploys().ClaimUnpurged(ctx, versions, now, now, lease.Add(time.Minute), 0, 10)
	require.NoError(t, err)
	ids := []string{}
	for _, d := range got {
		ids = append(ids, d.ID)
	}
	require.ElementsMatch(t, []string{v2.ID, draft.ID, o1.ID}, ids)

	// The failed step is unchanged in meaning: its own status, keep zero.
	f, err := s.Deploys().ClaimUnpurged(ctx, []store.DeployStatus{store.DeployFailed}, now, now, lease, 0, 10)
	require.NoError(t, err)
	require.Len(t, f, 1)
	require.Equal(t, failed.ID, f[0].ID)

	// The cutoff still applies to what rank lets through, and it is the cutoff doing the work: both
	// of this drop's candidates are beyond a kept count of zero and neither is leased, so the only
	// thing separating them is where their end falls.
	cut := newDrop(u.ID, "kv-cut")
	require.NoError(t, s.Drops().Create(ctx, cut))
	cutOld := mk(cut.ID, store.DeploySuperseded, T.Add(10*time.Minute))
	cutFresh := mk(cut.ID, store.DeploySuperseded, T.Add(11*time.Minute))
	recent := now.Add(-time.Second)
	cutFresh.SupersededAt = &recent
	require.NoError(t, s.Deploys().Update(ctx, cutFresh))
	got, err = s.Deploys().ClaimUnpurged(ctx, versions, now.Add(-time.Minute), now, lease.Add(2*time.Minute), 0, 10)
	require.NoError(t, err)
	require.Len(t, got, 1, "the one past the grace period, and only it")
	require.Equal(t, cutOld.ID, got[0].ID, "inside the grace period, not claimable")

	// A tie in created_at is resolved by id descending, so of two deploys made in the same instant
	// the larger id ranks first and a kept count of one keeps it. Nothing else in this suite can tell
	// the two apart, and a rank that fell back on the storage order would differ between the drivers.
	tie := newDrop(u.ID, "kv-tie")
	require.NoError(t, s.Drops().Create(ctx, tie))
	tieAt := T.Add(20 * time.Minute)
	a := mk(tie.ID, store.DeploySuperseded, tieAt)
	b := mk(tie.ID, store.DeploySuperseded, tieAt)
	older, newer := a, b
	if a.ID > b.ID {
		older, newer = b, a
	}
	got, err = s.Deploys().ClaimUnpurged(ctx, versions, now, now, lease.Add(3*time.Minute), 1, 10)
	require.NoError(t, err)
	require.Len(t, got, 1, "every other candidate is leased, purged, kept or inside its grace")
	require.Equal(t, older.ID, got[0].ID, "of two deploys created in the same instant the larger id is kept")
	stillThere, err := s.Deploys().Get(ctx, newer.ID)
	require.NoError(t, err)
	require.Nil(t, stillThere.LeaseUntil)
}

func testTx(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("tx@example.com")
	require.NoError(t, s.Users().Create(ctx, u))

	err := s.Tx(ctx, func(tx store.Store) error {
		if err := tx.Drops().Create(ctx, newDrop(u.ID, "rolled")); err != nil {
			return err
		}
		return errors.New("boom")
	})
	require.ErrorContains(t, err, "boom")
	_, err = s.Drops().GetBySlug(ctx, "rolled")
	require.ErrorIs(t, err, store.ErrNotFound, "rolled back")

	require.NoError(t, s.Tx(ctx, func(tx store.Store) error {
		if err := tx.Drops().Create(ctx, newDrop(u.ID, "kept")); err != nil {
			return err
		}
		return tx.Tx(ctx, func(inner store.Store) error { // nested reuses the transaction
			_, err := inner.Drops().GetBySlug(ctx, "kept")
			return err
		})
	}))
	_, err = s.Drops().GetBySlug(ctx, "kept")
	require.NoError(t, err)
}

// testSavepoint pins the shape the deploy service's generated-slug retry needs: an insert that
// fails on a unique constraint, and then another insert in the same transaction that succeeds. On
// Postgres the first failure aborts the transaction, so without a savepoint every attempt after it
// fails with "current transaction is aborted" and the retry can never find the free name it
// generated. That was a plain functional bug and not a race, which is why it belongs in this suite
// rather than in an interleaving test.
func testSavepoint(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("sp@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	taken := newDrop(u.ID, "taken")
	require.NoError(t, s.Drops().Create(ctx, taken))

	require.ErrorIs(t, s.Savepoint(ctx, func(store.Store) error { return nil }), store.ErrOutsideTx,
		"a rollback boundary outside a transaction is not a boundary")

	require.NoError(t, s.Tx(ctx, func(tx store.Store) error {
		collided := newDrop(u.ID, "taken")
		err := tx.Savepoint(ctx, func(sp store.Store) error { return sp.Drops().Create(ctx, collided) })
		require.ErrorIs(t, err, store.ErrConflict, "the collision reaches the caller unwrapped, which is what it retries on")

		// The transaction is still usable, which is the whole point: a second attempt takes a free
		// name and commits with the rest of the work.
		free := newDrop(u.ID, "free")
		if err := tx.Savepoint(ctx, func(sp store.Store) error { return sp.Drops().Create(ctx, free) }); err != nil {
			return err
		}
		d := deploy(free.ID, u.ID)
		return tx.Deploys().Create(ctx, d)
	}))

	got, err := s.Drops().GetBySlug(ctx, "free")
	require.NoError(t, err)
	require.Equal(t, u.ID, got.OwnerID, "the attempt that succeeded is committed")
	list, err := s.Deploys().ListByDrop(ctx, got.ID)
	require.NoError(t, err)
	require.Len(t, list, 1, "and so is the work that followed it in the same transaction")

	// The rolled-back attempt left nothing, and the row it collided with is untouched.
	page, err := s.Drops().ListByOwner(ctx, u.ID, store.ListOptions{Limit: 10})
	require.NoError(t, err)
	require.Len(t, page.Items, 2, "only the two rows that were meant to exist")

	// An error the boundary rolls back does not end the transaction either, so a caller can decide
	// to give up on its own terms rather than being given a transaction it cannot use.
	require.NoError(t, s.Tx(ctx, func(tx store.Store) error {
		err := tx.Savepoint(ctx, func(store.Store) error { return errors.New("gave up") })
		require.ErrorContains(t, err, "gave up")
		_, err = tx.Drops().GetBySlug(ctx, "free")
		return err
	}))
}

func token(user, name, hash string) *store.Token {
	return &store.Token{ID: newID(), UserID: user, Name: name, TokenHash: hash, Prefix: hash[:8], ExpiresAt: T.Add(90 * 24 * time.Hour), CreatedAt: T}
}

func testTokens(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u, other := user("t@example.com"), user("o@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	require.NoError(t, s.Users().Create(ctx, other))

	first := token(u.ID, "ci", "aaaaaaaa1111")
	first.CreatedAt = T.Add(-time.Hour)
	require.NoError(t, s.Tokens().Create(ctx, first))
	second := token(u.ID, "laptop", "bbbbbbbb2222")
	require.NoError(t, s.Tokens().Create(ctx, second))
	require.ErrorIs(t, s.Tokens().Create(ctx, token(other.ID, "dup", "aaaaaaaa1111")), store.ErrConflict, "hash is unique across users")
	// A duplicate id is the other half of Create's ErrConflict, and a separate contract: the hash
	// below is one nothing holds, so only the id can refuse this row.
	sameID := token(other.ID, "same id", "cccccccc3333")
	sameID.ID = first.ID
	require.ErrorIs(t, s.Tokens().Create(ctx, sameID), store.ErrConflict, "the id is unique too")
	_, err := s.Tokens().GetByHash(ctx, "cccccccc3333")
	require.ErrorIs(t, err, store.ErrNotFound, "and the refused row was not written under its own hash")

	got, err := s.Tokens().GetByHash(ctx, "aaaaaaaa1111")
	require.NoError(t, err)
	require.Equal(t, first.ID, got.ID)
	require.Equal(t, u.ID, got.UserID, "and the refused row did not overwrite the one holding the id")
	require.Equal(t, "aaaaaaaa", got.Prefix)
	require.True(t, got.ExpiresAt.Equal(first.ExpiresAt))
	require.Nil(t, got.LastUsedAt)
	_, err = s.Tokens().GetByHash(ctx, "nope")
	require.ErrorIs(t, err, store.ErrNotFound)

	list, err := s.Tokens().ListByUser(ctx, u.ID)
	require.NoError(t, err)
	require.Len(t, list, 2)
	require.Equal(t, second.ID, list[0].ID, "newest first")
	none, err := s.Tokens().ListByUser(ctx, other.ID)
	require.NoError(t, err)
	require.Empty(t, none)

	used := T.Add(time.Minute)
	require.NoError(t, s.Tokens().TouchUsed(ctx, first.ID, used))
	got, err = s.Tokens().GetByHash(ctx, "aaaaaaaa1111")
	require.NoError(t, err)
	require.NotNil(t, got.LastUsedAt)
	require.True(t, got.LastUsedAt.Equal(used))
	require.ErrorIs(t, s.Tokens().TouchUsed(ctx, "missing", used), store.ErrNotFound)

	require.ErrorIs(t, s.Tokens().Delete(ctx, first.ID, other.ID), store.ErrNotFound, "another user's token is invisible")
	require.NoError(t, s.Tokens().Delete(ctx, first.ID, u.ID))
	require.ErrorIs(t, s.Tokens().Delete(ctx, first.ID, u.ID), store.ErrNotFound, "second delete")
	_, err = s.Tokens().GetByHash(ctx, "aaaaaaaa1111")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func oauthGrant(user, refreshHash string) *store.OAuthGrant {
	return &store.OAuthGrant{ID: newID(), UserID: user, ClientID: "https://claude.ai/oauth/claude-code-client-metadata",
		ClientName: "Claude Code", RefreshHash: refreshHash, RefreshSealed: "sealed-" + refreshHash,
		IdleExpiresAt: T.Add(30 * 24 * time.Hour), ExpiresAt: T.Add(365 * 24 * time.Hour), CreatedAt: T}
}

func accessToken(user, hash string, at time.Time) *store.Token {
	return &store.Token{ID: newID(), UserID: user, Name: "Claude Code", TokenHash: hash, Prefix: hash[:8], ExpiresAt: at.Add(time.Hour), CreatedAt: at}
}

// testOAuthGrants is one sign-in's life: created with its first access token, refreshed, refreshed
// again by a racer that lost, and listed as one entry however many tokens it has held.
func testOAuthGrants(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("oauth@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	pat := token(u.ID, "ci", "pppppppp0000")
	pat.CreatedAt = T.Add(-time.Hour)
	require.NoError(t, s.Tokens().Create(ctx, pat))

	g := oauthGrant(u.ID, "rrrrrrrr0001")
	first := accessToken(u.ID, "aaaaaaaa0001", T)
	require.NoError(t, s.OAuthGrants().Create(ctx, g, first))
	got, err := s.Tokens().GetByHash(ctx, "aaaaaaaa0001")
	require.NoError(t, err)
	require.NotNil(t, got.GrantID, "the first access token belongs to the grant")
	require.Equal(t, g.ID, *got.GrantID)

	// A replayed code is a second Create under the code's jti. It is refused, and its token is not
	// written, because the two are one transaction.
	replay := oauthGrant(u.ID, "rrrrrrrr0002")
	replay.ID = g.ID
	require.ErrorIs(t, s.OAuthGrants().Create(ctx, replay, accessToken(u.ID, "aaaaaaaa0002", T)), store.ErrConflict)
	_, err = s.Tokens().GetByHash(ctx, "aaaaaaaa0002")
	require.ErrorIs(t, err, store.ErrNotFound, "the replay's token went with its refused grant")

	found, previous, err := s.OAuthGrants().GetByRefreshHash(ctx, "rrrrrrrr0001")
	require.NoError(t, err)
	require.False(t, previous)
	require.Equal(t, g.ClientName, found.ClientName)
	require.Equal(t, "sealed-rrrrrrrr0001", found.RefreshSealed)
	require.Nil(t, found.PrevRefreshHash)
	_, _, err = s.OAuthGrants().GetByRefreshHash(ctx, "nope")
	require.ErrorIs(t, err, store.ErrNotFound)

	// The refresh: the old access token is cut to a minute, the new one is added, the old refresh
	// hash becomes the previous one.
	now := T.Add(50 * time.Minute)
	second := accessToken(u.ID, "aaaaaaaa0003", now)
	require.NoError(t, s.OAuthGrants().Rotate(ctx, store.OAuthRotation{ID: g.ID, Expect: "rrrrrrrr0001", NewHash: "rrrrrrrr0003",
		NewSealed: "sealed-rrrrrrrr0003", IdleExpiresAt: now.Add(30 * 24 * time.Hour), Now: now, SupersedeAt: now.Add(time.Minute), Next: second}))
	got, err = s.Tokens().GetByHash(ctx, "aaaaaaaa0001")
	require.NoError(t, err)
	require.True(t, got.ExpiresAt.Equal(now.Add(time.Minute)), "the superseded token lives one more minute")
	got, err = s.Tokens().GetByHash(ctx, "aaaaaaaa0003")
	require.NoError(t, err)
	require.Equal(t, g.ID, *got.GrantID)
	found, previous, err = s.OAuthGrants().GetByRefreshHash(ctx, "rrrrrrrr0001")
	require.NoError(t, err)
	require.True(t, previous, "the old refresh token is now the previous one")
	require.Equal(t, "sealed-rrrrrrrr0003", found.RefreshSealed)
	require.NotNil(t, found.RotatedAt)
	require.True(t, found.RotatedAt.Equal(now))
	require.True(t, found.IdleExpiresAt.Equal(now.Add(30*24*time.Hour)))

	// A racer that read the grant before the rotation: its swap finds the hash moved and changes
	// nothing. A grant that is gone answers not found.
	err = s.OAuthGrants().Rotate(ctx, store.OAuthRotation{ID: g.ID, Expect: "rrrrrrrr0001", NewHash: "rrrrrrrr0004",
		NewSealed: "x", IdleExpiresAt: now, Now: now, SupersedeAt: now, Next: accessToken(u.ID, "aaaaaaaa0004", now)})
	require.ErrorIs(t, err, store.ErrConflict)
	_, err = s.Tokens().GetByHash(ctx, "aaaaaaaa0004")
	require.ErrorIs(t, err, store.ErrNotFound, "the losing rotation added no token")
	err = s.OAuthGrants().Rotate(ctx, store.OAuthRotation{ID: "missing", Expect: "rrrrrrrr0003", NewHash: "rrrrrrrr0005",
		NewSealed: "x", IdleExpiresAt: now, Now: now, SupersedeAt: now, Next: accessToken(u.ID, "aaaaaaaa0005", now)})
	require.ErrorIs(t, err, store.ErrNotFound)

	// The race's answer: another token without a rotation. Two minutes on, the first token has
	// expired and goes; the idle expiry only ever moves forward.
	later := now.Add(2 * time.Minute)
	require.NoError(t, s.OAuthGrants().AddToken(ctx, g.ID, now.Add(time.Hour), later, accessToken(u.ID, "aaaaaaaa0006", later)))
	_, err = s.Tokens().GetByHash(ctx, "aaaaaaaa0001")
	require.ErrorIs(t, err, store.ErrNotFound, "an expired token of the grant is dropped")
	found, _, err = s.OAuthGrants().GetByRefreshHash(ctx, "rrrrrrrr0003")
	require.NoError(t, err)
	require.True(t, found.IdleExpiresAt.Equal(now.Add(30*24*time.Hour)), "AddToken does not pull the idle expiry back")
	require.ErrorIs(t, s.OAuthGrants().AddToken(ctx, "missing", later, later, accessToken(u.ID, "aaaaaaaa0007", later)), store.ErrNotFound)

	// The client used the token before the race's answer, and has not called with the newest yet.
	require.NoError(t, s.Tokens().TouchUsed(ctx, second.ID, later))

	// The listing: the PAT, and the sign-in once, as its newest token, dated by the sign-in.
	list, err := s.Tokens().ListByUser(ctx, u.ID)
	require.NoError(t, err)
	require.Len(t, list, 2, "one sign-in is one entry however many tokens it holds")
	require.Equal(t, "aaaaaaaa0006", list[0].TokenHash, "the newest token stands for the sign-in")
	require.NotNil(t, list[0].LastUsedAt, "the sign-in's last use is its latest token use, not the newest token's")
	require.True(t, list[0].LastUsedAt.Equal(later))
	require.NotNil(t, list[0].Grant)
	require.True(t, list[0].Grant.CreatedAt.Equal(T))
	require.True(t, list[0].Grant.ExpiresAt.Equal(g.ExpiresAt))
	require.Equal(t, pat.ID, list[1].ID)
	require.Nil(t, list[1].Grant)
	require.Nil(t, list[1].GrantID)
	all, err := s.Tokens().ListAll(ctx)
	require.NoError(t, err)
	require.Len(t, all, 2)
}

// testOAuthGrantRevokeAndExpiry is every way a sign-in ends: revoked by its member through any of
// its tokens, by an operator, deleted outright, or swept for expiry. Each takes all its tokens.
// testOAuthCodes: a code is consumed once, stays consumed while it is valid, and its record goes once
// the code has expired, after which its jti could be recorded again (which nothing would ask for,
// since an expired code is refused before its record is looked at).
func testOAuthCodes(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	exp := T.Add(time.Minute)
	require.NoError(t, s.OAuthGrants().ConsumeCode(ctx, "JTI-1", exp))
	require.ErrorIs(t, s.OAuthGrants().ConsumeCode(ctx, "JTI-1", exp), store.ErrConflict, "a second consume is a replay")
	require.NoError(t, s.OAuthGrants().ConsumeCode(ctx, "JTI-2", T.Add(time.Hour)))

	_, err := s.OAuthGrants().DeleteExpired(ctx, exp.Add(-time.Second), 10)
	require.NoError(t, err)
	require.ErrorIs(t, s.OAuthGrants().ConsumeCode(ctx, "JTI-1", exp), store.ErrConflict, "kept until the code expires")

	_, err = s.OAuthGrants().DeleteExpired(ctx, exp, 10)
	require.NoError(t, err)
	require.NoError(t, s.OAuthGrants().ConsumeCode(ctx, "JTI-1", exp), "an expired code's record is gone")
	require.ErrorIs(t, s.OAuthGrants().ConsumeCode(ctx, "JTI-2", T.Add(time.Hour)), store.ErrConflict, "an unexpired one is not")
}

func testOAuthGrantRevokeAndExpiry(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u, other := user("ending@example.com"), user("else@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	require.NoError(t, s.Users().Create(ctx, other))

	g := oauthGrant(u.ID, "rrrrrrrr1001")
	require.NoError(t, s.OAuthGrants().Create(ctx, g, accessToken(u.ID, "aaaaaaaa1001", T)))
	now := T.Add(time.Hour)
	require.NoError(t, s.OAuthGrants().Rotate(ctx, store.OAuthRotation{ID: g.ID, Expect: "rrrrrrrr1001", NewHash: "rrrrrrrr1002",
		NewSealed: "x", IdleExpiresAt: now.Add(time.Hour), Now: now, SupersedeAt: now.Add(time.Minute), Next: accessToken(u.ID, "aaaaaaaa1002", now)}))
	newest, err := s.Tokens().GetByHash(ctx, "aaaaaaaa1002")
	require.NoError(t, err)

	require.ErrorIs(t, s.Tokens().Delete(ctx, newest.ID, other.ID), store.ErrNotFound, "another member's sign-in is invisible")
	require.NoError(t, s.Tokens().Delete(ctx, newest.ID, u.ID))
	for _, h := range []string{"aaaaaaaa1001", "aaaaaaaa1002"} {
		_, err := s.Tokens().GetByHash(ctx, h)
		require.ErrorIs(t, err, store.ErrNotFound, "revoking one token ends the sign-in and every token it holds")
	}
	_, _, err = s.OAuthGrants().GetByRefreshHash(ctx, "rrrrrrrr1002")
	require.ErrorIs(t, err, store.ErrNotFound, "and the client cannot refresh its way back")
	require.ErrorIs(t, s.Tokens().Delete(ctx, newest.ID, u.ID), store.ErrNotFound, "second delete")

	byAdmin := oauthGrant(u.ID, "rrrrrrrr2001")
	require.NoError(t, s.OAuthGrants().Create(ctx, byAdmin, accessToken(u.ID, "aaaaaaaa2001", T)))
	tok, err := s.Tokens().GetByHash(ctx, "aaaaaaaa2001")
	require.NoError(t, err)
	require.NoError(t, s.Tokens().Revoke(ctx, tok.ID))
	_, _, err = s.OAuthGrants().GetByRefreshHash(ctx, "rrrrrrrr2001")
	require.ErrorIs(t, err, store.ErrNotFound, "an operator's revoke ends the sign-in too")

	direct := oauthGrant(u.ID, "rrrrrrrr3001")
	require.NoError(t, s.OAuthGrants().Create(ctx, direct, accessToken(u.ID, "aaaaaaaa3001", T)))
	require.NoError(t, s.OAuthGrants().Delete(ctx, direct.ID))
	_, err = s.Tokens().GetByHash(ctx, "aaaaaaaa3001")
	require.ErrorIs(t, err, store.ErrNotFound)
	require.ErrorIs(t, s.OAuthGrants().Delete(ctx, direct.ID), store.ErrNotFound)

	// Expiry is whichever comes first, the idle one or the absolute one.
	idle := oauthGrant(u.ID, "rrrrrrrr4001")
	idle.IdleExpiresAt = T.Add(time.Hour)
	absolute := oauthGrant(u.ID, "rrrrrrrr4002")
	absolute.ExpiresAt = T.Add(2 * time.Hour)
	live := oauthGrant(u.ID, "rrrrrrrr4003")
	for i, g := range []*store.OAuthGrant{idle, absolute, live} {
		require.NoError(t, s.OAuthGrants().Create(ctx, g, accessToken(u.ID, fmt.Sprintf("bbbbbbbb400%d", i), T)))
	}
	n, err := s.OAuthGrants().DeleteExpired(ctx, T.Add(3*time.Hour), 0)
	require.NoError(t, err)
	require.Zero(t, n, "a limit of zero does nothing")
	n, err = s.OAuthGrants().DeleteExpired(ctx, T.Add(3*time.Hour), 1)
	require.NoError(t, err)
	require.Equal(t, 1, n, "the limit holds")
	n, err = s.OAuthGrants().DeleteExpired(ctx, T.Add(3*time.Hour), 10)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	_, _, err = s.OAuthGrants().GetByRefreshHash(ctx, "rrrrrrrr4003")
	require.NoError(t, err, "a grant inside both expiries stays")
	for _, h := range []string{"bbbbbbbb4000", "bbbbbbbb4001"} {
		_, err := s.Tokens().GetByHash(ctx, h)
		require.ErrorIs(t, err, store.ErrNotFound, "an expired sign-in's tokens go with it")
	}
}

// testUploadTickets is a ticket's whole life: redeemed once, never twice, never late, and swept.
func testUploadTickets(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("uploader@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	ticket := func(hash string, expires time.Time) *store.UploadTicket {
		return &store.UploadTicket{ID: newID(), UserID: u.ID, TokenHash: hash, Slug: "lunch-vote", Retention: "30d", Visibility: "restricted",
			Source: "mcp", ExpiresAt: expires, CreatedAt: T}
	}
	live := ticket("hash-live", T.Add(10*time.Minute))
	require.NoError(t, s.UploadTickets().Create(ctx, live))
	require.ErrorIs(t, s.UploadTickets().Create(ctx, ticket("hash-live", T.Add(time.Minute))), store.ErrConflict, "the hash is unique")

	got, err := s.UploadTickets().Redeem(ctx, "hash-live", T.Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, live.ID, got.ID)
	require.Equal(t, "lunch-vote", got.Slug)
	require.Equal(t, "30d", got.Retention)
	require.Equal(t, "restricted", got.Visibility)
	require.Equal(t, "mcp", got.Source)
	require.NotNil(t, got.UsedAt)
	_, err = s.UploadTickets().Redeem(ctx, "hash-live", T.Add(2*time.Minute))
	require.ErrorIs(t, err, store.ErrNotFound, "a spent ticket is gone")

	late := ticket("hash-late", T.Add(10*time.Minute))
	require.NoError(t, s.UploadTickets().Create(ctx, late))
	_, err = s.UploadTickets().Redeem(ctx, "hash-late", T.Add(10*time.Minute))
	require.ErrorIs(t, err, store.ErrNotFound, "a ticket stops working the moment it expires")
	_, err = s.UploadTickets().Redeem(ctx, "nope", T)
	require.ErrorIs(t, err, store.ErrNotFound)

	// Two requests presenting one ticket at once: exactly one gets it.
	race := ticket("hash-race", T.Add(10*time.Minute))
	require.NoError(t, s.UploadTickets().Create(ctx, race))
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.UploadTickets().Redeem(ctx, "hash-race", T.Add(time.Minute)); err == nil {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	require.EqualValues(t, 1, wins.Load())

	// A spent ticket outlives a sweep until it expires: its upload may still be streaming, and a refused
	// upload hands the ticket back.
	n, err := s.UploadTickets().DeleteExpired(ctx, T.Add(2*time.Minute), 10)
	require.NoError(t, err)
	require.Zero(t, n, "nothing has expired yet, spent or not")
	require.NoError(t, s.UploadTickets().Release(ctx, race.ID), "the raced ticket is still there to hand back")
	_, err = s.UploadTickets().Redeem(ctx, "hash-race", T.Add(3*time.Minute))
	require.NoError(t, err)

	unused := ticket("hash-unused", T.Add(time.Hour))
	require.NoError(t, s.UploadTickets().Create(ctx, unused))
	n, err = s.UploadTickets().DeleteExpired(ctx, T.Add(30*time.Minute), 0)
	require.NoError(t, err)
	require.Zero(t, n, "a limit of zero does nothing")
	n, err = s.UploadTickets().DeleteExpired(ctx, T.Add(30*time.Minute), 10)
	require.NoError(t, err)
	require.Equal(t, 3, n, "the spent, the expired and the raced ticket go; the one still valid stays")
	require.NoError(t, s.UploadTickets().Create(ctx, ticket("hash-after", T.Add(time.Hour))))
	got, err = s.UploadTickets().Redeem(ctx, "hash-unused", T.Add(31*time.Minute))
	require.NoError(t, err, "the unexpired, unused ticket survived the sweep")
	require.Equal(t, unused.ID, got.ID)
	require.Nil(t, got.DropID)

	// A refused upload hands its ticket back; it can be redeemed again until it expires.
	require.NoError(t, s.UploadTickets().Release(ctx, unused.ID))
	_, err = s.UploadTickets().Redeem(ctx, "hash-unused", T.Add(32*time.Minute))
	require.NoError(t, err, "a released ticket redeems again")
	require.ErrorIs(t, s.UploadTickets().Release(ctx, "missing"), store.ErrNotFound)

	// A ticket for an existing drop carries the drop's id, and goes with the drop.
	d := newDrop(u.ID, "bound")
	require.NoError(t, s.Drops().Create(ctx, d))
	bound := ticket("hash-bound", T.Add(time.Hour))
	bound.DropID = &d.ID
	require.NoError(t, s.UploadTickets().Create(ctx, bound))
	got, err = s.UploadTickets().Redeem(ctx, "hash-bound", T.Add(time.Minute))
	require.NoError(t, err)
	require.NotNil(t, got.DropID)
	require.Equal(t, d.ID, *got.DropID)
}

func testGrants(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	owner, known := user("gowner@example.com"), user("known@example.com")
	require.NoError(t, s.Users().Create(ctx, owner))
	require.NoError(t, s.Users().Create(ctx, known))
	st := newDrop(owner.ID, "granted")
	st.Visibility = store.VisibilityRestricted
	require.NoError(t, s.Drops().Create(ctx, st))
	// A second restricted drop, holding grants for the same addresses. Every assertion below that
	// names one drop has these rows as the thing only its drop_id clause excludes, so a query that
	// lost that clause fails here rather than passing against a store holding a single drop.
	other := newDrop(owner.ID, "granted-too")
	other.Visibility = store.VisibilityRestricted
	require.NoError(t, s.Drops().Create(ctx, other))

	// The fixture is arranged so that no natural order of the rows is the order ListByDrop has to
	// return, which is what makes the ordering assertions rest on the ORDER BY. Each Add is made in
	// the reverse of that order, so insertion order disagrees; and absent@example.com, the newer of
	// this drop's two grants, sorts before known@example.com, so an index walk of the primary key
	// disagrees too.
	//
	// An unknown address is stored unresolved.
	require.NoError(t, s.Grants().Add(ctx, &store.Grant{DropID: st.ID, Email: "absent@example.com", AddedBy: owner.ID, AddedAt: T.Add(time.Minute)}))
	// A known address resolves at once, whatever case it arrives in.
	require.NoError(t, s.Grants().Add(ctx, &store.Grant{DropID: st.ID, Email: "Known@Example.com", AddedBy: owner.ID, AddedAt: T}))
	// The same addresses on another drop are other grants: a grant is per drop, so the conflict above
	// is too. stranger is never invited anywhere else, which is what the resolve assertion needs.
	require.NoError(t, s.Grants().Add(ctx, &store.Grant{DropID: other.ID, Email: "stranger@example.com", AddedBy: owner.ID, AddedAt: T}))
	require.NoError(t, s.Grants().Add(ctx, &store.Grant{DropID: other.ID, Email: "known@example.com", AddedBy: owner.ID, AddedAt: T}))

	list, err := s.Grants().ListByDrop(ctx, st.ID)
	require.NoError(t, err)
	require.Len(t, list, 2, "this drop's grants, not the other drop's")
	require.Equal(t, "known@example.com", list[0].Email, "stored canonical, oldest first")
	require.NotNil(t, list[0].UserID)
	require.Equal(t, known.ID, *list[0].UserID)
	require.Equal(t, store.RoleViewer, list[0].Role)
	require.Equal(t, owner.ID, list[0].AddedBy)
	require.True(t, list[0].AddedAt.Equal(T), "added_at round-trips, milliseconds included")
	require.Nil(t, list[1].UserID, "no user yet")

	role, err := s.Grants().Role(ctx, st.ID, known.ID)
	require.NoError(t, err)
	require.Equal(t, store.RoleViewer, role)
	role, err = s.Grants().Role(ctx, st.ID, owner.ID)
	require.NoError(t, err)
	require.Empty(t, role, "the owner has no grant row; the owner's access is not a grant")

	// The invitee logs in: the row resolves and the grant opens.
	absent := user("absent@example.com")
	require.NoError(t, s.Users().Create(ctx, absent))
	require.NoError(t, s.Grants().ResolveForUser(ctx, absent.ID, "Absent@Example.com"))
	role, err = s.Grants().Role(ctx, st.ID, absent.ID)
	require.NoError(t, err)
	require.Equal(t, store.RoleViewer, role)
	otherList, err := s.Grants().ListByDrop(ctx, other.ID)
	require.NoError(t, err)
	require.Len(t, otherList, 2)
	require.Equal(t, "known@example.com", otherList[0].Email, "same instant, so the address breaks the tie")
	require.Equal(t, "stranger@example.com", otherList[1].Email)
	require.Nil(t, otherList[1].UserID, "one login resolves that person's address and no one else's")

	require.NoError(t, s.Grants().Remove(ctx, st.ID, "KNOWN@example.com"))
	left, err := s.Grants().ListByDrop(ctx, st.ID)
	require.NoError(t, err)
	require.Len(t, left, 1, "removing one address is not removing the drop's list")
	require.Equal(t, "absent@example.com", left[0].Email)
	require.ErrorIs(t, s.Grants().Remove(ctx, st.ID, "known@example.com"), store.ErrNotFound)
	role, err = s.Grants().Role(ctx, st.ID, known.ID)
	require.NoError(t, err)
	require.Empty(t, role, "removal is immediate")
	role, err = s.Grants().Role(ctx, other.ID, known.ID)
	require.NoError(t, err)
	require.Equal(t, store.RoleViewer, role, "and it took this drop's grant alone")

	require.NoError(t, s.Grants().DeleteByDrop(ctx, st.ID))
	list, err = s.Grants().ListByDrop(ctx, st.ID)
	require.NoError(t, err)
	require.Empty(t, list)
	otherList, err = s.Grants().ListByDrop(ctx, other.ID)
	require.NoError(t, err)
	require.Len(t, otherList, 2, "and the other drop keeps its own")

	// Add is an upsert on the canonical address. Without a role it keeps what is stored, with one it
	// replaces it, and it never conflicts.
	require.NoError(t, s.Grants().Add(ctx, &store.Grant{DropID: other.ID, Email: "KNOWN@example.com", Role: store.RoleEditor, AddedBy: owner.ID, AddedAt: T}))
	role, err = s.Grants().Role(ctx, other.ID, known.ID)
	require.NoError(t, err)
	require.Equal(t, store.RoleEditor, role, "a role on an existing address replaces it")
	require.NoError(t, s.Grants().Add(ctx, &store.Grant{DropID: other.ID, Email: "known@example.com", AddedBy: owner.ID, AddedAt: T}))
	role, err = s.Grants().Role(ctx, other.ID, known.ID)
	require.NoError(t, err)
	require.Equal(t, store.RoleEditor, role, "no role on an existing address keeps the stored one")
	n, err := s.Grants().CountByDrop(ctx, other.ID)
	require.NoError(t, err)
	require.Equal(t, 2, n, "the upsert added no row")

	roles, err := s.Grants().RolesFor(ctx, known.ID, []string{st.ID, other.ID, "missing"})
	require.NoError(t, err)
	require.Equal(t, map[string]string{other.ID: store.RoleEditor}, roles, "only resolved grants, and st's was deleted above")
	roles, err = s.Grants().RolesFor(ctx, known.ID, nil)
	require.NoError(t, err)
	require.Empty(t, roles, "no ids, no query result")

	// One user can hold two resolved grants on one drop under two addresses, since a login rewrites
	// the user's address and the old grant stays resolved to them. Editor wins, whatever the row order.
	two := newDrop(owner.ID, "two-addresses")
	two.Visibility = store.VisibilityRestricted
	require.NoError(t, s.Drops().Create(ctx, two))
	require.NoError(t, s.Grants().Add(ctx, &store.Grant{DropID: two.ID, Email: "known@example.com", Role: store.RoleEditor, AddedBy: owner.ID, AddedAt: T}))
	require.NoError(t, s.Grants().Add(ctx, &store.Grant{DropID: two.ID, Email: "aaa-old-address@example.com", Role: store.RoleViewer, AddedBy: owner.ID, AddedAt: T}))
	require.NoError(t, s.Grants().Add(ctx, &store.Grant{DropID: two.ID, Email: "zzz-old-address@example.com", Role: store.RoleViewer, AddedBy: owner.ID, AddedAt: T}))
	require.NoError(t, s.Grants().ResolveForUser(ctx, known.ID, "aaa-old-address@example.com"))
	require.NoError(t, s.Grants().ResolveForUser(ctx, known.ID, "zzz-old-address@example.com"))
	role, err = s.Grants().Role(ctx, two.ID, known.ID)
	require.NoError(t, err)
	require.Equal(t, store.RoleEditor, role, "the stronger of two resolved grants")
	roles, err = s.Grants().RolesFor(ctx, known.ID, []string{two.ID})
	require.NoError(t, err)
	require.Equal(t, map[string]string{two.ID: store.RoleEditor}, roles)

	// Re-adding a pending address once its user exists fills user_id, as ResolveForUser would.
	late := newDrop(owner.ID, "late-resolve")
	require.NoError(t, s.Drops().Create(ctx, late))
	require.NoError(t, s.Grants().Add(ctx, &store.Grant{DropID: late.ID, Email: "late@example.com", AddedBy: owner.ID, AddedAt: T}))
	lateUser := user("late@example.com")
	require.NoError(t, s.Users().Create(ctx, lateUser))
	require.NoError(t, s.Grants().Add(ctx, &store.Grant{DropID: late.ID, Email: "late@example.com", Role: store.RoleEditor, AddedBy: owner.ID, AddedAt: T}))
	role, err = s.Grants().Role(ctx, late.ID, lateUser.ID)
	require.NoError(t, err)
	require.Equal(t, store.RoleEditor, role, "the upsert resolved the pending row and stored the role")
}

// testVisibleToCountsGrantsOnEveryVisibility pins the two-axis model (design 2026-10-04 section 4):
// a grant counts whatever the visibility, so a viewer added to a public drop keeps sight when the
// drop is restricted later, and an editor sees a restricted drop through the same grant.
func testVisibleToCountsGrantsOnEveryVisibility(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	owner, ed, vw, stranger := user("vo@example.com"), user("ed@example.com"), user("vw@example.com"), user("st@example.com")
	for _, u := range []*store.User{owner, ed, vw, stranger} {
		require.NoError(t, s.Users().Create(ctx, u))
	}
	pub := newDrop(owner.ID, "pub-shared")
	pub.Visibility = store.VisibilityPublic
	require.NoError(t, s.Drops().Create(ctx, pub))
	res := newDrop(owner.ID, "res-shared")
	res.Visibility = store.VisibilityRestricted
	require.NoError(t, s.Drops().Create(ctx, res))
	require.NoError(t, s.Grants().Add(ctx, &store.Grant{DropID: pub.ID, Email: vw.Email, AddedBy: owner.ID, AddedAt: T}))
	require.NoError(t, s.Grants().Add(ctx, &store.Grant{DropID: res.ID, Email: ed.Email, Role: store.RoleEditor, AddedBy: owner.ID, AddedAt: T}))
	role, err := s.Grants().Role(ctx, res.ID, ed.ID)
	require.NoError(t, err)
	require.Equal(t, store.RoleEditor, role, "a new address stores the role it was added with")

	slugsFor := func(uid string) []string {
		p, err := s.Drops().ListAll(ctx, store.ListOptions{Limit: 10, VisibleTo: uid})
		require.NoError(t, err)
		return slugsOf(p)
	}
	require.ElementsMatch(t, []string{"pub-shared", "res-shared"}, slugsFor(ed.ID), "an editor sees the restricted drop")
	require.ElementsMatch(t, []string{"pub-shared"}, slugsFor(vw.ID))
	require.ElementsMatch(t, []string{"pub-shared"}, slugsFor(stranger.ID))

	require.NoError(t, s.Drops().SetVisibility(ctx, pub.ID, store.VisibilityRestricted, T))
	require.ElementsMatch(t, []string{"pub-shared"}, slugsFor(vw.ID), "the grant made on the public drop still counts once it is restricted")
	require.Empty(t, slugsFor(stranger.ID))
}

// testSharedWith pins the dashboard's "Shared with me" filter: drops the user holds a resolved grant
// on and does not own, nothing else.
func testSharedWith(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	owner, me := user("so@example.com"), user("me@example.com")
	require.NoError(t, s.Users().Create(ctx, owner))
	require.NoError(t, s.Users().Create(ctx, me))
	mine := newDrop(me.ID, "mine-own")
	require.NoError(t, s.Drops().Create(ctx, mine))
	shared := newDrop(owner.ID, "theirs-shared")
	require.NoError(t, s.Drops().Create(ctx, shared))
	notShared := newDrop(owner.ID, "theirs-not")
	require.NoError(t, s.Drops().Create(ctx, notShared))
	require.NoError(t, s.Grants().Add(ctx, &store.Grant{DropID: shared.ID, Email: me.Email, Role: store.RoleEditor, AddedBy: owner.ID, AddedAt: T}))
	require.NoError(t, s.Grants().Add(ctx, &store.Grant{DropID: mine.ID, Email: me.Email, AddedBy: me.ID, AddedAt: T}))

	p, err := s.Drops().ListAll(ctx, store.ListOptions{Limit: 10, SharedWith: me.ID, VisibleTo: me.ID})
	require.NoError(t, err)
	require.Equal(t, []string{"theirs-shared"}, slugsOf(p), "a grant on one's own drop is not sharing")
}

// testAssets is one drop's files from reservation to release (design 2026-10-04 section 15): a pending
// row's bytes count at once, a refused reservation leaves nothing, listing shows ready files newest
// first, and a release frees the bytes exactly once.
func testAssets(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	owner := user("fo@example.com")
	require.NoError(t, s.Users().Create(ctx, owner))
	d := newDrop(owner.ID, "with-files")
	require.NoError(t, s.Drops().Create(ctx, d))
	other := newDrop(owner.ID, "other-files")
	require.NoError(t, s.Drops().Create(ctx, other))
	// File ids are ULIDs, as the upload makes them; the listing cursor carries one.
	ids := map[string]string{}
	for _, n := range []string{"A", "B", "C", "X", "OLD"} {
		ids[n] = newID()
	}
	mk := func(drop *store.Drop, name string, size int64, at time.Time) *store.Asset {
		return &store.Asset{DropID: drop.ID, ID: ids[name], Name: name + ".png", ContentType: "image/png", Size: size, Status: store.AssetPending, CreatedBy: owner.ID, CreatedAt: at}
	}

	require.NoError(t, s.Assets().Reserve(ctx, mk(d, "A", 60, T), 100))
	var qe *store.QuotaExceeded
	require.ErrorAs(t, s.Assets().Reserve(ctx, mk(d, "B", 41, T), 100), &qe, "60 + 41 is over 100")
	require.Equal(t, "assets", qe.Quota)
	_, err := s.Assets().Get(ctx, d.ID, ids["B"])
	require.ErrorIs(t, err, store.ErrNotFound, "a refused reservation leaves no row")
	require.NoError(t, s.Assets().Reserve(ctx, mk(d, "C", 40, T.Add(time.Second)), 100), "60 + 40 fits exactly")
	require.NoError(t, s.Assets().Reserve(ctx, mk(other, "X", 90, T), 100), "another drop's cap is its own")
	used, err := s.Assets().Usage(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, int64(100), used, "pending bytes are reserved")
	got, err := s.Assets().Get(ctx, d.ID, ids["A"])
	require.NoError(t, err)
	require.Equal(t, store.AssetPending, got.Status)
	require.Equal(t, "A.png", got.Name)
	require.True(t, got.CreatedAt.Equal(T))

	page, err := s.Assets().List(ctx, d.ID, store.AssetQuery{Limit: 10})
	require.NoError(t, err)
	require.Empty(t, page.Items, "pending files are not listed")
	require.NoError(t, s.Assets().MarkReady(ctx, d.ID, ids["A"], "aa"))
	require.NoError(t, s.Assets().MarkReady(ctx, d.ID, ids["C"], "cc"))
	require.ErrorIs(t, s.Assets().MarkReady(ctx, d.ID, "nope", "zz"), store.ErrNotFound)
	page, err = s.Assets().List(ctx, d.ID, store.AssetQuery{Limit: 1})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, ids["C"], page.Items[0].ID, "newest first")
	require.NotEmpty(t, page.Next)
	page, err = s.Assets().List(ctx, d.ID, store.AssetQuery{Limit: 1, After: page.Next})
	require.NoError(t, err)
	require.Equal(t, ids["A"], page.Items[0].ID)
	require.Equal(t, "aa", page.Items[0].SHA256)
	require.Empty(t, page.Next, "last page")
	page, err = s.Assets().List(ctx, d.ID, store.AssetQuery{Limit: 10, CreatedBy: "nobody"})
	require.NoError(t, err)
	require.Empty(t, page.Items)
	_, err = s.Assets().List(ctx, d.ID, store.AssetQuery{Limit: 10, After: "not a cursor"})
	require.ErrorIs(t, err, store.ErrInvalidCursor)

	require.NoError(t, s.Assets().Release(ctx, d.ID, ids["A"]))
	require.ErrorIs(t, s.Assets().Release(ctx, d.ID, ids["A"]), store.ErrNotFound, "a second release frees nothing")
	used, err = s.Assets().Usage(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, int64(40), used)

	require.NoError(t, s.Assets().Reserve(ctx, mk(d, "OLD", 1, T.Add(-2*time.Hour)), 100))
	stale, err := s.Assets().ListStalePending(ctx, T.Add(-time.Hour), 10)
	require.NoError(t, err)
	require.Len(t, stale, 1)
	require.Equal(t, ids["OLD"], stale[0].ID)

	// The reaper and a late upload race for a stale reservation: the reaper releases only a pending row,
	// and a ready flag only lands on one, so exactly one of them wins and a stored file is never lost.
	require.NoError(t, s.Assets().ReleasePending(ctx, d.ID, ids["OLD"]))
	require.ErrorIs(t, s.Assets().MarkReady(ctx, d.ID, ids["OLD"], "late"), store.ErrNotFound, "the upload lost; it abandons")
	require.ErrorIs(t, s.Assets().ReleasePending(ctx, d.ID, ids["C"]), store.ErrNotFound, "a ready file is not the reaper's")
	require.ErrorIs(t, s.Assets().MarkReady(ctx, d.ID, ids["C"], "again"), store.ErrNotFound, "ready once")
	_, err = s.Assets().Get(ctx, d.ID, ids["C"])
	require.NoError(t, err, "and the ready file is still there")

	require.NoError(t, s.Assets().DeleteByDrop(ctx, d.ID))
	used, err = s.Assets().Usage(ctx, d.ID)
	require.NoError(t, err)
	require.Zero(t, used)
	used, err = s.Assets().Usage(ctx, other.ID)
	require.NoError(t, err)
	require.Equal(t, int64(90), used, "and the other drop's are untouched")
}

// testAssetsConcurrentReservations is the reason the cap is a conditional update: eight uploads racing
// for 100 bytes in 30-byte pieces, and exactly three fit.
func testAssetsConcurrentReservations(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	owner := user("fc@example.com")
	require.NoError(t, s.Users().Create(ctx, owner))
	d := newDrop(owner.ID, "race-files")
	require.NoError(t, s.Drops().Create(ctx, d))
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = s.Assets().Reserve(ctx, &store.Asset{DropID: d.ID, ID: fmt.Sprintf("R%d", i), Name: "x", ContentType: "image/png",
				Size: 30, Status: store.AssetPending, CreatedBy: owner.ID, CreatedAt: T}, 100)
		}()
	}
	wg.Wait()
	ok := 0
	for _, e := range errs {
		if e == nil {
			ok++
		}
	}
	require.Equal(t, 3, ok, "exactly three 30-byte reservations fit in 100")
	used, err := s.Assets().Usage(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, int64(90), used)
}

func testDropLimits(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	owner := user("lo@example.com")
	require.NoError(t, s.Users().Create(ctx, owner))
	d := newDrop(owner.ID, "limited")
	require.NoError(t, s.Drops().Create(ctx, d))
	l, err := s.DropLimits().Get(ctx, d.ID)
	require.NoError(t, err)
	require.Nil(t, l.MaxAssetSize)
	require.Equal(t, d.ID, l.DropID)
	n := int64(100 << 20)
	require.NoError(t, s.DropLimits().Set(ctx, &store.DropLimits{DropID: d.ID, MaxAssetSize: &n}))
	l, err = s.DropLimits().Get(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, n, *l.MaxAssetSize)
	require.Nil(t, l.MaxDocBytes)
	m := int64(7)
	require.NoError(t, s.DropLimits().Set(ctx, &store.DropLimits{DropID: d.ID, MaxDocBytes: &m}), "a set replaces the row")
	l, err = s.DropLimits().Get(ctx, d.ID)
	require.NoError(t, err)
	require.Nil(t, l.MaxAssetSize)
	require.Equal(t, m, *l.MaxDocBytes)
	require.NoError(t, s.DropLimits().Set(ctx, &store.DropLimits{DropID: d.ID}), "every field nil deletes the row")
	l, err = s.DropLimits().Get(ctx, d.ID)
	require.NoError(t, err)
	require.Nil(t, l.MaxDocBytes)
	require.NoError(t, s.DropLimits().DeleteByDrop(ctx, d.ID))
}

// slugsOf names a page of drops in the order it came back, so an ordering assertion reads as the
// list the caller would render rather than as a chain of index expressions.
func slugsOf(p store.Page[store.Drop]) []string {
	out := make([]string, 0, len(p.Items))
	for _, s := range p.Items {
		out = append(out, s.Slug)
	}
	return out
}

// testSocial pins likes, bookmarks and comments, and it is arranged so that every clause in the
// three tables' queries has a row that only that clause excludes.
//
// Three drops and two members, because most of these statements filter on both a drop and a user and
// a fixture with one of either proves nothing: a count that is right because there is only one drop
// to attribute it to would be just as right with the drop_id correlation deleted. So the two drops
// that carry rows carry different numbers of them, the two members react to different drops, and
// every deletion below is followed by an assertion that the rows it was not asked to take are
// still there.
func testSocial(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	owner, a, b := user("so@example.com"), user("sa@example.com"), user("sb@example.com")
	for _, u := range []*store.User{owner, a, b} {
		require.NoError(t, s.Users().Create(ctx, u))
	}
	one, two, quiet := newDrop(owner.ID, "one"), newDrop(owner.ID, "two"), newDrop(owner.ID, "quiet")
	for _, st := range []*store.Drop{one, two, quiet} {
		require.NoError(t, s.Drops().Create(ctx, st))
	}

	// Likes. A second like is the same like, which the count has to say rather than the absence of an
	// error: a PUT that arrives twice is one reaction.
	require.NoError(t, s.Social().Like(ctx, one.ID, a.ID, T))
	sum, err := s.Social().Summaries(ctx, []string{one.ID}, a.ID)
	require.NoError(t, err)
	require.Equal(t, 1, sum[one.ID].Likes)
	require.NoError(t, s.Social().Like(ctx, one.ID, a.ID, T.Add(time.Minute)))
	sum, err = s.Social().Summaries(ctx, []string{one.ID}, a.ID)
	require.NoError(t, err)
	require.Equal(t, 1, sum[one.ID].Likes, "liking twice is one like")

	require.NoError(t, s.Social().Like(ctx, one.ID, b.ID, T))
	// b also likes another drop, so Unlike below has a row that only its drop_id clause spares and a
	// row that only its user_id clause spares.
	require.NoError(t, s.Social().Like(ctx, two.ID, b.ID, T))
	require.NoError(t, s.Social().Unlike(ctx, one.ID, b.ID))
	require.NoError(t, s.Social().Unlike(ctx, one.ID, b.ID), "unliking twice is not an error")
	require.NoError(t, s.Social().Unlike(ctx, quiet.ID, a.ID), "nor is unliking something never liked")
	sum, err = s.Social().Summaries(ctx, []string{one.ID, two.ID}, a.ID)
	require.NoError(t, err)
	require.Equal(t, 1, sum[one.ID].Likes, "the unlike took b's like on this drop and left a's")
	require.Equal(t, 1, sum[two.ID].Likes, "and it left b's like on the other drop alone")

	// Bookmarks, arranged the same way: each member has one the other does not, and b's bookmark on
	// drop one is the row Unbookmark is asked for, with a's on the same drop and b's on two others
	// as the rows it must not take.
	require.NoError(t, s.Social().Bookmark(ctx, one.ID, a.ID, T))
	require.NoError(t, s.Social().Bookmark(ctx, one.ID, a.ID, T.Add(time.Minute)))
	require.NoError(t, s.Social().Bookmark(ctx, two.ID, a.ID, T.Add(time.Hour)))
	require.NoError(t, s.Social().Bookmark(ctx, one.ID, b.ID, T.Add(30*time.Minute)))
	require.NoError(t, s.Social().Bookmark(ctx, two.ID, b.ID, T.Add(2*time.Hour)))
	require.NoError(t, s.Social().Bookmark(ctx, quiet.ID, b.ID, T.Add(3*time.Hour)))
	require.NoError(t, s.Social().Unbookmark(ctx, one.ID, b.ID))
	require.NoError(t, s.Social().Unbookmark(ctx, quiet.ID, a.ID), "removing a bookmark that was never made is not an error")

	// Comments. The other drop's comment is older than every comment on this one, so a listing that
	// lost its drop_id clause returns it first and fails the ordering assertion rather than depending
	// on which id sorts where.
	// Change requests, so they count as unresolved in the summaries below (design 2026-10-24 section 15).
	elsewhere := &store.Comment{ID: newID(), DropID: two.ID, UserID: a.ID, Body: "elsewhere", CreatedAt: T.Add(-time.Hour), ChangeRequest: true}
	require.NoError(t, s.Social().AddComment(ctx, elsewhere))
	require.ErrorIs(t, s.Social().AddComment(ctx, elsewhere), store.ErrConflict)
	var comments []*store.Comment
	for i := 0; i < 3; i++ {
		c := &store.Comment{ID: newID(), DropID: one.ID, UserID: b.ID, Body: fmt.Sprintf("c%d", i), CreatedAt: T.Add(time.Duration(i) * time.Second), ChangeRequest: true}
		require.NoError(t, s.Social().AddComment(ctx, c))
		comments = append(comments, c)
	}

	p1, err := s.Social().ListComments(ctx, one.ID, store.ListOptions{Limit: 2})
	require.NoError(t, err)
	require.Len(t, p1.Items, 2)
	require.Equal(t, "c0", p1.Items[0].Body, "oldest first, and this drop's comments alone")
	require.Equal(t, "c1", p1.Items[1].Body)
	require.NotEmpty(t, p1.NextCursor)
	p2, err := s.Social().ListComments(ctx, one.ID, store.ListOptions{Limit: 2, Cursor: p1.NextCursor})
	require.NoError(t, err)
	require.Len(t, p2.Items, 1)
	require.Equal(t, "c2", p2.Items[0].Body)
	require.Empty(t, p2.NextCursor)
	_, err = s.Social().ListComments(ctx, one.ID, store.ListOptions{Cursor: "not-a-cursor!!"})
	require.ErrorIs(t, err, store.ErrInvalidCursor)
	otherComments, err := s.Social().ListComments(ctx, two.ID, store.ListOptions{Limit: 10})
	require.NoError(t, err)
	require.Len(t, otherComments.Items, 1)
	require.Equal(t, "elsewhere", otherComments.Items[0].Body, "and the other drop sees its own")

	last := comments[2]
	got, err := s.Social().GetComment(ctx, last.ID)
	require.NoError(t, err)
	require.Equal(t, last.ID, got.ID, "the comment asked for, not whichever row the table hands over first")
	require.Equal(t, one.ID, got.DropID)
	require.Equal(t, b.ID, got.UserID)
	require.Equal(t, "c2", got.Body)
	require.True(t, got.CreatedAt.Equal(last.CreatedAt), "created_at round-trips, milliseconds included")
	_, err = s.Social().GetComment(ctx, newID())
	require.ErrorIs(t, err, store.ErrNotFound)

	require.NoError(t, s.Social().DeleteComment(ctx, last.ID))
	require.ErrorIs(t, s.Social().DeleteComment(ctx, last.ID), store.ErrNotFound)
	_, err = s.Social().GetComment(ctx, last.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	left, err := s.Social().ListComments(ctx, one.ID, store.ListOptions{Limit: 10})
	require.NoError(t, err)
	require.Len(t, left.Items, 2, "deleting one comment is not deleting the drop's thread")
	require.Equal(t, []string{"c0", "c1"}, []string{left.Items[0].Body, left.Items[1].Body})
	otherComments, err = s.Social().ListComments(ctx, two.ID, store.ListOptions{Limit: 10})
	require.NoError(t, err)
	require.Len(t, otherComments.Items, 1, "and it left the other drop's alone")

	// One query for a page: counts for everyone, two facts for the viewer, zeroes for a quiet drop.
	// The two drops carrying rows carry different numbers of them, so a count that lost its drop_id
	// correlation and answered with the table's total is wrong for both.
	sum, err = s.Social().Summaries(ctx, []string{one.ID, two.ID, quiet.ID}, a.ID)
	require.NoError(t, err)
	require.Len(t, sum, 3)
	require.Equal(t, store.SocialSummary{Likes: 1, Comments: 2, OpenChangeRequests: 2, LikedByMe: true, BookmarkedByMe: true}, sum[one.ID])
	require.Equal(t, store.SocialSummary{Likes: 1, Comments: 1, OpenChangeRequests: 1, LikedByMe: false, BookmarkedByMe: true}, sum[two.ID],
		"a bookmarked this one without liking it, so the two viewer facts cannot be one column read twice")
	require.Equal(t, store.SocialSummary{}, sum[quiet.ID], "present, with zeroes")

	// The same three drops through b's eyes. The counts are the same because they are everyone's, and
	// both viewer facts differ on every drop, which is what says they are about the asking user.
	asB, err := s.Social().Summaries(ctx, []string{one.ID, two.ID, quiet.ID}, b.ID)
	require.NoError(t, err)
	require.Equal(t, store.SocialSummary{Likes: 1, Comments: 2, OpenChangeRequests: 2}, asB[one.ID], "b unliked this and unbookmarked it")
	require.Equal(t, store.SocialSummary{Likes: 1, Comments: 1, OpenChangeRequests: 1, LikedByMe: true, BookmarkedByMe: true}, asB[two.ID])
	require.Equal(t, store.SocialSummary{BookmarkedByMe: true}, asB[quiet.ID], "a drop with no reactions can still be bookmarked")

	only, err := s.Social().Summaries(ctx, []string{two.ID}, a.ID)
	require.NoError(t, err)
	require.Len(t, only, 1, "the answer covers the ids asked for and no others")
	none, err := s.Social().Summaries(ctx, nil, a.ID)
	require.NoError(t, err)
	require.Empty(t, none)

	// The newest bookmark belongs to an archived drop and takes no place on any page.
	archived := newDrop(owner.ID, "archived")
	archived.ExpiresAt, archived.ArchivedAt = nil, ptr(T.Add(3*time.Hour))
	require.NoError(t, s.Drops().Create(ctx, archived))
	require.NoError(t, s.Social().Bookmark(ctx, archived.ID, a.ID, T.Add(2*time.Hour)))

	// Bookmarks are private: each member's list is their own, newest bookmark first.
	marks, err := s.Social().ListBookmarked(ctx, a.ID, store.ListOptions{Limit: 10, VisibleTo: a.ID})
	require.NoError(t, err)
	require.Equal(t, []string{"two", "one"}, slugsOf(marks))
	marksB, err := s.Social().ListBookmarked(ctx, b.ID, store.ListOptions{Limit: 10, VisibleTo: b.ID})
	require.NoError(t, err)
	require.Equal(t, []string{"quiet", "two"}, slugsOf(marksB), "b's own bookmarks, and not the one b removed")

	// Paging walks the same order across the boundary.
	first, err := s.Social().ListBookmarked(ctx, a.ID, store.ListOptions{Limit: 1, VisibleTo: a.ID})
	require.NoError(t, err)
	require.Equal(t, []string{"two"}, slugsOf(first))
	require.NotEmpty(t, first.NextCursor)
	second, err := s.Social().ListBookmarked(ctx, a.ID, store.ListOptions{Limit: 1, VisibleTo: a.ID, Cursor: first.NextCursor})
	require.NoError(t, err)
	require.Equal(t, []string{"one"}, slugsOf(second))
	require.Empty(t, second.NextCursor)
	_, err = s.Social().ListBookmarked(ctx, a.ID, store.ListOptions{Cursor: "not-a-cursor!!"})
	require.ErrorIs(t, err, store.ErrInvalidCursor)

	// A bookmark on a drop the member may no longer see is not listed, and the row is the only one
	// visibility excludes: it is still live and still theirs.
	require.NoError(t, s.Drops().SetVisibility(ctx, two.ID, store.VisibilityRestricted, T))
	marks, err = s.Social().ListBookmarked(ctx, a.ID, store.ListOptions{Limit: 10, VisibleTo: a.ID})
	require.NoError(t, err)
	require.Equal(t, []string{"one"}, slugsOf(marks))
	marksB, err = s.Social().ListBookmarked(ctx, b.ID, store.ListOptions{Limit: 10, VisibleTo: b.ID})
	require.NoError(t, err)
	require.Equal(t, []string{"quiet"}, slugsOf(marksB))
	admin, err := s.Social().ListBookmarked(ctx, a.ID, store.ListOptions{Limit: 10})
	require.NoError(t, err)
	require.Equal(t, []string{"two", "one"}, slugsOf(admin), "an admin caller sets no VisibleTo and the clause is not applied")

	// Nor is one on a deleted drop, to a member or to an admin.
	require.NoError(t, s.Drops().SoftDelete(ctx, one.ID, store.ReasonDeleted, T))
	marks, err = s.Social().ListBookmarked(ctx, a.ID, store.ListOptions{Limit: 10, VisibleTo: a.ID})
	require.NoError(t, err)
	require.Empty(t, marks.Items)
	admin, err = s.Social().ListBookmarked(ctx, a.ID, store.ListOptions{Limit: 10})
	require.NoError(t, err)
	require.Equal(t, []string{"two"}, slugsOf(admin), "the deleted row is gone from the admin list too, and only that one")

	// The purge takes all three kinds for the drop it names, and nothing belonging to another.
	require.NoError(t, s.Social().DeleteByDrop(ctx, one.ID))
	sum, err = s.Social().Summaries(ctx, []string{one.ID, two.ID}, a.ID)
	require.NoError(t, err)
	require.Equal(t, store.SocialSummary{}, sum[one.ID], "likes, comments and this viewer's bookmark, all gone")
	require.Equal(t, store.SocialSummary{Likes: 1, Comments: 1, OpenChangeRequests: 1, LikedByMe: false, BookmarkedByMe: true}, sum[two.ID],
		"and the other drop keeps its own")
	gone, err := s.Social().ListComments(ctx, one.ID, store.ListOptions{Limit: 10})
	require.NoError(t, err)
	require.Empty(t, gone.Items)
	otherComments, err = s.Social().ListComments(ctx, two.ID, store.ListOptions{Limit: 10})
	require.NoError(t, err)
	require.Len(t, otherComments.Items, 1)
	marksB, err = s.Social().ListBookmarked(ctx, b.ID, store.ListOptions{Limit: 10, VisibleTo: b.ID})
	require.NoError(t, err)
	require.Equal(t, []string{"quiet"}, slugsOf(marksB), "and another member's bookmarks elsewhere")
}

func testQuotas(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("q@example.com")
	require.NoError(t, s.Users().Create(ctx, u))

	q, err := s.Quotas().Get(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, &store.Quota{UserID: u.ID}, q, "no row is the zero quota, not an error")

	five, gig := 5, int64(1<<30)
	require.NoError(t, s.Quotas().Set(ctx, &store.Quota{UserID: u.ID, MaxDrops: &five, MaxLiveBytes: &gig}))
	q, err = s.Quotas().Get(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, 5, *q.MaxDrops)
	require.Equal(t, gig, *q.MaxLiveBytes)

	require.NoError(t, s.Quotas().Set(ctx, &store.Quota{UserID: u.ID, MaxDrops: nil, MaxLiveBytes: &gig}), "a nil clears one field")
	q, err = s.Quotas().Get(ctx, u.ID)
	require.NoError(t, err)
	require.Nil(t, q.MaxDrops)
	require.Equal(t, gig, *q.MaxLiveBytes)

	// Zero is a value of its own, unlimited, and has to survive the round trip as a set field rather
	// than collapse into the nil that means the instance default.
	zero, none := 0, int64(0)
	require.NoError(t, s.Quotas().Set(ctx, &store.Quota{UserID: u.ID, MaxDrops: &zero, MaxLiveBytes: &none}))
	q, err = s.Quotas().Get(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, &store.Quota{UserID: u.ID, MaxDrops: &zero, MaxLiveBytes: &none}, q)

	require.ErrorIs(t, s.Quotas().Set(ctx, &store.Quota{UserID: "nobody", MaxDrops: &five}), store.ErrNotFound, "a quota needs a user")
	q, err = s.Quotas().Get(ctx, "nobody")
	require.NoError(t, err)
	require.Equal(t, &store.Quota{UserID: "nobody"}, q, "and the refused row was not written")

	// List answers the stored rows as Get answers each one, and leaves out a member with no row.
	partial, bare := user("partial@example.com"), user("bare@example.com")
	require.NoError(t, s.Users().Create(ctx, partial))
	require.NoError(t, s.Users().Create(ctx, bare))
	require.NoError(t, s.Quotas().Set(ctx, &store.Quota{UserID: partial.ID, MaxLiveBytes: &gig}))
	all, err := s.Quotas().List(ctx)
	require.NoError(t, err)
	require.Equal(t, map[string]*store.Quota{
		u.ID:       {UserID: u.ID, MaxDrops: &zero, MaxLiveBytes: &none},
		partial.ID: {UserID: partial.ID, MaxLiveBytes: &gig},
	}, all)
	for id, q := range all {
		one, err := s.Quotas().Get(ctx, id)
		require.NoError(t, err)
		require.Equal(t, one, q)
	}
}

func testOwnerStatsAndLiveBytes(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	a, b := user("a@example.com"), user("b@example.com")
	require.NoError(t, s.Users().Create(ctx, a))
	require.NoError(t, s.Users().Create(ctx, b))
	// Two live drops for a, 100 and 250 bytes, the first with a kept version of 5000 behind it that
	// must not count; one deleted drop of a's that must not count either; and one drop of b's
	// holding a draft only, which counts zero because nothing on it is live.
	s1 := liveDrop(t, s, a.ID, "a-one", 100)
	kept := deploy(s1.ID, a.ID)
	require.NoError(t, s.Deploys().Create(ctx, kept))
	finishDeploy(t, s, kept, store.DeploySuperseded, 5000)
	_ = liveDrop(t, s, a.ID, "a-two", 250)
	gone := liveDrop(t, s, a.ID, "a-gone", 999)
	require.NoError(t, s.Drops().SoftDelete(ctx, gone.ID, store.ReasonDeleted, T))
	draftOnly := &store.Drop{Type: store.TypeSite, ID: "S-DRAFT", Slug: "b-draft", OwnerID: b.ID, CreatedAt: T, UpdatedAt: T}
	require.NoError(t, s.Drops().Create(ctx, draftOnly))
	draft := deploy(draftOnly.ID, b.ID)
	require.NoError(t, s.Deploys().Create(ctx, draft))
	finishDeploy(t, s, draft, store.DeployReady, 777)

	n, err := s.Drops().SumLiveBytesByOwner(ctx, a.ID, "")
	require.NoError(t, err)
	require.Equal(t, int64(350), n)
	n, err = s.Drops().SumLiveBytesByOwner(ctx, a.ID, s1.ID)
	require.NoError(t, err)
	require.Equal(t, int64(250), n, "the excluded drop is the one being redeployed")
	n, err = s.Drops().SumLiveBytesByOwner(ctx, b.ID, "")
	require.NoError(t, err)
	require.Zero(t, n, "a draft is not live")

	stats, err := s.Drops().OwnerStats(ctx, []string{a.ID, b.ID, "nobody"})
	require.NoError(t, err)
	require.Equal(t, store.OwnerStats{Drops: 2, LiveBytes: 350}, stats[a.ID])
	require.Equal(t, store.OwnerStats{Drops: 1, LiveBytes: 0}, stats[b.ID])
	_, has := stats["nobody"]
	require.False(t, has)
	empty, err := s.Drops().OwnerStats(ctx, nil)
	require.NoError(t, err)
	require.Empty(t, empty)

	require.NoError(t, s.Drops().SetOwner(ctx, s1.ID, b.ID, T.Add(time.Hour)))
	got, err := s.Drops().Get(ctx, s1.ID)
	require.NoError(t, err)
	require.Equal(t, b.ID, got.OwnerID)
	require.True(t, got.UpdatedAt.Equal(T.Add(time.Hour)))
	require.NotNil(t, got.CurrentDeployID, "a transfer moves the owner and nothing else")
	n, err = s.Drops().SumLiveBytesByOwner(ctx, b.ID, "")
	require.NoError(t, err)
	require.Equal(t, int64(100), n, "and the bytes go with the drop")
	require.ErrorIs(t, s.Drops().SetOwner(ctx, gone.ID, b.ID, T), store.ErrNotFound, "a deleted drop is not transferred")
	require.ErrorIs(t, s.Drops().SetOwner(ctx, "missing", b.ID, T), store.ErrNotFound)
}

// testReservedBytes is the other half of the storage quota's used figure: an upload that is still
// running holds its declared total against its owner, so two uploads cannot both pass on the same
// free space while neither is live yet (design 2026-09-25 section 6.3).
func testReservedBytes(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	a, b := user("ra@example.com"), user("rb@example.com")
	require.NoError(t, s.Users().Create(ctx, a))
	require.NoError(t, s.Users().Create(ctx, b))

	live := liveDrop(t, s, a.ID, "r-live", 100)
	up := deploy(live.ID, a.ID)
	up.ReservedBytes = 400
	require.NoError(t, s.Deploys().Create(ctx, up))
	got, err := s.Deploys().Get(ctx, up.ID)
	require.NoError(t, err)
	require.Equal(t, int64(400), got.ReservedBytes, "the pending row carries what it reserves")

	// A draft upload reserves nothing, which its caller says by leaving the field zero.
	other := newDrop(a.ID, "r-draft")
	require.NoError(t, s.Drops().Create(ctx, other))
	require.NoError(t, s.Deploys().Create(ctx, deploy(other.ID, a.ID)))
	theirs := newDrop(b.ID, "r-b")
	require.NoError(t, s.Drops().Create(ctx, theirs))
	bd := deploy(theirs.ID, b.ID)
	bd.ReservedBytes = 7
	require.NoError(t, s.Deploys().Create(ctx, bd))

	n, err := s.Drops().SumUsedBytesByOwner(ctx, a.ID, "")
	require.NoError(t, err)
	require.Equal(t, int64(100+400), n, "the live bytes and the reservation")
	n, err = s.Drops().SumUsedBytesByOwner(ctx, a.ID, live.ID)
	require.NoError(t, err)
	require.Zero(t, n, "the excluded drop's current bytes and its reservation both leave the figure")
	n, err = s.Drops().SumUsedBytesByOwner(ctx, b.ID, "")
	require.NoError(t, err)
	require.Equal(t, int64(7), n, "each owner's own")
	n, err = s.Drops().SumLiveBytesByOwner(ctx, a.ID, "")
	require.NoError(t, err)
	require.Equal(t, int64(100), n, "a pending deploy is not live")

	// Once the upload has finished it reserves nothing: its bytes are the current deploy's now, and
	// the two figures never count one upload twice.
	up.Status, up.TotalBytes, up.LeaseUntil = store.DeployLive, 350, nil
	fin := T
	up.FinishedAt = &fin
	fired, err := s.Deploys().Transition(ctx, up, store.DeployPending)
	require.NoError(t, err)
	require.True(t, fired)
	ok, err := s.Drops().SetCurrentDeploy(ctx, live.ID, up.ID, live.CurrentDeployID, T)
	require.NoError(t, err)
	require.True(t, ok)
	n, err = s.Drops().SumUsedBytesByOwner(ctx, a.ID, "")
	require.NoError(t, err)
	require.Equal(t, int64(350), n, "the finished upload counts once, as live, and the drop's old version not at all")
	n, err = s.Drops().SumLiveBytesByOwner(ctx, a.ID, "")
	require.NoError(t, err)
	require.Equal(t, int64(350), n)

	// A pending deploy on a drop that has been deleted holds nothing either: its flip will fail.
	require.NoError(t, s.Drops().SoftDelete(ctx, theirs.ID, store.ReasonDeleted, T))
	n, err = s.Drops().SumUsedBytesByOwner(ctx, b.ID, "")
	require.NoError(t, err)
	require.Zero(t, n)
}

// liveDrop creates a drop kept forever with one live deploy of n bytes and the pointer set to it.
func liveDrop(t *testing.T, s store.Store, owner, slug string, n int64) *store.Drop {
	t.Helper()
	ctx := context.Background()
	st := &store.Drop{Type: store.TypeSite, ID: "S-" + slug, Slug: slug, OwnerID: owner, CreatedAt: T, UpdatedAt: T}
	require.NoError(t, s.Drops().Create(ctx, st))
	d := deploy(st.ID, owner)
	d.ID = "D-" + slug
	require.NoError(t, s.Deploys().Create(ctx, d))
	finishDeploy(t, s, d, store.DeployLive, n)
	ok, err := s.Drops().SetCurrentDeploy(ctx, st.ID, d.ID, nil, T)
	require.NoError(t, err)
	require.True(t, ok)
	st.CurrentDeployID = &d.ID
	return st
}

// finishDeploy moves a pending deploy to status with n bytes, as a finished upload leaves it.
func finishDeploy(t *testing.T, s store.Store, d *store.Deploy, status store.DeployStatus, n int64) {
	t.Helper()
	fin := T
	d.Status, d.TotalBytes, d.LeaseUntil, d.FinishedAt = status, n, nil, &fin
	require.NoError(t, s.Deploys().Update(context.Background(), d))
}

func testAdminDropFilters(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	a, b := user("fa@example.com"), user("fb@example.com")
	require.NoError(t, s.Users().Create(ctx, a))
	require.NoError(t, s.Users().Create(ctx, b))
	_ = liveDrop(t, s, a.ID, "big", 5000)
	small := liveDrop(t, s, b.ID, "small", 10)
	soon := T.Add(24 * time.Hour)
	days := 1
	require.NoError(t, s.Drops().SetRetention(ctx, small.ID, &days, &soon, T))
	// A drop that has never published has no current deploy and so no live bytes to compare.
	require.NoError(t, s.Drops().Create(ctx, newDrop(a.ID, "empty")))

	page, err := s.Drops().ListAll(ctx, store.ListOptions{Limit: 10, OwnerID: b.ID})
	require.NoError(t, err)
	require.Equal(t, []string{"small"}, slugsOf(page))

	cut := T.Add(48 * time.Hour)
	page, err = s.Drops().ListAll(ctx, store.ListOptions{Limit: 10, ExpiringBefore: &cut})
	require.NoError(t, err)
	require.Equal(t, []string{"small"}, slugsOf(page), "drops kept forever have no expiry and never match, and a week away is after the cut")
	early := T.Add(time.Hour)
	page, err = s.Drops().ListAll(ctx, store.ListOptions{Limit: 10, ExpiringBefore: &early})
	require.NoError(t, err)
	require.Empty(t, page.Items)

	page, err = s.Drops().ListAll(ctx, store.ListOptions{Limit: 10, MinLiveBytes: 1000})
	require.NoError(t, err)
	require.Equal(t, []string{"big"}, slugsOf(page))
	page, err = s.Drops().ListAll(ctx, store.ListOptions{Limit: 10, MinLiveBytes: 5000})
	require.NoError(t, err)
	require.Equal(t, []string{"big"}, slugsOf(page), "at or above")

	// The filters compose with each other and with the ones that were there before.
	page, err = s.Drops().ListAll(ctx, store.ListOptions{Limit: 10, OwnerID: a.ID, MinLiveBytes: 1, Query: "bi"})
	require.NoError(t, err)
	require.Equal(t, []string{"big"}, slugsOf(page))
	page, err = s.Drops().ListAll(ctx, store.ListOptions{Limit: 10, OwnerID: a.ID, ExpiringBefore: &cut})
	require.NoError(t, err)
	require.Empty(t, page.Items)
}

func testUsersListAndTokensAll(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	for _, e := range []string{"zed@example.com", "amy@example.com"} {
		require.NoError(t, s.Users().Create(ctx, user(e)))
	}
	users, err := s.Users().List(ctx)
	require.NoError(t, err)
	require.Len(t, users, 2)
	require.Equal(t, "amy@example.com", users[0].Email, "ordered by email")
	require.Equal(t, "zed@example.com", users[1].Email)

	older := token(users[1].ID, "laptop", "aaaaaaaa1111")
	older.CreatedAt = T.Add(-time.Hour)
	require.NoError(t, s.Tokens().Create(ctx, older))
	newer := token(users[0].ID, "ci", "bbbbbbbb2222")
	require.NoError(t, s.Tokens().Create(ctx, newer))
	all, err := s.Tokens().ListAll(ctx)
	require.NoError(t, err)
	require.Len(t, all, 2, "every user's tokens")
	require.Equal(t, newer.ID, all[0].ID, "newest first")
	require.Equal(t, users[1].ID, all[1].UserID)

	require.NoError(t, s.Tokens().Revoke(ctx, older.ID), "any user's token")
	require.ErrorIs(t, s.Tokens().Revoke(ctx, older.ID), store.ErrNotFound)
	all, err = s.Tokens().ListAll(ctx)
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.Equal(t, newer.ID, all[0].ID, "and only that one")
}

// A comment may answer one top-level comment (design 2026-10-18 section 3). The listing pages by
// top-level comment and carries each one's replies, oldest first, so a thread is never split across
// pages; deleting a comment takes its replies with it; the social count counts replies too.
func testCommentReplies(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	owner, a := user("ro@example.com"), user("ra@example.com")
	for _, u := range []*store.User{owner, a} {
		require.NoError(t, s.Users().Create(ctx, u))
	}
	d := newDrop(owner.ID, "threads")
	require.NoError(t, s.Drops().Create(ctx, d))
	c1, c2, r1, r2, r3 := newID(), newID(), newID(), newID(), newID()
	add := func(id, parent, body string, at time.Time) {
		c := &store.Comment{ID: id, DropID: d.ID, UserID: a.ID, Body: body, CreatedAt: at}
		if parent != "" {
			c.ParentID = &parent
		}
		require.NoError(t, s.Social().AddComment(ctx, c))
	}
	add(c1, "", "first", T)
	add(c2, "", "second", T.Add(time.Minute))
	add(r1, c1, "re first 1", T.Add(2*time.Minute))
	add(r2, c2, "re second", T.Add(3*time.Minute))
	add(r3, c1, "re first 2", T.Add(4*time.Minute))

	page, err := s.Social().ListComments(ctx, d.ID, store.ListOptions{Limit: 1})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, c1, page.Items[0].ID)
	require.Nil(t, page.Items[0].ParentID)
	require.Equal(t, []string{r1, r3}, commentIDs(page.Items[0].Replies), "its replies, oldest first")
	require.Equal(t, c1, *page.Items[0].Replies[0].ParentID)
	require.NotEmpty(t, page.NextCursor, "a reply is not a page item: the next top-level comment is")

	page, err = s.Social().ListComments(ctx, d.ID, store.ListOptions{Limit: 1, Cursor: page.NextCursor})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, c2, page.Items[0].ID)
	require.Equal(t, []string{r2}, commentIDs(page.Items[0].Replies))
	require.Empty(t, page.NextCursor)

	sum, err := s.Social().Summaries(ctx, []string{d.ID}, a.ID)
	require.NoError(t, err)
	require.Equal(t, 5, sum[d.ID].Comments, "replies count")

	got, err := s.Social().GetComment(ctx, r1)
	require.NoError(t, err)
	require.Equal(t, c1, *got.ParentID)

	require.NoError(t, s.Social().DeleteComment(ctx, c1))
	_, err = s.Social().GetComment(ctx, r1)
	require.ErrorIs(t, err, store.ErrNotFound, "the replies went with the comment")
	sum, err = s.Social().Summaries(ctx, []string{d.ID}, a.ID)
	require.NoError(t, err)
	require.Equal(t, 2, sum[d.ID].Comments)
	page, err = s.Social().ListComments(ctx, d.ID, store.ListOptions{Limit: 10})
	require.NoError(t, err)
	require.Equal(t, []string{c2}, idsOf(page.Items))

	// A reply is inserted only if its parent is a top-level comment on the same drop at that moment,
	// in one statement, so a parent deleted between a read and the insert is the same refusal as
	// one that never was (design 2026-10-18 section 3).
	other := newDrop(owner.ID, "threads-other")
	require.NoError(t, s.Drops().Create(ctx, other))
	gone := c1
	require.ErrorIs(t, s.Social().AddComment(ctx, &store.Comment{ID: newID(), DropID: d.ID, UserID: a.ID, Body: "x", CreatedAt: T, ParentID: &gone}), store.ErrNoParent, "a deleted parent")
	require.ErrorIs(t, s.Social().AddComment(ctx, &store.Comment{ID: newID(), DropID: other.ID, UserID: a.ID, Body: "x", CreatedAt: T, ParentID: &c2}), store.ErrNoParent, "a parent on another drop")
	require.ErrorIs(t, s.Social().AddComment(ctx, &store.Comment{ID: newID(), DropID: d.ID, UserID: a.ID, Body: "x", CreatedAt: T, ParentID: &r2}), store.ErrNoParent, "a parent that is a reply")
	require.NoError(t, s.Social().AddComment(ctx, &store.Comment{ID: newID(), DropID: d.ID, UserID: a.ID, Body: "ok", CreatedAt: T, ParentID: &c2}))
}

func commentIDs(cs []store.Comment) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.ID)
	}
	return out
}

func idsOf(ts []store.CommentThread) []string {
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		out = append(out, t.ID)
	}
	return out
}

// A private drop is the owner's and admins' (design 2026-10-18 section 4): a grantee's VisibleTo
// listing, their bookmarks and their Shared with me all leave it out, while the owner's own listing
// keeps it. Setting it back to restricted brings it back for the grantee.
func testPrivateVisibility(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	owner, grantee := user("po@example.com"), user("pg@example.com")
	for _, u := range []*store.User{owner, grantee} {
		require.NoError(t, s.Users().Create(ctx, u))
	}
	d := newDrop(owner.ID, "secret")
	d.Visibility = store.VisibilityPrivate
	require.NoError(t, s.Drops().Create(ctx, d))
	require.NoError(t, s.Grants().Add(ctx, &store.Grant{DropID: d.ID, Email: grantee.Email, Role: store.RoleEditor, AddedBy: owner.ID, AddedAt: T}))
	require.NoError(t, s.Grants().ResolveForUser(ctx, grantee.ID, grantee.Email))
	require.NoError(t, s.Social().Bookmark(ctx, d.ID, grantee.ID, T))

	p, err := s.Drops().ListAll(ctx, store.ListOptions{Limit: 10, VisibleTo: grantee.ID})
	require.NoError(t, err)
	require.Empty(t, slugsOf(p), "a grant opens nothing on a private drop")
	p, err = s.Drops().ListAll(ctx, store.ListOptions{Limit: 10, VisibleTo: owner.ID})
	require.NoError(t, err)
	require.Equal(t, []string{"secret"}, slugsOf(p))
	p, err = s.Drops().ListAll(ctx, store.ListOptions{Limit: 10, SharedWith: grantee.ID})
	require.NoError(t, err)
	require.Empty(t, slugsOf(p), "Shared with me leaves a private drop out")
	marks, err := s.Social().ListBookmarked(ctx, grantee.ID, store.ListOptions{Limit: 10, VisibleTo: grantee.ID})
	require.NoError(t, err)
	require.Empty(t, slugsOf(marks), "the bookmark stays but the drop is not listed")

	require.NoError(t, s.Drops().SetVisibility(ctx, d.ID, store.VisibilityRestricted, T.Add(time.Minute)))
	p, err = s.Drops().ListAll(ctx, store.ListOptions{Limit: 10, VisibleTo: grantee.ID})
	require.NoError(t, err)
	require.Equal(t, []string{"secret"}, slugsOf(p), "restricted again, the grant counts again")
	p, err = s.Drops().ListAll(ctx, store.ListOptions{Limit: 10, SharedWith: grantee.ID})
	require.NoError(t, err)
	require.Equal(t, []string{"secret"}, slugsOf(p))
	marks, err = s.Social().ListBookmarked(ctx, grantee.ID, store.ListOptions{Limit: 10, VisibleTo: grantee.ID})
	require.NoError(t, err)
	require.Equal(t, []string{"secret"}, slugsOf(marks))
}

// testDeployWaiting pins the draft a card shows as "v2 waiting": the
// newest ready version newer than the live one, or any ready version when nothing is live, never one
// purged or being purged, and nothing for a drop whose ready versions are older than what is live.
func testDeployWaiting(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("wait@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	settle := func(d *store.Deploy, status store.DeployStatus) {
		t.Helper()
		fin := T.Add(time.Minute)
		d.Status, d.FinishedAt, d.LeaseUntil = status, &fin, nil
		require.NoError(t, s.Deploys().Update(ctx, d))
	}
	add := func(drop *store.Drop, status store.DeployStatus) *store.Deploy {
		t.Helper()
		d := deploy(drop.ID, u.ID)
		require.NoError(t, s.Deploys().Create(ctx, d))
		settle(d, status)
		return d
	}
	live := func(drop *store.Drop, d *store.Deploy) {
		t.Helper()
		fired, err := s.Drops().SetCurrentDeploy(ctx, drop.ID, d.ID, nil, T.Add(time.Minute))
		require.NoError(t, err)
		require.True(t, fired)
	}

	// a: v1 live, v2 ready, v3 ready but purged, v4 ready and being purged, v5 failed: v2 waits.
	a := newDrop(u.ID, "wait-a")
	require.NoError(t, s.Drops().Create(ctx, a))
	live(a, add(a, store.DeployLive))
	v2 := add(a, store.DeployReady)
	v3 := add(a, store.DeployReady)
	gone := T.Add(2 * time.Minute)
	v3.PurgedAt = &gone
	require.NoError(t, s.Deploys().Update(ctx, v3))
	v4 := add(a, store.DeployReady)
	v4.LeaseUntil = &gone
	require.NoError(t, s.Deploys().Update(ctx, v4))
	marked, err := s.Deploys().MarkPurging(ctx, v4.ID, T.Add(time.Minute))
	require.NoError(t, err)
	require.True(t, marked)
	add(a, store.DeployFailed)

	// b: nothing live, v1 ready: v1 waits.
	b := newDrop(u.ID, "wait-b")
	require.NoError(t, s.Drops().Create(ctx, b))
	b1 := add(b, store.DeployReady)

	// c: v1 ready, then v2 live: the draft is older than what is live, so nothing waits.
	c := newDrop(u.ID, "wait-c")
	require.NoError(t, s.Drops().Create(ctx, c))
	add(c, store.DeployReady)
	live(c, add(c, store.DeployLive))

	// d: no versions at all.
	d := newDrop(u.ID, "wait-d")
	require.NoError(t, s.Drops().Create(ctx, d))

	got, err := s.Deploys().Waiting(ctx, []string{a.ID, b.ID, c.ID, d.ID}, u.ID)
	require.NoError(t, err)
	require.Equal(t, map[string]store.WaitingVersion{
		a.ID: {ID: v2.ID, Version: 2},
		b.ID: {ID: b1.ID, Version: 1},
	}, got)

	// Each member is offered their own newest draft (design 2026-11-11 section 6.9): another member's
	// draft on b waits for them, not for u.
	o := user("waiter@example.com")
	require.NoError(t, s.Users().Create(ctx, o))
	theirs := deploy(b.ID, o.ID)
	require.NoError(t, s.Deploys().Create(ctx, theirs))
	fin := T.Add(time.Minute)
	theirs.Status, theirs.FinishedAt, theirs.LeaseUntil = store.DeployReady, &fin, nil
	require.NoError(t, s.Deploys().Update(ctx, theirs))
	mine, err := s.Deploys().Waiting(ctx, []string{b.ID}, u.ID)
	require.NoError(t, err)
	require.Equal(t, b1.ID, mine[b.ID].ID, "u's own draft, though another member's is newer")
	other, err := s.Deploys().Waiting(ctx, []string{b.ID}, o.ID)
	require.NoError(t, err)
	require.Equal(t, theirs.ID, other[b.ID].ID)

	none, err := s.Deploys().Waiting(ctx, nil, u.ID)
	require.NoError(t, err)
	require.Empty(t, none)
}

// testDropListingTotal pins the count Home shows beside its heading: with WithTotal the
// page carries how many rows the listing matches across every page, the same filters applied and the
// cursor not, so the second page says the same number as the first. Without it, no count is run.
func testDropListingTotal(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u1, u2 := user("tot1@example.com"), user("tot2@example.com")
	require.NoError(t, s.Users().Create(ctx, u1))
	require.NoError(t, s.Users().Create(ctx, u2))
	for i := 0; i < 5; i++ {
		d := newDrop(u1.ID, fmt.Sprintf("tot-%d", i))
		d.UpdatedAt = T.Add(time.Duration(i) * time.Minute)
		require.NoError(t, s.Drops().Create(ctx, d))
	}
	hidden := newDrop(u2.ID, "tot-hidden")
	hidden.Visibility = store.VisibilityRestricted
	require.NoError(t, s.Drops().Create(ctx, hidden))
	gone := newDrop(u1.ID, "tot-gone")
	require.NoError(t, s.Drops().Create(ctx, gone))
	require.NoError(t, s.Drops().SoftDelete(ctx, gone.ID, store.ReasonDeleted, T))
	archived := newDrop(u1.ID, "tot-archived")
	archived.ExpiresAt, archived.ArchivedAt, archived.ArchiveExpiresAt = nil, &T, ptr(T.Add(time.Hour))
	archived.ArchiveGeneration, archived.ArchivedBytes = 3, 27
	require.NoError(t, s.Drops().Create(ctx, archived))

	p1, err := s.Drops().ListAll(ctx, store.ListOptions{Limit: 2, VisibleTo: u1.ID, WithTotal: true})
	require.NoError(t, err)
	require.Len(t, p1.Items, 2)
	require.NotNil(t, p1.Total)
	require.Equal(t, 5, *p1.Total, "only visible active drops count")

	p2, err := s.Drops().ListAll(ctx, store.ListOptions{Limit: 2, VisibleTo: u1.ID, WithTotal: true, Cursor: p1.NextCursor})
	require.NoError(t, err)
	require.NotNil(t, p2.Total)
	require.Equal(t, 5, *p2.Total, "the cursor does not narrow the count")

	q, err := s.Drops().ListAll(ctx, store.ListOptions{Limit: 2, VisibleTo: u1.ID, WithTotal: true, Query: "tot-1"})
	require.NoError(t, err)
	require.NotNil(t, q.Total)
	require.Equal(t, 1, *q.Total, "the query narrows the count as it narrows the rows")

	beyond := encodeCursor(T.Add(-time.Minute), hidden.ID)
	last, err := s.Drops().ListAll(ctx, store.ListOptions{VisibleTo: u1.ID, WithTotal: true, Cursor: beyond})
	require.NoError(t, err)
	require.Empty(t, last.Items)
	require.Empty(t, last.NextCursor)
	require.NotNil(t, last.Total)
	require.Equal(t, 5, *last.Total, "an empty later page still counts all visible matching drops")

	empty, err := s.Drops().ListAll(ctx, store.ListOptions{VisibleTo: u1.ID, WithTotal: true, Query: "no-match"})
	require.NoError(t, err)
	require.Empty(t, empty.Items)
	require.NotNil(t, empty.Total)
	require.Zero(t, *empty.Total)

	// ListByOwner's condition takes the first placeholder, so the count's arguments start after it.
	own, err := s.Drops().ListByOwner(ctx, u1.ID, store.ListOptions{Limit: 2, WithTotal: true, Query: "tot"})
	require.NoError(t, err)
	require.NotNil(t, own.Total)
	require.Equal(t, 5, *own.Total, "the owner's five active drops")

	opts := store.ListOptions{State: store.StateArchived, ActiveAt: &T, WithTotal: true, WithStateCounts: true}
	saved, err := s.Drops().ListByOwner(ctx, u1.ID, opts)
	require.NoError(t, err)
	require.Len(t, saved.Items, 1)
	require.Equal(t, archived.ArchiveGeneration, saved.Items[0].ArchiveGeneration)
	require.Equal(t, archived.ArchivedBytes, saved.Items[0].ArchivedBytes)
	require.Equal(t, archived.ArchiveExpiresAt, saved.Items[0].ArchiveExpiresAt)
	require.Equal(t, ptr(1), saved.Total, "the total includes the state filter")
	require.Equal(t, 5, saved.StateCounts[store.StateUnpublished], "state counts exclude the state filter")
	require.Equal(t, 6, saved.StateCounts[store.StateAll])

	opts.Cursor = beyond
	end, err := s.Drops().ListByOwner(ctx, u1.ID, opts)
	require.NoError(t, err)
	require.Empty(t, end.Items)
	require.Equal(t, saved.Total, end.Total)
	require.Equal(t, saved.StateCounts, end.StateCounts)

	plain, err := s.Drops().ListAll(ctx, store.ListOptions{Limit: 2})
	require.NoError(t, err)
	require.Nil(t, plain.Total, "no count unless asked for")
}

// testCommentResolving pins resolving and reopening a comment, the version and the client a comment
// was written with, and the unresolved count (design 2026-10-24 sections 4.1 and 5.1).
func testCommentResolving(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	owner, a, b, c := user("vo@example.com"), user("va@example.com"), user("vb@example.com"), user("vc@example.com")
	for _, u := range []*store.User{owner, a, b, c} {
		require.NoError(t, s.Users().Create(ctx, u))
	}
	d := newDrop(owner.ID, "resolving")
	require.NoError(t, s.Drops().Create(ctx, d))
	c1, c2, r1, r2 := newID(), newID(), newID(), newID()
	require.NoError(t, s.Social().AddComment(ctx, &store.Comment{ID: c1, DropID: d.ID, UserID: a.ID, Body: "make it blue", CreatedAt: T, Version: ptr(3), Via: "Claude Code", ChangeRequest: true}))
	require.NoError(t, s.Social().AddComment(ctx, &store.Comment{ID: r1, DropID: d.ID, UserID: b.ID, Body: "agreed", CreatedAt: T.Add(time.Minute), ParentID: &c1}))
	require.NoError(t, s.Social().AddComment(ctx, &store.Comment{ID: r2, DropID: d.ID, UserID: owner.ID, Body: "on it", CreatedAt: T.Add(2 * time.Minute), ParentID: &c1}))
	require.NoError(t, s.Social().AddComment(ctx, &store.Comment{ID: c2, DropID: d.ID, UserID: a.ID, Body: "nice", CreatedAt: T.Add(3 * time.Minute), ChangeRequest: true}))

	got := func(id string) *store.Comment {
		t.Helper()
		g, err := s.Social().GetComment(ctx, id)
		require.NoError(t, err)
		return g
	}
	require.Equal(t, 3, *got(c1).Version)
	require.Equal(t, "Claude Code", got(c1).Via)
	require.Nil(t, got(c2).Version)
	require.Equal(t, "", got(c2).Via)
	require.Nil(t, got(c2).ResolvedAt)

	changed, err := s.Social().Resolve(ctx, c2, b.ID, ptr(4), T)
	require.NoError(t, err)
	require.True(t, changed)
	changed, err = s.Social().Resolve(ctx, c2, c.ID, ptr(5), T.Add(time.Minute))
	require.NoError(t, err)
	require.False(t, changed, "a second resolve changes nothing")
	require.Equal(t, b.ID, *got(c2).ResolvedBy, "the first resolver is kept")
	require.Equal(t, 4, *got(c2).ResolvedVersion)
	require.True(t, got(c2).ResolvedAt.Equal(T))

	changed, err = s.Social().Resolve(ctx, c1, b.ID, nil, T)
	require.NoError(t, err)
	require.True(t, changed, "a drop with no live version can still have a comment resolved")
	require.Nil(t, got(c1).ResolvedVersion)

	_, err = s.Social().Resolve(ctx, r1, b.ID, nil, T)
	require.ErrorIs(t, err, store.ErrIsReply)
	_, err = s.Social().Reopen(ctx, r1)
	require.ErrorIs(t, err, store.ErrIsReply)
	_, err = s.Social().Resolve(ctx, "missing", b.ID, nil, T)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = s.Social().Reopen(ctx, "missing")
	require.ErrorIs(t, err, store.ErrNotFound)

	replies, err := s.Social().ListReplies(ctx, c1)
	require.NoError(t, err)
	require.Equal(t, []string{r1, r2}, commentIDs(replies), "a thread's replies, oldest first")
	replies, err = s.Social().ListReplies(ctx, c2)
	require.NoError(t, err)
	require.Empty(t, replies)

	page, err := s.Social().ListComments(ctx, d.ID, store.ListOptions{Limit: 10, OpenChangeRequests: true})
	require.NoError(t, err)
	require.Empty(t, page.Items, "both top-level comments are resolved")

	changed, err = s.Social().Reopen(ctx, c2)
	require.NoError(t, err)
	require.True(t, changed)
	changed, err = s.Social().Reopen(ctx, c2)
	require.NoError(t, err)
	require.False(t, changed, "reopening an open comment changes nothing")
	require.Nil(t, got(c2).ResolvedAt)
	require.Nil(t, got(c2).ResolvedBy)
	require.Nil(t, got(c2).ResolvedVersion)

	page, err = s.Social().ListComments(ctx, d.ID, store.ListOptions{Limit: 10, OpenChangeRequests: true})
	require.NoError(t, err)
	require.Equal(t, []string{c2}, idsOf(page.Items))

	sum, err := s.Social().Summaries(ctx, []string{d.ID}, b.ID)
	require.NoError(t, err)
	require.Equal(t, 1, sum[d.ID].OpenChangeRequests)
	require.Equal(t, 4, sum[d.ID].Comments)
}

// testNotifications pins the notification store: grouping repeats into one unread row, the listing's
// order and visibility, reading, and the cleanup (design 2026-10-24 sections 3.5 and 4.3).
func testNotifications(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	owner, bob, kari := user("no@example.com"), user("nb@example.com"), user("nk@example.com")
	for _, u := range []*store.User{owner, bob, kari} {
		require.NoError(t, s.Users().Create(ctx, u))
	}
	pub := newDrop(owner.ID, "n-public")
	restr := newDrop(owner.ID, "n-restricted")
	for _, d := range []*store.Drop{pub, restr} {
		require.NoError(t, s.Drops().Create(ctx, d))
	}
	require.NoError(t, s.Drops().SetVisibility(ctx, restr.ID, "restricted", T))
	require.NoError(t, s.Grants().Add(ctx, &store.Grant{DropID: restr.ID, Email: bob.Email, AddedBy: owner.ID, AddedAt: T}))
	comment := func(d *store.Drop, body string) string {
		id := newID()
		require.NoError(t, s.Social().AddComment(ctx, &store.Comment{ID: id, DropID: d.ID, UserID: kari.ID, Body: body, CreatedAt: T}))
		return id
	}
	c1, c2, c3 := comment(pub, "one"), comment(pub, "two"), comment(restr, "three")
	notify := func(d *store.Drop, cid, excerpt string, at time.Time) {
		t.Helper()
		require.NoError(t, s.Notifications().Notify(ctx, &store.Notification{ID: newID(), UserID: bob.ID, Kind: store.NotifyComment,
			DropID: d.ID, CommentID: cid, ActorID: kari.ID, Excerpt: excerpt, CreatedAt: at}, 10*time.Minute))
	}
	list := func() []store.Notification {
		t.Helper()
		page, err := s.Notifications().List(ctx, bob.ID, store.ListOptions{Limit: 10, VisibleTo: bob.ID})
		require.NoError(t, err)
		return page.Items
	}
	unread := func() int {
		t.Helper()
		n, err := s.Notifications().CountUnread(ctx, bob.ID, bob.ID)
		require.NoError(t, err)
		return n.All
	}

	notify(pub, c1, "one", T)
	notify(pub, c2, "two", T.Add(9*time.Minute))
	items := list()
	require.Len(t, items, 1, "a repeat within ten minutes joins the unread row")
	require.Equal(t, 2, items[0].Count)
	require.Equal(t, "two", items[0].Excerpt)
	require.Equal(t, c2, items[0].CommentID)
	require.True(t, items[0].CreatedAt.Equal(T.Add(9*time.Minute)))

	notify(pub, c2, "late", T.Add(20*time.Minute))
	require.Len(t, list(), 2, "eleven minutes after the last one is a new row")
	notify(restr, c3, "three", T.Add(21*time.Minute))
	items = list()
	require.Len(t, items, 3)
	require.Equal(t, "three", items[0].Excerpt, "newest first")
	require.Equal(t, 3, unread())

	page, err := s.Notifications().List(ctx, bob.ID, store.ListOptions{Limit: 2, VisibleTo: bob.ID})
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	require.NotEmpty(t, page.NextCursor)
	page, err = s.Notifications().List(ctx, bob.ID, store.ListOptions{Limit: 2, VisibleTo: bob.ID, Cursor: page.NextCursor})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Empty(t, page.NextCursor)

	// Losing access takes the drop's items out of the listing and the count.
	require.NoError(t, s.Grants().Remove(ctx, restr.ID, bob.Email))
	require.Len(t, list(), 2)
	require.Equal(t, 2, unread())
	require.NoError(t, s.Grants().Add(ctx, &store.Grant{DropID: restr.ID, Email: bob.Email, AddedBy: owner.ID, AddedAt: T}))
	require.Len(t, list(), 3)
	require.NoError(t, s.Drops().SetVisibility(ctx, restr.ID, "private", T))
	require.Len(t, list(), 2, "a private drop's items leave too")
	require.NoError(t, s.Drops().SetVisibility(ctx, restr.ID, "restricted", T))

	// A soft-deleted drop's items leave at once, before any purge.
	require.NoError(t, s.Drops().SoftDelete(ctx, restr.ID, store.ReasonDeleted, T))
	require.Len(t, list(), 2)
	require.Equal(t, 2, unread())

	// A deleted comment takes its notification with it.
	require.NoError(t, s.Social().DeleteComment(ctx, c1))
	require.Len(t, list(), 2, "the grouped row points at c2, which is still there")
	require.NoError(t, s.Social().DeleteComment(ctx, c2))
	require.Empty(t, list())

	// Reading: another user's ids are ignored, nil means all, and a read row is never joined.
	c4 := comment(pub, "four")
	notify(pub, c4, "four", T.Add(30*time.Minute))
	items = list()
	require.Len(t, items, 1)
	require.NoError(t, s.Notifications().MarkRead(ctx, owner.ID, []string{items[0].ID}, T.Add(31*time.Minute)))
	require.Equal(t, 1, unread(), "marking someone else's row changes nothing")
	require.NoError(t, s.Notifications().MarkRead(ctx, bob.ID, nil, T.Add(31*time.Minute)))
	require.Equal(t, 0, unread())
	require.NotNil(t, list()[0].ReadAt)
	notify(pub, c4, "again", T.Add(32*time.Minute))
	require.Len(t, list(), 2, "a read row is never joined")
	require.Equal(t, 1, unread())

	// Two unread rows for the same key, as a race leaves them: Notify bumps only the newer.
	c5 := comment(pub, "five")
	for _, at := range []time.Time{T.Add(40 * time.Minute), T.Add(41 * time.Minute)} {
		_, err := s.(*DB).q.ExecContext(ctx, `INSERT INTO notifications (id, user_id, kind, drop_id, comment_id, actor_id, count, excerpt, created_at)
			VALUES ($1, $2, 'reply', $3, $4, $5, 1, 'x', $6)`, newID(), bob.ID, pub.ID, c5, kari.ID, at)
		require.NoError(t, err)
	}
	require.NoError(t, s.Notifications().Notify(ctx, &store.Notification{ID: newID(), UserID: bob.ID, Kind: store.NotifyReply,
		DropID: pub.ID, CommentID: c5, ActorID: kari.ID, Excerpt: "y", CreatedAt: T.Add(42 * time.Minute)}, 10*time.Minute))
	counts := []int{}
	for _, n := range list() {
		if n.Kind == store.NotifyReply {
			counts = append(counts, n.Count)
		}
	}
	require.Equal(t, []int{2, 1}, counts, "only the newer row is bumped")

	// Cleanup removes rows read before the cut and keeps the unread.
	n, err := s.Notifications().DeleteReadBefore(ctx, T.Add(31*24*time.Hour), 100)
	require.NoError(t, err)
	require.Equal(t, 2, n, "c4's row and the soft-deleted drop's row, which marking all read covered too")
	require.Len(t, list(), 3)

	require.NoError(t, s.Notifications().DeleteByDrop(ctx, pub.ID))
	require.Empty(t, list())
}

// testAgentIdentity pins what the hint and the via label read: the marker that a member's agent has
// read comments, a sign-in by id, and the newest live sign-in (design 2026-10-24 sections 5.4, 5.5).
func testAgentIdentity(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u, other := user("agent@example.com"), user("none@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	require.NoError(t, s.Users().Create(ctx, other))

	got, err := s.Users().Get(ctx, u.ID)
	require.NoError(t, err)
	require.Nil(t, got.AgentReadCommentsAt)
	require.NoError(t, s.Users().MarkAgentReadComments(ctx, u.ID, T))
	require.NoError(t, s.Users().MarkAgentReadComments(ctx, u.ID, T.Add(time.Hour)))
	got, err = s.Users().Get(ctx, u.ID)
	require.NoError(t, err)
	require.True(t, got.AgentReadCommentsAt.Equal(T), "the first time is kept")

	older := oauthGrant(u.ID, "ai000000old1")
	require.NoError(t, s.OAuthGrants().Create(ctx, older, accessToken(u.ID, "ai000000aaa1", T)))
	newer := oauthGrant(u.ID, "ai000000new1")
	newer.ClientName = "Cursor"
	newer.CreatedAt = T.Add(time.Hour)
	require.NoError(t, s.OAuthGrants().Create(ctx, newer, accessToken(u.ID, "ai000000aaa2", T)))
	expired := oauthGrant(u.ID, "ai000000exp1")
	expired.ClientName = "Expired"
	expired.CreatedAt = T.Add(2 * time.Hour)
	expired.IdleExpiresAt = T.Add(-time.Minute)
	require.NoError(t, s.OAuthGrants().Create(ctx, expired, accessToken(u.ID, "ai000000aaa3", T)))

	g, err := s.OAuthGrants().Get(ctx, older.ID)
	require.NoError(t, err)
	require.Equal(t, "Claude Code", g.ClientName)
	_, err = s.OAuthGrants().Get(ctx, "missing")
	require.ErrorIs(t, err, store.ErrNotFound)

	live, err := s.OAuthGrants().NewestLive(ctx, u.ID, T)
	require.NoError(t, err)
	require.Equal(t, newer.ID, live.ID, "the newest of the live sign-ins; the expired one is skipped")
	_, err = s.OAuthGrants().NewestLive(ctx, other.ID, T)
	require.ErrorIs(t, err, store.ErrNotFound)
}

// testNotificationGroupingByThread: replies group per thread, and resolving the same comment again
// does not count it twice (final review, Minor 1).
func testNotificationGroupingByThread(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	owner, kari := user("go@example.com"), user("gk@example.com")
	require.NoError(t, s.Users().Create(ctx, owner))
	require.NoError(t, s.Users().Create(ctx, kari))
	d := newDrop(owner.ID, "grouping")
	require.NoError(t, s.Drops().Create(ctx, d))
	a, b := newID(), newID()
	for _, id := range []string{a, b} {
		require.NoError(t, s.Social().AddComment(ctx, &store.Comment{ID: id, DropID: d.ID, UserID: owner.ID, Body: "x", CreatedAt: T}))
	}
	n := func(kind, comment string, at time.Time) {
		require.NoError(t, s.Notifications().Notify(ctx, &store.Notification{ID: newID(), UserID: owner.ID, Kind: kind, DropID: d.ID,
			CommentID: comment, SourceID: comment, ActorID: kari.ID, CreatedAt: at}, 10*time.Minute))
	}
	n(store.NotifyReply, a, T)
	n(store.NotifyReply, b, T.Add(time.Minute))
	n(store.NotifyReply, b, T.Add(2*time.Minute))
	n(store.NotifyResolved, a, T.Add(3*time.Minute))
	n(store.NotifyResolved, a, T.Add(4*time.Minute))
	n(store.NotifyResolved, b, T.Add(5*time.Minute))
	page, err := s.Notifications().List(ctx, owner.ID, store.ListOptions{Limit: 10})
	require.NoError(t, err)
	got := map[string]int{}
	for _, x := range page.Items {
		got[x.Kind+":"+x.CommentID] += x.Count
	}
	require.Equal(t, map[string]int{"reply:" + a: 1, "reply:" + b: 2, "resolved:" + b: 2}, got, "replies per thread; a comment resolved again is not counted twice")
}

// testCommentMentions pins design 2026-10-24 section 17's storage: a comment keeps the ids it
// mentions in the order given, on top-level comments and replies alike, every read carries them, a
// comment without any reads an empty list, more than ten is refused, and a mention notification is
// a kind the table takes.
func testCommentMentions(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	owner, bob, kari := user("mo@example.com"), user("mb@example.com"), user("mk@example.com")
	for _, u := range []*store.User{owner, bob, kari} {
		require.NoError(t, s.Users().Create(ctx, u))
	}
	d := newDrop(owner.ID, "mentions")
	require.NoError(t, s.Drops().Create(ctx, d))
	top := &store.Comment{ID: newID(), DropID: d.ID, UserID: owner.ID, Body: "@Kari @Bob look", CreatedAt: T, Mentions: []string{kari.ID, bob.ID}}
	require.NoError(t, s.Social().AddComment(ctx, top))
	reply := &store.Comment{ID: newID(), DropID: d.ID, UserID: bob.ID, Body: "@Kari yes", CreatedAt: T.Add(time.Second), ParentID: &top.ID, Mentions: []string{kari.ID}}
	require.NoError(t, s.Social().AddComment(ctx, reply))
	plain := &store.Comment{ID: newID(), DropID: d.ID, UserID: owner.ID, Body: "none", CreatedAt: T.Add(2 * time.Second)}
	require.NoError(t, s.Social().AddComment(ctx, plain))

	got, err := s.Social().GetComment(ctx, top.ID)
	require.NoError(t, err)
	require.Equal(t, []string{kari.ID, bob.ID}, got.Mentions, "in the order given")
	page, err := s.Social().ListComments(ctx, d.ID, store.ListOptions{})
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	require.Equal(t, []string{kari.ID, bob.ID}, page.Items[0].Mentions)
	require.Equal(t, []string{kari.ID}, page.Items[0].Replies[0].Mentions)
	require.Empty(t, page.Items[1].Mentions)
	replies, err := s.Social().ListReplies(ctx, top.ID)
	require.NoError(t, err)
	require.Equal(t, []string{kari.ID}, replies[0].Mentions)

	many := make([]string, 11)
	for i := range many {
		many[i] = kari.ID
	}
	require.Error(t, s.Social().AddComment(ctx, &store.Comment{ID: newID(), DropID: d.ID, UserID: owner.ID, Body: "x", CreatedAt: T, Mentions: many}), "more than ten")

	require.NoError(t, s.Notifications().Notify(ctx, &store.Notification{ID: newID(), UserID: kari.ID, Kind: store.NotifyMention,
		DropID: d.ID, CommentID: top.ID, SourceID: top.ID, ActorID: owner.ID, Excerpt: "@Kari @Bob look", CreatedAt: T}, 10*time.Minute))
}

// testCommentEditing pins EditComment: it replaces the body, the mentions and the change request mark,
// stamps EditedAt only when one of them changes, clears the resolution of a change request made
// conversation, and refuses to make a reply a change request.
func testCommentEditing(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	owner, bob := user("eo@example.com"), user("eb@example.com")
	for _, u := range []*store.User{owner, bob} {
		require.NoError(t, s.Users().Create(ctx, u))
	}
	d := newDrop(owner.ID, "editing")
	require.NoError(t, s.Drops().Create(ctx, d))
	top := &store.Comment{ID: newID(), DropID: d.ID, UserID: bob.ID, Body: "make it blue", CreatedAt: T, ChangeRequest: true, Mentions: []string{owner.ID}}
	require.NoError(t, s.Social().AddComment(ctx, top))
	reply := &store.Comment{ID: newID(), DropID: d.ID, UserID: owner.ID, Body: "on it", CreatedAt: T.Add(time.Second), ParentID: &top.ID}
	require.NoError(t, s.Social().AddComment(ctx, reply))
	got := func(id string) *store.Comment {
		t.Helper()
		g, err := s.Social().GetComment(ctx, id)
		require.NoError(t, err)
		return g
	}
	require.Nil(t, got(top.ID).EditedAt)

	same := store.CommentEdit{Body: "make it blue", Mentions: []string{owner.ID}, ChangeRequest: true}
	require.NoError(t, s.Social().EditComment(ctx, top.ID, same, T.Add(time.Minute)))
	require.Nil(t, got(top.ID).EditedAt, "nothing changed")

	require.NoError(t, s.Social().EditComment(ctx, top.ID, store.CommentEdit{Body: "make it green", ChangeRequest: true}, T.Add(time.Minute)))
	g := got(top.ID)
	require.Equal(t, "make it green", g.Body)
	require.Empty(t, g.Mentions)
	require.True(t, g.ChangeRequest)
	require.True(t, g.EditedAt.Equal(T.Add(time.Minute)))
	require.True(t, g.CreatedAt.Equal(T), "the comment keeps its time")

	_, err := s.Social().Resolve(ctx, top.ID, owner.ID, ptr(2), T.Add(2*time.Minute))
	require.NoError(t, err)
	require.NoError(t, s.Social().EditComment(ctx, top.ID, store.CommentEdit{Body: "make it green", ChangeRequest: true}, T.Add(3*time.Minute)))
	require.NotNil(t, got(top.ID).ResolvedAt, "a change request kept keeps its resolution")
	require.NoError(t, s.Social().EditComment(ctx, top.ID, store.CommentEdit{Body: "make it green"}, T.Add(3*time.Minute)))
	g = got(top.ID)
	require.False(t, g.ChangeRequest)
	require.Nil(t, g.ResolvedAt)
	require.Nil(t, g.ResolvedBy)
	require.Nil(t, g.ResolvedVersion)
	require.True(t, g.EditedAt.Equal(T.Add(3*time.Minute)))

	require.ErrorIs(t, s.Social().EditComment(ctx, reply.ID, store.CommentEdit{Body: "x", ChangeRequest: true}, T), store.ErrIsReply)
	require.NoError(t, s.Social().EditComment(ctx, reply.ID, store.CommentEdit{Body: "done", Mentions: []string{bob.ID}}, T.Add(4*time.Minute)))
	r := got(reply.ID)
	require.Equal(t, "done", r.Body)
	require.Equal(t, []string{bob.ID}, r.Mentions)
	require.NotNil(t, r.EditedAt)
	require.ErrorIs(t, s.Social().EditComment(ctx, "missing", store.CommentEdit{Body: "x"}, T), store.ErrNotFound)

	page, err := s.Social().ListComments(ctx, d.ID, store.ListOptions{Limit: 10})
	require.NoError(t, err)
	require.NotNil(t, page.Items[0].EditedAt, "a listing carries it")
	require.NotNil(t, page.Items[0].Replies[0].EditedAt)
}

// testCommentAnchors pins the per-drop numbers pins show (design 2026-10-24 section 5.1, now every
// top-level comment's number, design 2026-11-14 section 1.1): the nth pinned
// comment is number n, a deleted pin's number is never handed out again (the highest included, which
// MAX + 1 would reuse), a reply cannot be pinned, and pins written at once never share a number.
func testCommentAnchors(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	owner := user("an@example.com")
	require.NoError(t, s.Users().Create(ctx, owner))
	d := newDrop(owner.ID, "anchors")
	require.NoError(t, s.Drops().Create(ctx, d))
	anchor := json.RawMessage(`{"path":"/","selector":"#march","tag":"p","text":"March","box":{"x":0.1,"y":20,"w":0.5,"h":18},"width":1280}`)
	add := func(c *store.Comment) *store.Comment {
		t.Helper()
		c.ID, c.DropID, c.UserID, c.CreatedAt = newID(), d.ID, owner.ID, T
		if c.Body == "" {
			c.Body = "x"
		}
		require.NoError(t, s.Social().AddComment(ctx, c))
		g, err := s.Social().GetComment(ctx, c.ID)
		require.NoError(t, err)
		return g
	}
	p1 := add(&store.Comment{Anchor: anchor})
	require.NotNil(t, p1.Number)
	require.Equal(t, 1, *p1.Number)
	require.JSONEq(t, string(anchor), string(p1.Anchor))
	p2 := add(&store.Comment{Anchor: anchor})
	require.Equal(t, 2, *p2.Number)
	plain := add(&store.Comment{})
	require.Equal(t, 3, *plain.Number, "a comment without a pin is numbered too")
	require.Nil(t, plain.Anchor)

	require.NoError(t, s.Social().DeleteComment(ctx, plain.ID))
	p3 := add(&store.Comment{Anchor: anchor})
	require.Equal(t, 4, *p3.Number, "a deleted comment's number, even the highest, is never reused")

	err := s.Social().AddComment(ctx, &store.Comment{ID: newID(), DropID: d.ID, UserID: owner.ID, Body: "r", CreatedAt: T, ParentID: &p1.ID, Anchor: anchor})
	require.ErrorIs(t, err, store.ErrIsReply)

	race := newDrop(owner.ID, "anchors-race")
	require.NoError(t, s.Drops().Create(ctx, race))
	var wg sync.WaitGroup
	errs := make([]error, 20)
	ids := make([]string, 20)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ids[i] = newID()
			errs[i] = s.Social().AddComment(ctx, &store.Comment{ID: ids[i], DropID: race.ID, UserID: owner.ID, Body: "x", CreatedAt: T, Anchor: anchor})
		}()
	}
	wg.Wait()
	seen := map[int]bool{}
	for i, id := range ids {
		require.NoError(t, errs[i])
		g, err := s.Social().GetComment(ctx, id)
		require.NoError(t, err)
		require.False(t, seen[*g.Number], "pin %d handed out twice", *g.Number)
		seen[*g.Number] = true
	}
	for n := 1; n <= 20; n++ {
		require.True(t, seen[n], "pin %d missing", n)
	}
}

// testCommentNumbers pins design 2026-11-14 section 1.1: every top-level comment, pinned or not, takes
// the drop's next number; a reply has none; each drop counts from 1; a number finds its comment.
func testCommentNumbers(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	owner := user("numbers@example.com")
	require.NoError(t, s.Users().Create(ctx, owner))
	d := newDrop(owner.ID, "numbers")
	require.NoError(t, s.Drops().Create(ctx, d))
	other := newDrop(owner.ID, "numbers-other")
	require.NoError(t, s.Drops().Create(ctx, other))
	anchor := json.RawMessage(`{"path":"/","selector":"#march","tag":"p","text":"March","box":{"x":0.1,"y":20,"w":0.5,"h":18},"width":1280}`)
	add := func(drop *store.Drop, c *store.Comment) *store.Comment {
		t.Helper()
		c.ID, c.DropID, c.UserID, c.CreatedAt, c.Body = newID(), drop.ID, owner.ID, T, "x"
		require.NoError(t, s.Social().AddComment(ctx, c))
		g, err := s.Social().GetComment(ctx, c.ID)
		require.NoError(t, err)
		return g
	}
	first := add(d, &store.Comment{})
	second := add(d, &store.Comment{Anchor: anchor})
	third := add(d, &store.Comment{})
	reply := add(d, &store.Comment{ParentID: &first.ID})
	require.Equal(t, 1, *first.Number)
	require.Equal(t, 2, *second.Number, "a pinned comment is numbered in the same sequence")
	require.Equal(t, 3, *third.Number)
	require.Nil(t, reply.Number, "a reply has no number")
	require.Equal(t, 1, *add(other, &store.Comment{}).Number, "each drop counts from 1")

	got, err := s.Social().GetCommentByNumber(ctx, d.ID, 2)
	require.NoError(t, err)
	require.Equal(t, second.ID, got.ID)
	_, err = s.Social().GetCommentByNumber(ctx, d.ID, 9)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = s.Social().GetCommentByNumber(ctx, other.ID, 2)
	require.ErrorIs(t, err, store.ErrNotFound, "another drop's numbers are its own")
}

// testCommentNumbersConcurrent: comments written at the same moment on one drop take distinct numbers.
func testCommentNumbersConcurrent(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	owner := user("numbers-race@example.com")
	require.NoError(t, s.Users().Create(ctx, owner))
	d := newDrop(owner.ID, "numbers-race")
	require.NoError(t, s.Drops().Create(ctx, d))
	var wg sync.WaitGroup
	errs := make([]error, 20)
	ids := make([]string, 20)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ids[i] = newID()
			errs[i] = s.Social().AddComment(ctx, &store.Comment{ID: ids[i], DropID: d.ID, UserID: owner.ID, Body: "x", CreatedAt: T})
		}()
	}
	wg.Wait()
	seen := map[int]bool{}
	for i, id := range ids {
		require.NoError(t, errs[i])
		g, err := s.Social().GetComment(ctx, id)
		require.NoError(t, err)
		require.False(t, seen[*g.Number], "number %d handed out twice", *g.Number)
		seen[*g.Number] = true
	}
	for n := 1; n <= 20; n++ {
		require.True(t, seen[n], "number %d missing", n)
	}
}

// testChangeRequests pins design 2026-10-24 section 15: a comment is a change request or not from the
// moment it is written; only a change request is resolved, and only open change requests count as
// unresolved, in the list filter and in the drop's summary.
func testChangeRequests(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	owner := user("cr@example.com")
	require.NoError(t, s.Users().Create(ctx, owner))
	d := newDrop(owner.ID, "change-requests")
	require.NoError(t, s.Drops().Create(ctx, d))
	add := func(c *store.Comment) string {
		t.Helper()
		c.ID, c.DropID, c.UserID, c.CreatedAt = newID(), d.ID, owner.ID, T
		if c.Body == "" {
			c.Body = "x"
		}
		require.NoError(t, s.Social().AddComment(ctx, c))
		return c.ID
	}
	fix := add(&store.Comment{Body: "make it blue", ChangeRequest: true})
	praise := add(&store.Comment{Body: "nice"})
	done := add(&store.Comment{Body: "fix the title", ChangeRequest: true})

	got, err := s.Social().GetComment(ctx, fix)
	require.NoError(t, err)
	require.True(t, got.ChangeRequest)
	got, err = s.Social().GetComment(ctx, praise)
	require.NoError(t, err)
	require.False(t, got.ChangeRequest)

	err = s.Social().AddComment(ctx, &store.Comment{ID: newID(), DropID: d.ID, UserID: owner.ID, Body: "r", CreatedAt: T, ParentID: &fix, ChangeRequest: true})
	require.ErrorIs(t, err, store.ErrIsReply, "a reply is never a change request")

	_, err = s.Social().Resolve(ctx, praise, owner.ID, nil, T)
	require.ErrorIs(t, err, store.ErrNotChangeRequest, "a comment is not resolved")
	changed, err := s.Social().Resolve(ctx, done, owner.ID, nil, T)
	require.NoError(t, err)
	require.True(t, changed)

	page, err := s.Social().ListComments(ctx, d.ID, store.ListOptions{OpenChangeRequests: true})
	require.NoError(t, err)
	var ids []string
	for _, th := range page.Items {
		ids = append(ids, th.ID)
	}
	require.Equal(t, []string{fix}, ids, "only the open change request is unresolved")

	sum, err := s.Social().Summaries(ctx, []string{d.ID}, owner.ID)
	require.NoError(t, err)
	require.Equal(t, 3, sum[d.ID].Comments)
	require.Equal(t, 1, sum[d.ID].OpenChangeRequests)
}

// testKnownGroupsIsDistinctAndSorted: the team picker offers every group a sign-in has stored, once.
func testKnownGroupsIsDistinctAndSorted(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	empty, err := s.Users().KnownGroups(ctx)
	require.NoError(t, err)
	require.NotNil(t, empty, "an empty list, so an answer reads [] rather than null")
	require.Empty(t, empty)
	a := user("a@example.com")
	a.Groups = []string{"b", "a"}
	b := user("b@example.com")
	b.Groups = []string{"a", "c"}
	none := user("c@example.com")
	for _, u := range []*store.User{a, b, none} {
		require.NoError(t, s.Users().Create(ctx, u))
	}
	got, err := s.Users().KnownGroups(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{"a", "b", "c"}, got)

	stored, err := s.Users().Get(ctx, none.ID)
	require.NoError(t, err)
	require.NotNil(t, stored.Groups, "no groups reads as an empty list, never nil")
	require.Empty(t, stored.Groups)

	a.Groups = []string{"z"}
	require.NoError(t, s.Users().UpdateProfile(ctx, a))
	got, err = s.Users().KnownGroups(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{"a", "c", "z"}, got, "UpdateProfile replaces a member's groups")
}

// testCommentReactions pins the reactions on comments and replies (design 2026-11-09): one row per
// comment, person and emoji, idempotent both ways, read for many comments in one call, and gone with
// the comment or the drop.
func testCommentReactions(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	owner, a, b := user("ro@example.com"), user("ra@example.com"), user("rb@example.com")
	for _, u := range []*store.User{owner, a, b} {
		require.NoError(t, s.Users().Create(ctx, u))
	}
	d := newDrop(owner.ID, "reactions")
	require.NoError(t, s.Drops().Create(ctx, d))
	c1, r1, c2 := newID(), newID(), newID()
	require.NoError(t, s.Social().AddComment(ctx, &store.Comment{ID: c1, DropID: d.ID, UserID: a.ID, Body: "make it blue", CreatedAt: T}))
	require.NoError(t, s.Social().AddComment(ctx, &store.Comment{ID: r1, DropID: d.ID, UserID: b.ID, Body: "agreed", CreatedAt: T.Add(time.Minute), ParentID: &c1}))
	require.NoError(t, s.Social().AddComment(ctx, &store.Comment{ID: c2, DropID: d.ID, UserID: b.ID, Body: "nice", CreatedAt: T.Add(2 * time.Minute)}))

	list := func(ids ...string) []store.Reaction {
		t.Helper()
		got, err := s.Social().ListReactions(ctx, ids)
		require.NoError(t, err)
		require.NotNil(t, got, "an empty answer is an empty slice")
		return got
	}

	require.NoError(t, s.Social().React(ctx, c1, a.ID, "thumbsup", T))
	require.NoError(t, s.Social().React(ctx, c1, a.ID, "thumbsup", T.Add(time.Hour)), "a second reaction is not an error")
	require.Len(t, list(c1), 1, "and leaves one row")
	require.True(t, list(c1)[0].At.Equal(T), "the first time is kept")

	require.NoError(t, s.Social().React(ctx, c1, b.ID, "thumbsup", T.Add(time.Minute)))
	require.NoError(t, s.Social().React(ctx, c1, b.ID, "heart", T.Add(2*time.Minute)))
	require.NoError(t, s.Social().React(ctx, r1, owner.ID, "eyes", T.Add(3*time.Minute)))
	require.Equal(t, []store.Reaction{
		{CommentID: c1, UserID: b.ID, Emoji: "heart", At: T.Add(2 * time.Minute)},
		{CommentID: c1, UserID: a.ID, Emoji: "thumbsup", At: T},
		{CommentID: c1, UserID: b.ID, Emoji: "thumbsup", At: T.Add(time.Minute)},
		{CommentID: r1, UserID: owner.ID, Emoji: "eyes", At: T.Add(3 * time.Minute)},
	}, normalised(list(c1, r1)), "ordered by comment, emoji, time")
	require.Empty(t, list(c2))
	require.Empty(t, list())
	got, err := s.Social().ListReactions(ctx, nil)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Empty(t, got)

	require.NoError(t, s.Social().Unreact(ctx, c1, b.ID, "heart"))
	require.NoError(t, s.Social().Unreact(ctx, c1, b.ID, "heart"), "taking back nothing is not an error")
	require.Len(t, list(c1), 2)

	// A comment that is gone (deleted while the request was on its way) is not found, not a driver error.
	require.ErrorIs(t, s.Social().React(ctx, newID(), a.ID, "heart", T), store.ErrNotFound)

	// Deleting the parent takes its reactions and its reply's.
	require.NoError(t, s.Social().DeleteComment(ctx, c1))
	require.Empty(t, list(c1, r1))

	require.NoError(t, s.Social().React(ctx, c2, a.ID, "rocket", T))
	require.NoError(t, s.Social().DeleteByDrop(ctx, d.ID))
	require.Empty(t, list(c2), "deleting the drop's comments takes their reactions")
}

// normalised puts every time in UTC, so reactions read back from the database compare with the ones
// written.
func normalised(rs []store.Reaction) []store.Reaction {
	out := make([]store.Reaction, len(rs))
	for i, r := range rs {
		r.At = r.At.UTC()
		out[i] = r
	}
	return out
}

// testUsersGetMany pins the batched read the comment answers use to name everyone on a page at once:
// the rows found, by id, and nothing for an id with no row.
func testUsersGetMany(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	a, b := user("gm-a@example.com"), user("gm-b@example.com")
	require.NoError(t, s.Users().Create(ctx, a))
	require.NoError(t, s.Users().Create(ctx, b))
	got, err := s.Users().GetMany(ctx, []string{a.ID, b.ID, "missing", a.ID})
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, "gm-a@example.com", got[a.ID].Email)
	require.Equal(t, "gm-b@example.com", got[b.ID].Email)
	got, err = s.Users().GetMany(ctx, nil)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Empty(t, got)
}

// testDeployRoot: a version's root is the published version under it, followed through base; it
// changes when a draft under it is published, and outlives the purge of the versions in between
// (design 2026-11-11 section 6.2).
func testDeployRoot(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("root@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	dr := newDrop(u.ID, "root")
	require.NoError(t, s.Drops().Create(ctx, dr))
	mk := func(status store.DeployStatus, base *store.Deploy) *store.Deploy {
		t.Helper()
		d := deploy(dr.ID, u.ID)
		if base != nil {
			d.BaseID = &base.ID
		}
		require.NoError(t, s.Deploys().Create(ctx, d))
		fin := T.Add(time.Minute)
		d.Status, d.FinishedAt, d.LeaseUntil = status, &fin, nil
		require.NoError(t, s.Deploys().Update(ctx, d))
		return d
	}
	root := func(d *store.Deploy) string {
		t.Helper()
		r, err := s.Deploys().Root(ctx, d.ID)
		require.NoError(t, err)
		if r == nil {
			return ""
		}
		return r.ID
	}
	first := mk(store.DeployReady, nil)
	sup := mk(store.DeploySuperseded, nil)
	live := mk(store.DeployLive, nil)
	d1 := mk(store.DeployReady, live)
	d2 := mk(store.DeployReady, d1)
	d3 := mk(store.DeployReady, sup)

	got, err := s.Deploys().Get(ctx, d1.ID)
	require.NoError(t, err)
	require.Equal(t, live.ID, *got.BaseID, "base is stored")
	require.Equal(t, live.ID, root(live), "a published version is its own root")
	require.Equal(t, sup.ID, root(sup))
	require.Equal(t, live.ID, root(d1))
	require.Equal(t, live.ID, root(d2), "followed through a draft")
	require.Equal(t, sup.ID, root(d3))
	require.Equal(t, "", root(first), "a first draft with no base has no root")

	// d1 goes live: d2 now sits directly on the live version.
	d1.Status, live.Status = store.DeployLive, store.DeploySuperseded
	require.NoError(t, s.Deploys().Update(ctx, live))
	require.NoError(t, s.Deploys().Update(ctx, d1))
	require.Equal(t, d1.ID, root(d2))

	// Rows outlive their files: a purged version in between still links.
	now := T.Add(time.Hour)
	d1.PurgedAt = &now
	require.NoError(t, s.Deploys().Update(ctx, d1))
	require.Equal(t, d1.ID, root(d2))

	// held_by round-trips through Update.
	d3.HeldBy = &d1.ID
	require.NoError(t, s.Deploys().Update(ctx, d3))
	got, err = s.Deploys().Get(ctx, d3.ID)
	require.NoError(t, err)
	require.Equal(t, d1.ID, *got.HeldBy)
}

// testDeployPlanned pins the planned status (design 2026-11-11 section 6.3): a plan has no number
// until it is committed, holds no pending slot, is not a version in the drop's list, and a plan
// abandoned in between leaves no gap in the numbers.
func testDeployPlanned(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("dp@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	d := newDrop(u.ID, "dplan")
	require.NoError(t, s.Drops().Create(ctx, d))

	planned := func() *store.Deploy {
		p := deploy(d.ID, u.ID)
		p.Status, p.LeaseUntil, p.PublishWanted, p.Plan = store.DeployPlanned, nil, true, []byte(`{"files":{}}`)
		require.NoError(t, s.Deploys().Create(ctx, p))
		require.Equal(t, 0, p.Version, "a planned row has no number")
		return p
	}
	a, b := planned(), planned()
	pending := deploy(d.ID, u.ID)
	require.NoError(t, s.Deploys().Create(ctx, pending), "two plans hold no pending slot")
	require.Equal(t, 1, pending.Version)

	got, err := s.Deploys().Get(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, store.DeployPlanned, got.Status)
	require.True(t, got.PublishWanted)
	require.JSONEq(t, `{"files":{}}`, string(got.Plan))

	list, err := s.Deploys().ListByDrop(ctx, d.ID)
	require.NoError(t, err)
	require.Len(t, list, 1, "a plan is not a version yet")
	require.Equal(t, pending.ID, list[0].ID)

	// b is abandoned; a is committed after it. The number a takes is the next one, with no gap.
	fin := T.Add(time.Minute)
	b.Status, b.FinishedAt = store.DeployFailed, &fin
	require.NoError(t, s.Deploys().Update(ctx, b))
	n, err := s.Deploys().AssignVersion(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, 2, n)
	n, err = s.Deploys().AssignVersion(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, 2, n, "assigning again keeps the number")
	next := deploy(d.ID, u.ID)
	pending.Status, pending.FinishedAt, pending.LeaseUntil = store.DeployReady, &fin, nil
	require.NoError(t, s.Deploys().Update(ctx, pending))
	require.NoError(t, s.Deploys().Create(ctx, next))
	require.Equal(t, 3, next.Version)
	_, err = s.Deploys().AssignVersion(ctx, "nope")
	require.ErrorIs(t, err, store.ErrNotFound)
}

// testBrowserLinks is a browser link's whole life: opened once, never twice, never late, gone with its
// drop or with the credential that asked for it, and swept.
func testBrowserLinks(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	u := user("linker@example.com")
	require.NoError(t, s.Users().Create(ctx, u))
	d := newDrop(u.ID, "lunch-vote")
	require.NoError(t, s.Drops().Create(ctx, d))
	link := func(hash string, expires time.Time) *store.BrowserLink {
		return &store.BrowserLink{ID: newID(), UserID: u.ID, CodeHash: hash, DropID: d.ID, Path: "/", ExpiresAt: expires, CreatedAt: T}
	}
	v := 4
	first := link("hash-first", T.Add(time.Hour))
	first.Version, first.Path = &v, "/about?x=1#h"
	require.NoError(t, s.BrowserLinks().Create(ctx, first))
	require.ErrorIs(t, s.BrowserLinks().Create(ctx, link("hash-first", T.Add(time.Hour))), store.ErrConflict, "the hash is unique")

	got, err := s.BrowserLinks().Redeem(ctx, "hash-first", T.Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, first.ID, got.ID)
	require.Equal(t, u.ID, got.UserID)
	require.Equal(t, d.ID, got.DropID)
	require.Equal(t, &v, got.Version)
	require.Equal(t, "/about?x=1#h", got.Path)
	require.Nil(t, got.TokenID)
	require.Nil(t, got.GrantID)
	require.Equal(t, T.Add(time.Hour), got.ExpiresAt)
	require.NotNil(t, got.UsedAt)
	_, err = s.BrowserLinks().Redeem(ctx, "hash-first", T.Add(2*time.Minute))
	require.ErrorIs(t, err, store.ErrNotFound, "a spent link is gone")

	late := link("hash-late", T.Add(time.Hour))
	require.NoError(t, s.BrowserLinks().Create(ctx, late))
	_, err = s.BrowserLinks().Redeem(ctx, "hash-late", T.Add(time.Hour))
	require.ErrorIs(t, err, store.ErrNotFound, "a link stops working the moment it expires")
	_, err = s.BrowserLinks().Redeem(ctx, "nope", T)
	require.ErrorIs(t, err, store.ErrNotFound)

	// Twenty requests presenting one link at once: exactly one gets it.
	race := link("hash-race", T.Add(time.Hour))
	require.NoError(t, s.BrowserLinks().Create(ctx, race))
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.BrowserLinks().Redeem(ctx, "hash-race", T.Add(time.Minute)); err == nil {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	require.EqualValues(t, 1, wins.Load())

	// A link asked for with a personal token goes when the token goes.
	pat := token(u.ID, "ci", "pppppppp0000")
	require.NoError(t, s.Tokens().Create(ctx, pat))
	byToken := link("hash-token", T.Add(time.Hour))
	byToken.TokenID = &pat.ID
	require.NoError(t, s.BrowserLinks().Create(ctx, byToken))
	require.NoError(t, s.Tokens().Delete(ctx, pat.ID, u.ID))
	_, err = s.BrowserLinks().Redeem(ctx, "hash-token", T.Add(time.Minute))
	require.ErrorIs(t, err, store.ErrNotFound, "revoking the token kills its unopened links")

	// A link is asked for by a personal token or by a sign-in, never by both.
	gBoth := oauthGrant(u.ID, "rrrrrrrr-both")
	require.NoError(t, s.OAuthGrants().Create(ctx, gBoth, accessToken(u.ID, "aaaaaaaa-both", T)))
	both := link("hash-both", T.Add(time.Hour))
	pat2 := token(u.ID, "ci-both", "pppppppp0009")
	require.NoError(t, s.Tokens().Create(ctx, pat2))
	both.TokenID, both.GrantID = &pat2.ID, &gBoth.ID
	require.Error(t, s.BrowserLinks().Create(ctx, both), "a link records one credential")

	// A link asked for over OAuth is tied to the sign-in, so a refresh that replaces the access token
	// keeps it, and ending the sign-in kills it.
	g := oauthGrant(u.ID, "rrrrrrrr0001")
	require.NoError(t, s.OAuthGrants().Create(ctx, g, accessToken(u.ID, "aaaaaaaa0001", T)))
	byGrant := link("hash-grant", T.Add(time.Hour))
	byGrant.GrantID = &g.ID
	require.NoError(t, s.BrowserLinks().Create(ctx, byGrant))
	// The refresh a client makes: the refresh token rotates, the access token is replaced, and the
	// first one is cut short.
	require.NoError(t, s.OAuthGrants().Rotate(ctx, store.OAuthRotation{ID: g.ID, Expect: "rrrrrrrr0001", NewHash: "rrrrrrrr0002",
		NewSealed: "sealed-rrrrrrrr0002", IdleExpiresAt: T.Add(30 * 24 * time.Hour), Now: T.Add(time.Minute), SupersedeAt: T.Add(time.Minute),
		Next: accessToken(u.ID, "aaaaaaaa0002", T.Add(time.Minute))}))
	got, err = s.BrowserLinks().Redeem(ctx, "hash-grant", T.Add(2*time.Minute))
	require.NoError(t, err, "a refreshed sign-in keeps its links")
	require.Equal(t, &g.ID, got.GrantID)
	byGrant2 := link("hash-grant-2", T.Add(time.Hour))
	byGrant2.GrantID = &g.ID
	require.NoError(t, s.BrowserLinks().Create(ctx, byGrant2))
	require.NoError(t, s.OAuthGrants().Delete(ctx, g.ID))
	_, err = s.BrowserLinks().Redeem(ctx, "hash-grant-2", T.Add(time.Minute))
	require.ErrorIs(t, err, store.ErrNotFound, "ending the sign-in kills its unopened links")

	// A credential that has expired is as dead as a revoked one, though nothing has deleted it yet: a
	// personal token past its expiry, an OAuth sign-in past its idle or its absolute expiry.
	short := token(u.ID, "short", "pppppppp0001")
	short.ExpiresAt = T.Add(5 * time.Minute)
	require.NoError(t, s.Tokens().Create(ctx, short))
	byShort := link("hash-short", T.Add(time.Hour))
	byShort.TokenID = &short.ID
	require.NoError(t, s.BrowserLinks().Create(ctx, byShort))
	_, err = s.BrowserLinks().Redeem(ctx, "hash-short", T.Add(5*time.Minute))
	require.ErrorIs(t, err, store.ErrNotFound, "a link dies with the token's expiry")
	for name, edit := range map[string]func(g *store.OAuthGrant){
		"idle":     func(g *store.OAuthGrant) { g.IdleExpiresAt = T.Add(5 * time.Minute) },
		"absolute": func(g *store.OAuthGrant) { g.ExpiresAt = T.Add(5 * time.Minute) },
	} {
		g := oauthGrant(u.ID, "rrrrrrrr-"+name)
		edit(g)
		require.NoError(t, s.OAuthGrants().Create(ctx, g, accessToken(u.ID, "aaaaaaaa-"+name, T)))
		l := link("hash-grant-"+name, T.Add(time.Hour))
		l.GrantID = &g.ID
		require.NoError(t, s.BrowserLinks().Create(ctx, l))
		_, err = s.BrowserLinks().Redeem(ctx, "hash-grant-"+name, T.Add(5*time.Minute))
		require.ErrorIs(t, err, store.ErrNotFound, "a link dies with the sign-in's %s expiry", name)
	}

	// The sweep removes expired links only, spent or not, and honours its limit.
	unused := link("hash-unused", T.Add(2*time.Hour))
	require.NoError(t, s.BrowserLinks().Create(ctx, unused))
	n, err := s.BrowserLinks().DeleteExpired(ctx, T.Add(90*time.Minute), 0)
	require.NoError(t, err)
	require.Zero(t, n, "a limit of zero does nothing")
	n, err = s.BrowserLinks().DeleteExpired(ctx, T.Add(90*time.Minute), 2)
	require.NoError(t, err)
	require.Equal(t, 2, n, "the limit bounds one sweep")
	n, err = s.BrowserLinks().DeleteExpired(ctx, T.Add(90*time.Minute), 10)
	require.NoError(t, err)
	require.Equal(t, 4, n, "first, late, race and the three refused for an expired credential had expired; ending the sign-in took both of its links")
	_, err = s.BrowserLinks().Redeem(ctx, "hash-unused", T.Add(time.Minute))
	require.NoError(t, err, "an unexpired link survives the sweep")

	// A link goes with its drop.
	gone := link("hash-gone", T.Add(time.Hour))
	require.NoError(t, s.BrowserLinks().Create(ctx, gone))
	require.NoError(t, s.Drops().HardDelete(ctx, d.ID))
	_, err = s.BrowserLinks().Redeem(ctx, "hash-gone", T.Add(time.Minute))
	require.ErrorIs(t, err, store.ErrNotFound, "deleting the drop deletes its links")
}
