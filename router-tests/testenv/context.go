package testenv

import (
	_ "embed"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// The context configurations are composed from router-tests/testdata/schemas/context/<stage>.
// Their only subgraph routes to the employees demo URL, so a test replaces it with a subgraph middleware.
var (
	//go:embed testdata/context/scalar.json
	ContextScalarJSONTemplate string
	//go:embed testdata/context/staff.json
	ContextStaffJSONTemplate string
	//go:embed testdata/context/compatibility.json
	ContextCompatibilityJSONTemplate string
	//go:embed testdata/context/extensions.json
	ContextExtensionsJSONTemplate string
)

// ContextBinding describes one context provider and one context argument on a data source.
type ContextBinding struct {
	DataSourceID     string
	ContextName      string
	ProviderTypeName string
	TypeName         string
	FieldName        string
	ArgumentName     string
	Selection        string
}

// WithContextBinding adds the binding to the router configuration JSON and sets its compatibility version.
// It edits JSON instead of the generated message, so the router-tests module also builds against routers without context fields.
func WithContextBinding(t testing.TB, routerConfigJSON string, compatibilityVersion string, binding ContextBinding) string {
	t.Helper()

	var config map[string]any
	require.NoError(t, json.Unmarshal([]byte(routerConfigJSON), &config))
	config["compatibilityVersion"] = compatibilityVersion

	engineConfig, ok := config["engineConfig"].(map[string]any)
	require.True(t, ok, "the router configuration has no engineConfig")
	dataSources, ok := engineConfig["datasourceConfigurations"].([]any)
	require.True(t, ok, "the router configuration has no data sources")

	for _, item := range dataSources {
		dataSource := item.(map[string]any)
		if dataSource["id"] != binding.DataSourceID {
			continue
		}
		dataSource["contextProviders"] = []any{map[string]any{
			"contextName": binding.ContextName,
			"concrete":    map[string]any{"typeName": binding.ProviderTypeName},
		}}
		dataSource["contextArguments"] = []any{map[string]any{
			"contextName":      binding.ContextName,
			"typeName":         binding.TypeName,
			"fieldName":        binding.FieldName,
			"argumentName":     binding.ArgumentName,
			"contextSelection": binding.Selection,
		}}
		out, err := json.Marshal(config)
		require.NoError(t, err)
		return string(out)
	}
	require.Failf(t, "missing data source", "the router configuration has no data source with id %q", binding.DataSourceID)
	return ""
}

// EmployeeContextBinding binds Query.employee(id:) of the demo employees data source to the employee id.
// The binding is synthetic: it checks that a router refuses context metadata that it cannot execute.
var EmployeeContextBinding = ContextBinding{
	DataSourceID:     "0",
	ContextName:      "employee",
	ProviderTypeName: "Employee",
	TypeName:         "Query",
	FieldName:        "employee",
	ArgumentName:     "id",
	Selection:        "{ id }",
}
