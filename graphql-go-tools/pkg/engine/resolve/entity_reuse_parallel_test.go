package resolve

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
)

func siblingFetch(ds DataSource, path, alias string) *FetchTreeNode {
	node := reuseSingle(ds, path, reuseFields(EntityField{ResponseKey: alias, Selection: "name"}))
	node.Item.Fetch.(*EntityFetch).Input.Header = multiStaticTemplate(`{"query":"` + alias + `:name","representations":[`)
	return node
}

func TestEntityReuseParallel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := reuseLoader(t, `{"staff":[{"__typename":"Employee","id":1,"peers":[{"__typename":"Employee","id":1},{"__typename":"Employee","id":1}]},{"__typename":"Employee","id":2}],"employee":{"__typename":"Employee","id":2}}`)
		wait := make(chan struct{})
		first := parallelLoad(func(_ context.Context, _ http.Header, _ []byte) ([]byte, error) {
			<-wait
			return []byte(`{"data":{"_entities":[{"name":"Ada","age":20},{"name":"Lin","age":25}]}}`), nil
		})
		root := reuseBatch(first, "staff", reuseFields(EntityField{ResponseKey: "name", Selection: "name"}, EntityField{ResponseKey: "age", Selection: "age"}))
		deepSource := new(recordingDataSource)
		deep := reuseBatch(deepSource, "peers", reuseFields(EntityField{ResponseKey: "label", Selection: "name"}, EntityField{ResponseKey: "years", Selection: "age"}))
		deep.Item.FetchPath = []FetchItemPathElement{ArrayPath("staff"), ArrayPath("peers")}
		singleSource := new(recordingDataSource)
		single := siblingFetch(singleSource, "employee", "nick")
		done := make(chan error, 1)
		go func() { done <- l.ResolveFetchNode(Parallel(root, deep, single)) }()
		synctest.Wait()
		require.Empty(t, done)
		require.Zero(t, deepSource.calls)
		require.Zero(t, singleSource.calls)
		close(wait)
		require.NoError(t, <-done)
		require.Zero(t, deepSource.calls)
		require.Zero(t, singleSource.calls)
		require.Equal(t, `"Lin"`, reuseData(l, "employee", "nick"))
		require.Equal(t, `[{"__typename":"Employee","id":1,"label":"Ada","years":20},{"__typename":"Employee","id":1,"label":"Ada","years":20}]`, reuseData(l, "staff", "0", "peers"))
	})
}

func TestEntityReuseParallelFallback(t *testing.T) {
	for _, tc := range []string{"error", "incomplete", "exit"} {
		t.Run(tc, func(t *testing.T) {
			l := reuseLoader(t, `{"a":{"__typename":"Employee","id":1},"b":{"__typename":"Employee","id":1}}`)
			source := parallelLoad(func(_ context.Context, _ http.Header, _ []byte) ([]byte, error) {
				switch tc {
				case "exit":
					runtime.Goexit()
				case "error":
					return []byte(`{"data":{"_entities":[{"first":"bad"}]},"errors":[{"message":"oops"}]}`), nil
				}
				return []byte(`{"data":{"_entities":[{}]}}`), nil
			})
			other := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"second":"ok"}]}}`)}
			require.NoError(t, l.ResolveFetchNode(Parallel(siblingFetch(source, "a", "first"), siblingFetch(other, "b", "second"))))
			require.Equal(t, 1, other.calls)
			require.Equal(t, `{"query":"second:name","representations":[{"__typename":"Employee","id":1}]}`, string(other.lastInput))
			require.Equal(t, `"ok"`, reuseData(l, "b", "second"))
		})
	}
}

func TestEntityReuseParallelPartialFallback(t *testing.T) {
	for _, failure := range []string{"errors", "status"} {
		t.Run(failure, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := reuseLoader(t, `{"seed":{"__typename":"Employee","id":1},"producer":{"__typename":"Employee","id":2},"employees":[{"__typename":"Employee","id":1},{"__typename":"Employee","id":2}]}`)
				seed := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"name":"one"}]}}`)}
				require.NoError(t, l.ResolveFetchNode(siblingFetch(seed, "seed", "name")))

				block := make(chan struct{})
				producer := siblingFetch(parallelLoad(func(_ context.Context, _ http.Header, _ []byte) ([]byte, error) {
					<-block
					return []byte(`{"data":{"_entities":[{"name":"bad"}]},"errors":[{"message":"producer failed"}]}`), nil
				}), "producer", "name")
				fallback := &recordingDataSource{response: []byte(`{"data":{"_entities":[null]},"errors":[{"message":"missing","path":["_entities",0]}]}`)}
				if failure == "status" {
					fallback.status = http.StatusServiceUnavailable
					fallback.responseHeaders = make(http.Header)
					fallback.response = []byte(`{"data":{"_entities":[{"label":"two"}]}}`)
				}
				batch := reuseBatch(fallback, "employees", reuseFields(EntityField{ResponseKey: "label", Selection: "name"}))
				done := make(chan error, 1)
				go func() { done <- l.ResolveFetchNode(Parallel(producer, batch)) }()
				synctest.Wait()
				require.Zero(t, fallback.calls)
				close(block)
				require.NoError(t, <-done)
				require.Equal(t, 1, fallback.calls)
				require.Equal(t, `{"representations":[{"__typename":"Employee","id":2}]}`, string(fallback.lastInput))
				require.JSONEq(t, `{"__typename":"Employee","id":1,"label":"one"}`, reuseData(l, "employees", "0"))
				if failure == "status" {
					require.Equal(t, `"two"`, reuseData(l, "employees", "1", "label"))
				} else {
					require.Len(t, l.errors.GetArray(), 2)
				}
			})
		})
	}
}

