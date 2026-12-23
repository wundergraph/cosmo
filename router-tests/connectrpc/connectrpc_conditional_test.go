package integration

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/cosmo/router/pkg/connectrpc"
)

// TestConnectRPCConditionalPlanningE2E verifies inbound Cosmo Connect
// compatibility end-to-end against a real conditional-planning router:
//   - Proto3 implicit-presence bool = false (omitted in proto JSON) does NOT
//     silently invert to GraphQL default `= true` when conditional planning is ON.
//   - Unary ConnectRPC with @defer(if: $deferNotes):
//   - $deferNotes = false (omitted proto3 bool) executes synchronously and returns plain JSON!
//   - $deferNotes = true is deterministically rejected with DEFER_BAD_HEADER (unary Connect cannot stream multipart/mixed)!
func TestConnectRPCConditionalPlanningE2E(t *testing.T) {
	t.Parallel()

	servicesRoot := t.TempDir()
	svcDir := filepath.Join(servicesRoot, "demo.v1")
	require.NoError(t, os.MkdirAll(svcDir, 0o755))

	const protoDef = `syntax = "proto3";
package demo.v1;

service EmployeeConditionalService {
  rpc GetEmployeeConditional(GetEmployeeConditionalRequest) returns (GetEmployeeConditionalResponse);
}

message GetEmployeeConditionalRequest {
  int32 id = 1;
  bool show_notes = 2;
  bool defer_notes = 3;
}

message GetEmployeeConditionalResponse {
  message Employee {
    int32 id = 1;
    string notes = 2;
  }
  Employee employee = 1;
}
`
	const gqlOp = `query GetEmployeeConditional(
  $id: Int!,
  $showNotes: Boolean = true,
  $deferNotes: Boolean = true
) {
  employee(id: $id) {
    id
    ... @defer(if: $deferNotes) @include(if: $showNotes) {
      notes
    }
  }
}
`
	require.NoError(t, os.WriteFile(filepath.Join(svcDir, "service.proto"), []byte(protoDef), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(svcDir, "GetEmployeeConditional.graphql"), []byte(gqlOp), 0o600))

	enableCond := true
	testenv.Run(t, &testenv.Config{
		NoRetryClient: true,
		ModifyEngineExecutionConfiguration: func(c *config.EngineExecutionConfiguration) {
			c.EnableDefer = true
			c.EnableConditionalPlanning = &enableCond
			c.Debug.SynchronousCacheWrites = true
		},
	}, func(t *testing.T, xEnv *testenv.Environment) {
		srv, err := connectrpc.NewServer(connectrpc.ServerConfig{
			ServicesDir:               servicesRoot,
			ListenAddr:                "127.0.0.1:0",
			GraphQLEndpoint:           xEnv.GraphQLRequestURL(),
			Logger:                    zap.NewNop(),
			EnableConditionalPlanning: true,
		})
		require.NoError(t, err)
		require.NoError(t, srv.Start())
		t.Cleanup(func() { _ = srv.Stop(t.Context()) })

		endpoint := "http://" + srv.Addr().String() + "/demo.v1.EmployeeConditionalService/GetEmployeeConditional"
		postConnect := func(body string) (*http.Response, string) {
			req, reqErr := http.NewRequest(http.MethodPost, endpoint, bytes.NewBufferString(body))
			require.NoError(t, reqErr)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Connect-Protocol-Version", "1")
			resp, doErr := http.DefaultClient.Do(req)
			require.NoError(t, doErr)
			defer func() { _ = resp.Body.Close() }()
			b, readErr := io.ReadAll(resp.Body)
			require.NoError(t, readErr)
			return resp, string(b)
		}

		// 1. Omitted proto3 bools (showNotes=false, deferNotes=false) must NOT invert to GraphQL default true!
		res1, body1 := postConnect(`{"id":1}`)
		require.Equal(t, http.StatusOK, res1.StatusCode, "body=%s", body1)
		assert.JSONEq(t, `{"employee":{"id":1}}`, body1)

		// 2. showNotes=true, deferNotes omitted (=false) -> promoted synchronous plain JSON succeeds over unary Connect!
		res2, body2 := postConnect(`{"id":1,"showNotes":true}`)
		require.Equal(t, http.StatusOK, res2.StatusCode, "body=%s", body2)
		assert.JSONEq(t, `{"employee":{"id":1,"notes":"Jens notes resolved by products"}}`, body2)

		// 3. showNotes=true, deferNotes=true -> unary Connect deterministically rejects active @defer with FailedPrecondition!
		res3, body3 := postConnect(`{"id":1,"showNotes":true,"deferNotes":true}`)
		assert.NotEqual(t, http.StatusOK, res3.StatusCode, "active @defer over unary Connect must be rejected")
		assert.Contains(t, body3, `"failed_precondition"`)
		assert.Contains(t, body3, "unary ConnectRPC does not support incremental @defer delivery")
	})
}
