package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
	"github.com/wundergraph/cosmo/router/pkg/authentication"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

// policyFieldConfig builds a FieldConfiguration for a coordinate whose authorization requires the given
// OR-of-ANDs policies. Each inner slice is an AND group; the field is authorized if any group matches.
func policyFieldConfig(typeName, fieldName string, requiredOrPolicies ...[]string) *nodev1.FieldConfiguration {
	orPolicies := make([]*nodev1.Policies, 0, len(requiredOrPolicies))
	for _, and := range requiredOrPolicies {
		orPolicies = append(orPolicies, &nodev1.Policies{RequiredAndPolicies: and})
	}
	return &nodev1.FieldConfiguration{
		TypeName:  typeName,
		FieldName: fieldName,
		AuthorizationConfiguration: &nodev1.AuthorizationConfiguration{
			RequiredOrPolicies: orPolicies,
		},
	}
}

// policyContext builds a resolve.Context like resolveContext and stores the granted policies on it, as
// decidePolicies does for an operation.
func policyContext(granted []string, authenticated bool, scopes ...string) *resolve.Context {
	ctx := resolveContext(authenticated, scopes...)
	return ctx.WithContext(context.WithValue(ctx.Context(), grantedPoliciesKey{}, granted))
}

// recordingPolicyDecider grants the policy "a", or the policies in granted when set, and records how often
// and with which policies it was asked.
type recordingPolicyDecider struct {
	calls    int
	required []string
	granted  []string
	err      error
}

func (d *recordingPolicyDecider) Decide(ctx context.Context, required []string) ([]string, error) {
	d.calls++
	d.required = required
	if d.granted != nil {
		return d.granted, d.err
	}
	return []string{"a"}, d.err
}

