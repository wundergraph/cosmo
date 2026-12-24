package graphql_datasource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astnormalization"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astprinter"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvalidation"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/postprocess"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafeparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

// The operations of this file run against three subgraphs that answer any query, and the response of the engine
// is compared with the answer of one server that has all the data.
const officeSupergraph = `
	directive @defer(if: Boolean! = true, label: String) on FRAGMENT_SPREAD | INLINE_FRAGMENT
	type Query { staff: [Employee] boss: Employee things: [Thing] }
	type Mutation { hire: Employee promote: Employee praise: Employee }
	type Subscription { hired: Employee praised: Employee joined: Thing }
	union Thing = Employee | Dog | Cat
	type Employee { id: ID! title: String size: String award: String name: String note(n: Int): String badge: String manager: Employee peers: [Employee] lead: Employee pet: Animal pets: [Animal] }
	interface Animal { name: String }
	type Dog implements Animal { name: String bark: String friends: [Employee] toys: Int }
	type Cat implements Animal { name: String lives: Int }`

type officeOptions struct {
	conditional, reuse, multi, schedule bool
	// intern shares templates and response trees between the plans of a runner and does not compact them.
	intern bool
}

// the options of the router
func officeRouterOptions(conditional bool) officeOptions {
	return officeOptions{conditional: conditional, multi: true, schedule: true}
}

// officeSource adds a subgraph to the transport.
func officeSource(t *testing.T, transport *officeTransport, host, schema string, metadata *plan.DataSourceMetadata) plan.DataSource {
	t.Helper()
	sdl, err := NewSchemaConfiguration(schema, &FederationConfiguration{Enabled: true, ServiceSDL: schema})
	require.NoError(t, err)
	config, err := NewConfiguration(ConfigurationInput{SchemaConfiguration: sdl, Fetch: &FetchConfiguration{URL: "http://" + host}, Subscription: &SubscriptionConfiguration{URL: "http://" + host}})
	require.NoError(t, err)
	transport.schemas[host], err = config.UpstreamSchema()
	require.NoError(t, err)
	ds, err := plan.NewDataSourceConfiguration(host, &Factory[Configuration]{httpClient: &http.Client{Transport: transport}, subscriptionClient: transport}, metadata, config)
	require.NoError(t, err)
	return ds
}

func officePlanConfig(t *testing.T, transport *officeTransport, opts officeOptions) plan.Configuration {
	t.Helper()
	source := func(host, schema string, metadata *plan.DataSourceMetadata) plan.DataSource {
		metadata.Keys = plan.FederationFieldConfigurations{{TypeName: "Employee", SelectionSet: "id"}}
		if host != "directory" {
			metadata.Keys = append(metadata.Keys, plan.FederationFieldConfiguration{TypeName: "Dog", SelectionSet: "name"})
		}
		return officeSource(t, transport, host, schema, metadata)
	}
	return plan.Configuration{
		EnableConditionalPlanning:    opts.conditional,
		EnableEntityReuse:            opts.reuse,
		EnableDefer:                  true,
		EnableMultiFetch:             opts.multi,
		DisableResolveFieldPositions: true,
		Fields: plan.FieldConfigurations{{
			TypeName: "Employee", FieldName: "note",
			Arguments: plan.ArgumentsConfigurations{{Name: "n", SourceType: plan.FieldArgumentSource}},
		}},
		DataSources: []plan.DataSource{
			source("directory", `type Query { staff: [Employee] boss: Employee } type Mutation { hire: Employee promote: Employee } type Subscription { hired: Employee } type Employee @key(fields: "id") { id: ID! title: String size: String }`, &plan.DataSourceMetadata{
				RootNodes: []plan.TypeField{{TypeName: "Query", FieldNames: []string{"staff", "boss"}}, {TypeName: "Mutation", FieldNames: []string{"hire", "promote"}}, {TypeName: "Subscription", FieldNames: []string{"hired"}}, {TypeName: "Employee", FieldNames: []string{"id", "title", "size"}}},
			}),
			source("people", `schema { query: Queries mutation: Mutations subscription: Events } type Queries { things: [Thing] } type Mutations { praise: Employee } type Events { praised: Employee joined: Thing } union Thing = Employee | Dog | Cat type Employee @key(fields: "id") { id: ID! title: String @external size: String @external award: String @requires(fields: "title size") name: String note(n: Int): String badge: String @requires(fields: "title") manager: Employee pet: Animal pets: [Animal] }
				interface Animal { name: String } type Dog implements Animal @key(fields: "name") { name: String bark: String friends: [Employee] } type Cat implements Animal { name: String lives: Int }`, &plan.DataSourceMetadata{
				RootNodes: []plan.TypeField{{TypeName: "Query", FieldNames: []string{"things"}}, {TypeName: "Mutation", FieldNames: []string{"praise"}}, {TypeName: "Subscription", FieldNames: []string{"praised", "joined"}}, {TypeName: "Employee", FieldNames: []string{"id", "name", "note", "badge", "award", "manager", "pet", "pets"}, ExternalFieldNames: []string{"title", "size"}}, {TypeName: "Dog", FieldNames: []string{"name", "bark", "friends"}}},
				ChildNodes: []plan.TypeField{
					{TypeName: "Animal", FieldNames: []string{"name"}},
					{TypeName: "Cat", FieldNames: []string{"name", "lives"}},
				},
				FederationMetaData: plan.FederationMetaData{Requires: plan.FederationFieldConfigurations{
					{TypeName: "Employee", FieldName: "badge", SelectionSet: "title"},
					{TypeName: "Employee", FieldName: "award", SelectionSet: "title size"},
				}},
			}),
			source("teams", `type Employee @key(fields: "id") { id: ID! peers: [Employee] lead: Employee } type Dog @key(fields: "name") { name: String toys: Int }`, &plan.DataSourceMetadata{
				RootNodes: []plan.TypeField{{TypeName: "Employee", FieldNames: []string{"id", "peers", "lead"}}, {TypeName: "Dog", FieldNames: []string{"name", "toys"}}},
			}),
		},
	}
}

type officeObject map[string]any

