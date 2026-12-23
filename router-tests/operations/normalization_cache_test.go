package integration

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/core"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

// cacheHit represents the expected cache hit/miss status for all three normalization stages.
// True value means the cache was hit.
type cacheHit struct {
	normalization bool
	variables     bool
	remapping     bool
}

// assertCacheHeaders checks all three normalization cache headers
func assertCacheHeaders(t *testing.T, res *testenv.TestResponse, expected cacheHit) {
	t.Helper()
	bool2str := func(hit bool) string {
		if hit {
			return "HIT"
		}
		return "MISS"
	}

	require.Equal(t, bool2str(expected.normalization), res.Response.Header.Get(core.NormalizationCacheHeader),
		"Normalization cache hit mismatch")
	require.Equal(t, bool2str(expected.variables), res.Response.Header.Get(core.VariablesNormalizationCacheHeader),
		"Variables normalization cache hit mismatch")
	require.Equal(t, bool2str(expected.remapping), res.Response.Header.Get(core.VariablesRemappingCacheHeader),
		"Variables remapping cache hit mismatch")
}

func TestVarsNormalizationRemappingCaches(t *testing.T) {
	t.Parallel()

	t.Run("Basic normalization cache with skip/include", func(t *testing.T) {
		t.Parallel()
		testenv.Run(t, &testenv.Config{}, func(t *testing.T, xEnv *testenv.Environment) {
			f := func(expected cacheHit, skipMouse bool) {
				res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
					OperationName: []byte(`"Employee"`),
					Query:         `query Employee( $id: Int! = 4 $withAligators: Boolean! $withCats: Boolean! $skipDogs:Boolean! $skipMouses:Boolean! ) { employee(id: $id) { details { pets { name __typename ...AlligatorFields @include(if: $withAligators) ...CatFields @include(if: $withCats) ...DogFields @skip(if: $skipDogs) ...MouseFields @skip(if: $skipMouses) ...PonyFields @include(if: false) } } } } fragment AlligatorFields on Alligator { __typename class dangerous gender name } fragment CatFields on Cat { __typename class gender name type } fragment DogFields on Dog { __typename breed class gender name } fragment MouseFields on Mouse { __typename class gender name } fragment PonyFields on Pony { __typename class gender name }`,
					Variables:     fmt.Appendf(nil, `{"withAligators": true,"withCats": true,"skipDogs": false,"skipMouses": %t}`, skipMouse),
				})
				assertCacheHeaders(t, res, expected)
				require.Equal(t, `{"data":{"employee":{"details":{"pets":[{"name":"Abby","__typename":"Dog","breed":"GOLDEN_RETRIEVER","class":"MAMMAL","gender":"FEMALE"},{"name":"Survivor","__typename":"Pony"}]}}}}`, res.Body)
			}

			f(cacheHit{normalization: false, variables: false, remapping: false}, true)
			f(cacheHit{normalization: true, variables: true, remapping: true}, true)
			f(cacheHit{normalization: true, variables: true, remapping: true}, true)
			// One normalized operation serves both values, only the variables themselves are new.
			f(cacheHit{normalization: true, variables: false, remapping: true}, false)
			f(cacheHit{normalization: true, variables: true, remapping: true}, true)
			f(cacheHit{normalization: true, variables: true, remapping: true}, false)
		})
	})

	t.Run("Variables normalization cache - inline value extraction", func(t *testing.T) {
		t.Parallel()
		testenv.Run(t, &testenv.Config{}, func(t *testing.T, xEnv *testenv.Environment) {
			// Inline value gets extracted to variable
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query: `query { employee(id: 1) { id details { forename } } }`,
			})
			assertCacheHeaders(t, res, cacheHit{})

			// Same query
			res = xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query: `query { employee(id: 1) { id details { forename } } }`,
			})
			assertCacheHeaders(t, res, cacheHit{normalization: true, variables: true, remapping: true})

			// Different inline value
			res = xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query: `query { employee(id: 2) { id details { forename } } }`,
			})
			assertCacheHeaders(t, res, cacheHit{remapping: true})
		})
	})

	t.Run("Variables normalization cache - query changes, but variables stay the same", func(t *testing.T) {
		t.Parallel()
		testenv.Run(t, &testenv.Config{}, func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:     `query MyQuery($id: Int!) { employee(id: $id) { id  } }`,
				Variables: []byte(`{"id": 1}`),
			})
			require.Equal(t, `{"data":{"employee":{"id":1}}}`, res.Body)
			assertCacheHeaders(t, res, cacheHit{})

			// Different query with the same variable value.
			res = xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:     `query MyQuery($id: Int!) { employee(id: $id) { id details { forename }} }`,
				Variables: []byte(`{"id": 1}`),
			})
			require.Equal(t, `{"data":{"employee":{"id":1,"details":{"forename":"Jens"}}}}`, res.Body)
			assertCacheHeaders(t, res, cacheHit{})
		})
	})

	t.Run("Cache key isolation - different operations don't collide", func(t *testing.T) {
		t.Parallel()
		testenv.Run(t, &testenv.Config{}, func(t *testing.T, xEnv *testenv.Environment) {
			// Query A
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:     `query A($id: Int!) { employee(id: $id) { id } }`,
				Variables: []byte(`{"id": 1}`),
			})
			assertCacheHeaders(t, res, cacheHit{})

			// Query B with different structure should miss
			res = xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:     `query B($id: Int!) { employee(id: $id) { id details { forename } } }`,
				Variables: []byte(`{"id": 1}`),
			})
			assertCacheHeaders(t, res, cacheHit{})

			// Query A again should hit its own cache
			res = xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:     `query A($id: Int!) { employee(id: $id) { id } }`,
				Variables: []byte(`{"id": 1}`),
			})
			assertCacheHeaders(t, res, cacheHit{normalization: true, variables: true, remapping: true})
		})
	})

	t.Run("List coercion with variables normalization cache", func(t *testing.T) {
		t.Parallel()
		testenv.Run(t, &testenv.Config{}, func(t *testing.T, xEnv *testenv.Environment) {
			// Test that list coercion works correctly with caching
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:     `query MyQuery($arg: [String!]!) { rootFieldWithListArg(arg: $arg) }`,
				Variables: []byte(`{"arg": "single"}`),
			})
			require.Equal(t, `{"data":{"rootFieldWithListArg":["single"]}}`, res.Body)
			assertCacheHeaders(t, res, cacheHit{})

			// Same structure should hit cache even with different value
			res = xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:     `query MyQuery($arg: [String!]!) { rootFieldWithListArg(arg: $arg) }`,
				Variables: []byte(`{"arg": "different"}`),
			})
			require.Equal(t, `{"data":{"rootFieldWithListArg":["different"]}}`, res.Body)
			// Normalization hits because the query structure is unchanged,
			// variables misses because the value differs,
			// and remapping hits because the structure remains the same.
			assertCacheHeaders(t, res, cacheHit{normalization: true, remapping: true})
		})
	})

}

