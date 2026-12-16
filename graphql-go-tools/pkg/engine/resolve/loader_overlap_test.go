package resolve

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
)

func overlapNode(id int, source DataSource, deps ...int) *FetchTreeNode {
	node := parallelNode(id, source, fmt.Sprintf("fetch%d", id))
	node.Item.Fetch.Dependencies().DependsOnFetchIDs = deps
	return node
}

func TestFetchOverlap(t *testing.T) {
	for _, slow := range []int{1, 2} {
		t.Run(fmt.Sprintf("slow parent %d", slow), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := parallelLoader(t.Context())
				var loads [8]atomic.Int32
				calls := func() (out [8]int) {
					for i := range loads {
						out[i] = int(loads[i].Load())
					}
					return
				}
				parentRelease := make(chan struct{})
				leafRelease := make(chan struct{})
				fetch := func(id int, deps ...int) *FetchTreeNode {
					return overlapNode(id, parallelLoad(func(_ context.Context, _ http.Header, input []byte) ([]byte, error) {
						loads[id].Add(1)
						assert.Equal(t, fmt.Sprintf("fetch%d", id), string(input))
						switch id {
						case slow:
							<-parentRelease
						case 3:
							<-leafRelease
						}
						return fmt.Appendf(nil, `{"data":{"field%d":true}}`, id), nil
					}), deps...)
				}
				first := Parallel(fetch(1), fetch(2))
				next := Parallel(fetch(3, 1), fetch(4, 1, 2), Sequence(fetch(5, 2), fetch(6, 5)))
				tree := Sequence(first, next, fetch(7, 3, 4, 6))
				tree.PlanFetchOverlap()
				require.NotNil(t, first.overlap)
				done := make(chan error, 1)
				go func() { done <- l.ResolveFetchNode(tree) }()
				synctest.Wait()
				if slow == 1 {
					require.Equal(t, [8]int{0, 1, 1, 0, 0, 1, 0, 0}, calls())
					require.Equal(t, `{"field2":true}`, string(l.dataBuffer.Get().MarshalTo(nil)))
				} else {
					require.Equal(t, [8]int{0, 1, 1, 1, 0, 0, 0, 0}, calls())
					require.Equal(t, `{"field1":true}`, string(l.dataBuffer.Get().MarshalTo(nil)))
				}
				close(parentRelease)
				synctest.Wait()
				require.Empty(t, done)
				require.Equal(t, [8]int{0, 1, 1, 1, 1, 1, 1, 0}, calls())
				require.JSONEq(t, `{"field1":true,"field2":true,"field4":true,"field5":true,"field6":true}`, string(l.dataBuffer.Get().MarshalTo(nil)))
				close(leafRelease)
				require.NoError(t, <-done)
				require.Equal(t, [8]int{0, 1, 1, 1, 1, 1, 1, 1}, calls())
				require.JSONEq(t, `{"field1":true,"field2":true,"field3":true,"field4":true,"field5":true,"field6":true,"field7":true}`, string(l.dataBuffer.Get().MarshalTo(nil)))
			})
		})
	}
}

func TestFetchOverlapEntityInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := parallelLoader(t.Context())
		slow := make(chan struct{})
		other := overlapNode(1, parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
			<-slow
			return []byte(`{"data":{"other":true}}`), nil
		}))
		parent := overlapNode(2, FakeDataSource(`{"data":{"employee":{"__typename":"Employee","id":9}}}`))
		inputs := make(chan string, 2)
		source := parallelLoad(func(_ context.Context, _ http.Header, input []byte) ([]byte, error) {
			inputs <- string(input)
			return []byte(`{"data":{"_entities":[{"name":"Ada"}]}}`), nil
		})
		child := reuseSingle(source, "employee", nil)
		*child.Item.Fetch.Dependencies() = FetchDependencies{FetchID: 3, DependsOnFetchIDs: []int{2}}
		also := parallelLoad(func(_ context.Context, _ http.Header, input []byte) ([]byte, error) {
			inputs <- string(input)
			return []byte(`{"data":{"extra":true}}`), nil
		})
		join := overlapNode(5, FakeDataSource(`{"data":{"joined":true}}`), 1, 2)
		tree := Sequence(Parallel(other, parent), Parallel(child, overlapNode(4, also, 2), join))
		tree.PlanFetchOverlap()
		done := make(chan error, 1)
		go func() { done <- l.ResolveFetchNode(tree) }()
		synctest.Wait()
		require.Len(t, inputs, 2)
		require.ElementsMatch(t, []string{`{"representations":[{"__typename":"Employee","id":9}]}`, "fetch4"}, []string{<-inputs, <-inputs})
		require.Equal(t, `{"employee":{"__typename":"Employee","id":9}}`, string(l.dataBuffer.Get().MarshalTo(nil)))
		close(slow)
		require.NoError(t, <-done)
		require.JSONEq(t, `{"employee":{"__typename":"Employee","id":9,"name":"Ada"},"other":true,"extra":true,"joined":true}`, string(l.dataBuffer.Get().MarshalTo(nil)))
	})
}

func TestFetchOverlapFailedDependency(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := parallelLoader(t.Context())
		var skipped atomic.Int32
		blocked := parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
			skipped.Add(1)
			return nil, io.ErrClosedPipe
		})
		failed := parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
			time.Sleep(time.Second)
			return nil, io.ErrUnexpectedEOF
		})
		leaf := parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
			return nil, io.ErrClosedPipe
		})
		first := Parallel(overlapNode(1, failed), overlapNode(2, FakeDataSource(`{"data":{"ok":true}}`)))
		next := Parallel(Sequence(overlapNode(3, blocked, 1), overlapNode(4, blocked, 3)), overlapNode(5, leaf, 2), overlapNode(6, blocked, 1, 2))
		tree := Sequence(first, next, overlapNode(7, blocked, 4))
		tree.PlanFetchOverlap()
		require.NoError(t, l.ResolveFetchNode(tree))
		require.Zero(t, skipped.Load())
		require.Equal(t, map[int]struct{}{1: {}, 3: {}, 4: {}, 5: {}, 6: {}, 7: {}}, l.erroredFetchIDs)
		require.ErrorIs(t, l.subgraphErrors["source1"], io.ErrUnexpectedEOF)
		require.ErrorIs(t, l.subgraphErrors["source5"], io.ErrClosedPipe)
		require.Equal(t, `[{"message":"Failed to fetch from Subgraph 'source1'."},{"message":"Failed to fetch from Subgraph 'source5'."}]`, string(l.errors.MarshalTo(nil)))
		require.Equal(t, `{"ok":true}`, string(l.dataBuffer.Get().MarshalTo(nil)))
	})
}

func TestFetchOverlapRequestOrder(t *testing.T) {
	for _, tc := range []struct {
		name      string
		configure func(l *Loader)
	}{
		{"mutation", func(l *Loader) { l.info.OperationType = ast.OperationTypeMutation }},
		{"subscription", func(l *Loader) { l.info.OperationType = ast.OperationTypeSubscription }},
		{"missing info", func(l *Loader) { l.info = nil }},
		{"loader hooks", func(l *Loader) { l.ctx.LoaderHooks = &spyLoaderHooks{} }},
		{"authorizer", func(l *Loader) { l.ctx.authorizer = &batchTestAuthorizer{} }},
		{"field authorizer", func(l *Loader) { l.ctx.preFetchFieldAuthorizer = &batchTestAuthorizer{} }},
		{"rate limiter", func(l *Loader) { l.ctx.rateLimiter = &testRateLimiter{} }},
		{"headers", func(l *Loader) { l.ctx.SubgraphHeadersBuilder = sentHeaders{} }},
		{"tracing", func(l *Loader) { l.ctx.TracingOptions.Enable = true }},
		{"files", func(l *Loader) { l.ctx.Files = []*httpclient.FileUpload{} }},
		{"cache", func(l *Loader) { l.ctx.responseCache = &responseCache{} }},
		{"external fields", func(l *Loader) { l.validateRequiredExternalFields = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := parallelLoader(t.Context())
			require.True(t, l.canOverlap())
			tc.configure(l)
			require.False(t, l.canOverlap())
		})
	}
}