func TestEntityReuseParallelIndependent(t *testing.T) {
	for _, tc := range []string{"argument", "partial", "other id", "other source", "different type", "missing plan", "disabled", "variables", "pruned", "headers"} {
		t.Run(tc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := reuseLoader(t, `{"a":{"__typename":"Employee","id":1},"b":{"__typename":"Employee","id":1}}`)
				block := make(chan struct{})
				first := siblingFetch(parallelLoad(func(_ context.Context, _ http.Header, _ []byte) ([]byte, error) {
					<-block
					return []byte(`{"data":{"_entities":[{"first":"one"}]}}`), nil
				}), "a", "first")
				source := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"second":"two"}]}}`)}
				second := siblingFetch(source, "b", "second")
				info := second.Item.Fetch.FetchInfo()
				branch := &info.EntityReuse.Selections[0]
				switch tc {
				case "argument":
					branch.Fields[0].Selection = "name(lang: 1)"
				case "partial":
					branch.Fields = append(branch.Fields, EntityField{ResponseKey: "age", Selection: "age"})
				case "other id":
					l.dataBuffer.data = astjson.MustParse(`{"a":{"__typename":"Employee","id":1},"b":{"__typename":"Employee","id":2}}`)
				case "other source":
					info.DataSourceID = "other"
				case "different type":
					branch.TypeName = "Product"
				case "missing plan":
					info.EntityReuse = nil
				case "pruned":
					first.Item.Fetch.FetchInfo().EntityReuse.Selections[0].Produces = nil
				case "headers":
					l.ctx.SubgraphHeadersBuilder = &reuseHeaders{t: t, languages: []string{"de", "fr"}}
				case "disabled":
					l.enableEntityReuse = false
				case "variables":
					info.EntityReuse.Selections[0].Fields[0].Variables = []string{"x"}
				}
				done := make(chan error, 1)
				go func() { done <- l.ResolveFetchNode(Parallel(first, second)) }()
				synctest.Wait()
				require.Equal(t, 1, source.calls)
				require.Equal(t, `"two"`, reuseData(l, "b", "second"))
				close(block)
				require.NoError(t, <-done)
			})
		})
	}
}

func TestEntityReuseParallelCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := reuseLoader(t, `{"a":{"__typename":"Employee","id":1},"b":{"__typename":"Employee","id":1}}`)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		l.ctx = NewContext(ctx)
		block := make(chan struct{})
		first := siblingFetch(parallelLoad(func(_ context.Context, _ http.Header, _ []byte) ([]byte, error) {
			<-block
			return []byte(`{"data":{"_entities":[{"first":"one"}]}}`), nil
		}), "a", "first")
		other := new(recordingDataSource)
		done := make(chan error, 1)
		second := siblingFetch(other, "b", "second")
		second.Item.Fetch.Dependencies().FetchID = 2
		graph := &GraphQLResponse{Info: l.info, Fetches: Parallel(first, second)}
		go func() { done <- l.LoadGraphQLResponseData(l.ctx, graph) }()
		synctest.Wait()
		cancel()
		synctest.Wait()
		require.Empty(t, done)
		close(block)
		require.NoError(t, <-done)
		require.ErrorIs(t, l.ctx.SubgraphErrors(), context.Canceled)
		require.JSONEq(t, `[{"message":"Failed to fetch from Subgraph 'products' at Path 'b'."}]`, string(l.errors.MarshalTo(nil)))
		require.Equal(t, map[int]struct{}{2: {}}, l.erroredFetchIDs)
		renderer := NewResolvable(nil, ResolvableOptions{})
		require.NoError(t, renderer.Init(l.ctx, nil, graph.Info.OperationType))
		renderer.data, renderer.errors = l.dataBuffer.Get(), l.errors
		var output bytes.Buffer
		root := &Object{Fields: []*Field{
			{Name: []byte("first"), Value: &String{Path: []string{"a", "first"}}},
			{Name: []byte("second"), Value: &String{Path: []string{"b", "second"}, Nullable: true}},
		}}
		require.NoError(t, renderer.Resolve(ctx, root, graph.Fetches, &output))
		require.JSONEq(t, `{"data":{"first":"one","second":null},"errors":[{"message":"Failed to fetch from Subgraph 'products' at Path 'b'."}]}`, output.String())
		require.Equal(t, `"one"`, reuseData(l, "a", "first"))
		require.Zero(t, other.calls)
		require.Equal(t, `{"__typename":"Employee","id":1}`, reuseData(l, "b"))
	})
}

func TestEntityReuseParallelMulti(t *testing.T) {
	l := reuseLoader(t, `{"all":[{"__typename":"Employee","id":1},{"__typename":"Employee","id":2}],"employees":[{"__typename":"Employee","id":1}],"employee":{"__typename":"Employee","id":2}}`)
	first := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"name":"one"},{"name":"two"}]}}`)}
	source := new(recordingDataSource)
	multi := twoEntryMultiFetch(nil)
	multi.Info = reuseInfo(nil)
	multi.DataSource = source
	for i := range multi.Input.Entries {
		multi.Input.Entries[i].Info = reuseInfo(reuseFields(EntityField{ResponseKey: "nickname", Selection: "name"}))
	}
	require.NoError(t, l.ResolveFetchNode(Parallel(reuseBatch(first, "all", reuseFields(EntityField{ResponseKey: "name", Selection: "name"})), Single(multi))))
	require.Equal(t, 1, first.calls)
	require.Equal(t, 0, source.calls)
	require.Equal(t, `"one"`, reuseData(l, "employees", "0", "nickname"))
	require.Equal(t, `"two"`, reuseData(l, "employee", "nickname"))
}