func TestNormalizationCache(t *testing.T) {
	t.Parallel()

	testenv.Run(t, &testenv.Config{}, func(t *testing.T, xEnv *testenv.Environment) {
		res, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"Employee"`),
			Query:         `query Employee( $id: Int! = 4 $withAligators: Boolean! $withCats: Boolean! $skipDogs:Boolean! $skipMouses:Boolean! ) { employee(id: $id) { details { pets { name __typename ...AlligatorFields @include(if: $withAligators) ...CatFields @include(if: $withCats) ...DogFields @skip(if: $skipDogs) ...MouseFields @skip(if: $skipMouses) ...PonyFields @include(if: false) } } } } fragment AlligatorFields on Alligator { __typename class dangerous gender name } fragment CatFields on Cat { __typename class gender name type } fragment DogFields on Dog { __typename breed class gender name } fragment MouseFields on Mouse { __typename class gender name } fragment PonyFields on Pony { __typename class gender name }`,
			Variables:     []byte(`{"withAligators": true,"withCats": true,"skipDogs": false,"skipMouses": true}`),
		})
		require.NoError(t, err)
		require.Equal(t, "MISS", res.Response.Header.Get(core.NormalizationCacheHeader))
		require.Equal(t, `{"data":{"employee":{"details":{"pets":[{"name":"Abby","__typename":"Dog","breed":"GOLDEN_RETRIEVER","class":"MAMMAL","gender":"FEMALE"},{"name":"Survivor","__typename":"Pony"}]}}}}`, res.Body)
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"Employee"`),
			Query:         `query Employee( $id: Int! = 4 $withAligators: Boolean! $withCats: Boolean! $skipDogs:Boolean! $skipMouses:Boolean! ) { employee(id: $id) { details { pets { name __typename ...AlligatorFields @include(if: $withAligators) ...CatFields @include(if: $withCats) ...DogFields @skip(if: $skipDogs) ...MouseFields @skip(if: $skipMouses) ...PonyFields @include(if: false) } } } } fragment AlligatorFields on Alligator { __typename class dangerous gender name } fragment CatFields on Cat { __typename class gender name type } fragment DogFields on Dog { __typename breed class gender name } fragment MouseFields on Mouse { __typename class gender name } fragment PonyFields on Pony { __typename class gender name }`,
			Variables:     []byte(`{"withAligators": true,"withCats": true,"skipDogs": false,"skipMouses": true}`),
		})
		require.NoError(t, err)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))
		require.Equal(t, `{"data":{"employee":{"details":{"pets":[{"name":"Abby","__typename":"Dog","breed":"GOLDEN_RETRIEVER","class":"MAMMAL","gender":"FEMALE"},{"name":"Survivor","__typename":"Pony"}]}}}}`, res.Body)
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"Employee"`),
			Query:         `query Employee( $id: Int! = 4 $withAligators: Boolean! $withCats: Boolean! $skipDogs:Boolean! $skipMouses:Boolean! ) { employee(id: $id) { details { pets { name __typename ...AlligatorFields @include(if: $withAligators) ...CatFields @include(if: $withCats) ...DogFields @skip(if: $skipDogs) ...MouseFields @skip(if: $skipMouses) ...PonyFields @include(if: false) } } } } fragment AlligatorFields on Alligator { __typename class dangerous gender name } fragment CatFields on Cat { __typename class gender name type } fragment DogFields on Dog { __typename breed class gender name } fragment MouseFields on Mouse { __typename class gender name } fragment PonyFields on Pony { __typename class gender name }`,
			Variables:     []byte(`{"withCats": true,"skipDogs": false,"skipMouses": true,"withAligators": true}`),
		})
		require.NoError(t, err)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))
		require.Equal(t, `{"data":{"employee":{"details":{"pets":[{"name":"Abby","__typename":"Dog","breed":"GOLDEN_RETRIEVER","class":"MAMMAL","gender":"FEMALE"},{"name":"Survivor","__typename":"Pony"}]}}}}`, res.Body)
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"Employee"`),
			Query:         `query Employee( $id: Int! = 4 $withAligators: Boolean! $withCats: Boolean! $skipDogs:Boolean! $skipMouses:Boolean! ) { employee(id: $id) { details { pets { name __typename ...AlligatorFields @include(if: $withAligators) ...CatFields @include(if: $withCats) ...DogFields @skip(if: $skipDogs) ...MouseFields @skip(if: $skipMouses) ...PonyFields @include(if: false) } } } } fragment AlligatorFields on Alligator { __typename class dangerous gender name } fragment CatFields on Cat { __typename class gender name type } fragment DogFields on Dog { __typename breed class gender name } fragment MouseFields on Mouse { __typename class gender name } fragment PonyFields on Pony { __typename class gender name }`,
			Variables:     []byte(`{"withCats": true,"skipDogs": false,"skipMouses": true,"withAligators": false,"id": 3}`),
		})
		require.NoError(t, err)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))
		require.Equal(t, `{"data":{"employee":{"details":{"pets":[{"name":"Snappy","__typename":"Alligator"}]}}}}`, res.Body)
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"Employee"`),
			Query:         `query Employee( $id: Int! = 4 $withAligators: Boolean! $withCats: Boolean! $skipDogs:Boolean! $skipMouses:Boolean! ) { employee(id: $id) { details { pets { name __typename ...AlligatorFields @include(if: $withAligators) ...CatFields @include(if: $withCats) ...DogFields @skip(if: $skipDogs) ...MouseFields @skip(if: $skipMouses) ...PonyFields @include(if: false) } } } } fragment AlligatorFields on Alligator { __typename class dangerous gender name } fragment CatFields on Cat { __typename class gender name type } fragment DogFields on Dog { __typename breed class gender name } fragment MouseFields on Mouse { __typename class gender name } fragment PonyFields on Pony { __typename class gender name }`,
			Variables:     []byte(`{"withCats": true,"skipDogs": false,"skipMouses": true,"withAligators": false,"id": 3}`),
		})
		require.NoError(t, err)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))
		require.Equal(t, `{"data":{"employee":{"details":{"pets":[{"name":"Snappy","__typename":"Alligator"}]}}}}`, res.Body)
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"Employees"`),
			Query:         `query Employees( $withAligators: Boolean! $withCats: Boolean! $skipDogs:Boolean! $skipMouses:Boolean! ) { employees { details { pets { name __typename ...AlligatorFields @include(if: $withAligators) ...CatFields @include(if: $withCats) ...DogFields @skip(if: $skipDogs) ...MouseFields @skip(if: $skipMouses) ...PonyFields @include(if: false) } } } } fragment AlligatorFields on Alligator { __typename class dangerous gender name } fragment CatFields on Cat { __typename class gender name type } fragment DogFields on Dog { __typename breed class gender name } fragment MouseFields on Mouse { __typename class gender name } fragment PonyFields on Pony { __typename class gender name }`,
			Variables:     []byte(`{"withAligators": true,"withCats": true,"skipDogs": false,"skipMouses": true}`),
		})
		require.NoError(t, err)
		require.Equal(t, "MISS", res.Response.Header.Get(core.NormalizationCacheHeader))
		require.Equal(t, `{"data":{"employees":[{"details":{"pets":null}},{"details":{"pets":null}},{"details":{"pets":[{"name":"Snappy","__typename":"Alligator","class":"REPTILE","dangerous":"yes","gender":"UNKNOWN"}]}},{"details":{"pets":[{"name":"Abby","__typename":"Dog","breed":"GOLDEN_RETRIEVER","class":"MAMMAL","gender":"FEMALE"},{"name":"Survivor","__typename":"Pony"}]}},{"details":{"pets":[{"name":"Blotch","__typename":"Cat","class":"MAMMAL","gender":"FEMALE","type":"STREET"},{"name":"Grayone","__typename":"Cat","class":"MAMMAL","gender":"MALE","type":"STREET"},{"name":"Rusty","__typename":"Cat","class":"MAMMAL","gender":"MALE","type":"STREET"},{"name":"Manya","__typename":"Cat","class":"MAMMAL","gender":"FEMALE","type":"HOME"},{"name":"Peach","__typename":"Cat","class":"MAMMAL","gender":"MALE","type":"STREET"},{"name":"Panda","__typename":"Cat","class":"MAMMAL","gender":"MALE","type":"HOME"},{"name":"Mommy","__typename":"Cat","class":"MAMMAL","gender":"FEMALE","type":"STREET"},{"name":"Terry","__typename":"Cat","class":"MAMMAL","gender":"FEMALE","type":"HOME"},{"name":"Tilda","__typename":"Cat","class":"MAMMAL","gender":"FEMALE","type":"HOME"},{"name":"Vasya","__typename":"Cat","class":"MAMMAL","gender":"MALE","type":"HOME"}]}},{"details":{"pets":null}},{"details":{"pets":null}},{"details":{"pets":[{"name":"Vanson","__typename":"Mouse"}]}},{"details":{"pets":null}},{"details":{"pets":[{"name":"Pepper","__typename":"Cat","class":"MAMMAL","gender":"FEMALE","type":"HOME"}]}}]}}`, res.Body)
	})
}