func TestCosmoAuthorizer_Policies(t *testing.T) {
	t.Parallel()

	missingPolicies := &resolve.AuthorizationDeny{
		Reason: "missing policies",
	}

	t.Run("object field authorization", func(t *testing.T) {
		t.Parallel()

		for _, tt := range []struct {
			name                   string
			granted                []string
			authenticated          bool
			requiresAuthentication bool
			deny                   *resolve.AuthorizationDeny
			extension              string
		}{
			{
				name: "denies without granted policies",
				deny: missingPolicies,
				extension: `
					{
						"actualScopes": [],
						"missingPolicies": [
							{
								"coordinate": {"typeName": "Query", "fieldName": "secret"},
								"required": [["a", "b"], ["c"]]
							}
						]
					}`,
			},
			{
				name:    "denies a partial AND group and reports the granted policies",
				granted: []string{"a"},
				deny:    missingPolicies,
				extension: `
					{
						"actualScopes": [],
						"missingPolicies": [
							{
								"coordinate": {"typeName": "Query", "fieldName": "secret"},
								"required": [["a", "b"], ["c"]]
							}
						],
						"grantedPolicies": ["a"]
					}`,
			},
			{
				name:    "allows a full AND group without authentication",
				granted: []string{"a", "b"},
			},
			{
				name:    "allows any OR group without authentication",
				granted: []string{"c"},
			},
			{
				name:                   "keeps an explicit authentication requirement",
				granted:                []string{"c"},
				requiresAuthentication: true,
				deny: &resolve.AuthorizationDeny{
					Reason: "not authenticated",
				},
			},
			{
				name:          "does not grant policies for authentication",
				authenticated: true,
				deny:          missingPolicies,
				extension: `
					{
						"actualScopes": [],
						"missingPolicies": [
							{
								"coordinate": {"typeName": "Query", "fieldName": "secret"},
								"required": [["a", "b"], ["c"]]
							}
						]
					}`,
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				cfg := policyFieldConfig("Query", "secret", []string{"a", "b"}, []string{"c"})
				cfg.AuthorizationConfiguration.RequiresAuthentication = tt.requiresAuthentication
				a := NewCosmoAuthorizer(&CosmoAuthorizerOptions{
					FieldConfigurations: []*nodev1.FieldConfiguration{cfg},
				})
				ctx := WithAuthorizationExtension(policyContext(tt.granted, tt.authenticated))

				deny, err := a.AuthorizeObjectField(ctx, "ds", nil, coordinate("Query", "secret"))
				require.NoError(t, err)
				require.Equal(t, tt.deny, deny)

				if tt.extension == "" {
					require.False(t, a.HasResponseExtensionData(ctx))
					return
				}
				require.True(t, a.HasResponseExtensionData(ctx))
				var out bytes.Buffer
				require.NoError(t, a.RenderResponseExtension(ctx, &out))
				var expected bytes.Buffer
				require.NoError(t, json.Compact(&expected, []byte(tt.extension)))
				require.Equal(t, expected.String(), out.String())
			})
		}
	})

	t.Run("pre-fetch and batch authorization deny like the object field check", func(t *testing.T) {
		t.Parallel()
		a := NewCosmoAuthorizer(&CosmoAuthorizerOptions{
			FieldConfigurations: []*nodev1.FieldConfiguration{
				policyFieldConfig("Query", "secret", []string{"a"}),
			},
		})
		ctx := policyContext(nil, false)

		deny, err := a.AuthorizePreFetch(ctx, "ds", nil, coordinate("Query", "secret"))
		require.NoError(t, err)
		require.Equal(t, missingPolicies, deny)

		decisions, err := a.AuthorizeFields(ctx, []resolve.GraphCoordinate{
			coordinate("Query", "secret"),
		})
		require.NoError(t, err)
		require.Equal(t, []resolve.AuthorizationDecision{
			{
				Allowed: false,
				Reason:  "missing policies",
			},
		}, decisions)
	})

	t.Run("reject mode returns ErrUnauthorized on a policy deny", func(t *testing.T) {
		t.Parallel()
		a := NewCosmoAuthorizer(&CosmoAuthorizerOptions{
			FieldConfigurations: []*nodev1.FieldConfiguration{
				policyFieldConfig("Query", "secret", []string{"a"}),
			},
			RejectOperationIfUnauthorized: true,
		})
		ctx := policyContext(nil, false)

		_, err := a.AuthorizeObjectField(ctx, "ds", nil, coordinate("Query", "secret"))
		require.ErrorIs(t, err, ErrUnauthorized)

		_, err = a.AuthorizePreFetch(ctx, "ds", nil, coordinate("Query", "secret"))
		require.ErrorIs(t, err, ErrUnauthorized)

		_, err = a.AuthorizeFields(ctx, []resolve.GraphCoordinate{
			coordinate("Query", "secret"),
		})
		require.ErrorIs(t, err, ErrUnauthorized)
	})

	t.Run("a field with policies and scopes needs both and checks the policies first", func(t *testing.T) {
		t.Parallel()

		cfg := policyFieldConfig("Query", "secret", []string{"p"})
		cfg.AuthorizationConfiguration.RequiredOrScopes = []*nodev1.Scopes{
			{
				RequiredAndScopes: []string{"s"},
			},
		}
		a := NewCosmoAuthorizer(&CosmoAuthorizerOptions{
			FieldConfigurations: []*nodev1.FieldConfiguration{cfg},
		})

		for _, tt := range []struct {
			name    string
			granted []string
			scopes  []string
			deny    *resolve.AuthorizationDeny
		}{
			{
				name:    "allows with the policy and the scope",
				granted: []string{"p"},
				scopes:  []string{"s"},
			},
			{
				name:    "denies without the scope",
				granted: []string{"p"},
				scopes:  []string{"other"},
				deny: &resolve.AuthorizationDeny{
					Reason: "missing required scopes",
				},
			},
			{
				name:   "denies without the policy",
				scopes: []string{"s"},
				deny:   missingPolicies,
			},
			{
				name: "reports the policy when both are missing",
				deny: missingPolicies,
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				deny, err := a.AuthorizeObjectField(policyContext(tt.granted, true, tt.scopes...), "ds", nil, coordinate("Query", "secret"))
				require.NoError(t, err)
				require.Equal(t, tt.deny, deny)
			})
		}
	})

	t.Run("decides once per operation", func(t *testing.T) {
		t.Parallel()

		response := func() *resolve.GraphQLResponse {
			return &resolve.GraphQLResponse{
				Info: &resolve.GraphQLResponseInfo{
					AuthorizationCoordinates: []resolve.AuthorizationCoordinate{
						{
							Coordinate: coordinate("Query", "secret"),
						},
						{
							Coordinate: coordinate("Query", "secret"),
						},
					},
				},
			}
		}

		for _, tt := range []struct {
			name     string
			prepared plan.Plan
		}{
			{
				name: "synchronous plan",
				prepared: &plan.SynchronousResponsePlan{
					Response: response(),
				},
			},
			{
				name: "subscription plan",
				prepared: &plan.SubscriptionResponsePlan{
					Response: &resolve.GraphQLSubscription{
						Response: response(),
					},
				},
			},
			{
				name: "defer plan",
				prepared: &plan.DeferResponsePlan{
					Response: &resolve.GraphQLDeferResponse{
						Response: response(),
					},
				},
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				d := &recordingPolicyDecider{}
				a := NewCosmoAuthorizer(&CosmoAuthorizerOptions{
					PolicyDecider: d,
					FieldConfigurations: []*nodev1.FieldConfiguration{
						policyFieldConfig("Query", "secret", []string{"b", "a"}, []string{"a"}),
					},
				})

				ctx, err := a.decidePolicies(context.Background(), tt.prepared)
				require.NoError(t, err)
				require.Equal(t, []string{"a", "b"}, d.required)
				require.Equal(t, 1, d.calls)

				for range 3 {
					deny, err := a.AuthorizeObjectField(resolve.NewContext(ctx), "ds", nil, coordinate("Query", "secret"))
					require.NoError(t, err)
					require.Nil(t, deny)
				}
				require.Equal(t, 1, d.calls)
			})
		}
	})

	// The graph has the policy field Query.secret, but the operation selects no protected field. The decider
	// must not be called, and the context must come back with no added value.
	t.Run("an operation with no protected field keeps its context", func(t *testing.T) {
		t.Parallel()

		for _, tt := range []struct {
			name string
			info *resolve.GraphQLResponseInfo
		}{
			{
				name: "no response info",
			},
			{
				name: "no authorization coordinates",
				info: &resolve.GraphQLResponseInfo{},
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				d := &recordingPolicyDecider{}
				a := NewCosmoAuthorizer(&CosmoAuthorizerOptions{
					PolicyDecider: d,
					FieldConfigurations: []*nodev1.FieldConfiguration{
						policyFieldConfig("Query", "secret", []string{"a"}),
					},
				})

				ctx, err := a.decidePolicies(context.Background(), &plan.SynchronousResponsePlan{
					Response: &resolve.GraphQLResponse{
						Info: tt.info,
					},
				})
				require.NoError(t, err)
				require.Equal(t, context.Background(), ctx)
				require.Equal(t, 0, d.calls)
			})
		}
	})

	// The field Query.secret requires the policies a and b, and the decider grants a and admin. The field is
	// denied, and the extension must report only the granted policy a that the operation requires, without
	// admin. The slice that the decider returned must stay unchanged.
	t.Run("keeps only the granted policies that the operation requires", func(t *testing.T) {
		t.Parallel()
		d := &recordingPolicyDecider{
			granted: []string{"a", "admin"},
		}
		a := NewCosmoAuthorizer(&CosmoAuthorizerOptions{
			PolicyDecider: d,
			FieldConfigurations: []*nodev1.FieldConfiguration{
				policyFieldConfig("Query", "secret", []string{"a", "b"}),
			},
		})

		decided, err := a.decidePolicies(context.Background(), &plan.SynchronousResponsePlan{
			Response: &resolve.GraphQLResponse{
				Info: &resolve.GraphQLResponseInfo{
					AuthorizationCoordinates: []resolve.AuthorizationCoordinate{
						{
							Coordinate: coordinate("Query", "secret"),
						},
					},
				},
			},
		})
		require.NoError(t, err)
		require.Equal(t, []string{"a", "admin"}, d.granted)

		ctx := WithAuthorizationExtension(resolve.NewContext(decided))
		deny, err := a.AuthorizeObjectField(ctx, "ds", nil, coordinate("Query", "secret"))
		require.NoError(t, err)
		require.Equal(t, missingPolicies, deny)

		var out bytes.Buffer
		require.NoError(t, a.RenderResponseExtension(ctx, &out))
		var expected bytes.Buffer
		require.NoError(t, json.Compact(&expected, []byte(`
			{
				"actualScopes": [],
				"missingPolicies": [
					{
						"coordinate": {"typeName": "Query", "fieldName": "secret"},
						"required": [["a", "b"]]
					}
				],
				"grantedPolicies": ["a"]
			}`)))
		require.Equal(t, expected.String(), out.String())
	})

	// The interface field RoleType.title has a policy rule, and the implementing type Operator has no rule on
	// Operator.title, so in post-fetch mode the engine asks for the runtime type coordinate Operator.title.
	// The test checks that coordinate without a token: it is allowed when the operation has policy rules only,
	// and it is denied as not authenticated when the operation also needs scopes or authentication.
	t.Run("a field without a rule follows the rules of the operation", func(t *testing.T) {
		t.Parallel()

		notAuthenticated := &resolve.AuthorizationDeny{
			Reason: "not authenticated",
		}

		for _, tt := range []struct {
			name          string
			coordinates   []resolve.GraphCoordinate
			granted       []string
			authenticated bool
			skipDecide    bool
			checked       resolve.GraphCoordinate
			deny          *resolve.AuthorizationDeny
		}{
			{
				name:        "allows a field without a rule when the operation has policy rules only",
				coordinates: []resolve.GraphCoordinate{coordinate("RoleType", "title")},
				checked:     coordinate("Operator", "title"),
			},
			{
				name:        "denies a field without a rule when the operation also needs scopes",
				coordinates: []resolve.GraphCoordinate{coordinate("RoleType", "title"), coordinate("Employee", "salary")},
				checked:     coordinate("Operator", "title"),
				deny:        notAuthenticated,
			},
			{
				name:        "denies a field without a rule when the operation also needs authentication",
				coordinates: []resolve.GraphCoordinate{coordinate("RoleType", "title"), coordinate("Query", "me")},
				checked:     coordinate("Operator", "title"),
				deny:        notAuthenticated,
			},
			{
				name:       "denies a field without a rule when the policies were not decided",
				skipDecide: true,
				checked:    coordinate("Operator", "title"),
				deny:       notAuthenticated,
			},
			{
				name:          "allows a field without a rule with a token when the operation has policy rules only",
				coordinates:   []resolve.GraphCoordinate{coordinate("RoleType", "title")},
				authenticated: true,
				checked:       coordinate("Operator", "title"),
			},
			{
				name:        "denies a field with a policy rule when the policy is not granted",
				coordinates: []resolve.GraphCoordinate{coordinate("RoleType", "title")},
				granted:     []string{"other"},
				checked:     coordinate("RoleType", "title"),
				deny:        missingPolicies,
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				a := NewCosmoAuthorizer(&CosmoAuthorizerOptions{
					PolicyDecider: &recordingPolicyDecider{
						granted: tt.granted,
					},
					FieldConfigurations: []*nodev1.FieldConfiguration{
						policyFieldConfig("RoleType", "title", []string{"a"}),
						fieldConfig("Employee", "salary", []string{"read:salary"}),
						{
							TypeName:  "Query",
							FieldName: "me",
							AuthorizationConfiguration: &nodev1.AuthorizationConfiguration{
								RequiresAuthentication: true,
							},
						},
					},
				})

				base := context.Background()
				if !tt.skipDecide {
					authorizationCoordinates := make([]resolve.AuthorizationCoordinate, 0, len(tt.coordinates))
					for _, c := range tt.coordinates {
						authorizationCoordinates = append(authorizationCoordinates, resolve.AuthorizationCoordinate{
							Coordinate: c,
						})
					}
					decided, err := a.decidePolicies(base, &plan.SynchronousResponsePlan{
						Response: &resolve.GraphQLResponse{
							Info: &resolve.GraphQLResponseInfo{
								AuthorizationCoordinates: authorizationCoordinates,
							},
						},
					})
					require.NoError(t, err)
					base = decided
				}
				if tt.authenticated {
					base = authentication.NewContext(base, authentication.NewEmptyAuthentication("scope"))
				}

				deny, err := a.AuthorizeObjectField(resolve.NewContext(base), "ds", nil, tt.checked)
				require.NoError(t, err)
				require.Equal(t, tt.deny, deny)
			})
		}
	})

	t.Run("returns the decider error", func(t *testing.T) {
		t.Parallel()
		d := &recordingPolicyDecider{
			err: errors.New("decision unavailable"),
		}
		a := NewCosmoAuthorizer(&CosmoAuthorizerOptions{
			PolicyDecider: d,
			FieldConfigurations: []*nodev1.FieldConfiguration{
				policyFieldConfig("Query", "secret", []string{"a"}),
			},
		})

		_, err := a.decidePolicies(context.Background(), &plan.SynchronousResponsePlan{
			Response: &resolve.GraphQLResponse{
				Info: &resolve.GraphQLResponseInfo{
					AuthorizationCoordinates: []resolve.AuthorizationCoordinate{
						{
							Coordinate: coordinate("Query", "secret"),
						},
					},
				},
			},
		})
		require.ErrorIs(t, err, d.err)
	})
}