func TestEntityReuseParallelExcludedEntries(t *testing.T) {
	for _, test := range []struct {
		name, seed string
		calls      int
	}{
		{"empty", "{}", 0},
		{"unplanned", `{"employees":[{"__typename":"Employee","id":1}],"employee":{"__typename":"Employee","id":1}}`, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			l := reuseLoader(t, test.seed)
			source := &recordingDataSource{response: []byte(`{"data":{"f1":[{"name":"Ada"}],"f2":[{"name":"Lin"}]}}`)}
			multi := twoEntryMultiFetch(nil)
			multi.Info = reuseInfo(nil)
			multi.DataSource = source
			multi.Input.Entries[0].Info = reuseInfo(reuseFields(EntityField{ResponseKey: "name", Selection: "name"}))
			require.NoError(t, l.ResolveFetchNode(Parallel(Single(multi))))
			require.Equal(t, test.calls, source.calls)
			if test.calls == 0 {
				require.Equal(t, "{}", reuseData(l))
			} else {
				require.Equal(t, `"Ada"`, reuseData(l, "employees", "0", "name"))
				require.Equal(t, `"Lin"`, reuseData(l, "employee", "name"))
			}
		})
	}
}

func TestEntityReuseParallelFallbackFanout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := reuseLoader(t, `{"a":{"__typename":"Employee","id":1},"b":{"__typename":"Employee","id":1},"c":{"__typename":"Employee","id":1}}`)
		block := make(chan struct{})
		failure := errors.New("source failed")
		first := siblingFetch(parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
			<-block
			return nil, failure
		}), "a", "first")
		second := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"second":"two"}]}}`)}
		third := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"third":"three"}]}}`)}
		// Neither consumer can become a producer for the other.
		b := siblingFetch(second, "b", "second")
		c := siblingFetch(third, "c", "third")
		b.Item.Fetch.FetchInfo().EntityReuse.Selections[0].Produces = nil
		c.Item.Fetch.FetchInfo().EntityReuse.Selections[0].Produces = nil
		done := make(chan error, 1)
		go func() { done <- l.ResolveFetchNode(Parallel(first, b, c)) }()
		synctest.Wait()
		require.Zero(t, second.calls)
		require.Zero(t, third.calls)
		close(block)
		require.NoError(t, <-done)
		require.ErrorIs(t, l.subgraphErrors["products"], failure)
		require.Equal(t, 1, second.calls)
		require.Equal(t, 1, third.calls)
		require.Equal(t, `"two"`, reuseData(l, "b", "second"))
		require.Equal(t, `"three"`, reuseData(l, "c", "third"))
	})
}

