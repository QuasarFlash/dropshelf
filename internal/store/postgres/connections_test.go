package postgres

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/store"
)

func newConnection(sourceID, userID string) *store.Connection {
	return &store.Connection{SourceID: sourceID, UserID: userID, SecretSealed: []byte("sealed-token"), State: store.ConnConnected,
		ConnectedAt: T, LastUsedAt: T}
}

func memberRef(userID string) []store.GrantRef {
	return []store.GrantRef{{Kind: store.GrantMember, Value: userID}}
}

// deployWithCall stores a ready deploy of f.drop carrying one tool call bound to a member.
func (f *connectorFixture) deployWithCall(t *testing.T, name, hash, userID string) *store.Deploy {
	t.Helper()
	ctx := context.Background()
	dep := &store.Deploy{ID: newID(), DropID: f.drop.ID, Status: store.DeployReady, Source: "api", CreatedBy: f.owner.ID, CreatedAt: T}
	require.NoError(t, f.s.Deploys().Create(ctx, dep))
	require.NoError(t, f.s.Connectors().PutDeployQueries(ctx, dep.ID, []store.DropQuery{{
		DeployID: dep.ID, Name: name, SourceID: f.src.ID, Tool: "sales_by_day", Args: json.RawMessage(`{"day":"{{day}}"}`), SQLHash: hash,
		Params: json.RawMessage(`[{"name":"day","type":"date"}]`), BoundTo: memberRef(userID)}}))
	_, err := f.s.Connectors().EnsureApproval(ctx, &store.QueryApproval{DropID: f.drop.ID, SourceID: f.src.ID, SQLHash: hash,
		State: store.QueryApproved, DecidedAt: T, FirstName: name})
	require.NoError(t, err)
	return dep
}

func testConnectionRoundTrip(t *testing.T, open Opener) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	c := f.s.Connectors()

	_, err := c.GetConnection(ctx, f.src.ID, f.owner.ID)
	require.ErrorIs(t, err, store.ErrNotFound)

	exp := T.Add(time.Hour)
	conn := newConnection(f.src.ID, f.owner.ID)
	conn.ExpiresAt = &exp
	require.NoError(t, c.PutConnection(ctx, conn))
	got, err := c.GetConnection(ctx, f.src.ID, f.owner.ID)
	require.NoError(t, err)
	require.Equal(t, []byte("sealed-token"), got.SecretSealed)
	require.Equal(t, store.ConnConnected, got.State)
	require.True(t, got.ExpiresAt.Equal(exp))
	require.True(t, got.ConnectedAt.Equal(T))

	conn.SecretSealed, conn.ExpiresAt = []byte("rotated"), nil
	require.NoError(t, c.PutConnection(ctx, conn), "a second put replaces the first")
	got, err = c.GetConnection(ctx, f.src.ID, f.owner.ID)
	require.NoError(t, err)
	require.Equal(t, []byte("rotated"), got.SecretSealed)
	require.Nil(t, got.ExpiresAt)

	require.NoError(t, c.SetConnectionState(ctx, f.src.ID, f.owner.ID, store.ConnNeedsReauth, "the server refused the token"))
	got, err = c.GetConnection(ctx, f.src.ID, f.owner.ID)
	require.NoError(t, err)
	require.Equal(t, store.ConnNeedsReauth, got.State)
	require.Equal(t, "the server refused the token", got.LastError)
	require.ErrorIs(t, c.SetConnectionState(ctx, f.src.ID, "nobody", store.ConnConnected, ""), store.ErrNotFound)

	require.NoError(t, c.TouchConnection(ctx, f.src.ID, f.owner.ID, T.Add(2*time.Hour)))
	got, err = c.GetConnection(ctx, f.src.ID, f.owner.ID)
	require.NoError(t, err)
	require.True(t, got.LastUsedAt.Equal(T.Add(2*time.Hour)))

	mine, err := c.ConnectionsByUser(ctx, f.owner.ID)
	require.NoError(t, err)
	require.Len(t, mine, 1)
	n, err := c.CountConnections(ctx, f.src.ID)
	require.NoError(t, err)
	require.Equal(t, 1, n)

	require.NoError(t, c.DeleteConnection(ctx, f.src.ID, f.owner.ID))
	_, err = c.GetConnection(ctx, f.src.ID, f.owner.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	require.ErrorIs(t, c.DeleteConnection(ctx, f.src.ID, f.owner.ID), store.ErrNotFound)
}

