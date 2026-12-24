package resolve

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
)

func TestConditionBuilderSimplificationAndTruthTables(t *testing.T) {
	b := NewConditionBuilder(0)

	a := b.Var("a", false)
	notA := b.Var("a", true)
	bv := b.Var("b", false)
	notB := b.Var("b", true)
	c := b.Var("c", false)

	// Constants & idempotence & complement
	require.Equal(t, ConditionAlwaysFalse, b.And(a, notA))
	require.Equal(t, ConditionAlwaysTrue, b.Or(a, notA))
	require.Equal(t, a, b.And(a, a))
	require.Equal(t, a, b.Or(a, a))
	require.Equal(t, a, b.And(ConditionAlwaysTrue, a))
	require.Equal(t, ConditionAlwaysFalse, b.And(ConditionAlwaysFalse, a))
	require.Equal(t, ConditionAlwaysTrue, b.Or(ConditionAlwaysTrue, a))
	require.Equal(t, a, b.Or(ConditionAlwaysFalse, a))

	// Hash-consing symmetry
	ab1 := b.And(a, bv)
	ab2 := b.And(bv, a)
	require.Equal(t, ab1, ab2)

	expr := b.Or(ab1, b.And(notB, c))
	negExpr := b.Not(expr)

	table, err := b.Build()
	require.NoError(t, err)
	require.NotNil(t, table)
	require.NoError(t, table.ValidateFrozen(negExpr))

	// SyntacticallyImplies checks
	require.True(t, table.SyntacticallyImplies(expr, ConditionAlwaysTrue))
	require.True(t, table.SyntacticallyImplies(ConditionAlwaysFalse, expr))
	require.True(t, table.SyntacticallyImplies(ab1, expr))
	require.True(t, table.SyntacticallyImplies(ab1, a))
	require.True(t, table.SyntacticallyImplies(ab1, bv))
	require.False(t, table.SyntacticallyImplies(a, ab1))

	// Exhaustive 2^3 truth table
	for mask := range 8 {
		av := (mask & 1) != 0
		bval := (mask & 2) != 0
		cv := (mask & 4) != 0
		varsJSON := fmt.Sprintf(`{"a":%t,"b":%t,"c":%t}`, av, bval, cv)
		v := astjson.MustParse(varsJSON)
		cm, err := EvaluateConditions(table, NewVariablesView(v, nil))
		require.NoError(t, err)

		expected := (av && bval) || (!bval && cv)
		require.Equal(t, expected, cm.IsTrue(expr))
		require.Equal(t, !expected, cm.IsTrue(negExpr))
		require.True(t, cm.IsTrue(ConditionAlwaysTrue))
		require.False(t, cm.IsTrue(ConditionAlwaysFalse))
	}

	// RemapVariables lookup
	vRemap := astjson.MustParse(`{"origA":true,"origB":false,"origC":true}`)
	cmRemap, err := EvaluateConditions(table, NewVariablesView(vRemap, map[string]string{
		"a": "origA",
		"b": "origB",
		"c": "origC",
	}))
	require.NoError(t, err)
	require.True(t, cmRemap.IsTrue(expr))
}

func TestConditionBuilderAddsAnAlternativeToTheTableThatItBuilt(t *testing.T) {
	b := NewConditionBuilder(0)
	x, y := b.Var("x", false), b.Var("y", false)
	table, err := b.Build()
	require.NoError(t, err)

	both, ok := b.OrInTable(table, x, y)
	require.True(t, ok)
	again, ok := b.OrInTable(table, y, x)
	require.True(t, ok)
	require.Equal(t, both, again)
	require.NoError(t, table.ValidateFrozen(both))

	for variables, expected := range map[string]bool{
		`{"x":false,"y":false}`: false,
		`{"x":true,"y":false}`:  true,
		`{"x":false,"y":true}`:  true,
		`{"x":true,"y":true}`:   true,
	} {
		mask, err := EvaluateConditions(table, NewVariablesView(astjson.MustParse(variables), nil))
		require.NoError(t, err)
		require.Equal(t, expected, mask.IsTrue(both), variables)
	}
}