func TestNormalizationCacheWithMultiOperationDocument(t *testing.T) {
	t.Parallel()

	t.Run("Should identify correct document after removing unused operations during normalization", func(t *testing.T) {
		t.Parallel()

		document := `query A {
  a: employee(id: 1) {
    id
    details {
      pets {
        name
      }
    }
  }
}

query B ($id: Int!) {
  b: employee(id: $id) {
    id
    details {
      pets {
        name
      }
    }
  }
}`

		testenv.Run(t, &testenv.Config{}, func(t *testing.T, xEnv *testenv.Environment) {
			res, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
				OperationName: []byte(`"A"`),
				Query:         document,
				Variables:     []byte(`{"id": 1234}`),
			})
			require.NoError(t, err)
			require.Equal(t, "MISS", res.Response.Header.Get(core.NormalizationCacheHeader))
			require.Equal(t, `{"data":{"a":{"id":1,"details":{"pets":null}}}}`, res.Body)

			res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
				OperationName: []byte(`"A"`),
				Query:         document,
				Variables:     []byte(`{"id": 12345}`),
			})
			require.NoError(t, err)
			require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))
			require.Equal(t, `{"data":{"a":{"id":1,"details":{"pets":null}}}}`, res.Body)

			res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
				OperationName: []byte(`"B"`),
				Query:         document,
				Variables:     []byte(`{"id": 1}`),
			})
			require.NoError(t, err)
			require.Equal(t, "MISS", res.Response.Header.Get(core.NormalizationCacheHeader))
			require.Equal(t, `{"data":{"b":{"id":1,"details":{"pets":null}}}}`, res.Body)

			res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
				OperationName: []byte(`"B"`),
				Query:         document,
				Variables:     []byte(`{"id": 3}`),
			})
			require.NoError(t, err)
			require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))
			require.Equal(t, `{"data":{"b":{"id":3,"details":{"pets":[{"name":"Snappy"}]}}}}`, res.Body)
		})
	})
}

