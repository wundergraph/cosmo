package resolve

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/tidwall/sjson"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/literal"
)

const (
	// DefaultMaxTemplateBytes bounds total pre-formatted header bytes in one template.
	DefaultMaxTemplateBytes = 1 << 20 // 1 MiB
	// DefaultMaxTemplateVarRefs bounds total variable reference entries in one template.
	DefaultMaxTemplateVarRefs = 65536
)

// RenderedSubgraphRequest is the finalized, request-local wire request produced
// by both Tier 1 static fetches and Tier 2 SubgraphQueryTemplate fetches before
// caching, singleflight, or HTTP/gRPC transport.
// ActiveUploadVariable maps a source variable name in ctx.Variables to its
// outgoing rendered variable name in body.variables (e.g. "file" -> "file_f1").
type ActiveUploadVariable struct {
	SourceName   string
	RenderedName string
}

type RenderedSubgraphRequest struct {
	Input               []byte
	Query               []byte
	VariablesJSON       []byte
	NonRepVariablesJSON []byte
	EnvelopeKeyBytes    []byte
	ActiveVariables     VarBitset
	ActiveVariableNames []string
	ActiveUploadVars    []ActiveUploadVariable
	ProvidedVariables   VarBitset
	EntityMappings      []RenderedEntityEntry
	UploadBindings      []UploadBinding
	Skipped             bool
}

// RenderedEntityEntry maps one active MultiEntityFetch entry's fixed plan-time
// wire alias back to its original representation indices and response paths.
type RenderedEntityEntry struct {
	EntryID   int
	WireAlias string
	Items     []RepresentationMapping
}

// RepresentationMapping links a representation slot in a rendered entity request
// back to the original batch/item index in the parent DataBuffer.
type RepresentationMapping struct {
	WireIndex     int
	OriginalIndex int
}

func compileVariableInputTemplateChecked(fetchVars Variables, rawValue string) (InputTemplate, error) {
	tpl := InputTemplate{}
	if len(fetchVars) == 0 || !bytes.Contains([]byte(rawValue), []byte("$$")) {
		if len(rawValue) > 0 {
			if bytes.Contains([]byte(rawValue), []byte("$$")) {
				return InputTemplate{}, fmt.Errorf("unresolved variable token in %q with empty fetch variables", rawValue)
			}
			tpl.Segments = []TemplateSegment{{
				SegmentType: StaticSegmentType,
				Data:        []byte(rawValue),
			}}
		}
		return tpl, nil
	}
	parts := bytes.Split([]byte(rawValue), []byte("$$"))
	if len(parts)%2 == 0 {
		return InputTemplate{}, fmt.Errorf("unterminated variable token in %q", rawValue)
	}
	for i, part := range parts {
		if i%2 == 0 {
			if len(part) > 0 {
				tpl.Segments = append(tpl.Segments, TemplateSegment{
					SegmentType: StaticSegmentType,
					Data:        part,
				})
			}
			continue
		}
		idx, err := strconv.Atoi(string(part))
		if err != nil || idx < 0 || idx >= len(fetchVars) {
			return InputTemplate{}, fmt.Errorf("invalid variable token index $$%s$$ (fetchVars len=%d)", string(part), len(fetchVars))
		}
		seg := fetchVars[idx].TemplateSegment()
		tpl.Segments = append(tpl.Segments, seg)
	}
	return tpl, nil
}

// CompileVariableInputTemplate resolves a raw variable value string (containing $$N$$
// placeholders) against fetchVars into an InputTemplate. This mirrors
// postprocess.resolveInputTemplate so Tier 2 template compilation is self-contained.
func CompileVariableInputTemplate(fetchVars Variables, rawValue string) InputTemplate {
	if tpl, err := compileVariableInputTemplateChecked(fetchVars, rawValue); err == nil {
		return tpl
	}
	tpl := InputTemplate{}
	if len(rawValue) > 0 {
		tpl.Segments = []TemplateSegment{{
			SegmentType: StaticSegmentType,
			Data:        []byte(rawValue),
		}}
	}
	return tpl
}

// CompileSubgraphQueryTemplate compiles an upstream AST + node conditions into
// an immutable, AST-free SubgraphQueryTemplate for Tier 2 dynamic rendering.
func CompileSubgraphQueryTemplate(
	op *SubgraphOperation,
	fetchVars Variables,
	operationName string,
	representationsVarName string,
) (*SubgraphQueryTemplate, error) {
	return CompileSubgraphQueryTemplateForMultiEntry(op, fetchVars, operationName, representationsVarName, "", "")
}

