package httpclient

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/buger/jsonparser"
	"github.com/stretchr/testify/require"
)

// The fast pass must find the same values as jsonparser in every valid input.
func FuzzSplitInput(f *testing.F) {
	for _, input := range []string{
		`{"method":"POST","url":"http://a/b","header":{"A":["\"}"]},"body":{"query":"{a(b: \"\\\\\")}","variables":{"r":[{"url":"x"},[]]}}}`,
		`{"body":"text \\\"","url":"a","url":"b","query_params":[{"name":"a","value":"}"}],"__trace__":true}`,
		`{"u\u0072l":"a"}`, `{ "url" : "a" }`, `{"url":"a"}{"method":"b"}`, `{}`, `{"body":{}}`, `{"url":""}`,
	} {
		f.Add([]byte(input))
	}
	f.Fuzz(func(t *testing.T, input []byte) {
		if !json.Valid(input) {
			return
		}
		got, ok := splitInput(input)
		if !ok {
			return
		}
		var want [6]inputField
		jsonparser.EachKey(input, func(i int, value []byte, kind jsonparser.ValueType, err error) {
			require.NoError(t, err)
			want[i] = inputField{value, kind}
		}, inputPaths...)
		require.Equal(t, want, got)
	})
}

func BenchmarkRequestInputParams(b *testing.B) {
	input := []byte(`{"method":"POST","url":"http://localhost:4001/graphql","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on User {__typename reviews {id body product {upc name}}}}}","variables":{"representations":[` +
		strings.Repeat(`{"__typename":"User","id":"1"},`, 20) + `{"__typename":"User","id":"2"}]}}}`)
	b.SetBytes(int64(len(input)))
	b.ReportAllocs()
	for b.Loop() {
		if _, _, _, _, _, _, err := requestInputParams(input); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSplitInput(b *testing.B) {
	input := []byte(`{"method":"POST","url":"http://localhost:4001/graphql","body":{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on User {__typename reviews {id body product {upc name}}}}}","variables":{"representations":[` +
		strings.Repeat(`{"__typename":"User","id":"1"},`, 20) + `{"__typename":"User","id":"2"}]}}}`)
	b.Run("jsonparser", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			jsonparser.EachKey(input, func(int, []byte, jsonparser.ValueType, error) {}, inputPaths...)
		}
	})
	b.Run("one pass", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			splitInput(input)
		}
	})
}
