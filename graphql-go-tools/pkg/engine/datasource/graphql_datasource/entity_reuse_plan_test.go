package graphql_datasource

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
	grpcdatasource "github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/grpc_datasource"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasourcetesting"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/postprocess"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func reusePlanner(t *testing.T, operation string) *Planner[Configuration] {
	t.Helper()
	doc, report := astparser.ParseGraphqlDocumentString(operation)
	require.False(t, report.HasErrors(), report.Error())
	def, report := astparser.ParseGraphqlDocumentString(`
		type Query { staff(locale: String): [Employee] myOrganization: Organization }
		type Organization { members: [User] }
        type User { id: ID! role: String }
        interface Node { id: ID! }
		type Employee implements Node { id: ID! office: Office notes: String salary: Int }
		type Office { id: ID! }
	`)
	require.False(t, report.HasErrors(), report.Error())
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&def))
	keys := plan.FederationFieldConfigurations{
		{TypeName: "User", SelectionSet: "id"},
		{TypeName: "Employee", SelectionSet: "id"},
		{TypeName: "Employee", SelectionSet: "office { id } id"},
		{TypeName: "Office", SelectionSet: "id"},
	}
	ds, err := plan.NewDataSourceConfiguration[Configuration]("staff", &Factory[Configuration]{}, &plan.DataSourceMetadata{
		FederationMetaData: plan.FederationMetaData{
			Keys: keys, Requires: plan.FederationFieldConfigurations{{TypeName: "Employee", FieldName: "salary", SelectionSet: "notes"}},
		},
	}, Configuration{})
	require.NoError(t, err)
	return &Planner[Configuration]{
		hasFederationRoot:                 strings.Contains(operation, "_entities"),
		upstreamOperation:                 &doc,
		visitor:                           &plan.Visitor{Definition: &def},
		dataSourceConfig:                  ds,
		dataSourcePlannerConfig:           plan.DataSourcePlannerConfiguration{RequiredFields: plan.FederationFieldConfigurations{keys[0], keys[1], keys[3]}},
		representationsVariableNameCached: "representations",
		variables:                         resolve.Variables{&resolve.ContextVariable{Path: []string{"x"}, Renderer: resolve.NewJSONVariableRenderer()}},
		upstreamVariablesList:             []resolve.SubgraphVariable{{Name: "x", Value: []byte("$$0$$")}},
	}
}

// Every plain field can be a part of the key that the later request uses.
func nestedEntity(typeName string, path []string, keys []string, fields ...resolve.EntityField) resolve.NestedEntity {
	entity := resolve.NestedEntity{Path: path, EntitySelection: resolve.EntitySelection{
		TypeName: typeName, Fields: append([]resolve.EntityField{{ResponseKey: "id", Selection: "id"}}, fields...),
	}}
	for _, key := range keys {
		entity.Key = append(entity.Key, resolve.EntityKeyField{Name: key})
	}
	return entity
}

// The entities below the root fields hold what a later request for their key would return.
func TestEntityReuseRootSelections(t *testing.T) {
	notes := resolve.EntityField{ResponseKey: "notes", Selection: "notes"}
	for _, tc := range []struct {
		root string
		want []resolve.NestedEntity
	}{
		{"{myOrganization{members{id role}}}", []resolve.NestedEntity{nestedEntity("User", []string{"myOrganization", "members"}, []string{"id", "role"}, resolve.EntityField{ResponseKey: "role", Selection: "role"})}},
		{`{staff(locale:"de"){id notes}}`, []resolve.NestedEntity{nestedEntity("Employee", []string{"staff"}, []string{"id", "notes"}, notes)}},
		{"{people:staff{id text:notes(n:1)}}", []resolve.NestedEntity{nestedEntity("Employee", []string{"people"}, []string{"id"}, resolve.EntityField{ResponseKey: "text", Selection: "notes(n: 1)"})}},
		{"{staff{id notes office{id}}}", []resolve.NestedEntity{nestedEntity("Office", []string{"staff", "office"}, []string{"id"}), nestedEntity("Employee", []string{"staff"}, []string{"id", "notes"}, notes)}},
		// The value of a field with @requires depends on more than the key.
		{"{staff{id notes salary}}", []resolve.NestedEntity{nestedEntity("Employee", []string{"staff"}, []string{"id", "notes", "salary"}, notes)}},
	} {
		p := reusePlanner(t, tc.root)
		got := p.entityReusePlan()
		// The plan outlives the documents of the planner.
		clear(p.upstreamOperation.Input.RawBytes)
		clear(p.visitor.Definition.Input.RawBytes)
		require.Equal(t, &resolve.EntityReusePlan{Nested: tc.want}, got, tc.root)
	}
	for _, root := range []string{"{staff{number:id text:notes}}", "{staff{__typename}}", "{myOrganization{__typename}}"} {
		require.Nil(t, reusePlanner(t, root).entityReusePlan(), root)
	}
}

