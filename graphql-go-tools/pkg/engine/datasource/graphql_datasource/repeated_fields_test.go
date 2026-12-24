package graphql_datasource

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafeparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

func TestRepeatedFieldsWithDifferentDirectivesAreNotMerged(t *testing.T) {
	const directive = "directive @suffix(value: String!) on FIELD | INLINE_FRAGMENT\n"
	cfg := multiFetchArgPlanConfig(t)
	cfg.EnableConditionalPlanning = true
	cfg.EnableMultiFetch = false
	sdl := directive + `type Employee @key(fields: "id") { id: ID! products(first: Int): [String] notes: String }`
	cfg.DataSources[1] = mustDataSourceConfiguration(t, "products",
		&plan.DataSourceMetadata{
			RootNodes: []plan.TypeField{{TypeName: "Employee", FieldNames: []string{"id", "products", "notes"}}},
			FederationMetaData: plan.FederationMetaData{
				Keys: []plan.FederationFieldConfiguration{{TypeName: "Employee", SelectionSet: "id"}},
			},
			Directives: plan.NewDirectiveConfigurations([]plan.DirectiveConfiguration{{DirectiveName: "suffix", RenameTo: "suffix"}}),
		},
		mustCustomConfiguration(t, ConfigurationInput{
			Fetch:               &FetchConfiguration{URL: "http://products"},
			SchemaConfiguration: mustSchema(t, &FederationConfiguration{Enabled: true, ServiceSDL: sdl}, sdl),
		}))
	definition := unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(directive + multiFetchArgDefinition())

	for name, selections := range map[string]string{
		"on the fields":    "notes @include(if: $a) notes @include(if: $b) @suffix(value: $suffix)",
		"on the fragments": "... on Employee @include(if: $a) { notes @include(if: $a) notes @include(if: $b) } ... on Employee @include(if: $b) @suffix(value: $suffix) { notes }",
	} {
		t.Run(name, func(t *testing.T) {
			planner, err := plan.NewPlanner(cfg)
			require.NoError(t, err)
			operation := unsafeparser.ParseGraphqlDocumentString("query Staff($a: Boolean!, $b: Boolean!, $suffix: String!) { employee { " + selections + " products @include(if: $a) } }")
			var report operationreport.Report
			planner.Plan(&operation, &definition, "Staff", &report)
			require.False(t, report.HasErrors(), report.Error())
		})
	}
}