// officeData has the answers of a server.
type officeData struct {
	resolve func(parent officeObject, field string, args map[string]string, mutations int) any
	matches func(parent officeObject, typeName string) bool // whether the object has the type of a fragment
}

var officeServer = officeData{
	resolve: officeValue,
	matches: func(parent officeObject, typeName string) bool {
		return typeName == parent["__typename"] || typeName == "Thing" || typeName == "Animal" && parent["__typename"] != "Employee"
	},
}

// officeValue resolves one field. Only mutations change something, the titles, so between them an answer is always the same.
func officeValue(parent officeObject, field string, args map[string]string, mutations int) any {
	employee := func(id int) any {
		return officeObject{"__typename": "Employee", "id": fmt.Sprint(id)}
	}
	animal := func(i int) any {
		if i%2 == 0 {
			return officeObject{"__typename": "Dog", "name": fmt.Sprintf("Dog \"%d\"", i), "bark": "wuff"}
		}
		return officeObject{"__typename": "Cat", "name": fmt.Sprintf("Cat %d", i), "lives": i}
	}
	if parent == nil {
		switch field {
		case "staff":
			return []any{employee(1), employee(2), nil, employee(3), employee(1)}
		case "things":
			return []any{employee(3), animal(2), animal(1), nil, employee(1), animal(4)}
		case "joined":
			return animal(2)
		}
		return employee(2)
	}
	if v, ok := parent[field]; ok && field != "title" {
		return v
	}
	switch field {
	case "friends":
		return []any{employee(1), employee(3)}
	case "toys":
		return 3
	case "bark":
		return "wuff"
	}
	if parent["__typename"] != "Employee" {
		return nil
	}
	id := int(parent["id"].(string)[0] - '0')
	switch field {
	case "title":
		if id == 3 {
			return nil
		}
		return fmt.Sprintf("title %d after %d mutations", id, mutations)
	case "size":
		return "small"
	case "badge", "award":
		if title, sent := parent["title"]; sent && title != officeValue(officeObject{"__typename": "Employee", "id": parent["id"]}, "title", nil, mutations) {
			return "wrong title"
		}
		return fmt.Sprintf("%s %d", field, id)
	case "name":
		return fmt.Sprintf("name\n%d", id)
	case "note":
		return fmt.Sprintf("note %d/%s", id, args["n"])
	case "manager":
		if id == 4 {
			return nil
		}
		return employee(id%4 + 1)
	case "lead":
		return employee((id + 1) % 4)
	case "peers":
		return []any{employee(id%3 + 1), employee(1), employee(id)}
	case "pet":
		return animal(id)
	case "pets":
		return []any{animal(id), nil, animal(id + 1)}
	}
	return nil
}

// officeExecution executes the selection sets of one document as the specification says.
type officeExecution struct {
	officeData

	doc        *ast.Document
	variables  *astjson.Value
	isSubgraph bool // has only the required fields that the engine sends
	// mutations counts how many mutations ran before the current field, nil when they change nothing.
	mutations *atomic.Int64
}

func (e *officeExecution) selected(directives []int) bool {
	for _, ref := range directives {
		name := e.doc.DirectiveNameString(ref)
		if name != "skip" && name != "include" {
			continue
		}
		value, _ := e.doc.DirectiveArgumentValueByName(ref, []byte("if"))
		if on := e.value(value) == "true"; on == (name == "skip") {
			return false
		}
	}
	return true
}

func (e *officeExecution) value(value ast.Value) string {
	if value.Kind == ast.ValueKindVariable {
		if v := e.variables.Get(e.doc.VariableValueNameString(value.Ref)); v != nil {
			return v.String()
		}
		return "undefined"
	}
	out, err := e.doc.ValueToJSON(value)
	if err != nil {
		return err.Error()
	}
	return string(out)
}

type officeField struct {
	key  string
	refs []int
}

func (e *officeExecution) collect(set int, parent officeObject, fields []officeField) []officeField {
	for _, ref := range e.doc.SelectionSets[set].SelectionRefs {
		selection := e.doc.Selections[ref]
		switch selection.Kind {
		case ast.SelectionKindField:
			if !e.selected(e.doc.Fields[selection.Ref].Directives.Refs) {
				continue
			}
			key := string(e.doc.FieldAliasOrNameBytes(selection.Ref))
			i := slices.IndexFunc(fields, func(f officeField) bool { return f.key == key })
			if i < 0 {
				i, fields = len(fields), append(fields, officeField{key: key})
			}
			fields[i].refs = append(fields[i].refs, selection.Ref)
		case ast.SelectionKindInlineFragment:
			fragment := e.doc.InlineFragments[selection.Ref]
			if !e.selected(fragment.Directives.Refs) {
				continue
			}
			if e.doc.InlineFragmentHasTypeCondition(selection.Ref) {
				if parent != nil && !e.matches(parent, e.doc.InlineFragmentTypeConditionNameString(selection.Ref)) {
					continue
				}
			}
			fields = e.collect(fragment.SelectionSet, parent, fields)
		}
	}
	return fields
}

func (e *officeExecution) object(out *bytes.Buffer, sets []int, parent officeObject) {
	var fields []officeField
	for _, set := range sets {
		fields = e.collect(set, parent, fields)
	}
	out.WriteByte('{')
	for i, field := range fields {
		if i != 0 {
			out.WriteByte(',')
		}
		fmt.Fprintf(out, "%q:", field.key)
		ref := field.refs[0]
		name, args := e.doc.FieldNameString(ref), make(map[string]string)
		for _, arg := range e.doc.FieldArguments(ref) {
			args[e.doc.ArgumentNameString(arg)] = e.value(e.doc.ArgumentValue(arg))
		}
		var value any
		switch {
		case name == "_entities":
			list := []any{}
			for _, representation := range e.variables.GetArray(strings.TrimPrefix(e.argumentVariable(ref), "$")) {
				var entity officeObject
				if err := json.Unmarshal(representation.MarshalTo(nil), &entity); err != nil {
					panic(err)
				}
				list = append(list, entity)
			}
			value = list
		case name == "__typename" && parent == nil:
			value = map[ast.OperationType]string{ast.OperationTypeQuery: "Query", ast.OperationTypeMutation: "Mutation", ast.OperationTypeSubscription: "Subscription"}[e.doc.OperationDefinitions[0].OperationType]
		default:
			if parent == nil && e.mutations != nil && e.doc.OperationDefinitions[0].OperationType == ast.OperationTypeMutation {
				e.mutations.Add(1)
			}
			var mutations int
			if e.mutations != nil {
				mutations = int(e.mutations.Load())
			}
			value = e.resolve(parent, name, args, mutations)
			if _, sent := parent["title"]; e.isSubgraph && !sent && (name == "badge" || name == "award") {
				value = "no title"
			}
		}
		var children []int
		for _, ref := range field.refs {
			if e.doc.Fields[ref].HasSelections {
				children = append(children, e.doc.Fields[ref].SelectionSet)
			}
		}
		e.write(out, children, value)
	}
	out.WriteByte('}')
}

