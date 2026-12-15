//go:build !race

package resolve

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// The race detector deliberately discards some sync.Pool entries.
func TestScatterRecyclesPreparation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	scope := &parallelScope{ctx: ctx, cancel: cancel}
	done := make(chan error, 1)
	l := parallelLoader(ctx)
	nodes := []*FetchTreeNode{{Kind: FetchTreeNodeKindSingle}}
	item := Single(nil).Item
	require.Zero(t, testing.AllocsPerRun(100, func() {
		l.startParallel(nodes, scope, done)
		<-done
	}))
	require.Zero(t, testing.AllocsPerRun(100, func() {
		prepared := parallelFetchPool.Get().(*preparedFetch)
		prepared.item = item
		prepared.skipLoad = true
		prepared.res.fetchSkipped = true
		l.resolveParallelBranch(nodes[0], prepared, scope, done)
		<-done
	}))
}
