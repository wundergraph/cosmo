package resolve

import (
	"bytes"
	"io"
	"math"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

func TestSinglePassBufferLimits(t *testing.T) {
	require.Equal(t, 64, cap(New(t.Context(), ResolverOptions{MaxConcurrency: 128}).responseBufferPool.small))
	p := &New(t.Context(), ResolverOptions{MaxConcurrency: 1}).responseBufferPool
	require.Equal(t, 1, cap(p.small))
	buf := p.acquire(0)
	require.Equal(t, 4096, buf.Cap())
	buf.WriteString("previous")
	p.release(buf)
	p.release(&bytes.Buffer{})
	require.Len(t, p.small, 1)
	reused := p.acquire(128 << 10)
	require.Same(t, buf, reused)
	require.Zero(t, reused.Len())

	boundary := bytes.NewBuffer(make([]byte, 0, 256<<10-1))
	p.release(boundary)
	for _, tc := range []struct{ size, capacity int }{
		{128<<10 + 1, 256 << 10},
		{256<<10 - 256, 256 << 10},
		{256<<10 - 255, 512 << 10},
		{512<<10 - 256, 512 << 10},
		{512<<10 - 255, 1 << 20},
		{1 << 20, 2 << 20},
		{2 << 20, 4 << 20},
		{math.MaxInt, 4 << 20},
	} {
		got := p.acquire(tc.size)
		require.Zero(t, got.Len())
		require.Equal(t, tc.capacity, got.Cap())
	}
	export := p.acquire(5 << 20)
	n, err := export.Write(make([]byte, 5<<20))
	require.NoError(t, err)
	require.Equal(t, 5<<20, n)
	p.release(export)
	require.Zero(t, p.large.bytes)
	require.Nil(t, p.large.timer)
	require.Same(t, boundary, p.acquire(0))

	for _, capacity := range []int{256 << 10, 288 << 10, 448 << 10} {
		grown := bytes.NewBuffer(make([]byte, 230<<10, capacity))
		p.release(grown)
		require.Empty(t, p.small)
		require.Same(t, grown, p.acquire(230<<10))
		require.Zero(t, grown.Len())
	}
}

func TestResponseSizeEstimate(t *testing.T) {
	for _, warm := range []bool{true, false} {
		name := "partial"
		if warm {
			name = "warm"
		}
		t.Run(name, func(t *testing.T) {
			l := Loader{}
			l.Init(NewContext(t.Context()), nil)
			defer l.Free()
			values := [][]byte{[]byte(`{"x":"` + strings.Repeat("x", 300<<10) + `"}`), []byte(`{"x":"short"}`)}
			prepared := &preparedFetch{
				res: &result{responseCacheHit: warm},
				multiEntries: []preparedMultiEntry{{
					entry: &MultiEntityFetchEntry{Alias: "warm"}, res: &result{}, cachedValues: values,
				}},
			}
			if warm {
				_, err := l.serveCachedEntriesWithoutResponse(prepared)
				require.NoError(t, err)
			} else {
				prepared.res.out = []byte(`{"data":{"cold":[{"x":"cold"}]}}`)
				prepared.multiEntries = append(prepared.multiEntries, preparedMultiEntry{entry: &MultiEntityFetchEntry{Alias: "cold"}, res: &result{}})
				response, ok := l.parseMultiEntityResponse(prepared.res)
				require.True(t, ok)
				require.NoError(t, l.applyParsedResponseToEntries(prepared, response))
			}
			for _, entry := range prepared.multiEntries {
				_, err := entry.res.parsedResponse(&l)
				require.NoError(t, err)
			}
			require.Equal(t, len(values[0])+len(values[1])+len(prepared.res.out), l.responseBytes)
		})
	}

	var l Loader
	res := &result{out: []byte(`{"a":1}`)}
	for range 2 {
		_, err := res.parsedResponse(&l)
		require.NoError(t, err)
	}
	require.Equal(t, 7, l.responseBytes)
	batch := &result{out: []byte(`{"b":2,"c":3}`)}
	doc, ok := l.parseMultiEntityResponse(batch)
	require.True(t, ok)
	entry := &result{multi: &multiEntryMergeConfig{response: doc}, out: batch.out}
	_, err := entry.parsedResponse(&l)
	require.NoError(t, err)
	require.Equal(t, 20, l.responseBytes)
	bad := &result{out: []byte("{")}
	_, err = bad.parsedResponse(&l)
	require.Error(t, err)
	_, ok = l.parseMultiEntityResponse(bad)
	require.False(t, ok)
	require.Equal(t, 20, l.responseBytes)
	l.countResponseBytes(math.MaxInt)
	require.Equal(t, 4<<20, l.responseBytes)
	l.countResponseBytes(100)
	require.Equal(t, 4<<20, l.responseBytes)
	l.Init(NewContext(t.Context()), nil)
	require.Zero(t, l.responseBytes)
	l.countResponseBytes(123)
	l.Free()
	require.Zero(t, l.responseBytes)
}

func TestResponseSizeReset(t *testing.T) {
	r := NewResolvable(nil, ResolvableOptions{})
	r.responseBytes = 1 << 20
	r.Reset()
	require.Zero(t, r.responseBytes)
	r.responseBytes = 2 << 20
	ctx := NewContext(t.Context())
	ctx.ExecutionOptions.SkipLoader = true
	require.NoError(t, r.Init(ctx, nil, ast.OperationTypeQuery))
	require.Zero(t, r.responseBytes)
}

func (g *bufferGeneration) class(size int) []*bytes.Buffer {
	return g[slices.Index(largeBufferSizes[:], size)]
}

func TestLargeBufferGrownCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p responseBufferPool
		const capacity = 680 << 10
		grown := bytes.NewBuffer(make([]byte, 600<<10, capacity))
		p.release(grown)
		require.Equal(t, capacity, p.large.bytes)
		require.Same(t, grown, p.acquire(320<<10))
		require.Zero(t, grown.Len())
		require.Zero(t, p.large.bytes)
		p.release(grown)
		require.Equal(t, 1<<20, p.acquire(700<<10).Cap())
		time.Sleep(10 * time.Second)
		synctest.Wait()
		p.large.mu.Lock()
		defer p.large.mu.Unlock()
		require.Zero(t, p.large.bytes)
		require.Nil(t, p.large.timer)
		require.Empty(t, p.large.previous.class(512<<10))
		require.Nil(t, p.large.recent.class(512 << 10)[:1][0])
	})
}