func (e *officeExecution) argumentVariable(field int) string {
	arg, _ := e.doc.FieldArgument(field, []byte("representations"))
	return e.doc.VariableValueNameString(e.doc.ArgumentValue(arg).Ref)
}

func (e *officeExecution) write(out *bytes.Buffer, sets []int, value any) {
	switch v := value.(type) {
	case officeObject:
		e.object(out, sets, v)
	case []any:
		out.WriteByte('[')
		for i, item := range v {
			if i != 0 {
				out.WriteByte(',')
			}
			e.write(out, sets, item)
		}
		out.WriteByte(']')
	default:
		b, err := json.Marshal(v)
		if err != nil {
			panic(err)
		}
		out.Write(b)
	}
}

func (d officeData) execute(query, variables string, isSubgraph bool, mutations *atomic.Int64) (string, error) {
	doc, report := astparser.ParseGraphqlDocumentString(query)
	if report.HasErrors() {
		return "", &report
	}
	e := &officeExecution{officeData: d, doc: &doc, variables: astjson.MustParse(variables), isSubgraph: isSubgraph, mutations: mutations}
	var out bytes.Buffer
	out.WriteString(`{"data":`)
	e.object(&out, []int{doc.OperationDefinitions[0].SelectionSet}, nil)
	out.WriteByte('}')
	return out.String(), nil
}

// officeTransport answers for all subgraphs, and rejects a query that is not valid for the schema of its subgraph.
type officeTransport struct {
	schemas map[string]*ast.Document
	server  func(host string) officeData
	failing string // the host that answers with an error
	offline string // the host that does not answer

	rejectRepeated bool // rejects a request that has the same field with @requires twice

	mu        sync.Mutex
	requests  int
	state     *atomic.Int64 // what mutations change, nil when they change nothing
	rejected  error         // why the last invalid request was invalid
	mutations []string      // the root fields of mutations in the order in which they ran
}

// record keeps what the subgraph got.
func (o *officeTransport) record(doc *ast.Document) error {
	root := doc.OperationDefinitions[0]
	for _, ref := range doc.SelectionSetFieldRefs(root.SelectionSet) {
		if !o.rejectRepeated || doc.FieldNameString(ref) != "_entities" {
			continue
		}
		for _, fragment := range doc.SelectionSetInlineFragmentSelections(doc.Fields[ref].SelectionSet) {
			seen := make(map[string]struct{})
			for _, field := range doc.SelectionSetFieldRefs(doc.InlineFragments[doc.Selections[fragment].Ref].SelectionSet) {
				key := string(doc.FieldAliasOrNameBytes(field))
				if _, exists := seen[key]; exists && (key == "badge" || key == "award") {
					return fmt.Errorf("the field %s is repeated", key)
				}
				seen[key] = struct{}{}
			}
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.requests++
	if root.OperationType == ast.OperationTypeMutation {
		for _, ref := range doc.SelectionSetFieldRefs(root.SelectionSet) {
			o.mutations = append(o.mutations, doc.FieldNameString(ref))
		}
	}
	return nil
}

func (o *officeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host == o.offline {
		return nil, errors.New("offline")
	}
	res, err := o.answer(req)
	if err != nil {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.rejected = err
	}
	return res, err
}

// Subscribe sends one event.
func (o *officeTransport) Subscribe(ctx *resolve.Context, options GraphQLSubscriptionOptions, updater resolve.SubscriptionUpdater) error {
	body, err := json.Marshal(options.Body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx.Context(), http.MethodPost, options.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	res, err := o.RoundTrip(req)
	if err != nil {
		return err
	}
	event, err := io.ReadAll(res.Body)
	if err = errors.Join(err, res.Body.Close()); err != nil {
		return err
	}
	go func() {
		updater.Update(event, nil)
		updater.Complete()
		updater.Done()
	}()
	return nil
}

func (o *officeTransport) answer(req *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err = errors.Join(err, req.Body.Close()); err != nil {
		return nil, err
	}
	request := astjson.MustParseBytes(body)
	variables := "{}"
	if v := request.Get("variables"); v != nil {
		variables = v.String()
	}
	query := string(request.GetStringBytes("query"))
	doc, report := astparser.ParseGraphqlDocumentString(query)
	if !report.HasErrors() {
		astvalidation.DefaultOperationValidator().Validate(&doc, o.schemas[req.URL.Host], &report)
	}
	if report.HasErrors() {
		return nil, fmt.Errorf("%w: %s", &report, body)
	}
	if err := o.record(&doc); err != nil {
		return nil, fmt.Errorf("%w: %s", err, body)
	}
	if o.state != nil && doc.OperationDefinitions[0].OperationType == ast.OperationTypeQuery {
		time.Sleep(200 * time.Microsecond) // so that a mutation that does not wait changes the title too early
	}
	response, err := o.server(req.URL.Host).execute(query, variables, true, o.state)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, body)
	}
	if req.URL.Host == o.failing {
		response = `{"errors":[{"message":"failed"}],"data":null}`
	}
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(response)), Request: req}, nil
}