func TestDefaultValuesForSkipInclude(t *testing.T) {
	t.Parallel()

	testenv.Run(t, &testenv.Config{}, func(t *testing.T, xEnv *testenv.Environment) {
		res, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($yes: Boolean! = true) { employee(id: 1) { details { forename surname @include(if: $yes) } } }`,
			Variables:     []byte(`{}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"employee":{"details":{"forename":"Jens","surname":"Neuse"}}}}`, res.Body)
		require.Equal(t, "MISS", res.Response.Header.Get(core.NormalizationCacheHeader))
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($yes: Boolean! = true) { employee(id: 1) { details { forename surname @include(if: $yes) } } }`,
			Variables:     []byte(`{}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"employee":{"details":{"forename":"Jens","surname":"Neuse"}}}}`, res.Body)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($yes: Boolean! = true) { employee(id: 1) { details { forename surname @include(if: $yes) } } }`,
			Variables:     []byte(`{"yes": false}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"employee":{"details":{"forename":"Jens"}}}}`, res.Body)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($yes: Boolean! = true) { employee(id: 1) { details { forename surname @include(if: $yes) } } }`,
			Variables:     []byte(`{"yes": false}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"employee":{"details":{"forename":"Jens"}}}}`, res.Body)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($yes: Boolean! = true) { employee(id: 1) { details { forename surname @include(if: $yes) } } }`,
			Variables:     []byte(`{"yes": true}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"employee":{"details":{"forename":"Jens","surname":"Neuse"}}}}`, res.Body)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($yes: Boolean! = true) { employee(id: 1) { details { forename surname @include(if: $yes) } } }`,
			Variables:     []byte(`{"yes": true}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"employee":{"details":{"forename":"Jens","surname":"Neuse"}}}}`, res.Body)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))
	})
}