func testConnectionCascadesWithSource(t *testing.T, open Opener) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	c := f.s.Connectors()
	require.NoError(t, c.PutConnection(ctx, newConnection(f.src.ID, f.owner.ID)))
	require.NoError(t, c.DeleteSource(ctx, f.src.ID))
	mine, err := c.ConnectionsByUser(ctx, f.owner.ID)
	require.NoError(t, err)
	require.Empty(t, mine, "a deleted source takes its connections with it")
}

func testLockConnectionBlocksSecondTx(t *testing.T, open Opener) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	require.NoError(t, f.s.Connectors().PutConnection(ctx, newConnection(f.src.ID, f.owner.ID)))

	held, release, second := make(chan struct{}), make(chan struct{}), make(chan []byte, 1)
	// A failure below must still let the first transaction end, or the store never closes.
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	go func() {
		_ = f.s.Tx(ctx, func(tx store.Store) error {
			conn, err := tx.Connectors().LockConnection(ctx, f.src.ID, f.owner.ID)
			if err != nil {
				return err
			}
			close(held)
			<-release
			conn.SecretSealed = []byte("refreshed")
			return tx.Connectors().PutConnection(ctx, conn)
		})
	}()
	<-held
	go func() {
		_ = f.s.Tx(ctx, func(tx store.Store) error {
			conn, err := tx.Connectors().LockConnection(ctx, f.src.ID, f.owner.ID)
			if err != nil {
				return err
			}
			second <- conn.SecretSealed
			return nil
		})
	}()
	select {
	case <-second:
		t.Fatal("a second transaction locked the connection while the first held it")
	case <-time.After(200 * time.Millisecond):
	}
	letGo()
	select {
	case got := <-second:
		require.Equal(t, []byte("refreshed"), got, "the waiter reads what the first transaction stored")
	case <-time.After(5 * time.Second):
		t.Fatal("the second transaction never got the lock")
	}

	_, err := f.s.Connectors().LockConnection(ctx, f.src.ID, "nobody")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func testConsentsMissing(t *testing.T, open Opener) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	c := f.s.Connectors()
	a, b, x := store.ConsentKey{SourceID: f.src.ID, SQLHash: "h1"}, store.ConsentKey{SourceID: f.src.ID, SQLHash: "h2"},
		store.ConsentKey{SourceID: f.src.ID, SQLHash: "h3"}
	require.NoError(t, c.PutConsents(ctx, f.drop.ID, f.owner.ID, []store.ConsentKey{a, b}, T))
	require.NoError(t, c.PutConsents(ctx, f.drop.ID, f.owner.ID, []store.ConsentKey{a}, T.Add(time.Hour)), "confirming again is not an error")

	missing, err := c.MissingConsents(ctx, f.drop.ID, f.owner.ID, []store.ConsentKey{a, b, x})
	require.NoError(t, err)
	require.Equal(t, []store.ConsentKey{x}, missing)

	other := user("other@example.com")
	require.NoError(t, f.s.Users().Create(ctx, other))
	missing, err = c.MissingConsents(ctx, f.drop.ID, other.ID, []store.ConsentKey{a})
	require.NoError(t, err)
	require.Equal(t, []store.ConsentKey{a}, missing, "one member's consent is not another's")

	missing, err = c.MissingConsents(ctx, f.drop.ID, f.owner.ID, nil)
	require.NoError(t, err)
	require.Empty(t, missing)
}

func testQueryConsentsNewestFirst(t *testing.T, open Opener) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	c := f.s.Connectors()
	other := user("other@example.com")
	require.NoError(t, f.s.Users().Create(ctx, other))
	got, err := c.QueryConsents(ctx, f.drop.ID)
	require.NoError(t, err)
	require.Empty(t, got)

	a := store.ConsentKey{SourceID: f.src.ID, SQLHash: "h1"}
	require.NoError(t, c.PutConsents(ctx, f.drop.ID, f.owner.ID, []store.ConsentKey{a}, T))
	require.NoError(t, c.PutConsents(ctx, f.drop.ID, other.ID, []store.ConsentKey{a}, T.Add(time.Hour)))
	got, err = c.QueryConsents(ctx, f.drop.ID)
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, other.ID, got[0].UserID, "the newest confirmation comes first")
	require.Equal(t, store.Consent{DropID: f.drop.ID, SourceID: f.src.ID, SQLHash: "h1", UserID: f.owner.ID}, store.Consent{DropID: got[1].DropID,
		SourceID: got[1].SourceID, SQLHash: got[1].SQLHash, UserID: got[1].UserID})
	require.True(t, got[1].ConfirmedAt.Equal(T))
}

