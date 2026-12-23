package postprocess

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astimport"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

// absorbSameSubgraphPromotedDefers folds eligible same-subgraph, non-entity
// deferred SingleFetches into every ancestor scope's matching non-entity
// SingleFetch as DeferScope-gated candidate selections. When a defer is
// promoted at runtime (EffectiveDeferState.DeliveryScope == ancestorScope),
// the ancestor fetch includes the promoted fields in one single upstream
// request and the deferred fetch (marked AbsorbedByParentScope=true) renders
// Skipped=true with zero extra upstream requests.
func absorbSameSubgraphPromotedDefers(resp *resolve.GraphQLDeferResponse) {
	if resp == nil || resp.Response == nil || len(resp.Defers) == 0 || len(resp.DeferDescriptors) == 0 {
		return
	}

	// Collect single eligible non-entity GraphQL SingleFetch per scope (0 = initial, >0 = deferID).
	scopeFetch := make(map[int]*resolve.SingleFetch, len(resp.Defers)+1)
	if f := singleNonEntityQueryFetch(resp.Response.Fetches); f != nil {
		scopeFetch[0] = f
	}
	for _, d := range resp.Defers {
		if f := singleNonEntityQueryFetch(d.Fetches); f != nil {
			scopeFetch[d.DeferID] = f
		}
	}

	for _, d := range resp.Defers {
		childFetch, ok := scopeFetch[d.DeferID]
		if !ok || childFetch == nil {
			continue
		}

		// Collect every ancestor scope up to 0; all ancestors must have a compatible
		// same-subgraph non-entity fetch so any runtime promotion target covers it.
		var ancestors []*resolve.SingleFetch
		ancestorFetchIDs := make(map[int]struct{}, 4)
		desc, hasDesc := resp.DeferDescriptors[d.DeferID]
		if !hasDesc {
			continue
		}
		parentScope := desc.ParentID
		allCompatible := true
		seen := make(map[int]struct{}, 4)
		for {
			if _, loop := seen[parentScope]; loop {
				allCompatible = false
				break
			}
			seen[parentScope] = struct{}{}
			pf, ok := scopeFetch[parentScope]
			if !ok || !fetchesCompatibleForDeferAbsorption(pf, childFetch) {
				allCompatible = false
				break
			}
			ancestors = append(ancestors, pf)
			ancestorFetchIDs[pf.FetchID] = struct{}{}
			if parentScope == 0 {
				break
			}
			pDesc, ok := resp.DeferDescriptors[parentScope]
			if !ok {
				allCompatible = false
				break
			}
			parentScope = pDesc.ParentID
		}
		if !allCompatible || len(ancestors) == 0 {
			continue
		}

		// Child may only depend on its own ancestor scope fetches (never an external
		// cross-subgraph fetch that wouldn't have completed before the ancestor runs).
		hasExternalDep := false
		for _, depID := range childFetch.DependsOnFetchIDs {
			if _, isAnc := ancestorFetchIDs[depID]; !isAnc {
				hasExternalDep = true
				break
			}
		}
		if hasExternalDep {
			continue
		}

		// Verify variable compatibility with every ancestor before mutating any AST.
		canMergeAll := true
		for _, pf := range ancestors {
			if !canMergeVariablesIntoParent(pf, childFetch) {
				canMergeAll = false
				break
			}
		}
		if !canMergeAll {
			continue
		}

		for _, pf := range ancestors {
			mergeDeferChildIntoParentFetch(pf, childFetch, d.DeferID)
		}
		childFetch.SubgraphOperation.AbsorbedByParentScope = true
		childFetch.SubgraphOperation.IsConditional = true
	}
}

func singleNonEntityQueryFetch(root *resolve.FetchTreeNode) *resolve.SingleFetch {
	if root == nil {
		return nil
	}
	var found *resolve.SingleFetch
	count := 0
	var walk func(n *resolve.FetchTreeNode)
	walk = func(n *resolve.FetchTreeNode) {
		if n == nil || count > 1 {
			return
		}
		if n.Kind == resolve.FetchTreeNodeKindSingle {
			count++
			if n.Item != nil {
				if sf, ok := n.Item.Fetch.(*resolve.SingleFetch); ok {
					found = sf
				}
			}
			return
		}
		for _, c := range n.ChildNodes {
			walk(c)
		}
	}
	walk(root)
	if count != 1 || found == nil {
		return nil
	}
	if found.RequiresEntityFetch || found.RequiresEntityBatchFetch {
		return nil
	}
	if found.Info == nil || found.Info.OperationType != ast.OperationTypeQuery {
		return nil
	}
	op := found.SubgraphOperation
	if op == nil || op.Document == nil || op.GRPCCompile != nil {
		return nil
	}
	return found
}