func TestConditionMaskWordBoundaries(t *testing.T) {
	b := NewConditionBuilder(512)
	ids := make([]ConditionID, 135)
	for i := range ids {
		name := fmt.Sprintf("v%d", i)
		ids[i] = b.Var(name, i%2 == 1)
	}
	table, err := b.Build()
	require.NoError(t, err)
	require.NoError(t, table.ValidateFrozen(ids[len(ids)-1]))

	var sb strings.Builder
	sb.WriteByte('{')
	for i := range ids {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `"v%d":%t`, i, i%3 == 0)
	}
	sb.WriteByte('}')

	cm, err := EvaluateConditions(table, NewVariablesView(astjson.MustParse(sb.String()), nil))
	require.NoError(t, err)

	// Explicitly assert across 0, 1, 2, 62, 63, 64, 65, 127, 128, 129
	boundaryIndices := []int{0, 1, 2, 60, 61, 62, 63, 64, 65, 125, 126, 127, 128, 129, 134}
	for _, idx := range boundaryIndices {
		id := ids[idx]
		raw := idx%3 == 0
		expected := raw
		if idx%2 == 1 {
			expected = !raw
		}
		got, err := cm.EvalChecked(id)
		require.NoError(t, err)
		require.Equal(t, expected, got, "boundary index %d (ConditionID=%d)", idx, id)
		require.Equal(t, expected, cm.IsTrue(id), "boundary index %d (ConditionID=%d)", idx, id)
	}
}

