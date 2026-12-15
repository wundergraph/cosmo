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
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astnormalization"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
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
	type Query { staff: [Employee] boss: Employee }
	type Employee { id: ID! title: String name: String note(n: Int): String badge: String manager: Employee peers: [Employee] lead: Employee pet: Animal pets: [Animal] }
	interface Animal { name: String }
	type Dog implements Animal { name: String bark: String }
	type Cat implements Animal { name: String lives: Int }`

type officeOptions struct {
	conditional, reuse, multi, schedule bool
	// intern shares templates and response trees between the plans of a runner and does not compact them.
	intern bool
}

func officePlanConfig(t *testing.T, transport http.RoundTripper, opts officeOptions) plan.Configuration {
	t.Helper()
	source := func(host, schema string, metadata *plan.DataSourceMetadata) plan.DataSource {
		sdl, err := NewSchemaConfiguration(schema, &FederationConfiguration{Enabled: true, ServiceSDL: schema})
		require.NoError(t, err)
		config, err := NewConfiguration(ConfigurationInput{SchemaConfiguration: sdl, Fetch: &FetchConfiguration{URL: "http://" + host}})
		require.NoError(t, err)
		metadata.Keys = plan.FederationFieldConfigurations{{TypeName: "Employee", SelectionSet: "id"}}
		ds, err := plan.NewDataSourceConfiguration(host, &Factory[Configuration]{httpClient: &http.Client{Transport: transport}}, metadata, config)
		require.NoError(t, err)
		return ds
	}
	return plan.Configuration{
		EnableConditionalPlanning:    opts.conditional,
		EnableEntityReuse:            opts.reuse,
		EnableMultiFetch:             opts.multi,
		DisableResolveFieldPositions: true,
		Fields: plan.FieldConfigurations{{
			TypeName: "Employee", FieldName: "note",
			Arguments: plan.ArgumentsConfigurations{{Name: "n", SourceType: plan.FieldArgumentSource}},
		}},
		DataSources: []plan.DataSource{
			source("directory", `type Query { staff: [Employee] boss: Employee } type Employee @key(fields: "id") { id: ID! title: String }`, &plan.DataSourceMetadata{
				RootNodes: []plan.TypeField{{TypeName: "Query", FieldNames: []string{"staff", "boss"}}, {TypeName: "Employee", FieldNames: []string{"id", "title"}}},
			}),
			source("people", `type Employee @key(fields: "id") { id: ID! title: String @external name: String note(n: Int): String badge: String @requires(fields: "title") manager: Employee pet: Animal pets: [Animal] }
				interface Animal { name: String } type Dog implements Animal { name: String bark: String } type Cat implements Animal { name: String lives: Int }`, &plan.DataSourceMetadata{
				RootNodes: []plan.TypeField{{TypeName: "Employee", FieldNames: []string{"id", "name", "note", "badge", "manager", "pet", "pets"}, ExternalFieldNames: []string{"title"}}},
				ChildNodes: []plan.TypeField{
					{TypeName: "Animal", FieldNames: []string{"name"}},
					{TypeName: "Dog", FieldNames: []string{"name", "bark"}},
					{TypeName: "Cat", FieldNames: []string{"name", "lives"}},
				},
				FederationMetaData: plan.FederationMetaData{Requires: plan.FederationFieldConfigurations{{TypeName: "Employee", FieldName: "badge", SelectionSet: "title"}}},
			}),
			source("teams", `type Employee @key(fields: "id") { id: ID! peers: [Employee] lead: Employee }`, &plan.DataSourceMetadata{
				RootNodes: []plan.TypeField{{TypeName: "Employee", FieldNames: []string{"id", "peers", "lead"}}},
			}),
		},
	}
}

type officeObject map[string]any

// officeValue resolves one field. Everything depends only on the parent, so answers never change between requests.
func officeValue(parent officeObject, field string, args map[string]string) any {
	employee := func(id int) any {
		return officeObject{"__typename": "Employee", "id": fmt.Sprint(id)}
	}
	if parent == nil {
		if field == "staff" {
			return []any{employee(1), employee(2), nil, employee(3), employee(1)}
		}
		return employee(2)
	}
	if v, ok := parent[field]; ok && field != "title" {
		return v
	}
	if parent["__typename"] != "Employee" {
		return nil
	}
	id := int(parent["id"].(string)[0] - '0')
	animal := func(i int) any {
		if i%2 == 0 {
			return officeObject{"__typename": "Dog", "name": fmt.Sprintf("Dog \"%d\"", i), "bark": "wuff"}
		}
		return officeObject{"__typename": "Cat", "name": fmt.Sprintf("Cat %d", i), "lives": i}
	}
	switch field {
	case "title":
		if id == 3 {
			return nil
		}
		return fmt.Sprintf("title %d", id)
	case "badge":
		if title, sent := parent["title"]; sent && title != officeValue(officeObject{"__typename": "Employee", "id": parent["id"]}, "title", nil) {
			return "wrong title"
		}
		return fmt.Sprintf("badge %d", id)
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
	doc       *ast.Document
	variables *astjson.Value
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
				name, typeName := e.doc.InlineFragmentTypeConditionNameString(selection.Ref), parent["__typename"]
				if name != typeName && (name != "Animal" || typeName == "Employee") {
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
			value = "Query"
		default:
			value = officeValue(parent, name, args)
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

func executeOffice(query, variables string) (string, error) {
	doc, report := astparser.ParseGraphqlDocumentString(query)
	if report.HasErrors() {
		return "", &report
	}
	e := &officeExecution{doc: &doc, variables: astjson.MustParse(variables)}
	var out bytes.Buffer
	out.WriteString(`{"data":`)
	e.object(&out, []int{doc.OperationDefinitions[0].SelectionSet}, nil)
	out.WriteByte('}')
	return out.String(), nil
}

type officeTransport struct{ requests atomic.Int64 }

func (o *officeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	o.requests.Add(1)
	body, err := io.ReadAll(req.Body)
	if err = errors.Join(err, req.Body.Close()); err != nil {
		return nil, err
	}
	request := astjson.MustParseBytes(body)
	variables := "{}"
	if v := request.Get("variables"); v != nil {
		variables = v.String()
	}
	response, err := executeOffice(string(request.GetStringBytes("query")), variables)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, body)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(response)), Request: req}, nil
}

// officeOperation writes random operations. A response key always stands for the same field and arguments.
type officeOperation struct {
	*rand.Rand

	out        strings.Builder
	directives bool
	deferred   bool
	defers     int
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

func (o *officeOperation) employeeSelection(depth int) {
	kind := o.IntN(14)
	if depth == 0 {
		kind = o.IntN(7)
	}
	switch kind {
	case 0, 1, 2, 3, 4:
		o.out.WriteString([]string{" id", " name", " title", " label: name", " badge"}[kind])
		o.condition()
	case 5:
		o.out.WriteString([]string{" one: note(n: 1)", " many: note(n: $n)", " other: note(n: $n)"}[o.IntN(3)])
		o.condition()
	case 6:
		o.out.WriteString([]string{" pet", " pets"}[o.IntN(2)])
		o.condition()
		o.out.WriteString(" {" + []string{" name", " __typename name", ""}[o.IntN(3)] + " ... on Dog")
		o.condition()
		o.out.WriteString(" { bark" + []string{"", " name"}[o.IntN(2)])
		o.condition()
		o.out.WriteString(" } ... on Cat { lives } }")
	case 7, 8, 9, 10:
		o.out.WriteString([]string{" manager", " peers", " lead", " superior: manager"}[kind-7])
		o.condition()
		o.employee(depth - 1)
	default:
		o.out.WriteString([]string{" ...", " ... on Employee"}[o.IntN(2)])
		if o.deferred && o.IntN(2) == 0 {
			o.defers++
			o.out.WriteString([]string{" @defer", " @defer(if: $z)", " @defer(if: $x)"}[o.IntN(3)])
		}
		o.condition()
		o.employee(depth - 1)
	}
}

func randomOfficeOperation(seed uint64, directives, deferred bool) string {
	o := &officeOperation{Rand: rand.New(rand.NewPCG(seed, 7)), directives: directives, deferred: deferred}
	o.out.WriteString("query Office($x: Boolean!, $y: Boolean!, $z: Boolean!, $n: Int) {")
	if o.IntN(3) != 0 {
		o.out.WriteString(" staff")
		o.condition()
		o.employee(3)
	}
	o.out.WriteString(" boss")
	o.condition()
	o.employee(3)
	o.out.WriteString(" }")
	return o.out.String()
}

type officeRunner struct {
	opts       officeOptions
	config     plan.Configuration
	definition ast.Document
	resolver   *resolve.Resolver
	transport  *officeTransport
	processors []postprocess.ProcessorOption
}

func newOfficeRunner(t *testing.T, opts officeOptions) *officeRunner {
	t.Helper()
	transport := &officeTransport{}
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
		processors: processors,
		opts:       opts, config: officePlanConfig(t, transport, opts), transport: transport,
		definition: unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(officeSupergraph),
		resolver:   resolve.New(t.Context(), resolve.ResolverOptions{MaxConcurrency: 4, EnableEntityReuse: opts.reuse}),
	}
}

// officeFrames puts incremental parts into the initial response.
type officeFrames struct {
	bytes.Buffer

	data    *astjson.Value
	pending map[string][]string
	parts   int
	err     error
}

func (f *officeFrames) Complete() {}

func (f *officeFrames) Flush(bool) error {
	frame, err := astjson.ParseBytes(bytes.Clone(f.Bytes()))
	f.Reset()
	if err != nil {
		return err
	}
	f.parts++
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

type officePlan struct {
	planned   plan.Plan
	variables string // the arguments that normalization extracted
}

func (r *officeRunner) plan(query, variables string) (p officePlan, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("panic: %v", recovered)
		}
	}()
	operation := unsafeparser.ParseGraphqlDocumentString(query)
	operation.Input.Variables = []byte(variables)
	options := []astnormalization.Option{
		astnormalization.WithInlineFragmentSpreads(), astnormalization.WithRemoveFragmentDefinitions(),
		astnormalization.WithExtractVariables(), astnormalization.WithRemoveUnusedVariables(),
	}
	if r.opts.conditional {
		options = append(options, astnormalization.WithPreserveConditionals())
	} else {
		options = append(options, astnormalization.WithEnableDefer())
	}
	var report operationreport.Report
	astnormalization.NewWithOpts(options...).NormalizeOperation(&operation, &r.definition, &report)
	if report.HasErrors() {
		return p, &report
	}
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
	return planned.(*plan.SynchronousResponsePlan).Response
}

// run returns the response and in how many parts it came, 0 for an ordinary one.
func (r *officeRunner) run(ctx context.Context, p officePlan, variables string) (response string, parts int, err error) {
	resolveCtx := resolve.NewContext(ctx)
	resolveCtx.Variables = astjson.MustParse(variables)
	if p.variables != "" {
		// The request wins, because a cached plan also carries the variables of the request that it was made for.
		resolveCtx.Variables, _, err = astjson.MergeValues(nil, astjson.MustParse(p.variables), resolveCtx.Variables)
		if err != nil {
			return "", 0, err
		}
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

// TestRandomOperationsMatchOneServer compares every way to plan and to execute with the plain one,
// and the plain one with the answer of a single server.
func TestRandomOperationsMatchOneServer(t *testing.T) {
	t.Parallel()
	const seeds = 40
	for _, conditional := range []bool{false, true} {
		for _, kind := range []string{"plain", "conditions", "defer"} {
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
				compared := 0
				for seed := range uint64(seeds) {
					query := randomOfficeOperation(seed, kind != "plain", kind == "defer")
					plans := make([]officePlan, len(runners)+1)
					for bits := range 8 {
						if kind == "plain" && bits != 0 {
							break
						}
						variables := fmt.Sprintf(`{"x":%t,"y":%t,"z":%t,"n":%d}`, bits&1 != 0, bits&2 != 0, bits&4 != 0, bits%3)
						if bits == 0 || !conditional {
							var err error
							// Conditional planning does not support all of these operations.
							if plans[0], err = plain.plan(query, variables); err != nil {
								require.True(t, conditional, "%s\n%s", err, query)
								break
							}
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
						one, err := executeOffice(query, variables)
						require.NoError(t, err)
						want, wantParts, err := plain.run(t.Context(), plans[0], variables)
						require.NoError(t, err, query)
						if one, want := sortedJSON(t, one), sortedJSON(t, want); one != want {
							// Fields that several parts share can get lost, and so can fields that
							// conditional planning repeats for @requires.
							require.True(t, conditional || kind == "defer", "%s\n%s\n%s\n%s", query, variables, one, want)
							continue
						}
						compared++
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
				require.Less(t, seeds/2, compared)
				require.Less(t, runners[0].transport.requests.Load(), plain.transport.requests.Load())
			})
		}
	}
}
