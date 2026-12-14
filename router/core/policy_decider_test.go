package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/pkg/authentication"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

// headerPolicyModule grants the policies that the request names in the X-Policy header.
type headerPolicyModule struct{}

func (headerPolicyModule) DecidePolicies(ctx RequestContext, required []string) ([]string, error) {
	return ctx.Request().Header.Values("X-Policy"), nil
}

type policyModuleFunc func(RequestContext, []string) ([]string, error)

func (f policyModuleFunc) DecidePolicies(ctx RequestContext, required []string) ([]string, error) {
	return f(ctx, required)
}

func TestPolicyDecider(t *testing.T) {
	t.Parallel()

	t.Run("no source configures no decider", func(t *testing.T) {
		t.Parallel()
		d, err := newPolicyDecider(config.PolicyConfiguration{}, headerPolicyModule{})
		require.NoError(t, err)
		require.Nil(t, d)
	})

	t.Run("the module source requires a module", func(t *testing.T) {
		t.Parallel()
		_, err := newPolicyDecider(config.PolicyConfiguration{Source: "module"}, nil)
		require.Error(t, err)
	})

	t.Run("an unknown source fails", func(t *testing.T) {
		t.Parallel()
		_, err := newPolicyDecider(config.PolicyConfiguration{Source: "unknown"}, headerPolicyModule{})
		require.Error(t, err)
	})

	t.Run("the module decider passes the request context to the module", func(t *testing.T) {
		t.Parallel()
		d, err := newPolicyDecider(config.PolicyConfiguration{Source: "module"}, headerPolicyModule{})
		require.NoError(t, err)

		request := httptest.NewRequest(http.MethodPost, "/graphql", nil)
		request.Header.Add("X-Policy", "a")
		reqCtx := buildRequestContext(requestContextOptions{r: request})
		granted, err := d.Decide(withRequestContext(context.Background(), reqCtx), []string{"a"})
		require.NoError(t, err)
		require.Equal(t, []string{"a"}, granted)
	})

	for _, tt := range []struct {
		name     string
		shutdown bool
	}{
		{
			name: "the WebSocket module request ends when the decision returns",
		},
		{
			name:     "the WebSocket module request ends on graph shutdown",
			shutdown: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				graphCtx, shutdown := context.WithCancel(t.Context())
				defer shutdown()
				auth := authentication.NewEmptyAuthentication(authentication.DefaultScopeClaim)
				upgradeCtx, cancelUpgrade := context.WithCancel(authentication.NewContext(graphCtx, auth))
				cancelUpgrade()
				request := httptest.NewRequestWithContext(upgradeCtx, http.MethodGet, "/graphql", nil)
				reqCtx := buildRequestContext(requestContextOptions{
					r: request,
					operationContext: &operationContext{
						protocol: OperationProtocolWS,
					},
				})

				var moduleRequest *http.Request
				d := &modulePolicyDecider{
					handler: policyModuleFunc(func(ctx RequestContext, required []string) ([]string, error) {
						moduleRequest = ctx.Request()
						moduleCtx := moduleRequest.Context()
						require.NoError(t, moduleCtx.Err())
						require.Same(t, auth, authentication.FromContext(moduleCtx))
						require.NotSame(t, request, moduleRequest)
						require.Same(t, request, reqCtx.Request())
						require.Same(t, upgradeCtx, request.Context())

						if tt.shutdown {
							shutdown()
							synctest.Wait()
							require.ErrorIs(t, moduleCtx.Err(), context.Canceled)
						}
						return required, nil
					}),
				}

				granted, err := d.Decide(withRequestContext(graphCtx, reqCtx), []string{"a"})
				require.NoError(t, err)
				require.Equal(t, []string{"a"}, granted)
				require.ErrorIs(t, moduleRequest.Context().Err(), context.Canceled)
				require.Same(t, request, reqCtx.Request())
				require.Same(t, upgradeCtx, request.Context())
			})
		})
	}

	t.Run("the WebSocket request reflects scopes added by the policy module", func(t *testing.T) {
		t.Parallel()

		reqCtx := buildRequestContext(requestContextOptions{
			r: httptest.NewRequest(http.MethodGet, "/graphql", nil),
			operationContext: &operationContext{
				protocol: OperationProtocolWS,
			},
		})
		d := &modulePolicyDecider{
			handler: policyModuleFunc(func(ctx RequestContext, required []string) ([]string, error) {
				require.Nil(t, ctx.Authentication())
				ctx.SetAuthenticationScopes([]string{"read"})
				require.Same(t, ctx.Authentication(), authentication.FromContext(ctx.Request().Context()))
				require.NoError(t, ctx.Request().Context().Err())
				return required, nil
			}),
		}
		_, err := d.Decide(withRequestContext(t.Context(), reqCtx), []string{"a"})
		require.NoError(t, err)
		require.Equal(t, []string{"read"}, reqCtx.Authentication().Scopes())
		require.NoError(t, reqCtx.Request().Context().Err())
	})

	t.Run("the module decider fails without a request context", func(t *testing.T) {
		t.Parallel()
		d, err := newPolicyDecider(config.PolicyConfiguration{Source: "module"}, headerPolicyModule{})
		require.NoError(t, err)

		_, err = d.Decide(context.Background(), []string{"a"})
		require.Error(t, err)
	})
}