func TestEntityReuseBranches(t *testing.T) {
	p := reusePlanner(t, `query($representations:[_Any!]!, $x:Int){ _entities(representations:$representations) {
		... on Office { number:id }
		... on Employee { label:notes(n: -1.1) office { num:id(x:$x) } }
	} }`)
	key := []resolve.EntityKeyField{{Name: "id"}}
	want := &resolve.EntityReusePlan{Selections: []resolve.EntitySelection{
		{TypeName: "Office", Key: key, Fields: []resolve.EntityField{{ResponseKey: "number", Selection: "id"}}},
		{TypeName: "Employee", Key: key, Fields: []resolve.EntityField{
			{ResponseKey: "label", Selection: "notes(n: -1.1)"},
			{ResponseKey: "office", Selection: "office{num:id(x: $x),}", Variables: []string{"x"}},
		}},
	}}
	got := p.entityReusePlan()
	require.Equal(t, want, got)
	clear(p.upstreamOperation.Input.RawBytes)
	clear(p.visitor.Definition.Input.RawBytes)
	require.Equal(t, want, got)
	p = reusePlanner(t, "{_entities{... on Employee{id}}}")
	p.dataSourcePlannerConfig.RequiredFields = nil
	require.Nil(t, p.entityReusePlan())
}

func TestEntityReuseUnsupported(t *testing.T) {
	for _, query := range []string{
		"mutation {_entities{... on Employee{id}}}", "subscription {_entities{... on Employee{id}}}", "query @custom {_entities{... on Employee{id}}}",
		"query A {_entities{... on Employee{id}}} query B {staff{id}}",
		"query($x:Int=1){_entities{... on Employee{notes(n:$x)}}}", "query($x:Int @custom){_entities{... on Employee{id}}}",
		"query($missing:Int){_entities{... on Employee{notes(n:$missing)}}}",
		"{_entities{... on Employee{office{id @custom}}}}", "{_entities{... on Employee{office{... on Office{id}}}}}",
		"{_entities{... on Employee{id id}}}", "{_entities{... on Employee{__typename}}}",
		"{_entities{... on Employee{... on Employee{id}}}}",
		"{_entities{... on Employee{id}} other}", "{other{... on Employee{id}}}",
		"{_entities @custom {... on Employee{id}}}", "{_entities{__typename ... on Employee{id}}}",
		"{_entities{... on Node{id}}}", "{_entities{... on Missing{id}}}",
		"{_entities{... on Employee @custom {id}}}", "{_entities{... on Employee{notes @custom}}}",
		"{_entities{... on Employee{id} ... on Employee{notes}}}",
	} {
		t.Run(query, func(t *testing.T) { require.Nil(t, reusePlanner(t, query).entityReusePlan()) })
	}
	p := reusePlanner(t, "query($x:Int){_entities{... on Employee{id notes(n:$x)}}}")
	require.NotNil(t, p.entityReusePlan())
	p.config.grpc = &grpcdatasource.GRPCConfiguration{}
	require.Nil(t, p.entityReusePlan())
	p.config.grpc = nil
	p.propagatedOperationName = "Staff"
	require.Nil(t, p.entityReusePlan())
	p.propagatedOperationName = ""
	p.visitor.Config.Types = plan.TypeConfigurations{{TypeName: "Employee", RenameTo: "Staff"}}
	require.Nil(t, p.entityReusePlan())
	p.visitor.Config.Types = nil
	p.upstreamOperation.OperationDefinitions[0].HasSelections = false
	require.Nil(t, p.entityReusePlan())
	p.upstreamOperation.OperationDefinitions[0].HasSelections = true
	_, ref := p.upstreamOperation.SelectionSetHasFieldSelectionWithExactName(p.upstreamOperation.OperationDefinitions[0].SelectionSet, []byte("_entities"))
	p.upstreamOperation.Fields[ref].HasSelections = false
	require.Nil(t, p.entityReusePlan())
	p.upstreamOperation.Fields[ref].HasSelections = true
	p.upstreamOperation.InlineFragments[0].HasSelections = false
	require.Nil(t, p.entityReusePlan())
	p.upstreamOperation.InlineFragments[0].HasSelections = true
	require.NotNil(t, p.entityReusePlan())
	p.upstreamVariablesList[0].Value = []byte("$$1$$")
	require.Nil(t, p.entityReusePlan())
	p.upstreamVariablesList[0].Value = []byte("$$0$$")
	p.variables[0] = &resolve.ObjectVariable{Path: []string{"x"}}
	require.Nil(t, p.entityReusePlan())
	p.variables[0] = &resolve.ContextVariable{Path: []string{"x"}, Renderer: resolve.NewPlainVariableRenderer()}
	require.Nil(t, p.entityReusePlan())
	p.variables[0] = &resolve.ContextVariable{Path: []string{"x", "nested"}, Renderer: resolve.NewJSONVariableRenderer()}
	require.Nil(t, p.entityReusePlan())
}

