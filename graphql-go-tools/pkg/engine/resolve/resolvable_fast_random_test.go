package resolve

import (
	"bytes"
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

// randomPlan builds plans together with data that mostly fits, so that single pass and regular walk
// can be compared for conditions, guards, ordered occurrences, type conditions and null propagation.
type randomPlan struct {
	*rand.Rand

	conditions int
}

func (g *randomPlan) condition() ConditionID {
	if g.IntN(3) != 0 {
		return ConditionAlwaysTrue
	}
	return ConditionID(g.IntN(g.conditions))
}

func (g *randomPlan) typeNames() [][]byte {
	switch g.IntN(6) {
	case 0:
		return [][]byte{[]byte("A")}
	case 1:
		return [][]byte{[]byte("B"), []byte("A")}
	default:
		return nil
	}
}

func (g *randomPlan) object(depth int) (*Object, string) {
	obj := &Object{TypeName: "I", SourceName: "s", Nullable: g.IntN(2) == 0, PossibleTypes: map[string]struct{}{"A": {}, "B": {}}}
	data := []string{`"__typename":"` + []string{"A", "A", "A", "B", "B", "C"}[min(g.IntN(40), 5)%6] + `"`}
	if g.IntN(4) == 0 {
		obj.PossibleTypes = nil
		if g.IntN(2) == 0 {
			data = nil
		}
	}
	for i := range 1 + g.IntN(4) {
		name := fmt.Sprintf("f%d", i)
		node, value := g.node(depth, []string{name})
		field := &Field{Name: []byte("r_" + name), Value: node, ConditionID: g.condition(), OnTypeNames: g.typeNames()}
		if g.IntN(8) == 0 {
			field.SelectionGuards = []SelectionGuard{{ConditionID: g.condition()}, {ConditionID: ConditionID(g.IntN(g.conditions))}}
			if g.IntN(4) == 0 {
				field.SelectionGuards[0].ParentTypeConditions = []ParentOnTypeNames{{Depth: 0, Names: [][]byte{[]byte("B")}}}
			}
		}
		if g.IntN(30) == 0 {
			field.ParentOnTypeNames = [][]ParentOnTypeNames{{{Depth: 0, Names: [][]byte{[]byte("A")}}}}
		}
		if g.IntN(10) == 0 {
			field.Defer = &DeferField{DeferID: 1}
		}
		obj.Fields = append(obj.Fields, field)
		if value != "" {
			data = append(data, `"`+name+`":`+value)
		}
	}
	if g.IntN(15) == 0 {
		for range obj.Fields {
			i := g.IntN(len(obj.Fields))
			obj.FieldOrder = append(obj.FieldOrder, FieldOccurrence{FieldIndex: i, ConditionID: g.condition(), OnTypeNames: g.typeNames()})
		}
	}
	return obj, "{" + strings.Join(data, ",") + "}"
}

func (g *randomPlan) node(depth int, path []string) (Node, string) {
	nullable := g.IntN(3) != 0
	bad := g.IntN(60)
	kind := g.IntN(9)
	if depth == 0 {
		kind %= 6
	}
	var node Node
	var value string
	switch kind {
	case 0:
		node, value = &String{Path: path, Nullable: nullable}, []string{`"text"`, `"q\"\n\u00e9"`, `""`}[g.IntN(3)]
	case 1:
		node, value = &Integer{Path: path, Nullable: nullable}, "42"
	case 2:
		node, value = &Float{Path: path, Nullable: nullable}, "3.0"
	case 3:
		node, value = &Boolean{Path: path, Nullable: nullable}, "true"
	case 4:
		node = &Enum{Path: path, Nullable: nullable, TypeName: "Color", Values: []string{"RED", "BLUE", "HIDDEN"}, InaccessibleValues: []string{"HIDDEN"}}
		value = []string{`"RED"`, `"BLUE"`, `"HIDDEN"`}[min(g.IntN(30), 2)]
	case 5:
		node, value = &Scalar{Path: path, Nullable: nullable}, `{"any":[1,null]}`
	case 6, 7:
		var obj *Object
		obj, value = g.object(depth - 1)
		obj.Path, obj.Nullable = path, nullable
		node = obj
	case 8:
		item, first := g.node(depth-1, nil)
		values := []string{first, first, "null"}[:g.IntN(3)]
		if g.IntN(10) == 0 {
			values = append(values, "null")
		}
		for i := range values {
			if values[i] == "" {
				values[i] = "null"
			}
		}
		node, value = &Array{Path: path, Nullable: nullable, Item: item}, "["+strings.Join(values, ",")+"]"
	}
	switch bad {
	case 0:
		return node, `7`
	case 1:
		return node, `null`
	case 2:
		return node, ``
	}
	return node, value
}

func TestSinglePassMatchesRegularWalkOnRandomPlans(t *testing.T) {
	builder := NewConditionBuilder(64)
	for _, name := range []string{"a", "b", "c", "d"} {
		builder.And(builder.Var(name, false), builder.Var("a", true))
	}
	table, err := builder.Build()
	require.NoError(t, err)
	fast, slow := 0, 0
	for seed := range uint64(4000) {
		g := &randomPlan{Rand: rand.New(rand.NewPCG(seed, 1)), conditions: len(table.Nodes)}
		root, data := g.object(3)
		root.Nullable = false
		frozen, err := FreezeObject(root, FreezeOptions{})
		require.NoError(t, err)
		mask, err := EvaluateConditions(table, NewVariablesView(astjson.MustParse(fmt.Sprintf(`{"a":%v,"b":%v,"c":%v,"d":%v}`, g.IntN(2) == 0, g.IntN(2) == 0, g.IntN(2) == 0, g.IntN(2) == 0)), nil))
		require.NoError(t, err)

		newResponse := func() *Resolvable {
			ctx := NewContext(t.Context())
			ctx.Conditions, ctx.ConditionsEvaluated = mask, true
			r := NewResolvable(nil, ResolvableOptions{})
			require.NoError(t, r.Init(ctx, []byte(data), ast.OperationTypeQuery))
			return r
		}
		regular, single := newResponse(), newResponse()
		var want, got bytes.Buffer
		wantErr := regular.ResolveFrozen(t.Context(), frozen, nil, struct{ io.Writer }{&want})
		single.frozen = frozen
		if single.appendFastResponse(nil, frozen) != nil {
			fast++
		} else {
			slow++
		}
		require.Equal(t, wantErr, single.ResolveFrozen(t.Context(), frozen, nil, &got))
		require.Equal(t, want.String(), got.String(), "seed %d data %s", seed, data)
		require.Equal(t, regular.data.String(), single.data.String())

		// The same plan as the representation of an entity, with the conditions from the context.
		render := func(out *bytes.Buffer, w io.Writer) error {
			renderer := NewGraphQLVariableResolveRenderer(root)
			return renderer.RenderVariable(WithConditionsContext(t.Context(), mask), astjson.MustParse(data), w)
		}
		want.Reset()
		got.Reset()
		wantErr = render(&want, struct{ io.Writer }{&want})
		gotErr := render(&got, &got)
		require.Equal(t, wantErr, gotErr)
		require.Equal(t, want.String(), got.String(), "seed %d data %s", seed, data)
	}
	require.Equal(t, []bool{true, true}, []bool{fast > 500, slow > 500}, "fast %d, slow %d", fast, slow)
}