// CompileSubgraphQueryTemplateForMultiEntry compiles an upstream AST + node
// conditions into a SubgraphQueryTemplate, optionally applying a fixed root
// field alias (e.g. "f2") and variable suffix (e.g. "_f2") for conditional
// MultiEntityFetch entries.
func CompileSubgraphQueryTemplateForMultiEntry(
	op *SubgraphOperation,
	fetchVars Variables,
	operationName string,
	representationsVarName string,
	rootAlias string,
	varSuffix string,
) (*SubgraphQueryTemplate, error) {
	if op == nil || op.Document == nil {
		return nil, fmt.Errorf("CompileSubgraphQueryTemplate: nil subgraph operation document")
	}
	doc := op.Document
	var opDefRef = -1
	for _, root := range doc.RootNodes {
		if root.Kind == ast.NodeKindOperationDefinition {
			opDefRef = root.Ref
			break
		}
	}
	if opDefRef < 0 {
		return nil, fmt.Errorf("CompileSubgraphQueryTemplate: no operation definition in upstream document")
	}
	opDef := doc.OperationDefinitions[opDefRef]

	opTypeStr := "query"
	switch opDef.OperationType {
	case ast.OperationTypeMutation:
		opTypeStr = "mutation"
	case ast.OperationTypeSubscription:
		opTypeStr = "subscription"
	}

	resolvedOpName := operationName
	if resolvedOpName == "" {
		resolvedOpName = doc.OperationDefinitionNameString(opDefRef)
	}

	tpl := &SubgraphQueryTemplate{
		OperationType:           opTypeStr,
		OperationName:           resolvedOpName,
		Envelope:                op.Envelope,
		FetchDeferScope:         op.FetchDeferScope,
		AbsorbedByParentScope:   op.AbsorbedByParentScope,
		RepresentationsVarIndex: -1,
		FetchVariables:          fetchVars,
	}
	if bytes.Contains(op.Envelope.Header, []byte("$$")) {
		var err error
		tpl.EnvelopeHeaderTemplate, err = compileVariableInputTemplateChecked(fetchVars, string(op.Envelope.Header))
		if err != nil {
			return nil, fmt.Errorf("CompileSubgraphQueryTemplate: envelope header: %w", err)
		}
	}
	if bytes.Contains([]byte(op.Envelope.URL), []byte("$$")) {
		var err error
		tpl.EnvelopeURLTemplate, err = compileVariableInputTemplateChecked(fetchVars, op.Envelope.URL)
		if err != nil {
			return nil, fmt.Errorf("CompileSubgraphQueryTemplate: envelope url: %w", err)
		}
	}
	if bytes.Contains([]byte(op.Envelope.Method), []byte("$$")) {
		var err error
		tpl.EnvelopeMethodTemplate, err = compileVariableInputTemplateChecked(fetchVars, op.Envelope.Method)
		if err != nil {
			return nil, fmt.Errorf("CompileSubgraphQueryTemplate: envelope method: %w", err)
		}
	}

	if len(opDef.VariableDefinitions.Refs) > 65535 {
		return nil, fmt.Errorf("CompileSubgraphQueryTemplate: variable definition count %d exceeds maximum 65535", len(opDef.VariableDefinitions.Refs))
	}

	totalHeaderBytes := 0
	totalVarRefs := 0

	// Index declared operation variables.
	varNameToIdx := make(map[string]uint16, len(opDef.VariableDefinitions.Refs))
	varRawByName := make(map[string][]byte, len(op.Variables))
	for i := range op.Variables {
		varRawByName[op.Variables[i].Name] = op.Variables[i].Value
	}

	for _, vdRef := range opDef.VariableDefinitions.Refs {
		vd := doc.VariableDefinitions[vdRef]
		origName := doc.VariableValueNameString(vd.VariableValue.Ref)
		outName := origName + varSuffix
		idx := uint16(len(tpl.Variables))
		varNameToIdx[origName] = idx

		declBuf := &bytes.Buffer{}
		declBuf.WriteByte('$')
		declBuf.WriteString(outName)
		declBuf.WriteString(": ")
		if err := printType(doc, vd.Type, declBuf); err != nil {
			return nil, fmt.Errorf("CompileSubgraphQueryTemplate: print variable type for $%s: %w", outName, err)
		}
		if vd.DefaultValue.IsDefined {
			declBuf.WriteString(" = ")
			if err := doc.PrintValue(vd.DefaultValue.Value, declBuf); err != nil {
				return nil, fmt.Errorf("CompileSubgraphQueryTemplate: print variable default for $%s: %w", outName, err)
			}
		}
		if hasPrintedDirectives(doc, vd.Directives) {
			declBuf.WriteByte(' ')
			if err := printDirectivesFilteringSkipInclude(doc, vd.Directives, varSuffix, declBuf); err != nil {
				return nil, fmt.Errorf("CompileSubgraphQueryTemplate: print variable directives for $%s: %w", outName, err)
			}
		}

		declBytes := bytes.Clone(declBuf.Bytes())
		totalHeaderBytes += len(declBytes)
		if totalHeaderBytes > DefaultMaxTemplateBytes {
			return nil, fmt.Errorf("CompileSubgraphQueryTemplate: template header size exceeded limit %d", DefaultMaxTemplateBytes)
		}

		alwaysReq := representationsVarName != "" && origName == representationsVarName
		if alwaysReq {
			tpl.RepresentationsVarIndex = int(idx)
		}

		var valueTpl InputTemplate
		var isCtxVar bool
		var ctxPath []string
		// Compile ValueTemplate for all normal variables, and for $representations
		// whenever fetchVars are provided (so EntityFetch/BatchEntityFetch can
		// extract its ResolvableObjectVariable representation template). Direct
		// MultiEntityFetch callers pass representations via repsJSON with empty fetchVars.
		if rawVal, ok := varRawByName[origName]; ok && (!alwaysReq || len(fetchVars) > 0) {
			var err error
			valueTpl, err = compileVariableInputTemplateChecked(fetchVars, string(rawVal))
			if err != nil {
				return nil, fmt.Errorf("CompileSubgraphQueryTemplate: variable $%s: %w", outName, err)
			}
			if len(valueTpl.Segments) == 1 && valueTpl.Segments[0].SegmentType == VariableSegmentType && valueTpl.Segments[0].VariableKind == ContextVariableKind {
				isCtxVar = true
				ctxPath = valueTpl.Segments[0].VariableSourcePath
			}
		}

		tpl.Variables = append(tpl.Variables, TemplateVariableDecl{
			Name:           outName,
			Declaration:    declBytes,
			ValueTemplate:  valueTpl,
			AlwaysRequired: alwaysReq,
			IsContextVar:   isCtxVar,
			ContextVarPath: ctxPath,
		})
	}

	if representationsVarName != "" && tpl.RepresentationsVarIndex < 0 {
		return nil, fmt.Errorf("CompileSubgraphQueryTemplate: required representations variable $%s is not declared", representationsVarName)
	}

	// Collect variable references from variable-definition directives (second pass
	// now that varNameToIdx is complete).
	for i, vdRef := range opDef.VariableDefinitions.Refs {
		vd := doc.VariableDefinitions[vdRef]
		if vd.HasDirectives {
			tpl.Variables[i].DirectivesVars = collectDirectiveVars(doc, vd.Directives, varNameToIdx, nil)
			totalVarRefs += len(tpl.Variables[i].DirectivesVars)
			if totalVarRefs > DefaultMaxTemplateVarRefs {
				return nil, fmt.Errorf("CompileSubgraphQueryTemplate: template variable references exceeded limit %d", DefaultMaxTemplateVarRefs)
			}
		}
	}

	// Operation-level directives.
	if hasPrintedDirectives(doc, opDef.Directives) {
		opDirBuf := &bytes.Buffer{}
		if err := printDirectivesFilteringSkipInclude(doc, opDef.Directives, varSuffix, opDirBuf); err != nil {
			return nil, fmt.Errorf("CompileSubgraphQueryTemplate: print operation directives: %w", err)
		}
		opDirBuf.WriteByte(' ')
		tpl.OperationHeader = bytes.Clone(opDirBuf.Bytes())
		tpl.OperationVarRefs = collectDirectiveVars(doc, opDef.Directives, varNameToIdx, nil)
	}

	totalHeaderBytes += len(tpl.OperationHeader)
	totalVarRefs += len(tpl.OperationVarRefs)
	if totalHeaderBytes > DefaultMaxTemplateBytes {
		return nil, fmt.Errorf("CompileSubgraphQueryTemplate: template header size exceeded limit %d", DefaultMaxTemplateBytes)
	}
	if totalVarRefs > DefaultMaxTemplateVarRefs {
		return nil, fmt.Errorf("CompileSubgraphQueryTemplate: template variable references exceeded limit %d", DefaultMaxTemplateVarRefs)
	}

	// Pre-index reserved child response keys across the entire operation by
	// logical field path (unwrapping inline fragments) so fallback __typename
	// aliases avoid colliding with `__typename: alias` in repeated ancestor
	// occurrences (e.g. `user { profile { __typename: nickname } }` + `user { profile { secret } }`).
	reservedByPath := buildReservedResponseNamesByPath(doc, opDef.SelectionSet)

	// Compile selection sets into flat sibling blocks.
	var compileSet func(ssRef int, isRoot bool, logicalPath string) (int, error)
	compileSet = func(ssRef int, isRoot bool, logicalPath string) (int, error) {
		if ssRef < 0 || ssRef >= len(doc.SelectionSets) {
			return -1, nil
		}
		selRefs := doc.SelectionSets[ssRef].SelectionRefs
		// Reserve a slot in SelectionSets first, then compile children and append
		// contiguous sibling slice to tpl.Selections so siblings stay contiguous!
		setIdx := len(tpl.SelectionSets)
		tpl.SelectionSets = append(tpl.SelectionSets, TemplateSelectionSet{})

		siblings := make([]TemplateSelection, 0, len(selRefs))
		for _, selRef := range selRefs {
			sel := doc.Selections[selRef]
			switch sel.Kind {
			case ast.SelectionKindField:
				fieldRef := sel.Ref
				field := doc.Fields[fieldRef]
				nodeCond := op.FieldConditions[fieldRef]
				if nodeCond.HasDeferScope {
					tpl.HasDeferGating = true
				}

				hdrBuf := &bytes.Buffer{}
				if isRoot && rootAlias != "" {
					hdrBuf.WriteString(rootAlias)
					hdrBuf.WriteString(": ")
				} else if field.Alias.IsDefined {
					hdrBuf.Write(doc.FieldAliasBytes(fieldRef))
					hdrBuf.WriteString(": ")
				}
				hdrBuf.Write(doc.FieldNameBytes(fieldRef))

				var varRefs []uint16
				if field.HasArguments && len(field.Arguments.Refs) > 0 {
					hdrBuf.WriteByte('(')
					for ai, argRef := range field.Arguments.Refs {
						if ai > 0 {
							hdrBuf.WriteString(", ")
						}
						hdrBuf.Write(doc.ArgumentNameBytes(argRef))
						hdrBuf.WriteString(": ")
						argVal := doc.ArgumentValue(argRef)
						if err := printValueWithVarSuffix(doc, argVal, varSuffix, hdrBuf); err != nil {
							return -1, fmt.Errorf("CompileSubgraphQueryTemplate: print field argument: %w", err)
						}
						varRefs = collectValueVars(doc, argVal, varNameToIdx, varRefs)
					}
					hdrBuf.WriteByte(')')
				}
				hasDirs := hasPrintedDirectives(doc, field.Directives)
				if !field.HasArguments && (field.HasSelections || hasDirs) {
					hdrBuf.WriteByte(' ')
				}
				if hasDirs {
					if err := printDirectivesFilteringSkipInclude(doc, field.Directives, varSuffix, hdrBuf); err != nil {
						return -1, fmt.Errorf("CompileSubgraphQueryTemplate: print field directives: %w", err)
					}
					varRefs = collectDirectiveVars(doc, field.Directives, varNameToIdx, varRefs)
					if field.HasSelections {
						hdrBuf.WriteByte(' ')
					}
				}

				childSet := -1
				var fallbackAlias []byte
				if field.HasSelections {
					fieldKey := doc.FieldAliasOrNameString(fieldRef)
					childPath := fieldKey
					if logicalPath != "" {
						childPath = logicalPath + "." + fieldKey
					}
					var err error
					childSet, err = compileSet(field.SelectionSet, false, childPath)
					if err != nil {
						return -1, err
					}
					fallbackAlias = computeCollisionSafeTypenameAliasFromReserved(reservedByPath[childPath])
				}

				hdrBytes := bytes.Clone(hdrBuf.Bytes())
				totalHeaderBytes += len(hdrBytes)
				totalVarRefs += len(varRefs)
				if totalHeaderBytes > DefaultMaxTemplateBytes {
					return -1, fmt.Errorf("CompileSubgraphQueryTemplate: template header size exceeded limit %d", DefaultMaxTemplateBytes)
				}
				if totalVarRefs > DefaultMaxTemplateVarRefs {
					return -1, fmt.Errorf("CompileSubgraphQueryTemplate: template variable references exceeded limit %d", DefaultMaxTemplateVarRefs)
				}

				selection := TemplateSelection{
					Kind:                  TemplateSelectionField,
					ConditionID:           nodeCond.ConditionID,
					DeferScope:            nodeCond.DeferScope,
					HasDeferScope:         nodeCond.HasDeferScope,
					DeferDeliveryGated:    nodeCond.DeferDeliveryGated,
					HeaderBytes:           hdrBytes,
					ChildSet:              childSet,
					VarRefs:               varRefs,
					TypenameFallbackAlias: fallbackAlias,
				}
				// Planning can add a field that is there already, such as __typename.
				isDuplicate := childSet < 0 && slices.ContainsFunc(siblings, func(other TemplateSelection) bool {
					return other.Kind == selection.Kind && other.ChildSet < 0 && bytes.Equal(other.HeaderBytes, hdrBytes) &&
						other.ConditionID == selection.ConditionID && other.DeferScope == selection.DeferScope &&
						other.HasDeferScope == selection.HasDeferScope && other.DeferDeliveryGated == selection.DeferDeliveryGated
				})
				if !isDuplicate {
					siblings = append(siblings, selection)
				}

			case ast.SelectionKindInlineFragment:
				fragRef := sel.Ref
				frag := doc.InlineFragments[fragRef]
				nodeCond := op.InlineFragmentConditions[fragRef]
				if nodeCond.HasDeferScope {
					tpl.HasDeferGating = true
				}

				hdrBuf := &bytes.Buffer{}
				hasType := doc.InlineFragmentHasTypeCondition(fragRef)
				var varRefs []uint16
				dirBuf := &bytes.Buffer{}
				if frag.HasDirectives {
					if err := printDirectivesFilteringSkipInclude(doc, frag.Directives, varSuffix, dirBuf); err != nil {
						return -1, fmt.Errorf("CompileSubgraphQueryTemplate: print fragment directives: %w", err)
					}
					varRefs = collectDirectiveVars(doc, frag.Directives, varNameToIdx, varRefs)
				}
				hasSurvivingDirs := dirBuf.Len() > 0
				isBare := !hasType && !hasSurvivingDirs
				if !isBare {
					hdrBuf.WriteString("...")
					if hasType {
						hdrBuf.WriteString(" on ")
						hdrBuf.Write(doc.InlineFragmentTypeConditionName(fragRef))
					}
					hdrBuf.WriteByte(' ')
					if hasSurvivingDirs {
						hdrBuf.Write(dirBuf.Bytes())
						hdrBuf.WriteByte(' ')
					}
				}

				childSet := -1
				if frag.HasSelections {
					var err error
					childSet, err = compileSet(frag.SelectionSet, false, logicalPath)
					if err != nil {
						return -1, err
					}
				}

				hdrBytes := bytes.Clone(hdrBuf.Bytes())
				totalHeaderBytes += len(hdrBytes)
				totalVarRefs += len(varRefs)
				if totalHeaderBytes > DefaultMaxTemplateBytes {
					return -1, fmt.Errorf("CompileSubgraphQueryTemplate: template header size exceeded limit %d", DefaultMaxTemplateBytes)
				}
				if totalVarRefs > DefaultMaxTemplateVarRefs {
					return -1, fmt.Errorf("CompileSubgraphQueryTemplate: template variable references exceeded limit %d", DefaultMaxTemplateVarRefs)
				}

				siblings = append(siblings, TemplateSelection{
					Kind:               TemplateSelectionInlineFragment,
					ConditionID:        nodeCond.ConditionID,
					DeferScope:         nodeCond.DeferScope,
					HasDeferScope:      nodeCond.HasDeferScope,
					DeferDeliveryGated: nodeCond.DeferDeliveryGated,
					HeaderBytes:        hdrBytes,
					ChildSet:           childSet,
					VarRefs:            varRefs,
					IsBareFragment:     isBare,
				})
			default:
				return -1, fmt.Errorf("CompileSubgraphQueryTemplate: unsupported selection kind %d", sel.Kind)
			}
		}

		start := len(tpl.Selections)
		tpl.Selections = append(tpl.Selections, siblings...)
		tpl.SelectionSets[setIdx] = TemplateSelectionSet{
			Start: start,
			Len:   len(siblings),
		}
		return setIdx, nil
	}

	rootSet, err := compileSet(opDef.SelectionSet, true, "")
	if err != nil {
		return nil, err
	}
	tpl.RootSelectionSet = rootSet

	// Populate UploadBindings for any Upload-typed variables.
	for i, vdRef := range opDef.VariableDefinitions.Refs {
		typeName := doc.ResolveTypeNameBytes(doc.VariableDefinitions[vdRef].Type)
		if bytes.Equal(typeName, []byte("Upload")) {
			tpl.UploadBindings = append(tpl.UploadBindings, UploadBinding{
				VariableName: tpl.Variables[i].Name,
				VarIndex:     uint16(i),
			})
		}
	}

	if rootAlias != "" && tpl.isStatic() {
		part, err := tpl.RenderMultiEntityPart(NewContext(context.Background()), nil)
		if err != nil {
			return nil, err
		}
		tpl.static = &part
	}
	return tpl, nil
}

