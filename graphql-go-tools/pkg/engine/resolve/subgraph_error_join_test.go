package resolve

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSubgraphErrorAccumulation(t *testing.T) {
	l := newTestLoader()
	ds := DataSourceInfo{Name: "store"}
	res := &result{ds: ds}
	l.recordSubgraphError(res, nil, nil)
	l.ctx.appendSubgraphErrors(ds, nil)
	require.Nil(t, l.subgraphErrors)
	require.Nil(t, l.ctx.subgraphErrors)
	require.NoError(t, res.subgraphError)

	first := NewSubgraphError(ds, "product", "missing", 404)
	l.recordSubgraphError(res, nil, first, nil)
	require.Same(t, first, l.subgraphErrors[ds.Name])
	initial := newResponseInfo(res).Err
	type joined interface{ Unwrap() []error }
	require.Implements(t, (*joined)(nil), initial)
	require.Equal(t, []error{first}, initial.(joined).Unwrap())

	l.recordSubgraphError(res, nil)
	require.Same(t, initial, res.subgraphError)
	l.appendSubgraphErrorsToContext()
	require.Same(t, first, l.ctx.subgraphErrors[ds.Name])
	snapshot := l.ctx.SubgraphErrors()
	require.Implements(t, (*joined)(nil), snapshot)
	require.Equal(t, []error{first}, snapshot.(joined).Unwrap())

	clear(l.subgraphErrors)
	second := NewSubgraphError(ds, "price", "timeout", 504)
	transport := errors.New("connection lost")
	l.recordSubgraphError(res, transport, nil, second)
	other := &result{ds: ds}
	third := NewSubgraphError(ds, "cost", "unavailable", 503)
	l.recordSubgraphError(other, third)
	require.EqualError(t, initial, first.Error())
	require.EqualError(t, res.subgraphError, first.Error()+"\nconnection lost\n"+second.Error())
	require.EqualError(t, other.subgraphError, third.Error())
	l.appendSubgraphErrorsToContext()
	require.EqualError(t, snapshot, first.Error())

	users := DataSourceInfo{Name: "users"}
	errUser := errors.New("unknown user")
	limit := NewRateLimitError("users", "user", "quota")
	l.ctx.appendSubgraphErrors(users, errUser, nil, limit)
	l.ctx.appendSubgraphErrors(DataSourceInfo{Name: "accounts"}, errors.New("missing account"))
	got := l.ctx.SubgraphErrors()
	require.EqualError(t, got, "missing account\n"+res.subgraphError.Error()+"\n"+third.Error()+"\nunknown user\n"+limit.Error())
	for _, cause := range []error{first, transport, second, third, errUser, limit} {
		require.ErrorIs(t, got, cause)
	}
	var sg *SubgraphError
	require.ErrorAs(t, got, &sg)
	require.Same(t, first, sg)
}

func BenchmarkSubgraphErrorAccumulation(b *testing.B) {
	for _, name := range []string{"Single", "Multiple"} {
		b.Run(name, func(b *testing.B) {
			l := newTestLoader()
			res := &result{ds: DataSourceInfo{Name: "store"}}
			first := NewSubgraphError(res.ds, "product", "missing", 404)
			second := NewSubgraphError(res.ds, "price", "timeout", 504)
			transport := errors.New("connection lost")
			run := func() error {
				res.subgraphError = nil
				clear(l.subgraphErrors)
				clear(l.ctx.subgraphErrors)
				l.recordSubgraphError(res, nil, first)
				if name == "Multiple" {
					l.recordSubgraphError(res, transport, second)
				}
				l.appendSubgraphErrorsToContext()
				return l.ctx.SubgraphErrors()
			}
			require.ErrorIs(b, run(), first)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if run() == nil {
					b.Fatal("missing subgraph error")
				}
			}
		})
	}
}