// officeOperation writes random operations. A response key always stands for the same field and arguments.
type officeOperation struct {
	*rand.Rand

	out        strings.Builder
	directives bool
	defers     []string
	flat       bool // employees and dogs have no fragments
	renamed    bool // aliases have the names of other fields, also of those that the engine needs for itself
}

func (o *officeOperation) condition() {
	if !o.directives || o.IntN(3) != 0 {
		return
	}
	fmt.Fprintf(&o.out, " @%s(if: $%c)", []string{"skip", "include"}[o.IntN(2)], 'x'+rune(o.IntN(3)))
}

func (o *officeOperation) employee(depth int) {
	o.out.WriteString(" {")
	for range 1 + o.IntN(4) {
		o.employeeSelection(depth)
	}
	o.out.WriteString(" }")
}

func (o *officeOperation) animal(depth int) {
	name := " name"
	if o.renamed {
		name = " label: name"
	}
	o.out.WriteString(" {" + []string{name, " __typename" + name, ""}[o.IntN(3)] + " ... on Dog")
	o.condition()
	o.dog(depth)
	o.out.WriteString(" ... on Cat { lives }")
	if depth > 0 && o.IntN(3) == 0 {
		o.fragment(" ... on Animal")
		o.animal(depth - 1)
	}
	o.out.WriteString(" }")
}

func (o *officeOperation) dog(depth int) {
	name := " name"
	if o.renamed {
		name = " name: bark"
	}
	o.out.WriteString(" { bark" + []string{"", name, " toys"}[o.IntN(3)])
	o.condition()
	if depth > 0 && o.IntN(3) == 0 {
		o.out.WriteString(" friends")
		o.condition()
		o.employee(depth - 1)
	}
	if depth > 0 && !o.flat && o.IntN(3) == 0 {
		o.fragment(" ... on Dog")
		o.dog(depth - 1)
	}
	o.out.WriteString(" }")
}

// thing selects from a union of entities of several subgraphs and an object without a key.
func (o *officeOperation) thing(depth int) {
	o.out.WriteString(" { __typename")
	for range 1 + o.IntN(3) {
		switch o.IntN(5) {
		case 0, 1:
			o.typedFragment(" ... on Employee")
			o.employee(depth - 1)
		case 2:
			o.typedFragment(" ... on Dog")
			o.dog(depth - 1)
		case 3:
			o.typedFragment(" ... on Animal")
			o.animal(depth - 1)
		case 4:
			o.fragment(" ... on Thing")
			if depth > 1 {
				o.thing(depth - 1)
			} else {
				o.out.WriteString(" { ... on Cat { lives } }")
			}
		}
	}
	o.out.WriteString(" }")
}

// fragment starts a fragment, which can be deferred and have a condition.
func (o *officeOperation) fragment(typed string) {
	o.typedFragment([]string{" ...", typed}[o.IntN(2)])
}

func (o *officeOperation) typedFragment(typed string) {
	o.out.WriteString(typed)
	if len(o.defers) != 0 && o.IntN(2) == 0 {
		o.out.WriteString(o.defers[o.IntN(len(o.defers))])
	}
	o.condition()
}

func (o *officeOperation) employeeSelection(depth int) {
	kind := o.IntN(14)
	if depth == 0 {
		kind = o.IntN(7)
	} else if o.flat {
		kind = o.IntN(11)
	}
	switch kind {
	case 0, 1, 2, 3, 4:
		fields := []string{" id", " name", " title", " label: name", []string{" badge", " award"}[o.IntN(2)]}
		if o.renamed {
			fields[0], fields[1], fields[2] = " id: name", " name: title", " title: size"
		}
		o.out.WriteString(fields[kind])
		o.condition()
	case 5:
		o.out.WriteString([]string{" one: note(n: 1)", " many: note(n: $n)", " other: note(n: $n)"}[o.IntN(3)])
		o.condition()
	case 6:
		o.out.WriteString([]string{" pet", " pets"}[o.IntN(2)])
		o.condition()
		o.animal(depth)
	case 7, 8, 9, 10:
		o.out.WriteString([]string{" manager", " peers", " lead", " superior: manager"}[kind-7])
		o.condition()
		o.employee(depth - 1)
	default:
		o.fragment(" ... on Employee")
		o.employee(depth - 1)
	}
}

func (o *officeOperation) rootFields(depth int, fields []string, mutation bool) {
	for _, field := range fields {
		if o.IntN(3) == 0 {
			continue
		}
		if depth > 0 && o.IntN(4) == 0 {
			defers := o.defers
			if mutation {
				o.defers = nil // a root field of a mutation can't be deferred
			}
			o.fragment("...")
			o.defers = defers
			o.out.WriteString(" {")
			o.rootFields(depth-1, []string{field}, mutation)
			o.out.WriteString(" __typename }")
			continue
		}
		o.out.WriteString(" " + field)
		o.condition()
		if field == "things" || field == "joined" {
			o.thing(2)
		} else {
			o.employee(3)
		}
	}
}

func randomOfficeOperation(seed uint64, kind string) string {
	o := &officeOperation{
		Rand:       rand.New(rand.NewPCG(seed, 7)),
		directives: strings.Contains(kind, "conditions"),
		flat:       strings.Contains(kind, "repeated fields"),
	}
	if strings.Contains(kind, "defers") {
		o.defers = []string{" @defer", " @defer(if: $z)", " @defer(if: $x)"}
	}
	o.renamed = o.IntN(4) == 0
	operationType, fields := "query", []string{"staff", "things", "boss"}
	if strings.Contains(kind, "mutations") {
		operationType, fields = "mutation", []string{"hire", "praise", "promote", "praise", "hire"}
		if len(o.defers) != 0 {
			o.defers = o.defers[1:]
		}
	}
	if strings.Contains(kind, "subscriptions") {
		field := []string{"hired", "praised", "joined"}[o.IntN(3)]
		o.out.WriteString(field)
		if field == "joined" {
			o.thing(3)
		} else {
			o.employee(3)
		}
		return declareOffice("subscription", " {"+o.out.String()+" }")
	}
	o.rootFields(2, fields, operationType == "mutation")
	return declareOffice(operationType, " {"+o.out.String()+" __typename }")
}