func testDeleteDropConsents(t *testing.T, open Opener) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	c := f.s.Connectors()
	other := user("other@example.com")
	require.NoError(t, f.s.Users().Create(ctx, other))
	a := store.ConsentKey{SourceID: f.src.ID, SQLHash: "h1"}
	require.NoError(t, c.PutConsents(ctx, f.drop.ID, f.owner.ID, []store.ConsentKey{a}, T))
	require.NoError(t, c.PutConsents(ctx, f.drop.ID, other.ID, []store.ConsentKey{a}, T))

	require.NoError(t, c.DeleteDropConsents(ctx, f.drop.ID, f.owner.ID))
	got, err := c.QueryConsents(ctx, f.drop.ID)
	require.NoError(t, err)
	require.Len(t, got, 1, "only that member's confirmations go")
	require.Equal(t, other.ID, got[0].UserID)

	require.NoError(t, c.DeleteDropConsents(ctx, f.drop.ID, ""))
	got, err = c.QueryConsents(ctx, f.drop.ID)
	require.NoError(t, err)
	require.Empty(t, got, "an empty member id forgets every member's")
}

func testAccessChoice(t *testing.T, open Opener) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	c := f.s.Connectors()
	got, err := c.AccessChoice(ctx, f.drop.ID, f.owner.ID)
	require.NoError(t, err)
	require.Equal(t, "", got)
	require.NoError(t, c.SetAccessChoice(ctx, f.drop.ID, f.owner.ID, "viewer"))
	require.NoError(t, c.SetAccessChoice(ctx, f.drop.ID, f.owner.ID, "viewer"), "setting it twice is not an error")
	got, err = c.AccessChoice(ctx, f.drop.ID, f.owner.ID)
	require.NoError(t, err)
	require.Equal(t, "viewer", got)
	require.NoError(t, c.SetAccessChoice(ctx, f.drop.ID, f.owner.ID, ""))
	got, err = c.AccessChoice(ctx, f.drop.ID, f.owner.ID)
	require.NoError(t, err)
	require.Equal(t, "", got)
	require.Error(t, c.SetAccessChoice(ctx, f.drop.ID, f.owner.ID, "author"), "only viewer is stored; author is the absence of a row")
}

func testDropQueryToolRow(t *testing.T, open Opener) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	c := f.s.Connectors()
	dep := f.deployWithCall(t, "by_day", "h1", f.owner.ID)
	q, err := c.DeployQuery(ctx, dep.ID, "by_day")
	require.NoError(t, err)
	require.Equal(t, "sales_by_day", q.Tool)
	require.JSONEq(t, `{"day":"{{day}}"}`, string(q.Args))
	require.Equal(t, "", q.SQL)
	require.Equal(t, memberRef(f.owner.ID), q.BoundTo)

	sqlDep := f.deployWithQuery(t, "signups", "h2")
	sq, err := c.DeployQuery(ctx, sqlDep.ID, "signups")
	require.NoError(t, err)
	require.Equal(t, "", sq.Tool)
	require.Empty(t, sq.Args)
	require.NotEmpty(t, sq.SQL)

	both := &store.Deploy{ID: newID(), DropID: f.drop.ID, Status: store.DeployReady, Source: "api", CreatedBy: f.owner.ID, CreatedAt: T}
	require.NoError(t, f.s.Deploys().Create(ctx, both))
	err = c.PutDeployQueries(ctx, both.ID, []store.DropQuery{{DeployID: both.ID, Name: "both", SourceID: f.src.ID, SQL: "SELECT 1",
		Tool: "sales_by_day", Args: json.RawMessage(`{}`), SQLHash: "h3"}})
	require.Error(t, err, "a row is a statement or a call, never both")
	err = c.PutDeployQueries(ctx, both.ID, []store.DropQuery{{DeployID: both.ID, Name: "neither", SourceID: f.src.ID, SQLHash: "h4"}})
	require.Error(t, err, "a row is a statement or a call, never neither")
}

