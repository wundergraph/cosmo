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
		l.startParallel(nodes, scope, done, nil)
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
		l.startParallel(nodes, scope, done, nil)
		if err := (<-done).release(); err != nil {
			t.Fatal(err)
		}
	}))
	// Without a consumer the worker returns its own scratch to the pool.
	var join parallelJoin
	require.Zero(t, testing.AllocsPerRun(100, func() {
		l.startParallel(nodes, scope, nil, &join)
		if err := join.wait(); err != nil {
			t.Fatal(err)
		}
	}))
}

func TestFetchOverlapReadyParents(t *testing.T) {
	// Skipped parents report completion synchronously. The two groups
	// reuse one channel and its backing array in place of a single join.
	l := parallelLoader(context.Background())
	l.erroredFetchIDs = map[int]struct{}{0: {}}
	first := Parallel(overlapNode(1, nil, 0), overlapNode(2, nil, 0))
	next := Parallel(overlapNode(3, nil, 1), overlapNode(4, nil, 1, 2))
	tree := Sequence(first, next)
	tree.PlanFetchOverlap()
	require.NotNil(t, first.overlap)
	allocs := func(node *FetchTreeNode) float64 {
		return testing.AllocsPerRun(100, func() {
			if err := l.ResolveFetchNode(node); err != nil {
				t.Fatal(err)
			}
		})
	}
	require.Equal(t, allocs(first)+1, allocs(tree))
	require.Equal(t, map[int]struct{}{0: {}, 1: {}, 2: {}, 3: {}, 4: {}}, l.erroredFetchIDs)
}