func TestLargeBufferBorrowing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p responseBufferPool
		var burst [16]*bytes.Buffer
		run := func(size int) {
			for i := range burst {
				burst[i] = p.acquire(size)
			}
			for _, buf := range burst {
				buf.Write(buf.AvailableBuffer()[:size])
				p.release(buf)
			}
		}
		run(3 << 20)
		require.Equal(t, 64<<20, p.large.bytes)
		for range 10 {
			run(300 << 10)
			time.Sleep(time.Second)
			synctest.Wait()
		}
		run(300 << 10)
		p.large.mu.Lock()
		defer p.large.mu.Unlock()
		require.Empty(t, p.large.previous.class(4<<20))
		require.Empty(t, p.large.recent.class(4<<20))
		require.Len(t, p.large.recent.class(512<<10), 16)
		require.Equal(t, 8<<20, p.large.bytes)
	})
}

func TestLargeBufferHeldAcrossRotations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p responseBufferPool
		one, two := p.acquire(3<<20), p.acquire(3<<20)
		p.release(one)
		p.release(two)
		borrowed := p.acquire(300 << 10)
		require.Equal(t, 4<<20, borrowed.Cap())
		time.Sleep(10 * time.Second)
		synctest.Wait()
		p.release(borrowed)
		p.large.mu.Lock()
		defer p.large.mu.Unlock()
		require.Zero(t, p.large.bytes)
		require.Nil(t, p.large.timer)
	})
}

