package resolve

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"
)

func TestGeneratedFetchErrors(t *testing.T) {
	a := arena.NewMonotonicArena()
	defer a.Release()
	for _, storage := range []struct {
		name  string
		arena arena.Arena
	}{{"heap", nil}, {"arena", a}} {
		t.Run(storage.name, func(t *testing.T) {
			t.Run("transport failure", func(t *testing.T) {
				l := Loader{jsonArena: storage.arena}
				item := &FetchItem{ResponsePath: "query.\nuser"}
				res := &result{err: errors.New("connection lost"), ds: DataSourceInfo{Name: `store "A"\new`}, statusCode: 500}
				require.NoError(t, l.mergeResult(item, res, nil))
				require.Equal(t, `[{"message":"Failed to fetch from Subgraph 'store \"A\"\\new' at Path 'query.\nuser'."}]`, string(l.errors.MarshalTo(nil)))
				require.ErrorIs(t, res.subgraphError, res.err)
				var sg *SubgraphError
				require.ErrorAs(t, res.subgraphError, &sg)
				require.Equal(t, NewSubgraphError(res.ds, item.ResponsePath, "", 500), sg)
			})
			t.Run("empty response", func(t *testing.T) {
				l := Loader{jsonArena: storage.arena, propagateSubgraphStatusCodes: true}
				res := &result{ds: DataSourceInfo{Name: "store"}, statusCode: 503}
				require.NoError(t, l.mergeResult(&FetchItem{ResponsePath: "query.user"}, res, nil))
				require.Equal(t, `[{"message":"Failed to fetch from Subgraph 'store' at Path 'query.user', Reason: empty response.","extensions":{"statusCode":503}}]`, string(l.errors.MarshalTo(nil)))
			})
			t.Run("invalid name bytes", func(t *testing.T) {
				l := Loader{jsonArena: storage.arena}
				res := &result{ds: DataSourceInfo{Name: "store\xff\xfe"}}
				require.NoError(t, l.mergeResult(&FetchItem{}, res, nil))
				require.Equal(t, `[{"message":"Failed to fetch from Subgraph 'store��', Reason: empty response."}]`, string(l.errors.MarshalTo(nil)))
				var sg *SubgraphError
				require.ErrorAs(t, res.subgraphError, &sg)
				require.Equal(t, "store\xff\xfe", sg.DataSourceInfo.Name)
			})
			t.Run("invalid JSON", func(t *testing.T) {
				l := Loader{jsonArena: storage.arena, propagateSubgraphStatusCodes: true}
				require.NoError(t, l.mergeResult(&FetchItem{}, &result{out: []byte("{")}, nil))
				require.Equal(t, `[{"message":"Failed to fetch from Subgraph, Reason: invalid JSON."}]`, string(l.errors.MarshalTo(nil)))
			})
			t.Run("status fallback", func(t *testing.T) {
				l := Loader{jsonArena: storage.arena, propagateSubgraphStatusCodes: true}
				item := &FetchItem{Fetch: &SingleFetch{}, ResponsePath: `query."user"`}
				res := &result{ds: DataSourceInfo{Name: `store "A"`}, out: []byte("unavailable"), statusCode: 503}
				require.NoError(t, l.mergeResult(item, res, nil))
				var sg *SubgraphError
				require.ErrorAs(t, res.subgraphError, &sg)
				require.Equal(t, NewSubgraphError(res.ds, item.ResponsePath, "503: Service Unavailable", 503), sg)
				missing := &result{out: []byte(`{"data":null}`), statusCode: 599}
				missing.postProcessing.SelectResponseDataPath = []string{"data"}
				require.NoError(t, l.mergeResult(item, missing, nil))
				require.Equal(t, `[{"message":"503: Service Unavailable","extensions":{"statusCode":503}},{"message":"599","extensions":{"statusCode":599}}]`, string(l.errors.MarshalTo(nil)))
			})
			t.Run("extension types", func(t *testing.T) {
				l := Loader{jsonArena: storage.arena, propagateSubgraphStatusCodes: true}
				values, err := astjson.ParseWithArena(storage.arena, `[null,42,"bad",false,[1],{},{"extensions":null},{"extensions":false},{"extensions":"x"},{"extensions":[1]},{"extensions":{"code":"DOWN","statusCode":501,"n":9007199254740993}}]`)
				require.NoError(t, err)
				l.setSubgraphStatusCode(values.GetArray(), 502)
				require.Equal(t, `[null,42,"bad",false,[1],{"extensions":{"statusCode":502}},{"extensions":null},{"extensions":false},{"extensions":"x"},{"extensions":[1]},{"extensions":{"code":"DOWN","statusCode":502,"n":9007199254740993}}]`, string(values.MarshalTo(nil)))
			})
		})
	}
}

