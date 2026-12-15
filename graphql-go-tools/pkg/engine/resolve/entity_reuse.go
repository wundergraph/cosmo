package resolve

// EntityReusePlan describes one upstream _entities query.
type EntityReusePlan struct {
	Selections []EntitySelection
}

type EntitySelection struct {
	TypeName string
	Key      []EntityKeyField
	Fields   []EntityField // All must match to skip a representation.
	Produces []EntityField // Only fields requested by a later fetch.
}

type EntityKeyField struct {
	Name     string
	Children []EntityKeyField
}

type EntityField struct {
	ResponseKey string
	// Selection includes arguments and the full nested response shape.
	Selection string
	Variables []string // Sorted, unique variables referenced by this selection.
}