func TestEntityReuseParallelOverlap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := reuseLoader(t, `{"a":{"__typename":"Employee","id":1},"b":{"__typename":"Employee","id":1},"c":{"__typename":"Employee","id":1},"d":{"__typename":"Employee","id":1}}`)
		block := make(chan struct{})
		first := parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
			<-block
			return []byte(`{"data":{"_entities":[{"name":"Sam","age":33}]}}`), nil
		})
		second := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"name":"Sam","title":"Engineer"}]}}`)}
		name := EntityField{ResponseKey: "name", Selection: "name"}
		age := EntityField{ResponseKey: "age", Selection: "age"}
		title := EntityField{ResponseKey: "title", Selection: "title"}
		a := reuseSingle(first, "a", reuseFields(name, age))
		b := reuseSingle(second, "b", reuseFields(name, title))
		third, fourth := new(recordingDataSource), new(recordingDataSource)
		c := reuseSingle(third, "c", reuseFields(name, age))
		d := reuseSingle(fourth, "d", reuseFields(name, title))
		// Give each operation a distinct input so that request deduplication
		// cannot hide a missed field match.
		for _, node := range []*FetchTreeNode{a, b, c, d} {
			node.Item.Fetch.(*EntityFetch).Input.Header = multiStaticTemplate(`{"query":"` + node.Item.ResponsePath + `","representations":[`)
		}
		done := make(chan error, 1)
		go func() { done <- l.ResolveFetchNode(Parallel(a, b, c, d)) }()
		synctest.Wait()
		require.Equal(t, 1, second.calls)
		require.Zero(t, third.calls)
		require.Zero(t, fourth.calls)
		require.Equal(t, `{"__typename":"Employee","id":1}`, reuseData(l, "c"))
		require.Equal(t, `"Engineer"`, reuseData(l, "d", "title"))
		close(block)
		require.NoError(t, <-done)
		require.Zero(t, third.calls)
		require.Equal(t, `{"__typename":"Employee","id":1,"name":"Sam","age":33}`, reuseData(l, "c"))
	})
}

func TestEntityReuseParallelPlanOrder(t *testing.T) {
	l := reuseLoader(t, `{"a":{"__typename":"Employee","id":1}}`)
	node := siblingFetch(new(recordingDataSource), "a", "first")
	p, err := l.preparePhase(node.Item)
	require.NoError(t, err)
	defer batchEntityToolPool.Put(p.res.tools)
	miss := p.res.reuse.misses[0]
	key := p.res.parallelKey(miss, miss.branch.Fields[0])
	age := EntityField{ResponseKey: "age", Selection: "age"}
	other := p.res.parallelKey(miss, age)
	partial, first, second := &entityDependency{}, &entityDependency{}, &entityDependency{}
	producers := parallelEntityProducers{key: {partial, first, second}, other: {first, second}}
	miss.branch.Fields = append(miss.branch.Fields, age)
	link := producers.match(p, l.entities)
	require.NotNil(t, link)
	require.NotNil(t, first.done)
	require.Equal(t, first.done, link.done)
	require.False(t, first.shared)
	require.Nil(t, partial.done)
	require.Nil(t, second.done)
	require.Equal(t, []entityFieldKey{key, other}, link.keys)
	producers[other] = []*entityDependency{{}}
	require.Nil(t, producers.match(p, l.entities))
	p.res.reuse.misses[0].branch = nil
	require.Nil(t, producers.match(p, l.entities))
	p.res.reuse.misses = nil
	require.Nil(t, producers.match(p, l.entities))
	p.multiEntries = []preparedMultiEntry{{res: &result{fetchSkipped: true}}}
	require.Nil(t, producers.match(p, l.entities))
}

func TestEntityReuseParallelNoConsumer(t *testing.T) {
	l := reuseLoader(t, `{"a":{"__typename":"Employee","id":1}}`)
	node := siblingFetch(new(recordingDataSource), "a", "first")
	p, err := l.preparePhase(node.Item)
	require.NoError(t, err)
	defer batchEntityToolPool.Put(p.res.tools)
	other := siblingFetch(new(recordingDataSource), "b", "second")
	other.Item.Fetch.FetchInfo().DataSourceID = "another"
	unplanned := siblingFetch(new(recordingDataSource), "b", "second")
	unplanned.Item.Fetch.FetchInfo().EntityReuse = nil
	partial := reuseSingle(new(recordingDataSource), "b", reuseFields(EntityField{ResponseKey: "name", Selection: "name"}, EntityField{ResponseKey: "age", Selection: "age"}))
	for _, later := range [][]*FetchTreeNode{nil, {nil, Sequence(node), {}, other, unplanned, partial, Single(twoEntryMultiFetch(nil))}} {
		var producers parallelEntityProducers
		require.Zero(t, testing.AllocsPerRun(10, func() { producers.connect(p, later, l.entities) }))
		require.Nil(t, producers)
		require.Nil(t, p.res.reuse.dependency)
	}
	// If there is a consumer, register only the fields that survived pruning.
	branch := p.res.reuse.misses[0].branch
	branch.Fields = append(branch.Fields, EntityField{ResponseKey: "unused", Selection: "unused"})
	var producers parallelEntityProducers
	producers.connect(p, []*FetchTreeNode{siblingFetch(new(recordingDataSource), "b", "second")}, l.entities)
	require.Len(t, producers, 1)
	require.True(t, p.res.reuse.dependency.producer)
	key := p.res.parallelKey(p.res.reuse.misses[0], branch.Fields[0])
	require.Len(t, producers[key], 1)
	require.Same(t, p.res.reuse.dependency, producers[key][0])
	require.Nil(t, p.res.reuse.dependency.done)
}

func TestEntityReuseParallelMultiProducer(t *testing.T) {
	l := reuseLoader(t, `{"employees":[{"__typename":"Employee","id":1}],"employee":{"__typename":"Employee","id":2},"all":[{"__typename":"Employee","id":2},{"__typename":"Employee","id":1}]}`)
	source := &recordingDataSource{response: []byte(`{"data":{"f1":[{"name":"Sam"}],"f2":[{"name":"Kim"}]}}`)}
	multi := twoEntryMultiFetch(nil)
	multi.Info = reuseInfo(nil)
	multi.DataSource = source
	for i := range multi.Input.Entries {
		multi.Input.Entries[i].Info = reuseInfo(reuseFields(EntityField{ResponseKey: "name", Selection: "name"}))
	}
	unused := new(recordingDataSource)
	batch := reuseBatch(unused, "all", reuseFields(EntityField{ResponseKey: "label", Selection: "name"}))
	require.NoError(t, l.ResolveFetchNode(Parallel(Single(multi), batch)))
	require.Equal(t, 1, source.calls)
	require.Zero(t, unused.calls)
	require.Equal(t, `[{"__typename":"Employee","id":2,"label":"Kim"},{"__typename":"Employee","id":1,"label":"Sam"}]`, reuseData(l, "all"))
}

func TestEntityReuseParallelMultiMixed(t *testing.T) {
	for _, cached := range []bool{false, true} {
		l := reuseLoader(t, `{"seed":{"__typename":"Employee","id":1},"employees":[{"__typename":"Employee","id":1}],"employee":{"__typename":"Employee","id":2},"other":{"__typename":"Employee","id":2}}`)
		multi := twoEntryMultiFetch(nil)
		multi.Info = reuseInfo(nil)
		unused := new(recordingDataSource)
		multi.DataSource = unused
		for i := range multi.Input.Entries {
			multi.Input.Entries[i].Info = reuseInfo(reuseFields(EntityField{ResponseKey: "label", Selection: "name"}))
		}
		if cached {
			seed := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"name":"Sam"}]}}`)}
			require.NoError(t, l.ResolveFetchNode(siblingFetch(seed, "seed", "name")))
		} else {
			multi.Input.Entries[0].Item.FetchPath = []FetchItemPathElement{ArrayPath("absent")}
			multi.Input.Entries[0].Info = reuseInfo(nil)
		}
		producer := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"name":"Kim"}]}}`)}
		require.NoError(t, l.ResolveFetchNode(Parallel(siblingFetch(producer, "other", "name"), Single(multi))))
		require.Zero(t, unused.calls)
		require.Equal(t, 1, producer.calls)
		require.Equal(t, `"Kim"`, reuseData(l, "employee", "label"))
		if cached {
			require.Equal(t, `"Sam"`, reuseData(l, "employees", "0", "label"))
		} else {
			require.Equal(t, `{"__typename":"Employee","id":1}`, reuseData(l, "employees", "0"))
		}
	}
}

func TestEntityReuseParallelMultiPartialProducer(t *testing.T) {
	l := reuseLoader(t, `{"employees":[{"__typename":"Employee","id":1}],"employee":{"__typename":"Employee","id":2},"other":{"__typename":"Employee","id":2}}`)
	source := &recordingDataSource{response: []byte(`{"data":{"f1":[{"title":"Engineer"}],"f2":[{"name":"Sam"}]}}`)}
	multi := twoEntryMultiFetch(nil)
	multi.Info = reuseInfo(nil)
	multi.DataSource = source
	multi.Input.Entries[1].Info = reuseInfo(reuseFields(EntityField{ResponseKey: "name", Selection: "name"}))
	unused := new(recordingDataSource)
	require.NoError(t, l.ResolveFetchNode(Parallel(Single(multi), siblingFetch(unused, "other", "label"))))
	require.Zero(t, unused.calls)
	require.Equal(t, `"Sam"`, reuseData(l, "other", "label"))
	require.Equal(t, `"Engineer"`, reuseData(l, "employees", "0", "title"))
}

func TestEntityReuseParallelIncompleteKey(t *testing.T) {
	l := reuseLoader(t, `{"a":{"__typename":"Employee","id":1},"b":{"__typename":"Employee","id":1}}`)
	first := siblingFetch(&recordingDataSource{response: []byte(`{"data":{"_entities":[{"name":"first"}]}}`)}, "a", "name")
	first.Item.Fetch.FetchInfo().EntityReuse.Selections[0].Key[0].Name = "missing"
	second := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"label":"second"}]}}`)}
	require.NoError(t, l.ResolveFetchNode(Parallel(first, siblingFetch(second, "b", "label"))))
	require.Equal(t, 1, second.calls)
	require.Equal(t, `"second"`, reuseData(l, "b", "label"))
}

