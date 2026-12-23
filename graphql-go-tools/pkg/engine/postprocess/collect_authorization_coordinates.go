package postprocess

import (
	"sort"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

// collectAuthorizationCoordinates is a post-processing step that records, on the response's
// GraphQLResponseInfo, every field coordinate that carries an authorization rule
// (@requiresScopes / @authenticated) together with the data source that resolves it. It runs right
// after createFetchTree while the fetch tree is still flat — so the fetch side is a plain loop over
// the root's children (plus RawFetches, which still hold the fetches when extraction is disabled).
// The result is request-independent and cached with the plan; when pre-fetch field authorization is
// enabled the resolver asks the BatchAuthorizer to decide all of these coordinates up front, before
// any fetch executes.
//
// Coordinates are deduplicated by {DataSourceID, TypeName, FieldName} and sorted for determinism.
// When the operation selects no protected field the list is left empty, which makes the enabled mode
// a no-op.
type collectAuthorizationCoordinates struct {
	disable bool
}

type authorizationCoordinateBaseKey struct {
	dataSourceID string
	typeName     string
	fieldName    string
}

type authorizationCoordinateGroup struct {
	unconditional bool
	conditions    map[resolve.ConditionID]struct{}
}

func (c *collectAuthorizationCoordinates) Process(response *resolve.GraphQLResponse) {
	if c.disable {
		return
	}
	if response == nil || response.Info == nil {
		return
	}

	groups := make(map[authorizationCoordinateBaseKey]*authorizationCoordinateGroup)
	for i := range response.RawFetches {
		c.collectFetchItem(response.RawFetches[i], groups)
	}
	if response.Fetches != nil {
		c.collectFetchItem(response.Fetches.Item, groups)
		for _, child := range response.Fetches.ChildNodes {
			if child == nil {
				continue
			}
			c.collectFetchItem(child.Item, groups)
		}
	}
	c.collectNode(response.Data, groups)
	if len(groups) == 0 {
		response.Info.AuthorizationCoordinates = nil
		return
	}

	response.Info.AuthorizationCoordinates = response.Info.AuthorizationCoordinates[:0]
	for base, group := range groups {
		coord := resolve.GraphCoordinate{
			TypeName:  base.typeName,
			FieldName: base.fieldName,
		}
		if group.unconditional {
			response.Info.AuthorizationCoordinates = append(response.Info.AuthorizationCoordinates, resolve.AuthorizationCoordinate{
				DataSourceID: base.dataSourceID,
				Coordinate:   coord,
				ConditionID:  resolve.ConditionAlwaysTrue,
			})
			continue
		}
		for condID := range group.conditions {
			response.Info.AuthorizationCoordinates = append(response.Info.AuthorizationCoordinates, resolve.AuthorizationCoordinate{
				DataSourceID: base.dataSourceID,
				Coordinate:   coord,
				ConditionID:  condID,
			})
		}
	}
	sort.Slice(response.Info.AuthorizationCoordinates, func(i, j int) bool {
		left := response.Info.AuthorizationCoordinates[i]
		right := response.Info.AuthorizationCoordinates[j]
		if left.DataSourceID != right.DataSourceID {
			return left.DataSourceID < right.DataSourceID
		}
		if left.Coordinate.TypeName != right.Coordinate.TypeName {
			return left.Coordinate.TypeName < right.Coordinate.TypeName
		}
		if left.Coordinate.FieldName != right.Coordinate.FieldName {
			return left.Coordinate.FieldName < right.Coordinate.FieldName
		}
		return left.ConditionID < right.ConditionID
	})
}

func (c *collectAuthorizationCoordinates) collectFetchItem(item *resolve.FetchItem, groups map[authorizationCoordinateBaseKey]*authorizationCoordinateGroup) {
	if item == nil || item.Fetch == nil {
		return
	}
	info := item.Fetch.FetchInfo()
	if info == nil {
		return
	}
	fetchCond := item.Fetch.Dependencies().ConditionID
	for i := range info.RootFields {
		if !info.RootFields[i].HasAuthorizationRule {
			continue
		}
		cond := fetchCond
		if len(info.RootFieldConditions) > 0 {
			cond = info.RootFieldCondition(i)
		}
		c.addCoordinate(groups, info.DataSourceID, info.RootFields[i], cond)
	}
}

func (c *collectAuthorizationCoordinates) collectNode(node resolve.Node, groups map[authorizationCoordinateBaseKey]*authorizationCoordinateGroup) {
	switch n := node.(type) {
	case *resolve.Object:
		if n == nil {
			return
		}
		for i := range n.Fields {
			field := n.Fields[i]
			if field.Info != nil && field.Info.HasAuthorizationRule {
				// A merged (e.g. @shareable) field can be resolved by multiple data sources; seed a
				// coordinate for each so every source that could serve it gets a pre-fetch decision.
				conds := fieldAuthorizationConditions(field)
				for _, dataSourceID := range field.Info.Source.IDs {
					for _, condID := range conds {
						c.addCoordinate(groups, dataSourceID, resolve.GraphCoordinate{
							TypeName:  field.Info.ExactParentTypeName,
							FieldName: field.Info.Name,
						}, condID)
					}
				}
			}
			c.collectNode(field.Value, groups)
		}
	case *resolve.Array:
		if n == nil {
			return
		}
		c.collectNode(n.Item, groups)
	}
}

func fieldAuthorizationConditions(field *resolve.Field) []resolve.ConditionID {
	if len(field.SelectionGuards) > 0 {
		conds := make([]resolve.ConditionID, 0, len(field.SelectionGuards))
		for i := range field.SelectionGuards {
			conds = append(conds, field.SelectionGuards[i].ConditionID)
		}
		return conds
	}
	return []resolve.ConditionID{field.ConditionID}
}

func (c *collectAuthorizationCoordinates) addCoordinate(groups map[authorizationCoordinateBaseKey]*authorizationCoordinateGroup, dataSourceID string, coordinate resolve.GraphCoordinate, conditionID resolve.ConditionID) {
	if conditionID == resolve.ConditionAlwaysFalse {
		return
	}
	base := authorizationCoordinateBaseKey{
		dataSourceID: dataSourceID,
		typeName:     coordinate.TypeName,
		fieldName:    coordinate.FieldName,
	}
	group, exists := groups[base]
	if !exists {
		group = &authorizationCoordinateGroup{}
		groups[base] = group
	}
	if group.unconditional {
		return
	}
	if conditionID == resolve.ConditionAlwaysTrue {
		group.unconditional = true
		group.conditions = nil
		return
	}
	if group.conditions == nil {
		group.conditions = make(map[resolve.ConditionID]struct{}, 2)
	}
	group.conditions[conditionID] = struct{}{}
}
