package core

import (
	"context"
	"encoding/json"
	"fmt"
	"math/bits"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

// distinctVariations retains the original operation because batch preparation can
// remove the conditions whose runtime behavior we want to measure.
type distinctVariations struct {
	query         string
	operationName string
	variableNames []string
}

func newDistinctVariations(operation *ast.Document, limit uint64) *distinctVariations {
	names := conditionalVariableNames(operation, true)
	// Compare widths to test whether 2^len(names) exceeds the limit without overflow.
	if len(names) >= bits.Len64(limit) {
		return nil
	}
	return &distinctVariations{
		query:         string(operation.Input.RawBytes),
		operationName: string(findOperationName(operation)),
		variableNames: names,
	}
}

func (v *distinctVariations) count(ctx context.Context, clientSchema *ast.Document) (count uint64, err error) {
	// Preserve the batch plan if the engine panics while normalizing an individual assignment.
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic during variation normalization: %v", r)
		}
	}()
	if len(v.variableNames) == 0 {
		return 1, nil
	}

	caches := NewOperationCaches()
	defer caches.Close()
	processor, err := NewOperationProcessor(OperationProcessorOptions{
		Executor:             &Executor{ClientSchema: clientSchema},
		Caches:               caches,
		EnableDefer:          true,
		IntrospectionEnabled: true,
	})
	if err != nil {
		return 0, err
	}

	planKeys := make(map[uint64]struct{})
	variables := make(map[string]bool, len(v.variableNames))
	for assignment := range uint64(1) << len(v.variableNames) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		for i, name := range v.variableNames {
			variables[name] = assignment&(uint64(1)<<i) != 0
		}
		key, err := v.planCacheKey(processor, variables)
		if err != nil {
			return 0, err
		}
		planKeys[key] = struct{}{}
	}
	return uint64(len(planKeys)), nil
}

// Use the request path's variable extraction, remapping and cache identity.
// Comparing printed fetch plans would miss distinct entries in the router's plan cache.
func (v *distinctVariations) planCacheKey(processor *OperationProcessor, variables map[string]bool) (uint64, error) {
	kit, err := processor.NewKit()
	if err != nil {
		return 0, err
	}
	defer kit.Free()

	values, err := json.Marshal(variables)
	if err != nil {
		return 0, err
	}
	kit.parsedOperation.Request = GraphQLRequest{Query: v.query, OperationName: v.operationName, Variables: values}
	if err := kit.unmarshalOperation(); err != nil {
		return 0, err
	}
	if err := kit.Parse(); err != nil {
		return 0, err
	}
	if _, err := kit.NormalizeOperation("", false); err != nil {
		return 0, err
	}
	if _, err := kit.ValidateOperation(); err != nil {
		return 0, err
	}
	if _, _, err := kit.NormalizeVariables(); err != nil {
		return 0, err
	}
	if _, err := kit.RemapVariables(false); err != nil {
		return 0, err
	}
	return kit.parsedOperation.InternalID, nil
}