func TestLargeBufferGenerations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p responseBufferPool
		inspect := func(check func()) {
			p.large.mu.Lock()
			defer p.large.mu.Unlock()
			check()
		}
		first, second := p.acquire(700<<10), p.acquire(700<<10)
		p.release(first)
		time.Sleep(5 * time.Second)
		synctest.Wait()
		inspect(func() {
			require.Same(t, first, p.large.previous.class(1 << 20)[0])
		})
		second.Write(second.AvailableBuffer()[:700<<10])
		large := p.acquire(3 << 20)
		p.release(large)
		p.release(second)
		inspect(func() {
			require.Equal(t, 6<<20, p.large.bytes)
		})
		require.Same(t, second, p.acquire(300<<10))
		inspect(func() {
			require.Nil(t, p.large.recent.class(1 << 20)[:1][0])
		})
		require.Same(t, first, p.acquire(300<<10))
		inspect(func() {
			require.Nil(t, p.large.previous.class(1 << 20)[:1][0])
			require.Equal(t, 4<<20, p.large.bytes)
		})
		time.Sleep(5 * time.Second)
		synctest.Wait()
		inspect(func() {
			require.Same(t, large, p.large.previous.class(4 << 20)[0])
		})
		first.Write(first.AvailableBuffer()[:700<<10])
		p.release(first)
		time.Sleep(5 * time.Second)
		synctest.Wait()
		inspect(func() {
			require.Equal(t, 1<<20, p.large.bytes)
			require.Nil(t, p.large.recent.class(4 << 20)[:1][0])
			require.Empty(t, p.large.previous.class(4<<20))
			require.Same(t, first, p.large.previous.class(1 << 20)[0])
		})
		time.Sleep(5 * time.Second)
		synctest.Wait()
		inspect(func() {
			require.Zero(t, p.large.bytes)
			require.Nil(t, p.large.timer)
			require.Empty(t, p.large.previous.class(1<<20))
		})
		second.Write(second.AvailableBuffer()[:700<<10])
		p.release(second)
		inspect(func() {
			require.NotNil(t, p.large.timer)
		})
		require.Same(t, second, p.acquire(700<<10))
		time.Sleep(5 * time.Second)
		synctest.Wait()
		inspect(func() {
			require.Nil(t, p.large.timer)
		})
	})
}

func TestLargeBufferBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p responseBufferPool
		extra := p.acquire(300 << 10)
		for range 16 {
			p.release(bytes.NewBuffer(make([]byte, 0, 4<<20)))
		}
		p.release(bytes.NewBuffer(make([]byte, 0, 512<<10)))
		p.large.mu.Lock()
		used, small := p.large.bytes, len(p.large.recent.class(512<<10))
		p.large.mu.Unlock()
		require.Equal(t, 64<<20, used)
		require.Zero(t, small)
		time.Sleep(5 * time.Second)
		synctest.Wait()
		p.release(p.acquire(300 << 10))
		p.release(extra)
		p.large.mu.Lock()
		defer p.large.mu.Unlock()
		require.Equal(t, 60<<20+512<<10, p.large.bytes)
		require.Len(t, p.large.previous.class(4<<20), 15)
		require.Nil(t, p.large.previous.class(4 << 20)[:16][15])
		require.Same(t, extra, p.large.recent.class(512 << 10)[0])
	})
}

func TestSinglePassLargeArenaResponse(t *testing.T) {
	r := New(t.Context(), ResolverOptions{MaxConcurrency: 1})
	ctx := NewContext(t.Context())
	value := strings.Repeat("x", 2<<20)
	response := &GraphQLResponse{
		Info:    &GraphQLResponseInfo{OperationType: ast.OperationTypeQuery},
		Fetches: simpleFetch(`{"x":"` + value + `"}`),
		Data: &Object{Fields: []*Field{{
			Name: []byte("alias"), Value: &String{Path: []string{"x"}},
		}}},
	}
	want := `{"data":{"alias":"` + value + `"}}`
	small := r.responseBufferPool.acquire(0)
	r.responseBufferPool.release(small)
	buf := r.responseBufferPool.acquire(len(value))
	backing := &buf.AvailableBuffer()[:1][0]
	r.responseBufferPool.release(buf)
	for range 2 {
		var out bytes.Buffer
		_, err := r.ArenaResolveGraphQLResponse(ctx, response, &out)
		require.NoError(t, err)
		require.Equal(t, want, out.String())
		reused := r.responseBufferPool.acquire(len(value))
		require.Same(t, buf, reused)
		require.Zero(t, reused.Len())
		require.Same(t, backing, &reused.AvailableBuffer()[:1][0])
		r.responseBufferPool.release(reused)
	}
	require.Same(t, small, r.responseBufferPool.acquire(0))
	require.Equal(t, 4096, small.Cap())
}