func TestNormalizationCacheWithNestedVariables(t *testing.T) {
	t.Parallel()

	testenv.Run(t, &testenv.Config{
		ModifyEngineExecutionConfiguration: func(cfg *config.EngineExecutionConfiguration) {
			cfg.EnableNormalizationCache = true
		},
	}, func(t *testing.T, xEnv *testenv.Environment) {
		res, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"NormalizationQuery"`),
			Query:         `query NormalizationQuery ($arg: String!) {rootFieldWithInput(arg: {string: $arg})}`,
			Variables:     []byte(`{"arg":"a"}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithInput":"a"}}`, res.Body)
		require.Equal(t, "MISS", res.Response.Header.Get(core.NormalizationCacheHeader))
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"NormalizationQuery"`),
			Query:         `query NormalizationQuery ($arg: String!) {rootFieldWithInput(arg: {string: $arg})}`,
			Variables:     []byte(`{"arg":"a"}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithInput":"a"}}`, res.Body)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"NormalizationQuery"`),
			Query:         `query NormalizationQuery ($arg: String!) {rootFieldWithInput(arg: {string: $arg})}`,
			Variables:     []byte(`{"arg":"b"}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithInput":"b"}}`, res.Body)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))

		// rootFieldWithListOfInputArg
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"NormalizationQuery"`),
			Query:         `query NormalizationQuery ($arg: String!) {rootFieldWithListOfInputArg(arg: {arg: $arg}){arg}}`,
			Variables:     []byte(`{"arg":"a"}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithListOfInputArg":[{"arg":"a"}]}}`, res.Body)
		require.Equal(t, "MISS", res.Response.Header.Get(core.NormalizationCacheHeader))
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"NormalizationQuery"`),
			Query:         `query NormalizationQuery ($arg: String!) {rootFieldWithListOfInputArg(arg: {arg: $arg}){arg}}`,
			Variables:     []byte(`{"arg":"a"}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithListOfInputArg":[{"arg":"a"}]}}`, res.Body)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"NormalizationQuery"`),
			Query:         `query NormalizationQuery ($arg: String!) {rootFieldWithListOfInputArg(arg: {arg: $arg}){arg}}`,
			Variables:     []byte(`{"arg":"b"}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithListOfInputArg":[{"arg":"b"}]}}`, res.Body)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))
	})
}