// declareOffice declares the variables that a selection set uses.
func declareOffice(operationType, selections string) string {
	var used []string
	for _, declaration := range []string{"$x: Boolean!", "$y: Boolean!", "$z: Boolean!", "$n: Int"} {
		if strings.Contains(selections, declaration[:2]) {
			used = append(used, declaration)
		}
	}
	if len(used) == 0 {
		return operationType + " Office" + selections
	}
	return operationType + " Office(" + strings.Join(used, ", ") + ")" + selections
}

type officeRunner struct {
	server     officeData // answers the whole operation
	opts       officeOptions
	transport  *officeTransport
	config     plan.Configuration
	definition ast.Document
	resolver   *resolve.Resolver
	processors []postprocess.ProcessorOption
	authorizer resolve.Authorizer
}

func newOfficeRunner(t *testing.T, opts officeOptions) *officeRunner {
	t.Helper()
	transport := &officeTransport{schemas: map[string]*ast.Document{}, server: func(string) officeData { return officeServer }}
	return newGraphRunner(t, opts, officeServer, transport, officePlanConfig(t, transport, opts), officeSupergraph)
}

func newGraphRunner(t *testing.T, opts officeOptions, server officeData, transport *officeTransport, config plan.Configuration, supergraph string) *officeRunner {
	t.Helper()
	var processors []postprocess.ProcessorOption
	if opts.conditional {
		processors = append(processors, postprocess.EnableConditionalPlanning())
	}
	if opts.multi {
		processors = append(processors, postprocess.EnableMultiFetch())
	}
	if opts.schedule {
		processors = append(processors, postprocess.EnableScheduleFetches())
	}
	if opts.intern {
		processors = append(processors, postprocess.InternResponseShapes(), postprocess.InternStaticTemplates())
	}
	return &officeRunner{
		server:     server,
		opts:       opts,
		transport:  transport,
		config:     config,
		definition: unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(supergraph),
		resolver:   resolve.New(t.Context(), resolve.ResolverOptions{MaxConcurrency: 4, EnableEntityReuse: opts.reuse}),
		processors: processors,
	}
}

// officeFrames puts incremental parts into the initial response.
type officeFrames struct {
	bytes.Buffer

	data    *astjson.Value
	parts   int
	pending map[string][]string
	err     error
}

func (f *officeFrames) Complete() {}

func (f *officeFrames) Flush(bool) error {
	f.parts++
	frame, err := astjson.ParseBytes(bytes.Clone(f.Bytes()))
	f.Reset()
	if err != nil {
		return err
	}
	if f.data == nil {
		f.data, f.pending = frame.Get("data"), make(map[string][]string)
	}
	if frame.Get("errors") != nil {
		f.err = fmt.Errorf("unexpected errors: %s", frame)
	}
	for _, item := range frame.GetArray("incremental") {
		target := f.data.Get(append(f.pending[string(item.GetStringBytes("id"))], f.path(item.Get("subPath"))...)...)
		if target == nil {
			return fmt.Errorf("no target for %s", item)
		}
		if _, _, err := astjson.MergeValues(nil, target, item.Get("data")); err != nil {
			return err
		}
	}
	for _, item := range frame.GetArray("pending") {
		f.pending[string(item.GetStringBytes("id"))] = f.path(item.Get("path"))
	}
	for _, item := range frame.GetArray("completed") {
		if item.Get("errors") != nil {
			f.err = fmt.Errorf("unexpected errors: %s", frame)
		}
	}
	return nil
}

func (f *officeFrames) path(value *astjson.Value) (path []string) {
	for _, element := range value.GetArray() {
		path = append(path, strings.Trim(element.String(), `"`))
	}
	return path
}

// officeEvents keeps the response of the only event.
type officeEvents struct {
	bytes.Buffer
}

func (e *officeEvents) Complete() {}

func (e *officeEvents) Heartbeat() error { return nil }

func (e *officeEvents) Flush() error { return nil }

func (e *officeEvents) Error(data []byte) { e.Write(data) }

type officePlan struct {
	planned   plan.Plan
	variables string // the arguments that normalization extracted
}

// plan prepares the operation in the same steps as the router.
func (r *officeRunner) plan(query, variables string) (p officePlan, err error) {
	operation := unsafeparser.ParseGraphqlDocumentString(query)
	operation.Input.Variables = []byte(variables)
	options := []astnormalization.Option{
		astnormalization.WithRemoveNotMatchingOperationDefinitions(),
		astnormalization.WithInlineFragmentSpreads(), astnormalization.WithRemoveFragmentDefinitions(),
		astnormalization.WithRemoveUnusedVariables(),
	}
	extract := []astnormalization.Option{astnormalization.WithExtractVariables()}
	if r.opts.conditional {
		options = append(options, astnormalization.WithPreserveConditionals())
		extract = append(extract, astnormalization.WithPreserveConditionals())
	} else {
		options = append(options, astnormalization.WithEnableDefer())
	}
	var report operationreport.Report
	astnormalization.NewWithOpts(options...).NormalizeNamedOperation(&operation, &r.definition, []byte("Office"), &report)
	if report.HasErrors() {
		return p, &report
	}
	astvalidation.DefaultOperationValidator().Validate(&operation, &r.definition, &report)
	if report.HasErrors() {
		return p, &report
	}
	astnormalization.NewWithOpts(extract...).NormalizeNamedOperation(&operation, &r.definition, []byte("Office"), &report)
	if report.HasErrors() {
		return p, &report
	}
	content, err := astprinter.PrintString(&operation)
	if err != nil {
		return p, err
	}
	variablesAfter := operation.Input.Variables
	operation = unsafeparser.ParseGraphqlDocumentString(content)
	operation.Input.Variables = variablesAfter
	planner, err := plan.NewPlanner(r.config)
	if err != nil {
		return p, err
	}
	p.planned = planner.Plan(&operation, &r.definition, "Office", &report)
	if report.HasErrors() {
		return p, &report
	}
	if err := postprocess.NewProcessor(r.processors...).ProcessWithError(p.planned); err != nil {
		return p, err
	}
	p.variables = string(operation.Input.Variables)
	if r.opts.intern {
		return p, nil
	}
	return p, planResponse(p.planned).CompactForCache(resolve.FreezeOptions{})
}