func TestFetchOverlapPreservesGroups(t *testing.T) {
	for _, tc := range []string{"mutation", "nested", "different successor", "last group", "hooks"} {
		t.Run(tc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := parallelLoader(t.Context())
				var calls [6]int
				slow := make(chan struct{})
				fetch := func(id int, deps ...int) *FetchTreeNode {
					return overlapNode(id, parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
						calls[id]++
						if tc == "mutation" {
							assert.Equal(t, ast.OperationTypeMutation, GetOperationTypeFromContext(ctx))
						}
						if id == 1 {
							<-slow
						}
						return fmt.Appendf(nil, `{"data":{"field%d":true}}`, id), nil
					}), deps...)
				}
				first := Parallel(fetch(1), fetch(2))
				next := Parallel(fetch(3, 2), fetch(4, 1, 2))
				root := Sequence(first, next)
				root.PlanFetchOverlap()
				require.NotNil(t, first.overlap)
				want := [6]int{0, 1, 1, 1, 1, 0}
				switch tc {
				case "mutation":
					l.info.OperationType = ast.OperationTypeMutation
				case "nested":
					root = Parallel(root)
				case "different successor":
					root.ChildNodes[1] = fetch(5, 1, 2)
					want = [6]int{0, 1, 1, 0, 0, 1}
				case "last group":
					root.ChildNodes = root.ChildNodes[:1]
					want = [6]int{0, 1, 1, 0, 0, 0}
				case "hooks":
					l.ctx.LoaderHooks = &spyLoaderHooks{}
				}
				done := make(chan error, 1)
				go func() { done <- l.ResolveFetchNode(root) }()
				synctest.Wait()
				require.Equal(t, [6]int{0, 1, 1, 0, 0, 0}, calls)
				close(slow)
				require.NoError(t, <-done)
				require.Equal(t, want, calls)
			})
		})
	}
}

func TestFetchOverlapPlanning(t *testing.T) {
	one, two := overlapNode(1, nil), overlapNode(2, nil)
	first := Parallel(one, two)
	leaf := overlapNode(3, nil, 2)
	join := overlapNode(4, nil, 1, 2)
	multi := Single(twoEntryMultiFetch(nil))
	multi.Item.Fetch.Dependencies().DependsOnFetchIDs = []int{2}
	reuse := overlapNode(5, nil, 2)
	reuse.Item.Fetch.FetchInfo().EntityReuse = &EntityReusePlan{}
	mutation := overlapNode(6, nil, 2)
	mutation.Item.Fetch.FetchInfo().OperationType = ast.OperationTypeMutation
	untyped := Single(&SingleFetch{FetchDependencies: FetchDependencies{DependsOnFetchIDs: []int{1}}})
	rest := []*FetchTreeNode{join, reuse, multi, mutation, untyped, overlapNode(7, nil, 99), Sequence(Parallel(leaf, join))}
	next := Parallel(rest...)
	(*FetchTreeNode)(nil).PlanFetchOverlap()
	first.PlanFetchOverlap()
	require.Nil(t, first.overlap)
	require.Nil(t, planFetchOverlap(first, next))
	next.ChildNodes = append(next.ChildNodes, leaf)
	for _, ineligible := range []*FetchTreeNode{reuse, multi, mutation, untyped, Sequence(leaf, join)} {
		require.Nil(t, planFetchOverlap(Parallel(ineligible, two), next))
	}
	root := Sequence(overlapNode(0, nil), first, next)
	root.PlanFetchOverlap()
	require.Nil(t, root.ChildNodes[0].overlap)
	require.Same(t, next, first.overlap.next)
	require.Equal(t, rest, first.overlap.rest)
	require.Len(t, first.overlap.early, 1)
	require.Equal(t, []*FetchTreeNode{leaf}, first.overlap.early[two])
}

func TestFetchOverlapParentMergeFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := parallelLoader(t.Context())
		l.dataBuffer.Set(astjson.MustParse(`{"items":[1]}`))
		fail := make(chan struct{})
		pending := make(chan struct{})
		release := make(chan struct{})
		stopped := make(chan int, 2)
		wait := func(id int, unblock chan struct{}) DataSource {
			return parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
				<-ctx.Done()
				stopped <- id
				<-unblock
				return nil, ctx.Err()
			})
		}
		bad := parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
			<-fail
			return []byte(`{"data":{"items":[2,3]}}`), nil
		})
		loaded := make(chan struct{})
		early := parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
			close(loaded)
			return []byte(`{"data":{"early":true}}`), nil
		})
		tail, join := new(recordingDataSource), new(recordingDataSource)
		first := Parallel(overlapNode(1, FakeDataSource(`{"data":{"parent":true}}`)), overlapNode(2, bad), overlapNode(3, wait(3, pending)))
		branch := Sequence(overlapNode(4, early, 1), overlapNode(7, tail, 4))
		next := Parallel(branch, overlapNode(5, wait(5, release), 1), overlapNode(6, join, 1, 2))
		tree := Sequence(first, next)
		tree.PlanFetchOverlap()
		done := make(chan error, 1)
		go func() { done <- l.ResolveFetchNode(tree) }()
		synctest.Wait()
		<-loaded
		close(fail)
		synctest.Wait()
		require.Len(t, stopped, 2)
		require.ElementsMatch(t, []int{3, 5}, []int{<-stopped, <-stopped})
		require.Empty(t, done)
		close(pending)
		synctest.Wait()
		require.Empty(t, done)
		close(release)
		require.EqualError(t, <-done, "unable to merge results from subgraph source2: differing array lengths")
		require.NoError(t, l.ctx.Context().Err())
		require.Zero(t, tail.calls)
		require.Zero(t, join.calls)
		require.JSONEq(t, `{"items":[1],"parent":true}`, string(l.dataBuffer.Get().MarshalTo(nil)))
		require.ErrorIs(t, l.subgraphErrors["source3"], context.Canceled)
		require.NoError(t, l.subgraphErrors["source5"])
	})
}

func TestFetchOverlapChildMergeFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := parallelLoader(t.Context())
		l.dataBuffer.Set(astjson.MustParse(`{"items":[1]}`))
		slow := parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
		// Keep the second parent in flight so the failing head runs early.
		loaded := make(chan struct{})
		other := parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
			<-loaded
			return []byte(`{"data":{"b":2}}`), nil
		})
		first := Parallel(overlapNode(1, FakeDataSource(`{"data":{"a":1}}`)), overlapNode(2, other))
		tail := new(recordingDataSource)
		bad := overlapNode(3, parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
			close(loaded)
			return []byte(`{"data":{"items":[2,3]}}`), nil
		}), 1)
		tree := Sequence(first, Parallel(Sequence(bad, overlapNode(4, tail, 3)), overlapNode(5, slow, 1, 2)))
		tree.PlanFetchOverlap()
		require.EqualError(t, l.ResolveFetchNode(tree), "unable to merge results from subgraph source3: differing array lengths")
		require.ErrorIs(t, l.subgraphErrors["source5"], context.Canceled)
		require.NoError(t, l.ctx.Context().Err())
		require.Zero(t, tail.calls)
		require.JSONEq(t, `{"items":[1],"a":1,"b":2}`, string(l.dataBuffer.Get().MarshalTo(nil)))
	})
}

func TestFetchOverlapRequestCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		l := parallelLoader(ctx)
		var loads atomic.Int32
		slow := parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
			loads.Add(1)
			<-ctx.Done()
			return nil, ctx.Err()
		})
		first := Parallel(overlapNode(1, FakeDataSource(`{"data":{"ok":true}}`)), overlapNode(2, slow))
		join := new(recordingDataSource)
		tree := Sequence(first, Parallel(overlapNode(3, slow, 1), overlapNode(4, join, 1, 2)))
		tree.PlanFetchOverlap()
		done := make(chan error, 1)
		go func() { done <- l.ResolveFetchNode(tree) }()
		synctest.Wait()
		require.Equal(t, int32(2), loads.Load())
		cancel()
		require.NoError(t, <-done)
		require.ErrorIs(t, l.subgraphErrors["source2"], context.Canceled)
		require.ErrorIs(t, l.subgraphErrors["source3"], context.Canceled)
		require.Zero(t, join.calls)
		require.Equal(t, map[int]struct{}{2: {}, 3: {}, 4: {}}, l.erroredFetchIDs)
	})
}