func TestEntityReuseUpstreamBindings(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		p := &Planner[Configuration]{hasFieldRename: true}
		p.EnterDocument(nil, nil)
		require.False(t, p.hasFieldRename)
		p.hasFederationRoot = true
		p.representationsVariableNameCached = "representations"
		p.dataSourcePlannerConfig.Options.EnableEntityReuse = enabled
		_, err := p.setUpstreamVariable(nil, "representations", []byte("[$$1$$]"))
		require.NoError(t, err)
		require.Nil(t, p.upstreamVariablesList)
		binding := []byte("$$0$$")
		out, err := p.setUpstreamVariable(nil, "limit", binding)
		require.NoError(t, err)
		require.Equal(t, `{"limit":$$0$$}`, string(out))
		clear(binding)
		if enabled {
			require.Equal(t, []resolve.SubgraphVariable{{Name: "limit", Value: []byte("$$0$$")}}, p.upstreamVariablesList)
		} else {
			require.Nil(t, p.upstreamVariablesList)
		}
	}
}

func TestEntityReuseInterfaceMapping(t *testing.T) {
	for _, interfaceObject := range []bool{false, true} {
		meta := plan.FederationMetaData{Keys: plan.FederationFieldConfigurations{{TypeName: "Employee", SelectionSet: "id"}}}
		mapping := []plan.EntityInterfaceConfiguration{{InterfaceTypeName: "Node", ConcreteTypeNames: []string{"Employee"}}}
		if interfaceObject {
			meta.InterfaceObjects = mapping
		} else {
			meta.EntityInterfaces = mapping
		}
		ds, err := plan.NewDataSourceConfiguration[Configuration]("staff", &Factory[Configuration]{}, &plan.DataSourceMetadata{FederationMetaData: meta}, Configuration{})
		require.NoError(t, err)
		p := reusePlanner(t, "{_entities{... on Employee{id notes}}}")
		p.dataSourceConfig = ds
		require.Nil(t, p.entityReusePlan())
	}
}

