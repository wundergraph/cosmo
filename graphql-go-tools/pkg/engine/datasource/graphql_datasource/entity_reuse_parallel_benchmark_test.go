package graphql_datasource

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

type peerTransport struct {
	calls atomic.Int64
}

const parallelStaffQuery = "{staff{id label:name} other:staff{id display:name}}"
const parallelStaffData = `{"staff":[{"__typename":"Employee","id":"1"}],"other":[{"__typename":"Employee","id":"1"}]}`

func (p *peerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	p.calls.Add(1)
	body, err := io.ReadAll(req.Body)
	if closeErr := req.Body.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	var response string
	query := string(astjson.MustParseBytes(body).GetStringBytes("query"))
	switch {
	case req.URL.Host == "directory":
		response = `{"data":` + parallelStaffData + `}`
	case strings.Contains(query, "label:"):
		response = `{"data":{"_entities":[{"__typename":"Employee","label":"Sam"}]}}`
	case strings.Contains(query, "display:"):
		response = `{"data":{"_entities":[{"__typename":"Employee","display":"Sam"}]}}`
	default:
		return nil, fmt.Errorf("unexpected query %q", query)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(response)), Request: req}, nil
}

func TestEntityReuseParallelPlan(t *testing.T) {
	transport := new(peerTransport)
	response := staffPlanner(t, transport, true, parallelStaffQuery)()
	require.Len(t, response.Fetches.ChildNodes, 2)
	wave := response.Fetches.ChildNodes[1]
	require.Equal(t, resolve.FetchTreeNodeKindParallel, wave.Kind)
	require.Len(t, wave.ChildNodes, 2)
	for i, alias := range []string{"label", "display"} {
		sibling := wave.ChildNodes[i].Item.Fetch.(*resolve.BatchEntityFetch)
		require.Equal(t, "people", sibling.Info.DataSourceID)
		spec := sibling.Info.EntityReuse
		require.NotNil(t, spec)
		require.Len(t, spec.Selections, 1)
		branch := spec.Selections[0]
		require.Equal(t, "Employee", branch.TypeName)
		require.Equal(t, []resolve.EntityField{{Selection: "name", ResponseKey: alias}}, branch.Fields)
		if i == 0 {
			require.Equal(t, branch.Fields, branch.Produces)
		} else {
			require.Nil(t, branch.Produces)
		}
	}
	db := new(resolve.DataBuffer)
	db.Lock()
	db.Set(astjson.ObjectValue(nil))
	db.Unlock()
	loader := resolve.NewLoader(resolve.ResolverOptions{EnableEntityReuse: true}, nil, nil, resolve.NewSingleFlight(0), nil, db, nil)
	require.NoError(t, loader.LoadGraphQLResponseData(resolve.NewContext(t.Context()), response))
	require.Equal(t, int64(2), transport.calls.Load())
	db.Lock()
	defer db.Unlock()
	require.JSONEq(t, `{"staff":[{"__typename":"Employee","id":"1","label":"Sam"}],"other":[{"__typename":"Employee","id":"1","display":"Sam"}]}`, string(db.Get().MarshalTo(nil)))
}

func BenchmarkParallelEntityReuse(b *testing.B) {
	transport := new(peerTransport)
	response := staffPlanner(b, transport, true, parallelStaffQuery)()
	// Time the two planned siblings with the directory response already in hand.
	response.Fetches = response.Fetches.ChildNodes[1]
	a := arena.NewMonotonicArena()
	defer a.Release()
	db := new(resolve.DataBuffer)
	ctx := resolve.NewContext(b.Context())
	loader := resolve.NewLoader(resolve.ResolverOptions{EnableEntityReuse: true}, nil, nil, resolve.NewSingleFlight(0), a, db, nil)
	run := func() {
		db.Lock()
		a.Reset()
		data, err := astjson.ParseWithArena(a, parallelStaffData)
		db.Set(data)
		db.Unlock()
		if err != nil {
			b.Fatal(err)
		}
		if err := loader.LoadGraphQLResponseData(ctx, response); err != nil {
			b.Fatal(err)
		}
		db.Lock()
		defer db.Unlock()
		person := db.Get().Get("staff", "0")
		if string(person.GetStringBytes("label")) != "Sam" || string(db.Get().GetStringBytes("other", "0", "display")) != "Sam" {
			b.Fatalf("unexpected employee %s", person.MarshalTo(nil))
		}
	}
	for range 10 {
		run()
	}
	transport.calls.Store(0)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		run()
	}
	b.ReportMetric(float64(transport.calls.Load())/float64(b.N), "requests/op")
}