// selectionLiveState encodes Pass 1 bottom-up liveness per TemplateSelection.
const (
	selDead uint8 = iota
	selLive
	selLiveNeedsTypenameFallback
)

// Render executes the two-pass grammar-safe render of tpl under ctx.Conditions
// and ctx.DeferStates, returning a finalized RenderedSubgraphRequest with zero
// @skip/@include directives, zero skipped fields/fragments, and zero unused variables.
//
// If repsJSON is non-nil (for entity / batch entity fetches), it is injected as
// the raw JSON value for the $representations variable.
func (tpl *SubgraphQueryTemplate) Render(ctx *Context, data *astjson.Value, repsJSON []byte) (RenderedSubgraphRequest, error) {
	if tpl == nil || tpl.RootSelectionSet < 0 || tpl.RootSelectionSet >= len(tpl.SelectionSets) {
		return RenderedSubgraphRequest{Skipped: true}, nil
	}

	mask := ctx.Conditions
	if !ctx.ConditionsEvaluated {
		mask = ConstantOnlyConditionMask()
	}

	if tpl.AbsorbedByParentScope && ctx != nil && ctx.DeferStates != nil {
		if st, ok := ctx.DeferStates[tpl.FetchDeferScope]; ok && (!st.Visible || st.DeliveryScope != tpl.FetchDeferScope) {
			return RenderedSubgraphRequest{Skipped: true}, nil
		}
	}

	// Pass 1: Bottom-up liveness evaluation (stack-allocated for <= 256 selections).
	var liveStack [256]uint8
	var live []uint8
	if len(tpl.Selections) <= len(liveStack) {
		live = liveStack[:len(tpl.Selections)]
	} else {
		live = make([]uint8, len(tpl.Selections))
	}

	nodeActive := func(sel *TemplateSelection) bool {
		if !mask.IsTrue(sel.ConditionID) {
			return false
		}
		if sel.HasDeferScope && ctx.DeferStates != nil {
			if st, ok := ctx.DeferStates[sel.DeferScope]; ok {
				if !st.Visible {
					return false
				}
				if sel.DeferDeliveryGated || (tpl.AbsorbedByParentScope && sel.DeferScope == tpl.FetchDeferScope) {
					if st.DeliveryScope != tpl.FetchDeferScope {
						return false
					}
				}
			}
		}
		return true
	}

	var evalSet func(setIdx int) bool
	evalSet = func(setIdx int) bool {
		if setIdx < 0 || setIdx >= len(tpl.SelectionSets) {
			return false
		}
		ss := tpl.SelectionSets[setIdx]
		anyLive := false
		for i := ss.Start; i < ss.Start+ss.Len; i++ {
			sel := &tpl.Selections[i]
			if !nodeActive(sel) {
				live[i] = selDead
				continue
			}
			switch sel.Kind {
			case TemplateSelectionInlineFragment:
				if sel.ChildSet >= 0 && evalSet(sel.ChildSet) {
					live[i] = selLive
					anyLive = true
				} else {
					live[i] = selDead
				}
			case TemplateSelectionField:
				if sel.ChildSet < 0 {
					live[i] = selLive
					anyLive = true
				} else if evalSet(sel.ChildSet) {
					live[i] = selLive
					anyLive = true
				} else {
					// Live composite field whose children were all skipped: emit
					// collision-safe __typename fallback so the query stays grammar-valid!
					live[i] = selLiveNeedsTypenameFallback
					anyLive = true
				}
			}
		}
		return anyLive
	}

	if !evalSet(tpl.RootSelectionSet) {
		return RenderedSubgraphRequest{Skipped: true}, nil
	}

	// Pass 2: Top-down active variable collection + GraphQL body serialization.
	var activeVars VarBitset
	for _, idx := range tpl.OperationVarRefs {
		activeVars.Set(idx)
	}
	for i := range tpl.Variables {
		if tpl.Variables[i].AlwaysRequired {
			activeVars.Set(uint16(i))
		}
	}

	var bodyBuf bytes.Buffer
	var writeSet func(setIdx int)
	writeSet = func(setIdx int) {
		ss := tpl.SelectionSets[setIdx]
		first := true
		for i := ss.Start; i < ss.Start+ss.Len; i++ {
			st := live[i]
			if st == selDead {
				continue
			}
			sel := &tpl.Selections[i]
			for _, vIdx := range sel.VarRefs {
				activeVars.Set(vIdx)
			}

			if sel.Kind == TemplateSelectionInlineFragment && sel.IsBareFragment {
				// Unwrap bare inline fragment (no type condition, no surviving directives).
				if !first {
					bodyBuf.WriteByte(' ')
				}
				writeSet(sel.ChildSet)
				first = false
				continue
			}

			if !first {
				bodyBuf.WriteByte(' ')
			}
			first = false

			bodyBuf.Write(sel.HeaderBytes)
			if sel.Kind == TemplateSelectionField {
				if st == selLiveNeedsTypenameFallback {
					bodyBuf.WriteByte('{')
					if len(sel.TypenameFallbackAlias) > 0 && !bytes.Equal(sel.TypenameFallbackAlias, literal.TYPENAME) {
						bodyBuf.Write(sel.TypenameFallbackAlias)
						bodyBuf.WriteString(": __typename")
					} else {
						bodyBuf.WriteString("__typename")
					}
					bodyBuf.WriteByte('}')
				} else if sel.ChildSet >= 0 {
					bodyBuf.WriteByte('{')
					writeSet(sel.ChildSet)
					bodyBuf.WriteByte('}')
				}
			} else {
				// Inline fragment with type condition and/or surviving directives.
				bodyBuf.WriteByte('{')
				writeSet(sel.ChildSet)
				bodyBuf.WriteByte('}')
			}
		}
	}

	bodyBuf.WriteByte('{')
	writeSet(tpl.RootSelectionSet)
	bodyBuf.WriteByte('}')

	// Transitive closure of variable-definition directive variables.
	for i := range tpl.Variables {
		if activeVars.Has(uint16(i)) {
			for _, dv := range tpl.Variables[i].DirectivesVars {
				activeVars.Set(dv)
			}
		}
	}

	// Build final query string header + body.
	var queryBuf bytes.Buffer
	queryBuf.Grow(bodyBuf.Len() + 64)
	isShorthand := tpl.OperationType == "query" && tpl.OperationName == "" && activeVars.IsEmpty() && len(tpl.OperationHeader) == 0
	if !isShorthand {
		queryBuf.WriteString(tpl.OperationType)
	}
	if tpl.OperationName != "" {
		queryBuf.WriteByte(' ')
		queryBuf.WriteString(tpl.OperationName)
		if activeVars.IsEmpty() {
			queryBuf.WriteByte(' ')
		}
	}
	if !activeVars.IsEmpty() {
		queryBuf.WriteByte('(')
		firstVar := true
		for i := range tpl.Variables {
			if !activeVars.Has(uint16(i)) {
				continue
			}
			if !firstVar {
				queryBuf.WriteString(", ")
			}
			firstVar = false
			queryBuf.Write(tpl.Variables[i].Declaration)
		}
		queryBuf.WriteByte(')')
	}
	if len(tpl.OperationHeader) > 0 {
		queryBuf.Write(tpl.OperationHeader)
	}
	queryBuf.Write(bodyBuf.Bytes())
	queryBytes := queryBuf.Bytes()

	// Build final variables JSON: only ActiveVariables ∩ ProvidedVariables (plus AlwaysRequired).
	var providedVars VarBitset
	var varsJSON []byte
	var nonRepVarsJSON []byte
	var activeVarNames []string
	var activeUploadVars []ActiveUploadVariable
	var tmpBuf bytes.Buffer
	varsView := ctx.VariablesView()

	for i := range tpl.Variables {
		if !activeVars.Has(uint16(i)) {
			continue
		}
		vd := &tpl.Variables[i]
		srcName := vd.Name
		if vd.IsContextVar && len(vd.ContextVarPath) > 0 {
			srcName = vd.ContextVarPath[0]
		}
		activeVarNames = append(activeVarNames, srcName)
		if i != tpl.RepresentationsVarIndex {
			activeUploadVars = append(activeUploadVars, ActiveUploadVariable{
				SourceName:   srcName,
				RenderedName: vd.Name,
			})
		}
		if i == tpl.RepresentationsVarIndex && repsJSON != nil {
			providedVars.Set(uint16(i))
			var err error
			varsJSON, err = sjson.SetRawBytes(varsJSON, vd.Name, repsJSON)
			if err != nil {
				return RenderedSubgraphRequest{}, fmt.Errorf("SubgraphQueryTemplate.Render: set representations: %w", err)
			}
			continue
		}
		if vd.IsContextVar {
			// Explicitly distinguish omitted variable from explicit null!
			if varsView.Get(vd.ContextVarPath...) == nil {
				continue
			}
		}
		if len(vd.ValueTemplate.Segments) == 0 {
			continue
		}
		tmpBuf.Reset()
		if err := vd.ValueTemplate.Render(ctx, data, &tmpBuf); err != nil {
			return RenderedSubgraphRequest{}, fmt.Errorf("SubgraphQueryTemplate.Render: render variable %s: %w", vd.Name, err)
		}
		renderedVal := tmpBuf.Bytes()
		if len(renderedVal) == 0 {
			continue
		}
		providedVars.Set(uint16(i))
		var err error
		varsJSON, err = sjson.SetRawBytes(varsJSON, vd.Name, renderedVal)
		if err != nil {
			return RenderedSubgraphRequest{}, fmt.Errorf("SubgraphQueryTemplate.Render: set variable %s: %w", vd.Name, err)
		}
		if i != tpl.RepresentationsVarIndex {
			nonRepVarsJSON, err = sjson.SetRawBytes(nonRepVarsJSON, vd.Name, renderedVal)
			if err != nil {
				return RenderedSubgraphRequest{}, fmt.Errorf("SubgraphQueryTemplate.Render: set non-rep variable %s: %w", vd.Name, err)
			}
		}
	}

	hdrBytes, urlStr, methodStr, envErr := renderEnvelope(ctx, data, tpl.Envelope, &tpl.EnvelopeHeaderTemplate, &tpl.EnvelopeURLTemplate, &tpl.EnvelopeMethodTemplate)
	if envErr != nil {
		return RenderedSubgraphRequest{}, envErr
	}
	input := httpclient.AssembleGraphQLRequestInput(varsJSON, queryBytes, hdrBytes, urlStr, methodStr)
	envKey := buildEnvelopeKeyBytes(methodStr, urlStr, hdrBytes)

	// Filter UploadBindings strictly to active variables.
	var activeUploads []UploadBinding
	for _, ub := range tpl.UploadBindings {
		if activeVars.Has(ub.VarIndex) {
			activeUploads = append(activeUploads, ub)
		}
	}

	return RenderedSubgraphRequest{
		Input:               input,
		Query:               queryBytes,
		VariablesJSON:       varsJSON,
		NonRepVariablesJSON: nonRepVarsJSON,
		EnvelopeKeyBytes:    envKey,
		ActiveVariables:     activeVars,
		ActiveVariableNames: activeVarNames,
		ActiveUploadVars:    activeUploadVars,
		ProvidedVariables:   providedVars,
		UploadBindings:      activeUploads,
		Skipped:             false,
	}, nil
}

