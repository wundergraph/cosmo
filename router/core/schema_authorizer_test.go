package core

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/zap"

	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestSchemaAuthorizerRequiresAProtectedField(t *testing.T) {
	require.Nil(t, newSchemaAuthorizer(&CosmoAuthorizerOptions{}))
	open := []*nodev1.FieldConfiguration{nil, {}, fieldConfig("Query", "open")}
	require.Nil(t, newSchemaAuthorizer(&CosmoAuthorizerOptions{FieldConfigurations: open, RejectOperationIfUnauthorized: true, EnablePreFetchFieldAuthorization: true}))

	authenticated := fieldConfig("Query", "private")
	authenticated.AuthorizationConfiguration.RequiresAuthentication = true
	for _, field := range []*nodev1.FieldConfiguration{authenticated, fieldConfig("Query", "limited", []string{"read"})} {
		opts := &CosmoAuthorizerOptions{FieldConfigurations: []*nodev1.FieldConfiguration{{}, field}, RejectOperationIfUnauthorized: true, EnablePreFetchFieldAuthorization: true}
		require.Equal(t, NewCosmoAuthorizer(opts), newSchemaAuthorizer(opts))
	}
}

func staticFieldHandler(tb testing.TB, authorizer *CosmoAuthorizer) *GraphQLHandler {
	return NewGraphQLHandler(HandlerOptions{
		Authorizer:     authorizer,
		Log:            zap.NewNop(),
		TracerProvider: noop.NewTracerProvider(),
		Executor:       &Executor{Resolver: resolve.New(tb.Context(), resolve.ResolverOptions{})},
	})
}

func staticFieldRequest(protected, authenticated bool, scopes ...string) *http.Request {
	req := httptest.NewRequestWithContext(resolveContext(authenticated, scopes...).Context(), http.MethodPost, "/graphql", nil)
	info := &resolve.GraphQLResponseInfo{OperationType: ast.OperationTypeQuery}
	if protected {
		info.AuthorizationCoordinates = []resolve.AuthorizationCoordinate{{DataSourceID: "products", Coordinate: coordinate("Query", "label")}}
	}
	response := &resolve.GraphQLResponse{
		Info: info,
		Data: &resolve.Object{Fields: []*resolve.Field{{
			Name: []byte("label"), Value: &resolve.StaticString{Value: "ok"},
			Info: &resolve.FieldInfo{
				Name: "label", ExactParentTypeName: "Query", ParentTypeNames: []string{"Query"},
				Source:               resolve.TypeFieldSource{IDs: []string{"products"}, Names: []string{"products"}},
				HasAuthorizationRule: protected,
			},
		}}},
	}
	rc := &requestContext{request: req, logger: zap.NewNop(), telemetry: &requestTelemetryAttributes{}, operation: &operationContext{
		opType: OperationTypeQuery, preparedPlan: &planWithMetaData{preparedPlan: &plan.SynchronousResponsePlan{Response: response}},
	}}
	return req.WithContext(withRequestContext(req.Context(), rc))
}

func TestUnauthorizedHookErrorWithoutASchemaAuthorizer(t *testing.T) {
	handler := staticFieldHandler(t, nil)
	ctx := resolve.NewContext(staticFieldRequest(false, false).Context())
	check := func(ctx *resolve.Context) {
		t.Helper()
		rec := httptest.NewRecorder()
		handler.WriteError(ctx, ErrUnauthorized, nil, rec)
		require.Equal(t, http.StatusOK, rec.Code)
		require.JSONEq(t, `{"errors":[{"message":"Unauthorized"}],"data":null}`, rec.Body.String())
	}
	check(ctx)
	// An extension supplied by a hook must not be rendered by a nil authorizer.
	ctx = WithAuthorizationExtension(ctx)
	a := NewCosmoAuthorizer(&CosmoAuthorizerOptions{})
	a.addMissingScopes(ctx, coordinate("Query", "label"), []*nodev1.Scopes{{RequiredAndScopes: []string{"read"}}}, nil)
	require.True(t, a.HasResponseExtensionData(ctx))
	check(ctx)
}

func TestSchemaAuthorizerMatchesUnconditionalInstallation(t *testing.T) {
	open := &nodev1.FieldConfiguration{
		TypeName: "Query", FieldName: "label",
		ArgumentsConfiguration: []*nodev1.ArgumentConfiguration{{Name: "language"}},
	}
	authenticated := fieldConfig("Query", "label")
	authenticated.AuthorizationConfiguration.RequiresAuthentication = true
	for _, tc := range []struct {
		name          string
		rule          *nodev1.FieldConfiguration
		authenticated bool
		scopes        []string
	}{
		{"unprotected field", nil, false, nil},
		{"authenticated on an unprotected schema", nil, true, []string{"read"}},
		{"arguments only with anonymous caller", open, false, nil},
		{"arguments only with authenticated caller", open, true, []string{"read"}},
		{"authentication required with anonymous caller", authenticated, false, nil},
		{"authentication required without scopes", authenticated, true, nil},
		{"anonymous access denied", fieldConfig("Query", "label", []string{"read"}), false, nil},
		{"scope missing", fieldConfig("Query", "label", []string{"read"}), true, []string{"other"}},
		{"scope granted", fieldConfig("Query", "label", []string{"read"}), true, []string{"read"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, prefetch := range []bool{false, true} {
				for _, reject := range []bool{false, true} {
					opts := &CosmoAuthorizerOptions{EnablePreFetchFieldAuthorization: prefetch, RejectOperationIfUnauthorized: reject}
					if tc.rule != nil {
						opts.FieldConfigurations = []*nodev1.FieldConfiguration{tc.rule}
					}
					run := func(a *CosmoAuthorizer) *httptest.ResponseRecorder {
						rec := httptest.NewRecorder()
						staticFieldHandler(t, a).ServeHTTP(rec, staticFieldRequest(fieldHasAuthorizationRule(tc.rule), tc.authenticated, tc.scopes...))
						return rec
					}
					want := run(NewCosmoAuthorizer(opts))
					got := run(newSchemaAuthorizer(opts))
					require.Equal(t, want.Code, got.Code)
					require.Equal(t, want.Header(), got.Header())
					require.Equal(t, want.Body.String(), got.Body.String())
					if !fieldHasAuthorizationRule(tc.rule) || (tc.rule == authenticated && tc.authenticated) {
						require.Equal(t, `{"data":{"label":"ok"}}`, got.Body.String())
					} else if tc.rule == authenticated {
						require.Contains(t, got.Body.String(), `"errors"`)
						require.NotContains(t, got.Body.String(), `"label":"ok"`)
					}
				}
			}
		})
	}
}

func BenchmarkUnprotectedQuery(b *testing.B) {
	handler := staticFieldHandler(b, newSchemaAuthorizer(&CosmoAuthorizerOptions{}))
	var operationID atomic.Uint64
	newRun := func() func() {
		req := staticFieldRequest(false, false)
		// Give each worker a distinct key so inbound singleflight never coalesces requests.
		getRequestContext(req.Context()).operation.internalHash = operationID.Add(1)
		rec := httptest.NewRecorder()
		return func() {
			rec.Body.Reset()
			handler.ServeHTTP(rec, req)
		}
	}
	b.Run("serial", func(b *testing.B) {
		run := newRun()
		run()
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			run()
		}
	})
	b.Run("parallel", func(b *testing.B) {
		newRun()()
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			run := newRun()
			for pb.Next() {
				run()
			}
		})
	})
}
