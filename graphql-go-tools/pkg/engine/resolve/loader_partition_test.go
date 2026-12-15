package resolve

import (
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/caching"
)

func TestPartitionResponseErrors(t *testing.T) {
	for _, count := range []int{8, 9} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			prepared := &preparedFetch{res: &result{}, item: &FetchItem{}, multiEntries: make([]preparedMultiEntry, count)}
			for i := range prepared.multiEntries {
				prepared.multiEntries[i].entry = &MultiEntityFetchEntry{Alias: "f" + strconv.Itoa(i)}
			}
			prepared.multiEntries[count-1].entry.Alias = "f0"
			l := Loader{propagateSubgraphErrors: true}
			for _, raw := range []string{`{}`, `{"errors":null}`, `{"errors":[]}`, `{"errors":"bad"}`} {
				entries, unmatched, err := l.partitionResponseErrors(prepared, astjson.MustParse(raw))
				require.NoError(t, err)
				require.Nil(t, entries)
				require.False(t, unmatched)
				require.Nil(t, l.errors)
			}

			single := astjson.MustParse(`{"errors":[{"message":"only","path":["f0",1]}]}`)
			entries, unmatched, err := l.partitionResponseErrors(prepared, single)
			require.NoError(t, err)
			require.False(t, unmatched)
			require.Len(t, entries, count)
			require.Nil(t, entries[0])
			require.Equal(t, `[{"message":"only","path":["f0",1]}]`, string(entries[count-1].MarshalTo(nil)))

			other := astjson.MustParse(`{"errors":[{"message":"top"},{"message":"unknown","path":["x",0]},{"message":"index","path":[1]}]}`)
			entries, unmatched, err = l.partitionResponseErrors(prepared, other)
			require.NoError(t, err)
			require.Nil(t, entries)
			require.True(t, unmatched)
			require.Equal(t, `[{"message":"Failed to fetch from Subgraph.","extensions":{"errors":[{"message":"top"},{"message":"unknown","path":["x",0]},{"message":"index","path":[1]}]}}]`, string(l.errors.MarshalTo(nil)))

			response := astjson.MustParse(`{"errors":[{"message":"a","path":["f0",1]},{"message":"b","path":["f1"]},{"message":"c","path":["f0",2]}]}`)
			entries, unmatched, err = l.partitionResponseErrors(prepared, response)
			require.NoError(t, err)
			require.False(t, unmatched)
			require.Len(t, entries, count)
			require.Equal(t, `[{"message":"a","path":["f0",1]},{"message":"c","path":["f0",2]}]`, string(entries[count-1].MarshalTo(nil)))
			require.Equal(t, `[{"message":"b","path":["f1"]}]`, string(entries[1].MarshalTo(nil)))
			for i, entry := range entries {
				if i != 1 && i != count-1 {
					require.Nil(t, entry)
				}
			}
		})
	}
}

func TestPartitionResponseErrorsCache(t *testing.T) {
	const data = `"data":{"f1":[{"id":1}],"f2":[{"id":2}]}`
	for _, tc := range []struct {
		name, errors string
		want         []string
		decision     caching.StoreDecision
	}{
		{"clean", "", []string{`{"id":1}`, `{"id":2}`}, caching.StoreDecisionStored},
		{"entry", `,"errors":[{"message":"bad","path":["f2"]}]`, []string{`{"id":1}`}, caching.StoreDecisionStored},
		{"all entries", `,"errors":[{"message":"bad","path":["f2"]},{"message":"bad","path":["f1"]}]`, nil, caching.StoreDecisionResponseErrors},
		{"unmatched", `,"errors":[{"message":"bad"}]`, nil, caching.StoreDecisionResponseErrors},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := "{" + data + tc.errors + "}"
			l, res := subgraphLoader(t, newTestCache(), "store", "public", body, ResponseCacheOptions{DefaultTTL: time.Minute})
			prepared := &preparedFetch{item: &FetchItem{}, res: res, multiEntries: []preparedMultiEntry{
				{entry: &MultiEntityFetchEntry{Alias: "f1"}, res: &result{}, responseCacheKeys: []string{"a"}},
				{entry: &MultiEntityFetchEntry{Alias: "f2"}, res: &result{}, responseCacheKeys: []string{"b"}},
			}}
			require.NoError(t, l.applyParsedResponseToEntries(prepared, astjson.MustParse(body)))
			require.Equal(t, tc.decision, res.responseCache.StoreDecision)
			var stored []string
			for _, item := range prepared.responseCacheItems {
				stored = append(stored, string(item.Value))
			}
			require.Equal(t, tc.want, stored)
			for i, entry := range prepared.multiEntries {
				if tc.name == "all entries" || tc.name == "entry" && i == 1 {
					require.Equal(t, `[{"message":"bad","path":["`+entry.entry.Alias+`"]}]`, string(entry.res.multi.errors.MarshalTo(nil)))
				} else {
					require.Nil(t, entry.res.multi.errors)
				}
			}
		})
	}
}