func fetchesCompatibleForDeferAbsorption(parent, child *resolve.SingleFetch) bool {
	if parent == nil || child == nil || parent.Info == nil || child.Info == nil {
		return false
	}
	if parent.Info.DataSourceID != child.Info.DataSourceID {
		return false
	}
	// Never absorb a child fetch that carries protected root fields or hidden
	// provider error provenance (absorption must never weaken pre-fetch authorization
	// or drop provider error attribution).
	for i := range child.Info.RootFields {
		if child.Info.RootFields[i].HasAuthorizationRule {
			return false
		}
	}
	if len(child.ProviderConsumers) > 0 {
		return false
	}
	// Never absorb into an ancestor whose fetch-level condition or path guards
	// could suppress the ancestor while the promoted child should still execute.
	if len(parent.PathGuards) > 0 || len(child.PathGuards) > 0 {
		return false
	}
	if parent.ConditionID != resolve.ConditionAlwaysTrue && parent.ConditionID != child.ConditionID {
		return false
	}
	// If parent has protected root fields whose denial could skip the whole fetch,
	// refuse absorption so authorized child fields cannot be lost when parent is denied.
	for i := range parent.Info.RootFields {
		if parent.Info.RootFields[i].HasAuthorizationRule {
			return false
		}
	}
	if len(parent.PostProcessing.MergePath) != len(child.PostProcessing.MergePath) {
		return false
	}
	for i := range parent.PostProcessing.MergePath {
		if parent.PostProcessing.MergePath[i] != child.PostProcessing.MergePath[i] {
			return false
		}
	}
	pEnv := parent.SubgraphOperation.Envelope
	cEnv := child.SubgraphOperation.Envelope
	if pEnv.Method != cEnv.Method || pEnv.URL != cEnv.URL || !bytes.Equal(pEnv.Header, cEnv.Header) {
		return false
	}
	// Require identical operation-level directives (or none) so we never drop directives.
	pOpRef := findOperationDefRef(parent.SubgraphOperation.Document)
	cOpRef := findOperationDefRef(child.SubgraphOperation.Document)
	if pOpRef < 0 || cOpRef < 0 {
		return false
	}
	if parent.SubgraphOperation.Document.OperationDefinitions[pOpRef].HasDirectives ||
		child.SubgraphOperation.Document.OperationDefinitions[cOpRef].HasDirectives {
		return false
	}
	return true
}

func findOperationDefRef(doc *ast.Document) int {
	if doc == nil {
		return -1
	}
	for _, root := range doc.RootNodes {
		if root.Kind == ast.NodeKindOperationDefinition {
			return root.Ref
		}
	}
	return -1
}

func canMergeVariablesIntoParent(parent, child *resolve.SingleFetch) bool {
	pByName := make(map[string]resolve.SubgraphVariable, len(parent.SubgraphOperation.Variables))
	for _, v := range parent.SubgraphOperation.Variables {
		pByName[v.Name] = v
	}
	for _, cv := range child.SubgraphOperation.Variables {
		pv, exists := pByName[cv.Name]
		if !exists {
			continue
		}
		if !subgraphVarValuesEquivalent(parent.Variables, pv.Value, child.Variables, cv.Value) {
			return false
		}
	}
	return true
}

func subgraphVarValuesEquivalent(pVars resolve.Variables, pVal []byte, cVars resolve.Variables, cVal []byte) bool {
	pStr := string(pVal)
	cStr := string(cVal)
	if !strings.Contains(pStr, "$$") && !strings.Contains(cStr, "$$") {
		return bytes.Equal(pVal, cVal)
	}
	pIdx, pOK := parseSingleTokenIndex(pStr)
	cIdx, cOK := parseSingleTokenIndex(cStr)
	if !pOK || !cOK || pIdx >= len(pVars) || cIdx >= len(cVars) {
		return false
	}
	return pVars[pIdx].Equals(cVars[cIdx])
}

