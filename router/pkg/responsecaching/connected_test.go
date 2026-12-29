package responsecaching

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/caching"
)

func TestWhenConnected(t *testing.T) {
	t.Parallel()

	inner := &fakeStore{found: map[string]caching.Item{"key": {}}, removed: 1}
	conn := &fakeConnection{}
	store := WhenConnected(inner, conn)

	_, err := store.GetMany(t.Context(), []string{"key"})
	require.ErrorIs(t, err, ErrNotConnected)
	require.ErrorIs(t, store.SetMany(t.Context(), []caching.Item{{}}), ErrNotConnected)
	_, err = store.InvalidateByTags(t.Context(), []string{"tag"})
	require.ErrorIs(t, err, ErrNotConnected)
	require.Equal(t, "not_connected", errorType(err))

	conn.connected = true
	found, err := store.GetMany(t.Context(), []string{"key"})
	require.NoError(t, err)
	require.Len(t, found, 1)
	removed, err := store.InvalidateByTags(t.Context(), []string{"tag"})
	require.NoError(t, err)
	require.Equal(t, 1, removed)

	require.NoError(t, store.Close())
	require.True(t, inner.closed)
	require.True(t, conn.stopped)
}

type fakeConnection struct{ connected, stopped bool }

func (f *fakeConnection) IsConnected() bool { return f.connected }
func (f *fakeConnection) Stop()             { f.stopped = true }