func TestEntityReuseParallelSignal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := reuseLoader(t, `{"a":{"__typename":"Employee","id":1},"b":{"__typename":"Employee","id":1}}`)
		p, err := l.preparePhase(siblingFetch(nil, "a", "name").Item)
		require.NoError(t, err)
		defer batchEntityToolPool.Put(p.res.tools)
		miss := p.res.reuse.misses[0]
		key := p.res.parallelKey(miss, miss.branch.Fields[0])
		producer := &entityDependency{producer: true}
		producers := parallelEntityProducers{key: {producer}}
		signal := make(chan struct{}, 1)
		l.entities.signal = signal
		waiter := producers.match(p, l.entities)
		require.Equal(t, signal, waiter.done)
		require.Nil(t, l.entities.signal)
		require.False(t, producer.shared)
		require.Empty(t, waiter.done)

		second := producers.match(p, l.entities)
		require.True(t, producer.shared)
		require.Equal(t, waiter.done, second.done)
		l.finishEntityProducer(producer)
		for _, link := range []*entityDependency{waiter, second} {
			_, ok := <-link.done
			require.False(t, ok)
			p.res.reuse.dependency = link
			l.retryEntityReuse(p, ok)
			require.Nil(t, l.entities.signal)
		}
	})
}

func TestEntityReuseParallelSignalAfterRetry(t *testing.T) {
	l := reuseLoader(t, `{"a":{"__typename":"Employee","id":1},"b":{"__typename":"Employee","id":1},"c":{"__typename":"Employee","id":2},"d":{"__typename":"Employee","id":2}}`)
	pair := func(a, b string) *FetchTreeNode {
		return Parallel(
			siblingFetch(FakeDataSource(`{"data":{"_entities":[{"name":"Lin"}]}}`), a, "name"),
			siblingFetch(nil, b, "nick"),
		)
	}
	require.NoError(t, l.ResolveFetchNode(pair("a", "b")))
	ch := l.entities.signal
	require.NotNil(t, ch)
	require.Equal(t, 1, cap(ch))
	require.Empty(t, ch)
	require.NoError(t, l.ResolveFetchNode(pair("c", "d")))
	require.Equal(t, ch, l.entities.signal)
	require.Empty(t, ch)
	require.Equal(t, `"Lin"`, reuseData(l, "b", "nick"))
	require.Equal(t, `"Lin"`, reuseData(l, "d", "nick"))
}