func parseSingleTokenIndex(s string) (int, bool) {
	if !strings.HasPrefix(s, "$$") || !strings.HasSuffix(s, "$$") || len(s) < 5 {
		return -1, false
	}
	inner := s[2 : len(s)-2]
	if strings.Contains(inner, "$$") {
		return -1, false
	}
	idx, err := strconv.Atoi(inner)
	if err != nil || idx < 0 {
		return -1, false
	}
	return idx, true
}

func mergeDeferChildIntoParentFetch(parent, child *resolve.SingleFetch, deferID int) {
	pOp := parent.SubgraphOperation
	cOp := child.SubgraphOperation
	pDoc := pOp.Document
	cDoc := cOp.Document
	pOpRef := findOperationDefRef(pDoc)
	cOpRef := findOperationDefRef(cDoc)
	if pOpRef < 0 || cOpRef < 0 {
		return
	}

	if pOp.FieldConditions == nil {
		pOp.FieldConditions = make(map[int]resolve.SubgraphNodeCondition)
	}
	if pOp.InlineFragmentConditions == nil {
		pOp.InlineFragmentConditions = make(map[int]resolve.SubgraphNodeCondition)
	}

	var importer astimport.Importer

	// 1. Merge any missing variable declarations & SubgraphVariables from child into parent.
	pVarNames := make(map[string]struct{}, len(pOp.Variables))
	for _, v := range pOp.Variables {
		pVarNames[v.Name] = struct{}{}
	}
	for _, cv := range cOp.Variables {
		if _, exists := pVarNames[cv.Name]; exists {
			continue
		}
		remappedVal := remapVariableTokens(cv.Value, child.Variables, &parent.Variables)
		pOp.Variables = append(pOp.Variables, resolve.SubgraphVariable{
			Name:  cv.Name,
			Value: remappedVal,
		})
		pVarNames[cv.Name] = struct{}{}
	}

	pDeclNames := make(map[string]struct{}, len(pDoc.OperationDefinitions[pOpRef].VariableDefinitions.Refs))
	for _, vdRef := range pDoc.OperationDefinitions[pOpRef].VariableDefinitions.Refs {
		pDeclNames[pDoc.VariableValueNameString(pDoc.VariableDefinitions[vdRef].VariableValue.Ref)] = struct{}{}
	}
	for _, vdRef := range cDoc.OperationDefinitions[cOpRef].VariableDefinitions.Refs {
		name := cDoc.VariableValueNameString(cDoc.VariableDefinitions[vdRef].VariableValue.Ref)
		if _, exists := pDeclNames[name]; exists {
			continue
		}
		importedVD := importer.ImportVariableDefinition(vdRef, cDoc, pDoc)
		pDoc.OperationDefinitions[pOpRef].VariableDefinitions.Refs = append(pDoc.OperationDefinitions[pOpRef].VariableDefinitions.Refs, importedVD)
		pDoc.OperationDefinitions[pOpRef].HasVariableDefinitions = true
		pDeclNames[name] = struct{}{}
	}

	// 2. Recursively merge child selection set into parent selection set, stamping
	// every imported field/fragment with DeferScope = deferID.
	mergeSelectionSetWithDeferScope(
		&importer,
		pDoc, cDoc,
		pOp, cOp,
		pDoc.OperationDefinitions[pOpRef].SelectionSet,
		cDoc.OperationDefinitions[cOpRef].SelectionSet,
		deferID,
	)

	// Merge child's RootFields and RootFieldConditions into parent's Info.
	if parent.Info != nil && child.Info != nil && len(child.Info.RootFields) > 0 {
		hasRootConds := len(parent.Info.RootFieldConditions) > 0 || len(child.Info.RootFieldConditions) > 0
		if hasRootConds && len(parent.Info.RootFieldConditions) == 0 {
			parent.Info.RootFieldConditions = make([]resolve.ConditionID, len(parent.Info.RootFields))
		}
		for i, rf := range child.Info.RootFields {
			exists := false
			for _, prf := range parent.Info.RootFields {
				if prf == rf {
					exists = true
					break
				}
			}
			if !exists {
				parent.Info.RootFields = append(parent.Info.RootFields, rf)
				if hasRootConds {
					parent.Info.RootFieldConditions = append(parent.Info.RootFieldConditions, child.Info.RootFieldCondition(i))
				}
			}
		}
	}

	pOp.IsConditional = true
}