func buildEnvelopeKeyBytes(method, url string, header []byte) []byte {
	var buf bytes.Buffer
	buf.Grow(len(method) + len(url) + len(header) + 3)
	buf.WriteString(method)
	buf.WriteByte(0)
	buf.WriteString(url)
	buf.WriteByte(0)
	buf.Write(header)
	return buf.Bytes()
}

// RenderedMultiEntityPart holds the pruned per-entry selection, active variable
// declarations, and active non-representation JSON variable pairs for one
// conditional MultiEntityFetch entry.
type RenderedMultiEntityPart struct {
	Selection           []byte                 // e.g. f2:_entities(representations:$representations_f2){...}
	OperationHeader     []byte                 // operation-level custom directives, if any
	VarDecls            [][]byte               // e.g. ["$representations_f2:[_Any!]!", "$cur_f2:String"]
	VarDeclsBytes       []byte                 // joined active variable declarations (including defaults) for cache identity
	ExtraVarsJSON       []byte                 // e.g. `,"cur_f2":"USD"` (empty if none)
	ActiveVariableNames []string               // canonical/context names of active variables for upload filtering
	ActiveUploadVars    []ActiveUploadVariable // source -> rendered variable mappings for upload path rewriting
	Skipped             bool
}

// isStatic says that neither conditions, @defer nor variables change the selection.
func (tpl *SubgraphQueryTemplate) isStatic() bool {
	return len(tpl.Variables) == 1 && tpl.RepresentationsVarIndex == 0 &&
		!slices.ContainsFunc(tpl.Selections, func(sel TemplateSelection) bool {
			return sel.ConditionID != ConditionAlwaysTrue || sel.HasDeferScope
		})
}