func TestSinglePassBufferLifetime(t *testing.T) {
	r := New(t.Context(), ResolverOptions{MaxConcurrency: 1})
	ctx := NewContext(t.Context())
	response := &GraphQLResponse{
		Info:    &GraphQLResponseInfo{OperationType: ast.OperationTypeQuery},
		Fetches: simpleFetch(`{"x":"original"}`),
		Data: &Object{Fields: []*Field{{
			Name: []byte("x"), Value: &String{Path: []string{"x"}}, Info: &FieldInfo{Name: "x"},
		}}},
	}
	const want = `{"data":{"x":"original"}}`
	leader, follower := newBlockingWriter(), newBlockingWriter()
	defer leader.Release()
	defer follower.Release()
	start := func(ctx *Context, w io.Writer) <-chan error {
		done := make(chan error, 1)
		go func() {
			_, err := r.ArenaResolveGraphQLResponse(ctx, response, w)
			done <- err
		}()
		return done
	}
	wait := func(w *blockingWriter) {
		t.Helper()
		select {
		case <-w.Ready():
		case <-time.After(5 * time.Second):
			t.Fatal("response write did not start")
		}
	}
	leaderDone := start(ctx, leader)
	wait(leader)
	require.Empty(t, r.responseBufferPool.small)
	followerDone := start(NewContext(t.Context()), follower)
	waitForFollowerCount(t, r, 1)
	leader.Release()
	require.NoError(t, <-leaderDone)
	require.Equal(t, want, leader.String())
	wait(follower)
	require.Len(t, r.responseBufferPool.small, 1)

	// The leader's storage can now be overwritten while the follower is
	// still using its own copy.
	buf := r.responseBufferPool.acquire(0)
	buf.WriteString("overwritten")
	follower.Release()
	require.NoError(t, <-followerDone)
	require.Equal(t, want, follower.String())
	r.responseBufferPool.release(buf)

	ctx.SetFieldValueRenderer(&deferTestFieldRenderer{errOnField: "x"})
	var out bytes.Buffer
	_, err := r.ArenaResolveGraphQLResponse(ctx, response, &out)
	require.EqualError(t, err, "field renderer error on x")
	require.Empty(t, out.String())
	require.Len(t, r.responseBufferPool.small, 1)
	ctx.SetFieldValueRenderer(nil)
	_, err = r.ArenaResolveGraphQLResponse(ctx, response, failOnTokenWriter{token: want, err: io.ErrClosedPipe})
	require.ErrorIs(t, err, io.ErrClosedPipe)
	require.Len(t, r.responseBufferPool.small, 1)
	require.Same(t, buf, r.responseBufferPool.acquire(0))
}

func TestLargeBufferWriteLifetime(t *testing.T) {
	r := New(t.Context(), ResolverOptions{MaxConcurrency: 2})
	const size = 300 << 10
	body := `{"data":{"field":"` + strings.Repeat("x", size) + `"}}`
	response, _ := gcTestResponse(FakeDataSource(body))
	first := r.responseBufferPool.acquire(size)
	r.responseBufferPool.release(first)
	w := newBlockingWriter()
	defer w.Release()
	done := make(chan error, 1)
	go func() {
		_, err := r.ArenaResolveGraphQLResponse(NewContext(t.Context()), response, w)
		done <- err
	}()
	select {
	case <-w.Ready():
	case <-time.After(5 * time.Second):
		t.Fatal("response write did not start")
	}
	next := r.responseBufferPool.acquire(size)
	require.NotSame(t, first, next)
	next.WriteString("next response")
	w.Release()
	require.NoError(t, <-done)
	require.Equal(t, body, w.String())
	require.Same(t, first, r.responseBufferPool.acquire(size))
}

type pooledResponseWriter struct {
	t       *testing.T
	want    string
	backing *byte
}

func (w *pooledResponseWriter) Write(data []byte) (int, error) {
	require.Equal(w.t, w.want, string(data))
	if w.backing != nil {
		require.Same(w.t, w.backing, &data[0])
	}
	return len(data), nil
}

