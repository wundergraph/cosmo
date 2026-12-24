package expr

import (
	"github.com/expr-lang/expr/ast"
)

// AttributeBucket indicates the highest-priority usage detected in an expression
type AttributeBucket uint8

const (
	BucketDefault AttributeBucket = iota
	BucketAuth
	BucketSha256
	BucketPersistedOperation
	BucketParsingTime
	BucketNameOrType
	BucketPersistedID
	BucketNormalizationTime
	BucketHash
	BucketQueryPlanHash
	BucketQueryComplexity
	BucketValidationTime
	BucketPlanningTime
	BucketSubgraph
)

// RequestOperationBucketVisitor inspects nodes and sets Bucket to the highest-priority match
// Priority (low -> high): any, auth, sha256, persisted operation lookup, parsingTime, name/type, persistedId, normalizationTime,
// hash, queryPlanHash, query complexity, validationTime, planningTime, subgraph
type RequestOperationBucketVisitor struct {
	Bucket AttributeBucket
}

func (v *RequestOperationBucketVisitor) Visit(baseNode *ast.Node) {
	if baseNode == nil || v.Bucket == BucketSubgraph {
		return
	}

	// Detect subgraph usage (highest priority)
	if ident, ok := (*baseNode).(*ast.IdentifierNode); ok {
		if ident.Value == "subgraph" {
			v.setBucketIfHigher(BucketSubgraph)
			return
		}
	}

	if member, ok := (*baseNode).(*ast.MemberNode); ok {
		// subgraph.* also qualifies
		if ident, ok := member.Node.(*ast.IdentifierNode); ok && ident.Value == "subgraph" {
			v.setBucketIfHigher(BucketSubgraph)
			return
		}

		// request.auth (lowest priority)
		prop := getPropValue(member)
		if prop == "" {
			return
		}

		if prop == "auth" {
			if reqIdent, ok := member.Node.(*ast.IdentifierNode); ok && reqIdent.Value == ExprRequestKey {
				v.setBucketIfHigher(BucketAuth)
				// don't return as higher-priority matches may exist in other nodes as child nodes
			}
		}

		// Ensure parent is request.operation
		opMember, ok := member.Node.(*ast.MemberNode)
		if !ok {
			return
		}

		opProp := getPropValue(opMember)
		if opProp != "operation" {
			return
		}

		if reqIdent, ok := opMember.Node.(*ast.IdentifierNode); !ok || reqIdent.Value != ExprRequestKey {
			return
		}

		// Map property to bucket
		switch prop {
		case "sha256Hash":
			v.setBucketIfHigher(BucketSha256)
		case "persistedOperationCacheHit":
			v.setBucketIfHigher(BucketPersistedOperation)
		case "parsingTime":
			v.setBucketIfHigher(BucketParsingTime)
		case "name", "type":
			v.setBucketIfHigher(BucketNameOrType)
		case "persistedId":
			v.setBucketIfHigher(BucketPersistedID)
		case "normalizationTime", "variables", "normalizationCacheHit",
			"variablesNormalizationCacheHit", "variablesRemappingCacheHit":
			// Variables are available right after the operation body is parsed, but we group them
			// with the normalization phase: they are commonly combined with the variables*CacheHit
			// flags, which are only set during normalization, so evaluating at this phase keeps the
			// combined value consistent.
			v.setBucketIfHigher(BucketNormalizationTime)
		case "hash":
			v.setBucketIfHigher(BucketHash)
		case "queryPlanHash":
			v.setBucketIfHigher(BucketQueryPlanHash)
		case "queryDepth",
			"queryTotalFields",
			"queryRootFields",
			"queryRootFieldAliases",
			"queryComplexityCacheHit":
			v.setBucketIfHigher(BucketQueryComplexity)
		case "validationTime":
			v.setBucketIfHigher(BucketValidationTime)
		case "planningTime", "planCacheHit":
			v.setBucketIfHigher(BucketPlanningTime)
		}
	}
}

func (v *RequestOperationBucketVisitor) setBucketIfHigher(bucket AttributeBucket) {
	if bucket > v.Bucket {
		v.Bucket = bucket
	}
}

func getPropValue(member *ast.MemberNode) string {
	prop := ""
	switch p := member.Property.(type) {
	case *ast.StringNode:
		prop = p.Value
	case *ast.IdentifierNode:
		prop = p.Value
	}
	return prop
}
