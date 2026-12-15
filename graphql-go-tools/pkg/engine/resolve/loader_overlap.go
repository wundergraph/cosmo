package resolve

import (
	"context"
	"sync"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

// Keep the scheduled groups intact for requests that need the original order.
type fetchOverlap struct {
	next  *FetchTreeNode
	early map[*FetchTreeNode][]*FetchTreeNode
	rest  []*FetchTreeNode
}

// PlanFetchOverlap runs on a validated synchronous schedule after entity pruning.
func (root *FetchTreeNode) PlanFetchOverlap() {
	if root == nil || root.Kind != FetchTreeNodeKindSequence {
		return
	}
	for i := 1; i < len(root.ChildNodes); i++ {
		first, next := root.ChildNodes[i-1], root.ChildNodes[i]
		if first.Kind == FetchTreeNodeKindParallel && next.Kind == FetchTreeNodeKindParallel {
			first.overlap = planFetchOverlap(first, next)
		}
	}
}

func overlapCandidate(node *FetchTreeNode) bool {
	if node.Kind != FetchTreeNodeKindSingle || node.Item.Fetch.FetchKind() == FetchKindMultiEntity {
		return false
	}
	info := node.Item.Fetch.FetchInfo()
	return info != nil && info.OperationType == ast.OperationTypeQuery && info.EntityReuse == nil
}

func planFetchOverlap(first, next *FetchTreeNode) *fetchOverlap {
	parents := make(map[int]*FetchTreeNode, len(first.ChildNodes))
	for _, parent := range first.ChildNodes {
		if !overlapCandidate(parent) {
			return nil
		}
		parents[parent.FetchID()] = parent
	}
	plan := &fetchOverlap{next: next, early: make(map[*FetchTreeNode][]*FetchTreeNode)}
	for _, branch := range next.ChildNodes {
		head := branch
		if branch.Kind == FetchTreeNodeKindSequence {
			head = branch.ChildNodes[0]
		}
		if overlapCandidate(head) {
			deps := head.Item.Fetch.Dependencies().DependsOnFetchIDs
			if len(deps) == 1 && parents[deps[0]] != nil {
				parent := parents[deps[0]]
				plan.early[parent] = append(plan.early[parent], branch)
				continue
			}
		}
		plan.rest = append(plan.rest, branch)
	}
	if len(plan.early) == 0 {
		return nil
	}
	return plan
}

func (l *Loader) canOverlap() bool {
	// Keep callbacks, cache writes and validation of tainted objects in wave order.
	return l.info != nil && l.info.OperationType == ast.OperationTypeQuery &&
		l.ctx.LoaderHooks == nil && l.ctx.authorizer == nil && l.ctx.preFetchFieldAuthorizer == nil &&
		l.ctx.rateLimiter == nil && l.ctx.SubgraphHeadersBuilder == nil && !l.ctx.TracingOptions.Enable && l.ctx.Files == nil &&
		!l.responseCacheEnabled() && !l.validateRequiredExternalFields
}

// Only the load can overlap. Merges and branch tails wait until every parent
// merged and the remaining siblings have read their inputs.
type mergeBarrier struct {
	ready sync.WaitGroup
	allow bool
}

func (b *mergeBarrier) canMerge() bool {
	b.ready.Wait()
	return b.allow
}

func (l *Loader) startEarly(branch *FetchTreeNode, scope *parallelScope, done chan *parallelTask, barrier *mergeBarrier) {
	head := branch
	if branch.Kind == FetchTreeNodeKindSequence {
		head = branch.ChildNodes[0]
	}
	task := acquireParallelTask()
	task.loader, task.node, task.scope, task.done = l, branch, scope, done
	task.prepared.barrier = barrier

	l.dataBuffer.Lock()
	defer l.dataBuffer.Unlock()
	if _, err := l.preparePhaseLocked(head.Item, &task.prepared); err != nil {
		task.err = err
		task.complete()
		return
	}
	go task.run()
}

func (t *parallelTask) resolveEarly() error {
	if t.prepared.item != nil {
		if err := t.loader.resolvePrepared(t.scope.ctx, &t.prepared); err != nil {
			return err
		}
	}
	// A skipped head still needs to propagate failed dependencies to its tail.
	if t.node.Kind == FetchTreeNodeKindSequence && t.prepared.barrier.canMerge() {
		return t.loader.resolveSerial(t.node.ChildNodes[1:], t.scope)
	}
	return nil
}

func (l *Loader) resolveOverlapping(first *FetchTreeNode) (err error) {
	plan := first.overlap
	ctx, cancel := context.WithCancel(l.ctx.ctx)
	scope := &parallelScope{ctx: ctx, cancel: cancel}
	// If the groups run back to back, reuse the drained completion channel.
	parents := make(chan *parallelTask, max(len(first.ChildNodes), len(plan.next.ChildNodes)))
	children := parents
	var barrier *mergeBarrier
	l.startParallel(first.ChildNodes, scope, parents)
	pending, started := len(first.ChildNodes), 0
	defer func() {
		// Preparation may unwind before all parents are drained.
		if barrier != nil && !barrier.allow {
			cancel()
		}
		for range pending {
			_ = (<-parents).release()
		}
		if barrier != nil {
			barrier.ready.Done()
		}
		for range started {
			if childErr := (<-children).release(); err == nil {
				err = childErr
			}
		}
	}()
	for pending > 0 {
		task := <-parents
		pending--
		parent := task.node
		if parentErr := task.release(); parentErr != nil {
			return parentErr
		}
		// Once every remaining parent has reported completion there is no
		// work to overlap. Keep the next group intact if none started early.
		if barrier == nil && pending == len(parents) {
			continue
		}
		for _, branch := range plan.early[parent] {
			if barrier == nil {
				barrier = new(mergeBarrier)
				barrier.ready.Add(1)
				children = make(chan *parallelTask, len(plan.next.ChildNodes))
			}
			l.startEarly(branch, scope, children, barrier)
			started++
		}
	}
	if barrier == nil {
		l.startParallel(plan.next.ChildNodes, scope, children)
		started = len(plan.next.ChildNodes)
	} else {
		l.startParallel(plan.rest, scope, children)
		started += len(plan.rest)
		barrier.allow = true
	}
	return nil
}