func TestConditionEvaluationFailClosedAndDeferOmitDefault(t *testing.T) {
	t.Run("skip/include fail closed on omitted, null, and non-boolean", func(t *testing.T) {
		b := NewConditionBuilder(0)
		_ = b.Var("flag", true) // @skip(if: $flag)
		table, err := b.Build()
		require.NoError(t, err)

		for _, tc := range []struct {
			name string
			vars string
		}{
			{"omitted", `{}`},
			{"explicit null", `{"flag":null}`},
			{"string", `{"flag":"true"}`},
			{"number", `{"flag":1}`},
			{"object", `{"flag":{}}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := EvaluateConditions(table, NewVariablesView(astjson.MustParse(tc.vars), nil))
				require.Error(t, err)
				var evalErr *ConditionEvaluationError
				require.ErrorAs(t, err, &evalErr)
				require.Equal(t, "flag", evalErr.VariableName)
			})
		}
	})

	t.Run("defer if omits default true, fails closed on explicit null", func(t *testing.T) {
		b := NewConditionBuilder(0)
		deferCond := b.VarWithOmitDefault("d", false, true)
		table, err := b.Build()
		require.NoError(t, err)

		// Omitted -> default true
		cm, err := EvaluateConditions(table, NewVariablesView(astjson.MustParse(`{}`), nil))
		require.NoError(t, err)
		require.True(t, cm.IsTrue(deferCond))

		// Explicit false -> false
		cm, err = EvaluateConditions(table, NewVariablesView(astjson.MustParse(`{"d":false}`), nil))
		require.NoError(t, err)
		require.False(t, cm.IsTrue(deferCond))

		// Explicit null -> error
		_, err = EvaluateConditions(table, NewVariablesView(astjson.MustParse(`{"d":null}`), nil))
		require.Error(t, err)
	})

	t.Run("constant-only table and ValidateFrozen", func(t *testing.T) {
		var emptyTable *ConditionTable
		cm, err := EvaluateConditions(emptyTable, VariablesView{})
		require.NoError(t, err)
		require.True(t, cm.IsConstantOnly())
		require.True(t, cm.IsTrue(ConditionAlwaysTrue))
		require.False(t, cm.IsTrue(ConditionAlwaysFalse))
		_, err = cm.EvalChecked(2)
		require.ErrorIs(t, err, ErrConditionMaskMissing)

		require.NoError(t, emptyTable.ValidateFrozen(ConditionAlwaysTrue))
		require.NoError(t, emptyTable.ValidateFrozen(ConditionAlwaysFalse))
		require.Error(t, emptyTable.ValidateFrozen(2))
	})
}

func TestConditionBuilderLimitAndBoundedFormat(t *testing.T) {
	b := NewConditionBuilder(10)
	var cur = ConditionAlwaysTrue
	for i := range 20 {
		cur = b.And(cur, b.Var(fmt.Sprintf("v%d", i), false))
	}
	_, err := b.Build()
	require.ErrorIs(t, err, ErrConditionTableLimitExceeded)

	// Shared DAG FormatBounded does not explode
	b2 := NewConditionBuilder(128)
	x := b2.Var("a", false)
	y := b2.Var("b", false)
	for range 20 {
		nextX := b2.Or(x, y)
		nextY := b2.And(x, y)
		x, y = nextX, nextY
	}
	table, err := b2.Build()
	require.NoError(t, err)
	formatted := table.FormatBounded(x, 64)
	require.LessOrEqual(t, len(formatted), 67)
}

func TestEffectiveDeferStatesTransitiveVisibilityAndPromotion(t *testing.T) {
	b := NewConditionBuilder(0)
	d1 := b.Var("d1", false)
	d2 := b.Var("d2", false)
	vis1 := b.Var("vis1", false)
	table, err := b.Build()
	require.NoError(t, err)

	descriptors := map[int]DeferDescriptor{
		1: {ID: 1, ParentID: 0, DeferConditionID: d1, VisibilityConditionID: vis1},
		2: {ID: 2, ParentID: 1, DeferConditionID: d2, VisibilityConditionID: ConditionAlwaysTrue},
	}

	// Hidden parent forces child hidden even when d2=true
	cm, err := EvaluateConditions(table, NewVariablesView(astjson.MustParse(`{"d1":false,"d2":true,"vis1":false}`), nil))
	require.NoError(t, err)
	states := ComputeEffectiveDeferStates(descriptors, cm)
	require.False(t, states[1].Visible)
	require.False(t, states[2].Visible)
	require.False(t, HasPotentiallyActiveDefers(states))

	// Parent inlined (d1=false), child deferred (d2=true), visible -> child promoted to ParentScope=0!
	cm, err = EvaluateConditions(table, NewVariablesView(astjson.MustParse(`{"d1":false,"d2":true,"vis1":true}`), nil))
	require.NoError(t, err)
	states = ComputeEffectiveDeferStates(descriptors, cm)
	require.True(t, states[1].Visible)
	require.Equal(t, 0, states[1].DeliveryScope)
	require.True(t, states[2].Visible)
	require.Equal(t, 2, states[2].DeliveryScope)
	require.Equal(t, 0, states[2].ParentScope)
	require.True(t, HasPotentiallyActiveDefers(states))

	// Parent deferred (d1=true), child inlined (d2=false) -> child promoted into DeliveryScope=1!
	cm, err = EvaluateConditions(table, NewVariablesView(astjson.MustParse(`{"d1":true,"d2":false,"vis1":true}`), nil))
	require.NoError(t, err)
	states = ComputeEffectiveDeferStates(descriptors, cm)
	require.Equal(t, 1, states[1].DeliveryScope)
	require.Equal(t, 1, states[2].DeliveryScope)
	require.True(t, HasPotentiallyActiveDefers(states))

	// Both inlined -> no active defers!
	cm, err = EvaluateConditions(table, NewVariablesView(astjson.MustParse(`{"d1":false,"d2":false,"vis1":true}`), nil))
	require.NoError(t, err)
	states = ComputeEffectiveDeferStates(descriptors, cm)
	require.Equal(t, 0, states[1].DeliveryScope)
	require.Equal(t, 0, states[2].DeliveryScope)
	require.False(t, HasPotentiallyActiveDefers(states))
}

func TestConditionsContextAndHashRelevant(t *testing.T) {
	ctx := context.Background()
	constMask := ConstantOnlyConditionMask()
	require.True(t, WithConditionsContext(ctx, constMask) == ctx)
	_, okConst := ConditionsFromContext(ctx)
	require.False(t, okConst)

	b := NewConditionBuilder(0)
	a := b.Var("a", false)
	bv := b.Var("b", false)
	table, err := b.Build()
	require.NoError(t, err)

	m1, err := EvaluateConditions(table, NewVariablesView(astjson.MustParse(`{"a":true,"b":false}`), nil))
	require.NoError(t, err)
	m2, err := EvaluateConditions(table, NewVariablesView(astjson.MustParse(`{"a":true,"b":true}`), nil))
	require.NoError(t, err)

	ctxWithMask := WithConditionsContext(ctx, m1)
	got, ok := ConditionsFromContext(ctxWithMask)
	require.True(t, ok)
	require.True(t, got.IsTrue(a))
	require.False(t, got.IsTrue(bv))

	// Same hash when projecting only onto relevant condition `a`, different when including `b`
	require.Equal(t, m1.HashRelevant([]ConditionID{a}), m2.HashRelevant([]ConditionID{a}))
	require.NotEqual(t, m1.HashRelevant([]ConditionID{a, bv}), m2.HashRelevant([]ConditionID{a, bv}))
}

func TestAConditionThatIsCoveredByAnotherOneIsLeftOut(t *testing.T) {
	b := NewConditionBuilder(1000)
	a, c, d := b.Var("a", false), b.Var("c", false), b.Var("d", false)
	aWithoutC, or := b.And(a, b.Not(c)), b.Or(a, c)

	require.Equal(t, or, b.Or(b.Or(aWithoutC, a), c))
	require.Equal(t, or, b.Or(b.Or(aWithoutC, c), a))
	require.Equal(t, or, b.Or(a, b.Or(c, aWithoutC)))
	require.Equal(t, or, b.Or(or, b.And(d, aWithoutC)))
	require.Equal(t, or, b.Or(a, or))
	require.NotEqual(t, a, b.Or(aWithoutC, d))
}