func TestEntityReuseFetchEquality(t *testing.T) {
	left := resolve.FetchConfiguration{Input: "request"}
	left.SetEntityReuse(reusePlanner(t, "{_entities{... on Employee{id}}}").entityReusePlan())
	right := resolve.FetchConfiguration{Input: "request"}
	require.True(t, left.Equals(&right))
	right.Input = "different"
	require.False(t, left.Equals(&right))
}

func TestEntityReuseRequirements(t *testing.T) {
	key := plan.FederationFieldConfiguration{TypeName: "Employee", SelectionSet: "id"}
	compound := plan.FederationFieldConfiguration{TypeName: "Employee", SelectionSet: "office { id } id"}
	requires := plan.FederationFieldConfiguration{TypeName: "Employee", FieldName: "salary", SelectionSet: "notes"}
	remapped := requires
	remapped.RemappedPaths = map[string]string{"Employee.notes": "__internal_notes"}
	p := reusePlanner(t, "{_entities{... on Employee{id notes}}}")
	for _, fields := range []plan.FederationFieldConfigurations{
		{{TypeName: "Employee", FieldName: "salary", SelectionSet: "id"}},
		{key, compound}, {compound, key}, {key, key},
		{{TypeName: "Employee", SelectionSet: "notAKey"}},
		{{TypeName: "Employee", SelectionSet: "id", Conditions: []plan.KeyCondition{{}}}},
		{{TypeName: "Employee", SelectionSet: "id", RemappedPaths: map[string]string{"id": "other"}}},
	} {
		p.dataSourcePlannerConfig.RequiredFields = fields
		require.Nil(t, p.entityReusePlan(), "%v", fields)
	}
	// The representation has the required values too, so it identifies the entity together with them.
	for _, fields := range []plan.FederationFieldConfigurations{{key, requires}, {requires, key}, {key, remapped}, {remapped, key}} {
		p.dataSourcePlannerConfig.RequiredFields = fields
		require.Equal(t, []string{"notes"}, p.entityReusePlan().Selections[0].Requires, "%v", fields)
	}
	requires.TypeName = "Office"
	p.dataSourcePlannerConfig.RequiredFields = plan.FederationFieldConfigurations{compound, requires}
	first := p.entityReusePlan()
	require.NotNil(t, first)
	want := []resolve.EntityKeyField{{Name: "office", Children: []resolve.EntityKeyField{{Name: "id"}}}, {Name: "id"}}
	require.Equal(t, want, first.Selections[0].Key)
	require.Same(t, &first.Selections[0].Key[0], &p.entityReusePlan().Selections[0].Key[0])
}

func TestEntityReuseKeyShapes(t *testing.T) {
	for _, cfg := range []plan.FederationFieldConfiguration{
		{SelectionSet: "office {id @custom}"}, {SelectionSet: "id @custom"}, {SelectionSet: "id(n:1)"}, {SelectionSet: "... on Employee{id}"},
		{SelectionSet: "id", Conditions: []plan.KeyCondition{{}}}, {SelectionSet: "id", RemappedPaths: map[string]string{"id": "other"}},
	} {
		cfg.TypeName = "Employee"
		meta := plan.DataSourceMetadata{FederationMetaData: plan.FederationMetaData{Keys: plan.FederationFieldConfigurations{cfg}}}
		require.NoError(t, meta.InitKeys())
		require.Nil(t, meta.EntityKeyFields(plan.FederationFieldConfiguration{TypeName: "Employee", SelectionSet: cfg.SelectionSet}))
	}
	bad := plan.DataSourceMetadata{FederationMetaData: plan.FederationMetaData{Keys: plan.FederationFieldConfigurations{{TypeName: "Employee", SelectionSet: "("}}}}
	require.Error(t, bad.InitKeys())
}