// RenderMultiEntityPart executes Pass 1 + Pass 2 for a single MultiEntityFetch
// entry so the entry's L2 entity cache key hashes its pruned selection and the
// combined transport query omits inactive/warm entries with zero @include.
// Requests can share the bytes of the result, so the caller must not change them.
func (tpl *SubgraphQueryTemplate) RenderMultiEntityPart(ctx *Context, data *astjson.Value) (RenderedMultiEntityPart, error) {
	if tpl == nil || tpl.RootSelectionSet < 0 || tpl.RootSelectionSet >= len(tpl.SelectionSets) {
		return RenderedMultiEntityPart{Skipped: true}, nil
	}
	if tpl.static != nil {
		return *tpl.static, nil
	}

	mask := ctx.Conditions
	if !ctx.ConditionsEvaluated {
		mask = ConstantOnlyConditionMask()
	}

	var liveStack [256]uint8
	var live []uint8
	if len(tpl.Selections) <= len(liveStack) {
		live = liveStack[:len(tpl.Selections)]
	} else {
		live = make([]uint8, len(tpl.Selections))
	}

	nodeActive := func(sel *TemplateSelection) bool {
		if !mask.IsTrue(sel.ConditionID) {
			return false
		}
		if sel.HasDeferScope && ctx.DeferStates != nil {
			if st, ok := ctx.DeferStates[sel.DeferScope]; ok {
				if !st.Visible {
					return false
				}
				if sel.DeferDeliveryGated || (tpl.AbsorbedByParentScope && sel.DeferScope == tpl.FetchDeferScope) {
					if st.DeliveryScope != tpl.FetchDeferScope {
						return false
					}
				}
			}
		}
		return true
	}

	var evalSet func(setIdx int) bool
	evalSet = func(setIdx int) bool {
		if setIdx < 0 || setIdx >= len(tpl.SelectionSets) {
			return false
		}
		ss := tpl.SelectionSets[setIdx]
		anyLive := false
		for i := ss.Start; i < ss.Start+ss.Len; i++ {
			sel := &tpl.Selections[i]
			if !nodeActive(sel) {
				live[i] = selDead
				continue
			}
			switch sel.Kind {
			case TemplateSelectionInlineFragment:
				if sel.ChildSet >= 0 && evalSet(sel.ChildSet) {
					live[i] = selLive
					anyLive = true
				} else {
					live[i] = selDead
				}
			case TemplateSelectionField:
				if sel.ChildSet < 0 {
					live[i] = selLive
					anyLive = true
				} else if evalSet(sel.ChildSet) {
					live[i] = selLive
					anyLive = true
				} else {
					// For root _entities field, if all entity children are dead,
					// the entire entry is dead (skip it rather than emitting __typename).
					if setIdx == tpl.RootSelectionSet {
						live[i] = selDead
					} else {
						live[i] = selLiveNeedsTypenameFallback
						anyLive = true
					}
				}
			}
		}
		return anyLive
	}

	if !evalSet(tpl.RootSelectionSet) {
		return RenderedMultiEntityPart{Skipped: true}, nil
	}

	var activeVars VarBitset
	for _, idx := range tpl.OperationVarRefs {
		activeVars.Set(idx)
	}
	for i := range tpl.Variables {
		if tpl.Variables[i].AlwaysRequired {
			activeVars.Set(uint16(i))
		}
	}

	var bodyBuf bytes.Buffer
	var writeSet func(setIdx int)
	writeSet = func(setIdx int) {
		ss := tpl.SelectionSets[setIdx]
		first := true
		for i := ss.Start; i < ss.Start+ss.Len; i++ {
			st := live[i]
			if st == selDead {
				continue
			}
			sel := &tpl.Selections[i]
			for _, vIdx := range sel.VarRefs {
				activeVars.Set(vIdx)
			}
			if sel.Kind == TemplateSelectionInlineFragment && sel.IsBareFragment {
				if !first {
					bodyBuf.WriteByte(' ')
				}
				writeSet(sel.ChildSet)
				first = false
				continue
			}
			if !first {
				bodyBuf.WriteByte(' ')
			}
			first = false
			bodyBuf.Write(sel.HeaderBytes)
			if sel.Kind == TemplateSelectionField {
				if st == selLiveNeedsTypenameFallback {
					bodyBuf.WriteByte('{')
					if len(sel.TypenameFallbackAlias) > 0 && !bytes.Equal(sel.TypenameFallbackAlias, literal.TYPENAME) {
						bodyBuf.Write(sel.TypenameFallbackAlias)
						bodyBuf.WriteString(": __typename")
					} else {
						bodyBuf.WriteString("__typename")
					}
					bodyBuf.WriteByte('}')
				} else if sel.ChildSet >= 0 {
					bodyBuf.WriteByte('{')
					writeSet(sel.ChildSet)
					bodyBuf.WriteByte('}')
				}
			} else {
				bodyBuf.WriteByte('{')
				writeSet(sel.ChildSet)
				bodyBuf.WriteByte('}')
			}
		}
	}
	writeSet(tpl.RootSelectionSet)

	for i := range tpl.Variables {
		if activeVars.Has(uint16(i)) {
			for _, dv := range tpl.Variables[i].DirectivesVars {
				activeVars.Set(dv)
			}
		}
	}

	var varDecls [][]byte
	var varDeclsBuf bytes.Buffer
	var extraVarsBuf bytes.Buffer
	var activeVarNames []string
	var activeUploadVars []ActiveUploadVariable
	var tmpBuf bytes.Buffer
	varsView := ctx.VariablesView()

	for i := range tpl.Variables {
		if !activeVars.Has(uint16(i)) {
			continue
		}
		vd := &tpl.Variables[i]
		if len(varDecls) > 0 {
			varDeclsBuf.WriteString(", ")
		}
		varDeclsBuf.Write(vd.Declaration)
		varDecls = append(varDecls, vd.Declaration)
		srcName := vd.Name
		if vd.IsContextVar && len(vd.ContextVarPath) > 0 {
			srcName = vd.ContextVarPath[0]
		}
		activeVarNames = append(activeVarNames, srcName)
		if i == tpl.RepresentationsVarIndex {
			continue
		}
		activeUploadVars = append(activeUploadVars, ActiveUploadVariable{
			SourceName:   srcName,
			RenderedName: vd.Name,
		})
		if vd.IsContextVar && varsView.Get(vd.ContextVarPath...) == nil {
			continue
		}
		if len(vd.ValueTemplate.Segments) == 0 {
			continue
		}
		tmpBuf.Reset()
		if err := vd.ValueTemplate.Render(ctx, data, &tmpBuf); err != nil {
			return RenderedMultiEntityPart{}, fmt.Errorf("SubgraphQueryTemplate.RenderMultiEntityPart: render variable %s: %w", vd.Name, err)
		}
		renderedVal := tmpBuf.Bytes()
		if len(renderedVal) == 0 {
			continue
		}
		extraVarsBuf.WriteString(`,"`)
		extraVarsBuf.WriteString(vd.Name)
		extraVarsBuf.WriteString(`":`)
		extraVarsBuf.Write(renderedVal)
	}

	return RenderedMultiEntityPart{
		Selection:           bytes.Clone(bodyBuf.Bytes()),
		OperationHeader:     bytes.Clone(tpl.OperationHeader),
		VarDecls:            varDecls,
		VarDeclsBytes:       bytes.Clone(varDeclsBuf.Bytes()),
		ExtraVarsJSON:       bytes.Clone(extraVarsBuf.Bytes()),
		ActiveVariableNames: activeVarNames,
		ActiveUploadVars:    activeUploadVars,
		Skipped:             false,
	}, nil
}

