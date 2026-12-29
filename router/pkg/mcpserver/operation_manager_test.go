package mcpserver

import (
	"testing"

	"github.com/stretchr/testify/require"
	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
	"go.uber.org/zap"
)

func TestOperationsManager(t *testing.T) {
	t.Parallel()

	t.Run("compute tool scopes skips a manifest operation that exceeds the combination limit and keeps the other operations", func(t *testing.T) {
		t.Parallel()

		schemaDoc := testSchemaDoc(t)
		om := NewOperationsManager(&schemaDoc, zap.NewNop(), false)

		// ListEmployees touches two scoped fields (2 x 2 = 4 groups), which
		// exceeds a limit of 2. Ids touches one scoped field (2 groups).
		om.LoadOperationsFromManifest(map[string]string{
			"all": listEmployeesOp,
			"ids": `query Ids { employees { id } }`,
		})
		require.Len(t, om.GetOperations(), 2)

		twoGroups := &nodev1.AuthorizationConfiguration{
			RequiredOrScopes: []*nodev1.Scopes{
				{RequiredAndScopes: []string{"read:a"}},
				{RequiredAndScopes: []string{"read:b"}},
			},
		}
		om.ComputeToolScopes([]*nodev1.FieldConfiguration{
			{TypeName: "Employee", FieldName: "id", AuthorizationConfiguration: twoGroups},
			{TypeName: "Employee", FieldName: "name", AuthorizationConfiguration: twoGroups},
		}, 2)

		require.Len(t, om.GetOperations(), 1)
		require.Equal(t, "Ids", om.GetOperations()[0].Name)
	})
}