func TestEntityReuseParallelCancelledSignal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := reuseLoader(t, `{"a":{"__typename":"Employee","id":1}}`)
		p, err := l.preparePhase(siblingFetch(nil, "a", "name").Item)
		require.NoError(t, err)
		miss := p.res.reuse.misses[0]
		key := p.res.parallelKey(miss, miss.branch.Fields[0])
		producer := &entityDependency{producer: true}
		producers := parallelEntityProducers{key: {producer}}
		p.res.reuse.dependency = producers.match(p, l.entities)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		require.NoError(t, l.resolvePrepared(ctx, p))
		require.ErrorIs(t, p.res.err, context.Canceled)
		require.Nil(t, l.entities.signal)
		l.finishEntityProducer(producer)
		require.Len(t, producer.done, 1)
		require.Nil(t, l.entities.signal)
	})
}

// Pause the last consumer inside startParallel, before it joins the first waiter.
type registrationRenderer struct {
	VariableRenderer

	registering chan struct{}
	returned    chan struct{}
}

func (r registrationRenderer) RenderVariable(ctx context.Context, data *astjson.Value, out io.Writer) error {
	close(r.registering)
	<-r.returned
	return r.VariableRenderer.RenderVariable(ctx, data, out)
}

func TestEntityReuseParallelProducerDuringRegistration(t *testing.T) {
	for _, mode := range []string{"return", "exit"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := reuseLoader(t, `{"a":{"__typename":"Employee","id":1},"b":{"__typename":"Employee","id":1},"c":{"__typename":"Employee","id":1}}`)
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				l.ctx = NewContext(ctx)
				registering, returned := make(chan struct{}), make(chan struct{})
				producer := siblingFetch(parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
					defer close(returned)
					if mode == "exit" {
						// Skip the normal merge, which also takes the data lock.
						<-registering
						runtime.Goexit()
					}
					return []byte(`{"data":{"_entities":[{"name":"Ada"}]}}`), nil
				}), "a", "name")
				second := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"second":"B"}]}}`)}
				third := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"third":"C"}]}}`)}
				b, c := siblingFetch(second, "b", "second"), siblingFetch(third, "c", "third")
				b.Item.Fetch.FetchInfo().EntityReuse.Selections[0].Produces = nil
				c.Item.Fetch.FetchInfo().EntityReuse.Selections[0].Produces = nil
				item := &c.Item.Fetch.(*EntityFetch).Input.Item.Segments[0]
				item.Renderer = registrationRenderer{item.Renderer, registering, returned}

				require.NoError(t, l.ResolveFetchNode(Parallel(producer, b, c)))
				require.NoError(t, ctx.Err())
				require.Nil(t, l.entities.signal)
				if mode == "exit" {
					require.Equal(t, 1, second.calls)
					require.Equal(t, 1, third.calls)
					require.Equal(t, `"B"`, reuseData(l, "b", "second"))
					require.Equal(t, `"C"`, reuseData(l, "c", "third"))
				} else {
					require.Zero(t, second.calls)
					require.Zero(t, third.calls)
					require.Equal(t, `"Ada"`, reuseData(l, "b", "second"))
					require.Equal(t, `"Ada"`, reuseData(l, "c", "third"))
				}
			})
		})
	}
}
