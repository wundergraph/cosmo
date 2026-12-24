package postprocess

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

// The same condition ID stands for another variable in another plan.
func TestInternResponseSkipsConditions(t *testing.T) {
	for name, change := range map[string]func(*resolve.Object){
		"condition":   func(o *resolve.Object) { o.Fields[0].ConditionID = 2 },
		"guards":      func(o *resolve.Object) { o.Fields[0].SelectionGuards = []resolve.SelectionGuard{{ConditionID: 2}} },
		"field order": func(o *resolve.Object) { o.FieldOrder = []resolve.FieldOccurrence{{FieldIndex: 0, ConditionID: 2}} },
	} {
		t.Run(name, func(t *testing.T) {
			p := NewProcessor(InternResponseShapes())
			plainRoot := func() *resolve.Object { return processShape(p, protectedProductsData()) }
			plainRoot()
			shared := plainRoot()
			require.Same(t, shared, plainRoot())
			for range 2 {
				data := protectedProductsData()
				change(data.Fields[0].Value.(*resolve.Array).Item.(*resolve.Object))
				require.Same(t, data, processShape(p, data))
			}
			require.Same(t, shared, plainRoot())
		})
	}
}
