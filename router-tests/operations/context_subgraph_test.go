package integration

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
)

// contextResolver resolves one field. parent is the resolved parent object, args holds the
// argument values after variable substitution, decoded as JSON values (string, float64, bool, nil, []any, map[string]any).
type contextResolver func(parent map[string]any, args map[string]any) (any, error)

// contextOmitted is a resolver result that leaves the field out of the response without an error.
// It models an upstream result that lacks a selected field.
var contextOmitted = &struct{ omitted bool }{omitted: true}

type contextSubgraphRequest struct {
	Query         string
	OperationName string
	Variables     map[string]json.RawMessage // raw JSON of each variable exactly as received
	VariableTypes map[string]string          // printed type of each variable definition, for example "[String]" or "AddressInput!"
}

// contextSubgraph is a schema-less GraphQL executor: it walks the incoming operation and
// resolves fields through resolvers keyed by "<Type>.<field>", so tests do not depend on
// the aliases or field order the router planner produces.
type contextSubgraph struct {
	resolvers map[string]contextResolver

	mu       sync.Mutex
	requests []contextSubgraphRequest
}

func newContextSubgraph(resolvers map[string]contextResolver) *contextSubgraph {
	return &contextSubgraph{resolvers: resolvers}
}

// Middleware replaces the handler; it fits testenv.SubgraphConfig.Middleware.
func (s *contextSubgraph) Middleware(_ http.Handler) http.Handler {
	return http.HandlerFunc(s.serve)
}

// Requests returns a copy of the recorded requests in arrival order.
func (s *contextSubgraph) Requests() []contextSubgraphRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]contextSubgraphRequest(nil), s.requests...)
}