func TestEntityReuseNestedVariables(t *testing.T) {
	p := reusePlanner(t, `query($x:Int,$a:Int,$unused:Int){
		_entities{... on Employee{ notes office(n:$x){ id(input:{many:[$x,$a,$x], text:"$unused"}) } }}
	}`)
	for _, name := range []string{"a", "unused"} {
		p.variables = append(p.variables, &resolve.ContextVariable{Path: []string{name}, Renderer: resolve.NewJSONVariableRenderer()})
	}
	p.upstreamVariablesList = append(p.upstreamVariablesList, resolve.SubgraphVariable{Name: "a", Value: []byte("$$1$$")}, resolve.SubgraphVariable{Name: "unused", Value: []byte("$$2$$")})
	fields := p.entityReusePlan().Selections[0].Fields
	clear(p.upstreamOperation.Input.RawBytes)
	require.Nil(t, fields[0].Variables)
	require.Equal(t, []string{"a", "x"}, fields[1].Variables)
}

func TestEntityReuseConfigureFetch(t *testing.T) {
	const operation = `query Staff($limit: Int, $other: Int) {
		employees { id notes list: products(first: $limit) more: products(first: $other) }
		employee { id label: products(first: $limit) }
	}`
	for _, tc := range []string{"batch and single", "deferred input", "same path", "grpc", "disabled", "operation name", "header", "url", "method", "renamed field"} {
		t.Run(tc, func(t *testing.T) {
			cfg := multiFetchArgPlanConfig(t)
			cfg.EnableEntityReuse = true
			cfg.EnableMultiFetch = tc == "deferred input"
			upstream := cfg.DataSources[1].(plan.DataSourceConfiguration[Configuration]).CustomConfiguration()
			switch tc {
			case "grpc":
				upstream.grpc = &grpcdatasource.GRPCConfiguration{Disabled: true}
				cfg.DataSources[1] = mustDataSourceConfiguration(t, "products", &plan.DataSourceMetadata{
					RootNodes:          []plan.TypeField{{TypeName: "Employee", FieldNames: []string{"id", "notes", "products"}}},
					FederationMetaData: cfg.DataSources[1].FederationConfiguration(),
				}, upstream)
			case "disabled":
				cfg.EnableEntityReuse = false
			case "operation name":
				cfg.EnableOperationNamePropagation = true
			case "header":
				upstream.fetch.Header = http.Header{"X-Id": []string{"{{ .object.id }}"}}
			case "url":
				upstream.fetch.URL += "/$$0$$"
			case "method":
				upstream.fetch.Method = "{{ .object.method }}"
			case "same path":
				cfg.Fields[0].Path = []string{"products"}
			case "renamed field":
				cfg.Fields = append(cfg.Fields, plan.FieldConfiguration{TypeName: "Employee", FieldName: "notes", Path: []string{"id"}})
			}
			check := func(t *testing.T, actual plan.Plan) {
				raw := actual.(*plan.SynchronousResponsePlan).Response.RawFetches
				require.Len(t, raw, 3)
				root := raw[0].Fetch.FetchInfo().EntityReuse
				if tc == "disabled" || tc == "operation name" {
					require.Nil(t, root)
				} else {
					require.Len(t, root.Nested, 2)
					require.Equal(t, []string{"employees"}, root.Nested[0].Path)
					require.Equal(t, []string{"employee"}, root.Nested[1].Path)
				}
				batch := raw[1].Fetch.(*resolve.SingleFetch)
				single := raw[2].Fetch.(*resolve.SingleFetch)
				require.True(t, batch.RequiresEntityBatchFetch)
				require.True(t, single.RequiresEntityFetch)
				require.Equal(t, cfg.EnableMultiFetch, batch.SubgraphOperation != nil)
				field := resolve.EntityField{ResponseKey: "label", Selection: "products(first: $limit)", Variables: []string{"limit"}}
				switch tc {
				case "batch and single", "deferred input", "same path":
					require.NotNil(t, batch.Info.EntityReuse)
					require.Equal(t, []resolve.EntityField{
						{ResponseKey: "notes", Selection: "notes"},
						{ResponseKey: "list", Selection: "products(first: $limit)", Variables: []string{"limit"}},
						{ResponseKey: "more", Selection: "products(first: $other)", Variables: []string{"other"}},
					}, batch.Info.EntityReuse.Selections[0].Fields)
				case "renamed field":
					require.Nil(t, batch.Info.EntityReuse)
				default:
					require.Nil(t, batch.Info.EntityReuse)
					require.Nil(t, single.Info.EntityReuse)
					return
				}
				require.NotNil(t, single.Info.EntityReuse)
				require.Equal(t, []resolve.EntityField{field}, single.Info.EntityReuse.Selections[0].Fields)
			}
			datasourcetesting.RunTest(multiFetchArgDefinition(), operation, "Staff", nil, cfg, datasourcetesting.WithFieldInfo(), datasourcetesting.WithPlanCheck(check))(t)
		})
	}
}

