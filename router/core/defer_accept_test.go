package core

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestDeferAccept(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		accept  string
		verdict deferAcceptVerdict
		spec    string
	}{
		{name: "no Accept header", accept: "", verdict: deferAcceptCompatible},
		{name: "bare multipart/mixed", accept: "multipart/mixed", verdict: deferAcceptCompatible},
		{name: "supported incrementalSpec", accept: "multipart/mixed;incrementalSpec=v0.2", verdict: deferAcceptCompatible},
		{name: "supported incrementalSpec with spaces and other params", accept: "multipart/mixed; boundary=graphql; incrementalSpec=v0.2", verdict: deferAcceptCompatible},
		{name: "Apollo Client GraphQL17Alpha9Handler", accept: "multipart/mixed;incrementalSpec=v0.2,application/graphql-response+json,application/json;q=0.9", verdict: deferAcceptCompatible},
		{name: "Apollo Client Defer20220824Handler", accept: "multipart/mixed;deferSpec=20220824,application/graphql-response+json,application/json;q=0.9", verdict: deferAcceptLegacy},
		{name: "Apollo Client 3", accept: "multipart/mixed;deferSpec=20220824,application/json", verdict: deferAcceptLegacy},
		{name: "deferSpec only", accept: "multipart/mixed;deferSpec=20220824", verdict: deferAcceptLegacy},
		{name: "deferSpec with spaces and other params", accept: "multipart/mixed; boundary=graphql; deferSpec=20220824", verdict: deferAcceptLegacy},
		{name: "other incrementalSpec version", accept: "multipart/mixed;incrementalSpec=v0.1", verdict: deferAcceptUnsupportedSpec, spec: "incrementalSpec=v0.1"},
		{name: "other deferSpec version", accept: "multipart/mixed;deferSpec=20230101", verdict: deferAcceptUnsupportedSpec, spec: "deferSpec=20230101"},
		{name: "deferSpec before incrementalSpec", accept: "multipart/mixed;deferSpec=20220824, multipart/mixed;incrementalSpec=v0.2", verdict: deferAcceptCompatible},
		{name: "incrementalSpec before deferSpec", accept: "multipart/mixed;incrementalSpec=v0.2, multipart/mixed;deferSpec=20220824", verdict: deferAcceptCompatible},
		{name: "deferSpec before bare multipart/mixed", accept: "multipart/mixed;deferSpec=20220824, multipart/mixed", verdict: deferAcceptCompatible},
		{name: "bare multipart/mixed before deferSpec", accept: "multipart/mixed, multipart/mixed;deferSpec=20220824", verdict: deferAcceptCompatible},
		{name: "other deferSpec version before supported incrementalSpec", accept: "multipart/mixed;deferSpec=20230101, multipart/mixed;incrementalSpec=v0.2", verdict: deferAcceptCompatible},
		{name: "other incrementalSpec version before bare multipart/mixed", accept: "multipart/mixed;incrementalSpec=v0.1, multipart/mixed", verdict: deferAcceptCompatible},
		{name: "deferSpec next to other incrementalSpec version", accept: "multipart/mixed;incrementalSpec=v0.1, multipart/mixed;deferSpec=20220824", verdict: deferAcceptLegacy},
		{name: "deferSpec next to other deferSpec version", accept: "multipart/mixed;deferSpec=20230101, multipart/mixed;deferSpec=20220824", verdict: deferAcceptLegacy},
		{name: "deferSpec next to a wildcard", accept: "multipart/mixed;deferSpec=20220824, */*", verdict: deferAcceptLegacy},
		{name: "deferSpec next to a multipart wildcard", accept: "multipart/*, multipart/mixed;deferSpec=20220824", verdict: deferAcceptLegacy},
		{name: "unsupported spec next to a wildcard", accept: "multipart/mixed;deferSpec=20230101, */*", verdict: deferAcceptUnsupportedSpec, spec: "deferSpec=20230101"},
		{name: "any wildcard", accept: "*/*", verdict: deferAcceptCompatible},
		{name: "multipart wildcard", accept: "multipart/*", verdict: deferAcceptCompatible},
		{name: "json with wildcard fallback", accept: "application/json, */*;q=0.1", verdict: deferAcceptCompatible},
		{name: "json only", accept: "application/json", verdict: deferAcceptNoMultipart},
		{name: "unparsable element is ignored", accept: "multipart/mixed;=broken, application/json", verdict: deferAcceptNoMultipart},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req, err := http.NewRequest(http.MethodPost, "http://router.local/graphql", nil)
			require.NoError(t, err)
			if tc.accept != "" {
				req.Header.Set("Accept", tc.accept)
			}

			verdict, spec := deferAccept(req)
			assert.Equal(t, tc.verdict, verdict)
			assert.Equal(t, tc.spec, spec)
		})
	}
}

func TestCheckDeferAcceptSelectsResponseFormat(t *testing.T) {
	t.Parallel()

	const legacyAccept = "multipart/mixed;deferSpec=20220824,application/json"

	cases := []struct {
		name   string
		plan   plan.Plan
		accept string
		format resolve.DeferResponseFormat
	}{
		{name: "defer plan with deferSpec=20220824", plan: &plan.DeferResponsePlan{}, accept: legacyAccept, format: resolve.DeferResponseFormatLegacy},
		{name: "defer plan with incrementalSpec=v0.2", plan: &plan.DeferResponsePlan{}, accept: "multipart/mixed;incrementalSpec=v0.2", format: resolve.DeferResponseFormatV02},
		{name: "defer plan with both formats", plan: &plan.DeferResponsePlan{}, accept: "multipart/mixed;deferSpec=20220824, multipart/mixed;incrementalSpec=v0.2", format: resolve.DeferResponseFormatV02},
		{name: "plan without defer with deferSpec=20220824", plan: &plan.SynchronousResponsePlan{}, accept: legacyAccept, format: resolve.DeferResponseFormatV02},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req := httptest.NewRequest(http.MethodPost, "http://router.local/graphql", nil)
			req.Header.Set("Accept", tc.accept)
			s := &handlerScope{
				r: req,
				requestContext: &requestContext{
					operation: &operationContext{preparedPlan: &planWithMetaData{preparedPlan: tc.plan}},
				},
			}

			require.NoError(t, s.checkDeferAccept())
			assert.Equal(t, tc.format, s.requestContext.operation.executionOptions.DeferResponseFormat)
		})
	}
}

func TestCheckDeferAcceptRejectsUnsupportedSpec(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest(http.MethodPost, "http://router.local/graphql", nil)
	req.Header.Set("Accept", "multipart/mixed;deferSpec=20230101")
	s := &handlerScope{
		r: req,
		requestContext: &requestContext{
			operation: &operationContext{preparedPlan: &planWithMetaData{preparedPlan: &plan.DeferResponsePlan{}}},
		},
	}

	var httpErr *httpGraphqlError
	require.ErrorAs(t, s.checkDeferAccept(), &httpErr)
	assert.Equal(t, ExtCodeErrDeferSpecNotSupported, httpErr.extensionCode)
	assert.Equal(t, "the router received a query with the @defer directive but the client requested the "+
		"incremental delivery format 'deferSpec=20230101', while the router implements 'incrementalSpec=v0.2' "+
		"and 'deferSpec=20220824'. Use a client that supports one of these formats", httpErr.message)
}
