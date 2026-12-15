package resolve

import (
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"
)

func TestGeneratedRejectionErrors(t *testing.T) {
	a := arena.NewMonotonicArena()
	defer a.Release()
	for _, storage := range []struct {
		name  string
		arena arena.Arena
	}{{"heap", nil}, {"arena", a}} {
		t.Run(storage.name, func(t *testing.T) {
			t.Run("authorization", func(t *testing.T) {
				l := Loader{jsonArena: storage.arena}
				item := &FetchItem{ResponsePath: `query."user"`}
				res := &result{
					ds:                           DataSourceInfo{Name: `store "A"`},
					statusCode:                   403,
					authorizationRejected:        true,
					authorizationRejectedReasons: []string{"missing \"read\"\n角色", `denied by team\new`, ""},
				}
				target := astjson.ObjectValue(storage.arena)
				require.NoError(t, l.mergeResult(item, res, []*astjson.Value{target}))
				require.Equal(t, `{"__skipErrors":true}`, string(target.MarshalTo(nil)))
				require.Equal(t, `[{"message":"Unauthorized request to Subgraph 'store \"A\"' at Path 'query.\"user\"', Reason: missing \"read\"\n角色.","extensions":{"code":"UNAUTHORIZED_FIELD_OR_TYPE"}},{"message":"Unauthorized request to Subgraph 'store \"A\"' at Path 'query.\"user\"', Reason: denied by team\\new.","extensions":{"code":"UNAUTHORIZED_FIELD_OR_TYPE"}},{"message":"Unauthorized request to Subgraph 'store \"A\"' at Path 'query.\"user\"'.","extensions":{"code":"UNAUTHORIZED_FIELD_OR_TYPE"}}]`, string(l.errors.MarshalTo(nil)))
				var sg *SubgraphError
				require.ErrorAs(t, res.subgraphError, &sg)
				require.Equal(t, NewSubgraphError(res.ds, item.ResponsePath, res.authorizationRejectedReasons[0], 403), sg)
				require.EqualError(t, l.subgraphErrors[res.ds.Name], sg.Error()+"\n"+
					NewSubgraphError(res.ds, item.ResponsePath, res.authorizationRejectedReasons[1], 403).Error()+"\n"+
					NewSubgraphError(res.ds, item.ResponsePath, "", 403).Error())
			})
			t.Run("unnamed authorization", func(t *testing.T) {
				l := Loader{jsonArena: storage.arena}
				res := &result{authorizationRejected: true, authorizationRejectedReasons: []string{"", "x\xff\xfe"}}
				require.NoError(t, l.mergeResult(&FetchItem{}, res, nil))
				out := l.errors.MarshalTo(nil)
				require.True(t, utf8.Valid(out))
				require.Equal(t, `[{"message":"Unauthorized Subgraph request.","extensions":{"code":"UNAUTHORIZED_FIELD_OR_TYPE"}},{"message":"Unauthorized Subgraph request, Reason: x��.","extensions":{"code":"UNAUTHORIZED_FIELD_OR_TYPE"}}]`, string(out))
				require.EqualError(t, res.subgraphError,
					NewSubgraphError(DataSourceInfo{}, "", "", 0).Error()+"\n"+
						NewSubgraphError(DataSourceInfo{}, "", "x\xff\xfe", 0).Error())
			})
			t.Run("rate limit with code", func(t *testing.T) {
				l := Loader{ctx: &Context{}, jsonArena: storage.arena}
				l.ctx.RateLimitOptions.ErrorExtensionCode = RateLimitErrorExtensionCode{Enabled: true, Code: `limit "A"\new`}
				res := &result{rateLimitRejected: true, rateLimitRejectedReason: "team\tA\x00\"denied\""}
				target := astjson.ObjectValue(storage.arena)
				require.NoError(t, l.mergeResult(&FetchItem{}, res, []*astjson.Value{target}))
				require.Equal(t, `{"__skipErrors":true}`, string(target.MarshalTo(nil)))
				require.Equal(t, `[{"message":"Rate limit exceeded for Subgraph request, Reason: team\tA\u0000\"denied\".","extensions":{"code":"limit \"A\"\\new"}}]`, string(l.errors.MarshalTo(nil)))
				var limit *RateLimitError
				require.ErrorAs(t, res.subgraphError, &limit)
				require.Equal(t, NewRateLimitError("", "", res.rateLimitRejectedReason), limit)
			})
			t.Run("named rate limit without code", func(t *testing.T) {
				l := Loader{ctx: &Context{}, jsonArena: storage.arena}
				l.ctx.RateLimitOptions.ErrorExtensionCode.Code = "disabled"
				item := &FetchItem{ResponsePath: "query.user"}
				res := &result{ds: DataSourceInfo{Name: `store "A"`}, rateLimitRejected: true}
				require.NoError(t, l.mergeResult(item, res, nil))
				require.Equal(t, `[{"message":"Rate limit exceeded for Subgraph 'store \"A\"' at Path 'query.user'."}]`, string(l.errors.MarshalTo(nil)))
				var limit *RateLimitError
				require.ErrorAs(t, l.subgraphErrors[res.ds.Name], &limit)
				require.Equal(t, NewRateLimitError(res.ds.Name, item.ResponsePath, ""), limit)
			})
		})
	}
}
