package plan

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestCostCalculatorSaturatesEstimatedAndActualListCosts(t *testing.T) {
	t.Parallel()

	root := &CostTreeNode{fieldCoords: costTreeRootNodeCoords}
	items := &CostTreeNode{
		parent:           root,
		fieldCoords:      FieldCoordinate{"Query", "items"},
		fieldPath:        "Query.items",
		returnsListType:  true,
		dataSourceHashes: []DSHash{1},
	}
	root.children = []*CostTreeNode{items}
	calculator := CostCalculator{
		tree:            root,
		defaultListSize: 2,
		costConfigs: map[DSHash]*DataSourceCostConfig{
			1: {Weights: map[FieldCoordinate]*FieldCost{
				items.fieldCoords: {Weight: math.MaxInt/2 + 1, HasWeight: true},
			}},
		},
	}
	var vars resolve.VariablesView
	assert.Equal(t, math.MaxInt, calculator.EstimateCost(vars))
	assert.Equal(t, math.MaxInt, calculator.ActualCost(vars, map[string]resolve.TypeNameStats{
		items.fieldPath: {Size: 2},
	}))
}

func TestRoundedCostPreservesTiesToEvenAndSaturatesUnrepresentableCosts(t *testing.T) {
	t.Parallel()

	assert.Equal(t, 2, roundedCost(2.5))
	assert.Equal(t, 4, roundedCost(3.5))
	belowMaximum := math.Floor(math.Nextafter(float64(math.MaxInt), 0))
	assert.Equal(t, int(belowMaximum), roundedCost(belowMaximum))
	assert.Equal(t, math.MaxInt, roundedCost(math.MaxFloat64))
	assert.Equal(t, math.MaxInt, roundedCost(math.Inf(1)))
	assert.Equal(t, math.MaxInt, roundedCost(math.NaN()))
}
