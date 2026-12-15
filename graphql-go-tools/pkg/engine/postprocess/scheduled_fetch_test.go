package postprocess

import (
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestScheduledFetchOverlap(t *testing.T) {
	for _, tc := range []struct {
		name    string
		options []ProcessorOption
		early   bool
	}{
		{"scheduled", []ProcessorOption{EnableScheduleFetches()}, true},
		{"merge before schedule", []ProcessorOption{EnableScheduleFetches(), EnableMultiFetch()}, true},
		{"legacy groups", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var loads [5]atomic.Int32
				calls := func() (out [5]int) {
					for i := range loads {
						out[i] = int(loads[i].Load())
					}
					return
				}
				slow := make(chan struct{})
				response := scheduledQuery(1, func(id int) {
					loads[id].Add(1)
					if id == 2 {
						<-slow
					}
				}, tc.options...)
				root := response.Fetches
				require.Equal(t, resolve.FetchTreeNodeKindSequence, root.Kind)
				require.Len(t, root.ChildNodes, 2)
				for _, group := range root.ChildNodes {
					require.Equal(t, resolve.FetchTreeNodeKindParallel, group.Kind)
					require.Len(t, group.ChildNodes, 2)
				}
				db := &resolve.DataBuffer{}
				db.Set(astjson.ObjectValue(nil))
				l := resolve.NewLoader(resolve.ResolverOptions{}, nil, nil, resolve.NewSingleFlight(1), nil, db, nil)
				ctx := resolve.NewContext(t.Context())
				done := make(chan error, 1)
				go func() { done <- l.LoadGraphQLResponseData(ctx, response) }()
				synctest.Wait()
				if tc.early {
					require.Equal(t, [5]int{0, 1, 1, 1, 0}, calls())
				} else {
					require.Equal(t, [5]int{0, 1, 1, 0, 0}, calls())
				}
				require.Equal(t, `{"field1":true}`, string(db.Get().MarshalTo(nil)))
				close(slow)
				require.NoError(t, <-done)
				require.Equal(t, [5]int{0, 1, 1, 1, 1}, calls())
				require.JSONEq(t, `{"field1":true,"field2":true,"field3":true,"field4":true}`, string(db.Get().MarshalTo(nil)))
			})
		})
	}
}