func TestWithoutNormalizationCache(t *testing.T) {
	t.Parallel()

	testenv.Run(t, &testenv.Config{
		ModifyEngineExecutionConfiguration: func(cfg *config.EngineExecutionConfiguration) {
			cfg.EnableNormalizationCache = false
		},
	}, func(t *testing.T, xEnv *testenv.Environment) {
		res, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"Employee"`),
			Query:         `query Employee( $id: Int! = 4 $withAligators: Boolean! $withCats: Boolean! $skipDogs:Boolean! $skipMouses:Boolean! ) { employee(id: $id) { details { pets { name __typename ...AlligatorFields @include(if: $withAligators) ...CatFields @include(if: $withCats) ...DogFields @skip(if: $skipDogs) ...MouseFields @skip(if: $skipMouses) ...PonyFields @include(if: false) } } } } fragment AlligatorFields on Alligator { __typename class dangerous gender name } fragment CatFields on Cat { __typename class gender name type } fragment DogFields on Dog { __typename breed class gender name } fragment MouseFields on Mouse { __typename class gender name } fragment PonyFields on Pony { __typename class gender name }`,
			Variables:     []byte(`{"withAligators": true,"withCats": true,"skipDogs": false,"skipMouses": true}`),
		})
		require.NoError(t, err)
		require.Equal(t, "MISS", res.Response.Header.Get(core.NormalizationCacheHeader))
		require.Equal(t, `{"data":{"employee":{"details":{"pets":[{"name":"Abby","__typename":"Dog","breed":"GOLDEN_RETRIEVER","class":"MAMMAL","gender":"FEMALE"},{"name":"Survivor","__typename":"Pony"}]}}}}`, res.Body)
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"Employee"`),
			Query:         `query Employee( $id: Int! = 4 $withAligators: Boolean! $withCats: Boolean! $skipDogs:Boolean! $skipMouses:Boolean! ) { employee(id: $id) { details { pets { name __typename ...AlligatorFields @include(if: $withAligators) ...CatFields @include(if: $withCats) ...DogFields @skip(if: $skipDogs) ...MouseFields @skip(if: $skipMouses) ...PonyFields @include(if: false) } } } } fragment AlligatorFields on Alligator { __typename class dangerous gender name } fragment CatFields on Cat { __typename class gender name type } fragment DogFields on Dog { __typename breed class gender name } fragment MouseFields on Mouse { __typename class gender name } fragment PonyFields on Pony { __typename class gender name }`,
			Variables:     []byte(`{"withAligators": true,"withCats": true,"skipDogs": false,"skipMouses": true}`),
		})
		require.NoError(t, err)
		require.Equal(t, "MISS", res.Response.Header.Get(core.NormalizationCacheHeader))
		require.Equal(t, `{"data":{"employee":{"details":{"pets":[{"name":"Abby","__typename":"Dog","breed":"GOLDEN_RETRIEVER","class":"MAMMAL","gender":"FEMALE"},{"name":"Survivor","__typename":"Pony"}]}}}}`, res.Body)
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($arg: [[String!]!]! = "a") {rootFieldWithNestedListArg(arg: $arg)}`,
			Variables:     []byte(`{"arg": "b"}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithNestedListArg":[["b"]]}}`, res.Body)
		require.Equal(t, "MISS", res.Response.Header.Get(core.NormalizationCacheHeader))
	})
}