func planResponse(planned plan.Plan) *resolve.GraphQLResponse {
	if deferred, ok := planned.(*plan.DeferResponsePlan); ok {
		return deferred.Response.Response
	}
	if subscription, ok := planned.(*plan.SubscriptionResponsePlan); ok {
		return subscription.Response.Response
	}
	return planned.(*plan.SynchronousResponsePlan).Response
}

// run returns the response with all of its parts merged, and in how many parts it came, 0 for an ordinary one.
func (r *officeRunner) run(ctx context.Context, p officePlan, variables string) (response string, parts int, err error) {
	resolveCtx := resolve.NewContext(ctx)
	resolveCtx.SetAuthorizer(r.authorizer)
	resolveCtx.Variables = astjson.MustParse(variables)
	if p.variables != "" {
		// The request wins, because a cached plan also carries the variables of the request that it was made for.
		resolveCtx.Variables, _, err = astjson.MergeValues(nil, astjson.MustParse(p.variables), resolveCtx.Variables)
		if err != nil {
			return "", 0, err
		}
	}
	if subscription, ok := p.planned.(*plan.SubscriptionResponsePlan); ok {
		events := &officeEvents{}
		err = r.resolver.ResolveGraphQLSubscription(resolveCtx, subscription.Response, events, nil)
		return events.String(), 0, err
	}
	var out bytes.Buffer
	deferred, ok := p.planned.(*plan.DeferResponsePlan)
	if !ok {
		_, err = r.resolver.ArenaResolveGraphQLResponse(resolveCtx, planResponse(p.planned), &out)
		return out.String(), 0, err
	}
	if r.opts.conditional {
		mask, err := resolve.EvaluateConditions(deferred.Response.Response.ConditionTable, resolveCtx.VariablesView())
		if err != nil {
			return "", 0, err
		}
		if !deferred.Response.HasPotentiallyActiveDefers(mask) {
			_, err = r.resolver.ResolveGraphQLDeferResponseSynchronous(resolveCtx, deferred.Response, &out)
			return out.String(), 0, err
		}
	}
	frames := &officeFrames{}
	if _, err = r.resolver.ResolveGraphQLDeferResponse(resolveCtx, deferred.Response, frames); err != nil {
		return "", 0, err
	}
	return fmt.Sprintf(`{"data":%s}`, frames.data), frames.parts, frames.err
}

// sortedJSON drops the order of keys, because a deferred part can only add keys at the end.
func sortedJSON(t *testing.T, input string) string {
	t.Helper()
	var value any
	require.NoError(t, json.Unmarshal([]byte(input), &value))
	out, err := json.Marshal(value)
	require.NoError(t, err)
	return string(out)
}

// mutationsInOrder returns the root fields of a response in the order in which one server runs them.
func mutationsInOrder(t *testing.T, response string) (fields []string) {
	t.Helper()
	data, err := astjson.MustParse(response).Get("data").Object()
	require.NoError(t, err)
	data.Visit(func(key []byte, _ *astjson.Value) {
		if string(key) != "__typename" {
			fields = append(fields, string(key))
		}
	})
	return fields
}

func officeVariables(bits int) string {
	return fmt.Sprintf(`{"x":%t,"y":%t,"z":%t,"n":%d}`, bits&1 != 0, bits&2 != 0, bits&4 != 0, bits%3)
}

// requireOneServerResponses compares the responses for every value of the variables.
func (r *officeRunner) requireOneServerResponses(t *testing.T, query string) {
	t.Helper()
	var p officePlan
	for bits := range 8 {
		variables := officeVariables(bits)
		// Conditional planning makes one plan for all values.
		if bits == 0 || !r.opts.conditional {
			var err error
			p, err = r.plan(query, variables)
			require.NoError(t, err, "%s\n%s", query, variables)
		}
		var state *atomic.Int64
		r.transport.mutations, r.transport.state = nil, nil
		// Deferred fields see what the last mutation did, or they come with the initial response and see what the one before them did.
		// Both are right, so the mutations only change something when no fragment is deferred.
		if strings.HasPrefix(query, "mutation") && (!strings.Contains(query, "@defer") || bits&5 == 0) {
			state, r.transport.state = new(atomic.Int64), new(atomic.Int64)
		}
		want, err := r.server.execute(query, variables, false, state)
		require.NoError(t, err)
		got, _, err := r.run(t.Context(), p, variables)
		require.NoError(t, r.transport.rejected, "%s\n%s", query, variables)
		require.NoError(t, err, "%s\n%s", query, variables)
		require.Equal(t, sortedJSON(t, want), sortedJSON(t, got), "%s\n%s", query, variables)
		if strings.HasPrefix(query, "mutation") {
			require.Equal(t, mutationsInOrder(t, want), r.transport.mutations, "%s\n%s", query, variables)
		}
	}
}