func remapVariableTokens(raw []byte, childVars resolve.Variables, parentVars *resolve.Variables) []byte {
	s := string(raw)
	if !strings.Contains(s, "$$") {
		return bytes.Clone(raw)
	}
	parts := strings.Split(s, "$$")
	var out strings.Builder
	for i, part := range parts {
		if i%2 == 0 {
			out.WriteString(part)
			continue
		}
		idx, err := strconv.Atoi(part)
		if err != nil || idx < 0 || idx >= len(childVars) {
			out.WriteString("$$")
			out.WriteString(part)
			out.WriteString("$$")
			continue
		}
		newIdx := len(*parentVars)
		*parentVars = append(*parentVars, childVars[idx])
		out.WriteString(fmt.Sprintf("$$%d$$", newIdx))
	}
	return []byte(out.String())
}

func mergeSelectionSetWithDeferScope(
	importer *astimport.Importer,
	pDoc, cDoc *ast.Document,
	pOp, cOp *resolve.SubgraphOperation,
	parentSS, childSS int,
	deferID int,
) {
	if parentSS < 0 || parentSS >= len(pDoc.SelectionSets) || childSS < 0 || childSS >= len(cDoc.SelectionSets) {
		return
	}
	for _, cSelRef := range cDoc.SelectionSets[childSS].SelectionRefs {
		cSel := cDoc.Selections[cSelRef]
		if cSel.Kind == ast.SelectionKindField {
			cFieldRef := cSel.Ref
			// If parent already has an identical composite field (same alias, name,
			// args, directives, and condition), recurse into its selection set so
			// the rendered wire query merges cleanly (e.g. `user { id bio }` instead
			// of repeating `user { id } user { bio }`).
			if cChildSS, cHasChild := cDoc.FieldSelectionSet(cFieldRef); cHasChild {
				if pFieldRef, ok := findMatchingCompositeField(pDoc, pOp, parentSS, cDoc, cOp, cFieldRef); ok {
					pChildSS, _ := pDoc.FieldSelectionSet(pFieldRef)
					mergeSelectionSetWithDeferScope(importer, pDoc, cDoc, pOp, cOp, pChildSS, cChildSS, deferID)
					continue
				}
			}
		}
		importedSelRef := importSelectionWithConditions(importer, pDoc, cDoc, pOp, cOp, cSelRef, deferID)
		if importedSelRef != ast.InvalidRef {
			pDoc.SelectionSets[parentSS].SelectionRefs = append(pDoc.SelectionSets[parentSS].SelectionRefs, importedSelRef)
		}
	}
}

func findMatchingCompositeField(
	pDoc *ast.Document, pOp *resolve.SubgraphOperation, parentSS int,
	cDoc *ast.Document, cOp *resolve.SubgraphOperation, cFieldRef int,
) (int, bool) {
	cKey := fieldSignature(cDoc, cFieldRef)
	cCond := resolve.ConditionAlwaysTrue
	if nc, ok := cOp.FieldConditions[cFieldRef]; ok {
		cCond = nc.ConditionID
	}
	for _, pSelRef := range pDoc.SelectionSets[parentSS].SelectionRefs {
		pSel := pDoc.Selections[pSelRef]
		if pSel.Kind != ast.SelectionKindField {
			continue
		}
		pFieldRef := pSel.Ref
		if _, pHasChild := pDoc.FieldSelectionSet(pFieldRef); !pHasChild {
			continue
		}
		pCond := resolve.ConditionAlwaysTrue
		if nc, ok := pOp.FieldConditions[pFieldRef]; ok {
			// Never merge a newly absorbed defer child into a parent composite
			// field that is already DeferDeliveryGated for a different defer scope
			// (e.g. sibling defers sharing `profile { ... }`).
			if nc.DeferDeliveryGated || (nc.HasDeferScope && nc.DeferScope != 0) {
				continue
			}
			pCond = nc.ConditionID
		}
		if pCond != cCond {
			continue
		}
		if fieldSignature(pDoc, pFieldRef) == cKey {
			return pFieldRef, true
		}
	}
	return ast.InvalidRef, false
}