func (s *contextSubgraph) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeContextJSON(w, http.StatusBadRequest, contextErrorBody(err.Error()))
		return
	}
	var in struct {
		Query         string                     `json:"query"`
		OperationName string                     `json:"operationName"`
		Variables     map[string]json.RawMessage `json:"variables"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		writeContextJSON(w, http.StatusBadRequest, contextErrorBody(err.Error()))
		return
	}
	doc, report := astparser.ParseGraphqlDocumentString(in.Query)
	if report.HasErrors() {
		s.record(in.Query, in.OperationName, in.Variables, nil)
		writeContextJSON(w, http.StatusBadRequest, contextErrorBody(report.Error()))
		return
	}
	op, ok := findContextOperation(&doc, in.OperationName)
	if !ok {
		s.record(in.Query, in.OperationName, in.Variables, nil)
		writeContextJSON(w, http.StatusBadRequest, contextErrorBody("operation not found"))
		return
	}

	types := map[string]string{}
	for _, ref := range doc.OperationDefinitions[op].VariableDefinitions.Refs {
		var buf bytes.Buffer
		_ = doc.PrintType(doc.VariableDefinitionType(ref), &buf)
		types[doc.VariableDefinitionNameString(ref)] = buf.String()
	}
	s.record(in.Query, in.OperationName, in.Variables, types)

	vars := map[string]any{}
	for name, raw := range in.Variables {
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			writeContextJSON(w, http.StatusBadRequest, contextErrorBody(err.Error()))
			return
		}
		vars[name] = v
	}

	rootType := "Query"
	if doc.OperationDefinitions[op].OperationType == ast.OperationTypeMutation {
		rootType = "Mutation"
	}
	ex := &contextExecution{s: s, doc: &doc, vars: vars}
	data := ex.selectionSet(doc.OperationDefinitions[op].SelectionSet, map[string]any{"__typename": rootType}, nil)

	resp := map[string]any{"data": data}
	if len(ex.errors) > 0 {
		resp["errors"] = ex.errors
	}
	out, _ := json.Marshal(resp)
	writeContextJSON(w, http.StatusOK, out)
}

func (s *contextSubgraph) record(query, opName string, vars map[string]json.RawMessage, types map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, contextSubgraphRequest{Query: query, OperationName: opName, Variables: vars, VariableTypes: types})
}

func writeContextJSON(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func contextErrorBody(msg string) []byte {
	b, _ := json.Marshal(map[string]any{"errors": []map[string]any{{"message": msg}}})
	return b
}

func findContextOperation(doc *ast.Document, name string) (int, bool) {
	var found []int
	for _, node := range doc.RootNodes {
		if node.Kind != ast.NodeKindOperationDefinition {
			continue
		}
		if name == "" || doc.OperationDefinitionNameString(node.Ref) == name {
			found = append(found, node.Ref)
		}
	}
	if len(found) != 1 {
		return 0, false
	}
	return found[0], true
}

type contextExecution struct {
	s      *contextSubgraph
	doc    *ast.Document
	vars   map[string]any
	errors []map[string]any
}

func (e *contextExecution) selectionSet(set int, parent map[string]any, path []any) map[string]any {
	out := map[string]any{}
	e.collect(set, parent, path, out)
	return out
}

func (e *contextExecution) collect(set int, parent map[string]any, path []any, out map[string]any) {
	typeName, _ := parent["__typename"].(string)
	for _, selRef := range e.doc.SelectionSets[set].SelectionRefs {
		sel := e.doc.Selections[selRef]
		switch sel.Kind {
		case ast.SelectionKindField:
			key := e.doc.FieldAliasOrNameString(sel.Ref)
			value := e.field(sel.Ref, parent, append(path[:len(path):len(path)], key))
			if value == contextOmitted {
				continue
			}
			out[key] = value
		case ast.SelectionKindInlineFragment:
			cond := ""
			if e.doc.InlineFragmentHasTypeCondition(sel.Ref) {
				cond = e.doc.InlineFragmentTypeConditionNameString(sel.Ref)
			}
			if cond == "" || cond == typeName {
				if ss, ok := e.doc.InlineFragmentSelectionSet(sel.Ref); ok {
					e.collect(ss, parent, path, out)
				}
			}
		case ast.SelectionKindFragmentSpread:
			def, ok := e.doc.FragmentDefinitionRef(e.doc.FragmentSpreadNameBytes(sel.Ref))
			if ok && e.doc.FragmentDefinitionTypeNameString(def) == typeName {
				e.collect(e.doc.FragmentDefinitions[def].SelectionSet, parent, path, out)
			}
		}
	}
}

func (e *contextExecution) field(ref int, parent map[string]any, path []any) any {
	name := e.doc.FieldNameString(ref)
	var value any
	switch {
	case name == "__typename":
		value = parent["__typename"]
	default:
		typeName, _ := parent["__typename"].(string)
		resolve, ok := e.s.resolvers[typeName+"."+name]
		if !ok {
			value = parent[name]
			break
		}
		args := map[string]any{}
		for _, argRef := range e.doc.FieldArguments(ref) {
			if v, ok := e.value(e.doc.ArgumentValue(argRef)); ok {
				args[e.doc.ArgumentNameString(argRef)] = v
			}
		}
		var err error
		if value, err = resolve(parent, args); err != nil {
			e.errors = append(e.errors, map[string]any{"message": err.Error(), "path": path})
			return nil
		}
	}
	if set, ok := e.doc.FieldSelectionSet(ref); ok {
		return e.complete(value, set, path)
	}
	return value
}

func (e *contextExecution) complete(value any, set int, path []any) any {
	switch v := value.(type) {
	case map[string]any:
		return e.selectionSet(set, v, path)
	case []any:
		items := make([]any, len(v))
		for i, item := range v {
			items[i] = e.complete(item, set, append(path[:len(path):len(path)], i))
		}
		return items
	}
	return value
}

// value converts an AST value to a JSON-like value; ok is false for a variable that was not provided.
func (e *contextExecution) value(v ast.Value) (any, bool) {
	switch v.Kind {
	case ast.ValueKindVariable:
		val, ok := e.vars[e.doc.VariableValueNameString(v.Ref)]
		return val, ok
	case ast.ValueKindString, ast.ValueKindEnum:
		return e.doc.ValueContentString(v), true
	case ast.ValueKindInteger, ast.ValueKindFloat:
		f, _ := strconv.ParseFloat(e.doc.ValueContentString(v), 64)
		return f, true
	case ast.ValueKindBoolean:
		return e.doc.BooleanValues[v.Ref], true
	case ast.ValueKindList:
		list := []any{}
		for _, ref := range e.doc.ListValues[v.Ref].Refs {
			item, _ := e.value(e.doc.Value(ref))
			list = append(list, item)
		}
		return list, true
	case ast.ValueKindObject:
		obj := map[string]any{}
		for _, ref := range e.doc.ObjectValues[v.Ref].Refs {
			if item, ok := e.value(e.doc.ObjectFieldValue(ref)); ok {
				obj[e.doc.ObjectFieldNameString(ref)] = item
			}
		}
		return obj, true
	}
	return nil, true
}

func TestContextSubgraphExecutor(t *testing.T) {
	t.Parallel()

	s := newContextSubgraph(map[string]contextResolver{
		"Query._entities": func(_ map[string]any, args map[string]any) (any, error) {
			var out []any
			for _, rep := range args["representations"].([]any) {
				id := rep.(map[string]any)["id"]
				if id == nil {
					out = append(out, nil)
					continue
				}
				out = append(out, map[string]any{"__typename": "User", "id": id, "name": "user-" + id.(string)})
			}
			return out, nil
		},
		"User.tags": func(parent map[string]any, args map[string]any) (any, error) {
			return args["filter"], nil
		},
		"User.boom": func(map[string]any, map[string]any) (any, error) {
			return nil, io.ErrUnexpectedEOF
		},
	})
	srv := httptest.NewServer(s.Middleware(nil))
	defer srv.Close()

	query := `query Q($reps: [_Any!]!, $f: [String]) {
		_entities(representations: $reps) {
			__typename
			... on User { n: name tags(filter: $f) boom }
			... on Other { ignored }
		}
	}`
	vars := `{"reps":[{"__typename":"User","id":"1"},{"id":null}],"f":["a",null]}`
	reqBody, err := json.Marshal(map[string]any{"query": query, "operationName": "Q", "variables": json.RawMessage(vars)})
	require.NoError(t, err)

	resp, err := http.Post(srv.URL, "application/json", bytes.NewReader(reqBody))
	require.NoError(t, err)
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	require.Equal(t, "application/json", resp.Header.Get("Content-Type"))
	require.JSONEq(t, `{
		"data": {"_entities": [{"__typename": "User", "n": "user-1", "tags": ["a", null], "boom": null}, null]},
		"errors": [{"message": "unexpected EOF", "path": ["_entities", 0, "boom"]}]
	}`, string(got))

	reqs := s.Requests()
	require.Len(t, reqs, 1)
	require.Equal(t, "Q", reqs[0].OperationName)
	require.Equal(t, map[string]string{"reps": "[_Any!]!", "f": "[String]"}, reqs[0].VariableTypes)
	require.JSONEq(t, `["a",null]`, string(reqs[0].Variables["f"]))
}