func TestFetchOverlapHeadPreparationError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := parallelLoader(t.Context())
		slow := parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
		first := Parallel(overlapNode(1, FakeDataSource(`{"data":{"ok":true}}`)), overlapNode(2, slow))
		head := reuseSingle(nil, "employee", nil)
		*head.Item.Fetch.Dependencies() = FetchDependencies{FetchID: 3, DependsOnFetchIDs: []int{1}}
		head.Item.Fetch.(*EntityFetch).Input.Header = InputTemplate{Segments: []TemplateSegment{{
			SegmentType: VariableSegmentType, VariableKind: 99,
		}}}
		unused := new(recordingDataSource)
		tree := Sequence(first, Parallel(Sequence(head, overlapNode(4, unused, 3)), overlapNode(5, unused, 1, 2)))
		tree.PlanFetchOverlap()
		require.EqualError(t, l.ResolveFetchNode(tree), "InputTemplate.Render: cannot resolve variable of kind: 99")
		require.Zero(t, unused.calls)
		require.NoError(t, l.ctx.Context().Err())
		require.ErrorIs(t, l.subgraphErrors["source2"], context.Canceled)
	})
}

type panicInputRenderer struct{ loads <-chan struct{} }

func (panicInputRenderer) GetKind() string { return "panic" }

func (r panicInputRenderer) RenderVariable(context.Context, *astjson.Value, io.Writer) error {
	for range cap(r.loads) {
		<-r.loads // A canceled fetch never calls its source.
	}
	panic(io.ErrUnexpectedEOF)
}

func TestFetchOverlapDrainsOnPreparationPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := parallelLoader(t.Context())
		var stopped atomic.Int32
		loads := make(chan struct{}, 2)
		slow := parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
			loads <- struct{}{}
			<-ctx.Done()
			stopped.Add(1)
			return nil, ctx.Err()
		})
		first := Parallel(overlapNode(1, FakeDataSource(`{"data":{"ok":true}}`)), overlapNode(2, slow))
		head := overlapNode(4, nil, 1)
		head.Item.Fetch.(*SingleFetch).InputTemplate = InputTemplate{Segments: []TemplateSegment{{
			SegmentType: VariableSegmentType, VariableKind: ResolvableObjectVariableKind, Renderer: panicInputRenderer{loads: loads},
		}}}
		tree := Sequence(first, Parallel(overlapNode(3, slow, 1), head, overlapNode(5, nil, 1, 2)))
		tree.PlanFetchOverlap()
		require.PanicsWithValue(t, io.ErrUnexpectedEOF, func() {
			require.NoError(t, l.ResolveFetchNode(tree))
		})
		require.Equal(t, int32(2), stopped.Load())
		require.NoError(t, l.ctx.Context().Err())
		require.ErrorIs(t, l.subgraphErrors["source2"], context.Canceled)
		require.NoError(t, l.subgraphErrors["source3"])
	})
}