func fieldSignature(doc *ast.Document, fieldRef int) string {
	var b strings.Builder
	f := doc.Fields[fieldRef]
	if f.Alias.IsDefined {
		b.Write(doc.FieldAliasBytes(fieldRef))
		b.WriteByte(':')
	}
	b.Write(doc.FieldNameBytes(fieldRef))
	if f.HasArguments {
		b.WriteByte('(')
		for i, argRef := range f.Arguments.Refs {
			if i > 0 {
				b.WriteByte(',')
			}
			b.Write(doc.ArgumentNameBytes(argRef))
			b.WriteByte(':')
			writeValueSignature(doc, doc.ArgumentValue(argRef), &b)
		}
		b.WriteByte(')')
	}
	if f.HasDirectives {
		for _, dirRef := range f.Directives.Refs {
			b.WriteByte('@')
			b.Write(doc.DirectiveNameBytes(dirRef))
			dir := doc.Directives[dirRef]
			if dir.HasArguments {
				b.WriteByte('(')
				for i, argRef := range dir.Arguments.Refs {
					if i > 0 {
						b.WriteByte(',')
					}
					b.Write(doc.ArgumentNameBytes(argRef))
					b.WriteByte(':')
					writeValueSignature(doc, doc.ArgumentValue(argRef), &b)
				}
				b.WriteByte(')')
			}
		}
	}
	return b.String()
}