func (w *pooledResponseWriter) checkPool(p *responseBufferPool) {
	w.t.Helper()
	p.large.mu.Lock()
	for _, list := range p.large.recent {
		for _, buf := range list {
			if buf.Cap() >= len(w.want) {
				w.backing = &buf.AvailableBuffer()[:1][0]
			}
		}
	}
	p.large.mu.Unlock()
	require.NotNil(w.t, w.backing)
	// Isolate output allocations from fetching and parsing. The next
	// resolve must write to this same backing array.
	require.Zero(w.t, testing.AllocsPerRun(10, func() {
		buf := p.acquire(len(w.want))
		buf.WriteString(w.want)
		p.release(buf)
	}))
}

func TestLargeBufferTwoPassStrings(t *testing.T) {
	ctx := t.Context()
	root := &Object{Fields: []*Field{{Name: []byte("x"), Value: &String{Path: []string{"x"}}}}}
	data := `{"x":"` + strings.Repeat("a", 230<<10) + `\"\n\\"}`
	r := NewResolvable(nil, ResolvableOptions{EnableCostControl: true})
	require.NoError(t, r.Init(NewContext(ctx), []byte(data), ast.OperationTypeQuery))
	var out bytes.Buffer
	out.Grow(256 << 10)
	out.WriteString("prefix")
	require.NoError(t, r.Resolve(ctx, root, nil, &out))
	require.Equal(t, `prefix{"data":`+data+`}`, out.String())
	require.Zero(t, cap(r.marshalBuf), "a fitting string should use the pooled output directly")

	// The unescaped value fits exactly, but the encoded string has to grow.
	size := len(`{"data":{"x":""`) + len(r.data.GetStringBytes("x"))
	tight := bytes.NewBuffer(make([]byte, 0, size))
	require.NoError(t, r.Resolve(ctx, root, nil, tight))
	require.Equal(t, `{"data":`+data+`}`, tight.String())
}

func TestLargeBufferSharedList(t *testing.T) {
	for _, name := range []string{"single-pass", "two-pass"} {
		t.Run(name, func(t *testing.T) {
			r, plan, body := sharedListResponse(t, name == "two-pass")
			ctx := NewContext(t.Context())
			ctx.ExecutionOptions.DisableInboundRequestDeduplication = true
			w := &pooledResponseWriter{t: t, want: body}
			_, err := r.ArenaResolveGraphQLResponse(ctx, plan, w)
			require.NoError(t, err)
			w.checkPool(&r.responseBufferPool)
			_, err = r.ArenaResolveGraphQLResponse(ctx, plan, w)
			require.NoError(t, err)
		})
	}
}

func TestLargeBufferExpansion(t *testing.T) {
	for _, size := range []int{48, 64, 120, 300} {
		t.Run(strconv.Itoa(size)+"KiB", func(t *testing.T) {
			r := New(t.Context(), ResolverOptions{MaxConcurrency: 1})
			ctx := NewContext(t.Context())
			plan := expandedResponse(size << 10)
			value := strings.Repeat("x", size<<10)
			want := `{"data":{"field":"` + value + `","a":"` + value + `","b":"` + value + `","c":"` + value + `","d":"` + value + `"}}`
			w := &pooledResponseWriter{t: t, want: want}
			run := func() {
				_, err := r.ArenaResolveGraphQLResponse(ctx, plan, w)
				require.NoError(t, err)
				require.Equal(t, uint32(len(want)), plan.expandedSize.Load())
			}
			run()
			run()
			w.checkPool(&r.responseBufferPool)
			run()
			plan.Data.Fields = plan.Data.Fields[:1]
			_, err := r.ArenaResolveGraphQLResponse(ctx, plan, io.Discard)
			require.NoError(t, err)
			require.Zero(t, plan.expandedSize.Load())
		})
	}
}

func TestLargeBufferSnapshot(t *testing.T) {
	r := New(t.Context(), ResolverOptions{MaxConcurrency: 1})
	ctx := NewContext(t.Context())
	a := r.resolveArenaPool.Acquire(ctx.Request.ID)
	r.resolveArenaPool.Release(a)
	body := `{"data":{"field":"` + strings.Repeat("x", 300<<10) + `"}}`
	plan, _ := gcTestResponse(FakeDataSource(body))
	var out bytes.Buffer
	_, err := r.ArenaResolveGraphQLResponse(ctx, plan, &out)
	require.NoError(t, err)
	require.Equal(t, body, out.String())
	require.Positive(t, a.Arena.Peak())
	require.Less(t, a.Arena.Peak(), len(body))
}

