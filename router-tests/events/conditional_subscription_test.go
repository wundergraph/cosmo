package events_test

import (
	"bufio"
	"bytes"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

func TestSubscriptionDeliversAnEventWhenAnAliasHasTheNameOfTheKey(t *testing.T) {
	t.Parallel()

	for _, conditional := range []bool{true, false} {
		t.Run(fmt.Sprintf("conditional planning %t", conditional), func(t *testing.T) {
			t.Parallel()

			testenv.Run(t, &testenv.Config{
				RouterConfigJSONTemplate: testenv.ConfigWithEdfsNatsJSONTemplate,
				EnableNats:               true,
				ModifyEngineExecutionConfiguration: func(c *config.EngineExecutionConfiguration) {
					c.EnableConditionalPlanning = &conditional
				},
			}, func(t *testing.T, xEnv *testenv.Environment) {
				req, err := http.NewRequest(http.MethodPost, xEnv.GraphQLRequestURL(), bytes.NewReader([]byte(`{"query":"subscription { employeeUpdated(employeeID: 3) { role { employees { id: tag isAvailable } } } }"}`)))
				require.NoError(t, err)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept", "text/event-stream")

				go func() {
					xEnv.WaitForSubscriptionCount(1, EventWaitTimeout)
					xEnv.WaitForTriggerCount(1, EventWaitTimeout)
					assert.NoError(t, xEnv.NatsConnectionDefault.Publish(xEnv.GetPubSubName("employeeUpdated.3"), []byte(`{"id":3,"__typename":"Employee"}`)))
					assert.NoError(t, xEnv.NatsConnectionDefault.Flush())
				}()

				resp, err := http.DefaultClient.Do(req)
				require.NoError(t, err)
				defer resp.Body.Close()

				reader := bufio.NewReader(resp.Body)
				assert.Equal(t, "event: next", testenv.ReadSSEField(t, reader))
				assert.Equal(t, `data: {"data":{"employeeUpdated":{"role":{"employees":[{"id":"","isAvailable":false}]}}}}`, testenv.ReadSSEField(t, reader))
			})
		})
	}
}