func TestGeneratedStatusSkipsNonObjects(t *testing.T) {
	a := arena.NewMonotonicArena()
	defer a.Release()
	l := Loader{jsonArena: a, propagateSubgraphStatusCodes: true}
	before := a.Len()
	l.setSubgraphStatusCode([]*astjson.Value{astjson.NullValue}, 502)
	require.Equal(t, before, a.Len())
	require.Equal(t, "null", string(astjson.NullValue.MarshalTo(nil)))
}

func TestGeneratedStatusPassThrough(t *testing.T) {
	for _, raw := range []string{`[null]`, `[42]`, `[["bad"]]`} {
		t.Run(raw, func(t *testing.T) {
			l := Loader{
				propagateSubgraphStatusCodes: true,
				subgraphErrorPropagationMode: SubgraphErrorPropagationModePassThrough,
			}
			input := astjson.MustParse(raw)
			res := &result{statusCode: 502}
			var decoded []GraphQLError
			want := json.Unmarshal([]byte(raw), &decoded)
			err := l.mergeErrors(res, &FetchItem{}, input)
			if want != nil {
				require.EqualError(t, err, want.Error())
				require.NoError(t, res.subgraphError)
			} else {
				require.NoError(t, err)
				require.Equal(t, raw, string(l.errors.MarshalTo(nil)))
			}
			require.Equal(t, raw, string(input.MarshalTo(nil)))
		})
	}
}

func TestGeneratedFetchShapeErrors(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		targets    int
		batchStats [][]*astjson.Value
		reason     string
	}{
		{"missing data", `{}`, 0, nil, "no data or errors in response"},
		{"non-object root", `{"data":false}`, 0, nil, "no data or errors in response"},
		{"non-array batch", `{"data":{}}`, 2, nil, "no data or errors in response"},
		{"wrong entity count", `{"data":[{}]}`, 2, nil, "returned entities count does not match the count of representation variables in the entities request. Expected 2, got 1"},
		{"wrong deduplicated count", `{"data":[{},{}]}`, 2, [][]*astjson.Value{{}}, "returned entities count does not match the count of representation variables in the entities request. Expected 1, got 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := Loader{}
			item := &FetchItem{Fetch: &SingleFetch{FetchConfiguration: FetchConfiguration{RequiresEntityBatchFetch: true}}}
			res := &result{out: []byte(tc.body), batchStats: tc.batchStats}
			res.postProcessing.SelectResponseDataPath = []string{"data"}
			require.NoError(t, l.mergeResult(item, res, make([]*astjson.Value, tc.targets)))
			require.Equal(t, `[{"message":"Failed to fetch from Subgraph, Reason: `+tc.reason+`."}]`, string(l.errors.MarshalTo(nil)))
			var sg *SubgraphError
			require.ErrorAs(t, res.subgraphError, &sg)
			require.Equal(t, tc.reason, sg.Reason)
		})
	}
}

func TestGeneratedMissingDependencyError(t *testing.T) {
	l := Loader{taintedObjs: make(taintedObjects), validateRequiredExternalFields: true, propagateSubgraphStatusCodes: true}
	info := &FetchInfo{FetchReasons: []FetchReason{{TypeName: "User", FieldName: "name", IsRequires: true, Nullable: true}}}
	item := &FetchItem{Fetch: &SingleFetch{Info: info}, ResponsePath: `query."user"`}
	res := &result{
		ds: DataSourceInfo{Name: `store "A"`}, statusCode: 502,
		out:            []byte(`{"data":{"_entities":[{"__typename":"User","name":null}]},"errors":[{"message":"unavailable","path":["_entities",0,"name"]}]}`),
		postProcessing: PostProcessingConfiguration{SelectResponseDataPath: []string{"data", "_entities"}, SelectResponseErrorsPath: []string{"errors"}},
		batchStats:     [][]*astjson.Value{{astjson.ObjectValue(nil)}},
	}
	require.NoError(t, l.mergeResult(item, res, res.batchStats[0]))
	require.Equal(t, `[{"message":"Failed to obtain field dependencies from Subgraph 'store \"A\"' at Path 'query.\"user\"'.","extensions":{"statusCode":502}},{"message":"Failed to fetch from Subgraph 'store \"A\"' at Path 'query.\"user\"'.","extensions":{"statusCode":502}}]`, string(l.errors.MarshalTo(nil)))
}