func TestWithInputListCoercion(t *testing.T) {
	t.Parallel()

	testenv.Run(t, &testenv.Config{}, func(t *testing.T, xEnv *testenv.Environment) {
		res, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($arg: [String!]!) {rootFieldWithListArg(arg: $arg)}`,
			Variables:     []byte(`{"arg": "a"}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithListArg":["a"]}}`, res.Body)
		require.Equal(t, "MISS", res.Response.Header.Get(core.NormalizationCacheHeader))
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($arg: [String!]!) {rootFieldWithListArg(arg: $arg)}`,
			Variables:     []byte(`{"arg": "a"}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithListArg":["a"]}}`, res.Body)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($arg: [String!]!) {rootFieldWithListArg(arg: $arg)}`,
			Variables:     []byte(`{"arg": "a"}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithListArg":["a"]}}`, res.Body)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))

		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($arg: [String!]! = "a") {rootFieldWithListArg(arg: $arg)}`,
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithListArg":["a"]}}`, res.Body)
		require.Equal(t, "MISS", res.Response.Header.Get(core.NormalizationCacheHeader))
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($arg: [String!]! = "a") {rootFieldWithListArg(arg: $arg)}`,
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithListArg":["a"]}}`, res.Body)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($arg: [String!]! = "a") {rootFieldWithListArg(arg: $arg)}`,
			Variables:     []byte(`{"arg": "b"}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithListArg":["b"]}}`, res.Body)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))

		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($arg: [EnumType!]!) {rootFieldWithListOfEnumArg(arg: $arg)}`,
			Variables:     []byte(`{"arg": "A"}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithListOfEnumArg":["A"]}}`, res.Body)
		require.Equal(t, "MISS", res.Response.Header.Get(core.NormalizationCacheHeader))
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($arg: [EnumType!]!) {rootFieldWithListOfEnumArg(arg: $arg)}`,
			Variables:     []byte(`{"arg": "B"}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithListOfEnumArg":["B"]}}`, res.Body)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))

		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($arg: [InputType!]!) {rootFieldWithListOfInputArg(arg: $arg){arg}}`,
			Variables:     []byte(`{"arg": {"arg": "a"}}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithListOfInputArg":[{"arg":"a"}]}}`, res.Body)
		require.Equal(t, "MISS", res.Response.Header.Get(core.NormalizationCacheHeader))
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($arg: [InputType!]!) {rootFieldWithListOfInputArg(arg: $arg){arg}}`,
			Variables:     []byte(`{"arg": {"arg": "b"}}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithListOfInputArg":[{"arg":"b"}]}}`, res.Body)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))

		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($arg: [[String!]!]!) {rootFieldWithNestedListArg(arg: $arg)}`,
			Variables:     []byte(`{"arg": "a"}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithNestedListArg":[["a"]]}}`, res.Body)
		require.Equal(t, "MISS", res.Response.Header.Get(core.NormalizationCacheHeader))
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($arg: [[String!]!]!) {rootFieldWithNestedListArg(arg: $arg)}`,
			Variables:     []byte(`{"arg": "a"}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithNestedListArg":[["a"]]}}`, res.Body)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($arg: [[String!]!]!) {rootFieldWithNestedListArg(arg: $arg)}`,
			Variables:     []byte(`{"arg": "b"}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithNestedListArg":[["b"]]}}`, res.Body)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))

		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($arg: [[String!]!]! = "a") {rootFieldWithNestedListArg(arg: $arg)}`,
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithNestedListArg":[["a"]]}}`, res.Body)
		require.Equal(t, "MISS", res.Response.Header.Get(core.NormalizationCacheHeader))
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($arg: [[String!]!]! = "a") {rootFieldWithNestedListArg(arg: $arg)}`,
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithNestedListArg":[["a"]]}}`, res.Body)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($arg: [[String!]!]! = "a") {rootFieldWithNestedListArg(arg: $arg)}`,
			Variables:     []byte(`{"arg": "b"}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithNestedListArg":[["b"]]}}`, res.Body)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))

		// nested lists enum
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($arg: InputArg!) {rootFieldWithInput(arg: $arg)}`,
			Variables:     []byte(`{"arg":{"enums":"A"}}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithInput":"A"}}`, res.Body)
		require.Equal(t, "MISS", res.Response.Header.Get(core.NormalizationCacheHeader))
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($arg: InputArg!) {rootFieldWithInput(arg: $arg)}`,
			Variables:     []byte(`{"arg":{"enums":"B"}}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithInput":"B"}}`, res.Body)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))

		// nested lists string
		res, err = xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			OperationName: []byte(`"MyQuery"`),
			Query:         `query MyQuery($arg: InputArg!) {rootFieldWithInput(arg: $arg)}`,
			Variables:     []byte(`{"arg":{"strings":"a"}}`),
		})
		require.NoError(t, err)
		require.Equal(t, `{"data":{"rootFieldWithInput":"a"}}`, res.Body)
		require.Equal(t, "HIT", res.Response.Header.Get(core.NormalizationCacheHeader))
	})
}