func renderEnvelope(
	ctx *Context,
	data *astjson.Value,
	env SubgraphRequestEnvelope,
	hdrTpl, urlTpl, methodTpl *InputTemplate,
) ([]byte, string, string, error) {
	hdr := env.Header
	if hdrTpl != nil && len(hdrTpl.Segments) > 0 {
		var buf bytes.Buffer
		if err := hdrTpl.Render(ctx, data, &buf); err != nil {
			return nil, "", "", err
		}
		hdr = buf.Bytes()
	}
	urlStr := env.URL
	if urlTpl != nil && len(urlTpl.Segments) > 0 {
		var buf bytes.Buffer
		if err := urlTpl.Render(ctx, data, &buf); err != nil {
			return nil, "", "", err
		}
		urlStr = buf.String()
	}
	methodStr := env.Method
	if methodTpl != nil && len(methodTpl.Segments) > 0 {
		var buf bytes.Buffer
		if err := methodTpl.Render(ctx, data, &buf); err != nil {
			return nil, "", "", err
		}
		methodStr = buf.String()
	}
	return hdr, urlStr, methodStr, nil
}

// --- AST formatting helpers for CompileSubgraphQueryTemplate ---

func printType(doc *ast.Document, typeRef int, out *bytes.Buffer) error {
	if typeRef < 0 || typeRef >= len(doc.Types) {
		return fmt.Errorf("invalid type ref %d", typeRef)
	}
	t := doc.Types[typeRef]
	switch t.TypeKind {
	case ast.TypeKindNamed:
		out.Write(doc.Input.ByteSlice(t.Name))
	case ast.TypeKindList:
		out.WriteByte('[')
		if err := printType(doc, t.OfType, out); err != nil {
			return err
		}
		out.WriteByte(']')
	case ast.TypeKindNonNull:
		if err := printType(doc, t.OfType, out); err != nil {
			return err
		}
		out.WriteByte('!')
	}
	return nil
}