func TestFetchOverlapLastParent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := parallelLoader(t.Context())
		slow := make(chan struct{})
		parent := parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
			<-slow
			return []byte(`{"data":{"parent":true}}`), nil
		})
		first := Parallel(overlapNode(1, parent), overlapNode(2, FakeDataSource(`{"data":{"other":true}}`)))
		leaf := &recordingDataSource{response: []byte(`{"data":{"leaf":true}}`)}
		join := &recordingDataSource{response: []byte(`{"data":{"join":true}}`)}
		another := &recordingDataSource{response: []byte(`{"data":{"another":true}}`)}
		next := Parallel(overlapNode(3, leaf, 1), overlapNode(4, join, 1, 2), overlapNode(5, another, 1, 2))
		tree := Sequence(first, next)
		tree.PlanFetchOverlap()
		require.NotNil(t, first.overlap)
		done := make(chan error, 1)
		go func() { done <- l.ResolveFetchNode(tree) }()
		synctest.Wait()
		require.Equal(t, `{"other":true}`, string(l.dataBuffer.Get().MarshalTo(nil)))
		require.Zero(t, leaf.calls)
		close(slow)
		require.NoError(t, <-done)
		require.Equal(t, 1, leaf.calls)
		require.Equal(t, 1, join.calls)
		require.Equal(t, 1, another.calls)
		require.JSONEq(t, `{"other":true,"parent":true,"leaf":true,"join":true,"another":true}`, string(l.dataBuffer.Get().MarshalTo(nil)))
	})
}

func TestFetchOverlapCountsWorkerBeforeLaunch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := parallelLoader(t.Context())
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var barrier mergeBarrier
		barrier.ready.Add(1)
		defer barrier.ready.Done()
		joined := make(chan error, 1)
		release := make(chan struct{})
		source := parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
			// Start the waiter from the load so the race detector can catch
			// a first Add that happens after the worker was launched.
			go func() { joined <- barrier.join.wait() }()
			<-release
			runtime.Goexit()
			return nil, nil
		})
		l.startEarly(overlapNode(1, source), &parallelScope{ctx: ctx, cancel: cancel}, &barrier)
		synctest.Wait()
		require.Empty(t, joined)

		// The worker must signal completion even with the merge barrier closed.
		close(release)
		synctest.Wait()
		require.Len(t, joined, 1)
		require.NoError(t, <-joined)
	})
}

func TestFetchOverlapJoinAfterPreparationPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := parallelLoader(t.Context())
		started := make(chan struct{})
		earlyRelease := make(chan struct{})
		restRelease := make(chan struct{})
		loads := make(chan struct{}, 1)
		stopped := make(chan string, 2)
		wait := parallelLoad(func(ctx context.Context, _ http.Header, input []byte) ([]byte, error) {
			if string(input) == "fetch3" {
				close(started)
				<-ctx.Done()
				stopped <- string(input)
				<-earlyRelease
			} else {
				loads <- struct{}{}
				<-ctx.Done()
				stopped <- string(input)
				<-restRelease
			}
			return nil, ctx.Err()
		})
		other := parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
			<-started
			return []byte(`{"data":{"b":2}}`), nil
		})
		first := Parallel(overlapNode(1, FakeDataSource(`{"data":{"a":1}}`)), overlapNode(2, other))
		bad := overlapNode(5, nil, 1, 2)
		bad.Item.Fetch.(*SingleFetch).InputTemplate = InputTemplate{Segments: []TemplateSegment{{
			SegmentType: VariableSegmentType, VariableKind: ResolvableObjectVariableKind, Renderer: panicInputRenderer{loads: loads},
		}}}
		tree := Sequence(first, Parallel(overlapNode(3, wait, 1), overlapNode(4, wait, 1, 2), bad))
		tree.PlanFetchOverlap()
		unwound := make(chan any, 1)
		go func() {
			defer func() { unwound <- recover() }()
			err := l.ResolveFetchNode(tree)
			t.Errorf("expected preparation to panic, got %v", err)
		}()

		synctest.Wait()
		require.Len(t, stopped, 2)
		require.ElementsMatch(t, []string{"fetch3", "fetch4"}, []string{<-stopped, <-stopped})
		require.Empty(t, unwound)
		close(restRelease)
		synctest.Wait()
		require.Empty(t, unwound)
		close(earlyRelease)
		require.Equal(t, io.ErrUnexpectedEOF, <-unwound)
		require.NoError(t, l.ctx.Context().Err())
		require.NoError(t, l.subgraphErrors["source3"])
		require.ErrorIs(t, l.subgraphErrors["source4"], context.Canceled)
		require.JSONEq(t, `{"a":1,"b":2}`, string(l.dataBuffer.Get().MarshalTo(nil)))
	})
}

func TestFetchOverlapQueuedChildFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := parallelLoader(t.Context())
		// With the only parent finished, both children use its drained channel.
		first := Parallel(overlapNode(1, FakeDataSource(`{"data":{"items":[1]}}`)))
		started := make(chan struct{})
		bad := overlapNode(2, parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
			<-started // A canceled fetch never calls its source.
			return []byte(`{"data":{"items":[2,3]}}`), nil
		}), 1)
		release := make(chan struct{})
		slow := overlapNode(3, parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
			close(started)
			<-ctx.Done()
			<-release
			return nil, ctx.Err()
		}), 1)
		tree := Sequence(first, Parallel(bad, slow))
		tree.PlanFetchOverlap()
		require.NotNil(t, first.overlap)
		done := make(chan error, 1)
		go func() { done <- l.ResolveFetchNode(tree) }()
		synctest.Wait()
		require.Empty(t, done)
		close(release)
		require.EqualError(t, <-done, "unable to merge results from subgraph source2: differing array lengths")
		require.ErrorIs(t, l.subgraphErrors["source3"], context.Canceled)
		require.NoError(t, l.ctx.Context().Err())
		require.Equal(t, `{"items":[1]}`, string(l.dataBuffer.Get().MarshalTo(nil)))
	})
}

func TestFetchOverlapDrainsParentsOnPreparationPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := parallelLoader(t.Context())
		loads := make(chan struct{}, 1)
		canceled := make(chan error, 1)
		release := make(chan struct{})
		slow := parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
			loads <- struct{}{}
			<-ctx.Done()
			canceled <- ctx.Err()
			<-release
			return nil, ctx.Err()
		})
		bad := overlapNode(2, nil)
		bad.Item.Fetch.(*SingleFetch).InputTemplate = InputTemplate{Segments: []TemplateSegment{{
			SegmentType: VariableSegmentType, VariableKind: ResolvableObjectVariableKind, Renderer: panicInputRenderer{loads: loads},
		}}}
		child := new(recordingDataSource)
		tree := Sequence(Parallel(overlapNode(1, slow), bad), Parallel(overlapNode(3, child, 1)))
		tree.PlanFetchOverlap()
		require.NotNil(t, tree.ChildNodes[0].overlap)
		unwound := make(chan any, 1)
		go func() {
			defer func() { unwound <- recover() }()
			err := l.ResolveFetchNode(tree)
			t.Errorf("expected preparation to panic, got %v", err)
		}()

		synctest.Wait()
		require.Len(t, canceled, 1)
		require.ErrorIs(t, <-canceled, context.Canceled)
		require.Empty(t, unwound)
		close(release)
		require.Equal(t, io.ErrUnexpectedEOF, <-unwound)
		require.ErrorIs(t, l.subgraphErrors["source1"], context.Canceled)
		require.NoError(t, l.ctx.Context().Err())
		require.Zero(t, child.calls)
	})
}

func TestFetchOverlapWithEmptyBranch(t *testing.T) {
	child := new(recordingDataSource)
	tree := Sequence(Parallel(overlapNode(1, FakeDataSource(`{"data":{"a":1}}`))), Parallel(Sequence(), overlapNode(2, child, 1)))
	tree.PlanFetchOverlap()
	require.Equal(t, []*FetchTreeNode{tree.ChildNodes[1].ChildNodes[0]}, tree.ChildNodes[0].overlap.rest)
}

// The child is prepared, but its goroutine only runs after another parent failed.
func TestFetchOverlapSkipsChildOfCanceledGroup(t *testing.T) {
	l := parallelLoader(t.Context())
	ctx, cancel := context.WithCancel(t.Context())
	source := new(recordingDataSource)
	task := acquireParallelTask()
	task.loader, task.node, task.scope = l, overlapNode(1, source), &parallelScope{ctx: ctx, cancel: cancel}
	prepared, err := l.preparePhaseLocked(task.node.Item, &task.prepared)
	require.NoError(t, err)
	require.NotNil(t, prepared)
	cancel()
	require.Equal(t, context.Canceled, task.resolveEarly())
	require.Zero(t, source.calls)
}
