package resolve

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

func TestSinglePassBufferLimits(t *testing.T) {
	require.Equal(t, 64, cap(New(t.Context(), ResolverOptions{MaxConcurrency: 128}).responseBufferPool))
	p := New(t.Context(), ResolverOptions{MaxConcurrency: 1}).responseBufferPool
	require.Equal(t, 1, cap(p))
	buf := p.acquire()
	require.Equal(t, 4096, buf.Cap())
	buf.WriteString("previous")
	p.release(buf)
	p.release(&bytes.Buffer{})
	require.Len(t, p, 1)
	reused := p.acquire()
	require.Same(t, buf, reused)
	require.Zero(t, reused.Len())

	boundary := bytes.NewBuffer(make([]byte, 0, 2<<20))
	p.release(boundary)
	require.Len(t, p, 1)
	entry := <-p
	require.Same(t, boundary, entry.small)
	p <- entry
	require.Same(t, boundary, p.acquire())

	large := bytes.NewBuffer(make([]byte, 1, (2<<20)+1))
	p.release(large)
	require.Len(t, p, 1)
	entry = <-p
	require.Nil(t, entry.small)
	require.Same(t, large, entry.large.Value())
	p <- entry
	reused = p.acquire()
	require.Same(t, large, reused)
	require.Zero(t, reused.Len())

	// A zero weak pointer behaves like one cleared by the GC.
	p <- pooledResponseBuffer{}
	require.Equal(t, 4096, p.acquire().Cap())
	require.Empty(t, p)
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
	// Keep the buffer live across both requests so reuse is deterministic.
	buf := r.responseBufferPool.acquire()
	r.responseBufferPool.release(buf)
	var out bytes.Buffer
	_, err := r.ArenaResolveGraphQLResponse(ctx, response, &out)
	require.NoError(t, err)
	require.Equal(t, want, out.String())

	require.Same(t, buf, r.responseBufferPool.acquire())
	require.GreaterOrEqual(t, buf.Cap(), len(want))
	backing := &buf.AvailableBuffer()[:1][0]
	r.responseBufferPool.release(buf)
	out.Reset()
	_, err = r.ArenaResolveGraphQLResponse(ctx, response, &out)
	require.NoError(t, err)
	require.Equal(t, want, out.String())
	reused := r.responseBufferPool.acquire()
	require.Same(t, buf, reused)
	require.Same(t, backing, &reused.AvailableBuffer()[:1][0])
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
	require.Empty(t, r.responseBufferPool)
	followerDone := start(NewContext(t.Context()), follower)
	waitForFollowerCount(t, r, 1)
	leader.Release()
	require.NoError(t, <-leaderDone)
	require.Equal(t, want, leader.String())
	wait(follower)
	require.Len(t, r.responseBufferPool, 1)

	// The leader's storage can now be overwritten while the follower is
	// still using its own copy.
	buf := r.responseBufferPool.acquire()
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
	require.Len(t, r.responseBufferPool, 1)
	ctx.SetFieldValueRenderer(nil)
	_, err = r.ArenaResolveGraphQLResponse(ctx, response, failOnTokenWriter{token: want, err: io.ErrClosedPipe})
	require.ErrorIs(t, err, io.ErrClosedPipe)
	require.Len(t, r.responseBufferPool, 1)
	require.Same(t, buf, r.responseBufferPool.acquire())
}
