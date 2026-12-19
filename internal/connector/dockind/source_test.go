package dockind_test

import (
	"context"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/connector/dockind"
	"github.com/dropshelf/dropshelf/internal/lifecycletest"
	"github.com/dropshelf/dropshelf/internal/store"
)

var at = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

func TestEnsureCreatesTheSourceOnce(t *testing.T) {
	st := lifecycletest.Postgres(t)
	ctx := context.Background()
	require.NoError(t, dockind.Ensure(ctx, st, at))
	require.NoError(t, dockind.Ensure(ctx, st, at.Add(time.Hour)))

	all, err := st.Connectors().ListSources(ctx)
	require.NoError(t, err)
	require.Len(t, all, 1)
	src := all[0]
	require.Equal(t, connector.DocsSource, src.Name)
	require.Equal(t, dockind.Kind, src.Kind)
	require.Equal(t, dockind.Kind, src.Driver)
	require.JSONEq(t, `{}`, string(src.Config))
	require.Empty(t, src.SecretSealed)
	require.Empty(t, src.SecretRef)
	require.Empty(t, src.Grants)
	require.Zero(t, src.CacheDefault, "an answer is never kept: the documents change as people use the page")
	require.Zero(t, src.CacheMin)
	require.Equal(t, 10*time.Second, src.Timeout)
	require.Equal(t, 1000, src.MaxRows)
	require.EqualValues(t, 1<<20, src.MaxBytes)
	require.Equal(t, 8, src.MaxConcurrent)
	require.True(t, src.CreatedAt.Equal(at), "the second call changed nothing")
	require.True(t, connector.BuiltIn(&src))
}

func TestEnsureLeavesAnAdminsSourceAlone(t *testing.T) {
	st := lifecycletest.Postgres(t)
	ctx := context.Background()
	theirs := &store.ConnectorSource{ID: ulid.Make().String(), Name: connector.DocsSource, Kind: "sql", Driver: "postgres", Config: []byte(`{"host":"db"}`),
		SecretRef: "${DOCS_DB}", CacheDefault: time.Minute, CacheMin: time.Minute, Timeout: time.Second, MaxRows: 5, MaxBytes: 5, MaxConcurrent: 1, CreatedAt: at, UpdatedAt: at}
	require.NoError(t, st.Connectors().CreateSource(ctx, theirs))

	require.ErrorIs(t, dockind.Ensure(ctx, st, at.Add(time.Hour)), dockind.ErrNameTaken)
	got, err := st.Connectors().GetSourceByName(ctx, connector.DocsSource)
	require.NoError(t, err)
	require.Equal(t, "sql", got.Kind)
	require.Equal(t, theirs.ID, got.ID)
	require.JSONEq(t, `{"host":"db"}`, string(got.Config))
	require.Equal(t, "${DOCS_DB}", got.SecretRef)
	require.Equal(t, 5, got.MaxRows)
	require.Equal(t, time.Minute, got.CacheDefault)
	require.True(t, got.UpdatedAt.Equal(at))
	require.False(t, connector.BuiltIn(got))
}

// Zero cache times are the built-in source's alone.
func TestOnlyTheBuiltInSourceKeepsNoAnswer(t *testing.T) {
	st := lifecycletest.Postgres(t)
	err := st.Connectors().CreateSource(context.Background(), &store.ConnectorSource{ID: ulid.Make().String(), Name: "sales", Kind: "sql", Driver: "postgres",
		Config: []byte(`{}`), SecretRef: "${DB}", Timeout: time.Second, MaxRows: 5, MaxBytes: 5, MaxConcurrent: 1, CreatedAt: at, UpdatedAt: at})
	require.ErrorContains(t, err, "connector_sources_cache")
}
