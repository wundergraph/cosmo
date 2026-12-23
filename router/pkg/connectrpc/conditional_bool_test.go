package connectrpc

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/wundergraph/cosmo/router/pkg/schemaloader"
)

func setupConditionalConnectHandler(t *testing.T, protoContent string, serviceName string, methodName string, opString string, enableConditional bool) (*RPCHandler, *observer.ObservedLogs) {
	t.Helper()

	dir := t.TempDir()
	err := os.WriteFile(filepath.Join(dir, "service.proto"), []byte(protoContent), 0o600)
	require.NoError(t, err)

	coreObs, logs := observer.New(zap.DebugLevel)
	logger := zap.New(coreObs)

	protoLoader := NewProtoLoader(logger)
	require.NoError(t, protoLoader.LoadFromDirectory(dir))

	registry := NewOperationRegistry(map[string]map[string]*schemaloader.Operation{
		serviceName: {
			methodName: {
				Name:            methodName,
				OperationType:   "query",
				OperationString: opString,
			},
		},
	})

	handler := &RPCHandler{
		logger:                    logger,
		protoLoader:               protoLoader,
		operationRegistry:         registry,
		enableConditionalPlanning: enableConditional,
	}
	return handler, logs
}

func TestConnectRPCImplicitProto3BoolMaterialization(t *testing.T) {
	const protoDef = `syntax = "proto3";
package demo.v1;

service DemoService {
  rpc GetProfile(GetProfileRequest) returns (GetProfileResponse);
}

message GetProfileRequest {
  string id = 1;
  bool show_details = 2;
  bool defer_extra = 3;
  optional bool opt_flag = 4;
  oneof mode_choice {
    bool oneof_flag = 5;
  }
  bool non_directive_flag = 6;
}

message GetProfileResponse {
  string id = 1;
}
`

	const opStr = `query GetProfile(
		$id: ID!,
		$showDetails: Boolean = true,
		$deferExtra: Boolean = true,
		$optFlag: Boolean = true,
		$oneofFlag: Boolean = true,
		$nonDirectiveFlag: Boolean = true
	) {
		profile(id: $id, active: $nonDirectiveFlag) {
			id
			details @include(if: $showDetails) {
				bio
			}
			... @defer(if: $deferExtra) {
				extra
			}
			optField @include(if: $optFlag)
			oneofField @include(if: $oneofFlag)
		}
	}`

	t.Run("flag OFF leaves omitted proto3 booleans untouched for legacy parity", func(t *testing.T) {
		h, _ := setupConditionalConnectHandler(t, protoDef, "demo.v1.DemoService", "GetProfile", opStr, false)

		out, err := h.convertProtoJSONToGraphQLVariables("demo.v1.DemoService", "GetProfile", []byte(`{"id":"42"}`))
		require.NoError(t, err)
		assert.JSONEq(t, `{"id":"42"}`, string(out))
	})

	t.Run("flag ON materializes false only for omitted implicit-presence proto3 directive booleans", func(t *testing.T) {
		h, _ := setupConditionalConnectHandler(t, protoDef, "demo.v1.DemoService", "GetProfile", opStr, true)

		out, err := h.convertProtoJSONToGraphQLVariables("demo.v1.DemoService", "GetProfile", []byte(`{"id":"42"}`))
		require.NoError(t, err)
		// showDetails and deferExtra are implicit-presence proto3 bools used in @include/@defer -> materialized false.
		// optFlag (optional bool), oneofFlag (oneof), and nonDirectiveFlag (not in directive) stay omitted.
		assert.JSONEq(t, `{"id":"42","showDetails":false,"deferExtra":false}`, string(out))
	})

	t.Run("flag ON preserves explicit true values without overwriting", func(t *testing.T) {
		h, _ := setupConditionalConnectHandler(t, protoDef, "demo.v1.DemoService", "GetProfile", opStr, true)

		out, err := h.convertProtoJSONToGraphQLVariables("demo.v1.DemoService", "GetProfile", []byte(`{"id":"42","showDetails":true}`))
		require.NoError(t, err)
		assert.JSONEq(t, `{"id":"42","showDetails":true,"deferExtra":false}`, string(out))
	})

	t.Run("flag ON maps directive booleans sent with their proto field names to the GraphQL variables", func(t *testing.T) {
		h, _ := setupConditionalConnectHandler(t, protoDef, "demo.v1.DemoService", "GetProfile", opStr, true)

		out, err := h.convertProtoJSONToGraphQLVariables("demo.v1.DemoService", "GetProfile", []byte(`{"id":"42","show_details":true}`))
		require.NoError(t, err)
		assert.JSONEq(t, `{"id":"42","showDetails":true,"deferExtra":false}`, string(out))

		out, err = h.convertProtoJSONToGraphQLVariables("demo.v1.DemoService", "GetProfile", []byte(`{"id":"42","show_details":true,"defer_extra":true}`))
		require.NoError(t, err)
		assert.JSONEq(t, `{"id":"42","showDetails":true,"deferExtra":true}`, string(out))
	})

	t.Run("flag ON materializes implicit-presence directive booleans even for empty proto JSON payload", func(t *testing.T) {
		h, _ := setupConditionalConnectHandler(t, protoDef, "demo.v1.DemoService", "GetProfile", opStr, true)

		out, err := h.convertProtoJSONToGraphQLVariables("demo.v1.DemoService", "GetProfile", nil)
		require.NoError(t, err)
		assert.JSONEq(t, `{"showDetails":false,"deferExtra":false}`, string(out))
	})

	t.Run("dual-use variable with conflicting non-directive default materializes false consistently and logs warning", func(t *testing.T) {
		const dualUseOp = `query GetProfile($id: ID!, $showDetails: Boolean = true) {
			profile(id: $id, withDetails: $showDetails) {
				id
				details @include(if: $showDetails) { bio }
			}
		}`
		h, logs := setupConditionalConnectHandler(t, protoDef, "demo.v1.DemoService", "GetProfile", dualUseOp, true)

		out, err := h.convertProtoJSONToGraphQLVariables("demo.v1.DemoService", "GetProfile", []byte(`{"id":"42"}`))
		require.NoError(t, err)
		// Implicit-presence proto3 false must be materialized consistently as false
		// rather than silently inverting to GraphQL true.
		assert.JSONEq(t, `{"id":"42","showDetails":false}`, string(out))

		entries := logs.FilterMessage("connectrpc_dual_use_bool_var_materialized_false").All()
		require.Len(t, entries, 1)
		assert.Equal(t, "showDetails", entries[0].ContextMap()["variable"])
	})
}