func writeValueSignature(doc *ast.Document, val ast.Value, b *strings.Builder) {
	switch val.Kind {
	case ast.ValueKindVariable:
		b.WriteByte('$')
		b.Write(doc.VariableValueNameBytes(val.Ref))
	case ast.ValueKindInteger:
		if doc.IntValueIsNegative(val.Ref) {
			b.WriteByte('-')
		}
		b.Write(doc.IntValueRaw(val.Ref))
	case ast.ValueKindFloat:
		if doc.FloatValueIsNegative(val.Ref) {
			b.WriteByte('-')
		}
		b.Write(doc.FloatValueRaw(val.Ref))
	case ast.ValueKindString:
		b.WriteByte('"')
		b.Write(doc.StringValueContentBytes(val.Ref))
		b.WriteByte('"')
	case ast.ValueKindBoolean:
		if doc.BooleanValue(val.Ref) {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case ast.ValueKindNull:
		b.WriteString("null")
	case ast.ValueKindEnum:
		b.Write(doc.EnumValueNameBytes(val.Ref))
	case ast.ValueKindList:
		b.WriteByte('[')
		for i, itemRef := range doc.ListValues[val.Ref].Refs {
			if i > 0 {
				b.WriteByte(',')
			}
			writeValueSignature(doc, doc.Values[itemRef], b)
		}
		b.WriteByte(']')
	case ast.ValueKindObject:
		b.WriteByte('{')
		for i, fieldRef := range doc.ObjectValues[val.Ref].Refs {
			if i > 0 {
				b.WriteByte(',')
			}
			b.Write(doc.ObjectFieldNameBytes(fieldRef))
			b.WriteByte(':')
			writeValueSignature(doc, doc.ObjectFieldValue(fieldRef), b)
		}
		b.WriteByte('}')
	}
}

func importDirectiveList(importer *astimport.Importer, dirs ast.DirectiveList, from, to *ast.Document) ast.DirectiveList {
	refs := make([]int, 0, len(dirs.Refs))
	for _, dirRef := range dirs.Refs {
		refs = append(refs, importer.ImportDirective(dirRef, from, to))
	}
	return ast.DirectiveList{Refs: refs}
}

func importSelectionWithConditions(
	importer *astimport.Importer,
	pDoc, cDoc *ast.Document,
	pOp, cOp *resolve.SubgraphOperation,
	cSelRef int,
	deferID int,
) int {
	cSel := cDoc.Selections[cSelRef]
	switch cSel.Kind {
	case ast.SelectionKindField:
		cFieldRef := cSel.Ref
		cf := cDoc.Fields[cFieldRef]
		var newField ast.Field
		newField.Name = pDoc.Input.AppendInputBytes(cDoc.FieldNameBytes(cFieldRef))
		if cf.Alias.IsDefined {
			newField.Alias = ast.Alias{
				IsDefined: true,
				Name:      pDoc.Input.AppendInputBytes(cDoc.FieldAliasBytes(cFieldRef)),
			}
		}
		if cf.HasArguments {
			newField.Arguments = ast.ArgumentList{Refs: importer.ImportArguments(cf.Arguments.Refs, cDoc, pDoc)}
			newField.HasArguments = true
		}
		if cf.HasDirectives {
			newField.Directives = importDirectiveList(importer, cf.Directives, cDoc, pDoc)
			newField.HasDirectives = true
		}
		if cf.HasSelections {
			childRefs := make([]int, 0, len(cDoc.SelectionSets[cf.SelectionSet].SelectionRefs))
			for _, subSelRef := range cDoc.SelectionSets[cf.SelectionSet].SelectionRefs {
				imp := importSelectionWithConditions(importer, pDoc, cDoc, pOp, cOp, subSelRef, deferID)
				if imp != ast.InvalidRef {
					childRefs = append(childRefs, imp)
				}
			}
			newField.SelectionSet = pDoc.AddSelectionSetToDocument(ast.SelectionSet{SelectionRefs: childRefs})
			newField.HasSelections = true
		}
		pFieldRef := pDoc.AddField(newField).Ref
		nc := resolve.SubgraphNodeCondition{
			ConditionID:        resolve.ConditionAlwaysTrue,
			DeferScope:         deferID,
			HasDeferScope:      true,
			DeferDeliveryGated: true,
		}
		if orig, ok := cOp.FieldConditions[cFieldRef]; ok {
			nc.ConditionID = orig.ConditionID
			if orig.HasDeferScope && orig.DeferScope != 0 {
				nc.DeferScope = orig.DeferScope
			}
		}
		pOp.FieldConditions[pFieldRef] = nc
		return pDoc.AddSelectionToDocument(ast.Selection{
			Kind: ast.SelectionKindField,
			Ref:  pFieldRef,
		})

	case ast.SelectionKindInlineFragment:
		cFragRef := cSel.Ref
		cf := cDoc.InlineFragments[cFragRef]
		newFrag := ast.InlineFragment{
			TypeCondition: ast.TypeCondition{Type: ast.InvalidRef},
		}
		if cf.TypeCondition.Type != ast.InvalidRef {
			newFrag.TypeCondition = ast.TypeCondition{
				Type: importer.ImportType(cf.TypeCondition.Type, cDoc, pDoc),
			}
		}
		if cf.HasDirectives {
			newFrag.Directives = importDirectiveList(importer, cf.Directives, cDoc, pDoc)
			newFrag.HasDirectives = true
		}
		if cf.HasSelections {
			childRefs := make([]int, 0, len(cDoc.SelectionSets[cf.SelectionSet].SelectionRefs))
			for _, subSelRef := range cDoc.SelectionSets[cf.SelectionSet].SelectionRefs {
				imp := importSelectionWithConditions(importer, pDoc, cDoc, pOp, cOp, subSelRef, deferID)
				if imp != ast.InvalidRef {
					childRefs = append(childRefs, imp)
				}
			}
			newFrag.SelectionSet = pDoc.AddSelectionSetToDocument(ast.SelectionSet{SelectionRefs: childRefs})
			newFrag.HasSelections = true
		}
		pFragRef := pDoc.AddInlineFragment(newFrag)
		nc := resolve.SubgraphNodeCondition{
			ConditionID:        resolve.ConditionAlwaysTrue,
			DeferScope:         deferID,
			HasDeferScope:      true,
			DeferDeliveryGated: true,
		}
		if orig, ok := cOp.InlineFragmentConditions[cFragRef]; ok {
			nc.ConditionID = orig.ConditionID
			if orig.HasDeferScope && orig.DeferScope != 0 {
				nc.DeferScope = orig.DeferScope
			}
		}
		pOp.InlineFragmentConditions[pFragRef] = nc
		return pDoc.AddSelectionToDocument(ast.Selection{
			Kind: ast.SelectionKindInlineFragment,
			Ref:  pFragRef,
		})
	}
	return ast.InvalidRef
}