func TestOperationsGetTheResponseOfOneServer(t *testing.T) {
	for _, tc := range []struct{ name, selections string }{
		{"a repeated field of an entity, and only one with a condition (1)", "{boss {badge @skip(if: $x) badge}}"},
		{"a repeated field of an entity, and only one with a condition (2)", "{boss {pets {name} pets @skip(if: $x) {... on Dog {bark}}}}"},
		{"repeated objects of an entity with different conditions (1)", "{boss {lead {... @skip(if: $x) {badge}} lead @include(if: $y) {superior: manager {title}}}}"},
		{"repeated objects of an entity with different conditions (2)", "{boss {peers {badge} peers @skip(if: $y) {name} peers @skip(if: $z) {pets {... on Cat {lives}}}}}"},
		{"nested fragments with fields of another subgraph", "{boss {badge ... @skip(if: $y) {... @include(if: $x) {id}}}}"},
		{"a field next to a nested fragment with a field of the same subgraph (1)", "{boss {... @skip(if: $x) {... @include(if: $y) {label: name} badge}}}"},
		{"a field next to a nested fragment with a field of the same subgraph (2)", "{boss {pet {... @skip(if: $x) {... @include(if: $y) {... on Dog {toys}}}}}}"},
		{"a field next to a nested fragment with a field of the same subgraph (3)", "{boss {pet {... @skip(if: $x) {... on Dog {first: toys}} ... @include(if: $y) {... on Dog {second: toys}}}}}"},
		{"a field next to a nested fragment at the root (1)", "{... @skip(if: $x) {... @include(if: $y) {first: boss {title}} second: boss {badge}}}"},
		{"a field next to a nested fragment at the root (2)", "{... @skip(if: $x) {... @include(if: $y) {... @skip(if: $z) {boss {title}}} staff {badge}}}"},
		{"an alias with the name of a key that another subgraph needs (1)", "{boss {id: title name}}"},
		{"an alias with the name of a key that another subgraph needs (2)", "{boss {title ... @skip(if: $x) {id: title} name}}"},
		{"an alias with the name of a key that another subgraph needs (3)", "{boss {pet {... on Dog {name: bark toys}}}}"},
		{"an alias with the name of a key that another subgraph needs (4)", "{boss {id: title ... @defer {name}}}"},
		{"an alias with the name of a field that another one requires", "{boss {title: size badge}}"},
		{"a field in a conditional fragment inside of a fragment with a type (1)", "{staff {pet {... on Dog {... @skip(if: $x) {bark} bark}}}}"},
		{"a field in a conditional fragment inside of a fragment with a type (2)", "{things {... on Dog {... @include(if: $x) {... on Animal {... on Cat {lives}}}}}}"},
		{"a conditional fragment inside of a fragment with a type that is written anew for the subgraph", "{things {... on Dog {... @include(if: $x) {bark}} ... on Animal {... on Cat {lives}}}}"},
		{"a condition on a fragment for the query type of a subgraph with another name", "{... on Query @include(if: $x) {things {... on Cat {lives}}}}"},
		{"a deferred field that requires another one of the same defer", "{things {... on Employee {... @defer {badge name}}}}"},
		{"two defers with the same object in fragments that are written anew for the subgraph", "{things {... on Employee @defer {lead {id}} ... on Animal {... on Cat {lives}} ... on Employee @defer {lead {title}}}}"},
		{"two defers with the same object in fragments that are written anew, and one of them with another field", "{boss {name} things {... on Animal {... on Cat {lives}} ... on Employee @defer {lead {id}}} ... @defer(if: $z) {boss {title} things {... on Employee {lead {title}}}}}"},
		{"a deferred key next to a fragment that needs the key (1)", "{boss {... @skip(if: $z) {label: name} badge ... @defer(if: $z) {id}}}"},
		{"a deferred key next to a fragment that needs the key (2)", "{boss {peers {pets {... on Cat {lives}}} peers @skip(if: $z) {... @defer {id} pets {... on Cat {lives}}}}}"},
		{"a deferred key next to a fragment that needs the key (3)", "{boss {... @include(if: $x) {badge} award ... @defer {title}}}"},
		{"two defers with the same object, and one of them with another field (1)", "{staff {... @defer {lead {name}} ... @defer {lead {title} name}}}"},
		{"two defers with the same object, and one of them with another field (2)", "{boss {... @defer {lead {name}} ... @defer {manager {name}} ... @defer {lead {title} manager {title} name}}}"},
		{"two defers with the same object, and one of them with another field (3)", "{boss {lead @include(if: $x) {... @defer {pet {name}}} ... @defer {lead @include(if: $x) {pet {... on Dog {bark}}} title}}}"},
		{"two defers with the same object, and one of them with another field (4)", "{boss {lead @include(if: $x) {... @defer {pet {name}}} ... @defer {title lead @include(if: $x) {... @defer {pet {... on Dog {bark}}}}}}}"},
		{"a defer with fields only in objects that are not deferred (1)", "{boss {lead {name} manager {name} ... @defer {lead {id} manager {title}}}}"},
		{"a defer with fields only in objects that are not deferred (2)", "{boss {manager {badge} ... @defer {... @defer(if: $x) {pet {name}} manager {id}}}}"},
		{"a defer with fields only in objects that are not deferred (3)", "{boss {lead {manager {manager {id} ... @defer {manager {lead {name}}} ... @defer {manager {lead {title}} badge}}}}}"},
		{"a defer inside of an object that two defers have (1)", "{boss {... @defer {lead {badge}} ... @defer(if: $z) {lead {... @defer(if: $x) {label: name}}}}}"},
		{"a defer inside of an object that two defers have (2)", "{boss {... @defer {... @defer(if: $x) {peers {pets {name}}} ... @defer(if: $z) {peers {badge}} title}}}"},
		{"a defer around another one that has no field of its own for any value", "{boss {lead {... @defer @skip(if: $x) {title @include(if: $x) ... @defer(if: $z) {badge}}}}}"},
		{"a defer in an object of a list that only one type of an interface has", "{boss {pet {... on Dog {friends {lead {name ... @defer {title}}}}}}}"},
	} {
		for _, conditional := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, conditional planning %t", tc.name, conditional), func(t *testing.T) {
				newOfficeRunner(t, officeRouterOptions(conditional)).requireOneServerResponses(t, declareOffice("query", tc.selections))
			})
		}
	}
}

func TestAMutationWaitsForAllFieldsOfTheOneBefore(t *testing.T) {
	for _, tc := range []struct{ name, selections string }{
		{"a field that requires one of another subgraph", "{praise {badge} hire {title} promote {id}}"},
		{"a chain of fields below a field of another subgraph", "{hire {lead {manager {title}}} promote {id}}"},
		{"a field with a condition", "{praise {lead @include(if: $x) {title}} hire @skip(if: $y) {title} promote {id}}"},
		{"the same mutation before and after another one, with different conditions", "{praise @include(if: $x) {badge} hire {title} praise {badge}}"},
		{"a field that is not deferred for some values", "{praise {... @defer(if: $z) {badge}} hire {title} promote {id}}"},
		{"a field that is not deferred for some values and needs one of two objects that come with one request", "{praise {lead {id} manager {lead {... @defer(if: $z) {title}}}} hire {title}}"},
	} {
		for _, conditional := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, conditional planning %t", tc.name, conditional), func(t *testing.T) {
				newOfficeRunner(t, officeRouterOptions(conditional)).requireOneServerResponses(t, declareOffice("mutation", tc.selections))
			})
		}
	}
}