func printValueWithVarSuffix(doc *ast.Document, val ast.Value, varSuffix string, out *bytes.Buffer) error {
	if varSuffix == "" {
		return doc.PrintValue(val, out)
	}
	switch val.Kind {
	case ast.ValueKindVariable:
		out.WriteByte('$')
		out.Write(doc.VariableValueNameBytes(val.Ref))
		out.WriteString(varSuffix)
		return nil
	case ast.ValueKindList:
		out.WriteByte('[')
		for i, itemRef := range doc.ListValues[val.Ref].Refs {
			if i > 0 {
				out.WriteByte(',')
			}
			if err := printValueWithVarSuffix(doc, doc.Values[itemRef], varSuffix, out); err != nil {
				return err
			}
		}
		out.WriteByte(']')
		return nil
	case ast.ValueKindObject:
		out.WriteByte('{')
		for i, fieldRef := range doc.ObjectValues[val.Ref].Refs {
			if i > 0 {
				out.WriteByte(',')
			}
			of := doc.ObjectFields[fieldRef]
			out.Write(doc.Input.ByteSlice(of.Name))
			out.WriteString(": ")
			if err := printValueWithVarSuffix(doc, of.Value, varSuffix, out); err != nil {
				return err
			}
		}
		out.WriteByte('}')
		return nil
	default:
		return doc.PrintValue(val, out)
	}
}

