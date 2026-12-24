package resolve

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"
)

func TestReadGraphQLError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		raw    string
		direct bool
	}{
		{"message", `{"message":"a \"quote\"\n\\雪"}`, true},
		{"empty fields", `{"message":"","locations":[],"path":[],"extensions":null}`, true},
		{"limits", `{"message":"bounds","path":[0,9007199254740992],"locations":[{"column":0,"line":4294967295}]}`, true},
		{"surrogates", `{"message":"\uD83D\uDE00 \uD800X \uDC00 \uD800\u1234","path":["x\t\uD83D\uDE00"]}`, true},
		{"array extension", `{"message":"x","extensions":[12345678901234567890123,-0,1.200e+03,true,null,"foo"]}`, true},
		{"scalar extension", `{"message":"x","extensions":"\\\""}`, true},
		{"invalid message bytes", "{\"message\":\"\xff\xfe\"}", false},
		{"invalid path bytes", "{\"message\":\"x\",\"path\":[\"\x80\x81\"]}", false},
		{"null", `null`, false},
		{"missing message", `{"path":["x"]}`, false},
		{"single unknown key", `{"other":1}`, false},
		{"extra fifth field", `{"message":"x","path":[],"locations":[],"extensions":null,"other":true}`, false},
		{"null message", `{"message":null}`, false},
		{"duplicate message", `{"message":"first","message":"last"}`, false},
		{"duplicate extensions", `{"message":"x","extensions":{"old":1},"extensions":null}`, false},
		{"case folded", `{"message":"first","Message":"last"}`, false},
		{"unknown field", `{"message":"x","other":{"value":true}}`, false},
		{"null locations", `{"message":"x","locations":null}`, false},
		{"null location", `{"message":"x","locations":[null]}`, false},
		{"duplicate line", `{"message":"x","locations":[{"line":1,"line":2}]}`, false},
		{"missing column", `{"message":"x","locations":[{"line":1}]}`, false},
		{"null column", `{"message":"x","locations":[{"line":1,"column":null}]}`, false},
		{"null path", `{"message":"x","path":null}`, false},
		{"mixed path", `{"message":"x","path":[true,false,null,{"a":1},["a"]]}`, false},
		{"fractional path", `{"message":"x","path":[1.25]}`, false},
		{"large path", `{"message":"x","path":[9007199254740993]}`, false},
		{"signed zero", `{"message":"x","path":[-0]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := arena.NewMonotonicArena()
			defer a.Release()
			input, err := astjson.ParseWithArena(a, `[{"message":"first"},`+tc.raw+`,{"message":"last"}]`)
			require.NoError(t, err)
			var want []GraphQLError
			require.NoError(t, json.Unmarshal(input.MarshalTo(nil), &want))

			direct := make([]GraphQLError, 3)
			require.Equal(t, tc.direct, readGraphQLErrors(input.GetArray(), direct))
			l := Loader{jsonArena: a}
			res := &result{ds: DataSourceInfo{Name: "store"}, statusCode: 503}
			require.NoError(t, l.appendSubgraphError(res, &FetchItem{ResponsePath: "query.user"}, input, input.GetArray()))
			a.Reset()

			var got *SubgraphError
			require.ErrorAs(t, res.subgraphError, &got)
			require.Equal(t, res.ds, got.DataSourceInfo)
			require.Equal(t, "query.user", got.Path)
			require.Equal(t, 503, got.ResponseCode)
			require.Len(t, got.DownstreamErrors, len(want))
			for i := range want {
				require.Equal(t, &want[i], got.DownstreamErrors[i])
			}
			if tc.direct {
				require.Equal(t, want, direct)
			} else {
				require.Equal(t, make([]GraphQLError, len(want)), direct)
			}
			wantJSON, err := json.Marshal(want)
			require.NoError(t, err)
			gotJSON, err := json.Marshal(got.DownstreamErrors)
			require.NoError(t, err)
			require.Equal(t, string(wantJSON), string(gotJSON))
		})
	}
}

func TestDownstreamErrorExtraFieldLast(t *testing.T) {
	input := astjson.MustParse(`[{"message":"first","extensions":{"code":"DOWN"}},{"message":"second","path":["user",1]},{"message":"last","extra":true}]`)
	values := input.GetArray()
	dst := make([]GraphQLError, len(values))
	// The last key should trigger fallback before copying any earlier fields.
	allocs := testing.AllocsPerRun(10, func() {
		if readGraphQLErrors(values, dst) {
			t.Fatal("expected JSON fallback")
		}
	})
	require.Zero(t, allocs)
	require.Equal(t, make([]GraphQLError, len(values)), dst)
}

func TestDownstreamErrorInvalidNumbers(t *testing.T) {
	for _, field := range []string{
		`"path":["users",01]`, `"path":[1e1000]`, `"path":[+1]`,
		`"locations":[{"line":01,"column":3}]`, `"locations":[{"line":1,"column":03}]`,
		`"locations":[{"line":4294967296,"column":1}]`, `"locations":[{"line":1,"column":-1}]`,
		`"locations":[{"line":1,"column":1,"extra":01}]`,
		`"extensions":{"nested":[NaN]}`, `"extra":{"nested":01}`,
	} {
		t.Run(field, func(t *testing.T) {
			input := astjson.MustParse(`[{"message":"ok"},{"message":"bad",` + field + `}]`)
			var decoded []GraphQLError
			want := json.Unmarshal(input.MarshalTo(nil), &decoded)
			require.Error(t, want)
			require.False(t, readGraphQLErrors(input.GetArray(), make([]GraphQLError, 2)))

			l := Loader{}
			res := &result{}
			err := l.appendSubgraphError(res, &FetchItem{}, input, input.GetArray())
			require.EqualError(t, err, want.Error())
			require.NoError(t, res.subgraphError)
			require.Nil(t, l.subgraphErrors)
		})
	}
}

func TestDownstreamErrorExtensionDepth(t *testing.T) {
	ext := astjson.StringValue(nil, "end")
	for range astjson.MaxDepth {
		parent := astjson.ArrayValue(nil)
		astjson.AppendToArray(nil, parent, ext)
		ext = parent
	}
	v := astjson.MustParse(`{"message":"deep"}`)
	v.Set(nil, "extensions", ext)
	require.False(t, readGraphQLErrors([]*astjson.Value{v}, make([]GraphQLError, 1)))
}

func TestDownstreamErrorPropagation(t *testing.T) {
	const raw = `[{"message":"bad \"item\"","locations":[{"line":3,"column":17},{"line":7,"column":2}],"path":["user",2,"name"],"extensions":{"z":12345678901234567890123,"a":[1.200e+03,-0],"code":"DOWN"}}]`
	for _, passThrough := range []bool{false, true} {
		a := arena.NewMonotonicArena()
		l := Loader{
			jsonArena:                    a,
			allowAllErrorExtensionFields: true,
			propagateSubgraphErrors:      true,
			allowedSubgraphErrorFields:   map[string]struct{}{"message": {}, "locations": {}, "path": {}, "extensions": {}},
		}
		want := `[{"message":"Failed to fetch from Subgraph 'store'.","extensions":{"errors":` + raw + `}}]`
		if passThrough {
			l.subgraphErrorPropagationMode = SubgraphErrorPropagationModePassThrough
			want = raw
		}
		input, err := astjson.ParseWithArena(a, raw)
		require.NoError(t, err)
		res := &result{ds: DataSourceInfo{Name: "store"}}
		require.NoError(t, l.mergeErrors(res, &FetchItem{}, input))
		require.Equal(t, want, string(l.errors.MarshalTo(nil)))
		a.Reset()
		var got *SubgraphError
		require.ErrorAs(t, res.subgraphError, &got)
		require.Equal(t, []string{"DOWN"}, got.Codes())
		out, err := json.Marshal(got.DownstreamErrors)
		require.NoError(t, err)
		require.Equal(t, raw, string(out))
		a.Release()
	}
}
