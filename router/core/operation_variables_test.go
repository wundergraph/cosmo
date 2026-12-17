package core

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateOperationVariablesChecksUnvalidatedSelections(t *testing.T) {
	p := newLiteralProcessor(t, `type Query { version: String }`)
	k := NewIndependentOperationKit(p)
	defer k.Free()

	require.NoError(t, k.UnmarshalOperationFromBody([]byte(`{"query":"query { ... on Missing { version } }"}`)))
	require.NoError(t, k.Parse())
	k.kit.doc.Input.Variables = k.parsedOperation.Request.Variables
	want := &httpGraphqlError{
		message:    `external: Unknown type "Missing"., locations: [], path: [query,$0Missing]`,
		statusCode: http.StatusOK,
		kind:       errorKindInvalidVariables,
	}
	require.Equal(t, want, k.ValidateOperationVariables(false, nil, nil))
	_, err := k.ValidateOperation()
	require.EqualError(t, err, `Unknown type "Missing".`)
	require.Equal(t, want, k.ValidateOperationVariables(false, nil, nil))
}

func TestValidateOperationVariablesReportsSchemaErrorsBeforeVariableErrors(t *testing.T) {
	p := newLiteralProcessor(t, teamSchema)
	s := newParserTestScope(t, p)
	s.body = []byte(`{"query":"query Q($id: ID!) { team(id: $id, first: 1, second: 2, name: red) }","variables":{}}`)
	for range 2 {
		s.requestContext.operation = &operationContext{clientInfo: &ClientInfo{}}
		require.EqualError(t, s.handleOperation(), "String cannot represent a non string value: red")
		p.caches.Wait()
	}
}

const variableValidationSchema = `
	type Query { team(id: ID!): Team }
	type Team { id: ID! name: String members(first: Int!): [Member!]! }
	type Member { id: ID! name: String }
`

func prepareVariableValidation(tb testing.TB, p *OperationProcessor, variables string, wantHit bool) *OperationKit {
	tb.Helper()
	k := NewIndependentOperationKit(p)
	tb.Cleanup(k.Free)
	const query = `query Team($id: ID!, $count: Int!) { team(id: $id) { id name members(first: $count) { id name } } }`
	require.NoError(tb, k.UnmarshalOperationFromBody([]byte(`{"query":"`+query+`","variables":`+variables+`}`)))
	require.NoError(tb, k.Parse())
	_, err := k.NormalizeOperation("test", false)
	require.NoError(tb, err)
	hit, err := k.ValidateOperation()
	require.NoError(tb, err)
	require.Equal(tb, wantHit, hit)
	_, _, err = k.NormalizeVariables()
	require.NoError(tb, err)
	_, err = k.RemapVariables(false)
	require.NoError(tb, err)
	require.Equal(tb, map[string]string{"a": "id", "b": "count"}, k.parsedOperation.RemapVariables)
	p.caches.Wait()
	return k
}

func TestValidateOperationVariablesSkipsValidatedSelections(t *testing.T) {
	p := newLiteralProcessor(t, variableValidationSchema)
	for i, tc := range []struct {
		variables string
		message   string
	}{
		{`{"count":false,"id":false}`, `Variable "$id" got invalid value false; ID cannot represent a non-string and non-integer value: false`},
		{`{"id":7,"count":false}`, `Variable "$count" got invalid value false; Int cannot represent non-integer value: false`},
		{`{"id":7,"count":3}`, ""},
	} {
		k := prepareVariableValidation(t, p, tc.variables, i > 0)
		// Make any second walk of the validated selections fail.
		k.kit.doc.SelectionSets = nil
		remap := k.parsedOperation.RemapVariables
		require.NoError(t, k.ValidateOperationVariables(true, remap, nil))
		err := k.ValidateOperationVariables(false, remap, nil)
		if tc.message == "" {
			require.NoError(t, err)
		} else {
			require.Equal(t, &httpGraphqlError{
				message:    tc.message,
				statusCode: http.StatusOK,
				kind:       errorKindInvalidVariables,
			}, err)
		}
	}
}

func BenchmarkValidateOperationVariables(b *testing.B) {
	p := newLiteralProcessor(b, variableValidationSchema)
	k := prepareVariableValidation(b, p, `{"id":7,"count":3}`, false)
	remap := k.parsedOperation.RemapVariables
	require.NoError(b, k.ValidateOperationVariables(false, remap, nil))

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := k.ValidateOperationVariables(false, remap, nil); err != nil {
			b.Fatal(err)
		}
	}
}