func TestEntityReusePostprocess(t *testing.T) {
	for _, multi := range []bool{false, true} {
		config := multiFetchPlanConfig(t, multi)
		config.EnableEntityReuse = true
		var opts []postprocess.ProcessorOption
		if multi {
			opts = append(opts, postprocess.EnableMultiFetch())
		}
		check := func(t *testing.T, actual plan.Plan) {
			tree := actual.(*plan.SynchronousResponsePlan).Response.Fetches
			root := tree.ChildNodes[0].Item.Fetch.(*resolve.SingleFetch)
			require.Nil(t, root.Info.EntityReuse)
			if multi {
				entries := tree.ChildNodes[1].Item.Fetch.(*resolve.MultiEntityFetch).Input.Entries
				require.Nil(t, entries[0].Info.EntityReuse)
				require.Nil(t, entries[1].Info.EntityReuse)
			} else {
				siblings := tree.ChildNodes[1].ChildNodes
				require.Nil(t, siblings[0].Item.Fetch.FetchInfo().EntityReuse)
				require.Nil(t, siblings[1].Item.Fetch.FetchInfo().EntityReuse)
			}
		}
		datasourcetesting.RunTest(multiFetchDefinition(), "{employees{id products} employee{id notes}}", "", nil, config,
			datasourcetesting.WithFieldInfo(), datasourcetesting.WithPostProcessor(opts...), datasourcetesting.WithPlanCheck(check))(t)
	}
}

func TestEntityReusePlannedFetches(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		response := staffPlanner(t, new(staffTransport), enabled, staffOperation)()
		nodes := response.Fetches.ChildNodes
		require.Len(t, nodes, 4)
		require.Nil(t, nodes[0].Item.Fetch.FetchInfo().EntityReuse)
		producer := nodes[1].Item.Fetch.FetchInfo()
		require.Nil(t, nodes[2].Item.Fetch.FetchInfo().EntityReuse)
		consumer := nodes[3].Item.Fetch.FetchInfo()
		require.Equal(t, "people", producer.DataSourceID)
		require.Equal(t, producer.DataSourceID, consumer.DataSourceID)
		if !enabled {
			require.Nil(t, producer.EntityReuse)
			require.Nil(t, consumer.EntityReuse)
			continue
		}
		require.Len(t, producer.EntityReuse.Selections, 1)
		require.Equal(t, []resolve.EntityField{{ResponseKey: "name", Selection: "name"}}, producer.EntityReuse.Selections[0].Produces)
		require.Equal(t, []resolve.EntityField{
			{ResponseKey: "name", Selection: "name"},
			{ResponseKey: "manager", Selection: "manager{id,__typename,}"},
		}, producer.EntityReuse.Selections[0].Fields)
		require.Equal(t, &resolve.EntityReusePlan{Selections: []resolve.EntitySelection{{
			TypeName: "Employee", Key: []resolve.EntityKeyField{{Name: "id"}}, Fields: []resolve.EntityField{{ResponseKey: "label", Selection: "name"}},
		}}}, consumer.EntityReuse)
	}
}