func TestLargeBufferSnapshotLifetime(t *testing.T) {
	r := New(t.Context(), ResolverOptions{MaxConcurrency: 1})
	ctx := NewContext(t.Context())
	a := r.resolveArenaPool.Acquire(ctx.Request.ID)
	defer r.resolveArenaPool.Release(a)
	resolvable := NewResolvable(a.Arena, ResolvableOptions{})
	require.NoError(t, resolvable.Init(ctx, nil, ast.OperationTypeQuery))
	value := strings.Repeat("x", 64<<10)
	const prefix = `{"data":{"field":"`
	source := FakeDataSource(prefix + value + `"}}`)
	response, fetch := gcTestResponse(source)
	body, err := r.loadResponseData(resolvable, response, nil, true)
	require.NoError(t, err)
	require.Equal(t, source.data, body)
	require.NotSame(t, &body[0], &source.data[0])
	require.Same(t, &body[len(prefix)], &resolvable.data.GetStringBytes("field")[0])
	l := <-r.loaderPool
	require.False(t, l.retainBody)
	require.Nil(t, l.responseBody)
	r.loaderPool <- l

	// No request-local data can depend on the source or the pooled loader.
	clear(source.data)
	runtime.GC()
	var out bytes.Buffer
	require.NoError(t, resolvable.Resolve(ctx.ctx, response.Data, response.Fetches, &out))
	require.Equal(t, prefix+value+`"}}`, out.String())
	runtime.KeepAlive(body)

	// A query that finishes without followers still owns its snapshot.
	fetch.Info.OperationType = ast.OperationTypeQuery
	fetch.DataSource = FakeDataSource(out.String())
	require.NoError(t, resolvable.Init(ctx, nil, ast.OperationTypeQuery))
	alone, err := r.loadResponseData(resolvable, response, nil, true)
	require.NoError(t, err)
	require.Len(t, alone, out.Len())
	require.Same(t, &alone[len(prefix)], &resolvable.data.GetStringBytes("field")[0])

	// A follower joined during the load. Keep the arena copy for shared replies.
	joinResponseFetch(t, r, response)
	require.NoError(t, resolvable.Init(ctx, nil, ast.OperationTypeQuery))
	shared, err := r.loadResponseData(resolvable, response, nil, true)
	require.NoError(t, err)
	require.Nil(t, shared)
	require.Equal(t, value, string(resolvable.data.GetStringBytes("field")))
}

func TestLargeBufferSnapshotSelection(t *testing.T) {
	a := arena.NewMonotonicArena()
	defer a.Release()
	l := Loader{jsonArena: a, retainBody: true}
	resultOfSize := func(size int) *result {
		return &result{privateBody: true, out: []byte(`"` + strings.Repeat("x", size-2) + `"`)}
	}
	bad := resultOfSize(64 << 10)
	bad.out[0] = '{'
	_, err := bad.parsedResponse(&l)
	require.Error(t, err)
	require.Nil(t, l.responseBody)
	require.Zero(t, l.responseBytes)

	small := resultOfSize(32 << 10)
	_, err = small.parsedResponse(&l)
	require.NoError(t, err)
	require.Nil(t, l.responseBody)
	first := resultOfSize(32<<10 + 1)
	_, err = first.parsedResponse(&l)
	require.NoError(t, err)
	second := resultOfSize(64 << 10)
	parsed, err := second.parsedResponse(&l)
	require.NoError(t, err)
	require.Same(t, &first.out[0], &l.responseBody[0])
	require.NotSame(t, &second.out[1], &parsed.GetStringBytes()[0])
	require.Equal(t, len(small.out)+len(first.out)+len(second.out), l.responseBytes)

	// Init may be called directly without returning the loader to the pool.
	l.Init(NewContext(t.Context()), nil)
	require.Nil(t, l.responseBody)
	next := resultOfSize(64 << 10)
	parsed, err = next.parsedResponse(&l)
	require.NoError(t, err)
	require.Same(t, &next.out[1], &parsed.GetStringBytes()[0])
}