// A row may be a read of one of the drop's own collections, kept as the JSON it was given, in
// place of a statement or a call.
func testDropQueryKeepsItsCollectionRead(t *testing.T, open Opener) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	c := f.s.Connectors()
	dep := &store.Deploy{ID: newID(), DropID: f.drop.ID, Status: store.DeployReady, Source: "api", CreatedBy: f.owner.ID, CreatedAt: T}
	require.NoError(t, f.s.Deploys().Create(ctx, dep))
	docs := json.RawMessage(`{"collection":"votes","groupBy":"place","count":true,"where":[{"field":"year","op":"eq","value":"{{year}}"}]}`)
	require.NoError(t, c.PutDeployQueries(ctx, dep.ID, []store.DropQuery{{DeployID: dep.ID, Name: "totals", SourceID: f.src.ID, Docs: docs, SQLHash: "d1",
		Listed: true, Description: "How many votes each place has."}}))

	one, err := c.DeployQuery(ctx, dep.ID, "totals")
	require.NoError(t, err)
	require.Equal(t, string(docs), string(one.Docs), "byte for byte: the row's hash is made from it")
	require.Empty(t, one.SQL)
	require.Empty(t, one.Tool)
	require.Empty(t, one.Args)
	all, err := c.DeployQueries(ctx, dep.ID)
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.Equal(t, string(docs), string(all[0].Docs))

	// The admins' list reads it from the query's latest version, as it reads a statement.
	_, err = c.EnsureApproval(ctx, &store.QueryApproval{DropID: f.drop.ID, SourceID: f.src.ID, SQLHash: "d1", State: store.QueryApproved, DecidedAt: T, FirstName: "totals"})
	require.NoError(t, err)
	page, err := c.ListApprovals(ctx, store.ApprovalListOptions{Now: T})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, string(docs), string(page.Items[0].Docs))
	require.Empty(t, page.Items[0].SQL)

	// A statement's row has none.
	sqlDep := f.deployWithQuery(t, "signups", "h2")
	sq, err := c.DeployQuery(ctx, sqlDep.ID, "signups")
	require.NoError(t, err)
	require.Nil(t, sq.Docs)

	// A row is one of the three.
	for name, q := range map[string]store.DropQuery{
		"a statement and a read": {SQL: "SELECT 1", Docs: docs},
		"a call and a read":      {Tool: "sales_by_day", Args: json.RawMessage(`{}`), Docs: docs},
	} {
		other := &store.Deploy{ID: newID(), DropID: f.drop.ID, Status: store.DeployReady, Source: "api", CreatedBy: f.owner.ID, CreatedAt: T}
		require.NoError(t, f.s.Deploys().Create(ctx, other))
		q.DeployID, q.Name, q.SourceID, q.SQLHash = other.ID, "q", f.src.ID, "d2"
		err := c.PutDeployQueries(ctx, other.ID, []store.DropQuery{q})
		require.ErrorContains(t, err, "drop_queries_one_kind", name)
	}
}

func testSourceWithoutSecret(t *testing.T, open Opener) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	src := newSource(f.owner.ID, "company-mcp")
	src.Kind, src.Driver, src.SecretSealed, src.Grants = "mcp", "mcp", nil, nil
	require.NoError(t, f.s.Connectors().CreateSource(ctx, src), "a source that keeps no credential has neither secret")
	got, err := f.s.Connectors().GetSource(ctx, src.ID)
	require.NoError(t, err)
	require.Nil(t, got.SecretSealed)
	require.Equal(t, "", got.SecretRef)
}

// A call's args come back as the text that was checked and hashed. A store that rewrites them may
// write a number out in full, and a few bytes of exponent become megabytes on every read.
func testArgsReadBackAsWritten(t *testing.T, open Opener) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	dep := &store.Deploy{ID: newID(), DropID: f.drop.ID, Status: store.DeployReady, Source: "api", CreatedBy: f.owner.ID, CreatedAt: T}
	require.NoError(t, f.s.Deploys().Create(ctx, dep))
	const args = `{"big":1e300,"n":2.50}`
	require.NoError(t, f.s.Connectors().PutDeployQueries(ctx, dep.ID, []store.DropQuery{{DeployID: dep.ID, Name: "q", SourceID: f.src.ID,
		Tool: "t", Args: json.RawMessage(args), SQLHash: "h-args", BoundTo: memberRef(f.owner.ID)}}))
	q, err := f.s.Connectors().DeployQuery(ctx, dep.ID, "q")
	require.NoError(t, err)
	require.Equal(t, args, string(q.Args))
}