func TestAMutationRunsAfterOneWithAFieldThatFailed(t *testing.T) {
	for _, conditional := range []bool{false, true} {
		t.Run(fmt.Sprintf("conditional planning %t", conditional), func(t *testing.T) {
			r := newOfficeRunner(t, officeRouterOptions(conditional))
			r.transport.offline = "directory"
			p, err := r.plan("mutation Office {first: praise {title} last: praise {name}}", "{}")
			require.NoError(t, err)
			response, _, err := r.run(t.Context(), p, "{}")
			require.NoError(t, err)
			require.Equal(t, `{"errors":[{"message":"Failed to fetch from Subgraph 'directory' at Path 'first'."}],"data":{"first":{"title":null},"last":{"name":"name\n2"}}}`, response)
			require.Equal(t, []string{"praise", "praise"}, r.transport.mutations)
		})
	}
}

var officeKinds = []string{"plain", "conditions", "defers", "conditions and defers", "mutations with conditions", "mutations with conditions and defers", "subscriptions with conditions", "repeated fields with conditions"}

func TestRandomOperationsGetTheResponseOfOneServer(t *testing.T) {
	t.Parallel()
	const seeds = 100
	for _, conditional := range []bool{false, true} {
		for _, kind := range officeKinds {
			t.Run(fmt.Sprintf("%s, conditional planning %t", kind, conditional), func(t *testing.T) {
				t.Parallel()
				r := newOfficeRunner(t, officeRouterOptions(conditional))
				r.transport.rejectRepeated = kind == "repeated fields with conditions"
				for seed := range uint64(seeds) {
					r.requireOneServerResponses(t, randomOfficeOperation(seed, kind))
				}
			})
		}
	}
}

func TestResponsesWithoutOneSubgraphAreTheSameWithConditionalPlanning(t *testing.T) {
	t.Parallel()
	const seeds = 30
	for _, failing := range []string{"directory", "people", "teams"} {
		t.Run(failing, func(t *testing.T) {
			t.Parallel()
			runners := []*officeRunner{newOfficeRunner(t, officeRouterOptions(false)), newOfficeRunner(t, officeRouterOptions(true))}
			for seed := range uint64(seeds) {
				query := randomOfficeOperation(seed, "conditions")
				for bits := range 8 {
					variables := officeVariables(bits)
					var data []string
					for _, r := range runners {
						r.transport.failing = failing
						p, err := r.plan(query, variables)
						require.NoError(t, err, "%s\n%s", query, variables)
						response, _, err := r.run(t.Context(), p, variables)
						require.NoError(t, err, "%s\n%s", query, variables)
						data = append(data, sortedJSON(t, astjson.MustParse(response).Get("data").String()))
					}
					require.Equal(t, data[0], data[1], "%s\n%s", query, variables)
				}
			}
		})
	}
}

// TestRandomOperationsMatchOneServer compares every way to plan and to execute with the plain one,
// and the plain one with the answer of a single server.
func TestRandomOperationsMatchOneServer(t *testing.T) {
	t.Parallel()
	const seeds = 40
	for _, conditional := range []bool{false, true} {
		for _, kind := range []string{"plain", "conditions", "defers", "conditions and defers"} {
			t.Run(fmt.Sprintf("conditional planning %t, %s", conditional, kind), func(t *testing.T) {
				t.Parallel()
				plain := newOfficeRunner(t, officeOptions{conditional: conditional})
				var runners []*officeRunner
				for _, opts := range []officeOptions{
					{reuse: true},
					{reuse: true, multi: true},
					{reuse: true, schedule: true},
					{reuse: true, multi: true, schedule: true},
					{reuse: true, multi: true, schedule: true, intern: true},
				} {
					opts.conditional = conditional
					runners = append(runners, newOfficeRunner(t, opts))
				}
				for seed := range uint64(seeds) {
					query := randomOfficeOperation(seed, kind)
					plans := make([]officePlan, len(runners)+1)
					for bits := range 8 {
						if kind == "plain" && bits != 0 {
							break
						}
						variables := officeVariables(bits)
						if bits == 0 || !conditional {
							var err error
							plans[0], err = plain.plan(query, variables)
							require.NoError(t, err, query)
							for i, runner := range runners {
								repeats := 1
								if runner.opts.intern {
									repeats = 3 // The first occurrence of a tree is only recorded, the second is published.
								}
								for range repeats {
									plans[i+1], err = runner.plan(query, variables)
									require.NoError(t, err, query)
								}
							}
						}
						one, err := officeServer.execute(query, variables, false, nil)
						require.NoError(t, err)
						want, wantParts, err := plain.run(t.Context(), plans[0], variables)
						require.NoError(t, err, query)
						require.Equal(t, sortedJSON(t, one), sortedJSON(t, want), "%s\n%s", query, variables)
						for i, runner := range runners {
							got, gotParts, err := runner.run(t.Context(), plans[i+1], variables)
							require.NoError(t, err, "%+v\n%s", runner.opts, query)
							require.Equal(t, wantParts, gotParts, "%+v\n%s\n%s", runner.opts, query, variables)
							if wantParts > 0 {
								got, want = sortedJSON(t, got), sortedJSON(t, want)
							}
							require.Equal(t, want, got, "%+v\n%s\n%s", runner.opts, query, variables)
						}
					}
				}
				// A fetch with a condition doesn't reuse entities, and here conditional planning has hardly any other.
				if !conditional || !strings.Contains(kind, "conditions") {
					require.Less(t, runners[0].transport.requests, plain.transport.requests)
				}
			})
		}
	}
}
