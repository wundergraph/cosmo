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
	done := make(chan *parallelTask, 1)
	l := parallelLoader(ctx)
	nodes := []*FetchTreeNode{{Kind: FetchTreeNodeKindSingle}}

	require.Zero(t, testing.AllocsPerRun(100, func() {
		l.startParallel(nodes, scope, done)
		if err := (<-done).release(); err != nil {
			t.Fatal(err)
		}
	}))
	item := Single(nil).Item
	require.Zero(t, testing.AllocsPerRun(100, func() {
		task := acquireParallelTask()
		task.loader, task.node, task.scope, task.done = l, nodes[0], scope, done
		task.prepared.item = item
		task.prepared.skipLoad = true
		task.prepared.res.fetchSkipped = true
		task.run()
		if err := (<-done).release(); err != nil {
			t.Fatal(err)
		}
	}))
	// Start a worker with no fetch input or response allocations.
	nodes[0] = Sequence()
	require.Zero(t, testing.AllocsPerRun(100, func() {
		l.startParallel(nodes, scope, done)
		if err := (<-done).release(); err != nil {
			t.Fatal(err)
		}
	}))
}
