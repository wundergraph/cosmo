package core

import (
	"context"
	"fmt"
	"net/http"

	"github.com/wundergraph/cosmo/router/pkg/authentication"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

// PolicyDecider returns the policies that the request is granted, out of the required policies of
// the operation.
type PolicyDecider interface {
	Decide(ctx context.Context, required []string) (granted []string, err error)
}

type modulePolicyDecider struct {
	handler PolicyDecisionHandler
}

// Only the policy module needs a request with a lifetime scoped to its decision.
type webSocketPolicyContext struct {
	RequestContext
	request *http.Request
}

func (c *webSocketPolicyContext) Request() *http.Request {
	return c.request
}

func (c *webSocketPolicyContext) SetAuthenticationScopes(scopes []string) {
	c.RequestContext.SetAuthenticationScopes(scopes)
	// Setting the first scopes can add authentication to an anonymous request.
	if authentication.FromContext(c.request.Context()) == nil {
		c.request = c.request.WithContext(authentication.NewContext(c.request.Context(), c.Authentication()))
	}
}

func (d *modulePolicyDecider) Decide(ctx context.Context, required []string) ([]string, error) {
	reqCtx := getRequestContext(ctx)
	if reqCtx == nil {
		return nil, fmt.Errorf("policy module requires a request context")
	}
	if reqCtx.operation == nil || reqCtx.operation.protocol != OperationProtocolWS {
		return d.handler.DecidePolicies(reqCtx, required)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// The HTTP server cancels the upgrade request when ServeHTTP returns.
	// Keep the request values without inheriting that cancellation.
	withoutUpgradeCancel := context.WithoutCancel(reqCtx.request.Context())

	// The module needs the request only until DecidePolicies returns.
	decisionCtx, cancel := context.WithCancel(withoutUpgradeCancel)
	defer cancel()

	// Graph shutdown must also cancel a decision that is still in progress.
	stopShutdownHook := context.AfterFunc(ctx, cancel)
	defer stopShutdownHook()

	return d.handler.DecidePolicies(&webSocketPolicyContext{
		RequestContext: reqCtx,
		request:        reqCtx.request.WithContext(decisionCtx),
	}, required)
}

func newPolicyDecider(cfg config.PolicyConfiguration, handler PolicyDecisionHandler) (PolicyDecider, error) {
	switch cfg.Source {
	case "":
		return nil, nil
	case "module":
		if handler == nil {
			return nil, fmt.Errorf("authorization.policies.source module requires a PolicyDecisionHandler")
		}
		return &modulePolicyDecider{handler: handler}, nil
	default:
		return nil, fmt.Errorf("unknown policy source %q", cfg.Source)
	}
}
