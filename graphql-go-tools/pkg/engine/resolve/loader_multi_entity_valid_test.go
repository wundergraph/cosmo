package resolve

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
)

// assembleKeys returns the request for one entry with the given key values, and whether its
// variables were written without another check. The second request always checks them.
func assembleKeys(t testing.TB, planned bool, extra string, ids ...string) (input, checked string, valid bool) {
	l := &Loader{ctx: NewContext(t.Context())}
	entry := &MultiEntityFetchEntry{
		RepresentationsVarName: "representations_f1",
		Representations: InputTemplate{Segments: []TemplateSegment{{
			SegmentType: VariableSegmentType, VariableKind: ResolvableObjectVariableKind, Renderer: representationRenderer(productKey(), planned),
		}}},
	}
	items := make([]*astjson.Value, len(ids))
	for i, id := range ids {
		item, err := astjson.Parse(`{"__typename":"Product","id":` + id + `}`)
		if err != nil {
			return "", "", false
		}
		items[i] = item
	}
	res := &result{tools: batchEntityToolPool.Get()}
	defer batchEntityToolPool.Put(res.tools)
	entryResult, err := l.renderEntryRepresentations(entry, &result{}, items, l.newBuffer(res.tools.a), res.tools, false)
	require.NoError(t, err)
	opts := &assembleMultiEntityOptions{
		fetch: &MultiEntityFetch{Input: MultiEntityInput{
			ConditionalMode: true,
			Entries:         []MultiEntityFetchEntry{*entry},
			Envelope:        SubgraphRequestEnvelope{Method: "POST", URL: "http://a"},
		}},
		result:              res,
		included:            []bool{true},
		representationBytes: [][]byte{entryResult.representationBuffer},
		validBytes:          entryResult.validBytes,
		prunedParts:         []RenderedMultiEntityPart{{Selection: []byte("f1:x"), ExtraVarsJSON: []byte(extra)}},
	}
	assembled, err := l.assembleMultiEntity(opts)
	require.NoError(t, err)
	opts.validBytes = false
	again, err := l.assembleMultiEntity(opts)
	require.NoError(t, err)
	return string(assembled.inputBuffer), string(again.inputBuffer), entryResult.validBytes
}

func TestMultiEntityChecksOnlyVariablesThatCanBeInvalid(t *testing.T) {
	const start, end = `{"method":"POST","url":"http://a","body":{"query":"query{f1:x}","variables":`, `}}`
	for _, tc := range []struct {
		name      string
		planned   bool
		extra     string
		ids       []string
		variables string
		valid     bool
	}{
		{"keys", true, "", []string{`"a\"\n"`, "-1.5e+3", "true", "\"\xff\""}, `{"representations_f1":[{"__typename":"Product","id":"a\"\n"},{"__typename":"Product","id":-1.5e+3},{"__typename":"Product","id":true},{"__typename":"Product","id":"` + "\xff" + `"}]}`, true},
		{"an escape that ends too early", true, "", []string{`"\u12"`}, `{"representations_f1":[{"__typename":"Product","id":"\\u12"}]}`, true},
		{"other variables", true, `,"a":1`, []string{"1"}, `{"representations_f1":[{"__typename":"Product","id":1}],"a":1}`, true},
		{"other variables that are invalid", true, `,"a":nan`, []string{"1"}, `"{\"representations_f1\":[{\"__typename\":\"Product\",\"id\":1}],\"a\":nan}"`, true},
		{"the ordinary walk", false, "", []string{"1"}, `{"representations_f1":[{"__typename":"Product","id":1}]}`, false},
		{"a null key", true, "", []string{"1", "null"}, `{"representations_f1":[{"__typename":"Product","id":1},{"__typename":"Product","id":null}]}`, false},
		{"not a number", true, "", []string{"1", "nan"}, `"{\"representations_f1\":[{\"__typename\":\"Product\",\"id\":1},{\"__typename\":\"Product\",\"id\":nan}]}"`, false},
		{"a number with two signs", true, "", []string{"1-2"}, `"{\"representations_f1\":[{\"__typename\":\"Product\",\"id\":1-2}]}"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, checked, valid := assembleKeys(t, tc.planned, tc.extra, tc.ids...)
			assert.Equal(t, start+tc.variables+end, input)
			assert.Equal(t, input, checked)
			assert.Equal(t, tc.valid, valid)
		})
	}
}

func FuzzMultiEntityVariables(f *testing.F) {
	for _, seed := range []string{`"a"`, `"\ud800"`, `"\u12"`, `"\x"`, "\"\x00\xff\"", "01", "1.", "-", "+1", "-inf", "1e", "1.2.3", "0", "-0.1E-7", "true", `"$$0$$"`, `"{{ .a }}"`} {
		f.Add(seed, "1")
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		input, checked, valid := assembleKeys(t, true, "", a, b)
		assert.Equal(t, checked, input)
		if valid {
			assert.Equal(t, true, json.Valid([]byte(input)))
		}
	})
}