// isConditionDirective reports whether the router evaluates the directive itself instead of sending it.
func isConditionDirective(name []byte) bool {
	return bytes.Equal(name, literal.SKIP) || bytes.Equal(name, literal.INCLUDE) || bytes.Equal(name, literal.DEFER) || bytes.Equal(name, literal.DEFER_INTERNAL)
}

func hasPrintedDirectives(doc *ast.Document, dirs ast.DirectiveList) bool {
	return slices.ContainsFunc(dirs.Refs, func(ref int) bool { return !isConditionDirective(doc.DirectiveNameBytes(ref)) })
}

func printDirectivesFilteringSkipInclude(doc *ast.Document, dirs ast.DirectiveList, varSuffix string, out *bytes.Buffer) error {
	first := true
	for _, dirRef := range dirs.Refs {
		name := doc.DirectiveNameBytes(dirRef)
		if isConditionDirective(name) {
			continue
		}
		if !first {
			out.WriteByte(' ')
		}
		first = false
		out.WriteByte('@')
		out.Write(name)
		dir := doc.Directives[dirRef]
		if dir.HasArguments && len(dir.Arguments.Refs) > 0 {
			out.WriteByte('(')
			for i, argRef := range dir.Arguments.Refs {
				if i > 0 {
					out.WriteString(", ")
				}
				out.Write(doc.ArgumentNameBytes(argRef))
				out.WriteString(": ")
				if err := printValueWithVarSuffix(doc, doc.ArgumentValue(argRef), varSuffix, out); err != nil {
					return err
				}
			}
			out.WriteByte(')')
		}
	}
	return nil
}

func collectDirectiveVars(doc *ast.Document, dirs ast.DirectiveList, varMap map[string]uint16, dst []uint16) []uint16 {
	for _, dirRef := range dirs.Refs {
		name := doc.DirectiveNameBytes(dirRef)
		if isConditionDirective(name) {
			continue
		}
		dir := doc.Directives[dirRef]
		if !dir.HasArguments {
			continue
		}
		for _, argRef := range dir.Arguments.Refs {
			dst = collectValueVars(doc, doc.ArgumentValue(argRef), varMap, dst)
		}
	}
	return dst
}

func collectValueVars(doc *ast.Document, val ast.Value, varMap map[string]uint16, dst []uint16) []uint16 {
	switch val.Kind {
	case ast.ValueKindVariable:
		name := doc.VariableValueNameString(val.Ref)
		if idx, ok := varMap[name]; ok {
			if slices.Contains(dst, idx) {
				return dst
			}
			dst = append(dst, idx)
		}
	case ast.ValueKindList:
		for _, itemRef := range doc.ListValues[val.Ref].Refs {
			dst = collectValueVars(doc, doc.Values[itemRef], varMap, dst)
		}
	case ast.ValueKindObject:
		for _, fieldRef := range doc.ObjectValues[val.Ref].Refs {
			dst = collectValueVars(doc, doc.ObjectFields[fieldRef].Value, varMap, dst)
		}
	}
	return dst
}

type pathReservedNames struct {
	used                      map[string]struct{}
	hasTypenameAliasCollision bool
}

// buildReservedResponseNamesByPath collects every child response key (and
// whether `__typename` is aliased to a non-`__typename` field) across ALL
// occurrences of every logical field response path in doc, unwrapping inline
// fragments at every depth.
func buildReservedResponseNamesByPath(doc *ast.Document, rootSS int) map[string]*pathReservedNames {
	out := make(map[string]*pathReservedNames)
	var walk func(ssRef int, logicalPath string)
	walk = func(ssRef int, logicalPath string) {
		if ssRef < 0 || ssRef >= len(doc.SelectionSets) {
			return
		}
		for _, selRef := range doc.SelectionSets[ssRef].SelectionRefs {
			sel := doc.Selections[selRef]
			switch sel.Kind {
			case ast.SelectionKindField:
				key := doc.FieldAliasOrNameString(sel.Ref)
				if logicalPath != "" {
					info := out[logicalPath]
					if info == nil {
						info = &pathReservedNames{used: make(map[string]struct{})}
						out[logicalPath] = info
					}
					info.used[key] = struct{}{}
					if key == "__typename" && !bytes.Equal(doc.FieldNameBytes(sel.Ref), literal.TYPENAME) {
						info.hasTypenameAliasCollision = true
					}
				}
				if childSS, ok := doc.FieldSelectionSet(sel.Ref); ok {
					childPath := key
					if logicalPath != "" {
						childPath = logicalPath + "." + key
					}
					walk(childSS, childPath)
				}
			case ast.SelectionKindInlineFragment:
				if childSS, ok := doc.InlineFragmentSelectionSet(sel.Ref); ok {
					walk(childSS, logicalPath)
				}
			}
		}
	}
	walk(rootSS, "")
	return out
}

// computeCollisionSafeTypenameAliasFromReserved returns "__typename" unless any
// occurrence of this logical path aliases `__typename` to another field (e.g.
// `__typename: nickname`), in which case it allocates a collision-free alias.
func computeCollisionSafeTypenameAliasFromReserved(info *pathReservedNames) []byte {
	if info == nil || !info.hasTypenameAliasCollision {
		return []byte("__typename")
	}
	candidate := "__wg_tn"
	for i := 1; ; i++ {
		if _, exists := info.used[candidate]; !exists {
			return []byte(candidate)
		}
		candidate = fmt.Sprintf("__wg_tn_%d", i)
	}
}
